package sales

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type catalogContractSettingsStub struct {
	ContractService
	values map[string]string
	err    error
}

func (stub *catalogContractSettingsStub) ValidateConfig(values map[string]string) error {
	stub.values = values
	return stub.err
}

func TestCatalogAdvancedSettings(test *testing.T) {
	service, routes := catalogFixture(test, nil)
	service.app.Mode = "zhibang"
	service.switchSource("http://127.0.0.1:1")
	service.origin = service.URL()
	admin := Identity{Admin: true}
	stub := &catalogContractSettingsStub{}
	service.app.Contract = stub
	initial := Obj(catalogHTTP(test, routes, admin, "GET", "/api/admin/zhibang-settings/advanced", "", 200))
	if !strings.Contains(Str(Obj(initial["environment"])["ZHIBANG_CATALOG_FIELDS"]), "customer_id") {
		test.Fatal(initial)
	}
	catalogHTTP(test, routes, admin, "PUT", "/api/admin/zhibang-settings/advanced", `{"unknown":"x"}`, 400)
	catalogHTTP(test, routes, admin, "PUT", "/api/admin/zhibang-settings/advanced", `{"ZHIBANG_CATALOG_FIELDS":null}`, 400)
	stub.err = Bad("模拟合同配置错误")
	if message := catalogHTTP(test, routes, admin, "PUT", "/api/admin/zhibang-settings/advanced", `{"ZHIBANG_CONTRACT_WRITE":null}`, 400); message != "模拟合同配置错误" {
		test.Fatal(message)
	}
	stub.err = nil
	updated := Obj(catalogHTTP(test, routes, admin, "PUT", "/api/admin/zhibang-settings/advanced", `{"ZHIBANG_CONTRACT_WRITE":null}`, 200))
	overrides := Obj(updated["overrides"])
	if value, exists := overrides["ZHIBANG_CONTRACT_WRITE"]; !exists || value != nil {
		test.Fatal(updated)
	}
	if _, exists := stub.values["ZHIBANG_CONTRACT_WRITE"]; exists {
		test.Fatal("null override not removed")
	}
	if stub.values["ZHIBANG_URL"] != service.URL() {
		test.Fatal(stub.values)
	}
	reloaded := Obj(catalogHTTP(test, routes, admin, "GET", "/api/admin/zhibang-settings/advanced", "", 200))
	if value, exists := Obj(reloaded["overrides"])["ZHIBANG_CONTRACT_WRITE"]; !exists || value != nil {
		test.Fatal(reloaded)
	}
}

func TestCatalogPriceMirrorOrderingPaginationAndRefresh(test *testing.T) {
	var mu sync.RWMutex
	var listed atomic.Int32
	var failing atomic.Bool
	service := catalogFixtureHTTP(test, func(writer http.ResponseWriter, req *http.Request) {
		mu.RLock()
		defer mu.RUnlock()
		if failing.Load() {
			writer.WriteHeader(502)
			return
		}
		switch req.URL.Path {
		case "/v1/price-schemes":
			listed.Add(1)
			fmt.Fprint(writer, `{"ok":true,"refreshed_at":"镜像时间","schemes":[{"id":1,"title":"甲"},{"id":2,"title":"乙"}]}`)
		case "/v1/price-schemes/1":
			fmt.Fprint(writer, `{"ok":true,"scheme":{"id":1,"title":"甲","effect_from":null,"effect_to":null,"items":[{"product_id":9,"product_name":"商品","price":" 1,234.567 ","unit_id":7}],"customers":[{"customer_id":3,"customer_name":"客户"}]}}`)
		case "/v1/price-schemes/2":
			fmt.Fprint(writer, `{"ok":true,"scheme":{"id":2,"title":"乙","effect_from":"bad","effect_to":null,"items":[{"product_id":8,"product_name":"另一件","price":"1.2.3","unit_id":6}],"customers":[]}}`)
		case catalogRefresh:
			fmt.Fprint(writer, `{"ok":true,"sync":{"reason":"manual","scanned":2,"parsed":2,"skipped":0,"failures":0,"schemes":2,"duration_ms":8,"refreshed_at":"新时间"}}`)
		default:
			test.Errorf("unexpected %s", req.URL.Path)
		}
	})
	staff := Identity{}
	routes := Routes{}
	if err := RegisterCatalog(service.app, routes); err != nil {
		test.Fatal(err)
	}
	service = service.app.Catalog.(*catalogService)
	page := Obj(catalogHTTP(test, routes, staff, "GET", "/api/price-schemes?page=1&page_size=1", "", 200))
	rows := Objects(page["rows"])
	if len(rows) != 1 || Int(page["total"]) != 2 || rows[0]["row_key"] != "1:0:3" || Int(rows[0]["price_cents"]) != 123456 || rows[0]["scheme_title"] != "甲" {
		test.Fatal(page)
	}
	second := Obj(catalogHTTP(test, routes, staff, "GET", "/api/price-schemes?page=2&page_size=1", "", 200))
	row := Objects(second["rows"])[0]
	if row["row_key"] != "2:0:0" || row["price_cents"] != nil || !strings.Contains(Str(row["parse_error"]), "不是有效") || row["customer_name"] != "未知客户" {
		test.Fatal(row)
	}
	if listed.Load() != 1 {
		test.Fatal("cache missed")
	}
	found := Obj(catalogHTTP(test, routes, staff, "GET", "/api/price-schemes?query=甲&page=2&page_size=1", "", 200))
	if Int(found["total"]) != 1 || Int(found["total_all"]) != 2 || len(Objects(found["rows"])) != 0 {
		test.Fatal(found)
	}
	catalogHTTP(test, routes, staff, "GET", "/api/price-schemes?page=0", "", 400)
	catalogHTTP(test, routes, staff, "GET", "/api/price-schemes?page_size=201", "", 400)
	catalogHTTP(test, routes, staff, "GET", "/api/price-schemes?only_active=yes", "", 400)
	refreshed := Obj(catalogHTTP(test, routes, Identity{Admin: true}, "POST", "/api/price-schemes/refresh", "", 200))
	if Int(Obj(refreshed["sync"])["scanned"]) != 2 {
		test.Fatal(refreshed)
	}
	catalogHTTP(test, routes, staff, "GET", "/api/price-schemes", "", 200)
	if listed.Load() != 2 {
		test.Fatal("refresh did not invalidate")
	}
	failing.Store(true)
	if message := catalogHTTP(test, routes, Identity{Admin: true}, "POST", "/api/price-schemes/refresh", "", 502); !strings.Contains(message.(string), "价格方案同步失败") {
		test.Fatal(message)
	}
}

func TestCatalogPriceMirrorProtectionBoundaries(t *testing.T) {
	for _, count := range []int{300, 301, 336, 1000, 1001} {
		count := count
		t.Run(fmt.Sprintf("schemes_%d", count), func(t *testing.T) {
			service := catalogFixtureHTTP(t, func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path == "/v1/price-schemes" {
					parts := make([]string, count)
					for i := range parts {
						id := i + 1
						parts[i] = fmt.Sprintf("{\"id\":%d,\"title\":\"方案%d\"}", id, id)
					}
					fmt.Fprintf(w, "{\"ok\":true,\"refreshed_at\":\"镜像\",\"schemes\":[%s]}", strings.Join(parts, ","))
					return
				}
				var id int
				if _, err := fmt.Sscanf(req.URL.Path, "/v1/price-schemes/%d", &id); err != nil {
					t.Fatalf("unexpected path %s", req.URL.Path)
				}
				fmt.Fprintf(w, "{\"ok\":true,\"scheme\":{\"id\":%d,\"title\":\"方案%d\",\"items\":[{\"product_id\":%d,\"product_name\":\"商品\",\"price\":\"1.00\",\"unit_id\":7}],\"customers\":[{\"customer_id\":1,\"customer_name\":\"客户\"}]}}", id, id, id)
			})
			routes := Routes{}
			if err := RegisterCatalog(service.app, routes); err != nil {
				t.Fatal(err)
			}
			status := 200
			if count > maxCatalogSchemes {
				status = 400
			}
			body := catalogHTTP(t, routes, Identity{}, "GET", "/api/price-schemes?page=1&page_size=200", "", status)
			if count > maxCatalogSchemes {
				if !strings.Contains(body.(string), "超过查询上限 1000") {
					t.Fatalf("body=%v", body)
				}
				return
			}
			page := Obj(body)
			if Int(page["total"]) != int64(count) {
				t.Fatalf("count=%d page=%v", count, page)
			}
			last := Obj(catalogHTTP(t, routes, Identity{}, "GET", fmt.Sprintf("/api/price-schemes?page=%d&page_size=200", (count+199)/200), "", 200))
			rows := Objects(last["rows"])
			if len(rows) == 0 || Int(rows[len(rows)-1]["scheme_id"]) != int64(count) {
				t.Fatalf("count=%d last=%v", count, last)
			}
			found := Obj(catalogHTTP(t, routes, Identity{}, "GET", fmt.Sprintf("/api/price-schemes?query=方案%d", count), "", 200))
			foundRows := Objects(found["rows"])
			if Int(found["total"]) != 1 || len(foundRows) != 1 || Int(foundRows[0]["scheme_id"]) != int64(count) {
				t.Fatalf("count=%d search=%v", count, found)
			}
		})
	}
}
