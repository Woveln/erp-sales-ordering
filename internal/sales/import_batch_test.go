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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type importTestCatalog struct {
	CatalogService
	units       map[int64]string
	options     func(context.Context, bool) Object
	optionCalls atomic.Int32
}

func (catalog *importTestCatalog) ImportDirectory(ctx context.Context, fresh bool) ([]Object, []Object, string, error) {
	return []Object{{"id": 1, "name": "模拟甲", "code": "A"}, {"id": 2, "name": "模拟乙", "code": "B"}}, []Object{{"id": 9, "code": "P", "name": "模拟点心", "unit": "件", "default_unit_id": 1, "units": catalog.units, "gift_units": catalog.units}}, "demo", nil
}
func (catalog *importTestCatalog) LockSource(source string) (func(), error) { return func() {}, nil }
func (catalog *importTestCatalog) Bridge(context.Context, string, string, string, Object) (Object, error) {
	return Object{"raw": mainUnitHTML([5]string{"数量组", "件", "1", "是", "否"})}, nil
}
func (catalog *importTestCatalog) BusinessTypes(ctx context.Context, refresh bool) Object {
	catalog.optionCalls.Add(1)
	if catalog.options != nil {
		return catalog.options(ctx, refresh)
	}
	return Object{"degraded": false, "options": []any{Object{"value": "赠送"}, Object{"value": "促销"}}}
}

func (catalog *importTestCatalog) optionCount() int { return int(catalog.optionCalls.Load()) }

type importFixture struct {
	app    *App
	router *http.ServeMux
}

func TestImportActiveGiftMainUnit(test *testing.T) {
	fixture, catalog := oldPolicyFixture(test, true)
	set := func(row []string, name, value string) { row[slices.Index(importLegacy45Columns, name)] = value }
	first := make([]string, len(importLegacy45Columns))
	set(first, "客户名称", "测试客户")
	set(first, "销售商品名称", "主品A")
	set(first, "搭赠买入量", "5")
	second := append([]string(nil), first...)
	set(second, "定额返利（元）", "1")
	set(second, "每单位运费（元）", "2")
	set(second, "搭赠买入量", "10")
	set(second, "赠品商品名称", "赠品B")
	set(second, "拆分1数量", "1")
	set(second, "拆分1业务类型", "赠送")
	set(second, "拆分2数量", "1")
	set(second, "拆分2业务类型", "促销")
	file := func() string {
		toCSV := func(row []string) []string { return append(append([]string{}, row[:5]...), row[6:]...) }
		return strings.Join(importCombined, ",") + "\n" + strings.Join(toCSV(first), ",") + "\n" + strings.Join(toCSV(second), ",")
	}
	valid := catalog.rawPages[20]
	input := fixture.preview(test, file())
	catalog.rawPages[20] = mainUnitHTML([5]string{"数量组", "袋", "1", "否", "否"})
	status, preview := fixture.post(importTestRoot+"preview", Object{"csv": file()})
	issues := Objects(preview["issues"])
	if status != 200 || preview["preview_token"] != nil || len(issues) != 1 || issues[0]["code"] != "gift_unit_invalid" || Int(issues[0]["line"]) != 3 {
		test.Fatal(status, preview)
	}
	if status, result := fixture.post(importTestRoot+"confirm", input); status != 409 || result["code"] != "preview_stale" {
		test.Fatal(status, result)
	}
	catalog.rawPages[20] = valid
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
	if method != "GET" && method != "HEAD" {
		req.Header.Set(PolicySchemaHeader, PolicySchemaVersion)
	}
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

func splitImportCSV(split ...string) string {
	row := make([]string, len(importCombined))
	set := func(name, value string) { row[slices.Index(importCombined, name)] = value }
	set("客户名称", "模拟甲")
	set("销售商品名称", "模拟点心")
	set("搭赠买入量", "10")
	set("客户编号", "A")
	set("搭赠适用范围", "指定客户")
	set("自动搭赠安排", "按本页档位赠送")
	set("搭赠规则名称", "拆分测试")
	set("赠送方式", "达标只赠一次")
	set("搭赠启用", "是")
	for index := 0; index+1 < len(split) && index/2 < 10; index += 2 {
		set(fmt.Sprintf("拆分%d数量", index/2+1), split[index])
		set(fmt.Sprintf("拆分%d业务类型", index/2+1), split[index+1])
	}
	return strings.Join(importCombined, ",") + "\n" + strings.Join(row, ",") + "\n"
}

func ordinaryImportCSV(enabled string) string {
	row := make([]string, len(importCombined))
	set := func(name, value string) { row[slices.Index(importCombined, name)] = value }
	set("客户名称", "模拟甲")
	set("销售商品名称", "模拟点心")
	set("返利比例（%）", "2.5")
	set("客户编号", "A")
	if enabled != "" {
		set("搭赠启用", enabled)
	}
	return strings.Join(importCombined, ",") + "\n" + strings.Join(row, ",") + "\n"
}

func legacySplitImportCSV(split ...string) string {
	fields := make([]string, len(importLegacy45Columns))
	set := func(name, value string) { fields[slices.Index(importLegacy45Columns, name)] = value }
	set("客户名称", "模拟甲")
	set("销售商品名称", "模拟点心")
	set("搭赠买入量", "10")
	set("搭赠赠送量", fmt.Sprint(max(1, len(split)/2)))
	set("客户编号", "A")
	set("销售商品编号", "P")
	set("搭赠适用范围", "指定客户")
	set("自动搭赠安排", "按本页档位赠送")
	set("搭赠规则名称", "拆分测试")
	set("赠送方式", "达标只赠一次")
	set("搭赠启用", "是")
	for index := 0; index+1 < len(split) && index/2 < 10; index += 2 {
		set(fmt.Sprintf("拆分%d数量", index/2+1), split[index])
		set(fmt.Sprintf("拆分%d业务类型", index/2+1), split[index+1])
	}
	return strings.Join(importLegacy45Columns, ",") + "\n" + strings.Join(fields, ",") + "\n"
}

func TestImportSplitSegmentsAndLegacyWidths(t *testing.T) {
	fixture := importNewFixture(t)
	for _, segments := range [][]string{{"1", "赠送", "1", "促销"}, {"1", "赠送", "1", "促销", "1", "赠送", "1", "促销", "1", "赠送", "1", "促销", "1", "赠送", "1", "促销", "1", "赠送"}} {
		csv := splitImportCSV(segments...)
		status, preview := fixture.post(importTestRoot+"preview", Object{"csv": csv})
		if status != 200 {
			t.Fatalf("segments %#v status=%d preview=%#v", segments, status, preview)
		}
		if len(Objects(preview["issues"])) != 0 {
			t.Fatalf("segments %#v: %#v", segments, preview["issues"])
		}
		if len(Objects(preview["impacts"])) == 0 {
			t.Fatalf("segments %#v preview %#v counts=%v", segments, preview, preview["count"])
		}
		impact := Objects(preview["impacts"])[0]
		tiers := Objects(impact["new_tiers"])
		if len(tiers) != 1 || len(Objects(tiers[0]["split"])) != len(segments)/2 {
			t.Fatalf("segments %#v impact %#v", segments, impact)
		}
	}
	for _, width := range []int{25, 27, 31} {
		legacyFields := strings.Split(strings.Split(splitImportCSV("1", "赠送", "1", "促销"), "\n")[1], ",")[:width]
		legacy := strings.Join(importCombined[:width], ",") + "\n" + strings.Join(legacyFields, ",") + "\n"
		if _, issues := importParse(legacy, importCombined, true); len(issues) == 0 || issues[0].Code != "csv_header" {
			t.Fatalf("legacy width %d must be rejected, got issues=%v", width, issues)
		}
	}
	legacy47Header := append([]string{"客户名称", "销售商品名称", "销售单位"}, importLegacy45Columns[2:6]...)
	legacy47Header = append(legacy47Header, "赠品单位")
	legacy47Header = append(legacy47Header, importLegacy45Columns[6:]...)
	legacy47 := strings.Join(legacy47Header, ",") + "\n" + strings.Repeat(",", len(legacy47Header)-1) + "\n"
	if _, issues := importParse(legacy47, importCombined, true); len(issues) == 0 || issues[0].Code != "csv_empty" {
		t.Fatalf("legacy 47-col empty template, got issues=%v", issues)
	}
}

func TestImportSplitValidationAndProtection(t *testing.T) {
	fixture := importNewFixture(t)
	for _, csv := range []string{splitImportCSV("1", "未知"), splitImportCSV("0", "赠送", "2", "促销")} {
		_, preview := fixture.post(importTestRoot+"preview", Object{"csv": csv})
		if len(Objects(preview["issues"])) == 0 {
			t.Fatalf("invalid split accepted: %s", csv)
		}
	}
	valid := splitImportCSV("1", "赠送", "1", "促销")
	_, full := fixture.post(importTestRoot+"preview", Object{"csv": valid})
	input := Object{"csv": valid, "batch_id": UUID(), "preview_token": full["preview_token"]}
	if status, result := fixture.post(importTestRoot+"confirm", input); status != 200 || result["code"] != "committed" {
		t.Fatal(status, result)
	}
	var tiers string
	if err := fixture.app.DB.QueryRow("SELECT tiers_json FROM gift_rules_v2 WHERE product_id=9").Scan(&tiers); err != nil || !strings.Contains(tiers, "促销") {
		t.Fatal(tiers, err)
	}
	if status, result := fixture.post(importTestRoot+"preview", Object{"csv": valid}); status != 200 || Int(result["unchanged"]) != 1 {
		t.Fatal(status, result)
	}
}

func TestImportSplitErrorsLocateEachTierAndSum(t *testing.T) {
	fixture := importNewFixture(t)
	for name, csv := range map[string]string{
		"sum":    legacySplitImportCSV("1", "赠送", "2", "促销"),
		"quoted": splitImportCSV("1", "赠送", "1", "不存在’类型"),
	} {
		_, preview := fixture.post(importTestRoot+"preview", Object{"csv": csv})
		issues := Objects(preview["issues"])
		if len(issues) == 0 {
			t.Fatalf("%s accepted", name)
		}
		if name == "sum" && !strings.Contains(Str(issues[0]["message"]), "旧模板") {
			t.Fatalf("sum field %#v", issues[0])
		}
		if name == "quoted" && Str(issues[0]["field"]) != "拆分2业务类型" {
			t.Fatalf("quoted field %#v", issues[0])
		}
	}
}

func TestImportOrdinaryAndDisabledSkipOptions(t *testing.T) {
	fixture := importNewFixture(t)
	catalog := fixture.app.Catalog.(*importTestCatalog)
	catalog.options = func(context.Context, bool) Object { return Object{"degraded": true, "options": []any{}} }
	for _, csv := range []string{ordinaryImportCSV("")} {
		status, result := fixture.post(importTestRoot+"preview", Object{"csv": csv})
		if status != 200 || len(Objects(result["issues"])) != 0 {
			t.Fatalf("offline ordinary: %d %#v", status, result)
		}
	}
	if catalog.optionCount() != 0 {
		t.Fatalf("ordinary requested options: %d", catalog.optionCount())
	}
}

func TestImportExplicitOptionsRejectStaleAndOrdinaryOffline(t *testing.T) {
	fixture := importNewFixture(t)
	catalog := fixture.app.Catalog.(*importTestCatalog)
	available := true
	catalog.options = func(_ context.Context, _ bool) Object {
		if !available {
			return Object{"stale": true, "options": []any{Object{"value": "赠送"}}}
		}
		return Object{"options": []any{Object{"value": "赠送"}, Object{"value": "促销"}}}
	}
	valid := splitImportCSV("1", "赠送", "1", "促销")
	preview := fixture.preview(t, valid)
	available = false
	status, result := fixture.post(importTestRoot+"confirm", preview)
	if status != 409 || result["code"] != "preview_stale" || fixture.count(t, "gift_rules_v2") != 0 {
		t.Fatalf("stale options committed: %d %#v", status, result)
	}
	ordinary := ordinaryImportCSV("")
	if status, result := fixture.post(importTestRoot+"preview", Object{"csv": ordinary}); status != 200 || len(Objects(result["issues"])) != 0 {
		t.Fatalf("ordinary import blocked offline: %d %#v", status, result)
	}
}

func (fixture importFixture) preview(t *testing.T, csv string) Object {
	return fixture.previewOverwrite(t, csv, false)
}
func (fixture importFixture) previewOverwrite(t *testing.T, csv string, overwrite bool) Object {
	t.Helper()
	status, result := fixture.post(importTestRoot+"preview", Object{"csv": csv, "overwrite": overwrite})
	if status != 200 || len(Str(result["preview_token"])) != 64 {
		t.Fatalf("%d %#v", status, result)
	}
	return Object{"csv": csv, "overwrite": overwrite, "batch_id": UUID(), "preview_token": result["preview_token"]}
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
			if status != 200 || result["code"] != "committed" || Int(result["created"]) != 5 || result["actor"] != "admin" {
				t.Errorf("%d %v", status, result)
			}
		})
	}
	group.Wait()
	for name, want := range map[string]int{"policy_import_batches": 1, "rule_audit": 3, "customer_product_freight_audit": 2, "rebate_rules": 2, "gift_rules_v2": 1} {
		if got := fixture.count(t, name); got != want {
			t.Errorf("%s got %d want %d", name, got, want)
		}
	}
	var audits int
	if err := fixture.app.DB.QueryRow("SELECT count(*) FROM customer_product_freight_audit WHERE batch_id=? AND actor='admin'", input["batch_id"]).Scan(&audits); err != nil || audits != 2 {
		t.Fatal(audits, err)
	}
	status, result := fixture.post(importTestRoot+"preview", Object{"csv": csv})
	if status != 200 || Int(result["unchanged"]) != 5 {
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
	input := Object{"content": "customer_code,customer_name,product_code,product_name,unit_price\nA,,P,,12.50\nA,,P,,1\nB,,P,,1.111\n"}
	if status, result := fixture.post("freight/import/preview", input); status != 200 || Int(Obj(result["summary"])["error"]) != 2 || result["preview_token"] != nil {
		t.Fatal(status, result)
	}
	if status, result := fixture.post("freight/import/confirm", input); status != 400 {
		t.Fatal(status, result)
	}
	if fixture.count(t, "customer_product_freight") != 0 {
		t.Fatal("partial bad batch")
	}
	input["content"] = "customer_code,customer_name,product_code,product_name,unit_price\nA,,P,,12.50\n"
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
