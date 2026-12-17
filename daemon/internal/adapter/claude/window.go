package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ModelWindow is the context window of a Claude model as Claude Code's own model catalog says it
// (`<config>/cache/model-catalog/<id>-cc.json`: each model's `runtime.max_input_tokens`, checked live on 2.1.336,
// where every Claude 5 model is 1,000,000 and Haiku 4.5 200,000). `model` is what the agent was launched with: an
// alias (`haiku`, `opus`, which take the newest model of that family in the catalog's main section), a full id (a
// date suffix is ignored), and a `[1m]` or `-1m` variant is at least 1,000,000. 0 when the catalog is not there or
// does not know the model: the caller falls back to a guess.
func ModelWindow(env map[string]string, model string) int64 {
	home := configHome(env)
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = filepath.Join(h, ".claude")
		}
	}
	m := strings.ToLower(strings.TrimSpace(model))
	if home == "" || m == "" {
		return 0
	}
	oneM := strings.Contains(m, "[1m]") || strings.HasSuffix(m, "-1m")
	m = strings.TrimSuffix(strings.TrimSuffix(m, "[1m]"), "-1m")
	w := catalogWindow(home, m)
	if oneM && w < 1_000_000 {
		return 1_000_000
	}
	return w
}

type catalogModel struct {
	ID      string `json:"id"`
	Section string `json:"section"`
	Runtime struct {
		MaxInput int64  `json:"max_input_tokens"`
		Family   string `json:"family"`
	} `json:"runtime"`
}

// catalogWindow looks the model up in the newest catalog cache file of the config home.
func catalogWindow(home, model string) int64 {
	files, _ := filepath.Glob(filepath.Join(home, "cache", "model-catalog", "*-cc.json"))
	var best []catalogModel
	var bestAt int64 = -1
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var c struct {
			FetchedAt int64 `json:"fetchedAt"`
			Catalog   struct {
				Config struct {
					Models []catalogModel `json:"models"`
				} `json:"config"`
			} `json:"catalog"`
		}
		if json.Unmarshal(b, &c) == nil && c.FetchedAt > bestAt && len(c.Catalog.Config.Models) > 0 {
			best, bestAt = c.Catalog.Config.Models, c.FetchedAt
		}
	}
	for _, cm := range best { // a full id, with or without its date suffix
		if cm.Runtime.MaxInput > 0 && (cm.ID == model || strings.HasPrefix(cm.ID, model+"-20") || strings.HasPrefix(model, cm.ID+"-20")) {
			return cm.Runtime.MaxInput
		}
	}
	for _, cm := range best { // an alias: the newest model of the family in the main section
		if cm.Runtime.MaxInput > 0 && cm.Section == "main" && cm.Runtime.Family == model {
			return cm.Runtime.MaxInput
		}
	}
	return 0
}

// Claude Code's own idle compaction (code.claude.com/docs/en/settings-reference, `idleCompaction`): on by default, it
// compacts a conversation of at least idleCompactDefault tokens whose prompt cache expired, a size
// CLAUDE_CODE_IDLE_COMPACT_MIN_TOKENS changes (idleCompactMin at least).
const (
	idleCompactDefault = 200_000
	idleCompactMin     = 100_000
)

// IdleCompactAt is the size from which Claude Code's own idle compaction compacts a conversation whose prompt cache
// expired, as Claude reads it for a launch with env: CLAUDE_CODE_IDLE_COMPACT_MIN_TOKENS from env, else from the
// user's settings' `env`, when it is a usable size, else 200,000. 0 when the user's settings turn idle compaction off
// (`"idleCompaction": false`).
func IdleCompactAt(env map[string]string) int64 {
	var settings map[string]any
	if home := configHome(env); home != "" {
		settings = readObject(filepath.Join(home, "settings.json"))
	} else if h, err := os.UserHomeDir(); err == nil {
		settings = readObject(filepath.Join(h, ".claude", "settings.json"))
	}
	if on, ok := settings["idleCompaction"].(bool); ok && !on {
		return 0
	}
	v, ok := env["CLAUDE_CODE_IDLE_COMPACT_MIN_TOKENS"]
	if !ok {
		v, _ = object(settings["env"])["CLAUDE_CODE_IDLE_COMPACT_MIN_TOKENS"].(string)
	}
	if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && n >= idleCompactMin {
		return n
	}
	return idleCompactDefault
}
