package sales

import (
	"context"
	"strings"
	"testing"
)

type giftReadCounter struct {
	*mainUnitCatalog
	batches, groups int
}

func (catalog *giftReadCounter) Products(ctx context.Context, customer int64, ids []int64, fresh bool) ([]Object, error) {
	catalog.batches++
	return catalog.mainUnitCatalog.Products(ctx, customer, ids, fresh)
}

func (catalog *giftReadCounter) Bridge(ctx context.Context, method, path, token string, body Object) (Object, error) {
	catalog.groups++
	return catalog.mainUnitCatalog.Bridge(ctx, method, path, token, body)
}

func TestPolicyGiftPrecheck(test *testing.T) {
	const tiers = `"tiers":[{"buy_quantity":3,"gift_product_id":10,"gift_quantity":1,"label":"同品","repeat":false},{"buy_quantity":1,"gift_product_id":20,"gift_quantity":1,"label":"异品","repeat":false},{"buy_quantity":2,"gift_product_id":20,"gift_quantity":2,"label":"异品两箱","repeat":false}]`
	for _, entry := range []struct{ method, path, body string }{
		{"POST", "gift-rules", `{"scope":"all","product_id":10,"enabled":true,"no_auto_gift":false,` + tiers + `}`},
		{"POST", "default-rules/product/{product_id}", `{"enabled":true,` + tiers + `}`},
		{"PUT", "customer-policies/{customer_id}", `{"product_id":10,"rebates":[{"type_id":1,"op":"save","expected":null,"value":{"enabled":true,"rate_bps":100}}],"freights":[{"expected_revision":null,"expected_unit_cents":null,"unit_cents":125}],"gift":{"op":"save","expected":null,"value":{"enabled":true,"no_auto_gift":false,` + tiers + `}}}`},
	} {
		test.Run(entry.path, func(test *testing.T) {
			app, catalog := newMainUnitApp(test)
			reads := &giftReadCounter{mainUnitCatalog: catalog}
			routes := policyRoutes(test, app.DB, reads)
			path := "/api/admin/" + entry.path
			save := func(body string, wantGroups int) (int, Object) {
				test.Helper()
				reads.batches, reads.groups = 0, 0
				status, result := policyCall(test, routes[entry.method+" "+path], entry.method, path, map[string]string{"customer_id": "100", "product_id": "10"}, body)
				if reads.batches != 1 || reads.groups != wantGroups {
					test.Fatalf("商品查询 %d 批，数量组读取 %d 次", reads.batches, reads.groups)
				}
				return status, result
			}
			raw := catalog.rawPages[20]
			delete(catalog.rawPages, 20)
			for _, reason := range []string{"档案", "数量组"} {
				body := entry.body
				wantGroups := 2
				if reason == "档案" {
					wantGroups = 1
					body = strings.ReplaceAll(body, `"gift_product_id":20`, `"gift_product_id":99`)
				}
				status, result := save(body, wantGroups)
				if status != 400 || !strings.Contains(Str(result["error"]), reason) || !strings.Contains(Str(result["error"]), "第 2 档") || !strings.HasSuffix(Str(result["path"]), "tiers[1].gift_product_id") {
					test.Fatalf("%d %v", status, result)
				}
				for _, table := range []string{"gift_rules_v2", "rebate_rules", "customer_product_freight", "rule_audit", "customer_product_freight_audit"} {
					var count int
					if err := app.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
						test.Fatalf("%s count=%d err=%v", table, count, err)
					}
				}
			}
			catalog.rawPages[20] = raw
			if status, result := save(entry.body, 2); status != 200 && status != 204 {
				test.Fatalf("%d %v", status, result)
			}
			for quantity, unit := range map[int64]int64{1: 4, 3: 2} {
				input := orderInput{RequestID: UUID(), CustomerID: 100, Header: mainUnitHeader(), Items: []orderItem{{ProductID: 10, Quantity: quantity, UnitID: mainUnitPtr(int64(2)), RowKey: mainUnitPtr("a")}}}
				if err := input.prepare(); err != nil {
					test.Fatal(err)
				}
				snapshot, err := app.calculate(test.Context(), policyAdmin(), input, false, nil)
				lines := Objects(snapshot["lines"])
				if err != nil || len(lines) != 2 || lines[1]["gift"] != true || Int(lines[1]["unit_id"]) != unit {
					test.Fatalf("quantity=%d err=%v lines=%v", quantity, err, lines)
				}
			}
		})
	}
}
