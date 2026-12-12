package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
)

// cliState is one known CLI's detected state on this host: whether its binary is found, and its login where a
// cheap file or environment signal proves it. Detection never runs a CLI: a probe can open a login (agy does).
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
		if sig := d.agyTokenSig(); sig != "" {
			return v1.CliLogin_CLI_LOGIN_IN
		}
		return v1.CliLogin_CLI_LOGIN_OUT // no token file: agy is logged out (its probe is blocked on the same fact)
	case "claude":
		// A key or OAuth token in the daemon's environment is a login the credentials file never sees (an
		// inherited ANTHROPIC_API_KEY is how many hosts run Claude). Bedrock and Vertex take cloud credentials
		// that are not a file this can cheaply prove, so they stay unknown rather than guess.
		if d.usageEnv("CLAUDE_CODE_OAUTH_TOKEN") != "" || d.usageEnv("ANTHROPIC_API_KEY") != "" || d.usageEnv("ANTHROPIC_AUTH_TOKEN") != "" {
			return v1.CliLogin_CLI_LOGIN_IN
		}
		if d.usageEnv("CLAUDE_CODE_USE_BEDROCK") != "" || d.usageEnv("CLAUDE_CODE_USE_VERTEX") != "" {
			return v1.CliLogin_CLI_LOGIN_UNKNOWN
		}
		if goruntime.GOOS == "darwin" {
			return v1.CliLogin_CLI_LOGIN_UNKNOWN // macOS Claude keeps credentials in the Keychain, not only the file
		}
		_, _, creds := d.claudeUsagePaths()
		if creds == "" {
			return v1.CliLogin_CLI_LOGIN_UNKNOWN
		}
		if _, err := os.Stat(creds); err == nil {
			return v1.CliLogin_CLI_LOGIN_IN
		}
		return v1.CliLogin_CLI_LOGIN_OUT
	case "codex":
		// d.usageEnv alone: the daemon's config may mask the key with an empty value for the agents it starts,
		// and a picker must not offer codex as logged in when the codex it would run has no key.
		if d.usageEnv("OPENAI_API_KEY") != "" {
			return v1.CliLogin_CLI_LOGIN_IN
		}
		auth := filepath.Join(codex.Home(d.cliBaseEnv()), "auth.json")
		if _, err := os.Stat(auth); err == nil {
			return v1.CliLogin_CLI_LOGIN_IN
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
	default: // copilot, cursor: no cheap signal confirmed from their own docs; never guess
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
		return "installed but not logged in"
	}
	return ""
}
