package sales

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type sqliteGateContext struct {
	context.Context
	entered chan struct{}
	resume  chan struct{}
	used    atomic.Bool
}

func (gate *sqliteGateContext) Done() <-chan struct{} {
	if !gate.used.Load() && strings.Contains(string(debug.Stack()), "sqlite3.go:") && !gate.used.Swap(true) {
		close(gate.entered)
		<-gate.resume
	}
	return gate.Context.Done()
}

func catalogPutURL(testingT *testing.T, service *catalogService, targetURL string) {
	testingT.Helper()
	req := httptest.NewRequest("PUT", "/api/admin/zhibang-settings", strings.NewReader(fmt.Sprintf(`{"url":%q}`, targetURL)))
	req.Header.Set("Content-Type", "application/json")
	if err := service.connection(httptest.NewRecorder(), req, Identity{Username: "admin", Admin: true}); err != nil {
		testingT.Fatalf("switch source to %s failed: %v", targetURL, err)
	}
}

func catalogSeedPolicyDirectory(service *catalogService) {
	service.ttl = time.Minute
	directory := &service.current.Load().directory
	directory.mu.Lock()
	directory.at = time.Now()
	directory.cached = &catalogSnapshot{
		customers: []Object{{"id": int64(1), "name": "模拟甲"}},
		products:  []Object{{"id": int64(9), "name": "模拟点心", "code": "P", "units": map[int64]string{1: "件"}}},
	}
	directory.mu.Unlock()
}

func catalogTableCount(testingT *testing.T, service *catalogService, table string) int {
	testingT.Helper()
	var count int
	if err := service.app.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil {
		testingT.Fatalf("count %s: %v", table, err)
	}
	return count
}

func TestCatalogOptionsSameSourceLatePublishBusiness(testingT *testing.T) {
	var calls atomic.Int32
	service := catalogFixtureHTTP(testingT, func(writer http.ResponseWriter, req *http.Request) {
		if req.URL.Path != catalogBusinessPath {
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		switch calls.Add(1) {
		case 1:
			fmt.Fprint(writer, `{"options":[{"value":"赠送"},{"value":"促销"}]}`)
		case 2:
			fmt.Fprint(writer, `{"options":[{"value":"赠送"}]}`)
		default:
			writer.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	originURL := service.URL()
	gate := &sqliteGateContext{Context: testingT.Context(), entered: make(chan struct{}), resume: make(chan struct{})}
	olderDone := make(chan Object, 1)
	go func() { olderDone <- service.BusinessTypes(gate, true) }()
	select {
	case <-gate.entered:
	case <-time.After(time.Second):
		testingT.Fatal("did not hit sqlite gate for first business refresh")
	}
	newer := service.BusinessTypes(testingT.Context(), true)
	close(gate.resume)
	<-olderDone

	if strings.Contains(jsonText(newer), `"value":"促销"`) || !strings.Contains(jsonText(newer), `"value":"赠送"`) {
		testingT.Fatalf("newer business refresh unexpected: %#v", newer)
	}
	warm := service.BusinessTypes(testingT.Context(), false)
	if warm["stale"] == true || strings.Contains(jsonText(warm), `"value":"促销"`) || !strings.Contains(jsonText(warm), `"value":"赠送"`) {
		testingT.Fatalf("warm business read unexpected: %#v", warm)
	}
	raw, err := service.stored(testingT.Context(), "zhibang_business_type_options")
	if err != nil {
		testingT.Fatal(err)
	}
	if strings.Contains(raw, "促销") || !strings.Contains(raw, "赠送") {
		testingT.Fatalf("late business publish overwrote disk: %s", raw)
	}

	catalogPutURL(testingT, service, originURL)
	catalogSeedPolicyDirectory(service)
	offline := service.BusinessTypes(testingT.Context(), false)
	if offline["stale"] != true || strings.Contains(jsonText(offline), `"value":"促销"`) || !strings.Contains(jsonText(offline), `"value":"赠送"`) {
		testingT.Fatalf("offline same-source rebuild unexpected: %#v", offline)
	}

	routes := policyRoutes(testingT, service.app.DB, service)
	giftValue := `"no_auto_gift":false,"enabled":true,"tiers":[{"buy_quantity":1,"gift_product_id":9,"gift_quantity":2,"label":"拆分","repeat":true,"split":[{"quantity":1,"business_type":"赠送"},{"quantity":1,"business_type":"促销"}]}]`
	postStatus, postResult := policyCall(testingT, routes["POST /api/admin/gift-rules"], "POST", "/api/admin/gift-rules", nil, `{"scope":"customer","customer_id":1,"product_id":9,`+giftValue+`}`)
	if postStatus != 400 || catalogTableCount(testingT, service, "rule_audit") != 0 {
		testingT.Fatalf("manual POST accepted revoked option: status=%d result=%#v audits=%d", postStatus, postResult, catalogTableCount(testingT, service, "rule_audit"))
	}
	putBody := `{"product_id":9,"gift":{"op":"save","expected":null,"value":{` + giftValue + `}},"freights":[{"unit_id":1,"expected_revision":null,"expected_unit_cents":null,"unit_cents":100}]}`
	putStatus, putResult := policyCall(testingT, routes["PUT /api/admin/customer-policies/{customer_id}"], "PUT", "/api/admin/customer-policies/1", map[string]string{"customer_id": "1"}, putBody)
	if putStatus != 400 || catalogTableCount(testingT, service, "rule_audit") != 0 || catalogTableCount(testingT, service, "customer_product_freight") != 0 {
		testingT.Fatalf("manual PUT accepted revoked option: status=%d result=%#v audits=%d freights=%d", putStatus, putResult, catalogTableCount(testingT, service, "rule_audit"), catalogTableCount(testingT, service, "customer_product_freight"))
	}
}

func TestCatalogOptionsSameSourceLatePublishLogistics(testingT *testing.T) {
	var calls atomic.Int32
	service := catalogFixtureHTTP(testingT, func(writer http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/v1/logistics-companies" {
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		switch calls.Add(1) {
		case 1:
			fmt.Fprint(writer, `{"companies":[{"name":"L1"}]}`)
		case 2:
			fmt.Fprint(writer, `{"companies":[{"name":"L2"}]}`)
		default:
			writer.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	originURL := service.URL()
	gate := &sqliteGateContext{Context: testingT.Context(), entered: make(chan struct{}), resume: make(chan struct{})}
	olderDone := make(chan Object, 1)
	go func() { olderDone <- service.Logistics(gate, true) }()
	select {
	case <-gate.entered:
	case <-time.After(time.Second):
		testingT.Fatal("did not hit sqlite gate for first logistics refresh")
	}
	state := &service.current.Load().logistics
	state.mu.Lock()
	state.forced = time.Now().Add(-16 * time.Second)
	state.mu.Unlock()
	newer := service.Logistics(testingT.Context(), true)
	close(gate.resume)
	<-olderDone

	if !strings.Contains(jsonText(newer), `"value":"L2"`) {
		testingT.Fatalf("newer logistics refresh unexpected: %#v", newer)
	}
	warm := service.Logistics(testingT.Context(), false)
	if warm["stale"] == true || !strings.Contains(jsonText(warm), `"value":"L2"`) || strings.Contains(jsonText(warm), `"value":"L1"`) {
		testingT.Fatalf("warm logistics read unexpected: %#v", warm)
	}
	raw, err := service.stored(testingT.Context(), "zhibang_logistics_companies")
	if err != nil {
		testingT.Fatal(err)
	}
	if !strings.Contains(raw, "L2") || strings.Contains(raw, "L1") {
		testingT.Fatalf("late logistics publish overwrote disk: %s", raw)
	}

	catalogPutURL(testingT, service, originURL)
	offline := service.Logistics(testingT.Context(), false)
	if offline["stale"] != true || !strings.Contains(jsonText(offline), `"value":"L2"`) || strings.Contains(jsonText(offline), `"value":"L1"`) {
		testingT.Fatalf("offline logistics rebuild lost newer value: %#v", offline)
	}
}

func TestCatalogOptionsSourceSwitchWaitsForPersistAndAllowsHTTP(testingT *testing.T) {
	for _, logistics := range []bool{false, true} {
		testingT.Run(fmt.Sprintf("logistics_%t", logistics), func(testingT *testing.T) {
			service := catalogFixtureHTTP(testingT, func(writer http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(writer, `{"options":[{"value":"A"}],"companies":[{"name":"A"}]}`)
			})
			serverB := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(writer, `{"options":[{"value":"B"}],"companies":[{"name":"B"}]}`)
			}))
			gate := &sqliteGateContext{Context: testingT.Context(), entered: make(chan struct{}), resume: make(chan struct{})}
			persistDone := make(chan Object, 1)
			go func() { persistDone <- service.options(gate, logistics, true) }()
			select {
			case <-gate.entered:
			case <-time.After(time.Second):
				testingT.Fatal("did not hit sqlite gate")
			}
			switched := make(chan struct{})
			go func() {
				catalogPutURL(testingT, service, serverB.URL)
				close(switched)
			}()
			select {
			case <-switched:
				testingT.Fatal("source switch completed before in-flight persist finished")
			case <-time.After(40 * time.Millisecond):
			}
			close(gate.resume)
			<-persistDone
			<-switched

			freshB := service.options(testingT.Context(), logistics, true)
			if !strings.Contains(jsonText(freshB), `"value":"B"`) {
				testingT.Fatalf("source B refresh failed: %#v", freshB)
			}
			serverB.Close()
			catalogPutURL(testingT, service, serverB.URL)
			offlineB := service.options(testingT.Context(), logistics, false)
			if offlineB["stale"] != true || !strings.Contains(jsonText(offlineB), `"value":"B"`) || strings.Contains(jsonText(offlineB), `"value":"A"`) {
				testingT.Fatalf("offline source B fallback unexpected: %#v", offlineB)
			}
		})

		testingT.Run(fmt.Sprintf("http_outside_lock_%t", logistics), func(testingT *testing.T) {
			httpEntered, httpRelease := make(chan struct{}), make(chan struct{})
			service := catalogFixtureHTTP(testingT, func(writer http.ResponseWriter, _ *http.Request) {
				close(httpEntered)
				<-httpRelease
				fmt.Fprint(writer, `{"options":[{"value":"A"}],"companies":[{"name":"A"}]}`)
			})
			serverB := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(writer, `{"options":[{"value":"B"}],"companies":[{"name":"B"}]}`)
			}))
			defer serverB.Close()

			fetchDone := make(chan Object, 1)
			go func() { fetchDone <- service.options(testingT.Context(), logistics, true) }()
			select {
			case <-httpEntered:
			case <-time.After(time.Second):
				testingT.Fatal("HTTP request did not start")
			}
			catalogPutURL(testingT, service, serverB.URL)
			close(httpRelease)
			late := <-fetchDone
			if late["degraded"] != true {
				testingT.Fatalf("late in-flight response after switch must degrade: %#v", late)
			}
			freshB := service.options(testingT.Context(), logistics, true)
			if !strings.Contains(jsonText(freshB), `"value":"B"`) {
				testingT.Fatalf("source B refresh after HTTP switch failed: %#v", freshB)
			}
		})
	}
}

func TestCatalogOptionsStaleResponseDoesNotPolluteAndBlocksManualRevoked(testingT *testing.T) {
	for _, mode := range []string{"stale", "degraded", "failure", "empty", "logistics_stale", "logistics_degraded", "logistics_failure", "logistics_empty"} {
		testingT.Run(mode, func(testingT *testing.T) {
			logistics := strings.HasPrefix(mode, "logistics_")
			kind := strings.TrimPrefix(mode, "logistics_")
			var calls atomic.Int32
			service := catalogFixtureHTTP(testingT, func(writer http.ResponseWriter, _ *http.Request) {
				switch calls.Add(1) {
				case 1:
					fmt.Fprint(writer, `{"options":[{"value":"A"}],"companies":[{"name":"L"}]}`)
				case 2:
					if kind == "failure" {
						writer.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					if kind == "empty" {
						fmt.Fprint(writer, `{"options":[],"companies":[]}`)
						return
					}
					fmt.Fprintf(writer, `{"%s":true,"options":[{"value":"B"}],"companies":[{"name":"L2"}]}`, kind)
				default:
					writer.WriteHeader(http.StatusServiceUnavailable)
				}
			})
			originURL := service.URL()
			first := service.options(testingT.Context(), logistics, true)
			wantValue := "A"
			badValue := "B"
			if logistics {
				wantValue = "L"
				badValue = "L2"
				state := &service.current.Load().logistics
				state.mu.Lock()
				state.forced = time.Now().Add(-16 * time.Second)
				state.mu.Unlock()
			}
			if first["stale"] == true || first["degraded"] == true || !strings.Contains(jsonText(first), `"value":"`+wantValue+`"`) {
				testingT.Fatalf("first fetch unexpected: %#v", first)
			}
			state := &service.current.Load().business
			diskKey := "zhibang_business_type_options"
			if logistics {
				state = &service.current.Load().logistics
				diskKey = "zhibang_logistics_companies"
			}
			storedBefore := state.stored
			rawBefore, err := service.stored(testingT.Context(), diskKey)
			if err != nil {
				testingT.Fatal(err)
			}

			second := service.options(testingT.Context(), logistics, true)
			if kind == "degraded" {
				if second["degraded"] != true {
					testingT.Fatalf("degraded flag lost: %#v", second)
				}
			} else {
				if second["stale"] != true || !strings.Contains(jsonText(second), `"value":"`+wantValue+`"`) || strings.Contains(jsonText(second), `"value":"`+badValue+`"`) {
					testingT.Fatalf("%s second fetch polluted result: %#v", mode, second)
				}
			}
			if state.stored != storedBefore {
				testingT.Fatalf("%s modified stored timestamp: before=%v after=%v", mode, storedBefore, state.stored)
			}

			warm := service.options(testingT.Context(), logistics, false)
			if warm["degraded"] == true || warm["stale"] != true || !strings.Contains(jsonText(warm), `"value":"`+wantValue+`"`) || strings.Contains(jsonText(warm), `"value":"`+badValue+`"`) {
				testingT.Fatalf("%s warm read unexpected: %#v", mode, warm)
			}

			raw, err := service.stored(testingT.Context(), diskKey)
			if err != nil {
				testingT.Fatal(err)
			}
			if raw != rawBefore || !strings.Contains(raw, `"value":"`+wantValue+`"`) || strings.Contains(raw, `"value":"`+badValue+`"`) {
				testingT.Fatalf("%s disk polluted: %s", mode, raw)
			}

			catalogPutURL(testingT, service, originURL)
			offline := service.options(testingT.Context(), logistics, false)
			if offline["stale"] != true || !strings.Contains(jsonText(offline), `"value":"`+wantValue+`"`) || strings.Contains(jsonText(offline), `"value":"`+badValue+`"`) {
				testingT.Fatalf("%s offline rebuild lost prior success: %#v", mode, offline)
			}
		})
	}

	for _, method := range []string{"POST", "PUT"} {
		testingT.Run("manual_"+method+"_rejects_stale_polluted_revoked", func(testingT *testing.T) {
			var calls atomic.Int32
			service := catalogFixtureHTTP(testingT, func(writer http.ResponseWriter, req *http.Request) {
				if req.URL.Path != catalogBusinessPath {
					writer.WriteHeader(http.StatusNotFound)
					return
				}
				if calls.Add(1) == 1 {
					fmt.Fprint(writer, `{"options":[{"value":"赠送"}]}`)
					return
				}
				fmt.Fprint(writer, `{"stale":true,"options":[{"value":"赠送"},{"value":"促销"}]}`)
			})
			originURL := service.URL()
			service.BusinessTypes(testingT.Context(), true)
			catalogPutURL(testingT, service, originURL)
			service.BusinessTypes(testingT.Context(), true)
			service.BusinessTypes(testingT.Context(), true)
			catalogSeedPolicyDirectory(service)

			routes := policyRoutes(testingT, service.app.DB, service)
			giftValue := `"no_auto_gift":false,"enabled":true,"tiers":[{"buy_quantity":1,"gift_product_id":9,"gift_quantity":2,"label":"拆分","repeat":true,"split":[{"quantity":1,"business_type":"赠送"},{"quantity":1,"business_type":"促销"}]}]`
			path := "/api/admin/gift-rules"
			requestPath := path
			body := `{"scope":"customer","customer_id":1,"product_id":9,` + giftValue + `}`
			if method == "PUT" {
				path = "/api/admin/customer-policies/{customer_id}"
				requestPath = "/api/admin/customer-policies/1"
				body = `{"product_id":9,"gift":{"op":"save","expected":null,"value":{` + giftValue + `}},"freights":[{"unit_id":1,"expected_revision":null,"expected_unit_cents":null,"unit_cents":100}]}`
			}
			status, result := policyCall(testingT, routes[method+" "+path], method, requestPath, map[string]string{"customer_id": "1"}, body)
			if status != 400 || catalogTableCount(testingT, service, "rule_audit") != 0 || catalogTableCount(testingT, service, "customer_product_freight") != 0 {
				testingT.Fatalf("manual %s accepted stale revoked option: status=%d result=%#v audits=%d freights=%d", method, status, result, catalogTableCount(testingT, service, "rule_audit"), catalogTableCount(testingT, service, "customer_product_freight"))
			}
		})
	}
}

func TestCatalogOptionsFetchDoesNotBlockOtherCategoryOrCacheMutex(testingT *testing.T) {
	for _, logistics := range []bool{false, true} {
		testingT.Run(fmt.Sprintf("logistics_%t", logistics), func(testingT *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			service := catalogFixtureHTTP(testingT, func(writer http.ResponseWriter, req *http.Request) {
				if (req.URL.Path == "/v1/logistics-companies") == logistics {
					close(entered)
					<-release
				}
				fmt.Fprint(writer, `{"options":[{"value":"业务"}],"companies":[{"name":"物流"}]}`)
			})
			testingT.Cleanup(unblock)
			fetchDone := make(chan Object, 1)
			go func() { fetchDone <- service.options(testingT.Context(), logistics, true) }()
			select {
			case <-entered:
			case <-time.After(time.Second):
				testingT.Fatal("blocked category did not start HTTP request")
			}
			state := &service.current.Load().business
			if logistics {
				state = &service.current.Load().logistics
			}
			if !state.mu.TryLock() {
				testingT.Fatal("cache mutex held during HTTP request")
			}
			state.mu.Unlock()
			independentDone := make(chan Object, 1)
			go func() { independentDone <- service.options(testingT.Context(), !logistics, true) }()
			select {
			case result := <-independentDone:
				if result["degraded"] == true || result["stale"] == true {
					testingT.Fatalf("other category could not publish independently: %#v", result)
				}
			case <-time.After(time.Second):
				testingT.Fatal("other category blocked behind HTTP request")
			}
			if logistics {
				contenderDone := make(chan Object, 1)
				go func() { contenderDone <- service.Logistics(testingT.Context(), true) }()
				select {
				case result := <-contenderDone:
					if result["degraded"] != true {
						testingT.Fatalf("cold logistics contender must degrade without waiting: %#v", result)
					}
				case <-time.After(time.Second):
					testingT.Fatal("logistics contender waited instead of TryLock fallback")
				}
			}
			unblock()
			select {
			case result := <-fetchDone:
				if result["degraded"] == true || result["stale"] == true {
					testingT.Fatalf("blocked category did not recover: %#v", result)
				}
			case <-time.After(time.Second):
				testingT.Fatal("HTTP request did not finish after release")
			}
		})
	}
}

func TestCatalogOptionsFailedRefreshPreservesWarmReadStaleWithoutExtendingTTL(testingT *testing.T) {
	for _, logistics := range []bool{true, false} {
		testingT.Run(fmt.Sprintf("logistics_%t", logistics), func(testingT *testing.T) {
			var calls atomic.Int32
			service := catalogFixtureHTTP(testingT, func(writer http.ResponseWriter, _ *http.Request) {
				switch calls.Add(1) {
				case 1:
					fmt.Fprint(writer, `{"options":[{"value":"A"}],"companies":[{"name":"L"}]}`)
				case 2:
					writer.WriteHeader(http.StatusServiceUnavailable)
				default:
					fmt.Fprint(writer, `{"options":[{"value":"A2"}],"companies":[{"name":"L2"}]}`)
				}
			})
			first := service.options(testingT.Context(), logistics, false)
			if first["stale"] == true || first["degraded"] == true {
				testingT.Fatalf("initial fetch should be fresh: %#v", first)
			}
			state := &service.current.Load().business
			if logistics {
				state = &service.current.Load().logistics
			}
			storedBefore := state.stored

			failed := service.options(testingT.Context(), logistics, true)
			if failed["stale"] != true {
				testingT.Fatalf("failed forced refresh should be stale: %#v", failed)
			}
			if state.stored != storedBefore {
				testingT.Fatalf("failed forced refresh extended stored: before=%v after=%v", storedBefore, state.stored)
			}

			warm := service.options(testingT.Context(), logistics, false)
			if calls.Load() != 2 {
				testingT.Fatalf("warm read after failed refresh should not hit network: calls=%d", calls.Load())
			}
			if warm["stale"] != true {
				testingT.Fatalf("warm read after failed refresh lost stale flag: %#v", warm)
			}
			if state.stored != storedBefore {
				testingT.Fatalf("warm read extended stored: before=%v after=%v", storedBefore, state.stored)
			}

			if logistics {
				state.mu.Lock()
				state.forced = time.Now().Add(-16 * time.Second)
				state.mu.Unlock()
			}
			recovered := service.options(testingT.Context(), logistics, true)
			if recovered["stale"] == true || recovered["degraded"] == true {
				testingT.Fatalf("recovered refresh should clear stale: %#v", recovered)
			}
			warmRecovered := service.options(testingT.Context(), logistics, false)
			if warmRecovered["stale"] == true || warmRecovered["degraded"] == true {
				testingT.Fatalf("warm read after recovery should not stay stale: %#v", warmRecovered)
			}
		})
	}
}

func TestCatalogOptionsImportBusinessTypesStaysIsolated(testingT *testing.T) {
	var mode atomic.Int32
	service := catalogFixtureHTTP(testingT, func(writer http.ResponseWriter, req *http.Request) {
		if req.URL.Path != catalogBusinessPath {
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		switch mode.Load() {
		case 0:
			fmt.Fprint(writer, `{"options":[{"value":"正常"},{"value":"赠送"}]}`)
		case 1:
			fmt.Fprint(writer, `{"options":[{"value":"新值"}]}`)
		case 2:
			fmt.Fprint(writer, `{"stale":true,"options":[{"value":"过期值"}]}`)
		case 3:
			fmt.Fprint(writer, `{"degraded":true,"options":[{"value":"降级值"}]}`)
		default:
			writer.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	if got := service.BusinessTypes(testingT.Context(), false); got["stale"] == true || got["degraded"] == true {
		testingT.Fatalf("warm setup failed: %#v", got)
	}
	state := &service.current.Load().business
	storedBefore := state.stored
	failedBefore := state.failed
	failuresBefore := state.failures
	rawBefore, err := service.stored(testingT.Context(), "zhibang_business_type_options")
	if err != nil {
		testingT.Fatal(err)
	}

	mode.Store(1)
	fresh, err := service.ImportBusinessTypes(testingT.Context())
	if err != nil || !strings.Contains(jsonText(fresh), `"value":"新值"`) {
		testingT.Fatalf("import read-only refresh failed: got=%#v err=%v", fresh, err)
	}
	for _, nextMode := range []int32{2, 3, 4} {
		mode.Store(nextMode)
		if got, err := service.ImportBusinessTypes(testingT.Context()); err == nil {
			testingT.Fatalf("import read-only should reject mode %d: %#v", nextMode, got)
		}
	}

	rawAfter, err := service.stored(testingT.Context(), "zhibang_business_type_options")
	if err != nil {
		testingT.Fatal(err)
	}
	if rawAfter != rawBefore || state.stored != storedBefore || state.failed != failedBefore || state.failures != failuresBefore {
		testingT.Fatalf("import read-only mutated shared state: rawChanged=%t storedChanged=%t failedChanged=%t failures=%d->%d", rawAfter != rawBefore, state.stored != storedBefore, state.failed != failedBefore, failuresBefore, state.failures)
	}
}

func TestCatalogOptionsColdStaleLegacyDiskAndConcurrentStress(testingT *testing.T) {
	service := catalogFixtureHTTP(testingT, func(writer http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(writer, `{"stale":true,"options":[{"value":"未核验"}]}`)
	})
	if err := service.persist(testingT.Context(), "zhibang_business_type_options", `{"options":[{"value":"无来源旧值"}]}`); err != nil {
		testingT.Fatal(err)
	}
	cold := service.BusinessTypes(testingT.Context(), true)
	if cold["degraded"] != true || strings.Contains(jsonText(cold), "未核验") || strings.Contains(jsonText(cold), "无来源旧值") {
		testingT.Fatalf("cold stale or untagged legacy cache must degrade: %#v", cold)
	}

	var seq atomic.Int32
	stressService := catalogFixtureHTTP(testingT, func(writer http.ResponseWriter, req *http.Request) {
		number := seq.Add(1)
		if req.URL.Path == catalogBusinessPath {
			fmt.Fprintf(writer, `{"options":[{"value":"B%d"}]}`, number)
			return
		}
		fmt.Fprintf(writer, `{"companies":[{"name":"L%d"}]}`, number)
	})
	if err := stressService.persist(testingT.Context(), "zhibang_business_type_options", "not-json"); err != nil {
		testingT.Fatal(err)
	}
	if err := stressService.persist(testingT.Context(), "zhibang_logistics_companies", "not-json"); err != nil {
		testingT.Fatal(err)
	}
	var group sync.WaitGroup
	for worker := range 6 {
		group.Add(1)
		go func(index int) {
			defer group.Done()
			for round := range 5 {
				stressService.BusinessTypes(testingT.Context(), (index+round)%2 == 0)
				stressService.Logistics(testingT.Context(), (index+round)%3 == 0)
			}
		}(worker)
	}
	group.Wait()
	rawBusiness, err := stressService.stored(testingT.Context(), "zhibang_business_type_options")
	if err != nil || !strings.Contains(rawBusiness, `"bridge_url"`) || !strings.Contains(rawBusiness, `"source_id"`) {
		testingT.Fatalf("corrupted business row was not cleanly replaced: raw=%q err=%v", rawBusiness, err)
	}
	rawLogistics, err := stressService.stored(testingT.Context(), "zhibang_logistics_companies")
	if err != nil || !strings.Contains(rawLogistics, `"bridge_url"`) || !strings.Contains(rawLogistics, `"source_id"`) {
		testingT.Fatalf("corrupted logistics row was not cleanly replaced: raw=%q err=%v", rawLogistics, err)
	}
}
