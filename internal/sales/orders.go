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
		if line["contract_auxiliary_unit_id"] == nil {
			delete(line, "contract_auxiliary_unit_id")
		}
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
	if user.Staff() {
		app.Contract.AttachDetail(visible)
	}
	return JSON(writer, 200, visible)
}

func (app *App) confirmed(ctx context.Context, user Identity, input orderInput, history map[string]bool, direct bool) (Object, error) {
	snapshot, err := app.calculate(ctx, user, input, true, history)
	if err != nil {
		return nil, err
	}
	if user.Staff() && input.Terms != nil && len(input.Terms.GiftDetails) > 0 {
		kept := Objects(Obj(snapshot["manual_terms"])["gift_details"])
		if len(kept) != len(input.Terms.GiftDetails) {
			return nil, Conflict("搭赠归属已变化或已失效，请重新试算并确认后再提交")
		}
	}
	if problems := Objects(snapshot["line_errors"]); len(problems) > 0 {
		message := fmt.Sprintf("有 %d 行明细无法计价，请先修复后再提交", len(problems))
		if len(problems) == 1 {
			message = Str(problems[0]["message"])
		}
		return nil, &APIError{Status: 400, Message: message, LineErrors: problems}
	}
	for _, line := range Objects(snapshot["lines"]) {
		if line["requires_gift_assignment"] == true {
			return nil, Bad("同一商品存在不同仓库、货位或出库方式，请明确选择搭赠行归属后再提交")
		}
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

type preparedDirect struct {
	intent   FrozenIntent
	request  ContractEnvelopeRequest
	profile  ContractCapabilityProfile
	caps     *shippingCapabilities
	boundary LeaseBoundary
}

type preparedDirectKey struct{}

func (app *App) prepareDirect(ctx context.Context, service *contractService, user Identity, input orderInput, snapshot Object) (*preparedDirect, error) {
	if err := Permitted(user.Staff()); err != nil {
		return nil, err
	}
	if !service.Enabled() {
		return nil, Fail(503, "智邦合同写入尚未启用")
	}
	if user.Token == "" {
		return nil, Fail(403, "请用有合同写入权限的智邦账号登录")
	}
	for _, line := range Objects(snapshot["lines"]) {
		if line["base_quantity"] != nil && line["purchase_main_quantity"] != true {
			return nil, Conflict("旧订单按基本单位计算，已暂停提交，请核对原单及智邦合同明细 4637")
		}
	}
	day := LocalTime().Format("20060102")
	var sequence int64
	if err := app.DB.QueryRowContext(ctx, "SELECT COALESCE((SELECT last_seq FROM order_number_counters WHERE day=?),0)", day).Scan(&sequence); err != nil {
		return nil, err
	}
	for range 1000 {
		sequence++
		number := fmt.Sprintf("%s%s-%04d", app.Prefix, day, sequence)
		var taken bool
		if err := app.DB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM orders WHERE number=?)", number).Scan(&taken); err != nil {
			return nil, err
		}
		if taken {
			continue
		}
		order := Object{"id": input.RequestID, "number": number, "customer_id": input.CustomerID, "snapshot": snapshot, "remark": input.Remark, "total_cents": snapshot["total_cents"], "return_revision": int64(0)}
		payload, err := service.payload(ctx, order)
		if err != nil {
			return nil, err
		}
		intent, request, err := service.buildFrozenIntent(ctx, order, payload, ContractEntryDirectCreate, 1, 0)
		if err != nil {
			return nil, err
		}
		if err = ValidateFrozenIntentInvariants(intent); err != nil {
			return nil, err
		}
		if err = verifyContractOrderAmountConsistency(order, snapshot, &intent); err != nil {
			return nil, err
		}
		profile, caps := service.capabilityProfileAndShippingCapabilities(ctx, intent)
		decision := EvaluateContractPreflight(profile, intent)
		if !decision.Allowed {
			return nil, FailCode(409, preflightErrorCode(decision), decision.Reason)
		}
		if err = service.validateBusiness(ctx, snapshot); err != nil {
			return nil, err
		}
		if intent.Shipping.Selected {
			if err = service.revalidateShippingBeforeAdd(ctx, snapshot, intent, caps); err != nil {
				return nil, err
			}
		}
		return &preparedDirect{intent: intent, request: request, profile: profile, caps: caps}, nil
	}
	return nil, Conflict("今日订单编号已全部占用，请次日再试")
}

func (app *App) createOrder(ctx context.Context, user Identity, input orderInput, direct bool) (Object, error) {
	return app.createOrderAttempt(ctx, user, input, direct, 2)
}

func (app *App) createOrderAttempt(ctx context.Context, user Identity, input orderInput, direct bool, retries int) (Object, error) {
	stageStarted := time.Now()
	orderStage := func(stage string) {
		now := time.Now()
		Audit("order.phase", Object{"operation": map[bool]string{true: "create_contract", false: "create"}[direct], "stage": stage, "elapsed_ms": now.Sub(stageStarted).Milliseconds()})
		stageStarted = now
	}
	if err := input.checkShippingPermission(user); err != nil {
		return nil, err
	}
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
			return app.visibleOrder(order, user)
		}
		if user.Username != Str(order["created_by"]) {
			return nil, Missing("订单不存在")
		}
		if order["zhibang_id"] != nil {
			return app.verifiedAttachedOrder(ctx, user, id, &body)
		}
		service, isSvc := app.Contract.(*contractService)
		if order["state"] == "approved" {
			if isSvc {
				return service.submitWithEntry(ctx, user, id, nil, ContractEntryApprovedSubmit)
			}
			return app.Contract.Submit(ctx, user, id, nil)
		}
		claim, _ := order["contract_claim"].(*contractClaim)
		if claim == nil || claim.EntryMode != string(ContractEntryDirectCreate) {
			return nil, Conflict("该请求编号已用于尚未确认的本地订单")
		}
		rev := Int(order["return_revision"])
		if isSvc {
			return service.submitWithEntry(ctx, user, id, &rev, ContractEntryDirectCreate)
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
	orderStage("calculate_snapshot")
	snapshot, err := app.confirmed(ctx, user, input, nil, direct)
	if err != nil {
		return nil, err
	}
	if err = freezeShippingPermission(snapshot, user, id, input.CustomerID, 0); err != nil {
		return nil, err
	}
	var prepared *preparedDirect
	if direct {
		if service, ok := app.Contract.(*contractService); ok {
			ctx = context.WithValue(ctx, creationPreviewKey{}, new(contractProof))
			prepared, err = app.prepareDirect(ctx, service, user, input, snapshot)
			if err != nil {
				return nil, err
			}
			orderStage("prepare_contract")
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
	if prepared != nil && number != prepared.intent.OrderNumber {
		if err = tx.Rollback(); err != nil {
			return nil, err
		}
		if retries == 0 {
			return nil, Conflict("订单编号已变化，请重新提交")
		}
		return app.createOrderAttempt(ctx, user, input, direct, retries-1)
	}
	state, source := "pending", "staff"
	var approved any
	if !user.Staff() {
		source = "customer"
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO orders(id,number,customer_id,state,created_at,approved_at,snapshot,total_cents,remark,request_body,created_by,source) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, id, number, input.CustomerID, state, stamp, approved, jsonText(snapshot), Int(snapshot["total_cents"]), input.Remark, body, user.Username, source)
	if err != nil {
		return nil, err
	}
	if err = app.Policy.RecordFreight(ctx, tx, id, input.CustomerID, snapshot, user.Username); err != nil {
		return nil, err
	}
	order, err = ReadOrder(ctx, tx, id, user)
	if err != nil {
		return nil, err
	}
	if prepared != nil {
		service := app.Contract.(*contractService)
		intent := prepared.intent
		if !service.originOK() {
			return nil, Conflict("订单号或来源已变化，请重新提交")
		}
		profile := prepared.profile
		storeCtx := contractSubmitContext(ctx, user, intent, profile, EvaluateContractPreflight(profile, intent))
		prepared.boundary, err = service.beginClaimTx(context.WithValue(storeCtx, preparedDirectKey{}, prepared), tx, user, intent, &intent.ReturnRevision)
		if err != nil {
			return nil, err
		}
		ctx = context.WithValue(ctx, preparedDirectKey{}, prepared)
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	orderStage("persist_order")
	if prepared != nil {
		return app.Contract.(*contractService).submitWithEntry(ctx, user, id, &prepared.intent.ReturnRevision, ContractEntryDirectCreate)
	}
	if direct {
		return app.Contract.Submit(ctx, user, id, nil)
	}
	return finish(order)
}
