package sales

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
)

type catalogPrices struct {
	products catalogCache[[]Object]
	schemes  catalogCache[catalogMirror]
}

func catalogParallel(count int, work func(int) error) error {
	for start := 0; start < count; start += 4 {
		errors := make([]error, min(4, count-start))
		var group sync.WaitGroup
		for index := range errors {
			group.Go(func() { errors[index] = work(start + index) })
		}
		group.Wait()
		for _, err := range errors {
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func catalogDigits(text string) bool {
	return strings.IndexFunc(text, func(char rune) bool { return char < '0' || char > '9' }) < 0
}
func catalogCents(value any) any {
	whole, fraction, _ := strings.Cut(catalogText(value), ".")
	fraction = strings.TrimRight(fraction, "0")
	if whole == "" || !catalogDigits(whole) || !catalogDigits(fraction) || len(fraction) > 2 {
		return nil
	}
	cents, err := strconv.ParseInt(whole+(fraction + "00")[:2], 10, 64)
	if err != nil || cents > 100_000_000 {
		return nil
	}
	return cents
}

func catalogDictionary(raw any) (Object, error) {
	if text, ok := raw.(string); ok {
		if Decode([]byte(text), &raw) != nil {
			return nil, catalogUpstream("智邦销售单位字典格式无效")
		}
	}
	return Obj(raw), nil
}

func catalogUnits(names, prices Object, unitID int64) ([]Object, error) {
	ids := map[int64]bool{}
	for _, dictionary := range []Object{names, prices} {
		for key := range dictionary {
			if id, err := strconv.ParseInt(key, 10, 64); err == nil {
				ids[id] = true
			}
		}
	}
	units := []Object{}
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		key := strconv.FormatInt(id, 10)
		name := strings.TrimSpace(Str(names[key]))
		if name == "" {
			return nil, catalogUpstream("智邦销售单位名称为空")
		}
		units = append(units, Object{"unit_id": id, "name": name, "price_cents": catalogCents(prices[key])})
	}
	if unitID > 0 && len(ids) > 0 && !ids[unitID] {
		return nil, catalogUpstream("智邦商品默认单位不在销售单位字典中")
	}
	return units, nil
}

func (source *catalogSource) productRow(row Object, id int64, directory bool) (Object, error) {
	code := strings.TrimSpace(catalogText(row["product_code"]))
	name, err := catalogRequired(row, "product_name")
	if err != nil {
		return nil, err
	}
	unitID, _ := catalogInteger(row["unit_id"])
	unitKey := strconv.FormatInt(unitID, 10)
	names, nameErr := catalogDictionary(row["unit_names"])
	prices, priceErr := catalogDictionary(row["unit_prices"])
	unit := catalogText(row["unit"])
	if strings.TrimSpace(unit) == "" {
		if source.fields["unit_names"] == "" {
			return nil, catalogUpstream("智邦商品缺少销售单位")
		}
		if unitID <= 0 {
			return nil, catalogUpstream("智邦销售单位 ID 无效")
		}
		if nameErr != nil {
			return nil, nameErr
		}
		if names[unitKey] == nil {
			return nil, catalogUpstream("智邦未返回销售单位对应的值")
		}
		unit = catalogText(names[unitKey])
		if strings.TrimSpace(unit) == "" {
			return nil, catalogUpstream("智邦销售单位名称为空")
		}
	}
	product := Object{"id": id, "code": code, "name": name, "unit": unit}
	units := []Object{}
	if source.fields["unit_names"] != "" {
		switch {
		case nameErr != nil:
			err = nameErr
		case priceErr != nil:
			err = priceErr
		default:
			units, err = catalogUnits(names, prices, unitID)
		}
	}
	if directory {
		sales := map[int64]string{}
		var gifts map[int64]string
		if err == nil {
			gifts = map[int64]string{}
			for _, option := range units {
				if key := Int(option["unit_id"]); key > 0 {
					gifts[key] = Str(option["name"])
				}
			}
		}
		for key, value := range names {
			if keyID, valid := catalogInteger(key); valid && keyID > 0 && strings.TrimSpace(Str(value)) != "" {
				sales[keyID] = strings.TrimSpace(Str(value))
			}
		}
		product["default_unit_id"] = nil
		if unitID > 0 {
			product["default_unit_id"] = unitID
			if nameErr == nil && sales[unitID] == "" {
				sales[unitID] = unit
			}
		}
		product["units"], product["gift_units"] = sales, gifts
		return product, nil
	}
	if err != nil {
		return nil, err
	}
	if unitID != 0 {
		product["unit_id"] = unitID
	}
	product["units"] = units
	if model := catalogText(row["product_model"]); strings.TrimSpace(model) != "" {
		product["model"] = model
	}
	for _, key := range []string{"stock", "auxiliary_unit"} {
		if value := strings.TrimSpace(catalogText(row["product_"+key])); value != "" {
			product[key] = value
		}
	}
	for _, key := range []string{"minimum_quantity", "quantity_multiple"} {
		quantity := int64(1)
		if _, configured := source.fields[key]; configured {
			if _, ok := row[key]; !ok {
				return nil, catalogMissing(key)
			}
			quantity, _ = catalogInteger(row[key])
			if quantity < 1 || quantity > 100000 {
				return nil, catalogUpstream("智邦订购数量字段 " + key + " 格式无效")
			}
		}
		product[key] = quantity
	}
	price, exists := row["price"]
	if _, configured := source.fields["unit_prices"]; configured {
		price = nil
		exists = true
		if unitID > 0 {
			price = prices[unitKey]
		}
	}
	if exists {
		cents := catalogCents(price)
		product["price_cents"], product["price_missing"] = Int(cents), cents == nil
	}
	return product, nil
}

func (source *catalogSource) lookup(ctx context.Context, customerID, productID, unitID int64, otherUnit bool) (Object, string, error) {
	note := "未命中客户专属价方案"
	if otherUnit {
		note += "；可改选其它销售单位"
	}
	if source.base == "" || customerID <= 0 {
		return nil, note, nil
	}
	path := fmt.Sprintf("/v1/price-schemes/lookup?customer_id=%d&product_id=%d&unit_id=%d", customerID, productID, unitID)
	doc, err := source.get(ctx, path)
	if err != nil {
		return nil, "", err
	}
	invalid := catalogUpstream("智邦 Bridge 取价响应格式无效")
	if doc["ok"] != true {
		return nil, "", invalid
	}
	if doc["lookup"] == nil {
		return nil, note, nil
	}
	lookup := Obj(doc["lookup"])
	found, valid := lookup["found"].(bool)
	if !valid {
		return nil, "", invalid
	}
	effective, valid := lookup["effective_now"].(bool)
	if _, exists := lookup["effective_now"]; exists && !valid {
		return nil, "", invalid
	}
	for _, key := range []string{"unit_id", "price_e4"} {
		if lookup[key] != nil {
			number, ok := lookup[key].(json.Number)
			if !ok {
				return nil, "", invalid
			}
			if _, err := number.Int64(); err != nil {
				return nil, "", invalid
			}
		}
	}
	quote := Object{}
	for _, key := range []string{"scheme_title", "effect_from", "effect_to", "unit_name", "refreshed_at"} {
		if _, ok := lookup[key].(string); !ok && lookup[key] != nil {
			return nil, "", invalid
		}
		quote[key] = lookup[key]
	}
	if !found {
		return nil, note, nil
	}
	if !effective {
		return nil, "客户专属价方案已过期，按档案价成交", nil
	}
	if lookup["unit_id"] != nil && Int(lookup["unit_id"]) != unitID {
		if otherUnit {
			return nil, "方案未覆盖该销售单位；可改选其它销售单位", nil
		}
		return nil, "方案单位与商品单位不一致", nil
	}
	if lookup["price_e4"] == nil {
		return nil, note, nil
	}
	price := Int(lookup["price_e4"])
	if price < 0 || price/100 > 100_000_000 {
		return nil, "", catalogUpstream("智邦 Bridge 取价数值超出可用范围")
	}
	quote["price_cents"] = price / 100
	return quote, "", nil
}

func (service *catalogService) UnitPrice(ctx context.Context, customerID, productID, unitID int64, otherUnit bool) (Object, string, error) {
	return service.current.Load().lookup(ctx, customerID, productID, unitID, otherUnit)
}
func (service *catalogService) UnitScheme(ctx context.Context, customerID, productID, unitID int64) (Object, error) {
	quote, _, err := service.UnitPrice(ctx, customerID, productID, unitID, false)
	return quote, err
}

func catalogDemoProducts(customer int64, ids []int64, search string) []Object {
	rows := []Object{}
	for index, name := range []string{"荞麦窝窝头", "红糖馒头", "杂粮发糕"} {
		id := int64(index + 1)
		price := []int64{9800, 8600, 11200}[index]
		if id == 1 && customer == 1 {
			price = 9200
		}
		row := Object{"id": id, "code": fmt.Sprintf("DEMO-%03d", id), "name": name, "unit": "箱", "unit_id": int64(1), "units": []Object{{"unit_id": int64(1), "name": "箱", "price_cents": price}}, "price_cents": price, "price_missing": false, "price_source": "catalog", "minimum_quantity": int64(1), "quantity_multiple": int64(1)}
		if (len(ids) == 0 || slices.Contains(ids, id)) && catalogMatches(row, search) {
			rows = append(rows, row)
		}
	}
	return rows
}

func catalogDemoQuantityGroup(id int64) string {
	if id < 1 || id > 3 {
		return ""
	}
	return `<table><tr><th>单位分组</th><th>单位</th><th>换算比例</th><th>采购主单位</th><th>停用</th></tr><tr><td>数量组</td><td>箱</td><td>1</td><td>是</td><td>否</td></tr></table>`
}

func catalogDemoRaw(path string) (string, bool) {
	parsed, err := url.Parse(path)
	if err != nil || parsed.Path != "/v1/raw" {
		return "", false
	}
	target, err := url.Parse(parsed.Query().Get("path"))
	if err != nil || !strings.EqualFold(target.Path, "/SYSA/product/content.asp") {
		return "", false
	}
	id, err := strconv.ParseInt(target.Query().Get("ord"), 10, 64)
	if err != nil {
		return "", false
	}
	return catalogDemoQuantityGroup(id), true
}

func (service *catalogService) Products(ctx context.Context, customerID int64, ids []int64, fresh bool) ([]Object, error) {
	return service.current.Load().productList(ctx, customerID, ids, "", fresh)
}

func (source *catalogSource) productList(ctx context.Context, customer int64, ids []int64, search string, fresh bool) ([]Object, error) {
	if source.app.Mode == "demo" {
		return catalogDemoProducts(customer, ids, search), nil
	}
	if source.base == "" {
		return nil, catalogUnavailable()
	}
	ids = slices.Clone(ids)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	key := fmt.Sprintf("%d:%v:%s", customer, ids, search)
	prices := source.prices.Load()
	rows, err := prices.products.load(ctx, key, source.ttl, fresh, func() ([]Object, error) { return source.fetchProducts(ctx, customer, ids, search) })
	if err != nil {
		return nil, err
	}
	if source.current.Load() != source {
		return nil, catalogChanged()
	}
	if source.prices.Load() != prices {
		return nil, Fail(503, "价格方案已刷新，请重新查询")
	}
	return catalogCopy(rows), nil
}

func (source *catalogSource) fetchProducts(ctx context.Context, customer int64, ids []int64, search string) ([]Object, error) {
	rows := []Object{}
	seen := map[int64]bool{}
	company := ""
	if customer > 0 {
		company = strconv.FormatInt(customer, 10)
	}
	for start := 0; start < max(1, len(ids)); start += 25 {
		chunk := ids[start:min(start+25, len(ids))]
		ords := make([]string, len(chunk))
		for index, id := range chunk {
			ords[index] = strconv.FormatInt(id, 10)
		}
		table, err := source.list(ctx, catalogProducts, 1, catalogDatum("company", company), catalogDatum("ords", strings.Join(ords, ",")), catalogDatum("searchKey", search))
		if err != nil {
			return nil, err
		}
		for _, row := range table.rows {
			if _, ok := row["product_id"]; !ok {
				return nil, catalogMissing("product_id")
			}
			id, _ := catalogInteger(row["product_id"])
			if id <= 0 {
				return nil, catalogUpstream("智邦商品 ID 格式无效")
			}
			if len(chunk) > 0 && !slices.Contains(chunk, id) || seen[id] {
				continue
			}
			if !table.columns["product_code"] {
				return nil, catalogMissing("product_code")
			}
			if strings.TrimSpace(catalogText(row["product_code"])) == "" {
				continue
			}
			product, err := source.productRow(row, id, false)
			if err != nil {
				return nil, err
			}
			seen[id] = true
			rows = append(rows, product)
		}
	}
	err := catalogParallel(len(rows), func(index int) error {
		row := rows[index]
		unitID := Int(row["unit_id"])
		other := Int(row["price_cents"]) == 0 && slices.ContainsFunc(Objects(row["units"]), func(unit Object) bool { return Int(unit["unit_id"]) != unitID && Int(unit["price_cents"]) > 0 })
		quote, note, err := source.lookup(ctx, customer, Int(row["id"]), unitID, other)
		if err != nil {
			return err
		}
		if quote != nil {
			row["price_cents"], row["price_missing"], row["price_source"], row["scheme"] = quote["price_cents"], false, "scheme", quote
		} else {
			if row["price_cents"] == nil {
				return catalogMissing("price")
			}
			row["price_source"], row["price_note"] = "catalog", note
		}
		return nil
	})
	return rows, err
}
