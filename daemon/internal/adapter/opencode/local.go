package opencode

import (
	"encoding/json"
	"strings"
)

// LocalModelEnv carries a local model's server (the daemon's `models.pins` `local` block, as JSON) to this adapter
// for the launch alone: the adapter writes it into the launch's provider config and removes it from the child's
// environment. The daemon sets it only when the launch's model is one of the host's local ones (`local-<name>/<id>`).
const LocalModelEnv = "AGENT_MESH_OPENCODE_LOCAL"

// localModel is the part of the daemon's settings.CatalogLocal a launch needs.
type localModel struct {
	BaseURL  string   `json:"base_url"`
	ServedID string   `json:"served_id"`
	Context  int      `json:"context"`
	Output   int      `json:"output"`
	Images   bool     `json:"images"`
	Efforts  []string `json:"efforts"`
}

// takeLocalModel reads the launch's local model server and removes it from env; nil when the launch has none (or
// its model is not a `local-` one).
func takeLocalModel(env map[string]string, model string) *localModel {
	raw, ok := env[LocalModelEnv]
	delete(env, LocalModelEnv)
	if !ok || !strings.HasPrefix(model, "local-") || !strings.Contains(model, "/") {
		return nil
	}
	var l localModel
	if err := json.Unmarshal([]byte(raw), &l); err != nil || l.BaseURL == "" {
		return nil
	}
	return &l
}

// variants is the efforts the model takes, as the offered set the launch picks its variant from.
func (l *localModel) variants() map[string]any {
	if len(l.Efforts) == 0 {
		return nil
	}
	out := make(map[string]any, len(l.Efforts))
	for _, e := range l.Efforts {
		out[e] = map[string]any{"reasoningEffort": e}
	}
	return out
}

// addLocalProvider declares the local model's provider in a launch's config: an OpenAI-compatible endpoint at the
// server's base URL, the model with its served id, limits, inputs, zero cost and one variant per effort (sent as
// `reasoning_effort`). The key is a placeholder: a local server takes none, and the package wants one. V2's shape
// (`providers`, `package`, `settings`, variants as a list) was checked live on 2.5.1 in an isolated HOME: the
// server's model list showed it with its variants at zero cost. V1's is its documented `provider` shape.
func addLocalProvider(cfg map[string]any, model string, l *localModel, v2 bool) {
	provider, id, _ := strings.Cut(model, "/")
	served := l.ServedID
	if served == "" {
		served = id
	}
	input := []string{"text"}
	if l.Images {
		input = append(input, "image")
	}
	limit := map[string]any{}
	if l.Context > 0 {
		limit["context"] = l.Context
	}
	if l.Output > 0 {
		limit["output"] = l.Output
	}
	mdl := map[string]any{"name": served + " (local)"}
	if len(limit) > 0 {
		mdl["limit"] = limit
	}
	providersKey := "provider"
	var entry map[string]any
	if v2 {
		providersKey = "providers"
		mdl["modelID"] = served
		mdl["capabilities"] = map[string]any{"tools": true, "input": input, "output": []string{"text"}}
		mdl["cost"] = map[string]any{"input": 0, "output": 0}
		if len(l.Efforts) > 0 {
			vs := make([]any, 0, len(l.Efforts))
			for _, e := range l.Efforts {
				vs = append(vs, map[string]any{"id": e, "settings": map[string]any{"reasoningEffort": e}})
			}
			mdl["variants"] = vs
		}
		entry = map[string]any{"name": "Local " + strings.TrimPrefix(provider, "local-"),
			"package":  "@opencode/ai/providers/openai-compatible",
			"settings": map[string]any{"baseURL": l.BaseURL, "apiKey": "local"},
			"models":   map[string]any{id: mdl}}
	} else {
		mdl["id"] = served
		mdl["modalities"] = map[string]any{"input": input, "output": []string{"text"}}
		mdl["cost"] = map[string]any{"input": 0, "output": 0}
		if vs := l.variants(); vs != nil {
			mdl["variants"] = vs
		}
		entry = map[string]any{"name": "Local " + strings.TrimPrefix(provider, "local-"),
			"npm":     "@ai-sdk/openai-compatible",
			"options": map[string]any{"baseURL": l.BaseURL, "apiKey": "local"},
			"models":  map[string]any{id: mdl}}
	}
	providers, _ := cfg[providersKey].(map[string]any)
	if providers == nil {
		providers = map[string]any{}
		cfg[providersKey] = providers
	}
	providers[provider] = entry
}
