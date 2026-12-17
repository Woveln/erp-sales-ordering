package sales

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func newPolicySchemaTestServer(t *testing.T, db *sql.DB, admin bool) *httptest.Server {
	t.Helper()
	app := &App{DB: db}
	routes := Routes{}
	if err := RegisterPolicy(app, routes); err != nil {
		t.Fatal(err)
	}
	if err := RegisterImport(app, routes); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	user := Identity{Username: "admin", Admin: admin}
	for pattern, handler := range routes {
		h := handler
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if err := h(w, r, user); err != nil {
				if api, ok := err.(*APIError); ok {
					_ = JSON(w, api.Status, api)
					return
				}
				_ = JSON(w, 500, Object{"error": err.Error()})
			}
		})
	}
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func schemaHTTPDo(t *testing.T, method, url, body string, headers map[string][]string) (int, Object) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out Object
	if len(raw) > 0 && Decode(raw, &out) != nil {
		out = Object{"raw": string(raw)}
	}
	return resp.StatusCode, out
}

func TestPolicy0028GiftSequenceIncludesCustomerProductRulesCount(t *testing.T) {
	for _, tc := range []struct {
		name       string
		rowCount   int
		wantNextID int64
	}{
		{name: "single_deleted_gift_from_0018", rowCount: 1, wantNextID: 2},
		{name: "four_deleted_gifts_from_0018", rowCount: 4, wantNextID: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "sales.sqlite")
			db, err := sql.Open("sqlite3", dbPath+"?_foreign_keys=on&_busy_timeout=5000")
			if err != nil {
				t.Fatal(err)
			}
			if err := migrate(db, 17); err != nil {
				t.Fatal(err)
			}
			for i := 1; i <= tc.rowCount; i++ {
				if _, err := db.Exec(
					`INSERT INTO customer_product_rules(customer_id, product_id, rebate_bps, buy_quantity, gift_quantity, gift_product_id, label, updated_at) VALUES(100, ?, 200, 10, 2, ?, '旧组合', '2026-01-01T00:00:00+08:00')`,
					10+i, 80+i,
				); err != nil {
					t.Fatal(err)
				}
			}
			if err := migrate(db, 27); err != nil {
				t.Fatal(err)
			}
			// Simulate legacy coordinate DELETE /api/admin/rules/100/{product} leaving no gift_rules_v2, no gift audit, no gift legacy_rule_records.
			if _, err := db.Exec(`DELETE FROM gift_rules_v2 WHERE scope='customer' AND customer_id=100`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`DELETE FROM rebate_rules WHERE scope='customer_product' AND customer_id=100 AND type_id=1`); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}

			// Upgrade to 0028 via OpenDB, close and reopen to verify persistence.
			upgraded, err := OpenDB(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := upgraded.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := OpenDB(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = reopened.Close() })

			server := newPolicySchemaTestServer(t, reopened, true)
			newHeaders := map[string][]string{PolicySchemaHeader: {PolicySchemaVersion}}

			// Create a new gift rule; its ID must be > rowCount.
			status, body := schemaHTTPDo(t, http.MethodPost, server.URL+"/api/admin/gift-rules",
				`{"scope":"customer","customer_id":100,"product_id":88,"no_auto_gift":true,"tiers":[],"enabled":true}`, newHeaders)
			if status != 200 {
				t.Fatalf("expected 200 creating gift rule, got %d %v", status, body)
			}
			gotID := Int(body["id"])
			if gotID != tc.wantNextID {
				t.Fatalf("expected new gift rule id=%d, got %d", tc.wantNextID, gotID)
			}

			// Old ID 1 with new header must return 404.
			status, _ = schemaHTTPDo(t, http.MethodDelete, server.URL+"/api/admin/gift-rules/1", "", newHeaders)
			if status != 404 {
				t.Fatalf("expected 404 deleting old gift id 1 with new header, got %d", status)
			}

			// New ID with new header must return 204.
			status, _ = schemaHTTPDo(t, http.MethodDelete, server.URL+"/api/admin/gift-rules/"+strings.TrimSpace(jsonText(gotID)), "", newHeaders)
			if status != 204 {
				t.Fatalf("expected 204 deleting new gift id %d, got %d", gotID, status)
			}
		})
	}
}

func TestPolicySchemaWriteProtocolEnforcement(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "sales.sqlite")
	db, err := OpenDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	adminServer := newPolicySchemaTestServer(t, db, true)
	staffServer := newPolicySchemaTestServer(t, db, false)
	newHeaders := map[string][]string{PolicySchemaHeader: {PolicySchemaVersion}}
	acctHeader := base64.RawURLEncoding.EncodeToString([]byte("admin"))

	// Seed a category rebate rule and a customer gift rule with valid header.
	status, rebateBody := schemaHTTPDo(t, http.MethodPost, adminServer.URL+"/api/admin/rebate-rules",
		`{"scope":"category","category":"大类A","type_id":1,"rate_bps":200,"enabled":true}`, newHeaders)
	if status != 200 {
		t.Fatalf("seed rebate failed: %d %v", status, rebateBody)
	}
	status, giftBody := schemaHTTPDo(t, http.MethodPost, adminServer.URL+"/api/admin/gift-rules",
		`{"scope":"all","product_id":88,"no_auto_gift":true,"tiers":[],"enabled":true}`, newHeaders)
	if status != 200 {
		t.Fatalf("seed gift failed: %d %v", status, giftBody)
	}

	// Non-admin must still receive 403 even when X-Policy-Schema is missing.
	status, _ = schemaHTTPDo(t, http.MethodPost, staffServer.URL+"/api/admin/rebate-rules", `{}`, nil)
	if status != 403 {
		t.Fatalf("expected 403 for non-admin without schema header, got %d", status)
	}

	// All write endpoints must reject missing, wrong, and duplicate X-Policy-Schema with 409.
	writeCases := []struct {
		method string
		path   string
		body   string
		extra  map[string][]string
	}{
		{http.MethodPost, "/api/admin/rebate-rules", `{"scope":"category","category":"大类A","type_id":1,"rate_bps":999,"enabled":true}`, nil},
		{http.MethodDelete, "/api/admin/rebate-rules/1", "", nil},
		{http.MethodPost, "/api/admin/gift-rules", `{"scope":"all","product_id":88,"no_auto_gift":true,"tiers":[],"enabled":true}`, nil},
		{http.MethodDelete, "/api/admin/gift-rules/1", "", nil},
		{http.MethodPut, "/api/admin/customer-policies/100", `{"product_id":10}`, nil},
		{http.MethodPost, "/api/admin/freight/manual/1/adopt", `{"expected_revision":null}`, nil},
		{http.MethodPut, "/api/admin/freight/100/10", `{"unit_cents":100,"expected_revision":null}`, nil},
		{http.MethodDelete, "/api/admin/freight/100/10", "", nil},
		{http.MethodPost, "/api/admin/rules/100/10", `{"rebate_bps":200}`, nil},
		{http.MethodDelete, "/api/admin/rules/100/10", "", nil},
		{http.MethodPost, "/api/admin/default-rules/category", `{"category":"大类A","rebate_bps":300}`, nil},
		{http.MethodPost, "/api/admin/default-rules/product/88", `{"gift_buy_qty":10,"gift_qty":1}`, nil},
		{http.MethodDelete, "/api/admin/default-rules/product/88", "", nil},
		{http.MethodPost, "/api/admin/rebate-policies/100/10/1", `{"rate_bps":200}`, nil},
		{http.MethodDelete, "/api/admin/rebate-policies/100/10/1", "", nil},
		{http.MethodPost, "/api/admin/policy-import/rebate", `{"csv":""}`, nil},
		{http.MethodPost, "/api/admin/policy-import/customer-policies/confirm", `{"csv":""}`, map[string][]string{"X-Policy-Expected-Account": {acctHeader}}},
		{http.MethodPost, "/api/admin/freight/import/confirm", `{"content":""}`, nil},
	}

	badHeaderSets := []struct {
		name    string
		headers map[string][]string
	}{
		{name: "missing", headers: nil},
		{name: "wrong_27", headers: map[string][]string{PolicySchemaHeader: {"27"}}},
		{name: "empty", headers: map[string][]string{PolicySchemaHeader: {""}}},
		{name: "comma_list", headers: map[string][]string{PolicySchemaHeader: {"28,28"}}},
		{name: "duplicate_valid", headers: map[string][]string{PolicySchemaHeader: {"28", "28"}}},
		{name: "duplicate_mixed", headers: map[string][]string{PolicySchemaHeader: {"27", "28"}}},
	}

	for _, wc := range writeCases {
		for _, bh := range badHeaderSets {
			merged := map[string][]string{}
			for k, v := range wc.extra {
				merged[k] = append([]string(nil), v...)
			}
			for k, v := range bh.headers {
				merged[k] = append([]string(nil), v...)
			}
			status, resp := schemaHTTPDo(t, wc.method, adminServer.URL+wc.path, wc.body, merged)
			if status != 409 {
				t.Fatalf("%s %s [%s]: expected 409, got %d %v", wc.method, wc.path, bh.name, status, resp)
			}
			if !strings.Contains(Str(resp["error"]), "刷新") {
				t.Fatalf("%s %s [%s]: expected Chinese refresh prompt, got %v", wc.method, wc.path, bh.name, resp)
			}
		}
	}

	// Verify seeded rules were untouched by all rejected writes.
	var rateBps int64
	if err := db.QueryRow(`SELECT rate_bps FROM rebate_rules WHERE scope='category' AND category='大类A'`).Scan(&rateBps); err != nil || rateBps != 200 {
		t.Fatalf("seeded rebate rule mutated: rate=%d err=%v", rateBps, err)
	}
	var giftCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM gift_rules_v2 WHERE scope='all' AND product_id=88`).Scan(&giftCount); err != nil || giftCount != 1 {
		t.Fatalf("seeded gift rule mutated: count=%d err=%v", giftCount, err)
	}

	// Read endpoints and standalone rebate-types dictionary must still work without X-Policy-Schema.
	for _, readPath := range []string{
		"/api/rebate-types",
		"/api/admin/rebate-types",
		"/api/admin/rebate-rules",
		"/api/admin/gift-rules",
		"/api/admin/freight",
		"/api/admin/freight/manual",
		"/api/admin/default-rules",
		"/api/admin/rebate-policies",
		"/api/admin/policy-import/customer-policies/template",
		"/api/admin/freight/import/template",
	} {
		status, _ := schemaHTTPDo(t, http.MethodGet, adminServer.URL+readPath, "", nil)
		if status != 200 {
			t.Fatalf("GET %s without schema header: expected 200, got %d", readPath, status)
		}
	}
	status, _ = schemaHTTPDo(t, http.MethodPost, adminServer.URL+"/api/admin/rebate-types", `{"name":"测试返利"}`, nil)
	if status != 200 {
		t.Fatalf("POST /api/admin/rebate-types without schema header: expected 200, got %d", status)
	}
	// Batch status close without X-Policy-Schema (with valid account header) must still succeed.
	status, _ = schemaHTTPDo(t, http.MethodPost, adminServer.URL+"/api/admin/policy-import/customer-policies/batches/11111111-1111-4111-8111-111111111111/close",
		"", map[string][]string{"X-Policy-Expected-Account": {acctHeader}})
	if status != 200 {
		t.Fatalf("POST batch close without schema header: expected 200, got %d", status)
	}

	// Concurrent old write (missing header) and new write (valid header).
	var wg sync.WaitGroup
	var oldStatus, newStatus int
	wg.Add(2)
	go func() {
		defer wg.Done()
		oldStatus, _ = schemaHTTPDo(t, http.MethodPost, adminServer.URL+"/api/admin/rebate-rules",
			`{"scope":"category","category":"并发类","type_id":1,"rate_bps":500,"enabled":true}`, nil)
	}()
	go func() {
		defer wg.Done()
		newStatus, _ = schemaHTTPDo(t, http.MethodPost, adminServer.URL+"/api/admin/rebate-rules",
			`{"scope":"category","category":"并发类","type_id":1,"rate_bps":300,"enabled":true}`, newHeaders)
	}()
	wg.Wait()
	if oldStatus != 409 || newStatus != 200 {
		t.Fatalf("concurrent write mismatch: old=%d new=%d", oldStatus, newStatus)
	}
	_ = bytes.NewReader(nil)
}
