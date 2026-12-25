package sales

import (
	"encoding/json"
	"strings"
)

const (
	visibilityUnknown = "智邦账期或明细字段无法核实，已暂停处理。请人工核对原合同，不要重新开单"
	approvalPending   = "智邦待审批，已暂停写入。请在审批结束后从原入口核对，不要重新开单"
	approvalUnknown   = "智邦审批状态无法确认，已暂停处理。请从原入口核对，不要重新开单"
	protectedChange   = "智邦合同内容已变化，已暂停处理。请人工核对账期和明细，不要重新开单"
)

type approvalEvidence struct {
	ContractVersion string           `json:",omitempty"`
	Signals         *approvalSignals `json:"signals,omitempty"`
	Status          string
	ReviewerState   string
	Days            string
	RemarkDigest    string
	Cells           map[int64]map[string]string
}

var protectedColumns = []string{"4093", "4103", "4091", "4955", "4962"}

func protectedColumnMapped(intent FrozenIntent, suffix string) bool {
	if suffix != "4103" {
		return true
	}
	for _, desc := range intent.FieldTable.RowCustomFields {
		if desc.LogicalKey == "receipt_amount" {
			return true
		}
	}
	return false
}

// protectedColumnObserved keeps legacy configurations safe when the receipt
// mapping is absent but the upstream contract already contains a 4103 value.
func protectedColumnObserved(intent FrozenIntent, suffix string, cells map[string]string) bool {
	if protectedColumnMapped(intent, suffix) {
		return true
	}
	if suffix != "4103" {
		return false
	}
	isPresent := func(raw string) bool {
		return raw != "" && raw != "null" && raw != `""`
	}
	return isPresent(cells["sysIcusIInheritIdIidI"+suffix]) || isPresent(cells["!B__SysCusmf_"+suffix])
}

func protectedRaw(doc Object, key string) string {
	value, exists := doc[key]
	if !exists {
		return ""
	}
	return canonicalMarshalString(value)
}

func observeApproval(doc Object, stage EvaluateStage) *approvalEvidence {
	evidence := &approvalEvidence{Status: protectedRaw(doc, "SpStatus"), ReviewerState: "missing"}
	for key := range doc {
		if key != "SpStatus" && strings.EqualFold(key, "SpStatus") || key != "CurSp" && strings.EqualFold(key, "CurSp") {
			evidence.ReviewerState = "invalid"
			return evidence
		}
	}
	if raw, exists := doc["CurSp"]; exists {
		switch value := raw.(type) {
		case nil:
			evidence.ReviewerState = "null"
		case string:
			evidence.ReviewerState = "blank"
			if strings.TrimSpace(value) != "" {
				evidence.ReviewerState = "present"
			}
		default:
			evidence.ReviewerState = "invalid"
		}
	}
	if stage == StageReceipt {
		return evidence
	}
	evidence.Days = protectedRaw(doc, "FkDays")
	evidence.RemarkDigest = storeHash([]string{protectedRaw(doc, "Intro2"), protectedRaw(doc, "Remark")})
	evidence.Cells = map[int64]map[string]string{}
	rows, _, _ := extractRowSlice(doc)
	for _, row := range rows {
		id, _, _ := readAliasPositiveID(row, "Id", "id")
		values := map[string]string{}
		for _, suffix := range protectedColumns {
			for _, prefix := range []string{"sysIcusIInheritIdIidI", "!B__SysCusmf_"} {
				key := prefix + suffix
				values[key] = protectedRaw(row, key)
			}
		}
		evidence.Cells[id] = values
	}
	return evidence
}

func (proof *approvalEvidence) decision(stage EvaluateStage) (string, bool) {
	if proof == nil || proof.ReviewerState == "invalid" {
		return approvalUnknown, true
	}
	if proof.Signals.veto() && !(proof.Signals.Verdict == "pending" && proof.Status == `"待审批"`) {
		return approvalUnknown, true
	}
	switch proof.Status {
	case `"待审批"`:
		return approvalPending, false
	case `"无需审批"`:
		if proof.ReviewerState == "missing" || proof.ReviewerState == "blank" || proof.ReviewerState == "null" {
			return "", false
		}
	case "":
		if proof.ReviewerState != "present" {
			if stage == StageReceipt {
				return "", false
			}
			return approvalUnknown, false
		}
	}
	return approvalUnknown, true
}

func numericDetail(table EndpointFieldTable, key string) bool {
	for _, desc := range table.RowNativeFields {
		if customFieldWireKey(desc) == key {
			return desc.Kind == FieldKindNumericCol
		}
	}
	for _, desc := range table.RowCustomFields {
		if customFieldWireKey(desc) == key {
			return desc.Kind == FieldKindNumericCol
		}
	}
	return false
}

func detailValueEqual(table EndpointFieldTable, key, actual, target string) bool {
	if numericDetail(table, key) {
		return customValuesMatch(EndpointFieldDescriptor{Kind: FieldKindNumericCol}, actual, target)
	}
	return actual == target
}

func protectedEqual(left, right string, numeric bool) bool {
	if left == right {
		return true
	}
	if !numeric {
		return false
	}
	decode := func(raw string) string {
		if strings.HasPrefix(raw, `"`) {
			var value string
			if json.Unmarshal([]byte(raw), &value) == nil {
				return value
			}
		}
		return raw
	}
	return customValuesMatch(EndpointFieldDescriptor{Kind: FieldKindNumericCol}, decode(left), decode(right))
}

func protectedDaysEqual(before, after string, journal *storeJournal, priorStage, currentStage EvaluateStage) bool {
	if before == after {
		return true
	}
	return journal != nil && journal.Intent.ordinaryDetail() &&
		journal.Results[WriteKindDetailPost].State != "" &&
		stageRank(priorStage) < stageRank(StagePostPatch) && stageRank(currentStage) >= stageRank(StagePostPatch) &&
		before == `""` && (after == `"0"` || after == "0")
}

func (journal *storeJournal) checkApproval(obs Observation, claim *contractClaim) (string, bool) {
	if obs.TransportOutcome != TransportOutcomeOK {
		return "", false
	}
	proof := obs.Identity.Approval
	if atomicShipping(journal.Intent) && obs.Stage != StageReceipt {
		if proof == nil || proof.ContractVersion == "" {
			return protectedChange, true
		}
		version := journal.Results[WriteKindShippingPut].ContractVersion
		if result := journal.completionResult(); result != nil {
			version = result.ContractVersion
		}
		if version == "" && len(journal.Chain) > 1 {
			if journal.Chain[1].Identity.Approval == nil {
				return protectedChange, true
			}
			version = journal.Chain[1].Identity.Approval.ContractVersion
		}
		if version != "" && version != proof.ContractVersion {
			return protectedChange, true
		}
	}
	if journal.ApprovalVersion >= 3 {
		if proof == nil || !proof.Signals.valid(journal.ApprovalVersion, obs.Endpoint, string(obs.Stage), obs.RawDigest) || proof.Signals.Absent {
			return approvalUnknown, true
		}
		if journal.ApprovalVersion >= 4 && (proof.ReviewerState != proof.Signals.MainReviewer || proof.Status == `"无需审批"` && proof.Signals.MainStatus != "clear" || proof.Status == `"待审批"` && proof.Signals.MainStatus != "pending" || proof.Status == "" && proof.Signals.MainStatus != "missing") {
			return approvalUnknown, true
		}
		if obs.Stage == StageReceipt {
			add := journal.Results[WriteKindAdd]
			if add.Signals == nil || *add.Signals != *proof.Signals || add.ResponseDigest != obs.RawDigest {
				return approvalUnknown, true
			}
		}
	}
	message, fatal := proof.decision(obs.Stage)
	if fatal || obs.Stage == StageReceipt {
		return message, fatal
	}
	if journal.ApprovalVersion >= 2 && proof.incompleteCoverage(obs, journal.Intent) {
		return visibilityUnknown, true
	}
	var prior *approvalEvidence
	var priorStage EvaluateStage
	for index := len(journal.Chain) - 1; index >= 0; index-- {
		prev := journal.Chain[index]
		if prev.Stage != StageReceipt && prev.TransportOutcome == TransportOutcomeOK {
			prior = prev.Identity.Approval
			priorStage = prev.Stage
			break
		}
	}
	if !storeDigestValid(proof.RemarkDigest) || len(proof.Cells) != len(obs.Rows) || prior != nil && (prior.RemarkDigest != proof.RemarkDigest || !protectedDaysEqual(prior.Days, proof.Days, journal, priorStage, obs.Stage) || len(prior.Cells) != len(proof.Cells)) {
		return protectedChange, true
	}
	for _, row := range obs.Rows {
		cells := proof.Cells[row.RowID]
		if len(cells) != 2*len(protectedColumns) {
			return protectedChange, true
		}
		for _, suffix := range protectedColumns {
			observedCells := cells
			if prior != nil {
				observedCells = prior.Cells[row.RowID]
			}
			if !protectedColumnObserved(journal.Intent, suffix, observedCells) {
				continue
			}
			primary, alias := "sysIcusIInheritIdIidI"+suffix, "!B__SysCusmf_"+suffix
			if cells[primary] != "" && cells[alias] != "" && !protectedEqual(cells[primary], cells[alias], numericDetail(journal.Intent.FieldTable, primary) || numericDetail(journal.Intent.FieldTable, alias)) {
				return protectedChange, true
			}
			for _, key := range []string{primary, alias} {
				raw, ok := cells[key]
				if !ok {
					return protectedChange, true
				}
				if journal.Results[WriteKindDetailPost].State != "" {
					if target, sent := Obj(claim.EffectiveSend[formatPositiveOrd(row.RowID)])[key]; sent {
						if journal.Intent.ordinaryDetail() && prior != nil && stageRank(priorStage) >= stageRank(StagePostPatch) && prior.Cells[row.RowID][key] != raw {
							return protectedChange, true
						}
						if !protectedEqual(raw, canonicalMarshalString(target), numericDetail(journal.Intent.FieldTable, key)) {
							return protectedChange, true
						}
						continue
					}
				}
				if prior != nil {
					before, seen := prior.Cells[row.RowID][key]
					if !seen || !protectedEqual(before, raw, journal.ApprovalVersion < 2 && numericDetail(journal.Intent.FieldTable, key)) {
						return protectedChange, true
					}
				}
			}
		}
	}
	return message, false
}

func modificationApproval(doc Object) string {
	for _, part := range []Object{doc, Obj(doc["report"]), Obj(doc["Data"])} {
		if message, _ := observeApproval(part, StageReceipt).decision(StageReceipt); message != "" {
			return message
		}
	}
	return ""
}

func shippingReportUnconfirmed(doc Object) bool {
	if _, present := doc["report"]; !present {
		return false
	}
	report := Obj(doc["report"])
	if report == nil {
		return true
	}
	saved, present := report["saved"]
	if !present || saved != true {
		return true
	}
	raw, present := report["notes"]
	notes, valid := raw.([]any)
	return present && (!valid || len(notes) != 0)
}

func reportedSaved(doc Object) *bool {
	if value, ok := Obj(doc["report"])["saved"].(bool); ok {
		return &value
	}
	return nil
}

func (proof *approvalEvidence) incompleteCoverage(obs Observation, intent FrozenIntent) bool {
	return proof.coverageIssue(obs, intent) != ""
}

func protectedIssue(raw string) string {
	switch raw {
	case "":
		return "缺失"
	case "null":
		return "为 null"
	case `""`:
		return "为空串"
	default:
		return "为空白或类型异常"
	}
}

func (proof *approvalEvidence) coverageIssue(obs Observation, intent FrozenIntent) string {
	if proof == nil {
		return "审批证据缺失"
	}
	allowEmpty := intent.ordinaryDetail() && obs.Stage != StageReceipt
	if !(allowEmpty && proof.Days == `""`) && !protectedValuePresent(proof.Days) {
		return "FkDays" + protectedIssue(proof.Days)
	}
	if len(proof.Cells) == 0 || len(proof.Cells) != len(obs.Rows) {
		return "明细行数或行 ID 异常"
	}
	for _, row := range obs.Rows {
		cells := proof.Cells[row.RowID]
		if row.RowID <= 0 || len(cells) != len(protectedColumns)*2 {
			return "明细行 ID 或保护列数异常"
		}
		for _, suffix := range protectedColumns {
			if !protectedColumnObserved(intent, suffix, cells) {
				continue
			}
			key, alias := "sysIcusIInheritIdIidI"+suffix, "!B__SysCusmf_"+suffix
			raw, exists := cells[key]
			other, known := cells[alias]
			if !exists || !known || raw != "" && other != "" && raw != other {
				return suffix + " 别名冲突或证据不完整"
			}
			if raw == "" {
				if intent.Creation != nil {
					return key + "缺失"
				}
				key, raw = alias, other
			}
			if raw == `""` && (allowEmpty || (obs.Stage == StageFirst || obs.Stage == StagePrePatch) && row.AllowMask[key] && numericDetail(intent.FieldTable, key)) {
				continue
			}
			if !protectedValuePresent(raw) {
				return suffix + protectedIssue(raw)
			}
		}
	}
	return ""
}

func protectedValuePresent(raw string) bool {
	var value any
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		return false
	}
	switch scalar := value.(type) {
	case json.Number:
		return true
	case string:
		return strings.TrimSpace(scalar) != ""
	}
	return false
}
