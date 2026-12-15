package sales

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type importTestCatalog struct {
	CatalogService
	units map[int64]string
}

func (catalog *importTestCatalog) ImportDirectory(ctx context.Context, fresh bool) ([]Object, []Object, string, error) {
	return []Object{{"id": 1, "name": "模拟甲", "code": "A"}, {"id": 2, "name": "模拟乙", "code": "B"}}, []Object{{"id": 9, "code": "P", "name": "模拟点心", "unit": "件", "default_unit_id": 1, "units": catalog.units, "gift_units": catalog.units}}, "demo", nil
}
func (catalog *importTestCatalog) LockSource(source string) (func(), error) { return func() {}, nil }

type importFixture struct {
	app    *App
	router *http.ServeMux
}

func importNewFixture(t *testing.T) importFixture {
	db, err := OpenDB(filepath.Join(t.TempDir(), "imports.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	app := &App{DB: db, Catalog: &importTestCatalog{units: map[int64]string{1: "件", 2: "包"}}}
	routes := Routes{}
	if err := RegisterImport(app, routes); err != nil {
		t.Fatal(err)
	}
	router := http.NewServeMux()
	for pattern, handler := range routes {
		router.HandleFunc(pattern, func(writer http.ResponseWriter, req *http.Request) {
			if err := handler(writer, req, Identity{Username: req.Header.Get("Actor"), Admin: true}); err != nil {
				if api, ok := err.(*APIError); ok {
					JSON(writer, api.Status, api)
				} else {
					JSON(writer, 500, Object{"error": err.Error()})
				}
			}
		})
	}
	return importFixture{app, router}
}
func (fixture importFixture) request(method, path, actor, expected string, input Object) (int, Object) {
	body, _ := json.Marshal(input)
	req := httptest.NewRequest(method, "/api/admin/"+path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Actor", actor)
	if expected != "" {
		req.Header.Set("X-Policy-Expected-Account", base64.RawURLEncoding.EncodeToString([]byte(expected)))
	}
	out := httptest.NewRecorder()
	fixture.router.ServeHTTP(out, req)
	var result Object
	if Decode(out.Body.Bytes(), &result) != nil {
		result = Object{"error": out.Body.String()}
	}
	return out.Code, result
}
func (fixture importFixture) post(path string, input Object) (int, Object) {
	return fixture.request("POST", path, "admin", "admin", input)
}

const importTestRoot = "policy-import/customer-policies/"

func (fixture importFixture) preview(t *testing.T, csv string) Object {
	t.Helper()
	status, result := fixture.post(importTestRoot+"preview", Object{"csv": csv})
	if status != 200 || len(Str(result["preview_token"])) != 64 {
		t.Fatalf("%d %#v", status, result)
	}
	return Object{"csv": csv, "batch_id": UUID(), "preview_token": result["preview_token"]}
}
func (fixture importFixture) count(t *testing.T, table string) int {
	t.Helper()
	var count int
	if err := fixture.app.DB.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestImportConfirmConcurrent(t *testing.T) {
	fixture := importNewFixture(t)
	csv := importCombinedTemplateCSV()
	input := fixture.preview(t, csv)
	var group sync.WaitGroup
	for range 6 {
		group.Go(func() {
			status, result := fixture.post(importTestRoot+"confirm", input)
			if status != 200 || result["code"] != "committed" || Int(result["created"]) != 6 || result["actor"] != "admin" {
				t.Errorf("%d %v", status, result)
			}
		})
	}
	group.Wait()
	for name, want := range map[string]int{"policy_import_batches": 1, "rule_audit": 3, "customer_product_freight_audit": 3, "rebate_rules": 2, "gift_rules_v2": 1} {
		if got := fixture.count(t, name); got != want {
			t.Errorf("%s got %d want %d", name, got, want)
		}
	}
	var audits int
	if err := fixture.app.DB.QueryRow("SELECT count(*) FROM customer_product_freight_audit WHERE batch_id=? AND actor='admin'", input["batch_id"]).Scan(&audits); err != nil || audits != 3 {
		t.Fatal(audits, err)
	}
	status, result := fixture.post(importTestRoot+"preview", Object{"csv": csv})
	if status != 200 || Int(result["unchanged"]) != 6 {
		t.Fatal(status, result)
	}
	input["csv"] = csv + "\n"
	if status, _ := fixture.post(importTestRoot+"confirm", input); status != 409 {
		t.Fatal(status)
	}
	path := importTestRoot + "batches/" + Str(input["batch_id"])
	if status, result := fixture.request("GET", path, "other", "other", nil); status != 404 || result["code"] != "batch_pending" {
		t.Fatal(status, result)
	}
	if status, result := fixture.post(path+"/close", nil); status != 200 || result["code"] != "committed" {
		t.Fatal(status, result)
	}
}

func TestImportRollbackAndFences(t *testing.T) {
	fixture := importNewFixture(t)
	input := fixture.preview(t, importCombinedTemplateCSV())
	db := fixture.app.DB
	if _, err := db.Exec(`CREATE TRIGGER reject_receipt BEFORE INSERT ON policy_import_batches BEGIN SELECT RAISE(ABORT,'test'); END`); err != nil {
		t.Fatal(err)
	}
	if status, result := fixture.post(importTestRoot+"confirm", input); status != 500 {
		t.Fatal(status, result)
	}
	for _, name := range strings.Fields("policy_import_batches rule_audit customer_product_freight_audit rebate_rules gift_rules_v2 customer_product_freight") {
		if fixture.count(t, name) != 0 {
			t.Fatal(name)
		}
	}
	if _, err := db.Exec(`DROP TRIGGER reject_receipt`); err != nil {
		t.Fatal(err)
	}
	if status, result := fixture.post(importTestRoot+"confirm", input); status != 200 {
		t.Fatal(status, result)
	}
	input = fixture.preview(t, importCombinedTemplateCSV())
	fixture.app.Catalog.(*importTestCatalog).units = map[int64]string{1: "件", 3: "包"}
	for range 2 {
		if status, result := fixture.post(importTestRoot+"confirm", input); status != 409 || result["code"] != "preview_stale" {
			t.Fatal(status, result)
		}
	}
	input["batch_id"] = UUID()
	if status, result := fixture.post(importTestRoot+"batches/"+Str(input["batch_id"])+"/close", nil); status != 200 || result["code"] != "batch_closed" {
		t.Fatal(status, result)
	}
	if status, result := fixture.post(importTestRoot+"confirm", input); status != 409 || result["code"] != "batch_closed" {
		t.Fatal(status, result)
	}
}

func TestImportAccountAndIssues(t *testing.T) {
	fixture := importNewFixture(t)
	for expected, code := range map[string]string{"": "import_account_required", "other": "import_account_mismatch"} {
		if status, result := fixture.request("POST", importTestRoot+"confirm", "admin", expected, nil); status != 409 || result["code"] != code {
			t.Fatal(status, result)
		}
	}
	for _, csv := range []string{"", strings.Join(importCombined, ","), "\"broken", strings.Repeat("a", importMaxCSV+1), strings.Replace(importCombinedTemplateCSV(), "1.25", "1.252", 1)} {
		status, result := fixture.post(importTestRoot+"preview", Object{"csv": csv})
		if status != 200 || result["preview_token"] != nil || len(Objects(result["issues"])) == 0 {
			t.Fatal(status, result)
		}
	}
	if fixture.count(t, "policy_import_batches") != 0 {
		t.Fatal("unexpected receipt")
	}
	csv := strings.Join(importRebates, ",") + "\n客户类别,门店,,,,,正常返利,成交额比例,2.50,是,2026-01-01,\n"
	path := "policy-import/rebate-rules/"
	status, preview := fixture.post(path+"preview", Object{"csv": csv})
	if status != 200 || Int(preview["created"]) != 1 {
		t.Fatal(status, preview)
	}
	for index := range 2 {
		if index == 1 {
			_, preview = fixture.post(path+"preview", Object{"csv": csv})
		}
		status, result := fixture.post(path+"confirm", Object{"csv": csv, "preview_token": preview["preview_token"], "batch_id": UUID()})
		if status != 200 || Int(result["unchanged"]) != int64(index) {
			t.Fatal(status, result)
		}
	}
	if fixture.count(t, "rule_audit") != 1 {
		t.Fatal("unchanged written twice")
	}
}

func TestImportDirectAndFreight(t *testing.T) {
	fixture := importNewFixture(t)
	for kind, record := range map[string]string{"category": "门店,0.01,是,,", "rebate": "A,,P,,正常返利,成交额比例,2.5", "product": "P,,10,P,,2,十赠二,1,2,,,", "gift-rules": "指定客户,A,,P,,不自动搭赠,,,,,,,,是,,"} {
		columns, _ := importColumns(kind)
		csv := fmt.Sprintf("%s\n%s\n", strings.Join(columns, ","), record)
		if status, result := fixture.post("policy-import/"+kind, Object{"csv": csv}); status != 200 || Int(result["count"]) != 1 {
			t.Fatal(kind, status, result)
		}
	}
	input := Object{"content": "customer_code,customer_name,product_code,product_name,unit_name,unit_price\nA,,P,,件,12.50\nA,,P,,件,1\nB,,P,,包,1.111\n"}
	if status, result := fixture.post("freight/import/preview", input); status != 200 || Int(Obj(result["summary"])["error"]) != 2 || result["preview_token"] != nil {
		t.Fatal(status, result)
	}
	if status, result := fixture.post("freight/import/confirm", input); status != 400 {
		t.Fatal(status, result)
	}
	if fixture.count(t, "customer_product_freight") != 0 {
		t.Fatal("partial bad batch")
	}
	input["content"] = "customer_code,customer_name,product_code,product_name,unit_name,unit_price\nA,,P,,件,12.50\n"
	status, result := fixture.post("freight/import/preview", input)
	if status != 200 || Int(Obj(result["summary"])["new"]) != 1 {
		t.Fatal(status, result)
	}
	input["preview_token"] = result["preview_token"]
	input["overwrite"] = true
	if status, _ := fixture.post("freight/import/confirm", input); status != 409 {
		t.Fatal("changed option token", status)
	}
	input["overwrite"] = false
	input["preview_token"] = result["preview_token"]
	if status, result := fixture.post("freight/import/confirm", input); status != 200 || Int(result["created"]) != 1 {
		t.Fatal(status, result)
	}
	if status, _ := fixture.post("freight/import/confirm", input); status != 409 {
		t.Fatal("stale receipt", status)
	}
	status, result = fixture.post("freight/import/preview", input)
	if status != 200 || Int(Obj(result["summary"])["unchanged"]) != 1 {
		t.Fatal(status, result)
	}
	input["preview_token"] = result["preview_token"]
	if status, result := fixture.post("freight/import/confirm", input); status != 200 || Int(result["skipped"]) != 1 {
		t.Fatal(status, result)
	}
}
