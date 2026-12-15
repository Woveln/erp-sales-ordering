package sales

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

func (input *orderInput) prepare() error {
	input.Header.defaults()
	if !uuidPattern.MatchString(input.RequestID) {
		return Fail(422, "请求编号无效")
	}
	input.RequestID = strings.ToLower(input.RequestID)
	if input.Items == nil || !slices.Contains([]string{"", "delivery", "pickup"}, input.Delivery) || !slices.Contains([]string{"rate", "amount"}, input.Header.DiscountMode) || !slices.Contains([]string{"immediate", "deferred"}, input.Header.InvoicePlan) {
		return Fail(422, "订单格式无效")
	}
	if input.Delivery == "pickup" {
		input.ShippingSelection = shippingSelectionField{}
		input.Address = ""
		input.Header.Recipient = ""
		input.Header.RecipientPhone = ""
	}
	if input.Draft != nil {
		if !uuidPattern.MatchString(input.Draft.ID) || !uuidPattern.MatchString(input.Draft.Revision) {
			return Fail(422, "草稿编号无效")
		}
		input.Draft.ID = strings.ToLower(input.Draft.ID)
		input.Draft.Revision = strings.ToLower(input.Draft.Revision)
	}
	for _, line := range Objects(input.Expected["lines"]) {
		delete(line, "contract_detail")
	}
	return nil
}

func checkRemark(snapshot Object, remark string) error {
	if text, ok := snapshot["contract_remark"].(string); ok {
		remark = text
	}
	if utf16Count(remark) > 200 {
		return Bad("智邦合同备注合计不可超过 200 字，请缩短开单备注或联系管理员")
	}
	return nil
}

func (app *App) quote(writer http.ResponseWriter, req *http.Request, user Identity) error {
	var input orderInput
	if err := Body(req, &input); err != nil {
		return err
	}
	if err := input.prepare(); err != nil {
		return err
	}
	snapshot, err := app.calculate(req.Context(), user, input, false, nil)
	if err != nil {
		return err
	}
	if snapshot["line_errors"] == nil {
		if err = checkRemark(snapshot, input.Remark); err != nil {
			return err
		}
	}
	visible := viewerSnapshot(snapshot, user)
	app.Contract.AttachDetail(visible)
	if !user.Staff() {
		for _, line := range Objects(visible["lines"]) {
			detail := Obj(line["contract_detail"])
			delete(detail, "business_type")
			if detail["mapped"] != nil {
				keys := []string{}
				if Decode([]byte(jsonText(detail["mapped"])), &keys) == nil {
					detail["mapped"] = slices.DeleteFunc(keys, func(key string) bool { return key == "base_quantity" })
				}
			}
		}
	}
	return JSON(writer, 200, visible)
}

func (app *App) confirmed(ctx context.Context, user Identity, input orderInput, history map[string]bool, direct bool) (Object, error) {
	snapshot, err := app.calculate(ctx, user, input, true, history)
	if err != nil {
		return nil, err
	}
	if problems := Objects(snapshot["line_errors"]); len(problems) > 0 {
		message := fmt.Sprintf("有 %d 行明细无法计价，请先修复后再提交", len(problems))
		if len(problems) == 1 {
			message = Str(problems[0]["message"])
		}
		return nil, &APIError{Status: 400, Message: message, LineErrors: problems}
	}
	if err = checkRemark(snapshot, input.Remark); err != nil {
		return nil, err
	}
	if user.Staff() && input.Delivery == "delivery" && snapshot["logistics_company"] == nil {
		options := app.Catalog.Logistics(ctx, false)
		if options["degraded"] != true && len(Objects(options["options"])) > 0 {
			return nil, Bad("请选择物流公司")
		}
	}
	if !direct && snapshot["logistics_company"] != nil && app.Public(user)["contract_write_configured"] == true {
		var settings Object
		if Decode([]byte(app.Settings["ZHIBANG_CONTRACT_WRITE"]), &settings) != nil || Obj(settings["detail_fields"])["logistics_company"] == nil {
			return nil, Bad("智邦合同尚未映射物流公司明细字段")
		}
	}
	if jsonText(input.Expected) != jsonText(viewerSnapshot(snapshot, user)) {
		if direct {
			return nil, Conflict("价格、优惠、赠品或客户资料已变化，正在更新试算；请等待更新后重试")
		}
		return nil, Conflict("价格、赠品或客户资料已变化，正在更新试算；请等待更新后重试")
	}
	if direct {
		if err = app.Contract.Validate(ctx, snapshot, input.Remark); err != nil {
			return nil, err
		}
	}
	return snapshot, nil
}

func nextNumber(ctx context.Context, tx *sql.Tx, prefix string, now time.Time) (string, error) {
	day := now.Format("20060102")
	for range 1000 {
		var sequence int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO order_number_counters(day,last_seq) VALUES(?,1) ON CONFLICT(day) DO UPDATE SET last_seq=last_seq+1 RETURNING last_seq`, day).Scan(&sequence); err != nil {
			return "", err
		}
		number := fmt.Sprintf("%s%s-%04d", prefix, day, sequence)
		var taken bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM orders WHERE number=?)", number).Scan(&taken); err != nil {
			return "", err
		}
		if !taken {
			return number, nil
		}
	}
	return "", Conflict("今日订单编号已全部占用，请次日再试")
}

func existingOrder(ctx context.Context, db orderReader, id, body string, user Identity) (Object, error) {
	var saved string
	var owner sql.NullString
	err := db.QueryRowContext(ctx, "SELECT request_body,created_by FROM orders WHERE id=?", id).Scan(&saved, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !user.Admin && (!owner.Valid || user.Username != owner.String) {
		return nil, Missing("订单不存在")
	}
	if saved != body {
		return nil, Conflict("该请求编号已用于不同的订单")
	}
	return ReadOrder(ctx, db, id, user)
}

func (app *App) createOrder(ctx context.Context, user Identity, input orderInput, direct bool) (Object, error) {
	if direct && !user.Staff() {
		return nil, Permitted(false)
	}
	if err := input.Header.invoice(); err != nil {
		return nil, err
	}
	if direct && app.Public(user)["can_submit_contract"] != true {
		return nil, Fail(503, "请使用已启用合同写入的智邦账号开单")
	}
	id, body := input.RequestID, string(input.receipt())
	finish := func(order Object) (Object, error) {
		if !direct {
			return VisibleOrder(order, user)
		}
		if order["state"] != "approved" {
			return nil, Conflict("该请求编号已用于尚未确认的本地订单")
		}
		return app.Contract.Submit(ctx, user, id, nil)
	}
	order, err := existingOrder(ctx, app.DB, id, body, user)
	if err != nil {
		return nil, err
	}
	if order != nil {
		return finish(order)
	}
	snapshot, err := app.confirmed(ctx, user, input, nil, direct)
	if err != nil {
		return nil, err
	}
	if direct {
		if service, ok := app.Contract.(*contractService); ok {
			if err = service.revalidateShippingBeforeAdd(ctx, snapshot); err != nil {
				return nil, err
			}
		}
	}
	tx, err := app.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	order, err = existingOrder(ctx, tx, id, body, user)
	if err != nil {
		return nil, err
	}
	if order != nil {
		if err = tx.Rollback(); err != nil {
			return nil, err
		}
		return finish(order)
	}
	if input.Draft != nil {
		if err = discardDraft(ctx, tx, user, *input.Draft); err != nil {
			return nil, err
		}
	}
	now := LocalTime()
	stamp := now.Format(time.RFC3339Nano)
	number, err := nextNumber(ctx, tx, app.Prefix, now)
	if err != nil {
		return nil, err
	}
	state, source := "pending", "staff"
	var approved any
	if !user.Staff() {
		source = "customer"
	}
	if direct {
		state = "approved"
		approved = stamp
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO orders(id,number,customer_id,state,created_at,approved_at,snapshot,total_cents,remark,request_body,created_by,source) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, id, number, input.CustomerID, state, stamp, approved, jsonText(snapshot), Int(snapshot["total_cents"]), input.Remark, body, user.Username, source)
	if err != nil {
		return nil, err
	}
	if err = app.Policy.RecordFreight(ctx, tx, id, input.CustomerID, snapshot, user.Username); err != nil {
		return nil, err
	}
	if direct {
		if _, err = tx.ExecContext(ctx, "INSERT INTO contract_exports(order_id,external_number) VALUES(?,?)", id, number); err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO order_events(order_id,actor,action,created_at) VALUES(?,?,'approved',?)", id, user.Username, stamp); err != nil {
			return nil, err
		}
	}
	order, err = ReadOrder(ctx, tx, id, user)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return finish(order)
}
