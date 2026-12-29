package sales

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const catalogCustomers = "/sysa/mobilephone/salesmanage/custom/list.asp"
const catalogDetail = "/sysa/mobilephone/salesmanage/custom/add.asp?edit=1"
const catalogProducts = "/sysa/mobilephone/salesmanage/product/billlist.asp"

type catalogEntry[Value any] struct {
	flight chan struct{}
	at     time.Time
	value  Value
}
type catalogCache[Value any] struct {
	mu      sync.Mutex
	entries map[string]*catalogEntry[Value]
}

func (cache *catalogCache[Value]) load(ctx context.Context, key string, ttl time.Duration, fresh bool, fetch func() (Value, error)) (Value, error) {
	var zero Value
	for {
		cache.mu.Lock()
		if cache.entries == nil {
			cache.entries = make(map[string]*catalogEntry[Value])
		}
		entry := cache.entries[key]
		if entry != nil {
			if pending := entry.flight; pending != nil {
				cache.mu.Unlock()
				select {
				case <-pending:
					continue
				case <-ctx.Done():
					return zero, ctx.Err()
				}
			}
			if !fresh && time.Since(entry.at) < ttl {
				cache.mu.Unlock()
				return entry.value, nil
			}
		} else if len(cache.entries) >= 256 {
			var oldest *catalogEntry[Value]
			var victim string
			for name, item := range cache.entries {
				if item.flight == nil && (oldest == nil || item.at.Before(oldest.at)) {
					oldest, victim = item, name
				}
			}
			if oldest == nil {
				cache.mu.Unlock()
				return fetch()
			}
			delete(cache.entries, victim)
		}
		entry = &catalogEntry[Value]{flight: make(chan struct{})}
		cache.entries[key] = entry
		cache.mu.Unlock()
		value, err := fetch()
		cache.mu.Lock()
		if err != nil {
			delete(cache.entries, key)
		} else {
			entry.value, entry.at = value, time.Now()
		}
		close(entry.flight)
		entry.flight = nil
		cache.mu.Unlock()
		return value, err
	}
}

func catalogCopy(rows []Object) []Object {
	result := make([]Object, len(rows))
	for index, row := range rows {
		clone := maps.Clone(row)
		if units, ok := row["units"].([]Object); ok {
			clone["units"] = catalogCopy(units)
		}
		if scheme := Obj(row["scheme"]); scheme != nil {
			clone["scheme"] = maps.Clone(scheme)
		}
		for _, key := range []string{"units", "gift_units"} {
			if units, ok := row[key].(map[int64]string); ok {
				clone[key] = maps.Clone(units)
			}
		}
		result[index] = clone
	}
	return result
}

type catalogTable struct {
	columns map[string]bool
	rows    []Object
	total   int64
}

func catalogParseTable(doc Object, fields map[string]string) (catalogTable, error) {
	var table Object
	for _, envelope := range []Object{doc, Obj(doc["body"]), Obj(doc["data"])} {
		table = Obj(Obj(envelope["source"])["table"])
		if table != nil {
			break
		}
	}
	result := catalogTable{columns: make(map[string]bool), total: -1}
	if table == nil {
		return result, catalogUpstream("智邦响应没有文档声明的 source.table")
	}
	cols, ok := table["cols"].([]any)
	if !ok {
		return result, catalogUpstream("智邦响应缺少表格列")
	}
	positions := map[string]int{}
	for index, col := range cols {
		name, ok := Obj(col)["id"].(string)
		if !ok {
			return result, catalogUpstream("智邦响应列缺少 ID")
		}
		if _, exists := positions[name]; !exists {
			positions[name] = index
		}
	}
	for key, column := range fields {
		if _, ok := positions[column]; ok {
			result.columns[key] = true
		}
	}
	rows, ok := table["rows"].([]any)
	if !ok {
		return result, catalogUpstream("智邦响应缺少表格行")
	}
	for _, raw := range rows {
		cells, ok := raw.([]any)
		if !ok {
			return result, catalogUpstream("智邦响应行格式不匹配")
		}
		row := Object{}
		for key := range result.columns {
			index := positions[fields[key]]
			if index >= len(cells) {
				continue
			}
			cell := cells[index]
			if value, ok := Obj(cell)["value"]; ok {
				cell = value
			} else if value, ok := Obj(cell)["val"]; ok {
				cell = value
			}
			row[key] = cell
		}
		result.rows = append(result.rows, row)
	}
	page := Obj(table["page"])
	for _, key := range []string{"recordcount", "total"} {
		if total, ok := catalogInteger(page[key]); ok {
			result.total = total
			break
		}
	}
	return result, nil
}

func (source *catalogSource) list(ctx context.Context, path string, page int, filters ...Object) (catalogTable, error) {
	data := append(filters, catalogDatum("pagesize", 50), catalogDatum("pageindex", page))
	status, doc, err := source.call(ctx, "POST", path, "", Object{"session": "", "cmdkey": "refresh", "datas": data})
	if err != nil {
		return catalogTable{}, err
	}
	code, _ := catalogInteger(doc["Code"])
	header, _ := catalogInteger(Obj(doc["header"])["status"])
	if status == 401 || code == 400 || header == 15 {
		return catalogTable{}, Fail(401, "智邦会话失效，请重新登录")
	}
	if status == 403 {
		return catalogTable{}, Fail(403, "当前智邦账号无权查询该档案")
	}
	if header != 0 {
		return catalogTable{}, catalogUpstream(fmt.Sprintf("智邦档案查询失败（状态 %d）", header))
	}
	return catalogParseTable(doc, source.fields)
}

func catalogText(value any) string {
	switch value.(type) {
	case string, json.Number, int64, int:
		return fmt.Sprint(value)
	}
	return ""
}
func catalogMissing(key string) error {
	return catalogUpstream("智邦列表未返回所配置的列 " + key)
}
func catalogRequired(row Object, key string) (string, error) {
	value, ok := row[key]
	if !ok {
		return "", catalogMissing(key)
	}
	text := catalogText(value)
	if strings.TrimSpace(text) == "" {
		return "", catalogUpstream("智邦列 " + key + " 缺少文本值")
	}
	return text, nil
}

func catalogCustomerRows(table catalogTable, fields map[string]string, wanted string) ([]Object, error) {
	if _, ok := fields["customer_category"]; ok && len(table.rows) > 0 && !table.columns["customer_category"] {
		return nil, catalogUpstream("智邦客户列表缺少已配置的类别列，请核对 customer_category 映射")
	}
	rows := []Object{}
	for _, row := range table.rows {
		if _, ok := row["customer_id"]; !ok {
			return nil, catalogMissing("customer_id")
		}
		rawID := catalogText(row["customer_id"])
		id, parseErr := strconv.ParseInt(rawID, 10, 64)
		if parseErr != nil || !shippingCanonicalUint(rawID) || !ValidID(id) || strconv.FormatInt(id, 10) != rawID {
			return nil, catalogUpstream("智邦客户 ID 格式无效")
		}
		if wanted != "" && wanted != strconv.FormatInt(id, 10) {
			continue
		}
		name, err := catalogRequired(row, "customer_name")
		if err != nil {
			return nil, err
		}
		customer := Object{"id": id, "zhibang_customer_id": rawID, "name": name, "address": catalogText(row["address"]), "category": nil}
		if category := strings.TrimSpace(catalogText(row["customer_category"])); category != "" {
			customer["category"] = category
		}
		if salesperson := strings.TrimSpace(catalogText(row["customer_salesperson"])); salesperson != "" {
			customer["salesperson"] = salesperson
		}
		if code := catalogText(row["customer_code"]); code != "" || row["customer_code"] == "" {
			customer["code"] = code
		}
		rows = append(rows, customer)
	}
	return rows, nil
}

func (source *catalogSource) customerList(ctx context.Context, wanted, search string, fresh bool) ([]Object, error) {
	switch source.app.Mode {
	case "demo":
		customers := []Object{
			{"id": int64(1), "name": "禾川商贸（演示）", "code": "C001", "address": "演示地址 · 苏州市工业园区", "category": "经销商"},
			{"id": int64(2), "name": "南浦食品（演示）", "code": "C002", "address": "演示地址 · 上海市浦东新区", "category": "零售客户"},
			{"id": int64(3), "name": "北辰商贸（演示）", "code": "C003", "address": "演示地址 · 杭州市", "category": "经销商"},
		}
		return slices.DeleteFunc(customers, func(row Object) bool {
			return wanted != "" && wanted != catalogText(row["id"]) || !catalogMatches(row, search)
		}), nil
	case "zhibang":
		return source.customers.load(ctx, wanted+":"+search, source.ttl, fresh, func() ([]Object, error) {
			table, err := source.list(ctx, catalogCustomers, 1, catalogDatum("searchKey", search), catalogDatum("telord", wanted))
			if err != nil {
				return nil, err
			}
			return catalogCustomerRows(table, source.fields, wanted)
		})
	default:
		return nil, catalogUnavailable()
	}
}

func catalogMatches(row Object, search string) bool {
	return strings.Contains(Str(row["name"]), search) || strings.Contains(strings.ToLower(Str(row["code"])), strings.ToLower(search))
}

func (source *catalogSource) customerDetail(ctx context.Context, id int64) ([]Object, error) {
	status, doc, err := source.call(ctx, "POST", catalogDetail, "", Object{"session": "", "datas": []Object{catalogDatum("ord", id), catalogDatum("edit", "1")}})
	if err != nil {
		return nil, err
	}
	header, valid := catalogInteger(Obj(doc["header"])["status"])
	if status == 401 || header == 15 {
		return nil, Fail(401, "智邦会话失效，请重新登录")
	}
	bill := Obj(Obj(doc["body"])["bill"])
	returned, _ := catalogInteger(bill["value"])
	if status != 200 || !valid || header != 0 || returned != id {
		return nil, catalogUpstream("智邦客户详情未返回同一客户")
	}
	if _, ok := bill["groups"].([]any); !ok {
		return nil, catalogUpstream("智邦客户详情没有字段组")
	}
	detail := Object{}
	for _, group := range Objects(bill["groups"]) {
		for _, field := range Objects(group["fields"]) {
			for _, key := range []string{"address", "code"} {
				column, ok := source.fields["customer_detail_"+key]
				if !ok || field["id"] != column || detail[key] != nil {
					continue
				}
				for _, name := range []string{"text", "value"} {
					if text := strings.TrimSpace(catalogText(field[name])); text != "" {
						detail[key] = strings.TrimSpace(catalogText(field[name]))
						break
					}
				}
			}
		}
	}
	return []Object{detail}, nil
}

func (service *catalogService) Customer(ctx context.Context, id int64, fresh bool) (Object, error) {
	source := service.current.Load()
	wanted := strconv.FormatInt(id, 10)
	rows, err := source.customerList(ctx, wanted, "", fresh)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	customer := maps.Clone(rows[0])
	if source.fields["customer_detail_address"] != "" || source.fields["customer_detail_code"] != "" {
		detail, err := source.details.load(ctx, wanted, service.ttl, fresh, func() ([]Object, error) { return source.customerDetail(ctx, id) })
		if err != nil {
			return nil, err
		}
		maps.Copy(customer, detail[0])
	}
	if service.current.Load() != source {
		return nil, catalogChanged()
	}
	return customer, nil
}
