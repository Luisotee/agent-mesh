// The user's own browser on every CLI except Copilot: `--chrome` or `--mcp browse` gives an agent the `browse`
// MCP server from `browser.mcp` (stdio `browse mcp`, proxying to a local relay on 127.0.0.1:19988 that the user's
// real browser dials). Claude keeps its native `--chrome` on its own provider; on a gateway launch (an OpenCode
// Go model, or a `local/` model) Claude cannot serve `--chrome`, so the `browse` MCP server is added through its
// MCP file instead, as on any `--mcp browse` Claude launch. agy, OpenCode, Codex and Cursor have no browser flag,
// so `--chrome` is stripped before argv and the server arrives as the launch's `added_mcp_servers`. If any of
// them ever ships its own `--chrome`, this translation shadows it: check their `--help` and change here.
package daemon

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// browserServer is the MCP server name the translation adds: the same name `browse install` writes.
const browserServer = "browse"

// browserInject reports whether a kind/model takes the browser as an injected MCP server (never its own flag):
// agy, OpenCode, Codex and Cursor always, and Claude on a gateway launch (an OpenCode Go model, or a `local/`
// model) because Claude Code cannot serve native `--chrome` through a third-party gateway. Claude on its own
// provider keeps native `--chrome` and takes the server only through its MCP file.
func browserInject(kind, model string) bool {
	if injectedKind(kind) {
		return true
	}
	return kind == "claude" && (goModel(kind, model) || isLocalModel(model))
}

// injectedKind reports whether a kind always takes the browser as an injected MCP server, whatever its model:
// agy, OpenCode, Codex and Cursor (they have no browser flag of their own).
func injectedKind(kind string) bool {
	return kind == "agy" || kind == "opencode" || kind == "codex" || kind == "cursor"
}

// browserWanted is whether the launch asks for the user's browser through the `browse` MCP server: `--mcp browse`
// on any MCP-capable CLI, or `--chrome` on a launch that takes the injected server, on a role that may drive it.
// Claude's `--chrome` alone is its native browser on Claude's own provider, not this server; on a gateway Claude
// launch it is translated to the injected server. Fenced agents (askers, reviewers) inherit the host's launch
// args but get no browser: an untrusted PR head must not drive the user's logged-in browser. A researcher runs
// on the run's own repo and may drive it.
func browserWanted(kind string, role v1.AgentRole, args, mcp []string, model string) bool {
	if !mcpAgentKind(kind) || adapter.Fenced(role) {
		return false
	}
	if slices.Contains(mcp, browserServer) {
		return true
	}
	return browserInject(kind, model) && slices.Contains(args, "--chrome")
}

// browseEntry is the synthetic `browse` server's config entry for a launch, resolved from `browser.mcp`: ok is
// false when no usable binary exists (the agent then starts without browser tools and is told how to install it).
func (d *Daemon) browseEntry(r store.Reader, env map[string]string) (entry map[string]any, ok bool) {
	argv := d.browserArgv(r)
	if len(argv) == 0 {
		return nil, false
	}
	bin, found := resolveBrowser(env, argv[0])
	if !found {
		return nil, false
	}
	entry = map[string]any{"command": bin}
	if len(argv) > 1 {
		entry["args"] = argv[1:]
	}
	// The relay may read and write uploaded files only under its file roots (os.tmpdir(), /tmp and
	// OPENCODE_BROWSER_FILE_ROOTS): the agents' temp root, which agentEnv puts in every agent's environment,
	// lets one agent upload a file another wrote there.
	if roots := env["OPENCODE_BROWSER_FILE_ROOTS"]; roots != "" {
		entry["env"] = map[string]string{"OPENCODE_BROWSER_FILE_ROOTS": roots}
	}
	return entry, true
}

// withResearchBrowser starts a researcher with the user's browser: `--chrome` (deduped) on every CLI except
// Copilot. A researcher runs on the run's own repo, so unlike an asker or reviewer it may drive the user's
// logged-in browser. browserLaunch translates it to the injected `browse` server on a gateway Claude launch.
// Other roles pass through unchanged.
func withResearchBrowser(kind string, role v1.AgentRole, args []string) []string {
	if role != v1.AgentRole_AGENT_ROLE_RESEARCHER {
		return args
	}
	if kind != "claude" && !injectedKind(kind) {
		return args
	}
	for _, a := range args {
		if a == "--chrome" {
			return args
		}
	}
	return append(append([]string(nil), args...), "--chrome")
}

// withoutChrome is args without `--chrome`: a courier's browser is the `browse` server on every CLI, Claude's own
// included (its native `--chrome` drives whichever Chrome has Claude's extension, not the profile set aside for it).
func withoutChrome(args []string) []string {
	return slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "--chrome" })
}

// launchPins is whether an agent's launch arguments keep it on its CLI: any flag beside --chrome, which a move now
// carries over as the successor's own browser ask (carryToSuccessor, handover.go).
func launchPins(args []string) bool {
	for _, a := range args {
		if a != "--chrome" {
			return true
		}
	}
	return false
}

// stripChrome drops the mesh `--chrome` flag before argv. The injected kinds have no such flag, so it is always
// dropped for them; for any other CLI it is dropped when the role is fenced (a Claude asker or reviewer must not
// drive the user's browser either) or when a Claude launch goes through a gateway (native `--chrome` cannot be
// served there). A researcher on Claude's own provider keeps native `--chrome`.
func stripChrome(kind string, role v1.AgentRole, args []string, model string) []string {
	if !browserInject(kind, model) && !adapter.Fenced(role) {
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

// browserLaunch translates the browser ask for a launch: the returned args have `--chrome` stripped where the
// kind has no such flag or where a Claude launch goes through a gateway, and the returned bytes hold the added
// MCP servers (a JSON object of Claude-shape entries, `{"browse": {...}}`) for the adapter's `added_mcp_servers`.
// Claude takes its browse server through its MCP file instead (leanLaunch; its adapter has no added-servers
// path), on its own provider and on a gateway, so here it only reports a missing binary. Copilot is untouched.
// A missing binary means no server (the third result): the agent starts anyway and is told how to install it.
func (d *Daemon) browserLaunch(r store.Reader, kind string, role v1.AgentRole, args, mcp []string, env map[string]string, model string) (filtered []string, added []byte, missing bool) {
	filtered = stripChrome(kind, role, args, model)
	if !browserWanted(kind, role, args, mcp, model) {
		return filtered, nil, false
	}
	entry, ok := d.browseEntry(r, env)
	if !ok {
		want := d.browserArgv(r)
		d.log.Warn("no browser MCP server found: agent starts without browser tools", "want", want)
		return filtered, nil, true
	}
	if kind == "opencode" && adapter.ReadOnly(role) {
		// The shell fence of a read-only browser agent allows the browser tools, `execute` included, so its MCP
		// server offers the same (OpenCode's default is the plain tools only): the shell is never wider than the
		// server the agent was started with.
		if argv := d.browserArgv(r); defaultBrowse(argv[0]) {
			if args, isArgs := entry["args"].([]string); isArgs && !slices.Contains(args, "--tools") {
				entry["args"] = append(append([]string{}, args...), "--tools", "all")
			}
		}
	}
	// No added server here when the browse server arrives another way: Claude takes it through its MCP
	// config file (leanLaunch; its adapter has no added-servers path, on its own provider and on a gateway
	// alike, with --chrome already stripped above), and a kind that does not take the injected server
	// (Copilot, an unknown kind) gets none.
	if kind == "claude" || !browserInject(kind, model) {
		return filtered, nil, false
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
	body := "[mesh info browser] `--chrome`/`--mcp browse`: no browse on this host, so you have no browser tools; tell the user to run `npx @opencode/browse install --agent none` where their browser runs"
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
