package sales

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type blockingResponseWriter struct {
	header       http.Header
	status       int
	body         bytes.Buffer
	writing      chan struct{}
	releaseWrite chan struct{}
	once         sync.Once
}

func newBlockingResponseWriter() *blockingResponseWriter {
	return &blockingResponseWriter{
		header:       http.Header{},
		writing:      make(chan struct{}),
		releaseWrite: make(chan struct{}),
	}
}

func (writer *blockingResponseWriter) Header() http.Header { return writer.header }

func (writer *blockingResponseWriter) WriteHeader(code int) {
	if writer.status == 0 {
		writer.status = code
	}
}

func (writer *blockingResponseWriter) Write(data []byte) (int, error) {
	writer.once.Do(func() {
		close(writer.writing)
		<-writer.releaseWrite
	})
	if writer.status == 0 {
		writer.status = http.StatusOK
	}
	return writer.body.Write(data)
}

func TestPolicySaveReleasesSourceLockBeforeWritingResponse(t *testing.T) {
	cases := []struct {
		name   string
		route  string
		method string
		path   string
		values map[string]string
		body   string
	}{
		{
			name:   "combined_customer_policies",
			route:  "PUT /api/admin/customer-policies/{customer_id}",
			method: http.MethodPut,
			path:   "/api/admin/customer-policies/100",
			values: map[string]string{"customer_id": "100"},
			body:   `{"product_id":10,"gift":{"op":"save","expected":null,"value":{"no_auto_gift":false,"enabled":true,"tiers":[{"buy_quantity":10,"gift_product_id":10,"gift_quantity":2,"label":"拆分","repeat":false,"split":[{"quantity":1,"business_type":"赠送"},{"quantity":1,"business_type":"促销"}]}]}}}`,
		},
		{
			name:   "gift_rules_post",
			route:  "POST /api/admin/gift-rules",
			method: http.MethodPost,
			path:   "/api/admin/gift-rules",
			body:   `{"scope":"customer","customer_id":100,"product_id":10,"no_auto_gift":false,"enabled":true,"tiers":[{"buy_quantity":10,"gift_product_id":10,"gift_quantity":2,"label":"拆分","repeat":false,"split":[{"quantity":1,"business_type":"赠送"},{"quantity":1,"business_type":"促销"}]}]}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			service, routes := catalogFixture(t, func(writer http.ResponseWriter, req *http.Request) {
				if serveGiftProduct(writer, req) {
					return
				}
				if req.URL.Path == catalogBusinessPath {
					fmt.Fprint(writer, `{"options":[{"value":"赠送"},{"value":"促销"}]}`)
					return
				}
				writer.WriteHeader(http.StatusNotFound)
			})
			service.app.Mode = "zhibang"
			if err := RegisterPolicy(service.app, routes); err != nil {
				t.Fatal(err)
			}
			handler := routes[tc.route]
			if handler == nil {
				t.Fatalf("missing route %s", tc.route)
			}
			settingsHandler := routes["PUT /api/admin/zhibang-settings"]
			if settingsHandler == nil {
				t.Fatal("missing PUT /api/admin/zhibang-settings")
			}

			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(PolicySchemaHeader, PolicySchemaVersion)
			for key, value := range tc.values {
				req.SetPathValue(key, value)
			}
			recorder := newBlockingResponseWriter()
			saveDone := make(chan error, 1)
			go func() {
				saveDone <- handler(recorder, req, Identity{Username: "admin", Admin: true})
			}()

			select {
			case <-recorder.writing:
			case err := <-saveDone:
				t.Fatalf("save finished before writing response: err=%v status=%d body=%s", err, recorder.status, recorder.body.String())
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for response write")
			}

			other := httptest.NewServer(http.NotFoundHandler())
			defer other.Close()
			switchDone := make(chan error, 1)
			switchRecorder := httptest.NewRecorder()
			go func() {
				switchReq := httptest.NewRequest(http.MethodPut, "/api/admin/zhibang-settings", strings.NewReader(fmt.Sprintf(`{"url":%q}`, other.URL)))
				switchReq.Header.Set("Content-Type", "application/json")
				switchDone <- settingsHandler(switchRecorder, switchReq, Identity{Username: "admin", Admin: true})
			}()

			select {
			case err := <-switchDone:
				if err != nil || switchRecorder.Code != http.StatusOK {
					close(recorder.releaseWrite)
					<-saveDone
					t.Fatalf("PUT /api/admin/zhibang-settings failed while response blocked: err=%v status=%d body=%s", err, switchRecorder.Code, switchRecorder.Body.String())
				}
			case <-time.After(2 * time.Second):
				close(recorder.releaseWrite)
				<-saveDone
				t.Fatal("source lock was still held while writing HTTP response")
			}

			close(recorder.releaseWrite)
			if err := <-saveDone; err != nil {
				t.Fatalf("save returned error: %v", err)
			}
			if recorder.status != http.StatusOK {
				t.Fatalf("save status=%d body=%s", recorder.status, recorder.body.String())
			}
			var rules, audits int
			if err := service.app.DB.QueryRow("SELECT count(*) FROM gift_rules_v2").Scan(&rules); err != nil {
				t.Fatal(err)
			}
			if err := service.app.DB.QueryRow("SELECT count(*) FROM rule_audit").Scan(&audits); err != nil {
				t.Fatal(err)
			}
			if rules != 1 || audits != 1 {
				t.Fatalf("unexpected persisted counts: rules=%d audits=%d", rules, audits)
			}
		})
	}
}
