package sales

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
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
	shippingListToken     string
	fields                map[string]string
	ttl, timeout, backoff time.Duration
	settings              sync.RWMutex
	current               atomic.Pointer[catalogSource]
	generation            atomic.Uint64
	maxResponseBytes      int64
	envelopeAudit         func(event string, data Object)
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
	// Record every Bridge call, including GETs and detail-field writes.  The
	// endpoint is reduced to its path (never query parameters or credentials),
	// and the response body is deliberately excluded to avoid leaking business
	// data.  This is the single instrumentation point for success, HTTP/business
	// errors, timeouts, and transport failures.
	endpoint, _, _ := strings.Cut(path, "?")
	data := Object{"order_id": ctx.Value(auditOrderKey{}), "request_id": ctx.Value(auditRequestKey{}), "method": method, "endpoint": endpoint, "http_status": nil, "erp_code": nil, "result": "received", "elapsed_ms": time.Since(started).Milliseconds()}
	if status != 0 {
		data["http_status"] = status
	}
	if err != nil {
		// Error text can contain upstream paths or response fragments; logs keep
		// only a stable category and never echo the message/token/business data.
		data["result"] = "error"
		if ctx.Err() != nil || strings.Contains(strings.ToLower(err.Error()), "timeout") || strings.Contains(strings.ToLower(err.Error()), "超时") {
			data["result"] = "timeout"
		}
	} else if code, ok := catalogInteger(doc["Code"]); ok {
		data["erp_code"] = code
	} else if code, ok := catalogInteger(Obj(doc["header"])["status"]); ok {
		data["erp_code"] = code
	} else if doc != nil && doc["ok"] == false {
		data["result"] = "bridge_error"
	} else {
		data["result"] = "ok"
	}
	Audit("zhibang.response", data)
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
	if service.app.Mode == "demo" && method == http.MethodGet {
		if page, ok := catalogDemoRaw(path); ok {
			return Object{"data": page, "raw": page}, nil
		}
	}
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

const (
	contractEnvelopeMaxBytes = 8 << 20
	contractJSONMaxDepth     = 128
)

var (
	errEnvelopeInvalidUTF8  = errors.New("invalid UTF-8 response")
	errEnvelopeInvalidJSON  = errors.New("invalid JSON document")
	errEnvelopeTruncated    = errors.New("truncated JSON document")
	errEnvelopeDuplicateKey = errors.New("duplicate JSON key")
	errEnvelopeNestedJSON   = errors.New("invalid nested JSON")
)

func contractSHA256Hex(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func sanitizeEnvelopeMessage(raw string) string {
	cleaned := []rune(strings.Map(func(char rune) rune {
		if unicode.IsControl(char) {
			return -1
		}
		return char
	}, raw))
	return string(cleaned[:min(200, len(cleaned))])
}

func validContractEndpointKind(kind ContractEndpointKind) bool {
	switch kind {
	case ContractEndpointList, ContractEndpointAdd, ContractEndpointDetail, ContractEndpointDetailPatch,
		ContractEndpointShippingHealth, ContractEndpointShippingList, ContractEndpointShippingRead, ContractEndpointShippingWrite:
		return true
	default:
		return false
	}
}

func isTruncatedJSONErr(err error) bool {
	if err == nil {
		return false
	}
	text := err.Error()
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		strings.Contains(text, "unexpected EOF") || strings.Contains(text, "unexpected end of JSON input")
}

func decodeStrictJSONValue(decoder *json.Decoder, depth int) (any, error) {
	if depth > contractJSONMaxDepth {
		return nil, errEnvelopeInvalidJSON
	}
	token, err := decoder.Token()
	if err != nil {
		if isTruncatedJSONErr(err) {
			return nil, errEnvelopeTruncated
		}
		return nil, errEnvelopeInvalidJSON
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return token, nil
	}
	switch delim {
	case '{':
		obj := Object{}
		for decoder.More() {
			keyToken, keyErr := decoder.Token()
			if keyErr != nil {
				if isTruncatedJSONErr(keyErr) {
					return nil, errEnvelopeTruncated
				}
				return nil, errEnvelopeInvalidJSON
			}
			key, valid := keyToken.(string)
			if !valid {
				return nil, errEnvelopeInvalidJSON
			}
			if _, exists := obj[key]; exists {
				return nil, fmt.Errorf("%w: %s", errEnvelopeDuplicateKey, key)
			}
			value, valErr := decodeStrictJSONValue(decoder, depth+1)
			if valErr != nil {
				return nil, valErr
			}
			obj[key] = value
		}
		endToken, endErr := decoder.Token()
		if endErr != nil {
			if isTruncatedJSONErr(endErr) {
				return nil, errEnvelopeTruncated
			}
			return nil, errEnvelopeInvalidJSON
		}
		if endToken != json.Delim('}') {
			return nil, errEnvelopeInvalidJSON
		}
		return obj, nil
	case '[':
		items := []any{}
		for decoder.More() {
			value, valErr := decodeStrictJSONValue(decoder, depth+1)
			if valErr != nil {
				return nil, valErr
			}
			items = append(items, value)
		}
		endToken, endErr := decoder.Token()
		if endErr != nil {
			if isTruncatedJSONErr(endErr) {
				return nil, errEnvelopeTruncated
			}
			return nil, errEnvelopeInvalidJSON
		}
		if endToken != json.Delim(']') {
			return nil, errEnvelopeInvalidJSON
		}
		return items, nil
	default:
		return nil, errEnvelopeInvalidJSON
	}
}

func decodeStrictJSON(raw []byte) (any, error) {
	if !utf8.Valid(raw) {
		return nil, errEnvelopeInvalidUTF8
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errEnvelopeInvalidJSON
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	value, err := decodeStrictJSONValue(decoder, 0)
	if err != nil {
		return nil, err
	}
	if _, trailingErr := decoder.Token(); !errors.Is(trailingErr, io.EOF) {
		return nil, errEnvelopeInvalidJSON
	}
	return value, nil
}

func decodeStrictEnvelopeJSONObject(raw []byte) (Object, error) {
	value, err := decodeStrictJSON(raw)
	if err != nil {
		return nil, err
	}
	obj, ok := value.(Object)
	if !ok || obj == nil {
		return nil, errEnvelopeInvalidJSON
	}
	return obj, nil
}

func isPositiveDecimalDigits(text string) bool {
	if text == "" || text[0] == '0' {
		return false
	}
	for idx := 0; idx < len(text); idx++ {
		if text[idx] < '0' || text[idx] > '9' {
			return false
		}
	}
	return true
}

func looksLikeJSONContainer(text string) bool {
	trimmed := strings.TrimSpace(text)
	return strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")
}

func decodeStrictNestedJSON(text string, requireObject, requireArray bool) (any, error) {
	parsed, err := decodeStrictJSON([]byte(text))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errEnvelopeNestedJSON, err)
	}
	if requireObject {
		if _, ok := parsed.(Object); !ok {
			return nil, fmt.Errorf("%w: expected JSON object", errEnvelopeNestedJSON)
		}
	}
	if requireArray {
		if _, ok := parsed.([]any); !ok {
			return nil, fmt.Errorf("%w: expected JSON array", errEnvelopeNestedJSON)
		}
	}
	return parsed, nil
}

func validateContractNestedJSON(kind ContractEndpointKind, doc Object) (map[string]any, error) {
	nested := map[string]any{}
	checkNestedObject := func(container Object, key, path string, allowEmpty, allowPlainText, strictType bool) (Object, error) {
		raw, exists := container[key]
		if !exists || raw == nil {
			return nil, nil
		}
		if obj, ok := raw.(Object); ok {
			return obj, nil
		}
		if text, ok := raw.(string); ok {
			trimmed := strings.TrimSpace(text)
			if trimmed == "" && allowEmpty {
				return nil, nil
			}
			if allowPlainText && !looksLikeJSONContainer(trimmed) {
				return nil, nil
			}
			parsed, err := decodeStrictNestedJSON(text, true, false)
			if err != nil {
				return nil, fmt.Errorf("%w (%s): %w", errEnvelopeNestedJSON, path, err)
			}
			nested[path] = parsed
			return parsed.(Object), nil
		}
		if strictType {
			return nil, fmt.Errorf("%w (%s): expected object or JSON string", errEnvelopeNestedJSON, path)
		}
		return nil, nil
	}
	checkNestedArray := func(container Object, key, path string, strictType bool) error {
		raw, exists := container[key]
		if !exists || raw == nil {
			return nil
		}
		if _, ok := raw.([]any); ok {
			return nil
		}
		if text, ok := raw.(string); ok {
			parsed, err := decodeStrictNestedJSON(text, false, true)
			if err != nil {
				return fmt.Errorf("%w (%s): %w", errEnvelopeNestedJSON, path, err)
			}
			nested[path] = parsed
			return nil
		}
		if strictType {
			return fmt.Errorf("%w (%s): expected array or JSON string", errEnvelopeNestedJSON, path)
		}
		return nil
	}

	switch kind {
	case ContractEndpointAdd, ContractEndpointDetail:
		bizCode, hasBizCode := catalogInteger(doc["Code"])
		bizError := hasBizCode && bizCode != 200
		var dataObj Object
		rawData, hasData := doc["Data"]
		if hasData && rawData != nil {
			switch typed := rawData.(type) {
			case Object:
				dataObj = typed
			case string:
				trimmed := strings.TrimSpace(typed)
				switch {
				case trimmed == "" && (kind == ContractEndpointAdd || bizError):
				case bizError && !looksLikeJSONContainer(trimmed):
				case kind == ContractEndpointAdd && !bizError && isPositiveDecimalDigits(trimmed):
				case bizError && strings.HasPrefix(trimmed, "["):
					if _, err := decodeStrictNestedJSON(typed, false, true); err != nil {
						return nil, fmt.Errorf("%w (Data): %w", errEnvelopeNestedJSON, err)
					}
				default:
					parsed, err := decodeStrictNestedJSON(typed, true, false)
					if err != nil {
						return nil, fmt.Errorf("%w (Data): %w", errEnvelopeNestedJSON, err)
					}
					nested["Data"] = parsed
					dataObj = parsed.(Object)
				}
			case json.Number:
				if kind != ContractEndpointAdd || !isPositiveDecimalDigits(strings.TrimSpace(typed.String())) {
					return nil, fmt.Errorf("%w (Data): unexpected numeric Data", errEnvelopeNestedJSON)
				}
			default:
				if !bizError {
					return nil, fmt.Errorf("%w (Data): expected object or JSON string", errEnvelopeNestedJSON)
				}
			}
		}
		if dataObj != nil {
			_, hasLower := dataObj["contractlist"]
			_, hasCamel := dataObj["contractList"]
			if hasLower && hasCamel {
				return nil, fmt.Errorf("%w (Data.contractlist): conflicting list aliases", errEnvelopeNestedJSON)
			}
			if hasLower {
				if err := checkNestedArray(dataObj, "contractlist", "Data.contractlist", !bizError); err != nil {
					return nil, err
				}
			}
			if hasCamel {
				if err := checkNestedArray(dataObj, "contractList", "Data.contractList", !bizError); err != nil {
					return nil, err
				}
			}
		}
	case ContractEndpointList:
		listCode, hasListCode := catalogInteger(doc["Code"])
		headerStatus, hasHeaderStatus := catalogInteger(Obj(doc["header"])["status"])
		listError := (hasListCode && listCode == 400) || (hasHeaderStatus && headerStatus != 0)
		envelopes := []struct {
			obj  Object
			path string
		}{{doc, ""}}
		for _, key := range []string{"body", "data", "Data"} {
			child, err := checkNestedObject(doc, key, key, listError, listError, !listError)
			if err != nil {
				return nil, err
			}
			if child != nil {
				envelopes = append(envelopes, struct {
					obj  Object
					path string
				}{child, key})
			}
		}
		tableCount := 0
		for _, envelope := range envelopes {
			prefix := envelope.path
			if prefix != "" {
				prefix += "."
			}
			sourceObj, err := checkNestedObject(envelope.obj, "source", prefix+"source", listError, listError, !listError)
			if err != nil {
				return nil, err
			}
			if sourceObj == nil {
				continue
			}
			tableObj, err := checkNestedObject(sourceObj, "table", prefix+"source.table", listError, listError, !listError)
			if err != nil {
				return nil, err
			}
			if tableObj == nil {
				continue
			}
			tableCount++
			if tableCount > 1 {
				return nil, fmt.Errorf("%w (%ssource.table): conflicting table envelopes", errEnvelopeNestedJSON, prefix)
			}
			if err := checkNestedArray(tableObj, "cols", prefix+"source.table.cols", !listError); err != nil {
				return nil, err
			}
			if err := checkNestedArray(tableObj, "rows", prefix+"source.table.rows", !listError); err != nil {
				return nil, err
			}
		}
	case ContractEndpointDetailPatch:
		for _, key := range []string{"report", "detail", "data"} {
			child, err := checkNestedObject(doc, key, key, false, false, key == "report")
			if err != nil {
				return nil, err
			}
			if key == "report" && child != nil {
				if _, err := checkNestedObject(child, "detail", "report.detail", false, false, true); err != nil {
					return nil, err
				}
				if err := checkNestedArray(child, "rows", "report.rows", true); err != nil {
					return nil, err
				}
			}
		}
	case ContractEndpointShippingHealth, ContractEndpointShippingList, ContractEndpointShippingRead, ContractEndpointShippingWrite:
		for _, key := range []string{"features", "shipping_addresses", "addresses", "shipping_address", "error"} {
			if raw, exists := doc[key]; exists {
				if _, isString := raw.(string); isString {
					return nil, fmt.Errorf("%w (%s): structured field returned as string", errEnvelopeNestedJSON, key)
				}
			}
		}
	}
	if len(nested) == 0 {
		return nil, nil
	}
	return nested, nil
}

func marshalContractRequestOnce(kind ContractEndpointKind, request ContractEnvelopeRequest) ([]byte, error) {
	if len(request.RawBody) > 0 {
		raw := bytes.Clone(request.RawBody)
		doc, err := decodeStrictEnvelopeJSONObject(raw)
		if err != nil {
			return nil, Bad("智邦请求报文格式无效")
		}
		if kind == ContractEndpointAdd {
			if listText, isText := doc["contractList"].(string); isText {
				if _, nestedErr := decodeStrictNestedJSON(listText, false, true); nestedErr != nil {
					return nil, Bad("合同明细 JSON 文本格式无效")
				}
			} else if request.ContractListJSONText {
				return nil, Bad("合同明细未按字符串形态编码")
			}
		}
		return raw, nil
	}
	if request.Body == nil {
		return nil, nil
	}
	bodyToSend := request.Body
	if kind == ContractEndpointAdd {
		cloned := maps.Clone(request.Body)
		if listText, isText := cloned["contractList"].(string); isText {
			if _, nestedErr := decodeStrictNestedJSON(listText, false, true); nestedErr != nil {
				return nil, Bad("合同明细 JSON 文本格式无效")
			}
		} else if request.ContractListJSONText {
			rawList, exists := cloned["contractList"]
			if !exists || rawList == nil {
				return nil, Bad("合同明细为空")
			}
			encodedList, marshalErr := json.Marshal(rawList)
			if marshalErr != nil {
				return nil, Bad("合同明细格式无效")
			}
			if _, nestedErr := decodeStrictNestedJSON(string(encodedList), false, true); nestedErr != nil {
				return nil, Bad("合同明细 JSON 文本格式无效")
			}
			cloned["contractList"] = string(encodedList)
		}
		bodyToSend = cloned
	}
	encoded, err := json.Marshal(bodyToSend)
	if err != nil {
		return nil, Bad("智邦请求格式无效")
	}
	if _, err := decodeStrictEnvelopeJSONObject(encoded); err != nil {
		return nil, Bad("智邦请求格式无效")
	}
	return encoded, nil
}

func (service *catalogService) emitEnvelopeAudit(ctx context.Context, endpoint ContractEndpoint, wire Wire, started time.Time) {
	cleanPath, _, _ := strings.Cut(endpoint.Path, "?")
	orderID := any(endpoint.OrderID)
	if endpoint.OrderID == "" {
		orderID = ctx.Value(auditOrderKey{})
	}
	data := Object{
		"order_id":          orderID,
		"endpoint_kind":     string(endpoint.Kind),
		"endpoint":          cleanPath,
		"method":            endpoint.Method,
		"http_status":       nil,
		"erp_code":          nil,
		"transport_outcome": string(wire.TransportOutcome),
		"truncated":         wire.Truncated,
		"request_digest":    wire.RequestDigest,
		"raw_digest":        wire.RawDigest,
		"elapsed_ms":        time.Since(started).Milliseconds(),
	}
	if wire.HTTP != 0 {
		data["http_status"] = wire.HTTP
	}
	if wire.Parsed != nil {
		if code, ok := catalogInteger(wire.Parsed["Code"]); ok {
			data["erp_code"] = code
		} else if code, ok := catalogInteger(Obj(wire.Parsed["header"])["status"]); ok {
			data["erp_code"] = code
		}
	}
	if wire.ErrCode != "" {
		data["err_code"] = wire.ErrCode
	}
	if service.envelopeAudit != nil {
		service.envelopeAudit("zhibang.contract_envelope", data)
		return
	}
	Audit("zhibang.contract_envelope", data)
}

func (service *catalogService) ReadEnvelope(ctx context.Context, endpoint ContractEndpoint, request ContractEnvelopeRequest) (Wire, error) {
	started := time.Now()
	cleanPath, _, _ := strings.Cut(endpoint.Path, "?")
	wire := Wire{
		Endpoint: endpoint.Kind,
		Method:   endpoint.Method,
		Path:     cleanPath,
	}
	finish := func(outcome TransportOutcome, err error) (Wire, error) {
		wire.TransportOutcome = outcome
		service.emitEnvelopeAudit(ctx, endpoint, wire, started)
		return wire, err
	}
	if !validContractEndpointKind(endpoint.Kind) ||
		(endpoint.Method != http.MethodGet && endpoint.Method != http.MethodPost && endpoint.Method != http.MethodPut) ||
		!strings.HasPrefix(endpoint.Path, "/") ||
		strings.IndexFunc(endpoint.Path, unicode.IsControl) >= 0 {
		return finish(TransportOutcomeBadRequest, Bad("智邦合同接口请求无效"))
	}
	if endpoint.Token != "" && !catalogPrintable(endpoint.Token) {
		return finish(TransportOutcomeBadRequest, catalogUpstream("智邦会话格式无效"))
	}
	if endpoint.Method == http.MethodGet && (request.Body != nil || len(request.RawBody) > 0) {
		return finish(TransportOutcomeBadRequest, Bad("GET 请求不允许携带报文体"))
	}
	sentBytes, prepErr := marshalContractRequestOnce(endpoint.Kind, request)
	if prepErr != nil {
		return finish(TransportOutcomeBadRequest, prepErr)
	}
	wire.RequestDigest = contractSHA256Hex(sentBytes)

	source := service.current.Load()
	if source == nil || source.base == "" {
		return finish(TransportOutcomeUnavailable, catalogUnavailable())
	}
	if service.origin == "" || source.base != service.origin {
		return finish(TransportOutcomeSourceChanged, catalogChanged())
	}

	timeout := 12 * time.Second
	if endpoint.Kind == ContractEndpointDetailPatch || strings.HasSuffix(endpoint.Path, "/detail-fields") {
		timeout = 30 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var payload io.Reader
	if len(sentBytes) > 0 {
		payload = bytes.NewReader(sentBytes)
	}
	req, reqErr := http.NewRequestWithContext(reqCtx, endpoint.Method, source.base+endpoint.Path, payload)
	if reqErr != nil {
		return finish(TransportOutcomeBadRequest, Bad("智邦地址无效"))
	}
	if len(sentBytes) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if endpoint.Token != "" {
		req.Header.Set("ZBAPI-Token", endpoint.Token)
	}
	bearer := service.bearer
	if endpoint.Kind == ContractEndpointShippingList && service.shippingListToken != "" {
		id, ok := strings.CutPrefix(endpoint.Path, "/v1/customers/")
		id, suffix := strings.CutSuffix(id, "/shipping-addresses")
		if endpoint.Method != http.MethodGet || !ok || !suffix || !shippingCanonicalUint(id) {
			return finish(TransportOutcomeUnavailable, catalogUnavailable())
		}
		bearer = service.shippingListToken
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}

	submission := strings.HasSuffix(endpoint.Path, "/detail-submissions") || strings.HasSuffix(endpoint.Path, "/completion-submissions")
	if submission {
		if service.bearer == "" {
			return finish(TransportOutcomeUnavailable, catalogUnavailable())
		}
		req.Header.Set("Cache-Control", "no-store")
	}
	response, doErr := service.client.Do(req)
	if doErr != nil {
		if errors.Is(doErr, context.DeadlineExceeded) || errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
			return finish(TransportOutcomeTimeout, catalogUpstream("无法连接智邦、查询超时或响应超限"))
		}
		var netErr net.Error
		if errors.As(doErr, &netErr) && netErr.Timeout() {
			return finish(TransportOutcomeTimeout, catalogUpstream("无法连接智邦、查询超时或响应超限"))
		}
		return finish(TransportOutcomeNetworkError, catalogUpstream("无法连接智邦、查询超时或响应超限"))
	}
	defer response.Body.Close()

	wire.HTTP = response.StatusCode
	if submission && (len(response.Header.Values("Cache-Control")) != 1 || response.Header.Get("Cache-Control") != "no-store") {
		return finish(TransportOutcomeUnavailable, catalogUnavailable())
	}
	limit := service.maxResponseBytes
	if limit <= 0 {
		limit = contractEnvelopeMaxBytes
	}
	data, readErr := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if len(data) > 0 {
		capped := data
		if int64(len(capped)) > limit {
			capped = data[:limit]
		}
		wire.RawDigest = contractSHA256Hex(capped)
	}
	if readErr != nil {
		if errors.Is(readErr, io.ErrUnexpectedEOF) {
			wire.Truncated = true
			wire.Raw = data
			return finish(TransportOutcomeTruncated, catalogUpstream("智邦响应体读取被截断"))
		}
		if errors.Is(readErr, context.DeadlineExceeded) || errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
			wire.Truncated = len(data) > 0
			wire.Raw = data
			return finish(TransportOutcomeTimeout, catalogUpstream("无法连接智邦、查询超时或响应超限"))
		}
		var netErr net.Error
		if errors.As(readErr, &netErr) && netErr.Timeout() {
			wire.Truncated = len(data) > 0
			wire.Raw = data
			return finish(TransportOutcomeTimeout, catalogUpstream("无法连接智邦、查询超时或响应超限"))
		}
		wire.Truncated = true
		wire.Raw = data
		return finish(TransportOutcomeTruncated, catalogUpstream("智邦响应体读取中断"))
	}
	if int64(len(data)) > limit {
		wire.Truncated = true
		return finish(TransportOutcomeSizeExceeded, catalogUpstream("智邦响应超出大小限制"))
	}
	if !response.Uncompressed && response.ContentLength >= 0 && int64(len(data)) != response.ContentLength {
		wire.Truncated = true
		wire.Raw = data
		return finish(TransportOutcomeTruncated, catalogUpstream("智邦响应长度与 Content-Length 不一致，报文已截断"))
	}
	wire.Raw = data

	if service.current.Load() != source || service.origin == "" || source.base != service.origin {
		return finish(TransportOutcomeSourceChanged, catalogChanged())
	}

	status := wire.HTTP
	if len(data) == 0 {
		if status == http.StatusUnauthorized {
			return finish(TransportOutcomeUnauthorized, Fail(401, "智邦拒绝请求"))
		}
		if status == http.StatusForbidden {
			return finish(TransportOutcomeForbidden, Fail(403, "智邦拒绝请求"))
		}
		if status < 200 || status >= 300 {
			return finish(TransportOutcomeHTTPStatus, catalogUpstream("智邦返回 HTTP 错误"))
		}
		return finish(TransportOutcomeInvalidJSON, catalogUpstream("智邦返回空报文"))
	}

	if !utf8.Valid(data) {
		return finish(TransportOutcomeInvalidUTF8, catalogUpstream("智邦返回报文不是有效的 UTF-8"))
	}

	doc, parseErr := decodeStrictEnvelopeJSONObject(data)
	if parseErr != nil {
		if errors.Is(parseErr, errEnvelopeDuplicateKey) {
			wire.ErrCode = "duplicate_key"
			wire.ErrMessage = sanitizeEnvelopeMessage(parseErr.Error())
			return finish(TransportOutcomeDuplicateKey, catalogUpstream("智邦返回报文存在重复 JSON 键"))
		}
		if errors.Is(parseErr, errEnvelopeTruncated) {
			wire.Truncated = true
			return finish(TransportOutcomeTruncated, catalogUpstream("智邦返回 JSON 报文被截断"))
		}
		if status == http.StatusUnauthorized {
			return finish(TransportOutcomeUnauthorized, Fail(401, "智邦拒绝请求"))
		}
		if status == http.StatusForbidden {
			return finish(TransportOutcomeForbidden, Fail(403, "智邦拒绝请求"))
		}
		if status < 200 || status >= 300 {
			return finish(TransportOutcomeHTTPStatus, catalogUpstream("智邦返回 HTTP 错误"))
		}
		return finish(TransportOutcomeInvalidJSON, catalogUpstream("智邦返回不是有效的单一 JSON 对象"))
	}

	nested, nestedErr := validateContractNestedJSON(endpoint.Kind, doc)
	if nestedErr != nil {
		if errors.Is(nestedErr, errEnvelopeDuplicateKey) {
			wire.ErrCode = "duplicate_key"
			wire.ErrMessage = sanitizeEnvelopeMessage(nestedErr.Error())
			return finish(TransportOutcomeDuplicateKey, catalogUpstream("智邦返回报文的嵌套 JSON 存在重复键"))
		}
		wire.ErrCode = "nested_json_invalid"
		wire.ErrMessage = sanitizeEnvelopeMessage(nestedErr.Error())
		return finish(TransportOutcomeNestedJSONInvalid, catalogUpstream("智邦返回报文的嵌套 JSON 无效或存在重复键"))
	}

	if okVal, present := doc["ok"]; present && okVal == false {
		problem := Obj(doc["error"])
		wire.Parsed = doc
		wire.NestedParsed = nested
		wire.ErrCode = sanitizeEnvelopeMessage(Str(problem["code"]))
		wire.ErrMessage = sanitizeEnvelopeMessage(Str(problem["message"]))
		if wire.ErrCode == "unauthorized" || status == http.StatusUnauthorized {
			return finish(TransportOutcomeUnauthorized, catalogEnvelope(problem))
		}
		if status == http.StatusForbidden {
			return finish(TransportOutcomeForbidden, catalogEnvelope(problem))
		}
		return finish(TransportOutcomeBridgeError, catalogEnvelope(problem))
	}
	if status == http.StatusUnauthorized {
		wire.Parsed = doc
		wire.NestedParsed = nested
		return finish(TransportOutcomeUnauthorized, Fail(401, "智邦拒绝请求"))
	}
	if status == http.StatusForbidden {
		wire.Parsed = doc
		wire.NestedParsed = nested
		return finish(TransportOutcomeForbidden, Fail(403, "智邦拒绝请求"))
	}
	if status < 200 || status >= 300 {
		wire.Parsed = doc
		wire.NestedParsed = nested
		return finish(TransportOutcomeHTTPStatus, catalogUpstream("智邦返回 HTTP 错误"))
	}

	wire.Parsed = doc
	wire.NestedParsed = nested
	return finish(TransportOutcomeOK, nil)
}
