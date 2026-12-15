package sales

import (
	"os"
	"reflect"
	"regexp"
	"testing"
)

// 显式设置 CATALOG_TEST_BRIDGE_URL 才运行；默认只验本地 HTTP 桩，绝不探测环境。
func TestCatalogSimulatedBridge(t *testing.T) {
	base := os.Getenv("CATALOG_TEST_BRIDGE_URL")
	if base == "" {
		t.Skip("未提供本地模拟 Bridge")
	}
	if !regexp.MustCompile(`^http://127\.0\.0\.1:[0-9]+$`).MatchString(base) {
		t.Fatal("仅允许本地模拟 Bridge")
	}
	db, err := OpenDB(t.TempDir() + "/live.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	app := &App{Mode: "zhibang", DB: db, Settings: map[string]string{"ZHIBANG_URL": base, "ZHIBANG_BRIDGE_TOKEN": os.Getenv("CATALOG_TEST_BRIDGE_TOKEN"), "ZHIBANG_CATALOG_FIELDS": `{"customer_id":"customer_id","customer_name":"customer_name","customer_code":"customer_code","customer_category":"customer_category","address":"address","product_id":"product_id","product_name":"product_name","product_code":"product_code","unit":"unit","price":"price","unit_id":"unitjb","unit_names":"units","unit_prices":"unitPrices"}`}}
	routes := Routes{}
	if err := RegisterCatalog(app, routes); err != nil {
		t.Fatal(err)
	}
	service := app.Catalog.(*catalogService)
	ctx := t.Context()
	if token, err := service.Login(ctx, "mock", "mock-password"); err != nil || token == "" {
		t.Fatal(token, err)
	}
	customer, err := service.Customer(ctx, 1, false)
	if err != nil || customer == nil || Str(customer["name"]) == "" {
		t.Fatal(customer, err)
	}
	rows, err := service.Products(ctx, 1, []int64{1}, false)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	if Int(rows[0]["price_cents"]) != 1234567 || rows[0]["price_source"] != "scheme" {
		t.Fatal(rows[0])
	}
	quote := Obj(rows[0]["scheme"])
	if quote == nil || Str(quote["scheme_title"]) != "模拟方案" {
		t.Fatal(quote)
	}
	rows[0]["price_cents"] = 0
	cached, err := service.Products(ctx, 1, []int64{1}, false)
	if err != nil || Int(cached[0]["price_cents"]) != 1234567 {
		t.Fatal(cached, err)
	}
	types := service.BusinessTypes(ctx, false)
	if len(Objects(types["options"])) < 3 || types["degraded"] == true {
		t.Fatal(types)
	}
	logistics := service.Logistics(ctx, false)
	if len(Objects(logistics["options"])) != 3 || logistics["degraded"] == true {
		t.Fatal(logistics)
	}
	page := Obj(catalogHTTP(t, routes, Identity{}, "GET", "/api/price-schemes", "", 200))
	prices := Objects(page["rows"])
	if Int(page["total"]) != 2 || len(prices) != 2 || Int(prices[0]["unit_id"]) != 7 || Int(prices[0]["price_cents"]) != 1234567 || Int(prices[1]["unit_id"]) != 6 || Int(prices[1]["price_cents"]) != 15000 {
		t.Fatal(page)
	}
	catalogHTTP(t, routes, Identity{Admin: true}, "POST", "/api/price-schemes/refresh", "", 502)
	after := Obj(catalogHTTP(t, routes, Identity{}, "GET", "/api/price-schemes", "", 200))
	if !reflect.DeepEqual(after, page) {
		t.Fatal("failed refresh discarded old mirror", after)
	}
}
