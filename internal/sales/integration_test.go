package sales

import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestJSONErrors(test *testing.T) {
	app := coreApp(test)
	handler, err := app.Handler(RegisterCore)
	if err != nil {
		test.Fatal(err)
	}
	for _, sample := range []struct {
		body, media string
		status      int
		message     string
	}{
		{"{}", "text/plain", 415, "Expected request with `Content-Type: application/json`"},
		{"{}", "application/json", 422, "Failed to deserialize the JSON body into the target type: missing field `username` at line 1 column 2"},
		{"{", "application/json", 400, "Failed to parse the request body as JSON: EOF while parsing an object at line 1 column 1"},
		{"x", "application/json", 400, "Failed to parse the request body as JSON: expected value at line 1 column 1"},
	} {
		req := httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(sample.body))
		req.Header.Set("Content-Type", sample.media)
		writer := httptest.NewRecorder()
		handler.ServeHTTP(writer, req)
		if writer.Code != sample.status || writer.Body.String() != sample.message || writer.Header().Get("Cache-Control") != "no-store" {
			test.Fatal(writer.Code, writer.Body.String())
		}
	}
}

func TestDocumentedRoutes(test *testing.T) {
	app := coreApp(test)
	data, err := os.ReadFile("../../docs/go-parity.md")
	if err != nil {
		test.Fatal(err)
	}
	modules := map[string]Register{"主干": RegisterCore, "A": RegisterCatalog, "B": RegisterContract, "C": RegisterPolicy, "D": RegisterImport, "E": RegisterReport}
	routes := map[string]Routes{}
	for name, register := range modules {
		routes[name] = Routes{}
		if err := register(app, routes[name]); err != nil {
			test.Fatal(err)
		}
	}
	entries := regexp.MustCompile("(?m)^\\|([^|]+)\\|([A-Z,]+)\\|`(/[^`]+)`\\|$").FindAllStringSubmatch(string(data), -1)
	var count int
	for _, entry := range entries {
		name, path := entry[1], entry[3]
		for _, method := range strings.Split(entry[2], ",") {
			count++
			if path == "/manual/" {
				continue
			}
			pattern := method + " " + strings.ReplaceAll(path, "{*filename}", "{filename...}")
			if routes[name][pattern] == nil {
				test.Errorf("%s 缺失 %s", name, pattern)
			}
			delete(routes[name], pattern)
		}
	}
	if count != 96 {
		test.Fatal(count)
	}
	for name, extra := range routes {
		for path := range extra {
			test.Errorf("%s 未记录 %s", name, path)
		}
	}
}

func TestFreightImportHTTP(test *testing.T) {
	app := coreApp(test)
	call := demoHTTP(test, app)
	const base = "/api/admin/freight/import/"
	template := call("GET", base+"template", "", 200)
	if template.Body.String() != importFreightTemplate {
		test.Fatal(template.Body.String())
	}
	body := jsonText(Object{"content": "customer_code,customer_name,product_code,product_name,unit_price\nC001,,DEMO-001,,0.01\nC001,,DEMO-002,,123.45\n"})
	preview := call("POST", base+"preview", body, 200)
	if !strings.Contains(preview.Body.String(), `"new":2`) {
		test.Fatal(preview.Body.String())
	}
	oldBody := jsonText(Object{"content": "customer_code,customer_name,product_code,product_name,unit_name,unit_price\nC001,,DEMO-001,,箱,0.01\n"})
	call("POST", base+"preview", oldBody, 400)
	if _, err := app.DB.Exec(`CREATE TRIGGER fail_second BEFORE INSERT ON customer_product_freight WHEN NEW.product_id=2 BEGIN SELECT RAISE(ABORT,'second row'); END`); err != nil {
		test.Fatal(err)
	}
	var previewBody Object
	if err := Decode(preview.Body.Bytes(), &previewBody); err != nil {
		test.Fatal(err)
	}
	confirmed := jsonText(Object{"content": "customer_code,customer_name,product_code,product_name,unit_price\nC001,,DEMO-001,,0.01\nC001,,DEMO-002,,123.45\n", "preview_token": previewBody["preview_token"]})
	call("POST", base+"confirm", confirmed, 500)
	var count int
	if err := app.DB.QueryRow("SELECT count(*) FROM customer_product_freight").Scan(&count); err != nil || count != 0 {
		test.Fatal(count, err)
	}
	if _, err := app.DB.Exec(`DROP TRIGGER fail_second`); err != nil {
		test.Fatal(err)
	}
	responses := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { responses <- call("POST", base+"confirm", confirmed, 0) }()
	}
	var created, skipped, stale int
	for range 2 {
		response := <-responses
		if response.Code == 409 {
			stale++
			if !strings.Contains(response.Body.String(), "预检后数据已发生变化") {
				test.Fatal(response.Body.String())
			}
			continue
		}
		var result Object
		if err := Decode(response.Body.Bytes(), &result); err != nil || response.Code != 200 {
			test.Fatal(response.Body.String(), err)
		}
		created += int(Int(result["created"]))
		skipped += int(Int(result["skipped"]))
	}
	if created != 2 || skipped != 0 || stale != 1 {
		test.Fatal(created, skipped, stale)
	}
	if err := app.DB.QueryRow(`SELECT sum(unit_cents) FROM customer_product_freight`).Scan(&count); err != nil || count != 12346 {
		test.Fatal(count, err)
	}
}

func demoHTTP(test *testing.T, app *App) func(string, string, string, int) *httptest.ResponseRecorder {
	test.Helper()
	hash, err := hashPassword("demo-sales-admin")
	if err != nil {
		test.Fatal(err)
	}
	app.Auth.hash = hash
	handler, err := app.Router()
	if err != nil {
		test.Fatal(err)
	}
	var cookie *http.Cookie
	call := func(method, path, body string, status int) *httptest.ResponseRecorder {
		test.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if method != "GET" && method != "HEAD" && strings.HasPrefix(path, "/api/admin/") {
			req.Header.Set(PolicySchemaHeader, PolicySchemaVersion)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		writer := httptest.NewRecorder()
		handler.ServeHTTP(writer, req)
		if status != 0 && writer.Code != status {
			test.Fatalf("%s %s %d %s", method, path, writer.Code, writer.Body.String())
		}
		return writer
	}
	call("GET", "/api/admin/rules", "", 401)
	login := call("POST", "/api/auth/login", `{"username":"admin","password":"demo-sales-admin"}`, 200)
	cookie = login.Result().Cookies()[0]
	return call
}

func TestPolicyHTTP(test *testing.T) {
	app := coreApp(test)
	call := demoHTTP(test, app)
	if body := call("GET", "/api/admin/rules", "", 500).Body.String(); body != `{"error":"数据库操作失败"}` {
		test.Fatal(body)
	}
	body := `{"product_id":1,"rebates":[{"type_id":1,"op":"save","expected":null,"value":{"rate_bps":300,"enabled":true}}],"freights":[{"expected_revision":null,"expected_unit_cents":null,"unit_cents":125}]}`
	call("PUT", "/api/admin/customer-policies/1", body, 200)
	call("PUT", "/api/admin/customer-policies/1", body, 409)
	call("PUT", "/api/admin/customer-policies/1", `{"product_id":1,"freights":[{"unit_id":1,"expected_revision":null,"expected_unit_cents":null,"unit_cents":125}]}`, 400)
	input := Object{"request_id": UUID(), "customer_id": 1, "header": Object{"invoice_type": "不开票", "invoice_tax_rate": 0}, "items": []Object{{"product_id": 1, "quantity": 2, "freight_unit_cents": 75}}}
	var expected Object
	if err := Decode(call("POST", "/api/quote", jsonText(input), 200).Body.Bytes(), &expected); err != nil {
		test.Fatal(err)
	}
	if Int(expected["freight_cents"]) != 150 || Int(expected["total_cents"]) != 18400 || Int(expected["rebate_cents"]) != 552 {
		test.Fatal(expected)
	}
	input["expected"] = expected
	for range 2 {
		call("POST", "/api/orders", jsonText(input), 200)
	}
	var count int
	if err := app.DB.QueryRow(`SELECT count(*) FROM freight_manual_entries WHERE order_id=? AND quantity=2 AND unit_cents=75`, input["request_id"]).Scan(&count); err != nil || count != 1 {
		test.Fatal(count, err)
	}
}

func TestAdvancedSettingsHTTP(test *testing.T) {
	app := coreApp(test)
	app.Mode = "zhibang"
	options := launch{"--zhibang-url": "http://127.0.0.1:1"}
	var err error
	app.Settings, err = options.settings(app.DB)
	if err != nil {
		test.Fatal(err)
	}
	call := demoHTTP(test, app)
	const base = "/api/admin/zhibang-settings"
	const advanced = base + "/advanced"
	checkWrite := func(enabled bool) {
		test.Helper()
		response := call("GET", "/api/auth/session", "", 200)
		if !strings.Contains(response.Body.String(), `"contract_write_configured":`+jsonText(enabled)) {
			test.Fatal(response.Body.String())
		}
	}
	checkWrite(true)
	bad := call("PUT", advanced, `{"ZHIBANG_CONTRACT_LIST_FIELDS":"{\"number\":\"a\",\"customer\":\"a\",\"id\":\"c\"}"}`, 400)
	if bad.Body.String() != `{"error":"智邦合同列表列 ID 须非空且互不相同"}` {
		test.Fatal(bad.Body.String())
	}
	if response := call("GET", advanced, "", 200); !strings.Contains(response.Body.String(), `"overrides":{}`) {
		test.Fatal("invalid settings persisted")
	}
	call("PUT", advanced, `{"ZHIBANG_CONTRACT_WRITE":null}`, 200)
	if response := call("GET", advanced, "", 200); !strings.Contains(response.Body.String(), `"overrides":{"ZHIBANG_CONTRACT_WRITE":null}`) {
		test.Fatal("null override missing")
	}
	checkWrite(true)
	call("PUT", base, `{"url":"http://127.0.0.1:2"}`, 200)
	checkWrite(false)
	app.Settings, err = options.settings(app.DB)
	if err != nil || app.Settings["ZHIBANG_URL"] != "http://127.0.0.1:2" {
		test.Fatal("stored URL missing", err)
	}
	if _, ok := app.Settings["ZHIBANG_CONTRACT_WRITE"]; ok {
		test.Fatal("null override did not disable writes")
	}
	call = demoHTTP(test, app)
	checkWrite(false)
}

func TestHTTPExtractorParity(test *testing.T) {
	call := demoHTTP(test, coreApp(test))
	for _, sample := range []struct {
		method, path, body string
		status             int
		message, allow     string
	}{
		{"GET", "/api/nope", "", 404, "", ""},
		{"GET", "/api/catalog?kind=staff", "", 400, "Failed to deserialize query string: kind: unknown variant `staff`, expected one of `customers`, `products`, `categories`", ""},
		{"POST", "/api/orders/a/actions", `"unknown"`, 422, deserializePrefix + "unknown variant `unknown`, expected one of `approve`, `return`, `cancel` at line 1 column 9", ""},
		{"POST", "/api/quote", `{"request_id":"00112233445566778899aabbccddeeff","customer_id":1,"items":[],"manual_terms":{"reason":"a","prices":[]}}`, 422, deserializePrefix + "manual_terms: missing field `gifts` at line 1 column 117", ""},
		{"PUT", "/api/order-drafts/00112233445566778899aabbccddeeff", `{"draft":{"customer_id":1,"items":[]}}`, 422, deserializePrefix + "draft: missing field `customer_name` at line 1 column 37", ""},
		{"POST", "/api/nope", "", 405, "", "GET,HEAD"},
		{"DELETE", "/api/orders", "", 405, "", "GET,HEAD,POST"},
		{"GET", "/api/products?customer_id=x", "", 400, "Failed to deserialize query string: customer_id: invalid digit found in string", ""},
		{"GET", "/api/order-drafts/x", "", 400, "Invalid URL: Cannot parse `id` with value `x`: UUID parsing failed: invalid character: found `x` at 0", ""},
		{"POST", "/api/quote", `{"request_id":"bad"}`, 422, deserializePrefix + "request_id: UUID parsing failed: invalid length: found 3 at line 1 column 19", ""},
		{"POST", "/api/quote", `{"request_id":"00112233445566778899aabbccddeeff","customer_id":1,"items":[]}`, 400, `{"error":"商品明细须为 1 至 100 行"}`, ""},
		{"POST", "/api/quote", `{"request_id":"00112233-4455-6677-8899-aabbccddeeff","customer_id":1,"items":[{"product_id":1,"quantity":1.5}]}`, 422, deserializePrefix + "items[0].quantity: invalid type: floating point `1.5`, expected i64 at line 1 column 108", ""},
		{"POST", "/api/quote", `{"request_id":"00112233-4455-6677-8899-aabbccddeeff","customer_id":1,"items":[{"product_id":1,"quantity":1},{"product_id":2,"quantity":1.5}]}`, 422, deserializePrefix + "items[1].quantity: invalid type: floating point `1.5`, expected i64 at line 1 column 138", ""},
		{"POST", "/api/quote", `{"request_id":"00112233-4455-6677-8899-aabbccddeeff","customer_id":1,"items":[],"manual_terms":{"reason":"x","prices":[{"product_id":1,"price_cents":1.5}],"gifts":[]}}`, 422, deserializePrefix + "manual_terms.prices[0].price_cents: invalid type: floating point `1.5`, expected i64 at line 1 column 152", ""},
	} {
		response := call(sample.method, sample.path, sample.body, sample.status)
		if response.Body.String() != sample.message || response.Header().Get("Allow") != sample.allow {
			test.Errorf("%s: %s %s", sample.path, response.Body.String(), response.Header().Get("Allow"))
		}
	}
	call("HEAD", "/api/admin/rebate-types", "", 200)
}

func TestPersonnelExtraction(test *testing.T) {
	app := coreApp(test)
	handler, err := app.Router()
	if err != nil {
		test.Fatal(err)
	}
	for _, user := range []Identity{{}, {Username: "staff"}, {Username: "finance", ReviewFinance: true}, {Username: "customer", CustomerID: 1}, {Username: "admin", Admin: true}} {
		login := httptest.NewRecorder()
		app.Auth.change(login, httptest.NewRequest("GET", "/", nil), &user)
		for _, role := range []string{"staff", "review_finance"} {
			body := `{"role":"` + role + `","username":"new-account"}`
			req := httptest.NewRequest("POST", "/api/personnel/accounts", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			if user.Username != "" {
				req.AddCookie(login.Result().Cookies()[0])
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			status, count := 403, 0
			switch {
			case user.Username == "":
				status = 401
			case role == "staff":
				status = 422
				if response.Body.String() != deserializePrefix+"role: unknown variant `staff`, expected one of `admin`, `review_finance`, `customer` at line 1 column 15" {
					test.Fatal(response.Body.String())
				}
			case user.Admin:
				status, count = 201, 1
			}
			var actual int
			if err := app.DB.QueryRow(`SELECT count(*) FROM accounts WHERE username='new-account'`).Scan(&actual); err != nil || actual != count || response.Code != status {
				test.Fatal(user.Username, role, response.Code, response.Body.String(), actual, err)
			}
		}
	}
}

func TestDraftUUIDForms(test *testing.T) {
	call := demoHTTP(test, coreApp(test))
	id := UUID()
	path := "/api/order-drafts/"
	draft := Object{"draft": Object{"customer_id": 1, "customer_name": "模拟", "address": "", "remark": "", "items": []Object{{"product_id": 1, "quantity": 1}}}}
	var saved Object
	for _, form := range []string{strings.ReplaceAll(id, "-", ""), "urn:uuid:" + id} {
		if err := Decode(call("PUT", path+form, jsonText(draft), 200).Body.Bytes(), &saved); err != nil || saved["id"] != id {
			test.Fatal(saved, err)
		}
		draft["revision"] = strings.ReplaceAll(Str(saved["revision"]), "-", "")
	}
	input := Object{"request_id": UUID(), "customer_id": 1, "header": Object{"invoice_type": "不开票", "invoice_tax_rate": 0}, "items": []Object{{"product_id": 1, "quantity": 1}}, "draft": Object{"id": "{" + id + "}", "revision": draft["revision"]}}
	var quote Object
	if err := Decode(call("POST", "/api/quote", jsonText(input), 200).Body.Bytes(), &quote); err != nil {
		test.Fatal(err)
	}
	input["expected"] = quote
	call("POST", "/api/orders", jsonText(input), 200)
	input["draft"] = Object{"id": id, "revision": saved["revision"]}
	call("POST", "/api/orders", jsonText(input), 200)
	call("GET", path+id, "", 404)
}
