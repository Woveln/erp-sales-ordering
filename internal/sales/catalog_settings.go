package sales

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	assets "github.com/Woveln/erp-sales-ordering"
)

var catalogAdvancedKeys = []string{"ZHIBANG_CATALOG_FIELDS", "ZHIBANG_CONTRACT_LIST_FIELDS", "ZHIBANG_CONTRACT_POLICY_FIELDS", "ZHIBANG_CONTRACT_WRITE", "ZHIBANG_SHIPMENT_FIELDS", "ZHIBANG_SHIPMENT_SYNC_SECONDS", "SALES_ORDER_NUMBER_PREFIX"}

func catalogFields(raw string) (map[string]string, error) {
	if raw == "" {
		return nil, Bad("智邦客户及商品字段映射不能为空")
	}
	var values Object
	if Decode([]byte(raw), &values) != nil || values == nil {
		return nil, Bad("智邦档案字段配置不是 JSON 对象")
	}
	fields := make(map[string]string)
	for key, value := range values {
		text, ok := value.(string)
		if !ok {
			return nil, Bad("智邦档案字段配置不是 JSON 对象")
		}
		fields[key] = text
	}
	for _, key := range []string{"customer_id", "customer_name", "product_id", "product_code", "product_name", "unit", "price"} {
		if strings.TrimSpace(fields[key]) == "" {
			return nil, Bad("智邦档案字段配置缺少 " + key)
		}
	}
	for _, key := range []string{"unit_names", "unit_prices"} {
		if _, ok := fields[key]; ok && strings.TrimSpace(fields["unit_id"]) == "" {
			return nil, Bad("智邦销售单位字典配置需要 unit_id")
		}
	}
	return fields, nil
}

func catalogDuration(settings map[string]string, key string, fallback int64) time.Duration {
	value, ok := settings[key]
	if !ok {
		value = os.Getenv(key)
	}
	seconds, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	if err != nil || seconds <= 0 || seconds > 9223372036 {
		seconds = fallback
	}
	return time.Duration(seconds) * time.Second
}

func RegisterCatalog(app *App, routes Routes) error {
	service := &catalogService{app: app, client: catalogClient(), ttl: 300 * time.Second,
		timeout: catalogDuration(app.Settings, "SALES_CATALOG_REBUILD_TIMEOUT_SECS", 60),
		backoff: catalogDuration(app.Settings, "SALES_CATALOG_REFRESH_BACKOFF_SECS", 30)}
	switch app.Mode {
	case "zhibang":
		base := app.Settings["ZHIBANG_URL"]
		if strings.TrimRight(base, "/") == "" {
			return Bad("智邦地址未配置：请把 ZHIBANG_URL 设为 zhibang-bridge 的服务地址")
		}
		var err error
		if service.origin, err = catalogURL(base); err != nil {
			return err
		}
		if service.fields, err = catalogFields(app.Settings["ZHIBANG_CATALOG_FIELDS"]); err != nil {
			return err
		}
		token, ok := app.Settings["ZHIBANG_BRIDGE_TOKEN"]
		if !ok {
			token = os.Getenv("ZHIBANG_BRIDGE_TOKEN")
		}
		service.shippingListToken = strings.TrimSpace(app.Settings["ZHIBANG_SHIPPING_LIST_TOKEN"])
		if !catalogPrintable(service.shippingListToken) {
			return Bad("ZHIBANG_SHIPPING_LIST_TOKEN 须为可打印 ASCII 字符")
		}
		service.bearer = strings.TrimSpace(token)
		if !catalogPrintable(service.bearer) {
			return Bad("ZHIBANG_BRIDGE_TOKEN 须为可打印 ASCII 字符")
		}
	case "", "unconfigured", "demo":
	default:
		return Bad("SALES_CATALOG 值无效")
	}
	service.switchSource(service.origin)
	app.Catalog = service
	app.Shipping = &shippingClient{app: app, catalog: service}
	routes["GET /api/customers/{customer_id}/shipping-addresses"] = service.shippingAddresses
	routes["GET /api/customers"] = service.handleCustomers
	routes["GET /api/products"] = service.handleProducts
	routes["GET /api/products/units"] = service.handleUnits
	routes["GET /api/catalog"] = service.search
	routes["GET /api/business-type-options"] = catalogOptionHandler(service.BusinessTypes)
	routes["GET /api/logistics-companies"] = catalogOptionHandler(service.Logistics)
	routes["GET /api/price-schemes"] = service.listSchemes
	routes["POST /api/price-schemes/refresh"] = service.refreshSchemes
	for _, method := range []string{"GET", "PUT"} {
		routes[method+" /api/admin/zhibang-settings"] = service.connection
		routes[method+" /api/admin/zhibang-settings/advanced"] = service.advanced
	}
	routes["POST /api/admin/zhibang-settings/test"] = service.probe
	return nil
}

func (service *catalogService) stored(ctx context.Context, key string) (string, error) {
	var value string
	err := service.app.DB.QueryRowContext(ctx, "SELECT value FROM system_settings WHERE key=?", key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

func (service *catalogService) persist(ctx context.Context, key, value string) error {
	_, err := service.app.DB.ExecContext(ctx, `INSERT INTO system_settings(key,value,updated_at) VALUES(?,?,?)
	ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`, key, value, Timestamp())
	return err
}

type policyOptionSnapshot struct {
	source   *catalogSource
	sequence int64
}

func (service *catalogService) policyOptionsSnapshot(ctx context.Context, rule policyGiftSave) (*policyOptionSnapshot, error) {
	source := service.current.Load()
	response := service.BusinessTypes(ctx, false)
	if service.current.Load() != source {
		return nil, catalogChanged()
	}
	if err := policyCheckOptionsResponse(rule, response, false); err != nil {
		return nil, err
	}
	state := &source.business
	state.mu.Lock()
	sequence := state.seq.Load()
	current := state.copy(state.warmStale())
	state.mu.Unlock()
	if current != nil {
		if err := policyCheckOptionsResponse(rule, current, false); err != nil {
			return nil, Conflict("业务类型选项已更新，请重新读取规则后重试")
		}
	}
	return &policyOptionSnapshot{source, sequence}, nil
}

func (service *catalogService) lockPolicySource(snapshot *policyOptionSnapshot) (func(), error) {
	service.settings.RLock()
	if snapshot == nil || service.current.Load() != snapshot.source {
		service.settings.RUnlock()
		return nil, catalogChanged()
	}
	snapshot.source.business.policyWrites.RLock()
	if err := snapshot.verify(); err != nil {
		snapshot.source.business.policyWrites.RUnlock()
		service.settings.RUnlock()
		return nil, err
	}
	return func() {
		snapshot.source.business.policyWrites.RUnlock()
		service.settings.RUnlock()
	}, nil
}

func (snapshot *policyOptionSnapshot) verify() error {
	if snapshot != nil && snapshot.source.business.seq.Load() != snapshot.sequence {
		return Conflict("业务类型选项已更新，请重新读取规则后重试")
	}
	return nil
}

func (service *catalogService) connection(writer http.ResponseWriter, req *http.Request, user Identity) error {
	var input struct {
		URL string `json:"url"`
	}
	if req.Method == "PUT" {
		if err := Body(req, &input); err != nil {
			return err
		}
	}
	if err := Permitted(user.Admin); err != nil {
		return err
	}
	ctx := req.Context()
	if req.Method == "PUT" {
		if service.app.Mode != "zhibang" {
			return Bad("仅智邦模式支持该设置")
		}
		if utf8.RuneCountInString(strings.TrimSpace(input.URL)) > 500 {
			return Bad("智邦地址不能超过 500 个字符")
		}
		base, err := catalogURL(input.URL)
		if err != nil {
			return err
		}
		service.settings.Lock()
		defer service.settings.Unlock()
		if err := service.persist(ctx, "zhibang_url", base); err != nil {
			return err
		}
		service.switchSource(base)
	} else {
		service.settings.RLock()
		defer service.settings.RUnlock()
	}
	stored, err := service.stored(ctx, "zhibang_url")
	if err != nil {
		return err
	}
	view := Object{"available": false, "url": nil, "source": nil}
	if stored != "" {
		view = Object{"available": true, "url": stored, "source": "database"}
	} else if service.URL() != "" {
		view = Object{"available": true, "url": service.URL(), "source": "environment"}
	}
	return JSON(writer, 200, view)
}

func (service *catalogService) probe(writer http.ResponseWriter, req *http.Request, user Identity) error {
	var input struct {
		URL string `json:"url"`
	}
	if _, present := req.Header["Content-Type"]; present {
		if err := Body(req, &input); err != nil {
			return err
		}
	}
	if err := Permitted(user.Admin); err != nil {
		return err
	}
	if strings.TrimSpace(input.URL) == "" {
		input.URL = service.URL()
		if input.URL == "" {
			return Bad("请先填写智邦地址")
		}
	}
	if service.app.Mode != "zhibang" {
		return catalogUnavailable()
	}
	base, err := catalogURL(input.URL)
	if err != nil {
		return err
	}
	status, _, err := service.request(req.Context(), base, "GET", catalogProbe, "", nil)
	if err != nil {
		return err
	}
	return JSON(writer, 200, Object{"reachable": status == 200 || status == 401 || status == 403, "token_valid": status == 200, "http_status": status, "endpoint": catalogProbe})
}

func (service *catalogService) environment() map[string]string {
	fields, _ := assets.Files.ReadFile("catalog-fields.json")
	contract, _ := assets.Files.ReadFile("zhibang-contract-defaults.json")
	values := map[string]string{"ZHIBANG_CATALOG_FIELDS": string(fields), "ZHIBANG_CONTRACT_WRITE": string(contract), "ZHIBANG_CONTRACT_LIST_FIELDS": `{"number":"htid","customer":"khmc","id":"ord"}`}
	for _, key := range catalogAdvancedKeys {
		if value, ok := os.LookupEnv(key); ok {
			values[key] = value
		}
	}
	if raw := service.app.Settings["launch_catalog_fields"]; raw != "" {
		values["ZHIBANG_CATALOG_FIELDS"] = raw
	}
	return values
}

func (service *catalogService) advanced(writer http.ResponseWriter, req *http.Request, user Identity) error {
	if err := Permitted(user.Admin); err != nil {
		return err
	}
	if service.app.Mode != "zhibang" {
		return Bad("仅智邦模式支持该设置")
	}
	values := service.environment()
	overrides := map[string]*string{}
	if req.Method == "PUT" {
		if err := Body(req, &overrides); err != nil {
			return err
		}
		if overrides == nil {
			return Bad("智邦高级设置包含未知项目或内容过长")
		}
		effective := maps.Clone(values)
		effective["ZHIBANG_URL"] = service.URL()
		for key, value := range overrides {
			if !slices.Contains(catalogAdvancedKeys, key) || value != nil && len(*value) > 16384 {
				return Bad("智邦高级设置包含未知项目或内容过长")
			}
			if value == nil {
				delete(effective, key)
			} else {
				effective[key] = *value
			}
		}
		if _, err := catalogFields(effective["ZHIBANG_CATALOG_FIELDS"]); err != nil {
			return err
		}
		validator, ok := service.app.Contract.(interface{ ValidateConfig(map[string]string) error })
		if !ok {
			return Fail(503, "智邦合同设置校验不可用")
		}
		if err := validator.ValidateConfig(effective); err != nil {
			return err
		}
		if prefix, ok := effective["SALES_ORDER_NUMBER_PREFIX"]; ok {
			label, valid := strings.CutSuffix(prefix, "-")
			if !valid || label == "" || utf8.RuneCountInString(label) > 8 || strings.IndexFunc(label, func(char rune) bool { return !unicode.IsLetter(char) && !unicode.IsNumber(char) }) >= 0 {
				return Bad("订单号前缀须为 1 至 8 个字母、汉字或数字，末尾加短横线")
			}
		}
		data, err := json.Marshal(overrides)
		if err != nil {
			return err
		}
		if err := service.persist(req.Context(), "zhibang_advanced", string(data)); err != nil {
			return err
		}
	} else {
		raw, err := service.stored(req.Context(), "zhibang_advanced")
		if err != nil {
			return err
		}
		if raw != "" {
			if err := Decode([]byte(raw), &overrides); err != nil {
				return err
			}
		}
	}
	return JSON(writer, 200, Object{"environment": values, "overrides": overrides})
}
