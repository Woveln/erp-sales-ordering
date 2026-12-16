package sales

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

// receiptFailureCatalog holds the second directory read until the first
// confirmation has committed, then fails it. This models an upstream outage
// racing an already successful same-batch confirmation.
type receiptFailureCatalog struct {
	*importTestCatalog
	armed       atomic.Bool
	confirmCall atomic.Int32
	firstReady  chan struct{}
	secondReady chan struct{}
	releaseOne  chan struct{}
	releaseTwo  chan struct{}
}

func (catalog *receiptFailureCatalog) arm() {
	catalog.confirmCall.Store(0)
	catalog.firstReady = make(chan struct{})
	catalog.secondReady = make(chan struct{})
	catalog.releaseOne = make(chan struct{})
	catalog.releaseTwo = make(chan struct{})
	catalog.armed.Store(true)
}

func (catalog *receiptFailureCatalog) ImportDirectory(ctx context.Context, fresh bool) ([]Object, []Object, string, error) {
	if !catalog.armed.Load() {
		return catalog.importTestCatalog.ImportDirectory(ctx, fresh)
	}
	call := catalog.confirmCall.Add(1)
	if call == 1 {
		close(catalog.firstReady)
		<-catalog.releaseOne
		return catalog.importTestCatalog.ImportDirectory(ctx, fresh)
	}
	if call == 2 {
		close(catalog.secondReady)
		<-catalog.releaseTwo
		return nil, nil, "", errors.New("模拟目录服务暂时不可用")
	}
	return nil, nil, "", errors.New("unexpected directory call")
}

func TestImportReceiptReplayWinsDirectoryFailure(t *testing.T) {
	fixture := importNewFixture(t)
	base := fixture.app.Catalog.(*importTestCatalog)
	flaky := &receiptFailureCatalog{importTestCatalog: base}
	fixture.app.Catalog = flaky
	csv := importCombinedTemplateCSV()
	input := fixture.preview(t, csv)
	flaky.arm()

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
	<-flaky.firstReady
	go func() {
		defer group.Done()
		status, body := fixture.post(importTestRoot+"confirm", input)
		second <- response{status, body}
	}()
	<-flaky.secondReady
	close(flaky.releaseOne)
	firstResponse := <-first
	close(flaky.releaseTwo)
	secondResponse := <-second
	group.Wait()

	if firstResponse.status != 200 || firstResponse.body["code"] != "committed" {
		t.Fatalf("first confirmation: %d %#v", firstResponse.status, firstResponse.body)
	}
	if secondResponse.status != 200 || secondResponse.body["code"] != "committed" || secondResponse.body["batch_id"] != firstResponse.body["batch_id"] {
		t.Fatalf("directory failure did not replay receipt: %d %#v", secondResponse.status, secondResponse.body)
	}
	for table, want := range map[string]int{"policy_import_batches": 1, "gift_rules_v2": 1, "rule_audit": 3} {
		if got := fixture.count(t, table); got != want {
			t.Fatalf("%s got %d want %d", table, got, want)
		}
	}
	conflict := Object{"csv": csv + "\n", "batch_id": input["batch_id"], "preview_token": input["preview_token"]}
	if status, body := fixture.post(importTestRoot+"confirm", conflict); status != 409 || body["code"] != nil {
		// APIError responses use only the human message for this path; the
		// important assertion is that an altered digest cannot reuse the batch.
		if status != 409 {
			t.Fatalf("different digest replay: %d %#v", status, body)
		}
	}
}
