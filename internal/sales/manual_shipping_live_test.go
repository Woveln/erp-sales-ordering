package sales

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestManualShippingDefaultBridge(t *testing.T) {
	root := os.Getenv("SALES_MANUAL_BRIDGE_FIXTURE")
	if root == "" {
		t.Skip("需要独立的本地 Bridge 合成环境")
	}
	for _, mode := range []string{"direct", "finance"} {
		t.Run(mode, func(t *testing.T) {
			command := exec.Command("python3", "-B", "tools/shipping-loopback/manual_address.py", "./zhibang-bridge", "--serve")
			command.Dir = root
			output, err := command.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err = command.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { command.Process.Signal(os.Interrupt); command.Wait() }()
			var manifest Object
			if json.NewDecoder(output).Decode(&manifest) != nil || !shippingLoopbackBase(Str(manifest["bridge"])) {
				t.Fatal("invalid local fixture")
			}
			db, err := OpenDB(filepath.Join(t.TempDir(), "manual.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			service := contractTestService(t)
			service.fields = Object{"business_type": contractBusiness, "discount_policy": contractDiscount, "logistics_company": "sysIcusIInheritIdIidI4023", "freight_total": freightTotalKey}
			service.write["detail_fields"] = service.fields
			service.columns = Object{"number": "htbh", "customer": "CompanyName", "id": "ord"}
			app := &App{DB: db, Mode: "zhibang", Prefix: "SO-" + UUID()[:6] + "-", Contract: service, Policy: shippingPolicyStub{}, Settings: map[string]string{"ZHIBANG_URL": Str(manifest["bridge"]), "ZHIBANG_BRIDGE_TOKEN": Str(manifest["token"]), "ZHIBANG_CONTRACT_WRITE": jsonText(service.write), "ZHIBANG_CATALOG_FIELDS": `{"customer_id":"customer_id","customer_name":"customer_name","product_id":"product_id","product_code":"product_code","product_name":"product_name","unit":"unit","price":"price","unit_id":"archive_unit_id","unit_names":"archive_units","unit_prices":"archive_unit_prices"}`}}
			service.app = app
			if err = RegisterCatalog(app, Routes{}); err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			client := app.Catalog.(*catalogService).client
			transport := client.Transport
			var adds, reads, writes, details atomic.Int32
			client.Transport = lanTransport(func(req *http.Request) (*http.Response, error) {
				switch {
				case strings.HasSuffix(req.URL.Path, "/contract/add"):
					adds.Add(1)
				case strings.HasSuffix(req.URL.Path, "/shipping-address"):
					reads.Add(1)
				case strings.HasSuffix(req.URL.Path, "/shipping-address/manual"):
					writes.Add(1)
				case strings.HasSuffix(req.URL.Path, "/detail-fields"):
					details.Add(1)
				}
				return transport.RoundTrip(req)
			})
			defer func() {
				t.Logf("adds=%d detail=%d reads=%d writes=%d", adds.Load(), details.Load(), reads.Load(), writes.Load())
			}()
			entries, err := app.shippingClient().addresses(ctx, "7")
			if err != nil || len(entries) != 2 {
				t.Fatal("list", err)
			}
			input := shippingOrderInput(&shippingSelection{AddressID: entries[1].AddressID, AddressVersion: entries[1].AddressVersion}, "delivery")
			input.Company = shippingText("模拟物流")
			owner := shippingOwner()
			snapshot, err := app.calculate(ctx, owner, input, false, nil)
			if err != nil {
				t.Fatal("quote", err)
			}
			input.Expected = viewerSnapshot(snapshot, owner)
			view, err := app.createOrder(ctx, owner, input, mode == "direct")
			if err != nil {
				t.Fatal("create", err)
			}
			if mode == "finance" {
				view, err = app.transition(ctx, shippingFinance(), input.RequestID, "approve")
				if err != nil {
					t.Fatal("approve", err)
				}
			}
			if adds.Load() != 1 || reads.Load() != 2 || writes.Load() != 1 || view["shipping_after_add"] != "verified" {
				t.Fatal("missing verified write")
			}
			current := Object{}
			if err := service.updateAttachedShipping(ctx, owner, input.RequestID, nil, false, current); err != nil || current["has_existing"] != true {
				t.Fatal("read after attach", err)
			}
			replace := true
			change := &manualShippingInput{
				Confirmation: Str(current["confirmation_id"]), Revision: Str(current["address_revision"]),
				ContractVersion: Str(current["contract_version"]), Replace: &replace,
				AddressID: entries[0].AddressID, AddressVersion: entries[0].AddressVersion,
			}
			changed := Object{}
			if err := service.updateAttachedShipping(ctx, owner, input.RequestID, change, false, changed); err != nil || changed["verified"] != true {
				t.Fatal("replace", err)
			}
			if err := service.updateAttachedShipping(ctx, owner, input.RequestID, change, false, Object{}); err == nil || writes.Load() != 2 || adds.Load() != 1 {
				t.Fatal("replayed stale change")
			}
		})
	}
}
