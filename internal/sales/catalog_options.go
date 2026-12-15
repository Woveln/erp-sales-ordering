package sales

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const catalogBusinessPath = "/v1/fields/sysIcusIInheritIdIidI4102/options"
const catalogLogisticsPath = "/v1/logistics-companies?enabled_only=1"

type catalogOptions struct {
	mu                     sync.Mutex
	fetch                  sync.Mutex
	stored, failed, forced time.Time
	failures               int
	cached                 Object
}

func catalogOptionHandler(get func(context.Context, bool) Object) Handler {
	return func(writer http.ResponseWriter, req *http.Request, user Identity) error {
		if err := Permitted(user.Staff()); err != nil {
			return err
		}
		query := req.URL.Query()
		refresh, err := strconv.ParseUint(query.Get("refresh"), 10, 8)
		if query.Has("refresh") && err != nil {
			return Bad("刷新参数无效")
		}
		return JSON(writer, 200, get(req.Context(), refresh == 1))
	}
}

func catalogDegraded(logistics bool) Object {
	values := []Object{}
	if !logistics {
		for _, name := range []string{"正常", "赠送"} {
			values = append(values, Object{"value": name, "label": name})
		}
	}
	return Object{"options": values, "degraded": true}
}

func catalogParseOptions(doc Object, logistics bool) Object {
	key, field := "options", "value"
	if logistics {
		key, field = "companies", "name"
	}
	values := []Object{}
	seen := map[string]bool{}
	for _, row := range Objects(doc[key]) {
		name := strings.TrimSpace(Str(row[field]))
		if name == "" || utf8.RuneCountInString(name) > 50 {
			continue
		}
		label := strings.TrimSpace(Str(row["label"]))
		if logistics {
			if row["enabled"] == false || seen[name] || strings.IndexFunc(name, unicode.IsControl) >= 0 || strings.ContainsAny(name, "\ufeff\u00a0") {
				continue
			}
			seen[name] = true
			label = name
		}
		if label == "" {
			label = name
		}
		values = append(values, Object{"value": name, "label": label})
	}
	if len(values) == 0 {
		return nil
	}
	result := Object{"options": values}
	if fetched := strings.TrimSpace(Str(doc["fetched_at"])); fetched != "" {
		result["fetched_at"] = fetched
	}
	if doc["stale"] == true {
		result["stale"] = true
	}
	return result
}

func (state *catalogOptions) copy(stale bool) Object {
	if state.cached == nil {
		return nil
	}
	if stale {
		state.cached["stale"] = true
	}
	result := maps.Clone(state.cached)
	result["options"] = catalogCopy(Objects(result["options"]))
	return result
}

func (state *catalogOptions) read(ctx context.Context, source *catalogSource, logistics, refresh bool) (Object, bool) {
	ttl := time.Minute
	path := catalogBusinessPath + "?"
	if logistics {
		ttl = 5 * time.Minute
		path = catalogLogisticsPath
	} else {
		state.fetch.Lock()
		defer state.fetch.Unlock()
	}
	state.mu.Lock()
	if logistics && time.Since(state.forced) < 15*time.Second {
		refresh = false
	}
	if !refresh && state.cached != nil && time.Since(state.stored) < ttl {
		defer state.mu.Unlock()
		return state.copy(false), false
	}
	backoff := 15 * time.Second
	if logistics {
		backoff <<= min(2, max(0, state.failures-1))
	}
	if !refresh && time.Since(state.failed) < backoff || logistics && !state.fetch.TryLock() {
		defer state.mu.Unlock()
		return state.copy(true), false
	}
	if logistics {
		defer state.fetch.Unlock()
	}
	if refresh {
		if logistics {
			state.forced = time.Now()
			path += "&refresh=1"
		} else {
			path += "refresh=1"
		}
	}
	state.mu.Unlock()
	doc, err := source.get(ctx, path)
	state.mu.Lock()
	defer state.mu.Unlock()
	if result := catalogParseOptions(doc, logistics); err == nil && result != nil {
		state.cached, state.stored, state.failed, state.failures = result, time.Now(), time.Time{}, 0
		return state.copy(false), true
	}
	state.failed = time.Now()
	state.failures++
	if !logistics && state.cached != nil {
		state.stored = state.failed
	}
	return state.copy(true), false
}

func (service *catalogService) options(ctx context.Context, logistics, refresh bool) Object {
	source := service.current.Load()
	state, key := &source.business, "zhibang_business_type_options"
	if logistics {
		state, key = &source.logistics, "zhibang_logistics_companies"
	}
	var result Object
	var fetched bool
	if source.base != "" {
		result, fetched = state.read(ctx, source, logistics, refresh)
	}
	if service.current.Load() != source {
		return catalogDegraded(logistics)
	}
	if service.app.DB != nil && fetched {
		stored := Object{"options": result["options"], "fetched_at": result["fetched_at"]}
		if logistics {
			stored["bridge_url"] = source.base
		}
		service.settings.RLock()
		defer service.settings.RUnlock()
		if service.current.Load() != source {
			return catalogDegraded(logistics)
		}
		if data, err := json.Marshal(stored); err == nil {
			_ = service.persist(ctx, key, string(data))
		}
	}
	if result != nil {
		return result
	}
	if service.app.DB != nil {
		raw, err := service.stored(ctx, key)
		var stored Object
		if err == nil && Decode([]byte(raw), &stored) == nil && (!logistics || Str(stored["bridge_url"]) == source.base) && source == service.current.Load() {
			if recovered := catalogParseOptions(stored, false); recovered != nil {
				recovered["stale"] = true
				return recovered
			}
		}
	}
	return catalogDegraded(logistics)
}

func (service *catalogService) BusinessTypes(ctx context.Context, refresh bool) Object {
	return service.options(ctx, false, refresh)
}
func (service *catalogService) Logistics(ctx context.Context, refresh bool) Object {
	return service.options(ctx, true, refresh)
}
