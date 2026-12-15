package sales

import (
	"context"
	erp "github.com/Woveln/erp-sales-ordering"
	"strings"
	"testing"
)

func freightCatalog() *policyCatalogStub {
	product := func(id int64, code string) Object {
		return Object{"id": id, "code": code, "name": code, "unit": "箱", "unit_id": 7, "price_cents": 10000,
			"units": []Object{{"unit_id": 6, "name": "件", "price_cents": 1000}, {"unit_id": 7, "name": "箱", "price_cents": 10000}}}
	}
	return &policyCatalogStub{customers: []Object{{"id": 100, "name": "客户", "category": "A"}}, products: []Object{product(10, "A"), product(11, "G")}, business: Object{"degraded": false, "options": []Object{{"value": "正常"}, {"value": "赠送"}}}}
}

func TestFreightSalesUnitPricingGiftManualZeroAndSnapshot(t *testing.T) {
	db := policyMigrations(t, "")
	catalog := freightCatalog()
	app := &App{DB: db, Catalog: catalog, Contract: coreContract{}}
	app.Policy = &policyService{app}
	_, err := db.Exec(`INSERT INTO customer_product_freight(customer_id,product_id,unit_id,unit_cents) VALUES
		(100,10,6,120),(100,10,7,900),(100,11,6,10),(100,11,7,30);
		INSERT INTO gift_rules_v2(scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_at)
		VALUES('customer',100,10,0,'[{"buy_quantity":1,"gift_product_id":11,"gift_quantity":1,"label":"满赠","repeat":true,"buy_unit_id":6,"gift_unit_id":7}]',1,1,'manual','2026-01-01T00:00:00+08:00')`)
	if err != nil {
		t.Fatal(err)
	}
	u6, u7 := int64(6), int64(7)
	normal, gift := "正常", "赠送"
	sp := func(s string) *string { return &s }
	zeroTax := uint8(0)
	zero := int64(0)
	input := orderInput{RequestID: UUID(), CustomerID: 100, Header: orderHeader{InvoiceType: sp("不开票"), InvoiceTaxRate: &zeroTax}, Items: []orderItem{
		{ProductID: 10, UnitID: &u6, Quantity: 2, BusinessType: &normal, Freight: zero, RowKey: sp("same-a")},
		{ProductID: 10, UnitID: &u7, Quantity: 3, BusinessType: &normal, RowKey: sp("same-b")},
		{ProductID: 11, UnitID: &u6, Quantity: 4, BusinessType: &normal, RowKey: sp("same-c")},
		{ProductID: 11, UnitID: &u7, Quantity: 1, BusinessType: &gift, RowKey: sp("same-d")},
	}, Terms: &manualTerms{Reason: "联调", Gifts: []manualGift{{ProductID: 11, Quantity: 2, UnitID: &u7, BusinessType: &gift, Freight: &zero}}}}
	user := policyAdmin()
	snapshot, err := app.calculate(context.Background(), user, input, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	lines := Objects(snapshot["lines"])
	if len(lines) != 6 {
		t.Fatalf("gift line count %#v", lines)
	}
	check := func(index int, cents, freight int64, source string, unit int64) {
		t.Helper()
		line := lines[index]
		if Int(line["freight_cents"]) != freight || Str(line["freight_source"]) != source || Int(line["unit_id"]) != unit {
			t.Fatalf("line %d %#v", index, line)
		}
		_ = cents
	}
	check(0, 1000, 0, "manual", int64(6)) // 手填零覆盖单位 6 的规则
	check(1, 0, 60, "rule", int64(7))     // 自动搭赠按赠品实际单位 7 的规则 30 × 2
	check(2, 10000, 2700, "rule", int64(7))
	check(3, 1000, 40, "rule", int64(6))
	check(4, 0, 30, "rule", int64(7))
	check(5, 0, 0, "manual", int64(7)) // 手工赠送同单位也可用手填零
	if Int(snapshot["freight_cents"]) != 2830 {
		t.Fatalf("freight sum %#v", snapshot["freight_cents"])
	}
	if _, err := db.Exec("UPDATE customer_product_freight SET unit_cents=50 WHERE customer_id=100 AND product_id=10 AND unit_id=7"); err != nil {
		t.Fatal(err)
	}
	again, err := app.calculate(context.Background(), user, input, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if Int(Objects(again["lines"])[2]["freight_cents"]) != 150 || Int(Objects(snapshot["lines"])[2]["freight_cents"]) != 2700 {
		t.Fatal("snapshot changed", snapshot["lines"], again["lines"])
	}
	if Int(snapshot["total_cents"]) != 2*1000+3*10000+4*1000+0+0+0 {
		t.Fatalf("goods total %#v", snapshot["total_cents"])
	}
}

func TestFreightUpgradeArchivesLegacyAndLeavesManualUnadoptable(t *testing.T) {
	db := policyMigrations(t, "0024")
	_, err := db.Exec(`INSERT INTO customer_product_freight(customer_id,product_id,unit_cents) VALUES(100,10,125);
		INSERT INTO freight_manual_entries(order_id,order_number,customer_id,product_id,unit_cents,quantity,created_at,created_by) VALUES('old','SO-OLD',100,10,125,2,'2026-01-01T00:00:00+08:00','sales');
		INSERT INTO orders(id,number,customer_id,state,created_at,snapshot,total_cents,remark,request_body) VALUES('old','SO-OLD',100,'pending','2026-01-01T00:00:00+08:00','{}',100,'','{}');`)
	if err != nil {
		t.Fatal(err)
	}
	text, err := erp.Files.ReadFile("migrations/0025_freight_sales_units.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(text)); err != nil {
		t.Fatal(err)
	}
	var legacy, rules, audits, manual int
	if err = db.QueryRow("SELECT (SELECT count(*) FROM legacy_customer_product_freight WHERE unit_cents=125),(SELECT count(*) FROM customer_product_freight),(SELECT count(*) FROM customer_product_freight_audit WHERE unit_id IS NULL),(SELECT count(*) FROM freight_manual_entries WHERE unit_id IS NULL)").Scan(&legacy, &rules, &audits, &manual); err != nil || legacy != 1 || rules != 0 || audits != 1 || manual != 1 {
		t.Fatal(legacy, rules, audits, manual, err)
	}
	// conflict row must remain archive-only and never participate in per-unit pricing.
	var freight int
	if err = db.QueryRow("SELECT count(*) FROM freight_rates WHERE customer_id=100 AND product_id=10").Scan(&freight); err != nil || freight != 0 {
		t.Fatal(freight, err)
	}
	status, result := policyCall(t, policyRoutes(t, db, nil)["POST /api/admin/freight/manual/{id}/adopt"], "POST", "/api/admin/freight/manual/1/adopt", map[string]string{"id": "1"}, `{"expected_revision":null}`)
	if status != 400 || !strings.Contains(Str(result["error"]), "缺少销售单位") {
		t.Fatal(status, result)
	}
}

func TestFreightDirectImportRejectsUnitAndBaselineChangesAtomically(t *testing.T) {
	fixture := importNewFixture(t)
	input := Object{"content": "customer_code,customer_name,product_code,product_name,unit_name,unit_price\nA,,P,,件,12.50\nA,,P,,件,12.50\n", "overwrite": false}
	status, result := fixture.post("freight/import/preview", input)
	if status != 200 || Int(Obj(result["summary"])["error"]) != 1 || result["preview_token"] != nil {
		t.Fatal(status, result)
	}
	input["content"] = "customer_code,customer_name,product_code,product_name,unit_name,unit_price\nA,,P,,件,12.50\nA,,P,,包,1.25\n"
	status, result = fixture.post("freight/import/preview", input)
	if status != 200 || Int(Obj(result["summary"])["new"]) != 2 {
		t.Fatal(status, result)
	}
	token := result["preview_token"]
	input["preview_token"] = token
	// concurrent admin edit between preview and confirm must invalidate baseline and leave both rows untouched
	_, err := fixture.app.DB.Exec("INSERT INTO customer_product_freight(customer_id,product_id,unit_id,unit_cents) VALUES(1,9,1,500)")
	if err != nil {
		t.Fatal(err)
	}
	if status, result = fixture.post("freight/import/confirm", input); status != 409 {
		t.Fatal(status, result)
	}
	var count int
	if err = fixture.app.DB.QueryRow("SELECT count(*) FROM customer_product_freight").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	// edit again means old token remains invalid even if restored amount; fingerprint includes revision.
	_, _ = fixture.app.DB.Exec("UPDATE customer_product_freight SET unit_cents=0 WHERE customer_id=1 AND product_id=9 AND unit_id=1")
	if status, _ = fixture.post("freight/import/confirm", input); status != 409 {
		t.Fatal(status)
	}
}

func TestFreightUnitBundleRollbackConcurrencyAndExactReceipt(t *testing.T) {
	db := policyMigrations(t, "")
	routes := policyRoutes(t, db, freightCatalog())
	save := routes["PUT /api/admin/customer-policies/{customer_id}"]
	params := map[string]string{"customer_id": "100"}
	body := `{"product_id":10,"freights":[{"unit_id":6,"expected_revision":null,"expected_unit_cents":null,"unit_cents":125},{"unit_id":7,"expected_revision":null,"expected_unit_cents":null,"unit_cents":900}]}`
	if _, err := db.Exec(`CREATE TRIGGER reject_second_unit BEFORE INSERT ON customer_product_freight WHEN NEW.unit_id=7 BEGIN SELECT RAISE(ABORT,'second unit'); END`); err != nil {
		t.Fatal(err)
	}
	status, result := policyCall(t, save, "PUT", "/api/admin/customer-policies/100", params, body)
	if status != 500 || result["path"] != "freights.1" {
		t.Fatal(status, result)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM customer_product_freight").Scan(&count); err != nil || count != 0 {
		t.Fatal("partial bundle", count, err)
	}
	_, _ = db.Exec("DROP TRIGGER reject_second_unit")
	// 同一基线的两个并发保存只能有一个获得版本 1。
	codes := make(chan int, 2)
	send := func() {
		code, _ := policyCall(t, save, "PUT", "/api/admin/customer-policies/100", params, `{"product_id":10,"freights":[{"unit_id":6,"expected_revision":null,"expected_unit_cents":null,"unit_cents":125}]}`)
		codes <- code
	}
	for range 2 {
		go send()
	}
	a, b := <-codes, <-codes
	if !(a == 200 && b == 409 || a == 409 && b == 200) {
		t.Fatal("concurrent", a, b)
	}
	// 同价保存仍核对传入版本并回执当前版本，不产生无意义审计。
	status, result = policyCall(t, save, "PUT", "/api/admin/customer-policies/100", params, `{"product_id":10,"freights":[{"unit_id":6,"expected_revision":1,"expected_unit_cents":125,"unit_cents":125}]}`)
	if status != 200 || Int(Obj(Objects(result["freights"])[0])["revision"]) != 1 {
		t.Fatal(status, result)
	}
	if err := db.QueryRow("SELECT count(*) FROM customer_product_freight_audit WHERE customer_id=100 AND product_id=10 AND unit_id=6").Scan(&count); err != nil || count != 1 {
		t.Fatal("same price audit", count, err)
	}
	if status, _ = policyCall(t, save, "PUT", "/api/admin/customer-policies/100", params, `{"product_id":10,"freights":[{"unit_id":6,"expected_revision":null,"expected_unit_cents":null,"unit_cents":125}]}`); status != 409 {
		t.Fatal(status)
	}
	status, result = policyCall(t, save, "PUT", "/api/admin/customer-policies/100", params, `{"product_id":10,"freights":[{"unit_id":6,"expected_revision":1,"expected_unit_cents":125,"unit_cents":126}]}`)
	if status != 200 || Int(Obj(Objects(result["freights"])[0])["revision"]) != 2 {
		t.Fatal(status, result)
	}
	if status, _ = policyCall(t, save, "PUT", "/api/admin/customer-policies/100", params, `{"product_id":10,"freights":[{"unit_id":6,"expected_revision":1,"expected_unit_cents":125,"unit_cents":999}]}`); status != 409 {
		t.Fatal(status)
	}
}
