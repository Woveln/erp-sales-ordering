package sales

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

const (
	contractAddPath    = "/webapi/v3/sale/contract/add"
	contractDetailPath = "/webapi/v3/sales/contract/detail"
	contractListPath   = "/sysa/mobilephone/salesmanage/contract/billlist.asp"
)

type contractTable struct {
	columns []string
	rows    [][]any
	total   int64
}

func contractStatus(err error) int {
	var api *APIError
	if errors.As(err, &api) {
		return api.Status
	}
	return 500
}
func (table contractTable) cell(row []any, key string) any {
	position := slices.Index(table.columns, key)
	if position < 0 || position >= len(row) || slices.Contains(table.columns[position+1:], key) {
		return nil
	}
	value := row[position]
	if object := Obj(value); object != nil {
		return contractFirst(object, "value", "val")
	}
	return value
}
func (service *contractService) list(ctx context.Context, path, token string, filters []Object, page int) (contractTable, error) {
	result := contractTable{total: -1}
	datas := append(filters, Object{"id": "pagesize", "val": 50}, Object{"id": "pageindex", "val": page})
	doc, err := service.app.Catalog.Bridge(ctx, "POST", path, "", Object{"session": token, "cmdkey": "refresh", "datas": datas})
	if err != nil {
		switch contractStatus(err) {
		case 401:
			return result, Fail(401, "智邦会话失效，请重新登录")
		case 403:
			return result, Fail(403, "当前智邦账号无权查询该档案")
		}
		return result, err
	}
	code, _ := contractInteger(doc["Code"])
	status, _ := contractInteger(Obj(doc["header"])["status"])
	if code == 400 || status == 15 {
		return result, Fail(401, "智邦会话失效，请重新登录")
	}
	if status != 0 {
		return result, Fail(502, fmt.Sprintf("智邦档案查询失败（状态 %d）", status))
	}
	var table Object
	for _, envelope := range []Object{doc, Obj(doc["body"]), Obj(doc["data"])} {
		table = Obj(Obj(envelope["source"])["table"])
		if table != nil {
			break
		}
	}
	if table == nil {
		return result, Fail(502, "智邦响应没有文档声明的 source.table")
	}
	if !contractIsArray(table["cols"]) {
		return result, Fail(502, "智邦响应缺少表格列")
	}
	for _, column := range Objects(table["cols"]) {
		id, ok := column["id"].(string)
		if !ok {
			return result, Fail(502, "智邦响应列缺少 ID")
		}
		result.columns = append(result.columns, id)
	}
	rows, ok := table["rows"].([]any)
	if !ok {
		return result, Fail(502, "智邦响应缺少表格行")
	}
	for _, raw := range rows {
		row, ok := raw.([]any)
		if !ok {
			return result, Fail(502, "智邦响应行格式不匹配")
		}
		result.rows = append(result.rows, row)
	}
	for _, field := range []string{"recordcount", "total"} {
		if count, ok := contractInteger(Obj(table["page"])[field]); ok {
			result.total = count
			break
		}
	}
	return result, nil
}

func (service *contractService) lookup(ctx context.Context, token, number, customer string) (Object, error) {
	if service.columns == nil {
		return nil, Fail(503, "智邦合同回查尚未配置")
	}
	table, err := service.list(ctx, contractListPath, token, []Object{{"id": "htbh", "val": number}}, 1)
	if err != nil {
		return nil, err
	}
	if len(table.rows) > 0 {
		for _, key := range []string{"number", "customer", "id"} {
			name := Str(service.columns[key])
			position := slices.Index(table.columns, name)
			if position < 0 || slices.Contains(table.columns[position+1:], name) {
				return nil, Fail(502, "智邦合同列表列缺失或重复，请核对列映射")
			}
		}
	}
	var exact []any
	for _, row := range table.rows {
		candidate := strings.TrimSpace(contractText(table.cell(row, Str(service.columns["number"]))))
		if candidate == "" {
			return nil, Fail(502, "智邦合同列表缺少合同编号")
		}
		if candidate == number {
			if exact != nil {
				return Object{"status": "ambiguous"}, nil
			}
			exact = row
		}
	}
	if table.total != int64(len(table.rows)) {
		return Object{"status": "incomplete"}, nil
	}
	if exact == nil {
		return Object{"status": "not_found"}, nil
	}
	client := strings.TrimSpace(contractText(table.cell(exact, Str(service.columns["customer"]))))
	if client == "" {
		return nil, Fail(502, "智邦合同列表缺少客户名称")
	}
	if client != strings.TrimSpace(customer) {
		return Object{"status": "customer_mismatch"}, nil
	}
	id, _ := contractInteger(table.cell(exact, Str(service.columns["id"])))
	if id <= 0 {
		return nil, Fail(502, "智邦合同内部 ID 格式无效")
	}
	return Object{"status": "found", "number": number, "id": strconv.FormatInt(id, 10)}, nil
}

func (service *contractService) document(ctx context.Context, token, path string, body Object) (Object, error) {
	if path == contractAddPath && !service.originOK() {
		return nil, Conflict("智邦连接地址已变更，请重启开单服务后再提交合同")
	}
	doc, err := service.app.Catalog.Bridge(ctx, "POST", path, token, body)
	if err != nil {
		switch contractStatus(err) {
		case 401:
			return nil, Fail(401, "智邦会话失效，请重新登录")
		case 403:
			return nil, Fail(403, "智邦拒绝该合同操作")
		}
		return nil, err
	}
	code, _ := contractInteger(doc["Code"])
	switch code {
	case 200:
		return Obj(doc["Data"]), nil
	case 400:
		return nil, Fail(401, "智邦会话失效，请重新登录")
	case 4001:
		if path == contractAddPath {
			message := []rune(strings.Map(func(char rune) rune {
				if unicode.IsControl(char) {
					return -1
				}
				return char
			}, Str(doc["Msg"])))
			text := string(message[:min(200, len(message))])
			if strings.Contains(text, "产品不支持的票据类型") {
				text += "。请在智邦商品档案核对报错行的「可开票据类型」，销售商品和搭赠商品均须支持本单票据"
			} else if strings.Contains(text, "票据类型不存在或已停用") {
				text += "。请核对所选票据类型在智邦是否启用"
			}
			return nil, Fail(422, "智邦校验拒绝新增合同："+text)
		}
	}
	return nil, Fail(502, "智邦未确认合同操作成功")
}
