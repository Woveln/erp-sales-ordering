package sales

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestScopeOptionsFailureDoesNotFreshenAndLogisticsFallbackDecodesOptions(t *testing.T) {
	var calls atomic.Int32
	service := catalogFixtureHTTP(t, func(writer http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			fmt.Fprint(writer, `{"options":[{"value":"A"}]}`)
			return
		}
		writer.WriteHeader(http.StatusBadGateway)
	})
	source := service.current.Load()
	if got := service.BusinessTypes(t.Context(), true); Str(Objects(got["options"])[0]["value"]) != "A" {
		t.Fatal(got)
	}
	stored := source.business.stored
	if got := service.BusinessTypes(t.Context(), true); got["stale"] != true || source.business.stored != stored {
		t.Fatalf("失败响应续期了缓存: got=%#v before=%v after=%v", got, stored, source.business.stored)
	}
	if err := service.persist(t.Context(), "zhibang_logistics_companies", fmt.Sprintf(`{"bridge_url":%q,"options":[{"value":"L"}]}`, source.base)); err != nil {
		t.Fatal(err)
	}
	got := service.Logistics(t.Context(), true)
	if got["stale"] != true || Str(Objects(got["options"])[0]["value"]) != "L" {
		t.Fatalf("物流标准 options/value 回退失败: %#v", got)
	}
}

func TestScopeManualOrdinaryAndDisabledSkipBusinessOptions(t *testing.T) {
	var calls atomic.Int32
	service, routes := catalogFixture(t, func(writer http.ResponseWriter, req *http.Request) {
		if serveGiftProduct(writer, req) {
			return
		}
		if req.URL.Path == catalogBusinessPath {
			calls.Add(1)
			fmt.Fprint(writer, `{"options":[{"value":"赠送"},{"value":"促销"}]}`)
			return
		}
		writer.WriteHeader(http.StatusNotFound)
	})
	if err := RegisterPolicy(service.app, routes); err != nil {
		t.Fatal(err)
	}
	body := `{"scope":"customer","customer_id":1,"product_id":9,"no_auto_gift":false,"enabled":true,"tiers":[{"buy_quantity":1,"gift_product_id":9,"gift_quantity":2,"label":"普通","repeat":true}]}`
	if status, result := policyCall(t, routes["POST /api/admin/gift-rules"], "POST", "/api/admin/gift-rules", nil, body); status != 200 {
		t.Fatalf("普通手工保存失败 %d %#v", status, result)
	}
	disabled := body[:]
	disabled = replaceString(disabled, `"enabled":true`, `"enabled":false`)
	if status, result := policyCall(t, routes["POST /api/admin/gift-rules"], "POST", "/api/admin/gift-rules", nil, disabled); status != 200 {
		t.Fatalf("停用手工保存失败 %d %#v", status, result)
	}
	if calls.Load() != 0 {
		t.Fatalf("普通/停用手工保存不应请求业务类型，calls=%d", calls.Load())
	}
}

func TestScopeManualRejectsSourceSwitchAndABA(t *testing.T) {
	for _, aba := range []bool{false, true} {
		t.Run(fmt.Sprintf("aba_%t", aba), func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			service, routes := catalogFixture(t, func(writer http.ResponseWriter, _ *http.Request) {
				close(entered)
				<-release
				fmt.Fprint(writer, `{"options":[{"value":"赠送"},{"value":"促销"}]}`)
			})
			if err := RegisterPolicy(service.app, routes); err != nil {
				t.Fatal(err)
			}
			body := `{"scope":"customer","customer_id":1,"product_id":9,"no_auto_gift":false,"enabled":true,"tiers":[{"buy_quantity":1,"gift_product_id":9,"gift_quantity":2,"label":"拆分","repeat":true,"split":[{"quantity":1,"business_type":"赠送"},{"quantity":1,"business_type":"促销"}]}]}`
			result := make(chan int, 1)
			go func() {
				status, _ := policyCall(t, routes["POST /api/admin/gift-rules"], "POST", "/api/admin/gift-rules", nil, body)
				result <- status
			}()
			<-entered
			other := httptest.NewServer(http.NotFoundHandler())
			original := service.URL()
			service.switchSource(other.URL)
			if aba {
				service.switchSource(original)
			}
			close(release)
			if status := <-result; status != 503 {
				t.Fatalf("切源应拒绝，status=%d", status)
			}
			other.Close()
			if count := service.app.DB.QueryRow("SELECT count(*) FROM rule_audit"); count != nil {
				var audits int
				if err := service.app.DB.QueryRow("SELECT count(*) FROM rule_audit").Scan(&audits); err != nil {
					t.Fatal(err)
				}
				if audits != 0 {
					t.Fatalf("切源拒绝不应写审计: %d", audits)
				}
			}
		})
	}
}

func replaceString(text, old, new string) string {
	for index := 0; index+len(old) <= len(text); index++ {
		if text[index:index+len(old)] == old {
			return text[:index] + new + text[index+len(old):]
		}
	}
	return text
}
