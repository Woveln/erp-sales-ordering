package sales

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestOrdinaryDoubleReadPatch(t *testing.T) {
	for _, mode := range []string{"uncached", "cached", "receipt_cached", "final_duplicate", "final_customer_drift"} {
		t.Run(mode, func(t *testing.T) { testOrdinaryDoubleReadPatch(t, mode) })
	}
}

func TestCrossCheckCacheIdentity(t *testing.T) {
	intent := makePureTestIntent(makePureTestTable(nil), nil, 0, 88)
	intent.AddRequestDigest = storeHash("request")
	key := crossCheckCacheKeyFor(intent, 111)
	for _, field := range []string{"instance", "order", "number", "request", "local_customer", "remote_customer", "customer_name"} {
		t.Run(field, func(t *testing.T) {
			changed := intent
			switch field {
			case "instance":
				changed.Instance += "-other"
			case "order":
				changed.OrderID += "-other"
			case "number":
				changed.OrderNumber += "-other"
			case "request":
				changed.AddRequestDigest = storeHash("other")
			case "local_customer":
				changed.Customer.LocalCustomerID++
			case "remote_customer":
				changed.Customer.TrustedRemoteCustomerID++
			case "customer_name":
				changed.Customer.CustomerName += "-other"
			}
			if crossCheckCacheKeyFor(changed, 111) == key {
				t.Fatal("changed identity shared cache key")
			}
		})
	}
	if crossCheckCacheKeyFor(intent, 112) == key || crossCheckCacheFor(t.Context()) != nil {
		t.Fatal("cache scope")
	}
	first, second := withCrossCheckCache(t.Context()), withCrossCheckCache(t.Context())
	crossCheckCacheFor(first).proofs[key] = &contractLookupProof{Ord: 111}
	if len(crossCheckCacheFor(second).proofs) != 0 {
		t.Fatal("proof leaked to another submit request")
	}
}

func testOrdinaryDoubleReadPatch(t *testing.T, mode string) {
	line := FrozenLineIntent{ProductID: 2139, Code: "001", UnitName: "件", ExpectedUnitID: 368, QuantityHundredths: 100, PriceCents: 5300, GrossCents: 5300, NetCents: 5300, TargetBusinessType: "正常"}
	promo := FrozenLineIntent{SnapshotIndex: 1, ProductID: 2140, Code: "002", UnitName: "件", ExpectedUnitID: 368, QuantityHundredths: 100, TargetBusinessType: "促销"}
	intent := makePureTestIntent(makePureTestTable(nil), []FrozenLineIntent{line, promo}, 5300, 88)
	intent.Customer.LocalCustomerID = 88
	intent.CrossCheck, intent.DetailProductOrd = true, true
	intent.ExpectedRemoteOrd, intent.CandidateOrd = 111, 111
	intent.AddRequestDigest = storeHash("request")
	var patches, globals, scopes, customers, details atomic.Int32
	var activeLists, maxActiveLists atomic.Int32
	var duplicate atomic.Bool
	var customerDrift atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		encoder := json.NewEncoder(writer)
		if strings.HasSuffix(request.URL.Path, "/contract/billlist.asp") {
			active := activeLists.Add(1)
			defer activeLists.Add(-1)
			for prior := maxActiveLists.Load(); active > prior && !maxActiveLists.CompareAndSwap(prior, active); prior = maxActiveLists.Load() {
			}
			time.Sleep(2 * time.Millisecond)
		}
		switch request.URL.Path {
		case contractDetailPath:
			details.Add(1)
			row := Object{"Id": 204, "Ord": 2139, "Order1": "001", "Unit": 368, "UnitName": "件", "num1": "1.00", "priceAfterTax": "53.00", "concessions": "0.00", "IsGift": "否", "money1": "53.000000000000", "moneyAfterTax": "53.000000000000", contractBusiness: ""}
			if patches.Load() > 0 {
				row[contractBusiness] = "正常"
			}
			for _, suffix := range protectedColumns {
				row["sysIcusIInheritIdIidI"+suffix] = ""
			}
			zero := maps.Clone(row)
			zero["Id"], zero["Ord"], zero["Order1"] = 205, 2140, "002"
			zero["priceAfterTax"], zero["priceAfterTaxPre"] = "0.00", "0.00"
			zero["money1"], zero["moneyAfterTax"] = "0.000000000000", "0.000000000000"
			if row[contractBusiness] != "" {
				zero[contractBusiness] = "促销"
			}
			doc := makeBaseDetailDoc([]Object{row, zero}, "53.00")
			delete(doc, "Ord")
			delete(doc, "CompanyName")
			doc["SpStatus"], doc["CurSp"], doc["FkDays"] = "无需审批", nil, ""
			encoder.Encode(Object{"Code": 200, "Msg": "", "Data": doc})
		case "/v1/contracts/111/detail-fields":
			patches.Add(1)
			encoder.Encode(Object{"ok": true, "report": Object{"saved": true, "notes": []string{}}})
		default:
			columns := []Object{{"id": "Htbh"}, {"id": "Khmc"}, {"id": "Id"}}
			values := []any{"SO-1", "客户", 111}
			if strings.HasSuffix(request.URL.Path, "/custom/list.asp") {
				customers.Add(1)
				remoteCustomerID := any(88)
				if customerDrift.Load() {
					remoteCustomerID = 89
				}
				values = []any{"", "客户", remoteCustomerID}
			} else if strings.HasSuffix(request.URL.Path, "/contract/billlist.asp") {
				var body Object
				json.NewDecoder(request.Body).Decode(&body)
				if strings.Contains(jsonText(body), `"tel"`) {
					scopes.Add(1)
				} else {
					globals.Add(1)
				}
			} else {
				t.Errorf("unexpected %s", request.URL.Path)
			}
			rows := []any{values}
			if duplicate.Load() && strings.HasSuffix(request.URL.Path, "/contract/billlist.asp") {
				rows = append(rows, []any{"SO-1", "客户", 112})
			}
			encoder.Encode(Object{"Code": 200, "header": Object{"status": 0}, "body": Object{"source": Object{"table": Object{"cols": columns, "rows": rows, "page": Object{"recordcount": len(rows)}}}}})
		}
	}))
	defer server.Close()
	reader := &catalogService{origin: server.URL, client: server.Client(), fields: map[string]string{"customer_id": "Id", "customer_name": "Khmc", "customer_detail_address": "Address"}}
	reader.switchSource(server.URL)
	app := &App{Mode: "zhibang", Catalog: reader, Settings: map[string]string{"ZHIBANG_URL": server.URL}}
	reader.app = app
	app.Shipping = &shippingClient{app: app, base: server.URL, client: server.Client()}
	service := contractTestService(t)
	service.app = app
	intent.Instance = service.claimInstance()
	ctx := t.Context()
	if mode != "uncached" {
		ctx = withCrossCheckCache(ctx)
	}
	if mode == "receipt_cached" {
		if proof, err := service.crossCheck(ctx, intent, -1); err != nil || !proof.valid(intent) {
			t.Fatalf("receipt proof: %v %v", proof, err)
		}
	}
	journal := storeJournal{ApprovalVersion: approvalVersion, Intent: intent}
	var history *contractHistoryState
	for _, stage := range []EvaluateStage{StageFirst, StagePrePatch, StagePostPatch, StagePreAddress, StageFinal} {
		if mode == "final_duplicate" && stage == StageFinal {
			duplicate.Store(true)
		}
		if mode == "final_customer_drift" && stage == StageFinal {
			customerDrift.Store(true)
		}
		_, obs, next, err := service.readVerifiedDetail(ctx, "", intent, stage, 111, history)
		if duplicate.Load() || customerDrift.Load() {
			if err != nil || !hasBlockerCode(obs, "contract_identity_mismatch") || obs.CanAttach {
				t.Fatalf("final ownership drift accepted: %v %+v", err, obs)
			}
			return
		}
		if err != nil || !obs.Identity.LookupProof.valid(intent) {
			t.Fatal(stage, err, obs.Blockers)
		}
		if len(obs.Blockers) != 0 || next.Frozen {
			t.Fatal(stage, obs.Blockers)
		}
		if message, fatal := journal.checkApproval(obs, &contractClaim{}); fatal || message != "" {
			t.Fatal(stage, message)
		}
		if stage != StageFirst {
			evidence := obs.Identity.Approval
			evidence.Days = `"0"`
			if _, fatal := journal.checkApproval(obs, &contractClaim{}); !fatal {
				t.Fatal(stage, "days drift")
			}
			evidence.Days = `""`
			for _, suffix := range protectedColumns {
				if suffix == "4103" && !protectedColumnMapped(intent, suffix) {
					continue
				}
				key := "sysIcusIInheritIdIidI" + suffix
				evidence.Cells[204][key] = "0"
				if _, fatal := journal.checkApproval(obs, &contractClaim{}); !fatal {
					t.Fatal(stage, key)
				}
				evidence.Cells[204][key] = `""`
			}
		}
		journal.Chain = append(journal.Chain, obs)
		if stage == StagePrePatch {
			plan := BuildDetailPatchRequest(intent, obs, &history.Prior)
			if plan.Skip || len(plan.Blockers) != 0 || plan.EffectiveSubset[204][contractBusiness] != "正常" || plan.EffectiveSubset[205][contractBusiness] != "促销" {
				t.Fatal(plan)
			}
			receipt, err := service.PatchContractDetailEnvelope(t.Context(), intent.OrderID, 111, plan.RequestBody)
			if err != nil || !InterpretDetailPatchReceipt(intent, plan, receipt).Saved {
				t.Fatal(err)
			}
			_, next = applyContractHistoryTransition(intent, history, obs, plan.EffectiveSubset)
		}
		if stage == StageFinal && !obs.CanAttach {
			t.Fatal("final")
		}
		history = &next
	}
	wantLists, wantCustomers := int32(10), int32(5)
	if mode != "uncached" {
		wantLists, wantCustomers = 4, 2
	}
	if globals.Load() != wantLists || scopes.Load() != wantLists || customers.Load() != wantCustomers || details.Load() != 5 || patches.Load() != 1 {
		t.Fatalf("global=%d scoped=%d customers=%d details=%d patches=%d", globals.Load(), scopes.Load(), customers.Load(), details.Load(), patches.Load())
	}
	if mode != "receipt_cached" && maxActiveLists.Load() < 2 {
		t.Fatalf("global and customer-scoped reads did not overlap: max_active=%d", maxActiveLists.Load())
	}
}

func TestDetailProductIdentity(t *testing.T) {
	for _, variant := range strings.Fields("verified missingProof wrongScope wrongCustomer wrongName blankName wrongProduct wrongContract legacy wrongTotal paired mobile45 wrongNet wrongTaxed subCent partial discount missingDays conflict reviewer message pending 正常 促销 样品 赠送 zeroMissing zeroPartial zeroMismatch") {
		t.Run(variant, func(t *testing.T) {
			line := FrozenLineIntent{ProductID: 2139, Code: "001", UnitName: "件", ExpectedUnitID: 368, QuantityHundredths: 100, PriceCents: 5300, GrossCents: 5300, NetCents: 5300, InvoiceType: "增值税专用发票"}
			intent := makePureTestIntent(makePureTestTable(nil), []FrozenLineIntent{line}, 5300, 88)
			intent.CrossCheck, intent.DetailProductOrd = true, true
			intent.ExpectedRemoteOrd, intent.CandidateOrd = 111, 111
			intent.AddRequestDigest = storeHash("request")
			intent.detailProof = &contractLookupProof{Ord: 111, Customer: 88, Number: intent.OrderNumber, Global: storeHash("global"), Scoped: storeHash("scope"), Request: intent.AddRequestDigest}
			row := Object{"Id": 204, "Ord": 2139, "Order1": "001", "Unit": 368, "UnitName": "件", "num1": "1.00", "priceAfterTax": "53.00", "concessions": "0.00", "IsGift": "否", "InvoiceType": line.InvoiceType, "Intro": ""}
			for _, suffix := range protectedColumns {
				row["sysIcusIInheritIdIidI"+suffix] = 0
			}
			doc := makeBaseDetailDoc([]Object{row}, "53.00")
			delete(doc, "Ord")
			delete(doc, "CompanyName")
			doc["SpStatus"], doc["CurSp"], doc["FkDays"] = "无需审批", nil, 0
			switch variant {
			case "正常", "促销", "样品", "赠送", "zeroMissing", "zeroPartial", "zeroMismatch":
				business := variant
				if strings.HasPrefix(variant, "zero") {
					business = "促销"
				}
				intent.Lines[0].TargetBusinessType, intent.Lines[0].LocalIsGift = business, business == "赠送"
				intent.Lines[0].PriceCents, intent.Lines[0].GrossCents, intent.Lines[0].NetCents, intent.Header.TotalCents = 0, 0, 0, 0
				row["priceAfterTax"], doc["Money1"] = "0", "0"
				row["money1"], row["moneyAfterTax"] = "0.000000000000", "0.000000000000"
				switch variant {
				case "zeroMissing":
					delete(row, "moneyAfterTax")
					delete(row, "money1")
				case "zeroPartial":
					delete(row, "money1")
				case "zeroMismatch":
					row["money1"] = "0.01"
				}
			case "missingProof":
				intent.detailProof = nil
			case "wrongScope":
				intent.detailProof.Customer = 89
			case "wrongCustomer":
				doc["CompanyId"] = 89
			case "wrongName":
				doc["CompanyName"] = "其他"
			case "blankName":
				doc["CompanyName"] = ""
			case "wrongProduct":
				row["Ord"] = 111
			case "wrongContract":
				doc["Ord"] = 2139
			case "legacy":
				intent.DetailProductOrd = false
				doc["CompanyName"] = "客户"
			case "wrongTotal":
				doc["Money1"] = "53.01"
			case "paired", "mobile45", "wrongNet", "wrongTaxed", "subCent", "partial", "discount":
				row["money1"], row["moneyAfterTax"] = "53.000000000000", "53.000000000000"
				doc["FkDays"] = ""
				for _, suffix := range protectedColumns {
					row["sysIcusIInheritIdIidI"+suffix] = ""
				}
				switch variant {
				case "mobile45":
					intent.Lines[0].QuantityHundredths, intent.Lines[0].PriceCents = 200, 30000
					intent.Lines[0].GrossCents, intent.Lines[0].NetCents, intent.Header.TotalCents = 60000, 60000, 60000
					row["priceAfterTaxPre"], row["priceAfterTax"], row["num1"] = "300", "300", "2"
					row["money1"], row["moneyAfterTax"], doc["Money1"] = "600", "600", "600"
				case "wrongNet":
					row["money1"] = "52.99"
				case "wrongTaxed":
					row["moneyAfterTax"] = "53.01"
				case "subCent":
					row["moneyAfterTax"] = "53.000000000001"
				case "partial":
					delete(row, "money1")
				case "discount":
					row["concessions"] = "1"
				}
			case "pending":
				doc["SpStatus"] = "待审批"
			case "missingDays":
				delete(doc, "FkDays")
			case "conflict":
				row["!B__SysCusmf_4093"] = 1
			case "reviewer":
				doc["CurSp"] = "审核人"
			case "message":
				doc["Msg"] = "成功"
			}
			obs, _ := EvaluateContractWithVerifiedHistory(intent, StageFirst, makeDetailWireFromObject(t, doc), nil)
			approval := obs.Identity.Approval
			if variant == "pending" {
				if message, _ := approval.decision(StageFirst); message != approvalPending || obs.CanAttach || obs.CanWriteDetail {
					t.Fatal(approval.Signals)
				}
				return
			}
			if variant == "正常" && !hasBlockerCode(obs, "intent_normal_zero_price") {
				t.Fatal(obs.Blockers)
			}
			if variant == "促销" || variant == "样品" || variant == "赠送" {
				if len(obs.Blockers) != 0 || obs.Binding == nil || obs.Rows[0].Amounts["money1"].State != FieldStateZero || obs.Rows[0].Amounts["moneyAfterTax"].State != FieldStateZero {
					t.Fatal(obs.Blockers)
				}
				return
			}
			if variant == "verified" || variant == "paired" || variant == "mobile45" {
				if len(obs.Blockers) != 0 || obs.Binding == nil || obs.Binding.RemoteOrd != 111 || obs.Binding.IndexToRowID[0] != 204 || obs.Rows[0].RemoteProductID != 2139 || obs.Rows[0].ParentOrd != 0 || approval.Signals.Verdict != "checked" || approval.ReviewerState != "null" {
					t.Fatalf("unexpected detail: %+v %+v", obs.Blockers, approval)
				}
				return
			}
			if variant == "reviewer" || variant == "message" {
				if !approval.Signals.Malformed || !strings.HasPrefix(approval.Signals.Issue, "root.Data.") || obs.CanAttach || obs.CanWriteDetail {
					t.Fatal(approval.Signals)
				}
				return
			}
			if len(obs.Blockers) == 0 || obs.CanAttach || obs.CanWriteDetail {
				t.Fatalf("accepted %s", variant)
			}
			if (variant == "partial" || variant == "discount") && !hasBlockerCode(obs, "row_amount_semantics_unknown") {
				t.Fatal(obs.Blockers)
			}
			if variant == "legacy" && !hasBlockerCode(obs, "row_parent_ord_mismatch") {
				t.Fatal(obs.Blockers)
			}
		})
	}
}

func TestDetailRestartCounts(t *testing.T) {
	for _, bad := range []bool{false, true} {
		env := newWiringRealHTTPEnv(t, true, Object{}, shippingPolicyStub{})
		env.catalog.remote = "111"
		input, err := env.preparedInput(shippingOwner(), shippingOrderInput(nil, "delivery"))
		if err != nil {
			t.Fatal(err)
		}
		reads := 0
		env.catalog.detailOverride = func(doc Object) Object {
			reads++
			doc["CurSp"] = nil
			if bad {
				doc["FkDays"] = ""
				row := Objects(doc["contractlist"])[0]
				row["money1"], row["moneyAfterTax"] = "53.000000000000", "53.000000000000"
			}
			return doc
		}
		for round := range 2 {
			if round == 1 {
				env.app.DB.Close()
				env.app.DB, err = OpenDB(env.dbPath)
				if err != nil {
					t.Fatal(err)
				}
				defer env.app.DB.Close()
			}
			_, err = env.app.createOrder(t.Context(), shippingOwner(), input, true)
			var linked, approved, rebates, writes int
			if queryErr := env.app.DB.QueryRow(`SELECT (SELECT count(*) FROM contract_exports WHERE zhibang_id IS NOT NULL),(SELECT count(*) FROM order_events WHERE action='approved'),(SELECT count(*) FROM rebate_entries),(SELECT count(*) FROM contract_write_ledger WHERE kind!='add')`).Scan(&linked, &approved, &rebates, &writes); queryErr != nil {
				t.Fatal(queryErr)
			}
			want := int(boolInt(!bad))
			if (err != nil) != bad || len(env.catalog.added) != 1 || reads != 1+want || writes != 0 || linked != want || approved != want || rebates != want {
				t.Fatal(round, len(env.catalog.added), reads, writes, linked, approved, rebates, err)
			}
		}
	}
}
