package sales

import (
	"encoding/json"
	"strings"
)

type detailSaveEvidence struct {
	Submission              *detailSubmissionIntent `json:",omitempty"`
	Ord, Attempts           int64
	Rows                    int
	RowDigest, Notes, Shape string
	RootOK, InvalidSaved    bool
}

func exactKeys(doc Object, keys ...string) bool {
	if len(doc) != len(keys) {
		return false
	}
	for _, key := range keys {
		if _, ok := doc[key]; !ok {
			return false
		}
	}
	return true
}

func protocolInteger(value any) int64 {
	number, ok := value.(json.Number)
	if !ok {
		return 0
	}
	parsed, err := number.Int64()
	if err != nil || parsed <= 0 {
		return 0
	}
	return parsed
}

func sentBusiness(subset map[int64]map[string]string) map[int64]string {
	values := make(map[int64]string, len(subset))
	for id, fields := range subset {
		values[id] = fields[contractBusiness]
	}
	return values
}

func detailOutcome(wire Wire, ord int64, subset map[int64]map[string]string) writeOutcomeRecord {
	doc, signals := extractApprovalSignals(wire, string(WriteKindDetailPost))
	proof := &detailSaveEvidence{RootOK: doc["ok"] == true, Shape: "invalid", Notes: "missing"}
	result := writeOutcomeRecord{State: "rejected", RequestDigest: wire.RequestDigest, ResponseDigest: wire.RawDigest, Signals: signals, HTTPStatus: wire.HTTP, TransportOutcome: wire.TransportOutcome, Saved: reportedSaved(doc), Report: proof}
	if wire.HTTP == 504 && len(wire.Raw) == 0 && wire.Parsed == nil && isTransientContractTransport(wire) {
		result.State, proof.Shape = "uncertain", "timeout"
		return result
	}
	report := Obj(doc["report"])
	_, provided := report["saved"]
	proof.InvalidSaved = provided && result.Saved == nil
	proof.Ord, proof.Attempts = protocolInteger(report["ord"]), protocolInteger(report["attempts"])
	keys := []string{"ord", "saved", "attempts", "rows"}
	if raw, present := report["notes"]; present {
		keys = append(keys, "notes")
		notes, ok := raw.([]any)
		proof.Notes = "invalid"
		if !ok {
			return result
		}
		for _, note := range notes {
			if _, ok := note.(string); !ok {
				return result
			}
		}
		proof.Notes = "empty"
		if len(notes) > 0 && !(len(notes) == 1 && notes[0] == "未找到 4102 options，已跳过校验（业务类型列没有可用的 source.options）") {
			proof.Notes = "present"
		}
	}
	rows, ok := report["rows"].([]any)
	if wire.HTTP != 200 || wire.TransportOutcome != TransportOutcomeOK || len(wire.Raw) == 0 || wire.Method != "POST" || wire.Path != "/v1/contracts/"+formatPositiveOrd(ord)+"/detail-fields" || signals.veto() || !exactKeys(doc, "ok", "report") || !proof.RootOK || !exactKeys(report, keys...) || proof.Ord != ord || proof.Attempts == 0 || result.Saved == nil || !ok || len(rows) == 0 || len(rows) != len(subset) {
		return result
	}
	actual := map[int64]string{}
	for _, raw := range rows {
		row := Obj(raw)
		id := protocolInteger(row["row_id"])
		business, valid := row["business_type"].(string)
		_, previous := row["previous"].(string)
		_, duplicate := actual[id]
		if !exactKeys(row, "row_id", "business_type", "previous") || id == 0 || subset[id] == nil || duplicate || !valid || !previous {
			return result
		}
		if expected := subset[id][contractBusiness]; expected != "" {
			if business != expected {
				return result
			}
			actual[id] = business
		} else {
			actual[id] = ""
		}
	}
	proof.Rows, proof.RowDigest, proof.Shape = len(actual), storeHash(actual), "report"
	if *result.Saved && proof.Notes != "present" {
		result.State = "returned"
	}
	return result
}

func validShippingDocument(doc Object, write bool) bool {
	version, _ := doc["contract_version"].(string)
	keys := []string{"ok", "ord", "customer_id", "contract_version", "shipping_address"}
	if revision, present := doc["address_revision"]; present {
		if _, valid := shippingOpaque(revision); !valid {
			return false
		}
		keys = append(keys, "address_revision")
	}
	if !exactKeys(doc, keys...) || doc["ok"] != true || protocolInteger(doc["ord"]) == 0 || protocolInteger(doc["customer_id"]) == 0 || strings.TrimSpace(version) == "" {
		return false
	}
	if doc["shipping_address"] == nil {
		return !write
	}
	address := Obj(doc["shipping_address"])
	if !exactKeys(address, "recipient", "mobile", "phone", "address", "postal_code") {
		return false
	}
	for _, field := range address {
		if _, ok := field.(string); !ok && field != nil {
			return false
		}
	}
	return true
}

func apiTimeout(doc Object) bool {
	failure := Obj(doc["error"])
	_, message := failure["message"].(string)
	_, hint := failure["hint"].(string)
	return exactKeys(doc, "ok", "error") && doc["ok"] == false && exactKeys(failure, "code", "message", "hint") && failure["code"] == "upstream_timeout" && message && (hint || failure["hint"] == nil)
}

func observationMatches(doc Object, proof *shippingReadProof) bool {
	if !exactKeys(doc, "ok", "write_allowed", "requested_ord", "contract_version", "reported_ord", "reported_customer_id", "number", "ownership_verified", "shipping_address", "approval_status", "current_approver", "non_address_digest", "non_address_matches", "field_types") || doc["write_allowed"] != false || doc["ownership_verified"] != false || !exactContractNumber(doc["requested_ord"], proof.ContractOrd) || doc["approval_status"] != "无需审批" || doc["current_approver"] != "" {
		return false
	}
	if proof.NullAddress {
		return doc["shipping_address"] == nil
	}
	address := Obj(doc["shipping_address"])
	if !exactKeys(address, "recipient", "mobile", "phone", "address", "postal_code", "source_key", "area_key", "delivery_remark") || len(proof.Fields) != 5 {
		return false
	}
	for key, value := range address {
		text, ok := value.(string)
		if !ok {
			return false
		}
		switch key {
		case "source_key":
			if !shippingCanonicalUint(text) {
				return false
			}
		case "area_key":
			if text != "0" && !shippingCanonicalUint(text) {
				return false
			}
		case "delivery_remark":
		default:
			field, present := proof.Fields[key]
			if !present || text != field.Value {
				return false
			}
		}
	}
	return true
}

func observationBinding(proof *shippingReadProof) string {
	return storeHash([]any{proof.Phase, proof.ObservationDigest, proof.ResponseDigest, proof.ContractOrd, proof.RemoteCustomerID, proof.ContractVersion, proof.Baseline, proof.MatchEvidence, proof.NullAddress, proof.Fields, "无需审批", ""})
}
