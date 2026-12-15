package sales

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestReportStatic(t *testing.T) {
	var vectors []struct{ Path string }
	if err := reportRead("../../scripts", "manual-static-vectors.json", &vectors, false); err != nil {
		t.Fatal(err)
	}
	app := App{Web: t.TempDir()}
	handler := app.Static(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		writer.Header().Set("Cache-Control", "no-store")
		writer.WriteHeader(403)
	}))
	for _, test := range vectors {
		for _, method := range []string{"GET", "HEAD"} {
			req := httptest.NewRequest(method, "/", nil)
			req.RequestURI = test.Path
			req.Header.Set("Range", "bytes=0-3")
			out := httptest.NewRecorder()
			handler.ServeHTTP(out, req)
			if out.Code != 403 || out.Body.Len() != 0 || out.Header().Get("Vary") != "Cookie" || out.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatalf("%s %d %v", test.Path, out.Code, out.Header())
			}
		}
	}
	for _, name := range []string{"index.html", "main.0123abcd.js", "main.12345678.css"} {
		if err := os.WriteFile(app.Web+"/"+name, []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, httptest.NewRequest("GET", "/"+name+"?literal=%ff", nil))
		if out.Code != 200 || strings.Contains(out.Header().Get("Cache-Control"), "immutable") != (name != "index.html") {
			t.Fatal(name, out.Code, out.Header())
		}
	}
}

func TestReportManualVectors(t *testing.T) {
	var table struct{ SharedCases, SharedImageCases []Object }
	if err := reportRead("../../web", "manual-authz.json", &table, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("../../web/private/manual/assets.json"); os.IsNotExist(err) {
		t.Skip("须先构建 web/private")
	}
	lib, err := reportLoadManual("../../web/private", "../../web/dist")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range table.SharedCases {
		user := Obj(test["identity"])
		visible := lib.visible(user)
		ids := []string{}
		gates := []string{}
		var split Object
		for gate := range lib.Gates {
			if lib.gate(gate, user, 0) {
				gates = append(gates, gate)
			}
		}
		slices.Sort(gates)
		slices.SortFunc(test["gates"].([]any), func(left, right any) int { return strings.Compare(Str(left), Str(right)) })
		for _, topic := range Objects(visible["topics"]) {
			ids = append(ids, Str(topic["id"]))
			if topic["id"] == "gift-split" {
				keys := []string{}
				for _, step := range Objects(topic["steps"]) {
					keys = append(keys, Str(step["key"]))
				}
				split = Object{"key": topic["key"], "page": topic["page"], "stepKeys": keys}
			}
		}
		nav := []Object{}
		for _, page := range lib.Navigation {
			if page.allows(user) {
				tabs := []string{}
				for _, tab := range page.Tabs {
					if tab.allows(user) {
						tabs = append(tabs, tab.Key)
					}
				}
				nav = append(nav, Object{"key": page.Key, "tabs": tabs})
			}
		}
		for key, value := range (Object{"topicIds": ids, "giftSplit": split, "gates": gates, "navigation": nav}) {
			got, _ := json.Marshal(value)
			expected, _ := json.Marshal(test[key])
			if string(got) != string(expected) {
				t.Errorf("%s %s got %s expected %s", test["name"], key, got, expected)
			}
		}
	}
	for _, test := range table.SharedImageCases {
		visible := lib.visible(Obj(test["identity"]))
		found := false
		for _, topic := range Objects(visible["topics"]) {
			if topic["id"] == test["topicId"] {
				for _, step := range Objects(topic["steps"]) {
					if step["key"] == test["stepKey"] {
						found = true
					}
				}
			}
		}
		if found != test["stepVisible"] || (visible["images"].(map[string]string)[Str(test["stem"])] != "") != test["imageVisible"] {
			t.Error(test["name"])
		}
	}
}

func TestReportManualImageAccess(t *testing.T) {
	if _, err := os.Stat("../../web/private/manual/assets.json"); os.IsNotExist(err) {
		t.Skip("须先构建 web/private")
	}
	t.Setenv("SALES_MANUAL_ROOT", "../../web/private")
	app := App{Web: "../../web/dist", Mode: "demo"}
	routes := Routes{}
	reportManualRoutes(&app, routes, app.Public)
	user := Identity{Admin: true, Username: "admin"}
	handler := app.Static(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		pattern := "GET /manual/{filename...}"
		if req.URL.Path == "/api/manual" {
			pattern = "GET /api/manual"
		}
		if err := routes[pattern](writer, req, user); err != nil {
			t.Fatal(err)
		}
	}))
	get := func(method, path string, want int) *httptest.ResponseRecorder {
		t.Helper()
		out := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Range", "bytes=0-3")
		handler.ServeHTTP(out, req)
		if out.Code != want || out.Header().Get("Cache-Control") != "private, no-store" || out.Header().Get("Vary") != "Cookie" || out.Header().Get("X-Content-Type-Options") != "nosniff" || out.Header().Get("Last-Modified") != "" || out.Header().Get("ETag") != "" {
			t.Fatal(path, out.Code, out.Header())
		}
		return out
	}
	var result struct{ Images map[string]string }
	if err := Decode(get("GET", "/api/manual", 200).Body.Bytes(), &result); err != nil || len(result.Images) == 0 {
		t.Fatal(err)
	}
	for _, path := range result.Images {
		out := get("GET", path, 200)
		if out.Header().Get("Content-Type") != "image/png" || !strings.HasPrefix(out.Body.String(), "\x89PNG\r\n\x1a\n") {
			t.Fatal(path)
		}
		if get("HEAD", path, 200).Body.Len() != 0 {
			t.Fatal(path)
		}
		user = Identity{CustomerID: 1, Username: "customer"}
		if get("GET", path, 403).Body.Len() != 0 {
			t.Fatal(path)
		}
		break
	}
}
