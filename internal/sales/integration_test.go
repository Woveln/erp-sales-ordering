package sales

import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestJSONErrors(test *testing.T) {
	app := coreApp(test)
	handler, err := app.Handler(RegisterCore)
	if err != nil {
		test.Fatal(err)
	}
	for _, sample := range []struct {
		body, media string
		status      int
		message     string
	}{
		{"{}", "text/plain", 415, "Expected request with `Content-Type: application/json`"},
		{"{}", "application/json", 422, "Failed to deserialize the JSON body into the target type: missing field `username` at line 1 column 2"},
		{"{", "application/json", 400, "Failed to parse the request body as JSON: EOF while parsing an object at line 1 column 1"},
		{"x", "application/json", 400, "Failed to parse the request body as JSON: expected value at line 1 column 1"},
	} {
		req := httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(sample.body))
		req.Header.Set("Content-Type", sample.media)
		writer := httptest.NewRecorder()
		handler.ServeHTTP(writer, req)
		if writer.Code != sample.status || writer.Body.String() != sample.message || writer.Header().Get("Cache-Control") != "no-store" {
			test.Fatal(writer.Code, writer.Body.String())
		}
	}
}

func TestDocumentedRoutes(test *testing.T) {
	app := coreApp(test)
	data, err := os.ReadFile("../../docs/go-parity.md")
	if err != nil {
		test.Fatal(err)
	}
	modules := map[string]Register{"主干": RegisterCore, "A": RegisterCatalog, "C": RegisterPolicy, "D": RegisterImport, "E": RegisterReport}
	routes := map[string]Routes{}
	for name, register := range modules {
		routes[name] = Routes{}
		if err := register(app, routes[name]); err != nil {
			test.Fatal(err)
		}
	}
	entries := regexp.MustCompile("(?m)^\\|([^|]+)\\|([A-Z,]+)\\|`(/[^`]+)`\\|$").FindAllStringSubmatch(string(data), -1)
	var count int
	for _, entry := range entries {
		name, path := entry[1], entry[3]
		for _, method := range strings.Split(entry[2], ",") {
			count++
			if path == "/manual/" || routes[name] == nil {
				continue
			}
			pattern := method + " " + strings.ReplaceAll(path, "{*filename}", "{filename...}")
			if routes[name][pattern] == nil {
				test.Errorf("%s 缺失 %s", name, pattern)
			}
			delete(routes[name], pattern)
		}
	}
	if count != 93 {
		test.Fatal(count)
	}
	for name, extra := range routes {
		for path := range extra {
			test.Errorf("%s 未记录 %s", name, path)
		}
	}
}

func TestFreightImportHTTP(test *testing.T) {
	app := coreApp(test)
	call := demoHTTP(test, app, RegisterCore, RegisterCatalog, RegisterPolicy, RegisterReport, RegisterImport)
	const base = "/api/admin/freight/import/"
	template := call("GET", base+"template", "", 200)
	if template.Body.String() != importFreightTemplate {
		test.Fatal(template.Body.String())
	}
	body := jsonText(Object{"content": "customer_code,customer_name,product_code,product_name,unit_price\nC001,,DEMO-001,,0.01\nC001,,DEMO-002,,123.45\n"})
	preview := call("POST", base+"preview", body, 200)
	if !strings.Contains(preview.Body.String(), `"new":2`) {
		test.Fatal(preview.Body.String())
	}
	if _, err := app.DB.Exec(`CREATE TRIGGER fail_second BEFORE INSERT ON customer_product_freight WHEN NEW.product_id=2 BEGIN SELECT RAISE(ABORT,'second row'); END`); err != nil {
		test.Fatal(err)
	}
	call("POST", base+"confirm", body, 500)
	var count int
	if err := app.DB.QueryRow("SELECT count(*) FROM customer_product_freight").Scan(&count); err != nil || count != 0 {
		test.Fatal(count, err)
	}
	if _, err := app.DB.Exec(`DROP TRIGGER fail_second`); err != nil {
		test.Fatal(err)
	}
	responses := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { responses <- call("POST", base+"confirm", body, 0) }()
	}
	var created, skipped int64
	for range 2 {
		response := <-responses
		var result Object
		if err := Decode(response.Body.Bytes(), &result); err != nil || response.Code != 200 {
			test.Fatal(response.Body.String(), err)
		}
		created += Int(result["created"])
		skipped += Int(result["skipped"])
	}
	if created != 2 || skipped != 2 {
		test.Fatal(created, skipped)
	}
	if err := app.DB.QueryRow(`SELECT sum(unit_cents) FROM customer_product_freight`).Scan(&count); err != nil || count != 12346 {
		test.Fatal(count, err)
	}
}

func demoHTTP(test *testing.T, app *App, modules ...Register) func(string, string, string, int) *httptest.ResponseRecorder {
	test.Helper()
	hash, err := hashPassword("demo-sales-admin")
	if err != nil {
		test.Fatal(err)
	}
	app.Auth.hash = hash
	handler, err := app.Handler(modules...)
	if err != nil {
		test.Fatal(err)
	}
	var cookie *http.Cookie
	call := func(method, path, body string, status int) *httptest.ResponseRecorder {
		test.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		writer := httptest.NewRecorder()
		handler.ServeHTTP(writer, req)
		if status != 0 && writer.Code != status {
			test.Fatalf("%s %s %d %s", method, path, writer.Code, writer.Body.String())
		}
		return writer
	}
	call("GET", "/api/admin/rules", "", 401)
	login := call("POST", "/api/auth/login", `{"username":"admin","password":"demo-sales-admin"}`, 200)
	cookie = login.Result().Cookies()[0]
	return call
}

func TestPolicyHTTP(test *testing.T) {
	app := coreApp(test)
	call := demoHTTP(test, app, RegisterCore, RegisterCatalog, RegisterPolicy, RegisterReport)
	if body := call("GET", "/api/admin/rules", "", 500).Body.String(); body != `{"error":"数据库操作失败"}` {
		test.Fatal(body)
	}
	body := `{"product_id":1,"rebates":[{"type_id":1,"op":"save","expected":null,"value":{"rate_bps":300,"enabled":true}}],"freight":{"expected_unit_cents":null,"unit_cents":125}}`
	call("PUT", "/api/admin/customer-policies/1", body, 200)
	call("PUT", "/api/admin/customer-policies/1", body, 409)
	input := Object{"request_id": UUID(), "customer_id": 1, "header": Object{"invoice_type": "不开票", "invoice_tax_rate": 0}, "items": []Object{{"product_id": 1, "quantity": 2, "freight_unit_cents": 75}}}
	var expected Object
	if err := Decode(call("POST", "/api/quote", jsonText(input), 200).Body.Bytes(), &expected); err != nil {
		test.Fatal(err)
	}
	if Int(expected["freight_cents"]) != 150 || Int(expected["total_cents"]) != 18400 || Int(expected["rebate_cents"]) != 552 {
		test.Fatal(expected)
	}
	input["expected"] = expected
	for range 2 {
		call("POST", "/api/orders", jsonText(input), 200)
	}
	var count int
	if err := app.DB.QueryRow(`SELECT count(*) FROM freight_manual_entries WHERE order_id=? AND quantity=2 AND unit_cents=75`, input["request_id"]).Scan(&count); err != nil || count != 1 {
		test.Fatal(count, err)
	}
}
