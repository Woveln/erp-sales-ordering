package sales

import (
	"context"
	"database/sql"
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

const importFreightTemplate = "customer_code,customer_name,product_code,product_name,unit_price\nC001,禾川商贸（模拟）,DEMO-001,荞麦窝窝头,12.50\n"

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

func (app *App) importFreight(confirm bool) Handler {
	return func(writer http.ResponseWriter, req *http.Request, user Identity) error {
		var input struct {
			Content   *string `json:"content"`
			Overwrite bool    `json:"overwrite"`
		}
		if err := Body(req, &input); err != nil {
			return err
		}
		if input.Content == nil {
			return Fail(422, "缺少 CSV")
		}
		rows, issues := importParse(*input.Content, strings.Split("customer_code,customer_name,product_code,product_name,unit_price", ","), false)
		if len(issues) > 0 {
			return importIssueError(issues[0])
		}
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
		summary := map[string]int{"total": len(rows), "new": 0, "update": 0, "unchanged": 0, "conflict": 0, "error": 0}
		preview := []Object{}
		problems := []Object{}
		seen := map[[2]int64]uint64{}
		for _, row := range rows {
			fields := row.Fields
			item := Object{"line": row.Line, "unit_price_cents": nil, "message": nil}
			customer, message := importFreightMatch(fields[0], fields[1], "客户", directory.customerName, directory.customerCode)
			var product int64
			if message == "" {
				product, message = importFreightMatch(fields[2], fields[3], "商品", directory.productName, directory.productCode)
			}
			for index, record := range []Object{directory.customerByID[customer], directory.productByID[product]} {
				prefix := []string{"customer_", "product_"}[index]
				code, name := fields[index*2], fields[index*2+1]
				if record != nil {
					if Str(record["code"]) != "" {
						code = Str(record["code"])
					}
					name = Str(record["name"])
				}
				item[prefix+"code"] = code
				item[prefix+"name"] = nil
				if name != "" {
					item[prefix+"name"] = name
				}
			}
			cents, ok := importDecimalHundredths(fields[4])
			key := [2]int64{customer, product}
			if message == "" {
				if !ok || cents > 1000000 {
					message = "每单位运费必须为 0 至 10000，最多两位小数"
				} else {
					item["unit_price_cents"] = cents
					if first, duplicate := seen[key]; duplicate {
						message = fmt.Sprintf("文件内重复：与第 %d 行指向同一条「客户 × 商品」，请删掉重复行", first)
					} else {
						seen[key] = row.Line
					}
				}
			}
			status := "error"
			if message != "" {
				problems = append(problems, Object{"line": row.Line, "message": message})
			} else {
				current, err := policyCurrentFreight(ctx, tx, customer, product)
				if err != nil {
					return err
				}
				switch {
				case current == nil:
					status = "new"
				case *current == cents:
					status = "unchanged"
				case input.Overwrite:
					status = "update"
				default:
					status = "conflict"
					message = "已存在规则 " + reportMoney(*current) + " 元，未勾选「覆盖已存在规则」将跳过"
				}
				if confirm && (status == "new" || status == "update") {
					if err := policyUpsertFreight(ctx, tx, customer, product, cents); err != nil {
						return err
					}
				}
			}
			summary[status]++
			item["status"] = status
			if message != "" {
				item["message"] = message
			}
			preview = append(preview, item)
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		if confirm {
			return JSON(writer, 200, Object{"created": summary["new"], "updated": summary["update"], "skipped": summary["unchanged"] + summary["conflict"], "errors": problems})
		}
		return JSON(writer, 200, Object{"rows": preview, "summary": summary})
	}
}
