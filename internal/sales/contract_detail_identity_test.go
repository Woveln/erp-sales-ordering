package sales

import (
	"strings"
	"testing"
)

func TestDetailProductIdentity(t *testing.T) {
	for _, variant := range strings.Fields("verified missingProof wrongScope wrongCustomer wrongName blankName wrongProduct wrongContract legacy wrongTotal unknownAmounts missingDays conflict reviewer message") {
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
			case "unknownAmounts":
				row["money1"], row["moneyAfterTax"] = "53.000000000000", "53.000000000000"
				doc["FkDays"] = ""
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
			if variant == "verified" {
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
			if variant == "unknownAmounts" && (!hasBlockerCode(obs, "row_amount_semantics_unknown") || !hasBlockerCode(obs, "partial_contract_visibility") || approval.coverageIssue(obs, intent) != "FkDays为空串") {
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
