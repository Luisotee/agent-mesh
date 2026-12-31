package codex

import (
	"context"
	"encoding/json"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"strings"
	"time"
)

// ListedModels runs `codex debug models` and returns the model ids it names (unverified live: the command and
// its JSON shape come from OpenAI's docs and peer tools; a plain-line listing is read too).
func (a *Adapter) ListedModels(ctx context.Context, binary string, env map[string]string) ([]string, error) {
	if a.ListModels != nil {
		return a.ListModels(ctx, binary, env)
	}
	if binary == "" {
		binary = "codex"
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := proc.CommandContext(ctx, binary, "debug", "models")
	cmd.Env = envList(env)
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return ParseModelListing(string(out)), nil
}

func envList(env map[string]string) []string {
	var out []string
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	return out
}

// ParseModelListing reads model ids from `codex debug models` output: a JSON object with a `models` list whose
// entries carry `slug` or `id`, or one id per line.
func ParseModelListing(out string) []string {
	var doc struct {
		Models []struct {
			Slug string `json:"slug"`
			ID   string `json:"id"`
		} `json:"models"`
	}
	if json.Unmarshal([]byte(out), &doc) == nil && len(doc.Models) > 0 {
		var ids []string
		for _, m := range doc.Models {
			id := m.Slug
			if id == "" {
				id = m.ID
			}
			if id != "" {
				ids = append(ids, id)
			}
		}
		if len(ids) > 0 {
			return ids
		}
	}
	var ids []string
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) > 0 && strings.Contains(f[0], "-") {
			ids = append(ids, f[0])
		}
	}
	return ids
}
