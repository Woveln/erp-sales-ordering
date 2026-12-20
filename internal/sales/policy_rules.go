package sales

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type policyDB interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type policyGiftSplit = GiftSplit

type policyTier struct {
	BuyQuantity   int64             `json:"buy_quantity"`
	GiftProductID int64             `json:"gift_product_id"`
	GiftQuantity  int64             `json:"gift_quantity"`
	Label         string            `json:"label"`
	Repeat        bool              `json:"repeat" policy:"default"`
	MaxUses       *int64            `json:"max_uses"`
	BuyUnitID     *int64            `json:"-"`
	GiftUnitID    *int64            `json:"-"`
	Split         []policyGiftSplit `json:"split,omitempty" policy:"optional"`
}

type policyRebateSave struct {
	Scope        string  `json:"scope"`
	Category     *string `json:"category"`
	CustomerID   *int64  `json:"customer_id"`
	ProductID    *int64  `json:"product_id"`
	UnitID       *int64  `json:"-"`
	TypeID       int64   `json:"type_id"`
	RateBPS      int64   `json:"rate_bps"`
	PerUnitCents *int64  `json:"per_unit_cents"`
	Enabled      bool    `json:"enabled" policy:"default"`
	StartsOn     *string `json:"starts_on"`
	EndsOn       *string `json:"ends_on"`
}

type policyGiftSave struct {
	Scope      string       `json:"scope"`
	CustomerID *int64       `json:"customer_id"`
	ProductID  int64        `json:"product_id"`
	NoAutoGift bool         `json:"no_auto_gift" policy:"default"`
	Enabled    bool         `json:"enabled" policy:"default"`
	StartsOn   *string      `json:"starts_on"`
	EndsOn     *string      `json:"ends_on"`
	Tiers      []policyTier `json:"tiers" policy:"default"`
}

func policyValue[Value any](ptr *Value) Value {
	if ptr != nil {
		return *ptr
	}
	var zero Value
	return zero
}

func policyText(value string, limit int) bool {
	return value != "" && utf8.RuneCountInString(value) <= limit && strings.IndexFunc(value, unicode.IsControl) < 0
}

func policyCents(amount int64) bool { return amount >= 0 && amount <= 1_000_000 }

func policyDates(start, end **string) error {
	for index, field := range []**string{start, end} {
		if *field == nil {
			continue
		}
		value := strings.TrimSpace(**field)
		if value == "" {
			*field = nil
			continue
		}
		if _, err := time.Parse(time.DateOnly, value); err != nil {
			return Bad([]string{"生效日期", "截止日期"}[index] + "须为 YYYY-MM-DD 格式的有效日期")
		}
		*field = &value
	}
	if *start != nil && *end != nil && **start > **end {
		return Bad("生效日期不能晚于截止日期")
	}
	return nil
}

func policyCheckRebate(rule *policyRebateSave) error {
	category := strings.TrimSpace(policyValue(rule.Category))
	valid := false
	switch rule.Scope {
	case "category":
		valid = policyText(category, 120) && rule.CustomerID == nil && rule.ProductID == nil
		rule.Category = &category
	case "customer_all":
		valid = category == "" && ValidID(policyValue(rule.CustomerID)) && rule.ProductID == nil
		rule.Category = nil
	case "customer_product":
		valid = category == "" && ValidID(policyValue(rule.CustomerID)) && ValidID(policyValue(rule.ProductID))
		rule.Category = nil
	}
	if !valid {
		return Bad("返利规则的适用范围与客户/商品/类别不匹配")
	}
	if rule.UnitID != nil {
		return Bad("规则不再接受单位字段，请重新填写主单位规则")
	}
	if rule.RateBPS < 0 || rule.RateBPS > 10000 {
		return Bad("返利比例应为 0% 至 100%")
	}
	if rule.PerUnitCents != nil && (rule.RateBPS != 0 || !policyCents(*rule.PerUnitCents)) {
		return Bad("每单位返利应为 0 至 10000 元，并且不能同时设置比例")
	}
	if rule.Scope != "customer_product" && (rule.TypeID != 1 || rule.PerUnitCents != nil) {
		return Bad("客户类别和客户全部商品只支持正常返利的成交额比例")
	}
	return policyDates(&rule.StartsOn, &rule.EndsOn)
}

func policyCheckTier(tier *policyTier) error {
	tier.Label = strings.TrimSpace(tier.Label)
	validQuantity := func(value int64) bool { return value > 0 && value <= 100000 }
	if !ValidID(tier.GiftProductID) || !validQuantity(tier.BuyQuantity) || tier.GiftQuantity < 0 || tier.GiftQuantity > 100000 ||
		tier.MaxUses != nil && (!tier.Repeat || !validQuantity(*tier.MaxUses)) || !policyText(tier.Label, 120) ||
		tier.BuyUnitID != nil || tier.GiftUnitID != nil {
		return Bad("档位数量、赠品、名称或上限无效")
	}
	if tier.Split == nil {
		if !validQuantity(tier.GiftQuantity) {
			return Bad("赠送数量须为 1 到 100000 的整数")
		}
		return nil
	}
	if len(tier.Split) < 1 || len(tier.Split) > 10 {
		return Bad("赠品段明细须为 1 至 10 段")
	}
	var total int64
	for index := range tier.Split {
		segment := &tier.Split[index]
		if strings.IndexFunc(segment.BusinessType, unicode.IsControl) >= 0 {
			return Bad("拆分档位每段业务类型不含控制字符，请重新选择")
		}
		segment.BusinessType = strings.TrimSpace(segment.BusinessType)
		if !validQuantity(segment.Quantity) || !policyText(segment.BusinessType, 50) {
			return Bad("拆分档位每段数量须为正整数，业务类型须为 1 至 50 字且不含控制字符")
		}
		total += segment.Quantity
	}
	if !validQuantity(total) {
		return Bad("赠送段数量合计须为 1 到 100000 的整数")
	}
	if len(tier.Split) == 1 && tier.Split[0].BusinessType == "赠送" {
		if tier.GiftQuantity > 0 && tier.GiftQuantity != total {
			return Bad("旧赠送数量与段明细数量不一致，请核对后保存")
		}
		tier.GiftQuantity = total
		tier.Split = nil
		return nil
	}
	if tier.GiftQuantity > 0 && tier.GiftQuantity != total {
		return Bad("旧赠送数量与段明细数量不一致，请核对后保存")
	}
	tier.GiftQuantity = total
	return nil
}

func policyCheckGiftTiers(noAutoGift bool, tiers []policyTier) ([]policyTier, error) {
	if noAutoGift && len(tiers) > 0 {
		return tiers, Bad("选择不自动搭赠时不能设置档位")
	}
	if !noAutoGift && len(tiers) == 0 {
		return tiers, Bad("启用自动搭赠时需设置 1 至 25 个档位")
	}
	if len(tiers) > 25 {
		return tiers, Bad("同一商品最多 25 个搭赠档位")
	}
	if tiers == nil {
		tiers = []policyTier{}
	}
	tiers = slices.Clone(tiers)
	slices.SortStableFunc(tiers, func(left, right policyTier) int {
		return slices.Compare([]int64{left.BuyQuantity}, []int64{right.BuyQuantity})
	})
	var last [2]int64
	for index := range tiers {
		tier := &tiers[index]
		if err := policyCheckTier(tier); err != nil {
			return tiers, err
		}
		key := [2]int64{policyValue(tier.BuyUnitID), tier.BuyQuantity}
		if key == last {
			return tiers, Bad("同一单位下买入门槛不能重复")
		}
		last = key
	}
	return tiers, nil
}

func policyCheckGift(rule *policyGiftSave) error {
	if !(rule.Scope == "all" && rule.CustomerID == nil || rule.Scope == "customer" && ValidID(policyValue(rule.CustomerID))) {
		return Bad("搭赠规则的适用范围与客户不匹配")
	}
	if !ValidID(rule.ProductID) {
		return Bad("请输入有效的销售商品 ID")
	}
	tiers, err := policyCheckGiftTiers(rule.NoAutoGift, rule.Tiers)
	if err != nil {
		return err
	}
	rule.Tiers = tiers
	return policyDates(&rule.StartsOn, &rule.EndsOn)
}

func (service *policyService) checkGiftProducts(ctx context.Context, rule policyGiftSave, prefix string) error {
	if !rule.Enabled || len(rule.Tiers) == 0 {
		return nil
	}
	if service.app.Catalog == nil {
		return Bad("商品档案服务未就绪")
	}
	ids := make([]int64, 0, len(rule.Tiers))
	first := map[int64]int{}
	for index, tier := range rule.Tiers {
		if _, exists := first[tier.GiftProductID]; !exists {
			first[tier.GiftProductID] = index
			ids = append(ids, tier.GiftProductID)
		}
	}
	products, err := service.app.Catalog.Products(ctx, policyValue(rule.CustomerID), ids, true)
	if err != nil {
		return err
	}
	byID := map[int64]Object{}
	for _, product := range products {
		byID[Int(product["id"])] = product
	}
	for _, id := range ids {
		index := first[id]
		product := byID[id]
		reason := "智邦商品档案不存在或不可见"
		if product != nil {
			_, err := service.app.purchaseMainGroup(ctx, product)
			if err == nil {
				continue
			}
			var api *APIError
			if !errors.As(err, &api) || api.Status >= 500 {
				return err
			}
			reason = api.Message
		}
		return policyAt(Bad(fmt.Sprintf("第 %d 档赠品（ID %d）无法使用：%s", index+1, id, reason)), fmt.Sprintf("%stiers[%d].gift_product_id", prefix, index))
	}
	return nil
}

func policyCheckOptions(ctx context.Context, app *App, rule policyGiftSave) error {
	if source, ok := app.Catalog.(*catalogService); ok {
		captured, err := source.policyOptionsSnapshot(ctx, rule)
		if err != nil {
			return err
		}
		unlock, err := source.lockPolicySource(captured)
		if err != nil {
			return err
		}
		unlock()
		return nil
	}
	var response Object
	if app.Catalog != nil {
		response = app.Catalog.BusinessTypes(ctx, false)
	}
	return policyCheckOptionsResponse(rule, response, false)
}

func policyGiftHasSplit(rule policyGiftSave) bool {
	for _, tier := range rule.Tiers {
		if len(tier.Split) > 0 {
			return true
		}
	}
	return false
}

func policyCheckOptionsResponse(rule policyGiftSave, response Object, strict bool) error {
	if !rule.Enabled {
		return nil
	}
	var available map[string]bool
	for _, tier := range rule.Tiers {
		for _, segment := range tier.Split {
			if available == nil {
				available = map[string]bool{}
				for _, option := range Objects(response["options"]) {
					available[Str(option["value"])] = true
				}
				if response["degraded"] == true || strict && response["stale"] == true || len(available) == 0 {
					return Bad("当前无法校验拆分业务类型选项，选项服务暂不可用，请稍后重试后再启用拆分档位")
				}
			}
			if !available[segment.BusinessType] {
				return Bad(fmt.Sprintf("拆分业务类型「%s」不在智邦当前可选项内，请修正后重试或停用该规则", segment.BusinessType))
			}
		}
	}
	return nil
}

func policyTypeID(ctx context.Context, db policyDB, name string) (int64, error) {
	var id int64
	err := db.QueryRowContext(ctx, "SELECT id FROM rebate_types WHERE name=?", strings.TrimSpace(name)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, Bad("返利种类不存在")
	}
	return id, err
}

func policyAudit(ctx context.Context, db policyDB, kind string, id, version int64, action string, payload any, actor string) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO rule_audit(kind,rule_id,version,action,payload,actor,created_at) VALUES(?,?,?,?,?,?,?)`, kind, id, version, action, string(data), actor, Timestamp())
	return err
}

func policyUpsertRebate(ctx context.Context, db policyDB, rule policyRebateSave, actor, source string) (int64, error) {
	if err := policyCheckRebate(&rule); err != nil {
		return 0, err
	}
	var id, version int64
	err := db.QueryRowContext(ctx, "SELECT id FROM rebate_types WHERE id=?", rule.TypeID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, Bad("返利种类不存在")
	}
	if err != nil {
		return 0, err
	}
	err = db.QueryRowContext(ctx, `INSERT INTO rebate_rules(scope,category,customer_id,product_id,type_id,rate_bps,per_unit_cents,
  enabled,starts_on,ends_on,version,source,updated_by,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,1,?,?,?)
  ON CONFLICT DO UPDATE SET rate_bps=excluded.rate_bps,per_unit_cents=excluded.per_unit_cents,
  enabled=excluded.enabled,starts_on=excluded.starts_on,ends_on=excluded.ends_on,version=version+1,
  source=excluded.source,updated_by=excluded.updated_by,updated_at=excluded.updated_at RETURNING id,version`,
		rule.Scope, rule.Category, rule.CustomerID, rule.ProductID, rule.TypeID, rule.RateBPS, rule.PerUnitCents,
		rule.Enabled, rule.StartsOn, rule.EndsOn, source, actor, Timestamp()).Scan(&id, &version)
	if err != nil {
		return 0, err
	}
	return id, policyAudit(ctx, db, "rebate", id, version, "save", rule, actor)
}

func policyUpsertGift(ctx context.Context, db policyDB, rule policyGiftSave, actor, source string) (int64, error) {
	if err := policyCheckGift(&rule); err != nil {
		return 0, err
	}
	tiers, err := json.Marshal(rule.Tiers)
	if err != nil {
		return 0, err
	}
	var id, version int64
	err = db.QueryRowContext(ctx, `INSERT INTO gift_rules_v2(scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,
  starts_on,ends_on,version,source,updated_by,updated_at) VALUES(?,?,?,?,?,?,?,?,1,?,?,?)
  ON CONFLICT DO UPDATE SET no_auto_gift=excluded.no_auto_gift,tiers_json=excluded.tiers_json,
  enabled=excluded.enabled,starts_on=excluded.starts_on,ends_on=excluded.ends_on,version=version+1,
  source=excluded.source,updated_by=excluded.updated_by,updated_at=excluded.updated_at RETURNING id,version`,
		rule.Scope, rule.CustomerID, rule.ProductID, rule.NoAutoGift, string(tiers), rule.Enabled, rule.StartsOn, rule.EndsOn, source, actor, Timestamp()).Scan(&id, &version)
	if err != nil {
		return 0, err
	}
	return id, policyAudit(ctx, db, "gift", id, version, "save", rule, actor)
}

func policyDelete(ctx context.Context, db policyDB, kind string, id int64, actor string) error {
	query, label := "DELETE FROM rebate_rules WHERE id=? RETURNING scope,version", "返利"
	if kind == "gift" {
		query, label = "DELETE FROM gift_rules_v2 WHERE id=? RETURNING scope,version", "搭赠"
	}
	var scope string
	var version int64
	err := db.QueryRowContext(ctx, query, id).Scan(&scope, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return Missing(label + "规则不存在")
	}
	if err != nil {
		return err
	}
	return policyAudit(ctx, db, kind, id, version, "delete", Object{"scope": scope}, actor)
}
