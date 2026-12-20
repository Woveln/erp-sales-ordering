package sales

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
)

type importRowValidation struct {
	row     importCSVRow
	kind    string
	columns []string
	issues  []importIssue
}

func importNewValidation(row importCSVRow, kind string) *importRowValidation {
	columns, _ := importColumns(kind)
	return &importRowValidation{row: row, kind: kind, columns: columns}
}
func (v *importRowValidation) issue(index *int, code, message string) {
	var field *string
	if index != nil && *index >= 0 && *index < len(v.columns) {
		column := *index
		name := importValidationFieldName(v.row, v.columns, column)
		field = &name
	}
	line := v.row.Line
	v.issues = append(v.issues, importIssue{Line: &line, Field: field, Code: code, Message: message})
}
func importValidationFieldName(row importCSVRow, columns []string, index int) string {
	if (row.legacyCombined || row.legacyUnits) && index == importColBuyQuantity {
		return "搭赠赠送量"
	}
	if index >= 0 && index < len(columns) {
		return columns[index]
	}
	return "模板之外"
}

func (v *importRowValidation) check(index int, value any, err error) (any, bool) {
	if err != nil {
		message := err.Error()
		if api, ok := err.(*APIError); ok {
			message = api.Message
		}
		prefix := fmt.Sprintf("CSV 第 %d 行：", v.row.Line)
		message = strings.TrimPrefix(message, prefix)
		column := index
		v.issue(&column, "invalid_value", message)
		return nil, false
	}
	return value, true
}
func (v *importRowValidation) amount(index int, label string, max int64) (int64, bool) {
	value, err := importRowAmount(v.row, index, label, max)
	result, ok := v.check(index, value, err)
	if !ok {
		return 0, false
	}
	return result.(int64), true
}
func (v *importRowValidation) quantity(index int, label string) (int64, bool) {
	value, err := importRowQuantity(v.row, index, label)
	result, ok := v.check(index, value, err)
	if !ok {
		return 0, false
	}
	return result.(int64), true
}
func (v *importRowValidation) boolean(index int, label string, defaultValue bool) (bool, bool) {
	value, err := importRowBool(v.row, index, label, defaultValue)
	result, ok := v.check(index, value, err)
	if !ok {
		return false, false
	}
	return result.(bool), true
}
func (v *importRowValidation) date(index int, label string) (*string, bool) {
	value, err := importRowDate(v.row, index, label)
	result, ok := v.check(index, value, err)
	if !ok {
		return nil, false
	}
	return result.(*string), true
}
func (v *importRowValidation) choice(index int, choices []struct {
	Label string
	Value string
}) (string, bool) {
	value := importRowText(v.row, index)
	for _, choice := range choices {
		if choice.Label == value {
			return choice.Value, true
		}
	}
	labels := make([]string, len(choices))
	for i, choice := range choices {
		labels[i] = "「" + choice.Label + "」"
	}
	column := index
	v.issue(&column, "invalid_choice", v.columns[index]+"请填写"+strings.Join(labels, "或"))
	return "", false
}
func (v *importRowValidation) choiceOr(index int, defaultValue string, choices []struct {
	Label string
	Value string
}) (string, bool) {
	if importRowText(v.row, index) == "" {
		return defaultValue, true
	}
	return v.choice(index, choices)
}
func (v *importRowValidation) blank(indices []int, message string) {
	for _, index := range indices {
		if importRowText(v.row, index) != "" {
			column := index
			v.issue(&column, "must_be_blank", message)
		}
	}
}
func (v *importRowValidation) window(index int) (importWindow, bool) {
	enabled, okEnabled := v.boolean(index, v.columns[index], true)
	starts, okStarts := v.date(index+1, v.columns[index+1])
	ends, okEnds := v.date(index+2, v.columns[index+2])
	if okStarts && okEnds && starts != nil && ends != nil && *starts > *ends {
		column := index + 2
		v.issue(&column, "date_order", "生效日期不能晚于截止日期，请修正生效日或截止日")
		okEnds = false
	}
	if !okEnabled || !okStarts || !okEnds {
		return importWindow{}, false
	}
	return importWindow{enabled, starts, ends}, true
}
func (v *importRowValidation) directoryMatch(codeIndex, nameIndex int, label, kind string, d *importDirectory) (int64, bool) {
	names, codes := d.productName, d.productCode
	if kind == "客户" {
		names, codes = d.customerName, d.customerCode
	}
	inputCode, inputName := importRowText(v.row, codeIndex), importRowText(v.row, nameIndex)
	id, code, message := importLookupDirectory(inputCode, inputName, label, kind, names, codes)
	if code == "" && ValidID(id) {
		return id, true
	}
	index := codeIndex
	if strings.Contains(message, label+"「") {
		index = nameIndex
	}
	column := index
	v.issue(&column, code, message)
	if column == codeIndex && inputName != "" {
		if _, other, text := importLookupDirectory("", inputName, label, kind, names, codes); other != "" {
			v.issue(&nameIndex, other, text)
		}
	}
	return 0, false
}
func (v *importRowValidation) original() Object {
	fields := map[string]string{}
	for index, name := range v.columns {
		if index < len(v.row.Fields) {
			fields[name] = v.row.Fields[index]
		}
	}
	return Object{"line": v.row.Line, "fields": fields, "customer": nil, "product": nil, "gift_product": nil}
}

var importScopeChoices = []struct{ Label, Value string }{{"客户类别", "category"}, {"客户全部商品", "customer_all"}, {"客户指定商品", "customer_product"}}

func importRebateRow(ctx context.Context, tx *sql.Tx, v *importRowValidation, d *importDirectory, original Object) (*policyRebateSave, bool, error) {
	row := v.row
	scope, okScope := v.choice(0, importScopeChoices)
	var category *string
	if scope == "category" {
		value := importRowText(row, 1)
		if !importValidText(value, 120) {
			column := 1
			v.issue(&column, "invalid_category", "客户类别不能为空，最多 120 字且不含控制字符")
		}
		category = &value
		v.blank([]int{2, 3, 4, 5}, "客户类别规则请将客户编号、客户名称、销售商品编号和销售商品名称留空")
	} else if okScope {
		if scope == "customer_all" {
			v.blank([]int{1}, "客户全部商品规则请将客户类别留空")
			v.blank([]int{4, 5}, "客户全部商品规则请将销售商品编号和销售商品名称留空")
		} else {
			v.blank([]int{1}, "客户指定商品规则请将客户类别留空")
		}
	}
	var customerID, productID *int64
	if scope == "customer_all" || scope == "customer_product" {
		if id, ok := v.directoryMatch(2, 3, "客户名称", "客户", d); ok {
			customerID = &id
		}
	}
	if scope == "customer_product" {
		if id, ok := v.directoryMatch(4, 5, "销售商品名称", "商品", d); ok {
			productID = &id
		}
	}
	if customerID != nil {
		original["customer"] = d.customerMatched(*customerID)
	}
	if productID != nil {
		original["product"] = d.productMatched(*productID)
	}
	var typeID int64
	var typeOK bool
	if id, err := policyTypeID(ctx, tx, importRowText(row, 6)); err == nil {
		typeID, typeOK = id, true
	} else if api, ok := err.(*APIError); ok && api.Status < 500 {
		column := 6
		v.issue(&column, "rebate_type_not_found", "返利种类不存在，请填写「返利种类管理」中已有的名称")
	} else {
		return nil, false, err
	}
	method, methodOK := v.choice(7, []struct{ Label, Value string }{{"成交额比例", "percent"}, {"主单位定额", "fixed"}})
	var rateBPS, perUnit *int64
	if methodOK {
		if method == "percent" {
			if value, ok := v.amount(8, "返利比例（%）", 10_000); ok {
				rateBPS = &value
			}
		} else {
			if value, ok := v.amount(8, "每主单位返利（元）", 1_000_000); ok {
				zero := int64(0)
				rateBPS, perUnit = &zero, &value
			}
		}
	}
	if scope == "category" || scope == "customer_all" {
		message := "客户类别和客户全部商品只支持正常返利的成交额比例"
		if typeOK && typeID != 1 {
			column := 6
			v.issue(&column, "scope_rebate_type", message)
		}
		if method == "fixed" {
			column := 7
			v.issue(&column, "scope_rebate_method", message)
		}
	}
	window, windowOK := v.window(9)
	if len(v.issues) > 0 || !okScope || !typeOK || !methodOK || rateBPS == nil || !windowOK {
		return nil, false, nil
	}
	rule := &policyRebateSave{Scope: scope, Category: category, CustomerID: customerID, ProductID: productID, TypeID: typeID, RateBPS: *rateBPS, PerUnitCents: perUnit, Enabled: window.Enabled, StartsOn: window.Starts, EndsOn: window.Ends}
	if err := policyCheckRebate(rule); err != nil {
		message := err.Error()
		if api, ok := err.(*APIError); ok {
			message = api.Message
		}
		v.issue(nil, "invalid_rule", message)
		return nil, false, nil
	}
	return rule, true, nil
}

func importGiftTierLegacy(v *importRowValidation, d *importDirectory, original Object) (policyTier, bool) {
	row := v.row
	buy, okBuy := v.quantity(6, "买入门槛")
	giftID, okGift := v.directoryMatch(7, 8, "赠品商品名称", "商品", d)
	if okGift {
		original["gift_product"] = d.productMatched(giftID)
	}
	giftQty, okQty := v.quantity(9, "每档赠送数量")
	label := importRowText(row, 10)
	if !importValidText(label, 120) {
		column := 10
		v.issue(&column, "invalid_label", "规则名称必须为 1 至 120 个字符且不含控制字符")
	}
	repeat, okRepeat := v.choice(11, []struct{ Label, Value string }{{"每满门槛赠一次", "true"}, {"达标只赠一次", "false"}})
	var maxUses *int64
	okMax := true
	if importRowText(row, 12) != "" {
		value, ok := v.quantity(12, "单订单最多触发次数")
		okMax = ok
		if ok {
			maxUses = &value
		}
	}
	if okRepeat && repeat == "false" && importRowText(row, 12) != "" {
		column := 12
		v.issue(&column, "tier_limit_requires_repeat", "只有循环赠送可以填写单订单最多触发次数")
	}
	if !okBuy || !okGift || !okQty || !okRepeat || !okMax {
		return policyTier{}, false
	}
	return policyTier{BuyQuantity: buy, GiftProductID: giftID, GiftQuantity: giftQty, Label: label, Repeat: repeat == "true", MaxUses: maxUses}, true
}

func importGiftRow(v *importRowValidation, d *importDirectory, original Object) (*policyGiftSave, bool) {
	scope, okScope := v.choice(0, []struct{ Label, Value string }{{"所有客户", "all"}, {"指定客户", "customer"}})
	var customerID *int64
	if scope == "all" {
		v.blank([]int{1, 2}, "所有客户规则请将客户编号和客户名称留空")
	} else if okScope {
		if id, ok := v.directoryMatch(1, 2, "客户名称", "客户", d); ok {
			customerID = &id
			original["customer"] = d.customerMatched(id)
		}
	}
	productID, okProduct := v.directoryMatch(3, 4, "销售商品名称", "商品", d)
	if okProduct {
		original["product"] = d.productMatched(productID)
	}
	arrangement, okArrangement := v.choice(5, []struct{ Label, Value string }{{"按本页档位赠送", "false"}, {"不自动搭赠", "true"}})
	window, okWindow := v.window(13)
	var tier *policyTier
	if okArrangement && arrangement == "true" {
		v.blank([]int{6, 7, 8, 9, 10, 11, 12}, "「不自动搭赠」时请将买入门槛、赠品商品编号、赠品商品名称、每档赠送数量、规则名称、赠送方式和触发次数留空")
	} else if okArrangement {
		if value, ok := importGiftTierLegacy(v, d, original); ok {
			tier = &value
		}
	}
	if len(v.issues) > 0 || !okScope || !okProduct || !okArrangement || !okWindow {
		return nil, false
	}
	rule := &policyGiftSave{Scope: scope, CustomerID: customerID, ProductID: productID, NoAutoGift: arrangement == "true", Enabled: window.Enabled, StartsOn: window.Starts, EndsOn: window.Ends}
	if tier != nil {
		rule.Tiers = []policyTier{*tier}
	} else {
		rule.Tiers = []policyTier{}
	}
	return rule, true
}

type importGiftGroup struct {
	lines []uint64
	rule  policyGiftSave
}

func (group *importGiftGroup) add(v *importRowValidation, rule policyGiftSave) {
	first := group.lines[0]
	for _, check := range []struct {
		index int
		ok    bool
	}{{5, group.rule.NoAutoGift == rule.NoAutoGift}, {13, group.rule.Enabled == rule.Enabled}, {14, importPtrEqual(group.rule.StartsOn, rule.StartsOn)}, {15, importPtrEqual(group.rule.EndsOn, rule.EndsOn)}} {
		if !check.ok {
			column := check.index
			v.issue(&column, "gift_group_mismatch", fmt.Sprintf("同一搭赠规则的启用状态、生效区间与安排必须一致，请与第 %d 行核对", first))
		}
	}
	if group.rule.NoAutoGift && rule.NoAutoGift {
		column := 5
		v.issue(&column, "duplicate_no_auto_gift", fmt.Sprintf("同一搭赠规则只能填写一行「不自动搭赠」，第 %d 行已填写", first))
	}
	if len(rule.Tiers) == 1 {
		tier := rule.Tiers[0]
		if len(group.rule.Tiers) >= 25 {
			column := 6
			v.issue(&column, "too_many_tiers", "同一商品最多 25 档，并且买入门槛不能重复")
		}
		for index, old := range group.rule.Tiers {
			if old.BuyQuantity == tier.BuyQuantity {
				column := 6
				v.issue(&column, "duplicate_tier", fmt.Sprintf("同一商品最多 25 档，并且买入门槛不能重复，请核对第 %d 行", group.lines[index]))
				break
			}
		}
		if len(v.issues) == 0 {
			group.rule.Tiers = append(group.rule.Tiers, tier)
		}
	}
	if len(v.issues) == 0 {
		group.lines = append(group.lines, v.row.Line)
	}
}

func importPtrEqual(left, right *string) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}

func importBuildLegacyRulesPlan(ctx context.Context, tx *sql.Tx, kind string, rows []importCSVRow, d *importDirectory, overwrite bool) (*importPlan, error) {
	plan := importNewPlan(kind, len(rows))
	if kind == "rebate-rules" {
		type item struct {
			line int
			rule policyRebateSave
		}
		items := map[string]item{}
		keys := []string{}
		for _, row := range rows {
			v := importNewValidation(row, kind)
			original := v.original()
			rule, ok, err := importRebateRow(ctx, tx, v, d, original)
			if err != nil {
				return nil, err
			}
			if ok {
				cat := ""
				if rule.Category != nil {
					cat = *rule.Category
				}
				key := fmt.Sprintf("%s|%s|%s|%s|%d", rule.Scope, cat, importDeref(rule.CustomerID), importDeref(rule.ProductID), rule.TypeID)
				if existing, found := items[key]; found {
					column := 0
					v.issue(&column, "duplicate_rebate", fmt.Sprintf("同一返利规则的适用范围与客户/商品/类别重复，请核对第 %d 行", rows[existing.line].Line))
				} else {
					items[key] = item{len(plan.Rows), *rule}
					keys = append(keys, key)
				}
			}
			plan.Issues = append(plan.Issues, v.issues...)
			plan.Rows = append(plan.Rows, original)
		}
		sort.SliceStable(keys, func(i, j int) bool { return items[keys[i]].line < items[keys[j]].line })
		for _, key := range keys {
			entry := items[key]
			line := rows[entry.line].Line
			if err := plan.addLegacyChange(ctx, tx, []uint64{line}, importRule{Rebate: &entry.rule}, d, false, overwrite, 0); err != nil {
				return nil, err
			}
		}
	} else {
		groups := map[importCoordinateKey]*importGiftGroup{}
		for _, row := range rows {
			v := importNewValidation(row, kind)
			original := v.original()
			rule, ok := importGiftRow(v, d, original)
			if ok {
				key := importCoordinateKey{policyValue(rule.CustomerID), rule.ProductID}
				if existing, found := groups[key]; found {
					existing.add(v, *rule)
				} else {
					groups[key] = &importGiftGroup{lines: []uint64{row.Line}, rule: *rule}
				}
			}
			plan.Issues = append(plan.Issues, v.issues...)
			plan.Rows = append(plan.Rows, original)
		}
		for _, key := range slices.SortedFunc(maps.Keys(groups), importCompareProduct) {
			group := groups[key]
			if err := policyCheckGift(&group.rule); err != nil {
				line := group.lines[0]
				message := err.Error()
				if api, ok := err.(*APIError); ok {
					message = api.Message
				}
				plan.Issues = append(plan.Issues, importIssue{Line: &line, Code: "invalid_rule", Message: message})
				continue
			}
			if err := plan.addLegacyChange(ctx, tx, group.lines, importRule{Gift: &group.rule}, d, false, overwrite, 0); err != nil {
				return nil, err
			}
		}
	}
	importSortIssues(plan.Issues)
	return plan, nil
}

func importDeref(value *int64) string {
	if value == nil {
		return ""
	}
	return fmt.Sprint(*value)
}
