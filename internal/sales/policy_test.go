package sales

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/Woveln/erp-sales-ordering"
	_ "github.com/mattn/go-sqlite3"
)

func policyMigrations(t *testing.T, through string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "sales.sqlite")+"?_foreign_keys=on&_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	entries, err := assets.Files.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		if through == "" || name[:4] <= through {
			text, err := assets.Files.ReadFile("migrations/" + name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.Exec(string(text)); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
	}
	return db
}

func policyAdmin() Identity { return Identity{Username: "admin", Admin: true} }

func TestPolicyLateFailureRollsBackAndConcurrentSave(t *testing.T) {
	db := policyMigrations(t, "")
	db.SetMaxOpenConns(4)
	save := policyRoutes(t, db, nil)["PUT /api/admin/customer-policies/{customer_id}"]
	const path = "/api/admin/customer-policies/100"
	params := map[string]string{"customer_id": "100"}
	code, result := policyCall(t, save, "PUT", path, params, `{"product_id":10,"rebates":[{"type_id":1,"op":"save","expected":null,"value":{"rate_bps":300,"enabled":true}}]}`)
	if code != 200 {
		t.Fatalf("initial save %d %v", code, result)
	}
	rule := Obj(Objects(result["rebates"])[0]["rule"])
	stamp, err := json.Marshal(Object{"id": rule["id"], "version": rule["version"], "updated_at": rule["updated_at"]})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"product_id":10,"rebates":[{"type_id":1,"op":"save","expected":` + string(stamp) + `,"value":{"rate_bps":900,"enabled":true}}],"gift":{"op":"save","expected":null,"value":{"no_auto_gift":true,"enabled":true,"tiers":[]}},"freights":[{"expected_revision":null,"expected_unit_cents":null,"unit_cents":125}]}`
	if _, err = db.Exec(`CREATE TRIGGER fail_freight BEFORE INSERT ON customer_product_freight BEGIN SELECT RAISE(ABORT,'injected failure'); END`); err != nil {
		t.Fatal(err)
	}
	code, result = policyCall(t, save, "PUT", path, params, body)
	if code != 500 || result["path"] != "freights.0" || result["error"] != "数据库操作失败" {
		t.Fatalf("late failure %d %v", code, result)
	}
	check := func(expected [6]int) {
		t.Helper()
		var actual [6]int
		err := db.QueryRow(`SELECT version,rate_bps,(SELECT count(*) FROM gift_rules_v2),(SELECT count(*) FROM customer_product_freight),
		 (SELECT count(*) FROM rule_audit),(SELECT count(*) FROM customer_product_freight_audit) FROM rebate_rules`).Scan(&actual[0], &actual[1], &actual[2], &actual[3], &actual[4], &actual[5])
		if err != nil || actual != expected {
			t.Fatalf("state %v want %v err=%v", actual, expected, err)
		}
	}
	check([6]int{1, 300, 0, 0, 1, 0})
	if _, err = db.Exec("DROP TRIGGER fail_freight"); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			req := httptest.NewRequest("PUT", path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(PolicySchemaHeader, PolicySchemaVersion)
			req.SetPathValue("customer_id", "100")
			<-start
			results <- save(httptest.NewRecorder(), req, policyAdmin())
		}()
	}
	close(start)
	var conflicts int
	for range 2 {
		if err := <-results; err != nil {
			var api *APIError
			if !errors.As(err, &api) || api.Status != 409 || api.Path != "rebates.0" {
				t.Fatal(err)
			}
			conflicts++
		}
	}
	if conflicts != 1 {
		t.Fatalf("conflicts=%d", conflicts)
	}
	check([6]int{2, 900, 1, 1, 3, 1})
}

func policyCall(t *testing.T, handler Handler, method, path string, pathValues map[string]string, body string) (int, Object) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if method != "GET" && method != "HEAD" {
		req.Header.Set(PolicySchemaHeader, PolicySchemaVersion)
	}
	for name, value := range pathValues {
		req.SetPathValue(name, value)
	}
	writer := httptest.NewRecorder()
	err := handler(writer, req, policyAdmin())
	if err != nil {
		var api *APIError
		if !errors.As(err, &api) {
			t.Fatalf("unexpected %T %v", err, err)
		}
		return api.Status, Object{"error": api.Message, "path": api.Path}
	}
	if writer.Code == 204 {
		return 204, Object{}
	}
	var result Object
	if err := Decode(writer.Body.Bytes(), &result); err != nil {
		var list []Object
		if err := Decode(writer.Body.Bytes(), &list); err != nil {
			t.Fatalf("decode response %q: %v", writer.Body.String(), err)
		}
		result = Object{"list": list}
	}
	return writer.Code, result
}

func policyGiftFixture(ids ...int64) *policyCatalogStub {
	catalog := &policyCatalogStub{customers: []Object{{"id": int64(100), "name": "模拟客户"}}, raw: map[int64]string{}}
	for _, id := range ids {
		catalog.products = append(catalog.products, Object{"id": id, "name": "模拟商品", "code": "P" + strconv.FormatInt(id, 10), "unit_id": int64(7), "units": []Object{{"unit_id": int64(7), "name": "箱"}}})
		catalog.raw[id] = mainUnitHTML([5]string{"数量组", "箱", "1", "是", "否"})
	}
	return catalog
}

func policyRoutes(t *testing.T, db *sql.DB, catalog CatalogService) Routes {
	t.Helper()
	if catalog == nil {
		catalog = policyGiftFixture(10, 9)
	}
	app := &App{DB: db, Catalog: catalog}
	routes := Routes{}
	if err := RegisterPolicy(app, routes); err != nil {
		t.Fatal(err)
	}
	return routes
}

func TestPolicyLegacyMigrationResolveAndAudit(t *testing.T) {
	db := policyMigrations(t, "0005")
	seed := []string{
		`INSERT INTO customer_category_rebates(category,rate_bps,enabled,updated_at) VALUES('A类',250,1,'2026-01-01T00:00:00+08:00')`,
		`INSERT INTO rebate_rates(customer_id,rate_bps) VALUES(100,500)`,
		`INSERT INTO customer_product_rules(customer_id,product_id,rebate_bps,gift_product_id,buy_quantity,gift_quantity,label,updated_at) VALUES(100,10,1000,20,5,1,'买五赠一','2026-01-01T00:00:00+08:00')`,
		`INSERT INTO product_gift_defaults(product_id,enabled,tiers_json,updated_at) VALUES(10,1,'[{"buy_quantity":10,"gift_product_id":21,"gift_quantity":2,"label":"通用档","repeat":true}]','2026-01-01T00:00:00+08:00')`,
	}
	for _, query := range seed {
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	entries, _ := assets.Files.ReadDir("migrations")
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		if name < "0006" {
			continue
		}
		if name[:4] == "0028" {
			break
		}
		text, _ := assets.Files.ReadFile("migrations/" + name)
		if _, err := db.Exec(string(text)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if strings.HasPrefix(name, "0014_") {
			if _, err := db.Exec(`INSERT INTO rebate_types(id,name) VALUES(2,'陈列费'); INSERT INTO customer_product_rebates(customer_id,product_id,type_id,rate_bps) VALUES(100,10,2,300)`); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := db.Exec(`INSERT INTO customer_product_remarks(customer_id,product_id,remark,version) VALUES(100,10,'到货前联系',? )`, "11111111-1111-4111-8111-111111111111"); err != nil {
		t.Fatal(err)
	}
	var legacy int
	if err := db.QueryRow("SELECT count(*) FROM legacy_rule_records").Scan(&legacy); err != nil {
		t.Fatal(err)
	}
	if legacy != 7 {
		t.Fatalf("migrated archive rows=%d", legacy)
	}
	text28, _ := assets.Files.ReadFile("migrations/0028_policy_purchase_main.sql")
	if _, err := db.Exec(string(text28)); err != nil {
		t.Fatalf("0028: %v", err)
	}
	var resetRebates, resetGifts, resetFreight int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM rebate_rules),(SELECT count(*) FROM gift_rules_v2),(SELECT count(*) FROM customer_product_freight)`).Scan(&resetRebates, &resetGifts, &resetFreight); err != nil || resetRebates != 0 || resetGifts != 0 || resetFreight != 0 {
		t.Fatalf("0028 reset failed: %d %d %d %v", resetRebates, resetGifts, resetFreight, err)
	}
	if _, err := db.Exec(`INSERT INTO rebate_rules(scope,customer_id,product_id,type_id,rate_bps,enabled,version,source,updated_at) VALUES
		('customer_all',100,NULL,1,500,1,1,'manual','2026-01-01T00:00:00+08:00'),
		('customer_product',100,10,1,1000,1,1,'manual','2026-01-01T00:00:00+08:00'),
		('customer_product',100,10,2,300,1,1,'manual','2026-01-01T00:00:00+08:00');
		INSERT INTO gift_rules_v2(scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_at) VALUES
		('customer',100,10,0,'[{"buy_quantity":5,"gift_product_id":20,"gift_quantity":1,"label":"买五赠一","repeat":false}]',1,1,'manual','2026-01-01T00:00:00+08:00'),
		('all',NULL,10,0,'[{"buy_quantity":10,"gift_product_id":21,"gift_quantity":2,"label":"通用档","repeat":true}]',1,1,'manual','2026-01-01T00:00:00+08:00');
		INSERT INTO customer_product_freight(customer_id,product_id,unit_cents) VALUES(100,10,125)`); err != nil {
		t.Fatal(err)
	}
	service := &policyService{&App{DB: db}}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	result, err := service.Resolve(context.Background(), tx, 100, "A类", []PolicyRef{{ProductID: 10, UnitID: 7, Quantity: 10, Eligible: true}, {ProductID: 30, UnitID: 7, Quantity: 10, Eligible: true}}, "2026-06-01")
	if err != nil {
		t.Fatal(err)
	}
	if result.Rebates[0][1].RateBPS != 1000 || result.Rebates[0][2].RateBPS != 300 {
		t.Fatalf("rebates=%#v", result.Rebates[0])
	}
	if result.Rebates[1][1].RateBPS != 500 || result.Rebates[1][1].Source != "customer_default" {
		t.Fatalf("fallback=%#v", result.Rebates[1])
	}
	if len(result.Gifts[0]) != 2 {
		t.Fatalf("gifts=%#v", result.Gifts[0])
	}
	if result.Gifts[0][0].Label != "买五赠一" || result.Gifts[0][1].Label != "通用档" {
		t.Fatalf("gift rules=%#v", result.Gifts[0])
	}
	if result.Freight[freightUnit{10, 0}] != 125 || result.Remarks[10] != "到货前联系" {
		t.Fatalf("freight/remarks=%#v %#v", result.Freight, result.Remarks)
	}
}

func TestPolicyResolveRebatePriorityGiftBlockAndDates(t *testing.T) {
	db := policyMigrations(t, "")
	seed := []string{
		`INSERT INTO rebate_rules(scope,customer_id,product_id,type_id,rate_bps,enabled,version,source,updated_at) VALUES('customer_all',100,NULL,1,500,1,1,'manual','2026-01-01T00:00:00+08:00')`,
		`INSERT INTO rebate_rules(scope,customer_id,product_id,type_id,rate_bps,enabled,version,source,updated_at) VALUES('customer_product',100,10,1,0,1,1,'manual','2026-01-01T00:00:00+08:00')`,
		`INSERT INTO rebate_rules(scope,customer_id,product_id,type_id,rate_bps,enabled,version,source,updated_at) VALUES('customer_product',100,20,1,700,1,1,'manual','2026-01-01T00:00:00+08:00')`,
		`INSERT INTO rebate_rules(scope,customer_id,product_id,type_id,rate_bps,enabled,version,source,updated_at) VALUES('customer_product',100,30,1,900,0,1,'manual','2026-01-01T00:00:00+08:00')`,
		`INSERT INTO gift_rules_v2(scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_at) VALUES('customer',100,10,1,'[]',1,1,'manual','2026-01-01T00:00:00+08:00')`,
		`INSERT INTO gift_rules_v2(scope,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_at) VALUES('all',10,0,'[{"buy_quantity":1,"gift_product_id":9,"gift_quantity":1,"label":"通用","repeat":true}]',1,1,'manual','2026-01-01T00:00:00+08:00')`,
		`INSERT INTO gift_rules_v2(scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,starts_on,version,source,updated_at) VALUES('customer',100,30,0,'[{"buy_quantity":1,"gift_product_id":9,"gift_quantity":1,"label":"未来","repeat":true}]',1,'2027-01-01',1,'manual','2026-01-01T00:00:00+08:00')`,
		`INSERT INTO gift_rules_v2(scope,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_at) VALUES('all',30,0,'[{"buy_quantity":2,"gift_product_id":9,"gift_quantity":1,"label":"通用30","repeat":true}]',1,1,'manual','2026-01-01T00:00:00+08:00')`,
	}
	for _, query := range seed {
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	service := &policyService{&App{DB: db}}
	tx, _ := db.Begin()
	defer tx.Rollback()
	refs := []PolicyRef{{ProductID: 10, UnitID: 7, Quantity: 5, Eligible: true}, {ProductID: 20, UnitID: 5, Quantity: 5, Eligible: true}, {ProductID: 20, UnitID: 8, Quantity: 5, Eligible: true}, {ProductID: 30, UnitID: 1, Quantity: 3, Eligible: true}}
	result, err := service.Resolve(context.Background(), tx, 100, "A类", refs, "2026-06-01")
	if err != nil {
		t.Fatal(err)
	}
	if result.Rebates[0][1].RateBPS != 0 {
		t.Fatalf("explicit zero did not block fallback: %#v", result.Rebates[0])
	}
	if result.Rebates[1][1].RateBPS != 700 || result.Rebates[2][1].RateBPS != 700 {
		t.Fatalf("unit priority=%#v %#v", result.Rebates[1], result.Rebates[2])
	}
	if result.Rebates[3][1].RateBPS != 500 {
		t.Fatalf("disabled rule did not fall back: %#v", result.Rebates[3])
	}
	if len(result.Gifts[0]) != 0 {
		t.Fatalf("blocked general gift leaked: %#v", result.Gifts[0])
	}
	if len(result.Gifts[3]) != 1 || result.Gifts[3][0].Label != "通用30" {
		t.Fatalf("future customer rule or general tier=%#v", result.Gifts[3])
	}
}

func TestPolicyCustomerBundleRollbackSuccessAndPrecision(t *testing.T) {
	db := policyMigrations(t, "")
	routes := policyRoutes(t, db, nil)
	handler := routes["PUT /api/admin/customer-policies/{customer_id}"]
	gift := `{"no_auto_gift":false,"enabled":true,"starts_on":null,"ends_on":null,"tiers":[{"buy_quantity":2,"gift_product_id":9,"gift_quantity":1,"label":"买二赠一","repeat":true,"max_uses":null}]}`
	body := `{"product_id":10,"rebates":[{"type_id":1,"op":"save","expected":null,"value":{"rate_bps":1200,"per_unit_cents":null,"enabled":true,"starts_on":null,"ends_on":null}}],"gift":{"op":"save","expected":null,"value":` + gift + `},"freights":[{"expected_revision":1,"expected_unit_cents":99,"unit_cents":0}]}`
	status, response := policyCall(t, handler, "PUT", "/api/admin/customer-policies/100", map[string]string{"customer_id": "100"}, body)
	if status != 409 || response["path"] != "freights.0" {
		t.Fatalf("expected freight conflict, got %d %#v", status, response)
	}
	for _, table := range []string{"rebate_rules", "gift_rules_v2", "customer_product_freight"} {
		var count int
		if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s rows=%d err=%v", table, count, err)
		}
	}
	body = strings.Replace(body, `"expected_revision":1,"expected_unit_cents":99`, `"expected_revision":null,"expected_unit_cents":null`, 1)
	body = strings.Replace(body, `"freights":[{"expected_revision":null,"expected_unit_cents":null,"unit_cents":0}]}`, `"freights":[{"expected_revision":null,"expected_unit_cents":null,"unit_cents":0}],"remark":{"expected_version":null,"text":"到货前联系"}}`, 1)
	status, response = policyCall(t, handler, "PUT", "/api/admin/customer-policies/100", map[string]string{"customer_id": "100"}, body)
	if status != 200 {
		t.Fatalf("bundle failed %d %#v", status, response)
	}
	rebate := Obj(Objects(response["rebates"])[0]["rule"])
	if Int(rebate["version"]) != 1 || Int(Obj(Objects(response["freights"])[0])["unit_cents"]) != 0 || Obj(response["remark"])["remark"] != "到货前联系" {
		t.Fatalf("bundle response %#v", response)
	}
	var audits int
	db.QueryRow("SELECT count(*) FROM rule_audit").Scan(&audits)
	if audits != 2 {
		t.Fatalf("audits=%d", audits)
	}
	stale := `{"product_id":10,"rebates":[{"type_id":1,"op":"save","expected":null,"value":{"rate_bps":1300,"per_unit_cents":null,"enabled":true}}]}`
	status, response = policyCall(t, handler, "PUT", "/api/admin/customer-policies/100", map[string]string{"customer_id": "100"}, stale)
	if status != 409 || response["path"] != "rebates.0" {
		t.Fatalf("stale baseline %d %#v", status, response)
	}
	var version int
	db.QueryRow("SELECT version FROM rebate_rules WHERE customer_id=100 AND product_id=10").Scan(&version)
	if version != 1 {
		t.Fatalf("rollback changed version=%d", version)
	}
	cases := []struct{ body, path string }{
		{`{"product_id":10,"rebates":[{"type_id":1,"op":"save","expected":null,"value":{"rate_bps":1,"per_unit_cents":1000001,"enabled":true}}]}`, `rebates.0`},
		{`{"product_id":10,"rebates":[{"type_id":1,"unit_id":7,"op":"save","expected":null,"value":{"rate_bps":100,"enabled":true}}]}`, ``},
		{`{"product_id":10,"freights":[{"expected_revision":null,"expected_unit_cents":null,"unit_cents":-1}]}`, `freights.0`},
		{`{"product_id":10,"freights":[{"expected_revision":null,"expected_unit_cents":null,"unit_cents":1000001}]}`, `freights.0`},
		{`{"product_id":10,"freights":[{"expected_revision":null,"expected_unit_cents":null,"unit_cents":1.5}]}`, ``},
		{`{"product_id":10,"freights":[{"unit_cents":0}]}`, ``},
		{`{"product_id":10,"freights":[{"expected_revision":null,"expected_unit_cents":null,"unit_cents":0}],"unknown":1}`, ``},
		{`{"product_id":10,"gift":{"op":"save","expected":null,"value":{"no_auto_gift":false,"enabled":true,"tiers":[{"buy_quantity":1,"gift_product_id":9,"gift_quantity":3,"label":"拆分","split":[{"quantity":1,"business_type":"赠送"}]}]}}}`, `gift`},
	}
	for _, item := range cases {
		status, response = policyCall(t, handler, "PUT", "/api/admin/customer-policies/100", map[string]string{"customer_id": "100"}, item.body)
		if status != 400 || item.path != "" && response["path"] != item.path {
			t.Fatalf("precision case %s => %d %#v", item.body, status, response)
		}
	}
}

func TestPolicyRuleRoutesAuditSplitAndNames(t *testing.T) {
	db := policyMigrations(t, "")
	catalog := policyGiftFixture(10, 21)
	catalog.business = Object{"degraded": false, "options": []Object{{"value": "样品"}}}
	routes := policyRoutes(t, db, catalog)
	status, response := policyCall(t, routes["POST /api/admin/rebate-types"], "POST", "/api/admin/rebate-types", nil, `{"name":"陈列费"}`)
	if status != 200 || Int(response["id"]) != 2 {
		t.Fatalf("add type %d %#v", status, response)
	}
	status, response = policyCall(t, routes["POST /api/admin/rebate-types"], "POST", "/api/admin/rebate-types", nil, `{"name":" 陈列费 "}`)
	if status != 400 || Int(response["id"]) != 2 {
		t.Fatalf("duplicate type %d %#v", status, response)
	}
	if status, _ := policyCall(t, routes["POST /api/admin/rebate-rules"], "POST", "/api/admin/rebate-rules", nil, `{"scope":"customer_product","category":null,"customer_id":100,"product_id":10,"unit_id":7,"type_id":2,"rate_bps":0,"per_unit_cents":250,"enabled":true}`); status != 422 {
		t.Fatalf("legacy unit_id must be rejected, got %d", status)
	}
	body := `{"scope":"customer_product","category":null,"customer_id":100,"product_id":10,"type_id":2,"rate_bps":0,"per_unit_cents":250,"enabled":true,"starts_on":"2026-01-01","ends_on":"2026-12-31"}`
	status, response = policyCall(t, routes["POST /api/admin/rebate-rules"], "POST", "/api/admin/rebate-rules", nil, body)
	if status != 200 || response["customer_name"] != "模拟客户" || response["product_name"] != "模拟商品" || Int(response["version"]) != 1 {
		t.Fatalf("save rebate %d %#v", status, response)
	}
	id := Int(response["id"])
	body = strings.Replace(body, `"rate_bps":0,"per_unit_cents":250`, `"rate_bps":0,"per_unit_cents":0`, 1)
	status, response = policyCall(t, routes["POST /api/admin/rebate-rules"], "POST", "/api/admin/rebate-rules", nil, body)
	if status != 200 || Int(response["version"]) != 2 || Int(response["id"]) != id {
		t.Fatalf("overwrite version %d %#v", status, response)
	}
	status, response = policyCall(t, routes["GET /api/admin/rebate-rules"], "GET", "/api/admin/rebate-rules?search=模拟&enabled=true", nil, "")
	if status != 200 || len(Objects(response["list"])) != 1 {
		t.Fatalf("list/search %d %#v", status, response)
	}
	status, _ = policyCall(t, routes["DELETE /api/admin/rebate-rules/{id}"], "DELETE", "/api/admin/rebate-rules/1", map[string]string{"id": strconv.FormatInt(id, 10)}, "")
	if status != 204 {
		t.Fatalf("delete status=%d", status)
	}
	var audits int
	db.QueryRow("SELECT count(*) FROM rule_audit WHERE action IN ('save','delete')").Scan(&audits)
	if audits != 3 {
		t.Fatalf("audits=%d", audits)
	}

	split := `{"scope":"customer","customer_id":100,"product_id":10,"no_auto_gift":false,"enabled":true,"tiers":[{"buy_quantity":1,"gift_product_id":10,"gift_quantity":2,"label":"拆分","repeat":true,"split":[{"quantity":1,"business_type":"赠送"},{"quantity":1,"business_type":"样品"}]}]}`
	status, response = policyCall(t, routes["POST /api/admin/gift-rules"], "POST", "/api/admin/gift-rules", nil, split)
	if status != 400 || response["error"] != "拆分业务类型「赠送」不在智邦当前可选项内，请修正后重试或停用该规则" {
		t.Fatalf("split option %d %#v", status, response)
	}
	catalog.business = Object{"degraded": false, "options": []Object{{"value": "赠送"}, {"value": "样品"}}}
	status, response = policyCall(t, routes["POST /api/admin/gift-rules"], "POST", "/api/admin/gift-rules", nil, split)
	if status != 200 || len(Objects(response["tiers"])) != 1 {
		t.Fatalf("split save %d %#v", status, response)
	}
	status, response = policyCall(t, routes["POST /api/admin/default-rules/product/{product_id}"], "POST", "/api/admin/default-rules/product/10", map[string]string{"product_id": "10"}, `{"enabled":false,"tiers":[{"buy_quantity":1,"gift_product_id":10,"gift_quantity":2,"label":"拆分","split":[{"quantity":1,"business_type":"赠送"},{"quantity":1,"business_type":"样品"}]}]}`)
	if status != 400 || !strings.Contains(Str(response["error"]), "旧接口不支持拆分") {
		t.Fatalf("legacy split payload %d %#v", status, response)
	}
	if _, err := db.Exec(`INSERT INTO gift_rules_v2(scope,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_at) VALUES('all',20,0,'[{"buy_quantity":1,"gift_product_id":21,"gift_quantity":2,"label":"已存拆分","repeat":true,"split":[{"quantity":1,"business_type":"赠送"},{"quantity":1,"business_type":"样品"}]}]',1,1,'manual','2026-01-01T00:00:00+08:00')`); err != nil {
		t.Fatal(err)
	}
	status, response = policyCall(t, routes["POST /api/admin/default-rules/product/{product_id}"], "POST", "/api/admin/default-rules/product/20", map[string]string{"product_id": "20"}, `{"enabled":true,"tiers":[{"buy_quantity":1,"gift_product_id":21,"gift_quantity":2,"label":"覆盖"}]}`)
	if status != 409 {
		t.Fatalf("legacy split guard %d %#v", status, response)
	}
}

func TestPolicyBulkDisableAndDeleteAreAtomicAndAudited(t *testing.T) {
	db := policyMigrations(t, "")
	routes := policyRoutes(t, db, nil)
	for _, product := range []int{10, 11} {
		if _, err := db.Exec("INSERT INTO rebate_rules(scope,customer_id,product_id,type_id,rate_bps,enabled,version,source,updated_at) VALUES('customer_product',100,?,1,500,1,1,'manual','2026-01-01')", product); err != nil {
			t.Fatal(err)
		}
	}
	status, response := policyCall(t, routes["POST /api/admin/rules/bulk"], "POST", "/api/admin/rules/bulk", nil, `{"kind":"rebate","action":"disable","ids":[1,2]}`)
	if status != 200 || Int(response["changed"]) != 2 {
		t.Fatalf("disable %d %#v", status, response)
	}
	var enabled, version, audits int
	if err := db.QueryRow("SELECT sum(enabled),sum(version) FROM rebate_rules").Scan(&enabled, &version); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT count(*) FROM rule_audit WHERE action='save' AND kind='rebate' AND payload LIKE '%bulk_action%'").Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if enabled != 0 || version != 4 || audits != 2 {
		t.Fatalf("state enabled=%d version=%d audits=%d", enabled, version, audits)
	}
	status, response = policyCall(t, routes["POST /api/admin/rules/bulk"], "POST", "/api/admin/rules/bulk", nil, `{"kind":"rebate","action":"disable","ids":[1,2]}`)
	if status != 200 || Int(response["changed"]) != 0 {
		t.Fatalf("repeated disable should not count changes: %d %#v", status, response)
	}
	if err := db.QueryRow("SELECT count(*) FROM rule_audit WHERE action='save' AND kind='rebate' AND payload LIKE '%bulk_action%'").Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 2 {
		t.Fatalf("repeated disable added audit rows: %d", audits)
	}
	status, _ = policyCall(t, routes["POST /api/admin/rules/bulk"], "POST", "/api/admin/rules/bulk", nil, `{"kind":"rebate","action":"delete","ids":[1,999]}`)
	if status != 404 {
		t.Fatalf("missing row should reject batch, got %d", status)
	}
	var remaining int
	if err := db.QueryRow("SELECT count(*) FROM rebate_rules").Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 2 {
		t.Fatalf("partial delete left %d rows", remaining)
	}
}

func TestPolicyFreightRecordTransactionAndList(t *testing.T) {
	db := policyMigrations(t, "")
	routes := policyRoutes(t, db, nil)
	savePath := "/api/admin/freight/100/10"
	saveParams := map[string]string{"customer_id": "100", "product_id": "10"}
	status, response := policyCall(t, routes["PUT /api/admin/freight/{customer_id}/{product_id}"], "PUT", savePath, saveParams, `{"unit_cents":0,"expected_revision":null}`)
	if status != 200 || Int(response["unit_cents"]) != 0 || Int(response["revision"]) != 1 {
		t.Fatalf("free freight %d %#v", status, response)
	}
	if status, _ = policyCall(t, routes["PUT /api/admin/freight/{customer_id}/{product_id}"], "PUT", savePath, saveParams, `{"unit_cents":9,"expected_revision":null}`); status != 409 {
		t.Fatal(status)
	}
	if status, response = policyCall(t, routes["PUT /api/admin/freight/{customer_id}/{product_id}"], "PUT", savePath, saveParams, `{"unit_cents":125,"expected_revision":1}`); status != 200 || Int(response["revision"]) != 2 {
		t.Fatal(status, response)
	}
	if status, response = policyCall(t, routes["PUT /api/admin/freight/{customer_id}/{product_id}"], "PUT", savePath, saveParams, `{"unit_cents":125,"expected_revision":1}`); status != 409 {
		t.Fatal(status, response)
	}
	if status, _ = policyCall(t, routes["PUT /api/admin/freight/{customer_id}/{product_id}"], "PUT", "/api/admin/freight/100/99", map[string]string{"customer_id": "100", "product_id": "99"}, `{"unit_cents":125,"expected_revision":null}`); status != 400 {
		t.Fatal(status)
	}
	status, response = policyCall(t, routes["GET /api/admin/freight"], "GET", "/api/admin/freight?offset=0", nil, "")
	if status != 200 || len(Objects(response["rates"])) != 1 || response["previous_offset"] != nil || response["next_offset"] != nil {
		t.Fatalf("freight list %d %#v", status, response)
	}
	if status, response = policyCall(t, routes["GET /api/admin/freight"], "GET", "/api/admin/freight?unit_id=7", nil, ""); status != 400 {
		t.Fatalf("unit_id query must be rejected: %d %#v", status, response)
	}
	if status, _ = policyCall(t, routes["DELETE /api/admin/freight/{customer_id}/{product_id}"], "DELETE", "/api/admin/freight/100/10", saveParams, ""); status != 400 {
		t.Fatal(status)
	}
	if status, response = policyCall(t, routes["DELETE /api/admin/freight/{customer_id}/{product_id}"], "DELETE", "/api/admin/freight/100/10?expected_revision=1", saveParams, ""); status != 409 {
		t.Fatal(status, response)
	}
	if status, _ = policyCall(t, routes["DELETE /api/admin/freight/{customer_id}/{product_id}"], "DELETE", "/api/admin/freight/100/10?expected_revision=2", saveParams, ""); status != 204 {
		t.Fatal(status)
	}
	var auditCount int
	if err := db.QueryRow("SELECT count(*) FROM customer_product_freight_audit WHERE unit_id IS NULL").Scan(&auditCount); err != nil || auditCount != 3 {
		t.Fatal(auditCount, err)
	}
	status, response = policyCall(t, routes["PUT /api/admin/freight/{customer_id}/{product_id}"], "PUT", savePath, saveParams, `{"unit_cents":125,"expected_revision":null}`)
	if status != 200 {
		t.Fatal(status, response)
	}
	if _, err := db.Exec(`INSERT INTO orders(id,number,customer_id,state,created_at,snapshot,total_cents,remark,request_body) VALUES('o1','SO-1',100,'pending','2026-06-01T10:00:00+08:00','{}',100,'','{}')`); err != nil {
		t.Fatal(err)
	}
	snapshot := Object{"lines": []Object{{"product_id": 10, "quantity": 2, "freight_source": "manual", "freight_unit_cents": 0}, {"product_id": 11, "quantity": 1, "freight_source": "rule", "freight_unit_cents": 5}}}
	tx, _ := db.Begin()
	service := &policyService{&App{DB: db}}
	if err := service.RecordFreight(context.Background(), tx, "o1", 100, snapshot, "sales"); err != nil {
		t.Fatal(err)
	}
	tx.Rollback()
	var count int
	db.QueryRow("SELECT count(*) FROM freight_manual_entries").Scan(&count)
	if count != 0 {
		t.Fatalf("rollback left freight rows=%d", count)
	}
	tx, _ = db.Begin()
	if err := service.RecordFreight(context.Background(), tx, "o1", 100, snapshot, "sales"); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	db.QueryRow("SELECT count(*) FROM freight_manual_entries").Scan(&count)
	if count != 1 {
		t.Fatalf("recorded freight=%d", count)
	}
	tx, _ = db.Begin()
	if err := service.RecordFreight(context.Background(), tx, "o1", 100, snapshot, "review"); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	var actor string
	db.QueryRow("SELECT count(*),max(created_by) FROM freight_manual_entries").Scan(&count, &actor)
	if count != 1 || actor != "review" {
		t.Fatalf("replace count=%d actor=%s", count, actor)
	}
}

func TestPolicyLegacyEndpointsCompatibility(t *testing.T) {
	db := policyMigrations(t, "")
	if _, err := db.Exec(`INSERT INTO rebate_types(id,name) VALUES(2,'陈列费')`); err != nil {
		t.Fatal(err)
	}
	routes := policyRoutes(t, db, nil)
	status, response := policyCall(t, routes["POST /api/admin/default-rules/category"], "POST", "/api/admin/default-rules/category", nil, `{"category":" VIP ","rate_bps":300,"enabled":true,"starts_on":"2026-01-01","ends_on":"2026-12-31"}`)
	if status != 204 {
		t.Fatalf("category %d %#v", status, response)
	}
	status, response = policyCall(t, routes["GET /api/admin/default-rules"], "GET", "/api/admin/default-rules", nil, "")
	if status != 200 || len(Objects(response["categories"])) != 1 || Obj(Objects(response["categories"])[0])["category"] != "VIP" {
		t.Fatalf("default list %d %#v", status, response)
	}
	status, response = policyCall(t, routes["POST /api/admin/default-rules/product/{product_id}"], "POST", "/api/admin/default-rules/product/10", map[string]string{"product_id": "10"}, `{"enabled":true,"tiers":[{"buy_quantity":3,"gift_product_id":10,"gift_quantity":1,"label":"通用","repeat":true,"max_uses":2}]}`)
	if status != 204 {
		t.Fatalf("product defaults %d %#v", status, response)
	}
	status, response = policyCall(t, routes["POST /api/admin/rebate-policies/{customer_id}/{product_id}/{kind}"], "POST", "/api/admin/rebate-policies/100/20/2", map[string]string{"customer_id": "100", "product_id": "20", "kind": "2"}, `{"rate_bps":0,"per_unit_cents":1000000}`)
	if status != 204 {
		t.Fatalf("rebate policy %d %#v", status, response)
	}
	status, response = policyCall(t, routes["GET /api/admin/rebate-policies"], "GET", "/api/admin/rebate-policies", nil, "")
	policies := Objects(response["list"])
	if status != 200 || len(policies) != 1 || Int(policies[0]["per_unit_cents"]) != 1_000_000 || policies[0]["unit_id"] != nil {
		t.Fatalf("rebate policies %d %#v", status, response)
	}
	status, response = policyCall(t, routes["POST /api/admin/rules/{customer_id}/{product_id}"], "POST", "/api/admin/rules/100/30", map[string]string{"customer_id": "100", "product_id": "30"}, `{"rebate_bps":10000,"rebate_per_unit_cents":null,"gift":{"product_id":31,"buy_quantity":2,"quantity":1,"label":"旧搭赠","repeat":true,"max_uses":null},"enabled":true,"starts_on":null,"ends_on":null}`)
	if status != 200 || Int(response["rebate_bps"]) != 10_000 || response["label"] != "旧搭赠" {
		t.Fatalf("legacy rule %d %#v", status, response)
	}
	request := httptest.NewRequest("GET", "/api/admin/rules", nil)
	err := routes["GET /api/admin/rules"](httptest.NewRecorder(), request, policyAdmin())
	if err == nil || !strings.Contains(err.Error(), "no such column: rebate_bps") {
		t.Fatalf("historical legacy GET error=%v", err)
	}
	status, _ = policyCall(t, routes["DELETE /api/admin/rules/{customer_id}/{product_id}"], "DELETE", "/api/admin/rules/100/30", map[string]string{"customer_id": "100", "product_id": "30"}, "")
	if status != 204 {
		t.Fatalf("legacy delete %d", status)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	service := &policyService{&App{DB: db}}
	resolved, err := service.Resolve(context.Background(), tx, 100, "VIP", []PolicyRef{{ProductID: 20, UnitID: 8, Quantity: 1, Eligible: true}}, "2026-06-01")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Rebates[0][1].RateBPS != 300 || resolved.Rebates[0][1].Source != "category_default" || resolved.Rebates[0][2].PerUnitCents == nil || *resolved.Rebates[0][2].PerUnitCents != 1_000_000 {
		t.Fatalf("legacy resolve %#v", resolved.Rebates[0])
	}
}

func TestPolicyDeletesRemarksAndFreightPrecision(t *testing.T) {
	db := policyMigrations(t, "")
	if _, err := db.Exec(`INSERT INTO rebate_types(id,name) VALUES(2,'陈列费')`); err != nil {
		t.Fatal(err)
	}
	routes := policyRoutes(t, db, nil)
	save := routes["PUT /api/admin/customer-policies/{customer_id}"]
	first := `{"product_id":10,"rebates":[{"type_id":1,"op":"save","expected":null,"value":{"rate_bps":10000,"per_unit_cents":null,"enabled":true,"starts_on":"2024-02-29","ends_on":"2024-02-29"}},{"type_id":2,"op":"save","expected":null,"value":{"rate_bps":0,"per_unit_cents":1000000,"enabled":true,"starts_on":null,"ends_on":null}}],"gift":{"op":"save","expected":null,"value":{"no_auto_gift":false,"enabled":true,"starts_on":null,"ends_on":null,"tiers":[{"buy_quantity":1,"gift_product_id":10,"gift_quantity":1,"label":"测试","repeat":true,"max_uses":null}]}},"freights":[{"expected_revision":null,"expected_unit_cents":null,"unit_cents":1000000}],"remark":{"expected_version":null,"text":"  \uFEFF初始备注  "}}`
	status, response := policyCall(t, save, "PUT", "/api/admin/customer-policies/100", map[string]string{"customer_id": "100"}, first)
	if status != 200 {
		t.Fatalf("precision bundle %d %#v", status, response)
	}
	rebateOps := Objects(response["rebates"])
	if len(rebateOps) != 2 || Int(Obj(rebateOps[1]["rule"])["per_unit_cents"]) != 1_000_000 || Obj(response["remark"])["remark"] != "初始备注" || Int(Obj(Objects(response["freights"])[0])["unit_cents"]) != 1_000_000 {
		t.Fatalf("precision bundle response %#v", response)
	}
	if _, err := db.Exec(`INSERT INTO freight_manual_entries(order_id,order_number,customer_id,product_id,unit_id,unit_cents,quantity,created_at,created_by) VALUES('o1','SO-1',100,10,7,1000000,2,'2026-06-01T10:00:01+08:00','sales')`); err != nil {
		t.Fatal(err)
	}
	status, response = policyCall(t, routes["GET /api/admin/freight/manual"], "GET", "/api/admin/freight/manual?customer_id=100", nil, "")
	if status != 200 || len(Objects(response["entries"])) != 1 || Int(Obj(Objects(response["entries"])[0])["quantity"]) != 2 {
		t.Fatalf("manual freight list %d %#v", status, response)
	}
	manualID := Int(Obj(Objects(response["entries"])[0])["id"])
	status, response = policyCall(t, routes["POST /api/admin/freight/manual/{id}/adopt"], "POST", "/api/admin/freight/manual/"+strconv.FormatInt(manualID, 10)+"/adopt", map[string]string{"id": strconv.FormatInt(manualID, 10)}, `{"expected_revision":1,"unit_cents":1000000}`)
	if status != 200 || Int(response["unit_cents"]) != 1_000_000 {
		t.Fatalf("adopt %d %#v", status, response)
	}
	status, response = policyCall(t, routes["POST /api/admin/freight/manual/{id}/adopt"], "POST", "/api/admin/freight/manual/abc/adopt", map[string]string{"id": "abc"}, "")
	if status != 404 {
		t.Fatalf("bad adopt id %d %#v", status, response)
	}
	stamp0 := Obj(rebateOps[0]["rule"])
	stamp1 := Obj(rebateOps[1]["rule"])
	status, response = policyCall(t, routes["GET /api/admin/customer-policies/{customer_id}"], "GET", "/api/admin/customer-policies/100?product_id=10", map[string]string{"customer_id": "100"}, "")
	if status != 200 || len(Objects(response["list"])) != 1 {
		t.Fatalf("remark list %d %#v", status, response)
	}
	remarkVersion := Str(Obj(Objects(response["list"])[0])["version"])
	var giftID int64
	var giftUpdated string
	if err := db.QueryRow("SELECT id,updated_at FROM gift_rules_v2 WHERE customer_id=100 AND product_id=10").Scan(&giftID, &giftUpdated); err != nil {
		t.Fatal(err)
	}
	second := `{"product_id":10,"rebates":[{"type_id":1,"op":"delete","expected":{"id":` + strconv.FormatInt(Int(stamp0["id"]), 10) + `,"version":1,"updated_at":"` + Str(stamp0["updated_at"]) + `"}},{"type_id":2,"op":"delete","expected":{"id":` + strconv.FormatInt(Int(stamp1["id"]), 10) + `,"version":1,"updated_at":"` + Str(stamp1["updated_at"]) + `"}}],"gift":{"op":"delete","expected":{"id":` + strconv.FormatInt(giftID, 10) + `,"version":1,"updated_at":"` + giftUpdated + `"}},"freights":[{"expected_revision":1,"expected_unit_cents":1000000,"unit_cents":0}],"remark":{"expected_version":"` + remarkVersion + `","text":null}}`
	status, response = policyCall(t, save, "PUT", "/api/admin/customer-policies/100", map[string]string{"customer_id": "100"}, second)
	if status != 200 || Obj(Objects(response["rebates"])[0])["rule"] != nil || response["gift"] != nil || response["remark"] != nil || Int(Obj(Objects(response["freights"])[0])["unit_cents"]) != 0 {
		t.Fatalf("delete bundle %d %#v", status, response)
	}
	var rebates, gifts, remarks, audits int
	db.QueryRow("SELECT count(*) FROM rebate_rules").Scan(&rebates)
	db.QueryRow("SELECT count(*) FROM gift_rules_v2").Scan(&gifts)
	db.QueryRow("SELECT count(*) FROM customer_product_remarks").Scan(&remarks)
	db.QueryRow("SELECT count(*) FROM rule_audit WHERE action='delete'").Scan(&audits)
	if rebates != 0 || gifts != 0 || remarks != 0 || audits != 3 {
		t.Fatalf("delete counts %d %d %d %d", rebates, gifts, remarks, audits)
	}
}

type policyCatalogStub struct {
	customers []Object
	products  []Object
	business  Object
	raw       map[int64]string
}

func (stub *policyCatalogStub) Login(context.Context, string, string) (string, error) { return "", nil }
func (stub *policyCatalogStub) LockSource(string) (func(), error)                     { return func() {}, nil }
func (stub *policyCatalogStub) Customer(context.Context, int64, bool) (Object, error) {
	return stub.customers[0], nil
}
func (stub *policyCatalogStub) Products(context.Context, int64, []int64, bool) ([]Object, error) {
	return stub.products, nil
}
func (stub *policyCatalogStub) UnitScheme(context.Context, int64, int64, int64) (Object, error) {
	return nil, nil
}
func (stub *policyCatalogStub) BusinessTypes(context.Context, bool) Object {
	if stub.business == nil {
		return Object{"degraded": false, "options": []Object{}}
	}
	return stub.business
}
func (stub *policyCatalogStub) Logistics(context.Context, bool) Object { return Object{} }
func (stub *policyCatalogStub) Bridge(_ context.Context, _, path, _ string, _ Object) (Object, error) {
	const prefix = "/v1/raw?path=%2FSYSA%2Fproduct%2Fcontent.asp%3Ford%3D"
	if stub.raw != nil && strings.HasPrefix(path, prefix) {
		if id, err := strconv.ParseInt(strings.TrimPrefix(path, prefix), 10, 64); err == nil {
			return Object{"raw": stub.raw[id]}, nil
		}
	}
	return Object{}, nil
}
func (stub *policyCatalogStub) ImportDirectory(context.Context, bool) ([]Object, []Object, string, error) {
	return stub.customers, stub.products, "shared", nil
}
