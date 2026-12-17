package sales

import (
	"context"
	"encoding/json"
	"testing"
)

func TestSystemFreightOriginal(test *testing.T) {
	binding := storeHash("creation")
	for _, scenario := range []string{"system", "explicit", "unknown", "manual", "version", "duplicate", "missing", "changed", "other", "zero", "negative", "leading"} {
		test.Run(scenario, func(sub *testing.T) {
			cell := Object{"Id": "103", "source": "system", "value": "0"}
			doc := Object{"contract_version": "v1", "initial_freight": []any{cell}}
			lines := []Object{{"Id": "103", freightTotalKey: "0", freightUnitKey: ""}}
			targets := map[int64]map[string]string{103: {freightTotalKey: "10.00", freightUnitKey: "20.00"}}
			version, reference := "v1", binding
			switch scenario {
			case "explicit", "unknown", "manual":
				cell["source"] = scenario
			case "version":
				version = "v2"
			case "duplicate":
				doc["initial_freight"] = []any{cell, cell}
			case "missing":
				delete(lines[0], freightTotalKey)
			case "changed":
				lines[0][freightTotalKey] = "0.00"
			case "other":
				reference = storeHash("other")
			case "zero":
				targets[103][freightTotalKey] = "0"
			case "negative":
				targets[103][freightTotalKey] = "-1"
			case "leading":
				cell["Id"] = "0103"
			}
			rows, err := prepareCompletionRows(lines, targets, readInitialFreight(doc, 1, binding), version, reference)
			if scenario != "system" {
				if err == nil {
					sub.Fatal(rows)
				}
				return
			}
			if err != nil || len(rows) != 1 || Obj(rows[0]["expected_fields"])[freightTotalKey] != "0" || Obj(rows[0]["expected_fields"])[freightUnitKey] != "" {
				sub.Fatal(rows, err)
			}
		})
	}
}

func TestSystemFreightReverseRowsAndManualZero(test *testing.T) {
	binding := storeHash("synchronous creation")
	lines := []Object{{"Id": "104", freightTotalKey: "0", freightUnitKey: ""}, {"Id": "103", freightTotalKey: "0", freightUnitKey: ""}}
	doc := Object{"contract_version": "created-v1", "initial_freight": []any{Object{"Id": "103", "source": "system", "value": "0"}, Object{"Id": "104", "source": "explicit", "value": "0"}}}
	proof := readInitialFreight(doc, 2, binding)
	if !proof.matches(lines, "created-v1", binding) {
		test.Fatal("reverse rows must retain ID binding")
	}
	targets := map[int64]map[string]string{103: {freightTotalKey: "10.00", freightUnitKey: "20.00"}}
	rows, err := prepareCompletionRows(lines, targets, proof, "created-v1", binding)
	if err != nil || len(rows) != 1 || rows[0]["row_id"] != int64(103) {
		test.Fatal(rows, err)
	}
	for _, version := range []string{"manual-v2", "created-v1"} {
		candidate := targets
		if version == "created-v1" {
			candidate = map[int64]map[string]string{104: {freightTotalKey: "10.00"}}
		}
		if _, err = prepareCompletionRows(lines, candidate, proof, version, binding); err == nil {
			test.Fatal("manual or explicit zero was writable", version)
		}
	}
	var restored initialFreightEvidence
	if json.Unmarshal([]byte(jsonText(proof)), &restored) != nil || !restored.matches(lines, "created-v1", binding) || restored.matches(lines, "manual-v2", binding) {
		test.Fatal("replay changed creation baseline")
	}
}

func TestCompletionOriginalValues(test *testing.T) {
	const prefix = "sysIcusIInheritIdIidI"
	line := Object{"Id": "103", prefix + "4102": "正常", prefix + "4023": "模拟物流", prefix + "4089": "", prefix + "4090": "", prefix + "4091": "0"}
	targets := map[int64]map[string]string{103: {prefix + "4090": "0"}}
	rows, err := completionRows([]Object{line}, targets)
	if err != nil || len(rows) != 1 || Obj(rows[0]["expected_fields"])[prefix+"4090"] != "" || Obj(rows[0]["fields"])[prefix+"4090"] != "0" {
		test.Fatal(rows, err)
	}
	if _, err = completionRows([]Object{line, {"Id": json.Number("103")}}, targets); err == nil {
		test.Fatal("duplicate ID")
	}
	for _, suffix := range []string{"4091", "4102", "4023", "4637"} {
		if _, err = completionRows([]Object{line}, map[int64]map[string]string{103: {prefix + suffix: "1"}}); err == nil {
			test.Fatal(suffix)
		}
	}
	delete(line, prefix+"4090")
	if _, err = completionRows([]Object{line}, targets); err == nil {
		test.Fatal("missing original")
	}
}

func TestCompletionSubmissionFrozenBytes(test *testing.T) {
	intent := FrozenIntent{Instance: "source", OrderID: UUID(), ReturnRevision: 2, Creation: &contractProof{Instance: UUID(), Tenant: "loopback", CompletionSchema: completionSubmissionSchema}}
	body := Object{"customer_id": 7, "expected_number": "S1", "expected_contract_version": "v1", "expected_non_address_digest": "bill1_" + "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "rows": []Object{{"row_id": 97, "fields": Object{freightUnitKey: "20.00", freightTotalKey: "10.00"}, "expected_fields": Object{freightUnitKey: "", freightTotalKey: "0"}}}}
	raw, key, err := prepareCompletionSubmission(intent, 65, body)
	if err != nil || key == nil || key.Body != string(raw) || key.path() != "/v1/contracts/65/completion-submissions" || body["request_id"] != nil {
		test.Fatal(key, err)
	}
	var restored detailSubmissionIntent
	if json.Unmarshal([]byte(jsonText(key)), &restored) != nil || !restored.valid(intent, 65, contractSHA256Hex(raw)) {
		test.Fatal("replay")
	}
	doc := Object{"schema": completionSubmissionSchema, "tenant": "loopback", "ord": json.Number("65"), "request_id": key.ID, "request_digest": key.Digest, "ok": true, "state": "confirmed", "attempted": true, "upstream_report": "saved", "independently_verified": true, "readback_matches": true, "actual_save_count": nil, "retry_allowed": false, "contract_version": "v2", "approval_status": "无需审批", "approver_present": false}
	if !restored.confirmed(200, doc) {
		test.Fatal("confirmed")
	}
	for _, field := range []string{"ok", "attempted", "readback_matches", "independently_verified", "approver_present", "tenant", "contract_version", "approval_status", "request_digest"} {
		candidate := Object{}
		for name, value := range doc {
			candidate[name] = value
		}
		switch field {
		case "approver_present":
			candidate[field] = true
		case "ok", "attempted", "readback_matches", "independently_verified":
			candidate[field] = false
		default:
			candidate[field] = ""
		}
		if restored.confirmed(200, candidate) {
			test.Fatal(field)
		}
	}
	if restored.confirmed(202, doc) || restored.confirmed(504, doc) {
		test.Fatal("unknown result promoted")
	}
	restored.Body += "\n"
	if restored.valid(intent, 65, key.BodyDigest) {
		test.Fatal("changed actual bytes accepted")
	}
}

func TestCandidateIdentityReadOnly(test *testing.T) {
	for _, example := range []struct {
		ord, customer   any
		reported, owner string
	}{{nil, nil, "", ""}, {nil, json.Number("7"), "", ""}, {json.Number("48"), nil, "48", ""}, {json.Number("49"), json.Number("7"), "49", ""}, {json.Number("48"), json.Number("8"), "48", "8"}, {json.Number("48"), json.Number("7"), "48", "7"}} {
		out := Object{"ownership": "unconfirmed", "requested_ord": "48"}
		showCandidateIdentity(out, Object{"Htid": "S1", "CompanyName": "同名客户", "ord": example.ord, "CompanyId": example.customer}, "S1", 48)
		if Str(out["reported_ord"]) != example.reported || Str(out["reported_customer_id"]) != example.owner || out["ownership"] != "unconfirmed" {
			test.Fatal(out)
		}
	}
}

func TestSubmissionWireReplay(test *testing.T) {
	intent := FrozenIntent{Instance: "fixture", OrderID: UUID(), ReturnRevision: 3, Creation: &contractProof{Instance: UUID(), Tenant: "loopback", DetailSubmissionSchema: detailSubmissionSchema}}
	body := Object{"rows": []Object{{"row_id": 97, "business_type": "赠送"}}}
	raw, key, err := prepareDetailSubmission(intent, 65, body)
	if err != nil || key == nil || key.Digest != submissionDigest(65, raw) || body["request_id"] != nil {
		test.Fatal(err)
	}
	doc := Object{"schema": detailSubmissionSchema, "tenant": key.Tenant, "ord": 65, "request_id": key.ID, "request_digest": key.Digest, "state": "confirmed", "ok": true, "attempted": true, "upstream_report": "saved", "readback_matches": true, "independently_verified": true, "actual_save_count": nil, "retry_allowed": false}
	wire := Wire{Method: "POST", Path: "/v1/contracts/65/detail-submissions", HTTP: 200, Endpoint: ContractEndpointDetailPatch, TransportOutcome: TransportOutcomeOK, RequestDigest: key.BodyDigest, Raw: []byte(jsonText(doc))}
	wire.RawDigest = contractSHA256Hex(wire.Raw)
	subset := map[int64]map[string]string{97: {contractBusiness: "赠送"}}
	journal := storeJournal{Writes: []storeEvent{{Kind: WriteKindDetailPost, DetailSubmission: key}}}
	result := key.outcome(wire, subset)
	var restored writeOutcomeRecord
	if json.Unmarshal([]byte(jsonText(result)), &restored) != nil || !journal.matchesSubmission(WriteKindDetailPost, &restored) {
		test.Fatal("replay")
	}
	if reason, problem := outcomeReason(approvalVersion, WriteKindDetailPost, &restored); problem != nil || reason != "" || result.State != "returned" {
		test.Fatal(reason, problem, result)
	}
	restored.Report.Submission.ID = UUID()
	if journal.matchesSubmission(WriteKindDetailPost, &restored) {
		test.Fatal("substituted key")
	}
	for _, status := range []int{202, 404, 409, 504} {
		wire.HTTP = status
		if key.outcome(wire, subset).State != "uncertain" {
			test.Fatal(status)
		}
	}
}

func TestDetailSubmissionEvidence(test *testing.T) {
	raw := []byte(`{"request_id":"123e4567-e89b-42d3-a456-426614174000","rows":[{"row_id":97,"business_type":"赠送"}]}`)
	key := detailSubmissionIntent{ID: "123e4567-e89b-42d3-a456-426614174000", Digest: submissionDigest(65, raw), BodyDigest: contractSHA256Hex(raw), Tenant: "loopback", Instance: UUID(), Source: "fixture", OrderID: UUID(), Revision: 2, Ord: 65}
	if key.Digest != "e50a710ada68aac036393041341f4cec58dbae4eec6a45b7da3de3f916a3cddc" || submissionDigest(65, append(raw, '\n')) == key.Digest {
		test.Fatal("digest")
	}
	intent := FrozenIntent{Instance: key.Source, OrderID: key.OrderID, ReturnRevision: key.Revision, Creation: &contractProof{DetailSubmissionSchema: detailSubmissionSchema, Tenant: key.Tenant, Instance: key.Instance}}
	event := storeEvent{Kind: WriteKindDetailPost, Request: key.BodyDigest, DetailSubmission: &key}
	var restored storeEvent
	if json.Unmarshal([]byte(jsonText(event)), &restored) != nil || restored.DetailSubmission == nil || !restored.DetailSubmission.valid(intent, 65, key.BodyDigest) {
		test.Fatal("operation binding")
	}
	doc := Object{"schema": detailSubmissionSchema, "tenant": key.Tenant, "ord": json.Number("65"), "request_id": key.ID, "request_digest": key.Digest, "state": "confirmed", "ok": true, "attempted": true, "upstream_report": "saved", "readback_matches": true, "independently_verified": true, "actual_save_count": nil, "retry_allowed": false}
	if !key.confirmed(200, doc) {
		test.Fatal("positive evidence")
	}
	for field, bad := range (Object{"schema": "v2", "tenant": "other", "ord": "65", "request_id": UUID(), "request_digest": key.BodyDigest, "state": "pending", "ok": false, "attempted": nil, "upstream_report": "unknown", "readback_matches": false, "independently_verified": false, "actual_save_count": 1, "retry_allowed": true}) {
		original := doc[field]
		doc[field] = bad
		if key.confirmed(200, doc) {
			test.Fatal(field)
		}
		doc[field] = original
	}
	doc["state"], doc["ok"], doc["upstream_report"] = "pending", false, "unknown"
	calls := 0
	service := contractService{querySubmission: func(_ context.Context, actual detailSubmissionIntent) bool {
		calls++
		if key != actual {
			test.Fatal("changed request")
		}
		return actual.confirmed(202, doc)
	}}
	journal := storeJournal{Intent: intent, Writes: []storeEvent{restored}}
	for round := 0; round < 3; round++ {
		out := Object{}
		service.inspectSubmission(test.Context(), &journal, 65, out)
		if out["detail_submission"] != "unconfirmed" {
			test.Fatal(out)
		}
	}
	journal.Intent.ReturnRevision++
	service.inspectSubmission(test.Context(), &journal, 65, Object{})
	if calls != 3 {
		test.Fatal(calls)
	}
}
