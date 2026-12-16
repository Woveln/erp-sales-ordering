package sales

import "testing"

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
