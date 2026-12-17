package sales

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
)

type manualShippingInput struct {
	Confirmation    string `json:"confirmation_id"`
	Revision        string `json:"expected_address_revision"`
	Replace         *bool  `json:"replace_existing"`
	AddressID       string `json:"address_id"`
	AddressVersion  string `json:"expected_address_version"`
	ContractVersion string `json:"expected_contract_version"`
}

func (client *shippingClient) manualCapabilities(ctx context.Context, caps shippingCapabilities) (bool, bool) {
	if !caps.ContractRead {
		return false, false
	}
	wire, err := client.shippingEnvelope(ctx, ContractEndpointShippingHealth, http.MethodGet, "/v1/contracts/capabilities", ContractEnvelopeRequest{})
	shipping := Obj(wire.Parsed["shipping"])
	read := err == nil && wire.HTTP == 200 && wire.TransportOutcome == TransportOutcomeOK && shipping["read"] == true
	return read, read && caps.ReadEnabled && shipping["list"] == true && shipping["manual_write"] == true
}

func (service *contractService) manualShipping(writer http.ResponseWriter, req *http.Request, user Identity) error {
	writer.Header().Set("Cache-Control", "no-store")
	app, ctx := service.app, req.Context()
	if !user.Staff() || app.Public(user)["can_submit_contract"] != true {
		return Permitted(false)
	}
	id := req.PathValue("id")
	var input *manualShippingInput
	if req.Method == http.MethodPut {
		input = &manualShippingInput{}
		if err := Body(req, input); err != nil {
			return err
		}
		if input.AddressID == "" || input.AddressVersion == "" || input.ContractVersion == "" || input.Confirmation == "" || input.Revision == "" || input.Replace == nil {
			return Bad("请重新读取并选择收货地址")
		}
	}
	view := Object{}
	if err := service.updateAttachedShipping(ctx, user, id, input, false, view); err != nil {
		return err
	}
	return JSON(writer, 200, view)
}

func (service *contractService) updateAttachedShipping(ctx context.Context, user Identity, id string, input *manualShippingInput, automatic bool, view Object) error {
	app := service.app
	order, err := ReadOrder(ctx, app.DB, id, user)
	if err != nil {
		return err
	}
	if !user.Finance() && order["created_by"] != user.Username {
		return Permitted(false)
	}
	snapshot := Obj(order["snapshot"])
	ord := Str(order["zhibang_id"])
	claim, _ := order["contract_claim"].(*contractClaim)
	if order["state"] != "approved" || snapshot["delivery_method"] != "delivery" || !shippingCanonicalUint(ord) || strings.TrimSpace(Str(order["zhibang_number"])) == "" || openContractClaim(claim, true) {
		return Conflict("请先确认送货订单已关联智邦合同")
	}
	customerID := Int(order["customer_id"])
	customer, err := snapshotZCustomerID(snapshot, customerID)
	if err != nil || customer != strconv.FormatInt(customerID, 10) {
		return Conflict("合同客户不一致")
	}
	if claim == nil || claim.ProtocolVersion != claimProtocolV2 || claim.Instance != service.claimInstance() {
		return Conflict("无法核实合同绑定")
	}
	if _, err := app.verifiedAttachedOrder(ctx, user, id, nil); err != nil {
		return err
	}
	writing := input != nil || automatic
	client := app.shippingClient()
	caps, err := client.capabilities(ctx)
	if err != nil || !caps.ContractRead {
		return Fail(503, "暂时无法读取合同收货地址")
	}
	read, manual := client.manualCapabilities(ctx, caps)
	if !read {
		return Fail(503, "合同收货地址读取未启用")
	}
	current, err := client.contractShippingRaw(ctx, ord, customer)
	if err != nil {
		return app.shippingAPIError(err, "无法核对合同收货地址")
	}
	digest := func(fields shippingFiveFields) string { return storeHash([]any{ord, customer, fields.object()}) }
	var pendingID, pendingDigest string
	err = app.DB.QueryRowContext(ctx, `SELECT confirmation_id,target_digest FROM manual_shipping_attempts WHERE order_id=? AND state='pending'`, id).Scan(&pendingID, &pendingDigest)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	writable := manual && current.ContractVersion != "" && current.AddressRevision != "" && pendingID == ""
	view["current"], view["contract_version"], view["writable"], view["address_revision"], view["has_existing"] = current.Fields.object(), current.ContractVersion, writable, current.AddressRevision, current.Fields.completed()
	if pendingID != "" && !writing {
		view["pending"] = true
		if digest(current.Fields) == pendingDigest {
			if _, err = app.DB.ExecContext(ctx, `UPDATE manual_shipping_attempts SET state='verified',verified_digest=target_digest,conflicted=0 WHERE confirmation_id=? AND state='pending'`, pendingID); err != nil {
				return err
			}
			view["pending"], view["verified"] = false, true
		}
	}
	if !writing && pendingID == "" {
		if _, err := app.DB.ExecContext(ctx, `UPDATE manual_shipping_attempts SET conflicted=1 WHERE order_id=? AND state!='pending' AND verified_digest<>?`, id, digest(current.Fields)); err != nil {
			return err
		}
	}
	if !writable {
		if writing {
			return Conflict("当前合同收货地址仅可查看")
		}
		return nil
	}
	changed := func(message string) error {
		if automatic {
			_, err = app.DB.ExecContext(ctx, `INSERT INTO manual_shipping_attempts(confirmation_id,order_id,operator,target_digest,state,conflicted) VALUES(?,?,?,?,'conflict',1) ON CONFLICT(order_id) DO NOTHING`, UUID(), id, user.Username, digest(current.Fields))
		} else {
			_, err = app.DB.ExecContext(ctx, `UPDATE manual_shipping_attempts SET state='conflict',conflicted=1 WHERE order_id=? AND confirmation_id=? AND operator=? AND state='ready'`, id, input.Confirmation, user.Username)
		}
		if err != nil {
			return err
		}
		return Conflict(message)
	}
	var frozen shippingFiveFields
	if automatic {
		selection, fields, localID, present, err := decodeFrozenShipping(Object{"shipping_address": snapshot["after_add_shipping"]})
		if err != nil || !present || localID != customerID || current.Fields.completed() && !shippingFiveEqual(current.Fields, fields) {
			return changed("合同已有收货信息或选址已失效，请核对")
		}
		frozen = fields
		existing := current.Fields.completed()
		input = &manualShippingInput{Confirmation: UUID(), Revision: current.AddressRevision, Replace: &existing, ContractVersion: current.ContractVersion, AddressID: selection.AddressID, AddressVersion: selection.AddressVersion}
	}
	if writing && (input.ContractVersion != current.ContractVersion || input.Revision != current.AddressRevision || *input.Replace != current.Fields.completed()) {
		return changed("合同已变化，请重新读取")
	}
	entries, err := client.addressesRaw(ctx, customer)
	if err != nil {
		return app.shippingAPIError(err, "无法读取客户地址")
	}
	binding := storeHash([]any{ord, customer, current.ContractVersion, current.AddressRevision, current.Fields.object()})
	if !writing {
		confirmation := UUID()
		result, err := app.DB.ExecContext(ctx, `INSERT INTO manual_shipping_attempts(confirmation_id,order_id,operator,target_digest,state) VALUES(?,?,?,?,'ready') ON CONFLICT(order_id) DO UPDATE SET confirmation_id=excluded.confirmation_id,operator=excluded.operator,target_digest=excluded.target_digest,state='ready',created_at=CURRENT_TIMESTAMP WHERE state!='pending'`, confirmation, id, user.Username, binding)
		if err != nil {
			return err
		}
		if count, _ := result.RowsAffected(); count != 1 {
			return Conflict("收货地址正在核对，请重新读取")
		}
		view["confirmation_id"] = confirmation
		view["addresses"] = entries
		return nil
	}
	var target shippingFiveFields
	for _, entry := range entries {
		if entry.AddressID == input.AddressID && entry.AddressVersion == input.AddressVersion {
			target = shippingFieldsOf(entry)
			break
		}
	}
	if !target.completed() || automatic && !shippingFiveEqual(target, frozen) {
		return changed("客户地址已变化，请重新读取")
	}
	selection := shippingWriteBody(customer, current.ContractVersion, shippingSelection{input.AddressID, input.AddressVersion})
	body := Object{"selection": selection, "expected_address_revision": current.AddressRevision, "replace_existing": *input.Replace}
	raw, err := marshalContractRequestOnce(ContractEndpointShippingWrite, ContractEnvelopeRequest{Body: body})
	if err != nil {
		return err
	}
	var result sql.Result
	if automatic {
		result, err = app.DB.ExecContext(ctx, `INSERT INTO manual_shipping_attempts(confirmation_id,order_id,operator,target_digest,state) VALUES(?,?,?,?,'pending') ON CONFLICT(order_id) DO NOTHING`, input.Confirmation, id, user.Username, digest(target))
	} else {
		result, err = app.DB.ExecContext(ctx, `UPDATE manual_shipping_attempts SET state='pending',target_digest=? WHERE order_id=? AND confirmation_id=? AND operator=? AND target_digest=? AND state='ready'`, digest(target), id, input.Confirmation, user.Username, binding)
	}
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return Conflict("本次确认已失效，请重新读取")
	}
	finish := func(state string) error {
		_, err := app.DB.ExecContext(ctx, `UPDATE manual_shipping_attempts SET state=?,verified_digest=CASE WHEN ?='verified' THEN target_digest END,conflicted=? WHERE confirmation_id=? AND state='pending'`, state, state, state == "conflict", input.Confirmation)
		return err
	}
	if !shippingFiveEqual(current.Fields, target) {
		writeWire, sendErr := client.shippingEnvelope(ctx, ContractEndpointShippingWrite, http.MethodPut, "/v1/contracts/"+ord+"/shipping-address/manual", ContractEnvelopeRequest{RawBody: raw})
		_, writeErr := interpretShippingWrite(writeWire, sendErr, ord, customer)
		after, readErr := client.contractShippingRaw(ctx, ord, customer)
		var failure *shippingBridgeError
		if errors.As(writeErr, &failure) && failure.Kind == "conflict" {
			if err := finish("conflict"); err != nil {
				return err
			}
			return Conflict("合同或地址已变化，请重新读取")
		}
		if readErr != nil || after.Null || !shippingFiveEqual(after.Fields, target) {
			return FailCode(502, "shipping_unverified", "未能确认修改结果，请只读取现址，不要重复提交")
		}
		view["current"] = after.Fields.object()
	}
	if err := finish("verified"); err != nil {
		return err
	}
	view["verified"], view["writable"] = true, false
	return nil
}
