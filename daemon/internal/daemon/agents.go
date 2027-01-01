package daemon

import (
	"context"
	"errors"
	"fmt"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	termv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/term/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/term/v1/termv1connect"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/copilot"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/client"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/hook"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/reducer"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"github.com/Luisotee/agent-mesh/daemon/internal/termclient"
	"github.com/Luisotee/agent-mesh/daemon/internal/update"
)

// AgentConfig is how the daemon runs agents.
type AgentConfig struct {
	// TermLaunch starts the terminal host when none answers; empty runs without terminals (no agents).
	TermLaunch termclient.Launch
	// TermBinary is mesh-term, for the detached launch; TermArgs are passed on to it.
	TermBinary string
	TermArgs   []string
	// TermUnit is the systemd user unit, for the systemd launch.
	TermUnit string
	// Mesh is the absolute path of the CLI whose `hook` command the agents' hooks run.
	Mesh string
	// Share is the absolute path of the daemon's share folder (protocol/ and skills/, installed by
	// `install.sh`): agents get it as $AGENT_MESH_SHARE, their first doorbell names its protocol, and a
	// Claude agent loads its skills. Empty: none of that.
	Share string
	// Binaries maps an adapter kind to its CLI's path ("claude" → /usr/bin/claude); tests point it at fakes.
	Binaries map[string]string
	// LookPath resolves a CLI binary name when Binaries has no entry for its kind; nil defaults to searching
	// the agent's PATH then exec.LookPath. Tests set it so absent Binaries entries never pick up host CLIs.
	LookPath func(name string) (string, bool)
	// Adapters are the CLI adapters; nil means the built-ins.
	Adapters []adapter.Adapter
	// Worktrees is where agents' worktrees go; empty means <state>/worktrees.
	Worktrees string
	// SkipPermissions starts agents with their CLI's permission prompts off whatever the `skip_permissions` setting says
	// (meshd's --skip-permissions); with it false the setting decides.
	SkipPermissions bool
	// UnknownAfter shows a working agent nothing was heard from for this long as unknown (default 10 min).
	UnknownAfter time.Duration
	// Env is added to (and overrides) the environment every agent gets.
	Env map[string]string
	// DeliveryDelay is the pause between a doorbell's text and its Enter (default 150 ms): a TUI reads input
	// that arrives in one burst as a paste.
	DeliveryDelay time.Duration
	// TypingQuiet is how long after a client with input rights last typed a doorbell still waits (default 15 s).
	// A client that is attached but quiet doesn't hold messages back.
	TypingQuiet time.Duration
	// SpoolEvery is how often the hook spool is drained (default 2 s).
	SpoolEvery time.Duration
	// ReadySettle is how long the terminal of an adapter without a startup hook must be quiet, once it has drawn,
	// before the agent is marked idle (default 1 s); one still drawing after settleCap of them is marked anyway.
	ReadySettle time.Duration
	// MeminfoPath and PressurePath are the memory guard's sources (defaults /proc/meminfo and
	// /proc/pressure/memory); tests point them at files.
	MeminfoPath, PressurePath string
	// Cores overrides the machine's core count in the auto sizing of `caps.working` (tests); 0 reads it.
	Cores int
	// CapacityEvery is how often the agents' memory and CPU are measured (default 30 s).
	CapacityEvery time.Duration
	// RetireEvery is how often agents idle past `idle_retire` after their report are looked for (default 10 s).
	RetireEvery time.Duration
	// AccountEvery is how often the accountability pass runs (default 5 s).
	AccountEvery time.Duration
	// SweepAgentPoll and SweepKillPoll override the process-sweep poll intervals (defaults 500 ms and 300 ms).
	SweepAgentPoll, SweepKillPoll time.Duration
	// Sys overrides OS process, affinity, signal, and systemd scope calls (for tests).
	Sys *SystemOps
	// NoTerminalWatch leaves out the watch on the terminal host's exits, so only adopt and the calls the daemon
	// makes reconcile terminals. For tests of those paths: the host's watch replays exited terminals, which
	// would pass them either way.
	NoTerminalWatch bool
	// SeedOpenCodeDeps makes the daemon build the OpenCode install template at start (opencodedeps.go); meshd sets it, a
	// test daemon never runs `npm`.
	SeedOpenCodeDeps bool
	// Usage overrides external quota/GitHub calls (for tests).
	Usage *UsageOps
	// TmpDirs are the temp dirs the leftover-folder sweep reads (tmpsweep.go); nil is $TMPDIR, /tmp and /var/tmp (and none
	// under `go test`, which never sweeps the host's own).
	TmpDirs []string
	// ReserveEvery is how often reserve alerts check open runs (default 15m).
	ReserveEvery time.Duration
	// CompactQuietWait, CompactStartWait and CompactTimeout override how long a live compaction waits for a user to
	// stop typing, for the CLI to begin compacting after `/compact` was typed, and for it to finish (defaults 60 s,
	// 60 s and 15 min).
	CompactQuietWait, CompactStartWait, CompactTimeout time.Duration
	// CompactSettle is how long a live compaction the CLI reported done waits for its transcript to show it before
	// the agent goes on (default 20 s).
	CompactSettle time.Duration
	// RestartGap, RestartRetry and RestartWindow time the resume of the agents a restart lost (restart.go): the pause between
	// two resumes, how often the refused ones are tried again, and for how long (defaults 5 s, 30 s and 10 min).
	RestartGap, RestartRetry, RestartWindow time.Duration
	// Reset overrides the root reset's timings (reset.go); zero values are the defaults.
	Reset ResetTimings
	// ContextEvery is how often agents with a compaction or a root reset still to carry out are looked at (default
	// 5 s).
	ContextEvery time.Duration
	// RunCLI runs a CLI command to its end with exactly the environment given (a headless compaction); nil runs it
	// for real. Tests set it so no real CLI runs.
	RunCLI func(ctx context.Context, argv []string, env map[string]string, cwd string) (string, error)
	// WrapTermAPI wraps the terminal host client before adopt and watchTerminals start (for tests).
	WrapTermAPI func(termv1connect.TermHostServiceClient) termv1connect.TermHostServiceClient
}

// The environment an agent inherits from the daemon; anything else (other secrets, the caller's own session) is
// left out, and `--agent-env KEY=VALUE` adds to it. MESH_* and Claude's session variables are never on this list.
// Besides the shell basics it carries what a CLI needs to reach its model: Claude's login and config
// (CLAUDE_CONFIG_DIR, CLAUDE_CODE_OAUTH_TOKEN, ANTHROPIC_*), the proxy variables, and the Bedrock and Vertex
// settings and credentials. A meshd started by a systemd user unit has none of these unless its unit sets them.
var inheritedEnv = []string{"HOME", "PATH", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "LC_CTYPE", "TZ",
	"TMPDIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR",
	"SSH_AUTH_SOCK",
	"CLAUDE_CONFIG_DIR", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "no_proxy", "all_proxy",
	"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "ANTHROPIC_VERTEX_PROJECT_ID", "CLOUD_ML_REGION",
	"GOOGLE_APPLICATION_CREDENTIALS", "GEMINI_API_KEY", "GOOGLE_API_KEY", "AWS_PROFILE", "AWS_REGION",
	"AWS_DEFAULT_REGION", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"}

func init() { inheritedEnv = append(inheritedEnv, platformEnv...) }

// Provider API keys passed only to OpenCode agents whose model isn't an `opencode/*` free/built-in model,
// so read-only free reviewers of an untrusted PR never receive third-party provider secrets.
var opencodeInheritedEnv = []string{"OPENAI_API_KEY", "OPENROUTER_API_KEY", "OPENCODE_API_KEY"}

// providerEnv are the entries of inheritedEnv that log in to, or point at, a model provider (Anthropic, Bedrock,
// Vertex, Gemini, AWS): withheld from a session whose model is served by OpenCode's own provider (withholdsProviderEnv).
var providerEnv = []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL",
	"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "ANTHROPIC_VERTEX_PROJECT_ID", "CLOUD_ML_REGION",
	"GOOGLE_APPLICATION_CREDENTIALS", "GEMINI_API_KEY", "GOOGLE_API_KEY", "AWS_PROFILE", "AWS_REGION",
	"AWS_DEFAULT_REGION", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"}

// withholdsProviderEnv says whether a session on this CLI and model gets none of providerEnv: an OpenCode one on an
// `opencode/*` model (OpenCode's own provider, the free models among them) or on an OpenCode Go model, a Claude one
// on a Go model (claudeGoEnv gives it the Go key), and one of any CLI on a local model (`local/*`: its engine takes
// no key, and the launch points the CLI at it). Their model never needs the user's Anthropic, Google or AWS
// credentials, and a free model's provider must not see them (a free reviewer of an untrusted PR can print its env).
func withholdsProviderEnv(kind, model string) bool {
	return kind == opencode.Kind && strings.HasPrefix(model, "opencode/") || goModel(kind, model) || isLocalModel(model)
}

// withholdProviderEnv deletes providerEnv from env when withholdsProviderEnv holds, except what the user passed on
// purpose with `--agent-env` (keep).
func withholdProviderEnv(env map[string]string, kind, model string, keep map[string]string) {
	if !withholdsProviderEnv(kind, model) {
		return
	}
	for _, k := range providerEnv {
		if _, ok := keep[k]; !ok {
			delete(env, k)
		}
	}
}

type ticket struct {
	agentID    string
	shellID    string // a project shell's terminal (agentID is empty)
	loginID    string // an account login terminal (agentID and shellID are empty)
	terminalID string
	actorID    string
	input      bool
	expires    time.Time
}

type runtime struct {
	cfg      AgentConfig
	adapters *adapter.Registry
	term     *termclient.Client
	hello    *termv1.HelloResponse
	sys      *SystemOps

	mu            sync.Mutex
	lastOutput    map[string]time.Time // terminal id → newest output mark
	firstOutput   map[string]time.Time // terminal id → first output time (for adapters without startup-hook)
	tickets       map[string]ticket
	delivering    map[string]*sync.Mutex           // agent id → its lock; one mutex per agent for the daemon's lifetime (never deleted: a holder may be waited on)
	worktrees     map[string]*sync.Mutex           // worktree path → its git lock (independent of agentLock so ResumeAgent never deadlocks with reopen)
	launching     map[string]bool                  // reopen id → its new process died while a newer reopen replaced it
	introduced    map[string]bool                  // terminal id → its first doorbell has named the protocol
	carried       map[string][]string              // agent id → the messages its doorbell said in full, until its turn ends (readCarried)
	rings         map[string]*ring                 // agent id → its doorbell in flight (delivery.go)
	noticed       map[string]map[string]noticeMark // agent id → message id → its busy notices (busynotice.go)
	held          map[string]*held                 // agent id → its doorbell kept back by a human's draft
	givenUp       map[string]givenUpInfo           // agent id → its doorbell given up on, for the overview (a copy: the ring itself is the agent lock's)
	relaunched    map[string]int                   // agent id → its never-came-up first doorbell was relaunched (1) and a second miss alerted (2) (giveUp)
	nativeOff     map[string]time.Time             // terminal id → a frame written to its inbox socket wasn't taken: type until then
	boxless       map[string]boxlessScreen         // terminal id → what its input box read last, for the dialog wait (dialog.go)
	deliverQueued map[string]bool                  // agent id → a delivery is queued for it (deliverSoon)
	stuckNoticed  map[string]time.Time             // agent id → the progress time its loop notice was sent for (stuckPass)
	toldQuiet     map[string]bool                  // agent id → the clients were told its turn is quiet (quietPass)
	promptHeld    map[string]string                // agent id → why its next queued prompt wasn't typed at the last try (prompts.go)
	promptTyped   map[string]time.Time             // agent id → when a queued prompt was typed and no activity has followed yet (prompts.go)
	lastEsc       map[string]time.Time             // agent id → when InterruptAgent last sent it Esc (prompts.go)
	guard         guard
	sampler       capSampler // what the agents measured (capacity.go)
	cpus          cpuTracker
	usage         usageState       // usage cache / rate_limits (usage.go)
	openCode      openCodeRuntime  // OpenCode polling and model cache (opencode.go)
	local         localRuntime     // the host's own model servers and which do not answer (localengines.go)
	memory        memoryRT         // what holds memory on this computer, for the local models (localmemory.go)
	llm           llmRuntime       // one-shot calls in flight (llm.go)
	localHold     localHoldRT      // GPU holds draining, the GPU reading (localhold.go)
	shared        *sharedRT        // turns on the things only one agent can use at a time (shared.go)
	copilot       copilotRuntime   // Copilot polling (copilot.go)
	claudeDirs    claudeDirRuntime // the "Adding a new directory" dialog (claudedir.go)
	ctxwork       contextRuntime   // headless compactions in flight (compact.go)
	boot          bootResumes      // the agents this boot lost that are to be resumed (restart.go; guarded by mu)
}

func newRuntime(cfg AgentConfig) (*runtime, error) {
	if cfg.UnknownAfter == 0 {
		cfg.UnknownAfter = 10 * time.Minute
	}
	if cfg.TypingQuiet == 0 {
		cfg.TypingQuiet = 15 * time.Second
	}
	if cfg.DeliveryDelay == 0 {
		cfg.DeliveryDelay = 150 * time.Millisecond
	}
	if cfg.SpoolEvery == 0 {
		cfg.SpoolEvery = 2 * time.Second
	}
	if cfg.ReadySettle == 0 {
		cfg.ReadySettle = 1 * time.Second
	}
	if cfg.Adapters == nil {
		cfg.Adapters = []adapter.Adapter{claude.New(), agy.New(), opencode.New(), copilot.New(), codex.New(), cursor.New()}
	}
	reg, err := adapter.NewRegistry(context.Background(), cfg.Adapters...)
	if err != nil {
		return nil, err
	}
	return &runtime{cfg: cfg, adapters: reg, sys: resolveSystemOps(cfg.Sys), lastOutput: map[string]time.Time{}, firstOutput: map[string]time.Time{},
		tickets: map[string]ticket{}, delivering: map[string]*sync.Mutex{}, launching: map[string]bool{}, introduced: map[string]bool{}, carried: map[string][]string{},
		rings: map[string]*ring{}, noticed: map[string]map[string]noticeMark{}, held: map[string]*held{}, givenUp: map[string]givenUpInfo{}, relaunched: map[string]int{}, nativeOff: map[string]time.Time{}, boxless: map[string]boxlessScreen{}, deliverQueued: map[string]bool{}, stuckNoticed: map[string]time.Time{}, promptHeld: map[string]string{}, promptTyped: map[string]time.Time{}, lastEsc: map[string]time.Time{}, shared: newSharedRT()}, nil
}

// view is an agent as shown: a working agent long silent reads as unknown.
func (d *Daemon) view(a *v1.Agent) *v1.Agent {
	d.rt.mu.Lock()
	out := d.rt.lastOutput[a.TerminalId]
	d.rt.mu.Unlock()
	shown := reducer.Display(reducer.Of(a), d.now(), out, d.rt.cfg.UnknownAfter)
	moved := movedBranch(a)
	downSince, down := d.mirrorHostDown(a)
	if down {
		shown = v1.AgentState_AGENT_STATE_UNKNOWN // the host it runs on can't be reached: its last state may be stale
	}
	// Only a retired one's: an exited agent's detail says how it ended.
	coming := a.State == v1.AgentState_AGENT_STATE_RETIRED && comingBack(a)
	if shown == a.State && moved == "" && !down && !coming {
		return a
	}
	a = proto.Clone(a).(*v1.Agent)
	a.State = shown
	if coming {
		a.StateDetail = comingBackDetail(a)
	}
	if down {
		a.StateDetail = "host unreachable since " + downSince.Local().Format("15:04")
	}
	if moved != "" {
		a.Branch = moved // the branch it is on now, not the one it was spawned on (branch.go)
	}
	return a
}

// tellQuiet tells the clients when a turn goes quiet, and when it is heard again: `view` derives unknown from the time,
// which no event marks, so a list would keep the last word it was told. Nothing is stored, and only a turn is told of: a
// prompt that waits stays one. It reads nothing of its own, and does nothing while no agent works; only the accountability
// pass calls it.
func (d *Daemon) tellQuiet(ctx context.Context, agents []*v1.Agent) {
	// What the clients were told before a restart is gone: the first pass tells every working agent as it is.
	first := d.rt.toldQuiet == nil
	if first {
		d.rt.toldQuiet = map[string]bool{}
	}
	for _, a := range agents {
		if a.State != v1.AgentState_AGENT_STATE_WORKING || a.RemoteId != "" {
			delete(d.rt.toldQuiet, a.Id) // its own change was told
			continue
		}
		quiet := d.view(a).State == v1.AgentState_AGENT_STATE_UNKNOWN
		if !first && quiet == d.rt.toldQuiet[a.Id] {
			continue
		}
		if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
			// Read again under the writer: a turn that ended meanwhile has told it, and must not be told over.
			cur, err := tx.GetAgent(a.Id)
			if err != nil || cur.State != v1.AgentState_AGENT_STATE_WORKING {
				return err
			}
			shown := d.view(cur)
			from := cur.State
			if shown.State == cur.State {
				from = v1.AgentState_AGENT_STATE_UNKNOWN
			}
			_, err = tx.AppendEvent(&v1.Event{RunId: cur.RunId, AgentId: cur.Id, Payload: &v1.Event_AgentStateChanged{
				AgentStateChanged: &v1.AgentStateChanged{From: from, To: shown.State, Detail: shown.StateDetail, NeedsInput: cur.NeedsInput}}})
			return err
		}); err != nil {
			d.log.Debug("quiet state event", "agent", a.Name, "err", err)
			continue
		}
		d.rt.toldQuiet[a.Id] = quiet
	}
}

// ── terminal host ──

func (d *Daemon) startTerminals(ctx context.Context) error {
	if d.rt.cfg.TermLaunch == "" {
		return nil
	}
	c, hello, err := termclient.Ensure(ctx, d.paths.Term(), termclient.Options{Launch: d.rt.cfg.TermLaunch,
		Binary: d.rt.cfg.TermBinary, Args: d.rt.cfg.TermArgs, Unit: d.rt.cfg.TermUnit})
	if err != nil {
		return fmt.Errorf("terminal host: %w", err)
	}
	if d.rt.cfg.WrapTermAPI != nil {
		c.API = d.rt.cfg.WrapTermAPI(c.API)
	}
	d.rt.term, d.rt.hello = c, hello
	d.capabilities = append(d.capabilities, "terminals")
	for _, k := range d.rt.adapters.Kinds() {
		d.capabilities = append(d.capabilities, "adapter:"+k)
	}
	d.log.Info("terminal host", "instance", hello.InstanceId, "pid", hello.Pid)
	return d.adopt(ctx)
}

// adopt reconciles the agents the database says are running with the terminals the host has: a running one
// is taken back, never killed; an exited one gets its exit recorded; a missing one is marked lost. Terminals
// no agent claims are left running and logged.
func (d *Daemon) adopt(ctx context.Context) error {
	res, err := d.rt.term.API.ListTerminals(ctx, connect.NewRequest(&termv1.ListTerminalsRequest{}))
	if err != nil {
		return err
	}
	byID := map[string]*termv1.Terminal{}
	for _, t := range res.Msg.Terminals {
		byID[t.Id] = t
	}
	claimed := map[string]bool{}
	if err := d.adoptReopens(ctx, res.Msg.Terminals, claimed); err != nil {
		return err
	}
	agents, err := d.store.Read(ctx).AgentsWithTerminals()
	if err != nil {
		return err
	}
	quiet := d.quietAtBoot(d.store.Read(ctx), d.lastAliveAt(ctx)) // before the loop records any exit (restart.go)
	var adoptSweeps []*v1.Agent
	for _, a := range agents {
		if claimed[a.TerminalId] {
			continue
		}
		claimed[a.TerminalId] = true
		t, ok := byID[a.TerminalId]
		if a.State == v1.AgentState_AGENT_STATE_RETIRED && ok && !t.Exited {
			// A crash between marking it retired and stopping its process: finish the stop, and sweep leftovers
			// off the startup path so a slow process exit doesn't hold up daemon boot.
			if err := d.stopRetiredProcess(ctx, a.Id); err != nil {
				return err
			}
			adoptSweeps = append(adoptSweeps, a)
			continue
		}
		if a.State == v1.AgentState_AGENT_STATE_EXITED || a.State == v1.AgentState_AGENT_STATE_RETIRED {
			// A crash between recording the exit and acknowledging it leaves the terminal (its ring and
			// emulator) in the host: acknowledge it now. The exit is already recorded, so this only acks.
			if ok && t.Exited {
				if err := d.recordExit(ctx, t.Id, a.Id, t.Labels["reopen"], t.ExitCode, t.Signal, ""); err != nil {
					return err
				}
			}
			continue
		}
		switch {
		case !ok:
			if want, rank := d.wantsBootResume(d.store.Read(ctx), a); want {
				d.noteBootResume(a, rank, quiet[a.Id]) // its exit alert waits for the resume (restart.go)
			}
			if err := d.recordExit(ctx, a.TerminalId, "", "", -1, 0, "lost"); err != nil {
				return err
			}
		case t.Exited:
			if err := d.recordExit(ctx, t.Id, t.Labels["agent"], t.Labels["reopen"], t.ExitCode, t.Signal, ""); err != nil {
				return err
			}
		default:
			err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
				_, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id,
					Payload: &v1.Event_AgentAdopted{AgentAdopted: &v1.AgentAdopted{TerminalId: t.Id}}})
				return err
			})
			if err != nil {
				return err
			}
			if t.StartedAt != nil {
				d.rt.guard.seed(a.Id, t.StartedAt.AsTime(), d.now())
			}
			if t.Pid > 0 {
				d.adoptCPUHolder(ctx, a, int(t.Pid), t.PidStartTicks)
			}
			d.log.Info("adopted terminal", "agent", a.Name, "terminal", t.Id, "pid", t.Pid)
		}
	}
	for _, t := range res.Msg.Terminals {
		if !claimed[t.Id] && t.Labels["kind"] == shellKind {
			// A project shell: the host holds it, nothing is stored. A live one is simply still there; a dead one is forgotten.
			claimed[t.Id] = true
			if t.Exited {
				if err := d.shellExited(ctx, t.Id); err != nil {
					return err
				}
			} else {
				d.log.Info("adopted shell", "terminal", t.Id, "pid", t.Pid, "repo", t.Labels["repo"])
			}
		}
		if !claimed[t.Id] && t.Labels["kind"] == accountLoginKind {
			// An account's login terminal: nothing is stored for it either, and its process was not the daemon's to keep.
			claimed[t.Id] = true
			if t.Exited {
				if err := d.loginExited(ctx, t.Id); err != nil {
					return err
				}
				if t.Labels[setupLabel] != "" {
					d.setupTerminalEnded(ctx, t.Labels)
				}
			} else {
				d.log.Info("adopted login terminal", "terminal", t.Id, "cli", t.Labels["cli"], "account", t.Labels["account"])
			}
		}
		if !claimed[t.Id] {
			d.log.Warn("terminal no agent claims; left running", "terminal", t.Id, "pid", t.Pid, "labels", t.Labels)
		}
	}
	d.sweepAsync(adoptSweeps)
	return nil
}

// agentOfExit is the agent a terminal's exit is about, as recordExit finds it (nil when none): read before the write, for
// what exitWords needs.
func (d *Daemon) agentOfExit(ctx context.Context, terminalID, agentID, reopenID string) *v1.Agent {
	r := d.store.Read(ctx)
	a, err := r.AgentByTerminal(terminalID)
	if errors.Is(err, store.ErrNotFound) && agentID != "" {
		a, err = r.GetAgent(agentID)
		if err == nil && a.TerminalId != "" && a.TerminalId != terminalID {
			return nil // another process's exit, as recordExit finds
		}
	}
	if err != nil {
		return nil
	}
	if p := a.PendingReopen; p != nil && p.Id != reopenID {
		return nil // a reopen's own stop of the old process: recordExit records nothing and tells no one
	}
	return a
}

// recordExit marks a terminal's agent exited (unless it already is), then lets the host forget the terminal.
// The agent is found by the terminal, or by the agent label the terminal was created with: a CLI that exits
// at once can do so before its spawn recorded the terminal. A terminal no agent claims is not acknowledged.
//
// While a reopen is pending, the exit of the agent's terminal is the reopen stopping it on purpose: not
// recorded, nor its token revoked; the reopen relaunches the conversation (reopenID, the terminal's reopen
// label, tells a reopen's own new terminal, whose exit is a real one).
func (d *Daemon) recordExit(ctx context.Context, terminalID, agentID, reopenID string, code, signal int32, reason string) error {
	if reason == "" {
		reason = "exited"
		if signal != 0 {
			reason = "killed"
		}
	}
	claimed, replaced, realExit, owner := false, false, false, ""
	var alert *v1.Message
	exiting := d.agentOfExit(ctx, terminalID, agentID, reopenID)
	d.lastRefusal(ctx, exiting)        // a person's that nothing has read yet is kept, while its terminal is known
	words := d.exitWords(ctx, exiting) // read before the write that records the exit
	printed := ""
	if exiting != nil && !stopped(exiting) && !exiting.HadTurn && code > 0 && signal == 0 && reason == "exited" {
		printed = d.screenPrinted(ctx, terminalID) // a CLI that failed at once says why on its screen
	}
	err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		a, err := tx.AgentByTerminal(terminalID)
		if errors.Is(err, store.ErrNotFound) && agentID != "" {
			a, err = tx.GetAgent(agentID)
			if err == nil && a.TerminalId != "" && a.TerminalId != terminalID {
				err = store.ErrNotFound
			}
		}
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		claimed, owner = true, a.Id
		if isAdopted(a) {
			// The terminal of the root an adopted session took the row over from: its process was stopped on
			// purpose, and the row is a session the daemon never ran. Only the terminal is forgotten.
			return nil
		}
		if a.State == v1.AgentState_AGENT_STATE_RETIRED {
			// Stopped on purpose: nothing to record, only the terminal to forget.
			if a.TerminalId == terminalID {
				a.TerminalId = ""
				return tx.PutAgent(a)
			}
			return nil
		}
		if p := a.PendingReopen; p != nil && p.Id != reopenID {
			replaced = true
			if a.TerminalId != terminalID {
				// A reopen's new process that died before its terminal was recorded, its reopen replaced:
				// finishReopen must not record it.
				d.rt.mu.Lock()
				if _, ok := d.rt.launching[reopenID]; ok && a.TerminalId == "" {
					d.rt.launching[reopenID] = true
				}
				d.rt.mu.Unlock()
				return nil
			}
			a.TerminalId = "" // its process is gone: the reopen needn't wait for it to be idle
			return tx.PutAgent(a)
		}
		if a.State == v1.AgentState_AGENT_STATE_EXITED {
			return nil
		}
		// A reopen's own terminal that died: the reopen happened, and its agent exited.
		realExit = true
		lastSaid := a.StateDetail // the exit event below overwrites it
		a.PendingReopen = nil
		a.TerminalId = terminalID
		tx.Actor = &v1.Actor{Class: ClassOf(a.Role), Id: a.Id, Name: a.Name, RunId: a.RunId}
		ev := &adapterv1.AgentEvent{Time: timestamppb.New(tx.Now()),
			Kind: &adapterv1.AgentEvent_ProcessExited{ProcessExited: &adapterv1.ProcessExited{ExitCode: code, Signal: signal}}}
		if err := d.applyEvents(tx, a, []*adapterv1.AgentEvent{ev}); err != nil {
			return err
		}
		if reason == "lost" {
			// A lost terminal is exit code -1 like a stop whose process was gone: the stored detail tells them apart.
			if err := setExitDetail(tx, a, "lost"); err != nil {
				return err
			}
		}
		if printed != "" {
			// What it printed is the reason the apps show: "Exited: code 1: No conversation found with session ID: …".
			if err := setExitDetail(tx, a, fmt.Sprintf("code %d: %s", code, printed)); err != nil {
				return err
			}
		}
		if _, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id, Payload: &v1.Event_AgentExited{
			AgentExited: &v1.AgentExited{ExitCode: code, Signal: signal, Reason: reason}}}); err != nil {
			return err
		}
		// Its parent hears of it when it still owed a report (a stop someone asked for is told too: it is the
		// parent's agent that ended).
		if alert, err = d.alertExitTx(tx, a, lastSaid, words, printed, code, signal, reason); err != nil {
			return err
		}
		return tx.RevokeTokens(a.Id)
	})
	if err != nil || !claimed {
		return err
	}
	d.ringMsg(alert)
	if realExit {
		d.rt.guard.release(owner) // it launched, or failed to, and holds no more of the host's memory
		d.removeAgentTemp(ctx, owner)
		d.closeAgentTabs(ctx, owner) // an exit frees the shared browser; its leftover tabs go with it
	}
	if replaced {
		// Its reopen goes on (a process that died mid-turn with one pending needn't wait for an IDLE).
		d.deliverSoon(owner)
	}
	if reason == "lost" {
		return nil
	}
	d.rt.mu.Lock()
	delete(d.rt.lastOutput, terminalID)
	delete(d.rt.introduced, terminalID)
	delete(d.rt.nativeOff, terminalID)
	delete(d.rt.firstOutput, terminalID)
	delete(d.rt.boxless, terminalID)
	delete(d.rt.held, owner) // a draft held for the old process says nothing of the next one's
	d.rt.mu.Unlock()
	d.clearOpenCodeTerminal(terminalID)
	d.clearCopilotTerminal(terminalID)
	d.clearClaudeDirTerminal(terminalID)
	_, err = d.rt.term.API.AckExit(ctx, connect.NewRequest(&termv1.AckExitRequest{Id: terminalID}))
	if connect.CodeOf(err) == connect.CodeNotFound {
		err = nil // the reopen acknowledged it first
	}
	return err
}

func (d *Daemon) runBackground(ctx context.Context) {
	d.goBG(func() { d.resumeAfterRestart(ctx) })  // the agents a machine restart lost (restart.go)
	d.goBG(func() { d.cliPathLoop(ctx) })         // CLIs installed since, into folders PATH lacks (clipath.go)
	d.goBG(func() { d.restartAliveLoop(ctx) })    // the last-alive stamp those resumes are measured from (restart.go)
	d.goBG(func() { d.reviewQueueLoop(ctx) })     // review rounds that wait for room (review_queue.go)
	d.goBG(func() { d.settleStarts(ctx) })        // project starts the last daemon died in (project_start.go)
	d.goBG(func() { d.scheduleLoop(ctx) })        // schedules: due cron slots and the host's events (schedules.go)
	d.goBG(func() { d.sizeLoop(ctx) })            // each pool's tokens per percent, from the readings kept (usage_pace.go)
	d.goBG(func() { d.sweepHeld(ctx) })           // tasks held for a done that came while the daemon was down, and the ones a busy host left
	d.goBG(func() { d.overlapLoop(ctx) })         // live workers of one run whose changes touch the same files
	d.goBG(func() { d.resumeRemoteMirrors(ctx) }) // the mirrors of guest runs led from here (remote.go)
	d.goBG(func() { d.outboxLoop(ctx) })          // messages kept for a paired host that did not answer (outbox.go)
	d.goBG(func() { d.speedLoop(ctx) })           // how long each model takes to finish a kind of job, for the urgent pace (speed.go)
	d.goBG(func() { d.ratingsShareLoop(ctx) })    // the weekly anonymous rating evidence for the maintainers (ratings_share.go)
	d.goBG(func() { d.guestReaperLoop(ctx) })     // guest runs nobody leads any more (guest_reaper.go)
	d.goBG(func() { d.browserTabsLoop(ctx) })     // retrying a failed shared-browser tab cleanup, which holds its lease meanwhile (browsertabs.go)
	d.goBG(func() { d.claudeCanaryPass(ctx) })    // whether this Claude Code version still runs the Go models (canary.go)
	d.goBG(func() { d.updateLoop(ctx) })          // GitHub releases and the quiet-hour self-update (update.go)
	if d.rt.cfg.SeedOpenCodeDeps {
		d.goBG(func() { d.seedOpenCodeTemplate(ctx) }) // the install every OpenCode launch is seeded with (opencodedeps.go)
	}
	d.sweepSecretsRun()                            // the scratch dirs of programs a stopped daemon left (broker.go)
	d.dropInterruptedCalls(ctx)                    // approved connector calls a stopped daemon was making: never sent twice (connector_requests.go)
	d.goBG(func() { d.connectorLoop(ctx) })        // what the home has connected, and held calls nobody answered (connector_requests.go)
	d.goBG(func() { d.watchKnowledge(ctx) })       // whether the home host lets this host use its knowledge store (knowledge_store.go)
	d.goBG(func() { d.leaseLoop(ctx) })            // renewing the knowledge leases of workers placed here, ending dead ones (leases.go)
	d.goBG(func() { d.goWatchLoop(ctx) })          // OpenCode Go's model catalog and the free models, daily and at start (gowatch.go)
	d.goBG(func() { d.courierCollectLoop(ctx) })   // collecting a submitted courier's answer by script, off its model (webapp_collect.go)
	d.goBG(func() { d.defaultsFeedLoop(ctx) })     // the maintainers' signed chains feed, at start and every defaults.check_every (defaults_feed.go)
	d.goBG(func() { d.localProbeLoop(ctx) })       // the servers of the host's local models (localengines.go)
	d.goBG(func() { d.sharedLoop(ctx) })           // turns on the things only one agent can use at a time (shared.go)
	d.goBG(func() { d.prefetchLocalWhisper(ctx) }) // pre-fetch pinned faster-whisper env when a cached model exists (transcribe_local.go)
	if d.rt.term != nil && !d.rt.cfg.NoTerminalWatch {
		d.goBG(func() { d.watchTerminals(ctx) })
	}
	d.goBG(func() {
		t := time.NewTicker(d.rt.cfg.SpoolEvery)
		defer t.Stop()
		var pruned, retired, readersArchived, limited, stuckChecked, accounted, reserved, contextTick, sampled, prChecked, prWatched, lastTitlePass time.Time
		pruned = d.housekeepingStart(ctx)
		accountEvery := d.rt.cfg.AccountEvery
		if accountEvery == 0 {
			accountEvery = accountEveryDefault
		}
		reserveEvery := d.rt.cfg.ReserveEvery
		if reserveEvery == 0 {
			reserveEvery = reserveAlertEvery
		}
		var retiring, archivingReaders, limiting, stalling, alertRunning, pollingOpenCode, pollingCopilot, settlingDirs, dismissing, sampling, watchingPRs, titlingPass, leading atomic.Bool
		sampled = d.now() // the first capacity pass is one interval after start, not at once
		prWatched = sampled
		retireEvery := d.rt.cfg.RetireEvery
		if retireEvery == 0 {
			retireEvery = retireQuiet
		}
		for {
			d.drainSpool(ctx)
			d.settleStartingAgents(ctx)
			if pollingOpenCode.CompareAndSwap(false, true) {
				// Off this loop: readScreen waits up to 3 s per agent, and the spool and the doorbells must not.
				d.goBG(func() {
					defer pollingOpenCode.Store(false)
					d.pollOpenCode(ctx)
				})
			}
			if pollingCopilot.CompareAndSwap(false, true) {
				d.goBG(func() {
					defer pollingCopilot.Store(false)
					d.pollCopilot(ctx)
				})
			}
			if settlingDirs.CompareAndSwap(false, true) {
				d.goBG(func() {
					defer settlingDirs.Store(false)
					d.settleClaudeDirs(ctx)
				})
			}
			if dismissing.CompareAndSwap(false, true) {
				d.goBG(func() {
					defer dismissing.Store(false)
					d.settleDismissedPrompts(ctx)
				})
			}
			d.retryDoorbells(ctx)
			if now := d.now(); now.Sub(contextTick) >= orDuration(d.rt.cfg.ContextEvery, contextEvery) {
				contextTick = now
				d.contextPass(ctx)
			}
			if now := d.now(); now.Sub(retired) >= retireEvery && retiring.CompareAndSwap(false, true) {
				retired = now
				// Off this loop: stopping a process waits for it, and the spool and the doorbells must not.
				d.goBG(func() {
					defer retiring.Store(false)
					d.retireIdle(ctx)
				})
			}
			if now := d.now(); now.Sub(readersArchived) >= retireEvery && archivingReaders.CompareAndSwap(false, true) {
				readersArchived = now
				// Its own goroutine: each archive takes seconds (git, a process stop), and the retire pass must not wait for a backlog.
				d.goBG(func() {
					defer archivingReaders.Store(false)
					d.archiveReadOnlyPass(ctx)
				})
			}
			if now := d.now(); now.Sub(accounted) >= accountEvery {
				accounted = now
				d.accountability(ctx)
				d.adoptedPass(ctx)
				d.backlogAgePass(ctx)
				d.promiseDuePass(ctx)
				if leading.CompareAndSwap(false, true) {
					// Off this loop: it may retire an old lead, and stopping a process waits for it.
					d.goBG(func() {
						defer leading.Store(false)
						d.leadPass(ctx)
					})
				}
			}
			if now := d.now(); now.Sub(limited) >= retireEvery && limiting.CompareAndSwap(false, true) {
				limited = now
				// Off this loop, as the retire pass is: a reopen takes the agent's lock and the store's writer.
				d.goBG(func() {
					defer limiting.Store(false)
					d.limitPass(ctx)
					d.retireLimitedPass(ctx) // after it: an agent it can move is moved first
					d.wakeLimitedPass(ctx)
				})
			}
			if now := d.now(); now.Sub(stuckChecked) >= stuckEvery && stalling.CompareAndSwap(false, true) {
				stuckChecked = now
				// Off this loop: it reads transcripts and runs git, and a move takes the agent's lock.
				d.goBG(func() {
					defer stalling.Store(false)
					d.stuckPass(ctx)
				})
			}
			if now := d.now(); now.Sub(reserved) >= reserveEvery && alertRunning.CompareAndSwap(false, true) {
				reserved = now
				d.goBG(func() {
					defer alertRunning.Store(false)
					d.reserveAlertPass(ctx)
					for _, account := range d.accountsOf(ctx, agy.Kind) {
						d.agyLoginAlertPass(ctx, account)
					}
					d.diskAlertPass(ctx)
					d.goBG(func() { d.claudeCanaryPass(ctx) })
				})
			}
			if now := d.now(); now.Sub(lastTitlePass) >= titlePassEvery && titlingPass.CompareAndSwap(false, true) {
				lastTitlePass = now
				// Off this loop: it runs a headless model turn per due run (titles.go).
				d.goBG(func() {
					defer titlingPass.Store(false)
					d.titlePass(ctx)
				})
			}
			if now := d.now(); now.Sub(sampled) >= orDuration(d.rt.cfg.CapacityEvery, capacityEvery) && sampling.CompareAndSwap(false, true) {
				sampled = now
				// Off this loop: it reads /proc for every agent's process tree.
				d.goBG(func() {
					defer sampling.Store(false)
					d.sampleCapacity(ctx)
				})
			}
			if now := d.now(); now.Sub(prChecked) >= prWatchCheckEvery {
				prChecked = now
				if every := d.prWatchEvery(ctx); every > 0 && now.Sub(prWatched) >= every && watchingPRs.CompareAndSwap(false, true) {
					prWatched = now
					// Off this loop: it runs `gh`, which waits for the network.
					d.goBG(func() {
						defer watchingPRs.Store(false)
						d.prFeedbackPass(ctx)
						d.eventWaitPass(ctx)
						d.promisePRPass(ctx)
					})
				}
			}
			if now := d.now(); now.Sub(pruned) > housekeepingEvery {
				pruned = now
				d.setHousekeepingDue(ctx, now.Add(housekeepingEvery))
				d.pruneMutations(ctx)
				d.goBG(func() {
					d.tmpSweepPass(ctx, "schedule")
					d.closeIdleRunsPass(ctx)
					d.pruneScheduledRunsPass(ctx)
					d.pruneEndedRunsPass(ctx)
					d.housekeepingPass(ctx) // the retired archive and the rest of the disk rules (housekeeping.go)
					d.diskBudgetPass(ctx)
				})
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	})
}

// Retention of the idempotency records: a hook's is short (it is retried within minutes, and there is one per
// hook), any other write's is long enough for a client to retry across a restart. So are the two whose answers are large
// and stand in for nothing else: an inbox (a late retry reads the messages again, by their id or `--all`) and a one-shot
// model call (a late retry asks the model once more; it sends and changes nothing).
const (
	shortMutationRetention = 24 * time.Hour
	mutationRetention      = 14 * 24 * time.Hour
)

func (d *Daemon) pruneMutations(ctx context.Context) {
	now := d.now()
	var pruned int64
	err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		if _, err := tx.PruneMutations(now.Add(-shortMutationRetention), now.Add(-mutationRetention),
			agentmeshv1connect.MeshServiceReadInboxProcedure, agentmeshv1connect.MeshServiceCompleteProcedure); err != nil {
			return err
		}
		if _, err := tx.PrunePrompts(now.Add(-mutationRetention)); err != nil {
			return err
		}
		n, err := tx.PrunePairings(now)
		pruned = n
		return err
	})
	if err != nil && ctx.Err() == nil {
		d.log.Warn("pruning the mutation records", "err", err)
	}
	if err == nil && pruned > 0 {
		d.relayTokensChanged()
	}
}

// watchTerminals follows exits and output marks, reconnecting until the daemon stops.
func (d *Daemon) watchTerminals(ctx context.Context) {
	backoff := 100 * time.Millisecond
	for ctx.Err() == nil {
		stream, err := d.rt.term.API.WatchTerminals(ctx, connect.NewRequest(&termv1.WatchTerminalsRequest{}))
		if err == nil {
			for stream.Receive() {
				backoff = 100 * time.Millisecond
				switch f := stream.Msg().Frame.(type) {
				case *termv1.WatchTerminalsResponse_Exited:
					if f.Exited.Labels["kind"] == shellKind {
						if err := d.shellExited(ctx, f.Exited.Id); err != nil && ctx.Err() == nil {
							d.log.Error("forgetting a shell", "terminal", f.Exited.Id, "err", err)
						}
						continue
					}
					if f.Exited.Labels["kind"] == accountLoginKind {
						if err := d.loginTerminalEnded(ctx, f.Exited.Id, f.Exited.Labels); err != nil && ctx.Err() == nil {
							d.log.Error("forgetting a login terminal", "terminal", f.Exited.Id, "err", err)
						}
						continue
					}
					if err := d.recordExit(ctx, f.Exited.Id, f.Exited.Labels["agent"], f.Exited.Labels["reopen"], f.Exited.ExitCode, f.Exited.Signal, ""); err != nil && ctx.Err() == nil {
						d.log.Error("recording an exit", "terminal", f.Exited.Id, "err", err)
					}
				case *termv1.WatchTerminalsResponse_Output:
					t := f.Output.Time.AsTime()
					d.rt.mu.Lock()
					d.rt.lastOutput[f.Output.Id] = t
					if _, seen := d.rt.firstOutput[f.Output.Id]; !seen {
						d.rt.firstOutput[f.Output.Id] = t
					}
					d.rt.mu.Unlock()
				}
			}
			stream.Close()
		}
		if ctx.Err() == nil {
			d.reconcileTerminals(ctx) // a replaced terminal host loses its agents at runtime too (restart.go)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 2*time.Second)
	}
}

// drainSpool applies the hooks that fired while the daemon was down, oldest first per agent.
func (d *Daemon) drainSpool(ctx context.Context) {
	agents, err := hook.Agents(d.paths)
	if err != nil {
		d.log.Warn("reading the hook spool", "err", err)
		return
	}
	for _, id := range agents {
		a, err := d.store.Read(ctx).GetAgent(id)
		if errors.Is(err, store.ErrNotFound) {
			os.RemoveAll(d.paths.Spool(id)) // an agent that never ran (its launch failed)
			continue
		}
		if err != nil {
			return
		}
		unlock, err := hook.LockSpool(d.paths, id)
		if err != nil {
			continue
		}
		actx := auth.WithActor(ctx, &v1.Actor{Class: ClassOf(a.Role), Id: a.Id, Name: a.Name, RunId: a.RunId})
		err = hook.DrainReporting(d.paths, id, func(req *v1.ReportHookRequest) error {
			_, err := d.reportHook(actx, req)
			return err
		}, func(req *v1.ReportHookRequest, cause error) {
			d.log.Warn("dropped a hook that failed every time", "agent", a.Name, "event", req.EventName, "err", cause)
			_ = d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
				_, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id, Payload: &v1.Event_HookDecodeFailed{
					HookDecodeFailed: &v1.HookDecodeFailed{Error: fmt.Sprintf("dropped a %s hook after %d failed attempts over %s: %v",
						req.EventName, hook.MaxAttempts, hook.MaxAge, cause)}}})
				return err
			})
		})
		if err == nil && a.State == v1.AgentState_AGENT_STATE_EXITED {
			// Nothing more comes from an exited agent: its spool dir goes once it is empty.
			if left, _ := filepath.Glob(filepath.Join(d.paths.Spool(id), "*.json")); len(left) == 0 {
				os.RemoveAll(d.paths.Spool(id))
			}
		}
		unlock()
		if err != nil && ctx.Err() == nil {
			d.log.Warn("draining the hook spool", "agent", a.Name, "err", err)
		}
	}
}

// ── hooks and the reducer ──

// applyEvents runs an agent's events through the reducer and stores the result, with an event when the
// state or the needs-input count changed, and one per payload that didn't decode.
func (d *Daemon) applyEvents(tx *store.Tx, a *v1.Agent, evs []*adapterv1.AgentEvent, served ...turnServed) error {
	before := reducer.Of(a)
	s := before
	answered := false
	for _, ev := range evs {
		if ev.GetProcessExited() != nil {
			if err := undeliverLost(tx, a.Id); err != nil {
				return err
			}
		}
		prevID := s.SessionID
		if tf := ev.GetTurnFailed(); tf != nil {
			// A local model's server that did not answer is its limit: the agent moves like one at a usage limit.
			if rl := d.localFailHold(a, tf.Error); rl != nil {
				ev = &adapterv1.AgentEvent{Time: ev.Time, Kind: &adapterv1.AgentEvent_RateLimited{RateLimited: rl}}
			}
		}
		if bad := ev.GetDecodeError(); bad != nil {
			if _, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id, Payload: &v1.Event_HookDecodeFailed{
				HookDecodeFailed: &v1.HookDecodeFailed{Error: bad.Error}}}); err != nil {
				return err
			}
		}
		if rl := ev.GetRateLimited(); rl != nil {
			if err := d.noteLimit(tx, a, rl, ev.Time.AsTime()); err != nil {
				return err
			}
			if err := noteRootLimit(tx, a, s.State, limitNamedReset(rl, ev.Time.AsTime())); err != nil {
				return err
			}
		}
		prevState := s.State
		s = reducer.Reduce(s, ev)
		// A free model that answered is off its cap: its hold is over early (an agent whose turn end was already
		// dropped as a failure never reaches here).
		if ev.GetTurnEnded() != nil && prevState == v1.AgentState_AGENT_STATE_WORKING && s.State == v1.AgentState_AGENT_STATE_IDLE {
			if err := d.clearFreeHold(tx, a, served...); err != nil {
				return err
			}
			if err := endRootLimit(tx, a); err != nil {
				return err
			}
			if err := d.readCarried(tx, a.Id, ev.Time.AsTime()); err != nil {
				return err
			}
			// A lead's reply to the user's own word is new for them; a turn agents' mail started is not.
			answered = answered || a.Role == v1.AgentRole_AGENT_ROLE_ROOT && a.UserTurnAt != nil
		}
		if prevID != "" && s.SessionID != prevID {
			a.HadTurn = false // a new conversation (a /clear, a reset) has had no turn yet
		}
		if s.State == v1.AgentState_AGENT_STATE_WORKING {
			a.HadTurn = true // a conversation exists from here on (Claude Code writes it with the first prompt)
		}
	}
	a.State, a.NeedsInput, a.StateDetail, a.SessionId, a.ExitCode = s.State, s.NeedsInput, s.Detail, s.SessionID, s.ExitCode
	a.StateBeforeCompact = s.BeforeCompact
	prevAtis := a.Atis
	noteHookEvents(a, evs, tx.Now())
	if !s.LastActivity.IsZero() {
		a.LastActivity = timestamppb.New(s.LastActivity)
	}
	if err := tx.PutAgent(a); err != nil {
		return err
	}
	// A turn's end is recorded once it is stored, behind this write; a session that started is read ahead of its first
	// turn.
	if (before.State == v1.AgentState_AGENT_STATE_WORKING || before.State == v1.AgentState_AGENT_STATE_NEEDS_INPUT) && turnOver(a.State) ||
		slices.ContainsFunc(evs, func(ev *adapterv1.AgentEvent) bool { return ev.GetSessionStarted() != nil }) {
		id, at := a.Id, tx.Now()
		tx.AfterCommit(func() { d.recordFilesLater(id, at) })
	}
	if a.Role == v1.AgentRole_AGENT_ROLE_ROOT && (before.State == v1.AgentState_AGENT_STATE_WORKING || before.State == v1.AgentState_AGENT_STATE_NEEDS_INPUT) && turnOver(a.State) {
		runID := a.RunId
		tx.AfterCommit(func() { d.titleSoon(runID) }) // a lead's turn is when its run's title is looked at (titles.go)
	}
	if turnMayStart(before.State) {
		for _, ev := range evs {
			if ev.GetTurnStarted() != nil {
				id, at := a.Id, tx.Now()
				if ev.Time != nil { // when the CLI began it, where its adapter says
					at = ev.Time.AsTime()
				}
				tx.AfterCommit(func() { d.markTurn(id, at) })
				break
			}
		}
	}
	if answered {
		if err := noteNews(tx, a.RunId, a.Id); err != nil {
			return err
		}
	}
	// The server-side experiment this session latched appeared or changed (watch-only): one committed event
	// in the same transaction, before the no-state-change return below, so the user is told once and the
	// apps patch the marker at once. The persisted value is the dedup state: a rollback discards both.
	if a.Atis != prevAtis {
		if _, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id, Payload: &v1.Event_AgentAtisChanged{
			AgentAtisChanged: &v1.AgentAtisChanged{From: prevAtis, To: a.Atis}}}); err != nil {
			return err
		}
	}
	if before.State == v1.AgentState_AGENT_STATE_LIMITED && s.State != v1.AgentState_AGENT_STATE_LIMITED {
		d.clearOpenCodeEvidence(a.Id)
	}
	// The detail alone (the tool now running) changes on every tool call: kept on the agent, not logged, but told to
	// the live subscribers as an ephemeral frame (what the apps' dock shows).
	if s.State == before.State && s.NeedsInput == before.NeedsInput {
		for _, ev := range evs {
			if ev.GetActivity() != nil {
				// Told once the write has committed: a rolled-back one changed nothing.
				frame := &v1.AgentActivity{RunId: a.RunId, AgentId: a.Id, Detail: s.Detail, Time: timestamppb.New(s.LastActivity)}
				tx.AfterCommit(func() { d.bus.PublishActivity(frame) })
				break
			}
		}
		return nil
	}
	_, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id, Payload: &v1.Event_AgentStateChanged{
		AgentStateChanged: &v1.AgentStateChanged{From: before.State, To: s.State, Detail: s.Detail, NeedsInput: s.NeedsInput}}})
	return err
}

// ReportHook takes a hook of the calling agent's CLI.
func (d *Daemon) ReportHook(ctx context.Context, req *connect.Request[v1.ReportHookRequest]) (*connect.Response[v1.ReportHookResponse], error) {
	out, err := d.reportHook(ctx, req.Msg)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

func (d *Daemon) reportHook(ctx context.Context, req *v1.ReportHookRequest) (*v1.ReportHookResponse, error) {
	actor := auth.ActorFrom(ctx)
	a, err := d.store.Read(ctx).GetAgent(actor.Id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound("no agent %s", actor.Id)
	}
	if err != nil {
		return nil, err
	}
	if req.Kind != a.Kind {
		return nil, invalid("a %s hook for a %s agent", req.Kind, a.Kind)
	}
	ad, err := d.rt.adapters.Get(a.Kind)
	if err != nil {
		return nil, err
	}
	// When the hook fired is the agent's word: one in the future is now (a limit's hold runs from it, noteLimit).
	fired := req.FiredAt
	if now := d.now(); fired == nil || fired.AsTime().After(now) {
		fired = timestamppb.New(now)
	}
	dec, err := ad.DecodeHook(ctx, connect.NewRequest(&adapterv1.DecodeHookRequest{AgentId: a.Id,
		SessionId: a.SessionId, EventName: req.EventName, Payload: req.Payload, FiredAt: fired}))
	if err != nil {
		return nil, err
	}
	out := &v1.ReportHookResponse{}
	// An agent that went on has no prompt waiting: ended first, so the hook that shows it (an OpenCode `permission-ended`,
	// an agy tool call that ran) is not held back as activity of an agent still waiting on one.
	d.permissionEnded(a.Id, a.Kind, req.EventName, req.Payload)
	typed := slices.ContainsFunc(dec.Msg.Events, func(ev *adapterv1.AgentEvent) bool {
		return ev.GetTurnStarted() != nil && !ev.GetTurnStarted().ByMesh
	}) && d.typedTurn(ctx, a)
	if a.State == v1.AgentState_AGENT_STATE_WORKING && slices.ContainsFunc(dec.Msg.Events, func(ev *adapterv1.AgentEvent) bool { return ev.GetTurnStarted() != nil }) {
		d.expectRefusal(a) // a prompt went into a running turn: it may have cut a call
	}
	if slices.ContainsFunc(dec.Msg.Events, func(ev *adapterv1.AgentEvent) bool {
		return ev.GetTurnStarted() != nil && !ev.GetTurnStarted().ByMesh
	}) {
		d.goBG(func() { d.personSeen(context.WithoutCancel(ctx), a, d.now()) }) // it may be a line they typed: only the terminal host says so
	}
	turnStarted := slices.ContainsFunc(dec.Msg.Events, func(ev *adapterv1.AgentEvent) bool { return ev.GetTurnStarted() != nil })
	// The files as the turn finds them, before the CLI goes on (it waits for this hook). OpenCode and Copilot report a
	// typed prompt after the turn is under way, so theirs is the end of the turn before.
	if turnStarted && a.Kind != opencode.Kind && a.Kind != copilot.Kind && turnMayStart(a.State) && d.now().Sub(fired.AsTime()) < 10*time.Second {
		d.recordTurnStart(ctx, a)
	}
	if a.Kind == claude.Kind && a.State == v1.AgentState_AGENT_STATE_WORKING && req.EventName == "Stop" && len(dec.Msg.Events) > 0 {
		if text := d.refusalAtStop(ctx, a, req.Payload, fired.AsTime()); text != "" {
			// The hook keeps the turn going, so nothing is recorded: the agent works on. A reply that got lost is sent again by the
			// hook's spool, finds the record told, and ends the turn as any Stop does.
			out.State, out.Context = a.State, hookText(text)
			return out, nil
		}
	}
	// No decoded events means a foreign session's hook, but for OpenCode's guard, whose events are the daemon's own.
	deny := ""
	if !req.Refused && (len(dec.Msg.Events) > 0 || a.Kind == opencode.Kind) {
		deny = d.sharedHook(ctx, a, req.EventName, req.Payload, fired.AsTime())
	}
	_, err = d.write(ctx, req.Meta, agentmeshv1connect.MeshServiceReportHookProcedure, out, func(tx *store.Tx) error {
		a, err := tx.GetAgent(actor.Id)
		if err != nil {
			return err
		}
		if a.State == v1.AgentState_AGENT_STATE_RETIRED {
			out.State = a.State // a hook of the process it stopped, spooled before: nothing to apply
			return nil
		}
		events := dec.Msg.Events
		if a.Kind != claude.Kind && a.State == v1.AgentState_AGENT_STATE_NEEDS_INPUT && d.perms.hasFor(a.Id) {
			// The agent waits on a prompt the daemon holds (agy's tool-call hooks and OpenCode's events say it works on):
			// only the end of the turn, a failure or a limit moves it off NEEDS_INPUT; the prompt's answer does the rest.
			kept := make([]*adapterv1.AgentEvent, 0, len(events))
			for _, ev := range events {
				if ev.GetActivity() != nil || ev.GetTurnStarted() != nil {
					continue
				}
				kept = append(kept, ev)
			}
			events = kept
		}
		if a.Kind == opencode.Kind && req.EventName == "permission-ended" && a.State != v1.AgentState_AGENT_STATE_NEEDS_INPUT && a.State != v1.AgentState_AGENT_STATE_WORKING {
			// A prompt answered at the terminal, reported after its turn already ended (an abort): the agent is not working.
			events = nil
		}
		if a.Kind == opencode.Kind && (a.State == v1.AgentState_AGENT_STATE_ERROR || a.State == v1.AgentState_AGENT_STATE_LIMITED) {
			// A hook's turn end that arrives after its own terminal event (an error, a limit) is the same turn: the
			// plugin suppresses it and this is the belt for an older one or a raced pair — a late idle never turns a
			// limited or failed agent idle (and hands it a doorbell its model cannot run).
			kept := make([]*adapterv1.AgentEvent, 0, len(events))
			for _, ev := range events {
				if ev.GetTurnEnded() != nil {
					continue
				}
				kept = append(kept, ev)
			}
			events = kept
		}
		if typed {
			if err := userWroteTx(tx, a); err != nil { // the user typed it in the terminal (userSpoke)
				return err
			}
		}
		if err := d.applyEvents(tx, a, events); err != nil {
			return err
		}
		out.State = a.State
		return nil
	})
	if err != nil {
		return nil, err
	}
	if out.Deny = deny; deny != "" {
		return out, nil
	}
	// What a session that was compacted or started again needs to know (reminder.go): the hook prints it.
	out.Context = hookText(d.reminderInHook(ctx, a, req, dec.Msg.Events, fired.AsTime()))
	if out.Context == "" && turnStarted && rewindNoteInHook(a.Kind) && d.now().Sub(fired.AsTime()) < 10*time.Second { // a spooled hook's reply is read by no one
		out.Context = d.takeRewindNote(ctx, a.Id)
	}
	if out.Context == "" && busyHookEvent(a.Kind, req.EventName) && len(dec.Msg.Events) > 0 && busyNoticeState(out.State) {
		// A busy agent learns within this tool call that an answer it waits on is waiting (busynotice.go): the hook
		// prints the line in its CLI's shape. It marks nothing delivered or read. No decoded events means the hook
		// was a foreign session's (agy/Grok decode those to nothing), whose model is not this agent's.
		// First what frees it: that nobody refused the call it may be waiting on (refusal.go).
		out.Context = hookText(strings.TrimSpace(d.takeSharedNote(a.Id) + "\n" + d.refusalFromHook(ctx, a, req.Payload, fired.AsTime()) + "\n" + d.busyNoticeFromHook(ctx, a, req.Payload, fired.AsTime())))
	}
	if a.Kind == opencode.Kind && req.EventName == sharedAfterEvent {
		out.Context = d.takeSharedNote(a.Id)
	}
	if out.State == v1.AgentState_AGENT_STATE_IDLE {
		if cur, err := d.store.Read(ctx).GetAgent(a.Id); err == nil {
			// A worker that made its next branch itself: read with git, so after the reply, not before it.
			d.goBG(func() {
				bg, cancel := d.stopCtx()
				defer cancel()
				d.followBranch(bg, cur)
			})
		}
	}
	// A doorbell in flight is checked against this very activity, not at the next tick.
	if takesDoorbell(out.State) || d.hasRing(actor.Id) {
		d.deliverSoon(actor.Id)
	}
	return out, nil
}

// ── spawning ──

var slugRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// slugInvalid refuses a slug slugRE did not match, naming its length when that is the fault (the regex caps
// length too, and a message about characters alone hid it).
func slugInvalid(slug string) error {
	if len(slug) > 40 {
		return invalid("slug %q: too long (at most 40 characters)", slug)
	}
	return invalid("slug %q: lowercase letters, digits and dashes", slug)
}

// slugFit is a slug candidate no longer than slugRE's 40 characters: stem cut (and a trailing dash left by the
// cut dropped) to leave room for suffix.
func slugFit(stem, suffix string) string {
	if cut := 40 - len(suffix); len(stem) > cut {
		stem = strings.TrimRight(stem[:cut], "-")
	}
	return stem + suffix
}

// mayStart is who may start which role: a device any, the root workers and read-only agents, a worker only
// read-only agents.
// roleEnvName is the agent's role as its environment names it (`AGENT_MESH_ROLE`), for a CLI plugin that must know
// whether its terminal is the user's (a root's is; a worker's is not).
func roleEnvName(r v1.AgentRole) string {
	switch r {
	case v1.AgentRole_AGENT_ROLE_ROOT:
		return "root"
	case v1.AgentRole_AGENT_ROLE_ASKER:
		return "asker"
	case v1.AgentRole_AGENT_ROLE_REVIEWER:
		return "reviewer"
	case v1.AgentRole_AGENT_ROLE_RESEARCHER:
		return "researcher"
	default:
		return "worker"
	}
}

// spawnAskerRole is the asker role a spawn runs as: "researcher" for a researcher (so a later fallback
// reads `roles.researcher.<kind>`), else the one named.
func spawnAskerRole(m *v1.SpawnAgentRequest, role v1.AgentRole) string {
	if role == v1.AgentRole_AGENT_ROLE_RESEARCHER {
		if m.AskerRole == courierRole {
			return courierRole // a web app's courier is a researcher that falls back on the cheap `judge_app` ranking
		}
		return "researcher"
	}
	if m.AskerRole != "" {
		return m.AskerRole
	}
	return ""
}

// mayStart is who may start which role: a device any, the root workers and read-only agents, a worker only
// read-only agents.
func mayStart(c v1.ActorClass, role v1.AgentRole) bool {
	switch c {
	case v1.ActorClass_ACTOR_CLASS_DEVICE:
		return true
	case v1.ActorClass_ACTOR_CLASS_ROOT:
		return role != v1.AgentRole_AGENT_ROLE_ROOT
	case v1.ActorClass_ACTOR_CLASS_WORKER:
		return adapter.ReadOnly(role)
	}
	return false
}

// worktreeAddLocks serialize `git worktree add` by repo: two at once in one repo read each other's half-written
// `.git/worktrees/<name>` ("failed to read …/commondir") and one fails, as a burst of spawns into one repo does.
var worktreeAddLocks sync.Map // repo top dir -> *sync.Mutex

// addWorktree runs `git worktree add <args>` in the repo, one at a time per repo.
func addWorktree(ctx context.Context, top string, args ...string) (string, error) {
	mu, _ := worktreeAddLocks.LoadOrStore(top, new(sync.Mutex))
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()
	return git(ctx, top, append([]string{"worktree", "add"}, args...)...)
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := proc.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...) //nolint:gosec // G702: git runs with the daemon own argv, never through a shell
	out, err := cmd.CombinedOutput()
	if errors.Is(err, exec.ErrNotFound) {
		return "", errNoGit
	}
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// defaultBase is where a worktree starts when the spawn names no base: the remote's default branch (`origin/main`,
// as the repo's own origin/HEAD says), not whatever branch the user's checkout happens to be on, so a worker
// never branches off a feature branch by accident. A repo with no origin/HEAD starts from its HEAD. It is the
// local copy of the remote branch, as `bin/mesh` takes it: fetch first when it should be newer.
func defaultBase(ctx context.Context, top string) string {
	if ref, err := git(ctx, top, "rev-parse", "--abbrev-ref", "origin/HEAD"); err == nil && ref != "" && ref != "origin/HEAD" {
		if _, err := git(ctx, top, "rev-parse", "--verify", "-q", ref+"^{commit}"); err == nil {
			return ref
		}
	}
	return "HEAD"
}

func (d *Daemon) worktrees() string {
	if d.rt.cfg.Worktrees != "" {
		return d.rt.cfg.Worktrees
	}
	return d.paths.Worktrees()
}

// agentEnv is the environment an agent starts with: an allowlist of the daemon's, a terminal, the agent's
// identity, and the configured extras.
func (d *Daemon) agentEnv(a *v1.Agent, token string) map[string]string {
	return d.agentEnvR(store.Reader{}, a, token)
}

// agentEnvR is agentEnv with a reader already held: a caller inside a transaction or snapshot must pass it so
// the env's own reads never open a second connection while the first is held.
func (d *Daemon) agentEnvR(r store.Reader, a *v1.Agent, token string) map[string]string {
	if r.Zero() {
		r = d.readOrZero(context.Background())
	}
	env := map[string]string{}
	for _, k := range inheritedEnv {
		if v, ok := os.LookupEnv(k); ok {
			env[k] = v
		}
	}
	// The user's own ssh agent is a way to use their keys without a word of mine: only an agent that may be told of
	// the user's secrets (a root or worker on a paid model; they reach a host with `mesh ssh`) keeps it, unless the
	// user turned `secrets.agent_ssh_sock` on. A free-model worker, an asker and a reviewer get none.
	if _, ok := env["SSH_AUTH_SOCK"]; ok && !d.sshSocketHolder(r, a) && !d.keepsSSHAgent(r) {
		delete(env, "SSH_AUTH_SOCK")
	}
	withholdProviderEnv(env, a.Kind, a.Model, nil) // before the `--agent-env` extras, which are added below
	if a.Kind == opencode.Kind && !strings.HasPrefix(a.Model, "opencode/") && !isLocalModel(a.Model) {
		for _, k := range opencodeInheritedEnv {
			if v, ok := os.LookupEnv(k); ok {
				env[k] = v
			}
		}
	}
	if a.Kind == copilot.Kind {
		for _, k := range copilotInheritedEnv {
			if v, ok := os.LookupEnv(k); ok {
				env[k] = v
			}
		}
	}
	if a.Kind == codex.Kind { // its state folder ($CODEX_HOME, else ~/.codex, which HOME gives) and its API-key login if the host uses one
		for _, k := range []string{"CODEX_HOME", "OPENAI_API_KEY"} {
			if v, ok := os.LookupEnv(k); ok {
				env[k] = v
			}
		}
	}
	d.applyAccountEnv(a, env) // before the `--agent-env` extras and cfg.Env below, which win last
	env["TERM"], env["COLORTERM"] = "xterm-256color", "truecolor"
	env[client.TokenEnv], env[client.StateEnv] = token, d.paths.Dir
	env["AGENT_MESH_AGENT"], env["AGENT_MESH_RUN"] = a.Id, a.RunId
	env["AGENT_MESH_ROLE"] = roleEnvName(a.Role)
	env[client.RunDirEnv] = d.paths.RunDir(a.RunId)
	if filepath.IsAbs(a.Repo) && a.Worktree != "" && filepath.Clean(a.Repo) != filepath.Clean(a.Worktree) {
		env[client.RepoEnv] = a.Repo // an agent in the checkout itself has no main checkout to keep clear of
	}
	if s := d.rt.cfg.Share; filepath.IsAbs(s) {
		env[client.ShareEnv] = s
	}
	if dirs := d.pluginDirs(a.Role == v1.AgentRole_AGENT_ROLE_ROOT); len(dirs) > 0 {
		env[client.PluginDirsEnv] = strings.Join(dirs, "\n")
	}
	// A temp dir of its own on the state's disk: /tmp is memory on some hosts, and a build or a CLI's scratch files
	// can fill it for every agent at once. `--agent-env` below still wins, so the user may point one elsewhere.
	if a.Id != "" && !isAdopted(a) {
		dir := d.paths.AgentTemp(a.Id)
		env["TMPDIR"], env["TEMP"], env["TMP"] = dir, dir, dir
		env["GOTMPDIR"], env["CLAUDE_CODE_TMPDIR"] = dir, dir
		env[shortTempEnv] = d.agentShortTemp(a.Id)
		if !r.Zero() && d.remoteCleaningOn(r) {
			env[remoteScratchEnv] = remoteScratchDir(a.Id)
		}
	}
	for k, v := range d.rt.cfg.Env {
		env[k] = v
	}
	// browse's file roots: the shared relay keeps those of whichever agent started it (the MCP server, or a
	// `browse` in a shell), so every agent gets them all: its own temp folder, every other agent's, and the
	// temp folders of the files to upload. A value the host set stays in front.
	roots := d.paths.AgentTemps()
	if v := env["OPENCODE_BROWSER_FILE_ROOTS"]; v != "" {
		roots = v + string(os.PathListSeparator) + roots
	}
	env["OPENCODE_BROWSER_FILE_ROOTS"] = roots
	// An OpenCode 2 agent on the mesh's own database: every reader of its sessions (chat, delivery, transcript, the
	// control channel) follows it, not only the launch. The `--agent-env` above, which may set it, wins.
	if _, ok := env[opencode.DBEnv]; !ok && d.openCodeDBIsMesh(a) {
		env[opencode.DBEnv] = d.paths.OpenCodeDB()
	}
	// The folder of the host's own `mesh` goes first on the agent's PATH, so a bare `mesh` is this daemon's CLI
	// whatever else is installed. A versioned install's binary lives in a release folder (`releases/<name>/bin` on
	// Linux, where os.Executable resolves /proc/self/exe), so the stable `current/bin` goes first instead, and stale
	// release folders inherited from the daemon's own PATH are dropped so PATHs stop growing on every install.
	if m := d.rt.cfg.Mesh; filepath.IsAbs(m) {
		meshDir := filepath.Dir(m)
		stable, lib, installed := update.StableBin(meshDir)
		if !installed {
			stable = meshDir
		}
		rest := env["PATH"]
		if rest == "" {
			rest = "/usr/local/bin:/usr/bin:/bin" // a daemon with no PATH: never leave the agent with only our folder
		}
		sep := string(os.PathListSeparator)
		releases := ""
		if installed {
			releases = filepath.Join(lib, "releases") + string(filepath.Separator)
		}
		pathDirs := []string{stable}
		for _, dir := range strings.Split(rest, sep) {
			if installed && dir != "" {
				clean := filepath.Clean(dir)
				if clean == stable || strings.HasPrefix(clean, releases) {
					continue
				}
			}
			pathDirs = append(pathDirs, dir)
		}
		env["PATH"] = strings.Join(pathDirs, sep)
	}
	return env
}

// ensureRunDir makes a run's folders; it is safe to call again.
func (d *Daemon) ensureRunDir(run string) error {
	for _, f := range RunFolders {
		if err := os.MkdirAll(filepath.Join(d.paths.RunDir(run), f), 0o700); err != nil {
			return err
		}
	}
	return nil
}

// plainSlug is the slug a plain agent is made with: the one asked for, else it with `-2`, `-3` … the first that no other
// plain agent of the repo that is still open (not retired) has in its name. Its name is what its tab shows.
func plainSlug(r store.Reader, repo, slug string) (string, error) {
	all, err := r.AllAgents()
	if err != nil {
		return "", err
	}
	taken := map[string]bool{}
	for _, a := range all {
		if a.Plain && a.Repo == repo && a.State != v1.AgentState_AGENT_STATE_RETIRED {
			taken[a.Name] = true
		}
	}
	for n := 1; ; n++ {
		cand := slug
		if n > 1 {
			cand = fmt.Sprintf("%s-%d", slug, n)
		}
		if !taken[filepath.Base(repo)+"-"+cand] {
			return cand, nil
		}
	}
}

// impliedPlan reports whether a worker spawn whose caller did not ask for a plan phase gets one anyway: its task
// is a change task (not `Direct task`, not read-only), which the worker card has it plan first, so it is picked
// and runs as a planner (job `plan`, the deny list) rather than planning on a model picked to build. A named
// model or effort covers the whole task (no plan phase), unless the task's words ask for a plan (asksForPlan); a successor's or the daemon's own spawn says its phase.
// Only an agent's spawn (a lead's) is implied planned: the caller checks that, since the user's own spawn from an
// app or the CLI runs the task as typed.
func impliedPlan(ctx context.Context, role v1.AgentRole, m *v1.SpawnAgentRequest) bool {
	task := strings.TrimSpace(m.Task)
	if role != v1.AgentRole_AGENT_ROLE_WORKER || m.Plan || task == "" {
		return false
	}
	if ctx.Value(successorCtxKey{}) != nil || ctx.Value(daemonPickCtxKey{}) != nil {
		return false
	}
	if isDirectTask(task) || opensDirectBelow(task) || isReadOnlyTask(task) {
		return false
	}
	return asksForPlan(task) || m.Model == "" && m.Effort == ""
}

// nothingYet is whether a spawn starts in a repo with no file in it, a new project's: there is nothing to look into
// before building, so no plan phase is implied, whatever the lead's model wrote. A `plan` it names still holds.
func (d *Daemon) nothingYet(ctx context.Context, m *v1.SpawnAgentRequest) bool {
	if m.Base != "" {
		return false
	}
	top, err := d.repoTop(ctx, m.Repo)
	if err != nil {
		return false // the spawn says what is wrong with it
	}
	files, err := gitRO(ctx, top, "ls-tree", "--name-only", "HEAD")
	return err == nil && files == ""
}

// spawnCLIJob is the job a spawn's CLI is chosen for when it names none: its plan phase's when it has one, UI work's
// for a `--ui` build (the CLI whose build_ui pick is best, as its model is then ranked), else its role's.
func spawnCLIJob(role v1.AgentRole, plan, ui bool) string {
	job := spawnJobOf(roleEnvName(role), plan)
	if job == "build" && ui {
		job = "build_ui"
	}
	return job
}

// SpawnAgent starts an agent in a new worktree of a repo, in a terminal of the host.
func (d *Daemon) SpawnAgent(ctx context.Context, req *connect.Request[v1.SpawnAgentRequest]) (*connect.Response[v1.SpawnAgentResponse], error) {
	// Only a call over the API can wait for room: the daemon's own callers need the agent or the refusal now.
	if req.Spec().Procedure == "" {
		return d.spawnAgent(ctx, req)
	}
	asked := proto.CloneOf(req.Msg) // as it was given: the spawn fills fields in as it goes
	res, err := d.spawnAgent(context.WithValue(ctx, overAPIKey{}, true), req)
	if err != nil {
		return d.spawnNoRoom(ctx, asked, err)
	}
	return res, nil
}

// spawnAgent is SpawnAgent past what may wait for room.
func (d *Daemon) spawnAgent(ctx context.Context, req *connect.Request[v1.SpawnAgentRequest]) (*connect.Response[v1.SpawnAgentResponse], error) {
	if ctx.Value(daemonPickCtxKey{}) == nil {
		d.retryNamed(req.Msg.Model)
	}
	res, err := d.spawnAgentOnce(ctx, req)
	var lw *localWakeErr
	if err == nil || !errors.As(err, &lw) || ctx.Err() != nil {
		return res, err
	}
	if req.Msg.Model != "" {
		// Still a localWakeErr: an ask whose model was the daemon's pick picks again on it.
		return nil, &localWakeErr{failedPrecondition("%s\n%s", lw.Error(), d.localElse(d.store.Read(ctx), req.Msg.Model))}
	}
	// The pick was the daemon's, and its local engine did not come up (a failed or stuck load): that engine is passed
	// over now, so the same pick made again takes the next model. A model the caller named is its own to fail on.
	res, rerr := d.spawnAgentOnce(ctx, req)
	if rerr != nil {
		return nil, rerr
	}
	res.Msg.Note = strings.TrimSpace(res.Msg.Note + " " + localPassedNote(lw, res.Msg.Agent))
	return res, nil
}

// spawnAgentOnce is one try of SpawnAgent.
func (d *Daemon) spawnAgentOnce(ctx context.Context, req *connect.Request[v1.SpawnAgentRequest]) (_ *connect.Response[v1.SpawnAgentResponse], spawnErr error) {
	actor := auth.ActorFrom(ctx)
	m := req.Msg
	m.Kind = settings.CanonicalKind(m.Kind) // "grok" is the cursor kind's CLI name, accepted as its alias
	role := m.Role
	if role == v1.AgentRole_AGENT_ROLE_UNSPECIFIED {
		role = v1.AgentRole_AGENT_ROLE_WORKER
	}
	leads := startsLead(ctx, role, m.RunId) // the daemon starts it for a lead: a run of its own, with no parent
	if !mayStart(actor.Class, role) && !leads {
		return nil, denied("%s may not start a %s", actor.Class, role)
	}
	work := spawnWork(ctx, role, m) // may make a drawings-only task a direct one, so before its plan phase is settled
	implied := IsAgent(actor.Class) && impliedPlan(ctx, role, m) && (asksForPlan(m.Task) || !d.nothingYet(ctx, m))
	if implied {
		m.Plan = true
	}
	// An agent naming the CLI or model routing would pick says why (a device, the user's own naming, needs
	// none), checked here before a paired-host spawn is delegated, so the rule is the same on both hosts.
	if err := handPickWhy(ctx, actor, "spawn --kind/--model", m.Why, m.Kind != "" || m.Model != ""); err != nil {
		return nil, err
	}
	if err := checkReviewBy(m.Reviews); err != nil {
		return nil, err
	}
	if err := checkReviewRisk(m.Reviews, m.Risk); err != nil {
		return nil, err
	}
	// `--security` at spawn is a root's or the user's extra force on top of the diff class (the
	// daemon classes each PR head from its diff first): stored on the worker only when
	// securityForcedBy(actor). A worker's own marking is ignored with a notice (below), never
	// stored, and never refused. (Any root/user may also force a pass of a PR already open with
	// `mesh ask --review <PR> --security`.)
	if role == v1.AgentRole_AGENT_ROLE_RESEARCHER {
		if m.Plan {
			return nil, invalid("a researcher is read-only: it has no plan phase")
		}
		if strings.TrimSpace(m.Reviews) != "" {
			return nil, invalid("a researcher reviews no PR: it researches the run's own repo")
		}
		if strings.TrimSpace(m.Base) != "" {
			return nil, invalid("a researcher researches the run's own repo at its own checkout: no base")
		}
	}
	// A root that starts a change worker says what it is for: the one line the user reads beside its name.
	if actor.Class == v1.ActorClass_ACTOR_CLASS_ROOT && role == v1.AgentRole_AGENT_ROLE_WORKER && strings.TrimSpace(m.About) == "" {
		return nil, invalid("say what the worker is for: --about \"<one line, up to %d characters>\"", maxAbout)
	}
	// A plain agent is the user's own conversation: a root that gets no task, so the mesh's procedure never reaches it.
	if m.Plain && (role != v1.AgentRole_AGENT_ROLE_ROOT || strings.TrimSpace(m.Task) != "" || m.Plan) {
		return nil, invalid("a plain agent is a root with no task and no plan: type to it in its chat instead")
	}
	if strings.TrimSpace(m.Host) != "" {
		if m.Plain {
			return nil, invalid("a plain agent runs on this host: it is the user's own conversation here")
		}
		// A worker's read-only asker or reviewer runs here; letting the worker start it on a paired host would let
		// the worker approve it there into a writer, past its own read-only role.
		if actor.Class == v1.ActorClass_ACTOR_CLASS_WORKER {
			return nil, denied("only a device or a root spawns agents on a paired host")
		}
		runID := m.RunId
		if IsAgent(actor.Class) {
			if runID == "" {
				runID = actor.RunId
			} else if runID != actor.RunId {
				return nil, denied("an agent starts agents only in its own run")
			}
		}
		return d.spawnRemote(ctx, req, actor, runID)
	}
	if d.rt.term == nil {
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("this daemon runs without a terminal host"))
	}
	if m.Plain && actor.Class == v1.ActorClass_ACTOR_CLASS_DEVICE && d.isSetupFolder(m.Repo) {
		// A chat the user opens in the setup project is the setup agent: a plain one would look like it but have neither
		// its rights (pairing) nor its instructions (SETUP.md). The one setup agent is returned, resumed if it is gone.
		res, err := d.StartSetup(ctx, connect.NewRequest(&v1.StartSetupRequest{Kind: m.Kind, Tier: m.Tier}))
		if err != nil {
			return nil, err
		}
		// The run the caller made for this chat stays empty: it is stopped, so a client need not (the desktop does too).
		if m.RunId != "" && m.RunId != res.Msg.Run.GetId() {
			if agents, err := d.store.Read(ctx).ListAgents(m.RunId); err == nil && len(agents) == 0 {
				_, _ = d.StopRun(ctx, connect.NewRequest(&v1.StopRunRequest{RunId: m.RunId}))
			}
		}
		return connect.NewResponse(&v1.SpawnAgentResponse{Agent: res.Msg.Agent}), nil
	}
	mcpNames, noMCP, err := parseMCPArg(m.Mcp)
	if err != nil {
		return nil, err
	}
	// A profile sets the kind and the tier class; `model` and `effort` still override it, as with a tier.
	kind := m.Kind
	profileTier, profileName := "", ""
	var profRow profileRow
	hasProfile := strings.TrimSpace(m.Profile) != ""
	if hasProfile {
		if m.Tier != "" {
			return nil, invalid("give a tier or a profile, not both: the profile sets its tier")
		}
		row, err := d.pickProfile(d.store.Read(ctx), m.Kind, m.Profile)
		if err != nil {
			return nil, err
		}
		profRow = row
		kind, profileTier, profileName = row.Kind, row.Tier, profileRef(row)
		if !noMCP {
			mcpNames = dedupe(append(append([]string{}, row.MCP...), mcpNames...))
		}
	}
	// The connected services among the names need no CLI of their own (connectors.go). One that only Claude's own
	// connector serves here decides the CLI when the spawn names none.
	services, mcpNames, err := d.takeServices(ctx, d.store.Read(ctx), role, d.projectArg(ctx, m.Group, m.Repo), nil, mcpNames)
	if err != nil {
		return nil, err
	}
	if len(services) > 0 && !d.trainingAcceptAll(d.store.Read(ctx)) {
		ctx = context.WithValue(ctx, paidOnlyCtxKey{}, true) // what it reads is the user's alone, as the knowledge store is
	}
	askedKind, claudeNote := m.Kind, ""
	if kind == "" && !adapter.Fenced(role) {
		r := d.store.Read(ctx)
		repo := m.Repo
		if t, err := d.repoTop(ctx, m.Repo); err == nil {
			repo = t
		}
		if n := d.claudeOnly(r, repo, mcpNames); n != "" && d.cliUnavailableReason(claude.Kind) == "" && !slices.Contains(d.kindsOff(r), claude.Kind) {
			kind, askedKind = claude.Kind, claude.Kind
			claudeNote = "it runs on Claude, on its quota, because only Claude's own claude.ai connector has " + n + " here" + d.connectHint(r, role, n)
			defer func() {
				var ce *connect.Error
				if errors.As(spawnErr, &ce) { // a refusal about Claude makes no sense to a caller that named no CLI
					told := connect.NewError(ce.Code(), fmt.Errorf("%w (Claude was picked because only its own claude.ai connector has %s here%s)", ce.Unwrap(), n, d.connectHint(r, role, n)))
					for _, det := range ce.Details() {
						told.AddDetail(det)
					}
					spawnErr = told
				}
			}()
		}
	}
	// An unnamed non-plain root is picked from the lead chain (`leads.chain`): first usable entry wins,
	// and only an unnamed-kind walk stamps the agent's provenance (`lead_entry`), which is what a later
	// automatic failover keys on. A kind the caller named narrows the walk to that CLI but stamps
	// nothing. A failover successor (ctx marked by switchLead) never re-walks: its entry was picked.
	chainPicked := false
	var chainPick leadPick
	leadNote, leadStamp := "", ""
	if role == v1.AgentRole_AGENT_ROLE_ROOT && !m.Plain && !hasProfile && m.Tier == "" && m.Model == "" && ctx.Value(leadChosenCtxKey{}) == nil {
		runID := m.RunId
		if IsAgent(actor.Class) && runID == "" {
			runID = actor.RunId
		}
		chainPick = d.leadChoice(ctx, d.store.Read(ctx), runID, m.Repo, askedKind, m.Effort, nil, m.Account, "", "")
		if chainPick.OK {
			chainPicked = true
			kind = chainPick.Kind
			leadNote = chainPick.Note
			if m.Kind == "" {
				leadStamp = chainPick.Stamp
			}
		} else if chainPick.Peak.ok() && !d.spawnReplays(ctx, actor, m.Meta) {
			return nil, d.peakError(chainPick.Peak)
		} else if chainPick.Note != "" {
			leadNote = chainPick.Note + "; no leads.chain entry was usable, so today's default pick runs"
		}
	}
	if kind == "" {
		runID := m.RunId
		if IsAgent(actor.Class) && runID == "" {
			runID = actor.RunId
		}
		defJob := spawnCLIJob(role, m.Plan, work.isUI())
		if role == v1.AgentRole_AGENT_ROLE_ASKER {
			defJob = roleDefaultJob(askerRole(m.AskerRole))
		} else if role == v1.AgentRole_AGENT_ROLE_RESEARCHER {
			defJob = roleDefaultJob("researcher")
		}
		k2, derr := d.defaultKindForJobLean(d.store.Read(ctx), runID, m.Repo, m.Model, defJob, d.leanNow(ctx, d.store.Read(ctx), d.leanFor(d.store.Read(ctx), runID, m.Repo)), m.Tier, m.ExecTier)
		if derr != nil {
			return nil, derr
		}
		kind = k2
	}
	ad, err := d.rt.adapters.Get(kind)
	if err != nil {
		return nil, err
	}
	if reason := d.cliUnavailableReason(kind); reason != "" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New(reason))
	}
	if !slugRE.MatchString(m.Slug) {
		return nil, slugInvalid(m.Slug)
	}
	groupDirs, groupMembers, err := d.groupLaunch(d.store.Read(ctx), m, kind)
	if err != nil {
		return nil, err
	}
	runID := m.RunId
	if IsAgent(actor.Class) {
		if runID == "" {
			runID = actor.RunId
		} else if runID != actor.RunId {
			return nil, denied("an agent starts agents only in its own run")
		}
	}
	r := d.store.Read(ctx)
	run, err := r.GetRun(runID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound("no run %q", runID)
	}
	if err != nil {
		return nil, err
	}
	if run.Status != v1.RunStatus_RUN_STATUS_OPEN {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("run %s is closed", runID))
	}
	// A retried spawn returns the first one's agent without creating anything.
	if mid := m.Meta.GetMutationId(); mid != "" {
		if _, resp, err := r.Mutation(actor.Id, mid); err == nil {
			out := &v1.SpawnAgentResponse{}
			if err := proto.Unmarshal(resp, out); err != nil {
				return nil, err
			}
			return connect.NewResponse(out), nil
		}
	}
	// A researcher on the role's defaults: paid research-grade models (`roles.researcher.*`), resolved after the
	// mutation-replay check so a retry never fails on a later quota change. A named tier or model takes the tier
	// path below instead.
	rolePicked, researcherModel, researcherEffort, pickNote := false, "", "", ""
	if leadNote != "" {
		pickNote = leadNote
	}
	pickedAccount := ""
	if role == v1.AgentRole_AGENT_ROLE_RESEARCHER && !hasProfile && m.Tier == "" && m.Model == "" {
		repoForPick := strings.TrimSpace(m.Repo)
		if repoForPick == "" {
			if root, err := ownRoot(r, runID); err == nil && root != nil {
				repoForPick = root.Repo
			}
		}
		k, mo, e, note, acct, err := d.askerChoiceNote(ctx, r, "researcher", runID, repoForPick, askedKind, m.Effort, "a researcher in "+repoForPick, nil)
		pickNote = note
		if err != nil {
			var pw *patientWaitErr
			if errors.As(err, &pw) {
				d.patientRemind(runID, pw.rem) // a local slot waited for: kept for the run, its root told when free
			}
			return nil, err
		}
		pickedAccount = acct
		if k != kind {
			kind = k
			if ad, err = d.rt.adapters.Get(kind); err != nil {
				return nil, err
			}
			if m.Group != "" {
				if groupDirs, groupMembers, err = d.groupLaunch(d.store.Read(ctx), m, kind); err != nil {
					return nil, err
				}
			}
		}
		researcherModel, researcherEffort = mo, e
		rolePicked = true
	}
	warmModel, warmEffort := "", ""
	if role != v1.AgentRole_AGENT_ROLE_ROOT {
		warmModel, warmEffort = m.Model, m.Effort
		if rolePicked {
			warmModel, warmEffort = researcherModel, researcherEffort
		}
	}
	d.warmOpenCodeModels(ctx, kind)
	// A repo set against free models (freemodels.go) gets no free OpenCode model; an unresolvable repo is the
	// error repoTop gives below.
	var freeOff, freeRepo string
	if kind == opencode.Kind && strings.TrimSpace(m.Repo) != "" {
		if t, err := d.repoTop(ctx, m.Repo); err == nil {
			freeRepo, freeOff = t, d.freeModelsOff(r, t)
		}
	}
	if kind == opencode.Kind && freeOff == "" && ctx.Value(paidOnlyCtxKey{}) != nil {
		freeOff = privateHolderListed
		if len(services) > 0 {
			freeOff = servicesListed
		}
	}
	modeRepo := freeRepo
	if modeRepo == "" && strings.TrimSpace(m.Repo) != "" {
		if t, err := d.repoTop(ctx, m.Repo); err == nil {
			modeRepo = t
		}
	}
	// The account it is bound to: one of the CLI's added accounts, named and pinned there (never walked off at a
	// limit), else the one the pick lands on. Naming `default` (the user's own login) is no pin: the pick may still
	// move it past at a limit.
	account, accountPinned := "", false
	if s := strings.TrimSpace(m.Account); s != "" {
		if account, err = d.resolveAccount(r, kind, s); err != nil {
			return nil, err
		}
		accountPinned = account != ""
	}
	pin := ""
	if accountPinned {
		pin = account
	}
	warmedAccount := account
	// The reading the pick below sees is the account's it may land on (the named one, else the default until the pick
	// names one: a pick walks the accounts from the default on).
	if role != v1.AgentRole_AGENT_ROLE_ROOT {
		d.warmUsage(ctx, r, kind, account, agyResolveKey{model: warmModel, effort: warmEffort})
	}
	// What it runs on: a tier, or a model the user named; never a default (bin/mesh's need_tier). A root's model
	// is the user's own (design §9): it launches on the CLI's default unless a tier or model is named.
	var model, effort string
	tierForPick := m.Tier
	if hasProfile {
		tierForPick = profileTier
	}
	route := routeKey(tierForPick, profileName)
	// The job (`models.efforts`) this agent runs for its whole life: the effort is picked per model for it, and a
	// reviewer falls back to its review effort (the map sits between a named effort and that fallback).
	spawnJob := effortJobOf(roleEnvName(role), m.Plan, tierForPick, work.isUI(), m.Job)
	revFallback := spawnFallback(ctx)
	if role == v1.AgentRole_AGENT_ROLE_REVIEWER && revFallback == "" {
		revFallback, _ = d.reviewEffort(r, kind, route, false)
	}
	if freeOff != "" && role == v1.AgentRole_AGENT_ROLE_ROOT && route == "" && m.Model == "" && m.Effort == "" && !chainPicked {
		// Nothing named, so the CLI's default model, which may be a free one: a root here names a paid model.
		return nil, freeRootRefusal(freeRepo, freeOff)
	}
	if role != v1.AgentRole_AGENT_ROLE_ROOT || route != "" || m.Model != "" || m.Effort != "" || chainPicked {
		if chainPicked {
			model, effort = chainPick.Model, chainPick.Effort
			if !accountPinned {
				account = chainPick.Account
			}
		} else if role == v1.AgentRole_AGENT_ROLE_ROOT && route == "" && m.Model == "" {
			if freeOff != "" {
				return nil, freeRootRefusal(freeRepo, freeOff) // the CLI's default model may be a free one
			}
			// An effort alone: the CLI's default model at that effort.
			if !validEffort(m.Effort) {
				return nil, invalid("effort %q: one of %s", m.Effort, strings.Join(settings.Efforts, ", "))
			}
			effort = m.Effort
		} else if rolePicked {
			model, effort = researcherModel, researcherEffort
			if !accountPinned {
				account = pickedAccount
			}
		} else {
			var pickedAcct string
			spawnLean := d.leanNow(ctx, r, d.leanFor(r, runID, modeRepo))
			catKind := catKindOfJob(spawnJob, role == v1.AgentRole_AGENT_ROLE_REVIEWER)
			if role == v1.AgentRole_AGENT_ROLE_ASKER {
				catKind = roleCatalogKind(askerRole(m.AskerRole))
			} else if role == v1.AgentRole_AGENT_ROLE_RESEARCHER {
				catKind = roleCatalogKind("researcher")
			}
			if model, effort, pickedAcct, pickNote, err = d.pickInJobNoteFor(r, freeRepo, freeOff, kind, route, m.Model, m.Effort, revFallback, "the agent", role == v1.AgentRole_AGENT_ROLE_REVIEWER, spawnJob, pin, spawnLean, catKind); err != nil {
				var pw *patientWaitErr
				if errors.As(err, &pw) {
					// A patient spawn with nothing free or local to start on is held, not refused (held.go);
					// only an unheld refusal reminds the run to try again when the slot frees.
					if resp, herr := d.maybeHoldSpawn(ctx, actor, m, role, runID, modeRepo, pw.why, pw.rem.local); resp != nil || herr != nil {
						return resp, herr
					}
					if ctx.Value(spawnHoldCheckCtxKey{}) == nil {
						d.patientRemind(runID, pw.rem)
					}
				}
				return nil, err
			}
			if !accountPinned {
				account = pickedAcct
			}
			// The pick landed on a model that cannot start now but is waited for (a held free one, a busy local
			// slot): held, not launched onto it (held.go).
			if resp, herr := d.maybeHoldSpawnWaiting(ctx, actor, m, role, runID, modeRepo, kind, model, account); resp != nil || herr != nil {
				return resp, herr
			}
		}
	}
	// A reviewer the daemon picked (a slot, a security pass) never starts on a model that is held, spent or at its
	// reserve on the account it would run on: the caller falls to its next entry, as the pick would have.
	if role == v1.AgentRole_AGENT_ROLE_REVIEWER && spawnUsable(ctx) && model != "" {
		acct := account
		if acct == "" {
			acct = accountDefaultName
		}
		if _, why := d.usableAccount(r, runID, kind, model, effort, true, acct); why != "" {
			return nil, exhausted("a %s reviewer on %s cannot start now: %s", kind, model, why)
		}
	}
	// A default pick lands on a peak model only when nothing else can run: it waits for the window to end.
	if m.Model == "" {
		if pk := d.peakOf(r, kind, model); pk.ok() {
			return nil, d.peakError(pk)
		}
	}
	// A local model whose engine sleeps: start it now, so it loads while the spawn goes on (planLaunch waits for it).
	d.kickLocal(kind, model)
	// Last guard: no level a model would silently drop is ever sent (a named effort, a role pick, compaction).
	// The pick paths fit already and carry their note in pickNote; the guard covers the rest.
	effortNote := pickNote
	if model != "" && effort != "" {
		if fitted, note := d.fitEffort(ctx, r, kind, model, effort); note != "" {
			effort, effortNote = fitted, note
		}
	}
	if implied && asksForPlan(m.Task) {
		effortNote = withNote(effortNote, plannedNote(m.Tier))
	} else if implied {
		effortNote = withNote(effortNote, "planned: the task does not start `Direct task` and the worker plans it first, so it is picked as a planner (as `--plan`); the execution tier is picked at `mesh approve`")
	}
	// An OpenCode Go account's key is put on the `opencode-go/…` models and on a Zen free model (`planFree`): anything
	// else (a paid Zen model, a chain's fallback, the CLI's default) runs on the user's own OpenCode login, and the
	// spawn record says so instead of leaving it silent.
	if kind == opencode.Kind && account != "" && !goModel(kind, model) && !d.planFree(kind, model) {
		if acct, aerr := d.accountOf(r, kind, account); aerr == nil && acct.Method == accountKeyMethod && acct.Provider == planOpenCodeGo {
			ran := "the CLI's default model"
			if model != "" {
				ran = model
			}
			effortNote = withNote(effortNote, fmt.Sprintf("account %s's key covers opencode-go/… only: %s runs on the user's own OpenCode login", account, ran))
		}
	}
	execTier, execProfile := m.ExecTier, ""
	if m.ExecProfile != "" {
		if !m.Plan {
			return nil, invalid("exec_profile is for a task with a plan phase (plan)")
		}
		if m.ExecTier != "" {
			return nil, invalid("give one of exec_tier or exec_profile")
		}
		row, err := d.pickProfile(r, kind, m.ExecProfile)
		if err != nil {
			return nil, err
		}
		if _, _, err := d.takeServices(ctx, r, role, d.projectArg(ctx, m.Group, m.Repo), nil, row.MCP); err != nil { // given when the plan is approved
			return nil, err
		}
		execTier, execProfile = row.Tier, profileRef(row)
	} else if m.ExecTier != "" {
		if !m.Plan {
			return nil, invalid("exec_tier is for a task with a plan phase (plan)")
		}
		if _, _, err := d.tierChain(r, kind, m.ExecTier); err != nil {
			return nil, err
		}
	}
	// The reserve, cap and memory floor, early, before a worktree is made for nothing; the launch checks cap and
	// memory again where the agent is stored (reserving its memory then).
	if role != v1.AgentRole_AGENT_ROLE_ROOT {
		if account != warmedAccount {
			// An unpinned pick may land on an account the warm-up above did not read: the reserve check below only sees
			// what was read, so that account's meter (and the model's place on it) is read first.
			d.warmUsage(ctx, r, kind, account, agyResolveKey{model: model, effort: effort})
			r = d.store.Read(ctx) // a reading can lift or set a hold: the checks below read the store again
		}
		if err := d.reserveCheck(r, runID, kind, account, model, effort, "an agent in "+m.Repo, role == v1.AgentRole_AGENT_ROLE_REVIEWER); err != nil {
			return nil, err
		}
	}
	if ctx.Value(overAPIKey{}) != nil && !d.spawnReplays(ctx, actor, m.Meta) {
		if err := d.behindPerson(actor, m); err != nil {
			return nil, err
		}
	}
	if err := d.capGuard(r, "an agent", "", capShared(ctx)...); err != nil {
		return nil, err
	}
	if err := d.checkMemoryGuard(r, "an agent"); err != nil {
		return nil, err
	}
	if strings.TrimSpace(m.Repo) == "" {
		return nil, invalid("no repo given")
	}
	if m.Group != "" {
		// The group's scratch repo is made only now that the run, the caller, the cap and the memory have passed.
		if _, err := d.groupRepo(ctx, m.Group, groupMembers); err != nil {
			return nil, err
		}
	}
	top, err := d.repoTop(ctx, m.Repo)
	if err != nil {
		return nil, err
	}
	from := top // where the base is read: HEAD is the caller's worktree's, not the main checkout's
	if role != v1.AgentRole_AGENT_ROLE_RESEARCHER && within(top, d.worktrees()) {
		// A worker spawned from its lead's worktree (`--repo .`) belongs to the main checkout, not to that
		// worktree: otherwise its Repo, name, settings and review guard disagree with the main checkout.
		if main := repoOfWorktree(ctx, top); main != "" {
			from, top = top, main
		}
	}
	if role == v1.AgentRole_AGENT_ROLE_RESEARCHER {
		// A researcher runs on the run's own repo with the repo's rules and the user's browser: never a
		// peer's third-party checkout, and never another agent's daemon-managed worktree.
		if within(top, d.worktrees()) {
			return nil, invalid("a researcher researches the run's own repo: %s is a daemon-managed worktree", top)
		}
		peers, err := r.ListPeers("")
		if err != nil {
			return nil, err
		}
		// within is a textual prefix test while sameDir resolves symlinks: compare the resolved top too, so a
		// symlinked prefix cannot slip the containment checks.
		topResolved := top
		if resolved, err := filepath.EvalSymlinks(top); err == nil {
			topResolved = resolved
		}
		tops := []string{top, topResolved}
		if main := mainCheckout(top); main != "" && main != top {
			tops = append(tops, main)
		}
		for _, p := range peers {
			for _, t := range tops {
				if sameDir(t, p.Repo) || sameDir(t, p.Worktree) || within(t, p.Repo) {
					return nil, invalid("a researcher researches the run's own repo: %s is the clone or checkout of peer %s", top, p.Name)
				}
			}
		}
	}
	if err := d.checkMCP(ctx, r, kind, role, top, mcpNames); err != nil {
		return nil, err
	}
	mcpServers, mcpConnectors, mcpAll := d.splitMCP(r, top, mcpNames)
	leaseServers, err := d.leaseNames(r, mcpServers, everyServer(mcpAll, mcpConnectors))
	if err != nil {
		return nil, err
	}
	if err := d.checkMCPLease(r, leaseServers, "", auth.ActorFrom(ctx)); err != nil {
		return nil, err
	}
	launchArgs, err := d.effectiveLaunch(r, kind, top, m.Launch)
	if err != nil {
		return nil, err
	}
	launchArgs = append(launchArgs, groupDirs...)
	if m.AskerRole == courierRole && role == v1.AgentRole_AGENT_ROLE_RESEARCHER {
		launchArgs = withoutChrome(launchArgs) // a courier drives the paired `browse` profile (`--mcp browse`), never Claude's own browser
	} else {
		launchArgs = withResearchBrowser(kind, role, launchArgs)
	}
	var addedTools []string
	if hasProfile && len(profRow.Tools) > 0 {
		if err := d.checkProfileTools(ctx, r, kind, role, profRow.Tools); err != nil {
			return nil, err
		}
		addedTools = append([]string{}, profRow.Tools...)
	}
	slug := m.Slug
	if m.Plain {
		// Each plain agent is a run of its own, so the run's check for a name taken would let two of a CLI in one repo
		// share a name, and a tab: the second takes `-2`, the third `-3`. Plain spawns go one at a time from here to the
		// store write, so two at once do not both take the same slug (`New agent` clicked twice).
		d.plainSpawn.Lock()
		defer d.plainSpawn.Unlock()
		if slug, err = plainSlug(d.store.Read(ctx), top, m.Slug); err != nil {
			return nil, err
		}
	}
	name := filepath.Base(top) + "-" + slug
	if same, err := r.AgentsNamed(runID, name); err != nil {
		return nil, err
	} else if len(same) > 0 {
		return nil, connect.NewError(connect.CodeAlreadyExists, fmt.Errorf("run %s already has %s", runID, name))
	}
	base := m.Base
	if base == "" {
		base = defaultBase(ctx, top)
	}
	if strings.HasPrefix(base, "-") {
		return nil, invalid("base %q looks like an option", base)
	}
	if from != top && (m.Base != "" || base == "HEAD") {
		if base, err = gitRO(ctx, from, "rev-parse", "--verify", base+"^{commit}"); err != nil {
			return nil, connect.NewError(connect.CodeFailedPrecondition, err)
		}
		base = strings.TrimSpace(base)
	}
	seatFrom, _ := ctx.Value(seatFromCtxKey{}).(string)
	namedModel := m.Model != "" && ctx.Value(daemonPickCtxKey{}) == nil // the caller's own choice waits for no swap cooldown
	if d.isLocal(kind, model) {
		pace, _ := d.paceFor(r, runID, top)
		if err := d.localSlotError(r, runID, top, kind, model, seatFrom, name, pace == routing.PacePatient, namedModel, false); err != nil {
			return nil, err
		}
	}
	if ctx.Value(spawnCheckCtxKey{}) != nil {
		return connect.NewResponse(&v1.SpawnAgentResponse{}), nil // everything that refuses a spawn has passed
	}
	if err := d.ensureRunDir(runID); err != nil {
		return nil, err
	}
	branch := "mesh/" + runID + "/" + slug
	worktree := filepath.Join(d.worktrees(), runID, name)
	if err := os.MkdirAll(filepath.Dir(worktree), 0o700); err != nil {
		return nil, err
	}
	if _, err := addWorktree(ctx, top, "-b", branch, worktree, base); err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	}
	d.includeInto(ctx, top, worktree)
	// Where its branch started, so a branch that never moved can be told from one with work (StopRun).
	baseCommit, _ := git(ctx, worktree, "rev-parse", "HEAD")

	token := auth.NewToken()
	parent := ""
	if IsAgent(actor.Class) && !leads {
		parent = actor.Id
	}
	now := d.now()
	tier, profileField := spawnTier(ctx, m, profileTier, profileName)
	// A hand pick is recorded on the agent: this spawn's own naming, or the pin an ask/approve/switch entry
	// point checked and carries in the context. A daemon pick (a role, a chain, a slot) records neither.
	pinWhy, pinBy := "", ""
	if carry, ok := pinCarryOf(ctx); ok {
		pinWhy, pinBy = carry.why, carry.by
	} else if ctx.Value(daemonPickCtxKey{}) == nil && ctx.Value(leadChosenCtxKey{}) == nil && (m.Model != "" || m.Kind != "" && role != v1.AgentRole_AGENT_ROLE_ROOT) { // a lead's CLI alone names no model: the apps send it with the default one; a leads.chain successor's entry was routing's pick, not a hand pick
		pinWhy, pinBy = m.Why, actorName(actor)
	}
	agent := &v1.Agent{Id: ids.New("a", 10), RunId: runID, Name: name, Role: role, ParentId: parent, Kind: kind, Account: account, AccountPinned: accountPinned, PinWhy: pinWhy, PinBy: pinBy,
		Repo: top, Worktree: worktree, Branch: branch, BaseCommit: baseCommit, Model: model, Effort: effort, Tier: tier, Job: spawnJob,
		Profile: profileField, AskerRole: spawnAskerRole(m, role), AddedTools: addedTools, ToolsAdded: len(addedTools) > 0,
		State: v1.AgentState_AGENT_STATE_STARTING, LastActivity: timestamppb.New(now), CreatedAt: timestamppb.New(now),
		// A planner plans under the deny list until approved; a read-only role keeps it.
		DenyEdits: m.Plan || adapter.ReadOnly(role), Mcp: mcpServers, McpAll: mcpAll, McpConnectors: mcpConnectors, Connectors: services, LaunchArgs: launchArgs, ReviewBy: m.Reviews, ReviewRisk: strings.TrimSpace(m.Risk), Security: m.Security && securityForcedBy(actor),
		// A named model or effort covers the whole task: no plan phase, now or later.
		Pinned: role != v1.AgentRole_AGENT_ROLE_ROOT && !m.Plan && (m.Model != "" || m.Effort != ""), Plain: m.Plain, LeadEntry: leadStamp}
	agent.ScheduleId, _ = ctx.Value(scheduledCtxKey{}).(string)
	if m.Plan {
		agent.Phase, agent.ExecTier, agent.ExecProfile = v1.AgentPhase_AGENT_PHASE_PLANNING, execTier, execProfile
	}
	agent.About, agent.AboutSource = spawnAbout(m, role, run)
	agent.Title = capTitle(m.Title)
	agent.Items = max(m.Items, 0)
	workTold := ""
	if pinBy == "" {
		agent.LocalPassed = d.localPassedWhy(r, agent)
	}
	if role == v1.AgentRole_AGENT_ROLE_WORKER {
		if agent.Ui = work.ui; work.ui != nil {
			agent.UiBy = work.by
		}
		workTold = d.giveWork(ctx, r, agent, work)
	}
	// Held until its terminal is recorded: a reopen asked for meanwhile would see no terminal, take the agent
	// for stopped, and start a second process on its conversation.
	mu := d.agentLock(agent.Id)
	mu.Lock()
	defer mu.Unlock()
	cleanup := func() {
		d.forgetAgentTabs(context.Background(), agent.Id) // a launch abandoned before it held the browser records no tabs
		_, _ = git(context.Background(), top, "worktree", "remove", "--force", worktree)
		_, _ = git(context.Background(), top, "branch", "-D", branch)
		// The lean launch's MCP file (planLaunch writes it) may hold servers' secrets.
		os.RemoveAll(d.paths.Agent(agent.Id))
	}
	// The launch is planned before the agent is stored, so its conversation id is known before its first hook.
	plan, browserMissing, err := d.planLaunch(ctx, ad, agent, token, "")
	if err != nil {
		cleanup()
		return nil, err
	}
	agent.SessionId = plan.SessionId
	if spawnPlannedHook != nil {
		spawnPlannedHook()
	}
	out := &v1.SpawnAgentResponse{}
	replay := d.spawnReplays(ctx, actor, m.Meta)
	_, err = d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceSpawnAgentProcedure, out, func(tx *store.Tx) error {
		// The run was open when this began: StopRun may have closed it since (the writer serializes the two).
		if run, err := tx.GetRun(runID); err != nil {
			return err
		} else if run.Status != v1.RunStatus_RUN_STATUS_OPEN {
			return failedPrecondition("run %s is closed", runID)
		}
		// Re-checked under SQLite's single writer so two concurrent spawns cannot both take the one local slot.
		if d.isLocal(kind, model) {
			pace, _ := d.paceFor(tx.Reader, runID, top)
			if err := d.localSlotError(tx.Reader, runID, top, kind, model, seatFrom, name, pace == routing.PacePatient, namedModel, false); err != nil {
				return err
			}
		}
		if role != v1.AgentRole_AGENT_ROLE_ROOT {
			if err := d.joinsLed(tx.Reader, runID, agent); err != nil {
				return err
			}
		}
		if err := d.mayLaunch(tx.Reader, "agent "+name, agent.Id, capShared(ctx)...); err != nil {
			return err
		}
		if err := keepClaudeOwn(ctx, tx, agent.Id, agent.McpConnectors); err != nil {
			return err
		}
		leaseServers, err := d.leaseNames(tx.Reader, agent.Mcp, everyServer(agent.McpAll, agent.McpConnectors))
		if err != nil {
			return err
		}
		if err := d.checkMCPLease(tx.Reader, leaseServers, agent.Id, tx.Actor); err != nil {
			return err
		}
		if err := tx.PutAgent(agent); err != nil {
			return err
		}
		if err := tx.PutToken(auth.Hash(token), store.TokenRecord{Class: ClassOf(role), SubjectID: agent.Id,
			Name: name, RunID: runID}); err != nil {
			return err
		}
		if _, err := tx.AppendEvent(&v1.Event{RunId: runID, AgentId: agent.Id,
			Payload: &v1.Event_AgentSpawned{AgentSpawned: &v1.AgentSpawned{Agent: agent}}}); err != nil {
			return err
		}
		if effortNote != "" {
			if _, err := tx.AppendEvent(&v1.Event{RunId: runID, AgentId: agent.Id,
				Payload: &v1.Event_DecisionRecorded{DecisionRecorded: &v1.DecisionRecorded{
					Decision: &v1.RunDecision{By: tx.Actor, Text: effortNote}}}}); err != nil {
				return err
			}
		}
		if strings.TrimSpace(m.Task) != "" {
			task := m.Task
			if role != v1.AgentRole_AGENT_ROLE_ROOT { // a lead reports to nobody, and its task is the user's own words
				task = withOpenCodeBodyNote(kind, task)
			}
			if workTold != "" {
				task += "\n\n" + workTold
			}
			if role == v1.AgentRole_AGENT_ROLE_WORKER && IsAgent(actor.GetClass()) && ctx.Value(successorCtxKey{}) == nil {
				if left := d.refusalsLeft(tx.Reader, runID, top); left != "" {
					task += "\n\n" + left
				}
			}
			from := tx.Actor
			if ctx.Value(meshTaskCtxKey{}) != nil {
				from = meshActor
			}
			msg := &v1.Message{Id: ids.New("m", 10), RunId: runID, From: from, ToId: agent.Id, ToName: name,
				Type: v1.MessageType_MESSAGE_TYPE_TASK, Body: task, CreatedAt: timestamppb.New(tx.Now())}
			if err := tx.PutMessage(msg); err != nil {
				return err
			}
			if _, err := tx.AppendEvent(&v1.Event{RunId: runID, AgentId: agent.Id,
				Payload: &v1.Event_MessageSent{MessageSent: &v1.MessageSent{Message: msg}}}); err != nil {
				return err
			}
		}
		// A server its repo loads that another agent holds stayed out of its MCP file (leanLaunch): tell it.
		if _, err := d.noteHeldUnnamed(tx, agent); err != nil {
			return err
		}
		out.Agent = agent
		out.Note = withNote(withNote(effortNote, claudeNote), work.spawnNote(agent))
		if m.Security && !securityForcedBy(actor) {
			note := "--security is ignored from a worker: the daemon classes each PR head from its diff, and only a root or the user can force a security review at spawn"
			if out.Note != "" {
				out.Note += "; " + note
			} else {
				out.Note = note
			}
		}
		return nil
	})
	if err != nil {
		d.rt.guard.release(agent.Id)
		cleanup()
		return nil, err
	}
	if spawnCommittedHook != nil {
		spawnCommittedHook(agent.Id)
	}
	if browserMissing {
		d.noteBrowserMissing(ctx, agent.Id)
	}
	if role == v1.AgentRole_AGENT_ROLE_WORKER {
		d.claimLease(runID, m.Slug, agent.Id) // a knowledge lease its guest run's bridge root held for it (leases.go)
	}
	launched, err := d.launch(ctx, agent, token, plan)
	if err != nil {
		d.log.Error("launch failed", "agent", name, "err", err)
		d.unclaimLease(agent.Id) // its lease, if any, goes with it (the owner's host revokes it at the home)
		d.failLaunch(ctx, actor, m.Meta.GetMutationId(), agent, err)
		d.rt.guard.release(agent.Id)
		cleanup()
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("launching %s: %w", name, err))
	}
	// Its first hooks may have come before its terminal was recorded: ring for its task now.
	d.deliverSoon(agent.Id)
	resp := &v1.SpawnAgentResponse{Agent: d.view(launched), Capacity: d.capacityLine(ctx), Note: out.Note}
	if role == v1.AgentRole_AGENT_ROLE_WORKER && actor.GetClass() == v1.ActorClass_ACTOR_CLASS_ROOT {
		resp.Note = withNote(resp.Note, d.upkeepLine(ctx, d.store.Read(ctx), top, upkeepAtSpawn))
	}
	resp.Mode, resp.ModeSource = d.modeFor(d.store.Read(ctx), runID, top)
	if m.Kind != "" || m.Model != "" || m.Tier != "" || m.Profile != "" || m.Effort != "" {
		job, question := "worker", ""
		switch role {
		case v1.AgentRole_AGENT_ROLE_ASKER:
			job, question = orDefault(m.AskerRole, "asker"), ""
		case v1.AgentRole_AGENT_ROLE_REVIEWER:
			job = "reviewer"
		case v1.AgentRole_AGENT_ROLE_RESEARCHER:
			job = "researcher"
		}
		if k, mo, e, why := d.defaultFor(ctx, d.store.Read(ctx), job, question, tier, "", runID, top); k != "" {
			resp.DefaultKind, resp.DefaultModel, resp.DefaultEffort, resp.DefaultReason = k, mo, e, why
		}
	}
	if m.Why != "" && !replay {
		d.recordModelWhy(ctx, actor, resp.Agent, m.Why)
	}
	return connect.NewResponse(resp), nil
}

// planModeFor reports whether the host starts a worker of this CLI in the CLI's own plan mode while it plans
// (`plan_mode.<kind>`): Claude's own plan mode (`plan_mode.claude`), the mesh's plan agent for OpenCode
// (`plan_mode.opencode`: the planner's own agent name, so a re-plan or a quota switch holds its model — the built-in
// `plan` agent keeps a session's last model, so it is not used), or agy's `--mode plan` (`plan_mode.agy`, whose
// `write_file` with `ArtifactMetadata.RequestFeedback: true` routes through `planFromExit`).
func (d *Daemon) planModeFor(r store.Reader, kind string) bool {
	if kind != "claude" && kind != "opencode" && kind != "agy" {
		return false
	}
	on, err := d.Setting(r, "plan_mode."+kind)
	b, _ := on.(bool)
	return err == nil && b
}

// inPlanMode is whether an agent launches in its CLI's own plan mode: a worker in its plan phase, under the deny list
// (which stays the enforcement), where the host has it on.
func (d *Daemon) inPlanMode(ctx context.Context, a *v1.Agent) bool {
	return a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING && a.DenyEdits && !a.Plain &&
		a.Role == v1.AgentRole_AGENT_ROLE_WORKER && d.planModeFor(d.store.Read(ctx), a.Kind)
}

// claudeCacheEnv gives a Claude reviewer or asker (not a peer: its conversation comes back) the short prompt cache of
// `claude.read_only_cache_ttl`. Workers, roots and peers keep Claude Code's own cache (1 h on a subscription). Where a
// conversation compacts is Claude Code's own (its `auto` window and idle compaction): the mesh sets nothing for it.
func (d *Daemon) claudeCacheEnv(r store.Reader, a *v1.Agent, env map[string]string) {
	if a.Kind != claude.Kind || a.Plain || a.Peer ||
		(a.Role != v1.AgentRole_AGENT_ROLE_REVIEWER && a.Role != v1.AgentRole_AGENT_ROLE_ASKER && a.Role != v1.AgentRole_AGENT_ROLE_RESEARCHER) {
		return
	}
	if v, err := d.Setting(r, "claude.read_only_cache_ttl"); err == nil {
		if ttl, _ := v.(string); ttl == "5m" || ttl == "1h" {
			env["CLAUDE_CODE_PROMPT_CACHE_TTL"] = ttl
		}
	}
}

// planLaunch asks the adapter for an agent's command line: a fresh conversation, or (resume set) a reopen of
// that one. The model, effort and deny list are the agent's.
func (d *Daemon) planLaunch(ctx context.Context, ad adapter.Adapter, a *v1.Agent, token, resume string) (*adapterv1.PlanLaunchResponse, bool, error) {
	mesh := d.rt.cfg.Mesh
	if mesh == "" {
		return nil, false, errors.New("no mesh configured for the hooks")
	}
	env := d.agentEnv(a, token)
	if a.Account != "" {
		// The launch refuses an account it cannot bind (a missing key or login), rather than run on the daemon's own.
		if err := d.accountEnv(ctx, a, env); err != nil {
			return nil, false, fmt.Errorf("binding %s to %s account %s: %w", a.Name, a.Kind, a.Account, err)
		}
	}
	d.claudeCacheEnv(d.store.Read(ctx), a, env)
	// A Go model's own window is declared from the model (claudeGoEnv): Claude Code cannot know it.
	if a.Kind == claude.Kind && goModel(a.Kind, a.Model) {
		if _, err := d.claudeGoEnv(ctx, d.store.Read(ctx), a.Model, env); err != nil {
			return nil, false, fmt.Errorf("preparing %s's OpenCode Go launch: %w", a.Name, err)
		}
	}
	v2 := a.Kind == opencode.Kind && d.opencodeLine(ctx, env) == opencode.LineV2
	// OpenCode 2's own database: a mesh session stays out of the user's, whose shared service resumes every suspended
	// session it finds at boot. An explicit `--agent-env OPENCODE_DB` wins and is never seeded or overwritten.
	if a.Kind == opencode.Kind && !isAdopted(a) && !d.explicitOpenCodeDBEnv() {
		if v2 {
			userDB := userOpenCodeDB(env)
			db, own := d.openCodeDBFor(a, resume, userDB)
			if own && d.prepareMeshOpenCodeDB(userDB) {
				env[opencode.DBEnv] = db
			} else if own && resume != "" && openCodeSessionIn(db, resume) {
				// The seed or the credentials could not be refreshed, but the conversation is in a database that is
				// there: resume it (the record `openCodeDBFor` wrote already points at it) rather than open another
				// database, which would start a fresh conversation and strand this one.
				env[opencode.DBEnv] = db
			} else {
				delete(env, opencode.DBEnv)
				if own { // nothing usable was made: this agent stays on the user's database, and its readers must agree
					d.writeOpenCodeDBRecord(a, openCodeDBRecord{DB: openCodeDBRecordUser, Session: resume})
				}
			}
		} else {
			delete(env, opencode.DBEnv) // a binary swapped back to 1.x reads no OPENCODE_DB
		}
	}
	if a.Kind == opencode.Kind && d.opencodeLeanOn(d.store.Read(ctx)) {
		// The agent's own OpenCode config directory: the user's global MCP servers and skills stay out of the launch
		// (measured at ~75.9k of an ~89.7k-token first call); the user's global AGENTS.md still reaches it.
		if dir, err := d.opencodeConfigDir(a, env, !v2); err != nil {
			return nil, false, fmt.Errorf("preparing %s's OpenCode config: %w", a.Name, err)
		} else {
			env["XDG_CONFIG_HOME"] = dir
		}
	}
	launchEnv(a, env)
	d.gitBashEnv(env)
	d.reaperEnv(ctx, a, env)
	d.memoryEnv(ctx, a, env)
	d.todoToolsEnv(ctx, a, env)
	lean, err := d.leanLaunch(ctx, a, env)
	if err != nil {
		return nil, false, fmt.Errorf("planning %s's lean session: %w", a.Name, err)
	}
	d.noteBrowserHold(ctx, a)   // the tabs open before an exclusive (shared-browser) server's first holder opens any
	d.markBrowseOwed(ctx, a)    // a browse pass is owed at its end; a browser that is down now is retried by the sweep
	d.writeDirsEnv(ctx, a, env) // a project's extra write folders, for an agent that may edit
	// The user's browser on every CLI except Copilot: Claude keeps its native `--chrome` on its own provider;
	// a gateway Claude launch has `--chrome` stripped here and takes `browse` through its MCP file (leanLaunch
	// above), as agy, OpenCode, Codex and Cursor take it as an injected MCP server. Read-only roles get no browser.
	extraArgs, addedMCP, browserMissing := d.browserLaunch(d.store.Read(ctx), a.Kind, a.Role, a.LaunchArgs, a.Mcp, env, a.Model)
	if err := adapter.CheckCommandArgs(mesh, d.paths.Dir, a.Id); err != nil {
		return nil, false, fmt.Errorf("%s's hooks: %w", a.Name, err)
	}
	if d.isLocal(a.Kind, a.Model) {
		// Its engine may be asleep (stopped when idle): start it and wait for its model to load (about a minute).
		if err := d.wakeLocal(ctx, a, a.Model); err != nil {
			return nil, false, fmt.Errorf("launching %s on %s: %w", a.Name, a.Model, &localWakeErr{err})
		}
		if err := d.localLaunchEnv(d.store.Read(ctx), a, a.Kind, a.Model, env, false); err != nil {
			return nil, false, fmt.Errorf("launching %s on %s: %w", a.Name, a.Model, err)
		}
	}
	plan, err := ad.PlanLaunch(ctx, connect.NewRequest(&adapterv1.PlanLaunchRequest{ExtraArgs: extraArgs, AddedMcpServers: addedMCP, AgentId: a.Id, AgentName: a.Name,
		RunId: a.RunId, Role: a.Role, Cwd: a.Worktree, Repo: a.Repo, Model: d.claudeGoModel(ctx, a, a.Model), Effort: a.Effort, Binary: d.rt.cfg.Binaries[a.Kind],
		HookArgv: []string{mesh, "hook", a.Kind, "--state", d.paths.Dir, "--agent", a.Id},
		Env:      env, SkipPermissions: d.skipPermissions(d.store.Read(ctx)),
		ResumeSessionId: resume, DenyEdits: a.DenyEdits, Lean: lean, PlanMode: d.inPlanMode(ctx, a)}))
	if err != nil {
		return nil, false, err
	}
	if a.Kind == opencode.Kind {
		d.markOpenCodeV2(a, v2) // OpenCode 2 installs no plugin package: its start is never held for one (opencodedeps.go)
	}
	// The host runs argv[0] on its own PATH (a systemd unit's is minimal): a bare name is resolved here, on the
	// agent's.
	if len(plan.Msg.Argv) > 0 && !strings.Contains(plan.Msg.Argv[0], "/") {
		if path, ok := lookPath(plan.Msg.Argv[0], plan.Msg.Env["PATH"]); ok {
			plan.Msg.Argv[0] = path
		}
	}
	// The agent is already stored on a reopen (a spawn stores it after planning, and notes it there): a missing
	// browse binary is told at once.
	if browserMissing {
		if _, gerr := d.store.Read(ctx).GetAgent(a.Id); gerr == nil {
			d.noteBrowserMissing(ctx, a.Id)
		}
	}
	return plan.Msg, browserMissing, nil
}

// startTerminal writes the token the hooks read and starts the planned command in a terminal labelled with the
// agent (and with the reopen it carries out, if any).
func (d *Daemon) startTerminal(ctx context.Context, a *v1.Agent, token string, plan *adapterv1.PlanLaunchResponse,
	reopenID string) (string, error) {
	// A worktree that is gone makes the terminal host's exec fail as "fork/exec <binary>: no such file", which names
	// the binary for a missing working directory: say which it is. Checked first: fencing and writing the worktree's files would make the directory again.
	if a.Worktree != "" {
		if _, serr := os.Stat(a.Worktree); os.IsNotExist(serr) {
			return "", fmt.Errorf("its worktree %s is gone (a retired agent's is removed): it can't be started there", a.Worktree)
		}
	}
	if err := os.MkdirAll(d.paths.Agent(a.Id), 0o700); err != nil {
		return "", err
	}
	if !isAdopted(a) {
		short, err := d.makeAgentTemps(a.Id)
		if err != nil {
			return "", err
		}
		if plan.Env[shortTempEnv] == d.agentShortTemp(a.Id) { // not one the user set
			plan.Env[shortTempEnv] = short
		}
	}
	if err := fsutil.WriteAtomic(d.paths.AgentToken(a.Id), []byte(token+"\n"), 0o600); err != nil {
		return "", err
	}
	if err := d.copilotInstructions(ctx, a, plan.Env); err != nil {
		return "", err
	}
	// A fenced agent's worktree has the PR head's config that runs code set aside before the files are written, a
	// worker's has it back (it was a reviewer's before): never in the main checkout, which is the user's own. A peer's
	// checkout is fenced the same way with a record of the checkout's, as its askers share it (peer_fences.go).
	// An agy or Grok Build agent's guidance and an agy one's daemon-plugin skills are written in its mesh worktree (ruleGuidance,
	// agySkillFiles), after applyReadOnlyFences so fencing quarantines PR-head rules/skills first and never serializes
	// daemon files into ro-fences.json.
	files := append(append([]*adapterv1.WorktreeFile{}, plan.WorktreeFiles...), d.ruleGuidance(ctx, a)...)
	if peerFenced(a) {
		if err := d.fencePeerLaunch(ctx, a, plan.WorktreeFiles, files); err != nil {
			return "", err // a fenced agent never starts unfenced
		}
		files = nil // written under the checkout's fence lock
	} else {
		if a.Worktree != "" && filepath.Clean(a.Worktree) != filepath.Clean(a.Repo) && !a.Peer {
			var err error
			if adapter.Fenced(a.Role) {
				err = applyReadOnlyFences(ctx, d.paths.Agent(a.Id), a.Worktree, a.Kind, plan.WorktreeFiles)
			} else {
				err = restoreReadOnlyFences(ctx, d.paths.Agent(a.Id), a.Worktree)
			}
			if err != nil && adapter.Fenced(a.Role) { // a fenced agent never starts unfenced
				return "", fmt.Errorf("fencing %s's worktree: %w", a.Name, err)
			} else if err != nil { // a worker starts anyway: the original stays in the quarantine, as `mesh open` leaves it
				d.log.Warn("restoring a worktree's files", "agent", a.Name, "err", err)
			}
		}
		files = append(files, d.agySkillFiles(ctx, a)...)
	}
	if !adapter.Fenced(a.Role) && a.Worktree != "" {
		// A relaunch that loads no MCP servers writes no MCP file, so an earlier launch's daemon file (agy's
		// `.agents/mcp_config.json`, Codex's mesh block in `.codex/config.toml`, Cursor's `.cursor/mcp.json`)
		// must be cleared or the revoked servers keep loading.
		mcpPath := map[string]string{agy.Kind: ".agents/mcp_config.json", codex.Kind: ".codex/config.toml", cursor.Kind: ".cursor/mcp.json"}[a.Kind]
		if mcpPath != "" {
			hasMCP := false
			for _, f := range plan.WorktreeFiles {
				if filepath.ToSlash(filepath.Clean(f.Path)) == mcpPath {
					hasMCP = true
					break
				}
			}
			if !hasMCP {
				switch a.Kind {
				case agy.Kind:
					clearAgyMCPWorktree(ctx, a.Worktree)
				case codex.Kind:
					clearCodexMCPWorktree(ctx, a.Worktree)
				case cursor.Kind:
					clearCursorMCPWorktree(ctx, a.Worktree)
				}
			}
		}
	}
	if err := d.writeWorktreeFiles(ctx, a.Worktree, files); err != nil {
		return "", err
	}
	labels := map[string]string{"agent": a.Id, "run": a.RunId, "name": a.Name}
	if reopenID != "" {
		labels["reopen"] = reopenID
	}
	term, err := d.rt.term.API.CreateTerminal(ctx, connect.NewRequest(&termv1.CreateTerminalRequest{
		Argv: plan.Argv, Env: plan.Env, Cwd: a.Worktree, Cols: 120, Rows: 40, Labels: labels}))
	if err != nil {
		return "", err
	}
	if a.Role != v1.AgentRole_AGENT_ROLE_ROOT && term.Msg.Terminal.Pid > 0 {
		d.confineAgent(ctx, int(term.Msg.Terminal.Pid), term.Msg.Terminal.PidStartTicks, a.Name)
	}
	return term.Msg.Terminal.Id, nil
}

// launch starts an agent's first terminal and records it.
func (d *Daemon) launch(ctx context.Context, a *v1.Agent, token string, plan *adapterv1.PlanLaunchResponse) (*v1.Agent, error) {
	tid, err := d.startTerminal(ctx, a, token, plan, "")
	if err != nil {
		return nil, err
	}
	var out *v1.Agent
	err = d.store.Write(ctx, auth.ActorFrom(ctx), "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(a.Id)
		if err != nil {
			return err
		}
		cur.TerminalId = tid
		out = cur
		if err := tx.PutAgent(cur); err != nil {
			return err
		}
		// Tell the apps which terminal it is: AgentSpawned was written before it existed, and without this they learn
		// it only when they list the agents again (their Terminal tab would be missing for the first half minute).
		_, err = tx.AppendEvent(&v1.Event{RunId: cur.RunId, AgentId: cur.Id,
			Payload: &v1.Event_AgentAdopted{AgentAdopted: &v1.AgentAdopted{TerminalId: tid, Launched: true}}})
		return err
	})
	if err != nil {
		// A terminal no agent records would run on unseen: stop it.
		_, _ = d.rt.term.API.KillTerminal(context.Background(), connect.NewRequest(&termv1.KillTerminalRequest{Id: tid}))
	}
	return out, err
}

// failLaunch undoes a launch that never started: the agent's record, token, pending messages and the
// spawn's mutation go, so the same slug (or a retry of the same write) can try again; the events stay, ending
// with the agent's exit as "launch failed".
func (d *Daemon) failLaunch(ctx context.Context, actor *v1.Actor, mutationID string, a *v1.Agent, cause error) {
	err := d.store.Write(context.Background(), actor, "", func(tx *store.Tx) error {
		if _, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id, Payload: &v1.Event_AgentExited{
			AgentExited: &v1.AgentExited{ExitCode: -1, Reason: "launch failed: " + cause.Error()}}}); err != nil {
			return err
		}
		if err := tx.RevokeTokens(a.Id); err != nil {
			return err
		}
		if err := tx.Exec(`DELETE FROM messages WHERE to_id = ?`, a.Id); err != nil {
			return err
		}
		if mutationID != "" {
			if err := tx.Exec(`DELETE FROM mutations WHERE actor_id = ? AND id = ?`, actor.Id, mutationID); err != nil {
				return err
			}
		}
		if err := tx.Exec(`DELETE FROM meta WHERE key = ?`, toldKey(a.Id)); err != nil {
			return err
		}
		if err := tx.Exec(`DELETE FROM meta WHERE key = ?`, storeReadKey(a.Id)); err != nil {
			return err
		}
		if err := tx.Exec(`DELETE FROM meta WHERE key = ?`, browserMetaKey(a.Id)); err != nil {
			return err
		}
		return tx.DeleteAgent(a.Id)
	})
	os.RemoveAll(d.paths.Agent(a.Id))
	d.removeShortTemp(ctx, a.Id)
	if err := removeAllWritable(d.paths.AgentTemp(a.Id)); err != nil {
		d.log.Warn("removing a failed launch's temp dir", "agent", a.Name, "err", err)
	}
	if err != nil {
		d.log.Error("recording a failed launch", "agent", a.Name, "err", err)
	}
}

// StopAgent stops an agent's process group; its exit is recorded when the host reports it.
func (d *Daemon) StopAgent(ctx context.Context, req *connect.Request[v1.StopAgentRequest]) (*connect.Response[v1.StopAgentResponse], error) {
	actor := auth.ActorFrom(ctx)
	a, err := d.FindAgent(d.store.Read(ctx), actor, req.Msg.Agent)
	if err != nil {
		return nil, err
	}
	if IsAgent(actor.Class) && a.ParentId != actor.Id {
		return nil, denied("an agent stops only its own children")
	}
	if isAdopted(a) {
		return nil, failedPrecondition("%s is your own %s session (process %d): mesh never stops it; `mesh retire` takes it out of the run", a.Name, cliLabel(a.Kind), a.AdoptedPid)
	}
	if a.RemoteId != "" {
		if err := d.remoteStop(ctx, a, false); err != nil {
			return nil, err
		}
	}
	// Held against a reopen in progress: a stop must not be undone by the relaunch.
	mu := d.agentLock(a.Id)
	mu.Lock()
	defer mu.Unlock()
	if stopAgentLockedHook != nil {
		stopAgentLockedHook()
	}
	out := &v1.StopAgentResponse{}
	dropped := false
	var alert *v1.Message
	words := ""
	if a.PendingReopen != nil && a.TerminalId == "" { // the case that records the exit below
		words = d.exitWords(ctx, a)
	}
	if _, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceStopAgentProcedure, out, func(tx *store.Tx) error {
		cur, err := tx.GetAgent(a.Id)
		if err != nil {
			return err
		}
		if cur.PendingReopen != nil {
			if err := cancelReopen(tx, cur, "stopped"); err != nil {
				return err
			}
			dropped = true
			if cur.TerminalId == "" && !stopped(cur) {
				// Its process already died, the exit left to the reopen this drops: record it now, or nothing would.
				if alert, err = d.recordStopped(tx, cur, words); err != nil {
					return err
				}
			}
			if err := tx.PutAgent(cur); err != nil {
				return err
			}
		}
		a, out.Agent = cur, d.view(cur)
		return nil
	}); err != nil {
		return nil, err
	}
	d.ringMsg(alert)
	if dropped {
		d.rt.guard.release(a.Id) // the resume it ends would have launched, and no longer will
		if stopped(a) {
			d.removeAgentTempLocked(ctx, a.Id)
		}
	}
	if !stopped(a) && a.TerminalId != "" && d.rt.term != nil {
		if _, err := d.rt.term.API.KillTerminal(ctx, connect.NewRequest(&termv1.KillTerminalRequest{Id: a.TerminalId})); err != nil &&
			connect.CodeOf(err) != connect.CodeNotFound {
			return nil, err
		}
	}
	return connect.NewResponse(out), nil
}

// setExitDetail says why an agent exited where the reducer, which sees only an exit code and a signal, left no word.
func setExitDetail(tx *store.Tx, a *v1.Agent, detail string) error {
	a.StateDetail = detail
	return tx.PutAgent(a)
}

// recordStopped records the exit of an agent whose process is already gone (applied to cur; the caller stores it).
func (d *Daemon) recordStopped(tx *store.Tx, a *v1.Agent, words string) (*v1.Message, error) {
	lastSaid := a.StateDetail // the exit event below overwrites it
	ev := &adapterv1.AgentEvent{Time: timestamppb.New(tx.Now()),
		Kind: &adapterv1.AgentEvent_ProcessExited{ProcessExited: &adapterv1.ProcessExited{ExitCode: -1}}}
	if err := d.applyEvents(tx, a, []*adapterv1.AgentEvent{ev}); err != nil {
		return nil, err
	}
	if err := setExitDetail(tx, a, "stopped"); err != nil { // not a lost terminal, which is -1 with the detail "lost"
		return nil, err
	}
	if _, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id, Payload: &v1.Event_AgentExited{
		AgentExited: &v1.AgentExited{ExitCode: -1, Reason: "stopped"}}}); err != nil {
		return nil, err
	}
	alert, err := d.alertExitTx(tx, a, lastSaid, words, "", -1, 0, "stopped")
	if err != nil {
		return nil, err
	}
	return alert, tx.RevokeTokens(a.Id)
}

// ── terminal streams through the daemon ──

// TicketTTL is how long an OpenTerminal ticket stays usable.
const TicketTTL = 30 * time.Second

// OpenTerminal hands out a one-time ticket for an agent's terminal stream.
func (d *Daemon) OpenTerminal(ctx context.Context, req *connect.Request[v1.OpenTerminalRequest]) (*connect.Response[v1.OpenTerminalResponse], error) {
	actor := auth.ActorFrom(ctx)
	n := 0
	for _, set := range []bool{req.Msg.Agent != "", req.Msg.Shell != "", req.Msg.Login != ""} {
		if set {
			n++
		}
	}
	if n > 1 {
		return nil, invalid("name an agent, a shell or a login, not two of them")
	}
	if req.Msg.Shell != "" {
		return d.openShellTerminal(ctx, req.Msg)
	}
	if req.Msg.Login != "" {
		return d.openLoginTerminal(ctx, req.Msg)
	}
	a, err := d.FindAgent(d.store.Read(ctx), actor, req.Msg.Agent)
	if err != nil {
		return nil, err
	}
	if IsAgent(actor.Class) && a.RunId != actor.RunId {
		return nil, denied("an agent opens terminals only in its own run")
	}
	if a.TerminalId == "" || d.rt.term == nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("%s has no terminal", a.Name))
	}
	path, tk, input, exp := d.issueTerminalTicket(actor, a, req.Msg.Input)
	return connect.NewResponse(&v1.OpenTerminalResponse{Path: path, Ticket: tk, Input: input, ExpiresAt: timestamppb.New(exp)}), nil
}

func (d *Daemon) issueTerminalTicket(actor *v1.Actor, a *v1.Agent, askInput bool) (path, tk string, input bool, exp time.Time) {
	return d.issueTicket(actor, ticket{agentID: a.Id, terminalID: a.TerminalId}, askInput, "/v1/term/"+a.Id)
}

// issueTicket hands out a one-time ticket for a terminal's stream at path; input only to an actor with the right.
func (d *Daemon) issueTicket(actor *v1.Actor, t ticket, askInput bool, path string) (string, string, bool, time.Time) {
	input := askInput && d.reg.Has("terminal.input", actor.Class)
	tk := ids.Secret("tkt_")
	exp := d.now().Add(TicketTTL)
	t.actorID, t.input, t.expires = actor.Id, input, exp
	d.rt.mu.Lock()
	for k, old := range d.rt.tickets {
		if d.now().After(old.expires) {
			delete(d.rt.tickets, k)
		}
	}
	d.rt.tickets[tk] = t
	d.rt.mu.Unlock()
	return path + "?ticket=" + url.QueryEscape(tk), tk, input, exp
}

// serveTerminal checks a ticket and splices the client's WebSocket to the host's stream for that agent's terminal.
func (d *Daemon) serveTerminal(w http.ResponseWriter, r *http.Request) {
	d.spliceTerminal(w, r, func(t ticket) bool { return t.loginID == "" && t.shellID == "" && t.agentID == r.PathValue("agent") })
}

// serveShell is the same for a project shell, at /v1/shell/{id}: a ticket for an agent's terminal does not open a shell, nor
// the other way round.
func (d *Daemon) serveShell(w http.ResponseWriter, r *http.Request) {
	d.spliceTerminal(w, r, func(t ticket) bool { return t.shellID != "" && t.shellID == r.PathValue("id") })
}

// serveLogin is the same for an account's login terminal, at /v1/login/{id}: neither an agent's terminal nor a shell's
// ticket opens one, and a login's ticket opens neither of those.
func (d *Daemon) serveLogin(w http.ResponseWriter, r *http.Request) {
	d.spliceTerminal(w, r, func(t ticket) bool { return t.loginID != "" && t.loginID == r.PathValue("id") })
}

func (d *Daemon) spliceTerminal(w http.ResponseWriter, r *http.Request, mine func(ticket) bool) {
	tk := r.URL.Query().Get("ticket")
	d.rt.mu.Lock()
	t, ok := d.rt.tickets[tk]
	delete(d.rt.tickets, tk)
	d.rt.mu.Unlock()
	if !ok || d.now().After(t.expires) || !mine(t) || d.rt.term == nil {
		http.Error(w, "bad or expired ticket", http.StatusUnauthorized)
		return
	}
	sctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	if t.actorID != "" {
		defer d.trackStream(t.actorID, cancel)()
		// Re-check after trackStream: if RevokeDevice ran between OpenTerminal/auth and trackStream,
		// disconnectActor already completed and this catches the revocation cleanly.
		active, err := d.store.Read(r.Context()).HasActiveToken(t.actorID)
		if err != nil {
			http.Error(w, "cannot verify actor", http.StatusServiceUnavailable)
			return
		}
		if !active {
			http.Error(w, "actor revoked", http.StatusUnauthorized)
			return
		}
	}
	in := "0"
	if t.input {
		in = "1"
	}
	host := d.rt.term
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = &url.URL{Scheme: "http", Host: "mesh-term", Path: "/term/" + t.terminalID, RawQuery: "input=" + in}
			pr.Out.Host = "mesh-term"
			pr.Out.Header.Set("Authorization", "Bearer "+host.Token)
			// A browser's page (the web client) made this request: its Origin is the page's, which the terminal host's
			// WebSocket check would compare with the host name "mesh-term" and refuse. BrowserPolicy already vetted it.
			pr.Out.Header.Del("Origin")
			pr.Out.Header.Del("Sec-Fetch-Site")
			pr.Out.Header.Del("Sec-Fetch-Mode")
			pr.Out.Header.Del("Sec-Fetch-Dest")
		},
		Transport: host.HTTP.Transport,
	}
	proxy.ServeHTTP(w, r.WithContext(sctx))
}

// lookPath finds an executable by name in a PATH list.
func lookPath(name, pathList string) (string, bool) {
	for _, dir := range filepath.SplitList(pathList) {
		if dir == "" {
			continue
		}
		p := filepath.Join(dir, name)
		if st, err := os.Stat(p); err == nil && fsutil.IsExecutable(p, st) {
			return p, true
		}
		for _, ext := range fsutil.ExecExtensions() {
			if st, err := os.Stat(p + ext); err == nil && fsutil.IsExecutable(p+ext, st) {
				return p + ext, true
			}
		}
	}
	return "", false
}

// spawnTier is the tier and profile an agent is recorded on: none when a model is named, which has no chain to
// walk (unless the model came from an internal reviewer's chain, spawnChainTier), and a built-in profile's pick
// leaves the profile empty (its name is derived from the tier).
func spawnTier(ctx context.Context, m *v1.SpawnAgentRequest, profileTier, profileName string) (tier, profile string) {
	if m.Model != "" {
		if chainTier := spawnChainTier(ctx); chainTier != "" && profileName == "" {
			return chainTier, ""
		}
		return "", ""
	}
	if profileTier != "" {
		return profileTier, profileName
	}
	return m.Tier, ""
}

// keepsSSHAgent reports the `secrets.agent_ssh_sock` setting: agents that are not told of the user's secrets keep the
// user's own ssh agent too (a free-model worker that pushes over ssh needs it). Off when the setting can't be read.
func (d *Daemon) keepsSSHAgent(r store.Reader) bool {
	if d.store == nil {
		return false
	}
	if r.Zero() {
		r = d.store.Read(context.Background())
	}
	v, err := d.Setting(r, "secrets.agent_ssh_sock")
	on, _ := v.(bool)
	return err == nil && on
}
