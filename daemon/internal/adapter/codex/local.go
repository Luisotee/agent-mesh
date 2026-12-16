package codex

import (
	"encoding/json"
	"strconv"
	"strings"
)

// LocalModelEnv carries a local model's engine (from the daemon's `local.engines`, as JSON) to this adapter for the
// launch alone: the adapter turns it into a `local` model provider on the command line (`-c model_providers.local=…`,
// the Responses API, no key) and removes it from the child's environment. The daemon sets it only when the launch's
// model is a local one (`local/<id>`).
const LocalModelEnv = "AGENT_MESH_CODEX_LOCAL"

type localModel struct {
	BaseURL  string `json:"base_url"`
	ServedID string `json:"served_id"`
	Context  int    `json:"context"`
}

// localArgs reads the launch's local engine and removes it from env, and returns the flags that select it plus the
// model to pass to `--model` (the served id). No flags, and model unchanged, when the launch has none.
func localArgs(env map[string]string, model string) ([]string, string) {
	raw, ok := env[LocalModelEnv]
	delete(env, LocalModelEnv)
	if !ok {
		return nil, model
	}
	var l localModel
	if err := json.Unmarshal([]byte(raw), &l); err != nil || l.BaseURL == "" {
		return nil, model
	}
	if l.ServedID != "" {
		model = l.ServedID
	} else {
		model = strings.TrimPrefix(model, "local/")
	}
	// TOML inline table: a JSON string is a valid TOML basic string, so the URL is quoted safely.
	args := []string{"-c", "model_providers.local={ name = \"Local\", base_url = " + jsonString(l.BaseURL) +
		", wire_api = \"responses\", requires_openai_auth = false }", "-c", "model_provider=\"local\""}
	if l.Context > 0 {
		args = append(args, "-c", "model_context_window="+strconv.Itoa(l.Context))
	}
	return args, model
}
