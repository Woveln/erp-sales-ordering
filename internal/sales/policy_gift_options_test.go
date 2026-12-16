package sales

import (
	"context"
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
	catalog := &countingPolicyCatalog{policyCatalogStub: &policyCatalogStub{
		customers: []Object{{"id": int64(100), "name": "模拟客户"}},
		products:  []Object{{"id": int64(10), "name": "模拟商品", "code": "P10", "units": map[int64]string{7: "箱"}}},
		business:  Object{"options": []Object{{"value": "赠送"}, {"value": "促销"}}},
	}}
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
