package sales

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

var _ ContractObservationStore = (*contractService)(nil)

type immutablePlanRow struct {
	OrderID        string
	PlanGeneration int64
	SnapshotIndex  int
	RowID          int64
	NativeJSON     string
	PresenceJSON   string
	TargetJSON     string
	InitialAllow   map[string]bool
	InitialRawJSON string
	Deny           map[string]bool
	DenyRawJSON    string
	RowDigest      string
	CreatedAt      string
}

type persistedObservationEvidence struct {
	Stage            EvaluateStage        `json:"stage"`
	Endpoint         ContractEndpointKind `json:"endpoint"`
	TransportOutcome TransportOutcome     `json:"transport_outcome"`
	HTTP             int                  `json:"http"`
	Identity         ObservedIdentity     `json:"identity"`
	Rows             []ObservedRow        `json:"rows,omitempty"`
	Deny             WriteDeny            `json:"deny"`
	Warnings         []ObservationWarning `json:"warnings,omitempty"`
	Blockers         []ObservationBlocker `json:"blockers,omitempty"`
	Binding          *Binding             `json:"binding,omitempty"`
	Delta            ObservationDelta     `json:"delta"`
	CanWriteDetail   bool                 `json:"can_write_detail"`
	CanAttach        bool                 `json:"can_attach"`
}

type persistedObservationRow struct {
	ObservationSeq   int64
	ObservationID    string
	Stage            EvaluateStage
	Attempt          int64
	RemoteOrd        string
	RequestDigest    string
	RawDigest        string
	TransportOutcome TransportOutcome
	HTTPStatus       int
	Evidence         persistedObservationEvidence
	BindingDigest    string
	PrevDigest       string
	Digest           string
	Actor            string
	CreatedAt        string
}

func sha256HexString(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func validEvaluateStage(stage EvaluateStage) bool {
	switch stage {
	case StageReceipt, StageFirst, StagePrePatch, StagePostPatch, StagePreAddress, StageFinal:
		return true
	default:
		return false
	}
}

func validWriteKind(kind WriteKind) bool {
	switch kind {
	case WriteKindAdd, WriteKindDetailPost, WriteKindShippingPut:
		return true
	default:
		return false
	}
}

func validAddEvidence(value string) bool {
	switch value {
	case addEvidenceUnknown, addEvidenceCode200Unbound, addEvidenceAcknowledged, addEvidenceRejected:
		return true
	default:
		return false
	}
}

func parsePositiveOrd(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	parsed, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || parsed <= 0 {
		return 0
	}
	return parsed
}

func formatPositiveOrd(ord int64) string {
	if ord <= 0 {
		return ""
	}
	return strconv.FormatInt(ord, 10)
}

func boundaryFromClaim(claim *contractClaim, actor string) LeaseBoundary {
	boundary := LeaseBoundary{
		OrderID:          claim.OrderID,
		Instance:         claim.Instance,
		ReturnRevision:   claim.ReturnRevision,
		LeaseGeneration:  claim.LeaseGeneration,
		ClaimRevision:    claim.Revision,
		MappingVersion:   claim.MappingVersion,
		SnapshotDigest:   claim.SnapshotDigest,
		PayloadDigest:    claim.PayloadDigest,
		AddRequestDigest: claim.AddRequestDigest,
		CandidateOrd:     parsePositiveOrd(claim.CandidateOrd),
		RemoteOrd:        parsePositiveOrd(claim.ConfirmedOrd),
		Attempt:          claim.SendAttempt,
		Actor:            actor,
	}
	if claim.LeaseToken.Valid {
		boundary.LeaseToken = claim.LeaseToken.String
	}
	if claim.LeaseUntilMS.Valid {
		boundary.LeaseUntilMS = claim.LeaseUntilMS.Int64
	}
	if boundary.RemoteOrd == 0 {
		boundary.RemoteOrd = parsePositiveOrd(claim.ObservedOrd)
	}
	return boundary
}

func canonicalMarshalString(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "{}"
	}
	return string(encoded)
}

func computeImmutableRowDigest(orderID string, planGen int64, snapshotIndex int, rowID int64, nativeJSON, presenceJSON, targetJSON, allowJSON, denyJSON string) string {
	return sha256HexString(canonicalMarshalString(Object{
		"order_id":           orderID,
		"plan_generation":    planGen,
		"snapshot_index":     snapshotIndex,
		"row_id":             rowID,
		"native_json":        nativeJSON,
		"presence_json":      presenceJSON,
		"target_json":        targetJSON,
		"initial_allow_json": allowJSON,
		"deny_json":          denyJSON,
	}))
}

func computeImmutablePlanDigest(bindingDigest string, rows []immutablePlanRow) string {
	sorted := append([]immutablePlanRow(nil), rows...)
	slices.SortFunc(sorted, func(left, right immutablePlanRow) int {
		if left.SnapshotIndex != right.SnapshotIndex {
			if left.SnapshotIndex < right.SnapshotIndex {
				return -1
			}
			return 1
		}
		if left.RowID < right.RowID {
			return -1
		}
		if left.RowID > right.RowID {
			return 1
		}
		return 0
	})
	items := make([]Object, 0, len(sorted))
	for _, row := range sorted {
		recomputed := computeImmutableRowDigest(
			row.OrderID, row.PlanGeneration, row.SnapshotIndex, row.RowID,
			row.NativeJSON, row.PresenceJSON, row.TargetJSON, row.InitialRawJSON, row.DenyRawJSON,
		)
		items = append(items, Object{
			"snapshot_index": row.SnapshotIndex,
			"row_id":         row.RowID,
			"row_digest":     recomputed,
			"stored_digest":  row.RowDigest,
		})
	}
	return sha256HexString(canonicalMarshalString(Object{
		"binding_digest": bindingDigest,
		"rows":           items,
	}))
}

func computeObservationDigest(orderID string, seq int64, obsID string, stage EvaluateStage, attempt int64, remoteOrd, requestDigest, rawDigest string, outcome TransportOutcome, httpStatus int, bindingDigest, evidenceJSON, prevDigest string) string {
	return sha256HexString(canonicalMarshalString(Object{
		"order_id":          orderID,
		"observation_seq":   seq,
		"observation_id":    obsID,
		"stage":             string(stage),
		"attempt":           attempt,
		"remote_ord":        remoteOrd,
		"request_digest":    requestDigest,
		"raw_digest":        rawDigest,
		"transport_outcome": string(outcome),
		"http_status":       httpStatus,
		"binding_digest":    bindingDigest,
		"evidence_digest":   sha256HexString(evidenceJSON),
		"prev_digest":       prevDigest,
	}))
}

func computeWriteLedgerDigest(orderID string, kind WriteKind, attempt, obsSeq, planGen int64, requestDigest, subsetJSON, state, prevDigest string) string {
	return sha256HexString(canonicalMarshalString(Object{
		"order_id":              orderID,
		"kind":                  string(kind),
		"attempt":               attempt,
		"observation_seq":       obsSeq,
		"plan_generation":       planGen,
		"request_digest":        requestDigest,
		"effective_subset_json": subsetJSON,
		"state":                 state,
		"prev_digest":           prevDigest,
	}))
}

func mergeWriteDenyIntoVeto(veto Object, deny WriteDeny) Object {
	merged := Object{}
	if veto != nil {
		maps.Copy(merged, veto)
	}
	if deny.BlockAllWrites {
		merged["block_all_writes"] = true
	}
	if len(deny.GlobalKeys) > 0 {
		global := Object{}
		if prev := Obj(merged["global_keys"]); prev != nil {
			maps.Copy(global, prev)
		}
		for key, blocked := range deny.GlobalKeys {
			if blocked && key != "" {
				global[key] = true
			}
		}
		if len(global) > 0 {
			merged["global_keys"] = global
		}
	}
	if len(deny.Reasons) > 0 {
		reasons := Object{}
		if prev := Obj(merged["reasons"]); prev != nil {
			maps.Copy(reasons, prev)
		}
		for key, reason := range deny.Reasons {
			if key != "" && reason != "" {
				reasons[key] = reason
			}
		}
		if len(reasons) > 0 {
			merged["reasons"] = reasons
		}
	}
	merged = MergeForbiddenWriteVeto(merged, deny.ByRowID)
	if len(merged) == 0 {
		return nil
	}
	return merged
}

func writeDenyFromVeto(veto Object) WriteDeny {
	result := WriteDeny{
		ByRowID:    ForbiddenWritesFromVeto(veto),
		GlobalKeys: map[string]bool{},
		Reasons:    map[string]string{},
	}
	if len(veto) == 0 {
		return result
	}
	if blocked, ok := veto["block_all_writes"].(bool); ok && blocked {
		result.BlockAllWrites = true
	}
	for key, val := range Obj(veto["global_keys"]) {
		if val == true && key != "" {
			result.GlobalKeys[key] = true
		}
	}
	for key, val := range Obj(veto["reasons"]) {
		if text, ok := val.(string); ok && key != "" && text != "" {
			result.Reasons[key] = text
		}
	}
	return result
}

func validObservationBinding(binding *Binding, rows []ObservedRow) bool {
	if binding == nil || binding.Digest == "" || binding.RowCount <= 0 || len(rows) != binding.RowCount {
		return false
	}
	if len(binding.IndexToRowID) != binding.RowCount || len(binding.RowIDToIndex) != binding.RowCount {
		return false
	}
	seenRowID := make(map[int64]bool, len(rows))
	seenIdx := make(map[int]bool, len(rows))
	for _, row := range rows {
		if row.RowID <= 0 || row.SnapshotIndex < 0 {
			return false
		}
		if seenRowID[row.RowID] || seenIdx[row.SnapshotIndex] {
			return false
		}
		mappedRow, okIdx := binding.IndexToRowID[row.SnapshotIndex]
		mappedIdx, okRow := binding.RowIDToIndex[row.RowID]
		if !okIdx || !okRow || mappedRow != row.RowID || mappedIdx != row.SnapshotIndex {
			return false
		}
		seenRowID[row.RowID] = true
		seenIdx[row.SnapshotIndex] = true
	}
	return true
}

func loadImmutablePlanTx(ctx context.Context, tx *sql.Tx, orderID string, planGen int64) ([]immutablePlanRow, error) {
	if planGen <= 0 {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT order_id,plan_generation,snapshot_index,row_id,native_json,presence_json,target_json,initial_allow_json,deny_json,row_digest,created_at
		FROM contract_detail_plans WHERE order_id=? AND plan_generation=? ORDER BY snapshot_index,row_id`, orderID, planGen)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []immutablePlanRow
	for rows.Next() {
		var item immutablePlanRow
		if err = rows.Scan(&item.OrderID, &item.PlanGeneration, &item.SnapshotIndex, &item.RowID,
			&item.NativeJSON, &item.PresenceJSON, &item.TargetJSON, &item.InitialRawJSON, &item.DenyRawJSON,
			&item.RowDigest, &item.CreatedAt); err != nil {
			return nil, err
		}
		item.InitialAllow = map[string]bool{}
		if err = json.Unmarshal([]byte(item.InitialRawJSON), &item.InitialAllow); err != nil {
			return nil, Fail(500, "合同不可变计划授权集无法解析")
		}
		item.Deny = map[string]bool{}
		if err = json.Unmarshal([]byte(item.DenyRawJSON), &item.Deny); err != nil {
			return nil, Fail(500, "合同不可变计划禁写集无法解析")
		}
		expectedDigest := computeImmutableRowDigest(
			item.OrderID, item.PlanGeneration, item.SnapshotIndex, item.RowID,
			item.NativeJSON, item.PresenceJSON, item.TargetJSON, item.InitialRawJSON, item.DenyRawJSON,
		)
		if item.RowDigest != expectedDigest {
			return nil, Conflict("合同不可变明细计划行摘要校验失败，禁止继续写入或关联")
		}
		result = append(result, item)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func loadObservationsTx(ctx context.Context, tx *sql.Tx, orderID string) ([]persistedObservationRow, error) {
	rows, err := tx.QueryContext(ctx, `SELECT observation_seq,observation_id,stage,attempt,remote_ord,request_digest,raw_digest,transport_outcome,http_status,evidence_json,binding_digest,prev_digest,digest,actor,created_at
		FROM contract_observations WHERE order_id=? ORDER BY observation_seq ASC`, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []persistedObservationRow
	for rows.Next() {
		var item persistedObservationRow
		var stageText, outcomeText, evidenceRaw string
		if err = rows.Scan(&item.ObservationSeq, &item.ObservationID, &stageText, &item.Attempt,
			&item.RemoteOrd, &item.RequestDigest, &item.RawDigest, &outcomeText, &item.HTTPStatus,
			&evidenceRaw, &item.BindingDigest, &item.PrevDigest, &item.Digest, &item.Actor, &item.CreatedAt); err != nil {
			return nil, err
		}
		item.Stage = EvaluateStage(stageText)
		item.TransportOutcome = TransportOutcome(outcomeText)
		if err = json.Unmarshal([]byte(evidenceRaw), &item.Evidence); err != nil {
			return nil, Fail(500, "合同观察账证据无法解析")
		}
		expectedDigest := computeObservationDigest(
			orderID, item.ObservationSeq, item.ObservationID, item.Stage, item.Attempt,
			item.RemoteOrd, item.RequestDigest, item.RawDigest, item.TransportOutcome,
			item.HTTPStatus, item.BindingDigest, evidenceRaw, item.PrevDigest,
		)
		if item.Digest != expectedDigest {
			return nil, Conflict("合同观察账摘要链校验失败，禁止继续写入或关联")
		}
		result = append(result, item)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func detectConfirmedCellRegression(table EndpointFieldTable, prior []persistedObservationRow, current Observation) (map[int64]map[string]bool, string) {
	if len(prior) == 0 || current.TransportOutcome != TransportOutcomeOK || len(current.Rows) == 0 {
		return nil, ""
	}
	confirmed := map[int64]map[string]string{}
	for _, prev := range prior {
		if prev.TransportOutcome != TransportOutcomeOK {
			continue
		}
		for _, row := range prev.Evidence.Rows {
			if row.RowID <= 0 {
				continue
			}
			for key, cell := range row.CustomCells {
				if key == "" || cell.State != FieldStateValid || strings.TrimSpace(cell.Value) == "" {
					continue
				}
				if confirmed[row.RowID] == nil {
					confirmed[row.RowID] = map[string]string{}
				}
				confirmed[row.RowID][key] = cell.Value
			}
		}
	}
	if len(confirmed) == 0 {
		return nil, ""
	}
	currentByRow := make(map[int64]ObservedRow, len(current.Rows))
	for _, row := range current.Rows {
		if row.RowID > 0 {
			currentByRow[row.RowID] = row
		}
	}
	regressed := map[int64]map[string]bool{}
	var firstDetail string
	for rowID, cells := range confirmed {
		currRow, ok := currentByRow[rowID]
		if !ok {
			continue
		}
		for key, expectedVal := range cells {
			currCell, exists := currRow.CustomCells[key]
			if !exists || currCell.State != FieldStateValid || !detailValueEqual(table, key, currCell.Value, expectedVal) {
				if regressed[rowID] == nil {
					regressed[rowID] = map[string]bool{}
				}
				regressed[rowID][key] = true
				if firstDetail == "" {
					firstDetail = fmt.Sprintf("明细行 %d 已确认字段 %s 原值「%s」在后续回读中变为状态 %s 值「%s」", rowID, key, expectedVal, currCell.State, currCell.Value)
				}
			}
		}
	}
	if len(regressed) == 0 {
		return nil, ""
	}
	return regressed, firstDetail
}

func (service *contractService) validateObservationLeaseTx(ctx context.Context, tx *sql.Tx, boundary LeaseBoundary) (*contractClaim, int64, error) {
	if boundary.OrderID == "" || boundary.LeaseToken == "" || boundary.LeaseGeneration <= 0 || boundary.ClaimRevision <= 0 {
		return nil, 0, Conflict("合同观察租约凭证不完整，请刷新后只读核对")
	}
	claim, err := readContractClaimTx(ctx, tx, boundary.OrderID)
	if err != nil {
		return nil, 0, err
	}
	if claim == nil {
		return nil, 0, Conflict("合同归属凭证缺失，请刷新后只读核对")
	}
	if claim.Stage == "conflict" || claim.Sticky {
		return nil, 0, claimConflictError(claim)
	}
	if reason, historyErr := claimConflictHistoryTx(ctx, tx, boundary.OrderID); historyErr != nil {
		return nil, 0, historyErr
	} else if reason != "" {
		return nil, 0, Conflict("该订单存在未解除的合同归属冲突，禁止继续写入或关联，请人工核对")
	}
	if claim.ProtocolVersion != claimProtocolV2 {
		return nil, 0, Conflict("历史合同恢复记录仅支持只读核对，禁止继续写入或自动关联")
	}
	if !claim.LeaseToken.Valid || claim.LeaseToken.String != boundary.LeaseToken ||
		claim.LeaseGeneration != boundary.LeaseGeneration || claim.Revision != boundary.ClaimRevision {
		return nil, 0, Conflict("合同归属凭证租约已失效，请刷新后只读核对")
	}
	nowMS, err := dbNowMS(ctx, tx)
	if err != nil {
		return nil, 0, err
	}
	if !claim.LeaseUntilMS.Valid || claim.LeaseUntilMS.Int64 <= nowMS {
		return nil, 0, Conflict("合同归属凭证租约已到期，请刷新后只读核对")
	}
	if boundary.Instance == "" || claim.Instance != boundary.Instance {
		return nil, 0, Conflict("合同归属凭证与当前智邦实例不一致，禁止继续写入或关联")
	}
	if serviceInstance := service.claimInstance(); serviceInstance != "" && claim.Instance != serviceInstance {
		return nil, 0, Conflict("合同归属凭证与当前智邦实例不一致，禁止继续写入或关联")
	}
	if boundary.ReturnRevision != claim.ReturnRevision ||
		boundary.MappingVersion == "" || claim.MappingVersion != boundary.MappingVersion ||
		boundary.SnapshotDigest == "" || claim.SnapshotDigest != boundary.SnapshotDigest ||
		boundary.PayloadDigest == "" || claim.PayloadDigest != boundary.PayloadDigest {
		return nil, 0, Conflict("合同归属凭证与冻结订单快照、报文或映射版本不一致，禁止继续写入或关联")
	}
	if boundary.AddRequestDigest != "" && claim.AddRequestDigest != "" && claim.AddRequestDigest != boundary.AddRequestDigest {
		return nil, 0, Conflict("合同新增请求摘要与已持久化记录不一致，禁止继续写入或关联")
	}
	var orderReturnRev int64
	if err = tx.QueryRowContext(ctx, "SELECT return_revision FROM orders WHERE id=? AND deleted_at IS NULL", boundary.OrderID).Scan(&orderReturnRev); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, 0, Fail(404, "订单不存在")
		}
		return nil, 0, err
	}
	if orderReturnRev != claim.ReturnRevision {
		return nil, 0, Conflict("订单修订版本已变化，合同归属凭证已失效，请人工核对")
	}
	sc, ok := contractStoreContextFrom(ctx)
	if !ok || boundary != boundaryFromClaim(claim, sc.User.Username) || claim.Stage == "rejected" {
		return nil, 0, storeInvalid()
	}
	if occupied, checkErr := contractNumberOccupiedTx(ctx, tx, claim.OrderID, claim.Instance, claim.ContractNumber); checkErr != nil {
		return nil, 0, checkErr
	} else if occupied {
		return nil, 0, storeInvalid()
	}
	if occupied, checkErr := contractOrdinalOccupiedTx(ctx, tx, claim.OrderID, claim.Instance, claim.CandidateOrd); checkErr != nil {
		return nil, 0, checkErr
	} else if occupied {
		return nil, 0, storeInvalid()
	}
	return claim, nowMS, nil
}

// BeginContractClaimFromIntent initializes or safely takes over a V2 contract
// claim strictly from FrozenIntent, persisting trusted_remote_customer_id and
// remote_customer_verified without ever guessing a remote customer ID from
// local orders.customer_id.
func (service *contractService) BeginContractClaimFromIntent(ctx context.Context, user Identity, intent FrozenIntent, revision *int64) (LeaseBoundary, error) {
	tx, err := service.app.DB.BeginTx(ctx, nil)
	if err != nil {
		return LeaseBoundary{}, err
	}
	defer tx.Rollback()
	boundary, err := service.beginClaimTx(ctx, tx, user, intent, revision)
	if err != nil {
		return LeaseBoundary{}, err
	}
	return boundary, tx.Commit()
}

func (service *contractService) beginClaimTx(ctx context.Context, tx *sql.Tx, user Identity, intent FrozenIntent, revision *int64) (LeaseBoundary, error) {
	if intent.OrderID == "" || intent.OrderNumber == "" || intent.Instance == "" ||
		intent.MappingVersion == "" || intent.SnapshotDigest == "" || intent.PayloadDigest == "" {
		return LeaseBoundary{}, Fail(500, "冻结意图缺少必要身份或摘要字段")
	}
	token := claimLeaseToken()
	order, err := ReadOrder(ctx, tx, intent.OrderID, user)
	if err != nil {
		return LeaseBoundary{}, err
	}
	if err = contractRevision(order, revision); err != nil {
		return LeaseBoundary{}, err
	}
	sc, ok := contractStoreContextFrom(ctx)
	if !ok || sc.User != user || intent.Instance != service.claimInstance() {
		return LeaseBoundary{}, storeInvalid()
	}
	if err = verifyStoreOrder(ctx, tx, intent, order); err != nil {
		return LeaseBoundary{}, err
	}
	if Int(order["return_revision"]) != intent.ReturnRevision {
		return LeaseBoundary{}, Conflict("订单修订版本与冻结意图不一致，请刷新后重试")
	}
	if order["zhibang_id"] != nil {
		return LeaseBoundary{}, Conflict("订单已关联智邦合同")
	}
	if order["zhibang_number"] != nil {
		return LeaseBoundary{}, Conflict("订单已有人工登记的合同号码")
	}
	nowMS, err := dbNowMS(ctx, tx)
	if err != nil {
		return LeaseBoundary{}, err
	}
	nowText := Timestamp()
	trustedRemoteCust := ""
	remoteCustVerified := int64(0)
	if intent.Customer.RemoteCustomerIDVerified && intent.Customer.TrustedRemoteCustomerID > 0 {
		trustedRemoteCust = strconv.FormatInt(intent.Customer.TrustedRemoteCustomerID, 10)
		remoteCustVerified = 1
	}
	existing, err := readContractClaimTx(ctx, tx, intent.OrderID)
	if err != nil {
		return LeaseBoundary{}, err
	}
	if existing != nil && (existing.Stage == "conflict" || existing.Sticky) {
		return LeaseBoundary{}, claimConflictError(existing)
	}
	if reason, historyErr := claimConflictHistoryTx(ctx, tx, intent.OrderID); historyErr != nil {
		return LeaseBoundary{}, historyErr
	} else if reason != "" {
		if existing != nil {
			if markErr := service.markClaimConflictAndCommit(ctx, tx, existing, reason, "存在未解除的合同归属冲突记录，请人工核对", user.Username); markErr != nil {
				return LeaseBoundary{}, markErr
			}
		}
		return LeaseBoundary{}, Conflict("该订单存在未解除的合同归属冲突，已禁止后续写入与关联，请人工核对")
	}
	root := &storeJournal{}
	if existing != nil && existing.Stage == "rejected" && existing.ConflictReason == "unsent" && existing.ReturnRevision < intent.ReturnRevision {
		root, err = replayStoreChain(ctx, tx, existing, true)
		if err != nil {
			return LeaseBoundary{}, err
		}
		if err = noUnsentTraces(ctx, tx, existing); err != nil {
			return LeaseBoundary{}, err
		}
		var returned bool
		if err = tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM order_events WHERE order_id=? AND action='returned')=?
			AND EXISTS(SELECT 1 FROM order_resubmissions WHERE order_id=? AND return_revision=?)`, intent.OrderID, intent.ReturnRevision, intent.OrderID, intent.ReturnRevision).Scan(&returned); err != nil || !returned {
			return LeaseBoundary{}, storeInvalid()
		}
		result, deleteErr := tx.ExecContext(ctx, `DELETE FROM contract_claims WHERE order_id=? AND revision=? AND return_revision=? AND stage='rejected' AND conflict_reason='unsent' AND lease_token IS NULL AND sticky=0`, existing.OrderID, existing.Revision, existing.ReturnRevision)
		if deleteErr != nil {
			return LeaseBoundary{}, deleteErr
		}
		if count, _ := result.RowsAffected(); count != 1 {
			return LeaseBoundary{}, storeInvalid()
		}
		existing = nil
	}
	if existing != nil {
		journal, replayErr := replayStore(ctx, tx, existing)
		if replayErr != nil {
			return LeaseBoundary{}, replayErr
		}
		if existing.Stage == "rejected" || journal.Last.Action == "attached" {
			return LeaseBoundary{}, storeInvalid()
		}
		if intent.Creation != nil && journal.Intent.Creation != nil && intent.EntryMode == ContractEntryDirectCreate {
			copyProof := *intent.Creation
			copyProof.CreateRequestID = journal.Intent.Creation.CreateRequestID
			intent.Creation = &copyProof
		}
		if storeHash(journal.Intent) != storeHash(intent) {
			return LeaseBoundary{}, storeInvalid()
		}
		if claimLeaseActive(existing, nowMS) {
			return LeaseBoundary{}, Conflict("合同正在核对或提交，请稍后刷新订单查看结果")
		}
		if journal.Pending != "" {
			return LeaseBoundary{}, Conflict("合同写入结果未知，请人工核对原合同，不要重复提交")
		}
		if existing.Stage == "checking" && journal.DirectOrigin != "" {
			if err = proveDirectUnsent(ctx, tx, existing, journal); err != nil {
				return LeaseBoundary{}, err
			}
			result, problem := tx.ExecContext(ctx, `UPDATE contract_claims SET lease_token=?,lease_until_ms=?,revision=revision+1,inflight_phase='',updated_at=? WHERE order_id=? AND instance=? AND return_revision=? AND revision=? AND lease_generation=1 AND lease_token=? AND lease_until_ms<=? AND sticky=0 AND stage='checking' AND send_attempt=0 AND inflight_phase=?`, token, nowMS+contractClaimLeaseDuration.Milliseconds(), nowText, intent.OrderID, intent.Instance, intent.ReturnRevision, existing.Revision, existing.LeaseToken.String, nowMS, existing.InflightPhase)
			if problem != nil {
				return LeaseBoundary{}, problem
			}
			if count, _ := result.RowsAffected(); count != 1 {
				return LeaseBoundary{}, storeInvalid()
			}
			next, problem := readContractClaimTx(ctx, tx, intent.OrderID)
			if problem != nil || next == nil {
				return LeaseBoundary{}, storeInvalid()
			}
			if problem = journal.append(ctx, tx, next, storeEvent{Action: "restart_unsent"}); problem != nil {
				return LeaseBoundary{}, problem
			}
			return boundaryFromClaim(next, user.Username), nil
		}
		if existing.InflightPhase != "" || journal.Begin != nil || journal.Read != nil {
			return LeaseBoundary{}, Conflict("合同或地址读取中断，缺少完整核对结果，请人工核对")
		}
		if journal.unsent() {
			return LeaseBoundary{}, Conflict("合同未发送，请先关闭未发送记录并退回订单")
		}
		nextGen := existing.LeaseGeneration + 1
		nextRev := existing.Revision + 1
		until := nowMS + contractClaimLeaseDuration.Milliseconds()
		res, updateErr := tx.ExecContext(ctx, `UPDATE contract_claims
			SET observation=?,inflight_phase='',final_evidence_digest='',lease_token=?,lease_generation=?,lease_until_ms=?,revision=?,updated_at=?
			WHERE order_id=? AND revision=? AND lease_generation=? AND lease_token=? AND lease_until_ms<=? AND sticky=0 AND stage<>'conflict'`,
			existing.Observation, token, nextGen, until, nextRev, nowText, intent.OrderID, existing.Revision, existing.LeaseGeneration, existing.LeaseToken.String, nowMS)
		if updateErr != nil {
			return LeaseBoundary{}, updateErr
		}
		if count, _ := res.RowsAffected(); count != 1 {
			return LeaseBoundary{}, Conflict("合同正在核对或提交，请稍后刷新订单查看结果")
		}
		updated, readErr := readContractClaimTx(ctx, tx, intent.OrderID)
		if readErr != nil {
			return LeaseBoundary{}, readErr
		}
		if err = journal.append(ctx, tx, updated, storeEvent{Action: "takeover"}); err != nil {
			return LeaseBoundary{}, err
		}
		return boundaryFromClaim(updated, user.Username), nil
	}
	legacy, err := claimHasLegacyTracesTx(ctx, tx, intent.OrderID, false, root.Last.Revision == 0)
	if err != nil {
		return LeaseBoundary{}, err
	}
	if legacy {
		return LeaseBoundary{}, Conflict("检测到无完整观察凭证的历史执行痕迹，已按只读安全策略阻止继续写入")
	}
	until := nowMS + contractClaimLeaseDuration.Milliseconds()
	_, err = tx.ExecContext(ctx, `INSERT INTO contract_claims(
		order_id,return_revision,instance,contract_number,customer_id,zhibang_customer_id,
		payload_digest,snapshot_digest,mapping_version,stage,send_attempt,detail_attempt,detail_status,
		protocol_version,add_evidence,observation,entry_mode,
		trusted_remote_customer_id,remote_customer_verified,add_request_digest,contract_list_json_text,
		last_observation_seq,last_observation_digest,
		operator,lease_token,lease_generation,lease_until_ms,revision,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		intent.OrderID, intent.ReturnRevision, intent.Instance, intent.OrderNumber, intent.Customer.LocalCustomerID, trustedRemoteCust,
		intent.PayloadDigest, intent.SnapshotDigest, intent.MappingVersion, "checking", 0, 0, "pending",
		claimProtocolV2, addEvidenceUnknown, obsUnread, string(intent.EntryMode),
		trustedRemoteCust, remoteCustVerified, intent.AddRequestDigest, boolInt(intent.ContractListJSONText),
		0, "",
		user.Username, token, 1, until, root.Last.Revision+1, nowText, nowText)
	if err != nil {
		return LeaseBoundary{}, err
	}
	created, err := readContractClaimTx(ctx, tx, intent.OrderID)
	if err != nil {
		return LeaseBoundary{}, err
	}
	started := storeEvent{Action: "claim_started", Intent: &intent, ReadVersion: 1, ApprovalVersion: approvalVersion}
	if intent.EntryMode == ContractEntryDirectCreate && ctx.Value(preparedDirectKey{}) != nil {
		var body string
		if err = tx.QueryRowContext(ctx, "SELECT request_body FROM orders WHERE id=?", intent.OrderID).Scan(&body); err != nil {
			return LeaseBoundary{}, err
		}
		started.DirectOrigin = directOrigin(intent, user.Username, body)
	}
	if err = root.append(ctx, tx, created, started); err != nil {
		return LeaseBoundary{}, err
	}
	return boundaryFromClaim(created, user.Username), nil
}

// LoadPriorObservation reconstructs a PriorObservation purely from persisted
// contract_claims, immutable contract_detail_plans, append-only
// contract_observations, and contract_write_ledger.
func (service *contractService) LoadPriorObservation(ctx context.Context, orderID string) (*PriorObservation, error) {
	tx, err := service.app.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	claim, err := readContractClaimTx(ctx, tx, orderID)
	if err != nil || claim == nil {
		return nil, err
	}
	journal, err := replayStore(ctx, tx, claim)
	if err != nil {
		return nil, err
	}
	obsRows, err := loadObservationsTx(ctx, tx, orderID)
	if err != nil {
		return nil, err
	}
	prior := &PriorObservation{
		HasFirstRead:      claim.Observation == obsPlanned && claim.PlanGeneration > 0,
		ObservationSeq:    claim.LastObservationSeq,
		ObservationDigest: journal.PureDigest,
		FirstReadRows:     map[int64]ObservedRow{},
		LatestRows:        map[int64]ObservedRow{},
		Deny:              writeDenyFromVeto(claim.AddVeto),
		LockedCells:       map[int64]map[string]string{},
		SentSubset:        map[int64]map[string]string{},
	}
	for _, item := range obsRows {
		prior.Stage = item.Stage
		if item.Stage == StageFirst && item.Evidence.Binding != nil {
			bindingCopy := *item.Evidence.Binding
			prior.Binding = &bindingCopy
			for _, row := range item.Evidence.Rows {
				prior.FirstReadRows[row.RowID] = row
			}
		}
		if item.TransportOutcome == TransportOutcomeOK {
			for _, row := range item.Evidence.Rows {
				prior.LatestRows[row.RowID] = row
				for key, cell := range row.CustomCells {
					if cell.State == FieldStateValid && strings.TrimSpace(cell.Value) != "" {
						if prior.LockedCells[row.RowID] == nil {
							prior.LockedCells[row.RowID] = map[string]string{}
						}
						prior.LockedCells[row.RowID][key] = cell.Value
					}
				}
			}
		}
		if len(item.Evidence.Blockers) > 0 {
			prior.PriorBlockers = append(prior.PriorBlockers, item.Evidence.Blockers...)
		}
	}
	var subsetRaw sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT effective_subset_json FROM contract_write_ledger WHERE order_id=? AND kind='detail_post' ORDER BY attempt DESC LIMIT 1`, orderID).Scan(&subsetRaw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if subsetRaw.Valid && subsetRaw.String != "" {
		_ = json.Unmarshal([]byte(subsetRaw.String), &prior.SentSubset)
	}
	return prior, nil
}

// BeginObservation atomically persists in-flight observation intent before any
// remote HTTP read. For StageFirst it transitions unread -> reading under
// candidate_ord binding and lease CAS so crashed or partial reads cannot be
// replayed as fresh unread attempts.
func (service *contractService) BeginObservation(ctx context.Context, req BeginObservationRequest) (BeginObservationReceipt, error) {
	if !validEvaluateStage(req.Stage) || req.Endpoint == "" {
		return BeginObservationReceipt{}, Fail(400, "无效的合同观察阶段或端点")
	}
	tx, err := service.app.DB.BeginTx(ctx, nil)
	if err != nil {
		return BeginObservationReceipt{}, err
	}
	defer tx.Rollback()
	claim, nowMS, err := service.validateObservationLeaseTx(ctx, tx, req.Boundary)
	if err != nil {
		return BeginObservationReceipt{}, err
	}
	if claim.InflightPhase != "" {
		return BeginObservationReceipt{}, Conflict("存在未结束的合同观察阶段，禁止覆盖并发起新读取，请人工核对")
	}
	journal, err := replayStore(ctx, tx, claim)
	if err != nil {
		return BeginObservationReceipt{}, err
	}
	if !storeDigestValid(req.RequestDigest) || !journal.stageAllowed(req.Stage) || (req.Stage == StageReceipt && (req.Endpoint != ContractEndpointAdd || req.RequestDigest != claim.AddRequestDigest)) || (req.Stage != StageReceipt && req.Endpoint != ContractEndpointDetail) {
		return BeginObservationReceipt{}, storeInvalid()
	}
	nextObs := claim.Observation
	candidateOrd := claim.CandidateOrd
	firstTransition := false
	switch req.Stage {
	case StageReceipt:
		if claim.Observation != obsUnread {
			return BeginObservationReceipt{}, Conflict("仅未首读的合同凭证允许记录新增回执观察")
		}
	case StageFirst:
		if claim.Observation != obsUnread || claim.PlanGeneration != 0 {
			return BeginObservationReceipt{}, Conflict("合同已完成或已进入首读观察，禁止重复首读建立计划")
		}
		ord := req.Boundary.CandidateOrd
		if ord <= 0 {
			ord = req.Boundary.RemoteOrd
		}
		if ord <= 0 {
			ord = parsePositiveOrd(claim.CandidateOrd)
		}
		if ord <= 0 {
			ord = parsePositiveOrd(claim.ConfirmedOrd)
		}
		if ord <= 0 {
			return BeginObservationReceipt{}, Conflict("首读详情前必须绑定明确的候选合同序号")
		}
		ordText := formatPositiveOrd(ord)
		if candidateOrd != "" && candidateOrd != ordText {
			return BeginObservationReceipt{}, Conflict("首读候选合同序号与已绑定序号不一致，禁止继续核对")
		}
		occupied, occErr := contractOrdinalOccupiedTx(ctx, tx, claim.OrderID, claim.Instance, ordText)
		if occErr != nil {
			return BeginObservationReceipt{}, occErr
		}
		if occupied {
			return BeginObservationReceipt{}, Conflict("候选智邦合同已被其他订单占用或存在冲突")
		}
		candidateOrd = ordText
		nextObs = obsReading
		firstTransition = true
	default:
		if claim.Observation != obsPlanned || claim.PlanGeneration <= 0 || claim.PlanDigest == "" || claim.PlanCount <= 0 {
			return BeginObservationReceipt{}, Conflict("缺少已持久化的不可变首读计划，禁止进入后续观察阶段")
		}
	}
	obsID := claimLeaseToken()
	nextSeq := claim.LastObservationSeq + 1
	nextRev := claim.Revision + 1
	until := nowMS + contractClaimLeaseDuration.Milliseconds()
	nowText := Timestamp()
	res, err := tx.ExecContext(ctx, `UPDATE contract_claims
		SET observation=?,candidate_ord=?,observation_id=?,inflight_phase=?,final_evidence_digest='',lease_until_ms=?,revision=?,updated_at=?
		WHERE order_id=? AND revision=? AND lease_token=? AND lease_generation=? AND lease_until_ms>? AND sticky=0 AND stage<>'conflict' AND inflight_phase=''`,
		nextObs, candidateOrd, obsID, string(req.Stage), until, nextRev, nowText,
		claim.OrderID, claim.Revision, req.Boundary.LeaseToken, req.Boundary.LeaseGeneration, nowMS)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return BeginObservationReceipt{}, Conflict("候选智邦合同已被其他订单占用")
		}
		return BeginObservationReceipt{}, err
	}
	if count, _ := res.RowsAffected(); count != 1 {
		return BeginObservationReceipt{}, Conflict("合同观察租约已变化或失效，请刷新后只读核对")
	}
	updated, err := readContractClaimTx(ctx, tx, claim.OrderID)
	if err != nil {
		return BeginObservationReceipt{}, err
	}
	req.Boundary.LeaseToken = ""
	if err = journal.append(ctx, tx, updated, storeEvent{Action: "begin", Begin: &req}); err != nil {
		return BeginObservationReceipt{}, err
	}
	if err = tx.Commit(); err != nil {
		return BeginObservationReceipt{}, err
	}
	return BeginObservationReceipt{
		Boundary:            boundaryFromClaim(updated, req.Boundary.Actor),
		ObservationID:       obsID,
		ObservationSeq:      nextSeq,
		FirstReadTransition: firstTransition,
	}, nil
}

// CommitObservation atomically commits structured observation evidence into
// append-only contract_observations, inserts immutable first-read rows into
// contract_detail_plans (INSERT only, never UPDATE), monotonically accumulates
// Deny/add_veto_json, and permanently freezes conflicts (including regressions
// where a previously confirmed cell is later cleared or altered).
func (service *contractService) CommitObservation(ctx context.Context, req CommitObservationRequest) (CommitObservationReceipt, error) {
	if req.ObservationID == "" || req.ObservationSeq <= 0 || !validEvaluateStage(req.Observation.Stage) {
		return CommitObservationReceipt{}, Fail(400, "无效的合同观察提交参数")
	}
	if req.AddEvidence != "" && !validAddEvidence(req.AddEvidence) {
		return CommitObservationReceipt{}, Fail(400, "无效的合同新增证据状态")
	}
	tx, err := service.app.DB.BeginTx(ctx, nil)
	if err != nil {
		return CommitObservationReceipt{}, err
	}
	defer tx.Rollback()
	claim, nowMS, err := service.validateObservationLeaseTx(ctx, tx, req.Boundary)
	if err != nil {
		return CommitObservationReceipt{}, err
	}
	if claim.ObservationID != req.ObservationID || claim.InflightPhase != string(req.Observation.Stage) {
		return CommitObservationReceipt{}, Conflict("提交的观察凭证与当前在途观察阶段不匹配")
	}
	if req.ObservationSeq != claim.LastObservationSeq+1 {
		return CommitObservationReceipt{}, Conflict("观察序号与账本连续序号不一致")
	}
	journal, err := replayStore(ctx, tx, claim)
	if err != nil {
		return CommitObservationReceipt{}, err
	}
	sc, _ := contractStoreContextFrom(ctx)
	if journal.Begin == nil || req.Observation.Endpoint != journal.Begin.Endpoint || req.Observation.RequestDigest != journal.Begin.RequestDigest || req.Observation.PrevDigest != journal.PureDigest || !storeDigestValid(req.Observation.Digest) {
		return CommitObservationReceipt{}, storeInvalid()
	}
	if err = sc.VerifyObservationTransition(journal.Intent, journal.Chain, &req.Observation); err != nil {
		return CommitObservationReceipt{}, err
	}
	if req.Observation.Stage == StageReceipt {
		result := journal.Results[WriteKindAdd]
		ord := resolvedOrd(req.Observation)
		ordValid := req.Observation.Identity.RemoteOrdState == FieldStateValid
		if journal.Intent.CrossCheck {
			ordValid = req.Observation.Identity.LookupProof.valid(journal.Intent)
		}
		bound := journal.Intent.Creation == nil || req.Observation.Identity.CreationBinding == creationBinding(journal.Intent, req.Observation)
		if !bound || req.Observation.RawDigest != result.ResponseDigest || req.Observation.HTTP != result.HTTPStatus || req.Observation.TransportOutcome != result.TransportOutcome || ord <= 0 || !ordValid || len(req.Observation.Blockers) > 0 || req.CandidateOrd != 0 && req.CandidateOrd != ord || req.RemoteOrd != 0 && req.RemoteOrd != ord {
			req.FreezeConflict = true
			if req.AddEvidence != addEvidenceCode200Unbound || ord != 0 || result.HTTPStatus != 200 || req.Observation.RawDigest != result.ResponseDigest || result.TransportOutcome != TransportOutcomeOK {
				req.AddEvidence = addEvidenceUnknown
			}
		} else {
			req.CandidateOrd, req.RemoteOrd, req.AddEvidence = ord, ord, addEvidenceAcknowledged
		}
	} else if claim.AddEvidence != addEvidenceAcknowledged || req.AddEvidence != "" && req.AddEvidence != claim.AddEvidence || req.RemoteOrd > 0 && req.RemoteOrd != parsePositiveOrd(claim.CandidateOrd) || req.Observation.Identity.RemoteOrd > 0 && req.Observation.Identity.RemoteOrd != parsePositiveOrd(claim.CandidateOrd) {
		req.FreezeConflict = true
		req.AddEvidence = claim.AddEvidence
	}
	priorObs, err := loadObservationsTx(ctx, tx, claim.OrderID)
	if err != nil {
		return CommitObservationReceipt{}, err
	}
	if int64(len(priorObs)) != claim.LastObservationSeq {
		return CommitObservationReceipt{}, Conflict("观察账本记录数量与声明序号不一致")
	}
	if claim.LastObservationSeq > 0 && priorObs[len(priorObs)-1].Digest != claim.LastObservationDigest {
		return CommitObservationReceipt{}, Conflict("观察账本前序摘要链不一致")
	}
	nextAddEvidence := claim.AddEvidence
	if req.AddEvidence != "" && req.AddEvidence != claim.AddEvidence {
		if claim.AddEvidence == addEvidenceAcknowledged && req.AddEvidence != addEvidenceAcknowledged {
			return CommitObservationReceipt{}, Conflict("已确认的合同新增回执不允许降级")
		}
		if claim.AddEvidence == addEvidenceRejected && req.AddEvidence != addEvidenceRejected {
			return CommitObservationReceipt{}, Conflict("已拒绝的合同新增记录不允许升级为有效归属")
		}
		nextAddEvidence = req.AddEvidence
	}
	mergedVeto := mergeWriteDenyIntoVeto(claim.AddVeto, req.Observation.Deny)
	frozen := req.FreezeConflict || req.Observation.Delta.HasConflicts
	if message, fatal := journal.checkApproval(req.Observation, claim); fatal {
		frozen = true
		req.ConflictReason, req.ConflictDetail = "approval_or_content_conflict", message
	}
	if req.Observation.TransportOutcome == TransportOutcomeOK {
		obs := req.Observation
		if obs.HTTP != 200 || !storeDigestValid(obs.RawDigest) || obs.Identity.CompanyID > 0 && obs.Identity.CompanyID != journal.Intent.Customer.TrustedRemoteCustomerID {
			frozen = true
		}
		if obs.Stage != StageReceipt {
			binding := obs.Binding
			if binding == nil || binding.Attempt != journal.Intent.Attempt || binding.ProtocolVersion != claim.ProtocolVersion || binding.MappingVersion != claim.MappingVersion || binding.RemoteOrd != parsePositiveOrd(claim.CandidateOrd) || !validObservationBinding(binding, obs.Rows) {
				frozen = true
			}
			for _, row := range obs.Rows {
				if row.ParentOrd != 0 && row.ParentOrd != parsePositiveOrd(claim.CandidateOrd) {
					frozen = true
				}
				if journal.Intent.DetailProductOrd {
					index := row.SnapshotIndex
					if index < 0 || index >= len(journal.Intent.Lines) || row.RemoteProductID <= 0 || row.RemoteProductID != journal.Intent.Lines[index].ProductID {
						frozen = true
					}
				}
				if claim.DetailAttempt > 0 {
					for key, target := range Obj(claim.EffectiveSend[formatPositiveOrd(row.RowID)]) {
						cell := row.CustomCells[key]
						if (cell.State != FieldStateValid && cell.State != FieldStateZero) || !detailValueEqual(journal.Intent.FieldTable, key, cell.Value, Str(target)) {
							frozen = true
						}
					}
				}
			}
		}
	}
	conflictReason := strings.TrimSpace(req.ConflictReason)
	conflictDetail := strings.TrimSpace(req.ConflictDetail)
	for _, blocker := range req.Observation.Blockers {
		if blocker.FatalFreeze {
			frozen = true
			if conflictReason == "" {
				conflictReason = blocker.Code
			}
			if conflictDetail == "" {
				conflictDetail = blocker.Message
			}
		}
	}
	if regressed, regDetail := detectConfirmedCellRegression(journal.Intent.FieldTable, priorObs, req.Observation); len(regressed) > 0 {
		mergedVeto = MergeForbiddenWriteVeto(mergedVeto, regressed)
		frozen = true
		if conflictReason == "" {
			conflictReason = "confirmed_cell_regressed"
		}
		if conflictDetail == "" {
			conflictDetail = regDetail
		}
	}
	ord := req.RemoteOrd
	if ord <= 0 {
		ord = req.Observation.Identity.RemoteOrd
	}
	if ord <= 0 {
		ord = req.CandidateOrd
	}
	remoteOrdText := formatPositiveOrd(ord)
	if remoteOrdText == "" {
		remoteOrdText = claim.ConfirmedOrd
	}
	if remoteOrdText == "" {
		remoteOrdText = claim.CandidateOrd
	}
	candidateOrd := claim.CandidateOrd
	if req.CandidateOrd > 0 {
		candText := formatPositiveOrd(req.CandidateOrd)
		if candidateOrd != "" && candidateOrd != candText {
			frozen = true
			if conflictReason == "" {
				conflictReason = "candidate_ord_mismatch"
			}
			if conflictDetail == "" {
				conflictDetail = "候选合同序号与已绑定序号不一致"
			}
		} else {
			candidateOrd = candText
		}
	}
	nextObsState := claim.Observation
	nextStage := claim.Stage
	nextConfirmedOrd := claim.ConfirmedOrd
	nextObservedOrd := claim.ObservedOrd
	if remoteOrdText != "" {
		nextObservedOrd = remoteOrdText
	}
	nextPlanGen := claim.PlanGeneration
	nextPlanRev := claim.DetailPlanRev
	nextPlanDigest := claim.PlanDigest
	nextPlanCount := claim.PlanCount
	nextFinalDigest := ""
	bindingDigest := ""
	if req.Observation.Binding != nil {
		bindingDigest = req.Observation.Binding.Digest
	}
	nowText := Timestamp()
	switch req.Observation.Stage {
	case StageFirst:
		if claim.Observation != obsReading || claim.PlanGeneration != 0 {
			return CommitObservationReceipt{}, Conflict("首读观察提交状态不合法，禁止重复写入不可变计划")
		}
		if !frozen && req.Observation.TransportOutcome == TransportOutcomeOK && len(req.Observation.Blockers) == 0 && validObservationBinding(req.Observation.Binding, req.Observation.Rows) && parsePositiveOrd(remoteOrdText) > 0 {
			occupied, occErr := contractOrdinalOccupiedTx(ctx, tx, claim.OrderID, claim.Instance, remoteOrdText)
			if occErr != nil {
				return CommitObservationReceipt{}, occErr
			}
			if !occupied {
				occupied, occErr = contractNumberOccupiedTx(ctx, tx, claim.OrderID, claim.Instance, claim.ContractNumber)
				if occErr != nil {
					return CommitObservationReceipt{}, occErr
				}
			}
			if occupied {
				frozen = true
				conflictReason = "contract_collision"
				conflictDetail = "智邦合同序号或编号已被其他订单占用"
			} else {
				planGen := int64(1)
				denyMerged := writeDenyFromVeto(mergedVeto)
				insertedRows := make([]immutablePlanRow, 0, len(req.Observation.Rows))
				for _, row := range req.Observation.Rows {
					if row.SnapshotIndex < 0 || row.SnapshotIndex >= len(journal.Intent.Lines) || len(req.Observation.Rows) != len(journal.Intent.Lines) {
						return CommitObservationReceipt{}, storeInvalid()
					}
					nativeJSON := canonicalMarshalString(Object{
						"code":                row.Code,
						"name":                row.Name,
						"model":               row.Model,
						"warehouse":           row.Warehouse,
						"storage_location":    row.StorageLocation,
						"outbound_method":     row.OutboundMethod,
						"unit_mode":           row.UnitMode,
						"unit_name":           row.UnitName,
						"unit_id":             row.UnitID,
						"quantity_hundredths": row.QuantityHundredths,
						"price_cents":         row.PriceCents,
						"discount_cents":      row.DiscountCents,
						"tax_rate":            row.TaxRate,
						"is_tax":              row.IsTax,
						"invoice_type":        row.InvoiceType,
						"intro":               row.Intro,
						"auxiliary_unit":      row.AuxiliaryUnit,
						"auxiliary_quantity":  row.AuxiliaryQuantity,
						"points":              row.Points,
						"is_gift":             row.IsGift,
						"amounts":             row.Amounts,
					})
					presenceObj := Object{"native": row.NativePresence}
					cellStates := map[string]string{}
					for key, cell := range row.CustomCells {
						cellStates[key] = string(cell.State)
					}
					presenceObj["custom"] = cellStates
					presenceJSON := canonicalMarshalString(presenceObj)
					targetJSON := canonicalMarshalString(Object{
						"binding_digest": bindingDigest,
						"snapshot_index": row.SnapshotIndex,
						"row_id":         row.RowID,
						"custom_cells":   row.CustomCells,
						"targets":        journal.Intent.Lines[row.SnapshotIndex].TargetFields,
						"intent":         storeHash(journal.Intent),
						"receipt":        storeHash(journal.Chain[0]),
					})
					rowDeny := map[string]bool{}
					for key, blocked := range denyMerged.GlobalKeys {
						if blocked {
							rowDeny[key] = true
						}
					}
					for key, blocked := range denyMerged.ByRowID[row.RowID] {
						if blocked {
							rowDeny[key] = true
						}
					}
					initialAllow := map[string]bool{}
					if !denyMerged.BlockAllWrites {
						for key, allowed := range row.AllowMask {
							if allowed && key != "" && !rowDeny[key] && fillableFreightCell(row, key) && journal.Intent.Lines[row.SnapshotIndex].TargetFields[key] != "" {
								initialAllow[key] = true
							}
						}
					}
					allowJSON := canonicalMarshalString(initialAllow)
					denyJSON := canonicalMarshalString(rowDeny)
					rowDigest := computeImmutableRowDigest(claim.OrderID, planGen, row.SnapshotIndex, row.RowID, nativeJSON, presenceJSON, targetJSON, allowJSON, denyJSON)
					if _, err = tx.ExecContext(ctx, `INSERT INTO contract_detail_plans(
						order_id,plan_generation,snapshot_index,row_id,native_json,presence_json,target_json,initial_allow_json,deny_json,row_digest,created_at)
						VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
						claim.OrderID, planGen, row.SnapshotIndex, row.RowID, nativeJSON, presenceJSON, targetJSON, allowJSON, denyJSON, rowDigest, nowText); err != nil {
						return CommitObservationReceipt{}, err
					}
					insertedRows = append(insertedRows, immutablePlanRow{
						OrderID: claim.OrderID, PlanGeneration: planGen, SnapshotIndex: row.SnapshotIndex, RowID: row.RowID,
						NativeJSON: nativeJSON, PresenceJSON: presenceJSON, TargetJSON: targetJSON,
						InitialAllow: initialAllow, InitialRawJSON: allowJSON,
						Deny: rowDeny, DenyRawJSON: denyJSON, RowDigest: rowDigest, CreatedAt: nowText,
					})
				}
				nextPlanGen = planGen
				nextPlanRev = planGen
				nextPlanCount = int64(len(insertedRows))
				nextPlanDigest = computeImmutablePlanDigest(bindingDigest, insertedRows)
				nextObsState = obsPlanned
				if nextAddEvidence == addEvidenceAcknowledged {
					nextStage = "confirmed"
					nextConfirmedOrd = remoteOrdText
				} else {
					nextStage = "possibly_sent"
				}
			}
		} else if !frozen {
			nextObsState = obsObservedUnknown
		}
	case StagePrePatch, StagePostPatch, StagePreAddress, StageFinal:
		if claim.Observation != obsPlanned || claim.PlanGeneration <= 0 {
			return CommitObservationReceipt{}, Conflict("缺少不可变首读计划，禁止提交后续阶段观察")
		}
		planRows, planErr := loadImmutablePlanTx(ctx, tx, claim.OrderID, claim.PlanGeneration)
		if planErr != nil {
			return CommitObservationReceipt{}, planErr
		}
		if int64(len(planRows)) != claim.PlanCount {
			frozen = true
			conflictReason = "plan_count_mismatch"
			conflictDetail = "不可变首读计划行数与声明不一致"
		} else if req.Observation.TransportOutcome == TransportOutcomeOK && req.Observation.Binding == nil {
			frozen = true
			conflictReason = "binding_missing"
		} else if req.Observation.TransportOutcome == TransportOutcomeOK && req.Observation.Binding != nil {
			if !validObservationBinding(req.Observation.Binding, req.Observation.Rows) {
				frozen = true
				conflictReason = "binding_mismatch"
				conflictDetail = "后续观察行绑定不完整或违反双射约束"
			} else {
				recomputed := computeImmutablePlanDigest(req.Observation.Binding.Digest, planRows)
				if recomputed != claim.PlanDigest {
					frozen = true
					conflictReason = "binding_mismatch"
					conflictDetail = "后续观察绑定摘要与不可变首读计划不一致"
				}
				for _, planRow := range planRows {
					if req.Observation.Binding.IndexToRowID[planRow.SnapshotIndex] != planRow.RowID ||
						req.Observation.Binding.RowIDToIndex[planRow.RowID] != planRow.SnapshotIndex {
						frozen = true
						conflictReason = "binding_mismatch"
						conflictDetail = "后续观察行绑定与不可变首读计划行号映射不一致"
						break
					}
				}
			}
		}
	}
	evidence := persistedObservationEvidence{
		Stage:            req.Observation.Stage,
		Endpoint:         req.Observation.Endpoint,
		TransportOutcome: req.Observation.TransportOutcome,
		HTTP:             req.Observation.HTTP,
		Identity:         req.Observation.Identity,
		Rows:             req.Observation.Rows,
		Deny:             req.Observation.Deny,
		Warnings:         req.Observation.Warnings,
		Blockers:         req.Observation.Blockers,
		Binding:          req.Observation.Binding,
		Delta:            req.Observation.Delta,
		CanWriteDetail:   req.Observation.CanWriteDetail,
		CanAttach:        req.Observation.CanAttach,
	}
	evidenceJSON := canonicalMarshalString(evidence)
	obsDigest := computeObservationDigest(
		claim.OrderID, req.ObservationSeq, req.ObservationID, req.Observation.Stage, req.Boundary.Attempt,
		remoteOrdText, req.Observation.RequestDigest, req.Observation.RawDigest, req.Observation.TransportOutcome,
		req.Observation.HTTP, bindingDigest, evidenceJSON, claim.LastObservationDigest,
	)
	if _, err = tx.ExecContext(ctx, `INSERT INTO contract_observations(
		order_id,observation_seq,observation_id,stage,attempt,remote_ord,request_digest,raw_digest,
		transport_outcome,http_status,evidence_json,binding_digest,prev_digest,digest,actor,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		claim.OrderID, req.ObservationSeq, req.ObservationID, string(req.Observation.Stage), req.Boundary.Attempt,
		remoteOrdText, req.Observation.RequestDigest, req.Observation.RawDigest,
		string(req.Observation.TransportOutcome), req.Observation.HTTP, evidenceJSON, bindingDigest,
		claim.LastObservationDigest, obsDigest, req.Boundary.Actor, nowText); err != nil {
		return CommitObservationReceipt{}, err
	}
	stickyVal := int64(0)
	nextConflictReason := claim.ConflictReason
	nextConflictDetail := claim.ConflictDetail
	if frozen {
		nextStage = "conflict"
		stickyVal = 1
		if conflictReason == "" {
			conflictReason = "observation_conflict"
		}
		if conflictDetail == "" {
			conflictDetail = "合同观察检测到冲突，已永久冻结后续写入与关联"
		}
		nextConflictReason = conflictReason
		nextConflictDetail = conflictDetail
		nextFinalDigest = ""
	} else if req.Observation.Stage == StageFinal && req.Observation.TransportOutcome == TransportOutcomeOK &&
		req.Observation.CanAttach && len(req.Observation.Blockers) == 0 && !req.Observation.Delta.HasConflicts {
		nextFinalDigest = storeHash([]string{journal.Last.Digest, obsDigest})
	}
	var vetoParam any
	if len(mergedVeto) > 0 {
		vetoParam = jsonText(mergedVeto)
	}
	nextRev := claim.Revision + 1
	until := nowMS + contractClaimLeaseDuration.Milliseconds()
	res, err := tx.ExecContext(ctx, `UPDATE contract_claims
		SET stage=?,add_evidence=?,observation=?,candidate_ord=?,confirmed_ord=?,observed_ord=?,
		    plan_generation=?,detail_plan_revision=?,plan_digest=?,plan_count=?,
		    inflight_phase='',add_veto_json=?,final_evidence_digest=?,
		    last_observation_seq=?,last_observation_digest=?,
		    conflict_reason=?,conflict_detail=?,sticky=?,
		    lease_until_ms=?,revision=?,updated_at=?
		WHERE order_id=? AND revision=? AND lease_token=? AND lease_generation=? AND lease_until_ms>? AND sticky=0 AND stage<>'conflict'`,
		nextStage, nextAddEvidence, nextObsState, candidateOrd, nextConfirmedOrd, nextObservedOrd,
		nextPlanGen, nextPlanRev, nextPlanDigest, nextPlanCount,
		vetoParam, nextFinalDigest,
		req.ObservationSeq, obsDigest,
		nextConflictReason, nextConflictDetail, stickyVal,
		until, nextRev, nowText,
		claim.OrderID, claim.Revision, req.Boundary.LeaseToken, req.Boundary.LeaseGeneration, nowMS)
	if err != nil {
		return CommitObservationReceipt{}, err
	}
	if count, _ := res.RowsAffected(); count != 1 {
		return CommitObservationReceipt{}, Conflict("合同观察租约已失效或状态已变更")
	}
	updated, err := readContractClaimTx(ctx, tx, claim.OrderID)
	if err != nil {
		return CommitObservationReceipt{}, err
	}
	if err = journal.append(ctx, tx, updated, storeEvent{Action: "commit", Observation: &req.Observation}); err != nil {
		return CommitObservationReceipt{}, err
	}
	if err = tx.Commit(); err != nil {
		return CommitObservationReceipt{}, err
	}
	return CommitObservationReceipt{
		Boundary:          boundaryFromClaim(updated, req.Boundary.Actor),
		ObservationSeq:    req.ObservationSeq,
		ObservationDigest: obsDigest,
		PlanGeneration:    updated.PlanGeneration,
		PlanDigest:        updated.PlanDigest,
		Frozen:            frozen,
	}, nil
}

// ConsumeWrite atomically consumes one-shot write authority (add, detail_post,
// or shipping_put) under fail-closed exclusive/conditional checks, immutable
// first-read allow-set & monotonic Deny checks, and append-only digest-chained
// contract_write_ledger persistence.
func (service *contractService) ConsumeWrite(ctx context.Context, req ConsumeWriteRequest) (ConsumeWriteReceipt, error) {
	if !validWriteKind(req.Kind) || strings.TrimSpace(req.RequestDigest) == "" {
		return ConsumeWriteReceipt{}, Fail(400, "无效的合同写入授权参数")
	}
	tx, err := service.app.DB.BeginTx(ctx, nil)
	if err != nil {
		return ConsumeWriteReceipt{}, err
	}
	defer tx.Rollback()
	claim, nowMS, err := service.validateObservationLeaseTx(ctx, tx, req.Boundary)
	if err != nil {
		return ConsumeWriteReceipt{}, err
	}
	if claim.InflightPhase != "" {
		return ConsumeWriteReceipt{}, Conflict("存在未结束的观察阶段，禁止消费写入授权")
	}
	journal, err := replayStore(ctx, tx, claim)
	if err != nil {
		return ConsumeWriteReceipt{}, err
	}
	if err = journal.authorize(ctx, claim, req); err != nil {
		return ConsumeWriteReceipt{}, err
	}
	var priorCount int64
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM contract_write_ledger WHERE order_id=? AND kind=?`, claim.OrderID, string(req.Kind)).Scan(&priorCount); err != nil {
		return ConsumeWriteReceipt{}, err
	}
	if priorCount > 0 {
		return ConsumeWriteReceipt{}, Conflict("该类写入的一次性授权已消耗，禁止重复发送，请人工核对")
	}
	prevLedgerDigest := journal.LastWrite
	attempt := int64(1)
	subsetJSON := "{}"
	planGen := int64(0)
	obsSeq := req.ObservationSeq
	nextSendAttempt := claim.SendAttempt
	nextDetailAttempt := claim.DetailAttempt
	nextStage := claim.Stage
	nextDetailStatus := claim.DetailStatus
	nextAddReqDigest := claim.AddRequestDigest
	var effectiveSendParam any
	if len(claim.EffectiveSend) > 0 {
		effectiveSendParam = jsonText(claim.EffectiveSend)
	}
	switch req.Kind {
	case WriteKindAdd:
		if claim.SendAttempt != 0 || claim.Observation != obsUnread || claim.AddEvidence != addEvidenceUnknown {
			return ConsumeWriteReceipt{}, Conflict("该订单已存在新增尝试或观察记录，禁止再次消费新增授权")
		}
		if claim.Stage != "checking" {
			return ConsumeWriteReceipt{}, Conflict("当前合同凭证阶段不允许消费新增授权")
		}
		nextSendAttempt = 1
		nextStage = "possibly_sent"
		nextAddReqDigest = req.RequestDigest
		obsSeq = claim.LastObservationSeq
	case WriteKindDetailPost:
		if claim.AddEvidence != addEvidenceAcknowledged || claim.Observation != obsPlanned || claim.DetailAttempt != 0 {
			return ConsumeWriteReceipt{}, Conflict("仅已确认归属且未发送过明细补写的已计划订单允许消费一次明细补写授权")
		}
		if claim.PlanGeneration <= 0 || claim.PlanDigest == "" || req.PlanGeneration != claim.PlanGeneration || req.PlanDigest != claim.PlanDigest {
			return ConsumeWriteReceipt{}, Conflict("明细补写请求与不可变首读计划版本或摘要不一致")
		}
		if req.ObservationSeq <= 0 || req.ObservationSeq != claim.LastObservationSeq {
			return ConsumeWriteReceipt{}, Conflict("明细补写必须绑定最新一次已提交的观察序号")
		}
		if len(req.EffectiveSubset) == 0 {
			return ConsumeWriteReceipt{}, Conflict("空的明细补写集合应直接跳过，禁止消耗发送授权")
		}
		obsRows, obsErr := loadObservationsTx(ctx, tx, claim.OrderID)
		if obsErr != nil {
			return ConsumeWriteReceipt{}, obsErr
		}
		if len(obsRows) == 0 || obsRows[len(obsRows)-1].ObservationSeq != req.ObservationSeq {
			return ConsumeWriteReceipt{}, Conflict("缺少对应的发送前完整观察记录")
		}
		latest := obsRows[len(obsRows)-1]
		if latest.TransportOutcome != TransportOutcomeOK || !latest.Evidence.CanWriteDetail || len(latest.Evidence.Blockers) > 0 || latest.Evidence.Delta.HasConflicts {
			return ConsumeWriteReceipt{}, Conflict("最近一次观察存在阻断或冲突，禁止消费明细补写授权")
		}
		planRows, planErr := loadImmutablePlanTx(ctx, tx, claim.OrderID, claim.PlanGeneration)
		if planErr != nil {
			return ConsumeWriteReceipt{}, planErr
		}
		if int64(len(planRows)) != claim.PlanCount {
			return ConsumeWriteReceipt{}, Conflict("不可变首读计划不完整，禁止消费明细补写授权")
		}
		firstBinding := ""
		for _, item := range obsRows {
			if item.Stage == StageFirst && item.BindingDigest != "" {
				firstBinding = item.BindingDigest
				break
			}
		}
		if firstBinding == "" || computeImmutablePlanDigest(firstBinding, planRows) != claim.PlanDigest {
			return ConsumeWriteReceipt{}, Conflict("不可变首读计划摘要校验失败，禁止消费明细补写授权")
		}
		deny := writeDenyFromVeto(claim.AddVeto)
		if deny.BlockAllWrites {
			return ConsumeWriteReceipt{}, Conflict("该订单存在全局禁写约束，禁止消费明细补写授权")
		}
		planByRowID := make(map[int64]immutablePlanRow, len(planRows))
		for _, row := range planRows {
			planByRowID[row.RowID] = row
		}
		normalized := make(map[string]map[string]string, len(req.EffectiveSubset))
		for rowID, fields := range req.EffectiveSubset {
			planRow, ok := planByRowID[rowID]
			if !ok || len(fields) == 0 {
				return ConsumeWriteReceipt{}, Conflict("明细补写请求包含未知明细行或空字段集，禁止发送")
			}
			rowKey := strconv.FormatInt(rowID, 10)
			normalized[rowKey] = make(map[string]string, len(fields))
			for key, value := range fields {
				if key == "" || !planRow.InitialAllow[key] || planRow.Deny[key] || deny.GlobalKeys[key] || deny.ByRowID[rowID][key] {
					return ConsumeWriteReceipt{}, Conflict("明细补写字段超出首读不可变授权集或命中单调禁写约束，已阻止发送")
				}
				normalized[rowKey][key] = value
			}
		}
		subsetJSON = canonicalMarshalString(normalized)
		planGen = claim.PlanGeneration
		nextDetailAttempt = 1
		nextDetailStatus = "possibly_sent"
		effectiveSendParam = subsetJSON
	case WriteKindShippingPut:
		if claim.AddEvidence != addEvidenceAcknowledged || claim.Observation != obsPlanned {
			return ConsumeWriteReceipt{}, Conflict("仅已确认归属且完成首读计划的订单允许消费收货地址写入授权")
		}
		if req.ShippingTarget == nil || !req.ShippingTarget.Selected || strings.TrimSpace(req.ShippingTarget.AddressID) == "" {
			return ConsumeWriteReceipt{}, Conflict("缺少有效的收货地址目标，禁止消费设址写入授权")
		}
		if req.ObservationSeq <= 0 || req.ObservationSeq != claim.LastObservationSeq {
			return ConsumeWriteReceipt{}, Conflict("收货地址写入必须绑定最新一次已提交的观察序号")
		}
		obsRows, obsErr := loadObservationsTx(ctx, tx, claim.OrderID)
		if obsErr != nil {
			return ConsumeWriteReceipt{}, obsErr
		}
		if len(obsRows) == 0 || obsRows[len(obsRows)-1].ObservationSeq != req.ObservationSeq {
			return ConsumeWriteReceipt{}, Conflict("缺少对应的设址前完整观察记录")
		}
		latest := obsRows[len(obsRows)-1]
		if latest.TransportOutcome != TransportOutcomeOK || len(latest.Evidence.Blockers) > 0 || latest.Evidence.Delta.HasConflicts {
			return ConsumeWriteReceipt{}, Conflict("最近一次合同观察存在阻断或冲突，禁止消费收货地址写入授权")
		}
		progressRow, shipErr := readShippingProgressTx(ctx, tx, claim.OrderID)
		if shipErr != nil {
			return ConsumeWriteReceipt{}, shipErr
		}
		if progressRow != nil {
			if progressRow.Sticky || progressRow.Status == "conflict" {
				return ConsumeWriteReceipt{}, Conflict("收货地址进度已冻结冲突，禁止消费设址写入授权")
			}
			if progressRow.Attempt > 0 {
				return ConsumeWriteReceipt{}, Conflict("该订单已尝试过收货地址写入，禁止再次写入")
			}
		}
		subsetJSON = canonicalMarshalString(req.ShippingTarget)
		planGen = claim.PlanGeneration
	}
	nowText := Timestamp()
	ledgerDigest := computeWriteLedgerDigest(claim.OrderID, req.Kind, attempt, obsSeq, planGen, req.RequestDigest, subsetJSON, "claimed", prevLedgerDigest)
	if _, err = tx.ExecContext(ctx, `INSERT INTO contract_write_ledger(
		order_id,kind,attempt,observation_seq,plan_generation,request_digest,effective_subset_json,
		state,http_status,transport_outcome,response_digest,outcome_json,prev_digest,digest,actor,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,'claimed',0,'','',NULL,?,?,?,?,?)`,
		claim.OrderID, string(req.Kind), attempt, obsSeq, planGen, req.RequestDigest, subsetJSON,
		prevLedgerDigest, ledgerDigest, req.Boundary.Actor, nowText, nowText); err != nil {
		return ConsumeWriteReceipt{}, err
	}
	nextRev := claim.Revision + 1
	until := nowMS + contractClaimLeaseDuration.Milliseconds()
	res, err := tx.ExecContext(ctx, `UPDATE contract_claims
		SET stage=?,send_attempt=?,detail_attempt=?,detail_status=?,effective_send_json=?,add_request_digest=?,final_evidence_digest='',
		    lease_until_ms=?,revision=?,updated_at=?
		WHERE order_id=? AND revision=? AND lease_token=? AND lease_generation=? AND lease_until_ms>? AND sticky=0 AND stage<>'conflict' AND inflight_phase=''`,
		nextStage, nextSendAttempt, nextDetailAttempt, nextDetailStatus, effectiveSendParam, nextAddReqDigest,
		until, nextRev, nowText,
		claim.OrderID, claim.Revision, req.Boundary.LeaseToken, req.Boundary.LeaseGeneration, nowMS)
	if err != nil {
		return ConsumeWriteReceipt{}, err
	}
	if count, _ := res.RowsAffected(); count != 1 {
		return ConsumeWriteReceipt{}, Conflict("合同写入授权租约已失效，请刷新后只读核对")
	}
	updated, err := readContractClaimTx(ctx, tx, claim.OrderID)
	if err != nil {
		return ConsumeWriteReceipt{}, err
	}
	if req.Kind == WriteKindShippingPut {
		if err = journal.saveShipping(ctx, tx, claim, storeEvent{Action: "consume", Kind: req.Kind, Request: req.RequestDigest}, ""); err != nil {
			return ConsumeWriteReceipt{}, err
		}
	}
	sc, _ := contractStoreContextFrom(ctx)
	if sc.DetailSubmission != nil && (req.Kind != WriteKindDetailPost || !sc.DetailSubmission.valid(journal.Intent, parsePositiveOrd(claim.ConfirmedOrd), req.RequestDigest)) {
		return ConsumeWriteReceipt{}, storeInvalid()
	}
	if err = journal.append(ctx, tx, updated, storeEvent{DetailSubmission: sc.DetailSubmission, Action: "consume", Kind: req.Kind, Request: req.RequestDigest, Ledger: ledgerDigest}); err != nil {
		return ConsumeWriteReceipt{}, err
	}
	if err = tx.Commit(); err != nil {
		return ConsumeWriteReceipt{}, err
	}
	return ConsumeWriteReceipt{
		Boundary:     boundaryFromClaim(updated, req.Boundary.Actor),
		Kind:         req.Kind,
		Attempt:      attempt,
		Granted:      true,
		LedgerDigest: ledgerDigest,
	}, nil
}

// AttachVerified atomically verifies permission, return_revision, V2 protocol,
// acknowledged add_evidence, immutable first-read plan digest, latest final
// observation digest & binding, strict 5-field verified shipping progress for
// shipping-selected orders, non-occupancy, order approval + single approved
// event, contract_exports link, exact rebate_entries match, notes, and history
// within a single SQLite transaction.
func (service *contractService) AttachVerified(ctx context.Context, req AttachVerifiedRequest) (AttachVerifiedResult, error) {
	if req.Boundary.OrderID == "" || req.ContractNumber == "" || req.RemoteOrd <= 0 ||
		req.FinalObservationSeq <= 0 || req.FinalObservationDigest == "" || req.BindingDigest == "" {
		return AttachVerifiedResult{}, Fail(400, "合同关联终验参数不完整")
	}
	ordStr := formatPositiveOrd(req.RemoteOrd)
	tx, err := service.app.DB.BeginTx(ctx, nil)
	if err != nil {
		return AttachVerifiedResult{}, err
	}
	defer tx.Rollback()
	order, err := ReadOrder(ctx, tx, req.Boundary.OrderID, req.User)
	if err != nil {
		return AttachVerifiedResult{}, err
	}
	if err = contractRevision(order, req.ApproveRevision); err != nil {
		return AttachVerifiedResult{}, err
	}
	if order["state"] != "pending" && order["state"] != "approved" {
		return AttachVerifiedResult{}, Conflict("当前订单状态不允许关联智邦合同")
	}
	claim, err := readContractClaimTx(ctx, tx, req.Boundary.OrderID)
	if err != nil {
		return AttachVerifiedResult{}, err
	}
	if claim != nil && (claim.Stage == "conflict" || claim.Sticky) {
		return AttachVerifiedResult{}, claimConflictError(claim)
	}
	if reason, historyErr := claimConflictHistoryTx(ctx, tx, req.Boundary.OrderID); historyErr != nil {
		return AttachVerifiedResult{}, historyErr
	} else if reason != "" {
		return AttachVerifiedResult{}, Conflict("该订单存在未解除的合同归属冲突，禁止关联和审批，请人工核对")
	}
	journal, err := replayStore(ctx, tx, claim)
	if err != nil {
		return AttachVerifiedResult{}, err
	}
	sc, _ := contractStoreContextFrom(ctx)
	if req.User != sc.User || req.DirectCreate != (claim.EntryMode == string(ContractEntryDirectCreate)) || journal.Pending != "" || journal.FinalGeneration != claim.LeaseGeneration || claim.FinalEvidenceDigest == "" || journal.latest().Binding == nil || journal.latest().Binding.Digest != req.BindingDigest || req.ExpectedRebateCents != contractRebate(Obj(order["snapshot"])) {
		return AttachVerifiedResult{}, storeInvalid()
	}
	if current := order["zhibang_number"]; current != nil {
		original := boundaryFromClaim(claim, journal.Last.Actor)
		original.ClaimRevision--
		if journal.Last.Action != "attached" || req.Boundary != original || order["state"] != "approved" {
			return AttachVerifiedResult{}, storeInvalid()
		}
		if current == req.ContractNumber && Str(order["zhibang_id"]) == ordStr && claim != nil &&
			claim.Stage == "confirmed" && !claim.Sticky && claim.ProtocolVersion == claimProtocolV2 &&
			claim.AddEvidence == addEvidenceAcknowledged && claim.LastObservationSeq == req.FinalObservationSeq &&
			claim.LastObservationDigest == req.FinalObservationDigest {
			view, viewErr := VisibleOrder(order, req.User)
			if viewErr != nil {
				return AttachVerifiedResult{}, viewErr
			}
			return AttachVerifiedResult{Order: view, AlreadyAttached: true, ApprovedEventInserted: false, RebateVerified: true}, nil
		}
		return AttachVerifiedResult{}, Conflict("订单已关联其他智邦合同或终验凭证不一致")
	}
	claim, nowMS, err := service.validateObservationLeaseTx(ctx, tx, req.Boundary)
	if err != nil {
		return AttachVerifiedResult{}, err
	}
	if claim.AddEvidence != addEvidenceAcknowledged || claim.Observation != obsPlanned ||
		claim.Stage != "confirmed" || claim.InflightPhase != "" ||
		claim.ConfirmedOrd != ordStr || claim.ContractNumber != req.ContractNumber {
		return AttachVerifiedResult{}, Conflict("合同归属尚未确认或存在未决观察阶段，禁止关联和审批")
	}
	snapshot := Obj(order["snapshot"])
	if snapshot == nil || claim.SnapshotDigest != contractSnapshotDigest(snapshot) {
		return AttachVerifiedResult{}, Conflict("订单冻结快照与合同凭证不一致，禁止关联和审批")
	}
	if claim.LastObservationSeq != req.FinalObservationSeq || claim.LastObservationDigest != req.FinalObservationDigest {
		return AttachVerifiedResult{}, Conflict("终验观察序号或摘要与最新观察账本不一致，禁止关联和审批")
	}
	obsRows, err := loadObservationsTx(ctx, tx, claim.OrderID)
	if err != nil {
		return AttachVerifiedResult{}, err
	}
	if len(obsRows) == 0 || obsRows[len(obsRows)-1].ObservationSeq != req.FinalObservationSeq {
		return AttachVerifiedResult{}, Conflict("缺少对应的最终观察账记录，禁止关联和审批")
	}
	finalObs := obsRows[len(obsRows)-1]
	if sc.Capabilities.VerifiedReadMapping == "" || sc.Capabilities.VerifiedReadMapping != journal.Intent.MappingVersion || finalObs.Evidence.Identity.Approval.incompleteCoverage(journal.latest(), journal.Intent) {
		return AttachVerifiedResult{}, Conflict(visibilityUnknown)
	}
	if journal.ApprovalPaused {
		for _, row := range finalObs.Evidence.Rows {
			if row.SnapshotIndex < 0 || row.SnapshotIndex >= len(journal.Intent.Lines) {
				return AttachVerifiedResult{}, storeInvalid()
			}
			for key, target := range journal.Intent.Lines[row.SnapshotIndex].TargetFields {
				cell := row.CustomCells[key]
				if target != "" && (cell.State != FieldStateValid && cell.State != FieldStateZero || !detailValueEqual(journal.Intent.FieldTable, key, cell.Value, target)) {
					return AttachVerifiedResult{}, Conflict("智邦审批复核后明细仍未完整保存，请人工核对原合同")
				}
			}
		}
	}
	if message, _ := finalObs.Evidence.Identity.Approval.decision(StageFinal); message != "" {
		return AttachVerifiedResult{}, Conflict(message)
	}
	if finalObs.Stage != StageFinal || finalObs.Digest != req.FinalObservationDigest ||
		finalObs.BindingDigest != req.BindingDigest || finalObs.RemoteOrd != ordStr ||
		finalObs.TransportOutcome != TransportOutcomeOK || !finalObs.Evidence.CanAttach ||
		len(finalObs.Evidence.Blockers) > 0 || finalObs.Evidence.Delta.HasConflicts {
		return AttachVerifiedResult{}, Conflict("最终观察未通过终验核对或存在阻断与冲突，禁止关联和审批")
	}
	if claim.PlanGeneration <= 0 || claim.PlanCount <= 0 || claim.PlanDigest == "" {
		return AttachVerifiedResult{}, Conflict("合同不可变首读计划凭证不完整，禁止关联和审批")
	}
	planRows, err := loadImmutablePlanTx(ctx, tx, claim.OrderID, claim.PlanGeneration)
	if err != nil {
		return AttachVerifiedResult{}, err
	}
	if int64(len(planRows)) != claim.PlanCount || len(planRows) != len(Objects(snapshot["lines"])) ||
		computeImmutablePlanDigest(req.BindingDigest, planRows) != claim.PlanDigest {
		return AttachVerifiedResult{}, Conflict("合同不可变首读计划行数或摘要与终验绑定不一致，禁止关联和审批")
	}
	if journal.Intent.Shipping.Selected && (!journal.shippingMatches() || journal.Shipping.Phase != "final") {
		return AttachVerifiedResult{}, storeInvalid()
	}
	if journal.Intent.Shipping.Selected {
		progress, readErr := readShippingProgressTx(ctx, tx, claim.OrderID)
		if readErr != nil {
			return AttachVerifiedResult{}, readErr
		}
		_, fields, _, _, decodeErr := decodeFrozenShipping(snapshot)
		if decodeErr != nil || progress == nil || progress.Status != "verified" || progress.Sticky || progress.LeaseGeneration != claim.LeaseGeneration || !shippingLastReadMatches(progress, fields) {
			return AttachVerifiedResult{}, storeInvalid()
		}
	}
	occupied, err := contractOrdinalOccupiedTx(ctx, tx, claim.OrderID, claim.Instance, ordStr)
	if err != nil {
		return AttachVerifiedResult{}, err
	}
	if occupied {
		return AttachVerifiedResult{}, Conflict("该智邦合同已被其他订单占用或存在冲突记录")
	}
	occupied, err = contractNumberOccupiedTx(ctx, tx, claim.OrderID, claim.Instance, req.ContractNumber)
	if err != nil {
		return AttachVerifiedResult{}, err
	}
	if occupied {
		return AttachVerifiedResult{}, Conflict("该智邦合同编号已被其他订单占用")
	}
	nowText := Timestamp()
	approvedEventInserted := false
	if order["state"] == "pending" {
		res, updateErr := tx.ExecContext(ctx, "UPDATE orders SET state='approved',approved_at=? WHERE id=? AND state='pending' AND return_revision=?",
			nowText, claim.OrderID, Int(order["return_revision"]))
		if updateErr != nil {
			return AttachVerifiedResult{}, updateErr
		}
		if count, _ := res.RowsAffected(); count != 1 {
			return AttachVerifiedResult{}, Conflict("订单状态已变化，请刷新后重新操作")
		}
		evRes, evErr := tx.ExecContext(ctx, "INSERT INTO order_events(order_id,actor,action,created_at) VALUES(?,?,'approved',?)", claim.OrderID, req.User.Username, nowText)
		if evErr != nil {
			return AttachVerifiedResult{}, evErr
		}
		if count, _ := evRes.RowsAffected(); count != 1 {
			return AttachVerifiedResult{}, storeInvalid()
		}
		approvedEventInserted = true
	}
	if _, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO contract_exports(order_id,external_number) VALUES(?,?)", claim.OrderID, req.ContractNumber); err != nil {
		return AttachVerifiedResult{}, err
	}
	exportRes, err := tx.ExecContext(ctx, "UPDATE contract_exports SET zhibang_number=?, zhibang_id=?, linked_at=? WHERE order_id=? AND zhibang_id IS NULL AND zhibang_number IS NULL",
		req.ContractNumber, ordStr, nowText, claim.OrderID)
	if err != nil {
		return AttachVerifiedResult{}, err
	}
	if count, _ := exportRes.RowsAffected(); count != 1 {
		return AttachVerifiedResult{}, Conflict("订单合同关联状态已变化，请刷新后核对")
	}
	snapshotRebate := contractRebate(snapshot)
	if req.ExpectedRebateCents != snapshotRebate {
		return AttachVerifiedResult{}, Conflict("返利金额与冻结订单快照不一致，禁止关联和审批，请人工核对")
	}
	var existingRebate int64
	rebateErr := tx.QueryRowContext(ctx, "SELECT amount_cents FROM rebate_entries WHERE order_id=?", claim.OrderID).Scan(&existingRebate)
	if errors.Is(rebateErr, sql.ErrNoRows) {
		if _, err = tx.ExecContext(ctx, "INSERT INTO rebate_entries(order_id,month,amount_cents,reason) VALUES(?,?,?,'订单确认返利')",
			claim.OrderID, nowText[:7], snapshotRebate); err != nil {
			return AttachVerifiedResult{}, err
		}
	} else if rebateErr != nil {
		return AttachVerifiedResult{}, rebateErr
	} else if existingRebate != snapshotRebate {
		return AttachVerifiedResult{}, Conflict("订单已有金额不一致的返利记录，禁止关联和审批，请人工核对")
	}
	nextRev := claim.Revision + 1
	claimRes, err := tx.ExecContext(ctx, `UPDATE contract_claims
		SET final_evidence_digest=?,revision=?,updated_at=?
		WHERE order_id=? AND revision=? AND lease_token=? AND lease_generation=? AND lease_until_ms>? AND sticky=0 AND stage='confirmed'`,
		claim.FinalEvidenceDigest, nextRev, nowText,
		claim.OrderID, claim.Revision, req.Boundary.LeaseToken, req.Boundary.LeaseGeneration, nowMS)
	if err != nil {
		return AttachVerifiedResult{}, err
	}
	if count, _ := claimRes.RowsAffected(); count != 1 {
		return AttachVerifiedResult{}, Conflict("合同关联事务提交时租约已失效，请刷新后核对")
	}
	seenNotes := map[string]bool{}
	noteRows, noteErr := tx.QueryContext(ctx, "SELECT kind,detail FROM contract_write_notes WHERE order_id=?", claim.OrderID)
	if noteErr != nil {
		return AttachVerifiedResult{}, noteErr
	}
	for noteRows.Next() {
		var kind, detail string
		if noteErr = noteRows.Scan(&kind, &detail); noteErr != nil {
			noteRows.Close()
			return AttachVerifiedResult{}, noteErr
		}
		seenNotes[kind+"\x00"+detail] = true
	}
	if noteErr = noteRows.Err(); noteErr != nil {
		noteRows.Close()
		return AttachVerifiedResult{}, noteErr
	}
	noteRows.Close()
	for _, note := range req.Notes {
		kind := note.Code
		if kind == "" {
			kind = "warning"
		}
		key := kind + "\x00" + note.Message
		if seenNotes[key] {
			continue
		}
		seenNotes[key] = true
		if _, err = tx.ExecContext(ctx, "INSERT INTO contract_write_notes(order_id,kind,detail,created_at) VALUES(?,?,?,?)",
			claim.OrderID, kind, note.Message, nowText); err != nil {
			return AttachVerifiedResult{}, err
		}
	}
	current, err := ReadOrder(ctx, tx, claim.OrderID, req.User)
	if err != nil {
		return AttachVerifiedResult{}, err
	}
	if err = verifyStoreOrder(ctx, tx, journal.Intent, current); err != nil {
		return AttachVerifiedResult{}, err
	}
	updated, err := readContractClaimTx(ctx, tx, claim.OrderID)
	if err != nil {
		return AttachVerifiedResult{}, err
	}
	if err = journal.append(ctx, tx, updated, storeEvent{Action: "attached"}); err != nil {
		return AttachVerifiedResult{}, err
	}
	view, err := VisibleOrder(current, req.User)
	if err != nil {
		return AttachVerifiedResult{}, err
	}
	if err = tx.Commit(); err != nil {
		return AttachVerifiedResult{}, err
	}
	return AttachVerifiedResult{
		Order:                 view,
		AlreadyAttached:       false,
		ApprovedEventInserted: approvedEventInserted,
		RebateVerified:        true,
	}, nil
}

// MergeForbiddenWriteVeto merges row-level forbidden write masks
// (map[rowID]map[fieldKey]bool) monotonically into the persisted veto object
// stored in contract_claims.add_veto_json.
func MergeForbiddenWriteVeto(veto Object, forbidden map[int64]map[string]bool) Object {
	if len(forbidden) == 0 {
		return veto
	}
	merged := Object{}
	if veto != nil {
		maps.Copy(merged, veto)
	}
	existing := Object{}
	if prev := Obj(merged["forbidden_writes"]); prev != nil {
		for rowKey, fields := range prev {
			rowCopy := Object{}
			if fieldMap := Obj(fields); fieldMap != nil {
				maps.Copy(rowCopy, fieldMap)
			}
			existing[rowKey] = rowCopy
		}
	}
	for rowID, fields := range forbidden {
		if rowID <= 0 || len(fields) == 0 {
			continue
		}
		rowKey := strconv.FormatInt(rowID, 10)
		rowMap := Obj(existing[rowKey])
		if rowMap == nil {
			rowMap = Object{}
			existing[rowKey] = rowMap
		}
		for fieldKey, blocked := range fields {
			if blocked && fieldKey != "" {
				rowMap[fieldKey] = true
			}
		}
	}
	if len(existing) > 0 {
		merged["forbidden_writes"] = existing
	}
	return merged
}

// ForbiddenWritesFromVeto extracts the row-level forbidden write mask from a
// persisted contract_claims.add_veto_json object.
func ForbiddenWritesFromVeto(veto Object) map[int64]map[string]bool {
	result := map[int64]map[string]bool{}
	if len(veto) == 0 {
		return result
	}
	addCell := func(rowID int64, key string) {
		if rowID <= 0 || key == "" {
			return
		}
		if result[rowID] == nil {
			result[rowID] = map[string]bool{}
		}
		result[rowID][key] = true
	}
	if byID := Obj(veto["by_row_id"]); byID != nil {
		for rowKey, raw := range byID {
			rowID, err := strconv.ParseInt(rowKey, 10, 64)
			if err != nil || rowID <= 0 {
				continue
			}
			switch typed := raw.(type) {
			case []string:
				for _, key := range typed {
					addCell(rowID, key)
				}
			case []any:
				for _, item := range typed {
					if key, ok := item.(string); ok {
						addCell(rowID, key)
					}
				}
			}
		}
	}
	if forbidden := Obj(veto["forbidden_writes"]); forbidden != nil {
		for rowKey, raw := range forbidden {
			rowID, err := strconv.ParseInt(rowKey, 10, 64)
			if err != nil || rowID <= 0 {
				continue
			}
			for key, blocked := range Obj(raw) {
				if blocked == true {
					addCell(rowID, key)
				}
			}
		}
	}
	return result
}
