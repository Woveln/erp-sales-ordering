package sales

import (
	"fmt"
	"strings"
)

type ContractAttributionMode string

const (
	AttributionNone               ContractAttributionMode = "none"
	AttributionReceiptOrd         ContractAttributionMode = "receipt_ord"
	AttributionVerifiedUniqueHTID ContractAttributionMode = "verified_unique_htid"
)

// ContractCapabilityProfile records instance- and protocol-scoped verifiable
// guarantees. All write-enabling and uniqueness assumptions default to false
// (fail-closed) and must never be enabled by default.
type ContractCapabilityProfile struct {
	FreightAddVerified          bool                    `json:"-"`
	ApprovalReadVerified        bool                    `json:"approval_read_verified,omitempty"`
	ProtectedReadMapping        string                  `json:"protected_read_mapping,omitempty"`
	Instance                    string                  `json:"instance"`
	ProtocolVersion             int64                   `json:"protocol_version"`
	AttributionMode             ContractAttributionMode `json:"attribution_mode"`
	AttributionProofRef         string                  `json:"attribution_proof_ref,omitempty"`
	GatewayFabricatedOrd        bool                    `json:"gateway_fabricated_ord,omitempty"`
	AddCompanyIDSupported       bool                    `json:"add_company_id_supported,omitempty"`
	UpstreamUniqueHTIDProof     bool                    `json:"upstream_unique_htid_proof,omitempty"`
	ExclusiveDetailWriteProof   bool                    `json:"exclusive_detail_write_proof,omitempty"`
	ShippingProtocolAvailable   bool                    `json:"shipping_protocol_available,omitempty"`
	ExclusiveShippingWriteProof bool                    `json:"exclusive_shipping_write_proof,omitempty"`
	RequiredSplitMappingsReady  bool                    `json:"required_split_mappings_ready,omitempty"`
	Legacy4637Present           bool                    `json:"legacy_4637_present,omitempty"`
	EvidenceSource              string                  `json:"evidence_source,omitempty"`
}

func DefaultContractCapabilityProfile(instance string) ContractCapabilityProfile {
	return ContractCapabilityProfile{
		Instance:                    strings.TrimSpace(instance),
		ProtocolVersion:             2,
		AttributionMode:             AttributionNone,
		GatewayFabricatedOrd:        false,
		UpstreamUniqueHTIDProof:     false,
		ExclusiveDetailWriteProof:   false,
		ShippingProtocolAvailable:   false,
		ExclusiveShippingWriteProof: false,
		RequiredSplitMappingsReady:  false,
		Legacy4637Present:           false,
	}
}

// EffectiveAttributionMode enforces item 151 tightened capability rules:
// unique HTID switches, pre/post lookups, or duplicate rejections ALONE are
// never valid creation proofs. Only verifiable request-to-creation binding
// (non-fabricated receipt_ord) qualifies for automatic attribution.
func (profile ContractCapabilityProfile) EffectiveAttributionMode() ContractAttributionMode {
	if profile.GatewayFabricatedOrd {
		return AttributionNone
	}
	switch profile.AttributionMode {
	case "success_cross_check":
		if profile.AttributionProofRef == "mobile/tel/v1" {
			return profile.AttributionMode
		}
		return AttributionNone
	case AttributionReceiptOrd:
		if strings.TrimSpace(profile.AttributionProofRef) == "" {
			return AttributionNone
		}
		return AttributionReceiptOrd
	case AttributionVerifiedUniqueHTID:
		return AttributionNone
	default:
		return AttributionNone
	}
}

type ContractPreflightDecision struct {
	Allowed               bool                    `json:"allowed"`
	EntryMode             ContractEntryMode       `json:"entry_mode"`
	HoldStatus            string                  `json:"hold_status,omitempty"`
	AttributionMode       ContractAttributionMode `json:"attribution_mode"`
	ReadOnlyOrdinary      bool                    `json:"read_only_ordinary,omitempty"`
	AllowDetailWrite      bool                    `json:"allow_detail_write,omitempty"`
	AllowShippingWrite    bool                    `json:"allow_shipping_write,omitempty"`
	CanClearShippingRetry bool                    `json:"can_clear_shipping_retry,omitempty"`
	BlockerCodes          []string                `json:"blocker_codes,omitempty"`
	Reason                string                  `json:"reason,omitempty"`
}

func ambiguousContractLines(intent FrozenIntent) bool {
	for index, line := range intent.Lines {
		row := ObservedRow{
			Code: line.Code, Model: line.Model, UnitName: line.UnitName, QuantityHundredths: line.QuantityHundredths,
			PriceCents: line.PriceCents, DiscountCents: line.DiscountCents, DiscountState: FieldStateValid,
			InvoiceType: line.InvoiceType, Warehouse: line.Warehouse, StorageLocation: line.StorageLocation,
			OutboundMethod: line.OutboundMethod, AuxiliaryUnit: line.AuxiliaryUnit, HasPoints: line.HasPoints, Points: line.Points,
		}
		if quantity, state := parseExactFixed(line.AuxiliaryQuantity, 6); state == FieldStateValid || state == FieldStateZero {
			row.AuxiliaryQuantity = fmt.Sprint(quantity)
		}
		for _, other := range intent.Lines[:index] {
			if linesInterchangeable(line, other) || homogeneousSplitPair(intent, line, other) {
				continue
			}
			if matches, _ := rowMatchesStableFields(row, other, intent.FieldTable); matches {
				return true
			}
		}
	}
	return false
}

func preflightHoldStatus(entry ContractEntryMode) string {
	switch entry {
	case ContractEntryDirectCreate:
		return "pending_approval"
	case ContractEntryFinanceApprove:
		return "pending_approval"
	case ContractEntryApprovedSubmit:
		return "approved"
	default:
		return "draft"
	}
}

// EvaluateContractPreflight is the shared fail-closed preflight gate executed
// BEFORE local approval in direct-create and BEFORE remote contract/add in
// finance-approve and approved-submit.
func EvaluateContractPreflight(profile ContractCapabilityProfile, intent FrozenIntent) ContractPreflightDecision {
	effectiveAttribution := profile.EffectiveAttributionMode()
	decision := ContractPreflightDecision{
		EntryMode:       intent.EntryMode,
		HoldStatus:      preflightHoldStatus(intent.EntryMode),
		AttributionMode: effectiveAttribution,
	}
	addBlocker := func(code, message string) {
		decision.BlockerCodes = append(decision.BlockerCodes, code)
		if decision.Reason == "" {
			decision.Reason = message
		} else {
			decision.Reason += "；" + message
		}
	}

	if strings.TrimSpace(profile.Instance) == "" || strings.TrimSpace(intent.Instance) == "" || strings.TrimSpace(profile.Instance) != strings.TrimSpace(intent.Instance) {
		addBlocker("instance_mismatch", "智邦实例标识缺失或与能力声明不一致，已阻止远端新增")
	}
	if profile.ProtocolVersion != 2 || intent.ProtocolVersion != 2 {
		addBlocker("protocol_version_unsupported", "当前合同协议版本未达到 V2 要求，已阻止远端新增")
	}
	if !intent.Customer.RemoteCustomerIDVerified && intent.Customer.TrustedRemoteCustomerID != 0 {
		addBlocker("customer_identity_unverified", "未核实远端客户 ID 命名空间前禁止推测或填入客户 ID")
	}
	if intent.Customer.RemoteCustomerIDVerified && intent.Customer.TrustedRemoteCustomerID <= 0 {
		addBlocker("customer_identity_invalid", "已核实客户身份缺少有效远端客户 ID")
	}
	if !intent.Customer.RemoteCustomerIDVerified && !intent.Customer.AllowMissingRemoteID {
		addBlocker("customer_identity_unverified", "缺少可信远端客户 ID 证明，禁止推测本地 customer_id，已阻止自动写入与审批")
	}

	if effectiveAttribution != AttributionNone && !profile.ApprovalReadVerified {
		addBlocker("approval_unverified", approvalUnknown)
	}
	if effectiveAttribution != AttributionNone && (strings.TrimSpace(profile.ProtectedReadMapping) == "" || profile.ProtectedReadMapping != intent.MappingVersion) {
		addBlocker("protected_read_unverified", visibilityUnknown)
	}
	if effectiveAttribution == AttributionNone {
		if profile.GatewayFabricatedOrd {
			addBlocker("gateway_fabricated_ord_invalid", "网关按合同号反查补造的 Ord 无效，无法作为可验证归属路径")
		} else if profile.AttributionMode == AttributionVerifiedUniqueHTID || profile.UpstreamUniqueHTIDProof {
			addBlocker("unique_htid_insufficient_proof", "单靠外部号唯一开关、同号前后查或重复拒绝不能作为本次创建的归属凭证，须具备可核验请求绑定的创建回执，已阻止自动写入与审批")
		} else {
			addBlocker("attribution_unverifiable", "当前实例尚未验证合同创建归属，未发起新增")
		}
	}

	if ambiguousContractLines(intent) {
		addBlocker("ambiguous_multi_solution", "换算后无法唯一对应智邦明细，不能仅靠备注区分，请核对商品、数量和价格后分单提交")
	}
	if intent.HasSplitLines {
		if !profile.RequiredSplitMappingsReady {
			addBlocker("split_mapping_missing", "拆分订单缺少必需的明细映射（4102 与 4089），已在新增前阻止")
		}
		if !profile.ExclusiveDetailWriteProof && !intent.CrossCheck && !completionEnabled(intent) {
			addBlocker("split_detail_write_unprotected", "拆分订单缺少明细保存端条件更新或排他保证，已在新增前阻止")
		}
	}

	if intent.Shipping.Selected {
		if !profile.ShippingProtocolAvailable {
			decision.CanClearShippingRetry = true
			addBlocker("shipping_protocol_unavailable", "当前网关未提供收货地址读写与五字段核验协议，已在新增前阻止；可清除收货地址选择后按普通单重新提交")
		}
		if !profile.ExclusiveShippingWriteProof {
			decision.CanClearShippingRetry = true
			addBlocker("shipping_write_unprotected", "收货地址保存缺少版本条件更新或排他保证，已在新增前阻止；可清除收货地址选择后按普通单重新提交")
		}
	}

	if len(decision.BlockerCodes) > 0 {
		decision.Allowed = false
		return decision
	}

	decision.Allowed = true
	decision.HoldStatus = ""
	if completionEnabled(intent) || intent.CrossCheck && intent.HasMappedDetailFields {
		decision.AllowDetailWrite = true
	} else if intent.HasSplitLines && profile.ExclusiveDetailWriteProof {
		decision.AllowDetailWrite = true
	} else if profile.ExclusiveDetailWriteProof && intent.HasMappedDetailFields {
		decision.AllowDetailWrite = true
	} else {
		decision.ReadOnlyOrdinary = true
	}
	if intent.Shipping.Selected {
		decision.AllowShippingWrite = true
	}
	return decision
}

type ShippingFieldVerification struct {
	Field    string          `json:"field"`
	Expected string          `json:"expected"`
	Observed string          `json:"observed"`
	State    FieldValueState `json:"state"`
	Verified bool            `json:"verified"`
	Conflict bool            `json:"conflict,omitempty"`
}

// ShippingVerificationBinding binds the 5-field shipping readback verification
// result to a specific order, remote contract Ord, and selected address version.
// AttachVerified must enforce IsAttachable before committing approval/rebate.
type ShippingVerificationBinding struct {
	OrderID                string                    `json:"order_id"`
	RemoteOrd              int64                     `json:"remote_ord"`
	AddressID              string                    `json:"address_id"`
	AddressVersion         string                    `json:"address_version"`
	Status                 string                    `json:"status"`
	Recipient              ShippingFieldVerification `json:"recipient"`
	Mobile                 ShippingFieldVerification `json:"mobile"`
	Phone                  ShippingFieldVerification `json:"phone"`
	Address                ShippingFieldVerification `json:"address"`
	PostalCode             ShippingFieldVerification `json:"postal_code"`
	HasConflict            bool                      `json:"has_conflict,omitempty"`
	PostConfirmDrift       bool                      `json:"post_confirm_drift,omitempty"`
	FinalObservationSeq    int64                     `json:"final_observation_seq"`
	FinalObservationDigest string                    `json:"final_observation_digest"`
	RawDigest              string                    `json:"raw_digest,omitempty"`
}

func ValidateShippingVerificationForAttach(intent FrozenIntent, remoteOrd int64, binding *ShippingVerificationBinding) error {
	if !intent.Shipping.Selected {
		return nil
	}
	if remoteOrd <= 0 {
		return Conflict("选址订单缺少有效远端合同 Ord，禁止关联批准")
	}
	if binding == nil {
		return Conflict("已选收货地址尚未完成同单五字段核验，保持只读，禁止关联批准")
	}
	if binding.HasConflict || binding.PostConfirmDrift {
		return Conflict("收货地址核验存在冲突或确认后漂移，订单已冻结，禁止关联批准")
	}
	if binding.Status != "verified" {
		return Conflict(fmt.Sprintf("收货地址状态为 %s，未达到已核实（verified），保持只读禁止关联批准", binding.Status))
	}
	if binding.OrderID != intent.OrderID || binding.RemoteOrd != remoteOrd {
		return Conflict("收货地址核验结果未绑定当前订单与远端合同 Ord，禁止关联批准")
	}
	if strings.TrimSpace(intent.Shipping.AddressID) == "" || binding.AddressID != intent.Shipping.AddressID || binding.AddressVersion != intent.Shipping.AddressVersion {
		return Conflict("收货地址核验结果与当前选择的地址或版本不一致，禁止关联批准")
	}
	if binding.FinalObservationSeq <= 0 || strings.TrimSpace(binding.FinalObservationDigest) == "" {
		return Conflict("收货地址核验缺少最终观察序号或证据摘要，禁止关联批准")
	}
	for _, field := range []ShippingFieldVerification{
		binding.Recipient, binding.Mobile, binding.Phone, binding.Address, binding.PostalCode,
	} {
		if !field.Verified || field.Conflict {
			return Conflict(fmt.Sprintf("收货地址字段 %s 未核实或存在冲突，禁止关联批准", field.Field))
		}
	}
	return nil
}

type UnwrittenItem struct {
	Scope         string `json:"scope"`
	SnapshotIndex int    `json:"snapshot_index"`
	RowID         int64  `json:"row_id,omitempty"`
	FieldKey      string `json:"field_key"`
	Category      string `json:"category"`
	Code          string `json:"code"`
	Message       string `json:"message"`
}

func classifyUnwrittenCategory(fieldKey, code string) string {
	lowerKey := strings.ToLower(strings.TrimSpace(fieldKey))
	lowerCode := strings.ToLower(strings.TrimSpace(code))
	switch {
	case strings.Contains(lowerKey, "4102") || strings.Contains(lowerKey, "business_type") || strings.Contains(lowerCode, "4102") || strings.Contains(lowerCode, "business_type"):
		return "business_type"
	case strings.Contains(lowerKey, "logistics") || strings.Contains(lowerKey, "freight") || strings.Contains(lowerCode, "logistics") || strings.Contains(lowerCode, "freight"):
		return "logistics"
	case strings.Contains(lowerKey, "rebate") || strings.Contains(lowerKey, "discount") || strings.Contains(lowerKey, "4089") || strings.Contains(lowerCode, "rebate") || strings.Contains(lowerCode, "policy"):
		return "rebate_policy"
	default:
		return "optional_field"
	}
}

// ExtractUnwrittenItems converts Observation warnings representing
// never-confirmed optional omissions into explicit, user-visible items for
// order storage and approval/submit responses.
func ExtractUnwrittenItems(obs Observation) []UnwrittenItem {
	if len(obs.Warnings) == 0 {
		return nil
	}
	items := make([]UnwrittenItem, 0, len(obs.Warnings))
	for _, warn := range obs.Warnings {
		scope := "row"
		if warn.SnapshotIndex < 0 && warn.RowID == 0 {
			scope = "header"
		}
		items = append(items, UnwrittenItem{
			Scope:         scope,
			SnapshotIndex: warn.SnapshotIndex,
			RowID:         warn.RowID,
			FieldKey:      warn.FieldKey,
			Category:      classifyUnwrittenCategory(warn.FieldKey, warn.Code),
			Code:          warn.Code,
			Message:       warn.Message,
		})
	}
	return items
}

// RequiresFreezeForObservation returns true whenever any fatal/conflict blocker
// or post-confirmation conflict delta occurred. Pure transient transport
// blockers (FatalFreeze=false) do not trigger irreversible conflict freezes.
func RequiresFreezeForObservation(obs Observation) bool {
	if obs.Delta.HasConflicts {
		return true
	}
	for _, blocker := range obs.Blockers {
		if blocker.FatalFreeze {
			return true
		}
	}
	return false
}

func isTransientContractTransport(wire Wire) bool {
	if wire.Truncated {
		return false
	}
	switch wire.TransportOutcome {
	case TransportOutcomeTimeout, TransportOutcomeNetworkError, TransportOutcomeUnavailable,
		TransportOutcomeUnauthorized, TransportOutcomeForbidden:
		return true
	case TransportOutcomeHTTPStatus:
		return wire.HTTP == 429 || wire.HTTP == 502 || wire.HTTP == 503 || wire.HTTP == 504
	default:
		return false
	}
}

func isTransientReadOnlyObservation(obs Observation) bool {
	if obs.Stage != StagePrePatch && obs.Stage != StagePostPatch && obs.Stage != StagePreAddress && obs.Stage != StageFinal {
		return false
	}
	if obs.TransportOutcome == TransportOutcomeOK {
		return false
	}
	if RequiresFreezeForObservation(obs) {
		return false
	}
	switch obs.TransportOutcome {
	case TransportOutcomeTimeout, TransportOutcomeNetworkError, TransportOutcomeUnavailable,
		TransportOutcomeUnauthorized, TransportOutcomeForbidden:
		return true
	case TransportOutcomeHTTPStatus:
		return obs.HTTP == 429 || obs.HTTP == 502 || obs.HTTP == 503 || obs.HTTP == 504
	default:
		return false
	}
}

// ValidateFrozenIntentInvariants delegates directly to the Main-Unit line's
// shared validateFrozenIntent so pre-add and every EvaluateContract call use
// identical structural, wide-integer, and 4637-free checks.
func ValidateFrozenIntentInvariants(intent FrozenIntent) error {
	blockers := validateFrozenIntent(intent)
	if len(blockers) > 0 {
		return Conflict(blockers[0].Message)
	}
	return nil
}

// EvaluateContractWithVerifiedHistory runs EvaluateContract and enforces the
// Main-Unit line's verified history transition (applyContractHistoryTransition)
// so no bare EvaluateContract output can ever authorize network writes or attach.
// Pure non-truncated transient transport errors (e.g. 504 read timeout or 401
// auth expiry) remain non-attachable without creating an irreversible data-conflict
// freeze, enabling clean read-only post-504 recovery.
func EvaluateContractWithVerifiedHistory(intent FrozenIntent, stage EvaluateStage, wire Wire, hist *contractHistoryState) (Observation, contractHistoryState) {
	var priorPtr *PriorObservation
	if hist != nil && hist.ObservationSeq > 0 {
		priorCopy := clonePriorObservation(hist.Prior)
		priorPtr = &priorCopy
	}
	var initial *initialFreightEvidence
	if hist != nil {
		initial = hist.InitialFreight
	}
	evaluated := evaluateContractWithInitialFreight(stage, intent, wire, priorPtr, initial)
	if wire.TransportOutcome == TransportOutcomeOK {
		doc, _, _, _ := extractWireDocument(stage, wire)
		evaluated.Identity.Approval = observeApproval(doc, stage)
		if (atomicShipping(intent) || completionEnabled(intent)) && stage != StageReceipt {
			evaluated.Identity.Approval.ContractVersion, _ = doc["contract_version"].(string)
		}
		if atomicShipping(intent) && !completionEnabled(intent) && stage != StageReceipt {
			for _, row := range Objects(doc["contractlist"]) {
				if row["sysIcusIInheritIdIidI4023"] != intent.Lines[0].TargetFields["sysIcusIInheritIdIidI4023"] {
					evaluated.Identity.Approval.ReviewerState = "invalid"
				}
			}
		}
		if intent.Creation != nil && stage == StageReceipt && matchesCreationReceipt(wire, intent, evaluated.Identity.RemoteOrd) {
			evaluated.Identity.CreationBinding = creationBinding(intent, evaluated)
			if intent.Creation.CompletionSchema == completionSubmissionSchema && intent.Creation.Tenant == "loopback" {
				evaluated.Identity.InitialFreight = readInitialFreight(doc, len(intent.Lines), evaluated.Identity.CreationBinding)
			}
		}
		if intent.Creation != nil && stage != StageReceipt && (doc["CurSp"] != "" || doc["Htid"] != intent.OrderNumber || !exactContractNumber(doc["ord"], intent.ExpectedRemoteOrd) || !exactContractNumber(doc["CompanyId"], intent.Customer.TrustedRemoteCustomerID)) {
			evaluated.Identity.Approval.ReviewerState = "invalid"
		}
		_, evaluated.Identity.Approval.Signals = extractApprovalSignals(wire, string(stage))
		if intent.Creation != nil && stage != StageReceipt && (!creationAliases(doc, intent, intent.ExpectedRemoteOrd) || !creationAliases(wire.Parsed, intent, intent.ExpectedRemoteOrd)) {
			evaluated.Identity.Approval.ReviewerState = "invalid"
		}
		if issue := evaluated.Identity.Approval.coverageIssue(evaluated, intent); stage != StageReceipt && issue != "" {
			evaluated.Blockers = append(evaluated.Blockers, ObservationBlocker{Code: "partial_contract_visibility", FatalFreeze: true, SnapshotIndex: -1, Message: "智邦合同保护字段无法核实（" + issue + "），已暂停写入和审批，请在原入口人工核对"})
			evaluated.Deny.BlockAllWrites = true
			for index := range evaluated.Rows {
				evaluated.Rows[index].AllowMask = map[string]bool{}
			}
			evaluated.CanWriteDetail = false
			evaluated.CanAttach = false
		}
		if message, _ := evaluated.Identity.Approval.decision(stage); message != "" {
			for index := range evaluated.Rows {
				evaluated.Rows[index].AllowMask = map[string]bool{}
			}
			evaluated.CanWriteDetail = false
			evaluated.CanAttach = false
		}
		evaluated.Digest = ComputeObservationDigest(evaluated)
	}
	if (hist == nil || !hist.Frozen) && isTransientContractTransport(wire) {
		for idx := range evaluated.Blockers {
			if strings.HasPrefix(evaluated.Blockers[idx].Code, "wire_transport_") || evaluated.Blockers[idx].Code == "wire_http_status" {
				evaluated.Blockers[idx].FatalFreeze = false
			}
		}
		if !RequiresFreezeForObservation(evaluated) {
			if priorPtr != nil {
				evaluated.Deny = cloneWriteDeny(priorPtr.Deny)
			} else {
				evaluated.Deny = newWriteDeny()
			}
			evaluated.Delta.HasConflicts = false
			evaluated.CanWriteDetail = false
			evaluated.CanAttach = false
			evaluated.Digest = ComputeObservationDigest(evaluated)
			var preserved contractHistoryState
			if hist != nil {
				preserved = cloneContractHistoryState(*hist)
			}
			return evaluated, preserved
		}
	}
	return applyContractHistoryTransition(intent, hist, evaluated, nil)
}
