package sales

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strconv"
	"strings"
)

type contractEvaluator struct{}

var _ ContractEvaluator = contractEvaluator{}

func (contractEvaluator) Evaluate(stage EvaluateStage, frozenIntent FrozenIntent, wire Wire, prior *PriorObservation) Observation {
	return EvaluateContract(stage, frozenIntent, wire, prior)
}

var knownDetailRowAmountKeys = []string{
	"money1", "Money1",
	"MoneyAfterTax", "moneyAfterTax",
	"TaxMoney", "taxMoney",
	"TotalMoney", "totalMoney",
	"SumMoney", "sumMoney",
	"Amount", "amount",
	"RowMoney", "rowMoney",
}

func newWriteDeny() WriteDeny {
	return WriteDeny{
		ByRowID:    map[int64]map[string]bool{},
		GlobalKeys: map[string]bool{},
		Reasons:    map[string]string{},
	}
}

func cloneWriteDeny(src WriteDeny) WriteDeny {
	dst := newWriteDeny()
	dst.BlockAllWrites = src.BlockAllWrites
	for rowID, keys := range src.ByRowID {
		if len(keys) == 0 {
			continue
		}
		dst.ByRowID[rowID] = maps.Clone(keys)
	}
	for key, denied := range src.GlobalKeys {
		if denied {
			dst.GlobalKeys[key] = true
		}
	}
	for key, reason := range src.Reasons {
		dst.Reasons[key] = reason
	}
	return dst
}

// MergeWriteDeny monotonically unions two WriteDeny sets so denials never shrink.
func MergeWriteDeny(base, extra WriteDeny) WriteDeny {
	merged := cloneWriteDeny(base)
	if extra.BlockAllWrites {
		merged.BlockAllWrites = true
	}
	for rowID, keys := range extra.ByRowID {
		if len(keys) == 0 {
			continue
		}
		if merged.ByRowID[rowID] == nil {
			merged.ByRowID[rowID] = map[string]bool{}
		}
		for key, denied := range keys {
			if denied {
				merged.ByRowID[rowID][key] = true
			}
		}
	}
	for key, denied := range extra.GlobalKeys {
		if denied {
			merged.GlobalKeys[key] = true
		}
	}
	for key, reason := range extra.Reasons {
		if _, exists := merged.Reasons[key]; !exists {
			merged.Reasons[key] = reason
		}
	}
	return merged
}

func (d *WriteDeny) denyCell(rowID int64, key, reason string) {
	if d.ByRowID == nil {
		d.ByRowID = map[int64]map[string]bool{}
	}
	if d.ByRowID[rowID] == nil {
		d.ByRowID[rowID] = map[string]bool{}
	}
	d.ByRowID[rowID][key] = true
	if reason != "" {
		if d.Reasons == nil {
			d.Reasons = map[string]string{}
		}
		rkey := fmt.Sprintf("row:%d:%s", rowID, key)
		if _, exists := d.Reasons[rkey]; !exists {
			d.Reasons[rkey] = reason
		}
	}
}

func (d *WriteDeny) denyGlobalKey(key, reason string) {
	if d.GlobalKeys == nil {
		d.GlobalKeys = map[string]bool{}
	}
	d.GlobalKeys[key] = true
	if reason != "" {
		if d.Reasons == nil {
			d.Reasons = map[string]string{}
		}
		rkey := "global:" + key
		if _, exists := d.Reasons[rkey]; !exists {
			d.Reasons[rkey] = reason
		}
	}
}

func (d *WriteDeny) isDenied(rowID int64, key string) bool {
	if d.BlockAllWrites {
		return true
	}
	if d.GlobalKeys[key] {
		return true
	}
	return d.ByRowID[rowID][key]
}

func cloneObservedRow(row ObservedRow) ObservedRow {
	copied := row
	if row.Amounts != nil {
		copied.Amounts = maps.Clone(row.Amounts)
	}
	if row.NativePresence != nil {
		copied.NativePresence = maps.Clone(row.NativePresence)
	}
	if row.CustomCells != nil {
		copied.CustomCells = maps.Clone(row.CustomCells)
	}
	if row.AllowMask != nil {
		copied.AllowMask = maps.Clone(row.AllowMask)
	}
	copied.OriginalFields = maps.Clone(row.OriginalFields)
	return copied
}

func cloneBinding(b *Binding) *Binding {
	if b == nil {
		return nil
	}
	copied := *b
	if b.IndexToRowID != nil {
		copied.IndexToRowID = maps.Clone(b.IndexToRowID)
	}
	if b.RowIDToIndex != nil {
		copied.RowIDToIndex = maps.Clone(b.RowIDToIndex)
	}
	return &copied
}

// ComputeBindingDigest returns the canonical SHA-256 digest of a Binding.
func ComputeBindingDigest(b Binding) string {
	type pair struct {
		Idx   int   `json:"i"`
		RowID int64 `json:"r"`
	}
	pairs := make([]pair, 0, len(b.IndexToRowID))
	for idx, rowID := range b.IndexToRowID {
		pairs = append(pairs, pair{Idx: idx, RowID: rowID})
	}
	slices.SortFunc(pairs, func(a, b pair) int {
		return cmp.Compare(a.Idx, b.Idx)
	})
	canonical := struct {
		ProtocolVersion int64  `json:"protocol_version"`
		MappingVersion  string `json:"mapping_version"`
		Attempt         int64  `json:"attempt"`
		RemoteOrd       int64  `json:"remote_ord"`
		RowCount        int    `json:"row_count"`
		Pairs           []pair `json:"pairs"`
	}{
		ProtocolVersion: b.ProtocolVersion,
		MappingVersion:  b.MappingVersion,
		Attempt:         b.Attempt,
		RemoteOrd:       b.RemoteOrd,
		RowCount:        b.RowCount,
		Pairs:           pairs,
	}
	encoded, _ := json.Marshal(canonical)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// VerifyBinding validates version, mapping version, attempt, remote ord, row count,
// strict bijection, and SHA-256 digest of a Binding against FrozenIntent.
func VerifyBinding(b *Binding, intent FrozenIntent) error {
	if b == nil {
		return fmt.Errorf("缺少首读行绑定基线")
	}
	if b.ProtocolVersion != intent.ProtocolVersion {
		return fmt.Errorf("行绑定协议版本不一致（基线 %d，期望 %d）", b.ProtocolVersion, intent.ProtocolVersion)
	}
	if b.MappingVersion != intent.MappingVersion {
		return fmt.Errorf("行绑定映射版本不一致（基线 %q，期望 %q）", b.MappingVersion, intent.MappingVersion)
	}
	if b.Attempt != intent.Attempt {
		return fmt.Errorf("行绑定尝试号不一致（基线 %d，期望 %d）", b.Attempt, intent.Attempt)
	}
	expectedOrd := intent.ExpectedRemoteOrd
	if expectedOrd <= 0 {
		expectedOrd = intent.CandidateOrd
	}
	if expectedOrd > 0 && b.RemoteOrd != expectedOrd {
		return fmt.Errorf("行绑定远端合同 ID 不一致（基线 %d，期望 %d）", b.RemoteOrd, expectedOrd)
	}
	if b.RowCount != len(intent.Lines) {
		return fmt.Errorf("行绑定行数不一致（基线 %d，期望 %d）", b.RowCount, len(intent.Lines))
	}
	if len(b.IndexToRowID) != b.RowCount || len(b.RowIDToIndex) != b.RowCount {
		return fmt.Errorf("行绑定双射映射长度不一致")
	}
	for idx := 0; idx < b.RowCount; idx++ {
		rowID, ok := b.IndexToRowID[idx]
		if !ok || rowID <= 0 {
			return fmt.Errorf("行绑定缺少快照行 %d 的正整数远端行 ID", idx)
		}
		backIdx, ok := b.RowIDToIndex[rowID]
		if !ok || backIdx != idx {
			return fmt.Errorf("行绑定双射破坏（快照行 %d ↔ 远端行 %d）", idx, rowID)
		}
	}
	if b.Digest == "" || b.Digest != ComputeBindingDigest(*b) {
		return fmt.Errorf("行绑定摘要校验失败或已被篡改")
	}
	return nil
}

func isSHA256Hex(value string) bool {
	if len(value) != 64 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func stageRank(stage EvaluateStage) int {
	switch stage {
	case StageReceipt:
		return 0
	case StageFirst:
		return 1
	case StagePrePatch:
		return 2
	case StagePostPatch:
		return 3
	case StagePreAddress:
		return 4
	case StageFinal:
		return 5
	default:
		return -1
	}
}

func expectedEndpointForStage(stage EvaluateStage) ContractEndpointKind {
	switch stage {
	case StageReceipt:
		return ContractEndpointAdd
	case StageFirst, StagePrePatch, StagePostPatch, StagePreAddress, StageFinal:
		return ContractEndpointDetail
	default:
		return ""
	}
}

// validateFrozenIntent validates structural, positional, and wide-integer
// arithmetic invariants of FrozenIntent. Shared by pre-add validation
// (contract_submit.go) and every EvaluateContract call.
func validateFrozenIntent(intent FrozenIntent) []ObservationBlocker {
	var blockers []ObservationBlocker
	addBlock := func(code string, idx int, fieldKey, msg string) {
		blockers = append(blockers, ObservationBlocker{
			Code:          code,
			FatalFreeze:   true,
			SnapshotIndex: idx,
			FieldKey:      fieldKey,
			Message:       msg,
		})
	}
	if strings.TrimSpace(intent.Header.HTId) == "" {
		addBlock("intent_htid_empty", -1, "HTId", "冻结意图缺少合同编号 HTId")
	}
	if strings.TrimSpace(cmp.Or(intent.Customer.CustomerName, intent.Header.CompanyName)) == "" {
		addBlock("intent_company_name_empty", -1, "CompanyName", "冻结意图缺少客户名称")
	}
	if intent.Header.ExtrasCents != 0 {
		addBlock("intent_extras_forbidden", -1, "Extras", "运费须单列自定义字段，禁止冻结非零 Extras")
	}
	if intent.Header.TotalCents < 0 || intent.Header.DiscountCents < 0 || intent.Header.FreightCents < 0 {
		addBlock("intent_header_negative", -1, "Money1", "冻结意图合同头金额、优惠或运费为负")
	}
	for _, desc := range intent.FieldTable.RowCustomFields {
		if customFieldWireKey(desc) == contractBase || desc.SendKey == contractBase {
			addBlock("intent_4637_forbidden", -1, contractBase, "冻结意图禁止包含已取消的 4637 字段")
		}
	}
	if len(intent.Lines) == 0 {
		addBlock("intent_lines_empty", -1, "contractlist", "冻结意图缺少明细行")
		return blockers
	}
	seenIndex := make(map[int]bool, len(intent.Lines))
	sumDiscount := new(big.Int)
	sumNet := new(big.Int)
	for i, line := range intent.Lines {
		if line.SnapshotIndex != i || seenIndex[line.SnapshotIndex] {
			addBlock("intent_line_index_invalid", i, "snapshot_index", fmt.Sprintf("冻结意图第 %d 行位置索引 %d 非唯一连续", i, line.SnapshotIndex))
		}
		seenIndex[line.SnapshotIndex] = true
		if strings.TrimSpace(line.Code) == "" {
			addBlock("intent_line_code_empty", i, "ProductCode", fmt.Sprintf("冻结意图第 %d 行缺少商品编号", i+1))
		}
		if strings.TrimSpace(line.UnitName) == "" {
			addBlock("intent_line_unit_empty", i, "UnitName", fmt.Sprintf("冻结意图第 %d 行缺少单位名称", i+1))
		}
		if line.QuantityHundredths <= 0 {
			addBlock("intent_line_quantity_invalid", i, "num1", fmt.Sprintf("冻结意图第 %d 行主单位数量非正（%d）", i+1, line.QuantityHundredths))
		}
		if line.PriceCents < 0 {
			addBlock("intent_line_price_negative", i, "priceAfterTax", fmt.Sprintf("冻结意图第 %d 行单价为负（%d）", i+1, line.PriceCents))
		}
		if line.LocalIsGift {
			if line.PriceCents != 0 {
				addBlock("intent_gift_nonzero_price", i, "priceAfterTax", fmt.Sprintf("冻结意图第 %d 赠品行单价必须为零", i+1))
			}
			if line.DiscountCents != 0 {
				addBlock("intent_gift_nonzero_discount", i, "concessions", fmt.Sprintf("冻结意图第 %d 赠品行优惠必须为零", i+1))
			}
		} else if business := strings.TrimSpace(line.TargetBusinessType); line.PriceCents == 0 && (business == "" || business == line.NormalBusinessType || (line.NormalBusinessType == "" && business == "正常")) {
			addBlock("intent_normal_zero_price", i, "priceAfterTax", fmt.Sprintf("冻结意图第 %d 正常行单价必须为正", i+1))
		}
		if _, has4637 := line.TargetFields[contractBase]; has4637 {
			addBlock("intent_4637_forbidden", i, contractBase, "冻结意图明细目标禁止包含已取消的 4637 字段")
		}
		gross, ok := computeLineGrossCents(line.QuantityHundredths, line.PriceCents)
		if !ok {
			addBlock("intent_line_gross_overflow", i, "gross", fmt.Sprintf("冻结意图第 %d 行宽整数毛额溢出", i+1))
			continue
		}
		if line.GrossCents != gross {
			addBlock("intent_line_gross_mismatch", i, "gross", fmt.Sprintf("冻结意图第 %d 行毛额(%d)与数量×单价换算值(%d)不一致", i+1, line.GrossCents, gross))
		}
		if line.DiscountCents < 0 || line.DiscountCents > gross {
			addBlock("intent_line_discount_out_of_range", i, "concessions", fmt.Sprintf("冻结意图第 %d 行优惠(%d)超出合法区间 [0, %d]", i+1, line.DiscountCents, gross))
		}
		expectedNet := gross - line.DiscountCents
		if line.NetCents != expectedNet {
			addBlock("intent_line_net_mismatch", i, "net", fmt.Sprintf("冻结意图第 %d 行净额(%d)与毛额−优惠(%d)不一致", i+1, line.NetCents, expectedNet))
		}
		sumDiscount.Add(sumDiscount, big.NewInt(line.DiscountCents))
		sumNet.Add(sumNet, big.NewInt(expectedNet))
	}
	if !sumDiscount.IsInt64() || sumDiscount.Int64() != intent.Header.DiscountCents {
		addBlock("intent_discount_sum_mismatch", -1, "concessions", fmt.Sprintf("冻结意图明细优惠合计(%s)与合同头优惠(%d)不一致", sumDiscount.String(), intent.Header.DiscountCents))
	}
	if !sumNet.IsInt64() || sumNet.Int64() != intent.Header.TotalCents {
		addBlock("intent_total_sum_mismatch", -1, "Money1", fmt.Sprintf("冻结意图明细净额合计(%s)与合同头应收总额(%d)不一致", sumNet.String(), intent.Header.TotalCents))
	}
	return blockers
}

func verifyPriorRowMapDomain(binding *Binding, rows map[int64]ObservedRow, label string) error {
	if binding == nil {
		return fmt.Errorf("%s 缺少行绑定基线", label)
	}
	if len(rows) != binding.RowCount {
		return fmt.Errorf("%s 行数（%d）与绑定行集大小（%d）不一致", label, len(rows), binding.RowCount)
	}
	for rowID, expectedIdx := range binding.RowIDToIndex {
		row, ok := rows[rowID]
		if !ok {
			return fmt.Errorf("%s 缺少绑定行 ID %d", label, rowID)
		}
		if row.RowID != rowID {
			return fmt.Errorf("%s 键 %d 与行内 RowID(%d) 不一致", label, rowID, row.RowID)
		}
		if row.SnapshotIndex != expectedIdx {
			return fmt.Errorf("%s 行 %d 快照位置(%d)与绑定位置(%d)不一致", label, rowID, row.SnapshotIndex, expectedIdx)
		}
	}
	return nil
}

// ComputeObservationDigest returns the canonical SHA-256 digest of an Observation.
func ComputeObservationDigest(obs Observation) string {
	copied := obs
	copied.Digest = ""
	if len(copied.Rows) > 0 {
		copied.Rows = make([]ObservedRow, len(obs.Rows))
		for i, row := range obs.Rows {
			copied.Rows[i] = cloneObservedRow(row)
		}
		slices.SortFunc(copied.Rows, func(a, b ObservedRow) int {
			if c := cmp.Compare(a.SnapshotIndex, b.SnapshotIndex); c != 0 {
				return c
			}
			return cmp.Compare(a.RowID, b.RowID)
		})
	}
	encoded, _ := json.Marshal(copied)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// BuildPriorObservation advances PriorObservation monotonically from an Observation.
// First-read Binding and FirstReadRows are immutable once established.
// Deny, LockedCells, and fatal PriorBlockers are strictly monotonic.
func BuildPriorObservation(prev *PriorObservation, obs Observation, sentSubset map[int64]map[string]string) PriorObservation {
	var next PriorObservation
	if prev != nil {
		next.HasFirstRead = prev.HasFirstRead
		next.ObservationSeq = prev.ObservationSeq
		next.Binding = cloneBinding(prev.Binding)
		if len(prev.FirstReadRows) > 0 {
			next.FirstReadRows = make(map[int64]ObservedRow, len(prev.FirstReadRows))
			for rowID, row := range prev.FirstReadRows {
				next.FirstReadRows[rowID] = cloneObservedRow(row)
			}
		}
		if len(prev.LatestRows) > 0 {
			next.LatestRows = make(map[int64]ObservedRow, len(prev.LatestRows))
			for rowID, row := range prev.LatestRows {
				next.LatestRows[rowID] = cloneObservedRow(row)
			}
		}
		next.Deny = cloneWriteDeny(prev.Deny)
		if len(prev.LockedCells) > 0 {
			next.LockedCells = make(map[int64]map[string]string, len(prev.LockedCells))
			for rowID, cells := range prev.LockedCells {
				next.LockedCells[rowID] = maps.Clone(cells)
			}
		}
		next.PriorBlockers = slices.Clone(prev.PriorBlockers)
		if len(prev.SentSubset) > 0 {
			next.SentSubset = make(map[int64]map[string]string, len(prev.SentSubset))
			for rowID, fields := range prev.SentSubset {
				next.SentSubset[rowID] = maps.Clone(fields)
			}
		}
	} else {
		next.Deny = newWriteDeny()
	}

	next.Stage = obs.Stage
	next.ObservationSeq++
	next.ObservationDigest = obs.Digest
	next.Deny = MergeWriteDeny(next.Deny, obs.Deny)

	if !next.HasFirstRead && obs.Stage == StageFirst && obs.Binding != nil && len(obs.Rows) > 0 {
		next.HasFirstRead = true
		next.Binding = cloneBinding(obs.Binding)
		next.FirstReadRows = make(map[int64]ObservedRow, len(obs.Rows))
		for _, row := range obs.Rows {
			next.FirstReadRows[row.RowID] = cloneObservedRow(row)
		}
	}

	if len(obs.Rows) > 0 {
		next.LatestRows = make(map[int64]ObservedRow, len(obs.Rows))
		for _, row := range obs.Rows {
			rowKey := row.RowID
			if obs.Stage == StageReceipt && rowKey <= 0 && row.SnapshotIndex >= 0 {
				rowKey = -(int64(row.SnapshotIndex) + 1)
			}
			next.LatestRows[rowKey] = cloneObservedRow(row)
			for key, cell := range row.CustomCells {
				if cell.Locked && cell.State == FieldStateValid && cell.Value != "" {
					if next.LockedCells == nil {
						next.LockedCells = map[int64]map[string]string{}
					}
					if next.LockedCells[rowKey] == nil {
						next.LockedCells[rowKey] = map[string]string{}
					}
					if _, exists := next.LockedCells[rowKey][key]; !exists {
						next.LockedCells[rowKey][key] = cell.Value
					}
				}
			}
		}
		if obs.Stage == StageFirst && obs.Binding != nil && len(next.LockedCells) > 0 {
			for k := range next.LockedCells {
				if k <= 0 {
					delete(next.LockedCells, k)
				}
			}
		}
	}

	for _, blocker := range obs.Blockers {
		if !blocker.FatalFreeze {
			continue
		}
		exists := slices.ContainsFunc(next.PriorBlockers, func(existing ObservationBlocker) bool {
			return existing.Code == blocker.Code && existing.RowID == blocker.RowID && existing.FieldKey == blocker.FieldKey && existing.Message == blocker.Message
		})
		if !exists {
			next.PriorBlockers = append(next.PriorBlockers, blocker)
		}
	}

	for rowID, fields := range sentSubset {
		if len(fields) == 0 {
			continue
		}
		if next.SentSubset == nil {
			next.SentSubset = map[int64]map[string]string{}
		}
		if next.SentSubset[rowID] == nil {
			next.SentSubset[rowID] = map[string]string{}
		}
		for key, val := range fields {
			next.SentSubset[rowID][key] = val
		}
	}
	return next
}

// BuildEndpointFieldTable builds the single EndpointFieldTable driving both
// expected field generation and observed field extraction. Never includes 4637.
func BuildEndpointFieldTable(writeCfg, headersCfg, fieldsCfg, policyCfg Object) EndpointFieldTable {
	table := EndpointFieldTable{
		DetailUnitKey:      "UnitName",
		DetailPriceKey:     "priceAfterTax",
		DetailTotalKey:     "Money1",
		DetailDiscountKey:  "concessions",
		DetailTaxRateKey:   "TaxRate",
		RowAmountSemantics: map[string]EndpointAmountSemantics{},
	}
	if writeCfg != nil {
		if v := strings.TrimSpace(Str(writeCfg["detail_unit"])); v != "" {
			table.DetailUnitKey = v
		}
		if v := strings.TrimSpace(Str(writeCfg["detail_price"])); v != "" {
			table.DetailPriceKey = v
		}
		if v := strings.TrimSpace(Str(writeCfg["detail_total"])); v != "" {
			table.DetailTotalKey = v
		}
		if v := strings.TrimSpace(Str(writeCfg["detail_discount"])); v != "" {
			table.DetailDiscountKey = v
		}
		if v := strings.TrimSpace(Str(writeCfg["detail_tax_rate"])); v != "" {
			table.DetailTaxRateKey = v
		}
	}

	for _, field := range contractHeaders {
		sendKey := strings.TrimSpace(Str(headersCfg[field.key]))
		if sendKey == "" {
			continue
		}
		aliases := []string{sendKey}
		if alias, ok := contractAliases[sendKey]; ok && alias != sendKey {
			aliases = append([]string{alias}, aliases...)
		}
		table.HeaderFields = append(table.HeaderFields, EndpointFieldDescriptor{
			LogicalKey:  field.key,
			Label:       field.label,
			WireAliases: aliases,
			SendKey:     sendKey,
			Kind:        FieldKindText,
		})
	}

	if policyCfg != nil {
		for _, spec := range []struct {
			key   string
			label string
			kind  FieldValueKind
		}{
			{"rebate_amount", "返利金额", FieldKindFixed2},
			{"gift_summary", "搭赠摘要", FieldKindText},
			{"freight_amount", "运费参考", FieldKindFixed2},
			{"freight_mode", "运费承担方式", FieldKindText},
		} {
			sendKey := strings.TrimSpace(Str(policyCfg[spec.key]))
			if sendKey == "" {
				continue
			}
			aliases := []string{sendKey}
			if alias := contractAliases[sendKey]; spec.key == "freight_amount" && alias != "" && alias != sendKey {
				aliases = append(aliases, alias)
			}
			table.PolicyFields = append(table.PolicyFields, EndpointFieldDescriptor{
				LogicalKey:  spec.key,
				Label:       spec.label,
				WireAliases: aliases,
				SendKey:     sendKey,
				Kind:        spec.kind,
			})
		}
	}

	for _, field := range contractStrict {
		sendKey := strings.TrimSpace(Str(fieldsCfg[field.key]))
		if sendKey == "" || sendKey == contractBase {
			continue
		}
		aliases := []string{sendKey}
		if alias, ok := contractAliases[sendKey]; ok && alias != sendKey {
			aliases = append([]string{alias}, aliases...)
		}
		kind := FieldKindText
		switch field.key {
		case "points":
			kind = FieldKindInt
		case "auxiliary_unit":
			kind = FieldKindNumericCol
		case "auxiliary_quantity":
			kind = FieldKindNumericCol
		}
		table.RowNativeFields = append(table.RowNativeFields, EndpointFieldDescriptor{
			LogicalKey:  field.key,
			Label:       field.label,
			WireAliases: aliases,
			SendKey:     sendKey,
			Kind:        kind,
		})
	}

	bizKey := strings.TrimSpace(Str(fieldsCfg["business_type"]))
	if bizKey != "" && bizKey != contractBase {
		table.BusinessTypeKey = bizKey
	}
	discKey := strings.TrimSpace(Str(fieldsCfg["discount_policy"]))
	if discKey != "" && discKey != contractBase {
		table.DiscountPolicyKey = discKey
	}
	bridgePatchReady := bizKey == contractBusiness
	for index := range table.RowNativeFields {
		if table.RowNativeFields[index].LogicalKey == "auxiliary_unit" || table.RowNativeFields[index].LogicalKey == "auxiliary_quantity" {
			table.RowNativeFields[index].Patchable = bridgePatchReady
		}
	}

	for _, field := range contractAdvisory {
		sendKey := strings.TrimSpace(Str(fieldsCfg[field.key]))
		if sendKey == "" || sendKey == contractBase {
			continue
		}
		kind := FieldKindText
		advisory := true
		splitRequired := false
		switch field.key {
		case "business_type":
			kind = FieldKindCategory
			advisory = false
			splitRequired = true
		case "discount_policy":
			kind = FieldKindText
			advisory = true
			splitRequired = true
		case "freight_unit", "freight_total", "rebate_unit", "rebate_total", "discounted_unit_price", "discounted_total", "receipt_amount":
			kind = FieldKindNumericCol
			advisory = true
		}
		table.RowCustomFields = append(table.RowCustomFields, EndpointFieldDescriptor{
			LogicalKey:    field.key,
			Label:         field.label,
			WireAliases:   []string{sendKey},
			SendKey:       sendKey,
			Kind:          kind,
			Patchable:     bridgePatchReady,
			Advisory:      advisory,
			SplitRequired: splitRequired,
		})
	}

	encoded, _ := json.Marshal(table)
	sum := sha256.Sum256(encoded)
	table.MappingVersion = hex.EncodeToString(sum[:16])
	return table
}

func tableStrictDescriptor(table EndpointFieldTable, logicalKey string) (EndpointFieldDescriptor, bool) {
	for _, desc := range table.RowNativeFields {
		if desc.LogicalKey == logicalKey {
			return desc, true
		}
	}
	return EndpointFieldDescriptor{}, false
}

func customFieldWireKey(desc EndpointFieldDescriptor) string {
	if desc.SendKey != "" {
		return desc.SendKey
	}
	if len(desc.WireAliases) > 0 {
		return desc.WireAliases[0]
	}
	return desc.LogicalKey
}

func lineTargetForCustomField(line FrozenLineIntent, desc EndpointFieldDescriptor) string {
	if desc.LogicalKey == "business_type" {
		return strings.TrimSpace(line.TargetBusinessType)
	}
	key := customFieldWireKey(desc)
	if val, ok := line.TargetFields[key]; ok {
		return strings.TrimSpace(val)
	}
	if val, ok := line.TargetFields[desc.LogicalKey]; ok {
		return strings.TrimSpace(val)
	}
	switch desc.LogicalKey {
	case "auxiliary_unit":
		return strings.TrimSpace(line.AuxiliaryUnit)
	case "auxiliary_quantity":
		return strings.TrimSpace(line.AuxiliaryQuantity)
	}
	return ""
}

// The add and detail-fields endpoints use the auxiliary unit ID. The real
// detail endpoint may return the configured unit display name instead. Map a
// returned name only when it resolves to one unique frozen line target.
func auxiliaryUnitIDByName(intent FrozenIntent, name string) (string, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", false
	}
	var id string
	for _, line := range intent.Lines {
		if strings.TrimSpace(line.AuxiliaryUnitName) != name || strings.TrimSpace(line.AuxiliaryUnit) == "" {
			continue
		}
		if id != "" && id != line.AuxiliaryUnit {
			return "", false
		}
		id = line.AuxiliaryUnit
	}
	return id, id != ""
}

func observedAuxiliaryUnitName(row Object, keys ...string) (string, bool) {
	var value string
	for _, key := range keys {
		raw, ok := row[key]
		if !ok || raw == nil {
			continue
		}
		text, ok := raw.(string)
		if !ok {
			continue
		}
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		if _, state := parseExactFixed(text, 0); state == FieldStateValid || state == FieldStateZero {
			continue
		}
		if value != "" && value != text {
			return "", false
		}
		value = text
	}
	return value, value != ""
}

func isPatchableNativeField(desc EndpointFieldDescriptor) bool {
	return desc.Patchable && (desc.LogicalKey == "auxiliary_unit" || desc.LogicalKey == "auxiliary_quantity")
}

func patchableDetailFields(table EndpointFieldTable) []EndpointFieldDescriptor {
	fields := make([]EndpointFieldDescriptor, 0, len(table.RowCustomFields)+2)
	fields = append(fields, table.RowCustomFields...)
	for _, desc := range table.RowNativeFields {
		if isPatchableNativeField(desc) {
			fields = append(fields, desc)
		}
	}
	return fields
}

func hasPatchableDetailFields(table EndpointFieldTable) bool {
	return len(patchableDetailFields(table)) > 0
}

func isAuxiliaryField(desc EndpointFieldDescriptor) bool {
	return desc.LogicalKey == "auxiliary_unit" || desc.LogicalKey == "auxiliary_quantity"
}

func extractWireDocument(stage EvaluateStage, wire Wire) (doc Object, hasDoc bool, rawDigest string, blocker *ObservationBlocker) {
	if len(wire.Raw) > 0 {
		sum := sha256.Sum256(wire.Raw)
		computed := hex.EncodeToString(sum[:])
		rawDigest = computed
		if wire.RawDigest != "" && (!isSHA256Hex(wire.RawDigest) || wire.RawDigest != computed) {
			return nil, false, computed, &ObservationBlocker{
				Code:          "wire_raw_digest_mismatch",
				FatalFreeze:   true,
				SnapshotIndex: -1,
				Message:       "智邦响应原始字节摘要与调用者给定 RawDigest 不一致，禁止信任",
			}
		}
	} else if wire.RawDigest != "" {
		if !isSHA256Hex(wire.RawDigest) {
			return nil, false, wire.RawDigest, &ObservationBlocker{
				Code:          "wire_raw_digest_invalid",
				FatalFreeze:   true,
				SnapshotIndex: -1,
				Message:       "智邦响应 RawDigest 格式非法",
			}
		}
		rawDigest = wire.RawDigest
	}
	if wire.Truncated {
		return nil, false, rawDigest, &ObservationBlocker{
			Code:          "wire_truncated",
			FatalFreeze:   true,
			SnapshotIndex: -1,
			Message:       "智邦响应报文被截断，禁止推断成功",
		}
	}
	if wire.TransportOutcome != "" && wire.TransportOutcome != TransportOutcomeOK {
		return nil, false, rawDigest, &ObservationBlocker{
			Code:          "wire_transport_" + string(wire.TransportOutcome),
			FatalFreeze:   true,
			SnapshotIndex: -1,
			Message:       fmt.Sprintf("智邦合同传输异常（%s）：%s", wire.TransportOutcome, cmp.Or(wire.ErrMessage, "无法核实响应")),
		}
	}
	if wire.HTTP != 0 && (wire.HTTP < 200 || wire.HTTP >= 300) {
		return nil, false, rawDigest, &ObservationBlocker{
			Code:          "wire_http_status",
			FatalFreeze:   true,
			SnapshotIndex: -1,
			Message:       fmt.Sprintf("智邦合同接口返回非成功 HTTP 状态码 %d", wire.HTTP),
		}
	}

	var root Object
	if len(wire.Raw) > 0 {
		decoded, err := decodeStrictJSONObject(wire.Raw)
		if err != nil {
			return nil, false, rawDigest, &ObservationBlocker{
				Code:          "wire_invalid_raw_json",
				FatalFreeze:   true,
				SnapshotIndex: -1,
				Message:       "智邦原始 JSON 报文校验失败：" + err.Error(),
			}
		}
		root = decoded
	} else if wire.Parsed != nil {
		root = wire.Parsed
	} else {
		return nil, false, rawDigest, &ObservationBlocker{
			Code:          "wire_empty",
			FatalFreeze:   true,
			SnapshotIndex: -1,
			Message:       "智邦响应报文为空，无法核实合同证据",
		}
	}

	// Handle outer Zhibang envelope {Code, Msg, Data} vs already-unwrapped Data object.
	if rawCode, hasCode := root["Code"]; hasCode {
		code, st := parseExactFixed(rawCode, 0)
		if (st != FieldStateValid && st != FieldStateZero) || code != 200 {
			return nil, false, rawDigest, &ObservationBlocker{
				Code:          "wire_envelope_code_error",
				FatalFreeze:   true,
				SnapshotIndex: -1,
				Message:       fmt.Sprintf("智邦响应 Code 非 200（实际 %v）", rawCode),
			}
		}
		rawData, hasData := root["Data"]
		if !hasData || rawData == nil {
			if stage == StageReceipt {
				return Object{}, false, rawDigest, nil
			}
			return nil, false, rawDigest, &ObservationBlocker{
				Code:          "wire_missing_data",
				FatalFreeze:   true,
				SnapshotIndex: -1,
				Message:       "智邦详情响应缺少 Data 对象",
			}
		}
		switch typed := rawData.(type) {
		case Object:
			doc = typed
		case string:
			trimmed := strings.TrimSpace(typed)
			if trimmed == "" {
				if stage == StageReceipt {
					return Object{}, false, rawDigest, nil
				}
				return nil, false, rawDigest, &ObservationBlocker{
					Code:          "wire_empty_data_string",
					FatalFreeze:   true,
					SnapshotIndex: -1,
					Message:       "智邦详情响应 Data 字符串为空",
				}
			}
			nested, err := decodeStrictJSONObject([]byte(trimmed))
			if err != nil {
				return nil, false, rawDigest, &ObservationBlocker{
					Code:          "wire_nested_data_invalid",
					FatalFreeze:   true,
					SnapshotIndex: -1,
					Message:       "智邦响应嵌套 Data JSON 校验失败：" + err.Error(),
				}
			}
			doc = nested
		default:
			if stage == StageReceipt {
				return nil, false, rawDigest, &ObservationBlocker{
					Code:          "wire_receipt_data_invalid",
					FatalFreeze:   true,
					SnapshotIndex: -1,
					Message:       "智邦回执 Data 类型非法",
				}
			}
			return nil, false, rawDigest, &ObservationBlocker{
				Code:          "wire_data_type_invalid",
				FatalFreeze:   true,
				SnapshotIndex: -1,
				Message:       "智邦详情响应 Data 类型不是对象",
			}
		}
		return doc, true, rawDigest, nil
	}
	return root, true, rawDigest, nil
}

func extractRowSlice(doc Object) ([]Object, bool, *ObservationBlocker) {
	var raw any
	var found bool
	for _, key := range []string{"contractlist", "contractList"} {
		val, exists := doc[key]
		if !exists {
			continue
		}
		if found {
			return nil, true, &ObservationBlocker{
				Code:          "rows_alias_conflict",
				FatalFreeze:   true,
				SnapshotIndex: -1,
				FieldKey:      "contractlist",
				Message:       "智邦合同同时返回 contractlist 与 contractList 别名冲突",
			}
		}
		found = true
		raw = val
	}
	if !found {
		return nil, false, nil
	}
	if raw == nil {
		return nil, true, &ObservationBlocker{
			Code:          "rows_null",
			FatalFreeze:   true,
			SnapshotIndex: -1,
			FieldKey:      "contractlist",
			Message:       "智邦合同明细列表为 null",
		}
	}
	if text, ok := raw.(string); ok {
		trimmed := bytes.TrimSpace([]byte(text))
		if err := CheckDuplicateJSONKeys(trimmed); err != nil {
			return nil, true, &ObservationBlocker{
				Code:          "rows_nested_json_invalid",
				FatalFreeze:   true,
				SnapshotIndex: -1,
				FieldKey:      "contractlist",
				Message:       "智邦合同嵌套明细 JSON 校验失败：" + err.Error(),
			}
		}
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		var list []Object
		if err := dec.Decode(&list); err != nil {
			return nil, true, &ObservationBlocker{
				Code:          "rows_nested_json_decode_error",
				FatalFreeze:   true,
				SnapshotIndex: -1,
				FieldKey:      "contractlist",
				Message:       "智邦合同嵌套明细 JSON 解析失败：" + err.Error(),
			}
		}
		return list, true, nil
	}
	switch typed := raw.(type) {
	case []Object:
		return typed, true, nil
	case []any:
		rows := make([]Object, 0, len(typed))
		for idx, item := range typed {
			switch elem := item.(type) {
			case Object:
				rows = append(rows, elem)
			default:
				return nil, true, &ObservationBlocker{
					Code:          "row_element_invalid",
					FatalFreeze:   true,
					SnapshotIndex: idx,
					FieldKey:      "contractlist",
					Message:       fmt.Sprintf("智邦合同明细第 %d 行不是有效对象", idx+1),
				}
			}
		}
		return rows, true, nil
	default:
		return nil, true, &ObservationBlocker{
			Code:          "rows_not_array",
			FatalFreeze:   true,
			SnapshotIndex: -1,
			FieldKey:      "contractlist",
			Message:       "智邦合同明细列表格式无效",
		}
	}
}

func parseObservedRow(stage EvaluateStage, row Object, intent FrozenIntent, headerOrd int64) (ObservedRow, []ObservationBlocker) {
	obs := ObservedRow{
		SnapshotIndex:  -1,
		RowIDState:     FieldStateMissing,
		ParentOrdState: FieldStateMissing,
		UnitIDState:    FieldStateMissing,
		DiscountState:  FieldStateMissing,
		TaxRateState:   FieldStateMissing,
		IsTaxState:     FieldStateMissing,
		PointsState:    FieldStateMissing,
		IsGiftState:    FieldStateMissing,
		Amounts:        map[string]ObservedAmount{},
		NativePresence: map[string]FieldValueState{},
		CustomCells:    map[string]ObservedCell{},
		AllowMask:      map[string]bool{},
	}
	var blockers []ObservationBlocker
	addBlock := func(code, fieldKey, msg string) {
		blockers = append(blockers, ObservationBlocker{
			Code:          code,
			FatalFreeze:   true,
			RowID:         obs.RowID,
			SnapshotIndex: -1,
			FieldKey:      fieldKey,
			Message:       msg,
		})
	}

	// Row ID (Id/id aliases must agree and be positive integer on detail stages).
	rowID, rowIDSt, rowIDErr := readAliasPositiveID(row, "Id", "id")
	obs.RowID = rowID
	if completionEnabled(intent) {
		obs.OriginalFields = map[string]string{}
		for _, suffix := range []string{"4102", "4023", "4089", "4090", "4091"} {
			key := "sysIcusIInheritIdIidI" + suffix
			if value, ok := row[key].(string); ok {
				obs.OriginalFields[key] = value
			}
		}
	}
	obs.RowIDState = rowIDSt
	obs.NativePresence["row_id"] = rowIDSt
	if rowIDErr != "" {
		addBlock("row_id_invalid", "Id", "智邦合同明细行 ID 异常："+rowIDErr)
	} else if stage != StageReceipt && rowIDSt != FieldStateValid {
		addBlock("row_id_missing", "Id", "智邦合同明细缺少有效正整数行 ID")
	}

	expectedOrd := intent.ExpectedRemoteOrd
	if expectedOrd <= 0 {
		expectedOrd = intent.CandidateOrd
	}
	if expectedOrd <= 0 && headerOrd > 0 {
		expectedOrd = headerOrd
	}
	parentOrd, parentSt, parentErr := readAliasPositiveID(row, "Ord", "ord")
	if stage != StageReceipt && intent.DetailProductOrd && intent.CrossCheck && intent.Creation == nil {
		obs.NativePresence["product_ord"] = parentSt
		obs.RemoteProductID = parentOrd
		if parentErr != "" || parentSt != FieldStateValid {
			addBlock("row_product_ord_invalid", "Ord", "智邦合同明细缺少有效商品 Ord 或别名冲突")
		}
	} else {
		obs.ParentOrd = parentOrd
		obs.ParentOrdState = parentSt
		obs.NativePresence["parent_ord"] = parentSt
		if parentErr != "" {
			addBlock("row_parent_ord_invalid", "Ord", "智邦合同明细父合同 Ord 异常："+parentErr)
		} else if parentSt == FieldStateValid && expectedOrd > 0 && parentOrd != expectedOrd {
			addBlock("row_parent_ord_mismatch", "Ord", fmt.Sprintf("智邦合同明细行 %d 父合同 Ord(%d) 与目标合同(%d) 不一致", obs.RowID, parentOrd, expectedOrd))
		}

	}
	// Product code (strict text, preserves leading zeros).
	code, codeSt, codeErr := readAliasTextStrict(row, "Order1", "ProductCode")
	obs.Code = code
	obs.NativePresence["code"] = codeSt
	if codeErr != "" {
		addBlock("row_code_invalid", "Order1", "智邦合同明细商品编号异常："+codeErr)
	} else if stage != StageReceipt && codeSt != FieldStateValid {
		addBlock("row_code_missing", "Order1", "智邦合同明细缺少商品编号")
	}

	// ProductName / confirmed synonym Title: strict text preserving leading zeros.
	// First-read absence is allowed only for legacy protocol compatibility; explicit blank/null/non-string/conflict freezes.
	if name, nameSt, nameErr := readAliasTextStrict(row, "ProductName", "Title"); nameErr != "" {
		obs.NativePresence["name"] = nameSt
		addBlock("row_name_invalid", "ProductName", "智邦合同明细商品名称异常："+nameErr)
	} else if nameSt == FieldStateBlank {
		obs.NativePresence["name"] = FieldStateBlank
		addBlock("row_name_blank", "ProductName", "智邦合同明细商品名称为空字符串")
	} else {
		obs.Name = name
		obs.NativePresence["name"] = nameSt
	}

	// Model (Type1 / ProductType, preserves leading zeros).
	model, modelSt, modelErr := readOptionalAliasText(row, "Type1", "ProductType")
	obs.Model = model
	obs.NativePresence["model"] = modelSt
	if modelErr != "" {
		addBlock("row_model_invalid", "Type1", "智邦合同明细规格型号异常："+modelErr)
	}

	// InvoiceType & Intro (strict text, preserves leading zeros).
	invType, invSt, invErr := readOptionalAliasText(row, "InvoiceType", "InvoiceTypeName")
	obs.InvoiceType = invType
	obs.NativePresence["invoice_type"] = invSt
	if invErr != "" {
		addBlock("row_invoice_type_invalid", "InvoiceType", "智邦合同明细票据类型异常："+invErr)
	}
	intro, introSt, introErr := readOptionalAliasText(row, "Intro")
	obs.Intro = intro
	obs.NativePresence["intro"] = introSt
	if introErr != "" {
		addBlock("row_intro_invalid", "Intro", "智邦合同明细备注异常："+introErr)
	}

	// UnitName & Unit (strict separation of text vs numeric ID; blank UnitName never falls back).
	unitName, unitMode, unitID, unitIDSt, unitErr := readUnitEvidenceWithTable(row, intent.FieldTable)
	obs.UnitName = unitName
	obs.UnitMode = unitMode
	obs.UnitID = unitID
	obs.UnitIDState = unitIDSt
	obs.NativePresence["unit_name"] = FieldStateValid
	if unitName == "" {
		obs.NativePresence["unit_name"] = FieldStateMissing
	}
	obs.NativePresence["unit_id"] = unitIDSt
	if unitErr != "" {
		if stage != StageReceipt || hasAnyKey(row, "UnitName", "Unit", intent.FieldTable.DetailUnitKey) {
			addBlock("row_unit_invalid", "UnitName", unitErr)
		}
	}

	// Quantity (main-unit hundredths, exact fixed2, rejects overflow/excess precision).
	qty, qtySt, qtyErr := readAliasFixed(row, 2, "num1", "Num")
	obs.QuantityHundredths = qty
	obs.NativePresence["quantity"] = qtySt
	if qtyErr != "" {
		addBlock("row_quantity_invalid", "num1", "智邦合同明细数量异常："+qtyErr)
	} else if stage != StageReceipt && qtySt != FieldStateValid && qtySt != FieldStateZero {
		addBlock("row_quantity_missing", "num1", "智邦合同明细缺少有效数量")
	}

	// Price (exact fixed2 cents).
	priceKeys := []string{cmp.Or(strings.TrimSpace(intent.FieldTable.DetailPriceKey), "priceAfterTax")}
	if !slices.Contains(priceKeys, "priceAfterTax") {
		priceKeys = append(priceKeys, "priceAfterTax")
	}
	price, priceSt, priceErr := readAliasFixed(row, 2, priceKeys...)
	obs.PriceCents = price
	obs.NativePresence["price"] = priceSt
	if priceErr != "" {
		addBlock("row_price_invalid", priceKeys[0], "智邦合同明细单价异常："+priceErr)
	} else if stage != StageReceipt && priceSt != FieldStateValid && priceSt != FieldStateZero {
		addBlock("row_price_missing", priceKeys[0], "智邦合同明细缺少有效单价")
	}

	// Concessions / same-row discount (exact fixed2 cents; explicit zero checked too).
	discKeys := []string{"concessions", "Concessions"}
	if cfg := strings.TrimSpace(intent.FieldTable.DetailDiscountKey); cfg != "" && !slices.Contains(discKeys, cfg) {
		discKeys = append([]string{cfg}, discKeys...)
	}
	disc, discSt, discErr := readAliasFixed(row, 2, discKeys...)
	obs.DiscountCents = disc
	obs.DiscountState = discSt
	obs.NativePresence["concessions"] = discSt
	if discErr != "" {
		addBlock("row_discount_invalid", "concessions", "智邦合同明细优惠金额异常："+discErr)
	}

	// TaxRate & IsTax.
	taxRateKeys := []string{cmp.Or(strings.TrimSpace(intent.FieldTable.DetailTaxRateKey), "TaxRate")}
	if !slices.Contains(taxRateKeys, "TaxRate") {
		taxRateKeys = append(taxRateKeys, "TaxRate")
	}
	taxRate, taxRateSt, taxRateErr := readAliasFixed(row, 0, taxRateKeys...)
	obs.TaxRate = taxRate
	obs.TaxRateState = taxRateSt
	obs.HasTaxRate = taxRateSt == FieldStateValid || taxRateSt == FieldStateZero
	obs.NativePresence["tax_rate"] = taxRateSt
	if taxRateErr != "" {
		addBlock("row_tax_rate_invalid", "TaxRate", "智邦合同明细税率异常："+taxRateErr)
	}
	isTax, isTaxSt, isTaxErr := readAliasIsTax(row, "isTax", "IsTax")
	obs.IsTax = isTax
	obs.IsTaxState = isTaxSt
	obs.HasIsTax = isTaxSt == FieldStateValid
	obs.NativePresence["is_tax"] = isTaxSt
	if isTaxErr != "" {
		addBlock("row_is_tax_invalid", "IsTax", "智邦合同明细含税标志异常："+isTaxErr)
	}

	// IsGift (read-only native enum; never inferred from price or gift flag).
	isGift, isGiftSt, isGiftErr := readIsGiftEvidence(row)
	obs.IsGift = isGift
	obs.IsGiftState = isGiftSt
	obs.NativePresence["is_gift"] = isGiftSt
	if isGiftErr != "" {
		addBlock("row_is_gift_invalid", "IsGift", isGiftErr)
	}

	// Configured strict native fields from EndpointFieldTable.
	for _, desc := range intent.FieldTable.RowNativeFields {
		aliases := desc.WireAliases
		if len(aliases) == 0 && desc.SendKey != "" {
			aliases = []string{desc.SendKey}
		}
		switch desc.LogicalKey {
		case "warehouse":
			val, st, errMsg := readOptionalAliasText(row, aliases...)
			obs.Warehouse = val
			obs.NativePresence["warehouse"] = st
			if errMsg != "" {
				addBlock("row_warehouse_invalid", desc.LogicalKey, "智邦合同明细仓库异常："+errMsg)
			}
		case "storage_location":
			val, st, errMsg := readOptionalAliasText(row, aliases...)
			obs.StorageLocation = val
			obs.NativePresence["storage_location"] = st
			if errMsg != "" {
				addBlock("row_storage_location_invalid", desc.LogicalKey, "智邦合同明细库位异常："+errMsg)
			}
		case "outbound_method":
			val, st, errMsg := readOptionalAliasText(row, aliases...)
			obs.OutboundMethod = val
			obs.NativePresence["outbound_method"] = st
			if errMsg != "" {
				addBlock("row_outbound_method_invalid", desc.LogicalKey, "智邦合同明细出库方式异常："+errMsg)
			}
		case "auxiliary_unit":
			val, st, errMsg := readAliasAuxiliaryID(row, aliases...)
			if errMsg != "" {
				if name, ok := observedAuxiliaryUnitName(row, aliases...); ok {
					if normalized, found := auxiliaryUnitIDByName(intent, name); found {
						val, st, errMsg = 0, FieldStateValid, ""
						obs.AuxiliaryUnit = normalized
					}
				}
			}
			if st == FieldStateValid {
				if obs.AuxiliaryUnit == "" {
					obs.AuxiliaryUnit = strconv.FormatInt(val, 10)
				}
			}
			obs.NativePresence["auxiliary_unit"] = st
			if errMsg != "" {
				addBlock("row_auxiliary_unit_invalid", desc.LogicalKey, "智邦合同明细辅助单位异常："+errMsg)
			}
		case "auxiliary_quantity":
			rawVal, st, errMsg := readAliasFixed(row, 6, aliases...)
			obs.NativePresence["auxiliary_quantity"] = st
			if errMsg != "" {
				addBlock("row_auxiliary_quantity_invalid", desc.LogicalKey, "智邦合同明细辅助数量异常："+errMsg)
			} else if st == FieldStateValid || st == FieldStateZero {
				obs.AuxiliaryQuantity = strconv.FormatInt(rawVal, 10)
			}
		case "points":
			pts, st, errMsg := readAliasFixed(row, 0, aliases...)
			obs.Points = pts
			obs.PointsState = st
			obs.HasPoints = st == FieldStateValid || st == FieldStateZero
			obs.NativePresence["points"] = st
			if errMsg != "" {
				addBlock("row_points_invalid", desc.LogicalKey, "智邦合同明细积分异常："+errMsg)
			}
		}
		if desc.LogicalKey == "auxiliary_unit" || desc.LogicalKey == "auxiliary_quantity" {
			key := customFieldWireKey(desc)
			if key != "" && key != contractBase {
				obs.CustomCells[key] = readCustomCellValue(row, desc)
				if desc.LogicalKey == "auxiliary_unit" && obs.CustomCells[key].State == FieldStateInvalid {
					if obs.AuxiliaryUnit != "" {
						obs.CustomCells[key] = ObservedCell{Key: key, State: FieldStateValid, Value: obs.AuxiliaryUnit}
					} else if name, ok := observedAuxiliaryUnitName(row, aliases...); ok {
						if normalized, found := auxiliaryUnitIDByName(intent, name); found {
							obs.CustomCells[key] = ObservedCell{Key: key, State: FieldStateValid, Value: normalized}
						}
					}
				}
			}
		}
	}

	// Row amount columns: endpoint-isolated semantics; reject unknown or cross-endpoint semantics.
	_, hasNet := row["money1"]
	_, hasTaxed := row["moneyAfterTax"]
	ordinary := stage != StageReceipt && intent.ordinaryDetail()
	if ordinary && priceSt == FieldStateZero && !hasNet && !hasTaxed {
		addBlock("row_amount_missing", "money1", "智邦合同零价明细缺少行金额，请人工核对")
	}
	paired := ordinary && hasNet && hasTaxed && discSt == FieldStateZero &&
		(priceSt == FieldStateZero || intent.Header.DiscountCents == 0 && obs.PriceCents > 0) &&
		obs.QuantityHundredths%100*(obs.PriceCents%100)%100 == 0
	if paired {
		if before, present := row["priceAfterTaxPre"]; present {
			price, state := parseExactFixed(before, 2)
			if (state != FieldStateValid && state != FieldStateZero) || price != obs.PriceCents {
				addBlock("row_price_before_mismatch", "priceAfterTaxPre", "无优惠明细折前单价与成交单价不一致")
			}
		}
	}
	checkedAmountKeys := map[string]bool{}
	amountKeys := make([]string, 0, len(knownDetailRowAmountKeys)+len(intent.FieldTable.RowAmountSemantics))
	for _, k := range knownDetailRowAmountKeys {
		if !checkedAmountKeys[k] {
			checkedAmountKeys[k] = true
			amountKeys = append(amountKeys, k)
		}
	}
	for k := range intent.FieldTable.RowAmountSemantics {
		if !checkedAmountKeys[k] {
			checkedAmountKeys[k] = true
			amountKeys = append(amountKeys, k)
		}
	}
	slices.Sort(amountKeys)
	for _, key := range amountKeys {
		raw, exists := row[key]
		if !exists {
			continue
		}
		sem := intent.FieldTable.RowAmountSemantics[key]
		if paired && sem == "" {
			switch key {
			case "money1":
				sem = AmountSemanticsDetailRowNet
			case "moneyAfterTax":
				sem = AmountSemanticsDetailRowTaxed
			}
		}
		if sem == "" || sem == AmountSemanticsUnknown {
			obs.Amounts[key] = ObservedAmount{
				Key:       key,
				Semantics: AmountSemanticsUnknown,
				State:     FieldStateInvalid,
				RawText:   strings.TrimSpace(fmt.Sprint(raw)),
			}
			addBlock("row_amount_semantics_unknown", key, fmt.Sprintf("智邦合同明细行包含不明金额语义字段 %s，禁止猜测，请人工核对", key))
			continue
		}
		if sem == AmountSemanticsModifyRowUnitPrice || sem == AmountSemanticsDetailHeaderNetTotal {
			obs.Amounts[key] = ObservedAmount{
				Key:       key,
				Semantics: sem,
				State:     FieldStateInvalid,
				RawText:   strings.TrimSpace(fmt.Sprint(raw)),
			}
			addBlock("row_amount_cross_endpoint", key, fmt.Sprintf("智邦合同明细行金额字段 %s 跨端点语义冲突", key))
			continue
		}
		cents, st := parseExactFixed(raw, 2)
		obs.Amounts[key] = ObservedAmount{
			Key:       key,
			Semantics: sem,
			State:     st,
			Cents:     cents,
			RawText:   strings.TrimSpace(fmt.Sprint(raw)),
		}
		if st != FieldStateValid && st != FieldStateZero {
			addBlock("row_amount_invalid", key, fmt.Sprintf("智邦合同明细行金额字段 %s 数值非法或为空", key))
		}
	}

	// Custom cells include native auxiliary fields because both are writable through
	// the same detail-fields endpoint. Other native fields remain strict-only.
	for _, desc := range patchableDetailFields(intent.FieldTable) {
		wireKey := customFieldWireKey(desc)
		if wireKey == "" || wireKey == contractBase {
			continue
		}
		cell := readCustomCellValue(row, desc)
		if intent.Shipping.Selected && desc.LogicalKey == "logistics_company" {
			alternate := "!B__SysCusmf_4023"
			if wireKey == alternate {
				alternate = "sysIcusIInheritIdIidI4023"
			}
			if raw, exists := row[alternate]; exists {
				alias := classifyCustomCell(wireKey, raw, desc)
				if alias.State != cell.State || alias.Value != cell.Value || cell.State == FieldStateMissing {
					addBlock("shipping_logistics_alias_conflict", wireKey, "物流公司明细键不一致或缺少配置键，禁止补写和设址")
					cell.State = FieldStateInvalid
				}
			}
		}
		if desc.LogicalKey == "auxiliary_unit" && cell.State == FieldStateInvalid && obs.AuxiliaryUnit != "" {
			cell = ObservedCell{Key: wireKey, State: FieldStateValid, Value: obs.AuxiliaryUnit}
		}
		obs.CustomCells[wireKey] = cell
	}

	return obs, blockers
}

func hasAnyKey(row Object, keys ...string) bool {
	for _, key := range keys {
		if key == "" {
			continue
		}
		if _, ok := row[key]; ok {
			return true
		}
	}
	return false
}

func rowMatchesLineStrict(obsRow ObservedRow, line FrozenLineIntent, table EndpointFieldTable) (bool, string) {
	if obsRow.Intro != line.Intro {
		return false, fmt.Sprintf("行备注不匹配（期望 %q，实际 %q）", line.Intro, obsRow.Intro)
	}
	return rowMatchesStableFieldsMode(obsRow, line, table, false)
}

func rowMatchesLineForStage(obsRow ObservedRow, line FrozenLineIntent, table EndpointFieldTable, stage EvaluateStage) (bool, string) {
	if obsRow.Intro != line.Intro {
		return false, fmt.Sprintf("行备注不匹配（期望 %q，实际 %q）", line.Intro, obsRow.Intro)
	}
	return rowMatchesStableFieldsMode(obsRow, line, table, stage == StageReceipt || stage == StageFirst || stage == StagePrePatch)
}

func rowMatchesStableFields(obsRow ObservedRow, line FrozenLineIntent, table EndpointFieldTable) (bool, string) {
	return rowMatchesStableFieldsMode(obsRow, line, table, false)
}

func rowMatchesStableFieldsMode(obsRow ObservedRow, line FrozenLineIntent, table EndpointFieldTable, allowUnfilledAux bool) (bool, string) {
	if obsRow.RemoteProductID != 0 && obsRow.RemoteProductID != line.ProductID {
		return false, "商品 Ord 与订单商品 ID 不匹配"
	}
	if obsRow.Code != line.Code {
		return false, fmt.Sprintf("商品编号不匹配（期望 %q，实际 %q）", line.Code, obsRow.Code)
	}
	if obsRow.NativePresence["name"] == FieldStateValid && strings.TrimSpace(line.Name) != "" {
		if obsRow.Name != strings.TrimSpace(line.Name) {
			return false, fmt.Sprintf("商品名称不匹配（期望 %q，实际 %q）", strings.TrimSpace(line.Name), obsRow.Name)
		}
	}
	if obsRow.UnitName != line.UnitName {
		return false, fmt.Sprintf("单位名称不匹配（期望 %q，实际 %q）", line.UnitName, obsRow.UnitName)
	}
	if line.ExpectedUnitID > 0 && obsRow.UnitIDState == FieldStateValid && obsRow.UnitID != line.ExpectedUnitID {
		return false, fmt.Sprintf("单位 ID 不匹配（期望 %d，实际 %d）", line.ExpectedUnitID, obsRow.UnitID)
	}
	if obsRow.QuantityHundredths != line.QuantityHundredths {
		return false, fmt.Sprintf("主单位数量不匹配（期望 %d，实际 %d）", line.QuantityHundredths, obsRow.QuantityHundredths)
	}
	if obsRow.PriceCents != line.PriceCents {
		return false, fmt.Sprintf("单价不匹配（期望 %d，实际 %d）", line.PriceCents, obsRow.PriceCents)
	}
	gross, ok := computeLineGrossCents(obsRow.QuantityHundredths, obsRow.PriceCents)
	if !ok || gross != line.GrossCents {
		return false, fmt.Sprintf("行毛额不匹配（期望 %d，实际 %d）", line.GrossCents, gross)
	}

	// Same-row concession check: non-zero MUST be returned; explicit zero/non-zero MUST match.
	if obsRow.DiscountState == FieldStateValid || obsRow.DiscountState == FieldStateZero {
		if obsRow.DiscountCents != line.DiscountCents {
			return false, fmt.Sprintf("同行优惠金额不匹配（期望 %d，实际 %d）", line.DiscountCents, obsRow.DiscountCents)
		}
	} else if obsRow.DiscountState == FieldStateMissing {
		if line.DiscountCents != 0 {
			return false, fmt.Sprintf("明细缺少非零同行优惠（期望 %d）", line.DiscountCents)
		}
	} else {
		return false, "同行优惠金额状态非法"
	}

	// Confirmed-semantics row amounts must match line gross/net.
	for _, amt := range obsRow.Amounts {
		switch amt.Semantics {
		case AmountSemanticsDetailRowGross:
			if amt.Cents != line.GrossCents {
				return false, fmt.Sprintf("行毛额字段 %s 不匹配（期望 %d，实际 %d）", amt.Key, line.GrossCents, amt.Cents)
			}
		case AmountSemanticsDetailRowNet, AmountSemanticsDetailRowTaxed:
			if amt.Cents != line.NetCents {
				return false, fmt.Sprintf("行净额字段 %s 不匹配（期望 %d，实际 %d）", amt.Key, line.NetCents, amt.Cents)
			}
		default:
			return false, fmt.Sprintf("行金额字段 %s 语义未知", amt.Key)
		}
	}

	if line.Model != "" || obsRow.Model != "" {
		if obsRow.Model != line.Model {
			return false, fmt.Sprintf("规格型号不匹配（期望 %q，实际 %q）", line.Model, obsRow.Model)
		}
	}
	if line.InvoiceType != "" && obsRow.InvoiceType != line.InvoiceType {
		return false, fmt.Sprintf("票据类型不匹配（期望 %q，实际 %q）", line.InvoiceType, obsRow.InvoiceType)
	}
	if line.HasTaxRate && obsRow.HasTaxRate && obsRow.TaxRate != line.TaxRate {
		return false, fmt.Sprintf("行税率不匹配（期望 %d，实际 %d）", line.TaxRate, obsRow.TaxRate)
	}
	if line.HasIsTax && obsRow.HasIsTax && obsRow.IsTax != line.IsTax {
		return false, "行含税标记不匹配"
	}

	// Strict configured native fields (exact text preserves leading zeros, e.g. "01" != "1").
	if _, mapped := tableStrictDescriptor(table, "warehouse"); mapped || line.Warehouse != "" || obsRow.Warehouse != "" {
		if obsRow.Warehouse != line.Warehouse {
			return false, fmt.Sprintf("仓库不匹配（期望 %q，实际 %q）", line.Warehouse, obsRow.Warehouse)
		}
	}
	if _, mapped := tableStrictDescriptor(table, "storage_location"); mapped || line.StorageLocation != "" || obsRow.StorageLocation != "" {
		if obsRow.StorageLocation != line.StorageLocation {
			return false, fmt.Sprintf("库位不匹配（期望 %q，实际 %q）", line.StorageLocation, obsRow.StorageLocation)
		}
	}
	if _, mapped := tableStrictDescriptor(table, "outbound_method"); mapped || line.OutboundMethod != "" || obsRow.OutboundMethod != "" {
		if obsRow.OutboundMethod != line.OutboundMethod {
			return false, fmt.Sprintf("出库方式不匹配（期望 %q，实际 %q）", line.OutboundMethod, obsRow.OutboundMethod)
		}
	}
	if line.AuxiliaryUnit != "" || obsRow.AuxiliaryUnit != "" {
		// A newly created contract commonly returns zero/blank auxiliary values
		// before the controlled detail-fields patch. Treat that initial state as
		// patchable evidence, then require exact ID equality on final read.
		auxState := obsRow.NativePresence["auxiliary_unit"]
		auxBlank := auxState == FieldStateMissing || auxState == FieldStateBlank || auxState == FieldStateZero
		if !(allowUnfilledAux && auxBlank) && obsRow.AuxiliaryUnit != line.AuxiliaryUnit {
			return false, fmt.Sprintf("辅助单位不匹配（期望 %q，实际 %q）", line.AuxiliaryUnit, obsRow.AuxiliaryUnit)
		}
	}
	if line.AuxiliaryUnit == "" {
		if state := obsRow.NativePresence["auxiliary_quantity"]; state == FieldStateValid {
			if quantity, parseState := strconv.ParseInt(obsRow.AuxiliaryQuantity, 10, 64); parseState != nil || quantity > 0 {
				return false, fmt.Sprintf("无辅助单位商品回读到非零辅助数量 %q", obsRow.AuxiliaryQuantity)
			}
		}
	} else if _, mapped := tableStrictDescriptor(table, "auxiliary_quantity"); mapped || line.AuxiliaryQuantity != "" || obsRow.AuxiliaryQuantity != "" {
		wantAux, wantSt := parseExactFixed(line.AuxiliaryQuantity, 6)
		wantScaled := ""
		if wantSt == FieldStateValid || wantSt == FieldStateZero {
			wantScaled = strconv.FormatInt(wantAux, 10)
		}
		auxState := obsRow.NativePresence["auxiliary_quantity"]
		auxBlank := auxState == FieldStateMissing || auxState == FieldStateBlank || auxState == FieldStateZero
		if !(allowUnfilledAux && auxBlank) && obsRow.AuxiliaryQuantity != wantScaled {
			return false, fmt.Sprintf("辅助数量不匹配（期望 %q，实际 %q）", line.AuxiliaryQuantity, obsRow.AuxiliaryQuantity)
		}
	}
	if _, mapped := tableStrictDescriptor(table, "points"); mapped {
		if line.HasPoints && obsRow.HasPoints && obsRow.Points != line.Points {
			return false, fmt.Sprintf("积分不匹配（期望 %d，实际 %d）", line.Points, obsRow.Points)
		}
		if line.HasPoints && line.Points != 0 && !obsRow.HasPoints {
			return false, fmt.Sprintf("缺少非零积分（期望 %d）", line.Points)
		}
	}
	return true, ""
}

func linesInterchangeable(a, b FrozenLineIntent) bool {
	if a.ProductID != b.ProductID ||
		a.Code != b.Code ||
		a.Name != b.Name ||
		a.Model != b.Model ||
		a.Warehouse != b.Warehouse ||
		a.StorageLocation != b.StorageLocation ||
		a.OutboundMethod != b.OutboundMethod ||
		a.UnitName != b.UnitName ||
		a.ExpectedUnitID != b.ExpectedUnitID ||
		a.QuantityHundredths != b.QuantityHundredths ||
		a.PriceCents != b.PriceCents ||
		a.GrossCents != b.GrossCents ||
		a.DiscountCents != b.DiscountCents ||
		a.NetCents != b.NetCents ||
		a.HasTaxRate != b.HasTaxRate ||
		a.TaxRate != b.TaxRate ||
		a.HasIsTax != b.HasIsTax ||
		a.IsTax != b.IsTax ||
		a.InvoiceType != b.InvoiceType ||
		a.Intro != b.Intro ||
		a.AuxiliaryUnit != b.AuxiliaryUnit ||
		a.AuxiliaryQuantity != b.AuxiliaryQuantity ||
		a.HasPoints != b.HasPoints ||
		a.Points != b.Points ||
		a.LocalIsGift != b.LocalIsGift ||
		a.RuleSource != b.RuleSource ||
		a.LineOrigin != b.LineOrigin ||
		a.IsSplit != b.IsSplit ||
		a.TargetBusinessType != b.TargetBusinessType {
		return false
	}
	return maps.Equal(a.TargetFields, b.TargetFields)
}

// Fresh split gifts can have identical native values. When only the blank
// business type differs, assign segments in ascending row ID order.
func freshSplitPair(intent FrozenIntent, a, b FrozenLineIntent, row ObservedRow) bool {
	return row.CustomCells[contractBusiness].State == FieldStateBlank && homogeneousSplitPair(intent, a, b)
}

func homogeneousSplitPair(intent FrozenIntent, a, b FrozenLineIntent) bool {
	if !a.IsSplit || !b.IsSplit || a.TargetFields == nil || b.TargetFields == nil {
		return false
	}
	a.TargetBusinessType = b.TargetBusinessType
	a.TargetFields = maps.Clone(a.TargetFields)
	a.TargetFields[contractBusiness] = b.TargetFields[contractBusiness]
	return linesInterchangeable(a, b)
}

func observedRowsInterchangeable(a, b ObservedRow, deny WriteDeny, locked map[int64]map[string]string) bool {
	if a.RemoteProductID != b.RemoteProductID || a.ParentOrd != b.ParentOrd ||
		a.ParentOrdState != b.ParentOrdState ||
		a.Code != b.Code ||
		a.Name != b.Name ||
		a.Model != b.Model ||
		a.Warehouse != b.Warehouse ||
		a.StorageLocation != b.StorageLocation ||
		a.OutboundMethod != b.OutboundMethod ||
		a.UnitMode != b.UnitMode ||
		a.UnitName != b.UnitName ||
		a.UnitID != b.UnitID ||
		a.UnitIDState != b.UnitIDState ||
		a.QuantityHundredths != b.QuantityHundredths ||
		a.PriceCents != b.PriceCents ||
		a.DiscountCents != b.DiscountCents ||
		a.DiscountState != b.DiscountState ||
		a.HasTaxRate != b.HasTaxRate ||
		a.TaxRate != b.TaxRate ||
		a.TaxRateState != b.TaxRateState ||
		a.HasIsTax != b.HasIsTax ||
		a.IsTax != b.IsTax ||
		a.IsTaxState != b.IsTaxState ||
		a.InvoiceType != b.InvoiceType ||
		a.Intro != b.Intro ||
		a.AuxiliaryUnit != b.AuxiliaryUnit ||
		a.AuxiliaryQuantity != b.AuxiliaryQuantity ||
		a.HasPoints != b.HasPoints ||
		a.Points != b.Points ||
		a.PointsState != b.PointsState ||
		a.IsGift != b.IsGift ||
		a.IsGiftState != b.IsGiftState {
		return false
	}
	if !maps.Equal(a.Amounts, b.Amounts) ||
		!maps.Equal(a.NativePresence, b.NativePresence) ||
		!maps.Equal(a.CustomCells, b.CustomCells) ||
		!maps.Equal(a.AllowMask, b.AllowMask) {
		return false
	}
	if !maps.Equal(deny.ByRowID[a.RowID], deny.ByRowID[b.RowID]) {
		return false
	}
	if !maps.Equal(locked[a.RowID], locked[b.RowID]) {
		return false
	}
	return true
}

func computeInitialAllowMask(row ObservedRow, line FrozenLineIntent, table EndpointFieldTable, deny WriteDeny) map[string]bool {
	mask := map[string]bool{}
	if deny.BlockAllWrites {
		return mask
	}
	for _, desc := range patchableDetailFields(table) {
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
		if !fillableDetailCell(row, key, desc) {
			continue
		}
		if deny.isDenied(row.RowID, key) {
			continue
		}
		mask[key] = true
	}
	return mask
}

func findPerfectMatching(n int, edges [][]bool) ([]int, []int, bool) {
	matchL := make([]int, n)
	matchR := make([]int, n)
	for i := 0; i < n; i++ {
		matchL[i] = -1
		matchR[i] = -1
	}
	var dfs func(u int, visited []bool) bool
	dfs = func(u int, visited []bool) bool {
		for v := 0; v < n; v++ {
			if !edges[u][v] || visited[v] {
				continue
			}
			visited[v] = true
			if matchR[v] < 0 || dfs(matchR[v], visited) {
				matchL[u] = v
				matchR[v] = u
				return true
			}
		}
		return false
	}
	for u := 0; u < n; u++ {
		visited := make([]bool, n)
		if !dfs(u, visited) {
			return nil, nil, false
		}
	}
	return matchL, matchR, true
}

func compareNativeRowAgainstBaseline(current, baseline ObservedRow) []string {
	return compareNativeRowAgainstBaselineWithIntent(current, baseline, nil)
}

func compareNativeRowAgainstBaselineWithIntent(current, baseline ObservedRow, line *FrozenLineIntent) []string {
	var drifts []string
	addDrift := func(msg string) {
		drifts = append(drifts, fmt.Sprintf("行 %d %s", current.RowID, msg))
	}
	if current.RemoteProductID != baseline.RemoteProductID {
		addDrift("商品 Ord 漂移")
	}
	if current.ParentOrdState != baseline.ParentOrdState || current.ParentOrd != baseline.ParentOrd {
		addDrift(fmt.Sprintf("父合同 Ord 漂移（%s/%d → %s/%d）", baseline.ParentOrdState, baseline.ParentOrd, current.ParentOrdState, current.ParentOrd))
	}
	if current.Code != baseline.Code {
		addDrift(fmt.Sprintf("商品编号漂移（%q → %q）", baseline.Code, current.Code))
	}
	if current.Name != baseline.Name {
		addDrift(fmt.Sprintf("商品名称漂移（%q → %q）", baseline.Name, current.Name))
	}
	if current.Model != baseline.Model {
		addDrift(fmt.Sprintf("规格型号漂移（%q → %q）", baseline.Model, current.Model))
	}
	if current.Warehouse != baseline.Warehouse {
		addDrift(fmt.Sprintf("仓库漂移（%q → %q）", baseline.Warehouse, current.Warehouse))
	}
	if current.StorageLocation != baseline.StorageLocation {
		addDrift(fmt.Sprintf("库位漂移（%q → %q）", baseline.StorageLocation, current.StorageLocation))
	}
	if current.OutboundMethod != baseline.OutboundMethod {
		addDrift(fmt.Sprintf("出库方式漂移（%q → %q）", baseline.OutboundMethod, current.OutboundMethod))
	}
	if current.UnitMode != baseline.UnitMode || current.UnitName != baseline.UnitName || current.UnitID != baseline.UnitID || current.UnitIDState != baseline.UnitIDState {
		addDrift(fmt.Sprintf("单位漂移（%s/%q/%d → %s/%q/%d）", baseline.UnitMode, baseline.UnitName, baseline.UnitID, current.UnitMode, current.UnitName, current.UnitID))
	}
	if current.QuantityHundredths != baseline.QuantityHundredths {
		addDrift(fmt.Sprintf("数量漂移（%d → %d）", baseline.QuantityHundredths, current.QuantityHundredths))
	}
	if current.PriceCents != baseline.PriceCents {
		addDrift(fmt.Sprintf("单价漂移（%d → %d）", baseline.PriceCents, current.PriceCents))
	}
	if current.DiscountState != baseline.DiscountState || current.DiscountCents != baseline.DiscountCents {
		addDrift(fmt.Sprintf("优惠漂移（%s/%d → %s/%d）", baseline.DiscountState, baseline.DiscountCents, current.DiscountState, current.DiscountCents))
	}
	if current.TaxRateState != baseline.TaxRateState || current.TaxRate != baseline.TaxRate {
		addDrift(fmt.Sprintf("税率漂移（%s/%d → %s/%d）", baseline.TaxRateState, baseline.TaxRate, current.TaxRateState, current.TaxRate))
	}
	if current.IsTaxState != baseline.IsTaxState || current.IsTax != baseline.IsTax {
		addDrift(fmt.Sprintf("含税标志漂移（%s/%v → %s/%v）", baseline.IsTaxState, baseline.IsTax, current.IsTaxState, current.IsTax))
	}
	if current.InvoiceType != baseline.InvoiceType {
		addDrift(fmt.Sprintf("票据类型漂移（%q → %q）", baseline.InvoiceType, current.InvoiceType))
	}
	if current.Intro != baseline.Intro {
		addDrift(fmt.Sprintf("行备注漂移（%q → %q）", baseline.Intro, current.Intro))
	}
	auxiliaryPatched := false
	if line != nil && line.AuxiliaryUnit != "" {
		wantQuantity, wantState := parseExactFixed(line.AuxiliaryQuantity, 6)
		wantQuantityText := ""
		if wantState == FieldStateValid || wantState == FieldStateZero {
			wantQuantityText = strconv.FormatInt(wantQuantity, 10)
		}
		baselineWasFillable := (baseline.NativePresence["auxiliary_unit"] == FieldStateBlank || baseline.NativePresence["auxiliary_unit"] == FieldStateZero || baseline.NativePresence["auxiliary_unit"] == FieldStateMissing) ||
			(baseline.NativePresence["auxiliary_quantity"] == FieldStateBlank || baseline.NativePresence["auxiliary_quantity"] == FieldStateZero || baseline.NativePresence["auxiliary_quantity"] == FieldStateMissing)
		auxiliaryPatched = baselineWasFillable && current.AuxiliaryUnit == line.AuxiliaryUnit && current.AuxiliaryQuantity == wantQuantityText
	}
	if !auxiliaryPatched && (current.AuxiliaryUnit != baseline.AuxiliaryUnit || current.AuxiliaryQuantity != baseline.AuxiliaryQuantity) {
		addDrift("辅助单位或辅助数量漂移")
	}
	if current.PointsState != baseline.PointsState || current.Points != baseline.Points {
		addDrift(fmt.Sprintf("积分漂移（%s/%d → %s/%d）", baseline.PointsState, baseline.Points, current.PointsState, current.Points))
	}
	if current.IsGiftState != baseline.IsGiftState || current.IsGift != baseline.IsGift {
		addDrift(fmt.Sprintf("原生 IsGift 漂移（%s/%q → %s/%q）", baseline.IsGiftState, baseline.IsGift, current.IsGiftState, current.IsGift))
	}
	if !maps.Equal(current.Amounts, baseline.Amounts) {
		addDrift("明细行金额列漂移或消失")
	}
	for key, prevState := range baseline.NativePresence {
		curState := current.NativePresence[key]
		if prevState != FieldStateMissing && curState == FieldStateMissing {
			addDrift(fmt.Sprintf("已观测原生键 %s 降级消失", key))
		}
	}
	return drifts
}

// compareReceiptRowAgainstFirstRead verifies that native fields already observed
// on StageReceipt never disappear or drift on StageFirst (while fields missing
// on a partial receipt may be populated on StageFirst).
func compareReceiptRowAgainstFirstRead(current, receiptRow ObservedRow) []string {
	var drifts []string
	addDrift := func(msg string) {
		drifts = append(drifts, fmt.Sprintf("行 %d 较回执 %s", current.RowID, msg))
	}
	if receiptRow.RowID > 0 && current.RowID != receiptRow.RowID {
		addDrift(fmt.Sprintf("行 ID 换号（%d → %d）", receiptRow.RowID, current.RowID))
	}
	if receiptRow.ParentOrdState != FieldStateMissing && (current.ParentOrdState == FieldStateMissing || current.ParentOrd != receiptRow.ParentOrd) {
		addDrift(fmt.Sprintf("父合同 Ord 漂移（%d → %d）", receiptRow.ParentOrd, current.ParentOrd))
	}
	if receiptRow.NativePresence["code"] != FieldStateMissing && current.Code != receiptRow.Code {
		addDrift(fmt.Sprintf("商品编号漂移（%q → %q）", receiptRow.Code, current.Code))
	}
	if receiptRow.NativePresence["name"] != FieldStateMissing && (current.NativePresence["name"] == FieldStateMissing || current.Name != receiptRow.Name) {
		addDrift(fmt.Sprintf("商品名称漂移（%q → %q）", receiptRow.Name, current.Name))
	}
	if receiptRow.NativePresence["unit_name"] != FieldStateMissing && current.UnitName != receiptRow.UnitName {
		addDrift(fmt.Sprintf("单位名称漂移（%q → %q）", receiptRow.UnitName, current.UnitName))
	}
	if receiptRow.UnitIDState != FieldStateMissing && (current.UnitIDState == FieldStateMissing || current.UnitID != receiptRow.UnitID) {
		addDrift(fmt.Sprintf("单位 ID 漂移（%d → %d）", receiptRow.UnitID, current.UnitID))
	}
	if receiptRow.NativePresence["quantity"] != FieldStateMissing && current.QuantityHundredths != receiptRow.QuantityHundredths {
		addDrift(fmt.Sprintf("数量漂移（%d → %d）", receiptRow.QuantityHundredths, current.QuantityHundredths))
	}
	if receiptRow.NativePresence["price"] != FieldStateMissing && current.PriceCents != receiptRow.PriceCents {
		addDrift(fmt.Sprintf("单价漂移（%d → %d）", receiptRow.PriceCents, current.PriceCents))
	}
	if receiptRow.DiscountState != FieldStateMissing && (current.DiscountState == FieldStateMissing || current.DiscountCents != receiptRow.DiscountCents) {
		addDrift(fmt.Sprintf("优惠漂移（%d → %d）", receiptRow.DiscountCents, current.DiscountCents))
	}
	if receiptRow.IsGiftState != FieldStateMissing && (current.IsGiftState == FieldStateMissing || current.IsGift != receiptRow.IsGift) {
		addDrift(fmt.Sprintf("原生 IsGift 漂移（%q → %q）", receiptRow.IsGift, current.IsGift))
	}
	for key, prevAmt := range receiptRow.Amounts {
		curAmt, ok := current.Amounts[key]
		if !ok || curAmt != prevAmt {
			addDrift(fmt.Sprintf("金额列 %s 漂移或消失", key))
		}
	}
	return drifts
}

// matchReceiptRowsInjective finds a global injective matching from returned
// StageReceipt rows (0..m-1) into FrozenIntent.Lines (0..n-1) using strict
// native evidence only (never category target), and marks each receipt row as
// uniquely forced iff every size-m injective matching assigns it to the same
// SnapshotIndex.
func matchReceiptRowsInjective(parsedRows []ObservedRow, lines []FrozenLineIntent, table EndpointFieldTable) (assigned []int, unique []bool, unmatchedIdx []int, noInjective bool) {
	m := len(parsedRows)
	n := len(lines)
	assigned = make([]int, m)
	unique = make([]bool, m)
	for i := range assigned {
		assigned[i] = -1
	}
	edges := make([][]bool, m)
	for r := 0; r < m; r++ {
		edges[r] = make([]bool, n)
		anyMatch := false
		for l := 0; l < n; l++ {
			if ok, _ := rowMatchesLineForStage(parsedRows[r], lines[l], table, StageReceipt); ok {
				edges[r][l] = true
				anyMatch = true
			}
		}
		if !anyMatch {
			unmatchedIdx = append(unmatchedIdx, r)
		}
	}
	if len(unmatchedIdx) > 0 {
		return assigned, unique, unmatchedIdx, false
	}
	matchL := make([]int, m)
	matchR := make([]int, n)
	for i := range matchL {
		matchL[i] = -1
	}
	for i := range matchR {
		matchR[i] = -1
	}
	var dfs func(r int, visited []bool) bool
	dfs = func(r int, visited []bool) bool {
		for l := 0; l < n; l++ {
			if !edges[r][l] || visited[l] {
				continue
			}
			visited[l] = true
			if matchR[l] < 0 || dfs(matchR[l], visited) {
				matchL[r] = l
				matchR[l] = r
				return true
			}
		}
		return false
	}
	for r := 0; r < m; r++ {
		visited := make([]bool, n)
		if !dfs(r, visited) {
			return assigned, unique, nil, true
		}
	}
	// Build alternating graph on matched receipt rows: u -> v iff edges[u][matchL[v]].
	adj := make([][]int, m)
	revAdj := make([][]int, m)
	for u := 0; u < m; u++ {
		for v := 0; v < m; v++ {
			if u != v && edges[u][matchL[v]] {
				adj[u] = append(adj[u], v)
				revAdj[v] = append(revAdj[v], u)
			}
		}
	}
	ambiguous := make([]bool, m)
	for _, comp := range tarjanSCC(m, adj) {
		if len(comp) >= 2 {
			for _, u := range comp {
				ambiguous[u] = true
			}
		}
	}
	// Any receipt row that can reach an unmatched intent line via alternating edges can move.
	queue := []int{}
	for u := 0; u < m; u++ {
		for l := 0; l < n; l++ {
			if matchR[l] < 0 && edges[u][l] {
				if !ambiguous[u] {
					ambiguous[u] = true
					queue = append(queue, u)
				}
				break
			}
		}
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, prev := range revAdj[cur] {
			if !ambiguous[prev] {
				ambiguous[prev] = true
				queue = append(queue, prev)
			}
		}
	}
	for r := 0; r < m; r++ {
		if !ambiguous[r] {
			unique[r] = true
			assigned[r] = matchL[r]
		}
	}
	return assigned, unique, nil, false
}

func customValuesMatch(desc EndpointFieldDescriptor, observed, target string) bool {
	if desc.Kind == FieldKindNumericCol {
		obsScaled, obsSt := parseExactFixed(observed, 6)
		tgtScaled, tgtSt := parseExactFixed(target, 6)
		return (obsSt == FieldStateValid || obsSt == FieldStateZero) &&
			(tgtSt == FieldStateValid || tgtSt == FieldStateZero) &&
			obsScaled == tgtScaled
	}
	return strings.TrimSpace(observed) == strings.TrimSpace(target)
}

func receiptAmountWriteAuthorized(key, observed, target string, stage EvaluateStage, firstRow *ObservedRow, sentFields map[string]string) bool {
	if stage != StagePostPatch && stage != StagePreAddress && stage != StageFinal {
		return false
	}
	if firstRow == nil || firstRow.CustomCells[key].State != FieldStateBlank {
		return false
	}
	desc := EndpointFieldDescriptor{Kind: FieldKindNumericCol}
	return customValuesMatch(desc, sentFields[key], target) && customValuesMatch(desc, observed, target)
}

func evaluateRowCustomCells(
	stage EvaluateStage,
	selectedAddress bool,
	completion bool,
	row *ObservedRow,
	line FrozenLineIntent,
	table EndpointFieldTable,
	firstRow *ObservedRow,
	prevRow *ObservedRow,
	lockedRow map[string]string,
	sentFields map[string]string,
	deny *WriteDeny,
	delta *ObservationDelta,
	warnings *[]ObservationWarning,
	blockers *[]ObservationBlocker,
) {
	row.AllowMask = map[string]bool{}
	addBlock := func(code, fieldKey, msg string) {
		*blockers = append(*blockers, ObservationBlocker{
			Code:          code,
			FatalFreeze:   true,
			RowID:         row.RowID,
			SnapshotIndex: row.SnapshotIndex,
			FieldKey:      fieldKey,
			Message:       msg,
		})
		delta.HasConflicts = true
	}
	addWarn := func(code, fieldKey, msg string) {
		*warnings = append(*warnings, ObservationWarning{
			Code:          code,
			RowID:         row.RowID,
			SnapshotIndex: row.SnapshotIndex,
			FieldKey:      fieldKey,
			Message:       msg,
		})
	}

	for _, desc := range patchableDetailFields(table) {
		key := customFieldWireKey(desc)
		if key == "" || key == contractBase {
			continue
		}
		cell, exists := row.CustomCells[key]
		if !exists {
			cell = ObservedCell{Key: key, State: FieldStateMissing}
		}
		target := lineTargetForCustomField(line, desc)
		systemZero := fillableDetailCell(*row, key, desc) && cell.State == FieldStateZero

		canCompleteBlank := completion && (cell.State == FieldStateBlank || systemZero) && (stage == StageFirst || stage == StagePrePatch)
		if stage != StageReceipt && target != "" && (key == freightUnitKey || key == freightTotalKey) && !canCompleteBlank && (cell.State != FieldStateValid && cell.State != FieldStateZero || !customValuesMatch(desc, cell.Value, target)) {
			addBlock("freight_unconfirmed", key, "合同明细运费缺失或与订单不一致，请核对原合同")
		}
		strictAmount := desc.LogicalKey == "discounted_unit_price" || desc.LogicalKey == "discounted_total" || desc.LogicalKey == "receipt_amount"
		if stage != StageReceipt && desc.LogicalKey == "receipt_amount" {
			canFill := desc.Patchable && cell.State == FieldStateBlank && (stage == StageFirst || stage == StagePrePatch) && !deny.isDenied(row.RowID, key)
			confirmed := (cell.State == FieldStateValid || cell.State == FieldStateZero) && customValuesMatch(desc, cell.Value, target)
			if cell.State == FieldStateBlank {
				if canFill {
					row.AllowMask[key] = true
				} else if stage != StageFirst && stage != StagePrePatch {
					addBlock("receipt_amount_unconfirmed", key, fmt.Sprintf("行 %d 实收金额（%s）写入后仍为空", row.RowID, key))
				}
			} else if cell.State == FieldStateValid || cell.State == FieldStateZero {
				if confirmed || receiptAmountWriteAuthorized(key, cell.Value, target, stage, firstRow, sentFields) {
					cell.Locked = true
				} else {
					deny.denyCell(row.RowID, key, "实收金额在本次授权写入前已有值或与目标不一致")
					addBlock("receipt_amount_existing_conflict", key, "实收金额已有非空回款值或与订单计算值不一致，已保留原值并阻止覆盖")
				}
			} else {
				addBlock("receipt_amount_unconfirmed", key, fmt.Sprintf("行 %d 实收金额（%s）缺失、为空或格式无效", row.RowID, key))
			}
			row.CustomCells[key] = cell
			continue
		}
		if desc.LogicalKey == "receipt_amount" {
			row.CustomCells[key] = cell
			continue
		}
		if stage != StageReceipt && target != "" && strictAmount {
			canFill := desc.Patchable && cell.State == FieldStateBlank && (stage == StageFirst || stage == StagePrePatch) && !deny.isDenied(row.RowID, key)
			confirmed := (cell.State == FieldStateValid || cell.State == FieldStateZero) && customValuesMatch(desc, cell.Value, target)
			if !canFill && !confirmed {
				code := "discount_unconfirmed"
				if desc.LogicalKey == "receipt_amount" {
					code = "receipt_amount_unconfirmed"
				}
				addBlock(code, key, fmt.Sprintf("行 %d %s（%s）缺失或与订单不一致，请核对原合同", row.RowID, desc.Label, key))
			}
		}
		if selectedAddress && desc.LogicalKey == "logistics_company" {
			canFill := cell.State == FieldStateBlank && (stage == StageFirst || stage == StagePrePatch)
			if target == "" || !canFill && (cell.State != FieldStateValid || cell.Value != target) {
				addBlock("shipping_logistics_unconfirmed", key, fmt.Sprintf("行 %d 物流公司未核实或与所选值不同，禁止设址及关联", row.RowID))
			}
		}

		var beforeCell ObservedCell
		hasBefore := false
		if prevRow != nil {
			if bc, ok := prevRow.CustomCells[key]; ok {
				beforeCell = bc
				hasBefore = true
			}
		} else if firstRow != nil {
			if bc, ok := firstRow.CustomCells[key]; ok {
				beforeCell = bc
				hasBefore = true
			}
		}
		if hasBefore && (beforeCell.State != cell.State || beforeCell.Value != cell.Value) {
			delta.HasChanges = true
			kind := "changed"
			if beforeCell.State == FieldStateBlank && cell.State == FieldStateValid && target != "" && customValuesMatch(desc, cell.Value, target) {
				kind = "confirmed"
			}
			delta.Cells = append(delta.Cells, CellDelta{
				RowID:         row.RowID,
				SnapshotIndex: row.SnapshotIndex,
				FieldKey:      key,
				BeforeState:   beforeCell.State,
				BeforeValue:   beforeCell.Value,
				AfterState:    cell.State,
				AfterValue:    cell.Value,
				Kind:          kind,
			})
		}

		// Monotonic Deny: any non-blank observation permanently forbids writing this cell.
		if cell.State != FieldStateBlank && !systemZero {
			deny.denyCell(row.RowID, key, fmt.Sprintf("stage=%s observed %s", stage, cell.State))
		}
		// If first read was NOT explicit blank, cell can never become authorized later.
		firstWasBlank := cell.State == FieldStateBlank || systemZero
		if firstRow != nil {
			fc, ok := firstRow.CustomCells[key]
			firstWasBlank = ok && (fc.State == FieldStateBlank || fillableDetailCell(*firstRow, key, desc) && fc.State == FieldStateZero)
			if !firstWasBlank {
				deny.denyCell(row.RowID, key, "first read was not explicit blank")
			}
		}

		// Rule 1: Confirmed/Locked cell MUST NEVER change, become blank, disappear, null, zero, or invalid.
		if lockedVal, isLocked := lockedRow[key]; isLocked && lockedVal != "" {
			if (cell.State != FieldStateValid && !(cell.State == FieldStateZero && desc.Kind == FieldKindNumericCol)) || !customValuesMatch(desc, cell.Value, lockedVal) {
				deny.denyCell(row.RowID, key, "locked cell lost or drifted")
				addBlock("confirmed_cell_lost_or_drifted", key, fmt.Sprintf("行 %d 已确认字段 %s（%s）发生变更或丢失（原值 %q，当前状态 %s 值 %q），已冻结", row.RowID, desc.Label, key, lockedVal, cell.State, cell.Value))
				row.CustomCells[key] = cell
				continue
			}
			cell.Locked = true
			row.CustomCells[key] = cell
			continue
		}

		// Rule 2: If a previously observed non-blank value (e.g. Valid/Zero/Null) disappeared or turned blank, block!
		if hasBefore && (beforeCell.State == FieldStateValid || beforeCell.State == FieldStateZero || beforeCell.State == FieldStateNull) {
			if prevRow != nil && fillableDetailCell(*prevRow, key, desc) && beforeCell.State == FieldStateZero && (stage == StagePostPatch || stage == StagePreAddress || stage == StageFinal) && customValuesMatch(desc, cell.Value, target) {
				hasBefore = false
			}
			if hasBefore && (cell.State != beforeCell.State || cell.Value != beforeCell.Value && !(desc.Kind == FieldKindNumericCol && customValuesMatch(desc, cell.Value, beforeCell.Value))) {
				deny.denyCell(row.RowID, key, "observed non-blank cell drifted")
				addBlock("observed_cell_drifted", key, fmt.Sprintf("行 %d 字段 %s（%s）已有值在后续读取中发生变更（%s/%q → %s/%q），已冻结", row.RowID, desc.Label, key, beforeCell.State, beforeCell.Value, cell.State, cell.Value))
				row.CustomCells[key] = cell
				continue
			}
		}
		isSplit4102 := line.IsSplit && desc.LogicalKey == "business_type"
		isSplit4089 := line.IsSplit && desc.LogicalKey == "discount_policy" && target != ""

		switch desc.Kind {
		case FieldKindCategory:
			// Category field (4102 business_type): 0, null, invalid, opposite value MUST freeze for ALL rows (ordinary & split).
			switch cell.State {
			case FieldStateZero, FieldStateNull, FieldStateInvalid:
				addBlock("category_invalid_state", key, fmt.Sprintf("行 %d 业务类型字段 %s 存在非法值（状态 %s，值 %q），已冻结", row.RowID, key, cell.State, cell.Value))
			case FieldStateValid:
				if target != "" && cell.Value != target {
					addBlock("category_conflict", key, fmt.Sprintf("行 %d 业务类型字段 %s 已有相反分类值「%s」（期望「%s」），保留人工值并冻结", row.RowID, key, cell.Value, target))
				} else {
					cell.Locked = true
				}
			case FieldStateMissing:
				if isSplit4102 {
					addBlock("split_required_missing", key, fmt.Sprintf("拆分搭赠行 %d 缺少必填业务类型列 %s（4102）", row.RowID, key))
				} else if target != "" && stage == StageFinal {
					addWarn("detail_field_missing", key, fmt.Sprintf("智邦合同明细回读缺键：%s（%s）——该明细行里没有这一列，请核对键名是否属于该实例", desc.Label, key))
				}
			case FieldStateBlank:
				if stage == StageFirst || stage == StagePrePatch {
					if desc.Patchable && target != "" && firstWasBlank && !deny.isDenied(row.RowID, key) {
						row.AllowMask[key] = true
					}
				} else {
					if isSplit4102 {
						addBlock("split_required_blank", key, fmt.Sprintf("拆分搭赠行 %d 业务类型回读仍为空（应为「%s」），暂不自动关联", row.RowID, target))
					} else if target != "" && stage == StageFinal {
						addWarn("business_type_unconfirmed", key, fmt.Sprintf("智邦合同明细业务类型回读不一致（行 %d 应为「%s」）；请在智邦合同详情手工核对", row.RowID, target))
					}
				}
			}

		case FieldKindNumericCol:
			// Numeric advisory columns (F1/F2/R1/R2): 0 is VALID and FORBIDDEN to write!
			switch cell.State {
			case FieldStateInvalid:
				addBlock("numeric_col_invalid", key, fmt.Sprintf("行 %d 数值列 %s（%s）格式非法（%q）", row.RowID, desc.Label, key, cell.Value))
			case FieldStateZero:
				if desc.LogicalKey == "receipt_amount" {
					if target != "0.00" || deny.isDenied(row.RowID, key) {
						addBlock("receipt_amount_existing_conflict", key, "实收金额已有非空或曾有值，已保留原值并阻止覆盖")
					}
					break
				}
				if systemZero && firstWasBlank && desc.Patchable && target != "" && !deny.isDenied(row.RowID, key) && (stage == StageFirst || stage == StagePrePatch) {
					row.AllowMask[key] = true
				}
				if target != "" {
					if customValuesMatch(desc, cell.Value, target) {
						cell.Locked = true
					} else if stage == StageFinal {
						addWarn("advisory_mismatch", key, fmt.Sprintf("智邦已回写明细字段但值与提交不一致：%s（%s）", desc.Label, key))
					}
				}
			case FieldStateValid:
				if desc.LogicalKey == "receipt_amount" {
					if !customValuesMatch(desc, cell.Value, target) || deny.isDenied(row.RowID, key) {
						addBlock("receipt_amount_existing_conflict", key, "实收金额已有非空回款值，已保留原值并阻止覆盖")
					}
					break
				}
				if target != "" {
					if customValuesMatch(desc, cell.Value, target) {
						cell.Locked = true
					} else if stage == StageFinal {
						addWarn("advisory_mismatch", key, fmt.Sprintf("智邦已回写明细字段但值与提交不一致：%s（%s）", desc.Label, key))
					}
				}
			case FieldStateMissing:
				if target != "" && stage == StageFinal {
					addWarn("detail_field_missing", key, fmt.Sprintf("智邦合同明细回读缺键：%s（%s）——该明细行里没有这一列，请核对键名是否属于该实例", desc.Label, key))
				}
			case FieldStateNull:
				if target != "" && stage == StageFinal {
					addWarn("advisory_null", key, fmt.Sprintf("智邦合同明细字段为 null：%s（%s）", desc.Label, key))
				}
			case FieldStateBlank:
				if stage == StageFirst || stage == StagePrePatch {
					if desc.Patchable && target != "" && firstWasBlank && !deny.isDenied(row.RowID, key) {
						row.AllowMask[key] = true
					}
				} else if target != "" && stage == StageFinal {
					addWarn("advisory_blank", key, fmt.Sprintf("智邦合同明细回读为空串：%s（%s）——键已存在但值为空（页面未填或保存未落库），不算缺键", desc.Label, key))
				}
			}

		default:
			// Text custom columns (4089 discount_policy, FM, 4023).
			switch cell.State {
			case FieldStateInvalid:
				addBlock("custom_text_invalid", key, fmt.Sprintf("行 %d 明细自定义列 %s（%s）格式非法", row.RowID, desc.Label, key))
			case FieldStateNull:
				if isSplit4089 {
					addBlock("split_discount_policy_null", key, fmt.Sprintf("拆分搭赠行 %d 优惠政策（4089）为 null，暂不自动关联", row.RowID))
				} else if target != "" && stage == StageFinal {
					addWarn("advisory_null", key, fmt.Sprintf("智邦合同明细字段为 null：%s（%s）", desc.Label, key))
				}
			case FieldStateMissing:
				if isSplit4089 {
					addBlock("split_discount_policy_missing", key, fmt.Sprintf("拆分搭赠行 %d 优惠政策（4089）回读缺键，暂不自动关联", row.RowID))
				} else if target != "" && stage == StageFinal {
					addWarn("detail_field_missing", key, fmt.Sprintf("智邦合同明细回读缺键：%s（%s）——该明细行里没有这一列，请核对键名是否属于该实例", desc.Label, key))
				}
			case FieldStateValid, FieldStateZero:
				if target != "" {
					if customValuesMatch(desc, cell.Value, target) {
						cell.Locked = true
					} else if isSplit4089 {
						addBlock("split_discount_policy_mismatch", key, fmt.Sprintf("拆分搭赠行 %d 优惠政策（4089）回读不一致（应为「%s」，实际「%s」），暂不自动关联", row.RowID, target, cell.Value))
					} else if stage == StageFinal {
						addWarn("advisory_mismatch", key, fmt.Sprintf("智邦已回写明细字段但值与提交不一致：%s（%s）", desc.Label, key))
					}
				}
			case FieldStateBlank:
				if stage == StageFirst || stage == StagePrePatch {
					if desc.Patchable && target != "" && firstWasBlank && !deny.isDenied(row.RowID, key) {
						row.AllowMask[key] = true
					}
				} else {
					if isSplit4089 {
						addBlock("split_discount_policy_blank", key, fmt.Sprintf("拆分搭赠行 %d 优惠政策（4089）回读为空（应为「%s」），暂不自动关联", row.RowID, target))
					} else if target != "" && stage == StageFinal {
						addWarn("advisory_blank", key, fmt.Sprintf("智邦合同明细回读为空串：%s（%s）——键已存在但值为空（页面未填或保存未落库），不算缺键", desc.Label, key))
					}
				}
			}
		}
		row.CustomCells[key] = cell
	}
}

// EvaluateContract is the SOLE pure evaluation entry point for contract receipt and
// detail observations across all stages. Callers must pass only FrozenIntent + Wire + Prior.
func EvaluateContract(stage EvaluateStage, frozenIntent FrozenIntent, wire Wire, prior *PriorObservation) Observation {
	return evaluateContractWithInitialFreight(stage, frozenIntent, wire, prior, nil)
}

func evaluateContractWithInitialFreight(stage EvaluateStage, frozenIntent FrozenIntent, wire Wire, prior *PriorObservation, initial *initialFreightEvidence) Observation {
	obs := Observation{
		Stage:            stage,
		Endpoint:         wire.Endpoint,
		RequestDigest:    wire.RequestDigest,
		TransportOutcome: wire.TransportOutcome,
		HTTP:             wire.HTTP,
		Deny:             newWriteDeny(),
		Delta: ObservationDelta{
			ToStage: stage,
		},
	}
	if prior != nil {
		obs.Deny = cloneWriteDeny(prior.Deny)
		obs.PrevDigest = prior.ObservationDigest
		obs.Delta.FromStage = prior.Stage
		obs.Delta.FromDigest = prior.ObservationDigest
		for _, pb := range prior.PriorBlockers {
			if pb.FatalFreeze {
				obs.Blockers = append(obs.Blockers, pb)
				obs.Deny.BlockAllWrites = true
				obs.Delta.HasConflicts = true
			}
		}
	}

	finalize := func() Observation {
		hasFatal := len(obs.Blockers) > 0
		if hasFatal {
			obs.Deny.BlockAllWrites = true
			for i := range obs.Rows {
				obs.Rows[i].AllowMask = map[string]bool{}
			}
		}
		canWrite := false
		if (stage == StageFirst || stage == StagePrePatch) && !hasFatal && !obs.Deny.BlockAllWrites && obs.Binding != nil {
			for _, row := range obs.Rows {
				for _, allowed := range row.AllowMask {
					if allowed {
						canWrite = true
						break
					}
				}
				if canWrite {
					break
				}
			}
		}
		obs.CanWriteDetail = canWrite
		obs.CanAttach = stage == StageFinal && !hasFatal && obs.Binding != nil && !obs.Delta.HasConflicts
		obs.Digest = ComputeObservationDigest(obs)
		return obs
	}

	switch stage {
	case StageReceipt, StageFirst, StagePrePatch, StagePostPatch, StagePreAddress, StageFinal:
	default:
		obs.Blockers = append(obs.Blockers, ObservationBlocker{
			Code:          "invalid_stage",
			FatalFreeze:   true,
			SnapshotIndex: -1,
			Message:       fmt.Sprintf("不支持的合同判定阶段 %q", stage),
		})
		return finalize()
	}

	if expectedEP := expectedEndpointForStage(stage); wire.Endpoint != expectedEP {
		obs.Blockers = append(obs.Blockers, ObservationBlocker{
			Code:          "wire_endpoint_stage_mismatch",
			FatalFreeze:   true,
			SnapshotIndex: -1,
			Message:       fmt.Sprintf("阶段 %s 要求端点 %s，实际收到 %q", stage, expectedEP, wire.Endpoint),
		})
		return finalize()
	}

	if intentBlockers := validateFrozenIntent(frozenIntent); len(intentBlockers) > 0 {
		obs.Blockers = append(obs.Blockers, intentBlockers...)
		return finalize()
	}
	if ambiguousContractLines(frozenIntent) {
		obs.Blockers = append(obs.Blockers, ObservationBlocker{Code: "ambiguous_multi_solution", FatalFreeze: true, SnapshotIndex: -1, Message: "无法唯一对应智邦明细，已暂停写入和审批，请人工核对原合同"})
		return finalize()
	}

	if prior != nil {
		if (prior.HasFirstRead || prior.ObservationSeq > 0 || prior.ObservationDigest != "") && !isSHA256Hex(prior.ObservationDigest) {
			obs.Blockers = append(obs.Blockers, ObservationBlocker{
				Code:          "invalid_prior_digest",
				FatalFreeze:   true,
				SnapshotIndex: -1,
				Message:       "前序观察摘要格式非法，禁止继续判定",
			})
			return finalize()
		}
		if stage == StageFirst && prior.HasFirstRead {
			obs.Blockers = append(obs.Blockers, ObservationBlocker{
				Code:          "duplicate_first_read",
				FatalFreeze:   true,
				SnapshotIndex: -1,
				Message:       "首读阶段禁止重复进入或重建行绑定",
			})
			return finalize()
		}
		if stage == StageReceipt && prior.Stage == StageReceipt {
			obs.Blockers = append(obs.Blockers, ObservationBlocker{
				Code:          "duplicate_receipt",
				FatalFreeze:   true,
				SnapshotIndex: -1,
				Message:       "新增回执阶段禁止重复进入",
			})
			return finalize()
		}
		if prior.Stage != "" && stageRank(stage) < stageRank(prior.Stage) {
			obs.Blockers = append(obs.Blockers, ObservationBlocker{
				Code:          "stage_regression",
				FatalFreeze:   true,
				SnapshotIndex: -1,
				Message:       fmt.Sprintf("禁止合同判定阶段回退（%s → %s）", prior.Stage, stage),
			})
			return finalize()
		}
		if (stage == StageFirst || stage == StagePrePatch) && len(prior.SentSubset) > 0 {
			obs.Blockers = append(obs.Blockers, ObservationBlocker{
				Code:          "write_already_consumed",
				FatalFreeze:   true,
				SnapshotIndex: -1,
				Message:       "明细补写额度已消费，禁止再次授权补写",
			})
			return finalize()
		}
	}

	// Step 1: Validate raw JSON / UTF-8 / duplicate keys / envelope before any field reads.
	doc, hasDoc, rawDigest, wireBlocker := extractWireDocument(stage, wire)
	obs.RawDigest = rawDigest
	if wireBlocker != nil {
		obs.Blockers = append(obs.Blockers, *wireBlocker)
		return finalize()
	}

	// Step 2: Receipt stage handling (rows optional, never creates Binding, never invents blanks).
	if stage == StageReceipt {
		if !hasDoc {
			return finalize()
		}
		ident, hdrBlockers := verifyHeaderAgainstIntent(stage, frozenIntent, doc)
		obs.Identity = ident
		obs.Blockers = append(obs.Blockers, hdrBlockers...)

		rawRows, rowsPresent, rowsBlocker := extractRowSlice(doc)
		obs.Identity.RowsPresent = rowsPresent
		obs.Identity.RowCount = len(rawRows)
		if rowsBlocker != nil {
			obs.Blockers = append(obs.Blockers, *rowsBlocker)
			return finalize()
		}
		if !rowsPresent || len(rawRows) == 0 {
			return finalize()
		}
		if len(rawRows) > len(frozenIntent.Lines) {
			obs.Blockers = append(obs.Blockers, ObservationBlocker{
				Code:          "receipt_row_count_exceeds_intent",
				FatalFreeze:   true,
				SnapshotIndex: -1,
				FieldKey:      "contractlist",
				Message:       fmt.Sprintf("合同回执明细行数（%d）超过订单预期行数（%d）", len(rawRows), len(frozenIntent.Lines)),
			})
			return finalize()
		}
		parsedReceiptRows := make([]ObservedRow, 0, len(rawRows))
		seenIDs := map[int64]bool{}
		for _, rawRow := range rawRows {
			parsed, rowBlockers := parseObservedRow(stage, rawRow, frozenIntent, ident.RemoteOrd)
			obs.Blockers = append(obs.Blockers, rowBlockers...)
			if parsed.RowIDState == FieldStateValid {
				if seenIDs[parsed.RowID] {
					obs.Blockers = append(obs.Blockers, ObservationBlocker{
						Code:          "receipt_duplicate_row_id",
						FatalFreeze:   true,
						RowID:         parsed.RowID,
						SnapshotIndex: -1,
						Message:       fmt.Sprintf("合同回执明细存在重复行 ID %d", parsed.RowID),
					})
				}
				seenIDs[parsed.RowID] = true
			}
			parsed.AllowMask = map[string]bool{}
			parsedReceiptRows = append(parsedReceiptRows, parsed)
		}
		assigned, unique, unmatchedIdx, noInjective := matchReceiptRowsInjective(parsedReceiptRows, frozenIntent.Lines, frozenIntent.FieldTable)
		for _, r := range unmatchedIdx {
			obs.Deny.BlockAllWrites = true
			obs.Blockers = append(obs.Blockers, ObservationBlocker{
				Code:          "receipt_row_unmatched",
				FatalFreeze:   true,
				RowID:         parsedReceiptRows[r].RowID,
				SnapshotIndex: -1,
				Message:       fmt.Sprintf("合同回执第 %d 行与订单预期明细不匹配，阻断补写授权", r+1),
			})
		}
		if noInjective {
			obs.Deny.BlockAllWrites = true
			obs.Blockers = append(obs.Blockers, ObservationBlocker{
				Code:          "receipt_injective_matching_failed",
				FatalFreeze:   true,
				SnapshotIndex: -1,
				Message:       "合同回执多行争夺同一预期明细位置，无法建立全局单射，阻断放行",
			})
		}
		for idx := range parsedReceiptRows {
			parsed := &parsedReceiptRows[idx]
			if unique[idx] && assigned[idx] >= 0 {
				parsed.SnapshotIndex = assigned[idx]
				line := frozenIntent.Lines[assigned[idx]]
				for _, desc := range frozenIntent.FieldTable.RowCustomFields {
					key := customFieldWireKey(desc)
					if key == "" || key == contractBase {
						continue
					}
					cell := parsed.CustomCells[key]
					if desc.LogicalKey == "receipt_amount" {
						if cell.State == FieldStateValid || cell.State == FieldStateZero {
							target := lineTargetForCustomField(line, desc)
							if customValuesMatch(desc, cell.Value, target) {
								cell.Locked = true
							} else {
								obs.Deny.denyCell(parsed.RowID, key, "add receipt already contained non-target receipt amount")
								obs.Blockers = append(obs.Blockers, ObservationBlocker{Code: "receipt_amount_existing_conflict", FatalFreeze: true, RowID: parsed.RowID, SnapshotIndex: parsed.SnapshotIndex, FieldKey: key, Message: "新增回执实收金额已有非空值并与订单不一致，保留现值并冻结"})
							}
						} else if cell.State == FieldStateMissing || cell.State == FieldStateNull || cell.State == FieldStateInvalid {
							// An add response may omit or serialize this auxiliary field. Keep
							// the receipt unbound and deny writes until a later detail read
							// confirms the target. Existing values remain frozen above.
							if parsed.RowID > 0 {
								obs.Deny.denyCell(parsed.RowID, key, "add receipt receipt amount is unbound")
							} else {
								obs.Deny.denyGlobalKey(key, "add receipt receipt amount is unbound")
							}
						}
					} else if cell.State != FieldStateMissing && cell.State != FieldStateBlank {
						if parsed.RowID > 0 {
							obs.Deny.denyCell(parsed.RowID, key, "receipt observed "+string(cell.State))
						} else {
							obs.Deny.denyGlobalKey(key, "receipt observed "+string(cell.State)+" without row id")
						}
					}
					target := lineTargetForCustomField(line, desc)
					if desc.Kind == FieldKindCategory {
						if cell.State == FieldStateZero || cell.State == FieldStateNull || cell.State == FieldStateInvalid {
							obs.Blockers = append(obs.Blockers, ObservationBlocker{
								Code:          "receipt_category_invalid",
								FatalFreeze:   true,
								RowID:         parsed.RowID,
								SnapshotIndex: parsed.SnapshotIndex,
								FieldKey:      key,
								Message:       fmt.Sprintf("合同回执第 %d 行业务类型 %s 值非法（%s）", idx+1, key, cell.State),
							})
						} else if cell.State == FieldStateValid {
							if target != "" && cell.Value != target {
								obs.Blockers = append(obs.Blockers, ObservationBlocker{
									Code:          "receipt_category_conflict",
									FatalFreeze:   true,
									RowID:         parsed.RowID,
									SnapshotIndex: parsed.SnapshotIndex,
									FieldKey:      key,
									Message:       fmt.Sprintf("合同回执第 %d 行业务类型已有相反值「%s」（期望「%s」）", idx+1, cell.Value, target),
								})
							} else {
								cell.Locked = true
							}
						}
					} else if cell.State == FieldStateValid && cell.Value != "" {
						cell.Locked = true
					}
					parsed.CustomCells[key] = cell
				}
			} else if len(unmatchedIdx) == 0 && !noInjective {
				obs.Deny.BlockAllWrites = true
				obs.Deny.Reasons["receipt_partial_ambiguous"] = "合同回执部分行无法唯一定位，阻断补写授权"
				for _, desc := range frozenIntent.FieldTable.RowCustomFields {
					key := customFieldWireKey(desc)
					if key == "" || key == contractBase {
						continue
					}
					cell := parsed.CustomCells[key]
					if desc.Kind == FieldKindCategory {
						if cell.State == FieldStateZero || cell.State == FieldStateNull || cell.State == FieldStateInvalid {
							obs.Blockers = append(obs.Blockers, ObservationBlocker{
								Code:          "receipt_category_invalid",
								FatalFreeze:   true,
								RowID:         parsed.RowID,
								SnapshotIndex: -1,
								FieldKey:      key,
								Message:       fmt.Sprintf("合同回执第 %d 行业务类型 %s 值非法（%s）", idx+1, key, cell.State),
							})
						}
					}
				}
			}
		}
		obs.Rows = parsedReceiptRows
		return finalize()
	}

	// Step 3: Detail stages (StageFirst / StagePrePatch / StagePostPatch / StagePreAddress / StageFinal).
	isInitialFirstRead := stage == StageFirst && (prior == nil || !prior.HasFirstRead)
	if !isInitialFirstRead {
		if prior == nil || !prior.HasFirstRead {
			obs.Blockers = append(obs.Blockers, ObservationBlocker{
				Code:          "missing_first_read_baseline",
				FatalFreeze:   true,
				SnapshotIndex: -1,
				Message:       fmt.Sprintf("阶段 %s 缺少首读基线，禁止重新绑定或放行", stage),
			})
			return finalize()
		}
		if err := VerifyBinding(prior.Binding, frozenIntent); err != nil {
			obs.Blockers = append(obs.Blockers, ObservationBlocker{
				Code:          "invalid_prior_binding",
				FatalFreeze:   true,
				SnapshotIndex: -1,
				Message:       "首读行绑定校验失败：" + err.Error(),
			})
			return finalize()
		}
		if err := verifyPriorRowMapDomain(prior.Binding, prior.FirstReadRows, "FirstReadRows"); err != nil {
			obs.Blockers = append(obs.Blockers, ObservationBlocker{
				Code:          "missing_first_read_rows",
				FatalFreeze:   true,
				SnapshotIndex: -1,
				Message:       "首读行基线域校验失败：" + err.Error(),
			})
			return finalize()
		}
		if err := verifyPriorRowMapDomain(prior.Binding, prior.LatestRows, "LatestRows"); err != nil {
			obs.Blockers = append(obs.Blockers, ObservationBlocker{
				Code:          "missing_latest_rows",
				FatalFreeze:   true,
				SnapshotIndex: -1,
				Message:       "最近完整行基线域校验失败：" + err.Error(),
			})
			return finalize()
		}
		obs.Binding = cloneBinding(prior.Binding)
	}

	ident, hdrBlockers := verifyHeaderAgainstIntent(stage, frozenIntent, doc)
	obs.Identity = ident
	obs.Blockers = append(obs.Blockers, hdrBlockers...)

	rawRows, rowsPresent, rowsBlocker := extractRowSlice(doc)
	obs.Identity.RowsPresent = rowsPresent
	obs.Identity.RowCount = len(rawRows)
	if rowsBlocker != nil {
		obs.Blockers = append(obs.Blockers, *rowsBlocker)
		return finalize()
	}
	if !rowsPresent {
		obs.Blockers = append(obs.Blockers, ObservationBlocker{
			Code:          "rows_missing",
			FatalFreeze:   true,
			SnapshotIndex: -1,
			FieldKey:      "contractlist",
			Message:       "智邦合同详情缺少 contractlist 明细列表",
		})
		return finalize()
	}
	if len(rawRows) != len(frozenIntent.Lines) {
		obs.Blockers = append(obs.Blockers, ObservationBlocker{
			Code:          "row_count_mismatch",
			FatalFreeze:   true,
			SnapshotIndex: -1,
			FieldKey:      "contractlist",
			Message:       fmt.Sprintf("智邦合同明细行数（%d）与订单预期行数（%d）不一致", len(rawRows), len(frozenIntent.Lines)),
		})
		return finalize()
	}

	parsedRows := make([]ObservedRow, 0, len(rawRows))
	version, _ := doc["contract_version"].(string)
	initialVerified := initial.matches(rawRows, version, initialBinding(initial))
	seenRowIDs := map[int64]bool{}
	for _, rawRow := range rawRows {
		parsed, rowBlockers := parseObservedRow(stage, rawRow, frozenIntent, ident.RemoteOrd)
		if initialVerified && completionEnabled(frozenIntent) && initial.Rows[parsed.RowID].Source == "system" && initial.Rows[parsed.RowID].Value == "0" && (stage == StageFirst || stage == StagePrePatch) {
			parsed.SystemFreight = initial
		}
		obs.Blockers = append(obs.Blockers, rowBlockers...)
		if parsed.RowIDState == FieldStateValid {
			if seenRowIDs[parsed.RowID] {
				obs.Blockers = append(obs.Blockers, ObservationBlocker{
					Code:          "duplicate_row_id",
					FatalFreeze:   true,
					RowID:         parsed.RowID,
					SnapshotIndex: -1,
					FieldKey:      "Id",
					Message:       fmt.Sprintf("智邦合同明细存在重复行 ID %d", parsed.RowID),
				})
			}
			seenRowIDs[parsed.RowID] = true
		}
		parsedRows = append(parsedRows, parsed)
	}

	if len(obs.Blockers) > 0 {
		obs.Rows = parsedRows
		return finalize()
	}

	n := len(frozenIntent.Lines)
	var assignedByLine []ObservedRow
	receiptRowByIndex := map[int]ObservedRow{}
	receiptLockedByIndex := map[int]map[string]string{}

	if isInitialFirstRead {
		slices.SortFunc(parsedRows, func(a, b ObservedRow) int {
			return cmp.Compare(a.RowID, b.RowID)
		})
		// Enforce StageReceipt hard constraints when prior carries receipt rows.
		receiptForcedRowID := map[int]int64{}
		receiptForcedIndexByRowID := map[int64]int{}
		if prior != nil && !prior.HasFirstRead && len(prior.LatestRows) > 0 {
			parsedByID := make(map[int64]bool, len(parsedRows))
			for _, pr := range parsedRows {
				parsedByID[pr.RowID] = true
			}
			for rowKey, rr := range prior.LatestRows {
				if rr.SnapshotIndex < 0 || rr.SnapshotIndex >= n {
					continue
				}
				if existing, dup := receiptRowByIndex[rr.SnapshotIndex]; dup && existing.RowID != rr.RowID {
					obs.Rows = parsedRows
					obs.Blockers = append(obs.Blockers, ObservationBlocker{
						Code:          "receipt_duplicate_position",
						FatalFreeze:   true,
						RowID:         rr.RowID,
						SnapshotIndex: rr.SnapshotIndex,
						Message:       fmt.Sprintf("回执存在多行指向同一快照位置 %d，禁止首读绑定", rr.SnapshotIndex),
					})
					return finalize()
				}
				receiptRowByIndex[rr.SnapshotIndex] = rr
				if lockedMap := prior.LockedCells[rowKey]; len(lockedMap) > 0 {
					receiptLockedByIndex[rr.SnapshotIndex] = lockedMap
				}
				if rr.RowID > 0 {
					if !parsedByID[rr.RowID] {
						obs.Rows = parsedRows
						obs.Blockers = append(obs.Blockers, ObservationBlocker{
							Code:          "receipt_row_id_moved",
							FatalFreeze:   true,
							RowID:         rr.RowID,
							SnapshotIndex: rr.SnapshotIndex,
							Message:       fmt.Sprintf("新增回执已确认明细行 ID %d（快照位置 %d）在首读中丢失或换号，已冻结", rr.RowID, rr.SnapshotIndex),
						})
						return finalize()
					}
					receiptForcedRowID[rr.SnapshotIndex] = rr.RowID
					receiptForcedIndexByRowID[rr.RowID] = rr.SnapshotIndex
				}
			}
		}
		edges := make([][]bool, n)
		for i := 0; i < n; i++ {
			edges[i] = make([]bool, n)
			for j := 0; j < n; j++ {
				if wantID, forced := receiptForcedRowID[i]; forced && parsedRows[j].RowID != wantID {
					continue
				}
				if forcedIdx, taken := receiptForcedIndexByRowID[parsedRows[j].RowID]; taken && forcedIdx != i {
					continue
				}
				if ok, _ := rowMatchesLineForStage(parsedRows[j], frozenIntent.Lines[i], frozenIntent.FieldTable, StageFirst); ok {
					edges[i][j] = true
					if frozenIntent.CrossCheck {
						for other, candidate := range frozenIntent.Lines {
							matches, _ := rowMatchesLineForStage(parsedRows[j], candidate, frozenIntent.FieldTable, StageFirst)
							if other != i && matches && !linesInterchangeable(frozenIntent.Lines[i], candidate) && !freshSplitPair(frozenIntent, frozenIntent.Lines[i], candidate, parsedRows[j]) && !rowTargetsConfirmed(parsedRows[j], frozenIntent.Lines[i], frozenIntent.FieldTable) {
								edges[i][j] = false
								break
							}
						}
					}
				}
			}
		}
		matchL, _, ok := findPerfectMatching(n, edges)
		if !ok {
			obs.Rows = parsedRows
			obs.Blockers = append(obs.Blockers, ObservationBlocker{
				Code:          "row_matching_failed",
				FatalFreeze:   true,
				SnapshotIndex: -1,
				Message:       "智邦合同明细与订单预期行无法建立严格一一匹配（含前导零文本、数量、单价、同行优惠、单位或严格原生列差异）",
			})
			return finalize()
		}

		adj := make([][]int, n)
		for i := 0; i < n; i++ {
			for k := 0; k < n; k++ {
				if i != k && edges[i][matchL[k]] {
					adj[i] = append(adj[i], k)
				}
			}
		}
		sccs := tarjanSCC(n, adj)
		finalMatch := slices.Clone(matchL)

		var locked map[int64]map[string]string
		if prior != nil {
			locked = prior.LockedCells
		}

		for _, comp := range sccs {
			if len(comp) < 2 {
				continue
			}
			baseIdx := comp[0]
			baseLine := frozenIntent.Lines[baseIdx]
			baseRow := cloneObservedRow(parsedRows[matchL[baseIdx]])
			baseRow.AllowMask = computeInitialAllowMask(baseRow, baseLine, frozenIntent.FieldTable, obs.Deny)

			interchangeable := true
			for _, idx := range comp[1:] {
				curLine := frozenIntent.Lines[idx]
				curRow := cloneObservedRow(parsedRows[matchL[idx]])
				curRow.AllowMask = computeInitialAllowMask(curRow, curLine, frozenIntent.FieldTable, obs.Deny)
				if (!linesInterchangeable(baseLine, curLine) && !freshSplitPair(frozenIntent, baseLine, curLine, baseRow) && !readOnlyRowsEquivalent(frozenIntent, baseLine, curLine, baseRow, curRow)) || !observedRowsInterchangeable(baseRow, curRow, obs.Deny, locked) {
					interchangeable = false
					break
				}
			}
			if !interchangeable {
				obs.Rows = parsedRows
				obs.Blockers = append(obs.Blockers, ObservationBlocker{
					Code:          "ambiguous_multi_solution",
					FatalFreeze:   true,
					SnapshotIndex: -1,
					Message:       "智邦合同存在多解同名同规格明细行且本地业务来源/拆分/目标或远端保护状态不可互换，禁止猜测绑定",
				})
				return finalize()
			}
			sortedLines := slices.Clone(comp)
			slices.Sort(sortedLines)
			sortedRows := make([]int, len(comp))
			for k, li := range comp {
				sortedRows[k] = matchL[li]
			}
			slices.SortFunc(sortedRows, func(a, b int) int {
				return cmp.Compare(parsedRows[a].RowID, parsedRows[b].RowID)
			})
			for k, li := range sortedLines {
				finalMatch[li] = sortedRows[k]
			}
		}

		remoteOrd := frozenIntent.ExpectedRemoteOrd
		if remoteOrd <= 0 {
			remoteOrd = frozenIntent.CandidateOrd
		}
		if remoteOrd <= 0 {
			remoteOrd = ident.RemoteOrd
		}
		binding := Binding{
			ProtocolVersion: frozenIntent.ProtocolVersion,
			MappingVersion:  frozenIntent.MappingVersion,
			Attempt:         frozenIntent.Attempt,
			RemoteOrd:       remoteOrd,
			RowCount:        n,
			IndexToRowID:    make(map[int]int64, n),
			RowIDToIndex:    make(map[int64]int, n),
		}
		assignedByLine = make([]ObservedRow, n)
		for idx := 0; idx < n; idx++ {
			row := parsedRows[finalMatch[idx]]
			row.SnapshotIndex = idx
			if rr, hasReceipt := receiptRowByIndex[idx]; hasReceipt {
				if drifts := compareReceiptRowAgainstFirstRead(row, rr); len(drifts) > 0 {
					obs.Delta.HasChanges = true
					obs.Delta.HasConflicts = true
					obs.Delta.NativeDrifts = append(obs.Delta.NativeDrifts, drifts...)
					obs.Blockers = append(obs.Blockers, ObservationBlocker{
						Code:          "receipt_native_row_drift",
						FatalFreeze:   true,
						RowID:         row.RowID,
						SnapshotIndex: idx,
						Message:       "首读明细行较新增回执发生漂移：" + strings.Join(drifts, "；"),
					})
				}
			}
			assignedByLine[idx] = row
			binding.IndexToRowID[idx] = row.RowID
			binding.RowIDToIndex[row.RowID] = idx
		}
		binding.Digest = ComputeBindingDigest(binding)
		obs.Binding = &binding
	} else {
		byRowID := make(map[int64]ObservedRow, n)
		for _, row := range parsedRows {
			byRowID[row.RowID] = row
		}
		assignedByLine = make([]ObservedRow, n)
		for idx := 0; idx < n; idx++ {
			expectedRowID := prior.Binding.IndexToRowID[idx]
			row, exists := byRowID[expectedRowID]
			if !exists {
				obs.Rows = parsedRows
				obs.Delta.HasConflicts = true
				obs.Delta.NativeDrifts = append(obs.Delta.NativeDrifts, fmt.Sprintf("绑定行 %d（快照行 %d）丢失或发生换号", expectedRowID, idx))
				obs.Blockers = append(obs.Blockers, ObservationBlocker{
					Code:          "bound_row_missing",
					FatalFreeze:   true,
					RowID:         expectedRowID,
					SnapshotIndex: idx,
					Message:       fmt.Sprintf("已绑定智邦明细行 %d 在后续读取中丢失或换号，已冻结", expectedRowID),
				})
				return finalize()
			}
			row.SnapshotIndex = idx
			if ok, reason := rowMatchesLineForStage(row, frozenIntent.Lines[idx], frozenIntent.FieldTable, stage); !ok {
				obs.Delta.HasConflicts = true
				obs.Delta.NativeDrifts = append(obs.Delta.NativeDrifts, fmt.Sprintf("行 %d %s", row.RowID, reason))
				obs.Blockers = append(obs.Blockers, ObservationBlocker{
					Code:          "bound_row_intent_mismatch",
					FatalFreeze:   true,
					RowID:         row.RowID,
					SnapshotIndex: idx,
					Message:       fmt.Sprintf("已绑定智邦明细行 %d 原生字段与订单不一致：%s", row.RowID, reason),
				})
			}
			if baseRow, ok := prior.FirstReadRows[expectedRowID]; ok {
				drifts := compareNativeRowAgainstBaselineWithIntent(row, baseRow, &frozenIntent.Lines[idx])
				if len(drifts) > 0 {
					obs.Delta.HasChanges = true
					obs.Delta.HasConflicts = true
					obs.Delta.NativeDrifts = append(obs.Delta.NativeDrifts, drifts...)
					obs.Blockers = append(obs.Blockers, ObservationBlocker{
						Code:          "native_row_drift",
						FatalFreeze:   true,
						RowID:         row.RowID,
						SnapshotIndex: idx,
						Message:       "智邦合同明细原生数据较首读发生漂移：" + strings.Join(drifts, "；"),
					})
				}
			}
			if latestRow, ok := prior.LatestRows[expectedRowID]; ok {
				drifts := compareNativeRowAgainstBaselineWithIntent(row, latestRow, &frozenIntent.Lines[idx])
				if len(drifts) > 0 {
					obs.Delta.HasChanges = true
					obs.Delta.HasConflicts = true
					obs.Delta.NativeDrifts = append(obs.Delta.NativeDrifts, drifts...)
					obs.Blockers = append(obs.Blockers, ObservationBlocker{
						Code:          "native_row_latest_drift",
						FatalFreeze:   true,
						RowID:         row.RowID,
						SnapshotIndex: idx,
						Message:       "智邦合同明细原生数据较最近一次读取发生漂移：" + strings.Join(drifts, "；"),
					})
				}
			}
			assignedByLine[idx] = row
		}
	}

	// Recompute wide-integer gross/discount/net sums across all bound rows on every full detail stage.
	detailDiscountSum := new(big.Int)
	detailNetSum := new(big.Int)
	for idx := 0; idx < n; idx++ {
		row := assignedByLine[idx]
		gross, ok := computeLineGrossCents(row.QuantityHundredths, row.PriceCents)
		if !ok {
			obs.Blockers = append(obs.Blockers, ObservationBlocker{
				Code:          "detail_row_gross_overflow",
				FatalFreeze:   true,
				RowID:         row.RowID,
				SnapshotIndex: idx,
				Message:       fmt.Sprintf("智邦合同明细行 %d 毛额宽整数溢出", row.RowID),
			})
			continue
		}
		disc := row.DiscountCents
		if row.DiscountState == FieldStateMissing {
			disc = 0
		}
		if disc < 0 || disc > gross {
			obs.Blockers = append(obs.Blockers, ObservationBlocker{
				Code:          "detail_row_discount_out_of_range",
				FatalFreeze:   true,
				RowID:         row.RowID,
				SnapshotIndex: idx,
				FieldKey:      "concessions",
				Message:       fmt.Sprintf("智邦合同明细行 %d 优惠(%d)超出毛额(%d)", row.RowID, disc, gross),
			})
			continue
		}
		detailDiscountSum.Add(detailDiscountSum, big.NewInt(disc))
		detailNetSum.Add(detailNetSum, big.NewInt(gross-disc))
	}
	if !detailDiscountSum.IsInt64() || detailDiscountSum.Int64() != frozenIntent.Header.DiscountCents {
		obs.Blockers = append(obs.Blockers, ObservationBlocker{
			Code:          "detail_discount_sum_mismatch",
			FatalFreeze:   true,
			SnapshotIndex: -1,
			FieldKey:      "concessions",
			Message:       fmt.Sprintf("智邦合同明细优惠合计(%s)与合同头优惠(%d)不一致", detailDiscountSum.String(), frozenIntent.Header.DiscountCents),
		})
	}
	if !detailNetSum.IsInt64() || detailNetSum.Int64() != frozenIntent.Header.TotalCents || ((obs.Identity.TotalState == FieldStateValid || obs.Identity.TotalState == FieldStateZero) && detailNetSum.Int64() != obs.Identity.TotalCents) {
		obs.Blockers = append(obs.Blockers, ObservationBlocker{
			Code:          "detail_net_sum_mismatch",
			FatalFreeze:   true,
			SnapshotIndex: -1,
			FieldKey:      cmp.Or(strings.TrimSpace(frozenIntent.FieldTable.DetailTotalKey), "Money1"),
			Message:       fmt.Sprintf("智邦合同明细净额合计(%s)与合同头应收总额(%d)不一致", detailNetSum.String(), frozenIntent.Header.TotalCents),
		})
	}

	for idx := 0; idx < n; idx++ {
		row := &assignedByLine[idx]
		// Legacy add initializes both totals to zero with a blank unit price.
		// Require the same untouched pair on both reads before the single save.
		if frozenIntent.CrossCheck && (stage == StageFirst || stage == StagePrePatch) && doc["SpStatus"] == "无需审批" {
			targets := frozenIntent.Lines[idx].TargetFields
			for total, unit := range map[string]string{freightTotalKey: freightUnitKey, rebateTotalKey: rebateUnitKey} {
				if targets[total] != "" && targets[unit] != "" && row.CustomCells[unit].State == FieldStateBlank && row.CustomCells[total].State == FieldStateZero {
					if row.InitialZeroPair == nil {
						row.InitialZeroPair = map[string]bool{}
					}
					row.InitialZeroPair[total] = true
				}
			}
		}
		if row.SystemFreight != nil {
			amount, state := parseExactFixed(frozenIntent.Lines[idx].TargetFields[freightTotalKey], 2)
			if state != FieldStateValid || amount <= 0 {
				row.SystemFreight = nil
			}
		}
		var firstRow *ObservedRow
		var prevRow *ObservedRow
		var lockedRow map[string]string
		if prior != nil {
			if fr, ok := prior.FirstReadRows[row.RowID]; ok {
				frCopy := fr
				firstRow = &frCopy
			}
			if pr, ok := prior.LatestRows[row.RowID]; ok {
				prCopy := pr
				prevRow = &prCopy
			}
			lockedRow = prior.LockedCells[row.RowID]
		}
		if prevRow == nil {
			if rr, ok := receiptRowByIndex[idx]; ok {
				rrCopy := rr
				prevRow = &rrCopy
			}
		}
		if len(lockedRow) == 0 {
			if lm, ok := receiptLockedByIndex[idx]; ok {
				lockedRow = lm
			}
		}
		var sentFields map[string]string
		if prior != nil {
			sentFields = prior.SentSubset[row.RowID]
		}
		evaluateRowCustomCells(
			stage,
			frozenIntent.Shipping.Selected,
			completionEnabled(frozenIntent) || frozenIntent.CrossCheck,
			row,
			frozenIntent.Lines[idx],
			frozenIntent.FieldTable,
			firstRow,
			prevRow,
			lockedRow,
			sentFields,
			&obs.Deny,
			&obs.Delta,
			&obs.Warnings,
			&obs.Blockers,
		)
	}

	obs.Rows = assignedByLine
	return finalize()
}

// contractHeaderIdentityAccumulator tracks independent non-degrading header
// identity facts across all stages (receipt, first read, intermediate reads,
// and final read). Row Ord never substitutes header Ord; Ord never substitutes Id.
type contractHeaderIdentityAccumulator struct {
	ProtectedFreight *protectedFreightEvidence
	HTId             string
	HTIdSeen         bool
	CompanyName      string
	CompanyNameSeen  bool
	RemoteOrd        int64
	RemoteOrdSeen    bool
	HeaderID         int64
	HeaderIDSeen     bool
	CompanyID        int64
	CompanyIDSeen    bool
}

// contractHistoryState holds the verified per-attempt observation history
// reconstructed from persisted observations and write ledger entries.
type contractHistoryState struct {
	InitialFreight  *initialFreightEvidence
	ProtocolVersion int64
	Instance        string
	OrderID         string
	ReturnRevision  int64
	Attempt         int64
	MappingVersion  string
	SnapshotDigest  string
	PayloadDigest   string
	ObservationSeq  int64
	LastStage       EvaluateStage
	LastDigest      string
	HasReceipt      bool
	HasFirstRead    bool
	WriteConsumed   bool
	Frozen          bool
	Header          contractHeaderIdentityAccumulator
	ReceiptRows     []ObservedRow
	Prior           PriorObservation
	Blockers        []ObservationBlocker
}

func cloneContractHistoryState(h contractHistoryState) contractHistoryState {
	out := h
	if len(h.ReceiptRows) > 0 {
		out.ReceiptRows = make([]ObservedRow, len(h.ReceiptRows))
		for i, row := range h.ReceiptRows {
			out.ReceiptRows[i] = cloneObservedRow(row)
		}
	}
	out.Blockers = slices.Clone(h.Blockers)
	out.Prior = clonePriorObservation(h.Prior)
	return out
}

func clonePriorObservation(p PriorObservation) PriorObservation {
	out := p
	out.Binding = cloneBinding(p.Binding)
	if len(p.FirstReadRows) > 0 {
		out.FirstReadRows = make(map[int64]ObservedRow, len(p.FirstReadRows))
		for k, v := range p.FirstReadRows {
			out.FirstReadRows[k] = cloneObservedRow(v)
		}
	}
	if len(p.LatestRows) > 0 {
		out.LatestRows = make(map[int64]ObservedRow, len(p.LatestRows))
		for k, v := range p.LatestRows {
			out.LatestRows[k] = cloneObservedRow(v)
		}
	}
	out.Deny = cloneWriteDeny(p.Deny)
	if len(p.LockedCells) > 0 {
		out.LockedCells = make(map[int64]map[string]string, len(p.LockedCells))
		for k, v := range p.LockedCells {
			out.LockedCells[k] = maps.Clone(v)
		}
	}
	out.PriorBlockers = slices.Clone(p.PriorBlockers)
	if len(p.SentSubset) > 0 {
		out.SentSubset = make(map[int64]map[string]string, len(p.SentSubset))
		for k, v := range p.SentSubset {
			out.SentSubset[k] = maps.Clone(v)
		}
	}
	return out
}

func appendUniqueBlocker(list *[]ObservationBlocker, blocker ObservationBlocker) bool {
	for _, existing := range *list {
		if existing.Code == blocker.Code &&
			existing.RowID == blocker.RowID &&
			existing.SnapshotIndex == blocker.SnapshotIndex &&
			existing.FieldKey == blocker.FieldKey &&
			existing.Message == blocker.Message {
			return false
		}
	}
	*list = append(*list, blocker)
	return true
}

func applyHistoryConflictFreeze(obs *Observation) {
	obs.Deny.BlockAllWrites = true
	obs.Delta.HasConflicts = true
	for i := range obs.Rows {
		obs.Rows[i].AllowMask = map[string]bool{}
	}
	obs.CanWriteDetail = false
	obs.CanAttach = false
	obs.Digest = ComputeObservationDigest(*obs)
}

// applyContractHistoryTransition validates and advances the per-attempt
// contract observation history with a newly produced Observation (and optional
// sentSubset for a detail-fields POST). Shared by integration before returning
// an evaluation / sending / attaching and by persistence before CommitObservation.
func applyContractHistoryTransition(
	intent FrozenIntent,
	history *contractHistoryState,
	obs Observation,
	sentSubset map[int64]map[string]string,
) (Observation, contractHistoryState) {
	return transitionWithFreightEvidence(intent, history, obs, sentSubset, false)
}

func transitionWithFreightEvidence(intent FrozenIntent, history *contractHistoryState, obs Observation, sentSubset map[int64]map[string]string, legacyAttached bool) (Observation, contractHistoryState) {
	var next contractHistoryState
	var prevPriorPtr *PriorObservation
	if history == nil {
		next = contractHistoryState{
			ProtocolVersion: intent.ProtocolVersion,
			Instance:        intent.Instance,
			OrderID:         intent.OrderID,
			ReturnRevision:  intent.ReturnRevision,
			Attempt:         intent.Attempt,
			MappingVersion:  intent.MappingVersion,
			SnapshotDigest:  intent.SnapshotDigest,
			PayloadDigest:   intent.PayloadDigest,
		}
	} else {
		next = cloneContractHistoryState(*history)
		prevCopy := clonePriorObservation(history.Prior)
		prevPriorPtr = &prevCopy
	}

	conflictAdded := false
	addConflict := func(code, fieldKey, msg string) {
		b := ObservationBlocker{
			Code:          code,
			FatalFreeze:   true,
			SnapshotIndex: -1,
			FieldKey:      fieldKey,
			Message:       msg,
		}
		if appendUniqueBlocker(&obs.Blockers, b) {
			conflictAdded = true
		}
		appendUniqueBlocker(&next.Blockers, b)
	}

	for _, b := range validateFrozenIntent(intent) {
		if appendUniqueBlocker(&obs.Blockers, b) {
			conflictAdded = true
		}
		appendUniqueBlocker(&next.Blockers, b)
	}
	for _, row := range obs.Rows {
		if row.SystemFreight != nil && (!completionEnabled(intent) || history == nil || history.InitialFreight == nil || storeHash(row.SystemFreight) != storeHash(history.InitialFreight) || obs.Identity.Approval == nil || !row.SystemFreight.matches(completionOriginalRows(obs.Rows), obs.Identity.Approval.ContractVersion, row.SystemFreight.Binding) || !fillableFreightCell(row, freightTotalKey)) {
			addConflict("initial_freight_unverified", freightTotalKey, "系统初始运费证据与创建回执不一致")
		}
	}

	if expectedEP := expectedEndpointForStage(obs.Stage); expectedEP == "" || obs.Endpoint != expectedEP {
		addConflict("history_endpoint_stage_mismatch", "", fmt.Sprintf("历史转移阶段 %s 与端点 %q 不匹配", obs.Stage, obs.Endpoint))
	}
	if obs.TransportOutcome == TransportOutcomeOK && intent.Header.FreightCents == 0 && intent.Header.PolicyFields["freight_amount"] == "" && !(legacyAttached && obs.Identity.ProtectedFreight == nil) {
		for _, field := range intent.FieldTable.PolicyFields {
			if field.LogicalKey != "freight_amount" {
				continue
			}
			current := obs.Identity.ProtectedFreight
			if obs.Stage == StageReceipt && (current == nil || current.State == FieldStateMissing) {
				continue
			}
			previous := next.Header.ProtectedFreight
			aliases := field.WireAliases
			if len(aliases) == 0 {
				aliases = []string{field.SendKey}
			}
			if current == nil || current.Key != field.SendKey || !slices.Equal(current.Aliases, aliases) || current.State == FieldStateInvalid ||
				previous != nil && (previous.State != current.State || previous.Cents != current.Cents) {
				addConflict("freight_protection_changed", field.LogicalKey, "合同运费参考值已变化或缺少原始核对记录，请人工核对")
				continue
			}
			saved := *current
			saved.Aliases = slices.Clone(current.Aliases)
			next.Header.ProtectedFreight = &saved
		}
	}

	if history == nil {
		if obs.PrevDigest != "" {
			addConflict("history_unexpected_prev_digest", "", "首条观察记录不得携带非空 PrevDigest")
		}
		if obs.Stage != StageReceipt && obs.Stage != StageFirst {
			addConflict("history_invalid_initial_stage", "", fmt.Sprintf("缺少历史基线时禁止直接进入阶段 %s", obs.Stage))
		}
	} else {
		if history.ProtocolVersion != intent.ProtocolVersion ||
			history.Instance != intent.Instance ||
			history.OrderID != intent.OrderID ||
			history.ReturnRevision != intent.ReturnRevision ||
			history.Attempt != intent.Attempt ||
			history.MappingVersion != intent.MappingVersion ||
			history.SnapshotDigest != intent.SnapshotDigest ||
			history.PayloadDigest != intent.PayloadDigest {
			addConflict("history_boundary_mismatch", "", "观察历史跨订单、跨实例、跨版本、跨尝试或跨快照/映射边界冲突")
		}
		if !isSHA256Hex(history.LastDigest) || obs.PrevDigest != history.LastDigest {
			addConflict("history_prev_digest_mismatch", "", "观察链 PrevDigest 与前序持久化锚摘要不一致")
		}
		if obs.Stage == StageReceipt && history.HasReceipt {
			addConflict("duplicate_receipt", "", "历史中已存在新增回执，禁止重复进入")
		}
		if obs.Stage == StageFirst && history.HasFirstRead {
			addConflict("duplicate_first_read", "", "历史中已存在首读基线，禁止重复进入首读")
		}
		if history.LastStage != "" && stageRank(obs.Stage) < stageRank(history.LastStage) {
			addConflict("stage_regression", "", fmt.Sprintf("历史阶段禁止回退（%s → %s）", history.LastStage, obs.Stage))
		}
		if (obs.Stage == StageFirst || obs.Stage == StagePrePatch) && history.WriteConsumed {
			addConflict("write_already_consumed", "", "明细补写已消费，禁止再回退至可写阶段")
		}
		if len(sentSubset) > 0 && history.WriteConsumed {
			addConflict("duplicate_write_consumption", "", "明细补写额度已消费，禁止记录第二次写入")
		}
		if history.Frozen {
			for _, pb := range history.Blockers {
				if pb.FatalFreeze && appendUniqueBlocker(&obs.Blockers, pb) {
					conflictAdded = true
				}
			}
		}
	}

	if obs.Stage != StageReceipt && obs.Binding != nil {
		if err := VerifyBinding(obs.Binding, intent); err != nil {
			addConflict("history_invalid_binding", "", "观察行绑定校验失败："+err.Error())
		} else if history != nil && history.HasFirstRead && history.Prior.Binding != nil && obs.Binding.Digest != history.Prior.Binding.Digest {
			addConflict("history_binding_digest_drift", "", "后续观察绑定摘要与首读基线不一致")
		}
	}

	// Accumulate and enforce non-degrading header identity across ALL stages (including intermediate reads).
	checkHeaderText := func(seen *bool, stored *string, curState FieldValueState, curVal, codeLost, codeDrift, fieldKey, label string) {
		if *seen {
			if curState != FieldStateValid || curVal == "" {
				addConflict(codeLost, fieldKey, fmt.Sprintf("智邦合同头 %s 已观测后消失或降级（原值 %q）", label, *stored))
			} else if curVal != *stored {
				addConflict(codeDrift, fieldKey, fmt.Sprintf("智邦合同头 %s 发生漂移（%q → %q）", label, *stored, curVal))
			}
		} else if curState == FieldStateValid && curVal != "" {
			*seen = true
			*stored = curVal
		}
	}
	checkHeaderID := func(seen *bool, stored *int64, curState FieldValueState, curVal int64, codeLost, codeDrift, fieldKey, label string) {
		if *seen {
			if curState != FieldStateValid || curVal <= 0 {
				addConflict(codeLost, fieldKey, fmt.Sprintf("智邦合同头 %s 已观测后消失或降级（原值 %d）", label, *stored))
			} else if curVal != *stored {
				addConflict(codeDrift, fieldKey, fmt.Sprintf("智邦合同头 %s 发生漂移（%d → %d）", label, *stored, curVal))
			}
		} else if curState == FieldStateValid && curVal > 0 {
			*seen = true
			*stored = curVal
		}
	}

	checkHeaderText(&next.Header.HTIdSeen, &next.Header.HTId, obs.Identity.HTIdState, obs.Identity.HTId, "header_htid_lost", "header_htid_drift", "Htid", "合同编号 HTId")
	checkHeaderText(&next.Header.CompanyNameSeen, &next.Header.CompanyName, obs.Identity.CompanyNameState, obs.Identity.CompanyName, "header_company_name_lost", "header_company_name_drift", "CompanyName", "客户名称 CompanyName")
	checkHeaderID(&next.Header.RemoteOrdSeen, &next.Header.RemoteOrd, obs.Identity.RemoteOrdState, obs.Identity.RemoteOrd, "header_ord_lost", "header_ord_drift", "Ord", "头 Ord")
	checkHeaderID(&next.Header.HeaderIDSeen, &next.Header.HeaderID, obs.Identity.HeaderIDState, obs.Identity.HeaderID, "header_id_lost", "header_id_drift", "Id", "头 Id")
	if next.Header.CompanyIDSeen {
		if obs.Identity.CompanyIDState != FieldStateValid || obs.Identity.CompanyID <= 0 {
			addConflict("header_company_id_lost", "CompanyId", fmt.Sprintf("智邦合同头客户 ID 已观测后消失或降级（原值 %d）", next.Header.CompanyID))
		} else if obs.Identity.CompanyID != next.Header.CompanyID {
			addConflict("header_company_id_drift", "CompanyId", fmt.Sprintf("智邦合同头客户 ID 发生漂移（%d → %d）", next.Header.CompanyID, obs.Identity.CompanyID))
		}
	} else if obs.Identity.CompanyIDState == FieldStateValid && obs.Identity.CompanyID > 0 {
		if !intent.Customer.RemoteCustomerIDVerified || intent.Customer.TrustedRemoteCustomerID <= 0 || obs.Identity.CompanyID != intent.Customer.TrustedRemoteCustomerID {
			addConflict("header_company_id_untrusted", "CompanyId", fmt.Sprintf("智邦合同头后补客户 ID(%d) 不可信或与冻结客户不一致", obs.Identity.CompanyID))
		} else {
			next.Header.CompanyIDSeen = true
			next.Header.CompanyID = obs.Identity.CompanyID
		}
	}

	hasFatal := len(obs.Blockers) > 0 || next.Frozen
	if hasFatal {
		next.Frozen = true
		for _, b := range obs.Blockers {
			if b.FatalFreeze {
				appendUniqueBlocker(&next.Blockers, b)
			}
		}
		if conflictAdded || obs.CanWriteDetail || obs.CanAttach || !obs.Deny.BlockAllWrites {
			applyHistoryConflictFreeze(&obs)
		}
	} else if obs.Digest == "" {
		obs.Digest = ComputeObservationDigest(obs)
	}

	next.ObservationSeq++
	next.LastStage = obs.Stage
	next.LastDigest = obs.Digest
	if obs.Stage == StageReceipt {
		next.HasReceipt = true
		next.InitialFreight = obs.Identity.InitialFreight
		if len(obs.Rows) > 0 {
			next.ReceiptRows = make([]ObservedRow, len(obs.Rows))
			for i, row := range obs.Rows {
				next.ReceiptRows[i] = cloneObservedRow(row)
			}
		}
	}
	if !next.HasFirstRead && obs.Stage == StageFirst && obs.Binding != nil && len(obs.Rows) > 0 && !hasFatal {
		next.HasFirstRead = true
	}
	if len(sentSubset) > 0 {
		next.WriteConsumed = true
	}
	next.Prior = BuildPriorObservation(prevPriorPtr, obs, sentSubset)
	return obs, next
}

// replayContractHistory deterministically replays a full persisted observation
// chain (and optional parallel per-step sentSubsets) from empty history,
// verifying every entry's ComputeObservationDigest, PrevDigest linkage,
// expectedAnchorDigest, and transition invariants.
func replayContractHistory(
	intent FrozenIntent,
	chain []Observation,
	sentSubsets []map[int64]map[string]string,
	expectedAnchorDigest string,
) (contractHistoryState, []ObservationBlocker) {
	var blockers []ObservationBlocker
	addBlock := func(code, msg string) {
		appendUniqueBlocker(&blockers, ObservationBlocker{
			Code:          code,
			FatalFreeze:   true,
			SnapshotIndex: -1,
			Message:       msg,
		})
	}
	for _, b := range validateFrozenIntent(intent) {
		appendUniqueBlocker(&blockers, b)
	}
	if len(sentSubsets) > 0 && len(sentSubsets) != len(chain) {
		addBlock("history_sent_subsets_length_mismatch", fmt.Sprintf("发送子集记录数（%d）与观察链长度（%d）不一致", len(sentSubsets), len(chain)))
		return contractHistoryState{Frozen: true, Blockers: blockers}, blockers
	}
	if len(chain) == 0 {
		if expectedAnchorDigest != "" {
			addBlock("history_anchor_without_chain", "存在持久化观察锚摘要但观察链为空")
			return contractHistoryState{Frozen: true, Blockers: blockers}, blockers
		}
		return contractHistoryState{Blockers: blockers, Frozen: len(blockers) > 0}, blockers
	}

	var hist contractHistoryState
	var histPtr *contractHistoryState
	prevDigest := ""
	for i, stored := range chain {
		if !isSHA256Hex(stored.Digest) || stored.Digest != ComputeObservationDigest(stored) {
			addBlock("history_entry_digest_tampered", fmt.Sprintf("第 %d 条持久化观察摘要与重算值不符", i+1))
			hist.Frozen = true
			hist.Blockers = append(hist.Blockers, blockers...)
			return hist, blockers
		}
		if stored.PrevDigest != prevDigest {
			addBlock("history_prev_digest_broken", fmt.Sprintf("第 %d 条持久化观察 PrevDigest 断链", i+1))
			hist.Frozen = true
			hist.Blockers = append(hist.Blockers, blockers...)
			return hist, blockers
		}
		var stepSent map[int64]map[string]string
		if i < len(sentSubsets) {
			stepSent = sentSubsets[i]
		}
		replayed, nextHist := applyContractHistoryTransition(intent, histPtr, stored, stepSent)
		if replayed.Digest != stored.Digest {
			addBlock("history_transition_mismatch", fmt.Sprintf("第 %d 条持久化观察未通过历史转移校验（可能绕过转移守卫或被篡改）", i+1))
			nextHist.Frozen = true
			for _, b := range replayed.Blockers {
				if b.FatalFreeze {
					appendUniqueBlocker(&blockers, b)
				}
			}
		}
		hist = nextHist
		histCopy := hist
		histPtr = &histCopy
		prevDigest = stored.Digest
	}
	if expectedAnchorDigest != "" && (!isSHA256Hex(expectedAnchorDigest) || hist.LastDigest != expectedAnchorDigest) {
		addBlock("history_anchor_mismatch", "持久化观察链尾摘要与最新锚点摘要不一致")
		hist.Frozen = true
	}
	for _, b := range hist.Blockers {
		if b.FatalFreeze {
			appendUniqueBlocker(&blockers, b)
		}
	}
	hist.Blockers = slices.Clone(blockers)
	return hist, blockers
}

// computeContractPlanDigest computes a deterministic SHA-256 digest covering
// frozen intent, accumulated header identity, row binding, first/latest rows
// (including presence bits and custom cells), targets, locked cells, monotonic
// deny, conflicts, and effective patch subset.
// Note: Per Address/Persistence 0029 contract, ConsumeWriteRequest.PlanDigest
// aligns with the immutable StageFirst claim.PlanDigest while pre-send patch
// subset integrity is verified via EffectiveSubset/RequestDigest; this pure
// digest helper exposes the complete canonical projection for verification.
func computeContractPlanDigest(intent FrozenIntent, history contractHistoryState, plan DetailPatchPlan) string {
	canonical := struct {
		Intent          FrozenIntent                      `json:"intent"`
		Header          contractHeaderIdentityAccumulator `json:"header"`
		Binding         *Binding                          `json:"binding,omitempty"`
		FirstReadRows   map[int64]ObservedRow             `json:"first_read_rows,omitempty"`
		LatestRows      map[int64]ObservedRow             `json:"latest_rows,omitempty"`
		LockedCells     map[int64]map[string]string       `json:"locked_cells,omitempty"`
		Deny            WriteDeny                         `json:"deny"`
		Blockers        []ObservationBlocker              `json:"blockers,omitempty"`
		EffectiveSubset map[int64]map[string]string       `json:"effective_subset,omitempty"`
	}{
		Intent:          intent,
		Header:          history.Header,
		Binding:         history.Prior.Binding,
		FirstReadRows:   history.Prior.FirstReadRows,
		LatestRows:      history.Prior.LatestRows,
		LockedCells:     history.Prior.LockedCells,
		Deny:            history.Prior.Deny,
		Blockers:        history.Blockers,
		EffectiveSubset: plan.EffectiveSubset,
	}
	encoded, _ := json.Marshal(canonical)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// SINGLE-TREE ADAPTER (remove on integration): builds a FrozenIntent from legacy
// (snapshot, sent, total) arguments passed by contract_submit.go until the Integrator
// constructs FrozenIntent directly with server-verified customer identity.
func (service *contractService) buildSingleTreeFrozenIntent(remoteOrd, trustedCustomerID int64, customerVerified bool, snapshot, sent Object, total int64) (FrozenIntent, error) {
	table := BuildEndpointFieldTable(service.write, service.headers, service.fields, service.policy)
	htid := strings.TrimSpace(Str(sent["HTId"]))
	companyName := strings.TrimSpace(Str(sent["CompanyName"]))
	if companyName == "" && snapshot != nil {
		companyName = strings.TrimSpace(Str(snapshot["zhibang_name"]))
	}
	header := FrozenHeaderIntent{
		HTId:            htid,
		Title:           strings.TrimSpace(Str(sent["Title"])),
		CompanyName:     companyName,
		TotalCents:      total,
		DeliveryAddress: strings.TrimSpace(Str(sent["DeliveryAddress"])),
		DeliveryWay:     strings.TrimSpace(Str(sent["DeliveryWay"])),
		Remark:          strings.TrimSpace(Str(sent["Remark"])),
		HeaderFields:    map[string]string{},
		PolicyFields:    map[string]string{},
	}
	if snapshot != nil {
		header.DiscountCents = Int(snapshot["discount_cents"])
		header.FreightCents = Int(snapshot["freight_cents"])
	}
	if rawExtras, ok := sent["Extras"]; ok && rawExtras != nil {
		if ex, st := parseExactFixed(rawExtras, 2); st == FieldStateValid || st == FieldStateZero {
			header.ExtrasCents = ex
		}
	}
	if rawMode, ok := sent["InvoiceMode"]; ok && rawMode != nil {
		header.InvoiceMode = strings.TrimSpace(contractText(rawMode))
	}
	for _, desc := range table.HeaderFields {
		if val, ok := sent[desc.SendKey]; ok && val != nil {
			if text := strings.TrimSpace(Str(val)); text != "" {
				header.HeaderFields[desc.LogicalKey] = text
			}
		}
	}
	for _, desc := range table.PolicyFields {
		if val, ok := sent[desc.SendKey]; ok && val != nil {
			header.PolicyFields[desc.LogicalKey] = strings.TrimSpace(contractText(val))
		}
	}

	sentItems := extractSentContractItems(sent)
	var snapLines []Object
	if snapshot != nil {
		snapLines = Objects(snapshot["lines"])
	}
	lines := make([]FrozenLineIntent, 0, len(sentItems))
	hasSplit := false
	sumSentDiscounts := int64(0)
	for idx, item := range sentItems {
		qty, qtySt := parseExactFixed(item["Num"], 2)
		if qtySt != FieldStateValid && qtySt != FieldStateZero {
			return FrozenIntent{}, Conflict(fmt.Sprintf("提交报文第 %d 行数量格式无效", idx+1))
		}
		price, priceSt := parseExactFixed(item["Price"], 2)
		if priceSt != FieldStateValid && priceSt != FieldStateZero {
			return FrozenIntent{}, Conflict(fmt.Sprintf("提交报文第 %d 行单价格式无效", idx+1))
		}
		gross, ok := computeLineGrossCents(qty, price)
		if !ok {
			return FrozenIntent{}, Conflict(fmt.Sprintf("提交报文第 %d 行金额溢出", idx+1))
		}
		var disc int64
		if rawDisc, exists := item["Concessions"]; exists && rawDisc != nil {
			d, dSt := parseExactFixed(rawDisc, 2)
			if dSt != FieldStateValid && dSt != FieldStateZero {
				return FrozenIntent{}, Conflict(fmt.Sprintf("提交报文第 %d 行优惠金额格式无效", idx+1))
			}
			disc = d
		}
		sumSentDiscounts += disc
		itemBiz := strings.TrimSpace(Str(item[contractBusiness]))
		itemIntro := strings.TrimSpace(Str(item["Intro"]))
		inferredGift := price == 0 && (itemBiz == "赠送" || strings.HasPrefix(itemIntro, "搭赠") || strings.HasPrefix(itemIntro, "手工赠送"))
		lineIntent := FrozenLineIntent{
			SnapshotIndex:      idx,
			Code:               strings.TrimSpace(Str(item["ProductCode"])),
			Name:               strings.TrimSpace(Str(item["ProductName"])),
			Model:              strings.TrimSpace(Str(item["ProductType"])),
			UnitName:           strings.TrimSpace(Str(item["productUnitName"])),
			QuantityHundredths: qty,
			PriceCents:         price,
			GrossCents:         gross,
			DiscountCents:      disc,
			NetCents:           gross - disc,
			InvoiceType:        strings.TrimSpace(Str(item["InvoiceTypeName"])),
			Intro:              itemIntro,
			LocalIsGift:        inferredGift,
			TargetBusinessType: itemBiz,
			TargetFields:       map[string]string{},
		}
		if rawRate, exists := item["TaxRate"]; exists && rawRate != nil {
			if tr, st := parseExactFixed(rawRate, 0); st == FieldStateValid || st == FieldStateZero {
				lineIntent.HasTaxRate = true
				lineIntent.TaxRate = tr
			}
		}
		if rawIsTax, exists := item["IsTax"]; exists && rawIsTax != nil {
			if it, st := parseContractIsTax(rawIsTax); st == FieldStateValid {
				lineIntent.HasIsTax = true
				lineIntent.IsTax = it
			}
		}
		for _, desc := range table.RowNativeFields {
			raw, exists := item[desc.SendKey]
			if !exists || raw == nil {
				continue
			}
			switch desc.LogicalKey {
			case "warehouse":
				lineIntent.Warehouse = strings.TrimSpace(Str(raw))
			case "storage_location":
				lineIntent.StorageLocation = strings.TrimSpace(Str(raw))
			case "outbound_method":
				lineIntent.OutboundMethod = strings.TrimSpace(Str(raw))
			case "auxiliary_unit":
				if unitID, state := parseExactFixed(raw, 0); state == FieldStateValid {
					lineIntent.AuxiliaryUnit = strconv.FormatInt(unitID, 10)
				}
			case "auxiliary_quantity":
				lineIntent.AuxiliaryQuantity = strings.TrimSpace(contractText(raw))
			case "points":
				if pts, st := parseExactFixed(raw, 0); st == FieldStateValid || st == FieldStateZero {
					lineIntent.HasPoints = true
					lineIntent.Points = pts
				}
			}
		}
		if idx < len(snapLines) {
			snapLine := snapLines[idx]
			lineIntent.ProductID = Int(snapLine["product_id"])
			if lineIntent.Name == "" {
				lineIntent.Name = strings.TrimSpace(Str(snapLine["name"]))
			}
			lineIntent.LocalIsGift = snapLine["gift"] == true
			if lineIntent.LocalIsGift {
				lineIntent.NetCents = 0
			}
			lineIntent.RuleSource = strings.TrimSpace(Str(snapLine["rule_source"]))
			lineIntent.LineOrigin = strings.TrimSpace(Str(snapLine["line_origin"]))
			lineIntent.IsSplit = contractSplit(snapLine)
			if lineIntent.IsSplit {
				hasSplit = true
			}
			if table.BusinessTypeKey != "" {
				lineIntent.NormalBusinessType, _ = service.BusinessTypes()
				lineIntent.TargetBusinessType = service.business(snapLine)
			} else {
				lineIntent.TargetBusinessType = ""
			}
			for k, v := range service.bridgeValues(snapshot, snapLine, lineIntent.QuantityHundredths) {
				if k != "" && k != contractBase && v != "" {
					lineIntent.TargetFields[k] = v
				}
			}
			if _, mapped := tableStrictDescriptor(table, "auxiliary_unit"); mapped {
				if unitID := Int(snapLine["contract_auxiliary_unit_id"]); unitID > 0 {
					lineIntent.AuxiliaryUnit = strconv.FormatInt(unitID, 10)
				} else {
					lineIntent.AuxiliaryUnit = ""
				}
				lineIntent.AuxiliaryUnitName = strings.TrimSpace(Str(snapLine["contract_auxiliary_unit"]))
			}
			if _, mapped := tableStrictDescriptor(table, "auxiliary_quantity"); mapped {
				lineIntent.AuxiliaryQuantity = Str(snapLine["contract_auxiliary_quantity"])
			}
		}
		lines = append(lines, lineIntent)
	}
	if snapshot == nil {
		header.DiscountCents = sumSentDiscounts
	}

	payloadBytes, _ := json.Marshal(sent)
	payloadSum := sha256.Sum256(payloadBytes)
	var snapDigest string
	if snapshot != nil {
		snapBytes, _ := json.Marshal(snapshot)
		snapSum := sha256.Sum256(snapBytes)
		snapDigest = hex.EncodeToString(snapSum[:])
	}

	return FrozenIntent{
		ProtocolVersion:   1,
		OrderNumber:       htid,
		MappingVersion:    table.MappingVersion,
		SnapshotDigest:    snapDigest,
		PayloadDigest:     hex.EncodeToString(payloadSum[:]),
		CandidateOrd:      remoteOrd,
		ExpectedRemoteOrd: remoteOrd,
		Customer: FrozenCustomerIdentity{
			CustomerName:             companyName,
			TrustedRemoteCustomerID:  trustedCustomerID,
			RemoteCustomerIDVerified: customerVerified && trustedCustomerID > 0,
			AllowMissingRemoteID:     true,
		},
		Header:                header,
		Lines:                 lines,
		FieldTable:            table,
		HasSplitLines:         hasSplit,
		HasMappedDetailFields: hasPatchableDetailFields(table),
	}, nil
}

// SINGLE-TREE ADAPTER (remove on integration): contract_submit.go calls freezeNativeRows
// right after service.verify and before service.patch. Stores the first-read detail document
// once (never overwrites) so retries in single-tree tests preserve first-read binding baseline.
func (service *contractService) freezeNativeRows(ctx context.Context, orderID string, detail Object) (Object, error) {
	if service.app == nil || service.app.DB == nil {
		return Object{"first_read": true, "detail": detail}, nil
	}
	var existing sql.NullString
	err := service.app.DB.QueryRowContext(ctx, "SELECT native_detail FROM contract_exports WHERE order_id=?", orderID).Scan(&existing)
	if err == nil && existing.Valid && strings.TrimSpace(existing.String) != "" {
		saved, decErr := decodeStrictJSONObject([]byte(existing.String))
		if decErr != nil {
			return nil, Conflict("已冻结的首读合同基线损坏，请人工核对后再操作")
		}
		return Object{"first_read": false, "detail": saved}, nil
	}
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	if _, err = service.app.DB.ExecContext(ctx, "INSERT OR IGNORE INTO contract_exports(order_id,external_number) SELECT id,number FROM orders WHERE id=?", orderID); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(detail)
	if err != nil {
		return nil, err
	}
	if _, err = service.app.DB.ExecContext(ctx, "UPDATE contract_exports SET native_detail=? WHERE order_id=? AND native_detail IS NULL", string(encoded), orderID); err != nil {
		return nil, err
	}
	var after sql.NullString
	if err = service.app.DB.QueryRowContext(ctx, "SELECT native_detail FROM contract_exports WHERE order_id=?", orderID).Scan(&after); err != nil {
		return nil, err
	}
	if after.Valid && strings.TrimSpace(after.String) != "" && after.String != string(encoded) {
		saved, decErr := decodeStrictJSONObject([]byte(after.String))
		if decErr != nil {
			return nil, Conflict("已冻结的首读合同基线损坏，请人工核对后再操作")
		}
		return Object{"first_read": false, "detail": saved}, nil
	}
	return Object{"first_read": true, "detail": detail}, nil
}

func extractSentContractItems(sent Object) []Object {
	if text, ok := sent["contractList"].(string); ok {
		var items []Object
		if Decode([]byte(text), &items) == nil {
			return items
		}
	}
	return Objects(sent["contractList"])
}
