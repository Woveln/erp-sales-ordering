package sales

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

type contractEvidenceCatalog struct {
	*contractFakeCatalog
	page       string
	afterPatch func()
	patchErr   error
	patches    int
}

func (catalog *contractEvidenceCatalog) ReadEnvelope(ctx context.Context, endpoint ContractEndpoint, request ContractEnvelopeRequest) (Wire, error) {
	return readStubEnvelope(ctx, endpoint, request, nil, catalog.Bridge)
}

func (catalog *contractEvidenceCatalog) Bridge(ctx context.Context, method, path, token string, body Object) (Object, error) {
	if method == "GET" {
		return Object{"raw": catalog.page}, nil
	}
	if strings.HasSuffix(path, "/detail-fields") {
		catalog.patches++
		if catalog.patchErr != nil {
			if catalog.afterPatch != nil {
				catalog.afterPatch()
			}
			return nil, catalog.patchErr
		}
		doc, err := catalog.contractFakeCatalog.Bridge(ctx, method, path, token, body)
		if catalog.afterPatch != nil {
			catalog.afterPatch()
		}
		return doc, err
	}
	return catalog.contractFakeCatalog.Bridge(ctx, method, path, token, body)
}

func contractEvidencePage(main string) string {
	return `<table><tr><th>单位分组</th><th>单位</th><th>换算比例</th><th>采购主单位</th><th>停用</th></tr>` +
		`<tr><td>数量组</td><td>包</td><td>1</td><td></td><td></td></tr>` +
		`<tr><td>数量组</td><td>件</td><td>2包</td><td>` + main + `</td><td></td></tr></table>`
}

func TestContractFillRequiresUnitEvidence(t *testing.T) {
	for _, mapping := range []string{"", `{`, `{"product_id":"product_id","unit_id":"custom_unit","unit_names":"custom_units"}`, `{"product_id":"ord","unit_id":"unitjb","unit_names":"units"}`} {
		t.Run(mapping, func(t *testing.T) {
			service := contractTestService(t)
			fake := &contractEvidenceCatalog{contractFakeCatalog: &contractFakeCatalog{}, page: contractEvidencePage("是")}
			service.app = &App{Catalog: fake, Settings: map[string]string{"ZHIBANG_CATALOG_FIELDS": mapping}}
			line := Object{"product_id": 1, "name": "A", "code": "A", "unit_id": 1, "unit": "包", "quantity": 3, "price_cents": 1000}
			if err := service.FillBase(t.Context(), nil, []Object{line}); err == nil {
				t.Fatal("missing product evidence accepted")
			}
			if line["contract_unit"] != nil {
				t.Fatal("fabricated conversion evidence")
			}
			product := Object{"id": 1, "unit_id": 1, "auxiliary_unit": "件", "units": []Object{{"unit_id": 1, "name": "包"}, {"unit_id": 2, "name": "件"}}}
			validLine := Object{"product_id": 1, "name": "A", "code": "A", "unit_id": 1, "unit": "包", "quantity": 3, "price_cents": 1000}
			if err := service.FillBase(t.Context(), map[int64]Object{1: product}, []Object{validLine}); err != nil {
				t.Fatalf("valid evidence with non-standard mapping failed: %v", err)
			}
			unit := Obj(validLine["contract_unit"])
			if unit["unit_name"] != "件" || unit["quantity"] != "1.50" || Int(unit["price_cents"]) != 2000 || Int(unit["amount_cents"]) != 3000 {
				t.Fatalf("unexpected non-standard mapping conversion: %v", unit)
			}
		})
	}
	for _, test := range []struct {
		name  string
		units []Object
		page  string
		valid bool
	}{
		{"valid", []Object{{"unit_id": 1, "name": "包"}, {"unit_id": 2, "name": "件"}}, contractEvidencePage("是"), true},
		{"target absent", []Object{{"unit_id": 1, "name": "包"}, {"unit_id": 2, "name": "袋"}}, contractEvidencePage("是"), false},
		{"target ID duplicated", []Object{{"unit_id": 1, "name": "包"}, {"unit_id": 2, "name": "件"}, {"unit_id": 2, "name": "袋"}}, contractEvidencePage("是"), false},
		{"target ID zero", []Object{{"unit_id": 1, "name": "包"}, {"unit_id": 0, "name": "件"}}, contractEvidencePage("是"), false},
		{"source ID duplicated", []Object{{"unit_id": 1, "name": "包"}, {"unit_id": 1, "name": "袋"}, {"unit_id": 2, "name": "件"}}, contractEvidencePage("是"), false},
		{"multiple main", []Object{{"unit_id": 1, "name": "包"}, {"unit_id": 2, "name": "件"}}, strings.Replace(contractEvidencePage("是"), "<td>1</td><td></td>", "<td>1</td><td>是</td>", 1), false},
		{"single unmarked", []Object{{"unit_id": 1, "name": "包"}}, strings.Replace(contractEvidencePage(""), `<tr><td>数量组</td><td>件</td><td>2包</td><td></td><td></td></tr>`, "", 1), false},
		{"single explicit", []Object{{"unit_id": 1, "name": "包"}}, strings.Replace(strings.Replace(contractEvidencePage(""), `<tr><td>数量组</td><td>件</td><td>2包</td><td></td><td></td></tr>`, "", 1), "<td>1</td><td></td>", "<td>1</td><td>是</td>", 1), true},
	} {
		t.Run(test.name, func(t *testing.T) {
			service := contractTestService(t)
			fake := &contractEvidenceCatalog{contractFakeCatalog: &contractFakeCatalog{}, page: test.page}
			service.app = &App{Catalog: fake}
			line := Object{"product_id": 1, "name": "A", "unit_id": 1, "unit": "包", "quantity": 3, "price_cents": 1000}
			product := Object{"id": 1, "unit_id": 1, "units": test.units}
			err := service.FillBase(t.Context(), map[int64]Object{1: product}, []Object{line})
			if (err == nil) != test.valid {
				t.Fatalf("valid=%v, conversion=%v, err=%v", test.valid, line["contract_unit"], err)
			}
		})
	}
}

func TestContractAuxiliaryUnitInfersUniqueUnmappedAndRejectsAmbiguity(t *testing.T) {
	page := `<table><tr><th>单位分组</th><th>单位</th><th>换算比例</th><th>采购主单位</th><th>停用</th></tr>` +
		`<tr><td>数量组</td><td>件</td><td>1</td><td>是</td><td></td></tr>` +
		`<tr><td>数量组</td><td>包</td><td>0.5件</td><td></td><td></td></tr></table>`
	service := contractTestService(t)
	service.app = &App{Catalog: &contractEvidenceCatalog{contractFakeCatalog: &contractFakeCatalog{}, page: page}}
	unique := Object{"id": int64(1), "unit_id": int64(2), "units": []Object{{"unit_id": int64(1), "name": "包"}, {"unit_id": int64(2), "name": "件"}}}
	line := Object{"product_id": int64(1), "name": "A", "unit_id": int64(1), "unit": "包", "quantity": int64(10), "price_cents": int64(1000)}
	if err := service.FillBase(t.Context(), map[int64]Object{1: unique}, []Object{line}); err != nil {
		t.Fatal(err)
	}
	if Int(line["contract_auxiliary_unit_id"]) != 1 || Str(line["contract_auxiliary_unit"]) != "包" || Str(line["contract_auxiliary_quantity"]) != "10.000000" {
		t.Fatalf("unique inferred auxiliary mismatch: id=%v name=%q qty=%q line=%+v", line["contract_auxiliary_unit_id"], line["contract_auxiliary_unit"], line["contract_auxiliary_quantity"], line)
	}
	// The catalog default unit is 件 here, while the line is sold in 包. The
	// purchase-main evidence still makes 件 the main unit; 包 is the sole other unit.
	selectedAsAuxiliary := unique
	service.app.Catalog = &contractEvidenceCatalog{contractFakeCatalog: &contractFakeCatalog{}, page: page}
	selectedLine := Object{"product_id": int64(1), "name": "A", "unit_id": int64(1), "unit": "包", "quantity": int64(10), "price_cents": int64(1000)}
	if err := service.FillBase(t.Context(), map[int64]Object{1: selectedAsAuxiliary}, []Object{selectedLine}); err != nil {
		t.Fatal(err)
	}
	if Int(selectedLine["contract_auxiliary_unit_id"]) != 1 || Str(selectedLine["contract_auxiliary_unit"]) != "包" || Str(selectedLine["contract_auxiliary_quantity"]) != "10.000000" {
		t.Fatalf("selected non-main unit was not inferred as auxiliary: %+v", selectedLine)
	}
	ambiguous := Object{"id": int64(1), "unit_id": int64(1), "units": []Object{{"unit_id": int64(1), "name": "包"}, {"unit_id": int64(2), "name": "件"}, {"unit_id": int64(3), "name": "袋"}}}
	line = Object{"product_id": int64(1), "name": "A", "unit_id": int64(1), "unit": "包", "quantity": int64(10), "price_cents": int64(1000)}
	if err := service.FillBase(t.Context(), map[int64]Object{1: ambiguous}, []Object{line}); err == nil || line["contract_auxiliary_unit_id"] != nil {
		t.Fatalf("ambiguous unmapped auxiliary accepted: err=%v line=%+v", err, line)
	}
}

func TestContractMainUnitCentPreservationBlocks450(t *testing.T) {
	page := `<table><tr><th>单位分组</th><th>单位</th><th>换算比例</th><th>采购主单位</th><th>停用</th></tr>` +
		`<tr><td>数量组</td><td>箱</td><td>1.000000</td><td>是</td><td></td></tr>` +
		`<tr><td>数量组</td><td>件</td><td>0.707818929707666667 箱</td><td></td><td></td></tr></table>`
	product := Object{"id": 1, "unit_id": 7, "units": []Object{{"unit_id": 7, "name": "箱"}, {"unit_id": 6, "name": "件"}}}
	service := contractTestService(t)
	fake := &contractEvidenceCatalog{contractFakeCatalog: &contractFakeCatalog{}, page: page}
	service.app = &App{Catalog: fake}

	blocked := Object{"product_id": 1, "name": "荞麦窝窝头", "code": "DEMO-001", "unit_id": 6, "unit": "件", "quantity": 3, "price_cents": 15000}
	err := service.FillBase(t.Context(), map[int64]Object{1: product}, []Object{blocked})
	if contractStatus(err) != 400 || !strings.Contains(err.Error(), "金额不一致") || blocked["contract_unit"] != nil {
		t.Fatalf("450 RMB should fail before write: err=%v line=%v", err, blocked)
	}

	valid := Object{"product_id": 1, "name": "荞麦窝窝头", "code": "DEMO-001", "unit_id": 6, "unit": "件", "quantity": 3, "price_cents": 920}
	if err = service.FillBase(t.Context(), map[int64]Object{1: product}, []Object{valid}); err != nil {
		t.Fatalf("positive control failed: %v", err)
	}
	unit := Obj(valid["contract_unit"])
	if unit["unit_name"] != "箱" || unit["quantity"] != "2.12" || Int(unit["price_cents"]) != 1302 || Int(unit["amount_cents"]) != 2760 {
		t.Fatalf("unexpected positive control conversion: %v", unit)
	}
}

func TestContractPatchFreezesNativeRowsBeforeApproval(t *testing.T) {
	cases := []string{
		"quantity", "unit", "price", "ID", "count", "total", "row amount", "row amount cleared", "row amount blank", "native field",
		"swap IDs", "swap same-sig native", "patch error with drift", "patch error intact",
		"none", "legacy", "legacy missing payload",
	}
	for _, drift := range cases {
		t.Run(drift, func(t *testing.T) {
			db, err := OpenDB(filepath.Join(t.TempDir(), "contract.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			service := contractTestService(t)
			fake := &contractEvidenceCatalog{contractFakeCatalog: &contractFakeCatalog{remote: 1}}
			service.app = &App{DB: db, Catalog: fake}
			enableSyntheticContractBinding(service)
			line := Object{"product_id": 1, "name": "A", "code": "A", "unit_id": 1, "unit": "包", "quantity": 3, "price_cents": 1000, "warehouse": "一仓", "business_type": "正常", "rebate_cents": 100}
			line["contract_unit"], err = contractMainUnit(line, "件", "1", "2")
			if err != nil {
				t.Fatal(err)
			}
			gift := Object{"product_id": 2, "name": "B", "code": "B", "unit": "包", "quantity": 2, "price_cents": 0, "gift": true, "business_type": "赠送"}
			if drift == "swap same-sig native" {
				gift = Object{"product_id": 1, "name": "A", "code": "A", "unit_id": 1, "unit": "包", "quantity": 3, "price_cents": 1000, "warehouse": "二仓", "business_type": "正常"}
			}
			gift["contract_unit"], err = contractMainUnit(gift, "件", "1", "2")
			if err != nil {
				t.Fatal(err)
			}
			totalCents := int64(3000)
			if drift == "swap same-sig native" {
				totalCents = 6000
			}
			snapshot := Object{"zhibang_name": "客户", "total_cents": totalCents, "lines": []Object{line, gift}, "header": Object{"date": "2026-12-16", "invoice_type": "增值税专用发票（13%）", "invoice_tax_rate": 13}}
			snapshot["zhibang_customer_id"] = "81"
			if drift == "legacy missing payload" {
				delete(line, "contract_unit")
			}
			if _, err = db.Exec(`INSERT INTO orders(id,number,customer_id,state,created_at,return_revision,snapshot,total_cents,remark,request_body) VALUES('o1','SO-1',1,'pending','2026-12-16T00:00:00Z',0,?,?,'','{}')`, jsonText(snapshot), totalCents); err != nil {
				t.Fatal(err)
			}
			fake.afterAdd = func(sent Object) {
				fake.contract = contractSyntheticDetail(sent)
				for _, row := range Objects(fake.contract["contractlist"]) {
					row[contractBusiness] = ""
				}
				if drift == "swap same-sig native" {
					fake.contract["Money1"] = "60.00"
				}
				if drift == "row amount" || drift == "row amount cleared" {
					rows := Objects(fake.contract["contractlist"])
					rows[0]["money1"] = "30.00"
					rows[1]["money1"] = "0.00"
				}
				if drift == "row amount blank" {
					rows := Objects(fake.contract["contractlist"])
					rows[0]["money1"] = ""
					rows[1]["money1"] = ""
				}
			}
			if drift == "legacy" {
				payload, err := service.payload(t.Context(), Object{"number": "SO-1", "snapshot": snapshot})
				if err != nil {
					t.Fatal(err)
				}
				rows := Objects(payload["contractList"])
				rows[0]["productUnitName"], rows[0]["Num"], rows[0]["Price"] = "包", 3, 10
				rows[0][contractBase] = "77"
				delete(line, "contract_unit")
				if _, err = db.Exec(`UPDATE orders SET snapshot=? WHERE id='o1'`, jsonText(snapshot)); err != nil {
					t.Fatal(err)
				}
				if _, err = db.Exec(`INSERT INTO contract_exports(order_id,external_number,submitted_payload) VALUES('o1','SO-1',?)`, jsonText(payload)); err != nil {
					t.Fatal(err)
				}
				fake.contract = contractSyntheticDetail(payload)
				for _, row := range Objects(fake.contract["contractlist"]) {
					row[contractBusiness] = ""
				}
			}
			if drift == "patch error with drift" || drift == "patch error intact" {
				fake.patchErr = Fail(502, "bridge patch failed")
			}
			fake.afterPatch = func() {
				rows := Objects(fake.contract["contractlist"])
				switch drift {
				case "quantity", "patch error with drift":
					rows[0]["num1"] = "1.51"
				case "unit":
					rows[0]["UnitName"] = "包"
				case "price":
					rows[0]["priceAfterTax"] = "20.01"
				case "ID":
					rows[0]["Id"] = 9
				case "count":
					fake.contract["contractlist"] = append(rows, Object{"Id": 99})
				case "total":
					fake.contract["Money1"] = "30.01"
				case "row amount":
					rows[0]["money1"] = "30.01"
				case "row amount cleared":
					rows[0]["money1"] = ""
				case "native field":
					rows[0]["Warehouse"] = "改仓"
				case "swap IDs", "swap same-sig native":
					rows[0]["Id"], rows[1]["Id"] = rows[1]["Id"], rows[0]["Id"]
				}
			}
			user := Identity{Username: "u", Token: "token", Admin: true}
			revision := int64(0)
			_, submitErr := service.Submit(t.Context(), user, "o1", &revision)
			valid := drift == "none"
			if (submitErr == nil) != valid {
				t.Fatalf("valid=%v, err=%v", valid, submitErr)
			}
			var state string
			var approvals, rebates, links int
			if err = db.QueryRow(`SELECT state, (SELECT count(*) FROM order_events WHERE action='approved'), (SELECT count(*) FROM rebate_entries), (SELECT count(*) FROM contract_exports WHERE zhibang_id IS NOT NULL) FROM orders WHERE id='o1'`).Scan(&state, &approvals, &rebates, &links); err != nil {
				t.Fatal(err)
			}
			if !valid && (state != "pending" || approvals != 0 || rebates != 0 || links != 0) {
				t.Fatalf("unsafe approval: %s events=%d rebates=%d links=%d", state, approvals, rebates, links)
			}
			if drift == "legacy missing payload" {
				var exports int
				if err = db.QueryRow(`SELECT count(*) FROM contract_exports WHERE order_id='o1'`).Scan(&exports); err != nil {
					t.Fatal(err)
				}
				if exports != 0 {
					t.Fatalf("legacy missing payload inserted contract_exports=%d", exports)
				}
				if contractStatus(submitErr) != 409 || len(fake.added) != 0 || fake.patches != 0 {
					t.Fatalf("legacy missing payload should block before add: err=%v added=%d patches=%d", submitErr, len(fake.added), fake.patches)
				}
				return
			}
			if drift == "swap same-sig native" && fake.patches != 1 {
				t.Fatalf("swap same-sig native should reach patch before native verification blocks it: patches=%d err=%v", fake.patches, submitErr)
			}
			if drift == "legacy" {
				if contractStatus(submitErr) != 409 || len(fake.added) != 0 || fake.patches != 0 || Objects(fake.contract["contractlist"])[0][contractBase] != "77" {
					t.Fatal("historical request recreated or 4637 overwritten")
				}
				return
			}
			if valid && (state != "approved" || approvals != 1 || rebates != 1 || links != 1) {
				t.Fatal("positive control did not attach once")
			}
			var frozen string
			const readDigest = `SELECT request_digest FROM contract_write_ledger WHERE order_id='o1' AND kind='add'`
			if err = db.QueryRow(readDigest).Scan(&frozen); err != nil {
				t.Fatal(err)
			}
			if len(fake.added) != 1 || frozen != contractPayloadDigest(fake.added[0]) {
				t.Fatal("sent bytes differ from add ledger")
			}
			if !valid {
				patches := fake.patches
				fake.patchErr = nil
				for retry := 0; retry < 2; retry++ {
					if _, err = service.Submit(t.Context(), user, "o1", &revision); contractStatus(err) != 409 {
						t.Fatalf("drift retry should stay blocked: %v", err)
					}
				}
				if len(fake.added) != 1 || fake.patches != patches {
					t.Fatalf("retry recreated or overwrote drifted contract: added=%d patches=%d->%d", len(fake.added), patches, fake.patches)
				}
			}
			var after string
			if err = db.QueryRow(readDigest).Scan(&after); err != nil || frozen != after {
				t.Fatal("recovery changed frozen request", err)
			}
			if strings.Contains(fmt.Sprint(fake.added), contractBase) || strings.Contains(fmt.Sprint(Objects(fake.contract["contractlist"])[0]), contractBase) {
				t.Fatal("new contract sent 4637")
			}
		})
	}
}
