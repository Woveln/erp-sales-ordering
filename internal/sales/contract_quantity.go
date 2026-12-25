package sales

import (
	"context"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/net/html"
)

func contractDigits(text string) bool {
	return text != "" && strings.IndexFunc(text, func(char rune) bool { return char < '0' || char > '9' }) < 0
}

type contractQuantityGroup struct {
	target  string
	factors map[string]string
}
type contractCell struct {
	text  string
	parts []string
	span  bool
}

func contractCells(row *html.Node) []contractCell {
	var cells []contractCell
	for node := range row.ChildNodes() {
		if node.Type != html.ElementNode || node.Data != "td" && node.Data != "th" {
			continue
		}
		cell := contractCell{}
		for _, attr := range node.Attr {
			if (attr.Key == "colspan" || attr.Key == "rowspan") && attr.Val != "1" {
				cell.span = true
			}
		}
		for child := range node.Descendants() {
			if child.Type == html.TextNode {
				cell.parts = append(cell.parts, child.Data)
			}
		}
		cell.text = strings.TrimSpace(strings.Join(cell.parts, ""))
		cells = append(cells, cell)
	}
	return cells
}

func (cell contractCell) ratio() (string, string) {
	for index, part := range cell.parts {
		part = strings.TrimLeftFunc(part, unicode.IsSpace)
		if part == "" {
			continue
		}
		boundary := len(part) - len(strings.TrimLeft(part, "0123456789."))
		return part[:boundary], strings.TrimSpace(part[boundary:] + strings.Join(cell.parts[index+1:], ""))
	}
	return "", ""
}

func contractParseGroup(page, base string) *contractQuantityGroup {
	base = strings.TrimSpace(base)
	if base == "" {
		return nil
	}
	doc, err := html.Parse(strings.NewReader(page))
	if err != nil {
		return nil
	}
	var result *contractQuantityGroup
	for table := range doc.Descendants() {
		if table.Type != html.ElementNode || table.Data != "table" {
			continue
		}
		var rows [][]contractCell
		for child := range table.ChildNodes() {
			if child.Type != html.ElementNode {
				continue
			}
			switch child.Data {
			case "tr":
				rows = append(rows, contractCells(child))
			case "tbody", "thead", "tfoot":
				for row := range child.ChildNodes() {
					if row.Type == html.ElementNode && row.Data == "tr" {
						rows = append(rows, contractCells(row))
					}
				}
			}
		}
		header := -1
		var cols map[string]int
		for index, row := range rows {
			positions := map[string]int{}
			for column, cell := range row {
				if _, ok := positions[cell.text]; ok {
					positions[cell.text] = -1
				} else {
					positions[cell.text] = column
				}
			}
			_, group := positions["单位分组"]
			_, unit := positions["单位"]
			_, ratio := positions["换算比例"]
			if !group || !unit || !ratio {
				continue
			}
			if header >= 0 || result != nil {
				return nil
			}
			for _, key := range []string{"单位分组", "单位", "换算比例", "采购主单位", "停用"} {
				if pos, ok := positions[key]; !ok || pos < 0 {
					return nil
				}
			}
			header, cols = index, positions
		}
		if header < 0 {
			continue
		}
		result = &contractQuantityGroup{factors: map[string]string{}}
		seen := map[string]bool{}
		for _, row := range rows[header+1:] {
			if len(row) <= cols["单位分组"] || row[cols["单位分组"]].text != "数量组" {
				if slices.ContainsFunc(row, func(cell contractCell) bool { return cell.text == "数量组" }) {
					return nil
				}
				continue
			}
			if len(row) != len(rows[header]) || slices.ContainsFunc(slices.Concat(row, rows[header]), func(cell contractCell) bool { return cell.span }) {
				return nil
			}
			name := row[cols["单位"]].text
			main, disabled := row[cols["采购主单位"]].text, row[cols["停用"]].text
			flags := []string{"", "否", "是"}
			if name == "" || seen[name] || !slices.Contains(flags, main) || !slices.Contains(flags, disabled) {
				return nil
			}
			seen[name] = true
			if disabled == "是" {
				continue
			}
			number, target := row[cols["换算比例"]].ratio()
			_, err := PurchaseMainQuantity(1, number, "1")
			if err != nil || name != base && target != base {
				return nil
			}
			result.factors[name] = number
			if main == "是" {
				if result.target != "" {
					return nil
				}
				result.target = name
			}
		}
		if result.factors[base] == "" || result.target == "" {
			return nil
		}
	}
	return result
}

func contractUnit(product Object, id int64) string {
	if product == nil || id <= 0 {
		return ""
	}
	counts := map[string]int{}
	ids := 0
	name := ""
	for _, unit := range Objects(product["units"]) {
		text := strings.TrimSpace(Str(unit["name"]))
		if text != "" {
			counts[text]++
		}
		if Int(unit["unit_id"]) == id {
			name = text
			ids++
		}
	}
	if name == "" || counts[name] != 1 || ids != 1 {
		return ""
	}
	return name
}

func (service *contractService) FillBase(ctx context.Context, products map[int64]Object, lines []Object) error {
	if !service.Enabled() {
		return nil
	}
	groups := map[int64]*purchaseMainGroup{}
	for _, line := range lines {
		id := Int(line["product_id"])
		product := products[id]
		problem := func(reason string) error {
			return Bad(fmt.Sprintf("商品「%s」(%d) 单位「%s」无法换算采购主单位：%s，请核对智邦商品数量组", Str(line["name"]), id, Str(line["unit"]), reason))
		}
		if product == nil {
			return problem("缺少商品资料")
		}
		unit := contractUnit(product, Int(line["unit_id"]))
		if unit == "" || unit != line["unit"] {
			return problem("开单单位缺失或不唯一")
		}
		group := groups[id]
		if group == nil {
			var err error
			group, err = service.app.purchaseMainGroup(ctx, product)
			if err != nil {
				return problem(err.Error())
			}
			groups[id] = group
		}
		if group.factors[unit] == "" {
			return problem("开单单位缺失、已停用或换算比例无效")
		}
		converted, err := contractMainUnit(line, group.target, group.factors[unit], group.factors[group.target])
		if err != nil {
			return problem(err.Error())
		}
		line["contract_unit"] = converted
	}
	for _, line := range lines {
		product := products[Int(line["product_id"])]
		line["contract_auxiliary_unit_id"], line["contract_auxiliary_unit"], line["contract_auxiliary_quantity"] = nil, "", ""
		if product == nil {
			continue
		}
		group := groups[Int(line["product_id"])]
		auxiliaryName := strings.TrimSpace(Str(product["auxiliary_unit"]))
		if auxiliaryName != "" && group.target == auxiliaryName {
			continue
		}
		selectedName := contractUnit(product, Int(line["unit_id"]))
		var candidates []Object
		for _, candidate := range Objects(product["units"]) {
			name := strings.TrimSpace(Str(candidate["name"]))
			id := Int(candidate["unit_id"])
			if name == "" || id <= 0 {
				continue
			}
			if auxiliaryName != "" && name != auxiliaryName {
				continue
			}
			if id == group.targetID || name == group.target {
				continue
			}
			candidates = append(candidates, candidate)
		}
		if auxiliaryName != "" && len(candidates) != 1 {
			return Bad(fmt.Sprintf("商品「%s」档案辅助单位未能唯一匹配单位 ID", Str(line["name"])))
		}
		if auxiliaryName == "" && len(candidates) > 1 {
			return Bad(fmt.Sprintf("商品「%s」未映射辅助单位且销售单位候选不唯一", Str(line["name"])))
		}
		if len(candidates) == 0 {
			continue
		}
		auxiliaryID := Int(candidates[0]["unit_id"])
		auxiliaryName = strings.TrimSpace(Str(candidates[0]["name"]))
		if selectedName == "" || group.factors[selectedName] == "" || group.factors[auxiliaryName] == "" {
			return Bad(fmt.Sprintf("商品「%s」辅助单位换算缺少销售单位证据", Str(line["name"])))
		}
		quantity, err := PurchaseMainQuantity(Int(line["quantity"]), group.factors[selectedName], group.factors[auxiliaryName])
		if err != nil || quantity.Sign() <= 0 || quantity.Cmp(big.NewRat(100000, 1)) > 0 {
			return Bad(fmt.Sprintf("商品「%s」辅助单位数量超出范围或换算比例无效", Str(line["name"])))
		}
		quantityText := quantity.FloatString(6)
		if scaled, state := parseExactFixed(quantityText, 6); state != FieldStateValid || scaled <= 0 {
			return Bad(fmt.Sprintf("商品「%s」辅助单位数量超出六位精度范围", Str(line["name"])))
		}
		line["contract_auxiliary_unit_id"], line["contract_auxiliary_unit"], line["contract_auxiliary_quantity"] = auxiliaryID, auxiliaryName, quantityText
	}
	return nil
}

func contractMainUnit(line Object, unit, source, target string) (Object, error) {
	quantity, err := PurchaseMainQuantity(Int(line["quantity"]), source, target)
	if err != nil || strings.TrimSpace(unit) == "" {
		return nil, Bad("缺少采购主单位换算证据")
	}
	rounded := quantity.FloatString(2)
	scaled, ok := contractScale(rounded, 2)
	if !ok || scaled <= 0 {
		return nil, Bad("采购主单位数量舍入为零或超出范围")
	}
	amount := new(big.Int).Mul(big.NewInt(Int(line["quantity"])), big.NewInt(Int(line["price_cents"])))
	if amount.Sign() < 0 || !amount.IsInt64() {
		return nil, Bad("商品金额无效或超出范围")
	}
	unitPrice, valid := exactUnitPrice(amount.Int64(), scaled)
	if !valid {
		return nil, Bad("采购主单位数量和单价保留两位后金额不一致")
	}
	return Object{"unit_name": unit, "source_factor": source, "target_factor": target, "quantity": rounded, "price_cents": unitPrice, "amount_cents": amount.Int64()}, nil
}

func roundedContractUnitPrice(total, scaled int64) (int64, bool) {
	if total < 0 || scaled <= 0 {
		return 0, false
	}
	amount := big.NewInt(total)
	price := new(big.Rat).SetFrac(new(big.Int).Mul(amount, big.NewInt(100)), big.NewInt(scaled))
	priceInt := new(big.Int)
	remain := new(big.Int)
	priceInt.QuoRem(price.Num(), price.Denom(), remain)
	if new(big.Int).Mul(remain, big.NewInt(2)).Cmp(price.Denom()) >= 0 {
		priceInt.Add(priceInt, big.NewInt(1))
	}
	if !priceInt.IsInt64() {
		return 0, false
	}
	return priceInt.Int64(), true
}

func exactUnitPrice(total, scaled int64) (int64, bool) {
	price, valid := roundedContractUnitPrice(total, scaled)
	if !valid {
		return 0, false
	}
	actual := new(big.Int).Mul(big.NewInt(price), big.NewInt(scaled))
	actual.Add(actual, big.NewInt(50)).Quo(actual, big.NewInt(100))
	if actual.Cmp(big.NewInt(total)) != 0 || total > 0 && price <= 0 {
		return 0, false
	}
	return price, true
}

func contractFrozenUnit(line Object) (Object, error) {
	frozen := Obj(line["contract_unit"])
	unit, err := contractMainUnit(line, Str(frozen["unit_name"]), Str(frozen["source_factor"]), Str(frozen["target_factor"]))
	if err != nil {
		return nil, Conflict("商品「" + Str(line["name"]) + "」缺少有效采购主单位换算证据，请核对原订单：" + err.Error())
	}
	if jsonText(unit) != jsonText(frozen) {
		return nil, Conflict("采购主单位换算快照与销售数量或金额不一致，请重新试算")
	}
	return unit, nil
}
