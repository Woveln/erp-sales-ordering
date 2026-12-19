package sales

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

type reportReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func reportMonth(query url.Values) (string, error) {
	if !query.Has("month") {
		return LocalTime().Format("2006-01"), nil
	}
	raw := query.Get("month")
	if len(raw) != 7 {
		return "", Bad("月份格式为 YYYY-MM")
	}
	if _, err := time.Parse("2006-01", raw); err != nil {
		return "", Bad("月份格式为 YYYY-MM")
	}
	return raw, nil
}
func reportContains(value, query string) bool {
	return strings.Contains(strings.ToLower(value), strings.ToLower(strings.TrimSpace(query)))
}
func reportDescending(direction string) bool { return direction == "desc" }
func reportStateLabel(state string) string {
	switch state {
	case "pending":
		return "待审核"
	case "approved":
		return "已审核"
	case "returned":
		return "已退回"
	case "cancelled":
		return "已取消"
	}
	return state
}
func reportGiftOrigin(line Object) string {
	if line["gift"] == true && Str(line["rule_source"]) == "manual" {
		return "手工赠送"
	}
	return "搭赠"
}
func reportOrders(ctx context.Context, db reportReader, query url.Values, user Identity, approvedMonth string) ([]Object, error) {
	month := ""
	if query.Has("month") {
		var err error
		month, err = reportMonth(query)
		if err != nil {
			return nil, err
		}
	}
	from, to := strings.TrimSpace(first(query, "date_from")), strings.TrimSpace(first(query, "date_to"))
	if from != "" {
		if _, err := time.Parse(time.DateOnly, from); err != nil {
			return nil, Bad("开始日期格式为 YYYY-MM-DD")
		}
	}
	if to != "" {
		if _, err := time.Parse(time.DateOnly, to); err != nil {
			return nil, Bad("截止日期格式为 YYYY-MM-DD")
		}
	}
	if from != "" && to != "" && from > to {
		return nil, Bad("开始日期不能晚于截止日期")
	}
	statement := orderFields
	args := []any{user.Finance(), user.CustomerID, user.CustomerID, user.Username}
	if approvedMonth != "" {
		statement += " AND substr(o.approved_at,1,7)=?"
		args = append(args, approvedMonth)
	}
	if search := strings.TrimSpace(query.Get("search")); search != "" {
		statement += ` AND (instr(o.number,?)>0 OR instr(COALESCE(e.zhibang_number,''),?)>0 OR instr(json_extract(o.snapshot,'$.customer_name'),?)>0)`
		args = append(args, search, search, search)
	}
	if month != "" {
		statement += " AND substr(o.created_at,1,7)=?"
		args = append(args, month)
	}
	if from != "" {
		statement += " AND substr(o.created_at,1,10)>=?"
		args = append(args, from)
	}
	if to != "" {
		statement += " AND substr(o.created_at,1,10)<=?"
		args = append(args, to)
	}
	if raw := query.Get("customer_id"); query.Has("customer_id") {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return nil, Bad("客户编号无效")
		}
		statement += " AND o.customer_id=?"
		args = append(args, id)
	}
	if state := query.Get("state"); query.Has("state") {
		statement += " AND o.state=?"
		args = append(args, state)
	}
	if operator := strings.TrimSpace(first(query, "operator")); operator != "" {
		statement += " AND o.created_by=?"
		args = append(args, operator)
	}
	if status := first(query, "contract_status"); status != "" {
		statement += ` AND o.state='approved' AND CASE WHEN e.zhibang_number IS NOT NULL THEN 'linked' WHEN e.submitted_payload IS NOT NULL THEN 'uncertain' ELSE 'pending' END=?`
		args = append(args, status)
	}
	if raw := first(query, "has_gifts"); raw != "" {
		gift, err := strconv.ParseBool(raw)
		if err != nil {
			return nil, Bad("赠品筛选值无效")
		}
		statement += ` AND EXISTS(SELECT 1 FROM json_each(o.snapshot,'$.lines') AS line WHERE json_extract(line.value,'$.gift')=1)=?`
		args = append(args, gift)
	}
	rows, err := db.QueryContext(ctx, statement+" ORDER BY o.created_at DESC,o.number DESC", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Object{}
	for rows.Next() {
		order, err := scanOrder(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, order)
	}
	return result, rows.Err()
}
func first(query map[string][]string, key string) string {
	values := query[key]
	if len(values) == 0 {
		return ""
	}
	return values[0]
}
func reportGifts(ctx context.Context, db reportReader, query url.Values, user Identity, approvedMonth string) ([]Object, error) {
	origin := query.Get("gift_origin")
	if query.Has("gift_origin") && origin != "manual" && origin != "automatic" {
		return nil, Bad("赠送来源无效")
	}
	filters := url.Values{}
	for _, field := range strings.Fields("month date_from date_to customer_id state search") {
		if query.Has(field) {
			filters[field] = query[field]
		}
	}
	orders, err := reportOrders(ctx, db, filters, user, approvedMonth)
	if err != nil {
		return nil, err
	}
	customer, order, product, source, policy := first(query, "customer"), first(query, "order"), first(query, "product"), first(query, "source"), first(query, "policy")
	rows := []Object{}
	for _, entry := range orders {
		snapshot := Obj(entry["snapshot"])
		customerName := Str(snapshot["customer_name"])
		contract := Str(entry["zhibang_number"])
		if !reportContains(customerName, customer) || !(reportContains(Str(entry["number"]), order) || reportContains(contract, order)) {
			continue
		}
		lines := Objects(snapshot["lines"])
		for _, line := range lines {
			if line["gift"] != true {
				continue
			}
			sourceName := Str(line["rule_source"]) == "manual"
			if origin == "automatic" && sourceName || origin == "manual" && !sourceName {
				continue
			}
			related := Object{}
			for _, candidate := range lines {
				if candidate["gift"] != true && Int(candidate["product_id"]) == Int(line["source_product_id"]) {
					related = candidate
					break
				}
			}
			code, name := Str(related["code"]), Str(related["name"])
			if !reportContains(Str(line["code"]), product) && !reportContains(Str(line["name"]), product) || !reportContains(code, source) && !reportContains(name, source) || !reportContains(Str(line["policy"]), policy) {
				continue
			}
			date := Str(entry["created_at"])
			if approvedMonth != "" && entry["approved_at"] != nil {
				date = Str(entry["approved_at"])
			}
			rows = append(rows, Object{"customer_id": entry["customer_id"], "order_id": entry["id"], "number": entry["number"], "customer": customerName, "date": date, "state": entry["state"], "zhibang_number": entry["zhibang_number"], "source_code": code, "source_name": name, "line": line})
		}
	}
	key, direction := first(query, "sort"), first(query, "direction")
	if key != "" {
		sort.SliceStable(rows, func(i, j int) bool {
			left, right := rows[i], rows[j]
			comparison := 0
			switch key {
			case "customer":
				comparison = strings.Compare(Str(left["customer"]), Str(right["customer"]))
			case "product":
				comparison = strings.Compare(Str(Obj(left["line"])["name"]), Str(Obj(right["line"])["name"]))
			case "quantity":
				comparison = reportCompare(Int(Obj(left["line"])["quantity"]), Int(Obj(right["line"])["quantity"]))
			case "order":
				comparison = strings.Compare(Str(left["number"]), Str(right["number"]))
			case "source":
				comparison = strings.Compare(Str(left["source_name"]), Str(right["source_name"]))
			case "policy":
				comparison = strings.Compare(Str(Obj(left["line"])["policy"]), Str(Obj(right["line"])["policy"]))
			case "state":
				comparison = strings.Compare(Str(left["state"]), Str(right["state"]))
			default:
				comparison = strings.Compare(Str(left["date"]), Str(right["date"]))
			}
			if reportDescending(direction) {
				comparison = -comparison
			}
			return comparison < 0
		})
	}
	return rows, nil
}
func reportCompare(left, right int64) int {
	if left < right {
		return -1
	}
	if left > right {
		return 1
	}
	return 0
}
func reportRebates(ctx context.Context, db reportReader, query url.Values) (Object, error) {
	month, err := reportMonth(query)
	if err != nil {
		return nil, err
	}
	var filter any
	if query.Has("customer_id") {
		filter, err = strconv.ParseInt(query.Get("customer_id"), 10, 64)
		if err != nil {
			return nil, Bad("客户编号无效")
		}
	}
	rows, err := db.QueryContext(ctx, `SELECT o.customer_id,o.id,o.number,json_extract(o.snapshot,'$.customer_name'),json_extract(o.snapshot,'$.rebate_by_type'),e.zhibang_number,r.amount_cents,r.reason
 FROM rebate_entries r JOIN orders o ON o.id=r.order_id LEFT JOIN contract_exports e ON e.order_id=o.id
 WHERE r.month=? AND r.request_id IS NULL AND (? IS NULL OR o.customer_id=?) ORDER BY r.id`, month, filter, filter)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	customers := map[int64]Object{}
	orderKeys := []int64{}
	customer, order := first(query, "customer"), first(query, "order")
	for rows.Next() {
		var customerID, amount int64
		var id, number, name, reason string
		var breakdown, contract sql.NullString
		if err = rows.Scan(&customerID, &id, &number, &name, &breakdown, &contract, &amount, &reason); err != nil {
			return nil, err
		}
		contractText := contract.String
		if !reportContains(name, customer) || !reportContains(number, order) && !reportContains(contractText, order) {
			continue
		}
		group, ok := customers[customerID]
		if !ok {
			group = Object{"customer_id": customerID, "total_cents": int64(0), "by_type": map[int64]int64{}, "entries": []Object{}}
			customers[customerID] = group
			orderKeys = append(orderKeys, customerID)
		}
		typesMap := map[int64]int64{}
		group["name"] = name
		if breakdown.Valid {
			if json.Unmarshal([]byte(breakdown.String), &typesMap) != nil {
				return nil, Fail(500, "订单数据无法读取")
			}
		} else {
			typesMap[1] = amount
		}
		byType := group["by_type"].(map[int64]int64)
		for kind, value := range typesMap {
			byType[kind] += value
		}
		group["total_cents"] = Int(group["total_cents"]) + amount
		group["entries"] = append(group["entries"].([]Object), Object{"customer_id": customerID, "customer": name, "order_id": id, "number": number, "zhibang_number": nullable(contract), "amount_cents": amount, "reason": reason, "by_type": typesMap})
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	types, err := reportRebateTypes(ctx, db)
	if err != nil {
		return nil, err
	}
	groups := make([]Object, 0, len(customers))
	slices.Sort(orderKeys)
	for _, key := range orderKeys {
		groups = append(groups, customers[key])
	}
	key, direction := first(query, "sort"), first(query, "direction")
	sort.SliceStable(groups, func(i, j int) bool {
		cmp := 0
		switch key {
		case "total":
			cmp = reportCompare(Int(groups[i]["total_cents"]), Int(groups[j]["total_cents"]))
		case "entries":
			cmp = reportCompare(int64(len(Objects(groups[i]["entries"]))), int64(len(Objects(groups[j]["entries"]))))
		default:
			cmp = strings.Compare(Str(groups[i]["name"]), Str(groups[j]["name"]))
		}
		if reportDescending(direction) {
			cmp = -cmp
		}
		return cmp < 0
	})
	return Object{"month": month, "types": types, "customers": groups}, nil
}
func nullable(value sql.NullString) any {
	if value.Valid {
		return value.String
	}
	return nil
}
func reportRebateTypes(ctx context.Context, db reportReader) ([]Object, error) {
	rows, err := db.QueryContext(ctx, "SELECT id,name FROM rebate_types ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	types := []Object{}
	for rows.Next() {
		var id int64
		var name string
		if err = rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		types = append(types, Object{"id": id, "name": name})
	}
	return types, rows.Err()
}
func reportMoneyFilename(prefix, month string) string { return prefix + "-" + month + ".xlsx" }
func reportMoney(cents int64) string {
	if cents < 0 {
		return fmt.Sprintf("-%d.%02d", -(cents / 100), -(cents % 100))
	}
	return fmt.Sprintf("%d.%02d", cents/100, cents%100)
}
func reportWriteGifts(book *reportBook, rows []Object, month, dateLabel string) {
	sheet := reportSheet{Name: "赠送明细", Caption: fmt.Sprintf("%s  |  当前筛选共 %d 条赠送明细", month, len(rows)), Headers: []string{dateLabel, "客户", "订单编号", "智邦合同号", "订单状态", "赠品编码", "赠品名称", "赠送数量", "单位", "正品编码", "关联正品", "赠送政策", "来源", "业务类型"}, Widths: []float64{15, 24, 45, 23, 14, 17, 24, 13, 10, 17, 24, 28, 14, 16}, Filter: true}
	for _, item := range rows {
		line := Obj(item["line"])
		day := Str(item["date"])
		if len(day) > 10 {
			day = day[:10]
		}
		sheet.text(day, Str(item["customer"]), Str(item["number"]), Str(item["zhibang_number"]), reportStateLabel(Str(item["state"])), Str(line["code"]), Str(line["name"]), "", Str(line["unit"]), Str(item["source_code"]), Str(item["source_name"]), Str(line["policy"]), reportGiftOrigin(line), Str(line["business_type"]))
		sheet.number(7, Int(line["quantity"]), false)
		if date, err := time.Parse(time.DateOnly, day); err == nil && date.Year() >= 1900 {
			serial := date.Unix()/86400 + 25569
			if serial <= 61 && day < "1900-03-01" {
				serial--
			}
			sheet.Rows[len(sheet.Rows)-1][0] = reportCell{strconv.FormatInt(serial, 10), "date"}
		}
	}
	book.Sheets = append(book.Sheets, sheet)
}
func reportWriteRebates(book *reportBook, report Object) {
	month := Str(report["month"])
	types := Objects(report["types"])
	groups := Objects(report["customers"])
	entryCount := 0
	for _, group := range groups {
		entryCount += len(Objects(group["entries"]))
	}
	headers := []string{"统计月份", "客户", "确认返利（元）", "明细笔数"}
	widths := []float64{15, 28, 19, 14}
	for _, kind := range types {
		headers = append(headers, Str(kind["name"]))
		widths = append(widths, 19)
	}
	summary := reportSheet{Name: "客户返利汇总", Caption: fmt.Sprintf("统计月份 %s  |  当前筛选共 %d 个客户", month, len(groups)), Headers: headers, Widths: widths, Filter: true}
	for _, group := range groups {
		summary.text(month, Str(group["name"]), "", "")
		summary.decimal(2, Int(group["total_cents"]))
		summary.number(3, int64(len(Objects(group["entries"]))), false)
		byType := group["by_type"].(map[int64]int64)
		for index, kind := range types {
			summary.decimal(4+index, byType[Int(kind["id"])])
		}
	}
	book.Sheets = append(book.Sheets, summary)
	headers = []string{"统计月份", "客户", "订单编号", "智邦合同号", "返利金额（元）", "原因"}
	widths = []float64{15, 28, 45, 23, 19, 38}
	for _, kind := range types {
		headers = append(headers, Str(kind["name"]))
		widths = append(widths, 19)
	}
	details := reportSheet{Name: "返利明细", Caption: fmt.Sprintf("统计月份 %s  |  共 %d 笔", month, entryCount), Headers: headers, Widths: widths, Filter: true}
	for _, group := range groups {
		for _, entry := range Objects(group["entries"]) {
			details.text(month, Str(entry["customer"]), Str(entry["number"]), Str(entry["zhibang_number"]), "", Str(entry["reason"]))
			details.decimal(4, Int(entry["amount_cents"]))
			byType := entry["by_type"].(map[int64]int64)
			for index, kind := range types {
				details.decimal(6+index, byType[Int(kind["id"])])
			}
		}
	}
	book.Sheets = append(book.Sheets, details)
}
func reportDownload(writer http.ResponseWriter, name string, book *reportBook) error {
	data, err := book.bytes()
	if err != nil {
		return Fail(500, "Excel 生成失败")
	}
	writer.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	writer.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(200)
	_, _ = writer.Write(data)
	return nil
}
func reportRequireStaff(user Identity) error { return Permitted(user.Staff()) }

func RegisterReport(app *App, routes Routes) error {
	routes["GET /api/gifts"] = func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if err := reportRequireStaff(user); err != nil {
			return err
		}
		rows, err := reportGifts(r.Context(), app.DB, queryValues(r).Values, user, "")
		if err == nil {
			return JSON(w, 200, rows)
		}
		return err
	}
	routes["GET /api/reports/gifts"] = routes["GET /api/gifts"]
	routes["GET /api/rebates"] = func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if err := user.RequireFinance(); err != nil {
			return err
		}
		report, err := reportRebates(r.Context(), app.DB, queryValues(r).Values)
		if err == nil {
			return JSON(w, 200, report)
		}
		return err
	}
	routes["GET /api/gifts/export"] = func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if err := reportRequireStaff(user); err != nil {
			return err
		}
		rows, err := reportGifts(r.Context(), app.DB, queryValues(r).Values, user, "")
		if err != nil {
			return err
		}
		month := first(queryValues(r).Values, "month")
		caption := month
		if caption == "" {
			caption = "全部月份"
		}
		if month == "" {
			month = LocalTime().Format("20060102")
		}
		book := &reportBook{}
		reportWriteGifts(book, rows, caption, "下单日期")
		return reportDownload(w, "gifts-"+month+".xlsx", book)
	}
	routes["GET /api/reports/gifts/export"] = routes["GET /api/gifts/export"]
	routes["GET /api/rebates/export"] = func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if err := user.RequireFinance(); err != nil {
			return err
		}
		report, err := reportRebates(r.Context(), app.DB, queryValues(r).Values)
		if err != nil {
			return err
		}
		book := &reportBook{}
		reportWriteRebates(book, report)
		return reportDownload(w, reportMoneyFilename("rebates", Str(report["month"])), book)
	}
	routes["GET /api/month-end/export"] = func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if err := user.RequireFinance(); err != nil {
			return err
		}
		month, err := reportMonth(queryValues(r).Values)
		if err != nil {
			return err
		}
		tx, err := app.DB.BeginTx(r.Context(), nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		report, err := reportRebates(r.Context(), tx, url.Values{"month": {month}})
		if err != nil {
			return err
		}
		gifts, err := reportGifts(r.Context(), tx, url.Values{"state": {"approved"}}, user, month)
		if err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		book := &reportBook{}
		reportWriteRebates(book, report)
		grouped := map[string]Object{}
		keys := []string{}
		for _, gift := range gifts {
			line := Obj(gift["line"])
			key := fmt.Sprintf("%d:%d:%s", Int(gift["customer_id"]), Int(line["product_id"]), Str(line["unit"]))
			entry, ok := grouped[key]
			if !ok {
				entry = Object{"customer_id": gift["customer_id"], "customer": gift["customer"], "line": line, "quantity": int64(0)}
				grouped[key] = entry
				keys = append(keys, key)
			}
			grouped[key]["quantity"] = Int(grouped[key]["quantity"]) + Int(line["quantity"])
		}
		sort.SliceStable(keys, func(i, j int) bool {
			left, right := grouped[keys[i]], grouped[keys[j]]
			if Int(left["customer_id"]) != Int(right["customer_id"]) {
				return Int(left["customer_id"]) < Int(right["customer_id"])
			}
			if Int(Obj(left["line"])["product_id"]) != Int(Obj(right["line"])["product_id"]) {
				return Int(Obj(left["line"])["product_id"]) < Int(Obj(right["line"])["product_id"])
			}
			return Str(Obj(left["line"])["unit"]) < Str(Obj(right["line"])["unit"])
		})
		summary := reportSheet{Name: "赠送数量汇总", Caption: fmt.Sprintf("统计月份 %s  |  按订单审核月份统计承诺赠送数量", month), Headers: []string{"统计月份", "客户 ID", "客户", "赠品编码", "赠品名称", "单位", "赠送数量"}, Widths: []float64{15, 19, 28, 19, 28, 10, 16}, Filter: true}
		for _, key := range keys {
			entry := grouped[key]
			line := Obj(entry["line"])
			summary.text(month, strconv.FormatInt(Int(entry["customer_id"]), 10), Str(entry["customer"]), Str(line["code"]), Str(line["name"]), Str(line["unit"]), "")
			summary.number(6, Int(entry["quantity"]), false)
		}
		book.Sheets = append(book.Sheets, summary)
		reportWriteGifts(book, gifts, month, "审核日期")
		return reportDownload(w, "month-end-"+month+".xlsx", book)
	}
	routes["GET /api/orders/export"] = func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if err := reportRequireStaff(user); err != nil {
			return err
		}
		orders, err := reportOrders(r.Context(), app.DB, queryValues(r).Values, user, "")
		if err != nil {
			return err
		}
		book := &reportBook{}
		sheet := reportSheet{Name: "销售订单", Caption: fmt.Sprintf("筛选结果 · %d 笔", len(orders)), Headers: []string{"订单号", "客户", "实际操作员", "来源", "下单时间（北京时间）", "订单状态", "应付金额", "赠送", "智邦合同号", "合同状态"}, Widths: []float64{44, 30, 22, 14, 24, 14, 16, 11, 44, 18}, Filter: true}
		for _, order := range orders {
			snapshot := Obj(order["snapshot"])
			contract := ""
			if order["zhibang_number"] != nil {
				contract = "已关联"
			} else if order["contract_submitted"] == true {
				contract = "结果待确认"
			} else if order["state"] == "approved" {
				contract = "待关联"
			}
			gift := "无"
			for _, line := range Objects(snapshot["lines"]) {
				if line["gift"] == true {
					gift = "有"
				}
			}
			source := "业务开单"
			if Str(order["source"]) == "customer" {
				source = "客户自助"
			}
			created := Str(order["created_at"])
			if len(created) > 19 {
				created = created[:19]
			}
			created = strings.ReplaceAll(created, "T", " ")
			sheet.text(Str(order["number"]), Str(snapshot["customer_name"]), Str(order["created_by"]), source, created, reportStateLabel(Str(order["state"])), "", gift, Str(order["zhibang_number"]), contract)
			sheet.decimal(6, Int(order["total_cents"]))
		}
		book.Sheets = append(book.Sheets, sheet)
		return reportDownload(w, "sales-orders.xlsx", book)
	}
	reportManualRoutes(app, routes, app.Public)
	return nil
}
