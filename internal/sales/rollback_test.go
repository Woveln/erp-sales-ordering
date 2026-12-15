package sales

import (
	"bufio"
	"bytes"
	"database/sql"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func demoProcess(test *testing.T, binary, path string) (func(string, Object, int) Object, func()) {
	test.Helper()
	process := exec.CommandContext(test.Context(), binary, "--mode", "demo", "--port", "0", "--db-path", path, "--insecure-http")
	process.Env = []string{"PATH=" + os.Getenv("PATH")}
	output, err := process.StdoutPipe()
	if err != nil {
		test.Fatal(err)
	}
	process.Stderr = os.Stderr
	if err = process.Start(); err != nil {
		test.Fatal(err)
	}
	stop := func() {
		if process.ProcessState == nil {
			process.Process.Kill()
			process.Wait()
		}
	}
	test.Cleanup(stop)
	line, err := bufio.NewReader(output).ReadString('\n')
	base := strings.TrimSpace(strings.TrimPrefix(line, "Sales ordering: "))
	if err != nil || !strings.HasPrefix(base, "http://127.0.0.1:") {
		test.Fatal(binary, line, err)
	}
	client := http.Client{Timeout: 10 * time.Second}
	var cookie *http.Cookie
	call := func(route string, body Object, status int) Object {
		test.Helper()
		method := "GET"
		var data io.Reader
		if body != nil {
			method = "POST"
			data = strings.NewReader(jsonText(body))
		}
		req, err := http.NewRequest(method, base+route, data)
		if err != nil {
			test.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		resp, err := client.Do(req)
		if err != nil {
			test.Fatal(err)
		}
		defer resp.Body.Close()
		if values := resp.Cookies(); len(values) > 0 {
			cookie = values[0]
		}
		raw, err := io.ReadAll(resp.Body)
		var result Object
		if err != nil || resp.StatusCode != status || Decode(raw, &result) != nil {
			test.Fatalf("%s %s %d %s %v", filepath.Base(binary), route, resp.StatusCode, raw, err)
		}
		return result
	}
	call("/api/auth/login", Object{"username": "admin", "password": "demo-sales-admin"}, 200)
	return call, stop
}

func TestBinaryRollback(test *testing.T) {
	goBin, rustBin := os.Getenv("SALES_TEST_GO_BIN"), os.Getenv("SALES_TEST_RUST_BIN")
	if goBin == "" || rustBin == "" {
		test.Skip("需指定 SALES_TEST_GO_BIN 和 SALES_TEST_RUST_BIN")
	}
	for _, version := range []string{"fresh", "v16"} {
		for _, pair := range [][2]string{{goBin, rustBin}, {rustBin, goBin}} {
			test.Run(version+"-"+filepath.Base(pair[0]), func(test *testing.T) {
				path := filepath.Join(test.TempDir(), "demo.sqlite")
				if version == "v16" {
					old, err := sql.Open("sqlite3", path)
					if err != nil {
						test.Fatal(err)
					}
					if err = migrate(old, 16); err != nil {
						test.Fatal(err)
					}
					if _, err = old.Exec(`INSERT INTO admin_members(username) VALUES('reviewer')`); err != nil {
						test.Fatal(err)
					}
					old.Close()
				}
				input := Object{"request_id": UUID(), "customer_id": 1, "header": Object{"invoice_type": "不开票", "invoice_tax_rate": 0}, "items": []Object{{"product_id": 1, "quantity": 10, "freight_unit_cents": 75, "row_key": "箱装"}}, "remark": "测试 & 复核"}
				var reference, created Object
				for _, binary := range pair {
					call, stop := demoProcess(test, binary, path)
					before, err := os.ReadFile(path)
					if err != nil {
						test.Fatal(err)
					}
					result := call("/api/admin/rules", nil, 500)
					after, err := os.ReadFile(path)
					if err != nil || !bytes.Equal(before, after) || jsonText(result) != `{"error":"数据库操作失败"}` {
						test.Fatal(result, err)
					}
					test.Log(filepath.Base(binary), "GET /api/admin/rules 500", jsonText(result), "SQLite unchanged")
					quote := call("/api/quote", input, 200)
					if reference == nil {
						reference = quote
						input["expected"] = quote
					} else if !reflect.DeepEqual(reference, quote) {
						test.Errorf("quote mismatch\n%s\n%s", jsonText(reference), jsonText(quote))
					}
					view := call("/api/orders", input, 200)
					if created == nil {
						created = view
					} else if !reflect.DeepEqual(created, view) {
						test.Errorf("retry mismatch\n%s\n%s", jsonText(created), jsonText(view))
					}
					stop()
				}
				db, err := OpenDB(path)
				if err != nil {
					test.Fatal(err)
				}
				defer db.Close()
				var orders, history, reviewers int
				if err = db.QueryRow(`SELECT count(*),(SELECT count(*) FROM _sqlx_migrations WHERE success=1),(SELECT count(*) FROM accounts WHERE username='reviewer' AND role='admin') FROM orders`).Scan(&orders, &history, &reviewers); err != nil || orders != 1 || history != 24 || version == "v16" && reviewers != 1 {
					test.Fatal(orders, history, reviewers, err)
				}
			})
		}
	}
}
