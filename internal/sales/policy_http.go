package sales

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"unicode/utf8"
)

const (
	PolicySchemaHeader  = "X-Policy-Schema"
	PolicySchemaVersion = "28"
)

func requirePolicySchema(req *http.Request) error {
	values := req.Header.Values(PolicySchemaHeader)
	if len(values) != 1 || values[0] != PolicySchemaVersion {
		return Conflict("政策配置已升级，请刷新页面后重试")
	}
	return nil
}

func RegisterPolicy(app *App, routes Routes) error {
	service := &policyService{app}
	app.Policy = service
	routes["GET /api/rebate-types"] = func(writer http.ResponseWriter, req *http.Request, user Identity) error {
		if err := Permitted(user.Staff()); err != nil {
			return err
		}
		return service.types(writer, req, user)
	}
	for pattern, handler := range (Routes{
		"GET /api/admin/rebate-types":                                         service.types,
		"POST /api/admin/rebate-types":                                        service.types,
		"GET /api/admin/rebate-rules":                                         service.listRebates,
		"POST /api/admin/rebate-rules":                                        service.saveRebate,
		"DELETE /api/admin/rebate-rules/{id}":                                 service.removeRule("rebate"),
		"GET /api/admin/gift-rules":                                           service.listGifts,
		"POST /api/admin/gift-rules":                                          service.saveGift,
		"DELETE /api/admin/gift-rules/{id}":                                   service.removeRule("gift"),
		"POST /api/admin/rules/bulk":                                          service.bulkRules,
		"GET /api/admin/customer-policy-overview":                             service.customerPolicyOverview,
		"GET /api/admin/customer-policies/{customer_id}":                      service.remarks,
		"PUT /api/admin/customer-policies/{customer_id}":                      service.saveCustomer,
		"GET /api/admin/freight":                                              service.listFreight(false),
		"GET /api/admin/freight/manual":                                       service.listFreight(true),
		"POST /api/admin/freight/manual/{id}/adopt":                           service.freight,
		"PUT /api/admin/freight/{customer_id}/{product_id}":                   service.freight,
		"DELETE /api/admin/freight/{customer_id}/{product_id}":                service.freight,
		"GET /api/admin/rules":                                                service.legacyList,
		"POST /api/admin/rules/{customer_id}/{product_id}":                    service.legacyRule,
		"DELETE /api/admin/rules/{customer_id}/{product_id}":                  service.legacyRule,
		"GET /api/admin/default-rules":                                        service.defaults,
		"POST /api/admin/default-rules/category":                              service.category,
		"POST /api/admin/default-rules/product/{product_id}":                  service.product,
		"DELETE /api/admin/default-rules/product/{product_id}":                service.product,
		"GET /api/admin/rebate-policies":                                      service.legacyRates,
		"POST /api/admin/rebate-policies/{customer_id}/{product_id}/{kind}":   service.legacyRates,
		"DELETE /api/admin/rebate-policies/{customer_id}/{product_id}/{kind}": service.legacyRates,
	}) {
		isWrite := !strings.HasPrefix(pattern, "GET ") && pattern != "POST /api/admin/rebate-types"
		routes[pattern] = func(writer http.ResponseWriter, req *http.Request, user Identity) error {
			if !user.Admin {
				return Fail(403, "只有管理员可以修改和查看规则")
			}
			if isWrite {
				if err := requirePolicySchema(req); err != nil {
					return err
				}
			}
			return handler(writer, req, user)
		}
	}
	return nil
}

func (service *policyService) bulkRules(writer http.ResponseWriter, req *http.Request, user Identity) error {
	var input struct {
		Kind        string                 `json:"kind" policy:"optional"`
		Action      string                 `json:"action"`
		IDs         []int64                `json:"ids" policy:"optional"`
		CustomerIDs []int64                `json:"customer_ids" policy:"optional"`
		Kinds       []string               `json:"kinds" policy:"optional"`
		Expected    []customerRuleRevision `json:"expected" policy:"optional"`
	}
	if err := policyBody(req, &input, policyStrict); err != nil {
		return err
	}
	if input.CustomerIDs != nil {
		return service.customerBulkRules(writer, req, user, input.CustomerIDs, input.Kinds, input.Action, input.Expected)
	}
	if input.Kind != "rebate" && input.Kind != "gift" {
		return Bad("规则类型无效")
	}
	if input.Action != "disable" && input.Action != "delete" {
		return Bad("批量操作无效")
	}
	if len(input.IDs) == 0 || len(input.IDs) > 500 {
		return Bad("请选择 1 至 500 条规则")
	}
	seen := map[int64]bool{}
	for _, id := range input.IDs {
		if !ValidID(id) || seen[id] {
			return Bad("规则 ID 无效或重复")
		}
		seen[id] = true
	}
	changed := 0
	err := service.write(req.Context(), func(db policyDB) error {
		table, kind := "rebate_rules", "rebate"
		if input.Kind == "gift" {
			table, kind = "gift_rules_v2", "gift"
		}
		for _, id := range input.IDs {
			if input.Action == "delete" {
				if err := policyDelete(req.Context(), db, kind, id, user.Username); err != nil {
					return err
				}
				changed++
				continue
			}
			var version int64
			var enabled bool
			if err := db.QueryRowContext(req.Context(), "SELECT version,enabled FROM "+table+" WHERE id=?", id).Scan(&version, &enabled); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return Missing("所选规则已不存在，未执行批量操作")
				}
				return err
			}
			if !enabled {
				continue
			}
			if _, err := db.ExecContext(req.Context(), "UPDATE "+table+" SET enabled=0,version=version+1,updated_by=?,updated_at=? WHERE id=?", user.Username, Timestamp(), id); err != nil {
				return err
			}
			if err := policyAudit(req.Context(), db, kind, id, version+1, "save", Object{"enabled": false, "bulk_action": "disable"}, user.Username); err != nil {
				return err
			}
			changed++
		}
		return nil
	})
	if err != nil {
		return err
	}
	return JSON(writer, 200, Object{"action": input.Action, "kind": input.Kind, "requested": len(input.IDs), "changed": changed})
}

func (service *policyService) write(ctx context.Context, apply func(policyDB) error) error {
	conn, err := service.app.DB.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if err = apply(conn); err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, "COMMIT")
	committed = err == nil
	return err
}

func policyAt(err error, path string) error {
	var api *APIError
	if !errors.As(err, &api) {
		api = Fail(500, "数据库操作失败")
	}
	copyError := *api
	copyError.Path = path
	return &copyError
}

func policyIDs(req *http.Request) (int64, int64, error) {
	customer, err := PathID(req, "customer_id")
	if err != nil {
		return 0, 0, err
	}
	product, err := PathID(req, "product_id")
	return customer, product, err
}

type policyBodyMode int

const (
	policyStandard policyBodyMode = iota
	policyStrict
	policyCombined
)

func policyBody(req *http.Request, dest any, mode policyBodyMode) error {
	if err := jsonContent(req); err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(req.Body, 2<<20+1))
	if err != nil || len(data) > 2<<20 {
		return extraction(413, "Failed to buffer the request body: length limit exceeded")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	strict := mode == policyCombined
	if req.URL.Path == "/api/admin/rules/bulk" {
		strict = false
	}
	if utf8.Valid(data) && policyShape(decoder, reflect.TypeOf(dest).Elem(), false, strict) && Decode(data, dest) == nil {
		return nil
	}
	switch mode {
	case policyCombined:
		return Bad("请求体格式不正确，请核对字段名称与数据类型后重试")
	case policyStrict:
		return Bad("请求体格式不正确：请核对字段名称与数据类型后重试")
	default:
		return extraction(422, "Failed to deserialize the JSON body into the target type")
	}
}

func policyShape(decoder *json.Decoder, typ reflect.Type, nullable, strict bool) bool {
	token, err := decoder.Token()
	if err != nil {
		return false
	}
	if token == nil {
		return nullable || typ.Kind() == reflect.Pointer
	}
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch typ.Kind() {
	case reflect.Struct:
		if token != json.Delim('{') {
			return false
		}
		fields := map[string]reflect.StructField{}
		for index := 0; index < typ.NumField(); index++ {
			field := typ.Field(index)
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if name != "-" {
				fields[name] = field
			}
		}
		seen := map[string]bool{}
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return false
			}
			name := Str(key)
			if name == "unit_id" || name == "buy_unit_id" || name == "gift_unit_id" {
				return false
			}
			field, known := fields[name]
			if !known {
				if strict {
					return false
				}
				var ignore json.RawMessage
				if decoder.Decode(&ignore) != nil {
					return false
				}
				continue
			}
			if seen[name] || !policyShape(decoder, field.Type, field.Tag.Get("policy") == "optional", strict) {
				return false
			}
			seen[name] = true
		}
		for name, field := range fields {
			tag := field.Tag.Get("policy")
			if !seen[name] && (tag == "required" || tag == "" && field.Type.Kind() != reflect.Pointer) {
				return false
			}
		}
	case reflect.Slice:
		if token != json.Delim('[') {
			return false
		}
		for decoder.More() {
			if !policyShape(decoder, typ.Elem(), false, strict) {
				return false
			}
		}
	default:
		return true
	}
	_, err = decoder.Token()
	return err == nil
}

func (service *policyService) types(writer http.ResponseWriter, req *http.Request, user Identity) error {
	ctx := req.Context()
	if req.Method == "GET" || req.Method == "HEAD" {
		types, err := policyRows(ctx, service.app.DB, "SELECT id,name FROM rebate_types ORDER BY id")
		if err != nil {
			return err
		}
		return JSON(writer, 200, types)
	}
	var input struct {
		Name string `json:"name"`
	}
	if err := policyBody(req, &input, policyStandard); err != nil {
		return err
	}
	name := strings.TrimSpace(input.Name)
	if !policyText(name, 40) {
		return Bad("返利种类名称须为 1 至 40 个字符")
	}
	var id int64
	status := 200
	err := service.app.DB.QueryRowContext(ctx, "INSERT INTO rebate_types(name) VALUES(?) ON CONFLICT(name) DO NOTHING RETURNING id", name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		status = 400
		id, err = policyTypeID(ctx, service.app.DB, name)
	}
	if err != nil {
		return err
	}
	return JSON(writer, status, Object{"id": id, "name": name})
}

func (service *policyService) removeRule(kind string) Handler {
	return func(writer http.ResponseWriter, req *http.Request, user Identity) error {
		id, err := PathID(req, "id")
		if err != nil {
			return err
		}
		err = service.write(req.Context(), func(db policyDB) error { return policyDelete(req.Context(), db, kind, id, user.Username) })
		if err != nil {
			return err
		}
		return NoContent(writer)
	}
}
