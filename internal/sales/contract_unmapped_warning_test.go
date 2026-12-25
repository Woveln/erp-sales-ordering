package sales

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	assets "github.com/Woveln/erp-sales-ordering"
)

type unmappedPolicy struct {
	shippingPolicyStub
	rebate  bool
	freight bool
}

func (policy unmappedPolicy) Resolve(_ context.Context, _ *sql.Tx, _ int64, _ string, refs []PolicyRef, _ string) (Policies, error) {
	perUnit := int64(86)
	result := Policies{
		Rebates: make([]map[int64]RebateHit, len(refs)),
		Gifts:   make([][]GiftHit, len(refs)),
		Remarks: map[int64]string{},
		Freight: map[freightUnit]int64{},
	}
	if policy.rebate {
		for index := range refs {
			result.Rebates[index] = map[int64]RebateHit{1: {PerUnitCents: &perUnit, Source: "customer_product"}}
		}
	}
	if policy.freight {
		result.Freight[freightUnit{product: 1}] = 100
	}
	return result, nil
}

func unmappedSnapshot() Object {
	return Object{
		"rebate_cents":  int64(300),
		"freight_cents": int64(400),
		"lines": []Object{
			{"gift": false, "rebate_cents": int64(200), "freight_cents": int64(300)},
			{"gift": false, "rebate_cents": int64(100), "freight_cents": int64(100)},
		},
	}
}

func contractUnmappedTestService(t *testing.T, detailFields, policyFields Object) *contractService {
	t.Helper()
	raw, err := assets.Files.ReadFile("zhibang-contract-defaults.json")
	if err != nil {
		t.Fatal(err)
	}
	var write Object
	if err := json.Unmarshal(raw, &write); err != nil {
		t.Fatal(err)
	}
	write["detail_fields"] = detailFields
	values := map[string]string{
		"ZHIBANG_CONTRACT_WRITE":       contractJSONText(write),
		"ZHIBANG_CATALOG_FIELDS":       `{"product_id":"ord","unit_id":"unitjb","unit_names":"units"}`,
		"ZHIBANG_CONTRACT_LIST_FIELDS": `{"number":"Htbh","customer":"Khmc","id":"Id"}`,
	}
	if len(policyFields) > 0 {
		values["ZHIBANG_CONTRACT_POLICY_FIELDS"] = contractJSONText(policyFields)
	}
	service, err := contractConfigure(values, true)
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func contractJSONText(value Object) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

func TestContractUnmappedWarningsMatrix(t *testing.T) {
	defaultFields := Object{"points": "Points", "business_type": contractBusiness}
	cases := []struct {
		name        string
		fields      Object
		policy      Object
		snapshot    Object
		want        int
		contains    []string
		notContains []string
	}{
		{
			name:   "default config reports rebate once per column",
			fields: defaultFields,
			snapshot: Object{
				"lines": []Object{
					{"gift": false, "rebate_cents": int64(200), "freight_cents": int64(0)},
					{"gift": false, "rebate_cents": int64(100), "freight_cents": int64(0)},
				},
			},
			want:     1,
			contains: []string{"智邦合同明细未映射单件返利与合计返利列", "仅在本系统记录，合同头是否记录取决于合同策略字段配置"},
		},
		{
			name:     "minimal policy config reports rebate and freight",
			fields:   Object{"business_type": contractBusiness, "points": "Points"},
			policy:   Object{"rebate_amount": "!B__SysCusmf_1", "gift_summary": "!B__SysCusmf_2", "freight_amount": "!B__SysCusmf_3"},
			snapshot: unmappedSnapshot(),
			want:     2,
			contains: []string{"未映射单件返利与合计返利列", "未映射单件运费与合计运费列", "已写入智邦合同头并在本系统记录"},
		},
		{
			name:   "zero values do not warn",
			fields: defaultFields,
			snapshot: Object{
				"rebate_cents": int64(0), "freight_cents": int64(0),
				"lines": []Object{{"gift": false, "rebate_cents": int64(0), "freight_cents": int64(0)}},
			},
			want: 0,
		},
		{
			name:   "partial rebate mapping only warns missing total with mapped header wording",
			fields: Object{"business_type": contractBusiness, "freight_unit": "F1", "freight_total": "F2", "rebate_unit": "R1"},
			policy: Object{"rebate_amount": "!B__SysCusmf_1", "gift_summary": "!B__SysCusmf_2", "freight_amount": "!B__SysCusmf_3"},
			snapshot: Object{
				"lines": []Object{{"gift": false, "rebate_cents": int64(10), "freight_cents": int64(0)}},
			},
			want:        1,
			contains:    []string{"智邦合同明细未映射合计返利列", "已写入智邦合同头并在本系统记录", "单件返利列已映射但补写/落库结果以订单回读告警为准", "rebate_total"},
			notContains: []string{"运费"},
		},
		{
			name:   "partial freight mapping only warns missing unit and keeps policy wording",
			fields: Object{"business_type": contractBusiness, "freight_total": "F2", "rebate_unit": "R1"},
			policy: Object{"rebate_amount": "!B__SysCusmf_1", "gift_summary": "!B__SysCusmf_2"},
			snapshot: Object{
				"lines": []Object{{"gift": false, "rebate_cents": int64(0), "freight_cents": int64(10)}},
			},
			want:        1,
			contains:    []string{"智邦合同明细未映射单件运费列", "仅在本系统记录，合同头是否记录取决于合同策略字段配置", "合计运费列已映射但补写/落库结果以订单回读告警为准", "freight_unit"},
			notContains: []string{"返利"},
		},
		{
			name:   "fully mapped rebate and freight do not warn",
			fields: Object{"business_type": contractBusiness, "rebate_unit": "R1", "rebate_total": "R2", "freight_unit": "F1", "freight_total": "F2"},
			snapshot: Object{
				"lines": []Object{{"gift": false, "rebate_cents": int64(10), "freight_cents": int64(10)}},
			},
			want: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			service := contractUnmappedTestService(t, tc.fields, tc.policy)
			warnings := service.unmappedWarnings(tc.snapshot)
			if len(warnings) != tc.want {
				t.Fatalf("warnings=%d %+v", len(warnings), warnings)
			}
			joined := ""
			for _, warning := range warnings {
				if warning.Code != "detail_field" || warning.SnapshotIndex != -1 {
					t.Fatalf("warning shape %+v", warning)
				}
				joined += warning.Message + "\n"
			}
			for _, text := range tc.contains {
				if !strings.Contains(joined, text) {
					t.Fatalf("missing %q in %q", text, joined)
				}
			}
			for _, text := range tc.notContains {
				if strings.Contains(joined, text) {
					t.Fatalf("unexpected %q in %q", text, joined)
				}
			}
			notes := service.unmapped(tc.snapshot)
			if len(notes) != tc.want {
				t.Fatalf("notes=%d", len(notes))
			}
			for _, note := range notes {
				if note.kind != "detail_field" {
					t.Fatalf("note kind %+v", note)
				}
			}
		})
	}
}

func wiringUnmappedEnv(t *testing.T, detailFields, policyFields Object, policy PolicyService) *shippingTestEnv {
	t.Helper()
	env := newShippingTestEnv(t)
	service := contractUnmappedTestService(t, detailFields, policyFields)
	service.headers["recipient"] = "DeliveryRecipient"
	service.headers["recipient_phone"] = "DeliveryPhone"
	service.simulatedCapabilities = env.contract.simulatedCapabilities
	service.app = env.app
	env.catalog.onAdd = func(Object) {
		for _, row := range Objects(env.catalog.contract["contractlist"]) {
			for _, key := range []string{"discounted_unit_price", "discounted_total", "receipt_amount"} {
				if name := Str(service.fields[key]); name != "" {
					row[name] = ""
				}
			}
		}
	}
	env.app.Contract = service
	service.simulatedCapabilities.ProtectedReadMapping = simulatedReadMapping(service)
	env.app.Policy = policy
	env.contract = service
	return env
}

func unmappedPreviewNotes(t *testing.T, env *shippingTestEnv, id string) []string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/orders/"+id+"/contract-preview", nil)
	req.SetPathValue("id", id)
	writer := httptest.NewRecorder()
	if err := env.contract.preview(writer, req, shippingOwner()); err != nil {
		t.Fatal(err)
	}
	var body Object
	if err := json.Unmarshal(writer.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	notes := []string{}
	switch items := body["contract_write_notes"].(type) {
	case []any:
		for _, item := range items {
			notes = append(notes, Str(item))
		}
	case []string:
		notes = append(notes, items...)
	default:
		t.Fatalf("unexpected contract_write_notes %T", body["contract_write_notes"])
	}
	return notes
}

func storedUnmappedNotes(t *testing.T, env *shippingTestEnv, id string) []string {
	t.Helper()
	rows, err := env.app.DB.Query(`SELECT kind || '|' || detail FROM contract_write_notes WHERE order_id=? ORDER BY rowid`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	notes := []string{}
	for rows.Next() {
		var note string
		if err = rows.Scan(&note); err != nil {
			t.Fatal(err)
		}
		notes = append(notes, note)
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	return notes
}

func createUnmappedOrder(t *testing.T, env *shippingTestEnv, direct bool) string {
	t.Helper()
	draft := shippingOrderInput(nil, "pickup")
	draft.Items[0].Quantity = 4
	env.catalog.detailOverride = func(detail Object) Object {
		detail["Money1"] = "40.00"
		return detail
	}
	env.catalog.addOverride = func(_ Object, detail Object) (Object, error) {
		return Object{"Code": 200, "Data": env.catalog.detailOverride(detail)}, nil
	}
	input, err := env.preparedInput(shippingOwner(), draft)
	if err != nil {
		t.Fatal(err)
	}
	order, err := env.app.createOrder(t.Context(), shippingOwner(), input, direct)
	if err != nil {
		t.Fatal(err)
	}
	id := input.RequestID
	if direct {
		if Obj(order["order"])["state"] != "approved" {
			t.Fatalf("direct order not approved: %+v", order)
		}
		return id
	}
	if Str(Obj(order["order"])["state"]) != "pending" {
		t.Fatalf("approval order not pending: %+v", order)
	}
	revision := int64(0)
	if _, err = env.contract.Submit(t.Context(), shippingFinance(), id, &revision); err != nil {
		t.Fatal(err)
	}
	return id
}

func checkUnmappedDetail(t *testing.T, env *shippingTestEnv, id string, expected ...string) {
	t.Helper()
	for _, user := range []Identity{shippingOwner(), shippingFinance(), {Username: "sales"}, {CustomerID: 7}, {Username: "other", Token: "token"}} {
		req := httptest.NewRequest(http.MethodGet, "/api/orders/"+id, nil)
		req.SetPathValue("id", id)
		writer := httptest.NewRecorder()
		err := env.app.orderDetail(writer, req, user)
		if user.Username == "other" {
			if contractStatus(err) != 404 {
				t.Fatalf("other staff access: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			Notes []string `json:"contract_write_notes"`
		}
		if err := json.Unmarshal(writer.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if user.Token == "" {
			if body.Notes != nil || strings.Contains(writer.Body.String(), "未映射") || contractStatus(env.contract.preview(httptest.NewRecorder(), req, user)) != 403 {
				t.Fatal("restricted viewer received contract information")
			}
			continue
		}
		if body.Notes == nil || !slices.Equal(body.Notes, expected) {
			t.Fatalf("detail notes %v, want %v", body.Notes, expected)
		}
	}
}

func TestContractUnmappedWarningsPersistAndPreviewForBothEntries(t *testing.T) {
	defaultFields := Object{"points": "Points", "business_type": contractBusiness}
	minimalPolicy := Object{"rebate_amount": "!B__SysCusmf_1", "gift_summary": "!B__SysCusmf_2", "freight_amount": "!B__SysCusmf_3"}
	for _, entry := range []struct {
		name   string
		direct bool
	}{{"direct", true}, {"approval", false}} {
		t.Run(entry.name+"/default", func(t *testing.T) {
			env := wiringUnmappedEnv(t, defaultFields, Object{}, unmappedPolicy{rebate: true})
			patches := 0
			env.catalog.onPatch = func() { patches++ }
			id := createUnmappedOrder(t, env, entry.direct)
			checkUnmappedDetail(t, env, id, "智邦合同明细未映射单件返利与合计返利列")
			var rebate, freight int64
			if err := env.app.DB.QueryRow(`SELECT json_extract(snapshot,'$.lines[0].rebate_cents'),json_extract(snapshot,'$.lines[0].freight_cents') FROM orders WHERE id=?`, id).Scan(&rebate, &freight); err != nil {
				t.Fatal(err)
			}
			if rebate != 344 || freight != 0 {
				t.Fatalf("fixture missing local policy values: rebate=%d freight=%d", rebate, freight)
			}
			stored := storedUnmappedNotes(t, env, id)
			if len(stored) != 1 {
				t.Fatalf("stored notes=%d %v", len(stored), stored)
			}
			for _, note := range stored {
				if !strings.HasPrefix(note, "detail_field|") {
					t.Fatalf("note kind %q", note)
				}
			}
			joined := strings.Join(stored, "\n")
			if !strings.Contains(joined, "未映射单件返利与合计返利列") || strings.Count(joined, "仅在本系统记录，合同头是否记录取决于合同策略字段配置") != 1 {
				t.Fatalf("stored wording %q", joined)
			}
			preview := unmappedPreviewNotes(t, env, id)
			if len(preview) != 1 || strings.Join(preview, "\n") != strings.ReplaceAll(joined, "detail_field|", "") {
				t.Fatalf("preview notes=%v stored=%v", preview, stored)
			}
			if entry.direct {
				if _, err := env.contract.submitWithEntry(t.Context(), shippingOwner(), id, nil, ContractEntryDirectCreate); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := env.contract.Submit(t.Context(), shippingFinance(), id, nil); err != nil {
					t.Fatal(err)
				}
			}
			checkUnmappedDetail(t, env, id, "智邦合同明细未映射单件返利与合计返利列")
			if len(shippingCatalogAdds(env)) != 1 || patches != 1 {
				t.Fatalf("adds=%d patches=%d", len(shippingCatalogAdds(env)), patches)
			}
			if repeat := storedUnmappedNotes(t, env, id); len(repeat) != 1 {
				t.Fatalf("repeat writes duplicated notes: %v", repeat)
			}
		})
		t.Run(entry.name+"/minimal", func(t *testing.T) {
			env := wiringUnmappedEnv(t, Object{"business_type": contractBusiness}, minimalPolicy, unmappedPolicy{rebate: true, freight: true})
			id := createUnmappedOrder(t, env, entry.direct)
			stored := storedUnmappedNotes(t, env, id)
			if len(stored) != 2 {
				t.Fatalf("stored notes=%d %v", len(stored), stored)
			}
			joined := strings.Join(stored, "\n")
			if !strings.Contains(joined, "未映射单件返利与合计返利列") || !strings.Contains(joined, "未映射单件运费与合计运费列") || strings.Count(joined, "已写入智邦合同头并在本系统记录") != 2 {
				t.Fatalf("stored wording %q", joined)
			}
			if preview := unmappedPreviewNotes(t, env, id); len(preview) != 2 {
				t.Fatalf("preview notes=%v", preview)
			}
			if entry.direct {
				if _, err := env.contract.submitWithEntry(t.Context(), shippingOwner(), id, nil, ContractEntryDirectCreate); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := env.contract.Submit(t.Context(), shippingFinance(), id, nil); err != nil {
					t.Fatal(err)
				}
			}
			checkUnmappedDetail(t, env, id, "智邦合同明细未映射单件返利与合计返利列", "智邦合同明细未映射单件运费与合计运费列")
			if repeat := storedUnmappedNotes(t, env, id); len(repeat) != 2 {
				t.Fatalf("repeat writes duplicated notes: %v", repeat)
			}
		})
	}
}

func TestContractUnmappedWarningsMinimalPartialAndZero(t *testing.T) {
	minimalPolicy := Object{"rebate_amount": "!B__SysCusmf_1", "gift_summary": "!B__SysCusmf_2", "freight_amount": "!B__SysCusmf_3"}
	for _, entry := range []struct {
		name   string
		direct bool
	}{{"direct", true}, {"approval", false}} {
		t.Run(entry.name+"/partial", func(t *testing.T) {
			fields := Object{"business_type": contractBusiness, "rebate_unit": "R1", "freight_total": "F2"}
			env := wiringUnmappedEnv(t, fields, minimalPolicy, unmappedPolicy{rebate: true, freight: true})
			id := createUnmappedOrder(t, env, entry.direct)
			checkUnmappedDetail(t, env, id, "智邦合同明细未映射合计返利列", "智邦合同明细未映射单件运费列")
			stored := storedUnmappedNotes(t, env, id)
			if len(stored) != 2 {
				t.Fatalf("stored notes=%d %v", len(stored), stored)
			}
			joined := strings.Join(stored, "\n")
			if !strings.Contains(joined, "未映射合计返利列") || !strings.Contains(joined, "单件返利列已映射但补写/落库结果以订单回读告警为准") || !strings.Contains(joined, "已写入智邦合同头并在本系统记录") {
				t.Fatalf("rebate partial wording %q", joined)
			}
			if !strings.Contains(joined, "未映射单件运费列") || !strings.Contains(joined, "合计运费列已映射但补写/落库结果以订单回读告警为准") || !strings.Contains(joined, "已写入智邦合同头并在本系统记录") {
				t.Fatalf("freight partial wording %q", joined)
			}
			if preview := unmappedPreviewNotes(t, env, id); len(preview) != 2 {
				t.Fatalf("preview notes=%v", preview)
			}
		})
		t.Run(entry.name+"/zero", func(t *testing.T) {
			env := wiringUnmappedEnv(t, Object{"business_type": contractBusiness}, Object{}, shippingPolicyStub{})
			id := createUnmappedOrder(t, env, entry.direct)
			checkUnmappedDetail(t, env, id)
			if stored := storedUnmappedNotes(t, env, id); len(stored) != 0 {
				t.Fatalf("zero policy produced notes: %v", stored)
			}
			if preview := unmappedPreviewNotes(t, env, id); len(preview) != 0 {
				t.Fatalf("zero policy preview notes=%v", preview)
			}
		})
	}
}
