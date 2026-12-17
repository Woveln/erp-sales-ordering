package sales

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"testing"
)

func TestManualShippingAfterAdd(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure *shippingPutFail
		status  int
	}{
		{"success", nil, 200},
		{"conflict", &shippingPutFail{Status: 409, Code: "state_conflict"}, 409},
		{"timeout", &shippingPutFail{Status: 504, Code: "upstream_timeout"}, 502},
		{"timeout-committed", &shippingPutFail{Status: 504, Code: "upstream_timeout", Commit: true}, 200},
		{"timeout-mismatch", &shippingPutFail{Status: 504, Code: "upstream_timeout", Commit: true, ReadbackBad: true}, 502},
	} {
		t.Run(tc.name, func(t *testing.T) { testManualShipping(t, tc.failure, tc.status) })
	}
}

func testManualShipping(t *testing.T, failure *shippingPutFail, status int) {
	env := newShippingTestEnv(t)
	owner := shippingOwner()
	prepared, err := env.preparedInput(owner, shippingOrderInput(nil, "delivery"))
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
	if _, err := call(Identity{Username: "other", Token: "token"}, "GET", nil); err == nil {
		t.Fatal("other employee allowed")
	}
	initial, err := call(owner, "GET", nil)
	if err != nil {
		t.Fatal(err)
	}
	entry := shippingAddressFixture()
	body := Object{"address_id": entry.AddressID, "expected_address_version": entry.AddressVersion, "expected_contract_version": initial["contract_version"]}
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
	if list != 2 || get != 3 || put != 1 {
		t.Fatalf("list/get/put=%d/%d/%d", list, get, put)
	}
	if status == 200 {
		if _, err := call(owner, "PUT", body); err == nil {
			t.Fatal("stale version allowed")
		}
	}
	env.ship.isolatedWriteProof = nil
	old, err := call(owner, "GET", nil)
	if err != nil || old["writable"] != false {
		t.Fatalf("old bridge: %v", err)
	}
	if _, err := call(owner, "PUT", body); err == nil {
		t.Fatal("old bridge write allowed")
	}
	after, entries := shippingContractEvents(t, env, id)
	_, _, _, writes, _ := env.bridge.counts()
	if writes != 1 || len(shippingCatalogAdds(env)) != 1 || after != approvals || entries != rebates {
		t.Fatal("unexpected repeated side effects")
	}
}
