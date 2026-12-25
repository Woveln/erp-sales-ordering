package sales

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func freightCatalog() *policyCatalogStub {
	product := func(id int64, code string) Object {
		return Object{"id": id, "code": code, "name": code, "unit": "包", "unit_id": 6, "price_cents": 1000,
			"units": []Object{{"unit_id": 6, "name": "包", "price_cents": 1000}, {"unit_id": 7, "name": "件", "price_cents": 10000}}}
	}
	table := `<table><tr><th>单位分组</th><th>单位</th><th>换算比例</th><th>采购主单位</th><th>停用</th></tr><tr><td>数量组</td><td>包</td><td>1</td><td>否</td><td>否</td></tr><tr><td>数量组</td><td>件</td><td>20包</td><td>是</td><td>否</td></tr></table>`
	return &policyCatalogStub{
		customers: []Object{{"id": 100, "name": "客户", "category": "A"}},
		products:  []Object{product(10, "A"), product(11, "G")},
		business:  Object{"degraded": false, "options": []Object{{"value": "正常"}, {"value": "赠送"}}},
		raw:       map[int64]string{10: table, 11: table},
	}
}

func TestFreightSalesUnitPricingGiftManualZeroAndSnapshot(t *testing.T) {
	db := policyMigrations(t, "")
	catalog := freightCatalog()
	app := &App{DB: db, Catalog: catalog, Contract: coreContract{}}
	app.Policy = &policyService{app}
	_, err := db.Exec(`INSERT INTO customer_product_freight(customer_id,product_id,unit_cents) VALUES
		(100,10,900),(100,11,300);
		INSERT INTO gift_rules_v2(scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_at)
		VALUES('customer',100,10,0,'[{"buy_quantity":1,"gift_product_id":11,"gift_quantity":1,"label":"满赠","repeat":true}]',1,1,'manual','2026-01-01T00:00:00+08:00')`)
	if err != nil {
		t.Fatal(err)
	}
	u6, u7 := int64(6), int64(7)
	normal, gift := "正常", "赠送"
	sp := func(s string) *string { return &s }
	zeroTax := uint8(0)
	zero := int64(0)
	input := orderInput{RequestID: UUID(), CustomerID: 100, Header: orderHeader{InvoiceType: sp("不开票"), InvoiceTaxRate: &zeroTax}, Items: []orderItem{
		{ProductID: 10, UnitID: &u6, Quantity: 10, BusinessType: &normal, Freight: int64(45), RowKey: sp("same-a")},
		{ProductID: 10, UnitID: &u7, Quantity: 3, BusinessType: &normal, RowKey: sp("same-b")},
		{ProductID: 11, UnitID: &u6, Quantity: 10, BusinessType: &normal, RowKey: sp("same-c")},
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
	check(0, 1000, 450, "manual", int64(6))
	check(1, 0, 2700, "inherited", int64(7))
	check(2, 10000, 2700, "rule", int64(7))
	check(3, 1000, 150, "rule", int64(6))
	check(4, 0, 300, "rule", int64(7))
	check(5, 0, 0, "manual", int64(7))
	if Int(snapshot["freight_cents"]) != 6300 {
		t.Fatalf("freight sum %#v", snapshot["freight_cents"])
	}
	if _, err := db.Exec("UPDATE customer_product_freight SET unit_cents=50 WHERE customer_id=100 AND product_id=10"); err != nil {
		t.Fatal(err)
	}
	if Int(Objects(snapshot["lines"])[1]["freight_cents"]) != 2700 {
		t.Fatal("saved order freight snapshot changed", snapshot["lines"])
	}
	if Int(snapshot["total_cents"]) != 10*1000+3*10000+10*1000+0+0+0 {
		t.Fatalf("goods total %#v", snapshot["total_cents"])
	}
	conflictingRates, err := app.calculate(context.Background(), user, orderInput{RequestID: UUID(), CustomerID: 100, Header: input.Header, Items: []orderItem{
		{ProductID: 10, UnitID: &u6, Quantity: 10, BusinessType: &normal, Freight: int64(45), RowKey: sp("conflict-a")},
		{ProductID: 10, UnitID: &u6, Quantity: 10, BusinessType: &normal, Freight: int64(46), RowKey: sp("conflict-b")},
	}}, false, nil)
	if err == nil || !strings.Contains(err.Error(), "多条正常销售行运费不同") {
		t.Fatalf("different normal-line rates must block trial: %#v %v", conflictingRates, err)
	}
	consistent, err := app.calculate(context.Background(), user, orderInput{RequestID: UUID(), CustomerID: 100, Header: input.Header, Items: []orderItem{
		{ProductID: 10, UnitID: &u6, Quantity: 10, BusinessType: &normal, Freight: int64(45), RowKey: sp("consistent-a")},
		{ProductID: 10, UnitID: &u7, Quantity: 3, BusinessType: &normal, Freight: int64(900), RowKey: sp("consistent-b")},
	}}, false, nil)
	if err != nil || len(Objects(consistent["lines"])) != 3 || Str(Objects(consistent["lines"])[1]["freight_source"]) != "inherited" {
		t.Fatalf("equal effective main-unit rates should price the automatic gift: %#v %v", consistent, err)
	}
}

func TestNormalManualFreightBecomesDefaultAndDrivesAutomaticGift(t *testing.T) {
	db := policyMigrations(t, "")
	catalog := freightCatalog()
	app := &App{DB: db, Catalog: catalog, Contract: coreContract{}}
	app.Policy = &policyService{app}
	if _, err := db.Exec(`INSERT INTO customer_product_freight(customer_id,product_id,unit_cents) VALUES(100,10,900),(100,11,300);
INSERT INTO gift_rules_v2(scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_at)
VALUES('customer',100,10,0,'[{"buy_quantity":1,"gift_product_id":11,"gift_quantity":1,"label":"满赠","repeat":true}]',1,1,'manual','2026-01-01T00:00:00+08:00')`); err != nil {
		t.Fatal(err)
	}
	u6 := int64(6)
	normal := "正常"
	sp := func(value string) *string { return &value }
	zeroTax := uint8(0)
	input := orderInput{RequestID: UUID(), CustomerID: 100, Header: orderHeader{InvoiceType: sp("不开票"), InvoiceTaxRate: &zeroTax}, Items: []orderItem{{ProductID: 10, UnitID: &u6, Quantity: 20, BusinessType: &normal, Freight: int64(50), RowKey: sp("sales")}}}
	quoted, err := app.calculate(context.Background(), policyAdmin(), input, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	input.Expected = viewerSnapshot(quoted, policyAdmin())
	if _, err = app.createOrder(context.Background(), policyAdmin(), input, false); err != nil {
		t.Fatal(err)
	}
	var stored int64
	if err = db.QueryRow(`SELECT unit_cents FROM customer_product_freight WHERE customer_id=100 AND product_id=10`).Scan(&stored); err != nil || stored != 1000 {
		t.Fatalf("主单位运费未更新：%d %v", stored, err)
	}
	var auditActor string
	if err = db.QueryRow(`SELECT actor FROM customer_product_freight_audit WHERE customer_id=100 AND product_id=10 ORDER BY id DESC LIMIT 1`).Scan(&auditActor); err != nil || auditActor != "admin" {
		t.Fatalf("主单位运费更新未记录操作人：%q %v", auditActor, err)
	}
	input.RequestID = UUID()
	input.Expected = nil
	input.Items[0].Freight = nil
	nextDefault, err := app.calculate(context.Background(), policyAdmin(), input, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defaultLines := Objects(nextDefault["lines"])
	if len(defaultLines) != 2 || Int(defaultLines[0]["freight_cents"]) != 1000 || Int(defaultLines[1]["freight_cents"]) != 1000 {
		t.Fatalf("后续订单未应用销售商品默认运费：%#v", defaultLines)
	}
	input.RequestID = UUID()
	input.Items[0].Freight = int64(0)
	zeroQuote, err := app.calculate(context.Background(), policyAdmin(), input, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	input.Expected = viewerSnapshot(zeroQuote, policyAdmin())
	if _, err = app.createOrder(context.Background(), policyAdmin(), input, false); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow(`SELECT unit_cents FROM customer_product_freight WHERE customer_id=100 AND product_id=10`).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("明确填写的零运费未保存：%d %v", stored, err)
	}
	input.RequestID = UUID()
	input.Expected = nil
	input.Items[0].Freight = nil
	next, err := app.calculate(context.Background(), policyAdmin(), input, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	lines := Objects(next["lines"])
	if len(lines) != 2 || Int(lines[0]["freight_cents"]) != 0 || Int(lines[1]["freight_cents"]) != 0 || lines[1]["freight_source"] != "inherited" {
		t.Fatalf("明确保存的零运费默认值未作用于自动搭赠：%#v", lines)
	}
}

func TestAutomaticGiftInheritsZeroWhenSourceProductHasNoFreightRule(t *testing.T) {
	db := policyMigrations(t, "")
	app := &App{DB: db, Catalog: freightCatalog(), Contract: coreContract{}}
	app.Policy = &policyService{app}
	if _, err := db.Exec(`INSERT INTO customer_product_freight(customer_id,product_id,unit_cents) VALUES(100,11,300);
INSERT INTO gift_rules_v2(scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_at)
VALUES('customer',100,10,0,'[{"buy_quantity":1,"gift_product_id":11,"gift_quantity":1,"label":"满赠","repeat":true}]',1,1,'manual','2026-01-01T00:00:00+08:00')`); err != nil {
		t.Fatal(err)
	}
	u6 := int64(6)
	normal := "正常"
	rowKey := "source"
	input := orderInput{RequestID: UUID(), CustomerID: 100, Header: orderHeader{}, Items: []orderItem{{ProductID: 10, UnitID: &u6, Quantity: 20, BusinessType: &normal, RowKey: &rowKey}}}
	snapshot, err := app.calculate(context.Background(), policyAdmin(), input, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	lines := Objects(snapshot["lines"])
	if len(lines) != 2 || Int(lines[0]["freight_cents"]) != 0 || Str(lines[1]["freight_source"]) != "inherited" || Int(lines[1]["freight_unit_cents"]) != 0 || Int(lines[1]["freight_cents"]) != 0 {
		t.Fatalf("automatic gift must inherit the source product's zero freight instead of using its own rule: %#v", lines)
	}
}

func TestFreightUpgradeArchivesLegacyAndLeavesManualUnadoptable(t *testing.T) {
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "upgrade.sqlite")+"?_foreign_keys=on&_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	if err = migrate(db, 24); err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO customer_product_freight(customer_id,product_id,unit_cents) VALUES(100,10,125);
		INSERT INTO freight_manual_entries(order_id,order_number,customer_id,product_id,unit_cents,quantity,created_at,created_by) VALUES('old','SO-OLD',100,10,125,2,'2026-01-01T00:00:00+08:00','sales');
		INSERT INTO orders(id,number,customer_id,state,created_at,snapshot,total_cents,remark,request_body) VALUES('old','SO-OLD',100,'pending','2026-01-01T00:00:00+08:00','{}',100,'','{}');`)
	if err != nil {
		t.Fatal(err)
	}
	if err = migrate(db, 25); err != nil {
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
	if err = migrate(db, 28); err != nil {
		t.Fatal(err)
	}
	routes := policyRoutes(t, db, freightCatalog())
	status, list := policyCall(t, routes["GET /api/admin/freight/manual"], "GET", "/api/admin/freight/manual", nil, "")
	if status != 200 || len(Objects(list["entries"])) != 1 || Objects(list["entries"])[0]["adoption_unit_cents"] != nil {
		t.Fatal(status, list)
	}
	status, result := policyCall(t, routes["POST /api/admin/freight/manual/{id}/adopt"], "POST", "/api/admin/freight/manual/1/adopt", map[string]string{"id": "1"}, `{"expected_revision":null}`)
	if status != 400 || !strings.Contains(Str(result["error"]), "请求体格式不正确") {
		t.Fatal(status, result)
	}
	status, result = policyCall(t, routes["POST /api/admin/freight/manual/{id}/adopt"], "POST", "/api/admin/freight/manual/1/adopt", map[string]string{"id": "1"}, `{"expected_revision":null,"unit_cents":250}`)
	if status != 200 || Int(result["unit_cents"]) != 250 {
		t.Fatal(status, result)
	}
}

func TestFreightDirectImportRejectsUnitAndBaselineChangesAtomically(t *testing.T) {
	fixture := importNewFixture(t)
	old := Object{"content": "customer_code,customer_name,product_code,product_name,unit_name,unit_price\nA,,P,,件,12.50\n", "overwrite": false}
	if status, _ := fixture.post("freight/import/preview", old); status != 400 {
		t.Fatal("legacy 6-column freight CSV must be rejected", status)
	}
	input := Object{"content": "customer_code,customer_name,product_code,product_name,unit_price\nA,,P,,12.50\nA,,P,,12.50\n", "overwrite": false}
	status, result := fixture.post("freight/import/preview", input)
	if status != 200 || Int(Obj(result["summary"])["error"]) != 1 || result["preview_token"] != nil {
		t.Fatal(status, result)
	}
	input["content"] = "customer_code,customer_name,product_code,product_name,unit_price\nA,,P,,12.50\nB,,P,,1.25\n"
	status, result = fixture.post("freight/import/preview", input)
	if status != 200 || Int(Obj(result["summary"])["new"]) != 2 {
		t.Fatal(status, result)
	}
	token := result["preview_token"]
	input["preview_token"] = token
	// concurrent admin edit between preview and confirm must invalidate baseline and leave both rows untouched
	_, err := fixture.app.DB.Exec("INSERT INTO customer_product_freight(customer_id,product_id,unit_cents) VALUES(1,9,500)")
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
	_, _ = fixture.app.DB.Exec("UPDATE customer_product_freight SET unit_cents=0 WHERE customer_id=1 AND product_id=9")
	if status, _ = fixture.post("freight/import/confirm", input); status != 409 {
		t.Fatal(status)
	}
}

func TestFreightUnitBundleRollbackConcurrencyAndExactReceipt(t *testing.T) {
	db := policyMigrations(t, "")
	routes := policyRoutes(t, db, freightCatalog())
	save := routes["PUT /api/admin/customer-policies/{customer_id}"]
	params := map[string]string{"customer_id": "100"}
	if status, _ := policyCall(t, save, "PUT", "/api/admin/customer-policies/100", params, `{"product_id":10,"freights":[{"expected_revision":null,"expected_unit_cents":null,"unit_cents":125},{"expected_revision":null,"expected_unit_cents":null,"unit_cents":900}]}`); status != 400 {
		t.Fatal("multiple freights per customer-product must fail", status)
	}
	if status, _ := policyCall(t, save, "PUT", "/api/admin/customer-policies/100", params, `{"product_id":10,"freights":[{"unit_id":6,"expected_revision":null,"expected_unit_cents":null,"unit_cents":125}]}`); status != 400 {
		t.Fatal("legacy unit_id must fail", status)
	}
	body := `{"product_id":10,"rebates":[{"type_id":1,"op":"save","expected":null,"value":{"rate_bps":200,"enabled":true}}],"freights":[{"expected_revision":null,"expected_unit_cents":null,"unit_cents":125}]}`
	if _, err := db.Exec(`CREATE TRIGGER reject_freight BEFORE INSERT ON customer_product_freight BEGIN SELECT RAISE(ABORT,'freight fail'); END`); err != nil {
		t.Fatal(err)
	}
	status, result := policyCall(t, save, "PUT", "/api/admin/customer-policies/100", params, body)
	if status != 500 || result["path"] != "freights.0" {
		t.Fatal(status, result)
	}
	var count int
	if err := db.QueryRow("SELECT (SELECT count(*) FROM customer_product_freight)+(SELECT count(*) FROM rebate_rules)").Scan(&count); err != nil || count != 0 {
		t.Fatal("partial bundle", count, err)
	}
	_, _ = db.Exec("DROP TRIGGER reject_freight")
	// 同一基线的两个并发保存只能有一个获得版本 1。
	codes := make(chan int, 2)
	send := func() {
		code, _ := policyCall(t, save, "PUT", "/api/admin/customer-policies/100", params, `{"product_id":10,"freights":[{"expected_revision":null,"expected_unit_cents":null,"unit_cents":125}]}`)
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
	status, result = policyCall(t, save, "PUT", "/api/admin/customer-policies/100", params, `{"product_id":10,"freights":[{"expected_revision":1,"expected_unit_cents":125,"unit_cents":125}]}`)
	if status != 200 || Int(Obj(Objects(result["freights"])[0])["revision"]) != 1 {
		t.Fatal(status, result)
	}
	if err := db.QueryRow("SELECT count(*) FROM customer_product_freight_audit WHERE customer_id=100 AND product_id=10 AND unit_id IS NULL").Scan(&count); err != nil || count != 1 {
		t.Fatal("same price audit", count, err)
	}
	if status, _ = policyCall(t, save, "PUT", "/api/admin/customer-policies/100", params, `{"product_id":10,"freights":[{"expected_revision":null,"expected_unit_cents":null,"unit_cents":125}]}`); status != 409 {
		t.Fatal(status)
	}
	status, result = policyCall(t, save, "PUT", "/api/admin/customer-policies/100", params, `{"product_id":10,"freights":[{"expected_revision":1,"expected_unit_cents":125,"unit_cents":126}]}`)
	if status != 200 || Int(Obj(Objects(result["freights"])[0])["revision"]) != 2 {
		t.Fatal(status, result)
	}
	if status, _ = policyCall(t, save, "PUT", "/api/admin/customer-policies/100", params, `{"product_id":10,"freights":[{"expected_revision":1,"expected_unit_cents":125,"unit_cents":999}]}`); status != 409 {
		t.Fatal(status)
	}
}
