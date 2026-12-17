package sales

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
)

type manualShippingInput struct {
	AddressID       string `json:"address_id"`
	AddressVersion  string `json:"expected_address_version"`
	ContractVersion string `json:"expected_contract_version"`
}

func (service *contractService) manualShipping(writer http.ResponseWriter, req *http.Request, user Identity) error {
	writer.Header().Set("Cache-Control", "no-store")
	app, ctx := service.app, req.Context()
	if !user.Staff() || app.Public(user)["can_submit_contract"] != true {
		return Permitted(false)
	}
	order, err := ReadOrder(ctx, app.DB, req.PathValue("id"), user)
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
	var input manualShippingInput
	writing := req.Method == http.MethodPut
	if writing {
		if err := Body(req, &input); err != nil {
			return err
		}
		if input.AddressID == "" || input.AddressVersion == "" || input.ContractVersion == "" {
			return Bad("请重新读取并选择收货地址")
		}
	}
	client := app.shippingClient()
	caps, err := client.capabilities(ctx)
	if err != nil || !caps.ContractRead {
		return Fail(503, "暂时无法读取合同收货地址")
	}
	wire, err := client.shippingEnvelope(ctx, ContractEndpointShippingHealth, http.MethodGet, "/v1/contracts/capabilities", ContractEnvelopeRequest{})
	shipping := Obj(wire.Parsed["shipping"])
	if err != nil || wire.HTTP != 200 || wire.TransportOutcome != TransportOutcomeOK || shipping["read"] != true {
		return Fail(503, "合同收货地址读取未启用")
	}
	current, err := client.contractShippingRaw(ctx, ord, customer)
	if err != nil {
		return app.shippingAPIError(err, "无法核对合同收货地址")
	}
	writable := caps.ReadEnabled && shipping["list"] == true && caps.WriteEnabled && current.ContractVersion != ""
	view := Object{"current": current.Fields.object(), "contract_version": current.ContractVersion, "writable": writable}
	if !writable {
		if writing {
			return Conflict("当前合同收货地址仅可查看")
		}
		return JSON(writer, 200, view)
	}
	if writing && input.ContractVersion != current.ContractVersion {
		return Conflict("合同已变化，请重新读取")
	}
	entries, err := client.addressesRaw(ctx, customer)
	if err != nil {
		return app.shippingAPIError(err, "无法读取客户地址")
	}
	if !writing {
		view["addresses"] = entries
		return JSON(writer, 200, view)
	}
	var target shippingFiveFields
	for _, entry := range entries {
		if entry.AddressID == input.AddressID && entry.AddressVersion == input.AddressVersion {
			target = shippingFiveFields{entry.Recipient, entry.Mobile, entry.Phone, entry.Address, entry.PostalCode}
			break
		}
	}
	if !target.completed() {
		return Conflict("客户地址已变化，请重新读取")
	}
	if !shippingFiveEqual(current.Fields, target) {
		_, writeErr := client.setContractShipping(ctx, ord, customer, current.ContractVersion, shippingSelection{input.AddressID, input.AddressVersion}, nil)
		after, readErr := client.contractShippingRaw(ctx, ord, customer)
		var failure *shippingBridgeError
		if errors.As(writeErr, &failure) && failure.Kind == "conflict" {
			return Conflict("合同或地址已变化，请重新读取")
		}
		if readErr != nil || after.Null || !shippingFiveEqual(after.Fields, target) {
			return FailCode(502, "shipping_unverified", "未能确认修改结果，请只读取现址，不要重复提交")
		}
		view["current"] = after.Fields.object()
	}
	return JSON(writer, 200, Object{"current": view["current"], "verified": true})
}
