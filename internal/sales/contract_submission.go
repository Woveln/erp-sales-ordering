package sales

import (
	"context"
	"strings"
)

const detailSubmissionSchema = "detail-submission/v1"
const completionSubmissionSchema = "completion-submission/v1"

func completionEnabled(intent FrozenIntent) bool {
	return intent.Creation != nil && intent.Creation.Tenant == "loopback" && intent.Creation.CompletionSchema == completionSubmissionSchema
}

func initialBinding(proof *initialFreightEvidence) string {
	if proof == nil {
		return ""
	}
	return proof.Binding
}

const rebateUnitKey = "sysIcusIInheritIdIidI4092"
const rebateTotalKey = "sysIcusIInheritIdIidI4093"

func fillableFreightCell(row ObservedRow, key string) bool {
	cell, exists := row.CustomCells[key]
	if !exists || cell.State != FieldStateZero {
		return exists && cell.State == FieldStateBlank
	}
	if row.InitialZeroPair[key] {
		return key == freightTotalKey && row.CustomCells[freightUnitKey].State == FieldStateBlank || key == rebateTotalKey && row.CustomCells[rebateUnitKey].State == FieldStateBlank
	}
	return key == freightTotalKey && row.SystemFreight != nil && row.SystemFreight.Rows[row.RowID] == (initialFreightCell{Source: "system", Value: "0"}) && row.OriginalFields[key] == "0"
}

// Use the same frozen native targets at first read and at the write boundary.
// Auxiliary columns are stored separately from custom TargetFields.
func fillablePlanTarget(intent FrozenIntent, row ObservedRow, key string) string {
	line := intent.Lines[row.SnapshotIndex]
	for _, desc := range intent.FieldTable.RowNativeFields {
		if isPatchableNativeField(desc) && customFieldWireKey(desc) == key {
			if fillableDetailCell(row, key, desc) {
				return lineTargetForCustomField(line, desc)
			}
			return ""
		}
	}
	if fillableFreightCell(row, key) {
		return line.TargetFields[key]
	}
	return ""
}

func fillableDetailCell(row ObservedRow, key string, desc EndpointFieldDescriptor) bool {
	if isAuxiliaryField(desc) {
		cell, exists := row.CustomCells[key]
		return exists && (cell.State == FieldStateBlank || cell.State == FieldStateZero)
	}
	return fillableFreightCell(row, key)
}

func initialFromRows(rows []ObservedRow) *initialFreightEvidence {
	for _, row := range rows {
		if row.SystemFreight != nil {
			return row.SystemFreight
		}
	}
	return nil
}

func completionOriginalRows(rows []ObservedRow) []Object {
	result := make([]Object, 0, len(rows))
	for _, row := range rows {
		value := Object{"Id": formatPositiveOrd(row.RowID)}
		for key, original := range row.OriginalFields {
			value[key] = original
		}
		result = append(result, value)
	}
	return result
}

func validCompletionBody(intent FrozenIntent, obs Observation, targets map[int64]map[string]string, body Object) bool {
	keys := []string{"request_id", "customer_id", "expected_number", "expected_contract_version", "expected_non_address_digest", "rows"}
	if intent.Shipping.Selected {
		keys = append(keys, "shipping_selection")
		selection := Obj(body["shipping_selection"])
		if !exactKeys(selection, "address_id", "expected_address_version") || selection["address_id"] != intent.Shipping.AddressID || selection["expected_address_version"] != intent.Shipping.AddressVersion {
			return false
		}
	}
	if !completionEnabled(intent) || obs.Identity.Approval == nil || !exactKeys(body, keys...) || !exactContractNumber(body["customer_id"], intent.Customer.TrustedRemoteCustomerID) || body["expected_number"] != intent.OrderNumber || body["expected_contract_version"] != obs.Identity.Approval.ContractVersion || strings.TrimSpace(obs.Identity.Approval.ContractVersion) == "" {
		return false
	}
	digest, _ := body["expected_non_address_digest"].(string)
	initial := initialFromRows(obs.Rows)
	rows, err := prepareCompletionRows(completionOriginalRows(obs.Rows), targets, initial, obs.Identity.Approval.ContractVersion, initialBinding(initial))
	return err == nil && validBillDigest(digest) && storeHash(rows) == storeHash(body["rows"])
}

func (service *contractService) completionBody(ctx context.Context, intent FrozenIntent, obs Observation, targets map[int64]map[string]string) (Object, error) {
	if obs.Binding == nil || obs.Identity.Approval == nil {
		return nil, storeInvalid()
	}
	initial := initialFromRows(obs.Rows)
	rows, err := prepareCompletionRows(completionOriginalRows(obs.Rows), targets, initial, obs.Identity.Approval.ContractVersion, initialBinding(initial))
	if err != nil {
		return nil, err
	}
	ord, version := obs.Binding.RemoteOrd, obs.Identity.Approval.ContractVersion
	wire, err := service.ReadShippingEnvelope(ctx, ContractEndpoint{Kind: ContractEndpointShippingRead, Method: "POST", Path: "/v1/contracts/" + formatPositiveOrd(ord) + "/shipping-observation", OrderID: intent.OrderID}, ContractEnvelopeRequest{Body: Object{"expected_number": intent.OrderNumber, "expected_contract_version": version}})
	doc := wire.Parsed
	digest, _ := doc["non_address_digest"].(string)
	match, present := doc["non_address_matches"]
	if err != nil || wire.TransportOutcome != TransportOutcomeOK || wire.HTTP != 200 || len(wire.Raw) == 0 || contractSHA256Hex(wire.Raw) != wire.RawDigest || !exactKeys(doc, "ok", "write_allowed", "requested_ord", "contract_version", "reported_ord", "reported_customer_id", "number", "ownership_verified", "shipping_address", "approval_status", "current_approver", "non_address_digest", "non_address_matches", "field_types") || doc["ok"] != true || doc["number"] != intent.OrderNumber || doc["contract_version"] != version || !exactContractNumber(doc["reported_ord"], ord) || !exactContractNumber(doc["reported_customer_id"], intent.Customer.TrustedRemoteCustomerID) || doc["approval_status"] != "无需审批" || doc["current_approver"] != "" || doc["shipping_address"] != nil || !present || match != nil || !validBillDigest(digest) {
		return nil, storeInvalid()
	}
	body := Object{"customer_id": intent.Customer.TrustedRemoteCustomerID, "expected_number": intent.OrderNumber, "expected_contract_version": version, "expected_non_address_digest": digest, "rows": rows}
	if intent.Shipping.Selected {
		body["shipping_selection"] = Object{"address_id": intent.Shipping.AddressID, "expected_address_version": intent.Shipping.AddressVersion}
	}
	return body, nil
}

func (journal *storeJournal) completionResult() *writeOutcomeRecord {
	result, found := journal.Results[WriteKindDetailPost]
	if !found || result.Report == nil || result.Report.Shape != completionSubmissionSchema || result.Report.Submission == nil || result.State != "returned" || result.ContractVersion == "" {
		return nil
	}
	return &result
}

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
	key.Body, key.BodyDigest, key.Digest = string(raw), contractSHA256Hex(raw), submissionDigest(ord, raw)
	if !key.valid(intent, ord, key.BodyDigest) {
		return nil, nil, storeInvalid()
	}
	return raw, key, nil
}

type detailSubmissionIntent struct {
	Schema                                                    string `json:",omitempty"`
	Body                                                      string `json:",omitempty"`
	ID, Digest, BodyDigest, Instance, Tenant, OrderID, Source string
	Ord, Revision                                             int64
}

func submissionDigest(ord int64, raw []byte) string {
	return submissionSchemaDigest(detailSubmissionSchema, ord, raw)
}

func submissionSchemaDigest(schema string, ord int64, raw []byte) string {
	return contractSHA256Hex(append([]byte(schema+"\n"+formatPositiveOrd(ord)+"\n"), raw...))
}

func (key detailSubmissionIntent) schema() string {
	if key.Schema == "" {
		return detailSubmissionSchema
	}
	return key.Schema
}

func (key detailSubmissionIntent) path() string {
	segment := "detail-submissions"
	if key.schema() == completionSubmissionSchema {
		segment = "completion-submissions"
	}
	return "/v1/contracts/" + formatPositiveOrd(key.Ord) + "/" + segment
}

func prepareCompletionSubmission(intent FrozenIntent, ord int64, body Object) ([]byte, *detailSubmissionIntent, error) {
	proof := intent.Creation
	if proof == nil || proof.CompletionSchema != completionSubmissionSchema || body == nil || body["request_id"] != nil {
		return nil, nil, storeInvalid()
	}
	key := &detailSubmissionIntent{Schema: completionSubmissionSchema, ID: UUID(), Ord: ord, Source: intent.Instance, Instance: proof.Instance, Tenant: proof.Tenant, OrderID: intent.OrderID, Revision: intent.ReturnRevision}
	payload := Object{"request_id": key.ID}
	for field, value := range body {
		payload[field] = value
	}
	raw, err := marshalContractRequestOnce(ContractEndpointDetailPatch, ContractEnvelopeRequest{Body: payload})
	if err != nil {
		return nil, nil, err
	}
	key.Body, key.BodyDigest, key.Digest = string(raw), contractSHA256Hex(raw), submissionSchemaDigest(key.Schema, ord, raw)
	if !key.valid(intent, ord, key.BodyDigest) {
		return nil, nil, storeInvalid()
	}
	return raw, key, nil
}

func (key detailSubmissionIntent) outcome(wire Wire, subset map[int64]map[string]string) writeOutcomeRecord {
	doc, signals := extractApprovalSignals(wire, string(WriteKindDetailPost))
	report := &detailSaveEvidence{Shape: "invalid"}
	result := writeOutcomeRecord{State: "uncertain", RequestDigest: key.BodyDigest, ResponseDigest: wire.RawDigest, Signals: signals, HTTPStatus: wire.HTTP, TransportOutcome: wire.TransportOutcome, Report: report}
	if wire.Method != "POST" || wire.Path != key.path() || wire.RequestDigest != key.BodyDigest || wire.TransportOutcome != TransportOutcomeOK || len(wire.Raw) == 0 || signals.veto() || signals.BridgeShape != key.schema() || !key.confirmed(wire.HTTP, doc) {
		return result
	}
	saved := true
	result.State, result.Saved = "returned", &saved
	report.Shape, report.RootOK, report.Ord = key.schema(), true, key.Ord
	if key.schema() == completionSubmissionSchema {
		result.ContractVersion, _ = doc["contract_version"].(string)
	}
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
		return result.Report == nil || result.Report.Submission == nil && result.Report.Shape != detailSubmissionSchema && result.Report.Shape != completionSubmissionSchema
	}
	if result.State != "returned" {
		return result.Report != nil && result.Report.Shape == "invalid"
	}
	return result.Report != nil && result.Report.Shape == key.schema() && result.Report.Submission != nil && *result.Report.Submission == *key && result.RequestDigest == key.BodyDigest
}

func (key detailSubmissionIntent) valid(intent FrozenIntent, ord int64, bodyDigest string) bool {
	proof := intent.Creation
	canonical, problem := canonicalUUID(key.ID)
	supported := proof != nil && (key.schema() == detailSubmissionSchema && proof.DetailSubmissionSchema == detailSubmissionSchema || key.schema() == completionSubmissionSchema && proof.CompletionSchema == completionSubmissionSchema && key.Body != "")
	if key.Body != "" {
		doc, err := decodeStrictEnvelopeJSONObject([]byte(key.Body))
		if err != nil || doc["request_id"] != key.ID || contractSHA256Hex([]byte(key.Body)) != bodyDigest || submissionSchemaDigest(key.schema(), ord, []byte(key.Body)) != key.Digest {
			return false
		}
	}
	return supported && proof.Tenant == "loopback" && key.Tenant == proof.Tenant && key.Instance == proof.Instance && key.Instance != "" && key.Source == intent.Instance && key.Source != "" && key.OrderID == intent.OrderID && key.OrderID != "" && key.Revision == intent.ReturnRevision && key.Ord == ord && ord > 0 && problem == "" && canonical == key.ID && len(key.ID) == 36 && key.ID[14] == '4' && strings.ContainsRune("89ab", rune(key.ID[19])) && storeDigestValid(key.Digest) && key.BodyDigest == bodyDigest && storeDigestValid(bodyDigest)
}

func (key detailSubmissionIntent) confirmed(status int, doc Object) bool {
	keys := []string{"schema", "tenant", "ord", "request_id", "request_digest", "ok", "state", "attempted", "upstream_report", "independently_verified", "readback_matches", "actual_save_count", "retry_allowed"}
	if key.schema() == completionSubmissionSchema {
		keys = append(keys, "contract_version", "approval_status", "approver_present")
		version, ok := doc["contract_version"].(string)
		if !ok || strings.TrimSpace(version) == "" || doc["approval_status"] != "无需审批" || doc["approver_present"] != false {
			return false
		}
	}
	return status == 200 && exactKeys(doc, keys...) && doc["schema"] == key.schema() && doc["tenant"] == key.Tenant && exactContractNumber(doc["ord"], key.Ord) && doc["request_id"] == key.ID && doc["request_digest"] == key.Digest && doc["state"] == "confirmed" && doc["ok"] == true && doc["attempted"] == true && doc["upstream_report"] == "saved" && doc["independently_verified"] == true && doc["readback_matches"] == true && doc["actual_save_count"] == nil && doc["retry_allowed"] == false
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
