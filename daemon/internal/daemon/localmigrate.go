package daemon

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// migrateLocalPins moves the old form of a local model (a `models.pins` entry with a `local` block naming its server,
// routed on OpenCode as `local-<name>/<id>`) to the engine form, once, at start: the server becomes
// `local.engines.<name>` (its URL, health URL, slots and the model's limits), the pin's OpenCode route becomes
// `routes.local` (the served id, so the model runs on every CLI that reaches an engine), and the block is removed.
// Every other setting and every stored agent that names an old id (a chain, a tier, an agent's model or its pending
// reopen) is renamed to `local/<id>` in the same write, so a failure leaves the old form whole. The pin's ratings are
// kept. It runs at start, before any agent is resumed.
func (d *Daemon) migrateLocalPins(ctx context.Context) {
	r := d.store.Read(ctx)
	pinsV, err := d.Setting(r, "models.pins")
	if err != nil {
		return
	}
	pins, _ := cloneJSON(pinsV).(map[string]any)
	if len(pins) == 0 {
		return
	}
	enginesV, _ := d.Setting(r, "local.engines")
	engines, _ := cloneJSON(enginesV).(map[string]any)
	if engines == nil {
		engines = map[string]any{}
	}
	keys := make([]string, 0, len(pins))
	for k := range pins {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var moved []string
	renames := map[string]string{} // old `local-<name>/<id>` → `local/<id>`
	for _, key := range keys {
		pin, _ := pins[key].(map[string]any)
		raw, ok := pin["local"]
		if !ok {
			continue
		}
		var old settings.CatalogLocal
		if b, err := json.Marshal(raw); err != nil || json.Unmarshal(b, &old) != nil || old.BaseURL == "" {
			continue
		}
		routes, _ := pin["routes"].(map[string]any)
		if routes == nil {
			routes = map[string]any{}
		}
		// The engine is the server, not the model: the name its health gives (Basalt says `"service": "basalt"`), else
		// the old provider's, else `local`.
		name, route := "local", map[string]any{}
		named := false
		if n := healthService(ctx, (settings.LocalEngine{URL: old.BaseURL, Health: old.HealthURL}).HealthURL()); n != "" {
			name, named = n, true
		}
		if oc, ok := routes[opencode.Kind].(map[string]any); ok {
			if id, _ := oc["id"].(string); strings.HasPrefix(id, settings.LocalProviderPrefix) {
				provider, _, _ := strings.Cut(id, "/")
				if n := strings.ToLower(strings.TrimPrefix(provider, settings.LocalProviderPrefix)); !named && settings.ValidEngineName(n) {
					name = n
				}
				route = oc
				delete(routes, opencode.Kind)
			}
		}
		served := old.ServedID
		if served == "" {
			if id, _ := route["id"].(string); id != "" {
				_, served, _ = strings.Cut(id, "/")
			}
		}
		if served == "" {
			continue
		}
		eng, _ := engines[name].(map[string]any)
		if eng == nil {
			eng = map[string]any{"url": old.BaseURL}
			if old.HealthURL != "" && old.HealthURL != (settings.LocalEngine{URL: old.BaseURL}).HealthURL() {
				eng["health"] = old.HealthURL
			}
			if old.MaxAgents > 0 {
				eng["max_agents"] = old.MaxAgents
			}
		} else if u, _ := eng["url"].(string); strings.TrimRight(u, "/") != strings.TrimRight(old.BaseURL, "/") {
			d.log.Warn("not moving a local pin: local.engines already names another server under its name", "pin", key, "engine", name)
			continue
		}
		models, _ := eng["models"].(map[string]any)
		if models == nil {
			models = map[string]any{}
		}
		if _, set := models[served]; !set {
			m := map[string]any{}
			if old.Context > 0 {
				m["context"] = old.Context
			}
			if old.Output > 0 {
				m["output"] = old.Output
			}
			if old.Images {
				m["images"] = true
			}
			if len(old.Efforts) > 0 {
				m["efforts"] = old.Efforts
			}
			models[served] = m
		}
		eng["models"] = models
		engines[name] = eng
		if id, _ := route["id"].(string); id != "" {
			renames[id] = settings.LocalPrefix + served
		}
		route["id"] = served
		routes[settings.LocalRoute] = route
		pin["routes"] = routes
		delete(pin, "local")
		pins[key] = pin
		moved = append(moved, key+" → local.engines."+name)
	}
	if len(moved) == 0 {
		return
	}
	enginesLeaf, ok1 := d.schema.Lookup("local.engines")
	pinsLeaf, ok2 := d.schema.Lookup("models.pins")
	if !ok1 || !ok2 {
		return
	}
	ev, err1 := settings.Check(enginesLeaf, engines)
	pv, err2 := settings.Check(pinsLeaf, pins)
	if err1 != nil || err2 != nil {
		d.log.Warn("not moving the local pins: the new form does not validate", "engines_err", err1, "pins_err", err2)
		return
	}
	if err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		if _, _, err := d.changeSetting(tx, enginesLeaf, ev, false); err != nil {
			return err
		}
		if _, _, err := d.changeSetting(tx, pinsLeaf, pv, false); err != nil {
			return err
		}
		return d.renameLocalIDs(tx, renames)
	}); err != nil {
		d.log.Warn("moving the local pins to local.engines", "err", err)
		return
	}
	d.log.Info("moved local pins to local.engines", "moved", strings.Join(moved, ", "))
}

// renameLocalIDs renames the old local model ids wherever a setting (a string or an object key, at any depth) or a
// stored agent (its model, its pending reopen's) names one. A setting that would no longer validate is left as it is.
func (d *Daemon) renameLocalIDs(tx *store.Tx, renames map[string]string) error {
	if len(renames) == 0 {
		return nil
	}
	recs, err := tx.Settings()
	if err != nil {
		return err
	}
	for _, rec := range recs {
		if rec.Key == "models.pins" || rec.Key == "local.engines" {
			continue
		}
		l, ok := d.schema.Lookup(rec.Key)
		if !ok {
			continue
		}
		var v any
		if json.Unmarshal([]byte(rec.Value), &v) != nil {
			continue
		}
		nv, changed := renameJSON(v, renames)
		if !changed {
			continue
		}
		cv, err := settings.Check(l, nv)
		if err != nil {
			d.log.Warn("not renaming the old local model ids in a setting", "key", rec.Key, "err", err)
			continue
		}
		if _, _, err := d.changeSetting(tx, l, cv, false); err != nil {
			return err
		}
	}
	agents, err := tx.AllAgents()
	if err != nil {
		return err
	}
	for _, a := range agents {
		changed := false
		if to, ok := renames[a.Model]; ok {
			a.Model, changed = to, true
		}
		if p := a.PendingReopen; p != nil {
			if to, ok := renames[p.Model]; ok {
				p.Model, changed = to, true
			}
		}
		if changed {
			if err := tx.PutAgent(a); err != nil {
				return err
			}
		}
	}
	return nil
}

// renameJSON returns v with every string and object key found in renames replaced, and whether anything was.
func renameJSON(v any, renames map[string]string) (any, bool) {
	switch t := v.(type) {
	case string:
		if to, ok := renames[t]; ok {
			return to, true
		}
	case []any:
		changed := false
		for i, e := range t {
			if ne, c := renameJSON(e, renames); c {
				t[i], changed = ne, true
			}
		}
		return t, changed
	case map[string]any:
		out, changed := make(map[string]any, len(t)), false
		for k, e := range t {
			ne, c := renameJSON(e, renames)
			if to, ok := renames[k]; ok {
				k, c = to, true
			}
			out[k] = ne
			changed = changed || c
		}
		return out, changed
	}
	return v, false
}

// cloneJSON deep-copies a JSON value (maps, slices, scalars), so an edit never reaches a cached setting.
func cloneJSON(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var out any
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return out
}
