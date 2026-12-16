package sales

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

var (
	errContractClaimBusy    = errors.New("contract claim busy")
	errContractClaimLost    = errors.New("contract claim lease lost")
	errContractClaimChanged = errors.New("contract claim changed")
	errContractCollision    = errors.New("contract claim collision")
)

const contractClaimLeaseDuration = 2 * time.Minute

type contractClaim struct {
	OrderID         string
	ReturnRevision  int64
	Instance        string
	ContractNumber  string
	CustomerID      int64
	ZCustomerID     string
	PayloadDigest   string
	MappingVersion  string
	Stage           string
	SendAttempt     int64
	DetailAttempt   int64
	DetailPlanRev   int64
	DetailStatus    string
	DetailNotes     []shippingNote
	AddReceipt      Object
	CandidateIDs    []string
	ConfirmedOrd    string
	ObservedOrd     string
	ObservedNumber  string
	ConflictReason  string
	ConflictDetail  string
	Sticky          bool
	Operator        string
	LeaseToken      sql.NullString
	LeaseGeneration int64
	LeaseUntilMS    sql.NullInt64
	Revision        int64
	CreatedAt       string
	UpdatedAt       string
}

const contractClaimPlainColumns = `order_id,return_revision,instance,contract_number,customer_id,zhibang_customer_id,payload_digest,mapping_version,stage,send_attempt,detail_attempt,detail_plan_revision,detail_status,detail_notes_json,add_receipt_json,candidate_ids_json,confirmed_ord,observed_ord,observed_number,conflict_reason,conflict_detail,sticky,operator,lease_token,lease_generation,lease_until_ms,revision,created_at,updated_at`
const orderContractClaimColumns = `c.order_id,c.return_revision,c.instance,c.contract_number,c.customer_id,c.zhibang_customer_id,c.payload_digest,c.mapping_version,c.stage,c.send_attempt,c.detail_attempt,c.detail_plan_revision,c.detail_status,c.detail_notes_json,c.add_receipt_json,c.candidate_ids_json,c.confirmed_ord,c.observed_ord,c.observed_number,c.conflict_reason,c.conflict_detail,c.sticky,c.operator,c.lease_token,c.lease_generation,c.lease_until_ms,c.revision,c.created_at,c.updated_at`

type contractClaimScan struct {
	OrderID         sql.NullString
	ReturnRevision  sql.NullInt64
	Instance        sql.NullString
	ContractNumber  sql.NullString
	CustomerID      sql.NullInt64
	ZCustomerID     sql.NullString
	PayloadDigest   sql.NullString
	MappingVersion  sql.NullString
	Stage           sql.NullString
	SendAttempt     sql.NullInt64
	DetailAttempt   sql.NullInt64
	DetailPlanRev   sql.NullInt64
	DetailStatus    sql.NullString
	DetailNotes     sql.NullString
	AddReceipt      sql.NullString
	CandidateIDs    sql.NullString
	ConfirmedOrd    sql.NullString
	ObservedOrd     sql.NullString
	ObservedNumber  sql.NullString
	ConflictReason  sql.NullString
	ConflictDetail  sql.NullString
	Sticky          sql.NullInt64
	Operator        sql.NullString
	LeaseToken      sql.NullString
	LeaseGeneration sql.NullInt64
	LeaseUntilMS    sql.NullInt64
	Revision        sql.NullInt64
	CreatedAt       sql.NullString
	UpdatedAt       sql.NullString
}

func (scan *contractClaimScan) dest() []any {
	return []any{
		&scan.OrderID, &scan.ReturnRevision, &scan.Instance, &scan.ContractNumber, &scan.CustomerID, &scan.ZCustomerID,
		&scan.PayloadDigest, &scan.MappingVersion, &scan.Stage, &scan.SendAttempt, &scan.DetailAttempt, &scan.DetailPlanRev, &scan.DetailStatus,
		&scan.DetailNotes, &scan.AddReceipt, &scan.CandidateIDs, &scan.ConfirmedOrd, &scan.ObservedOrd, &scan.ObservedNumber,
		&scan.ConflictReason, &scan.ConflictDetail, &scan.Sticky, &scan.Operator, &scan.LeaseToken, &scan.LeaseGeneration,
		&scan.LeaseUntilMS, &scan.Revision, &scan.CreatedAt, &scan.UpdatedAt,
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
	Claim      *contractClaim
	Fresh      bool
	Recovered  bool
	LeaseToken string
}

func (service *contractService) beginContractClaim(ctx context.Context, user Identity, orderID string, payload Object, saved bool, revision *int64) (claimState, error) {
	token := claimLeaseToken()
	tx, err := service.app.DB.BeginTx(ctx, nil)
	if err != nil {
		return claimState{}, err
	}
	defer tx.Rollback()
	order, err := ReadOrder(ctx, tx, orderID, user)
	if err != nil {
		return claimState{}, err
	}
	if err = contractRevision(order, revision); err != nil {
		return claimState{}, err
	}
	if order["zhibang_id"] != nil {
		return claimState{}, Conflict("订单已关联智邦合同")
	}
	if order["zhibang_number"] != nil {
		return claimState{}, Conflict("订单已有人工登记的合同号码")
	}
	nowMS, err := dbNowMS(ctx, tx)
	if err != nil {
		return claimState{}, err
	}
	nowText := Timestamp()
	instance := service.claimInstance()
	number := Str(order["number"])
	customerID := Int(order["customer_id"])
	snapshot := Obj(order["snapshot"])
	zCustomer, err := snapshotZCustomerID(snapshot, customerID)
	if err != nil {
		return claimState{}, err
	}
	if !ValidID(customerID) || number == "" || instance == "" {
		return claimState{}, Fail(500, "订单合同归属凭证不完整")
	}
	digest := contractPayloadDigest(payload)
	existing, err := readContractClaimTx(ctx, tx, orderID)
	if err != nil {
		return claimState{}, err
	}
	if existing == nil || existing.Stage != "conflict" || !existing.Sticky {
		if reason, historyErr := claimConflictHistoryTx(ctx, tx, orderID); historyErr != nil {
			return claimState{}, historyErr
		} else if reason != "" {
			if existing != nil {
				if markErr := service.markClaimConflictAndCommit(ctx, tx, existing, reason, "存在未解除的合同归属冲突记录，请人工核对", user.Username); markErr != nil {
					var api *APIError
					if !errors.As(markErr, &api) {
						return claimState{}, Fail(503, "合同归属冲突状态未能保存，已停止后续写入与关联，请稍后只读核对")
					}
					return claimState{}, markErr
				}
			}
			return claimState{}, Conflict("该订单存在未解除的合同归属冲突，已禁止后续写入与关联，请人工核对")
		}
	}
	if existing != nil {
		if existing.Stage == "rejected" {
			if _, err = tx.ExecContext(ctx, "DELETE FROM contract_claims WHERE order_id=?", orderID); err != nil {
				return claimState{}, err
			}
			existing = nil
		} else if existing.Sticky || existing.Stage == "conflict" {
			existing.LeaseToken = sql.NullString{}
			existing.LeaseUntilMS = sql.NullInt64{}
			if err = tx.Commit(); err != nil {
				return claimState{}, err
			}
			return claimState{Claim: existing}, nil
		}
	}
	if existing != nil {
		if existing.Instance != instance || existing.ContractNumber != number || existing.CustomerID != customerID || existing.ZCustomerID != zCustomer {
			return claimState{}, service.markClaimConflictAndCommit(ctx, tx, existing, "contract_identity_mismatch", "合同归属凭证与当前订单或智联实例不一致", user.Username)
		}
		if existing.ReturnRevision != Int(order["return_revision"]) {
			return claimState{}, service.markClaimConflictAndCommit(ctx, tx, existing, "return_revision_changed", "订单修订已变化，合同归属凭证冻结，请人工核对", user.Username)
		}
		if existing.PayloadDigest != "" && existing.PayloadDigest != digest {
			return claimState{}, service.markClaimConflictAndCommit(ctx, tx, existing, "payload_changed", "已冻结的合同报文与当前订单不一致，请人工核对", user.Username)
		}
		if existing.MappingVersion != "" && existing.MappingVersion != service.mappingVersion() {
			return claimState{}, service.markClaimConflictAndCommit(ctx, tx, existing, "payload_changed", "合同字段映射已变化，原合同凭证冻结，请人工核对", user.Username)
		}
		if claimLeaseActive(existing, nowMS) {
			if !existing.LeaseToken.Valid || existing.LeaseToken.String != token {
				return claimState{}, Conflict("合同正在核对或提交，请稍后刷新订单查看结果")
			}
		}
		generation := existing.LeaseGeneration + 1
		until := nowMS + contractClaimLeaseDuration.Milliseconds()
		revisionValue := existing.Revision + 1
		leaseResult, leaseErr := tx.ExecContext(ctx, `UPDATE contract_claims SET lease_token=?,lease_generation=?,lease_until_ms=?,revision=?,updated_at=? WHERE order_id=? AND revision=?`,
			token, generation, until, revisionValue, nowText, orderID, existing.Revision)
		if leaseErr != nil {
			return claimState{}, leaseErr
		}
		if count, _ := leaseResult.RowsAffected(); count != 1 {
			return claimState{}, Conflict("合同正在核对或提交，请稍后刷新订单查看结果")
		}
		existing.LeaseToken = sql.NullString{String: token, Valid: true}
		existing.LeaseGeneration = generation
		existing.LeaseUntilMS = sql.NullInt64{Int64: until, Valid: true}
		existing.Revision = revisionValue
		existing.UpdatedAt = nowText
		if err = tx.Commit(); err != nil {
			return claimState{}, err
		}
		return claimState{Claim: existing, Fresh: false, Recovered: existing.Stage == "checking", LeaseToken: token}, nil
	}
	legacy := saved
	var progressExists int
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM contract_shipping_progress WHERE order_id=?)", orderID).Scan(&progressExists); err != nil {
		return claimState{}, err
	}
	if progressExists != 0 {
		legacy = true
	}
	stage := "checking"
	sendAttempt := int64(0)
	detailAttempt := int64(0)
	detailStatus := "pending"
	if legacy {
		stage = "possibly_sent"
		sendAttempt = 1
		// Old records have no trustworthy row journal; recovery only reads.
		detailAttempt = 1
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO contract_claims(order_id,return_revision,instance,contract_number,customer_id,zhibang_customer_id,payload_digest,mapping_version,stage,send_attempt,detail_attempt,detail_status,operator,lease_token,lease_generation,lease_until_ms,revision,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		orderID, Int(order["return_revision"]), instance, number, customerID, zCustomer, digest, service.mappingVersion(), stage,
		sendAttempt, detailAttempt, detailStatus, user.Username, token, 1, nowMS+contractClaimLeaseDuration.Milliseconds(), 1, nowText, nowText)
	if err != nil {
		return claimState{}, err
	}
	if err = insertClaimHistoryTx(ctx, tx, orderID, 1, stage, "claim_started", "", user.Username); err != nil {
		return claimState{}, err
	}
	if err = tx.Commit(); err != nil {
		return claimState{}, err
	}
	claim := &contractClaim{
		OrderID: orderID, ReturnRevision: Int(order["return_revision"]), Instance: instance, ContractNumber: number,
		CustomerID: customerID, ZCustomerID: zCustomer, PayloadDigest: digest, MappingVersion: service.mappingVersion(),
		Stage: stage, SendAttempt: sendAttempt, DetailAttempt: detailAttempt, DetailStatus: detailStatus, Operator: user.Username,
		LeaseToken: sql.NullString{String: token, Valid: true}, LeaseGeneration: 1,
		LeaseUntilMS: sql.NullInt64{Int64: nowMS + contractClaimLeaseDuration.Milliseconds(), Valid: true},
		Revision:     1, CreatedAt: nowText, UpdatedAt: nowText,
	}
	return claimState{Claim: claim, Fresh: !legacy, Recovered: false, LeaseToken: token}, nil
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
	if state.LeaseToken != "" && (!claim.LeaseToken.Valid || claim.LeaseToken.String != state.LeaseToken) {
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
	if state.Claim == nil || state.LeaseToken == "" {
		return state, nil
	}
	tx, err := service.app.DB.BeginTx(ctx, nil)
	if err != nil {
		return state, err
	}
	defer tx.Rollback()
	claim, err := readContractClaimTx(ctx, tx, state.Claim.OrderID)
	if err != nil {
		return state, err
	}
	if claim == nil {
		return state, errContractClaimLost
	}
	if claim.Stage == "conflict" && claim.Sticky {
		return state, claimConflictError(claim)
	}
	nowMS, err := dbNowMS(ctx, tx)
	if err != nil {
		return state, err
	}
	if !claim.LeaseToken.Valid || claim.LeaseToken.String != state.LeaseToken || claim.LeaseGeneration != state.Claim.LeaseGeneration || claim.Revision != state.Claim.Revision {
		return state, errContractClaimLost
	}
	if !claim.LeaseUntilMS.Valid || claim.LeaseUntilMS.Int64 <= nowMS {
		return state, errContractClaimLost
	}
	generation := claim.LeaseGeneration + 1
	revision := claim.Revision + 1
	until := nowMS + contractClaimLeaseDuration.Milliseconds()
	result, err := tx.ExecContext(ctx, `UPDATE contract_claims SET lease_generation=?,lease_until_ms=?,revision=?,updated_at=? WHERE order_id=? AND revision=? AND lease_token=? AND lease_generation=?`,
		generation, until, revision, Timestamp(), claim.OrderID, claim.Revision, state.LeaseToken, claim.LeaseGeneration)
	if err != nil {
		return state, err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return state, errContractClaimLost
	}
	if err = tx.Commit(); err != nil {
		return state, err
	}
	claim.LeaseGeneration, claim.LeaseUntilMS, claim.Revision = generation, sql.NullInt64{Int64: until, Valid: true}, revision
	claim.UpdatedAt = Timestamp()
	state.Claim = claim
	return state, nil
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
	_, _ = tx.ExecContext(releaseCtx, `UPDATE contract_claims SET lease_token=NULL,lease_until_ms=NULL,updated_at=? WHERE order_id=? AND lease_token=? AND lease_generation=? AND revision=?`,
		Timestamp(), state.Claim.OrderID, state.LeaseToken, state.Claim.LeaseGeneration, state.Claim.Revision)
	_ = tx.Commit()
}

func (service *contractService) cancelFreshClaim(ctx context.Context, state claimState, actor string) error {
	if state.Claim == nil || !state.Fresh || state.Claim.SendAttempt != 0 {
		return nil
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
		return nil
	}
	if claim.Stage != "checking" || claim.SendAttempt != 0 || claim.Sticky {
		return errContractClaimChanged
	}
	if !claim.LeaseToken.Valid || claim.LeaseToken.String != state.LeaseToken {
		return errContractClaimLost
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM contract_claims WHERE order_id=? AND revision=? AND lease_token=?", claim.OrderID, claim.Revision, state.LeaseToken); err != nil {
		return err
	}
	if err = insertClaimHistoryTx(ctx, tx, claim.OrderID, claim.Revision+1, "rejected", "pre_add_local_failure", "", actor); err != nil {
		return err
	}
	return tx.Commit()
}

func (service *contractService) claimAdd(ctx context.Context, user Identity, state claimState, payload Object, snapshot Object) (claimState, error) {
	if state.Claim == nil || state.LeaseToken == "" {
		return state, errContractClaimLost
	}
	orderID := state.Claim.OrderID
	tx, err := service.app.DB.BeginTx(ctx, nil)
	if err != nil {
		return state, err
	}
	defer tx.Rollback()
	order, err := ReadOrder(ctx, tx, orderID, user)
	if err != nil {
		return state, err
	}
	if order["zhibang_id"] != nil || order["zhibang_number"] != nil {
		return state, Conflict("订单已关联智邦合同或已登记合同号")
	}
	claim, err := readContractClaimTx(ctx, tx, orderID)
	if err != nil {
		return state, err
	}
	if claim == nil || claim.Stage != "checking" || claim.SendAttempt != 0 || claim.Sticky {
		return state, errContractClaimLost
	}
	if !claim.LeaseToken.Valid || claim.LeaseToken.String != state.LeaseToken || claim.LeaseGeneration != state.Claim.LeaseGeneration || claim.Revision != state.Claim.Revision {
		return state, errContractClaimLost
	}
	nowMS, err := dbNowMS(ctx, tx)
	if err != nil {
		return state, err
	}
	if !claim.LeaseUntilMS.Valid || claim.LeaseUntilMS.Int64 <= nowMS {
		return state, errContractClaimLost
	}
	if claim.ContractNumber != Str(order["number"]) || claim.CustomerID != Int(order["customer_id"]) ||
		claim.ReturnRevision != Int(order["return_revision"]) || claim.PayloadDigest != contractPayloadDigest(payload) {
		return state, service.markClaimConflictAndCommit(ctx, tx, claim, "payload_changed", "合同凭证与订单或冻结核对报文不一致", user.Username)
	}
	occupied, err := contractNumberOccupiedTx(ctx, tx, orderID, claim.Instance, claim.ContractNumber)
	if err != nil {
		return state, err
	}
	if occupied {
		return state, service.markClaimConflictAndCommit(ctx, tx, claim, "contract_collision", "订单合同编号已被其他订单占用，禁止重复新增", user.Username)
	}
	var legacyProgress int
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM contract_shipping_progress WHERE order_id=?)", orderID).Scan(&legacyProgress); err != nil {
		return state, err
	}
	if legacyProgress != 0 {
		return state, service.markClaimConflictAndCommit(ctx, tx, claim, "legacy_progress_conflict", "存在旧收货地址进度，禁止直接补建合同", user.Username)
	}
	if _, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO contract_exports(order_id,external_number) VALUES(?,?)", orderID, claim.ContractNumber); err != nil {
		return state, err
	}
	text, err := json.Marshal(payload)
	if err != nil {
		return state, err
	}
	result, err := tx.ExecContext(ctx, "UPDATE contract_exports SET submitted_payload=? WHERE order_id=? AND submitted_payload IS NULL AND zhibang_number IS NULL AND zhibang_id IS NULL", string(text), orderID)
	if err != nil {
		return state, err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return state, Conflict("合同状态已变化，请刷新订单并回查")
	}
	generation := claim.LeaseGeneration + 1
	revision := claim.Revision + 1
	until := nowMS + contractClaimLeaseDuration.Milliseconds()
	nowText := Timestamp()
	result, err = tx.ExecContext(ctx, `UPDATE contract_claims SET stage='possibly_sent',send_attempt=send_attempt+1,operator=?,lease_generation=?,lease_until_ms=?,revision=?,updated_at=? WHERE order_id=? AND revision=? AND lease_token=? AND lease_generation=?`,
		user.Username, generation, until, revision, nowText, orderID, claim.Revision, state.LeaseToken, claim.LeaseGeneration)
	if err != nil {
		return state, err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return state, errContractClaimLost
	}
	if err = insertClaimHistoryTx(ctx, tx, orderID, revision, "possibly_sent", "add_claimed", "", user.Username); err != nil {
		return state, err
	}
	if err = tx.Commit(); err != nil {
		return state, err
	}
	claim.Stage = "possibly_sent"
	claim.SendAttempt++
	claim.Operator = user.Username
	claim.LeaseGeneration, claim.LeaseUntilMS, claim.Revision, claim.UpdatedAt = generation, sql.NullInt64{Int64: until, Valid: true}, revision, nowText
	state.Claim = claim
	return state, nil
}

// persistAddReceipt records the upstream add acknowledgement before any
// subsequent read or detail write. A restart can then reconcile the exact
// candidate without treating a later same-number contract as ours.
func (service *contractService) persistAddReceipt(ctx context.Context, state claimState, receipt Object, actor string) (claimState, error) {
	if state.Claim == nil || state.LeaseToken == "" || len(receipt) == 0 {
		return state, errContractClaimChanged
	}
	return service.updateClaimCASWith(ctx, state, actor, "add_receipt_observed", true, func(tx *sql.Tx, claim *contractClaim, _ int64) error {
		if claim.SendAttempt <= 0 || claim.Stage == "conflict" || claim.Sticky {
			return errContractClaimChanged
		}
		claim.AddReceipt = receipt
		text := jsonText(receipt)
		_, err := tx.ExecContext(ctx, `UPDATE contract_claims SET add_receipt_json=?,updated_at=? WHERE order_id=?`, text, Timestamp(), claim.OrderID)
		return err
	})
}

func (service *contractService) rejectClaimAfterAdd(ctx context.Context, state claimState, reason string, actor string) error {
	if state.Claim == nil || state.LeaseToken == "" {
		return nil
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
		return errContractClaimLost
	}
	if !claim.LeaseToken.Valid || claim.LeaseToken.String != state.LeaseToken || claim.LeaseGeneration != state.Claim.LeaseGeneration || claim.Revision != state.Claim.Revision {
		return errContractClaimLost
	}
	now := Timestamp()
	revision := claim.Revision + 1
	if _, err = tx.ExecContext(ctx, `UPDATE contract_claims SET stage='rejected',lease_token=NULL,lease_until_ms=NULL,revision=?,updated_at=? WHERE order_id=? AND revision=?`, revision, now, claim.OrderID, claim.Revision); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE contract_exports SET submitted_payload=NULL WHERE order_id=? AND zhibang_number IS NULL AND zhibang_id IS NULL`, claim.OrderID); err != nil {
		return err
	}
	if err = insertClaimHistoryTx(ctx, tx, claim.OrderID, revision, "rejected", reason, "", actor); err != nil {
		return err
	}
	return tx.Commit()
}

func (service *contractService) confirmClaimOwnership(ctx context.Context, state claimState, ord, number string, receipt Object, actor string) (claimState, error) {
	if state.Claim == nil || state.LeaseToken == "" {
		return state, errContractClaimLost
	}
	tx, err := service.app.DB.BeginTx(ctx, nil)
	if err != nil {
		return state, err
	}
	defer tx.Rollback()
	claim, err := readContractClaimTx(ctx, tx, state.Claim.OrderID)
	if err != nil {
		return state, err
	}
	if claim == nil || claim.Stage == "conflict" {
		if claim != nil {
			return state, claimConflictError(claim)
		}
		return state, errContractClaimLost
	}
	if !claim.LeaseToken.Valid || claim.LeaseToken.String != state.LeaseToken || claim.LeaseGeneration != state.Claim.LeaseGeneration || claim.Revision != state.Claim.Revision {
		return state, errContractClaimLost
	}
	if claim.SendAttempt <= 0 {
		return state, errContractClaimLost
	}
	nowMS, err := dbNowMS(ctx, tx)
	if err != nil {
		return state, err
	}
	if !claim.LeaseUntilMS.Valid || claim.LeaseUntilMS.Int64 <= nowMS {
		return state, errContractClaimLost
	}
	if number == "" {
		number = claim.ContractNumber
	}
	if number != claim.ContractNumber {
		return state, service.markClaimConflictAndCommit(ctx, tx, claim, "contract_identity_mismatch", "智邦合同编号与订单冻结编号不一致", actor)
	}
	occupied, err := contractOrdinalOccupiedTx(ctx, tx, claim.OrderID, claim.Instance, ord)
	if err != nil {
		return state, err
	}
	if !occupied {
		occupied, err = contractNumberOccupiedTx(ctx, tx, claim.OrderID, claim.Instance, number)
		if err != nil {
			return state, err
		}
	}
	if occupied {
		return state, errContractCollision
	}
	nowText := Timestamp()
	generation := claim.LeaseGeneration + 1
	revision := claim.Revision + 1
	until := nowMS + contractClaimLeaseDuration.Milliseconds()
	candidates := append([]string{}, claim.CandidateIDs...)
	if !containsString(candidates, ord) {
		candidates = append(candidates, ord)
	}
	candidateText := jsonText(candidates)
	receiptText := ""
	if len(receipt) > 0 {
		receiptText = jsonText(receipt)
	}
	var receiptValue any
	if receiptText != "" {
		receiptValue = receiptText
	}
	_, err = tx.ExecContext(ctx, `UPDATE contract_claims SET stage='confirmed',confirmed_ord=?,observed_ord=?,observed_number=?,candidate_ids_json=?,add_receipt_json=COALESCE(?,add_receipt_json),operator=?,lease_generation=?,lease_until_ms=?,revision=?,updated_at=? WHERE order_id=? AND revision=? AND lease_token=?`,
		ord, ord, number, candidateText, receiptValue, actor, generation, until, revision, nowText, claim.OrderID, claim.Revision, state.LeaseToken)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return state, errContractCollision
		}
		return state, err
	}
	if err = insertClaimHistoryTx(ctx, tx, claim.OrderID, revision, "confirmed", "ownership_confirmed", ord, actor); err != nil {
		return state, err
	}
	if err = tx.Commit(); err != nil {
		return state, err
	}
	claim.Stage = "confirmed"
	claim.ConfirmedOrd, claim.ObservedOrd, claim.ObservedNumber = ord, ord, number
	claim.CandidateIDs = candidates
	if receipt != nil {
		claim.AddReceipt = receipt
	}
	claim.Operator = actor
	claim.LeaseGeneration, claim.LeaseUntilMS, claim.Revision, claim.UpdatedAt = generation, sql.NullInt64{Int64: until, Valid: true}, revision, nowText
	state.Claim = claim
	return state, nil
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
	if state.Claim == nil || state.LeaseToken == "" {
		return state, errContractClaimLost
	}
	tx, err := service.app.DB.BeginTx(ctx, nil)
	if err != nil {
		return state, err
	}
	defer tx.Rollback()
	claim, err := readContractClaimTx(ctx, tx, state.Claim.OrderID)
	if err != nil {
		return state, err
	}
	if claim == nil {
		return state, errContractClaimLost
	}
	if claim.Stage == "conflict" && claim.Sticky {
		return state, claimConflictError(claim)
	}
	nowMS, err := dbNowMS(ctx, tx)
	if err != nil {
		return state, err
	}
	if !claim.LeaseToken.Valid || claim.LeaseToken.String != state.LeaseToken || claim.LeaseGeneration != state.Claim.LeaseGeneration || claim.Revision != state.Claim.Revision {
		return state, errContractClaimLost
	}
	if !claim.LeaseUntilMS.Valid || claim.LeaseUntilMS.Int64 <= nowMS {
		return state, errContractClaimLost
	}
	nextRevision := claim.Revision + 1
	if apply != nil {
		if err = apply(tx, claim, nextRevision); err != nil {
			return state, err
		}
	}
	claim.Revision = nextRevision
	if renew {
		claim.LeaseGeneration++
		claim.LeaseUntilMS = sql.NullInt64{Int64: nowMS + contractClaimLeaseDuration.Milliseconds(), Valid: true}
	}
	claim.UpdatedAt = Timestamp()
	var notesValue any
	if len(claim.DetailNotes) > 0 {
		notesValue = jsonText(claim.DetailNotes)
	}
	var receiptValue any
	if len(claim.AddReceipt) > 0 {
		receiptValue = jsonText(claim.AddReceipt)
	}
	candidates := jsonText(claim.CandidateIDs)
	if len(claim.CandidateIDs) == 0 {
		candidates = "[]"
	}
	result, err := tx.ExecContext(ctx, `UPDATE contract_claims SET stage=?,send_attempt=?,detail_attempt=?,detail_plan_revision=?,detail_status=?,detail_notes_json=?,add_receipt_json=?,candidate_ids_json=?,confirmed_ord=?,observed_ord=?,observed_number=?,conflict_reason=?,conflict_detail=?,sticky=?,operator=?,lease_token=?,lease_generation=?,lease_until_ms=?,revision=?,updated_at=? WHERE order_id=? AND revision=? AND lease_token=? AND lease_generation=?`,
		claim.Stage, claim.SendAttempt, claim.DetailAttempt, claim.DetailPlanRev, claim.DetailStatus, notesValue, receiptValue, candidates,
		claim.ConfirmedOrd, claim.ObservedOrd, claim.ObservedNumber, claim.ConflictReason, claim.ConflictDetail, boolInt(claim.Sticky),
		claim.Operator, claim.LeaseToken, claim.LeaseGeneration, nullableInt64(claim.LeaseUntilMS), claim.Revision, claim.UpdatedAt,
		claim.OrderID, state.Claim.Revision, state.LeaseToken, state.Claim.LeaseGeneration)
	if err != nil {
		return state, err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return state, errContractClaimLost
	}
	if reason != "" {
		if err = insertClaimHistoryTx(ctx, tx, claim.OrderID, nextRevision, claim.Stage, reason, claim.ObservedOrd, actor); err != nil {
			return state, err
		}
	}
	if err = tx.Commit(); err != nil {
		return state, err
	}
	state.Claim = claim
	return state, nil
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
	rows, err := tx.QueryContext(ctx, `SELECT order_id,confirmed_ord,observed_ord,candidate_ids_json FROM contract_claims WHERE order_id<>? AND instance=?`, excludeOrderID, instance)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var orderID, confirmed, observed sql.NullString
		var candidates sql.NullString
		if err := rows.Scan(&orderID, &confirmed, &observed, &candidates); err != nil {
			return false, err
		}
		if confirmed.String == ord || observed.String == ord {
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

func (service *contractService) fallbackClaimConflictHistory(ctx context.Context, orderID, reason, observed, actor string) error {
	if service.app == nil || service.app.DB == nil {
		return nil
	}
	_, err := service.app.DB.ExecContext(ctx, `INSERT INTO contract_claim_history(order_id,revision,stage,reason,observed_ord,actor,created_at) SELECT ?,COALESCE((SELECT MAX(revision)+1 FROM contract_claim_history WHERE order_id=?),1),'conflict',?,?,?,?`, orderID, orderID, reason, observed, actor, Timestamp())
	return err
}
