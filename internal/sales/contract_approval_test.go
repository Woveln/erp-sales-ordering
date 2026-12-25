package sales

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestApprovalEvidence(t *testing.T) {
	for _, doc := range []Object{{"report": Object{"SpStatus": "待审批", "saved": true}}, {"Data": Object{"SpStatus": "拒绝"}}, {"SpStatus": "未知"}} {
		if modificationApproval(doc) == "" {
			t.Fatal(doc)
		}
	}
	for _, status := range []any{nil, "", false, 0, "已批准", "拒绝", "撤回", "未知", "待审批"} {
		for _, reviewer := range []string{"", "本人", "他人"} {
			proof := observeApproval(Object{"SpStatus": status, "CurSp": reviewer}, StageFirst)
			message, fatal := proof.decision(StageFirst)
			if message == "" || fatal == (status == "待审批") {
				t.Fatalf("status %v reviewer %q", status, reviewer)
			}
		}
	}
	for _, doc := range []Object{{"SpStatus": "无需审批", "CurSp": "本人"}, {"SpStatus": "无需审批", "spstatus": "待审批"}, {"SpStatus": "无需审批", "CurSp": true}} {
		if _, fatal := observeApproval(doc, StageFinal).decision(StageFinal); !fatal {
			t.Fatal(doc)
		}
	}
	missing := observeApproval(Object{}, StageReceipt)
	if message, _ := missing.decision(StageReceipt); message != "" {
		t.Fatal(message)
	}
	if message, _ := missing.decision(StageFirst); message == "" {
		t.Fatal("missing status")
	}
	for _, value := range []string{"0", "0.00", "0.000000"} {
		if !protectedEqual(`"0.00"`, value, true) {
			t.Fatal(value)
		}
	}
	for _, value := range []string{"0", "0.00", "12.33", "12.3400001", "null", `""`, "", "false", `"非法"`} {
		if protectedEqual(`"12.34"`, value, true) {
			t.Fatal(value)
		}
	}
	if !protectedEqual(`"12.34"`, `12.3400`, true) || protectedEqual(`"0"`, `0`, false) {
		t.Fatal("incorrect numeric scope")
	}
}

func TestNumericDetailIncludesNativeAuxiliaryQuantity(t *testing.T) {
	table := EndpointFieldTable{
		RowNativeFields: []EndpointFieldDescriptor{{LogicalKey: "auxiliary_quantity", SendKey: "AssistNum", Kind: FieldKindNumericCol}},
	}
	if !numericDetail(table, "AssistNum") {
		t.Fatal("AssistNum must use numeric readback comparison")
	}
	if !detailValueEqual(table, "AssistNum", "1.000000000000", "1.000000") {
		t.Fatal("equivalent auxiliary quantities must compare equal")
	}
	if detailValueEqual(table, "AssistNum", "1.000001", "1.000000") {
		t.Fatal("different auxiliary quantities must remain unequal")
	}
}

func TestSplitGiftHistoryPrivacyAndManualZero(t *testing.T) {
	for _, quantity := range []int{1, 2} {
		snapshot := Object{"lines": []Object{
			{"gift": true, "quantity": quantity, "line_origin": "rule_gift", "business_type": "赠送", "policy": "内部政策", "note": "搭赠｜内部政策"},
			{"gift": true, "quantity": 1, "line_origin": "rule_gift", "business_type": "促销", "policy": "内部政策", "note": "搭赠｜内部政策"},
			{"gift": false, "note": "搭赠｜搭赠", "freight_source": "manual", "freight_cents": 0, "freight_unit_cents": 0, "quantity": 1},
		}}
		customer := Objects(viewerSnapshot(snapshot, Identity{CustomerID: 7})["lines"])
		staff := Objects(viewerSnapshot(snapshot, Identity{})["lines"])
		if len(customer) != 3 || len(staff) != 3 || staff[1]["business_type"] != "促销" || staff[0]["business_type"] != "赠送" || customer[2]["note"] != "搭赠｜搭赠" || staff[2]["note"] != "搭赠｜搭赠" {
			t.Fatal("history changed")
		}
		for _, line := range customer[:2] {
			if line["policy"] != nil || line["business_type"] != nil || line["note"] != "搭赠" {
				t.Fatal("private split information")
			}
		}
		service := contractTestService(t)
		detail := service.detailValues(snapshot, staff[2])
		if detail["freight_unit_cents"] != nil || detail["freight_total_cents"] != int64(0) || staff[2]["freight_source"] != "manual" || staff[2]["freight_unit_cents"] != 0 {
			t.Fatal(detail)
		}
		if contractGiftIntro("搭赠", "搭赠", "搭赠") != "搭赠" {
			t.Fatal("duplicate generated label")
		}
	}
}

func TestApprovalProtectedColumns(t *testing.T) {
	for _, suffix := range append([]string{"FkDays"}, protectedColumns...) {
		for _, before := range []any{"missing", nil, "", json.Number("0"), "0", json.Number("12")} {
			doc := Object{"SpStatus": "无需审批"}
			first, second := Object{"Id": 1}, Object{"Id": 2}
			doc["contractlist"] = []Object{first, second}
			target, key := first, "sysIcusIInheritIdIidI"+suffix
			if suffix == "FkDays" {
				target, key = doc, suffix
			}
			if before != "missing" {
				target[key] = before
			}
			obs := Observation{TransportOutcome: TransportOutcomeOK, Stage: StageFirst, Rows: []ObservedRow{{RowID: 1}, {RowID: 2}}}
			obs.Identity.Approval = observeApproval(doc, obs.Stage)
			journal := storeJournal{Chain: []Observation{obs}}
			doc["contractlist"] = []Object{second, first}
			for _, stage := range []EvaluateStage{StagePrePatch, StagePostPatch, StagePreAddress, StageFinal} {
				obs.Stage = stage
				for _, after := range []any{"missing", nil, "", json.Number("0"), "0", json.Number("12")} {
					target[key] = after
					if after == "missing" {
						delete(target, key)
					}
					obs.Identity.Approval = observeApproval(doc, stage)
					wantFatal := before != after && (suffix != "4103" || before != "missing" && before != nil && before != "")
					if _, fatal := journal.checkApproval(obs, &contractClaim{}); fatal != wantFatal {
						t.Fatalf("%s %s %#v -> %#v", suffix, stage, before, after)
					}
				}
			}
		}
	}
}

func TestProtectedDaysEqual(t *testing.T) {
	ordinary := FrozenIntent{CrossCheck: true, DetailProductOrd: true, Customer: FrozenCustomerIdentity{RemoteCustomerIDVerified: true, TrustedRemoteCustomerID: 7}}
	postWrite := storeJournal{Intent: ordinary, Results: map[WriteKind]writeOutcomeRecord{WriteKindDetailPost: {State: "returned"}}}
	noWrite := storeJournal{Intent: ordinary}
	nonOrdinary := storeJournal{Intent: FrozenIntent{}, Results: postWrite.Results}
	for _, test := range []struct {
		name           string
		before, after  string
		journal        *storeJournal
		prior, current EvaluateStage
		want           bool
	}{
		{"identical", `"30"`, `"30"`, &postWrite, StagePostPatch, StageFinal, true},
		{"patch empty to quoted zero", `""`, `"0"`, &postWrite, StagePrePatch, StagePostPatch, true},
		{"patch empty to numeric zero", `""`, `0`, &postWrite, StagePrePatch, StagePostPatch, true},
		{"empty to thirty", `""`, `"30"`, &postWrite, StagePrePatch, StagePostPatch, false},
		{"zero to thirty", `"0"`, `"30"`, &postWrite, StagePrePatch, StagePostPatch, false},
		{"thirty to zero", `"30"`, `"0"`, &postWrite, StagePrePatch, StagePostPatch, false},
		{"zero to empty", `"0"`, `""`, &postWrite, StagePrePatch, StagePostPatch, false},
		{"before patch", `""`, `"0"`, &postWrite, StageFirst, StagePrePatch, false},
		{"after patch empty to zero", `""`, `"0"`, &postWrite, StagePostPatch, StageFinal, false},
		{"after patch zero to empty", `"0"`, `""`, &postWrite, StagePostPatch, StageFinal, false},
		{"missing write", `""`, `"0"`, &noWrite, StagePrePatch, StagePostPatch, false},
		{"non ordinary", `""`, `"0"`, &nonOrdinary, StagePrePatch, StagePostPatch, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := protectedDaysEqual(test.before, test.after, test.journal, test.prior, test.current); got != test.want {
				t.Fatalf("protectedDaysEqual(%s, %s) = %v, want %v", test.before, test.after, got, test.want)
			}
		})
	}
}

func TestShippingReportUnconfirmedNotes(t *testing.T) {
	for _, test := range []struct {
		name string
		doc  Object
		want bool
	}{
		{"no report", Object{}, false},
		{"empty notes", Object{"report": Object{"saved": true, "notes": []any{}}}, false},
		{"missing saved", Object{"report": Object{"notes": []any{}}}, true},
		{"notes present", Object{"report": Object{"saved": true, "notes": []any{"字段跳过"}}}, true},
		{"invalid notes", Object{"report": Object{"saved": true, "notes": "bad"}}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := shippingReportUnconfirmed(test.doc); got != test.want {
				t.Fatalf("shippingReportUnconfirmed() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestApprovalRestart(t *testing.T) {
	mutations := map[string]func(Object){
		"wrongOrd":     func(report Object) { report["ord"] = 123456 },
		"wrongRow":     func(report Object) { Objects(report["rows"])[0]["row_id"] = 123456 },
		"stringRow":    func(report Object) { Objects(report["rows"])[0]["row_id"] = "1" },
		"rowSaved":     func(report Object) { Objects(report["rows"])[0]["saved"] = true },
		"duplicateRow": func(report Object) { rows := Objects(report["rows"]); rows[1]["row_id"] = rows[0]["row_id"] },
		"extraRow": func(report Object) {
			report["rows"] = append(Objects(report["rows"]), Object{"row_id": 123456, "business_type": "", "previous": ""})
		},
		"emptyRows":    func(report Object) { report["rows"] = []any{} },
		"noAttempts":   func(report Object) { delete(report, "attempts") },
		"zeroAttempts": func(report Object) { report["attempts"] = 0 },
		"unsaved":      func(report Object) { report["saved"] = false },
		"skipped":      func(report Object) { report["notes"] = []any{"跳过"} },
	}
	modes := strings.Fields("receipt first pre spEarly preAddress spFinal spMatch resume control absent wrongCustomer readback readbackAbort drift ordinary pickup splitBlank resumeEmpty resumeChanged unverified wrongMapping missingAll outer")
	modes = append(modes, "approvedFirst", "approvedPre")
	for name := range mutations {
		modes = append(modes, name)
	}
	for _, key := range append([]string{"FkDays"}, protectedColumns...) {
		if key == "4103" {
			continue
		}
		for _, phase := range []string{"1", "2", "3", "4", "5"} {
			modes = append(modes, "lost"+phase+key)
		}
	}
	for _, suffix := range []string{"4955", "4962"} {
		for _, kind := range []string{"blank", "null", "stringZero", "zero", "alias"} {
			modes = append(modes, kind+suffix)
		}
	}
	for _, entry := range []string{"direct", "finance", "approved"} {
		for _, mode := range modes {
			t.Run(entry+"/"+mode, func(t *testing.T) {
				t.Parallel()
				fields := Object{"business_type": contractBusiness, "discount_policy": contractDiscount, "logistics_company": "sysIcusIInheritIdIidI4023"}
				var policy PolicyService = wiringSplitPolicy{}
				selection, method := shippingSelectionFixture(), "delivery"
				if mode == "ordinary" || mode == "pickup" {
					fields, policy, selection = Object{}, shippingPolicyStub{}, nil
					if mode == "pickup" {
						method = "pickup"
					}
				}
				if mode == "splitBlank" {
					selection = nil
				}
				env := newWiringRealHTTPEnv(t, true, fields, policy)
				env.catalog.changeReport = mutations[mode]
				if mode == "unverified" {
					env.contract.simulatedCapabilities.ProtectedReadMapping = ""
				}
				if mode == "wrongMapping" {
					env.contract.simulatedCapabilities.ProtectedReadMapping = "stale"
				}
				if mode == "outer" {
					env.catalog.addOverride = func(_, detail Object) (Object, error) {
						return Object{"Code": 200, "Data": detail, "SpStatus": "待审批"}, nil
					}
				}
				input, err := env.preparedInput(shippingOwner(), shippingOrderInput(selection, method))
				if err != nil {
					t.Fatal(err)
				}
				id := input.RequestID
				base := 0
				if entry != "direct" {
					if _, err = env.app.createOrder(t.Context(), shippingOwner(), input, false); err != nil {
						t.Fatal(err)
					}
					if entry == "approved" {
						base = 1
						if _, err = env.app.DB.Exec(`UPDATE orders SET state='approved' WHERE id=?`, id); err != nil {
							t.Fatal(err)
						}
						if _, err = env.app.DB.Exec(`INSERT INTO order_events(order_id,actor,action,created_at) VALUES(?,'finance','approved',?)`, id, Timestamp()); err != nil {
							t.Fatal(err)
						}
					}
				}
				desired := shippingBridgeState{Present: true, Fields: shippingFieldsFromAddress(shippingAddressFixture())}
				if mode == "spMatch" {
					env.bridge.setState(desired)
				}
				if strings.HasPrefix(mode, "readback") {
					env.bridge.setFail(&shippingPutFail{Status: 502, Code: "readback_mismatch", Commit: true})
					if mode == "readbackAbort" {
						if _, err = env.app.DB.Exec(`CREATE TRIGGER fail_result BEFORE INSERT ON contract_claim_history WHEN NEW.reason='outcome' AND json_extract(NEW.detail_json,'$.Outcome.http_status')=502 BEGIN SELECT RAISE(ABORT,'fail_result'); END`); err != nil {
							t.Fatal(err)
						}
					}
				}
				if mode == "receipt" {
					env.catalog.addOverride = func(_, detail Object) (Object, error) {
						detail["SpStatus"] = "待审批"
						return Object{"Code": 200, "Data": detail}, nil
					}
				}
				details, patches := 0, 0
				env.catalog.onPatch = func() { patches++ }
				env.catalog.detailOverride = func(doc Object) Object {
					details++
					doc["FkDays"] = json.Number("0")
					rows := Objects(doc["contractlist"])
					if mode == "missingAll" && details == 1 {
						delete(doc, "FkDays")
						for _, row := range rows {
							for _, suffix := range protectedColumns {
								delete(row, "sysIcusIInheritIdIidI"+suffix)
							}
						}
					}
					if strings.HasPrefix(mode, "lost") && details >= int(mode[4]-'0') {
						if mode[5:] == "FkDays" {
							delete(doc, "FkDays")
						} else {
							delete(rows[len(rows)-1], "sysIcusIInheritIdIidI"+mode[5:])
						}
					}
					for _, suffix := range []string{"4955", "4962"} {
						key := "sysIcusIInheritIdIidI" + suffix
						switch mode {
						case "null" + suffix:
							rows[0][key] = nil
						case "blank" + suffix:
							rows[0][key] = ""
						case "zero" + suffix:
							rows[0][key] = json.Number("0")
						case "stringZero" + suffix:
							rows[0][key] = "0"
						case "alias" + suffix:
							rows[0]["!B__SysCusmf_"+suffix] = "0"
						}
					}
					if (mode == "ordinary" || mode == "pickup") && details >= 2 || mode == "splitBlank" && details >= 4 || mode == "resumeEmpty" && details == 3 || mode == "resumeChanged" && details == 5 {
						doc["SpStatus"] = "待审批"
					}
					if mode == "resumeChanged" && details >= 6 {
						doc["FkDays"] = json.Number("2")
					}
					if start := map[string]int{"receipt": 1, "first": 1, "pre": 2, "spEarly": 3, "preAddress": 4, "spFinal": 5, "spMatch": 5, "resume": 5}[mode]; start > 0 && details >= start && !(mode == "resume" && details > 6) {
						doc["SpStatus"], doc["CurSp"] = "待审批", "本人"
					}
					if mode == "absent" {
						delete(doc, "SpStatus")
					}
					if mode == "approvedFirst" || mode == "approvedPre" && details >= 2 {
						doc["SpStatus"], doc["CurSp"] = "审批通过", ""
					}
					if mode == "wrongCustomer" && details == 5 {
						doc["CompanyId"] = 8
					}
					if mode == "drift" && details == 5 {
						doc["FkDays"] = "0"
					}
					return doc
				}
				for round := range 3 {
					if round > 0 {
						if err = env.app.DB.Close(); err != nil {
							t.Fatal(err)
						}
						db, openErr := OpenDB(env.dbPath)
						if openErr != nil {
							t.Fatal(openErr)
						}
						t.Cleanup(func() { _ = db.Close() })
						env.app.DB = db
						service := *env.contract
						env.app.Contract, env.contract = &service, &service
						env.bridge.setFail(nil)
					}
					revision := int64(0)
					switch entry {
					case "direct":
						_, err = env.app.createOrder(t.Context(), shippingOwner(), input, true)
					case "approved":
						_, err = env.contract.Submit(t.Context(), shippingFinance(), id, nil)
					default:
						_, err = env.contract.Submit(t.Context(), shippingFinance(), id, &revision)
					}
					var links, events, rebates int
					if queryErr := env.app.DB.QueryRow(`SELECT (SELECT count(*) FROM contract_exports WHERE order_id=? AND zhibang_id IS NOT NULL),(SELECT count(*) FROM order_events WHERE order_id=? AND action='approved'),(SELECT count(*) FROM rebate_entries WHERE order_id=?)`, id, id, id).Scan(&links, &events, &rebates); queryErr != nil {
						t.Fatal(queryErr)
					}
					_, _, gets, puts, saves := env.bridge.counts()
					env.catalog.mu.Lock()
					adds, reads, writes := len(env.catalog.added), details, patches
					env.catalog.mu.Unlock()
					t.Logf("round=%d add/detail/patch/get/put/save/link/events/rebate=%d/%d/%d/%d/%d/%d/%d/%d/%d err=%v", round, adds, reads, writes, gets, puts, saves, links, events, rebates, err)
					success, patch, put, save := 0, 1, 1, 1
					if mode == "unverified" || mode == "wrongMapping" {
						if err == nil || adds+reads+writes+gets+puts+saves+links+rebates != 0 || events != base {
							t.Fatal("unverified capability advanced")
						}
						continue
					}
					if strings.HasPrefix(mode, "lost") || mode == "missingAll" || mode == "outer" || strings.HasPrefix(mode, "blank") || strings.HasPrefix(mode, "null") || strings.HasPrefix(mode, "alias") {
						stop := 1
						if mode == "outer" {
							stop = 0
						} else if strings.HasPrefix(mode, "lost") {
							stop = int(mode[4] - '0')
						}
						patch = int(boolInt(stop >= 3))
						put = int(boolInt(stop == 5))
						save = put
						if reads != stop || gets != []int{0, 0, 1, 1, 1, 4}[stop] {
							t.Fatal("advanced beyond incomplete observation")
						}
					}
					if mutations[mode] != nil {
						put, save = 0, 0
						if reads != 2 || gets != 1 {
							t.Fatal("invalid report progressed")
						}
					}
					switch mode {
					case "approvedFirst", "approvedPre":
						patch, put, save = 0, 0, 0
						if reads != 1+int(boolInt(mode == "approvedPre")) || gets != reads-1 {
							t.Fatal("approved contract modified")
						}
					case "receipt", "first", "pre", "absent", "ordinary", "pickup":
						patch, put, save = 0, 0, 0
						if selection == nil && (gets != 0 || reads < 2 || err == nil || !strings.Contains(err.Error(), "待审批")) {
							t.Fatal("unselected approval gate")
						}
					case "spEarly", "preAddress", "spMatch", "resumeEmpty":
						put, save = 0, 0
					case "splitBlank":
						put, save = 0, 0
						if gets != 0 || reads < 4 || err == nil || !strings.Contains(err.Error(), "待审批") {
							t.Fatal("split final approval gate")
						}
					case "control", "zero4955", "zero4962", "stringZero4955", "stringZero4962":
						success = 1
						if gets != 4 || reads != 5 {
							t.Fatal("incomplete positive control")
						}
					case "resume":
						if round == 2 {
							success = 1
						}
					case "readback", "readbackAbort":
						if gets != 2 {
							t.Fatal("unexpected read after 502")
						}
						if round == 0 {
							var count int64
							if queryErr := env.app.DB.QueryRow(`SELECT count(*) FROM contract_claim_history WHERE reason='outcome' AND json_extract(detail_json,'$.Outcome.state')='readback_mismatch'`).Scan(&count); queryErr != nil || count != boolInt(mode == "readback") {
								t.Fatalf("mismatch journal %d %v", count, queryErr)
							}
							if mode == "readbackAbort" {
								if err == nil || !strings.Contains(err.Error(), "fail_result") {
									t.Fatal(err)
								}
								if _, dropErr := env.app.DB.Exec("DROP TRIGGER fail_result"); dropErr != nil {
									t.Fatal(dropErr)
								}
							}
						}
					}
					if (err == nil) != (success == 1) || adds != 1 || writes != patch || puts != put || saves != save || links != success || events != max(base, success) || rebates != success {
						t.Fatal("unexpected effect")
					}
				}
			})
		}
	}
}
