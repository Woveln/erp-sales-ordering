package sales

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

func contractIdentityText(value any) (string, bool) {
	var text string
	switch typed := value.(type) {
	case string:
		text = strings.TrimSpace(typed)
	case json.Number:
		text = string(typed)
	case int:
		text = strconv.FormatInt(int64(typed), 10)
	case int64:
		text = strconv.FormatInt(typed, 10)
	default:
		return "", false
	}
	if text == "" || text == "0" || strings.HasPrefix(text, "-") {
		return "", false
	}
	if len(text) > 1 && text[0] == '0' {
		return "", false
	}
	for _, char := range text {
		if char < '0' || char > '9' {
			return "", false
		}
	}
	return text, true
}

var errContractIdentityMismatch = errors.New("contract identity mismatch")

func verifyContractDetailIdentity(detail, sent Object) error {
	if detail == nil {
		return fmt.Errorf("%w: 合同详情为空", errContractIdentityMismatch)
	}
	if sent == nil {
		return fmt.Errorf("%w: 订单合同报文为空", errContractIdentityMismatch)
	}
	expectedNumber := contractTrim(sent["HTId"])
	if expectedNumber == "" {
		return fmt.Errorf("%w: 订单缺少合同编号", errContractIdentityMismatch)
	}
	var detailNumber string
	if value, ok := detail["Htid"]; ok {
		text, valid := value.(string)
		if !valid || contractTrim(text) == "" {
			return fmt.Errorf("%w: 合同编号格式无效", errContractIdentityMismatch)
		}
		detailNumber = contractTrim(text)
	}
	if value, ok := detail["HTId"]; ok {
		text, valid := value.(string)
		if !valid || contractTrim(text) == "" {
			return fmt.Errorf("%w: 合同编号格式无效", errContractIdentityMismatch)
		}
		if detailNumber != "" && detailNumber != contractTrim(text) {
			return fmt.Errorf("%w: 合同编号重复且不一致", errContractIdentityMismatch)
		}
		detailNumber = contractTrim(text)
	}
	if detailNumber == "" || detailNumber != expectedNumber {
		return fmt.Errorf("%w: 合同编号不一致", errContractIdentityMismatch)
	}
	expectedCustomer := contractTrim(sent["CompanyName"])
	if expectedCustomer == "" {
		return fmt.Errorf("%w: 订单缺少合同客户", errContractIdentityMismatch)
	}
	customerValue, exists := detail["CompanyName"]
	customer, valid := customerValue.(string)
	if !exists || !valid || contractTrim(customer) == "" || contractTrim(customer) != expectedCustomer {
		return fmt.Errorf("%w: 合同客户不一致", errContractIdentityMismatch)
	}
	if !contractIsArray(detail["contractlist"]) {
		return fmt.Errorf("%w: 合同明细结构不完整", errContractIdentityMismatch)
	}
	return nil
}

// verifyContractDetailIdentityForOrd checks optional identity columns when the
// authoritative contract ordinal and customer binding are known.  These
// columns are not present on every Bridge version, but if returned they must
// agree; accepting one alias while another contradicts it can attach the
// wrong contract after a restart or a partial response.
func verifyContractDetailIdentityForOrd(detail, sent Object, expectedOrd, expectedCustomerID string) error {
	if err := verifyContractDetailIdentity(detail, sent); err != nil {
		return err
	}
	checkAliases := func(scope Object, label string, aliases []string, expected string) error {
		seen := ""
		for _, key := range aliases {
			value, ok := scope[key]
			if !ok || value == nil {
				continue
			}
			actual, valid := contractIdentityText(value)
			if !valid {
				return fmt.Errorf("%w: %s字段格式无效", errContractIdentityMismatch, label)
			}
			if seen != "" && seen != actual {
				return fmt.Errorf("%w: %s字段重复且不一致", errContractIdentityMismatch, label)
			}
			seen = actual
		}
		if seen != "" && expected != "" && seen != expected {
			return fmt.Errorf("%w: %s不一致", errContractIdentityMismatch, label)
		}
		return nil
	}
	if err := checkAliases(detail, "合同标识", []string{"Ord", "ord", "Id", "id"}, expectedOrd); err != nil {
		return err
	}
	if err := checkAliases(detail, "客户标识", []string{"CompanyId", "CustomerId", "customer_id"}, expectedCustomerID); err != nil {
		return err
	}
	for _, row := range Objects(detail["contractlist"]) {
		if err := checkAliases(row, "明细合同标识", []string{"Ord", "ord", "Htid", "HTId"}, expectedOrd); err != nil {
			return err
		}
		if err := checkAliases(row, "明细客户标识", []string{"CompanyId", "CustomerId", "customer_id"}, expectedCustomerID); err != nil {
			return err
		}
	}
	return nil
}

type detailPlanRow struct {
	RowID        int64
	LineIndex    int
	Business     string
	Signature    string
	Before       Object
	Fields       map[string]string
	SendFields   map[string]string
	SendBusiness bool
	State        string
	Readback     Object
	Warning      string
}

func detailSignatureKey(signature contractSignature) string {
	return fmt.Sprintf("%s\x1f%s\x1f%s\x1f%d\x1f%d\x1f%s\x1f%s",
		signature.code, signature.unit, signature.model, signature.quantity, signature.price, signature.invoice, signature.intro)
}

func (service *contractService) detailRowFingerprint(row Object) (string, bool) {
	signature, ok := service.signature(row, true)
	if !ok {
		return "", false
	}
	native := service.native(row, true)
	return detailSignatureKey(signature) + "\x1e" + jsonText(native), true
}

func detailFieldMatches(actual any, expected string) bool {
	if contractBlank(expected) {
		return contractBlank(actual)
	}
	if actual == nil {
		return false
	}
	if text, ok := actual.(string); ok && strings.TrimSpace(text) == strings.TrimSpace(expected) {
		return true
	}
	if contractEquivalent(actual, expected) {
		return true
	}
	left, right := contractReadback(actual), contractReadback(expected)
	return left != "" && left == right
}

func (service *contractService) planRowsFromWrite(rows []contractWriteRow) ([]detailPlanRow, error) {
	plan := make([]detailPlanRow, 0, len(rows))
	for _, row := range rows {
		fingerprint, ok := service.detailRowFingerprint(row.before)
		if !ok {
			return nil, contractPairError(fmt.Sprintf("智邦合同明细行 %d 的标识字段无法读取，不能安全核对", row.ID))
		}
		fields := make(map[string]string, len(row.Fields))
		for key, value := range row.Fields {
			fields[key] = value
		}
		plan = append(plan, detailPlanRow{
			RowID: row.ID, LineIndex: row.index, Business: row.Business, Signature: fingerprint,
			Before: row.before, Fields: fields, SendFields: map[string]string{}, State: "planned",
		})
	}
	return plan, nil
}

// persistDetailPlan freezes the row targets before any detail write. A write
// attempt is recorded in the same transaction and can never be reset; later
// attempts only read and reconcile the remote detail.
func persistDetailPlan(ctx context.Context, service *contractService, state claimState, plan []detailPlanRow, actor string, writeAttempt bool) (claimState, error) {
	reason := "detail_plan_observed"
	if writeAttempt {
		reason = "detail_write_claimed"
	}
	return service.updateClaimCASWith(ctx, state, actor, reason, true, func(tx *sql.Tx, claim *contractClaim, _ int64) error {
		if claim.DetailPlanRev != 0 {
			return errContractClaimChanged
		}
		claim.DetailPlanRev = 1
		rowState := "planned"
		if writeAttempt {
			if claim.DetailAttempt != 0 || claim.SendAttempt != 1 {
				return errContractClaimChanged
			}
			claim.DetailAttempt = 1
			claim.DetailStatus = "possibly_sent"
			rowState = "sent"
		} else if claim.DetailStatus == "" {
			claim.DetailStatus = "pending"
		}
		now := Timestamp()
		for _, row := range plan {
			target := Object{
				"business_type": row.Business,
				"fields":        row.Fields,
				"send_fields":   row.SendFields,
				"send_business": row.SendBusiness,
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO contract_detail_progress(order_id,claim_revision,row_id,line_index,business_type,row_signature,before_json,target_json,send_sequence,state,updated_at)
				VALUES(?,?,?,?,?,?,?,?,0,?,?)`,
				claim.OrderID, claim.DetailPlanRev, row.RowID, row.LineIndex, row.Business, row.Signature,
				jsonText(row.Before), jsonText(target), rowState, now)
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func persistDetailOutcome(ctx context.Context, service *contractService, state claimState, notes []contractNote, status string, plan []detailPlanRow, actor string) (claimState, []contractNote, error) {
	serialized := make([]shippingNote, 0, len(notes))
	for _, note := range notes {
		serialized = append(serialized, shippingNote{Kind: note.kind, Text: note.text})
	}
	updated, err := service.updateClaimCASWith(ctx, state, actor, "detail_"+status, true, func(tx *sql.Tx, claim *contractClaim, _ int64) error {
		claim.DetailStatus = status
		claim.DetailNotes = serialized
		now := Timestamp()
		planRevision := claim.DetailPlanRev
		if planRevision <= 0 || len(plan) == 0 {
			return nil
		}
		for _, row := range plan {
			var readback any
			if len(row.Readback) > 0 {
				readback = jsonText(row.Readback)
			}
			result, err := tx.ExecContext(ctx, `UPDATE contract_detail_progress SET state=?,readback_json=COALESCE(?,readback_json),warning=?,updated_at=?
				WHERE order_id=? AND claim_revision=? AND row_id=?`,
				row.State, readback, row.Warning, now, claim.OrderID, planRevision, row.RowID)
			if err != nil {
				return err
			}
			if count, _ := result.RowsAffected(); count != 1 {
				return errContractClaimChanged
			}
		}
		return nil
	})
	if err != nil {
		return state, nil, err
	}
	return updated, notes, nil
}

func loadDetailPlan(ctx context.Context, db *sql.DB, orderID string, planRevision int64) ([]detailPlanRow, error) {
	if planRevision <= 0 {
		return []detailPlanRow{}, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT row_id,line_index,business_type,row_signature,before_json,target_json,state,COALESCE(readback_json,''),warning
		FROM contract_detail_progress WHERE order_id=? AND claim_revision=?
		ORDER BY line_index,row_id`, orderID, planRevision)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []detailPlanRow{}
	for rows.Next() {
		var row detailPlanRow
		var before, target, readback string
		if err = rows.Scan(&row.RowID, &row.LineIndex, &row.Business, &row.Signature, &before, &target, &row.State, &readback, &row.Warning); err != nil {
			return nil, err
		}
		if Decode([]byte(before), &row.Before) != nil || row.Before == nil {
			return nil, Fail(500, "合同明细核对凭证无法读取")
		}
		var targetObject Object
		if Decode([]byte(target), &targetObject) != nil || targetObject == nil {
			return nil, Fail(500, "合同明细核对凭证无法读取")
		}
		row.Fields = map[string]string{}
		row.SendFields = map[string]string{}
		if fields := Obj(targetObject["fields"]); fields != nil {
			for key, value := range fields {
				text, ok := value.(string)
				if !ok {
					return nil, Fail(500, "合同明细核对凭证无法读取")
				}
				row.Fields[key] = text
			}
		}
		if fields := Obj(targetObject["send_fields"]); fields != nil {
			for key, value := range fields {
				text, ok := value.(string)
				if !ok {
					return nil, Fail(500, "合同明细核对凭证无法读取")
				}
				row.SendFields[key] = text
			}
		}
		if flag, ok := targetObject["send_business"].(bool); ok {
			row.SendBusiness = flag
		}
		if readback != "" {
			if Decode([]byte(readback), &row.Readback) != nil || row.Readback == nil {
				return nil, Fail(500, "合同明细核对凭证无法读取")
			}
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

func detailRowLines(snapshot Object, plan []detailPlanRow) ([]Object, bool) {
	lines := Objects(snapshot["lines"])
	for _, row := range plan {
		if row.LineIndex < 0 || row.LineIndex >= len(lines) || lines[row.LineIndex] == nil {
			return nil, false
		}
	}
	return lines, true
}

func (service *contractService) detailFieldCritical(line Object, key string, checkQuantity bool) bool {
	if key == contractBase {
		return checkQuantity
	}
	if key == contractDiscount {
		return contractSplit(line)
	}
	return false
}

func (service *contractService) pairingNative(row Object, saved bool) map[string]string {
	values := service.native(row, saved)
	if key := Str(service.fields["business_type"]); key != "" {
		if text := contractTrim(row[key]); text != "" {
			values["business_type"] = text
		}
	}
	return values
}

// reconcileDetailPlan compares the immutable persisted plan against an
// authoritative detail read. It never writes to Bridge. Missing or conflicting
// required fields block attachment; optional differences remain warnings.
func (service *contractService) reconcileDetailPlan(refreshed, snapshot, sent Object, plan []detailPlanRow, checkQuantity bool, baseNotes []contractNote) ([]contractNote, []detailPlanRow, error) {
	notes := append([]contractNote{}, baseNotes...)
	if err := verifyContractDetailIdentity(refreshed, sent); err != nil {
		return nil, nil, err
	}
	if !contractIsArray(refreshed["contractlist"]) {
		return nil, nil, contractPairError("智邦合同明细无法读取，无法核对补写结果")
	}
	index, err := contractIndex(Objects(refreshed["contractlist"]), true)
	if err != nil {
		return nil, nil, err
	}
	if len(index) != len(plan) {
		return nil, nil, contractPairError(fmt.Sprintf("智邦合同明细行数在核对期间发生变化（计划 %d 行，实际 %d 行），请人工核对", len(plan), len(index)))
	}
	lines, ok := detailRowLines(snapshot, plan)
	if !ok {
		return nil, nil, contractPairError("订单明细与合同核对计划行号不一致，请人工核对")
	}
	verifyRows := make([]contractWriteRow, 0, len(plan))
	resultPlan := make([]detailPlanRow, 0, len(plan))
	var blocking error
	for _, row := range plan {
		updated := row
		updated.State = "planned"
		updated.Readback = nil
		updated.Warning = ""
		actual := index[row.RowID]
		verifyRows = append(verifyRows, contractWriteRow{ID: row.RowID, Business: row.Business, Fields: row.Fields, index: row.LineIndex, before: row.Before})
		if actual == nil {
			updated.State = "manual"
			updated.Warning = fmt.Sprintf("合同明细行 %d 丢失", row.RowID)
			if blocking == nil {
				if checkQuantity {
					blocking = contractQuantityError(fmt.Sprintf("明细行 %d 回读缺失", row.RowID))
				} else {
					blocking = contractPairError(fmt.Sprintf("智邦合同明细行 %d 在核对时缺失，请人工核对", row.RowID))
				}
			}
			resultPlan = append(resultPlan, updated)
			continue
		}
		updated.Readback = actual
		fingerprint, valid := service.detailRowFingerprint(actual)
		if !valid || fingerprint != row.Signature {
			updated.State = "manual"
			updated.Warning = fmt.Sprintf("明细行 %d 在核对前后发生变化", row.RowID)
			if blocking == nil {
				if checkQuantity {
					blocking = contractQuantityError(fmt.Sprintf("明细行 %d 回读的商品、单位、数量或其他原生字段与核对前不一致", row.RowID))
				} else {
					blocking = contractPairError(fmt.Sprintf("智邦合同明细行 %d 在核对前后发生变化，请人工核对", row.RowID))
				}
			}
			resultPlan = append(resultPlan, updated)
			continue
		}
		line := lines[row.LineIndex]
		actualBusiness := contractTrim(actual[contractBusiness])
		if actualBusiness != row.Business {
			warning := fmt.Sprintf("智邦合同明细业务类型回读不一致（行 %d 应为「%s」，实际「%s」）；未自动覆盖，请人工核对", row.RowID, row.Business, actualBusiness)
			notes = append(notes, contractWarning(warning))
			updated.Warning = appendWarning(updated.Warning, "业务类型不一致")
			if contractSplit(line) {
				updated.State = "manual"
				if blocking == nil {
					blocking = contractCheckSplit(verifyRows[len(verifyRows)-1], actual)
					if blocking == nil {
						blocking = contractPairError(fmt.Sprintf("拆分搭赠行 %d 业务类型回读不一致，请人工核对", row.RowID))
					}
				}
			} else if updated.State != "manual" {
				updated.State = "diff"
			}
		}
		fieldKeys := make([]string, 0, len(row.Fields))
		for key := range row.Fields {
			fieldKeys = append(fieldKeys, key)
		}
		slices.Sort(fieldKeys)
		for _, key := range fieldKeys {
			expected := row.Fields[key]
			value, present := actual[key]
			if present && detailFieldMatches(value, expected) {
				continue
			}
			critical := service.detailFieldCritical(line, key, checkQuantity)
			label := key
			if key == contractBase {
				label = "常用单位数量（4637）"
			} else if key == contractDiscount {
				label = "优惠政策（4089）"
			}
			statusText := "缺失"
			if present {
				statusText = "与目标不一致"
			}
			kind := "detail_field_missing"
			if present {
				kind = "detail_field"
			}
			notes = append(notes, contractNote{kind: kind, text: fmt.Sprintf("智邦合同明细回读%s：行 %d「%s」；未自动覆盖，请人工核对", statusText, row.RowID, label)})
			updated.Warning = appendWarning(updated.Warning, key+"不一致")
			if critical {
				updated.State = "manual"
				if blocking == nil {
					if key == contractBase {
						blocking = contractQuantityError(fmt.Sprintf("明细行 %d 回读缺失、为空或数值不一致", row.RowID))
					} else if key == contractDiscount && contractSplit(line) {
						blocking = contractCheckSplit(verifyRows[len(verifyRows)-1], actual)
						if blocking == nil {
							blocking = contractPairError(fmt.Sprintf("拆分搭赠行 %d 优惠政策回读不一致，请人工核对", row.RowID))
						}
					} else {
						blocking = contractPairError(fmt.Sprintf("智邦合同明细行 %d 的「%s」回读与目标不一致，请人工核对", row.RowID, key))
					}
				}
			} else if updated.State != "manual" {
				updated.State = "diff"
			}
		}
		if updated.State == "" || updated.State == "planned" {
			updated.State = "matched"
		}
		resultPlan = append(resultPlan, updated)
	}
	if checkQuantity && blocking == nil {
		if err = service.verifyQuantities(verifyRows, index); err != nil {
			blocking = err
		}
	}
	return notes, resultPlan, blocking
}

func appendWarning(existing, warning string) string {
	if existing == "" {
		return warning
	}
	return existing + "；" + warning
}

func (service *contractService) detailBaseNotes(snapshot, sent, detail Object, quantityWarning string) []contractNote {
	var notes []contractNote
	for _, message := range []string{service.warning, quantityWarning} {
		if message != "" {
			notes = append(notes, contractWarning(message))
		}
	}
	notes = append(notes, service.unmapped(snapshot)...)
	return notes
}

func detailPlanStatus(plan []detailPlanRow, blocking error) string {
	if blocking != nil {
		return "blocked"
	}
	for _, row := range plan {
		if row.State == "manual" {
			return "blocked"
		}
		if row.State == "diff" {
			return "manual"
		}
	}
	return "completed"
}

func (service *contractService) detailPatchPlan(plan []detailPlanRow, snapshot Object, detail Object, checkQuantity bool) ([]detailPlanRow, bool, error) {
	if !contractIsArray(detail["contractlist"]) {
		return nil, false, contractPairError("智邦合同明细无法读取，不能安全核对")
	}
	index, err := contractIndex(Objects(detail["contractlist"]), false)
	if err != nil {
		return nil, false, err
	}
	lines := Objects(snapshot["lines"])
	result := make([]detailPlanRow, 0, len(plan))
	needsWrite := false
	for _, row := range plan {
		actual := index[row.RowID]
		if actual == nil {
			return nil, false, contractPairError(fmt.Sprintf("智邦合同明细缺少行 %d，请人工核对", row.RowID))
		}
		fingerprint, ok := service.detailRowFingerprint(actual)
		if !ok || fingerprint != row.Signature {
			return nil, false, contractPairError(fmt.Sprintf("智邦合同明细行 %d 在核对前后发生变化，请人工核对", row.RowID))
		}
		if row.LineIndex < 0 || row.LineIndex >= len(lines) {
			return nil, false, contractPairError("订单明细与合同核对计划行号不一致，请人工核对")
		}
		line := lines[row.LineIndex]
		patch := detailPlanRow{
			RowID: row.RowID, LineIndex: row.LineIndex, Business: row.Business, Signature: row.Signature,
			Before: actual, Fields: row.Fields, SendFields: map[string]string{},
		}
		actualBusiness := contractTrim(actual[contractBusiness])
		if !detailFieldMatches(actualBusiness, row.Business) {
			if actualBusiness != "" {
				if contractSplit(line) {
					return nil, false, contractPairError(fmt.Sprintf("智邦合同明细行 %d 已有不同的业务类型，系统不会覆盖，请人工核对", row.RowID))
				}
			} else if row.Business != "" {
				patch.SendBusiness = true
			}
		}
		for key, expected := range row.Fields {
			value, present := actual[key]
			if present && detailFieldMatches(value, expected) {
				continue
			}
			if present && !contractBlank(value) {
				if service.detailFieldCritical(line, key, checkQuantity) {
					return nil, false, contractPairError(fmt.Sprintf("智邦合同明细行 %d 的「%s」已有不同内容，系统不会覆盖，请人工核对", row.RowID, key))
				}
				continue
			}
			patch.SendFields[key] = expected
		}
		if patch.SendBusiness || len(patch.SendFields) > 0 {
			needsWrite = true
		}
		result = append(result, patch)
	}
	return result, needsWrite, nil
}

func (service *contractService) detailWriteRows(plan []detailPlanRow) []contractWriteRow {
	rows := make([]contractWriteRow, 0, len(plan))
	for _, row := range plan {
		if !row.SendBusiness && len(row.SendFields) == 0 {
			continue
		}
		item := contractWriteRow{ID: row.RowID}
		if row.SendBusiness {
			item.Business = row.Business
		}
		if len(row.SendFields) > 0 {
			item.Fields = make(map[string]string, len(row.SendFields))
			for key, value := range row.SendFields {
				item.Fields[key] = value
			}
		}
		rows = append(rows, item)
	}
	return rows
}

func detailWriteCritical(checkQuantity bool, snapshot Object) bool {
	return checkQuantity || containsSplitLine(Objects(snapshot["lines"]))
}

func (service *contractService) detailWriteFailure(ctx context.Context, user Identity, state claimState, snapshot Object, checkQuantity bool, baseNotes []contractNote, message string, actor string) (claimState, []contractNote, error) {
	notes := append(append([]contractNote{}, baseNotes...), contractWarning(message))
	if detailWriteCritical(checkQuantity, snapshot) {
		updated, finalNotes, err := persistDetailOutcome(ctx, service, state, notes, "blocked", nil, actor)
		if err != nil {
			return state, nil, err
		}
		if checkQuantity {
			return updated, finalNotes, contractQuantityError(message)
		}
		return updated, finalNotes, Conflict(message + "，暂不自动关联；请按原订单号在智邦核查合同明细后再重试")
	}
	updated, finalNotes, err := persistDetailOutcome(ctx, service, state, notes, "manual", nil, actor)
	if err != nil {
		return state, nil, err
	}
	return updated, finalNotes, nil
}

// reconcileDetailFields first freezes the target plan and reconciles rows
// without writing. Only a brand-new contract created in this call may make a
// single detail write attempt, and only when every differing target cell is
// confirmed empty. Any replay, restart, ambiguity, non-empty human value or
// prior attempt is read-only; differences are preserved as blocking or
// advisory notes instead of being overwritten.
func (service *contractService) reconcileDetailFields(ctx context.Context, user Identity, state claimState, snapshot, sent, detail Object, quantityWarning string, claimedNow bool, progress func(string, string)) (claimState, []contractNote, error) {
	if state.Claim == nil {
		return state, nil, Conflict("合同归属凭证不存在，请人工核对")
	}
	if err := verifyContractDetailIdentity(detail, sent); err != nil {
		return state, nil, err
	}
	baseNotes := service.detailBaseNotes(snapshot, sent, detail, quantityWarning)
	checkQuantity := service.fields["base_quantity"] != nil && quantityWarning == ""
	rows, pairErr := service.pair(detail, sent, snapshot)
	if pairErr != nil {
		updated, _, err := persistDetailOutcome(ctx, service, state, append(baseNotes, contractWarning(pairErr.Error())), "blocked", nil, user.Username)
		if err != nil {
			return state, nil, err
		}
		return updated, nil, pairErr
	}
	fullPlan, planErr := service.planRowsFromWrite(rows)
	if planErr != nil {
		updated, _, err := persistDetailOutcome(ctx, service, state, append(baseNotes, contractWarning(planErr.Error())), "blocked", nil, user.Username)
		if err != nil {
			return state, nil, err
		}
		return updated, nil, planErr
	}
	planRevision := state.Claim.DetailPlanRev
	plan := fullPlan
	if planRevision != 0 {
		persisted, err := loadDetailPlan(ctx, service.app.DB, state.Claim.OrderID, planRevision)
		if err != nil {
			return state, nil, err
		}
		if len(persisted) > 0 {
			plan, err = mergeDetailPlanTargets(persisted, fullPlan)
			if err != nil {
				updated, _, persistErr := persistDetailOutcome(ctx, service, state, append(baseNotes, contractWarning(err.Error())), "blocked", nil, user.Username)
				if persistErr != nil {
					return state, nil, persistErr
				}
				return updated, nil, err
			}
		}
	}
	if claimedNow && state.Claim.DetailAttempt == 0 && planRevision == 0 {
		writePlan, fillable, patchErr := service.detailPatchPlan(plan, snapshot, detail, checkQuantity)
		if patchErr != nil {
			updated, err := persistDetailPlan(ctx, service, state, plan, user.Username, false)
			if err != nil {
				return state, nil, err
			}
			manualPlan := append([]detailPlanRow{}, plan...)
			for index := range manualPlan {
				manualPlan[index].State = "manual"
			}
			updated, finalNotes, persistErr := persistDetailOutcome(ctx, service, updated, append(baseNotes, contractWarning(patchErr.Error())), "blocked", manualPlan, user.Username)
			if persistErr != nil {
				return updated, nil, persistErr
			}
			return updated, finalNotes, patchErr
		}
		if fillable {
			updated, err := persistDetailPlan(ctx, service, state, writePlan, user.Username, true)
			if err != nil {
				return state, nil, err
			}
			state = updated
			remote, valid := contractInteger(state.Claim.ConfirmedOrd)
			if !valid || remote <= 0 {
				updated, finalNotes, failureErr := service.detailWriteFailure(ctx, user, state, snapshot, checkQuantity, baseNotes, "智邦合同标识无效，无法补写明细", user.Username)
				if failureErr == nil {
					failureErr = Conflict("智邦合同标识无效，已暂停关联，请人工核对")
				}
				return updated, finalNotes, failureErr
			}
			if progress != nil {
				progress("detail_business_type", "started")
			}
			doc, writeErr := service.app.Catalog.Bridge(ctx, "POST", fmt.Sprintf("/v1/contracts/%d/detail-fields", remote), "", Object{"rows": service.detailWriteRows(writePlan)})
			report := Obj(doc["report"])
			if writeErr == nil && (doc["ok"] != true || report["saved"] != true) {
				writeErr = Fail(502, "Bridge 未确认合同明细保存结果")
			}
			if writeErr != nil {
				if contractStatus(writeErr) == 401 || contractStatus(writeErr) == 403 {
					writeErr = Fail(502, "Bridge 鉴权失败，请核对 ZHIBANG_BRIDGE_TOKEN")
				}
				if progress != nil {
					progress("detail_business_type", "failed")
				}
				message := "智邦合同明细自定义列写入失败：" + writeErr.Error() + "；请在智邦合同详情手工补填"
				updated, finalNotes, failureErr := service.detailWriteFailure(ctx, user, state, snapshot, checkQuantity, baseNotes, message, user.Username)
				return updated, finalNotes, failureErr
			}
			var skipped []string
			notesList, _ := report["notes"].([]any)
			for _, item := range notesList {
				if note, ok := item.(string); ok && note != "" {
					skipped = append(skipped, note)
				}
			}
			if len(skipped) > 0 {
				baseNotes = append(baseNotes, contractWarning("智邦合同明细列有跳过项（"+strings.Join(skipped, "；")+"）；请核对配置的明细列名"))
				if checkQuantity && strings.Contains(strings.Join(skipped, " "), contractBase) {
					updated, finalNotes, failureErr := service.detailWriteFailure(ctx, user, state, snapshot, true, baseNotes, "常用单位数量（4637）被 Bridge 跳过", user.Username)
					if failureErr == nil {
						failureErr = contractQuantityError("被 Bridge 跳过")
					}
					return updated, finalNotes, failureErr
				}
			}
			refreshed, readErr := service.document(ctx, user.Token, contractDetailPath, Object{"ord": remote})
			if readErr != nil {
				if progress != nil {
					progress("detail_business_type", "readback_failed")
				}
				updated, finalNotes, failureErr := service.detailWriteFailure(ctx, user, state, snapshot, checkQuantity, baseNotes, "智邦合同明细已提交但回读失败："+readErr.Error(), user.Username)
				if failureErr != nil {
					return updated, finalNotes, failureErr
				}
				if detailWriteCritical(checkQuantity, snapshot) {
					return updated, finalNotes, contractQuantityError("回读失败（" + readErr.Error() + "）")
				}
				return updated, finalNotes, nil
			}
			if identityErr := verifyContractDetailIdentity(refreshed, sent); identityErr != nil {
				updated, finalNotes, persistErr := persistDetailOutcome(ctx, service, state, append(baseNotes, contractWarning(identityErr.Error())), "blocked", nil, user.Username)
				if persistErr != nil {
					return updated, nil, persistErr
				}
				return updated, finalNotes, identityErr
			}
			notesAfter, outcomePlan, reconcileErr := service.reconcileDetailPlan(refreshed, snapshot, sent, plan, checkQuantity, baseNotes)
			status := detailPlanStatus(outcomePlan, reconcileErr)
			if reconcileErr != nil {
				notesAfter = append(notesAfter, contractWarning(reconcileErr.Error()))
			}
			updated, finalNotes, persistErr := persistDetailOutcome(ctx, service, state, notesAfter, status, outcomePlan, user.Username)
			if persistErr != nil {
				return updated, nil, persistErr
			}
			if reconcileErr != nil {
				if progress != nil {
					progress("detail_business_type", "mismatch")
				}
				return updated, finalNotes, reconcileErr
			}
			if progress != nil {
				progress("detail_business_type", "saved")
			}
			return updated, finalNotes, nil
		}
	}
	notes, outcomePlan, reconcileErr := service.reconcileDetailPlan(detail, snapshot, sent, plan, checkQuantity, baseNotes)
	status := detailPlanStatus(outcomePlan, reconcileErr)
	if reconcileErr != nil {
		notes = append(notes, contractWarning(reconcileErr.Error()))
	}
	if state.Claim.DetailPlanRev == 0 {
		updated, err := persistDetailPlan(ctx, service, state, plan, user.Username, false)
		if err != nil {
			return state, nil, err
		}
		state = updated
	}
	updated, finalNotes, persistErr := persistDetailOutcome(ctx, service, state, notes, status, outcomePlan, user.Username)
	if persistErr != nil {
		return state, nil, persistErr
	}
	if reconcileErr != nil {
		return updated, finalNotes, reconcileErr
	}
	return updated, finalNotes, nil
}

func sameDetailStringMap(left, right map[string]string) bool {
	if len(left) != len(right) {
		return false
	}
	for key, value := range left {
		if right[key] != value {
			return false
		}
	}
	return true
}

func mergeDetailPlanTargets(persisted, current []detailPlanRow) ([]detailPlanRow, error) {
	if len(persisted) == 0 {
		return current, nil
	}
	targets := make(map[int64]detailPlanRow, len(current))
	for _, row := range current {
		if targets[row.RowID].RowID != 0 {
			return nil, contractPairError(fmt.Sprintf("合同明细核对凭证行 %d 重复，请人工核对", row.RowID))
		}
		targets[row.RowID] = row
	}
	if len(persisted) != len(current) {
		return nil, contractPairError("合同明细核对凭证行数与订单明细不一致，请人工核对")
	}
	result := make([]detailPlanRow, 0, len(persisted))
	seen := map[int64]bool{}
	for _, row := range persisted {
		target, ok := targets[row.RowID]
		if !ok || seen[row.RowID] {
			return nil, contractPairError(fmt.Sprintf("合同明细核对凭证行 %d 与订单明细无法唯一对应，请人工核对", row.RowID))
		}
		seen[row.RowID] = true
		if row.LineIndex != target.LineIndex || row.Business != target.Business ||
			!detailTargetSubset(row.Fields, target.Fields) || !detailTargetSubset(row.SendFields, target.Fields) ||
			(row.SendBusiness && !target.SendBusiness) {
			return nil, contractPairError(fmt.Sprintf("合同明细核对目标在冻结后发生变化（行 %d），请人工核对", row.RowID))
		}
		result = append(result, row)
	}
	return result, nil
}

func detailTargetSubset(subset, target map[string]string) bool {
	for key, value := range subset {
		if target[key] != value {
			return false
		}
	}
	return true
}

func containsSplitLine(lines []Object) bool {
	for _, line := range lines {
		if contractSplit(line) {
			return true
		}
	}
	return false
}
