package sales

import (
	"context"
	"encoding/json"
	"testing"
)

type countingPolicyCatalog struct {
	*policyCatalogStub
	calls int
}

func (catalog *countingPolicyCatalog) BusinessTypes(ctx context.Context, refresh bool) Object {
	catalog.calls++
	return catalog.policyCatalogStub.BusinessTypes(ctx, refresh)
}

func TestPolicyGiftHandlersSkipOptionsForOrdinaryAndDisabled(t *testing.T) {
	db := policyMigrations(t, "")
	catalog := &countingPolicyCatalog{policyCatalogStub: &policyCatalogStub{
		customers: []Object{{"id": int64(100), "name": "模拟客户"}},
		products:  []Object{{"id": int64(10), "name": "模拟商品", "code": "P10", "units": map[int64]string{7: "箱"}}},
		business:  Object{"options": []Object{{"value": "赠送"}}, "stale": true},
	}}
	routes := policyRoutes(t, db, catalog)
	save := routes["PUT /api/admin/customer-policies/{customer_id}"]
	ordinary := `{"product_id":10,"gift":{"op":"save","expected":null,"value":{"no_auto_gift":true,"enabled":true,"tiers":[]}}}`
	if status, result := policyCall(t, save, "PUT", "/api/admin/customer-policies/100", map[string]string{"customer_id": "100"}, ordinary); status != 200 {
		t.Fatalf("ordinary %d %#v", status, result)
	}
	disabled := `{"product_id":10,"gift":{"op":"save","expected":null,"value":{"no_auto_gift":false,"enabled":false,"tiers":[{"buy_quantity":10,"gift_product_id":10,"gift_quantity":2,"label":"停用","repeat":false,"split":[{"quantity":1,"business_type":"赠送"},{"quantity":1,"business_type":"促销"}]}]}}}`
	if status, result := policyCall(t, save, "PUT", "/api/admin/customer-policies/100", map[string]string{"customer_id": "100"}, disabled); status != 200 && status != 409 {
		t.Fatalf("disabled %d %#v", status, result)
	}
	if catalog.calls != 0 {
		t.Fatalf("ordinary/disabled requested options: %d", catalog.calls)
	}
}

func TestPolicyGiftHandlersUseRecentSameSourceFallback(t *testing.T) {
	db := policyMigrations(t, "")
	catalog := &countingPolicyCatalog{policyCatalogStub: policyGiftFixture(10)}
	catalog.business = Object{"options": []Object{{"value": "赠送"}, {"value": "促销"}}}
	routes := policyRoutes(t, db, catalog)
	save := routes["PUT /api/admin/customer-policies/{customer_id}"]
	body := `{"product_id":10,"gift":{"op":"save","expected":null,"value":{"no_auto_gift":false,"enabled":true,"tiers":[{"buy_quantity":10,"gift_product_id":10,"gift_quantity":2,"label":"拆分","repeat":false,"split":[{"quantity":1,"business_type":"赠送"},{"quantity":1,"business_type":"促销"}] } ]}}}`
	if status, result := policyCall(t, save, "PUT", "/api/admin/customer-policies/100", map[string]string{"customer_id": "100"}, body); status != 200 {
		t.Fatalf("split save failed, got %d %#v", status, result)
	}
	if catalog.calls != 1 {
		t.Fatalf("expected one option read, got %d", catalog.calls)
	}
}

func TestDefaultGiftSingleSegmentTypePersistsListsAndQuotes(t *testing.T) {
	for _, businessType := range []string{"促销", "样品"} {
		t.Run(businessType, func(t *testing.T) {
			app, catalog := newMainUnitApp(t)
			catalog.business = Object{"degraded": false, "options": []Object{{"value": "正常"}, {"value": "赠送"}, {"value": "促销"}, {"value": "样品"}}}
			routes := policyRoutes(t, app.DB, catalog)
			body, err := json.Marshal(Object{"scope": "all", "product_id": int64(10), "no_auto_gift": false, "enabled": true, "tiers": []Object{{
				"buy_quantity": 1, "gift_product_id": 20, "gift_quantity": 2, "label": "单段业务类型",
				"repeat": false, "split": []Object{{"quantity": 2, "business_type": businessType}},
			}}})
			if err != nil {
				t.Fatal(err)
			}
			if status, result := policyCall(t, routes["POST /api/admin/gift-rules"], "POST", "/api/admin/gift-rules", nil, string(body)); status != 200 {
				t.Fatalf("save default %d %#v", status, result)
			}
			status, listed := policyCall(t, routes["GET /api/admin/gift-rules"], "GET", "/api/admin/gift-rules?scope=all", nil, "")
			if status != 200 {
				t.Fatalf("list defaults %d %#v", status, listed)
			}
			var storedType string
			for _, rule := range Objects(listed["list"]) {
				if Int(rule["product_id"]) != 10 {
					continue
				}
				tiers := Objects(rule["tiers"])
				if len(tiers) == 1 {
					segments := Objects(tiers[0]["split"])
					if len(segments) == 1 {
						storedType = Str(segments[0]["business_type"])
					}
				}
			}
			if storedType != businessType {
				t.Fatalf("list lost business type %q: %#v", businessType, listed)
			}
			for _, scenario := range []struct {
				name     string
				quantity int64
				wantGift bool
			}{{name: "below threshold", quantity: 19}, {name: "threshold met", quantity: 20, wantGift: true}} {
				t.Run(scenario.name, func(t *testing.T) {
					input := orderInput{RequestID: UUID(), CustomerID: 100, Header: mainUnitHeader(), Items: []orderItem{{
						ProductID: 10, Quantity: scenario.quantity, UnitID: mainUnitPtr(int64(1)), BusinessType: mainUnitPtr("正常"), RowKey: mainUnitPtr("default-gift"),
					}}}
					if err := input.prepare(); err != nil {
						t.Fatal(err)
					}
					snapshot, err := app.calculate(t.Context(), policyAdmin(), input, false, nil)
					if err != nil {
						t.Fatal(err)
					}
					lines := Objects(snapshot["lines"])
					var gifts []Object
					for _, line := range lines {
						if line["line_origin"] == "rule_gift" {
							gifts = append(gifts, line)
						}
					}
					if scenario.wantGift {
						if len(gifts) != 1 || gifts[0]["business_type"] != businessType || Int(gifts[0]["quantity"]) != 2 || gifts[0]["gift"] != true {
							t.Fatalf("generated gift mismatch: %#v", lines)
						}
					} else if len(gifts) != 0 {
						t.Fatalf("below threshold unexpectedly generated gifts: %#v", gifts)
					}
				})
			}
		})
	}
}
