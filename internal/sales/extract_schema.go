package sales

type wireType struct {
	name     string
	fields   []wireField
	variants []string
	element  *wireType
	strict   bool
}

type wireField struct {
	name               string
	kind               *wireType
	optional, nullable bool
}

func required(name string, kind *wireType) wireField {
	return wireField{name: name, kind: kind}
}
func defaulted(name string, kind *wireType) wireField {
	return wireField{name: name, kind: kind, optional: true}
}
func nullableField(name string, kind *wireType) wireField {
	return wireField{name: name, kind: kind, optional: true, nullable: true}
}
func structure(name string, strict bool, fields ...wireField) *wireType {
	return &wireType{name: "struct " + name, fields: fields, strict: strict}
}
func sequence(kind *wireType) *wireType  { return &wireType{name: "a sequence", element: kind} }
func variants(names ...string) *wireType { return &wireType{variants: names} }

var (
	wireString   = &wireType{name: "a string"}
	wireInt      = &wireType{name: "i64"}
	wireByte     = &wireType{name: "u8"}
	wireSize     = &wireType{name: "usize"}
	wireBool     = &wireType{name: "a boolean"}
	wireUUID     = &wireType{name: "a formatted UUID string"}
	wireCents    = &wireType{name: "ManualCents"}
	wireAmounts  = &wireType{name: "a map"}
	wireDelivery = variants("delivery", "pickup")
	wireHeader   = structure("ContractHeader", false,
		defaulted("date", wireString), defaulted("department", wireString), defaulted("salesperson", wireString),
		defaulted("business_type", wireString), defaulted("recipient", wireString), defaulted("recipient_phone", wireString),
		defaulted("discount_mode", variants("amount", "rate")), defaulted("discount_value", wireInt),
		defaulted("invoice_plan", variants("immediate", "deferred")), nullableField("invoice_type", wireString), nullableField("invoice_tax_rate", wireByte))
	wireItem = structure("Item", false,
		defaulted("product_id", wireInt), defaulted("quantity", wireInt), defaulted("name", wireString), defaulted("code", wireString),
		defaulted("unit", wireString), nullableField("unit_id", wireInt), defaulted("auxiliary_quantity", wireString),
		defaulted("warehouse", wireString), defaulted("storage_location", wireString), defaulted("outbound_method", wireString),
		defaulted("note", wireString), defaulted("points", wireInt), nullableField("business_type", wireString), nullableField("freight_unit_cents", wireCents),
		nullableField("row_key", wireString), defaulted("legacy_gift", wireBool), nullableField("policy", wireString), nullableField("source_product_id", wireInt))
	wirePrice = structure("Price", true, required("product_id", wireInt), required("price_cents", wireInt), nullableField("row_key", wireString))
	wireGift  = structure("Gift", true, required("product_id", wireInt), required("quantity", wireInt), nullableField("source_product_id", wireInt),
		nullableField("business_type", wireString), nullableField("unit_id", wireInt), nullableField("freight_unit_cents", wireInt),
		defaulted("note", wireString), defaulted("points", wireInt), defaulted("warehouse", wireString), defaulted("storage_location", wireString),
		defaulted("outbound_method", wireString), defaulted("auxiliary_quantity", wireString), nullableField("policy", wireString))
	wireTerms = structure("Terms", true, required("reason", wireString), required("prices", sequence(wirePrice)), required("gifts", sequence(wireGift)))
	wireLine  = structure("Line", false,
		nullableField("base_quantity", wireString), nullableField("base_unit_name", wireString), defaulted("purchase_main_quantity", wireBool),
		required("product_id", wireInt), required("code", wireString), required("name", wireString), required("unit", wireString),
		defaulted("unit_id", wireInt), required("quantity", wireInt), required("price_cents", wireInt), defaulted("discount_cents", wireInt),
		required("gift", wireBool), defaulted("legacy_gift", wireBool), nullableField("discount_policy", wireString), nullableField("policy", wireString),
		nullableField("source_product_id", wireInt), nullableField("rule_source", wireString), nullableField("catalog_price_cents", wireInt),
		nullableField("price_source", wireString), nullableField("price_note", wireString), nullableField("scheme_title", wireString),
		nullableField("effect_from", wireString), nullableField("effect_to", wireString), nullableField("unit_name", wireString),
		nullableField("refreshed_at", wireString), nullableField("model", wireString), nullableField("stock", wireString), nullableField("auxiliary_unit", wireString),
		defaulted("auxiliary_quantity", wireString), defaulted("warehouse", wireString), defaulted("storage_location", wireString),
		defaulted("outbound_method", wireString), defaulted("note", wireString), defaulted("points", wireInt), nullableField("business_type", wireString),
		nullableField("business_type_verified", wireString), defaulted("freight_cents", wireInt), nullableField("freight_unit_cents", wireInt),
		defaulted("freight_source", wireString), nullableField("rebate_cents", wireInt), nullableField("row_key", wireString), nullableField("line_origin", wireString))
	wireLineError = structure("LineError", false, required("index", wireSize), required("product_id", wireInt), required("code", wireString), required("message", wireString))
	wireSnapshot  = structure("Snapshot", false,
		required("customer_name", wireString), required("zhibang_name", wireString), required("address", wireString), nullableField("delivery_method", wireDelivery),
		nullableField("freight_mode", wireString), nullableField("logistics_company", wireString), nullableField("manual_terms", wireTerms), nullableField("customer_category", wireString),
		required("rebate_bps", wireInt), defaulted("header", wireHeader), defaulted("discount_cents", wireInt), nullableField("rebate_cents", wireInt),
		defaulted("rebate_by_type", wireAmounts), defaulted("product_rebate_bps", wireAmounts), defaulted("product_rebate_per_unit_cents", wireAmounts),
		required("total_cents", wireInt), defaulted("freight_cents", wireInt), nullableField("contract_remark", wireString), required("lines", sequence(wireLine)), defaulted("line_errors", sequence(wireLineError)))
	wireReference = structure("Reference", false, required("id", wireUUID), required("revision", wireUUID))
	wireDraft     = structure("Draft", true, defaulted("order_number", wireString), defaulted("header", wireHeader), nullableField("customer_id", wireInt),
		required("customer_name", wireString), required("address", wireString), nullableField("delivery_method", wireDelivery), nullableField("freight_mode", wireString),
		nullableField("logistics_company", wireString), required("remark", wireString), required("items", sequence(wireItem)), nullableField("manual_terms", wireTerms))
	wireOrder = structure("OrderInput", false, required("request_id", wireUUID), required("customer_id", wireInt), nullableField("order_number", wireString),
		defaulted("header", wireHeader), required("items", sequence(wireItem)), defaulted("remark", wireString), defaulted("address", wireString),
		nullableField("delivery_method", wireDelivery), nullableField("freight_mode", wireString), nullableField("logistics_company", wireString),
		nullableField("draft", wireReference), nullableField("manual_terms", wireTerms), nullableField("expected", wireSnapshot))
	wireMember = structure("AdminMemberInput", false, required("username", wireString))
	wireURL    = structure("UrlInput", false, required("url", wireString))
)

var bodySchemas = map[string]*wireType{
	"POST /api/quote":                wireOrder,
	"POST /api/orders":               wireOrder,
	"POST /api/sales-contracts":      wireOrder,
	"POST /api/orders/{id}/resubmit": structure("Resubmission", false, required("return_revision", wireInt), required("input", wireOrder)),
	"POST /api/orders/{id}/actions":  variants("approve", "return", "cancel"),
	"PUT /api/order-drafts/{id}":     structure("Save", false, nullableField("revision", wireUUID), required("draft", wireDraft)),
	"POST /api/personnel/accounts": structure("CreateAccount", false, required("role", variants("admin", "review_finance", "customer")),
		required("username", wireString), nullableField("customer_id", wireInt), nullableField("customer_name", wireString), nullableField("password", wireString)),
	"POST /api/personnel/accounts/{username}/password": structure("PasswordInput", false, required("password", wireString)),
	"POST /api/admin/members":                          wireMember,
	"DELETE /api/admin/members":                        wireMember,
	"POST /api/admin/zhibang-settings/test":            wireURL,
	"PUT /api/admin/zhibang-settings":                  wireURL,
	"POST /api/auth/login":                             structure("Login", false, required("username", wireString), required("password", wireString)),
}
