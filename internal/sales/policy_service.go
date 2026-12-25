package sales

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math/big"
	"strings"
)

type policyService struct{ app *App }

var _ PolicyService = (*policyService)(nil)

func policyRows(ctx context.Context, db policyDB, query string, args ...any) ([]Object, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return policyScanRows(rows)
}

func policyScanRows(rows *sql.Rows) ([]Object, error) {
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	result := []Object{}
	values := make([]any, len(columns))
	targets := make([]any, len(columns))
	for index := range columns {
		targets[index] = &values[index]
	}
	for rows.Next() {
		if err := rows.Scan(targets...); err != nil {
			return nil, err
		}
		row := Object{}
		for index, name := range columns {
			value := values[index]
			if name == "enabled" || name == "no_auto_gift" {
				value = Int(value) != 0
			}
			row[name] = value
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

func (service *policyService) Resolve(ctx context.Context, tx *sql.Tx, customerID int64, category string, refs []PolicyRef, day string) (Policies, error) {
	result := Policies{Rebates: make([]map[int64]RebateHit, len(refs)), Gifts: make([][]GiftHit, len(refs)), RebateNames: map[int64]string{}, Freight: map[freightUnit]int64{}, Remarks: map[int64]string{}}
	if err := policyResolveRebates(ctx, tx, customerID, category, refs, day, &result); err != nil {
		return Policies{}, err
	}
	if err := policyResolveGifts(ctx, tx, customerID, refs, day, &result); err != nil {
		return Policies{}, err
	}
	types, err := policyRows(ctx, tx, "SELECT id,name FROM rebate_types")
	if err != nil {
		return Policies{}, err
	}
	for _, row := range types {
		result.RebateNames[Int(row["id"])] = Str(row["name"])
	}
	freight, err := policyRows(ctx, tx, "SELECT product_id,unit_cents FROM customer_product_freight WHERE customer_id=?", customerID)
	if err != nil {
		return Policies{}, err
	}
	for _, row := range freight {
		result.Freight[freightUnit{Int(row["product_id"]), 0}] = Int(row["unit_cents"])
	}
	remarks, err := policyRows(ctx, tx, "SELECT product_id,remark FROM customer_product_remarks WHERE customer_id=?", customerID)
	if err != nil {
		return Policies{}, err
	}
	for _, row := range remarks {
		result.Remarks[Int(row["product_id"])] = Str(row["remark"])
	}
	return result, nil
}

func policyResolveRebates(ctx context.Context, tx *sql.Tx, customerID int64, category string, refs []PolicyRef, day string, result *Policies) error {
	rows, err := tx.QueryContext(ctx, `SELECT scope,product_id,type_id,rate_bps,per_unit_cents FROM rebate_rules
 WHERE enabled=1 AND (starts_on IS NULL OR starts_on<=?1) AND (ends_on IS NULL OR ends_on>=?1)
 AND ((scope='customer_product' AND customer_id=?2) OR (scope='customer_all' AND customer_id=?2 AND type_id=1)
 OR (scope='category' AND category=?3 AND type_id=1))`, day, customerID, category)
	if err != nil {
		return err
	}
	defer rows.Close()
	type scopedRebate struct {
		kind int64
		hit  RebateHit
	}
	scoped := map[int64][]scopedRebate{}
	var fallback *RebateHit
	for rows.Next() {
		var hit RebateHit
		var product *int64
		var kind int64
		if err := rows.Scan(&hit.Source, &product, &kind, &hit.RateBPS, &hit.PerUnitCents); err != nil {
			return err
		}
		switch hit.Source {
		case "customer_product":
			scoped[*product] = append(scoped[*product], scopedRebate{kind, hit})
		case "customer_all":
			hit.Source = "customer_default"
			fallback = &hit
		case "category":
			if fallback == nil {
				hit.Source = "category_default"
				fallback = &hit
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if fallback != nil {
		result.FallbackBPS = fallback.RateBPS
	}
	for index, ref := range refs {
		hits := map[int64]RebateHit{}
		for _, row := range scoped[ref.ProductID] {
			hits[row.kind] = row.hit
		}
		if _, ok := hits[1]; !ok && fallback != nil {
			hits[1] = *fallback
		}
		result.Rebates[index] = hits
	}
	return nil
}

func policyResolveGifts(ctx context.Context, tx *sql.Tx, customerID int64, refs []PolicyRef, day string, result *Policies) error {
	wanted := map[int64][]int{}
	quantities := map[int64]*big.Rat{}
	args := []any{day, customerID}
	for index, ref := range refs {
		if !ref.Eligible {
			continue
		}
		if wanted[ref.ProductID] == nil {
			args = append(args, ref.ProductID)
		}
		wanted[ref.ProductID] = append(wanted[ref.ProductID], index)
		if quantities[ref.ProductID] == nil {
			quantities[ref.ProductID] = new(big.Rat)
		}
		quantity := ref.MainQuantity
		if quantity == nil {
			quantity = new(big.Rat).SetInt64(ref.Quantity)
		}
		quantities[ref.ProductID].Add(quantities[ref.ProductID], quantity)
	}
	if len(wanted) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,scope,product_id,no_auto_gift,tiers_json FROM gift_rules_v2
 WHERE enabled=1 AND (starts_on IS NULL OR starts_on<=?1) AND (ends_on IS NULL OR ends_on>=?1)
 AND (scope='all' OR (scope='customer' AND customer_id=?2)) AND product_id IN (?`+strings.Repeat(",?", len(wanted)-1)+`) ORDER BY scope DESC`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var ruleID, productID int64
		var scope, raw string
		var blocked bool
		if err := rows.Scan(&ruleID, &scope, &productID, &blocked, &raw); err != nil {
			return err
		}
		source := "product_default"
		if scope == "customer" {
			source = "customer_product"
			if blocked {
				delete(wanted, productID)
			}
		}
		var tiers []policyTier
		if blocked || json.Unmarshal([]byte(raw), &tiers) != nil {
			continue
		}
		if indexes := wanted[productID]; len(indexes) > 0 {
			index := indexes[0]
			var best *policyTier
			for _, tier := range tiers {
				if tier.BuyQuantity <= 0 || quantities[productID].Cmp(new(big.Rat).SetInt64(tier.BuyQuantity)) < 0 {
					continue
				}
				if best == nil || tier.BuyQuantity > best.BuyQuantity {
					best = &tier
				}
			}
			if best != nil {
				uses := int64(1)
				if best.Repeat {
					quotient := new(big.Rat).Quo(quantities[productID], new(big.Rat).SetInt64(best.BuyQuantity))
					whole := new(big.Int).Quo(quotient.Num(), quotient.Denom())
					if best.MaxUses != nil {
						limit := big.NewInt(*best.MaxUses)
						if whole.Cmp(limit) > 0 {
							whole = limit
						}
					}
					if !whole.IsInt64() || whole.Int64() > 100000 {
						return Bad("搭赠触发次数超出上限")
					}
					uses = whole.Int64()
				}
				if uses <= 0 || best.GiftQuantity <= 0 || best.GiftQuantity > 100000/uses {
					return Bad("搭赠数量超出上限")
				}
				result.Gifts[index] = append(result.Gifts[index], GiftHit{RuleID: ruleID, Source: source, Label: best.Label, BuyQuantity: best.BuyQuantity, GiftProductID: best.GiftProductID, GiftQuantity: best.GiftQuantity, Repeat: best.Repeat, MaxUses: best.MaxUses, Split: best.Split, Uses: uses})
			}
		}
	}
	return rows.Err()
}

func (service *policyService) RecordFreight(ctx context.Context, tx *sql.Tx, orderID string, customerID int64, snapshot Object, actor string) error {
	var number, created string
	if err := tx.QueryRowContext(ctx, `SELECT number,COALESCE((SELECT submitted_at FROM order_resubmissions WHERE order_id=orders.id ORDER BY return_revision DESC LIMIT 1),created_at) FROM orders WHERE id=?`, orderID).Scan(&number, &created); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM freight_manual_entries WHERE order_id=?", orderID); err != nil {
		return err
	}
	for _, line := range Objects(snapshot["lines"]) {
		if line["freight_source"] != "manual" {
			continue
		}
		if line["gift"] != true && line["line_origin"] == "items" {
			businessType := strings.TrimSpace(Str(line["business_type"]))
			normalType := "正常"
			if service.app.Contract != nil {
				normalType, _ = service.app.Contract.BusinessTypes()
			}
			if businessType == "" || businessType == normalType {
				rate, err := manualFreightMainUnitRate(line)
				if err != nil {
					return err
				}
				productID := Int(line["product_id"])
				var previous int64
				readErr := tx.QueryRowContext(ctx, `SELECT unit_cents FROM customer_product_freight WHERE customer_id=? AND product_id=?`, customerID, productID).Scan(&previous)
				if readErr != nil && !errors.Is(readErr, sql.ErrNoRows) {
					return readErr
				}
				if errors.Is(readErr, sql.ErrNoRows) || previous != rate {
					if _, err = tx.ExecContext(ctx, `INSERT INTO customer_product_freight(customer_id,product_id,unit_cents) VALUES(?,?,?)
ON CONFLICT(customer_id,product_id) DO UPDATE SET unit_cents=excluded.unit_cents`, customerID, productID, rate); err != nil {
						return err
					}
					if _, err = tx.ExecContext(ctx, `UPDATE customer_product_freight_audit SET actor=?
WHERE id=(SELECT MAX(id) FROM customer_product_freight_audit WHERE customer_id=? AND product_id=? AND unit_id IS NULL)`, actor, customerID, productID); err != nil {
						return err
					}
				}
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO freight_manual_entries(order_id,order_number,customer_id,product_id,unit_id,unit_cents,quantity,created_at,created_by,policy_quantity,unit_name)
  VALUES(?,?,?,?,NULLIF(?,0),?,?,?,?,?,?)`, orderID, number, customerID, Int(line["product_id"]), Int(line["unit_id"]), Int(line["freight_unit_cents"]), Int(line["quantity"]), created, actor, jsonText(line["policy_quantity"]), Str(line["unit"]))
		if err != nil {
			return err
		}
	}
	return nil
}
