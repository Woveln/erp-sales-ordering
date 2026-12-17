package sales

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

const contractFulfillmentAge = 24 * 3600

type contractStored struct {
	section        string
	attemptedAt    int64
	verifiedAt     *int64
	source         string
	entries, issue *string
}

func (service *contractService) fulfillmentRoutes(routes Routes) {
	routes["GET /api/orders/{id}/fulfillment"] = service.readFulfillment
	routes["POST /api/orders/{id}/fulfillment"] = service.importFulfillment
	routes["POST /api/orders/{id}/fulfillment/refresh-shipment"] = service.refreshShipment
}
func (service *contractService) importFulfillment(writer http.ResponseWriter, req *http.Request, user Identity) error {
	if err := Permitted(user.Admin); err != nil {
		return err
	}
	var input contractImport
	if err := Body(req, &input); err != nil {
		return err
	}
	if err := service.store(req.Context(), req.PathValue("id"), input, true); err != nil {
		return err
	}
	return NoContent(writer)
}
func (service *contractService) readFulfillment(writer http.ResponseWriter, req *http.Request, user Identity) error {
	order, err := ReadOrder(req.Context(), service.app.DB, req.PathValue("id"), user)
	if err != nil {
		return err
	}
	status := "pending"
	if order["zhibang_number"] == nil {
		status = "not_linked"
	}
	result := Object{"production": Object{"status": status, "entries": []any{}}, "shipment": Object{"status": status, "entries": []any{}}}
	rows, err := service.app.DB.QueryContext(req.Context(), "SELECT section,attempted_at,verified_at,source,entries,issue FROM fulfillment_snapshots WHERE order_id=?", order["id"])
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var stored contractStored
		if err = rows.Scan(&stored.section, &stored.attemptedAt, &stored.verifiedAt, &stored.source, &stored.entries, &stored.issue); err != nil {
			return err
		}
		section := stored.section
		result[section], err = stored.output(user)
		if err != nil {
			return err
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	return JSON(writer, 200, result)
}
func (stored contractStored) output(user Identity) (Object, error) {
	entries := []any{}
	if stored.entries != nil {
		if Decode([]byte(*stored.entries), &entries) != nil || entries == nil {
			return nil, Fail(500, "订单数据无法读取")
		}
	}
	if !user.Staff() {
		for _, raw := range entries {
			entry := Obj(raw)
			for _, key := range []string{"id", "number", "title", "preplan_numbers", "approval_status", "contract_ids"} {
				delete(entry, key)
			}
			for _, line := range Objects(entry["lines"]) {
				delete(line, "id")
				delete(line, "contract_id")
			}
		}
	}
	status := "available"
	if stored.issue != nil {
		status = "error"
	} else if stored.verifiedAt != nil && time.Now().Unix()-*stored.verifiedAt > contractFulfillmentAge {
		status = "stale"
	} else if len(entries) == 0 {
		status = "empty"
	}
	var verified any
	if stored.verifiedAt != nil {
		verified = time.Unix(*stored.verifiedAt, 0).UTC().Format(time.RFC3339)
	}
	result := Object{"status": status, "entries": entries, "verified_at": verified}
	if user.Staff() {
		result["last_attempt_at"] = time.Unix(stored.attemptedAt, 0).UTC().Format(time.RFC3339)
		if stored.issue == nil {
			result["issue"] = nil
		} else {
			result["issue"] = *stored.issue
		}
	}
	return result, nil
}

type contractFulfillmentLine struct {
	ID         string  `json:"id"`
	ContractID *string `json:"contract_id"`
	Code       string  `json:"product_code"`
	Name       string  `json:"product_name"`
	Unit       string  `json:"unit"`
	Quantity   int64   `json:"quantity_millis"`
	Date       *string `json:"delivery_date"`
}
type contractPlan struct {
	ID        string                    `json:"id"`
	Number    string                    `json:"number"`
	Title     string                    `json:"title"`
	Status    string                    `json:"approval_status"`
	Contracts []string                  `json:"contract_ids"`
	Preplans  []string                  `json:"preplan_numbers"`
	Lines     []contractFulfillmentLine `json:"lines"`
}
type contractShipment struct {
	ID     string                    `json:"id"`
	Number string                    `json:"number"`
	Date   string                    `json:"shipped_date"`
	Lines  []contractFulfillmentLine `json:"lines"`
}
type contractUpdate struct {
	Section   string             `json:"section"`
	Plans     []contractPlan     `json:"plans"`
	Shipments []contractShipment `json:"shipments"`
	Failed    *string            `json:"failed_section"`
	Issue     *string            `json:"issue"`
}
type contractImport struct {
	Number   string         `json:"contract_number"`
	ID       string         `json:"contract_id"`
	Source   string         `json:"source"`
	Observed time.Time      `json:"observed_at"`
	Update   contractUpdate `json:"update"`
}

func (input *contractImport) UnmarshalJSON(raw []byte) error {
	type wire contractImport
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode((*wire)(input)); err != nil {
		return err
	}
	invalid := errors.New("履约记录缺少必填字段或格式无效")
	var fields Object
	if err := Decode(raw, &fields); err != nil {
		return err
	}
	for _, key := range []string{"contract_number", "contract_id", "source", "observed_at", "update"} {
		if fields[key] == nil {
			return invalid
		}
	}
	update := Obj(fields["update"])
	validDate := func(value string) bool { _, err := time.Parse(time.DateOnly, value); return err == nil }
	var entries []Object
	switch input.Update.Section {
	case "production":
		if len(update) != 2 || input.Update.Plans == nil {
			return invalid
		}
		entries = Objects(update["plans"])
		for _, entry := range entries {
			_, hasPreplans := entry["preplan_numbers"]
			if entry["title"] == nil || entry["approval_status"] == nil || entry["contract_ids"] == nil || hasPreplans && entry["preplan_numbers"] == nil {
				return invalid
			}
		}
	case "shipment":
		if len(update) != 2 || input.Update.Shipments == nil {
			return invalid
		}
		entries = Objects(update["shipments"])
		for _, entry := range entries {
			if !validDate(Str(entry["shipped_date"])) {
				return invalid
			}
		}
	case "failure":
		if len(update) != 3 || !slices.Contains([]string{"production", "shipment"}, Str(update["failed_section"])) || !slices.Contains([]string{"unavailable", "incomplete", "access_denied", "format_changed"}, Str(update["issue"])) {
			return invalid
		}
	default:
		return invalid
	}
	for _, entry := range entries {
		if entry["id"] == nil || entry["number"] == nil || entry["lines"] == nil {
			return invalid
		}
		for _, line := range Objects(entry["lines"]) {
			for _, key := range []string{"id", "product_code", "product_name", "unit", "quantity_millis"} {
				if line[key] == nil {
					return invalid
				}
			}
			if line["delivery_date"] != nil && !validDate(Str(line["delivery_date"])) {
				return invalid
			}
		}
	}
	return nil
}

func contractFulfillmentLines(lines []contractFulfillmentLine, contract string) ([]contractFulfillmentLine, error) {
	ids := map[string]bool{}
	if len(lines) > 1000 {
		return nil, Bad("履约明细含重复或无效的行")
	}
	for _, line := range lines {
		if !contractValidName(line.ID, 100) || ids[line.ID] || !contractValidName(line.Code, 100) || !contractValidName(line.Name, 200) || !contractValidName(line.Unit, 50) || line.Quantity < 1 || line.Quantity > 1_000_000_000_000 {
			return nil, Bad("履约明细含重复或无效的行")
		}
		ids[line.ID] = true
	}
	lines = slices.DeleteFunc(lines, func(line contractFulfillmentLine) bool { return line.ContractID == nil || *line.ContractID != contract })
	return lines, nil
}
func (service *contractService) store(ctx context.Context, id string, input contractImport, attach bool) error {
	if !contractValidName(input.Source, 100) || input.Observed.After(time.Now().Add(5*time.Minute)) || input.Observed.Unix() <= 0 {
		return Bad("请填写有效的履约来源、合同内部 ID 和核对时间")
	}
	remote, err := strconv.ParseInt(input.ID, 10, 64)
	if err != nil || remote <= 0 || strconv.FormatInt(remote, 10) != input.ID {
		return Bad("请填写有效的履约来源、合同内部 ID 和核对时间")
	}
	var entries string
	var entriesValue any
	var issue *string
	switch input.Update.Section {
	case "production":
		plans, ids := input.Update.Plans, map[string]bool{}
		if len(plans) > 100 {
			return Bad("生产计划含重复或无效记录")
		}
		for _, plan := range plans {
			if !contractValidName(plan.ID, 100) || ids[plan.ID] || !contractValidName(plan.Number, 100) || !contractValidName(plan.Title, 200) || !contractValidName(plan.Status, 100) || len(plan.Preplans) > 100 || slices.ContainsFunc(plan.Preplans, func(number string) bool { return !contractValidName(number, 100) }) {
				return Bad("生产计划含重复或无效记录")
			}
			ids[plan.ID] = true
		}
		for index := range plans {
			if !slices.Contains(plans[index].Contracts, input.ID) {
				return Bad("生产计划缺少已确认的合同关联")
			}
			plans[index].Contracts = []string{input.ID}
			if plans[index].Preplans == nil {
				plans[index].Preplans = []string{}
			}
			plans[index].Lines, err = contractFulfillmentLines(plans[index].Lines, input.ID)
			if err != nil {
				return err
			}
		}
		data, _ := json.Marshal(plans)
		entries = string(data)
	case "shipment":
		shipments, ids := input.Update.Shipments, map[string]bool{}
		if len(shipments) > 100 {
			return Bad("发货单含重复或无效记录")
		}
		for _, shipment := range shipments {
			if !contractValidName(shipment.ID, 100) || ids[shipment.ID] || !contractValidName(shipment.Number, 100) {
				return Bad("发货单含重复或无效记录")
			}
			ids[shipment.ID] = true
		}
		for index := range shipments {
			shipments[index].Lines, err = contractFulfillmentLines(shipments[index].Lines, input.ID)
			if err != nil {
				return err
			}
			if len(shipments[index].Lines) == 0 {
				return Bad("发货单缺少已确认归属的明细")
			}
		}
		data, _ := json.Marshal(shipments)
		entries = string(data)
	case "failure":
		if input.Update.Failed == nil || input.Update.Issue == nil || (*input.Update.Failed != "production" && *input.Update.Failed != "shipment") || !slices.Contains([]string{"unavailable", "incomplete", "access_denied", "format_changed"}, *input.Update.Issue) {
			return Bad("履约同步失败状态无效")
		}
		issue = input.Update.Issue
		input.Update.Section = *input.Update.Failed
	default:
		return Bad("履约更新类型无效")
	}
	tx, err := service.app.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var number, contractID sql.NullString
	if err = tx.QueryRowContext(ctx, "SELECT zhibang_number,zhibang_id FROM contract_exports WHERE order_id=?", id).Scan(&number, &contractID); errors.Is(err, sql.ErrNoRows) {
		return Missing("订单未关联合同")
	}
	if err != nil {
		return err
	}
	if !number.Valid || number.String != input.Number {
		return Conflict("履约数据必须对应订单已关联的智邦合同")
	}
	if contractID.Valid {
		if contractID.String != input.ID {
			return Conflict("履约数据的合同内部 ID 与订单不同")
		}
	} else if issue != nil || !attach {
		return Conflict("请先核实人工登记合同的内部 ID")
	} else {
		if err = ensureNoOpenContractClaim(ctx, tx, id, false); err != nil {
			return err
		}
		var duplicate bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM contract_exports WHERE zhibang_id=?)", input.ID).Scan(&duplicate); err != nil {
			return err
		}
		if duplicate {
			return Conflict("该智邦合同内部 ID 已关联其他订单")
		}
		if _, err = tx.ExecContext(ctx, "UPDATE contract_exports SET zhibang_id=? WHERE order_id=?", input.ID, id); err != nil {
			return err
		}
	}
	var section string
	var attempted int64
	var verified *int64
	var source string
	var previousEntries, previousIssue *string
	err = tx.QueryRowContext(ctx, "SELECT section,attempted_at,verified_at,source,entries,issue FROM fulfillment_snapshots WHERE order_id=? AND section=?", id, input.Update.Section).Scan(&section, &attempted, &verified, &source, &previousEntries, &previousIssue)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	observed := input.Observed.Unix()
	if err == nil && observed <= attempted {
		if observed == attempted && input.Source == source && (issue == nil && previousIssue == nil || issue != nil && previousIssue != nil && *issue == *previousIssue) && (issue != nil || previousEntries != nil && entries == *previousEntries) {
			return nil
		}
		return Conflict("存在同时间或较新的履约同步记录")
	}
	var verifiedValue any
	if issue == nil {
		verifiedValue = observed
		entriesValue = entries
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO fulfillment_snapshots(order_id,section,attempted_at,verified_at,source,entries,issue) VALUES(?,?,?,?,?,?,?) ON CONFLICT(order_id,section) DO UPDATE SET attempted_at=excluded.attempted_at, source=excluded.source, issue=excluded.issue, verified_at=COALESCE(excluded.verified_at,fulfillment_snapshots.verified_at), entries=COALESCE(excluded.entries,fulfillment_snapshots.entries)", id, input.Update.Section, observed, verifiedValue, input.Source, entriesValue, issue); err != nil {
		return err
	}
	return tx.Commit()
}

func (service *contractService) refreshShipment(writer http.ResponseWriter, req *http.Request, user Identity) error {
	if err := Permitted(user.Admin); err != nil {
		return err
	}
	if service.shipment == nil {
		return Fail(503, "未启用智邦发货同步")
	}
	order, err := ReadOrder(req.Context(), service.app.DB, req.PathValue("id"), user)
	if err != nil {
		return err
	}
	if order["zhibang_number"] == nil || order["zhibang_id"] == nil {
		return Conflict("请先核实并关联合同内部 ID")
	}
	if err = service.sync(req.Context(), Str(order["id"]), Str(order["zhibang_number"]), Str(order["zhibang_id"])); err != nil {
		return err
	}
	return NoContent(writer)
}
func (service *contractService) sync(ctx context.Context, id, number, contract string) error {
	observed := time.Now().UTC()
	shipCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	shipped, err := service.shipped(shipCtx, contract)
	if errors.Is(shipCtx.Err(), context.DeadlineExceeded) {
		err = context.DeadlineExceeded
	}
	update := contractUpdate{Section: "shipment", Shipments: shipped}
	if err != nil {
		issue := "incomplete"
		if code := contractStatus(err); code == 401 || code == 403 {
			issue = "access_denied"
		} else if errors.Is(err, context.DeadlineExceeded) {
			issue = "unavailable"
		}
		section := "shipment"
		update = contractUpdate{Section: "failure", Failed: &section, Issue: &issue}
	}
	problem := service.store(ctx, id, contractImport{Number: number, ID: contract, Source: "智邦发货 OpenAPI", Observed: observed, Update: update}, false)
	if problem != nil {
		return problem
	}
	if err != nil {
		return Fail(502, "智邦发货同步失败，请查看履约状态")
	}
	return nil
}

type contractShipmentRow struct {
	table contractTable
	cells []any
}

func (service *contractService) pages(ctx context.Context, path string, filters []Object, limit int, idKey string) ([]contractShipmentRow, error) {
	var result []contractShipmentRow
	seen := map[int64]bool{}
	total := -1
	for page := 1; page <= 1000; page++ {
		table, err := service.list(ctx, path, "", filters, page)
		if err != nil {
			return nil, err
		}
		if table.total > int64(limit) || table.total < 0 {
			return nil, Fail(502, "智邦履约分页缺少总数或超出单次范围")
		}
		if total >= 0 && int64(total) != table.total || len(table.rows) > 50 {
			return nil, Fail(502, "智邦履约分页总数已改变")
		}
		total = int(table.total)
		if len(table.rows) == 0 {
			if table.total != int64(len(result)) {
				return nil, Fail(502, "智邦档案分页提前结束")
			}
			return result, nil
		}
		for _, row := range table.rows {
			id, ok := contractInteger(table.cell(row, Str(service.shipment[idKey])))
			if !ok || id <= 0 {
				return nil, Fail(502, "智邦发货响应的 ID 无效")
			}
			if seen[id] {
				return nil, Fail(502, "智邦档案分页出现重复，请核对分页参数")
			}
			seen[id] = true
			result = append(result, contractShipmentRow{table, row})
		}
		if len(result) == total {
			return result, nil
		}
		if len(result) > total {
			return nil, Fail(502, "智邦档案分页总数不一致")
		}
	}
	return nil, Fail(502, "智邦档案超过单次同步的分页上限")
}
func (service *contractService) shipped(ctx context.Context, contract string) ([]contractShipment, error) {
	c := service.shipment
	field := func(table contractTable, row []any, key string) (any, error) {
		name := Str(c[key])
		if table.cell(row, name) == nil {
			return nil, Fail(502, "智邦发货响应缺少已配置的列或列重复")
		}
		return table.cell(row, name), nil
	}
	text := func(table contractTable, row []any, key string) (string, error) {
		value, err := field(table, row, key)
		if err != nil {
			return "", err
		}
		result := strings.TrimSpace(contractText(value))
		if result == "" {
			return "", Fail(502, "智邦发货响应存在空字段")
		}
		return result, nil
	}
	positive := func(table contractTable, row []any, key string) (int64, error) {
		value, err := field(table, row, key)
		if err != nil {
			return 0, err
		}
		result, _ := contractInteger(value)
		if result <= 0 {
			return 0, Fail(502, "智邦发货响应的 ID 无效")
		}
		return result, nil
	}
	headers, err := service.pages(ctx, "/sysa/mobilephone/storemanage/sent/list.asp", []Object{{"id": "datatype", "val": "contract"}, {"id": "ord", "val": contract}}, 100, "id")
	if err != nil {
		return nil, err
	}
	documents := []contractShipment{}
	for _, raw := range headers {
		headerTable, row := raw.table, raw.cells
		number, err := text(headerTable, row, "number")
		if err != nil {
			return nil, err
		}
		id, err := positive(headerTable, row, "id")
		if err != nil {
			return nil, err
		}
		date, err := text(headerTable, row, "actual_date")
		if err != nil || len(date) < 10 {
			return nil, Fail(502, "智邦实发日期无效")
		}
		if _, err = time.Parse(time.DateOnly, date[:10]); err != nil {
			return nil, Fail(502, "智邦实发日期无效")
		}
		documents = append(documents, contractShipment{ID: strconv.FormatInt(id, 10), Number: number, Date: date[:10]})
	}
	for index := range documents {
		doc := &documents[index]
		lines, err := service.pages(ctx, "/sysa/mobilephone/storemanage/sent/moresendlist.asp", []Object{{"id": "ord", "val": doc.ID}}, 1000, "line_id")
		if err != nil {
			return nil, err
		}
		for _, raw := range lines {
			first, row := raw.table, raw.cells
			lineID, err := positive(first, row, "line_id")
			if err != nil {
				return nil, err
			}
			contractID, err := positive(first, row, "line_contract_id")
			if err != nil {
				return nil, err
			}
			if strconv.FormatInt(contractID, 10) != contract {
				continue
			}
			code, err := text(first, row, "product_code")
			if err != nil {
				return nil, err
			}
			name, err := text(first, row, "product_name")
			if err != nil {
				return nil, err
			}
			unit, err := text(first, row, "unit")
			if err != nil {
				return nil, err
			}
			raw, err := field(first, row, "quantity")
			if err != nil {
				return nil, err
			}
			quantity, err := contractQuantityMilli(raw)
			if err != nil {
				return nil, err
			}
			identity := strconv.FormatInt(contractID, 10)
			doc.Lines = append(doc.Lines, contractFulfillmentLine{ID: strconv.FormatInt(lineID, 10), ContractID: &identity, Code: code, Name: name, Unit: unit, Quantity: quantity})
		}
		if len(doc.Lines) == 0 {
			return nil, Fail(502, "智邦发货单缺少明确属于该合同的发货行")
		}
	}
	return documents, nil
}
func contractQuantityMilli(value any) (int64, error) {
	text := contractText(value)
	if strings.Contains(text, ",") {
		whole, fraction, _ := strings.Cut(text, ".")
		groups := strings.Split(whole, ",")
		if len(groups[0]) > 3 || !contractDigits(groups[0]) || slices.ContainsFunc(groups[1:], func(group string) bool { return len(group) != 3 || !contractDigits(group) }) || fraction != "" && !contractDigits(fraction) {
			return 0, Fail(502, "智邦实发数量超出精度或范围")
		}
		text = strings.ReplaceAll(text, ",", "")
	}
	result, ok := contractScale(text, 3)
	if !ok || result < 1 || result > 1_000_000_000_000 {
		return 0, Fail(502, "智邦实发数量超出精度或范围")
	}
	return result, nil
}
func StartShipment(ctx context.Context, app *App) {
	service, ok := app.Contract.(*contractService)
	if !ok || service.shipment == nil {
		return
	}
	go func() {
		for {
			rows, err := app.DB.QueryContext(ctx, "SELECT c.order_id,c.zhibang_number,c.zhibang_id FROM contract_exports c LEFT JOIN fulfillment_snapshots f ON f.order_id=c.order_id AND f.section='shipment' WHERE c.zhibang_number IS NOT NULL AND c.zhibang_id IS NOT NULL AND COALESCE(f.attempted_at,0) <= ? ORDER BY COALESCE(f.attempted_at,0),c.order_id LIMIT 8", time.Now().Unix()-int64(service.interval/time.Second))
			if err == nil {
				type target struct{ id, number, contract string }
				var targets []target
				for rows.Next() {
					var item target
					if rows.Scan(&item.id, &item.number, &item.contract) == nil {
						targets = append(targets, item)
					}
				}
				rows.Close()
				for _, item := range targets {
					if err := service.sync(ctx, item.id, item.number, item.contract); err != nil && contractStatus(err) != 409 {
						contractLog("shipment sync could not record local result (" + strconv.Itoa(contractStatus(err)) + ")")
					}
				}
			} else {
				contractLog("shipment sync could not load local orders: " + err.Error())
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(service.interval):
			}
		}
	}()
}
func contractLog(text string) { fmt.Fprintln(os.Stderr, text) }
