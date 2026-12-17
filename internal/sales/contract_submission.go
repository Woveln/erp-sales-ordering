package sales

import (
	"context"
	"strings"
)

const detailSubmissionSchema = "detail-submission/v1"
const completionSubmissionSchema = "completion-submission/v1"

type initialFreightEvidence struct {
	Version, Binding string
	Rows             map[int64]initialFreightCell
}
type initialFreightCell struct{ Source, Value string }

func readInitialFreight(doc Object, count int, binding string) *initialFreightEvidence {
	version, _ := doc["contract_version"].(string)
	lines, ok := doc["initial_freight"].([]any)
	if !ok || count <= 0 || len(lines) != count || strings.TrimSpace(version) == "" || !storeDigestValid(binding) {
		return nil
	}
	proof := &initialFreightEvidence{Version: version, Binding: binding, Rows: map[int64]initialFreightCell{}}
	for _, item := range lines {
		row := Obj(item)
		idText, _ := row["Id"].(string)
		id := parsePositiveOrd(idText)
		source, _ := row["source"].(string)
		value, valid := row["value"].(string)
		if !exactKeys(row, "Id", "source", "value") || id <= 0 || formatPositiveOrd(id) != idText || proof.Rows[id].Source != "" || !valid || source != "system" && source != "explicit" && source != "unknown" {
			return nil
		}
		proof.Rows[id] = initialFreightCell{source, value}
	}
	return proof
}

func (proof *initialFreightEvidence) matches(lines []Object, version, binding string) bool {
	if proof == nil || proof.Version != version || proof.Binding != binding || !storeDigestValid(binding) || len(lines) == 0 || len(lines) != len(proof.Rows) {
		return false
	}
	seen := map[int64]bool{}
	for _, line := range lines {
		id, state := parseExactPositiveID(line["Id"])
		cell, found := proof.Rows[id]
		if state != FieldStateValid || seen[id] || !found || line[freightTotalKey] != cell.Value {
			return false
		}
		seen[id] = true
	}
	return true
}

func completionRows(lines []Object, targets map[int64]map[string]string) ([]Object, error) {
	return prepareCompletionRows(lines, targets, nil, "", "")
}

func prepareCompletionRows(lines []Object, targets map[int64]map[string]string, proof *initialFreightEvidence, version, binding string) ([]Object, error) {
	verified := proof.matches(lines, version, binding)
	seen := map[int64]bool{}
	rows := []Object{}
	for _, line := range lines {
		id, state := parseExactPositiveID(line["Id"])
		if state != FieldStateValid || seen[id] {
			return nil, storeInvalid()
		}
		seen[id] = true
		changes, selected := targets[id]
		if !selected {
			continue
		}
		expected, fields := Object{}, Object{}
		row := Object{"row_id": id, "expected_fields": expected}
		for field, target := range changes {
			prior, ok := line[field].(string)
			amount, amountState := parseExactFixed(target, 2)
			systemZero := verified && field == freightTotalKey && prior == "0" && proof.Rows[id].Source == "system" && amountState == FieldStateValid && amount > 0
			if !ok || prior != "" && !systemZero || strings.TrimSpace(target) == "" {
				return nil, storeInvalid()
			}
			expected[field] = prior
			switch field {
			case "sysIcusIInheritIdIidI4102":
				row["business_type"] = target
			case "sysIcusIInheritIdIidI4023", "sysIcusIInheritIdIidI4089", "sysIcusIInheritIdIidI4090", "sysIcusIInheritIdIidI4091":
				fields[field] = target
			default:
				return nil, storeInvalid()
			}
		}
		if len(expected) == 0 {
			return nil, storeInvalid()
		}
		if len(fields) > 0 {
			row["fields"] = fields
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 || len(rows) != len(targets) {
		return nil, storeInvalid()
	}
	return rows, nil
}

func prepareDetailSubmission(intent FrozenIntent, ord int64, body Object) ([]byte, *detailSubmissionIntent, error) {
	proof := intent.Creation
	if proof == nil || proof.DetailSubmissionSchema == "" {
		raw, err := marshalContractRequestOnce(ContractEndpointDetailPatch, ContractEnvelopeRequest{Body: body})
		return raw, nil, err
	}
	if _, exists := body["request_id"]; exists || body == nil {
		return nil, nil, storeInvalid()
	}
	key := &detailSubmissionIntent{ID: UUID(), Ord: ord, Source: intent.Instance, Instance: proof.Instance, Tenant: proof.Tenant, OrderID: intent.OrderID, Revision: intent.ReturnRevision}
	payload := Object{"request_id": key.ID}
	for field, value := range body {
		payload[field] = value
	}
	raw, err := marshalContractRequestOnce(ContractEndpointDetailPatch, ContractEnvelopeRequest{Body: payload})
	if err != nil {
		return nil, nil, err
	}
	key.BodyDigest, key.Digest = contractSHA256Hex(raw), submissionDigest(ord, raw)
	if !key.valid(intent, ord, key.BodyDigest) {
		return nil, nil, storeInvalid()
	}
	return raw, key, nil
}

type detailSubmissionIntent struct {
	ID, Digest, BodyDigest, Instance, Tenant, OrderID, Source string
	Ord, Revision                                             int64
}

func submissionDigest(ord int64, raw []byte) string {
	return contractSHA256Hex(append([]byte(detailSubmissionSchema+"\n"+formatPositiveOrd(ord)+"\n"), raw...))
}

func (key detailSubmissionIntent) outcome(wire Wire, subset map[int64]map[string]string) writeOutcomeRecord {
	doc, signals := extractApprovalSignals(wire, string(WriteKindDetailPost))
	report := &detailSaveEvidence{Shape: "invalid"}
	result := writeOutcomeRecord{State: "uncertain", RequestDigest: key.BodyDigest, ResponseDigest: wire.RawDigest, Signals: signals, HTTPStatus: wire.HTTP, TransportOutcome: wire.TransportOutcome, Report: report}
	if wire.Method != "POST" || wire.Path != "/v1/contracts/"+formatPositiveOrd(key.Ord)+"/detail-submissions" || wire.RequestDigest != key.BodyDigest || wire.TransportOutcome != TransportOutcomeOK || len(wire.Raw) == 0 || signals.veto() || signals.BridgeShape != detailSubmissionSchema || !key.confirmed(wire.HTTP, doc) {
		return result
	}
	saved := true
	result.State, result.Saved = "returned", &saved
	report.Shape, report.RootOK, report.Ord = detailSubmissionSchema, true, key.Ord
	report.Rows, report.RowDigest = len(subset), storeHash(sentBusiness(subset))
	report.Submission = &key
	return result
}

func (journal *storeJournal) matchesSubmission(kind WriteKind, result *writeOutcomeRecord) bool {
	if kind != WriteKindDetailPost {
		return true
	}
	if len(journal.Writes) == 0 {
		return false
	}
	key := journal.Writes[len(journal.Writes)-1].DetailSubmission
	if key == nil {
		return result.Report == nil || result.Report.Submission == nil && result.Report.Shape != detailSubmissionSchema
	}
	if result.State != "returned" {
		return result.Report != nil && result.Report.Shape == "invalid"
	}
	return result.Report != nil && result.Report.Shape == detailSubmissionSchema && result.Report.Submission != nil && *result.Report.Submission == *key && result.RequestDigest == key.BodyDigest
}

func (key detailSubmissionIntent) valid(intent FrozenIntent, ord int64, bodyDigest string) bool {
	proof := intent.Creation
	canonical, problem := canonicalUUID(key.ID)
	return proof != nil && proof.DetailSubmissionSchema == detailSubmissionSchema && proof.Tenant == "loopback" && key.Tenant == proof.Tenant && key.Instance == proof.Instance && key.Instance != "" && key.Source == intent.Instance && key.Source != "" && key.OrderID == intent.OrderID && key.OrderID != "" && key.Revision == intent.ReturnRevision && key.Ord == ord && ord > 0 && problem == "" && canonical == key.ID && len(key.ID) == 36 && key.ID[14] == '4' && strings.ContainsRune("89ab", rune(key.ID[19])) && storeDigestValid(key.Digest) && key.BodyDigest == bodyDigest && storeDigestValid(bodyDigest)
}

func (key detailSubmissionIntent) confirmed(status int, doc Object) bool {
	return status == 200 && exactKeys(doc, "schema", "tenant", "ord", "request_id", "request_digest", "ok", "state", "attempted", "upstream_report", "independently_verified", "readback_matches", "actual_save_count", "retry_allowed") && doc["schema"] == detailSubmissionSchema && doc["tenant"] == key.Tenant && exactContractNumber(doc["ord"], key.Ord) && doc["request_id"] == key.ID && doc["request_digest"] == key.Digest && doc["state"] == "confirmed" && doc["ok"] == true && doc["attempted"] == true && doc["upstream_report"] == "saved" && doc["independently_verified"] == true && doc["readback_matches"] == true && doc["actual_save_count"] == nil && doc["retry_allowed"] == false
}

func (service *contractService) inspectSubmission(ctx context.Context, journal *storeJournal, ord int64, out Object) {
	for _, event := range journal.Writes {
		key := event.DetailSubmission
		if event.Kind != WriteKindDetailPost || key == nil {
			continue
		}
		out["detail_submission"] = "unconfirmed"
		if service.querySubmission != nil && key.valid(journal.Intent, ord, event.Request) && service.querySubmission(ctx, *key) {
			out["detail_submission"] = "confirmed"
		}
		return
	}
}
