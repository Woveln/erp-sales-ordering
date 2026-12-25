package sales

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"slices"
	"time"
)

var (
	errContractClaimBusy    = errors.New("contract claim busy")
	errContractClaimLost    = errors.New("contract claim lease lost")
	errContractClaimChanged = errors.New("contract claim changed")
	errContractCollision    = errors.New("contract claim collision")
)

const contractClaimLeaseDuration = 2 * time.Minute

const (
	claimProtocolLegacy int64 = 0
	claimProtocolV2     int64 = 2

	addEvidenceUnknown        = "unknown"
	addEvidenceCode200Unbound = "code200_unbound"
	addEvidenceAcknowledged   = "acknowledged"
	addEvidenceRejected       = "rejected"

	obsLegacy          = "legacy"
	obsUnread          = "unread"
	obsReading         = "reading"
	obsPlanned         = "planned"
	obsObservedUnknown = "observed_unknown"

	entryFinanceApprove = "finance_approve"
	entryDirectCreate   = "direct_create"
	entryApprovedSubmit = "approved_submit"
)

type contractClaim struct {
	OrderID                 string
	ReturnRevision          int64
	Instance                string
	ContractNumber          string
	CustomerID              int64
	ZCustomerID             string
	PayloadDigest           string
	MappingVersion          string
	Stage                   string
	SendAttempt             int64
	DetailAttempt           int64
	DetailPlanRev           int64
	DetailStatus            string
	DetailNotes             []shippingNote
	AddReceipt              Object
	CandidateIDs            []string
	ConfirmedOrd            string
	ObservedOrd             string
	ObservedNumber          string
	ConflictReason          string
	ConflictDetail          string
	Sticky                  bool
	Operator                string
	LeaseToken              sql.NullString
	LeaseGeneration         int64
	LeaseUntilMS            sql.NullInt64
	Revision                int64
	CreatedAt               string
	UpdatedAt               string
	ProtocolVersion         int64
	AddEvidence             string
	Observation             string
	CandidateOrd            string
	ObservationID           string
	PlanDigest              string
	PlanCount               int64
	InflightPhase           string
	EffectiveSend           Object
	FinalEvidenceDigest     string
	SnapshotDigest          string
	AddVeto                 Object
	PlanGeneration          int64
	EntryMode               string
	TrustedRemoteCustomerID string
	RemoteCustomerVerified  bool
	AddRequestDigest        string
	ContractListJSONText    bool
	LastObservationSeq      int64
	LastObservationDigest   string
}

const contractClaimPlainColumns = `order_id,return_revision,instance,contract_number,customer_id,zhibang_customer_id,payload_digest,mapping_version,stage,send_attempt,detail_attempt,detail_plan_revision,detail_status,detail_notes_json,add_receipt_json,candidate_ids_json,confirmed_ord,observed_ord,observed_number,conflict_reason,conflict_detail,sticky,operator,lease_token,lease_generation,lease_until_ms,revision,created_at,updated_at,protocol_version,add_evidence,observation,candidate_ord,observation_id,plan_digest,plan_count,inflight_phase,effective_send_json,final_evidence_digest,snapshot_digest,add_veto_json,plan_generation,entry_mode,trusted_remote_customer_id,remote_customer_verified,add_request_digest,contract_list_json_text,last_observation_seq,last_observation_digest`
const orderContractClaimColumns = `c.order_id,c.return_revision,c.instance,c.contract_number,c.customer_id,c.zhibang_customer_id,c.payload_digest,c.mapping_version,c.stage,c.send_attempt,c.detail_attempt,c.detail_plan_revision,c.detail_status,c.detail_notes_json,c.add_receipt_json,c.candidate_ids_json,c.confirmed_ord,c.observed_ord,c.observed_number,c.conflict_reason,c.conflict_detail,c.sticky,c.operator,c.lease_token,c.lease_generation,c.lease_until_ms,c.revision,c.created_at,c.updated_at,c.protocol_version,c.add_evidence,c.observation,c.candidate_ord,c.observation_id,c.plan_digest,c.plan_count,c.inflight_phase,c.effective_send_json,c.final_evidence_digest,c.snapshot_digest,c.add_veto_json,c.plan_generation,c.entry_mode,c.trusted_remote_customer_id,c.remote_customer_verified,c.add_request_digest,c.contract_list_json_text,c.last_observation_seq,c.last_observation_digest`

type contractClaimScan struct {
	OrderID             sql.NullString
	ReturnRevision      sql.NullInt64
	Instance            sql.NullString
	ContractNumber      sql.NullString
	CustomerID          sql.NullInt64
	ZCustomerID         sql.NullString
	PayloadDigest       sql.NullString
	MappingVersion      sql.NullString
	Stage               sql.NullString
	SendAttempt         sql.NullInt64
	DetailAttempt       sql.NullInt64
	DetailPlanRev       sql.NullInt64
	DetailStatus        sql.NullString
	DetailNotes         sql.NullString
	AddReceipt          sql.NullString
	CandidateIDs        sql.NullString
	ConfirmedOrd        sql.NullString
	ObservedOrd         sql.NullString
	ObservedNumber      sql.NullString
	ConflictReason      sql.NullString
	ConflictDetail      sql.NullString
	Sticky              sql.NullInt64
	Operator            sql.NullString
	LeaseToken          sql.NullString
	LeaseGeneration     sql.NullInt64
	LeaseUntilMS        sql.NullInt64
	Revision            sql.NullInt64
	CreatedAt           sql.NullString
	UpdatedAt           sql.NullString
	ProtocolVersion     sql.NullInt64
	AddEvidence         sql.NullString
	Observation         sql.NullString
	CandidateOrd        sql.NullString
	ObservationID       sql.NullString
	PlanDigest          sql.NullString
	PlanCount           sql.NullInt64
	InflightPhase       sql.NullString
	EffectiveSend       sql.NullString
	FinalEvidenceDigest sql.NullString
	SnapshotDigest      sql.NullString
	AddVeto             sql.NullString
	PlanGeneration      sql.NullInt64
	EntryMode           sql.NullString
	TrustedRemoteCustID sql.NullString
	RemoteCustVerified  sql.NullInt64
	AddRequestDigest    sql.NullString
	ContractListJSON    sql.NullInt64
	LastObservationSeq  sql.NullInt64
	LastObsDigest       sql.NullString
}

func (scan *contractClaimScan) dest() []any {
	return []any{
		&scan.OrderID, &scan.ReturnRevision, &scan.Instance, &scan.ContractNumber, &scan.CustomerID, &scan.ZCustomerID,
		&scan.PayloadDigest, &scan.MappingVersion, &scan.Stage, &scan.SendAttempt, &scan.DetailAttempt, &scan.DetailPlanRev, &scan.DetailStatus,
		&scan.DetailNotes, &scan.AddReceipt, &scan.CandidateIDs, &scan.ConfirmedOrd, &scan.ObservedOrd, &scan.ObservedNumber,
		&scan.ConflictReason, &scan.ConflictDetail, &scan.Sticky, &scan.Operator, &scan.LeaseToken, &scan.LeaseGeneration,
		&scan.LeaseUntilMS, &scan.Revision, &scan.CreatedAt, &scan.UpdatedAt,
		&scan.ProtocolVersion, &scan.AddEvidence, &scan.Observation, &scan.CandidateOrd, &scan.ObservationID,
		&scan.PlanDigest, &scan.PlanCount, &scan.InflightPhase, &scan.EffectiveSend, &scan.FinalEvidenceDigest,
		&scan.SnapshotDigest, &scan.AddVeto, &scan.PlanGeneration, &scan.EntryMode,
		&scan.TrustedRemoteCustID, &scan.RemoteCustVerified, &scan.AddRequestDigest,
		&scan.ContractListJSON, &scan.LastObservationSeq, &scan.LastObsDigest,
	}
}

func (scan contractClaimScan) claim() (*contractClaim, error) {
	if !scan.OrderID.Valid || scan.OrderID.String == "" {
		return nil, nil
	}
	claim := &contractClaim{
		OrderID: scan.OrderID.String, ReturnRevision: scan.ReturnRevision.Int64, Instance: scan.Instance.String,
		ContractNumber: scan.ContractNumber.String, CustomerID: scan.CustomerID.Int64, ZCustomerID: scan.ZCustomerID.String,
		PayloadDigest: scan.PayloadDigest.String, MappingVersion: scan.MappingVersion.String, Stage: scan.Stage.String,
		SendAttempt: scan.SendAttempt.Int64, DetailAttempt: scan.DetailAttempt.Int64, DetailPlanRev: scan.DetailPlanRev.Int64, DetailStatus: scan.DetailStatus.String,
		ConfirmedOrd: scan.ConfirmedOrd.String, ObservedOrd: scan.ObservedOrd.String, ObservedNumber: scan.ObservedNumber.String,
		ConflictReason: scan.ConflictReason.String, ConflictDetail: scan.ConflictDetail.String, Sticky: scan.Sticky.Int64 != 0,
		Operator: scan.Operator.String, LeaseToken: scan.LeaseToken, LeaseGeneration: scan.LeaseGeneration.Int64,
		LeaseUntilMS: scan.LeaseUntilMS, Revision: scan.Revision.Int64, CreatedAt: scan.CreatedAt.String, UpdatedAt: scan.UpdatedAt.String,
		ProtocolVersion: scan.ProtocolVersion.Int64, AddEvidence: scan.AddEvidence.String, Observation: scan.Observation.String,
		CandidateOrd: scan.CandidateOrd.String, ObservationID: scan.ObservationID.String, PlanDigest: scan.PlanDigest.String,
		PlanCount: scan.PlanCount.Int64, InflightPhase: scan.InflightPhase.String, FinalEvidenceDigest: scan.FinalEvidenceDigest.String,
		SnapshotDigest: scan.SnapshotDigest.String, PlanGeneration: scan.PlanGeneration.Int64, EntryMode: scan.EntryMode.String,
		TrustedRemoteCustomerID: scan.TrustedRemoteCustID.String,
		RemoteCustomerVerified:  scan.RemoteCustVerified.Int64 != 0,
		AddRequestDigest:        scan.AddRequestDigest.String,
		ContractListJSONText:    scan.ContractListJSON.Int64 != 0,
		LastObservationSeq:      scan.LastObservationSeq.Int64,
		LastObservationDigest:   scan.LastObsDigest.String,
	}
	if scan.DetailNotes.Valid && scan.DetailNotes.String != "" {
		if Decode([]byte(scan.DetailNotes.String), &claim.DetailNotes) != nil {
			return nil, Fail(500, "合同恢复凭证无法读取")
		}
	}
	if scan.AddReceipt.Valid && scan.AddReceipt.String != "" {
		if Decode([]byte(scan.AddReceipt.String), &claim.AddReceipt) != nil || claim.AddReceipt == nil {
			return nil, Fail(500, "合同恢复凭证无法读取")
		}
	}
	if scan.CandidateIDs.Valid && scan.CandidateIDs.String != "" {
		if Decode([]byte(scan.CandidateIDs.String), &claim.CandidateIDs) != nil {
			return nil, Fail(500, "合同恢复凭证无法读取")
		}
	}
	if scan.EffectiveSend.Valid && scan.EffectiveSend.String != "" {
		if Decode([]byte(scan.EffectiveSend.String), &claim.EffectiveSend) != nil || claim.EffectiveSend == nil {
			return nil, Fail(500, "合同恢复凭证无法读取")
		}
	}
	if scan.AddVeto.Valid && scan.AddVeto.String != "" {
		if Decode([]byte(scan.AddVeto.String), &claim.AddVeto) != nil || claim.AddVeto == nil {
			return nil, Fail(500, "合同恢复凭证无法读取")
		}
	}
	return claim, nil
}

func readContractClaimTx(ctx context.Context, tx *sql.Tx, orderID string) (*contractClaim, error) {
	var scan contractClaimScan
	err := tx.QueryRowContext(ctx, "SELECT "+contractClaimPlainColumns+" FROM contract_claims WHERE order_id=?", orderID).Scan(scan.dest()...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return scan.claim()
}

func readContractClaim(ctx context.Context, db *sql.DB, orderID string) (*contractClaim, error) {
	var scan contractClaimScan
	err := db.QueryRowContext(ctx, "SELECT "+contractClaimPlainColumns+" FROM contract_claims WHERE order_id=?", orderID).Scan(scan.dest()...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return scan.claim()
}

func contractPayloadDigest(payload Object) string {
	sum := sha256.Sum256([]byte(jsonText(payload)))
	return hex.EncodeToString(sum[:])
}

func contractSnapshotDigest(snapshot Object) string {
	if snapshot == nil {
		return ""
	}
	lines := Objects(snapshot["lines"])
	canonicalLines := make([]Object, 0, len(lines))
	for _, line := range lines {
		if line == nil {
			continue
		}
		item := Object{}
		for _, key := range []string{
			"product_id", "code", "name", "model", "unit", "unit_id", "quantity",
			"price_cents", "discount_cents", "freight_cents", "rebate_cents",
			"gift", "business_type", "rule_source", "line_origin", "discount_policy",
			"policy", "base_quantity", "base_unit_name", "purchase_main_quantity",
			"contract_unit", "points", "auxiliary_unit", "auxiliary_quantity",
			"contract_auxiliary_unit_id", "contract_auxiliary_unit", "contract_auxiliary_quantity",
			"warehouse", "storage_location", "outbound_method", "note",
		} {
			if value, ok := line[key]; ok {
				item[key] = value
			}
		}
		canonicalLines = append(canonicalLines, item)
	}
	canonical := Object{
		"zhibang_customer_id": snapshot["zhibang_customer_id"],
		"zhibang_name":        snapshot["zhibang_name"],
		"total_cents":         snapshot["total_cents"],
		"discount_cents":      snapshot["discount_cents"],
		"freight_cents":       snapshot["freight_cents"],
		"rebate_cents":        snapshot["rebate_cents"],
		"rebate_bps":          snapshot["rebate_bps"],
		"freight_mode":        snapshot["freight_mode"],
		"delivery_method":     snapshot["delivery_method"],
		"logistics_company":   snapshot["logistics_company"],
		"address":             snapshot["address"],
		"shipping_address":    snapshot["shipping_address"],
		"header":              snapshot["header"],
		"lines":               canonicalLines,
	}
	if proof := snapshot["shipping_proof"]; proof != nil {
		canonical["shipping_proof"] = proof
	}
	sum := sha256.Sum256([]byte(jsonText(canonical)))
	return hex.EncodeToString(sum[:])
}

func contractBindingDigest(protocolVersion int64, instance, orderID, number string, customerID int64, zCustomer string, returnRevision int64, payloadDigest, snapshotDigest, mappingVersion string) string {
	canonical := Object{
		"protocol_version":    protocolVersion,
		"instance":            instance,
		"order_id":            orderID,
		"contract_number":     number,
		"customer_id":         customerID,
		"zhibang_customer_id": zCustomer,
		"return_revision":     returnRevision,
		"payload_digest":      payloadDigest,
		"snapshot_digest":     snapshotDigest,
		"mapping_version":     mappingVersion,
	}
	sum := sha256.Sum256([]byte(jsonText(canonical)))
	return hex.EncodeToString(sum[:])
}

func (service *contractService) mappingVersion() string {
	encoded := jsonText(Object{
		"write": service.write, "headers": service.headers, "fields": service.fields,
		"columns": service.columns, "policy": service.policy,
	})
	sum := sha256.Sum256([]byte(encoded))
	return hex.EncodeToString(sum[:8])
}

func (service *contractService) claimInstance() string {
	if service.app == nil {
		return "unknown"
	}
	if instance := service.app.shippingConfiguredInstance(); instance != "" {
		return instance
	}
	return "unknown"
}

func dbNowMS(ctx context.Context, tx *sql.Tx) (int64, error) {
	var now int64
	err := tx.QueryRowContext(ctx, `SELECT CAST(strftime('%s','now') AS INTEGER) * 1000`).Scan(&now)
	return now, err
}

func claimLeaseToken() string {
	return "claim:" + shippingProcessBoot + ":" + UUID()
}

func claimLeaseActive(claim *contractClaim, nowMS int64) bool {
	return claim != nil && claim.LeaseToken.Valid && claim.LeaseToken.String != "" && claim.LeaseUntilMS.Valid && claim.LeaseUntilMS.Int64 > nowMS
}

type claimState struct {
	Claim               *contractClaim
	Fresh               bool
	Recovered           bool
	LeaseToken          string
	EntryMode           string
	PayloadDigest       string
	SnapshotDigest      string
	InterruptedInflight string
	FirstReadObsID      string
	FinalEvidenceDigest string
}

func claimHasLegacyTracesTx(ctx context.Context, tx *sql.Tx, orderID string, saved, includeHistory bool) (bool, error) {
	if saved {
		return true, nil
	}
	queries := []string{
		"SELECT EXISTS(SELECT 1 FROM contract_shipping_progress WHERE order_id=?)",
		"SELECT EXISTS(SELECT 1 FROM contract_shipping_attempts WHERE order_id=?)",
		"SELECT EXISTS(SELECT 1 FROM contract_detail_progress WHERE order_id=?)",
		"SELECT EXISTS(SELECT 1 FROM contract_exports WHERE order_id=?)",
		"SELECT EXISTS(SELECT 1 FROM contract_detail_plans WHERE order_id=?)",
		"SELECT EXISTS(SELECT 1 FROM contract_observations WHERE order_id=?)",
		"SELECT EXISTS(SELECT 1 FROM contract_write_ledger WHERE order_id=?)",
	}
	if includeHistory {
		queries = append(queries, "SELECT EXISTS(SELECT 1 FROM contract_claim_history WHERE order_id=?)")
	}
	for _, query := range queries {
		var exists int
		if err := tx.QueryRowContext(ctx, query, orderID).Scan(&exists); err != nil {
			return false, err
		}
		if exists != 0 {
			return true, nil
		}
	}
	return false, nil
}

func (service *contractService) beginContractClaim(ctx context.Context, user Identity, orderID string, payload, snapshot Object, saved bool, revision *int64, entryMode string) (claimState, error) {
	return claimState{}, storeInvalid()
}

func insertClaimHistoryTx(ctx context.Context, tx *sql.Tx, orderID string, revision int64, stage, reason, observed, actor string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO contract_claim_history(order_id,revision,stage,reason,observed_ord,actor,created_at) VALUES(?,?,?,?,?,?,?)`,
		orderID, revision, stage, reason, observed, actor, Timestamp())
	return err
}

func (service *contractService) markClaimConflictTx(ctx context.Context, tx *sql.Tx, claim *contractClaim, reason, detail, actor string) error {
	return service.markClaimConflictObservedTx(ctx, tx, claim, reason, detail, actor, "", "")
}

// markClaimConflictAndCommit persists a sticky conflict before returning it to
// the caller. Callers that already own a transaction must use this helper so a
// deferred rollback cannot erase the safety record.
func (service *contractService) markClaimConflictAndCommit(ctx context.Context, tx *sql.Tx, claim *contractClaim, reason, detail, actor string) error {
	err := service.markClaimConflictTx(ctx, tx, claim, reason, detail, actor)
	if commitErr := tx.Commit(); commitErr != nil {
		return commitErr
	}
	return err
}

func (service *contractService) markClaimConflictObservedTx(ctx context.Context, tx *sql.Tx, claim *contractClaim, reason, detail, actor, observedOrd, observedNumber string) error {
	if claim == nil {
		return Conflict("合同归属凭证不存在，请人工核对")
	}
	if claim.Stage == "conflict" && claim.Sticky {
		return claimConflictError(claim)
	}
	now := Timestamp()
	nextRevision := claim.Revision + 1
	if observedOrd != "" && !containsString(claim.CandidateIDs, observedOrd) {
		claim.CandidateIDs = append(append([]string{}, claim.CandidateIDs...), observedOrd)
	}
	if observedNumber != "" {
		claim.ObservedNumber = observedNumber
	}
	if observedOrd != "" {
		claim.ObservedOrd = observedOrd
	}
	var candidates any
	if len(claim.CandidateIDs) > 0 {
		candidates = jsonText(claim.CandidateIDs)
	}
	result, err := tx.ExecContext(ctx, `UPDATE contract_claims SET stage='conflict',sticky=1,conflict_reason=?,conflict_detail=?,observed_ord=CASE WHEN ?<>'' THEN ? ELSE observed_ord END,observed_number=CASE WHEN ?<>'' THEN ? ELSE observed_number END,candidate_ids_json=COALESCE(?,candidate_ids_json),lease_token=NULL,lease_until_ms=NULL,revision=?,updated_at=? WHERE order_id=? AND revision=?`,
		reason, detail, observedOrd, observedOrd, observedNumber, observedNumber, candidates, nextRevision, now, claim.OrderID, claim.Revision)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return errContractClaimChanged
	}
	if err = insertClaimHistoryTx(ctx, tx, claim.OrderID, nextRevision, "conflict", reason, claim.ObservedOrd, actor); err != nil {
		return err
	}
	claim.Stage, claim.Sticky, claim.ConflictReason, claim.ConflictDetail = "conflict", true, reason, detail
	claim.LeaseToken, claim.LeaseUntilMS = sql.NullString{}, sql.NullInt64{}
	claim.Revision, claim.UpdatedAt = nextRevision, now
	return claimConflictError(claim)
}

func claimConflictHistoryTx(ctx context.Context, tx *sql.Tx, orderID string) (string, error) {
	var reason string
	err := tx.QueryRowContext(ctx, `SELECT reason FROM contract_claim_history WHERE order_id=? AND stage='conflict' ORDER BY id DESC LIMIT 1`, orderID).Scan(&reason)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return reason, nil
}

func claimConflictError(claim *contractClaim) error {
	switch claim.ConflictReason {
	case "contract_preexisting":
		return Conflict("新增前无法确认智邦合同号可用，请核对同号合同和查询结果。本次未发起新增。")
	case "unbound_receipt":
		return FailCode(409, "unbound_receipt", "新增回执未确认合同归属，已保留原单，请人工核对，不要重新开单")
	case "readback_mismatch":
		return Conflict("智邦合同内容已变化，设址后核对不一致，请人工核对原合同，不要重新开单")
	case "approval_unconfirmed":
		return Conflict(approvalUnknown)
	case "write_rejected", "write_unsaved":
		return Conflict("智邦未确认写入或返回异常提示，请人工核对原合同，不要重新开单")
	case "contract_identity_mismatch", "customer_mismatch", "duplicate_contract":
		return Conflict("智邦合同或客户归属存在冲突，已冻结后续写入与关联，请人工核对")
	case "contract_collision":
		return Conflict("智邦合同或编号已被其他订单占用，已冻结并禁止重复写入，请人工核对")
	case "payload_changed", "return_revision_changed":
		return Conflict("订单合同凭证已变化或与已保存报文不一致，请人工核对后再处理")
	default:
		if claim.ConflictDetail != "" {
			return Conflict(claim.ConflictDetail)
		}
		return Conflict("智邦合同归属待人工核对，已冻结后续写入与关联")
	}
}

func (service *contractService) freezeContractClaim(ctx context.Context, state claimState, reason, detail, actor string) error {
	return service.freezeContractClaimObserved(ctx, state, reason, detail, actor, "", "")
}

func (service *contractService) freezeContractClaimObserved(ctx context.Context, state claimState, reason, detail, actor, observedOrd, observedNumber string) error {
	if state.Claim == nil {
		return Conflict("合同归属状态无法确认，请人工核对")
	}
	tx, err := service.app.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	claim, err := readContractClaimTx(ctx, tx, state.Claim.OrderID)
	if err != nil {
		return err
	}
	if claim == nil {
		return Conflict("合同归属凭证不存在，请人工核对")
	}
	if claim.Stage == "conflict" && claim.Sticky {
		return claimConflictError(claim)
	}
	nowMS, err := dbNowMS(ctx, tx)
	if err != nil {
		return err
	}
	if state.LeaseToken != "" && (!claim.LeaseToken.Valid || claim.LeaseToken.String != state.LeaseToken ||
		claim.LeaseGeneration != state.Claim.LeaseGeneration || claim.Revision != state.Claim.Revision ||
		!claim.LeaseUntilMS.Valid || claim.LeaseUntilMS.Int64 <= nowMS) {
		return errContractClaimLost
	}
	err = service.markClaimConflictObservedTx(ctx, tx, claim, reason, detail, actor, observedOrd, observedNumber)
	var api *APIError
	if errors.As(err, &api) {
		if api.Status == 409 {
			if commitErr := tx.Commit(); commitErr != nil {
				return Fail(503, "合同归属冲突状态未能保存，已停止后续写入与关联，请稍后只读核对")
			}
		}
		return err
	}
	if err == nil {
		return nil
	}
	_ = tx.Rollback()
	if fallbackErr := service.fallbackClaimConflictHistory(ctx, state.Claim.OrderID, reason, observedOrd, actor); fallbackErr != nil {
		return Fail(503, "合同归属冲突状态未能保存，已停止后续写入与关联，请稍后只读核对")
	}
	return Fail(503, "合同归属冲突状态未能保存，已停止后续写入与关联，请稍后只读核对")
}

func (service *contractService) renewContractClaim(ctx context.Context, state claimState) (claimState, error) {
	return claimState{}, storeInvalid()
}

func (service *contractService) releaseContractClaim(ctx context.Context, state claimState) {
	if state.Claim == nil || state.LeaseToken == "" {
		return
	}
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	tx, err := service.app.DB.BeginTx(releaseCtx, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	_, _ = tx.ExecContext(releaseCtx, `UPDATE contract_claims SET lease_token=NULL,lease_until_ms=NULL,updated_at=? WHERE protocol_version=0 AND order_id=? AND lease_token=? AND lease_generation=? AND revision=?`,
		Timestamp(), state.Claim.OrderID, state.LeaseToken, state.Claim.LeaseGeneration, state.Claim.Revision)
	_ = tx.Commit()
}

func (service *contractService) cancelFreshClaim(ctx context.Context, state claimState, actor string) error {
	return storeInvalid()
}

func (service *contractService) claimAdd(ctx context.Context, user Identity, state claimState, payload Object, snapshot Object) (claimState, error) {
	return claimState{}, storeInvalid()
}

// persistAddEvidence atomically records the normalized add receipt, early manual
// column veto mask, candidate ordinal (if returned), and add_evidence status.
func (service *contractService) persistAddEvidence(ctx context.Context, state claimState, evidence string, receipt, veto Object, candidateOrd, actor string) (claimState, error) {
	return claimState{}, storeInvalid()
}

func (service *contractService) rejectClaimAfterAdd(ctx context.Context, state claimState, reason string, actor string) error {
	return storeInvalid()
}

func (service *contractService) setInflightPhase(ctx context.Context, state claimState, phase, actor string) (claimState, error) {
	return claimState{}, storeInvalid()
}

// beginFirstDetailRead performs the standalone unread -> reading transition
// before issuing the very first complete detail read. Only the call stack that
// succeeds in this CAS may perform that first read; any crash after commit
// consumes the entitlement.
func (service *contractService) beginFirstDetailRead(ctx context.Context, user Identity, state claimState, ord, number string, payload, snapshot Object) (claimState, error) {
	return claimState{}, storeInvalid()
}

// commitOwnershipAndPlan atomically transitions reading -> planned, confirms
// ownership, writes every full detail plan row, records digest & count, and
// clears inflight_phase. Any failure rolls back everything, leaving reading.
func (service *contractService) commitOwnershipAndPlan(ctx context.Context, user Identity, state claimState, ord, number string, payload, snapshot Object, plan []detailPlanRow, planDigest, detailStatus string, detailNotes []contractNote) (claimState, error) {
	return claimState{}, storeInvalid()
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func (service *contractService) claimConflictBlocks(ctx context.Context, orderID string) (bool, string, error) {
	claim, err := readContractClaim(ctx, service.app.DB, orderID)
	if err != nil {
		return false, "", err
	}
	if claim != nil && (claim.Stage == "conflict" || claim.Sticky) {
		return true, claim.ConflictReason, nil
	}
	var reason string
	err = service.app.DB.QueryRowContext(ctx, `SELECT reason FROM contract_claim_history WHERE order_id=? AND stage='conflict' ORDER BY id DESC LIMIT 1`, orderID).Scan(&reason)
	if err == nil && reason != "" {
		return true, reason, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, "", err
	}
	return false, "", nil
}

func (service *contractService) updateClaimCAS(ctx context.Context, state claimState, actor, reason string, mutate func(*contractClaim), renew bool) (claimState, error) {
	return service.updateClaimCASWith(ctx, state, actor, reason, renew, func(_ *sql.Tx, claim *contractClaim, _ int64) error {
		mutate(claim)
		return nil
	})
}

func (service *contractService) updateClaimCASWith(ctx context.Context, state claimState, actor, reason string, renew bool, apply func(*sql.Tx, *contractClaim, int64) error) (claimState, error) {
	return claimState{}, storeInvalid()
}

func boolInt(value bool) int64 {
	if value {
		return 1
	}
	return 0
}

func nullableInt64(value sql.NullInt64) any {
	if !value.Valid {
		return nil
	}
	return value.Int64
}

func openContractClaim(claim *contractClaim, attached bool) bool {
	if claim == nil {
		return false
	}
	switch claim.Stage {
	case "checking", "possibly_sent", "conflict":
		return true
	case "confirmed":
		return !attached
	default:
		return false
	}
}

func ensureNoOpenContractClaim(ctx context.Context, db orderReader, orderID string, attached bool) error {
	var conflictReason string
	err := db.QueryRowContext(ctx, `SELECT reason FROM contract_claim_history WHERE order_id=? AND stage='conflict' ORDER BY id DESC LIMIT 1`, orderID).Scan(&conflictReason)
	if err == nil && conflictReason != "" {
		return Conflict("该订单存在未解除的合同归属冲突，请人工核对后再操作")
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var scan contractClaimScan
	err = db.QueryRowContext(ctx, "SELECT "+contractClaimPlainColumns+" FROM contract_claims WHERE order_id=?", orderID).Scan(scan.dest()...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	claim, err := scan.claim()
	if err != nil {
		return err
	}
	if openContractClaim(claim, attached) {
		if claim.Stage == "conflict" {
			return Conflict("该订单存在未解除的合同归属冲突，请人工核对后再操作")
		}
		return Conflict("该订单存在未完成的合同归属或恢复凭证，请先核对原合同")
	}
	return nil
}

func contractNumberOccupiedTx(ctx context.Context, tx *sql.Tx, excludeOrderID, instance, number string) (bool, error) {
	if number == "" {
		return false, nil
	}
	var occupied int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM contract_exports WHERE order_id<>? AND (zhibang_number=? OR external_number=?))`, excludeOrderID, number, number).Scan(&occupied); err != nil {
		return false, err
	}
	if occupied != 0 {
		return true, nil
	}
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM contract_claims WHERE order_id<>? AND instance=? AND (contract_number=? OR observed_number=? OR confirmed_ord<>'' AND observed_number=?))`, excludeOrderID, instance, number, number, number).Scan(&occupied); err != nil {
		return false, err
	}
	if occupied != 0 {
		return true, nil
	}
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM contract_shipping_progress WHERE order_id<>? AND instance=? AND contract_number=?)`, excludeOrderID, instance, number).Scan(&occupied); err != nil {
		return false, err
	}
	return occupied != 0, nil
}

func contractOrdinalOccupiedTx(ctx context.Context, tx *sql.Tx, excludeOrderID, instance, ord string) (bool, error) {
	if ord == "" {
		return false, nil
	}
	var occupied int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM contract_exports WHERE order_id<>? AND zhibang_id=?)`, excludeOrderID, ord).Scan(&occupied); err != nil {
		return false, err
	}
	if occupied != 0 {
		return true, nil
	}
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM contract_claim_history WHERE order_id<>? AND observed_ord=?)`, excludeOrderID, ord).Scan(&occupied); err != nil {
		return false, err
	}
	if occupied != 0 {
		return true, nil
	}
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM contract_shipping_progress WHERE order_id<>? AND instance=? AND contract_ord=?)`, excludeOrderID, instance, ord).Scan(&occupied); err != nil {
		return false, err
	}
	if occupied != 0 {
		return true, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT order_id,confirmed_ord,candidate_ord,observed_ord,candidate_ids_json FROM contract_claims WHERE order_id<>? AND instance=?`, excludeOrderID, instance)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var orderID, confirmed, candidate, observed sql.NullString
		var candidates sql.NullString
		if err := rows.Scan(&orderID, &confirmed, &candidate, &observed, &candidates); err != nil {
			return false, err
		}
		if confirmed.String == ord || candidate.String == ord || observed.String == ord {
			return true, nil
		}
		if candidates.Valid && candidates.String != "" {
			var values []string
			if Decode([]byte(candidates.String), &values) != nil {
				return false, Fail(500, "合同归属凭证无法读取")
			}
			if containsString(values, ord) {
				return true, nil
			}
		}
	}
	return false, rows.Err()
}

func sortedKeys(values map[string]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func (service *contractService) fallbackClaimConflictHistory(ctx context.Context, orderID, reason, observed, actor string) error {
	if service.app == nil || service.app.DB == nil {
		return nil
	}
	_, err := service.app.DB.ExecContext(ctx, `INSERT INTO contract_claim_history(order_id,revision,stage,reason,observed_ord,actor,created_at) SELECT ?,COALESCE((SELECT MAX(revision)+1 FROM contract_claim_history WHERE order_id=?),1),'conflict',?,?,?,?`, orderID, orderID, reason, observed, actor, Timestamp())
	return err
}
