package sales

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"strings"
)

type contractStoreCapabilities struct {
	VerifiedReadMapping   string
	AttributionProof      string
	AttributionProofRef   string
	AllowUniqueHTID       bool
	UniqueHTIDProofRef    string
	AllowDetailWrite      bool
	DetailWriteProofRef   string
	AllowShippingWrite    bool
	ShippingWriteProofRef string
}

type contractStoreContext struct {
	DetailSubmission            *detailSubmissionIntent
	User                        Identity
	EntryMode                   ContractEntryMode
	Capabilities                contractStoreCapabilities
	ValidateIntent              func(intent FrozenIntent) error
	VerifyRequestDigest         func(kind WriteKind, intent FrozenIntent, req ConsumeWriteRequest) error
	VerifyObservationTransition func(intent FrozenIntent, history []Observation, current *Observation) error
}

type contractStoreContextKey struct{}

type storeEvent struct {
	DetailSubmission                                                          *detailSubmissionIntent `json:",omitempty"`
	DirectOrigin                                                              string                  `json:",omitempty"`
	ApprovalVersion                                                           int                     `json:",omitempty"`
	ReadVersion                                                               int                     `json:",omitempty"`
	Purpose                                                                   string                  `json:",omitempty"`
	ObservationID                                                             string
	ObservationSeq                                                            int64
	PlanDigest                                                                string
	Order, Actor, Stage, Action, Ord, Previous, Digest, ClaimHash, TablesHash string
	Revision, Generation, Until                                               int64
	Intent                                                                    *FrozenIntent            `json:",omitempty"`
	Begin                                                                     *BeginObservationRequest `json:",omitempty"`
	Observation                                                               *Observation             `json:",omitempty"`
	List                                                                      *ContractLookupResult    `json:",omitempty"`
	Kind                                                                      WriteKind                `json:",omitempty"`
	Request, Ledger                                                           string
	Outcome                                                                   *writeOutcomeRecord `json:",omitempty"`
	Shipping                                                                  *shippingReadProof  `json:",omitempty"`
	AbandonedList                                                             bool                `json:",omitempty"`
}

type storeJournal struct {
	DirectOrigin       string
	Baseline           string
	CompletionBaseline string
	EmptyVersion       string
	MissingAtomicProof bool
	ApprovalPaused     bool
	ApprovalVersion    int
	ListOpen           bool
	ReadVersion        int
	Read               *storeEvent
	Matched            bool
	ReadOnly           bool
	LastWrite          string
	PureDigest         string
	FinalDigest        string
	Writes             []storeEvent
	Commits            []storeEvent
	Intent             FrozenIntent
	Last               storeEvent
	Begin              *BeginObservationRequest
	Chain              []Observation
	List               *ContractLookupResult
	Pending            WriteKind
	Request            string
	Results            map[WriteKind]writeOutcomeRecord
	Shipping           *shippingReadProof
	FinalGeneration    int64
}

func storeHash(value any) string { return sha256HexString(canonicalMarshalString(value)) }
func storeDigestValid(value string) bool {
	_, err := hex.DecodeString(value)
	return len(value) == 64 && err == nil
}
func storeInvalid() error {
	return Conflict("合同操作与持久化证据不一致，请只读核对")
}

func verifyStoreOrder(ctx context.Context, tx *sql.Tx, intent FrozenIntent, order Object) error {
	return verifyStoreOrderMode(ctx, tx, intent, order, false)
}

func verifyStoreOrderMode(ctx context.Context, tx *sql.Tx, intent FrozenIntent, order Object, closing bool) error {
	if !closing {
		if err := checkOrderShippingPermission(order); err != nil {
			return err
		}
	}
	sc, ok := contractStoreContextFrom(ctx)
	if !ok || sc.User.Username == "" || sc.User.Token == "" || !sc.User.Staff() || sc.EntryMode != intent.EntryMode || sc.ValidateIntent == nil || sc.VerifyObservationTransition == nil || sc.VerifyRequestDigest == nil {
		return Fail(403, "缺少合同操作权限或服务端校验证据")
	}
	if err := sc.ValidateIntent(intent); err != nil {
		return err
	}
	caps := sc.Capabilities
	if !closing && (!intent.CrossCheck && caps.AttributionProof != "receipt_ord" || intent.CrossCheck && (caps.AttributionProof != "success_cross_check" || caps.AttributionProofRef != "mobile/tel/v1" || intent.Creation != nil || intent.Shipping.Selected) || strings.TrimSpace(caps.AttributionProofRef) == "") || !intent.Customer.RemoteCustomerIDVerified || intent.Customer.TrustedRemoteCustomerID <= 0 {
		return storeInvalid()
	}
	snapshot := Obj(order["snapshot"])
	if proof := intent.Creation; proof != nil {
		source := storeHash([]string{intent.Instance, proof.Instance, proof.Tenant, proof.Namespace})
		if snapshot["contract_customer_source"] != source || snapshot["zhibang_customer_id"] != formatPositiveOrd(intent.Customer.TrustedRemoteCustomerID) || proof.CreateRequestID == "" || !storeDigestValid(proof.SemanticDigest) || !closing && proof.Reference != caps.AttributionProofRef {
			return storeInvalid()
		}
	}
	if intent.ProtocolVersion != claimProtocolV2 || intent.Attempt != 1 || !storeDigestValid(intent.AddRequestDigest) || intent.OrderID != Str(order["id"]) || intent.OrderNumber != Str(order["number"]) || intent.Header.HTId != intent.OrderNumber || intent.ReturnRevision != Int(order["return_revision"]) || intent.Customer.LocalCustomerID != Int(order["customer_id"]) || intent.SnapshotDigest != contractSnapshotDigest(snapshot) || intent.Header.TotalCents != Int(order["total_cents"]) || intent.Header.TotalCents != Int(snapshot["total_cents"]) || len(intent.Lines) == 0 || len(intent.Lines) != len(Objects(snapshot["lines"])) {
		return storeInvalid()
	}
	left := intent.Header.TotalCents
	for index, line := range intent.Lines {
		if line.SnapshotIndex != index || line.NetCents < 0 || line.NetCents > left {
			return storeInvalid()
		}
		left -= line.NetCents
	}
	if left != 0 || intent.Shipping.Selected != snapshotShippingSelected(snapshot) || snapshot["shipping_address"] != nil && !intent.Shipping.Selected {
		return storeInvalid()
	}
	if intent.Shipping.Selected {
		sel, fields, customer, present, err := decodeFrozenShipping(snapshot)
		if err != nil || !present || customer != intent.Customer.LocalCustomerID || Str(Obj(snapshot["shipping_address"])["zhibang_customer_id"]) != formatPositiveOrd(intent.Customer.TrustedRemoteCustomerID) || storeHash(intent.Shipping) != storeHash(ShippingTargetIntent{true, sel.AddressID, sel.AddressVersion, fields.Recipient, fields.Mobile, fields.Phone, fields.Address, fields.PostalCode}) {
			return storeInvalid()
		}
	}
	switch intent.EntryMode {
	case ContractEntryDirectCreate:
		if sc.User.Username != Str(order["created_by"]) && !(closing && sc.User.Finance()) {
			return Fail(403, "只有建单人可以直接开单")
		}
	case ContractEntryFinanceApprove:
		if !sc.User.Finance() {
			return Fail(403, "需要财务审核权限")
		}
	case ContractEntryApprovedSubmit:
		if order["state"] != "approved" {
			return storeInvalid()
		}
	default:
		return storeInvalid()
	}
	var approvals int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM order_events WHERE order_id=? AND action='approved' AND id>COALESCE((SELECT max(id) FROM order_events WHERE order_id=? AND action='returned'),0)`, intent.OrderID, intent.OrderID).Scan(&approvals); err != nil {
		return err
	}
	if !(order["state"] == "pending" && approvals == 0 || order["state"] == "approved" && approvals == 1) {
		return storeInvalid()
	}
	return nil
}

func storeClaimHash(claim contractClaim) string {
	claim.LeaseUntilMS = sql.NullInt64{}
	return storeHash(claim)
}

func storeTablesHash(ctx context.Context, tx *sql.Tx, orderID string, attached bool) (string, error) {
	queries := []string{"contract_observations ORDER BY observation_seq", "contract_detail_plans ORDER BY plan_generation,snapshot_index", "contract_write_ledger ORDER BY CASE kind WHEN 'add' THEN 1 WHEN 'detail_post' THEN 2 ELSE 3 END,attempt", "contract_shipping_attempts ORDER BY attempt", "contract_shipping_progress", "order_events AND action IN ('approved','returned') ORDER BY id"}
	if attached {
		queries = append(queries, "contract_exports", "rebate_entries", "contract_write_notes ORDER BY rowid")
	}
	var hashes []string
	for _, query := range queries {
		table, tail, _ := strings.Cut(query, " ")
		rows, err := tx.QueryContext(ctx, "SELECT * FROM "+table+" WHERE order_id=? "+tail, orderID)
		if err != nil {
			return "", err
		}
		columns, err := rows.Columns()
		if err != nil {
			rows.Close()
			return "", err
		}
		hashes = append(hashes, table)
		for rows.Next() {
			values := make([]any, len(columns))
			for index := range values {
				values[index] = new(any)
			}
			if err = rows.Scan(values...); err != nil {
				rows.Close()
				return "", err
			}
			hashes = append(hashes, storeHash(values))
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return "", err
		}
	}
	return storeHash(hashes), nil
}

func (journal *storeJournal) append(ctx context.Context, tx *sql.Tx, claim *contractClaim, event storeEvent) error {
	sc, _ := contractStoreContextFrom(ctx)
	event.Order, event.Actor, event.Stage, event.Ord = claim.OrderID, sc.User.Username, claim.Stage, claim.ObservedOrd
	event.Revision, event.Generation, event.Until = claim.Revision, claim.LeaseGeneration, claim.LeaseUntilMS.Int64
	event.ObservationID, event.ObservationSeq, event.PlanDigest = claim.ObservationID, claim.LastObservationSeq, claim.PlanDigest
	event.Previous, event.ClaimHash = journal.Last.Digest, storeClaimHash(*claim)
	if claim.Revision != journal.Last.Revision+1 {
		return storeInvalid()
	}
	var err error
	event.TablesHash, err = storeTablesHash(ctx, tx, claim.OrderID, event.Action == "attached")
	if err != nil {
		return err
	}
	event.Digest = storeHash(event)
	result, err := tx.ExecContext(ctx, `INSERT INTO contract_claim_history(order_id,revision,stage,reason,observed_ord,actor,created_at,detail_json) VALUES(?,?,?,?,?,?,?,?)`, event.Order, event.Revision, event.Stage, event.Action, event.Ord, event.Actor, Timestamp(), canonicalMarshalString(event))
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return storeInvalid()
	}
	fresh, err := readContractClaimTx(ctx, tx, claim.OrderID)
	if err != nil {
		return err
	}
	if fresh == nil || fresh.Revision != claim.Revision || fresh.LeaseUntilMS != claim.LeaseUntilMS {
		return storeInvalid()
	}
	_, err = replayStore(ctx, tx, fresh)
	return err
}

func verifyAttachedStoreHistory(ctx context.Context, tx *sql.Tx, claim *contractClaim) error {
	journal, err := replayStoreChain(ctx, tx, claim, false)
	if err != nil {
		return err
	}
	if journal.Last.Action != "attached" || journal.FinalDigest == "" || journal.Pending != "" || journal.Read != nil || journal.Begin != nil {
		return storeInvalid()
	}
	return nil
}

func replayStoreChain(ctx context.Context, tx *sql.Tx, claim *contractClaim, returned bool) (*storeJournal, error) {
	return replayChainMode(ctx, tx, claim, returned, false)
}

func replayChainMode(ctx context.Context, tx *sql.Tx, claim *contractClaim, returned, financeReturn bool) (*storeJournal, error) {
	sc, ok := contractStoreContextFrom(ctx)
	if !ok || claim == nil || claim.ProtocolVersion != claimProtocolV2 || sc.VerifyObservationTransition == nil {
		return nil, storeInvalid()
	}
	rows, err := tx.QueryContext(ctx, `SELECT revision,stage,reason,observed_ord,actor,detail_json FROM contract_claim_history WHERE order_id=? ORDER BY revision`, claim.OrderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	journal := &storeJournal{Results: map[WriteKind]writeOutcomeRecord{}}
	for rows.Next() {
		var raw, stage, action, ord, actor string
		var revision int64
		var event storeEvent
		if err = rows.Scan(&revision, &stage, &action, &ord, &actor, &raw); err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(raw), &event) != nil || canonicalMarshalString(event) != raw || event.Order != claim.OrderID || event.Stage != stage || event.Action != action || event.Actor != actor || event.Ord != ord || event.Revision != revision || revision != journal.Last.Revision+1 || event.Previous != journal.Last.Digest {
			return nil, storeInvalid()
		}
		digest := event.Digest
		event.Digest = ""
		if digest != storeHash(event) {
			return nil, storeInvalid()
		}
		event.Digest = digest
		generation := journal.Last.Generation
		if action == "claim_started" {
			if revision > 1 && (journal.Last.Action != "close_unsent" || event.Intent == nil || event.Intent.ReturnRevision <= journal.Intent.ReturnRevision || event.ReadVersion != 1) {
				return nil, storeInvalid()
			}
			generation = 1
		} else if journal.Last.Action == "close_unsent" {
			return nil, storeInvalid()
		} else if action == "takeover" {
			generation++
		} else if actor != journal.Last.Actor && action != "close_unsent" {
			return nil, storeInvalid()
		}
		if generation != event.Generation || journal.Last.Action == "attached" || journal.Last.Stage == "conflict" {
			return nil, storeInvalid()
		}
		if journal.Read != nil && action != "shipping_result" && action != "release" {
			return nil, storeInvalid()
		}
		switch action {
		case "claim_started":
			if event.ApprovalVersion < 0 || event.ApprovalVersion > approvalVersion || event.Intent == nil || event.Intent.OrderID != claim.OrderID || stage != "checking" {
				return nil, storeInvalid()
			}
			journal.List = nil
			journal.Intent = *event.Intent
			journal.DirectOrigin = event.DirectOrigin
			journal.ReadVersion = event.ReadVersion
			journal.ApprovalVersion = event.ApprovalVersion
			if event.ReadVersion != 0 && event.ReadVersion != 1 {
				return nil, storeInvalid()
			}
			intent := journal.Intent
			if intent.ReturnRevision > claim.ReturnRevision || intent.ReturnRevision == claim.ReturnRevision && (intent.Instance != claim.Instance || intent.ProtocolVersion != claim.ProtocolVersion || intent.MappingVersion != claim.MappingVersion || intent.SnapshotDigest != claim.SnapshotDigest || intent.PayloadDigest != claim.PayloadDigest || intent.AddRequestDigest != claim.AddRequestDigest || intent.OrderNumber != claim.ContractNumber || intent.Customer.LocalCustomerID != claim.CustomerID || formatPositiveOrd(intent.Customer.TrustedRemoteCustomerID) != claim.TrustedRemoteCustomerID || !claim.RemoteCustomerVerified || intent.ContractListJSONText != claim.ContractListJSONText || actor != claim.Operator) {
				return nil, storeInvalid()
			}
		case "restart_unsent":
			if generation != 1 || stage != "checking" || journal.Intent.EntryMode != ContractEntryDirectCreate || journal.DirectOrigin == "" || !journal.restartable() {
				return nil, storeInvalid()
			}
			journal.ListOpen = false
			journal.List = nil
		case "takeover":
			if journal.ReadVersion != 0 && journal.Begin != nil {
				return nil, storeInvalid()
			}
			journal.Begin = nil
			journal.Shipping = nil
			journal.FinalGeneration = 0
			journal.FinalDigest = ""
		case "list_begin":
			if journal.ReadVersion != 1 || journal.ListOpen || journal.List != nil || journal.Last.Stage != "checking" || generation != 1 {
				return nil, storeInvalid()
			}
			journal.ListOpen = true
		case "list":
			if event.List == nil || journal.ReadVersion != 0 && !journal.ListOpen {
				return nil, storeInvalid()
			}
			journal.ListOpen = false
			journal.List = event.List
		case "begin":
			if event.Begin == nil || journal.Begin != nil || !journal.stageAllowed(event.Begin.Stage) {
				return nil, storeInvalid()
			}
			journal.Begin = event.Begin
			journal.FinalGeneration = 0
			journal.FinalDigest = ""
			if event.Begin.Stage == StagePreAddress {
				journal.Shipping = nil
			}
		case "commit":
			if journal.Begin == nil || event.Observation == nil || event.Observation.Stage != journal.Begin.Stage || event.Observation.Endpoint != journal.Begin.Endpoint || event.Observation.RequestDigest != journal.Begin.RequestDigest {
				return nil, storeInvalid()
			}
			current := *event.Observation
			if current.Stage == StageReceipt && journal.Intent.Creation != nil && event.Stage != "conflict" && current.Identity.CreationBinding != creationBinding(journal.Intent, current) {
				return nil, storeInvalid()
			}
			if journal.ApprovalVersion >= 1 {
				if message, fatal := journal.checkApproval(current, claim); message != "" {
					if fatal && event.Stage != "conflict" || !fatal && (current.CanAttach || current.CanWriteDetail) {
						return nil, storeInvalid()
					}
					journal.ReadOnly = true
					journal.ApprovalPaused = true
				}
			}
			if current.PrevDigest != journal.PureDigest || event.ObservationID != journal.Last.ObservationID || event.ObservationSeq != int64(len(journal.Chain)+1) {
				return nil, storeInvalid()
			}
			if err = sc.VerifyObservationTransition(journal.Intent, journal.Chain, &current); err != nil {
				return nil, err
			}
			if storeHash(current) != storeHash(event.Observation) {
				return nil, storeInvalid()
			}
			journal.Chain = append(journal.Chain, current)
			journal.Commits = append(journal.Commits, event)
			if current.TransportOutcome == TransportOutcomeOK {
				journal.PureDigest = current.Digest
			}
			journal.Begin = nil
			if current.Stage == StageFinal {
				journal.FinalGeneration = generation
			}
		case "consume":
			if event.DetailSubmission != nil && (event.Kind != WriteKindDetailPost || !event.DetailSubmission.valid(journal.Intent, parsePositiveOrd(claim.ConfirmedOrd), event.Request)) {
				return nil, storeInvalid()
			}
			if generation != 1 || journal.Pending != "" || journal.FinalGeneration != 0 || journal.Results[event.Kind].State != "" || journal.ReadOnly {
				return nil, storeInvalid()
			}
			if event.ObservationSeq != int64(len(journal.Chain)) || event.ObservationID != journal.Last.ObservationID || event.PlanDigest != journal.Last.PlanDigest || event.Kind == WriteKindAdd && (len(journal.Chain) != 0 || journal.List == nil || journal.List.Status != LookupNotFound || event.Request != journal.Intent.AddRequestDigest) || event.Kind == WriteKindDetailPost && journal.latest().Stage != StagePrePatch || event.Kind == WriteKindShippingPut && journal.latest().Stage != StagePreAddress {
				return nil, storeInvalid()
			}
			if journal.ReadVersion != 0 && !journal.readAllowsWrite(event.Kind) {
				return nil, storeInvalid()
			}
			journal.Writes = append(journal.Writes, event)
			journal.LastWrite = event.Ledger
			journal.Pending, journal.Request = event.Kind, event.Request
			if event.Kind == WriteKindShippingPut || journal.ReadVersion != 0 {
				journal.Shipping = nil
			}
		case "outcome":
			if journal.Pending != event.Kind || event.Outcome == nil || event.Outcome.RequestDigest != journal.Request || !journal.matchesSubmission(event.Kind, event.Outcome) {
				return nil, storeInvalid()
			}
			if journal.ApprovalVersion >= 3 {
				reason, outcomeErr := outcomeReason(journal.ApprovalVersion, event.Kind, event.Outcome)
				if outcomeErr != nil || (reason != "") != (stage == "conflict") || reason != "" && reason != claim.ConflictReason {
					return nil, storeInvalid()
				}
			}
			if !journal.validAtomicOutcome(event.Kind, event.Outcome) {
				journal.MissingAtomicProof = true
			}
			journal.Results[event.Kind] = *event.Outcome
			journal.Pending = ""
		case "shipping":
			if journal.ReadVersion != 0 || event.Shipping == nil || journal.Pending != "" || journal.FinalGeneration != 0 {
				return nil, storeInvalid()
			}
			journal.Shipping = event.Shipping
		case "shipping_begin":
			if err := journal.beginRead(event, claim); err != nil {
				return nil, err
			}
		case "shipping_result":
			reason, readErr := journal.finishRead(event, claim)
			if readErr != nil || (reason != "") != (stage == "conflict") || reason != "" && reason != claim.ConflictReason {
				return nil, storeInvalid()
			}
		case "close_unsent":
			if event.AbandonedList {
				if !journal.legacyListOnly() {
					return nil, storeInvalid()
				}
				journal.ListOpen = false
			} else if journal.DirectOrigin != "" && journal.restartable() {
				journal.ListOpen = false
			}
			if stage != "rejected" || !journal.unsent() {
				return nil, storeInvalid()
			}
		case "attached", "renew", "cancel", "release":
		default:
			return nil, storeInvalid()
		}
		journal.Last = event
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	last := journal.Last
	if journal.DirectOrigin != "" && !returned {
		var body, owner string
		if err = tx.QueryRowContext(ctx, "SELECT request_body,created_by FROM orders WHERE id=?", claim.OrderID).Scan(&body, &owner); err != nil || owner != claim.Operator || journal.DirectOrigin != directOrigin(journal.Intent, owner, body) {
			return nil, storeInvalid()
		}
	}
	if journal.ListOpen != (claim.InflightPhase == "list") {
		return nil, storeInvalid()
	}
	if journal.Intent.ReturnRevision != claim.ReturnRevision {
		return nil, storeInvalid()
	}
	if journal.MissingAtomicProof && last.Action != "attached" {
		return nil, Conflict("合同版本或首次核对凭证不完整，请人工核对原合同，不要重复提交")
	}
	if journal.ApprovalVersion > approvalVersion || (journal.ReadVersion == 0 || journal.ApprovalVersion != approvalVersion) && last.Action != "attached" && !journal.unsent() && !(financeReturn && journal.legacyListOnly()) {
		return nil, Conflict("旧合同读取缺少完整凭证，请人工核对")
	}
	if journal.Read != nil && claim.InflightPhase != "shipping_"+journal.Read.Purpose || journal.Read == nil && strings.HasPrefix(claim.InflightPhase, "shipping_") {
		return nil, storeInvalid()
	}
	if last.Revision != claim.Revision || last.Generation != claim.LeaseGeneration || last.ClaimHash != storeClaimHash(*claim) || last.Until < claim.LeaseUntilMS.Int64 || int64(len(journal.Chain)) != claim.LastObservationSeq || string(journal.Intent.EntryMode) != claim.EntryMode {
		return nil, storeInvalid()
	}
	hash, err := storeTablesHash(ctx, tx, claim.OrderID, last.Action == "attached")
	if err != nil {
		return nil, err
	}
	if returned && (last.Action != "close_unsent" || !journal.unsent()) || !returned && hash != last.TablesHash {
		return nil, storeInvalid()
	}
	if err = journal.verifyRows(ctx, tx, claim); err != nil {
		return nil, err
	}
	return journal, nil
}

func replayStore(ctx context.Context, tx *sql.Tx, claim *contractClaim) (*storeJournal, error) {
	return replayStoreMode(ctx, tx, claim, false)
}

func replayStoreMode(ctx context.Context, tx *sql.Tx, claim *contractClaim, closing bool) (*storeJournal, error) {
	journal, err := replayChainMode(ctx, tx, claim, false, closing)
	if err != nil {
		return nil, err
	}
	last := journal.Last
	if !closing && journal.ApprovalVersion != approvalVersion && last.Action != "attached" && last.Action != "close_unsent" {
		return nil, storeInvalid()
	}
	sc, _ := contractStoreContextFrom(ctx)
	order, err := ReadOrder(ctx, tx, claim.OrderID, sc.User)
	if err != nil {
		return nil, err
	}
	if err = verifyStoreOrderMode(ctx, tx, journal.Intent, order, closing || last.Action == "close_unsent"); err != nil {
		return nil, err
	}
	if last.Action != "attached" && (order["zhibang_id"] != nil || order["zhibang_number"] != nil) {
		return nil, storeInvalid()
	}
	if last.Action == "attached" {
		if order["state"] != "approved" || Str(order["zhibang_id"]) != claim.ConfirmedOrd || Str(order["zhibang_number"]) != claim.ContractNumber {
			return nil, storeInvalid()
		}
		var amount int64
		if err = tx.QueryRowContext(ctx, `SELECT amount_cents FROM rebate_entries WHERE order_id=?`, claim.OrderID).Scan(&amount); err != nil {
			return nil, err
		}
		if amount != contractRebate(Obj(order["snapshot"])) {
			return nil, storeInvalid()
		}
	}
	return journal, nil
}

func (journal *storeJournal) verifyRows(ctx context.Context, tx *sql.Tx, claim *contractClaim) error {
	observations, err := loadObservationsTx(ctx, tx, claim.OrderID)
	if err != nil {
		return err
	}
	if len(observations) != len(journal.Commits) {
		return storeInvalid()
	}
	var previous string
	var first *Binding
	for index, row := range observations {
		event := journal.Commits[index]
		obs := event.Observation
		binding := ""
		if obs.Binding != nil {
			binding = obs.Binding.Digest
		}
		if row.ObservationSeq != int64(index+1) || row.ObservationID != event.ObservationID || row.Actor != event.Actor || row.Attempt != journal.Intent.Attempt || row.PrevDigest != previous || row.Stage != obs.Stage || row.RequestDigest != obs.RequestDigest || row.RawDigest != obs.RawDigest || row.HTTPStatus != obs.HTTP || row.TransportOutcome != obs.TransportOutcome || row.BindingDigest != binding || row.RemoteOrd != event.Ord {
			return storeInvalid()
		}
		var evidence persistedObservationEvidence
		if json.Unmarshal([]byte(canonicalMarshalString(obs)), &evidence) != nil || storeHash(evidence) != storeHash(row.Evidence) {
			return storeInvalid()
		}
		if row.Stage == StageFirst {
			first = obs.Binding
		}
		if index == len(observations)-1 && row.Stage == StageFinal && event.Generation == journal.FinalGeneration && event.Generation == claim.LeaseGeneration && event.Stage == "confirmed" && obs.TransportOutcome == TransportOutcomeOK && obs.CanAttach && len(obs.Blockers) == 0 && !obs.Delta.HasConflicts {
			journal.FinalDigest = storeHash([]string{event.Previous, row.Digest})
		}
		previous = row.Digest
	}
	if previous != claim.LastObservationDigest || journal.FinalDigest != claim.FinalEvidenceDigest && claim.Stage != "conflict" {
		return storeInvalid()
	}
	plans, err := loadImmutablePlanTx(ctx, tx, claim.OrderID, claim.PlanGeneration)
	if err != nil {
		return err
	}
	if len(plans) != int(claim.PlanCount) || claim.PlanGeneration != 0 && (first == nil || len(plans) != len(journal.Intent.Lines) || computeImmutablePlanDigest(first.Digest, plans) != claim.PlanDigest) {
		return storeInvalid()
	}
	for _, plan := range plans {
		if plan.SnapshotIndex < 0 || plan.SnapshotIndex >= len(journal.Intent.Lines) || first.IndexToRowID[plan.SnapshotIndex] != plan.RowID {
			return storeInvalid()
		}
		var target struct {
			Targets         map[string]string
			Intent, Receipt string
		}
		if json.Unmarshal([]byte(plan.TargetJSON), &target) != nil || target.Intent != storeHash(journal.Intent) || target.Receipt != storeHash(journal.Chain[0]) || storeHash(target.Targets) != storeHash(journal.Intent.Lines[plan.SnapshotIndex].TargetFields) {
			return storeInvalid()
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT kind,attempt,observation_seq,plan_generation,request_digest,effective_subset_json,state,prev_digest,digest,actor FROM contract_write_ledger WHERE order_id=? ORDER BY CASE kind WHEN 'add' THEN 1 WHEN 'detail_post' THEN 2 ELSE 3 END,attempt`, claim.OrderID)
	if err != nil {
		return err
	}
	defer rows.Close()
	previous = ""
	index := 0
	for rows.Next() {
		var kind WriteKind
		var attempt, seq, generation int64
		var request, subset, state, prev, digest, actor string
		if err = rows.Scan(&kind, &attempt, &seq, &generation, &request, &subset, &state, &prev, &digest, &actor); err != nil {
			return err
		}
		if index >= len(journal.Writes) {
			return storeInvalid()
		}
		event := journal.Writes[index]
		if journal.ApprovalVersion >= 5 && kind == WriteKindDetailPost && journal.Results[kind].State == "returned" {
			var sent map[int64]map[string]string
			report := journal.Results[kind].Report
			if json.Unmarshal([]byte(subset), &sent) != nil || report == nil || report.Ord != parsePositiveOrd(claim.ConfirmedOrd) || report.Rows != len(sent) || report.RowDigest != storeHash(sentBusiness(sent)) {
				return storeInvalid()
			}
		}
		if kind != event.Kind || attempt != 1 || seq != event.ObservationSeq || generation != boolInt(kind != WriteKindAdd) || request != event.Request || actor != event.Actor || state != "claimed" || prev != previous || digest != event.Ledger || digest != computeWriteLedgerDigest(claim.OrderID, kind, attempt, seq, generation, request, subset, state, prev) {
			return storeInvalid()
		}
		if kind != WriteKindAdd && (seq <= 0 || seq > int64(len(observations)) || observations[seq-1].ObservationID != event.ObservationID || event.PlanDigest != claim.PlanDigest) {
			return storeInvalid()
		}
		if journal.FinalDigest != "" && seq >= claim.LastObservationSeq {
			return storeInvalid()
		}
		previous = digest
		index++
	}
	if index != len(journal.Writes) || previous != journal.LastWrite {
		return storeInvalid()
	}
	return rows.Err()
}

func (journal *storeJournal) latest() Observation {
	if len(journal.Chain) == 0 {
		return Observation{}
	}
	return journal.Chain[len(journal.Chain)-1]
}

func (journal *storeJournal) saveShipping(ctx context.Context, tx *sql.Tx, claim *contractClaim, event storeEvent, reason string) error {
	sc, _ := contractStoreContextFrom(ctx)
	order, err := ReadOrder(ctx, tx, claim.OrderID, sc.User)
	if err != nil {
		return err
	}
	selection := jsonText(Obj(Obj(order["snapshot"])["shipping_address"]))
	now := Timestamp()
	progress, err := readShippingProgressTx(ctx, tx, claim.OrderID)
	if err != nil {
		return err
	}
	if progress == nil {
		if event.Action != "shipping_result" {
			return storeInvalid()
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO contract_shipping_progress(order_id,return_revision,instance,contract_ord,contract_number,customer_id,zhibang_customer_id,selection_json,status,operator,created_at,updated_at,lease_generation)
			VALUES(?,?,?,?,?,?,?,?,'pending_verification',?,?,?,?)`, claim.OrderID, claim.ReturnRevision, claim.Instance, claim.ConfirmedOrd, claim.ContractNumber, claim.CustomerID, claim.TrustedRemoteCustomerID, selection, sc.User.Username, now, now, claim.LeaseGeneration)
		if err != nil {
			return err
		}
		progress, err = readShippingProgressTx(ctx, tx, claim.OrderID)
		if err != nil {
			return err
		}
	}
	if progress == nil || progress.Sticky || progress.Instance != claim.Instance || progress.ContractOrd != claim.ConfirmedOrd || progress.CustomerID != claim.CustomerID || progress.ZCustomerID != claim.TrustedRemoteCustomerID || progress.ReturnRevision != claim.ReturnRevision || progress.ContractNumber != claim.ContractNumber || jsonText(progress.Selection) != selection || progress.LeaseGeneration > claim.LeaseGeneration {
		return storeInvalid()
	}
	status, code := "pending_verification", "set_unknown"
	attempt := progress.Attempt
	var lastRead any
	switch event.Action {
	case "consume":
		if attempt != 0 || progress.Reason != "not_set" {
			return storeInvalid()
		}
		attempt = 1
		code = "set_in_progress"
		_, err = tx.ExecContext(ctx, `INSERT INTO contract_shipping_attempts(order_id,attempt,selection_json,target_json,request_json,state,created_at,updated_at) VALUES(?,1,?,?,?,'possibly_sent',?,?)`, claim.OrderID, selection, canonicalMarshalString(journal.Intent.Shipping), jsonText(Object{"request_digest": event.Request}), now, now)
		if err != nil {
			return err
		}
	case "outcome":
		state := "returned"
		if reason != "" {
			state = "conflict"
		} else if event.Outcome.HTTPStatus == 504 {
			state = "pending"
		}
		result, updateErr := tx.ExecContext(ctx, `UPDATE contract_shipping_attempts SET state=?,result_json=?,updated_at=? WHERE order_id=? AND attempt=1 AND state='possibly_sent'`, state, canonicalMarshalString(event.Outcome), now, claim.OrderID)
		if updateErr != nil {
			return updateErr
		}
		if count, _ := result.RowsAffected(); count != 1 {
			return storeInvalid()
		}
	case "shipping_result":
		if event.Shipping.TransportOutcome != TransportOutcomeOK {
			code = "read_failed"
		} else if event.Shipping.NullAddress {
			if attempt == 0 {
				code = "not_set"
			}
		} else if reason == "" && journal.shippingMatches() {
			status, code = "verified", "verified"
			_, fields, _, _, decodeErr := decodeFrozenShipping(Obj(order["snapshot"]))
			if decodeErr != nil {
				return decodeErr
			}
			lastRead = jsonText(fields.object())
		}
	}
	if reason != "" {
		status, code = "conflict", reason
		if reason == "write_rejected" || reason == "config_error" {
			code = "set_rejected"
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE contract_shipping_progress SET status=?,reason=?,sticky=?,attempt=?,last_read_json=?,operator=?,revision=revision+1,lease_generation=?,updated_at=? WHERE order_id=? AND revision=? AND lease_generation=? AND sticky=0`, status, code, boolInt(reason != ""), attempt, lastRead, sc.User.Username, claim.LeaseGeneration, now, claim.OrderID, progress.Revision, progress.LeaseGeneration)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return storeInvalid()
	}
	return nil
}

func (service *contractService) loadVerifiedObservationHistory(ctx context.Context, orderID string) ([]Observation, error) {
	tx, err := service.app.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	claim, err := readContractClaimTx(ctx, tx, orderID)
	if err != nil {
		return nil, err
	}
	journal, err := replayStore(ctx, tx, claim)
	if err != nil {
		return nil, err
	}
	return journal.Chain, nil
}

func (service *contractService) recordContractListProof(ctx context.Context, boundary LeaseBoundary, lookup ContractLookupResult) (LeaseBoundary, error) {
	lookup.Detail = ""
	return service.recordStoreEvent(ctx, boundary, storeEvent{Action: "list", List: &lookup})
}

func (service *contractService) recordWriteOutcome(ctx context.Context, boundary LeaseBoundary, kind WriteKind, outcome writeOutcomeRecord) (LeaseBoundary, error) {
	outcome.Detail = ""
	return service.recordStoreEvent(ctx, boundary, storeEvent{Action: "outcome", Kind: kind, Outcome: &outcome})
}

type shippingReadTicket struct {
	Boundary      LeaseBoundary
	Purpose       string
	Ord           int64
	RequestDigest string
}

func shippingReadDigest(boundary LeaseBoundary, purpose string, ord int64, intent FrozenIntent, lastWrite string) string {
	return storeHash([]any{"shipping_read_v1", boundary.OrderID, boundary.Instance, boundary.ReturnRevision, boundary.LeaseGeneration, boundary.ClaimRevision, purpose, ord, storeHash(intent), lastWrite})
}

func (journal *storeJournal) beginRead(event storeEvent, claim *contractClaim) error {
	last := journal.latest()
	ord := parsePositiveOrd(claim.ConfirmedOrd)
	if journal.ReadVersion != 1 || !journal.Intent.Shipping.Selected || journal.Pending != "" || journal.Read != nil || journal.Begin != nil || journal.FinalGeneration != 0 || ord <= 0 || last.TransportOutcome != TransportOutcomeOK || len(last.Blockers) != 0 || last.Delta.HasConflicts {
		return storeInvalid()
	}
	boundary := LeaseBoundary{OrderID: claim.OrderID, Instance: claim.Instance, ReturnRevision: claim.ReturnRevision, ClaimRevision: event.Revision, LeaseGeneration: event.Generation}
	if event.Request != shippingReadDigest(boundary, event.Purpose, ord, journal.Intent, journal.LastWrite) {
		return storeInvalid()
	}
	attempted := journal.Results[WriteKindShippingPut].State != "" || journal.completionResult() != nil
	if event.Purpose == "protect" {
		if last.Stage != StageFirst || attempted || journal.Shipping != nil {
			return storeInvalid()
		}
	} else {
		if last.Stage != StagePreAddress && !(last.Stage == StageFinal && event.Generation > 1) {
			return storeInvalid()
		}
		switch event.Purpose {
		case "pre_address", "post_address":
			if attempted != (event.Purpose == "post_address") || journal.Shipping != nil {
				return storeInvalid()
			}
		case "final":
			if !journal.shippingMatches() || journal.Shipping.Phase != "pre_address" && journal.Shipping.Phase != "post_address" {
				return storeInvalid()
			}
		default:
			return storeInvalid()
		}
	}
	journal.Shipping = nil
	journal.Read = &event
	return nil
}

func (journal *storeJournal) validAtomicOutcome(kind WriteKind, outcome *writeOutcomeRecord) bool {
	if kind != WriteKindShippingPut || !atomicShipping(journal.Intent) || outcome.State != "returned" {
		return true
	}
	return outcome.HTTPStatus == 200 && outcome.TransportOutcome == TransportOutcomeOK &&
		journal.EmptyVersion != "" && strings.TrimSpace(outcome.ContractVersion) != "" && outcome.ContractVersion != journal.EmptyVersion
}

func (journal *storeJournal) finishRead(event storeEvent, claim *contractClaim) (string, error) {
	begin, proof := journal.Read, event.Shipping
	if begin == nil || proof == nil || begin.Request != event.Request || begin.Purpose != proof.Phase || begin.Revision != proof.OrderSeq || begin.Generation != event.Generation || event.Revision != begin.Revision+1 {
		return "", storeInvalid()
	}
	journal.Read = nil
	journal.Shipping = proof
	if atomicShipping(journal.Intent) {
		baseline := &journal.Baseline
		if result := journal.completionResult(); result != nil {
			if result.ContractVersion != proof.ContractVersion {
				return "contract_identity_mismatch", nil
			}
			baseline = &journal.CompletionBaseline
		}
		if journal.ApprovalVersion >= 5 && (!storeDigestValid(proof.ObservationDigest) || proof.ObservationBinding != observationBinding(proof)) {
			return "contract_identity_mismatch", nil
		}
		if !validBillDigest(proof.Baseline) || strings.TrimSpace(proof.ContractVersion) == "" || *baseline != "" && proof.Baseline != *baseline {
			return "contract_identity_mismatch", nil
		}
		expected := "true"
		if *baseline == "" {
			expected = "null"
		}
		if proof.MatchEvidence != "v1:"+expected {
			journal.MissingAtomicProof = true
		}
		if result, sent := journal.Results[WriteKindShippingPut]; sent {
			if result.State != "returned" || result.ContractVersion != proof.ContractVersion {
				journal.MissingAtomicProof = true
			}
		} else if proof.NullAddress {
			journal.EmptyVersion = proof.ContractVersion
		}
		*baseline = proof.Baseline
	}
	if journal.ApprovalVersion >= 3 && !proof.Signals.valid(journal.ApprovalVersion, ContractEndpointShippingRead, proof.Phase, proof.ResponseDigest) {
		return "", storeInvalid()
	}
	if journal.ApprovalVersion >= 5 && proof.TransportOutcome == TransportOutcomeOK && (proof.Signals.BridgeShape != "address" || strings.TrimSpace(proof.ContractVersion) == "") {
		return "shipping_invalid", nil
	}
	if proof.Signals.veto() && proof.TransportOutcome == TransportOutcomeOK {
		return "approval_unconfirmed", nil
	}
	if proof.ContractOrd != parsePositiveOrd(claim.ConfirmedOrd) || proof.LocalCustomerID != claim.CustomerID {
		return "contract_identity_mismatch", nil
	}
	if (proof.TransportOutcome == TransportOutcomeTimeout || proof.TransportOutcome == TransportOutcomeNetworkError) && proof.HTTPStatus == 0 && !proof.NullAddress && len(proof.Fields) == 0 && proof.RemoteCustomerID == "" && proof.AddressID == "" && proof.AddressVersion == "" && (proof.ResponseDigest == "" || proof.ResponseDigest == sha256HexString("")) {
		journal.ReadOnly = true
		return "", nil
	}
	if proof.RemoteCustomerID != claim.TrustedRemoteCustomerID {
		return "contract_identity_mismatch", nil
	}
	if proof.TransportOutcome != TransportOutcomeOK || proof.HTTPStatus != 200 || !storeDigestValid(proof.ResponseDigest) {
		return "shipping_invalid", nil
	}
	if proof.NullAddress {
		result := journal.Results[WriteKindShippingPut]
		if journal.Matched || len(proof.Fields) != 0 || proof.AddressID != "" || proof.AddressVersion != "" || result.State != "" && (result.HTTPStatus != 504 || result.State != "uncertain" || result.TransportOutcome != TransportOutcomeTimeout) {
			return "shipping_conflict", nil
		}
	} else if !journal.shippingMatches() {
		return "shipping_conflict", nil
	} else {
		journal.Matched = true
	}
	return "", nil
}

func (service *contractService) BeginShippingRead(ctx context.Context, boundary LeaseBoundary, purpose string, ord int64) (shippingReadTicket, error) {
	ticket := shippingReadTicket{Purpose: purpose, Ord: ord}
	next, err := service.storeTransition(ctx, boundary, storeEvent{Action: "shipping_begin", Purpose: purpose}, &ticket)
	if err != nil {
		return shippingReadTicket{}, err
	}
	ticket.Boundary = next
	return ticket, nil
}

func (service *contractService) CommitShippingRead(ctx context.Context, ticket shippingReadTicket, proof shippingReadProof) (LeaseBoundary, error) {
	if ticket.Purpose != proof.Phase || ticket.Ord != ticket.Boundary.RemoteOrd {
		return LeaseBoundary{}, storeInvalid()
	}
	proof.Detail, proof.OrderSeq = "", ticket.Boundary.ClaimRevision
	return service.recordStoreEvent(ctx, ticket.Boundary, storeEvent{Action: "shipping_result", Request: ticket.RequestDigest, Shipping: &proof})
}

func (service *contractService) renewContractClaimV2(ctx context.Context, boundary LeaseBoundary) (LeaseBoundary, error) {
	return service.recordStoreEvent(ctx, boundary, storeEvent{Action: "renew"})
}

func (service *contractService) cancelFreshClaimV2(ctx context.Context, boundary LeaseBoundary) error {
	return service.CloseUnsent(ctx, boundary)
}

func (service *contractService) BeginContractListRead(ctx context.Context, boundary LeaseBoundary) (LeaseBoundary, error) {
	return service.recordStoreEvent(ctx, boundary, storeEvent{Action: "list_begin"})
}

func listTransportOnly(proof *ContractLookupResult) bool {
	return proof.Status == LookupTransportFailed && (proof.TransportOutcome == TransportOutcomeTimeout || proof.TransportOutcome == TransportOutcomeNetworkError) && (proof.RawDigest == "" || proof.RawDigest == sha256HexString("")) && proof.ObservedCustomer == "" && proof.RemoteOrd == 0 && len(proof.CandidateOrds) == 0 && proof.RowCount == 0 && proof.ReportedTotal <= 0
}

func listNumberAbsent(proof *ContractLookupResult) bool {
	return proof != nil && proof.Status == LookupNotFound && proof.TransportOutcome == TransportOutcomeOK && storeDigestValid(proof.RawDigest) && proof.RemoteOrd == 0 && proof.ObservedCustomer == "" && len(proof.CandidateOrds) == 0 && (proof.RowCount == 0 && proof.ReportedTotal <= 0 || proof.RowCount > 0 && int64(proof.RowCount) == proof.ReportedTotal)
}

func directOrigin(intent FrozenIntent, owner, body string) string {
	return storeHash([]any{1, intent.EntryMode, intent.OrderID, intent.ReturnRevision, owner, body})
}

func (journal storeJournal) legacyListOnly() bool {
	return journal.DirectOrigin == "" && journal.Intent.EntryMode == ContractEntryDirectCreate &&
		(journal.ApprovalVersion == 3 || journal.ApprovalVersion == 4) && journal.ListOpen &&
		journal.Last.Action == "list_begin" && journal.Last.Generation == 1 && journal.restartable()
}

func (journal storeJournal) restartable() bool {
	if journal.ListOpen && journal.List != nil {
		return false
	}
	journal.ListOpen = false
	return journal.unsent()
}

func (journal *storeJournal) unsent() bool {
	proof := journal.List
	return journal.ReadVersion == 1 && !journal.ListOpen && journal.Pending == "" && journal.Read == nil && journal.Begin == nil && len(journal.Chain) == 0 && len(journal.Writes) == 0 && len(journal.Results) == 0 && journal.Shipping == nil &&
		(proof == nil || proof.ContractNumber == journal.Intent.OrderNumber && (listTransportOnly(proof) || listNumberAbsent(proof)))
}

func noUnsentTraces(ctx context.Context, tx *sql.Tx, claim *contractClaim) error {
	if claim.Sticky || claim.SendAttempt != 0 || claim.DetailAttempt != 0 || claim.LastObservationSeq != 0 || claim.InflightPhase != "" || claim.Observation != obsUnread || claim.AddEvidence != addEvidenceUnknown || claim.CandidateOrd != "" || len(claim.CandidateIDs) != 0 || claim.ConfirmedOrd != "" || claim.ObservedOrd != "" || claim.PlanGeneration != 0 || claim.PlanDigest != "" || len(claim.AddReceipt) != 0 {
		return storeInvalid()
	}
	legacy, err := claimHasLegacyTracesTx(ctx, tx, claim.OrderID, false, false)
	if err != nil {
		return err
	}
	var extra bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM contract_exports WHERE order_id=?) OR EXISTS(SELECT 1 FROM contract_write_notes WHERE order_id=?)`, claim.OrderID, claim.OrderID).Scan(&extra); err != nil {
		return err
	}
	if legacy || extra {
		return storeInvalid()
	}
	return nil
}

func proveDirectUnsent(ctx context.Context, tx *sql.Tx, claim *contractClaim, journal *storeJournal) error {
	if claim.Stage != "checking" || claim.LeaseGeneration != 1 || journal.DirectOrigin == "" || !journal.restartable() || journal.ListOpen != (claim.InflightPhase == "list") {
		return storeInvalid()
	}
	return verifyUnsentOrder(ctx, tx, claim, journal)
}

func verifyUnsentOrder(ctx context.Context, tx *sql.Tx, claim *contractClaim, journal *storeJournal) error {
	copyClaim := *claim
	if journal.ListOpen {
		copyClaim.InflightPhase = ""
	}
	if err := noUnsentTraces(ctx, tx, &copyClaim); err != nil {
		return err
	}
	var clean bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM orders WHERE id=? AND state='pending' AND created_by=?) AND NOT EXISTS(SELECT 1 FROM order_events WHERE order_id=? AND action='approved') AND NOT EXISTS(SELECT 1 FROM rebate_entries WHERE order_id=?)`, claim.OrderID, claim.Operator, claim.OrderID, claim.OrderID).Scan(&clean); err != nil || !clean {
		return storeInvalid()
	}
	return nil
}

func (service *contractService) CloseUnsent(ctx context.Context, boundary LeaseBoundary) error {
	tx, err := service.app.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = service.closeUnsentTx(ctx, tx, boundary, false); err != nil {
		return err
	}
	return tx.Commit()
}

func (service *contractService) closeUnsentTx(ctx context.Context, tx *sql.Tx, boundary LeaseBoundary, returning bool) error {
	claim, err := readContractClaimTx(ctx, tx, boundary.OrderID)
	if err != nil {
		return err
	}
	sc, ok := contractStoreContextFrom(ctx)
	if !ok || claim == nil || claim.Instance != service.claimInstance() || claim.Stage != "checking" || claim.ReturnRevision != boundary.ReturnRevision || !claim.LeaseUntilMS.Valid || !claim.LeaseToken.Valid {
		return storeInvalid()
	}
	journal, err := replayStoreMode(ctx, tx, claim, true)
	if err != nil {
		return err
	}
	abandon := returning && sc.User.Finance() && boundary.LeaseToken == "" && journal.legacyListOnly()
	if abandon {
		if err = verifyUnsentOrder(ctx, tx, claim, journal); err != nil {
			return err
		}
	} else if journal.DirectOrigin != "" {
		if err = proveDirectUnsent(ctx, tx, claim, journal); err != nil {
			return err
		}
	} else if !journal.unsent() {
		return storeInvalid()
	} else if err = noUnsentTraces(ctx, tx, claim); err != nil {
		return err
	}
	expired := boundary.LeaseToken == ""
	if expired {
		if boundary != (LeaseBoundary{OrderID: claim.OrderID, ReturnRevision: claim.ReturnRevision}) {
			return storeInvalid()
		}
	} else if journal.Last.Actor != sc.User.Username || boundary != boundaryFromClaim(claim, sc.User.Username) {
		return storeInvalid()
	}
	result, err := tx.ExecContext(ctx, `UPDATE contract_claims SET stage='rejected',inflight_phase='',conflict_reason='unsent',lease_token=NULL,lease_until_ms=0,revision=revision+1,updated_at=?
		WHERE order_id=? AND stage='checking' AND return_revision=? AND revision=? AND lease_generation=? AND lease_token=? AND sticky=0 AND (lease_until_ms<=CAST(strftime('%s','now') AS INTEGER)*1000)=?`,
		Timestamp(), claim.OrderID, claim.ReturnRevision, claim.Revision, claim.LeaseGeneration, claim.LeaseToken.String, boolInt(expired))
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return storeInvalid()
	}
	updated, err := readContractClaimTx(ctx, tx, claim.OrderID)
	if err != nil {
		return err
	}
	if updated == nil || updated.Stage != "rejected" || updated.LeaseToken.Valid {
		return storeInvalid()
	}
	if err = journal.append(ctx, tx, updated, storeEvent{Action: "close_unsent", AbandonedList: abandon}); err != nil {
		return err
	}
	if err = noUnsentTraces(ctx, tx, updated); err != nil {
		return err
	}
	return nil
}

func (service *contractService) releaseContractClaimV2(ctx context.Context, boundary LeaseBoundary) error {
	_, err := service.recordStoreEvent(ctx, boundary, storeEvent{Action: "release"})
	return err
}

func (service *contractService) recordStoreEvent(ctx context.Context, boundary LeaseBoundary, event storeEvent) (LeaseBoundary, error) {
	return service.storeTransition(ctx, boundary, event, nil)
}

func (service *contractService) storeTransition(ctx context.Context, boundary LeaseBoundary, event storeEvent, ticket *shippingReadTicket) (LeaseBoundary, error) {
	tx, err := service.app.DB.BeginTx(ctx, nil)
	if err != nil {
		return LeaseBoundary{}, err
	}
	defer tx.Rollback()
	claim, now, err := service.validateObservationLeaseTx(ctx, tx, boundary)
	if err != nil {
		return LeaseBoundary{}, err
	}
	journal, err := replayStore(ctx, tx, claim)
	if err != nil {
		return LeaseBoundary{}, err
	}
	if journal.Last.Actor != boundary.Actor || journal.Last.Action == "attached" || event.Action != "renew" && event.Action != "release" && (journal.Begin != nil || journal.FinalGeneration != 0) {
		return LeaseBoundary{}, storeInvalid()
	}
	reason := ""
	phase := claim.InflightPhase
	if journal.Read != nil && event.Action != "shipping_result" && event.Action != "release" {
		return LeaseBoundary{}, storeInvalid()
	}
	event.Revision, event.Generation = claim.Revision+1, claim.LeaseGeneration
	until := now + contractClaimLeaseDuration.Milliseconds()
	switch event.Action {
	case "list_begin":
		if phase != "" || claim.Stage != "checking" || journal.List != nil || claim.LeaseGeneration != 1 {
			return LeaseBoundary{}, storeInvalid()
		}
		phase = "list"
	case "list":
		proof := event.List
		if !journal.ListOpen || claim.SendAttempt != 0 || journal.List != nil || claim.LeaseGeneration != 1 || proof == nil || proof.ContractNumber != claim.ContractNumber {
			return LeaseBoundary{}, storeInvalid()
		}
		phase = ""
		if !listTransportOnly(proof) && !listNumberAbsent(proof) {
			reason = "contract_preexisting"
		}
	case "outcome":
		outcome := event.Outcome
		if claim.LeaseGeneration != 1 || journal.Pending != event.Kind || journal.Pending == "" || outcome.State == "" || outcome.RequestDigest != journal.Request || outcome.TransportOutcome == "" {
			return LeaseBoundary{}, storeInvalid()
		}
		reason, err = outcomeReason(journal.ApprovalVersion, event.Kind, outcome)
		if !journal.validAtomicOutcome(event.Kind, outcome) || !journal.matchesSubmission(event.Kind, outcome) {
			return LeaseBoundary{}, storeInvalid()
		}
		if err != nil {
			return LeaseBoundary{}, err
		}
	case "shipping_begin":
		if ticket == nil || ticket.Ord != parsePositiveOrd(claim.ConfirmedOrd) || phase != "" {
			return LeaseBoundary{}, storeInvalid()
		}
		next := boundary
		next.ClaimRevision++
		event.Request = shippingReadDigest(next, event.Purpose, ticket.Ord, journal.Intent, journal.LastWrite)
		if err = journal.beginRead(event, claim); err != nil {
			return LeaseBoundary{}, err
		}
		ticket.RequestDigest = event.Request
		phase = "shipping_" + event.Purpose
	case "shipping_result":
		reason, err = journal.finishRead(event, claim)
		if journal.MissingAtomicProof {
			return LeaseBoundary{}, storeInvalid()
		}
		if err != nil {
			return LeaseBoundary{}, err
		}
		phase = ""
	case "release":
		until = 0
	case "renew":
	default:
		return LeaseBoundary{}, storeInvalid()
	}
	stage := claim.Stage
	if reason != "" {
		stage = "conflict"
	}
	if event.Action == "shipping_result" || event.Kind == WriteKindShippingPut {
		if err = journal.saveShipping(ctx, tx, claim, event, reason); err != nil {
			return LeaseBoundary{}, err
		}
	}
	res, err := tx.ExecContext(ctx, `UPDATE contract_claims SET inflight_phase=?,stage=?,sticky=?,conflict_reason=?,lease_until_ms=?,revision=revision+1,updated_at=? WHERE order_id=? AND lease_token=? AND lease_generation=? AND revision=? AND lease_until_ms>CAST(strftime('%s','now') AS INTEGER)*1000 AND sticky=0`, phase, stage, boolInt(reason != ""), reason, until, Timestamp(), claim.OrderID, boundary.LeaseToken, boundary.LeaseGeneration, boundary.ClaimRevision)
	if err != nil {
		return LeaseBoundary{}, err
	}
	if count, _ := res.RowsAffected(); count != 1 {
		return LeaseBoundary{}, storeInvalid()
	}
	updated, err := readContractClaimTx(ctx, tx, claim.OrderID)
	if err != nil {
		return LeaseBoundary{}, err
	}
	if err = journal.append(ctx, tx, updated, event); err != nil {
		return LeaseBoundary{}, err
	}
	if err = tx.Commit(); err != nil {
		return LeaseBoundary{}, err
	}
	if reason != "" {
		return LeaseBoundary{}, claimConflictError(updated)
	}
	return boundaryFromClaim(updated, boundary.Actor), nil
}

func (journal *storeJournal) readAllowsWrite(kind WriteKind) bool {
	if journal.ReadOnly || journal.Read != nil || journal.ListOpen {
		return false
	}
	if kind == WriteKindAdd || kind == WriteKindDetailPost && !journal.Intent.Shipping.Selected {
		return true
	}
	proof := journal.Shipping
	if !journal.Intent.Shipping.Selected || proof == nil || proof.TransportOutcome != TransportOutcomeOK || proof.HTTPStatus != 200 {
		return false
	}
	return kind == WriteKindDetailPost && proof.Phase == "protect" || kind == WriteKindShippingPut && proof.Phase == "pre_address" && proof.NullAddress && !journal.Matched
}

func (journal *storeJournal) authorize(ctx context.Context, claim *contractClaim, req ConsumeWriteRequest) error {
	sc, _ := contractStoreContextFrom(ctx)
	caps := sc.Capabilities
	if caps.VerifiedReadMapping == "" || caps.VerifiedReadMapping != journal.Intent.MappingVersion {
		return Conflict(visibilityUnknown)
	}
	if claim.LeaseGeneration != 1 || !journal.readAllowsWrite(req.Kind) || journal.Pending != "" || journal.FinalGeneration != 0 || !storeDigestValid(req.RequestDigest) || journal.Results[req.Kind].State != "" {
		return storeInvalid()
	}
	if err := sc.VerifyRequestDigest(req.Kind, journal.Intent, req); err != nil {
		return err
	}
	if req.Kind == WriteKindAdd {
		if journal.List == nil || journal.List.Status != LookupNotFound || req.RequestDigest != journal.Intent.AddRequestDigest || req.ObservationSeq != 0 || req.ObservationID != "" || req.PlanGeneration != 0 || req.PlanDigest != "" || req.ShippingTarget != nil || len(req.EffectiveSubset) != 0 {
			return storeInvalid()
		}
		return nil
	}
	last := journal.latest()
	if last.Identity.Approval.incompleteCoverage(last, journal.Intent) {
		return Conflict(visibilityUnknown)
	}
	if message, _ := last.Identity.Approval.decision(last.Stage); message != "" {
		return Conflict(message)
	}
	if req.ObservationID != claim.ObservationID || req.ObservationID == "" || req.PlanGeneration != claim.PlanGeneration || req.PlanDigest != claim.PlanDigest || last.TransportOutcome != TransportOutcomeOK || len(last.Blockers) != 0 || last.Delta.HasConflicts {
		return storeInvalid()
	}
	if req.Kind == WriteKindShippingPut {
		if !caps.AllowShippingWrite || caps.ShippingWriteProofRef == "" || last.Stage != StagePreAddress || storeHash(req.ShippingTarget) != storeHash(journal.Intent.Shipping) || len(req.EffectiveSubset) > 0 {
			return storeInvalid()
		}
		return nil
	}
	completion := completionEnabled(journal.Intent) && sc.DetailSubmission != nil && sc.DetailSubmission.schema() == completionSubmissionSchema
	if !caps.AllowDetailWrite || !completion && caps.DetailWriteProofRef == "" || last.Stage != StagePrePatch || req.ShippingTarget != nil {
		return storeInvalid()
	}
	if completion {
		body, err := decodeStrictEnvelopeJSONObject([]byte(sc.DetailSubmission.Body))
		if err != nil || !validCompletionBody(journal.Intent, last, req.EffectiveSubset, body) {
			return storeInvalid()
		}
	}
	for _, row := range last.Rows {
		if row.SnapshotIndex < 0 || row.SnapshotIndex >= len(journal.Intent.Lines) {
			return storeInvalid()
		}
		for key, value := range req.EffectiveSubset[row.RowID] {
			target, ok := journal.Intent.Lines[row.SnapshotIndex].TargetFields[key]
			if !ok || value != target || value == "" || !row.AllowMask[key] || !fillableFreightCell(row, key) || strings.Contains(key, "4637") {
				return storeInvalid()
			}
		}
	}
	return nil
}

func (journal *storeJournal) stageAllowed(stage EvaluateStage) bool {
	if journal.Pending != "" || journal.Begin != nil || journal.Read != nil {
		return false
	}
	last := journal.latest()
	switch stage {
	case StageReceipt:
		return len(journal.Chain) == 0 && journal.Results[WriteKindAdd].HTTPStatus == 200 && journal.Results[WriteKindAdd].TransportOutcome == TransportOutcomeOK
	case StageFirst:
		return last.Stage == StageReceipt && resolvedOrd(last) > 0 && last.TransportOutcome == TransportOutcomeOK
	case StagePrePatch:
		return journal.Results[WriteKindDetailPost].State == "" && (last.Stage == StageFirst || last.Stage == StagePrePatch)
	case StagePostPatch:
		return journal.Results[WriteKindDetailPost].State != "" && (last.Stage == StagePrePatch || last.Stage == StagePostPatch)
	case StagePreAddress, StageFinal:
		if last.Stage == "" || last.Stage == StageReceipt || last.Stage == StageFinal && stage != StageFinal || journal.Results[WriteKindDetailPost].State != "" && last.Stage == StagePrePatch {
			return false
		}
		if stage == StagePreAddress {
			return journal.Intent.Shipping.Selected
		}
		return !journal.Intent.Shipping.Selected || (last.Stage == StagePreAddress || last.Stage == StageFinal) && journal.shippingMatches() && (journal.ReadVersion == 0 || journal.Shipping.Phase == "final")
	}
	return false
}

func (journal *storeJournal) shippingMatches() bool {
	proof, target := journal.Shipping, journal.Intent.Shipping
	if proof == nil || proof.NullAddress || proof.HTTPStatus != 200 || proof.TransportOutcome != TransportOutcomeOK || proof.AddressID != target.AddressID || proof.AddressVersion != target.AddressVersion || len(proof.Fields) != 5 {
		return false
	}
	for key, value := range map[string]*string{"recipient": target.Recipient, "mobile": target.Mobile, "phone": target.Phone, "address": target.Address, "postal_code": target.PostalCode} {
		field, ok := proof.Fields[key]
		if !ok || value == nil && (field.State != FieldStateNull || field.Value != "") || value != nil && (field.Value != *value || field.State != FieldStateValid && !(field.State == FieldStateBlank && *value == "")) {
			return false
		}
	}
	return true
}

func withContractStoreContext(ctx context.Context, sc contractStoreContext) context.Context {
	return context.WithValue(ctx, contractStoreContextKey{}, sc)
}

func contractStoreContextFrom(ctx context.Context) (contractStoreContext, bool) {
	if ctx == nil {
		return contractStoreContext{}, false
	}
	sc, ok := ctx.Value(contractStoreContextKey{}).(contractStoreContext)
	return sc, ok
}

func outcomeReason(version int, kind WriteKind, outcome *writeOutcomeRecord) (string, error) {
	endpoint, phase := ContractEndpointDetailPatch, string(kind)
	switch kind {
	case WriteKindAdd:
		endpoint, phase = ContractEndpointAdd, string(StageReceipt)
	case WriteKindShippingPut:
		endpoint = ContractEndpointShippingWrite
	case WriteKindDetailPost:
	default:
		return "", storeInvalid()
	}
	if !outcome.Signals.valid(version, endpoint, phase, outcome.ResponseDigest) || outcome.TransportOutcome == "" {
		return "", storeInvalid()
	}
	if version >= 5 && kind == WriteKindDetailPost {
		report := outcome.Report
		if report != nil && (report.Shape == detailSubmissionSchema || report.Shape == completionSubmissionSchema) {
			if report.Submission == nil || report.Submission.schema() != report.Shape || report.Submission.Ord != report.Ord || report.Submission.BodyDigest != outcome.RequestDigest || outcome.State != "returned" || outcome.HTTPStatus != 200 || outcome.TransportOutcome != TransportOutcomeOK || !storeDigestValid(outcome.ResponseDigest) || outcome.Saved == nil || !*outcome.Saved || !report.RootOK || outcome.Signals.veto() || outcome.Signals.BridgeShape != report.Shape {
				return "", storeInvalid()
			}
			return "", nil
		}
		if report == nil {
			return "", storeInvalid()
		}
		if outcome.State == "uncertain" && outcome.HTTPStatus == 504 && report.Shape == "timeout" && outcome.Signals.Absent && outcome.Saved == nil {
			return "", nil
		}
		if outcome.Saved != nil && !*outcome.Saved {
			return "write_unsaved", nil
		}
		if report.Shape != "report" || !report.RootOK || report.InvalidSaved || outcome.Saved == nil || outcome.Signals.BridgeShape != "report" || report.Ord <= 0 || report.Attempts <= 0 || report.Rows <= 0 || !storeDigestValid(report.RowDigest) || outcome.HTTPStatus != 200 || outcome.TransportOutcome != TransportOutcomeOK || !storeDigestValid(outcome.ResponseDigest) || outcome.Signals.veto() {
			return "write_unconfirmed", nil
		}
		if report.Notes != "empty" && report.Notes != "missing" {
			return "write_skipped", nil
		}
		if outcome.State != "returned" {
			return "", storeInvalid()
		}
	}
	if version >= 5 && kind == WriteKindShippingPut {
		if outcome.Saved != nil {
			return "", storeInvalid()
		}
		if outcome.HTTPStatus == 504 && outcome.Signals.BridgeShape != "timeout" || outcome.HTTPStatus == 200 && outcome.Signals.BridgeShape != "address" {
			return "shipping_unconfirmed", nil
		}
	}
	switch outcome.State {
	case "returned", "uncertain", "conflict", "config_error", "rejected", "set_rejected", "approval_unconfirmed", "readback_mismatch":
	default:
		return "", storeInvalid()
	}
	switch {
	case outcome.State == "readback_mismatch":
		return outcome.State, nil
	case outcome.HTTPStatus == 409:
		return "write_conflict", nil
	case outcome.State == "config_error":
		return "config_error", nil
	case outcome.HTTPStatus == 400 || outcome.HTTPStatus == 422 || outcome.State == "rejected" || outcome.State == "set_rejected":
		return "write_rejected", nil
	case outcome.State == "approval_unconfirmed" || kind != WriteKindAdd && outcome.Signals.veto() && (outcome.TransportOutcome == TransportOutcomeOK || outcome.HTTPStatus == 504):
		return "approval_unconfirmed", nil
	case outcome.Saved != nil && !*outcome.Saved:
		return "write_unsaved", nil
	case outcome.TransportOutcome == TransportOutcomeOK && (outcome.HTTPStatus != 200 || !storeDigestValid(outcome.ResponseDigest) || outcome.Signals.Absent):
		return "", storeInvalid()
	case kind == WriteKindAdd && outcome.TransportOutcome != TransportOutcomeOK:
		return "add_unconfirmed", nil
	case kind == WriteKindShippingPut:
		success := outcome.HTTPStatus == 200 && outcome.TransportOutcome == TransportOutcomeOK && outcome.State == "returned"
		timeout := outcome.HTTPStatus == 504 && outcome.TransportOutcome == TransportOutcomeTimeout && outcome.State == "uncertain"
		if !success && !timeout {
			return "shipping_unconfirmed", nil
		}
	}
	return "", nil
}

type writeOutcomeRecord struct {
	ContractVersion  string              `json:",omitempty"`
	Signals          *approvalSignals    `json:"signals,omitempty"`
	State            string              `json:"state"`
	HTTPStatus       int                 `json:"http_status"`
	TransportOutcome TransportOutcome    `json:"transport_outcome"`
	ResponseDigest   string              `json:"response_digest,omitempty"`
	RequestDigest    string              `json:"request_digest,omitempty"`
	Detail           string              `json:"detail,omitempty"`
	Saved            *bool               `json:"saved,omitempty"`
	Report           *detailSaveEvidence `json:",omitempty"`
}

type shippingFieldEvidence struct {
	State FieldValueState `json:"state"`
	Value string          `json:"value,omitempty"`
}

type shippingReadProof struct {
	MatchEvidence      string                           `json:",omitempty"`
	ContractVersion    string                           `json:",omitempty"`
	Baseline           string                           `json:",omitempty"`
	Signals            *approvalSignals                 `json:"signals,omitempty"`
	Phase              string                           `json:"phase"`
	ContractOrd        int64                            `json:"contract_ord"`
	LocalCustomerID    int64                            `json:"local_customer_id"`
	RemoteCustomerID   string                           `json:"remote_customer_id,omitempty"`
	AddressID          string                           `json:"address_id,omitempty"`
	AddressVersion     string                           `json:"address_version,omitempty"`
	NullAddress        bool                             `json:"null_address,omitempty"`
	TransportOutcome   TransportOutcome                 `json:"transport_outcome"`
	HTTPStatus         int                              `json:"http_status"`
	ResponseDigest     string                           `json:"response_digest"`
	Fields             map[string]shippingFieldEvidence `json:"fields,omitempty"`
	OrderSeq           int64                            `json:"order_seq,omitempty"`
	Detail             string                           `json:"detail,omitempty"`
	ObservationDigest  string                           `json:",omitempty"`
	ObservationBinding string                           `json:",omitempty"`
}
