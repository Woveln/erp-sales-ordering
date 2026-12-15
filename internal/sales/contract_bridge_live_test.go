package sales

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestContractMockParity(t *testing.T) {
	manifest := os.Getenv("CONTRACT_TEST_STACK_MANIFEST")
	if manifest == "" {
		t.Skip("未提供 mock/e2e-stack.mjs 的本地模拟栈清单")
	}
	raw, err := os.ReadFile(manifest)
	var stack Object
	if err != nil || Decode(raw, &stack) != nil {
		t.Fatal("无法读取本地模拟栈清单", err)
	}
	local := regexp.MustCompile(`^http://127\.0\.0\.1:[0-9]+$`)
	for _, key := range []string{"bridge", "mirror", "mock"} {
		if !local.MatchString(Str(stack[key])) {
			t.Fatal("仅允许本地模拟栈")
		}
	}
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 45 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	call := func(server, path string, data any, expected int) Object {
		t.Helper()
		method := "GET"
		var body []byte
		if data != nil {
			method = "POST"
			body, _ = json.Marshal(data)
		}
		request, err := http.NewRequestWithContext(t.Context(), method, Str(stack[server])+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		result, _ := io.ReadAll(response.Body)
		var decoded Object
		if response.StatusCode != expected || len(result) > 0 && Decode(result, &decoded) != nil {
			t.Fatalf("%s: %d %s", path, response.StatusCode, result)
		}
		return decoded
	}
	db, err := OpenDB(t.TempDir() + "/go.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	app := &App{DB: db, Mode: "zhibang", Settings: map[string]string{
		"ZHIBANG_URL": Str(stack["bridge"]), "ZHIBANG_BRIDGE_TOKEN": "mock-bridge-token",
		"ZHIBANG_CATALOG_FIELDS":         `{"customer_id":"customer_id","customer_name":"customer_name","product_id":"ord","product_code":"product_code","product_name":"product_name","unit":"unit","price":"price","unit_id":"unitjb","unit_names":"units","unit_prices":"unitPrices"}`,
		"ZHIBANG_CONTRACT_LIST_FIELDS":   `{"number":"htbh","customer":"CompanyName","id":"ord"}`,
		"ZHIBANG_CONTRACT_POLICY_FIELDS": `{"rebate_amount":"!B__SysCusmf_0_11001_9001_0","gift_summary":"!B__SysCusmf_0_11001_9002_0","freight_amount":"!B__SysCusmf_0_11001_9003_0","freight_mode":"!B__SysCusmf_0_11001_9004_0"}`,
		"ZHIBANG_CONTRACT_WRITE": `{
			"sort_name":"产品销售","status_name":"生效执行中","currency":"人民币","payment_status":0,"payback_mode":1,
			"invoice_status":3,"invoice_mode":0,"deferred_invoice_mode":1,"detail_total":"Money1","detail_price":"priceAfterTax",
			"detail_unit":"UnitName","detail_discount":"Concessions","contract_list_json_text":true,
			"invoice_options":[{"name":"模拟业务票据","label":"模拟业务票据 13.00%","api_name":"模拟业务票据","rate":13}],
			"header_fields":{"department":"DepartmentName","salesperson":"SalesPersonName","recipient":"DeliveryRecipient","recipient_phone":"DeliveryPhone"},
			"detail_fields":{
				"auxiliary_unit":"AssistUnitName","auxiliary_quantity":"AssistNum","warehouse":"WarehouseName",
				"storage_location":"LocationName","outbound_method":"DeliveryMethod","points":"Points",
				"business_type":"sysIcusIInheritIdIidI4102","discount_policy":"sysIcusIInheritIdIidI4089","base_quantity":"sysIcusIInheritIdIidI4637",
				"freight_unit":"sysIcusIInheritIdIidI4090","freight_total":"sysIcusIInheritIdIidI4091","rebate_unit":"sysIcusIInheritIdIidI4092",
				"rebate_total":"sysIcusIInheritIdIidI4093","freight_pay_mode":"sysIcusIInheritIdIidI4088","logistics_company":"sysIcusIInheritIdIidI4023"
			}
		}`,
		"ZHIBANG_SHIPMENT_FIELDS": `{"id":"shipment_id","number":"shipment_number","actual_date":"actual_date","line_id":"line_id","line_contract_id":"contract_id","product_code":"product_code","product_name":"product_name","unit":"unit","quantity":"quantity"}`,
	}}
	routes := Routes{}
	if err = RegisterCatalog(app, routes); err != nil {
		t.Fatal(err)
	}
	if err = RegisterContract(app, routes); err != nil {
		t.Fatal(err)
	}
	call("mirror", "/api/auth/login", Object{"username": "mock", "password": "mock-password"}, 200)
	token, err := app.Catalog.Login(t.Context(), "mock", "mock-password")
	if err != nil {
		t.Fatal(err)
	}
	user := Identity{Username: "mock", Token: token, Admin: true}
	for _, tc := range []struct {
		remark   string
		status   int
		customer int64
	}{{"MOCK-SHUFFLE-DETAILS", 200, 2}, {"MOCK-SKIP-4637", 409, 2}, {"", 200, 1}} {
		input := Object{"request_id": UUID(), "customer_id": tc.customer, "header": Object{"invoice_type": "模拟业务票据", "invoice_tax_rate": 13}, "items": []Object{{"product_id": 1, "quantity": 3, "unit_id": 6}, {"product_id": 1, "quantity": 2, "unit_id": 7, "business_type": "赠送"}}, "remark": tc.remark}
		input["expected"] = call("mirror", "/api/quote", input, 200)
		created := call("mirror", "/api/orders", input, 200)
		id := Str(Obj(created["order"])["id"])
		approved := call("mirror", "/api/orders/"+id+"/actions", "approve", tc.status)
		stored := Obj(call("mirror", "/api/orders/"+id, nil, 200)["order"])
		want := Obj(call("mock", "/__test/last-contract-add", nil, 200)["body"])
		snapshot := Obj(created["snapshot"])
		products, err := app.Catalog.Products(t.Context(), tc.customer, []int64{1}, false)
		if err != nil || len(products) != 1 {
			t.Fatal(err)
		}
		lines := Objects(snapshot["lines"])
		for _, line := range lines {
			delete(line, "base_quantity")
			delete(line, "base_unit_name")
			delete(line, "purchase_main_quantity")
		}
		if err = app.Contract.FillBase(t.Context(), map[int64]Object{1: products[0]}, lines); err != nil {
			t.Fatal(err)
		}
		if lines[0]["base_quantity"] != "2.123456789123000001" || lines[1]["base_quantity"] != "2" {
			t.Fatal(lines)
		}
		saved, _ := json.Marshal(snapshot)
		number := Str(stored["number"]) + "-GO-" + id[:8]
		if _, err = db.Exec(`INSERT INTO orders(id,number,customer_id,state,created_at,snapshot,total_cents,remark,request_body) VALUES(?,?,?,'pending',?,?,?,?,'{}')`, id, number, tc.customer, Timestamp(), string(saved), Int(snapshot["total_cents"]), tc.remark); err != nil {
			t.Fatal(err)
		}
		revision := int64(0)
		_, err = app.Contract.Submit(t.Context(), user, id, &revision)
		if tc.status == 200 && err != nil || tc.status == 409 && (contractStatus(err) != 409 || !strings.Contains(err.Error(), "4637") || Str(approved["error"]) != err.Error()) {
			t.Fatalf("%s HTTP %v Submit %v", tc.remark, approved["error"], err)
		}
		order, err := ReadOrder(t.Context(), db, id, user)
		if err != nil || order["state"] != stored["state"] || (order["zhibang_id"] == nil) != (stored["zhibang_id"] == nil) || order["contract_submitted"] != stored["contract_submitted"] {
			t.Fatal(err, order, stored)
		}
		got := Obj(call("mock", "/__test/last-contract-add", nil, 200)["body"])
		if got["HTId"] != number {
			t.Fatal("missing add")
		}
		for _, body := range []Object{got, want} {
			body["Title"] = strings.ReplaceAll(Str(body["Title"]), Str(body["HTId"]), "<id>")
			delete(body, "HTId")
			body["contractList"] = contractSentItems(body)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Go %+v Rust %+v", got, want)
		}
		if tc.status == 200 {
			service := app.Contract.(*contractService)
			err = service.sync(t.Context(), id, number, Str(order["zhibang_id"]))
			if tc.customer == 1 && err != nil || tc.customer == 2 && contractStatus(err) != 502 {
				t.Fatal("shipment", err)
			}
			var entries, issue *string
			if err = db.QueryRow(`SELECT entries,issue FROM fulfillment_snapshots WHERE order_id=? AND section='shipment'`, id).Scan(&entries, &issue); err != nil {
				t.Fatal(err)
			}
			if tc.customer == 1 && (entries == nil || !strings.Contains(*entries, `"quantity_millis":2500`) || issue != nil) || tc.customer == 2 && (entries != nil || issue == nil || *issue != "incomplete") {
				t.Fatal("unexpected shipment snapshot")
			}
		}
		t.Logf("%q customer=%d status=%d state=%s linked=%t", tc.remark, tc.customer, tc.status, order["state"], order["zhibang_id"] != nil)
	}
}
