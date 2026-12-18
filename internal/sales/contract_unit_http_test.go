package sales

import (
	"context"
	"strings"
	"testing"
)

type packContractCatalog struct{ *wiringHTTPCatalog }

func (catalog packContractCatalog) Products(context.Context, int64, []int64, bool) ([]Object, error) {
	return []Object{{"id": 1, "name": "模拟品", "code": "DEMO", "unit": "包", "unit_id": 1, "price_cents": 100, "units": []Object{{"unit_id": 1, "name": "包", "price_cents": 100}, {"unit_id": 2, "name": "件", "price_cents": 2000}}}}, nil
}

func (catalog packContractCatalog) Bridge(ctx context.Context, method, path, token string, body Object) (Object, error) {
	if method == "GET" && strings.HasPrefix(path, "/v1/raw?path=") {
		return Object{"raw": `<table><tr><th>单位分组</th><th>单位</th><th>换算比例</th><th>采购主单位</th><th>停用</th></tr>
 <tr><td>数量组</td><td>包</td><td>1</td><td>否</td><td>否</td></tr>
 <tr><td>数量组</td><td>件</td><td>20包</td><td>是</td><td>否</td></tr></table>`}, nil
	}
	return catalog.wiringHTTPCatalog.Bridge(ctx, method, path, token, body)
}

func TestContractUnitHTTP(t *testing.T) {
	for _, test := range []struct {
		name              string
		patches, approved int
	}{
		{"stable", 1, 1}, {"nameOnly", 1, 1}, {"textOnly", 1, 1},
		{"receiptConflict", 0, 0}, {"beforePatch", 0, 0},
		{"afterPatch", 1, 0}, {"lostID", 1, 0},
		{"name", 0, 0}, {"quantity", 0, 0}, {"price", 0, 0}, {"amount", 0, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			env := newWiringRealHTTPEnv(t, true, Object{"business_type": contractBusiness}, shippingPolicyStub{})
			env.app.Catalog = packContractCatalog{env.app.Catalog.(*wiringHTTPCatalog)}
			input := shippingOrderInput(nil, "pickup")
			input.Items[0].Quantity = 10
			input, err := env.preparedInput(shippingOwner(), input)
			if err != nil {
				t.Fatal(err)
			}
			created, err := env.app.createOrder(t.Context(), shippingOwner(), input, false)
			if err != nil {
				t.Fatal(err)
			}
			id := Str(Obj(created["order"])["id"])
			onAdd := env.catalog.onAdd
			env.catalog.onAdd = func(body Object) {
				onAdd(body)
				env.catalog.contract["Money1"] = "10.00"
				if test.name == "receiptConflict" {
					Objects(env.catalog.contract["contractlist"])[0]["Unit"] = "2"
				}
			}
			reads, patches := 0, 0
			env.catalog.onPatch = func() { patches++ }
			env.catalog.detailOverride = func(detail Object) Object {
				reads++
				row := Objects(detail["contractlist"])[0]
				row["Unit"] = "2"
				switch test.name {
				case "nameOnly":
					delete(row, "Unit")
				case "textOnly":
					delete(row, "UnitName")
					row["Unit"] = "件"
				case "receiptConflict":
					row["Unit"] = "999"
				case "beforePatch":
					if reads == 2 {
						row["Unit"] = "999"
					}
				case "afterPatch":
					if patches > 0 {
						row["Unit"] = "999"
					}
				case "lostID":
					if patches > 0 {
						delete(row, "Unit")
					}
				case "name":
					row["UnitName"] = "包"
				case "quantity":
					row["num1"] = "0.51"
				case "price":
					row["priceAfterTax"] = "20.01"
				case "amount":
					detail["Money1"] = "10.01"
				}
				return detail
			}
			for round := range 2 {
				if round == 1 {
					if err := env.db.Close(); err != nil {
						t.Fatal(err)
					}
					db, err := OpenDB(env.dbPath)
					if err != nil {
						t.Fatal(err)
					}
					defer db.Close()
					env.app.DB = db
					service := *env.contract
					env.app.Contract, env.contract = &service, &service
				}
				revision := int64(0)
				_, submitErr := env.contract.Submit(t.Context(), shippingFinance(), id, &revision)
				if test.approved == 0 && contractStatus(submitErr) != 409 {
					t.Fatalf("round=%d expected conflict, got %v", round, submitErr)
				}
				var approved int
				if err := env.app.DB.QueryRow(`SELECT count(*) FROM order_events WHERE order_id=? AND action='approved'`, id).Scan(&approved); err != nil {
					t.Fatal(err)
				}
				env.catalog.mu.Lock()
				adds, writes, details := len(env.catalog.added), patches, reads
				env.catalog.mu.Unlock()
				if adds != 1 || writes != test.patches || approved != test.approved || (round == 0 && (submitErr == nil) != (approved == 1)) {
					t.Fatalf("round=%d add/read/patch/approve=%d/%d/%d/%d err=%v", round, adds, details, writes, approved, submitErr)
				}
			}
			item := contractSentItems(env.catalog.added[0])[0]
			if item["productUnitName"] != "件" || contractText(item["Num"]) != "0.50" || contractText(item["Price"]) != "20.0" {
				t.Fatalf("sent=%v", item)
			}
		})
	}
}
