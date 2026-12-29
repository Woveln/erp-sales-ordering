package sales

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

func optionContains(options Object, value string) bool {
	for _, option := range Objects(options["options"]) {
		if option["value"] == value {
			return true
		}
	}
	return false
}
func (state *quoteState) checkBusinesses(ctx context.Context, history map[string]bool) error {
	if !state.user.Staff() {
		return nil
	}
	var options Object
	for _, item := range state.input.Items {
		value := strings.TrimSpace(textOf(item.BusinessType))
		if value == "" {
			continue
		}
		if !validText(value, 50) {
			return Bad(fmt.Sprintf("业务类型「%s」不合法，请重新选择", value))
		}
		if history[value] {
			continue
		}
		if options == nil {
			options = state.app.Catalog.BusinessTypes(ctx, false)
		}
		if options["degraded"] == true {
			if value != state.normal && value != state.gift {
				return Bad(fmt.Sprintf("当前无法校验业务类型选项，业务类型「%s」暂不可用，请稍后重试或选择%s/%s", value, state.normal, state.gift))
			}
		} else if !optionContains(options, value) {
			return Bad(fmt.Sprintf("业务类型「%s」不在智邦当前可选项内，请重新选择", value))
		}
	}
	return nil
}
func (state *quoteState) checkSplits(ctx context.Context) error {
	values := []string{}
	rules := map[string]string{}
	for _, group := range state.policies.Gifts {
		for _, rule := range group {
			for _, part := range rule.Split {
				value := strings.TrimSpace(part.BusinessType)
				if value == "" {
					continue
				}
				if _, exists := rules[value]; !exists {
					rules[value] = fmt.Sprintf("规则 %d「%s」", rule.RuleID, rule.Label)
					values = append(values, value)
				}
			}
		}
	}
	if len(values) == 0 {
		return nil
	}
	options := state.app.Catalog.BusinessTypes(ctx, false)
	if options["degraded"] == true || len(Objects(options["options"])) == 0 {
		if !state.user.Staff() {
			return Bad("当前赠品规则暂不可用，请联系管理员或业务员处理")
		}
		return Bad(fmt.Sprintf("拆分搭赠%s的业务类型当前无法校验，选项服务暂不可用，请稍后重试或请管理员修正规则并停用拆分", rules[slices.Min(values)]))
	}
	for _, value := range values {
		if !optionContains(options, value) {
			if !state.user.Staff() {
				return Bad("当前赠品规则暂不可用，请联系管理员或业务员处理")
			}
			return Bad(fmt.Sprintf("拆分搭赠%s的业务类型「%s」不在智邦当前可选项内，请管理员修正规则或停用该规则后重试", rules[value], value))
		}
	}
	return nil
}

func (state *quoteState) load(ctx context.Context, customer Object, fresh bool) error {
	load := func(ids []int64) error {
		products, err := state.app.Catalog.Products(ctx, state.input.CustomerID, ids, fresh)
		if err != nil {
			return err
		}
		for _, product := range products {
			state.products[Int(product["id"])] = product
		}
		return nil
	}
	ids := []int64{}
	for _, item := range state.input.Items {
		ids = append(ids, item.ProductID)
		state.usedKeys[*item.RowKey] = true
	}
	if err := load(ids); err != nil {
		return err
	}
	for index, item := range state.input.Items {
		if state.products[item.ProductID] == nil {
			state.refs = append(state.refs, PolicyRef{ProductID: item.ProductID})
			continue
		}
		unitID := Int(state.products[item.ProductID]["unit_id"])
		if item.UnitID != nil && *item.UnitID > 0 {
			unitID = *item.UnitID
		}
		business := strings.TrimSpace(textOf(item.BusinessType))
		eligible := !state.user.Staff() || (!item.Legacy && (business == "" || business == state.normal) && business != state.gift)
		_, quantity, quantityErr := state.mainEvidence(ctx, state.products[item.ProductID], unitID, item.Quantity)
		if quantityErr != nil {
			var api *APIError
			if !errors.As(quantityErr, &api) || api.Status >= 500 {
				return quantityErr
			}
			state.problem(index, "main_unit_invalid", api.Message)
			eligible = false
		}
		state.refs = append(state.refs, PolicyRef{ProductID: item.ProductID, UnitID: unitID, Quantity: item.Quantity, Eligible: eligible, MainQuantity: quantity})
	}
	tx, err := state.app.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	state.policies, err = state.app.Policy.Resolve(ctx, tx, state.input.CustomerID, Str(customer["category"]), state.refs, LocalTime().Format(time.DateOnly))
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if err = state.checkSplits(ctx); err != nil {
		return err
	}
	missing := map[int64]bool{}
	for index, item := range state.input.Items {
		if code, message := item.problem(); code != "" {
			state.problem(index, code, message)
			continue
		}
		if state.products[item.ProductID] == nil {
			missing[item.ProductID] = true
		}
		for _, rule := range state.policies.Gifts[index] {
			if state.products[rule.GiftProductID] == nil {
				missing[rule.GiftProductID] = true
			}
		}
	}
	if len(missing) > 0 {
		if err = load(slices.Sorted(maps.Keys(missing))); err != nil {
			return err
		}
	}
	for index, rules := range state.policies.Gifts {
		if state.failed[index] != nil {
			continue
		}
		for _, rule := range rules {
			if state.products[rule.GiftProductID] == nil {
				continue
			}
			if _, err := state.mainGroup(ctx, state.products[rule.GiftProductID]); err != nil {
				var api *APIError
				if errors.As(err, &api) && api.Status < 500 {
					state.problem(index, "gift_unit_invalid", api.Message)
					break
				}
				return err
			}
		}
	}
	for index, item := range state.input.Items {
		if state.failed[index] != nil {
			continue
		}
		if state.products[item.ProductID] == nil {
			if item.Legacy {
				return Bad(fmt.Sprintf("手工搭赠的商品（ID %d）在智邦档案中已不存在，请移除后重试", item.ProductID))
			}
			state.problem(index, "product_missing", "该商品在智邦档案中已下架或不可见，请移除或重新选择")
			continue
		}
		for _, rule := range state.policies.Gifts[index] {
			if state.products[rule.GiftProductID] == nil {
				state.problem(index, "gift_product_missing", fmt.Sprintf("搭赠规则指定的赠品（ID %d）在智邦档案中已不存在，请调整搭赠规则或移除此行", rule.GiftProductID))
				break
			}
		}
	}
	return nil
}

func (state *quoteState) assemble(ctx context.Context, snapshot Object) error {
	var total, freight int64
	for index, item := range state.input.Items {
		if state.failed[index] != nil {
			continue
		}
		line, err := state.saleLine(ctx, index)
		if err != nil {
			return err
		}
		if line == nil {
			continue
		}
		gifts := state.giftLines(index)
		if state.failed[index] != nil {
			continue
		}
		total += Int(line["price_cents"]) * item.Quantity
		state.sales[index] = line
		state.lines = append(state.lines, line)
		state.lineSource = append(state.lineSource, index)
		for _, gift := range gifts {
			state.lines = append(state.lines, gift)
			state.lineSource = append(state.lineSource, -1)
			if gift["rule_source"] == "customer_product" && state.policies.Remarks[item.ProductID] != "" {
				state.triggered[item.ProductID] = true
			}
		}
	}
	if len(state.lines) > 200 {
		return Bad("销售和搭赠明细合计不可超过 200 行")
	}
	var freightErr error
	freight, freightErr = state.allocateFreight()
	if freightErr != nil {
		return freightErr
	}
	if total > 100000000000 {
		return Bad("订单金额超出上限")
	}
	if freight > 100000000000 {
		return Bad("订单运费超出上限")
	}
	discount := state.input.Header.DiscountValue
	if state.input.Header.DiscountMode == "rate" {
		discount = (total*discount + 5000) / 10000
	}
	if len(state.failed) == 0 && discount > total {
		return Bad("整单优惠不可超过商品金额")
	}
	discount = min(discount, total)
	allocateDiscount(state.lines, discount, total)
	if err := state.rebates(snapshot); err != nil {
		return err
	}
	if len(state.failed) > 0 {
		problems := []Object{}
		for _, index := range slices.Sorted(maps.Keys(state.failed)) {
			problems = append(problems, state.failed[index])
		}
		snapshot["line_errors"] = problems
	}
	if err := state.app.Contract.FillBase(ctx, state.products, state.lines); err != nil {
		return err
	}
	snapshot["lines"] = state.lines
	snapshot["total_cents"] = total - discount
	snapshot["discount_cents"] = discount
	snapshot["freight_cents"] = freight
	if len(state.triggered) > 0 {
		parts := []string{}
		if state.input.Remark != "" {
			parts = append(parts, state.input.Remark)
		}
		for _, item := range state.input.Items {
			if state.triggered[item.ProductID] {
				parts = append(parts, state.policies.Remarks[item.ProductID])
				delete(state.triggered, item.ProductID)
			}
		}
		snapshot["contract_remark"] = strings.Join(parts, "\n")
	}
	return nil
}

func (state *quoteState) rebates(snapshot Object) error {
	byType := map[int64]int64{1: 0}
	triggers := map[[2]int64]*big.Rat{}
	amounts := map[int64][]*big.Rat{}
	normalRates := map[string]int64{}
	normalAmounts := map[string]int64{}
	for position, sale := range state.lines {
		if state.lineSource[position] < 0 || sale["gift"] == true {
			continue
		}
		index := state.lineSource[position]
		if !state.refs[index].Eligible {
			sale["rebate_cents"] = int64(0)
			continue
		}
		id := Int(sale["product_id"])
		names := []string{}
		hits := state.policies.Rebates[index]
		for _, kind := range slices.Sorted(maps.Keys(hits)) {
			hit := hits[kind]
			amount := new(big.Rat)
			if hit.PerUnitCents != nil {
				amount.Mul(policyMainAmount(sale), new(big.Rat).SetInt64(*hit.PerUnitCents))
			} else {
				amount.SetFrac(big.NewInt(rebateNumerator(sale, hit)), big.NewInt(10000))
			}
			if amounts[kind] == nil {
				amounts[kind] = make([]*big.Rat, len(state.lines))
			}
			amounts[kind][position] = amount
			if hit.Source == "customer_product" && state.policies.Remarks[id] != "" {
				key := [2]int64{id, kind}
				if triggers[key] == nil {
					triggers[key] = new(big.Rat)
				}
				triggers[key].Add(triggers[key], amount)
			}
			if kind == 1 {
				sale["rule_source"] = hit.Source
				key := fmt.Sprint(Int(sale["product_id"]))
				if hit.PerUnitCents != nil {
					normalAmounts[key] = *hit.PerUnitCents
				} else {
					normalRates[key] = hit.RateBPS
				}
			}
			if name := strings.TrimSpace(state.policies.RebateNames[kind]); name != "" && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
		if len(names) > 0 {
			sale["discount_policy"] = strings.Join(names, ",")
		}
	}
	for key, amount := range triggers {
		if amount.Cmp(big.NewRat(1, 2)) >= 0 {
			state.triggered[key[0]] = true
		}
	}
	var totalRebate int64
	for _, kind := range slices.Sorted(maps.Keys(amounts)) {
		values := amounts[kind]
		field := "rebate_type_cents"
		if kind == 1 {
			field = "rebate_cents"
		}
		amount, err := policyAllocate(state.lines, values, field)
		if err != nil {
			return err
		}
		byType[kind] = amount
		totalRebate += amount
		if totalRebate > 100000000000 {
			return Bad("订单返利超出上限")
		}
	}
	for _, line := range state.lines {
		delete(line, "rebate_type_cents")
	}
	snapshot["rebate_cents"] = totalRebate
	snapshot["rebate_by_type"] = toObject(byType)
	if len(normalRates) > 0 {
		snapshot["product_rebate_bps"] = toObject(normalRates)
	}
	if len(normalAmounts) > 0 {
		snapshot["product_rebate_per_unit_cents"] = toObject(normalAmounts)
	}
	snapshot["rebate_bps"] = state.policies.FallbackBPS
	return nil
}

func rebateNumerator(sale Object, hit RebateHit) int64 {
	quantity := Int(sale["quantity"])
	if hit.PerUnitCents != nil {
		return quantity * *hit.PerUnitCents * 10000
	}
	return (Int(sale["price_cents"])*quantity - Int(sale["discount_cents"])) * hit.RateBPS
}

func (app *App) calculate(ctx context.Context, user Identity, input orderInput, fresh bool, history map[string]bool) (Object, error) {
	if err := input.validate(user); err != nil {
		return nil, err
	}
	customer, err := app.Catalog.Customer(ctx, input.CustomerID, fresh)
	if err != nil {
		return nil, err
	}
	if customer == nil {
		return nil, Bad("智邦没有该客户或当前账号不可查看")
	}
	rawCustomerID := strings.TrimSpace(Str(customer["zhibang_customer_id"]))
	if rawCustomerID != "" && (!shippingCanonicalUint(rawCustomerID) || rawCustomerID != strconv.FormatInt(input.CustomerID, 10)) {
		rawCustomerID = ""
	}
	address := ""
	var frozenShipping Object
	if input.Delivery == "pickup" {
		input.ShippingSelection = shippingSelectionField{}
		input.Address = ""
		input.Header.Recipient = ""
		input.Header.RecipientPhone = ""
	} else if selection := input.ShippingSelection.selection(); selection != nil {
		var err error
		frozenShipping, err = app.resolveShippingSelectionRaw(ctx, input.CustomerID, rawCustomerID, *selection)
		if err != nil {
			return nil, err
		}
	} else {
		address = strings.TrimSpace(input.Address)
	}
	var company any
	if input.Delivery != "pickup" && input.Company != nil {
		value := strings.TrimSpace(*input.Company)
		if value != "" {
			company = value
		}
		if options := app.Catalog.Logistics(ctx, false); value != "" && options["degraded"] != true && !optionContains(options, value) {
			return nil, Bad(fmt.Sprintf("物流公司「%s」不在智邦当前档案内，请重新选择", value))
		}
	}
	input.Items, input.Terms, err = normalizeItems(input.Items, input.Terms)
	if err != nil {
		return nil, err
	}
	normal, gift := app.Contract.BusinessTypes()
	state := &quoteState{app: app, user: user, input: input, normal: normal, gift: gift, products: map[int64]Object{}, failed: map[int]Object{}, usedKeys: map[string]bool{}, legacyPriced: map[int64]bool{}, sales: map[int]Object{}, triggered: map[int64]bool{}}
	state.lines = []Object{}
	if err = state.checkBusinesses(ctx, history); err != nil {
		return nil, err
	}
	if err = state.load(ctx, customer, fresh); err != nil {
		return nil, err
	}
	header := input.Header
	header.defaults()
	if strings.TrimSpace(header.Date) == "" {
		header.Date = LocalTime().Format(time.DateOnly)
	}
	if strings.TrimSpace(header.BusinessType) == "" {
		header.BusinessType = "正常"
	}
	snapshot := Object{"customer_name": customer["name"], "zhibang_name": customer["name"], "customer_category": customer["category"], "address": address, "header": toObject(header), "rebate_bps": int64(0), "discount_cents": int64(0), "total_cents": int64(0), "freight_cents": int64(0), "lines": []Object{}}
	if salesperson := strings.TrimSpace(Str(customer["salesperson"])); salesperson != "" {
		if strings.TrimSpace(header.Salesperson) == "" {
			Obj(snapshot["header"])["salesperson"] = salesperson
		}
	} else if strings.TrimSpace(header.Salesperson) == "" {
		Obj(snapshot["header"])["salesperson"] = ""
	}
	if rawCustomerID != "" {
		snapshot["zhibang_customer_id"] = rawCustomerID
		if service, ok := app.Contract.(*contractService); ok && service.creationSource != "" {
			snapshot["contract_customer_source"] = service.creationSource
		}
	}
	if frozenShipping != nil {
		afterAdd := frozenShipping["after_add"] == true
		delete(frozenShipping, "after_add")
		if err = applyFrozenShipping(snapshot, frozenShipping); err != nil {
			return nil, err
		}
		if afterAdd {
			snapshot["after_add_shipping"] = frozenShipping
			delete(snapshot, "shipping_address")
		}
	}
	if customer["category"] == nil {
		delete(snapshot, "customer_category")
	}
	if input.Delivery != "" {
		snapshot["delivery_method"] = input.Delivery
	}
	if input.FreightMode != nil {
		snapshot["freight_mode"] = *input.FreightMode
	}
	if company != nil {
		snapshot["logistics_company"] = company
	}
	if input.Terms != nil {
		snapshot["manual_terms"] = toObject(input.Terms)
	}
	if err = state.assemble(ctx, snapshot); err != nil {
		return nil, err
	}
	if !user.Staff() && len(state.conflictProducts) > 0 {
		const customerConflictMsg = "同一商品的出库信息不一致。若本次无需指定出库信息，请清除该商品的出库信息后重新试算。需保留不同出库安排，请联系业务员。"
		problems := []Object{}
		for index, item := range input.Items {
			if !state.conflictProducts[item.ProductID] || index >= len(state.refs) || !state.refs[index].Eligible {
				continue
			}
			name := ""
			if product := state.products[item.ProductID]; product != nil {
				name = Str(product["name"])
			}
			problems = append(problems, Object{
				"index":        index,
				"product_id":   item.ProductID,
				"product_name": name,
				"code":         "gift_assignment_conflict",
				"message":      customerConflictMsg,
			})
		}
		return nil, &APIError{Status: 400, Message: customerConflictMsg, LineErrors: problems}
	}
	if input.Terms != nil && len(input.Terms.GiftDetails) > 0 {
		kept := slices.Clone(input.Terms.GiftDetails)[:0]
		for _, detail := range input.Terms.GiftDetails {
			if state.conflictGiftKeys[detail.RowKey] && (strings.TrimSpace(detail.Warehouse) != "" || strings.TrimSpace(detail.Storage) != "" || strings.TrimSpace(detail.Outbound) != "") {
				kept = append(kept, detail)
			}
		}
		if len(kept) != len(input.Terms.GiftDetails) {
			pruned := *input.Terms
			pruned.GiftDetails = kept
			if len(pruned.Prices) == 0 && len(pruned.Gifts) == 0 && len(pruned.GiftDetails) == 0 {
				delete(snapshot, "manual_terms")
			} else {
				snapshot["manual_terms"] = toObject(&pruned)
			}
		}
	}
	return snapshot, nil
}

func utf16Count(text string) int { return len(utf16.Encode([]rune(text))) }
