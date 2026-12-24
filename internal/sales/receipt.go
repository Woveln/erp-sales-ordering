package sales

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
)

var snapshotFields = strings.Fields(`customer_name zhibang_name address shipping_address delivery_method freight_mode logistics_company manual_terms customer_category rebate_bps header discount_cents rebate_cents rebate_by_type product_rebate_bps product_rebate_per_unit_cents total_cents freight_cents contract_remark lines line_errors`)
var lineFields = strings.Fields(`base_quantity base_unit_name purchase_main_quantity contract_unit contract_auxiliary_unit_id contract_auxiliary_unit contract_auxiliary_quantity policy_quantity source_row_keys requires_gift_assignment product_id code name unit unit_id quantity price_cents discount_cents gift legacy_gift discount_policy policy source_product_id rule_source catalog_price_cents price_source price_note scheme_title effect_from effect_to unit_name refreshed_at model stock auxiliary_unit auxiliary_quantity warehouse storage_location outbound_method note points business_type business_type_verified freight_cents freight_unit_cents freight_source rebate_cents row_key line_origin`)

func orderedJSON(obj Object, fields []string) json.RawMessage {
	var text strings.Builder
	text.WriteByte('{')
	for _, field := range fields {
		value, ok := obj[field]
		if !ok {
			continue
		}
		if text.Len() > 1 {
			text.WriteByte(',')
		}
		text.WriteString(jsonText(field))
		text.WriteByte(':')
		text.WriteString(jsonText(value))
	}
	text.WriteByte('}')
	return json.RawMessage(text.String())
}

func receiptSnapshot(snapshot Object) json.RawMessage {
	if snapshot == nil {
		return nil
	}
	ordered := maps.Clone(snapshot)
	var header orderHeader
	if Decode([]byte(jsonText(ordered["header"])), &header) == nil {
		header.defaults()
		ordered["header"] = header
	}
	if ordered["manual_terms"] != nil {
		var terms manualTerms
		if Decode([]byte(jsonText(ordered["manual_terms"])), &terms) == nil {
			ordered["manual_terms"] = terms
		}
	}
	for _, key := range []string{"rebate_by_type", "product_rebate_bps", "product_rebate_per_unit_cents"} {
		if amounts := Obj(ordered[key]); len(amounts) > 0 {
			keys := slices.SortedFunc(maps.Keys(amounts), func(left, right string) int {
				first, _ := strconv.ParseInt(left, 10, 64)
				second, _ := strconv.ParseInt(right, 10, 64)
				return int(first - second)
			})
			ordered[key] = orderedJSON(amounts, keys)
		}
	}
	lines := []json.RawMessage{}
	for _, line := range Objects(ordered["lines"]) {
		lines = append(lines, orderedJSON(line, lineFields))
	}
	ordered["lines"] = lines
	return orderedJSON(ordered, snapshotFields)
}

var receiptEscapes = strings.NewReplacer(`\\`, `\\`, `\u2028`, "\u2028", `\u2029`, "\u2029")

func (input orderInput) receipt() json.RawMessage {
	type fields orderInput
	return json.RawMessage(receiptEscapes.Replace(jsonText(struct {
		fields
		Expected json.RawMessage `json:"expected"`
	}{fields(input), receiptSnapshot(input.Expected)})))
}

func (edit resubmission) receipt() string {
	return receiptEscapes.Replace(jsonText(struct {
		Revision int64           `json:"return_revision"`
		Input    json.RawMessage `json:"input"`
	}{edit.Revision, edit.Input.receipt()}))
}
