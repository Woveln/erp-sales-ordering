package sales

import (
	"context"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/net/html"
)

func contractDigits(text string) bool {
	return text != "" && strings.IndexFunc(text, func(char rune) bool { return char < '0' || char > '9' }) < 0
}
func contractDecimal(text string) (*big.Int, int) {
	whole, fraction, dot := strings.Cut(text, ".")
	if !contractDigits(whole) || dot && !contractDigits(fraction) {
		return nil, 0
	}
	fraction = strings.TrimRight(fraction, "0")
	digits := strings.TrimLeft(whole+fraction, "0")
	if len(digits) > 39 || digits == "" {
		return nil, 0
	}
	coefficient, ok := new(big.Int).SetString(digits, 10)
	if !ok || coefficient.BitLen() > 128 {
		return nil, 0
	}
	return coefficient, len(fraction)
}

func contractConvert(quantity int64, source, target string) (string, string) {
	numerator, from := contractDecimal(strings.TrimSpace(source))
	denominator, to := contractDecimal(strings.TrimSpace(target))
	if quantity <= 0 || numerator == nil || denominator == nil {
		return "", "换算比例或数量无效"
	}
	numerator.Mul(numerator, big.NewInt(quantity))
	if to-from > 38 || from-to > 38 {
		return "", "换算比例或数量超出范围"
	}
	for ; from < to; from++ {
		numerator.Mul(numerator, big.NewInt(10))
	}
	for ; to < from; to++ {
		denominator.Mul(denominator, big.NewInt(10))
	}
	if numerator.BitLen() > 128 || denominator.BitLen() > 128 {
		return "", "换算比例或数量超出范围"
	}
	gcd := new(big.Int).GCD(nil, nil, numerator, denominator)
	numerator.Quo(numerator, gcd)
	denominator.Quo(denominator, gcd)
	scale, twos, fives := 0, 0, 0
	for new(big.Int).Mod(denominator, big.NewInt(2)).Sign() == 0 {
		denominator.Quo(denominator, big.NewInt(2))
		twos++
	}
	for new(big.Int).Mod(denominator, big.NewInt(5)).Sign() == 0 {
		denominator.Quo(denominator, big.NewInt(5))
		fives++
	}
	if denominator.Cmp(big.NewInt(1)) != 0 {
		return "", "换算结果不是有限小数，无法无损写入 4637"
	}
	if twos > fives {
		scale = twos
		numerator.Mul(numerator, new(big.Int).Exp(big.NewInt(5), big.NewInt(int64(twos-fives)), nil))
	} else {
		scale = fives
		numerator.Mul(numerator, new(big.Int).Exp(big.NewInt(2), big.NewInt(int64(fives-twos)), nil))
	}
	if numerator.BitLen() > 128 {
		return "", "换算比例或数量超出范围"
	}
	text := numerator.String()
	if scale > 0 {
		if len(text) <= scale {
			text = "0." + strings.Repeat("0", scale-len(text)) + text
		} else {
			text = text[:len(text)-scale] + "." + text[len(text)-scale:]
		}
		text = strings.TrimRight(strings.TrimRight(text, "0"), ".")
	}
	if text == "" {
		text = "0"
	}
	return text, ""
}

func contractReadback(value any) string {
	text := strings.TrimSpace(contractText(value))
	var exponent int64
	if at := strings.IndexAny(text, "eE"); at >= 0 {
		var err error
		exponent, err = strconv.ParseInt(text[at+1:], 10, 64)
		if err != nil {
			return ""
		}
		text = text[:at]
	}
	coefficient, scale := contractDecimal(text)
	if coefficient == nil || exponent < math.MinInt64+int64(scale) {
		return ""
	}
	exponent -= int64(scale)
	digits := coefficient.String()
	short := strings.TrimRight(digits, "0")
	zeros := int64(len(digits) - len(short))
	if exponent > math.MaxInt64-zeros {
		return ""
	}
	return fmt.Sprintf("%se%d", short, exponent+zeros)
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
			factor, problem := contractConvert(1, number, "1")
			if problem != "" || name == base && (target != "" || factor != "1") || name != base && target != base {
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
		if result.factors[base] == "" {
			return nil
		}
		if result.target == "" {
			if len(seen) != 1 {
				return nil
			}
			result.target = base
		}
	}
	return result
}

func contractUnit(product Object, id int64) string {
	if id <= 0 {
		return ""
	}
	counts := map[string]int{}
	name := ""
	for _, unit := range Objects(product["units"]) {
		text := Str(unit["name"])
		counts[text]++
		if Int(unit["unit_id"]) == id {
			name = text
		}
	}
	if counts[name] != 1 {
		return ""
	}
	return name
}

func (service *contractService) FillBase(ctx context.Context, products map[int64]Object, lines []Object) error {
	if !service.Enabled() || service.fields["base_quantity"] == nil {
		return nil
	}
	groups := map[int64]*contractQuantityGroup{}
	for _, line := range lines {
		id := Int(line["product_id"])
		product := products[id]
		problem := func(reason string) error {
			return Bad(fmt.Sprintf("商品「%s」(%d) 单位「%s」无法计算常用单位数量：%s，请核对智邦商品数量组", Str(line["name"]), id, Str(line["unit"]), reason))
		}
		if product == nil {
			return problem("缺少商品资料")
		}
		base := contractUnit(product, Int(product["unit_id"]))
		if base == "" {
			return problem("基本单位缺失或不唯一")
		}
		unit := contractUnit(product, Int(line["unit_id"]))
		if unit == "" || unit != line["unit"] {
			return problem("开单单位缺失或不唯一")
		}
		group := groups[id]
		if group == nil {
			path := "/v1/raw?path=%2FSYSA%2Fproduct%2Fcontent.asp%3Ford%3D" + strconv.FormatInt(id, 10)
			doc, err := service.app.Catalog.Bridge(ctx, "GET", path, "", nil)
			if err != nil {
				return problem(err.Error())
			}
			group = contractParseGroup(Str(doc["raw"]), base)
			if group == nil {
				return problem("数量组缺失、重复、含停用单位，或采购主单位/基本单位倍率不唯一")
			}
			groups[id] = group
		}
		if group.factors[unit] == "" {
			return problem("开单单位缺失、已停用或换算比例无效")
		}
		quantity, reason := contractConvert(Int(line["quantity"]), group.factors[unit], group.factors[group.target])
		if reason != "" {
			return problem(reason)
		}
		line["base_quantity"], line["base_unit_name"], line["purchase_main_quantity"] = quantity, group.target, true
	}
	return nil
}

func (service *contractService) quantityWarning(snapshot Object) (string, error) {
	enabled := service.fields["base_quantity"] != nil
	lines := Objects(snapshot["lines"])
	if !slices.ContainsFunc(lines, func(line Object) bool { return line["base_quantity"] != nil || line["purchase_main_quantity"] == true }) {
		if enabled {
			return contractBaseWarning, nil
		}
		return "", nil
	}
	if !enabled {
		return "", Conflict("订单已留存常用单位数量，请恢复合同明细 4637 映射后重试")
	}
	for _, line := range lines {
		if line["purchase_main_quantity"] == true && contractTrim(line["base_unit_name"]) == "" {
			return "", Conflict("订单缺少采购主单位名称，请核对原单")
		}
		quantity := Str(line["base_quantity"])
		if value, problem := contractConvert(1, quantity, "1"); problem != "" || value != quantity {
			return "", Conflict("订单常用单位数量快照不完整或无效，请核查原订单")
		}
	}
	return "", nil
}
