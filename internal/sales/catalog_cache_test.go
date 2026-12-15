package sales

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCatalogDirectoryTimeout(test *testing.T) {
	release := make(chan struct{})
	service, _ := catalogFixture(test, func(writer http.ResponseWriter, req *http.Request) {
		<-release
		if req.URL.Path == catalogCustomers {
			fmt.Fprint(writer, catalogTestCustomers)
		} else {
			fmt.Fprint(writer, catalogTestProducts)
		}
	})
	source := service.current.Load()
	source.timeout = 20 * time.Millisecond
	waiting, cancel := context.WithTimeout(test.Context(), 200*time.Millisecond)
	_, _, _, err := service.ImportDirectory(waiting, false)
	cancel()
	close(release)
	if err == nil || !strings.Contains(err.Error(), "超时") {
		test.Fatal(err)
	}
}

func TestCatalogDirectoryStaleRefreshAndDiscard(test *testing.T) {
	var mu sync.Mutex
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	count := 0
	service, _ := catalogFixture(test, func(writer http.ResponseWriter, req *http.Request) {
		if req.URL.Path != catalogCustomers {
			fmt.Fprint(writer, catalogTestProducts)
			return
		}
		mu.Lock()
		count++
		attention := count
		mu.Unlock()
		if attention == 2 {
			started <- struct{}{}
			<-release
		}
		fmt.Fprint(writer, strings.Replace(catalogTestCustomers, "模拟客户", fmt.Sprintf("客户%d", attention), 1))
	})
	source := service.current.Load()
	source.ttl = time.Millisecond
	ctx := test.Context()
	rows, _, _, err := service.ImportDirectory(ctx, false)
	if err != nil || len(rows) != 1 || rows[0]["name"] != "客户1" {
		test.Fatal(rows, err)
	}
	time.Sleep(2 * time.Millisecond)
	stale, _, _, err := service.ImportDirectory(ctx, false)
	if err != nil || stale[0]["name"] != "客户1" {
		test.Fatal(stale, err)
	}
	<-started
	service.switchSource(source.base)
	close(release)
	time.Sleep(12 * time.Millisecond)
	source.directory.mu.Lock()
	cached := source.directory.cached
	source.directory.mu.Unlock()
	if cached == nil || cached.customers[0]["name"] != "客户1" {
		test.Fatal("old generation refresh overwrote state")
	}
}

func TestCatalogOptionsNegativeCacheAndRefreshRate(test *testing.T) {
	var mu sync.Mutex
	calls := 0
	status := 500
	service := catalogFixtureHTTP(test, func(writer http.ResponseWriter, req *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		if status != 200 {
			writer.WriteHeader(status)
			return
		}
		fmt.Fprint(writer, `{"options":[{"value":"正常","label":"正常"}]}`)
	})
	ctx := test.Context()
	if first := service.BusinessTypes(ctx, false); first["degraded"] != true {
		test.Fatal(first)
	}
	service.BusinessTypes(ctx, false)
	mu.Lock()
	seen := calls
	mu.Unlock()
	if seen != 1 {
		test.Fatal(seen)
	}
	mu.Lock()
	status = 200
	mu.Unlock()
	good := service.BusinessTypes(ctx, true)
	if good["degraded"] == true || len(Objects(good["options"])) != 1 {
		test.Fatal(good)
	}
	mu.Lock()
	status = 500
	mu.Unlock()
	stale := service.BusinessTypes(ctx, true)
	if stale["stale"] != true || len(Objects(stale["options"])) != 1 {
		test.Fatal(stale)
	}
}

func catalogFixtureHTTP(test *testing.T, handler http.HandlerFunc) *catalogService {
	service, _ := catalogFixture(test, handler)
	return service
}
