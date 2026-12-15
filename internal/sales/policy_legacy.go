package sales

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

func policyRequireNoSplit(ctx context.Context, db policyDB, scope string, customerID *int64, productID int64) error {
	var raw string
	err := db.QueryRowContext(ctx, `SELECT tiers_json FROM gift_rules_v2 WHERE scope=? AND customer_id IS ? AND product_id=?`, scope, customerID, productID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var tiers []policyTier
	if json.Unmarshal([]byte(raw), &tiers) == nil {
		for _, tier := range tiers {
			if len(tier.Split) > 0 {
				return Conflict("该商品已有拆分搭赠规则，请到「优惠与规则」中操作")
			}
		}
	}
	return nil
}

func (service *policyService) legacyRates(writer http.ResponseWriter, req *http.Request, user Identity) error {
	ctx := req.Context()
	if req.Method == "GET" || req.Method == "HEAD" {
		rows, err := policyRows(ctx, service.app.DB, `SELECT customer_id,product_id,type_id,rate_bps,per_unit_cents,unit_id FROM rebate_rules WHERE scope='customer_product' ORDER BY customer_id,product_id,type_id,unit_id`)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row["unit_id"] == nil {
				delete(row, "unit_id")
			}
		}
		return JSON(writer, 200, rows)
	}
	customerID, productID, err := policyIDs(req)
	if err != nil {
		return err
	}
	kind, err := PathID(req, "kind")
	if err != nil {
		return err
	}
	var input struct {
		RateBPS      int64  `json:"rate_bps"`
		PerUnitCents *int64 `json:"per_unit_cents"`
	}
	if req.Method == "POST" {
		if err = policyBody(req, &input, policyStandard); err != nil {
			return err
		}
		if !ValidID(customerID) || !ValidID(productID) || input.RateBPS < 0 || input.RateBPS > 10000 || input.PerUnitCents != nil && (input.RateBPS != 0 || !policyCents(*input.PerUnitCents)) {
			return Bad("请选择客户和商品，并填写 0 至 100% 的返利比例或 0 至 10000 元的单位定额")
		}
	}
	err = service.write(ctx, func(db policyDB) error {
		if req.Method == "DELETE" {
			_, err := db.ExecContext(ctx, "DELETE FROM rebate_rules WHERE scope='customer_product' AND customer_id=? AND product_id=? AND type_id=?", customerID, productID, kind)
			return err
		}
		_, err := policyUpsertRebate(ctx, db, policyRebateSave{Scope: "customer_product", CustomerID: &customerID, ProductID: &productID, TypeID: kind, RateBPS: input.RateBPS, PerUnitCents: input.PerUnitCents, Enabled: true}, "legacy", "legacy")
		return err
	})
	if err != nil {
		return err
	}
	return NoContent(writer)
}

func (service *policyService) defaults(writer http.ResponseWriter, req *http.Request, user Identity) error {
	categories, err := policyRows(req.Context(), service.app.DB, "SELECT category,rate_bps,enabled,starts_on,ends_on,updated_at FROM rebate_rules WHERE scope='category' AND type_id=1 ORDER BY category")
	if err != nil {
		return err
	}
	products, err := policyRows(req.Context(), service.app.DB, "SELECT product_id,enabled,starts_on,ends_on,tiers_json,updated_at FROM gift_rules_v2 WHERE scope='all' ORDER BY product_id")
	if err != nil {
		return err
	}
	for _, row := range products {
		if _, err := policyTiers(row); err != nil {
			return err
		}
	}
	return JSON(writer, 200, Object{"categories": categories, "products": products})
}

func (service *policyService) category(writer http.ResponseWriter, req *http.Request, user Identity) error {
	var input struct {
		Category string  `json:"category"`
		RateBPS  int64   `json:"rate_bps"`
		Enabled  bool    `json:"enabled"`
		StartsOn *string `json:"starts_on"`
		EndsOn   *string `json:"ends_on"`
	}
	if err := policyBody(req, &input, policyStandard); err != nil {
		return err
	}
	if !policyText(strings.TrimSpace(input.Category), 120) || input.RateBPS < 0 || input.RateBPS > 10000 {
		return Bad("请输入有效的客户类别标识和返利比例")
	}
	rule := policyRebateSave{Scope: "category", Category: &input.Category, TypeID: 1, RateBPS: input.RateBPS, Enabled: input.Enabled, StartsOn: input.StartsOn, EndsOn: input.EndsOn}
	err := service.write(req.Context(), func(db policyDB) error {
		_, err := policyUpsertRebate(req.Context(), db, rule, user.Username, "legacy")
		return err
	})
	if err != nil {
		return err
	}
	return NoContent(writer)
}
