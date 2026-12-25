package sales

import "context"

// Unified PR #89 contract pipeline declarations.
//
// Separation of declaration and implementation:
// This file contains ONLY canonical types, enums, and interface/function
// signatures shared across all PR #89 lines. Implementations live strictly in
// their owning files:
//
//   1. Integrator:
//      - internal/sales/contract_pipeline_contract.go (this declaration file)
//      - internal/sales/catalog_bridge.go, internal/sales/contract_bridge.go (ReadEnvelope, lookup parsing)
//      - internal/sales/contract_submit.go (FrozenIntent assembly, pipeline orchestration, AttachVerified wiring)
//      - internal/sales/contract_config.go, internal/sales/orders.go, internal/sales/database.go
//      - migrations/*, internal/sales/database_test.go, internal/sales/rollback_test.go
//      - mock/*, internal/sales/contract_bridge_live_test.go
//      - Optional snapshot schema files ONLY if needed: quote.go, extract_schema.go, receipt.go, read_order.go
//
//   2. Main-Unit Pure Evaluation Line:
//      - internal/sales/contract_native.go (EvaluateContract pure implementation & Binding/Deny/Delta logic)
//      - internal/sales/contract_verify.go (internal header/amount/policy/freight/invoice/business helpers only;
//        remove independent row counting, discounts map, legacy pair/pairClones, native re-bucketing,
//        verifyNativeRows, and second-pass contractIndex admission)
//      - internal/sales/contract_patch.go (BuildDetailPatchRequest & InterpretDetailPatchReceipt pure functions;
//        no HTTP calls and no SQL transactions)
//      - internal/sales/contract_payload.go, internal/sales/contract_quantity.go, internal/sales/purchase_main*.go
//      - internal/sales/contract_native_evidence_test.go, contract_evidence_test.go, contract_test.go
//
//   3. Address & Persistence Recovery Line:
//      - internal/sales/contract_observation.go (BeginObservation, CommitObservation, ConsumeWrite, AttachVerified store)
//      - internal/sales/contract_detail_recovery.go, internal/sales/contract_recovery.go
//      - internal/sales/shipping*.go, internal/sales/lifecycle.go
//      - Recovery/fault tests (contract_observation_v2_test.go, contract_recovery_regression_test.go, shipping*_test.go)
//      - Existing cross-boundary edits in shipping-selection-go (contract_config.go, contract_submit.go,
//        database.go, launch.go, orders.go, mock/*) are preserved as-is for handoff and integrated serially
//        by the Integrator; no new cross-boundary edits are added on the address branch.
//
//   4. Web & Docs Line:
//      - web/*, docs/user-guide.md, docs/deployment.md
//
// Temporary adapter removal points (must be deleted before final PR #89 sign-off):
//   - Remove legacy pair / pairClones / verifyNativeRows / EvaluateContractEvidence(raw, doc) in contract_native.go & contract_verify.go
//   - Remove temporary shipping-selection-go adapter signatures ObservationBeginInput / ObservationCommitInput / WriteConsumeInput
//     once contract_observation.go implements ContractObservationStore directly
//   - Remove direct contract_bridge.go/contract_patch.go calls to Catalog.Bridge that bypass ReadEnvelope
//   - Retire remove-4637-2 migrations/0026_contract_native_detail.sql from active schema (handled only by explicit provenance migration)

type ContractEndpointKind string

const (
	ContractEndpointList           ContractEndpointKind = "contract_list"
	ContractEndpointAdd            ContractEndpointKind = "contract_add"
	ContractEndpointDetail         ContractEndpointKind = "contract_detail"
	ContractEndpointDetailPatch    ContractEndpointKind = "contract_detail_patch"
	ContractEndpointShippingHealth ContractEndpointKind = "shipping_health"
	ContractEndpointShippingList   ContractEndpointKind = "shipping_list"
	ContractEndpointShippingRead   ContractEndpointKind = "shipping_read"
	ContractEndpointShippingWrite  ContractEndpointKind = "shipping_write"
)

type ContractEndpoint struct {
	Kind    ContractEndpointKind
	Method  string
	Path    string
	Token   string
	OrderID string
}

type ContractEnvelopeRequest struct {
	Body                 Object
	RawBody              []byte
	ContractListJSONText bool
}

type TransportOutcome string

const (
	TransportOutcomeOK                TransportOutcome = "ok"
	TransportOutcomeSourceChanged     TransportOutcome = "source_changed"
	TransportOutcomeUnavailable       TransportOutcome = "unavailable"
	TransportOutcomeBadRequest        TransportOutcome = "bad_request"
	TransportOutcomeTimeout           TransportOutcome = "timeout"
	TransportOutcomeNetworkError      TransportOutcome = "network_error"
	TransportOutcomeTruncated         TransportOutcome = "truncated"
	TransportOutcomeSizeExceeded      TransportOutcome = "size_exceeded"
	TransportOutcomeHTTPStatus        TransportOutcome = "http_status"
	TransportOutcomeUnauthorized      TransportOutcome = "unauthorized"
	TransportOutcomeForbidden         TransportOutcome = "forbidden"
	TransportOutcomeInvalidUTF8       TransportOutcome = "invalid_utf8"
	TransportOutcomeInvalidJSON       TransportOutcome = "invalid_json"
	TransportOutcomeDuplicateKey      TransportOutcome = "duplicate_key"
	TransportOutcomeNestedJSONInvalid TransportOutcome = "nested_json_invalid"
	TransportOutcomeBridgeError       TransportOutcome = "bridge_error"
)

// Wire holds the single-call HTTP transport result for contract endpoints.
// Raw, Parsed, and NestedParsed exist in memory only and must never be
// persisted to SQLite or emitted into logs.
type Wire struct {
	Endpoint         ContractEndpointKind `json:"endpoint"`
	Method           string               `json:"method"`
	Path             string               `json:"path"`
	HTTP             int                  `json:"http"`
	Raw              []byte               `json:"-"`
	RawDigest        string               `json:"raw_digest,omitempty"`
	RequestDigest    string               `json:"request_digest,omitempty"`
	TransportOutcome TransportOutcome     `json:"transport_outcome"`
	Truncated        bool                 `json:"truncated,omitempty"`
	ErrCode          string               `json:"err_code,omitempty"`
	ErrMessage       string               `json:"err_message,omitempty"`
	Parsed           Object               `json:"-"`
	NestedParsed     map[string]any       `json:"-"`
}

// ContractEnvelopeReader is implemented exclusively by the Integrator in
// catalog_bridge.go / contract_bridge.go. General catalog calls keep their
// existing compatibility path and are unaffected.
type ContractEnvelopeReader interface {
	ReadEnvelope(ctx context.Context, endpoint ContractEndpoint, request ContractEnvelopeRequest) (Wire, error)
}

type ContractLookupStatus string

const (
	LookupNotFound             ContractLookupStatus = "not_found"
	LookupUniqueMatch          ContractLookupStatus = "unique_match"
	LookupAmbiguous            ContractLookupStatus = "ambiguous"
	LookupCustomerMismatch     ContractLookupStatus = "customer_mismatch"
	LookupIncompletePagination ContractLookupStatus = "incomplete_pagination"
	LookupInvalidEnvelope      ContractLookupStatus = "invalid_envelope"
	LookupTransportFailed      ContractLookupStatus = "transport_failed"
)

type ContractLookupResult struct {
	Status           ContractLookupStatus `json:"status"`
	ContractNumber   string               `json:"contract_number,omitempty"`
	RemoteOrd        int64                `json:"remote_ord,omitempty"`
	ObservedCustomer string               `json:"observed_customer,omitempty"`
	CandidateOrds    []int64              `json:"candidate_ords,omitempty"`
	RowCount         int                  `json:"row_count"`
	ReportedTotal    int64                `json:"reported_total"`
	TransportOutcome TransportOutcome     `json:"transport_outcome"`
	RawDigest        string               `json:"raw_digest,omitempty"`
	Detail           string               `json:"detail,omitempty"`
}

type FieldValueState string

const (
	FieldStateMissing FieldValueState = "missing"
	FieldStateNull    FieldValueState = "null"
	FieldStateBlank   FieldValueState = "blank"
	FieldStateZero    FieldValueState = "zero"
	FieldStateValid   FieldValueState = "valid"
	FieldStateInvalid FieldValueState = "invalid"
)

type FieldValueKind string

const (
	FieldKindText       FieldValueKind = "text"
	FieldKindPositiveID FieldValueKind = "positive_id"
	FieldKindFixed2     FieldValueKind = "fixed2"
	FieldKindFixed6     FieldValueKind = "fixed6"
	FieldKindInt        FieldValueKind = "int"
	FieldKindBoolEnum   FieldValueKind = "bool_enum"
	FieldKindCategory   FieldValueKind = "category"
	FieldKindNumericCol FieldValueKind = "numeric_col"
)

type EndpointAmountSemantics string

const (
	AmountSemanticsUnknown              EndpointAmountSemantics = "unknown"
	AmountSemanticsDetailHeaderNetTotal EndpointAmountSemantics = "detail_header_net_total"
	AmountSemanticsDetailRowGross       EndpointAmountSemantics = "detail_row_gross"
	AmountSemanticsDetailRowNet         EndpointAmountSemantics = "detail_row_net"
	AmountSemanticsDetailRowTaxed       EndpointAmountSemantics = "detail_row_taxed"
	AmountSemanticsModifyRowUnitPrice   EndpointAmountSemantics = "modify_row_unit_price"
)

type EndpointFieldDescriptor struct {
	LogicalKey               string         `json:"logical_key"`
	Label                    string         `json:"label"`
	WireAliases              []string       `json:"wire_aliases"`
	SendKey                  string         `json:"send_key,omitempty"`
	Kind                     FieldValueKind `json:"kind"`
	AllowWhitespaceBlank     bool           `json:"allow_whitespace_blank,omitempty"`
	AllowOmittedWhenZero     bool           `json:"allow_omitted_when_zero,omitempty"`
	OptionalVersionDependent bool           `json:"optional_version_dependent,omitempty"`
	Patchable                bool           `json:"patchable,omitempty"`
	Advisory                 bool           `json:"advisory,omitempty"`
	SplitRequired            bool           `json:"split_required,omitempty"`
}

// EndpointFieldTable is the single source of truth used to generate both
// expected fields and observed field extraction for an endpoint.
type EndpointFieldTable struct {
	MappingVersion     string                             `json:"mapping_version"`
	HeaderFields       []EndpointFieldDescriptor          `json:"header_fields,omitempty"`
	RowNativeFields    []EndpointFieldDescriptor          `json:"row_native_fields,omitempty"`
	RowCustomFields    []EndpointFieldDescriptor          `json:"row_custom_fields,omitempty"`
	PolicyFields       []EndpointFieldDescriptor          `json:"policy_fields,omitempty"`
	RowAmountSemantics map[string]EndpointAmountSemantics `json:"row_amount_semantics,omitempty"`
	DetailUnitKey      string                             `json:"detail_unit_key,omitempty"`
	DetailPriceKey     string                             `json:"detail_price_key,omitempty"`
	DetailTotalKey     string                             `json:"detail_total_key,omitempty"`
	DetailDiscountKey  string                             `json:"detail_discount_key,omitempty"`
	DetailTaxRateKey   string                             `json:"detail_tax_rate_key,omitempty"`
	BusinessTypeKey    string                             `json:"business_type_key,omitempty"`
	DiscountPolicyKey  string                             `json:"discount_policy_key,omitempty"`
}

type ContractEntryMode string

const (
	ContractEntryFinanceApprove ContractEntryMode = "finance_approve"
	ContractEntryDirectCreate   ContractEntryMode = "direct_create"
	ContractEntryApprovedSubmit ContractEntryMode = "approved_submit"
)

type ShippingTargetIntent struct {
	Selected       bool    `json:"selected"`
	AddressID      string  `json:"address_id,omitempty"`
	AddressVersion string  `json:"address_version,omitempty"`
	Recipient      *string `json:"recipient,omitempty"`
	Mobile         *string `json:"mobile,omitempty"`
	Phone          *string `json:"phone,omitempty"`
	Address        *string `json:"address,omitempty"`
	PostalCode     *string `json:"postal_code,omitempty"`
}

// FrozenCustomerIdentity is frozen strictly on the server from orders.customer_id
// and trusted catalog metadata in the same namespace. Client expected snapshots
// and live catalog backfills for historical orders must never populate it.
type FrozenCustomerIdentity struct {
	LocalCustomerID          int64  `json:"local_customer_id"`
	CustomerName             string `json:"customer_name"`
	TrustedRemoteCustomerID  int64  `json:"trusted_remote_customer_id,omitempty"`
	RemoteCustomerIDVerified bool   `json:"remote_customer_id_verified"`
	AllowMissingRemoteID     bool   `json:"allow_missing_remote_id,omitempty"`
}

type FrozenHeaderIntent struct {
	HTId            string            `json:"htid"`
	Title           string            `json:"title,omitempty"`
	CompanyName     string            `json:"company_name"`
	TotalCents      int64             `json:"total_cents"`
	DiscountCents   int64             `json:"discount_cents"`
	FreightCents    int64             `json:"freight_cents"`
	ExtrasCents     int64             `json:"extras_cents"`
	InvoiceMode     string            `json:"invoice_mode,omitempty"`
	DeliveryAddress string            `json:"delivery_address,omitempty"`
	DeliveryWay     string            `json:"delivery_way,omitempty"`
	Remark          string            `json:"remark,omitempty"`
	HeaderFields    map[string]string `json:"header_fields,omitempty"`
	PolicyFields    map[string]string `json:"policy_fields,omitempty"`
}

type FrozenLineIntent struct {
	SnapshotIndex      int               `json:"snapshot_index"`
	ProductID          int64             `json:"product_id"`
	Code               string            `json:"code"`
	Name               string            `json:"name"`
	Model              string            `json:"model,omitempty"`
	Warehouse          string            `json:"warehouse,omitempty"`
	StorageLocation    string            `json:"storage_location,omitempty"`
	OutboundMethod     string            `json:"outbound_method,omitempty"`
	UnitName           string            `json:"unit_name"`
	ExpectedUnitID     int64             `json:"expected_unit_id,omitempty"`
	QuantityHundredths int64             `json:"quantity_hundredths"`
	PriceCents         int64             `json:"price_cents"`
	GrossCents         int64             `json:"gross_cents"`
	DiscountCents      int64             `json:"discount_cents"`
	NetCents           int64             `json:"net_cents"`
	HasTaxRate         bool              `json:"has_tax_rate,omitempty"`
	TaxRate            int64             `json:"tax_rate,omitempty"`
	HasIsTax           bool              `json:"has_is_tax,omitempty"`
	IsTax              bool              `json:"is_tax,omitempty"`
	InvoiceType        string            `json:"invoice_type"`
	Intro              string            `json:"intro,omitempty"`
	AuxiliaryUnit      string            `json:"auxiliary_unit,omitempty"`
	AuxiliaryUnitName  string            `json:"auxiliary_unit_name,omitempty"`
	AuxiliaryQuantity  string            `json:"auxiliary_quantity,omitempty"`
	HasPoints          bool              `json:"has_points,omitempty"`
	Points             int64             `json:"points,omitempty"`
	LocalIsGift        bool              `json:"local_is_gift,omitempty"`
	RuleSource         string            `json:"rule_source,omitempty"`
	LineOrigin         string            `json:"line_origin,omitempty"`
	IsSplit            bool              `json:"is_split,omitempty"`
	NormalBusinessType string            `json:"normal_business_type,omitempty"`
	TargetBusinessType string            `json:"target_business_type,omitempty"`
	TargetFields       map[string]string `json:"target_fields,omitempty"`
}

// FrozenIntent freezes identity, mapping version, attempt counters, customer
// namespace proof, typed expected lines, and endpoint field descriptors before
// entering Evaluate or persistence operations.
type FrozenIntent struct {
	DetailProductOrd      bool `json:"detail_product_ord,omitempty"`
	detailProof           *contractLookupProof
	CrossCheck            bool                   `json:"cross_check,omitempty"`
	Creation              *contractProof         `json:"creation,omitempty"`
	ProtocolVersion       int64                  `json:"protocol_version"`
	Instance              string                 `json:"instance"`
	OrderID               string                 `json:"order_id"`
	OrderNumber           string                 `json:"order_number"`
	ReturnRevision        int64                  `json:"return_revision"`
	Attempt               int64                  `json:"attempt"`
	AddAttempt            int64                  `json:"add_attempt"`
	DetailAttempt         int64                  `json:"detail_attempt"`
	ShippingAttempt       int64                  `json:"shipping_attempt"`
	EntryMode             ContractEntryMode      `json:"entry_mode"`
	MappingVersion        string                 `json:"mapping_version"`
	SnapshotDigest        string                 `json:"snapshot_digest"`
	PayloadDigest         string                 `json:"payload_digest"`
	AddRequestDigest      string                 `json:"add_request_digest,omitempty"`
	ContractListJSONText  bool                   `json:"contract_list_json_text,omitempty"`
	CandidateOrd          int64                  `json:"candidate_ord,omitempty"`
	ExpectedRemoteOrd     int64                  `json:"expected_remote_ord,omitempty"`
	Customer              FrozenCustomerIdentity `json:"customer"`
	Header                FrozenHeaderIntent     `json:"header"`
	Lines                 []FrozenLineIntent     `json:"lines"`
	FieldTable            EndpointFieldTable     `json:"field_table"`
	HasSplitLines         bool                   `json:"has_split_lines,omitempty"`
	HasMappedDetailFields bool                   `json:"has_mapped_detail_fields,omitempty"`
	Shipping              ShippingTargetIntent   `json:"shipping"`
}

type EvaluateStage string

const (
	StageReceipt    EvaluateStage = "receipt"
	StageFirst      EvaluateStage = "first"
	StagePrePatch   EvaluateStage = "pre_patch"
	StagePostPatch  EvaluateStage = "post_patch"
	StagePreAddress EvaluateStage = "pre_address"
	StageFinal      EvaluateStage = "final"
)

type ObservedIdentity struct {
	LookupProof       *contractLookupProof       `json:"lookup_proof,omitempty"`
	CreationBinding   string                     `json:"creation_binding,omitempty"`
	InitialFreight    *initialFreightEvidence    `json:"initial_freight,omitempty"`
	Approval          *approvalEvidence          `json:"approval,omitempty"`
	HTId              string                     `json:"htid,omitempty"`
	HTIdState         FieldValueState            `json:"htid_state"`
	RemoteOrd         int64                      `json:"remote_ord,omitempty"`
	RemoteOrdState    FieldValueState            `json:"remote_ord_state"`
	HeaderID          int64                      `json:"header_id,omitempty"`
	HeaderIDState     FieldValueState            `json:"header_id_state"`
	CompanyName       string                     `json:"company_name,omitempty"`
	CompanyNameState  FieldValueState            `json:"company_name_state"`
	CompanyID         int64                      `json:"company_id,omitempty"`
	CompanyIDState    FieldValueState            `json:"company_id_state"`
	TotalCents        int64                      `json:"total_cents,omitempty"`
	TotalState        FieldValueState            `json:"total_state"`
	ExtrasCents       int64                      `json:"extras_cents,omitempty"`
	ExtrasState       FieldValueState            `json:"extras_state"`
	HeaderFieldStates map[string]FieldValueState `json:"header_field_states,omitempty"`
	PolicyFieldStates map[string]FieldValueState `json:"policy_field_states,omitempty"`
	ProtectedFreight  *protectedFreightEvidence  `json:"protected_freight,omitempty"`
	RowCount          int                        `json:"row_count"`
	RowsPresent       bool                       `json:"rows_present"`
}

type ObservedAmount struct {
	Key       string                  `json:"key"`
	Semantics EndpointAmountSemantics `json:"semantics"`
	State     FieldValueState         `json:"state"`
	Cents     int64                   `json:"cents,omitempty"`
	RawText   string                  `json:"raw_text,omitempty"`
}

type ObservedCell struct {
	Key    string          `json:"key"`
	State  FieldValueState `json:"state"`
	Value  string          `json:"value,omitempty"`
	Locked bool            `json:"locked,omitempty"`
}

type ObservedRow struct {
	InitialZeroPair    map[string]bool            `json:"initial_zero_pair,omitempty"`
	SystemFreight      *initialFreightEvidence    `json:"system_freight,omitempty"`
	OriginalFields     map[string]string          `json:"original_fields,omitempty"`
	RowID              int64                      `json:"row_id"`
	RowIDState         FieldValueState            `json:"row_id_state"`
	SnapshotIndex      int                        `json:"snapshot_index"`
	ParentOrd          int64                      `json:"parent_ord,omitempty"`
	RemoteProductID    int64                      `json:"remote_product_id,omitempty"`
	ParentOrdState     FieldValueState            `json:"parent_ord_state"`
	Code               string                     `json:"code,omitempty"`
	Name               string                     `json:"name,omitempty"`
	Model              string                     `json:"model,omitempty"`
	Warehouse          string                     `json:"warehouse,omitempty"`
	StorageLocation    string                     `json:"storage_location,omitempty"`
	OutboundMethod     string                     `json:"outbound_method,omitempty"`
	UnitMode           string                     `json:"unit_mode,omitempty"`
	UnitName           string                     `json:"unit_name,omitempty"`
	UnitID             int64                      `json:"unit_id,omitempty"`
	UnitIDState        FieldValueState            `json:"unit_id_state"`
	QuantityHundredths int64                      `json:"quantity_hundredths,omitempty"`
	PriceCents         int64                      `json:"price_cents,omitempty"`
	DiscountCents      int64                      `json:"discount_cents,omitempty"`
	DiscountState      FieldValueState            `json:"discount_state"`
	HasTaxRate         bool                       `json:"has_tax_rate,omitempty"`
	TaxRate            int64                      `json:"tax_rate,omitempty"`
	TaxRateState       FieldValueState            `json:"tax_rate_state"`
	HasIsTax           bool                       `json:"has_is_tax,omitempty"`
	IsTax              bool                       `json:"is_tax,omitempty"`
	IsTaxState         FieldValueState            `json:"is_tax_state"`
	InvoiceType        string                     `json:"invoice_type,omitempty"`
	Intro              string                     `json:"intro,omitempty"`
	AuxiliaryUnit      string                     `json:"auxiliary_unit,omitempty"`
	AuxiliaryQuantity  string                     `json:"auxiliary_quantity,omitempty"`
	HasPoints          bool                       `json:"has_points,omitempty"`
	Points             int64                      `json:"points,omitempty"`
	PointsState        FieldValueState            `json:"points_state"`
	IsGift             string                     `json:"is_gift,omitempty"`
	IsGiftState        FieldValueState            `json:"is_gift_state"`
	Amounts            map[string]ObservedAmount  `json:"amounts,omitempty"`
	NativePresence     map[string]FieldValueState `json:"native_presence,omitempty"`
	CustomCells        map[string]ObservedCell    `json:"custom_cells,omitempty"`
	AllowMask          map[string]bool            `json:"allow_mask,omitempty"`
}

// Binding is created ONLY at StageFirst when PriorObservation.HasFirstRead is
// false. Every later stage MUST receive a verified Binding matching version,
// digest, row count, bijection, and attempt; missing or mismatched Binding fails.
type Binding struct {
	ProtocolVersion int64         `json:"protocol_version"`
	MappingVersion  string        `json:"mapping_version"`
	Attempt         int64         `json:"attempt"`
	RemoteOrd       int64         `json:"remote_ord"`
	RowCount        int           `json:"row_count"`
	IndexToRowID    map[int]int64 `json:"index_to_row_id"`
	RowIDToIndex    map[int64]int `json:"row_id_to_index"`
	Digest          string        `json:"digest"`
}

// WriteDeny is monotonically non-shrinking across receipt and all detail reads.
type WriteDeny struct {
	ByRowID        map[int64]map[string]bool `json:"by_row_id,omitempty"`
	GlobalKeys     map[string]bool           `json:"global_keys,omitempty"`
	BlockAllWrites bool                      `json:"block_all_writes,omitempty"`
	Reasons        map[string]string         `json:"reasons,omitempty"`
}

type Deny = WriteDeny

type ObservationWarning struct {
	Code          string `json:"code"`
	RowID         int64  `json:"row_id,omitempty"`
	SnapshotIndex int    `json:"snapshot_index"`
	FieldKey      string `json:"field_key,omitempty"`
	Message       string `json:"message"`
}

type ObservationBlocker struct {
	Code          string `json:"code"`
	FatalFreeze   bool   `json:"fatal_freeze"`
	RowID         int64  `json:"row_id,omitempty"`
	SnapshotIndex int    `json:"snapshot_index"`
	FieldKey      string `json:"field_key,omitempty"`
	Message       string `json:"message"`
}

type CellDelta struct {
	RowID         int64           `json:"row_id"`
	SnapshotIndex int             `json:"snapshot_index"`
	FieldKey      string          `json:"field_key"`
	BeforeState   FieldValueState `json:"before_state"`
	BeforeValue   string          `json:"before_value,omitempty"`
	AfterState    FieldValueState `json:"after_state"`
	AfterValue    string          `json:"after_value,omitempty"`
	Kind          string          `json:"kind"`
}

type ObservationDelta struct {
	FromStage    EvaluateStage `json:"from_stage,omitempty"`
	ToStage      EvaluateStage `json:"to_stage"`
	FromDigest   string        `json:"from_digest,omitempty"`
	Cells        []CellDelta   `json:"cells,omitempty"`
	NativeDrifts []string      `json:"native_drifts,omitempty"`
	HasChanges   bool          `json:"has_changes"`
	HasConflicts bool          `json:"has_conflicts"`
}

type Delta = ObservationDelta

type PriorObservation struct {
	HasFirstRead      bool                        `json:"has_first_read"`
	Stage             EvaluateStage               `json:"stage,omitempty"`
	ObservationSeq    int64                       `json:"observation_seq,omitempty"`
	ObservationDigest string                      `json:"observation_digest,omitempty"`
	Binding           *Binding                    `json:"binding,omitempty"`
	FirstReadRows     map[int64]ObservedRow       `json:"first_read_rows,omitempty"`
	LatestRows        map[int64]ObservedRow       `json:"latest_rows,omitempty"`
	Deny              WriteDeny                   `json:"deny"`
	LockedCells       map[int64]map[string]string `json:"locked_cells,omitempty"`
	PriorBlockers     []ObservationBlocker        `json:"prior_blockers,omitempty"`
	SentSubset        map[int64]map[string]string `json:"sent_subset,omitempty"`
}

type Prior = PriorObservation

type Observation struct {
	Stage            EvaluateStage        `json:"stage"`
	Endpoint         ContractEndpointKind `json:"endpoint"`
	RequestDigest    string               `json:"request_digest,omitempty"`
	RawDigest        string               `json:"raw_digest,omitempty"`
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
	PrevDigest       string               `json:"prev_digest,omitempty"`
	Digest           string               `json:"digest"`
}

// ContractEvaluator defines the sole pure evaluation entry point.
// Ownership: Main-Unit Line in internal/sales/contract_native.go.
// Canonical package-level function to implement:
//
//	func EvaluateContract(stage EvaluateStage, frozenIntent FrozenIntent, wire Wire, prior *PriorObservation) Observation
//
// Callers must pass only FrozenIntent + Wire + Prior; passing separate untyped maps is forbidden.
type ContractEvaluator interface {
	Evaluate(stage EvaluateStage, frozenIntent FrozenIntent, wire Wire, prior *PriorObservation) Observation
}

type EvaluateFunc func(stage EvaluateStage, frozenIntent FrozenIntent, wire Wire, prior *PriorObservation) Observation

type DetailPatchRow struct {
	RowID         int64             `json:"row_id"`
	SnapshotIndex int               `json:"snapshot_index"`
	Fields        map[string]string `json:"fields"`
}

type DetailPatchPlan struct {
	RemoteOrd                int64                       `json:"remote_ord"`
	BindingDigest            string                      `json:"binding_digest"`
	PreSendObservationDigest string                      `json:"pre_send_observation_digest"`
	Rows                     []DetailPatchRow            `json:"rows,omitempty"`
	RequestBody              Object                      `json:"-"`
	EffectiveSubset          map[int64]map[string]string `json:"effective_subset,omitempty"`
	Skip                     bool                        `json:"skip"`
	Warnings                 []ObservationWarning        `json:"warnings,omitempty"`
	Blockers                 []ObservationBlocker        `json:"blockers,omitempty"`
}

type DetailPatchReceiptResult struct {
	Saved        bool                 `json:"saved"`
	Uncertain    bool                 `json:"uncertain"`
	SkippedNotes []string             `json:"skipped_notes,omitempty"`
	Warnings     []ObservationWarning `json:"warnings,omitempty"`
	Blockers     []ObservationBlocker `json:"blockers,omitempty"`
}

// ContractPatchCodec defines the pure request-builder and receipt-interpreter
// contract for detail-fields patching.
// Ownership: Main-Unit Line in internal/sales/contract_patch.go.
// Canonical package-level pure functions to implement (zero HTTP, zero SQL):
//
//	func BuildDetailPatchRequest(frozenIntent FrozenIntent, preSend Observation, prior *PriorObservation) DetailPatchPlan
//	func InterpretDetailPatchReceipt(frozenIntent FrozenIntent, plan DetailPatchPlan, wire Wire) DetailPatchReceiptResult
//
// Network execution (ReadEnvelope) and transactional consumption (ConsumeWrite)
// are wired exclusively by the Integrator.
type ContractPatchCodec interface {
	BuildDetailPatchRequest(frozenIntent FrozenIntent, preSend Observation, prior *PriorObservation) DetailPatchPlan
	InterpretDetailPatchReceipt(frozenIntent FrozenIntent, plan DetailPatchPlan, wire Wire) DetailPatchReceiptResult
}

type BuildDetailPatchRequestFunc func(frozenIntent FrozenIntent, preSend Observation, prior *PriorObservation) DetailPatchPlan
type InterpretDetailPatchReceiptFunc func(frozenIntent FrozenIntent, plan DetailPatchPlan, wire Wire) DetailPatchReceiptResult

type LeaseBoundary struct {
	OrderID          string `json:"order_id"`
	Instance         string `json:"instance"`
	ReturnRevision   int64  `json:"return_revision"`
	LeaseToken       string `json:"lease_token,omitempty"`
	LeaseGeneration  int64  `json:"lease_generation"`
	LeaseUntilMS     int64  `json:"lease_until_ms,omitempty"`
	ClaimRevision    int64  `json:"claim_revision"`
	MappingVersion   string `json:"mapping_version"`
	SnapshotDigest   string `json:"snapshot_digest"`
	PayloadDigest    string `json:"payload_digest"`
	AddRequestDigest string `json:"add_request_digest,omitempty"`
	CandidateOrd     int64  `json:"candidate_ord,omitempty"`
	RemoteOrd        int64  `json:"remote_ord,omitempty"`
	Attempt          int64  `json:"attempt"`
	Actor            string `json:"actor,omitempty"`
}

type BeginObservationRequest struct {
	Boundary      LeaseBoundary        `json:"boundary"`
	Stage         EvaluateStage        `json:"stage"`
	Endpoint      ContractEndpointKind `json:"endpoint"`
	RequestDigest string               `json:"request_digest,omitempty"`
}

type BeginObservationReceipt struct {
	Boundary            LeaseBoundary `json:"boundary"`
	ObservationID       string        `json:"observation_id"`
	ObservationSeq      int64         `json:"observation_seq"`
	FirstReadTransition bool          `json:"first_read_transition"`
}

type CommitObservationRequest struct {
	Boundary       LeaseBoundary `json:"boundary"`
	ObservationID  string        `json:"observation_id"`
	ObservationSeq int64         `json:"observation_seq"`
	Observation    Observation   `json:"observation"`
	AddEvidence    string        `json:"add_evidence,omitempty"`
	CandidateOrd   int64         `json:"candidate_ord,omitempty"`
	RemoteOrd      int64         `json:"remote_ord,omitempty"`
	FreezeConflict bool          `json:"freeze_conflict,omitempty"`
	ConflictReason string        `json:"conflict_reason,omitempty"`
	ConflictDetail string        `json:"conflict_detail,omitempty"`
}

type CommitObservationReceipt struct {
	Boundary          LeaseBoundary `json:"boundary"`
	ObservationSeq    int64         `json:"observation_seq"`
	ObservationDigest string        `json:"observation_digest"`
	PlanGeneration    int64         `json:"plan_generation,omitempty"`
	PlanDigest        string        `json:"plan_digest,omitempty"`
	Frozen            bool          `json:"frozen"`
}

type WriteKind string

const (
	WriteKindAdd         WriteKind = "add"
	WriteKindDetailPost  WriteKind = "detail_post"
	WriteKindShippingPut WriteKind = "shipping_put"
)

type ConsumeWriteRequest struct {
	Boundary                      LeaseBoundary               `json:"boundary"`
	Kind                          WriteKind                   `json:"kind"`
	ObservationID                 string                      `json:"observation_id,omitempty"`
	ObservationSeq                int64                       `json:"observation_seq,omitempty"`
	PlanGeneration                int64                       `json:"plan_generation,omitempty"`
	PlanDigest                    string                      `json:"plan_digest,omitempty"`
	RequestDigest                 string                      `json:"request_digest"`
	EffectiveSubset               map[int64]map[string]string `json:"effective_subset,omitempty"`
	ShippingTarget                *ShippingTargetIntent       `json:"shipping_target,omitempty"`
	RequireExclusiveOrConditional bool                        `json:"require_exclusive_or_conditional"`
}

type ConsumeWriteReceipt struct {
	Boundary     LeaseBoundary `json:"boundary"`
	Kind         WriteKind     `json:"kind"`
	Attempt      int64         `json:"attempt"`
	Granted      bool          `json:"granted"`
	LedgerDigest string        `json:"ledger_digest"`
}

type AttachVerifiedRequest struct {
	Boundary               LeaseBoundary        `json:"boundary"`
	User                   Identity             `json:"-"`
	ApproveRevision        *int64               `json:"approve_revision,omitempty"`
	ContractNumber         string               `json:"contract_number"`
	RemoteOrd              int64                `json:"remote_ord"`
	FinalObservationSeq    int64                `json:"final_observation_seq"`
	FinalObservationDigest string               `json:"final_observation_digest"`
	BindingDigest          string               `json:"binding_digest"`
	ShippingVerified       bool                 `json:"shipping_verified"`
	ExpectedRebateCents    int64                `json:"expected_rebate_cents"`
	Notes                  []ObservationWarning `json:"notes,omitempty"`
	DirectCreate           bool                 `json:"direct_create,omitempty"`
}

type AttachVerifiedResult struct {
	Order                 Object `json:"order"`
	AlreadyAttached       bool   `json:"already_attached"`
	ApprovedEventInserted bool   `json:"approved_event_inserted"`
	RebateVerified        bool   `json:"rebate_verified"`
}

// ContractObservationStore defines the four persistence primitives mandated by
// the contract pipeline.
// Ownership:
//   - Address & Persistence Line: BeginObservation, CommitObservation,
//     ConsumeWrite, and transactional AttachVerified core in contract_observation.go,
//     contract_detail_recovery.go, contract_recovery.go, shipping_recovery.go.
//   - Integrator: final wiring into contract_submit.go and DB migrations.
type ContractObservationStore interface {
	BeginObservation(ctx context.Context, req BeginObservationRequest) (BeginObservationReceipt, error)
	CommitObservation(ctx context.Context, req CommitObservationRequest) (CommitObservationReceipt, error)
	ConsumeWrite(ctx context.Context, req ConsumeWriteRequest) (ConsumeWriteReceipt, error)
	AttachVerified(ctx context.Context, req AttachVerifiedRequest) (AttachVerifiedResult, error)
}
