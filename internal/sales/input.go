package sales

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type orderHeader struct {
	Date           string  `json:"date"`
	Department     string  `json:"department"`
	Salesperson    string  `json:"salesperson"`
	BusinessType   string  `json:"business_type"`
	Recipient      string  `json:"recipient"`
	RecipientPhone string  `json:"recipient_phone"`
	DiscountMode   string  `json:"discount_mode"`
	DiscountValue  int64   `json:"discount_value"`
	InvoicePlan    string  `json:"invoice_plan"`
	InvoiceType    *string `json:"invoice_type"`
	InvoiceTaxRate *uint8  `json:"invoice_tax_rate"`
}

func (header *orderHeader) defaults() {
	if header.DiscountMode == "" {
		header.DiscountMode = "amount"
	}
	if header.InvoicePlan == "" {
		header.InvoicePlan = "immediate"
	}
}

type orderItem struct {
	ProductID    int64   `json:"product_id"`
	Quantity     int64   `json:"quantity"`
	Name         string  `json:"name,omitempty"`
	Code         string  `json:"code,omitempty"`
	Unit         string  `json:"unit,omitempty"`
	UnitID       *int64  `json:"unit_id,omitempty"`
	Auxiliary    string  `json:"auxiliary_quantity"`
	Warehouse    string  `json:"warehouse"`
	Storage      string  `json:"storage_location"`
	Outbound     string  `json:"outbound_method"`
	Note         string  `json:"note"`
	Points       int64   `json:"points"`
	BusinessType *string `json:"business_type,omitempty"`
	Freight      any     `json:"freight_unit_cents,omitempty"`
	FreightTotal any     `json:"freight_total_cents,omitempty"`
	RowKey       *string `json:"row_key,omitempty"`
	Legacy       bool    `json:"legacy_gift,omitempty"`
	Policy       *string `json:"policy,omitempty"`
	SourceID     *int64  `json:"source_product_id,omitempty"`
}
type manualPrice struct {
	ProductID int64   `json:"product_id"`
	Cents     int64   `json:"price_cents"`
	RowKey    *string `json:"row_key,omitempty"`
}
type manualGift struct {
	ProductID    int64   `json:"product_id"`
	Quantity     int64   `json:"quantity"`
	SourceID     *int64  `json:"source_product_id"`
	BusinessType *string `json:"business_type,omitempty"`
	UnitID       *int64  `json:"unit_id,omitempty"`
	Freight      *int64  `json:"freight_unit_cents,omitempty"`
	Note         string  `json:"note,omitempty"`
	Points       int64   `json:"points,omitempty"`
	Warehouse    string  `json:"warehouse,omitempty"`
	Storage      string  `json:"storage_location,omitempty"`
	Outbound     string  `json:"outbound_method,omitempty"`
	Auxiliary    string  `json:"auxiliary_quantity,omitempty"`
	Policy       *string `json:"policy,omitempty"`
}
type manualTerms struct {
	Reason      string             `json:"reason"`
	Prices      []manualPrice      `json:"prices"`
	Gifts       []manualGift       `json:"gifts"`
	GiftDetails []manualGiftDetail `json:"gift_details,omitempty"`
}

type manualGiftDetail struct {
	RowKey    string `json:"row_key"`
	Warehouse string `json:"warehouse"`
	Storage   string `json:"storage_location"`
	Outbound  string `json:"outbound_method"`
}

func (terms *manualTerms) UnmarshalJSON(data []byte) error {
	type fields manualTerms
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode((*fields)(terms)); err != nil {
		return err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	for _, key := range []string{"reason", "prices", "gifts"} {
		if raw[key] == nil || string(raw[key]) == "null" {
			return &missingJSONField{"manual_terms", key}
		}
	}
	return nil
}

type draftRef struct {
	ID       string `json:"id"`
	Revision string `json:"revision"`
}
type orderInput struct {
	RequestID         string                 `json:"request_id"`
	CustomerID        int64                  `json:"customer_id"`
	Number            *string                `json:"order_number"`
	Header            orderHeader            `json:"header"`
	Items             []orderItem            `json:"items"`
	Remark            string                 `json:"remark"`
	Address           string                 `json:"address"`
	ShippingSelection shippingSelectionField `json:"shipping_selection,omitzero"`
	Delivery          string                 `json:"delivery_method,omitempty"`
	FreightMode       *string                `json:"freight_mode,omitempty"`
	Company           *string                `json:"logistics_company,omitempty"`
	Draft             *draftRef              `json:"draft,omitempty"`
	Terms             *manualTerms           `json:"manual_terms,omitempty"`
	Expected          Object                 `json:"expected"`
}

func textOf(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
func chars(text string) int { return utf8.RuneCountInString(text) }
func jsonText(value any) string {
	var output bytes.Buffer
	encoder := json.NewEncoder(&output)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		panic(err)
	}
	return strings.TrimSuffix(output.String(), "\n")
}
func toObject(value any) Object {
	var result Object
	if err := Decode([]byte(jsonText(value)), &result); err != nil {
		panic(err)
	}
	return result
}

var decimals = regexp.MustCompile(`^[0-9]+(\.[0-9]{1,4})?$`)

func validQuantity(text string) bool {
	text = strings.TrimSpace(text)
	if !decimals.MatchString(text) {
		return false
	}
	amount, ok := new(big.Rat).SetString(text)
	return ok && amount.Sign() > 0 && amount.Cmp(big.NewRat(100000, 1)) <= 0
}
func freightCents(value any) (int64, string) {
	if value == nil {
		return 0, ""
	}
	var amount int64
	switch cents := value.(type) {
	case string:
		number, err := strconv.ParseInt(strings.TrimSpace(cents), 10, 64)
		if err != nil {
			return 0, "手填运费须为整数分"
		}
		amount = number
	case json.Number:
		number, ok := new(big.Rat).SetString(string(cents))
		if !ok || !number.IsInt() || !number.Num().IsInt64() {
			return 0, "手填运费须为整数分"
		}
		amount = number.Num().Int64()
	case int64:
		amount = cents
	default:
		return 0, "手填运费须为整数分"
	}
	if amount < 0 {
		return 0, "手填运费不可为负数"
	}
	if amount > 1000000 {
		return 0, "手填运费不可超过 10000 元"
	}
	return amount, ""
}
func validFreight(mode *string) bool {
	return mode == nil || slices.Contains([]string{"公司承担公司自付", "公司承担客户代付", "客户承担公司代付", "客户承担客户自付"}, *mode)
}
func (header orderHeader) invoice() error {
	if strings.TrimSpace(textOf(header.InvoiceType)) == "" || !validText(*header.InvoiceType, 100) {
		return Bad("请选择本单票据类型")
	}
	if header.InvoiceTaxRate == nil || !slices.Contains([]uint8{0, 1, 3, 6, 9, 10, 13}, *header.InvoiceTaxRate) {
		return Bad("请选择本单适用的增值税税率或征收率")
	}
	if *header.InvoiceTaxRate == 1 {
		day := LocalTime()
		if header.Date != "" {
			var err error
			day, err = time.Parse("2006-1-2", header.Date)
			if err != nil {
				return Bad("开单日期无效")
			}
		}
		if day.Year() < 2026 || day.Year() > 2027 {
			return Bad("1% 征收率选项仅适用于 2026 至 2027 年符合政策条件的交易")
		}
	}
	return nil
}

type textLimit struct {
	value string
	limit int
	label string
}

func checkTexts(fields ...textLimit) string {
	for _, field := range fields {
		if !validText(field.value, field.limit) {
			return fmt.Sprintf("%s不可超过 %d 字或包含控制字符", field.label, field.limit)
		}
	}
	return ""
}
func (input orderInput) validate(user Identity) error {
	if err := input.checkShippingPermission(user); err != nil {
		return err
	}
	if len(input.Items) < 1 || len(input.Items) > 100 {
		return Bad("商品明细须为 1 至 100 行")
	}
	if input.Delivery != "pickup" {
		if err := input.ShippingSelection.selection().validate(); err != nil {
			return err
		}
	}
	if chars(input.Address) > 200 {
		return Bad("收货地址不可超过 200 字")
	}
	if chars(input.Remark) > 200 {
		return Bad("备注不可超过 200 字")
	}
	if !validFreight(input.FreightMode) {
		return Bad("运费承担方式无效，请重新选择")
	}
	company := textOf(input.Company)
	if chars(strings.TrimSpace(company)) > 50 {
		return Bad("物流公司不可超过 50 字")
	}
	if strings.IndexFunc(company, unicode.IsControl) >= 0 {
		return Bad("物流公司包含控制字符，请重新选择")
	}
	header := input.Header
	if message := checkTexts(textLimit{header.Department, 100, "所属部门"}, textLimit{header.Salesperson, 100, "销售人员"}, textLimit{header.Recipient, 100, "收货人"}, textLimit{header.RecipientPhone, 50, "收货电话"}); message != "" {
		return Bad(message)
	}
	if _, err := time.Parse("2006-1-2", header.Date); err != nil && header.Date != "" {
		return Bad("开单日期格式须为 YYYY-MM-DD")
	}
	if header.DiscountValue < 0 || header.DiscountValue > 100000000000 || header.DiscountMode == "rate" && header.DiscountValue > 10000 {
		return Bad("整单优惠金额或折扣比例超出范围")
	}
	if err := user.CheckCustomer(input.CustomerID); err != nil {
		return err
	}
	if !user.Staff() {
		for _, item := range input.Items {
			if item.Freight != nil || item.FreightTotal != nil {
				return Fail(403, "客户账号不能手填运费")
			}
		}
	}
	return input.Terms.validate(user, input.Items)
}
func (item orderItem) problem() (string, string) {
	if item.Quantity < 1 || item.Quantity > 100000 {
		return "quantity_invalid", "数量须为 1 至 100000 的整数"
	}
	if message := checkTexts(textLimit{item.Warehouse, 100, "仓库"}, textLimit{item.Storage, 100, "库位"}, textLimit{item.Outbound, 100, "出库方式"}, textLimit{item.Note, 200, "商品备注"}); message != "" {
		return "item_text_invalid", message
	}
	if item.Auxiliary != "" && !validQuantity(item.Auxiliary) {
		return "auxiliary_quantity_invalid", "辅助数量须为大于零且不超过 100000 的数字"
	}
	if item.Points < 0 || item.Points > 1000000000 {
		return "points_invalid", "积分数量超出范围"
	}
	if item.Freight != nil && item.FreightTotal != nil {
		return "freight_conflict", "本行总运费与每单位运费不能同时填写"
	}
	if _, message := freightCents(item.FreightTotal); message != "" {
		return "freight_total_invalid", message
	}
	if _, message := freightCents(item.Freight); message != "" {
		return "freight_unit_invalid", message
	}
	return "", ""
}
func (terms *manualTerms) validate(user Identity, items []orderItem) error {
	if terms == nil {
		return nil
	}
	if err := Permitted(user.Staff()); err != nil {
		return err
	}
	invalid := Bad("手工调价或搭赠明细无效，请填写原因、商品与数量")
	if chars(terms.Reason) > 200 || len(terms.Prices)+len(terms.Gifts)+len(terms.GiftDetails) == 0 || len(terms.Prices) > 100 || len(terms.Gifts) > 200 || len(terms.GiftDetails) > 200 || len(terms.Prices)+len(terms.Gifts) > 0 && strings.TrimSpace(terms.Reason) == "" {
		return invalid
	}
	detailKeys := map[string]bool{}
	for _, detail := range terms.GiftDetails {
		if detail.RowKey == "" || !validText(detail.RowKey, 100) || detailKeys[detail.RowKey] || !validText(detail.Warehouse, 100) || !validText(detail.Storage, 100) || !validText(detail.Outbound, 100) {
			return Bad("搭赠归属行标识或仓库、货位、出库方式无效")
		}
		detailKeys[detail.RowKey] = true
	}
	products := map[int64]bool{}
	rows := map[string]int64{}
	for _, item := range items {
		products[item.ProductID] = true
		rows[strings.TrimSpace(textOf(item.RowKey))] = item.ProductID
	}
	priced := map[int64]bool{}
	keys := map[string]bool{}
	gifted := map[[2]int64]bool{}
	for _, price := range terms.Prices {
		if price.Cents < 0 || price.Cents > 100000000 {
			return invalid
		}
		if price.RowKey != nil {
			key := *price.RowKey
			id, exists := rows[key]
			if !exists || key == "" || key != strings.TrimSpace(key) || !validText(key, 100) || id != price.ProductID || keys[key] {
				return invalid
			}
			keys[key] = true
		} else {
			if !products[price.ProductID] || priced[price.ProductID] {
				return invalid
			}
			priced[price.ProductID] = true
		}
	}
	for _, gift := range terms.Gifts {
		pair := [2]int64{gift.ProductID, 0}
		if gift.SourceID != nil {
			pair[1] = *gift.SourceID
			if !products[*gift.SourceID] {
				return invalid
			}
		}
		if !ValidID(gift.ProductID) || gifted[pair] || gift.Quantity < 1 || gift.Quantity > 100000 || gift.UnitID != nil && !ValidID(*gift.UnitID) || gift.Freight != nil && (*gift.Freight < 0 || *gift.Freight > 1000000) || !validText(gift.Note, 200) || gift.Points < 0 || gift.Points > 1000000000 || !validText(gift.Warehouse, 100) || !validText(gift.Storage, 100) || !validText(gift.Outbound, 100) || gift.Auxiliary != "" && !validQuantity(gift.Auxiliary) || !validText(textOf(gift.Policy), 100) {
			return invalid
		}
		gifted[pair] = true
	}
	return nil
}

func normalizeItems(items []orderItem, terms *manualTerms) ([]orderItem, *manualTerms, error) {
	reserved := map[string]bool{}
	items = slices.Clone(items)
	for index, item := range items {
		key := strings.TrimSpace(textOf(item.RowKey))
		if key != "" {
			if !validText(key, 100) || reserved[key] {
				return nil, nil, Bad("明细行标识无效或重复，请刷新后重试")
			}
			reserved[key] = true
			items[index].RowKey = &key
		} else {
			items[index].RowKey = nil
		}
	}
	unique := func(key string) *string {
		for reserved[key] {
			key += "_"
		}
		reserved[key] = true
		return &key
	}
	for index := range items {
		if items[index].RowKey == nil {
			items[index].RowKey = unique(fmt.Sprintf("item-%d", index))
		}
	}
	if terms != nil {
		for index, gift := range terms.Gifts {
			item := orderItem{ProductID: gift.ProductID, Quantity: gift.Quantity, SourceID: gift.SourceID, UnitID: gift.UnitID, BusinessType: gift.BusinessType, Auxiliary: gift.Auxiliary, Warehouse: gift.Warehouse, Storage: gift.Storage, Outbound: gift.Outbound, Note: gift.Note, Points: gift.Points, Policy: gift.Policy, Legacy: true, RowKey: unique(fmt.Sprintf("legacy-gift-%d", index))}
			if item.Policy == nil {
				policy := "手工搭赠"
				item.Policy = &policy
			}
			if gift.Freight != nil {
				item.Freight = *gift.Freight
			}
			items = append(items, item)
		}
		if len(terms.Prices) == 0 && len(terms.GiftDetails) == 0 {
			terms = nil
		} else {
			terms = &manualTerms{Reason: terms.Reason, Prices: terms.Prices, Gifts: []manualGift{}, GiftDetails: terms.GiftDetails}
		}
	}
	if len(items) > 100 {
		return nil, nil, Bad("商品明细须为 1 至 100 行")
	}
	return items, terms, nil
}
