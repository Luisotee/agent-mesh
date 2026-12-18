package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
)

// cliState is one known CLI's detected state on this host: whether its binary is found, and its login where a
// cheap file or environment signal proves it. Detection runs no CLI, with one exception: a legacy-named grok
// binary (`agent`/`cursor-agent`) is asked `--version` to tell Grok Build from an old Cursor install (a probe
// can open a login, agy does; a version print cannot).
type cliState struct {
	kind      string
	installed bool
	login     v1.CliLogin
}

// cliKindsAll is every agent CLI the host may run, in the usual order.
var cliKindsAll = []string{"claude", "agy", "opencode", "copilot", "codex", "cursor"}

// cliStates detects every known CLI. It stats binaries the daemon already looks up and, for a few CLIs, the
// credential file their own login writes; nothing is spawned, so it is cheap enough for Hello.
func (d *Daemon) cliStates() []cliState {
	out := make([]cliState, 0, len(cliKindsAll))
	for _, kind := range cliKindsAll {
		_, ok := d.cliBinary(kind)
		st := cliState{kind: kind, installed: ok, login: v1.CliLogin_CLI_LOGIN_UNKNOWN}
		if ok {
			st.login = d.cliLogin(kind)
		}
		out = append(out, st)
	}
	return out
}

func (d *Daemon) cliStateFor(kind string) (cliState, bool) {
	for _, st := range d.cliStates() {
		if st.kind == kind {
			return st, true
		}
	}
	return cliState{kind: kind}, false
}

func (d *Daemon) cliInfo() []*v1.CliInfo {
	states := d.cliStates()
	out := make([]*v1.CliInfo, 0, len(states))
	for _, st := range states {
		out = append(out, &v1.CliInfo{Kind: st.kind, Installed: st.installed, Login: st.login})
	}
	return out
}

// cliLogin proves a login only from a signal the CLI itself documents or writes; anything else stays unknown
// rather than guessing a user is logged out. A CLI whose binary the config names (a test fake, a wrapper) is
// unknown: its home is not the user's, so its files say nothing (the agy probe rule, agylogin.go).
func (d *Daemon) cliLogin(kind string) v1.CliLogin {
	if d.rt != nil && d.rt.cfg.Binaries[kind] != "" {
		return v1.CliLogin_CLI_LOGIN_UNKNOWN
	}
	switch kind {
	case "agy":
		if sig := d.agyTokenSig(""); sig != "" {
			return v1.CliLogin_CLI_LOGIN_IN
		}
		return v1.CliLogin_CLI_LOGIN_OUT // no token file: agy is logged out (its probe is blocked on the same fact)
	case "claude":
		// A key or OAuth token in the daemon's environment is a login the credentials file never sees (an
		// inherited ANTHROPIC_API_KEY is how many hosts run Claude). Bedrock, Vertex and Foundry take cloud
		// credentials that are not a file this can cheaply prove, so they stay unknown rather than guess.
		if d.usageEnv("CLAUDE_CODE_OAUTH_TOKEN") != "" || d.usageEnv("ANTHROPIC_API_KEY") != "" || d.usageEnv("ANTHROPIC_AUTH_TOKEN") != "" {
			return v1.CliLogin_CLI_LOGIN_IN
		}
		if d.usageEnv("CLAUDE_CODE_USE_BEDROCK") != "" || d.usageEnv("CLAUDE_CODE_USE_VERTEX") != "" || d.usageEnv("CLAUDE_CODE_USE_FOUNDRY") != "" {
			return v1.CliLogin_CLI_LOGIN_UNKNOWN
		}
		if goruntime.GOOS == "darwin" {
			return v1.CliLogin_CLI_LOGIN_UNKNOWN // macOS Claude keeps credentials in the Keychain, not only the file
		}
		dir, _, creds := d.claudeUsagePaths("")
		if creds == "" {
			return v1.CliLogin_CLI_LOGIN_UNKNOWN
		}
		if _, err := os.Stat(creds); err == nil {
			return v1.CliLogin_CLI_LOGIN_IN
		}
		if claudeSettingsAuth(dir) {
			return v1.CliLogin_CLI_LOGIN_UNKNOWN // an apiKeyHelper or an env key logs in without the file
		}
		return v1.CliLogin_CLI_LOGIN_OUT
	case "codex":
		// d.usageEnv alone: the daemon's config may mask the key with an empty value for the agents it starts,
		// and a picker must not offer codex as logged in when the codex it would run has no key.
		if d.usageEnv("OPENAI_API_KEY") != "" {
			return v1.CliLogin_CLI_LOGIN_IN
		}
		env := d.cliBaseEnv()
		if h := d.usageEnv("CODEX_HOME"); h != "" {
			env["CODEX_HOME"] = h // its own state folder, as the agent's environment gives it (cfg.Env wins)
		}
		home := codex.Home(env)
		if _, err := os.Stat(filepath.Join(home, "auth.json")); err == nil {
			return v1.CliLogin_CLI_LOGIN_IN
		}
		if codexConfigAuth(home) {
			return v1.CliLogin_CLI_LOGIN_UNKNOWN // a keyring store or a provider's own env key needs no auth file
		}
		return v1.CliLogin_CLI_LOGIN_OUT
	case "opencode":
		// OpenCode runs free models with no login at all, so a missing auth file proves nothing; a present one
		// (the user's own providers) is a login.
		if p := d.opencodeAuthPath(); p != "" {
			if _, err := os.Stat(p); err == nil {
				return v1.CliLogin_CLI_LOGIN_IN
			}
		}
		return v1.CliLogin_CLI_LOGIN_UNKNOWN
	case "cursor":
		// Grok Build: an XAI_API_KEY in the daemon's environment proves this host can run it, and so does the
		// credential file its own login writes (~/.grok/auth.json, verified live on 2.0.21). Without either,
		// stay unknown rather than guess a user is logged out (a deployment or gateway login writes neither).
		if d.usageEnv("XAI_API_KEY") != "" || d.usageEnv("GROK_CODE_XAI_API_KEY") != "" {
			return v1.CliLogin_CLI_LOGIN_IN
		}
		env := d.cliBaseEnv()
		if h := d.usageEnv("GROK_HOME"); h != "" {
			env["GROK_HOME"] = h // its own state folder, as the agent's environment gives it (cfg.Env wins)
		}
		if _, err := os.Stat(filepath.Join(cursor.GrokHome(env), "auth.json")); err == nil {
			return v1.CliLogin_CLI_LOGIN_IN
		}
		return v1.CliLogin_CLI_LOGIN_UNKNOWN
	default: // copilot: no cheap signal confirmed from their own docs; never guess
		return v1.CliLogin_CLI_LOGIN_UNKNOWN
	}
}

func (d *Daemon) opencodeAuthPath() string {
	if x := d.usageEnv("XDG_DATA_HOME"); x != "" {
		return filepath.Join(x, "opencode", "auth.json")
	}
	home := d.usageEnv("HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".local", "share", "opencode", "auth.json")
}

// claudeSettingsAuth reports whether Claude's user settings name another way in than the credentials file: an
// apiKeyHelper command, or an env block with an auth variable. Settings this cannot parse count as one too: a
// login guess must never lock a user out, and `unknown` only stops a picker from greying the CLI.
func claudeSettingsAuth(dir string) bool {
	if dir == "" {
		return false
	}
	b, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		return false
	}
	var s struct {
		APIKeyHelper string            `json:"apiKeyHelper"`
		Env          map[string]string `json:"env"`
	}
	if json.Unmarshal(b, &s) != nil {
		return true // unreadable as JSON: it may hold one of these, so do not call the CLI logged out
	}
	if strings.TrimSpace(s.APIKeyHelper) != "" {
		return true
	}
	for _, k := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN",
		"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY"} {
		if strings.TrimSpace(s.Env[k]) != "" {
			return true
		}
	}
	return false
}

// codexConfigAuth reports whether codex's config names another way in than auth.json: a credential store of its
// own (the keyring) or a model provider with its own env key.
func codexConfigAuth(home string) bool {
	b, err := os.ReadFile(filepath.Join(home, "config.toml"))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, _, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "cli_auth_credentials_store", "env_key":
			return true
		}
	}
	return false
}

// cliUnavailableReason is why a kind cannot start an agent here, or "" when it can. Only a known CLI with a
// proven state gets a reason; an unknown kind (a plugin adapter) is left to its adapter.
func (d *Daemon) cliUnavailableReason(kind string) string {
	st, known := d.cliStateFor(kind)
	if !known {
		return ""
	}
	if !st.installed || !d.installed(kind) {
		return fmt.Sprintf("%s is not installed on this host: install it, then try again", kind)
	}
	if st.login == v1.CliLogin_CLI_LOGIN_OUT {
		return fmt.Sprintf("%s is installed but not logged in on this host: run %s and log in, then try again", kind, binaryName(kind))
	}
	return ""
}

// cliLoggedOut reports whether the host has proof the kind is logged out. A default pick skips it (with the
// reason, like a missing CLI) and a named one is refused.
func (d *Daemon) cliLoggedOut(kind string) bool {
	st, known := d.cliStateFor(kind)
	return known && st.login == v1.CliLogin_CLI_LOGIN_OUT
}

// usableCLI reports whether a kind can start here: installed (adapter and binary) and not known logged out.
func (d *Daemon) usableCLI(kind string) bool {
	return d.installed(kind) && !d.cliLoggedOut(kind)
}

// cliSkipReason is why a kind cannot join a default pick, or "" when it can: not installed, or installed with
// proof it is logged out. A named pick is refused by its own handler with the same words. Nothing is skipped
// on a guess: only a proven state gets a reason.
func (d *Daemon) cliSkipReason(kind string) string {
	if !d.installed(kind) {
		return "not installed"
	}
	if d.cliLoggedOut(kind) {
		return cliLoggedOutReason
	}
	return ""
}

// cliLoggedOutReason is cliSkipReason's word for an installed CLI with no login: a local model skips it (no key).
const cliLoggedOutReason = "installed but not logged in"

// pruneGrokTrust drops the given folders' entries from grok's folder-trust stores: the user's own
// (~/.grok/trusted_folders.toml) and each added grok account's shadow GROK_HOME copy (a regular file there —
// grok's own rewrite may have replaced the seed's link to the user's store; a still-linked copy is pruned
// through the user's store it points at). Every mesh launch passes --trust, which records the worktree there
// for the user's own interactive grok to inherit: a reused path would stay trusted, and the file grew without
// bound. Only the paths named are dropped — callers pass the worktree, never its repo, whose entry may be the
// user's own interactive trust. Called when a worktree is removed and when an agent retires (a fenced launch
// has ended), so a PR head or peer clone does not stay trusted in the user's grok between launches. The
// read-modify-write runs under a sidecar lock and an atomic rewrite; grok's own writes are not locked by it
// (its locking is not documented), so this only serialises the daemon's own prunes against each other.
func (d *Daemon) pruneGrokTrust(paths ...string) {
	drop := map[string]bool{}
	for _, p := range paths {
		if p != "" {
			drop[filepath.Clean(p)] = true
		}
	}
	if len(drop) == 0 {
		return
	}
	files := []string{filepath.Join(cursor.GrokHome(d.cliBaseEnv()), "trusted_folders.toml")}
	if matches, _ := filepath.Glob(filepath.Join(d.paths.Accounts(), "cursor", "*", "trusted_folders.toml")); len(matches) > 0 {
		for _, m := range matches {
			if fi, err := os.Lstat(m); err == nil && fi.Mode()&os.ModeSymlink == 0 {
				files = append(files, m)
			}
		}
	}
	for _, file := range files {
		pruneGrokTrustFile(file, drop)
	}
}

// pruneGrokTrustFile drops the named folders' sections from one trust store under its sidecar lock.
func pruneGrokTrustFile(file string, drop map[string]bool) {
	lock, err := os.OpenFile(file+".agent-mesh.lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return
	}
	defer lock.Close() // closing the file releases the lock
	if err := fsutil.LockFile(lock, true); err != nil {
		return
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return
	}
	var keep []string
	dropping := false
	changed := false
	for _, line := range strings.SplitAfter(string(b), "\n") {
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "[") {
			dropping = false
			if path, ok := grokTrustSectionPath(trimmed); ok && drop[path] {
				dropping, changed = true, true
			}
		}
		if !dropping {
			keep = append(keep, line)
		}
	}
	if !changed {
		return
	}
	_ = fsutil.WriteAtomic(file, []byte(strings.Join(keep, "")), 0o600)
}

// grokTrustSectionPath reads the folder path out of a `[folders."<path>"]` header line.
func grokTrustSectionPath(line string) (string, bool) {
	const prefix = `[folders."`
	if !strings.HasPrefix(line, prefix) {
		return "", false
	}
	rest := line[len(prefix):]
	end := strings.Index(rest, `"]`)
	if end < 0 {
		return "", false
	}
	quoted := `"` + rest[:end] + `"`
	path, err := strconv.Unquote(quoted)
	if err != nil {
		return "", false
	}
	return filepath.Clean(path), true
}

// grokVersionCache memoizes grokVersionOK per binary (path, size, modtime): cliBinary is asked often, and a
// `--version` spawn per ask would cost more than the detection it serves. A success is cached for the
// process life; a failure (spawn error or a non-grok answer) only briefly, so a hung or transiently broken
// binary is refused now without being refused forever, and is not re-spawned on every cliBinary call.
var grokVersionCache sync.Map // string -> grokVersionEntry

type grokVersionEntry struct {
	ok bool
	at time.Time
}

const grokVersionFailureTTL = 5 * time.Minute

// grokVersionOK reports whether a binary found under a legacy grok name (`agent`, `cursor-agent`) really is
// Grok Build: its `--version` print names grok ("grok 2.0.21 (…), public …"), an old Cursor install's does
// not. A binary that cannot be asked or answers something else is refused, so a launch never runs grok flags
// on an old cursor-agent.
func grokVersionOK(bin string) bool {
	key := bin
	if st, err := os.Stat(bin); err == nil {
		key = fmt.Sprintf("%s|%d|%d", bin, st.Size(), st.ModTime().UnixNano())
	}
	if v, ok := grokVersionCache.Load(key); ok {
		e := v.(grokVersionEntry)
		if e.ok || time.Since(e.at) < grokVersionFailureTTL {
			return e.ok
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--version")
	// A minimal environment: the binary is whatever the first PATH match of a generic name happens to be
	// on this host, and it gets no credential environment from the daemon. This probe also runs only when
	// no `grok` binary was found (cliBinary's order), never instead of trusting a real grok.
	home, _ := os.UserHomeDir()
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}
	out, err := cmd.Output()
	ok := err == nil && strings.Contains(strings.ToLower(string(out)), "grok")
	grokVersionCache.Store(key, grokVersionEntry{ok: ok, at: time.Now()})
	return ok
}
