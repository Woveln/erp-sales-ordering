package sales

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"
)

const policyOverviewSQL = `SELECT 0 AS kind,r.id,r.scope,r.customer_id,r.product_id,r.enabled,r.starts_on,r.ends_on,r.version,r.source,r.updated_by,r.updated_at,
 r.category,r.unit_id,r.type_id,t.name AS type_name,r.rate_bps,r.per_unit_cents,NULL AS no_auto_gift,NULL AS tiers_json
 FROM rebate_rules r LEFT JOIN rebate_types t ON t.id=r.type_id WHERE r.scope IN ('customer_all','customer_product') AND r.customer_id IS NOT NULL
 UNION ALL
 SELECT 1,id,scope,customer_id,product_id,enabled,starts_on,ends_on,version,source,updated_by,updated_at,
 NULL,NULL,NULL,NULL,NULL,NULL,no_auto_gift,tiers_json FROM gift_rules_v2 WHERE scope='customer' AND customer_id IS NOT NULL
 ORDER BY customer_id,kind,product_id,type_id,unit_id,id`

type policyOverviewQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type policyOverviewDirectory struct {
	customers map[int64]policyOverviewCustomer
	products  map[int64]policyOverviewProduct
}

type policyOverviewCustomer struct {
	name, code string
}

type policyOverviewProduct struct {
	name, code       string
	units, giftUnits map[int64]string
}

type policyOverviewCustomerResult struct {
	id          int64
	name, code  any
	nameMissing bool
	rebateRules []Object
	giftRules   []Object
}

func policyOverviewLoadDirectory(ctx context.Context, catalog CatalogService) policyOverviewDirectory {
	empty := func() policyOverviewDirectory {
		return policyOverviewDirectory{
			customers: map[int64]policyOverviewCustomer{},
			products:  map[int64]policyOverviewProduct{},
		}
	}
	directory := empty()
	if catalog == nil {
		return directory
	}
	source, ok := catalog.(policyDirectory)
	if !ok {
		return directory
	}
	if ctx.Err() != nil {
		return directory
	}
	customers, products, _, err := source.ImportDirectory(ctx, false)
	if ctx.Err() != nil || err != nil {
		return empty()
	}
	for _, customer := range customers {
		if ctx.Err() != nil {
			return empty()
		}
		id := Int(customer["id"])
		if !ValidID(id) {
			continue
		}
		name, code := Str(customer["name"]), Str(customer["code"])
		if existing, ok := directory.customers[id]; ok {
			if strings.TrimSpace(existing.name) == "" && strings.TrimSpace(name) != "" {
				existing.name = name
			}
			if existing.code == "" && code != "" {
				existing.code = code
			}
			directory.customers[id] = existing
			continue
		}
		directory.customers[id] = policyOverviewCustomer{name: name, code: code}
	}
	for _, product := range products {
		if ctx.Err() != nil {
			return empty()
		}
		id := Int(product["id"])
		if !ValidID(id) {
			continue
		}
		units, _ := importProductUnits(product, false)
		giftUnits, ok := importProductUnits(product, true)
		if !ok {
			giftUnits = nil
		}
		name, code := Str(product["name"]), Str(product["code"])
		if existing, ok := directory.products[id]; ok {
			if strings.TrimSpace(existing.name) == "" && strings.TrimSpace(name) != "" {
				existing.name = name
			}
			if existing.code == "" && code != "" {
				existing.code = code
			}
			existing.units = policyOverviewMergeUnits(existing.units, units)
			existing.giftUnits = policyOverviewMergeUnits(existing.giftUnits, giftUnits)
			directory.products[id] = existing
			continue
		}
		directory.products[id] = policyOverviewProduct{
			name: name, code: code,
			units: policyOverviewMergeUnits(nil, units), giftUnits: policyOverviewMergeUnits(nil, giftUnits),
		}
	}
	return directory
}

func policyOverviewMergeUnits(existing, incoming map[int64]string) map[int64]string {
	if len(existing) == 0 && len(incoming) == 0 {
		return nil
	}
	merged := make(map[int64]string, len(existing)+len(incoming))
	for id, name := range existing {
		merged[id] = name
	}
	for id, name := range incoming {
		if strings.TrimSpace(merged[id]) == "" {
			merged[id] = name
		}
	}
	return merged
}

func policyOverviewProductFields(directory policyOverviewDirectory, rawProductID any) (any, any, policyOverviewProduct, bool) {
	productID, present := policyOverviewID(rawProductID)
	if !present {
		return nil, nil, policyOverviewProduct{}, false
	}
	product, ok := directory.products[productID]
	if !ok {
		return nil, nil, policyOverviewProduct{}, true
	}
	var name any
	missing := strings.TrimSpace(product.name) == ""
	if !missing {
		name = product.name
	}
	return name, product.code, product, missing
}

func policyOverviewUnitFields(unitID any, units map[int64]string) (any, bool) {
	id, present := policyOverviewID(unitID)
	if !present {
		return nil, false
	}
	if name, ok := units[id]; ok && strings.TrimSpace(name) != "" {
		return name, false
	}
	return nil, true
}

func policyOverviewID(value any) (int64, bool) {
	if value == nil {
		return 0, false
	}
	if pointer, ok := value.(*int64); ok {
		if pointer == nil {
			return 0, false
		}
		return *pointer, true
	}
	return Int(value), true
}

func policyOverviewTypeFields(row Object) {
	if name, ok := row["type_name"].(string); ok && strings.TrimSpace(name) != "" {
		row["type_name"] = name
		row["type_missing"] = false
		return
	}
	row["type_name"] = nil
	row["type_missing"] = true
}

func policyOverviewTiers(row Object) ([]Object, bool) {
	raw := row["tiers_json"]
	delete(row, "tiers_json")
	text, ok := raw.(string)
	if !ok || !utf8.ValidString(text) {
		return []Object{}, true
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	if !policyShape(decoder, reflect.TypeOf([]policyTier{}), false, false) {
		return []Object{}, true
	}
	var tiers []policyTier
	if err := json.Unmarshal([]byte(text), &tiers); err != nil || tiers == nil {
		return []Object{}, true
	}
	checked := slices.Clone(tiers)
	for index := range checked {
		checked[index].Split = slices.Clone(checked[index].Split)
	}
	if _, err := policyCheckGiftTiers(row["no_auto_gift"] == true, checked); err != nil {
		return []Object{}, true
	}
	result := make([]Object, len(tiers))
	for index, tier := range tiers {
		value := Object{"buy_quantity": tier.BuyQuantity, "gift_product_id": tier.GiftProductID, "gift_quantity": tier.GiftQuantity, "label": tier.Label, "repeat": tier.Repeat, "max_uses": tier.MaxUses, "buy_unit_id": tier.BuyUnitID, "gift_unit_id": tier.GiftUnitID}
		if tier.Split != nil {
			value["split"] = tier.Split
		}
		result[index] = value
	}
	return result, false
}

func policyOverviewRuleRows(ctx context.Context, db policyOverviewQuerier) ([]Object, []Object, error) {
	rows, err := db.QueryContext(ctx, policyOverviewSQL)
	if err != nil {
		return nil, nil, err
	}
	data, err := policyScanRows(rows)
	if err != nil {
		return nil, nil, err
	}
	rebates := []Object{}
	gifts := []Object{}
	for _, row := range data {
		kind := Int(row["kind"])
		delete(row, "kind")
		if kind == 0 {
			delete(row, "no_auto_gift")
			delete(row, "tiers_json")
			rebates = append(rebates, row)
			continue
		}
		for _, key := range []string{"category", "unit_id", "type_id", "type_name", "rate_bps", "per_unit_cents"} {
			delete(row, key)
		}
		gifts = append(gifts, row)
	}
	return rebates, gifts, nil
}

func (service *policyService) customerPolicyOverview(writer http.ResponseWriter, req *http.Request, user Identity) error {
	writer.Header().Set("Cache-Control", "no-store")
	ctx := req.Context()
	rebates, gifts, err := policyOverviewRuleRows(ctx, service.app.DB)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(rebates) == 0 && len(gifts) == 0 {
		return JSON(writer, 200, Object{"customers": []Object{}})
	}
	directory := policyOverviewLoadDirectory(ctx, service.app.Catalog)
	if err := ctx.Err(); err != nil {
		return err
	}
	customers := map[int64]*policyOverviewCustomerResult{}
	ensure := func(id int64) *policyOverviewCustomerResult {
		if customer := customers[id]; customer != nil {
			return customer
		}
		customer := &policyOverviewCustomerResult{id: id, rebateRules: []Object{}, giftRules: []Object{}}
		if record, ok := directory.customers[id]; ok {
			if strings.TrimSpace(record.name) != "" {
				customer.name = record.name
			} else {
				customer.nameMissing = true
			}
			customer.code = record.code
		} else {
			customer.nameMissing = true
		}
		customers[id] = customer
		return customer
	}
	for _, row := range rebates {
		if err := ctx.Err(); err != nil {
			return err
		}
		customer := ensure(Int(row["customer_id"]))
		row["customer_name"] = customer.name
		productName, productCode, product, productMissing := policyOverviewProductFields(directory, row["product_id"])
		row["product_name"], row["product_code"], row["product_missing"] = productName, productCode, productMissing
		unitName, unitMissing := policyOverviewUnitFields(row["unit_id"], product.units)
		row["unit_name"], row["unit_name_missing"] = unitName, unitMissing
		policyOverviewTypeFields(row)
		customer.rebateRules = append(customer.rebateRules, row)
	}
	for _, row := range gifts {
		if err := ctx.Err(); err != nil {
			return err
		}
		customer := ensure(Int(row["customer_id"]))
		row["customer_name"] = customer.name
		productName, productCode, product, productMissing := policyOverviewProductFields(directory, row["product_id"])
		row["product_name"], row["product_code"], row["product_missing"] = productName, productCode, productMissing
		tiers, invalid := policyOverviewTiers(row)
		row["tiers"], row["tiers_invalid"] = tiers, invalid
		for _, tier := range tiers {
			buyName, buyMissing := policyOverviewUnitFields(tier["buy_unit_id"], product.units)
			tier["buy_unit_name"], tier["buy_unit_name_missing"] = buyName, buyMissing
			giftName, giftCode, giftProduct, giftMissing := policyOverviewProductFields(directory, tier["gift_product_id"])
			tier["gift_product_name"], tier["gift_product_code"], tier["gift_product_missing"] = giftName, giftCode, giftMissing
			giftUnits := giftProduct.giftUnits
			if len(giftUnits) == 0 {
				giftUnits = giftProduct.units
			}
			unitName, unitMissing := policyOverviewUnitFields(tier["gift_unit_id"], giftUnits)
			if giftUnitID, present := policyOverviewID(tier["gift_unit_id"]); unitMissing && present {
				if fallback, ok := giftProduct.units[giftUnitID]; ok && strings.TrimSpace(fallback) != "" {
					unitName, unitMissing = fallback, false
				}
			}
			tier["gift_unit_name"], tier["gift_unit_name_missing"] = unitName, unitMissing
			if tier["split"] == nil {
				tier["split"] = []policyGiftSplit{}
			}
		}
		customer.giftRules = append(customer.giftRules, row)
	}
	ids := make([]int64, 0, len(customers))
	for id := range customers {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	result := make([]Object, 0, len(ids))
	for _, id := range ids {
		customer := customers[id]
		result = append(result, Object{
			"id": customer.id, "name": customer.name, "code": customer.code,
			"name_missing": customer.nameMissing,
			"rebate_rules": customer.rebateRules, "gift_rules": customer.giftRules,
		})
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return JSON(writer, 200, Object{"customers": result})
}
