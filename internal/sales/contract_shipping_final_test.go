package sales

import "testing"

func TestWiringSuccessFollowedByEmptyAddress(t *testing.T) {
	env := newShippingTestEnv(t)
	id := shippingPreparedPending(t, env)
	bridge := env.bridge
	bridge.afterPut = func() { bridge.setState(shippingBridgeState{}) }
	revision := int64(0)
	for round := 0; round < 2; round++ {
		_, err := env.contract.Submit(t.Context(), shippingFinance(), id, &revision)
		if contractStatus(err) != 409 {
			t.Fatalf("round %d: %v", round, err)
		}
		shippingRequireProgress(t, env, id, "conflict", "shipping_conflict", 1, true)
		_, _, gets, puts, saves := bridge.counts()
		state, linked, approved := shippingPendingOrderState(t, env, id)
		_, rebates := shippingContractEvents(t, env, id)
		if gets != 3 || puts != 1 || saves != 1 || len(shippingCatalogAdds(env)) != 1 || state != "pending" || linked+approved+rebates != 0 {
			t.Fatalf("round %d GET/PUT/save=%d/%d/%d %s linked/approved/rebates=%d/%d/%d", round, gets, puts, saves, state, linked, approved, rebates)
		}
		bridge.setState(shippingBridgeState{Present: true, Fields: shippingFieldsFromAddress(shippingAddressFixture())})
		env = env.restart()
	}
}

func TestWiringEntryPermissions(t *testing.T) {
	env := newShippingTestEnv(t)
	patches := 0
	env.catalog.onPatch = func() { patches++ }
	id := shippingPreparedPending(t, env)
	revision := int64(0)
	other := shippingFinance()
	revoked := shippingOwner()
	revoked.Token = ""
	for _, tc := range []struct {
		user Identity
		mode ContractEntryMode
	}{
		{other, ContractEntryDirectCreate},
		{revoked, ContractEntryDirectCreate},
		{shippingOwner(), ContractEntryFinanceApprove},
	} {
		if _, err := env.contract.submitWithEntry(t.Context(), tc.user, id, &revision, tc.mode); contractStatus(err) != 403 {
			t.Fatalf("unauthorized %s: %v", tc.mode, err)
		}
	}
	if counts := readSevenCounts(t, env, id, patches); counts.String() != "0000000" {
		t.Fatalf("unauthorized effects %s", counts.String())
	}
	if _, err := env.contract.submitWithEntry(t.Context(), shippingOwner(), id, &revision, ContractEntryDirectCreate); err != nil {
		t.Fatal(err)
	}
	if counts := readSevenCounts(t, env, id, patches); counts.String() != "1111111" {
		t.Fatalf("owner effects %s", counts.String())
	}
}

func TestWiringTransientReadChain(t *testing.T) {
	env := newShippingTestEnv(t)
	id := shippingCreateOrder(t, env, false, "delivery")
	wrapped := &postWriteFaultCatalog{shippingCatalogStub: env.catalog}
	wrapped.onDetail = func(number int, detail Object) (Object, error) {
		if number == 3 {
			return nil, Fail(504, "timeout")
		}
		return detail, nil
	}
	env.app.Catalog = wrapped
	if _, err := shippingFinanceApprove(env, id); contractStatus(err) != 504 {
		t.Fatalf("expected 504, got %v", err)
	}
	env = env.restart()
	env.app.Catalog = wrapped
	if _, err := shippingFinanceApprove(env, id); err != nil {
		t.Fatal(err)
	}
	var count, gaps, failures int
	if err := env.app.DB.QueryRow(`SELECT count(*),sum(CASE WHEN observation_seq != seq OR prev_digest != previous THEN 1 ELSE 0 END),sum(http_status=504) FROM (
		SELECT *,row_number() OVER (ORDER BY observation_seq) seq,lag(digest,1,'') OVER (ORDER BY observation_seq) previous FROM contract_observations WHERE order_id=?
	)`, id).Scan(&count, &gaps, &failures); err != nil {
		t.Fatal(err)
	}
	if count != 6 || gaps != 0 || failures != 1 || wrapped.detailPosts != 1 || len(shippingCatalogAdds(env)) != 1 {
		t.Fatalf("observations=%d gaps=%d failures=%d posts=%d", count, gaps, failures, wrapped.detailPosts)
	}
}

func TestWiringShippingFinalDrift(t *testing.T) {
	for _, field := range []string{"unchanged", "rebate", "business", "remark", "quantity"} {
		t.Run(field, func(t *testing.T) {
			env := newShippingTestEnv(t)
			input := shippingOrderInput(shippingSelectionFixture(), "delivery")
			input.Remark = "原合同备注"
			id, err := env.createPending(shippingOwner(), input)
			if err != nil {
				t.Fatal(err)
			}
			observed := false
			env.catalog.detailOverride = func(detail Object) Object {
				if _, _, _, puts, saved := env.bridge.counts(); puts != 1 || saved != 1 {
					return detail
				}
				observed = true
				row := Objects(detail["contractlist"])[0]
				switch field {
				case "rebate":
					detail[Str(env.contract.policy["rebate_amount"])] = "123.45"
				case "business":
					row[contractBusiness] = "赠送"
				case "remark":
					detail["Intro2"] = "设址后变化"
				case "quantity":
					row["num1"] = "4.00"
				}
				return detail
			}
			revision := int64(0)
			for round := 0; round < 2; round++ {
				_, err = env.contract.Submit(t.Context(), shippingFinance(), id, &revision)
				state, linked, approved := shippingPendingOrderState(t, env, id)
				_, rebates := shippingContractEvents(t, env, id)
				_, _, gets, puts, saves := env.bridge.counts()
				adds := len(shippingCatalogAdds(env))
				t.Logf("round=%d adds/get/put/save=%d/%d/%d/%d state=%s linked/approved/rebates=%d/%d/%d err=%v", round, adds, gets, puts, saves, state, linked, approved, rebates, err)
				if !observed || adds != 1 || puts != 1 || saves != 1 {
					t.Fatal("未完成单次设址后的合同末读")
				}
				if field == "unchanged" {
					if err != nil || state != "approved" || linked != 1 || approved != 1 || rebates != 1 {
						t.Fatal("无变化正控未完成唯一关联")
					}
				} else if err == nil || state != "pending" || linked != 0 || approved != 0 || rebates != 0 {
					t.Fatal("设址后合同漂移未冻结")
				}
				env.catalog.detailOverride = nil
				env = env.restart()
			}
		})
	}
}
