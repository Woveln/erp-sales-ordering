package sales

import (
	"bytes"
	"context"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

type mainUnitCatalog struct {
	CatalogService
	mu       sync.RWMutex
	products map[int64]Object
	rawPages map[int64]string
	business Object
}

func (catalog *mainUnitCatalog) Customer(_ context.Context, id int64, _ bool) (Object, error) {
	return Object{"id": id, "code": "KH001", "name": "测试客户", "category": "A类", "address": "测试地址"}, nil
}

func (catalog *mainUnitCatalog) Products(_ context.Context, _ int64, ids []int64, _ bool) ([]Object, error) {
	catalog.mu.RLock()
	defer catalog.mu.RUnlock()
	result := []Object{}
	for _, id := range ids {
		if product := catalog.products[id]; product != nil {
			result = append(result, product)
		}
	}
	return result, nil
}

func (catalog *mainUnitCatalog) Bridge(_ context.Context, _, path, _ string, _ Object) (Object, error) {
	catalog.mu.RLock()
	defer catalog.mu.RUnlock()
	const prefix = "/v1/raw?path=%2FSYSA%2Fproduct%2Fcontent.asp%3Ford%3D"
	if strings.HasPrefix(path, prefix) {
		id, err := strconv.ParseInt(strings.TrimPrefix(path, prefix), 10, 64)
		if err == nil {
			return Object{"raw": catalog.rawPages[id]}, nil
		}
	}
	return Object{}, nil
}

func (catalog *mainUnitCatalog) BusinessTypes(_ context.Context, _ bool) Object {
	if catalog.business != nil {
		return catalog.business
	}
	return Object{"options": []Object{{"value": "正常"}, {"value": "赠送"}, {"value": "促销"}, {"value": "样品"}}}
}

func (catalog *mainUnitCatalog) Logistics(_ context.Context, _ bool) Object {
	return Object{"options": []Object{}}
}

func (catalog *mainUnitCatalog) UnitScheme(_ context.Context, _, _, _ int64) (Object, error) {
	return nil, nil
}

func (catalog *mainUnitCatalog) ImportDirectory(_ context.Context, _ bool) ([]Object, []Object, string, error) {
	catalog.mu.RLock()
	defer catalog.mu.RUnlock()
	customers := []Object{{"id": int64(100), "code": "KH001", "name": "测试客户"}}
	products := []Object{}
	for _, product := range catalog.products {
		products = append(products, product)
	}
	return customers, products, "demo", nil
}

func (catalog *mainUnitCatalog) LockSource(_ string) (func(), error) {
	return func() {}, nil
}

func mainUnitHTML(rows ...[5]string) string {
	var builder strings.Builder
	builder.WriteString(`<table><tr><th>单位分组</th><th>单位</th><th>换算比例</th><th>采购主单位</th><th>停用</th></tr>`)
	for _, row := range rows {
		builder.WriteString(`<tr><td>` + row[0] + `</td><td>` + row[1] + `</td><td>` + row[2] + `</td><td>` + row[3] + `</td><td>` + row[4] + `</td></tr>`)
	}
	builder.WriteString(`</table>`)
	return builder.String()
}

func newMainUnitApp(test *testing.T) (*App, *mainUnitCatalog) {
	test.Helper()
	db, err := OpenDB(filepath.Join(test.TempDir(), "policy_main.sqlite"))
	if err != nil {
		test.Fatal(err)
	}
	test.Cleanup(func() { db.Close() })
	catalog := &mainUnitCatalog{
		products: map[int64]Object{
			10: {
				"id": int64(10), "code": "P010", "name": "主品A", "unit": "包", "unit_id": int64(1), "price_cents": int64(1000),
				"units": []Object{
					{"unit_id": int64(1), "name": "包", "price_cents": int64(1000)},
					{"unit_id": int64(2), "name": "件", "price_cents": int64(19000)},
				},
			},
			20: {
				"id": int64(20), "code": "P020", "name": "赠品B", "unit": "袋", "unit_id": int64(3), "price_cents": int64(500),
				"units": []Object{
					{"unit_id": int64(3), "name": "袋", "price_cents": int64(500)},
					{"unit_id": int64(4), "name": "箱", "price_cents": int64(5000)},
				},
			},
			30: {
				"id": int64(30), "code": "P030", "name": "三分品C", "unit": "小包", "unit_id": int64(5), "price_cents": int64(100),
				"units": []Object{
					{"unit_id": int64(5), "name": "小包", "price_cents": int64(100)},
					{"unit_id": int64(6), "name": "大件", "price_cents": int64(300)},
				},
			},
		},
		rawPages: map[int64]string{
			10: mainUnitHTML([5]string{"数量组", "包", "1", "否", "否"}, [5]string{"数量组", "件", "20包", "是", "否"}),
			20: mainUnitHTML([5]string{"数量组", "袋", "1", "否", "否"}, [5]string{"数量组", "箱", "10袋", "是", "否"}),
			30: mainUnitHTML([5]string{"数量组", "小包", "1", "否", "否"}, [5]string{"数量组", "大件", "3小包", "是", "否"}),
		},
	}
	app := &App{
		Mode:     "demo",
		DB:       db,
		Prefix:   "SO-",
		Catalog:  catalog,
		Contract: coreContract{},
		Auth:     Auth{sessions: map[string]session{}},
	}
	app.Policy = &policyService{app}
	return app, catalog
}

func mainUnitHeader() orderHeader {
	invoice := "不开票"
	rate := uint8(0)
	return orderHeader{InvoiceType: &invoice, InvoiceTaxRate: &rate}
}

func mainUnitPtr[Value any](value Value) *Value { return &value }

func TestPolicyMainUnitExactRationalAndPooling(test *testing.T) {
	app, _ := newMainUnitApp(test)
	ctx := test.Context()
	staff := Identity{Username: "admin", Admin: true}

	if _, err := app.DB.ExecContext(ctx, `INSERT INTO rebate_types(id,name) VALUES(2,'特别返利')`); err != nil {
		test.Fatal(err)
	}
	if _, err := app.DB.ExecContext(ctx, `INSERT INTO rebate_rules(scope,category,customer_id,product_id,type_id,rate_bps,per_unit_cents,enabled,updated_at) VALUES
		('customer_product',NULL,100,10,1,0,301,1,'2026-01-01T00:00:00+08:00'),
		('customer_product',NULL,100,30,1,0,300,1,'2026-01-01T00:00:00+08:00'),
		('customer_product',NULL,100,30,2,500,NULL,1,'2026-01-01T00:00:00+08:00'),
		('category','A类',NULL,NULL,1,900,NULL,1,'2026-01-01T00:00:00+08:00'),
		('customer_product',NULL,100,20,1,0,0,1,'2026-01-01T00:00:00+08:00')`); err != nil {
		test.Fatal(err)
	}
	if _, err := app.DB.ExecContext(ctx, `INSERT INTO gift_rules_v2(scope,customer_id,product_id,no_auto_gift,enabled,tiers_json,updated_at) VALUES
		('customer',100,10,0,1,'[{"buy_quantity":1,"gift_product_id":20,"gift_quantity":2,"label":"满1件送2箱拆分","repeat":true,"max_uses":2,"split":[{"quantity":1,"business_type":"赠送"},{"quantity":1,"business_type":"促销"}]}]','2026-01-01T00:00:00+08:00'),
		('all',NULL,30,0,1,'[{"buy_quantity":1,"gift_product_id":20,"gift_quantity":1,"label":"三分品满1大件送1箱","repeat":false,"max_uses":null}]','2026-01-01T00:00:00+08:00')`); err != nil {
		test.Fatal(err)
	}
	if _, err := app.DB.ExecContext(ctx, `INSERT INTO customer_product_freight(customer_id,product_id,unit_cents) VALUES
		(100,10,101),
		(100,20,250)`); err != nil {
		test.Fatal(err)
	}

	input := orderInput{
		RequestID:  UUID(),
		CustomerID: 100,
		Header:     mainUnitHeader(),
		Items: []orderItem{
			{ProductID: 10, Quantity: 10, UnitID: mainUnitPtr(int64(1)), RowKey: mainUnitPtr("a1")},
			{ProductID: 10, Quantity: 10, UnitID: mainUnitPtr(int64(1)), RowKey: mainUnitPtr("a2")},
			{ProductID: 10, Quantity: 1, UnitID: mainUnitPtr(int64(2)), RowKey: mainUnitPtr("a3")},
			{ProductID: 30, Quantity: 1, UnitID: mainUnitPtr(int64(5)), RowKey: mainUnitPtr("c1"), Freight: int64(0)},
			{ProductID: 30, Quantity: 1, UnitID: mainUnitPtr(int64(5)), RowKey: mainUnitPtr("c2")},
			{ProductID: 30, Quantity: 1, UnitID: mainUnitPtr(int64(5)), RowKey: mainUnitPtr("c3")},
			{ProductID: 20, Quantity: 2, UnitID: mainUnitPtr(int64(3)), RowKey: mainUnitPtr("b1")},
		},
	}
	if err := input.prepare(); err != nil {
		test.Fatal(err)
	}
	snapshot, err := app.calculate(ctx, staff, input, false, nil)
	if err != nil {
		test.Fatal(err)
	}
	lines := Objects(snapshot["lines"])
	if len(lines) != 10 {
		test.Fatalf("expected 7 normal + 2 split gifts for P10 + 1 gift for P30 = 10 lines, got %d", len(lines))
	}

	byKey := map[string]Object{}
	for _, line := range lines {
		byKey[Str(line["row_key"])] = line
	}
	if Int(byKey["a1"]["price_cents"]) != 1000 || Int(byKey["a3"]["price_cents"]) != 19000 {
		test.Fatalf("pricing must remain by sales unit: a1=%v a3=%v", byKey["a1"]["price_cents"], byKey["a3"]["price_cents"])
	}
	if Int(byKey["a1"]["freight_cents"]) != 51 || Int(byKey["a2"]["freight_cents"]) != 50 || byKey["a1"]["freight_source"] != "rule" || byKey["a1"]["freight_unit_cents"] != nil {
		test.Fatalf("auto freight pooling + largest remainder mismatch: a1=%#v a2=%#v", byKey["a1"], byKey["a2"])
	}
	if Int(byKey["c1"]["freight_cents"]) != 0 || byKey["c1"]["freight_source"] != "manual" || Int(byKey["c1"]["freight_unit_cents"]) != 0 {
		test.Fatalf("manual 0 freight must be valid and excluded from auto pooling: %#v", byKey["c1"])
	}
	if Int(byKey["b1"]["rebate_cents"]) != 0 {
		test.Fatalf("explicit 0 rebate must block category fallback: %#v", byKey["b1"])
	}
	rebateNormal := Int(byKey["a1"]["rebate_cents"]) + Int(byKey["a2"]["rebate_cents"]) + Int(byKey["a3"]["rebate_cents"]) + Int(byKey["c1"]["rebate_cents"]) + Int(byKey["c2"]["rebate_cents"]) + Int(byKey["c3"]["rebate_cents"])
	if rebateNormal != 602+300 || Int(byKey["a1"]["rebate_cents"]) != 151 || Int(byKey["a2"]["rebate_cents"]) != 150 || Int(byKey["a3"]["rebate_cents"]) != 301 {
		test.Fatalf("expected type1 line rebate 902 with largest-remainder split (151/150/301), got total=%d a1=%v a2=%v a3=%v", rebateNormal, byKey["a1"]["rebate_cents"], byKey["a2"]["rebate_cents"], byKey["a3"]["rebate_cents"])
	}
	byType := Obj(snapshot["rebate_by_type"])
	if Int(snapshot["rebate_cents"]) != 917 || Int(byType["1"]) != 902 || Int(byType["2"]) != 15 {
		test.Fatalf("expected snapshot rebate_cents 917 (type1=902, type2=15), got total=%v by_type=%#v", snapshot["rebate_cents"], byType)
	}
	if Int(byKey["c1"]["rebate_cents"]) != 100 || Int(byKey["c2"]["rebate_cents"]) != 100 || Int(byKey["c3"]["rebate_cents"]) != 100 {
		test.Fatalf("1/3 exact rational must avoid 0.33 rounding: c1=%v c2=%v c3=%v", byKey["c1"]["rebate_cents"], byKey["c2"]["rebate_cents"], byKey["c3"]["rebate_cents"])
	}

	giftLines := []Object{}
	for _, line := range lines {
		if line["line_origin"] == "rule_gift" {
			giftLines = append(giftLines, line)
		}
	}
	if len(giftLines) != 3 {
		test.Fatalf("expected 3 rule gift lines without recursion, got %d", len(giftLines))
	}
	for _, giftLine := range giftLines {
		if Int(giftLine["unit_id"]) != 4 || Str(giftLine["unit"]) != "箱" {
			test.Fatalf("gift must be issued in gift main unit (箱, id=4): %#v", giftLine)
		}
	}
	if Int(giftLines[0]["quantity"]) != 2 || giftLines[0]["business_type"] != "赠送" || Int(giftLines[1]["quantity"]) != 2 || giftLines[1]["business_type"] != "促销" {
		test.Fatalf("split gift repeat max_uses=2 mismatch: %#v %#v", giftLines[0], giftLines[1])
	}
	if Int(giftLines[2]["quantity"]) != 1 || Int(giftLines[2]["source_product_id"]) != 30 {
		test.Fatalf("exact 3*(1/3)=1 threshold gift mismatch: %#v", giftLines[2])
	}
	if Int(snapshot["freight_cents"]) != 656 {
		test.Fatalf("expected total freight 656 (P10 normal 101 + two split gifts 404 + P30 normal 101 + P30 gift 0 + P20 normal 50), got %v", snapshot["freight_cents"])
	}
}

func TestPolicyMainUnitNoAutoGiftBlocksAll(test *testing.T) {
	app, _ := newMainUnitApp(test)
	ctx := test.Context()
	staff := Identity{Username: "admin", Admin: true}

	if _, err := app.DB.ExecContext(ctx, `INSERT INTO gift_rules_v2(scope,customer_id,product_id,no_auto_gift,enabled,tiers_json,updated_at) VALUES
		('all',NULL,10,0,1,'[{"buy_quantity":1,"gift_product_id":20,"gift_quantity":1,"label":"通用搭赠","repeat":false,"max_uses":null}]','2026-01-01T00:00:00+08:00'),
		('customer',100,10,1,1,'[]','2026-01-01T00:00:00+08:00')`); err != nil {
		test.Fatal(err)
	}
	input := orderInput{
		RequestID:  UUID(),
		CustomerID: 100,
		Header:     mainUnitHeader(),
		Items:      []orderItem{{ProductID: 10, Quantity: 20, UnitID: mainUnitPtr(int64(1)), RowKey: mainUnitPtr("r1")}},
	}
	if err := input.prepare(); err != nil {
		test.Fatal(err)
	}
	snapshot, err := app.calculate(ctx, staff, input, false, nil)
	if err != nil {
		test.Fatal(err)
	}
	if len(Objects(snapshot["lines"])) != 1 {
		test.Fatalf("no_auto_gift must block all gift rule, got %d lines", len(Objects(snapshot["lines"])))
	}
}

func TestPolicyMainUnitCrossWarehouseGiftAttributionAndDrafts(test *testing.T) {
	app, _ := newMainUnitApp(test)
	ctx := test.Context()
	staff := Identity{Username: "sales1", Admin: false}

	if _, err := app.DB.ExecContext(ctx, `INSERT INTO gift_rules_v2(scope,customer_id,product_id,no_auto_gift,enabled,tiers_json,updated_at) VALUES
		('customer',100,10,0,1,'[{"buy_quantity":1,"gift_product_id":20,"gift_quantity":2,"label":"跨仓拆分","repeat":false,"max_uses":null,"split":[{"quantity":1,"business_type":"赠送"},{"quantity":1,"business_type":"促销"}]}]','2026-01-01T00:00:00+08:00')`); err != nil {
		test.Fatal(err)
	}

	baseItems := []orderItem{
		{ProductID: 10, Quantity: 10, UnitID: mainUnitPtr(int64(1)), RowKey: mainUnitPtr("row-a"), Warehouse: "A仓", Storage: "A1", Outbound: "自提"},
		{ProductID: 10, Quantity: 10, UnitID: mainUnitPtr(int64(1)), RowKey: mainUnitPtr("row-b"), Warehouse: "B仓", Storage: "A1", Outbound: "自提"},
	}
	quoteInput := orderInput{
		RequestID:  UUID(),
		CustomerID: 100,
		Header:     mainUnitHeader(),
		Items:      baseItems,
	}
	if err := quoteInput.prepare(); err != nil {
		test.Fatal(err)
	}
	quoted, err := app.calculate(ctx, staff, quoteInput, false, nil)
	if err != nil {
		test.Fatal(err)
	}
	lines := Objects(quoted["lines"])
	if len(lines) != 4 {
		test.Fatalf("expected 4 lines (2 normal + 2 split gifts), got %d", len(lines))
	}
	extractGifts := func(snapshot Object) []Object {
		found := []Object{}
		for _, line := range Objects(snapshot["lines"]) {
			if line["line_origin"] == "rule_gift" {
				found = append(found, line)
			}
		}
		return found
	}
	gifts := extractGifts(quoted)
	if len(gifts) != 2 {
		test.Fatalf("expected 2 gift lines, got %d", len(gifts))
	}
	giftKey0, giftKey1 := Str(gifts[0]["row_key"]), Str(gifts[1]["row_key"])
	if giftKey0 == "" || giftKey1 == "" || giftKey0 == giftKey1 {
		test.Fatalf("gift row_keys must be distinct and non-empty: %q %q", giftKey0, giftKey1)
	}
	for _, giftLine := range gifts {
		if giftLine["requires_gift_assignment"] != true {
			test.Fatalf("cross-warehouse gift must require assignment: %#v", giftLine)
		}
		if Str(giftLine["warehouse"]) != "" || Str(giftLine["storage_location"]) != "" || Str(giftLine["outbound_method"]) != "" {
			test.Fatalf("conflicting gift must clear auto warehouse fields: %#v", giftLine)
		}
		sources, _ := giftLine["source_row_keys"].([]string)
		if len(sources) != 2 || sources[0] != "row-a" || sources[1] != "row-b" {
			test.Fatalf("unexpected source_row_keys: %#v", giftLine["source_row_keys"])
		}
	}

	submitBlocked := quoteInput
	submitBlocked.Expected = viewerSnapshot(quoted, staff)
	if _, err := app.createOrder(ctx, staff, submitBlocked, false); err == nil {
		test.Fatal("submit must be blocked when requires_gift_assignment is true")
	}

	blankDetailInput := quoteInput
	blankDetailInput.Terms = &manualTerms{
		Reason: "",
		Prices: []manualPrice{},
		Gifts:  []manualGift{},
		GiftDetails: []manualGiftDetail{
			{RowKey: giftKey0, Warehouse: "   ", Storage: "", Outbound: ""},
			{RowKey: giftKey1, Warehouse: "A仓", Storage: "", Outbound: ""},
		},
	}
	blankQuoted, err := app.calculate(ctx, staff, blankDetailInput, false, nil)
	if err != nil {
		test.Fatal(err)
	}
	blankGifts := extractGifts(blankQuoted)
	if blankGifts[0]["requires_gift_assignment"] != true || blankGifts[1]["requires_gift_assignment"] != false {
		test.Fatalf("whitespace-only gift_detail must not clear assignment: %#v %#v", blankGifts[0], blankGifts[1])
	}

	draftID := UUID()
	draftPayload := Object{
		"draft": Object{
			"customer_id":   int64(100),
			"customer_name": "测试客户",
			"address":       "",
			"remark":        "",
			"header":        mainUnitHeader(),
			"items":         baseItems,
			"manual_terms": Object{
				"reason": "",
				"prices": []Object{},
				"gifts":  []Object{},
				"gift_details": []Object{
					{"row_key": giftKey0, "warehouse": "A仓", "storage_location": "", "outbound_method": ""},
					{"row_key": giftKey1, "warehouse": "", "storage_location": "B2", "outbound_method": ""},
				},
			},
		},
	}
	putReq := httptest.NewRequest(http.MethodPut, "/api/order-drafts/"+draftID, bytes.NewBufferString(jsonText(draftPayload)))
	putReq.Header.Set("Content-Type", "application/json")
	putReq.SetPathValue("id", draftID)
	putRec := httptest.NewRecorder()
	if err := app.drafts(putRec, putReq, staff); err != nil {
		test.Fatal(err)
	}
	if putRec.Code != 200 {
		test.Fatalf("draft save failed: %d %s", putRec.Code, putRec.Body.String())
	}

	getReq := httptest.NewRequest(http.MethodGet, "/api/order-drafts/"+draftID, nil)
	getReq.SetPathValue("id", draftID)
	getRec := httptest.NewRecorder()
	if err := app.drafts(getRec, getReq, staff); err != nil {
		test.Fatal(err)
	}
	var savedDraft Object
	if err := Decode(getRec.Body.Bytes(), &savedDraft); err != nil {
		test.Fatal(err)
	}
	restoredTerms := Obj(Obj(savedDraft["draft"])["manual_terms"])
	restoredDetails := Objects(restoredTerms["gift_details"])
	if len(restoredDetails) != 2 || Str(restoredDetails[0]["warehouse"]) != "A仓" || Str(restoredDetails[1]["storage_location"]) != "B2" {
		test.Fatalf("draft restore did not preserve gift_details: %#v", savedDraft)
	}

	assignedInput := quoteInput
	assignedInput.RequestID = UUID()
	assignedInput.Terms = &manualTerms{
		Reason: "",
		Prices: []manualPrice{},
		Gifts:  []manualGift{},
		GiftDetails: []manualGiftDetail{
			{RowKey: giftKey0, Warehouse: "A仓"},
			{RowKey: giftKey1, Storage: "B2"},
		},
	}
	assignedQuoted, err := app.calculate(ctx, staff, assignedInput, false, nil)
	if err != nil {
		test.Fatal(err)
	}
	assignedGifts := extractGifts(assignedQuoted)
	if assignedGifts[0]["requires_gift_assignment"] != false || assignedGifts[1]["requires_gift_assignment"] != false || Str(assignedGifts[0]["warehouse"]) != "A仓" || Str(assignedGifts[1]["storage_location"]) != "B2" {
		test.Fatalf("assigned gift_details not applied: %#v %#v", assignedGifts[0], assignedGifts[1])
	}
	assignedInput.Expected = viewerSnapshot(assignedQuoted, staff)
	created, err := app.createOrder(ctx, staff, assignedInput, false)
	if err != nil {
		test.Fatalf("order with assigned gift_details must succeed: %v", err)
	}
	orderID := Str(Obj(created["order"])["id"])
	if _, err := app.transition(ctx, Identity{Username: "admin", Admin: true}, orderID, "return"); err != nil {
		test.Fatal(err)
	}
	resubmitInput := assignedInput
	resubmitInput.RequestID = UUID()
	resubmitInput.Terms = nil
	resubmitQuoted, err := app.calculate(ctx, staff, resubmitInput, false, nil)
	if err != nil {
		test.Fatal(err)
	}
	resubmitInput.Expected = viewerSnapshot(resubmitQuoted, staff)
	if _, err := app.resubmit(ctx, staff, orderID, resubmission{Revision: 1, Input: resubmitInput}); err == nil {
		test.Fatal("resubmit without gift_details must be blocked")
	}
	resubmitInput.Terms = assignedInput.Terms
	resubmitInput.Expected = viewerSnapshot(assignedQuoted, staff)
	if _, err := app.resubmit(ctx, staff, orderID, resubmission{Revision: 1, Input: resubmitInput}); err != nil {
		test.Fatalf("resubmit with valid gift_details must succeed: %v", err)
	}
}

func TestPolicyMainUnitQuoteFactorBindingAndStrictEvidence(test *testing.T) {
	app, catalog := newMainUnitApp(test)
	ctx := test.Context()
	staff := Identity{Username: "admin", Admin: true}

	if _, err := app.DB.ExecContext(ctx, `INSERT INTO customer_product_freight(customer_id,product_id,unit_cents) VALUES(100,10,200)`); err != nil {
		test.Fatal(err)
	}
	input := orderInput{
		RequestID:  UUID(),
		CustomerID: 100,
		Header:     mainUnitHeader(),
		Items:      []orderItem{{ProductID: 10, Quantity: 10, UnitID: mainUnitPtr(int64(1)), RowKey: mainUnitPtr("r1")}},
	}
	if err := input.prepare(); err != nil {
		test.Fatal(err)
	}
	quoted, err := app.calculate(ctx, staff, input, false, nil)
	if err != nil {
		test.Fatal(err)
	}
	input.Expected = viewerSnapshot(quoted, staff)

	catalog.mu.Lock()
	catalog.rawPages[10] = mainUnitHTML([5]string{"数量组", "包", "1", "否", "否"}, [5]string{"数量组", "件", "10包", "是", "否"})
	catalog.mu.Unlock()

	_, err = app.createOrder(ctx, staff, input, false)
	apiErr, ok := err.(*APIError)
	if !ok || apiErr.Status != 409 {
		test.Fatalf("changing factor between quote and submit must return 409 Conflict, got %v", err)
	}

	invalidCases := []struct {
		name    string
		product Object
		raw     string
	}{
		{"missing_group", catalog.products[10], `<html><body>empty</body></html>`},
		{"single_row_without_main_flag", catalog.products[10], mainUnitHTML([5]string{"数量组", "包", "1", "否", "否"})},
		{"duplicate_unit_name", Object{"id": int64(10), "name": "重名", "unit_id": int64(1), "units": []Object{{"unit_id": int64(1), "name": "包"}, {"unit_id": int64(2), "name": "包"}}}, mainUnitHTML([5]string{"数量组", "包", "1", "是", "否"})},
		{"duplicate_target_id", Object{"id": int64(10), "name": "重ID", "unit_id": int64(1), "units": []Object{{"unit_id": int64(1), "name": "包"}, {"unit_id": int64(2), "name": "件"}, {"unit_id": int64(2), "name": "箱"}}}, mainUnitHTML([5]string{"数量组", "包", "1", "否", "否"}, [5]string{"数量组", "件", "20包", "是", "否"})},
		{"disabled_sales_unit", catalog.products[10], mainUnitHTML([5]string{"数量组", "包", "1", "否", "是"}, [5]string{"数量组", "件", "20包", "是", "否"})},
	}
	for _, tc := range invalidCases {
		test.Run(tc.name, func(sub *testing.T) {
			catalog.mu.Lock()
			savedProduct := catalog.products[10]
			catalog.products[10] = tc.product
			catalog.rawPages[10] = tc.raw
			catalog.mu.Unlock()
			defer func() {
				catalog.mu.Lock()
				catalog.products[10] = savedProduct
				catalog.mu.Unlock()
			}()
			if _, err := app.purchaseMainGroup(ctx, tc.product); err == nil {
				sub.Fatalf("expected strict rejection for %s", tc.name)
			}
		})
	}
}

func TestPolicyMainUnitManualFreightAdoptionAndDirectImport(test *testing.T) {
	app, catalog := newMainUnitApp(test)
	ctx := test.Context()
	staff := Identity{Username: "admin", Admin: true}
	routes := Routes{}
	if err := RegisterPolicy(app, routes); err != nil {
		test.Fatal(err)
	}

	input := orderInput{
		RequestID:  UUID(),
		CustomerID: 100,
		Header:     mainUnitHeader(),
		Items: []orderItem{
			{ProductID: 10, Quantity: 10, UnitID: mainUnitPtr(int64(1)), RowKey: mainUnitPtr("r1"), Freight: int64(10)},
			{ProductID: 30, Quantity: 1, UnitID: mainUnitPtr(int64(6)), RowKey: mainUnitPtr("r2"), Freight: int64(10)},
		},
	}
	if err := input.prepare(); err != nil {
		test.Fatal(err)
	}
	quoted, err := app.calculate(ctx, staff, input, false, nil)
	if err != nil {
		test.Fatal(err)
	}
	input.Expected = viewerSnapshot(quoted, staff)
	if _, err := app.createOrder(ctx, staff, input, false); err != nil {
		test.Fatal(err)
	}

	catalog.mu.Lock()
	catalog.rawPages[10] = mainUnitHTML([5]string{"数量组", "包", "1", "否", "否"}, [5]string{"数量组", "件", "50包", "是", "否"})
	catalog.mu.Unlock()

	if _, err := app.DB.ExecContext(ctx, `INSERT INTO freight_manual_entries(order_id,order_number,customer_id,product_id,unit_id,unit_cents,quantity,created_at,created_by,policy_quantity,unit_name) VALUES
		('legacy-o','SO-LEGACY',100,20,3,50,5,'2026-01-01T00:00:00+08:00','admin',NULL,'袋'),
		('nonint-o','SO-NONINT',100,10,1,5,2,'2026-01-01T00:00:01+08:00','admin','{"unit_id":2,"unit_name":"件","source_factor":"3","target_factor":"2"}','包'),
		('overflow-o','SO-OVER',100,10,1,60000,1,'2026-01-01T00:00:02+08:00','admin','{"unit_id":2,"unit_name":"件","source_factor":"1","target_factor":"20"}','包')`); err != nil {
		test.Fatal(err)
	}

	status, listed := policyCall(test, routes["GET /api/admin/freight/manual"], http.MethodGet, "/api/admin/freight/manual", nil, "")
	if status != 200 {
		test.Fatalf("manual freight list failed: %d %#v", status, listed)
	}
	byOrder := map[string]Object{}
	for _, entry := range Objects(listed["entries"]) {
		byOrder[Str(entry["order_number"])+"#"+strconv.FormatInt(Int(entry["product_id"]), 10)] = entry
	}
	var exactEntry Object
	for key, entry := range byOrder {
		if strings.HasPrefix(key, "SO-") && strings.HasSuffix(key, "#10") && Int(entry["unit_cents"]) == 10 {
			exactEntry = entry
		}
	}
	if exactEntry == nil || Int(exactEntry["adoption_unit_cents"]) != 200 || Str(exactEntry["main_unit_name"]) != "件" || Int(exactEntry["unit_id"]) != 1 || Str(exactEntry["unit_name"]) != "包" {
		test.Fatalf("exact frozen adoption mismatch (must ignore live 50包 change): %#v", exactEntry)
	}
	if byOrder["SO-NONINT#10"]["adoption_unit_cents"] != nil || byOrder["SO-OVER#10"]["adoption_unit_cents"] != nil || byOrder["SO-LEGACY#20"]["adoption_unit_cents"] != nil || byOrder["SO-LEGACY#20"]["main_unit_name"] != nil {
		test.Fatalf("non-integer/overflow/legacy adoption must be nil: nonint=%#v over=%#v legacy=%#v", byOrder["SO-NONINT#10"], byOrder["SO-OVER#10"], byOrder["SO-LEGACY#20"])
	}

	adoptID := strconv.FormatInt(Int(exactEntry["id"]), 10)
	status, receipt := policyCall(test, routes["POST /api/admin/freight/manual/{id}/adopt"], http.MethodPost, "/api/admin/freight/manual/"+adoptID+"/adopt", map[string]string{"id": adoptID}, jsonText(Object{"expected_revision": exactEntry["current_revision"], "unit_cents": int64(200)}))
	if status != 200 || Int(receipt["unit_cents"]) != 200 || receipt["unit_id"] != nil || Int(receipt["revision"]) <= 0 {
		test.Fatalf("adopt receipt mismatch: %d %#v", status, receipt)
	}
	if status, _ = policyCall(test, routes["POST /api/admin/freight/manual/{id}/adopt"], http.MethodPost, "/api/admin/freight/manual/"+adoptID+"/adopt", map[string]string{"id": adoptID}, `{"expected_revision":null,"unit_cents":250}`); status != 409 {
		test.Fatalf("stale expected_revision must return 409, got %d", status)
	}

	oldDirect := "customer_code,customer_name,product_code,product_name,rebate_type,method,value\nKH001,,P010,,正常返利,销售单位定额,1.50\n"
	reqOld := httptest.NewRequest(http.MethodPost, "/api/admin/policy-import/rebate", bytes.NewBufferString(jsonText(Object{"csv": oldDirect})))
	reqOld.Header.Set("Content-Type", "application/json")
	reqOld.SetPathValue("kind", "rebate")
	if err := app.importDirect(httptest.NewRecorder(), reqOld, staff); err == nil {
		test.Fatal("direct rebate import must reject legacy 销售单位定额")
	}

	newDirect := "customer_code,customer_name,product_code,product_name,rebate_type,method,value\nKH001,,P010,,正常返利,主单位定额,1.50\n"
	reqNew := httptest.NewRequest(http.MethodPost, "/api/admin/policy-import/rebate", bytes.NewBufferString(jsonText(Object{"csv": newDirect})))
	reqNew.Header.Set("Content-Type", "application/json")
	reqNew.SetPathValue("kind", "rebate")
	recNew := httptest.NewRecorder()
	if err := app.importDirect(recNew, reqNew, staff); err != nil || recNew.Code != 200 {
		test.Fatalf("direct rebate import with 主单位定额 must succeed: %d %v", recNew.Code, err)
	}

	var storedPerUnit int64
	if err := app.DB.QueryRowContext(ctx, `SELECT per_unit_cents FROM rebate_rules WHERE scope='customer_product' AND customer_id=100 AND product_id=10 AND type_id=1`).Scan(&storedPerUnit); err != nil || storedPerUnit != 150 {
		test.Fatalf("expected stored per_unit_cents 150, got %d (%v)", storedPerUnit, err)
	}
}

func TestPolicyMainUnitGiftMaxUsesCapBeforeLimitCheck(test *testing.T) {
	app, _ := newMainUnitApp(test)
	ctx := test.Context()
	staff := Identity{Username: "admin", Admin: true}

	if _, err := app.DB.ExecContext(ctx, `INSERT INTO gift_rules_v2(scope,customer_id,product_id,no_auto_gift,enabled,tiers_json,updated_at) VALUES
		('all',NULL,30,0,1,'[{"buy_quantity":1,"gift_product_id":20,"gift_quantity":1,"label":"限一次买一赠一","repeat":true,"max_uses":1}]','2026-01-01T00:00:00+08:00')`); err != nil {
		test.Fatal(err)
	}

	input := orderInput{
		RequestID:  UUID(),
		CustomerID: 100,
		Header:     mainUnitHeader(),
		Items: []orderItem{
			{ProductID: 30, Quantity: 60000, UnitID: mainUnitPtr(int64(6)), RowKey: mainUnitPtr("r1")},
			{ProductID: 30, Quantity: 60000, UnitID: mainUnitPtr(int64(6)), RowKey: mainUnitPtr("r2")},
		},
	}
	if err := input.prepare(); err != nil {
		test.Fatal(err)
	}
	snapshot, err := app.calculate(ctx, staff, input, false, nil)
	if err != nil {
		test.Fatalf("expected capped repeat gift to succeed, got error: %v", err)
	}
	var giftQty int64
	for _, line := range Objects(snapshot["lines"]) {
		if line["line_origin"] == "rule_gift" {
			giftQty += Int(line["quantity"])
		}
	}
	if giftQty != 1 {
		test.Fatalf("expected 1 gift after max_uses=1 cap, got %d", giftQty)
	}

	if _, err := app.DB.ExecContext(ctx, `UPDATE gift_rules_v2 SET tiers_json='[{"buy_quantity":1,"gift_product_id":20,"gift_quantity":2,"label":"限一次拆分","repeat":true,"max_uses":1,"split":[{"quantity":1,"business_type":"赠送"},{"quantity":1,"business_type":"促销"}]}]' WHERE product_id=30`); err != nil {
		test.Fatal(err)
	}
	snapshot, err = app.calculate(ctx, staff, input, false, nil)
	if err != nil {
		test.Fatalf("expected capped split repeat gift to succeed, got error: %v", err)
	}
	splitCount := 0
	giftQty = 0
	for _, line := range Objects(snapshot["lines"]) {
		if line["line_origin"] == "rule_gift" {
			splitCount++
			giftQty += Int(line["quantity"])
		}
	}
	if splitCount != 2 || giftQty != 2 {
		test.Fatalf("expected 2 split gift lines totaling 2, got lines=%d qty=%d", splitCount, giftQty)
	}

	if _, err := app.DB.ExecContext(ctx, `UPDATE gift_rules_v2 SET tiers_json='[{"buy_quantity":1,"gift_product_id":20,"gift_quantity":1,"label":"不限次超限","repeat":true,"max_uses":null}]' WHERE product_id=30`); err != nil {
		test.Fatal(err)
	}
	if _, err := app.calculate(ctx, staff, input, false, nil); err == nil || !strings.Contains(err.Error(), "搭赠触发次数超出上限") {
		test.Fatalf("expected unlimited over-limit error, got %v", err)
	}

	if _, err := app.DB.ExecContext(ctx, `UPDATE gift_rules_v2 SET tiers_json='[{"buy_quantity":1,"gift_product_id":20,"gift_quantity":60000,"label":"最终赠量超限","repeat":true,"max_uses":2}]' WHERE product_id=30`); err != nil {
		test.Fatal(err)
	}
	if _, err := app.calculate(ctx, staff, input, false, nil); err == nil || !strings.Contains(err.Error(), "搭赠数量超出上限") {
		test.Fatalf("expected final gift quantity over-limit error, got %v", err)
	}
}

func TestPolicyMainUnitGiftBigIntNoOverflow(test *testing.T) {
	app, _ := newMainUnitApp(test)
	ctx := test.Context()

	if _, err := app.DB.ExecContext(ctx, `INSERT INTO gift_rules_v2(scope,customer_id,product_id,no_auto_gift,enabled,tiers_json,updated_at) VALUES
		('all',NULL,20,0,1,'[{"buy_quantity":1,"gift_product_id":20,"gift_quantity":1,"label":"大数限次","repeat":true,"max_uses":1}]','2026-01-01T00:00:00+08:00')`); err != nil {
		test.Fatal(err)
	}

	huge := new(big.Int)
	huge.SetString("1000000000000000000000000000000", 10)
	refs := []PolicyRef{{
		ProductID:    20,
		MainQuantity: new(big.Rat).SetInt(huge),
		Eligible:     true,
	}}
	tx, err := app.DB.BeginTx(ctx, nil)
	if err != nil {
		test.Fatal(err)
	}
	defer tx.Rollback()

	policies, err := app.Policy.Resolve(ctx, tx, 100, "", refs, "2026-01-01")
	if err != nil {
		test.Fatalf("expected huge quantity capped by max_uses=1 to succeed without overflow, got: %v", err)
	}
	if len(policies.Gifts[0]) != 1 || policies.Gifts[0][0].Uses != 1 {
		test.Fatalf("expected 1 gift hit with uses=1, got %#v", policies.Gifts[0])
	}

	if _, err := tx.ExecContext(ctx, `UPDATE gift_rules_v2 SET tiers_json='[{"buy_quantity":1,"gift_product_id":20,"gift_quantity":1,"label":"大数不限次","repeat":true,"max_uses":null}]' WHERE product_id=20`); err != nil {
		test.Fatal(err)
	}
	if _, err := app.Policy.Resolve(ctx, tx, 100, "", refs, "2026-01-01"); err == nil || !strings.Contains(err.Error(), "搭赠触发次数超出上限") {
		test.Fatalf("expected huge unlimited quantity to fail cleanly, got: %v", err)
	}
}
