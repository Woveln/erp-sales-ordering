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
		return VisibleOrder(order, user)
	}
	if order["zhibang_number"] != nil {
		return nil, Conflict("订单已有人工登记的合同号码")
	}
	snapshot := Obj(order["snapshot"])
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
	result, err := service.lookup(ctx, user.Token, Str(order["number"]), Str(snapshot["zhibang_name"]))
	if err != nil {
		return nil, err
	}
	var validation error
	if result["status"] == "not_found" && !saved {
		if err = service.validateBusiness(ctx, snapshot); err != nil {
			return nil, err
		}
		write := maps.Clone(payload)
		if item, ok := write["contractList"].([]Object); ok {
			if service.write["contract_list_json_text"] == true {
				text, err := json.Marshal(item)
				if err != nil {
					return nil, err
				}
				write["contractList"] = string(text)
			}
		}
		if err = service.claim(ctx, user, id, payload, revision); err != nil {
			return nil, err
		}
		progress("add", "claimed")
		if _, err = service.document(ctx, user.Token, contractAddPath, write); err != nil {
			code := contractStatus(err)
			if code == 401 || code == 403 {
				return nil, err
			}
			if code == 422 {
				validation = err
			}
		}
		result, err = service.lookup(ctx, user.Token, Str(order["number"]), Str(snapshot["zhibang_name"]))
		if err != nil {
			return nil, err
		}
	}
	if result["status"] != "found" {
		progress("lookup", Str(result["status"]))
		if result["status"] == "not_found" && validation != nil {
			if err := service.release(ctx, id, payload); err != nil {
				return nil, err
			}
			return nil, validation
		}
		messages := map[string]string{"not_found": "智邦尚未返回这张合同，状态待确认。再次操作只会回查", "ambiguous": "智邦存在多个同编号合同，请人工核对", "customer_mismatch": "智邦同编号合同的客户与订单不一致"}
		message := messages[Str(result["status"])]
		if message == "" {
			message = "智邦合同查询结果不完整，无法确认唯一合同"
		}
		return nil, Conflict(message)
	}
	remote, valid := contractInteger(result["id"])
	if !valid || remote <= 0 {
		return nil, Fail(502, "智邦合同内部 ID 无效")
	}
	detail, err := service.document(ctx, user.Token, contractDetailPath, Object{"ord": remote})
	if err != nil {
		return nil, err
	}
	if err = service.verify(detail, payload, Int(snapshot["total_cents"])); err != nil {
		progress("verify", "mismatch")
		return nil, err
	}
	progress("verify", "matched")
	notes, err := service.patch(ctx, user.Token, remote, snapshot, payload, detail, quantityWarning, progress)
	if err != nil {
		return nil, err
	}
	return service.attach(ctx, user, id, Str(result["number"]), remote, snapshot, notes, revision)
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

func (service *contractService) attach(ctx context.Context, user Identity, id, number string, remote int64, snapshot Object, notes []contractNote, revision *int64) (Object, error) {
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
	if current := order["zhibang_number"]; current != nil {
		if current == number && order["zhibang_id"] == strconv.FormatInt(remote, 10) {
			return VisibleOrder(order, user)
		}
		return nil, Conflict("订单已关联其他智邦合同")
	}
	var duplicate bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM contract_exports WHERE zhibang_number=? OR zhibang_id=?)", number, strconv.FormatInt(remote, 10)).Scan(&duplicate); err != nil {
		return nil, err
	}
	if duplicate {
		return nil, Conflict("该智邦合同已关联其他订单")
	}
	now := Timestamp()
	if order["state"] == "pending" {
		if _, err = tx.ExecContext(ctx, "UPDATE orders SET state='approved',approved_at=? WHERE id=?", now, id); err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO order_events(order_id,actor,action,created_at) VALUES(?,?,'approved',?)", id, user.Username, now); err != nil {
			return nil, err
		}
	}
	if _, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO contract_exports(order_id,external_number) VALUES(?,?)", id, number); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE contract_exports SET zhibang_number=?, zhibang_id=?, linked_at=? WHERE order_id=?", number, strconv.FormatInt(remote, 10), now, id); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO rebate_entries(order_id,month,amount_cents,reason) VALUES(?,?,?,'订单确认返利')", id, now[:7], contractRebate(snapshot)); err != nil {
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
