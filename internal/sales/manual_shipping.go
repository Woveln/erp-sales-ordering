package sales

import (
	"context"
	"fmt"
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
	old, err := app.manualAttempt(ctx, id)
	if err != nil {
		return err
	}
	if writing && (old.state == "pending" || old.requestID != "" || automatic && old.state != "" || input != nil && (old.state != "ready" || old.confirmation != input.Confirmation || old.operator != user.Username)) {
		return staleObservation()
	}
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
	writable := manual && current.ContractVersion != "" && current.AddressRevision != "" && old.state != "pending"
	binding := storeHash([]any{ord, customer, current.ContractVersion, current.AddressRevision, current.Fields.object()})
	next := old
	if !writing {
		var entries []shippingAddressEntry
		if old.state == "pending" {
			lock := manualWriter(id)
			lock.Lock()
			defer lock.Unlock()
			if old.requestID != "" {
				if receipt, ledgerErr := client.shippingSubmission(ctx, ord, old.requestID); ledgerErr == nil {
					_ = receipt
					next = old.confirmed()
				}
			}
			if old.state == "pending" && !current.Null && current.Fields.completed() && digest(current.Fields) == old.target {
				next = old.confirmed()
			}
		} else {
			if old.state == "conflict" && !current.Null && current.Fields.completed() && digest(current.Fields) == old.target {
				next = old.confirmed()
				next.drift = false
				next.conflict = false
			}
			if next.state == "conflict" && !current.Null && digest(current.Fields) == old.target {
				next = old.confirmed()
			}
			next.drift = old.verified.Valid && old.verified.String != digest(current.Fields)
			if next.drift {
				next.state, next.conflict = "conflict", true
			}
			if writable && old.state != "conflict" {
				entries, err = client.addressesRaw(ctx, customer)
				if err == nil {
					next.state, next.operator, next.confirmation, next.target = "ready", user.Username, UUID(), binding
				}
			}
			if old.state == "ready" && next.confirmation == old.confirmation {
				next.confirmation = UUID()
			}
		}
		if saveErr := app.advanceManual(ctx, id, old, next); saveErr != nil {
			return saveErr
		}
		if err != nil {
			return app.shippingAPIError(err, "无法读取客户地址")
		}
		view["current"], view["contract_version"], view["writable"], view["address_revision"], view["has_existing"] = current.Fields.object(), current.ContractVersion, writable, current.AddressRevision, current.Fields.completed()
		if old.state == "pending" {
			view["pending"], view["verified"] = next.state == "pending", next.state == "verified"
		}
		if writable {
			view["confirmation_id"], view["addresses"] = next.confirmation, entries
		}
		return nil
	}
	if !writable || !caps.ModifyEnabled {
		return Conflict("当前合同收货地址仅可查看")
	}
	if automatic {
		next.confirmation, next.operator, next.target = UUID(), user.Username, digest(current.Fields)
	}
	changed := func(message string) error {
		next.state, next.conflict = "conflict", true
		if err := app.advanceManual(ctx, id, old, next); err != nil {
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
		input = &manualShippingInput{Confirmation: next.confirmation, Revision: current.AddressRevision, Replace: &existing, ContractVersion: current.ContractVersion, AddressID: selection.AddressID, AddressVersion: selection.AddressVersion}
	}
	if !automatic && old.target != binding || input.ContractVersion != current.ContractVersion || input.Revision != current.AddressRevision || *input.Replace != current.Fields.completed() {
		return changed("合同已变化，请重新读取")
	}
	entries, err := client.addressesRaw(ctx, customer)
	if err != nil {
		return app.shippingAPIError(err, "无法读取客户地址")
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
	requestID := UUID()
	body := shippingSubmissionBody(requestID, customer, current.ContractVersion, current.AddressRevision, *input.Replace, shippingSelection{input.AddressID, input.AddressVersion})
	raw, err := marshalContractRequestOnce(ContractEndpointShippingWrite, ContractEnvelopeRequest{Body: body})
	if err != nil {
		return err
	}
	lock := manualWriter(id)
	lock.Lock()
	defer lock.Unlock()
	next.state, next.target, next.rev, next.requestID = "pending", digest(target), old.rev+1, requestID
	if err := app.advanceManual(ctx, id, old, next); err != nil {
		return err
	}
	if !shippingFiveEqual(current.Fields, target) {
		writeWire, sendErr := client.shippingEnvelope(ctx, ContractEndpointShippingWrite, http.MethodPost, "/v1/contracts/"+ord+"/shipping-address-submissions", ContractEnvelopeRequest{RawBody: raw})
		var writeErr error
		if sendErr != nil || writeWire.HTTP != http.StatusOK || writeWire.Parsed == nil {
			writeErr = &shippingBridgeError{Kind: "attempted", Code: "upstream_uncertain", HTTPStatus: writeWire.HTTP}
		} else {
			receipt := writeWire.Parsed
			if receipt["schema"] != "contract-address-modify/v1" || fmt.Sprint(receipt["ord"]) != ord || receipt["request_id"] != requestID || receipt["customer_id"] == nil || fmt.Sprint(receipt["customer_id"]) != customer || receipt["state"] != "confirmed" || receipt["ok"] != true || receipt["attempted"] != true || receipt["replayed"] != false || receipt["evidence"] != "upstream_save_receipt" || receipt["shipping_address"] != nil {
				writeErr = &shippingBridgeError{Kind: "attempted", Code: "upstream_uncertain", HTTPStatus: writeWire.HTTP}
			}
		}
		if writeErr != nil && writeWire.HTTP == http.StatusConflict {
			failed := next
			failed.state, failed.conflict = "conflict", true
			if err := app.advanceManual(ctx, id, next, failed); err != nil {
				return err
			}
			return Conflict("合同或地址已变化，请重新读取")
		}
		if writeErr != nil {
			if _, receiptErr := client.shippingSubmission(ctx, ord, requestID); receiptErr != nil {
				if writeWire.HTTP == http.StatusConflict {
					return Conflict("合同或地址已变化，请重新读取")
				}
				return FailCode(502, "shipping_unverified", "收货地址提交结果待核，请只读取提交记录，不要重复提交")
			}
			writeErr = nil
			after, readErr := client.contractShippingRaw(ctx, ord, customer)
			if readErr != nil || after.Null || !shippingFiveEqual(after.Fields, target) {
				if readErr == nil && !after.Null {
					current = after
				}
				return FailCode(502, "shipping_unverified", "未能确认修改结果，请只读取现址，不要重复提交")
			}
			current = after
		} else {
			receipt := writeWire.Parsed
			current = contractShippingRead{Ord: ord, CustomerID: customer, ContractVersion: Str(receipt["contract_version"]), AddressRevision: Str(receipt["address_revision"])}
			if current.ContractVersion == "" || current.AddressRevision == "" {
				return FailCode(502, "shipping_unverified", "提交回执缺少版本信息，请只读取提交记录，不要重复提交")
			}
		}
		if writeWire.HTTP == http.StatusOK && writeErr != nil {
			return FailCode(502, "shipping_unverified", "收货地址提交结果待核，请只读取提交记录，不要重复提交")
		}
		if writeErr == nil {
			current.Fields = target
		}
	}
	if err := app.advanceManual(ctx, id, next, next.confirmed()); err != nil {
		return err
	}
	view["current"], view["has_existing"] = current.Fields.object(), current.Fields.completed()
	view["verified"], view["writable"] = true, false
	return nil
}
