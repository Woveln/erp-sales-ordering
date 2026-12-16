package sales

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	importColCustomerName = iota
	importColProductName
	importColSaleUnit
	importColRebateAmount
	importColRebatePercent
	importColBuyQuantity
	importColGiftQuantity
	importColGiftUnit
	importColFreight
	importColCustomerCode
	importColProductCode
	importColGiftName
	importColGiftCode
	importColRebateType
	importColRebateScope
	importColCategory
	importColRebateEnabled
	importColRebateStart
	importColRebateEnd
	importColGiftScope
	importColGiftArrangement
	importColGiftLabel
	importColGiftRepeat
	importColGiftMaxUses
	importColGiftEnabled
	importColGiftStart
	importColGiftEnd
	importColSplit1Quantity
	importColSplit1Business
	importColSplit2Quantity
	importColSplit2Business
	importColSplit3Quantity
	importColSplit3Business
	importColSplit4Quantity
	importColSplit4Business
	importColSplit5Quantity
	importColSplit5Business
	importColSplit6Quantity
	importColSplit6Business
	importColSplit7Quantity
	importColSplit7Business
	importColSplit8Quantity
	importColSplit8Business
	importColSplit9Quantity
	importColSplit9Business
	importColSplit10Quantity
	importColSplit10Business
)

var (
	importRebateColumns = []int{importColRebateAmount, importColRebatePercent, importColRebateType, importColRebateScope, importColCategory, importColRebateEnabled, importColRebateStart, importColRebateEnd}
	importTierColumns   = []int{importColBuyQuantity, importColGiftQuantity, importColGiftUnit, importColGiftName, importColGiftCode, importColGiftLabel, importColGiftRepeat, importColGiftMaxUses, importColSplit1Quantity, importColSplit1Business, importColSplit2Quantity, importColSplit2Business, importColSplit3Quantity, importColSplit3Business, importColSplit4Quantity, importColSplit4Business, importColSplit5Quantity, importColSplit5Business, importColSplit6Quantity, importColSplit6Business, importColSplit7Quantity, importColSplit7Business, importColSplit8Quantity, importColSplit8Business, importColSplit9Quantity, importColSplit9Business, importColSplit10Quantity, importColSplit10Business}
	importGiftColumns   = []int{importColGiftScope, importColGiftArrangement, importColGiftEnabled, importColGiftStart, importColGiftEnd}
)

var importSplitColumns = [][2]int{{importColSplit1Quantity, importColSplit1Business}, {importColSplit2Quantity, importColSplit2Business}, {importColSplit3Quantity, importColSplit3Business}, {importColSplit4Quantity, importColSplit4Business}, {importColSplit5Quantity, importColSplit5Business}, {importColSplit6Quantity, importColSplit6Business}, {importColSplit7Quantity, importColSplit7Business}, {importColSplit8Quantity, importColSplit8Business}, {importColSplit9Quantity, importColSplit9Business}, {importColSplit10Quantity, importColSplit10Business}}

func importCombinedTemplateCSV() string {
	var builder strings.Builder
	builder.WriteString("\ufeff")
	builder.WriteString(strings.Join(importCombined, ","))
	builder.WriteString("\r\n")
	examples := [][]string{
		{"模拟甲", "模拟点心", "包", "1.25", "", "10", "1", "包", "1.50"},
		{"模拟甲", "模拟点心", "件", "", "2.5", "10", "2", "件", "0.50"},
		{"模拟乙", "模拟点心", "包", "", "", "", "", "", "0"},
	}
	for _, example := range examples {
		builder.WriteString(strings.Join(example, ","))
		builder.WriteString(strings.Repeat(",", len(importCombined)-len(example)))
		builder.WriteString("\r\n")
	}
	return builder.String()
}

func importCombinedNeedsDirectory(rows []importCSVRow) bool {
	for _, row := range rows {
		for _, column := range []int{importColCustomerName, importColCustomerCode, importColProductName, importColProductCode, importColGiftName, importColGiftCode} {
			if importRowText(row, column) != "" {
				return true
			}
		}
	}
	return false
}
func importLegacyNeedsDirectory(kind string, rows []importCSVRow) bool {
	switch kind {
	case "category":
		return false
	case "rebate-rules":
		for _, row := range rows {
			for _, column := range []int{2, 3, 4, 5} {
				if importRowText(row, column) != "" {
					return true
				}
			}
		}
		return false
	case "gift-rules":
		for _, row := range rows {
			for _, column := range []int{1, 2, 3, 4, 7, 8} {
				if importRowText(row, column) != "" {
					return true
				}
			}
		}
		return false
	case "customer-policies":
		return importCombinedNeedsDirectory(rows)
	}
	return true
}

type importOptionalDate struct {
	Set   bool
	Value *string
}
type importWindowPatch struct {
	Enabled *bool
	Starts  importOptionalDate
	Ends    importOptionalDate
}
type importWindowProblem struct {
	Offset  int
	Code    string
	Message string
}

func importParseWindowPatch(v *importRowValidation, column int) importWindowPatch {
	row := v.row
	patch := importWindowPatch{}
	if importRowText(row, column) != "" {
		if value, ok := v.boolean(column, importColumnName(column), true); ok {
			patch.Enabled = &value
		}
	}
	for offset, target := range []*importOptionalDate{&patch.Starts, &patch.Ends} {
		index := column + offset + 1
		text := importRowText(row, index)
		if text == "" {
			continue
		}
		if text == "不限" {
			target.Set = true
			continue
		}
		if value, ok := v.date(index, importColumnName(index)); ok {
			target.Set, target.Value = true, value
		}
	}
	return patch
}

func importColumnName(index int) string {
	if index >= 0 && index < len(importCombined) {
		return importCombined[index]
	}
	return "模板之外"
}

func (patch importWindowPatch) apply(current Object) (importWindow, *importWindowProblem) {
	bound := func(value importOptionalDate, existing any, offset int) (*string, *importWindowProblem) {
		if value.Set {
			return value.Value, nil
		}
		if importStringPtr(existing) == nil {
			return nil, nil
		}
		text := *importStringPtr(existing)
		if _, err := time.Parse(time.DateOnly, text); err != nil {
			return nil, &importWindowProblem{offset, "date_protected", "现有规则日期无效，请先到「优惠与规则」修正"}
		}
		return &text, nil
	}
	starts, problem := bound(patch.Starts, current["starts_on"], 1)
	if problem != nil {
		return importWindow{}, problem
	}
	ends, problem := bound(patch.Ends, current["ends_on"], 2)
	if problem != nil {
		return importWindow{}, problem
	}
	if starts != nil && ends != nil && *starts > *ends {
		offset := 1
		if patch.Ends.Set {
			offset = 2
		}
		return importWindow{}, &importWindowProblem{offset, "date_order", "生效日不能晚于截止日，请核对填写值和原有日期"}
	}
	enabled := true
	if current != nil {
		enabled = current["enabled"] == true
	}
	if patch.Enabled != nil {
		enabled = *patch.Enabled
	}
	return importWindow{enabled, starts, ends}, nil
}

type importMatchedUnit struct {
	ID   *int64
	Name string
}

func importMatchUnit(v *importRowValidation, column int, product Object, special string) (importMatchedUnit, bool) {
	name := importRowText(v.row, column)
	if name == "" {
		issueColumn := column
		v.issue(&issueColumn, "unit_required", "请填写对应商品的单位名称")
		return importMatchedUnit{}, false
	}
	if product == nil {
		return importMatchedUnit{}, false
	}
	gift := column == importColGiftUnit
	units, ok := importProductUnits(product, gift)
	if !ok {
		issueColumn := column
		v.issue(&issueColumn, "unit_not_found", "赠品单位档案无效，请先修正商品的单位档案")
		return importMatchedUnit{}, false
	}
	if name == special {
		return importMatchedUnit{Name: special}, true
	}
	var matched []struct {
		id   int64
		name string
	}
	for id, unitName := range units {
		if strings.TrimSpace(unitName) == name {
			matched = append(matched, struct {
				id   int64
				name string
			}{id, unitName})
		}
	}
	sort.Slice(matched, func(i, j int) bool { return matched[i].id < matched[j].id })
	if len(matched) == 1 {
		id := matched[0].id
		return importMatchedUnit{ID: &id, Name: matched[0].name}, true
	}
	issueColumn := column
	if len(matched) == 0 {
		message := "该商品档案没有此单位，请核对单位名称与档案"
		if gift {
			message = "该商品档案没有可固定指定的同名赠品单位。如需随商品默认单位，请填写「默认单位」"
		}
		v.issue(&issueColumn, "unit_not_found", message)
	} else {
		v.issue(&issueColumn, "unit_ambiguous", "该商品档案有多个同名单位，请先核对商品单位档案")
	}
	return importMatchedUnit{}, false
}

type importRebateDraft struct {
	ruleLine    uint64
	rule        policyRebateSave
	window      importWindowPatch
	valueColumn int
}

func importRebateDraftOf(ctx context.Context, tx *sql.Tx, v *importRowValidation, scope string, customerID, productID, unitID *int64) (*importRebateDraft, error) {
	row := v.row
	var category *string
	if scope == "category" {
		value := importRowText(row, importColCategory)
		if !importValidText(value, 120) {
			column := importColCategory
			v.issue(&column, "invalid_category", "客户类别须为 1 至 120 字且不含控制字符")
		}
		category = &value
	} else {
		v.blank([]int{importColCategory}, "只有客户类别返利可以填写客户类别")
	}
	typeID := int64(1)
	typeOK := true
	if importRowText(row, importColRebateType) != "" {
		id, err := policyTypeID(ctx, tx, importRowText(row, importColRebateType))
		if err != nil {
			if api, ok := err.(*APIError); ok && api.Status < 500 {
				column := importColRebateType
				v.issue(&column, "rebate_type_not_found", "请填写「返利种类管理」中已有的名称")
				typeOK = false
			} else {
				return nil, err
			}
		} else {
			typeID = id
		}
	}
	amount := importRowText(row, importColRebateAmount) != ""
	percent := importRowText(row, importColRebatePercent) != ""
	if amount && percent {
		column := importColRebatePercent
		v.issue(&column, "rebate_method_conflict", "定额返利和返利比例只能填写一项")
	} else if !amount && !percent {
		column := importColRebateAmount
		v.issue(&column, "rebate_value_required", "请填写定额返利或返利比例")
	}
	if scope != "customer_product" {
		productID, unitID = nil, nil
		if scope == "category" {
			customerID = nil
		}
		message := "客户类别和客户全部商品只支持正常返利的成交额比例"
		if amount {
			column := importColRebateAmount
			v.issue(&column, "scope_rebate_method", message)
		}
		if typeOK && typeID != 1 {
			column := importColRebateType
			v.issue(&column, "scope_rebate_type", message)
		}
	}
	var perUnit, rateBPS *int64
	if amount {
		if value, ok := v.amount(importColRebateAmount, importColumnName(importColRebateAmount), 1_000_000); ok {
			perUnit = &value
		}
	}
	if percent {
		if value, ok := v.amount(importColRebatePercent, importColumnName(importColRebatePercent), 10_000); ok {
			rateBPS = &value
		}
	}
	window := importParseWindowPatch(v, importColRebateEnabled)
	if !typeOK {
		return nil, nil
	}
	rate := int64(0)
	if rateBPS != nil {
		rate = *rateBPS
	}
	valueColumn := importColRebatePercent
	if amount {
		valueColumn = importColRebateAmount
	}
	rule := policyRebateSave{Scope: scope, Category: category, CustomerID: customerID, ProductID: productID, UnitID: unitID, TypeID: typeID, RateBPS: rate, PerUnitCents: perUnit, Enabled: true}
	return &importRebateDraft{rule: rule, window: window, valueColumn: valueColumn}, nil
}

type importTierDraft struct {
	buyQuantity   int64
	buyUnitID     *int64
	giftProductID int64
	giftQuantity  int64
	giftUnit      *int64
	giftUnitSet   bool
	label         *string
	repeat        *bool
	maxUses       *int64
	maxUsesSet    bool
	split         []policyGiftSplit
	splitSet      bool
}

type importTierKey struct {
	Unit     int64
	Quantity int64
}

func (draft importTierDraft) key() importTierKey {
	unit := int64(0)
	if draft.buyUnitID != nil {
		unit = *draft.buyUnitID
	}
	return importTierKey{unit, draft.buyQuantity}
}

func importTierDraftOf(v *importRowValidation, d *importDirectory, original Object, units *importMatchedUnit, productID *int64) (importTierDraft, bool) {
	row := v.row
	var giftProductID *int64
	if importRowText(row, importColGiftCode) != "" || importRowText(row, importColGiftName) != "" {
		if id, ok := v.directoryMatch(importColGiftCode, importColGiftName, "赠品商品名称", "商品", d); ok {
			giftProductID = &id
		}
	} else if productID != nil {
		id := *productID
		giftProductID = &id
	}
	if giftProductID != nil {
		original["gift_product"] = d.productMatched(*giftProductID)
	}
	var giftUnit importMatchedUnit
	giftUnitSet := false
	if importRowText(row, importColGiftUnit) != "" {
		var product Object
		if giftProductID != nil {
			product = d.productByID[*giftProductID]
		}
		giftUnit, giftUnitSet = importMatchUnit(v, importColGiftUnit, product, "默认单位")
	}
	buyQuantity, okBuy := v.quantity(importColBuyQuantity, importColumnName(importColBuyQuantity))
	giftQuantity, okGift := v.quantity(importColGiftQuantity, importColumnName(importColGiftQuantity))
	var label *string
	if importRowText(row, importColGiftLabel) != "" {
		value := importRowText(row, importColGiftLabel)
		label = &value
		if importTextLength(value) > 120 {
			column := importColGiftLabel
			v.issue(&column, "invalid_label", "搭赠规则名称最多 120 字且不含控制字符")
		}
		for _, r := range value {
			if r < 32 || r == 127 {
				column := importColGiftLabel
				v.issue(&column, "invalid_label", "搭赠规则名称最多 120 字且不含控制字符")
				break
			}
		}
	}
	var repeatPtr *bool
	if importRowText(row, importColGiftRepeat) != "" {
		choice, ok := v.choice(importColGiftRepeat, []struct{ Label, Value string }{{"每满门槛赠一次", "true"}, {"达标只赠一次", "false"}})
		if ok {
			value := choice == "true"
			repeatPtr = &value
		}
	}
	var maxUses *int64
	maxUsesSet := false
	if text := importRowText(row, importColGiftMaxUses); text == "不限" {
		maxUsesSet = true
	} else if text != "" {
		if value, ok := v.quantity(importColGiftMaxUses, importColumnName(importColGiftMaxUses)); ok {
			maxUses = &value
			maxUsesSet = true
		}
	}
	if !okBuy || !okGift || giftProductID == nil {
		return importTierDraft{}, false
	}
	var split []policyGiftSplit
	splitSet := false
	for _, pair := range importSplitColumns {
		for _, column := range pair {
			if importRowText(row, column) != "" {
				splitSet = true
			}
		}
	}
	if splitSet {
		gap := false
		splitError := false
		for index, pair := range importSplitColumns {
			quantityText, businessText := importRowText(row, pair[0]), importRowText(row, pair[1])
			if quantityText == "" && businessText == "" {
				gap = true
				if index == 0 {
					column := pair[0]
					v.issue(&column, "split_pair_required", "填写拆分档位时，拆分1数量和拆分1业务类型必须成对填写")
					splitError = true
				}
				continue
			}
			if gap {
				column := pair[0]
				v.issue(&column, "split_non_contiguous", "拆分段必须从第1段连续填写，不能跳过前面的空段")
				splitError = true
				continue
			}
			if quantityText == "" || businessText == "" {
				column := pair[0]
				if quantityText == "" {
					column = pair[0]
				} else {
					column = pair[1]
				}
				v.issue(&column, "split_pair_required", "拆分数量和业务类型必须成对填写")
				splitError = true
				continue
			}
			quantity, ok := v.quantity(pair[0], importColumnName(pair[0]))
			if !ok {
				splitError = true
				continue
			}
			business := strings.TrimSpace(businessText)
			if !importValidText(business, 50) {
				column := pair[1]
				v.issue(&column, "split_business_type", "拆分业务类型须为 1 至 50 字且不含控制字符")
				splitError = true
				continue
			}
			split = append(split, policyGiftSplit{Quantity: quantity, BusinessType: business})
		}
		if !splitError && len(split) < 2 {
			column := importSplitColumns[1][0]
			v.issue(&column, "split_min_segments", "拆分档位至少须填写 2 段，请补充拆分2数量和拆分2业务类型")
		} else if !splitError && len(split) >= 2 {
			total := int64(0)
			for _, segment := range split {
				total += segment.Quantity
			}
			if total != giftQuantity {
				column := importColGiftQuantity
				v.issue(&column, "split_sum", "拆分数量合计须等于本行搭赠赠送量")
			}
		}
	}
	draft := importTierDraft{buyQuantity: buyQuantity, giftProductID: *giftProductID, giftQuantity: giftQuantity, label: label, repeat: repeatPtr, maxUses: maxUses, maxUsesSet: maxUsesSet, split: split, splitSet: splitSet}
	if units != nil {
		draft.buyUnitID = units.ID
	}
	if giftUnitSet {
		draft.giftUnitSet = true
		draft.giftUnit = giftUnit.ID
		original["gift_unit"] = Object{"id": giftUnit.ID, "name": giftUnit.Name}
	}
	return draft, true
}

type importGiftDraft struct {
	line       uint64
	noAutoGift bool
	window     importWindowPatch
	tier       *importTierDraft
}
type importFreightDraft struct {
	lines     []uint64
	unitCents int64
	key       importFreightKey
}
type importFreightKey struct{ customer, product, unit int64 }
type importCoordinateKey struct{ customer, product int64 }

func importCompareProduct(left, right importCoordinateKey) int {
	return cmp.Or(cmp.Compare(left.customer, right.customer), cmp.Compare(left.product, right.product))
}

type importRebateKey struct {
	scope, category               string
	customer, product, kind, unit int64
}

func importCompareRebate(left, right importRebateKey) int {
	return cmp.Or(cmp.Compare(left.scope, right.scope), cmp.Compare(left.category, right.category), cmp.Compare(left.customer, right.customer), cmp.Compare(left.product, right.product), cmp.Compare(left.kind, right.kind), cmp.Compare(left.unit, right.unit))
}

type importDrafts struct {
	rebates  map[importRebateKey]importRebateDraft
	gifts    map[importCoordinateKey][]importGiftDraft
	freights map[importFreightKey]*importFreightDraft
}

func importDraftsNew() *importDrafts {
	return &importDrafts{rebates: map[importRebateKey]importRebateDraft{}, gifts: map[importCoordinateKey][]importGiftDraft{}, freights: map[importFreightKey]*importFreightDraft{}}
}

func importAddUnifiedRow(ctx context.Context, tx *sql.Tx, d *importDirectory, row importCSVRow, plan *importPlan, drafts *importDrafts) error {
	v := importNewValidation(row, "customer-policies")
	original := v.original()
	original["sale_unit"], original["gift_unit"] = nil, nil
	hasRebate := false
	for _, column := range importRebateColumns {
		if importRowText(row, column) != "" {
			hasRebate = true
		}
	}
	hasGift := false
	for _, column := range append(append([]int{}, importGiftColumns...), importTierColumns...) {
		if importRowText(row, column) != "" {
			hasGift = true
		}
	}
	hasFreight := importRowText(row, importColFreight) != ""
	if !hasRebate && !hasGift && !hasFreight {
		column := importColRebateAmount
		v.issue(&column, "policy_required", "每行须填写至少一项返利、搭赠或运费")
	}
	rebateScope := ""
	if hasRebate {
		var ok bool
		rebateScope, ok = v.choiceOr(importColRebateScope, "customer_product", []struct{ Label, Value string }{{"客户指定商品", "customer_product"}, {"客户全部商品", "customer_all"}, {"客户类别", "category"}})
		if !ok {
			rebateScope = ""
		}
	}
	giftForCustomer := true
	giftScopeOK := true
	if hasGift {
		value, ok := v.choiceOr(importColGiftScope, "customer", []struct{ Label, Value string }{{"指定客户", "customer"}, {"所有客户", "all"}})
		giftForCustomer, giftScopeOK = value == "customer", ok
	}
	noAutoGift := false
	arrangementOK := true
	if hasGift {
		value, ok := v.choiceOr(importColGiftArrangement, "false", []struct{ Label, Value string }{{"按本页档位赠送", "false"}, {"不自动搭赠", "true"}})
		noAutoGift, arrangementOK = value == "true", ok
	}
	needCustomer := hasFreight || giftForCustomer && hasGift || rebateScope == "customer_product" || rebateScope == "customer_all"
	needProduct := hasFreight || hasGift || rebateScope == "customer_product"
	needSaleUnit := hasFreight || hasGift && arrangementOK && !noAutoGift || rebateScope == "customer_product"
	var customerID, productID *int64
	if needCustomer {
		if id, ok := v.directoryMatch(importColCustomerCode, importColCustomerName, "客户名称", "客户", d); ok {
			customerID = &id
		}
	} else {
		v.blank([]int{importColCustomerName, importColCustomerCode}, "本行政策无需指定客户，请将客户名称及编号留空")
	}
	if needProduct {
		if id, ok := v.directoryMatch(importColProductCode, importColProductName, "销售商品名称", "商品", d); ok {
			productID = &id
		}
	} else {
		v.blank([]int{importColProductName, importColProductCode}, "本行政策无需指定商品，请将商品名称及编号留空")
	}
	if customerID != nil {
		original["customer"] = d.customerMatched(*customerID)
	}
	if productID != nil {
		original["product"] = d.productMatched(*productID)
	}
	var saleUnit *importMatchedUnit
	if needSaleUnit {
		var product Object
		if productID != nil {
			product = d.productByID[*productID]
		}
		if unit, ok := importMatchUnit(v, importColSaleUnit, product, "全部单位"); ok {
			saleUnit = &unit
			original["sale_unit"] = Object{"id": unit.ID, "name": unit.Name}
		}
	} else {
		v.blank([]int{importColSaleUnit}, "本行政策适用于整组或不涉及商品，请将销售单位留空")
	}
	var rebate *importRebateDraft
	if rebateScope != "" {
		var unitID *int64
		if saleUnit != nil {
			unitID = saleUnit.ID
		}
		var err error
		rebate, err = importRebateDraftOf(ctx, tx, v, rebateScope, customerID, productID, unitID)
		if err != nil {
			return err
		}
	}
	var gift *importGiftDraft
	if hasGift && giftScopeOK && arrangementOK {
		window := importParseWindowPatch(v, importColGiftEnabled)
		draft := importGiftDraft{line: row.Line, noAutoGift: noAutoGift, window: window}
		if noAutoGift {
			v.blank(importTierColumns, "「不自动搭赠」作用于整组，请留空档位列")
		} else if tier, ok := importTierDraftOf(v, d, original, saleUnit, productID); ok {
			draft.tier = &tier
		}
		gift = &draft
	}
	var freight *importFreightDraft
	if hasFreight {
		unitID := int64(0)
		if saleUnit != nil {
			if saleUnit.ID != nil {
				unitID = *saleUnit.ID
			} else {
				column := importColSaleUnit
				v.issue(&column, "unit_required", "运费须指定具体销售单位，不能使用全部单位")
			}
		}
		if cents, ok := v.amount(importColFreight, importColumnName(importColFreight), 1_000_000); ok && customerID != nil && productID != nil && unitID > 0 {
			freight = &importFreightDraft{lines: []uint64{row.Line}, unitCents: cents}
			freight.key = importFreightKey{*customerID, *productID, unitID}
		}
	}
	plan.Rows = append(plan.Rows, original)
	if len(v.issues) > 0 {
		plan.Issues = append(plan.Issues, v.issues...)
		return nil
	}
	if gift != nil && productID != nil {
		key := importCoordinateKey{product: *productID}
		if giftForCustomer {
			key.customer = policyValue(customerID)
		}
		drafts.gifts[key] = append(drafts.gifts[key], *gift)
	}
	if rebate != nil {
		cat := ""
		if rebate.rule.Category != nil {
			cat = *rebate.rule.Category
		}
		key := importRebateKey{rebate.rule.Scope, cat, policyValue(rebate.rule.CustomerID), policyValue(rebate.rule.ProductID), rebate.rule.TypeID, policyValue(rebate.rule.UnitID)}
		if first, found := drafts.rebates[key]; found {
			column := rebate.valueColumn
			v.issue(&column, "duplicate_rebate", fmt.Sprintf("同一返利坐标已在第 %d 行填写", first.ruleLine))
		} else {
			rebate.ruleLine = row.Line
			drafts.rebates[key] = *rebate
		}
	}
	if freight != nil {
		key := freight.key
		if existing, found := drafts.freights[key]; found {
			if existing.unitCents == freight.unitCents {
				existing.lines = append(existing.lines, row.Line)
			} else {
				column := importColFreight
				v.issue(&column, "freight_conflict", fmt.Sprintf("同一客户、商品和销售单位的运费与第 %d 行不一致", existing.lines[0]))
			}
		} else {
			drafts.freights[key] = freight
		}
	}
	if len(v.issues) > 0 {
		plan.Issues = append(plan.Issues, v.issues...)
	}
	return nil
}

type importGroupWindow struct {
	enabled *struct {
		line  uint64
		value bool
	}
	starts *struct {
		line  uint64
		value *string
	}
	ends *struct {
		line  uint64
		value *string
	}
}

func (group *importGroupWindow) agree(v *importRowValidation, draft importGiftDraft) {
	if draft.window.Enabled != nil {
		value := *draft.window.Enabled
		if group.enabled == nil {
			group.enabled = &struct {
				line  uint64
				value bool
			}{draft.line, value}
		} else if group.enabled.value != value {
			column := importColGiftEnabled
			v.issue(&column, "gift_group_mismatch", fmt.Sprintf("启用状态及日期对同一搭赠组生效，此值与第 %d 行不一致", group.enabled.line))
		}
	}
	for offset, target := range []struct {
		patch importOptionalDate
		out   **struct {
			line  uint64
			value *string
		}
	}{{draft.window.Starts, &group.starts}, {draft.window.Ends, &group.ends}} {
		if !target.patch.Set {
			continue
		}
		if *target.out == nil {
			*target.out = &struct {
				line  uint64
				value *string
			}{draft.line, target.patch.Value}
		} else if !importPtrEqual((*target.out).value, target.patch.Value) {
			column := importColGiftEnabled + offset + 1
			v.issue(&column, "gift_group_mismatch", fmt.Sprintf("启用状态及日期对同一搭赠组生效，此值与第 %d 行不一致", (*target.out).line))
		}
	}
}
func (group importGroupWindow) patch() importWindowPatch {
	patch := importWindowPatch{}
	if group.enabled != nil {
		value := group.enabled.value
		patch.Enabled = &value
	}
	if group.starts != nil {
		patch.Starts = importOptionalDate{true, group.starts.value}
	}
	if group.ends != nil {
		patch.Ends = importOptionalDate{true, group.ends.value}
	}
	return patch
}
func (group importGroupWindow) line(offset int, fallback uint64) uint64 {
	if offset == 0 && group.enabled != nil {
		return group.enabled.line
	}
	if offset == 1 && group.starts != nil {
		return group.starts.line
	}
	if offset == 2 && group.ends != nil {
		return group.ends.line
	}
	return fallback
}

type importGiftGroupBuild struct {
	lines      []uint64
	changes    map[importTierKey]importTierDraft
	changeLine map[importTierKey]uint64
	window     importGroupWindow
	noAutoGift bool
}

func importTierDraftApply(draft importTierDraft, current *policyTier, line uint64, d *importDirectory, issues *[]importIssue) *policyTier {
	addIssue := func(column int, code, message string) {
		name := importColumnName(column)
		*issues = append(*issues, importIssue{Line: &line, Field: &name, Code: code, Message: message})
	}
	if current != nil && importTierHasSplit(*current) && !draft.splitSet {
		addIssue(importColBuyQuantity, "split_protected", "该档位已有拆分搭赠，请到「优惠与规则」修改此档位")
		return nil
	}
	var giftUnitID *int64
	if draft.giftUnitSet {
		giftUnitID = draft.giftUnit
	} else if current != nil && current.GiftProductID == draft.giftProductID {
		giftUnitID = current.GiftUnitID
	} else {
		addIssue(importColGiftUnit, "unit_required", "新增档位或更换赠品时，请填写赠品单位名称或「默认单位」")
		return nil
	}
	product := d.productByID[draft.giftProductID]
	if product == nil {
		addIssue(importColGiftUnit, "unit_not_found", "赠品单位档案无效，请先修正商品的单位档案")
		return nil
	}
	available, ok := importProductUnits(product, true)
	if !ok {
		addIssue(importColGiftUnit, "unit_not_found", "赠品单位档案无效，请先修正商品的单位档案")
		return nil
	}
	if giftUnitID != nil {
		if _, found := available[*giftUnitID]; !found {
			addIssue(importColGiftUnit, "unit_not_found", "档案已无法使用原赠品单位，请先核对档案。如需随商品默认单位，请填写「默认单位」")
			return nil
		}
	}
	repeat := false
	if current != nil {
		repeat = current.Repeat
	}
	if draft.repeat != nil {
		repeat = *draft.repeat
	}
	maxUses := (*int64)(nil)
	if current != nil {
		maxUses = current.MaxUses
	}
	if draft.maxUsesSet {
		maxUses = draft.maxUses
	}
	if !repeat && maxUses != nil {
		addIssue(importColGiftMaxUses, "tier_limit_requires_repeat", "只有循环赠送可以设置触发次数上限，切换为达标赠时请填写「不限」清除上限")
		return nil
	}
	label := "搭赠"
	if current != nil {
		label = current.Label
	}
	if draft.label != nil {
		label = *draft.label
	}
	return &policyTier{BuyQuantity: draft.buyQuantity, GiftProductID: draft.giftProductID, GiftQuantity: draft.giftQuantity, Label: label, Repeat: repeat, MaxUses: maxUses, BuyUnitID: draft.buyUnitID, GiftUnitID: giftUnitID, Split: draft.split}
}

func importBuildGiftGroup(drafts []importGiftDraft, issues *[]importIssue) *importGiftGroupBuild {
	first := drafts[0]
	group := &importGiftGroupBuild{changes: map[importTierKey]importTierDraft{}, changeLine: map[importTierKey]uint64{}, noAutoGift: first.noAutoGift}
	for _, draft := range drafts {
		group.lines = append(group.lines, draft.line)
		v := &importRowValidation{row: importCSVRow{Line: draft.line}, kind: "customer-policies", columns: importCombined}
		group.window.agree(v, draft)
		*issues = append(*issues, v.issues...)
		if draft.noAutoGift != group.noAutoGift {
			column := importColGiftArrangement
			*issues = append(*issues, importIssue{Line: &draft.line, Field: &importCombined[column], Code: "gift_group_mismatch", Message: fmt.Sprintf("同一搭赠组不能同时设置档位与不自动搭赠，请核对第 %d 行", first.line)})
		} else if draft.noAutoGift && draft.line != first.line {
			column := importColGiftArrangement
			*issues = append(*issues, importIssue{Line: &draft.line, Field: &importCombined[column], Code: "duplicate_no_auto_gift", Message: fmt.Sprintf("同一搭赠组只能填写一次不自动搭赠，请核对第 %d 行", first.line)})
		}
		if draft.tier != nil {
			key := draft.tier.key()
			if _, exists := group.changes[key]; exists {
				column := importColBuyQuantity
				*issues = append(*issues, importIssue{Line: &draft.line, Field: &importCombined[column], Code: "duplicate_tier", Message: fmt.Sprintf("同一单位和门槛已在第 %d 行填写", group.changeLine[key])})
			} else {
				group.changes[key] = *draft.tier
				group.changeLine[key] = draft.line
			}
		}
	}
	return group
}

func (group *importGiftGroupBuild) apply(customerID *int64, productID int64, current Object, d *importDirectory, issues *[]importIssue) ([]uint64, *policyGiftSave, error) {
	firstLine := group.lines[0]
	addIssue := func(line uint64, column int, code, message string) {
		name := importColumnName(column)
		*issues = append(*issues, importIssue{Line: &line, Field: &name, Code: code, Message: message})
	}
	if current != nil && current["no_auto_gift"] == true && !group.noAutoGift {
		allSpecific := true
		for key := range group.changes {
			if key.Unit == 0 {
				allSpecific = false
			}
		}
		if allSpecific {
			addIssue(firstLine, importColGiftArrangement, "gift_group_protected", "该规则已按全部单位阻断搭赠，取消阻断会影响其他单位，请到「优惠与规则」调整")
			return nil, nil, nil
		}
	}
	patch := group.window.patch()
	window, problem := patch.apply(current)
	if problem != nil {
		addIssue(group.window.line(problem.Offset, firstLine), importColGiftEnabled+problem.Offset, problem.Code, problem.Message)
		return nil, nil, nil
	}
	oldTiers, err := importCurrentTiers(current)
	if err != nil {
		return nil, nil, err
	}
	tiers := map[importTierKey]policyTier{}
	for _, tier := range oldTiers {
		key := importTierKey{0, tier.BuyQuantity}
		if tier.BuyUnitID != nil {
			key.Unit = *tier.BuyUnitID
		}
		if _, exists := tiers[key]; exists {
			addIssue(firstLine, importColBuyQuantity, "gift_group_protected", "现有搭赠规则包含重复档位，请先到「优惠与规则」修正")
			return nil, nil, nil
		}
		tiers[key] = tier
	}
	before := len(*issues)
	missingOld := false
	for key := range tiers {
		if _, found := group.changes[key]; !found {
			missingOld = true
			break
		}
	}
	if missingOld {
		if group.noAutoGift {
			addIssue(firstLine, importColGiftArrangement, "gift_group_protected", "已有档位会受影响，请到「优惠与规则」修改整组搭赠安排")
		}
		if current != nil {
			projected := importRuleState{window.Enabled, window.Starts, window.Ends}
			state := importCurrentState(current)
			changed := []bool{projected.Enabled != state.Enabled, !importPtrEqual(projected.Starts, state.Starts), !importPtrEqual(projected.Ends, state.Ends)}
			for offset, value := range changed {
				if value {
					addIssue(group.window.line(offset, firstLine), importColGiftEnabled+offset, "gift_group_protected", "修改启用状态或有效期会影响本批未涉及的档位，请到「优惠与规则」修改整组")
				}
			}
		}
	}
	changeKeys := make([]importTierKey, 0, len(group.changes))
	for key := range group.changes {
		changeKeys = append(changeKeys, key)
	}
	sort.Slice(changeKeys, func(i, j int) bool {
		if changeKeys[i].Unit != changeKeys[j].Unit {
			return changeKeys[i].Unit < changeKeys[j].Unit
		}
		return changeKeys[i].Quantity < changeKeys[j].Quantity
	})
	for _, key := range changeKeys {
		draft := group.changes[key]
		var existing *policyTier
		if tier, ok := tiers[key]; ok {
			copy := tier
			existing = &copy
		}
		if tier := importTierDraftApply(draft, existing, group.changeLine[key], d, issues); tier != nil {
			tiers[key] = *tier
		}
	}
	if len(*issues) != before {
		return nil, nil, nil
	}
	rule := &policyGiftSave{Scope: "all", CustomerID: customerID, ProductID: productID, NoAutoGift: group.noAutoGift, Enabled: window.Enabled, StartsOn: window.Starts, EndsOn: window.Ends, Tiers: []policyTier{}}
	if customerID != nil {
		rule.Scope = "customer"
	}
	keys := make([]importTierKey, 0, len(tiers))
	for key := range tiers {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Unit != keys[j].Unit {
			return keys[i].Unit < keys[j].Unit
		}
		return keys[i].Quantity < keys[j].Quantity
	})
	for _, key := range keys {
		rule.Tiers = append(rule.Tiers, tiers[key])
	}
	original, _ := json.Marshal(rule.Tiers)
	if err := policyCheckGift(rule); err != nil {
		message := err.Error()
		if api, ok := err.(*APIError); ok {
			message = api.Message
		}
		addIssue(firstLine, importColBuyQuantity, "invalid_rule", message)
		return nil, nil, nil
	}
	after, _ := json.Marshal(rule.Tiers)
	if string(original) != string(after) {
		addIssue(firstLine, importColBuyQuantity, "gift_group_protected", "现有档位需要调整后才能保存，请先到「优惠与规则」修正")
		return nil, nil, nil
	}
	return group.lines, rule, nil
}

func importBuildUnifiedPlan(ctx context.Context, tx *sql.Tx, rows []importCSVRow, d *importDirectory, overwrite bool, options Object, validateOptions bool) (*importPlan, error) {
	plan := importNewPlan("customer-policies", len(rows))
	drafts := importDraftsNew()
	for _, row := range rows {
		if err := importAddUnifiedRow(ctx, tx, d, row, plan, drafts); err != nil {
			return nil, err
		}
	}
	for _, key := range slices.SortedFunc(maps.Keys(drafts.rebates), importCompareRebate) {
		draft := drafts.rebates[key]
		current, err := importCurrentRebate(ctx, tx, draft.rule)
		if err != nil {
			return nil, err
		}
		window, problem := draft.window.apply(current)
		if problem != nil {
			column := importColRebateEnabled + problem.Offset
			line := draft.ruleLine
			plan.addIssue(&line, &importCombined[column], problem.Code, problem.Message)
			continue
		}
		rule := draft.rule
		rule.Enabled, rule.StartsOn, rule.EndsOn = window.Enabled, window.Starts, window.Ends
		if err := policyCheckRebate(&rule); err != nil {
			message := err.Error()
			if api, ok := err.(*APIError); ok {
				message = api.Message
			}
			line := draft.ruleLine
			plan.addIssue(&line, &importCombined[draft.valueColumn], "invalid_rule", message)
			continue
		}
		if err := plan.addLegacyChange(ctx, tx, []uint64{draft.ruleLine}, importRule{Rebate: &rule}, d, true, overwrite, draft.valueColumn); err != nil {
			return nil, err
		}
	}
	for _, key := range slices.SortedFunc(maps.Keys(drafts.gifts), importCompareProduct) {
		list := drafts.gifts[key]
		before := len(plan.Issues)
		group := importBuildGiftGroup(list, &plan.Issues)
		if len(plan.Issues) != before {
			continue
		}
		var customerID *int64
		productID := key.product
		scope := "all"
		if key.customer != 0 {
			customerID = &key.customer
			scope = "customer"
		}
		current, err := importCurrentGift(ctx, tx, scope, customerID, productID)
		if err != nil {
			return nil, err
		}
		lines, rule, err := group.apply(customerID, productID, current, d, &plan.Issues)
		if err != nil {
			return nil, err
		}
		if rule == nil {
			continue
		}
		var explicit []importExplicitSplit
		if rule.Enabled {
			for _, draft := range list {
				if draft.tier == nil || !draft.tier.splitSet {
					continue
				}
				key := draft.tier.key()
				if group.changeLine[key] != draft.line {
					continue
				}
				for index, segment := range draft.tier.split {
					if index < len(importSplitColumns) {
						explicit = append(explicit, importExplicitSplit{
							Line:         draft.line,
							Column:       importSplitColumns[index][1],
							BusinessType: segment.BusinessType,
						})
					}
				}
			}
		}
		if len(explicit) > 0 {
			plan.ExplicitSplits = append(plan.ExplicitSplits, explicit...)
			if validateOptions {
				available := map[string]bool{}
				if options != nil && options["degraded"] != true && options["stale"] != true {
					for _, option := range Objects(options["options"]) {
						if value := strings.TrimSpace(Str(option["value"])); value != "" {
							available[value] = true
						}
					}
				}
				invalid := false
				for _, segment := range explicit {
					if len(available) == 0 {
						line := segment.Line
						plan.addIssue(&line, &importCombined[segment.Column], "split_business_type", "当前无法校验拆分业务类型选项，选项服务暂不可用，请稍后重试后再启用拆分档位")
						invalid = true
						continue
					}
					if !available[segment.BusinessType] {
						line := segment.Line
						plan.addIssue(&line, &importCombined[segment.Column], "split_business_type", fmt.Sprintf("拆分业务类型「%s」不在智邦当前可选项内，请修正后重试或停用该规则", segment.BusinessType))
						invalid = true
					}
				}
				if invalid {
					continue
				}
			}
		}
		column := importColBuyQuantity
		if rule.NoAutoGift {
			column = importColGiftArrangement
		}
		if err := plan.addLegacyChange(ctx, tx, lines, importRule{Gift: rule}, d, true, overwrite, column); err != nil {
			return nil, err
		}
	}
	freightKeys := slices.Collect(maps.Keys(drafts.freights))
	slices.SortFunc(freightKeys, func(a, b importFreightKey) int {
		return cmp.Or(cmp.Compare(a.customer, b.customer), cmp.Compare(a.product, b.product), cmp.Compare(a.unit, b.unit))
	})
	for _, key := range freightKeys {
		draft := drafts.freights[key]
		rule := importRule{Freight: &importFreightSave{CustomerID: key.customer, ProductID: key.product, UnitID: key.unit, UnitCents: draft.unitCents}}
		if err := plan.addLegacyChange(ctx, tx, draft.lines, rule, d, true, overwrite, importColFreight); err != nil {
			return nil, err
		}
	}
	importSortIssues(plan.Issues)
	return plan, nil
}
