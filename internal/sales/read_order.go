package sales

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"time"
)

const manualStatusSQL = `(SELECT CASE WHEN state='pending' THEN 'pending_verification' WHEN conflicted THEN 'conflict' WHEN drifted THEN 'drifted' WHEN verified_digest IS NOT NULL THEN 'verified' END FROM manual_shipping_attempts WHERE order_id=o.id)`
const orderFields = `SELECT o.return_revision,o.id,o.number,o.customer_id,o.state,o.created_at,o.approved_at,o.snapshot,o.total_cents,o.remark,e.zhibang_number,e.zhibang_id,e.submitted_payload IS NOT NULL,o.created_by,o.source,` + manualStatusSQL + `,` + orderShippingProgressColumns + `,` + orderContractClaimColumns + ` FROM orders o LEFT JOIN contract_exports e ON e.order_id=o.id LEFT JOIN contract_shipping_progress p ON p.order_id=o.id LEFT JOIN contract_claims c ON c.order_id=o.id WHERE o.deleted_at IS NULL AND (? OR CASE WHEN ?<>0 THEN o.customer_id=? ELSE o.created_by=? END)`

func scanOrder(row scanner) (Object, error) {
	fields := strings.Fields("return_revision id number customer_id state created_at approved_at snapshot total_cents remark zhibang_number zhibang_id contract_submitted created_by source")
	values := make([]any, len(fields))
	refs := make([]any, 0, len(fields)+19)
	for index := range values {
		refs = append(refs, &values[index])
	}
	var manualStatus sql.NullString
	refs = append(refs, &manualStatus)
	var progressScan shippingProgressScan
	refs = append(refs, progressScan.dest()...)
	var claimScan contractClaimScan
	refs = append(refs, claimScan.dest()...)
	if err := row.Scan(refs...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, Missing("订单不存在")
		}
		return nil, err
	}
	order := Object{}
	if manualStatus.Valid {
		order["manual_status"] = manualStatus.String
	}
	for index, key := range fields {
		order[key] = values[index]
	}
	order["contract_submitted"] = Int(order["contract_submitted"]) != 0
	var snapshot Object
	if Decode([]byte(Str(order["snapshot"])), &snapshot) != nil || snapshot == nil {
		return nil, Fail(500, "订单数据无法读取")
	}
	if err := snapshotDefaults(snapshot); err != nil {
		return nil, err
	}
	order["snapshot"] = snapshot
	progress, err := progressScan.progress()
	if err != nil {
		return nil, err
	}
	if progress != nil {
		order["shipping_progress"] = progress
	}
	claim, err := claimScan.claim()
	if err != nil {
		return nil, err
	}
	if claim != nil {
		order["contract_claim"] = claim
		if openContractClaim(claim, order["zhibang_id"] != nil) {
			order["contract_submitted"] = true
		}
	}
	return order, nil
}

func snapshotDefaults(snapshot Object) error {
	var header orderHeader
	if err := Decode([]byte(jsonText(snapshot["header"])), &header); err != nil {
		return Fail(500, "订单数据无法读取")
	}
	header.defaults()
	snapshot["header"] = toObject(header)
	for _, key := range []string{"discount_cents", "freight_cents"} {
		if snapshot[key] == nil {
			snapshot[key] = int64(0)
		}
	}
	if snapshot["rebate_cents"] == nil {
		snapshot["rebate_cents"] = nil
	}
	for _, line := range Objects(snapshot["lines"]) {
		if line == nil {
			return Fail(500, "订单数据无法读取")
		}
		delete(line, "contract_detail")
		for _, key := range []string{"policy", "source_product_id"} {
			if line[key] == nil {
				line[key] = nil
			}
		}
		for _, key := range []string{"auxiliary_quantity", "warehouse", "storage_location", "outbound_method", "note"} {
			if line[key] == nil {
				line[key] = ""
			}
		}
		for _, key := range []string{"discount_cents", "points", "freight_cents"} {
			if line[key] == nil {
				line[key] = int64(0)
			}
		}
		if line["freight_source"] == nil {
			line["freight_source"] = "none"
		}
	}
	return nil
}

type orderReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func ReadOrder(ctx context.Context, db orderReader, id string, user Identity) (Object, error) {
	return scanOrder(db.QueryRowContext(ctx, orderFields+" AND o.id=?", user.Finance(), user.CustomerID, user.CustomerID, user.Username, id))
}
func viewerSnapshot(snapshot Object, user Identity) Object {
	view := maps.Clone(snapshot)
	delete(view, "contract_remark")
	delete(view, "shipping_address")
	delete(view, "after_add_shipping")
	delete(view, "shipping_proof")
	delete(view, "zhibang_customer_id")
	delete(view, "contract_customer_source")
	for _, line := range Objects(view["lines"]) {
		if line["contract_auxiliary_unit_id"] == nil {
			delete(line, "contract_auxiliary_unit_id")
		}
	}
	if !user.Staff() {
		for _, key := range strings.Fields("manual_terms rebate_by_type product_rebate_bps product_rebate_per_unit_cents customer_category") {
			delete(view, key)
		}
		view["rebate_bps"] = int64(0)
		view["rebate_cents"] = nil
		usedKeys := map[string]bool{}
		for _, line := range Objects(snapshot["lines"]) {
			isAutoGift := line["line_origin"] == "rule_gift" || (line["gift"] == true && line["rule_source"] != "manual")
			if !isAutoGift {
				if rk := Str(line["row_key"]); rk != "" {
					usedKeys[rk] = true
				}
			}
		}
		autoGiftSeq := 0
		lines := []Object{}
		for _, line := range Objects(snapshot["lines"]) {
			visible := maps.Clone(line)
			visible["policy"] = nil
			isAutoGift := line["line_origin"] == "rule_gift" || (line["gift"] == true && line["rule_source"] != "manual")
			if isAutoGift {
				visible["note"] = "搭赠"
				for {
					autoGiftSeq++
					candidate := fmt.Sprintf("auto-gift-%d", autoGiftSeq)
					if !usedKeys[candidate] {
						usedKeys[candidate] = true
						visible["row_key"] = candidate
						break
					}
				}
			}
			for _, key := range strings.Fields("discount_policy rule_source rebate_cents catalog_price_cents business_type business_type_verified contract_detail contract_unit base_quantity base_unit_name purchase_main_quantity policy_quantity scheme_title effect_from effect_to refreshed_at source_row_keys requires_gift_assignment") {
				delete(visible, key)
			}
			lines = append(lines, visible)
		}
		view["lines"] = lines
	}
	return view
}
func VisibleOrder(order Object, user Identity) (Object, error) {
	return visibleOrderWithBusinessTypes(order, user, "正常", "赠送")
}

func (app *App) visibleOrder(order Object, user Identity) (Object, error) {
	normal, gift := "正常", "赠送"
	if app != nil && app.Contract != nil {
		normal, gift = app.Contract.BusinessTypes()
	}
	return visibleOrderWithBusinessTypes(order, user, normal, gift)
}

func visibleOrderWithBusinessTypes(order Object, user Identity, normalBusinessType, giftBusinessType string) (Object, error) {
	canEdit := user.Admin || user.Username == order["created_by"]
	canReview := user.Finance()
	canDelete := order["state"] == "pending" && order["contract_submitted"] != true && order["zhibang_number"] == nil && (canEdit || canReview)
	visible := maps.Clone(order)
	delete(visible, "snapshot")
	delete(visible, "shipping_progress")
	delete(visible, "manual_status")
	delete(visible, "contract_claim")
	if !user.Staff() {
		for _, key := range strings.Fields("created_by source zhibang_number zhibang_id contract_submitted") {
			delete(visible, key)
		}
	}
	snapshot := Obj(order["snapshot"])
	progress, _ := order["shipping_progress"].(*shippingProgress)
	hasContract := order["zhibang_id"] != nil || order["zhibang_number"] != nil
	shippingStatus, shippingReason := shippingStatusFor(snapshot, progress, hasContract)
	if status := Str(order["manual_status"]); status != "" && hasContract && snapshot["delivery_method"] == "delivery" {
		shippingStatus, shippingReason = status, "manual_address"
		if status == "drifted" {
			shippingStatus, shippingReason = "conflict", "manual_drift"
		}
	}
	shippingActions := []string{}
	staff := user.Staff()
	claim, _ := order["contract_claim"].(*contractClaim)
	if staff && (claim == nil || claim.ProtocolVersion != claimProtocolV2) && progress != nil && (user.Finance() || user.Username == order["created_by"]) && snapshotHasShipping(snapshot) && Str(snapshot["delivery_method"]) != "pickup" && (shippingStatus == "pending_verification" || shippingStatus == "conflict") {
		shippingActions = append(shippingActions, "reconcile")
	}
	visible["shipping_status"] = shippingStatus
	visible["shipping_actions"] = shippingActions
	if staff {
		visible["shipping_reason"] = shippingReasonOrNil(shippingReason)
		if progress != nil {
			visible["shipping_revision"] = progress.Revision
		} else {
			visible["shipping_revision"] = nil
		}
	} else {
		visible["shipping_reason"] = nil
		visible["shipping_revision"] = nil
	}
	snapshotView := viewerSnapshot(snapshot, user)
	if staff {
		if frozen := Obj(snapshot["after_add_shipping"]); frozen != nil {
			snapshotView["shipping_selection"] = Object{"address_id": frozen["address_id"], "address_version": frozen["address_version"]}
		}
		if selection, _, _, present, err := decodeFrozenShipping(snapshot); err == nil && present {
			snapshotView["shipping_selection"] = Object{"address_id": selection.AddressID, "address_version": selection.AddressVersion}
		}
	} else {
		delete(snapshotView, "shipping_selection")
	}
	return Object{
		"order":                      visible,
		"snapshot":                   snapshotView,
		"can_edit":                   canEdit,
		"can_review":                 canReview,
		"can_manage_contract":        user.Staff() && (canEdit || canReview),
		"can_delete":                 canDelete,
		"returned_privilege_blocked": ReturnedPrivilegeBlocked(order, user, normalBusinessType, giftBusinessType),
	}, nil
}
func (app *App) canReadContractNotes(order Object, user Identity) bool {
	if !user.Staff() || (!user.Finance() && user.Username != order["created_by"]) {
		return false
	}
	permissions := app.Public(user)
	return permissions["can_lookup_contract"] == true || permissions["can_submit_contract"] == true
}

func (app *App) contractNotes(ctx context.Context, id string, summary bool) ([]string, error) {
	rows, err := app.DB.QueryContext(ctx, `SELECT kind,detail FROM contract_write_notes WHERE order_id=? ORDER BY created_at,rowid`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	notes := []string{}
	seen := map[string]bool{}
	for rows.Next() {
		var kind, text string
		if err = rows.Scan(&kind, &text); err != nil {
			return nil, err
		}
		if summary {
			if kind != "detail_field" {
				continue
			}
			title, _, _ := strings.Cut(text, "：")
			switch strings.TrimPrefix(title, "智邦合同明细未映射") {
			case "单件返利与合计返利列", "单件返利列", "合计返利列", "单件运费与合计运费列", "单件运费列", "合计运费列":
				text = title
			default:
				continue
			}
		}
		if !seen[text] {
			notes = append(notes, text)
			seen[text] = true
		}
	}
	return notes, rows.Err()
}

func (app *App) orderDetail(writer http.ResponseWriter, req *http.Request, user Identity) error {
	id := req.PathValue("id")
	order, err := ReadOrder(req.Context(), app.DB, id, user)
	if err != nil {
		return err
	}
	view, err := app.visibleOrder(order, user)
	if err != nil {
		return err
	}
	if user.Staff() {
		rows, err := app.DB.Query(`SELECT actor,action,created_at FROM order_events WHERE order_id=? ORDER BY id`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		events := []Object{}
		for rows.Next() {
			var actor, action, stamp string
			if err = rows.Scan(&actor, &action, &stamp); err != nil {
				return err
			}
			events = append(events, Object{"actor": actor, "action": action, "time": stamp})
		}
		if err = rows.Err(); err != nil {
			return err
		}
		view["events"] = events
		if order["state"] == "approved" && app.canReadContractNotes(order, user) {
			view["contract_write_notes"], err = app.contractNotes(req.Context(), id, true)
			if err != nil {
				return err
			}
		}
		if service, ok := app.Contract.(*contractService); ok {
			if items := service.persistedUnwrittenItems(req.Context(), id); len(items) > 0 {
				view["unwritten_items"] = unwrittenItemsObjects(items)
			}
		}
	}
	return JSON(writer, 200, view)
}

func (app *App) orders(writer http.ResponseWriter, req *http.Request, user Identity) error {
	query := queryValues(req)
	statement := orderFields
	args := []any{user.Finance(), user.CustomerID, user.CustomerID, user.Username}
	if month := query.Get("month"); query.Has("month") {
		if _, err := time.Parse("2006-01", month); err != nil {
			return Bad("月份格式为 YYYY-MM")
		}
		statement += " AND substr(o.created_at,1,7)=?"
		args = append(args, month)
	}
	from, to := strings.TrimSpace(query.Get("date_from")), strings.TrimSpace(query.Get("date_to"))
	if from != "" {
		if _, err := time.Parse(time.DateOnly, from); err != nil {
			return Bad("开始日期格式为 YYYY-MM-DD")
		}
		statement += " AND substr(o.created_at,1,10)>=?"
		args = append(args, from)
	}
	if to != "" {
		if _, err := time.Parse(time.DateOnly, to); err != nil {
			return Bad("截止日期格式为 YYYY-MM-DD")
		}
		if from > to {
			return Bad("开始日期不能晚于截止日期")
		}
		statement += " AND substr(o.created_at,1,10)<=?"
		args = append(args, to)
	}
	if query.Has("customer_id") {
		id := query.integer("customer_id")
		statement += " AND o.customer_id=?"
		args = append(args, id)
	}
	if query.Has("state") {
		statement += " AND o.state=?"
		args = append(args, query.Get("state"))
	}
	if search := strings.TrimSpace(query.Get("search")); search != "" {
		statement += ` AND (instr(o.number,?)>0 OR (? AND instr(COALESCE(e.zhibang_number,''),?)>0) OR instr(json_extract(o.snapshot,'$.customer_name'),?)>0)`
		args = append(args, search, user.Staff(), search, search)
	}
	if operator := strings.TrimSpace(query.Get("operator")); operator != "" && user.Staff() {
		statement += " AND o.created_by=?"
		args = append(args, operator)
	}
	if status := query.Get("contract_status"); query.Has("contract_status") && user.Staff() {
		statement += ` AND o.state='approved' AND CASE WHEN e.zhibang_number IS NOT NULL THEN 'linked' WHEN e.submitted_payload IS NOT NULL THEN 'uncertain' ELSE 'pending' END=?`
		args = append(args, status)
	}
	if query.Has("has_gifts") {
		gift := query.Get("has_gifts") == "true"
		statement += ` AND EXISTS(SELECT 1 FROM json_each(o.snapshot,'$.lines') AS line WHERE json_extract(line.value,'$.gift')=1)=?`
		args = append(args, gift)
	}
	rows, err := app.DB.QueryContext(req.Context(), statement+" ORDER BY o.created_at DESC,o.number DESC", args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	views := []Object{}
	for rows.Next() {
		order, err := scanOrder(rows)
		if err != nil {
			return err
		}
		view, err := app.visibleOrder(order, user)
		if err != nil {
			return err
		}
		views = append(views, view)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	return JSON(writer, 200, views)
}
