package sales

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReturnedOrderPrivilegeMatrix(t *testing.T) {
	cust := Identity{Username: "cust1", CustomerID: 1}
	otherCust := Identity{Username: "cust2", CustomerID: 1}
	staff := Identity{Username: "sales1"}
	admin := Identity{Username: "admin", Admin: true}
	finance := Identity{Username: "fin1", ReviewFinance: true}

	cases := []struct {
		name     string
		user     Identity
		state    string
		created  string
		normalBT string
		giftBT   string
		snapshot Object
		wantReq  bool
		wantBlk  bool
	}{
		{
			name:     "customer_plain_catalog_and_rule_freight",
			user:     cust,
			state:    "returned",
			created:  "cust1",
			snapshot: Object{"lines": []Object{{"product_id": 1, "price_source": "catalog", "freight_source": "rule", "business_type": "正常"}}},
			wantReq:  false,
			wantBlk:  false,
		},
		{
			name:     "customer_empty_manual_terms_and_gift_details_only",
			user:     cust,
			state:    "returned",
			created:  "cust1",
			snapshot: Object{"manual_terms": Object{"reason": "", "prices": []Object{}, "gifts": []Object{}, "gift_details": []Object{{"row_key": "gift-1-r1", "warehouse": "D仓"}}}, "lines": []Object{{"product_id": 1, "line_origin": "rule_gift", "gift": true, "rule_source": "customer_product", "business_type": "促销"}}},
			wantReq:  false,
			wantBlk:  false,
		},
		{
			name:     "customer_manual_price_catalog_price_cents",
			user:     cust,
			state:    "returned",
			created:  "cust1",
			snapshot: Object{"lines": []Object{{"product_id": 1, "price_source": "catalog", "catalog_price_cents": int64(9200), "price_cents": int64(800)}}},
			wantReq:  true,
			wantBlk:  true,
		},
		{
			name:     "customer_manual_price_in_manual_terms",
			user:     cust,
			state:    "returned",
			created:  "cust1",
			snapshot: Object{"manual_terms": Object{"reason": "特价", "prices": []Object{{"product_id": 1, "price_cents": 800}}}},
			wantReq:  true,
			wantBlk:  true,
		},
		{
			name:     "customer_manual_freight_zero",
			user:     cust,
			state:    "returned",
			created:  "cust1",
			snapshot: Object{"lines": []Object{{"product_id": 1, "freight_source": "manual", "freight_unit_cents": int64(0)}}},
			wantReq:  true,
			wantBlk:  true,
		},
		{
			name:     "customer_manual_gift_and_legacy_gift",
			user:     cust,
			state:    "returned",
			created:  "cust1",
			snapshot: Object{"lines": []Object{{"product_id": 1, "gift": true, "rule_source": "manual", "line_origin": "manual_gift"}}},
			wantReq:  true,
			wantBlk:  true,
		},
		{
			name:     "customer_non_normal_business_type_default",
			user:     cust,
			state:    "returned",
			created:  "cust1",
			snapshot: Object{"lines": []Object{{"product_id": 1, "business_type": "样品"}}},
			wantReq:  true,
			wantBlk:  true,
		},
		{
			name:     "customer_custom_normal_business_type_allowed",
			user:     cust,
			state:    "returned",
			created:  "cust1",
			normalBT: "常规销售",
			giftBT:   "活动赠送",
			snapshot: Object{"lines": []Object{{"product_id": 1, "business_type": "常规销售"}}},
			wantReq:  false,
			wantBlk:  false,
		},
		{
			name:     "customer_literal_normal_blocked_when_custom_normal",
			user:     cust,
			state:    "returned",
			created:  "cust1",
			normalBT: "常规销售",
			giftBT:   "活动赠送",
			snapshot: Object{"lines": []Object{{"product_id": 1, "business_type": "正常"}}},
			wantReq:  true,
			wantBlk:  true,
		},
		{
			name:     "customer_pending_not_blocked_top_level",
			user:     cust,
			state:    "pending",
			created:  "cust1",
			snapshot: Object{"lines": []Object{{"product_id": 1, "catalog_price_cents": int64(9200)}}},
			wantReq:  true,
			wantBlk:  false,
		},
		{
			name:     "other_customer_cannot_edit_not_blocked_top_level",
			user:     otherCust,
			state:    "returned",
			created:  "cust1",
			snapshot: Object{"lines": []Object{{"product_id": 1, "catalog_price_cents": int64(9200)}}},
			wantReq:  true,
			wantBlk:  false,
		},
		{
			name:     "staff_admin_finance_never_privilege_blocked",
			user:     admin,
			state:    "returned",
			created:  "cust1",
			snapshot: Object{"lines": []Object{{"product_id": 1, "catalog_price_cents": int64(9200)}}},
			wantReq:  false,
			wantBlk:  false,
		},
		{
			name:     "staff_self_never_privilege_blocked",
			user:     staff,
			state:    "returned",
			created:  "sales1",
			snapshot: Object{"lines": []Object{{"product_id": 1, "catalog_price_cents": int64(9200)}}},
			wantReq:  false,
			wantBlk:  false,
		},
		{
			name:     "finance_not_blocked",
			user:     finance,
			state:    "returned",
			created:  "cust1",
			snapshot: Object{"lines": []Object{{"product_id": 1, "catalog_price_cents": int64(9200)}}},
			wantReq:  false,
			wantBlk:  false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotReq := ReturnedOrderRequiresStaffPrivilege(tc.user, tc.snapshot, tc.normalBT, tc.giftBT)
			if gotReq != tc.wantReq {
				t.Fatalf("ReturnedOrderRequiresStaffPrivilege=%v want %v", gotReq, tc.wantReq)
			}
			order := Object{"state": tc.state, "created_by": tc.created, "snapshot": tc.snapshot}
			gotBlk := ReturnedPrivilegeBlocked(order, tc.user, tc.normalBT, tc.giftBT)
			if gotBlk != tc.wantBlk {
				t.Fatalf("ReturnedPrivilegeBlocked=%v want %v", gotBlk, tc.wantBlk)
			}
		})
	}
}

func TestPublicBusinessTypesAndSecondaryReturnProjection(t *testing.T) {
	app := coreApp(t)
	hash, err := hashPassword("demo-sales-admin")
	if err != nil {
		t.Fatal(err)
	}
	app.Auth.hash = hash
	handler, err := app.Router()
	if err != nil {
		t.Fatal(err)
	}
	app.Catalog = demoContractCatalog{app.Catalog}
	app.Contract = &contractService{
		app:   app,
		write: Object{"normal_business_type_value": "常规销售", "gift_business_type_value": "活动赠送"},
	}

	// Staff Public includes normal_business_type and gift_business_type; customer does not.
	staffPub := app.Public(Identity{Username: "admin", Admin: true})
	if Str(staffPub["normal_business_type"]) != "常规销售" || Str(staffPub["gift_business_type"]) != "活动赠送" {
		t.Fatalf("staff Public business types mismatch: %v", staffPub)
	}
	custPub := app.Public(Identity{Username: "cust1", CustomerID: 1})
	if _, has := custPub["normal_business_type"]; has {
		t.Fatalf("customer Public leaked normal_business_type: %v", custPub)
	}

	// Seed customer account and reproduce secondary return projection (40 yuan admin price -> returned).
	custHash, err := hashPassword("cust-pass-123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.DB.Exec(`INSERT INTO accounts(username, role, customer_id, customer_name, password_hash, created_at, created_by) VALUES('cust1', 'customer', 1, '客户1', ?, '2026-12-17T00:00:00+08:00', 'admin')`, custHash); err != nil {
		t.Fatal(err)
	}
	login := func(u, p string) *http.Cookie {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"`+u+`","password":"`+p+`"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("login %s failed: %d", u, rec.Code)
		}
		return rec.Result().Cookies()[0]
	}
	staffCookie := login("admin", "demo-sales-admin")
	custCookie := login("cust1", "cust-pass-123")

	// Customer creates order for 5 units.
	basePayload := Object{
		"request_id":  UUID(),
		"customer_id": 1,
		"header":      Object{"invoice_type": "不开票", "invoice_tax_rate": 0},
		"items":       []Object{{"product_id": 1, "quantity": 5}},
	}
	status, custQuote := mixedRoleCall(t, handler, custCookie, http.MethodPost, "/api/quote", jsonText(basePayload))
	if status != 200 {
		t.Fatalf("cust quote failed: %d %v", status, custQuote)
	}
	basePayload["expected"] = custQuote
	status, created := mixedRoleCall(t, handler, custCookie, http.MethodPost, "/api/orders", jsonText(basePayload))
	if status != 200 {
		t.Fatalf("cust create failed: %d %v", status, created)
	}
	orderID := Str(Obj(created["order"])["id"])

	// Admin returns, resubmits at 800 cents/unit (total 4000 cents = 40 yuan), then returns again.
	status, _ = mixedRoleCall(t, handler, staffCookie, http.MethodPost, "/api/orders/"+orderID+"/actions", `"return"`)
	if status != 200 {
		t.Fatalf("admin first return failed: %d", status)
	}
	adminEdit := Object{
		"request_id":  UUID(),
		"customer_id": 1,
		"header":      Object{"invoice_type": "不开票", "invoice_tax_rate": 0},
		"items":       []Object{{"row_key": "r1", "product_id": 1, "quantity": 5}},
		"manual_terms": Object{
			"reason": "管理员特价",
			"prices": []Object{{"row_key": "r1", "product_id": 1, "price_cents": 800}},
			"gifts":  []Object{},
		},
	}
	status, adminQuote := mixedRoleCall(t, handler, staffCookie, http.MethodPost, "/api/quote", jsonText(adminEdit))
	if status != 200 || Int(adminQuote["total_cents"]) != 4000 {
		t.Fatalf("admin quote failed: %d %v", status, adminQuote)
	}
	adminEdit["expected"] = adminQuote
	resubBody := Object{"return_revision": 1, "input": adminEdit}
	status, resub := mixedRoleCall(t, handler, staffCookie, http.MethodPost, "/api/orders/"+orderID+"/resubmit", jsonText(resubBody))
	if status != 200 {
		t.Fatalf("admin resubmit failed: %d %v", status, resub)
	}
	status, _ = mixedRoleCall(t, handler, staffCookie, http.MethodPost, "/api/orders/"+orderID+"/actions", `"return"`)
	if status != 200 {
		t.Fatalf("admin second return failed: %d", status)
	}

	// Customer GET detail and list must report returned_privilege_blocked=true and keep can_edit=true without leaking manual_terms/catalog_price_cents.
	status, detail := mixedRoleCall(t, handler, custCookie, http.MethodGet, "/api/orders/"+orderID, "")
	if status != 200 || detail["returned_privilege_blocked"] != true || detail["can_edit"] != true {
		t.Fatalf("customer detail projection mismatch: %d %v", status, detail)
	}
	if _, hasTerms := Obj(detail["snapshot"])["manual_terms"]; hasTerms {
		t.Fatalf("customer detail leaked manual_terms")
	}
	// Admin GET detail must report returned_privilege_blocked=false.
	status, adminDetail := mixedRoleCall(t, handler, staffCookie, http.MethodGet, "/api/orders/"+orderID, "")
	if status != 200 || adminDetail["returned_privilege_blocked"] != false || adminDetail["can_edit"] != true {
		t.Fatalf("admin detail projection mismatch: %d %v", status, adminDetail)
	}
}
