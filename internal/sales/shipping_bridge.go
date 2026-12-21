package sales

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	shippingHealthPath  = "/healthz"
	shippingReadTimeout = 12 * time.Second
)

type shippingSelection struct {
	AddressID      string `json:"address_id"`
	AddressVersion string `json:"address_version"`
}

func (selection *shippingSelection) UnmarshalJSON(data []byte) error {
	if _, err := decodeStrictEnvelopeJSONObject(data); err != nil {
		return err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if len(raw) != 2 {
		return errors.New("shipping_selection: invalid fields")
	}
	var addressID, addressVersion *string
	if err := json.Unmarshal(raw["address_id"], &addressID); err != nil {
		return err
	}
	if err := json.Unmarshal(raw["address_version"], &addressVersion); err != nil {
		return err
	}
	if addressID == nil || addressVersion == nil {
		return errors.New("shipping_selection: null address field")
	}
	selection.AddressID, selection.AddressVersion = *addressID, *addressVersion
	return nil
}

func (selection *shippingSelection) validate() error {
	if selection == nil {
		return nil
	}
	if _, ok := shippingOpaque(selection.AddressID); !ok {
		return Bad("收货地址选择无效，请重新选择")
	}
	if _, ok := shippingOpaque(selection.AddressVersion); !ok {
		return Bad("收货地址选择无效，请重新选择")
	}
	return nil
}

func (selection *shippingSelection) clone() *shippingSelection {
	if selection == nil {
		return nil
	}
	return &shippingSelection{AddressID: selection.AddressID, AddressVersion: selection.AddressVersion}
}

type shippingAddressEntry struct {
	AddressID      string  `json:"address_id"`
	AddressVersion string  `json:"address_version"`
	IsDefault      *bool   `json:"is_default"`
	Recipient      *string `json:"recipient"`
	Mobile         *string `json:"mobile"`
	Phone          *string `json:"phone"`
	Address        *string `json:"address"`
	PostalCode     *string `json:"postal_code"`
}

type shippingFiveFields struct {
	Recipient  *string
	Mobile     *string
	Phone      *string
	Address    *string
	PostalCode *string
}

type contractShippingRead struct {
	AddressRevision string
	ContractVersion string
	Ord             string
	CustomerID      string
	Null            bool
	Fields          shippingFiveFields
}

type shippingCapabilities struct {
	ContractRead  bool
	ReadEnabled   bool
	WriteEnabled  bool
	ModifyEnabled bool
}

type shippingBridgeError struct {
	Kind       string
	Code       string
	HTTPStatus int
	Shape      bool
}

func (failure *shippingBridgeError) Error() string {
	if failure == nil {
		return ""
	}
	switch failure.Kind {
	case "unavailable":
		return "收货地址服务暂不可用"
	case "timeout":
		return "收货地址服务超时"
	case "changed":
		return "收货地址已变化"
	case "conflict":
		return "收货地址核对冲突"
	case "incomplete":
		return "收货地址响应结构不完整"
	case "attempted":
		return "收货地址写入结果待核对"
	case "rejected":
		return "收货地址写入被拒绝"
	default:
		return "暂时无法读取智邦合同收货地址"
	}
}

type shippingClient struct {
	isolatedWriteProof func(context.Context, Object) bool
	app                *App
	catalog            *catalogService
	base               string
	bearer             string
	client             *http.Client
	timeout            time.Duration
}

func shippingLoopbackBase(base string) bool {
	parsed, err := url.Parse(strings.TrimRight(strings.TrimSpace(base), "/"))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil || parsed.Hostname() == "" || parsed.Path != "" || strings.ContainsAny(base, "?#") {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "localhost" {
		return true
	}
	address := net.ParseIP(host)
	return address != nil && address.IsLoopback()
}

func (client *shippingClient) configuredBase() string {
	if client == nil {
		return ""
	}
	base := client.base
	if base == "" && client.catalog != nil {
		if source := client.catalog.current.Load(); source != nil {
			base = source.base
		}
	}
	return strings.TrimRight(strings.TrimSpace(base), "/")
}

func (client *shippingClient) duration() time.Duration {
	if client != nil && client.timeout > 0 {
		return client.timeout
	}
	return shippingReadTimeout
}

func (client *shippingClient) endpoint() (string, string, *http.Client, error) {
	if client == nil {
		return "", "", nil, &shippingBridgeError{Kind: "unavailable", Code: "shipping_address_unavailable"}
	}
	base, bearer, httpClient := client.base, client.bearer, client.client
	if base == "" && client.catalog != nil {
		source := client.catalog.current.Load()
		if source != nil {
			base = source.base
		}
		if bearer == "" {
			bearer = client.catalog.bearer
		}
		if httpClient == nil {
			httpClient = client.catalog.client
		}
	}
	// Production clients may only use the Bridge pinned at startup.
	if client.catalog != nil {
		if base == "" || base != client.catalog.origin || !client.catalog.ContractOriginOK() {
			return "", "", nil, &shippingBridgeError{Kind: "unavailable", Code: "shipping_address_unavailable"}
		}
	} else if !shippingLoopbackBase(base) {
		return "", "", nil, &shippingBridgeError{Kind: "unavailable", Code: "shipping_address_unavailable"}
	}
	if httpClient == nil {
		httpClient = catalogClient()
	}
	return strings.TrimRight(base, "/"), bearer, httpClient, nil
}

func (app *App) shippingClient() *shippingClient {
	if app == nil {
		return nil
	}
	if app.Shipping != nil {
		return app.Shipping
	}
	if service, ok := app.Catalog.(*catalogService); ok {
		app.Shipping = &shippingClient{app: app, catalog: service}
		return app.Shipping
	}
	return nil
}

func shippingInstance(base string) string {
	return strings.TrimRight(strings.TrimSpace(base), "/")
}

func (app *App) shippingInstanceID() (string, error) {
	client := app.shippingClient()
	base, _, _, err := client.endpoint()
	if err != nil {
		return "", err
	}
	return shippingInstance(base), nil
}

func (app *App) shippingConfiguredInstance() string {
	client := app.shippingClient()
	if client == nil {
		return "unknown"
	}
	if base := shippingInstance(client.configuredBase()); base != "" {
		return base
	}
	return "unknown"
}

func (app *App) shippingProgressInstance() string {
	if instance, err := app.shippingInstanceID(); err == nil && instance != "" {
		return instance
	}
	return app.shippingConfiguredInstance()
}

func shippingCanonicalUint(raw string) bool {
	if raw == "" || len(raw) > 20 || (len(raw) > 1 && raw[0] == '0') {
		return false
	}
	for index := 0; index < len(raw); index++ {
		if raw[index] < '0' || raw[index] > '9' {
			return false
		}
	}
	number, err := strconv.ParseUint(raw, 10, 64)
	return err == nil && number > 0
}

func shippingExactUintText(value any) (string, bool) {
	number, ok := value.(json.Number)
	if !ok {
		return "", false
	}
	text := number.String()
	if !shippingCanonicalUint(text) {
		return "", false
	}
	return text, true
}

func shippingScalar(value any) (string, bool) {
	switch item := value.(type) {
	case string:
		return item, true
	case json.Number:
		return item.String(), true
	case int:
		return strconv.Itoa(item), true
	case int64:
		return strconv.FormatInt(item, 10), true
	}
	return "", false
}

func shippingOpaque(value any) (string, bool) {
	text, ok := value.(string)
	if !ok || strings.TrimSpace(text) == "" || len(text) > 1024 || strings.IndexFunc(text, unicode.IsControl) >= 0 {
		return "", false
	}
	return text, true
}

func shippingNullableText(value any) (*string, bool) {
	switch item := value.(type) {
	case nil:
		return nil, true
	case *string:
		if item == nil {
			return nil, true
		}
		value = *item
	case string:
	default:
		return nil, false
	}
	text, ok := value.(string)
	if !ok {
		return nil, false
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil, true
	}
	return &trimmed, true
}

func (fields shippingFiveFields) object() Object {
	return Object{"recipient": fields.Recipient, "mobile": fields.Mobile, "phone": fields.Phone, "address": fields.Address, "postal_code": fields.PostalCode}
}

func (fields shippingFiveFields) completed() bool {
	return fields.Recipient != nil || fields.Mobile != nil || fields.Phone != nil || fields.Address != nil || fields.PostalCode != nil
}

func shippingFiveEqual(left, right shippingFiveFields) bool {
	same := func(a, b *string) bool {
		if a == nil || b == nil {
			return a == nil && b == nil
		}
		return *a == *b
	}
	return same(left.Recipient, right.Recipient) && same(left.Mobile, right.Mobile) && same(left.Phone, right.Phone) && same(left.Address, right.Address) && same(left.PostalCode, right.PostalCode)
}

func shippingShapeError(code string, status int) *shippingBridgeError {
	return &shippingBridgeError{Kind: "incomplete", Code: code, HTTPStatus: status, Shape: true}
}

func (app *App) shippingAPIError(err error, fallback string) *APIError {
	var failure *shippingBridgeError
	if !errors.As(err, &failure) {
		return FailCode(502, "shipping_read_failed", fallback)
	}
	if failure.Code == "shipping_write_unavailable" {
		return FailCode(503, "shipping_write_unavailable", "当前未启用收货地址自动设址，请清除收货地址并留空提交，或在智邦合同修改中补录")
	}
	if failure.Code == "config_error" {
		return FailCode(503, "config_error", "收货地址服务配置不可用或功能尚未启用")
	}
	switch failure.Kind {
	case "unavailable":
		return FailCode(503, "shipping_address_unavailable", "收货地址服务暂不可用或尚未启用")
	case "timeout":
		return FailCode(504, "shipping_address_unavailable", fallback)
	case "changed":
		return FailCode(409, "address_changed", "收货地址已变化，请重新确认或清除收货地址")
	case "incomplete", "conflict":
		return FailCode(502, "shipping_read_failed", fallback)
	default:
		return FailCode(502, "shipping_read_failed", fallback)
	}
}

func (client *shippingClient) envelopeReader(base, bearer string, httpClient *http.Client) ContractEnvelopeReader {
	if catalog := client.catalog; catalog != nil && catalog.bearer == bearer && catalog.client == httpClient {
		if source := catalog.current.Load(); source != nil && source.base == base {
			return catalog
		}
	}
	service := &catalogService{
		app:              client.app,
		client:           httpClient,
		origin:           base,
		bearer:           bearer,
		maxResponseBytes: contractEnvelopeMaxBytes,
	}
	service.switchSource(base)
	return service
}

func (client *shippingClient) shippingEnvelope(ctx context.Context, kind ContractEndpointKind, method, path string, request ContractEnvelopeRequest) (Wire, error) {
	wire := Wire{Endpoint: kind, Method: method, Path: path}
	base, bearer, httpClient, err := client.endpoint()
	if err != nil {
		wire.TransportOutcome = TransportOutcomeUnavailable
		return wire, err
	}
	requestCtx, cancel := context.WithTimeout(ctx, client.duration())
	defer cancel()
	reader := client.envelopeReader(base, bearer, httpClient)
	return reader.ReadEnvelope(requestCtx, ContractEndpoint{Kind: kind, Method: method, Path: path}, request)
}

func shippingWireTimeout(wire Wire, err error) bool {
	return wire.HTTP == http.StatusGatewayTimeout || wire.TransportOutcome == TransportOutcomeTimeout || errors.Is(err, context.DeadlineExceeded)
}

func shippingErrorCode(status int, doc Object) string {
	if doc != nil {
		if raw, present := doc["ok"]; present {
			ok, valid := raw.(bool)
			if !valid {
				return "upstream_error"
			}
			if !ok {
				envelope := Obj(doc["error"])
				if envelope == nil {
					return "upstream_error"
				}
				code, codeOK := envelope["code"].(string)
				message, messageOK := envelope["message"].(string)
				if !codeOK || strings.TrimSpace(code) == "" || !messageOK || strings.TrimSpace(message) == "" {
					return "upstream_error"
				}
				if hint, present := envelope["hint"]; present && hint != nil {
					if _, valid := hint.(string); !valid {
						return "upstream_error"
					}
				}
				return code
			}
		}
	}
	switch status {
	case 400:
		return "bad_request"
	case 404:
		return "not_found"
	case 409:
		return "upstream_uncertain"
	case 422:
		return "invalid"
	case 500:
		return "config_error"
	case 504:
		return "upstream_timeout"
	}
	return "upstream_error"
}

func (client *shippingClient) capabilities(ctx context.Context) (shippingCapabilities, error) {
	wire, err := client.shippingEnvelope(ctx, ContractEndpointShippingHealth, http.MethodGet, shippingHealthPath, ContractEnvelopeRequest{})
	if shippingWireTimeout(wire, err) {
		return shippingCapabilities{}, &shippingBridgeError{Kind: "timeout", Code: "upstream_timeout", HTTPStatus: wire.HTTP}
	}
	if err != nil || wire.TransportOutcome != TransportOutcomeOK || wire.Parsed == nil {
		return shippingCapabilities{}, &shippingBridgeError{Kind: "unavailable", Code: "shipping_address_unavailable", HTTPStatus: wire.HTTP}
	}
	status, doc := wire.HTTP, wire.Parsed
	if doc["ok"] != true {
		return shippingCapabilities{}, &shippingBridgeError{Kind: "unavailable", Code: "shipping_address_unavailable", HTTPStatus: status}
	}
	features := Obj(doc["features"])
	if features == nil {
		return shippingCapabilities{}, &shippingBridgeError{Kind: "unavailable", Code: "shipping_address_unavailable", HTTPStatus: status}
	}
	caps := Obj(features["shipping_addresses"])
	if caps == nil {
		return shippingCapabilities{}, &shippingBridgeError{Kind: "unavailable", Code: "shipping_address_unavailable", HTTPStatus: status}
	}
	read, readOK := caps["read_enabled"].(bool)
	write, writeOK := caps["write_enabled"].(bool)
	if !readOK || !writeOK || !read && write {
		return shippingCapabilities{}, &shippingBridgeError{Kind: "unavailable", Code: "shipping_address_unavailable", HTTPStatus: status}
	}
	write = write && client.isolatedWriteProof != nil && shippingLoopbackBase(client.configuredBase()) && client.isolatedWriteProof(ctx, caps)
	shipping := Obj(Obj(doc["capabilities"])["shipping"])
	modifyWrite := shipping["modify_write"] == true
	addressFeature := caps["address_modify_enabled"] == true
	return shippingCapabilities{ReadEnabled: read, WriteEnabled: write, ContractRead: caps["contract_read_enabled"] == true, ModifyEnabled: modifyWrite && addressFeature}, nil
}

func (client *shippingClient) addresses(ctx context.Context, customerID string) ([]shippingAddressEntry, error) {
	caps, err := client.capabilities(ctx)
	if err != nil {
		return nil, err
	}
	if !caps.ReadEnabled {
		return nil, &shippingBridgeError{Kind: "unavailable", Code: "shipping_address_unavailable"}
	}
	return client.addressesRaw(ctx, customerID)
}

func (client *shippingClient) addressesRaw(ctx context.Context, customerID string) ([]shippingAddressEntry, error) {
	if !shippingCanonicalUint(customerID) {
		return nil, &shippingBridgeError{Kind: "rejected", Code: "bad_request"}
	}
	path := "/v1/customers/" + customerID + "/shipping-addresses"
	wire, err := client.shippingEnvelope(ctx, ContractEndpointShippingList, http.MethodGet, path, ContractEnvelopeRequest{})
	if shippingWireTimeout(wire, err) {
		return nil, &shippingBridgeError{Kind: "timeout", Code: "upstream_timeout", HTTPStatus: wire.HTTP}
	}
	status, doc := wire.HTTP, wire.Parsed
	if doc != nil && (err != nil || wire.TransportOutcome != TransportOutcomeOK || doc["ok"] == false) {
		code := shippingErrorCode(status, doc)
		kind := "upstream_error"
		switch code {
		case "config_error":
			kind = "unavailable"
		case "upstream_timeout":
			kind = "timeout"
		}
		return nil, &shippingBridgeError{Kind: kind, Code: code, HTTPStatus: status}
	}
	if err != nil || wire.TransportOutcome != TransportOutcomeOK || doc == nil {
		return nil, &shippingBridgeError{Kind: "upstream_error", Code: "upstream_error", HTTPStatus: status}
	}
	if doc["ok"] != true {
		return nil, shippingShapeError("upstream_error", status)
	}
	customer, ok := shippingExactUintText(doc["customer_id"])
	if !ok || customer != customerID {
		return nil, shippingShapeError("customer_mismatch", status)
	}
	rawAddresses, ok := doc["addresses"].([]any)
	if !ok {
		return nil, shippingShapeError("upstream_error", status)
	}
	result := make([]shippingAddressEntry, 0, len(rawAddresses))
	seen := map[string]bool{}
	for _, raw := range rawAddresses {
		item := Obj(raw)
		if item == nil || len(item) != 8 {
			return nil, shippingShapeError("upstream_error", status)
		}
		for _, key := range []string{"address_id", "address_version", "is_default", "recipient", "mobile", "phone", "address", "postal_code"} {
			if _, present := item[key]; !present {
				return nil, shippingShapeError("upstream_error", status)
			}
		}
		id, idOK := shippingOpaque(item["address_id"])
		version, versionOK := shippingOpaque(item["address_version"])
		if !idOK || !versionOK || seen[id] {
			return nil, shippingShapeError("upstream_error", status)
		}
		seen[id] = true
		var isDefault *bool
		if item["is_default"] != nil {
			flag, flagOK := item["is_default"].(bool)
			if !flagOK {
				return nil, shippingShapeError("upstream_error", status)
			}
			isDefault = &flag
		}
		recipient, recipientOK := shippingNullableText(item["recipient"])
		mobile, mobileOK := shippingNullableText(item["mobile"])
		phone, phoneOK := shippingNullableText(item["phone"])
		address, addressOK := shippingNullableText(item["address"])
		postal, postalOK := shippingNullableText(item["postal_code"])
		if !recipientOK || !mobileOK || !phoneOK || !addressOK || !postalOK {
			return nil, shippingShapeError("upstream_error", status)
		}
		result = append(result, shippingAddressEntry{AddressID: id, AddressVersion: version, IsDefault: isDefault, Recipient: recipient, Mobile: mobile, Phone: phone, Address: address, PostalCode: postal})
	}
	return result, nil
}

func parseContractShipping(doc Object, expectedOrd, expectedCustomer string, status int) (contractShippingRead, error) {
	if doc == nil || doc["ok"] != true {
		return contractShippingRead{}, shippingShapeError("upstream_error", status)
	}
	ord, ok := shippingExactUintText(doc["ord"])
	if !ok || ord != expectedOrd {
		return contractShippingRead{}, shippingShapeError("contract_identity_mismatch", status)
	}
	customer, ok := shippingExactUintText(doc["customer_id"])
	if !ok || customer != expectedCustomer {
		return contractShippingRead{}, shippingShapeError("customer_mismatch", status)
	}
	raw, present := doc["shipping_address"]
	if !present {
		return contractShippingRead{}, shippingShapeError("incomplete_snapshot", status)
	}
	read := contractShippingRead{Ord: ord, CustomerID: customer}
	read.AddressRevision, _ = shippingOpaque(doc["address_revision"])
	read.ContractVersion, _ = shippingOpaque(doc["contract_version"])
	if raw == nil {
		read.Null = true
		return read, nil
	}
	object := Obj(raw)
	if object == nil || len(object) != 5 {
		return contractShippingRead{}, shippingShapeError("incomplete_snapshot", status)
	}
	for _, key := range []string{"recipient", "mobile", "phone", "address", "postal_code"} {
		if _, present := object[key]; !present {
			return contractShippingRead{}, shippingShapeError("incomplete_snapshot", status)
		}
	}
	recipient, recipientOK := shippingNullableText(object["recipient"])
	mobile, mobileOK := shippingNullableText(object["mobile"])
	phone, phoneOK := shippingNullableText(object["phone"])
	address, addressOK := shippingNullableText(object["address"])
	postal, postalOK := shippingNullableText(object["postal_code"])
	if !recipientOK || !mobileOK || !phoneOK || !addressOK || !postalOK {
		return contractShippingRead{}, shippingShapeError("incomplete_snapshot", status)
	}
	read.Fields = shippingFiveFields{Recipient: recipient, Mobile: mobile, Phone: phone, Address: address, PostalCode: postal}
	return read, nil
}

func (client *shippingClient) contractShippingRaw(ctx context.Context, ord, customerID string) (contractShippingRead, error) {
	if !shippingCanonicalUint(ord) || !shippingCanonicalUint(customerID) {
		return contractShippingRead{}, &shippingBridgeError{Kind: "rejected", Code: "bad_request"}
	}
	path := "/v1/contracts/" + url.PathEscape(ord) + "/shipping-address"
	wire, err := client.shippingEnvelope(ctx, ContractEndpointShippingRead, http.MethodGet, path, ContractEnvelopeRequest{})
	if shippingWireTimeout(wire, err) {
		return contractShippingRead{}, &shippingBridgeError{Kind: "timeout", Code: "upstream_timeout", HTTPStatus: wire.HTTP}
	}
	status, doc := wire.HTTP, wire.Parsed
	if doc == nil {
		if status >= 200 && status < 300 && wire.TransportOutcome == TransportOutcomeDuplicateKey {
			return contractShippingRead{}, shippingShapeError("contract_identity_mismatch", status)
		}
		return contractShippingRead{}, &shippingBridgeError{Kind: "upstream_error", Code: "upstream_error", HTTPStatus: status}
	}
	if err != nil || wire.TransportOutcome != TransportOutcomeOK || doc["ok"] == false {
		code := shippingErrorCode(status, doc)
		kind := "upstream_error"
		switch code {
		case "config_error", "bad_request", "invalid":
			kind = "unavailable"
		case "upstream_timeout":
			kind = "timeout"
		case "not_found":
			return contractShippingRead{}, shippingShapeError("not_found", status)
		}
		return contractShippingRead{}, &shippingBridgeError{Kind: kind, Code: code, HTTPStatus: status}
	}
	return parseContractShipping(doc, ord, customerID, status)
}

func (client *shippingClient) contractShipping(ctx context.Context, ord, customerID string) (contractShippingRead, error) {
	caps, err := client.capabilities(ctx)
	if err != nil {
		return contractShippingRead{}, err
	}
	if !caps.ReadEnabled {
		return contractShippingRead{}, &shippingBridgeError{Kind: "unavailable", Code: "shipping_address_unavailable"}
	}
	return client.contractShippingRaw(ctx, ord, customerID)
}

func shippingWriteBody(customerID, contractVersion string, selection shippingSelection) Object {
	return Object{"customer_id": json.Number(customerID), "address_id": selection.AddressID, "expected_address_version": selection.AddressVersion, "expected_contract_version": contractVersion}
}

func shippingSubmissionBody(requestID, customerID, contractVersion, addressRevision string, replace bool, selection shippingSelection) Object {
	return Object{"request_id": requestID, "customer_id": json.Number(customerID), "expected_contract_version": contractVersion, "expected_address_revision": addressRevision, "replace_existing": replace, "selection": Object{"address_id": selection.AddressID, "expected_address_version": selection.AddressVersion}}
}

func (client *shippingClient) shippingSubmission(ctx context.Context, ord, requestID string) (Object, error) {
	path := "/v1/contracts/" + url.PathEscape(ord) + "/shipping-address-submissions/" + url.PathEscape(requestID)
	wire, err := client.shippingEnvelope(ctx, ContractEndpointShippingWrite, http.MethodGet, path, ContractEnvelopeRequest{})
	if err != nil || wire.HTTP != http.StatusOK || wire.Parsed == nil {
		return nil, &shippingBridgeError{Kind: "attempted", Code: "upstream_uncertain", HTTPStatus: wire.HTTP}
	}
	doc := wire.Parsed
	if doc["schema"] != "contract-address-modify/v1" || doc["ord"] == nil || fmt.Sprint(doc["ord"]) != ord || doc["request_id"] != requestID || doc["retry_allowed"] != false {
		return nil, &shippingBridgeError{Kind: "attempted", Code: "upstream_uncertain", HTTPStatus: wire.HTTP}
	}
	state, _ := doc["state"].(string)
	switch state {
	case "confirmed":
		if doc["ok"] != true && doc["ok"] != nil || doc["confirmed"] != true || doc["attempted"] != true && doc["attempted"] != false {
			return nil, &shippingBridgeError{Kind: "attempted", Code: "upstream_uncertain", HTTPStatus: wire.HTTP}
		}
	case "sending", "unknown":
		if doc["confirmed"] != false {
			return nil, &shippingBridgeError{Kind: "attempted", Code: "upstream_uncertain", HTTPStatus: wire.HTTP}
		}
		return nil, &shippingBridgeError{Kind: "attempted", Code: "upstream_uncertain", HTTPStatus: wire.HTTP}
	default:
		return nil, &shippingBridgeError{Kind: "attempted", Code: "upstream_uncertain", HTTPStatus: wire.HTTP}
	}
	return doc, nil
}

func shippingWriteErrorKind(status int, code string) string {
	switch code {
	case "address_changed":
		return "changed"
	case "address_conflict", "customer_mismatch", "state_conflict":
		return "conflict"
	case "upstream_rejected", "upstream_duplicate", "upstream_uncertain", "readback_mismatch":
		return "attempted"
	case "upstream_timeout":
		return "timeout"
	case "config_error", "bad_request", "invalid", "not_found", "upstream_error":
		return "rejected"
	}
	if status == 504 {
		return "timeout"
	}
	if status >= 500 || status == 409 {
		return "attempted"
	}
	return "rejected"
}

func (client *shippingClient) setContractShipping(ctx context.Context, ord, customerID, contractVersion string, selection shippingSelection, beforeSend func() error) (contractShippingRead, error) {
	caps, err := client.capabilities(ctx)
	if err != nil {
		return contractShippingRead{}, err
	}
	if !caps.ReadEnabled || !caps.WriteEnabled || contractVersion == "" {
		return contractShippingRead{}, &shippingBridgeError{Kind: "unavailable", Code: "shipping_write_unavailable"}
	}
	if !shippingCanonicalUint(ord) || !shippingCanonicalUint(customerID) {
		return contractShippingRead{}, &shippingBridgeError{Kind: "rejected", Code: "bad_request"}
	}
	if beforeSend != nil {
		if err := beforeSend(); err != nil {
			return contractShippingRead{}, err
		}
	}
	// All production writes use the v2.0.19+ submission ledger. The old PUT
	// endpoint is retained by Bridge only for compatibility and rejects the
	// automatic path with state_conflict.
	current, readErr := client.contractShippingRaw(ctx, ord, customerID)
	if readErr != nil || current.ContractVersion == "" || current.AddressRevision == "" {
		if readErr != nil {
			return contractShippingRead{}, readErr
		}
		return contractShippingRead{}, &shippingBridgeError{Kind: "conflict", Code: "state_conflict"}
	}
	requestID := UUID()
	path := "/v1/contracts/" + url.PathEscape(ord) + "/shipping-address-submissions"
	body := shippingSubmissionBody(requestID, customerID, current.ContractVersion, current.AddressRevision, current.Fields.completed(), selection)
	rawBody, marshalErr := marshalContractRequestOnce(ContractEndpointShippingWrite, ContractEnvelopeRequest{Body: body})
	if marshalErr != nil {
		return contractShippingRead{}, &shippingBridgeError{Kind: "rejected", Code: "bad_request"}
	}
	wire, err := client.shippingEnvelope(ctx, ContractEndpointShippingWrite, http.MethodPost, path, ContractEnvelopeRequest{RawBody: rawBody})
	if err != nil || wire.HTTP != http.StatusOK || wire.Parsed == nil {
		return contractShippingRead{}, &shippingBridgeError{Kind: "attempted", Code: "upstream_uncertain", HTTPStatus: wire.HTTP}
	}
	receipt := wire.Parsed
	if receipt["schema"] != "contract-address-modify/v1" || fmt.Sprint(receipt["ord"]) != ord || receipt["request_id"] != requestID || receipt["state"] != "confirmed" || receipt["ok"] != true || receipt["attempted"] != true || receipt["retry_allowed"] != false {
		return contractShippingRead{}, &shippingBridgeError{Kind: "attempted", Code: "upstream_uncertain", HTTPStatus: wire.HTTP}
	}
	if _, ledgerErr := client.shippingSubmission(ctx, ord, requestID); ledgerErr != nil {
		return contractShippingRead{}, ledgerErr
	}
	after, readErr := client.contractShippingRaw(ctx, ord, customerID)
	entries, entriesErr := client.addressesRaw(ctx, customerID)
	var target shippingFiveFields
	for _, entry := range entries {
		if entry.AddressID == selection.AddressID && entry.AddressVersion == selection.AddressVersion {
			target = shippingFieldsOf(entry)
			break
		}
	}
	if readErr != nil || entriesErr != nil || after.Null || !target.completed() || !shippingFiveEqual(after.Fields, target) {
		return contractShippingRead{}, &shippingBridgeError{Kind: "attempted", Code: "readback_mismatch", HTTPStatus: http.StatusBadGateway}
	}
	return after, nil
}

func interpretShippingWrite(wire Wire, err error, ord, customerID string) (contractShippingRead, error) {
	status, doc := wire.HTTP, wire.Parsed
	switch status {
	case http.StatusBadRequest:
		return contractShippingRead{}, &shippingBridgeError{Kind: "rejected", Code: "bad_request", HTTPStatus: status}
	case http.StatusUnprocessableEntity:
		return contractShippingRead{}, &shippingBridgeError{Kind: "rejected", Code: "invalid", HTTPStatus: status}
	case http.StatusConflict:
		code := shippingErrorCode(status, doc)
		switch code {
		case "address_changed", "customer_mismatch", "state_conflict":
		default:
			code = "address_conflict"
		}
		return contractShippingRead{}, &shippingBridgeError{Kind: "conflict", Code: code, HTTPStatus: status}
	case http.StatusUnauthorized:
		return contractShippingRead{}, Fail(401, "智邦会话失效，请重新登录")
	case http.StatusForbidden:
		return contractShippingRead{}, Fail(403, "智邦拒绝写入合同收货地址")
	}
	if shippingWireTimeout(wire, err) {
		return contractShippingRead{}, &shippingBridgeError{Kind: "timeout", Code: "upstream_timeout", HTTPStatus: wire.HTTP}
	}
	if doc == nil {
		if wire.TransportOutcome == TransportOutcomeDuplicateKey || wire.TransportOutcome == TransportOutcomeInvalidUTF8 {
			return contractShippingRead{}, shippingShapeError("contract_identity_mismatch", status)
		}
		if status >= 500 || status < 400 {
			return contractShippingRead{}, &shippingBridgeError{Kind: "attempted", Code: "upstream_uncertain", HTTPStatus: status}
		}
		return contractShippingRead{}, &shippingBridgeError{Kind: "rejected", Code: "bad_request", HTTPStatus: status}
	}
	if err != nil || wire.TransportOutcome != TransportOutcomeOK || doc["ok"] == false {
		code := shippingErrorCode(status, doc)
		kind := shippingWriteErrorKind(status, code)
		return contractShippingRead{}, &shippingBridgeError{Kind: kind, Code: code, HTTPStatus: status}
	}
	return parseContractShipping(doc, ord, customerID, status)
}
