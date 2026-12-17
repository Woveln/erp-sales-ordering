package sales

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func mixedRoleCall(t *testing.T, handler http.Handler, cookie *http.Cookie, method, path, body string) (int, Object) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if method != http.MethodGet && method != http.MethodHead && strings.HasPrefix(path, "/api/admin/") {
		req.Header.Set(PolicySchemaHeader, PolicySchemaVersion)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var out Object
	if len(rec.Body.Bytes()) > 0 && Decode(rec.Body.Bytes(), &out) != nil {
		out = Object{"raw": rec.Body.String()}
	}
	return rec.Code, out
}

func TestMixedWarehouseRoleFinalizationHTTP(t *testing.T) {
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

	// Login as admin (staff).
	loginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"admin","password":"demo-sales-admin"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	handler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != 200 {
		t.Fatalf("admin login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	staffCookie := loginRec.Result().Cookies()[0]

	// Seed gift rule: buy 10 of product 1 -> get 2 of product 1; and freight rule 150 cents.
	status, resp := mixedRoleCall(t, handler, staffCookie, http.MethodPut, "/api/admin/customer-policies/1",
		`{"product_id":1,"gift":{"op":"save","expected":null,"value":{"no_auto_gift":false,"tiers":[{"buy_quantity":10,"gift_product_id":1,"gift_quantity":2,"label":"买10赠2"}],"enabled":true}},"freights":[{"expected_revision":null,"expected_unit_cents":null,"unit_cents":150}]}`)
	if status != 200 {
		t.Fatalf("seed policy failed: %d %v", status, resp)
	}

	// Create and login as customer account for customer_id=1.
	custHash, err := hashPassword("cust-pass-123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.DB.Exec(`INSERT INTO accounts(username, role, customer_id, customer_name, password_hash, created_at, created_by) VALUES('cust1', 'customer', 1, '客户1', ?, '2026-12-17T00:00:00+08:00', 'admin')`, custHash); err != nil {
		t.Fatal(err)
	}
	custLoginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"cust1","password":"cust-pass-123"}`))
	custLoginReq.Header.Set("Content-Type", "application/json")
	custLoginRec := httptest.NewRecorder()
	handler.ServeHTTP(custLoginRec, custLoginReq)
	if custLoginRec.Code != 200 {
		t.Fatalf("customer login failed: %d %s", custLoginRec.Code, custLoginRec.Body.String())
	}
	custCookie := custLoginRec.Result().Cookies()[0]

	// 1. Customer mixed-warehouse 5+5 (triggers gift) -> 400 on both quote and orders, with line_errors and no rule leak.
	mixedPayload := Object{
		"request_id":  UUID(),
		"customer_id": 1,
		"header":      Object{"invoice_type": "不开票", "invoice_tax_rate": 0},
		"items": []Object{
			{"product_id": 1, "quantity": 5, "warehouse": "A仓", "note": "实购备注1"},
			{"product_id": 1, "quantity": 5, "warehouse": "B仓", "note": "实购备注2"},
		},
	}
	status, resp = mixedRoleCall(t, handler, custCookie, http.MethodPost, "/api/quote", jsonText(mixedPayload))
	if status != 400 || !strings.Contains(Str(resp["error"]), "同一商品的出库信息不一致") {
		t.Fatalf("customer mixed quote: expected 400 conflict, got %d %v", status, resp)
	}
	if len(Objects(resp["line_errors"])) != 2 || Str(Objects(resp["line_errors"])[0]["code"]) != "gift_assignment_conflict" {
		t.Fatalf("customer mixed quote line_errors mismatch: %v", resp["line_errors"])
	}
	if strings.Contains(jsonText(resp), "买10赠2") || strings.Contains(jsonText(resp), "gift-1-") {
		t.Fatalf("customer mixed error leaked internal rule info: %v", resp)
	}
	status, resp = mixedRoleCall(t, handler, custCookie, http.MethodPost, "/api/orders", jsonText(mixedPayload))
	if status != 400 || !strings.Contains(Str(resp["error"]), "同一商品的出库信息不一致") {
		t.Fatalf("customer mixed order: expected 400 conflict, got %d %v", status, resp)
	}

	// 2. Customer mixed-warehouse 4+4 (no gift triggered) -> 200 on quote and submit.
	noGiftPayload := Object{
		"request_id":  UUID(),
		"customer_id": 1,
		"header":      Object{"invoice_type": "不开票", "invoice_tax_rate": 0},
		"items": []Object{
			{"product_id": 1, "quantity": 4, "warehouse": "A仓"},
			{"product_id": 1, "quantity": 4, "warehouse": "B仓"},
		},
	}
	status, noGiftQuote := mixedRoleCall(t, handler, custCookie, http.MethodPost, "/api/quote", jsonText(noGiftPayload))
	if status != 200 {
		t.Fatalf("customer mixed no-gift quote: expected 200, got %d %v", status, noGiftQuote)
	}
	noGiftPayload["expected"] = noGiftQuote
	status, noGiftOrder := mixedRoleCall(t, handler, custCookie, http.MethodPost, "/api/orders", jsonText(noGiftPayload))
	if status != 200 {
		t.Fatalf("customer mixed no-gift order: expected 200, got %d %v", status, noGiftOrder)
	}

	// 3. Customer same-warehouse 5+5 -> 200, gift inherits A仓, projection strips policy_quantity/rule label/rule id, keeps purchased note.
	samePayload := Object{
		"request_id":  UUID(),
		"customer_id": 1,
		"header":      Object{"invoice_type": "不开票", "invoice_tax_rate": 0},
		"items": []Object{
			{"product_id": 1, "quantity": 5, "warehouse": "A仓", "note": "保留备注"},
			{"product_id": 1, "quantity": 5, "warehouse": "A仓"},
		},
	}
	status, sameQuote := mixedRoleCall(t, handler, custCookie, http.MethodPost, "/api/quote", jsonText(samePayload))
	if status != 200 {
		t.Fatalf("customer same-warehouse quote: expected 200, got %d %v", status, sameQuote)
	}
	lines := Objects(sameQuote["lines"])
	if len(lines) != 3 {
		t.Fatalf("expected 3 lines (2 sale + 1 gift), got %d", len(lines))
	}
	if Str(lines[0]["note"]) != "保留备注" {
		t.Fatalf("purchased note lost: %v", lines[0]["note"])
	}
	var giftLine Object
	for _, line := range lines {
		if line["gift"] == true {
			giftLine = line
			break
		}
	}
	if Str(giftLine["warehouse"]) != "A仓" || Str(giftLine["note"]) != "搭赠" || Str(giftLine["row_key"]) != "auto-gift-1" {
		t.Fatalf("customer gift projection mismatch: %v", giftLine)
	}
	for _, line := range lines {
		if _, has := line["policy_quantity"]; has {
			t.Fatalf("customer projection leaked policy_quantity: %v", line)
		}
	}
	samePayload["expected"] = sameQuote
	status, sameOrder := mixedRoleCall(t, handler, custCookie, http.MethodPost, "/api/orders", jsonText(samePayload))
	if status != 200 {
		t.Fatalf("customer same-warehouse order: expected 200, got %d %v", status, sameOrder)
	}

	// 4. Customer manual freight override (including 0) -> 403.
	for _, rate := range []int{150, 0} {
		freightPayload := Object{
			"request_id":  UUID(),
			"customer_id": 1,
			"header":      Object{"invoice_type": "不开票", "invoice_tax_rate": 0},
			"items":       []Object{{"product_id": 1, "quantity": 2, "freight_unit_cents": rate}},
		}
		status, resp = mixedRoleCall(t, handler, custCookie, http.MethodPost, "/api/quote", jsonText(freightPayload))
		if status != 403 {
			t.Fatalf("customer freight %d: expected 403, got %d %v", rate, status, resp)
		}
	}

	// 5. Staff same-warehouse with stale gift_details ("D仓" or empty) -> quote 200 ignores & prunes; submit 409.
	staffSamePayload := Object{
		"request_id":  UUID(),
		"customer_id": 1,
		"header":      Object{"invoice_type": "不开票", "invoice_tax_rate": 0},
		"items": []Object{
			{"row_key": "r1", "product_id": 1, "quantity": 5, "warehouse": "A仓"},
			{"row_key": "r2", "product_id": 1, "quantity": 5, "warehouse": "A仓"},
		},
		"manual_terms": Object{
			"reason":       "",
			"prices":       []Object{},
			"gifts":        []Object{},
			"gift_details": []Object{{"row_key": "gift-1-r1", "warehouse": "D仓", "storage_location": "", "outbound_method": ""}},
		},
	}
	status, staffSameQuote := mixedRoleCall(t, handler, staffCookie, http.MethodPost, "/api/quote", jsonText(staffSamePayload))
	if status != 200 {
		t.Fatalf("staff same-warehouse quote with stale gift_details: expected 200, got %d %v", status, staffSameQuote)
	}
	staffLines := Objects(staffSameQuote["lines"])
	var staffGift Object
	for _, line := range staffLines {
		if line["gift"] == true {
			staffGift = line
			break
		}
	}
	if Str(staffGift["warehouse"]) != "A仓" {
		t.Fatalf("stale gift_details overwrote same-warehouse gift: %v", staffGift)
	}
	if _, hasTerms := staffSameQuote["manual_terms"]; hasTerms {
		t.Fatalf("expected stale gift_details pruned from snapshot manual_terms, got %v", staffSameQuote["manual_terms"])
	}
	staffSamePayload["expected"] = staffSameQuote
	status, resp = mixedRoleCall(t, handler, staffCookie, http.MethodPost, "/api/orders", jsonText(staffSamePayload))
	if status != 409 {
		t.Fatalf("staff submit with stale gift_details: expected 409, got %d %v", status, resp)
	}

	// 6. Staff mixed-warehouse: empty gift_details keeps requires_gift_assignment=true & blocks submit; valid "D仓" succeeds.
	staffMixedEmpty := Object{
		"request_id":  UUID(),
		"customer_id": 1,
		"header":      Object{"invoice_type": "不开票", "invoice_tax_rate": 0},
		"items": []Object{
			{"row_key": "r1", "product_id": 1, "quantity": 5, "warehouse": "A仓"},
			{"row_key": "r2", "product_id": 1, "quantity": 5, "warehouse": "B仓"},
		},
		"manual_terms": Object{
			"reason":       "",
			"prices":       []Object{},
			"gifts":        []Object{},
			"gift_details": []Object{{"row_key": "gift-1-r1", "warehouse": "", "storage_location": "", "outbound_method": ""}},
		},
	}
	status, draftQuote := mixedRoleCall(t, handler, staffCookie, http.MethodPost, "/api/quote", jsonText(staffMixedEmpty))
	var draftGift Object
	for _, line := range Objects(draftQuote["lines"]) {
		if line["gift"] == true {
			draftGift = line
			break
		}
	}
	if status != 200 || draftGift["requires_gift_assignment"] != true {
		t.Fatalf("staff mixed empty gift_details quote mismatch: %d %v", status, draftQuote)
	}
	staffMixedValid := Object{
		"request_id":  UUID(),
		"customer_id": 1,
		"header":      Object{"invoice_type": "不开票", "invoice_tax_rate": 0},
		"items": []Object{
			{"row_key": "r1", "product_id": 1, "quantity": 5, "warehouse": "A仓"},
			{"row_key": "r2", "product_id": 1, "quantity": 5, "warehouse": "B仓"},
		},
		"manual_terms": Object{
			"reason":       "",
			"prices":       []Object{},
			"gifts":        []Object{},
			"gift_details": []Object{{"row_key": "gift-1-r1", "warehouse": "D仓", "storage_location": "", "outbound_method": ""}},
		},
	}
	status, validQuote := mixedRoleCall(t, handler, staffCookie, http.MethodPost, "/api/quote", jsonText(staffMixedValid))
	var validGift Object
	for _, line := range Objects(validQuote["lines"]) {
		if line["gift"] == true {
			validGift = line
			break
		}
	}
	if status != 200 || validGift["requires_gift_assignment"] != false || Str(validGift["warehouse"]) != "D仓" {
		t.Fatalf("staff mixed valid gift_details quote mismatch: %d %v", status, validQuote)
	}
	staffMixedValid["expected"] = validQuote
	status, validOrder := mixedRoleCall(t, handler, staffCookie, http.MethodPost, "/api/orders", jsonText(staffMixedValid))
	if status != 200 {
		t.Fatalf("staff mixed valid order failed: %d %v", status, validOrder)
	}
}

func TestCustomerProjectionNoContractDetailWithConfiguredMapping(t *testing.T) {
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
		write: Object{"sort_name": "销售合同"},
		fields: Object{
			"business_type": "!B__SysCusmf_bt",
			"rebate_unit":   "!B__SysCusmf_ru",
			"rebate_total":  "!B__SysCusmf_rt",
			"freight_total": "!B__SysCusmf_ft",
		},
	}

	login := func(username, password string) *http.Cookie {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"`+username+`","password":"`+password+`"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("login %s failed: %d %s", username, rec.Code, rec.Body.String())
		}
		return rec.Result().Cookies()[0]
	}
	staffCookie := login("admin", "demo-sales-admin")

	custHash, err := hashPassword("cust-pass-123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.DB.Exec(`INSERT INTO accounts(username, role, customer_id, customer_name, password_hash, created_at, created_by) VALUES('cust1', 'customer', 1, '客户1', ?, '2026-12-17T00:00:00+08:00', 'admin')`, custHash); err != nil {
		t.Fatal(err)
	}
	custCookie := login("cust1", "cust-pass-123")

	// Seed rebate + freight policy so configured mapping has real values for staff.
	status, resp := mixedRoleCall(t, handler, staffCookie, http.MethodPut, "/api/admin/customer-policies/1",
		`{"product_id":1,"rebates":[{"type_id":1,"op":"save","expected":null,"value":{"rate_bps":300,"enabled":true}}],"freights":[{"expected_revision":null,"expected_unit_cents":null,"unit_cents":150}]}`)
	if status != 200 {
		t.Fatalf("seed policy failed: %d %v", status, resp)
	}

	reqID := UUID()
	payload := Object{
		"request_id":  reqID,
		"customer_id": 1,
		"header":      Object{"invoice_type": "不开票", "invoice_tax_rate": 0},
		"items":       []Object{{"product_id": 1, "quantity": 2, "warehouse": "A仓", "note": "客户备注"}},
	}

	// 1. Customer quote must NOT contain contract_detail / configured / mapped.
	status, custQuote := mixedRoleCall(t, handler, custCookie, http.MethodPost, "/api/quote", jsonText(payload))
	if status != 200 {
		t.Fatalf("customer quote failed: %d %v", status, custQuote)
	}
	for _, line := range Objects(custQuote["lines"]) {
		if _, has := line["contract_detail"]; has {
			t.Fatalf("customer quote leaked contract_detail: %v", line["contract_detail"])
		}
	}
	if Str(Objects(custQuote["lines"])[0]["note"]) != "客户备注" || Int(custQuote["freight_cents"]) != 300 {
		t.Fatalf("customer quote lost business facts: %v", custQuote)
	}

	// 2. Customer submit with expected + idempotent replay must both succeed without contract_detail.
	payload["expected"] = custQuote
	status, created := mixedRoleCall(t, handler, custCookie, http.MethodPost, "/api/orders", jsonText(payload))
	if status != 200 {
		t.Fatalf("customer submit failed: %d %v", status, created)
	}
	for _, line := range Objects(Obj(created["snapshot"])["lines"]) {
		if _, has := line["contract_detail"]; has {
			t.Fatalf("customer created order leaked contract_detail: %v", line["contract_detail"])
		}
	}
	status, replayed := mixedRoleCall(t, handler, custCookie, http.MethodPost, "/api/orders", jsonText(payload))
	if status != 200 || Str(Obj(replayed["order"])["id"]) != Str(Obj(created["order"])["id"]) {
		t.Fatalf("customer replay failed: %d %v", status, replayed)
	}
	for _, line := range Objects(Obj(replayed["snapshot"])["lines"]) {
		if _, has := line["contract_detail"]; has {
			t.Fatalf("customer replayed order leaked contract_detail: %v", line["contract_detail"])
		}
	}

	// 3. Customer order detail & list must not leak contract_detail.
	orderID := Str(Obj(created["order"])["id"])
	status, detail := mixedRoleCall(t, handler, custCookie, http.MethodGet, "/api/orders/"+orderID, "")
	if status != 200 {
		t.Fatalf("customer order detail failed: %d %v", status, detail)
	}
	for _, line := range Objects(Obj(detail["snapshot"])["lines"]) {
		if _, has := line["contract_detail"]; has {
			t.Fatalf("customer order detail leaked contract_detail: %v", line["contract_detail"])
		}
	}
	status, list := mixedRoleCall(t, handler, custCookie, http.MethodGet, "/api/orders", "")
	if status != 200 || strings.Contains(jsonText(list), "contract_detail") {
		t.Fatalf("customer order list failed or leaked contract_detail: %d %v", status, list)
	}

	// 4. Staff positive control: staff quote MUST still have contract_detail with configured=true and mapped fields.
	staffPayload := Object{
		"request_id":  UUID(),
		"customer_id": 1,
		"header":      Object{"invoice_type": "不开票", "invoice_tax_rate": 0},
		"items":       []Object{{"product_id": 1, "quantity": 2, "warehouse": "A仓"}},
	}
	status, staffQuote := mixedRoleCall(t, handler, staffCookie, http.MethodPost, "/api/quote", jsonText(staffPayload))
	if status != 200 {
		t.Fatalf("staff quote failed: %d %v", status, staffQuote)
	}
	cd := Obj(Objects(staffQuote["lines"])[0]["contract_detail"])
	mapped, _ := cd["mapped"].([]any)
	if cd["configured"] != true || len(mapped) == 0 {
		t.Fatalf("staff quote missing configured contract_detail: %v", cd)
	}
}
