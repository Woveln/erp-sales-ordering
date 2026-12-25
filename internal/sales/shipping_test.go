package sales

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func shippingText(value string) *string {
	return &value
}

// Bridge 实测地址 ID 为 sa_ 加 43 位 base64url 字符，版本为 v1_ 加 43 位。
func shippingTestOpaque(prefix string, seed int) string {
	return prefix + fmt.Sprintf("A_%041d", seed)
}

func shippingAddressFixture() shippingAddressEntry {
	return shippingAddressEntry{
		AddressID:      shippingTestOpaque("sa_", 1),
		AddressVersion: shippingTestOpaque("v1_", 2),
		Recipient:      shippingText("合成收件人"),
		Mobile:         shippingText("13800000000"),
		Phone:          shippingText("021-00000000"),
		Address:        shippingText("合成示例路 1 号"),
		PostalCode:     shippingText("310000"),
	}
}

func shippingFieldsFromAddress(entry shippingAddressEntry) shippingFiveFields {
	return shippingFiveFields{
		Recipient: entry.Recipient, Mobile: entry.Mobile, Phone: entry.Phone,
		Address: entry.Address, PostalCode: entry.PostalCode,
	}
}

type shippingBridgeState struct {
	Present          bool
	Fields           shippingFiveFields
	MissingKey       string
	CustomerOverride string
	OrdOverride      string
	Raw              string
}

type shippingPutFail struct {
	Status      int
	Code        string
	Message     string
	Raw         string
	Commit      bool
	ThenState   *shippingBridgeState
	ReadbackBad bool
}

type shippingFakeBridge struct {
	t      *testing.T
	server *httptest.Server

	mu                    sync.Mutex
	addresses             map[string][]shippingAddressEntry
	contractCustomer      string
	readEnabled           bool
	writeEnabled          bool
	healthStatus          int
	healthRaw             string
	healthDelay           time.Duration
	listStatus            int
	listCode              string
	listRaw               string
	listCustomer          any
	state                 shippingBridgeState
	putFail               *shippingPutFail
	putDelay              time.Duration
	healthCalls           int
	listCalls             int
	getCalls              int
	putCalls              int
	postCalls             int
	manualWrite           bool
	modifyWrite           bool
	submissionLedgerState string
	upstreamSubmits       int
	lastListPath          string
	lastGetPath           string
	lastPutPath           string
	lastPutBody           Object
	lastContractReadCount int
	submissions           map[string]Object
	submissionState       string
	getStatus             int
	getCode               string
	afterGet              func()
	afterList             func()
	beforePut             func()
	afterPut              func()
}

func newShippingFakeBridge(t *testing.T) *shippingFakeBridge {
	t.Helper()
	bridge := &shippingFakeBridge{
		t:                t,
		addresses:        map[string][]shippingAddressEntry{"7": {shippingAddressFixture()}},
		contractCustomer: "7",
		submissions:      map[string]Object{},
		readEnabled:      true,
		writeEnabled:     true,
		modifyWrite:      true,
	}
	bridge.server = httptest.NewServer(http.HandlerFunc(bridge.serveHTTP))
	t.Cleanup(bridge.server.Close)
	return bridge
}

func (bridge *shippingFakeBridge) writeJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(value)
}

func (bridge *shippingFakeBridge) writeRaw(writer http.ResponseWriter, status int, raw string) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	_, _ = io.WriteString(writer, raw)
}

func (bridge *shippingFakeBridge) writeError(writer http.ResponseWriter, status int, code, message string) {
	bridge.writeJSON(writer, status, Object{
		"ok": false,
		"error": Object{
			"code": code, "message": message, "hint": "仅本地合成模拟",
		},
	})
}

func (bridge *shippingFakeBridge) wait(ctx context.Context, delay time.Duration) bool {
	if delay <= 0 {
		return true
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (bridge *shippingFakeBridge) contractDocument(ord, customer string, state shippingBridgeState) Object {
	var address any
	if state.Present {
		object := Object{}
		values := map[string]*string{
			"recipient": state.Fields.Recipient, "mobile": state.Fields.Mobile, "phone": state.Fields.Phone,
			"address": state.Fields.Address, "postal_code": state.Fields.PostalCode,
		}
		for _, key := range []string{"recipient", "mobile", "phone", "address", "postal_code"} {
			if key == state.MissingKey {
				continue
			}
			object[key] = values[key]
		}
		address = object
	}
	return Object{
		"ok": true, "ord": json.Number(ord), "customer_id": json.Number(customer),
		"contract_version": fmt.Sprintf("fixture-%t", state.Present),
		"address_revision": storeHash(address),
		"shipping_address": address,
	}
}

func (bridge *shippingFakeBridge) serveHTTP(writer http.ResponseWriter, req *http.Request) {
	if req.URL.Path == "/v1/contracts/capabilities" {
		bridge.mu.Lock()
		manual := bridge.manualWrite
		bridge.mu.Unlock()
		bridge.writeJSON(writer, 200, Object{"shipping": Object{"read": true, "list": true, "manual_write": manual}})
		return
	}
	if req.URL.Path == "/healthz" {
		bridge.mu.Lock()
		bridge.healthCalls++
		status, raw, delay := bridge.healthStatus, bridge.healthRaw, bridge.healthDelay
		read, write, modifyWrite := bridge.readEnabled, bridge.writeEnabled, bridge.modifyWrite
		bridge.mu.Unlock()
		if !bridge.wait(req.Context(), delay) {
			return
		}
		if status != 0 {
			if raw != "" {
				bridge.writeRaw(writer, status, raw)
			} else {
				bridge.writeError(writer, status, "config_error", "模拟健康检查失败")
			}
			return
		}
		if raw != "" {
			bridge.writeRaw(writer, 200, raw)
			return
		}
		bridge.writeJSON(writer, 200, Object{
			"ok": true, "service": "zhibang-bridge",
			"features":     Object{"shipping_addresses": Object{"read_enabled": read, "write_enabled": write, "contract_read_enabled": true, "address_modify_enabled": true}},
			"capabilities": Object{"shipping": Object{"modify_write": modifyWrite}},
		})
		return
	}
	parts := strings.Split(strings.Trim(req.URL.Path, "/"), "/")
	if len(parts) == 4 && parts[0] == "v1" && parts[1] == "contracts" && parts[3] == "shipping-address-submissions" && req.Method == http.MethodPost {
		bridge.handleSubmissionPost(writer, req, parts[2])
		return
	}
	if len(parts) == 5 && parts[0] == "v1" && parts[1] == "contracts" && parts[3] == "shipping-address-submissions" && req.Method == http.MethodGet {
		bridge.handleSubmission(writer, req, parts[2], parts[4])
		return
	}
	if len(parts) == 4 && parts[0] == "v1" && parts[1] == "customers" && parts[3] == "shipping-addresses" && req.Method == http.MethodGet {
		bridge.handleCustomerList(writer, req, parts[2])
		return
	}
	if (len(parts) == 4 || len(parts) == 5 && parts[4] == "manual" && req.Method == http.MethodPut) && parts[0] == "v1" && parts[1] == "contracts" && parts[3] == "shipping-address" {
		bridge.handleContract(writer, req, parts[2])
		return
	}
	bridge.writeError(writer, 404, "not_found", "未知本地模拟路由")
}

func (bridge *shippingFakeBridge) handleSubmission(w http.ResponseWriter, req *http.Request, ord, requestID string) {
	bridge.mu.Lock()
	doc, ok := bridge.submissions[requestID]
	ledgerState := bridge.submissionLedgerState
	bridge.mu.Unlock()
	if !ok {
		bridge.writeError(w, 404, "not_found", "提交记录不存在")
		return
	}
	if doc["state"] == "confirmed" && doc["confirmed"] == nil {
		doc = Object{"ok": true, "schema": "contract-address-modify/v1", "ord": json.Number(ord), "request_id": requestID, "state": "confirmed", "attempted": true, "confirmed": true, "retry_allowed": false, "request_digest": strings.Repeat("a", 64), "target_digest": strings.Repeat("b", 64), "updated_at": "2026-12-19T00:00:00Z"}
	}
	if ledgerState != "" {
		doc = Object{"schema": "contract-address-modify/v1", "ord": json.Number(ord), "request_id": requestID, "state": ledgerState, "attempted": true, "confirmed": ledgerState == "confirmed", "retry_allowed": false, "request_digest": strings.Repeat("a", 64), "target_digest": strings.Repeat("b", 64), "updated_at": "2026-12-19T00:00:00Z"}
	}
	if doc["confirmed"] == nil {
		doc = Object{"schema": "contract-address-modify/v1", "ord": json.Number(ord), "request_id": requestID, "state": "confirmed", "attempted": true, "confirmed": true, "retry_allowed": false, "request_digest": strings.Repeat("a", 64), "target_digest": strings.Repeat("b", 64), "updated_at": "2026-12-19T00:00:00Z"}
	}
	bridge.writeJSON(w, 200, doc)
}

func (bridge *shippingFakeBridge) handleSubmissionPost(writer http.ResponseWriter, req *http.Request, ord string) {
	bridge.handleContract(writer, req, ord)
}

func (bridge *shippingFakeBridge) handleCustomerList(writer http.ResponseWriter, req *http.Request, rawCustomer string) {
	bridge.mu.Lock()
	bridge.listCalls++
	bridge.lastListPath = req.URL.Path
	read := bridge.readEnabled
	status, code, raw := bridge.listStatus, bridge.listCode, bridge.listRaw
	afterList := bridge.afterList
	customerOverride := bridge.listCustomer
	entries := append([]shippingAddressEntry(nil), bridge.addresses[rawCustomer]...)
	bridge.mu.Unlock()
	if !shippingCanonicalUint(rawCustomer) {
		bridge.writeError(writer, 400, "bad_request", "customer_id 非规范数字")
		return
	}
	if status != 0 {
		if code == "" {
			code = "upstream_error"
		}
		bridge.writeError(writer, status, code, "模拟列表错误")
		return
	}
	if raw != "" {
		bridge.writeRaw(writer, 200, raw)
		return
	}
	if !read {
		bridge.writeError(writer, 500, "config_error", "客户收货地址列表读取已禁用")
		return
	}
	var customer any = json.Number(rawCustomer)
	if customerOverride != nil {
		customer = customerOverride
	}
	if entries == nil {
		entries = []shippingAddressEntry{}
	}
	bridge.writeJSON(writer, 200, Object{"ok": true, "customer_id": customer, "addresses": entries})
	if afterList != nil {
		afterList()
	}
}

func (bridge *shippingFakeBridge) handleContract(writer http.ResponseWriter, req *http.Request, rawOrd string) {
	bridge.mu.Lock()
	var putCalls int
	if req.Method == http.MethodPut {
		bridge.putCalls++
		putCalls = bridge.putCalls
		bridge.lastPutPath = req.URL.Path
	} else {
		bridge.getCalls++
		bridge.lastGetPath = req.URL.Path
	}
	read, write := bridge.readEnabled, bridge.writeEnabled
	state := bridge.state
	fail := bridge.putFail
	if fail != nil {
		copy := *fail
		fail = &copy
	}
	getStatus, getCode, afterGet, beforePut := bridge.getStatus, bridge.getCode, bridge.afterGet, bridge.beforePut
	delay := bridge.putDelay
	customerDefault := bridge.contractCustomer
	bridge.mu.Unlock()

	if !shippingCanonicalUint(rawOrd) {
		bridge.writeError(writer, 400, "bad_request", "ord 非规范数字")
		return
	}
	if req.Method == http.MethodGet {
		if !read {
			bridge.writeError(writer, 500, "config_error", "合同收货地址读取已禁用")
			return
		}
		if getStatus != 0 {
			code := getCode
			if code == "" {
				code = "upstream_error"
			}
			bridge.writeError(writer, getStatus, code, "模拟合同收货地址读取失败")
			return
		}
		if state.Raw != "" {
			bridge.writeRaw(writer, 200, state.Raw)
			return
		}
		ord, customer := rawOrd, customerDefault
		if state.OrdOverride != "" {
			ord = state.OrdOverride
		}
		if state.CustomerOverride != "" {
			customer = state.CustomerOverride
		}
		document := bridge.contractDocument(ord, customer, state)
		if state.MissingKey == "contract_version" {
			delete(document, state.MissingKey)
		}
		bridge.writeJSON(writer, 200, document)
		if afterGet != nil {
			afterGet()
		}
		return
	}
	if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/shipping-address-submissions") {
		bridge.mu.Lock()
		bridge.postCalls++
		bridge.mu.Unlock()
		body, err := io.ReadAll(io.LimitReader(req.Body, 1<<20))
		var decoded Object
		if err != nil || Decode(body, &decoded) != nil {
			bridge.writeError(writer, 400, "bad_request", "请求无效")
			return
		}
		id, _ := decoded["request_id"].(string)
		selection := Obj(decoded["selection"])
		if id == "" || len(decoded) != 6 || len(selection) != 2 {
			bridge.writeError(writer, 400, "bad_request", "提交字段无效")
			return
		}
		customerID, ok1 := shippingExactUintText(decoded["customer_id"])
		addressID, ok2 := shippingOpaque(selection["address_id"])
		version, ok3 := shippingOpaque(selection["expected_address_version"])
		if !ok1 || !ok2 || !ok3 {
			bridge.writeError(writer, 400, "bad_request", "提交字段无效")
			return
		}
		bridge.mu.Lock()
		entry, found := shippingAddressEntry{}, false
		for _, candidate := range bridge.addresses[customerID] {
			if candidate.AddressID == addressID {
				entry, found = candidate, true
				break
			}
		}
		status := bridge.submissionState
		if _, duplicate := bridge.submissions[id]; duplicate {
			bridge.mu.Unlock()
			bridge.writeError(writer, 409, "upstream_duplicate", "重复提交")
			return
		}
		bridge.mu.Unlock()
		if !found || entry.AddressVersion != version {
			bridge.writeError(writer, 409, "address_changed", "来源地址版本已变化")
			return
		}
		bridge.mu.Lock()
		fail := bridge.putFail
		bridge.mu.Unlock()
		if fail != nil {
			code := fail.Code
			if code == "" {
				code = "upstream_uncertain"
			}
			bridge.mu.Lock()
			if fail.Commit {
				bridge.state = shippingBridgeState{Present: true, Fields: shippingFieldsFromAddress(entry)}
				if fail.ReadbackBad {
					bridge.state.Fields.Recipient = shippingText("回读不一致")
				}
				bridge.submissions[id] = shippingSubmissionFixture(rawOrd, id, customerID, true)
				bridge.submissionLedgerState = "confirmed"
				if fail.ReadbackBad {
					bridge.submissionLedgerState = "unknown"
				}
				bridge.submissions[id]["confirmed"] = true
			} else {
				bridge.submissions[id] = Object{"schema": "contract-address-modify/v1", "ord": json.Number(rawOrd), "request_id": id, "state": "unknown", "attempted": true, "confirmed": false, "retry_allowed": false, "error_code": code, "request_digest": strings.Repeat("a", 64), "target_digest": strings.Repeat("b", 64), "updated_at": "2026-12-19T00:00:00Z"}
			}
			bridge.mu.Unlock()
			if !fail.Commit {
				bridge.writeError(writer, fail.Status, code, fail.Message)
				return
			}
			bridge.writeError(writer, fail.Status, code, fail.Message)
			return
		}
		if status == "pending" || status == "unknown" {
			bridge.mu.Lock()
			bridge.submissions[id] = Object{"schema": "contract-address-modify/v1", "ord": json.Number(rawOrd), "request_id": id, "state": status, "attempted": true, "confirmed": false, "retry_allowed": false, "error_code": "upstream_uncertain", "request_digest": strings.Repeat("a", 64), "target_digest": strings.Repeat("b", 64), "updated_at": "2026-12-19T00:00:00Z"}
			bridge.mu.Unlock()
			bridge.writeJSON(writer, 202, bridge.submissions[id])
			return
		}
		desired := shippingFieldsFromAddress(entry)
		bridge.mu.Lock()
		bridge.state = shippingBridgeState{Present: true, Fields: desired}
		bridge.upstreamSubmits++
		bridge.submissions[id] = shippingSubmissionFixture(rawOrd, id, customerID, false)
		bridge.mu.Unlock()
		bridge.writeJSON(writer, 200, bridge.submissions[id])
		return
	}
	if req.Method != http.MethodPut {
		bridge.writeError(writer, 405, "bad_request", "方法不支持")
		return
	}

	body, err := io.ReadAll(io.LimitReader(req.Body, 1<<20))
	var decoded Object
	manual := strings.HasSuffix(req.URL.Path, "/manual")
	if err != nil || Decode(body, &decoded) != nil {
		bridge.writeError(writer, 400, "bad_request", "请求无效")
		return
	}
	if manual {
		if len(decoded) != 3 || decoded["replace_existing"] != state.Present || decoded["expected_address_revision"] != bridge.contractDocument(rawOrd, customerDefault, state)["address_revision"] {
			bridge.writeError(writer, 409, "state_conflict", "版本变化")
			return
		}
		decoded = Obj(decoded["selection"])
		write = bridge.manualWrite
	}
	if len(decoded) != 4 {
		bridge.writeError(writer, 400, "bad_request", "PUT 仅接受规范的四字段 JSON")
		return
	}
	if decoded["expected_contract_version"] != fmt.Sprintf("fixture-%t", state.Present) {
		bridge.writeError(writer, 409, "state_conflict", "合同版本变化")
		return
	}
	customerID, customerOK := shippingExactUintText(decoded["customer_id"])
	addressID, addressOK := shippingOpaque(decoded["address_id"])
	version, versionOK := shippingOpaque(decoded["expected_address_version"])
	if !customerOK || !addressOK || !versionOK {
		bridge.writeError(writer, 400, "bad_request", "PUT 字段类型无效")
		return
	}
	bridge.mu.Lock()
	bridge.lastPutBody = decoded
	entry, found := shippingAddressEntry{}, false
	for _, candidate := range bridge.addresses[customerID] {
		if candidate.AddressID == addressID {
			entry, found = candidate, true
			break
		}
	}
	bridge.mu.Unlock()
	if !write {
		bridge.writeError(writer, 500, "config_error", "合同收货地址写入未启用")
		return
	}
	if fail != nil {
		if fail.ThenState != nil {
			bridge.mu.Lock()
			bridge.state = *fail.ThenState
			bridge.mu.Unlock()
		}
		if fail.Commit && found {
			bridge.mu.Lock()
			bridge.upstreamSubmits++
			bridge.state = shippingBridgeState{Present: true, Fields: shippingFieldsFromAddress(entry)}
			if fail.ReadbackBad {
				bridge.state.Fields.Recipient = shippingText("回读不一致")
			}
			bridge.mu.Unlock()
		}
		_ = bridge.wait(req.Context(), delay)
		status := fail.Status
		if status == 0 {
			status = 502
		}
		if fail.Raw != "" {
			bridge.writeRaw(writer, status, fail.Raw)
			return
		}
		code := fail.Code
		if code == "" {
			code = "upstream_error"
		}
		message := fail.Message
		if message == "" {
			message = "模拟写入失败 " + code
		}
		bridge.writeError(writer, status, code, message)
		return
	}
	if !found {
		bridge.writeError(writer, 404, "not_found", "来源地址不存在")
		return
	}
	if entry.AddressVersion != version {
		bridge.writeError(writer, 409, "address_changed", "来源地址版本已变化")
		return
	}
	if customerDefault != "" && customerDefault != customerID {
		bridge.writeError(writer, 409, "customer_mismatch", "合同归属客户不一致")
		return
	}
	desired := shippingFieldsFromAddress(entry)
	if beforePut != nil {
		beforePut()
	}
	bridge.mu.Lock()
	current := bridge.state
	if current.Present && !manual {
		if shippingFiveEqual(current.Fields, desired) && current.MissingKey == "" && current.Raw == "" {
			bridge.mu.Unlock()
			bridge.writeJSON(writer, 200, bridge.contractDocument(rawOrd, customerID, current))
			return
		}
		bridge.mu.Unlock()
		bridge.writeError(writer, 409, "address_conflict", "合同已有不同或部分收货信息")
		return
	}
	bridge.upstreamSubmits++
	bridge.state = shippingBridgeState{Present: true, Fields: desired}
	bridge.mu.Unlock()
	if bridge.afterPut != nil {
		bridge.afterPut()
	}
	_ = bridge.wait(req.Context(), delay)
	_ = putCalls
	bridge.writeJSON(writer, 200, bridge.contractDocument(rawOrd, customerID, shippingBridgeState{Present: true, Fields: desired}))
}

func shippingSubmissionFixture(ord, requestID, customerID string, replayed bool) Object {
	return Object{"ok": true, "schema": "contract-address-modify/v1", "ord": json.Number(ord), "request_id": requestID, "customer_id": json.Number(customerID), "contract_version": "fixture-true", "address_revision": "fixture-revision", "state": "confirmed", "evidence": "upstream_save_receipt", "attempted": true, "replayed": replayed}
}

func (bridge *shippingFakeBridge) setState(state shippingBridgeState) {
	bridge.mu.Lock()
	bridge.state = state
	bridge.mu.Unlock()
}

func (bridge *shippingFakeBridge) setFail(fail *shippingPutFail) {
	bridge.mu.Lock()
	bridge.putFail = fail
	bridge.mu.Unlock()
}

func (bridge *shippingFakeBridge) mutateAddress(customerID string, mutate func(*shippingAddressEntry)) {
	bridge.mu.Lock()
	entries := bridge.addresses[customerID]
	for index := range entries {
		mutate(&entries[index])
	}
	bridge.addresses[customerID] = entries
	bridge.mu.Unlock()
}

func (bridge *shippingFakeBridge) counts() (health, list, get, put, submits int) {
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	return bridge.healthCalls, bridge.listCalls, bridge.getCalls, bridge.putCalls, bridge.upstreamSubmits
}

func (bridge *shippingFakeBridge) postCount() int {
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	return bridge.postCalls
}

func (bridge *shippingFakeBridge) resetCounts() {
	bridge.mu.Lock()
	bridge.healthCalls, bridge.listCalls, bridge.getCalls, bridge.putCalls, bridge.postCalls, bridge.upstreamSubmits = 0, 0, 0, 0, 0, 0
	bridge.lastPutBody = nil
	bridge.mu.Unlock()
}

type shippingCatalogStub struct {
	mu             sync.Mutex
	bridge         *shippingFakeBridge
	customerID     int64
	remote         string
	contract       Object
	added          []Object
	onAdd          func(Object)
	onPatch        func()
	patchReport    Object
	changeReport   func(Object)
	failPatch      bool
	patchFailure   error
	detailOverride func(Object) Object
	addOverride    func(body Object, detail Object) (Object, error)
	enforceUnique  bool
}

func (catalog *shippingCatalogStub) Login(context.Context, string, string) (string, error) {
	return "token", nil
}

func (catalog *shippingCatalogStub) Customer(_ context.Context, id int64, _ bool) (Object, error) {
	return Object{"id": id, "name": "模拟客户", "address": "档案地址-不得回填", "zhibang_customer_id": fmt.Sprintf("%d", id)}, nil
}

func (catalog *shippingCatalogStub) Products(_ context.Context, _ int64, ids []int64, _ bool) ([]Object, error) {
	result := []Object{}
	for _, id := range ids {
		result = append(result, Object{
			"id": id, "price_cents": int64(1000), "name": "模拟品", "unit": "箱", "unit_id": int64(1),
			"units": []Object{{"unit_id": int64(1), "name": "箱"}}, "code": "DEMO",
		})
	}
	return result, nil
}

func (catalog *shippingCatalogStub) UnitScheme(context.Context, int64, int64, int64) (Object, error) {
	return nil, nil
}

func (catalog *shippingCatalogStub) BusinessTypes(context.Context, bool) Object {
	return Object{"degraded": false, "options": []Object{{"value": "正常"}, {"value": "赠送"}, {"value": "促销"}}}
}

func (catalog *shippingCatalogStub) Logistics(context.Context, bool) Object {
	return Object{"degraded": true, "options": []Object{}}
}

func shippingContractClone(value Object) Object {
	if value == nil {
		return nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	var cloned Object
	if err := Decode(data, &cloned); err != nil {
		panic(err)
	}
	return cloned
}

func (catalog *shippingCatalogStub) Bridge(_ context.Context, method, path, _ string, body Object) (Object, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	body = nil
	if err := Decode(data, &body); err != nil {
		return nil, err
	}
	catalog.mu.Lock()
	defer catalog.mu.Unlock()
	switch {
	case method == "GET" && strings.HasPrefix(path, "/v1/raw?path="):
		page := `<table><tr><th>单位分组</th><th>单位</th><th>换算比例</th><th>采购主单位</th><th>停用</th></tr>` +
			`<tr><td>数量组</td><td>箱</td><td>1</td><td>是</td><td></td></tr></table>`
		return Object{"raw": page}, nil
	case method == "POST" && path == contractListPath:
		rows := []any{}
		if catalog.contract != nil {
			rows = append(rows, []any{Str(catalog.contract["Htid"]), Str(catalog.contract["CompanyName"]), json.Number(catalog.remote)})
		}
		return Object{"Code": 200, "header": Object{"status": 0}, "body": Object{"source": Object{"table": Object{
			"cols": []Object{{"id": "Htbh"}, {"id": "Khmc"}, {"id": "Id"}}, "rows": rows, "page": Object{"recordcount": len(rows)},
		}}}}, nil
	case method == "POST" && path == contractAddPath:
		if catalog.enforceUnique && catalog.contract != nil && contractTrim(catalog.contract["Htid"]) == contractTrim(body["HTId"]) {
			return Object{"Code": 4001, "Msg": "合同编号重复"}, nil
		}
		catalog.added = append(catalog.added, shippingContractClone(body))
		detail := contractSyntheticDetail(body)
		for _, row := range Objects(detail["contractlist"]) {
			for _, suffix := range protectedColumns {
				if suffix != "4103" {
					delete(row, "sysIcusIInheritIdIidI"+suffix)
				}
			}
			for _, key := range []string{contractBusiness, contractDiscount, "!B__SysCusmf_4023", "F1", "F2", "R1", "R2", "FM"} {
				if _, exists := row[key]; !exists {
					row[key] = ""
				}
			}
		}
		if catalog.customerID > 0 {
			detail["CompanyId"] = json.Number(fmt.Sprintf("%d", catalog.customerID))
		}
		if catalog.remote != "" {
			detail["Ord"] = json.Number(catalog.remote)
		}
		for _, key := range []string{"DepartmentName", "SeleManName", "DeliveryRecipient", "DeliveryPhone"} {
			if value, ok := body[key]; ok {
				detail[key] = value
			}
		}
		catalog.contract = detail
		if catalog.onAdd != nil {
			catalog.onAdd(body)
		}
		if catalog.addOverride != nil {
			return catalog.addOverride(body, shippingContractClone(detail))
		}
		return Object{"Code": 200, "Data": shippingContractClone(detail)}, nil
	case method == "POST" && path == contractDetailPath:
		if catalog.contract == nil || contractText(body["ord"]) != catalog.remote {
			return Object{"Code": 500, "Msg": "合同不存在"}, nil
		}
		detail := shippingContractClone(catalog.contract)
		syntheticProtectedFields(detail)
		if catalog.detailOverride != nil {
			detail = catalog.detailOverride(detail)
		}
		return Object{"Code": 200, "Data": detail}, nil
	case method == "POST" && strings.HasPrefix(path, "/v1/contracts/") && strings.HasSuffix(path, "/detail-fields"):
		ord := strings.TrimSuffix(strings.TrimPrefix(path, "/v1/contracts/"), "/detail-fields")
		if catalog.failPatch {
			return nil, catalog.patchFailure
		}
		if catalog.contract == nil || ord != catalog.remote {
			return nil, fmt.Errorf("unknown contract patch %s", path)
		}
		rows := []Object{}
		for _, patch := range Objects(body["rows"]) {
			id := Int(patch["row_id"])
			rows = append(rows, Object{"row_id": id, "business_type": Str(patch["business_type"]), "previous": "审批已被拒绝了"})
			for _, row := range Objects(catalog.contract["contractlist"]) {
				if Int(row["Id"]) != id {
					continue
				}
				if value, ok := patch["business_type"]; ok {
					row[contractBusiness] = value
				}
				for key, value := range Obj(patch["fields"]) {
					row[key] = value
				}
			}
		}
		if catalog.onPatch != nil {
			catalog.onPatch()
		}
		if catalog.patchReport != nil {
			return catalog.patchReport, nil
		}
		report := Object{"ord": json.Number(ord), "attempts": 2, "rows": rows, "saved": true, "notes": []any{}}
		if catalog.changeReport != nil {
			catalog.changeReport(report)
		}
		return Object{"ok": true, "report": report}, nil
	default:
		return nil, fmt.Errorf("unexpected fake contract bridge call %s %s", method, path)
	}
}

func (catalog *shippingCatalogStub) ReadEnvelope(ctx context.Context, endpoint ContractEndpoint, request ContractEnvelopeRequest) (Wire, error) {
	return readStubEnvelope(ctx, endpoint, request, catalog, catalog.Bridge)
}

func readStubEnvelope(
	ctx context.Context,
	endpoint ContractEndpoint,
	request ContractEnvelopeRequest,
	stub *shippingCatalogStub,
	bridgeFn func(context.Context, string, string, string, Object) (Object, error),
) (Wire, error) {
	cleanPath, _, _ := strings.Cut(endpoint.Path, "?")
	wire := Wire{Endpoint: endpoint.Kind, Method: endpoint.Method, Path: cleanPath}
	sentBytes, prepErr := marshalContractRequestOnce(endpoint.Kind, request)
	if prepErr != nil {
		wire.TransportOutcome = TransportOutcomeBadRequest
		return wire, prepErr
	}
	wire.RequestDigest = contractSHA256Hex(sentBytes)
	switch endpoint.Kind {
	case ContractEndpointShippingHealth, ContractEndpointShippingList, ContractEndpointShippingRead, ContractEndpointShippingWrite:
		return stub.readShippingEnvelopeHTTP(ctx, endpoint, sentBytes)
	}
	var body Object
	if len(sentBytes) > 0 {
		if err := Decode(sentBytes, &body); err != nil {
			wire.TransportOutcome = TransportOutcomeBadRequest
			return wire, Bad("测试合同请求无法解析")
		}
	}
	doc, err := bridgeFn(ctx, endpoint.Method, endpoint.Path, endpoint.Token, body)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) {
			wire.HTTP = apiErr.Status
			switch apiErr.Status {
			case 401:
				wire.TransportOutcome = TransportOutcomeUnauthorized
			case 403:
				wire.TransportOutcome = TransportOutcomeForbidden
			default:
				wire.TransportOutcome = TransportOutcomeHTTPStatus
			}
		} else {
			wire.TransportOutcome = TransportOutcomeNetworkError
		}
		return wire, err
	}
	raw, rawErr := json.Marshal(doc)
	if rawErr != nil {
		wire.TransportOutcome = TransportOutcomeInvalidJSON
		return wire, rawErr
	}
	decoded, decodeErr := decodeStrictEnvelopeJSONObject(raw)
	if decodeErr != nil {
		wire.TransportOutcome = TransportOutcomeInvalidJSON
		return wire, decodeErr
	}
	nested, nestedErr := validateContractNestedJSON(endpoint.Kind, decoded)
	if nestedErr != nil {
		wire.TransportOutcome = TransportOutcomeNestedJSONInvalid
		return wire, nestedErr
	}
	wire.HTTP = 200
	wire.Raw = raw
	wire.RawDigest = contractSHA256Hex(raw)
	wire.Parsed = decoded
	wire.NestedParsed = nested
	if okVal, present := decoded["ok"]; present && okVal == false {
		problem := Obj(decoded["error"])
		wire.ErrCode = sanitizeEnvelopeMessage(Str(problem["code"]))
		wire.ErrMessage = sanitizeEnvelopeMessage(Str(problem["message"]))
		wire.TransportOutcome = TransportOutcomeBridgeError
		return wire, catalogEnvelope(problem)
	}
	wire.TransportOutcome = TransportOutcomeOK
	return wire, nil
}

func (catalog *shippingCatalogStub) readShippingEnvelopeHTTP(ctx context.Context, endpoint ContractEndpoint, sentBytes []byte) (Wire, error) {
	server := catalog.bridge.server
	client := &shippingClient{}
	reader := client.envelopeReader(server.URL, "", server.Client())
	return reader.ReadEnvelope(ctx, endpoint, ContractEnvelopeRequest{RawBody: sentBytes})
}

type shippingPolicyStub struct{}

func (shippingPolicyStub) Resolve(_ context.Context, _ *sql.Tx, _ int64, _ string, refs []PolicyRef, _ string) (Policies, error) {
	policies := Policies{
		Rebates: make([]map[int64]RebateHit, len(refs)),
		Gifts:   make([][]GiftHit, len(refs)),
		Remarks: map[int64]string{},
	}
	return policies, nil
}

func (shippingPolicyStub) RecordFreight(context.Context, *sql.Tx, string, int64, Object, string) error {
	return nil
}

type shippingTestEnv struct {
	t         *testing.T
	dbPath    string
	app       *App
	contract  *contractService
	catalog   *shippingCatalogStub
	bridge    *shippingFakeBridge
	ship      *shippingClient
	closeOnce sync.Once
}

func simulatedShippingProof(context.Context, Object) bool { return true }

func newShippingTestEnv(t *testing.T) *shippingTestEnv {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "shipping.sqlite")
	db, err := OpenDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	bridge := newShippingFakeBridge(t)
	catalog := &shippingCatalogStub{bridge: bridge, customerID: 7, remote: "48"}
	contract := contractTestService(t)
	contract.headers["recipient"] = "DeliveryRecipient"
	contract.headers["recipient_phone"] = "DeliveryPhone"
	app := &App{
		Mode: "zhibang", DB: db, Prefix: "SO-", Catalog: catalog, Contract: contract,
		Policy: shippingPolicyStub{}, Settings: map[string]string{
			"ZHIBANG_URL":                     bridge.server.URL,
			"ZHIBANG_BRIDGE_TOKEN":            "test-token",
			"ZHIBANG_CONTRACT_WRITE":          `{"detail_fields":{"logistics_company":"!B__SysCusmf_4023"}}`,
			"ZHIBANG_CATALOG_FIELDS":          `{"product_id":"ord","unit_id":"unitjb","unit_names":"units"}`,
			"ZHIBANG_CONTRACT_LIST_FIELDS":    `{"number":"Htbh","customer":"Khmc","id":"Id"}`,
			"SALES_CONTRACT_EXCLUSIVE_WINDOW": "exclusive",
		},
	}
	ship := &shippingClient{isolatedWriteProof: simulatedShippingProof, app: app, base: bridge.server.URL, bearer: "test-token", client: bridge.server.Client(), timeout: 500 * time.Millisecond}
	app.Shipping = ship
	contract.app = app
	contract.simulatedCapabilities = &ContractCapabilityProfile{
		ProtocolVersion:             2,
		AttributionMode:             AttributionReceiptOrd,
		AttributionProofRef:         "sim:receipt_ord",
		ApprovalReadVerified:        true,
		ProtectedReadMapping:        simulatedReadMapping(contract),
		EvidenceSource:              "sim:exclusive",
		ExclusiveDetailWriteProof:   true,
		ShippingProtocolAvailable:   true,
		ExclusiveShippingWriteProof: true,
		RequiredSplitMappingsReady:  true,
	}
	env := &shippingTestEnv{t: t, dbPath: dbPath, app: app, contract: contract, catalog: catalog, bridge: bridge, ship: ship}
	t.Cleanup(func() {
		env.closeOnce.Do(func() { _ = db.Close() })
	})
	return env
}

func (env *shippingTestEnv) restart() *shippingTestEnv {
	env.t.Helper()
	db, err := OpenDB(env.dbPath)
	if err != nil {
		env.t.Fatal(err)
	}
	env.t.Cleanup(func() { _ = db.Close() })
	contract := contractTestService(env.t)
	contract.simulatedCapabilities = env.contract.simulatedCapabilities
	contract.headers["recipient"] = "DeliveryRecipient"
	contract.headers["recipient_phone"] = "DeliveryPhone"
	app := &App{
		Mode: "zhibang", DB: db, Prefix: "SO-", Catalog: env.catalog, Contract: contract,
		Policy: shippingPolicyStub{}, Settings: env.app.Settings,
	}
	ship := &shippingClient{isolatedWriteProof: env.ship.isolatedWriteProof, app: app, base: env.bridge.server.URL, bearer: "test-token", client: env.bridge.server.Client(), timeout: 500 * time.Millisecond}
	app.Shipping = ship
	contract.app = app
	return &shippingTestEnv{t: env.t, dbPath: env.dbPath, app: app, contract: contract, catalog: env.catalog, bridge: env.bridge, ship: ship}
}

func shippingOwner() Identity {
	return Identity{Username: "sales", Token: "token"}
}

func shippingFinance() Identity {
	return Identity{Username: "finance", Token: "token", ReviewFinance: true}
}

func shippingSelectionFixture() *shippingSelection {
	entry := shippingAddressFixture()
	return &shippingSelection{AddressID: entry.AddressID, AddressVersion: entry.AddressVersion}
}

func shippingOrderInput(selection *shippingSelection, delivery string) orderInput {
	invoiceType := "增值税专用发票（13%）"
	rate := uint8(13)
	var field shippingSelectionField
	var company *string
	if selection != nil {
		field = shippingSelectionField{Present: true, Value: selection}
		if delivery == "delivery" {
			company = shippingText("合成物流")
		}
	}
	return orderInput{
		Company:   company,
		RequestID: UUID(), CustomerID: 7,
		Header:   orderHeader{Date: "2026-12-16", InvoiceType: &invoiceType, InvoiceTaxRate: &rate},
		Items:    []orderItem{{ProductID: 1, Quantity: 3}},
		Delivery: delivery, ShippingSelection: field, Expected: Object{},
	}
}

func (env *shippingTestEnv) preparedInput(user Identity, input orderInput) (orderInput, error) {
	snapshot, err := env.app.calculate(env.t.Context(), user, input, false, nil)
	if err != nil {
		return input, err
	}
	input.Expected = viewerSnapshot(snapshot, user)
	return input, nil
}

func (env *shippingTestEnv) createPending(user Identity, input orderInput) (string, error) {
	input, err := env.preparedInput(user, input)
	if err != nil {
		return "", err
	}
	view, err := env.app.createOrder(env.t.Context(), user, input, false)
	if err != nil {
		return "", err
	}
	return Str(Obj(view["order"])["id"]), nil
}

func shippingAPIErrorStatus(err error) (int, string) {
	var api *APIError
	if !errors.As(err, &api) {
		return 0, ""
	}
	return api.Status, api.Code
}

func shippingList(env *shippingTestEnv, user Identity, rawCustomer string) (*httptest.ResponseRecorder, error) {
	req := httptest.NewRequest(http.MethodGet, "/api/customers/"+rawCustomer+"/shipping-addresses", nil)
	req.SetPathValue("customer_id", rawCustomer)
	writer := httptest.NewRecorder()
	service := &catalogService{app: env.app}
	err := service.shippingAddresses(writer, req, user)
	return writer, err
}

func shippingOrderStatus(view Object) (status, reason string) {
	order := Obj(view["order"])
	status = Str(order["shipping_status"])
	reason = Str(order["shipping_reason"])
	return status, reason
}

func shippingProgressRow(t *testing.T, db *sql.DB, orderID string) *shippingProgress {
	t.Helper()
	progress, err := readShippingProgress(t.Context(), db, orderID)
	if err != nil {
		t.Fatal(err)
	}
	return progress
}

func TestShippingMissingVersionNeverWrites(t *testing.T) {
	env := newShippingTestEnv(t)
	prepared := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
	env.bridge.setState(shippingBridgeState{MissingKey: "contract_version"})
	for range 2 {
		if _, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, true); err == nil {
			t.Fatal("missing version accepted")
		}
	}
	if _, _, get, put, submit := env.bridge.counts(); get == 0 || put != 0 || submit != 0 || len(shippingCatalogAdds(env)) != 1 {
		t.Fatalf("missing version get=%d put=%d submit=%d adds=%d", get, put, submit, len(shippingCatalogAdds(env)))
	}
}

func TestShippingLegacyDualFlagsReadOnly(t *testing.T) {
	for _, isolated := range []bool{false, true} {
		env := newShippingTestEnv(t)
		prepared := shippingPreparedDirect(t, env, shippingSelectionFixture(), "delivery")
		env.ship.isolatedWriteProof = nil
		if isolated {
			env.ship.isolatedWriteProof = func(context.Context, Object) bool { return false }
		}
		writer, err := shippingList(env, shippingOwner(), "7")
		var response Object
		if err != nil || Decode(writer.Body.Bytes(), &response) != nil || response["shipping_write_enabled"] != false || len(response["addresses"].([]any)) == 0 {
			t.Fatalf("read-only list: %v %v", response, err)
		}
		if _, err := env.preparedInput(shippingOwner(), shippingOrderInput(shippingSelectionFixture(), "delivery")); err == nil {
			t.Fatal("read-only quote accepted selection")
		}
		if _, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, true); err == nil {
			t.Fatal("selected address accepted without proof")
		}
		if _, _, get, put, submit := env.bridge.counts(); get != 0 || put != 0 || submit != 0 || len(shippingCatalogAdds(env)) != 0 {
			t.Fatalf("unexpected contract operations %d %d %d", get, put, submit)
		}
	}
}

func TestShippingCapabilitySnapshotIsReusedDuringPreflight(t *testing.T) {
	env := newShippingTestEnv(t)
	env.contract.simulatedCapabilities = nil
	input := shippingOrderInput(shippingSelectionFixture(), "delivery")
	snapshot, err := env.app.calculate(t.Context(), shippingOwner(), input, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	selection := Obj(snapshot["shipping_address"])
	intent := FrozenIntent{Instance: "test", Shipping: ShippingTargetIntent{Selected: true, AddressID: Str(selection["address_id"]), AddressVersion: Str(selection["address_version"])}}
	before, _, _, _, _ := env.bridge.counts()
	profile, caps := env.contract.capabilityProfileAndShippingCapabilities(t.Context(), intent)
	if !profile.ShippingProtocolAvailable || caps == nil || !caps.ReadEnabled || !caps.WriteEnabled {
		t.Fatalf("fresh capability check was not preserved: profile=%+v caps=%+v", profile, caps)
	}
	afterCheck, _, _, _, _ := env.bridge.counts()
	if afterCheck != before+1 {
		t.Fatalf("expected one capability request, before=%d after=%d", before, afterCheck)
	}
	if err = env.contract.revalidateShippingBeforeAdd(t.Context(), snapshot, intent, caps); err != nil {
		t.Fatal(err)
	}
	afterRevalidation, _, _, _, _ := env.bridge.counts()
	if afterRevalidation != afterCheck {
		t.Fatalf("shipping revalidation repeated the capability request, after_check=%d after_revalidation=%d", afterCheck, afterRevalidation)
	}
}

func TestShippingCapabilitiesListFailClosedAndStrictIDs(t *testing.T) {
	env := newShippingTestEnv(t)
	staff := shippingOwner()

	env.bridge.mu.Lock()
	env.bridge.readEnabled, env.bridge.writeEnabled = false, false
	env.bridge.mu.Unlock()
	writer, err := shippingList(env, staff, "7")
	if status, code := shippingAPIErrorStatus(err); status != 503 || code != "shipping_address_unavailable" || writer.Body.Len() != 0 {
		t.Fatalf("both-disabled list: status=%d code=%q err=%v", status, code, err)
	}
	if _, _, _, put, _ := env.bridge.counts(); put != 0 {
		t.Fatalf("disabled list issued PUT: %d", put)
	}

	for _, tc := range []struct {
		name  string
		setup func()
		code  string
	}{
		{"missing feature", func() { env.bridge.healthRaw = `{"ok":true,"service":"zhibang-bridge"}` }, "shipping_address_unavailable"},
		{"wrong capability type", func() {
			env.bridge.healthRaw = `{"ok":true,"features":{"shipping_addresses":{"read_enabled":"true","write_enabled":false}}}`
		}, "shipping_address_unavailable"},
		{"health error", func() {
			env.bridge.healthStatus = 500
			env.bridge.healthRaw = `{"ok":false,"error":{"code":"config_error"}}`
		}, "shipping_address_unavailable"},
		{"read disabled", func() { env.bridge.healthRaw = ""; env.bridge.healthStatus = 0 }, "shipping_address_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env.bridge.mu.Lock()
			env.bridge.readEnabled, env.bridge.writeEnabled = false, false
			env.bridge.healthStatus, env.bridge.healthRaw = 0, ""
			env.bridge.mu.Unlock()
			env.bridge.resetCounts()
			tc.setup()
			_, err := shippingList(env, staff, "7")
			status, code := shippingAPIErrorStatus(err)
			if status != 503 || code != tc.code {
				t.Fatalf("got status=%d code=%q err=%v", status, code, err)
			}
			_, list, _, put, _ := env.bridge.counts()
			if list != 0 || put != 0 {
				t.Fatalf("fail-closed issued list=%d put=%d", list, put)
			}
		})
	}

	t.Run("health timeout", func(t *testing.T) {
		env.bridge.mu.Lock()
		env.bridge.readEnabled, env.bridge.writeEnabled = true, true
		env.bridge.healthStatus, env.bridge.healthRaw = 0, ""
		env.bridge.healthDelay = 150 * time.Millisecond
		env.bridge.mu.Unlock()
		env.bridge.resetCounts()
		env.ship.timeout = 30 * time.Millisecond
		defer func() {
			env.ship.timeout = 500 * time.Millisecond
			env.bridge.mu.Lock()
			env.bridge.healthDelay = 0
			env.bridge.mu.Unlock()
		}()
		_, err := shippingList(env, staff, "7")
		status, _ := shippingAPIErrorStatus(err)
		if status != 504 {
			t.Fatalf("health timeout got %d %v", status, err)
		}
		_, list, _, put, _ := env.bridge.counts()
		if list != 0 || put != 0 {
			t.Fatalf("health timeout issued list=%d put=%d", list, put)
		}
	})

	t.Run("read capability but endpoint config error", func(t *testing.T) {
		env.bridge.mu.Lock()
		env.bridge.readEnabled, env.bridge.writeEnabled = true, true
		env.bridge.listStatus, env.bridge.listCode = 500, "config_error"
		env.bridge.mu.Unlock()
		env.bridge.resetCounts()
		_, err := shippingList(env, staff, "7")
		status, code := shippingAPIErrorStatus(err)
		if status != 503 || code != "config_error" {
			t.Fatalf("config error got %d %q %v", status, code, err)
		}
		_, list, _, put, _ := env.bridge.counts()
		if list != 1 || put != 0 {
			t.Fatalf("list=%d put=%d", list, put)
		}
	})

	t.Run("read-only bridge", func(t *testing.T) {
		env.bridge.mu.Lock()
		env.bridge.readEnabled, env.bridge.writeEnabled = true, false
		env.bridge.listStatus, env.bridge.listCode = 0, ""
		env.bridge.mu.Unlock()
		env.bridge.resetCounts()
		writer, err := shippingList(env, staff, "7")
		if err != nil || writer.Code != 200 {
			t.Fatalf("read-only list: %d %v", writer.Code, err)
		}
		var doc Object
		if err := Decode(writer.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		if doc["shipping_write_enabled"] != false || doc["customer_id"] != json.Number("7") || len(Objects(doc["addresses"])) != 1 {
			t.Fatalf("read-only response: %#v", doc)
		}
		if _, _, _, put, _ := env.bridge.counts(); put != 0 {
			t.Fatalf("read-only list issued PUT: %d", put)
		}
	})

	t.Run("explicit writable positive control", func(t *testing.T) {
		env.bridge.mu.Lock()
		env.bridge.readEnabled, env.bridge.writeEnabled = true, true
		env.bridge.mu.Unlock()
		env.bridge.resetCounts()
		writer, err := shippingList(env, staff, "7")
		if err != nil || writer.Code != 200 {
			t.Fatalf("writable list: %d %v", writer.Code, err)
		}
		if writer.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("address list is cacheable")
		}
		var doc Object
		if err := Decode(writer.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		rows := Objects(doc["addresses"])
		if doc["shipping_write_enabled"] != true || len(rows) != 1 ||
			Str(rows[0]["address_id"]) != shippingAddressFixture().AddressID ||
			Str(rows[0]["address_version"]) != shippingAddressFixture().AddressVersion ||
			rows[0]["is_default"] != nil || Str(rows[0]["recipient"]) != "合成收件人" {
			t.Fatalf("writable response: %#v", doc)
		}
	})

	t.Run("malformed and mismatched list are not empty success", func(t *testing.T) {
		env.bridge.mu.Lock()
		env.bridge.listStatus, env.bridge.listCode = 0, ""
		env.bridge.listRaw = `{"ok":true,"customer_id":7,"addresses":[{"address_id":"sa_x"}]}`
		env.bridge.mu.Unlock()
		_, err := shippingList(env, staff, "7")
		if status, _ := shippingAPIErrorStatus(err); status != 502 {
			t.Fatalf("malformed list got %d %v", status, err)
		}
		env.bridge.mu.Lock()
		env.bridge.listRaw = `{"ok":true,"customer_id":8,"addresses":[]}`
		env.bridge.mu.Unlock()
		_, err = shippingList(env, staff, "7")
		if status, code := shippingAPIErrorStatus(err); status != 502 || code != "customer_mismatch" {
			t.Fatalf("customer mismatch got %d %q %v", status, code, err)
		}
		env.bridge.mu.Lock()
		env.bridge.listRaw = ""
		env.bridge.mu.Unlock()
	})

	t.Run("strict path IDs and customer ownership happen before bridge", func(t *testing.T) {
		env.bridge.resetCounts()
		for _, tc := range []struct {
			raw    string
			user   Identity
			status int
		}{
			{"001", staff, 400},
			{"0", staff, 422},
			{"9007199254740992", staff, 422},
			{"7", Identity{Username: "other", CustomerID: 8}, 404},
		} {
			_, err := shippingList(env, tc.user, tc.raw)
			if status, _ := shippingAPIErrorStatus(err); status != tc.status {
				t.Errorf("id %q user %+v got %d %v want %d", tc.raw, tc.user, status, err, tc.status)
			}
		}
		health, list, _, put, _ := env.bridge.counts()
		if health != 0 || list != 0 || put != 0 {
			t.Fatalf("rejected paths reached bridge: health=%d list=%d put=%d", health, list, put)
		}
	})
}

func TestShippingSelectionDraftQuotePickupAndCapabilityChange(t *testing.T) {
	env := newShippingTestEnv(t)
	owner := shippingOwner()
	selection := shippingSelectionFixture()
	entry := shippingAddressFixture()

	input := shippingOrderInput(selection, "delivery")
	input.Address = "伪造地址"
	input.Header.Recipient = "伪造收件人"
	input.Header.RecipientPhone = "000"
	snapshot, err := env.app.calculate(t.Context(), owner, input, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	frozen := Obj(snapshot["shipping_address"])
	header := Obj(snapshot["header"])
	if snapshot["address"] != *entry.Address || header["recipient"] != *entry.Recipient || header["recipient_phone"] != *entry.Mobile {
		t.Fatalf("selection was not derived from frozen address: %#v", snapshot)
	}
	if frozen["address_id"] != selection.AddressID || frozen["address_version"] != selection.AddressVersion ||
		frozen["zhibang_customer_id"] != "7" || frozen["postal_code"] != *entry.PostalCode {
		t.Fatalf("frozen selection changed raw identifiers: %#v", frozen)
	}
	if _, _, _, put, _ := env.bridge.counts(); put != 0 {
		t.Fatal("quote wrote shipping address")
	}

	// Drafts keep the exact opaque selection and can be restored without inventing a selection.
	draftPayload := Object{
		"draft": Object{
			"customer_id": 7, "customer_name": "模拟客户", "address": "", "remark": "", "delivery_method": "delivery",
			"shipping_selection": Object{"address_id": selection.AddressID, "address_version": selection.AddressVersion},
			"items":              []Object{{"product_id": 1, "quantity": 3}},
		},
	}
	encoded, _ := json.Marshal(draftPayload)
	draftID := UUID()
	req := httptest.NewRequest(http.MethodPut, "/api/order-drafts/"+draftID, bytes.NewReader(encoded))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", draftID)
	recorder := httptest.NewRecorder()
	if err := env.app.saveDraft(recorder, req, owner, draftID); err != nil {
		t.Fatal(err)
	}
	var saved Object
	if err := Decode(recorder.Body.Bytes(), &saved); err != nil || saved["draft"] == nil {
		t.Fatalf("draft response: %s %v", recorder.Body.String(), err)
	}
	draftSelection := Obj(Obj(saved["draft"])["shipping_selection"])
	if draftSelection["address_id"] != selection.AddressID || draftSelection["address_version"] != selection.AddressVersion {
		t.Fatalf("draft selection lost: %#v", saved)
	}

	for _, bad := range []string{
		`{"address_id":"x","address_version":"y","extra":true}`,
		`{"address_id":"x"}`,
		`{"address_id":null,"address_version":"y"}`,
	} {
		var parsed shippingSelection
		if err := json.Unmarshal([]byte(bad), &parsed); err == nil {
			t.Fatalf("invalid selection accepted: %s", bad)
		}
	}

	// No selection must not copy the customer archive address and must not call Bridge.
	env.bridge.resetCounts()
	plain := shippingOrderInput(nil, "delivery")
	plainSnapshot, err := env.app.calculate(t.Context(), owner, plain, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	plainHeader := Obj(plainSnapshot["header"])
	if plainSnapshot["address"] != "" || plainHeader["recipient"] != "" || plainHeader["recipient_phone"] != "" || plainSnapshot["shipping_address"] != nil {
		t.Fatalf("archive address leaked into blank selection: %#v", plainSnapshot)
	}
	if health, list, get, put, _ := env.bridge.counts(); health+list+get+put != 0 {
		t.Fatalf("blank selection called bridge: health=%d list=%d get=%d put=%d", health, list, get, put)
	}

	// Pickup ignores and clears any selection, address and recipient fields.
	env.bridge.resetCounts()
	pickup := shippingOrderInput(selection, "pickup")
	pickup.Address = "自提不应保留"
	pickup.Header.Recipient = "自提收件人"
	pickup.Header.RecipientPhone = "100"
	pickupSnapshot, err := env.app.calculate(t.Context(), owner, pickup, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	pickupHeader := Obj(pickupSnapshot["header"])
	if pickupSnapshot["delivery_method"] != "pickup" || pickupSnapshot["address"] != "" ||
		pickupHeader["recipient"] != "" || pickupHeader["recipient_phone"] != "" || pickupSnapshot["shipping_address"] != nil {
		t.Fatalf("pickup retained address fields: %#v", pickupSnapshot)
	}
	if health, list, get, put, _ := env.bridge.counts(); health+list+get+put != 0 {
		t.Fatalf("pickup called bridge: health=%d list=%d get=%d put=%d", health, list, get, put)
	}

	// Same ID content change changes its version and returns 409 address_changed without PUT.
	env.bridge.mutateAddress("7", func(item *shippingAddressEntry) { item.AddressVersion = shippingTestOpaque("v1_", 3) })
	_, err = env.app.calculate(t.Context(), owner, input, false, nil)
	if status, code := shippingAPIErrorStatus(err); status != 409 || code != "address_changed" {
		t.Fatalf("same-ID change got %d %q %v", status, code, err)
	}
	if _, _, _, put, _ := env.bridge.counts(); put != 0 {
		t.Fatal("address_changed retried by writing")
	}
	env.bridge.mutateAddress("7", func(item *shippingAddressEntry) { item.AddressVersion = entry.AddressVersion })

	// A selected direct order is refused when write capability disappears, without adding a contract.
	prepared, err := env.preparedInput(owner, shippingOrderInput(selection, "delivery"))
	if err != nil {
		t.Fatal(err)
	}
	env.bridge.mu.Lock()
	env.bridge.writeEnabled = false
	env.bridge.mu.Unlock()
	env.bridge.resetCounts()
	_, err = env.app.createOrder(t.Context(), owner, prepared, true)
	if status, code := shippingAPIErrorStatus(err); status != 503 || code != "shipping_write_unavailable" {
		t.Fatalf("write-disabled selected order got %d %q %v", status, code, err)
	}
	if len(env.catalog.added) != 0 {
		t.Fatalf("write-disabled selected order added contract: %d", len(env.catalog.added))
	}
	if _, _, _, put, _ := env.bridge.counts(); put != 0 {
		t.Fatal("write-disabled selected order issued PUT")
	}
	var count int
	if err := env.app.DB.QueryRow(`SELECT count(*) FROM orders`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("write-disabled order persisted: count=%d err=%v", count, err)
	}

	// The user may explicitly clear the selection while capability remains off; then ordering succeeds without address writes.
	cleared := shippingOrderInput(nil, "delivery")
	cleared.RequestID = prepared.RequestID
	cleared, err = env.preparedInput(owner, cleared)
	if err != nil {
		t.Fatal(err)
	}
	clearedView, err := env.app.createOrder(t.Context(), owner, cleared, true)
	if err != nil {
		t.Fatalf("explicit blank order after capability loss: %v", err)
	}
	if len(env.catalog.added) != 1 {
		t.Fatalf("blank direct order add count %d", len(env.catalog.added))
	}
	if _, _, get, put, submits := env.bridge.counts(); get != 0 || put != 0 || submits != 0 {
		t.Fatalf("blank direct order called contract shipping: get=%d put=%d submits=%d", get, put, submits)
	}
	if status, _ := shippingOrderStatus(clearedView); status != "not_selected" {
		t.Fatalf("blank order shipping status %q", status)
	}
	sent := env.catalog.added[0]
	if sent["DeliveryAddress"] != "" {
		t.Fatalf("blank order sent archive address: %#v", sent["DeliveryAddress"])
	}
	if _, ok := sent["DeliveryRecipient"]; ok {
		t.Fatalf("unexpected recipient header: %#v", sent)
	}
}
