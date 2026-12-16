package sales

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func shippingPreparedDirect(t *testing.T, env *shippingTestEnv, selection *shippingSelection, delivery string) orderInput {
	t.Helper()
	prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(selection, delivery))
	if err != nil {
		t.Fatal(err)
	}
	return prepared
}

func shippingRequireProgress(t *testing.T, env *shippingTestEnv, id, status, reason string, attempt int64, sticky bool) *shippingProgress {
	t.Helper()
	progress := shippingProgressRow(t, env.app.DB, id)
	if progress == nil {
		t.Fatal("missing shipping progress")
	}
	if progress.Status != status || progress.Reason != reason || progress.Attempt != attempt || progress.Sticky != sticky {
		t.Fatalf("progress: status=%q reason=%q attempt=%d sticky=%v, want %q/%q/%d/%v", progress.Status, progress.Reason, progress.Attempt, progress.Sticky, status, reason, attempt, sticky)
	}
	return progress
}

func shippingSaveDraft(t *testing.T, env *shippingTestEnv, user Identity, id string, draft Object, revision *string) Object {
	t.Helper()
	body := Object{"draft": draft}
	if revision != nil {
		body["revision"] = *revision
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/order-drafts/"+id, bytes.NewReader(encoded))
	req.Header.Set("Content-Type", "application/json")
	req.Pattern = "PUT /api/order-drafts/{id}"
	req.SetPathValue("id", id)
	recorder := httptest.NewRecorder()
	if err := env.app.saveDraft(recorder, req, user, id); err != nil {
		t.Fatal(err)
	}
	var saved Object
	if err := Decode(recorder.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	return saved
}

func shippingReadDraft(t *testing.T, env *shippingTestEnv, user Identity, id string) Object {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/order-drafts/"+id, nil)
	req.SetPathValue("id", id)
	recorder := httptest.NewRecorder()
	if err := env.app.drafts(recorder, req, user); err != nil {
		t.Fatal(err)
	}
	var saved Object
	if err := Decode(recorder.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	return saved
}

func TestShippingContractSnapshotOutcomesNoExtraWrites(t *testing.T) {
	entry := shippingAddressFixture()
	full := shippingFieldsFromAddress(entry)
	for _, tc := range []struct {
		name        string
		state       shippingBridgeState
		wantStatus  string
		wantReason  string
		wantAttempt int64
	}{
		{
			"only phone manual content",
			shippingBridgeState{Present: true, Fields: shippingFiveFields{Phone: shippingText("人工电话")}},
			"conflict", "content_mismatch", 0,
		},
		{
			"only recipient manual content",
			shippingBridgeState{Present: true, Fields: shippingFiveFields{Recipient: shippingText("人工收件人")}},
			"conflict", "content_mismatch", 0,
		},
		{
			"missing snapshot key is not null",
			shippingBridgeState{Present: true, Fields: full, MissingKey: "postal_code"},
			"pending_verification", "incomplete_snapshot", 0,
		},
		{
			"complete identical five fields without contract address id",
			shippingBridgeState{Present: true, Fields: full},
			"verified", "verified", 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newShippingTestEnv(t)
			env.bridge.setState(tc.state)
			prepared := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
			env.bridge.resetCounts()
			view, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, true)
			if err != nil {
				t.Fatal(err)
			}
			order := Obj(view["order"])
			id := Str(order["id"])
			if order["state"] != "approved" || Str(order["zhibang_id"]) != "48" ||
				Str(order["shipping_status"]) != tc.wantStatus || Str(order["shipping_reason"]) != tc.wantReason {
				t.Fatalf("order view: %#v", order)
			}
			if adds := shippingCatalogAdds(env); len(adds) != 1 {
				t.Fatalf("contract adds: %d", len(adds))
			}
			_, _, get, put, submits := env.bridge.counts()
			if get != 2 || put != 0 || submits != 0 {
				t.Fatalf("bridge calls: get=%d put=%d submits=%d, want get=2 put=0 submits=0", get, put, submits)
			}
			shippingRequireProgress(t, env, id, tc.wantStatus, tc.wantReason, tc.wantAttempt, false)

			replay, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, true)
			if err != nil {
				t.Fatal(err)
			}
			if Str(Obj(replay["order"])["shipping_status"]) != tc.wantStatus {
				t.Fatalf("replay status: %#v", replay["order"])
			}
			if len(shippingCatalogAdds(env)) != 1 {
				t.Fatal("replay added a contract")
			}
			if _, _, _, put, submits = env.bridge.counts(); put != 0 || submits != 0 {
				t.Fatalf("replay wrote shipping: put=%d submits=%d", put, submits)
			}
		})
	}
}

func TestShippingPostVerificationReadFailureAndDrift(t *testing.T) {
	entry := shippingAddressFixture()
	full := shippingFieldsFromAddress(entry)
	t.Run("verified is downgraded when authoritative read fails or loses a key", func(t *testing.T) {
		env := newShippingTestEnv(t)
		prepared := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
		env.bridge.resetCounts()
		view, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, true)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(view["order"])["id"])
		_, _, get, put, submits := env.bridge.counts()
		if get != 2 || put != 1 || submits != 1 {
			t.Fatalf("initial bridge calls: get=%d put=%d submits=%d", get, put, submits)
		}
		shippingRequireProgress(t, env, id, "verified", "verified", 1, false)

		env.bridge.mu.Lock()
		env.bridge.getStatus, env.bridge.getCode = 502, "upstream_error"
		env.bridge.mu.Unlock()
		revision := shippingProgressRow(t, env.app.DB, id).Revision
		if _, err = shippingReconcileCall(env, shippingOwner(), id, revision); err == nil {
			t.Fatal("expected read failure")
		}
		shippingRequireProgress(t, env, id, "pending_verification", "read_failed", 1, false)
		if status, reason := shippingOrderStatus(shippingViewOf(t, env, shippingOwner(), id)); status != "pending_verification" || reason != "read_failed" {
			t.Fatalf("order after read failure: %s/%s", status, reason)
		}

		env.bridge.mu.Lock()
		env.bridge.getStatus, env.bridge.getCode = 0, ""
		env.bridge.mu.Unlock()
		revision = shippingProgressRow(t, env.app.DB, id).Revision
		writer, err := shippingReconcileCall(env, shippingOwner(), id, revision)
		if err != nil || writer.Code != 200 {
			t.Fatalf("reconcile after recovery: %d %v", writer.Code, err)
		}
		shippingRequireProgress(t, env, id, "verified", "verified", 1, false)

		env.bridge.setState(shippingBridgeState{Present: true, Fields: full, MissingKey: "mobile"})
		revision = shippingProgressRow(t, env.app.DB, id).Revision
		if _, err = shippingReconcileCall(env, shippingOwner(), id, revision); err == nil {
			t.Fatal("missing snapshot key was accepted as null")
		}
		shippingRequireProgress(t, env, id, "pending_verification", "incomplete_snapshot", 1, false)

		env.bridge.setState(shippingBridgeState{Present: true, Fields: full})
		revision = shippingProgressRow(t, env.app.DB, id).Revision
		writer, err = shippingReconcileCall(env, shippingOwner(), id, revision)
		if err != nil || writer.Code != 200 {
			t.Fatalf("reconcile complete snapshot: %d %v", writer.Code, err)
		}
		shippingRequireProgress(t, env, id, "verified", "verified", 1, false)
		if _, _, _, put, submits = env.bridge.counts(); put != 1 || submits != 1 {
			t.Fatalf("recheck rewrote contract: put=%d submits=%d", put, submits)
		}
	})

	t.Run("verified contract changed or cleared later is a conflict without rewrite", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			state shippingBridgeState
		}{
			{"content changed", shippingBridgeState{Present: true, Fields: shippingFiveFields{Recipient: shippingText("人工改址"), Address: shippingText("人工地址")}}},
			{"address cleared", shippingBridgeState{Present: false}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				env := newShippingTestEnv(t)
				prepared := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
				env.bridge.resetCounts()
				view, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, true)
				if err != nil {
					t.Fatal(err)
				}
				id := Str(Obj(view["order"])["id"])
				env.bridge.setState(tc.state)
				revision := shippingProgressRow(t, env.app.DB, id).Revision
				writer, err := shippingReconcileCall(env, shippingOwner(), id, revision)
				if err != nil || writer.Code != 200 {
					t.Fatalf("reconcile drift: %d %v", writer.Code, err)
				}
				var result Object
				if err = Decode(writer.Body.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				if Obj(result["order"])["shipping_status"] != "conflict" || Obj(result["order"])["shipping_reason"] != "contract_modified" {
					t.Fatalf("drift result: %#v", result["order"])
				}
				shippingRequireProgress(t, env, id, "conflict", "contract_modified", 1, false)
				if _, _, _, put, submits := env.bridge.counts(); put != 1 || submits != 1 {
					t.Fatalf("drift triggered rewrite: put=%d submits=%d", put, submits)
				}
				if _, err = env.app.createOrder(t.Context(), shippingOwner(), prepared, true); err != nil {
					t.Fatal(err)
				}
				if _, _, _, put, submits := env.bridge.counts(); put != 1 || submits != 1 {
					t.Fatalf("attached replay wrote: put=%d submits=%d", put, submits)
				}
			})
		}
	})
}

func TestShippingAddressChangedBeforeAndAfterContractCreation(t *testing.T) {
	t.Run("before contract creation rejects without local order or write", func(t *testing.T) {
		env := newShippingTestEnv(t)
		prepared := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
		env.bridge.mutateAddress("7", func(entry *shippingAddressEntry) { entry.AddressVersion = shippingTestOpaque("v1_", 4) })
		env.bridge.resetCounts()
		if _, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, true); err == nil {
			t.Fatal("expected pre-create address_changed")
		} else if status, code := shippingAPIErrorStatus(err); status != 409 || code != "address_changed" {
			t.Fatalf("pre-create change: %d %q %v", status, code, err)
		}
		if len(shippingCatalogAdds(env)) != 0 {
			t.Fatal("pre-create change added contract")
		}
		_, _, get, put, submits := env.bridge.counts()
		if get != 0 || put != 0 || submits != 0 {
			t.Fatalf("pre-create change wrote bridge: get=%d put=%d submits=%d", get, put, submits)
		}
		var count int
		if err := env.app.DB.QueryRow(`SELECT count(*) FROM orders`).Scan(&count); err != nil || count != 0 {
			t.Fatalf("pre-create change persisted orders=%d err=%v", count, err)
		}
	})

	t.Run("after contract creation keeps business success and records conflict", func(t *testing.T) {
		env := newShippingTestEnv(t)
		prepared := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
		env.catalog.onAdd = func(Object) {
			env.bridge.mutateAddress("7", func(entry *shippingAddressEntry) { entry.AddressVersion = shippingTestOpaque("v1_", 5) })
		}
		env.bridge.resetCounts()
		view, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, true)
		if err != nil {
			t.Fatalf("post-create address_changed returned resubmittable order error: %v", err)
		}
		order := Obj(view["order"])
		id := Str(order["id"])
		if order["state"] != "approved" || Str(order["zhibang_id"]) != "48" ||
			order["shipping_status"] != "conflict" || order["shipping_reason"] != "address_changed" {
			t.Fatalf("post-create address_changed order: %#v", order)
		}
		if adds := shippingCatalogAdds(env); len(adds) != 1 {
			t.Fatalf("contract adds: %d", len(adds))
		}
		_, _, get, put, submits := env.bridge.counts()
		if get != 2 || put != 1 || submits != 0 {
			t.Fatalf("post-create address_changed calls: get=%d put=%d submits=%d", get, put, submits)
		}
		shippingRequireProgress(t, env, id, "conflict", "address_changed", 1, true)
		if approved, rebates := shippingContractEvents(t, env, id); approved != 1 || rebates != 1 {
			t.Fatalf("business side effects: approved=%d rebates=%d", approved, rebates)
		}
		if _, err = env.app.createOrder(t.Context(), shippingOwner(), prepared, true); err != nil {
			t.Fatal(err)
		}
		revision := shippingProgressRow(t, env.app.DB, id).Revision
		writer, err := shippingReconcileCall(env, shippingOwner(), id, revision)
		if err != nil || writer.Code != 200 {
			t.Fatalf("reconcile sticky conflict: %d %v", writer.Code, err)
		}
		if _, _, _, put, submits = env.bridge.counts(); put != 1 || submits != 0 {
			t.Fatalf("post-create conflict retried: put=%d submits=%d", put, submits)
		}
		shippingRequireProgress(t, env, id, "conflict", "address_changed", 1, true)
	})

	t.Run("finance approval after contract creation also stays approved with conflict", func(t *testing.T) {
		env := newShippingTestEnv(t)
		prepared := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
		pending, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(pending["order"])["id"])
		env.catalog.onAdd = func(Object) {
			env.bridge.mutateAddress("7", func(entry *shippingAddressEntry) { entry.AddressVersion = shippingTestOpaque("v1_", 5) })
		}
		env.bridge.resetCounts()
		approved, err := shippingFinanceApprove(env, id)
		if err != nil {
			t.Fatal(err)
		}
		order := Obj(approved["order"])
		if order["state"] != "approved" || Str(order["zhibang_id"]) != "48" ||
			order["shipping_status"] != "conflict" || order["shipping_reason"] != "address_changed" {
			t.Fatalf("finance post-create conflict: %#v", order)
		}
		if approvedEvents, rebates := shippingContractEvents(t, env, id); approvedEvents != 1 || rebates != 1 {
			t.Fatalf("finance side effects: approved=%d rebates=%d", approvedEvents, rebates)
		}
		_, _, get, put, submits := env.bridge.counts()
		if get != 2 || put != 1 || submits != 0 {
			t.Fatalf("finance post-create calls: get=%d put=%d submits=%d", get, put, submits)
		}
	})
}

func TestShippingWriteFailuresKeepContractAndOnlyReadOnReconcile(t *testing.T) {
	entry := shippingAddressFixture()
	desired := shippingBridgeState{Present: true, Fields: shippingFieldsFromAddress(entry)}
	for _, tc := range []struct {
		name         string
		fail         *shippingPutFail
		wantStatus   string
		wantReason   string
		wantSticky   bool
		wantSubmits  int
		lateCommitOK bool
	}{
		{"timeout without commit", &shippingPutFail{Status: 504, Code: "upstream_timeout"}, "pending_verification", "set_unknown", false, 0, true},
		{"timeout with commit", &shippingPutFail{Status: 504, Code: "upstream_timeout", Commit: true}, "verified", "verified", false, 1, false},
		{"upstream uncertain", &shippingPutFail{Status: 502, Code: "upstream_uncertain"}, "pending_verification", "set_unknown", false, 0, true},
		{"upstream rejected", &shippingPutFail{Status: 502, Code: "upstream_rejected"}, "pending_verification", "set_unknown", false, 0, true},
		{"upstream duplicate", &shippingPutFail{Status: 409, Code: "upstream_duplicate"}, "pending_verification", "set_unknown", false, 0, true},
		{"readback mismatch", &shippingPutFail{Status: 502, Code: "readback_mismatch", Commit: true, ReadbackBad: true}, "conflict", "content_mismatch", false, 1, false},
		{"address conflict", &shippingPutFail{Status: 409, Code: "address_conflict"}, "conflict", "contract_modified", true, 0, false},
		{"state conflict", &shippingPutFail{Status: 409, Code: "state_conflict"}, "conflict", "contract_locked", true, 0, false},
		{"config error at write", &shippingPutFail{Status: 500, Code: "config_error"}, "pending_verification", "set_unknown", false, 0, true},
		{"upstream error at write", &shippingPutFail{Status: 502, Code: "upstream_error"}, "pending_verification", "set_unknown", false, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newShippingTestEnv(t)
			prepared := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
			env.bridge.setFail(tc.fail)
			env.bridge.resetCounts()
			view, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, true)
			if err != nil {
				t.Fatal(err)
			}
			order := Obj(view["order"])
			id := Str(order["id"])
			if order["state"] != "approved" || Str(order["zhibang_id"]) != "48" ||
				Str(order["shipping_status"]) != tc.wantStatus || Str(order["shipping_reason"]) != tc.wantReason {
				t.Fatalf("order view: %#v", order)
			}
			if len(shippingCatalogAdds(env)) != 1 {
				t.Fatal("write failure duplicated contract add")
			}
			_, _, get, put, submits := env.bridge.counts()
			if get != 2 || put != 1 || submits != tc.wantSubmits {
				t.Fatalf("bridge calls: get=%d put=%d submits=%d, want get=2 put=1 submits=%d", get, put, submits, tc.wantSubmits)
			}
			shippingRequireProgress(t, env, id, tc.wantStatus, tc.wantReason, 1, tc.wantSticky)

			if _, err = env.app.createOrder(t.Context(), shippingOwner(), prepared, true); err != nil {
				t.Fatal(err)
			}
			if len(shippingCatalogAdds(env)) != 1 {
				t.Fatal("replay duplicated contract add")
			}
			if _, _, _, put, submits = env.bridge.counts(); put != 1 || submits != tc.wantSubmits {
				t.Fatalf("replay wrote again: put=%d submits=%d", put, submits)
			}

			if tc.wantSticky {
				env.bridge.setState(desired)
			}
			if tc.lateCommitOK {
				env.bridge.setState(desired)
			}
			revision := shippingProgressRow(t, env.app.DB, id).Revision
			writer, err := shippingReconcileCall(env, shippingOwner(), id, revision)
			if err != nil || writer.Code != 200 {
				t.Fatalf("reconcile: %d %v", writer.Code, err)
			}
			var reconciled Object
			if err = Decode(writer.Body.Bytes(), &reconciled); err != nil {
				t.Fatal(err)
			}
			wantStatus, wantReason := tc.wantStatus, tc.wantReason
			wantSticky := tc.wantSticky
			if tc.lateCommitOK {
				wantStatus, wantReason = "verified", "verified"
			}
			if Obj(reconciled["order"])["shipping_status"] != wantStatus || Obj(reconciled["order"])["shipping_reason"] != wantReason {
				t.Fatalf("reconciled order: %#v", reconciled["order"])
			}
			shippingRequireProgress(t, env, id, wantStatus, wantReason, 1, wantSticky)
			if _, _, _, put, submits = env.bridge.counts(); put != 1 || submits != tc.wantSubmits {
				t.Fatalf("reconcile rewrote: put=%d submits=%d", put, submits)
			}
		})
	}
}

func TestShippingManualChangeDuringPutIsConflictWithoutRetry(t *testing.T) {
	env := newShippingTestEnv(t)
	prepared := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
	env.bridge.beforePut = func() {
		env.bridge.setState(shippingBridgeState{Present: true, Fields: shippingFiveFields{Recipient: shippingText("人工中间修改")}})
	}
	env.bridge.resetCounts()
	view, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, true)
	if err != nil {
		t.Fatal(err)
	}
	order := Obj(view["order"])
	id := Str(order["id"])
	if order["shipping_status"] != "conflict" || order["shipping_reason"] != "contract_modified" {
		t.Fatalf("manual change during put: %#v", order)
	}
	_, _, get, put, submits := env.bridge.counts()
	if get != 2 || put != 1 || submits != 0 {
		t.Fatalf("manual change calls: get=%d put=%d submits=%d", get, put, submits)
	}
	shippingRequireProgress(t, env, id, "conflict", "contract_modified", 1, true)
	if _, err = env.app.createOrder(t.Context(), shippingOwner(), prepared, true); err != nil {
		t.Fatal(err)
	}
	if _, _, _, put, submits = env.bridge.counts(); put != 1 || submits != 0 {
		t.Fatalf("manual conflict retried: put=%d submits=%d", put, submits)
	}
}

func TestShippingRestartRecoveryAndPartialStageResume(t *testing.T) {
	t.Run("timeout and stale lease recover by read only after restart", func(t *testing.T) {
		env := newShippingTestEnv(t)
		prepared := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
		env.bridge.setFail(&shippingPutFail{Status: 504, Code: "upstream_timeout"})
		env.bridge.resetCounts()
		view, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, true)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(view["order"])["id"])
		_, _, get, put, submits := env.bridge.counts()
		if get != 2 || put != 1 || submits != 0 {
			t.Fatalf("initial timeout calls: get=%d put=%d submits=%d", get, put, submits)
		}
		shippingRequireProgress(t, env, id, "pending_verification", "set_unknown", 1, false)

		env.bridge.setState(shippingBridgeState{Present: true, Fields: shippingFieldsFromAddress(shippingAddressFixture())})
		if _, err = env.app.DB.Exec(`UPDATE contract_shipping_progress SET lease_token=?,lease_until=? WHERE order_id=?`,
			"boot:previous-process:dead", time.Now().Add(time.Hour).Format(time.RFC3339Nano), id); err != nil {
			t.Fatal(err)
		}
		restarted := env.restart()
		oldWait := shippingLeaseWait
		shippingLeaseWait = 30 * time.Millisecond
		defer func() { shippingLeaseWait = oldWait }()
		if _, err = restarted.app.Contract.Submit(t.Context(), shippingOwner(), id, nil); contractStatus(err) != 409 {
			t.Fatalf("unexpired foreign lease must remain blocked, got %v", err)
		}
		if _, _, getBusy, putBusy, submitsBusy := env.bridge.counts(); getBusy != get || putBusy != put || submitsBusy != submits {
			t.Fatalf("busy reconciliation touched bridge: get=%d put=%d submits=%d", getBusy, putBusy, submitsBusy)
		}
		if _, err = env.app.DB.Exec(`UPDATE contract_shipping_progress SET lease_until=? WHERE order_id=?`,
			time.Now().Add(-time.Hour).Format(time.RFC3339Nano), id); err != nil {
			t.Fatal(err)
		}
		recovered, err := restarted.app.Contract.Submit(t.Context(), shippingOwner(), id, nil)
		if err != nil {
			t.Fatal(err)
		}
		order := Obj(recovered["order"])
		if order["shipping_status"] != "verified" || Str(order["zhibang_id"]) != "48" {
			t.Fatalf("restarted view: %#v", order)
		}
		if len(shippingCatalogAdds(restarted)) != 1 {
			t.Fatal("restart added contract")
		}
		_, _, get, put, submits = env.bridge.counts()
		if get != 3 || put != 1 || submits != 0 {
			t.Fatalf("restart recovery calls: get=%d put=%d submits=%d", get, put, submits)
		}
		shippingRequireProgress(t, restarted, id, "verified", "verified", 1, false)

		if _, err = restarted.app.Contract.Submit(t.Context(), shippingOwner(), id, nil); err != nil {
			t.Fatal(err)
		}
		if _, _, get2, put2, submits2 := env.bridge.counts(); get2 != get || put2 != put || submits2 != submits {
			t.Fatalf("verified replay touched bridge: get=%d put=%d submits=%d", get2, put2, submits2)
		}
	})

	t.Run("detail failure resumes only the remaining stage after restart", func(t *testing.T) {
		env := newShippingTestEnv(t)
		prepared := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
		env.catalog.mu.Lock()
		env.catalog.failPatch = true
		env.catalog.patchFailure = Fail(502, "模拟明细补写失败")
		env.catalog.mu.Unlock()
		env.bridge.resetCounts()
		if _, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, true); err == nil || contractStatus(err) != 409 {
			t.Fatalf("expected detail failure conflict, got %v", err)
		}
		id := prepared.RequestID
		if len(shippingCatalogAdds(env)) != 1 {
			t.Fatal("detail failure contract add count")
		}
		_, _, get, put, submits := env.bridge.counts()
		if get != 0 || put != 0 || submits != 0 {
			t.Fatalf("detail failure calls: get=%d put=%d submits=%d", get, put, submits)
		}
		progress := shippingRequireProgress(t, env, id, "pending_verification", "set_pending", 0, false)
		if progress.DetailStatus != "pending" {
			t.Fatalf("detail status after failure: %q", progress.DetailStatus)
		}

		env.catalog.mu.Lock()
		env.catalog.failPatch = false
		env.catalog.mu.Unlock()
		restarted := env.restart()
		_, retryErr := restarted.app.Contract.Submit(t.Context(), shippingOwner(), id, nil)
		if contractStatus(retryErr) != 409 {
			t.Fatalf("unknown detail attempt must only read, got %v", retryErr)
		}
		_, _, getAfterRead, putAfterRead, submitsAfterRead := env.bridge.counts()
		if getAfterRead != get || putAfterRead != put || submitsAfterRead != submits {
			t.Fatalf("read-only detail recovery calls: get=%d put=%d submits=%d err=%v", getAfterRead, putAfterRead, submitsAfterRead, retryErr)
		}
		if len(shippingCatalogAdds(restarted)) != 1 {
			t.Fatal("detail recovery added second contract")
		}
		data, err := json.Marshal(restarted.catalog.contract)
		if err != nil {
			t.Fatal(err)
		}
		var contractObject Object
		if err = Decode(data, &contractObject); err != nil {
			t.Fatal(err)
		}
		planRows, err := restarted.app.DB.Query(`SELECT row_id,target_json FROM contract_detail_progress WHERE order_id=? ORDER BY row_id`, id)
		if err != nil {
			t.Fatal(err)
		}
		for planRows.Next() {
			var rowID int64
			var targetJSON string
			if err = planRows.Scan(&rowID, &targetJSON); err != nil {
				t.Fatal(err)
			}
			var target Object
			if err = Decode([]byte(targetJSON), &target); err != nil {
				t.Fatal(err)
			}
			for _, row := range Objects(contractObject["contractlist"]) {
				if Int(row["Id"]) != rowID {
					continue
				}
				row[contractBusiness] = target["business_type"]
				for key, value := range Obj(target["fields"]) {
					row[key] = value
				}
			}
		}
		if err = planRows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = planRows.Close()
		restarted.catalog.contract = contractObject
		restarted.bridge.setState(shippingBridgeState{Present: true, Fields: shippingFieldsFromAddress(shippingAddressFixture())})
		resumed, err := restarted.app.Contract.Submit(t.Context(), shippingOwner(), id, nil)
		if err != nil {
			t.Fatal(err)
		}
		order := Obj(resumed["order"])
		if order["state"] != "approved" || Str(order["zhibang_id"]) != "48" || order["shipping_status"] != "verified" {
			t.Fatalf("resumed order: %#v", order)
		}
		if len(shippingCatalogAdds(restarted)) != 1 {
			t.Fatal("resume added second contract")
		}
		_, _, get2, put2, submits2 := env.bridge.counts()
		if get2 != getAfterRead+2 || put2 != put || submits2 != submits {
			t.Fatalf("resume calls: get=%d put=%d submits=%d", get2, put2, submits2)
		}
		progress = shippingRequireProgress(t, restarted, id, "verified", "verified", 0, false)
		if progress.DetailStatus != "completed" {
			t.Fatalf("resume detail status: %q", progress.DetailStatus)
		}
		if approved, rebates := shippingContractEvents(t, restarted, id); approved != 1 || rebates != 1 {
			t.Fatalf("resume business side effects: approved=%d rebates=%d", approved, rebates)
		}
		if _, err = restarted.app.Contract.Submit(t.Context(), shippingOwner(), id, nil); err != nil {
			t.Fatal(err)
		}
		if _, _, get3, put3, submits3 := env.bridge.counts(); get3 != get2 || put3 != put2 || submits3 != submits2 {
			t.Fatalf("settled replay touched bridge: get=%d put=%d submits=%d", get3, put3, submits3)
		}
	})

	t.Run("detail patch overwriting or clearing address is detected without rewrite", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			state shippingBridgeState
		}{
			{"patch overwrites address", shippingBridgeState{Present: true, Fields: shippingFiveFields{Recipient: shippingText("补写覆盖")}}},
			{"patch clears address", shippingBridgeState{Present: false}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				env := newShippingTestEnv(t)
				prepared := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
				env.bridge.afterPut = func() { env.bridge.setState(tc.state) }
				env.bridge.resetCounts()
				view, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, true)
				if err != nil {
					t.Fatal(err)
				}
				order := Obj(view["order"])
				id := Str(order["id"])
				if order["state"] != "approved" || Str(order["zhibang_id"]) != "48" ||
					order["shipping_status"] != "conflict" || order["shipping_reason"] != "contract_modified" {
					t.Fatalf("overwritten order: %#v", order)
				}
				_, _, get, put, submits := env.bridge.counts()
				if get != 2 || put != 1 || submits != 1 {
					t.Fatalf("overwritten calls: get=%d put=%d submits=%d", get, put, submits)
				}
				progress := shippingRequireProgress(t, env, id, "conflict", "contract_modified", 1, false)
				if progress.DetailStatus != "completed" {
					t.Fatalf("overwritten detail status: %q", progress.DetailStatus)
				}
				env.bridge.mu.Lock()
				env.bridge.afterPut = nil
				env.bridge.mu.Unlock()
				revision := progress.Revision
				writer, err := shippingReconcileCall(env, shippingOwner(), id, revision)
				if err != nil || writer.Code != 200 {
					t.Fatalf("overwritten reconcile: %d %v", writer.Code, err)
				}
				shippingRequireProgress(t, env, id, "conflict", "contract_modified", 1, false)
				if _, _, _, put2, submits2 := env.bridge.counts(); put2 != 1 || submits2 != 1 {
					t.Fatalf("overwritten retried: put=%d submits=%d", put2, submits2)
				}
			})
		}
	})
}

func TestShippingConcurrentApprovalCreatesOneContractAndOneWrite(t *testing.T) {
	env := newShippingTestEnv(t)
	prepared := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
	pending, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
	if err != nil {
		t.Fatal(err)
	}
	id := Str(Obj(pending["order"])["id"])
	env.bridge.resetCounts()
	const workers = 4
	var wg sync.WaitGroup
	results := make(chan Object, workers)
	failures := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			view, err := env.app.transition(context.Background(), shippingFinance(), id, "approve")
			if err != nil {
				failures <- err
				return
			}
			results <- view
		}()
	}
	wg.Wait()
	close(results)
	close(failures)
	successes := 0
	for view := range results {
		successes++
		order := Obj(view["order"])
		if order["state"] != "approved" || Str(order["zhibang_id"]) != "48" || order["shipping_status"] != "verified" {
			t.Fatalf("concurrent success view: %#v", order)
		}
	}
	for failure := range failures {
		if status, _ := shippingAPIErrorStatus(failure); status != 409 {
			t.Errorf("unexpected concurrent failure: %v", failure)
		}
	}
	if successes == 0 {
		t.Fatal("no concurrent approval succeeded")
	}
	if adds := shippingCatalogAdds(env); len(adds) != 1 {
		t.Fatalf("concurrent contract adds: %d", len(adds))
	}
	_, _, get, put, submits := env.bridge.counts()
	if get != 2 || put != 1 || submits != 1 {
		t.Fatalf("concurrent bridge calls: get=%d put=%d submits=%d", get, put, submits)
	}
	if approved, rebates := shippingContractEvents(t, env, id); approved != 1 || rebates != 1 {
		t.Fatalf("concurrent business side effects: approved=%d rebates=%d", approved, rebates)
	}
	shippingRequireProgress(t, env, id, "verified", "verified", 1, false)
}

func TestShippingDraftRestoreCapabilityLossAndExplicitClear(t *testing.T) {
	env := newShippingTestEnv(t)
	owner := shippingOwner()
	selection := shippingSelectionFixture()
	draftID := UUID()
	draftPayload := Object{
		"customer_id": 7, "customer_name": "模拟客户", "address": "", "remark": "", "delivery_method": "delivery",
		"shipping_selection": Object{"address_id": selection.AddressID, "address_version": selection.AddressVersion},
		"items":              []Object{{"product_id": 1, "quantity": 3}},
	}
	saved := shippingSaveDraft(t, env, owner, draftID, draftPayload, nil)
	revision := Str(saved["revision"])
	draftSelection := Obj(Obj(saved["draft"])["shipping_selection"])
	if draftSelection["address_id"] != selection.AddressID || draftSelection["address_version"] != selection.AddressVersion {
		t.Fatalf("saved draft selection: %#v", saved)
	}

	env.bridge.mu.Lock()
	env.bridge.readEnabled, env.bridge.writeEnabled = false, false
	env.bridge.mu.Unlock()
	restored := shippingReadDraft(t, env, owner, draftID)
	restoredSelection := Obj(Obj(restored["draft"])["shipping_selection"])
	if restoredSelection["address_id"] != selection.AddressID || restoredSelection["address_version"] != selection.AddressVersion {
		t.Fatalf("draft lost selection under capability loss: %#v", restored)
	}

	env.bridge.resetCounts()
	blocked := shippingOrderInput(selection, "delivery")
	blocked.Draft = &draftRef{ID: draftID, Revision: revision}
	if _, err := env.app.createOrder(t.Context(), owner, blocked, false); err == nil {
		t.Fatal("selected draft order succeeded with capability disabled")
	} else if status, code := shippingAPIErrorStatus(err); status != 503 || code != "shipping_address_unavailable" {
		t.Fatalf("capability-disabled draft order: %d %q %v", status, code, err)
	}
	_, list, get, put, submits := env.bridge.counts()
	if list != 0 || get != 0 || put != 0 || submits != 0 {
		t.Fatalf("capability-disabled selected draft wrote: list=%d get=%d put=%d submits=%d", list, get, put, submits)
	}
	var orders, drafts int
	if err := env.app.DB.QueryRow(`SELECT count(*) FROM orders`).Scan(&orders); err != nil || orders != 0 {
		t.Fatalf("blocked draft persisted order: orders=%d err=%v", orders, err)
	}
	if err := env.app.DB.QueryRow(`SELECT count(*) FROM order_drafts WHERE id=?`, draftID).Scan(&drafts); err != nil || drafts != 1 {
		t.Fatalf("blocked draft was consumed: drafts=%d err=%v", drafts, err)
	}

	env.bridge.resetCounts()
	cleared := shippingOrderInput(nil, "delivery")
	cleared.Draft = &draftRef{ID: draftID, Revision: revision}
	prepared, err := env.preparedInput(owner, cleared)
	if err != nil {
		t.Fatal(err)
	}
	view, err := env.app.createOrder(t.Context(), owner, prepared, false)
	if err != nil {
		t.Fatal(err)
	}
	order := Obj(view["order"])
	if order["shipping_status"] != "not_selected" {
		t.Fatalf("cleared order shipping status: %#v", order)
	}
	snapshot := Obj(view["snapshot"])
	header := Obj(snapshot["header"])
	if snapshot["address"] != "" || header["recipient"] != "" || header["recipient_phone"] != "" || snapshot["shipping_address"] != nil {
		t.Fatalf("cleared order retained shipping data: %#v", snapshot)
	}
	health, list, get, put, submits := env.bridge.counts()
	if health+list+get+put+submits != 0 {
		t.Fatalf("explicit blank draft order called shipping bridge: health=%d list=%d get=%d put=%d submits=%d", health, list, get, put, submits)
	}
	if err := env.app.DB.QueryRow(`SELECT count(*) FROM order_drafts WHERE id=?`, draftID).Scan(&drafts); err != nil || drafts != 0 {
		t.Fatalf("cleared draft was not consumed: drafts=%d err=%v", drafts, err)
	}

	nullDraft := shippingSaveDraft(t, env, owner, UUID(), Object{
		"customer_id": 7, "customer_name": "模拟客户", "address": "", "remark": "", "delivery_method": "delivery",
		"shipping_selection": nil, "items": []Object{{"product_id": 1, "quantity": 3}},
	}, nil)
	value, present := Obj(nullDraft["draft"])["shipping_selection"]
	if !present || value != nil {
		t.Fatalf("explicit null draft selection not preserved: %#v", nullDraft)
	}
}

func TestShippingCapabilityChangeNeverWritesUnknownOrExistingContracts(t *testing.T) {
	t.Run("write disabled between probe and put leaves contract pending without put", func(t *testing.T) {
		env := newShippingTestEnv(t)
		prepared := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
		env.catalog.onAdd = func(Object) {
			env.bridge.mu.Lock()
			env.bridge.writeEnabled = false
			env.bridge.mu.Unlock()
		}
		env.bridge.resetCounts()
		view, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, true)
		if err != nil {
			t.Fatal(err)
		}
		order := Obj(view["order"])
		id := Str(order["id"])
		if order["state"] != "approved" || Str(order["zhibang_id"]) != "48" ||
			order["shipping_status"] != "pending_verification" || order["shipping_reason"] != "not_set" {
			t.Fatalf("write-disabled midflight order: %#v", order)
		}
		if len(shippingCatalogAdds(env)) != 1 {
			t.Fatal("write-disabled midflight add count")
		}
		_, _, get, put, submits := env.bridge.counts()
		if get != 2 || put != 0 || submits != 0 {
			t.Fatalf("write-disabled midflight calls: get=%d put=%d submits=%d", get, put, submits)
		}
		shippingRequireProgress(t, env, id, "pending_verification", "not_set", 0, false)

		env.bridge.mu.Lock()
		env.bridge.writeEnabled = true
		env.bridge.mu.Unlock()
		env.bridge.resetCounts()
		if _, err = env.app.createOrder(t.Context(), shippingOwner(), prepared, true); err != nil {
			t.Fatal(err)
		}
		if len(shippingCatalogAdds(env)) != 1 {
			t.Fatal("replay after capability restored added contract")
		}
		_, _, _, put, submits = env.bridge.counts()
		if put != 0 || submits != 0 {
			t.Fatalf("attached recovery auto-wrote address: put=%d submits=%d", put, submits)
		}
	})

	t.Run("attached progress survives capability off and never rebuilds", func(t *testing.T) {
		env := newShippingTestEnv(t)
		prepared := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
		env.bridge.setFail(&shippingPutFail{Status: 504, Code: "upstream_timeout"})
		env.bridge.resetCounts()
		view, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, true)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(view["order"])["id"])
		shippingRequireProgress(t, env, id, "pending_verification", "set_unknown", 1, false)
		env.bridge.resetCounts()
		env.bridge.mu.Lock()
		env.bridge.readEnabled, env.bridge.writeEnabled = false, false
		env.bridge.mu.Unlock()
		replayed, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, true)
		if err != nil {
			t.Fatal(err)
		}
		order := Obj(replayed["order"])
		if order["state"] != "approved" || Str(order["zhibang_id"]) != "48" ||
			order["shipping_status"] != "pending_verification" || order["shipping_reason"] != "read_failed" {
			t.Fatalf("capability-off replay: %#v", order)
		}
		if len(shippingCatalogAdds(env)) != 1 {
			t.Fatal("capability-off replay duplicated contract")
		}
		health, list, get, put, submits := env.bridge.counts()
		if health == 0 || list != 0 || get != 0 || put != 0 || submits != 0 {
			t.Fatalf("capability-off replay calls: health=%d list=%d get=%d put=%d submits=%d", health, list, get, put, submits)
		}

		revision := shippingProgressRow(t, env.app.DB, id).Revision
		if _, err = shippingReconcileCall(env, shippingOwner(), id, revision); err == nil {
			t.Fatal("reconcile succeeded with read capability off")
		} else if status, _ := shippingAPIErrorStatus(err); status != 503 {
			t.Fatalf("reconcile with read off: %d %v", status, err)
		}
		if _, _, _, put, submits = env.bridge.counts(); put != 0 || submits != 0 {
			t.Fatalf("reconcile with read off wrote: put=%d submits=%d", put, submits)
		}
		if len(shippingCatalogAdds(env)) != 1 {
			t.Fatal("reconcile with read off rebuilt contract")
		}

		env.bridge.mu.Lock()
		env.bridge.readEnabled, env.bridge.writeEnabled = true, true
		env.bridge.mu.Unlock()
		revision = shippingProgressRow(t, env.app.DB, id).Revision
		writer, err := shippingReconcileCall(env, shippingOwner(), id, revision)
		if err != nil || writer.Code != 200 {
			t.Fatalf("reconcile after capability restored: %d %v", writer.Code, err)
		}
		shippingRequireProgress(t, env, id, "pending_verification", "set_unknown", 1, false)
		if _, _, _, put, submits = env.bridge.counts(); put != 0 || submits != 0 {
			t.Fatalf("read-only reconcile wrote after capability restored: put=%d submits=%d", put, submits)
		}
	})

	t.Run("legacy capability responses block selected orders without writes", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			breakIt    func(*shippingTestEnv)
			wantStatus int
			wantCode   string
		}{
			{"old bridge without capability", func(env *shippingTestEnv) {
				env.bridge.mu.Lock()
				env.bridge.healthRaw = `{"ok":true,"service":"zhibang-bridge"}`
				env.bridge.mu.Unlock()
			}, 503, "shipping_address_unavailable"},
			{"wrong capability type", func(env *shippingTestEnv) {
				env.bridge.mu.Lock()
				env.bridge.healthRaw = `{"ok":true,"features":{"shipping_addresses":{"read_enabled":true,"write_enabled":"true"}}}`
				env.bridge.mu.Unlock()
			}, 503, "shipping_address_unavailable"},
			{"read disabled", func(env *shippingTestEnv) {
				env.bridge.mu.Lock()
				env.bridge.readEnabled, env.bridge.writeEnabled = false, false
				env.bridge.mu.Unlock()
			}, 503, "shipping_address_unavailable"},
			{"read only", func(env *shippingTestEnv) {
				env.bridge.mu.Lock()
				env.bridge.writeEnabled = false
				env.bridge.mu.Unlock()
			}, 503, "shipping_write_unavailable"},
			{"capability probe timeout", func(env *shippingTestEnv) {
				env.bridge.mu.Lock()
				env.bridge.healthDelay = 120 * time.Millisecond
				env.bridge.mu.Unlock()
				env.ship.timeout = 25 * time.Millisecond
			}, 504, "shipping_address_unavailable"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				env := newShippingTestEnv(t)
				prepared := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
				tc.breakIt(env)
				defer func() {
					env.ship.timeout = 500 * time.Millisecond
					env.bridge.mu.Lock()
					env.bridge.healthDelay = 0
					env.bridge.mu.Unlock()
				}()
				env.bridge.resetCounts()
				if _, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, true); err == nil {
					t.Fatal("selected order succeeded with unavailable capability")
				} else if status, code := shippingAPIErrorStatus(err); status != tc.wantStatus || code != tc.wantCode {
					t.Fatalf("capability error: %d %q %v", status, code, err)
				}
				if len(shippingCatalogAdds(env)) != 0 {
					t.Fatal("unavailable capability added contract")
				}
				_, _, get, put, submits := env.bridge.counts()
				if get != 0 || put != 0 || submits != 0 {
					t.Fatalf("unavailable capability wrote: get=%d put=%d submits=%d", get, put, submits)
				}
				var count int
				if err := env.app.DB.QueryRow(`SELECT count(*) FROM orders`).Scan(&count); err != nil || count != 0 {
					t.Fatalf("unavailable capability persisted order: %d %v", count, err)
				}
			})
		}
	})

	t.Run("blank order succeeds with every broken capability response and zero bridge calls", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			breakIt func(*shippingTestEnv)
		}{
			{"old bridge", func(env *shippingTestEnv) {
				env.bridge.mu.Lock()
				env.bridge.healthRaw = `{"ok":true,"service":"zhibang-bridge"}`
				env.bridge.mu.Unlock()
			}},
			{"wrong capability type", func(env *shippingTestEnv) {
				env.bridge.mu.Lock()
				env.bridge.healthRaw = `{"ok":true,"features":{"shipping_addresses":{"read_enabled":"true","write_enabled":false}}}`
				env.bridge.mu.Unlock()
			}},
			{"read only", func(env *shippingTestEnv) {
				env.bridge.mu.Lock()
				env.bridge.writeEnabled = false
				env.bridge.mu.Unlock()
			}},
			{"probe timeout", func(env *shippingTestEnv) {
				env.bridge.mu.Lock()
				env.bridge.healthDelay = 100 * time.Millisecond
				env.bridge.mu.Unlock()
				env.ship.timeout = 20 * time.Millisecond
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				env := newShippingTestEnv(t)
				tc.breakIt(env)
				defer func() {
					env.ship.timeout = 500 * time.Millisecond
					env.bridge.mu.Lock()
					env.bridge.healthDelay = 0
					env.bridge.mu.Unlock()
				}()
				env.bridge.resetCounts()
				prepared := shippingPreparedDirect(t, env, nil, "delivery")
				view, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, true)
				if err != nil {
					t.Fatal(err)
				}
				if Obj(view["order"])["shipping_status"] != "not_selected" {
					t.Fatalf("blank order status: %#v", view["order"])
				}
				if len(shippingCatalogAdds(env)) != 1 {
					t.Fatal("blank order add count")
				}
				health, list, get, put, submits := env.bridge.counts()
				if health+list+get+put+submits != 0 {
					t.Fatalf("blank order touched shipping bridge: health=%d list=%d get=%d put=%d submits=%d", health, list, get, put, submits)
				}
			})
		}
	})
}

func TestShippingReconcileValidationPermissionsAndCustomerProjection(t *testing.T) {
	t.Run("legacy and unsubmitted orders are not initialized", func(t *testing.T) {
		env := newShippingTestEnv(t)
		owner := shippingOwner()
		legacyInput := shippingOrderInput(nil, "delivery")
		legacyInput.Address = "历史手工地址"
		preparedLegacy, err := env.preparedInput(owner, legacyInput)
		if err != nil {
			t.Fatal(err)
		}
		pendingLegacy, err := env.app.createOrder(t.Context(), owner, preparedLegacy, false)
		if err != nil {
			t.Fatal(err)
		}
		legacyID := Str(Obj(pendingLegacy["order"])["id"])
		if _, err = shippingFinanceApprove(env, legacyID); err != nil {
			t.Fatal(err)
		}
		env.bridge.resetCounts()
		if _, err = shippingReconcileCall(env, shippingFinance(), legacyID, 0); err == nil {
			t.Fatal("legacy order was reconciled")
		} else if status, code := shippingAPIErrorStatus(err); status != 409 || code != "no_shipping_progress" {
			t.Fatalf("legacy reconcile: %d %q %v", status, code, err)
		}
		if progress := shippingProgressRow(t, env.app.DB, legacyID); progress != nil {
			t.Fatalf("legacy order initialized progress: %#v", progress)
		}
		health, list, get, put, submits := env.bridge.counts()
		if health+list+get+put+submits != 0 {
			t.Fatalf("legacy reconcile touched bridge: health=%d list=%d get=%d put=%d submits=%d", health, list, get, put, submits)
		}

		preparedPending := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
		pending, err := env.app.createOrder(t.Context(), owner, preparedPending, false)
		if err != nil {
			t.Fatal(err)
		}
		pendingID := Str(Obj(pending["order"])["id"])
		env.bridge.resetCounts()
		if _, err = shippingReconcileCall(env, shippingOwner(), pendingID, 0); err == nil {
			t.Fatal("pending order without contract was reconciled")
		} else if status, code := shippingAPIErrorStatus(err); status != 409 || code != "no_contract" {
			t.Fatalf("pending reconcile: %d %q %v", status, code, err)
		}
		if progress := shippingProgressRow(t, env.app.DB, pendingID); progress != nil {
			t.Fatalf("pending reconcile initialized progress: %#v", progress)
		}
		_, _, get, put, submits = env.bridge.counts()
		if get != 0 || put != 0 || submits != 0 {
			t.Fatalf("pending reconcile touched bridge: get=%d put=%d submits=%d", get, put, submits)
		}
	})

	t.Run("reconcile enforces revision ownership and hides staff fields from customers", func(t *testing.T) {
		env := newShippingTestEnv(t)
		prepared := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
		env.bridge.resetCounts()
		view, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, true)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(view["order"])["id"])
		progress := shippingRequireProgress(t, env, id, "verified", "verified", 1, false)
		revision := progress.Revision

		customer := Identity{Username: "customer7", CustomerID: 7}
		otherStaff := Identity{Username: "other-sales"}
		env.bridge.resetCounts()
		if _, err = shippingReconcileCall(env, customer, id, revision); err == nil {
			t.Fatal("customer reconciled shipping address")
		} else if status, _ := shippingAPIErrorStatus(err); status != 403 {
			t.Fatalf("customer reconcile status: %d %v", status, err)
		}
		if _, err = shippingReconcileCall(env, otherStaff, id, revision); err == nil {
			t.Fatal("other staff reconciled shipping address")
		} else if status, _ := shippingAPIErrorStatus(err); status != 404 {
			t.Fatalf("other staff reconcile status: %d %v", status, err)
		}
		if _, err = shippingReconcileCall(env, shippingOwner(), id, revision+1); err == nil {
			t.Fatal("stale revision reconciled")
		} else if status, code := shippingAPIErrorStatus(err); status != 409 || code != "shipping_progress_changed" {
			t.Fatalf("stale reconcile: %d %q %v", status, code, err)
		}
		health, list, get, put, submits := env.bridge.counts()
		if health+list+get+put+submits != 0 {
			t.Fatalf("rejected reconcile touched bridge: health=%d list=%d get=%d put=%d submits=%d", health, list, get, put, submits)
		}

		staffView := shippingViewOf(t, env, shippingOwner(), id)
		staffOrder := Obj(staffView["order"])
		staffSnapshot := Obj(staffView["snapshot"])
		if staffOrder["shipping_status"] != "verified" || staffOrder["shipping_reason"] != "verified" || Int(staffOrder["shipping_revision"]) != revision {
			t.Fatalf("staff shipping metadata: %#v", staffOrder)
		}
		selection := Obj(staffSnapshot["shipping_selection"])
		if selection["address_id"] != shippingAddressFixture().AddressID || selection["address_version"] != shippingAddressFixture().AddressVersion {
			t.Fatalf("staff selection projection: %#v", staffSnapshot)
		}

		customerView := shippingViewOf(t, env, customer, id)
		customerOrder := Obj(customerView["order"])
		customerSnapshot := Obj(customerView["snapshot"])
		if customerOrder["shipping_status"] != "verified" || customerOrder["shipping_reason"] != nil || customerOrder["shipping_revision"] != nil {
			t.Fatalf("customer shipping metadata: %#v", customerOrder)
		}
		if actions, ok := customerOrder["shipping_actions"].([]string); !ok || len(actions) != 0 {
			t.Fatalf("customer shipping actions: %#v", customerOrder["shipping_actions"])
		}
		if _, present := customerOrder["zhibang_id"]; present {
			t.Fatalf("customer saw internal contract ordinal: %#v", customerOrder)
		}
		for _, key := range []string{"shipping_address", "shipping_selection"} {
			if _, present := customerSnapshot[key]; present {
				t.Fatalf("customer snapshot leaked %s: %#v", key, customerSnapshot)
			}
		}
		encoded, err := json.Marshal(customerView)
		if err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{shippingAddressFixture().AddressID, shippingAddressFixture().AddressVersion, `"contract_ord"`, `"shipping_progress"`} {
			if strings.Contains(string(encoded), forbidden) {
				t.Fatalf("customer view leaked %q: %s", forbidden, encoded)
			}
		}

		writer, err := shippingReconcileCall(env, shippingOwner(), id, revision)
		if err != nil || writer.Code != 200 {
			t.Fatalf("owner reconcile: %d %v", writer.Code, err)
		}
		shippingRequireProgress(t, env, id, "verified", "verified", 1, false)
	})
}

func TestShippingBridge12CapabilitiesOffEdgeCases(t *testing.T) {
	t.Run("empty address list is a successful empty array, not missing customer", func(t *testing.T) {
		env := newShippingTestEnv(t)
		env.bridge.mu.Lock()
		env.bridge.addresses["7"] = []shippingAddressEntry{}
		env.bridge.mu.Unlock()
		writer, err := shippingList(env, shippingOwner(), "7")
		if err != nil || writer.Code != 200 {
			t.Fatalf("empty list: %d %v", writer.Code, err)
		}
		var doc Object
		if err := Decode(writer.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		rows, ok := doc["addresses"].([]any)
		if !ok || len(rows) != 0 || doc["ok"] != true || doc["customer_id"] != json.Number("7") || doc["shipping_write_enabled"] != true {
			t.Fatalf("empty list response: %#v", doc)
		}
	})

	t.Run("is_default boolean and null pass through unchanged", func(t *testing.T) {
		env := newShippingTestEnv(t)
		env.bridge.mu.Lock()
		entry := shippingAddressFixture()
		flags := []*bool{shippingBool(true), shippingBool(false), nil}
		rows := []shippingAddressEntry{}
		for index, flag := range flags {
			item := entry
			item.AddressID = shippingTestOpaque("sa_", 10+index)
			item.AddressVersion = shippingTestOpaque("v1_", 20+index)
			item.IsDefault = flag
			rows = append(rows, item)
		}
		env.bridge.addresses["7"] = rows
		env.bridge.mu.Unlock()
		writer, err := shippingList(env, shippingOwner(), "7")
		if err != nil || writer.Code != 200 {
			t.Fatalf("default list: %d %v", writer.Code, err)
		}
		var doc Object
		if err := Decode(writer.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		got := Objects(doc["addresses"])
		if len(got) != 3 || got[0]["is_default"] != true || got[1]["is_default"] != false || got[2]["is_default"] != nil {
			t.Fatalf("default states changed: %#v", got)
		}
	})

	t.Run("both capabilities false fails closed and blank ordering still succeeds", func(t *testing.T) {
		env := newShippingTestEnv(t)
		env.bridge.mu.Lock()
		env.bridge.readEnabled, env.bridge.writeEnabled = false, false
		env.bridge.mu.Unlock()
		env.bridge.resetCounts()
		if _, err := shippingList(env, shippingOwner(), "7"); err == nil {
			t.Fatal("disabled list succeeded as empty")
		} else if status, code := shippingAPIErrorStatus(err); status != 503 || code != "shipping_address_unavailable" {
			t.Fatalf("disabled list: %d %q %v", status, code, err)
		}
		if _, err := env.app.calculate(t.Context(), shippingOwner(), shippingOrderInput(shippingSelectionFixture(), "delivery"), false, nil); err == nil {
			t.Fatal("selected quote succeeded with read disabled")
		} else if status, code := shippingAPIErrorStatus(err); status != 503 || code != "shipping_address_unavailable" {
			t.Fatalf("selected quote with read disabled: %d %q %v", status, code, err)
		}
		env.bridge.resetCounts()
		blank := shippingPreparedDirect(t, env, nil, "delivery")
		view, err := env.app.createOrder(t.Context(), shippingOwner(), blank, true)
		if err != nil {
			t.Fatal(err)
		}
		if status, _ := shippingOrderStatus(view); status != "not_selected" {
			t.Fatalf("blank order status: %q", status)
		}
		if adds := shippingCatalogAdds(env); len(adds) != 1 {
			t.Fatalf("blank order add count: %d", len(adds))
		}
		health, list, get, put, submits := env.bridge.counts()
		if health+list+get+put+submits != 0 {
			t.Fatalf("blank order touched shipping bridge: health=%d list=%d get=%d put=%d submits=%d", health, list, get, put, submits)
		}
	})
}

func shippingBool(value bool) *bool {
	return &value
}

func TestShippingPendingResubmitClearsSelectionAndApprovesBlank(t *testing.T) {
	env := newShippingTestEnv(t)
	owner := shippingOwner()
	id, err := env.createPending(owner, shippingOrderInput(shippingSelectionFixture(), "delivery"))
	if err != nil {
		t.Fatal(err)
	}
	view := shippingViewOf(t, env, owner, id)
	if status, _ := shippingOrderStatus(view); status != "pending_contract" {
		t.Fatalf("pending selected status: %q", status)
	}
	env.bridge.mu.Lock()
	env.bridge.readEnabled, env.bridge.writeEnabled = false, false
	env.bridge.mu.Unlock()
	env.bridge.resetCounts()
	if _, err = shippingFinanceApprove(env, id); err == nil {
		t.Fatal("selected pending approval succeeded with capabilities disabled")
	} else if status, code := shippingAPIErrorStatus(err); status != 503 || code != "shipping_address_unavailable" {
		t.Fatalf("selected approval with capabilities disabled: %d %q %v", status, code, err)
	}
	if adds := shippingCatalogAdds(env); len(adds) != 0 {
		t.Fatalf("capability-disabled approval added contract: %d", len(adds))
	}
	if progress := shippingProgressRow(t, env.app.DB, id); progress != nil {
		t.Fatalf("capability-disabled approval initialized progress: %#v", progress)
	}
	if _, list, get, put, submits := env.bridge.counts(); list != 0 || get != 0 || put != 0 || submits != 0 {
		t.Fatalf("capability-disabled approval wrote bridge: list=%d get=%d put=%d submits=%d", list, get, put, submits)
	}
	order, err := ReadOrder(t.Context(), env.app.DB, id, owner)
	if err != nil {
		t.Fatal(err)
	}
	if order["state"] != "pending" || order["contract_submitted"] == true {
		t.Fatalf("blocked approval changed order: %#v", order)
	}

	returned, err := env.app.transition(t.Context(), shippingFinance(), id, "return")
	if err != nil {
		t.Fatal(err)
	}
	revision := Int(Obj(returned["order"])["return_revision"])
	cleared, err := env.preparedInput(owner, shippingOrderInput(nil, "delivery"))
	if err != nil {
		t.Fatal(err)
	}
	env.bridge.resetCounts()
	resubmitted, err := env.app.resubmit(t.Context(), owner, id, resubmission{Revision: revision, Input: cleared})
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := shippingOrderStatus(resubmitted); status != "not_selected" {
		t.Fatalf("cleared resubmission status: %q", status)
	}
	if health, list, get, put, submits := env.bridge.counts(); health+list+get+put+submits != 0 {
		t.Fatalf("cleared resubmission touched shipping bridge: health=%d list=%d get=%d put=%d submits=%d", health, list, get, put, submits)
	}

	env.bridge.resetCounts()
	approved, err := shippingFinanceApprove(env, id)
	if err != nil {
		t.Fatal(err)
	}
	orderView := Obj(approved["order"])
	if orderView["state"] != "approved" || Str(orderView["shipping_status"]) != "not_selected" {
		t.Fatalf("blank approved order: %#v", orderView)
	}
	adds := shippingCatalogAdds(env)
	if len(adds) != 1 || adds[0]["DeliveryAddress"] != "" {
		t.Fatalf("blank approved contract payload: %#v", adds)
	}
	if progress := shippingProgressRow(t, env.app.DB, id); progress != nil {
		t.Fatalf("blank approved order initialized progress: %#v", progress)
	}
	if health, list, get, put, submits := env.bridge.counts(); health+list+get+put+submits != 0 {
		t.Fatalf("blank approval touched shipping bridge: health=%d list=%d get=%d put=%d submits=%d", health, list, get, put, submits)
	}
}

func TestShippingReconcileConfigErrorAndContractIdentityChecks(t *testing.T) {
	t.Run("contract read config error retains progress without rewrite or rebuild", func(t *testing.T) {
		env := newShippingTestEnv(t)
		prepared := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
		view, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, true)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(view["order"])["id"])
		shippingRequireProgress(t, env, id, "verified", "verified", 1, false)
		env.bridge.mu.Lock()
		env.bridge.getStatus, env.bridge.getCode = 500, "config_error"
		env.bridge.mu.Unlock()
		revision := shippingProgressRow(t, env.app.DB, id).Revision
		if _, err = shippingReconcileCall(env, shippingOwner(), id, revision); err == nil {
			t.Fatal("reconcile succeeded with contract read config error")
		} else if status, code := shippingAPIErrorStatus(err); status != 503 || code != "config_error" {
			t.Fatalf("reconcile config error: %d %q %v", status, code, err)
		}
		shippingRequireProgress(t, env, id, "pending_verification", "read_failed", 1, false)
		if len(shippingCatalogAdds(env)) != 1 {
			t.Fatal("config error rebuilt contract")
		}
		if _, _, _, put, submits := env.bridge.counts(); put != 1 || submits != 1 {
			t.Fatalf("config error rewrote shipping: put=%d submits=%d", put, submits)
		}
		env.bridge.mu.Lock()
		env.bridge.getStatus, env.bridge.getCode = 0, ""
		env.bridge.mu.Unlock()
		revision = shippingProgressRow(t, env.app.DB, id).Revision
		writer, err := shippingReconcileCall(env, shippingOwner(), id, revision)
		if err != nil || writer.Code != 200 {
			t.Fatalf("reconcile after config recovery: %d %v", writer.Code, err)
		}
		shippingRequireProgress(t, env, id, "verified", "verified", 1, false)
		if _, _, _, put, submits := env.bridge.counts(); put != 1 || submits != 1 {
			t.Fatalf("recovery rewrote shipping: put=%d submits=%d", put, submits)
		}
	})

	entry := shippingAddressFixture()
	full := shippingFieldsFromAddress(entry)
	for _, tc := range []struct {
		name  string
		state shippingBridgeState
	}{
		{"ord mismatch", shippingBridgeState{Present: true, Fields: full, OrdOverride: "49"}},
		{"customer mismatch", shippingBridgeState{Present: true, Fields: full, CustomerOverride: "8"}},
		{"missing customer identity", shippingBridgeState{Present: false, Raw: `{"ok":true,"ord":48,"shipping_address":null}`}},
		{"string ord is not coerced", shippingBridgeState{Present: false, Raw: `{"ok":true,"ord":"48","customer_id":7,"shipping_address":null}`}},
	} {
		t.Run("identity "+tc.name, func(t *testing.T) {
			env := newShippingTestEnv(t)
			prepared := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
			view, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, true)
			if err != nil {
				t.Fatal(err)
			}
			id := Str(Obj(view["order"])["id"])
			env.bridge.setState(tc.state)
			revision := shippingProgressRow(t, env.app.DB, id).Revision
			writer, err := shippingReconcileCall(env, shippingOwner(), id, revision)
			if err != nil || writer.Code != 200 {
				t.Fatalf("identity reconcile: %d %v", writer.Code, err)
			}
			var result Object
			if err = Decode(writer.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			order := Obj(result["order"])
			if order["shipping_status"] != "conflict" || order["shipping_reason"] != "contract_identity_mismatch" {
				t.Fatalf("identity mismatch view: %#v", order)
			}
			shippingRequireProgress(t, env, id, "conflict", "contract_identity_mismatch", 1, true)
			if len(shippingCatalogAdds(env)) != 1 {
				t.Fatal("identity mismatch rebuilt contract")
			}
			if _, _, _, put, submits := env.bridge.counts(); put != 1 || submits != 1 {
				t.Fatalf("identity mismatch rewrote shipping: put=%d submits=%d", put, submits)
			}
		})
	}

	t.Run("missing snapshot key stays pending incomplete", func(t *testing.T) {
		env := newShippingTestEnv(t)
		prepared := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
		view, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, true)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(view["order"])["id"])
		env.bridge.setState(shippingBridgeState{Present: true, Fields: full, MissingKey: "postal_code"})
		revision := shippingProgressRow(t, env.app.DB, id).Revision
		if _, err = shippingReconcileCall(env, shippingOwner(), id, revision); err == nil {
			t.Fatal("missing snapshot key was accepted")
		} else if status, code := shippingAPIErrorStatus(err); status != 502 || code != "shipping_read_failed" {
			t.Fatalf("missing snapshot key: %d %q %v", status, code, err)
		}
		shippingRequireProgress(t, env, id, "pending_verification", "incomplete_snapshot", 1, false)
		if _, _, _, put, submits := env.bridge.counts(); put != 1 || submits != 1 {
			t.Fatalf("missing snapshot key rewrote shipping: put=%d submits=%d", put, submits)
		}
	})
}

func TestShippingIdentityConflictSanitizesInvalidOrdinal(t *testing.T) {
	env := newShippingTestEnv(t)
	owner := shippingOwner()
	for index, rawOrd := range []string{"", "001"} {
		prepared, err := env.preparedInput(owner, shippingOrderInput(shippingSelectionFixture(), "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		view, err := env.app.createOrder(t.Context(), owner, prepared, false)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(view["order"])["id"])
		order, err := ReadOrder(t.Context(), env.app.DB, id, owner)
		if err != nil {
			t.Fatal(err)
		}
		if err = env.contract.recordShippingConflict(t.Context(), order, rawOrd, "SO-INVALID-"+string(rune('a'+index)), "contract_identity_mismatch", owner.Username); err != nil {
			t.Fatal(err)
		}
		progress := shippingProgressRow(t, env.app.DB, id)
		if progress == nil || progress.Status != "conflict" || progress.Reason != "contract_identity_mismatch" || !progress.Sticky {
			t.Fatalf("invalid ordinal progress %d: %#v", index, progress)
		}
		if progress.ContractOrd != "invalid:"+id {
			t.Fatalf("invalid ordinal storage %d: %q", index, progress.ContractOrd)
		}
	}
}
