package sales

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
)

func TestPolicyMainMigrationPreservesHistory(test *testing.T) {
	for _, version := range []int{25, 27} {
		test.Run(fmt.Sprint(version), func(test *testing.T) {
			path := filepath.Join(test.TempDir(), "upgrade.sqlite")
			db, err := sql.Open("sqlite3", path)
			if err != nil {
				test.Fatal(err)
			}
			defer db.Close()
			if err = migrate(db, version); err != nil {
				test.Fatal(err)
			}
			_, err = db.Exec(`INSERT INTO rebate_rules(scope,customer_id,product_id,type_id,rate_bps,unit_id,updated_at) VALUES('customer_product',1,9,1,100,1,'old');
INSERT INTO gift_rules_v2(scope,product_id,tiers_json,updated_at) VALUES('all',9,'[{"buy_unit_id":1}]','old');
INSERT INTO customer_product_freight(customer_id,product_id,unit_id,unit_cents) VALUES(1,9,1,123);
INSERT INTO orders(id,number,customer_id,state,created_at,snapshot,total_cents,remark,request_body) VALUES('old','SO-OLD',1,'pending','old','{"old":true}',123,'old','{}');
INSERT INTO rule_audit(kind,rule_id,version,action,payload,actor,created_at) VALUES('gift',1,1,'save','{"buy_unit_id":1}','old','old');
INSERT INTO freight_manual_entries(order_id,order_number,customer_id,product_id,unit_id,unit_cents,quantity,created_at) VALUES('old','SO-OLD',1,9,1,123,10,'old');`)
			if err != nil {
				test.Fatal(err)
			}
			queries := []string{"SELECT * FROM orders", "SELECT * FROM rule_audit", "SELECT * FROM customer_product_freight_audit", "SELECT id,order_id,order_number,customer_id,product_id,unit_id,unit_cents,quantity,created_at,created_by FROM freight_manual_entries", "SELECT * FROM rebate_types", "SELECT * FROM accounts", "SELECT * FROM legacy_rule_records"}
			before := []string{}
			for _, query := range queries {
				rows, err := policyRows(test.Context(), db, query)
				if err != nil {
					test.Fatal(err)
				}
				before = append(before, jsonText(rows))
			}
			for range 2 {
				if err = migrate(db, 28); err != nil {
					test.Fatal(err)
				}
			}
			for index, query := range queries {
				rows, err := policyRows(test.Context(), db, query)
				if err != nil || jsonText(rows) != before[index] {
					test.Fatalf("历史数据改变 %s: %v", query, err)
				}
			}
			for _, table := range []string{"rebate_rules", "gift_rules_v2", "customer_product_freight"} {
				var count int
				if err = db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
					test.Fatal(table, count, err)
				}
			}
			if _, err = db.Exec("INSERT INTO customer_product_freight(customer_id,product_id,unit_cents) VALUES(1,9,0)"); err != nil {
				test.Fatal(err)
			}
			var revision int64
			if err = db.QueryRow("SELECT revision FROM freight_rates").Scan(&revision); err != nil || revision <= 1 {
				test.Fatal(revision, err)
			}
		})
	}
}

func TestPolicyMainMigrationNoIDReuseAndOldDeleteNoImpact(test *testing.T) {
	for _, version := range []int{25, 27} {
		test.Run(fmt.Sprint(version), func(test *testing.T) {
			path := filepath.Join(test.TempDir(), "upgrade-no-reuse.sqlite")
			db, err := sql.Open("sqlite3", path)
			if err != nil {
				test.Fatal(err)
			}
			if err = migrate(db, version); err != nil {
				db.Close()
				test.Fatal(err)
			}
			_, err = db.Exec(`INSERT INTO rebate_rules(id,scope,customer_id,product_id,type_id,rate_bps,unit_id,updated_at) VALUES(1,'customer_product',100,10,1,100,1,'old');
INSERT INTO gift_rules_v2(id,scope,product_id,tiers_json,updated_at) VALUES(1,'all',10,'[{"buy_quantity":1,"gift_product_id":20,"gift_quantity":1,"label":"旧赠"}]','old');
INSERT INTO rule_audit(kind,rule_id,version,action,payload,actor,created_at) VALUES
  ('rebate',1,1,'save','{"old":true}','old','old'),
  ('rebate',12,1,'delete','{"deleted":true}','old','old'),
  ('gift',1,1,'save','{"old":true}','old','old'),
  ('gift',15,1,'delete','{"deleted":true}','old','old');
INSERT INTO legacy_rule_records(batch,source_table,source_key,payload,target_kind,target_id,note,archived_at) VALUES
  ('0018','rebate_rates','100','{}','rebate_rule',20,'old-max','old'),
  ('0018','gift_rules','99','{}','gift_rule',25,'old-max','old');`)
			if err != nil {
				db.Close()
				test.Fatal(err)
			}
			if err = migrate(db, 28); err != nil {
				db.Close()
				test.Fatal(err)
			}
			if err = db.Close(); err != nil {
				test.Fatal(err)
			}

			reopened, err := sql.Open("sqlite3", path)
			if err != nil {
				test.Fatal(err)
			}
			defer reopened.Close()
			if err = migrate(reopened, 28); err != nil {
				test.Fatal(err)
			}

			app := &App{DB: reopened, Catalog: policyGiftFixture(20)}
			routes := Routes{}
			if err = RegisterPolicy(app, routes); err != nil {
				test.Fatal(err)
			}

			status, body := policyCall(test, routes["POST /api/admin/rebate-rules"], "POST", "/api/admin/rebate-rules", nil, `{"scope":"category","category":"VIP","type_id":1,"rate_bps":200,"enabled":true}`)
			if status != 200 {
				test.Fatalf("create rebate failed: %d %#v", status, body)
			}
			newRebateID := Int(body["id"])
			if newRebateID <= 20 {
				test.Fatalf("new rebate id reused or below historical max 20: got %d", newRebateID)
			}

			status, body = policyCall(test, routes["POST /api/admin/gift-rules"], "POST", "/api/admin/gift-rules", nil, `{"scope":"all","product_id":20,"no_auto_gift":false,"enabled":true,"tiers":[{"buy_quantity":2,"gift_product_id":20,"gift_quantity":1,"label":"新赠","repeat":false}]}`)
			if status != 200 {
				test.Fatalf("create gift failed: %d %#v", status, body)
			}
			newGiftID := Int(body["id"])
			if newGiftID <= 25 {
				test.Fatalf("new gift id reused or below historical max 25: got %d", newGiftID)
			}

			for _, oldID := range []int64{1, 12, 20} {
				status, _ = policyCall(test, routes["DELETE /api/admin/rebate-rules/{id}"], "DELETE", fmt.Sprintf("/api/admin/rebate-rules/%d", oldID), map[string]string{"id": fmt.Sprint(oldID)}, "")
				if status != 404 {
					test.Fatalf("old rebate delete id=%d got %d want 404", oldID, status)
				}
			}
			for _, oldID := range []int64{1, 15, 25} {
				status, _ = policyCall(test, routes["DELETE /api/admin/gift-rules/{id}"], "DELETE", fmt.Sprintf("/api/admin/gift-rules/%d", oldID), map[string]string{"id": fmt.Sprint(oldID)}, "")
				if status != 404 {
					test.Fatalf("old gift delete id=%d got %d want 404", oldID, status)
				}
			}

			status, _ = policyCall(test, routes["DELETE /api/admin/rebate-rules/{id}"], "DELETE", fmt.Sprintf("/api/admin/rebate-rules/%d", newRebateID), map[string]string{"id": fmt.Sprint(newRebateID)}, "")
			if status != 204 {
				test.Fatalf("delete new rebate id=%d got %d want 204", newRebateID, status)
			}
			status, _ = policyCall(test, routes["DELETE /api/admin/gift-rules/{id}"], "DELETE", fmt.Sprintf("/api/admin/gift-rules/%d", newGiftID), map[string]string{"id": fmt.Sprint(newGiftID)}, "")
			if status != 204 {
				test.Fatalf("delete new gift id=%d got %d want 204", newGiftID, status)
			}

			status, body = policyCall(test, routes["POST /api/admin/rebate-rules"], "POST", "/api/admin/rebate-rules", nil, `{"scope":"category","category":"VIP","type_id":1,"rate_bps":250,"enabled":true}`)
			if status != 200 {
				test.Fatalf("recreate rebate failed: %d %#v", status, body)
			}
			recreatedRebateID := Int(body["id"])
			if recreatedRebateID <= newRebateID {
				test.Fatalf("recreated rebate id %d must be > %d", recreatedRebateID, newRebateID)
			}

			status, body = policyCall(test, routes["POST /api/admin/gift-rules"], "POST", "/api/admin/gift-rules", nil, `{"scope":"all","product_id":20,"no_auto_gift":false,"enabled":true,"tiers":[{"buy_quantity":2,"gift_product_id":20,"gift_quantity":1,"label":"再新赠","repeat":false}]}`)
			if status != 200 {
				test.Fatalf("recreate gift failed: %d %#v", status, body)
			}
			recreatedGiftID := Int(body["id"])
			if recreatedGiftID <= newGiftID {
				test.Fatalf("recreated gift id %d must be > %d", recreatedGiftID, newGiftID)
			}

			var oldAudits int
			if err := reopened.QueryRow("SELECT count(*) FROM rule_audit WHERE actor='old'").Scan(&oldAudits); err != nil || oldAudits != 4 {
				test.Fatalf("old audit rows changed: count=%d err=%v", oldAudits, err)
			}
		})
	}
}
