package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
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
