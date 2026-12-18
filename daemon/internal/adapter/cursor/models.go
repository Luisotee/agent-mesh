package cursor

import (
	"context"
	"os/exec"
	"strings"
	"time"
)

// ListedModels runs `grok models` and returns the model ids it names (verified live on 2.0.21: on the Free
// plan it lists only `grok-4.7`, the default; a signed-out run lists only `default`).
func (a *Adapter) ListedModels(ctx context.Context, binary string, env map[string]string) ([]string, error) {
	if binary == "" {
		binary = "grok"
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "models")
	var pairs []string
	for k, v := range env {
		pairs = append(pairs, k+"="+v)
	}
	cmd.Env = pairs
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return ParseModelListing(string(out)), nil
}

// ParseModelListing reads model ids from `grok models` output: the listed lines are `  * <id> (default)`,
// and a `Default model: <id>` line names the default too. Everything else (the signed-out banner, headings)
// is prose, never a model.
func ParseModelListing(out string) []string {
	var ids []string
	seen := map[string]bool{}
	add := func(id string) {
		id = strings.TrimSuffix(strings.TrimSpace(id), ",")
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "* "):
			if f := strings.Fields(line); len(f) >= 2 {
				add(f[1])
			}
		case strings.HasPrefix(line, "Default model:"):
			if f := strings.Fields(line); len(f) >= 3 {
				add(f[2])
			}
		}
	}
	return ids
}
