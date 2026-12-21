package sales

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestCustomerBulkHTTP(t *testing.T) {
	for _, kinds := range [][]string{{"rebate"}, {"gift"}, {"rebate", "gift"}} {
		t.Run(strings.Join(kinds, "_"), func(t *testing.T) {
			app := coreApp(t)
			handler, err := app.Handler(RegisterCore, RegisterPolicy)
			if err != nil {
				t.Fatal(err)
			}
			exec := func(query string) {
				t.Helper()
				if _, err := app.DB.Exec(query); err != nil {
					t.Fatal(err)
				}
			}
			exec("INSERT INTO rebate_rules(scope,customer_id,product_id,type_id,rate_bps,enabled,version,source,updated_at,category) VALUES('customer_all',100,NULL,1,500,1,1,'manual','2026-01-01',NULL),('customer_product',100,10,1,500,0,1,'manual','2026-01-01',NULL),('customer_product',200,10,1,500,1,1,'manual','2026-01-01',NULL),('category',NULL,NULL,1,500,1,1,'manual','2026-01-01','模拟类')")
			exec("INSERT INTO gift_rules_v2(scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_at) VALUES('customer',100,10,1,'[]',1,1,'manual','2026-01-01'),('customer',200,10,1,'[]',1,1,'manual','2026-01-01'),('all',NULL,10,1,'[]',1,1,'manual','2026-01-01')")
			cookieFor := func(user Identity) *http.Cookie {
				out := httptest.NewRecorder()
				app.Auth.change(out, httptest.NewRequest("GET", "/", nil), &user)
				return out.Result().Cookies()[0]
			}
			admin := cookieFor(Identity{Username: "admin", Admin: true})
			staff := cookieFor(Identity{Username: "staff"})
			call := func(input Object, cookie *http.Cookie) (int, Object) {
				data, _ := json.Marshal(input)
				req := httptest.NewRequest("POST", "/api/admin/rules/bulk", strings.NewReader(string(data)))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set(PolicySchemaHeader, PolicySchemaVersion)
				req.AddCookie(cookie)
				out := httptest.NewRecorder()
				handler.ServeHTTP(out, req)
				var result Object
				decoder := json.NewDecoder(out.Body)
				decoder.UseNumber()
				if err := decoder.Decode(&result); err != nil {
					t.Error(err)
				}
				return out.Code, result
			}
			input := Object{"action": "preview", "customer_ids": []int64{100}, "kinds": kinds}
			if status, _ := call(input, staff); status != 403 {
				t.Fatalf("staff %d", status)
			}
			status, preview := call(input, admin)
			want := 0
			for _, kind := range kinds {
				if kind == "rebate" {
					want += 2
				} else {
					want++
				}
			}
			if status != 200 || Int(preview["changed"]) != int64(want) {
				t.Fatalf("preview %d %#v", status, preview)
			}
			input["action"], input["expected"] = "delete", preview["rules"]
			exec("UPDATE rebate_rules SET version=version+1 WHERE customer_id=100")
			if len(kinds) == 1 && kinds[0] == "gift" {
				exec("UPDATE gift_rules_v2 SET version=version+1 WHERE customer_id=100")
			}
			if status, _ := call(input, admin); status != 409 {
				t.Fatalf("stale %d", status)
			}
			input["action"] = "preview"
			_, preview = call(input, admin)
			input["action"], input["expected"] = "delete", preview["rules"]
			exec("CREATE TRIGGER reject_audit BEFORE INSERT ON rule_audit BEGIN SELECT RAISE(ABORT,'forced rollback'); END")
			if status, _ := call(input, admin); status != 500 {
				t.Fatalf("rollback %d", status)
			}
			var count int
			app.DB.QueryRow("SELECT (SELECT count(*) FROM rebate_rules)+(SELECT count(*) FROM gift_rules_v2)").Scan(&count)
			if count != 7 {
				t.Fatalf("partial deletion %d", count)
			}
			exec("DROP TRIGGER reject_audit")
			var group sync.WaitGroup
			statuses := make(chan int, 2)
			for range 2 {
				group.Go(func() { status, _ := call(input, admin); statuses <- status })
			}
			group.Wait()
			close(statuses)
			results := map[int]int{}
			for status := range statuses {
				results[status]++
			}
			if results[200] != 1 || results[409] != 1 {
				t.Fatalf("concurrent %#v", results)
			}
			app.DB.QueryRow("SELECT count(*) FROM rule_audit WHERE action='delete'").Scan(&count)
			if count != want {
				t.Fatalf("audits %d", count)
			}
			app.DB.QueryRow("SELECT (SELECT count(*) FROM rebate_rules WHERE customer_id=200 OR scope='category')+(SELECT count(*) FROM gift_rules_v2 WHERE customer_id=200 OR scope='all')").Scan(&count)
			if count != 4 {
				t.Fatalf("isolation %d", count)
			}
		})
	}
}
