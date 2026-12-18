package sales

import (
	"context"
	"fmt"
	"math/bits"
	"sort"
	"strings"
)

func allocateDiscount(lines []Object, discount, total int64) {
	if discount <= 0 || total <= 0 {
		return
	}
	type fraction struct {
		index     int
		remainder uint64
	}
	shares := []fraction{}
	left := discount
	for index, line := range lines {
		if line["gift"] == true {
			continue
		}
		upper, lower := bits.Mul64(uint64(discount), uint64(Int(line["price_cents"])*Int(line["quantity"])))
		quotient, remainder := bits.Div64(upper, lower, uint64(total))
		line["discount_cents"] = int64(quotient)
		left -= int64(quotient)
		shares = append(shares, fraction{index, remainder})
	}
	sort.SliceStable(shares, func(first, second int) bool { return shares[first].remainder > shares[second].remainder })
	for _, share := range shares[:left] {
		line := lines[share.index]
		line["discount_cents"] = Int(line["discount_cents"]) + 1
	}
}

func productUnit(product Object, id int64) Object {
	for _, unit := range Objects(product["units"]) {
		if Int(unit["unit_id"]) == id {
			return unit
		}
	}
	return nil
}

var schemeKeys = strings.Fields("scheme_title effect_from effect_to unit_name refreshed_at")

func applyScheme(line, scheme Object) {
	for _, key := range schemeKeys {
		if scheme[key] != nil {
			line[key] = scheme[key]
		} else {
			delete(line, key)
		}
	}
}
func newLine(product Object, quantity, unitID int64, gift bool, rates map[freightUnit]int64) Object {
	id := Int(product["id"])
	line := Object{"product_id": id, "code": product["code"], "name": product["name"], "unit": product["unit"], "quantity": quantity, "price_cents": Int(product["price_cents"]), "discount_cents": int64(0), "gift": gift, "policy": nil, "source_product_id": nil, "auxiliary_quantity": "", "warehouse": "", "storage_location": "", "outbound_method": "", "note": "", "points": int64(0), "freight_cents": int64(0), "freight_source": "none"}
	if unitID != 0 {
		line["unit_id"] = unitID
	}
	if unit := productUnit(product, unitID); unit != nil {
		line["unit"] = unit["name"]
	}
	for _, key := range strings.Fields("price_source price_note model stock auxiliary_unit") {
		if product[key] != nil {
			line[key] = product[key]
		}
	}
	applyScheme(line, Obj(product["scheme"]))
	if gift {
		line["price_cents"] = int64(0)
	}
	return line
}

type quoteState struct {
	app              *App
	user             Identity
	input            orderInput
	normal, gift     string
	products         map[int64]Object
	refs             []PolicyRef
	policies         Policies
	failed           map[int]Object
	usedKeys         map[string]bool
	legacyPriced     map[int64]bool
	lines            []Object
	sales            map[int]Object
	triggered        map[int64]bool
	lineSource       []int
	mainGroups       map[int64]*purchaseMainGroup
	conflictGiftKeys map[string]bool
	conflictProducts map[int64]bool
}

func (state *quoteState) problem(index int, code, message string) {
	state.failed[index] = Object{"index": index, "product_id": state.input.Items[index].ProductID, "code": code, "message": message}
}
func (state *quoteState) price(ctx context.Context, index int, declared bool) (Object, error) {
	item, ref := state.input.Items[index], state.refs[index]
	product := state.products[item.ProductID]
	line := newLine(product, item.Quantity, ref.UnitID, false, state.policies.Freight)
	if ref.UnitID != Int(product["unit_id"]) {
		unit := productUnit(product, ref.UnitID)
		if unit == nil {
			state.problem(index, "unit_unknown", "所选单位不在该商品的销售单位中")
			return nil, nil
		}
		other := false
		for _, candidate := range Objects(product["units"]) {
			if Int(candidate["unit_id"]) != ref.UnitID && Int(candidate["price_cents"]) > 0 {
				other = true
			}
		}
		var quote Object
		var err error
		note := "未命中客户专属价方案"
		if other {
			note += "；可改选其它销售单位"
		}
		if service, ok := state.app.Catalog.(interface {
			UnitPrice(context.Context, int64, int64, int64, bool) (Object, string, error)
		}); ok {
			quote, note, err = service.UnitPrice(ctx, state.input.CustomerID, item.ProductID, ref.UnitID, other)
		} else {
			quote, err = state.app.Catalog.UnitScheme(ctx, state.input.CustomerID, item.ProductID, ref.UnitID)
		}
		if err != nil {
			return nil, err
		}
		applyScheme(line, quote)
		if quote != nil {
			line["price_cents"] = Int(quote["price_cents"])
			line["price_source"] = "scheme"
			delete(line, "price_note")
		} else {
			if unit["price_cents"] == nil && !declared {
				state.problem(index, "unit_price_missing", "该单位暂无价格，请改选单位")
				return nil, nil
			}
			line["price_cents"] = Int(unit["price_cents"])
			line["price_source"] = "catalog"
			line["price_note"] = note
		}
	} else if product["price_missing"] == true && !declared {
		state.problem(index, "unit_price_missing", "该单位暂无价格，请改选单位")
		return nil, nil
	}
	if declared {
		line["price_cents"] = int64(0)
	}
	if Int(line["price_cents"]) < 0 {
		state.problem(index, "unit_price_invalid", "销售商品成交价不能为负数")
		return nil, nil
	}
	minimum, multiple := Int(product["minimum_quantity"]), max(Int(product["quantity_multiple"]), 1)
	if !item.Legacy && (item.Quantity < minimum || item.Quantity%multiple != 0) {
		state.problem(index, "quantity_rule", fmt.Sprintf("%s起订 %d %s，订购数量须为 %d 的倍数", product["name"], minimum, product["unit"], multiple))
		return nil, nil
	}
	if terms := state.input.Terms; !declared && terms != nil {
		var adjustment *manualPrice
		for _, price := range terms.Prices {
			if price.RowKey != nil && *price.RowKey == *item.RowKey {
				adjustment = &price
				break
			}
		}
		if adjustment == nil && !state.legacyPriced[item.ProductID] {
			state.legacyPriced[item.ProductID] = true
			for _, price := range terms.Prices {
				if price.RowKey == nil && price.ProductID == item.ProductID {
					adjustment = &price
					break
				}
			}
		}
		if adjustment != nil {
			line["catalog_price_cents"] = line["price_cents"]
			line["price_cents"] = adjustment.Cents
			line["price_source"] = "catalog"
			delete(line, "price_note")
			applyScheme(line, nil)
		}
	}
	return line, nil
}

func (state *quoteState) saleLine(ctx context.Context, index int) (Object, error) {
	item := state.input.Items[index]
	business := ""
	if state.user.Staff() {
		business = strings.TrimSpace(textOf(item.BusinessType))
	}
	declared := state.user.Staff() && (item.Legacy || business == state.gift)
	line, err := state.price(ctx, index, declared)
	if err != nil || line == nil {
		return nil, err
	}
	if Int(line["price_cents"]) == 0 && !declared && (business == "" || business == state.normal) {
		return nil, Bad("正常销售行成交价需大于 0")
	}
	line["row_key"] = *item.RowKey
	line["line_origin"] = "items"
	line["warehouse"] = item.Warehouse
	line["storage_location"] = item.Storage
	line["outbound_method"] = item.Outbound
	line["note"] = item.Note
	line["points"] = item.Points
	line["auxiliary_quantity"] = item.Auxiliary
	evidence, _, err := state.mainEvidence(ctx, state.products[item.ProductID], state.refs[index].UnitID, item.Quantity)
	if err != nil {
		state.problem(index, "main_unit_invalid", err.Error())
		return nil, nil
	}
	line["policy_quantity"] = evidence
	if declared {
		line["gift"] = true
		line["rule_source"] = "manual"
		line["discount_policy"] = "手工赠送"
		if business == "" || !item.Legacy {
			business = state.gift
		}
		if item.Legacy {
			line["legacy_gift"] = true
			line["policy"] = "手工搭赠"
			if item.Policy != nil {
				line["policy"] = *item.Policy
			}
			if item.SourceID != nil {
				line["source_product_id"] = *item.SourceID
			}
		}
	}
	if business != "" {
		line["business_type"] = business
		line["business_type_verified"] = business
	}
	if item.Freight != nil {
		rate, _ := freightCents(item.Freight)
		line["freight_unit_cents"] = rate
		line["freight_source"] = "manual"
		line["freight_cents"] = rate * item.Quantity
	}
	if item.FreightTotal != nil {
		total, _ := freightCents(item.FreightTotal)
		line["freight_source"] = "manual"
		line["freight_total_cents"] = total
		line["freight_cents"] = total
	}
	return line, nil
}

func (state *quoteState) giftKey(ruleID int64, source, segment string) string {
	base := []rune(fmt.Sprintf("gift-%d-%s", ruleID, source))
	for attempt := 0; ; attempt++ {
		suffix := segment
		if attempt > 0 {
			suffix += fmt.Sprintf("~%d", attempt)
		}
		key := string(base[:min(len(base), 100-len(suffix))]) + suffix
		if !state.usedKeys[key] {
			state.usedKeys[key] = true
			return key
		}
	}
}
func (state *quoteState) giftLines(index int) []Object {
	item := state.input.Items[index]
	result := []Object{}
	if !state.refs[index].Eligible {
		return result
	}
	for _, rule := range state.policies.Gifts[index] {
		uses := rule.Uses
		if uses <= 0 || rule.GiftQuantity > 100000/uses {
			state.problem(index, "gift_quantity", "搭赠数量超出上限")
			return nil
		}
		product := state.products[rule.GiftProductID]
		group := state.mainGroups[rule.GiftProductID]
		if group == nil {
			state.problem(index, "gift_unit_invalid", "赠品主单位不可用，请核对赠品商品数量组")
			return nil
		}
		unit := group.targetID
		segments := rule.Split
		if len(segments) == 0 {
			segments = []GiftSplit{{Quantity: rule.GiftQuantity}}
		}
		for position, segment := range segments {
			line := newLine(product, uses*segment.Quantity, unit, true, state.policies.Freight)
			line["policy_quantity"] = Object{"unit_id": unit, "unit_name": group.target, "source_factor": group.factors[group.target], "target_factor": group.factors[group.target], "numerator": fmt.Sprint(uses * segment.Quantity), "denominator": "1"}
			line["policy"] = rule.Label
			line["discount_policy"] = rule.Label
			line["source_product_id"] = item.ProductID
			line["rule_source"] = rule.Source
			line["line_origin"] = "rule_gift"
			suffix := ""
			if len(rule.Split) > 0 {
				suffix = fmt.Sprintf("-s%d", position)
				business := strings.TrimSpace(segment.BusinessType)
				line["business_type"] = business
				line["business_type_verified"] = business
			}
			line["row_key"] = state.giftKey(rule.RuleID, *item.RowKey, suffix)
			line["warehouse"] = item.Warehouse
			line["storage_location"] = item.Storage
			line["outbound_method"] = item.Outbound
			sources := []string{}
			conflict := false
			for source, ref := range state.refs {
				if ref.ProductID != item.ProductID || !ref.Eligible {
					continue
				}
				origin := state.input.Items[source]
				sources = append(sources, *origin.RowKey)
				if origin.Warehouse != item.Warehouse || origin.Storage != item.Storage || origin.Outbound != item.Outbound {
					conflict = true
				}
			}
			if conflict {
				line["warehouse"], line["storage_location"], line["outbound_method"] = "", "", ""
				if state.conflictGiftKeys == nil {
					state.conflictGiftKeys = map[string]bool{}
				}
				state.conflictGiftKeys[Str(line["row_key"])] = true
				if state.conflictProducts == nil {
					state.conflictProducts = map[int64]bool{}
				}
				state.conflictProducts[item.ProductID] = true
			}
			line["source_row_keys"] = sources
			line["requires_gift_assignment"] = conflict
			if conflict && state.input.Terms != nil {
				for _, detail := range state.input.Terms.GiftDetails {
					if detail.RowKey == line["row_key"] {
						if strings.TrimSpace(detail.Warehouse) != "" || strings.TrimSpace(detail.Storage) != "" || strings.TrimSpace(detail.Outbound) != "" {
							line["warehouse"], line["storage_location"], line["outbound_method"] = detail.Warehouse, detail.Storage, detail.Outbound
							line["requires_gift_assignment"] = false
						}
					}
				}
			}
			line["note"] = "搭赠"
			if label := strings.TrimSpace(rule.Label); label != "" && label != "搭赠" {
				line["note"] = "搭赠｜" + rule.Label
			}
			result = append(result, line)
		}
	}
	return result
}
