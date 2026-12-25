package sales

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

func contractTrim(value any) string { return strings.TrimSpace(Str(value)) }
func contractCents(value int64) string {
	sign := ""
	digits := strconv.FormatInt(value, 10)
	if value < 0 {
		sign = "-"
		digits = digits[1:]
	}
	if len(digits) < 3 {
		digits = strings.Repeat("0", 3-len(digits)) + digits
	}
	return sign + digits[:len(digits)-2] + "." + digits[len(digits)-2:]
}
func contractYuan(value int64) json.Number {
	return json.Number(strings.TrimSuffix(contractCents(value), "0"))
}
func contractUnitCents(amount, quantity int64) int64 {
	if quantity <= 0 {
		return 0
	}
	if amount < 0 {
		return (amount - quantity/2) / quantity
	}
	return (amount + quantity/2) / quantity
}

// contractDiscountedUnit is the post-discount amount divided by the frozen
// purchase-main-unit quantity.  Keep six decimal places here: unlike a money
// value this is an intermediate formula input, and rounding it to cents can
// make the ERP's quantity*unit formula differ from the line total.
func contractDiscountedTotal(price, quantity, discount int64) (int64, bool) {
	if price < 0 || quantity <= 0 || discount < 0 {
		return 0, false
	}
	gross := new(big.Int).Mul(big.NewInt(price), big.NewInt(quantity))
	net := gross.Sub(gross, big.NewInt(discount))
	if net.Sign() < 0 || !net.IsInt64() {
		return 0, false
	}
	return net.Int64(), true
}

func contractDiscountedUnit(total, quantity int64) (string, bool) {
	if total < 0 || quantity <= 0 {
		return "", false
	}
	// Store the formula input as integer millionths of yuan.  Pick the nearest
	// representable value, then require the ERP's 2-decimal result (quantity ×
	// 4955) to round back to the exact line amount.  Never silently drift cents.
	numerator := new(big.Int).Mul(big.NewInt(total), big.NewInt(1_000_000))
	denominator := big.NewInt(quantity)
	micro := new(big.Int).Quo(new(big.Int).Add(numerator, new(big.Int).Div(denominator, big.NewInt(2))), denominator)
	target := big.NewInt(total)
	for _, delta := range []int64{0, -1, 1, -2, 2} {
		candidate := new(big.Int).Add(micro, big.NewInt(delta))
		if candidate.Sign() < 0 {
			continue
		}
		product := new(big.Int).Mul(candidate, denominator)
		product.Add(product, big.NewInt(500_000)).Quo(product, big.NewInt(1_000_000))
		if product.Cmp(target) == 0 {
			text := candidate.String()
			if len(text) <= 6 {
				text = strings.Repeat("0", 7-len(text)) + text
			}
			return text[:len(text)-6] + "." + text[len(text)-6:], true
		}
	}
	return "", false
}
func contractRebate(snapshot Object) int64 {
	if snapshot["rebate_cents"] != nil {
		return Int(snapshot["rebate_cents"])
	}
	return (Int(snapshot["total_cents"])*Int(snapshot["rebate_bps"]) + 5000) / 10000
}
func contractLineRebate(snapshot, line Object) any {
	if line["gift"] == true {
		return nil
	}
	if line["rebate_cents"] != nil {
		return Int(line["rebate_cents"])
	}
	id := strconv.FormatInt(Int(line["product_id"]), 10)
	quantity := Int(line["quantity"])
	if perUnit := Obj(snapshot["product_rebate_per_unit_cents"])[id]; perUnit != nil {
		return Int(perUnit) * quantity
	}
	if bps := Obj(snapshot["product_rebate_bps"])[id]; bps != nil {
		return (Int(line["price_cents"])*quantity - Int(line["discount_cents"])) * Int(bps) / 10000
	}
	return nil
}
func contractSplit(line Object) bool {
	return line["gift"] == true && line["line_origin"] == "rule_gift" && contractTrim(line["business_type"]) != ""
}
func (service *contractService) BusinessTypes() (normal, gift string) {
	if !service.Enabled() {
		return "正常", "赠送"
	}
	return cmp.Or(contractTrim(service.write["normal_business_type_value"]), "正常"), cmp.Or(contractTrim(service.write["gift_business_type_value"]), "赠送")
}
func (service *contractService) business(line Object) string {
	normal, gift := service.BusinessTypes()
	if value := contractTrim(line["business_type"]); value != "" && service.Enabled() {
		return value
	}
	if line["gift"] == true {
		return gift
	}
	return normal
}

func contractGiftIntro(prefix, policy, note string) string {
	note, policy = strings.TrimSpace(note), strings.TrimSpace(policy)
	switch {
	case note == prefix:
		note = ""
	case strings.HasPrefix(note, prefix+"；"):
		note = strings.TrimSpace(strings.TrimPrefix(note, prefix+"；"))
	case strings.HasPrefix(note, prefix+"｜"):
		rest := strings.TrimPrefix(note, prefix+"｜")
		if policy != "" && (rest == policy || strings.HasPrefix(rest, policy+"；")) {
			note = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(rest, policy), "；"))
		} else {
			first, tail, _ := strings.Cut(rest, "；")
			first, note = strings.TrimSpace(first), strings.TrimSpace(tail)
			if policy == "" {
				policy = first
			} else if first != policy {
				if note != "" {
					first += "；"
				}
				note = first + note
			}
		}
	}
	if policy != "" && policy != prefix {
		prefix += "｜" + policy
	}
	if note != "" {
		prefix += "；" + note
	}
	return prefix
}

func (service *contractService) detailValues(snapshot, line Object) Object {
	scaled, _ := contractScale(Obj(line["contract_unit"])["quantity"], 2)
	return service.contractDetailValues(snapshot, line, scaled)
}

func (service *contractService) contractDetailValues(snapshot, line Object, scaled int64) Object {
	detail := Object{"configured": false, "mapped": []string{}, "rebate_unit_cents": nil, "rebate_total_cents": nil, "freight_unit_cents": nil, "freight_total_cents": nil, "discounted_unit_price": nil, "discounted_total_cents": nil, "freight_pay_mode": nil, "logistics_company": nil}
	if service.fields["receipt_amount"] == nil {
		detail["receipt_amount_cents"] = nil
	}
	if !service.Enabled() {
		return detail
	}
	mapped := []string{}
	rebate, freight, quantity := Int(contractLineRebate(snapshot, line)), Int(line["freight_cents"]), Int(line["quantity"])
	for _, key := range []string{"business_type", "rebate_unit", "rebate_total", "freight_unit", "freight_total", "discounted_unit_price", "discounted_total", "receipt_amount", "auxiliary_unit", "auxiliary_quantity", "freight_pay_mode", "logistics_company"} {
		if service.fields[key] == nil {
			continue
		}
		output := key
		switch key {
		case "auxiliary_unit":
			if id := Int(line["contract_auxiliary_unit_id"]); id > 0 {
				detail[key] = id
			}
		case "auxiliary_quantity":
			detail[key] = line["contract_auxiliary_quantity"]
		case "business_type":
			detail[key] = service.business(line)
		case "freight_pay_mode", "logistics_company":
			source := key
			if key == "freight_pay_mode" {
				source = "freight_mode"
			}
			if text := contractTrim(snapshot[source]); text != "" {
				detail[key] = text
			}
		default:
			output += "_cents"
			switch key {
			case "rebate_unit":
				if price, valid := roundedContractUnitPrice(rebate, scaled); valid {
					detail[output] = price
				} else if line["contract_unit"] == nil && scaled == 0 {
					detail[output] = contractUnitCents(rebate, quantity)
				}
			case "rebate_total":
				detail[output] = rebate
			case "freight_unit":
				if freightTarget(line) {
					if price, valid := exactUnitPrice(freight, scaled); valid {
						detail[output] = price
					} else {
						detail["conversion_error"] = "采购主单位运费单价无法保留两位并还原行运费"
					}
				}
			case "freight_total":
				if freightTarget(line) {
					detail[output] = freight
				}
			case "discounted_unit_price":
				output = key
				// The formula quantity is the frozen purchase-main-unit quantity,
				// not the order-line quantity (which may use another unit).
				if unit, err := contractFrozenUnit(line); err == nil {
					if total, valid := contractDiscountedTotal(Int(unit["amount_cents"]), 1, Int(line["discount_cents"])); valid {
						if price, valid := contractDiscountedUnit(total, scaled); valid {
							detail[key] = price
						}
					}
				}
			case "discounted_total":
				if unit, err := contractFrozenUnit(line); err == nil {
					if total, valid := contractDiscountedTotal(Int(unit["amount_cents"]), 1, Int(line["discount_cents"])); valid {
						detail[output] = total
					}
				}
			case "receipt_amount":
				if line["gift"] == true {
					detail[output] = int64(0)
					break
				}
				if unit, err := contractFrozenUnit(line); err == nil {
					if total, valid := contractDiscountedTotal(Int(unit["amount_cents"]), 1, Int(line["discount_cents"])); valid {
						detail[output] = total - rebate
					}
				}
			}
		}
		mapped = append(mapped, output)
	}
	detail["mapped"] = mapped
	detail["configured"] = len(mapped) > 0 || service.fields["discount_policy"] != nil || slices.ContainsFunc(contractStrict, func(field contractField) bool { return service.fields[field.key] != nil })
	contractUnitPreview(detail, line, nil)
	return detail
}

func contractUnitPreview(detail, line, sent Object) {
	for _, key := range []string{"contract_unit_name", "contract_quantity", "contract_price_cents", "contract_amount_cents", "conversion_error"} {
		detail[key] = nil
	}
	if sent != nil {
		quantity, quantityOK := contractScale(sent["Num"], 2)
		price, priceOK := contractScale(sent["Price"], 2)
		if quantityOK && priceOK {
			detail["contract_unit_name"] = sent["productUnitName"]
			detail["contract_quantity"] = contractCents(quantity)
			detail["contract_price_cents"] = price
			if gross, ok := computeLineGrossCents(quantity, price); ok {
				detail["contract_amount_cents"] = gross
			} else {
				detail["conversion_error"] = "合同明细行金额溢出"
			}
			return
		}
	}
	unit, err := contractFrozenUnit(line)
	if err != nil {
		detail["conversion_error"] = err.Error()
		return
	}
	detail["contract_unit_name"], detail["contract_quantity"] = unit["unit_name"], unit["quantity"]
	detail["contract_price_cents"], detail["contract_amount_cents"] = unit["price_cents"], unit["amount_cents"]
	if mapped, ok := detail["mapped"].([]string); ok {
		detail["mapped"] = append(mapped, "contract_unit_name", "contract_quantity", "contract_price_cents", "contract_amount_cents")
	}
}
func (service *contractService) AttachDetail(snapshot Object) {
	for _, line := range Objects(snapshot["lines"]) {
		line["contract_detail"] = service.detailValues(snapshot, line)
	}
}
func (service *contractService) bridgeValues(snapshot, line Object, scaled int64) map[string]string {
	values := service.contractDetailValues(snapshot, line, scaled)
	fields := map[string]string{}
	for _, field := range contractAdvisory[1:] {
		name := Str(service.fields[field.key])
		if name == "" {
			continue
		}
		value := Str(values[field.key])
		if field.key == "discounted_unit_price" {
			value = Str(values[field.key])
		} else if cents := values[field.key+"_cents"]; cents != nil {
			value = contractCents(Int(cents))
		}
		if field.key == "discount_policy" {
			value = cmp.Or(contractTrim(line[field.key]), contractTrim(line["policy"]))
		}
		if value != "" {
			fields[name] = value
		}
	}
	return fields
}

func (service *contractService) Validate(ctx context.Context, snapshot Object, remark string) error {
	if snapshot["contract_remark"] != nil {
		remark = Str(snapshot["contract_remark"])
	}
	if len(utf16.Encode([]rune(remark))) > 200 {
		return Bad("智邦合同备注合计不可超过 200 字，请缩短开单备注或联系管理员")
	}
	if !service.Enabled() {
		return nil
	}
	lines := Objects(snapshot["lines"])
	if service.fields["discounted_unit_price"] != nil || service.fields["discounted_total"] != nil || service.fields["receipt_amount"] != nil {
		for index, line := range lines {
			unit, err := contractFrozenUnit(line)
			if err != nil {
				return err
			}
			quantity, quantityOK := contractScale(unit["quantity"], 2)
			if !quantityOK {
				return Bad(fmt.Sprintf("合同第 %d 行采购主单位数量无效，无法计算优惠后金额", index+1))
			}
			net, valid := contractDiscountedTotal(Int(unit["amount_cents"]), 1, Int(line["discount_cents"]))
			if !valid {
				return Bad(fmt.Sprintf("合同第 %d 行优惠后金额无效，无法写入 4955/4962", index+1))
			}
			if service.fields["discounted_unit_price"] != nil {
				if _, valid := contractDiscountedUnit(net, quantity); !valid {
					return Bad(fmt.Sprintf("合同第 %d 行优惠后单价超过 6 位精度，无法按分还原 4962，请调整数量或优惠", index+1))
				}
			}
		}
	}
	if slices.ContainsFunc(lines, contractSplit) {
		if service.fields["business_type"] != contractBusiness {
			return Bad("拆分搭赠订单需要在智邦合同明细中写入各自的业务类型，但明细业务类型未映射到 " + contractBusiness + "（4102）；请配置 detail_fields.business_type 后重试")
		}
		if service.fields["discount_policy"] != contractDiscount {
			return Bad("拆分搭赠订单需要在智邦合同明细中写入优惠政策，但明细优惠政策未映射到 " + contractDiscount + "（4089）；请配置 detail_fields.discount_policy 后重试")
		}
	}
	header := Obj(snapshot["header"])
	name, rate := Str(header["invoice_type"]), header["invoice_tax_rate"]
	if !contractValidName(name, 100) {
		return Bad("请选择本单票据类型")
	}
	if !contractRate(rate) {
		return Bad("请选择本单适用的增值税税率或征收率")
	}
	if Int(rate) == 1 {
		date := cmp.Or(Str(header["date"]), LocalTime().Format(time.DateOnly))
		if _, err := time.Parse(time.DateOnly, date); err != nil {
			return Bad("开单日期无效")
		}
		if date < "2026-01-01" || date > "2027-12-31" {
			return Bad("1% 征收率选项仅适用于 2026 至 2027 年符合政策条件的交易")
		}
	}
	if contractInvoice(service.write, name, rate) == "" {
		return Bad("本单票据类型和税率不在智邦配置中，请重新选择")
	}
	for _, field := range contractHeaders {
		if snapshot["after_add_shipping"] != nil && (field.key == "recipient" || field.key == "recipient_phone") {
			continue
		}
		if contractTrim(header[field.key]) != "" && service.headers[field.key] == nil {
			return Bad("智邦合同尚未映射" + field.label + "字段")
		}
	}
	if Int(snapshot["discount_cents"]) > 0 && service.write["detail_discount"] == nil {
		return Bad("智邦合同尚未映射明细优惠字段")
	}
	if contractTrim(snapshot["logistics_company"]) != "" && service.fields["logistics_company"] == nil {
		return Bad("智邦合同尚未映射物流公司明细字段")
	}
	if header["invoice_plan"] == "deferred" && service.write["deferred_invoice_mode"] == nil && service.write["deferred_invoice_status"] == nil {
		return Bad("智邦合同尚未配置延后开票对应值")
	}
	for _, line := range lines {
		for _, field := range contractStrict[2:5] {
			if contractTrim(line[field.key]) != "" && service.fields[field.key] == nil {
				return Bad("智邦合同尚未映射明细" + field.label + "字段")
			}
		}
		if Str(line["contract_auxiliary_quantity"]) != "" && ((service.fields["auxiliary_quantity"] == nil) != (service.fields["auxiliary_unit"] == nil)) {
			return Bad("智邦合同尚未映射辅助单位和辅助数量字段")
		}
		if Int(line["points"]) > 0 && service.fields["points"] == nil {
			return Bad("智邦合同尚未映射积分字段")
		}
	}
	return nil
}

func (service *contractService) validateBusiness(ctx context.Context, snapshot Object) error {
	var requested []string
	for _, line := range Objects(snapshot["lines"]) {
		if value := contractTrim(line["business_type"]); value != "" && value != line["business_type_verified"] {
			if !contractValidName(value, 50) {
				return Bad("业务类型「" + value + "」不合法，请重新选择")
			}
			requested = append(requested, value)
		}
	}
	if len(requested) == 0 {
		return nil
	}
	options := service.app.Catalog.BusinessTypes(ctx, false)
	normal, gift := service.BusinessTypes()
	for _, value := range requested {
		if options["degraded"] == true {
			if value != normal && value != gift {
				return Bad(fmt.Sprintf("当前无法校验业务类型选项，业务类型「%s」暂不可用，请稍后重试或选择%s/%s", value, normal, gift))
			}
		} else if !slices.ContainsFunc(Objects(options["options"]), func(option Object) bool { return option["value"] == value }) {
			return Bad("业务类型「" + value + "」不在智邦当前可选项内，请重新选择")
		}
	}
	return nil
}

func contractSummary(snapshot Object) Object {
	manual, rule := 0, 0
	for _, line := range Objects(snapshot["lines"]) {
		if line["gift"] == true {
			if line["rule_source"] == "manual" {
				manual++
			} else {
				rule++
			}
		}
	}
	parts := []string{}
	if manual > 0 {
		parts = append(parts, fmt.Sprintf("手工赠送 %d 行", manual))
	}
	if rule > 0 {
		parts = append(parts, fmt.Sprintf("搭赠 %d 行", rule))
	}
	summary := "无搭赠"
	if len(parts) > 0 {
		summary = strings.Join(parts, "，") + "，数量及政策见赠品明细"
	}
	return Object{"order_rebate_cents": contractRebate(snapshot), "gift_line_count": manual + rule, "gift_summary": summary}
}

func (service *contractService) payload(ctx context.Context, order Object) (Object, error) {
	snapshot := Obj(order["snapshot"])
	if Int(snapshot["freight_cents"]) != 0 && service.policy["freight_amount"] == nil {
		return nil, Bad("智邦合同尚未映射运费自定义字段")
	}
	if snapshot["freight_mode"] != nil && service.policy != nil && service.policy["freight_mode"] == nil {
		return nil, Bad("智邦合同尚未映射运费承担方式自定义字段")
	}
	if err := service.Validate(ctx, snapshot, ""); err != nil {
		return nil, err
	}
	header := Obj(snapshot["header"])
	number := Str(order["number"])
	title := number + " 销售合同"
	if strings.HasPrefix(number, "SO-") {
		title = "销售合同 " + number
	}
	remark := Str(order["remark"])
	if snapshot["contract_remark"] != nil {
		remark = Str(snapshot["contract_remark"])
	}
	payload := Object{"HTId": number, "Title": title, "CompanyName": snapshot["zhibang_name"], "DeliveryAddress": Str(snapshot["address"]), "Remark": remark}
	deferShipping := snapshotShippingSelected(snapshot) || snapshot["after_add_shipping"] != nil
	if deferShipping {
		delete(payload, "DeliveryAddress")
	}
	if method := snapshot["delivery_method"]; method != nil {
		payload["DeliveryWay"] = map[string]string{"delivery": "送货", "pickup": "自提"}[Str(method)]
	}
	if policy := service.policy; policy != nil {
		payload[Str(policy["rebate_amount"])] = contractYuan(contractRebate(snapshot))
		payload[Str(policy["gift_summary"])] = contractSummary(snapshot)["gift_summary"]
		if amount := Int(snapshot["freight_cents"]); amount > 0 {
			payload[Str(policy["freight_amount"])] = contractYuan(amount)
		}
		if snapshot["freight_mode"] != nil {
			payload[Str(policy["freight_mode"])] = snapshot["freight_mode"]
		}
	}
	invoice := Str(header["invoice_type"])
	prefix := "搭赠"
	enabled := service.Enabled()
	if enabled {
		write := service.write
		invoice = contractInvoice(write, invoice, header["invoice_tax_rate"])
		prefix = cmp.Or(contractTrim(write["gift_intro_prefix"]), prefix)
		date := Str(header["date"])
		if _, err := time.Parse(time.DateOnly, date); err != nil {
			approved, err := time.Parse(time.RFC3339, Str(order["approved_at"]))
			if err != nil {
				return nil, Conflict("开单日期无效")
			}
			date = approved.Format(time.DateOnly)
		}
		for _, field := range contractHeaders {
			if deferShipping && (field.key == "recipient" || field.key == "recipient_phone") {
				continue
			}
			if value := contractTrim(header[field.key]); value != "" {
				payload[Str(service.headers[field.key])] = value
			}
		}
		payload["SignDate"], payload["BeginDate"], payload["AutoCreateType"] = date, date, 0
		for key, name := range map[string]string{"sort_name": "SortName", "status_name": "StatusName", "currency": "Currency", "payment_status": "PaymentStatus", "payback_mode": "PaybackMode", "reconciliation_mode": "CKAccModel", "invoice_mode": "InvoiceMode", "invoice_status": "InvoiceStatus"} {
			if write[key] != nil {
				payload[name] = write[key]
			}
			if header["invoice_plan"] == "deferred" && write["deferred_"+key] != nil {
				payload[name] = write["deferred_"+key]
			}
		}
		if invoice == "不开票" {
			payload["InvoiceMode"] = 0
		}
	}
	items := []Object{}
	sumDiscount := new(big.Int)
	sumNet := new(big.Int)
	for _, line := range Objects(snapshot["lines"]) {
		qty := Int(line["quantity"])
		priceCents := Int(line["price_cents"])
		discCents := Int(line["discount_cents"])
		if qty <= 0 || priceCents < 0 || discCents < 0 {
			return nil, Conflict("订单明细数量、单价或优惠金额非法")
		}
		isGift := line["gift"] == true
		if isGift && (priceCents != 0 || discCents != 0) {
			return nil, Conflict("赠品行单价与优惠金额必须为零")
		}
		if normal, _ := service.BusinessTypes(); !isGift && priceCents == 0 && service.business(line) == normal {
			return nil, Conflict("正常销售行成交价需大于 0")
		}
		origGross := new(big.Int).Mul(big.NewInt(qty), big.NewInt(priceCents))
		if origGross.Sign() < 0 || !origGross.IsInt64() {
			return nil, Conflict("订单明细行毛额溢出")
		}
		grossVal := origGross.Int64()
		if discCents > grossVal {
			return nil, Conflict("订单明细行优惠金额超出毛额")
		}
		intro := contractTrim(line["note"])
		if line["gift"] == true {
			source := prefix
			if line["rule_source"] == "manual" {
				source = "手工赠送"
			}
			intro = contractGiftIntro(source, Str(line["policy"]), intro)
		}
		item := Object{"ProductName": line["name"], "ProductCode": line["code"], "productUnitName": line["unit"], "InvoiceTypeName": invoice, "Num": line["quantity"], "Price": contractYuan(Int(line["price_cents"])), "Discount": 1, "Concessions": contractYuan(Int(line["discount_cents"])), "Intro": intro}
		if enabled {
			unit, err := contractFrozenUnit(line)
			if err != nil {
				return nil, err
			}
			unitQty, okQty := parseExactFixed(unit["quantity"], 2)
			unitPrice := Int(unit["price_cents"])
			convGross, okGross := computeLineGrossCents(unitQty, unitPrice)
			if okQty != FieldStateValid || !okGross || convGross != grossVal || Int(unit["amount_cents"]) != grossVal {
				return nil, Conflict("采购主单位换算毛额与订单明细原毛额不一致")
			}
			item["productUnitName"], item["Num"], item["Price"] = unit["unit_name"], json.Number(Str(unit["quantity"])), contractYuan(Int(unit["price_cents"]))
		}
		sumDiscount.Add(sumDiscount, big.NewInt(discCents))
		sumNet.Add(sumNet, big.NewInt(grossVal-discCents))
		if line["model"] != nil {
			item["ProductType"] = line["model"]
		}
		if rate := header["invoice_tax_rate"]; rate != nil {
			item["TaxRate"], item["IsTax"] = rate, 1
		}
		if enabled {
			for _, field := range contractStrict {
				name := Str(service.fields[field.key])
				if name == "" {
					continue
				}
				value := contractTrim(line[field.key])
				if field.key == "auxiliary_unit" {
					if unitID := Int(line["contract_auxiliary_unit_id"]); unitID > 0 {
						value = strconv.FormatInt(unitID, 10)
					} else {
						continue
					}
				}
				if field.key == "auxiliary_quantity" {
					value = Str(line["contract_auxiliary_quantity"])
				}
				switch field.key {
				case "points":
					item[name] = Int(line[field.key])
				case "auxiliary_quantity":
					if value != "" {
						item[name] = json.Number(value)
					}
				case "auxiliary_unit":
					item[name] = json.Number(value)
				default:
					if value != "" {
						item[name] = value
					}
				}
			}
			if field := Str(service.fields["business_type"]); field != "" {
				item[field] = service.business(line)
			}
			for _, field := range contractAdvisory[1:] {
				delete(item, Str(service.fields[field.key]))
			}
		}
		items = append(items, item)
	}
	if !sumDiscount.IsInt64() || !sumNet.IsInt64() {
		return nil, Conflict("订单明细合计金额溢出")
	}
	if snapshot["discount_cents"] != nil && sumDiscount.Int64() != Int(snapshot["discount_cents"]) {
		return nil, Conflict("订单明细优惠合计与订单头优惠不一致")
	}
	if snapshot["total_cents"] != nil && sumNet.Int64() != Int(snapshot["total_cents"]) {
		return nil, Conflict("订单明细净额合计与订单应收总额不一致")
	}
	payload["contractList"] = items
	return payload, nil
}

func (service *contractService) detailStatus(snapshot, payload Object) []Object {
	result := []Object{}
	sent := Objects(payload["contractList"])
	for index, line := range Objects(snapshot["lines"]) {
		if index >= len(sent) {
			break
		}
		fields := []Object{}
		if service.Enabled() {
			scaled, _ := contractScale(sent[index]["Num"], 2)
			bridged := service.bridgeValues(snapshot, line, scaled)
			for _, field := range contractAdvisory {
				name := Str(service.fields[field.key])
				if name == "" {
					continue
				}
				status := "未写入"
				_, exists := sent[index][name]
				if bridged[name] != "" || exists {
					status = "已写入"
					if name == contractBusiness || field.key != "business_type" {
						status = "已提交·待补写"
						if service.warning != "" {
							status = "未补写"
						}
					}
				}
				entry := Object{"label": field.label, "field": name, "status": status}
				fields = append(fields, entry)
			}
		}
		origin := ""
		if line["gift"] == true {
			origin = "rule"
			if line["rule_source"] == "manual" {
				origin = "manual"
			}
		}
		entry := Object{"product": line["name"], "code": line["code"], "business_type": service.business(line), "quantity": line["quantity"], "price_cents": line["price_cents"], "amount_cents": Int(line["price_cents"]) * Int(line["quantity"]), "freight_cents": Int(line["freight_cents"]), "rebate_cents": contractLineRebate(snapshot, line), "gift": line["gift"] == true, "gift_origin": origin, "fields": fields}
		detail := service.detailValues(snapshot, line)
		for _, key := range []string{"discounted_total_cents", "receipt_amount_cents", "auxiliary_unit", "auxiliary_quantity"} {
			entry[key] = detail[key]
		}
		contractUnitPreview(entry, line, sent[index])
		result = append(result, entry)
	}
	return result
}
