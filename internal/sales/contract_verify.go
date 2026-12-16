package sales

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

func contractText(value any) string {
	switch value.(type) {
	case string, json.Number, int, int64, float64:
		return fmt.Sprint(value)
	}
	return ""
}
func contractInteger(value any) (int64, bool) {
	number, err := strconv.ParseInt(contractText(value), 10, 64)
	return number, err == nil
}
func contractScale(value any, places int) (int64, bool) {
	text := contractText(value)
	whole, fraction, _ := strings.Cut(text, ".")
	fraction = strings.TrimRight(fraction, "0")
	if !contractDigits(whole) || len(fraction) > places || fraction != "" && !contractDigits(fraction) {
		return 0, false
	}
	number, err := strconv.ParseInt(whole+fraction+strings.Repeat("0", places-len(fraction)), 10, 64)
	return number, err == nil
}
func contractEqualAmount(left, right any) bool {
	actual, ok := contractScale(left, 2)
	expected, valid := contractScale(right, 2)
	return ok && valid && actual == expected
}
func contractEquivalent(actual, expected any) bool {
	switch expected.(type) {
	case int, int64, float64, json.Number:
		want, err := strconv.ParseFloat(contractText(expected), 64)
		got, parseErr := strconv.ParseFloat(strings.TrimSpace(contractText(actual)), 64)
		return err == nil && parseErr == nil && want == got
	}
	return reflect.DeepEqual(actual, expected)
}
func contractFirst(row Object, keys ...string) any {
	for _, key := range keys {
		if value, ok := row[key]; ok {
			return value
		}
	}
	return nil
}
func contractFirstText(row Object, keys ...string) (string, bool) {
	for _, key := range keys {
		if value, ok := row[key].(string); ok {
			return strings.TrimSpace(value), true
		}
	}
	return "", false
}

var contractAliases = map[string]string{"DeliveryAddress": "Intro4", "DeliveryWay": "Intro5", "Remark": "Intro2", "SeleManName": "CateName", "Points": "Jf", "Concessions": "concessions"}

func contractActual(row Object, key string) any {
	if alias, ok := contractAliases[key]; ok {
		return contractFirst(row, alias, key)
	}
	return row[key]
}
func contractBlank(value any) bool {
	text, ok := value.(string)
	return value == nil || ok && strings.TrimSpace(text) == ""
}
func contractAbsent(value any) bool {
	if _, text := value.(string); text {
		return contractBlank(value)
	}
	return value == nil || value == false || contractEquivalent(value, 0)
}

type contractBucket struct {
	code, unit, intro string
	quantity, price   int64
}
type contractSignature struct {
	contractBucket
	model, invoice string
}

func (service *contractService) signature(row Object, saved bool) (contractSignature, bool) {
	code, unit, model, quantity, price, invoice := "ProductCode", "productUnitName", "ProductType", "Num", "Price", "InvoiceTypeName"
	if saved {
		code, unit, model, quantity, price, invoice = "Order1", contractTrim(service.write["detail_unit"]), "Type1", "num1", Str(service.write["detail_price"]), "InvoiceType"
		if unit == "" || unit == "UnitName" {
			unit = "UnitName"
			if _, ok := row[unit].(string); !ok {
				unit = "Unit"
			}
		}
	}
	var result contractSignature
	var codeOK, qtyOK, priceOK, invoiceOK bool
	result.code, codeOK = contractFirstText(row, code)
	result.unit = contractTrim(row[unit])
	result.model, _ = contractFirstText(row, model, "ProductType")
	result.quantity, qtyOK = contractScale(row[quantity], 0)
	result.price, priceOK = contractScale(row[price], 2)
	result.invoice, invoiceOK = contractFirstText(row, invoice, "InvoiceTypeName")
	result.intro = contractTrim(row["Intro"])
	return result, codeOK && result.unit != "" && qtyOK && priceOK && invoiceOK
}
func (service *contractService) signatures(rows []Object, saved bool) map[contractSignature]int {
	counts := map[contractSignature]int{}
	for _, row := range rows {
		signature, ok := service.signature(row, saved)
		if !ok {
			return nil
		}
		counts[signature]++
	}
	return counts
}
func (service *contractService) discounts(rows []Object, saved bool) (map[contractBucket]int, bool) {
	key := "Concessions"
	if saved {
		key = Str(service.write["detail_discount"])
	}
	discounts := map[contractBucket]int{}
	nonzero := false
	for _, row := range rows {
		signature, _ := service.signature(row, saved)
		discount, ok := contractScale(contractActual(row, key), 2)
		if !ok {
			return nil, true
		}
		nonzero = nonzero || discount != 0
		code, _ := contractFirstText(row, "ProductCode", "Order1")
		quantity, valid := contractScale(row["Num"], 0)
		if !valid {
			quantity = signature.quantity
		}
		discounts[contractBucket{code: code, unit: signature.unit, quantity: quantity, price: discount}]++
	}
	return discounts, nonzero
}
func contractIsArray(value any) bool {
	switch value.(type) {
	case []any, []Object:
		return true
	}
	return false
}
func (service *contractService) verify(saved, sent Object, total int64) error {
	return service.verifyShipping(saved, sent, total, false)
}

func (service *contractService) verifyShipping(saved, sent Object, total int64, deferAddress bool) error {
	for _, key := range []string{"DeliveryAddress", "DeliveryWay", "Remark", "InvoiceMode"} {
		if deferAddress && key == "DeliveryAddress" {
			continue
		}
		expected, ok := sent[key]
		if !ok || expected == "" || key != "Remark" && contractBlank(expected) {
			continue
		}
		if !contractEquivalent(contractActual(saved, key), expected) {
			return Conflict("智邦合同地址、交付方式、备注或开票计划与开单内容不一致，暂不关联")
		}
	}
	amount, ok := contractScale(saved[Str(service.write["detail_total"])], 2)
	totalOK := ok && amount == total
	if extras, valid := contractScale(sent["Extras"], 2); valid {
		if actual, present := contractScale(contractFirst(saved, "Extras", "extras"), 2); present && actual != extras {
			return Conflict("智邦合同运杂费与订单运费不一致，暂不关联")
		}
		totalOK = totalOK || ok && amount == total+extras
	}
	mismatch := Conflict("智邦合同编号、客户、总额、返利搭赠或运费承担方式与订单不一致，暂不关联")
	_, customerExists := saved["CompanyName"]
	if !totalOK || contractTrim(saved["Htid"]) != contractTrim(sent["HTId"]) || customerExists && contractTrim(saved["CompanyName"]) != contractTrim(sent["CompanyName"]) {
		return mismatch
	}
	for _, key := range []string{"rebate_amount", "gift_summary", "freight_amount", "freight_mode"} {
		field := Str(service.policy[key])
		if field == "" {
			continue
		}
		if _, present := sent[field]; !present && strings.HasPrefix(key, "freight_") {
			continue
		}
		if strings.HasSuffix(key, "amount") {
			if !contractEqualAmount(saved[field], sent[field]) {
				return mismatch
			}
		} else {
			left, ok := contractFirstText(saved, field)
			right, valid := contractFirstText(sent, field)
			if !ok || !valid || left != right {
				return mismatch
			}
		}
	}
	expected, actual := Objects(sent["contractList"]), Objects(saved["contractlist"])
	signatures := service.signatures(expected, false)
	if !contractIsArray(sent["contractList"]) || !contractIsArray(saved["contractlist"]) || signatures == nil || !maps.Equal(signatures, service.signatures(actual, true)) {
		return Conflict("智邦合同商品、单位、数量、单价、票据类型或搭赠备注与订单不一致，暂不关联")
	}
	if len(expected) > 0 {
		if rate, ok := contractScale(expected[0]["TaxRate"], 2); ok {
			for _, row := range actual {
				tax, valid := contractScale(contractFirst(row, "taxRate", "TaxRate"), 2)
				flag := contractFirst(row, "isTax", "IsTax")
				number, _ := contractInteger(flag)
				_, lower := row["isTax"]
				_, upper := row["IsTax"]
				if !valid || tax != rate || (lower || upper) && flag != true && flag != "是" && flag != "含税" && number != 1 {
					return Conflict("智邦合同税率或含税标记与订单不一致，暂不关联")
				}
			}
		}
	}
	if service.write["detail_discount"] != nil {
		if discounts, check := service.discounts(expected, false); check {
			if discounts == nil {
				return Conflict("合同预览中的优惠明细无法核对")
			}
			savedDiscounts, _ := service.discounts(actual, true)
			if savedDiscounts == nil {
				return Conflict("智邦合同未返回优惠明细，暂不关联")
			}
			if !maps.Equal(discounts, savedDiscounts) {
				return Conflict("智邦合同整单优惠与开单内容不一致，暂不关联")
			}
		}
	}
	for _, field := range contractHeaders {
		if deferAddress && (field.key == "recipient" || field.key == "recipient_phone") {
			continue
		}
		key := Str(service.headers[field.key])
		if value, exists := sent[key]; exists && !contractEquivalent(contractActual(saved, key), value) {
			return Conflict("智邦合同业务字段与开单内容不一致，暂不关联")
		}
	}
	for _, field := range contractStrict {
		key := Str(service.fields[field.key])
		if key == "" {
			continue
		}
		remaining := slices.Clone(actual)
		for _, row := range expected {
			index := slices.IndexFunc(remaining, func(item Object) bool { return contractEquivalent(contractActual(item, key), row[key]) })
			if index < 0 {
				return Conflict("智邦合同辅助明细与开单内容不一致，暂不关联")
			}
			remaining[index] = remaining[len(remaining)-1]
			remaining = remaining[:len(remaining)-1]
		}
	}
	return nil
}

func contractNormalize(value any) string {
	if flag, ok := value.(bool); ok {
		return strconv.FormatBool(flag)
	}
	text := strings.TrimSpace(contractText(value))
	number, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return text
	}
	if math.IsInf(number, 0) || math.IsNaN(number) {
		return ""
	}
	if number == 0 {
		return "0"
	}
	return strings.TrimRight(strings.TrimRight(strconv.FormatFloat(number, 'f', 10, 64), "0"), ".")
}
func (service *contractService) native(row Object, saved bool) map[string]string {
	values := map[string]string{}
	for _, keys := range [][2]string{{"ProductName", "Title"}, {"ProductType", "Type1"}, {"InvoiceTypeName", "InvoiceType"}} {
		key := keys[0]
		if saved {
			key = keys[1]
		}
		if text, _ := contractFirstText(row, key, keys[0]); text != "" {
			values[keys[0]] = text
		}
	}
	discount, rate, tax := row["Concessions"], row["TaxRate"], row["IsTax"]
	if saved {
		key := Str(service.write["detail_discount"])
		if key == "" {
			key = "Concessions"
		}
		discount = contractActual(row, key)
		rate = contractFirst(row, "taxRate", "TaxRate")
		tax = contractFirst(row, "isTax", "IsTax")
	}
	for key, value := range (Object{"discount": discount, "rate": rate}) {
		if amount, ok := contractScale(value, 2); ok {
			values[key] = strconv.FormatInt(amount, 10)
		}
	}
	if tax != nil {
		values["tax"] = contractNormalize(tax)
	}
	for _, field := range contractStrict {
		key := Str(service.fields[field.key])
		if key == "" {
			continue
		}
		value := row[key]
		if saved && field.key == "points" {
			value = contractActual(row, key)
		}
		if field.key == "points" || field.key == "auxiliary_quantity" {
			if value != nil {
				values[field.key] = contractNormalize(value)
			}
		} else if text := contractTrim(value); text != "" {
			values[field.key] = text
		}
	}
	return values
}

type contractWriteRow struct {
	ID       int64             `json:"row_id"`
	Business string            `json:"business_type,omitempty"`
	Fields   map[string]string `json:"fields,omitempty"`
	index    int
	before   Object
}

func contractPairError(message string) error {
	return Conflict(message + "，请按原订单号在智邦核查合同明细后再重试")
}
func contractIndex(rows []Object, refreshed bool) (map[int64]Object, error) {
	index := map[int64]Object{}
	for _, row := range rows {
		id, ok := contractInteger(row["Id"])
		if !ok {
			id, _ = contractInteger(row["id"])
		}
		if id <= 0 {
			message := "智邦合同明细缺少有效行 ID"
			if refreshed {
				message += "，无法核对补写结果"
			}
			return nil, contractPairError(message)
		}
		if index[id] != nil {
			message := "智邦合同明细行 ID 重复"
			if refreshed {
				message = fmt.Sprintf("智邦合同明细行 ID %d 重复，无法核对补写结果", id)
			}
			return nil, contractPairError(message)
		}
		index[id] = row
	}
	return index, nil
}

func (service *contractService) pair(saved, sent, snapshot Object) ([]contractWriteRow, error) {
	if service.fields["business_type"] != contractBusiness {
		return nil, nil
	}
	lines, expected, actual := Objects(snapshot["lines"]), Objects(sent["contractList"]), Objects(saved["contractlist"])
	if len(expected) != len(lines) {
		return nil, contractPairError("已提交合同报文与订单快照行数不一致")
	}
	if len(expected) != len(actual) {
		return nil, contractPairError("智邦合同明细行数与订单不一致")
	}
	index, err := contractIndex(actual, false)
	if err != nil {
		return nil, err
	}
	sentGroups := map[contractBucket][]int{}
	savedGroups := map[contractBucket][]int64{}
	for position, row := range expected {
		signature, ok := service.signature(row, false)
		if !ok || signature.code == "" {
			return nil, contractPairError("已提交合同报文缺少商品编码或有效明细")
		}
		sentGroups[signature.contractBucket] = append(sentGroups[signature.contractBucket], position)
	}
	for id, row := range index {
		signature, ok := service.signature(row, true)
		if !ok {
			return nil, contractPairError("智邦合同明细与订单商品、单位、数量、单价或备注不一致")
		}
		savedGroups[signature.contractBucket] = append(savedGroups[signature.contractBucket], id)
	}
	result := make([]contractWriteRow, len(lines))
	for bucket, positions := range sentGroups {
		ids := savedGroups[bucket]
		if len(ids) != len(positions) {
			return nil, contractPairError("智邦合同明细行数与订单不一致")
		}
		slices.Sort(ids)
		if len(ids) == 1 {
			result[positions[0]] = service.planRow(snapshot, lines[positions[0]], positions[0], ids[0], index[ids[0]])
			continue
		}
		if err := service.pairClones(result, positions, ids, expected, index, snapshot); err != nil {
			return nil, err
		}
	}
	return result, nil
}
func (service *contractService) planRow(snapshot, line Object, position int, id int64, before Object) contractWriteRow {
	return contractWriteRow{ID: id, Business: service.business(line), Fields: service.bridgeValues(snapshot, line), index: position, before: before}
}

func (service *contractService) pairClones(result []contractWriteRow, positions []int, ids []int64, expected []Object, index map[int64]Object, snapshot Object) error {
	known := map[string]bool{}
	for _, key := range strings.Fields("ProductCode productUnitName Num Price Intro ProductName ProductType InvoiceTypeName Concessions TaxRate IsTax Discount") {
		known[key] = true
	}
	for _, field := range slices.Concat(contractStrict, contractAdvisory) {
		known[Str(service.fields[field.key])] = true
	}
	var baseline map[string]string
	native := map[int]map[string]string{}
	baseNative := map[int]map[string]string{}
	keys := map[string]bool{}
	baseKeys := map[string]bool{}
	for _, position := range positions {
		row := expected[position]
		other := map[string]string{}
		for key, value := range row {
			if !known[key] && !contractAbsent(value) {
				other[key] = contractNormalize(value)
			}
		}
		if baseline != nil && !maps.Equal(other, baseline) {
			return contractPairError("智邦合同明细同组行存在无法核对的原生字段差异")
		}
		baseline = other
		baseNative[position] = service.native(row, false)
		for key := range baseNative[position] {
			baseKeys[key] = true
		}
		native[position] = service.pairingNative(row, false)
		for key := range native[position] {
			keys[key] = true
		}
	}
	buildProjection := func(set map[string]bool, values map[int]map[string]string) (func(map[string]string) string, bool) {
		differs := []string{}
		missing := map[string]bool{}
		for key := range set {
			first, exists := values[positions[0]][key]
			different := false
			for _, position := range positions {
				value, present := values[position][key]
				different = different || value != first || exists != present
				missing[key] = missing[key] || !present
			}
			if different {
				differs = append(differs, key)
			}
		}
		slices.Sort(differs)
		return func(values map[string]string) string {
			var text strings.Builder
			for _, key := range differs {
				value, ok := values[key]
				if !ok && !missing[key] {
					return ""
				}
				fmt.Fprintf(&text, "%d:%s", len(value), value)
			}
			return text.String()
		}, len(differs) > 0
	}
	project, projectDiffers := buildProjection(keys, native)
	baseProject, _ := buildProjection(baseKeys, baseNative)
	groups := map[string][]int64{}
	blankGroup := []int64{}
	for _, id := range ids {
		key := project(service.pairingNative(index[id], true))
		if key == "" && projectDiffers && contractBlank(index[id][contractBusiness]) {
			blankGroup = append(blankGroup, id)
			continue
		}
		groups[key] = append(groups[key], id)
	}
	lines := Objects(snapshot["lines"])
	planned := map[string][]contractWriteRow{}
	keyCounts := map[string]int{}
	for _, position := range positions {
		keyCounts[project(native[position])]++
	}
	for _, position := range positions {
		key := project(native[position])
		matches, ok := groups[key]
		if (!ok || len(matches) == 0) && len(blankGroup) > 0 && projectDiffers {
			slices.Sort(blankGroup)
			matches = []int64{blankGroup[0]}
			blankGroup = blankGroup[1:]
			ok = true
		}
		if !ok {
			return contractPairError("智邦合同明细同组行原生字段不一致，无法唯一配对")
		}
		if len(matches) == 0 || len(matches) != 1 || keyCounts[key] != 1 {
			return contractPairError("智邦合同明细同组行重复签名无法唯一配对")
		}
		id := matches[0]
		delete(groups, key)
		row := service.planRow(snapshot, lines[position], position, id, index[id])
		result[position] = row
		planned[baseProject(baseNative[position])] = append(planned[baseProject(baseNative[position])], row)
	}
	for _, rows := range planned {
		fields := map[string]bool{}
		for _, row := range rows {
			for key := range row.Fields {
				fields[key] = true
			}
		}
		for _, key := range slices.Sorted(maps.Keys(fields)) {
			for _, row := range rows {
				if _, written := row.Fields[key]; !written && !contractBlank(row.before[key]) {
					return contractPairError(fmt.Sprintf("智邦合同明细行 %d 的「%s」列已有值而本次计划未写入，重放会残留旧值，请人工核查", row.ID, key))
				}
			}
		}
	}
	return nil
}
