package sales

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"
)

type resubmission struct {
	Revision int64      `json:"return_revision"`
	Input    orderInput `json:"input"`
}

func (app *App) resubmit(ctx context.Context, user Identity, id string, edit resubmission) (Object, error) {
	input := edit.Input
	if err := input.checkShippingPermission(user); err != nil {
		return nil, err
	}
	if input.Draft != nil {
		return nil, Bad("退回重提请使用原订单")
	}
	if err := input.Header.invoice(); err != nil {
		return nil, err
	}
	body := edit.receipt()
	check := func(db orderReader) (Object, bool, error) {
		order, err := ReadOrder(ctx, db, id, user)
		if err != nil {
			return nil, false, err
		}
		if !user.Admin && order["created_by"] != user.Username {
			return nil, false, Permitted(false)
		}
		var priorID, saved string
		err = db.QueryRowContext(ctx, "SELECT order_id,request_body FROM order_resubmissions WHERE request_id=?", input.RequestID).Scan(&priorID, &saved)
		if err == nil {
			if priorID == id && saved == body {
				return order, true, nil
			}
			return nil, false, Conflict("该请求编号已用于其他修改")
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, false, err
		}
		if order["state"] != "returned" || Int(order["return_revision"]) != edit.Revision {
			return nil, false, Conflict("订单状态已变化，请刷新后重新打开编辑")
		}
		normal, gift := "正常", "赠送"
		if app.Contract != nil {
			normal, gift = app.Contract.BusinessTypes()
		}
		if ReturnedOrderRequiresStaffPrivilege(user, Obj(order["snapshot"]), normal, gift) {
			return nil, false, Fail(403, ReturnedPrivilegeBlockedMessage)
		}
		if err := ensureNoOpenContractClaim(ctx, db, id, order["zhibang_id"] != nil); err != nil {
			return nil, false, err
		}
		return order, false, nil
	}
	order, exists, err := check(app.DB)
	if err != nil {
		return nil, err
	}
	if exists {
		return app.visibleOrder(order, user)
	}
	history := map[string]bool{}
	for _, line := range Objects(Obj(order["snapshot"])["lines"]) {
		if value := Str(line["business_type"]); value != "" && line["business_type_verified"] == value {
			history[value] = true
		}
	}
	snapshot, err := app.confirmed(ctx, user, input, history, false)
	if err != nil {
		return nil, err
	}
	if err = freezeShippingPermission(snapshot, user, id, input.CustomerID, edit.Revision); err != nil {
		return nil, err
	}
	tx, err := app.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	order, exists, err = check(tx)
	if err != nil {
		return nil, err
	}
	if exists {
		return app.visibleOrder(order, user)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO order_resubmissions(request_id,order_id,return_revision,request_body,previous_snapshot,previous_remark,submitted_at) SELECT ?,id,?,?,snapshot,remark,? FROM orders WHERE id=?`, input.RequestID, edit.Revision, body, Timestamp(), id)
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE orders SET customer_id=?,state='pending',snapshot=?,total_cents=?,remark=? WHERE id=?`, input.CustomerID, jsonText(snapshot), Int(snapshot["total_cents"]), input.Remark, id)
	if err != nil {
		return nil, err
	}
	if err = app.Policy.RecordFreight(ctx, tx, id, input.CustomerID, snapshot, user.Username); err != nil {
		return nil, err
	}
	return commitView(ctx, tx, id, user, app)
}

func commitView(ctx context.Context, tx *sql.Tx, id string, user Identity, app *App) (Object, error) {
	order, err := ReadOrder(ctx, tx, id, user)
	if err != nil {
		return nil, err
	}
	view, err := app.visibleOrder(order, user)
	if err != nil {
		return nil, err
	}
	return view, tx.Commit()
}

func (app *App) transition(ctx context.Context, user Identity, id, action string) (Object, error) {
	tx, err := app.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	order, err := ReadOrder(ctx, tx, id, user)
	if err != nil {
		return nil, err
	}
	if !user.Finance() && ((action != "cancel" && action != "delete") || order["created_by"] != user.Username) {
		return nil, Permitted(false)
	}
	now := LocalTime()
	stamp := now.Format(time.RFC3339Nano)
	pending := order["state"] == "pending"
	if action == "approve" {
		if err = checkOrderShippingPermission(order); err != nil {
			return nil, err
		}
	}
	if service, ok := app.Contract.(*contractService); ok && pending && action == "return" && user.Finance() {
		claim, _ := order["contract_claim"].(*contractClaim)
		if claim != nil && claim.Stage == "checking" && claim.SendAttempt == 0 && claim.ReturnRevision == Int(order["return_revision"]) {
			intent := FrozenIntent{Instance: claim.Instance, EntryMode: ContractEntryMode(claim.EntryMode)}
			closeCtx := contractSubmitContext(ctx, user, intent, DefaultContractCapabilityProfile(intent.Instance), ContractPreflightDecision{})
			if err = service.closeUnsentTx(closeCtx, tx, LeaseBoundary{OrderID: id, ReturnRevision: claim.ReturnRevision}, true); err != nil {
				return nil, err
			}
			order, err = ReadOrder(ctx, tx, id, user)
			if err != nil {
				return nil, err
			}
		}
	}
	if action == "delete" {
		if err = ensureNoOpenContractClaim(ctx, tx, id, order["zhibang_id"] != nil); err != nil {
			return nil, err
		}
		if !pending || order["contract_submitted"] == true || order["zhibang_number"] != nil {
			return nil, Conflict("只有待审核且未发起智邦合同写入的订单可以删除")
		}
		if _, err = tx.ExecContext(ctx, `UPDATE orders SET deleted_at=?,deleted_by=? WHERE id=?`, stamp, user.Username, id); err != nil {
			return nil, err
		}
		return Object{"order": Object{"number": order["number"], "state": "deleted"}}, tx.Commit()
	}
	if action == "approve" && app.Mode != "demo" {
		revision := Int(order["return_revision"])
		if err = tx.Rollback(); err != nil {
			return nil, err
		}
		return app.Contract.Submit(ctx, user, id, &revision)
	}
	if err = ensureNoOpenContractClaim(ctx, tx, id, order["zhibang_id"] != nil); err != nil {
		return nil, err
	}
	if pending && order["contract_submitted"] == true {
		return nil, Conflict("智邦合同已发起写入，请先核对结果")
	}
	var event string
	switch {
	case pending && action == "approve":
		event = "approved"
		snapshot := Obj(order["snapshot"])
		amount := Int(snapshot["rebate_cents"])
		if snapshot["rebate_cents"] == nil {
			amount = (Int(snapshot["total_cents"])*Int(snapshot["rebate_bps"]) + 5000) / 10000
		}
		if _, err = tx.ExecContext(ctx, "UPDATE orders SET state='approved',approved_at=? WHERE id=?", stamp, id); err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO rebate_entries(order_id,month,amount_cents,reason) VALUES(?,?,?,'订单审核')", id, now.Format("2006-01"), amount); err != nil {
			return nil, err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO contract_exports(order_id,external_number) VALUES(?,?)", id, order["number"])
	case pending && action == "return":
		event = "returned"
		_, err = tx.ExecContext(ctx, "UPDATE orders SET state='returned',return_revision=return_revision+1 WHERE id=?", id)
	case (pending || order["state"] == "returned") && action == "cancel":
		event = "cancelled"
		_, err = tx.ExecContext(ctx, "UPDATE orders SET state='cancelled' WHERE id=?", id)
	default:
		return nil, Conflict("当前订单状态不允许该操作")
	}
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO order_events(order_id,actor,action,created_at) VALUES(?,?,?,?)", id, user.Username, event, stamp); err != nil {
		return nil, err
	}
	return commitView(ctx, tx, id, user, app)
}

type auditOrderKey struct{}
type auditRequestKey struct{}

func (app *App) mutate(operation string) Handler {
	return func(writer http.ResponseWriter, req *http.Request, user Identity) error {
		id, action := req.PathValue("id"), operation
		var input orderInput
		var edit resubmission
		switch operation {
		case "create", "create_contract":
			if err := Body(req, &input); err != nil {
				return err
			}
			if err := input.prepare(); err != nil {
				return err
			}
			id = input.RequestID
		case "resubmit":
			if err := Body(req, &edit); err != nil {
				return err
			}
			if err := edit.Input.prepare(); err != nil {
				return err
			}
		case "actions":
			if err := Body(req, &action); err != nil {
				return err
			}
		}
		started := time.Now()
		Audit("order.start", Object{"operation": action, "order_id": id})
		ctx := context.WithValue(req.Context(), auditOrderKey{}, id)
		requestID := id
		if input.RequestID != "" {
			requestID = input.RequestID
		}
		ctx = context.WithValue(ctx, auditRequestKey{}, requestID)
		var view Object
		var err error
		switch operation {
		case "create", "create_contract":
			view, err = app.createOrder(ctx, user, input, operation == "create_contract")
		case "resubmit":
			view, err = app.resubmit(ctx, user, id, edit)
		default:
			view, err = app.transition(ctx, user, id, action)
		}
		data := Object{"operation": action, "order_id": id, "elapsed_ms": time.Since(started).Milliseconds(), "status": 200}
		if err != nil {
			data["status"] = 500
			var failure *APIError
			if errors.As(err, &failure) {
				data["status"] = failure.Status
			}
		} else {
			order := Obj(view["order"])
			data["order_number"] = order["number"]
			data["state"] = order["state"]
			data["contract_number"] = order["zhibang_number"]
		}
		Audit("order.result", data)
		if err != nil {
			return err
		}
		return JSON(writer, 200, view)
	}
}

func RegisterCore(app *App, routes Routes) error {
	registerAuth(app, routes)
	for _, pattern := range []string{"GET /api/order-drafts", "GET /api/order-drafts/{id}", "PUT /api/order-drafts/{id}", "DELETE /api/order-drafts/{id}/{revision}"} {
		routes[pattern] = app.drafts
	}
	routes["GET /api/orders"] = app.orders
	routes["GET /api/orders/{id}"] = app.orderDetail
	routes["POST /api/quote"] = app.quote
	routes["POST /api/orders"] = app.mutate("create")
	routes["POST /api/sales-contracts"] = app.mutate("create_contract")
	routes["DELETE /api/orders/{id}"] = app.mutate("delete")
	routes["POST /api/orders/{id}/actions"] = app.mutate("actions")
	routes["POST /api/orders/{id}/resubmit"] = app.mutate("resubmit")
	return nil
}
