package sales

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

const policyRebateQuery = `SELECT r.id,r.scope,r.category,r.customer_id,r.product_id,r.type_id,t.name AS type_name,
 r.rate_bps,r.per_unit_cents,r.enabled,r.starts_on,r.ends_on,r.version,r.source,r.updated_by,r.updated_at
 FROM rebate_rules r LEFT JOIN rebate_types t ON t.id=r.type_id `
const policyGiftQuery = `SELECT id,scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,starts_on,ends_on,
 version,source,updated_by,updated_at FROM gift_rules_v2 `

func policyRuleRows(ctx context.Context, db policyDB, gift bool, filter string, args ...any) ([]Object, error) {
	query := policyRebateQuery
	if gift {
		query = policyGiftQuery
	}
	rows, err := policyRows(ctx, db, query+filter, args...)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		row["customer_name"], row["product_name"] = nil, nil
		if gift {
			tiers, err := policyTiers(row)
			if err != nil {
				return nil, err
			}
			for _, tier := range tiers {
				tier["gift_product_name"] = nil
			}
		}
	}
	return rows, nil
}

func policyTiers(row Object) ([]Object, error) {
	var tiers []policyTier
	if err := Decode([]byte(Str(row["tiers_json"])), &tiers); err != nil {
		return nil, err
	}
	delete(row, "tiers_json")
	result := make([]Object, len(tiers))
	for index, tier := range tiers {
		value := Object{"buy_quantity": tier.BuyQuantity, "gift_product_id": tier.GiftProductID, "gift_quantity": tier.GiftQuantity, "label": tier.Label, "repeat": tier.Repeat, "max_uses": tier.MaxUses}
		if tier.Split != nil {
			value["split"] = tier.Split
		}
		result[index] = value
	}
	row["tiers"] = result
	return result, nil
}

func policyStoreRebate(ctx context.Context, db policyDB, rule policyRebateSave, actor string) (Object, error) {
	id, err := policyUpsertRebate(ctx, db, rule, actor, "manual")
	if err != nil {
		return nil, err
	}
	rows, err := policyRuleRows(ctx, db, false, "WHERE r.id=?", id)
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 {
		return nil, Fail(500, "返利规则写入后读回失败")
	}
	return rows[0], nil
}

func policyStoreGift(ctx context.Context, db policyDB, rule policyGiftSave, actor string) (Object, error) {
	id, err := policyUpsertGift(ctx, db, rule, actor, "manual")
	if err != nil {
		return nil, err
	}
	rows, err := policyRuleRows(ctx, db, true, "WHERE id=?", id)
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 {
		return nil, Fail(500, "搭赠规则写入后读回失败")
	}
	return rows[0], nil
}

func (service *policyService) saveRebate(writer http.ResponseWriter, req *http.Request, user Identity) error {
	rule := policyRebateSave{Enabled: true}
	if err := policyBody(req, &rule, policyStandard); err != nil {
		return err
	}
	if err := policyCheckRebate(&rule); err != nil {
		return err
	}
	var row Object
	err := service.write(req.Context(), func(db policyDB) error {
		var err error
		row, err = policyStoreRebate(req.Context(), db, rule, user.Username)
		return err
	})
	if err != nil {
		return err
	}
	service.names(req.Context(), []Object{row})
	return JSON(writer, 200, row)
}

func (service *policyService) saveGift(writer http.ResponseWriter, req *http.Request, user Identity) error {
	rule := policyGiftSave{Enabled: true}
	if err := policyBody(req, &rule, policyStrict); err != nil {
		return err
	}
	submitted := rule
	if err := policyCheckGift(&rule); err != nil {
		return err
	}
	var source *policyOptionSnapshot
	if policyGiftHasSplit(rule) && rule.Enabled {
		if catalog, ok := service.app.Catalog.(*catalogService); ok {
			var err error
			source, err = catalog.policyOptionsSnapshot(req.Context(), rule)
			if err != nil {
				return err
			}
		} else if err := policyCheckOptions(req.Context(), service.app, rule); err != nil {
			return err
		}
	}
	if err := service.checkGiftProducts(req.Context(), submitted, ""); err != nil {
		return err
	}
	var unlock func()
	if source != nil {
		var err error
		unlock, err = service.app.Catalog.(*catalogService).lockPolicySource(source)
		if err != nil {
			return err
		}
	}
	unlocked := false
	releaseSource := func() {
		if unlock != nil && !unlocked {
			unlocked = true
			unlock()
		}
	}
	defer releaseSource()
	var row Object
	err := service.write(req.Context(), func(db policyDB) error {
		if err := source.verify(); err != nil {
			return err
		}
		var err error
		row, err = policyStoreGift(req.Context(), db, rule, user.Username)
		if err == nil {
			err = source.verify()
		}
		return err
	})
	releaseSource()
	if err != nil {
		return err
	}
	service.names(req.Context(), []Object{row})
	return JSON(writer, 200, row)
}

func (service *policyService) listRebates(writer http.ResponseWriter, req *http.Request, user Identity) error {
	return service.listRules(writer, req, false, `ORDER BY CASE r.scope WHEN 'category' THEN 0 WHEN 'customer_all' THEN 1 ELSE 2 END,r.category,r.customer_id,r.product_id,r.type_id`)
}

func (service *policyService) listGifts(writer http.ResponseWriter, req *http.Request, user Identity) error {
	return service.listRules(writer, req, true, `ORDER BY CASE scope WHEN 'all' THEN 0 ELSE 1 END,customer_id,product_id`)
}

func (service *policyService) listRules(writer http.ResponseWriter, req *http.Request, gift bool, order string) error {
	query := queryValues(req)
	enabled := query.Get("enabled")
	if query.Has("enabled") && enabled != "true" && enabled != "false" {
		return Bad("启用状态无效")
	}
	rows, err := policyRuleRows(req.Context(), service.app.DB, gift, order)
	if err != nil {
		return err
	}
	service.names(req.Context(), rows)
	search := strings.ToLower(strings.TrimSpace(query.Get("search")))
	result := []Object{}
	for _, row := range rows {
		if query.Has("scope") && row["scope"] != query.Get("scope") || enabled != "" && row["enabled"] != (enabled == "true") {
			continue
		}
		text := fmt.Sprintf("%d %s %d %s", Int(row["customer_id"]), Str(row["customer_name"]), Int(row["product_id"]), Str(row["product_name"]))
		if gift {
			for _, tier := range Objects(row["tiers"]) {
				text += " " + Str(tier["label"]) + " " + Str(tier["gift_product_name"])
			}
		} else {
			text = Str(row["category"]) + " " + text + " " + Str(row["type_name"]) + " " + Str(row["scope"])
		}
		if strings.Contains(strings.ToLower(text), search) {
			result = append(result, row)
		}
	}
	return JSON(writer, 200, result)
}

type policyDirectory interface {
	ImportDirectory(context.Context, bool) ([]Object, []Object, string, error)
}

func (service *policyService) names(ctx context.Context, rows []Object) {
	catalog := service.app.Catalog
	if catalog == nil || len(rows) == 0 {
		return
	}
	customers, products := map[int64]any{}, map[int64]any{}
	if directory, ok := catalog.(policyDirectory); ok {
		clients, items, _, err := directory.ImportDirectory(ctx, false)
		if err == nil {
			for _, client := range clients {
				customers[Int(client["id"])] = client["name"]
			}
			for _, item := range items {
				products[Int(item["id"])] = item["name"]
			}
		}
	} else {
		var ids []int64
		var candidate int64
		for _, row := range rows {
			customerID := Int(row["customer_id"])
			if _, ok := customers[customerID]; !ok && customerID > 0 {
				customer, err := catalog.Customer(ctx, customerID, false)
				if err == nil && customer != nil {
					customers[customerID] = customer["name"]
					if candidate == 0 {
						candidate = customerID
					}
				}
			}
			if id := Int(row["product_id"]); id > 0 {
				ids = append(ids, id)
			}
			for _, tier := range Objects(row["tiers"]) {
				ids = append(ids, Int(tier["gift_product_id"]))
			}
		}
		slices.Sort(ids)
		if len(ids) > 0 {
			items, err := catalog.Products(ctx, candidate, slices.Compact(ids), false)
			if err == nil {
				for _, item := range items {
					products[Int(item["id"])] = item["name"]
				}
			}
		}
	}
	for _, row := range rows {
		row["customer_name"] = customers[Int(row["customer_id"])]
		row["product_name"] = products[Int(row["product_id"])]
		for _, tier := range Objects(row["tiers"]) {
			tier["gift_product_name"] = products[Int(tier["gift_product_id"])]
		}
	}
}
