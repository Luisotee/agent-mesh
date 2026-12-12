package cursor

import (
	"context"
	"os/exec"
	"strings"
	"time"
)

// ListedModels runs `cursor-agent --list-models` and returns the model ids it names (unverified live: Cursor's
// CLI docs moved, so the flag and the one-id-per-line shape come from peer tools).
func (a *Adapter) ListedModels(ctx context.Context, binary string, env map[string]string) ([]string, error) {
	if binary == "" {
		binary = "cursor-agent"
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "--list-models")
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

// ParseModelListing reads model ids from `--list-models` output: one id per line, the id being the first field.
func ParseModelListing(out string) []string {
	var ids []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) > 0 {
			ids = append(ids, strings.TrimSuffix(f[0], ":"))
		}
	}
	return ids
}
