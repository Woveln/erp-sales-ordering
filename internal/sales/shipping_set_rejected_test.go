package sales

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestShippingAdminResubmissionProof(t *testing.T) {
	for _, mode := range []string{"approve", "change", "clear", "pickup", "missing", "version"} {
		t.Run(mode, func(t *testing.T) {
			env := newShippingTestEnv(t)
			customer := Identity{Username: "customer7", CustomerID: 7}
			admin := Identity{Username: "admin", Admin: true, Token: "token"}
			ctx := t.Context()
			blank, err := env.preparedInput(customer, shippingOrderInput(nil, "delivery"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err = env.app.createOrder(ctx, customer, blank, false); err != nil {
				t.Fatal(err)
			}
			id := blank.RequestID
			resubmit := func(selection *shippingSelection, delivery string) {
				t.Helper()
				returned, err := env.app.transition(ctx, shippingFinance(), id, "return")
				if err != nil {
					t.Fatal(err)
				}
				revision := Int(Obj(returned["order"])["return_revision"])
				input, err := env.preparedInput(admin, shippingOrderInput(selection, delivery))
				if err != nil {
					t.Fatal(err)
				}
				edit := resubmission{Revision: revision, Input: input}
				if selection != nil {
					if _, err = env.app.resubmit(ctx, customer, id, edit); contractStatus(err) != 403 {
						t.Fatal("customer selection accepted", err)
					}
				}
				view, err := env.app.resubmit(ctx, admin, id, edit)
				if err != nil {
					t.Fatal(err)
				}
				if Obj(view["snapshot"])["shipping_proof"] != nil {
					t.Fatal("private shipping proof exposed")
				}
			}
			resubmit(shippingSelectionFixture(), "delivery")
			switch mode {
			case "change":
				env.bridge.mutateAddress("7", func(entry *shippingAddressEntry) { entry.AddressVersion = "changed" })
				selection := shippingSelectionFixture()
				selection.AddressVersion = "changed"
				resubmit(selection, "delivery")
			case "clear":
				resubmit(nil, "delivery")
			case "pickup":
				resubmit(nil, "pickup")
			case "missing":
				_, err = env.app.DB.Exec(`UPDATE orders SET snapshot=json_remove(snapshot,'$.shipping_proof') WHERE id=?`, id)
			case "version":
				_, err = env.app.DB.Exec(`UPDATE orders SET snapshot=json_set(snapshot,'$.shipping_address.address_version','wrong') WHERE id=?`, id)
			}
			if err != nil {
				t.Fatal(err)
			}
			env = env.restart()
			order, err := ReadOrder(ctx, env.app.DB, id, customer)
			if err != nil || order["created_by"] != customer.Username || order["source"] != "customer" {
				t.Fatal("ownership changed", err)
			}
			_, err = shippingFinanceApprove(env, id)
			_, _, _, puts, saves := env.bridge.counts()
			adds := len(shippingCatalogAdds(env))
			if mode == "missing" || mode == "version" {
				if contractStatus(err) != 403 || adds+puts+saves != 0 {
					t.Fatal("invalid proof", err, adds, puts, saves)
				}
				return
			}
			want := 1
			if mode == "clear" || mode == "pickup" {
				want = 0
			}
			if err != nil || adds != 1 || puts != want || saves != want {
				t.Fatal("approval", err, adds, puts, saves)
			}
		})
	}
}

func TestShippingStaffSelectionPermission(t *testing.T) {
	env := newShippingTestEnv(t)
	customer := Identity{Username: "customer7", CustomerID: 7}
	input := shippingOrderInput(shippingSelectionFixture(), "delivery")
	if _, err := env.preparedInput(customer, input); contractStatus(err) != 403 {
		t.Fatalf("customer quote: %v", err)
	}
	if _, err := env.app.createOrder(t.Context(), customer, input, false); contractStatus(err) != 403 {
		t.Fatalf("customer submit: %v", err)
	}
	id := shippingPreparedPending(t, env)
	if _, err := env.app.DB.Exec(`UPDATE orders SET source='customer',created_by=? WHERE id=?`, customer.Username, id); err != nil {
		t.Fatal(err)
	}
	if _, err := shippingFinanceApprove(env, id); contractStatus(err) != 403 {
		t.Fatalf("legacy approval: %v", err)
	}
	var revision int64
	if _, err := env.contract.Submit(t.Context(), shippingFinance(), id, &revision); contractStatus(err) != 403 {
		t.Fatalf("legacy contract submit: %v", err)
	}
	state, links, approvals := shippingPendingOrderState(t, env, id)
	if _, _, gets, puts, saves := env.bridge.counts(); gets != 0 || puts != 0 || saves != 0 || len(shippingCatalogAdds(env)) != 0 || state != "pending" || links != 0 || approvals != 0 {
		t.Fatalf("unexpected customer operations: %d/%d/%d, %s %d/%d", gets, puts, saves, state, links, approvals)
	}
	for _, delivery := range []string{"delivery", "pickup"} {
		env := newShippingTestEnv(t)
		blank := shippingOrderInput(nil, delivery)
		if delivery == "pickup" {
			blank.ShippingSelection = input.ShippingSelection
		}
		prepared, err := env.preparedInput(customer, blank)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = env.app.createOrder(t.Context(), customer, prepared, false); err != nil {
			t.Fatal(err)
		}
		if _, err = shippingFinanceApprove(env, prepared.RequestID); err != nil {
			t.Fatal(err)
		}
		if _, _, gets, puts, saves := env.bridge.counts(); gets != 0 || puts != 0 || saves != 0 || len(shippingCatalogAdds(env)) != 1 {
			t.Fatalf("%s operations: %d/%d/%d", delivery, gets, puts, saves)
		}
	}
}

func TestPendingLookupDoesNotClaimOrApprove(t *testing.T) {
	env := newShippingTestEnv(t)
	id := shippingPreparedPending(t, env)
	env.bridge.resetCounts()
	for _, actor := range []Identity{shippingOwner(), shippingFinance(), {Username: "customer", CustomerID: 7}} {
		req := httptest.NewRequest(http.MethodGet, "/api/orders/"+id+"/contract-lookup", nil)
		req.SetPathValue("id", id)
		writer := httptest.NewRecorder()
		err := env.contract.lookupHandler(writer, req, actor)
		if !actor.Staff() {
			if contractStatus(err) != 403 {
				t.Fatalf("customer lookup: %v", err)
			}
			continue
		}
		var result Object
		if err != nil || Decode(writer.Body.Bytes(), &result) != nil || result["read_only"] != true || result["ownership"] != "unconfirmed" {
			t.Fatalf("pending lookup: %v %v", err, result)
		}
	}
	state, links, approvals := shippingPendingOrderState(t, env, id)
	if _, _, _, puts, creates := env.bridge.counts(); puts != 0 || creates != 0 || state != "pending" || links != 0 || approvals != 0 {
		t.Fatalf("lookup mutated order: %s %d/%d/%d/%d", state, links, approvals, puts, creates)
	}
}

func shippingPreparedPending(t *testing.T, env *shippingTestEnv) string {
	t.Helper()
	prepared := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
	created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
	if err != nil {
		t.Fatal(err)
	}
	return Str(Obj(created["order"])["id"])
}

func shippingPendingOrderState(t *testing.T, env *shippingTestEnv, id string) (string, int, int) {
	t.Helper()
	var state string
	var approvedEvents int
	if err := env.app.DB.QueryRow(`SELECT state, (SELECT count(*) FROM order_events WHERE order_id=? AND action='approved') FROM orders WHERE id=?`, id, id).
		Scan(&state, &approvedEvents); err != nil {
		t.Fatal(err)
	}
	var linked int
	if err := env.app.DB.QueryRow(`SELECT count(*) FROM contract_exports WHERE order_id=? AND zhibang_id IS NOT NULL`, id).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	return state, linked, approvedEvents
}

func TestShippingWriteExplicitRejectionIsSavedAndNeverPromoted(t *testing.T) {
	desired := shippingBridgeState{Present: true, Fields: shippingFieldsFromAddress(shippingAddressFixture())}
	for _, tc := range []struct {
		name       string
		status     int
		code       string
		wantStatus int
	}{
		{"http_400", http.StatusBadRequest, "bad_request", http.StatusBadRequest},
		{"http_422", http.StatusUnprocessableEntity, "invalid", http.StatusUnprocessableEntity},
		{"config_error", http.StatusServiceUnavailable, "config_error", http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newShippingTestEnv(t)
			id := shippingPreparedPending(t, env)
			env.bridge.setState(shippingBridgeState{Present: false})
			env.bridge.setFail(&shippingPutFail{Status: tc.status, Code: tc.code, ThenState: &desired})
			env.bridge.resetCounts()

			rev := int64(0)
			if _, err := env.contract.Submit(t.Context(), shippingFinance(), id, &rev); err == nil {
				t.Fatal("explicit shipping reject was accepted")
			} else if status, code := shippingAPIErrorStatus(err); status != tc.wantStatus || code != tc.code {
				t.Fatalf("explicit reject = %d %q %v, want %d %q", status, code, err, tc.wantStatus, tc.code)
			}
			_, _, get, put, submits := env.bridge.counts()
			if get != 2 || put != 1 || submits != 0 {
				t.Fatalf("explicit reject calls: get=%d put=%d submits=%d, want get=2 put=1 submits=0", get, put, submits)
			}
			if adds := shippingCatalogAdds(env); len(adds) != 1 {
				t.Fatalf("contract adds=%d want 1", len(adds))
			}
			progress := shippingRequireProgress(t, env, id, "conflict", "set_rejected", 1, true)
			state, linked, approvedEvents := shippingPendingOrderState(t, env, id)
			if state != "pending" || linked != 0 || approvedEvents != 0 {
				t.Fatalf("rejected order side effects: state=%s linked=%d approved=%d", state, linked, approvedEvents)
			}
			if _, rebates := shippingContractEvents(t, env, id); rebates != 0 {
				t.Fatalf("rejected order rebates=%d", rebates)
			}

			restarted := env.restart()
			restarted.bridge.resetCounts()
			if _, err := restarted.contract.Submit(t.Context(), shippingFinance(), id, &rev); err == nil {
				t.Fatal("replay of rejected shipping write succeeded")
			} else if status, code := shippingAPIErrorStatus(err); status != http.StatusConflict || code != "shipping_set_rejected" {
				t.Fatalf("replay reject = %d %q %v", status, code, err)
			}
			if _, _, get, put, submits := restarted.bridge.counts(); get != 0 || put != 0 || submits != 0 {
				t.Fatalf("replay touched bridge after reject: get=%d put=%d submits=%d", get, put, submits)
			}
			shippingRequireProgress(t, restarted, id, "conflict", "set_rejected", 1, true)

			writer, err := shippingReconcileCall(restarted, shippingOwner(), id, progress.Revision)
			if err == nil || writer.Body.Len() != 0 {
				t.Fatalf("reconcile after reject unexpectedly succeeded: code=%d err=%v", writer.Code, err)
			} else if status, code := shippingAPIErrorStatus(err); status != http.StatusConflict || err.Error() != "请通过原合同入口只读核对收货地址" {
				t.Fatalf("reconcile reject = %d %q %v", status, code, err)
			}
			if _, _, get, put, submits := restarted.bridge.counts(); get != 0 || put != 0 || submits != 0 {
				t.Fatalf("reconcile touched bridge after reject: get=%d put=%d submits=%d", get, put, submits)
			}
			shippingRequireProgress(t, restarted, id, "conflict", "set_rejected", 1, true)
			state, linked, approvedEvents = shippingPendingOrderState(t, restarted, id)
			if state != "pending" || linked != 0 || approvedEvents != 0 {
				t.Fatalf("replay side effects: state=%s linked=%d approved=%d", state, linked, approvedEvents)
			}
		})
	}
}

func TestShippingDefaultCapabilitiesBlockBeforeRemoteWrites(t *testing.T) {
	env := newShippingTestEnv(t)
	env.contract.simulatedCapabilities = nil
	prepared := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
	env.bridge.resetCounts()
	if _, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, true); err == nil {
		t.Fatal("default shipping order succeeded")
	} else if status, _ := shippingAPIErrorStatus(err); status != http.StatusConflict {
		t.Fatalf("default shipping order status=%d err=%v", status, err)
	}
	health, list, get, put, submits := env.bridge.counts()
	if get != 0 || put != 0 || submits != 0 || len(shippingCatalogAdds(env)) != 0 {
		t.Fatalf("default blocked shipping wrote: health=%d list=%d get=%d put=%d submits=%d adds=%d",
			health, list, get, put, submits, len(shippingCatalogAdds(env)))
	}
	var orders int
	if err := env.app.DB.QueryRow(`SELECT count(*) FROM orders`).Scan(&orders); err != nil || orders != 0 {
		t.Fatalf("default blocked shipping persisted orders=%d err=%v", orders, err)
	}
}

func TestShippingTimeoutRecoversByReadOnlyWithoutResend(t *testing.T) {
	env := newShippingTestEnv(t)
	id := shippingPreparedPending(t, env)
	env.bridge.setState(shippingBridgeState{Present: false})
	env.bridge.setFail(&shippingPutFail{Status: http.StatusGatewayTimeout, Code: "upstream_timeout"})
	env.bridge.resetCounts()
	rev := int64(0)
	if _, err := env.contract.Submit(t.Context(), shippingFinance(), id, &rev); err == nil {
		t.Fatal("timeout shipping write succeeded")
	} else if status, _ := shippingAPIErrorStatus(err); status != http.StatusConflict {
		t.Fatalf("timeout shipping write status=%d err=%v", status, err)
	}
	shippingRequireProgress(t, env, id, "pending_verification", "set_unknown", 1, false)
	_, _, get, put, submits := env.bridge.counts()
	if get != 3 || put != 1 || submits != 0 {
		t.Fatalf("timeout calls: get=%d put=%d submits=%d, want get=3 put=1 submits=0", get, put, submits)
	}

	restarted := env.restart()
	restarted.bridge.resetCounts()
	if _, err := restarted.contract.Submit(t.Context(), shippingFinance(), id, &rev); err == nil {
		t.Fatal("timeout replay verified without the address landing")
	} else if status, _ := shippingAPIErrorStatus(err); status != http.StatusConflict {
		t.Fatalf("timeout replay status=%d err=%v", status, err)
	}
	if _, _, get, put, submits := restarted.bridge.counts(); get != 1 || put != 0 || submits != 0 {
		t.Fatalf("timeout replay calls: get=%d put=%d submits=%d, want get=1 put=0 submits=0", get, put, submits)
	}
	shippingRequireProgress(t, restarted, id, "pending_verification", "set_unknown", 1, false)

	restarted.bridge.setState(shippingBridgeState{
		Present: true,
		Fields:  shippingFieldsFromAddress(shippingAddressFixture()),
	})
	restarted.bridge.resetCounts()
	view, err := restarted.contract.Submit(t.Context(), shippingFinance(), id, &rev)
	if err != nil {
		t.Fatalf("read-only timeout recovery failed: %v", err)
	}
	if Obj(view["order"])["state"] != "approved" {
		t.Fatalf("timeout recovery view: %#v", view["order"])
	}
	if _, _, _, put, submits := restarted.bridge.counts(); put != 0 || submits != 0 {
		t.Fatalf("timeout recovery rewrote shipping: put=%d submits=%d", put, submits)
	}
	shippingRequireProgress(t, restarted, id, "verified", "verified", 1, false)
	if approved, rebates := shippingContractEvents(t, restarted, id); approved != 1 || rebates != 1 {
		t.Fatalf("timeout recovery side effects: approved=%d rebates=%d", approved, rebates)
	}
}

func TestShippingConflictFreezesWithoutRetry(t *testing.T) {
	env := newShippingTestEnv(t)
	id := shippingPreparedPending(t, env)
	env.bridge.setState(shippingBridgeState{Present: false})
	desired := shippingBridgeState{Present: true, Fields: shippingFieldsFromAddress(shippingAddressFixture())}
	env.bridge.setFail(&shippingPutFail{Status: http.StatusConflict, Code: "upstream_duplicate", ThenState: &desired})
	env.bridge.resetCounts()
	rev := int64(0)
	if _, err := env.contract.Submit(t.Context(), shippingFinance(), id, &rev); err == nil {
		t.Fatal("address conflict write succeeded")
	} else if status, _ := shippingAPIErrorStatus(err); status != http.StatusConflict {
		t.Fatalf("address conflict status=%d err=%v", status, err)
	}
	shippingRequireProgress(t, env, id, "conflict", "write_conflict", 1, true)
	_, _, get, put, submits := env.bridge.counts()
	if get != 2 || put != 1 || submits != 0 {
		t.Fatalf("address conflict calls: put=%d submits=%d", put, submits)
	}

	restarted := env.restart()
	restarted.bridge.resetCounts()
	if _, err := restarted.contract.Submit(t.Context(), shippingFinance(), id, &rev); err == nil {
		t.Fatal("frozen address conflict was retried")
	} else if status, _ := shippingAPIErrorStatus(err); status != http.StatusConflict {
		t.Fatalf("sticky conflict replay status=%d err=%v", status, err)
	}
	if _, _, get, put, submits := restarted.bridge.counts(); get != 0 || put != 0 || submits != 0 {
		t.Fatalf("sticky conflict replay touched bridge: get=%d put=%d submits=%d", get, put, submits)
	}
	shippingRequireProgress(t, restarted, id, "conflict", "write_conflict", 1, true)
}

func TestShippingNormalSuccessWithExplicitSimulation(t *testing.T) {
	env := newShippingTestEnv(t)
	id := shippingPreparedPending(t, env)
	env.bridge.resetCounts()
	rev := int64(0)
	view, err := env.contract.Submit(t.Context(), shippingFinance(), id, &rev)
	if err != nil {
		t.Fatalf("simulated shipping success failed: %v", err)
	}
	order := Obj(view["order"])
	if order["state"] != "approved" || order["shipping_status"] != "verified" || order["shipping_reason"] != "verified" {
		t.Fatalf("shipping success view: %#v", order)
	}
	_, _, get, put, submits := env.bridge.counts()
	if get != 4 || put != 1 || submits != 1 {
		t.Fatalf("shipping success calls: get=%d put=%d submits=%d, want get=4 put=1 submits=1", get, put, submits)
	}
	shippingRequireProgress(t, env, id, "verified", "verified", 1, false)
	if approved, rebates := shippingContractEvents(t, env, id); approved != 1 || rebates != 1 {
		t.Fatalf("shipping success side effects: approved=%d rebates=%d", approved, rebates)
	}
}

func TestShippingTransportRejectsInvalidUTF8AndDuplicateOrNestedJSON(t *testing.T) {
	t.Run("health_invalid_utf8", func(t *testing.T) {
		env := newShippingTestEnv(t)
		env.bridge.mu.Lock()
		env.bridge.healthRaw = "{\"ok\":true,\"extra\":\"\xff\"}"
		env.bridge.mu.Unlock()
		_, err := shippingList(env, shippingOwner(), "7")
		if status, code := shippingAPIErrorStatus(err); status != http.StatusServiceUnavailable || code != "shipping_address_unavailable" {
			t.Fatalf("health invalid UTF-8 = %d %q %v", status, code, err)
		}
	})
	t.Run("list_invalid_utf8", func(t *testing.T) {
		env := newShippingTestEnv(t)
		env.bridge.mu.Lock()
		env.bridge.listRaw = "{\"ok\":true,\"customer_id\":7,\"items\":[],\"extra\":\"\xff\"}"
		env.bridge.mu.Unlock()
		_, err := shippingList(env, shippingOwner(), "7")
		if status, code := shippingAPIErrorStatus(err); status != http.StatusBadGateway || code != "shipping_read_failed" {
			t.Fatalf("list invalid UTF-8 = %d %q %v", status, code, err)
		}
	})
	t.Run("contract_read_duplicate_key_freezes", func(t *testing.T) {
		env := newShippingTestEnv(t)
		id := shippingPreparedPending(t, env)
		env.bridge.setState(shippingBridgeState{Raw: `{"ok":true,"ord":48,"customer_id":7,"shipping_address":null,"ord":48}`})
		env.bridge.resetCounts()
		rev := int64(0)
		_, err := env.contract.Submit(t.Context(), shippingFinance(), id, &rev)
		if status, _ := shippingAPIErrorStatus(err); status != http.StatusConflict {
			t.Fatalf("duplicate key read status=%d err=%v", status, err)
		}
		shippingRequireProgress(t, env, id, "conflict", "contract_identity_mismatch", 0, true)
		if _, _, _, put, submits := env.bridge.counts(); put != 0 || submits != 0 {
			t.Fatalf("duplicate key read wrote: put=%d submits=%d", put, submits)
		}
	})
	t.Run("contract_read_nested_json_string_fails_closed", func(t *testing.T) {
		env := newShippingTestEnv(t)
		id := shippingPreparedPending(t, env)
		env.bridge.setState(shippingBridgeState{Raw: `{"ok":true,"ord":48,"customer_id":7,"shipping_address":"{\"recipient\":\"x\"}"}`})
		env.bridge.resetCounts()
		rev := int64(0)
		_, err := env.contract.Submit(t.Context(), shippingFinance(), id, &rev)
		if status, _ := shippingAPIErrorStatus(err); status != http.StatusConflict {
			t.Fatalf("nested JSON read status=%d err=%v", status, err)
		}
		shippingRequireProgress(t, env, id, "conflict", "contract_identity_mismatch", 0, true)
		if _, _, _, put, submits := env.bridge.counts(); put != 0 || submits != 0 {
			t.Fatalf("nested JSON read wrote: put=%d submits=%d", put, submits)
		}
	})
	t.Run("put_invalid_utf8_freezes", func(t *testing.T) {
		env := newShippingTestEnv(t)
		id := shippingPreparedPending(t, env)
		env.bridge.setState(shippingBridgeState{Present: false})
		desired := shippingBridgeState{Present: true, Fields: shippingFieldsFromAddress(shippingAddressFixture())}
		env.bridge.setFail(&shippingPutFail{Status: http.StatusOK, Raw: "{\"ok\":true,\"ord\":48,\"customer_id\":7,\"shipping_address\":null,\"extra\":\"\xff\"}", ThenState: &desired})
		env.bridge.resetCounts()
		rev := int64(0)
		_, err := env.contract.Submit(t.Context(), shippingFinance(), id, &rev)
		if status, _ := shippingAPIErrorStatus(err); status != http.StatusConflict {
			t.Fatalf("invalid UTF-8 PUT status=%d err=%v", status, err)
		}
		shippingRequireProgress(t, env, id, "conflict", "shipping_unconfirmed", 1, true)
		if _, _, get, put, submits := env.bridge.counts(); get != 2 || put != 1 || submits != 0 {
			t.Fatalf("invalid UTF-8 PUT calls: put=%d submits=%d", put, submits)
		}
	})
}
