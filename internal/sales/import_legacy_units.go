package sales

import (
	"context"
	"strings"
)

func (directory *importDirectory) loadMainGroup(ctx context.Context, app *App, id int64) {
	if _, done := directory.mainGroups[id]; done || !ValidID(id) {
		return
	}
	if directory.mainGroups == nil {
		directory.mainGroups = map[int64]*purchaseMainGroup{}
	}
	directory.mainGroups[id] = nil
	product := directory.productByID[id]
	units, ok := importProductUnits(product, false)
	if !ok || len(units) == 0 {
		return
	}
	base := Int(product["default_unit_id"])
	if base <= 0 || strings.TrimSpace(units[base]) != strings.TrimSpace(Str(product["unit"])) {
		return
	}
	options := []Object{}
	for key, name := range units {
		if key <= 0 || strings.TrimSpace(name) == "" {
			return
		}
		options = append(options, Object{"unit_id": key, "name": name})
	}
	group, err := app.purchaseMainGroup(ctx, Object{"id": id, "unit_id": base, "units": options})
	if err == nil {
		directory.mainGroups[id] = group
	}
}

func (directory *importDirectory) loadLegacyGroups(ctx context.Context, app *App, rows []importCSVRow) {
	load := func(code, name string) {
		if id, problem, _ := directory.productMatch(code, name); problem == "" {
			directory.loadMainGroup(ctx, app, id)
		}
	}
	for _, row := range rows {
		if row.legacy == nil {
			continue
		}
		tier := importRowText(row, importColBuyQuantity) != ""
		if tier || importRowText(row, importColRebateAmount) != "" || importRowText(row, importColFreight) != "" || row.legacy[2] != "" && row.legacy[2] != "全部单位" {
			load(importRowText(row, importColProductCode), importRowText(row, importColProductName))
		}
		if tier {
			load(importRowText(row, importColGiftCode), importRowText(row, importColGiftName))
		}
	}
}

func (validation *importRowValidation) checkLegacyUnits(directory *importDirectory, original Object, tier, freight, productRebate bool) {
	row := validation.row
	sale, gift := row.legacy[2], row.legacy[7]
	original["legacy_source"] = Object{"width": len(row.legacy), "sale": sale, "gift": gift}
	reject := func(column int, reason string) {
		field := importOldColumns[column]
		validation.issues = append(validation.issues, importIssue{Line: &row.Line, Field: &field, Code: "legacy_unit", Message: reason + "，请下载 45 列模板按主单位重填"})
	}
	id := Int(Obj(original["product"])["id"])
	group := directory.mainGroups[id]
	units, _ := importProductUnits(directory.productByID[id], false)
	switch {
	case !tier && !freight && !productRebate:
		if sale != "" {
			reject(2, "整组停赠或非商品返利的销售单位应留空")
		}
	case sale == "":
		reject(2, "旧表缺少销售单位，无法确认适用范围")
	case sale == "全部单位" && freight:
		reject(2, "旧表运费须指定具体销售单位")
	case sale == "全部单位" && !tier && importRowText(row, importColRebateAmount) == "":
	case group == nil || len(units) != 1 || len(group.factors) != 1 || sale != "全部单位" && sale != group.target:
		reject(2, "无法证明旧表适用范围与唯一销售主单位一致，不能扩大范围或改变金额、门槛")
	}
	if !tier {
		if gift != "" {
			reject(7, "没有搭赠档位时赠品单位应留空")
		}
		return
	}
	giftID := Int(Obj(original["gift_product"])["id"])
	product := directory.productByID[giftID]
	target := directory.mainGroups[giftID]
	available, ok := importProductUnits(product, true)
	if !ok || target == nil || gift == "" || gift == "全部单位" || strings.TrimSpace(available[target.targetID]) != target.target {
		reject(7, "赠品单位缺失或无法核实赠品主单位")
		return
	}
	if gift == "默认单位" {
		if Int(product["default_unit_id"]) != target.targetID {
			reject(7, "赠品默认单位与主单位不同")
		}
		return
	}
	for key, name := range available {
		if key != target.targetID && strings.TrimSpace(name) == gift {
			reject(7, "赠品单位有歧义或不是赠品主单位")
			return
		}
	}
	if gift != target.target {
		reject(7, "赠品单位与赠品主单位不同")
	}
}
