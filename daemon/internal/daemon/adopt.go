package daemon

// `mesh adopt`: a user's own Claude Code, Antigravity (agy) or OpenCode session becomes a run's root, in place
// (docs/apps.md, "Entry point"). The session has no terminal of the daemon's, no worktree and no hooks, so the daemon
// knows less of it than of a root it started: Claude Code is rung through its inbox socket (one frame per message, no
// retries: the daemon can't read the box) and followed by its session record (`sessions/<pid>.json`); Antigravity (agy)
// is rung through `agy agentapi send-message` (doorbells only, credentials held in memory only and bound to pid+start);
// OpenCode is rung through its session by the plugin `install.sh` links into the user's own `~/.config/opencode/plugins`
// (this file leaves a marker naming the session, and the plugin drives it through the server's own client) and followed
// by its SQLite DB. None is ever signalled. Its `mesh` calls act as the root through a token kept in
// `<state>/adopted/<pid>.json`, which the CLI finds by walking up its own process tree (cli/adopt.go).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/copilot"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"github.com/Luisotee/agent-mesh/daemon/internal/statedir"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// isAdopted reports whether an agent is a user's own session the daemon adopted.
func isAdopted(a *v1.Agent) bool { return a.AdoptedPid > 0 }

// agentCwd is where an agent's CLI keeps its conversation: its worktree; an adopted session's own folder, read from
// the record Claude Code keeps of its process (a session started in a subfolder doesn't run in the row's repo, the
// git top), falling back to that repo. "" for an agent with neither.
func (d *Daemon) agentCwd(a *v1.Agent) string {
	if a.Worktree != "" {
		return a.Worktree
	}
	if !isAdopted(a) {
		return ""
	}
	if sess, ok := claude.ReadSession(d.claudeEnv(), int(a.AdoptedPid), a.AdoptedPidStart); ok && sess.Cwd != "" {
		return sess.Cwd
	}
	return a.Repo
}

// adoptTarget is the user's own session `mesh adopt` turns into a root: its CLI, session and folder.
type adoptTarget struct {
	kind    string // claude.Kind, opencode.Kind, or agy.Kind
	session string
	cwd     string
}

// adoptTarget finds the session a process is running: a Claude Code session record first (its own socket and
// inbound policy included), else an OpenCode process (on the session its command line or hint names or, failing that,
// the newest in its folder), else an Antigravity (agy) process verified via `agy agentapi`.
func (d *Daemon) adoptTarget(ctx context.Context, hdr http.Header, pid int, start uint64, table []proc.Info, tableErr error) (adoptTarget, *agySessionCred, error) {
	env := d.claudeEnv()
	if sess, ok := claude.ReadSession(env, pid, start); ok {
		if sess.SocketPath == "" {
			return adoptTarget{}, nil, failedPrecondition("the session has no inbox socket: it can't be rung")
		}
		if value, source := claude.InboundPolicy(env, sess.Cwd, pid); value != claude.InboundAccept {
			return adoptTarget{}, nil, failedPrecondition("the session takes cross-session messages under %q (%s settings), so the daemon's doorbells can't reach it: "+
				"add `\"crossSessionInbound\": \"accept\"` to your own Claude settings (~/.claude/settings.json), restart the session and adopt again. "+
				"mesh never edits your settings", value, source)
		}
		return adoptTarget{kind: claude.Kind, session: sess.ID, cwd: sess.Cwd}, nil, nil
	}
	if tableErr != nil {
		return adoptTarget{}, nil, failedPrecondition("could not read the host's process table to inspect process %d: %v", pid, tableErr)
	}
	info, found := procByPID(table, pid)
	if found && opencode.IsProcess(info.Argv) {
		baseEnv := d.opencodeBaseEnv()
		// The CLI running inside the session knows its exact id (OpenCode's shell env carries it) and its folder; a
		// shared OpenCode 2 service's process and folder name neither, so its hint wins over argv and the DB lookup.
		hintPath := opencode.AdoptHintPath(baseEnv, pid, start)
		if hint, ok := opencode.ReadAdoptHint(hintPath, 2*time.Minute); ok {
			defer os.Remove(hintPath)
			if exists, err := opencode.SessionExists(d.opencodeAdapter().DBPath(baseEnv), hint.Session); err == nil && exists {
				return adoptTarget{kind: opencode.Kind, session: hint.Session, cwd: hint.Cwd}, nil, nil
			}
		}
		session := opencode.SessionFromArgv(info.Argv)
		if session == "" {
			res, err := d.opencodeAdapter().LookupSession(ctx, connect.NewRequest(&adapterv1.LookupSessionRequest{
				Env: baseEnv, Cwd: info.Cwd, Repo: "",
			}))
			if err == nil {
				session = res.Msg.SessionId
			}
		}
		if session == "" {
			return adoptTarget{}, nil, failedPrecondition("process %d is OpenCode but names no session: start it on one (`opencode --session <id>`) or send it a prompt, then adopt again", pid)
		}
		return adoptTarget{kind: opencode.Kind, session: session, cwd: info.Cwd}, nil, nil
	}
	if found && agy.IsProcess(info.Argv) {
		return d.adoptAgyTarget(ctx, hdr, pid, start, info)
	}
	return adoptTarget{}, nil, failedPrecondition("process %d has no Claude Code session record under %s (the folder meshd reads: CLAUDE_CONFIG_DIR of its own "+
		"environment, else ~/.claude) and is not an OpenCode or Antigravity (agy) process: `mesh adopt` is for a Claude Code, Antigravity (agy) or OpenCode session (a Copilot session can't be adopted), "+
		"and a Claude session that keeps its config elsewhere needs meshd started with the same CLAUDE_CONFIG_DIR", pid, filepath.Join(claude.ConfigHome(env), "sessions"))
}

// procByPID returns the process table row for pid, if present.
func procByPID(table []proc.Info, pid int) (proc.Info, bool) {
	for _, p := range table {
		if p.PID == pid {
			return p, true
		}
	}
	return proc.Info{}, false
}

// cliLabel names an agent CLI for people.
func cliLabel(kind string) string {
	switch kind {
	case opencode.Kind:
		return "OpenCode"
	case agy.Kind:
		return "Antigravity (agy)"
	case codex.Kind:
		return "Codex"
	case copilot.Kind:
		return "Copilot"
	case cursor.Kind:
		return "Grok Build"
	default:
		return "Claude Code"
	}
}

// cliName is cliLabel for a kind that may be a plugin adapter's, which keeps its own id.
func cliName(kind string) string {
	if l := cliLabel(kind); l != "Claude Code" || kind == claude.Kind {
		return l
	}
	return kind
}

// adoptedDeliveryOff is the refusal when `delivery.socket` is off: an adopted session has no terminal of the
// daemon's, so it can only be rung through its own channel.
func adoptedDeliveryOff(kind string) string {
	if kind == opencode.Kind {
		return "`delivery.socket` is off, and an adopted session can only be rung through OpenCode's plugin " +
			"(it has no terminal of the daemon's to type to): turn it on (`mesh set --key delivery.socket --value true`) and adopt again"
	}
	return "`delivery.socket` is off, and an adopted session can only be rung through its inbox socket " +
		"(it has no terminal of the daemon's to type to): turn it on (`mesh set --key delivery.socket --value true`) and adopt again"
}

// claudeEnv is the environment the daemon reads Claude Code's own files by (its config folder).
func (d *Daemon) claudeEnv() map[string]string {
	env := map[string]string{}
	for _, k := range []string{"HOME", "CLAUDE_CONFIG_DIR"} {
		if v, ok := os.LookupEnv(k); ok {
			env[k] = v
		}
	}
	for k, v := range d.rt.cfg.Env {
		env[k] = v
	}
	return env
}

// AdoptSession makes a running Claude Code, Antigravity (agy) or OpenCode session the root of a run.
func (d *Daemon) AdoptSession(ctx context.Context, req *connect.Request[v1.AdoptSessionRequest]) (*connect.Response[v1.AdoptSessionResponse], error) {
	m := req.Msg
	// A paired phone must not register this machine's processes as roots: the host's own device only, or the
	// run's lead on a paid model adopting a session into its own run.
	if actor := auth.ActorFrom(ctx); actor != nil && IsAgent(actor.Class) {
		if err := d.requireTrustedRoot(ctx); err != nil {
			return nil, err
		}
		if m.RunId != actor.RunId {
			return nil, denied("an agent adopts a session only into its own run")
		}
	} else if actor == nil || actor.Id != localDeviceID {
		return nil, denied("only the host's own device may adopt a session")
	}
	if m.RunId == "" {
		return nil, invalid("name the run (--run-id)")
	}
	if m.Pid <= 1 || m.PidStartTicks == 0 {
		return nil, invalid("no session to adopt: run `mesh adopt` from inside the Claude Code, Antigravity (agy) or OpenCode session (its shell tool)")
	}
	pid := int(m.Pid)
	if !d.rt.sys.ProcAlive(pid, m.PidStartTicks) {
		return nil, failedPrecondition("process %d is not running (or has become another process)", pid)
	}
	r := d.store.Read(ctx)
	table, tableErr := d.rt.sys.ProcTable()
	if preAgents, err := r.AllAgents(); err != nil {
		return nil, err
	} else if managed, err := d.isManagedTerminalPID(ctx, pid, m.PidStartTicks, table, tableErr, preAgents); err != nil {
		return nil, failedPrecondition("could not verify whether process %d belongs to a daemon-managed agent: %v", pid, err)
	} else if managed {
		return nil, failedPrecondition("process %d is a daemon-managed agent terminal: adopt a session you started yourself", pid)
	}
	target, agyCred, err := d.adoptTarget(ctx, req.Header(), pid, m.PidStartTicks, table, tableErr)
	if err != nil {
		return nil, err
	}
	// Claude and OpenCode adopted sessions require `delivery.socket`; adopted agy delivers via `agy agentapi` and ignores it.
	if target.kind != agy.Kind {
		if on, err := d.Setting(r, "delivery.socket"); err != nil {
			return nil, err
		} else if on != true {
			return nil, failedPrecondition("%s", adoptedDeliveryOff(target.kind))
		}
	}
	run, err := r.GetRun(m.RunId)
	if err != nil {
		return nil, notFound("no run %q", m.RunId)
	}
	if run.Status != v1.RunStatus_RUN_STATUS_OPEN {
		return nil, failedPrecondition("run %s is closed", run.Id)
	}
	top := target.cwd // (a git subprocess: before the locks, so a slow one holds no other adoption up)
	if target.cwd != "" {
		if t, err := topOf(ctx, target.cwd); err == nil && t != "" {
			top = t
		}
	}
	if top == "" {
		return nil, failedPrecondition("process %d runs in no folder the daemon can read: start it in a folder and adopt again", pid)
	}
	// One adoption of a run at a time, from the scan of its agents to the identity file: two sessions adopting at once
	// then see each other (one root, the second refused), a retry with the same mutation id finds the file the first
	// call wrote or repairs a missing one, and never mints a token that call is about to overwrite. Keyed by the run,
	// whether it has a root yet or not.
	amu := d.agentLock("adopt:" + run.Id)
	amu.Lock()
	defer amu.Unlock()
	// And one run at a time for a session: the same process adopted into two runs at once would write one identity file
	// for two roots.
	pmu := d.agentLock(fmt.Sprintf("adopt-pid:%d", pid))
	pmu.Lock()
	defer pmu.Unlock()
	all, err := r.AllAgents()
	if err != nil {
		return nil, err
	}
	var root *v1.Agent
	for _, a := range all {
		if ((target.session != "" && a.SessionId == target.session) || (agyCred != nil && a.SessionId == agyCred.convID)) && a.TerminalId != "" && hasProcess(a) {
			return nil, failedPrecondition("that session is the daemon's own agent %s: adopt a session you started yourself", a.Name)
		}
		if isAdopted(a) && !stopped(a) && a.AdoptedPid == m.Pid && a.AdoptedPidStart == m.PidStartTicks && a.RunId != run.Id {
			return nil, failedPrecondition("that session is the root of run %s: end that run's use of it first", a.RunId)
		}
	}
	// The run's live lead is the row this adoption takes over: after a lead switch the predecessor is retired behind
	// the successor, and taking the predecessor's row would leave the run with two roots.
	if run.LeadId != "" {
		return nil, failedPrecondition("%s is led by another run's lead: give it back first (`mesh hand-over --run-id %s --back`)", runLabel(run), run.Id)
	}
	root, err = ownRoot(r, run.Id)
	if err != nil {
		root = nil // the run has no agent yet: the adopted session becomes its root
	}
	if root != nil && isAdopted(root) && !stopped(root) && (root.AdoptedPid != m.Pid || root.AdoptedPidStart != m.PidStartTicks) &&
		d.rt.sys.ProcAlive(int(root.AdoptedPid), root.AdoptedPidStart) {
		return nil, failedPrecondition("the run's root is another adopted session (process %d): end it first", root.AdoptedPid)
	}
	if err := d.ensureRunDir(run.Id); err != nil {
		return nil, err
	}
	token := auth.NewToken()
	out := &v1.AdoptSessionResponse{}
	var agent *v1.Agent
	var old *v1.Agent // the run's own root as it was, when this call took its row over
	if root != nil {
		mu := d.agentLock(root.Id)
		mu.Lock()
		defer mu.Unlock()
	}
	replayed, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceAdoptSessionProcedure, out, func(tx *store.Tx) error {
		// The run may have been stopped since it was read: a session is no root of a closed run.
		if cur, err := tx.GetRun(run.Id); err != nil || cur.Status != v1.RunStatus_RUN_STATUS_OPEN {
			return failedPrecondition("run %s is closed", run.Id)
		}
		// Who chose the session the run is led by from here on (callerChain).
		byAgent := ""
		if tx.Actor != nil && IsAgent(tx.Actor.Class) {
			byAgent = tx.Actor.Id
		}
		if err := tx.PutMeta(adoptedByAgentKey(run.Id), byAgent); err != nil {
			return err
		}
		now := tx.Now()
		if root != nil {
			cur, err := tx.GetAgent(root.Id)
			if err != nil {
				return err
			}
			// The run's own root stops in the same write that makes its row the adopted session's (its
			// conversation stays on disk; its row, mailbox and workers are the session's from here on): a write
			// that fails leaves the root as it was. Its process is stopped once this commits.
			old = proto.Clone(cur).(*v1.Agent)
			from := cur.State
			// Not retireTx: the row never shows as retired (the timeline would read "retired", then "revived"),
			// only as the root's state changing to the session's. What it does besides is done here: its
			// pending reopen ends and its token stops working.
			if err := cancelReopen(tx, cur, "adopted by a session"); err != nil {
				return err
			}
			if err := tx.RevokeTokens(cur.Id); err != nil {
				return err
			}
			cur.State, cur.StateDetail, cur.NeedsInput = v1.AgentState_AGENT_STATE_IDLE, "", 0
			cur.TerminalId, cur.SessionId, cur.Kind = "", target.session, target.kind
			cur.Repo, cur.Worktree, cur.Branch, cur.BaseCommit = top, "", "", ""
			cur.AdoptedPid, cur.AdoptedPidStart = m.Pid, m.PidStartTicks
			cur.PendingReopen, cur.PendingReset, cur.PendingCompaction = nil, nil, nil
			cur.StateBeforeCompact = v1.AgentState_AGENT_STATE_UNSPECIFIED
			cur.LastActivity = timestamppb.New(now)
			if err := tx.PutAgent(cur); err != nil {
				return err
			}
			if err := tx.PutToken(auth.Hash(token), store.TokenRecord{Class: ClassOf(cur.Role), SubjectID: cur.Id, Name: cur.Name, RunID: run.Id}); err != nil {
				return err
			}
			if _, err := tx.AppendEvent(&v1.Event{RunId: run.Id, AgentId: cur.Id, Payload: &v1.Event_AgentStateChanged{
				AgentStateChanged: &v1.AgentStateChanged{From: from, To: cur.State, Detail: fmt.Sprintf("adopted the %s session of process %d", cliLabel(target.kind), pid)}}}); err != nil {
				return err
			}
			agent = cur
			out.Agent = cur
			out.Note = fmt.Sprintf("%s (the run's root) is now this session: its own process was stopped, its workers and mailbox are yours", cur.Name)
			return nil
		}
		name := filepath.Base(top) + "-lead"
		if same, err := tx.AgentsNamed(run.Id, name); err != nil {
			return err
		} else if len(same) > 0 {
			name += "-here"
		}
		agent = &v1.Agent{Id: ids.New("a", 10), RunId: run.Id, Name: name, Role: v1.AgentRole_AGENT_ROLE_ROOT, Kind: target.kind, Job: "plan",
			Repo: top, SessionId: target.session, State: v1.AgentState_AGENT_STATE_IDLE, AdoptedPid: m.Pid, AdoptedPidStart: m.PidStartTicks,
			LastActivity: timestamppb.New(now), CreatedAt: timestamppb.New(now)}
		if err := tx.PutAgent(agent); err != nil {
			return err
		}
		if err := tx.PutToken(auth.Hash(token), store.TokenRecord{Class: ClassOf(agent.Role), SubjectID: agent.Id, Name: name, RunID: run.Id}); err != nil {
			return err
		}
		if _, err := tx.AppendEvent(&v1.Event{RunId: run.Id, AgentId: agent.Id, Payload: &v1.Event_AgentSpawned{
			AgentSpawned: &v1.AgentSpawned{Agent: agent}}}); err != nil {
			return err
		}
		out.Agent = agent
		out.Note = fmt.Sprintf("%s is now the run's root", name)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if replayed {
		// The first call did all of it, and its file stands; if the file write failed after the store's commit (a full
		// disk), the stored answer is all there is and the token was lost with it: mint another and write it. The
		// run's adoption lock is held (above) from before the write to here, so a replay never mints a token while the first call writes its file, and two replays do not both mint.
		if err := d.repairAdoptedFile(ctx, out.GetAgent().GetId(), m); err != nil {
			return nil, err
		}
		if agyCred != nil && out.GetAgent().GetId() != "" {
			if cur, err := d.store.Read(ctx).GetAgent(out.GetAgent().GetId()); err == nil && isAdopted(cur) && !stopped(cur) && cur.Kind == agy.Kind && cur.AdoptedPid == m.Pid && cur.AdoptedPidStart == m.PidStartTicks {
				d.agyCreds.Set(cur.Id, *agyCred)
			}
		}
		return connect.NewResponse(out), nil
	}
	if old != nil {
		d.endTakenOverRoot(ctx, old, agent, out)
	}
	if agyCred != nil {
		d.agyCreds.Set(agent.Id, *agyCred)
	}
	d.rt.mu.Lock()
	delete(d.rt.introduced, agent.Id) // a session that takes this row over is introduced to the protocol afresh
	d.rt.mu.Unlock()
	if err := d.writeAdoptedFile(agent, token); err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// repairAdoptedFile rewrites the identity file of an adopted session, when the call that adopted it left none: the
// session of this process is still the agent's, and `<state>/adopted/<pid>.json` is missing. The agent's tokens go (the
// lost one was never delivered, and the file was the only place a token lived) and a new one is written to it.
func (d *Daemon) repairAdoptedFile(ctx context.Context, agentID string, m *v1.AdoptSessionRequest) error {
	if agentID == "" {
		return nil
	}
	cur, err := d.store.Read(ctx).GetAgent(agentID)
	if err != nil || !isAdopted(cur) || stopped(cur) || cur.AdoptedPid != m.Pid || cur.AdoptedPidStart != m.PidStartTicks {
		return nil // another session's row now, or gone: the replay's answer is all that is owed
	}
	if _, err := os.Stat(d.paths.Adopted(int(cur.AdoptedPid))); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err // unreadable, not missing: no token is revoked for it
	}
	token := auth.NewToken()
	err = d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
		if err := tx.RevokeTokens(cur.Id); err != nil {
			return err
		}
		return tx.PutToken(auth.Hash(token), store.TokenRecord{Class: ClassOf(cur.Role), SubjectID: cur.Id, Name: cur.Name, RunID: cur.RunId})
	})
	if err != nil {
		return err
	}
	return d.writeAdoptedFile(cur, token)
}

// endTakenOverRoot stops what the run's own root left running once its row has become an adopted session's: its
// terminal (the host's exit report finds no agent claiming it, and only forgets it), its launch's memory, its
// lean MCP file, a doorbell typed to it, and the identity file of an adopted session it was before. A process
// that will not stop is said in the response: the adoption stands.
func (d *Daemon) endTakenOverRoot(ctx context.Context, old, now *v1.Agent, out *v1.AdoptSessionResponse) {
	ctx = context.WithoutCancel(ctx)
	d.rt.guard.release(old.Id)
	_ = os.Remove(d.leanMCPFile(old.Id))
	d.setRing(old.Id, nil)
	d.agyCreds.Delete(old.Id)
	if isAdopted(old) && old.AdoptedPid != now.AdoptedPid {
		_ = os.Remove(d.paths.Adopted(int(old.AdoptedPid)))
		d.removeAdoptMarker(int(old.AdoptedPid), old.AdoptedPidStart)
	}
	if old.TerminalId == "" || d.rt.term == nil {
		return
	}
	if err := d.stopTerminal(ctx, old.TerminalId); err != nil {
		d.log.Warn("stopping the root an adopted session replaced", "agent", old.Name, "terminal", old.TerminalId, "err", err)
		out.Note += fmt.Sprintf(" (its own process did not stop: %v; stop terminal %s yourself)", err, old.TerminalId)
	}
}

// writeAdoptedFile keeps the adopted session's identity where its `mesh` finds it (0600, like the device token).
func (d *Daemon) writeAdoptedFile(a *v1.Agent, token string) error {
	env := map[string]string{}
	for k, v := range d.agentEnv(a, token) {
		if strings.HasPrefix(k, "AGENT_MESH_") {
			env[k] = v
		}
	}
	b, err := json.Marshal(statedir.AdoptedFile{Pid: int(a.AdoptedPid), Start: a.AdoptedPidStart, Agent: a.Id, Session: a.SessionId, Env: env})
	if err != nil {
		return err
	}
	path := d.paths.Adopted(int(a.AdoptedPid))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := fsutil.WriteAtomic(path, b, 0o600); err != nil { // a failed write leaves no half file, which a repair would take for a good one
		return err
	}
	if a.Kind == opencode.Kind && a.SessionId != "" {
		return d.writeAdoptMarker(a)
	}
	return nil
}

// adoptMarker is what the OpenCode plugin reads to find the session the daemon adopted. It lives in the user's
// own OpenCode config, apart from the daemon's state, so the plugin can find it without being told the state dir.
type adoptMarker struct {
	State   string `json:"state"`
	Agent   string `json:"agent"`
	Session string `json:"session"`
	Cwd     string `json:"cwd"`
	Pid     int    `json:"pid"`
	Start   uint64 `json:"start"`
}

// adoptMarkerPath is the marker file of an adopted OpenCode session: `<opencode config>/agent-mesh/adopt/<pid>-<start>.json`.
func (d *Daemon) adoptMarkerPath(pid int, start uint64) string {
	home := opencode.ConfigHome(d.opencodeBaseEnv())
	if home == "" {
		return ""
	}
	return filepath.Join(home, "agent-mesh", "adopt", fmt.Sprintf("%d-%d.json", pid, start))
}

// writeAdoptMarker tells the user's OpenCode plugin which session was adopted: it polls this folder (the plugin
// loads before an adoption happens, so it cannot be told at load time).
func (d *Daemon) writeAdoptMarker(a *v1.Agent) error {
	path := d.adoptMarkerPath(int(a.AdoptedPid), a.AdoptedPidStart)
	if path == "" {
		return nil
	}
	b, err := json.Marshal(adoptMarker{State: d.paths.Dir, Agent: a.Id, Session: a.SessionId, Cwd: a.Repo, Pid: int(a.AdoptedPid), Start: a.AdoptedPidStart})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return fsutil.WriteAtomic(path, b, 0o600)
}

// removeAdoptMarker stops the plugin from serving a session that is no longer adopted or no longer running.
func (d *Daemon) removeAdoptMarker(pid int, start uint64) {
	if path := d.adoptMarkerPath(pid, start); path != "" {
		_ = os.Remove(path)
	}
}

// adoptedPass follows the adopted sessions: one whose process is gone is exited (its token revoked, its file
// removed); one that is alive takes the state its session record shows.
func (d *Daemon) adoptedPass(ctx context.Context) {
	agents, err := d.store.Read(ctx).ListAgents("")
	if err != nil {
		return
	}
	for _, a := range agents {
		if !isAdopted(a) || stopped(a) {
			continue
		}
		if !d.rt.sys.ProcAlive(int(a.AdoptedPid), a.AdoptedPidStart) {
			d.adoptedGone(ctx, a)
			continue
		}
		to := a.State
		switch a.Kind {
		case opencode.Kind:
			to = d.adoptedOpenCodeState(a)
		case agy.Kind:
			// Adopted agy keeps no session id on disk; its alive check above is all adoptedPass tracks.
		default:
			to = adoptedClaudeState(d.claudeEnv(), a)
		}
		if to == a.State {
			continue
		}
		if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
			cur, err := tx.GetAgent(a.Id)
			if err != nil || stopped(cur) || cur.State == to {
				return err
			}
			from := cur.State
			cur.State, cur.LastActivity = to, timestamppb.New(tx.Now())
			if err := tx.PutAgent(cur); err != nil {
				return err
			}
			_, err = tx.AppendEvent(&v1.Event{RunId: cur.RunId, AgentId: cur.Id, Payload: &v1.Event_AgentStateChanged{
				AgentStateChanged: &v1.AgentStateChanged{From: from, To: to}}})
			return err
		}); err != nil && ctx.Err() == nil {
			d.log.Warn("following an adopted session", "agent", a.Name, "err", err)
		}
	}
}

// adoptedClaudeState is the state an adopted Claude Code session's record shows; a.State when it has no record.
func adoptedClaudeState(env map[string]string, a *v1.Agent) v1.AgentState {
	sess, ok := claude.ReadSession(env, int(a.AdoptedPid), a.AdoptedPidStart)
	if !ok {
		return a.State
	}
	switch sess.Status {
	case "idle":
		return v1.AgentState_AGENT_STATE_IDLE
	case "busy", "shell":
		return v1.AgentState_AGENT_STATE_WORKING
	case "waiting":
		return v1.AgentState_AGENT_STATE_NEEDS_INPUT
	}
	return a.State
}

// adoptedOpenCodeState is the state an adopted OpenCode session's DB shows since the adoption; a.State when the DB
// is unreadable or shows nothing newer (the two places an eyeball would have to look are both read only).
func (d *Daemon) adoptedOpenCodeState(a *v1.Agent) v1.AgentState {
	since := time.Time{}
	if a.CreatedAt != nil {
		since = a.CreatedAt.AsTime()
	}
	info, err := opencode.InspectSession(d.opencodeAdapter().DBPath(d.opencodeBaseEnv()), a.SessionId, d.agentCwd(a), a.Repo, a.Model, since, since)
	if err != nil {
		return a.State
	}
	switch info.Status {
	case "working":
		return v1.AgentState_AGENT_STATE_WORKING
	case "idle":
		return v1.AgentState_AGENT_STATE_IDLE
	case "limited":
		return v1.AgentState_AGENT_STATE_LIMITED
	case "error":
		return v1.AgentState_AGENT_STATE_ERROR
	}
	return a.State
}

// adoptedGone records that an adopted session's process ended: the agent exited, its token is revoked and its
// file removed. It is never resumed by the daemon (its conversation is the user's own).
func (d *Daemon) adoptedGone(ctx context.Context, a *v1.Agent) {
	mu := d.agentLock(a.Id)
	mu.Lock()
	defer mu.Unlock()
	err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(a.Id)
		if err != nil || stopped(cur) {
			return err
		}
		cur.State, cur.NeedsInput, cur.StateDetail = v1.AgentState_AGENT_STATE_EXITED, 0, ""
		if err := tx.RevokeTokens(cur.Id); err != nil {
			return err
		}
		if err := tx.PutAgent(cur); err != nil {
			return err
		}
		_, err = tx.AppendEvent(&v1.Event{RunId: cur.RunId, AgentId: cur.Id, Payload: &v1.Event_AgentExited{
			AgentExited: &v1.AgentExited{Reason: "lost"}}})
		return err
	})
	if err != nil {
		if ctx.Err() == nil {
			d.log.Warn("marking an adopted session exited", "agent", a.Name, "err", err)
		}
		return
	}
	d.agyCreds.Delete(a.Id)
	_ = os.Remove(d.paths.Adopted(int(a.AdoptedPid)))
	d.removeAdoptMarker(int(a.AdoptedPid), a.AdoptedPidStart)
}

// promptAdopted writes the user's own words into an adopted session's inbox socket as one user frame: the chat's
// composer has no terminal of the daemon's to type into. Unlike a doorbell it is not retried and nothing is queued
// (there is no box to queue for): a frame the socket refuses is an error, while one it takes is the prompt.
func (d *Daemon) promptAdopted(ctx context.Context, a *v1.Agent, text string, meta *v1.RequestMeta) (*connect.Response[v1.PromptAgentResponse], error) {
	if a.Kind == agy.Kind {
		return nil, failedPrecondition("%s is your own Antigravity (agy) session: chat prompts are not sent over `agy agentapi` (it delivers as a system message); type in its terminal instead", a.Name)
	}
	env := d.agentEnv(a, "")
	ad, err := d.rt.adapters.Get(a.Kind)
	if err != nil {
		return nil, failedPrecondition("%s has no session that takes a prompt", a.Name)
	}
	d.noteTyped(ctx, a.Id, text)
	res, err := ad.DeliverNative(ctx, connect.NewRequest(&adapterv1.DeliverNativeRequest{AgentId: a.Id, Pid: int64(a.AdoptedPid),
		PidStartTicks: a.AdoptedPidStart, Cwd: d.agentCwd(a), Env: env, Text: text}))
	if err != nil {
		return nil, err
	}
	if !res.Msg.Delivered {
		reason := res.Msg.Reason
		if reason == "" {
			reason = adoptedReason(a)
		}
		return nil, failedPrecondition("%s did not take the prompt: %s", a.Name, reason)
	}
	d.notePromptTyped(a.Id, d.now())
	d.noteUserWrote(ctx, auth.ActorFrom(ctx), a.Id)
	// Recorded even if the caller left meanwhile: the session has the prompt, and a retry must find that.
	rec := proto.CloneOf(meta)
	if rec != nil {
		rec.ExpiresAt = nil
	}
	out := &v1.PromptAgentResponse{}
	if _, err := d.write(context.WithoutCancel(ctx), rec, agentmeshv1connect.MeshServicePromptAgentProcedure, out,
		func(tx *store.Tx) error {
			if a.Role != v1.AgentRole_AGENT_ROLE_ROOT {
				return nil
			}
			return tx.ClearAskedUser(a.Id)
		}); err != nil {
		d.log.Warn("recording a prompt to an adopted session", "agent", a.Name, "err", err)
	}
	return connect.NewResponse(out), nil
}

// refusedPrefix starts the StateDetail of an adopted session whose doorbells are refused.
const refusedPrefix = "doorbells not delivered: "

// deliverAdopted rings an adopted session: one frame into its inbox socket for the messages it hasn't been rung
// about, marked delivered when it was written. There is no ring to follow (the session sends the daemon no
// hooks) and no typed lane: the daemon can't see the session's input box. So a message counts as delivered
// once the frame is written, not once the session took it (daemon/CLAUDE.md, "Doorbells"); a frame it drops
// is not rung again, and the root finds the message with `mesh inbox` (`mesh brief` lists unread mail). A
// refusal is told: logged at Warn, and shown in the agent's detail until a frame is written.
func (d *Daemon) deliverAdopted(ctx context.Context, a *v1.Agent) error {
	if stopped(a) {
		return nil
	}
	msgs, err := d.store.Read(ctx).Undelivered(a.Id)
	if err != nil || len(ringable(msgs)) == 0 {
		return err
	}
	if a.Kind == agy.Kind {
		return d.deliverAdoptedAgy(ctx, a, msgs)
	}
	if on, err := d.Setting(d.store.Read(ctx), "delivery.socket"); err != nil {
		return err
	} else if on != true {
		d.adoptedRefused(ctx, a, "`delivery.socket` is off")
		return nil
	}
	ad, err := d.rt.adapters.Get(a.Kind)
	if err != nil {
		return nil
	}
	env := d.agentEnv(a, "")
	// The policy is read where the session runs (repo settings may only tighten it), as AdoptSession read it:
	// the row's repo is the git top, which a session started in a subfolder doesn't share.
	cwd := a.Repo
	if sess, ok := claude.ReadSession(env, int(a.AdoptedPid), a.AdoptedPidStart); ok && sess.Cwd != "" {
		cwd = sess.Cwd
	}
	line := Doorbell(msgs, ringToken())
	d.rt.mu.Lock()
	first := !d.rt.introduced[a.Id]
	d.rt.mu.Unlock()
	if first {
		line += d.protocolPointer(a)
	}
	d.noteTyped(ctx, a.Id, line)
	res, err := ad.DeliverNative(ctx, connect.NewRequest(&adapterv1.DeliverNativeRequest{AgentId: a.Id, Pid: int64(a.AdoptedPid),
		PidStartTicks: a.AdoptedPidStart, Cwd: cwd, Env: env, Text: line}))
	if err != nil {
		return nil
	}
	if !res.Msg.Delivered {
		d.adoptedRefused(ctx, a, res.Msg.Reason)
		return nil // the retry pass looks again
	}
	d.rt.mu.Lock()
	d.rt.introduced[a.Id] = true
	d.rt.mu.Unlock()
	if strings.HasPrefix(a.StateDetail, refusedPrefix) {
		d.setDetail(ctx, a.Id, refusedPrefix, "")
	}
	return d.markDelivered(ctx, msgs, "socket", 1)
}

// adoptedRefused tells that an adopted session's doorbell was not written: once per reason (the retry pass
// comes back every few seconds), at Warn and in the agent's detail, where the apps show it.
func (d *Daemon) adoptedRefused(ctx context.Context, a *v1.Agent, reason string) {
	if reason == "" {
		reason = adoptedReason(a)
	}
	detail := refusedPrefix + reason
	if a.StateDetail == detail {
		return
	}
	d.log.Warn("doorbell not written to an adopted session", "agent", a.Name, "reason", reason)
	d.setDetail(ctx, a.Id, "", detail)
}

// adoptedReason is what to tell a person when a session's own channel gave no reason a doorbell couldn't be written.
func adoptedReason(a *v1.Agent) string {
	if a.Kind == opencode.Kind {
		return "OpenCode's plugin is not loaded in that session: run ./install.sh and restart OpenCode (or adopt again)"
	}
	return "the session did not take it"
}

// setDetail sets an agent's StateDetail when it now starts with only (any detail when only is empty).
func (d *Daemon) setDetail(ctx context.Context, id, only, detail string) {
	err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(id)
		if err != nil || stopped(cur) || cur.StateDetail == detail || (only != "" && !strings.HasPrefix(cur.StateDetail, only)) {
			return err
		}
		cur.StateDetail = detail
		return tx.PutAgent(cur)
	})
	if err != nil && ctx.Err() == nil {
		d.log.Warn("setting an adopted session's detail", "agent", id, "err", err)
	}
}
