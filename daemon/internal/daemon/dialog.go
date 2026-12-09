package daemon

import (
	"context"
	"time"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
)

// atDialogLine is the status line of an agent stopped at a dialog.
const atDialogLine = "At a dialog in its terminal"

const (
	// dialogAfter is how long an idle agent's screen shows no input box before it counts as a dialog: one reading may
	// be a redraw between turns.
	dialogAfter = 3 * time.Second
	// dialogStarting is the same for an agent still starting, whose CLI may only be slow to draw.
	dialogStarting = 20 * time.Second
	// dialogStale is how old the last reading may be to still count with the next: older ones say nothing about the
	// time between.
	dialogStale = time.Minute
)

// boxlessScreen is what the readings of one terminal's input box said last (runtime.boxless, under mu).
type boxlessScreen struct {
	since time.Time // the first of the readings in a row that found no box; zero when the last one found one or couldn't tell
	at    time.Time // the last reading
}

// atDialog says whether a Claude agent that should have an input box (idle, or starting) has none on its screen: a
// start-up dialog, a login or a picker that only its terminal can answer. The apps poll it, so a reading is reused for
// waitReadTTL. Claude only: another CLI's idle screen the box reader doesn't know would read as a dialog for ever.
// A screen that can't be told is never one.
func (d *Daemon) atDialog(ctx context.Context, a *v1.Agent) bool {
	state := d.agentView(a).State
	idle := state == v1.AgentState_AGENT_STATE_IDLE
	if a.Kind != claude.Kind || (!idle && state != v1.AgentState_AGENT_STATE_STARTING) || a.TerminalId == "" || d.rt.term == nil {
		return false
	}
	need := dialogStarting
	if idle {
		need = dialogAfter
	}
	now := d.now()
	d.rt.mu.Lock()
	s := d.rt.boxless[a.TerminalId]
	d.rt.mu.Unlock()
	if now.Sub(s.at) >= waitReadTTL {
		if snap, ok := d.recentProcs(ctx); !ok || snap.pids[a.TerminalId] <= 0 {
			return false
		}
		box := d.readInputBox(ctx, a, "")
		switch {
		case box.GetBox() != adapterv1.InputBox_INPUT_BOX_NONE:
			s.since = time.Time{}
		case s.since.IsZero() || now.Sub(s.at) > dialogStale:
			s.since = now
		}
		s.at = now
		d.rt.mu.Lock()
		d.rt.boxless[a.TerminalId] = s
		d.rt.mu.Unlock()
	}
	return s.lasted(need)
}

// knownDialog is atDialog's last answer, read from memory only (the run overview reads no terminal).
func (d *Daemon) knownDialog(a *v1.Agent) bool {
	d.rt.mu.Lock()
	s := d.rt.boxless[a.TerminalId]
	d.rt.mu.Unlock()
	switch a.State {
	case v1.AgentState_AGENT_STATE_IDLE:
		return d.now().Sub(s.at) <= dialogStale && s.lasted(dialogAfter)
	case v1.AgentState_AGENT_STATE_STARTING:
		return d.now().Sub(s.at) <= dialogStale && s.lasted(dialogStarting)
	}
	return false
}

func (s boxlessScreen) lasted(need time.Duration) bool {
	return !s.since.IsZero() && s.at.Sub(s.since) >= need
}
