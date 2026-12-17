//go:build contractloopback

package sales

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestShippingLoopbackManifest(t *testing.T) {
	path := os.Getenv("SALES_CONTRACT_LOOPBACK_MANIFEST")
	if path == "" || os.Getenv("SALES_TEST_SHIPPING_LOOPBACK") != "1" {
		t.Skip("需要独立的收货地址模拟器")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := decodeStrictEnvelopeJSONObject(raw)
	if err != nil {
		t.Fatal("invalid manifest")
	}
	app := &App{Mode: "zhibang"}
	catalog := &catalogService{app: app, client: catalogClient(), origin: Str(manifest["bridge"]), bearer: Str(manifest["token"])}
	catalog.switchSource(catalog.origin)
	app.Catalog = catalog
	service := &contractService{app: app}
	if err := configureContractLoopback(service); err != nil {
		t.Fatal(err)
	}
	client := app.shippingClient()
	ctx := t.Context()
	caps, err := client.capabilities(ctx)
	if err != nil || !caps.WriteEnabled {
		t.Fatal("missing loopback proof", err)
	}
	entries, err := client.addresses(ctx, "7")
	if err != nil || len(entries) != 2 {
		t.Fatal("customer list mismatch", err)
	}
	before, err := client.contractShipping(ctx, "48", "7")
	if err != nil || !before.Null || before.ContractVersion == "" {
		t.Fatal("fresh simulator required", err)
	}
	put := func(version string, entry shippingAddressEntry) (contractShippingRead, error) {
		return client.setContractShipping(ctx, "48", "7", version, shippingSelection{AddressID: entry.AddressID, AddressVersion: entry.AddressVersion}, nil)
	}
	saved, err := put(before.ContractVersion, entries[0])
	if err != nil || saved.ContractVersion == "" || saved.ContractVersion == before.ContractVersion {
		t.Fatal("save failed", err)
	}
	verify := func() {
		read, err := client.contractShipping(ctx, "48", "7")
		if err != nil || read.ContractVersion != saved.ContractVersion || !shippingFiveEqual(read.Fields, shippingFieldsFromAddress(entries[0])) {
			t.Fatal("independent read mismatch", err)
		}
	}
	verify()
	_, err = put(saved.ContractVersion, entries[1])
	var failure *shippingBridgeError
	if !errors.As(err, &failure) || failure.HTTPStatus != 409 || failure.Code != "address_conflict" {
		t.Fatal("expected address conflict", err)
	}
	verify()
}

func TestShippingLoopbackDirect(t *testing.T)  { testShippingLoopbackOrder(t, true, false) }
func TestShippingLoopbackFinance(t *testing.T) { testShippingLoopbackOrder(t, false, false) }
func TestShippingLoopbackRestart(t *testing.T) { testShippingLoopbackOrder(t, true, true) }

func testShippingLoopbackOrder(t *testing.T, direct, timeout bool) {
	path := os.Getenv("SALES_CONTRACT_LOOPBACK_MANIFEST")
	if path == "" || os.Getenv("SALES_TEST_SHIPPING_LOOPBACK") != "1" {
		t.Skip("需要独立的收货地址模拟器")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := decodeStrictEnvelopeJSONObject(raw)
	if err != nil {
		t.Fatal("invalid manifest")
	}
	dbPath := filepath.Join(t.TempDir(), "shipping.db")
	db, err := OpenDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	service := contractTestService(t)
	service.headers["recipient"] = "DeliveryRecipient"
	service.headers["recipient_phone"] = "DeliveryPhone"
	service.write["header_fields"] = service.headers
	service.fields = Object{"business_type": contractBusiness, "discount_policy": contractDiscount, "logistics_company": "sysIcusIInheritIdIidI4023", "freight_total": freightTotalKey}
	service.write["detail_fields"] = service.fields
	service.columns = Object{"number": "htbh", "customer": "CompanyName", "id": "ord"}
	app := &App{DB: db, Mode: "zhibang", Prefix: "SO-" + UUID()[:6] + "-", Contract: service, Policy: shippingPolicyStub{}, Settings: map[string]string{"ZHIBANG_URL": Str(manifest["bridge"]), "ZHIBANG_BRIDGE_TOKEN": Str(manifest["token"]), "ZHIBANG_CATALOG_FIELDS": `{"customer_id":"customer_id","customer_name":"customer_name","product_id":"product_id","product_code":"product_code","product_name":"product_name","unit":"unit","price":"price","unit_id":"archive_unit_id","unit_names":"archive_units","unit_prices":"archive_unit_prices"}`}}
	service.app = app
	app.Settings["ZHIBANG_CONTRACT_WRITE"] = jsonText(service.write)
	if err = RegisterCatalog(app, Routes{}); err != nil {
		t.Fatal(err)
	}
	if err = configureContractLoopback(service); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	entries, err := app.Shipping.addresses(ctx, "7")
	if err != nil || len(entries) != 2 {
		t.Fatal("list", err)
	}
	input := shippingOrderInput(&shippingSelection{AddressID: entries[0].AddressID, AddressVersion: entries[0].AddressVersion}, "delivery")
	input.Company = shippingText("模拟物流")
	user := shippingOwner()
	snapshot, err := app.calculate(ctx, user, input, false, nil)
	if err != nil {
		t.Fatal("quote", err)
	}
	input.Expected = viewerSnapshot(snapshot, user)
	client := app.Catalog.(*catalogService).client
	transport := client.Transport
	var reads, writes, adds atomic.Int32
	client.Transport = lanTransport(func(req *http.Request) (*http.Response, error) {
		response, problem := transport.RoundTrip(req)
		if strings.HasSuffix(req.URL.Path, "/contract/add") {
			adds.Add(1)
		}
		if strings.HasSuffix(req.URL.Path, "/shipping-address") {
			if req.Method == http.MethodGet {
				reads.Add(1)
			} else if writes.Add(1) == 1 && timeout && problem == nil && response.StatusCode == 200 {
				response.Body.Close()
				return nil, context.DeadlineExceeded
			}
		}
		return response, problem
	})
	defer func() {
		t.Logf("adds=%d address reads=%d writes=%d", adds.Load(), reads.Load(), writes.Load())
		if adds.Load() != 1 || writes.Load() != 1 || reads.Load() < 2 {
			t.Error("unexpected request counts")
		}
	}()
	result, err := app.createOrder(ctx, user, input, direct)
	if timeout {
		if err == nil || writes.Load() != 1 {
			t.Fatal("expected uncertain save", err)
		}
		if err = db.Close(); err != nil {
			t.Fatal(err)
		}
		app.DB, err = OpenDB(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer app.DB.Close()
		before := reads.Load()
		if _, err = app.createOrder(ctx, user, input, true); err == nil {
			t.Fatal("unexpected approval")
		}
		request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/orders/"+input.RequestID+"/contract-lookup", nil)
		request.SetPathValue("id", input.RequestID)
		writer := httptest.NewRecorder()
		err = service.lookupHandler(writer, request, user)
		var status Object
		if err != nil || Decode(writer.Body.Bytes(), &status) != nil || status["read_only"] != true || status["shipping"] != "address_matches_only" || reads.Load() != before+1 {
			t.Fatal("missing read after restart", err)
		}
		return
	}
	if err != nil {
		t.Fatal("create", err)
	}
	if !direct {
		var revision int64
		result, err = service.Submit(ctx, shippingFinance(), input.RequestID, &revision)
	}
	if err != nil || Obj(result["order"])["shipping_status"] != "verified" {
		t.Fatal("verify", err)
	}
}

func TestContractLoopback(t *testing.T) {
	for _, mode := range strings.Fields("ordinary direct approved submission disabled unsupported null wrongID wrongNumber missing pending revoked expired foreign guard redirect old none") {
		t.Run(mode, func(t *testing.T) {
			instance := UUID()
			var requests, reads atomic.Int32
			env := wiringHTTPWithCapabilities(t, false, Object{}, shippingPolicyStub{}, func(writer http.ResponseWriter, request *http.Request) {
				number := requests.Add(1)
				if request.Method != "GET" || request.Header.Get("Authorization") != "Bearer fixture" {
					t.Error("capability request")
				}
				if mode == "redirect" {
					http.Redirect(writer, request, "/unexpected", 302)
					return
				}
				if mode == "old" {
					writer.WriteHeader(404)
					return
				}
				doc := Object{"schema": "contract-capabilities/v1", "tenant": "loopback", "instance": instance, "issuer": "shipping-loopback", "environment": "simulator", "revision": "1", "proof_ref": "loopback/receipt/v1", "expires_at": time.Now().UTC().Add(300 * time.Second).Format(time.RFC3339Nano),
					"customer": Object{"namespace": "mobile.customer.ord", "selector": "CompanyId", "receipt_id": "Data.CompanyId", "detail_id": "Data.CompanyId"},
					"approval": Object{"source": "Data.SpStatus", "status_map_version": "approval/v1"},
					"create":   Object{"mode": "receipt_ord"}, "detail": Object{"read_schema": "contract-detail/v1", "write_guard": "none", "proof_ref": ""}, "shipping": Object{"version": "shipping-addresses/v1", "list": true, "read": true, "write_guard": "none", "proof_ref": ""}}
				switch mode {
				case "submission":
					Obj(doc["detail"])["submission_schema"] = detailSubmissionSchema
				case "disabled":
					Obj(doc["detail"])["submission_schema"] = ""
				case "unsupported":
					Obj(doc["detail"])["submission_schema"] = "detail-submission/v2"
				case "expired":
					doc["expires_at"] = time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
				case "foreign":
					doc["instance"] = UUID()
				case "guard":
					Obj(doc["shipping"])["write_guard"] = "exclusive"
				case "none":
					Obj(doc["create"])["mode"] = "none"
				case "revoked":
					if number > 1 {
						doc["revision"] = "2"
					}
				}
				writer.Header().Set("Content-Type", "application/json")
				writer.Header().Set("Cache-Control", "no-store")
				json.NewEncoder(writer).Encode(doc)
			})
			wrapped := env.app.Catalog.(*wiringHTTPCatalog)
			wrapped.reader.bearer = "fixture"
			env.app.Catalog = wrapped.reader
			path := filepath.Join(t.TempDir(), "manifest.json")
			if err := os.WriteFile(path, []byte(jsonText(Object{"bridge": env.server.URL, "instance": instance, "token": "fixture"})), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SALES_CONTRACT_LOOPBACK_MANIFEST", path)
			if err := configureContractLoopback(env.contract); err != nil {
				t.Fatal(err)
			}
			env.app.Catalog = wrapped
			env.catalog.addOverride = func(body, detail Object) (Object, error) {
				if !exactContractNumber(body["CompanyId"], 7) {
					t.Error("missing customer")
				}
				doc := Object{"Ord": 48, "HTId": body["HTId"], "HTID": body["HTId"], "CompanyName": body["CompanyName"], "CompanyId": 7}
				switch mode {
				case "null":
					doc = nil
				case "wrongID":
					doc["CompanyId"] = 8
				case "wrongNumber":
					doc["HTID"] = "wrong"
				}
				return Object{"Code": 200, "Data": doc}, nil
			}
			env.catalog.detailOverride = func(doc Object) Object {
				reads.Add(1)
				doc["ord"], doc["CurSp"] = 48, ""
				delete(doc, "Ord")
				if mode == "missing" {
					delete(doc, "FkDays")
				}
				if mode == "pending" {
					doc["SpStatus"] = "待审批"
				}
				return doc
			}
			input, err := env.preparedInput(shippingOwner(), shippingOrderInput(nil, "delivery"))
			if err != nil {
				t.Fatal(err)
			}
			if mode != "direct" {
				if _, err = env.app.createOrder(t.Context(), shippingOwner(), input, false); err != nil {
					t.Fatal(err)
				}
			}
			revision := int64(0)
			rev := &revision
			if mode == "approved" {
				rev = nil
				if _, err = env.db.Exec(`UPDATE orders SET state='approved';INSERT INTO order_events(order_id,actor,action,created_at) VALUES(?,'finance','approved',?)`, input.RequestID, Timestamp()); err != nil {
					t.Fatal(err)
				}
			}
			success := mode == "ordinary" || mode == "direct" || mode == "approved" || mode == "submission" || mode == "disabled"
			for round := range 2 {
				if round == 1 {
					if err = env.db.Close(); err != nil {
						t.Fatal(err)
					}
					env.db, err = OpenDB(env.dbPath)
					if err != nil {
						t.Fatal(err)
					}
					defer env.db.Close()
					env.app.DB = env.db
				}
				if mode == "direct" {
					_, err = env.app.createOrder(t.Context(), shippingOwner(), input, true)
				} else {
					_, err = env.contract.Submit(t.Context(), shippingFinance(), input.RequestID, rev)
				}
				var linked, approved, rebates, writes int
				if queryErr := env.db.QueryRow(`SELECT (SELECT count(*) FROM contract_exports WHERE zhibang_id IS NOT NULL),(SELECT count(*) FROM order_events WHERE action='approved'),(SELECT count(*) FROM rebate_entries),(SELECT count(*) FROM contract_write_ledger WHERE kind!='add')`).Scan(&linked, &approved, &rebates, &writes); queryErr != nil {
					t.Fatal(queryErr)
				}
				env.catalog.mu.Lock()
				adds := len(env.catalog.added)
				env.catalog.mu.Unlock()
				t.Logf("round=%d caps/add/reads/otherWrites/link/approved/rebate=%d/%d/%d/%d/%d/%d/%d err=%v", round, requests.Load(), adds, reads.Load(), writes, linked, approved, rebates, err)
				sent := success || mode == "null" || mode == "wrongID" || mode == "wrongNumber" || mode == "missing" || mode == "pending"
				if (err == nil) != success || adds != int(boolInt(sent)) || writes != 0 || linked != int(boolInt(success)) || approved != linked || rebates != linked || success && reads.Load() != 2 {
					t.Fatal("unexpected effect")
				}
			}
		})
	}
}
