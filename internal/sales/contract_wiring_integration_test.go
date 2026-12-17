package sales

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type wiringHTTPCatalog struct {
	*shippingCatalogStub
	reader *catalogService
}

func (catalog *wiringHTTPCatalog) ReadEnvelope(ctx context.Context, endpoint ContractEndpoint, request ContractEnvelopeRequest) (Wire, error) {
	return catalog.reader.ReadEnvelope(ctx, endpoint, request)
}

type wiringSplitPolicy struct {
	shippingPolicyStub
}

func (wiringSplitPolicy) Resolve(_ context.Context, _ *sql.Tx, _ int64, _ string, refs []PolicyRef, _ string) (Policies, error) {
	policies := Policies{
		Rebates: make([]map[int64]RebateHit, len(refs)),
		Gifts:   make([][]GiftHit, len(refs)),
		Remarks: map[int64]string{},
	}
	if len(refs) > 0 {
		policies.Gifts[0] = []GiftHit{{
			RuleID:        1,
			BuyQuantity:   1,
			GiftProductID: 1,
			GiftQuantity:  2,
			Uses:          1,
			Label:         "买赠拆分",
			Source:        "customer_product",
			Split: []GiftSplit{
				{Quantity: 2, BusinessType: "赠送"},
				{Quantity: 1, BusinessType: "促销"},
			},
		}}
	}
	return policies, nil
}

type wiringRealHTTPEnv struct {
	t        *testing.T
	db       *sql.DB
	dbPath   string
	app      *App
	contract *contractService
	catalog  *shippingCatalogStub
	bridge   *shippingFakeBridge
	ship     *shippingClient
	server   *httptest.Server
}

func newWiringRealHTTPEnv(t *testing.T, simulated bool, fields Object, policy PolicyService) *wiringRealHTTPEnv {
	return wiringHTTPWithCapabilities(t, simulated, fields, policy, nil)
}

func wiringHTTPWithCapabilities(t *testing.T, simulated bool, fields Object, policy PolicyService, capabilities http.HandlerFunc) *wiringRealHTTPEnv {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "wiring.sqlite")
	db, err := OpenDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	bridge := &shippingFakeBridge{
		t:                t,
		addresses:        map[string][]shippingAddressEntry{"7": {shippingAddressFixture()}},
		contractCustomer: "7",
		readEnabled:      true,
		writeEnabled:     true,
	}
	catalogStub := &shippingCatalogStub{bridge: bridge, customerID: 7, remote: "48"}
	catalogStub.onAdd = func(body Object) {
		if _, exists := catalogStub.contract["CompanyId"]; !exists {
			catalogStub.contract["CompanyId"] = json.Number("7")
		}
		for _, row := range Objects(catalogStub.contract["contractlist"]) {
			row[contractBusiness] = ""
			row[contractDiscount] = ""
			if fields["logistics_company"] == "sysIcusIInheritIdIidI4023" {
				delete(row, "!B__SysCusmf_4023")
				row["sysIcusIInheritIdIidI4023"] = ""
			}
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		path := req.URL.Path
		if path == "/v1/contracts/capabilities" && capabilities != nil {
			capabilities(writer, req)
			return
		}
		if path == "/healthz" ||
			(strings.HasPrefix(path, "/v1/customers/") && strings.HasSuffix(path, "/shipping-addresses")) ||
			(strings.HasPrefix(path, "/v1/contracts/") && strings.HasSuffix(path, "/shipping-address")) {
			bridge.serveHTTP(writer, req)
			return
		}
		var body Object
		if req.Body != nil && req.Method != http.MethodGet {
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				http.Error(writer, err.Error(), http.StatusBadRequest)
				return
			}
		}
		doc, err := catalogStub.Bridge(req.Context(), req.Method, path, req.Header.Get("ZBAPI-Token"), body)
		if (path == contractAddPath || strings.HasSuffix(path, "/detail-fields")) && strings.Contains(jsonText(body), contractBase) {
			t.Error("不应发送 4637")
		}
		if err != nil {
			http.Error(writer, err.Error(), http.StatusInternalServerError)
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		fmt.Fprint(writer, jsonText(doc))
	}))
	t.Cleanup(server.Close)
	bridge.server = server

	contract := contractTestService(t)
	contract.headers["recipient"] = "DeliveryRecipient"
	contract.headers["recipient_phone"] = "DeliveryPhone"
	contract.fields = fields
	if simulated {
		contract.simulatedCapabilities = &ContractCapabilityProfile{
			AddCompanyIDSupported:       true,
			Instance:                    contract.claimInstance(),
			ProtocolVersion:             2,
			AttributionMode:             AttributionReceiptOrd,
			AttributionProofRef:         "sim:receipt_ord",
			ApprovalReadVerified:        true,
			ProtectedReadMapping:        simulatedReadMapping(contract),
			EvidenceSource:              "sim:exclusive",
			ExclusiveDetailWriteProof:   true,
			ExclusiveShippingWriteProof: true,
			ShippingProtocolAvailable:   true,
			RequiredSplitMappingsReady:  true,
		}
	}
	reader := &catalogService{client: server.Client(), origin: server.URL}
	reader.switchSource(server.URL)
	wrapped := &wiringHTTPCatalog{shippingCatalogStub: catalogStub, reader: reader}
	app := &App{
		Mode:     "zhibang",
		DB:       db,
		Prefix:   "SO-",
		Catalog:  wrapped,
		Contract: contract,
		Policy:   policy,
		Settings: map[string]string{
			"ZHIBANG_URL":                  server.URL,
			"ZHIBANG_BRIDGE_TOKEN":         "test-token",
			"ZHIBANG_CONTRACT_WRITE":       jsonText(Object{"detail_fields": fields}),
			"ZHIBANG_CATALOG_FIELDS":       `{"product_id":"ord","unit_id":"unitjb","unit_names":"units"}`,
			"ZHIBANG_CONTRACT_LIST_FIELDS": `{"number":"Htbh","customer":"Khmc","id":"Id"}`,
		},
	}
	reader.app = app
	ship := &shippingClient{isolatedWriteProof: simulatedShippingProof, app: app, base: server.URL, bearer: "test-token", client: server.Client(), timeout: 500 * time.Millisecond}
	app.Shipping = ship
	contract.app = app
	t.Cleanup(func() { _ = db.Close() })
	return &wiringRealHTTPEnv{t: t, db: db, dbPath: dbPath, app: app, contract: contract, catalog: catalogStub, bridge: bridge, ship: ship, server: server}
}

func (env *wiringRealHTTPEnv) preparedInput(user Identity, input orderInput) (orderInput, error) {
	snapshot, err := env.app.calculate(env.t.Context(), user, input, false, nil)
	if err != nil {
		return input, err
	}
	input.Expected = viewerSnapshot(snapshot, user)
	return input, nil
}

func TestWiringUnboundHTTPReceipt(t *testing.T) {
	for _, mode := range []string{"default", "null", "absent"} {
		t.Run(mode, func(t *testing.T) {
			env := newWiringRealHTTPEnv(t, mode != "default", Object{"business_type": contractBusiness, "logistics_company": "!B__SysCusmf_4023"}, shippingPolicyStub{})
			env.catalog.addOverride = func(body, detail Object) (Object, error) {
				reply := Object{"Code": 200}
				if mode != "absent" {
					reply["Data"] = nil
				}
				return reply, nil
			}
			input, err := env.preparedInput(shippingOwner(), shippingOrderInput(shippingSelectionFixture(), "delivery"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err = env.app.createOrder(t.Context(), shippingOwner(), input, false); err != nil {
				t.Fatal(err)
			}
			id := input.RequestID
			order, err := ReadOrder(t.Context(), env.db, id, shippingFinance())
			if err != nil {
				t.Fatal(err)
			}
			lookup := func(status ContractLookupStatus) {
				result, _, err := env.contract.LookupContractEnvelope(t.Context(), shippingFinance().Token, id, Str(order["number"]), Str(Obj(order["snapshot"])["zhibang_name"]))
				if err != nil || result.Status != status {
					t.Fatalf("lookup %s want %s err=%v", result.Status, status, err)
				}
			}
			want := 0
			if mode != "default" {
				want = 1
				lookup(LookupNotFound)
			}
			for round := 0; round < 3; round++ {
				revision := int64(0)
				_, err = env.contract.Submit(t.Context(), shippingFinance(), id, &revision)
				if contractStatus(err) != 409 {
					t.Fatalf("round %d err=%v", round, err)
				}
				if round == 0 && want == 1 {
					lookup(LookupUniqueMatch)
				}
				var state string
				var linked, approved, rebates, claims, writes int
				err = env.app.DB.QueryRow(`SELECT state,(SELECT count(*) FROM contract_exports WHERE zhibang_id IS NOT NULL),
					(SELECT count(*) FROM order_events WHERE action='approved'),(SELECT count(*) FROM rebate_entries),
					(SELECT count(*) FROM contract_claims),(SELECT count(*) FROM contract_write_ledger) FROM orders WHERE id=?`, id).Scan(&state, &linked, &approved, &rebates, &claims, &writes)
				_, _, gets, puts, saves := env.bridge.counts()
				env.catalog.mu.Lock()
				adds := len(env.catalog.added)
				env.catalog.mu.Unlock()
				t.Logf("round=%d state=%s claims/ledger/add/get/put/save/link/approve/rebate=%d/%d/%d/%d/%d/%d/%d/%d/%d", round, state, claims, writes, adds, gets, puts, saves, linked, approved, rebates)
				if err != nil || state != "pending" || claims != want || writes != want || adds != want || gets+puts+saves+linked+approved+rebates != 0 {
					t.Fatal("unbound receipt advanced", err)
				}
				if round < 2 {
					if err = env.app.DB.Close(); err != nil {
						t.Fatal(err)
					}
					db, openErr := OpenDB(env.dbPath)
					if openErr != nil {
						t.Fatal(openErr)
					}
					t.Cleanup(func() { _ = db.Close() })
					env.app.DB = db
					service := *env.contract
					env.app.Contract = &service
					env.contract = &service
				}
			}
		})
	}
}

func TestWiringCompanyBinding(t *testing.T) {
	for _, mode := range strings.Fields("default match receiptMissing receiptWrong detailMissing detailWrong") {
		t.Run(mode, func(t *testing.T) {
			env := newWiringRealHTTPEnv(t, mode != "default", Object{"business_type": contractBusiness, "logistics_company": "sysIcusIInheritIdIidI4023"}, shippingPolicyStub{})
			input, err := env.preparedInput(shippingOwner(), shippingOrderInput(shippingSelectionFixture(), "delivery"))
			if err != nil {
				t.Fatal(err)
			}
			created, err := env.app.createOrder(t.Context(), shippingOwner(), input, false)
			if err != nil {
				t.Fatal(err)
			}
			id := Str(Obj(created["order"])["id"])
			order, err := ReadOrder(t.Context(), env.db, id, shippingFinance())
			if err != nil {
				t.Fatal(err)
			}
			payload, err := env.contract.payload(t.Context(), order)
			if err != nil {
				t.Fatal(err)
			}
			build := func() (FrozenIntent, ContractEnvelopeRequest, error) {
				return env.contract.buildFrozenIntent(t.Context(), order, payload, ContractEntryFinanceApprove, 1, 0)
			}
			intent, req, err := build()
			if err != nil {
				t.Fatal(err)
			}
			var doc Object
			if err = Decode(req.RawBody, &doc); err != nil {
				t.Fatal(err)
			}
			if mode == "default" {
				profile := env.contract.capabilityProfileFor(t.Context(), intent)
				decision := EvaluateContractPreflight(profile, intent)
				t.Logf("default protocol=%v exclusive=%v blockers=%v", profile.ShippingProtocolAvailable, profile.ExclusiveShippingWriteProof, decision.BlockerCodes)
				if doc["CompanyId"] != nil || decision.Allowed || !profile.ShippingProtocolAvailable || profile.ExclusiveShippingWriteProof || !slices.Contains(decision.BlockerCodes, "shipping_write_unprotected") || slices.Contains(decision.BlockerCodes, "shipping_protocol_unavailable") {
					t.Fatal(decision)
				}
				return
			}
			if doc["CompanyId"] != json.Number("7") || intent.AddRequestDigest != contractSHA256Hex(req.RawBody) || payload["CompanyId"] != nil {
				t.Fatalf("unexpected company or digest %T %v", doc["CompanyId"], doc["CompanyId"])
			}
			snapshot := Obj(order["snapshot"])
			snapshot["zhibang_customer_id"] = "81"
			other, otherReq, err := build()
			if err != nil || Decode(otherReq.RawBody, &doc) != nil || doc["CompanyId"] != json.Number("81") || other.Customer.LocalCustomerID != 7 || other.AddRequestDigest == intent.AddRequestDigest || other.PayloadDigest == intent.PayloadDigest {
				t.Fatalf("customer digest did not follow remote ID: %v", err)
			}
			delete(snapshot, "zhibang_customer_id")
			if _, _, err = build(); err == nil {
				t.Fatal("local ID inferred")
			}
			env.catalog.addOverride = func(body, detail Object) (Object, error) {
				if Int(body["CompanyId"]) != 7 {
					t.Errorf("unexpected CompanyId %v", body["CompanyId"])
				}
				if mode == "receiptMissing" {
					delete(detail, "CompanyId")
				}
				if mode == "receiptWrong" {
					detail["CompanyId"] = 8
				}
				return Object{"Code": 200, "Data": detail}, nil
			}
			env.catalog.detailOverride = func(detail Object) Object {
				if mode == "detailMissing" {
					delete(detail, "CompanyId")
				}
				if mode == "detailWrong" {
					detail["CompanyId"] = 8
				}
				return detail
			}
			for round := range 2 {
				revision := int64(0)
				_, err = env.contract.Submit(t.Context(), shippingFinance(), id, &revision)
				_, _, gets, puts, saves := env.bridge.counts()
				var links, approvals, rebates int
				if dbErr := env.db.QueryRow(`SELECT (SELECT count(*) FROM contract_exports WHERE zhibang_id IS NOT NULL),(SELECT count(*) FROM order_events WHERE action='approved'),(SELECT count(*) FROM rebate_entries)`).Scan(&links, &approvals, &rebates); dbErr != nil {
					t.Fatal(dbErr)
				}
				want := 0
				if mode == "match" {
					want = 1
				}
				t.Logf("customer %s %d add/get/put/save/link/approve/rebate=%d/%d/%d/%d/%d/%d/%d err=%v", mode, round, len(env.catalog.added), gets, puts, saves, links, approvals, rebates, err)
				if (err == nil) != (want == 1) || len(env.catalog.added) != 1 || gets != 4*want || puts != want || saves != want || links != want || approvals != want || rebates != want {
					t.Fatal("customer mismatch advanced or repeated")
				}
			}
		})
	}
}

func TestWiringRealHTTPSmoke(t *testing.T) {
	splitFields := Object{"business_type": contractBusiness, "discount_policy": contractDiscount}
	scenarios := []struct {
		name        string
		simulated   bool
		fields      Object
		policy      PolicyService
		selection   *shippingSelection
		wantAdd     int
		wantPut     int
		wantLinked  int
		wantApprove int
		wantRebate  int
	}{
		{"default_ordinary", false, Object{}, shippingPolicyStub{}, nil, 0, 0, 0, 0, 0},
		{"simulated_ordinary", true, Object{}, shippingPolicyStub{}, nil, 1, 0, 1, 1, 1},
		{"default_split", false, splitFields, wiringSplitPolicy{}, nil, 0, 0, 0, 0, 0},
		{"simulated_split", true, splitFields, wiringSplitPolicy{}, nil, 1, 0, 1, 1, 1},
		{"default_shipping", false, Object{"business_type": contractBusiness, "logistics_company": "!B__SysCusmf_4023"}, shippingPolicyStub{}, shippingSelectionFixture(), 0, 0, 0, 0, 0},
		{"simulated_shipping", true, Object{"business_type": contractBusiness, "logistics_company": "!B__SysCusmf_4023"}, shippingPolicyStub{}, shippingSelectionFixture(), 1, 1, 1, 1, 1},
	}
	for _, tc := range scenarios {
		t.Run(tc.name, func(t *testing.T) {
			env := newWiringRealHTTPEnv(t, tc.simulated, tc.fields, tc.policy)
			prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(tc.selection, "delivery"))
			if err != nil {
				t.Fatalf("prepare input: %v", err)
			}
			created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
			if err != nil {
				t.Fatalf("create order: %v", err)
			}
			orderID := Str(Obj(created["order"])["id"])
			rev := int64(0)
			_, submitErr := env.contract.Submit(t.Context(), shippingFinance(), orderID, &rev)
			var state string
			var linked, events, rebates int
			if queryErr := env.db.QueryRow(`SELECT state,
				(select count(*) from contract_exports where order_id=? and zhibang_id is not null),
				(select count(*) from order_events where order_id=? and action='approved'),
				(select count(*) from rebate_entries where order_id=?) FROM orders WHERE id=?`,
				orderID, orderID, orderID, orderID).Scan(&state, &linked, &events, &rebates); queryErr != nil {
				t.Fatalf("query state: %v", queryErr)
			}
			_, _, _, puts, _ := env.bridge.counts()
			t.Logf("OBS %s adds=%d puts=%d linked=%d events=%d rebates=%d state=%s err=%v",
				tc.name, len(env.catalog.added), puts, linked, events, rebates, state, submitErr)
			if tc.simulated {
				if submitErr != nil {
					t.Fatalf("simulated positive control failed: %v (state=%s adds=%d linked=%d events=%d rebates=%d)",
						submitErr, state, len(env.catalog.added), linked, events, rebates)
				}
				if len(env.catalog.added) != tc.wantAdd || puts != tc.wantPut || linked != tc.wantLinked || events != tc.wantApprove || rebates != tc.wantRebate || state != "approved" {
					t.Fatalf("simulated side effects mismatch: adds=%d puts=%d linked=%d events=%d rebates=%d state=%s",
						len(env.catalog.added), puts, linked, events, rebates, state)
				}
				if tc.name == "simulated_split" {
					rows := Objects(env.catalog.contract["contractlist"])
					if len(rows) != 3 {
						t.Fatalf("split rows=%d want 3 (1 normal + 2 rule_gift)", len(rows))
					}
					for i, row := range rows {
						if Str(row[contractBusiness]) == "" {
							t.Fatalf("split row %d 4102 not patched: %v", i, row)
						}
						if i > 0 && Str(row[contractDiscount]) != "买赠拆分" {
							t.Fatalf("split row %d 4089=%q want 买赠拆分", i, Str(row[contractDiscount]))
						}
					}
				}
				if tc.name == "simulated_shipping" {
					var shipStatus string
					if err := env.db.QueryRow("SELECT status FROM contract_shipping_progress WHERE order_id=?", orderID).Scan(&shipStatus); err != nil || shipStatus != "verified" {
						t.Fatalf("shipping status=%q err=%v want verified", shipStatus, err)
					}
				}
			} else {
				if submitErr == nil {
					t.Fatalf("default fail-closed must be blocked, got success state=%s adds=%d", state, len(env.catalog.added))
				}
				if contractStatus(submitErr) != 409 {
					t.Fatalf("default fail-closed status=%d want 409 err=%v", contractStatus(submitErr), submitErr)
				}
				if len(env.catalog.added) != 0 || puts != 0 || linked != 0 || events != 0 || rebates != 0 || state != "pending" {
					t.Fatalf("default blocked attempt had side effects: adds=%d puts=%d linked=%d events=%d rebates=%d state=%s",
						len(env.catalog.added), puts, linked, events, rebates, state)
				}
				var claims int
				if err := env.db.QueryRow("SELECT count(*) FROM contract_claims WHERE order_id=?", orderID).Scan(&claims); err != nil || claims != 0 {
					t.Fatalf("default blocked attempt created claim: count=%d err=%v", claims, err)
				}
			}
		})
	}
}

func TestWiringSelectedLogistics(t *testing.T) {
	const key = "sysIcusIInheritIdIidI4023"
	for _, mode := range strings.Fields("mixed missingCompany badMapping missingKey missingRow manual wrong blank skipped failed late pending unsaved priorAlias lateAlias aliasOnly aliasEqual notesString notesObjects notesMixed notesNull") {
		t.Run(mode, func(t *testing.T) {
			fields := Object{"business_type": contractBusiness, "discount_policy": contractDiscount, "logistics_company": key}
			if mode == "badMapping" {
				fields["logistics_company"] = "other"
			}
			env := newWiringRealHTTPEnv(t, true, fields, wiringSplitPolicy{})
			input := shippingOrderInput(shippingSelectionFixture(), "delivery")
			if mode == "missingCompany" {
				input.Company = nil
			}
			input, err := env.preparedInput(shippingOwner(), input)
			if err != nil {
				t.Fatal(err)
			}
			created, err := env.app.createOrder(t.Context(), shippingOwner(), input, false)
			if err != nil {
				t.Fatal(err)
			}
			id := Str(Obj(created["order"])["id"])
			details, patches := 0, 0
			env.catalog.onPatch = func() {
				patches++
				if mode == "unsaved" || mode == "pending" {
					for _, row := range Objects(env.catalog.contract["contractlist"]) {
						row[key] = ""
					}
				}
			}
			if mode == "pending" {
				env.catalog.patchReport = Object{"ok": true, "report": Object{"saved": true, "notes": []any{"修改待审批，请手选审批人"}}}
			}
			if mode == "skipped" || mode == "failed" {
				env.catalog.patchReport = Object{"ok": true, "report": Object{"saved": mode != "failed", "notes": []any{"4023 skipped"}}}
			}
			if notes, exists := map[string]any{"notesString": "修改待审批", "notesObjects": []any{Object{"message": "待审批"}}, "notesMixed": []any{"", Object{"message": "待审批"}}, "notesNull": nil}[mode]; exists {
				env.catalog.patchReport = Object{"ok": true, "report": Object{"saved": true, "notes": notes}}
			}
			env.catalog.detailOverride = func(detail Object) Object {
				details++
				rows := Objects(detail["contractlist"])
				if len(rows) != 3 {
					t.Errorf("expected ordinary and two gift rows, got %d", len(rows))
					return detail
				}
				if details == 1 && mode == "manual" {
					rows[2][key] = "人工物流"
				}
				switch mode {
				case "priorAlias":
					rows[1]["!B__SysCusmf_4023"] = "人工物流"
				case "lateAlias":
					if details == 3 {
						rows[1]["!B__SysCusmf_4023"] = "人工物流"
					}
				case "aliasOnly":
					delete(rows[1], key)
					rows[1]["!B__SysCusmf_4023"] = ""
				case "aliasEqual":
					rows[1]["!B__SysCusmf_4023"] = rows[1][key]
				}
				if details == 3 {
					switch mode {
					case "missingKey":
						delete(rows[2], key)
					case "missingRow":
						detail["contractlist"] = rows[:2]
					case "wrong":
						rows[1][key] = "其他物流"
					case "blank":
						rows[0][key] = ""
					}
				}
				if details == 4 && mode == "late" {
					rows[1][key] = "临时变更"
				}
				return detail
			}
			env.bridge.beforePut = func() {
				env.catalog.mu.Lock()
				defer env.catalog.mu.Unlock()
				if details != 4 || patches != 1 {
					t.Errorf("PUT before verification: reads=%d patches=%d", details, patches)
				}
				for _, row := range Objects(env.catalog.contract["contractlist"]) {
					if row[key] != "合成物流" {
						t.Errorf("unverified row %v", row["Id"])
					}
				}
			}
			for round := range 3 {
				if round > 0 {
					if err = env.app.DB.Close(); err != nil {
						t.Fatal(err)
					}
					db, openErr := OpenDB(env.dbPath)
					if openErr != nil {
						t.Fatal(openErr)
					}
					t.Cleanup(func() { _ = db.Close() })
					env.app.DB = db
					service := *env.contract
					env.app.Contract, env.contract = &service, &service
				}
				rev := int64(0)
				_, submitErr := env.contract.Submit(t.Context(), shippingFinance(), id, &rev)
				_, _, gets, puts, saves := env.bridge.counts()
				var links, events, rebates int
				if err := env.app.DB.QueryRow(`SELECT (SELECT count(*) FROM contract_exports WHERE order_id=? AND zhibang_id IS NOT NULL),(SELECT count(*) FROM order_events WHERE order_id=? AND action='approved'),(SELECT count(*) FROM rebate_entries WHERE order_id=?)`, id, id, id).Scan(&links, &events, &rebates); err != nil {
					t.Fatal(err)
				}
				env.catalog.mu.Lock()
				adds, writes, reads := len(env.catalog.added), patches, details
				env.catalog.mu.Unlock()
				t.Logf("LOGISTICS %s round=%d add/detail/patch/get/put/save/link/approve/rebate=%d/%d/%d/%d/%d/%d/%d/%d/%d err=%v", mode, round, adds, reads, writes, gets, puts, saves, links, events, rebates, submitErr)
				wantAdd, wantPatch, wantSuccess := 1, 1, 0
				switch mode {
				case "mixed", "aliasEqual":
					wantSuccess = 1
				case "missingCompany", "badMapping":
					wantAdd, wantPatch = 0, 0
				case "manual", "priorAlias", "aliasOnly":
					wantPatch = 0
				}
				if (submitErr == nil) != (wantSuccess == 1) || adds != wantAdd || writes != wantPatch || puts != wantSuccess || saves != wantSuccess || links != wantSuccess || events != wantSuccess || rebates != wantSuccess {
					t.Fatal("unexpected logistics side effects")
				}
			}
		})
	}
}

func TestWiringApprovalOverlap(t *testing.T) {
	for _, phase := range []string{"detail", "shipping"} {
		t.Run(phase, func(t *testing.T) { checkApprovalOverlap(t, phase) })
	}
}

func checkApprovalOverlap(t *testing.T, phase string) {
	env := newShippingTestEnv(t)
	id := shippingPreparedPending(t, env)
	env.ship.timeout = 15 * time.Second
	arrived, release := make(chan struct{}), make(chan struct{})
	patches := 0
	env.catalog.onPatch = func() {
		patches++
		if phase == "detail" && patches == 1 {
			close(arrived)
			<-release
		}
	}
	if phase == "shipping" {
		env.bridge.beforePut = func() { close(arrived); <-release }
	}
	approve := func() error {
		_, err := env.app.transition(t.Context(), shippingFinance(), id, "approve")
		return err
	}
	first := make(chan error, 1)
	go func() { first <- approve() }()
	select {
	case <-arrived:
	case err := <-first:
		t.Fatalf("stopped before PUT: %v", err)
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("no PUT")
	}
	for index := range 3 {
		err := approve()
		status, _ := shippingAPIErrorStatus(err)
		t.Logf("overlap %d status=%d err=%v", index, status, err)
		if status != 409 {
			t.Errorf("in-flight approval returned %v", err)
		}
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := approve(); err != nil {
			t.Fatal(err)
		}
	}
	_, _, gets, puts, saves := env.bridge.counts()
	_, links, approved := shippingPendingOrderState(t, env, id)
	_, rebates := shippingContractEvents(t, env, id)
	t.Logf("after 1 owner + 3 overlaps + 3 replays: add/get/put/save/link/approve/rebate=%d/%d/%d/%d/%d/%d/%d", len(env.catalog.added), gets, puts, saves, links, approved, rebates)
	if len(env.catalog.added) != 1 || patches != 1 || gets != 4 || puts != 1 || saves != 1 || links != 1 || approved != 1 || rebates != 1 {
		t.Fatal("repeated effects")
	}
}

func TestWiringInvalidNotesWithoutSelection(t *testing.T) {
	env := newShippingTestEnv(t)
	id := shippingCreateOrder(t, env, false, "delivery")
	patches := 0
	env.catalog.onPatch = func() { patches++ }
	env.catalog.patchReport = Object{"ok": true, "report": Object{"saved": true, "notes": []any{"提示", Object{"message": "审批中"}}}}
	for round := range 3 {
		_, err := shippingFinanceApprove(env, id)
		requirePendingShipping(t, env, id, err, 409)
		if got := readSevenCounts(t, env, id, patches).String(); got != "1100000" {
			t.Fatalf("round %d malformed receipt advanced: %s", round, got)
		}
		if round < 2 {
			env = env.restart()
		}
	}
}
