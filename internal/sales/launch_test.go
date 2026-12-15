package sales

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMissingCatalogAddressBeforeAdminHash(test *testing.T) {
	test.Setenv("SALES_ADMIN_PASSWORD_HASH", "invalid")
	options := launch{"--mode": "zhibang", "--zhibang-url": "", "--db-path": filepath.Join(test.TempDir(), "empty.sqlite")}
	if _, err := options.open(); err == nil || !strings.Contains(err.Error(), "智邦地址未配置") {
		test.Fatal(err)
	}
}

func TestLaunch(test *testing.T) {
	for _, args := range [][]string{{"--mode", "unknown"}, {"--bind", "localhost"}, {"--port", "65536"}, {"--db-path", "file", "--data-root", "dir"}, {"--other"}, {"--web-dist"}} {
		if _, err := parse(args); err == nil {
			test.Fatal(args)
		}
	}
	root := test.TempDir()
	file := filepath.Join(root, "input")
	if err := os.WriteFile(file, []byte("test-password\r\nignored"), 0600); err != nil {
		test.Fatal(err)
	}
	test.Setenv("SALES_ADMIN_PASSWORD_HASH", "invalid")
	test.Setenv("SALES_COOKIE_SECURE", "1")
	test.Setenv("SALES_ORDER_NUMBER_PREFIX", "销售1-")
	test.Setenv("ZHIBANG_URL", "http://127.0.0.1:1")
	test.Setenv("ZHIBANG_CONTRACT_LIST_FIELDS", "env")
	options, err := parse([]string{"--mode", "demo", "--insecure-http", "--data-root", root, "--admin-password-file", file, "--zhibang-url", "http://127.0.0.1:2"})
	if err != nil {
		test.Fatal(err)
	}
	app, err := options.open()
	if err != nil {
		test.Fatal(err)
	}
	defer app.DB.Close()
	if app.Auth.secure || app.Prefix != "销售1-" || app.Settings["ZHIBANG_URL"] != "http://127.0.0.1:2" || app.Settings["ZHIBANG_CONTRACT_LIST_FIELDS"] != "env" {
		test.Fatal("启动参数未覆盖环境")
	}
	if _, err = app.DB.Exec(`INSERT INTO system_settings VALUES('zhibang_url','http://127.0.0.1:3','now'),('zhibang_invoice_terms','{}','now'),('zhibang_advanced','{"ZHIBANG_CONTRACT_LIST_FIELDS":null,"SALES_ORDER_NUMBER_PREFIX":"测试-"}','now')`); err != nil {
		test.Fatal(err)
	}
	settings, err := options.settings(app.DB)
	if err != nil || settings["ZHIBANG_URL"] != "http://127.0.0.1:3" || settings["SALES_ORDER_NUMBER_PREFIX"] != "测试-" {
		test.Fatal(err)
	}
	if _, ok := settings["ZHIBANG_CONTRACT_LIST_FIELDS"]; ok {
		test.Fatal("空覆盖值被环境重新启用")
	}
	handler, err := app.Handler(RegisterCore, RegisterCatalog, RegisterPolicy, RegisterReport)
	if err != nil {
		test.Fatal(err)
	}
	var count int
	if err = app.DB.QueryRow(`SELECT count(*) FROM system_settings WHERE key='zhibang_invoice_terms'`).Scan(&count); err != nil || count != 0 {
		test.Fatal(count, err)
	}
	req := httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(`{"username":"admin","password":"test-password"}`))
	req.Header.Set("Content-Type", "application/json")
	writer := httptest.NewRecorder()
	handler.ServeHTTP(writer, req)
	if writer.Code != 200 {
		test.Fatal(writer.Code, writer.Body.String())
	}
}

func TestReceiptOrdering(test *testing.T) {
	input := orderInput{RequestID: UUID(), CustomerID: 1, Expected: Object{"customer_name": "演示", "lines": []Object{{"code": "A", "name": "B", "product_id": 1, "contract_detail": Object{}}}, "rebate_by_type": Object{"10": 3, "2": 1}}}
	body := string(input.receipt())
	for _, part := range []string{`{"request_id":"`, `"expected":{"customer_name":`, `"rebate_by_type":{"2":1,"10":3}`, `"lines":[{"product_id":1,"code":"A","name":"B"}]`} {
		if !strings.Contains(body, part) {
			test.Fatal(body)
		}
	}
}
