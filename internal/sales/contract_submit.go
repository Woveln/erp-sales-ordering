package sales

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

func (service *contractService) approved(req *http.Request, user Identity) (Object, error) {
	if err := Permitted(user.Staff()); err != nil {
		return nil, err
	}
	order, err := ReadOrder(req.Context(), service.app.DB, req.PathValue("id"), user)
	if err != nil {
		return nil, err
	}
	if order["state"] != "approved" {
		return nil, Conflict("请先审核订单")
	}
	return order, nil
}
func (service *contractService) lookupHandler(writer http.ResponseWriter, req *http.Request, user Identity) error {
	order, err := service.approved(req, user)
	if err != nil {
		return err
	}
	number := Str(order["number"])
	if order["zhibang_number"] != nil {
		number = Str(order["zhibang_number"])
	}
	lookup, err := service.lookup(req.Context(), user.Token, number, Str(Obj(order["snapshot"])["zhibang_name"]))
	if err != nil {
		return err
	}
	return JSON(writer, 200, lookup)
}

func (service *contractService) storedPayload(ctx context.Context, order Object) (Object, bool, error) {
	var stored sql.NullString
	err := service.app.DB.QueryRowContext(ctx, "SELECT submitted_payload FROM contract_exports WHERE order_id=?", order["id"]).Scan(&stored)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, false, err
	}
	if stored.Valid {
		var payload Object
		if Decode([]byte(stored.String), &payload) != nil || payload == nil {
			return nil, true, Fail(500, "订单数据无法读取")
		}
		return payload, true, nil
	}
	payload, err := service.payload(ctx, order)
	return payload, false, err
}

func (service *contractService) preview(writer http.ResponseWriter, req *http.Request, user Identity) error {
	order, err := service.approved(req, user)
	if err != nil {
		return err
	}
	snapshot := Obj(order["snapshot"])
	payload, _, err := service.storedPayload(req.Context(), order)
	if err != nil {
		return err
	}
	rows, err := service.app.DB.QueryContext(req.Context(), "SELECT detail FROM contract_write_notes WHERE order_id=? ORDER BY created_at,rowid", order["id"])
	if err != nil {
		return err
	}
	defer rows.Close()
	notes := []string{}
	for rows.Next() {
		var note string
		if err = rows.Scan(&note); err != nil {
			return err
		}
		notes = append(notes, note)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if service.Enabled() {
		quantity, err := service.quantityWarning(snapshot)
		if err != nil {
			return err
		}
		for _, warning := range []string{quantity, service.warning} {
			if warning != "" && !slices.Contains(notes, warning) {
				notes = append(notes, warning)
			}
		}
	}
	return JSON(writer, 200, Object{"contract": payload, "local_policy_summary": contractSummary(snapshot), "detail_status": service.detailStatus(snapshot, payload), "contract_write_notes": notes, "pending_verification": []string{"合同分类、状态、日期、收款与开票计划参数", "票据类型及 Discount 的值域", "零价搭赠对打印、发货与开票的影响"}})
}

func (service *contractService) link(writer http.ResponseWriter, req *http.Request, user Identity) error {
	var input struct {
		Number string `json:"number"`
	}
	if err := Body(req, &input); err != nil {
		return err
	}
	if err := Permitted(user.Staff()); err != nil {
		return err
	}
	number := strings.TrimSpace(input.Number)
	if number == "" || utf8.RuneCountInString(number) > 50 {
		return Bad("请输入 50 字以内的智邦合同编号")
	}
	ctx, id := req.Context(), req.PathValue("id")
	tx, err := service.app.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	order, err := ReadOrder(ctx, tx, id, user)
	if err != nil {
		return err
	}
	if err = ensureNoOpenContractClaim(ctx, tx, id, order["zhibang_id"] != nil); err != nil {
		return err
	}
	if order["state"] != "approved" {
		return Conflict("只有已审核订单可关联合同")
	}
	if current := order["zhibang_number"]; current != nil {
		if current != number {
			return Conflict("订单已关联其他合同")
		}
	} else {
		if order["contract_submitted"] == true {
			return Conflict("该订单已发起合同写入，请通过回查核对结果")
		}
		var duplicate bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM contract_exports WHERE zhibang_number=?)", number).Scan(&duplicate); err != nil {
			return err
		}
		if duplicate {
			return Conflict("该智邦合同已关联其他订单")
		}
		if _, err = tx.ExecContext(ctx, "UPDATE contract_exports SET zhibang_number=?,linked_at=? WHERE order_id=?", number, Timestamp(), id); err != nil {
			return err
		}
	}
	current, err := ReadOrder(ctx, tx, id, user)
	if err != nil {
		return err
	}
	view, err := VisibleOrder(current, user)
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return JSON(writer, 200, view)
}

func (service *contractService) submitHandler(writer http.ResponseWriter, req *http.Request, user Identity) error {
	id := req.PathValue("id")
	started := time.Now()
	data := Object{"operation": "contract_submit", "order_id": id}
	Audit("order.start", data)
	order, err := service.Submit(context.WithValue(req.Context(), auditOrderKey{}, id), user, id, nil)
	data["elapsed_ms"] = time.Since(started).Milliseconds()
	if err != nil {
		data["status"] = contractStatus(err)
		Audit("order.result", data)
		return err
	}
	result := Obj(order["order"])
	data["status"], data["order_number"], data["state"], data["contract_number"] = 200, result["number"], result["state"], result["zhibang_number"]
	Audit("order.result", data)
	return JSON(writer, 200, order)
}
func (service *contractService) Submit(ctx context.Context, user Identity, id string, revision *int64) (Object, error) {
	if err := Permitted(user.Staff()); err != nil {
		return nil, err
	}
	if !service.Enabled() {
		return nil, Fail(503, "智邦合同写入尚未启用")
	}
	if user.Token == "" {
		return nil, Fail(403, "请用有合同写入权限的智邦账号登录")
	}
	order, err := ReadOrder(ctx, service.app.DB, id, user)
	if err != nil {
		return nil, err
	}
	if !user.Finance() && (revision != nil || user.Username != order["created_by"]) {
		return nil, Fail(403, "当前账号无权执行此操作")
	}
	if err = contractRevision(order, revision); err != nil {
		return nil, err
	}
	progress := func(stage, outcome string) {
		Audit("contract.progress", Object{"order_id": id, "order_number": order["number"], "stage": stage, "outcome": outcome})
	}
	progress("submit", "started")
	if order["zhibang_id"] != nil {
		if recoverErr := service.recoverAttachedShippingStrict(ctx, user, id); recoverErr != nil {
			return nil, recoverErr
		}
		current, readErr := ReadOrder(ctx, service.app.DB, id, user)
		if readErr != nil {
			return nil, readErr
		}
		return VisibleOrder(current, user)
	}
	if order["zhibang_number"] != nil {
		return nil, Conflict("订单已有人工登记的合同号码")
	}
	snapshot := Obj(order["snapshot"])
	if snapshot["shipping_address"] != nil && Str(snapshot["delivery_method"]) != "pickup" {
		if _, _, _, _, decodeErr := decodeFrozenShipping(snapshot); decodeErr != nil {
			return nil, decodeErr
		}
	}
	selectedShipping := snapshotHasShipping(snapshot) && Str(snapshot["delivery_method"]) != "pickup"
	for _, line := range Objects(snapshot["lines"]) {
		if line["base_quantity"] != nil && line["purchase_main_quantity"] != true {
			return nil, Conflict("旧订单按基本单位计算，已暂停提交，请核对原单及智邦合同明细 4637")
		}
	}
	quantityWarning, err := service.quantityWarning(snapshot)
	if err != nil {
		return nil, err
	}
	payload, saved, err := service.storedPayload(ctx, order)
	if err != nil {
		return nil, err
	}
	state, err := service.beginContractClaim(ctx, user, id, payload, saved, revision)
	if err != nil {
		return nil, err
	}
	if state.Claim == nil {
		return nil, Conflict("合同归属凭证不存在，请人工核对")
	}
	defer func() { service.releaseContractClaim(ctx, state) }()
	if state.Claim.Stage == "conflict" || state.Claim.Sticky {
		return nil, claimConflictError(state.Claim)
	}
	if selectedShipping {
		if existing, readErr := readShippingProgress(ctx, service.app.DB, id); readErr == nil && existing != nil &&
			existing.Status == "conflict" && existing.Reason == "contract_identity_mismatch" && existing.Sticky {
			if freezeErr := service.freezeContractClaim(ctx, state, "contract_identity_mismatch", "复读已有收货地址身份冲突", user.Username); freezeErr != nil {
				var api *APIError
				if !errors.As(freezeErr, &api) || api.Status >= 500 {
					return nil, freezeErr
				}
			}
			return nil, Conflict("智邦合同或客户身份与订单不一致，已冻结后续写入与关联，请人工核对")
		}
	}
	freezeAll := func(ordHint, reason, detail string) error {
		if reason == "contract_collision" {
			progress("collision", "frozen")
		}
		var shippingErr error
		if selectedShipping {
			shippingErr = service.recordShippingConflict(ctx, order, ordHint, Str(order["number"]), reason, user.Username)
		}
		claimErr := service.freezeContractClaim(ctx, state, reason, detail, user.Username)
		var claimAPI *APIError
		claimOK := errors.As(claimErr, &claimAPI) && claimAPI.Status == 409
		if claimErr != nil && !claimOK {
			return claimErr
		}
		if shippingErr != nil {
			return Fail(503, "合同冲突状态未能保存，已停止后续写入与关联，请稍后只读核对")
		}
		if claimOK {
			return claimErr
		}
		return Conflict(detail)
	}
	number := Str(order["number"])
	customerName := Str(snapshot["zhibang_name"])
	result, err := service.lookup(ctx, user.Token, number, customerName)
	if err != nil {
		return nil, err
	}
	if state.Recovered {
		if result["status"] == "found" {
			return nil, freezeAll(Str(result["id"]), "contract_collision", "合同核查曾中断或结果未落库，且智邦已存在同编号合同，禁止凭单次列表认领")
		}
		if result["status"] == "customer_mismatch" || result["status"] == "ambiguous" {
			return nil, freezeAll("", "contract_identity_mismatch", "智邦同编号合同客户不一致或存在多个合同，无法确认唯一归属")
		}
		return nil, Conflict("合同核查状态曾中断或结果未落库，恢复只读回查，不会自动新增合同；请人工核对")
	}
	var validation error
	claimedNow := false
	var addReceipt Object
	if result["status"] == "not_found" {
		if !state.Fresh {
			return nil, Conflict("智邦尚未返回这张合同，状态待确认。再次操作只会回查")
		}
		if selectedShipping {
			if err = service.revalidateShippingBeforeAdd(ctx, snapshot); err != nil {
				if cancelErr := service.cancelFreshClaim(ctx, state, user.Username); cancelErr != nil {
					return nil, cancelErr
				}
				return nil, err
			}
		}
		if err = service.validateBusiness(ctx, snapshot); err != nil {
			if cancelErr := service.cancelFreshClaim(ctx, state, user.Username); cancelErr != nil {
				return nil, cancelErr
			}
			return nil, err
		}
		write := maps.Clone(payload)
		if item, ok := write["contractList"].([]Object); ok {
			if service.write["contract_list_json_text"] == true {
				text, marshalErr := json.Marshal(item)
				if marshalErr != nil {
					return nil, marshalErr
				}
				write["contractList"] = string(text)
			}
		}
		state, err = service.claimAdd(ctx, user, state, payload, snapshot)
		if err != nil {
			return nil, err
		}
		state, err = service.renewContractClaim(ctx, state)
		if err != nil {
			return nil, Conflict("合同归属凭证已失效，本次未发送新增，请回查原合同")
		}
		claimedNow = true
		progress("add", "claimed")
		addData, addErr := service.document(ctx, user.Token, contractAddPath, write)
		if addErr != nil {
			code := contractStatus(addErr)
			if code == 401 || code == 403 {
				return nil, addErr
			}
			if code == 422 {
				validation = addErr
			}
		}
		if len(addData) > 0 {
			addReceipt = contractReceiptIdentity(addData)
			if len(addReceipt) > 0 {
				state, err = service.persistAddReceipt(ctx, state, addReceipt, user.Username)
				if err != nil {
					return nil, Fail(503, "合同新增回执未能落库，已停止后续写入，请稍后只读核对")
				}
			}
		}
		result, err = service.lookup(ctx, user.Token, number, customerName)
		if err != nil {
			return nil, err
		}
	}
	if result["status"] != "found" {
		progress("lookup", Str(result["status"]))
		if result["status"] == "not_found" && validation != nil && claimedNow {
			if err := service.rejectClaimAfterAdd(ctx, state, "add_validation_rejected", user.Username); err != nil {
				return nil, err
			}
			return nil, validation
		}
		switch result["status"] {
		case "ambiguous":
			return nil, freezeAll("", "duplicate_contract", "智邦存在多个同编号合同，已冻结并需人工核对")
		case "customer_mismatch":
			return nil, freezeAll("", "contract_identity_mismatch", "智邦同编号合同的客户与订单不一致，已冻结并需人工核对")
		case "incomplete":
			return nil, freezeAll("", "contract_identity_mismatch", "智邦合同查询结果不完整，无法确认唯一合同")
		default:
			return nil, Conflict("智邦尚未返回这张合同，状态待确认。再次操作只会回查")
		}
	}
	rawOrdinal := Str(result["id"])
	if state.Claim.ConfirmedOrd != "" && rawOrdinal != state.Claim.ConfirmedOrd {
		return nil, freezeAll(rawOrdinal, "contract_identity_mismatch", "已确认的智邦合同标识发生变化，已冻结后续写入与关联，请人工核对")
	}
	if state.Claim.SendAttempt <= 0 {
		return nil, freezeAll(rawOrdinal, "contract_collision", "智邦已存在同编号合同，但本订单没有对应的写入记录，请人工核对归属")
	}
	remote, valid := contractInteger(rawOrdinal)
	if !valid || remote <= 0 || strconv.FormatInt(remote, 10) != rawOrdinal {
		return nil, freezeAll(rawOrdinal, "contract_identity_mismatch", "智邦合同标识无法无损映射，暂不能安全设址或关联，请人工核对")
	}
	if len(addReceipt) > 0 && !verifyAddReceiptIdentity(addReceipt, rawOrdinal, Str(result["number"]), customerName) {
		return nil, freezeAll(rawOrdinal, "contract_identity_mismatch", "智邦新增回执的合同编号、客户或合同标识与订单不一致，已冻结，请人工核对")
	}
	detail, err := service.document(ctx, user.Token, contractDetailPath, Object{"ord": remote})
	if err != nil {
		return nil, err
	}
	expectedCustomerID := Str(snapshot["zhibang_customer_id"])
	if expectedCustomerID == "" {
		expectedCustomerID = strconv.FormatInt(Int(order["customer_id"]), 10)
	}
	if identityErr := verifyContractDetailIdentityForOrd(detail, payload, rawOrdinal, expectedCustomerID); identityErr != nil {
		return nil, freezeAll(rawOrdinal, "contract_identity_mismatch", "智邦合同编号或客户与订单不一致，已冻结并需人工核对")
	}
	if err = service.verifyShipping(detail, payload, Int(snapshot["total_cents"]), selectedShipping); err != nil {
		progress("verify", "mismatch")
		return nil, err
	}
	progress("verify", "matched")
	state, err = service.confirmClaimOwnership(ctx, state, rawOrdinal, Str(result["number"]), addReceipt, user.Username)
	if err != nil {
		if errors.Is(err, errContractCollision) {
			return nil, freezeAll(rawOrdinal, "contract_collision", "该智邦合同已被其他订单占用或疑似重复，已冻结，请人工核对")
		}
		if errors.Is(err, errContractClaimLost) || errors.Is(err, errContractClaimChanged) {
			return nil, Conflict("合同归属凭证已被其他操作更新，请刷新后只读核对")
		}
		return nil, err
	}
	var shippingProgress *shippingProgress
	if selectedShipping {
		instance := service.app.shippingProgressInstance()
		progressRow, progressErr := service.app.ensureShippingProgress(ctx, order, instance, rawOrdinal, Str(result["number"]), user.Username)
		if progressErr != nil {
			return nil, freezeAll(rawOrdinal, "contract_identity_mismatch", "订单合同或收货地址进度不一致，已冻结，请人工核对")
		}
		if progressRow == nil {
			return nil, freezeAll(rawOrdinal, "contract_identity_mismatch", "订单缺少可核对的收货地址冻结快照")
		}
		leased, release, leaseErr := service.acquireShippingLeaseWait(ctx, id, true)
		if leaseErr != nil {
			return nil, leaseErr
		}
		if leased == nil {
			release()
			current, readErr := ReadOrder(ctx, service.app.DB, id, user)
			if readErr != nil {
				return nil, readErr
			}
			return VisibleOrder(current, user)
		}
		shippingProgress = leased
		defer func() { release() }()
		current, readErr := ReadOrder(ctx, service.app.DB, id, user)
		if readErr != nil {
			return nil, readErr
		}
		if current["zhibang_id"] != nil {
			return VisibleOrder(current, user)
		}
		order, snapshot = current, Obj(current["snapshot"])
		if shippingProgress.Status == "conflict" && shippingProgress.Reason == "contract_identity_mismatch" && shippingProgress.Sticky {
			if freezeErr := service.freezeClaimFromShipping(ctx, id, "contract_identity_mismatch", "已有收货地址身份冲突", user.Username); freezeErr != nil {
				return nil, freezeErr
			}
			return nil, Conflict("智邦合同或客户身份与订单不一致，已冻结后续写入与关联，请人工核对")
		}
	}
	var notes []contractNote
	state, notes, err = service.reconcileDetailFields(ctx, user, state, snapshot, payload, detail, quantityWarning, claimedNow, progress)
	if err != nil {
		if errors.Is(err, errContractIdentityMismatch) {
			return nil, freezeAll(rawOrdinal, "contract_identity_mismatch", "智邦合同明细回读身份与订单不一致，已冻结，请人工核对")
		}
		return nil, err
	}
	// Re-read after any detail write.  Amount or identity drift at this point
	// must stop before address PUT, attach, approval, or rebate side effects.
	finalDetail, finalReadErr := service.document(ctx, user.Token, contractDetailPath, Object{"ord": remote})
	if finalReadErr != nil {
		return nil, finalReadErr
	}
	if identityErr := verifyContractDetailIdentityForOrd(finalDetail, payload, rawOrdinal, expectedCustomerID); identityErr != nil {
		return nil, freezeAll(rawOrdinal, "contract_identity_mismatch", "终验时智邦合同身份发生变化，已冻结后续写入与关联，请人工核对")
	}
	if verifyErr := service.verifyShipping(finalDetail, payload, Int(snapshot["total_cents"]), false); verifyErr != nil {
		return nil, freezeAll(rawOrdinal, "contract_identity_mismatch", "终验时智邦合同金额或内容发生变化，已冻结后续写入与关联，请人工核对")
	}
	if selectedShipping {
		renewal := func() error {
			var renewErr error
			state, renewErr = service.renewContractClaim(ctx, state)
			return renewErr
		}
		shippingProgress, err = service.syncShippingAddressStrict(ctx, user, snapshot, rawOrdinal, shippingProgress, claimedNow, renewal)
		if err != nil {
			return nil, err
		}
		if shippingProgress != nil && shippingProgress.Status == "conflict" && shippingProgress.Reason == "contract_identity_mismatch" && shippingProgress.Sticky {
			if freezeErr := service.freezeClaimFromShipping(ctx, id, "contract_identity_mismatch", "收货地址回读合同身份不一致", user.Username); freezeErr != nil {
				return nil, freezeErr
			}
			return nil, Conflict("智邦合同或客户身份与订单不一致，已冻结后续写入与关联，请人工核对")
		}
	}
	if selectedShipping && shippingProgress != nil {
		detailStatus := "pending"
		if state.Claim.DetailStatus == "completed" || state.Claim.DetailStatus == "manual" {
			detailStatus = "completed"
		}
		shippingProgress, err = service.persistShippingDetailStrict(shippingProgress, notes, detailStatus)
		if err != nil {
			return nil, err
		}
	}
	if selectedShipping && shippingProgress != nil {
		shippingProgress, err = service.finalizeShippingAddressStrict(ctx, snapshot, rawOrdinal, shippingProgress)
		if err != nil {
			return nil, err
		}
		if shippingProgress != nil && shippingProgress.Status == "conflict" && shippingProgress.Reason == "contract_identity_mismatch" && shippingProgress.Sticky {
			if freezeErr := service.freezeClaimFromShipping(ctx, id, "contract_identity_mismatch", "最终回读合同身份不一致", user.Username); freezeErr != nil {
				return nil, freezeErr
			}
			return nil, Conflict("智邦合同或客户身份与订单不一致，已冻结后续写入与关联，请人工核对")
		}
	}
	// Address PUT/readback can race with an upstream contract edit. Re-read the
	// complete contract after that stage as well; only this final snapshot may
	// be attached and trigger approval/rebate side effects.
	if selectedShipping {
		postAddressDetail, readErr := service.document(ctx, user.Token, contractDetailPath, Object{"ord": remote})
		if readErr != nil {
			return nil, readErr
		}
		if identityErr := verifyContractDetailIdentityForOrd(postAddressDetail, payload, rawOrdinal, expectedCustomerID); identityErr != nil {
			return nil, freezeAll(rawOrdinal, "contract_identity_mismatch", "设址后智邦合同身份发生变化，已冻结后续关联，请人工核对")
		}
		if verifyErr := service.verifyShipping(postAddressDetail, payload, Int(snapshot["total_cents"]), false); verifyErr != nil {
			return nil, freezeAll(rawOrdinal, "contract_identity_mismatch", "设址后智邦合同金额或内容发生变化，已冻结后续关联，请人工核对")
		}
	}
	state, err = service.renewContractClaim(ctx, state)
	if err != nil {
		return nil, Conflict("合同归属凭证已失效，请刷新后只读核对已有合同")
	}
	return service.attach(ctx, user, state, Str(result["number"]), rawOrdinal, snapshot, notes, revision)
}

func contractReceiptIdentity(data Object) Object {
	if len(data) == 0 {
		return nil
	}
	receipt := Object{}
	for _, key := range []string{"ord", "Id", "id", "Htid", "HTId", "CompanyName", "Money1"} {
		if value, ok := data[key]; ok && value != nil {
			receipt[key] = value
		}
	}
	if len(receipt) == 0 {
		return nil
	}
	return receipt
}

func verifyAddReceiptIdentity(receipt Object, ord, number, customer string) bool {
	if len(receipt) == 0 {
		return false
	}
	for _, key := range []string{"ord", "Id", "id"} {
		if value, present := receipt[key]; present && value != nil {
			actual, valid := contractIdentityText(value)
			if !valid || actual != ord {
				return false
			}
		}
	}
	for _, key := range []string{"Htid", "HTId"} {
		if value, present := receipt[key]; present && value != nil {
			if contractTrim(value) != number {
				return false
			}
		}
	}
	if value, present := receipt["CompanyName"]; present && value != nil {
		if contractTrim(value) != contractTrim(customer) {
			return false
		}
	}
	return true
}

func contractRevision(order Object, revision *int64) error {
	if order["state"] == "approved" && (revision == nil || order["zhibang_id"] != nil) {
		return nil
	}
	if order["state"] == "pending" && revision != nil && *revision == Int(order["return_revision"]) {
		return nil
	}
	return Conflict("订单状态已变化，请刷新后重新操作")
}
func (service *contractService) claim(ctx context.Context, user Identity, id string, payload Object, revision *int64) error {
	tx, err := service.app.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := ReadOrder(ctx, tx, id, user)
	if err != nil {
		return err
	}
	if err = contractRevision(current, revision); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO contract_exports(order_id,external_number) VALUES(?,?)", id, current["number"]); err != nil {
		return err
	}
	text, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, "UPDATE contract_exports SET submitted_payload=? WHERE order_id=? AND submitted_payload IS NULL AND zhibang_number IS NULL", string(text), id)
	if err != nil {
		return err
	}
	count, _ := result.RowsAffected()
	if count != 1 {
		return Conflict("合同状态已变化，请刷新订单并回查")
	}
	return tx.Commit()
}
func (service *contractService) release(ctx context.Context, id string, payload Object) error {
	text, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = service.app.DB.ExecContext(ctx, "UPDATE contract_exports SET submitted_payload=NULL WHERE order_id=? AND zhibang_number IS NULL AND submitted_payload=?", id, string(text))
	return err
}

func (service *contractService) attach(ctx context.Context, user Identity, state claimState, number, ord string, snapshot Object, notes []contractNote, revision *int64) (Object, error) {
	id := state.Claim.OrderID
	tx, err := service.app.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	order, err := ReadOrder(ctx, tx, id, user)
	if err != nil {
		return nil, err
	}
	if err = contractRevision(order, revision); err != nil {
		return nil, err
	}
	claim, err := readContractClaimTx(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if claim != nil && (claim.Stage == "conflict" || claim.Sticky) {
		return nil, claimConflictError(claim)
	}
	if current := order["zhibang_number"]; current != nil {
		if current == number && order["zhibang_id"] == ord && claim != nil && claim.Stage == "confirmed" {
			return VisibleOrder(order, user)
		}
		return nil, Conflict("订单已关联其他智邦合同")
	}
	if claim == nil || claim.Stage != "confirmed" || claim.ConfirmedOrd != ord || claim.ContractNumber != number {
		return nil, Conflict("合同归属尚未确认，禁止关联和审批")
	}
	if claim.Sticky || claim.Stage == "conflict" {
		return nil, claimConflictError(claim)
	}
	if state.Claim == nil || state.LeaseToken == "" || !claim.LeaseToken.Valid || claim.LeaseToken.String != state.LeaseToken ||
		claim.LeaseGeneration != state.Claim.LeaseGeneration || claim.Revision != state.Claim.Revision {
		return nil, Conflict("合同归属凭证已失效，请刷新后只读核对")
	}
	nowMS, err := dbNowMS(ctx, tx)
	if err != nil {
		return nil, err
	}
	if !claim.LeaseUntilMS.Valid || claim.LeaseUntilMS.Int64 <= nowMS {
		return nil, Conflict("合同归属凭证租约已到期，请刷新后只读核对")
	}
	if claim.DetailStatus != "completed" && claim.DetailStatus != "manual" {
		return nil, Conflict("合同明细尚未核对完成，禁止关联和审批")
	}
	var criticalDetail int
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM contract_detail_progress WHERE order_id=? AND claim_revision=? AND state='manual')`, id, claim.DetailPlanRev).Scan(&criticalDetail); err != nil {
		return nil, err
	}
	if criticalDetail != 0 {
		return nil, Conflict("合同明细存在关键冲突，禁止关联和审批，请人工核对")
	}
	occupied, err := contractOrdinalOccupiedTx(ctx, tx, id, claim.Instance, ord)
	if err != nil {
		return nil, err
	}
	if occupied {
		return nil, Conflict("该智邦合同已被其他订单占用或存在冲突记录")
	}
	occupied, err = contractNumberOccupiedTx(ctx, tx, id, claim.Instance, number)
	if err != nil {
		return nil, err
	}
	if occupied {
		return nil, Conflict("该智邦合同编号已被其他订单占用")
	}
	now := Timestamp()
	if order["state"] == "pending" {
		if _, err = tx.ExecContext(ctx, "UPDATE orders SET state='approved',approved_at=? WHERE id=?", now, id); err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO order_events(order_id,actor,action,created_at) SELECT ?,?,'approved',? WHERE NOT EXISTS (SELECT 1 FROM order_events WHERE order_id=? AND action='approved')", id, user.Username, now, id); err != nil {
			return nil, err
		}
	}
	if _, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO contract_exports(order_id,external_number) VALUES(?,?)", id, number); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE contract_exports SET zhibang_number=?, zhibang_id=?, linked_at=? WHERE order_id=?", number, ord, now, id); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO rebate_entries(order_id,month,amount_cents,reason) VALUES(?,?,?,'订单确认返利')", id, now[:7], contractRebate(snapshot)); err != nil {
		return nil, err
	}
	if err = insertClaimHistoryTx(ctx, tx, id, claim.Revision, "confirmed", "attached", ord, user.Username); err != nil {
		return nil, err
	}
	for _, note := range notes {
		if _, err = tx.ExecContext(ctx, "INSERT INTO contract_write_notes(order_id,kind,detail,created_at) VALUES(?,?,?,?)", id, note.kind, note.text, now); err != nil {
			return nil, err
		}
	}
	current, err := ReadOrder(ctx, tx, id, user)
	if err != nil {
		return nil, err
	}
	view, err := VisibleOrder(current, user)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return view, nil
}
