package sales

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
	"strings"
)

const policyOverviewRebateQuery = policyRebateQuery + `WHERE r.scope IN ('customer_all','customer_product') AND r.customer_id IS NOT NULL
 ORDER BY r.customer_id,CASE r.scope WHEN 'customer_all' THEN 0 ELSE 1 END,r.product_id,r.type_id,COALESCE(r.unit_id,0),r.id`
const policyOverviewGiftQuery = policyGiftQuery + `WHERE scope='customer' AND customer_id IS NOT NULL ORDER BY customer_id,product_id,id`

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
	directory := policyOverviewDirectory{
		customers: map[int64]policyOverviewCustomer{},
		products:  map[int64]policyOverviewProduct{},
	}
	if catalog == nil {
		return directory
	}
	source, ok := catalog.(policyDirectory)
	if !ok {
		return directory
	}
	customers, products, _, err := source.ImportDirectory(ctx, false)
	if err != nil {
		return directory
	}
	for _, customer := range customers {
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
	trimmed := strings.TrimSpace(text)
	if !ok || !strings.HasPrefix(trimmed, "[") {
		return []Object{}, true
	}
	var tiers []*policyTier
	if err := Decode([]byte(trimmed), &tiers); err != nil {
		return []Object{}, true
	}
	result := make([]Object, len(tiers))
	for index, tier := range tiers {
		if tier == nil {
			return []Object{}, true
		}
		value := Object{"buy_quantity": tier.BuyQuantity, "gift_product_id": tier.GiftProductID, "gift_quantity": tier.GiftQuantity, "label": tier.Label, "repeat": tier.Repeat, "max_uses": tier.MaxUses, "buy_unit_id": tier.BuyUnitID, "gift_unit_id": tier.GiftUnitID}
		if tier.Split != nil {
			value["split"] = tier.Split
		}
		result[index] = value
	}
	return result, false
}

func policyOverviewRuleRows(ctx context.Context, db *sql.DB) ([]Object, []Object, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer conn.Close()
	rebateStatement, err := conn.PrepareContext(ctx, policyOverviewRebateQuery)
	if err != nil {
		return nil, nil, err
	}
	defer rebateStatement.Close()
	giftStatement, err := conn.PrepareContext(ctx, policyOverviewGiftQuery)
	if err != nil {
		return nil, nil, err
	}
	defer giftStatement.Close()
	if _, err = conn.ExecContext(ctx, "BEGIN DEFERRED"); err != nil {
		return nil, nil, err
	}
	rolledBack := false
	defer func() {
		if !rolledBack {
			conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	rebates, err := policyOverviewStmtRows(ctx, rebateStatement)
	if err != nil {
		return nil, nil, err
	}
	gifts, err := policyOverviewStmtRows(ctx, giftStatement)
	if err != nil {
		return nil, nil, err
	}
	if _, err = conn.ExecContext(ctx, "ROLLBACK"); err != nil {
		return nil, nil, err
	}
	rolledBack = true
	return rebates, gifts, nil
}

func policyOverviewStmtRows(ctx context.Context, statement *sql.Stmt) ([]Object, error) {
	rows, err := statement.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	return policyScanRows(rows)
}

func (service *policyService) customerPolicyOverview(writer http.ResponseWriter, req *http.Request, user Identity) error {
	writer.Header().Set("Cache-Control", "no-store")
	ctx := req.Context()
	rebates, gifts, err := policyOverviewRuleRows(ctx, service.app.DB)
	if err != nil {
		return err
	}
	if len(rebates) == 0 && len(gifts) == 0 {
		return JSON(writer, 200, Object{"customers": []Object{}})
	}
	directory := policyOverviewLoadDirectory(ctx, service.app.Catalog)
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
	return JSON(writer, 200, Object{"customers": result})
}
