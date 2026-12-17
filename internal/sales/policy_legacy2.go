package sales

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
)

func (service *policyService) product(writer http.ResponseWriter, req *http.Request, user Identity) error {
	ctx := req.Context()
	id, err := PathID(req, "product_id")
	if err != nil || !ValidID(id) {
		return Bad("请输入有效商品 ID")
	}
	var input struct {
		Enabled  bool         `json:"enabled"`
		StartsOn *string      `json:"starts_on"`
		EndsOn   *string      `json:"ends_on"`
		Tiers    []policyTier `json:"tiers"`
	}
	rule := policyGiftSave{Scope: "all", ProductID: id}
	if req.Method == "POST" {
		if err = policyBody(req, &input, policyStrict); err != nil {
			return err
		}
		if err = policyDates(&input.StartsOn, &input.EndsOn); err != nil {
			return err
		}
		for _, tier := range input.Tiers {
			if tier.Split != nil {
				return Bad("旧接口不支持拆分档位，请到「优惠与规则」中操作")
			}
			rule.Enabled, rule.StartsOn, rule.EndsOn, rule.Tiers = input.Enabled, input.StartsOn, input.EndsOn, input.Tiers
			submitted := rule
			if err := policyCheckGift(&rule); err != nil {
				return err
			}
			if err := service.checkGiftProducts(ctx, submitted, ""); err != nil {
				return err
			}
		}
	}
	err = service.write(ctx, func(db policyDB) error {
		if err := policyRequireNoSplit(ctx, db, "all", nil, id); err != nil {
			return err
		}
		if req.Method == "DELETE" {
			var ruleID int64
			err := db.QueryRowContext(ctx, "SELECT id FROM gift_rules_v2 WHERE scope='all' AND product_id=?", id).Scan(&ruleID)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			return policyDelete(ctx, db, "gift", ruleID, user.Username)
		}
		_, err := policyUpsertGift(ctx, db, rule, user.Username, "legacy")
		return err
	})
	if err != nil {
		return err
	}
	return NoContent(writer)
}

func policyLegacyGift(row Object, tier *policyTier) {
	row["gift_product_id"], row["buy_quantity"], row["gift_quantity"], row["label"], row["repeat_gift"], row["max_gift_uses"] = nil, nil, nil, nil, true, nil
	if tier != nil {
		row["gift_product_id"], row["buy_quantity"], row["gift_quantity"] = tier.GiftProductID, tier.BuyQuantity, tier.GiftQuantity
		row["label"], row["repeat_gift"], row["max_gift_uses"] = tier.Label, tier.Repeat, tier.MaxUses
	}
}

func (service *policyService) legacyList(writer http.ResponseWriter, req *http.Request, user Identity) error {
	rates, err := policyRows(req.Context(), service.app.DB, `SELECT customer_id,product_id,rebate_bps,per_unit_cents,enabled,starts_on,ends_on,updated_at
 FROM rebate_rules WHERE scope='customer_product' AND type_id=1 ORDER BY customer_id,product_id`)
	if err != nil {
		return err
	}
	gifts, err := policyRows(req.Context(), service.app.DB, `SELECT customer_id,product_id,no_auto_gift,tiers_json,enabled,starts_on,ends_on,updated_at
 FROM gift_rules_v2 WHERE scope='customer' ORDER BY customer_id,product_id`)
	if err != nil {
		return err
	}
	merged := map[[2]int64]Object{}
	key := func(row Object) [2]int64 { return [2]int64{Int(row["customer_id"]), Int(row["product_id"])} }
	for _, row := range rates {
		row["rebate_per_unit_cents"] = row["per_unit_cents"]
		delete(row, "per_unit_cents")
		policyLegacyGift(row, nil)
		merged[key(row)] = row
	}
	for _, gift := range gifts {
		var tiers []policyTier
		if err := Decode([]byte(Str(gift["tiers_json"])), &tiers); err != nil {
			return err
		}
		blocked := gift["no_auto_gift"] == true
		productID := Int(gift["product_id"])
		giftKey := key(gift)
		delete(gift, "no_auto_gift")
		delete(gift, "tiers_json")
		delete(gift, "product_id")
		row := merged[giftKey]
		if row == nil {
			row = gift
			row["product_id"] = productID
			row["rebate_bps"], row["rebate_per_unit_cents"] = 0, nil
			policyLegacyGift(row, nil)
			merged[giftKey] = row
		}
		if !blocked && len(tiers) > 0 {
			policyLegacyGift(row, &tiers[0])
		}
	}
	result := []Object{}
	for _, row := range merged {
		result = append(result, row)
	}
	slices.SortFunc(result, func(left, right Object) int {
		first, second := key(left), key(right)
		return slices.Compare(first[:], second[:])
	})
	return JSON(writer, 200, result)
}

type policyOldGift struct {
	ProductID   int64            `json:"product_id"`
	BuyQuantity int64            `json:"buy_quantity"`
	Quantity    int64            `json:"quantity"`
	Label       string           `json:"label"`
	Repeat      *bool            `json:"repeat"`
	MaxUses     *int64           `json:"max_uses"`
	Split       *json.RawMessage `json:"split"`
}

func (service *policyService) legacyRule(writer http.ResponseWriter, req *http.Request, user Identity) error {
	ctx := req.Context()
	customerID, productID, err := policyIDs(req)
	if err != nil {
		return err
	}
	input := struct {
		RebateBPS    int64          `json:"rebate_bps"`
		PerUnitCents *int64         `json:"rebate_per_unit_cents"`
		Gift         *policyOldGift `json:"gift"`
		Enabled      bool           `json:"enabled" policy:"default"`
		StartsOn     *string        `json:"starts_on"`
		EndsOn       *string        `json:"ends_on"`
	}{Enabled: true}
	var tier *policyTier
	if req.Method == "POST" {
		if err = policyBody(req, &input, policyStandard); err != nil {
			return err
		}
		if !ValidID(customerID) || !ValidID(productID) || input.RebateBPS < 0 || input.RebateBPS > 10000 {
			return Bad("请输入有效的智邦客户 ID、商品 ID 和 0% 至 100% 的返利比例")
		}
		if input.PerUnitCents != nil && (input.RebateBPS != 0 || !policyCents(*input.PerUnitCents)) {
			return Bad("每单位返利应为 0 至 10000 元，并且不能同时设置比例")
		}
		if err = policyDates(&input.StartsOn, &input.EndsOn); err != nil {
			return err
		}
		if gift := input.Gift; gift != nil {
			if gift.Split != nil {
				return Bad("旧接口不支持拆分档位，请到「优惠与规则」中操作")
			}
			tier = &policyTier{BuyQuantity: gift.BuyQuantity, GiftProductID: gift.ProductID, GiftQuantity: gift.Quantity, Label: gift.Label, Repeat: gift.Repeat == nil || *gift.Repeat, MaxUses: gift.MaxUses}
			if policyCheckTier(tier) != nil {
				return Bad("赠品 ID、买赠数量或规则名称无效")
			}
		}
	}
	err = service.write(ctx, func(db policyDB) error {
		if err := policyRequireNoSplit(ctx, db, "customer", &customerID, productID); err != nil {
			return err
		}
		if req.Method == "DELETE" {
			if _, err := db.ExecContext(ctx, "DELETE FROM gift_rules_v2 WHERE scope='customer' AND customer_id=? AND product_id=?", customerID, productID); err != nil {
				return err
			}
			_, err := db.ExecContext(ctx, "DELETE FROM rebate_rules WHERE scope='customer_product' AND customer_id=? AND product_id=? AND type_id=1", customerID, productID)
			return err
		}
		rebate := policyRebateSave{Scope: "customer_product", CustomerID: &customerID, ProductID: &productID, TypeID: 1, RateBPS: input.RebateBPS, PerUnitCents: input.PerUnitCents, Enabled: input.Enabled, StartsOn: input.StartsOn, EndsOn: input.EndsOn}
		if _, err := policyUpsertRebate(ctx, db, rebate, user.Username, "legacy"); err != nil {
			return err
		}
		gift := policyGiftSave{Scope: "customer", CustomerID: &customerID, ProductID: productID, NoAutoGift: tier == nil, Enabled: input.Enabled, StartsOn: input.StartsOn, EndsOn: input.EndsOn}
		if tier != nil {
			gift.Tiers = []policyTier{*tier}
		}
		_, err := policyUpsertGift(ctx, db, gift, user.Username, "legacy")
		return err
	})
	if err != nil {
		return err
	}
	if req.Method == "DELETE" {
		return NoContent(writer)
	}
	result := Object{"customer_id": customerID, "product_id": productID, "rebate_bps": input.RebateBPS, "rebate_per_unit_cents": input.PerUnitCents, "enabled": input.Enabled, "starts_on": nil, "ends_on": nil, "updated_at": Timestamp()}
	if input.StartsOn != nil {
		result["starts_on"] = *input.StartsOn
	}
	if input.EndsOn != nil {
		result["ends_on"] = *input.EndsOn
	}
	policyLegacyGift(result, tier)
	return JSON(writer, 200, result)
}
