package sales

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestWiringLegacyObservationEncoding(t *testing.T) {
	raw, err := os.ReadFile("testdata/contract_observation_c0eb2fa2.json")
	if err != nil {
		t.Fatal(err)
	}
	var obs Observation
	if err = json.Unmarshal(raw, &obs); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(obs)
	if err != nil || !bytes.Equal(encoded, bytes.TrimSpace(raw)) || obs.Identity.ProtectedFreight != nil || obs.Digest != ComputeObservationDigest(obs) {
		t.Fatalf("legacy observation changed: %v", err)
	}
	field := EndpointFieldDescriptor{SendKey: "amount", WireAliases: []string{"amount", "alias"}}
	seen := map[string]bool{obs.Digest: true}
	for _, pair := range []struct {
		doc   Object
		state FieldValueState
	}{
		{Object{}, FieldStateMissing}, {Object{"amount": nil}, FieldStateNull}, {Object{"alias": ""}, FieldStateBlank},
		{Object{"amount": "0.00"}, FieldStateZero}, {Object{"amount": "123.45", "alias": "123.450"}, FieldStateValid},
		{Object{"amount": "0", "alias": "1"}, FieldStateInvalid},
	} {
		proof := readProtectedFreight(pair.doc, field)
		obs.Identity.ProtectedFreight = proof
		digest := ComputeObservationDigest(obs)
		if seen[digest] || proof.State != pair.state || pair.state == FieldStateValid && proof.Cents != 12345 {
			t.Fatalf("bad evidence %+v for %v", proof, pair.doc)
		}
		seen[digest] = true
	}
	for _, bad := range []any{"-1", "123.451", "1e2", true, []any{1}} {
		if readProtectedFreight(Object{"amount": bad}, field).State != FieldStateInvalid {
			t.Fatalf("accepted %v", bad)
		}
	}
}

func TestWiringExplicitSecondAddress(t *testing.T) {
	for _, mode := range []string{"second", "blank", "pickup"} {
		t.Run(mode, func(t *testing.T) {
			env := newShippingTestEnv(t)
			first, second := shippingAddressFixture(), shippingAddressFixture()
			isDefault := false
			first.IsDefault, second.IsDefault = &isDefault, &isDefault
			second.AddressID, second.AddressVersion = shippingTestOpaque("sa_", 3), shippingTestOpaque("v1_", 4)
			second.Address = shippingText("合成示例路 2 号")
			env.bridge.mu.Lock()
			env.bridge.addresses["7"] = []shippingAddressEntry{first, second}
			env.bridge.mu.Unlock()
			var selection *shippingSelection
			method := "delivery"
			if mode == "second" {
				selection = &shippingSelection{AddressID: second.AddressID, AddressVersion: second.AddressVersion}
			} else if mode == "pickup" {
				method = "pickup"
			}
			input := shippingPreparedDirect(t, env, selection, method)
			result, err := env.app.createOrder(t.Context(), shippingOwner(), input, true)
			if err != nil || Obj(result["order"])["state"] != "approved" {
				t.Fatalf("order: %v", err)
			}
			_, _, gets, puts, saves := env.bridge.counts()
			if selection == nil {
				if gets+puts+saves != 0 {
					t.Fatalf("unexpected address traffic %d/%d/%d", gets, puts, saves)
				}
			} else {
				body := shippingLastPutBody(env.bridge)
				if gets != 4 || puts != 1 || saves != 1 || body["address_id"] != second.AddressID || body["expected_address_version"] != second.AddressVersion || Obj(result["snapshot"])["address"] != *second.Address {
					t.Fatalf("second address not selected: %d/%d/%d %v", gets, puts, saves, body)
				}
			}
		})
	}
}

func TestWiringAddressReadFence(t *testing.T) {
	for _, mode := range strings.Fields("empty wrong ord missing drift progress claim both history expireGood expireWrong") {
		t.Run(mode, func(t *testing.T) {
			env := newShippingTestEnv(t)
			id := shippingPreparedPending(t, env)
			bridge := env.bridge
			db := env.app.DB
			patches := 0
			env.catalog.onPatch = func() { patches++ }
			for name, statement := range map[string]string{
				"progress": "BEFORE UPDATE ON contract_shipping_progress WHEN NEW.status='conflict'",
				"claim":    "BEFORE UPDATE ON contract_claims WHEN NEW.stage='conflict'",
				"history":  "BEFORE INSERT ON contract_claim_history WHEN NEW.stage='conflict'",
			} {
				if name == mode || mode == "both" && name != "history" {
					if _, err := db.Exec("CREATE TRIGGER fault_" + name + " " + statement + " BEGIN SELECT RAISE(ABORT,'fault'); END"); err != nil {
						t.Fatal(err)
					}
				}
			}
			bridge.afterGet = func() {
				bridge.mu.Lock()
				defer bridge.mu.Unlock()
				switch bridge.getCalls {
				case 3:
					switch mode {
					case "empty":
						bridge.state = shippingBridgeState{}
					case "ord":
						bridge.state.OrdOverride = "49"
					case "missing":
						bridge.state.MissingKey = "mobile"
					case "drift":
						bridge.state.Fields.Address = shippingText("其他地址")
					case "expireGood":
					default:
						bridge.state.CustomerOverride = "8"
					}
				case 4:
					var phase, action string
					if err := db.QueryRow(`SELECT inflight_phase,(SELECT reason FROM contract_claim_history ORDER BY revision DESC LIMIT 1) FROM contract_claims`).Scan(&phase, &action); err != nil || phase == "" || action != "shipping_begin" {
						t.Errorf("GET before begin %s %s %v", phase, action, err)
					}
					if strings.HasPrefix(mode, "expire") {
						if _, err := db.Exec(`UPDATE contract_claims SET lease_until_ms=1`); err != nil {
							t.Error(err)
						}
					}
				}
			}
			for round := 0; round < 3; round++ {
				actor := shippingFinance()
				if round == 1 {
					actor.Username = "other-finance"
				}
				revision := int64(0)
				_, err := env.contract.Submit(t.Context(), actor, id, &revision)
				_, _, gets, _, _ := bridge.counts()
				counts := readSevenCounts(t, env, id, patches).String()
				claim, readErr := readContractClaim(t.Context(), env.app.DB, id)
				if err == nil || readErr != nil || claim == nil || claim.LeaseGeneration != 1 || counts != "1111000" || gets != 4 {
					t.Fatalf("round=%d counts=%s get=%d err=%v read=%v", round, counts, gets, err, readErr)
				}
				closed := mode == "empty" || mode == "wrong" || mode == "ord" || mode == "missing" || mode == "drift"
				if closed && (!claim.Sticky || claim.Stage != "conflict" || contractStatus(err) != 409) || !closed && claim.InflightPhase == "" {
					t.Fatalf("round=%d sticky=%v stage=%s phase=%s err=%v", round, claim.Sticky, claim.Stage, claim.InflightPhase, err)
				}
				if round == 0 {
					bridge.mu.Lock()
					bridge.afterGet = nil
					bridge.mu.Unlock()
					bridge.setState(shippingBridgeState{Present: true, Fields: shippingFieldsFromAddress(shippingAddressFixture())})
					if _, err = db.Exec(`DROP TRIGGER IF EXISTS fault_progress; DROP TRIGGER IF EXISTS fault_claim; DROP TRIGGER IF EXISTS fault_history`); err != nil {
						t.Fatal(err)
					}
				}
				if round < 2 {
					env = env.restart()
				}
			}
		})
	}
}

func TestWiringReadTransactionAbort(t *testing.T) {
	for index, purpose := range []string{"protect", "pre_address", "post_address", "final"} {
		for _, action := range []string{"shipping_begin", "shipping_result"} {
			t.Run(purpose+"/"+action, func(t *testing.T) {
				env := newShippingTestEnv(t)
				id := shippingPreparedPending(t, env)
				patches := 0
				env.catalog.onPatch = func() { patches++ }
				query := fmt.Sprintf(`CREATE TRIGGER stopread BEFORE INSERT ON contract_claim_history WHEN NEW.reason='%s' AND (SELECT count(*) FROM contract_claim_history WHERE reason='%s')=%d BEGIN SELECT RAISE(ABORT,'stopread'); END`, action, action, index)
				if _, err := env.app.DB.Exec(query); err != nil {
					t.Fatal(err)
				}
				_, err := shippingFinanceApprove(env, id)
				_, _, gets, _, _ := env.bridge.counts()
				want := index
				if action == "shipping_result" {
					want++
				}
				counts := readSevenCounts(t, env, id, patches).String()
				if err == nil || !strings.Contains(err.Error(), "stopread") || gets != want || counts != []string{"1000000", "1100000", "1111000", "1111000"}[index] {
					t.Fatalf("gets=%d counts=%s err=%v", gets, counts, err)
				}
				if _, err = env.app.DB.Exec("DROP TRIGGER stopread"); err != nil {
					t.Fatal(err)
				}
				if action == "shipping_result" {
					for range 2 {
						env = env.restart()
						_, err = shippingFinanceApprove(env, id)
						_, _, newGets, _, _ := env.bridge.counts()
						if contractStatus(err) != 409 || newGets != gets || readSevenCounts(t, env, id, patches).String() != counts {
							t.Fatalf("advanced after interrupted read %d %v", newGets, err)
						}
					}
				}
			})
		}
	}
}

func TestWiringUnsentReturn(t *testing.T) {
	for _, mode := range []string{"ledger", "consume", "cancel", "list_result", "already_consumed"} {
		t.Run(mode, func(t *testing.T) {
			env := newShippingTestEnv(t)
			id := shippingPreparedPending(t, env)
			fault := "BEFORE INSERT ON contract_write_ledger"
			switch mode {
			case "consume":
				fault = "BEFORE INSERT ON contract_claim_history WHEN NEW.reason='consume'"
			case "list_result":
				fault = "BEFORE INSERT ON contract_claim_history WHEN NEW.reason='list'"
			case "already_consumed":
				fault = "BEFORE INSERT ON contract_claim_history WHEN NEW.reason='outcome'"
			case "cancel":
				if _, err := env.app.DB.Exec(`CREATE TRIGGER prevent_close BEFORE INSERT ON contract_claim_history WHEN NEW.reason='close_unsent' BEGIN SELECT RAISE(ABORT,'cancel'); END`); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := env.app.DB.Exec("CREATE TRIGGER prevent_write " + fault + " BEGIN SELECT RAISE(ABORT,'prevent'); END"); err != nil {
				t.Fatal(err)
			}
			_, err := shippingFinanceApprove(env, id)
			if err == nil || !strings.Contains(err.Error(), "prevent") {
				t.Fatalf("unexpected first response %v", err)
			}
			if _, err = env.app.DB.Exec("DROP TRIGGER prevent_write; DROP TRIGGER IF EXISTS prevent_close"); err != nil {
				t.Fatal(err)
			}
			env = env.restart()
			if _, err = shippingFinanceApprove(env, id); contractStatus(err) != 409 {
				t.Fatalf("old request not rejected %v", err)
			}
			returned, err := env.app.transition(t.Context(), shippingFinance(), id, "return")
			var writes int
			if queryErr := env.app.DB.QueryRow("SELECT count(*) FROM contract_write_ledger WHERE order_id=?", id).Scan(&writes); queryErr != nil {
				t.Fatal(queryErr)
			}
			if mode == "list_result" || mode == "already_consumed" {
				want := 0
				if mode == "already_consumed" {
					want = 1
				}
				if contractStatus(err) != 409 || writes != want || len(shippingCatalogAdds(env)) != want {
					t.Fatalf("unresolved claim advanced %v %d", err, writes)
				}
				return
			}
			if err != nil || writes != 0 || Int(Obj(returned["order"])["return_revision"]) != 1 || readSevenCounts(t, env, id, 0).String() != "0000000" {
				t.Fatalf("return %v writes=%d", err, writes)
			}
			edit := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
			if _, err = env.app.resubmit(t.Context(), shippingOwner(), id, resubmission{Revision: 1, Input: edit}); err != nil {
				t.Fatal(err)
			}
			if _, err = shippingFinanceApprove(env, id); err != nil {
				t.Fatal(err)
			}
			var starts, closed int
			if err = env.app.DB.QueryRow(`SELECT sum(reason='claim_started'),sum(reason='close_unsent') FROM contract_claim_history WHERE order_id=?`, id).Scan(&starts, &closed); err != nil || starts != 2 || closed != 1 || len(shippingCatalogAdds(env)) != 1 {
				t.Fatalf("lost audit trail %d/%d %v", starts, closed, err)
			}
		})
	}
}

func TestWiringAttachedReadOnly(t *testing.T) {
	for _, mode := range []string{"clean", "amount", "rebate", "missing", "approval", "body", "other", "history"} {
		t.Run(mode, func(t *testing.T) {
			env := newShippingTestEnv(t)
			input := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
			user := shippingOwner()
			if _, err := env.app.createOrder(t.Context(), user, input, true); err != nil {
				t.Fatal(err)
			}
			query := map[string]string{"amount": "UPDATE orders SET total_cents=total_cents+1", "rebate": "UPDATE rebate_entries SET amount_cents=amount_cents+1", "missing": "DELETE FROM rebate_entries", "approval": "DELETE FROM order_events WHERE action='approved'", "history": "DELETE FROM contract_claim_history WHERE revision=2"}[mode]
			if query != "" {
				if _, err := env.app.DB.Exec(query); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "body" {
				input.Remark = "不同内容"
			}
			if mode == "other" {
				user.Username = "other"
			}
			env = env.restart()
			env.bridge.resetCounts()
			_, err := env.app.createOrder(t.Context(), user, input, true)
			if mode == "other" && contractStatus(err) != 404 || mode == "clean" && err != nil || mode != "other" && mode != "clean" && contractStatus(err) != 409 {
				t.Fatalf("replay %v", err)
			}
			if mode != "body" {
				_, err = env.contract.Submit(t.Context(), user, input.RequestID, nil)
				if mode == "clean" && err != nil || mode != "clean" && err == nil {
					t.Fatalf("submit %v", err)
				}
			}
			health, list, gets, puts, saves := env.bridge.counts()
			if health+list+gets+puts+saves != 0 || len(shippingCatalogAdds(env)) != 1 {
				t.Fatal("replay used bridge")
			}
		})
	}
}

func TestWiringFreightProtection(t *testing.T) {
	for _, mode := range []string{"receipt", "first", "pre_patch", "post_patch", "pre_address", "final", "invalid", "blank", "zero", "stable", "unmapped", "restart"} {
		t.Run(mode, func(t *testing.T) {
			env := newShippingTestEnv(t)
			key := Str(env.contract.policy["freight_amount"])
			if mode == "unmapped" {
				delete(env.contract.policy, "freight_amount")
				env.contract.simulatedCapabilities.ProtectedReadMapping = simulatedReadMapping(env.contract)
			}
			id := shippingPreparedPending(t, env)
			patches, reads := 0, 0
			env.catalog.onPatch = func() { patches++ }
			env.catalog.addOverride = func(body, detail Object) (Object, error) {
				if _, sent := body[key]; sent {
					t.Error("zero freight was sent")
				}
				if mode == "receipt" {
					detail[key] = "123.45"
				}
				return Object{"Code": 200, "Data": detail}, nil
			}
			env.catalog.detailOverride = func(detail Object) Object {
				reads++
				if mode == "receipt" {
					return detail
				}
				detail[key] = "123.45"
				switch mode {
				case "invalid":
					detail[key] = "abc"
				case "blank":
					detail[key] = ""
				case "zero":
					detail[key] = "0.00"
				case "first":
					if reads == 1 {
						delete(detail, key)
					}
				case "pre_patch":
					if reads == 2 {
						detail[key] = "123.46"
					}
				case "post_patch":
					if reads == 3 {
						delete(detail, key)
					}
				case "pre_address":
					if reads == 4 {
						detail[key] = nil
					}
				case "final", "unmapped":
					if reads == 5 {
						detail[key] = "0"
					}
				case "restart":
					if reads > 5 {
						detail[key] = "123.46"
					}
				}
				return detail
			}
			if mode == "restart" {
				if _, err := env.app.DB.Exec(`CREATE TRIGGER stop_attach BEFORE INSERT ON rebate_entries BEGIN SELECT RAISE(ABORT,'stop_attach'); END`); err != nil {
					t.Fatal(err)
				}
			}
			success := mode == "stable" || mode == "blank" || mode == "zero" || mode == "unmapped"
			for round := 0; round < 3; round++ {
				_, err := shippingFinanceApprove(env, id)
				if mode == "restart" && round == 0 {
					if err == nil || !strings.Contains(err.Error(), "stop_attach") {
						t.Fatal(err)
					}
					if _, err = env.app.DB.Exec("DROP TRIGGER stop_attach"); err != nil {
						t.Fatal(err)
					}
				} else if success && err != nil || !success && contractStatus(err) != 409 {
					t.Fatalf("round %d %v", round, err)
				}
				counts := readSevenCounts(t, env, id, patches)
				if counts.add != 1 || counts.patch > 1 || counts.put > 1 || success && counts.String() != "1111111" || !success && counts.approved+counts.linked+counts.rebate != 0 {
					t.Fatalf("round %d %s", round, counts.String())
				}
				if round < 2 {
					env = env.restart()
				}
			}
		})
	}
}
