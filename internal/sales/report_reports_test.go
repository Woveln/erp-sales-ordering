package sales

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

func TestReportSnapshot(t *testing.T) {
	db, err := OpenDB(filepath.Join(t.TempDir(), "report.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	app := App{DB: db, Web: t.TempDir()}
	routes := Routes{}
	if err := RegisterReport(&app, routes); err != nil {
		t.Fatal(err)
	}
	for index, actor := range []string{"甲", "乙"} {
		id := fmt.Sprint(index)
		snapshot := `{"customer_name":"客户","lines":[{"product_id":1,"name":"正品"},{"gift":true,"product_id":2,"quantity":3,"source_product_id":1,"unit":"箱","rule_source":"manual","business_type":"赠送"}]`
		if index == 0 {
			snapshot += `,"rebate_by_type":{"1":9007199254740993}}`
		} else {
			snapshot += "}"
		}
		if _, err := db.Exec(`INSERT INTO orders(id,number,customer_id,state,created_at,approved_at,snapshot,total_cents,request_body,created_by) VALUES(?,?,7,'approved','2026-01-31T23:00:00+08:00','2026-02-01T00:01:00+08:00',?,123,'{}',?)`, id, "SO"+id, snapshot, actor); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO rebate_entries(order_id,month,amount_cents,reason) VALUES(?,'2026-02',?,'测试')`, id, []int64{9007199254740993, -4}[index]); err != nil {
			t.Fatal(err)
		}
	}
	query := url.Values{"month": {"2026-02"}}
	report, err := reportRebates(t.Context(), db, query)
	if err != nil {
		t.Fatal(err)
	}
	groups := Objects(report["customers"])
	if len(groups) != 1 || Int(groups[0]["total_cents"]) != 9007199254740989 || groups[0]["by_type"].(map[int64]int64)[1] != 9007199254740989 {
		t.Fatal(report)
	}
	user := Identity{Username: "甲"}
	gifts, err := reportGifts(t.Context(), db, url.Values{"gift_origin": {"manual"}}, user, "")
	if err != nil || len(gifts) != 1 || gifts[0]["source_name"] != "正品" {
		t.Fatal(gifts, err)
	}
	if line := Obj(gifts[0]["line"]); line["business_type"] != "赠送" {
		t.Fatal(gifts[0])
	}
	for _, path := range []string{"/api/rebates", "/api/month-end/export"} {
		if err := routes["GET "+path](httptest.NewRecorder(), httptest.NewRequest("GET", path, nil), user); err == nil {
			t.Fatal(path)
		}
	}
	out := httptest.NewRecorder()
	if err := routes["GET /api/month-end/export"](out, httptest.NewRequest("GET", "/api/month-end/export?month=2026-02", nil), Identity{ReviewFinance: true}); err != nil {
		t.Fatal(err)
	}
	archive, err := zip.NewReader(bytes.NewReader(out.Body.Bytes()), int64(out.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	for index, expected := range []string{"90071992547409.89", "-0.04", "<v>6</v>", "手工赠送"} {
		file, err := archive.Open(fmt.Sprintf("xl/worksheets/sheet%d.xml", index+1))
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(file)
		file.Close()
		if err != nil || !strings.Contains(string(data), expected) {
			t.Fatal(index, expected, err)
		}
	}
}
