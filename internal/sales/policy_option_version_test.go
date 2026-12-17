package sales

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func serveGiftProduct(writer http.ResponseWriter, req *http.Request) bool {
	switch req.URL.Path {
	case catalogProducts:
		fmt.Fprint(writer, strings.NewReplacer(`[1,"商品一"`, `[9,"商品一"`, `[2,"商品二"`, `[10,"商品二"`).Replace(catalogTestProducts))
	case "/v1/price-schemes/lookup":
		fmt.Fprint(writer, `{"ok":true,"lookup":{"found":false}}`)
	case "/v1/raw":
		fmt.Fprintf(writer, `{"raw":%q}`, mainUnitHTML([5]string{"数量组", "箱", "1", "是", "否"}))
	default:
		return false
	}
	return true
}

func TestPolicySaveRejectsSameSourceRevocation(test *testing.T) {
	for _, combined := range []bool{false, true} {
		test.Run(fmt.Sprint(combined), func(test *testing.T) {
			var calls atomic.Int32
			service, routes := catalogFixture(test, func(writer http.ResponseWriter, req *http.Request) {
				if serveGiftProduct(writer, req) {
					return
				}
				if req.URL.Path != catalogBusinessPath {
					writer.WriteHeader(404)
					return
				}
				if calls.Add(1) == 1 {
					fmt.Fprint(writer, `{"options":[{"value":"赠送"},{"value":"促销"}]}`)
				} else {
					fmt.Fprint(writer, `{"options":[{"value":"赠送"}]}`)
				}
			})
			if err := RegisterPolicy(service.app, routes); err != nil {
				test.Fatal(err)
			}
			catalogSeedPolicyDirectory(service)
			gift := `{"no_auto_gift":false,"enabled":true,"tiers":[{"buy_quantity":10,"gift_product_id":9,"gift_quantity":2,"label":"拆分","repeat":false,"split":[{"quantity":1,"business_type":"赠送"},{"quantity":1,"business_type":"促销"}]}]}`
			path, method, route := "/api/admin/gift-rules", "POST", "POST /api/admin/gift-rules"
			body := `{"scope":"customer","customer_id":1,"product_id":9,` + gift[1:]
			if combined {
				path, method, route = "/api/admin/customer-policies/1", "PUT", "PUT /api/admin/customer-policies/{customer_id}"
				body = `{"product_id":9,"gift":{"op":"save","expected":null,"value":` + gift + `},"freights":[{"unit_cents":100,"expected_revision":null,"expected_unit_cents":null}]}`
			}
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(PolicySchemaHeader, PolicySchemaVersion)
			req.SetPathValue("customer_id", "1")
			gate := &sqliteGateContext{Context: test.Context(), entered: make(chan struct{}), resume: make(chan struct{})}
			req = req.WithContext(gate)
			done := make(chan error, 1)
			go func() { done <- routes[route](httptest.NewRecorder(), req, policyAdmin()) }()
			select {
			case <-gate.entered:
			case <-time.After(3 * time.Second):
				test.Fatal("未进入选项持久化屏障")
			}
			service.BusinessTypes(test.Context(), true)
			close(gate.resume)
			select {
			case err := <-done:
				if api, ok := err.(*APIError); !ok || api.Status != 409 {
					test.Fatalf("撤销后保存应拒绝: %v", err)
				}
			case <-time.After(3 * time.Second):
				test.Fatal("保存未释放")
			}
			for _, table := range []string{"gift_rules_v2", "rebate_rules", "rule_audit", "customer_product_freight", "customer_product_freight_audit"} {
				if count := catalogTableCount(test, service, table); count != 0 {
					test.Fatalf("拒绝保存仍写入%s: %d", table, count)
				}
			}
		})
	}
}

func TestPolicySaveRealSourceABABothEntrypoints(test *testing.T) {
	for _, combined := range []bool{false, true} {
		test.Run(fmt.Sprint(combined), func(test *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			service, routes := catalogFixture(test, func(writer http.ResponseWriter, req *http.Request) {
				if req.URL.Path != catalogBusinessPath {
					writer.WriteHeader(404)
					return
				}
				close(entered)
				<-release
				fmt.Fprint(writer, `{"options":[{"value":"赠送"},{"value":"促销"}]}`)
			})
			if err := RegisterPolicy(service.app, routes); err != nil {
				test.Fatal(err)
			}
			gift := `{"no_auto_gift":false,"enabled":true,"tiers":[{"buy_quantity":10,"gift_product_id":9,"gift_quantity":2,"label":"拆分","repeat":false,"split":[{"quantity":1,"business_type":"赠送"},{"quantity":1,"business_type":"促销"}]}]}`
			route, method, path := "POST /api/admin/gift-rules", "POST", "/api/admin/gift-rules"
			body := `{"scope":"customer","customer_id":1,"product_id":9,` + gift[1:]
			if combined {
				route, method, path = "PUT /api/admin/customer-policies/{customer_id}", "PUT", "/api/admin/customer-policies/1"
				body = `{"product_id":9,"gift":{"op":"save","expected":null,"value":` + gift + `}}`
			}
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(PolicySchemaHeader, PolicySchemaVersion)
			req.SetPathValue("customer_id", "1")
			done := make(chan error, 1)
			go func() { done <- routes[route](httptest.NewRecorder(), req, policyAdmin()) }()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				test.Fatal("未进入选项网络屏障")
			}
			origin := service.URL()
			other := httptest.NewServer(http.NotFoundHandler())
			defer other.Close()
			catalogPutURL(test, service, other.URL)
			catalogPutURL(test, service, origin)
			close(release)
			select {
			case err := <-done:
				if api, ok := err.(*APIError); !ok || api.Status != 503 {
					test.Fatalf("真实ABA应拒绝: %v", err)
				}
			case <-time.After(3 * time.Second):
				test.Fatal("ABA后保存未释放")
			}
			for _, table := range []string{"gift_rules_v2", "rebate_rules", "rule_audit", "customer_product_freight", "customer_product_freight_audit"} {
				if count := catalogTableCount(test, service, table); count != 0 {
					test.Fatalf("ABA拒绝仍写入%s: %d", table, count)
				}
			}
		})
	}
}
