package cli

// `mesh adopt` and the identity of an adopted session: a user's own Claude Code or OpenCode session the daemon
// made a run's root has no AGENT_MESH_TOKEN in its environment (the daemon didn't start it). Its `mesh` finds the
// identity the daemon kept for it by walking up its own process tree to that session (daemon/internal/daemon/adopt.go).

import (
	"math"
	"net/http"
	"os"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/client"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"github.com/Luisotee/agent-mesh/daemon/internal/statedir"
)

// ancestorsOf is ancestors; tests replace it.
var ancestorsOf = ancestors

// ancestors are the processes above this one, nearest first (at most 24).
func ancestors() []int {
	var out []int
	for pid := os.Getppid(); pid > 1 && len(out) < 24; {
		out = append(out, pid)
		next, err := proc.PPID(pid)
		if err != nil {
			break
		}
		pid = next
	}
	return out
}

// adoptableAbove is the nearest process above this one that is a Claude Code session (a record under the Claude
// config folder, `sessions/<pid>.json`, whose `procStart` is that process's own), an OpenCode process, or an
// Antigravity (`agy`) process, and which CLI it is.
func adoptableAbove(env Env) (pid int, start uint64, kind string, ok bool) {
	cfg := map[string]string{"CLAUDE_CONFIG_DIR": env.Getenv("CLAUDE_CONFIG_DIR"), "HOME": env.Getenv("HOME")}
	table, _ := proc.Table()
	for _, p := range ancestorsOf() {
		t, err := proc.StartTicks(p)
		if err != nil {
			continue
		}
		if _, ok := claude.ReadSession(cfg, p, t); ok {
			return p, t, claude.Kind, true
		}
		for _, in := range table {
			if in.PID != p {
				continue
			}
			if opencode.IsProcess(in.Argv) {
				return p, t, opencode.Kind, true
			}
			if agy.IsProcess(in.Argv) {
				return p, t, agy.Kind, true
			}
		}
	}
	return 0, 0, "", false
}

// agyAdoptHeaders collects an agy session's live language-server credentials from env into local Unix-socket HTTP
// headers. Returns nil unless all three ANTIGRAVITY_* variables are present.
func agyAdoptHeaders(env Env, includeCwd bool) http.Header {
	addr := strings.TrimSpace(env.Getenv(agy.EnvLSAddress))
	csrf := strings.TrimSpace(env.Getenv(agy.EnvCSRFToken))
	conv := strings.TrimSpace(env.Getenv(agy.EnvConversationID))
	if addr == "" || csrf == "" || conv == "" {
		return nil
	}
	h := make(http.Header)
	h.Set(agy.HeaderAddress, addr)
	h.Set(agy.HeaderCSRF, csrf)
	h.Set(agy.HeaderConversation, conv)
	if includeCwd {
		getwd := env.Getwd
		if getwd == nil {
			getwd = os.Getwd
		}
		if cwd, err := getwd(); err == nil && cwd != "" {
			h.Set(agy.HeaderCwd, cwd)
		}
	}
	return h
}

// withAdoptedIdentity makes a `mesh` run from an adopted session act as that session's root: when no
// AGENT_MESH_TOKEN is set and a process above is an adopted session (its file in the state dir, and the process
// still the one that started at the recorded time), the AGENT_MESH_* variables the daemon recorded are the
// environment's.
func withAdoptedIdentity(env Env, state string) Env {
	if state == "" || env.Getenv(client.TokenEnv) != "" {
		return env
	}
	paths := statedir.Paths{Dir: state}
	for _, p := range ancestorsOf() {
		f, err := paths.ReadAdopted(p)
		if err != nil || f.Pid != p || !proc.Same(p, f.Start) || f.Env[client.TokenEnv] == "" {
			continue
		}
		// A shared OpenCode 2 service is one pid for every session, so a shell in another of its sessions must not act
		// as the adopted root: the file names its session, and the session's own shell has it in OPENCODE_SESSION_ID
		// (OpenCode 2 natively, 1.x through the adopt plugin).
		if f.Session != "" {
			if s := env.Getenv("OPENCODE_SESSION_ID"); s != "" && s != f.Session {
				continue
			}
		}
		inner := env.Getenv
		env.Getenv = func(k string) string {
			if v := inner(k); v != "" {
				return v
			}
			if strings.HasPrefix(k, "AGENT_MESH_") {
				return f.Env[k]
			}
			return ""
		}
		// An adopted agy root sends its live credentials on every local mesh command so meshd re-captures them in
		// memory immediately after a daemon restart (nothing is stored on disk).
		if h := agyAdoptHeaders(env, false); len(h) > 0 {
			env.dialHeaders = h
		}
		return env
	}
	return env
}

// identityFor is the environment a command runs in: an adopted session's `mesh` acts as its root, except
// `mesh adopt`, which acts as the user's device (the daemon refuses anyone else, and says what a session that is
// a root already needs).
func identityFor(args []string, env Env, state string) Env {
	if len(args) > 0 && args[0] == "adopt" {
		if h := agyAdoptHeaders(env, true); len(h) > 0 {
			env.dialHeaders = h
		}
		return env
	}
	return withAdoptedIdentity(env, state)
}

// fillAdoptRequest gives `mesh adopt` the session it runs in, unless --pid was given. For an OpenCode session it also
// leaves the daemon a hint naming the session and folder: OpenCode puts its current session in OPENCODE_SESSION_ID in
// every shell command's environment, and a shared OpenCode 2 service's process and folder name none of its sessions.
// It returns the hint's path for the caller to remove after the call.
func fillAdoptRequest(env Env, req proto.Message) (hint string) {
	m := req.ProtoReflect()
	pidF := m.Descriptor().Fields().ByName("pid")
	startF := m.Descriptor().Fields().ByName("pid_start_ticks")
	if pidF == nil || startF == nil || m.Has(pidF) {
		return ""
	}
	pid, start, kind, ok := adoptableAbove(env)
	if !ok {
		return ""
	}
	m.Set(pidF, protoreflect.ValueOfInt32(int32Clamped(pid)))
	m.Set(startF, protoreflect.ValueOfUint64(start))
	if kind != opencode.Kind {
		return ""
	}
	session := env.Getenv("OPENCODE_SESSION_ID")
	cwd, err := os.Getwd()
	if session == "" || err != nil || cwd == "" {
		return ""
	}
	cfg := map[string]string{"XDG_CONFIG_HOME": env.Getenv("XDG_CONFIG_HOME"), "HOME": env.Getenv("HOME")}
	path := opencode.AdoptHintPath(cfg, pid, start)
	if err := opencode.WriteAdoptHint(path, opencode.AdoptHint{Session: session, Cwd: cwd, At: time.Now()}); err != nil {
		return ""
	}
	return path
}

// int32Clamped converts n to an int32, saturating at the type's bounds, so a pid read from the process table keeps its
// meaning instead of wrapping.
func int32Clamped(n int) int32 {
	if n > math.MaxInt32 {
		return math.MaxInt32
	}
	if n < math.MinInt32 {
		return math.MinInt32
	}
	return int32(n)
}
