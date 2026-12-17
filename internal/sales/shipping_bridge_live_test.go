package sales

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"testing"
	"time"
)

// 与 TestCatalogSimulatedBridge 相同，仅在显式提供本地回环 Bridge 时运行。
// 这里核对真实 Bridge 进程默认关闭收货地址读写时的 fail-closed 行为，绝不连接生产。
func TestShippingSimulatedBridgeReadWriteUnavailable(t *testing.T) {
	base := os.Getenv("CATALOG_TEST_BRIDGE_URL")
	if base == "" {
		t.Skip("未提供本地模拟 Bridge")
	}
	if !regexp.MustCompile(`^http://127\.0\.0\.1:[0-9]+$`).MatchString(base) {
		t.Fatal("仅允许本地模拟 Bridge")
	}
	token := os.Getenv("CATALOG_TEST_BRIDGE_TOKEN")
	client := &http.Client{Timeout: 5 * time.Second}
	request := func(method, path string, body any) (int, Object) {
		t.Helper()
		var payload io.Reader
		if body != nil {
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			payload = bytes.NewReader(encoded)
		}
		req, err := http.NewRequestWithContext(t.Context(), method, base+path, payload)
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		data, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		var doc Object
		if len(data) > 0 {
			if err = Decode(data, &doc); err != nil {
				t.Fatalf("%s 响应无法解析：%v", path, err)
			}
		}
		return response.StatusCode, doc
	}

	status, health := request(http.MethodGet, "/healthz", nil)
	if status != 200 || health["ok"] != true {
		t.Fatalf("healthz：%d %#v", status, health)
	}
	caps, hasCapabilities := Obj(Obj(health["features"])["shipping_addresses"]), false
	if rawFeatures, ok := health["features"].(Object); ok {
		_, hasCapabilities = rawFeatures["shipping_addresses"]
	}
	mode := os.Getenv("CATALOG_TEST_BRIDGE_MODE")
	if mode == "legacy" && !hasCapabilities {
		// The pinned three-layer binary predates the shipping-address protocol:
		// its health response has no capability key and the new endpoints are
		// 404. Keep this assertion separate from the explicit 142-disabled mode.
		for _, path := range []string{"/v1/customers/1/shipping-addresses", "/v1/contracts/48/shipping-address"} {
			status, doc := request(http.MethodGet, path, nil)
			if status != http.StatusNotFound || doc != nil {
				t.Fatalf("旧 Bridge 新路由应为 404：%s %d %#v", path, status, doc)
			}
		}
		entry := shippingAddressFixture()
		putStatus, putDoc := request(http.MethodPut, "/v1/contracts/48/shipping-address", Object{
			"customer_id": json.Number("1"), "address_id": entry.AddressID, "expected_address_version": entry.AddressVersion,
		})
		if putStatus != http.StatusNotFound || putDoc != nil {
			t.Fatalf("旧 Bridge 新 PUT 应为 404：%d %#v", putStatus, putDoc)
		}
	} else if !hasCapabilities {
		t.Fatalf("新版 Bridge 必须显式返回收货地址能力：%#v", health)
	} else {
		read, readOK := caps["read_enabled"].(bool)
		write, writeOK := caps["write_enabled"].(bool)
		if !readOK || !writeOK || read || write {
			t.Fatalf("真实 Bridge 进程默认应关闭收货地址读写：%#v", caps)
		}

		for _, path := range []string{"/v1/customers/1/shipping-addresses", "/v1/contracts/48/shipping-address"} {
			status, doc := request(http.MethodGet, path, nil)
			if status != 500 || Str(Obj(doc["error"])["code"]) != "config_error" {
				t.Fatalf("关闭读时 %s：%d %#v", path, status, doc)
			}
		}
		entry := shippingAddressFixture()
		putStatus, putDoc := request(http.MethodPut, "/v1/contracts/48/shipping-address", Object{
			"customer_id": json.Number("1"), "address_id": entry.AddressID, "expected_address_version": entry.AddressVersion,
		})
		if putStatus != 500 || Str(Obj(putDoc["error"])["code"]) != "config_error" {
			t.Fatalf("关闭写时 PUT：%d %#v", putStatus, putDoc)
		}
	}

	db, err := OpenDB(t.TempDir() + "/live-shipping.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	app := &App{Mode: "zhibang", DB: db}
	app.Shipping = &shippingClient{app: app, base: base, bearer: token, client: client, timeout: 5 * time.Second}
	service := &catalogService{app: app}
	writer := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/customers/1/shipping-addresses", nil)
	req.SetPathValue("customer_id", "1")
	err = service.shippingAddresses(writer, req, Identity{})
	if status, code := shippingAPIErrorStatus(err); status != 503 || code != "shipping_address_unavailable" || writer.Body.Len() != 0 {
		t.Fatalf("关闭能力时销售端列表：%d %q %v %q", status, code, err, writer.Body.String())
	}
}
