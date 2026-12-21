//go:build manualbridge

package sales

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

type afterAddPolicy struct{ shippingPolicyStub }

func (policy afterAddPolicy) Resolve(ctx context.Context, tx *sql.Tx, customer int64, category string, refs []PolicyRef, day string) (Policies, error) {
	rules, err := policy.shippingPolicyStub.Resolve(ctx, tx, customer, category, refs, day)
	rules.Freight = map[freightUnit]int64{}
	rules.RebateNames = map[int64]string{1: "合成返利"}
	for index, ref := range refs {
		rules.Freight[freightUnit{ref.ProductID, 0}] = 150
		rules.Rebates[index] = map[int64]RebateHit{1: {PerUnitCents: new(int64(50)), UnitID: &ref.UnitID, Source: "customer"}}
	}
	return rules, err
}

func TestManualShippingDefaultBridge(t *testing.T) {
	root := os.Getenv("SALES_MANUAL_BRIDGE_FIXTURE")
	if root == "" {
		t.Fatal("请设置 SALES_MANUAL_BRIDGE_FIXTURE 指向独立的本地 Bridge 合成环境")
	}
	for _, mode := range []string{"direct", "finance", "direct-omit-4090", "finance-omit-4090"} {
		t.Run(mode, func(t *testing.T) {
			command := exec.Command("python3", "-B", "tools/shipping-loopback/manual_address.py", "./zhibang-bridge", "--serve")
			omit := strings.HasSuffix(mode, "-omit-4090")
			direct := strings.HasPrefix(mode, "direct")
			if omit {
				command.Args = append(command.Args, "--omit-4090")
			}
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
			path := filepath.Join(t.TempDir(), "manual.sqlite")
			db, err := OpenDB(path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			service := contractTestService(t)
			service.fields = Object{"business_type": contractBusiness, "discount_policy": contractDiscount, "logistics_company": "sysIcusIInheritIdIidI4023", "freight_total": freightTotalKey}
			service.write["detail_fields"] = service.fields
			service.fields["freight_unit"], service.fields["rebate_unit"], service.fields["rebate_total"] = freightUnitKey, rebateUnitKey, rebateTotalKey
			service.columns = Object{"number": "htbh", "customer": "CompanyName", "id": "ord"}
			app := &App{DB: db, Mode: "zhibang", Prefix: "SO-" + UUID()[:6] + "-", Contract: service, Policy: shippingPolicyStub{}, Settings: map[string]string{"ZHIBANG_URL": Str(manifest["bridge"]), "ZHIBANG_BRIDGE_TOKEN": Str(manifest["token"]), "ZHIBANG_CONTRACT_WRITE": jsonText(service.write), "ZHIBANG_CATALOG_FIELDS": `{"customer_id":"customer_id","customer_name":"customer_name","product_id":"product_id","product_code":"product_code","product_name":"product_name","unit":"unit","price":"price","unit_id":"archive_unit_id","unit_names":"archive_units","unit_prices":"archive_unit_prices"}`}}
			service.app = app
			app.Policy = afterAddPolicy{}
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
				case strings.HasSuffix(req.URL.Path, "/shipping-address-submissions"):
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
			t.Logf("freight=%d rebate=%d amount=%d", Int(snapshot["freight_cents"]), Int(snapshot["rebate_cents"]), Int(snapshot["total_cents"]))
			view, err := app.createOrder(ctx, owner, input, direct)
			if !direct {
				if err != nil {
					t.Fatal("create", err)
				}
				view, err = app.transition(ctx, shippingFinance(), input.RequestID, "approve")
			}
			if omit {
				var reason string
				if err == nil || db.QueryRow(`SELECT conflict_reason FROM contract_claims WHERE order_id=?`, input.RequestID).Scan(&reason) != nil || reason != "freight_unconfirmed" {
					t.Fatalf("missing 4090 did not freeze: %s", reason)
				}
				if adds.Load() != 1 || details.Load() != 0 || reads.Load() != 0 || writes.Load() != 0 {
					t.Fatal("unexpected side effects without 4090")
				}
				return
			}
			if err != nil {
				t.Fatal(mode, err)
			}
			if adds.Load() != 1 || details.Load() != 1 || reads.Load() != 2 || writes.Load() != 1 || view["shipping_after_add"] != "verified" {
				t.Fatal("missing verified write")
			}
			ord := Str(Obj(view["order"])["zhibang_id"])
			verify := func(entry shippingAddressEntry) string {
				wire, err := service.ReadContractDetailEnvelope(ctx, owner.Token, input.RequestID, parsePositiveOrd(ord))
				if err != nil {
					t.Fatal(err)
				}
				data := Obj(wire.Parsed["Data"])
				rows, _, _ := extractRowSlice(data)
				amount, _ := parseExactFixed(data["Money1"], 2)
				if len(rows) != 1 || amount != 27000 || rows[0][contractBusiness] != "正常" {
					t.Fatalf("unexpected detail count=%d amount=%d", len(rows), amount)
				}
				for key, want := range map[string]int64{freightUnitKey: 150, freightTotalKey: 450, rebateUnitKey: 50, rebateTotalKey: 150} {
					got, _ := parseExactFixed(rows[0][key], 2)
					if got != want {
						t.Fatalf("%s=%d want %d", key, got, want)
					}
				}
				address, err := app.shippingClient().contractShippingRaw(ctx, ord, "7")
				if err != nil || !shippingFiveEqual(address.Fields, shippingFieldsOf(entry)) {
					t.Fatal("address mismatch", err)
				}
				return storeHash(rows)
			}
			before := verify(entries[1])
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
			if before != verify(entries[0]) {
				t.Fatal("detail changed after replacement")
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			app.DB, err = OpenDB(path)
			if err != nil {
				t.Fatal(err)
			}
			defer app.DB.Close()
			if mode == "direct" {
				_, err = app.createOrder(ctx, owner, input, true)
			} else {
				_, err = service.Submit(ctx, shippingFinance(), input.RequestID, nil)
			}
			if err != nil {
				t.Fatal("restart", err)
			}
			var approvals, rebates, rebate int64
			if err := app.DB.QueryRow(`SELECT (SELECT count(*) FROM order_events WHERE order_id=? AND action='approved'),count(*),sum(amount_cents) FROM rebate_entries WHERE order_id=?`, input.RequestID, input.RequestID).Scan(&approvals, &rebates, &rebate); err != nil || approvals != 1 || rebates != 1 || rebate != 150 {
				t.Fatal("approval or rebate mismatch", err)
			}
			if err := service.updateAttachedShipping(ctx, owner, input.RequestID, change, false, Object{}); err == nil || writes.Load() != 2 || adds.Load() != 1 || details.Load() != 1 {
				t.Fatal("replayed stale change")
			}
		})
	}
}
