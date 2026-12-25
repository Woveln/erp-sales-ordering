package sales

type wireType struct {
	name     string
	fields   []wireField
	variants []string
	element  *wireType
	strict   bool
}

type wireField struct {
	name                 string
	kind                 *wireType
	hasDefault, nullable bool
}

func required(name string, kind *wireType) wireField {
	return wireField{name: name, kind: kind}
}
func defaulted(name string, kind *wireType) wireField {
	return wireField{name: name, kind: kind, hasDefault: true}
}
func nullableField(name string, kind *wireType) wireField {
	return wireField{name: name, kind: kind, nullable: true}
}
func defaultNullable(name string, kind *wireType) wireField {
	return wireField{name: name, kind: kind, hasDefault: true, nullable: true}
}
func (field wireField) requiredKey() bool {
	return !field.hasDefault && !field.nullable
}
func structure(name string, strict bool, fields ...wireField) *wireType {
	return &wireType{name: "struct " + name, fields: fields, strict: strict}
}
func sequence(kind *wireType) *wireType  { return &wireType{name: "a sequence", element: kind} }
func variants(names ...string) *wireType { return &wireType{variants: names} }

var (
	wireString         = &wireType{name: "a string"}
	wireInt            = &wireType{name: "i64"}
	wireByte           = &wireType{name: "u8"}
	wireSize           = &wireType{name: "usize"}
	wireBool           = &wireType{name: "a boolean"}
	wireUUID           = &wireType{name: "a formatted UUID string"}
	wireCents          = &wireType{name: "ManualCents"}
	wireAmounts        = &wireType{name: "a map"}
	wirePolicyQuantity = structure("PolicyQuantity", true, required("unit_id", wireInt), required("unit_name", wireString), required("source_factor", wireString), required("target_factor", wireString), required("numerator", wireString), required("denominator", wireString))
	wireDelivery       = variants("delivery", "pickup")
	wireHeader         = structure("ContractHeader", false,
		defaulted("date", wireString), defaulted("department", wireString), defaulted("salesperson", wireString),
		defaulted("business_type", wireString), defaulted("recipient", wireString), defaulted("recipient_phone", wireString),
		defaulted("discount_mode", variants("amount", "rate")), defaulted("discount_value", wireInt),
		defaulted("invoice_plan", variants("immediate", "deferred")), defaultNullable("invoice_type", wireString), defaultNullable("invoice_tax_rate", wireByte))
	wireItem = structure("Item", false,
		defaulted("product_id", wireInt), defaulted("quantity", wireInt), defaulted("name", wireString), defaulted("code", wireString),
		defaulted("unit", wireString), defaultNullable("unit_id", wireInt), defaulted("auxiliary_quantity", wireString),
		defaulted("warehouse", wireString), defaulted("storage_location", wireString), defaulted("outbound_method", wireString),
		defaulted("note", wireString), defaulted("points", wireInt), defaultNullable("business_type", wireString), defaultNullable("freight_unit_cents", wireCents),
		defaultNullable("row_key", wireString), defaulted("legacy_gift", wireBool), defaultNullable("policy", wireString), defaultNullable("source_product_id", wireInt))
	wirePrice = structure("Price", true, required("product_id", wireInt), required("price_cents", wireInt), defaultNullable("row_key", wireString))
	wireGift  = structure("Gift", true, required("product_id", wireInt), required("quantity", wireInt), nullableField("source_product_id", wireInt),
		defaultNullable("business_type", wireString), defaultNullable("unit_id", wireInt), defaultNullable("freight_unit_cents", wireInt),
		defaulted("note", wireString), defaulted("points", wireInt), defaulted("warehouse", wireString), defaulted("storage_location", wireString),
		defaulted("outbound_method", wireString), defaulted("auxiliary_quantity", wireString), defaultNullable("policy", wireString))
	wireTerms             = structure("Terms", true, required("reason", wireString), required("prices", sequence(wirePrice)), required("gifts", sequence(wireGift)), defaulted("gift_details", sequence(structure("GiftDetail", true, required("row_key", wireString), required("warehouse", wireString), required("storage_location", wireString), required("outbound_method", wireString)))))
	wireShippingSelection = structure("ShippingSelection", true, required("address_id", wireString), required("address_version", wireString))
	wireContractUnit      = structure("ContractUnit", false,
		required("unit_name", wireString), required("source_factor", wireString), required("target_factor", wireString),
		required("quantity", wireString), required("price_cents", wireInt), required("amount_cents", wireInt))
	wireLine = structure("Line", false,
		defaultNullable("base_quantity", wireString), defaultNullable("base_unit_name", wireString), defaulted("purchase_main_quantity", wireBool), defaultNullable("contract_unit", wireContractUnit),
		required("product_id", wireInt), required("code", wireString), required("name", wireString), required("unit", wireString),
		defaulted("unit_id", wireInt), required("quantity", wireInt), required("price_cents", wireInt), defaulted("discount_cents", wireInt),
		required("gift", wireBool), defaulted("legacy_gift", wireBool), defaultNullable("discount_policy", wireString), nullableField("policy", wireString),
		nullableField("source_product_id", wireInt), defaultNullable("rule_source", wireString), defaultNullable("catalog_price_cents", wireInt),
		defaultNullable("price_source", wireString), defaultNullable("price_note", wireString), defaultNullable("scheme_title", wireString),
		defaultNullable("effect_from", wireString), defaultNullable("effect_to", wireString), defaultNullable("unit_name", wireString),
		defaultNullable("refreshed_at", wireString), defaultNullable("model", wireString), defaultNullable("stock", wireString), defaultNullable("auxiliary_unit", wireString),
		defaulted("auxiliary_quantity", wireString), defaulted("warehouse", wireString), defaulted("storage_location", wireString),
		defaulted("outbound_method", wireString), defaulted("note", wireString), defaulted("points", wireInt), defaultNullable("business_type", wireString),
		defaultNullable("business_type_verified", wireString), defaulted("freight_cents", wireInt), defaultNullable("freight_unit_cents", wireInt),
		defaulted("freight_source", wireString), defaultNullable("rebate_cents", wireInt), defaultNullable("row_key", wireString), defaultNullable("line_origin", wireString),
		defaultNullable("contract_auxiliary_unit_id", wireInt), defaultNullable("contract_auxiliary_unit", wireString), defaulted("contract_auxiliary_quantity", wireString),
		defaultNullable("policy_quantity", wirePolicyQuantity), defaulted("source_row_keys", sequence(wireString)), defaulted("requires_gift_assignment", wireBool))
	wireLineError = structure("LineError", false, required("index", wireSize), required("product_id", wireInt), required("code", wireString), required("message", wireString))
	wireSnapshot  = structure("Snapshot", false,
		required("customer_name", wireString), required("zhibang_name", wireString), required("address", wireString), defaultNullable("delivery_method", wireDelivery),
		defaultNullable("freight_mode", wireString), defaultNullable("logistics_company", wireString), defaultNullable("manual_terms", wireTerms), defaultNullable("customer_category", wireString),
		required("rebate_bps", wireInt), defaulted("header", wireHeader), defaulted("discount_cents", wireInt), defaultNullable("rebate_cents", wireInt),
		defaulted("rebate_by_type", wireAmounts), defaulted("product_rebate_bps", wireAmounts), defaulted("product_rebate_per_unit_cents", wireAmounts),
		required("total_cents", wireInt), defaulted("freight_cents", wireInt), defaultNullable("contract_remark", wireString), required("lines", sequence(wireLine)), defaulted("line_errors", sequence(wireLineError)))
	wireReference = structure("Reference", false, required("id", wireUUID), required("revision", wireUUID))
	wireDraft     = structure("Draft", true, defaulted("order_number", wireString), defaulted("header", wireHeader), nullableField("customer_id", wireInt),
		required("customer_name", wireString), required("address", wireString), nullableField("delivery_method", wireDelivery), defaultNullable("freight_mode", wireString),
		defaultNullable("logistics_company", wireString), defaultNullable("shipping_selection", wireShippingSelection), required("remark", wireString), required("items", sequence(wireItem)), defaultNullable("manual_terms", wireTerms))
	wireOrder = structure("OrderInput", false, required("request_id", wireUUID), required("customer_id", wireInt), defaultNullable("order_number", wireString),
		defaulted("header", wireHeader), required("items", sequence(wireItem)), defaulted("remark", wireString), defaulted("address", wireString),
		defaultNullable("shipping_selection", wireShippingSelection),
		defaultNullable("delivery_method", wireDelivery), defaultNullable("freight_mode", wireString), defaultNullable("logistics_company", wireString),
		defaultNullable("draft", wireReference), defaultNullable("manual_terms", wireTerms), nullableField("expected", wireSnapshot))
	wireMember = structure("AdminMemberInput", false, required("username", wireString))
	wireURL    = structure("UrlInput", false, required("url", wireString))
)

var bodySchemas = map[string]*wireType{
	"POST /api/quote":                                  wireOrder,
	"POST /api/orders":                                 wireOrder,
	"POST /api/sales-contracts":                        wireOrder,
	"POST /api/orders/{id}/resubmit":                   structure("Resubmission", false, required("return_revision", wireInt), required("input", wireOrder)),
	"POST /api/orders/{id}/actions":                    variants("approve", "return", "cancel"),
	"POST /api/orders/{id}/shipping-address/reconcile": structure("ShippingReconcile", true, required("expected_revision", wireInt)),
	"PUT /api/orders/{id}/shipping-address":            structure("ManualShipping", true, required("address_id", wireString), required("expected_address_version", wireString), required("expected_contract_version", wireString), required("expected_address_revision", wireString), required("replace_existing", wireBool), required("confirmation_id", wireString)),
	"PUT /api/order-drafts/{id}":                       structure("Save", false, nullableField("revision", wireUUID), required("draft", wireDraft)),
	"POST /api/personnel/accounts": structure("CreateAccount", false, required("role", variants("admin", "review_finance", "customer")),
		required("username", wireString), nullableField("customer_id", wireInt), nullableField("customer_name", wireString), nullableField("password", wireString)),
	"POST /api/personnel/accounts/{username}/password": structure("PasswordInput", false, required("password", wireString)),
	"POST /api/admin/members":                          wireMember,
	"DELETE /api/admin/members":                        wireMember,
	"POST /api/admin/zhibang-settings/test":            wireURL,
	"PUT /api/admin/zhibang-settings":                  wireURL,
	"POST /api/auth/login":                             structure("Login", false, required("username", wireString), required("password", wireString)),
}
