package sales

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
)

type policyStamp struct {
	ID        int64  `json:"id"`
	Version   int64  `json:"version"`
	UpdatedAt string `json:"updated_at"`
}

type policyRebateOp struct {
	TypeID   int64        `json:"type_id"`
	UnitID   *int64       `json:"-"`
	Op       string       `json:"op"`
	Expected *policyStamp `json:"expected" policy:"required"`
	Value    *struct {
		RateBPS      int64   `json:"rate_bps"`
		PerUnitCents *int64  `json:"per_unit_cents"`
		Enabled      bool    `json:"enabled"`
		StartsOn     *string `json:"starts_on"`
		EndsOn       *string `json:"ends_on"`
	} `json:"value"`
	rule policyRebateSave `json:"-"`
}

type policyGiftOp struct {
	Op       string       `json:"op"`
	Expected *policyStamp `json:"expected" policy:"required"`
	Value    *struct {
		NoAutoGift bool         `json:"no_auto_gift"`
		Enabled    bool         `json:"enabled"`
		StartsOn   *string      `json:"starts_on"`
		EndsOn     *string      `json:"ends_on"`
		Tiers      []policyTier `json:"tiers"`
	} `json:"value"`
	rule policyGiftSave `json:"-"`
}

type policyCustomer struct {
	ProductID *int64           `json:"product_id" policy:"required"`
	Rebates   []policyRebateOp `json:"rebates" policy:"default"`
	Gift      *policyGiftOp    `json:"gift"`
	Freights  []struct {
		UnitID           int64  `json:"-"`
		ExpectedRevision *int64 `json:"expected_revision" policy:"required"`
		ExpectedCents    *int64 `json:"expected_unit_cents" policy:"required"`
		UnitCents        int64  `json:"unit_cents"`
	} `json:"freights" policy:"default"`
	Remark *struct {
		Expected *string `json:"expected_version" policy:"required"`
		Text     *string `json:"text" policy:"required"`
	} `json:"remark"`
}

func policyCheckOp(kind, op string, expected *policyStamp, hasValue bool) error {
	switch op {
	case "save":
		if !hasValue {
			return Bad("保存" + kind + "规则须提供规则内容")
		}
	case "delete":
		if hasValue {
			return Bad("删除" + kind + "规则不能同时提交规则内容")
		}
		if expected == nil {
			return Bad("删除" + kind + "规则须提供已读基线版本")
		}
	default:
		return Bad("请求体格式不正确，请核对字段名称与数据类型后重试")
	}
	if expected != nil && (!ValidID(expected.ID) || expected.Version < 1 || strings.TrimSpace(expected.UpdatedAt) == "" || !policyText(expected.UpdatedAt, 64)) {
		return Bad("基线版本无效，请重新读取后再保存")
	}
	return nil
}

var policyUUID = regexp.MustCompile(`(?i)^(?:[a-f0-9]{32}|(?:urn:uuid:)?[a-f0-9]{8}-(?:[a-f0-9]{4}-){3}[a-f0-9]{12}|\{[a-f0-9]{8}-(?:[a-f0-9]{4}-){3}[a-f0-9]{12}\})$`)

func (input *policyCustomer) prepare(customerID int64) error {
	if input.ProductID != nil && !ValidID(*input.ProductID) {
		return policyAt(Bad("请输入有效的销售商品 ID"), "product_id")
	}
	if len(input.Rebates) == 0 && input.Gift == nil && len(input.Freights) == 0 && input.Remark == nil {
		return Bad("请至少提交一项规则修改")
	}
	scope := "customer_product"
	if input.ProductID == nil {
		scope = "customer_all"
		if input.Gift != nil {
			return policyAt(Bad("客户全部商品范围不支持搭赠，请先选择商品"), "gift")
		}
		if len(input.Freights) > 0 {
			return policyAt(Bad("客户全部商品范围不支持运费，请先选择商品"), "freight")
		}
		if input.Remark != nil {
			return policyAt(Bad("客户商品备注须指定商品"), "remark")
		}
		for index, op := range input.Rebates {
			if op.TypeID != 1 || op.UnitID != nil {
				return policyAt(Bad("客户全部商品只支持正常返利"), fmt.Sprintf("rebates.%d", index))
			}
		}
	}
	seen := map[[2]int64]bool{}
	for index := range input.Rebates {
		op := &input.Rebates[index]
		path := fmt.Sprintf("rebates.%d", index)
		if !ValidID(op.TypeID) || op.UnitID != nil && *op.UnitID <= 0 {
			return policyAt(Bad("返利种类无效"), path)
		}
		key := [2]int64{op.TypeID, policyValue(op.UnitID)}
		if seen[key] {
			return policyAt(Bad("同一返利种类只能提交一次"), path)
		}
		seen[key] = true
		if err := policyCheckOp("返利", op.Op, op.Expected, op.Value != nil); err != nil {
			return policyAt(err, path)
		}
		op.rule = policyRebateSave{Scope: scope, CustomerID: &customerID, ProductID: input.ProductID, TypeID: op.TypeID, UnitID: op.UnitID}
		if value := op.Value; value != nil {
			op.rule.RateBPS, op.rule.PerUnitCents, op.rule.Enabled = value.RateBPS, value.PerUnitCents, value.Enabled
			op.rule.StartsOn, op.rule.EndsOn = value.StartsOn, value.EndsOn
			if err := policyCheckRebate(&op.rule); err != nil {
				return policyAt(err, path)
			}
		}
	}
	if gift := input.Gift; gift != nil {
		if err := policyCheckOp("搭赠", gift.Op, gift.Expected, gift.Value != nil); err != nil {
			return policyAt(err, "gift")
		}
		if value := gift.Value; value != nil {
			gift.rule = policyGiftSave{Scope: "customer", ProductID: *input.ProductID, CustomerID: &customerID, NoAutoGift: value.NoAutoGift, Enabled: value.Enabled, StartsOn: value.StartsOn, EndsOn: value.EndsOn, Tiers: value.Tiers}
			if err := policyCheckGift(&gift.rule); err != nil {
				return policyAt(err, "gift")
			}
		}
	}
	if len(input.Freights) > 1 {
		return policyAt(Bad("同一客户商品只能提交一条运费规则"), "freights")
	}
	for index := range input.Freights {
		freight := &input.Freights[index]
		path := fmt.Sprintf("freights.%d", index)
		if freight.ExpectedRevision != nil && *freight.ExpectedRevision <= 0 || (freight.ExpectedRevision != nil) != (freight.ExpectedCents != nil) {
			return policyAt(Bad("运费基线版本无效"), path)
		}
		if freight.ExpectedCents != nil && !policyCents(*freight.ExpectedCents) {
			return policyAt(Bad("每单位运费基线须为 0 至 10000 元"), path)
		}
		if !policyCents(freight.UnitCents) {
			return policyAt(Bad("每单位运费须为 0 至 10000 元"), path)
		}
	}

	if remark := input.Remark; remark != nil {
		if remark.Expected != nil && !policyUUID.MatchString(*remark.Expected) {
			return policyAt(Bad("备注基线版本无效，请重新读取后再保存"), "remark")
		}
		text := strings.TrimFunc(policyValue(remark.Text), func(char rune) bool { return char == '\ufeff' || unicode.IsSpace(char) && char != '\u0085' })
		if len(utf16.Encode([]rune(text))) > 200 || strings.IndexFunc(text, func(char rune) bool { return unicode.IsControl(char) && !strings.ContainsRune("\n\r\t", char) }) >= 0 {
			return policyAt(Bad("客户商品备注不可超过 200 字或包含无效控制字符"), "remark")
		}
		if text == "" {
			remark.Text = nil
		} else {
			remark.Text = &text
		}
	}
	return nil
}

func policySame[Value comparable](left, right *Value) bool {
	return left == right || left != nil && right != nil && *left == *right
}

func policyCheckStamp(row *sql.Row, expected *policyStamp, path, kind string) error {
	current := &policyStamp{}
	err := row.Scan(&current.ID, &current.Version, &current.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		current = nil
	} else if err != nil {
		return err
	}
	if !policySame(current, expected) {
		return policyAt(Conflict(kind+"规则已被其他操作修改，请重新读取后再保存"), path)
	}
	return nil
}

func (input *policyCustomer) verify(ctx context.Context, db policyDB, customerID int64) error {
	for index, op := range input.Rebates {
		row := db.QueryRowContext(ctx, `SELECT id,version,updated_at FROM rebate_rules WHERE scope=? AND customer_id=? AND product_id IS ? AND type_id=?`, op.rule.Scope, customerID, input.ProductID, op.TypeID)
		if err := policyCheckStamp(row, op.Expected, fmt.Sprintf("rebates.%d", index), "返利"); err != nil {
			return err
		}
	}
	if gift := input.Gift; gift != nil {
		row := db.QueryRowContext(ctx, `SELECT id,version,updated_at FROM gift_rules_v2 WHERE scope='customer' AND customer_id=? AND product_id=?`, customerID, input.ProductID)
		if err := policyCheckStamp(row, gift.Expected, "gift", "搭赠"); err != nil {
			return err
		}
	}
	for index, freight := range input.Freights {
		key := freightKey{customerID, *input.ProductID, freight.UnitID}
		current, revision, err := key.current(ctx, db)
		if err != nil {
			return err
		}
		if !policySame(revision, freight.ExpectedRevision) || !policySame(current, freight.ExpectedCents) {
			return policyAt(Conflict("运费规则已被其他操作修改，请重新读取后再保存"), fmt.Sprintf("freights.%d", index))
		}
	}

	if remark := input.Remark; remark != nil {
		var current *string
		err := db.QueryRowContext(ctx, "SELECT version FROM customer_product_remarks WHERE customer_id=? AND product_id=?", customerID, input.ProductID).Scan(&current)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if !policySame(current, remark.Expected) {
			return policyAt(Conflict("客户商品备注已被其他操作修改，请重新读取后再保存"), "remark")
		}
	}
	return nil
}

func (input *policyCustomer) apply(ctx context.Context, db policyDB, customerID int64, actor string) (Object, error) {
	if err := input.verify(ctx, db, customerID); err != nil {
		return nil, err
	}
	rebates := []Object{}
	result := Object{"customer_id": customerID, "product_id": input.ProductID}
	for index, op := range input.Rebates {
		var rule Object
		var err error
		if op.Op == "delete" {
			err = policyDelete(ctx, db, "rebate", op.Expected.ID, actor)
		} else {
			rule, err = policyStoreRebate(ctx, db, op.rule, actor)
		}
		if err != nil {
			return nil, policyAt(err, fmt.Sprintf("rebates.%d", index))
		}
		rebates = append(rebates, Object{"type_id": op.TypeID, "rule": rule})
	}
	result["rebates"] = rebates
	if gift := input.Gift; gift != nil {
		var rule Object
		var err error
		if gift.Op == "delete" {
			err = policyDelete(ctx, db, "gift", gift.Expected.ID, actor)
		} else {
			rule, err = policyStoreGift(ctx, db, gift.rule, actor)
		}
		if err != nil {
			return nil, policyAt(err, "gift")
		}
		result["gift"] = rule
	}
	freights := []Object{}
	for index, freight := range input.Freights {
		key := freightKey{customerID, *input.ProductID, freight.UnitID}
		row, err := key.save(ctx, db, freight.UnitCents)
		if err != nil {
			return nil, policyAt(err, fmt.Sprintf("freights.%d", index))
		}
		freights = append(freights, row)
	}
	if len(input.Freights) > 0 {
		result["freights"] = freights
	}
	if remark := input.Remark; remark != nil {
		result["remark"] = nil
		if remark.Text == nil {
			if _, err := db.ExecContext(ctx, "DELETE FROM customer_product_remarks WHERE customer_id=? AND product_id=?", customerID, input.ProductID); err != nil {
				return nil, policyAt(err, "remark")
			}
		} else {
			rows, err := policyRows(ctx, db, `INSERT INTO customer_product_remarks(customer_id,product_id,remark,version) VALUES(?,?,?,?)
   ON CONFLICT(customer_id,product_id) DO UPDATE SET remark=excluded.remark,version=excluded.version RETURNING customer_id,product_id,remark,version`, customerID, input.ProductID, remark.Text, UUID())
			if err != nil {
				return nil, policyAt(err, "remark")
			}
			if len(rows) != 1 {
				return nil, policyAt(Fail(500, "客户商品备注写入后读回失败"), "remark")
			}
			result["remark"] = rows[0]
		}
	}
	return result, nil
}

func policyCustomerID(req *http.Request) (int64, error) {
	id, err := PathID(req, "customer_id")
	if err != nil {
		return 0, Bad("客户 ID 无效，请重新选择客户")
	}
	if !ValidID(id) {
		return 0, Bad("请选择有效的智邦客户")
	}
	return id, nil
}

func (service *policyService) saveCustomer(writer http.ResponseWriter, req *http.Request, user Identity) error {
	ctx := req.Context()
	var input policyCustomer
	if err := policyBody(req, &input, policyCombined); err != nil {
		return err
	}
	customerID, err := policyCustomerID(req)
	if err != nil {
		return err
	}
	if err = input.prepare(customerID); err != nil {
		return err
	}
	var source *policyOptionSnapshot
	if input.Gift != nil && input.Gift.Op == "save" && input.Gift.rule.Enabled && policyGiftHasSplit(input.Gift.rule) {
		if catalog, ok := service.app.Catalog.(*catalogService); ok {
			source, err = catalog.policyOptionsSnapshot(ctx, input.Gift.rule)
		} else {
			err = policyCheckOptions(ctx, service.app, input.Gift.rule)
		}
		if err != nil {
			return policyAt(err, "gift")
		}
	}
	if input.Gift != nil && input.Gift.Op == "save" {
		rule := input.Gift.rule
		rule.Tiers = input.Gift.Value.Tiers
		if err := service.checkGiftProducts(ctx, rule, "gift.value."); err != nil {
			return err
		}
	}
	if len(input.Freights) > 0 {
		directory, unlock, err := loadPolicyDirectory(ctx, service.app, customerID, *input.ProductID)
		if err != nil {
			return err
		}
		for index, freight := range input.Freights {
			if err := (freightKey{customerID, *input.ProductID, freight.UnitID}).validate(directory); err != nil {
				unlock()
				return policyAt(err, fmt.Sprintf("freights.%d", index))
			}
		}
		unlock()
	}
	var sourceUnlock func()
	if source != nil {
		sourceUnlock, err = service.app.Catalog.(*catalogService).lockPolicySource(source)
		if err != nil {
			return policyAt(err, "gift")
		}
	}
	unlocked := false
	releaseSource := func() {
		if sourceUnlock != nil && !unlocked {
			unlocked = true
			sourceUnlock()
		}
	}
	defer releaseSource()
	var result Object
	err = service.write(ctx, func(db policyDB) error {
		if err := source.verify(); err != nil {
			return policyAt(err, "gift")
		}
		var err error
		result, err = input.apply(ctx, db, customerID, user.Username)
		if err == nil {
			err = source.verify()
		}
		return err
	})
	releaseSource()
	if err != nil {
		return err
	}
	return JSON(writer, 200, result)
}

func (service *policyService) remarks(writer http.ResponseWriter, req *http.Request, user Identity) error {
	customerID, err := policyCustomerID(req)
	if err != nil {
		return err
	}
	var productID *int64
	if values, ok := req.URL.Query()["product_id"]; ok {
		id, err := strconv.ParseInt(values[0], 10, 64)
		if len(values) != 1 || err != nil || !ValidID(id) {
			return policyAt(Bad("商品 ID 无效"), "product_id")
		}
		productID = &id
	}
	rows, err := policyRows(req.Context(), service.app.DB, `SELECT customer_id,product_id,remark,version FROM customer_product_remarks WHERE customer_id=? AND (? IS NULL OR product_id=?) ORDER BY product_id`, customerID, productID, productID)
	if err != nil {
		return err
	}
	return JSON(writer, 200, rows)
}
