package sales

import (
	"context"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"sort"
)

func (state *quoteState) mainGroup(ctx context.Context, product Object) (*purchaseMainGroup, error) {
	if state.mainGroups == nil {
		state.mainGroups = map[int64]*purchaseMainGroup{}
	}
	id := Int(product["id"])
	if group := state.mainGroups[id]; group != nil {
		return group, nil
	}
	group, err := state.app.purchaseMainGroup(ctx, product)
	if err != nil {
		return nil, err
	}
	state.mainGroups[id] = group
	return group, nil
}

func (state *quoteState) mainEvidence(ctx context.Context, product Object, unitID, quantity int64) (Object, *big.Rat, error) {
	group, err := state.mainGroup(ctx, product)
	if err != nil {
		return nil, nil, err
	}
	unit := contractUnit(product, unitID)
	if unit == "" || productUnit(product, unitID) == nil {
		return nil, nil, Bad("销售单位缺失、重名或无效，请核对商品档案")
	}
	amount, err := PurchaseMainQuantity(quantity, group.factors[unit], group.factors[group.target])
	if err != nil {
		return nil, nil, Bad(fmt.Sprintf("商品「%s」所选单位无法换算主单位，请核对数量组", Str(product["name"])))
	}
	return Object{"unit_id": group.targetID, "unit_name": group.target, "source_factor": group.factors[unit], "target_factor": group.factors[group.target], "numerator": amount.Num().String(), "denominator": amount.Denom().String()}, amount, nil
}

func policyMainAmount(line Object) *big.Rat {
	evidence := Obj(line["policy_quantity"])
	amount, ok := new(big.Rat).SetString(Str(evidence["numerator"]) + "/" + Str(evidence["denominator"]))
	if !ok || amount.Sign() <= 0 {
		return new(big.Rat)
	}
	return amount
}

func policyRound(amount *big.Rat) (int64, error) {
	if amount.Sign() < 0 || amount.Cmp(new(big.Rat).SetInt64(100000000000)) > 0 {
		return 0, Bad("政策金额超出上限")
	}
	rounded := new(big.Rat).Add(amount, big.NewRat(1, 2))
	return new(big.Int).Quo(rounded.Num(), rounded.Denom()).Int64(), nil
}

func policyAllocate(lines []Object, amounts []*big.Rat, field string) (int64, error) {
	total := new(big.Rat)
	type share struct {
		index     int
		remainder *big.Rat
	}
	shares := []share{}
	var allocated int64
	for index, amount := range amounts {
		if amount == nil {
			continue
		}
		total.Add(total, amount)
		if _, err := policyRound(total); err != nil {
			return 0, err
		}
		whole := new(big.Int).Quo(amount.Num(), amount.Denom()).Int64()
		lines[index][field] = whole
		allocated += whole
		shares = append(shares, share{index, new(big.Rat).Sub(amount, new(big.Rat).SetInt64(whole))})
	}
	rounded, err := policyRound(total)
	if err != nil {
		return 0, err
	}
	sort.SliceStable(shares, func(left, right int) bool { return shares[left].remainder.Cmp(shares[right].remainder) > 0 })
	for _, share := range shares[:rounded-allocated] {
		lines[share.index][field] = Int(lines[share.index][field]) + 1
	}
	return rounded, nil
}

func manualFreightMainUnitRate(line Object) (int64, error) {
	quantity := policyMainAmount(line)
	if quantity.Sign() <= 0 {
		return 0, Bad("手填运费无法按商品主单位换算，请重新试算")
	}
	amount := new(big.Int).Mul(big.NewInt(Int(line["freight_unit_cents"])), big.NewInt(Int(line["quantity"])))
	rate := new(big.Rat).Quo(new(big.Rat).SetInt(amount), quantity)
	if !rate.IsInt() || !rate.Num().IsInt64() || !policyCents(rate.Num().Int64()) {
		return 0, Bad("手填运费不能精确换算为商品主单位金额，请调整运费后重试")
	}
	return rate.Num().Int64(), nil
}

func (state *quoteState) allocateFreight() (int64, error) {
	groups := map[int64][]*big.Rat{}
	normalRates := map[int64]int64{}
	normalRateSet := map[int64]bool{}
	var manual int64
	for position, line := range state.lines {
		source := state.lineSource[position]
		businessType := Str(line["business_type"])
		if source < 0 || line["gift"] == true || (businessType != "" && businessType != state.normal) || !state.refs[source].Eligible {
			continue
		}
		rate := state.policies.Freight[freightUnit{Int(line["product_id"]), 0}]
		if line["freight_source"] == "manual" {
			mainLine := line
			if line["policy_quantity"] == nil {
				mainLine = Object{"freight_unit_cents": line["freight_unit_cents"], "quantity": line["quantity"], "policy_quantity": state.sales[source]["policy_quantity"]}
			}
			var err error
			rate, err = manualFreightMainUnitRate(mainLine)
			if err != nil {
				return 0, err
			}
		}
		productID := Int(line["product_id"])
		if normalRateSet[productID] && normalRates[productID] != rate {
			return 0, Bad(fmt.Sprintf("商品「%s」的多条正常销售行运费不同，请统一后再试算", Str(line["name"])))
		}
		normalRates[productID] = rate
		normalRateSet[productID] = true
	}

	for index, line := range state.lines {
		if line["freight_source"] == "manual" {
			manual += Int(line["freight_cents"])
			continue
		}
		if line["line_origin"] == "rule_gift" {
			sourceProductID := Int(line["source_product_id"])
			if rate, exists := normalRates[sourceProductID]; exists {
				line["freight_source"] = "inherited"
				line["freight_unit_cents"] = rate
				productID := Int(line["product_id"])
				if groups[productID] == nil {
					groups[productID] = make([]*big.Rat, len(state.lines))
				}
				groups[productID][index] = new(big.Rat).Mul(policyMainAmount(line), new(big.Rat).SetInt64(rate))
			}
			continue
		}
		id := Int(line["product_id"])
		if rate, exists := state.policies.Freight[freightUnit{id, 0}]; exists {
			line["freight_source"] = "rule"
			if groups[id] == nil {
				groups[id] = make([]*big.Rat, len(state.lines))
			}
			groups[id][index] = new(big.Rat).Mul(policyMainAmount(line), new(big.Rat).SetInt64(rate))
		}
	}
	for _, id := range slices.Sorted(maps.Keys(groups)) {
		amounts := groups[id]
		amount, err := policyAllocate(state.lines, amounts, "freight_cents")
		if err != nil {
			return 0, err
		}
		manual += amount
	}
	if manual > 100000000000 {
		return 0, Bad("订单运费超出上限")
	}
	return manual, nil
}
