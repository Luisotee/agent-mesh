package copilot

import (
	"context"
	"encoding/json"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ListedModels returns the model ids Copilot documents for its `model` setting (`copilot help config`, checked on
// 1.0.117): Copilot has no command that lists models, and this list is the one its own help gives.
func ListedModels(ctx context.Context, binary string, env map[string]string) ([]string, error) {
	if binary == "" {
		binary = "copilot"
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := proc.CommandContext(ctx, binary, "help", "config")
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

// ParseModelListing reads the quoted ids under the `model` setting of `copilot help config`: the block starts at
// the line naming `model` and ends at the next setting.
func ParseModelListing(out string) []string {
	var ids []string
	in := false
	for _, line := range strings.Split(out, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "`") {
			in = strings.HasPrefix(t, "`model`:")
			continue
		}
		if !in || !strings.HasPrefix(t, "- \"") {
			continue
		}
		if id := strings.Trim(strings.TrimPrefix(t, "- "), "\""); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// DefaultModel is the model Copilot starts on when none is named: the `model` key of its settings file
// (`settings.json` in its home), "" when it names none.
func DefaultModel(env map[string]string) string {
	b, err := os.ReadFile(filepath.Join(Home(env), "settings.json"))
	if err != nil {
		return ""
	}
	var s struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(b, &s) != nil {
		return ""
	}
	return strings.TrimSpace(s.Model)
}
