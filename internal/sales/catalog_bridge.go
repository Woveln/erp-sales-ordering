package sales

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"
)

type catalogService struct {
	app                   *App
	client                *http.Client
	origin, bearer        string
	fields                map[string]string
	ttl, timeout, backoff time.Duration
	settings              sync.RWMutex
	current               atomic.Pointer[catalogSource]
	generation            atomic.Uint64
}

type catalogSource struct {
	*catalogService
	base                string
	directory           catalogDirectory
	customers, details  catalogCache[[]Object]
	prices              atomic.Pointer[catalogPrices]
	business, logistics catalogOptions
}

func (service *catalogService) switchSource(base string) {
	source := &catalogSource{catalogService: service, base: base}
	source.directory.flight = make(chan struct{}, 1)
	source.prices.Store(&catalogPrices{})
	service.current.Store(source)
	service.generation.Add(1)
}

func (service *catalogService) SourceGeneration() uint64 { return service.generation.Load() }

func (service *catalogService) URL() string { return service.current.Load().base }
func (service *catalogService) ContractOriginOK() bool {
	return service.origin != "" && service.URL() == service.origin
}
func (service *catalogService) LockSource(source string) (func(), error) {
	service.settings.RLock()
	if source != service.URL() && !(source == "demo" && service.app.Mode == "demo") {
		service.settings.RUnlock()
		return nil, catalogChanged()
	}
	return service.settings.RUnlock, nil
}

func catalogChanged() error                { return Fail(503, "智邦连接已变更，请重新预检") }
func catalogUnavailable() error            { return Fail(503, "请配置智邦档案接口或启动演示模式") }
func catalogUpstream(message string) error { return Fail(502, message) }
func catalogURL(value string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(value), "/")
	parsed, err := url.Parse(base)
	if err != nil {
		return "", Bad("智邦地址无效")
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil || parsed.Path != "" || strings.ContainsAny(base, "?#") {
		return "", Bad("智邦地址须是 HTTP 或 HTTPS 服务根地址，不能包含接口路径或查询参数")
	}
	return base, nil
}

func catalogClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = (&net.Dialer{Timeout: 4 * time.Second}).DialContext
	return &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func catalogPrintable(text string) bool {
	return strings.IndexFunc(text, func(char rune) bool { return char < 33 || char > 126 }) < 0
}

func catalogEnvelope(problem Object) error {
	code := Str(problem["code"])
	message := []rune(strings.Map(func(char rune) rune {
		if unicode.IsControl(char) {
			return -1
		}
		return char
	}, Str(problem["message"])))
	text := string(message[:min(200, len(message))])
	switch code {
	case "unauthorized":
		return catalogUpstream("Bridge 鉴权失败，请核对 ZHIBANG_BRIDGE_TOKEN")
	case "upstream_error":
		return catalogUpstream("智邦返回 HTTP 错误")
	case "not_found":
		return catalogUpstream("智邦 Bridge 未提供该接口：" + text)
	case "bad_request":
		return catalogUpstream("智邦 Bridge 拒绝该请求：" + text)
	case "config_error":
		return Fail(503, "智邦 Bridge 配置错误："+text)
	default:
		return catalogUpstream("智邦 Bridge 返回错误（" + code + "）：" + text)
	}
}

const catalogProbe = "/v1/session"
const catalogRefresh = "/v1/price-schemes/refresh"

// ImportBusinessTypes reads the business-type directory for an import without
// touching the shared option cache or its persistent fallback. The source is
// captured once so a source switch during the request is rejected by call.
func (service *catalogService) ImportBusinessTypes(ctx context.Context) (Object, error) {
	source := service.current.Load()
	if source == nil || source.base == "" {
		return nil, catalogUnavailable()
	}
	doc, err := source.get(ctx, catalogBusinessPath+"?refresh=1")
	if err != nil {
		return nil, err
	}
	result := catalogParseOptions(doc, false)
	if result == nil {
		return nil, catalogUpstream("智邦返回的业务类型选项为空")
	}
	if result["degraded"] == true || result["stale"] == true {
		return nil, catalogUpstream("智邦业务类型选项暂不可用")
	}
	return result, nil
}

func (service *catalogService) request(ctx context.Context, base, method, path, token string, body Object) (int, Object, error) {
	if base == "" {
		return 0, nil, catalogUnavailable()
	}
	timeout := 12 * time.Second
	if strings.HasPrefix(path, "/v1/logistics-companies") || strings.HasSuffix(path, "/detail-fields") {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, catalogUpstream("智邦请求格式无效")
		}
		payload = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, payload)
	if err != nil || !strings.HasPrefix(path, "/") {
		return 0, nil, Bad("智邦地址无效")
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		if !catalogPrintable(token) {
			return 0, nil, catalogUpstream("智邦会话格式无效")
		}
		req.Header.Set("ZBAPI-Token", token)
	}
	if service.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+service.bearer)
	}
	response, err := service.client.Do(req)
	unreachable := catalogUpstream("无法连接智邦、查询超时或响应超限")
	if path == catalogProbe {
		unreachable = catalogUpstream("无法连接智邦、连接测试超时或响应超限")
	}
	if err != nil {
		return 0, nil, unreachable
	}
	defer response.Body.Close()
	status := response.StatusCode
	const limit = 8 << 20
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || len(data) > limit {
		return status, nil, unreachable
	}
	if path == catalogProbe {
		return status, nil, nil
	}
	var doc Object
	parseErr := Decode(data, &doc)
	if path != catalogRefresh && parseErr == nil && doc["ok"] == false {
		return status, nil, catalogEnvelope(Obj(doc["error"]))
	}
	if status == 401 || status == 403 {
		return status, nil, nil
	}
	if status < 200 || status >= 300 {
		if path == catalogRefresh {
			return status, doc, nil
		}
		return status, nil, catalogUpstream("智邦返回 HTTP 错误")
	}
	if req.URL.Path == "/v1/raw" {
		if !utf8.Valid(data) {
			return status, nil, catalogUpstream("智邦商品详情不是 UTF-8 页面")
		}
		page := string(data)
		return status, Object{"data": page, "raw": page}, nil
	}
	if parseErr != nil || doc == nil {
		return status, nil, catalogUpstream("智邦返回不是有效的 JSON")
	}
	return status, doc, nil
}

func (source *catalogSource) call(ctx context.Context, method, path, token string, body Object) (int, Object, error) {
	if source.current.Load() != source {
		return 0, nil, catalogChanged()
	}
	started := time.Now()
	status, doc, err := source.request(ctx, source.base, method, path, token, body)
	if method == http.MethodPost && path != catalogRefresh && !strings.HasSuffix(path, "/detail-fields") {
		endpoint, _, _ := strings.Cut(path, "?")
		data := Object{"order_id": ctx.Value(auditOrderKey{}), "endpoint": endpoint, "http_status": nil, "erp_code": nil, "result": "received", "elapsed_ms": time.Since(started).Milliseconds()}
		if status != 0 {
			data["http_status"] = status
		}
		if err != nil {
			data["result"] = err.Error()
		} else if code, ok := catalogInteger(doc["Code"]); ok {
			data["erp_code"] = code
		} else if code, ok := catalogInteger(Obj(doc["header"])["status"]); ok {
			data["erp_code"] = code
		}
		Audit("zhibang.response", data)
	}
	if source.current.Load() != source {
		return status, nil, catalogChanged()
	}
	return status, doc, err
}

func (source *catalogSource) get(ctx context.Context, path string) (Object, error) {
	status, doc, err := source.call(ctx, http.MethodGet, path, "", nil)
	if err == nil && (status == 401 || status == 403) {
		return nil, catalogEnvelope(Object{"code": "unauthorized"})
	}
	return doc, err
}

func (service *catalogService) Bridge(ctx context.Context, method, path, token string, body Object) (Object, error) {
	source := service.current.Load()
	if source.base != service.origin && (token != "" || strings.HasSuffix(path, "/detail-fields") || path == "/webapi/v3/sale/contract/add") {
		return nil, catalogChanged()
	}
	status, doc, err := source.call(ctx, method, path, token, body)
	if err != nil {
		return nil, err
	}
	if status == 401 || status == 403 {
		if strings.HasSuffix(path, "/detail-fields") {
			return nil, catalogEnvelope(Object{"code": "unauthorized"})
		}
		return nil, Fail(status, "智邦拒绝请求")
	}
	return doc, nil
}

func catalogDatum(key string, value any) Object { return Object{"id": key, "val": value} }
func catalogInteger(value any) (int64, bool) {
	switch number := value.(type) {
	case int, int64:
		return Int(number), true
	case json.Number, string:
		parsed, err := strconv.ParseInt(fmt.Sprint(number), 10, 64)
		return parsed, err == nil
	}
	return 0, false
}

func (service *catalogService) Login(ctx context.Context, username, password string) (string, error) {
	serial := strings.ReplaceAll(UUID(), "-", "")[:16]
	data := []Object{catalogDatum("user", "txt:"+username), catalogDatum("password", "txt:"+password), catalogDatum("serialnum", "txt:"+serial)}
	status, doc, err := service.current.Load().call(ctx, "POST", "/webapi/v3/ov1/login", "", Object{"datas": data})
	if err != nil {
		return "", err
	}
	header := Obj(doc["header"])
	code, ok := catalogInteger(header["status"])
	if !ok {
		if status == 401 || status == 403 {
			return "", Fail(401, "智邦拒绝登录")
		}
		return "", catalogUpstream("智邦登录响应格式无效")
	}
	if code != 0 {
		return "", Fail(401, "智邦拒绝登录，请核对账号或在智邦检查验证码要求")
	}
	session := Str(header["session"])
	if session == "" {
		return "", catalogUpstream("智邦登录未返回会话")
	}
	return session, nil
}
