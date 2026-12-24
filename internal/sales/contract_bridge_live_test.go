package sales

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"regexp"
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
				"auxiliary_unit":"AssistUnit","auxiliary_quantity":"AssistNum","warehouse":"WarehouseName",
				"storage_location":"LocationName","outbound_method":"DeliveryMethod","points":"Points",
				"business_type":"sysIcusIInheritIdIidI4102","discount_policy":"sysIcusIInheritIdIidI4089","base_quantity":"sysIcusIInheritIdIidI4637",
				"freight_unit":"sysIcusIInheritIdIidI4090","freight_total":"sysIcusIInheritIdIidI4091","rebate_unit":"sysIcusIInheritIdIidI4092",
				"rebate_total":"sysIcusIInheritIdIidI4093","receipt_amount":"sysIcusIInheritIdIidI4103","freight_pay_mode":"sysIcusIInheritIdIidI4088","logistics_company":"sysIcusIInheritIdIidI4023"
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
	_, err = app.Catalog.Login(t.Context(), "mock", "mock-password")
	if err != nil {
		t.Fatal(err)
	}
	for _, customer := range []int{1, 2} {
		input := Object{"request_id": UUID(), "customer_id": customer, "header": Object{"invoice_type": "模拟业务票据", "invoice_tax_rate": 13}, "items": []Object{{"product_id": 1, "quantity": 10}}}
		input["expected"] = call("mirror", "/api/quote", input, 200)
		created := call("mirror", "/api/orders", input, 200)
		path := "/api/orders/" + Str(Obj(created["order"])["id"])
		var linked string
		for range 2 {
			call("mirror", path+"/actions", "approve", 200)
			order := Obj(call("mirror", path, nil, 200)["order"])
			id := Str(order["zhibang_id"])
			if order["state"] != "approved" || id == "" || linked != "" && linked != id || order["zhibang_number"] != Obj(created["order"])["number"] {
				t.Fatal("合同关联错误")
			}
			linked = id
		}
	}
}

func TestVerifiedContractDirectReplay(t *testing.T) {
	for _, drop := range []bool{false, true} {
		env := newWiringRealHTTPEnv(t, true, Object{"business_type": contractBusiness, "discount_policy": contractDiscount}, wiringSplitPolicy{})
		input, err := env.preparedInput(shippingOwner(), shippingOrderInput(nil, "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		saves := 0
		env.catalog.onPatch = func() {
			saves++
			if drop {
				for _, row := range Objects(env.catalog.contract["contractlist"]) {
					delete(row, contractDiscount)
				}
			}
		}
		for range 2 {
			_, err = env.app.createOrder(t.Context(), shippingOwner(), input, true)
			if (err != nil) != drop {
				t.Fatalf("drop=%t: %v", drop, err)
			}
			var links, events, rebates int
			if err := env.db.QueryRow(`SELECT (SELECT count(*) FROM contract_exports WHERE zhibang_id IS NOT NULL),(SELECT count(*) FROM order_events WHERE action='approved'),(SELECT count(*) FROM rebate_entries)`).Scan(&links, &events, &rebates); err != nil {
				t.Fatal(err)
			}
			want := int(boolInt(!drop))
			if len(env.catalog.added) != 1 || saves != 1 || links != want || events != want || rebates != want {
				t.Fatal(drop, len(env.catalog.added), saves, links, events, rebates)
			}
		}
	}
}
