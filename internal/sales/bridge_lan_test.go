package sales

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

type lanTransport func(*http.Request) (*http.Response, error)

func (fn lanTransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestConfiguredLANBridge(t *testing.T) {
	const base = "http://192.168.2.18:8099"
	app := &App{Mode: "zhibang"}
	catalog := &catalogService{app: app, origin: base, shippingListToken: "list-only", maxResponseBytes: contractEnvelopeMaxBytes}
	catalog.switchSource(base)
	app.Catalog = catalog
	calls := 0
	catalog.client = &http.Client{Transport: lanTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		expected := ""
		body := `{"ok":true,"features":{"shipping_addresses":{"read_enabled":true,"write_enabled":false}}}`
		switch r.URL.Path {
		case "/healthz":
		case "/v1/customers/7/shipping-addresses":
			expected = "Bearer list-only"
			body = `{"ok":true,"customer_id":7,"addresses":[]}`
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != expected || r.Method != "GET" || r.URL.Host != "192.168.2.18:8099" {
			t.Error("wrong destination or credentials")
		}
		return &http.Response{StatusCode: 200, ContentLength: int64(len(body)), Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	service := &contractService{app: app, columns: Object{"id": "ord", "number": "htid", "customer": "khmc"}}
	customer := FrozenCustomerIdentity{RemoteCustomerIDVerified: true, TrustedRemoteCustomerID: 7}
	if !service.canCrossCheck(customer) || service.canCrossCheck(FrozenCustomerIdentity{}) {
		t.Fatal("customer verification")
	}
	if _, err := app.shippingClient().addresses(t.Context(), "7"); err != nil || calls != 2 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
	catalog.switchSource("http://192.168.2.19:8099")
	if service.canCrossCheck(customer) {
		t.Fatal("accepted switched origin")
	}
	if _, err := app.shippingClient().addresses(t.Context(), "7"); err == nil || calls != 2 {
		t.Fatal("sent to switched origin")
	}
}
