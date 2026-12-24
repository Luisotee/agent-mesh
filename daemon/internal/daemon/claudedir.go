package daemon

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	termv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/term/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Claude Code asks "Adding a new directory" for every folder a launch adds with `--add-dir` that no config trusts,
// even under --dangerously-skip-permissions, and fires no hook before it is answered: the agent would sit at
// STARTING. The launch trusts the folders it adds first (claude.AddDirs, Pretrust); this is the backstop for one
// that still shows, say a config the daemon could not write. It answers only for a folder the agent's own launch
// added, and says so (an `input` alert to the parent) for any other folder or a dialog the presses did not clear.

// claudeDirTries bounds the key presses a dialog gets: each acts on what the screen shows (↓ to "Yes, add it",
// then Enter), so a keypress lost costs one more: the real dialog ignores keys for its first moment (checked live).
const claudeDirTries = 8

// claudeDirUnanswered starts the detail of a Claude agent whose "Adding a new directory" dialog nobody answered.
const claudeDirUnanswered = "Adding a new directory dialog not answered"

// claudeDirPresses counts the presses given to one dialog: a launch with several folders shows one after another,
// each with its own budget.
type claudeDirPresses struct {
	dir string
	n   int
}

type claudeDirRuntime struct {
	mu      sync.Mutex
	presses map[string]claudeDirPresses // terminal id → key presses given to the dialog now up
}

// claudeDirWaiting reports a Claude agent held by the dialog that the daemon did not (or could not) answer.
func claudeDirWaiting(a *v1.Agent) bool {
	return a.Kind == claude.Kind && a.State == v1.AgentState_AGENT_STATE_NEEDS_INPUT &&
		strings.HasPrefix(a.StateDetail, claudeDirUnanswered)
}

// settleClaudeDirs looks at the screen of each Claude agent that is starting, or waits at the dialog, and answers it.
// It runs off the spool loop: reading a screen waits up to 3 s per agent.
func (d *Daemon) settleClaudeDirs(ctx context.Context) {
	if d.rt == nil || d.rt.term == nil {
		return
	}
	agents, err := d.store.Read(ctx).OpenAgentsWithTerminals()
	if err != nil {
		return
	}
	for _, a := range agents {
		if ctx.Err() != nil {
			return
		}
		if a.Kind == claude.Kind && a.TerminalId != "" && a.RemoteId == "" &&
			(a.State == v1.AgentState_AGENT_STATE_STARTING || claudeDirWaiting(a)) {
			d.claudeDirGate(ctx, a)
		}
	}
}

func (d *Daemon) claudeDirGate(ctx context.Context, a *v1.Agent) {
	raw, err := d.readScreen(ctx, a.TerminalId)
	dir, onYes, up := claude.AddDirDialog(opencode.ScreenLines(raw))
	if err != nil { // a partial read says nothing of whether the dialog is up
		return
	}
	d.rt.claudeDirs.mu.Lock()
	if d.rt.claudeDirs.presses == nil {
		d.rt.claudeDirs.presses = map[string]claudeDirPresses{}
	}
	cur := d.rt.claudeDirs.presses[a.TerminalId]
	if cur.dir != dir {
		cur = claudeDirPresses{dir: dir}
	}
	tries := cur.n
	switch {
	case !up:
		delete(d.rt.claudeDirs.presses, a.TerminalId)
	default:
		if cur.n <= claudeDirTries {
			cur.n++
		}
		d.rt.claudeDirs.presses[a.TerminalId] = cur
	}
	d.rt.claudeDirs.mu.Unlock()
	if !up {
		if claudeDirWaiting(a) {
			// Answered by hand: its SessionStart hook came (or comes) while the agent was marked as waiting, and a
			// resume's does not move it on.
			d.claudeDirsDone(ctx, a)
		}
		return
	}
	reason := ""
	switch {
	case !claudeLaunchAdded(a, dir):
		reason = fmt.Sprintf("%s: Claude asks to add %s, a folder this launch did not add (not answered for it)", claudeDirUnanswered, dir)
	case tries >= claudeDirTries:
		reason = fmt.Sprintf("%s: still up for %s after the daemon's key presses", claudeDirUnanswered, dir)
	}
	if reason != "" {
		if !claudeDirWaiting(a) {
			d.log.Warn("claude add-dir dialog left for a person", "agent", a.Name, "dir", dir, "reason", reason)
			d.claudeDirNeedsInput(ctx, a, reason)
		}
		return
	}
	// ↓ moves the cursor off the "No" option (which exits Claude, or starts it without the folder);
	// Enter answers once it is on "Yes, add it".
	// One key a pass, on what the screen shows: ↓ from "Yes" would wrap to "No".
	key := "\x1b[B"
	if onYes {
		key = "\r"
	}
	if _, err := d.rt.term.API.WriteTerminal(ctx, connect.NewRequest(&termv1.WriteTerminalRequest{Id: a.TerminalId,
		Data: []byte(key)})); err != nil {
		d.log.Warn("claude add-dir dialog", "agent", a.Name, "err", err)
	}
}

// claudeLaunchAdded reports whether the agent's own launch added the folder the dialog names. The screen wraps a long
// path and the dialog's text drops the line breaks, so the two are compared without whitespace.
func claudeLaunchAdded(a *v1.Agent, shown string) bool {
	squash := func(s string) string { return strings.Join(strings.Fields(s), "") }
	want := squash(shown)
	for _, dir := range claude.AddDirs(a.LaunchArgs, a.Worktree) {
		if squash(dir) == want {
			return true
		}
		if real, err := filepath.EvalSymlinks(dir); err == nil && squash(real) == want {
			return true // Claude may show the resolved path of a linked folder
		}
	}
	return false
}

// claudeDirsDone takes an agent whose dialog was answered by hand on to idle, as a fresh session's start does.
func (d *Daemon) claudeDirsDone(ctx context.Context, a *v1.Agent) {
	var idle bool
	err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(a.Id)
		if err != nil || !claudeDirWaiting(cur) || cur.TerminalId != a.TerminalId {
			return err
		}
		tx.Actor = &v1.Actor{Class: ClassOf(cur.Role), Id: cur.Id, Name: cur.Name, RunId: cur.RunId}
		ev := &adapterv1.AgentEvent{Time: timestamppb.New(tx.Now()),
			Kind: &adapterv1.AgentEvent_SessionStarted{SessionStarted: &adapterv1.SessionStarted{Source: "startup"}}}
		if err := d.applyEvents(tx, cur, []*adapterv1.AgentEvent{ev}); err != nil {
			return err
		}
		idle = takesDoorbell(cur.State)
		return nil
	})
	if err == nil && idle {
		d.deliverSoon(a.Id)
	}
}

// clearClaudeDirTerminal forgets the presses given to a terminal that is gone.
func (d *Daemon) clearClaudeDirTerminal(terminalID string) {
	if d == nil || d.rt == nil {
		return
	}
	d.rt.claudeDirs.mu.Lock()
	delete(d.rt.claudeDirs.presses, terminalID)
	d.rt.claudeDirs.mu.Unlock()
}

// claudeDirNeedsInput marks a still-starting agent as waiting for a person at the dialog. The state is checked in the
// write: a dialog answered while the screen was read has let the SessionStart hook move the agent on already.
func (d *Daemon) claudeDirNeedsInput(ctx context.Context, a *v1.Agent, reason string) {
	err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(a.Id)
		if err != nil || cur.State != v1.AgentState_AGENT_STATE_STARTING || cur.TerminalId != a.TerminalId {
			return err
		}
		tx.Actor = &v1.Actor{Class: ClassOf(cur.Role), Id: cur.Id, Name: cur.Name, RunId: cur.RunId}
		return d.applyEvents(tx, cur, []*adapterv1.AgentEvent{{Time: timestamppb.New(tx.Now()),
			Kind: &adapterv1.AgentEvent_NeedsInput{NeedsInput: &adapterv1.NeedsInput{Reason: reason}}}})
	})
	if err != nil && ctx.Err() == nil {
		d.log.Warn("claude add-dir dialog", "agent", a.Name, "err", err)
	}
}
