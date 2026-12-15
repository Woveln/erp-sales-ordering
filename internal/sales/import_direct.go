package sales

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

func importWriteError(line uint64, err error) error {
	var api *APIError
	if errors.As(err, &api) && api.Status < 500 {
		return importRowError(line, api.Message)
	}
	return err
}

func (app *App) importDirect(writer http.ResponseWriter, req *http.Request, user Identity) error {
	var input struct {
		CSV *string `json:"csv"`
	}
	if err := Body(req, &input); err != nil {
		return err
	}
	if input.CSV == nil {
		return Fail(422, "缺少 CSV")
	}
	kind := req.PathValue("kind")
	if kind == "customer-policies" {
		return Missing("未知的政策导入类型")
	}
	columns, err := importColumns(kind)
	if err != nil {
		return err
	}
	rows, issues := importParse(*input.CSV, columns, false)
	if len(issues) > 0 {
		return importIssueError(issues[0])
	}
	ctx := req.Context()
	directory, _, unlock, err := importLoadDirectory(ctx, app, importLegacyNeedsDirectory(kind, rows), false)
	if err != nil {
		return err
	}
	defer unlock()
	tx, err := app.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	count := len(rows)
	switch kind {
	case "category", "rebate":
		err = importDirectRebates(ctx, tx, kind, rows, directory, user.Username)
	case "product":
		count, err = importDirectProducts(ctx, tx, rows, directory, user.Username)
	default:
		plan, buildErr := importBuildLegacyRulesPlan(ctx, tx, kind, rows, directory, false)
		if buildErr != nil {
			return buildErr
		}
		if len(plan.Issues) > 0 {
			return importIssueError(plan.Issues[0])
		}
		count = len(plan.Changes)
		err = plan.writeChanges(ctx, tx, user.Username, "")
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return JSON(writer, 200, Object{"count": count})
}

func importDirectRebates(ctx context.Context, tx *sql.Tx, kind string, rows []importCSVRow, directory *importDirectory, actor string) error {
	seen := map[string]bool{}
	for _, row := range rows {
		fields := row.Fields
		rule := policyRebateSave{Scope: kind, Enabled: true, TypeID: 1}
		var err error
		if kind == "category" {
			if seen[fields[0]] {
				return importRowError(row.Line, "客户类别重复")
			}
			seen[fields[0]] = true
			rule.Category = &fields[0]
			rule.RateBPS, err = importRowAmount(row, 1, "返利比例（%）", 10000)
			if err != nil {
				return err
			}
			rule.Enabled, rule.StartsOn, rule.EndsOn, err = importRowWindow(row, 2)
			if err != nil {
				return err
			}
			if !policyText(fields[0], 120) {
				return importRowError(row.Line, "请输入有效的客户类别标识和返利比例")
			}
		} else {
			actor = "legacy"
			rule.Scope = "customer_product"
			customer, _, message := directory.customerMatch(fields[0], fields[1])
			if message != "" {
				return importRowError(row.Line, message)
			}
			product, _, message := directory.productMatch(fields[2], fields[3])
			if message != "" {
				return importRowError(row.Line, message)
			}
			rule.CustomerID, rule.ProductID = &customer, &product
			rule.TypeID, err = policyTypeID(ctx, tx, fields[4])
			if err != nil {
				return importWriteError(row.Line, err)
			}
			switch fields[5] {
			case "成交额比例":
				rule.RateBPS, err = importRowAmount(row, 6, "返利比例（%）", 10000)
			case "销售单位定额":
				var amount int64
				amount, err = importRowAmount(row, 6, "每销售单位返利（元）", 1000000)
				rule.PerUnitCents = &amount
			default:
				return importRowError(row.Line, "返利方式请填写「成交额比例」或「销售单位定额」")
			}
			if err != nil {
				return err
			}
			key := fmt.Sprintf("%d:%d:%d", customer, product, rule.TypeID)
			if seen[key] {
				return importRowError(row.Line, "同一客户、商品、返利种类重复")
			}
			seen[key] = true
		}
		if _, err := policyUpsertRebate(ctx, tx, rule, actor, "legacy"); err != nil {
			return importWriteError(row.Line, err)
		}
	}
	return nil
}

func importDirectProducts(ctx context.Context, tx *sql.Tx, rows []importCSVRow, directory *importDirectory, actor string) (int, error) {
	groups := map[int64]*importGiftGroup{}
	ids := []int64{}
	for _, row := range rows {
		fields := row.Fields
		id, _, message := directory.productMatch(fields[0], fields[1])
		if message != "" {
			return 0, importRowError(row.Line, message)
		}
		enabled, start, end, err := importRowWindow(row, 9)
		if err != nil {
			return 0, err
		}
		tier := policyTier{Label: fields[6]}
		tier.Repeat, err = importRowBool(row, 7, "循环赠送", false)
		if err != nil {
			return 0, err
		}
		if !policyText(tier.Label, 120) {
			return 0, importRowError(row.Line, "规则名称必须为 1 至 120 个字符")
		}
		if fields[8] != "" {
			limit, err := importRowQuantity(row, 8, "单订单最多触发次数")
			if err != nil {
				return 0, err
			}
			if !tier.Repeat {
				return 0, importRowError(row.Line, "只有循环赠送可以填写单订单最多触发次数")
			}
			tier.MaxUses = &limit
		}
		tier.BuyQuantity, err = importRowQuantity(row, 2, "买入门槛")
		if err != nil {
			return 0, err
		}
		tier.GiftProductID, _, message = importLookupDirectory(fields[3], fields[4], "赠品商品名称", "商品", directory.productName, directory.productCode)
		if message != "" {
			return 0, importRowError(row.Line, message)
		}
		tier.GiftQuantity, err = importRowQuantity(row, 5, "赠送数量")
		if err != nil {
			return 0, err
		}
		group := groups[id]
		if group == nil {
			group = &importGiftGroup{lines: []uint64{row.Line}, rule: policyGiftSave{Scope: "all", ProductID: id, Enabled: enabled, StartsOn: start, EndsOn: end}}
			groups[id] = group
			ids = append(ids, id)
		} else if group.rule.Enabled != enabled || !importPtrEqual(group.rule.StartsOn, start) || !importPtrEqual(group.rule.EndsOn, end) {
			return 0, importRowError(row.Line, "同一销售商品的各档启用状态和生效区间必须一致")
		}
		if len(group.rule.Tiers) >= 25 || slices.ContainsFunc(group.rule.Tiers, func(other policyTier) bool { return other.BuyQuantity == tier.BuyQuantity }) {
			return 0, importRowError(row.Line, "同一商品最多 25 档，并且买入门槛不能重复")
		}
		group.rule.Tiers = append(group.rule.Tiers, tier)
	}
	slices.Sort(ids)
	for _, id := range ids {
		group := groups[id]
		if err := policyRequireNoSplit(ctx, tx, "all", nil, id); err != nil {
			return 0, importWriteError(group.lines[0], err)
		}
		if _, err := policyUpsertGift(ctx, tx, group.rule, actor, "legacy"); err != nil {
			return 0, importWriteError(group.lines[0], err)
		}
	}
	return len(ids), nil
}

const importFreightTemplate = "customer_code,customer_name,product_code,product_name,unit_name,unit_price\nC001,禾川商贸（模拟）,DEMO-001,荞麦窝窝头,箱,12.50\n"

func importFreightMatch(code, name, kind string, names, codes map[string][]int64) (int64, string) {
	id, problem, message := importLookupDirectory(code, name, kind+"名称", kind, names, codes)
	switch problem {
	case "directory_required":
		message = "请填写" + kind + "编号或" + kind + "名称"
	case "directory_mismatch":
		message = fmt.Sprintf("%s名称「%s」与编号「%s」指向不同%s，请核对档案", kind, name, code, kind)
	case "directory_ambiguous":
		message = strings.Replace(message, "请在智邦档案中核对编号", "请核对档案", 1)
		message = strings.Replace(message, "请改填"+kind+"编号", "请改填编号", 1)
	}
	return id, message
}

type freightImportRow struct {
	UnitID         *int64  `json:"unit_id"`
	UnitName       string  `json:"unit_name"`
	Line           uint64  `json:"line"`
	CustomerCode   string  `json:"customer_code"`
	CustomerName   *string `json:"customer_name"`
	ProductCode    string  `json:"product_code"`
	ProductName    *string `json:"product_name"`
	UnitPriceCents *int64  `json:"unit_price_cents"`
	Status         string  `json:"status,omitempty"`
	Message        *string `json:"message,omitempty"`
	revision       *int64
	existing       *int64
	cents          int64
	key            freightKey
}

func freightImportPayload(actor, content string, overwrite bool, rows []freightImportRow) []byte {
	out := make([]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, Object{"unit_id": row.UnitID, "unit_name": row.UnitName, "line": row.Line,
			"customer_code": row.CustomerCode, "customer_name": row.CustomerName, "product_code": row.ProductCode, "product_name": row.ProductName,
			"unit_price_cents": row.UnitPriceCents, "revision": row.revision, "existing": row.existing})
	}
	body, _ := json.Marshal([]any{"freight", actor, content, overwrite, out})
	return body
}
func freightImportToken(payload []byte) string {
	mac := hmac.New(sha256.New, importPreviewKey)
	mac.Write(payload)
	return hex.EncodeToString(mac.Sum(nil))
}
func verifyFreightToken(payload []byte, token string) error {
	expected, err := hex.DecodeString(token)
	if err != nil || len(token) != 64 || len(expected) != sha256.Size {
		return Bad("预检凭证无效，请重新预检")
	}
	actual, _ := hex.DecodeString(freightImportToken(payload))
	if !hmac.Equal(expected, actual) {
		return Conflict("预检后数据已发生变化，请重新预检")
	}
	return nil
}
func (app *App) readFreightImport(ctx context.Context, tx *sql.Tx, directory *importDirectory, input string, overwrite bool) ([]freightImportRow, error) {
	parsed, issues := importParse(input, strings.Split("customer_code,customer_name,product_code,product_name,unit_name,unit_price", ","), false)
	if len(issues) > 0 {
		return nil, importIssueError(issues[0])
	}
	result, seen := []freightImportRow{}, map[freightKey]uint64{}
	for _, row := range parsed {
		fields := row.Fields
		item := freightImportRow{Line: row.Line, UnitName: strings.TrimSpace(fields[4])}
		customer, message := importFreightMatch(fields[0], fields[1], "客户", directory.customerName, directory.customerCode)
		var product int64
		if message == "" {
			product, message = importFreightMatch(fields[2], fields[3], "商品", directory.productName, directory.productCode)
		}
		for index, id := range []int64{customer, product} {
			code, name := strings.TrimSpace(fields[index*2]), strings.TrimSpace(fields[index*2+1])
			var record Object
			if index == 0 {
				record = directory.customerByID[id]
			} else {
				record = directory.productByID[id]
			}
			if record != nil {
				if code == "" {
					code = Str(record["code"])
				}
				name = Str(record["name"])
			}
			item.CustomerCode = item.CustomerCode
			if index == 0 {
				item.CustomerCode = code
			} else {
				item.ProductCode = code
			}
			if name != "" {
				if index == 0 {
					item.CustomerName = &name
				} else {
					item.ProductName = &name
				}
			}
		}
		units, _ := importProductUnits(directory.productByID[product], false)
		if message == "" {
			var matches []int64
			for id, name := range units {
				if id > 0 && item.UnitName != "" && strings.TrimSpace(name) == item.UnitName {
					matches = append(matches, id)
				}
			}
			if len(matches) != 1 {
				message = "请填写该商品唯一匹配的销售单位名称"
			} else {
				item.UnitID = &matches[0]
				item.key = freightKey{customer, product, matches[0]}
			}
		}
		cents, ok := importDecimalHundredths(fields[5])
		if message == "" {
			if !ok || cents < 0 || cents > 1000000 {
				message = "每单位运费必须为 0 至 10000，最多两位小数"
			} else {
				item.UnitPriceCents, item.cents = &cents, cents
				if first, duplicate := seen[item.key]; duplicate {
					message = fmt.Sprintf("文件内重复：与第 %d 行指向同一条「客户 × 商品 × 销售单位」，请删掉重复行", first)
				} else {
					seen[item.key] = row.Line
				}
			}
		}
		item.Status = "error"
		item.Message = nil
		if message != "" {
			item.Message = &message
		} else {
			current, revision, err := item.key.baseline(ctx, tx)
			if err != nil {
				return nil, err
			}
			item.existing, item.revision = current, revision
			switch {
			case current == nil:
				item.Status = "new"
			case *current == cents:
				item.Status = "unchanged"
			case overwrite:
				item.Status = "update"
			default:
				item.Status = "conflict"
			}
		}
		result = append(result, item)
	}
	return result, nil
}
func (app *App) importFreight(confirm bool) Handler {
	return func(writer http.ResponseWriter, req *http.Request, user Identity) error {
		var input struct {
			Content      *string `json:"content"`
			Overwrite    bool    `json:"overwrite"`
			PreviewToken *string `json:"preview_token"`
		}
		if err := Body(req, &input); err != nil {
			return err
		}
		if input.Content == nil {
			return Fail(422, "缺少 CSV")
		}
		content := *input.Content
		ctx := req.Context()
		directory, _, unlock, err := importLoadDirectory(ctx, app, true, false)
		if err != nil {
			return err
		}
		defer unlock()
		tx, err := app.DB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		rows, err := app.readFreightImport(ctx, tx, directory, content, input.Overwrite)
		if err != nil {
			return err
		}
		summary := map[string]int{"total": len(rows), "new": 0, "update": 0, "unchanged": 0, "conflict": 0, "error": 0}
		problems := []Object{}
		for index := range rows {
			item := &rows[index]
			if item.Message == nil && item.existing != nil && *item.existing != item.cents {
				if input.Overwrite {
					item.Status = "update"
				} else {
					item.Status = "conflict"
					message := "已存在规则 " + reportMoney(*item.existing) + " 元，未勾选「覆盖已存在规则」将跳过"
					item.Message = &message
				}
			}
			if item.Status == "error" {
				problems = append(problems, Object{"line": item.Line, "message": *item.Message})
			}
			summary[item.Status]++
		}
		if !confirm {
			token := any(nil)
			if len(problems) == 0 {
				token = freightImportToken(freightImportPayload(user.Username, content, input.Overwrite, rows))
			}
			return JSON(writer, 200, Object{"rows": rows, "summary": summary, "preview_token": token})
		}
		if len(problems) > 0 {
			first := rows[0]
			for _, item := range rows {
				if item.Status == "error" {
					first = item
					break
				}
			}
			return Bad(fmt.Sprintf("第 %d 行：%s，整批未导入", first.Line, *first.Message))
		}
		if input.PreviewToken == nil {
			return Bad("请先预检运费文件")
		}
		if err := verifyFreightToken(freightImportPayload(user.Username, content, input.Overwrite, rows), *input.PreviewToken); err != nil {
			return err
		}
		for _, item := range rows {
			if item.Status == "new" || item.Status == "update" {
				if _, err := item.key.save(ctx, tx, item.cents); err != nil {
					return err
				}
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		return JSON(writer, 200, Object{"created": summary["new"], "updated": summary["update"], "skipped": summary["unchanged"] + summary["conflict"], "errors": problems})
	}
}
