package sales

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

type draftBody struct {
	Number            string                 `json:"order_number"`
	Header            orderHeader            `json:"header"`
	CustomerID        *int64                 `json:"customer_id"`
	CustomerName      string                 `json:"customer_name"`
	Address           string                 `json:"address"`
	ShippingSelection shippingSelectionField `json:"shipping_selection,omitzero"`
	Delivery          *string                `json:"delivery_method"`
	FreightMode       *string                `json:"freight_mode,omitempty"`
	Company           *string                `json:"logistics_company,omitempty"`
	Remark            string                 `json:"remark"`
	Items             []orderItem            `json:"items"`
	Terms             *manualTerms           `json:"manual_terms,omitempty"`
}

func (draft *draftBody) UnmarshalJSON(data []byte) error {
	type fields draftBody
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	for _, key := range []string{"customer_name", "address", "remark", "items"} {
		if raw[key] == nil || string(raw[key]) == "null" {
			return &missingJSONField{"draft", key}
		}
	}
	for key := range raw {
		switch key {
		case "order_number", "header", "customer_id", "customer_name", "address", "shipping_selection", "delivery_method", "freight_mode", "logistics_company", "remark", "items", "manual_terms":
		default:
			return fmt.Errorf("draft: unknown field `%s`", key)
		}
	}
	if err := Decode(data, (*fields)(draft)); err != nil {
		return err
	}
	if draft.Delivery != nil && !slices.Contains([]string{"delivery", "pickup"}, *draft.Delivery) {
		return fmt.Errorf("draft.delivery_method: unknown variant `%s`", *draft.Delivery)
	}
	return nil
}

func (draft draftBody) validate() error {
	if draft.CustomerID != nil && !ValidID(*draft.CustomerID) || !validText(draft.Number, 50) || chars(draft.CustomerName) > 200 || chars(draft.Address) > 200 || chars(draft.Remark) > 200 || len(draft.Items) > 100 || draft.CustomerID == nil && len(draft.Items) > 0 {
		return Bad("草稿客户或明细无效")
	}
	if !validFreight(draft.FreightMode) {
		return Bad("运费承担方式无效，请重新选择")
	}
	if textOf(draft.Delivery) != "pickup" {
		if err := draft.ShippingSelection.selection().validate(); err != nil {
			return err
		}
	}
	if !validText(textOf(draft.Company), 50) {
		return Bad("物流公司无效，请重新选择")
	}
	for _, item := range draft.Items {
		_, problem := freightCents(item.Freight)
		_, totalProblem := freightCents(item.FreightTotal)
		if !ValidID(item.ProductID) || item.Quantity < 1 || item.Quantity > 100000 || item.UnitID != nil && !ValidID(*item.UnitID) || problem != "" || totalProblem != "" || item.Freight != nil && item.FreightTotal != nil || chars(item.Name) > 200 || chars(item.Code) > 100 || chars(item.Unit) > 50 || chars(item.Auxiliary) > 20 || chars(item.Warehouse) > 100 || chars(item.Storage) > 100 || chars(item.Outbound) > 100 || chars(item.Note) > 200 || !validText(strings.TrimSpace(textOf(item.BusinessType)), 50) {
			return Bad("商品或订购数量无效")
		}
	}
	return nil
}
func draftView(id, revision, updated string, draft draftBody, full bool) Object {
	result := Object{"id": id, "revision": revision, "updated_at": updated, "customer_name": draft.CustomerName, "item_count": len(draft.Items)}
	if full {
		draft.Header.defaults()
		result["draft"] = draft
	}
	return result
}
func (app *App) drafts(writer http.ResponseWriter, req *http.Request, user Identity) error {
	for _, key := range []string{"id", "revision"} {
		if raw := req.PathValue(key); raw != "" {
			value, reason := canonicalUUID(raw)
			if reason != "" {
				return extraction(400, fmt.Sprintf("Invalid URL: Cannot parse `%s` with value `%s`: UUID parsing failed: %s", key, raw, reason))
			}
			req.SetPathValue(key, value)
		}
	}
	id := req.PathValue("id")
	if req.Method != "PUT" && !user.Staff() {
		return Permitted(false)
	}
	ctx := req.Context()
	switch req.Method {
	case "PUT":
		return app.saveDraft(writer, req, user, id)
	case "DELETE":
		if err := discardDraft(ctx, app.DB, user, draftRef{ID: id, Revision: strings.ToLower(req.PathValue("revision"))}); err != nil {
			return err
		}
		return NoContent(writer)
	}
	rows, err := app.DB.QueryContext(ctx, `SELECT id,revision,updated_at,body FROM order_drafts WHERE owner=? AND (?='' OR id=?) ORDER BY updated_at DESC,id`, user.Username, id, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	list := []Object{}
	for rows.Next() {
		var key, revision, stamp, body string
		if err = rows.Scan(&key, &revision, &stamp, &body); err != nil {
			return err
		}
		var draft draftBody
		if Decode([]byte(body), &draft) != nil {
			return Fail(500, "订单数据无法读取")
		}
		list = append(list, draftView(key, revision, stamp, draft, id != ""))
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if id == "" {
		return JSON(writer, 200, list)
	}
	if len(list) == 0 {
		return Missing("草稿不存在")
	}
	return JSON(writer, 200, list[0])
}
func (app *App) saveDraft(writer http.ResponseWriter, req *http.Request, user Identity, id string) error {
	var input struct {
		Revision *string   `json:"revision"`
		Draft    draftBody `json:"draft"`
	}
	if err := Body(req, &input); err != nil {
		return err
	}
	if err := Permitted(user.Staff()); err != nil {
		return err
	}
	draft := input.Draft
	draft.Header.defaults()
	company := strings.TrimSpace(textOf(draft.Company))
	if textOf(draft.Delivery) == "pickup" || company == "" {
		draft.Company = nil
	} else {
		draft.Company = &company
	}
	if textOf(draft.Delivery) == "pickup" {
		draft.ShippingSelection = shippingSelectionField{Present: true}
		draft.Address = ""
		draft.Header.Recipient = ""
		draft.Header.RecipientPhone = ""
	}
	if err := draft.validate(); err != nil {
		return err
	}
	if err := draft.Terms.validate(user, draft.Items); err != nil {
		return err
	}
	var err error
	draft.Items, draft.Terms, err = normalizeItems(draft.Items, draft.Terms)
	if err != nil {
		return err
	}
	if err = draft.validate(); err != nil {
		return err
	}
	key, stamp, body := UUID(), Timestamp(), jsonText(draft)
	ctx := req.Context()
	tx, err := app.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if input.Revision != nil {
		result, err := tx.ExecContext(ctx, `UPDATE order_drafts SET revision=?,updated_at=?,body=? WHERE id=? AND owner=? AND revision=?`, key, stamp, body, id, user.Username, strings.ToLower(*input.Revision))
		if err != nil {
			return err
		}
		if count, _ := result.RowsAffected(); count != 1 {
			return Conflict("草稿已变化，请重新打开")
		}
	} else {
		var count int
		if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM order_drafts WHERE owner=?", user.Username).Scan(&count); err != nil {
			return err
		}
		if count >= 50 {
			return Conflict("最多保存 50 份草稿，请先处理已有草稿")
		}
		result, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO order_drafts(id,owner,revision,updated_at,body) VALUES(?,?,?,?,?)`, id, user.Username, key, stamp, body)
		if err != nil {
			return err
		}
		if count, _ := result.RowsAffected(); count != 1 {
			return Conflict("该草稿已保存，请重新打开")
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return JSON(writer, 200, draftView(id, key, stamp, draft, true))
}
func discardDraft(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, user Identity, ref draftRef) error {
	if err := Permitted(user.Staff()); err != nil {
		return err
	}
	result, err := db.ExecContext(ctx, "DELETE FROM order_drafts WHERE owner=? AND id=? AND revision=?", user.Username, ref.ID, ref.Revision)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return Conflict("草稿已修改或关闭，请重新打开")
	}
	return nil
}
