//go:build contractloopback

package sales

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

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
