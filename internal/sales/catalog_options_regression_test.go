package sales

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCatalogOptionsDegradedResponseIsNotCached(t *testing.T) {
	var calls atomic.Int32
	service := catalogFixtureHTTP(t, func(writer http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			fmt.Fprint(writer, `{"options":[{"value":"正常"}]}`)
			return
		}
		fmt.Fprint(writer, `{"degraded":true,"options":[{"value":"临时"}]}`)
	})
	if result := service.BusinessTypes(t.Context(), false); result["degraded"] == true {
		t.Fatal("初次成功响应不应降级")
	}
	result := service.BusinessTypes(t.Context(), true)
	if result["degraded"] != true || len(Objects(result["options"])) != 1 || Str(Objects(result["options"])[0]["value"]) != "临时" {
		t.Fatalf("降级响应未透传: %#v", result)
	}
	result = service.BusinessTypes(t.Context(), false)
	if result["degraded"] == true || Str(Objects(result["options"])[0]["value"]) != "正常" {
		t.Fatalf("降级响应污染最近成功缓存: %#v", result)
	}
}

func TestCatalogOptionsPersistentFallbackRequiresSameSource(t *testing.T) {
	service := catalogFixtureHTTP(t, func(writer http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(writer, `{"options":[{"value":"A"}]}`)
	})
	if result := service.BusinessTypes(t.Context(), false); len(Objects(result["options"])) != 1 {
		t.Fatal("未建立业务选项缓存")
	}
	old := service.URL()
	other := httptest.NewServer(http.NotFoundHandler())
	defer other.Close()
	service.switchSource(other.URL)
	result := service.BusinessTypes(t.Context(), false)
	if result["degraded"] != true || strings.Contains(jsonText(result), `"value":"A"`) {
		t.Fatalf("跨来源回退了旧缓存: %#v", result)
	}
	if old == service.URL() {
		t.Fatal("测试未切换来源")
	}
}
