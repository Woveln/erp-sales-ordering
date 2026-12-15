package sales

import (
	"bufio"
	"bytes"
	"database/sql"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBinaryConnectionProbe(test *testing.T) {
	goBin, rustBin := os.Getenv("SALES_TEST_GO_BIN"), os.Getenv("SALES_TEST_RUST_BIN")
	if goBin == "" || rustBin == "" {
		test.Skip("需指定 SALES_TEST_GO_BIN 和 SALES_TEST_RUST_BIN")
	}
	manifest := os.Getenv("CONTRACT_TEST_STACK_MANIFEST")
	if manifest == "" {
		testConnectionProbe(test, rustBin, goBin, nil)
		return
	}
	data, err := os.ReadFile(manifest)
	var servers Object
	if err != nil || Decode(data, &servers) != nil {
		test.Fatal("无法读取模拟栈清单", err)
	}
	addr := httptest.NewServer(http.NotFoundHandler())
	addr.Close()
	bridge := exec.CommandContext(test.Context(), os.Getenv("MOCK_TEST_BRIDGE_BIN"))
	bridge.Env = []string{"PATH=" + os.Getenv("PATH"), "ZB_BIND=" + strings.TrimPrefix(addr.URL, "http://"), "ZB_BASE_URL=http://127.0.0.1:1", "ZB_STATE_DIR=" + test.TempDir(), "ZB_WEB_USER=mock", "ZB_WEB_PASSWORD=mock-password", "ZB_API_USER=mock", "ZB_API_PASSWORD=mock-password", "ZB_ACCESS_TOKEN=mock-bridge-token"}
	if err := bridge.Start(); err != nil {
		test.Fatal(err)
	}
	defer func() { bridge.Process.Kill(); bridge.Wait() }()
	for _, server := range []struct{ name, address string }{{"disconnected", addr.URL}, {"connected", Str(servers["bridge"])}} {
		test.Run(server.name, func(test *testing.T) {
			target, err := url.Parse(server.address)
			if err != nil || target.Hostname() != "127.0.0.1" || target.Scheme != "http" {
				test.Fatal("无效模拟网关")
			}
			client := http.Client{Timeout: 2 * time.Second}
			deadline := time.Now().Add(12 * time.Second)
			for {
				if time.Now().After(deadline) {
					test.Fatal("未观察到预期 Bridge 登录状态")
				}
				req, _ := http.NewRequest("GET", server.address+"/v1/session", nil)
				req.Header.Set("Authorization", "Bearer mock-bridge-token")
				response, err := client.Do(req)
				if err == nil {
					var session Object
					body, readErr := io.ReadAll(response.Body)
					response.Body.Close()
					if readErr != nil || response.StatusCode != 200 || Decode(body, &session) != nil || Obj(session["session"])["login_count"] == nil {
						test.Fatal("无法验证 Bridge 登录状态")
					}
					count := Int(Obj(session["session"])["login_count"])
					if (count > 0) == (server.name == "connected") {
						test.Logf("Bridge login_count=%d", count)
						break
					}
				}
				time.Sleep(100 * time.Millisecond)
			}
			testConnectionProbe(test, rustBin, goBin, httputil.NewSingleHostReverseProxy(target))
		})
	}
}

func testConnectionProbe(test *testing.T, rustBin, goBin string, proxy http.Handler) {
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		if req.Method != "GET" || req.URL.Path != "/v1/session" {
			test.Errorf("unexpected %s %s", req.Method, req.URL.Path)
		}
		requests.Add(1)
		if proxy != nil {
			proxy.ServeHTTP(writer, req)
			return
		}
		writer.WriteHeader(200)
	}))
	defer upstream.Close()
	unreachable := httptest.NewServer(http.NotFoundHandler())
	unreachable.Close()
	const password = "mock-test-admin"
	hash, err := hashPassword(password)
	if err != nil {
		test.Fatal(err)
	}
	for _, binary := range []string{rustBin, goBin} {
		test.Run(filepath.Base(binary), func(test *testing.T) {
			path := filepath.Join(test.TempDir(), "probe.sqlite")
			db, err := OpenDB(path)
			if err != nil {
				test.Fatal(err)
			}
			defer db.Close()
			if _, err = db.Exec(`INSERT INTO accounts VALUES('customer','customer',1,'模拟客户',?,'now','admin')`, hash); err != nil {
				test.Fatal(err)
			}
			process := exec.CommandContext(test.Context(), binary, "--mode", "zhibang", "--port", "0", "--insecure-http", "--db-path", path, "--zhibang-url", upstream.URL)
			process.Env = []string{"PATH=" + os.Getenv("PATH"), "SALES_ADMIN_PASSWORD_HASH=" + hash, "ZHIBANG_BRIDGE_TOKEN=mock-bridge-token"}
			output, err := process.StdoutPipe()
			if err != nil {
				test.Fatal(err)
			}
			process.Stderr = os.Stderr
			if err = process.Start(); err != nil {
				test.Fatal(err)
			}
			defer func() { process.Process.Kill(); process.Wait() }()
			line, err := bufio.NewReader(output).ReadString('\n')
			base := strings.TrimSpace(strings.TrimPrefix(line, "Sales ordering: "))
			if err != nil || !strings.HasPrefix(base, "http://127.0.0.1:") {
				test.Fatal(line, err)
			}
			client := http.Client{Timeout: 15 * time.Second}
			for _, role := range []string{"anonymous", "customer", "admin"} {
				var cookie *http.Cookie
				if role != "anonymous" {
					login, err := client.Post(base+"/api/auth/login", "application/json", strings.NewReader(jsonText(Object{"username": role, "password": password})))
					if err != nil {
						test.Fatal(err)
					}
					login.Body.Close()
					if login.StatusCode != 200 || len(login.Cookies()) == 0 {
						test.Fatal(login.StatusCode)
					}
					cookie = login.Cookies()[0]
				}
				for _, sample := range []struct {
					body    string
					status  int
					message string
				}{
					{`{}`, 422, deserializePrefix + "missing field `url` at line 1 column 2"},
					{`{"url":null}`, 422, deserializePrefix + "url: invalid type: null, expected a string at line 1 column 11"},
					{`{"url":1}`, 422, deserializePrefix + "url: invalid type: integer `1`, expected a string at line 1 column 8"},
					{"", 400, syntaxPrefix + "EOF while parsing a value at line 1 column 0"},
					{`{"url":""}`, 200, ""},
					{jsonText(Object{"url": upstream.URL}), 200, ""},
					{jsonText(Object{"url": unreachable.URL}), 502, `{"error":"无法连接智邦、连接测试超时或响应超限"}`},
				} {
					digest := rejectionDigest(test, db)
					before, err := os.ReadFile(path)
					if err != nil {
						test.Fatal(err)
					}
					previous := requests.Load()
					req, err := http.NewRequest("POST", base+"/api/admin/zhibang-settings/test", strings.NewReader(sample.body))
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
					body, err := io.ReadAll(resp.Body)
					resp.Body.Close()
					if err != nil {
						test.Fatal(err)
					}
					if role == "anonymous" {
						sample.status, sample.message = 401, `{"error":"请登录"}`
					} else if role != "admin" && (sample.status == 200 || sample.status == 502) {
						sample.status, sample.message = 403, `{"error":"当前账号无权执行此操作"}`
					}
					var calls int32
					if sample.status == 200 {
						calls = 1
						var data Object
						if Decode(body, &data) != nil || jsonText(data) != `{"endpoint":"/v1/session","http_status":200,"reachable":true,"token_valid":true}` {
							test.Fatal(string(body))
						}
					} else if string(body) != sample.message {
						test.Errorf("%s %s: %s", role, sample.body, body)
					}
					after, err := os.ReadFile(path)
					if err != nil || !bytes.Equal(before, after) || digest != rejectionDigest(test, db) || resp.StatusCode != sample.status || requests.Load()-previous != calls {
						test.Errorf("%s %s: HTTP %d, upstream calls %d, database unchanged %t", role, sample.body, resp.StatusCode, requests.Load()-previous, bytes.Equal(before, after))
					}
				}
			}
		})
	}
}

func demoProcess(test *testing.T, binary, path string) (func(string, any, int) Object, func()) {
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
	call := func(route string, body any, status int) Object {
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

func TestBinaryReceiptReplay(test *testing.T) {
	goBin, rustBin := os.Getenv("SALES_TEST_GO_BIN"), os.Getenv("SALES_TEST_RUST_BIN")
	if goBin == "" || rustBin == "" {
		test.Skip("需指定 SALES_TEST_GO_BIN 和 SALES_TEST_RUST_BIN")
	}
	for _, pair := range [][2]string{{goBin, rustBin}, {rustBin, goBin}} {
		test.Run(filepath.Base(pair[0]), func(test *testing.T) {
			path := filepath.Join(test.TempDir(), "replay.sqlite")
			remarks := []string{"甲\u2028乙", "甲\u2029乙", `甲\u2028乙\u2029`, "\\\u2028\\\\\u2029\\u2028"}
			var orders, edits []Object
			for pass, binary := range pair {
				call, stop := demoProcess(test, binary, path)
				for index, remark := range remarks {
					if pass == 0 {
						input := Object{"request_id": UUID(), "customer_id": 1, "header": Object{"invoice_type": "不开票", "invoice_tax_rate": 0}, "items": []Object{{"product_id": 1, "quantity": 10, "freight_unit_cents": 75}}, "remark": remark}
						input["expected"] = call("/api/quote", input, 200)
						orders = append(orders, input)
					}
					input := orders[index]
					id := Str(input["request_id"])
					if pass == 1 {
						input["request_id"] = []string{strings.ToUpper(id), strings.ReplaceAll(id, "-", ""), "{" + id + "}", "urn:uuid:" + id}[index]
						call("/api/quote", input, 200)
					}
					order := Obj(call("/api/orders", input, 200)["order"])
					if order["id"] != id {
						test.Fatal(order["id"], id)
					}
					input["remark"] = remark + "更改"
					call("/api/orders", input, 409)
					input["remark"] = remark
					if pass == 0 {
						returned := Obj(call("/api/orders/"+id+"/actions", "return", 200)["order"])
						edited := maps.Clone(input)
						edited["request_id"] = UUID()
						edits = append(edits, Object{"return_revision": returned["return_revision"], "input": edited})
					}
					edit := edits[index]
					if pass == 1 {
						Obj(edit["input"])["request_id"] = strings.ReplaceAll(Str(Obj(edit["input"])["request_id"]), "-", "")
					}
					call("/api/orders/"+id+"/resubmit", edit, 200)
					Obj(edit["input"])["remark"] = remark + "更改"
					call("/api/orders/"+id+"/resubmit", edit, 409)
					Obj(edit["input"])["remark"] = remark
				}
				stop()
			}
			db, err := OpenDB(path)
			if err != nil {
				test.Fatal(err)
			}
			defer db.Close()
			for _, query := range []string{"SELECT count(*) FROM orders", "SELECT sum(last_seq) FROM order_number_counters", "SELECT count(*) FROM order_resubmissions", "SELECT count(*) FROM freight_manual_entries"} {
				var count int
				if err := db.QueryRow(query).Scan(&count); err != nil || count != len(remarks) {
					test.Fatal(query, count, err)
				}
			}
		})
	}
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
				if err = db.QueryRow(`SELECT count(*),(SELECT count(*) FROM _sqlx_migrations WHERE success=1),(SELECT count(*) FROM accounts WHERE username='reviewer' AND role='admin') FROM orders`).Scan(&orders, &history, &reviewers); err != nil || orders != 1 || history != 25 || version == "v16" && reviewers != 1 {
					test.Fatal(orders, history, reviewers, err)
				}
			})
		}
	}
}
