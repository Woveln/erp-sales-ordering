package sales

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	assets "github.com/Woveln/erp-sales-ordering"
)

const (
	contractBusiness      = "sysIcusIInheritIdIidI4102"
	contractDiscount      = "sysIcusIInheritIdIidI4089"
	contractBase          = "sysIcusIInheritIdIidI4637"
	contractBridgeWarning = "智邦合同明细配置不完整：已配置返利/运费等 Bridge 补写列，但业务类型未映射到 sysIcusIInheritIdIidI4102；当前配置下将跳过 Bridge 明细补写，请到「智邦高级设置」补配 detail_fields.business_type 后重启"
)

type contractField struct{ key, label string }

var contractHeaders = []contractField{{"department", "所属部门"}, {"salesperson", "销售人员"}, {"recipient", "收货人"}, {"recipient_phone", "收货电话"}}
var contractStrict = []contractField{{"auxiliary_unit", "辅助单位"}, {"auxiliary_quantity", "辅助数量"}, {"warehouse", "仓库"}, {"storage_location", "库位"}, {"outbound_method", "出库方式"}, {"points", "积分"}}
var contractAdvisory = []contractField{{"business_type", "业务类型"}, {"freight_unit", "单件运费"}, {"freight_total", "合计运费"}, {"rebate_unit", "单件返利"}, {"rebate_total", "合计返利"}, {"discount_policy", "优惠政策"}, {"freight_pay_mode", "运费支付方式"}, {"logistics_company", "物流公司"}, {"discounted_unit_price", "优惠后单价计算用"}, {"discounted_total", "优惠后总价计算"}, {"receipt_amount", "实收金额"}}
var contractCustomKey = regexp.MustCompile(`^!B__SysCusmf_[0-9_]{1,80}$`)
var contractNativeKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type contractService struct {
	querySubmission                                   func(context.Context, detailSubmissionIntent) bool
	app                                               *App
	write, headers, fields, columns, policy, shipment Object
	interval                                          time.Duration
	warning                                           string
	legacy4637Ignored                                 bool
	exclusiveWindow                                   bool
	exclusiveInvalid                                  bool
	upstreamUniqueHTID                                bool
	upstreamUniqueInvalid                             bool
	conditionalDetailWrite                            bool
	simulatedCapabilities                             *ContractCapabilityProfile
	creationSource                                    string
	negotiate                                         func(context.Context) (contractProof, error)
}

func RegisterContract(app *App, routes Routes) error {
	settings := app.Settings
	if app.Mode != "zhibang" {
		settings = nil
	}
	service, err := contractConfigure(settings, true)
	if err != nil {
		return err
	}
	service.app = app
	if configureContractNegotiation != nil && app.Mode == "zhibang" {
		if err := configureContractNegotiation(service); err != nil {
			return err
		}
	}
	app.Contract = service
	if service.warning != "" {
		Audit("contract_config", Object{"warning": service.warning})
	}
	routes["GET /api/invoice-options"] = func(writer http.ResponseWriter, req *http.Request, user Identity) error {
		var options any
		if service.Enabled() {
			options = service.write["invoice_options"]
		}
		return JSON(writer, 200, Object{"options": options})
	}
	routes["GET /api/orders/{id}/contract-preview"] = service.preview
	routes["GET /api/orders/{id}/contract-lookup"] = service.lookupHandler
	routes["POST /api/orders/{id}/contract-submit"] = service.submitHandler
	routes["POST /api/orders/{id}/contract-link"] = service.link
	routes["POST /api/orders/{id}/shipping-address/reconcile"] = service.reconcileShipping
	routes["GET /api/orders/{id}/shipping-address"] = service.manualShipping
	routes["PUT /api/orders/{id}/shipping-address"] = service.manualShipping
	service.fulfillmentRoutes(routes)
	return nil
}

func (service *contractService) Enabled() bool { return service.write != nil && service.originOK() }
func (service *contractService) originOK() bool {
	if service.app == nil {
		return true
	}
	if origin, ok := service.app.Catalog.(interface{ ContractOriginOK() bool }); ok {
		return origin.ContractOriginOK()
	}
	return true
}

func (service *contractService) ValidateConfig(values map[string]string) error {
	_, err := contractConfigure(values, false)
	return err
}

func parseContractSafetyFlag(raw, trueAlias, falseAlias string) (bool, bool) {
	normalized := strings.ToLower(strings.TrimSpace(raw))
	switch normalized {
	case "", "false", "0", falseAlias:
		return false, true
	case "true", "1", trueAlias:
		return true, true
	default:
		return false, false
	}
}

func (service *contractService) allowsDetailWrite() bool {
	if service == nil || service.exclusiveInvalid {
		return false
	}
	if service.simulatedCapabilities != nil && service.simulatedCapabilities.ExclusiveDetailWriteProof {
		return true
	}
	if service.conditionalDetailWrite {
		return true
	}
	if service.app != nil && service.app.Settings != nil {
		if raw, exists := service.app.Settings["SALES_CONTRACT_EXCLUSIVE_WINDOW"]; exists {
			enabled, ok := parseContractSafetyFlag(raw, "exclusive", "non_exclusive")
			return ok && enabled
		}
	}
	return service.exclusiveWindow
}

func (service *contractService) allowsShippingWrite() bool {
	if service == nil || service.exclusiveInvalid {
		return false
	}
	if service.simulatedCapabilities != nil && service.simulatedCapabilities.ExclusiveShippingWriteProof {
		return true
	}
	if service.app != nil && service.app.Settings != nil {
		if raw, exists := service.app.Settings["SALES_CONTRACT_EXCLUSIVE_WINDOW"]; exists {
			enabled, ok := parseContractSafetyFlag(raw, "exclusive", "non_exclusive")
			return ok && enabled
		}
	}
	return service.exclusiveWindow
}

func (service *contractService) allowsUpstreamUniqueHTID() bool {
	if service == nil || service.upstreamUniqueInvalid {
		return false
	}
	if service.app != nil && service.app.Settings != nil {
		if raw, exists := service.app.Settings["SALES_CONTRACT_UPSTREAM_UNIQUE_HTID"]; exists {
			enabled, ok := parseContractSafetyFlag(raw, "unique", "none")
			return ok && enabled
		}
	}
	return service.upstreamUniqueHTID
}

func contractConfigure(values map[string]string, startup bool) (*contractService, error) {
	service := &contractService{interval: 900 * time.Second}
	if raw, exists := values["SALES_CONTRACT_EXCLUSIVE_WINDOW"]; exists {
		enabled, ok := parseContractSafetyFlag(raw, "exclusive", "non_exclusive")
		if !ok {
			service.exclusiveInvalid = true
			return nil, Bad("SALES_CONTRACT_EXCLUSIVE_WINDOW 配置无效，仅允许 exclusive/true/1 或 non_exclusive/false/0")
		}
		service.exclusiveWindow = enabled
	}
	if raw, exists := values["SALES_CONTRACT_UPSTREAM_UNIQUE_HTID"]; exists {
		enabled, ok := parseContractSafetyFlag(raw, "unique", "none")
		if !ok {
			service.upstreamUniqueInvalid = true
			return nil, Bad("SALES_CONTRACT_UPSTREAM_UNIQUE_HTID 配置无效，仅允许 unique/true/1 或 none/false/0")
		}
		service.upstreamUniqueHTID = enabled
	}
	if raw := values["ZHIBANG_SHIPMENT_SYNC_SECONDS"]; raw != "" {
		seconds, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || seconds < 60 || seconds > 86400 {
			return nil, Bad("智邦发货同步间隔须为 60 至 86400 秒")
		}
		service.interval = time.Duration(seconds) * time.Second
	}
	for _, spec := range []struct {
		key                string
		dest               *Object
		groups             [][]string
		optional           []string
		invalid, duplicate string
	}{
		{"ZHIBANG_CONTRACT_LIST_FIELDS", &service.columns, [][]string{{"number", "customer", "id"}}, nil, "智邦合同列表列映射需要 number、customer 和 id", "智邦合同列表列 ID 须非空且互不相同"},
		{"ZHIBANG_CONTRACT_POLICY_FIELDS", &service.policy, [][]string{{"rebate_amount", "gift_summary", "freight_amount", "freight_mode"}}, []string{"freight_amount", "freight_mode"}, "合同政策映射需要 rebate_amount、gift_summary 和可选的 freight_amount、freight_mode", "合同政策映射须填写互不相同的智邦自定义字段键"},
		{"ZHIBANG_SHIPMENT_FIELDS", &service.shipment, [][]string{{"id", "number", "actual_date"}, {"line_id", "line_contract_id", "product_code", "product_name", "unit", "quantity"}}, nil, "ZHIBANG_SHIPMENT_FIELDS 缺少有效的列映射", "智邦发货字段映射须非空且同一个表内不可重复"},
	} {
		raw := values[spec.key]
		if raw == "" {
			continue
		}
		if Decode([]byte(raw), spec.dest) != nil {
			return nil, Bad(spec.invalid)
		}
		for _, group := range spec.groups {
			seen := map[string]bool{}
			for _, key := range group {
				value := (*spec.dest)[key]
				if value == nil && slices.Contains(spec.optional, key) {
					continue
				}
				field, ok := value.(string)
				if !ok {
					return nil, Bad(spec.invalid)
				}
				if spec.dest == &service.policy && !contractCustomKey.MatchString(field) {
					return nil, Bad("合同政策映射须填写合法的智邦自定义字段键")
				}
				if strings.TrimSpace(field) == "" || seen[field] {
					return nil, Bad(spec.duplicate)
				}
				seen[field] = true
			}
		}
		if spec.dest == &service.shipment && contractUnknown(*spec.dest, slices.Concat(spec.groups...)) {
			return nil, Bad(spec.invalid)
		}
	}
	raw := values["ZHIBANG_CONTRACT_WRITE"]
	if raw == "" {
		return service, nil
	}
	if Decode([]byte(raw), &service.write) != nil {
		return nil, Bad("ZHIBANG_CONTRACT_WRITE 缺少写入参数或详情列映射")
	}
	service.headers = Obj(service.write["header_fields"])
	service.fields = Obj(service.write["detail_fields"])
	if service.fields != nil && service.fields["base_quantity"] != nil {
		service.legacy4637Ignored = true
		delete(service.fields, "base_quantity")
	}
	if err := service.checkWrite(startup); err != nil {
		return nil, err
	}
	if service.columns == nil {
		return nil, Bad("启用智邦合同写入前须配置合同回查列")
	}
	return service, nil
}

func contractUnknown(values Object, allowed []string) bool {
	for key := range values {
		if !slices.Contains(allowed, key) {
			return true
		}
	}
	return false
}
func contractValidName(text string, limit int) bool {
	return strings.TrimSpace(text) != "" && utf8.RuneCountInString(text) <= limit && strings.IndexFunc(text, unicode.IsControl) < 0
}
func contractRate(value any) bool {
	_, text := value.(string)
	return !text && value != nil && slices.Contains([]int64{0, 1, 3, 6, 9, 10, 13}, Int(value)) && fmt.Sprint(Int(value)) == fmt.Sprint(value)
}

func (service *contractService) checkWrite(startup bool) error {
	write := service.write
	invalid := Bad("合同写入配置包含无效的计划、类别或字段")
	missing := Bad("ZHIBANG_CONTRACT_WRITE 缺少写入参数或详情列映射")
	required := strings.Fields("sort_name status_name currency detail_total detail_price")
	optional := strings.Fields("detail_tax_rate detail_unit detail_discount carrier_field gift_intro_prefix gift_business_type_value normal_business_type_value")
	plans := strings.Fields("payment_status payback_mode invoice_status invoice_mode reconciliation_mode deferred_invoice_mode deferred_invoice_status")
	if contractUnknown(write, slices.Concat(required, optional, plans, strings.Fields("invoice_options header_fields detail_fields contract_list_json_text"))) {
		return missing
	}
	for _, key := range slices.Concat(required, optional) {
		if write[key] == nil && slices.Contains(optional, key) {
			continue
		}
		text, ok := write[key].(string)
		if !ok {
			return missing
		}
		if slices.Contains(required, key) && !contractValidName(text, 100) {
			return invalid
		}
	}
	for index, key := range plans {
		if index >= 4 && write[key] == nil {
			continue
		}
		if _, text := write[key].(string); text || fmt.Sprint(write[key]) != strconv.FormatInt(Int(write[key]), 10) {
			return missing
		}
	}
	if value, ok := write["contract_list_json_text"]; ok {
		if _, valid := value.(bool); !valid {
			return missing
		}
	}
	payment := Int(write["payment_status"])
	reconciliation := Int(write["reconciliation_mode"])
	if !slices.Contains([]int64{0, 1, 3, 4, 5, 6}, payment) || Int(write["payback_mode"]) < 1 || Int(write["payback_mode"]) > 2 || payment == 6 && (reconciliation < 1 || reconciliation > 4) || payment != 6 && write["reconciliation_mode"] != nil {
		return invalid
	}
	for _, prefix := range []string{"", "deferred_"} {
		mode, status := Int(write[prefix+"invoice_mode"]), Int(write[prefix+"invoice_status"])
		if mode < 0 || mode > 2 || write[prefix+"invoice_status"] != nil && (status < 1 || status > 5) {
			return invalid
		}
	}
	if value, ok := write["header_fields"]; ok && Obj(value) == nil {
		return missing
	}
	if value, ok := write["detail_fields"]; ok && Obj(value) == nil {
		return missing
	}
	validKey := func(field string) bool {
		return contractCustomKey.MatchString(field) || contractNativeKey.MatchString(field)
	}
	if write["detail_discount"] != nil && !validKey(Str(write["detail_discount"])) {
		return invalid
	}
	headers := []string{"business_type"}
	for _, field := range contractHeaders {
		headers = append(headers, field.key)
		if value := service.headers[field.key]; value != nil && !validKey(Str(value)) {
			return invalid
		}
	}
	defaults, err := assets.Files.ReadFile("zhibang-contract-defaults.json")
	var origin Object
	if err != nil || Decode(defaults, &origin) != nil || len(Objects(origin["invoice_options"])) == 0 {
		return Bad("内置合同默认配置无效：请检查 zhibang-contract-defaults.json 的必需字段与票种表")
	}
	// Older environment and database overrides replace the entire defaults document.
	// Fill absent keys before checking collisions, preserving explicit instance mappings.
	if service.fields["business_type"] == contractBusiness {
		defaultFields := Obj(origin["detail_fields"])
		for _, key := range []string{"auxiliary_unit", "auxiliary_quantity", "discounted_unit_price", "discounted_total", "receipt_amount"} {
			if _, configured := service.fields[key]; !configured {
				service.fields[key] = defaultFields[key]
			}
		}
	}
	details := []string{"gift_flag", "number_fields"}
	seen := map[string]string{}
	bridge := false
	for _, field := range slices.Concat(contractStrict, contractAdvisory) {
		details = append(details, field.key)
		if service.fields[field.key] == nil {
			continue
		}
		name := Str(service.fields[field.key])
		if !validKey(name) {
			return invalid
		}
		if name == contractBase {
			return Bad("明细 4637 已停用，不可映射到其他字段")
		}
		if previous := seen[name]; previous != "" {
			return Bad(fmt.Sprintf("智邦明细字段 %s 同时映射到 %s 与 %s，请修正 ZHIBANG_CONTRACT_WRITE 后重试", name, previous, field.label))
		}
		seen[name] = field.label
		bridge = bridge || slices.Contains(contractAdvisory[1:], field)
	}
	if contractUnknown(service.headers, headers) || contractUnknown(service.fields, details) {
		return missing
	}
	if numbers, ok := service.fields["number_fields"]; ok {
		items, ok := numbers.([]any)
		if !ok {
			return missing
		}
		for _, item := range items {
			if _, ok := item.(string); !ok {
				return missing
			}
		}
	}
	if bridge && service.fields["business_type"] != contractBusiness {
		if !startup {
			return Bad("配置了返利/运费等 Bridge 补写明细列，但明细业务类型未映射到 sysIcusIInheritIdIidI4102；请同时配置 detail_fields.business_type，否则 Bridge 会拒绝整批明细补写")
		}
		service.warning = contractBridgeWarning
	}
	for _, key := range []string{"invoice_mode", "deferred_invoice_mode"} {
		if Int(write[key]) == 1 {
			write[key] = origin["invoice_mode"]
		}
	}
	if write["invoice_options"] == nil {
		write["invoice_options"] = origin["invoice_options"]
		return nil
	}
	options := Objects(write["invoice_options"])
	if len(options) == 0 {
		return invalid
	}
	names := map[string]bool{}
	for _, option := range options {
		name := Str(option["name"])
		if contractUnknown(option, []string{"name", "label", "api_name", "rate"}) {
			return missing
		}
		if !contractValidName(name, 100) || name != strings.TrimSpace(name) || names[name] || !contractValidName(Str(option["label"]), 120) || !contractValidName(Str(option["api_name"]), 120) || !contractRate(option["rate"]) {
			return invalid
		}
		names[name] = true
		for _, value := range []string{Str(option["api_name"]), name} {
			if matched := contractInvoice(origin, value, option["rate"]); matched != "" {
				option["api_name"] = matched
				break
			}
		}
	}
	return nil
}

func contractInvoice(write Object, name string, rate any) string {
	if rate == nil {
		return ""
	}
	name = strings.TrimSpace(name)
	legacy := strings.NewReplacer("(", "（", ")", "）", "％", "%").Replace(name)
	suffix := fmt.Sprint(Int(rate))
	if legacy == "增值税专用发票" || legacy == "增值税普通发票" {
		legacy += "（" + suffix + "%）"
	}
	matches := []string{}
	for _, option := range Objects(write["invoice_options"]) {
		if Int(option["rate"]) != Int(rate) {
			continue
		}
		api := Str(option["api_name"])
		if option["name"] == name {
			return api
		}
		match := option["name"] == legacy || api == legacy || option["label"] == legacy
		for _, tail := range []string{suffix + ".00%", suffix + "%"} {
			if prefix, ok := strings.CutSuffix(legacy, tail); ok && strings.TrimSpace(prefix) == api {
				match = true
			}
		}
		if match {
			matches = append(matches, api)
		}
	}
	if len(matches) == 1 {
		return matches[0]
	}
	return ""
}
