package sales

import "testing"

func TestDesign88IdentityDriftMustFreeze(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(Object)
	}{
		{name: "detail_ord", mutate: func(detail Object) { detail["Ord"] = "99" }},
		{name: "detail_row_ord", mutate: func(detail Object) {
			rows := Objects(detail["contractlist"])
			rows[0]["Ord"] = "99"
		}},
		{name: "detail_customer_id", mutate: func(detail Object) { detail["CustomerId"] = "99" }},
		{name: "detail_customer_alias_conflict", mutate: func(detail Object) {
			detail["CompanyId"] = "7"
			detail["CustomerId"] = "99"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newShippingTestEnv(t)
			env.catalog.detailOverride = func(detail Object) Object {
				tc.mutate(detail)
				return detail
			}
			prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(shippingSelectionFixture(), "delivery"))
			if err != nil {
				t.Fatal(err)
			}
			created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
			if err != nil {
				t.Fatal(err)
			}
			id := Str(Obj(created["order"])["id"])
			_, _ = shippingFinanceApprove(env, id)
			if got := len(shippingCatalogAdds(env)); got != 1 {
				t.Fatalf("detail identity must not rebuild contract, expected exactly one initial add, got %d", got)
			}
			_, _, _, put, patches := env.bridge.counts()
			if put != 0 || patches != 0 {
				t.Fatalf("identity drift must block address/detail writes, put=%d patches=%d", put, patches)
			}
			var linked, approved, rebates int
			if err := env.app.DB.QueryRow("SELECT COUNT(*) FROM contract_exports WHERE order_id=? AND zhibang_id IS NOT NULL", id).Scan(&linked); err != nil {
				t.Fatal(err)
			}
			if err := env.app.DB.QueryRow("SELECT COUNT(*) FROM order_events WHERE order_id=? AND action='approved'", id).Scan(&approved); err != nil {
				t.Fatal(err)
			}
			if err := env.app.DB.QueryRow("SELECT COUNT(*) FROM rebate_entries WHERE order_id=?", id).Scan(&rebates); err != nil {
				t.Fatal(err)
			}
			if linked != 0 || approved != 0 || rebates != 0 {
				t.Fatalf("identity drift must block association, linked=%d approved=%d rebates=%d", linked, approved, rebates)
			}
		})
	}
}

func TestDesign88PostDetailMoneyDriftMustFreeze(t *testing.T) {
	for _, selected := range []bool{false, true} {
		t.Run(map[bool]string{false: "without_shipping", true: "with_shipping"}[selected], func(t *testing.T) {
			env := newShippingTestEnv(t)
			var selection *shippingSelection
			if selected {
				selection = shippingSelectionFixture()
			}
			input := shippingOrderInput(selection, "delivery")
			prepared, err := env.preparedInput(shippingOwner(), input)
			if err != nil {
				t.Fatal(err)
			}
			env.catalog.onAdd = func(Object) {
				rows := Objects(env.catalog.contract["contractlist"])
				if len(rows) > 0 {
					rows[0][contractBusiness] = ""
				}
			}
			patchesSeen := 0
			env.catalog.onPatch = func() {
				patchesSeen++
				env.catalog.contract["Money1"] = "999.00"
			}
			created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
			if err != nil {
				t.Fatal(err)
			}
			id := Str(Obj(created["order"])["id"])
			_, _ = shippingFinanceApprove(env, id)
			_, _, _, put, _ := env.bridge.counts()
			if selected && put != 0 {
				t.Fatalf("post-detail amount drift must prevent address PUT, got %d", put)
			}
			if patchesSeen == 0 {
				t.Fatal("positive control did not reach detail patch")
			}
			var linked, approved, rebates int
			if err := env.app.DB.QueryRow("SELECT COUNT(*) FROM contract_exports WHERE order_id=? AND zhibang_id IS NOT NULL", id).Scan(&linked); err != nil {
				t.Fatal(err)
			}
			if err := env.app.DB.QueryRow("SELECT COUNT(*) FROM order_events WHERE order_id=? AND action='approved'", id).Scan(&approved); err != nil {
				t.Fatal(err)
			}
			if err := env.app.DB.QueryRow("SELECT COUNT(*) FROM rebate_entries WHERE order_id=?", id).Scan(&rebates); err != nil {
				t.Fatal(err)
			}
			if linked != 0 || approved != 0 || rebates != 0 {
				t.Fatalf("post-detail amount drift must block side effects, linked=%d approved=%d rebates=%d", linked, approved, rebates)
			}
		})
	}
}

func TestDesign88AfterShippingMoneyDriftMustFreeze(t *testing.T) {
	env := newShippingTestEnv(t)
	prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(shippingSelectionFixture(), "delivery"))
	if err != nil {
		t.Fatal(err)
	}
	created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
	if err != nil {
		t.Fatal(err)
	}
	id := Str(Obj(created["order"])["id"])
	changed := false
	env.bridge.afterPut = func() {
		if !changed {
			env.catalog.contract["Money1"] = "999.00"
			changed = true
		}
	}
	_, _ = shippingFinanceApprove(env, id)
	if !changed {
		t.Fatal("positive control did not issue address PUT")
	}
	var linked, approved, rebates int
	if err := env.app.DB.QueryRow("SELECT COUNT(*) FROM contract_exports WHERE order_id=? AND zhibang_id IS NOT NULL", id).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	if err := env.app.DB.QueryRow("SELECT COUNT(*) FROM order_events WHERE order_id=? AND action='approved'", id).Scan(&approved); err != nil {
		t.Fatal(err)
	}
	if err := env.app.DB.QueryRow("SELECT COUNT(*) FROM rebate_entries WHERE order_id=?", id).Scan(&rebates); err != nil {
		t.Fatal(err)
	}
	if linked != 0 || approved != 0 || rebates != 0 {
		t.Fatalf("post-shipping amount drift must block side effects, linked=%d approved=%d rebates=%d", linked, approved, rebates)
	}
}

func TestDesign88AddressIdentityConflictMustFreeze(t *testing.T) {
	env := newShippingTestEnv(t)
	prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(shippingSelectionFixture(), "delivery"))
	if err != nil {
		t.Fatal(err)
	}
	created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
	if err != nil {
		t.Fatal(err)
	}
	id := Str(Obj(created["order"])["id"])
	env.bridge.setState(shippingBridgeState{CustomerOverride: "8"})
	_, _ = shippingFinanceApprove(env, id)
	_, _, _, put, patches := env.bridge.counts()
	if put != 0 || patches != 0 {
		t.Fatalf("address identity conflict must block writes, put=%d patches=%d", put, patches)
	}
}

func TestDesign88RestartOrdinalDriftMustFreeze(t *testing.T) {
	env := newShippingTestEnv(t)
	prepared, err := env.preparedInput(shippingOwner(), shippingOrderInput(nil, "delivery"))
	if err != nil {
		t.Fatal(err)
	}
	created, err := env.app.createOrder(t.Context(), shippingOwner(), prepared, false)
	if err != nil {
		t.Fatal(err)
	}
	id := Str(Obj(created["order"])["id"])
	if _, err := env.app.DB.Exec("CREATE TRIGGER stop_attach BEFORE UPDATE OF zhibang_id ON contract_exports BEGIN SELECT RAISE(ABORT,'stop'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := shippingFinanceApprove(env, id); err == nil {
		t.Fatal("expected attach interruption")
	}
	if _, err := env.app.DB.Exec("DROP TRIGGER stop_attach"); err != nil {
		t.Fatal(err)
	}
	env.catalog.remote = "49"
	restarted := env.restart()
	_, _ = shippingFinanceApprove(restarted, id)
	var linked, approved, rebates int
	if err := restarted.app.DB.QueryRow("SELECT COUNT(*) FROM contract_exports WHERE order_id=? AND zhibang_id IS NOT NULL", id).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	if err := restarted.app.DB.QueryRow("SELECT COUNT(*) FROM order_events WHERE order_id=? AND action='approved'", id).Scan(&approved); err != nil {
		t.Fatal(err)
	}
	if err := restarted.app.DB.QueryRow("SELECT COUNT(*) FROM rebate_entries WHERE order_id=?", id).Scan(&rebates); err != nil {
		t.Fatal(err)
	}
	if linked != 0 || approved != 0 || rebates != 0 {
		t.Fatalf("ordinal drift must remain frozen, linked=%d approved=%d rebates=%d", linked, approved, rebates)
	}
	var reason, observed, confirmed string
	if err := restarted.app.DB.QueryRow("SELECT conflict_reason,observed_ord,confirmed_ord FROM contract_claims WHERE order_id=?", id).Scan(&reason, &observed, &confirmed); err != nil {
		t.Fatal(err)
	}
	if reason != "contract_identity_mismatch" || confirmed != "48" {
		t.Fatalf("ordinal drift was not sticky: reason=%q observed=%q confirmed=%q", reason, observed, confirmed)
	}
}

func TestDesign88Probe(t *testing.T) {
	for _, mode := range []string{"sameOrd", "lostConflict", "collision", "customer", "ord", "duplicate", "drift", "restart", "manual", "postIdentity", "ordinary", "plain"} {
		t.Run(mode, func(t *testing.T) {
			e := newShippingTestEnv(t)
			sel := shippingSelectionFixture()
			if mode == "plain" {
				sel = nil
			}
			p, err := e.preparedInput(shippingOwner(), shippingOrderInput(sel, "delivery"))
			if err != nil {
				t.Fatal(err)
			}
			v, err := e.app.createOrder(t.Context(), shippingOwner(), p, false)
			if err != nil {
				t.Fatal(err)
			}
			o := Obj(v["order"])
			id := Str(o["id"])
			sql := func(s string) {
				if _, err := e.app.DB.Exec(s); err != nil {
					t.Fatal(err)
				}
			}
			patches := 0
			e.catalog.onPatch = func() {
				patches++
				if mode == "drift" {
					e.bridge.setState(shippingBridgeState{})
				}
				if mode == "postIdentity" {
					e.bridge.setState(shippingBridgeState{OrdOverride: "49"})
				}
			}
			run := func() {
				view, err := shippingFinanceApprove(e, id)
				a, b := shippingContractEvents(t, e, id)
				_, _, g, u, _ := e.bridge.counts()
				var link, status, reason string
				e.app.DB.QueryRow("SELECT zhibang_id FROM contract_exports WHERE order_id=?", id).Scan(&link)
				e.app.DB.QueryRow("SELECT status,reason FROM contract_shipping_progress WHERE order_id=?", id).Scan(&status, &reason)
				t.Logf("add=%d get=%d put=%d patch=%d link=%q approvals=%d rebates=%d db=%s/%s view=%v err=%v", len(shippingCatalogAdds(e)), g, u, patches, link, a, b, status, reason, Obj(view["order"])["shipping_status"], err)
			}
			switch mode {
			case "collision", "sameOrd", "lostConflict":
				if mode == "lostConflict" {
					sql("CREATE TRIGGER lost BEFORE UPDATE ON contract_shipping_progress WHEN NEW.status='conflict' BEGIN SELECT RAISE(ABORT,'lost'); END")
				}
				e.catalog.contract = Object{"Htid": o["number"], "CompanyName": "模拟客户"}
				run()
				e.catalog.contract = nil
				if mode == "collision" {
					e.catalog.remote = "49"
				}
			case "customer":
				e.bridge.setState(shippingBridgeState{CustomerOverride: "8"})
			case "ord":
				e.bridge.setState(shippingBridgeState{OrdOverride: "49"})
			case "duplicate":
				e.bridge.setState(shippingBridgeState{Raw: `{"ok":true,"ord":48,"customer_id":8,"customer_id":7,"shipping_address":null}`})
			case "ordinary":
				e.bridge.setState(shippingBridgeState{Present: true})
			case "drift":
				sql("CREATE TRIGGER drift BEFORE UPDATE ON contract_shipping_progress WHEN NEW.status='conflict' BEGIN SELECT RAISE(ABORT,'drift'); END")
			case "restart", "manual":
				sql("CREATE TRIGGER done BEFORE UPDATE ON contract_shipping_progress WHEN NEW.detail_status='completed' BEGIN SELECT RAISE(ABORT,'done'); END")
				sql("CREATE TRIGGER link BEFORE UPDATE OF zhibang_id ON contract_exports BEGIN SELECT RAISE(ABORT,'link'); END")
				run()
				sql("DROP TRIGGER done")
				sql("DROP TRIGGER link")
				e.app.DB.Close()
				e = e.restart()
				if mode == "manual" {
					Objects(e.catalog.contract["contractlist"])[0][contractBusiness] = "促销"
				}
			}
			run()
			if mode == "manual" {
				t.Log("after manual correction", Objects(e.catalog.contract["contractlist"])[0][contractBusiness])
			}
		})
	}
}
