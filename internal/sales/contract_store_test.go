package sales

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTransactionalContractStore(t *testing.T) {
	for _, scenario := range strings.Fields("closeExpired closeDirectFinance closeRetry closeGap closeLegacy closeListAbort closeLedgerAbort closeConsumeAbort closeConsumed closeNewVersion closeTimeout readWrongProgress readWrongClaim readWrongBoth readWrongHistory readEmpty readExpireGood readExpireWrong readInterrupted readBeginAbort readWrongOrd readMissing readDrift readWrongCustomer readOldTicket readTimeout readCrossEmpty") {
		t.Run(scenario, func(t *testing.T) { runStoreScenario(t, scenario) })
	}
	for _, scenario := range strings.Fields("finance direct actor badadd noadd takeAdd duringList gap ledger tail orphan plan fakeDirect finalAmount badfinal rollback reentry changedTarget wrongValue afterFinal regrant selected rejected400 rejected422 conflict409 config_error timeout outcomeAbort oldentry stale crossOrder doubleAbort progressAbort claimAbort wrongCustomer rejected401 rejected403 invalid502 unknown200 ledgerAmount approvalAmount tailAmount release cancel concurrent approved otherDirect missingField wrongPhase rollbackEvent rollbackRebate rollbackExport emptySuccess restartFinal wrongEntry badParent orphanProgress corruptLedger removedPut unbound noCapability legacy interrupted veto unsaved confirmedCleared confirmedChanged") {
		t.Run(scenario, func(t *testing.T) { runStoreScenario(t, scenario) })
	}
}

func runStoreScenario(t *testing.T, scenario string) {
	env := newShippingTestEnv(t)
	service := env.contract
	selected := strings.Contains(" selected rejected400 rejected422 conflict409 config_error timeout outcomeAbort changedTarget doubleAbort progressAbort claimAbort wrongCustomer rejected401 rejected403 invalid502 unknown200 missingField wrongPhase emptySuccess restartFinal orphanProgress removedPut ", " "+scenario+" ")
	selected = selected || scenario == "disabledShipping" || strings.HasPrefix(scenario, "read")
	id := shippingCreateOrder(t, env, selected, "delivery")
	intent, snapshot, revision := buildV2TestIntent(t, env, id, true, false)
	intent.Attempt = 1
	intent.AddAttempt = 1
	intent.Header = FrozenHeaderIntent{HTId: intent.OrderNumber, CompanyName: intent.Customer.CustomerName, TotalCents: Int(snapshot["total_cents"])}
	intent.Lines = []FrozenLineIntent{{SnapshotIndex: 0, Code: "P1", Name: "商品", UnitName: "箱", QuantityHundredths: 100, PriceCents: intent.Header.TotalCents, GrossCents: intent.Header.TotalCents, NetCents: intent.Header.TotalCents, TargetFields: map[string]string{"4102": "正常"}}}
	if scenario == "fullLifecycle" {
		source := Objects(snapshot["lines"])
		gift := shippingContractClone(source[0])
		gift["gift"], gift["price_cents"], gift["business_type"] = true, 0, "赠送"
		snapshot["lines"] = append(source, gift)
		if _, err := env.app.DB.Exec("UPDATE orders SET snapshot=? WHERE id=?", jsonText(snapshot), id); err != nil {
			t.Fatal(err)
		}
		intent.SnapshotDigest = contractSnapshotDigest(snapshot)
		intent.Lines = append(intent.Lines, FrozenLineIntent{SnapshotIndex: 1, Code: "P1", Name: "商品", UnitName: "箱", QuantityHundredths: 100, LocalIsGift: true, TargetBusinessType: "赠送"})
	}
	if selected {
		selection, fields, _, _, err := decodeFrozenShipping(snapshot)
		if err != nil {
			t.Fatal(err)
		}
		intent.Shipping = ShippingTargetIntent{true, selection.AddressID, selection.AddressVersion, fields.Recipient, fields.Mobile, fields.Phone, fields.Address, fields.PostalCode}
	}
	user := shippingFinance()
	if scenario == "direct" || scenario == "closeDirectFinance" {
		user = shippingOwner()
		intent.EntryMode = ContractEntryDirectCreate
	}
	if scenario == "otherDirect" {
		intent.EntryMode = ContractEntryDirectCreate
	}
	var approvalRevision *int64 = &revision
	if scenario == "approved" {
		intent.EntryMode = ContractEntryApprovedSubmit
		approvalRevision = nil
		if _, err := env.app.DB.Exec("UPDATE orders SET state='approved' WHERE id=?", id); err != nil {
			t.Fatal(err)
		}
		if _, err := env.app.DB.Exec("INSERT INTO order_events(order_id,actor,action,created_at) VALUES(?,?,'approved',?)", id, user.Username, Timestamp()); err != nil {
			t.Fatal(err)
		}
	}
	sc := contractStoreContext{User: user, EntryMode: intent.EntryMode, Capabilities: contractStoreCapabilities{VerifiedReadMapping: intent.MappingVersion, AttributionProof: "receipt_ord", AttributionProofRef: "local", AllowDetailWrite: true, DetailWriteProofRef: "local", AllowShippingWrite: true, ShippingWriteProofRef: "local"},
		ValidateIntent: func(candidate FrozenIntent) error {
			if storeHash(candidate) != storeHash(intent) {
				return storeInvalid()
			}
			return nil
		},
		VerifyRequestDigest: func(kind WriteKind, frozen FrozenIntent, request ConsumeWriteRequest) error {
			if kind != WriteKindAdd && request.RequestDigest != storeHash(kind) {
				return storeInvalid()
			}
			return nil
		},
		VerifyObservationTransition: func(frozen FrozenIntent, history []Observation, current *Observation) error {
			copyObs := *current
			copyObs.Digest = ""
			if current.Digest != storeHash(copyObs) || len(history) > 0 && current.PrevDigest != history[len(history)-1].Digest {
				return storeInvalid()
			}
			return nil
		},
	}
	if scenario == "noCapability" {
		sc.Capabilities = contractStoreCapabilities{AllowUniqueHTID: true, UniqueHTIDProofRef: "simulated"}
	}
	if scenario == "disabledDetail" {
		sc.Capabilities.AllowDetailWrite = false
	}
	if scenario == "disabledShipping" {
		sc.Capabilities.AllowShippingWrite = false
	}
	if scenario == "noCustomer" {
		intent.Customer.RemoteCustomerIDVerified = false
	}
	ctx := withContractStoreContext(t.Context(), sc)
	if scenario == "noContext" {
		ctx = t.Context()
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	deny := func(err error) {
		t.Helper()
		if err == nil {
			t.Fatal("unexpected authorization")
		}
	}
	sqlExec := func(query string, args ...any) { t.Helper(); _, err := env.app.DB.Exec(query, args...); check(err) }
	if scenario == "oldentry" {
		_, err := service.beginContractClaim(ctx, user, id, nil, snapshot, false, &revision, string(intent.EntryMode))
		deny(err)
		return
	}
	if scenario == "legacy" {
		sqlExec("INSERT INTO contract_claim_history(order_id,revision,stage,created_at) VALUES(?,1,'checking',?)", id, Timestamp())
	}
	boundary, err := service.BeginContractClaimFromIntent(ctx, user, intent, approvalRevision)
	if scenario == "otherDirect" || scenario == "noCapability" || scenario == "legacy" || scenario == "noCustomer" || scenario == "noContext" {
		deny(err)
		return
	}
	check(err)
	if scenario == "cancel" {
		check(service.cancelFreshClaimV2(ctx, boundary))
		check(ensureNoOpenContractClaim(ctx, env.app.DB, id, false))
		return
	}
	boundary, err = service.BeginContractListRead(ctx, boundary)
	check(err)
	lookup := ContractLookupResult{Status: LookupNotFound, ContractNumber: intent.OrderNumber, RawDigest: storeHash("list"), TransportOutcome: TransportOutcomeOK}
	if scenario == "closeListAbort" {
		sqlExec("CREATE TRIGGER block_list BEFORE INSERT ON contract_claim_history WHEN NEW.reason='list' BEGIN SELECT RAISE(ABORT,'list'); END")
		lookup.Status, lookup.RemoteOrd = LookupUniqueMatch, 48
		_, err = service.recordContractListProof(ctx, boundary, lookup)
		deny(err)
		sqlExec("DROP TRIGGER block_list")
		deny(service.CloseUnsent(ctx, boundary))
		return
	}
	if scenario == "closeTimeout" {
		lookup.Status, lookup.TransportOutcome, lookup.RawDigest = LookupTransportFailed, TransportOutcomeTimeout, ""
	}
	boundary, err = service.recordContractListProof(ctx, boundary, lookup)
	check(err)
	takeover := func() (LeaseBoundary, error) {
		sqlExec("UPDATE contract_claims SET lease_until_ms=0 WHERE order_id=?", id)
		service = env.restart().contract
		return service.BeginContractClaimFromIntent(ctx, user, intent, &revision)
	}
	if scenario == "noadd" {
		_, err = service.BeginObservation(ctx, BeginObservationRequest{Boundary: boundary, Stage: StageReceipt, Endpoint: ContractEndpointAdd, RequestDigest: intent.AddRequestDigest})
		deny(err)
		t.Log("noadd", readSevenCounts(t, env, id, 0).String(), err == nil, err)
		return
	}
	add := ConsumeWriteRequest{Boundary: boundary, Kind: WriteKindAdd, RequestDigest: intent.AddRequestDigest}
	if strings.HasPrefix(scenario, "close") {
		expired := LeaseBoundary{OrderID: id, ReturnRevision: revision}
		deny(service.CloseUnsent(ctx, expired))
		switch scenario {
		case "closeExpired", "closeDirectFinance":
			sqlExec("UPDATE contract_claims SET lease_until_ms=0")
			service = env.restart().contract
			if scenario == "closeDirectFinance" {
				sc.User = shippingFinance()
				ctx = withContractStoreContext(ctx, sc)
			}
			check(service.CloseUnsent(ctx, expired))
		case "closeGap", "closeLegacy":
			if scenario == "closeGap" {
				sqlExec("DELETE FROM contract_claim_history WHERE revision=2")
			} else {
				sqlExec("UPDATE contract_claim_history SET detail_json='{}' WHERE revision=1")
			}
			deny(service.CloseUnsent(ctx, boundary))
			return
		case "closeConsumed":
			write, sendErr := service.ConsumeWrite(ctx, add)
			check(sendErr)
			deny(service.CloseUnsent(ctx, write.Boundary))
			sqlExec("DELETE FROM contract_write_ledger")
			deny(service.CloseUnsent(ctx, write.Boundary))
			return
		default:
			switch scenario {
			case "closeRetry":
				sqlExec("CREATE TRIGGER inject BEFORE INSERT ON contract_claim_history WHEN NEW.reason='close_unsent' BEGIN SELECT RAISE(ABORT,'cancel'); END")
				deny(service.CloseUnsent(ctx, boundary))
				deny(ensureNoOpenContractClaim(ctx, env.app.DB, id, false))
			case "closeLedgerAbort", "closeConsumeAbort":
				if scenario == "closeLedgerAbort" {
					sqlExec("CREATE TRIGGER inject BEFORE INSERT ON contract_write_ledger BEGIN SELECT RAISE(ABORT,'ledger'); END")
				} else {
					sqlExec("CREATE TRIGGER inject BEFORE INSERT ON contract_claim_history WHEN NEW.reason='consume' BEGIN SELECT RAISE(ABORT,'consume'); END")
				}
				_, err = service.ConsumeWrite(ctx, add)
				deny(err)
			}
			sqlExec("DROP TRIGGER IF EXISTS inject")
			check(service.CloseUnsent(ctx, boundary))
		}
		check(ensureNoOpenContractClaim(ctx, env.app.DB, id, false))
		_, err = service.ConsumeWrite(ctx, add)
		deny(err)
		_, err = service.BeginContractClaimFromIntent(ctx, user, intent, &revision)
		deny(err)
		if scenario == "closeNewVersion" {
			sqlExec("UPDATE orders SET return_revision=return_revision+1 WHERE id=?", id)
			sqlExec("INSERT INTO order_events(order_id,actor,action,created_at) VALUES(?,?,'returned',?)", id, user.Username, Timestamp())
			revision++
			intent.ReturnRevision = revision
			_, err = service.BeginContractClaimFromIntent(ctx, user, intent, &revision)
			deny(err)
			sqlExec("INSERT INTO order_resubmissions(request_id,order_id,return_revision,request_body,previous_snapshot,previous_remark,submitted_at) VALUES(?,?,?,'{}',?,'',?)", UUID(), id, revision, jsonText(snapshot), Timestamp())
			next, nextErr := service.BeginContractClaimFromIntent(ctx, user, intent, &revision)
			check(nextErr)
			if next.LeaseToken == boundary.LeaseToken || next.ClaimRevision <= boundary.ClaimRevision {
				t.Fatal("reused canceled claim")
			}
			check(service.CloseUnsent(ctx, next))
		}
		return
	}
	switch scenario {
	case "concurrent":
		results := make(chan error, 8)
		for range 8 {
			go func() { _, sendErr := service.ConsumeWrite(ctx, add); results <- sendErr }()
		}
		winners := 0
		for range 8 {
			if <-results == nil {
				winners++
			}
		}
		if winners != 1 {
			t.Fatalf("winners %d", winners)
		}
		t.Log("winners", winners)
		return
	case "ledgerAmount":
		sqlExec("CREATE TRIGGER mutate AFTER INSERT ON contract_write_ledger BEGIN UPDATE orders SET total_cents=total_cents+1; END")
	case "actor":
		add.Boundary.Actor = "other"
		add.Boundary.Attempt = 55
		add.Boundary.RemoteOrd = 500
	case "badadd":
		add.RequestDigest = storeHash("wrong")
	case "duringList":
		sqlExec("UPDATE orders SET total_cents=total_cents+1 WHERE id=?", id)
	case "takeAdd":
		_, err = takeover()
		deny(err)
	}
	write, err := service.ConsumeWrite(ctx, add)
	switch scenario {
	case "actor", "badadd", "duringList", "takeAdd", "ledgerAmount":
		deny(err)
		t.Log(scenario, write.Granted, err)
		var count int
		check(env.app.DB.QueryRow("SELECT count(*) FROM contract_write_ledger").Scan(&count))
		if count != 0 {
			t.Fatal("write survived rollback")
		}
		return
	}
	check(err)
	outcome := writeOutcomeRecord{State: "returned", HTTPStatus: 200, TransportOutcome: TransportOutcomeOK, RequestDigest: intent.AddRequestDigest, ResponseDigest: storeHash(StageReceipt)}
	_, outcome.Signals = extractApprovalSignals(Wire{Endpoint: ContractEndpointAdd, RawDigest: outcome.ResponseDigest, Parsed: Object{"SpStatus": "无需审批"}}, string(StageReceipt))
	boundary, err = service.recordWriteOutcome(ctx, write.Boundary, WriteKindAdd, outcome)
	check(err)
	binding := &Binding{ProtocolVersion: 2, MappingVersion: intent.MappingVersion, Attempt: 1, RemoteOrd: 48, RowCount: 1, IndexToRowID: map[int]int64{0: 101}, RowIDToIndex: map[int64]int{101: 0}, Digest: storeHash("binding")}
	var last CommitObservationReceipt
	if scenario == "fullLifecycle" {
		binding.RowCount = 2
		binding.IndexToRowID[1] = 102
		binding.RowIDToIndex[102] = 1
	}
	var observationID, previous string
	observe := func(stage EvaluateStage) {
		t.Helper()
		obs := Observation{Stage: stage, Endpoint: ContractEndpointDetail, RequestDigest: storeHash("read"), RawDigest: storeHash(stage), TransportOutcome: TransportOutcomeOK, HTTP: 200, Identity: ObservedIdentity{HTId: intent.OrderNumber, HTIdState: FieldStateValid, RemoteOrd: 48, RemoteOrdState: FieldStateValid}, PrevDigest: previous}
		if stage == StageReceipt {
			obs.Endpoint = ContractEndpointAdd
			obs.RequestDigest = intent.AddRequestDigest
			if scenario == "unbound" {
				obs.Identity.RemoteOrd = 0
				obs.Identity.RemoteOrdState = FieldStateMissing
			}
			if scenario == "veto" {
				obs.Deny = WriteDeny{GlobalKeys: map[string]bool{"4102": true}}
			}
		} else {
			obs.Binding = binding
			obs.Rows = []ObservedRow{{SnapshotIndex: 0, RowID: 101, Code: "P1", Name: "商品", UnitName: "箱", AllowMask: map[string]bool{"4102": true}, CustomCells: map[string]ObservedCell{"4102": {State: FieldStateBlank}}}}
			obs.CanAttach = stage == StageFinal
			obs.CanWriteDetail = stage == StagePrePatch
			if scenario == "fullLifecycle" {
				obs.Rows = append(obs.Rows, ObservedRow{RowID: 102, SnapshotIndex: 1, Code: "P1", UnitName: "箱"})
			}
			if scenario == "fullLifecycle" && (stage == StagePostPatch || stage == StageFinal) {
				obs.Rows[0].CustomCells["4102"] = ObservedCell{State: FieldStateValid, Value: "正常"}
			}
			if scenario == "badParent" && stage == StageFinal {
				obs.Rows[0].ParentOrd = 999
				obs.Rows[0].UnitID = 999
			}
			if strings.HasPrefix(scenario, "confirmed") && (stage == StageFirst || scenario == "confirmedChanged") {
				value := "正常"
				if stage == StageFinal {
					value = "促销"
				}
				obs.Rows[0].CustomCells["4102"] = ObservedCell{State: FieldStateValid, Value: value}
			}
		}
		var rows []Object
		for _, row := range obs.Rows {
			rows = append(rows, Object{"Id": row.RowID})
		}
		doc := Object{"SpStatus": "无需审批", "contractlist": rows}
		syntheticProtectedFields(doc)
		obs.Identity.Approval = observeApproval(doc, stage)
		_, obs.Identity.Approval.Signals = extractApprovalSignals(Wire{Endpoint: obs.Endpoint, RawDigest: obs.RawDigest, Parsed: doc}, string(stage))
		obs.Digest = storeHash(obs)
		begin, beginErr := service.BeginObservation(ctx, BeginObservationRequest{Boundary: boundary, Stage: stage, Endpoint: obs.Endpoint, RequestDigest: obs.RequestDigest})
		if beginErr != nil {
			t.Fatalf("begin %s %v", stage, beginErr)
		}
		observationID = begin.ObservationID
		last, err = service.CommitObservation(ctx, CommitObservationRequest{Boundary: begin.Boundary, ObservationID: observationID, ObservationSeq: begin.ObservationSeq, Observation: obs})
		wantFreeze := scenario == "unbound" && stage == StageReceipt || stage == StageFinal && (scenario == "badParent" || strings.HasPrefix(scenario, "confirmed")) || scenario == "unsaved" && stage == StagePostPatch
		if err != nil || last.Frozen != wantFreeze {
			t.Fatalf("commit %s frozen=%t %v", stage, last.Frozen, err)
		}
		boundary, previous = last.Boundary, obs.Digest
	}
	observe(StageReceipt)
	if scenario == "unbound" {
		_, err = takeover()
		deny(err)
		return
	}
	if scenario == "interrupted" {
		_, err = service.BeginObservation(ctx, BeginObservationRequest{Boundary: boundary, Stage: StageFirst, Endpoint: ContractEndpointDetail, RequestDigest: storeHash("read")})
		check(err)
		_, err = takeover()
		deny(err)
		_, err = service.BeginObservation(ctx, BeginObservationRequest{Boundary: boundary, Stage: StageFirst, Endpoint: ContractEndpointDetail, RequestDigest: storeHash("read")})
		deny(err)
		return
	}
	observe(StageFirst)
	if scenario == "lateCommit" || scenario == "wrongPrior" {
		begin, beginErr := service.BeginObservation(ctx, BeginObservationRequest{Boundary: boundary, Stage: StageFinal, Endpoint: ContractEndpointDetail, RequestDigest: storeHash("read")})
		check(beginErr)
		if scenario == "lateCommit" {
			_, err = takeover()
			deny(err)
		} else {
			previous = storeHash("tampered")
		}
		obs := Observation{Stage: StageFinal, Endpoint: ContractEndpointDetail, RequestDigest: storeHash("read"), PrevDigest: previous}
		obs.Digest = storeHash(obs)
		_, err = service.CommitObservation(ctx, CommitObservationRequest{Boundary: begin.Boundary, ObservationID: begin.ObservationID, ObservationSeq: begin.ObservationSeq, Observation: obs})
		deny(err)
		return
	}
	if scenario == "wrongEntry" {
		intent.EntryMode = ContractEntryDirectCreate
		sc.EntryMode = intent.EntryMode
		sc.User = shippingOwner()
		user = sc.User
		ctx = withContractStoreContext(t.Context(), sc)
		_, err = takeover()
		deny(err)
		t.Log("oldentry", readSevenCounts(t, env, id, 0).String(), err == nil, err)
		return
	}
	if scenario == "release" {
		check(service.releaseContractClaimV2(ctx, boundary))
		_, err = service.renewContractClaimV2(ctx, boundary)
		deny(err)
		service = env.restart().contract
		boundary, err = service.BeginContractClaimFromIntent(ctx, user, intent, &revision)
		check(err)
		if boundary.LeaseGeneration != 2 {
			t.Fatal("generation")
		}
	}
	request := func(kind WriteKind) ConsumeWriteRequest {
		return ConsumeWriteRequest{Kind: kind, Boundary: boundary, PlanGeneration: last.PlanGeneration, PlanDigest: last.PlanDigest, ObservationID: observationID, ObservationSeq: last.ObservationSeq, RequestDigest: storeHash(kind)}
	}
	if scenario == "wrongValue" || scenario == "regrant" || scenario == "veto" || scenario == "unsaved" || scenario == "disabledDetail" || scenario == "fullLifecycle" {
		observe(StagePrePatch)
		detail := request(WriteKindDetailPost)
		detail.EffectiveSubset = map[int64]map[string]string{101: {"4102": "正常"}}
		if scenario == "wrongValue" {
			detail.EffectiveSubset[101]["4102"] = "错误"
		}
		write, err = service.ConsumeWrite(ctx, detail)
		if scenario == "wrongValue" || scenario == "veto" || scenario == "disabledDetail" {
			deny(err)
			if scenario == "wrongValue" {
				t.Log("wrong value", write.Granted, err)
			}
			return
		}
		check(err)
		if scenario == "unsaved" || scenario == "fullLifecycle" {
			outcome.RequestDigest = detail.RequestDigest
			raw := []byte(`{"ok":true,"report":{"ord":48,"attempts":1,"saved":true,"rows":[{"row_id":101,"business_type":"正常","previous":""}]}}`)
			outcome = detailOutcome(Wire{Endpoint: ContractEndpointDetailPatch, Method: "POST", Path: "/v1/contracts/48/detail-fields", HTTP: 200, TransportOutcome: TransportOutcomeOK, RequestDigest: detail.RequestDigest, Raw: raw, RawDigest: contractSHA256Hex(raw)}, 48, detail.EffectiveSubset)
			boundary, err = service.recordWriteOutcome(ctx, write.Boundary, detail.Kind, outcome)
			check(err)
			observe(StagePostPatch)
			if scenario == "unsaved" {
				_, err = takeover()
				deny(err)
				return
			}
		} else {
			detail.Boundary = write.Boundary
			_, err = service.ConsumeWrite(ctx, detail)
			deny(err)
			return
		}
	}
	if scenario == "stale" {
		old := boundary
		boundary, err = takeover()
		check(err)
		_, err = service.renewContractClaimV2(ctx, old)
		deny(err)
	}
	if selected {
		proof := shippingReadProof{Phase: "protect", ContractOrd: 48, LocalCustomerID: intent.Customer.LocalCustomerID, RemoteCustomerID: formatPositiveOrd(intent.Customer.TrustedRemoteCustomerID), HTTPStatus: 200, TransportOutcome: TransportOutcomeOK, NullAddress: true, ResponseDigest: storeHash("empty")}
		document := func(empty bool) Object {
			var address any
			if !empty {
				address = Object{"recipient": nil, "mobile": nil, "phone": nil, "address": nil, "postal_code": nil}
			}
			return Object{"ok": true, "ord": json.Number("48"), "customer_id": json.Number("7"), "contract_version": "fixture", "shipping_address": address}
		}
		proof.ContractVersion = "fixture"
		read := func(purpose string) error {
			ticket, beginErr := service.BeginShippingRead(ctx, boundary, purpose, 48)
			check(beginErr)
			proof.Phase = purpose
			_, proof.Signals = extractApprovalSignals(Wire{Endpoint: ContractEndpointShippingRead, RawDigest: proof.ResponseDigest, Parsed: document(proof.NullAddress)}, purpose)
			next, commitErr := service.CommitShippingRead(ctx, ticket, proof)
			if commitErr == nil {
				boundary = next
			}
			return commitErr
		}
		check(read("protect"))
		observe(StagePreAddress)
		if scenario == "wrongPhase" {
			_, err = service.BeginShippingRead(ctx, boundary, "post_address", 48)
			deny(err)
			return
		}
		check(read("pre_address"))
		put := request(WriteKindShippingPut)
		target := intent.Shipping
		put.ShippingTarget = &target
		if scenario == "changedTarget" {
			target.AddressVersion = "changed"
		}
		write, err = service.ConsumeWrite(ctx, put)
		if scenario == "disabledShipping" {
			deny(err)
			return
		}
		if scenario == "changedTarget" {
			deny(err)
			t.Log("changedTarget granted", write.Granted, err)
			return
		}
		check(err)
		if scenario == "removedPut" {
			sqlExec("DELETE FROM contract_write_ledger WHERE kind='shipping_put'")
			put.Boundary = write.Boundary
			again, sendErr := service.ConsumeWrite(ctx, put)
			deny(sendErr)
			t.Log("regrant granted", again.Granted, sendErr)
			return
		}
		outcome.RequestDigest = put.RequestDigest
		switch scenario {
		case "doubleAbort", "progressAbort", "claimAbort":
			outcome.HTTPStatus = 400
			if scenario != "claimAbort" {
				sqlExec("CREATE TRIGGER fail_progress BEFORE UPDATE ON contract_shipping_progress WHEN NEW.reason='set_rejected' BEGIN SELECT RAISE(ABORT,'fail'); END")
			}
			if scenario != "progressAbort" {
				sqlExec("CREATE TRIGGER fail_claim BEFORE UPDATE ON contract_claims WHEN NEW.stage='conflict' BEGIN SELECT RAISE(ABORT,'fail'); END")
			}
		case "rejected401":
			outcome.HTTPStatus = 401
			outcome.TransportOutcome = TransportOutcomeUnauthorized
		case "rejected403":
			outcome.HTTPStatus = 403
			outcome.TransportOutcome = TransportOutcomeForbidden
		case "invalid502":
			outcome.HTTPStatus = 502
			outcome.TransportOutcome = TransportOutcomeBridgeError
		case "unknown200":
			outcome.TransportOutcome = TransportOutcomeInvalidJSON
		case "rejected400":
			outcome.HTTPStatus = 400
		case "rejected422":
			outcome.HTTPStatus = 422
		case "conflict409":
			outcome.HTTPStatus = 409
		case "config_error":
			outcome.State = "config_error"
		case "timeout":
			outcome.State = "uncertain"
			outcome.TransportOutcome = TransportOutcomeTimeout
			outcome.HTTPStatus = 504
		case "outcomeAbort":
			sqlExec("CREATE TRIGGER fail_result BEFORE INSERT ON contract_claim_history WHEN NEW.reason='outcome' BEGIN SELECT RAISE(ABORT,'fail'); END")
		}
		putDoc := document(false)
		if scenario == "timeout" {
			putDoc = Object{"ok": false, "error": Object{"code": "upstream_timeout", "message": "timeout", "hint": nil}}
		}
		_, outcome.Signals = extractApprovalSignals(Wire{Endpoint: ContractEndpointShippingWrite, HTTP: outcome.HTTPStatus, RawDigest: outcome.ResponseDigest, Parsed: putDoc}, string(put.Kind))
		boundary, err = service.recordWriteOutcome(ctx, write.Boundary, put.Kind, outcome)
		if !strings.HasPrefix(scenario, "read") && scenario != "timeout" && scenario != "selected" && scenario != "wrongCustomer" && scenario != "missingField" && scenario != "emptySuccess" && scenario != "restartFinal" && scenario != "orphanProgress" {
			deny(err)
			sqlExec("DROP TRIGGER IF EXISTS fail_progress")
			sqlExec("DROP TRIGGER IF EXISTS fail_claim")
			sqlExec("DROP TRIGGER IF EXISTS fail_result")
			progress, readErr := readShippingProgress(ctx, env.app.DB, id)
			check(readErr)
			if progress.Status == "verified" || progress.Attempt != 1 || strings.HasSuffix(scenario, "Abort") && progress.Reason != "set_in_progress" {
				t.Fatalf("progress %s %s", progress.Status, progress.Reason)
			}
			_, err = service.reconcileShippingReadOnly(ctx, user, id, progress.Revision)
			deny(err)
			_, err = takeover()
			deny(err)
			_, err = service.ConsumeWrite(ctx, put)
			deny(err)
			return
		}
		check(err)
		if scenario == "emptySuccess" {
			deny(read("post_address"))
			_, err = takeover()
			deny(err)
			return
		}
		if scenario == "timeout" {
			check(read("post_address"))
			progress, readErr := readShippingProgress(ctx, env.app.DB, id)
			check(readErr)
			if progress.Status != "pending_verification" || progress.Sticky {
				t.Fatal("timeout must stay pending")
			}
			_, err = service.BeginObservation(ctx, BeginObservationRequest{Boundary: boundary, Stage: StageFinal, Endpoint: ContractEndpointDetail})
			deny(err)
			boundary, err = takeover()
			check(err)
		}
		proof.NullAddress = false
		proof.AddressID, proof.AddressVersion = target.AddressID, target.AddressVersion
		proof.ResponseDigest = storeHash("matched")
		proof.Fields = map[string]shippingFieldEvidence{}
		for key, value := range map[string]*string{"recipient": target.Recipient, "mobile": target.Mobile, "phone": target.Phone, "address": target.Address, "postal_code": target.PostalCode} {
			field := shippingFieldEvidence{State: FieldStateNull}
			if value != nil {
				field.State = FieldStateValid
				field.Value = *value
			}
			proof.Fields[key] = field
		}
		if scenario == "wrongCustomer" {
			proof.RemoteCustomerID = "888"
		}
		if scenario == "missingField" {
			delete(proof.Fields, "mobile")
		}
		err = read("post_address")
		if scenario == "wrongCustomer" || scenario == "missingField" {
			deny(err)
			_, err = takeover()
			deny(err)
			return
		}
		check(err)
		if strings.HasPrefix(scenario, "read") {
			if scenario == "readCrossEmpty" {
				boundary, err = takeover()
				check(err)
				proof.NullAddress, proof.Fields, proof.AddressID, proof.AddressVersion = true, nil, "", ""
				deny(read("post_address"))
				_, err = takeover()
				deny(err)
				return
			}
			if scenario == "readBeginAbort" {
				sqlExec("CREATE TRIGGER abort_begin BEFORE INSERT ON contract_claim_history WHEN NEW.reason='shipping_begin' BEGIN SELECT RAISE(ABORT,'begin'); END")
				_, err = service.BeginShippingRead(ctx, boundary, "final", 48)
				deny(err)
				sqlExec("DROP TRIGGER abort_begin")
			}
			ticket, beginErr := service.BeginShippingRead(ctx, boundary, "final", 48)
			check(beginErr)
			proof.Phase = "final"
			_, proof.Signals = extractApprovalSignals(Wire{Endpoint: ContractEndpointShippingRead, RawDigest: proof.ResponseDigest, Parsed: document(proof.NullAddress)}, proof.Phase)
			switch scenario {
			case "readWrongProgress", "readWrongClaim", "readWrongBoth", "readWrongHistory", "readWrongCustomer", "readExpireWrong":
				proof.RemoteCustomerID = "888"
			case "readWrongOrd":
				proof.ContractOrd++
			case "readEmpty":
				proof.NullAddress, proof.Fields, proof.AddressID, proof.AddressVersion = true, nil, "", ""
			case "readMissing":
				delete(proof.Fields, "recipient")
			case "readDrift":
				proof.Fields["address"] = shippingFieldEvidence{State: FieldStateValid, Value: "changed"}
			case "readTimeout":
				proof = shippingReadProof{Phase: "final", ContractOrd: 48, LocalCustomerID: intent.Customer.LocalCustomerID, TransportOutcome: TransportOutcomeTimeout}
				_, proof.Signals = extractApprovalSignals(Wire{Endpoint: ContractEndpointShippingRead}, proof.Phase)
			}
			if scenario == "readWrongProgress" || scenario == "readWrongBoth" {
				sqlExec("CREATE TRIGGER fail_progress BEFORE UPDATE ON contract_shipping_progress WHEN NEW.sticky=1 BEGIN SELECT RAISE(ABORT,'progress'); END")
			}
			if scenario == "readWrongClaim" || scenario == "readWrongBoth" {
				sqlExec("CREATE TRIGGER fail_claim BEFORE UPDATE ON contract_claims WHEN NEW.sticky=1 BEGIN SELECT RAISE(ABORT,'claim'); END")
			}
			if scenario == "readWrongHistory" {
				sqlExec("CREATE TRIGGER fail_history BEFORE INSERT ON contract_claim_history WHEN NEW.stage='conflict' BEGIN SELECT RAISE(ABORT,'history'); END")
			}
			if strings.HasPrefix(scenario, "readExpire") {
				sqlExec("UPDATE contract_claims SET lease_until_ms=1")
			}
			if scenario == "readOldTicket" {
				fake := ticket
				fake.RequestDigest = storeHash("wrong")
				_, err = service.CommitShippingRead(ctx, fake, proof)
				deny(err)
			}
			if scenario != "readInterrupted" {
				boundary, err = service.CommitShippingRead(ctx, ticket, proof)
				if scenario == "readOldTicket" || scenario == "readBeginAbort" || scenario == "readTimeout" {
					check(err)
					_, err = service.CommitShippingRead(ctx, ticket, proof)
					deny(err)
					return
				}
				deny(err)
			}
			sqlExec("DROP TRIGGER IF EXISTS fail_history")
			sqlExec("DROP TRIGGER IF EXISTS fail_progress")
			sqlExec("DROP TRIGGER IF EXISTS fail_claim")
			for range 2 {
				_, err = takeover()
				deny(err)
				_, err = service.CommitShippingRead(ctx, ticket, proof)
				deny(err)
				current, readErr := readContractClaim(ctx, env.app.DB, id)
				check(readErr)
				frozen := scenario == "readEmpty" || scenario == "readWrongCustomer" || scenario == "readMissing" || scenario == "readDrift" || scenario == "readWrongOrd"
				if current.Sticky != frozen || current.LeaseGeneration != 1 || !frozen && (current.InflightPhase != "shipping_final" || current.Revision != ticket.Boundary.ClaimRevision) {
					t.Fatalf("unexpected fence %+v", current)
				}
			}
			return
		}
		check(read("final"))
		if scenario == "restartFinal" {
			observe(StageFinal)
			sqlExec("CREATE TRIGGER abort_rebate BEFORE INSERT ON rebate_entries BEGIN SELECT RAISE(ABORT,'fail'); END")
			_, err = service.AttachVerified(ctx, AttachVerifiedRequest{Boundary: boundary, User: user, ApproveRevision: &revision, ContractNumber: intent.OrderNumber, RemoteOrd: 48, FinalObservationSeq: last.ObservationSeq, FinalObservationDigest: last.ObservationDigest, BindingDigest: binding.Digest, ExpectedRebateCents: contractRebate(snapshot)})
			deny(err)
			sqlExec("DROP TRIGGER abort_rebate")
			boundary, err = takeover()
			check(err)
			_, err = service.BeginObservation(ctx, BeginObservationRequest{Boundary: boundary, Stage: StagePreAddress, Endpoint: ContractEndpointDetail, RequestDigest: storeHash("read")})
			deny(err)
			_, err = service.BeginObservation(ctx, BeginObservationRequest{Boundary: boundary, Stage: StageFinal, Endpoint: ContractEndpointDetail, RequestDigest: storeHash("read")})
			deny(err)
			check(read("post_address"))
			check(read("final"))
			put.Boundary = boundary
			_, err = service.ConsumeWrite(ctx, put)
			deny(err)
		}
	}
	observe(StageFinal)
	if scenario == "afterFinal" {
		write, err = service.ConsumeWrite(ctx, request(WriteKindDetailPost))
		deny(err)
		t.Log("afterFinal granted", write.Granted, err)
		return
	}
	attach := AttachVerifiedRequest{Boundary: boundary, User: user, ApproveRevision: &revision, ContractNumber: intent.OrderNumber, RemoteOrd: 48, FinalObservationSeq: last.ObservationSeq, FinalObservationDigest: last.ObservationDigest, BindingDigest: binding.Digest, ExpectedRebateCents: contractRebate(snapshot), DirectCreate: scenario == "direct"}
	switch scenario {
	case "corruptLedger":
		sqlExec("UPDATE contract_write_ledger SET digest='broken'")
	case "rebateMismatch":
		attach.ExpectedRebateCents++
	case "orphanProgress":
		sqlExec("UPDATE contract_shipping_progress SET customer_id=999,zhibang_customer_id='999'")
	case "approved":
		attach.ApproveRevision = nil
	case "approvalAmount":
		sqlExec("CREATE TRIGGER mutate AFTER UPDATE OF state ON orders BEGIN UPDATE orders SET total_cents=total_cents+1; END")
	case "tailAmount":
		sqlExec("CREATE TRIGGER mutate AFTER INSERT ON contract_claim_history WHEN NEW.reason='attached' BEGIN UPDATE orders SET total_cents=total_cents+1; END")
	case "rollbackEvent":
		sqlExec("CREATE TRIGGER fail BEFORE INSERT ON order_events BEGIN SELECT RAISE(ABORT,'fail'); END")
	case "rollbackRebate":
		sqlExec("CREATE TRIGGER fail BEFORE INSERT ON rebate_entries BEGIN SELECT RAISE(ABORT,'fail'); END")
	case "rollbackExport":
		sqlExec("CREATE TRIGGER fail BEFORE INSERT ON contract_exports BEGIN SELECT RAISE(ABORT,'fail'); END")
	case "gap":
		sqlExec("DELETE FROM contract_observations WHERE observation_seq=2")
	case "ledger":
		sqlExec("DELETE FROM contract_write_ledger")
	case "tail":
		sqlExec("DELETE FROM contract_claim_history WHERE revision=?", boundary.ClaimRevision)
	case "orphan":
		sqlExec("DELETE FROM contract_observations WHERE stage='final'")
	case "crossOrder":
		sqlExec(`UPDATE contract_claim_history SET detail_json=replace(detail_json,?,?)`, id, "other-order")
	case "plan":
		sqlExec("UPDATE contract_detail_plans SET target_json='{}'")
	case "fakeDirect":
		attach.DirectCreate = true
	case "finalAmount":
		sqlExec("UPDATE orders SET total_cents=total_cents+1 WHERE id=?", id)
	case "badfinal":
		attach.FinalObservationDigest = storeHash("wrong")
	case "rollback":
		sqlExec("CREATE TRIGGER fail_attach BEFORE INSERT ON contract_claim_history WHEN NEW.reason='attached' BEGIN SELECT RAISE(ABORT,'fail'); END")
	}
	result, err := service.AttachVerified(ctx, attach)
	switch scenario {
	case "direct", "finance", "selected", "timeout", "stale", "reentry", "release", "approved", "restartFinal", "fullLifecycle":
		check(err)
		if result.ApprovedEventInserted == (scenario == "approved") || !result.RebateVerified {
			t.Fatal("missing atomic approval")
		}
		result, err = service.AttachVerified(ctx, attach)
		check(err)
		if !result.AlreadyAttached {
			t.Fatal("missing reentry")
		}
		if scenario == "fullLifecycle" {
			var history string
			check(env.app.DB.QueryRow("SELECT group_concat(detail_json) FROM contract_claim_history WHERE order_id=?", id).Scan(&history))
			if strings.Contains(history, boundary.LeaseToken) || strings.Contains(history, "Bearer ") || strings.Contains(history, "Authorization") {
				t.Fatal("sensitive material in journal")
			}
			prior, loadErr := service.LoadPriorObservation(ctx, id)
			check(loadErr)
			if len(prior.FirstReadRows) != 2 || len(prior.LatestRows) != 2 || len(prior.SentSubset) != 1 || prior.ObservationDigest != previous {
				t.Fatal("incomplete prior")
			}
		}
		if scenario == "reentry" {
			sqlExec("UPDATE rebate_entries SET amount_cents=amount_cents+1")
			_, err = service.AttachVerified(ctx, attach)
			deny(err)
		}
	default:
		deny(err)
		label := map[string]string{"corruptLedger": "ledger", "ledger": "tail", "orphanProgress": "orphan", "fakeDirect": "direct", "badParent": "badfinal", "gap": "gap", "plan": "plan"}[scenario]
		if label != "" {
			t.Log(label, readSevenCounts(t, env, id, 0).String(), result.ApprovedEventInserted, err)
		}
		var effects int
		check(env.app.DB.QueryRow(`SELECT (SELECT count(*) FROM order_events WHERE action='approved')+(SELECT count(*) FROM rebate_entries)+(SELECT count(*) FROM contract_exports WHERE zhibang_id IS NOT NULL)+(SELECT count(*) FROM orders WHERE state='approved')`).Scan(&effects))
		if effects != 0 {
			t.Fatalf("unexpected effects %d", effects)
		}
	}
}
