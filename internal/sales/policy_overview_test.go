package sales

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http/httptest"
	"testing"
)

type overviewCatalogStub struct {
	customers    []Object
	products     []Object
	directoryErr error
	calls        map[string]int
}

func (stub *overviewCatalogStub) record(method string) {
	if stub.calls == nil {
		stub.calls = map[string]int{}
	}
	stub.calls[method]++
}

func (stub *overviewCatalogStub) Login(context.Context, string, string) (string, error) {
	stub.record("Login")
	return "", nil
}
func (stub *overviewCatalogStub) Customer(context.Context, int64, bool) (Object, error) {
	stub.record("Customer")
	return nil, errors.New("不能逐客户查询")
}
func (stub *overviewCatalogStub) Products(context.Context, int64, []int64, bool) ([]Object, error) {
	stub.record("Products")
	return nil, errors.New("不能逐商品查询")
}
func (stub *overviewCatalogStub) UnitScheme(context.Context, int64, int64, int64) (Object, error) {
	stub.record("UnitScheme")
	return nil, nil
}
func (stub *overviewCatalogStub) BusinessTypes(context.Context, bool) Object {
	stub.record("BusinessTypes")
	return Object{}
}
func (stub *overviewCatalogStub) Logistics(context.Context, bool) Object {
	stub.record("Logistics")
	return Object{}
}
func (stub *overviewCatalogStub) Bridge(context.Context, string, string, string, Object) (Object, error) {
	stub.record("Bridge")
	return nil, errors.New("不能调用 Bridge")
}
func (stub *overviewCatalogStub) ImportDirectory(context.Context, bool) ([]Object, []Object, string, error) {
	stub.record("ImportDirectory")
	if stub.directoryErr != nil {
		return nil, nil, "", stub.directoryErr
	}
	return stub.customers, stub.products, "stub", nil
}

type overviewOutboundCatalog struct {
	calls map[string]int
}

func (catalog *overviewOutboundCatalog) record(method string) {
	if catalog.calls == nil {
		catalog.calls = map[string]int{}
	}
	catalog.calls[method]++
}
func (catalog *overviewOutboundCatalog) Login(context.Context, string, string) (string, error) {
	catalog.record("Login")
	return "", nil
}
func (catalog *overviewOutboundCatalog) Customer(context.Context, int64, bool) (Object, error) {
	catalog.record("Customer")
	return nil, errors.New("不能逐客户查询")
}
func (catalog *overviewOutboundCatalog) Products(context.Context, int64, []int64, bool) ([]Object, error) {
	catalog.record("Products")
	return nil, errors.New("不能逐商品查询")
}
func (catalog *overviewOutboundCatalog) UnitScheme(context.Context, int64, int64, int64) (Object, error) {
	catalog.record("UnitScheme")
	return nil, nil
}
func (catalog *overviewOutboundCatalog) BusinessTypes(context.Context, bool) Object {
	catalog.record("BusinessTypes")
	return Object{}
}
func (catalog *overviewOutboundCatalog) Logistics(context.Context, bool) Object {
	catalog.record("Logistics")
	return Object{}
}
func (catalog *overviewOutboundCatalog) Bridge(context.Context, string, string, string, Object) (Object, error) {
	catalog.record("Bridge")
	return nil, errors.New("不能调用 Bridge")
}

func policyOverviewCall(t *testing.T, routes Routes, user Identity) (int, *httptest.ResponseRecorder, Object) {
	t.Helper()
	handler := routes["GET /api/admin/customer-policy-overview"]
	if handler == nil {
		t.Fatal("缺少 GET /api/admin/customer-policy-overview 路由")
	}
	req := httptest.NewRequest("GET", "/api/admin/customer-policy-overview", nil)
	writer := httptest.NewRecorder()
	err := handler(writer, req, user)
	if err != nil {
		var api *APIError
		if !errors.As(err, &api) {
			t.Fatalf("unexpected %T %v", err, err)
		}
		return api.Status, writer, Object{"error": api.Message}
	}
	var body Object
	if err := Decode(writer.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response %q: %v", writer.Body.String(), err)
	}
	return writer.Code, writer, body
}

func overviewFindByID(t *testing.T, rows []Object, id int64) Object {
	t.Helper()
	var found Object
	for _, row := range rows {
		if Int(row["id"]) == id {
			if found != nil {
				t.Fatalf("重复出现 ID %d", id)
			}
			found = row
		}
	}
	if found == nil {
		t.Fatalf("缺少 ID %d：%#v", id, rows)
	}
	return found
}

func overviewCustomerByID(t *testing.T, body Object, id int64) Object {
	t.Helper()
	return overviewFindByID(t, Objects(body["customers"]), id)
}

func overviewExec(t *testing.T, db *sql.DB, queries ...string) {
	t.Helper()
	for _, query := range queries {
		if _, err := db.Exec(query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
}

func TestCustomerPolicyOverviewAggregatesBatchNamesAndHistory(t *testing.T) {
	db := policyMigrations(t, "")
	overviewExec(t, db,
		`INSERT INTO rebate_types(id,name) VALUES(2,'促销返利')`,
		`INSERT INTO rebate_rules(id,scope,category,customer_id,product_id,unit_id,type_id,rate_bps,per_unit_cents,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
		 VALUES(1,'customer_all',NULL,200,NULL,NULL,1,300,NULL,1,'2026-01-01',NULL,1,'manual','admin','2026-12-16T09:00:00+08:00')`,
		`INSERT INTO rebate_rules(id,scope,category,customer_id,product_id,unit_id,type_id,rate_bps,per_unit_cents,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
		 VALUES(2,'customer_product',NULL,200,10,7,2,0,500,0,NULL,'2020-01-01',3,'import','admin','2026-12-16T09:00:00+08:00')`,
		`INSERT INTO rebate_rules(id,scope,category,customer_id,product_id,unit_id,type_id,rate_bps,per_unit_cents,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
		 VALUES(3,'customer_product',NULL,200,10,6,1,150,NULL,1,NULL,NULL,1,'manual','admin','2026-12-16T09:00:00+08:00')`,
		`INSERT INTO rebate_rules(id,scope,category,customer_id,product_id,unit_id,type_id,rate_bps,per_unit_cents,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
		 VALUES(4,'customer_product',NULL,100,10,7,1,200,NULL,1,NULL,NULL,1,'manual','admin','2026-12-16T09:00:00+08:00')`,
		`INSERT INTO rebate_rules(id,scope,category,customer_id,product_id,unit_id,type_id,rate_bps,per_unit_cents,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
		 VALUES(5,'category','A类',NULL,NULL,NULL,1,100,NULL,1,NULL,NULL,1,'manual','admin','2026-12-16T09:00:00+08:00')`,
		`INSERT INTO gift_rules_v2(id,scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
		 VALUES(1,'customer',200,10,0,'[{"buy_quantity":10,"gift_product_id":20,"gift_quantity":2,"label":"买十送二","repeat":true,"max_uses":2,"buy_unit_id":7,"gift_unit_id":1,"split":[{"quantity":1,"business_type":"赠送"},{"quantity":1,"business_type":"促销赠送"}]},{"buy_quantity":5,"gift_product_id":10,"gift_quantity":1,"label":"买五送一","repeat":false,"max_uses":null,"buy_unit_id":null,"gift_unit_id":null}]',1,NULL,NULL,2,'manual','admin','2026-12-16T09:00:00+08:00')`,
		`INSERT INTO gift_rules_v2(id,scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
		 VALUES(2,'customer',200,30,1,'[]',0,'2025-01-01','2025-12-31',1,'import','admin','2026-12-16T09:00:00+08:00')`,
		`INSERT INTO gift_rules_v2(id,scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
		 VALUES(3,'all',NULL,10,0,'[{"buy_quantity":1,"gift_product_id":20,"gift_quantity":1,"label":"全局","repeat":false}]',1,NULL,NULL,1,'manual','admin','2026-12-16T09:00:00+08:00')`,
		`INSERT INTO gift_rules_v2(id,scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
		 VALUES(4,'customer',100,10,0,'[{"buy_quantity":2,"gift_product_id":20,"gift_quantity":1,"label":"客户甲赠","repeat":true,"max_uses":null,"buy_unit_id":7,"gift_unit_id":2}]',1,NULL,NULL,1,'manual','admin','2026-12-16T09:00:00+08:00')`,
		`INSERT INTO customer_product_freight(customer_id,product_id,unit_id,unit_cents) VALUES(400,10,6,100)`,
	)
	catalog := &overviewCatalogStub{
		customers: []Object{
			{"id": int64(100), "name": "客户甲", "code": "C100"},
			{"id": int64(200), "name": "客户乙", "code": "C200"},
			{"id": int64(400), "name": "仅运费客户", "code": "C400"},
		},
		products: []Object{
			{"id": int64(10), "name": "商品十", "code": "P10", "units": map[int64]string{6: "件", 7: "箱"}, "gift_units": map[int64]string{6: "件", 7: "箱"}},
			{"id": int64(20), "name": "赠品二十", "code": "P20", "units": map[int64]string{1: "袋", 2: "大袋"}, "gift_units": map[int64]string{1: "袋", 2: "大袋"}},
			{"id": int64(30), "name": "商品三十", "code": "P30", "units": map[int64]string{7: "箱"}},
		},
	}
	status, writer, body := policyOverviewCall(t, policyRoutes(t, db, catalog), policyAdmin())
	if status != 200 || writer.Code != 200 {
		t.Fatalf("status=%d body=%s", status, writer.Body.String())
	}
	if writer.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control=%q", writer.Header().Get("Cache-Control"))
	}
	customers := Objects(body["customers"])
	if len(customers) != 2 || Int(customers[0]["id"]) != 100 || Int(customers[1]["id"]) != 200 {
		t.Fatalf("customers=%#v", customers)
	}
	for _, customer := range customers {
		if name := Str(customer["name"]); name == "" {
			t.Fatalf("unexpected missing name: %#v", customer)
		}
		if customer["name_missing"] != false {
			t.Fatalf("name_missing=%#v", customer["name_missing"])
		}
	}
	customer200 := overviewCustomerByID(t, body, 200)
	if customer200["name"] != "客户乙" || customer200["code"] != "C200" {
		t.Fatalf("customer200=%#v", customer200)
	}
	rebates200 := Objects(customer200["rebate_rules"])
	if len(rebates200) != 3 || Int(rebates200[0]["id"]) != 1 || Str(rebates200[0]["scope"]) != "customer_all" {
		t.Fatalf("rebates200=%#v", rebates200)
	}
	allRule := overviewFindByID(t, rebates200, 1)
	if allRule["product_id"] != nil || allRule["product_name"] != nil || allRule["product_code"] != nil || allRule["product_missing"] != false ||
		allRule["unit_id"] != nil || allRule["unit_name"] != nil || allRule["unit_name_missing"] != false ||
		Int(allRule["type_id"]) != 1 || allRule["type_name"] != "正常返利" || allRule["type_missing"] != false ||
		Int(allRule["rate_bps"]) != 300 || allRule["per_unit_cents"] != nil || allRule["enabled"] != true ||
		allRule["starts_on"] != "2026-01-01" || allRule["ends_on"] != nil || Int(allRule["version"]) != 1 ||
		allRule["source"] != "manual" || allRule["updated_by"] != "admin" || allRule["customer_name"] != "客户乙" {
		t.Fatalf("customer_all rule=%#v", allRule)
	}
	disabled := overviewFindByID(t, rebates200, 2)
	if disabled["scope"] != "customer_product" || Int(disabled["product_id"]) != 10 || disabled["product_name"] != "商品十" ||
		disabled["product_code"] != "P10" || disabled["product_missing"] != false || Int(disabled["unit_id"]) != 7 ||
		disabled["unit_name"] != "箱" || disabled["unit_name_missing"] != false || Int(disabled["type_id"]) != 2 ||
		disabled["type_name"] != "促销返利" || disabled["type_missing"] != false || Int(disabled["rate_bps"]) != 0 ||
		Int(disabled["per_unit_cents"]) != 500 || disabled["enabled"] != false || disabled["starts_on"] != nil ||
		disabled["ends_on"] != "2020-01-01" || Int(disabled["version"]) != 3 || disabled["source"] != "import" {
		t.Fatalf("disabled/expired rule=%#v", disabled)
	}
	unitRule := overviewFindByID(t, rebates200, 3)
	if Int(unitRule["unit_id"]) != 6 || unitRule["unit_name"] != "件" || unitRule["unit_name_missing"] != false || unitRule["type_name"] != "正常返利" {
		t.Fatalf("multi-unit rule=%#v", unitRule)
	}
	gifts200 := Objects(customer200["gift_rules"])
	if len(gifts200) != 2 {
		t.Fatalf("gifts200=%#v", gifts200)
	}
	gift := overviewFindByID(t, gifts200, 1)
	if gift["scope"] != "customer" || Int(gift["customer_id"]) != 200 || gift["customer_name"] != "客户乙" ||
		Int(gift["product_id"]) != 10 || gift["product_name"] != "商品十" || gift["product_code"] != "P10" ||
		gift["product_missing"] != false || gift["no_auto_gift"] != false || gift["enabled"] != true ||
		gift["starts_on"] != nil || gift["ends_on"] != nil || Int(gift["version"]) != 2 ||
		gift["source"] != "manual" || gift["updated_by"] != "admin" {
		t.Fatalf("gift rule=%#v", gift)
	}
	tiers := Objects(gift["tiers"])
	if len(tiers) != 2 {
		t.Fatalf("tiers=%#v", tiers)
	}
	splitTier := tiers[0]
	if Int(splitTier["buy_quantity"]) != 10 || Int(splitTier["buy_unit_id"]) != 7 || splitTier["buy_unit_name"] != "箱" ||
		splitTier["buy_unit_name_missing"] != false || Int(splitTier["gift_product_id"]) != 20 ||
		splitTier["gift_product_name"] != "赠品二十" || splitTier["gift_product_code"] != "P20" ||
		splitTier["gift_product_missing"] != false || Int(splitTier["gift_quantity"]) != 2 ||
		Int(splitTier["gift_unit_id"]) != 1 || splitTier["gift_unit_name"] != "袋" ||
		splitTier["gift_unit_name_missing"] != false || splitTier["repeat"] != true ||
		Int(splitTier["max_uses"]) != 2 || splitTier["label"] != "买十送二" {
		t.Fatalf("split tier=%#v", splitTier)
	}
	segments := Objects(splitTier["split"])
	if len(segments) != 2 || len(segments[0]) != 2 || Int(segments[0]["quantity"]) != 1 ||
		segments[0]["business_type"] != "赠送" || Int(segments[1]["quantity"]) != 1 ||
		segments[1]["business_type"] != "促销赠送" {
		t.Fatalf("split=%#v", splitTier["split"])
	}
	plainTier := tiers[1]
	if Int(plainTier["buy_quantity"]) != 5 || plainTier["buy_unit_id"] != nil || plainTier["buy_unit_name"] != nil ||
		plainTier["buy_unit_name_missing"] != false || Int(plainTier["gift_product_id"]) != 10 ||
		plainTier["gift_product_name"] != "商品十" || plainTier["gift_product_code"] != "P10" ||
		plainTier["gift_product_missing"] != false || Int(plainTier["gift_quantity"]) != 1 ||
		plainTier["gift_unit_id"] != nil || plainTier["gift_unit_name"] != nil ||
		plainTier["gift_unit_name_missing"] != false || plainTier["repeat"] != false ||
		plainTier["max_uses"] != nil || plainTier["label"] != "买五送一" || len(Objects(plainTier["split"])) != 0 {
		t.Fatalf("plain tier=%#v", plainTier)
	}
	blocked := overviewFindByID(t, gifts200, 2)
	if blocked["no_auto_gift"] != true || blocked["enabled"] != false || blocked["starts_on"] != "2025-01-01" ||
		blocked["ends_on"] != "2025-12-31" || blocked["product_name"] != "商品三十" ||
		blocked["product_code"] != "P30" || blocked["product_missing"] != false || len(Objects(blocked["tiers"])) != 0 {
		t.Fatalf("no_auto_gift/expired rule=%#v", blocked)
	}
	customer100 := overviewCustomerByID(t, body, 100)
	if len(Objects(customer100["rebate_rules"])) != 1 || len(Objects(customer100["gift_rules"])) != 1 {
		t.Fatalf("customer100=%#v", customer100)
	}
	gift100 := Objects(customer100["gift_rules"])[0]
	tier100 := Objects(gift100["tiers"])[0]
	if tier100["buy_unit_name"] != "箱" || tier100["gift_unit_name"] != "大袋" || tier100["gift_unit_name_missing"] != false {
		t.Fatalf("customer100 tier=%#v", tier100)
	}
	if catalog.calls["ImportDirectory"] != 1 || catalog.calls["Customer"] != 0 || catalog.calls["Products"] != 0 ||
		catalog.calls["Bridge"] != 0 || catalog.calls["UnitScheme"] != 0 || catalog.calls["BusinessTypes"] != 0 ||
		catalog.calls["Logistics"] != 0 {
		t.Fatalf("catalog calls=%#v", catalog.calls)
	}
}

func TestCustomerPolicyOverviewEmptyAndExcludedScopes(t *testing.T) {
	db := policyMigrations(t, "")
	overviewExec(t, db,
		`INSERT INTO rebate_rules(scope,category,customer_id,product_id,type_id,rate_bps,enabled,version,source,updated_by,updated_at)
		 VALUES('category','A类',NULL,NULL,1,100,1,1,'manual','admin','2026-12-16T09:00:00+08:00')`,
		`INSERT INTO gift_rules_v2(scope,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_by,updated_at)
		 VALUES('all',10,0,'[{"buy_quantity":1,"gift_product_id":20,"gift_quantity":1,"label":"全局","repeat":false}]',1,1,'manual','admin','2026-12-16T09:00:00+08:00')`,
		`INSERT INTO customer_product_freight(customer_id,product_id,unit_id,unit_cents) VALUES(400,10,6,100)`,
	)
	catalog := &overviewCatalogStub{
		customers: []Object{{"id": int64(400), "name": "仅运费客户", "code": "C400"}},
		products:  []Object{{"id": int64(10), "name": "商品十", "code": "P10", "units": map[int64]string{6: "件"}}},
	}
	status, writer, _ := policyOverviewCall(t, policyRoutes(t, db, catalog), policyAdmin())
	if status != 200 || writer.Code != 200 || writer.Body.String() != `{"customers":[]}` {
		t.Fatalf("status=%d body=%q", status, writer.Body.String())
	}
	if catalog.calls["ImportDirectory"] != 0 || catalog.calls["Customer"] != 0 || catalog.calls["Products"] != 0 || catalog.calls["Bridge"] != 0 {
		t.Fatalf("empty overview made catalog calls: %#v", catalog.calls)
	}
	status, writer, _ = policyOverviewCall(t, policyRoutes(t, policyMigrations(t, ""), nil), policyAdmin())
	if status != 200 || writer.Body.String() != `{"customers":[]}` {
		t.Fatalf("empty database status=%d body=%q", status, writer.Body.String())
	}
}

func TestCustomerPolicyOverviewMissingDirectoryAndHistoricalTiers(t *testing.T) {
	db := policyMigrations(t, "")
	if _, err := db.Exec("PRAGMA foreign_keys=OFF"); err != nil {
		t.Fatal(err)
	}
	overviewExec(t, db,
		`INSERT INTO rebate_rules(id,scope,category,customer_id,product_id,unit_id,type_id,rate_bps,per_unit_cents,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
		 VALUES(10,'customer_product',NULL,501,777,8,99,250,NULL,1,NULL,NULL,1,'manual','admin','2026-12-16T09:00:00+08:00')`,
		`INSERT INTO rebate_rules(id,scope,category,customer_id,product_id,unit_id,type_id,rate_bps,per_unit_cents,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
		 VALUES(11,'customer_all',NULL,501,NULL,NULL,1,100,NULL,1,NULL,NULL,1,'manual','admin','2026-12-16T09:00:00+08:00')`,
		`INSERT INTO rebate_rules(id,scope,category,customer_id,product_id,unit_id,type_id,rate_bps,per_unit_cents,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
		 VALUES(12,'customer_product',NULL,502,10,99,1,120,NULL,0,NULL,'2020-01-01',4,'legacy','admin','2026-12-16T09:00:00+08:00')`,
		`INSERT INTO gift_rules_v2(id,scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
		 VALUES(10,'customer',502,10,0,'[{"buy_quantity":3,"gift_product_id":888,"gift_quantity":1,"label":"旧档","repeat":true},{"buy_quantity":2,"gift_product_id":10,"gift_quantity":1,"label":"赠品单位缺失","repeat":false,"buy_unit_id":6,"gift_unit_id":8},{"buy_quantity":4,"gift_product_id":10,"gift_quantity":1,"label":"单位字典回退","repeat":false,"gift_unit_id":7}]',1,NULL,NULL,5,'legacy','admin','2026-12-16T09:00:00+08:00')`,
	)
	if _, err := db.Exec("PRAGMA foreign_keys=ON"); err != nil {
		t.Fatal(err)
	}
	catalog := &overviewCatalogStub{
		customers: []Object{{"id": int64(502), "name": "客户五零二", "code": "C502"}},
		products:  []Object{{"id": int64(10), "name": "商品十", "code": "P10", "units": map[int64]string{6: "件", 7: "箱"}}},
	}
	status, writer, body := policyOverviewCall(t, policyRoutes(t, db, catalog), policyAdmin())
	if status != 200 {
		t.Fatalf("status=%d body=%s", status, writer.Body.String())
	}
	customers := Objects(body["customers"])
	if len(customers) != 2 || Int(customers[0]["id"]) != 501 || Int(customers[1]["id"]) != 502 {
		t.Fatalf("customers=%#v", customers)
	}
	missingCustomer := overviewCustomerByID(t, body, 501)
	if missingCustomer["name"] != nil || missingCustomer["code"] != nil || missingCustomer["name_missing"] != true {
		t.Fatalf("missing customer=%#v", missingCustomer)
	}
	missingProduct := overviewFindByID(t, Objects(missingCustomer["rebate_rules"]), 10)
	if Int(missingProduct["product_id"]) != 777 || missingProduct["product_name"] != nil || missingProduct["product_code"] != nil ||
		missingProduct["product_missing"] != true || Int(missingProduct["unit_id"]) != 8 || missingProduct["unit_name"] != nil ||
		missingProduct["unit_name_missing"] != true || Int(missingProduct["type_id"]) != 99 ||
		missingProduct["type_name"] != nil || missingProduct["type_missing"] != true || missingProduct["customer_name"] != nil {
		t.Fatalf("missing product rule=%#v", missingProduct)
	}
	allRule := overviewFindByID(t, Objects(missingCustomer["rebate_rules"]), 11)
	if allRule["product_id"] != nil || allRule["product_name"] != nil || allRule["product_code"] != nil ||
		allRule["product_missing"] != false || allRule["unit_id"] != nil || allRule["unit_name"] != nil ||
		allRule["unit_name_missing"] != false || allRule["type_name"] != "正常返利" || allRule["type_missing"] != false {
		t.Fatalf("customer_all missing-directory rule=%#v", allRule)
	}
	customer502 := overviewCustomerByID(t, body, 502)
	if customer502["name"] != "客户五零二" || customer502["code"] != "C502" || customer502["name_missing"] != false {
		t.Fatalf("customer502=%#v", customer502)
	}
	expiredRebate := Objects(customer502["rebate_rules"])[0]
	if expiredRebate["enabled"] != false || expiredRebate["ends_on"] != "2020-01-01" || expiredRebate["source"] != "legacy" ||
		Int(expiredRebate["version"]) != 4 || Int(expiredRebate["product_id"]) != 10 || expiredRebate["product_name"] != "商品十" ||
		expiredRebate["product_missing"] != false || Int(expiredRebate["unit_id"]) != 99 || expiredRebate["unit_name"] != nil ||
		expiredRebate["unit_name_missing"] != true {
		t.Fatalf("expired rebate=%#v", expiredRebate)
	}
	gift := Objects(customer502["gift_rules"])[0]
	if Int(gift["id"]) != 10 || Int(gift["version"]) != 5 || gift["source"] != "legacy" || gift["product_name"] != "商品十" {
		t.Fatalf("historical gift=%#v", gift)
	}
	tiers := Objects(gift["tiers"])
	if len(tiers) != 3 {
		t.Fatalf("historical tiers=%#v", tiers)
	}
	if Int(tiers[0]["buy_quantity"]) != 3 || tiers[0]["buy_unit_id"] != nil || tiers[0]["buy_unit_name"] != nil ||
		tiers[0]["buy_unit_name_missing"] != false || Int(tiers[0]["gift_product_id"]) != 888 ||
		tiers[0]["gift_product_name"] != nil || tiers[0]["gift_product_code"] != nil ||
		tiers[0]["gift_product_missing"] != true || tiers[0]["gift_unit_id"] != nil ||
		tiers[0]["gift_unit_name"] != nil || tiers[0]["gift_unit_name_missing"] != false ||
		tiers[0]["repeat"] != true || tiers[0]["max_uses"] != nil || tiers[0]["label"] != "旧档" ||
		len(Objects(tiers[0]["split"])) != 0 {
		t.Fatalf("old tier=%#v", tiers[0])
	}
	if tiers[1]["buy_unit_name"] != "件" || tiers[1]["buy_unit_name_missing"] != false ||
		tiers[1]["gift_product_name"] != "商品十" || tiers[1]["gift_product_missing"] != false ||
		Int(tiers[1]["gift_unit_id"]) != 8 || tiers[1]["gift_unit_name"] != nil || tiers[1]["gift_unit_name_missing"] != true {
		t.Fatalf("missing gift unit tier=%#v", tiers[1])
	}
	if tiers[2]["buy_unit_name"] != nil || tiers[2]["buy_unit_name_missing"] != false ||
		Int(tiers[2]["gift_unit_id"]) != 7 || tiers[2]["gift_unit_name"] != "箱" || tiers[2]["gift_unit_name_missing"] != false {
		t.Fatalf("unit dictionary fallback tier=%#v", tiers[2])
	}
	if catalog.calls["ImportDirectory"] != 1 || catalog.calls["Customer"] != 0 || catalog.calls["Products"] != 0 || catalog.calls["Bridge"] != 0 {
		t.Fatalf("catalog calls=%#v", catalog.calls)
	}
}

func TestCustomerPolicyOverviewBatchOnlyAndDirectoryFailures(t *testing.T) {
	db := policyMigrations(t, "")
	queries := []string{}
	for customer := 1; customer <= 6; customer++ {
		queries = append(queries, fmt.Sprintf(
			`INSERT INTO rebate_rules(scope,customer_id,product_id,unit_id,type_id,rate_bps,enabled,version,source,updated_by,updated_at)
			 VALUES('customer_product',%d,%d,6,1,%d,1,1,'manual','admin','2026-12-16T09:00:00+08:00')`,
			customer, 100+customer, 100+customer))
		queries = append(queries, fmt.Sprintf(
			`INSERT INTO gift_rules_v2(scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_by,updated_at)
			 VALUES('customer',%d,%d,0,'[{"buy_quantity":1,"gift_product_id":%d,"gift_quantity":1,"label":"赠","repeat":false,"buy_unit_id":6,"gift_unit_id":6}]',1,1,'manual','admin','2026-12-16T09:00:00+08:00')`,
			customer, 100+customer, 200+customer))
	}
	overviewExec(t, db, queries...)
	customers := []Object{}
	products := []Object{}
	for customer := 1; customer <= 6; customer++ {
		customers = append(customers, Object{"id": int64(customer), "name": fmt.Sprintf("客户%d", customer), "code": fmt.Sprintf("C%d", customer)})
		products = append(products,
			Object{"id": int64(100 + customer), "name": fmt.Sprintf("商品%d", 100+customer), "code": fmt.Sprintf("P%d", 100+customer), "units": map[int64]string{6: "件"}, "gift_units": map[int64]string{6: "件"}},
			Object{"id": int64(200 + customer), "name": fmt.Sprintf("赠品%d", 200+customer), "code": fmt.Sprintf("G%d", 200+customer), "units": map[int64]string{6: "件"}, "gift_units": map[int64]string{6: "件"}},
		)
	}
	batch := &overviewCatalogStub{customers: customers, products: products}
	status, writer, body := policyOverviewCall(t, policyRoutes(t, db, batch), policyAdmin())
	if status != 200 || len(Objects(body["customers"])) != 6 {
		t.Fatalf("status=%d body=%s", status, writer.Body.String())
	}
	if batch.calls["ImportDirectory"] != 1 || batch.calls["Customer"] != 0 || batch.calls["Products"] != 0 ||
		batch.calls["Bridge"] != 0 || batch.calls["UnitScheme"] != 0 || batch.calls["BusinessTypes"] != 0 ||
		batch.calls["Logistics"] != 0 || batch.calls["Login"] != 0 {
		t.Fatalf("batch calls=%#v", batch.calls)
	}
	first := overviewCustomerByID(t, body, 1)
	firstTier := Objects(Objects(first["gift_rules"])[0]["tiers"])[0]
	if firstTier["gift_product_name"] != "赠品201" || firstTier["gift_product_code"] != "G201" ||
		firstTier["gift_unit_name"] != "件" {
		t.Fatalf("batch names=%#v", firstTier)
	}

	outbound := &overviewOutboundCatalog{}
	emptyDB := policyMigrations(t, "")
	overviewExec(t, emptyDB, `INSERT INTO rebate_rules(scope,customer_id,product_id,unit_id,type_id,rate_bps,enabled,version,source,updated_by,updated_at)
	 VALUES('customer_product',1,100,6,1,200,1,1,'manual','admin','2026-12-16T09:00:00+08:00')`)
	status, writer, body = policyOverviewCall(t, policyRoutes(t, emptyDB, outbound), policyAdmin())
	if status != 200 {
		t.Fatalf("outbound status=%d body=%s", status, writer.Body.String())
	}
	for _, method := range []string{"Login", "Customer", "Products", "UnitScheme", "BusinessTypes", "Logistics", "Bridge"} {
		if outbound.calls[method] != 0 {
			t.Fatalf("per-item catalog call %s=%d", method, outbound.calls[method])
		}
	}
	customer := overviewCustomerByID(t, body, 1)
	if customer["name_missing"] != true || customer["name"] != nil || customer["code"] != nil {
		t.Fatalf("no-directory customer=%#v", customer)
	}
	rule := Objects(customer["rebate_rules"])[0]
	if rule["product_missing"] != true || rule["product_name"] != nil || rule["product_code"] != nil ||
		rule["unit_name_missing"] != true || rule["unit_name"] != nil || Int(rule["product_id"]) != 100 || Int(rule["unit_id"]) != 6 {
		t.Fatalf("no-directory rule=%#v", rule)
	}

	failing := &overviewCatalogStub{directoryErr: errors.New("档案暂不可用")}
	status, writer, body = policyOverviewCall(t, policyRoutes(t, emptyDB, failing), policyAdmin())
	if status != 200 {
		t.Fatalf("directory failure status=%d body=%s", status, writer.Body.String())
	}
	customer = overviewCustomerByID(t, body, 1)
	if customer["name_missing"] != true || len(Objects(customer["rebate_rules"])) != 1 {
		t.Fatalf("directory failure customer=%#v", customer)
	}
	if failing.calls["ImportDirectory"] != 1 || failing.calls["Customer"] != 0 || failing.calls["Products"] != 0 || failing.calls["Bridge"] != 0 {
		t.Fatalf("directory failure calls=%#v", failing.calls)
	}
}

func TestCustomerPolicyOverviewPermissionsAndRoute(t *testing.T) {
	db := policyMigrations(t, "")
	catalog := &overviewCatalogStub{}
	routes := policyRoutes(t, db, catalog)
	status, _, body := policyOverviewCall(t, routes, policyAdmin())
	if status != 200 || len(Objects(body["customers"])) != 0 {
		t.Fatalf("admin status=%d body=%#v", status, body)
	}
	for _, user := range []Identity{
		{Username: "staff"},
		{Username: "finance", ReviewFinance: true},
		{Username: "customer", CustomerID: 100},
	} {
		status, _, body = policyOverviewCall(t, routes, user)
		if status != 403 || body["error"] != "只有管理员可以修改和查看规则" {
			t.Fatalf("user %#v status=%d body=%#v", user, status, body)
		}
	}

	app := coreApp(t)
	call := demoHTTP(t, app)
	response := call("GET", "/api/admin/customer-policy-overview", "", 200)
	if response.Header().Get("Cache-Control") != "no-store" || response.Body.String() != `{"customers":[]}` {
		t.Fatalf("http response headers=%v body=%q", response.Header(), response.Body.String())
	}
	handler, err := app.Router()
	if err != nil {
		t.Fatal(err)
	}
	anonymous := httptest.NewRecorder()
	handler.ServeHTTP(anonymous, httptest.NewRequest("GET", "/api/admin/customer-policy-overview", nil))
	if anonymous.Code != 401 {
		t.Fatalf("anonymous status=%d body=%q", anonymous.Code, anonymous.Body.String())
	}
	post := call("POST", "/api/admin/customer-policy-overview", "", 405)
	if post.Header().Get("Allow") != "GET,HEAD" || post.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("method status=%d headers=%v", post.Code, post.Header())
	}
	head := call("HEAD", "/api/admin/customer-policy-overview", "", 200)
	if head.Code != 200 {
		t.Fatalf("HEAD status=%d", head.Code)
	}
}
