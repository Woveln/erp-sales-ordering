package sales

import (
	"context"
	"strconv"
	"strings"
)

type purchaseMainGroup struct {
	target   string
	targetID int64
	factors  map[string]string
}

func (app *App) purchaseMainGroup(ctx context.Context, product Object) (*purchaseMainGroup, error) {
	if product == nil || Int(product["id"]) <= 0 {
		return nil, Bad("商品 ID 无效")
	}
	if app == nil || app.Catalog == nil {
		return nil, Bad("商品档案服务未就绪")
	}
	base := contractUnit(product, Int(product["unit_id"]))
	if base == "" {
		return nil, Bad("商品基本单位缺失或不唯一")
	}
	doc, err := app.Catalog.Bridge(ctx, "GET", "/v1/raw?path=%2FSYSA%2Fproduct%2Fcontent.asp%3Ford%3D"+strconv.FormatInt(Int(product["id"]), 10), "", nil)
	if err != nil {
		return nil, err
	}
	parsed := contractParseGroup(Str(doc["raw"]), base)
	if parsed == nil {
		return nil, Bad("数量组缺失、重复或采购主单位不唯一")
	}
	group := &purchaseMainGroup{target: parsed.target, factors: parsed.factors}
	for _, unit := range Objects(product["units"]) {
		if strings.TrimSpace(Str(unit["name"])) == group.target {
			if group.targetID != 0 || Int(unit["unit_id"]) <= 0 {
				return nil, Bad("采购主单位缺少有效且唯一的单位 ID")
			}
			group.targetID = Int(unit["unit_id"])
		}
	}
	if group.targetID <= 0 || contractUnit(product, group.targetID) != group.target {
		return nil, Bad("采购主单位缺少有效且唯一的单位 ID")
	}
	return group, nil
}
