package sales

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"
)

const catalogBusinessPath = "/v1/fields/sysIcusIInheritIdIidI4102/options"
const catalogLogisticsPath = "/v1/logistics-companies?enabled_only=1"

type catalogOptions struct {
	mu                     sync.Mutex
	fetch                  sync.Mutex
	policyWrites           sync.RWMutex
	sourceID               string
	seq                    atomic.Int64
	stored, failed, forced time.Time
	failures               int
	cached                 Object
}

func catalogOptionHandler(get func(context.Context, bool) Object) Handler {
	return func(writer http.ResponseWriter, req *http.Request, user Identity) error {
		if err := Permitted(user.Staff()); err != nil {
			return err
		}
		refresh := queryValues(req).integer("refresh")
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
	if doc["degraded"] == true {
		result["degraded"] = true
	}
	return result
}

func (state *catalogOptions) copy(stale bool) Object {
	if state.cached == nil {
		return nil
	}
	result := maps.Clone(state.cached)
	result["options"] = catalogCopy(Objects(result["options"]))
	if stale {
		result["stale"] = true
	}
	return result
}

func (state *catalogOptions) warmStale() bool {
	return !state.failed.IsZero() && !state.failed.Before(state.stored)
}

func (state *catalogOptions) read(ctx context.Context, source *catalogSource, logistics, refresh bool) (Object, int64, string) {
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
		return state.copy(state.warmStale()), 0, ""
	}
	backoff := 15 * time.Second
	if logistics {
		backoff <<= min(2, max(0, state.failures-1))
	}
	if !refresh && time.Since(state.failed) < backoff || logistics && !state.fetch.TryLock() {
		defer state.mu.Unlock()
		return state.copy(true), 0, ""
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
	state.policyWrites.Lock()
	defer state.policyWrites.Unlock()
	state.mu.Lock()
	defer state.mu.Unlock()
	if result := catalogParseOptions(doc, logistics); err == nil && result != nil {
		if result["degraded"] == true {
			state.failed = time.Now()
			state.failures++
			return result, 0, ""
		}
		if result["stale"] != true {
			if state.sourceID == "" {
				state.sourceID = UUID()
			}
			sequence := state.seq.Add(1)
			state.cached, state.stored, state.failed, state.failures = result, time.Now(), time.Time{}, 0
			return state.copy(false), sequence, state.sourceID
		}
	}
	state.failed = time.Now()
	state.failures++
	return state.copy(true), 0, ""
}

func (service *catalogService) persistOption(ctx context.Context, key, sourceID string, sequence int64, value string) error {
	_, err := service.app.DB.ExecContext(ctx, `INSERT INTO system_settings(key,value,updated_at) VALUES(?,?,?)
	ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at
	WHERE CASE
		WHEN NOT json_valid(system_settings.value) THEN 1
		WHEN json_extract(system_settings.value,'$.source_id') IS NOT ? THEN 1
		WHEN COALESCE(CAST(json_extract(system_settings.value,'$.seq') AS INTEGER),0) < ? THEN 1
		ELSE 0
	END = 1`, key, value, Timestamp(), sourceID, sequence)
	return err
}

func (service *catalogService) options(ctx context.Context, logistics, refresh bool) Object {
	source := service.current.Load()
	state, key := &source.business, "zhibang_business_type_options"
	if logistics {
		state, key = &source.logistics, "zhibang_logistics_companies"
	}
	var result Object
	var sequence int64
	var sourceID string
	if source.base != "" {
		result, sequence, sourceID = state.read(ctx, source, logistics, refresh)
	}
	if service.current.Load() != source {
		return catalogDegraded(logistics)
	}
	if service.app.DB != nil && sequence > 0 {
		stored := Object{
			"options":    result["options"],
			"fetched_at": result["fetched_at"],
			"bridge_url": source.base,
			"source_id":  sourceID,
			"seq":        sequence,
		}
		service.settings.RLock()
		if service.current.Load() != source {
			service.settings.RUnlock()
			return catalogDegraded(logistics)
		}
		if state.seq.Load() == sequence {
			if data, err := json.Marshal(stored); err == nil {
				_ = service.persistOption(ctx, key, sourceID, sequence, string(data))
			}
		}
		service.settings.RUnlock()
	}
	if result != nil {
		return result
	}
	if service.app.DB != nil && source.base != "" {
		service.settings.RLock()
		defer service.settings.RUnlock()
		if source != service.current.Load() {
			return catalogDegraded(logistics)
		}
		raw, err := service.stored(ctx, key)
		var stored Object
		if err == nil && Decode([]byte(raw), &stored) == nil && Str(stored["bridge_url"]) == source.base {
			recovered := catalogParseOptions(stored, false)
			if recovered == nil && logistics {
				recovered = catalogParseOptions(stored, true)
			}
			if recovered != nil && recovered["degraded"] != true {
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
