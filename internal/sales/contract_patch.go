package sales

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
)

type contractNote struct{ kind, text string }

type contractPatchCodec struct{}

var _ ContractPatchCodec = contractPatchCodec{}

func (contractPatchCodec) BuildDetailPatchRequest(frozenIntent FrozenIntent, preSend Observation, prior *PriorObservation) DetailPatchPlan {
	return BuildDetailPatchRequest(frozenIntent, preSend, prior)
}

func (contractPatchCodec) InterpretDetailPatchReceipt(frozenIntent FrozenIntent, plan DetailPatchPlan, wire Wire) DetailPatchReceiptResult {
	return InterpretDetailPatchReceipt(frozenIntent, plan, wire)
}

// BuildDetailPatchRequest is a pure function (zero HTTP, zero SQL) that computes
// the authorized detail-fields patch payload from FrozenIntent, preSend Observation,
// and PriorObservation. It strictly enforces:
//
//	authorization = mapped & hasTarget & firstReadBlank & preSendBlank & !Deny
//
// Un-authorized keys and empty rows are omitted; empty plan sets Skip=true; 4637 is never sent.
func BuildDetailPatchRequest(frozenIntent FrozenIntent, preSend Observation, prior *PriorObservation) DetailPatchPlan {
	plan := DetailPatchPlan{
		RemoteOrd:                frozenIntent.ExpectedRemoteOrd,
		PreSendObservationDigest: preSend.Digest,
		EffectiveSubset:          map[int64]map[string]string{},
		Skip:                     true,
	}
	if plan.RemoteOrd <= 0 {
		plan.RemoteOrd = frozenIntent.CandidateOrd
	}
	addBlock := func(code, msg string) {
		plan.Blockers = append(plan.Blockers, ObservationBlocker{
			Code:          code,
			FatalFreeze:   true,
			SnapshotIndex: -1,
			Message:       msg,
		})
	}

	if preSend.Stage != StageFirst && preSend.Stage != StagePrePatch {
		addBlock("patch_invalid_stage", fmt.Sprintf("禁止在 %s 阶段构造明细补写请求", preSend.Stage))
		return plan
	}
	if intentBlockers := validateFrozenIntent(frozenIntent); len(intentBlockers) > 0 {
		plan.Blockers = append(plan.Blockers, intentBlockers...)
		return plan
	}
	if len(preSend.Blockers) > 0 {
		plan.Blockers = append(plan.Blockers, preSend.Blockers...)
		return plan
	}
	if prior != nil {
		if (prior.HasFirstRead || prior.ObservationSeq > 0 || prior.ObservationDigest != "") && !isSHA256Hex(prior.ObservationDigest) {
			addBlock("patch_invalid_prior_digest", "前序观察摘要格式非法，禁止构造明细补写请求")
			return plan
		}
		if len(prior.SentSubset) > 0 {
			addBlock("patch_write_already_consumed", "明细补写额度已消费，禁止重复构造补写请求")
			return plan
		}
		for _, pb := range prior.PriorBlockers {
			if pb.FatalFreeze {
				plan.Blockers = append(plan.Blockers, pb)
			}
		}
		if len(plan.Blockers) > 0 {
			return plan
		}
	}
	if err := VerifyBinding(preSend.Binding, frozenIntent); err != nil {
		addBlock("patch_invalid_binding", "明细补写缺少有效首读行绑定："+err.Error())
		return plan
	}
	plan.BindingDigest = preSend.Binding.Digest
	if plan.RemoteOrd <= 0 {
		plan.RemoteOrd = preSend.Binding.RemoteOrd
	}
	if prior != nil && prior.Binding != nil && prior.Binding.Digest != preSend.Binding.Digest {
		addBlock("patch_binding_mismatch", "发送前观察绑定摘要与首读基线不一致")
		return plan
	}

	deny := cloneWriteDeny(preSend.Deny)
	if prior != nil {
		deny = MergeWriteDeny(prior.Deny, preSend.Deny)
	}
	if deny.BlockAllWrites {
		return plan
	}

	// Resolve authoritative first-read rows.
	firstByRowID := map[int64]ObservedRow{}
	if preSend.Stage == StageFirst && (prior == nil || !prior.HasFirstRead) {
		for _, row := range preSend.Rows {
			firstByRowID[row.RowID] = row
		}
		if err := verifyPriorRowMapDomain(preSend.Binding, firstByRowID, "FirstReadRows"); err != nil {
			addBlock("patch_invalid_first_read_rows", "首读行集合与绑定双射不一致："+err.Error())
			return plan
		}
	} else {
		if prior == nil || !prior.HasFirstRead {
			addBlock("patch_missing_first_read", "发送前阶段缺少完整首读行基线，禁止构造补写请求")
			return plan
		}
		if err := verifyPriorRowMapDomain(preSend.Binding, prior.FirstReadRows, "FirstReadRows"); err != nil {
			addBlock("patch_invalid_first_read_rows", "首读行基线域校验失败："+err.Error())
			return plan
		}
		if err := verifyPriorRowMapDomain(preSend.Binding, prior.LatestRows, "LatestRows"); err != nil {
			addBlock("patch_invalid_latest_rows", "最近完整行基线域校验失败："+err.Error())
			return plan
		}
		firstByRowID = prior.FirstReadRows
	}

	preByRowID := make(map[int64]ObservedRow, len(preSend.Rows))
	for _, row := range preSend.Rows {
		preByRowID[row.RowID] = row
	}

	bridgeRows := []Object{}
	for idx, line := range frozenIntent.Lines {
		rowID, ok := preSend.Binding.IndexToRowID[idx]
		if !ok || rowID <= 0 {
			addBlock("patch_missing_row_binding", fmt.Sprintf("快照行 %d 缺少绑定远端行 ID", idx))
			return plan
		}
		preRow, hasPre := preByRowID[rowID]
		firstRow, hasFirst := firstByRowID[rowID]
		if !hasPre || !hasFirst {
			addBlock("patch_missing_row_observation", fmt.Sprintf("绑定行 %d 缺少首读或发送前完整观察", rowID))
			return plan
		}

		authorized := map[string]string{}
		otherFields := map[string]string{}
		businessValue := ""

		for _, desc := range patchableDetailFields(frozenIntent.FieldTable) {
			if !desc.Patchable {
				continue
			}
			key := customFieldWireKey(desc)
			if key == "" || key == contractBase {
				continue
			}
			target := lineTargetForCustomField(line, desc)
			if target == "" {
				continue
			}
			_, okFirst := firstRow.CustomCells[key]
			_, okPre := preRow.CustomCells[key]
			if !okFirst || !fillableDetailCell(firstRow, key, desc) {
				continue
			}
			if !okPre || !fillableDetailCell(preRow, key, desc) {
				continue
			}
			if !preRow.AllowMask[key] {
				continue
			}
			if deny.isDenied(rowID, key) {
				continue
			}
			authorized[key] = target
			if desc.LogicalKey == "business_type" && key == contractBusiness {
				businessValue = target
			} else {
				otherFields[key] = target
			}
		}

		if len(authorized) == 0 {
			continue
		}
		plan.Rows = append(plan.Rows, DetailPatchRow{
			RowID:         rowID,
			SnapshotIndex: idx,
			Fields:        maps.Clone(authorized),
		})
		plan.EffectiveSubset[rowID] = maps.Clone(authorized)

		entry := Object{"row_id": rowID}
		if businessValue != "" {
			entry["business_type"] = businessValue
		}
		if len(otherFields) > 0 {
			entry["fields"] = otherFields
		}
		bridgeRows = append(bridgeRows, entry)
	}

	if len(plan.Rows) == 0 {
		plan.Skip = true
		plan.RequestBody = nil
		return plan
	}
	plan.Skip = false
	plan.RequestBody = Object{"rows": bridgeRows}
	return plan
}

// InterpretDetailPatchReceipt is a pure function (zero HTTP, zero SQL) that interprets
// the Bridge /v1/contracts/{ord}/detail-fields response. Note that Saved=true ONLY means
// Bridge reported saving; persistence MUST still be verified by a subsequent full detail read.
func InterpretDetailPatchReceipt(frozenIntent FrozenIntent, plan DetailPatchPlan, wire Wire) DetailPatchReceiptResult {
	var res DetailPatchReceiptResult
	addFailure := func(code, msg string, alwaysBlock bool) DetailPatchReceiptResult {
		res.Saved = false
		res.Uncertain = true
		if alwaysBlock || frozenIntent.HasSplitLines {
			if frozenIntent.HasSplitLines && !alwaysBlock {
				msg = "智邦合同明细自定义列写入失败：" + msg + "；拆分搭赠行无法确认，暂不自动关联，请按原订单号在智邦核查合同明细后再重试"
			}
			res.Blockers = append(res.Blockers, ObservationBlocker{
				Code:          code,
				FatalFreeze:   true,
				SnapshotIndex: -1,
				Message:       msg,
			})
		} else {
			res.Warnings = append(res.Warnings, ObservationWarning{
				Code:          code,
				SnapshotIndex: -1,
				Message:       "智邦合同明细自定义列写入失败：" + msg + "；请在智邦合同详情手工补填",
			})
		}
		return res
	}

	if wire.Truncated {
		return addFailure("patch_receipt_truncated", "Bridge 补写响应被截断", false)
	}
	if wire.TransportOutcome == TransportOutcomeUnauthorized || wire.TransportOutcome == TransportOutcomeForbidden || wire.HTTP == 401 || wire.HTTP == 403 {
		return addFailure("patch_receipt_auth", "Bridge 鉴权失败，请核对 ZHIBANG_BRIDGE_TOKEN", false)
	}
	if wire.TransportOutcome != "" && wire.TransportOutcome != TransportOutcomeOK {
		return addFailure("patch_receipt_transport", cmp.Or(wire.ErrMessage, string(wire.TransportOutcome)), false)
	}
	if wire.HTTP != 0 && (wire.HTTP < 200 || wire.HTTP >= 300) {
		return addFailure("patch_receipt_http", cmp.Or(wire.ErrMessage, fmt.Sprintf("HTTP %d", wire.HTTP)), false)
	}

	var doc Object
	if len(wire.Raw) > 0 {
		decoded, err := decodeStrictJSONObject(wire.Raw)
		if err != nil {
			return addFailure("patch_receipt_invalid_raw_json", "Bridge 补写回执原始 JSON 校验失败："+err.Error(), true)
		}
		doc = decoded
	} else if wire.Parsed != nil {
		doc = wire.Parsed
	} else {
		return addFailure("patch_receipt_empty", "Bridge 补写回执为空", false)
	}

	report := Obj(doc["report"])
	if message := modificationApproval(doc); message != "" {
		return addFailure("patch_receipt_approval", message, true)
	}
	if doc["ok"] != true || report["saved"] != true {
		return addFailure("patch_receipt_not_saved", "Bridge 未确认合同明细保存结果", false)
	}

	res.Saved = true
	res.Uncertain = false
	if raw, present := report["notes"]; present {
		notes, ok := raw.([]any)
		if !ok {
			return addFailure("patch_receipt_invalid_notes", "明细保存提示必须为字符串数组", true)
		}
		for _, item := range notes {
			note, ok := item.(string)
			if !ok || strings.TrimSpace(note) == "" {
				return addFailure("patch_receipt_invalid_notes", "明细保存提示包含无效内容", true)
			}
			res.SkippedNotes = append(res.SkippedNotes, note)
		}
	}
	if len(res.SkippedNotes) > 0 {
		res.Warnings = append(res.Warnings, ObservationWarning{
			Code:          "patch_receipt_skipped_notes",
			SnapshotIndex: -1,
			Message:       "智邦合同明细列有跳过项（" + strings.Join(res.SkippedNotes, "；") + "）；请核对配置的明细列名",
		})
	}
	return res
}

// SINGLE-TREE ADAPTER (remove on integration): contract_submit.go calls service.patch directly.
// Forwards exclusively to EvaluateContract, BuildDetailPatchRequest, and InterpretDetailPatchReceipt,
// and always performs a complete final detail read (even when business_type is unmapped or plan is skipped).
func (service *contractService) patch(ctx context.Context, token string, remote int64, snapshot, sent, detail, frozen Object, progress func(string, string)) ([]contractNote, error) {
	var notes []contractNote
	if service.warning != "" {
		notes = append(notes, contractWarning(service.warning))
	}
	notes = append(notes, service.unmapped(snapshot)...)

	intent, err := service.buildSingleTreeFrozenIntent(remote, 0, false, snapshot, sent, Int(snapshot["total_cents"]))
	if err != nil {
		return nil, err
	}

	detailWire := Wire{
		Endpoint:         ContractEndpointDetail,
		TransportOutcome: TransportOutcomeOK,
		HTTP:             200,
		Parsed:           detail,
	}

	var preSendObs Observation
	var hist contractHistoryState

	if frozen != nil && frozen["first_read"] == false {
		savedFirst := Obj(frozen["detail"])
		if savedFirst == nil {
			return nil, Conflict("已冻结的首读合同基线缺失，请人工核对后再操作")
		}
		firstObs := EvaluateContract(StageFirst, intent, Wire{
			Endpoint:         ContractEndpointDetail,
			TransportOutcome: TransportOutcomeOK,
			HTTP:             200,
			Parsed:           savedFirst,
		}, nil)
		firstObs, hist = applyContractHistoryTransition(intent, nil, firstObs, nil)
		if len(firstObs.Blockers) > 0 {
			return nil, Conflict(firstObs.Blockers[0].Message)
		}
		preSendObs = EvaluateContract(StagePrePatch, intent, detailWire, &hist.Prior)
		preSendObs, hist = applyContractHistoryTransition(intent, &hist, preSendObs, nil)
		if len(preSendObs.Blockers) > 0 {
			return nil, Conflict(preSendObs.Blockers[0].Message)
		}
	} else {
		preSendObs = EvaluateContract(StageFirst, intent, detailWire, nil)
		preSendObs, hist = applyContractHistoryTransition(intent, nil, preSendObs, nil)
		if len(preSendObs.Blockers) > 0 {
			return nil, Conflict(preSendObs.Blockers[0].Message)
		}
	}

	plan := BuildDetailPatchRequest(intent, preSendObs, &hist.Prior)
	if len(plan.Blockers) > 0 {
		return nil, Conflict(plan.Blockers[0].Message)
	}

	patchFailed := false
	if service.fields["business_type"] == contractBusiness {
		if err = service.validateBusiness(ctx, snapshot); err != nil {
			return nil, err
		}
		if !service.originOK() {
			return nil, Conflict("智邦连接地址已变更，请重启开单服务后再提交合同")
		}
	}

	if !plan.Skip {
		doc, bridgeErr := service.app.Catalog.Bridge(ctx, "POST", fmt.Sprintf("/v1/contracts/%d/detail-fields", remote), "", plan.RequestBody)
		patchWire := Wire{
			Endpoint: ContractEndpointDetailPatch,
			Method:   "POST",
			Path:     fmt.Sprintf("/v1/contracts/%d/detail-fields", remote),
		}
		if bridgeErr != nil {
			status := contractStatus(bridgeErr)
			patchWire.HTTP = status
			patchWire.ErrMessage = bridgeErr.Error()
			switch status {
			case 401:
				patchWire.TransportOutcome = TransportOutcomeUnauthorized
			case 403:
				patchWire.TransportOutcome = TransportOutcomeForbidden
			default:
				patchWire.TransportOutcome = TransportOutcomeBridgeError
			}
		} else {
			patchWire.HTTP = 200
			patchWire.TransportOutcome = TransportOutcomeOK
			patchWire.Parsed = doc
		}
		receiptRes := InterpretDetailPatchReceipt(intent, plan, patchWire)
		if len(receiptRes.Blockers) > 0 {
			progress("detail_business_type", "failed")
			return nil, Conflict(receiptRes.Blockers[0].Message)
		}
		if !receiptRes.Saved {
			progress("detail_business_type", "failed")
			patchFailed = true
		}
		for _, w := range receiptRes.Warnings {
			notes = append(notes, observationWarningToNote(w))
		}
		if len(plan.EffectiveSubset) > 0 {
			hist.WriteConsumed = true
			if hist.Prior.SentSubset == nil {
				hist.Prior.SentSubset = map[int64]map[string]string{}
			}
			for rowID, fields := range plan.EffectiveSubset {
				hist.Prior.SentSubset[rowID] = maps.Clone(fields)
			}
		}
	}

	// Always perform a complete final detail read, even when unmapped, skipped, or patch failed.
	refreshed, err := service.document(ctx, token, contractDetailPath, Object{"ord": remote})
	if err != nil {
		if intent.HasSplitLines {
			progress("detail_split", "re_read_failed")
			return nil, Conflict("拆分搭赠行已提交但回读合同详情失败（" + err.Error() + "）；暂不自动关联，请按原订单号在智邦核查合同明细后再重试")
		}
		return nil, err
	}
	finalObs := EvaluateContract(StageFinal, intent, Wire{
		Endpoint:         ContractEndpointDetail,
		TransportOutcome: TransportOutcomeOK,
		HTTP:             200,
		Parsed:           refreshed,
	}, &hist.Prior)
	finalObs, hist = applyContractHistoryTransition(intent, &hist, finalObs, nil)
	if len(finalObs.Blockers) > 0 || !finalObs.CanAttach {
		if intent.HasSplitLines {
			progress("detail_split", "mismatch")
		} else {
			progress("detail_business_type", "mismatch")
		}
		if len(finalObs.Blockers) > 0 {
			return nil, Conflict(finalObs.Blockers[0].Message)
		}
		return nil, Conflict("智邦合同最终回读核验未通过，暂不自动关联")
	}

	hasBizMismatch := false
	for _, w := range finalObs.Warnings {
		if w.Code == "business_type_unconfirmed" {
			if patchFailed {
				continue
			}
			hasBizMismatch = true
		}
		notes = append(notes, observationWarningToNote(w))
	}
	if service.fields["business_type"] == contractBusiness {
		if hasBizMismatch {
			progress("detail_business_type", "mismatch")
		} else if !patchFailed {
			progress("detail_business_type", "saved")
		}
	}
	return notes, nil
}

func observationWarningToNote(w ObservationWarning) contractNote {
	if w.Code == "detail_field_missing" {
		return contractNote{kind: "detail_field_missing", text: w.Message}
	}
	return contractNote{kind: "detail_field", text: w.Message}
}

func contractWarning(message string) contractNote { return contractNote{"detail_field", message} }

func (service *contractService) unmapped(snapshot Object) []contractNote {
	warnings := service.unmappedWarnings(snapshot)
	notes := make([]contractNote, 0, len(warnings))
	for _, warning := range warnings {
		notes = append(notes, observationWarningToNote(warning))
	}
	return notes
}

func (service *contractService) unmappedWarnings(snapshot Object) []ObservationWarning {
	var warnings []ObservationWarning
	lines := Objects(snapshot["lines"])
	for _, kind := range []string{"rebate", "freight"} {
		label := "返利"
		header := service.policy != nil
		has := func(line Object) bool { return Int(contractLineRebate(snapshot, line)) != 0 }
		if kind == "freight" {
			label = "运费"
			header = service.policy["freight_amount"] != nil
			has = func(line Object) bool { return Int(line["freight_cents"]) > 0 }
		}
		if !slices.ContainsFunc(lines, has) {
			continue
		}
		recorded := "仅在本系统记录，合同头是否记录取决于合同策略字段配置"
		if header {
			recorded = "已写入智邦合同头并在本系统记录"
		}
		unit, total := kind+"_unit", kind+"_total"
		first, second := "单件"+label, "合计"+label
		if service.fields[unit] == nil && service.fields[total] == nil {
			warnings = append(warnings, ObservationWarning{Code: "detail_field", SnapshotIndex: -1, Message: fmt.Sprintf("智邦合同明细未映射%s与%s列：该明细列不会写入智邦明细，本单%s%s；如需写入明细请配置 %s/%s", first, second, label, recorded, unit, total)})
			continue
		}
		if service.fields[unit] != nil {
			unit = total
			first, second = second, first
		}
		if service.fields[unit] == nil {
			warnings = append(warnings, ObservationWarning{Code: "detail_field", SnapshotIndex: -1, Message: fmt.Sprintf("智邦合同明细未映射%s列：该列不会写入智邦明细；本单%s%s，%s列已映射但补写/落库结果以订单回读告警为准；如需写入该列请配置 %s", first, label, recorded, second, unit)})
		}
	}
	return warnings
}
