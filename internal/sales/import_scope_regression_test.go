package sales

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestImportBusinessTypesDoesNotMutateSharedCacheOrDisk(t *testing.T) {
	var mode atomic.Int32
	service := catalogFixtureHTTP(t, func(writer http.ResponseWriter, req *http.Request) {
		if req.URL.Path != catalogBusinessPath {
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		switch mode.Load() {
		case 0:
			fmt.Fprint(writer, `{"options":[{"value":"正常"},{"value":"赠送"}]}`)
		case 1:
			fmt.Fprint(writer, `{"options":[{"value":"临时新值"}]}`)
		case 2:
			fmt.Fprint(writer, `{"degraded":true,"options":[{"value":"降级值"}]}`)
		case 3:
			fmt.Fprint(writer, `{"stale":true,"options":[{"value":"过期值"}]}`)
		default:
			writer.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	if got := service.BusinessTypes(t.Context(), false); got["degraded"] == true || len(Objects(got["options"])) != 2 {
		t.Fatalf("预热共享缓存失败: %#v", got)
	}
	source := service.current.Load()
	storedBefore := source.business.stored
	failedBefore := source.business.failed
	failuresBefore := source.business.failures
	rawBefore, err := service.stored(t.Context(), "zhibang_business_type_options")
	if err != nil {
		t.Fatal(err)
	}

	mode.Store(1)
	if got, err := service.ImportBusinessTypes(t.Context()); err != nil || len(Objects(got["options"])) != 1 || Str(Objects(got["options"])[0]["value"]) != "临时新值" {
		t.Fatalf("导入专用强刷应返回最新值: got=%#v err=%v", got, err)
	}
	for _, next := range []int32{2, 3, 4} {
		mode.Store(next)
		if got, err := service.ImportBusinessTypes(t.Context()); err == nil {
			t.Fatalf("mode %d 应拒绝导入专用强刷: %#v", next, got)
		}
	}

	rawAfter, err := service.stored(t.Context(), "zhibang_business_type_options")
	if err != nil {
		t.Fatal(err)
	}
	if rawAfter != rawBefore {
		t.Fatalf("导入专用强刷修改了持久化缓存: before=%s after=%s", rawBefore, rawAfter)
	}
	if source.business.stored != storedBefore || source.business.failed != failedBefore || source.business.failures != failuresBefore {
		t.Fatalf("导入专用强刷修改了共享状态: stored %v->%v failed %v->%v failures %d->%d", storedBefore, source.business.stored, failedBefore, source.business.failed, failuresBefore, source.business.failures)
	}
	cached := service.BusinessTypes(t.Context(), false)
	if cached["degraded"] == true || cached["stale"] == true || len(Objects(cached["options"])) != 2 {
		t.Fatalf("共享热读被导入污染: %#v", cached)
	}

	// Template download must also use the read-only refresh without touching shared cache.
	routes := Routes{}
	if err := RegisterImport(service.app, routes); err != nil {
		t.Fatal(err)
	}
	mode.Store(1)
	req := httptest.NewRequest("GET", "/api/admin/policy-import/customer-policies/template.xlsx", nil)
	req.Header.Set("X-Policy-Expected-Account", base64.RawURLEncoding.EncodeToString([]byte("admin")))
	recorder := httptest.NewRecorder()
	if err := routes["GET /api/admin/policy-import/customer-policies/template.xlsx"](recorder, req, Identity{Username: "admin", Admin: true}); err != nil {
		t.Fatal(err)
	}
	if recorder.Code != 200 || recorder.Body.Len() == 0 {
		t.Fatalf("模板下载失败: %d", recorder.Code)
	}
	if source.business.stored != storedBefore || source.business.failed != failedBefore || source.business.failures != failuresBefore {
		t.Fatalf("模板下载修改了共享状态")
	}
}

func TestImportScopeDisabledInheritedAndStructuralErrorsSkipOptionsAndLocateSingleSegment(t *testing.T) {
	fixture := importNewFixture(t)
	catalog := fixture.app.Catalog.(*importTestCatalog)

	// 1. Explicitly disabled split row: preview + confirm must perform 0 option reads.
	disabledRow := make([]string, len(importCombined))
	disabledRow[importColCustomerName], disabledRow[importColProductName] = "模拟甲", "模拟点心"
	disabledRow[importColBuyQuantity], disabledRow[importColGiftQuantity] = "10", "2"
	disabledRow[importColCustomerCode], disabledRow[importColProductCode] = "A", "P"
	disabledRow[importColGiftScope], disabledRow[importColGiftArrangement], disabledRow[importColGiftLabel], disabledRow[importColGiftRepeat], disabledRow[importColGiftEnabled] = "指定客户", "按本页档位赠送", "停用拆分", "达标只赠一次", "否"
	disabledRow[importColSplit1Quantity], disabledRow[importColSplit1Business], disabledRow[importColSplit2Quantity], disabledRow[importColSplit2Business] = "1", "赠送", "1", "任意未校验类型"
	disabledCSV := strings.Join(importCombined, ",") + "\n" + strings.Join(disabledRow, ",") + "\n"
	disabledInput := fixture.preview(t, disabledCSV)
	if status, result := fixture.post(importTestRoot+"confirm", disabledInput); status != 200 || result["code"] != "committed" {
		t.Fatalf("显式停用拆分应成功保存: %d %#v", status, result)
	}
	if got := catalog.optionCount(); got != 0 {
		t.Fatalf("显式停用预检+确认应零选项请求，got=%d", got)
	}

	// 2. Blank enabled column inheriting disabled state: 0 option reads.
	inheritRow := make([]string, len(importCombined))
	inheritRow[importColCustomerName], inheritRow[importColProductName] = "模拟甲", "模拟点心"
	inheritRow[importColBuyQuantity], inheritRow[importColGiftQuantity] = "20", "4"
	inheritRow[importColCustomerCode], inheritRow[importColProductCode] = "A", "P"
	inheritRow[importColGiftScope], inheritRow[importColGiftArrangement], inheritRow[importColGiftLabel], inheritRow[importColGiftRepeat], inheritRow[importColGiftEnabled] = "指定客户", "按本页档位赠送", "继承停用", "达标只赠一次", ""
	inheritRow[importColSplit1Quantity], inheritRow[importColSplit1Business], inheritRow[importColSplit2Quantity], inheritRow[importColSplit2Business] = "2", "赠送", "2", "继承未校验"
	inheritCSV := strings.Join(importCombined, ",") + "\n" + strings.Join(inheritRow, ",") + "\n"
	if status, preview := fixture.post(importTestRoot+"preview", Object{"csv": inheritCSV, "overwrite": true}); status != 200 || len(Objects(preview["issues"])) != 0 {
		t.Fatalf("空白继承停用预检应通过: %d %#v", status, preview)
	}
	if got := catalog.optionCount(); got != 0 {
		t.Fatalf("空白继承停用应零选项请求，got=%d", got)
	}

	// 3. Single-segment split on line 3 beside a valid ordinary tier on line 2:
	// must report at line 3 column 拆分2数量 and make 0 option reads.
	line2 := make([]string, len(importCombined))
	line2[importColCustomerName], line2[importColProductName] = "模拟乙", "模拟点心"
	line2[importColBuyQuantity], line2[importColGiftQuantity] = "30", "2"
	line2[importColCustomerCode], line2[importColProductCode] = "B", "P"
	line2[importColGiftScope], line2[importColGiftArrangement], line2[importColGiftLabel], line2[importColGiftRepeat], line2[importColGiftEnabled] = "指定客户", "按本页档位赠送", "正常档", "达标只赠一次", "是"
	line3 := make([]string, len(importCombined))
	line3[importColCustomerName], line3[importColProductName] = "模拟乙", "模拟点心"
	line3[importColBuyQuantity], line3[importColGiftQuantity] = "40", "2"
	line3[importColCustomerCode], line3[importColProductCode] = "B", "P"
	line3[importColGiftScope], line3[importColGiftArrangement], line3[importColGiftLabel], line3[importColGiftRepeat], line3[importColGiftEnabled] = "指定客户", "按本页档位赠送", "单段错", "达标只赠一次", "是"
	line3[importColSplit1Quantity], line3[importColSplit1Business] = "2", "赠送"
	singleSegCSV := strings.Join(importCombined, ",") + "\n" + strings.Join(line2, ",") + "\n" + strings.Join(line3, ",") + "\n"
	status, preview := fixture.post(importTestRoot+"preview", Object{"csv": singleSegCSV, "overwrite": true})
	if status != 200 {
		t.Fatalf("single seg status=%d %#v", status, preview)
	}
	issues := Objects(preview["issues"])
	if len(issues) != 1 || Int(issues[0]["line"]) != 3 || Str(issues[0]["field"]) != "拆分2数量" {
		t.Fatalf("单段拆分定位错误: %#v", issues)
	}
	if got := catalog.optionCount(); got != 0 {
		t.Fatalf("结构错误应零选项请求，got=%d", got)
	}
}

type optionFailureRaceCatalog struct {
	*importTestCatalog
	armed       atomic.Bool
	optCalls    atomic.Int32
	dirCalls    atomic.Int32
	firstReady  chan struct{}
	secondReady chan struct{}
	releaseOne  chan struct{}
	releaseTwo  chan struct{}
}

func (catalog *optionFailureRaceCatalog) ImportDirectory(ctx context.Context, fresh bool) ([]Object, []Object, string, error) {
	catalog.dirCalls.Add(1)
	return catalog.importTestCatalog.ImportDirectory(ctx, fresh)
}

func (catalog *optionFailureRaceCatalog) ImportBusinessTypes(ctx context.Context) (Object, error) {
	if !catalog.armed.Load() {
		return Object{"options": []any{Object{"value": "赠送"}, Object{"value": "促销"}}}, nil
	}
	call := catalog.optCalls.Add(1)
	if call == 1 {
		close(catalog.firstReady)
		<-catalog.releaseOne
		return Object{"options": []any{Object{"value": "赠送"}, Object{"value": "促销"}}}, nil
	}
	if call == 2 {
		close(catalog.secondReady)
		<-catalog.releaseTwo
		return nil, catalogUpstream("模拟业务类型服务503")
	}
	return nil, catalogUpstream("unexpected option call")
}

func TestImportReceiptReplayWinsOptionFailureAndReplayIsZeroIO(t *testing.T) {
	fixture := importNewFixture(t)
	base := fixture.app.Catalog.(*importTestCatalog)
	race := &optionFailureRaceCatalog{
		importTestCatalog: base,
		firstReady:        make(chan struct{}),
		secondReady:       make(chan struct{}),
		releaseOne:        make(chan struct{}),
		releaseTwo:        make(chan struct{}),
	}
	fixture.app.Catalog = race

	csv := splitImportCSV("1", "赠送", "1", "促销")
	input := fixture.preview(t, csv)
	race.armed.Store(true)

	type response struct {
		status int
		body   Object
	}
	first, second := make(chan response, 1), make(chan response, 1)
	var group sync.WaitGroup
	group.Add(2)
	go func() {
		defer group.Done()
		status, body := fixture.post(importTestRoot+"confirm", input)
		first <- response{status, body}
	}()
	<-race.firstReady
	go func() {
		defer group.Done()
		status, body := fixture.post(importTestRoot+"confirm", input)
		second <- response{status, body}
	}()
	<-race.secondReady
	close(race.releaseOne)
	firstResp := <-first
	close(race.releaseTwo)
	secondResp := <-second
	group.Wait()

	if firstResp.status != 200 || firstResp.body["code"] != "committed" {
		t.Fatalf("first confirmation failed: %d %#v", firstResp.status, firstResp.body)
	}
	if secondResp.status != 200 || secondResp.body["code"] != "committed" || secondResp.body["batch_id"] != firstResp.body["batch_id"] {
		t.Fatalf("选项失败未优先重放同批已提交回执: %d %#v", secondResp.status, secondResp.body)
	}
	dirBefore, optBefore := race.dirCalls.Load(), race.optCalls.Load()
	if status, body := fixture.post(importTestRoot+"confirm", input); status != 200 || body["code"] != "committed" {
		t.Fatalf("后续回执重放失败: %d %#v", status, body)
	}
	if race.dirCalls.Load() != dirBefore || race.optCalls.Load() != optBefore {
		t.Fatalf("回执重放不应触发目录或选项请求: dir %d->%d opt %d->%d", dirBefore, race.dirCalls.Load(), optBefore, race.optCalls.Load())
	}
}

func TestImportScopeExplicitTierIgnoresRetiredOldTierAndLocatesAllSegments(t *testing.T) {
	fixture := importNewFixture(t)
	catalog := fixture.app.Catalog.(*importTestCatalog)

	// Seed an existing rule with buy=10 using retired option "旧促销".
	catalog.options = func(context.Context, bool) Object {
		return Object{"options": []any{Object{"value": "赠送"}, Object{"value": "旧促销"}, Object{"value": "促销"}}}
	}
	seedCSV := splitImportCSV("1", "赠送", "1", "旧促销")
	seedInput := fixture.preview(t, seedCSV)
	if status, result := fixture.post(importTestRoot+"confirm", seedInput); status != 200 || result["code"] != "committed" {
		t.Fatalf("seed failed: %d %#v", status, result)
	}

	// Retire "旧促销" upstream, then add a new buy=20 tier using only active options.
	catalog.options = func(context.Context, bool) Object {
		return Object{"options": []any{Object{"value": "赠送"}, Object{"value": "促销"}}}
	}
	row := make([]string, len(importCombined))
	row[importColCustomerName], row[importColProductName] = "模拟甲", "模拟点心"
	row[importColBuyQuantity], row[importColGiftQuantity] = "20", "4"
	row[importColCustomerCode], row[importColProductCode] = "A", "P"
	row[importColGiftScope], row[importColGiftArrangement], row[importColGiftLabel], row[importColGiftRepeat], row[importColGiftEnabled] = "指定客户", "按本页档位赠送", "新档", "达标只赠一次", "是"
	row[importColSplit1Quantity], row[importColSplit1Business], row[importColSplit2Quantity], row[importColSplit2Business] = "2", "赠送", "2", "促销"
	addCSV := strings.Join(importCombined, ",") + "\n" + strings.Join(row, ",") + "\n"
	status, preview := fixture.post(importTestRoot+"preview", Object{"csv": addCSV, "overwrite": true})
	if status != 200 || len(Objects(preview["issues"])) != 0 {
		t.Fatalf("旧档失效选项不应阻断新增合法拆分档: %d %#v", status, preview)
	}
	confirmInput := Object{"csv": addCSV, "overwrite": true, "batch_id": UUID(), "preview_token": preview["preview_token"]}
	if status, result := fixture.post(importTestRoot+"confirm", confirmInput); status != 200 || result["code"] != "committed" {
		t.Fatalf("新增合法拆分档确认失败: %d %#v", status, result)
	}

	// Two rows with multiple invalid segments (including duplicate invalid names)
	// must report every segment at its exact source line and column.
	row2 := make([]string, len(importCombined))
	row2[importColCustomerName], row2[importColProductName] = "模拟甲", "模拟点心"
	row2[importColBuyQuantity], row2[importColGiftQuantity] = "30", "2"
	row2[importColCustomerCode], row2[importColProductCode] = "A", "P"
	row2[importColGiftScope], row2[importColGiftArrangement], row2[importColGiftLabel], row2[importColGiftRepeat], row2[importColGiftEnabled] = "指定客户", "按本页档位赠送", "错1", "达标只赠一次", "是"
	row2[importColSplit1Quantity], row2[importColSplit1Business], row2[importColSplit2Quantity], row2[importColSplit2Business] = "1", "甲错", "1", "甲错"
	row3 := make([]string, len(importCombined))
	row3[importColCustomerName], row3[importColProductName] = "模拟甲", "模拟点心"
	row3[importColBuyQuantity], row3[importColGiftQuantity] = "40", "2"
	row3[importColCustomerCode], row3[importColProductCode] = "A", "P"
	row3[importColGiftScope], row3[importColGiftArrangement], row3[importColGiftLabel], row3[importColGiftRepeat], row3[importColGiftEnabled] = "指定客户", "按本页档位赠送", "错2", "达标只赠一次", "是"
	row3[importColSplit1Quantity], row3[importColSplit1Business], row3[importColSplit2Quantity], row3[importColSplit2Business] = "1", "赠送", "1", "丙错"
	multiCSV := strings.Join(importCombined, ",") + "\n" + strings.Join(row2, ",") + "\n" + strings.Join(row3, ",") + "\n"
	status, multiPreview := fixture.post(importTestRoot+"preview", Object{"csv": multiCSV, "overwrite": true})
	if status != 200 {
		t.Fatalf("multi preview status=%d %#v", status, multiPreview)
	}
	issues := Objects(multiPreview["issues"])
	want := []string{"2:拆分1业务类型:甲错", "2:拆分2业务类型:甲错", "3:拆分2业务类型:丙错"}
	got := make([]string, 0, len(issues))
	for _, issue := range issues {
		if Str(issue["code"]) != "split_business_type" {
			continue
		}
		msg := Str(issue["message"])
		tag := ""
		for _, name := range []string{"甲错", "丙错"} {
			if strings.Contains(msg, name) {
				tag = name
			}
		}
		got = append(got, fmt.Sprintf("%d:%s:%s", Int(issue["line"]), Str(issue["field"]), tag))
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("多行多段非法类型定位不匹配 got=%v want=%v issues=%#v", got, want, issues)
	}
}

type generationRaceCatalog struct {
	*importTestCatalog
	gen         atomic.Uint64
	armed       atomic.Bool
	calls       atomic.Int32
	firstReady  chan struct{}
	secondReady chan struct{}
	releaseOne  chan struct{}
	releaseTwo  chan struct{}
}

func (catalog *generationRaceCatalog) SourceGeneration() uint64 { return catalog.gen.Load() }

func (catalog *generationRaceCatalog) ImportDirectory(ctx context.Context, fresh bool) ([]Object, []Object, string, error) {
	if !catalog.armed.Load() {
		return catalog.importTestCatalog.ImportDirectory(ctx, fresh)
	}
	call := catalog.calls.Add(1)
	if call == 1 {
		close(catalog.firstReady)
		<-catalog.releaseOne
		return catalog.importTestCatalog.ImportDirectory(ctx, fresh)
	}
	if call == 2 {
		close(catalog.secondReady)
		<-catalog.releaseTwo
		catalog.gen.Add(1)
		return catalog.importTestCatalog.ImportDirectory(ctx, fresh)
	}
	return catalog.importTestCatalog.ImportDirectory(ctx, fresh)
}

func TestImportReceiptReplayWinsSourceGenerationMismatch(t *testing.T) {
	fixture := importNewFixture(t)
	base := fixture.app.Catalog.(*importTestCatalog)
	race := &generationRaceCatalog{
		importTestCatalog: base,
		firstReady:        make(chan struct{}),
		secondReady:       make(chan struct{}),
		releaseOne:        make(chan struct{}),
		releaseTwo:        make(chan struct{}),
	}
	race.gen.Store(1)
	fixture.app.Catalog = race

	csv := splitImportCSV("1", "赠送", "1", "促销")
	input := fixture.preview(t, csv)
	race.armed.Store(true)

	type response struct {
		status int
		body   Object
	}
	first, second := make(chan response, 1), make(chan response, 1)
	var group sync.WaitGroup
	group.Add(2)
	go func() {
		defer group.Done()
		status, body := fixture.post(importTestRoot+"confirm", input)
		first <- response{status, body}
	}()
	<-race.firstReady
	go func() {
		defer group.Done()
		status, body := fixture.post(importTestRoot+"confirm", input)
		second <- response{status, body}
	}()
	<-race.secondReady
	close(race.releaseOne)
	firstResp := <-first
	close(race.releaseTwo)
	secondResp := <-second
	group.Wait()

	if firstResp.status != 200 || firstResp.body["code"] != "committed" {
		t.Fatalf("first confirmation failed: %d %#v", firstResp.status, firstResp.body)
	}
	if secondResp.status != 200 || secondResp.body["code"] != "committed" || secondResp.body["batch_id"] != firstResp.body["batch_id"] {
		t.Fatalf("代次变更早退未优先重放同批已提交回执: %d %#v", secondResp.status, secondResp.body)
	}
	if got := fixture.count(t, "gift_rules_v2"); got != 1 {
		t.Fatalf("gift_rules_v2 got %d want 1", got)
	}
}
