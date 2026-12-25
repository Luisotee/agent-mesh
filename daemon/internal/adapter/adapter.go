// Package adapter holds the agent CLI adapters. An adapter is a CliAdapterService (the plugin interface in
// proto/agentmesh/adapter/v1): the built-ins implement it in process, and a process plugin will serve the
// same service from its own binary. The daemon knows CLIs only through it.
package adapter

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"connectrpc.com/connect"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1/adapterv1connect"
	agentmeshv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/inputbox"
	"github.com/Luisotee/agent-mesh/daemon/internal/statedir"
)

const (
	// CapInterruptEsc is the capability of a CLI whose turn one Esc interrupts, leaving it at its prompt
	// (InterruptAgent).
	CapInterruptEsc = "interrupt-esc"
	// CapInterruptEscEsc is the capability of a CLI whose turn two Escs in a row interrupt (OpenCode: the first
	// only arms it).
	CapInterruptEscEsc = "interrupt-esc-esc"
	// CapSendNow is the capability of a CLI with a chord that sends the typed prompt at once, ahead of the running
	// turn (Claude Code's chat:sendNow, Ctrl+X Ctrl+S).
	CapSendNow = "send-now"
	// CapSendNowAltM is the capability of a CLI whose Alt+M (`Esc m` in one write) sends the typed prompt at once as
	// part of the running turn, without stopping it (agy, with its `Queued Messages` setting on Queue).
	CapSendNowAltM = "send-now-alt-m"
	// CapRewind is the capability of a CLI whose conversation the daemon can take back to before a prompt (RewindAgent).
	CapRewind = "rewind"
	// LocalSoloEnv is set to "1" in a launch's env when it runs on a local engine with max_agents <= 1: adapters
	// disable in-CLI subagents (and background title calls) so a single conversation keeps the engine's KV cache.
	LocalSoloEnv = "AGENT_MESH_LOCAL_SOLO"
)

// ReadOnly reports whether a role may not change code: an asker, a reviewer, or a researcher.
func ReadOnly(role agentmeshv1.AgentRole) bool {
	return role == agentmeshv1.AgentRole_AGENT_ROLE_ASKER || role == agentmeshv1.AgentRole_AGENT_ROLE_REVIEWER || role == agentmeshv1.AgentRole_AGENT_ROLE_RESEARCHER
}

// Fenced reports whether a role reads code nobody trusted: an asker or a reviewer on a PR head or a peer
// repo. A researcher runs on the run's own repo, so it keeps the repo's rules and context.
func Fenced(role agentmeshv1.AgentRole) bool {
	return role == agentmeshv1.AgentRole_AGENT_ROLE_ASKER || role == agentmeshv1.AgentRole_AGENT_ROLE_REVIEWER
}

// IsolatedWorktree reports whether cwd is a folder of its own, not the repo's main checkout (the user's): only there may
// the daemon rewrite files for a read-only agent.
func IsolatedWorktree(cwd, repo string) bool {
	return cwd != "" && (repo == "" || filepath.Clean(cwd) != filepath.Clean(repo))
}

// FencedWorktree reports whether a read-only agent's launch fences the config that runs code of what it reads (a PR
// head, a registered peer's upstream: neither is the user's): cwd is a folder of its own, never the user's checkout.
// A peer's checkout is shared by its askers, so the daemon keeps its fence state per checkout, not per agent.
func FencedWorktree(cwd, repo string) bool {
	return IsolatedWorktree(cwd, repo)
}

// NeutralFile is a worktree file that replaces a file of an untrusted PR head with content that runs nothing, only
// when the head has one at rel (Lstat: a symlink counts and is never followed); git-excluded and never merged into the
// committed version. Nil when cwd has none.
func NeutralFile(cwd, rel, content string) *adapterv1.WorktreeFile {
	if _, err := os.Lstat(filepath.Join(cwd, filepath.FromSlash(rel))); err != nil {
		return nil
	}
	return &adapterv1.WorktreeFile{Path: rel, Content: []byte(content), Mode: 0o600, GitExclude: true}
}

// Adapter is one CLI's adapter.
type Adapter = adapterv1connect.CliAdapterServiceHandler

// Registry is the adapters by kind.
type Registry struct {
	byKind map[string]Adapter
	about  map[string]*adapterv1.DescribeResponse
}

// NewRegistry registers adapters under the kind each describes.
func NewRegistry(ctx context.Context, adapters ...Adapter) (*Registry, error) {
	r := &Registry{byKind: map[string]Adapter{}, about: map[string]*adapterv1.DescribeResponse{}}
	for _, a := range adapters {
		res, err := a.Describe(ctx, connect.NewRequest(&adapterv1.DescribeRequest{}))
		if err != nil {
			return nil, err
		}
		kind := res.Msg.Kind
		if kind == "" {
			return nil, fmt.Errorf("an adapter describes no kind")
		}
		if _, dup := r.byKind[kind]; dup {
			return nil, fmt.Errorf("two adapters for %q", kind)
		}
		r.byKind[kind], r.about[kind] = a, res.Msg
	}
	return r, nil
}

// Get returns the adapter of a kind.
func (r *Registry) Get(kind string) (Adapter, error) {
	a, ok := r.byKind[kind]
	if !ok {
		return nil, connect.NewError(connect.CodeInvalidArgument,
			fmt.Errorf("no adapter for %q (have %s)", kind, strings.Join(r.Kinds(), ", ")))
	}
	return a, nil
}

// Kinds lists the registered kinds.
func (r *Registry) Kinds() []string {
	out := make([]string, 0, len(r.byKind))
	for k := range r.byKind {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// HasCapability reports whether an adapter kind advertised a capability in Describe.
func (r *Registry) HasCapability(kind, capability string) bool {
	d := r.about[kind]
	if d == nil {
		return false
	}
	for _, c := range d.Capabilities {
		if c == capability {
			return true
		}
	}
	return false
}

// ModelEffort is the effort a model's name fixes by itself (an agy id such as `gemini-4-neon-low`), or "": the
// adapter has no DescribeModel, or the name fixes none.
func (r *Registry) ModelEffort(ctx context.Context, kind, model string) string {
	a, ok := r.byKind[kind]
	if !ok || model == "" {
		return ""
	}
	res, err := a.DescribeModel(ctx, connect.NewRequest(&adapterv1.DescribeModelRequest{Model: model}))
	if err != nil {
		return ""
	}
	return res.Msg.Effort
}

// CommandLine is argv as the command line a CLI runs a hook with: quoted for a POSIX shell, or on Windows, where the
// same line may run in Git Bash, PowerShell or `cmd /c`, in the one form those three read alike (windowsLine).
func CommandLine(argv ...string) string {
	if windowsHooks {
		return windowsLine(argv)
	}
	return ShellQuote(argv...)
}

// windowsLine writes argv for Git Bash, PowerShell and cmd alike: argv[0] (the mesh CLI, whose folder leads the agent's
// PATH) by its bare name, since PowerShell reads a quoted first word as a string, not a command; then each argument
// with forward slashes, which Windows reads as backslashes and none of the three shells treats specially, in double
// quotes when it holds anything but a plain word. CheckCommandArgs refuses what double quotes can't hold in all three.
func windowsLine(argv []string) string {
	out := make([]string, len(argv))
	for i, a := range argv {
		if i == 0 {
			a = strings.TrimSuffix(strings.TrimSuffix(filepath.Base(strings.ReplaceAll(a, `\`, "/")), ".exe"), ".EXE")
		}
		a = strings.ReplaceAll(a, `\`, "/")
		if a != "" && strings.IndexFunc(a, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./=:,+@", r))
		}) < 0 {
			out[i] = a
			continue
		}
		out[i] = `"` + a + `"`
	}
	return strings.Join(out, " ")
}

// CheckCommandArgs refuses, on Windows, a hook argument that no quoting reads alike in Git Bash, PowerShell and cmd:
// one holding a double quote, `%` (cmd expands it), `$` or a backtick (bash and PowerShell expand them in double
// quotes), `!` or a control character. Elsewhere every argument is fine (ShellQuote quotes anything).
func CheckCommandArgs(argv ...string) error {
	if !windowsHooks {
		return nil
	}
	for _, a := range argv {
		if i := strings.IndexFunc(a, func(r rune) bool { return r < ' ' || strings.ContainsRune("\"%$`!", r) }); i >= 0 {
			return fmt.Errorf("%q holds %q, which a hook command line on Windows can't carry: use a path without it", a, a[i])
		}
	}
	return nil
}

// ShellQuote quotes argv for a POSIX shell, the way hook commands are run.
func ShellQuote(argv ...string) string {
	out := make([]string, len(argv))
	for i, a := range argv {
		if a != "" && strings.IndexFunc(a, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./=:,+@%", r))
		}) < 0 {
			out[i] = a
			continue
		}
		out[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(out, " ")
}

// ReadInputBox answers a ReadInputBoxRequest from a CLI's input-box profile: what the adapters share.
func ReadInputBox(req *adapterv1.ReadInputBoxRequest, p inputbox.Profile) *adapterv1.ReadInputBoxResponse {
	r := inputbox.Read(req.Screen, p, req.Token)
	out := &adapterv1.ReadInputBoxResponse{Text: r.Text, TokenAbove: int32(r.TokenAbove), Ghost: r.Ghost}
	switch r.State {
	case inputbox.Empty:
		out.Box = adapterv1.InputBox_INPUT_BOX_EMPTY
	case inputbox.Typed:
		out.Box = adapterv1.InputBox_INPUT_BOX_TYPED
	case inputbox.NoBox:
		out.Box = adapterv1.InputBox_INPUT_BOX_NONE
	default:
		out.Box = adapterv1.InputBox_INPUT_BOX_UNCLEAR
	}
	return out
}

// SecretGlobs are SecretPaths spelled as a pattern, where a folder holds a secret beside files an agent may read:
// every agent's token (agents/<id>/token; the folder also holds OpenCode's config for that agent) and an added
// account's login or key (accounts/<cli>/<id>/; its agent reads and writes the rest of the dir). `*` stands for one
// path element. A CLI whose rules take a pattern adds them; the hook's shell check reads them (`hook.secretRead`).
func SecretGlobs(env map[string]string) []string {
	return SecretGlobsOf(env["AGENT_MESH_STATE"])
}

// AgyTokenFiles are the files agy keeps its login in, under `.gemini/antigravity-cli`: agy 1.6 writes a new login to
// the first, older agy (and a home it migrated) the second; either one is the login. AgyLoginFiles adds what else an
// added account keeps for itself.
var (
	AgyTokenFiles = []string{"antigravity-oauth-token-unified", "antigravity-oauth-token"}
	AgyLoginFiles = append(append([]string{}, AgyTokenFiles...), "antigravity-oauth-token-unified-session", "installation_id")
)

// SecretGlobsOf is SecretGlobs for a state dir (nil unless it is an absolute path).
func SecretGlobsOf(dir string) []string {
	out := []string{"/proc/*/environ"}
	if !filepath.IsAbs(dir) {
		return out
	}
	add := func(p statedir.Paths) {
		out = append(out, p.AgentToken("*"))
		// An account's dir is the CLI's config for that account, which its agent reads and writes (plans, saved
		// output, skills), beside the one file that is the account's secret: its key, or the login its CLI writes.
		out = append(out,
			filepath.Join(p.Accounts(), "*", "*", "key"),
			filepath.Join(p.Accounts(), "claude", "*", ".credentials.json"),
			filepath.Join(p.Accounts(), "agy", "*", "home", ".gemini", "antigravity-cli", "antigravity-oauth-token*"),
			filepath.Join(p.Accounts(), "copilot", "*", "config.json"),
			filepath.Join(p.Accounts(), "codex", "*", "auth.json"),
			filepath.Join(p.Accounts(), "cursor", "*", "auth.json"), // grok's login in an account's GROK_HOME
		)
	}
	add(statedir.Paths{Dir: dir})
	if real, err := filepath.EvalSymlinks(dir); err == nil && real != dir {
		add(statedir.Paths{Dir: real})
	}
	return out
}

// SecretPaths are the daemon's files and folders that hold or may lead to a secret, under its state dir (the launch's
// `AGENT_MESH_STATE`): the encryption key of the stored secrets, the scratch folders of programs run with a secret,
// the links to other hosts (their tokens) and the daemon's bearer tokens. Every CLI is told to keep its file tools
// off them (a layer that stops a careless read, not a determined agent: README.md, "Knowledge and secrets"). Nil with
// no state dir.
func SecretPaths(env map[string]string) []string {
	return SecretPathsOf(env["AGENT_MESH_STATE"])
}

// SecretPathsOf is SecretPaths for a state dir (nil unless it is an absolute path).
func SecretPathsOf(dir string) []string {
	if !filepath.IsAbs(dir) {
		return nil
	}
	p := statedir.Paths{Dir: dir}
	var out []string
	// The bearer tokens too: the host's device token (the user's own class), adopted sessions' identities and the
	// terminal host's token. Each agent's own token is under agents/, beside its CLI's files, and an added account's
	// login or key under accounts/: both are patterns, in SecretGlobsOf, because those folders hold files agents read.
	secrets := []string{p.SecretsKey(), p.SecretsRun(), p.Hosts(), p.RedeemKey(), p.RelayClientKey(), p.VAPIDKey(),
		p.BreakGlass(), p.DeviceToken(), filepath.Dir(p.Adopted(0)), filepath.Join(p.Term(), "term.token")}
	// The relay's folder (docs/relay.md: the relay secret, which reaches every host of the relay, and the Tailscale key
	// live in ~/.config/agent-mesh-relay/ beside meshd's --relay-token-file), outside the state dir.
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		secrets = append(secrets, filepath.Join(home, ".config", "agent-mesh-relay"))
	}
	for _, s := range secrets {
		out = append(out, s)
		// The real path too: a state dir reached through a link.
		if real, err := filepath.EvalSymlinks(filepath.Dir(s)); err == nil {
			if r := filepath.Join(real, filepath.Base(s)); r != s {
				out = append(out, r)
			}
		}
	}
	return out
}
