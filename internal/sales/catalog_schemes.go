package sales

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const maxCatalogSchemes = 1000

type catalogMirror struct {
	rows      []Object
	refreshed any
}

func catalogSchemeCents(raw string) (any, string) {
	cleaned := strings.Map(func(char rune) rune {
		if char == ',' || unicode.IsSpace(char) {
			return -1
		}
		return char
	}, raw)
	if cleaned == "" {
		return nil, "方案没有价格"
	}
	whole, fraction, _ := strings.Cut(cleaned, ".")
	if whole == "" || !catalogDigits(whole) || !catalogDigits(fraction) {
		return nil, "价格「" + raw + "」不是有效的十进制数，无法换算为分"
	}
	if len(whole) > 11 {
		return nil, "价格「" + raw + "」超出可表示范围，无法换算为分"
	}
	cents, _ := strconv.ParseInt(whole+(fraction + "00")[:2], 10, 64)
	return cents, ""
}

func catalogActive(scheme Object) bool {
	now := LocalTime()
	for _, key := range []string{"effect_from", "effect_to"} {
		text := strings.TrimSpace(Str(scheme[key]))
		if text == "" {
			continue
		}
		bound, err := time.ParseInLocation(time.DateTime, text, beijing)
		if err != nil || key == "effect_from" && now.Before(bound) || key == "effect_to" && now.After(bound) {
			return false
		}
	}
	return true
}

func catalogOptional(value any) any {
	if text, ok := value.(string); ok {
		return text
	}
	return nil
}
func catalogNonempty(value any) any {
	if text := Str(value); text != "" {
		return text
	}
	return nil
}

func catalogFlatten(scheme Object, refreshed any) []Object {
	if refreshed == nil {
		refreshed = catalogOptional(scheme["fetched_at"])
	}
	customers := Objects(scheme["customers"])
	if len(customers) == 0 {
		customers = []Object{nil}
	}
	rows := []Object{}
	active := catalogActive(scheme)
	for index, item := range Objects(scheme["items"]) {
		price, problem := catalogSchemeCents(Str(item["price"]))
		for _, customer := range customers {
			name, ok := customer["customer_name"].(string)
			if !ok {
				name = "未知客户"
			}
			row := Object{
				"row_key":   fmt.Sprintf("%d:%d:%d", Int(scheme["id"]), index, Int(customer["customer_id"])),
				"scheme_id": Int(scheme["id"]), "scheme_title": Str(scheme["title"]), "order_index": Int(scheme["order_index"]), "ladder_price": scheme["ladder_price"] == true,
				"customer_id": Int(customer["customer_id"]), "customer_name": name, "customer_code": catalogNonempty(customer["customer_code"]),
				"product_id": Int(item["product_id"]), "product_name": Str(item["product_name"]), "product_code": catalogNonempty(item["product_code"]), "product_model": catalogNonempty(item["product_model"]),
				"unit_id": Int(item["unit_id"]), "unit_name": catalogOptional(item["unit_name"]), "price": catalogOptional(item["price"]), "price_cents": price, "remark": catalogNonempty(item["remark"]),
				"effect_from": catalogOptional(scheme["effect_from"]), "effect_to": catalogOptional(scheme["effect_to"]), "effective_now": active, "refreshed_at": refreshed,
			}
			if problem != "" {
				row["parse_error"] = problem
			}
			rows = append(rows, row)
		}
	}
	return rows
}

func catalogSchemeError(label string, err error) error {
	var api *APIError
	if errors.As(err, &api) {
		return Fail(api.Status, label+api.Message)
	}
	return err
}

func (source *catalogSource) fetchMirror(ctx context.Context) (catalogMirror, error) {
	doc, err := source.get(ctx, "/v1/price-schemes")
	if err != nil {
		return catalogMirror{}, catalogSchemeError("价格方案列表读取失败：", err)
	}
	if _, valid := doc["schemes"].([]any); !valid || doc["refreshed_at"] != nil && catalogOptional(doc["refreshed_at"]) == nil {
		return catalogMirror{}, catalogUpstream("智邦 Bridge 价格方案列表格式无效")
	}
	list := Objects(doc["schemes"])
	if len(list) > maxCatalogSchemes {
		return catalogMirror{}, Bad(fmt.Sprintf("价格方案数量达到 %d 个，超过查询上限 %d；请先在智邦精简方案或在 Bridge 配置 ZB_SCHEME_IDS 指定要镜像的方案", len(list), maxCatalogSchemes))
	}
	mirror := catalogMirror{rows: []Object{}, refreshed: doc["refreshed_at"]}
	groups := make([][]Object, len(list))
	err = catalogParallel(len(list), func(index int) error {
		scheme := list[index]
		id := Int(scheme["id"])
		detail, err := source.get(ctx, fmt.Sprintf("/v1/price-schemes/%d", id))
		if err != nil {
			return catalogSchemeError(fmt.Sprintf("方案 %d 读取失败：", id), err)
		}
		if full := Obj(detail["scheme"]); full != nil {
			scheme = full
		}
		groups[index] = catalogFlatten(scheme, mirror.refreshed)
		return nil
	})
	if err != nil {
		return catalogMirror{}, err
	}
	for _, group := range groups {
		mirror.rows = append(mirror.rows, group...)
	}
	return mirror, nil
}

func (service *catalogService) listSchemes(writer http.ResponseWriter, req *http.Request, user Identity) error {
	if err := Permitted(user.Staff()); err != nil {
		return err
	}
	query := queryValues(req)
	page, size := uint64(1), uint64(50)
	var err error
	if raw := strings.TrimSpace(query.Get("page")); raw != "" {
		page, err = strconv.ParseUint(raw, 10, 64)
		if err != nil || page < 1 {
			return Bad("page 必须是 1 起始的整数页码")
		}
	}
	if raw := strings.TrimSpace(query.Get("page_size")); raw != "" {
		size, err = strconv.ParseUint(raw, 10, 64)
		if err != nil || size < 1 || size > 200 {
			return Bad("page_size 必须是 1 到 200 之间的整数")
		}
	}
	active := strings.TrimSpace(query.Get("only_active"))
	if !slices.Contains([]string{"", "true", "false", "0", "1"}, active) {
		return Bad("only_active 仅接受 true、false、1 或 0")
	}
	needle := strings.ToLower(strings.TrimSpace(query.Get("query")))
	result := Object{"total": 0, "refreshed_at": nil, "page": int(page), "page_size": int(size), "rows": []Object{}}
	if service.app.Mode == "demo" {
		result["demo"] = true
		return JSON(writer, 200, result)
	}
	source := service.current.Load()
	if source.base == "" {
		return catalogUnavailable()
	}
	prices := source.prices.Load()
	mirror, err := prices.schemes.load(req.Context(), "all", time.Minute, false, func() (catalogMirror, error) { return source.fetchMirror(req.Context()) })
	if err != nil {
		return err
	}
	if source != service.current.Load() {
		return catalogChanged()
	}
	if prices != source.prices.Load() {
		return Fail(503, "价格方案已刷新，请重新查询")
	}
	result["refreshed_at"] = mirror.refreshed
	rows := mirror.rows
	if needle != "" || active != "" {
		result["total_all"] = int(len(rows))
		rows = slices.DeleteFunc(slices.Clone(rows), func(row Object) bool {
			if (active == "true" || active == "1") && row["effective_now"] != true {
				return true
			}
			for _, key := range []string{"scheme_title", "customer_name", "customer_code", "product_name", "product_code", "product_model"} {
				if strings.Contains(strings.ToLower(Str(row[key])), needle) {
					return false
				}
			}
			return true
		})
	}
	total := uint64(len(rows))
	result["total"] = int(total)
	if page-1 <= total/size {
		start := (page - 1) * size
		result["rows"] = rows[start:min(total, start+size)]
	}
	return JSON(writer, 200, result)
}

func (service *catalogService) refreshSchemes(writer http.ResponseWriter, req *http.Request, user Identity) error {
	if err := Permitted(user.Admin); err != nil {
		return err
	}
	if service.app.Mode == "demo" {
		return Bad("演示模式不支持同步价格方案")
	}
	source := service.current.Load()
	if source.base == "" {
		return catalogUnavailable()
	}
	started := time.Now()
	audit := Object{"username": user.Username, "outcome": "error"}
	defer func() { audit["elapsed_ms"] = time.Since(started).Milliseconds(); Audit("price_scheme.sync", audit) }()
	status, doc, err := source.call(req.Context(), "POST", catalogRefresh, "", Object{})
	if err != nil {
		return err
	}
	if status == 401 || status == 403 {
		return catalogEnvelope(Object{"code": "unauthorized"})
	}
	if status < 200 || status >= 300 || doc["ok"] == false {
		reason := strings.TrimSpace(Str(Obj(doc["error"])["message"]))
		if reason == "" {
			reason = "Bridge 未返回原因"
		}
		return catalogUpstream("价格方案同步失败：" + reason + "。请检查智邦 Web 账号权限与网络，同步期间旧镜像仍可查询")
	}
	summary := Obj(doc["sync"])
	invalid := catalogUpstream("智邦 Bridge 同步响应格式无效")
	if _, valid := summary["reason"].(string); !valid || summary["refreshed_at"] != nil && catalogOptional(summary["refreshed_at"]) == nil {
		return invalid
	}
	result := Object{"reason": summary["reason"], "refreshed_at": summary["refreshed_at"]}
	for _, key := range []string{"scanned", "parsed", "skipped", "failures", "schemes", "duration_ms"} {
		number, ok := summary[key].(json.Number)
		if !ok {
			return invalid
		}
		value, err := strconv.ParseUint(number.String(), 10, 64)
		if err != nil {
			return invalid
		}
		result[key] = int(value)
	}
	source.prices.Store(&catalogPrices{})
	audit["outcome"], audit["parsed"], audit["skipped"] = "ok", result["parsed"], result["skipped"]
	return JSON(writer, 200, Object{"sync": result})
}
