package sales

import (
	"context"
	"encoding/json"
	"math/big"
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
				"buy_quantity": 20, "gift_product_id": 20, "gift_quantity": 2, "label": "单段业务类型",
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
			tx, err := app.DB.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			resolved, err := app.Policy.Resolve(t.Context(), tx, 100, "A类", []PolicyRef{{ProductID: 10, Quantity: 20, MainQuantity: new(big.Rat).SetInt64(20), Eligible: true}}, "2026-12-20")
			if rollbackErr := tx.Rollback(); rollbackErr != nil {
				t.Fatal(rollbackErr)
			}
			if err != nil || len(resolved.Gifts) != 1 || len(resolved.Gifts[0]) != 1 {
				t.Fatalf("saved rule did not resolve at its threshold: %v %#v", err, resolved)
			}
			input := orderInput{RequestID: UUID(), CustomerID: 100, Header: mainUnitHeader(), Items: []orderItem{{
				ProductID: 10, Quantity: 20, UnitID: mainUnitPtr(int64(1)), BusinessType: mainUnitPtr("正常"), RowKey: mainUnitPtr("default-gift"),
			}}}
			if err := input.prepare(); err != nil {
				t.Fatal(err)
			}
			state := &quoteState{
				app: app, user: policyAdmin(), input: input,
				products: map[int64]Object{20: catalog.products[20]},
				refs:     []PolicyRef{{ProductID: 10, UnitID: 1, Quantity: 20, Eligible: true}},
				policies: resolved, usedKeys: map[string]bool{}, failed: map[int]Object{}, mainGroups: map[int64]*purchaseMainGroup{},
			}
			if _, err := state.mainGroup(t.Context(), catalog.products[20]); err != nil {
				t.Fatal(err)
			}
			lines := state.giftLines(0)
			if len(lines) != 1 {
				t.Fatalf("single-segment gift quote should emit one segment: %#v", lines)
			}
			generated := lines[0]
			if generated == nil || generated["business_type"] != businessType || Int(generated["quantity"]) != 2 || generated["gift"] != true {
				t.Fatalf("quote lost generated single-segment type or quantity: %#v", lines)
			}
		})
	}
}
