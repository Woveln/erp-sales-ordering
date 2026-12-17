package sales

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func shippingCatalogAdds(env *shippingTestEnv) []Object {
	env.catalog.mu.Lock()
	defer env.catalog.mu.Unlock()
	result := make([]Object, len(env.catalog.added))
	for index, item := range env.catalog.added {
		result[index] = shippingContractClone(item)
	}
	return result
}

func shippingLastPutBody(bridge *shippingFakeBridge) Object {
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	if bridge.lastPutBody == nil {
		return Object{}
	}
	return shippingContractClone(bridge.lastPutBody)
}

func shippingViewOf(t *testing.T, env *shippingTestEnv, user Identity, id string) Object {
	t.Helper()
	order, err := ReadOrder(t.Context(), env.app.DB, id, user)
	if err != nil {
		t.Fatal(err)
	}
	view, err := VisibleOrder(order, user)
	if err != nil {
		t.Fatal(err)
	}
	return view
}

func shippingReconcileCall(env *shippingTestEnv, user Identity, id string, revision int64) (*httptest.ResponseRecorder, error) {
	data, _ := json.Marshal(Object{"expected_revision": revision})
	req := httptest.NewRequest(http.MethodPost, "/api/orders/"+id+"/shipping-address/reconcile", bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	req.Pattern = "POST /api/orders/{id}/shipping-address/reconcile"
	req.SetPathValue("id", id)
	writer := httptest.NewRecorder()
	err := env.contract.reconcileShipping(writer, req, user)
	return writer, err
}

func shippingContractEvents(t *testing.T, env *shippingTestEnv, id string) (approvedEvents, rebates int) {
	t.Helper()
	if err := env.app.DB.QueryRow(`SELECT count(*) FROM order_events WHERE order_id=? AND action='approved'`, id).Scan(&approvedEvents); err != nil {
		t.Fatal(err)
	}
	if err := env.app.DB.QueryRow(`SELECT count(*) FROM rebate_entries WHERE order_id=?`, id).Scan(&rebates); err != nil {
		t.Fatal(err)
	}
	return approvedEvents, rebates
}

func shippingFinanceApprove(env *shippingTestEnv, id string) (Object, error) {
	return env.app.transition(env.t.Context(), shippingFinance(), id, "approve")
}

func TestShippingDirectSelectedAddressVerifiedAndIdempotent(t *testing.T) {
	env := newShippingTestEnv(t)
	owner := shippingOwner()
	selection := shippingSelectionFixture()
	prepared, err := env.preparedInput(owner, shippingOrderInput(selection, "delivery"))
	if err != nil {
		t.Fatal(err)
	}
	view, err := env.app.createOrder(t.Context(), owner, prepared, true)
	if err != nil {
		t.Fatal(err)
	}
	order := Obj(view["order"])
	id := Str(order["id"])
	if order["state"] != "approved" || order["shipping_status"] != "verified" || order["shipping_reason"] != "verified" {
		t.Fatalf("direct order view: %#v", order)
	}
	snapshot := Obj(view["snapshot"])
	header := Obj(snapshot["header"])
	entry := shippingAddressFixture()
	if snapshot["address"] != *entry.Address || header["recipient"] != *entry.Recipient || header["recipient_phone"] != *entry.Mobile {
		t.Fatalf("derived shipping fields: %#v", snapshot)
	}
	if _, present := snapshot["shipping_address"]; present {
		t.Fatalf("frozen internal shipping snapshot leaked in view: %#v", snapshot)
	}
	if selection := Obj(snapshot["shipping_selection"]); selection["address_id"] != entry.AddressID || selection["address_version"] != entry.AddressVersion {
		t.Fatalf("staff selection view lost raw identifiers: %#v", snapshot)
	}
	added := shippingCatalogAdds(env)
	if len(added) != 1 {
		t.Fatalf("expected one contract add, got %d", len(added))
	}
	sent := added[0]
	if sent["DeliveryWay"] != "送货" || sent["SeleManName"] != "sales" {
		t.Fatalf("unexpected contract header: %#v", sent)
	}
	for _, key := range []string{"DeliveryAddress", "DeliveryRecipient", "DeliveryPhone"} {
		if value, present := sent[key]; present && value != "" {
			t.Fatalf("address field %s must be deferred to Bridge: %#v", key, sent)
		}
	}
	putBody := shippingLastPutBody(env.bridge)
	if len(putBody) != 4 || putBody["expected_contract_version"] != "fixture-false" || putBody["customer_id"] != json.Number("7") ||
		putBody["address_id"] != entry.AddressID || putBody["expected_address_version"] != entry.AddressVersion {
		t.Fatalf("PUT body changed raw identifiers: %#v", putBody)
	}
	health, list, get, put, submits := env.bridge.counts()
	if put != 1 || submits != 1 || get != 4 || list < 2 || health < 2 {
		t.Fatalf("bridge calls: health=%d list=%d get=%d put=%d submits=%d", health, list, get, put, submits)
	}
	progress := shippingProgressRow(t, env.app.DB, id)
	if progress == nil || progress.Status != "verified" || progress.Reason != "verified" ||
		progress.Attempt != 1 || progress.ContractOrd != "48" || progress.ContractNumber != Str(order["number"]) ||
		progress.CustomerID != 7 || progress.ZCustomerID != "7" {
		t.Fatalf("progress: %#v", progress)
	}
	var writes, confirmations int
	err = env.app.DB.QueryRow(`SELECT
		(SELECT count(*) FROM contract_write_ledger WHERE order_id=? AND kind='detail_post'),
		(SELECT count(*) FROM contract_observations WHERE order_id=? AND stage='post_patch' AND http_status=200 AND binding_digest<>'')`,
		id, id).Scan(&writes, &confirmations)
	if err != nil || writes != 1 || confirmations != 1 {
		t.Fatalf("detail writes=%d confirmed reads=%d err=%v", writes, confirmations, err)
	}
	approvedEvents, rebates := shippingContractEvents(t, env, id)
	if approvedEvents != 1 || rebates != 1 {
		t.Fatalf("business side effects: approved=%d rebates=%d", approvedEvents, rebates)
	}

	// Replaying the same request or submitting an attached order must not add, patch or PUT again.
	again, err := env.app.createOrder(t.Context(), owner, prepared, true)
	if err != nil {
		t.Fatal(err)
	}
	if Obj(again["order"])["shipping_status"] != "verified" {
		t.Fatalf("replay status: %#v", again["order"])
	}
	health2, list2, get2, put2, submits2 := env.bridge.counts()
	if health2 != health || list2 != list || get2 != get || put2 != put || submits2 != submits {
		t.Fatalf("replay touched bridge: %d,%d,%d,%d,%d", health2, list2, get2, put2, submits2)
	}
	if len(shippingCatalogAdds(env)) != 1 {
		t.Fatal("replay added contract")
	}
	approvedEvents, rebates = shippingContractEvents(t, env, id)
	if approvedEvents != 1 || rebates != 1 {
		t.Fatalf("replay duplicated business side effects: approved=%d rebates=%d", approvedEvents, rebates)
	}

	revision := Int(Obj(view["order"])["shipping_revision"])
	writer, err := shippingReconcileCall(env, owner, id, revision)
	if status, _ := shippingAPIErrorStatus(err); status != 409 || writer.Body.Len() != 0 {
		t.Fatalf("reconcile: %d %v %s", writer.Code, err, writer.Body.String())
	}
	if current := shippingProgressRow(t, env.app.DB, id); current.Status != "verified" || current.Revision != revision {
		t.Fatalf("rejected reconcile changed verified progress: %#v", current)
	}
	_, _, get3, put3, submits3 := env.bridge.counts()
	if get3 != get || put3 != put || submits3 != submits {
		t.Fatalf("reconcile wrote bridge: get=%d put=%d submits=%d", get3, put3, submits3)
	}
}

func TestShippingFinanceApprovalLegacyAndPickupCompatibility(t *testing.T) {
	t.Run("finance selected", func(t *testing.T) {
		env := newShippingTestEnv(t)
		owner := shippingOwner()
		selection := shippingSelectionFixture()
		prepared, err := env.preparedInput(owner, shippingOrderInput(selection, "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		pending, err := env.app.createOrder(t.Context(), owner, prepared, false)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(pending["order"])["id"])
		if len(shippingCatalogAdds(env)) != 0 {
			t.Fatal("pending order added contract before approval")
		}
		if _, _, _, put, submits := env.bridge.counts(); put != 0 || submits != 0 {
			t.Fatal("pending order wrote contract address")
		}
		approved, err := shippingFinanceApprove(env, id)
		if err != nil {
			t.Fatal(err)
		}
		order := Obj(approved["order"])
		if order["state"] != "approved" || order["shipping_status"] != "verified" || Str(order["zhibang_id"]) != "48" {
			t.Fatalf("finance approved order: %#v", order)
		}
		if len(shippingCatalogAdds(env)) != 1 {
			t.Fatalf("finance approval add count: %d", len(shippingCatalogAdds(env)))
		}
		if _, _, _, put, submits := env.bridge.counts(); put != 1 || submits != 1 {
			t.Fatalf("finance approval bridge writes: put=%d submits=%d", put, submits)
		}
		if events, rebates := shippingContractEvents(t, env, id); events != 1 || rebates != 1 {
			t.Fatalf("finance approval side effects: approved=%d rebates=%d", events, rebates)
		}
		progress := shippingProgressRow(t, env.app.DB, id)
		if progress == nil || progress.Status != "verified" || progress.Attempt != 1 {
			t.Fatalf("finance progress: %#v", progress)
		}
		retry, err := shippingFinanceApprove(env, id)
		if err != nil {
			t.Fatal(err)
		}
		if Obj(retry["order"])["shipping_status"] != "verified" {
			t.Fatalf("finance retry: %#v", retry["order"])
		}
		if len(shippingCatalogAdds(env)) != 1 {
			t.Fatal("finance retry added contract")
		}
		if _, _, _, put, submits := env.bridge.counts(); put != 1 || submits != 1 {
			t.Fatalf("finance retry wrote address: put=%d submits=%d", put, submits)
		}
		if events, rebates := shippingContractEvents(t, env, id); events != 1 || rebates != 1 {
			t.Fatalf("finance retry duplicated side effects: approved=%d rebates=%d", events, rebates)
		}
	})

	t.Run("legacy manual address without shipping selection", func(t *testing.T) {
		env := newShippingTestEnv(t)
		owner := shippingOwner()
		input := shippingOrderInput(nil, "delivery")
		input.Address = "历史手工地址 1 号"
		input.Header.Recipient = "历史收件人"
		input.Header.RecipientPhone = "13700000000"
		prepared, err := env.preparedInput(owner, input)
		if err != nil {
			t.Fatal(err)
		}
		pending, err := env.app.createOrder(t.Context(), owner, prepared, false)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(pending["order"])["id"])
		env.bridge.resetCounts()
		approved, err := shippingFinanceApprove(env, id)
		if err != nil {
			t.Fatal(err)
		}
		if Obj(approved["order"])["shipping_status"] != "not_selected" {
			t.Fatalf("legacy shipping status: %#v", approved["order"])
		}
		if progress := shippingProgressRow(t, env.app.DB, id); progress != nil {
			t.Fatalf("legacy order initialized shipping progress: %#v", progress)
		}
		health, list, get, put, submits := env.bridge.counts()
		if health != 0 || list != 0 || get != 0 || put != 0 || submits != 0 {
			t.Fatalf("legacy order called shipping bridge: health=%d list=%d get=%d put=%d submits=%d", health, list, get, put, submits)
		}
		added := shippingCatalogAdds(env)
		if len(added) != 1 || added[0]["DeliveryAddress"] != "历史手工地址 1 号" ||
			added[0]["DeliveryRecipient"] != "历史收件人" || added[0]["DeliveryPhone"] != "13700000000" {
			t.Fatalf("legacy payload: %#v", added)
		}
	})

	t.Run("pickup clears selection and skips shipping bridge", func(t *testing.T) {
		env := newShippingTestEnv(t)
		owner := shippingOwner()
		input := shippingOrderInput(shippingSelectionFixture(), "pickup")
		input.Address = "自提不应保留"
		input.Header.Recipient = "自提收件人"
		input.Header.RecipientPhone = "10000000000"
		prepared, err := env.preparedInput(owner, input)
		if err != nil {
			t.Fatal(err)
		}
		env.bridge.resetCounts()
		view, err := env.app.createOrder(t.Context(), owner, prepared, true)
		if err != nil {
			t.Fatal(err)
		}
		if Obj(view["order"])["shipping_status"] != "not_required" {
			t.Fatalf("pickup status: %#v", view["order"])
		}
		header := Obj(Obj(view["snapshot"])["header"])
		if Obj(view["snapshot"])["address"] != "" || header["recipient"] != "" || header["recipient_phone"] != "" {
			t.Fatalf("pickup retained address fields: %#v", Obj(view["snapshot"]))
		}
		health, list, get, put, submits := env.bridge.counts()
		if health != 0 || list != 0 || get != 0 || put != 0 || submits != 0 {
			t.Fatalf("pickup called shipping bridge: health=%d list=%d get=%d put=%d submits=%d", health, list, get, put, submits)
		}
		added := shippingCatalogAdds(env)
		if len(added) != 1 || added[0]["DeliveryWay"] != "自提" || added[0]["DeliveryAddress"] != "" {
			t.Fatalf("pickup contract payload: %#v", added)
		}
		for _, key := range []string{"DeliveryRecipient", "DeliveryPhone"} {
			if value, present := added[0][key]; present && value != "" {
				t.Fatalf("pickup sent %s: %#v", key, added[0])
			}
		}
		if progress := shippingProgressRow(t, env.app.DB, Str(Obj(view["order"])["id"])); progress != nil {
			t.Fatalf("pickup created shipping progress: %#v", progress)
		}
	})
}
