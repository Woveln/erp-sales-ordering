package sales

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	assets "github.com/Woveln/erp-sales-ordering"
)

func contractTestService(t *testing.T) *contractService {
	t.Helper()
	raw, err := assets.Files.ReadFile("zhibang-contract-defaults.json")
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{
		"ZHIBANG_CONTRACT_WRITE":         string(raw),
		"ZHIBANG_CATALOG_FIELDS":         `{"product_id":"ord","unit_id":"unitjb","unit_names":"units"}`,
		"ZHIBANG_CONTRACT_LIST_FIELDS":   `{"number":"Htbh","customer":"Khmc","id":"Id"}`,
		"ZHIBANG_CONTRACT_POLICY_FIELDS": `{"rebate_amount":"!B__SysCusmf_1","gift_summary":"!B__SysCusmf_2","freight_amount":"!B__SysCusmf_3","freight_mode":"!B__SysCusmf_4"}`,
	}
	var write Object
	if err := json.Unmarshal(raw, &write); err != nil {
		t.Fatal(err)
	}
	detailFields := map[string]any{"business_type": contractBusiness, "base_quantity": contractBase, "discount_policy": contractDiscount, "logistics_company": "!B__SysCusmf_4023", "warehouse": "Warehouse", "points": "Points", "freight_unit": "F1", "freight_total": "F2", "rebate_unit": "R1", "rebate_total": "R2", "freight_pay_mode": "FM", "discounted_unit_price": "DUP", "discounted_total": "DT"}
	write["detail_fields"] = detailFields
	delete(Obj(write["detail_fields"]), "receipt_amount")
	encoded, _ := json.Marshal(write)
	values["ZHIBANG_CONTRACT_WRITE"] = string(encoded)
	service, err := contractConfigure(values, false)
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func TestContractConfigureRejectsInvalidMappings(t *testing.T) {
	service := contractTestService(t)
	if err := service.ValidateConfig(map[string]string{"ZHIBANG_CONTRACT_LIST_FIELDS": `{"number":"a","customer":"a","id":"c"}`}); err == nil {
		t.Fatal("duplicate columns accepted")
	}
	if err := service.ValidateConfig(map[string]string{"ZHIBANG_CONTRACT_WRITE": `{"payment_status":6}`}); err == nil {
		t.Fatal("incomplete settings accepted")
	}
	if err := service.ValidateConfig(map[string]string{"ZHIBANG_SHIPMENT_SYNC_SECONDS": "59"}); err == nil {
		t.Fatal("bad interval accepted")
	}
}

func TestContractDiscountedFormulaValues(t *testing.T) {
	cases := []struct {
		name, want      string
		total, quantity int64
	}{
		{"fraction", "3.333333", 100, 30},
		{"half-cent", "0.005000", 1, 200},
		{"zero", "0.000000", 0, 10},
		// The six-decimal quotient alone can round the ERP's 4962 formula
		// to the adjacent cent; choose a neighboring micro-unit when possible.
		{"4962-boundary", "0.000500", 1, 2000},
	}
	for _, tc := range cases {
		got, ok := contractDiscountedUnit(tc.total, tc.quantity)
		if tc.quantity == 0 {
			if ok {
				t.Fatalf("%s accepted zero quantity", tc.name)
			}
			continue
		}
		if !ok || got != tc.want {
			t.Fatalf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
	if got, ok := contractDiscountedTotal(999, 3, 1); !ok || got != 2996 {
		t.Fatalf("net total: %d %v", got, ok)
	}
	if _, ok := contractDiscountedTotal(1, 1, 2); ok {
		t.Fatal("negative net accepted")
	}
	if _, ok := contractDiscountedUnit(1, 2_000_000); ok {
		t.Fatal("unrepresentable six-decimal unit amount accepted")
	}
	// Huge multiplication must not wrap around int64.
	if _, ok := contractDiscountedTotal(int64(^uint64(0)>>1), 2, 0); ok {
		t.Fatal("overflowed discounted total accepted")
	}
}

func TestContractQuantityGroupAndExactConversion(t *testing.T) {
	page := `<table><tr><th>单位分组</th><th>单位</th><th>换算比例</th><th>采购主单位</th><th>停用</th></tr>` +
		`<tr><td>数量组</td><td>包</td><td>1.000</td><td></td><td></td></tr>` +
		`<tr><td>数量组</td><td>件</td><td>20包</td><td>是</td><td></td></tr>` +
		`<tr><td>数量组</td><td>箱</td><td>200包</td><td></td><td></td></tr></table>`
	group := contractParseGroup(page, "包")
	if group == nil || group.target != "件" {
		t.Fatalf("bad group: %+v", group)
	}
	if contractParseGroup(`<table><tr><td>单位分组</td>`, "包") != nil {
		t.Fatal("malformed data accepted")
	}
}

func TestContractPayloadUnitsGiftsAndHeaders(t *testing.T) {
	service := contractTestService(t)
	snapshot := Object{
		"zhibang_name": "客户", "address": "地址", "freight_cents": int64(101), "freight_mode": "客户承担客户自付",
		"logistics_company": "顺丰", "header": map[string]any{"date": "2026-12-15", "invoice_type": "增值税专用发票（13%）", "invoice_tax_rate": 13, "salesperson": "张三"},
		"lines": []any{
			map[string]any{"product_id": 1, "name": "A", "code": "A", "unit": "包", "unit_id": 2, "quantity": 10, "price_cents": 100, "discount_cents": 0, "freight_cents": 100, "rebate_cents": 200, "gift": false, "business_type": "正常", "contract_unit": Object{"unit_name": "件", "source_factor": "1", "target_factor": "20", "quantity": "0.50", "price_cents": int64(2000), "amount_cents": int64(1000)}, "note": ""},
			map[string]any{"product_id": 2, "name": "B", "code": "B", "unit": "包", "quantity": 2, "price_cents": 0, "discount_cents": 0, "freight_cents": 1, "gift": true, "rule_source": "manual", "policy": "买赠", "contract_unit": Object{"unit_name": "件", "source_factor": "1", "target_factor": "20", "quantity": "0.10", "price_cents": int64(0), "amount_cents": int64(0)}, "note": "备注"},
			map[string]any{"product_id": 3, "name": "B", "code": "B", "unit": "包", "quantity": 2, "price_cents": 0, "discount_cents": 0, "freight_cents": 1, "gift": true, "line_origin": "rule_gift", "business_type": "促销", "policy": "活动", "discount_policy": "活动", "contract_unit": Object{"unit_name": "件", "source_factor": "1", "target_factor": "20", "quantity": "0.10", "price_cents": int64(0), "amount_cents": int64(0)}, "note": ""},
		},
	}
	order := Object{"number": "SO-20261215-0001", "approved_at": "2026-12-15T10:00:00+08:00", "remark": "", "snapshot": snapshot}
	payload, err := service.payload(context.Background(), order)
	if err != nil {
		t.Fatal(err)
	}
	if payload["SignDate"] != "2026-12-15" || payload["BeginDate"] != "2026-12-15" {
		t.Fatalf("contract dates should follow the frozen order date: SignDate=%v BeginDate=%v", payload["SignDate"], payload["BeginDate"])
	}
	items := Objects(payload["contractList"])
	if len(items) != 3 || items[1]["Intro"] != "手工赠送｜买赠；备注" || items[2]["Intro"] != "搭赠｜活动" {
		t.Fatalf("intro %+v", items)
	}
	if items[0][contractBusiness] != "正常" || items[0][contractBase] != nil || items[0]["productUnitName"] != "件" || items[0]["Num"] != json.Number("0.50") || items[0]["Price"] != json.Number("20.0") {
		t.Fatalf("converted item %+v", items[0])
	}
	if items[1]["ProductCode"] != items[2]["ProductCode"] || items[2][contractBusiness] != "促销" {
		t.Fatal("same-code lines collapsed")
	}
	for _, forbidden := range []string{contractDiscount, contractBase, "F1", "F2", "R1", "R2", "FM", "DUP", "DT", "!B__SysCusmf_4023"} {
		if _, ok := items[0][forbidden]; ok {
			t.Fatalf("bridge key leaked into add: %s", forbidden)
		}
	}
	if payload["!B__SysCusmf_3"] != json.Number("1.01") || payload["DeliveryWay"] != "送货" && payload["DeliveryWay"] != nil {
		t.Fatal("policy amount")
	}
	if payload["SeleManName"] != "张三" {
		t.Fatalf("customer salesperson was not mapped to configured contract field: %#v", payload["SeleManName"])
	}
	service.AttachDetail(snapshot)
	detail := Obj(Objects(snapshot["lines"])[0]["contract_detail"])
	if Int(detail["receipt_amount_cents"]) != 800 {
		t.Errorf("unexpected legacy receipt %v", detail)
	}
	if Int(detail["rebate_unit_cents"]) != 400 || Int(detail["rebate_total_cents"]) != 200 || Int(detail["freight_unit_cents"]) != 200 || Int(detail["freight_total_cents"]) != 100 {
		t.Fatal(detail)
	}
	if detail["logistics_company"] != "顺丰" || detail["contract_unit_name"] != "件" || detail["contract_quantity"] != "0.50" || Int(detail["contract_price_cents"]) != 2000 || Int(detail["contract_amount_cents"]) != 1000 || detail["base_quantity"] != nil {
		t.Fatal(detail)
	}
}

func TestContractMainUnitPolicyColumns(test *testing.T) {
	service := contractTestService(test)
	service.fields["freight_unit"], service.fields["freight_total"] = freightUnitKey, freightTotalKey
	service.fields["rebate_unit"], service.fields["rebate_total"] = rebateUnitKey, rebateTotalKey
	for _, sample := range []struct {
		unit, factor                             string
		rebate, freight, unitRebate, unitFreight int64
		gift                                     bool
	}{
		{"箱", "10", 50, 150, 50, 150, false},
		{"件", "20", 50, 150, 100, 300, false},
		{"件", "20", 0, 0, 0, 0, true},
		{"箱", "5", 51, 150, 26, 75, false},
		{"箱", "3", 50, 0, 15, 0, false},
	} {
		line := Object{"quantity": 10, "price_cents": 0, "gift": sample.gift, "rebate_cents": sample.rebate, "freight_cents": sample.freight, "freight_source": "rule"}
		unit, err := contractMainUnit(line, sample.unit, "1", sample.factor)
		if err != nil {
			test.Fatal(err)
		}
		line["contract_unit"] = unit
		line["discount_cents"] = int64(0)
		before := jsonText(line)
		preview := service.detailValues(Object{}, line)
		scaled, _ := contractScale(unit["quantity"], 2)
		targets := service.bridgeValues(Object{}, line, scaled)
		for _, field := range []struct {
			name, key string
			want      int64
		}{
			{"rebate_unit_cents", rebateUnitKey, sample.unitRebate},
			{"rebate_total_cents", rebateTotalKey, sample.rebate},
			{"freight_unit_cents", freightUnitKey, sample.unitFreight},
			{"freight_total_cents", freightTotalKey, sample.freight},
		} {
			if preview[field.name] != field.want || targets[field.key] != contractCents(field.want) {
				test.Fatalf("%+v: %s preview=%v target=%v", sample, field.name, preview[field.name], targets[field.key])
			}
		}
		if jsonText(line) != before {
			test.Fatal("local amounts changed")
		}
	}
	legacy := Object{"quantity": 10, "rebate_cents": 50}
	if service.detailValues(Object{}, legacy)["rebate_unit_cents"] != int64(5) || service.bridgeValues(Object{}, legacy, 100)[rebateUnitKey] != "0.50" {
		test.Fatal("historical sales quantity or sent quantity lost")
	}
	service.fields["discounted_total"] = "DT"
	service.fields["receipt_amount"] = "RC"
	line := Object{"price_cents": int64(1000), "quantity": int64(2), "discount_cents": int64(50), "rebate_cents": int64(100), "gift": false}
	line["contract_unit"], _ = contractMainUnit(line, "件", "1", "1")
	if got := service.contractDetailValues(Object{}, line, 200)["receipt_amount_cents"]; got != int64(1850) {
		test.Fatalf("receipt=%v, want 1850 cents", got)
	}
	line["gift"], line["price_cents"], line["rebate_cents"] = true, int64(0), nil
	line["contract_unit"], _ = contractMainUnit(line, "件", "1", "1")
	if got := service.contractDetailValues(Object{}, line, 200)["receipt_amount_cents"]; got != int64(0) {
		test.Fatalf("gift receipt=%v, want 0 cents", got)
	}
}

func TestContractPairReversedSameCodeLinesAndSparseConflict(t *testing.T) {
	service := contractTestService(t)
	service.fields["receipt_amount"] = "RC"
	snapshot := Object{"zhibang_name": "客户", "freight_mode": "公司承担公司自付", "header": map[string]any{"date": "2026-12-15", "invoice_type": "增值税专用发票（13%）", "invoice_tax_rate": 13}, "lines": []any{
		map[string]any{"name": "商品", "code": "CODE", "unit": "箱", "unit_id": 1, "quantity": 2, "price_cents": 1000, "discount_cents": 0, "freight_cents": 100, "gift": false, "warehouse": "成品", "contract_unit": Object{"unit_name": "箱", "source_factor": "1", "target_factor": "1", "quantity": "2.00", "price_cents": int64(1000), "amount_cents": int64(2000)}, "points": 10, "business_type": "正常", "discount_policy": "返利甲"},
		map[string]any{"name": "商品", "code": "CODE", "unit": "箱", "unit_id": 1, "quantity": 2, "price_cents": 1000, "discount_cents": 0, "freight_cents": 0, "gift": false, "warehouse": "原料", "contract_unit": Object{"unit_name": "箱", "source_factor": "1", "target_factor": "1", "quantity": "2.00", "price_cents": int64(1000), "amount_cents": int64(2000)}, "points": 5, "business_type": "正常", "discount_policy": "返利乙"},
	}}
	order := Object{"number": "SO-1", "approved_at": "2026-12-15T00:00:00Z", "remark": "", "snapshot": snapshot}
	sent, err := service.payload(context.Background(), order)
	if err != nil {
		t.Fatal(err)
	}
	detail := Object{"contractlist": []any{
		map[string]any{"Id": 22, "DUP": "", "DT": "", "RC": "20.00", "sysIcusIInheritIdIidI4103": "", "Order1": "CODE", "UnitName": "箱", "num1": 2, "priceAfterTax": 10, "Type1": "", "InvoiceType": "增值税专用发票（13%）", "Intro": "", "Warehouse": "原料", "Points": 5, "!B__SysCusmf_4023": "顺丰"},
		map[string]any{"Id": 11, "DUP": "", "DT": "", "RC": "20.00", "Order1": "CODE", "UnitName": "箱", "num1": 2, "priceAfterTax": 10, "Type1": "", "InvoiceType": "增值税专用发票（13%）", "Intro": "", "Warehouse": "成品", "Points": 10, "F2": "1.00", "!B__SysCusmf_4023": "顺丰"},
	}}
	detail["Htid"], detail["CompanyName"], detail["Money1"], detail["InvoiceMode"] = sent["HTId"], sent["CompanyName"], "40.00", sent["InvoiceMode"]
	detail["!B__SysCusmf_1"], detail["!B__SysCusmf_2"], detail["!B__SysCusmf_3"], detail["!B__SysCusmf_4"] = sent["!B__SysCusmf_1"], sent["!B__SysCusmf_2"], sent["!B__SysCusmf_3"], sent["!B__SysCusmf_4"]
	intent, err := service.buildSingleTreeFrozenIntent(1, 0, false, snapshot, sent, 4000)
	if err != nil {
		t.Fatal(err)
	}
	obs := EvaluateContract(StageFirst, intent, Wire{Endpoint: ContractEndpointDetail, TransportOutcome: TransportOutcomeOK, HTTP: 200, Parsed: detail}, nil)
	if len(obs.Blockers) > 0 || obs.Binding == nil {
		t.Fatalf("unexpected blockers: %+v", obs.Blockers)
	}
	if obs.Binding.IndexToRowID[0] != 11 || obs.Binding.IndexToRowID[1] != 22 || obs.Rows[0].Warehouse != "成品" {
		t.Fatalf("wrong pairing %+v %+v", obs.Binding, obs.Rows)
	}
	detail["contractlist"].([]any)[0].(map[string]any)["Warehouse"] = "成品"
	detail["contractlist"].([]any)[0].(map[string]any)["Points"] = 10
	amb := EvaluateContract(StageFirst, intent, Wire{Endpoint: ContractEndpointDetail, TransportOutcome: TransportOutcomeOK, HTTP: 200, Parsed: detail}, nil)
	if len(amb.Blockers) == 0 {
		t.Fatal("ambiguous clone accepted")
	}
}

func TestContractVerifyRejectsChangedUnitOrAmount(t *testing.T) {
	service := contractTestService(t)
	delete(service.fields, "receipt_amount")
	sent := Object{"HTId": "SO-1", "CompanyName": "客户", "DeliveryAddress": "地址", "Remark": "", "InvoiceMode": 2, "!B__SysCusmf_1": 0, "!B__SysCusmf_2": "无搭赠", "contractList": []any{map[string]any{"ProductCode": "A", "productUnitName": "箱", "Num": 2, "Price": 10, "Concessions": 0, "InvoiceTypeName": "普通", "Intro": ""}}}
	saved := Object{"Htid": "SO-1", "CompanyName": "客户", "Intro4": "地址", "Intro2": "", "InvoiceMode": 2, "!B__SysCusmf_1": 0, "!B__SysCusmf_2": "无搭赠", "Money1": 20, "contractlist": []any{map[string]any{"Id": 1, "Order1": "A", "UnitName": "箱", "num1": 2, "priceAfterTax": 10, "Concessions": 0, "InvoiceType": "普通", "Intro": ""}}}
	if err := service.verify(saved, sent, 2000); err != nil {
		t.Fatal(err)
	}
	delete(saved["contractlist"].([]any)[0].(map[string]any), "Id")
	if err := service.verify(saved, sent, 2000); err == nil {
		t.Fatal("missing row id accepted")
	}
	saved["contractlist"].([]any)[0].(map[string]any)["Id"] = 1
	saved["contractlist"].([]any)[0].(map[string]any)["UnitName"] = "包"
	if err := service.verify(saved, sent, 2000); err == nil {
		t.Fatal("unit mismatch accepted")
	}
	saved["contractlist"].([]any)[0].(map[string]any)["UnitName"] = "箱"
	if err := service.verify(saved, sent, 2100); err == nil {
		t.Fatal("total mismatch accepted")
	}
}

func approvalClaimFixture(t *testing.T, env *shippingTestEnv, id string) (context.Context, FrozenIntent, int64) {
	t.Helper()
	user := shippingFinance()
	order, err := ReadOrder(t.Context(), env.app.DB, id, user)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := env.contract.payload(t.Context(), order)
	if err != nil {
		t.Fatal(err)
	}
	intent, _, err := env.contract.buildFrozenIntent(t.Context(), order, payload, ContractEntryFinanceApprove, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	profile := env.contract.capabilityProfileFor(t.Context(), intent)
	decision := EvaluateContractPreflight(profile, intent)
	if !decision.Allowed {
		t.Fatal(decision.Reason)
	}
	return contractSubmitContext(t.Context(), user, intent, profile, decision), intent, intent.ReturnRevision
}

func TestContractClaimAllowsSingleWriter(t *testing.T) {
	env := newShippingTestEnv(t)
	id := shippingCreateOrder(t, env, false, "delivery")
	ctx, intent, revision := approvalClaimFixture(t, env, id)
	start := make(chan struct{})
	var group sync.WaitGroup
	var successes int
	var mu sync.Mutex
	var firstErr error
	for index := 0; index < 2; index++ {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			_, err := env.contract.BeginContractClaimFromIntent(ctx, shippingFinance(), intent, &revision)
			if err == nil {
				mu.Lock()
				successes++
				mu.Unlock()
			} else {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
			}
		}()
	}
	close(start)
	group.Wait()
	if successes != 1 {
		t.Fatalf("claimed %d times: %v", successes, firstErr)
	}
	var stored string
	if err := env.app.DB.QueryRow("SELECT order_id FROM contract_claims WHERE order_id=? AND stage='checking'", id).Scan(&stored); err != nil || stored != id {
		t.Fatalf("stored claim %q %v", stored, err)
	}
}

func contractSentItems(sent Object) []Object {
	if text, ok := sent["contractList"].(string); ok {
		var items []Object
		if Decode([]byte(text), &items) == nil {
			return items
		}
	}
	return Objects(sent["contractList"])
}

type contractFakeCatalog struct {
	bridgeErr error
	added     []Object
	contract  Object
	remote    int64
	reject    bool
	skip      string
	afterAdd  func(Object)
}

func (fake *contractFakeCatalog) Login(context.Context, string, string) (string, error) {
	return "", nil
}
func (fake *contractFakeCatalog) Customer(context.Context, int64, bool) (Object, error) {
	return nil, nil
}
func (fake *contractFakeCatalog) Products(context.Context, int64, []int64, bool) ([]Object, error) {
	return nil, nil
}
func (fake *contractFakeCatalog) UnitScheme(context.Context, int64, int64, int64) (Object, error) {
	return nil, nil
}
func (fake *contractFakeCatalog) BusinessTypes(context.Context, bool) Object {
	return Object{"degraded": false, "options": []any{Object{"value": "正常"}, Object{"value": "赠送"}, Object{"value": "促销"}}}
}
func (fake *contractFakeCatalog) Logistics(context.Context, bool) Object { return Object{} }
func (fake *contractFakeCatalog) ReadEnvelope(ctx context.Context, endpoint ContractEndpoint, request ContractEnvelopeRequest) (Wire, error) {
	return readStubEnvelope(ctx, endpoint, request, nil, fake.Bridge)
}

func simulatedReadMapping(service *contractService) string {
	return BuildEndpointFieldTable(service.write, service.headers, service.fields, service.policy).MappingVersion + ":" + service.mappingVersion()
}

func enableSyntheticContractBinding(service *contractService) {
	service.app.Contract = service
	service.simulatedCapabilities = &ContractCapabilityProfile{
		ProtectedReadMapping: simulatedReadMapping(service),
		AttributionMode:      AttributionReceiptOrd, AttributionProofRef: "sim:receipt", EvidenceSource: "sim:exclusive", ApprovalReadVerified: true,
		ExclusiveDetailWriteProof: true, RequiredSplitMappingsReady: true, AddCompanyIDSupported: true,
	}
}

func (fake *contractFakeCatalog) Bridge(_ context.Context, method, path, token string, body Object) (Object, error) {
	if fake.bridgeErr != nil {
		return nil, fake.bridgeErr
	}
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	body = nil
	if err = Decode(data, &body); err != nil {
		return nil, err
	}
	if method != "POST" || (path == contractDetailPath || path == contractAddPath) != (token == "token") {
		return nil, fmt.Errorf("unexpected request identity for %s", path)
	}
	switch path {
	case contractListPath:
		if body["session"] != "token" || body["cmdkey"] != "refresh" || Objects(body["datas"])[0]["id"] != "htbh" {
			return nil, fmt.Errorf("bad list request")
		}
		rows := []any{}
		if fake.contract != nil {
			rows = append(rows, []any{contractText(fake.contract["Htid"]), Str(fake.contract["CompanyName"]), fake.remote})
		}
		return Object{"Code": 200, "header": Object{"status": 0}, "body": Object{"source": Object{"table": Object{"cols": []any{Object{"id": "Htbh"}, Object{"id": "Khmc"}, Object{"id": "Id"}}, "rows": rows, "page": Object{"recordcount": len(rows)}}}}}, nil
	case contractAddPath:
		fake.added = append(fake.added, body)
		if fake.reject {
			return Object{"Code": 4001, "Msg": "产品不支持的票据类型"}, nil
		}
		if fake.afterAdd != nil {
			fake.afterAdd(body)
			if fake.contract != nil && Int(body["CompanyId"]) == 81 {
				fake.contract["CompanyId"], fake.contract["Ord"] = body["CompanyId"], fake.remote
				return Object{"Code": 200, "Data": fake.contract}, nil
			}
		}
		return Object{"Code": 500, "Msg": "response lost"}, nil
	case contractDetailPath:
		if Int(body["ord"]) != fake.remote {
			return nil, fmt.Errorf("wrong contract ID")
		}
		data, err := json.Marshal(fake.contract)
		if err != nil {
			return nil, err
		}
		var detail Object
		err = Decode(data, &detail)
		return Object{"Code": 200, "Data": detail}, err
	case fmt.Sprintf("/v1/contracts/%d/detail-fields", fake.remote):
		var rows []any
		for _, patch := range Objects(body["rows"]) {
			id := Int(patch["row_id"])
			rows = append(rows, Object{"row_id": id, "business_type": Str(patch["business_type"]), "previous": ""})
			for _, row := range Objects(fake.contract["contractlist"]) {
				if Int(row["Id"]) != id {
					continue
				}
				if biz, ok := patch["business_type"].(string); ok && biz != "" {
					row[contractBusiness] = biz
				}
				for key, value := range Obj(patch["fields"]) {
					if key != fake.skip {
						row[key] = value
					}
				}
			}
		}
		return Object{"ok": true, "report": Object{"ord": fake.remote, "attempts": 1, "rows": rows, "saved": true, "notes": []any{}}}, nil
	}
	return nil, fmt.Errorf("unexpected bridge %s %s", method, path)
}

func TestContractBusinessTypeAndBridgePermissionErrors(t *testing.T) {
	service := contractTestService(t)
	fake := &contractFakeCatalog{}
	service.app = &App{Catalog: fake}
	line := Object{"business_type": "历史分类", "business_type_verified": "历史分类"}
	snapshot := Object{"lines": []Object{line}}
	if err := service.validateBusiness(t.Context(), snapshot); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"赠\n送", strings.Repeat("字", 51)} {
		line["business_type"] = value
		if err := service.validateBusiness(t.Context(), snapshot); contractStatus(err) != 400 || !strings.Contains(err.Error(), "不合法") {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		status      int
		list, write string
	}{{401, "智邦会话失效，请重新登录", "智邦会话失效，请重新登录"}, {403, "当前智邦账号无权查询该档案", "智邦拒绝该合同操作"}} {
		fake.bridgeErr = Fail(tc.status, "智邦拒绝请求")
		if _, err := service.lookup(t.Context(), "token", "SO-1", "客户"); contractStatus(err) != tc.status || err.Error() != tc.list {
			t.Fatal(err)
		}
		if _, err := service.document(t.Context(), "token", contractAddPath, Object{}); contractStatus(err) != tc.status || err.Error() != tc.write {
			t.Fatal(err)
		}
	}
}

func TestContractSubmitAddsOnceAttachesAndRechecksUnknownResult(t *testing.T) {
	db, err := OpenDB(filepath.Join(t.TempDir(), "contract.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	service := contractTestService(t)
	fake := &contractFakeCatalog{remote: 1}
	service.app = &App{DB: db, Catalog: fake}
	service.fields["freight_unit"], service.fields["freight_total"] = freightUnitKey, freightTotalKey
	enableSyntheticContractBinding(service)
	service.simulatedCapabilities.FreightAddVerified = true
	snapshot := Object{
		"zhibang_customer_id": "81",
		"zhibang_name":        "客户", "address": "地址", "total_cents": 3000, "freight_cents": 101, "freight_mode": "公司承担公司自付", "logistics_company": "顺丰",
		"header": map[string]any{"date": "2026-12-15", "invoice_type": "增值税专用发票（13%）", "invoice_tax_rate": 13, "invoice_plan": "immediate"},
		"lines": []any{
			map[string]any{"product_id": 1, "name": "A", "code": "A", "unit": "箱", "unit_id": 2, "quantity": 3, "price_cents": 1000, "discount_cents": 0, "freight_cents": 100, "gift": false, "business_type": "正常", "contract_unit": Object{"unit_name": "件", "source_factor": "1", "target_factor": "2", "quantity": "1.50", "price_cents": int64(2000), "amount_cents": int64(3000)}, "points": 10},
			map[string]any{"product_id": 2, "name": "B", "code": "A", "unit": "箱", "unit_id": 2, "quantity": 1, "price_cents": 0, "discount_cents": 0, "freight_cents": 1, "gift": true, "business_type": "赠送", "line_origin": "rule_gift", "discount_policy": "满赠", "contract_unit": Object{"unit_name": "件", "source_factor": "1", "target_factor": "2", "quantity": "0.50", "price_cents": int64(0), "amount_cents": int64(0)}, "points": 5},
		},
	}
	if _, valid := exactUnitPrice(100, 150); valid {
		t.Fatal("1.50 × 0.67 cannot preserve 100 cents")
	}
	first := Objects(snapshot["lines"])[0]
	first["contract_unit"] = Object{"unit_name": "件", "source_factor": "1", "target_factor": "3", "quantity": "1.00", "price_cents": int64(3000), "amount_cents": int64(3000)}
	fake.afterAdd = func(sent Object) {
		fake.contract = contractSyntheticDetail(sent)
		for _, row := range Objects(fake.contract["contractlist"]) {
			for _, key := range []string{contractBusiness, contractDiscount, "!B__SysCusmf_4023", "F1", "F2", "R1", "R2", "FM"} {
				row[key] = ""
			}
		}
	}
	encoded, _ := json.Marshal(snapshot)
	if _, err = db.Exec(`INSERT INTO orders(id,number,customer_id,state,created_at,return_revision,snapshot,total_cents,remark,request_body) VALUES('o1','SO-1',1,'pending','2026-12-15T00:00:00Z',0,?,3000,'','{}')`, string(encoded)); err != nil {
		t.Fatal(err)
	}
	user := Identity{Username: "u", Token: "token", Admin: true}
	revision := int64(0)
	current, err := service.Submit(context.Background(), user, "o1", &revision)
	if err != nil {
		t.Fatal(err)
	}
	if len(fake.added) != 1 || Obj(current["order"])["state"] != "approved" {
		t.Fatalf("state %+v", current["order"])
	}
	var number, remote string
	if err = db.QueryRow("SELECT zhibang_number,zhibang_id FROM contract_exports WHERE order_id='o1'").Scan(&number, &remote); err != nil || number != "SO-1" || remote != "1" {
		t.Fatalf("export %q %q %v", number, remote, err)
	}
	var count int
	if err = db.QueryRow("SELECT COUNT(*) FROM order_events WHERE order_id='o1' AND action='approved'").Scan(&count); err != nil || count != 1 {
		t.Fatal("approval event")
	}
	if err = db.QueryRow("SELECT COUNT(*) FROM rebate_entries WHERE order_id='o1'").Scan(&count); err != nil || count != 1 {
		t.Fatal("rebate entry")
	}
	sent := fake.added[0]
	gift := Objects(fake.contract["contractlist"])[1]
	if gift[contractDiscount] != "满赠" || gift[contractBusiness] != "赠送" || gift["!B__SysCusmf_4023"] != "顺丰" || gift["R2"] != "0.00" || gift[freightTotalKey] != "0.01" || gift[freightUnitKey] != "0.02" {
		t.Fatal(gift)
	}
	if _, leaked := contractSentItems(sent)[0][contractDiscount]; leaked {
		t.Fatal("bridge column in add")
	}
	if sent["!B__SysCusmf_3"] != json.Number("1.01") {
		t.Fatalf("policy %+v", sent)
	}

	fake.contract = nil
	fake.added = nil
	fake.afterAdd = nil
	fake.remote = 2
	if _, err = db.Exec(`INSERT INTO orders(id,number,customer_id,state,created_at,return_revision,snapshot,total_cents,remark,request_body) VALUES('o2','SO-2',1,'approved','2026-12-15T00:00:00Z',0,?,3000,'','{}')`, string(encoded)); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO order_events(order_id,actor,action,created_at) VALUES('o2','u','approved',?)`, Timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err = service.Submit(context.Background(), user, "o2", nil); err == nil {
		t.Fatal("unknown result must be refused")
	}
	if _, err = service.Submit(context.Background(), user, "o2", nil); err == nil || len(fake.added) != 1 {
		t.Fatalf("retry added again: %v %d", err, len(fake.added))
	}
	fake.contract = contractSyntheticDetail(fake.added[0])
	for _, row := range Objects(fake.contract["contractlist"]) {
		for _, key := range []string{contractBusiness, contractDiscount, "!B__SysCusmf_4023", "F1", "F2", "R1", "R2", "FM"} {
			row[key] = ""
		}
	}
	fake.skip = contractDiscount
	delete(Objects(fake.contract["contractlist"])[1], contractDiscount)
	if _, err = service.Submit(t.Context(), user, "o2", nil); contractStatus(err) != 409 {
		t.Fatalf("unbound result with missing 4089: %v", err)
	}
	fake.skip = ""
	Objects(fake.contract["contractlist"])[1][contractDiscount] = ""
	if _, err = service.Submit(context.Background(), user, "o2", nil); contractStatus(err) != 409 {
		t.Fatalf("unbound appearance was accepted: %v", err)
	}
	if err = db.QueryRow(`SELECT count(*) FROM contract_exports WHERE order_id='o2' AND zhibang_id IS NOT NULL`).Scan(&count); err != nil || count != 0 {
		t.Fatal("unbound contract attached", err)
	}
	if len(fake.added) != 1 {
		t.Fatal("submitted again after appearance")
	}
	fake.contract = nil
	fake.reject = true
	if _, err = db.Exec(`INSERT INTO orders(id,number,customer_id,state,created_at,snapshot,total_cents,request_body) VALUES('o3','SO-3',1,'approved','2026-12-15T00:00:00Z',?,3000,'{}')`, string(encoded)); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO order_events(order_id,actor,action,created_at) VALUES('o3','u','approved',?)`, Timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err = service.Submit(t.Context(), user, "o3", nil); contractStatus(err) != 422 {
		t.Fatal(err)
	}
	if err = db.QueryRow(`SELECT COUNT(*) FROM contract_exports WHERE order_id='o3'`).Scan(&count); err != nil || count != 0 {
		t.Fatal("rejected add produced an export", err)
	}
	if err = db.QueryRow(`SELECT COUNT(*) FROM contract_write_ledger WHERE order_id='o3' AND kind='add'`).Scan(&count); err != nil || count != 1 {
		t.Fatal("rejected add lost its write evidence", err)
	}
}
func contractSyntheticDetail(sent Object) Object {
	rows := []any{}
	for index, item := range contractSentItems(sent) {
		row := Object{"DUP": "", "DT": "", "Id": int64(index + 1), "Order1": item["ProductCode"], "UnitName": item["productUnitName"], "num1": item["Num"], "priceAfterTax": item["Price"], "Type1": item["ProductType"], "InvoiceType": item["InvoiceTypeName"], "Intro": item["Intro"]}
		for _, key := range []string{"Warehouse", "Points", "Jf", "!B__SysCusmf_4023", "F1", "F2", freightUnitKey, freightTotalKey, "R1", "R2", "FM", contractBase, contractDiscount, "TaxRate", "IsTax"} {
			if value, ok := item[key]; ok {
				row[key] = value
			}
		}
		rows = append(rows, row)
	}
	result := Object{"Htid": sent["HTId"], "CompanyName": sent["CompanyName"], "Intro4": sent["DeliveryAddress"], "Intro2": sent["Remark"], "InvoiceMode": sent["InvoiceMode"], "Money1": "30.00", "contractlist": rows}
	result["SpStatus"] = "无需审批"
	syntheticProtectedFields(result)
	if value, ok := sent["DeliveryWay"]; ok {
		result["Intro5"] = value
	}
	for _, key := range []string{"!B__SysCusmf_1", "!B__SysCusmf_2", "!B__SysCusmf_3", "!B__SysCusmf_4"} {
		if value, ok := sent[key]; ok {
			result[key] = value
		}
	}
	return result
}

func syntheticProtectedFields(doc Object) {
	if _, exists := doc["FkDays"]; !exists {
		doc["FkDays"] = json.Number("0")
	}
	for _, row := range Objects(doc["contractlist"]) {
		for _, suffix := range protectedColumns {
			key := "sysIcusIInheritIdIidI" + suffix
			if _, exists := row[key]; !exists {
				if suffix == "4103" {
					row[key] = ""
				} else {
					row[key] = json.Number("12")
				}
			}
		}
	}
}

func TestContractFulfillmentRoutes(t *testing.T) {
	db, err := OpenDB(filepath.Join(t.TempDir(), "fulfillment.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`INSERT INTO orders(id,number,customer_id,state,created_at,snapshot,total_cents,remark,request_body) VALUES('order','SO-1',1,'approved','2026-12-15T00:00:00Z','{}',0,'','{}');
	INSERT INTO contract_exports(order_id,external_number,zhibang_number,linked_at) VALUES('order','SO-1','HT1','2026-12-15T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	routes := Routes{}
	if err = RegisterContract(&App{DB: db, Mode: "demo"}, routes); err != nil {
		t.Fatal(err)
	}
	staff, customer := Identity{Admin: true}, Identity{CustomerID: 1}
	call := func(user Identity, method, body string, status int) Object {
		t.Helper()
		req := httptest.NewRequest(method, "/api/orders/order/fulfillment", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("id", "order")
		response := httptest.NewRecorder()
		err := routes[method+" /api/orders/{id}/fulfillment"](response, req, user)
		if err != nil {
			if contractStatus(err) != status {
				t.Fatalf("wanted %d got %v", status, err)
			}
			return nil
		}
		if response.Code != status {
			t.Fatalf("wanted %d got %d", status, response.Code)
		}
		var result Object
		if status == 200 && Decode(response.Body.Bytes(), &result) != nil {
			t.Fatal("invalid fulfillment response")
		}
		return result
	}
	if Obj(call(staff, "GET", "", 200)["production"])["status"] != "pending" {
		t.Fatal("expected pending")
	}
	call(Identity{CustomerID: 2}, "GET", "", 404)
	now := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	request := func(at time.Time, update string) string {
		return fmt.Sprintf(`{"contract_number":"HT1","contract_id":"19","source":"模拟导入","observed_at":%q,"update":%s}`, at.Format(time.RFC3339), update)
	}
	missing := `{"section":"failure","failed_section":"production","issue":"incomplete"}`
	call(staff, "POST", request(now, missing), 409)
	line := `{"id":"1","contract_id":"19","product_code":"P1","product_name":"商品","unit":"箱","quantity_millis":2500,"delivery_date":"2026-12-15"}`
	other := strings.NewReplacer(`"19"`, `"20"`, `"1"`, `"2"`).Replace(line)
	plan := `{"section":"production","plans":[{"id":"p1","number":"P1","title":"模拟计划","approval_status":"已审核","contract_ids":["20","19"],"lines":[` + line + `,` + other + `]}]}`
	for _, bad := range []string{`{"section":"production"}`, `{"section":"shipment","shipments":null}`, `{"section":"production","plans":[],"issue":null}`, strings.Replace(plan, "2026-12-15", "2026-02-30", 1), strings.Replace(plan, `"title":`, `"unknown":`, 1)} {
		call(staff, "POST", request(now, bad), 422)
	}
	call(customer, "POST", request(now, plan), 403)
	call(staff, "POST", request(now, plan), 204)
	call(staff, "POST", request(now, plan), 204)
	call(staff, "POST", request(now, missing), 409)
	call(staff, "POST", request(now.Add(-time.Second), plan), 409)
	call(staff, "POST", request(now.Add(time.Second), missing), 204)
	call(staff, "POST", request(now.Add(time.Second), missing), 204)
	result := Obj(call(staff, "GET", "", 200)["production"])
	if result["status"] != "error" || result["issue"] != "incomplete" || result["verified_at"] != now.Format(time.RFC3339) || len(Objects(result["entries"])) != 1 {
		t.Fatal(result)
	}
	entry := Objects(result["entries"])[0]
	if len(Objects(entry["lines"])) != 1 || len(entry["contract_ids"].([]any)) != 1 || entry["preplan_numbers"] == nil {
		t.Fatal(entry)
	}
	visible := Obj(call(customer, "GET", "", 200)["production"])
	public := Objects(visible["entries"])[0]
	if visible["issue"] != nil || visible["last_attempt_at"] != nil || public["title"] != nil || public["id"] != nil || Objects(public["lines"])[0]["contract_id"] != nil {
		t.Fatal(visible)
	}
	shipment := `{"section":"shipment","shipments":[{"id":"s1","number":"S1","shipped_date":"2026-12-14","lines":[` + other + `]}]}`
	call(staff, "POST", request(now, shipment), 400)
	call(staff, "POST", request(now, strings.Replace(shipment, "2026-12-14", "invalid", 1)), 422)
	call(staff, "POST", request(now, strings.Replace(shipment, other, line, 1)), 204)
	call(staff, "POST", request(now.Add(time.Second), `{"section":"shipment","shipments":[]}`), 204)
	if Obj(call(staff, "GET", "", 200)["shipment"])["status"] != "empty" {
		t.Fatal("expected empty")
	}
	call(staff, "POST", strings.Replace(request(now.Add(2*time.Second), plan), `"contract_id":"19"`, `"contract_id":"20"`, 1), 409)
}

func TestContractHistoricalSnapshotAndSparseReplay(t *testing.T) {
	service := contractTestService(t)
	unit := Object{"unit_name": "箱", "source_factor": "1", "target_factor": "1", "quantity": "1.00", "price_cents": int64(100), "amount_cents": int64(100)}
	line := Object{"code": "A", "name": "产品", "unit": "箱", "quantity": 1, "price_cents": 100, "discount_cents": 0, "business_type": "正常", "freight_cents": 100, "contract_unit": unit}
	clone := Object{"code": "A", "name": "产品", "unit": "箱", "quantity": 1, "price_cents": 100, "discount_cents": 0, "business_type": "促销", "contract_unit": unit}
	snapshot := Object{"zhibang_name": "客户", "header": Object{"date": "2026-12-15", "invoice_type": "增值税专用发票", "invoice_tax_rate": 13}, "lines": []Object{line, clone}}
	order := Object{"snapshot": snapshot, "remark": strings.Repeat("长", 201), "number": "SO-1"}
	payload, err := service.payload(t.Context(), order)
	if err != nil || payload["Remark"] != order["remark"] {
		t.Fatal(err)
	}
	if err = service.Validate(t.Context(), snapshot, Str(order["remark"])); contractStatus(err) != 400 {
		t.Fatal("new remark length not validated")
	}
	detail := contractSyntheticDetail(payload)
	detail["Money1"] = "2.00"
	rows := Objects(detail["contractlist"])
	for _, row := range rows {
		row[contractBusiness] = ""
		row["F2"] = ""
	}
	rows[1]["F2"] = "1.00"
	intent, err := service.buildSingleTreeFrozenIntent(1, 0, false, snapshot, payload, 200)
	if err != nil {
		t.Fatal(err)
	}
	if obs := EvaluateContract(StageFirst, intent, Wire{Endpoint: ContractEndpointDetail, TransportOutcome: TransportOutcomeOK, HTTP: 200, Parsed: detail}, nil); len(obs.Blockers) == 0 {
		t.Fatal("ambiguous protected clone accepted")
	}
	rows[1]["F2"] = ""
	if obs := EvaluateContract(StageFirst, intent, Wire{Endpoint: ContractEndpointDetail, TransportOutcome: TransportOutcomeOK, HTTP: 200, Parsed: detail}, nil); len(obs.Blockers) == 0 {
		t.Fatal("different-target clone accepted")
	}
	clone["business_type"] = "正常"
	clone["freight_cents"] = 100
	intentIdentical, err := service.buildSingleTreeFrozenIntent(1, 0, false, snapshot, payload, 200)
	if err != nil {
		t.Fatal(err)
	}
	if obs := EvaluateContract(StageFirst, intentIdentical, Wire{Endpoint: ContractEndpointDetail, TransportOutcome: TransportOutcomeOK, HTTP: 200, Parsed: detail}, nil); len(obs.Blockers) > 0 || obs.Binding == nil || obs.Binding.IndexToRowID[0] != 1 || obs.Binding.IndexToRowID[1] != 2 {
		t.Fatalf("interchangeable clone rejected: %+v", obs.Blockers)
	}
	delete(line, "contract_unit")
	if _, err = service.payload(t.Context(), order); contractStatus(err) != 409 {
		t.Fatal("missing contract_unit accepted")
	}
	for _, test := range []struct {
		raw  string
		want int64
	}{{"2.5", 2500}, {"1,234.567", 1234567}, {"1,23", 0}, {"1.0001", 0}, {"1000000000.001", 0}} {
		value, err := contractQuantityMilli(test.raw)
		if value != test.want || (err == nil) != (test.want > 0) {
			t.Fatal(test, value, err)
		}
	}
}

func TestDiscountDetailLegacyMapping(t *testing.T) {
	const unit = "sysIcusIInheritIdIidI4955"
	const total = "sysIcusIInheritIdIidI4962"
	service := contractUnmappedTestService(t, Object{"business_type": contractBusiness}, nil)
	for _, tc := range []struct {
		price, quantity, discount int64
		wantUnit, wantTotal       string
	}{
		{5300, 100, 0, "53.000000", "5300.00"},
		{0, 10, 0, "0.000000", "0.00"},
		{15500, 100, 0, "155.000000", "15500.00"},
		{100, 3, 200, "0.333333", "1.00"},
	} {
		line := Object{"price_cents": tc.price, "quantity": tc.quantity, "discount_cents": tc.discount, "rebate_cents": 50000}
		frozen, err := contractMainUnit(line, "件", "1", "1")
		if err != nil {
			t.Fatal(err)
		}
		line["contract_unit"] = frozen
		fields := service.bridgeValues(Object{}, line, tc.quantity*100)
		if fields[unit] != tc.wantUnit || fields[total] != tc.wantTotal {
			t.Errorf("price %d: got %v, want %s/%s", tc.price, fields, tc.wantUnit, tc.wantTotal)
		}
	}
	custom := contractUnmappedTestService(t, Object{"business_type": contractBusiness, "discounted_unit_price": "CustomPrice"}, nil)
	if custom.fields["discounted_unit_price"] != "CustomPrice" || custom.fields["discounted_total"] != total {
		t.Fatal(custom.fields)
	}
}
