package sales

import (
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
