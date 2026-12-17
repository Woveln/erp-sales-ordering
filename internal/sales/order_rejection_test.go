package sales

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type rejectionState struct {
	version, orders, sequence, additions int
	resubmissions, revision              int
	orderState                           string
	submissions, patches                 int32
	tables                               [32]byte
}

func rejectionDigest(test *testing.T, db *sql.DB) [32]byte {
	test.Helper()
	var data bytes.Buffer
	encoder := json.NewEncoder(&data)
	for _, table := range strings.Fields("orders order_events order_resubmissions order_drafts contract_exports contract_write_notes rebate_entries freight_manual_entries customer_product_freight customer_product_freight_audit accounts order_number_counters") {
		data.WriteString(table)
		rows, err := db.Query("SELECT * FROM " + table + " ORDER BY 1,2")
		if err != nil {
			test.Fatal(table, err)
		}
		columns, err := rows.Columns()
		if err != nil {
			test.Fatal(err)
		}
		values := make([]any, len(columns))
		for index := range values {
			values[index] = new(any)
		}
		for rows.Next() {
			if err := rows.Scan(values...); err != nil {
				test.Fatal(err)
			}
			if err := encoder.Encode(values); err != nil {
				test.Fatal(err)
			}
		}
		if err := rows.Err(); err != nil {
			test.Fatal(err)
		}
		rows.Close()
	}
	return sha256.Sum256(data.Bytes())
}

func TestBinaryOrderRejections(test *testing.T) {
	binary := os.Getenv("SALES_TEST_GO_BIN")
	if binary == "" {
		test.Skip("需指定 SALES_TEST_GO_BIN")
	}
	data, err := os.ReadFile("testdata/order-errors.json")
	baseline := map[string]string{}
	if err != nil || json.Unmarshal(data, &baseline) != nil || len(baseline) != 204 {
		test.Fatal("无效的历史错误样本", err)
	}
	overridesData, err := os.ReadFile("testdata/order-errors-shipping-141.json")
	overrides := map[string]string{}
	if err != nil || json.Unmarshal(overridesData, &overrides) != nil || len(overrides) != 12 {
		test.Fatal("无效的 141 收货地址错误样本覆盖", err)
	}
	for key, value := range overrides {
		if _, exists := baseline[key]; !exists {
			test.Fatalf("未知的 141 收货地址错误样本覆盖键 %q", key)
		}
		baseline[key] = value
	}
	for key, value := range baseline {
		baseline[key] = strings.ReplaceAll(value, "<today>", LocalTime().Format(time.DateOnly))
	}
	test.Run(filepath.Base(binary), func(test *testing.T) {
		dir := test.TempDir()
		const stack = "../../mock/e2e-stack.mjs"
		var proxy atomic.Pointer[httputil.ReverseProxy]
		var submissions, patches atomic.Int32
		recorder := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
			if req.Method == "POST" && req.URL.Path == contractAddPath {
				submissions.Add(1)
			}
			if req.Method == "POST" && strings.HasSuffix(req.URL.Path, "/detail-fields") {
				patches.Add(1)
			}
			if bridge := proxy.Load(); bridge != nil {
				bridge.ServeHTTP(writer, req)
			} else {
				writer.WriteHeader(503)
			}
		}))
		defer recorder.Close()
		start := exec.CommandContext(test.Context(), "node", stack, "start", "--data-dir", dir, "--sales-bin", binary, "--record-port", strings.TrimPrefix(recorder.URL, "http://127.0.0.1:"))
		start.Stderr = os.Stderr
		manifest, err := start.Output()
		if err != nil {
			test.Fatal(err, string(manifest))
		}
		defer func() {
			if err := exec.Command("node", stack, "stop", dir).Run(); err != nil {
				test.Error(err)
			}
		}()
		var servers Object
		if Decode(manifest, &servers) != nil || !strings.HasPrefix(Str(servers["sales"]), "http://127.0.0.1:") {
			test.Fatal("无效模拟栈清单")
		}
		bridge, err := url.Parse(Str(servers["bridge"]))
		if err != nil || bridge.Hostname() != "127.0.0.1" || bridge.Scheme != "http" {
			test.Fatal("无效模拟网关")
		}
		proxy.Store(httputil.NewSingleHostReverseProxy(bridge))
		db, err := sql.Open("sqlite3", "file:"+filepath.Join(dir, "sales.sqlite")+"?mode=ro")
		if err != nil {
			test.Fatal(err)
		}
		defer db.Close()
		db.SetMaxOpenConns(1)
		state := func(orderID string) rejectionState {
			test.Helper()
			var result rejectionState
			result.submissions, result.patches = submissions.Load(), patches.Load()
			result.tables = rejectionDigest(test, db)
			if err := db.QueryRow("PRAGMA data_version").Scan(&result.version); err != nil {
				test.Fatal(err)
			}
			if err := db.QueryRow(`SELECT count(*), (SELECT coalesce(sum(last_seq), 0) FROM order_number_counters),
					(SELECT count(*) FROM order_resubmissions) FROM orders`).Scan(&result.orders, &result.sequence, &result.resubmissions); err != nil {
				test.Fatal(err)
			}
			if orderID != "" {
				if err := db.QueryRow(`SELECT state, return_revision FROM orders WHERE id=?`, orderID).Scan(&result.orderState, &result.revision); err != nil {
					test.Fatal(err)
				}
			}
			log, err := os.ReadFile(filepath.Join(dir, "mock.log"))
			if err != nil {
				test.Fatal(err)
			}
			result.additions = bytes.Count(log, []byte(`"path":"/webapi/v3/sale/contract/add"`))
			return result
		}
		jar, _ := cookiejar.New(nil)
		client := http.Client{Jar: jar, Timeout: 30 * time.Second}
		send := func(method, path, body, media string) (*http.Response, string) {
			test.Helper()
			req, err := http.NewRequest(method, Str(servers["sales"])+"/api/"+path, strings.NewReader(body))
			if err != nil {
				test.Fatal(err)
			}
			req.Header.Set("Content-Type", media)
			response, err := client.Do(req)
			if err != nil {
				test.Fatal(err)
			}
			defer response.Body.Close()
			raw, err := io.ReadAll(response.Body)
			if err != nil || response.Header.Get("Cache-Control") != "no-store" {
				test.Fatal(path, err, response.StatusCode)
			}
			return response, string(raw)
		}
		compare := func(name, method, path, body, media string, status int) {
			test.Helper()
			before := state("")
			response, raw := send(method, path, body, media)
			if response.Header.Get("Content-Type") == "application/json" {
				var data Object
				if Decode([]byte(raw), &data) != nil {
					test.Fatal(name, "无效 JSON")
				}
				if status == 200 && len(Objects(data["line_errors"])) == 0 {
					test.Fatal(name, "缺少行错误")
				}
				raw = jsonText(data)
			}
			result := response.Header.Get("Content-Type") + " " + raw

			if response.StatusCode != status || baseline[name] != result || state("") != before {
				test.Errorf("%s HTTP %d Rust=%q actual=%q", name, response.StatusCode, baseline[name], result)
			}
		}
		post := func(path, body, sample string) Object {
			test.Helper()
			var before rejectionState
			var orderID string
			if sample != "" {
				if strings.HasSuffix(path, "/resubmit") {
					orderID = strings.TrimSuffix(strings.TrimPrefix(path, "orders/"), "/resubmit")
				}
				before = state(orderID)
				if orderID != "" && (before.orderState != "returned" || before.revision != 1) {
					test.Fatalf("%s 缺少已退回的原单 %+v", sample, before)
				}
			}
			response, raw := send("POST", path, body, "application/json")
			if sample == "" {
				var result Object
				if response.StatusCode != 200 || Decode([]byte(raw), &result) != nil {
					test.Fatalf("%s HTTP %d %s", path, response.StatusCode, raw)
				}
				return result
			}

			after := state(orderID)
			status, prefix := 422, deserializePrefix
			want := baseline[sample]
			switch {
			case strings.HasSuffix(sample, "/manual-unknown"):
				want = strings.Replace(want, "`prices`, `gifts` at", "`prices`, `gifts`, `gift_details` at", 1)
			case strings.HasSuffix(sample, "/missing-items"), strings.HasPrefix(sample, "replay/orders/"), strings.HasPrefix(sample, "replay/direct/"):
				column := len(body)
				if strings.HasPrefix(sample, "replay/") || sample == "resubmit/missing-items" {
					column--
				}
				message, _, found := strings.Cut(want, " at line 1 column ")
				if !found {
					test.Fatal("历史错误缺少列号", sample)
				}
				want = message + " at line 1 column " + strconv.Itoa(column)
			}
			if strings.Contains(sample, "syntax-") {
				status, prefix = 400, syntaxPrefix
			}
			if response.StatusCode != status || response.Header.Get("Content-Type") != "text/plain; charset=utf-8" || !strings.HasPrefix(raw, prefix) || want != raw || before != after {
				test.Errorf("%s HTTP %d %s before=%+v after=%+v", sample, response.StatusCode, response.Header.Get("Content-Type"), before, after)
				if response.StatusCode == 422 || response.StatusCode == 400 {
					test.Errorf("%s expected=%q actual=%q", sample, want, raw)
				}
			}
			return nil
		}
		const media = "application/json"
		const invalidRole = `{"role":"staff","username":"new-member"}`
		compare("anonymous", "POST", "personnel/accounts", invalidRole, media, 401)
		post("auth/login", `{"username":"mock","password":"mock-password"}`, "")
		for _, path := range []string{"products?product_id=bad&customer_id=x", "products?customer_id=x&product_id=bad", "products?customer_id=x&customer_id=1", "products?customer_id=1&customer_id=1", "products?product_id=", "products?product_id=-9223372036854775809", "products?product_id=9223372036854775808", "products?%70roduct_id=%2Bx", "catalog", "catalog?kind=%E9%94%99", "orders?has_gifts=1", "orders?contract_status=invalid", "products/units", "logistics-companies?refresh=256"} {
			compare(path, "GET", path, "", media, 400)
		}
		for _, sample := range []struct {
			name, path, body string
			status           int
		}{
			{"quantity-first", "quote", `{"items":[{"quantity":null}],"request_id":"bad"}`, 422},
			{"uuid-first", "quote", `{"request_id":"bad","items":[{"quantity":null}]}`, 422},
			{"before-syntax", "quote", `{"remark":null,`, 422},
			{"case", "quote", `{"REQUEST_ID":"bad"}`, 422},
			{"trailing", "orders/a/actions", `"return" {}`, 400},
			{"action", "orders/a/actions", `"frobnicate"`, 422},
			{"empty", "quote", "", 400},
			{"eof", "quote", `{"items":[{`, 400},
			{"eof-value", "quote", `{"items":`, 400},
			{"colon", "quote", `{"items" []}`, 400},
			{"comma", "quote", `{"items":[{},]}`, 400},
			{"quoted", "quote", `{"remark":"bad\q"}`, 400},
			{"surrogate", "quote", `{"remark":"bad\ud800"}`, 400},
			{"invalid-hex", "quote", `{"remark":"bad\u00zz"}`, 400},
			{"leading-zero", "quote", `{"customer_id":01}`, 400},
			{"variant", "quote", `{"delivery_method":{"pickup":3}}`, 422},
			{"account-missing-position", "personnel/accounts", `["admin","name"]`, 422},
			{"order-missing-position", "quote", `["00112233445566778899aabbccddeeff",1,null,{},[]]`, 422},
			{"line-missing-source", "quote", `{"expected":{"lines":[[null,null,false,1,"a","a","a",0,1,1,0,false,false,null,null]]}}`, 422},
			{"role", "personnel/accounts", invalidRole, 422},
			{"role-null", "personnel/accounts", `{"role":null}`, 400},
			{"password", "personnel/accounts/customer/password", `{"password":null}`, 422},
			{"member", "admin/members", `{"Username":"alias"}`, 422},
			{"limit", "quote", `{}` + strings.Repeat(" ", (2<<20)-2), 422},
			{"over-limit", "quote", strings.Repeat(" ", (2<<20)+1), 413},
		} {
			compare(sample.name, "POST", sample.path, sample.body, media, sample.status)
		}
		compare("member-delete", "DELETE", "admin/members", `{"username":null}`, media, 422)
		compare("media", "POST", "quote", "{}", "text/plain", 415)
		const valid = `"customer_id":1,"header":{"invoice_type":"模拟票据","invoice_tax_rate":13},"items":[{"product_id":1,"quantity":10}]`
		post("quote", `{"request_id":"`+UUID()+`","customer_id":1,"header":[],"items":[[1,10]],"manual_terms":{"reason":"manual","prices":[],"gifts":[[2,1,null]]},"expected":{"customer_name":"","zhibang_name":"","address":"","rebate_bps":0,"total_cents":1000,"lines":[[null,null,false,1,"a","a","a",0,10,100,0,false,false,null,null,null]]}}`, "")
		quote := post("quote", `{"request_id":"`+UUID()+`",`+valid+`}`, "")
		input := func(fields string) string {
			return `{"request_id":"` + UUID() + `",` + fields + `,"expected":` + jsonText(quote) + `}`
		}
		draftID := UUID()
		response, saved := send("PUT", "order-drafts/"+draftID, `{"draft":{"customer_name":"模拟客户","address":"","remark":"",`+valid+`}}`, media)
		var draft Object
		if response.StatusCode != 200 || Decode([]byte(saved), &draft) != nil || Str(draft["revision"]) == "" {
			test.Fatal("保存草稿失败", response.StatusCode)
		}
		ref := jsonText(Object{"id": draftID, "revision": draft["revision"]})
		for _, invalid := range []struct{ name, field string }{{"delivery", `,"delivery_method":""`}, {"remark", `,"remark":null`}} {
			for _, route := range []string{"quote", "orders", "sales-contracts"} {
				post(route, input(valid+`,"draft":`+ref+invalid.field), route+"/bound-"+invalid.name)
			}
		}
		for _, invalid := range []struct{ name, fields string }{
			{"delivery-empty", valid + `,"delivery_method":""`},
			{"remark-null", valid + `,"remark":null`},
			{"quantity-null", strings.TrimSuffix(valid, "]") + `,{"product_id":1,"quantity":null}]`},
			{"quantity-string", strings.TrimSuffix(valid, "]") + `,{"product_id":1,"quantity":"2"}]`},
			{"product-decimal", strings.TrimSuffix(valid, "]") + `,{"product_id":1.5,"quantity":1}]`},
			{"quantity-overflow", `"items":[{"quantity":9223372036854775808}]`},
			{"quantity-negative-overflow", `"items":[{"quantity":-9223372036854775809}]`},
			{"quantity-middle", `"items":[{},{"quantity":1.5},{}]`},
			{"quantity-first", `"items":[{"quantity":1.5},{}]`},
			{"missing-items", `"customer_id":1`},
			{"items-null", `"items":null`},
			{"items-object", `"items":{}`},
			{"item-invalid", `"items":[null]`},
			{"unit-invalid", `"items":[{"unit_id":"1"}]`},
			{"header-null", `"header":null`},
			{"invoice-empty", `"header":{"invoice_plan":""}`},
			{"syntax-discount", `"header":{"discount_mode":null}`},
			{"syntax-delivery", `"delivery_method":3`},
			{"draft", `"draft":{"id":"bad"}`},
			{"draft-missing", `"draft":{}`},
			{"manual-price", `"manual_terms":{"prices":[{"price_cents":"2"}]}`},
			{"price-empty", valid + `,"manual_terms":{"reason":"manual","prices":[[]],"gifts":[]}`},
			{"price-short", valid + `,"manual_terms":{"reason":"manual","prices":[[1]],"gifts":[]}`},
			{"price-null", valid + `,"manual_terms":{"reason":"manual","prices":[[1,null]],"gifts":[]}`},
			{"syntax-price-long", valid + `,"manual_terms":{"reason":"manual","prices":[[1,100,null,  2]],"gifts":[]}`},
			{"gift-source-missing", valid + `,"manual_terms":{"reason":"manual","prices":[],"gifts":[[2,1]]}`},
			{"line-missing", `"expected":{"lines":[[]]}`},
			{"manual-gift", `"manual_terms":{"gifts":[{"product_id":1}]}`},
			{"manual-unknown", `"manual_terms":{"extra":true}`},
			{"expected-lines", `"expected":{"lines":[{"gift":null}]}`},
			{"expected-missing", `"expected":{}`},
			{"duplicate", valid + `,"\u0069tems":[]`},
			{"multiline", "\"remark\":\"中文\",\n  \"items\":[{\"quantity\":false}]"},
		} {
			for _, route := range []string{"quote", "orders", "sales-contracts"} {
				post(route, input(invalid.fields), route+"/"+invalid.name)
			}
			order := Obj(post("orders", input(valid), "")["order"])
			path := "orders/" + Str(order["id"])
			returned := Obj(post(path+"/actions", `"return"`, "")["order"])
			edit := `{"return_revision":` + jsonText(returned["return_revision"]) + `,"input":` + input(invalid.fields) + `}`
			post(path+"/resubmit", edit, "resubmit/"+invalid.name)
		}
		placed := input(valid)
		order := Obj(post("orders", placed, "")["order"])
		id := Str(order["id"])
		post("orders/"+id+"/actions", `"return"`, "")
		resubmit := "orders/" + id + "/resubmit"
		for _, fields := range []string{`"product_id":1`, `"product_id":1,"quantity":0`, `"product_id":1,"quantity":-1`, ""} {
			items := ""
			if fields != "" {
				items = "{" + fields + "}"
			}
			body := input(strings.Split(valid, `"items"`)[0] + `"items":[` + items + `]`)
			for _, path := range []string{"quote", "orders", "sales-contracts", resubmit} {
				status, data, name := 400, body, path
				if path == "quote" && fields != "" {
					status = 200
				}
				if path == resubmit {
					data, name = `{"return_revision":1,"input":`+body+`}`, "resubmit"
				}
				compare(name+"/business/"+fields, "POST", path, data, media, status)
			}
		}
		for _, field := range []string{`,"delivery_method":""`, `,"remark":null`} {
			post("orders", strings.TrimSuffix(placed, "}")+field+`}`, "replay/orders/"+field)
			post(resubmit, `{"return_revision":1,"input":`+input(valid+`,"draft":`+ref+field)+`}`, "bound/resubmit/"+field)
		}
		before := state(id)
		edit := input(valid + `,"remark":"","delivery_method":null`)
		updated := Obj(post(resubmit, `{"return_revision":1,"input":`+edit+`}`, "")["order"])
		after := state(id)
		if Str(updated["number"]) == "" || order["number"] != updated["number"] || before.orderState != "returned" || after.orderState != "pending" || after.revision != before.revision || after.resubmissions != before.resubmissions+1 || after.orders != before.orders || after.sequence != before.sequence || after.additions != before.additions {
			test.Fatalf("合法重提对照未按预期更新 %+v -> %+v", before, after)
		}
		test.Logf("合法重提对照 %+v -> %+v", before, after)
		before = state("")
		direct := input(valid)
		submitDirect := func(payload string) {
			test.Helper()
			prior := state("")
			var linked string
			for range 2 {
				response, raw := send("POST", "sales-contracts", payload, media)
				var result Object
				if response.StatusCode != 200 || Decode([]byte(raw), &result) != nil {
					test.Fatalf("直开 %d %s", response.StatusCode, raw)
				}
				order := Obj(result["order"])
				id := Str(order["zhibang_id"])
				if order["state"] != "approved" || id == "" || linked != "" && linked != id {
					test.Fatal("直开关联错误")
				}
				linked = id
			}
			current := state("")
			if current.additions != prior.additions+1 || current.submissions != prior.submissions+1 || current.patches != prior.patches+1 {
				test.Fatalf("直开次数异常 %+v -> %+v", prior, current)
			}
		}
		submitDirect(direct)
		for _, field := range []string{`,"delivery_method":""`, `,"remark":null`} {
			post("sales-contracts", strings.TrimSuffix(direct, "}")+field+`}`, "replay/direct/"+field)
			broken := strings.Replace(edit, `,"remark":"","delivery_method":null`, field, 1)
			compare("replay/resubmit/"+field, "POST", resubmit, `{"return_revision":1,"input":`+broken+`}`, media, 422)
		}
		for _, extra := range []string{`,"delivery_method":"pickup"`, `,"delivery_method":{"pickup":null}`, `,"delivery_method":"delivery","address":"模拟收货点","logistics_company":"顺丰速运"`, `,"remark":"","delivery_method":null`} {
			fields := strings.Replace(valid, `"quantity":10`, `"quantity":10,"unit_id":null,"Quantity":null`, 1) + extra + `,"unknown":{"remark":null}`
			body := `{"request_id":"` + UUID() + `",` + fields + `}`
			confirmed := post("quote", body, "")
			post("orders", strings.TrimSuffix(body, "}")+`,"expected":`+jsonText(confirmed)+`}`, "")
		}
		for _, price := range []string{`[1,100]`, `[1,100,null]`, `[1,100,"sale"]`} {
			test.Logf("手工调价 %s", price)
			fields := valid
			if strings.Contains(price, `"sale"`) {
				fields = strings.Replace(fields, `"quantity":10`, `"quantity":10,"row_key":"sale"`, 1)
			}
			fields += `,"manual_terms":{"reason":"manual","prices":[` + price + `],"gifts":[]}`
			checkAmount := func(snapshot Object) {
				test.Helper()
				lines := Objects(snapshot["lines"])
				if Int(snapshot["total_cents"]) != 1000 || len(lines) == 0 || Int(lines[0]["price_cents"]) != 100 || Int(lines[0]["quantity"]) != 10 {
					test.Fatalf("调价后金额不符 %v", snapshot["total_cents"])
				}
			}
			body := func() string { return `{"request_id":"` + UUID() + `",` + fields + `}` }
			before := state("")
			priced := post("quote", body(), "")
			checkAmount(priced)
			if state("") != before {
				test.Fatal("试算产生副作用")
			}
			expected := Obj(priced["manual_terms"])
			var prices []any
			if Decode([]byte(`[`+price+`]`), &prices) != nil || expected == nil {
				test.Fatal("缺少手工条款")
			}
			expected["prices"] = prices
			submit := func(path string) Object {
				test.Helper()
				payload := strings.TrimSuffix(body(), "}") + `,"expected":` + jsonText(priced) + `}`
				if strings.HasSuffix(path, "/resubmit") {
					payload = `{"return_revision":1,"input":` + payload + `}`
				}
				view := post(path, payload, "")
				order := Obj(view["order"])
				checkAmount(Obj(view["snapshot"]))
				if Int(order["total_cents"]) != 1000 || Str(order["number"]) == "" {
					test.Fatal(path, "订单金额或单号不符")
				}
				after := state("")
				replays := []string{payload}
				if price == `[1,100]` {
					replays = append(replays, strings.ReplaceAll(payload, price, `[1,100,null]`))
				}
				for _, replay := range replays {
					repeated := Obj(post(path, replay, "")["order"])
					if repeated["id"] != order["id"] || repeated["number"] != order["number"] || state("") != after {
						test.Fatal(path, "重放改变了订单或重复提交")
					}
				}
				return order
			}
			placed := submit("orders")
			path := "orders/" + Str(placed["id"])
			post(path+"/actions", `"return"`, "")
			updated := submit(path + "/resubmit")
			if updated["number"] != placed["number"] || updated["state"] != "pending" {
				test.Fatal("重提未沿用原单号")
			}
			submitDirect(strings.TrimSuffix(body(), "}") + `,"expected":` + jsonText(priced) + `}`)
			after := state("")
			if after.orders != before.orders+2 || after.sequence != before.sequence+2 || after.resubmissions != before.resubmissions+1 {
				test.Fatalf("调价提交计数异常 %+v -> %+v", before, after)
			}
		}
	})
}
