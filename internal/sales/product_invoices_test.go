package sales

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type invoiceCatalogFixture struct {
	*shippingCatalogStub
	source *catalogSource
}

func (fixture invoiceCatalogFixture) invoiceSource() *catalogSource { return fixture.source }

type invoiceGiftPolicy struct{ shippingPolicyStub }

func (policy invoiceGiftPolicy) Resolve(ctx context.Context, tx *sql.Tx, customer int64, category string, refs []PolicyRef, date string) (Policies, error) {
	result, err := policy.shippingPolicyStub.Resolve(ctx, tx, customer, category, refs, date)
	result.Gifts[0] = []GiftHit{{RuleID: 1, BuyQuantity: 1, GiftProductID: 2141, GiftQuantity: 1, Uses: 1, Source: "customer_product"}}
	return result, err
}

func TestProductInvoiceMissingRoute(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/v1/products/2141/invoice-types" {
			http.Redirect(writer, req, "/missing", http.StatusFound)
			return
		}
		writer.Header().Set("Content-Length", "0")
		writer.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	service := &catalogService{client: server.Client()}
	service.switchSource(server.URL)
	for id, want := range map[int64]string{2139: "", 2141: "invoice_query_failed"} {
		if issue := service.invoiceSource().productInvoice(t.Context(), id, "模拟票据"); issue.code != want {
			t.Fatalf("product %d: got %q, want %q", id, issue.code, want)
		}
	}
}

func TestProductInvoices(t *testing.T) {
	env := newShippingTestEnv(t)
	env.app.Policy = invoiceGiftPolicy{}
	service := &catalogService{app: env.app}
	service.switchSource("http://bridge.invalid")
	env.app.Catalog = invoiceCatalogFixture{env.catalog, service.invoiceSource()}
	const supported = `["其他","增值税专用发票（13%）"]`
	names, status := supported, 200
	var missingBody string
	var missingHeaders http.Header
	calls := map[string]int{}
	service.client = &http.Client{Transport: lanTransport(func(req *http.Request) (*http.Response, error) {
		path := req.URL.Path
		calls[path]++
		code, body := 200, `{"ok":true,"product_id":2139,"invoice_types":`+supported+`}`
		if path == "/v1/products/2141/invoice-types" {
			code, body = status, fmt.Sprintf(`{"ok":true,"product_id":2141,"invoice_types":%s}`, names)
		} else if path != "/v1/products/2139/invoice-types" {
			t.Fatalf("unexpected path %s", path)
		}
		if req.Method != http.MethodGet {
			t.Fatal(req.Method)
		}
		if code == 404 {
			return &http.Response{Request: req, StatusCode: code, Header: missingHeaders, Body: io.NopCloser(strings.NewReader(missingBody))}, nil
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	input := shippingOrderInput(nil, "pickup")
	input.Items[0].ProductID = 2139
	input.Items = append(input.Items, orderItem{ProductID: 2141, Quantity: 1, BusinessType: shippingText("赠送")})
	user := shippingOwner()
	prepared, err := env.preparedInput(user, input)
	if err != nil || prepared.Expected["line_errors"] != nil || len(Objects(prepared.Expected["lines"])) != 3 {
		t.Fatalf("quote: %v %v", err, prepared.Expected["line_errors"])
	}
	for index, test := range []struct {
		status      int
		names, code string
	}{
		{200, `[]`, "invoice_types_empty"},
		{200, `["增值税专用发票(13%)"]`, "invoice_unsupported"},
		{502, `[]`, "invoice_query_failed"},
		{200, `null`, "invoice_query_failed"},
	} {
		status, names = test.status, test.names
		_, err = env.app.createOrder(t.Context(), user, prepared, true)
		var api *APIError
		if !errors.As(err, &api) || len(api.LineErrors) != 2 {
			t.Fatalf("%s: %v", test.code, err)
		}
		for row, kind := range []string{"自动搭赠", "手工赠送"} {
			problem := api.LineErrors[row]
			if problem["code"] != test.code || problem["index"] != row || !strings.Contains(Str(problem["message"]), kind) {
				t.Fatal(problem)
			}
		}
		if calls["/v1/products/2139/invoice-types"] != index+2 || calls["/v1/products/2141/invoice-types"] != index+2 {
			t.Fatal(calls)
		}
	}
	ordinary := shippingOrderInput(nil, "pickup")
	ordinary.Items[0].ProductID = 2141
	env.app.Policy = shippingPolicyStub{}
	status, names = 200, `[]`
	quote, err := env.preparedInput(user, ordinary)
	issues := Objects(quote.Expected["line_errors"])
	if err != nil || len(issues) != 1 || issues[0]["code"] != "invoice_types_empty" {
		t.Fatalf("ordinary: %v %v", err, issues)
	}
	status, names = 200, supported
	ordinaryPrepared, err := env.preparedInput(user, ordinary)
	if err != nil || ordinaryPrepared.Expected["line_errors"] != nil {
		t.Fatalf("ordinary supported: %v", err)
	}
	status = 404
	for _, failure := range []struct {
		body    string
		headers http.Header
	}{
		{`{"ok":false,"error":{"code":"product_not_found"}}`, http.Header{"Content-Type": {"application/json"}}},
		{`{"ok":true,"product_id":2141,"invoice_types":[]}`, nil},
		{"Not Found", nil},
		{"", nil},
		{"", http.Header{"Content-Length": {"0"}, "Content-Type": {"application/json"}}},
	} {
		missingBody, missingHeaders = failure.body, failure.headers
		for _, direct := range []bool{false, true} {
			env.app.Policy = shippingPolicyStub{}
			candidate, kinds := ordinaryPrepared, []string{"商品"}
			if direct {
				env.app.Policy = invoiceGiftPolicy{}
				candidate, kinds = prepared, []string{"自动搭赠", "手工赠送"}
			}
			preview, err := env.preparedInput(user, candidate)
			if err != nil {
				t.Fatal(err)
			}
			_, err = env.app.createOrder(t.Context(), user, candidate, direct)
			var api *APIError
			if !errors.As(err, &api) || api.Status != 400 {
				t.Fatalf("404 %q: %v", failure.body, err)
			}
			for _, problems := range [][]Object{Objects(preview.Expected["line_errors"]), api.LineErrors} {
				if len(problems) != len(kinds) {
					t.Fatalf("404 %q: %v", failure.body, problems)
				}
				for row, kind := range kinds {
					if problems[row]["code"] != "invoice_query_failed" || !strings.Contains(Str(problems[row]["message"]), kind) {
						t.Fatal(problems)
					}
				}
			}
		}
	}
	env.app.Policy = shippingPolicyStub{}
	missingBody, missingHeaders = "", http.Header{"Content-Length": {"0"}}
	quote, err = env.preparedInput(user, ordinary)
	if err != nil || quote.Expected["line_errors"] != nil {
		t.Fatalf("legacy: %v %v", err, quote.Expected["line_errors"])
	}
	before := calls["/v1/products/2141/invoice-types"]
	env.app.Mode = "demo"
	quote, err = env.preparedInput(user, ordinary)
	if err != nil || quote.Expected["line_errors"] != nil || calls["/v1/products/2141/invoice-types"] != before {
		t.Fatalf("demo: %v %v", err, calls)
	}
	var orders int
	if err := env.app.DB.QueryRow("SELECT count(*) FROM orders").Scan(&orders); err != nil || orders != 0 || len(env.catalog.added) != 0 {
		t.Fatalf("orders=%d adds=%d err=%v", orders, len(env.catalog.added), err)
	}
}
