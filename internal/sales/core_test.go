package sales

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type coreCatalog struct{ CatalogService }

func (coreCatalog) Customer(_ context.Context, id int64, _ bool) (Object, error) {
	return Object{"id": id, "name": "演示客户", "address": "演示地址", "salesperson": "客户销售员"}, nil
}
func (coreCatalog) Products(_ context.Context, _ int64, ids []int64, _ bool) ([]Object, error) {
	result := []Object{}
	for _, id := range ids {
		result = append(result, Object{"id": id, "price_cents": int64(25), "name": "演示品", "unit": "箱", "unit_id": int64(1), "units": []Object{{"unit_id": int64(1), "name": "箱"}}, "code": "DEMO"})
	}
	return result, nil
}
func (coreCatalog) Bridge(_ context.Context, _, path, _ string, _ Object) (Object, error) {
	if strings.HasPrefix(path, "/v1/raw?path=%2FSYSA%2Fproduct%2Fcontent.asp%3Ford%3D") {
		return Object{"raw": catalogDemoQuantityGroup(1)}, nil
	}
	return Object{}, nil
}

type coreContract struct{ ContractService }

func (coreContract) BusinessTypes() (string, string)                            { return "正常", "赠送" }
func (coreContract) FillBase(context.Context, map[int64]Object, []Object) error { return nil }
func (coreContract) AttachDetail(snapshot Object) {
	for _, line := range Objects(snapshot["lines"]) {
		line["contract_detail"] = Object{"mapped": []string{"base_quantity"}}
	}
}

type corePolicy struct{}

func (corePolicy) Resolve(_ context.Context, _ *sql.Tx, _ int64, _ string, refs []PolicyRef, _ string) (Policies, error) {
	policies := Policies{Rebates: make([]map[int64]RebateHit, len(refs)), Gifts: make([][]GiftHit, len(refs)), Remarks: map[int64]string{1: "内部备注"}, RebateNames: map[int64]string{1: "正常返利"}}
	for index := range refs {
		policies.Rebates[index] = map[int64]RebateHit{1: {RateBPS: 100, Source: "customer_product"}}
	}
	return policies, nil
}
func (corePolicy) RecordFreight(context.Context, *sql.Tx, string, int64, Object, string) error {
	return nil
}

func coreApp(test *testing.T) *App {
	test.Helper()
	db, err := OpenDB(filepath.Join(test.TempDir(), "demo.sqlite"))
	if err != nil {
		test.Fatal(err)
	}
	test.Cleanup(func() { db.Close() })
	return &App{Mode: "demo", DB: db, Prefix: "SO-", Catalog: coreCatalog{}, Contract: coreContract{}, Policy: corePolicy{}, Auth: Auth{sessions: map[string]session{}}}
}
func TestOrderRetryAndReturn(test *testing.T) {
	app := coreApp(test)
	ctx := test.Context()
	user := Identity{Username: "admin", Admin: true}
	kind := "不开票"
	rate := uint8(0)
	input := orderInput{RequestID: UUID(), CustomerID: 1, Header: orderHeader{InvoiceType: &kind, InvoiceTaxRate: &rate}, Items: []orderItem{{ProductID: 1, Quantity: 1}, {ProductID: 1, Quantity: 1}}}
	if err := input.prepare(); err != nil {
		test.Fatal(err)
	}
	snapshot, err := app.calculate(ctx, user, input, false, nil)
	if err != nil {
		test.Fatal(err)
	}
	if Int(snapshot["rebate_cents"]) != 1 || snapshot["contract_remark"] != "内部备注" || Int(Objects(snapshot["lines"])[0]["rebate_cents"]) != 1 || Int(Objects(snapshot["lines"])[1]["rebate_cents"]) != 0 {
		test.Fatal(snapshot)
	}
	if Str(Obj(snapshot["header"])["salesperson"]) != "客户销售员" {
		test.Fatalf("staff entry unexpectedly replaced explicit header: %#v", Obj(snapshot["header"]))
	}
	customerView, err := app.calculate(ctx, Identity{Username: "customer", CustomerID: 1}, input, false, nil)
	if err != nil || Str(Obj(customerView["header"])["salesperson"]) != "客户销售员" {
		test.Fatalf("fixed customer did not receive its catalog salesperson: %#v %v", Obj(customerView["header"]), err)
	}
	input.Expected = viewerSnapshot(snapshot, user)
	var group sync.WaitGroup
	for range 6 {
		group.Go(func() {
			view, err := app.createOrder(ctx, user, input, false)
			if err != nil || !strings.HasSuffix(Str(Obj(view["order"])["number"]), "-0001") {
				test.Error(view, err)
			}
		})
	}
	group.Wait()
	var count int
	if err = app.DB.QueryRow("SELECT count(*) FROM orders").Scan(&count); err != nil || count != 1 {
		test.Fatal(count, err)
	}
	id := input.RequestID
	if _, err = app.transition(ctx, user, id, "return"); err != nil {
		test.Fatal(err)
	}
	input.RequestID = UUID()
	edit := resubmission{Revision: 1, Input: input}
	for range 2 {
		if _, err = app.resubmit(ctx, user, id, edit); err != nil {
			test.Fatal(err)
		}
	}
	if _, err = app.transition(ctx, user, id, "approve"); err != nil {
		test.Fatal(err)
	}
	if _, err = app.transition(ctx, user, id, "delete"); err == nil {
		test.Fatal("已审核订单被删除")
	}
	if _, err = ReadOrder(ctx, app.DB, id, Identity{Username: "other", CustomerID: 2}); err == nil {
		test.Fatal("客户越界读取")
	}
	customer := Identity{Username: "customer", CustomerID: 1}
	order, err := ReadOrder(ctx, app.DB, id, customer)
	if err != nil {
		test.Fatal(err)
	}
	view, err := VisibleOrder(order, customer)
	if err != nil || strings.Contains(jsonText(view), "内部备注") || strings.Contains(jsonText(view), "正常返利") {
		test.Fatal(view, err)
	}
}

func TestDraftAndAccountSessions(test *testing.T) {
	app := coreApp(test)
	hash, err := hashPassword("demo-sales-admin")
	if err != nil {
		test.Fatal(err)
	}
	app.Auth.hash = hash
	routes := Routes{}
	RegisterCore(app, routes)
	mux := http.NewServeMux()
	for pattern, handler := range routes {
		mux.HandleFunc(pattern, app.protect(pattern, handler))
	}
	call := func(method, path, body, cookie string, status int) *httptest.ResponseRecorder {
		test.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Cookie", cookie)
		writer := httptest.NewRecorder()
		mux.ServeHTTP(writer, req)
		if writer.Code != status {
			test.Fatalf("%s %d %s", path, writer.Code, writer.Body.String())
		}
		return writer
	}
	admin := call("POST", "/api/auth/login", `{"username":"admin","password":"demo-sales-admin"}`, "", 200).Result().Cookies()[0].String()
	call("POST", "/api/personnel/accounts", `{"username":"demo","password":"demo-1234","role":"customer","customer_id":1,"customer_name":"模拟客户"}`, admin, 201)
	cookie := call("POST", "/api/auth/login", `{"username":"demo","password":"demo-1234"}`, "", 200).Result().Cookies()[0].String()
	call("GET", "/api/order-drafts", "", cookie, 403)
	call("POST", "/api/personnel/accounts/demo/password", `{"password":"new-demo-1234"}`, admin, 204)
	expired := call("GET", "/api/auth/session", "", cookie, 401)
	if expired.Header().Get("Set-Cookie") != "" {
		test.Fatal("过期响应清空新会话")
	}
	path := "/api/order-drafts/" + UUID()
	body := `{"draft":{"customer_id":1,"customer_name":"模拟客户","address":"","remark":"","items":[{"product_id":1,"quantity":1}],"manual_terms":{"reason":"模拟","prices":[],"gifts":[{"product_id":1,"quantity":1}]}}}`
	saved := call("PUT", path, body, admin, 200)
	var data Object
	if err = Decode(saved.Body.Bytes(), &data); err != nil || Int(data["item_count"]) != 2 {
		test.Fatal(err, data)
	}
	call("PUT", path, body, admin, 409)
	call("DELETE", path+"/"+UUID(), "", admin, 409)
	call("DELETE", path+"/"+Str(data["revision"]), "", admin, 204)
}

func TestSequenceRollbackAndDiscount(test *testing.T) {
	app := coreApp(test)
	day := LocalTime()
	for range 2 {
		tx, err := app.DB.Begin()
		if err != nil {
			test.Fatal(err)
		}
		number, err := nextNumber(test.Context(), tx, "SO-", day)
		tx.Rollback()
		if err != nil || number != fmt.Sprintf("SO-%s-0001", day.Format("20060102")) {
			test.Fatal(number, err)
		}
	}
	lines := []Object{{"price_cents": 50000000, "quantity": 1000}, {"price_cents": 50000000, "quantity": 1000}}
	allocateDiscount(lines, 99999999999, 100000000000)
	if Int(lines[0]["discount_cents"]) != 50000000000 || Int(lines[1]["discount_cents"]) != 49999999999 {
		test.Fatal(lines)
	}
}
