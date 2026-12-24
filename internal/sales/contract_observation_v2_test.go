package sales

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

type sevenCounts struct {
	add, patch, put, save, linked, approved, rebate int
}

func (counts sevenCounts) String() string {
	return fmt.Sprintf("%d%d%d%d%d%d%d", counts.add, counts.patch, counts.put, counts.save, counts.linked, counts.approved, counts.rebate)
}

func readSevenCounts(t *testing.T, env *shippingTestEnv, orderID string, patches int) sevenCounts {
	t.Helper()
	_, _, _, puts, saves := env.bridge.counts()
	approved, rebates := shippingContractEvents(t, env, orderID)
	var linked int
	if err := env.app.DB.QueryRow("SELECT COUNT(*) FROM contract_exports WHERE order_id=? AND zhibang_id IS NOT NULL", orderID).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	return sevenCounts{
		add:      len(shippingCatalogAdds(env)),
		patch:    patches,
		put:      puts,
		save:     saves,
		linked:   linked,
		approved: approved,
		rebate:   rebates,
	}
}

func newDefaultFailClosedEnv(t *testing.T, withBaseQuantity bool) *shippingTestEnv {
	t.Helper()
	env := newShippingTestEnv(t)
	delete(env.app.Settings, "SALES_CONTRACT_EXCLUSIVE_WINDOW")
	delete(env.app.Settings, "SALES_CONTRACT_UPSTREAM_UNIQUE_HTID")
	env.contract.exclusiveWindow = false
	env.contract.upstreamUniqueHTID = false
	env.contract.simulatedCapabilities = nil
	if !withBaseQuantity {
		delete(env.contract.fields, "base_quantity")
	}
	return env
}

func TestV2FirstPlanSaveFailurePersistsReadingAcrossRestartAndTakeover(t *testing.T) {
	t.Run("first_plan_save_restart_and_takeover", func(t *testing.T) {
		env := newShippingTestEnv(t)
		prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(shippingSelectionFixture(), "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(created["order"])["id"])
		if _, err = env.app.DB.Exec(`CREATE TRIGGER lose_first_plan BEFORE INSERT ON contract_detail_plans BEGIN SELECT RAISE(FAIL,'injected plan save failure'); END`); err != nil {
			t.Fatal(err)
		}
		reads, patches := 0, 0
		env.catalog.onPatch = func() { patches++ }
		env.catalog.detailOverride = func(detail Object) Object {
			reads++
			return detail
		}
		if _, err = shippingFinanceApprove(env, id); err == nil {
			t.Fatal("attempt 1 must fail when plan save trigger fires")
		}
		if got := readSevenCounts(t, env, id, patches).String(); got != "1000000" {
			t.Fatalf("attempt 1 counts=%s want 1000000", got)
		}
		if reads != 1 {
			t.Fatalf("attempt 1 detail reads=%d want 1", reads)
		}
		claim, err := readContractClaim(t.Context(), env.app.DB, id)
		if err != nil || claim == nil || claim.Observation != obsReading || claim.Stage != "possibly_sent" || claim.DetailPlanRev != 0 || claim.DetailAttempt != 0 {
			t.Fatalf("unexpected claim after first_plan_save: %+v err=%v", claim, err)
		}

		if _, err = env.app.DB.Exec(`DROP TRIGGER lose_first_plan`); err != nil {
			t.Fatal(err)
		}
		restarted := env.restart()
		restarted.catalog.detailOverride = func(detail Object) Object {
			reads++
			Objects(detail["contractlist"])[0][contractBusiness] = ""
			return detail
		}
		if _, err = shippingFinanceApprove(restarted, id); contractStatus(err) != 409 {
			t.Fatalf("attempt 2 after restart must stay blocked with 409, got %v", err)
		}
		if got := readSevenCounts(t, restarted, id, patches).String(); got != "1000000" {
			t.Fatalf("attempt 2 counts=%s want 1000000", got)
		}
		if reads != 1 {
			t.Fatalf("attempt 2 must not re-read or re-grant first read, reads=%d", reads)
		}

		if _, err = restarted.app.DB.Exec(`UPDATE contract_claims SET lease_token='taken-over', lease_generation=lease_generation+1, lease_until_ms=0, revision=revision+1 WHERE order_id=?`, id); err != nil {
			t.Fatal(err)
		}
		takenOver := restarted.restart()
		if _, err = shippingFinanceApprove(takenOver, id); contractStatus(err) != 409 {
			t.Fatalf("attempt 3 after lease takeover must stay blocked with 409, got %v", err)
		}
		if got := readSevenCounts(t, takenOver, id, patches).String(); got != "1000000" {
			t.Fatalf("attempt 3 counts=%s want 1000000", got)
		}
		if reads != 1 {
			t.Fatalf("attempt 3 after takeover must keep reads=1, got %d", reads)
		}
		claimAfter, err := readContractClaim(t.Context(), takenOver.app.DB, id)
		if err != nil || claimAfter == nil || claimAfter.Observation != obsReading || claimAfter.DetailPlanRev != 0 || claimAfter.DetailAttempt != 0 {
			t.Fatalf("reading block drifted after takeover: %+v err=%v", claimAfter, err)
		}
	})

	t.Run("first_read_manual_business_type_freezes_and_never_overwrites", func(t *testing.T) {
		env := newShippingTestEnv(t)
		prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(shippingSelectionFixture(), "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(created["order"])["id"])
		reads, patches := 0, 0
		env.catalog.onPatch = func() { patches++ }
		env.catalog.onAdd = func(Object) {
			Objects(env.catalog.contract["contractlist"])[0][contractBusiness] = "人工"
		}
		env.catalog.addOverride = func(_ Object, detail Object) (Object, error) {
			receipt := shippingContractClone(detail)
			delete(receipt, "contractlist")
			return Object{"Code": 200, "Data": receipt}, nil
		}
		env.catalog.detailOverride = func(detail Object) Object {
			reads++
			return detail
		}
		if _, err = shippingFinanceApprove(env, id); contractStatus(err) != 409 {
			t.Fatalf("manual 4102 at first read must freeze with 409, got %v", err)
		}
		if got := readSevenCounts(t, env, id, patches).String(); got != "1000000" {
			t.Fatalf("attempt 1 counts=%s want 1000000", got)
		}
		if reads != 1 {
			t.Fatalf("attempt 1 detail reads=%d want 1", reads)
		}
		if Objects(env.catalog.contract["contractlist"])[0][contractBusiness] != "人工" {
			t.Fatalf("manual 4102 overwritten: %+v", env.catalog.contract["contractlist"])
		}
		restarted := env.restart()
		if _, err = shippingFinanceApprove(restarted, id); contractStatus(err) != 409 {
			t.Fatalf("attempt 2 after restart must stay frozen 409, got %v", err)
		}
		if reads != 1 {
			t.Fatalf("attempt 2 must not re-read, reads=%d", reads)
		}
		if Objects(env.catalog.contract["contractlist"])[0][contractBusiness] != "人工" {
			t.Fatalf("manual 4102 overwritten after restart: %+v", env.catalog.contract["contractlist"])
		}
		if got := readSevenCounts(t, restarted, id, patches).String(); got != "1000000" {
			t.Fatalf("attempt 2 counts=%s want 1000000", got)
		}
	})

	t.Run("positive_control", func(t *testing.T) {
		env := newShippingTestEnv(t)
		prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(shippingSelectionFixture(), "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(created["order"])["id"])
		reads, patches := 0, 0
		env.catalog.onPatch = func() { patches++ }
		env.catalog.detailOverride = func(detail Object) Object {
			reads++
			return detail
		}
		if _, err = shippingFinanceApprove(env, id); err != nil {
			t.Fatalf("positive control failed: %v", err)
		}
		if got := readSevenCounts(t, env, id, patches).String(); got != "1111111" {
			t.Fatalf("positive control counts=%s want 1111111", got)
		}
		if reads != 5 {
			t.Fatalf("positive control detail reads=%d want 5", reads)
		}
	})
}

func TestV2DefaultFailClosedMatrixAndLegacy4637Split(t *testing.T) {
	for _, bad := range []string{"maybe", "yes", "2", "exclusive_ish"} {
		if _, err := contractConfigure(map[string]string{"SALES_CONTRACT_EXCLUSIVE_WINDOW": bad}, false); contractStatus(err) != 400 {
			t.Fatalf("invalid exclusive flag %q must return 400, got %v", bad, err)
		}
	}
	for _, bad := range []string{"maybe", "yes", "2"} {
		if _, err := contractConfigure(map[string]string{"SALES_CONTRACT_UPSTREAM_UNIQUE_HTID": bad}, false); contractStatus(err) != 400 {
			t.Fatalf("invalid unique flag %q must return 400, got %v", bad, err)
		}
	}
	nonExclusive, err := contractConfigure(map[string]string{"SALES_CONTRACT_EXCLUSIVE_WINDOW": "non_exclusive"}, false)
	if err != nil || nonExclusive.allowsDetailWrite() || nonExclusive.allowsShippingWrite() || nonExclusive.allowsUpstreamUniqueHTID() {
		t.Fatalf("non_exclusive must disable all dangerous writes: err=%v detail=%v ship=%v unique=%v", err, nonExclusive.allowsDetailWrite(), nonExclusive.allowsShippingWrite(), nonExclusive.allowsUpstreamUniqueHTID())
	}

	// Item 151 tightened capability rules: default configuration (no verified
	// request-to-creation receipt binding) must fail-closed BEFORE local direct
	// approval or remote add for every entry path, including ordinary orders.
	type matrixCase struct {
		name           string
		selection      *shippingSelection
		delivery       string
		split          bool
		unboundCode200 bool
	}
	cases := []matrixCase{
		{name: "pickup_default_fail_closed", selection: nil, delivery: "pickup"},
		{name: "delivery_blank_default_fail_closed", selection: nil, delivery: "delivery"},
		{name: "selected_shipping_default_fail_closed", selection: shippingSelectionFixture(), delivery: "delivery"},
		{name: "split_default_fail_closed", selection: nil, delivery: "delivery", split: true},
		{name: "pickup_code200_default_fail_closed_pre_add", selection: nil, delivery: "pickup", unboundCode200: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newDefaultFailClosedEnv(t, false)
			if tc.split {
				env.app.Policy = wiringSplitPolicy{}
			}
			patches := 0
			env.catalog.onPatch = func() { patches++ }
			if tc.unboundCode200 {
				env.catalog.addOverride = func(_ Object, _ Object) (Object, error) {
					return Object{"Code": 200}, nil
				}
			}
			input := shippingOrderInput(tc.selection, tc.delivery)
			prepared, err := env.preparedInput(shippingOwner(), input)
			if err != nil {
				t.Fatal(err)
			}
			created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
			if err != nil {
				t.Fatal(err)
			}
			id := Str(Obj(created["order"])["id"])
			_, err = shippingFinanceApprove(env, id)
			status, code := shippingAPIErrorStatus(err)
			if status != 409 || code != "attribution_unverifiable" {
				t.Fatalf("status=%d code=%q err=%v, want 409/attribution_unverifiable", status, code, err)
			}
			if tc.split && !strings.Contains(err.Error(), "拆分订单") {
				t.Fatalf("split preflight reason must mention split protection gap: %v", err)
			}
			if tc.selection != nil && !strings.Contains(err.Error(), "清除收货地址") {
				t.Fatalf("shipping preflight reason must mention clearing address retry: %v", err)
			}
			if len(env.catalog.added) != 0 {
				t.Fatalf("default fail-closed must not send add, got %d", len(env.catalog.added))
			}
			if got := readSevenCounts(t, env, id, patches).String(); got != "0000000" {
				t.Fatalf("counts=%s want 0000000", got)
			}
		})
	}

	t.Run("direct_create_pre_blocks_before_local_order", func(t *testing.T) {
		env := newDefaultFailClosedEnv(t, false)
		prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(shippingSelectionFixture(), "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = env.app.createOrder(t.Context(), shippingOwner(), prepared, true); err == nil {
			t.Fatal("direct create with selected shipping must be rejected under default fail-closed")
		} else if status, code := shippingAPIErrorStatus(err); status != 409 || code != "attribution_unverifiable" {
			t.Fatalf("got %d/%q err=%v", status, code, err)
		}
		var orderCount int
		if err = env.app.DB.QueryRow("SELECT COUNT(*) FROM orders").Scan(&orderCount); err != nil || orderCount != 0 {
			t.Fatalf("half-baked local order created: %d %v", orderCount, err)
		}
		if len(shippingCatalogAdds(env)) != 0 {
			t.Fatalf("unexpected upstream adds: %d", len(shippingCatalogAdds(env)))
		}
	})

	t.Run("legacy_4637_config_ignored_and_never_sent_positive_control", func(t *testing.T) {
		env := newShippingTestEnv(t)
		if !env.contract.legacy4637Ignored || env.contract.fields["base_quantity"] != nil {
			t.Fatalf("legacy 4637 must be ignored and removed from active mapping: ignored=%v fields=%v", env.contract.legacy4637Ignored, env.contract.fields)
		}
		patches := 0
		env.catalog.onPatch = func() { patches++ }
		prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(nil, "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(created["order"])["id"])
		if _, err = shippingFinanceApprove(env, id); err != nil {
			t.Fatalf("simulated ordinary positive control with legacy 4637 config failed: %v", err)
		}
		if got := readSevenCounts(t, env, id, patches).String(); got != "1100111" {
			t.Fatalf("counts=%s want 1100111", got)
		}
		if strings.Contains(fmt.Sprint(env.catalog.added), contractBase) {
			t.Fatalf("legacy 4637 must never be sent in add payload: %v", env.catalog.added)
		}
		for _, row := range Objects(env.catalog.contract["contractlist"]) {
			if _, exists := row[contractBase]; exists {
				t.Fatalf("legacy 4637 must never appear in patch/detail rows: %v", row)
			}
		}
	})
}

func TestV2Code200UnboundVsUpstreamUniqueHTID(t *testing.T) {
	t.Run("default_code200_no_data_read_only", func(t *testing.T) {
		env := newShippingTestEnv(t)
		patches := 0
		env.catalog.onPatch = func() { patches++ }
		env.catalog.addOverride = func(_ Object, _ Object) (Object, error) {
			return Object{"Code": 200}, nil
		}
		prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(nil, "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(created["order"])["id"])
		if _, err = shippingFinanceApprove(env, id); contractStatus(err) != 409 {
			t.Fatalf("attempt 1 must return 409 read-only, got %v", err)
		}
		claim, err := readContractClaim(t.Context(), env.app.DB, id)
		if err != nil || claim == nil || claim.AddEvidence != addEvidenceCode200Unbound || claim.ConflictReason != "unbound_receipt" || !claim.Sticky || claim.Stage != "conflict" || claim.ConfirmedOrd != "" {
			t.Fatalf("missing receipt data did not freeze the claim: %+v %v", claim, err)
		}
		restarted := env.restart()
		if _, err = shippingFinanceApprove(restarted, id); contractStatus(err) != 409 {
			t.Fatalf("attempt 2 after restart must remain 409 read-only, got %v", err)
		}
		if got := readSevenCounts(t, restarted, id, patches).String(); got != "1000000" {
			t.Fatalf("counts=%s want 1000000", got)
		}
	})

	t.Run("code200_no_data_list_mismatch_stays_unbound_readonly", func(t *testing.T) {
		env := newShippingTestEnv(t)
		patches := 0
		env.catalog.onPatch = func() { patches++ }
		env.catalog.addOverride = func(_ Object, _ Object) (Object, error) {
			env.catalog.contract["CompanyName"] = "其他客户"
			return Object{"Code": 200}, nil
		}
		prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(nil, "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(created["order"])["id"])
		if _, err = shippingFinanceApprove(env, id); contractStatus(err) != 409 {
			t.Fatalf("expected 409 read-only for unbound Code200, got %v", err)
		}
		claim, err := readContractClaim(t.Context(), env.app.DB, id)
		if err != nil || claim == nil || claim.AddEvidence != addEvidenceCode200Unbound || claim.ConflictReason != "unbound_receipt" || !claim.Sticky || claim.Stage != "conflict" || claim.ConfirmedOrd != "" {
			t.Fatalf("unbound receipt did not freeze the claim: %+v %v", claim, err)
		}
		if got := readSevenCounts(t, env, id, patches).String(); got != "1000000" {
			t.Fatalf("counts=%s want 1000000", got)
		}
		restarted := env.restart()
		if _, err = shippingFinanceApprove(restarted, id); contractStatus(err) != 409 {
			t.Fatalf("attempt 2 after restart must remain 409 read-only, got %v", err)
		}
		if got := readSevenCounts(t, restarted, id, patches).String(); got != "1000000" {
			t.Fatalf("attempt 2 counts=%s want 1000000", got)
		}
	})

	t.Run("explicit_unique_htid_mock_positive_control", func(t *testing.T) {
		env := newShippingTestEnv(t)
		env.app.Settings["SALES_CONTRACT_UPSTREAM_UNIQUE_HTID"] = "unique"
		env.contract.upstreamUniqueHTID = true
		env.catalog.enforceUnique = true
		patches := 0
		env.catalog.onPatch = func() { patches++ }
		env.catalog.addOverride = func(_ Object, _ Object) (Object, error) {
			return Object{"Code": 200}, nil
		}
		prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(nil, "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(created["order"])["id"])
		// Item 151: the unique switch, pre/post lookups, and duplicate rejection
		// alone are NOT creation attribution proof. A Code=200 receipt with no
		// Data/Ord stays unbound read-only even when the mock enforces uniqueness.
		if _, err = shippingFinanceApprove(env, id); contractStatus(err) != 409 {
			t.Fatalf("explicit unique HTId without receipt binding must stay read-only 409, got %v", err)
		}
		if got := readSevenCounts(t, env, id, patches).String(); got != "1000000" {
			t.Fatalf("counts=%s want 1000000", got)
		}
		dupDoc, dupErr := env.catalog.Bridge(t.Context(), "POST", contractAddPath, "token", Object{"HTId": env.catalog.contract["Htid"]})
		if dupErr != nil || Int(dupDoc["Code"]) != 4001 {
			t.Fatalf("mock must enforce unique HTId, got doc=%+v err=%v", dupDoc, dupErr)
		}
	})
}

func TestV2LostAddResponsesAndAcknowledgedUnreadRecovery(t *testing.T) {
	for _, fault := range []struct {
		name string
		err  error
		doc  Object
	}{
		{name: "add_502", err: Fail(502, "bad gateway")},
		{name: "add_504", err: Fail(504, "gateway timeout")},
		{name: "add_500_doc", doc: Object{"Code": 500, "Msg": "response lost"}},
		{name: "add_disconnect", err: errors.New("EOF")},
	} {
		t.Run(fault.name, func(t *testing.T) {
			env := newShippingTestEnv(t)
			patches := 0
			env.catalog.onPatch = func() { patches++ }
			env.catalog.addOverride = func(_ Object, _ Object) (Object, error) {
				if fault.err != nil {
					return nil, fault.err
				}
				return fault.doc, nil
			}
			prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(shippingSelectionFixture(), "delivery"))
			if err != nil {
				t.Fatal(err)
			}
			created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
			if err != nil {
				t.Fatal(err)
			}
			id := Str(Obj(created["order"])["id"])
			if _, err = shippingFinanceApprove(env, id); err == nil {
				t.Fatal("lost add response must fail")
			}
			if got := readSevenCounts(t, env, id, patches).String(); got != "1000000" {
				t.Fatalf("attempt 1 counts=%s want 1000000", got)
			}
			restarted := env.restart()
			if _, err = shippingFinanceApprove(restarted, id); contractStatus(err) != 409 {
				t.Fatalf("attempt 2 after restart must stay read-only 409, got %v", err)
			}
			if got := readSevenCounts(t, restarted, id, patches).String(); got != "1000000" {
				t.Fatalf("attempt 2 counts=%s want 1000000", got)
			}
		})
	}

	t.Run("pure_prepatch_read_timeout_recovers_without_resending_add_or_extra_shipping_put", func(t *testing.T) {
		env := newShippingTestEnv(t)
		wrapped := &postWriteFaultCatalog{shippingCatalogStub: env.catalog}
		wrapped.onDetail = func(readNum int, detail Object) (Object, error) {
			if readNum == 2 {
				return nil, Fail(504, "prepatch detail read timeout")
			}
			return detail, nil
		}
		env.app.Catalog = wrapped
		prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(shippingSelectionFixture(), "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(created["order"])["id"])
		if _, err = shippingFinanceApprove(env, id); contractStatus(err) != 504 {
			t.Fatalf("attempt 1 expected 504 on prepatch read timeout, got %v", err)
		}
		if got := readSevenCounts(t, env, id, wrapped.detailPosts).String(); got != "1000000" {
			t.Fatalf("attempt 1 counts=%s want 1000000", got)
		}
		claim, err := readContractClaim(t.Context(), env.app.DB, id)
		if err != nil || claim == nil || claim.Sticky || claim.Stage == "conflict" {
			t.Fatalf("pure read timeout must not freeze claim, got %+v %v", claim, err)
		}
		wrapped.onDetail = nil
		restarted := env.restart()
		restarted.app.Catalog = wrapped
		if _, err = shippingFinanceApprove(restarted, id); contractStatus(err) != 409 {
			t.Fatalf("takeover must not initiate a first write for missing logistics: %v", err)
		}
		if got := readSevenCounts(t, restarted, id, wrapped.detailPosts).String(); got != "1000000" {
			t.Fatalf("attempt 2 counts=%s want 1000000", got)
		}
		if adds := shippingCatalogAdds(restarted); len(adds) != 1 {
			t.Fatalf("attempt 2 must not resend add, got %d adds", len(adds))
		}
	})
}

type detailFaultCatalog struct {
	*shippingCatalogStub
	localPostRequests   int
	upstreamDetailSaves int
	losePostResponse    bool
	dropUpstreamSave    bool
	conditionalConflict bool
}

func (stub *detailFaultCatalog) ReadEnvelope(ctx context.Context, endpoint ContractEndpoint, request ContractEnvelopeRequest) (Wire, error) {
	return readStubEnvelope(ctx, endpoint, request, stub.shippingCatalogStub, stub.Bridge)
}

func (stub *detailFaultCatalog) Bridge(ctx context.Context, method, path, token string, body Object) (Object, error) {
	if method == "POST" && strings.HasPrefix(path, "/v1/contracts/") && strings.HasSuffix(path, "/detail-fields") {
		stub.localPostRequests++
		if stub.conditionalConflict {
			return nil, Fail(409, "concurrent edit detected")
		}
		if stub.dropUpstreamSave {
			return Object{"ok": true, "report": Object{"saved": true, "notes": []any{}}}, nil
		}
		doc, err := stub.shippingCatalogStub.Bridge(ctx, method, path, token, body)
		if err == nil {
			stub.upstreamDetailSaves++
		}
		if stub.losePostResponse {
			return nil, Fail(504, "gateway lost response after upstream save")
		}
		return doc, err
	}
	return stub.shippingCatalogStub.Bridge(ctx, method, path, token, body)
}

func TestV2GatewayInternalRetryAndSavedTrueMismatch(t *testing.T) {
	t.Run("gateway_lost_post_response_distinguishes_local_vs_upstream_saves", func(t *testing.T) {
		env := newShippingTestEnv(t)
		fault := &detailFaultCatalog{shippingCatalogStub: env.catalog, losePostResponse: true}
		env.app.Catalog = fault
		prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(nil, "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(created["order"])["id"])
		if _, err = shippingFinanceApprove(env, id); err == nil {
			t.Fatal("lost POST response must stop attempt 1")
		}
		if fault.localPostRequests != 1 || fault.upstreamDetailSaves != 1 {
			t.Fatalf("attempt 1 local=%d upstream=%d want 1/1", fault.localPostRequests, fault.upstreamDetailSaves)
		}
		if got := readSevenCounts(t, env, id, fault.localPostRequests).String(); got != "1100000" {
			t.Fatalf("attempt 1 counts=%s want 1100000", got)
		}
		restarted := env.restart()
		restarted.app.Catalog = fault
		fault.losePostResponse = false
		if _, err = shippingFinanceApprove(restarted, id); err != nil {
			t.Fatalf("attempt 2 read-only verify failed: %v", err)
		}
		if fault.localPostRequests != 1 || fault.upstreamDetailSaves != 1 {
			t.Fatalf("attempt 2 must not resend POST: local=%d upstream=%d", fault.localPostRequests, fault.upstreamDetailSaves)
		}
		if got := readSevenCounts(t, restarted, id, fault.localPostRequests).String(); got != "1100111" {
			t.Fatalf("attempt 2 counts=%s want 1100111", got)
		}
	})

	t.Run("saved_true_but_final_verify_mismatch", func(t *testing.T) {
		env := newShippingTestEnv(t)
		env.app.Policy = wiringSplitPolicy{}
		fault := &detailFaultCatalog{shippingCatalogStub: env.catalog, dropUpstreamSave: true}
		env.app.Catalog = fault
		prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(nil, "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(created["order"])["id"])
		if _, err = shippingFinanceApprove(env, id); contractStatus(err) != 409 {
			t.Fatalf("saved=true with missing required split columns on readback must freeze with 409, got %v", err)
		}
		if fault.localPostRequests != 1 || fault.upstreamDetailSaves != 0 {
			t.Fatalf("attempt 1 local=%d upstream=%d want 1/0", fault.localPostRequests, fault.upstreamDetailSaves)
		}
		if got := readSevenCounts(t, env, id, fault.localPostRequests).String(); got != "1100000" {
			t.Fatalf("attempt 1 counts=%s want 1100000", got)
		}
		restarted := env.restart()
		restarted.app.Policy = wiringSplitPolicy{}
		restarted.app.Catalog = fault
		if _, err = shippingFinanceApprove(restarted, id); contractStatus(err) != 409 {
			t.Fatalf("attempt 2 with still-missing required split columns must stay blocked, got %v", err)
		}
		if fault.localPostRequests != 1 || fault.upstreamDetailSaves != 0 {
			t.Fatalf("attempt 2 must not resend: local=%d upstream=%d", fault.localPostRequests, fault.upstreamDetailSaves)
		}
		if got := readSevenCounts(t, restarted, id, fault.localPostRequests).String(); got != "1100000" {
			t.Fatalf("attempt 2 counts=%s want 1100000", got)
		}
		for _, row := range Objects(env.catalog.contract["contractlist"]) {
			row[contractBusiness] = "正常"
			row[contractDiscount] = "买赠拆分"
		}
		restarted2 := restarted.restart()
		restarted2.app.Policy = wiringSplitPolicy{}
		restarted2.app.Catalog = fault
		if _, err = shippingFinanceApprove(restarted2, id); contractStatus(err) != 409 {
			t.Fatalf("attempt 3 after manual fill must remain frozen 409, got %v", err)
		}
		if fault.localPostRequests != 1 || fault.upstreamDetailSaves != 0 {
			t.Fatalf("attempt 3 must not resend: local=%d upstream=%d", fault.localPostRequests, fault.upstreamDetailSaves)
		}
		if got := readSevenCounts(t, restarted2, id, fault.localPostRequests).String(); got != "1100000" {
			t.Fatalf("attempt 3 counts=%s want 1100000", got)
		}
	})

	t.Run("conditional_detail_write_rejects_concurrent_edit", func(t *testing.T) {
		env := newShippingTestEnv(t)
		env.contract.conditionalDetailWrite = true
		fault := &detailFaultCatalog{shippingCatalogStub: env.catalog, conditionalConflict: true}
		env.app.Catalog = fault
		prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(nil, "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(created["order"])["id"])
		env.catalog.onAdd = func(Object) {
			Objects(env.catalog.contract["contractlist"])[0][contractBusiness] = ""
		}
		reads := 0
		env.catalog.detailOverride = func(detail Object) Object {
			reads++
			if reads == 2 {
				Objects(env.catalog.contract["contractlist"])[0][contractBusiness] = "并发人工"
			}
			return detail
		}
		if _, err = shippingFinanceApprove(env, id); contractStatus(err) != 409 {
			t.Fatalf("conditional write 409 must reject overwrite, got %v", err)
		}
		if Objects(env.catalog.contract["contractlist"])[0][contractBusiness] != "并发人工" {
			t.Fatalf("concurrent manual value overwritten: %+v", env.catalog.contract["contractlist"])
		}
		if got := readSevenCounts(t, env, id, fault.localPostRequests).String(); got != "1100000" {
			t.Fatalf("counts=%s want 1100000", got)
		}
	})
}

func TestV2CumulativeFaultBreakpoints(t *testing.T) {
	t.Run("claim_add_tx_fail_before_send_recovers_cleanly", func(t *testing.T) {
		env := newShippingTestEnv(t)
		patches := 0
		env.catalog.onPatch = func() { patches++ }
		prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(shippingSelectionFixture(), "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(created["order"])["id"])
		if _, err = env.app.DB.Exec(`CREATE TRIGGER fail_claim_add BEFORE UPDATE ON contract_claims WHEN NEW.send_attempt=1 BEGIN SELECT RAISE(ABORT,'claimAdd abort'); END`); err != nil {
			t.Fatal(err)
		}
		if _, err = shippingFinanceApprove(env, id); err == nil {
			t.Fatal("claimAdd failure must return error")
		}
		if got := readSevenCounts(t, env, id, patches).String(); got != "0000000" {
			t.Fatalf("attempt 1 counts=%s want 0000000", got)
		}
		if _, err = env.app.DB.Exec(`DROP TRIGGER fail_claim_add`); err != nil {
			t.Fatal(err)
		}
		restarted := env.restart()
		if _, err = shippingFinanceApprove(restarted, id); contractStatus(err) != 409 {
			t.Fatalf("unsent revision cannot be reused, got %v", err)
		}
		if _, err = restarted.app.transition(t.Context(), shippingFinance(), id, "return"); err != nil {
			t.Fatal(err)
		}
		if got := readSevenCounts(t, restarted, id, patches).String(); got != "0000000" {
			t.Fatalf("return after failed consume counts=%s want 0000000", got)
		}
	})

	t.Run("plan_committed_crash_then_retry_attaches_once", func(t *testing.T) {
		env := newShippingTestEnv(t)
		// The takeover may attach only when required formula values are already present.
		env.catalog.onAdd = func(Object) {
			row := Objects(env.catalog.contract["contractlist"])[0]
			row["DUP"], row["DT"], row["sysIcusIInheritIdIidI4103"] = "10.000000", "30.00", "30.00"
		}
		patches := 0
		env.catalog.onPatch = func() { patches++ }
		prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(nil, "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(created["order"])["id"])
		if _, err = env.app.DB.Exec(`CREATE TRIGGER fail_detail_send BEFORE UPDATE ON contract_claims WHEN NEW.detail_attempt=1 BEGIN SELECT RAISE(ABORT,'send claim abort'); END`); err != nil {
			t.Fatal(err)
		}
		if _, err = shippingFinanceApprove(env, id); err == nil {
			t.Fatal("send claim abort must fail")
		}
		if got := readSevenCounts(t, env, id, patches).String(); got != "1000000" {
			t.Fatalf("attempt 1 counts=%s want 1000000", got)
		}
		if _, err = env.app.DB.Exec(`DROP TRIGGER fail_detail_send`); err != nil {
			t.Fatal(err)
		}
		restarted := env.restart()
		if _, err = shippingFinanceApprove(restarted, id); err != nil {
			t.Fatalf("attempt 2 after pre-send abort must recover and attach once, got %v", err)
		}
		if got := readSevenCounts(t, restarted, id, patches).String(); got != "1000111" {
			t.Fatalf("attempt 2 counts=%s want 1000111", got)
		}
		if adds := shippingCatalogAdds(restarted); len(adds) != 1 {
			t.Fatalf("attempt 2 must not resend add: %d", len(adds))
		}
		if patches != 0 {
			t.Fatalf("takeover cannot acquire first POST permission, got %d", patches)
		}
	})

	t.Run("post_shipping_detail_read_conflict_blocks_attach", func(t *testing.T) {
		env := newShippingTestEnv(t)
		patches := 0
		env.catalog.onPatch = func() { patches++ }
		prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(shippingSelectionFixture(), "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(created["order"])["id"])
		reads := 0
		env.catalog.detailOverride = func(detail Object) Object {
			reads++
			if reads == 5 {
				detail["Money1"] = "999.00"
			}
			return detail
		}
		if _, err = shippingFinanceApprove(env, id); contractStatus(err) != 409 {
			t.Fatalf("post-shipping drift must freeze, got %v", err)
		}
		if got := readSevenCounts(t, env, id, patches).String(); got != "1111000" {
			t.Fatalf("attempt 1 counts=%s want 1111000", got)
		}
		restarted := env.restart()
		restarted.catalog.detailOverride = nil
		if _, err = shippingFinanceApprove(restarted, id); contractStatus(err) != 409 {
			t.Fatalf("attempt 2 must remain frozen, got %v", err)
		}
		if got := readSevenCounts(t, restarted, id, patches).String(); got != "1111000" {
			t.Fatalf("attempt 2 counts=%s want 1111000", got)
		}
	})

	t.Run("attach_rebate_mismatch_refused_not_masked_by_ignore", func(t *testing.T) {
		env := newShippingTestEnv(t)
		patches := 0
		env.catalog.onPatch = func() { patches++ }
		prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(nil, "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(created["order"])["id"])
		if _, err = env.app.DB.Exec(`INSERT INTO rebate_entries(order_id,month,amount_cents,reason) VALUES(?,'2026-12',99999,'篡改返利')`, id); err != nil {
			t.Fatal(err)
		}
		if _, err = shippingFinanceApprove(env, id); contractStatus(err) != 409 {
			t.Fatalf("mismatched pre-existing rebate must refuse attach with 409, got %v", err)
		}
		var linked, approved int
		_ = env.app.DB.QueryRow("SELECT COUNT(*) FROM contract_exports WHERE order_id=? AND zhibang_id IS NOT NULL", id).Scan(&linked)
		_ = env.app.DB.QueryRow("SELECT COUNT(*) FROM order_events WHERE order_id=? AND action='approved'", id).Scan(&approved)
		if linked != 0 || approved != 0 {
			t.Fatalf("mismatched rebate must roll back attach: linked=%d approved=%d", linked, approved)
		}
	})

	t.Run("direct_create_preapproved_failure_zero_event_and_rebate_delta", func(t *testing.T) {
		env := newShippingTestEnv(t)
		patches := 0
		env.catalog.onPatch = func() { patches++ }
		env.catalog.addOverride = func(_ Object, _ Object) (Object, error) {
			return nil, Fail(504, "direct add timeout")
		}
		prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(nil, "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = env.app.createOrder(t.Context(), shippingOwner(), prepared, true); err == nil {
			t.Fatal("direct create add timeout must fail")
		}
		id := prepared.RequestID
		approved1, rebates1 := shippingContractEvents(t, env, id)
		if approved1 != 0 || rebates1 != 0 {
			t.Fatalf("direct create add timeout must not pre-approve or write rebate: got %d/%d", approved1, rebates1)
		}
		restarted := env.restart()
		if _, err = restarted.app.createOrder(t.Context(), shippingOwner(), prepared, true); contractStatus(err) != 409 {
			t.Fatalf("direct replay after lost add must stay 409 read-only, got %v", err)
		}
		approved2, rebates2 := shippingContractEvents(t, restarted, id)
		if approved2 != 0 || rebates2 != 0 {
			t.Fatalf("direct replay must keep events=0 rebates=0, got %d/%d", approved2, rebates2)
		}
	})

	t.Run("legacy_claim_and_attached_order_strictly_readonly", func(t *testing.T) {
		env := newShippingTestEnv(t)
		patches := 0
		env.catalog.onPatch = func() { patches++ }
		prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(nil, "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(created["order"])["id"])
		order, _ := ReadOrder(t.Context(), env.app.DB, id, shippingFinance())
		payload, _ := env.contract.payload(t.Context(), order)
		if _, err = env.app.DB.Exec(`INSERT INTO contract_exports(order_id,external_number,submitted_payload) VALUES(?,?,?)`, id, order["number"], jsonText(payload)); err != nil {
			t.Fatal(err)
		}
		env.catalog.contract = contractSyntheticDetail(payload)
		env.catalog.contract["Ord"] = "48"
		if _, err = shippingFinanceApprove(env, id); contractStatus(err) != 409 {
			t.Fatalf("legacy claim must stay read-only 409, got %v", err)
		}
		if got := readSevenCounts(t, env, id, patches).String(); got != "0000000" {
			t.Fatalf("legacy claim counts=%s want 0000000", got)
		}
		claim, _ := readContractClaim(t.Context(), env.app.DB, id)
		if claim != nil {
			t.Fatalf("legacy contract_exports without observation proof must stay read-only without creating a V2 claim, got %+v", claim)
		}
		if !strings.Contains(fmt.Sprint(err), "历史执行痕迹") {
			t.Fatalf("legacy contract_exports must report historical evidence refusal, got %v", err)
		}
	})
}

func TestV2MigrationSequentialUpgradeAndLegacyClaims(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upgrade_v2.sqlite")
	rawDB, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	if err = migrate(rawDB, 27); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if _, err = rawDB.Exec(`INSERT INTO orders(id,number,customer_id,state,created_at,return_revision,snapshot,total_cents,remark,request_body) VALUES('legacy-1','SO-LEGACY-1',7,'pending','2026-12-15T00:00:00+08:00',0,'{}',1000,'','{}')`); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if _, err = rawDB.Exec(`INSERT INTO contract_claims(order_id,return_revision,instance,contract_number,customer_id,zhibang_customer_id,payload_digest,mapping_version,stage,send_attempt,detail_attempt,detail_plan_revision,detail_status,created_at,updated_at) VALUES('legacy-1',0,'inst','SO-LEGACY-1',7,'7','dig','map','possibly_sent',1,0,0,'pending','2026-12-15T00:00:00+08:00','2026-12-15T00:00:00+08:00')`); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	rawDB.Close()

	for range 2 {
		db, err := OpenDB(path)
		if err != nil {
			t.Fatal(err)
		}
		claim, err := readContractClaim(t.Context(), db, "legacy-1")
		if err != nil || claim == nil {
			db.Close()
			t.Fatalf("failed reading upgraded legacy claim: %+v %v", claim, err)
		}
		if claim.ProtocolVersion != claimProtocolLegacy || claim.AddEvidence != addEvidenceUnknown || claim.Observation != obsLegacy {
			db.Close()
			t.Fatalf("legacy claim must keep protocol=0/unknown/legacy, got %+v", claim)
		}
		db.Close()
	}
}

type postWriteFaultCatalog struct {
	*shippingCatalogStub
	detailReads int
	detailPosts int
	onDetail    func(readNum int, detail Object) (Object, error)
	onPost      func(postNum int, path string, body Object) (Object, error, bool)
}

func (catalog *postWriteFaultCatalog) ReadEnvelope(ctx context.Context, endpoint ContractEndpoint, request ContractEnvelopeRequest) (Wire, error) {
	return readStubEnvelope(ctx, endpoint, request, catalog.shippingCatalogStub, catalog.Bridge)
}

func (catalog *postWriteFaultCatalog) Bridge(ctx context.Context, method, path, token string, body Object) (Object, error) {
	if method == "POST" && path == contractDetailPath {
		catalog.detailReads++
		readNum := catalog.detailReads
		if catalog.onDetail != nil {
			doc, err := catalog.shippingCatalogStub.Bridge(ctx, method, path, token, body)
			if err != nil {
				return nil, err
			}
			next, hookErr := catalog.onDetail(readNum, Obj(doc["Data"]))
			if hookErr != nil {
				return nil, hookErr
			}
			doc["Data"] = next
			return doc, nil
		}
	}
	if method == "POST" && strings.HasPrefix(path, "/v1/contracts/") && strings.HasSuffix(path, "/detail-fields") {
		catalog.detailPosts++
		if catalog.onPost != nil {
			if doc, err, handled := catalog.onPost(catalog.detailPosts, path, body); handled {
				return doc, err
			}
		}
	}
	return catalog.shippingCatalogStub.Bridge(ctx, method, path, token, body)
}

func TestV2PostWriteReadbackConflictVsPureTransportRestart(t *testing.T) {
	conflictCases := []struct {
		name   string
		mutate func(row Object)
	}{
		{
			name:   "unit_name_empty_post_write_stays_frozen_after_restart",
			mutate: func(row Object) { row["UnitName"] = "" },
		},
		{
			name:   "num1_drift_post_write_stays_frozen_after_restart",
			mutate: func(row Object) { row["num1"] = json.Number("99") },
		},
		{
			name:   "row_id_drift_post_write_stays_frozen_after_restart",
			mutate: func(row Object) { row["Id"] = json.Number("99") },
		},
	}
	for _, tc := range conflictCases {
		t.Run(tc.name, func(t *testing.T) {
			env := newShippingTestEnv(t)
			wrapped := &postWriteFaultCatalog{shippingCatalogStub: env.catalog}
			wrapped.onDetail = func(readNum int, detail Object) (Object, error) {
				if readNum == 3 {
					for _, row := range Objects(detail["contractlist"]) {
						tc.mutate(row)
					}
				}
				return detail, nil
			}
			env.app.Catalog = wrapped
			prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(nil, "delivery"))
			if err != nil {
				t.Fatal(err)
			}
			created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
			if err != nil {
				t.Fatal(err)
			}
			id := Str(Obj(created["order"])["id"])
			if _, err = shippingFinanceApprove(env, id); contractStatus(err) != 409 {
				t.Fatalf("round1 post-write conflict must return 409, got %v", err)
			}
			if got := readSevenCounts(t, env, id, wrapped.detailPosts).String(); got != "1100000" {
				t.Fatalf("round1 counts=%s want 1100000", got)
			}
			if wrapped.detailReads != 3 || wrapped.detailPosts != 1 {
				t.Fatalf("round1 expected detailReads=3 detailPosts=1, got reads=%d posts=%d", wrapped.detailReads, wrapped.detailPosts)
			}
			claim, err := readContractClaim(t.Context(), env.app.DB, id)
			if err != nil || claim == nil || claim.Stage != "conflict" || !claim.Sticky {
				t.Fatalf("expected sticky conflict after post-write drift, got %+v %v", claim, err)
			}

			wrapped.onDetail = nil
			restarted := env.restart()
			restarted.app.Catalog = wrapped
			readsBefore := wrapped.detailReads
			postsBefore := wrapped.detailPosts
			addsBefore := len(shippingCatalogAdds(restarted))

			if _, err = shippingFinanceApprove(restarted, id); contractStatus(err) != 409 {
				t.Fatalf("round2 after restart must stay 409 frozen, got %v", err)
			}
			if got := readSevenCounts(t, restarted, id, wrapped.detailPosts).String(); got != "1100000" {
				t.Fatalf("round2 counts=%s want 1100000 (zero delta)", got)
			}
			if len(shippingCatalogAdds(restarted)) != addsBefore || wrapped.detailReads != readsBefore || wrapped.detailPosts != postsBefore {
				t.Fatalf("round2 must have zero remote calls after sticky freeze: add=%d->%d reads=%d->%d posts=%d->%d",
					addsBefore, len(shippingCatalogAdds(restarted)), readsBefore, wrapped.detailReads, postsBefore, wrapped.detailPosts)
			}
			orderAfter, err := ReadOrder(t.Context(), restarted.app.DB, id, shippingFinance())
			if err != nil || orderAfter["state"] != "pending" || orderAfter["zhibang_id"] != nil {
				t.Fatalf("order must remain pending and unlinked after restart, got %+v %v", orderAfter, err)
			}
		})
	}

	t.Run("pure_transport_post_write_timeout_recovers_readonly_without_resend", func(t *testing.T) {
		env := newShippingTestEnv(t)
		wrapped := &postWriteFaultCatalog{shippingCatalogStub: env.catalog}
		wrapped.onDetail = func(readNum int, detail Object) (Object, error) {
			if readNum == 3 {
				return nil, Fail(504, "post-write detail read timeout")
			}
			return detail, nil
		}
		env.app.Catalog = wrapped
		prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(nil, "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(created["order"])["id"])
		if _, err = shippingFinanceApprove(env, id); contractStatus(err) != 504 {
			t.Fatalf("round1 post-write pure transport timeout must return 504, got %v", err)
		}
		if got := readSevenCounts(t, env, id, wrapped.detailPosts).String(); got != "1100000" {
			t.Fatalf("round1 counts=%s want 1100000", got)
		}
		claim, err := readContractClaim(t.Context(), env.app.DB, id)
		if err != nil || claim == nil || claim.Stage != "confirmed" || claim.Sticky || claim.Observation != obsPlanned || claim.DetailAttempt != 1 || claim.InflightPhase != "" {
			t.Fatalf("pure transport timeout must keep intact confirmed/planned claim without sticky conflict, got %+v %v", claim, err)
		}

		wrapped.onDetail = nil
		restarted := env.restart()
		restarted.app.Catalog = wrapped
		postsBefore := wrapped.detailPosts
		addsBefore := len(shippingCatalogAdds(restarted))

		if _, err = shippingFinanceApprove(restarted, id); err != nil {
			t.Fatalf("round2 read-only recovery after contradiction-free pure transport failure failed: %v", err)
		}
		if got := readSevenCounts(t, restarted, id, wrapped.detailPosts).String(); got != "1100111" {
			t.Fatalf("round2 counts=%s want 1100111", got)
		}
		if len(shippingCatalogAdds(restarted)) != addsBefore || wrapped.detailPosts != postsBefore {
			t.Fatalf("round2 must NEVER resend add or detail POST: add=%d->%d posts=%d->%d",
				addsBefore, len(shippingCatalogAdds(restarted)), postsBefore, wrapped.detailPosts)
		}
	})

	t.Run("pure_transport_detail_post_timeout_recovers_readonly_without_resend", func(t *testing.T) {
		env := newShippingTestEnv(t)
		wrapped := &postWriteFaultCatalog{shippingCatalogStub: env.catalog}
		wrapped.onPost = func(postNum int, path string, body Object) (Object, error, bool) {
			if postNum == 1 {
				if _, err := catalogApplyShippingPatch(wrapped.shippingCatalogStub, path, body); err != nil {
					return nil, err, true
				}
				return nil, Fail(504, "detail POST gateway timeout"), true
			}
			return nil, nil, false
		}
		env.app.Catalog = wrapped
		prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(nil, "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(created["order"])["id"])
		if _, err = shippingFinanceApprove(env, id); err == nil {
			t.Fatal("round1 critical detail POST 504 must fail")
		}
		if got := readSevenCounts(t, env, id, wrapped.detailPosts).String(); got != "1100000" {
			t.Fatalf("round1 counts=%s want 1100000", got)
		}
		claim, err := readContractClaim(t.Context(), env.app.DB, id)
		if err != nil || claim == nil || claim.Stage != "confirmed" || claim.Sticky || claim.Observation != obsPlanned || claim.DetailAttempt != 1 || claim.InflightPhase != "" {
			t.Fatalf("pure POST timeout must keep confirmed/planned detail_attempt=1 without sticky conflict, got %+v %v", claim, err)
		}

		wrapped.onPost = nil
		restarted := env.restart()
		restarted.app.Catalog = wrapped
		postsBefore := wrapped.detailPosts
		if _, err = shippingFinanceApprove(restarted, id); err != nil {
			t.Fatalf("round2 read-only recovery after pure POST timeout failed: %v", err)
		}
		if got := readSevenCounts(t, restarted, id, wrapped.detailPosts).String(); got != "1100111" {
			t.Fatalf("round2 counts=%s want 1100111", got)
		}
		if wrapped.detailPosts != postsBefore {
			t.Fatalf("round2 must NEVER resend detail POST: posts=%d->%d", postsBefore, wrapped.detailPosts)
		}
	})
}

func catalogApplyShippingPatch(stub *shippingCatalogStub, path string, body Object) (Object, error) {
	return stub.Bridge(context.Background(), "POST", path, "", body)
}

func TestV2UnpersistedSaveManualClearSecondReadAndAttachEvidence(t *testing.T) {
	t.Run("saved_true_not_persisted_with_post_write_conflict_no_resend_no_unfreeze", func(t *testing.T) {
		env := newShippingTestEnv(t)
		wrapped := &postWriteFaultCatalog{shippingCatalogStub: env.catalog}
		wrapped.onPost = func(postNum int, _ string, _ Object) (Object, error, bool) {
			if postNum == 1 {
				// Simulate Bridge returning saved=true while remote 4102 remains blank.
				return Object{"ok": true, "report": Object{"saved": true, "notes": []any{}}}, nil, true
			}
			return nil, nil, false
		}
		wrapped.onDetail = func(readNum int, detail Object) (Object, error) {
			if readNum == 3 {
				for _, row := range Objects(detail["contractlist"]) {
					row["UnitName"] = ""
				}
			}
			return detail, nil
		}
		env.app.Catalog = wrapped
		prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(shippingSelectionFixture(), "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(created["order"])["id"])
		if _, err = shippingFinanceApprove(env, id); contractStatus(err) != 409 {
			t.Fatalf("round1 saved=true unpersisted + post-write conflict must return 409, got %v", err)
		}
		if got := readSevenCounts(t, env, id, wrapped.detailPosts).String(); got != "1100000" {
			t.Fatalf("round1 counts=%s want 1100000", got)
		}

		wrapped.onDetail = nil
		wrapped.onPost = nil
		restarted := env.restart()
		restarted.app.Catalog = wrapped
		readsBefore, postsBefore := wrapped.detailReads, wrapped.detailPosts
		if _, err = shippingFinanceApprove(restarted, id); contractStatus(err) != 409 {
			t.Fatalf("round2 after restart must remain frozen 409, got %v", err)
		}
		if got := readSevenCounts(t, restarted, id, wrapped.detailPosts).String(); got != "1100000" {
			t.Fatalf("round2 counts=%s want 1100000", got)
		}
		if wrapped.detailReads != readsBefore || wrapped.detailPosts != postsBefore {
			t.Fatalf("round2 must not re-read or resend POST: reads=%d->%d posts=%d->%d",
				readsBefore, wrapped.detailReads, postsBefore, wrapped.detailPosts)
		}
	})

	t.Run("saved_true_not_persisted_and_manual_clear_never_resend_after_restart", func(t *testing.T) {
		for _, mode := range []string{"saved_true_not_persisted", "filled_then_manual_cleared", "unmapped_optional"} {
			t.Run(mode, func(t *testing.T) {
				env := newShippingTestEnv(t)
				wrapped := &postWriteFaultCatalog{shippingCatalogStub: env.catalog}
				if mode == "saved_true_not_persisted" {
					wrapped.onPost = func(postNum int, _ string, _ Object) (Object, error, bool) {
						if postNum == 1 {
							return Object{"ok": true, "report": Object{"saved": true, "notes": []any{}}}, nil, true
						}
						return nil, nil, false
					}
				} else if mode == "unmapped_optional" {
					wrapped.onDetail = func(_ int, detail Object) (Object, error) {
						for _, row := range Objects(detail["contractlist"]) {
							delete(row, contractBusiness)
						}
						return detail, nil
					}
				} else {
					// The first post-write read (read 3) confirms 4102; the final read
					// (read 4) observes that an operator subsequently cleared it.
					wrapped.onDetail = func(readNum int, detail Object) (Object, error) {
						if readNum == 4 {
							for _, row := range Objects(detail["contractlist"]) {
								row[contractBusiness] = ""
							}
						}
						return detail, nil
					}
				}
				env.app.Catalog = wrapped
				prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(nil, "delivery"))
				if err != nil {
					t.Fatal(err)
				}
				created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
				if err != nil {
					t.Fatal(err)
				}
				id := Str(Obj(created["order"])["id"])
				if mode == "unmapped_optional" {
					// Ordinary optional field never confirmed: attach is allowed and
					// must explicitly list the unwritten item; an already-attached
					// replay must not resend any write.
					view, approveErr := shippingFinanceApprove(env, id)
					if approveErr != nil {
						t.Fatalf("unsent optional field must attach with explicit unwritten list, got %v", approveErr)
					}
					if got := readSevenCounts(t, env, id, wrapped.detailPosts).String(); got != "1100111" {
						t.Fatalf("round1 counts=%s want 1100111", got)
					}
					items := Objects(view["unwritten_items"])
					found := false
					for _, item := range items {
						if Str(item["field_key"]) == contractBusiness && Str(item["category"]) == "business_type" {
							found = true
						}
					}
					if !found {
						t.Fatalf("ordinary optional unpersisted save must list unwritten 4102: %+v", items)
					}
					wrapped.onPost = nil
					restarted := env.restart()
					restarted.app.Catalog = wrapped
					postsBefore := wrapped.detailPosts
					replay, replayErr := shippingFinanceApprove(restarted, id)
					if replayErr != nil {
						t.Fatalf("already-attached replay failed: %v", replayErr)
					}
					if got := readSevenCounts(t, restarted, id, wrapped.detailPosts).String(); got != "1100111" {
						t.Fatalf("round2 counts=%s want 1100111", got)
					}
					if wrapped.detailPosts != postsBefore {
						t.Fatalf("round2 must NEVER resend detail POST: posts=%d->%d", postsBefore, wrapped.detailPosts)
					}
					if Obj(replay["order"])["state"] != "approved" {
						t.Fatalf("replayed attached order must stay approved: %+v", replay)
					}
					replayItems := Objects(replay["unwritten_items"])
					replayFound := false
					for _, item := range replayItems {
						if Str(item["field_key"]) == contractBusiness && Str(item["category"]) == "business_type" {
							replayFound = true
						}
					}
					if !replayFound {
						t.Fatalf("already-attached replay must restore persisted unwritten 4102 item: %+v", replayItems)
					}
					return
				}
				if _, err = shippingFinanceApprove(env, id); contractStatus(err) != 409 {
					t.Fatalf("round1 confirmed-then-cleared 4102 must freeze 409, got %v", err)
				}
				if got := readSevenCounts(t, env, id, wrapped.detailPosts).String(); got != "1100000" {
					t.Fatalf("round1 counts=%s want 1100000", got)
				}

				wrapped.onPost = nil
				restarted := env.restart()
				restarted.app.Catalog = wrapped
				postsBefore := wrapped.detailPosts
				if _, err = shippingFinanceApprove(restarted, id); contractStatus(err) != 409 {
					t.Fatalf("round2 after confirmed clear must stay frozen 409, got %v", err)
				}
				if got := readSevenCounts(t, restarted, id, wrapped.detailPosts).String(); got != "1100000" {
					t.Fatalf("round2 counts=%s want 1100000", got)
				}
				if wrapped.detailPosts != postsBefore {
					t.Fatalf("round2 must NEVER resend detail POST: posts=%d->%d", postsBefore, wrapped.detailPosts)
				}
			})
		}
	})

	t.Run("second_read_conflict_stays_frozen_after_restart_no_send_no_unfreeze", func(t *testing.T) {
		env := newShippingTestEnv(t)
		wrapped := &postWriteFaultCatalog{shippingCatalogStub: env.catalog}
		wrapped.onDetail = func(readNum int, detail Object) (Object, error) {
			if readNum == 2 {
				for _, row := range Objects(detail["contractlist"]) {
					row["UnitName"] = ""
				}
			}
			return detail, nil
		}
		env.app.Catalog = wrapped
		prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(shippingSelectionFixture(), "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
		if err != nil {
			t.Fatal(err)
		}
		id := Str(Obj(created["order"])["id"])
		if _, err = shippingFinanceApprove(env, id); contractStatus(err) != 409 {
			t.Fatalf("round1 second-read conflict must return 409, got %v", err)
		}
		if got := readSevenCounts(t, env, id, wrapped.detailPosts).String(); got != "1000000" {
			t.Fatalf("round1 counts=%s want 1000000", got)
		}
		if wrapped.detailReads != 2 || wrapped.detailPosts != 0 {
			t.Fatalf("round1 expected detailReads=2 detailPosts=0, got reads=%d posts=%d", wrapped.detailReads, wrapped.detailPosts)
		}

		wrapped.onDetail = nil
		restarted := env.restart()
		restarted.app.Catalog = wrapped
		readsBefore, postsBefore := wrapped.detailReads, wrapped.detailPosts
		if _, err = shippingFinanceApprove(restarted, id); contractStatus(err) != 409 {
			t.Fatalf("round2 after restart must stay 409 frozen, got %v", err)
		}
		if got := readSevenCounts(t, restarted, id, wrapped.detailPosts).String(); got != "1000000" {
			t.Fatalf("round2 counts=%s want 1000000", got)
		}
		if wrapped.detailReads != readsBefore || wrapped.detailPosts != postsBefore {
			t.Fatalf("round2 must not unfreeze or resend: reads=%d->%d posts=%d->%d",
				readsBefore, wrapped.detailReads, postsBefore, wrapped.detailPosts)
		}
	})

	t.Run("attach_tx_enforces_final_evidence_digest_and_plan_integrity", func(t *testing.T) {
		env := newShippingTestEnv(t)
		id := shippingCreateOrder(t, env, false, "delivery")
		order, err := ReadOrder(t.Context(), env.app.DB, id, shippingFinance())
		if err != nil {
			t.Fatal(err)
		}
		rebate := contractRebate(Obj(order["snapshot"]))
		ctx, intent, rev := approvalClaimFixture(t, env, id)
		boundary, err := env.contract.BeginContractClaimFromIntent(ctx, shippingFinance(), intent, &rev)
		if err != nil {
			t.Fatal(err)
		}
		// AttachVerified MUST reject missing final evidence digest / mismatched digest / forged binding.
		for _, tc := range []struct {
			name       string
			wantStatus int
			req        AttachVerifiedRequest
		}{
			{
				name:       "missing_final_digest",
				wantStatus: 400,
				req: AttachVerifiedRequest{
					Boundary:               boundary,
					User:                   shippingFinance(),
					ApproveRevision:        &rev,
					ContractNumber:         intent.OrderNumber,
					RemoteOrd:              48,
					FinalObservationSeq:    1,
					FinalObservationDigest: "",
					BindingDigest:          "forged-binding",
					ShippingVerified:       false,
					ExpectedRebateCents:    rebate,
				},
			},
			{
				name:       "mismatched_final_digest",
				wantStatus: 409,
				req: AttachVerifiedRequest{
					Boundary:               boundary,
					User:                   shippingFinance(),
					ApproveRevision:        &rev,
					ContractNumber:         intent.OrderNumber,
					RemoteOrd:              48,
					FinalObservationSeq:    1,
					FinalObservationDigest: "forged-digest",
					BindingDigest:          "forged-binding",
					ShippingVerified:       false,
					ExpectedRebateCents:    rebate,
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := env.contract.AttachVerified(ctx, tc.req); contractStatus(err) != tc.wantStatus {
					t.Fatalf("%s must return %d, got %v", tc.name, tc.wantStatus, err)
				}
			})
		}
		if got := readSevenCounts(t, env, id, 0).String(); got != "0000000" {
			t.Fatalf("rejected attach attempts must leave zero DB side effects, got %s", got)
		}
	})

	t.Run("observation_facade_and_forbidden_writes_monotonic_veto", func(t *testing.T) {
		veto := MergeForbiddenWriteVeto(nil, map[int64]map[string]bool{
			101: {contractBusiness: true},
		})
		veto = MergeForbiddenWriteVeto(veto, map[int64]map[string]bool{
			101: {contractDiscount: true},
			102: {contractBusiness: true},
		})
		if !cellVetoedByAdd(veto, 101, "", contractBusiness) || !cellVetoedByAdd(veto, 101, "", contractDiscount) || !cellVetoedByAdd(veto, 102, "", contractBusiness) {
			t.Fatalf("expected merged forbidden writes to veto all recorded cells: %+v", veto)
		}
		if cellVetoedByAdd(veto, 102, "", contractDiscount) {
			t.Fatalf("unexpected veto on unblocked cell: %+v", veto)
		}
		extracted := ForbiddenWritesFromVeto(veto)
		if !extracted[101][contractBusiness] || !extracted[101][contractDiscount] || !extracted[102][contractBusiness] {
			t.Fatalf("unexpected extracted forbidden writes: %+v", extracted)
		}
	})
}

func shippingCreateOrder(t *testing.T, env *shippingTestEnv, withShipping bool, deliveryMethod string) string {
	t.Helper()
	var selection *shippingSelection
	if withShipping {
		selection = shippingSelectionFixture()
	}
	prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(selection, deliveryMethod))
	if err != nil {
		t.Fatal(err)
	}
	created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
	if err != nil {
		t.Fatal(err)
	}
	return Str(Obj(created["order"])["id"])
}

func buildV2TestIntent(t *testing.T, env *shippingTestEnv, orderID string, verifiedCustomer bool, shippingSelected bool) (FrozenIntent, Object, int64) {
	t.Helper()
	order, err := ReadOrder(t.Context(), env.app.DB, orderID, shippingFinance())
	if err != nil {
		t.Fatal(err)
	}
	snapshot := Obj(order["snapshot"])
	payload := Object{"HTId": Str(order["number"]), "order_id": orderID}
	rev := Int(order["return_revision"])
	custID := Int(order["customer_id"])
	cust := FrozenCustomerIdentity{
		LocalCustomerID:          custID,
		CustomerName:             Str(snapshot["customer_name"]),
		RemoteCustomerIDVerified: verifiedCustomer,
	}
	if verifiedCustomer {
		cust.TrustedRemoteCustomerID = custID
	}
	intent := FrozenIntent{
		ProtocolVersion:  claimProtocolV2,
		Instance:         env.contract.claimInstance(),
		OrderID:          orderID,
		OrderNumber:      Str(order["number"]),
		ReturnRevision:   rev,
		EntryMode:        ContractEntryFinanceApprove,
		MappingVersion:   env.contract.mappingVersion(),
		SnapshotDigest:   contractSnapshotDigest(snapshot),
		PayloadDigest:    contractPayloadDigest(payload),
		AddRequestDigest: sha256HexString("add-req-" + orderID),
		Customer:         cust,
	}
	if shippingSelected {
		addr := Obj(snapshot["shipping_address"])
		rec, mob, ph, addressText, zip := Str(addr["recipient"]), Str(addr["mobile"]), Str(addr["phone"]), Str(addr["address"]), Str(addr["postal_code"])
		intent.Shipping = ShippingTargetIntent{
			Selected:       true,
			AddressID:      Str(addr["address_id"]),
			AddressVersion: Str(addr["address_version"]),
			Recipient:      &rec,
			Mobile:         &mob,
			Phone:          &ph,
			Address:        &addressText,
			PostalCode:     &zip,
		}
	}
	return intent, snapshot, rev
}

func TestContractObservationStoreV2(t *testing.T) {
	for _, scenario := range strings.Fields("fullLifecycle noCustomer noContext disabledDetail disabledShipping rebateMismatch wrongPrior lateCommit") {
		t.Run(scenario, func(t *testing.T) { runStoreScenario(t, scenario) })
	}
}
