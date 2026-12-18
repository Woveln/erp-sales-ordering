package sales

import (
	"fmt"
	"strings"
	"testing"
)

func oldPolicyHeader(width int) []string {
	columns := strings.Split("客户名称,销售商品名称,销售单位,定额返利（元）,返利比例（%）,搭赠买入量,搭赠赠送量,赠品单位,每单位运费（元）,客户编号,销售商品编号,赠品商品名称,赠品商品编号,返利种类,返利适用范围,客户类别,返利启用,返利生效日,返利截止日,搭赠适用范围,自动搭赠安排,搭赠规则名称,赠送方式,单订单最多触发次数,搭赠启用,搭赠生效日,搭赠截止日", ",")
	for index := 1; len(columns) < width; index++ {
		columns = append(columns, fmt.Sprintf("拆分%d数量", index), fmt.Sprintf("拆分%d业务类型", index))
	}
	return columns
}

func oldPolicyFile(test *testing.T, excel bool, header, row []string) (string, error) {
	test.Helper()
	if !excel {
		return strings.Join(header, ",") + "\n\n\n" + strings.Join(row, ",") + "\n", nil
	}
	book := importTemplateBook([]string{"正常返利"})
	book.Sheets[0].XML = strings.Replace(book.Sheets[0].XML, importTemplateRow(1, importCombined, true), importTemplateRow(1, header, true)+importTemplateRow(4, row, false), 1)
	data, err := book.bytes()
	if err != nil {
		test.Fatal(err)
	}
	return importConvert(data)
}

func oldPolicyFixture(test *testing.T, single bool) (importFixture, *mainUnitCatalog) {
	test.Helper()
	fixture := importNewFixture(test)
	app, catalog := newMainUnitApp(test)
	if single {
		catalog.products[10]["units"] = Objects(catalog.products[10]["units"])[:1]
		catalog.rawPages[10] = mainUnitHTML([5]string{"数量组", "包", "1", "是", "否"})
	}
	for _, product := range catalog.products {
		product["default_unit_id"] = product["unit_id"]
		product["gift_units"] = product["units"]
	}
	fixture.app.Catalog = catalog
	fixture.app.Policy = &policyService{fixture.app}
	fixture.app.Contract = app.Contract
	fixture.app.Mode = app.Mode
	return fixture, catalog
}

func TestImportOldPolicySourceAndRollback(test *testing.T) {
	fixture, _ := oldPolicyFixture(test, true)
	row := make([]string, 27)
	row[0], row[1], row[2], row[3], row[5], row[6], row[7] = "测试客户", "主品A", "包", "1", "10", "2", "包"
	text, err := oldPolicyFile(test, false, oldPolicyHeader(27), row)
	if err != nil {
		test.Fatal(err)
	}
	input := fixture.preview(test, text)
	input["csv"] = strings.Replace(text, ",包,1,", ",全部单位,1,", 1)
	if status, result := fixture.post(importTestRoot+"confirm", input); status != 409 || result["code"] != "preview_stale" {
		test.Fatal(status, result)
	}
	_, preview := fixture.post(importTestRoot+"preview", Object{"csv": text + strings.Join(row, ",")})
	if issues := Objects(preview["issues"]); len(issues) == 0 || preview["preview_token"] != nil || Int(issues[0]["line"]) != 5 {
		test.Fatal(preview)
	}
	input = fixture.preview(test, text)
	if _, err := fixture.app.DB.Exec(`CREATE TRIGGER reject_old BEFORE INSERT ON policy_import_batches BEGIN SELECT RAISE(ABORT,'test'); END`); err != nil {
		test.Fatal(err)
	}
	if status, result := fixture.post(importTestRoot+"confirm", input); status != 500 {
		test.Fatal(status, result)
	}
	for _, table := range []string{"rebate_rules", "gift_rules_v2", "rule_audit"} {
		if fixture.count(test, table) != 0 {
			test.Fatal(table)
		}
	}
}

func TestImportOldPolicyFiles(test *testing.T) {
	for _, excel := range []bool{false, true} {
		for _, width := range []int{27, 31, 47} {
			test.Run(fmt.Sprintf("excel=%t/width=%d", excel, width), func(test *testing.T) {
				header := oldPolicyHeader(width)
				file := func(row []string) string {
					text, err := oldPolicyFile(test, excel, header, row)
					if err != nil {
						test.Fatal(err)
					}
					return text
				}
				fixture, _ := oldPolicyFixture(test, false)
				row := make([]string, width)
				row[0], row[1], row[2], row[4] = "测试客户", "主品A", "全部单位", "2.5"
				fixture.preview(test, file(row))
				row[2], row[4], row[20] = "", "", "不自动搭赠"
				fixture.preview(test, file(row))
				row[20] = ""
				for _, values := range [][]string{{"包", "", "", "10", "2", "包"}, {"全部单位", "", "", "10", "2", "件"}, {"件", "", "2.5"}, {"包", "0"}, {"包", "", "", "", "", "", "0"}, {"全部单位", "0"}} {
					clear(row[2:])
					copy(row[2:], values)
					_, preview := fixture.post(importTestRoot+"preview", Object{"csv": file(row)})
					issues := Objects(preview["issues"])
					if preview["preview_token"] != nil || len(issues) == 0 || Int(issues[0]["line"]) != 4 || issues[0]["field"] != "销售单位" || !strings.Contains(Str(issues[0]["message"]), "主单位重填") {
						test.Fatal(values, issues)
					}
				}
				for _, extra := range []bool{false, true} {
					invalid := append([]string{}, row...)
					columns := oldPolicyHeader(width)
					if extra {
						invalid = append(invalid, "1")
					} else {
						columns[1], columns[2] = columns[2], columns[1]
					}
					text, err := oldPolicyFile(test, excel, columns, invalid)
					if err == nil {
						if _, issues := importParse(text, importCombined, true); len(issues) == 0 {
							test.Fatal("accepted malformed file")
						}
					}
				}
				fixture, catalog := oldPolicyFixture(test, true)
				clear(row[2:])
				row[2], row[3], row[5], row[6], row[7], row[8], row[11] = "包", "1", "10", "2", "默认单位", "0", "赠品B"
				_, preview := fixture.post(importTestRoot+"preview", Object{"csv": file(row)})
				if issues := Objects(preview["issues"]); len(issues) == 0 || issues[0]["field"] != "赠品单位" {
					test.Fatal(preview)
				}
				row[7] = "箱"
				segments := (width - 27) / 2
				if segments > 0 {
					row[6] = fmt.Sprint(segments)
					for index := 27; index < width; index += 2 {
						row[index], row[index+1] = "1", "赠送"
					}
					row[30] = "促销"
				}
				text := file(row)
				input := fixture.preview(test, text)
				page := catalog.rawPages[20]
				catalog.rawPages[20] = strings.Replace(page, "10袋", "12袋", 1)
				if status, result := fixture.post(importTestRoot+"confirm", input); status != 409 || result["code"] != "preview_stale" || fixture.count(test, "rebate_rules") != 0 {
					test.Fatal(status, result)
				}
				catalog.rawPages[20] = page
				input = fixture.preview(test, text)
				for range 2 {
					if status, result := fixture.post(importTestRoot+"confirm", input); status != 200 || result["code"] != "committed" {
						test.Fatal(status, result)
					}
				}
				if fixture.count(test, "gift_rules_v2") != 1 || fixture.count(test, "customer_product_freight") != 1 {
					test.Fatal("missing rules")
				}
				if segments > 0 {
					blank, err := oldPolicyFile(test, excel, header[:27], row[:27])
					if err != nil {
						test.Fatal(err)
					}
					_, protected := fixture.post(importTestRoot+"preview", Object{"csv": blank, "overwrite": true})
					if issues := Objects(protected["issues"]); len(issues) == 0 || issues[0]["code"] != "split_protected" {
						test.Fatal(protected)
					}
				}
				order := orderInput{RequestID: UUID(), CustomerID: 100, Header: mainUnitHeader(), Items: []orderItem{{ProductID: 10, Quantity: 10, UnitID: mainUnitPtr(int64(1)), RowKey: mainUnitPtr("first")}}}
				if err := order.prepare(); err != nil {
					test.Fatal(err)
				}
				snapshot, err := fixture.app.calculate(test.Context(), Identity{Username: "admin", Admin: true}, order, false, nil)
				if err != nil {
					test.Fatal(err)
				}
				lines := Objects(snapshot["lines"])
				if len(lines) != 1+max(1, segments) {
					test.Fatal(len(lines))
				}
				for _, line := range lines[1:] {
					if Int(line["unit_id"]) != 4 || Int(line["product_id"]) != 20 || Int(line["quantity"]) != int64(2-min(segments, 1)) {
						test.Fatal(line)
					}
				}
			})
		}
	}
}
