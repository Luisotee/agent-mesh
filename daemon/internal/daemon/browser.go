// The user's own browser (`--chrome` on every CLI): for agy and OpenCode the daemon treats `--chrome` in
// `Agent.launch_args` as a mesh flag. Neither CLI has a browser flag (`agy --help`, `opencode --help`), so it is
// stripped before argv and added as the `browser` MCP server from `browser.mcp` instead (OpenCode's `browse`
// server, stdio, proxying to a local relay on 127.0.0.1:19988 that the user's real browser dials). Claude keeps its
// native `--chrome`. If either CLI ever ships its own `--chrome`, this translation shadows it: check their `--help`
// and change here.
package daemon

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// browserServer is the MCP server name the translation adds.
const browserServer = "browser"

// browserWanted is whether the launch asks for the user's browser: agy or OpenCode with `--chrome`, on a role
// that may drive it. Fenced agents (askers, reviewers) inherit the host's launch args but get no browser: an
// untrusted PR head must not drive the user's logged-in browser. A researcher runs on the run's own repo and may
// drive it.
func browserWanted(kind string, role v1.AgentRole, args []string) bool {
	if kind != "agy" && kind != "opencode" {
		return false
	}
	if adapter.Fenced(role) {
		return false
	}
	for _, a := range args {
		if a == "--chrome" {
			return true
		}
	}
	return false
}

// withResearchBrowser starts a researcher with the user's browser: `--chrome` (deduped) when the kind is claude,
// agy or opencode. A researcher runs on the run's own repo, so unlike an asker or reviewer it may drive the user's
// logged-in browser. Other roles pass through unchanged.
func withResearchBrowser(kind string, role v1.AgentRole, args []string) []string {
	if role != v1.AgentRole_AGENT_ROLE_RESEARCHER {
		return args
	}
	if kind != "claude" && kind != "agy" && kind != "opencode" {
		return args
	}
	for _, a := range args {
		if a == "--chrome" {
			return args
		}
	}
	return append(append([]string(nil), args...), "--chrome")
}

// stripChrome drops the mesh `--chrome` flag before argv. agy and OpenCode have no such flag, so it is always
// dropped for them; for any other CLI it is dropped when the role is fenced (a Claude asker or reviewer must not
// drive the user's browser either). A researcher on Claude keeps native `--chrome`.
func stripChrome(kind string, role v1.AgentRole, args []string) []string {
	if kind != "agy" && kind != "opencode" && !adapter.Fenced(role) {
		return args
	}
	out := make([]string, 0, len(args))
	for _, a := range args {
		if a == "--chrome" {
			continue
		}
		out = append(out, a)
	}
	if len(out) == len(args) {
		return args
	}
	return out
}

// browserArgv is the `browser.mcp` setting: the argv of the browser MCP server. Default `["browse", "mcp"]`.
func (d *Daemon) browserArgv(r store.Reader) []string {
	if argv, err := d.settingStrings(r, "browser.mcp"); err == nil && len(argv) > 0 {
		return argv
	}
	return []string{"browse", "mcp"}
}

// defaultBrowse is whether argv[0] names the browse server's own binary rather than a custom `browser.mcp`: only
// then do the ~/.local/bin-first order and the xdg-open guard apply.
func defaultBrowse(argv0 string) bool {
	base := filepath.Base(argv0)
	return base == "browse" || base == "browse.exe"
}

// isXdgOpen is whether path resolves to xdg-open: on Debian/Ubuntu /usr/bin/browse is xdg-utils' symlink to
// xdg-open, which must never become an agent's MCP server (it would run `xdg-open mcp`).
func isXdgOpen(path string) bool {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	return filepath.Base(resolved) == "xdg-open"
}

// resolveBrowser finds the browser MCP binary. For the default browse, ~/.local/bin (where `browse install` puts it)
// comes before the agent's PATH, since on Debian/Ubuntu /usr/bin/browse is xdg-utils' symlink to xdg-open, and a
// candidate that resolves to xdg-open is never accepted (treated as not installed). A custom `browser.mcp` keeps
// the old order (the agent's PATH, then ~/.local/bin), then the daemon's own PATH.
func resolveBrowser(env map[string]string, argv0 string) (string, bool) {
	home := env["HOME"]
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	localBin := ""
	if home != "" {
		localBin = filepath.Join(home, ".local", "bin")
	}
	var dirs []string
	if defaultBrowse(argv0) {
		if localBin != "" {
			dirs = append(dirs, localBin)
		}
		dirs = append(dirs, filepath.SplitList(env["PATH"])...)
	} else {
		dirs = append(dirs, filepath.SplitList(env["PATH"])...)
		if localBin != "" {
			dirs = append(dirs, localBin)
		}
	}
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		if p, ok := lookPath(argv0, dir); ok {
			if defaultBrowse(argv0) && isXdgOpen(p) {
				continue
			}
			return p, true
		}
	}
	if p, err := exec.LookPath(argv0); err == nil && p != "" {
		if defaultBrowse(argv0) && isXdgOpen(p) {
			return "", false
		}
		return p, true
	}
	return "", false
}

// browserLaunch translates `--chrome` for agy and OpenCode: the returned args have it stripped, and the returned
// bytes hold the added MCP servers (a JSON object of Claude-shape entries, `{"browser": {...}}`) for the
// adapter's `added_mcp_servers`. Claude and Copilot are untouched. A missing binary means no server (the third
// result): the agent starts anyway and is told how to install it.
func (d *Daemon) browserLaunch(r store.Reader, kind string, role v1.AgentRole, args []string, env map[string]string) (filtered []string, added []byte, missing bool) {
	filtered = stripChrome(kind, role, args)
	if !browserWanted(kind, role, args) {
		return filtered, nil, false
	}
	argv := d.browserArgv(r)
	if len(argv) == 0 {
		return filtered, nil, true
	}
	bin, ok := resolveBrowser(env, argv[0])
	if !ok {
		d.log.Warn("no browser MCP server found (--chrome): agent starts without browser tools", "want", argv[0])
		return filtered, nil, true
	}
	entry := map[string]any{"command": bin}
	if len(argv) > 1 {
		entry["args"] = argv[1:]
	}
	added, err := json.Marshal(map[string]any{browserServer: entry})
	if err != nil {
		return filtered, nil, true
	}
	return filtered, added, false
}

// noteBrowserMissing tells a stored agent its `--chrome` found no browse binary, with the install command.
// The spawn path calls it after the agent is stored (planLaunch runs before that); the reopen path's agent is
// already stored, so planLaunch's caller uses this too.
func (d *Daemon) noteBrowserMissing(ctx context.Context, agentID string) {
	body := "[mesh info browser] `--chrome`: no browse on this host, so you have no browser tools; tell the user to run `npx @opencode/browse install --agent none` where their browser runs"
	err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(agentID)
		if err != nil || stopped(cur) {
			return nil
		}
		_, err = storeMessage(tx, cur, v1.MessageType_MESSAGE_TYPE_INFO, body)
		return err
	})
	if err != nil {
		d.log.Warn("telling the agent browse is missing failed", "agent", agentID, "err", err)
		return
	}
	d.deliverSoon(agentID)
}
