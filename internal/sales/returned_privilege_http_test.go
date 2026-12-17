package sales

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type demoContractCatalog struct{ CatalogService }

func (demoContractCatalog) BusinessTypes(context.Context, bool) Object {
	return Object{"options": []Object{{"value": "正常"}, {"value": "常规销售"}, {"value": "赠送"}, {"value": "活动赠送"}, {"value": "促销"}}}
}

func TestWiringReturnedPrivilegeHTTP(t *testing.T) {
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

	adminLogin := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"admin","password":"demo-sales-admin"}`))
	adminLogin.Header.Set("Content-Type", "application/json")
	adminRec := httptest.NewRecorder()
	handler.ServeHTTP(adminRec, adminLogin)
	if adminRec.Code != 200 {
		t.Fatalf("admin login failed: %d %s", adminRec.Code, adminRec.Body.String())
	}
	staffCookie := adminRec.Result().Cookies()[0]

	status, resp := mixedRoleCall(t, handler, staffCookie, http.MethodPut, "/api/admin/customer-policies/1",
		`{"product_id":1,"gift":{"op":"save","expected":null,"value":{"no_auto_gift":false,"tiers":[{"buy_quantity":10,"gift_product_id":1,"gift_quantity":2,"label":"买10赠2"}],"enabled":true}},"freights":[{"expected_revision":null,"expected_unit_cents":null,"unit_cents":150}]}`)
	if status != 200 {
		t.Fatalf("seed policy failed: %d %v", status, resp)
	}

	custHash, err := hashPassword("cust-pass-123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.DB.Exec(`INSERT INTO accounts(username, role, customer_id, customer_name, password_hash, created_at, created_by) VALUES('cust1', 'customer', 1, '客户1', ?, '2026-12-17T00:00:00+08:00', 'admin')`, custHash); err != nil {
		t.Fatal(err)
	}
	custLogin := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"cust1","password":"cust-pass-123"}`))
	custLogin.Header.Set("Content-Type", "application/json")
	custRec := httptest.NewRecorder()
	handler.ServeHTTP(custRec, custLogin)
	if custRec.Code != 200 {
		t.Fatalf("customer login failed: %d %s", custRec.Code, custRec.Body.String())
	}
	custCookie := custRec.Result().Cookies()[0]

	callOK := func(t *testing.T, cookie *http.Cookie, method, path string, payload any) Object {
		t.Helper()
		var body string
		if payload != nil {
			body = jsonText(payload)
		}
		status, result := mixedRoleCall(t, handler, cookie, method, "/api/"+path, body)
		if status != 200 {
			t.Fatalf("%s %s status=%d result=%v", method, path, status, result)
		}
		return result
	}

	input := Object{
		"request_id":  UUID(),
		"customer_id": 1,
		"header":      Object{"invoice_type": "专票 13%", "invoice_tax_rate": 13},
		"items":       []Object{{"row_key": "r1", "product_id": 1, "quantity": 5}},
	}
	input["expected"] = callOK(t, custCookie, http.MethodPost, "quote", input)
	created := callOK(t, custCookie, http.MethodPost, "orders", input)
	orderPath := "orders/" + Str(Obj(created["order"])["id"])

	// 1. Staff returns; customer normal resubmission succeeds (stored receipt #1).
	cleanReturn := callOK(t, staffCookie, http.MethodPost, orderPath+"/actions", "return")
	input["request_id"] = UUID()
	cleanID := Str(input["request_id"])
	cleanBody := jsonText(Object{"input": input, "return_revision": Obj(cleanReturn["order"])["return_revision"]})
	if status, result := mixedRoleCall(t, handler, custCookie, http.MethodPost, "/api/"+orderPath+"/resubmit", cleanBody); status != 200 {
		t.Fatalf("customer clean resubmit failed: %d %v", status, result)
	}

	// 2. Staff returns and overrides manual price to 800 cents/unit -> total 4000 (receipt #2).
	staffReturned := callOK(t, staffCookie, http.MethodPost, orderPath+"/actions", "return")
	input["manual_terms"] = Object{
		"prices": []Object{{"row_key": "r1", "product_id": 1, "price_cents": 800}},
		"gifts":  []Object{},
		"reason": "模拟调价",
	}
	delete(input, "expected")
	input["request_id"] = UUID()
	input["expected"] = callOK(t, staffCookie, http.MethodPost, "quote", input)
	manualResubmit := callOK(t, staffCookie, http.MethodPost, orderPath+"/resubmit", Object{
		"input":           input,
		"return_revision": Obj(staffReturned["order"])["return_revision"],
	})
	if total := Int(Obj(manualResubmit["order"])["total_cents"]); total != 4000 {
		t.Fatalf("manual price resubmit total=%d want 4000", total)
	}

	// 3. Staff returns again -> revision 3, returned, total 4000.
	finalReturned := callOK(t, staffCookie, http.MethodPost, orderPath+"/actions", "return")
	if rev := Int(Obj(finalReturned["order"])["return_revision"]); rev != 3 {
		t.Fatalf("return_revision=%d want 3", rev)
	}

	// 4. Customer GET detail/editor: explicit returned_privilege_blocked=true, no sensitive fields leaked.
	visible := callOK(t, custCookie, http.MethodGet, orderPath, nil)
	if visible["returned_privilege_blocked"] != true {
		t.Fatalf("expected returned_privilege_blocked=true, got %v", visible["returned_privilege_blocked"])
	}
	if visible["can_edit"] != true {
		t.Fatalf("customer must retain can_edit=true for cancel/delete compatibility, got %v", visible["can_edit"])
	}
	visSnap := Obj(visible["snapshot"])
	if visSnap != nil {
		if _, exists := visSnap["manual_terms"]; exists {
			t.Fatalf("customer projection leaked manual_terms")
		}
		for _, line := range Objects(visSnap["lines"]) {
			for _, key := range []string{"catalog_price_cents", "business_type", "business_type_verified"} {
				if _, exists := line[key]; exists {
					t.Fatalf("customer line leaked %s: %v", key, line)
				}
			}
		}
	}

	// 5. Replay of original same-body receipt -> 200 returned 4000 (no new receipt).
	replayStatus, replayBody := mixedRoleCall(t, handler, custCookie, http.MethodPost, "/api/"+orderPath+"/resubmit", cleanBody)
	if replayStatus != 200 {
		t.Fatalf("replay clean receipt status=%d body=%v", replayStatus, replayBody)
	}
	if state := Str(Obj(replayBody["order"])["state"]); state != "returned" {
		t.Fatalf("replay state=%s want returned", state)
	}
	if total := Int(Obj(replayBody["order"])["total_cents"]); total != 4000 {
		t.Fatalf("replay total=%d want 4000", total)
	}

	// 6. Conflict 409 controls: same ID different version, new ID old version.
	if status, _ := mixedRoleCall(t, handler, custCookie, http.MethodPost, "/api/"+orderPath+"/resubmit",
		strings.Replace(cleanBody, `"return_revision":1`, `"return_revision":3`, 1)); status != 409 {
		t.Fatalf("same ID changed revision status=%d want 409", status)
	}
	if status, _ := mixedRoleCall(t, handler, custCookie, http.MethodPost, "/api/"+orderPath+"/resubmit",
		strings.Replace(cleanBody, cleanID, UUID(), 1)); status != 409 {
		t.Fatalf("new ID old revision status=%d want 409", status)
	}

	// Capture DB state before unauthorized resubmit.
	snapshotSQL := func() (count, total, rev, freight, linePrice int64, orderSnap string) {
		t.Helper()
		if err := app.DB.QueryRow("SELECT count(*), max(orders.total_cents), max(orders.return_revision), max(orders.snapshot) FROM order_resubmissions JOIN orders ON orders.id=order_resubmissions.order_id").Scan(&count, &total, &rev, &orderSnap); err != nil {
			t.Fatal(err)
		}
		var snap Object
		if Decode([]byte(orderSnap), &snap) != nil {
			t.Fatal("decode stored snapshot")
		}
		freight = Int(snap["freight_cents"])
		for _, line := range Objects(snap["lines"]) {
			if line["row_key"] == "r1" {
				linePrice = Int(line["price_cents"])
			}
		}
		return
	}
	beforeCount, beforeTotal, beforeRev, beforeFreight, beforePrice, beforeSnap := snapshotSQL()
	if beforeCount != 2 || beforeTotal != 4000 || beforeRev != 3 || beforeFreight != 750 || beforePrice != 800 {
		t.Fatalf("unexpected pre-403 DB state: count=%d total=%d rev=%d freight=%d price=%d", beforeCount, beforeTotal, beforeRev, beforeFreight, beforePrice)
	}

	// 7. Customer new request ID with current revision 3 and fresh catalog quote -> 403 and ZERO DB mutation.
	delete(input, "manual_terms")
	delete(input, "expected")
	input["request_id"] = UUID()
	input["expected"] = callOK(t, custCookie, http.MethodPost, "quote", input)
	blockedStatus, blockedBody := mixedRoleCall(t, handler, custCookie, http.MethodPost, "/api/"+orderPath+"/resubmit", jsonText(Object{
		"input":           input,
		"return_revision": int64(3),
	}))
	if blockedStatus != 403 {
		t.Fatalf("customer privileged resubmit status=%d want 403 body=%v", blockedStatus, blockedBody)
	}
	afterCount, afterTotal, afterRev, afterFreight, afterPrice, afterSnap := snapshotSQL()
	if afterCount != beforeCount || afterTotal != beforeTotal || afterRev != beforeRev || afterFreight != beforeFreight || afterPrice != beforePrice || afterSnap != beforeSnap {
		t.Fatalf("403 mutated DB: before=(%d,%d,%d,%d,%d) after=(%d,%d,%d,%d,%d)", beforeCount, beforeTotal, beforeRev, beforeFreight, beforePrice, afterCount, afterTotal, afterRev, afterFreight, afterPrice)
	}

	// 8. Staff can still resubmit the returned order with current revision 3.
	delete(input, "expected")
	input["request_id"] = UUID()
	input["expected"] = callOK(t, staffCookie, http.MethodPost, "quote", input)
	staffResubmit := callOK(t, staffCookie, http.MethodPost, orderPath+"/resubmit", Object{
		"input":           input,
		"return_revision": int64(3),
	})
	if state := Str(Obj(staffResubmit["order"])["state"]); state != "pending" {
		t.Fatalf("staff resubmit state=%s want pending", state)
	}
}

func TestReturnedBusinessTypeReplayConsistency(t *testing.T) {
	for _, tc := range []struct {
		name           string
		explicitType   string
		wantBlocked    bool
		wantResubmit   int
		wantOrderState string
	}{
		{name: "custom_normal_sales", explicitType: "常规销售", wantBlocked: false, wantResubmit: 200, wantOrderState: "pending"},
		{name: "literal_normal_requires_staff", explicitType: "正常", wantBlocked: true, wantResubmit: 403, wantOrderState: "returned"},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			app.Contract = &contractService{app: app, write: Object{
				"normal_business_type_value": "常规销售",
				"gift_business_type_value":   "活动赠送",
			}}

			custHash, err := hashPassword("cust-pass-123")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = app.DB.Exec(`INSERT INTO accounts(username, role, customer_id, customer_name, password_hash, created_at, created_by) VALUES('cust1', 'customer', 1, '客户1', ?, '2026-12-17T00:00:00+08:00', 'admin')`, custHash); err != nil {
				t.Fatal(err)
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
			custCookie := login("cust1", "cust-pass-123")
			call := func(cookie *http.Cookie, method, path string, payload any, want int) Object {
				t.Helper()
				var body string
				if payload != nil {
					body = jsonText(payload)
				}
				status, result := mixedRoleCall(t, handler, cookie, method, "/api/"+path, body)
				if status != want {
					t.Fatalf("%s %s status=%d want %d result=%v", method, path, status, want, result)
				}
				return result
			}

			customerInput := Object{
				"request_id":  UUID(),
				"customer_id": 1,
				"header":      Object{"invoice_type": "不开票", "invoice_tax_rate": 0},
				"items":       []Object{{"row_key": "r1", "product_id": 1, "quantity": 5}},
			}
			customerInput["expected"] = call(custCookie, http.MethodPost, "quote", customerInput, 200)
			created := call(custCookie, http.MethodPost, "orders", customerInput, 200)
			orderID := Str(Obj(created["order"])["id"])
			orderPath := "orders/" + orderID
			call(staffCookie, http.MethodPost, orderPath+"/actions", "return", 200)

			customerResubmitInput := Object{
				"request_id":  UUID(),
				"customer_id": 1,
				"header":      Object{"invoice_type": "不开票", "invoice_tax_rate": 0},
				"items":       []Object{{"row_key": "r1", "product_id": 1, "quantity": 5}},
			}
			customerResubmitInput["expected"] = call(custCookie, http.MethodPost, "quote", customerResubmitInput, 200)
			customerResubmitBody := Object{"input": customerResubmitInput, "return_revision": 1}
			call(custCookie, http.MethodPost, orderPath+"/resubmit", customerResubmitBody, 200)
			call(staffCookie, http.MethodPost, orderPath+"/actions", "return", 200)

			staffInput := Object{
				"request_id":  UUID(),
				"customer_id": 1,
				"header":      Object{"invoice_type": "不开票", "invoice_tax_rate": 0},
				"items":       []Object{{"row_key": "r1", "product_id": 1, "quantity": 5, "business_type": tc.explicitType}},
			}
			staffInput["expected"] = call(staffCookie, http.MethodPost, "quote", staffInput, 200)
			call(staffCookie, http.MethodPost, orderPath+"/resubmit", Object{"input": staffInput, "return_revision": 2}, 200)
			call(staffCookie, http.MethodPost, orderPath+"/actions", "return", 200)

			views := map[string]Object{
				"detail":         call(custCookie, http.MethodGet, orderPath, nil, 200),
				"createReplay":   call(custCookie, http.MethodPost, "orders", customerInput, 200),
				"resubmitReplay": call(custCookie, http.MethodPost, orderPath+"/resubmit", customerResubmitBody, 200),
			}
			var rows []Object
			if err = Decode([]byte(Str(call(custCookie, http.MethodGet, "orders", nil, 200)["raw"])), &rows); err != nil {
				t.Fatal(err)
			}
			for _, row := range rows {
				if Obj(row["order"])["id"] == orderID {
					views["list"] = row
				}
			}
			if views["list"] == nil {
				t.Fatalf("order %s missing from customer list", orderID)
			}
			for label, view := range views {
				if view["returned_privilege_blocked"] != tc.wantBlocked {
					t.Errorf("%s returned_privilege_blocked=%v want %v", label, view["returned_privilege_blocked"], tc.wantBlocked)
				}
				if view["can_edit"] != true {
					t.Errorf("%s can_edit=%v want true", label, view["can_edit"])
				}
			}
			freshInput := Object{
				"request_id":  UUID(),
				"customer_id": 1,
				"header":      Object{"invoice_type": "不开票", "invoice_tax_rate": 0},
				"items":       []Object{{"row_key": "r1", "product_id": 1, "quantity": 5}},
			}
			freshInput["expected"] = call(custCookie, http.MethodPost, "quote", freshInput, 200)
			status, result := mixedRoleCall(t, handler, custCookie, http.MethodPost, "/api/"+orderPath+"/resubmit",
				jsonText(Object{"input": freshInput, "return_revision": 3}))
			if status != tc.wantResubmit {
				t.Fatalf("customer actual resubmit status=%d want %d result=%v", status, tc.wantResubmit, result)
			}
			finalDetail := call(custCookie, http.MethodGet, orderPath, nil, 200)
			if state := Str(Obj(finalDetail["order"])["state"]); state != tc.wantOrderState {
				t.Fatalf("order state=%s want %s", state, tc.wantOrderState)
			}
		})
	}
}
