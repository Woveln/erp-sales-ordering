package sales

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mattn/go-sqlite3"
)

type overviewCatalogStub struct {
	customers    []Object
	products     []Object
	directoryErr error
	onDirectory  func()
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
	if stub.onDirectory != nil {
		stub.onDirectory()
	}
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

func overviewNullableNil(value any) bool {
	if pointer, ok := value.(*int64); ok {
		return pointer == nil
	}
	return value == nil
}

func overviewExec(t *testing.T, db *sql.DB, queries ...string) {
	t.Helper()
	for _, query := range queries {
		if _, err := db.Exec(query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
}

func overviewPricingGiftHits(t *testing.T, db *sql.DB, customerID int64, ref PolicyRef, day string) []GiftHit {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	result := Policies{Gifts: make([][]GiftHit, 1)}
	if err := policyResolveGifts(t.Context(), tx, customerID, []PolicyRef{ref}, day, &result); err != nil {
		t.Fatal(err)
	}
	return result.Gifts[0]
}

func overviewGiftHitBySource(hits []GiftHit, source string) *GiftHit {
	for index := range hits {
		if hits[index].Source == source {
			return &hits[index]
		}
	}
	return nil
}

func overviewInt64PointerEqual(left, right *int64) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}

func overviewGiftHitEqual(actual, want GiftHit) bool {
	if actual.RuleID != want.RuleID || actual.BuyQuantity != want.BuyQuantity ||
		actual.GiftProductID != want.GiftProductID || actual.GiftQuantity != want.GiftQuantity ||
		actual.Label != want.Label || actual.Source != want.Source || actual.Repeat != want.Repeat ||
		!overviewInt64PointerEqual(actual.MaxUses, want.MaxUses) ||
		!overviewInt64PointerEqual(actual.GiftUnitID, want.GiftUnitID) ||
		len(actual.Split) != len(want.Split) {
		return false
	}
	for index := range want.Split {
		if actual.Split[index] != want.Split[index] {
			return false
		}
	}
	return true
}

type overviewQueryCountingDB struct {
	db      *sql.DB
	queries atomic.Int32
}

func (counter *overviewQueryCountingDB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	counter.queries.Add(1)
	return counter.db.QueryContext(ctx, query, args...)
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
		`INSERT INTO rebate_rules(id,scope,category,customer_id,product_id,unit_id,type_id,rate_bps,per_unit_cents,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
		 VALUES(6,'customer_product',NULL,200,10,7,1,0,NULL,1,'2099-01-01',NULL,9,'manual','admin','2026-12-16T09:00:00+08:00')`,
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
	if len(rebates200) != 4 || Int(rebates200[0]["id"]) != 1 || Str(rebates200[0]["scope"]) != "customer_all" {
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
	for _, key := range []string{"kind", "no_auto_gift", "tiers_json"} {
		if _, exists := allRule[key]; exists {
			t.Fatalf("rebate rule kept placeholder %q: %#v", key, allRule)
		}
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
	explicitZero := overviewFindByID(t, rebates200, 6)
	if explicitZero["scope"] != "customer_product" || Int(explicitZero["rate_bps"]) != 0 || explicitZero["per_unit_cents"] != nil ||
		explicitZero["enabled"] != true || explicitZero["starts_on"] != "2099-01-01" || explicitZero["ends_on"] != nil ||
		Int(explicitZero["version"]) != 9 || explicitZero["source"] != "manual" {
		t.Fatalf("explicit zero/future rule=%#v", explicitZero)
	}
	gifts200 := Objects(customer200["gift_rules"])
	if len(gifts200) != 2 {
		t.Fatalf("gifts200=%#v", gifts200)
	}
	gift := overviewFindByID(t, gifts200, 1)
	if gift["scope"] != "customer" || Int(gift["customer_id"]) != 200 || gift["customer_name"] != "客户乙" ||
		Int(gift["product_id"]) != 10 || gift["product_name"] != "商品十" || gift["product_code"] != "P10" ||
		gift["product_missing"] != false || gift["no_auto_gift"] != false || gift["enabled"] != true ||
		gift["tiers_invalid"] != false ||
		gift["starts_on"] != nil || gift["ends_on"] != nil || Int(gift["version"]) != 2 ||
		gift["source"] != "manual" || gift["updated_by"] != "admin" {
		t.Fatalf("gift rule=%#v", gift)
	}
	for _, key := range []string{"kind", "category", "unit_id", "type_id", "type_name", "rate_bps", "per_unit_cents", "tiers_json"} {
		if _, exists := gift[key]; exists {
			t.Fatalf("gift rule kept placeholder %q: %#v", key, gift)
		}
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
		blocked["product_code"] != "P30" || blocked["product_missing"] != false || blocked["tiers_invalid"] != false ||
		len(Objects(blocked["tiers"])) != 0 {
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
		`INSERT INTO gift_rules_v2(id,scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
		 VALUES(11,'customer',503,10,1,'[]',0,NULL,NULL,1,'manual','admin','2026-12-16T09:00:00+08:00')`,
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
	if len(customers) != 3 || Int(customers[0]["id"]) != 501 || Int(customers[1]["id"]) != 502 || Int(customers[2]["id"]) != 503 {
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
	if Int(gift["id"]) != 10 || Int(gift["version"]) != 5 || gift["source"] != "legacy" || gift["product_name"] != "商品十" ||
		gift["tiers_invalid"] != false {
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
	giftOnly := overviewCustomerByID(t, body, 503)
	if giftOnly["name"] != nil || giftOnly["code"] != nil || giftOnly["name_missing"] != true ||
		len(Objects(giftOnly["rebate_rules"])) != 0 || len(Objects(giftOnly["gift_rules"])) != 1 {
		t.Fatalf("gift-only customer=%#v", giftOnly)
	}
	giftOnlyRule := Objects(giftOnly["gift_rules"])[0]
	if Int(giftOnlyRule["id"]) != 11 || Int(giftOnlyRule["product_id"]) != 10 || giftOnlyRule["product_name"] != "商品十" ||
		giftOnlyRule["product_code"] != "P10" || giftOnlyRule["product_missing"] != false || giftOnlyRule["no_auto_gift"] != true ||
		giftOnlyRule["tiers_invalid"] != false || len(Objects(giftOnlyRule["tiers"])) != 0 {
		t.Fatalf("gift-only rule=%#v", giftOnlyRule)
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
	firstGift := Objects(first["gift_rules"])[0]
	if firstGift["tiers_invalid"] != false {
		t.Fatalf("batch gift=%#v", firstGift)
	}
	firstTier := Objects(firstGift["tiers"])[0]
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
	var selects atomic.Int32
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	err = conn.Raw(func(driverConn any) error {
		driverConn.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, a, b, c string) int {
			if op == sqlite3.SQLITE_SELECT {
				selects.Add(1)
			}
			return sqlite3.SQLITE_OK
		})
		return nil
	})
	if closeErr := conn.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	catalog := &overviewCatalogStub{}
	routes := policyRoutes(t, db, catalog)
	status, _, body := policyOverviewCall(t, routes, policyAdmin())
	if status != 200 || len(Objects(body["customers"])) != 0 {
		t.Fatalf("admin status=%d body=%#v", status, body)
	}
	if selects.Load() != 3 {
		t.Fatalf("admin selects=%d", selects.Load())
	}
	for _, user := range []Identity{
		{Username: "staff"},
		{Username: "finance", ReviewFinance: true},
		{Username: "customer", CustomerID: 100},
	} {
		before := selects.Load()
		status, _, body = policyOverviewCall(t, routes, user)
		if status != 403 || body["error"] != "只有管理员可以修改和查看规则" {
			t.Fatalf("user %#v status=%d body=%#v", user, status, body)
		}
		if selects.Load() != before || len(catalog.calls) != 0 {
			t.Fatalf("user %#v executed admin work: selects=%d catalog=%#v", user, selects.Load(), catalog.calls)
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

func TestCustomerPolicyOverviewMalformedTiersPreservedAlongsideValidRows(t *testing.T) {
	db := policyMigrations(t, "")
	overviewExec(t, db,
		`INSERT INTO rebate_rules(id,scope,category,customer_id,product_id,unit_id,type_id,rate_bps,per_unit_cents,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
		 VALUES(51,'customer_all',NULL,200,NULL,NULL,1,350,NULL,1,'2026-01-01',NULL,2,'manual','admin','2026-12-16T09:00:00+08:00')`,
		`INSERT INTO gift_rules_v2(id,scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
		 VALUES(41,'customer',200,10,0,'[{"buy_quantity":10,"gift_product_id":20,"label":"RAW-LEAK-ARRAY"',0,'2020-01-01','2020-12-31',7,'legacy','ops','2026-12-16T09:00:00+08:00')`,
		`INSERT INTO gift_rules_v2(id,scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
		 VALUES(42,'customer',200,30,0,'{"buy_quantity":10,"label":"RAW-LEAK-OBJECT"}',1,NULL,NULL,3,'import','ops','2026-12-16T09:00:00+08:00')`,
		`INSERT INTO gift_rules_v2(id,scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
		 VALUES(43,'customer',200,40,0,'[{"buy_quantity":10,"gift_product_id":20,"gift_quantity":2,"label":"买十送二","repeat":true,"max_uses":3,"buy_unit_id":7,"gift_unit_id":2,"split":[{"quantity":1,"business_type":"赠送"},{"quantity":1,"business_type":"促销"}]},{"buy_quantity":5,"gift_product_id":10,"gift_quantity":1,"label":"买五送一","repeat":false,"max_uses":null,"buy_unit_id":6,"gift_unit_id":7}]',1,'2026-01-01','2026-12-31',2,'manual','admin','2026-12-16T09:00:00+08:00')`,
		`INSERT INTO gift_rules_v2(id,scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
		 VALUES(44,'customer',300,10,0,'[null]',1,NULL,NULL,1,'import','ops','2026-12-16T09:00:00+08:00')`,
		`INSERT INTO gift_rules_v2(id,scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
		 VALUES(45,'customer',300,30,1,'[]',0,NULL,NULL,2,'manual','admin','2026-12-16T09:00:00+08:00')`,
		`INSERT INTO gift_rules_v2(id,scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
		 VALUES(46,'customer',300,40,0,'[{"buy_quantity":2,"gift_product_id":20,"gift_quantity":1,"label":"有效档"},{"buy_quantity":0,"gift_product_id":20,"gift_quantity":1,"label":"坏档"}]',1,NULL,NULL,4,'manual','admin','2026-12-16T09:00:00+08:00')`,
	)
	catalog := &overviewCatalogStub{
		customers: []Object{
			{"id": int64(200), "name": "客户二百", "code": "C200"},
			{"id": int64(300), "name": "客户三百", "code": "C300"},
		},
		products: []Object{
			{"id": int64(10), "name": "商品十", "code": "P10", "units": map[int64]string{6: "件", 7: "箱"}, "gift_units": map[int64]string{6: "件", 7: "箱"}},
			{"id": int64(20), "name": "赠品二十", "code": "P20", "units": map[int64]string{1: "袋", 2: "大袋"}, "gift_units": map[int64]string{1: "袋", 2: "大袋"}},
			{"id": int64(30), "name": "商品三十", "code": "P30", "units": map[int64]string{6: "件"}},
			{"id": int64(40), "name": "商品四十", "code": "P40", "units": map[int64]string{6: "件", 7: "箱"}, "gift_units": map[int64]string{6: "件", 7: "箱"}},
		},
	}
	status, writer, body := policyOverviewCall(t, policyRoutes(t, db, catalog), policyAdmin())
	if status != 200 || writer.Code != 200 {
		t.Fatalf("status=%d body=%s", status, writer.Body.String())
	}
	if writer.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control=%q", writer.Header().Get("Cache-Control"))
	}
	responseText := writer.Body.String()
	if strings.Contains(responseText, "RAW-LEAK") || strings.Contains(responseText, "tiers_json") {
		t.Fatalf("response leaked raw tiers: %s", responseText)
	}
	if !strings.Contains(responseText, `"tiers":[]`) || !strings.Contains(responseText, `"tiers_invalid":true`) {
		t.Fatalf("malformed tiers not explicitly marked: %s", responseText)
	}
	customers := Objects(body["customers"])
	if len(customers) != 2 || Int(customers[0]["id"]) != 200 || Int(customers[1]["id"]) != 300 {
		t.Fatalf("customers=%#v", customers)
	}
	customer200 := overviewCustomerByID(t, body, 200)
	rebates200 := Objects(customer200["rebate_rules"])
	if len(rebates200) != 1 || Int(rebates200[0]["id"]) != 51 || rebates200[0]["type_name"] != "正常返利" ||
		rebates200[0]["type_missing"] != false || Int(rebates200[0]["rate_bps"]) != 350 {
		t.Fatalf("customer200 rebates=%#v", rebates200)
	}
	gifts200 := Objects(customer200["gift_rules"])
	if len(gifts200) != 3 || Int(gifts200[0]["id"]) != 41 || Int(gifts200[1]["id"]) != 42 || Int(gifts200[2]["id"]) != 43 {
		t.Fatalf("customer200 gifts=%#v", gifts200)
	}
	truncated := overviewFindByID(t, gifts200, 41)
	if truncated["scope"] != "customer" || Int(truncated["customer_id"]) != 200 || truncated["customer_name"] != "客户二百" ||
		Int(truncated["product_id"]) != 10 || truncated["product_name"] != "商品十" || truncated["product_code"] != "P10" ||
		truncated["product_missing"] != false || truncated["no_auto_gift"] != false || truncated["enabled"] != false ||
		truncated["starts_on"] != "2020-01-01" || truncated["ends_on"] != "2020-12-31" || Int(truncated["version"]) != 7 ||
		truncated["source"] != "legacy" || truncated["updated_by"] != "ops" || truncated["updated_at"] != "2026-12-16T09:00:00+08:00" ||
		truncated["tiers_invalid"] != true || len(Objects(truncated["tiers"])) != 0 {
		t.Fatalf("truncated tiers rule=%#v", truncated)
	}
	nonArray := overviewFindByID(t, gifts200, 42)
	if Int(nonArray["product_id"]) != 30 || nonArray["product_name"] != "商品三十" || nonArray["product_code"] != "P30" ||
		nonArray["no_auto_gift"] != false || nonArray["enabled"] != true || Int(nonArray["version"]) != 3 ||
		nonArray["source"] != "import" || nonArray["tiers_invalid"] != true || len(Objects(nonArray["tiers"])) != 0 {
		t.Fatalf("non-array tiers rule=%#v", nonArray)
	}
	valid := overviewFindByID(t, gifts200, 43)
	if valid["tiers_invalid"] != false || valid["product_name"] != "商品四十" || Int(valid["version"]) != 2 {
		t.Fatalf("valid gift rule=%#v", valid)
	}
	validTiers := Objects(valid["tiers"])
	if len(validTiers) != 2 {
		t.Fatalf("valid tiers=%#v", validTiers)
	}
	firstTier := validTiers[0]
	if Int(firstTier["buy_quantity"]) != 10 || Int(firstTier["buy_unit_id"]) != 7 || firstTier["buy_unit_name"] != "箱" ||
		firstTier["buy_unit_name_missing"] != false || Int(firstTier["gift_product_id"]) != 20 ||
		firstTier["gift_product_name"] != "赠品二十" || firstTier["gift_product_code"] != "P20" ||
		firstTier["gift_product_missing"] != false || Int(firstTier["gift_quantity"]) != 2 ||
		Int(firstTier["gift_unit_id"]) != 2 || firstTier["gift_unit_name"] != "大袋" ||
		firstTier["gift_unit_name_missing"] != false || firstTier["repeat"] != true || Int(firstTier["max_uses"]) != 3 ||
		firstTier["label"] != "买十送二" {
		t.Fatalf("valid first tier=%#v", firstTier)
	}
	segments := Objects(firstTier["split"])
	if len(segments) != 2 || Int(segments[0]["quantity"]) != 1 || segments[0]["business_type"] != "赠送" ||
		Int(segments[1]["quantity"]) != 1 || segments[1]["business_type"] != "促销" {
		t.Fatalf("valid split=%#v", firstTier["split"])
	}
	secondTier := validTiers[1]
	if Int(secondTier["buy_quantity"]) != 5 || Int(secondTier["buy_unit_id"]) != 6 || secondTier["buy_unit_name"] != "件" ||
		secondTier["buy_unit_name_missing"] != false || Int(secondTier["gift_product_id"]) != 10 ||
		secondTier["gift_product_name"] != "商品十" || secondTier["gift_product_code"] != "P10" ||
		secondTier["gift_product_missing"] != false || Int(secondTier["gift_quantity"]) != 1 ||
		Int(secondTier["gift_unit_id"]) != 7 || secondTier["gift_unit_name"] != "箱" ||
		secondTier["gift_unit_name_missing"] != false || secondTier["repeat"] != false || secondTier["max_uses"] != nil ||
		secondTier["label"] != "买五送一" || len(Objects(secondTier["split"])) != 0 {
		t.Fatalf("valid second tier=%#v", secondTier)
	}
	customer300 := overviewCustomerByID(t, body, 300)
	gifts300 := Objects(customer300["gift_rules"])
	if len(gifts300) != 3 {
		t.Fatalf("customer300 gifts=%#v", gifts300)
	}
	nullElement := overviewFindByID(t, gifts300, 44)
	if nullElement["tiers_invalid"] != true || len(Objects(nullElement["tiers"])) != 0 ||
		nullElement["no_auto_gift"] != false || nullElement["enabled"] != true {
		t.Fatalf("null element rule=%#v", nullElement)
	}
	emptyTiers := overviewFindByID(t, gifts300, 45)
	if emptyTiers["tiers_invalid"] != false || len(Objects(emptyTiers["tiers"])) != 0 ||
		emptyTiers["no_auto_gift"] != true || emptyTiers["enabled"] != false {
		t.Fatalf("legitimate empty tiers rule=%#v", emptyTiers)
	}
	mixed := overviewFindByID(t, gifts300, 46)
	if mixed["tiers_invalid"] != true || len(Objects(mixed["tiers"])) != 0 ||
		mixed["no_auto_gift"] != false || mixed["enabled"] != true || Int(mixed["version"]) != 4 {
		t.Fatalf("mixed valid/invalid rule=%#v", mixed)
	}
	if catalog.calls["ImportDirectory"] != 1 || catalog.calls["Customer"] != 0 || catalog.calls["Products"] != 0 ||
		catalog.calls["Bridge"] != 0 || catalog.calls["UnitScheme"] != 0 {
		t.Fatalf("catalog calls=%#v", catalog.calls)
	}
}

func TestCustomerPolicyOverviewDatabaseErrorsStayErrors(t *testing.T) {
	for _, table := range []string{"rebate_rules", "gift_rules_v2", "rebate_types"} {
		t.Run(table, func(t *testing.T) {
			app := coreApp(t)
			call := demoHTTP(t, app)
			overviewExec(t, app.DB, "ALTER TABLE "+table+" RENAME TO "+table+"_offline")
			response := call("GET", "/api/admin/customer-policy-overview", "", 500)
			if response.Body.String() != `{"error":"数据库操作失败"}` {
				t.Fatalf("body=%q", response.Body.String())
			}
			if response.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("Cache-Control=%q", response.Header().Get("Cache-Control"))
			}
		})
	}
}

func policyDatabasePath(t *testing.T, db *sql.DB) string {
	t.Helper()
	rows, err := db.Query("PRAGMA database_list")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var seq int
		var name, file string
		if err := rows.Scan(&seq, &name, &file); err != nil {
			t.Fatal(err)
		}
		if name == "main" && file != "" {
			return file
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	t.Fatal("未找到主数据库文件")
	return ""
}

func TestCustomerPolicyOverviewReadOnlyDatabaseAndDirectoryAfterRelease(t *testing.T) {
	seed := policyMigrations(t, "")
	overviewExec(t, seed,
		`INSERT INTO rebate_rules(id,scope,customer_id,type_id,rate_bps,enabled,version,source,updated_by,updated_at)
		 VALUES(61,'customer_all',100,1,250,1,1,'manual','admin','2026-12-16T09:00:00+08:00')`,
		`INSERT INTO gift_rules_v2(id,scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_by,updated_at)
		 VALUES(62,'customer',100,10,0,'[{"buy_quantity":10,"gift_product_id":20,"gift_quantity":2,"label":"买十送二","repeat":true,"max_uses":2,"buy_unit_id":7,"gift_unit_id":2,"split":[{"quantity":1,"business_type":"赠送"},{"quantity":1,"business_type":"促销"}]}]',1,4,'manual','admin','2026-12-16T09:00:00+08:00')`,
		`INSERT INTO gift_rules_v2(id,scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_by,updated_at)
		 VALUES(63,'customer',200,10,0,'{"secret":"READONLY-RAW-LEAK"}',0,1,'import','ops','2026-12-16T09:00:00+08:00')`,
	)
	file := policyDatabasePath(t, seed)
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	location := url.URL{Scheme: "file", Path: filepath.ToSlash(file)}
	readOnly, err := sql.Open("sqlite3", location.String()+"?mode=ro&_busy_timeout=5000&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	readOnly.SetMaxOpenConns(1)
	t.Cleanup(func() { readOnly.Close() })
	var selects, writes atomic.Int32
	control, err := readOnly.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := control.ExecContext(t.Context(), "PRAGMA query_only=ON"); err != nil {
		t.Fatal(err)
	}
	err = control.Raw(func(driverConn any) error {
		driverConn.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, a, b, c string) int {
			switch op {
			case sqlite3.SQLITE_SELECT:
				selects.Add(1)
			case sqlite3.SQLITE_TRANSACTION, sqlite3.SQLITE_INSERT, sqlite3.SQLITE_UPDATE, sqlite3.SQLITE_DELETE,
				sqlite3.SQLITE_CREATE_TABLE, sqlite3.SQLITE_DROP_TABLE, sqlite3.SQLITE_ALTER_TABLE:
				writes.Add(1)
				return sqlite3.SQLITE_DENY
			}
			return sqlite3.SQLITE_OK
		})
		return nil
	})
	if closeErr := control.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	var releaseErr error
	catalog := &overviewCatalogStub{
		customers: []Object{
			{"id": int64(100), "name": "客户一百", "code": "C100"},
			{"id": int64(200), "name": "客户二百", "code": "C200"},
		},
		products: []Object{
			{"id": int64(10), "name": "商品十", "code": "P10", "units": map[int64]string{6: "件", 7: "箱"}, "gift_units": map[int64]string{6: "件", 7: "箱"}},
			{"id": int64(20), "name": "赠品二十", "code": "P20", "units": map[int64]string{1: "袋", 2: "大袋"}, "gift_units": map[int64]string{1: "袋", 2: "大袋"}},
		},
		onDirectory: func() {
			checkCtx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			conn, err := readOnly.Conn(checkCtx)
			if err != nil {
				releaseErr = fmt.Errorf("读取目录前未释放数据库连接: %w", err)
				return
			}
			defer conn.Close()
			if err := conn.Raw(func(driverConn any) error {
				if !driverConn.(*sqlite3.SQLiteConn).AutoCommit() {
					return errors.New("读取目录前未结束规则读事务")
				}
				return nil
			}); err != nil {
				releaseErr = err
			}
		},
	}
	routes := policyRoutes(t, readOnly, catalog)
	for call := 1; call <= 2; call++ {
		status, writer, body := policyOverviewCall(t, routes, policyAdmin())
		if status != 200 || writer.Code != 200 {
			t.Fatalf("call %d status=%d body=%s", call, status, writer.Body.String())
		}
		if releaseErr != nil {
			t.Fatalf("call %d directory release check: %v", call, releaseErr)
		}
		if strings.Contains(writer.Body.String(), "READONLY-RAW-LEAK") || strings.Contains(writer.Body.String(), "tiers_json") {
			t.Fatalf("call %d leaked raw tiers: %s", call, writer.Body.String())
		}
		customers := Objects(body["customers"])
		if len(customers) != 2 {
			t.Fatalf("call %d customers=%#v", call, customers)
		}
		customer100 := overviewCustomerByID(t, body, 100)
		gift100 := Objects(customer100["gift_rules"])[0]
		if gift100["tiers_invalid"] != false || len(Objects(gift100["tiers"])) != 1 {
			t.Fatalf("call %d customer100 gift=%#v", call, gift100)
		}
		tier := Objects(gift100["tiers"])[0]
		if tier["buy_unit_name"] != "箱" || tier["gift_product_name"] != "赠品二十" || tier["gift_unit_name"] != "大袋" ||
			len(Objects(tier["split"])) != 2 {
			t.Fatalf("call %d customer100 tier=%#v", call, tier)
		}
		customer200 := overviewCustomerByID(t, body, 200)
		gift200 := Objects(customer200["gift_rules"])[0]
		if gift200["tiers_invalid"] != true || len(Objects(gift200["tiers"])) != 0 || gift200["enabled"] != false {
			t.Fatalf("call %d customer200 gift=%#v", call, gift200)
		}
		if selects.Load() != int32(3*call) {
			t.Fatalf("call %d selects=%d", call, selects.Load())
		}
		if writes.Load() != 0 {
			t.Fatalf("call %d writes=%d", call, writes.Load())
		}
		if catalog.calls["ImportDirectory"] != call || catalog.calls["Customer"] != 0 || catalog.calls["Products"] != 0 ||
			catalog.calls["Bridge"] != 0 || catalog.calls["UnitScheme"] != 0 {
			t.Fatalf("call %d catalog calls=%#v", call, catalog.calls)
		}
	}
	if writes.Load() != 0 {
		t.Fatalf("read-only endpoint attempted writes or transactions: %d", writes.Load())
	}
	control, err = readOnly.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	err = control.Raw(func(driverConn any) error {
		driverConn.(*sqlite3.SQLiteConn).RegisterAuthorizer(nil)
		return nil
	})
	if closeErr := control.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	if tx, err := readOnly.BeginTx(t.Context(), nil); err == nil {
		tx.Rollback()
		t.Fatal("只读库接受了显式事务")
	}
	if _, err := readOnly.ExecContext(t.Context(), `INSERT INTO rebate_types(name) VALUES('readonly-denied')`); err == nil {
		t.Fatal("只读库接受了写入")
	}
}

func TestCustomerPolicyOverviewUsesSingleSnapshotWithConcurrentWriter(t *testing.T) {
	db := policyMigrations(t, "")
	db.SetMaxOpenConns(2)
	overviewExec(t, db,
		"PRAGMA journal_mode=WAL",
		`INSERT INTO rebate_rules(id,scope,customer_id,type_id,rate_bps,enabled,version,source,updated_by,updated_at)
		 VALUES(1,'customer_all',1,1,100,1,1,'manual','admin','2026-12-16T09:00:00+08:00')`,
		`INSERT INTO gift_rules_v2(id,scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_by,updated_at)
		 VALUES(1,'customer',1,10,0,'[{"buy_quantity":2,"gift_product_id":10,"gift_quantity":1,"label":"旧档","repeat":true,"max_uses":2,"buy_unit_id":1,"gift_unit_id":1}]',1,1,'manual','admin','2026-12-16T09:00:00+08:00')`,
	)
	ctx := t.Context()
	writerConn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writerConn.Close()
	if _, err := writerConn.ExecContext(ctx, "PRAGMA busy_timeout=500"); err != nil {
		t.Fatal(err)
	}
	readerConn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	called := 0
	var writeErr error
	var transactions atomic.Int32
	err = readerConn.Raw(func(driverConn any) error {
		return driverConn.(*sqlite3.SQLiteConn).RegisterFunc("overview_observe", func(version int64) (int64, error) {
			called++
			if called != 1 {
				return version, nil
			}
			writeErr = func() error {
				if _, err := writerConn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
					return err
				}
				committed := false
				defer func() {
					if !committed {
						writerConn.ExecContext(context.Background(), "ROLLBACK")
					}
				}()
				if _, err := writerConn.ExecContext(ctx,
					`UPDATE rebate_rules SET version=2,enabled=0,rate_bps=200 WHERE id=1`); err != nil {
					return err
				}
				if _, err := writerConn.ExecContext(ctx,
					`UPDATE gift_rules_v2 SET version=2,enabled=0,no_auto_gift=1,tiers_json='[]' WHERE id=1`); err != nil {
					return err
				}
				if _, err := writerConn.ExecContext(ctx, "COMMIT"); err != nil {
					return err
				}
				committed = true
				return nil
			}()
			if writeErr != nil {
				return 0, writeErr
			}
			return version, nil
		}, false)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readerConn.ExecContext(ctx,
		`CREATE TEMP VIEW rebate_rules AS SELECT overview_observe(version) AS version,* FROM main.rebate_rules`); err != nil {
		t.Fatal(err)
	}
	err = readerConn.Raw(func(driverConn any) error {
		driverConn.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, a, b, c string) int {
			if op == sqlite3.SQLITE_TRANSACTION {
				transactions.Add(1)
			}
			return sqlite3.SQLITE_OK
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	readerConn.Close()
	rebates, gifts, err := policyOverviewRuleRows(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if called != 1 || writeErr != nil || db.Stats().InUse != 1 {
		t.Fatalf("first snapshot called=%d writeErr=%v inUse=%d", called, writeErr, db.Stats().InUse)
	}
	if len(rebates) != 1 || len(gifts) != 1 || Int(rebates[0]["version"]) != 1 || Int(gifts[0]["version"]) != 1 ||
		rebates[0]["enabled"] != true || gifts[0]["enabled"] != true || gifts[0]["no_auto_gift"] != false {
		t.Fatalf("first snapshot rebates=%#v gifts=%#v", rebates, gifts)
	}
	if _, exists := rebates[0]["no_auto_gift"]; exists {
		t.Fatalf("rebate placeholder leaked: %#v", rebates[0])
	}
	if _, exists := gifts[0]["category"]; exists {
		t.Fatalf("gift placeholder leaked: %#v", gifts[0])
	}
	tiers, invalid := policyOverviewTiers(gifts[0])
	if invalid || len(tiers) != 1 {
		t.Fatalf("first snapshot tiers invalid=%v tiers=%#v", invalid, tiers)
	}
	rebates, gifts, err = policyOverviewRuleRows(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if called != 2 || db.Stats().InUse != 1 {
		t.Fatalf("second snapshot called=%d inUse=%d", called, db.Stats().InUse)
	}
	if transactions.Load() != 0 {
		t.Fatalf("overview attempted explicit transactions: %d", transactions.Load())
	}
	if len(rebates) != 1 || len(gifts) != 1 || Int(rebates[0]["version"]) != 2 || Int(gifts[0]["version"]) != 2 ||
		rebates[0]["enabled"] != false || gifts[0]["enabled"] != false || gifts[0]["no_auto_gift"] != true {
		t.Fatalf("second snapshot rebates=%#v gifts=%#v", rebates, gifts)
	}
	tiers, invalid = policyOverviewTiers(gifts[0])
	if invalid || len(tiers) != 0 {
		t.Fatalf("second snapshot tiers invalid=%v tiers=%#v", invalid, tiers)
	}
	if _, err := db.ExecContext(ctx, "BEGIN IMMEDIATE; ROLLBACK"); err != nil {
		t.Fatalf("pool reuse: %v", err)
	}
}

func TestCustomerPolicyOverviewVolumeAndFixedQueries(t *testing.T) {
	db := policyMigrations(t, "")
	overviewExec(t, db,
		`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<1000)
		 INSERT INTO rebate_rules(scope,customer_id,type_id,rate_bps,updated_at)
		 SELECT 'customer_all',i,1,9999,'2026-12-16T09:00:00+08:00' FROM n`,
		`INSERT INTO rebate_rules(id,scope,customer_id,product_id,unit_id,type_id,rate_bps,per_unit_cents,updated_at)
		 VALUES(2000,'customer_product',1,1,7,1,0,999999,'2026-12-16T09:00:00+08:00')`,
		`INSERT INTO gift_rules_v2(id,scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,ends_on,updated_at)
		 VALUES(2000,'customer',1,1,0,'[{"buy_quantity":10,"gift_product_id":2,"gift_quantity":2,"label":"先档","repeat":true,"max_uses":3,"buy_unit_id":7,"gift_unit_id":8,"split":[{"quantity":1,"business_type":"赠送"},{"quantity":1,"business_type":"促销"}]},{"buy_quantity":5,"gift_product_id":1,"gift_quantity":1,"label":"后档","gift_unit_id":9}]',0,'2020-12-31','2026-12-16T09:00:00+08:00')`,
	)
	customers := make([]Object, 0, 999)
	for id := int64(1); id < 1000; id++ {
		customers = append(customers, Object{"id": id, "name": fmt.Sprintf("客户%d", id), "code": fmt.Sprintf("C%d", id)})
	}
	catalog := &overviewCatalogStub{
		customers: customers,
		products: []Object{
			{"id": int64(1), "name": "商品一", "code": "P1", "units": map[int64]string{7: "箱"}},
			{"id": int64(2), "name": "赠品二", "code": "P2", "units": map[int64]string{8: "件"}},
		},
	}
	var selects, writes atomic.Int32
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	err = conn.Raw(func(driverConn any) error {
		driverConn.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, a, b, c string) int {
			switch op {
			case sqlite3.SQLITE_SELECT:
				selects.Add(1)
			case sqlite3.SQLITE_TRANSACTION, sqlite3.SQLITE_INSERT, sqlite3.SQLITE_UPDATE, sqlite3.SQLITE_DELETE:
				writes.Add(1)
				return sqlite3.SQLITE_DENY
			}
			return sqlite3.SQLITE_OK
		})
		return nil
	})
	if closeErr := conn.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	counter := &overviewQueryCountingDB{db: db}
	rebates, gifts, err := policyOverviewRuleRows(t.Context(), counter)
	if err != nil {
		t.Fatal(err)
	}
	if counter.queries.Load() != 1 || selects.Load() != 3 || writes.Load() != 0 {
		t.Fatalf("helper queries=%d selects=%d writes=%d", counter.queries.Load(), selects.Load(), writes.Load())
	}
	if len(rebates) != 1001 || len(gifts) != 1 {
		t.Fatalf("helper rebates=%d gifts=%d", len(rebates), len(gifts))
	}
	routes := policyRoutes(t, db, catalog)
	started := time.Now()
	for call := 1; call <= 2; call++ {
		before := selects.Load()
		status, writer, body := policyOverviewCall(t, routes, policyAdmin())
		if status != 200 || writer.Code != 200 {
			t.Fatalf("call %d status=%d body=%s", call, status, writer.Body.String())
		}
		if selects.Load()-before != 3 {
			t.Fatalf("call %d selects=%d", call, selects.Load()-before)
		}
		rows := Objects(body["customers"])
		if len(rows) != 1000 || Int(rows[0]["id"]) != 1 || Int(rows[999]["id"]) != 1000 {
			t.Fatalf("call %d customer count=%d", call, len(rows))
		}
		last := rows[999]
		if last["name"] != nil || last["code"] != nil || last["name_missing"] != true ||
			len(Objects(last["rebate_rules"])) != 1 || len(Objects(last["gift_rules"])) != 0 {
			t.Fatalf("call %d missing customer=%#v", call, last)
		}
		first := rows[0]
		firstRebates := Objects(first["rebate_rules"])
		if len(firstRebates) != 2 || firstRebates[0]["scope"] != "customer_all" ||
			Int(firstRebates[0]["rate_bps"]) != 9999 || firstRebates[1]["scope"] != "customer_product" ||
			Int(firstRebates[1]["per_unit_cents"]) != 999999 {
			t.Fatalf("call %d rebates=%#v", call, firstRebates)
		}
		gift := Objects(first["gift_rules"])[0]
		if gift["enabled"] != false || gift["ends_on"] != "2020-12-31" || gift["tiers_invalid"] != false ||
			gift["source"] != "manual" {
			t.Fatalf("call %d gift=%#v", call, gift)
		}
		tiers := Objects(gift["tiers"])
		if len(tiers) != 2 {
			t.Fatalf("call %d tiers=%#v", call, tiers)
		}
		if Int(tiers[0]["buy_quantity"]) != 10 || tiers[0]["buy_unit_name"] != "箱" ||
			tiers[0]["gift_product_name"] != "赠品二" || tiers[0]["gift_unit_name"] != "件" ||
			tiers[0]["gift_unit_name_missing"] != false || len(Objects(tiers[0]["split"])) != 2 {
			t.Fatalf("call %d first tier=%#v", call, tiers[0])
		}
		if Int(tiers[1]["buy_quantity"]) != 5 || tiers[1]["buy_unit_id"] != nil ||
			tiers[1]["buy_unit_name_missing"] != false || tiers[1]["gift_product_name"] != "商品一" ||
			tiers[1]["gift_unit_id"] != nil && Int(tiers[1]["gift_unit_id"]) != 9 ||
			tiers[1]["gift_unit_name_missing"] != true {
			t.Fatalf("call %d second tier=%#v", call, tiers[1])
		}
		if catalog.calls["ImportDirectory"] != call || catalog.calls["Customer"] != 0 ||
			catalog.calls["Products"] != 0 || catalog.calls["Bridge"] != 0 ||
			catalog.calls["UnitScheme"] != 0 || catalog.calls["BusinessTypes"] != 0 {
			t.Fatalf("call %d catalog calls=%#v", call, catalog.calls)
		}
	}
	if writes.Load() != 0 {
		t.Fatalf("volume overview attempted writes or transactions: %d", writes.Load())
	}
	t.Logf("1000-customer overview: 2 calls in %s, QueryContext=1, authorizer-selects=%d, catalog-imports=%d",
		time.Since(started), selects.Load(), catalog.calls["ImportDirectory"])
}

func TestCustomerPolicyOverviewCancellationAndReadFailureRecover(t *testing.T) {
	for _, mode := range []string{"cancel", "read-error"} {
		t.Run(mode, func(t *testing.T) {
			db, err := OpenDB(filepath.Join(t.TempDir(), "recovery.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			db.SetMaxOpenConns(1)
			db.SetMaxIdleConns(1)
			t.Cleanup(func() { db.Close() })
			overviewExec(t, db,
				`INSERT INTO rebate_rules(id,scope,customer_id,type_id,rate_bps,enabled,version,source,updated_by,updated_at) VALUES
				 (1,'customer_all',1,1,100,1,1,'manual','admin','2026-12-16T09:00:00+08:00'),
				 (2,'customer_all',2,1,200,1,1,'manual','admin','2026-12-16T09:00:00+08:00')`,
				`INSERT INTO gift_rules_v2(id,scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_by,updated_at)
				 VALUES(1,'customer',1,10,1,'[]',0,1,'manual','admin','2026-12-16T09:00:00+08:00')`,
			)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			conn, err := db.Conn(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			var failing atomic.Bool
			failing.Store(true)
			err = conn.Raw(func(driverConn any) error {
				return driverConn.(*sqlite3.SQLiteConn).RegisterFunc("overview_recovery_probe", func(version int64) (int64, error) {
					call := calls.Add(1)
					if failing.Load() {
						if mode == "cancel" {
							cancel()
							return 0, context.Canceled
						}
						if call >= 2 {
							return 0, errors.New("private read failure")
						}
					}
					return version, nil
				}, false)
			})
			if err != nil {
				conn.Close()
				t.Fatal(err)
			}
			if _, err := conn.ExecContext(t.Context(),
				`CREATE TEMP VIEW rebate_rules AS SELECT overview_recovery_probe(version) AS version,* FROM main.rebate_rules`); err != nil {
				conn.Close()
				t.Fatal(err)
			}
			if err := conn.Close(); err != nil {
				t.Fatal(err)
			}
			catalog := &overviewCatalogStub{
				customers: []Object{
					{"id": int64(1), "name": "客户一", "code": "C1"},
					{"id": int64(2), "name": "客户二", "code": "C2"},
				},
				products: []Object{
					{"id": int64(10), "name": "商品十", "code": "P10", "units": map[int64]string{7: "箱"}},
				},
			}
			routes := policyRoutes(t, db, catalog)
			handler := routes["GET /api/admin/customer-policy-overview"]
			req := httptest.NewRequest("GET", "/api/admin/customer-policy-overview", nil)
			if mode == "cancel" {
				req = req.WithContext(ctx)
			}
			recorder := httptest.NewRecorder()
			if err := handler(recorder, req, policyAdmin()); err == nil {
				t.Fatalf("injected %s did not fail: body=%s", mode, recorder.Body.String())
			}
			if recorder.Body.Len() != 0 {
				t.Fatalf("injected %s wrote partial response: %s", mode, recorder.Body.String())
			}
			if catalog.calls["ImportDirectory"] != 0 {
				t.Fatalf("injected %s reached directory: %#v", mode, catalog.calls)
			}
			if db.Stats().InUse != 0 {
				t.Fatalf("injected %s leaked a connection: inUse=%d", mode, db.Stats().InUse)
			}
			failing.Store(false)
			tx, err := db.BeginTx(context.Background(), nil)
			if err != nil {
				t.Fatalf("pool did not recover for a new transaction after %s: %v", mode, err)
			}
			if _, err := tx.ExecContext(context.Background(), `UPDATE main.rebate_rules SET version=version+1 WHERE id=1`); err != nil {
				tx.Rollback()
				t.Fatalf("write transaction after %s: %v", mode, err)
			}
			if err := tx.Rollback(); err != nil {
				t.Fatalf("rollback after %s: %v", mode, err)
			}
			status, writer, body := policyOverviewCall(t, routes, policyAdmin())
			if status != 200 || writer.Code != 200 || len(Objects(body["customers"])) != 2 {
				t.Fatalf("overview after %s status=%d body=%s", mode, status, writer.Body.String())
			}
			if catalog.calls["ImportDirectory"] != 1 || catalog.calls["Customer"] != 0 || catalog.calls["Bridge"] != 0 {
				t.Fatalf("catalog calls after %s: %#v", mode, catalog.calls)
			}
			if db.Stats().InUse != 0 {
				t.Fatalf("successful call leaked connection: inUse=%d", db.Stats().InUse)
			}
		})
	}
}

func TestPolicyOverviewTierValidationEdges(t *testing.T) {
	const base = `{"buy_quantity":2,"gift_product_id":888,"gift_quantity":1,"label":"旧档"`
	one := func(extra string) string { return "[" + base + extra + "}]" }
	cases := []struct {
		name       string
		raw        string
		noAutoGift bool
		invalid    bool
		count      int
	}{
		{"legacy", one(""), false, false, 1},
		{"block", "[]", true, false, 0},
		{"empty", "[]", false, true, 0},
		{"conflict", one(""), true, true, 0},
		{"null", "null", true, true, 0},
		{"emptyobj", "[{}]", false, true, 0},
		{"nullrepeat", one(`,"repeat":null`), false, true, 0},
		{"nullsplit", one(`,"split":null`), false, false, 1},
		{"emptysplit", one(`,"split":[]`), false, true, 0},
		{"cap", one(`,"max_uses":2`), false, true, 0},
		{"unit", one(`,"buy_unit_id":0`), false, true, 0},
		{"dup", "[" + base + "}," + base + "}]", false, true, 0},
		{"diffunit", "[" + base + "}," + base + `,"buy_unit_id":1}]`, false, false, 2},
		{"nullmember", "[" + base + "},null]", false, true, 0},
		{"trailing", one("") + "{}", false, true, 0},
		{"json_whitespace", " \t\r\n" + one("") + "\r\n\t ", false, false, 1},
		{"linebreaks", "[\r\n\t" + base + "}\r\n]", false, false, 1},
		{"vertical_tab_prefix", "\v" + one(""), false, true, 0},
		{"vertical_tab_suffix", one("") + "\v", false, true, 0},
		{"vertical_tab_inside", "[\v" + base + "}]", false, true, 0},
		{"nbsp_prefix", "\u00a0" + one(""), false, true, 0},
		{"ideographic_suffix", one("") + "\u3000", false, true, 0},
		{"bom_prefix", "\ufeff" + one(""), false, true, 0},
		{"truncated", "[" + base + "}", false, true, 0},
		{"null_auto", "null", false, true, 0},
		{"splitSum", `[{"buy_quantity":2,"gift_product_id":888,"gift_quantity":1,"label":"拆档","split":[{"quantity":1,"business_type":"甲"},{"quantity":1,"business_type":"乙"}]}]`, false, true, 0},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			row := Object{"tiers_json": test.raw, "no_auto_gift": test.noAutoGift}
			tiers, invalid := policyOverviewTiers(row)
			if invalid != test.invalid || len(tiers) != test.count {
				t.Fatalf("invalid=%v tiers=%#v want invalid=%v count=%d", invalid, tiers, test.invalid, test.count)
			}
			if _, exists := row["tiers_json"]; exists {
				t.Fatalf("tiers_json retained: %#v", row)
			}
			if invalid && len(tiers) != 0 {
				t.Fatalf("invalid tiers not cleared: %#v", tiers)
			}
		})
	}
	legacyRow := Object{"tiers_json": one(""), "no_auto_gift": false}
	legacy, invalid := policyOverviewTiers(legacyRow)
	if invalid || len(legacy) != 1 || legacy[0]["repeat"] != false || !overviewNullableNil(legacy[0]["buy_unit_id"]) ||
		!overviewNullableNil(legacy[0]["gift_unit_id"]) || !overviewNullableNil(legacy[0]["max_uses"]) {
		t.Fatalf("legacy tier=%#v invalid=%v", legacy, invalid)
	}
	diffRow := Object{"tiers_json": "[" + base + "}," + base + `,"buy_unit_id":1}]`, "no_auto_gift": false}
	diff, invalid := policyOverviewTiers(diffRow)
	secondUnit, ok := diff[1]["buy_unit_id"].(*int64)
	if invalid || len(diff) != 2 || !overviewNullableNil(diff[0]["buy_unit_id"]) || !ok || secondUnit == nil || *secondUnit != 1 {
		t.Fatalf("different-unit tiers=%#v invalid=%v", diff, invalid)
	}
}

func TestPolicyOverviewTierValidationBoundaries(t *testing.T) {
	tierArray := func(count int) string {
		parts := make([]string, count)
		for index := range parts {
			parts[index] = fmt.Sprintf(`{"buy_quantity":%d,"gift_product_id":1,"gift_quantity":1,"label":"档%d"}`, index+1, index+1)
		}
		return "[" + strings.Join(parts, ",") + "]"
	}
	segment := func(quantity int, business string) string {
		return fmt.Sprintf(`{"quantity":%d,"business_type":%q}`, quantity, business)
	}
	splitTier := func(giftQuantity int, segments ...string) string {
		return fmt.Sprintf(`[{"buy_quantity":2,"gift_product_id":1,"gift_quantity":%d,"label":"拆分","split":[%s]}]`,
			giftQuantity, strings.Join(segments, ","))
	}
	tenSegments := make([]string, 10)
	for index := range tenSegments {
		tenSegments[index] = segment(1, "赠送")
	}
	elevenSegments := append(append([]string{}, tenSegments...), segment(1, "赠送"))
	cases := []struct {
		name    string
		raw     string
		invalid bool
		count   int
	}{
		{"twenty_five_tiers", tierArray(25), false, 25},
		{"twenty_six_tiers", tierArray(26), true, 0},
		{"buy_min", `[{"buy_quantity":1,"gift_product_id":1,"gift_quantity":1,"label":"下界"}]`, false, 1},
		{"buy_zero", `[{"buy_quantity":0,"gift_product_id":1,"gift_quantity":1,"label":"零"}]`, true, 0},
		{"buy_max", `[{"buy_quantity":100000,"gift_product_id":1,"gift_quantity":1,"label":"上界"}]`, false, 1},
		{"buy_over", `[{"buy_quantity":100001,"gift_product_id":1,"gift_quantity":1,"label":"超界"}]`, true, 0},
		{"gift_max", `[{"buy_quantity":2,"gift_product_id":1,"gift_quantity":100000,"label":"上界"}]`, false, 1},
		{"gift_over", `[{"buy_quantity":2,"gift_product_id":1,"gift_quantity":100001,"label":"超界"}]`, true, 0},
		{"gift_id_zero", `[{"buy_quantity":2,"gift_product_id":0,"gift_quantity":1,"label":"零"}]`, true, 0},
		{"gift_id_over", `[{"buy_quantity":2,"gift_product_id":9007199254740992,"gift_quantity":1,"label":"超"}]`, true, 0},
		{"gift_id_negative", `[{"buy_quantity":2,"gift_product_id":-1,"gift_quantity":1,"label":"负"}]`, true, 0},
		{"buy_unit_negative", `[{"buy_quantity":2,"gift_product_id":1,"gift_quantity":1,"label":"负","buy_unit_id":-1}]`, true, 0},
		{"gift_unit_zero", `[{"buy_quantity":2,"gift_product_id":1,"gift_quantity":1,"label":"零","gift_unit_id":0}]`, true, 0},
		{"repeat_max_min", `[{"buy_quantity":2,"gift_product_id":1,"gift_quantity":1,"label":"循环","repeat":true,"max_uses":1}]`, false, 1},
		{"repeat_max_max", `[{"buy_quantity":2,"gift_product_id":1,"gift_quantity":1,"label":"循环","repeat":true,"max_uses":100000}]`, false, 1},
		{"repeat_max_zero", `[{"buy_quantity":2,"gift_product_id":1,"gift_quantity":1,"label":"循环","repeat":true,"max_uses":0}]`, true, 0},
		{"repeat_max_over", `[{"buy_quantity":2,"gift_product_id":1,"gift_quantity":1,"label":"循环","repeat":true,"max_uses":100001}]`, true, 0},
		{"non_repeat_max", `[{"buy_quantity":2,"gift_product_id":1,"gift_quantity":1,"label":"非循环","repeat":false,"max_uses":1}]`, true, 0},
		{"blank_label", `[{"buy_quantity":2,"gift_product_id":1,"gift_quantity":1,"label":"   "}]`, true, 0},
		{"control_label", `[{"buy_quantity":2,"gift_product_id":1,"gift_quantity":1,"label":"档\n位"}]`, true, 0},
		{"label_120", `[{"buy_quantity":2,"gift_product_id":1,"gift_quantity":1,"label":"` + strings.Repeat("名", 120) + `"}]`, false, 1},
		{"label_121", `[{"buy_quantity":2,"gift_product_id":1,"gift_quantity":1,"label":"` + strings.Repeat("名", 121) + `"}]`, true, 0},
		{"float_quantity", `[{"buy_quantity":1.5,"gift_product_id":1,"gift_quantity":1,"label":"小数"}]`, true, 0},
		{"string_quantity", `[{"buy_quantity":"2","gift_product_id":1,"gift_quantity":1,"label":"字符串"}]`, true, 0},
		{"bool_gift_quantity", `[{"buy_quantity":2,"gift_product_id":1,"gift_quantity":true,"label":"布尔"}]`, true, 0},
		{"missing_label", `[{"buy_quantity":2,"gift_product_id":1,"gift_quantity":1}]`, true, 0},
		{"null_quantity", `[{"buy_quantity":null,"gift_product_id":1,"gift_quantity":1,"label":"空"}]`, true, 0},
		{"duplicate_key", `[{"buy_quantity":2,"buy_quantity":3,"gift_product_id":1,"gift_quantity":1,"label":"重复键"}]`, true, 0},
		{"duplicate_diff_product", `[{"buy_quantity":2,"gift_product_id":1,"gift_quantity":1,"label":"甲"},{"buy_quantity":2,"gift_product_id":2,"gift_quantity":1,"label":"乙"}]`, true, 0},
		{"unknown_field", `[{"buy_quantity":2,"gift_product_id":1,"gift_quantity":1,"label":"历史","legacy_note":"keep","meta":{"x":1}}]`, false, 1},
		{"split_two", splitTier(2, segment(1, "赠送"), segment(1, "促销")), false, 1},
		{"split_one", splitTier(1, segment(1, "赠送")), true, 0},
		{"split_ten", splitTier(10, tenSegments...), false, 1},
		{"split_eleven", splitTier(11, elevenSegments...), true, 0},
		{"split_zero_quantity", splitTier(2, segment(0, "赠送"), segment(2, "促销")), true, 0},
		{"split_bad_sum", splitTier(2, segment(1, "赠送"), segment(2, "促销")), true, 0},
		{"split_blank_type", splitTier(2, segment(1, "赠送"), segment(1, "   ")), true, 0},
		{"split_control_type", splitTier(2, segment(1, "赠送"), segment(1, "促销\n赠送")), true, 0},
		{"split_type_50", splitTier(2, segment(1, strings.Repeat("类", 50)), segment(1, "赠送")), false, 1},
		{"split_type_51", splitTier(2, segment(1, strings.Repeat("类", 51)), segment(1, "赠送")), true, 0},
		{"split_missing_quantity", splitTier(2, `{"business_type":"赠送"}`, segment(1, "促销")), true, 0},
		{"split_missing_type", splitTier(2, `{"quantity":1}`, segment(1, "促销")), true, 0},
		{"split_null_quantity", splitTier(2, `{"quantity":null,"business_type":"赠送"}`, segment(1, "促销")), true, 0},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			row := Object{"tiers_json": test.raw, "no_auto_gift": false}
			tiers, invalid := policyOverviewTiers(row)
			if invalid != test.invalid || len(tiers) != test.count {
				t.Fatalf("invalid=%v tiers=%#v want invalid=%v count=%d", invalid, tiers, test.invalid, test.count)
			}
			if _, exists := row["tiers_json"]; exists {
				t.Fatalf("tiers_json retained: %#v", row)
			}
			if test.invalid && len(tiers) != 0 {
				t.Fatalf("invalid tiers not cleared: %#v", tiers)
			}
		})
	}
	unknown := Object{"tiers_json": `[{"buy_quantity":2,"gift_product_id":1,"gift_quantity":1,"label":"历史","legacy_note":"keep"}]`, "no_auto_gift": false}
	values, invalid := policyOverviewTiers(unknown)
	if invalid || len(values) != 1 {
		t.Fatalf("unknown field tier invalid=%v tiers=%#v", invalid, values)
	}
	if _, exists := values[0]["legacy_note"]; exists {
		t.Fatalf("unknown field leaked: %#v", values[0])
	}
	invalidUTF8 := Object{
		"tiers_json":   `[{"buy_quantity":2,"gift_product_id":1,"gift_quantity":1,"label":"` + string([]byte{0xff}) + `"}]`,
		"no_auto_gift": false,
	}
	if tiers, invalid := policyOverviewTiers(invalidUTF8); !invalid || len(tiers) != 0 {
		t.Fatalf("invalid UTF-8 tiers=%#v invalid=%v", tiers, invalid)
	}
}

func TestPolicyOverviewTiersKeepStoredOrder(t *testing.T) {
	raw := `[{"buy_quantity":10,"gift_product_id":2,"gift_quantity":2,"label":" \u3000先\u00a0档\u3000 ","repeat":true,"max_uses":2,"buy_unit_id":7,"gift_unit_id":1,"split":[{"quantity":1,"business_type":" 赠送 "},{"quantity":1,"business_type":"\u3000促销 "}]},{"buy_quantity":5,"gift_product_id":1,"gift_quantity":1,"label":" 后档 "}]`
	row := Object{"tiers_json": raw, "no_auto_gift": false}
	tiers, invalid := policyOverviewTiers(row)
	if invalid || len(tiers) != 2 || Int(tiers[0]["buy_quantity"]) != 10 || tiers[0]["label"] != " \u3000先\u00a0档\u3000 " ||
		Int(tiers[1]["buy_quantity"]) != 5 || tiers[1]["label"] != " 后档 " {
		t.Fatalf("stored tier order changed: invalid=%v tiers=%#v", invalid, tiers)
	}
	segments, ok := tiers[0]["split"].([]policyGiftSplit)
	if !ok || len(segments) != 2 || segments[0].Quantity != 1 || segments[0].BusinessType != " 赠送 " ||
		segments[1].BusinessType != "\u3000促销 " {
		t.Fatalf("stored split changed: %#v", tiers[0]["split"])
	}
}

func TestPolicyCheckGiftSharedValidationPreservesSaveSemantics(t *testing.T) {
	customerID := int64(100)
	rule := policyGiftSave{
		Scope: "customer", CustomerID: &customerID, ProductID: 10,
		Tiers: []policyTier{
			{BuyQuantity: 10, GiftProductID: 20, GiftQuantity: 1, Label: "  十  "},
			{BuyQuantity: 5, GiftProductID: 20, GiftQuantity: 1, Label: "  五  "},
		},
	}
	if err := policyCheckGift(&rule); err != nil {
		t.Fatal(err)
	}
	if len(rule.Tiers) != 2 || rule.Tiers[0].BuyQuantity != 5 || rule.Tiers[0].Label != "五" ||
		rule.Tiers[1].BuyQuantity != 10 || rule.Tiers[1].Label != "十" {
		t.Fatalf("save normalization changed: %#v", rule.Tiers)
	}
	blocked := policyGiftSave{Scope: "customer", CustomerID: &customerID, ProductID: 10, NoAutoGift: true}
	if err := policyCheckGift(&blocked); err != nil {
		t.Fatal(err)
	}
	if blocked.Tiers == nil || len(blocked.Tiers) != 0 {
		t.Fatalf("nil tiers not normalized to empty slice: %#v", blocked.Tiers)
	}
	duplicate := policyGiftSave{
		Scope: "customer", CustomerID: &customerID, ProductID: 10,
		Tiers: []policyTier{
			{BuyQuantity: 2, GiftProductID: 20, GiftQuantity: 1, Label: "重复"},
			{BuyQuantity: 2, GiftProductID: 20, GiftQuantity: 1, Label: "重复"},
		},
	}
	if err := policyCheckGift(&duplicate); err == nil {
		t.Fatal("duplicate thresholds accepted on save")
	}
}

func TestCustomerPolicyOverviewMatchesPricingOnStoredTierJSON(t *testing.T) {
	db := policyMigrations(t, "")
	const day = "2026-12-16"
	const tierBody = `{"buy_quantity":1,"gift_product_id":2,"gift_quantity":1,"label":"档"`
	const tierJSON = tierBody + "}"
	const valid = "[" + tierJSON + "]"
	const markedBody = `{"buy_quantity":1,"gift_product_id":2,"gift_quantity":1,"label":"RAW-LEAK"}`
	const marked = "[" + markedBody + "]"
	const globalRaw = `[{"buy_quantity":1,"gift_product_id":3,"gift_quantity":1,"label":"通用","repeat":false}]`
	int64Pointer := func(value int64) *int64 { return &value }
	baseCustomer := &GiftHit{RuleID: 1, BuyQuantity: 1, GiftProductID: 2, GiftQuantity: 1, Label: "档", Source: "customer_product"}
	globalHit := &GiftHit{RuleID: 2, BuyQuantity: 1, GiftProductID: 3, GiftQuantity: 1, Label: "通用", Source: "product_default"}
	unicodeCustomer := &GiftHit{
		RuleID: 1, BuyQuantity: 10, GiftProductID: 2, GiftQuantity: 2,
		Label: " \u3000买十\u00a0送二\u00a0 ", Source: "customer_product",
		Repeat: true, MaxUses: int64Pointer(2), GiftUnitID: int64Pointer(1),
		Split: []GiftSplit{{Quantity: 1, BusinessType: " 赠送 "}, {Quantity: 1, BusinessType: "\u3000促销 "}},
	}
	splitCustomer := &GiftHit{
		RuleID: 1, BuyQuantity: 1, GiftProductID: 2, GiftQuantity: 2,
		Label: "拆档", Source: "customer_product",
		Split: []GiftSplit{{Quantity: 1, BusinessType: " 赠送 "}, {Quantity: 1, BusinessType: "\u3000促销赠送 "}},
	}
	controlSplitCustomer := &GiftHit{
		RuleID: 1, BuyQuantity: 1, GiftProductID: 2, GiftQuantity: 2,
		Label: "拆档", Source: "customer_product",
		Split: []GiftSplit{{Quantity: 1, BusinessType: "赠送\n"}, {Quantity: 1, BusinessType: "促销"}},
	}
	missingLabelCustomer := &GiftHit{RuleID: 1, BuyQuantity: 1, GiftProductID: 2, GiftQuantity: 1, Label: "", Source: "customer_product"}
	rawLeakCustomer := &GiftHit{RuleID: 1, BuyQuantity: 1, GiftProductID: 2, GiftQuantity: 1, Label: "RAW-LEAK", Source: "customer_product"}
	duplicateCustomer := &GiftHit{RuleID: 1, BuyQuantity: 1, GiftProductID: 2, GiftQuantity: 8, Label: "档", Source: "customer_product"}
	aliasCustomer := &GiftHit{RuleID: 1, BuyQuantity: 1, GiftProductID: 2, GiftQuantity: 7, Label: "档", Source: "customer_product"}
	tieCustomer := &GiftHit{RuleID: 1, BuyQuantity: 1, GiftProductID: 2, GiftQuantity: 9, Label: "专档", Source: "customer_product"}
	type matrixCheck func(t *testing.T, gift Object, tiers []Object, hits []GiftHit)
	type matrixCase struct {
		name         string
		raw          string
		noAutoGift   bool
		quantity     int64
		leak         string
		invalid      bool
		tierCount    int
		wantCustomer *GiftHit
		wantDefault  bool
		check        matrixCheck
	}
	cases := []matrixCase{
		{name: "valid_json_whitespace", raw: " \t\r\n" + valid + "\r\n\t ", tierCount: 1, wantCustomer: baseCustomer, wantDefault: true},
		{name: "valid_internal_newlines", raw: "[\r\n\t" + tierJSON + "\r\n]", tierCount: 1, wantCustomer: baseCustomer, wantDefault: true},
		{
			name: "valid_unknown_fields", raw: `[{"buy_quantity":1,"gift_product_id":2,"gift_quantity":1,"label":"档","opaque":1e999,"legacy":{"nested":[true,null]}}]`,
			leak: "opaque", tierCount: 1, wantCustomer: baseCustomer, wantDefault: true,
			check: func(t *testing.T, gift Object, tiers []Object, hits []GiftHit) {
				if _, exists := tiers[0]["opaque"]; exists {
					t.Fatalf("unknown field leaked: %#v", tiers[0])
				}
				if _, exists := tiers[0]["legacy"]; exists {
					t.Fatalf("unknown nested field leaked: %#v", tiers[0])
				}
			},
		},
		{
			name: "valid_unicode_order_split", quantity: 10, tierCount: 2, wantCustomer: unicodeCustomer, wantDefault: true,
			raw: `[{"buy_quantity":10,"gift_product_id":2,"gift_quantity":2,"label":" \u3000买十\u00a0送二\u00a0 ","repeat":true,"max_uses":2,"buy_unit_id":2,"gift_unit_id":1,"split":[{"quantity":1,"business_type":" 赠送 "},{"quantity":1,"business_type":"\u3000促销 "}]},{"buy_quantity":5,"gift_product_id":3,"gift_quantity":1,"label":"后档","buy_unit_id":2}]`,
			check: func(t *testing.T, gift Object, tiers []Object, hits []GiftHit) {
				if Int(tiers[0]["buy_quantity"]) != 10 || tiers[0]["label"] != " \u3000买十\u00a0送二\u00a0 " ||
					tiers[0]["repeat"] != true || Int(tiers[0]["max_uses"]) != 2 || Int(tiers[0]["buy_unit_id"]) != 2 ||
					Int(tiers[0]["gift_unit_id"]) != 1 || Int(tiers[0]["gift_quantity"]) != 2 {
					t.Fatalf("stored unicode tier changed: %#v", tiers[0])
				}
				segments := Objects(tiers[0]["split"])
				if len(segments) != 2 || segments[0]["business_type"] != " 赠送 " || segments[1]["business_type"] != "\u3000促销 " {
					t.Fatalf("stored unicode split changed: %#v", tiers[0]["split"])
				}
				if Int(tiers[1]["buy_quantity"]) != 5 || tiers[1]["label"] != "后档" {
					t.Fatalf("stored tier order changed: %#v", tiers)
				}
			},
		},
		{name: "invalid_vertical_tab_prefix", raw: "\v" + marked, leak: "RAW-LEAK", invalid: true, wantDefault: true},
		{name: "invalid_nbsp_suffix", raw: marked + "\u00a0", leak: "RAW-LEAK", invalid: true, wantDefault: true},
		{name: "invalid_ideographic_internal", raw: "[\u3000" + markedBody + "]", leak: "RAW-LEAK", invalid: true, wantDefault: true},
		{name: "invalid_bom_prefix", raw: "\ufeff" + marked, leak: "RAW-LEAK", invalid: true, wantDefault: true},
		{name: "invalid_trailing_object", raw: marked + "{}", leak: "RAW-LEAK", invalid: true, wantDefault: true},
		{name: "invalid_truncated", raw: marked[:len(marked)-1], leak: "RAW-LEAK", invalid: true, wantDefault: true},
		{name: "block_empty", raw: "[]", noAutoGift: true},
		{name: "block_null", raw: "null", noAutoGift: true, invalid: true},
		{name: "block_with_tiers", raw: marked, noAutoGift: true, leak: "RAW-LEAK", invalid: true},
		{name: "block_bad_json", raw: `{"buy_quantity":1,"label":"RAW-LEAK"`, noAutoGift: true, leak: "RAW-LEAK", invalid: true},
		{name: "auto_empty", raw: "[]", invalid: true, wantDefault: true},
		{name: "auto_null", raw: "null", invalid: true, wantDefault: true},
		{name: "auto_non_array", raw: "{}", invalid: true, wantDefault: true},
		{name: "null_member", raw: "[null]", invalid: true, wantDefault: true},
		{name: "good_plus_empty_object", raw: "[" + tierJSON + ",{}]", invalid: true, wantCustomer: baseCustomer, wantDefault: true},
		{name: "missing_label", raw: `[{"buy_quantity":1,"gift_product_id":2,"gift_quantity":1}]`, invalid: true, wantCustomer: missingLabelCustomer, wantDefault: true},
		{name: "null_quantity", raw: `[{"buy_quantity":null,"gift_product_id":2,"gift_quantity":1,"label":"RAW-LEAK"}]`, leak: "RAW-LEAK", invalid: true, wantDefault: true},
		{name: "repeat_null", raw: `[{"buy_quantity":1,"gift_product_id":2,"gift_quantity":1,"label":"RAW-LEAK","repeat":null}]`, leak: "RAW-LEAK", invalid: true, wantCustomer: rawLeakCustomer, wantDefault: true},
		{name: "duplicate_known_key", raw: `[{"buy_quantity":1,"gift_product_id":2,"gift_quantity":1,"label":"档","gift_quantity":8}]`, invalid: true, wantCustomer: duplicateCustomer, wantDefault: true},
		{
			name:      "case_alias_gift_quantity",
			raw:       `[{"buy_quantity":1,"gift_product_id":2,"gift_quantity":1,"label":"档","GIFT_QUANTITY":7}]`,
			tierCount: 1, wantCustomer: aliasCustomer, wantDefault: true,
			check: func(t *testing.T, gift Object, tiers []Object, hits []GiftHit) {
				if Int(tiers[0]["gift_quantity"]) != 7 {
					t.Fatalf("case alias overview gift_quantity=%#v", tiers[0]["gift_quantity"])
				}
			},
		},
		{
			name:      "case_alias_repeat_null",
			raw:       `[{"buy_quantity":1,"gift_product_id":2,"gift_quantity":1,"label":"档","REPEAT":null}]`,
			tierCount: 1, wantCustomer: baseCustomer, wantDefault: true,
			check: func(t *testing.T, gift Object, tiers []Object, hits []GiftHit) {
				if tiers[0]["repeat"] != false {
					t.Fatalf("case alias overview repeat=%#v", tiers[0]["repeat"])
				}
			},
		},
		{
			name: "split_null", raw: `[{"buy_quantity":1,"gift_product_id":2,"gift_quantity":1,"label":"档","split":null}]`,
			tierCount: 1, wantCustomer: baseCustomer, wantDefault: true,
			check: func(t *testing.T, gift Object, tiers []Object, hits []GiftHit) {
				if len(Objects(tiers[0]["split"])) != 0 {
					t.Fatalf("null split=%#v", tiers[0]["split"])
				}
			},
		},
		{
			name: "optional_fields_null", raw: `[{"buy_quantity":1,"gift_product_id":2,"gift_quantity":1,"label":"档","repeat":false,"max_uses":null,"buy_unit_id":null,"gift_unit_id":null,"split":null}]`,
			tierCount: 1, wantCustomer: baseCustomer, wantDefault: true,
			check: func(t *testing.T, gift Object, tiers []Object, hits []GiftHit) {
				if !overviewNullableNil(tiers[0]["max_uses"]) || !overviewNullableNil(tiers[0]["buy_unit_id"]) ||
					!overviewNullableNil(tiers[0]["gift_unit_id"]) || len(Objects(tiers[0]["split"])) != 0 {
					t.Fatalf("optional null fields=%#v", tiers[0])
				}
			},
		},
		{
			name: "split_two_legacy_names", raw: `[{"buy_quantity":1,"gift_product_id":2,"gift_quantity":2,"label":"拆档","split":[{"quantity":1,"business_type":" 赠送 "},{"quantity":1,"business_type":"\u3000促销赠送 "}]}]`,
			tierCount: 1, wantCustomer: splitCustomer, wantDefault: true,
			check: func(t *testing.T, gift Object, tiers []Object, hits []GiftHit) {
				segments := Objects(tiers[0]["split"])
				if len(segments) != 2 || segments[0]["business_type"] != " 赠送 " || segments[1]["business_type"] != "\u3000促销赠送 " {
					t.Fatalf("legacy split changed: %#v", tiers[0]["split"])
				}
			},
		},
		{name: "split_control_name", raw: `[{"buy_quantity":1,"gift_product_id":2,"gift_quantity":2,"label":"拆档","split":[{"quantity":1,"business_type":"赠送\n"},{"quantity":1,"business_type":"促销"}]}]`, invalid: true, wantCustomer: controlSplitCustomer, wantDefault: true},
		{
			name: "unit_specific_tie", tierCount: 2, wantCustomer: tieCustomer, wantDefault: true,
			raw: `[{"buy_quantity":1,"gift_product_id":2,"gift_quantity":1,"label":"档"},{"buy_quantity":1,"gift_product_id":2,"gift_quantity":9,"label":"专档","buy_unit_id":2}]`,
			check: func(t *testing.T, gift Object, tiers []Object, hits []GiftHit) {
				if Int(tiers[0]["gift_quantity"]) != 1 || Int(tiers[1]["gift_quantity"]) != 9 || Int(tiers[1]["buy_unit_id"]) != 2 {
					t.Fatalf("tie tiers=%#v", tiers)
				}
			},
		},
		{
			name: "unit_only_other", raw: `[{"buy_quantity":1,"gift_product_id":2,"gift_quantity":1,"label":"箱档","buy_unit_id":3}]`,
			tierCount: 1, wantDefault: true,
			check: func(t *testing.T, gift Object, tiers []Object, hits []GiftHit) {
				if Int(tiers[0]["buy_unit_id"]) != 3 || tiers[0]["buy_unit_name"] != "箱" {
					t.Fatalf("other-unit tier=%#v", tiers[0])
				}
			},
		},
	}
	catalog := &overviewCatalogStub{
		customers: []Object{{"id": int64(1), "name": "客户一", "code": "C1"}},
		products: []Object{
			{"id": int64(1), "name": "商品一", "code": "P1", "units": map[int64]string{2: "件", 3: "箱"}},
			{"id": int64(2), "name": "赠品二", "code": "P2", "units": map[int64]string{1: "个", 2: "盒"}},
			{"id": int64(3), "name": "赠品三", "code": "P3", "units": map[int64]string{1: "个"}},
		},
	}
	routes := policyRoutes(t, db, catalog)
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if _, err := db.Exec("DELETE FROM gift_rules_v2"); err != nil {
				t.Fatal(err)
			}
			blocked := 0
			if test.noAutoGift {
				blocked = 1
			}
			if _, err := db.Exec(`INSERT INTO gift_rules_v2(id,scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_by,updated_at) VALUES
			 (1,'customer',1,1,?,?,1,1,'manual','admin','2026-12-16T09:00:00+08:00'),
			 (2,'all',NULL,1,0,?,1,1,'manual','admin','2026-12-16T09:00:00+08:00')`, blocked, test.raw, globalRaw); err != nil {
				t.Fatalf("seed raw=%q: %v", test.raw, err)
			}
			status, writer, body := policyOverviewCall(t, routes, policyAdmin())
			if status != 200 || writer.Code != 200 {
				t.Fatalf("status=%d body=%s", status, writer.Body.String())
			}
			responseText := writer.Body.String()
			if strings.Contains(responseText, "tiers_json") || test.leak != "" && strings.Contains(responseText, test.leak) {
				t.Fatalf("response leaked raw tiers: %s", responseText)
			}
			gift := Objects(overviewCustomerByID(t, body, 1)["gift_rules"])[0]
			if _, exists := gift["tiers_json"]; exists {
				t.Fatalf("gift kept tiers_json: %#v", gift)
			}
			if gift["tiers_invalid"] != test.invalid || gift["no_auto_gift"] != test.noAutoGift {
				t.Fatalf("gift flags=%#v want invalid=%v no_auto_gift=%v", gift, test.invalid, test.noAutoGift)
			}
			tiers := Objects(gift["tiers"])
			if len(tiers) != test.tierCount {
				t.Fatalf("tiers=%#v want count %d", tiers, test.tierCount)
			}
			if test.tierCount == 0 && !strings.Contains(responseText, `"tiers":[]`) {
				t.Fatalf("empty tiers not encoded as []: %s", responseText)
			}
			quantity := test.quantity
			if quantity == 0 {
				quantity = 1
			}
			hits := overviewPricingGiftHits(t, db, 1, PolicyRef{ProductID: 1, UnitID: 2, Quantity: quantity, Eligible: true}, day)
			wantCount := 0
			if test.wantCustomer != nil {
				wantCount++
			}
			if test.wantDefault {
				wantCount++
			}
			if len(hits) != wantCount {
				t.Fatalf("pricing hits=%#v want %d", hits, wantCount)
			}
			customerHit := overviewGiftHitBySource(hits, "customer_product")
			if test.wantCustomer == nil {
				if customerHit != nil {
					t.Fatalf("unexpected customer hit=%#v", *customerHit)
				}
			} else if customerHit == nil || !overviewGiftHitEqual(*customerHit, *test.wantCustomer) {
				t.Fatalf("customer hit=%#v want=%#v", customerHit, *test.wantCustomer)
			}
			defaultHit := overviewGiftHitBySource(hits, "product_default")
			if test.wantDefault {
				if defaultHit == nil || !overviewGiftHitEqual(*defaultHit, *globalHit) {
					t.Fatalf("default hit=%#v want=%#v", defaultHit, *globalHit)
				}
			} else if defaultHit != nil {
				t.Fatalf("unexpected default hit=%#v", *defaultHit)
			}
			if test.check != nil {
				test.check(t, gift, tiers, hits)
			}
		})
	}
	if catalog.calls["Customer"] != 0 || catalog.calls["Products"] != 0 || catalog.calls["Bridge"] != 0 ||
		catalog.calls["UnitScheme"] != 0 || catalog.calls["BusinessTypes"] != 0 {
		t.Fatalf("overview made per-item catalog calls: %#v", catalog.calls)
	}
}

func TestCustomerPolicyOverviewRetainsLifecycleForInactiveAndBadRules(t *testing.T) {
	db := policyMigrations(t, "")
	overviewExec(t, db,
		`INSERT INTO gift_rules_v2(id,scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,starts_on,ends_on,version,source,updated_by,updated_at) VALUES
		 (1,'customer',1,1,0,'{"secret":"LIFECYCLE-BAD',0,'2026-01-01','2026-01-31',1,'manual','admin','2026-12-16T09:00:00+08:00'),
		 (2,'customer',1,2,0,'[]',1,'2099-01-01',NULL,2,'manual','admin','2026-12-16T09:00:00+08:00'),
		 (3,'customer',2,1,1,'[]',1,'2020-01-01','2020-12-31',3,'manual','admin','2026-12-16T09:00:00+08:00'),
		 (4,'all',NULL,1,0,'[{"buy_quantity":1,"gift_product_id":20,"gift_quantity":1,"label":"通用一","repeat":false}]',1,NULL,NULL,1,'manual','admin','2026-12-16T09:00:00+08:00'),
		 (5,'all',NULL,2,0,'[{"buy_quantity":1,"gift_product_id":20,"gift_quantity":1,"label":"通用二","repeat":false}]',1,NULL,NULL,1,'manual','admin','2026-12-16T09:00:00+08:00')`,
	)
	catalog := &overviewCatalogStub{
		customers: []Object{{"id": int64(1), "name": "客户一", "code": "C1"}, {"id": int64(2), "name": "客户二", "code": "C2"}},
		products: []Object{
			{"id": int64(1), "name": "商品一", "code": "P1", "units": map[int64]string{2: "件"}},
			{"id": int64(2), "name": "商品二", "code": "P2", "units": map[int64]string{2: "件"}},
			{"id": int64(20), "name": "赠品二十", "code": "P20", "units": map[int64]string{1: "个"}},
		},
	}
	status, writer, body := policyOverviewCall(t, policyRoutes(t, db, catalog), policyAdmin())
	if status != 200 || writer.Code != 200 {
		t.Fatalf("status=%d body=%s", status, writer.Body.String())
	}
	if strings.Contains(writer.Body.String(), "LIFECYCLE-BAD") || strings.Contains(writer.Body.String(), "tiers_json") {
		t.Fatalf("lifecycle response leaked raw tiers: %s", writer.Body.String())
	}
	customer1 := overviewCustomerByID(t, body, 1)
	rules1 := Objects(customer1["gift_rules"])
	if len(rules1) != 2 {
		t.Fatalf("customer1 gift rules=%#v", rules1)
	}
	disabled := overviewFindByID(t, rules1, 1)
	if disabled["enabled"] != false || disabled["starts_on"] != "2026-01-01" || disabled["ends_on"] != "2026-01-31" ||
		disabled["no_auto_gift"] != false || disabled["tiers_invalid"] != true || len(Objects(disabled["tiers"])) != 0 {
		t.Fatalf("disabled bad rule=%#v", disabled)
	}
	future := overviewFindByID(t, rules1, 2)
	if future["enabled"] != true || future["starts_on"] != "2099-01-01" || future["ends_on"] != nil ||
		future["no_auto_gift"] != false || future["tiers_invalid"] != true || len(Objects(future["tiers"])) != 0 {
		t.Fatalf("future bad rule=%#v", future)
	}
	customer2 := overviewCustomerByID(t, body, 2)
	rules2 := Objects(customer2["gift_rules"])
	if len(rules2) != 1 {
		t.Fatalf("customer2 gift rules=%#v", rules2)
	}
	expired := overviewFindByID(t, rules2, 3)
	if expired["enabled"] != true || expired["starts_on"] != "2020-01-01" || expired["ends_on"] != "2020-12-31" ||
		expired["no_auto_gift"] != true || expired["tiers_invalid"] != false || len(Objects(expired["tiers"])) != 0 {
		t.Fatalf("expired blocked rule=%#v", expired)
	}
	customer1Product1 := overviewPricingGiftHits(t, db, 1, PolicyRef{ProductID: 1, UnitID: 2, Quantity: 1, Eligible: true}, "2026-12-16")
	if len(customer1Product1) != 1 || customer1Product1[0].Source != "product_default" || customer1Product1[0].Label != "通用一" {
		t.Fatalf("customer1 product1 pricing=%#v", customer1Product1)
	}
	customer1Product2 := overviewPricingGiftHits(t, db, 1, PolicyRef{ProductID: 2, UnitID: 2, Quantity: 1, Eligible: true}, "2026-12-16")
	if len(customer1Product2) != 1 || customer1Product2[0].Source != "product_default" || customer1Product2[0].Label != "通用二" {
		t.Fatalf("customer1 product2 pricing=%#v", customer1Product2)
	}
	customer2Product1 := overviewPricingGiftHits(t, db, 2, PolicyRef{ProductID: 1, UnitID: 2, Quantity: 1, Eligible: true}, "2026-12-16")
	if len(customer2Product1) != 1 || customer2Product1[0].Source != "product_default" || customer2Product1[0].Label != "通用一" {
		t.Fatalf("customer2 product1 pricing=%#v", customer2Product1)
	}
}

func TestCustomerPolicyOverviewAndPricingPreserveBadGoodRowsTogether(t *testing.T) {
	db := policyMigrations(t, "")
	overviewExec(t, db,
		`INSERT INTO gift_rules_v2(id,scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_by,updated_at) VALUES
		 (1,'customer',1,1,0,'{"secret":"COEXIST-SECRET"',1,1,'manual','admin','2026-12-16T09:00:00+08:00'),
		 (2,'customer',1,2,0,'[{"buy_quantity":2,"gift_product_id":20,"gift_quantity":1,"label":"好档","repeat":false,"buy_unit_id":2}]',1,2,'manual','admin','2026-12-16T09:00:00+08:00'),
		 (3,'customer',2,1,1,'[]',1,3,'manual','admin','2026-12-16T09:00:00+08:00'),
		 (4,'all',NULL,1,0,'[{"buy_quantity":1,"gift_product_id":10,"gift_quantity":1,"label":"通用一","repeat":false}]',1,1,'manual','admin','2026-12-16T09:00:00+08:00'),
		 (5,'all',NULL,2,0,'[{"buy_quantity":1,"gift_product_id":30,"gift_quantity":1,"label":"通用二","repeat":false}]',1,1,'manual','admin','2026-12-16T09:00:00+08:00')`,
	)
	catalog := &overviewCatalogStub{
		customers: []Object{{"id": int64(1), "name": "客户一", "code": "C1"}, {"id": int64(2), "name": "客户二", "code": "C2"}},
		products: []Object{
			{"id": int64(1), "name": "商品一", "code": "P1", "units": map[int64]string{2: "件"}},
			{"id": int64(2), "name": "商品二", "code": "P2", "units": map[int64]string{2: "件"}},
			{"id": int64(10), "name": "赠品十", "code": "P10", "units": map[int64]string{1: "个"}},
			{"id": int64(20), "name": "赠品二十", "code": "P20", "units": map[int64]string{1: "个"}},
			{"id": int64(30), "name": "赠品三十", "code": "P30", "units": map[int64]string{1: "个"}},
		},
	}
	status, writer, body := policyOverviewCall(t, policyRoutes(t, db, catalog), policyAdmin())
	if status != 200 || writer.Code != 200 {
		t.Fatalf("status=%d body=%s", status, writer.Body.String())
	}
	if strings.Contains(writer.Body.String(), "COEXIST-SECRET") || strings.Contains(writer.Body.String(), "tiers_json") {
		t.Fatalf("coexistence response leaked raw tiers: %s", writer.Body.String())
	}
	customer1 := overviewCustomerByID(t, body, 1)
	rules1 := Objects(customer1["gift_rules"])
	if len(rules1) != 2 {
		t.Fatalf("customer1 gift rules=%#v", rules1)
	}
	bad := overviewFindByID(t, rules1, 1)
	if bad["tiers_invalid"] != true || len(Objects(bad["tiers"])) != 0 {
		t.Fatalf("bad coexist rule=%#v", bad)
	}
	good := overviewFindByID(t, rules1, 2)
	if good["tiers_invalid"] != false || len(Objects(good["tiers"])) != 1 {
		t.Fatalf("good coexist rule=%#v", good)
	}
	goodTier := Objects(good["tiers"])[0]
	if Int(goodTier["buy_quantity"]) != 2 || Int(goodTier["gift_product_id"]) != 20 || goodTier["gift_product_name"] != "赠品二十" {
		t.Fatalf("good coexist tier=%#v", goodTier)
	}
	customer2 := overviewCustomerByID(t, body, 2)
	rules2 := Objects(customer2["gift_rules"])
	if len(rules2) != 1 {
		t.Fatalf("customer2 gift rules=%#v", rules2)
	}
	blocked := overviewFindByID(t, rules2, 3)
	if blocked["tiers_invalid"] != false || blocked["no_auto_gift"] != true || len(Objects(blocked["tiers"])) != 0 {
		t.Fatalf("blocked coexist rule=%#v", blocked)
	}
	customer1Product1 := overviewPricingGiftHits(t, db, 1, PolicyRef{ProductID: 1, UnitID: 2, Quantity: 1, Eligible: true}, "2026-12-16")
	if len(customer1Product1) != 1 || customer1Product1[0].Source != "product_default" || customer1Product1[0].RuleID != 4 {
		t.Fatalf("customer1 product1 pricing=%#v", customer1Product1)
	}
	customer1Product2 := overviewPricingGiftHits(t, db, 1, PolicyRef{ProductID: 2, UnitID: 2, Quantity: 2, Eligible: true}, "2026-12-16")
	if len(customer1Product2) != 2 || customer1Product2[0].Source != "customer_product" || customer1Product2[0].RuleID != 2 ||
		customer1Product2[0].GiftProductID != 20 || customer1Product2[0].Label != "好档" ||
		customer1Product2[1].Source != "product_default" || customer1Product2[1].RuleID != 5 {
		t.Fatalf("customer1 product2 pricing=%#v", customer1Product2)
	}
	customer2Product1 := overviewPricingGiftHits(t, db, 2, PolicyRef{ProductID: 1, UnitID: 2, Quantity: 1, Eligible: true}, "2026-12-16")
	if len(customer2Product1) != 0 {
		t.Fatalf("customer2 blocked pricing=%#v", customer2Product1)
	}
	customer2Product2 := overviewPricingGiftHits(t, db, 2, PolicyRef{ProductID: 2, UnitID: 2, Quantity: 2, Eligible: true}, "2026-12-16")
	if len(customer2Product2) != 1 || customer2Product2[0].Source != "product_default" || customer2Product2[0].RuleID != 5 {
		t.Fatalf("customer2 product2 pricing=%#v", customer2Product2)
	}
}

func TestCustomerPolicyOverviewDirectoryCancellationAndDegrade(t *testing.T) {
	db := policyMigrations(t, "")
	overviewExec(t, db,
		`INSERT INTO rebate_rules(id,scope,customer_id,product_id,unit_id,type_id,rate_bps,enabled,version,source,updated_by,updated_at)
		 VALUES(1,'customer_product',1,10,6,1,250,1,1,'manual','admin','2026-12-16T09:00:00+08:00')`,
	)
	const path = "/api/admin/customer-policy-overview"
	for _, test := range []struct {
		name         string
		directoryErr error
	}{
		{name: "cancel_after_data"},
		{name: "cancel_after_error", directoryErr: errors.New("目录取消失败")},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			catalog := &overviewCatalogStub{
				customers:    []Object{{"id": int64(1), "name": "客户一", "code": "C1"}},
				products:     []Object{{"id": int64(10), "name": "商品十", "code": "P10", "units": map[int64]string{6: "件"}}},
				directoryErr: test.directoryErr,
			}
			catalog.onDirectory = func() { cancel() }
			handler := policyRoutes(t, db, catalog)["GET /api/admin/customer-policy-overview"]
			if handler == nil {
				t.Fatal("缺少总览路由")
			}
			recorder := httptest.NewRecorder()
			err := handler(recorder, httptest.NewRequest("GET", path, nil).WithContext(ctx), policyAdmin())
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancel error=%v body=%q", err, recorder.Body.String())
			}
			if recorder.Body.Len() != 0 {
				t.Fatalf("cancel wrote response body: %q", recorder.Body.String())
			}
			if catalog.calls["ImportDirectory"] != 1 || catalog.calls["Customer"] != 0 || catalog.calls["Products"] != 0 ||
				catalog.calls["Bridge"] != 0 || catalog.calls["UnitScheme"] != 0 || catalog.calls["BusinessTypes"] != 0 {
				t.Fatalf("cancel catalog calls=%#v", catalog.calls)
			}
			if db.Stats().InUse != 0 {
				t.Fatalf("cancel leaked database connection: inUse=%d", db.Stats().InUse)
			}
		})
	}
	failing := &overviewCatalogStub{directoryErr: errors.New("目录暂不可用")}
	status, writer, body := policyOverviewCall(t, policyRoutes(t, db, failing), policyAdmin())
	if status != 200 || writer.Code != 200 {
		t.Fatalf("directory error status=%d body=%s", status, writer.Body.String())
	}
	customer := overviewCustomerByID(t, body, 1)
	if customer["name"] != nil || customer["code"] != nil || customer["name_missing"] != true {
		t.Fatalf("directory error customer=%#v", customer)
	}
	rules := Objects(customer["rebate_rules"])
	if len(rules) != 1 || Int(rules[0]["customer_id"]) != 1 || Int(rules[0]["product_id"]) != 10 ||
		rules[0]["product_name"] != nil || rules[0]["product_missing"] != true ||
		Int(rules[0]["unit_id"]) != 6 || rules[0]["unit_name"] != nil || rules[0]["unit_name_missing"] != true {
		t.Fatalf("directory error rule=%#v", rules)
	}
	if failing.calls["ImportDirectory"] != 1 || failing.calls["Customer"] != 0 || failing.calls["Products"] != 0 || failing.calls["Bridge"] != 0 {
		t.Fatalf("directory error catalog calls=%#v", failing.calls)
	}
	valid := &overviewCatalogStub{
		customers: []Object{{"id": int64(1), "name": "客户一", "code": "C1"}},
		products:  []Object{{"id": int64(10), "name": "商品十", "code": "P10", "units": map[int64]string{6: "件"}}},
	}
	status, writer, body = policyOverviewCall(t, policyRoutes(t, db, valid), policyAdmin())
	if status != 200 || writer.Code != 200 {
		t.Fatalf("recovery status=%d body=%s", status, writer.Body.String())
	}
	customer = overviewCustomerByID(t, body, 1)
	rule := Objects(customer["rebate_rules"])[0]
	if customer["name"] != "客户一" || customer["name_missing"] != false || rule["product_name"] != "商品十" ||
		rule["unit_name"] != "件" || db.Stats().InUse != 0 {
		t.Fatalf("pool recovery customer=%#v rule=%#v inUse=%d", customer, rule, db.Stats().InUse)
	}
}
