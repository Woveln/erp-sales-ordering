package sales

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSelectedShippingAfterAttach(t *testing.T) {
	for _, mode := range []string{"direct", "finance", "existing", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			env := newShippingTestEnv(t)
			env.ship.isolatedWriteProof = nil
			env.bridge.manualWrite = true
			if mode == "existing" {
				env.bridge.setState(shippingBridgeState{Present: true, Fields: shippingFiveFields{Address: shippingText("原址")}})
			}
			if mode == "unknown" {
				env.bridge.setFail(&shippingPutFail{Status: 504, Code: "upstream_timeout"})
			}
			owner := shippingOwner()
			input, err := env.preparedInput(owner, shippingOrderInput(shippingSelectionFixture(), "delivery"))
			if err != nil {
				t.Fatal(err)
			}
			view, err := env.app.createOrder(t.Context(), owner, input, mode != "finance")
			if err != nil {
				t.Fatal(err)
			}
			if mode == "finance" {
				view, err = shippingFinanceApprove(env, input.RequestID)
				if err != nil {
					t.Fatal(err)
				}
			}
			env = env.restart()
			want := "verified"
			if mode == "unknown" {
				want = "pending_verification"
			} else if mode == "existing" {
				want = "conflict"
			}
			for _, response := range []Object{view, shippingViewOf(t, env, owner, input.RequestID)} {
				if got, _ := shippingOrderStatus(response); got != want {
					t.Fatalf("status=%s want %s", got, want)
				}
			}
			if _, err := env.app.verifiedAttachedOrder(t.Context(), owner, input.RequestID, nil); err != nil {
				t.Fatal(err)
			}
			approvals, rebates := shippingContractEvents(t, env, input.RequestID)
			_, list, get, put, saves := env.bridge.counts()
			t.Logf("status=%v list/get/put/save=%d/%d/%d/%d", view["shipping_after_add"], list, get, put, saves)
			if approvals != 1 || rebates != 1 || len(shippingCatalogAdds(env)) != 1 {
				t.Fatal("approval, rebate or add count changed")
			}
			if mode == "existing" {
				if put != 0 || saves != 0 {
					t.Fatal("replaced existing address")
				}
				return
			}
			wantGets := 3 // Includes the address verification after the POST receipt.
			if mode == "unknown" {
				wantGets = 2
			}
			if get != wantGets || put != 0 {
				t.Fatalf("unexpected address attempts get=%d put=%d", get, put)
			}
			if mode == "unknown" {
				if saves != 0 || view["shipping_after_add"] != "check_required" {
					t.Fatal("unknown result not reported")
				}
				return
			}
			if saves != 1 || view["shipping_after_add"] != "verified" {
				t.Fatal("missing verified write")
			}
		})
	}
}

func TestManualShippingAfterAdd(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure *shippingPutFail
		status  int
	}{
		{"success", nil, 200},
		{"replace", nil, 200},
		{"replace-mixed-zero", nil, 200},
		{"conflict", &shippingPutFail{Status: 409, Code: "state_conflict"}, 409},
		{"timeout", &shippingPutFail{Status: 504, Code: "upstream_timeout"}, 502},
		{"timeout-committed", &shippingPutFail{Status: 504, Code: "upstream_timeout", Commit: true}, 200},
		{"timeout-mismatch", &shippingPutFail{Status: 504, Code: "upstream_timeout", Commit: true, ReadbackBad: true}, 502},
	} {
		t.Run(tc.name, func(t *testing.T) { testManualShipping(t, tc.name, tc.failure, tc.status) })
	}
}

func TestManualShippingHandlerRejectsUnauthenticatedRequests(t *testing.T) {
	env := newShippingTestEnv(t)
	app := env.app
	handler := app.protect("PUT /api/orders/{id}/shipping-address", env.contract.manualShipping)
	const sessionID = "9ea19448-3fa2-4495-a33b-6302ed8f2c1d"
	app.Auth.sessions = map[string]session{}
	app.Auth.sessions[sessionID] = session{user: shippingOwner(), expires: time.Now().Add(time.Minute)}
	req := httptest.NewRequest(http.MethodPut, "/api/orders/missing/shipping-address", strings.NewReader("not-json"))
	req.SetPathValue("id", "missing")
	req.AddCookie(&http.Cookie{Name: "sales_session", Value: sessionID})
	req.Header.Set("Content-Type", "application/json")
	req.Pattern = "PUT /api/orders/{id}/shipping-address"
	writer := httptest.NewRecorder()
	handler(writer, req)
	if writer.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", writer.Code, writer.Body.String())
	}
	if !strings.Contains(writer.Body.String(), "JSON") && !strings.Contains(writer.Body.String(), "json") {
		t.Fatalf("unexpected parse response: %s", writer.Body.String())
	}
}

func TestManualShippingHandlerAuditsRejectedRequests(t *testing.T) {
	env := newShippingTestEnv(t)
	const sessionID = "9ea19448-3fa2-4495-a33b-6302ed8f2c1d"
	env.app.Auth.sessions = map[string]session{sessionID: {user: shippingOwner(), expires: time.Now().Add(time.Minute)}}
	handler := env.app.protect("PUT /api/orders/{id}/shipping-address", env.contract.manualShipping)
	req := httptest.NewRequest(http.MethodPut, "/api/orders/missing/shipping-address", strings.NewReader("not-json"))
	req.SetPathValue("id", "missing")
	req.AddCookie(&http.Cookie{Name: "sales_session", Value: sessionID})
	req.Header.Set("Content-Type", "application/json")
	req.Pattern = "PUT /api/orders/{id}/shipping-address"
	writer := httptest.NewRecorder()
	handler(writer, req)
	if writer.Code != http.StatusBadRequest || !strings.Contains(writer.Body.String(), "JSON") && !strings.Contains(writer.Body.String(), "json") {
		t.Fatalf("status=%d body=%s", writer.Code, writer.Body.String())
	}
}

func testManualShipping(t *testing.T, name string, failure *shippingPutFail, status int) {
	env := newShippingTestEnv(t)
	env.ship.isolatedWriteProof = nil
	env.bridge.manualWrite = true
	// Production Bridge v2 exposes the submission-ledger capability as
	// manual_write and may omit the legacy modify_write flag.
	env.bridge.modifyWrite = false
	owner := shippingOwner()
	input := shippingOrderInput(nil, "delivery")
	if name == "replace-mixed-zero" {
		input.Items = append(input.Items, orderItem{ProductID: 1, Quantity: 1, BusinessType: shippingText("赠送")})
	}
	prepared, err := env.preparedInput(owner, input)
	if err != nil {
		t.Fatal(err)
	}
	view, err := env.app.createOrder(t.Context(), owner, prepared, true)
	if err != nil {
		t.Fatal(err)
	}
	id := Str(Obj(view["order"])["id"])
	approvals, rebates := shippingContractEvents(t, env, id)
	call := func(user Identity, method string, input Object) (Object, error) {
		data, _ := json.Marshal(input)
		req := httptest.NewRequest(method, "/api/orders/"+id+"/shipping-address", bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		req.Pattern = method + " /api/orders/{id}/shipping-address"
		req.SetPathValue("id", id)
		out := httptest.NewRecorder()
		err := env.contract.manualShipping(out, req, user)
		var result Object
		if err == nil {
			if decodeErr := json.Unmarshal(out.Body.Bytes(), &result); decodeErr != nil {
				t.Fatal(decodeErr)
			}
		}
		return result, err
	}
	for _, denied := range []Identity{{Username: "other", Token: "token"}, {Username: owner.Username}, {Username: "finance", ReviewFinance: true}, {Username: "customer7", CustomerID: 7}} {
		for _, method := range []string{"GET", "PUT"} {
			if _, err := call(denied, method, Object{"address_id": "1", "expected_address_version": "v", "expected_contract_version": "v", "confirmation_id": "invalid", "expected_address_revision": "r", "replace_existing": false}); err == nil {
				t.Fatal("unauthorized shipping operation allowed")
			}
		}
	}
	if name == "replace-mixed-zero" {
		rows := Objects(env.catalog.contract["contractlist"])
		prices := map[string]int64{}
		for _, row := range rows {
			price, valid := contractScale(row["priceAfterTax"], 2)
			if !valid {
				t.Fatal("missing contract price")
			}
			prices[Str(row[contractBusiness])] = price
		}
		if gift, found := prices["赠送"]; !found || gift != 0 || prices["正常"] != 1000 || len(rows) != 2 {
			t.Fatalf("unexpected mixed contract prices: %v", prices)
		}
	}
	if name == "replace" || name == "replace-mixed-zero" {
		env.bridge.setState(shippingBridgeState{Present: true, Fields: shippingFiveFields{Address: shippingText("旧地址")}})
	}
	if name == "timeout-committed" {
		env.bridge.submissionLedgerState = "confirmed"
	}
	initial, err := call(owner, "GET", nil)
	if err != nil {
		t.Fatal(err)
	}
	entry := shippingAddressFixture()
	if name == "replace-mixed-zero" && initial["has_existing"] != true {
		t.Fatal("expected existing address before replacement")
	}
	body := Object{"address_id": entry.AddressID, "expected_address_version": entry.AddressVersion, "expected_contract_version": initial["contract_version"], "confirmation_id": initial["confirmation_id"], "expected_address_revision": initial["address_revision"], "replace_existing": initial["has_existing"]}
	env.bridge.setFail(failure)
	result, err := call(owner, "PUT", body)
	if status != 200 {
		if api, ok := err.(*APIError); !ok || api.Status != status {
			t.Fatalf("expected %d, got %v", status, err)
		}
	} else if err != nil || result["verified"] != true {
		t.Fatalf("manual update: %v", err)
	}
	_, list, get, put, _ := env.bridge.counts()
	if list != 2 || put != 0 || env.bridge.postCount() != 1 {
		t.Fatalf("list/get/put/post=%d/%d/%d/%d", list, get, put, env.bridge.postCount())
	}
	if status == 502 {
		// A confirmed ledger must not verify a missing or mismatched address.
		env.bridge.mu.Lock()
		env.bridge.submissionLedgerState = "confirmed"
		env.bridge.mu.Unlock()
	}
	env = env.restart()
	checkStatus := func(want string) {
		t.Helper()
		if got, _ := shippingOrderStatus(shippingViewOf(t, env, owner, id)); got != want {
			t.Fatalf("status=%s want %s", got, want)
		}
	}
	if _, err := call(owner, "GET", nil); err != nil {
		t.Fatal(err)
	}
	checkStatus(map[int]string{200: "verified", 409: "conflict", 502: "pending_verification"}[status])
	env.bridge.setState(shippingBridgeState{})
	if _, err := call(owner, "PUT", body); err == nil {
		t.Fatal("replay after restart allowed")
	}
	if status == 502 {
		pending, err := call(owner, "GET", nil)
		if err != nil || pending["pending"] != true || pending["writable"] != false {
			t.Fatal("unknown result must remain read-only")
		}
		checkStatus("pending_verification")
		env.bridge.setState(shippingBridgeState{Present: true, Fields: shippingFieldsOf(entry)})
		if _, err := call(owner, "GET", nil); err != nil {
			t.Fatal(err)
		}
		checkStatus("verified")
	}
	env.bridge.mu.Lock()
	env.bridge.manualWrite = false
	env.bridge.mu.Unlock()
	old, err := call(owner, "GET", nil)
	if err != nil || old["writable"] != false {
		t.Fatalf("old bridge: %v", err)
	}
	if _, err := call(owner, "PUT", body); err == nil {
		t.Fatal("old bridge write allowed")
	}
	after, entries := shippingContractEvents(t, env, id)
	_, _, _, writes, _ := env.bridge.counts()
	if writes != 0 || env.bridge.postCount() != 1 || len(shippingCatalogAdds(env)) != 1 || after != approvals || entries != rebates {
		t.Fatal("unexpected repeated side effects")
	}
}
