package sales

import (
	"encoding/json"
	"strings"
	"testing"
)

func makePureTestTable(withRowAmounts map[string]EndpointAmountSemantics) EndpointFieldTable {
	table := BuildEndpointFieldTable(
		Object{
			"detail_unit":     "UnitName",
			"detail_price":    "priceAfterTax",
			"detail_total":    "Money1",
			"detail_discount": "concessions",
			"detail_tax_rate": "TaxRate",
		},
		Object{"department": "Department"},
		Object{
			"warehouse":       "Warehouse",
			"points":          "Points",
			"business_type":   contractBusiness,
			"discount_policy": contractDiscount,
			"freight_unit":    "F1",
			"freight_total":   "F2",
			"rebate_unit":     "R1",
			"rebate_total":    "R2",
			"receipt_amount":  "sysIcusIInheritIdIidI4103",
		},
		Object{
			"rebate_amount": "!B__SysCusmf_1",
			"gift_summary":  "!B__SysCusmf_2",
		},
	)
	if len(withRowAmounts) > 0 {
		table.RowAmountSemantics = withRowAmounts
	}
	return table
}

func makePureTestIntent(table EndpointFieldTable, lines []FrozenLineIntent, totalCents int64, verifiedCustID int64) FrozenIntent {
	hasSplit := false
	for _, line := range lines {
		if line.IsSplit {
			hasSplit = true
		}
	}
	return FrozenIntent{
		ProtocolVersion:   1,
		Instance:          "test-inst",
		OrderID:           "ord-1",
		OrderNumber:       "SO-1",
		ReturnRevision:    0,
		Attempt:           1,
		MappingVersion:    table.MappingVersion,
		SnapshotDigest:    "snap-digest",
		PayloadDigest:     "payload-digest",
		CandidateOrd:      7,
		ExpectedRemoteOrd: 7,
		Customer: FrozenCustomerIdentity{
			LocalCustomerID:          1,
			CustomerName:             "客户",
			TrustedRemoteCustomerID:  verifiedCustID,
			RemoteCustomerIDVerified: verifiedCustID > 0,
			AllowMissingRemoteID:     true,
		},
		Header: FrozenHeaderIntent{
			HTId:        "SO-1",
			CompanyName: "客户",
			TotalCents:  totalCents,
			InvoiceMode: "2",
			PolicyFields: map[string]string{
				"rebate_amount": "0.00",
				"gift_summary":  "无搭赠",
			},
		},
		Lines:                 lines,
		FieldTable:            table,
		HasSplitLines:         hasSplit,
		HasMappedDetailFields: len(table.RowCustomFields) > 0,
	}
}

func makeDetailWireFromObject(t *testing.T, doc Object) Wire {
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

func makeBaseDetailDoc(rows []Object, total string) Object {
	return Object{
		"Ord":            7,
		"Htid":           "SO-1",
		"CompanyName":    "客户",
		"InvoiceMode":    2,
		"Money1":         total,
		"!B__SysCusmf_1": "0.00",
		"!B__SysCusmf_2": "无搭赠",
		"contractlist":   rows,
	}
}

func hasBlockerCode(obs Observation, code string) bool {
	for _, b := range obs.Blockers {
		if b.Code == code {
			return true
		}
	}
	return false
}

func hasWarningCode(obs Observation, code string) bool {
	for _, w := range obs.Warnings {
		if w.Code == code {
			return true
		}
	}
	return false
}

func TestEvaluateContractPositiveControlFullPipeline(t *testing.T) {
	table := makePureTestTable(nil)
	lines := []FrozenLineIntent{
		{
			SnapshotIndex:      0,
			ProductID:          1,
			Code:               "001",
			Name:               "商品A",
			Warehouse:          "01",
			UnitName:           "件",
			QuantityHundredths: 100,
			PriceCents:         1650,
			GrossCents:         1650,
			DiscountCents:      100,
			NetCents:           1550,
			InvoiceType:        "增值税专用发票",
			TargetBusinessType: "正常",
			TargetFields:       map[string]string{"R2": "1.00"},
		},
		{
			SnapshotIndex:      1,
			ProductID:          1,
			Code:               "001",
			Name:               "商品A",
			Warehouse:          "1",
			UnitName:           "件",
			QuantityHundredths: 100,
			PriceCents:         1650,
			GrossCents:         1650,
			DiscountCents:      200,
			NetCents:           1450,
			InvoiceType:        "增值税专用发票",
			TargetBusinessType: "促销",
			TargetFields:       map[string]string{"R2": "2.00"},
		},
	}
	intent := makePureTestIntent(table, lines, 3000, 88)
	intent.Header.DiscountCents = 300

	// StageReceipt: Code=200 without Data -> no blockers, no Binding, no write/attach.
	receiptWire := Wire{
		Endpoint:         ContractEndpointAdd,
		HTTP:             200,
		Raw:              []byte(`{"Code":200,"Msg":"ok"}`),
		TransportOutcome: TransportOutcomeOK,
	}
	recObs := EvaluateContract(StageReceipt, intent, receiptWire, nil)
	if len(recObs.Blockers) != 0 || recObs.Binding != nil || recObs.CanWriteDetail || recObs.CanAttach {
		t.Fatalf("unexpected receipt obs: %+v", recObs)
	}
	prior := BuildPriorObservation(nil, recObs, nil)

	// StageFirst: detail rows in reversed arbitrary order; warehouse "01" vs "1" preserves leading zeros;
	// R2 is missing (absent key MUST NOT be authorized for write), 4102 is explicit "" (authorized).
	firstDoc := makeBaseDetailDoc([]Object{
		{"Ord": 7, "Id": 99, "Order1": "001", "UnitName": "件", "Unit": "359", "num1": "1.00", "priceAfterTax": "16.50", "concessions": "2.00", "InvoiceType": "增值税专用发票", "Intro": "", "Warehouse": "1", "IsGift": "否", contractBusiness: ""},
		{"Ord": 7, "Id": 101, "Order1": "001", "UnitName": "件", "Unit": "359", "num1": "1.00", "priceAfterTax": "16.50", "concessions": "1.00", "InvoiceType": "增值税专用发票", "Intro": "", "Warehouse": "01", "IsGift": "否", contractBusiness: ""},
	}, "30.00")
	firstDoc["CompanyId"] = 88
	firstObs := EvaluateContract(StageFirst, intent, makeDetailWireFromObject(t, firstDoc), &prior)
	if len(firstObs.Blockers) > 0 || firstObs.Binding == nil || !firstObs.CanWriteDetail || firstObs.CanAttach {
		t.Fatalf("stage first failed: blockers=%+v binding=%+v", firstObs.Blockers, firstObs.Binding)
	}
	if firstObs.Binding.IndexToRowID[0] != 101 || firstObs.Binding.IndexToRowID[1] != 99 {
		t.Fatalf("wrong leading-zero binding: %+v", firstObs.Binding)
	}
	prior = BuildPriorObservation(&prior, firstObs, nil)

	// BuildDetailPatchRequest: ONLY explicit-blank 4102 authorized; absent R2 omitted; zero 4637.
	plan := BuildDetailPatchRequest(intent, firstObs, &prior)
	if plan.Skip || len(plan.Blockers) > 0 || len(plan.Rows) != 2 {
		t.Fatalf("unexpected patch plan: %+v", plan)
	}
	encodedPlan, _ := json.Marshal(plan.RequestBody)
	if strings.Contains(string(encodedPlan), "R2") || strings.Contains(string(encodedPlan), contractBase) {
		t.Fatalf("unauthorized or 4637 key leaked into patch request: %s", encodedPlan)
	}
	if plan.EffectiveSubset[101][contractBusiness] != "正常" || plan.EffectiveSubset[99][contractBusiness] != "促销" {
		t.Fatalf("wrong effective subset: %+v", plan.EffectiveSubset)
	}

	// InterpretDetailPatchReceipt: ok=true & saved=true.
	patchRes := InterpretDetailPatchReceipt(intent, plan, Wire{
		Endpoint:         ContractEndpointDetailPatch,
		HTTP:             200,
		Raw:              []byte(`{"ok":true,"report":{"saved":true,"notes":[]}}`),
		TransportOutcome: TransportOutcomeOK,
	})
	if !patchRes.Saved || patchRes.Uncertain || len(patchRes.Blockers) > 0 {
		t.Fatalf("unexpected patch receipt result: %+v", patchRes)
	}
	prior = BuildPriorObservation(&prior, firstObs, plan.EffectiveSubset)

	// StagePostPatch -> confirms 4102 values & locks them.
	postDoc := makeBaseDetailDoc([]Object{
		{"Ord": 7, "Id": 101, "Order1": "001", "UnitName": "件", "Unit": "359", "num1": "1.00", "priceAfterTax": "16.50", "concessions": "1.00", "InvoiceType": "增值税专用发票", "Intro": "", "Warehouse": "01", "IsGift": "否", contractBusiness: "正常"},
		{"Ord": 7, "Id": 99, "Order1": "001", "UnitName": "件", "Unit": "359", "num1": "1.00", "priceAfterTax": "16.50", "concessions": "2.00", "InvoiceType": "增值税专用发票", "Intro": "", "Warehouse": "1", "IsGift": "否", contractBusiness: "促销"},
	}, "30.00")
	postDoc["CompanyId"] = 88
	postObs := EvaluateContract(StagePostPatch, intent, makeDetailWireFromObject(t, postDoc), &prior)
	if len(postObs.Blockers) > 0 || postObs.CanAttach || postObs.CanWriteDetail {
		t.Fatalf("post-patch failed: %+v", postObs.Blockers)
	}
	prior = BuildPriorObservation(&prior, postObs, nil)
	if prior.LockedCells[101][contractBusiness] != "正常" || prior.LockedCells[99][contractBusiness] != "促销" {
		t.Fatalf("confirmed 4102 cells were not locked: %+v", prior.LockedCells)
	}

	// StageFinal -> CanAttach=true with R2 missing warning (ordinary advisory column).
	finalObs := EvaluateContract(StageFinal, intent, makeDetailWireFromObject(t, postDoc), &prior)
	if len(finalObs.Blockers) > 0 || !finalObs.CanAttach {
		t.Fatalf("final stage should allow attach: blockers=%+v canAttach=%v", finalObs.Blockers, finalObs.CanAttach)
	}
	if !hasWarningCode(finalObs, "detail_field_missing") {
		t.Fatalf("expected missing R2 advisory warning, got %+v", finalObs.Warnings)
	}
}

func TestEvaluateContractOrdinaryRow4102ConfirmedThenLostOrClearedMustFreeze(t *testing.T) {
	// Once an ordinary (non-split) row's 4102 is confirmed as target (e.g. "正常"),
	// any subsequent stage where 4102 becomes blank, missing, null, 0, or opposite ("促销")
	// MUST emit a FatalFreeze blocker & Delta conflict, NEVER downgrade to initial unconfirmed missing warning.
	table := makePureTestTable(nil)
	lines := []FrozenLineIntent{
		{
			SnapshotIndex:      0,
			ProductID:          1,
			Code:               "A",
			Name:               "A",
			UnitName:           "件",
			QuantityHundredths: 200,
			PriceCents:         1500,
			GrossCents:         3000,
			NetCents:           3000,
			InvoiceType:        "增值税专用发票",
			IsSplit:            false,
			TargetBusinessType: "正常",
		},
	}
	intent := makePureTestIntent(table, lines, 3000, 0)

	// Subtest 1: Opposite value on first read (ordinary row target="正常", observed="促销") MUST freeze.
	t.Run("ordinary_opposite_on_first_read_freezes", func(t *testing.T) {
		doc := makeBaseDetailDoc([]Object{
			{"Ord": 7, "Id": 101, "Order1": "A", "UnitName": "件", "Unit": "359", "num1": "2.00", "priceAfterTax": "15.00", "concessions": "0.00", "InvoiceType": "增值税专用发票", "Intro": "", "IsGift": "否", contractBusiness: "促销"},
		}, "30.00")
		obs := EvaluateContract(StageFirst, intent, makeDetailWireFromObject(t, doc), nil)
		if !hasBlockerCode(obs, "category_conflict") || obs.CanWriteDetail || obs.CanAttach || !obs.Delta.HasConflicts || !obs.Deny.BlockAllWrites {
			t.Fatalf("expected fatal freeze on ordinary opposite 4102, got blockers=%+v deny=%+v delta=%+v", obs.Blockers, obs.Deny, obs.Delta)
		}
	})

	// Subtest 2: Blank on first read -> confirmed "正常" on post-patch -> cleared/missing/null/0/opposite on pre-address or final MUST freeze!
	firstDoc := makeBaseDetailDoc([]Object{
		{"Ord": 7, "Id": 101, "Order1": "A", "UnitName": "件", "Unit": "359", "num1": "2.00", "priceAfterTax": "15.00", "concessions": "0.00", "InvoiceType": "增值税专用发票", "Intro": "", "IsGift": "否", contractBusiness: ""},
	}, "30.00")
	firstObs := EvaluateContract(StageFirst, intent, makeDetailWireFromObject(t, firstDoc), nil)
	if len(firstObs.Blockers) > 0 || !firstObs.CanWriteDetail {
		t.Fatalf("first read failed: %+v", firstObs.Blockers)
	}
	prior := BuildPriorObservation(nil, firstObs, nil)

	postDoc := makeBaseDetailDoc([]Object{
		{"Ord": 7, "Id": 101, "Order1": "A", "UnitName": "件", "Unit": "359", "num1": "2.00", "priceAfterTax": "15.00", "concessions": "0.00", "InvoiceType": "增值税专用发票", "Intro": "", "IsGift": "否", contractBusiness: "正常"},
	}, "30.00")
	postObs := EvaluateContract(StagePostPatch, intent, makeDetailWireFromObject(t, postDoc), &prior)
	if len(postObs.Blockers) > 0 {
		t.Fatalf("post patch failed: %+v", postObs.Blockers)
	}
	confirmedPrior := BuildPriorObservation(&prior, postObs, nil)
	if confirmedPrior.LockedCells[101][contractBusiness] != "正常" {
		t.Fatalf("expected 4102 locked after confirmation: %+v", confirmedPrior.LockedCells)
	}

	for _, tc := range []struct {
		name  string
		stage EvaluateStage
		mut   func(row Object)
	}{
		{"cleared_to_blank_pre_address", StagePreAddress, func(r Object) { r[contractBusiness] = "" }},
		{"cleared_to_blank_final", StageFinal, func(r Object) { r[contractBusiness] = "" }},
		{"deleted_missing_pre_address", StagePreAddress, func(r Object) { delete(r, contractBusiness) }},
		{"deleted_missing_final", StageFinal, func(r Object) { delete(r, contractBusiness) }},
		{"set_null_final", StageFinal, func(r Object) { r[contractBusiness] = nil }},
		{"set_zero_final", StageFinal, func(r Object) { r[contractBusiness] = 0 }},
		{"changed_to_promo_final", StageFinal, func(r Object) { r[contractBusiness] = "促销" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := Object{"Ord": 7, "Id": 101, "Order1": "A", "UnitName": "件", "Unit": "359", "num1": "2.00", "priceAfterTax": "15.00", "concessions": "0.00", "InvoiceType": "增值税专用发票", "Intro": "", "IsGift": "否", contractBusiness: "正常"}
			tc.mut(row)
			obs := EvaluateContract(tc.stage, intent, makeDetailWireFromObject(t, makeBaseDetailDoc([]Object{row}, "30.00")), &confirmedPrior)
			if !hasBlockerCode(obs, "confirmed_cell_lost_or_drifted") {
				t.Fatalf("expected confirmed_cell_lost_or_drifted blocker, got blockers=%+v warnings=%+v", obs.Blockers, obs.Warnings)
			}
			if obs.CanAttach || obs.CanWriteDetail || !obs.Delta.HasConflicts || !obs.Deny.BlockAllWrites {
				t.Fatalf("must freeze and deny writes/attach: canAttach=%v canWrite=%v delta=%+v deny=%+v", obs.CanAttach, obs.CanWriteDetail, obs.Delta, obs.Deny)
			}
			if hasWarningCode(obs, "detail_field_missing") || hasWarningCode(obs, "business_type_unconfirmed") {
				t.Fatalf("must NOT downgrade confirmed loss to unconfirmed warning: %+v", obs.Warnings)
			}
			// Monotonic freeze: even if a later read restores "正常", feeding this observation back into Prior MUST stay frozen!
			frozenPrior := BuildPriorObservation(&confirmedPrior, obs, nil)
			restored := EvaluateContract(StageFinal, intent, makeDetailWireFromObject(t, postDoc), &frozenPrior)
			if len(restored.Blockers) == 0 || restored.CanAttach || restored.CanWriteDetail || !restored.Deny.BlockAllWrites {
				t.Fatalf("monotonic freeze violated after remote restored: %+v", restored)
			}
		})
	}

	// Subtest 3: Contrast positive control — never-confirmed missing 4102 on ordinary row stays warning (0 writes, CanAttach=true).
	t.Run("never_confirmed_missing_ordinary_stays_warning", func(t *testing.T) {
		missingDoc := makeBaseDetailDoc([]Object{
			{"Ord": 7, "Id": 101, "Order1": "A", "UnitName": "件", "Unit": "359", "num1": "2.00", "priceAfterTax": "15.00", "concessions": "0.00", "InvoiceType": "增值税专用发票", "Intro": "", "IsGift": "否"},
		}, "30.00")
		f := EvaluateContract(StageFirst, intent, makeDetailWireFromObject(t, missingDoc), nil)
		if len(f.Blockers) > 0 || f.CanWriteDetail {
			t.Fatalf("missing key on first read must not block ordinary and must deny write: %+v", f)
		}
		p := BuildPriorObservation(nil, f, nil)
		plan := BuildDetailPatchRequest(intent, f, &p)
		if !plan.Skip {
			t.Fatalf("absent key must produce Skip=true plan: %+v", plan)
		}
		fin := EvaluateContract(StageFinal, intent, makeDetailWireFromObject(t, missingDoc), &p)
		if len(fin.Blockers) > 0 || !fin.CanAttach || !hasWarningCode(fin, "detail_field_missing") {
			t.Fatalf("never-confirmed missing ordinary row should warn and allow attach: blockers=%+v warnings=%+v canAttach=%v", fin.Blockers, fin.Warnings, fin.CanAttach)
		}
	})
}

func TestEvaluateContractMissingBaselineAndTamperedBindingRejected(t *testing.T) {
	table := makePureTestTable(nil)
	lines := []FrozenLineIntent{
		{SnapshotIndex: 0, Code: "A", UnitName: "件", QuantityHundredths: 200, PriceCents: 1500, GrossCents: 3000, NetCents: 3000, InvoiceType: "增值税专用发票", TargetBusinessType: "正常"},
	}
	intent := makePureTestIntent(table, lines, 3000, 0)
	doc := makeBaseDetailDoc([]Object{
		{"Ord": 7, "Id": 101, "Order1": "A", "UnitName": "件", "Unit": "359", "num1": "2.00", "priceAfterTax": "15.00", "concessions": "0.00", "InvoiceType": "增值税专用发票", "Intro": "", "IsGift": "否", contractBusiness: "正常"},
	}, "30.00")
	wire := makeDetailWireFromObject(t, doc)

	for _, stage := range []EvaluateStage{StagePrePatch, StagePostPatch, StagePreAddress, StageFinal} {
		obs := EvaluateContract(stage, intent, wire, nil)
		if !hasBlockerCode(obs, "missing_first_read_baseline") || obs.CanAttach || obs.CanWriteDetail || obs.Binding != nil {
			t.Fatalf("stage %s without baseline must fail closed: %+v", stage, obs.Blockers)
		}
	}

	firstObs := EvaluateContract(StageFirst, intent, wire, nil)
	if firstObs.Binding == nil {
		t.Fatalf("expected valid binding: %+v", firstObs.Blockers)
	}
	prior := BuildPriorObservation(nil, firstObs, nil)

	// Tampered digest.
	tampered := prior
	bCopy := *cloneBinding(prior.Binding)
	bCopy.Digest = "0000tampered"
	tampered.Binding = &bCopy
	if obs := EvaluateContract(StageFinal, intent, wire, &tampered); !hasBlockerCode(obs, "invalid_prior_binding") || obs.CanAttach {
		t.Fatalf("tampered binding digest accepted: %+v", obs.Blockers)
	}

	// Wrong attempt.
	wrongAttempt := prior
	bAtt := *cloneBinding(prior.Binding)
	bAtt.Attempt = 99
	bAtt.Digest = ComputeBindingDigest(bAtt)
	wrongAttempt.Binding = &bAtt
	if obs := EvaluateContract(StageFinal, intent, wire, &wrongAttempt); !hasBlockerCode(obs, "invalid_prior_binding") || obs.CanAttach {
		t.Fatalf("wrong attempt binding accepted: %+v", obs.Blockers)
	}

	// Wrong mapping version.
	wrongMap := prior
	bMap := *cloneBinding(prior.Binding)
	bMap.MappingVersion = "other-map"
	bMap.Digest = ComputeBindingDigest(bMap)
	wrongMap.Binding = &bMap
	if obs := EvaluateContract(StageFinal, intent, wire, &wrongMap); !hasBlockerCode(obs, "invalid_prior_binding") || obs.CanAttach {
		t.Fatalf("wrong mapping version binding accepted: %+v", obs.Blockers)
	}

	// Missing FirstReadRows.
	noRows := prior
	noRows.FirstReadRows = nil
	if obs := EvaluateContract(StageFinal, intent, wire, &noRows); !hasBlockerCode(obs, "missing_first_read_rows") || obs.CanAttach {
		t.Fatalf("missing first read rows accepted: %+v", obs.Blockers)
	}
}

func TestEvaluateContractDuplicateKeysAliasesAndMalformedWire(t *testing.T) {
	table := makePureTestTable(nil)
	lines := []FrozenLineIntent{
		{SnapshotIndex: 0, Code: "A", UnitName: "件", QuantityHundredths: 200, PriceCents: 1500, GrossCents: 3000, NetCents: 3000, InvoiceType: "增值税专用发票", TargetBusinessType: "正常"},
	}
	intent := makePureTestIntent(table, lines, 3000, 0)

	cases := []struct {
		name string
		wire Wire
	}{
		{
			name: "duplicate_header_ord",
			wire: Wire{
				Endpoint: ContractEndpointDetail, HTTP: 200, TransportOutcome: TransportOutcomeOK,
				Raw: []byte(`{"Code":200,"Data":{"Ord":99,"Ord":7,"Htid":"SO-1","CompanyName":"客户","Money1":"30.00","contractlist":[{"Id":1,"Order1":"A","UnitName":"件","num1":"2.00","priceAfterTax":"15.00"}]}}`),
			},
		},
		{
			name: "duplicate_nested_json_data_string",
			wire: Wire{
				Endpoint: ContractEndpointDetail, HTTP: 200, TransportOutcome: TransportOutcomeOK,
				Raw: []byte(`{"Code":200,"Data":"{\"Ord\":99,\"Ord\":7,\"Htid\":\"SO-1\"}"}`),
			},
		},
		{
			name: "duplicate_nested_contractlist_string",
			wire: Wire{
				Endpoint: ContractEndpointDetail, HTTP: 200, TransportOutcome: TransportOutcomeOK,
				Raw: []byte(`{"Code":200,"Data":{"Ord":7,"Htid":"SO-1","CompanyName":"客户","InvoiceMode":2,"Money1":"30.00","!B__SysCusmf_1":"0.00","!B__SysCusmf_2":"无搭赠","contractlist":"[{\"Id\":1,\"Id\":2,\"Order1\":\"A\"}]"}}`),
			},
		},
		{
			name: "invalid_utf8",
			wire: Wire{
				Endpoint: ContractEndpointDetail, HTTP: 200, TransportOutcome: TransportOutcomeOK,
				Raw: []byte{0xff, 0xfe, '{', '}'},
			},
		},
		{
			name: "trailing_second_json_doc",
			wire: Wire{
				Endpoint: ContractEndpointDetail, HTTP: 200, TransportOutcome: TransportOutcomeOK,
				Raw: []byte(`{"Code":200,"Data":{}}{"extra":1}`),
			},
		},
		{
			name: "truncated_wire",
			wire: Wire{
				Endpoint: ContractEndpointDetail, HTTP: 200, TransportOutcome: TransportOutcomeOK, Truncated: true,
				Raw: []byte(`{"Code":200,"Data":{}}`),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			obs := EvaluateContract(StageFirst, intent, tc.wire, nil)
			if len(obs.Blockers) == 0 || obs.CanWriteDetail || obs.CanAttach || !obs.Deny.BlockAllWrites {
				t.Fatalf("case %s should block: %+v", tc.name, obs)
			}
		})
	}

	// Alias conflicts: header Id vs Ord, row Id vs id, concessions vs Concessions, IsGift vs isGift, unproven CompanyId.
	aliasCases := []struct {
		name string
		mut  func(doc Object, row Object)
	}{
		{"header_id_ord_conflict", func(doc, row Object) { doc["Id"] = 999 }},
		{"unproven_customer_id", func(doc, row Object) { doc["CompanyId"] = 999 }},
		{"row_id_alias_conflict", func(doc, row Object) { row["id"] = 999 }},
		{"row_concessions_alias_conflict", func(doc, row Object) { row["Concessions"] = "5.00" }},
		{"row_isgift_alias_conflict", func(doc, row Object) { row["isGift"] = "是" }},
		{"rows_key_alias_conflict", func(doc, row Object) { doc["contractList"] = []Object{row} }},
	}
	for _, tc := range aliasCases {
		t.Run(tc.name, func(t *testing.T) {
			row := Object{"Ord": 7, "Id": 101, "Order1": "A", "UnitName": "件", "Unit": "359", "num1": "2.00", "priceAfterTax": "15.00", "concessions": "0.00", "InvoiceType": "增值税专用发票", "Intro": "", "IsGift": "否", contractBusiness: ""}
			doc := makeBaseDetailDoc([]Object{row}, "30.00")
			tc.mut(doc, row)
			obs := EvaluateContract(StageFirst, intent, makeDetailWireFromObject(t, doc), nil)
			if len(obs.Blockers) == 0 || obs.CanWriteDetail || obs.CanAttach {
				t.Fatalf("alias conflict %s should block: %+v", tc.name, obs)
			}
		})
	}
}

func TestEvaluateContractEndpointIsolatedAmountSemanticsAndConcessions(t *testing.T) {
	baseLine := FrozenLineIntent{
		SnapshotIndex: 0, Code: "A", UnitName: "件", QuantityHundredths: 100, PriceCents: 1650,
		GrossCents: 1650, DiscountCents: 100, NetCents: 1550, InvoiceType: "增值税专用发票", TargetBusinessType: "正常",
	}

	t.Run("unknown_money1_rejected", func(t *testing.T) {
		table := makePureTestTable(nil)
		intent := makePureTestIntent(table, []FrozenLineIntent{baseLine}, 1550, 0)
		intent.Header.DiscountCents = 100
		doc := makeBaseDetailDoc([]Object{
			{"Ord": 7, "Id": 101, "Order1": "A", "UnitName": "件", "num1": "1.00", "priceAfterTax": "16.50", "concessions": "1.00", "money1": "16.50", "InvoiceType": "增值税专用发票", "Intro": "", contractBusiness: ""},
		}, "15.50")
		obs := EvaluateContract(StageFirst, intent, makeDetailWireFromObject(t, doc), nil)
		if !hasBlockerCode(obs, "row_amount_semantics_unknown") {
			t.Fatalf("expected unknown amount semantics blocker, got %+v", obs.Blockers)
		}
	})

	t.Run("cross_endpoint_modify_unit_price_rejected", func(t *testing.T) {
		table := makePureTestTable(map[string]EndpointAmountSemantics{"money1": AmountSemanticsModifyRowUnitPrice})
		intent := makePureTestIntent(table, []FrozenLineIntent{baseLine}, 1550, 0)
		intent.Header.DiscountCents = 100
		doc := makeBaseDetailDoc([]Object{
			{"Ord": 7, "Id": 101, "Order1": "A", "UnitName": "件", "num1": "1.00", "priceAfterTax": "16.50", "concessions": "1.00", "money1": "16.50", "InvoiceType": "增值税专用发票", "Intro": "", contractBusiness: ""},
		}, "15.50")
		obs := EvaluateContract(StageFirst, intent, makeDetailWireFromObject(t, doc), nil)
		if !hasBlockerCode(obs, "row_amount_cross_endpoint") {
			t.Fatalf("expected cross-endpoint blocker, got %+v", obs.Blockers)
		}
	})

	t.Run("confirmed_gross_and_net_semantics_match_and_mismatch", func(t *testing.T) {
		table := makePureTestTable(map[string]EndpointAmountSemantics{
			"TotalMoney":    AmountSemanticsDetailRowGross,
			"MoneyAfterTax": AmountSemanticsDetailRowTaxed,
		})
		intent := makePureTestIntent(table, []FrozenLineIntent{baseLine}, 1550, 0)
		intent.Header.DiscountCents = 100
		doc := makeBaseDetailDoc([]Object{
			{"Ord": 7, "Id": 101, "Order1": "A", "UnitName": "件", "num1": "1.00", "priceAfterTax": "16.50", "concessions": "1.00", "TotalMoney": "16.50", "MoneyAfterTax": "15.50", "InvoiceType": "增值税专用发票", "Intro": "", contractBusiness: ""},
		}, "15.50")
		okObs := EvaluateContract(StageFirst, intent, makeDetailWireFromObject(t, doc), nil)
		if len(okObs.Blockers) > 0 {
			t.Fatalf("confirmed matching row amounts should pass: %+v", okObs.Blockers)
		}
		docBad := makeBaseDetailDoc([]Object{
			{"Ord": 7, "Id": 101, "Order1": "A", "UnitName": "件", "num1": "1.00", "priceAfterTax": "16.50", "concessions": "1.00", "TotalMoney": "16.50", "MoneyAfterTax": "16.50", "InvoiceType": "增值税专用发票", "Intro": "", contractBusiness: ""},
		}, "15.50")
		badObs := EvaluateContract(StageFirst, intent, makeDetailWireFromObject(t, docBad), nil)
		if len(badObs.Blockers) == 0 {
			t.Fatal("mismatched confirmed row amount should fail")
		}
	})

	t.Run("discount_swap_and_zero_concession_checked", func(t *testing.T) {
		table := makePureTestTable(nil)
		l1 := baseLine
		l1.Warehouse = "01"
		l2 := baseLine
		l2.SnapshotIndex = 1
		l2.Warehouse = "02"
		l2.DiscountCents = 200
		l2.NetCents = 1450
		intent := makePureTestIntent(table, []FrozenLineIntent{l1, l2}, 3000, 0)
		intent.Header.DiscountCents = 300
		swapDoc := makeBaseDetailDoc([]Object{
			{"Ord": 7, "Id": 101, "Order1": "A", "UnitName": "件", "num1": "1.00", "priceAfterTax": "16.50", "concessions": "2.00", "Warehouse": "01", "InvoiceType": "增值税专用发票", "Intro": "", contractBusiness: ""},
			{"Ord": 7, "Id": 99, "Order1": "A", "UnitName": "件", "num1": "1.00", "priceAfterTax": "16.50", "concessions": "1.00", "Warehouse": "02", "InvoiceType": "增值税专用发票", "Intro": "", contractBusiness: ""},
		}, "30.00")
		if obs := EvaluateContract(StageFirst, intent, makeDetailWireFromObject(t, swapDoc), nil); !hasBlockerCode(obs, "row_matching_failed") {
			t.Fatalf("swapped same-row concession should fail: %+v", obs.Blockers)
		}

		// Expected 0 discount vs returned 9.00 MUST fail.
		zeroLine := baseLine
		zeroLine.DiscountCents = 0
		zeroLine.NetCents = 1650
		zeroIntent := makePureTestIntent(table, []FrozenLineIntent{zeroLine}, 1650, 0)
		badZeroDoc := makeBaseDetailDoc([]Object{
			{"Ord": 7, "Id": 101, "Order1": "A", "UnitName": "件", "num1": "1.00", "priceAfterTax": "16.50", "concessions": "9.00", "InvoiceType": "增值税专用发票", "Intro": "", contractBusiness: ""},
		}, "16.50")
		if obs := EvaluateContract(StageFirst, zeroIntent, makeDetailWireFromObject(t, badZeroDoc), nil); len(obs.Blockers) == 0 {
			t.Fatal("expected 0 concession with returned 9.00 should fail")
		}
	})
}

func TestEvaluateContractCloneInterchangeabilitySCCAndWriteAuthorization(t *testing.T) {
	table := makePureTestTable(nil)
	mkLine := func(idx int, biz string, split bool) FrozenLineIntent {
		return FrozenLineIntent{
			SnapshotIndex: idx, ProductID: 1, Code: "A", Name: "A", Warehouse: "01", UnitName: "件",
			QuantityHundredths: 100, PriceCents: 1500, GrossCents: 1500, NetCents: 1500,
			InvoiceType: "增值税专用发票", IsSplit: split, TargetBusinessType: biz,
			TargetFields: map[string]string{"F2": "1.00", "R2": "0.00"},
		}
	}

	t.Run("intro_swap_cross_check", func(t *testing.T) {
		intent := makePureTestIntent(table, []FrozenLineIntent{mkLine(0, "正常", false), mkLine(1, "促销", false)}, 3000, 0)
		intent.CrossCheck = true
		intent.Lines[0].Intro, intent.Lines[1].Intro = "甲", "乙"
		for _, entry := range []ContractEntryMode{ContractEntryDirectCreate, ContractEntryFinanceApprove, ContractEntryApprovedSubmit} {
			intent.EntryMode = entry
			decision := EvaluateContractPreflight(DefaultContractCapabilityProfile(intent.Instance), intent)
			if decision.Allowed || !strings.Contains(strings.Join(decision.BlockerCodes, ","), "ambiguous_multi_solution") {
				t.Fatalf("%s: %+v", entry, decision)
			}
		}
		doc := makeBaseDetailDoc([]Object{
			{"Ord": 7, "Id": 101, "Order1": "A", "UnitName": "件", "num1": "1.00", "priceAfterTax": "15.00", "Warehouse": "01", "InvoiceType": "增值税专用发票", "Intro": "乙", contractBusiness: "促销"},
			{"Ord": 7, "Id": 99, "Order1": "A", "UnitName": "件", "num1": "1.00", "priceAfterTax": "15.00", "Warehouse": "01", "InvoiceType": "增值税专用发票", "Intro": "甲", contractBusiness: "正常"},
		}, "30.00")
		for _, row := range Objects(doc["contractlist"]) {
			row["F2"], row["R2"] = "1.00", "0.00"
		}
		for _, blank := range []bool{false, true} {
			if blank {
				for _, row := range Objects(doc["contractlist"]) {
					row[contractBusiness] = ""
				}
			}
			for _, cross := range []bool{false, true} {
				intent.CrossCheck = cross
				for _, stage := range []EvaluateStage{StageFirst, StagePrePatch, StageFinal} {
					obs := EvaluateContract(stage, intent, makeDetailWireFromObject(t, doc), nil)
					if obs.CanAttach || obs.CanWriteDetail || obs.Binding != nil || !RequiresFreezeForObservation(obs) || !hasBlockerCode(obs, "ambiguous_multi_solution") {
						t.Fatalf("unsafe recovery cross=%t blank=%t stage=%s: %+v", cross, blank, stage, obs.Blockers)
					}
				}
			}
		}
		second := &intent.Lines[1]
		second.QuantityHundredths, second.GrossCents, second.NetCents = 200, 3000, 3000
		if ambiguousContractLines(intent) {
			t.Fatal("quantity 1+2 identifies the rows")
		}
	})

	t.Run("homogeneous_split", func(t *testing.T) {
		intent := makePureTestIntent(table, []FrozenLineIntent{mkLine(0, "赠送", true), mkLine(1, "促销", true)}, 3000, 0)
		for index := range intent.Lines {
			intent.Lines[index].TargetFields[contractBusiness] = intent.Lines[index].TargetBusinessType
		}
		for _, cross := range []bool{false, true} {
			intent.CrossCheck = cross
			if ambiguousContractLines(intent) {
				t.Fatalf("homogeneous split blocked cross=%t", cross)
			}
		}
	})

	// 1. Different target clones -> REJECT.
	t.Run("same_sig_different_target_rejected", func(t *testing.T) {
		intent := makePureTestIntent(table, []FrozenLineIntent{mkLine(0, "正常", false), mkLine(1, "促销", false)}, 3000, 0)
		doc := makeBaseDetailDoc([]Object{
			{"Ord": 7, "Id": 101, "Order1": "A", "UnitName": "件", "num1": "1.00", "priceAfterTax": "15.00", "Warehouse": "01", "InvoiceType": "增值税专用发票", "Intro": "", contractBusiness: ""},
			{"Ord": 7, "Id": 99, "Order1": "A", "UnitName": "件", "num1": "1.00", "priceAfterTax": "15.00", "Warehouse": "01", "InvoiceType": "增值税专用发票", "Intro": "", contractBusiness: ""},
		}, "30.00")
		if obs := EvaluateContract(StageFirst, intent, makeDetailWireFromObject(t, doc), nil); !hasBlockerCode(obs, "ambiguous_multi_solution") {
			t.Fatalf("expected ambiguous_multi_solution, got %+v", obs.Blockers)
		}
	})

	// 2. Same target, different protection state (one blank, one already filled) -> REJECT.
	t.Run("same_sig_different_protection_rejected", func(t *testing.T) {
		intent := makePureTestIntent(table, []FrozenLineIntent{mkLine(0, "正常", false), mkLine(1, "正常", false)}, 3000, 0)
		doc := makeBaseDetailDoc([]Object{
			{"Ord": 7, "Id": 101, "Order1": "A", "UnitName": "件", "num1": "1.00", "priceAfterTax": "15.00", "Warehouse": "01", "InvoiceType": "增值税专用发票", "Intro": "", contractBusiness: ""},
			{"Ord": 7, "Id": 99, "Order1": "A", "UnitName": "件", "num1": "1.00", "priceAfterTax": "15.00", "Warehouse": "01", "InvoiceType": "增值税专用发票", "Intro": "", contractBusiness: "正常"},
		}, "30.00")
		if obs := EvaluateContract(StageFirst, intent, makeDetailWireFromObject(t, doc), nil); !hasBlockerCode(obs, "ambiguous_multi_solution") {
			t.Fatalf("expected ambiguous_multi_solution for cloneProtect, got %+v", obs.Blockers)
		}
	})

	// 3. Same target & remote, different local IsSplit flag -> REJECT.
	t.Run("same_sig_different_split_flag_rejected", func(t *testing.T) {
		intent := makePureTestIntent(table, []FrozenLineIntent{mkLine(0, "正常", false), mkLine(1, "正常", true)}, 3000, 0)
		doc := makeBaseDetailDoc([]Object{
			{"Ord": 7, "Id": 101, "Order1": "A", "UnitName": "件", "num1": "1.00", "priceAfterTax": "15.00", "Warehouse": "01", "InvoiceType": "增值税专用发票", "Intro": "", contractBusiness: ""},
			{"Ord": 7, "Id": 99, "Order1": "A", "UnitName": "件", "num1": "1.00", "priceAfterTax": "15.00", "Warehouse": "01", "InvoiceType": "增值税专用发票", "Intro": "", contractBusiness: ""},
		}, "30.00")
		if obs := EvaluateContract(StageFirst, intent, makeDetailWireFromObject(t, doc), nil); !hasBlockerCode(obs, "ambiguous_multi_solution") {
			t.Fatalf("expected ambiguous_multi_solution for split diff, got %+v", obs.Blockers)
		}
	})

	// 4. Truly interchangeable clones + numeric advisory 0 forbidden to write!
	t.Run("truly_interchangeable_clones_and_numeric_zero_denied", func(t *testing.T) {
		intent := makePureTestIntent(table, []FrozenLineIntent{mkLine(0, "正常", false), mkLine(1, "正常", false)}, 3000, 0)
		doc := makeBaseDetailDoc([]Object{
			{"Ord": 7, "Id": 101, "Order1": "A", "UnitName": "件", "num1": "1.00", "priceAfterTax": "15.00", "Warehouse": "01", "InvoiceType": "增值税专用发票", "Intro": "", contractBusiness: "", "F2": 0, "R2": ""},
			{"Ord": 7, "Id": 99, "Order1": "A", "UnitName": "件", "num1": "1.00", "priceAfterTax": "15.00", "Warehouse": "01", "InvoiceType": "增值税专用发票", "Intro": "", contractBusiness: "", "F2": 0, "R2": ""},
		}, "30.00")
		obs := EvaluateContract(StageFirst, intent, makeDetailWireFromObject(t, doc), nil)
		if len(obs.Blockers) > 0 || obs.Binding == nil {
			t.Fatalf("truly interchangeable clones failed: %+v", obs.Blockers)
		}
		// Stable ascending SnapshotIndex <-> RowID assignment: 0 -> 99, 1 -> 101.
		if obs.Binding.IndexToRowID[0] != 99 || obs.Binding.IndexToRowID[1] != 101 {
			t.Fatalf("unstable clone assignment: %+v", obs.Binding)
		}
		prior := BuildPriorObservation(nil, obs, nil)
		plan := BuildDetailPatchRequest(intent, obs, &prior)
		if plan.Skip || len(plan.Rows) != 2 {
			t.Fatalf("unexpected clone plan: %+v", plan)
		}
		// F2=0 MUST NOT be authorized (numeric column 0 is valid & forbidden to write); 4102="" & R2="" ARE authorized.
		for _, r := range plan.Rows {
			if _, sentF2 := r.Fields["F2"]; sentF2 {
				t.Fatalf("numeric advisory 0 key F2 must not be written: %+v", r.Fields)
			}
			if r.Fields[contractBusiness] != "正常" || r.Fields["R2"] != "0.00" {
				t.Fatalf("expected 4102 and R2 authorized: %+v", r.Fields)
			}
		}
	})
}

func TestEvaluateContractReceiptPartialRowsAndPatchReceiptCodec(t *testing.T) {
	table := makePureTestTable(nil)
	lines := []FrozenLineIntent{
		{SnapshotIndex: 0, Code: "A", UnitName: "件", QuantityHundredths: 100, PriceCents: 1500, GrossCents: 1500, NetCents: 1500, InvoiceType: "增值税专用发票", TargetBusinessType: "正常"},
		{SnapshotIndex: 1, Code: "A", UnitName: "件", QuantityHundredths: 100, PriceCents: 1500, GrossCents: 1500, NetCents: 1500, InvoiceType: "增值税专用发票", TargetBusinessType: "促销"},
	}
	intent := makePureTestIntent(table, lines, 3000, 0)

	// Ambiguous partial row on receipt blocks write authorization.
	recDoc := Object{
		"Ord": 7,
		"contractlist": []Object{
			{"Id": 101, "Order1": "A", "UnitName": "件", "num1": "1.00", "priceAfterTax": "15.00", "InvoiceType": "增值税专用发票", "Intro": ""},
		},
	}
	recWire := makeDetailWireFromObject(t, recDoc)
	recWire.Endpoint = ContractEndpointAdd
	recObs := EvaluateContract(StageReceipt, intent, recWire, nil)
	if !recObs.Deny.BlockAllWrites || recObs.Binding != nil {
		t.Fatalf("ambiguous partial receipt row must block writes without binding: %+v", recObs)
	}

	// Conflicting Ord on receipt freezes.
	intent.Lines[1].Code = "B"
	badOrdObs := EvaluateContract(StageReceipt, intent, Wire{
		Endpoint: ContractEndpointAdd, HTTP: 200, TransportOutcome: TransportOutcomeOK,
		Raw: []byte(`{"Code":200,"Data":{"Ord":99}}`),
	}, nil)
	if !hasBlockerCode(badOrdObs, "header_ord_mismatch") || !badOrdObs.Deny.BlockAllWrites {
		t.Fatalf("conflicting receipt Ord must freeze: %+v", badOrdObs.Blockers)
	}

	// InterpretDetailPatchReceipt duplicate JSON key freezes unconditionally.
	dupPatch := InterpretDetailPatchReceipt(intent, DetailPatchPlan{RemoteOrd: 7}, Wire{
		Endpoint: ContractEndpointDetailPatch, HTTP: 200, TransportOutcome: TransportOutcomeOK,
		Raw: []byte(`{"ok":true,"ok":false,"report":{"saved":true}}`),
	})
	if dupPatch.Saved || !dupPatch.Uncertain || len(dupPatch.Blockers) == 0 {
		t.Fatalf("duplicate key in patch receipt must block: %+v", dupPatch)
	}

	// InterpretDetailPatchReceipt auth 401 on split order blocks; ordinary warns.
	splitIntent := intent
	splitIntent.HasSplitLines = true
	splitAuth := InterpretDetailPatchReceipt(splitIntent, DetailPatchPlan{RemoteOrd: 7}, Wire{
		Endpoint: ContractEndpointDetailPatch, HTTP: 401, TransportOutcome: TransportOutcomeUnauthorized,
	})
	if splitAuth.Saved || !splitAuth.Uncertain || len(splitAuth.Blockers) == 0 {
		t.Fatalf("split auth failure must block: %+v", splitAuth)
	}
	ordAuth := InterpretDetailPatchReceipt(intent, DetailPatchPlan{RemoteOrd: 7}, Wire{
		Endpoint: ContractEndpointDetailPatch, HTTP: 401, TransportOutcome: TransportOutcomeUnauthorized,
	})
	if ordAuth.Saved || !ordAuth.Uncertain || len(ordAuth.Blockers) != 0 || len(ordAuth.Warnings) == 0 {
		t.Fatalf("ordinary auth failure should warn: %+v", ordAuth)
	}
}

func TestValidateFrozenIntentWideIntegerAndInvariants(t *testing.T) {
	table := makePureTestTable(nil)
	validLine := FrozenLineIntent{
		SnapshotIndex: 0, Code: "A", Name: "01", UnitName: "件",
		QuantityHundredths: 50, PriceCents: 2999, GrossCents: 1500, DiscountCents: 100, NetCents: 1400,
		TargetBusinessType: "正常",
	}
	intent := makePureTestIntent(table, []FrozenLineIntent{validLine}, 1400, 88)
	intent.Header.DiscountCents = 100
	if blockers := validateFrozenIntent(intent); len(blockers) != 0 {
		t.Fatalf("valid rounding intent rejected: %+v", blockers)
	}

	t.Run("bad_net_and_header_sum_and_discount", func(t *testing.T) {
		badNet := intent
		badNet.Lines = []FrozenLineIntent{validLine}
		badNet.Lines[0].NetCents++
		if len(validateFrozenIntent(badNet)) == 0 {
			t.Fatal("badNet must be rejected")
		}
		badDisc := intent
		badDisc.Header.DiscountCents++
		if len(validateFrozenIntent(badDisc)) == 0 {
			t.Fatal("badHeaderDiscount must be rejected")
		}
		badTotal := intent
		badTotal.Header.TotalCents = 3000
		if len(validateFrozenIntent(badTotal)) == 0 {
			t.Fatal("mismatched Header.TotalCents must be rejected")
		}
	})

	t.Run("extras_4637_index_and_zero_price", func(t *testing.T) {
		withExtras := intent
		withExtras.Header.ExtrasCents = 100
		if len(validateFrozenIntent(withExtras)) == 0 {
			t.Fatal("non-zero ExtrasCents must be rejected")
		}
		with4637 := intent
		with4637.Lines = []FrozenLineIntent{validLine}
		with4637.Lines[0].TargetFields = map[string]string{contractBase: "1"}
		if len(validateFrozenIntent(with4637)) == 0 {
			t.Fatal("4637 target field must be rejected")
		}
		badIdx := intent
		badIdx.Lines = []FrozenLineIntent{validLine}
		badIdx.Lines[0].SnapshotIndex = 1
		if len(validateFrozenIntent(badIdx)) == 0 {
			t.Fatal("non-contiguous SnapshotIndex must be rejected")
		}
		zeroNormal := intent
		zeroNormal.Header.TotalCents = 0
		zeroNormal.Header.DiscountCents = 0
		zeroNormal.Lines = []FrozenLineIntent{{
			SnapshotIndex: 0, Code: "A", Name: "01", UnitName: "件",
			QuantityHundredths: 100, PriceCents: 0, GrossCents: 0, DiscountCents: 0, NetCents: 0,
			TargetBusinessType: "正常",
		}}
		if len(validateFrozenIntent(zeroNormal)) == 0 {
			t.Fatal("normal non-gift zero-price line must be rejected")
		}
		zeroSample := zeroNormal
		zeroSample.Lines = []FrozenLineIntent{zeroNormal.Lines[0]}
		zeroSample.Lines[0].TargetBusinessType = "样品"
		if blockers := validateFrozenIntent(zeroSample); len(blockers) != 0 {
			t.Fatalf("sample zero-price line should be allowed: %+v", blockers)
		}
		zeroGift := zeroNormal
		zeroGift.Lines = []FrozenLineIntent{zeroNormal.Lines[0]}
		zeroGift.Lines[0].LocalIsGift = true
		zeroGift.Lines[0].TargetBusinessType = "赠送"
		if blockers := validateFrozenIntent(zeroGift); len(blockers) != 0 {
			t.Fatalf("gift zero-price line should be allowed: %+v", blockers)
		}
	})
}

func TestEvaluateContractProductNameLeadingZeroAndReceiptConstraints(t *testing.T) {
	table := makePureTestTable(nil)
	line := FrozenLineIntent{
		SnapshotIndex: 0, Code: "A", Name: "01", UnitName: "件",
		QuantityHundredths: 100, PriceCents: 1500, GrossCents: 1500, DiscountCents: 100, NetCents: 1400,
		TargetBusinessType: "正常",
	}
	intent := makePureTestIntent(table, []FrozenLineIntent{line}, 1400, 88)
	intent.Header.DiscountCents = 100

	t.Run("product_name_blank_null_alias_conflict_and_leading_zero", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			row  Object
		}{
			{"leading_zero_strip", Object{"Id": 101, "Order1": "A", "ProductName": "1", "UnitName": "件", "num1": "1", "priceAfterTax": "15", "concessions": "1", contractBusiness: ""}},
			{"explicit_blank", Object{"Id": 101, "Order1": "A", "ProductName": "", "UnitName": "件", "num1": "1", "priceAfterTax": "15", "concessions": "1", contractBusiness: ""}},
			{"null_name", Object{"Id": 101, "Order1": "A", "ProductName": nil, "UnitName": "件", "num1": "1", "priceAfterTax": "15", "concessions": "1", contractBusiness: ""}},
			{"numeric_name", Object{"Id": 101, "Order1": "A", "ProductName": 1, "UnitName": "件", "num1": "1", "priceAfterTax": "15", "concessions": "1", contractBusiness: ""}},
			{"title_alias_conflict", Object{"Id": 101, "Order1": "A", "ProductName": "01", "Title": "1", "UnitName": "件", "num1": "1", "priceAfterTax": "15", "concessions": "1", contractBusiness: ""}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				doc := makeBaseDetailDoc([]Object{tc.row}, "14")
				doc["CompanyId"] = 88
				obs := EvaluateContract(StageFirst, intent, makeDetailWireFromObject(t, doc), nil)
				if len(obs.Blockers) == 0 || obs.CanWriteDetail {
					t.Fatalf("%s must block and deny write: %+v", tc.name, obs)
				}
			})
		}
	})

	t.Run("receipt_without_row_id_protects_position_on_first_read", func(t *testing.T) {
		recRow := Object{"Order1": "A", "ProductName": "01", "UnitName": "件", "num1": "1", "priceAfterTax": "15", "concessions": "1", contractBusiness: "正常"}
		recDoc := makeBaseDetailDoc([]Object{recRow}, "14")
		recDoc["CompanyId"] = 88
		recWire := makeDetailWireFromObject(t, recDoc)
		recWire.Endpoint = ContractEndpointAdd
		recObs := EvaluateContract(StageReceipt, intent, recWire, nil)
		if len(recObs.Blockers) != 0 {
			t.Fatalf("unexpected receipt blockers: %+v", recObs.Blockers)
		}
		prior := BuildPriorObservation(nil, recObs, nil)

		clearedRow := Object{"Id": 101, "Order1": "A", "ProductName": "01", "UnitName": "件", "num1": "1", "priceAfterTax": "15", "concessions": "1", contractBusiness: ""}
		clearedDoc := makeBaseDetailDoc([]Object{clearedRow}, "14")
		clearedDoc["CompanyId"] = 88
		clearedObs := EvaluateContract(StageFirst, intent, makeDetailWireFromObject(t, clearedDoc), &prior)
		if len(clearedObs.Blockers) == 0 || clearedObs.CanWriteDetail {
			t.Fatalf("clearing receipt-confirmed 4102 without RowID must freeze: %+v", clearedObs)
		}

		keptRow := Object{"Id": 101, "Order1": "A", "ProductName": "01", "UnitName": "件", "num1": "1", "priceAfterTax": "15", "concessions": "1", contractBusiness: "正常"}
		keptDoc := makeBaseDetailDoc([]Object{keptRow}, "14")
		keptDoc["CompanyId"] = 88
		keptFirst := EvaluateContract(StageFirst, intent, makeDetailWireFromObject(t, keptDoc), &prior)
		if len(keptFirst.Blockers) != 0 || keptFirst.CanWriteDetail || keptFirst.Binding == nil {
			t.Fatalf("keeping receipt-confirmed 4102 must pass without write: %+v", keptFirst)
		}
		prior2 := BuildPriorObservation(&prior, keptFirst, nil)
		keptFinal := EvaluateContract(StageFinal, intent, makeDetailWireFromObject(t, keptDoc), &prior2)
		if len(keptFinal.Blockers) != 0 || !keptFinal.CanAttach {
			t.Fatalf("final read after receipt keep must attach: %+v", keptFinal)
		}
	})

	t.Run("receipt_two_rows_competing_for_one_of_two_lines_rejected", func(t *testing.T) {
		twoIntent := makePureTestIntent(table, []FrozenLineIntent{
			line,
			{SnapshotIndex: 1, Code: "B", Name: "02", UnitName: "件", QuantityHundredths: 100, PriceCents: 1000, GrossCents: 1000, DiscountCents: 0, NetCents: 1000, TargetBusinessType: "正常"},
		}, 2400, 88)
		twoIntent.Header.DiscountCents = 100
		row1 := Object{"Id": 101, "Order1": "A", "ProductName": "01", "UnitName": "件", "num1": "1", "priceAfterTax": "15", "concessions": "1", contractBusiness: "正常"}
		row2 := Object{"Id": 777, "Order1": "A", "ProductName": "01", "UnitName": "件", "num1": "1", "priceAfterTax": "15", "concessions": "1", contractBusiness: "正常"}
		recDoc := Object{"Ord": 7, "contractlist": []Object{row1, row2}}
		recWire := makeDetailWireFromObject(t, recDoc)
		recWire.Endpoint = ContractEndpointAdd
		recObs := EvaluateContract(StageReceipt, twoIntent, recWire, nil)
		if !hasBlockerCode(recObs, "receipt_injective_matching_failed") || !recObs.Deny.BlockAllWrites {
			t.Fatalf("two receipt rows competing for one intent line must fail injective matching: %+v", recObs.Blockers)
		}
	})
}

func TestContractHistoryTransitionAndReplayInvariants(t *testing.T) {
	table := makePureTestTable(nil)
	line := FrozenLineIntent{
		SnapshotIndex: 0, Code: "A", Name: "01", UnitName: "件",
		QuantityHundredths: 100, PriceCents: 1500, GrossCents: 1500, DiscountCents: 100, NetCents: 1400,
		TargetBusinessType: "正常",
	}
	intent := makePureTestIntent(table, []FrozenLineIntent{line}, 1400, 88)
	intent.Header.DiscountCents = 100

	mkDoc := func(withCompanyID, withOrd, withID bool, biz string) Object {
		row := Object{"Id": 101, "Ord": 7, "Order1": "A", "ProductName": "01", "UnitName": "件", "Unit": 359, "num1": "1", "priceAfterTax": "15", "concessions": "1", contractBusiness: biz}
		doc := makeBaseDetailDoc([]Object{row}, "14")
		if !withOrd {
			delete(doc, "Ord")
		}
		if withID {
			doc["Id"] = 7
		}
		if withCompanyID {
			doc["CompanyId"] = 88
		}
		return doc
	}

	t.Run("positive_chain_and_deterministic_replay", func(t *testing.T) {
		first := EvaluateContract(StageFirst, intent, makeDetailWireFromObject(t, mkDoc(true, true, true, "")), nil)
		first, hist := applyContractHistoryTransition(intent, nil, first, nil)
		if len(first.Blockers) != 0 || !first.CanWriteDetail || hist.Frozen {
			t.Fatalf("first transition failed: %+v", first.Blockers)
		}
		plan := BuildDetailPatchRequest(intent, first, &hist.Prior)
		if plan.Skip || len(plan.Blockers) != 0 {
			t.Fatalf("plan failed: %+v", plan)
		}
		d1 := computeContractPlanDigest(intent, hist, plan)
		d2 := computeContractPlanDigest(intent, hist, plan)
		if !isSHA256Hex(d1) || d1 != d2 {
			t.Fatalf("plan digest unstable: %q vs %q", d1, d2)
		}

		firstWithSent, histWithSent := applyContractHistoryTransition(intent, nil, first, plan.EffectiveSubset)
		final := EvaluateContract(StageFinal, intent, makeDetailWireFromObject(t, mkDoc(true, true, true, "正常")), &histWithSent.Prior)
		final, histFinal := applyContractHistoryTransition(intent, &histWithSent, final, nil)
		if len(final.Blockers) != 0 || !final.CanAttach || histFinal.Frozen {
			t.Fatalf("final transition failed: %+v", final.Blockers)
		}
		replayed, blockers := replayContractHistory(intent, []Observation{firstWithSent, final}, []map[int64]map[string]string{plan.EffectiveSubset, nil}, final.Digest)
		if len(blockers) != 0 || replayed.Frozen || replayed.LastDigest != final.Digest || !replayed.Header.CompanyIDSeen || !replayed.Header.HeaderIDSeen || !replayed.Header.RemoteOrdSeen {
			t.Fatalf("replay failed: blockers=%+v hist=%+v", blockers, replayed)
		}
		if _, anchorBlockers := replayContractHistory(intent, []Observation{firstWithSent, final}, []map[int64]map[string]string{plan.EffectiveSubset, nil}, strings.Repeat("a", 64)); len(anchorBlockers) == 0 {
			t.Fatal("mismatched anchor digest must fail replay")
		}
	})

	t.Run("lostCompany_freezes_and_recomputes_digest", func(t *testing.T) {
		first := EvaluateContract(StageFirst, intent, makeDetailWireFromObject(t, mkDoc(true, true, false, "")), nil)
		first, hist := applyContractHistoryTransition(intent, nil, first, nil)
		finalRaw := EvaluateContract(StageFinal, intent, makeDetailWireFromObject(t, mkDoc(false, true, false, "")), &hist.Prior)
		beforeDigest := finalRaw.Digest
		final, hist2 := applyContractHistoryTransition(intent, &hist, finalRaw, nil)
		if !hasBlockerCode(final, "header_company_id_lost") || final.CanAttach || final.CanWriteDetail || !hist2.Frozen || final.Digest == beforeDigest || final.Digest != ComputeObservationDigest(final) {
			t.Fatalf("lostCompany must freeze and recompute digest: %+v", final)
		}
		if _, b := replayContractHistory(intent, []Observation{first, finalRaw}, nil, finalRaw.Digest); len(b) == 0 {
			t.Fatal("replay must reject committed observation that bypassed history transition")
		}
	})

	t.Run("newCompanyLost_intermediate_read_freezes", func(t *testing.T) {
		first := EvaluateContract(StageFirst, intent, makeDetailWireFromObject(t, mkDoc(false, true, false, "")), nil)
		first, hist := applyContractHistoryTransition(intent, nil, first, nil)
		mid := EvaluateContract(StagePrePatch, intent, makeDetailWireFromObject(t, mkDoc(true, true, false, "")), &hist.Prior)
		mid, hist = applyContractHistoryTransition(intent, &hist, mid, nil)
		if len(mid.Blockers) != 0 || !hist.Header.CompanyIDSeen {
			t.Fatalf("intermediate read should lock trusted CompanyId: blockers=%+v hist=%+v", mid.Blockers, hist.Header)
		}
		final := EvaluateContract(StageFinal, intent, makeDetailWireFromObject(t, mkDoc(false, true, false, "")), &hist.Prior)
		final, hist = applyContractHistoryTransition(intent, &hist, final, nil)
		if !hasBlockerCode(final, "header_company_id_lost") || final.CanAttach || !hist.Frozen {
			t.Fatalf("newCompanyLost must freeze: %+v", final.Blockers)
		}
	})

	t.Run("lostOrd_and_idLost_independent_of_row_ord_and_header_ord", func(t *testing.T) {
		first := EvaluateContract(StageFirst, intent, makeDetailWireFromObject(t, mkDoc(true, true, false, "")), nil)
		_, hist := applyContractHistoryTransition(intent, nil, first, nil)
		finalOrdLost := EvaluateContract(StageFinal, intent, makeDetailWireFromObject(t, mkDoc(true, false, false, "")), &hist.Prior)
		finalOrdLost, _ = applyContractHistoryTransition(intent, &hist, finalOrdLost, nil)
		if !hasBlockerCode(finalOrdLost, "header_ord_lost") || finalOrdLost.CanAttach {
			t.Fatalf("lostOrd must freeze even when row Ord remains: %+v", finalOrdLost.Blockers)
		}

		firstWithID := EvaluateContract(StageFirst, intent, makeDetailWireFromObject(t, mkDoc(true, true, true, "")), nil)
		_, histID := applyContractHistoryTransition(intent, nil, firstWithID, nil)
		finalIDLost := EvaluateContract(StageFinal, intent, makeDetailWireFromObject(t, mkDoc(true, true, false, "")), &histID.Prior)
		finalIDLost, _ = applyContractHistoryTransition(intent, &histID, finalIDLost, nil)
		if !hasBlockerCode(finalIDLost, "header_id_lost") || finalIDLost.CanAttach {
			t.Fatalf("idLost must freeze even when header Ord remains: %+v", finalIDLost.Blockers)
		}
	})

	t.Run("wrongOrder_and_forged_prev_digest_blocked", func(t *testing.T) {
		first := EvaluateContract(StageFirst, intent, makeDetailWireFromObject(t, mkDoc(true, true, true, "")), nil)
		_, hist := applyContractHistoryTransition(intent, nil, first, nil)

		otherIntent := intent
		otherIntent.OrderID = "other"
		finalWrongOrder := EvaluateContract(StageFinal, otherIntent, makeDetailWireFromObject(t, mkDoc(true, true, true, "")), &hist.Prior)
		finalWrongOrder, _ = applyContractHistoryTransition(otherIntent, &hist, finalWrongOrder, nil)
		if !hasBlockerCode(finalWrongOrder, "history_boundary_mismatch") || finalWrongOrder.CanAttach {
			t.Fatalf("wrongOrder must freeze: %+v", finalWrongOrder.Blockers)
		}

		forgedPrior := hist.Prior
		forgedPrior.ObservationDigest = strings.Repeat("0", 64)
		finalForged := EvaluateContract(StageFinal, intent, makeDetailWireFromObject(t, mkDoc(true, true, true, "")), &forgedPrior)
		finalForged, _ = applyContractHistoryTransition(intent, &hist, finalForged, nil)
		if !hasBlockerCode(finalForged, "history_prev_digest_mismatch") || finalForged.CanAttach {
			t.Fatalf("forged valid-format 64-hex PrevDigest must freeze: %+v", finalForged.Blockers)
		}
	})
}
