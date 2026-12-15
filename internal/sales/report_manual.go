package sales

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

type reportGate struct {
	Audience, Page              string
	Capabilities                map[string]*bool
	RoleIn, Tabs, All, Any, Not []string
}
type reportNavigation struct {
	Key, Label, CustomerLabel string
	Visible                   struct {
		Always                           *bool
		AllCapabilities, AnyCapabilities []string
	}
	Tabs []reportNavigation
}
type reportTopicRule struct {
	ID, Audience, Gate, Page string
	Tabs, Variants           []string
}
type reportAuthz struct {
	Version     int
	Gates       map[string]reportGate
	Navigation  []reportNavigation
	Topics      []reportTopicRule
	ShotGates   map[string]string
	ShotHeights map[string]uint32
}
type reportImage struct {
	Stem   string `json:"stem"`
	Alt    string `json:"alt"`
	Width  uint32 `json:"width"`
	Height uint32 `json:"height"`
	Gate   string `json:"gate,omitempty"`
}
type reportText struct{ Title, Text, Gate string }
type reportStep struct {
	Key string
	reportText
	Image *reportImage
}
type reportVariant struct {
	Key, Title, Intro string
	Steps             []reportStep
	Tips              []reportText
	Contact           *string
}
type reportTopic struct {
	ID       string
	Variants []reportVariant
}
type reportManual struct {
	reportAuthz
	TopicsByID map[string]map[string]reportVariant
	Pages      map[string]int
	Images     map[string]string
	Data       map[string][]byte
}

var reportInvalid = errors.New("手册产物无效")
var reportToken = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

func reportRead(dir, name string, dest any, strict bool) error {
	path := filepath.Join(dir, name)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return reportInvalid
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if strict {
		decoder.DisallowUnknownFields()
	}
	if err = decoder.Decode(dest); err != nil || decoder.Decode(new(any)) != io.EOF {
		return reportInvalid
	}
	return nil
}

func reportLoadManual(root, web string) (*reportManual, error) {
	canonical := func(path string) (string, error) {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return "", err
		}
		return filepath.EvalSymlinks(absolute)
	}
	root, err := canonical(root)
	if err != nil {
		return nil, err
	}
	web, err = canonical(web)
	if err != nil {
		return nil, err
	}
	if rel, err := filepath.Rel(web, root); err == nil && (rel == "." || filepath.IsLocal(rel)) {
		return nil, reportInvalid
	}
	dir := filepath.Join(root, "manual")
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return nil, reportInvalid
	}
	var auth map[string]json.RawMessage
	var doc struct {
		ShotHeights, OptionalShots json.RawMessage
		Version                    int
		Topics                     []reportTopic
	}
	var index struct {
		Version int
		Images  map[string]string
	}
	if reportRead(dir, "authz.json", &auth, false) != nil || reportRead(dir, "topics.json", &doc, true) != nil || reportRead(dir, "assets.json", &index, true) != nil || doc.Version != 1 || index.Version != 1 || index.Images == nil {
		return nil, reportInvalid
	}
	lib := &reportManual{Images: index.Images, Data: map[string][]byte{}}
	for name, dest := range map[string]any{"version": &lib.Version, "gates": &lib.Gates, "navigation": &lib.Navigation, "topics": &lib.Topics, "shotGates": &lib.ShotGates, "shotHeights": &lib.ShotHeights} {
		if name == "shotHeights" && auth[name] == nil {
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(auth[name]))
		dec.DisallowUnknownFields()
		if dec.Decode(dest) != nil {
			return nil, reportInvalid
		}
	}
	if err := lib.validate(doc.Topics); err != nil {
		return nil, err
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != len(index.Images)+3 {
		return nil, reportInvalid
	}
	for stem, url := range index.Images {
		if !reportToken.MatchString(stem) || !strings.HasPrefix(url, "/manual/"+stem+".") || !strings.HasSuffix(url, ".png") || strings.ContainsAny(url[8:], `/\`) {
			return nil, reportInvalid
		}
		path := filepath.Join(dir, url[8:])
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return nil, reportInvalid
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		digest := sha256.Sum256(data)
		if url != fmt.Sprintf("/manual/%s.%x.png", stem, digest[:6]) || len(data) < 24 || string(data[:8]) != "\x89PNG\r\n\x1a\n" || string(data[12:16]) != "IHDR" || binary.BigEndian.Uint32(data[16:]) != 1440 || binary.BigEndian.Uint32(data[20:]) != lib.height(stem) {
			return nil, reportInvalid
		}
		lib.Data[url] = data
	}
	return lib, nil
}

func (lib *reportManual) height(stem string) uint32 {
	if height, ok := lib.ShotHeights[stem]; ok {
		return height
	}
	return 900
}
func (nav reportNavigation) valid() bool {
	visible := nav.Visible
	if visible.Always != nil {
		return *visible.Always && visible.AllCapabilities == nil && visible.AnyCapabilities == nil
	}
	if (visible.AllCapabilities == nil) == (visible.AnyCapabilities == nil) {
		return false
	}
	keys := slices.Concat(visible.AllCapabilities, visible.AnyCapabilities)
	if len(keys) == 0 {
		return false
	}
	for _, key := range keys {
		if key != "staff" && !strings.HasPrefix(key, "can_") {
			return false
		}
	}
	return true
}
func (lib *reportManual) at(page string, tabs []string, user Object) bool {
	index, ok := lib.Pages[page]
	if !ok {
		return false
	}
	nav := lib.Navigation[index]
	if user != nil && !nav.allows(user) {
		return false
	}
	for _, key := range tabs {
		if !slices.ContainsFunc(nav.Tabs, func(tab reportNavigation) bool { return tab.Key == key && (user == nil || tab.allows(user)) }) {
			return false
		}
	}
	return true
}
func (lib *reportManual) validate(topics []reportTopic) error {
	if lib.Version != 1 || len(lib.Gates) == 0 || len(lib.Navigation) == 0 || len(topics) == 0 || lib.ShotGates == nil {
		return reportInvalid
	}
	lib.Pages = map[string]int{}
	for index, page := range lib.Navigation {
		if _, ok := lib.Pages[page.Key]; ok || !page.valid() {
			return reportInvalid
		}
		lib.Pages[page.Key] = index
		seen := map[string]bool{}
		for _, tab := range page.Tabs {
			if seen[tab.Key] || !tab.valid() {
				return reportInvalid
			}
			seen[tab.Key] = true
		}
	}
	visited := map[string]bool{}
	var visit func(string) bool
	visit = func(key string) bool {
		if done, ok := visited[key]; ok {
			return done
		}
		visited[key] = false
		gate, ok := lib.Gates[key]
		if !ok || key == "" || gate.Audience != "" && gate.Audience != "internal" && gate.Audience != "customer" {
			return false
		}
		for _, refs := range [][]string{gate.RoleIn, gate.All, gate.Any, gate.Not} {
			if refs != nil && len(refs) == 0 {
				return false
			}
		}
		for _, value := range gate.Capabilities {
			if value == nil {
				return false
			}
		}
		refs := slices.Concat(gate.All, gate.Any, gate.Not)
		if gate.Page != "" && !lib.at(gate.Page, gate.Tabs, nil) || gate.Page == "" && (len(gate.Tabs) > 0 || gate.Audience == "" && len(gate.Capabilities)+len(gate.RoleIn)+len(refs) == 0) {
			return false
		}
		for _, ref := range refs {
			if !visit(ref) {
				return false
			}
		}
		visited[key] = true
		return true
	}
	for key := range lib.Gates {
		if !visit(key) {
			return reportInvalid
		}
	}
	rules := map[string]reportTopicRule{}
	for _, rule := range lib.Topics {
		if _, ok := rules[rule.ID]; ok || !visited[rule.Gate] || !lib.at(rule.Page, rule.Tabs, nil) {
			return reportInvalid
		}
		rules[rule.ID] = rule
	}
	lib.TopicsByID = map[string]map[string]reportVariant{}
	used := map[string]bool{}
	blank := func(text string) bool { return strings.TrimSpace(text) == "" }
	invalid := func(text reportText) bool {
		return blank(text.Title) || blank(text.Text) || text.Gate != "" && !visited[text.Gate]
	}
	for _, topic := range topics {
		rule, ok := rules[topic.ID]
		if !ok || lib.TopicsByID[topic.ID] != nil || rule.Audience != "internal" && rule.Audience != "customer" || len(topic.Variants) != len(rule.Variants) {
			return reportInvalid
		}
		variants := map[string]reportVariant{}
		lib.TopicsByID[topic.ID] = variants
		for _, variant := range topic.Variants {
			if _, ok := variants[variant.Key]; ok || !slices.Contains(rule.Variants, variant.Key) || len(variant.Steps) == 0 || blank(variant.Title) || blank(variant.Intro) || variant.Contact != nil && blank(*variant.Contact) {
				return reportInvalid
			}
			variants[variant.Key] = variant
			for _, tip := range variant.Tips {
				if invalid(tip) {
					return reportInvalid
				}
			}
			steps := map[string]bool{}
			for _, step := range variant.Steps {
				if steps[step.Key] || !reportToken.MatchString(step.Key) || invalid(step.reportText) {
					return reportInvalid
				}
				steps[step.Key] = true
				image := step.Image
				if image == nil {
					continue
				}
				gate := image.Gate
				if gate == "" {
					gate = step.Gate
				}
				if rule.Audience == "customer" || !strings.HasPrefix(image.Stem, topic.ID+"-") || blank(image.Alt) || image.Width != 1440 || image.Height != lib.height(image.Stem) || gate != "" && !visited[gate] || lib.ShotGates[image.Stem] != "" && lib.ShotGates[image.Stem] != gate || lib.Images[image.Stem] == "" {
					return reportInvalid
				}
				used[image.Stem] = true
			}
		}
	}
	if len(used) != len(lib.Images) {
		return reportInvalid
	}
	return nil
}

func reportAudience(user Object) string {
	role := user["role"]
	if role == "customer" || role == nil && user["staff"] == false {
		return "customer"
	}
	if user["staff"] == true && (role == nil || role == "admin" || role == "staff" || role == "review_finance") {
		return "internal"
	}
	return "unknown"
}
func (nav reportNavigation) allows(user Object) bool {
	truth := func(key string) bool {
		switch value := user[key].(type) {
		case nil:
			return false
		case bool:
			return value
		case string:
			return value != ""
		case json.Number:
			num, _ := value.Float64()
			return num != 0
		case float64:
			return value != 0
		case int:
			return value != 0
		case int64:
			return value != 0
		}
		return true
	}
	visible := nav.Visible
	if visible.Always != nil {
		return *visible.Always
	}
	for _, key := range visible.AllCapabilities {
		if !truth(key) {
			return false
		}
	}
	return len(visible.AllCapabilities) > 0 || slices.ContainsFunc(visible.AnyCapabilities, truth)
}
func (lib *reportManual) gate(key string, user Object, depth int) bool {
	gate, ok := lib.Gates[key]
	if !ok || depth+1 >= 64 || gate.Audience != "" && gate.Audience != reportAudience(user) || len(gate.RoleIn) > 0 && !slices.Contains(gate.RoleIn, Str(user["role"])) {
		return false
	}
	for name, value := range gate.Capabilities {
		if user[name] != *value {
			return false
		}
	}
	allowed := func(name string) bool { return lib.gate(name, user, depth+2) }
	for _, ref := range gate.All {
		if !allowed(ref) {
			return false
		}
	}
	return (len(gate.Any) == 0 || slices.ContainsFunc(gate.Any, allowed)) && !slices.ContainsFunc(gate.Not, allowed) && (gate.Page == "" || depth+2 < 64 && lib.at(gate.Page, gate.Tabs, user))
}
func (lib *reportManual) visible(user Object) Object {
	topics := []Object{}
	images := map[string]string{}
	allow := func(key string) bool { return key == "" || lib.gate(key, user, 0) }
	for _, rule := range lib.Topics {
		if rule.Audience != reportAudience(user) || !allow(rule.Gate) {
			continue
		}
		page, key := rule.Page, "default"
		if rule.ID == "gift-split" {
			switch {
			case allow("manage-rules"):
				page, key = "policies", "rules"
			case allow("open-order"):
				page, key = "new", "sales"
			default:
				page, key = "orders", "orders"
			}
		}
		variant, ok := lib.TopicsByID[rule.ID][key]
		if !ok || !lib.at(page, rule.Tabs, user) {
			continue
		}
		steps := []Object{}
		for _, step := range variant.Steps {
			if !allow(step.Gate) {
				continue
			}
			item := Object{"key": step.Key, "title": step.Title, "text": step.Text}
			if step.Image != nil && allow(step.Image.Gate) {
				image := *step.Image
				image.Gate = ""
				item["image"] = image
				images[image.Stem] = lib.Images[image.Stem]
			}
			steps = append(steps, item)
		}
		if len(steps) == 0 {
			continue
		}
		topic := Object{"id": rule.ID, "page": page, "key": key, "title": variant.Title, "intro": variant.Intro, "steps": steps}
		if variant.Tips != nil {
			tips := []Object{}
			for _, tip := range variant.Tips {
				if allow(tip.Gate) {
					tips = append(tips, Object{"title": tip.Title, "text": tip.Text})
				}
			}
			topic["tips"] = tips
		}
		if variant.Contact != nil {
			topic["contact"] = *variant.Contact
		}
		topics = append(topics, topic)
	}
	sort.SliceStable(topics, func(left, right int) bool {
		return lib.Pages[Str(topics[left]["page"])] < lib.Pages[Str(topics[right]["page"])]
	})
	return Object{"version": 1, "topics": topics, "images": images}
}

func reportManualRoutes(app *App, routes Routes, public func(Identity) Object) {
	root, ok := os.LookupEnv("SALES_MANUAL_ROOT")
	if !ok {
		root = filepath.Join(filepath.Dir(app.Web), "private")
	}
	lib, _ := reportLoadManual(root, app.Web)
	handler := func(writer http.ResponseWriter, req *http.Request, user Identity) error {
		path := req.URL.Path
		if path == "/manual" || path == "/manual/" {
			writer.WriteHeader(403)
			return nil
		}
		if lib == nil {
			return Fail(503, "使用手册暂不可用，请联系对应业务员")
		}
		result := lib.visible(public(user))
		if path == "/api/manual" {
			return JSON(writer, 200, result)
		}
		for _, url := range result["images"].(map[string]string) {
			if url == path {
				writer.Header().Set("Content-Type", "image/png")
				writer.WriteHeader(200)
				if req.Method != "HEAD" {
					writer.Write(lib.Data[path])
				}
				return nil
			}
		}
		writer.WriteHeader(403)
		return nil
	}
	for _, path := range []string{"/manual", "/manual/{filename...}", "/api/manual"} {
		routes["GET "+path] = handler
	}
}
