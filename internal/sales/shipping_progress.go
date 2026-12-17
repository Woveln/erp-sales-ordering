package sales

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"
)

var errShippingProgressChanged = errors.New("shipping progress changed")
var errShippingProgressBusy = errors.New("shipping progress busy")

var shippingProcessBoot = UUID()

type shippingNote struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

type shippingProgress struct {
	OrderID         string
	ReturnRevision  int64
	Instance        string
	ContractOrd     string
	ContractNumber  string
	CustomerID      int64
	ZCustomerID     string
	Selection       Object
	Status          string
	Reason          string
	DetailStatus    string
	Attempt         int64
	Revision        int64
	Sticky          bool
	LeaseToken      sql.NullString
	LeaseGeneration int64
	LeaseUntil      sql.NullString
	LastRead        Object
	Notes           []shippingNote
	Operator        sql.NullString
	UpdatedAt       string
}

const shippingProgressColumns = `order_id,return_revision,instance,contract_ord,contract_number,customer_id,zhibang_customer_id,selection_json,status,reason,detail_status,attempt,revision,sticky,lease_token,lease_generation,lease_until,last_read_json,notes_json,operator,updated_at`
const orderShippingProgressColumns = `p.order_id,p.return_revision,p.instance,p.contract_ord,p.contract_number,p.customer_id,p.zhibang_customer_id,p.selection_json,p.status,p.reason,p.detail_status,p.attempt,p.revision,p.sticky,p.lease_token,p.lease_generation,p.lease_until,p.last_read_json,p.notes_json,p.operator,p.updated_at`

func nullableString(value sql.NullString) any {
	if !value.Valid {
		return nil
	}
	return value.String
}

func (progress shippingProgress) object() Object {
	if progress.OrderID == "" {
		return nil
	}
	return Object{
		"order_id": progress.OrderID, "return_revision": progress.ReturnRevision,
		"instance": progress.Instance, "contract_ord": progress.ContractOrd, "contract_number": progress.ContractNumber,
		"customer_id": progress.CustomerID, "zhibang_customer_id": progress.ZCustomerID,
		"selection": progress.Selection, "status": progress.Status, "reason": progress.Reason,
		"detail_status": progress.DetailStatus, "attempt": progress.Attempt, "revision": progress.Revision,
		"sticky": progress.Sticky, "lease_token": nullableString(progress.LeaseToken), "lease_until": nullableString(progress.LeaseUntil),
		"lease_generation": progress.LeaseGeneration,
		"last_read":        progress.LastRead, "notes": progress.Notes, "operator": nullableString(progress.Operator), "updated_at": progress.UpdatedAt,
	}
}

type shippingProgressScan struct {
	OrderID         sql.NullString
	ReturnRevision  sql.NullInt64
	Instance        sql.NullString
	ContractOrd     sql.NullString
	ContractNumber  sql.NullString
	CustomerID      sql.NullInt64
	ZCustomerID     sql.NullString
	Selection       sql.NullString
	Status          sql.NullString
	Reason          sql.NullString
	DetailStatus    sql.NullString
	Attempt         sql.NullInt64
	Revision        sql.NullInt64
	Sticky          sql.NullInt64
	LeaseToken      sql.NullString
	LeaseGeneration sql.NullInt64
	LeaseUntil      sql.NullString
	LastRead        sql.NullString
	Notes           sql.NullString
	Operator        sql.NullString
	UpdatedAt       sql.NullString
}

func (scan *shippingProgressScan) dest() []any {
	return []any{
		&scan.OrderID, &scan.ReturnRevision, &scan.Instance, &scan.ContractOrd, &scan.ContractNumber,
		&scan.CustomerID, &scan.ZCustomerID, &scan.Selection, &scan.Status, &scan.Reason, &scan.DetailStatus,
		&scan.Attempt, &scan.Revision, &scan.Sticky, &scan.LeaseToken, &scan.LeaseGeneration, &scan.LeaseUntil,
		&scan.LastRead, &scan.Notes, &scan.Operator, &scan.UpdatedAt,
	}
}

func (scan shippingProgressScan) progress() (*shippingProgress, error) {
	if !scan.OrderID.Valid {
		return nil, nil
	}
	progress := &shippingProgress{
		OrderID: scan.OrderID.String, ReturnRevision: scan.ReturnRevision.Int64,
		Instance: scan.Instance.String, ContractOrd: scan.ContractOrd.String, ContractNumber: scan.ContractNumber.String,
		CustomerID: scan.CustomerID.Int64, ZCustomerID: scan.ZCustomerID.String,
		Status: scan.Status.String, Reason: scan.Reason.String, DetailStatus: scan.DetailStatus.String,
		Attempt: scan.Attempt.Int64, Revision: scan.Revision.Int64, Sticky: scan.Sticky.Int64 != 0,
		LeaseToken: scan.LeaseToken, LeaseGeneration: scan.LeaseGeneration.Int64, LeaseUntil: scan.LeaseUntil, Operator: scan.Operator, UpdatedAt: scan.UpdatedAt.String,
	}
	if scan.Selection.Valid {
		var object Object
		if Decode([]byte(scan.Selection.String), &object) != nil || object == nil {
			return nil, Fail(500, "订单收货地址进度无法读取")
		}
		progress.Selection = object
	}
	if scan.LastRead.Valid && scan.LastRead.String != "" {
		var object Object
		if Decode([]byte(scan.LastRead.String), &object) != nil || object == nil {
			return nil, Fail(500, "订单收货地址进度无法读取")
		}
		progress.LastRead = object
	}
	if scan.Notes.Valid && scan.Notes.String != "" {
		if Decode([]byte(scan.Notes.String), &progress.Notes) != nil {
			return nil, Fail(500, "订单收货地址进度无法读取")
		}
	}
	return progress, nil
}

func scanShippingProgress(row scanner) (*shippingProgress, error) {
	var scan shippingProgressScan
	err := row.Scan(scan.dest()...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return scan.progress()
}

func readShippingProgressTx(ctx context.Context, tx *sql.Tx, orderID string) (*shippingProgress, error) {
	return scanShippingProgress(tx.QueryRowContext(ctx, "SELECT "+shippingProgressColumns+" FROM contract_shipping_progress WHERE order_id=?", orderID))
}

func readShippingProgress(ctx context.Context, db *sql.DB, orderID string) (*shippingProgress, error) {
	return scanShippingProgress(db.QueryRowContext(ctx, "SELECT "+shippingProgressColumns+" FROM contract_shipping_progress WHERE order_id=?", orderID))
}

func readShippingProgressByContractTx(ctx context.Context, tx *sql.Tx, instance, ord string) (*shippingProgress, error) {
	return scanShippingProgress(tx.QueryRowContext(ctx, "SELECT "+shippingProgressColumns+" FROM contract_shipping_progress WHERE instance=? AND contract_ord=?", instance, ord))
}

func (progress *shippingProgress) sameSelection(selection Object) bool {
	return jsonText(progress.Selection) == jsonText(selection)
}

func (app *App) ensureShippingProgress(ctx context.Context, order Object, instance, ord, number, operator string) (*shippingProgress, error) {
	snapshot := Obj(order["snapshot"])
	_, _, customerID, present, err := decodeFrozenShipping(snapshot)
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, nil
	}
	if Int(order["customer_id"]) != customerID {
		return nil, Conflict("订单收货地址与订单客户不一致，请人工核对")
	}
	zCustomer, err := shippingFrozenCustomerID(snapshot)
	if err != nil {
		return nil, err
	}
	if instance == "" {
		instance = "unknown"
	}
	frozen := Obj(snapshot["shipping_address"])
	now := Timestamp()
	tx, err := app.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if existing, err := readShippingProgressTx(ctx, tx, Str(order["id"])); err != nil {
		return nil, err
	} else if existing != nil {
		if existing.Instance != instance || existing.ContractOrd != ord {
			return nil, Conflict("订单合同或智邦实例已变化，请人工核对收货地址进度")
		}
		if existing.CustomerID != customerID || existing.ZCustomerID != zCustomer {
			return nil, Conflict("订单客户与已登记收货地址进度不一致，请人工核对")
		}
		if existing.ContractNumber != "" && number != "" && existing.ContractNumber != number {
			return nil, Conflict("订单合同号与已登记进度不一致，请人工核对收货地址进度")
		}
		if !existing.sameSelection(frozen) {
			return nil, Conflict("订单收货地址与已登记进度不一致，请人工核对")
		}
		if existing.ReturnRevision != Int(order["return_revision"]) {
			return nil, Conflict("订单修订已变化，请人工核对收货地址进度")
		}
		return existing, nil
	}
	if occupied, err := readShippingProgressByContractTx(ctx, tx, instance, ord); err != nil {
		return nil, err
	} else if occupied != nil && occupied.OrderID != Str(order["id"]) {
		return nil, Conflict("该智邦合同已关联其他订单的收货地址进度")
	}
	selectionText := jsonText(frozen)
	_, err = tx.ExecContext(ctx, `INSERT INTO contract_shipping_progress(order_id,return_revision,instance,contract_ord,contract_number,customer_id,zhibang_customer_id,selection_json,status,reason,detail_status,attempt,revision,sticky,lease_generation,operator,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, Str(order["id"]), Int(order["return_revision"]), instance, ord, number, customerID, zCustomer, selectionText, "pending_verification", "set_pending", "pending", 0, 1, 0, 0, operator, now, now)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return nil, Conflict("该智邦合同已关联其他订单的收货地址进度")
		}
		return nil, err
	}
	progress := &shippingProgress{
		OrderID: Str(order["id"]), ReturnRevision: Int(order["return_revision"]), Instance: instance, ContractOrd: ord, ContractNumber: number,
		CustomerID: customerID, ZCustomerID: zCustomer, Selection: frozen, Status: "pending_verification", Reason: "set_pending",
		DetailStatus: "pending", Attempt: 0, Revision: 1, Operator: sql.NullString{String: operator, Valid: operator != ""}, UpdatedAt: now,
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return progress, nil
}

func acquireShippingLease(ctx context.Context, db *sql.DB, orderID, token string, duration time.Duration, expectedRevision *int64) (*shippingProgress, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	progress, err := readShippingProgressTx(ctx, tx, orderID)
	if err != nil || progress == nil {
		return progress, err
	}
	if expectedRevision != nil && progress.Revision != *expectedRevision {
		return nil, errShippingProgressChanged
	}
	now, err := shippingDBTime(ctx, tx)
	if err != nil {
		return nil, err
	}
	oldGeneration := progress.LeaseGeneration
	oldRevision := progress.Revision
	if progress.LeaseToken.Valid && progress.LeaseToken.String != "" && progress.LeaseToken.String != token && shippingLeaseActive(progress.LeaseToken.String, progress.LeaseUntil, now) {
		return nil, errShippingProgressBusy
	}
	nextGeneration := oldGeneration + 1
	until := now.Add(duration).UTC().Format(time.RFC3339Nano)
	result, err := tx.ExecContext(ctx, `UPDATE contract_shipping_progress SET lease_token=?,lease_generation=?,lease_until=?,updated_at=? WHERE order_id=? AND revision=? AND lease_generation=?`, token, nextGeneration, until, Timestamp(), orderID, oldRevision, oldGeneration)
	if err != nil {
		return nil, err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return nil, errShippingProgressChanged
	}
	progress.LeaseToken = sql.NullString{String: token, Valid: true}
	progress.LeaseGeneration = nextGeneration
	progress.LeaseUntil = sql.NullString{String: until, Valid: true}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return progress, nil
}

func shippingLeaseToken() string {
	return "boot:" + shippingProcessBoot + ":" + UUID()
}

func shippingLeaseActive(token string, until sql.NullString, now time.Time) bool {
	if !until.Valid {
		return false
	}
	expiry, err := time.Parse(time.RFC3339Nano, until.String)
	return err == nil && expiry.After(now)
}

func shippingDBTime(ctx context.Context, tx *sql.Tx) (time.Time, error) {
	var seconds int64
	if err := tx.QueryRowContext(ctx, `SELECT CAST(strftime('%s','now') AS INTEGER)`).Scan(&seconds); err != nil {
		return time.Time{}, err
	}
	return time.Unix(seconds, 0).UTC(), nil
}

func renewShippingLease(ctx context.Context, db *sql.DB, orderID, token string, generation, expectedRevision int64, duration time.Duration) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	progress, err := readShippingProgressTx(ctx, tx, orderID)
	if err != nil {
		return 0, err
	}
	if progress == nil {
		return 0, errShippingProgressChanged
	}
	now, err := shippingDBTime(ctx, tx)
	if err != nil {
		return 0, err
	}
	if !progress.LeaseToken.Valid || progress.LeaseToken.String != token || progress.LeaseGeneration != generation || progress.Revision != expectedRevision || !shippingLeaseActive(token, progress.LeaseUntil, now) {
		return 0, errShippingProgressChanged
	}
	until := now.Add(duration).UTC().Format(time.RFC3339Nano)
	nextRevision := progress.Revision + 1
	result, err := tx.ExecContext(ctx, `UPDATE contract_shipping_progress SET lease_until=?,revision=?,updated_at=? WHERE order_id=? AND lease_token=? AND lease_generation=? AND revision=?`, until, nextRevision, Timestamp(), orderID, token, generation, progress.Revision)
	if err != nil {
		return 0, err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return 0, errShippingProgressChanged
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return nextRevision, nil
}

func releaseShippingLease(ctx context.Context, db *sql.DB, orderID, token string, generation int64) {
	if token == "" {
		return
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	progress, err := readShippingProgressTx(ctx, tx, orderID)
	if err != nil || progress == nil || !progress.LeaseToken.Valid || progress.LeaseToken.String != token || progress.LeaseGeneration != generation {
		return
	}
	_, _ = tx.ExecContext(ctx, `UPDATE contract_shipping_progress SET lease_token=NULL,lease_until=NULL,updated_at=? WHERE order_id=? AND lease_token=? AND lease_generation=? AND revision=?`,
		Timestamp(), orderID, token, generation, progress.Revision)
	_ = tx.Commit()
}

func updateShippingProgress(ctx context.Context, db *sql.DB, orderID, leaseToken string, leaseGeneration, expectedRevision int64, mutate func(*shippingProgress)) (*shippingProgress, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	progress, err := readShippingProgressTx(ctx, tx, orderID)
	if err != nil {
		return nil, err
	}
	if progress == nil {
		return nil, Missing("收货地址进度不存在")
	}
	if progress.Revision != expectedRevision {
		return nil, errShippingProgressChanged
	}
	if leaseToken != "" && (!progress.LeaseToken.Valid || progress.LeaseToken.String != leaseToken || progress.LeaseGeneration != leaseGeneration) {
		return nil, errShippingProgressChanged
	}
	if leaseToken != "" {
		now, err := shippingDBTime(ctx, tx)
		if err != nil {
			return nil, err
		}
		if !shippingLeaseActive(leaseToken, progress.LeaseUntil, now) {
			return nil, errShippingProgressChanged
		}
	}
	oldRevision := progress.Revision
	mutate(progress)
	progress.Revision = oldRevision + 1
	progress.UpdatedAt = Timestamp()
	lastRead := ""
	if progress.LastRead != nil {
		lastRead = jsonText(progress.LastRead)
	}
	var lastReadValue any
	if lastRead != "" {
		lastReadValue = lastRead
	}
	var notesValue any
	if len(progress.Notes) > 0 {
		notesValue = jsonText(progress.Notes)
	}
	sticky := 0
	if progress.Sticky {
		sticky = 1
	}
	query := `UPDATE contract_shipping_progress SET status=?,reason=?,detail_status=?,attempt=?,revision=?,sticky=?,last_read_json=?,notes_json=?,operator=?,updated_at=? WHERE order_id=? AND revision=?`
	args := []any{progress.Status, progress.Reason, progress.DetailStatus, progress.Attempt, progress.Revision, sticky, lastReadValue, notesValue, progress.Operator, progress.UpdatedAt, orderID, oldRevision}
	if leaseToken != "" {
		query += ` AND lease_token=? AND lease_generation=?`
		args = append(args, leaseToken, leaseGeneration)
	}
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return nil, errShippingProgressChanged
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return progress, nil
}

func shippingProgressReason(status, reason string) string {
	if reason != "" {
		return reason
	}
	if status == "verified" {
		return "verified"
	}
	return "set_pending"
}

func shippingContractOrdForStorage(ord, orderID string) string {
	remote, valid := contractInteger(ord)
	if !valid || remote <= 0 || !shippingCanonicalUint(ord) || strconv.FormatInt(remote, 10) != ord {
		return "invalid:" + orderID
	}
	return ord
}

func shippingStatusFor(snapshot Object, progress *shippingProgress, hasContract bool) (string, string) {
	if Str(snapshot["delivery_method"]) == "pickup" {
		return "not_required", ""
	}
	if snapshot["after_add_shipping"] != nil {
		if hasContract {
			return "pending_verification", "manual_address"
		}
		return "pending_contract", ""
	}
	_, _, _, present, err := decodeFrozenShipping(snapshot)
	if err != nil || !present {
		return "not_selected", ""
	}
	if progress != nil && progress.OrderID != "" {
		return progress.Status, shippingProgressReason(progress.Status, progress.Reason)
	}
	if hasContract {
		return "pending_verification", "set_pending"
	}
	return "pending_contract", ""
}

func snapshotHasShipping(snapshot Object) bool {
	_, _, _, present, err := decodeFrozenShipping(snapshot)
	return err == nil && present
}
