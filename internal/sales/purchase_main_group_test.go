package sales

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

type purchaseGroupStubCatalog struct {
	CatalogService
	raw string
	err error
}

func (stub *purchaseGroupStubCatalog) Bridge(context.Context, string, string, string, Object) (Object, error) {
	if stub.err != nil {
		return nil, stub.err
	}
	return Object{"raw": stub.raw}, nil
}

func TestPurchaseMainGroupStrictEvidence(t *testing.T) {
	validPage := `<table><tr><th>单位分组</th><th>单位</th><th>换算比例</th><th>采购主单位</th><th>停用</th></tr>` +
		`<tr><td>数量组</td><td>包</td><td>1</td><td>否</td><td>否</td></tr>` +
		`<tr><td>数量组</td><td>件</td><td>2包</td><td>是</td><td>否</td></tr></table>`
	singleExplicit := `<table><tr><th>单位分组</th><th>单位</th><th>换算比例</th><th>采购主单位</th><th>停用</th></tr>` +
		`<tr><td>数量组</td><td>包</td><td>1</td><td>是</td><td>否</td></tr></table>`
	singleUnmarked := `<table><tr><th>单位分组</th><th>单位</th><th>换算比例</th><th>采购主单位</th><th>停用</th></tr>` +
		`<tr><td>数量组</td><td>包</td><td>1</td><td></td><td>否</td></tr></table>`
	multiMain := `<table><tr><th>单位分组</th><th>单位</th><th>换算比例</th><th>采购主单位</th><th>停用</th></tr>` +
		`<tr><td>数量组</td><td>包</td><td>1</td><td>是</td><td>否</td></tr>` +
		`<tr><td>数量组</td><td>件</td><td>2包</td><td>是</td><td>否</td></tr></table>`
	disabledTarget := `<table><tr><th>单位分组</th><th>单位</th><th>换算比例</th><th>采购主单位</th><th>停用</th></tr>` +
		`<tr><td>数量组</td><td>包</td><td>1</td><td>否</td><td>否</td></tr>` +
		`<tr><td>数量组</td><td>件</td><td>2包</td><td>是</td><td>是</td></tr></table>`

	if _, err := (&App{}).purchaseMainGroup(t.Context(), Object{"id": 1}); err == nil {
		t.Fatal("nil catalog accepted")
	}
	if _, err := (&App{Catalog: &purchaseGroupStubCatalog{raw: validPage}}).purchaseMainGroup(t.Context(), nil); err == nil {
		t.Fatal("nil product accepted")
	}
	if _, err := (&App{Catalog: &purchaseGroupStubCatalog{err: errors.New("bridge down")}}).purchaseMainGroup(t.Context(), Object{"id": 1, "unit_id": 1, "units": []Object{{"unit_id": 1, "name": "包"}}}); err == nil {
		t.Fatal("bridge error ignored")
	}

	for _, tc := range []struct {
		name     string
		product  Object
		raw      string
		wantOK   bool
		wantName string
		wantID   int64
	}{
		{"valid multi-unit", Object{"id": 1, "unit_id": 1, "units": []Object{{"unit_id": 1, "name": "包"}, {"unit_id": 2, "name": "件"}}}, validPage, true, "件", 2},
		{"valid single explicit", Object{"id": 1, "unit_id": 1, "units": []Object{{"unit_id": 1, "name": "包"}}}, singleExplicit, true, "包", 1},
		{"single unmarked rejected", Object{"id": 1, "unit_id": 1, "units": []Object{{"unit_id": 1, "name": "包"}}}, singleUnmarked, false, "", 0},
		{"multi main rejected", Object{"id": 1, "unit_id": 1, "units": []Object{{"unit_id": 1, "name": "包"}, {"unit_id": 2, "name": "件"}}}, multiMain, false, "", 0},
		{"disabled target rejected", Object{"id": 1, "unit_id": 1, "units": []Object{{"unit_id": 1, "name": "包"}, {"unit_id": 2, "name": "件"}}}, disabledTarget, false, "", 0},
		{"missing raw rejected", Object{"id": 1, "unit_id": 1, "units": []Object{{"unit_id": 1, "name": "包"}}}, "", false, "", 0},
		{"invalid product id", Object{"id": 0, "unit_id": 1, "units": []Object{{"unit_id": 1, "name": "包"}}}, singleExplicit, false, "", 0},
		{"target absent from units", Object{"id": 1, "unit_id": 1, "units": []Object{{"unit_id": 1, "name": "包"}, {"unit_id": 2, "name": "袋"}}}, validPage, false, "", 0},
		{"target name duplicated", Object{"id": 1, "unit_id": 1, "units": []Object{{"unit_id": 1, "name": "包"}, {"unit_id": 2, "name": "件"}, {"unit_id": 3, "name": "件"}}}, validPage, false, "", 0},
		{"target id zero", Object{"id": 1, "unit_id": 1, "units": []Object{{"unit_id": 1, "name": "包"}, {"unit_id": 0, "name": "件"}}}, validPage, false, "", 0},
		{"target id negative", Object{"id": 1, "unit_id": 1, "units": []Object{{"unit_id": 1, "name": "包"}, {"unit_id": -2, "name": "件"}}}, validPage, false, "", 0},
		{"target id duplicated", Object{"id": 1, "unit_id": 1, "units": []Object{{"unit_id": 1, "name": "包"}, {"unit_id": 2, "name": "件"}, {"unit_id": 2, "name": "袋"}}}, validPage, false, "", 0},
		{"base id duplicated", Object{"id": 1, "unit_id": 1, "units": []Object{{"unit_id": 1, "name": "包"}, {"unit_id": 1, "name": "袋"}, {"unit_id": 2, "name": "件"}}}, validPage, false, "", 0},
		{"blank unit name", Object{"id": 1, "unit_id": 1, "units": []Object{{"unit_id": 1, "name": "   "}}}, singleExplicit, false, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := &App{Catalog: &purchaseGroupStubCatalog{raw: tc.raw}}
			group, err := app.purchaseMainGroup(t.Context(), tc.product)
			if (err == nil) != tc.wantOK {
				t.Fatalf("wantOK=%v group=%+v err=%v", tc.wantOK, group, err)
			}
			if tc.wantOK && (group.target != tc.wantName || group.targetID != tc.wantID) {
				t.Fatalf("got %+v want (%q, %d)", group, tc.wantName, tc.wantID)
			}
		})
	}
}

func TestCatalogDemoBridgeQuantityGroup(t *testing.T) {
	db, err := OpenDB(filepath.Join(t.TempDir(), "demo.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	app := &App{Mode: "demo", DB: db}
	if err = RegisterCatalog(app, Routes{}); err != nil {
		t.Fatal(err)
	}
	products, err := app.Catalog.Products(t.Context(), 1, nil, false)
	if err != nil || len(products) != 3 {
		t.Fatalf("products=%d err=%v", len(products), err)
	}
	for _, product := range products {
		group, err := app.purchaseMainGroup(t.Context(), product)
		if err != nil || group.target != "箱" || group.targetID != 1 || group.factors["箱"] != "1" {
			t.Fatalf("demo product %v: group=%+v err=%v", product["id"], group, err)
		}
	}
	unknown := Object{"id": int64(99), "unit_id": int64(1), "units": []Object{{"unit_id": int64(1), "name": "箱"}}}
	if _, err := app.purchaseMainGroup(t.Context(), unknown); err == nil {
		t.Fatal("unknown demo product should fail without quantity group evidence")
	}
	stubApp := &App{Mode: "demo", Catalog: &purchaseGroupStubCatalog{raw: ""}}
	if _, err := stubApp.purchaseMainGroup(t.Context(), products[0]); err == nil {
		t.Fatal("custom stub in demo mode must still provide explicit raw evidence")
	}
}
