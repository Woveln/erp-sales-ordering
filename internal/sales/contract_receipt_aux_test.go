package sales

import (
	"encoding/json"
	"strings"
	"testing"
)

const receiptAmountTestKey = "sysIcusIInheritIdIidI4103"

func receiptAmountTestTable() EndpointFieldTable {
	return BuildEndpointFieldTable(
		Object{
			"detail_unit":     "UnitName",
			"detail_price":    "priceAfterTax",
			"detail_total":    "Money1",
			"detail_discount": "concessions",
		},
		Object{},
		Object{
			"business_type":  contractBusiness,
			"receipt_amount": receiptAmountTestKey,
		},
		Object{},
	)
}

func receiptAmountTestIntent(table EndpointFieldTable, target string) FrozenIntent {
	line := FrozenLineIntent{
		SnapshotIndex:      0,
		ProductID:          1,
		Code:               "A",
		Name:               "商品A",
		UnitName:           "件",
		QuantityHundredths: 100,
		PriceCents:         1000,
		GrossCents:         1000,
		NetCents:           1000,
		InvoiceType:        "增值税专用发票",
		TargetBusinessType: "正常",
		TargetFields: map[string]string{
			contractBusiness:     "正常",
			receiptAmountTestKey: target,
		},
	}
	return makePureTestIntent(table, []FrozenLineIntent{line}, 1000, 0)
}

func receiptAmountTestDoc(value, business string) Object {
	return makeBaseDetailDoc([]Object{{
		"Ord": 7, "Id": 101, "Order1": "A", "UnitName": "件", "Unit": "359",
		"num1": "1.00", "priceAfterTax": "10.00", "concessions": "0.00",
		"InvoiceType": "增值税专用发票", "Intro": "", "IsGift": "否",
		contractBusiness: business, receiptAmountTestKey: value,
	}}, "10.00")
}

func receiptAmountTestWire(t *testing.T, doc Object) Wire {
	t.Helper()
	raw, err := json.Marshal(Object{"Code": 200, "Msg": "ok", "Data": doc})
	if err != nil {
		t.Fatal(err)
	}
	return Wire{
		Endpoint:         ContractEndpointDetail,
		Method:           "POST",
		Path:             contractDetailPath,
		HTTP:             200,
		Raw:              raw,
		TransportOutcome: TransportOutcomeOK,
	}
}

func TestReceiptAmountBlankWriteRoundTripAndProtection(t *testing.T) {
	table := receiptAmountTestTable()
	intent := receiptAmountTestIntent(table, "18.50")
	first := EvaluateContract(StageFirst, intent, receiptAmountTestWire(t, receiptAmountTestDoc("", "")), nil)
	if len(first.Blockers) != 0 || !first.CanWriteDetail || !first.Rows[0].AllowMask[receiptAmountTestKey] {
		t.Fatalf("first blank receipt must be authorized: blockers=%+v rows=%+v", first.Blockers, first.Rows)
	}
	history := BuildPriorObservation(nil, first, nil)
	pre := EvaluateContract(StagePrePatch, intent, receiptAmountTestWire(t, receiptAmountTestDoc("", "")), &history)
	if len(pre.Blockers) != 0 || !pre.Rows[0].AllowMask[receiptAmountTestKey] {
		t.Fatalf("pre-patch blank receipt must remain authorized: blockers=%+v rows=%+v", pre.Blockers, pre.Rows)
	}
	plan := BuildDetailPatchRequest(intent, pre, &history)
	if plan.Skip || len(plan.Blockers) != 0 || plan.EffectiveSubset[101][receiptAmountTestKey] != "18.50" {
		t.Fatalf("4103 missing from detail patch: %+v", plan)
	}
	if encoded, err := json.Marshal(plan.RequestBody); err != nil || !containsText(encoded, receiptAmountTestKey) {
		t.Fatalf("4103 missing from patch body: %s", encoded)
	}
	history = BuildPriorObservation(&history, pre, plan.EffectiveSubset)
	post := EvaluateContract(StagePostPatch, intent, receiptAmountTestWire(t, receiptAmountTestDoc("18.50", "正常")), &history)
	if len(post.Blockers) != 0 || post.CanWriteDetail {
		t.Fatalf("post-patch receipt should confirm: blockers=%+v canWrite=%v", post.Blockers, post.CanWriteDetail)
	}
	history = BuildPriorObservation(&history, post, nil)
	final := EvaluateContract(StageFinal, intent, receiptAmountTestWire(t, receiptAmountTestDoc("18.50", "正常")), &history)
	if len(final.Blockers) != 0 || !final.CanAttach {
		t.Fatalf("final receipt should attach: blockers=%+v canAttach=%v", final.Blockers, final.CanAttach)
	}
	retry := BuildDetailPatchRequest(intent, pre, &history)
	if len(retry.Blockers) == 0 || !hasPatchBlocker(retry, "patch_write_already_consumed") {
		t.Fatalf("retry must not rebuild detail patch: %+v", retry)
	}
}

func TestReceiptAmountPostPatchDriftFreezes(t *testing.T) {
	table := receiptAmountTestTable()
	intent := receiptAmountTestIntent(table, "18.50")
	first := EvaluateContract(StageFirst, intent, receiptAmountTestWire(t, receiptAmountTestDoc("", "")), nil)
	history := BuildPriorObservation(nil, first, nil)
	pre := EvaluateContract(StagePrePatch, intent, receiptAmountTestWire(t, receiptAmountTestDoc("", "")), &history)
	plan := BuildDetailPatchRequest(intent, pre, &history)
	history = BuildPriorObservation(&history, pre, plan.EffectiveSubset)
	post := EvaluateContract(StagePostPatch, intent, receiptAmountTestWire(t, receiptAmountTestDoc("18.50", "正常")), &history)
	if len(post.Blockers) != 0 {
		t.Logf("post row=%+v", post.Rows[0])
		t.Fatalf("post-patch baseline should confirm: %+v", post.Blockers)
	}
	history = BuildPriorObservation(&history, post, nil)
	drift := EvaluateContract(StageFinal, intent, receiptAmountTestWire(t, receiptAmountTestDoc("18.51", "正常")), &history)
	if !hasBlockerCode(drift, "confirmed_cell_lost_or_drifted") && !hasBlockerCode(drift, "observed_cell_drifted") && !hasBlockerCode(drift, "receipt_amount_existing_conflict") {
		t.Fatalf("post-patch receipt drift was not frozen: %+v", drift.Blockers)
	}
}

func TestReceiptAmountExistingValuesFreezeAndSameValueSkips(t *testing.T) {
	table := receiptAmountTestTable()
	for _, tc := range []struct {
		name, observed string
		wantBlock      bool
	}{
		{name: "different", observed: "19.00", wantBlock: true},
		{name: "zero", observed: "0.00", wantBlock: true},
		{name: "same", observed: "18.50", wantBlock: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			intent := receiptAmountTestIntent(table, "18.50")
			first := EvaluateContract(StageFirst, intent, receiptAmountTestWire(t, receiptAmountTestDoc(tc.observed, "")), nil)
			if hasBlockerCode(first, "receipt_amount_existing_conflict") != tc.wantBlock {
				t.Fatalf("existing receipt protection mismatch: blockers=%+v", first.Blockers)
			}
			if tc.wantBlock {
				if first.CanWriteDetail || first.CanAttach {
					t.Fatalf("different existing receipt must deny writes: %+v", first)
				}
				return
			}
			history := BuildPriorObservation(nil, first, nil)
			plan := BuildDetailPatchRequest(intent, first, &history)
			if plan.EffectiveSubset[101][receiptAmountTestKey] != "" {
				t.Fatalf("same existing receipt must not be patched: %+v", plan)
			}
		})
	}
}

func TestReceiptAmountMissingNullInvalidAndLateBlankFreeze(t *testing.T) {
	table := receiptAmountTestTable()
	intent := receiptAmountTestIntent(table, "18.50")
	for _, tc := range []struct {
		name string
		row  Object
	}{
		{name: "missing", row: Object{}},
		{name: "null", row: Object{receiptAmountTestKey: nil}},
		{name: "invalid", row: Object{receiptAmountTestKey: "not-money"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := receiptAmountTestDoc("", "")
			row := Objects(doc["contractlist"])[0]
			if tc.name == "missing" {
				delete(row, receiptAmountTestKey)
			} else {
				row[receiptAmountTestKey] = tc.row[receiptAmountTestKey]
			}
			first := EvaluateContract(StageFirst, intent, receiptAmountTestWire(t, doc), nil)
			if first.CanAttach || first.CanWriteDetail {
				t.Fatalf("first %s receipt must freeze: %+v", tc.name, first)
			}
		})
	}
	first := EvaluateContract(StageFirst, intent, receiptAmountTestWire(t, receiptAmountTestDoc("", "")), nil)
	history := BuildPriorObservation(nil, first, nil)
	pre := EvaluateContract(StagePrePatch, intent, receiptAmountTestWire(t, receiptAmountTestDoc("", "")), &history)
	for _, stage := range []EvaluateStage{StagePostPatch, StagePreAddress, StageFinal} {
		missingDoc := receiptAmountTestDoc("", "正常")
		delete(Objects(missingDoc["contractlist"])[0], receiptAmountTestKey)
		for _, value := range []Object{missingDoc, receiptAmountTestDoc("", "正常")} {
			observed := EvaluateContract(stage, intent, receiptAmountTestWire(t, value), &history)
			if observed.CanAttach || observed.CanWriteDetail {
				t.Fatalf("late missing/blank at %s must freeze: %+v", stage, observed)
			}
		}
	}
	if plan := BuildDetailPatchRequest(intent, pre, &history); plan.EffectiveSubset[101][receiptAmountTestKey] != "18.50" {
		t.Fatalf("blank first read must retain write authorization: %+v", plan)
	}
}

func TestReceiptAmountAddReceiptRequiresPresentValidValue(t *testing.T) {
	table := receiptAmountTestTable()
	intent := receiptAmountTestIntent(table, "18.50")
	for _, tc := range []struct {
		name  string
		value any
		state string
	}{
		{name: "missing"},
		{name: "null", value: nil},
		{name: "invalid", value: "not-money"},
		{name: "blank", value: "", state: ""},
		{name: "existing-conflict", value: "19.00", state: "receipt_amount_existing_conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := receiptAmountTestDoc("", "")
			row := Objects(doc["contractlist"])[0]
			if tc.name == "missing" {
				delete(row, receiptAmountTestKey)
			} else {
				row[receiptAmountTestKey] = tc.value
			}
			wire := receiptAmountTestWire(t, doc)
			wire.Endpoint = ContractEndpointAdd
			wire.Path = contractAddPath
			obs := EvaluateContract(StageReceipt, intent, wire, nil)
			if hasBlockerCode(obs, tc.state) != (tc.state != "") {
				t.Fatalf("receipt amount add guard mismatch: %+v", obs.Blockers)
			}
			if tc.name == "blank" && len(obs.Blockers) != 0 {
				t.Fatalf("explicit blank receipt should remain writable later: %+v", obs.Blockers)
			}
		})
	}
}

func TestAuxiliaryFieldsBlankFirstReadArePatchedAndConfirmed(t *testing.T) {
	table := BuildEndpointFieldTable(
		Object{"detail_unit": "UnitName", "detail_price": "priceAfterTax", "detail_total": "Money1", "detail_discount": "concessions"},
		Object{},
		Object{
			"business_type":      contractBusiness,
			"receipt_amount":     receiptAmountTestKey,
			"auxiliary_unit":     "AssistUnit",
			"auxiliary_quantity": "AssistNum",
		},
		Object{},
	)
	line := FrozenLineIntent{
		SnapshotIndex:      0,
		ProductID:          1,
		Code:               "A",
		Name:               "商品A",
		UnitName:           "件",
		ExpectedUnitID:     359,
		QuantityHundredths: 100,
		PriceCents:         1000,
		GrossCents:         1000,
		NetCents:           1000,
		InvoiceType:        "增值税专用发票",
		AuxiliaryUnit:      "369",
		AuxiliaryUnitName:  "包",
		AuxiliaryQuantity:  "1.000000",
		TargetBusinessType: "正常",
		TargetFields: map[string]string{
			contractBusiness:     "正常",
			receiptAmountTestKey: "10.00",
		},
	}
	intent := makePureTestIntent(table, []FrozenLineIntent{line}, 1000, 0)
	doc := receiptAmountTestDoc("", "")
	row := Objects(doc["contractlist"])[0]
	row["AssistUnit"] = 0
	row["AssistNum"] = "0.000000"
	first := EvaluateContract(StageFirst, intent, receiptAmountTestWire(t, doc), nil)
	if len(first.Blockers) != 0 || !first.CanWriteDetail {
		t.Fatalf("blank auxiliary fields must remain patchable: blockers=%+v rows=%+v", first.Blockers, first.Rows)
	}
	history := BuildPriorObservation(nil, first, nil)
	pre := EvaluateContract(StagePrePatch, intent, receiptAmountTestWire(t, doc), &history)
	if len(pre.Blockers) != 0 || !pre.CanWriteDetail {
		t.Fatalf("pre-patch auxiliary fields must remain patchable: blockers=%+v rows=%+v", pre.Blockers, pre.Rows)
	}
	plan := BuildDetailPatchRequest(intent, pre, &history)
	fields := plan.EffectiveSubset[101]
	if plan.Skip || len(plan.Blockers) != 0 || fields["AssistUnit"] != "369" || fields["AssistNum"] != "1.000000" || fields[receiptAmountTestKey] != "10.00" {
		t.Fatalf("auxiliary fields missing from detail patch: %+v", plan)
	}
	for _, observed := range []ObservedRow{first.Rows[0], pre.Rows[0]} {
		for key, value := range fields {
			if target := fillablePlanTarget(intent, observed, key); target != value {
				t.Fatalf("write gate target for %s = %q, planned %q", key, target, value)
			}
		}
	}
	if encoded, err := json.Marshal(plan.RequestBody); err != nil || !containsText(encoded, "AssistUnit") || !containsText(encoded, "AssistNum") {
		t.Fatalf("auxiliary fields missing from patch body: %s", encoded)
	}
	history = BuildPriorObservation(&history, pre, plan.EffectiveSubset)
	postDoc := receiptAmountTestDoc("10.00", "正常")
	postRow := Objects(postDoc["contractlist"])[0]
	// Real detail reads return the configured auxiliary unit display name.
	postRow["AssistUnit"] = "包"
	postRow["AssistNum"] = "1.000000"
	post := EvaluateContract(StagePostPatch, intent, receiptAmountTestWire(t, postDoc), &history)
	if len(post.Blockers) != 0 {
		t.Fatalf("post-patch auxiliary fields should confirm: %+v", post.Blockers)
	}
	history = BuildPriorObservation(&history, post, nil)
	final := EvaluateContract(StageFinal, intent, receiptAmountTestWire(t, postDoc), &history)
	if len(final.Blockers) != 0 || !final.CanAttach {
		t.Fatalf("final auxiliary fields should attach: blockers=%+v canAttach=%v", final.Blockers, final.CanAttach)
	}
}

func TestContractConfigOldMappingFillsNewDefaultsButPreservesExplicitValues(t *testing.T) {
	raw, err := json.Marshal(Object{
		"sort_name": "产品销售", "status_name": "生效执行中", "currency": "人民币",
		"payment_status": 0, "payback_mode": 1, "invoice_status": 3, "invoice_mode": 2,
		"detail_total": "Money1", "detail_price": "priceAfterTax",
		"detail_fields": Object{
			"business_type":  contractBusiness,
			"auxiliary_unit": "CustomAssistUnit",
			"receipt_amount": "CustomReceipt",
		},
		"invoice_options": []Object{{"name": "模拟", "label": "模拟", "api_name": "模拟", "rate": 0}},
	})
	if err != nil {
		t.Fatal(err)
	}
	service, err := contractConfigure(map[string]string{
		"ZHIBANG_CONTRACT_LIST_FIELDS": "{\"number\":\"htbh\",\"customer\":\"CompanyName\",\"id\":\"ord\"}",
		"ZHIBANG_CONTRACT_WRITE":       string(raw),
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if service.fields["auxiliary_unit"] != "CustomAssistUnit" || service.fields["receipt_amount"] != "CustomReceipt" {
		t.Fatalf("explicit mappings overwritten: %+v", service.fields)
	}
	if service.fields["auxiliary_quantity"] != "AssistNum" || service.fields["discounted_unit_price"] != "sysIcusIInheritIdIidI4955" || service.fields["discounted_total"] != "sysIcusIInheritIdIidI4962" {
		t.Fatalf("old mapping did not fill defaults: %+v", service.fields)
	}
}

func TestReceiptAuxiliaryZeroAndSnapshotSchema(t *testing.T) {
	for _, raw := range []any{int64(0), json.Number("0"), "0", "0.000000", ""} {
		id, state, errMsg := readAliasAuxiliaryID(Object{"AssistUnit": raw}, "AssistUnit")
		if id != 0 || state != FieldStateZero || errMsg != "" {
			t.Fatalf("zero auxiliary unit should mean no auxiliary unit: raw=%v id=%d state=%s err=%q", raw, id, state, errMsg)
		}
	}
	line := Object{
		"product_id": int64(1), "code": "A", "name": "商品A", "unit": "箱", "unit_id": int64(1),
		"quantity": int64(10), "price_cents": int64(1000), "gift": false, "contract_auxiliary_unit_id": int64(6),
		"contract_auxiliary_unit": "件", "contract_auxiliary_quantity": "14.127907",
	}
	expectedSnapshot := Object{"customer_name": "客户", "zhibang_name": "客户", "address": "地址", "rebate_bps": int64(0), "total_cents": int64(1000), "lines": []any{line}}
	body, err := json.Marshal(Object{"request_id": "00000000-0000-0000-0000-000000000001", "customer_id": int64(1), "items": []any{}, "expected": expectedSnapshot})
	if err != nil {
		t.Fatal(err)
	}
	var input orderInput
	if err := extractBody(body, wireOrder, &input); err != nil {
		t.Fatalf("expected snapshot schema rejected auxiliary values: %v", err)
	}
	decoded := Objects(Obj(input.Expected)["lines"])[0]
	if Int(decoded["contract_auxiliary_unit_id"]) != 6 || Str(decoded["contract_auxiliary_unit"]) != "件" || Str(decoded["contract_auxiliary_quantity"]) != "14.127907" {
		t.Fatalf("auxiliary snapshot fields did not round-trip: %+v", decoded)
	}
	err = extractBody([]byte(`{"request_id":"00000000-0000-0000-0000-000000000001","customer_id":1,"items":[],"expected":{"customer_name":"客户","zhibang_name":"客户","address":"地址","rebate_bps":0,"total_cents":1000,"lines":[{"product_id":1,"code":"A","name":"商品A","unit":"箱","quantity":10,"price_cents":1000,"gift":false}]}}`), wireOrder, &input)
	if err != nil || len(Objects(Obj(input.Expected)["lines"])) != 1 {
		t.Fatalf("legacy order snapshot rejected after schema extension: %v %+v", err, input.Expected)
	}
}

func containsText(value []byte, text string) bool {
	return string(value) != "" && strings.Contains(string(value), text)
}

func hasPatchBlocker(plan DetailPatchPlan, code string) bool {
	for _, blocker := range plan.Blockers {
		if blocker.Code == code {
			return true
		}
	}
	return false
}
