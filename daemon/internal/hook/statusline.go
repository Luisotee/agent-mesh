package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"github.com/Luisotee/agent-mesh/daemon/internal/statedir"
)

// StatusLineOptions configures `mesh statusline --state <dir>`.
type StatusLineOptions struct {
	StateDir string
	Stdin    io.Reader
	Stdout   io.Writer
	Env      func(string) string
	Now      func() time.Time
	// Timeout bounds how long a chained user statusLine command may run.
	Timeout time.Duration
}

// ClaudeUsageSnapshot is written to <state>/claude-usage.json by `mesh statusline` and read by meshd.
type ClaudeUsageSnapshot struct {
	Windows map[string]ClaudeUsageWindow `json:"windows"`
	Fetched float64                      `json:"fetched"`
	Source  string                       `json:"source,omitempty"`
}

// ClaudeUsageWindow is one recorded Claude quota window.
type ClaudeUsageWindow struct {
	Used   float64 `json:"used"`
	Resets string  `json:"resets,omitempty"`
}

var claudeWindowKeys = []string{"five_hour", "seven_day", "seven_day_opus", "seven_day_sonnet"}

// RunStatusLine records Claude Code's `rate_limits` from stdin into <state>/claude-usage.json (the default login) or
// <state>/usage/claude-<account>.json for an added account named in AGENT_MESH_ACCOUNT, and, if the user's own global
// ~/.claude/settings.json defines a statusLine command, runs it with the same stdin and copies its stdout so the
// user's status line is preserved. Never errors out to the caller. A Claude Code on an added account records only
// when its launch names the account (a safe slug): an account config dir with no account named records nothing, so a
// reading of that account's plan can never be taken for the default login's.
func RunStatusLine(o StatusLineOptions) error {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Env == nil {
		o.Env = os.Getenv
	}
	if o.Timeout == 0 {
		o.Timeout = 5 * time.Second
	}
	raw, _ := io.ReadAll(io.LimitReader(o.Stdin, MaxPayload))
	account := o.Env("AGENT_MESH_ACCOUNT")
	records := account != ""
	if records {
		records = statedir.SafeAccountID(account) // never a path out of the state dir
	} else {
		records = !accountConfigDir(o.StateDir, o.Env("CLAUDE_CONFIG_DIR"))
	}
	if o.StateDir != "" && len(raw) > 0 && records {
		if windows := parseStatusLineRateLimits(raw); len(windows) > 0 {
			snap := ClaudeUsageSnapshot{
				Windows: windows,
				Fetched: float64(o.Now().UnixNano()) / 1e9,
				Source:  "statusline",
			}
			if b, err := json.Marshal(snap); err == nil {
				p := statedir.Paths{Dir: o.StateDir}
				usageFile, failedFile := p.ClaudeUsageFor(account), p.ClaudeUsageFailedFor(account)
				_ = os.MkdirAll(filepath.Dir(usageFile), 0o700)
				if err := fsutil.WriteAtomic(usageFile, b, 0o600); err == nil {
					_ = os.Remove(failedFile)
				}
			}
		}
	}
	if o.Env("AGENT_MESH_STATUSLINE") == "1" {
		return nil
	}
	if cmdLine := userStatusLineCommand(o.Env); cmdLine != "" {
		ctx, cancel := context.WithTimeout(context.Background(), o.Timeout)
		defer cancel()
		cmd := proc.ShellCommand(ctx, cmdLine)
		cmd.Stdin = bytes.NewReader(raw)
		cmd.Env = append(os.Environ(), "AGENT_MESH_STATUSLINE=1")
		if out, err := cmd.Output(); err == nil && o.Stdout != nil {
			_, _ = o.Stdout.Write(out)
		}
	}
	return nil
}

// accountConfigDir says whether a Claude config dir is an added account's (`<state>/accounts/claude/<id>`): a Claude
// Code launched with it belongs to that account, not to the user's own login.
func accountConfigDir(stateDir, configDir string) bool {
	if stateDir == "" || configDir == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Join(stateDir, "accounts"), configDir)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func parseStatusLineRateLimits(raw []byte) map[string]ClaudeUsageWindow {
	var top struct {
		RateLimits map[string]json.RawMessage `json:"rate_limits"`
	}
	if json.Unmarshal(raw, &top) != nil || len(top.RateLimits) == 0 {
		return nil
	}
	out := map[string]ClaudeUsageWindow{}
	for _, key := range claudeWindowKeys {
		wraw, ok := top.RateLimits[key]
		if !ok || len(bytes.TrimSpace(wraw)) == 0 || string(bytes.TrimSpace(wraw)) == "null" {
			continue
		}
		var w struct {
			UsedPercentage *float64 `json:"used_percentage"`
			Utilization    *float64 `json:"utilization"`
			ResetsAt       any      `json:"resets_at"`
		}
		if json.Unmarshal(wraw, &w) != nil {
			continue
		}
		var used float64
		switch {
		case w.UsedPercentage != nil:
			used = *w.UsedPercentage
		case w.Utilization != nil:
			used = *w.Utilization
		default:
			continue
		}
		out[key] = ClaudeUsageWindow{
			Used:   used,
			Resets: formatStatusLineReset(w.ResetsAt),
		}
	}
	return out
}

func formatStatusLineReset(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		if x <= 0 {
			return ""
		}
		sec := int64(x)
		if x > 1e12 {
			sec = int64(x / 1000)
		}
		return time.Unix(sec, 0).UTC().Format(time.RFC3339)
	default:
		return ""
	}
}

func userStatusLineCommand(getenv func(string) string) string {
	dir := getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		home := getenv("HOME")
		if home == "" {
			return ""
		}
		dir = filepath.Join(home, ".claude")
	}
	b, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		return ""
	}
	var cfg struct {
		StatusLine *struct {
			Type    string `json:"type"`
			Command string `json:"command"`
		} `json:"statusLine"`
	}
	if json.Unmarshal(b, &cfg) != nil || cfg.StatusLine == nil {
		return ""
	}
	if cfg.StatusLine.Type != "" && cfg.StatusLine.Type != "command" {
		return ""
	}
	return strings.TrimSpace(cfg.StatusLine.Command)
}
