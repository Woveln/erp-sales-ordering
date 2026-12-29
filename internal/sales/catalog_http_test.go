package sales

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

const catalogTestFields = `{"customer_id":"customer_id","customer_name":"customer_name","customer_code":"customer_code","customer_category":"customer_category","customer_salesperson":"customer_salesperson","address":"address","customer_detail_code":"code","customer_detail_address":"where","product_id":"ord","product_name":"product_name","product_code":"product_code","unit":"unit","price":"price","unit_id":"unitjb","unit_names":"units","unit_prices":"unitPrices"}`
const catalogTestCustomers = `{"body":{"source":{"table":{"cols":[{"id":"customer_id"},{"id":"customer_name"},{"id":"customer_category"},{"id":"customer_code"},{"id":"customer_salesperson"}],"rows":[[{"val":"1"},{"value":"模拟客户"},"分销","C1","客户销售员"]],"page":{"total":"1"}}}}}`
const catalogTestProducts = `{"data":{"source":{"table":{"cols":[{"id":"ord"},{"id":"product_name"},{"id":"product_code"},{"id":"unit"},{"id":"unitjb"},{"id":"units"},{"id":"unitPrices"}],"rows":[[2,"商品二","P2","",7,"{\"7\":\"箱\",\"8\":\"件\"}",{"8":"2.340"}],[1,"商品一","P1","箱",7,{"7":"箱"},{"7":0}],[3,"商品三"," ","箱",7,{},{}]],"page":{"recordcount":3}}}}}`

func catalogFixture(test *testing.T, handler http.HandlerFunc) (*catalogService, Routes) {
	test.Helper()
	db, err := OpenDB(filepath.Join(test.TempDir(), "catalog.sqlite"))
	if err != nil {
		test.Fatal(err)
	}
	test.Cleanup(func() { db.Close() })
	app := &App{Mode: "demo", DB: db}
	if handler != nil {
		server := httptest.NewServer(handler)
		test.Cleanup(server.Close)
		app.Mode = "zhibang"
		app.Settings = map[string]string{"ZHIBANG_URL": server.URL, "ZHIBANG_CATALOG_FIELDS": catalogTestFields, "ZHIBANG_BRIDGE_TOKEN": "fixture"}
	}
	routes := Routes{}
	if err := RegisterCatalog(app, routes); err != nil {
		test.Fatal(err)
	}
	return app.Catalog.(*catalogService), routes
}

func catalogHTTP(test *testing.T, routes Routes, user Identity, method, path, body string, status int) any {
	test.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	writer := httptest.NewRecorder()
	req.Pattern = method + " " + req.URL.Path
	err := extractQuery(req)
	if err == nil {
		err = routes[req.Pattern](writer, req, user)
	}
	if status != 200 {
		var api *APIError
		if !errors.As(err, &api) || api.Status != status {
			test.Fatalf("%s expected %d got %v", path, status, err)
		}
		return api.Message
	}
	if err != nil {
		test.Fatalf("%s: %v", path, err)
	}
	var result any
	if err := Decode(writer.Body.Bytes(), &result); err != nil {
		test.Fatal(err)
	}
	return result
}

func TestCatalogDemoAndRoles(test *testing.T) {
	service, routes := catalogFixture(test, nil)
	if len(routes) != 14 {
		test.Fatal(len(routes))
	}
	staff, customer := Identity{}, Identity{CustomerID: 1}
	for _, path := range []string{"/api/business-type-options", "/api/logistics-companies", "/api/price-schemes", "/api/catalog?kind=categories", "/api/admin/zhibang-settings"} {
		catalogHTTP(test, routes, customer, "GET", path, "", 403)
	}
	catalogHTTP(test, routes, customer, "GET", "/api/customers?customer_id=2", "", 404)
	catalogHTTP(test, routes, customer, "GET", "/api/products?customer_id=2", "", 404)
	rows := Objects(catalogHTTP(test, routes, customer, "GET", "/api/customers", "", 200))
	if len(rows) != 1 || rows[0]["category"] != nil || rows[0]["code"] != nil {
		test.Fatal(rows)
	}
	rows = Objects(catalogHTTP(test, routes, staff, "GET", "/api/catalog?kind=customers&search=c001%20经销&selected=3", "", 200))
	if len(rows) != 2 || rows[1]["id"] != "3" {
		test.Fatal(rows)
	}
	rows = Objects(catalogHTTP(test, routes, staff, "GET", "/api/products?customer_id=1&product_id=1", "", 200))
	if len(rows) != 1 || Int(rows[0]["price_cents"]) != 9200 {
		test.Fatal(rows)
	}
	if service.Logistics(test.Context(), false)["degraded"] != true {
		test.Fatal("missing demo fallback")
	}
	catalogHTTP(test, routes, staff, "GET", "/api/products/units?product_id=0", "", 400)
	catalogHTTP(test, routes, staff, "GET", "/api/catalog?kind=products&search="+strings.Repeat("长", 81), "", 400)
	catalogHTTP(test, routes, Identity{Admin: true}, "POST", "/api/price-schemes/refresh", "", 400)
}

func TestCatalogConfiguredCustomerSalespersonMissingIsEmpty(test *testing.T) {
	fields := `{"customer_id":"customer_id","customer_name":"customer_name","customer_salesperson":"customer_salesperson","product_id":"ord","product_code":"product_code","product_name":"product_name","unit":"unit","price":"price"}`
	service, _ := catalogFixture(test, func(writer http.ResponseWriter, req *http.Request) {
		fmt.Fprint(writer, `{"body":{"source":{"table":{"cols":[{"id":"customer_id"},{"id":"customer_name"},{"id":"customer_salesperson"}],"rows":[["2","客户二",""]],"page":{"total":1}}}}}`)
	})
	service.fields, _ = catalogFields(fields)
	rows, err := service.Customer(test.Context(), 2, false)
	if err != nil {
		test.Fatal(err)
	}
	if _, exists := rows["salesperson"]; exists {
		test.Fatalf("empty customer salesperson was retained: %#v", rows)
	}
}

func TestCatalogProductsAndPriceFailures(test *testing.T) {
	var calls atomic.Int32
	var broken atomic.Bool
	service, _ := catalogFixture(test, func(writer http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "Bearer fixture" || req.Header.Get("ZBAPI-Token") != "" {
			test.Error("gateway headers")
		}
		switch req.URL.Path {
		case catalogProducts, catalogCustomers:
			var doc Object
			if Body(req, &doc) != nil || doc["session"] != "" || doc["cmdkey"] != "refresh" {
				test.Error("gateway body")
			}
			if req.URL.Path == catalogCustomers {
				fmt.Fprint(writer, catalogTestCustomers)
				return
			}
			calls.Add(1)
			fmt.Fprint(writer, catalogTestProducts)
		case "/v1/price-schemes/lookup":
			if broken.Load() {
				writer.WriteHeader(500)
				return
			}
			if req.URL.Query().Get("product_id") == "1" {
				fmt.Fprint(writer, `{"ok":true,"lookup":{"found":true,"effective_now":true,"price_e4":123499,"unit_id":7,"scheme_title":"模拟"}}`)
			} else {
				fmt.Fprint(writer, `{"ok":true,"lookup":{"found":false}}`)
			}
		default:
			test.Errorf("unexpected %s", req.URL.Path)
		}
	})
	ctx := test.Context()
	rows, err := service.Products(ctx, 1, nil, false)
	if err != nil || len(rows) != 2 || rows[0]["price_missing"] != true || !strings.Contains(Str(rows[0]["price_note"]), "改选") || rows[1]["price_cents"] != int64(1234) {
		test.Fatal(rows, err)
	}
	if units := Objects(rows[0]["units"]); len(units) != 2 || units[0]["price_cents"] != nil || units[1]["price_cents"] != int64(234) {
		test.Fatal(units)
	}
	rows[1]["price_cents"] = 0
	Objects(rows[0]["units"])[0]["name"] = "modified"
	rows, err = service.Products(ctx, 1, nil, false)
	if err != nil || rows[1]["scheme"] == nil || Objects(rows[0]["units"])[0]["name"] != "箱" || calls.Load() != 1 {
		test.Fatal(rows, err, calls.Load())
	}
	broken.Store(true)
	if _, err := service.Products(ctx, 1, nil, true); err == nil {
		test.Fatal("fresh lookup fell back")
	}
	if _, err := service.Products(ctx, 1, nil, false); err == nil {
		test.Fatal("failed fresh retained cache")
	}
	rows, err = service.Products(ctx, 0, []int64{1}, false)
	if err != nil || rows[0]["price_missing"] != false || rows[0]["price_cents"] != int64(0) {
		test.Fatal(rows, err)
	}
}

func TestCatalogBridgeErrorsDetailAndOptions(test *testing.T) {
	service, routes := catalogFixture(test, func(writer http.ResponseWriter, req *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch req.URL.Path {
		case "/webapi/v3/ov1/login":
			fmt.Fprint(writer, `{"header":{"status":"0","session":"mock"}}`)
		case "/v1/raw":
			fmt.Fprint(writer, "<html>模拟</html>")
		case catalogCustomers:
			fmt.Fprint(writer, catalogTestCustomers)
		case "/sysa/mobilephone/salesmanage/custom/add.asp":
			fmt.Fprint(writer, `{"header":{"status":0},"body":{"bill":{"value":"1","groups":[{"fields":[{"id":"code","value":" D1 "},{"id":"where","text":" 模拟地址 "}]}]}}}`)
		case "/invalid":
			fmt.Fprint(writer, "bad")
		case "/config":
			fmt.Fprint(writer, `{"ok":false,"error":{"code":"config_error","message":"配置\n错误"}}`)
		case "/unauthorized":
			writer.WriteHeader(401)
		case catalogBusinessPath:
			if req.RequestURI != catalogBusinessPath+"?" {
				test.Error(req.RequestURI)
			}
			fmt.Fprint(writer, `{"options":[{"value":"正常","label":"正常"},{"value":"赠送"},{"value":"","label":"空"},{"value":"空标签","label":" "}]}`)
		case "/v1/logistics-companies":
			fmt.Fprint(writer, `{"companies":[{"id":1,"name":"顺达","enabled":true},{"id":2,"name":"顺达"},{"id":3,"name":"停用","enabled":false},{"id":4,"name":" ","enabled":true}],"fetched_at":"now"}`)
		default:
			test.Errorf("unexpected %s", req.URL.Path)
		}
	})
	ctx := test.Context()
	token, err := service.Login(ctx, "u", "p")
	if err != nil || token != "mock" {
		test.Fatal(token, err)
	}
	raw, err := service.Bridge(ctx, "GET", "/v1/raw", "", nil)
	if err != nil || raw["data"] != "<html>模拟</html>" || raw["raw"] != "<html>模拟</html>" {
		test.Fatal(raw, err)
	}
	if _, err := service.Bridge(ctx, "GET", "/invalid", "", nil); err == nil {
		test.Fatal("invalid JSON")
	}
	if _, err := service.Bridge(ctx, "GET", "/config", "", nil); err == nil || !strings.Contains(err.Error(), "错误") {
		test.Fatal(err)
	}
	if _, err := service.Bridge(ctx, "GET", "/unauthorized", "", nil); err == nil {
		test.Fatal("expected error")
	}
	customer, err := service.Customer(ctx, 1, false)
	if err != nil || customer["code"] != "D1" {
		test.Fatal(customer, err)
	}
	if missing, err := service.Customer(ctx, 2, false); err != nil || missing != nil {
		test.Fatal(missing, err)
	}
	options := Objects(service.BusinessTypes(ctx, false)["options"])
	if len(options) != 3 || options[1]["label"] != "赠送" || options[2]["label"] != "空标签" {
		test.Fatal(options)
	}
	logistics := Objects(service.Logistics(ctx, false)["options"])
	if len(logistics) != 1 || logistics[0]["value"] != "顺达" {
		test.Fatal(logistics)
	}
	catalogHTTP(test, routes, Identity{}, "GET", "/api/business-type-options?refresh=bad", "", 400)
	values := Obj(catalogHTTP(test, routes, Identity{Admin: true}, "PUT", "/api/admin/zhibang-settings", "{\"url\":\""+service.URL()+"/\"}", 200))
	if values["source"] != "database" {
		test.Fatal(values)
	}
}
