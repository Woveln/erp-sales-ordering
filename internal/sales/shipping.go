package sales

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"strings"
)

func checkShippingPermission(staff bool, delivery string, selected bool) error {
	if !staff && delivery != "pickup" && selected {
		return Fail(403, "仅员工可选择收货地址，客户订单请留空提交")
	}
	return nil
}

func (input orderInput) checkShippingPermission(user Identity) error {
	return checkShippingPermission(user.Staff(), input.Delivery, input.ShippingSelection.selection() != nil)
}

func shippingProof(actor, id string, customer, revision int64, snapshot Object) Object {
	return Object{"actor": actor, "binding": storeHash([]any{"staff-shipping/v1", actor, id, customer, revision, snapshot["zhibang_customer_id"], snapshot["shipping_address"]})}
}

func freezeShippingPermission(snapshot Object, user Identity, id string, customer, revision int64) error {
	delete(snapshot, "shipping_proof")
	if snapshot["shipping_address"] == nil {
		return nil
	}
	if !user.Staff() || strings.TrimSpace(user.Username) == "" || snapshot["delivery_method"] == "pickup" {
		return Permitted(false)
	}
	snapshot["shipping_proof"] = shippingProof(user.Username, id, customer, revision, snapshot)
	return nil
}

func checkOrderShippingPermission(order Object) error {
	snapshot := Obj(order["snapshot"])
	proof := Obj(snapshot["shipping_proof"])
	if snapshot["shipping_address"] == nil && snapshot["shipping_proof"] == nil {
		return nil
	}
	actor, _ := proof["actor"].(string)
	revision := Int(order["return_revision"])
	if snapshotHasShipping(snapshot) && snapshot["delivery_method"] != "pickup" && strings.TrimSpace(actor) != "" &&
		(revision > 0 || order["source"] == "staff" && order["created_by"] == actor) &&
		storeHash(proof) == storeHash(shippingProof(actor, Str(order["id"]), Int(order["customer_id"]), revision, snapshot)) {
		return nil
	}
	return Fail(403, "无法核实本次员工选址。若合同未发送，请退回重新选址。若可能已发送，请只核对原合同。")
}

type shippingSelectionField struct {
	Present bool
	Value   *shippingSelection
}

func (field shippingSelectionField) IsZero() bool { return !field.Present }

func (field *shippingSelectionField) UnmarshalJSON(data []byte) error {
	field.Present = true
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		field.Value = nil
		return nil
	}
	var value shippingSelection
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	field.Value = &value
	return nil
}

func (field shippingSelectionField) MarshalJSON() ([]byte, error) {
	if field.Value == nil {
		return []byte("null"), nil
	}
	return json.Marshal(field.Value)
}

func (field shippingSelectionField) selection() *shippingSelection {
	if !field.Present {
		return nil
	}
	return field.Value
}

func shippingAddressSnapshot(customerID int64, entry shippingAddressEntry) Object {
	return shippingAddressSnapshotRaw(customerID, strconv.FormatInt(customerID, 10), entry)
}

func shippingAddressSnapshotRaw(customerID int64, rawCustomerID string, entry shippingAddressEntry) Object {
	return Object{
		"customer_id":         customerID,
		"zhibang_customer_id": rawCustomerID,
		"address_id":          entry.AddressID,
		"address_version":     entry.AddressVersion,
		"recipient":           shippingNullableValue(entry.Recipient),
		"mobile":              shippingNullableValue(entry.Mobile),
		"phone":               shippingNullableValue(entry.Phone),
		"address":             shippingNullableValue(entry.Address),
		"postal_code":         shippingNullableValue(entry.PostalCode),
	}
}

func shippingNullableValue(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func (app *App) resolveShippingSelection(ctx context.Context, customerID int64, selection shippingSelection) (Object, error) {
	return app.resolveShippingSelectionRaw(ctx, customerID, strconv.FormatInt(customerID, 10), selection)
}

func (app *App) resolveShippingSelectionRaw(ctx context.Context, customerID int64, rawCustomerID string, selection shippingSelection) (Object, error) {
	if err := selection.validate(); err != nil {
		return nil, err
	}
	if !shippingCanonicalUint(rawCustomerID) {
		return nil, Fail(500, "客户智邦标识无效")
	}
	client := app.shippingClient()
	caps, err := client.capabilities(ctx)
	if err != nil {
		return nil, app.shippingAPIError(err, "暂时无法读取客户收货地址")
	}
	if !caps.ReadEnabled {
		return nil, FailCode(503, "shipping_address_unavailable", "收货地址服务暂不可用或尚未启用")
	}
	_, manual := client.manualCapabilities(ctx, caps)
	if !caps.WriteEnabled && !manual {
		return nil, FailCode(503, "shipping_write_unavailable", "当前仅可查看收货地址，请清除选择后留空提交")
	}
	addresses, err := client.addressesRaw(ctx, rawCustomerID)
	if err != nil {
		return nil, app.shippingAPIError(err, "暂时无法读取客户收货地址")
	}
	matches := []shippingAddressEntry{}
	for _, entry := range addresses {
		if entry.AddressID == selection.AddressID {
			matches = append(matches, entry)
		}
	}
	if len(matches) != 1 || matches[0].AddressVersion != selection.AddressVersion {
		return nil, FailCode(409, "address_changed", "收货地址已变化，请重新确认或清除收货地址")
	}
	entry := matches[0]
	if !shippingFieldsOf(entry).completed() {
		return nil, Fail(422, "所选收货地址内容为空，请到智邦地址簿维护后重选")
	}
	if message := checkTexts(
		textLimit{value: optionalShippingText(entry.Recipient), limit: 100, label: "收件人"},
		textLimit{value: optionalShippingText(entry.Mobile), limit: 50, label: "手机"},
		textLimit{value: optionalShippingText(entry.Phone), limit: 50, label: "电话"},
		textLimit{value: optionalShippingText(entry.Address), limit: 200, label: "收货地址"},
		textLimit{value: optionalShippingText(entry.PostalCode), limit: 50, label: "邮编"},
	); message != "" {
		return nil, Bad("收货地址簿字段过长或包含控制字符，请到智邦地址簿维护后重试")
	}
	frozen := shippingAddressSnapshotRaw(customerID, rawCustomerID, entry)
	if manual {
		frozen["after_add"] = true
	}
	return frozen, nil
}

func optionalShippingText(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func shippingTextOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func shippingRecipientPhone(fields shippingFiveFields) string {
	if fields.Mobile != nil && strings.TrimSpace(*fields.Mobile) != "" {
		return *fields.Mobile
	}
	if fields.Phone != nil {
		return *fields.Phone
	}
	return ""
}

func decodeFrozenShipping(snapshot Object) (shippingSelection, shippingFiveFields, int64, bool, error) {
	raw := snapshot["shipping_address"]
	if raw == nil {
		return shippingSelection{}, shippingFiveFields{}, 0, false, nil
	}
	object := Obj(raw)
	if object == nil {
		return shippingSelection{}, shippingFiveFields{}, 0, true, Fail(500, "订单收货地址数据无法读取")
	}
	for _, key := range []string{"address_id", "address_version", "customer_id", "zhibang_customer_id", "recipient", "mobile", "phone", "address", "postal_code"} {
		if _, present := object[key]; !present {
			return shippingSelection{}, shippingFiveFields{}, 0, true, Fail(500, "订单收货地址数据无法读取")
		}
	}
	addressID, idOK := shippingOpaque(object["address_id"])
	version, versionOK := shippingOpaque(object["address_version"])
	if !idOK || !versionOK {
		return shippingSelection{}, shippingFiveFields{}, 0, true, Fail(500, "订单收货地址数据无法读取")
	}
	customerID := Int(object["customer_id"])
	if !ValidID(customerID) {
		return shippingSelection{}, shippingFiveFields{}, 0, true, Fail(500, "订单收货地址数据无法读取")
	}
	rawCustomer, ok := object["zhibang_customer_id"].(string)
	parsedCustomer, parseOK := strconv.ParseUint(rawCustomer, 10, 64)
	if !ok || !shippingCanonicalUint(rawCustomer) || parseOK != nil || parsedCustomer != uint64(customerID) {
		return shippingSelection{}, shippingFiveFields{}, 0, true, Fail(500, "订单收货地址数据无法读取")
	}
	fields := shippingFiveFields{}
	for key, target := range map[string]**string{
		"recipient": &fields.Recipient, "mobile": &fields.Mobile, "phone": &fields.Phone,
		"address": &fields.Address, "postal_code": &fields.PostalCode,
	} {
		value, ok := shippingNullableText(object[key])
		if !ok {
			return shippingSelection{}, shippingFiveFields{}, 0, true, Fail(500, "订单收货地址数据无法读取")
		}
		*target = value
	}
	return shippingSelection{AddressID: addressID, AddressVersion: version}, fields, customerID, true, nil
}

func shippingFrozenCustomerID(snapshot Object) (string, error) {
	object := Obj(snapshot["shipping_address"])
	if object == nil {
		return "", Fail(500, "订单收货地址数据无法读取")
	}
	customerID := Int(object["customer_id"])
	rawCustomer, ok := object["zhibang_customer_id"].(string)
	parsedCustomer, parseOK := strconv.ParseUint(rawCustomer, 10, 64)
	if !ValidID(customerID) || !ok || !shippingCanonicalUint(rawCustomer) || parseOK != nil || parsedCustomer != uint64(customerID) {
		return "", Fail(500, "订单收货地址数据无法读取")
	}
	return rawCustomer, nil
}

func snapshotZCustomerID(snapshot Object, customerID int64) (string, error) {
	if address := Obj(snapshot["shipping_address"]); address != nil {
		return shippingFrozenCustomerID(snapshot)
	}
	if raw, ok := snapshot["zhibang_customer_id"].(string); ok && raw != "" {
		parsed, parseErr := strconv.ParseUint(raw, 10, 64)
		if !shippingCanonicalUint(raw) || parseErr != nil || parsed != uint64(customerID) {
			return "", Fail(500, "订单客户智邦标识与订单客户不一致")
		}
		return raw, nil
	}
	if !ValidID(customerID) {
		return "", Fail(500, "订单客户智邦标识无效")
	}
	return strconv.FormatInt(customerID, 10), nil
}

func applyFrozenShipping(snapshot Object, frozen Object) error {
	_, fields, _, present, err := decodeFrozenShipping(Object{"shipping_address": frozen})
	if err != nil || !present {
		if err == nil {
			err = Fail(500, "订单收货地址数据无法读取")
		}
		return err
	}
	snapshot["shipping_address"] = frozen
	snapshot["address"] = shippingTextOrEmpty(fields.Address)
	header := Obj(snapshot["header"])
	if header == nil {
		return Fail(500, "订单数据无法读取")
	}
	header["recipient"] = shippingTextOrEmpty(fields.Recipient)
	header["recipient_phone"] = shippingRecipientPhone(fields)
	return nil
}

func shippingReasonOrNil(reason string) any {
	if reason == "" {
		return nil
	}
	return reason
}

func snapshotShippingSelected(snapshot Object) bool {
	if snapshot == nil || Str(snapshot["delivery_method"]) == "pickup" {
		return false
	}
	_, _, _, present, err := decodeFrozenShipping(snapshot)
	return err == nil && present
}
