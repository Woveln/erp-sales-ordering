package sales

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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
	columns  []string
	rows     [][]any
	total    int64
	pageSize int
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
	body := Object{"session": token, "cmdkey": "refresh", "datas": datas}
	var doc Object
	var err error
	if path == contractListPath {
		if reader, ok := service.envelopeReader(); ok {
			wire, wireErr := reader.ReadEnvelope(ctx, ContractEndpoint{
				Kind:   ContractEndpointList,
				Method: http.MethodPost,
				Path:   path,
			}, ContractEnvelopeRequest{Body: body})
			if wireErr != nil {
				switch wire.TransportOutcome {
				case TransportOutcomeUnauthorized:
					return result, Fail(401, "智邦会话失效，请重新登录")
				case TransportOutcomeForbidden:
					return result, Fail(403, "当前智邦账号无权查询该档案")
				}
				return result, wireErr
			}
			return parseContractTableFromWire(wire)
		}
	}
	doc, err = service.app.Catalog.Bridge(ctx, "POST", path, "", body)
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

func (service *contractService) envelopeReader() (ContractEnvelopeReader, bool) {
	if service == nil || service.app == nil || service.app.Catalog == nil {
		return nil, false
	}
	reader, ok := service.app.Catalog.(ContractEnvelopeReader)
	return reader, ok && reader != nil
}

func (service *contractService) ReadEnvelope(ctx context.Context, endpoint ContractEndpoint, request ContractEnvelopeRequest) (Wire, error) {
	cleanPath, _, _ := strings.Cut(endpoint.Path, "?")
	if !service.originOK() {
		return Wire{
			Endpoint:         endpoint.Kind,
			Method:           endpoint.Method,
			Path:             cleanPath,
			TransportOutcome: TransportOutcomeSourceChanged,
		}, Conflict("智邦连接地址已变更，请重启开单服务后再提交合同")
	}
	reader, ok := service.envelopeReader()
	if !ok {
		return Wire{
			Endpoint:         endpoint.Kind,
			Method:           endpoint.Method,
			Path:             cleanPath,
			TransportOutcome: TransportOutcomeUnavailable,
		}, Fail(503, "当前档案传输层未提供合同原始字节通道")
	}
	return reader.ReadEnvelope(ctx, endpoint, request)
}

func (service *contractService) PrepareContractAddRequest(payload Object, contractListJSONText bool) (ContractEnvelopeRequest, string, error) {
	req := ContractEnvelopeRequest{
		Body:                 payload,
		ContractListJSONText: contractListJSONText,
	}
	raw, err := marshalContractRequestOnce(ContractEndpointAdd, req)
	if err != nil {
		return ContractEnvelopeRequest{}, "", err
	}
	digest := contractSHA256Hex(raw)
	return ContractEnvelopeRequest{
		RawBody:              raw,
		ContractListJSONText: contractListJSONText,
	}, digest, nil
}

func (service *contractService) AddContractEnvelope(ctx context.Context, token, orderID string, request ContractEnvelopeRequest) (Wire, error) {
	return service.ReadEnvelope(ctx, ContractEndpoint{
		Kind:    ContractEndpointAdd,
		Method:  http.MethodPost,
		Path:    contractAddPath,
		Token:   token,
		OrderID: orderID,
	}, request)
}

func (service *contractService) ReadContractDetailEnvelope(ctx context.Context, token, orderID string, remoteOrd int64) (Wire, error) {
	if remoteOrd <= 0 {
		return Wire{Endpoint: ContractEndpointDetail, Method: http.MethodPost, Path: contractDetailPath, TransportOutcome: TransportOutcomeBadRequest}, Bad("智邦合同内部 ID 无效")
	}
	return service.ReadEnvelope(ctx, ContractEndpoint{
		Kind:    ContractEndpointDetail,
		Method:  http.MethodPost,
		Path:    contractDetailPath,
		Token:   token,
		OrderID: orderID,
	}, ContractEnvelopeRequest{Body: Object{"ord": remoteOrd}})
}

func (service *contractService) PatchContractDetailEnvelope(ctx context.Context, orderID string, remoteOrd int64, body Object) (Wire, error) {
	if remoteOrd <= 0 {
		return Wire{Endpoint: ContractEndpointDetailPatch, Method: http.MethodPost, TransportOutcome: TransportOutcomeBadRequest}, Bad("智邦合同内部 ID 无效")
	}
	return service.ReadEnvelope(ctx, ContractEndpoint{
		Kind:    ContractEndpointDetailPatch,
		Method:  http.MethodPost,
		Path:    fmt.Sprintf("/v1/contracts/%d/detail-fields", remoteOrd),
		OrderID: orderID,
	}, ContractEnvelopeRequest{Body: body})
}

func (service *contractService) ReadShippingEnvelope(ctx context.Context, endpoint ContractEndpoint, request ContractEnvelopeRequest) (Wire, error) {
	switch endpoint.Kind {
	case ContractEndpointShippingHealth, ContractEndpointShippingList, ContractEndpointShippingRead, ContractEndpointShippingWrite:
		return service.ReadEnvelope(ctx, endpoint, request)
	default:
		return Wire{Endpoint: endpoint.Kind, Method: endpoint.Method, Path: endpoint.Path, TransportOutcome: TransportOutcomeBadRequest}, Bad("收货地址端点类型无效")
	}
}

func parseContractTableFromWire(wire Wire) (contractTable, error) {
	return parseContractPage(wire, 0)
}
func parseContractPage(wire Wire, index int) (contractTable, error) {
	result := contractTable{total: -1, pageSize: 50}
	doc := wire.Parsed
	if doc == nil {
		return result, Fail(502, "智邦合同列表响应报文无效")
	}
	code, _ := contractInteger(doc["Code"])
	status, present := contractInteger(Obj(doc["header"])["status"])
	if code == 400 || status == 15 {
		return result, Fail(401, "智邦会话失效，请重新登录")
	}
	if !present || status != 0 {
		return result, Fail(502, fmt.Sprintf("智邦档案查询失败（状态 %d）", status))
	}
	nestedObj := func(container Object, key, path string) Object {
		if obj := Obj(container[key]); obj != nil {
			return obj
		}
		if wire.NestedParsed != nil {
			return Obj(wire.NestedParsed[path])
		}
		return nil
	}
	nestedSlice := func(container Object, key, path string) ([]any, bool) {
		if items, ok := container[key].([]any); ok {
			return items, true
		}
		if wire.NestedParsed != nil {
			if items, ok := wire.NestedParsed[path].([]any); ok {
				return items, true
			}
		}
		return nil, false
	}
	var table Object
	var tablePath string
	envelopes := []struct {
		obj  Object
		path string
	}{{doc, ""}}
	for _, key := range []string{"body", "data", "Data"} {
		if child := nestedObj(doc, key, key); child != nil {
			envelopes = append(envelopes, struct {
				obj  Object
				path string
			}{child, key})
		}
	}
	for _, envelope := range envelopes {
		prefix := envelope.path
		if prefix != "" {
			prefix += "."
		}
		source := nestedObj(envelope.obj, "source", prefix+"source")
		if source == nil {
			continue
		}
		candidate := nestedObj(source, "table", prefix+"source.table")
		if candidate != nil {
			if table != nil {
				return result, Fail(502, "智邦合同列表响应存在多个冲突的表格载体")
			}
			table = candidate
			tablePath = prefix + "source.table"
		}
	}
	if table == nil {
		return result, Fail(502, "智邦响应没有文档声明的 source.table")
	}
	colsRaw, ok := nestedSlice(table, "cols", tablePath+".cols")
	if !ok {
		return result, Fail(502, "智邦响应缺少表格列")
	}
	for _, rawCol := range colsRaw {
		column, isObj := rawCol.(Object)
		if !isObj || column == nil {
			return result, Fail(502, "智邦响应列定义格式无效")
		}
		id, valid := column["id"].(string)
		if !valid || strings.TrimSpace(id) == "" {
			return result, Fail(502, "智邦响应列缺少 ID")
		}
		result.columns = append(result.columns, id)
	}
	rowsRaw, ok := nestedSlice(table, "rows", tablePath+".rows")
	if !ok {
		return result, Fail(502, "智邦响应缺少表格行")
	}
	for _, raw := range rowsRaw {
		row, valid := raw.([]any)
		if !valid {
			return result, Fail(502, "智邦响应行格式不匹配")
		}
		result.rows = append(result.rows, row)
	}
	pageObj := Obj(table["page"])
	if pageObj != nil {
		var hasTotal bool
		for _, field := range []string{"recordcount", "total"} {
			rawCount, exists := pageObj[field]
			if !exists || rawCount == nil {
				continue
			}
			count, valid := contractInteger(rawCount)
			if !valid || count < 0 {
				return result, Fail(502, "智邦合同列表分页计数无效")
			}
			if hasTotal && count != result.total {
				return result, Fail(502, "智邦合同列表分页计数冲突")
			}
			result.total = count
			hasTotal = true
		}
		if index > 0 {
			// 智邦可能将请求的 50 条限制为每页 20 条。
			size := int64(result.pageSize)
			if raw, found := pageObj["pagesize"]; found {
				actual, valid := contractInteger(raw)
				if !valid || (actual != 20 && actual != 50) {
					return result, Fail(502, "智邦合同分页大小异常")
				}
				size = actual
				result.pageSize = int(size)
			}
			pages := result.total / size
			if result.total%size > 0 {
				pages++
			}
			for field, want := range map[string]int64{"pageindex": int64(index), "pagecount": pages} {
				if raw, found := pageObj[field]; found {
					actual, valid := contractInteger(raw)
					if !valid || actual != want {
						return result, Fail(502, "智邦合同分页信息不一致")
					}
				}
			}
		}
	}
	return result, nil
}

func (service *contractService) LookupContractEnvelope(ctx context.Context, token, orderID, number, customer string) (ContractLookupResult, Wire, error) {
	return service.lookupContractPages(ctx, token, orderID, number, customer, 0)
}

func (service *contractService) lookupContractPages(ctx context.Context, token, orderID, number, customer string, customerKey int64) (ContractLookupResult, Wire, error) {
	if service.columns == nil {
		return ContractLookupResult{Status: LookupTransportFailed, TransportOutcome: TransportOutcomeUnavailable, Detail: "智邦合同回查尚未配置"}, Wire{Endpoint: ContractEndpointList, TransportOutcome: TransportOutcomeUnavailable}, Fail(503, "智邦合同回查尚未配置")
	}
	readPage := func(page int) (Wire, error) {
		datas := []Object{{"id": "htbh", "val": number}, {"id": "pagesize", "val": 50}, {"id": "pageindex", "val": page}}
		path := contractListPath
		if customerKey != 0 {
			path = "/v1/mobile/salesmanage/contract/billlist.asp"
		}
		if customerKey > 0 {
			datas = append(datas, Object{"id": "datatype", "val": "tel"}, Object{"id": "ord", "val": customerKey})
		}
		return service.ReadEnvelope(ctx, ContractEndpoint{
			Kind:    ContractEndpointList,
			Method:  http.MethodPost,
			Path:    path,
			OrderID: orderID,
		}, ContractEnvelopeRequest{Body: Object{"session": token, "cmdkey": "refresh", "datas": datas}})
	}
	wire, err := readPage(1)
	res := ContractLookupResult{
		ContractNumber:   number,
		ReportedTotal:    -1,
		TransportOutcome: wire.TransportOutcome,
		RawDigest:        wire.RawDigest,
	}
	if err != nil {
		switch wire.TransportOutcome {
		case TransportOutcomeInvalidUTF8, TransportOutcomeInvalidJSON, TransportOutcomeDuplicateKey, TransportOutcomeNestedJSONInvalid, TransportOutcomeTruncated:
			res.Status = LookupInvalidEnvelope
		default:
			res.Status = LookupTransportFailed
		}
		res.Detail = err.Error()
		if wire.TransportOutcome == TransportOutcomeUnauthorized {
			return res, wire, Fail(401, "智邦会话失效，请重新登录")
		}
		if wire.TransportOutcome == TransportOutcomeForbidden {
			return res, wire, Fail(403, "当前智邦账号无权查询该档案")
		}
		return res, wire, err
	}
	table, parseErr := parseContractPage(wire, 1)
	if parseErr != nil {
		if contractStatus(parseErr) == 401 {
			res.Status = LookupTransportFailed
		} else {
			res.Status = LookupInvalidEnvelope
		}
		res.Detail = parseErr.Error()
		return res, wire, parseErr
	}
	res.RowCount = len(table.rows)
	res.ReportedTotal = table.total
	if len(table.rows) > 0 {
		for _, key := range []string{"number", "customer", "id"} {
			name := Str(service.columns[key])
			position := slices.Index(table.columns, name)
			if position < 0 || slices.Contains(table.columns[position+1:], name) {
				res.Status = LookupInvalidEnvelope
				res.Detail = "智邦合同列表列缺失或重复，请核对列映射"
				return res, wire, Fail(502, res.Detail)
			}
		}
	}
	if table.total > int64(table.pageSize) || len(table.rows) > table.pageSize {
		res.Status, res.Detail = LookupIncompletePagination, "智邦合同列表分页不完整"
		if table.total > 5000 || len(table.rows) != table.pageSize {
			return res, wire, nil
		}
		digests := []string{wire.RawDigest}
		for page := 2; int64(len(table.rows)) < table.total; page++ {
			next, problem := readPage(page)
			if problem != nil {
				res.TransportOutcome = next.TransportOutcome
				return res, next, problem
			}
			part, problem := parseContractPage(next, page)
			if problem != nil || part.pageSize != table.pageSize || part.total != table.total || !slices.Equal(part.columns, table.columns) || len(part.rows) != min(table.pageSize, int(table.total)-len(table.rows)) {
				return res, next, problem
			}
			table.rows = append(table.rows, part.rows...)
			digests = append(digests, next.RawDigest)
		}
		res.RawDigest, res.RowCount, res.Detail = storeHash(digests), len(table.rows), ""
	}
	seen := map[int64]bool{}
	var exact [][]any
	for _, row := range table.rows {
		ord, valid := contractInteger(table.cell(row, Str(service.columns["id"])))
		if !valid || ord <= 0 || seen[ord] {
			res.Status, res.Detail = LookupInvalidEnvelope, "智邦合同列表内部 ID 缺失或重复"
			return res, wire, Fail(502, res.Detail)
		}
		seen[ord] = true
		candidate := contractText(table.cell(row, Str(service.columns["number"])))
		if candidate == "" {
			res.Status = LookupInvalidEnvelope
			res.Detail = "智邦合同列表缺少合同编号"
			return res, wire, Fail(502, res.Detail)
		}
		if candidate == number {
			exact = append(exact, row)
			if id, ok := contractInteger(table.cell(row, Str(service.columns["id"]))); ok && id > 0 {
				res.CandidateOrds = append(res.CandidateOrds, id)
			}
		}
	}
	if len(exact) > 1 {
		res.Status = LookupAmbiguous
		res.Detail = "智邦存在多个同编号合同"
		return res, wire, nil
	}
	if table.total < 0 || table.total != int64(len(table.rows)) {
		res.Status = LookupIncompletePagination
		res.Detail = "智邦合同列表分页不完整"
		return res, wire, nil
	}
	if len(exact) == 0 {
		res.Status = LookupNotFound
		return res, wire, nil
	}
	client := strings.TrimSpace(contractText(table.cell(exact[0], Str(service.columns["customer"]))))
	if client == "" {
		res.Status = LookupInvalidEnvelope
		res.Detail = "智邦合同列表缺少客户名称"
		return res, wire, Fail(502, res.Detail)
	}
	res.ObservedCustomer = client
	if client != strings.TrimSpace(customer) {
		res.Status = LookupCustomerMismatch
		res.Detail = "智邦同编号合同的客户与订单不一致"
		return res, wire, nil
	}
	id, ok := contractInteger(table.cell(exact[0], Str(service.columns["id"])))
	if !ok || id <= 0 {
		res.Status = LookupInvalidEnvelope
		res.Detail = "智邦合同内部 ID 格式无效"
		return res, wire, Fail(502, res.Detail)
	}
	res.Status = LookupUniqueMatch
	res.RemoteOrd = id
	return res, wire, nil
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
	var doc Object
	var err error
	if reader, ok := service.envelopeReader(); ok && (path == contractAddPath || path == contractDetailPath) {
		kind := ContractEndpointDetail
		if path == contractAddPath {
			kind = ContractEndpointAdd
		}
		wire, wireErr := reader.ReadEnvelope(ctx, ContractEndpoint{
			Kind:   kind,
			Method: http.MethodPost,
			Path:   path,
			Token:  token,
		}, ContractEnvelopeRequest{Body: body})
		if wireErr != nil {
			switch wire.TransportOutcome {
			case TransportOutcomeUnauthorized:
				return nil, Fail(401, "智邦会话失效，请重新登录")
			case TransportOutcomeForbidden:
				return nil, Fail(403, "智邦拒绝该合同操作")
			}
			return nil, wireErr
		}
		doc = wire.Parsed
		if wire.NestedParsed != nil {
			if dataObj := Obj(wire.NestedParsed["Data"]); dataObj != nil {
				doc = Object{"Code": doc["Code"], "Msg": doc["Msg"], "Data": dataObj}
			}
		}
	} else {
		doc, err = service.app.Catalog.Bridge(ctx, "POST", path, token, body)
	}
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
