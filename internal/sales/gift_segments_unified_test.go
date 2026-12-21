package sales

import (
	"fmt"
	"strings"
	"testing"
)

func TestUnifiedGiftSegmentsLegacy45And44(t *testing.T) {
	for _, excel := range []bool{false, true} {
		for _, legacy := range []bool{false, true} {
			t.Run(strings.Join([]string{map[bool]string{true: "xlsx", false: "csv"}[excel], map[bool]string{true: "legacy45", false: "current44"}[legacy]}, "/"), func(t *testing.T) {
				fixture := importNewFixture(t)
				columns := importCombined
				if legacy {
					columns = importLegacy45Columns
				}
				for _, business := range []string{"赠送", "促销"} {
					row := make([]string, len(columns))
					values := map[string]string{"客户名称": "模拟甲", "客户编号": "A", "销售商品名称": "模拟点心", "销售商品编号": "P", "搭赠买入量": "10", "搭赠规则名称": "单段兼容", "拆分1数量": "3", "拆分1业务类型": business, "搭赠赠送量": "3"}
					for index, name := range columns {
						row[index] = values[name]
					}
					text, err := oldPolicyFile(t, excel, columns, row)
					if err != nil {
						t.Fatal(err)
					}
					input := fixture.previewOverwrite(t, text, true)
					if status, result := fixture.post(importTestRoot+"confirm", input); status != 200 || result["code"] != "committed" {
						t.Fatal(status, result)
					}
					var raw string
					if err := fixture.app.DB.QueryRow("SELECT tiers_json FROM gift_rules_v2").Scan(&raw); err != nil {
						t.Fatal(err)
					}
					var tiers []policyTier
					if err := Decode([]byte(raw), &tiers); err != nil || len(tiers) != 1 || tiers[0].GiftQuantity != 3 {
						t.Fatal(raw, err)
					}
					if business == "促销" && (len(tiers[0].Split) != 1 || tiers[0].Split[0].BusinessType != business) {
						t.Fatal(raw)
					}
				}
			})
		}
	}
}

func TestLegacyGiftQuantityValidationAndFieldMappingWithSegments(t *testing.T) {
	for _, excel := range []bool{false, true} {
		for _, legacy := range []bool{false, true} {
			for _, test := range []struct {
				name, total string
				valid       bool
			}{
				{name: "blank", total: "", valid: true},
				{name: "matching", total: "3", valid: true},
				{name: "zero", total: "0"},
				{name: "negative", total: "-1"},
				{name: "invalid", total: "abc"},
				{name: "fraction", total: "3.5"},
				{name: "mismatch", total: "2"},
			} {
				t.Run(strings.Join([]string{map[bool]string{true: "xlsx", false: "csv"}[excel], map[bool]string{true: "legacy45", false: "current44"}[legacy], test.name}, "/"), func(t *testing.T) {
					columns := importCombined
					if legacy {
						columns = importLegacy45Columns
					}
					row := make([]string, len(columns))
					values := map[string]string{
						"客户名称": "模拟甲", "客户编号": "A", "销售商品名称": "模拟点心", "销售商品编号": "P",
						"搭赠买入量": "10", "搭赠规则名称": "旧总量校验", "拆分1数量": "3", "拆分1业务类型": "赠送",
					}
					if legacy {
						values["搭赠赠送量"] = test.total
					}
					for index, name := range columns {
						row[index] = values[name]
					}
					text, err := oldPolicyFile(t, excel, columns, row)
					if err != nil {
						t.Fatal(err)
					}
					fixture := importNewFixture(t)
					status, preview := fixture.post(importTestRoot+"preview", Object{"csv": text, "overwrite": true})
					if status != 200 {
						t.Fatalf("preview status %d: %#v", status, preview)
					}
					issues := Objects(preview["issues"])
					valid := !legacy || test.valid
					if valid != (len(issues) == 0) {
						t.Fatalf("valid=%v legacy=%v total=%q issues=%#v", valid, legacy, test.total, issues)
					}
					if legacy && test.name == "mismatch" && (len(issues) != 1 || issues[0]["code"] != "split_sum") {
						t.Fatalf("mismatch issue %#v", issues)
					}
					if legacy && (test.name == "zero" || test.name == "negative" || test.name == "invalid" || test.name == "fraction") {
						if len(issues) == 0 || issues[0]["field"] != "搭赠赠送量" {
							t.Fatalf("legacy total field %#v", issues)
						}
					}
				})
			}
		}
	}
}

func TestLegacy47GiftQuantityPreviewFieldMapping(t *testing.T) {
	for _, excel := range []bool{false, true} {
		name := "csv"
		if excel {
			name = "xlsx"
		}
		t.Run(name, func(t *testing.T) {
			columns := oldPolicyHeader(47)
			row := make([]string, len(columns))
			values := map[string]string{"客户名称": "模拟甲", "销售商品名称": "模拟点心", "搭赠买入量": "10", "搭赠赠送量": "无效数量", "搭赠规则名称": "旧单位模板", "拆分1数量": "3", "拆分1业务类型": "赠送"}
			for index, column := range columns {
				row[index] = values[column]
			}
			text, err := oldPolicyFile(t, excel, columns, row)
			if err != nil {
				t.Fatal(err)
			}
			fixture := importNewFixture(t)
			_, preview := fixture.post(importTestRoot+"preview", Object{"csv": text, "overwrite": true})
			issues := Objects(preview["issues"])
			if len(issues) == 0 || issues[0]["field"] != "搭赠赠送量" {
				t.Fatalf("old 47-column total field mapping: %#v", preview)
			}
		})
	}
}

func TestLegacyGiftImportFieldsRemainDistinct(t *testing.T) {
	for _, width := range []int{45, 47} {
		for _, excel := range []bool{false, true} {
			for _, field := range []string{"搭赠买入量", "搭赠赠送量"} {
				name := fmt.Sprintf("width=%d/excel=%t/field=%s", width, excel, field)
				t.Run(name, func(t *testing.T) {
					columns := oldPolicyHeader(width)
					if width == 45 {
						columns = importLegacy45Columns
					}
					row := make([]string, len(columns))
					values := map[string]string{"客户名称": "模拟甲", "销售商品名称": "模拟点心", "搭赠买入量": "10", "搭赠赠送量": "2", "搭赠规则名称": "字段映射", "拆分1数量": "3", "拆分1业务类型": "赠送"}
					values[field] = "错误数量"
					for index, column := range columns {
						row[index] = values[column]
					}
					text, err := oldPolicyFile(t, excel, columns, row)
					if err != nil {
						t.Fatal(err)
					}
					fixture := importNewFixture(t)
					_, preview := fixture.post(importTestRoot+"preview", Object{"csv": text, "overwrite": true})
					issues := Objects(preview["issues"])
					if len(issues) == 0 || issues[0]["field"] != field {
						t.Fatalf("width=%d field=%s issues=%#v", width, field, issues)
					}
				})
			}
		}
	}
}
