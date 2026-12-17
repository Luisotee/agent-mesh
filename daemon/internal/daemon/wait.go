package daemon

import (
	"context"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// agentWait is what an agent waits on now, for the apps to word an idle state truthfully: "waiting for a message" is only
// one of six things. First match wins: a background command it started, a dialog on its screen (Claude only, `atDialog`),
// a wait it declared, an answer to its newest question or plan, a report it sent for its current task, else a message.
// The apps poll it, so the read of the process table is shared (`shownBackgroundCommand`).
func (d *Daemon) agentWait(ctx context.Context, a *v1.Agent) *v1.AgentWait {
	if cmd, ok := d.shownBackgroundCommand(ctx, a); ok {
		return &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_BACKGROUND, Detail: cmd}
	}
	if d.atDialog(ctx, a) {
		return &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_DIALOG}
	}
	return d.messageWait(ctx, d.store.Read(ctx), a, nil)
}

// messageWait is agentWait past the background command: what the run's messages say it waits on. `msgs` is the run's
// messages when the caller has read them already (a list of agents reads them once per run), else nil and read here.
func (d *Daemon) messageWait(ctx context.Context, r store.Reader, a *v1.Agent, msgs []*v1.Message) *v1.AgentWait {
	parent := "user"
	if a.ParentId != "" {
		parent = a.ParentId
		if p, err := r.GetAgent(a.ParentId); err == nil && p != nil {
			parent = p.Name
		}
	}
	if msgs == nil {
		var err error
		if msgs, err = r.RunMessages(a.RunId, "", -1); err != nil {
			return &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_MESSAGE, From: parent}
		}
	}
	var waitMax, unseen time.Duration
	if v, err := d.Setting(r, "accountability.wait_max"); err == nil {
		waitMax = time.Duration(v.(float64) * float64(time.Second))
	}
	if v, err := d.Setting(r, "accountability.wait_unseen"); err == nil {
		unseen = time.Duration(v.(float64) * float64(time.Second))
	}
	var waiting map[string]bool
	if a.ParentId != "" {
		if open, err := r.Waiting(a.ParentId); err == nil {
			waiting = make(map[string]bool, len(open))
			for _, m := range open {
				waiting[m.Id] = true
			}
		}
	}
	return waitFrom(a, parent, msgs, d.now(), waitMax, unseen, func(wait time.Time) bool { return d.waits.peek(a, wait) }, waiting)
}

// ListAgentWaits says what each idle agent waits on, for the apps to word and count them without asking per agent; and
// which starting agent is stopped at a dialog.
func (d *Daemon) ListAgentWaits(ctx context.Context, req *connect.Request[v1.ListAgentWaitsRequest]) (*connect.Response[v1.ListAgentWaitsResponse], error) {
	runID, err := scopedReadRun(auth.ActorFrom(ctx), req.Msg.RunId)
	if err != nil {
		return nil, err
	}
	r := d.store.Read(ctx)
	var runs []string
	if runID != "" {
		runs = []string{runID}
	} else {
		open, err := r.ListRuns(false)
		if err != nil {
			return nil, err
		}
		for _, run := range open {
			runs = append(runs, run.Id)
		}
	}
	out := &v1.ListAgentWaitsResponse{}
	for _, id := range runs {
		agents, err := r.ListAgents(id)
		if err != nil {
			return nil, err
		}
		var msgs []*v1.Message
		for _, a := range agents {
			if a.Archived {
				continue
			}
			state := d.agentView(a).State
			if state != v1.AgentState_AGENT_STATE_IDLE && state != v1.AgentState_AGENT_STATE_STARTING {
				continue
			}
			if state == v1.AgentState_AGENT_STATE_STARTING {
				if d.atDialog(ctx, a) {
					out.Waits = append(out.Waits, &v1.AgentWaitRow{AgentId: a.Id, Wait: &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_DIALOG}})
				}
				continue
			}
			if cmd, bg := d.shownBackgroundCommand(ctx, a); bg {
				out.Waits = append(out.Waits, &v1.AgentWaitRow{AgentId: a.Id, Wait: &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_BACKGROUND, Detail: cmd}})
				continue
			}
			if d.atDialog(ctx, a) {
				out.Waits = append(out.Waits, &v1.AgentWaitRow{AgentId: a.Id, Wait: &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_DIALOG}})
				continue
			}
			if msgs == nil {
				// A run whose messages cannot be read words its agents as waiting for a message (as `agentWait` does),
				// and does not fail the list for the other runs. An empty read stays non-nil: not read again per agent.
				if msgs, err = r.RunMessages(id, "", -1); err != nil {
					d.log.Debug("reading a run's messages for the agent waits", "run", id, "err", err)
				}
				if msgs == nil {
					msgs = []*v1.Message{}
				}
			}
			w := d.messageWait(ctx, r, a, msgs)
			out.Waits = append(out.Waits, &v1.AgentWaitRow{AgentId: a.Id, Wait: w})
		}
	}
	return connect.NewResponse(out), nil
}

// waitFrom reads the wait off the run's messages: the newest one that settles it, scanning from the end. A task or an
// answer to the agent ends every wait before it; a message of the agent to its parent starts the one it names. A
// declared wait ends as the accountability check ends it (`reportOwed`): at its own deadline, never later than waitMax
// (`accountability.wait_max`, 0 is unknown) from its start, one with no deadline of its own at `unseen`
// (`accountability.wait_unseen`, 0 is off) when nothing the daemon can see would wake the agent (agentWait has found
// no background command by then), and when the agent woke from it (`woke`, told the wait's start). `waiting` is the
// set of message ids still in the `waiting` table for its parent (nil when unknown: every plan and question counts as
// open): a handed-over plan there is closed, so the scan goes on to what settled the wait before it.
func waitFrom(a *v1.Agent, parent string, msgs []*v1.Message, now time.Time, waitMax, unseen time.Duration, woke func(wait time.Time) bool, waiting map[string]bool) *v1.AgentWait {
	closedReport := false // a closed plan/question was seen; older done/failed/wait before it no longer name the live wait
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if foreignMsg(m) {
			continue // another run's message is data: it ends no wait of this run
		}
		switch {
		case m.ToId == a.Id && (m.Type == v1.MessageType_MESSAGE_TYPE_TASK || m.Type == v1.MessageType_MESSAGE_TYPE_ANSWER):
			// What it was told last: nothing it sent before this is still open.
			return &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_MESSAGE, From: parent}
		case m.From.GetId() != a.Id || m.ToId != a.ParentId:
			continue
		case (m.Type == v1.MessageType_MESSAGE_TYPE_QUESTION || m.Type == v1.MessageType_MESSAGE_TYPE_PLAN) &&
			waiting != nil && !waiting[m.Id]:
			closedReport = true // handed over or otherwise closed: keep scanning for an older open wait
			continue
		case m.Type == v1.MessageType_MESSAGE_TYPE_WAIT && (closedReport || waitOver(m, now, waitMax, unseen, woke)):
			return &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_MESSAGE, From: parent}
		case m.Type == v1.MessageType_MESSAGE_TYPE_WAIT:
			return &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_DECLARED, Detail: statusLine(m.Body), From: parent, Until: m.WaitUntil}
		case (m.Type == v1.MessageType_MESSAGE_TYPE_QUESTION || m.Type == v1.MessageType_MESSAGE_TYPE_PLAN) &&
			(waiting == nil || waiting[m.Id]):
			return &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_ANSWER, Detail: statusLine(m.Body), From: parent}
		case m.Type == v1.MessageType_MESSAGE_TYPE_DONE || m.Type == v1.MessageType_MESSAGE_TYPE_FAILED:
			if closedReport {
				return &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_MESSAGE, From: parent}
			}
			return &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_REPORTED, From: parent}
		}
	}
	return &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_MESSAGE, From: parent}
}

// waitOver says whether a declared wait has ended: its deadline passed, or waitMax since it was declared, or (with no
// deadline, and nothing visible to wake the agent) `unseen` since, or the agent woke.
func waitOver(m *v1.Message, now time.Time, waitMax, unseen time.Duration, woke func(wait time.Time) bool) bool {
	start := m.CreatedAt.AsTime()
	if m.WaitUntil != nil && !m.WaitUntil.AsTime().After(now) {
		return true
	}
	if waitMax > 0 && !now.Before(start.Add(waitMax)) {
		return true
	}
	if m.WaitUntil == nil && unseen > 0 && (waitMax == 0 || unseen < waitMax) && !now.Before(start.Add(unseen)) {
		return true
	}
	return woke != nil && woke(start)
}

// statusLine is a message body's first non-empty line, cut at 140 characters: what a status sentence can hold.
func statusLine(body string) string {
	for _, l := range strings.Split(body, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			if r := []rune(l); len(r) > 140 {
				return string(r[:139]) + "…"
			}
			return l
		}
	}
	return ""
}

// contextMarks are the points of the context meter where the daemon acts on this agent, lowest first and below the window
// only: a lead's reset (when it resets by itself), the compaction a resume does (Claude's once its cache expired,
// `compact.claude_cold`; agy's at `compact.agy`; twice as late for a read-only task), and a planner's compaction when
// approved onto another model. A plain agent is the user's own conversation: nothing is done to it, so it has none.
func (d *Daemon) contextMarks(r store.Reader, a *v1.Agent, window int64) []*v1.ContextMark {
	if a.Plain || !d.rt.adapters.HasCapability(a.Kind, capContext) {
		return nil
	}
	var marks []*v1.ContextMark
	mark := func(key string, scale int64, label string) {
		if at, err := d.settingInt(r, key); err == nil && at > 0 && int64(at)*scale < window {
			marks = append(marks, &v1.ContextMark{Tokens: int64(at) * scale, Label: label, Setting: key})
		}
	}
	// The resume threshold of its CLI (`requestResumeCompaction`): none for one the mesh doesn't compact (OpenCode).
	resumeKey, resumeLabel := "", ""
	switch {
	case d.rt.adapters.HasCapability(a.Kind, capCompactLive):
		resumeKey, resumeLabel = "compact.claude_cold", "The mesh compacts this conversation when it is resumed after its cache expired"
	case d.rt.adapters.HasCapability(a.Kind, capCompactHeadless) && a.Kind != opencode.Kind:
		resumeKey, resumeLabel = "compact.agy", "The mesh compacts this conversation when it is resumed"
	}
	resume := func(scale int64, label string) {
		if resumeKey != "" {
			mark(resumeKey, scale, label)
		}
	}
	switch {
	case a.Role == v1.AgentRole_AGENT_ROLE_ROOT:
		if auto, _ := d.Setting(r, "root_reset.auto"); auto == true {
			mark("root_reset.at", 1, "The mesh resets this lead")
		}
		resume(1, resumeLabel)
	case a.Role == v1.AgentRole_AGENT_ROLE_WORKER && !a.Peer:
		resume(1, resumeLabel)
		// A read-only task resumes it at twice the size (`requestResumeCompaction`), as an asker is.
		resume(2, resumeLabel+" for a read-only task")
	case adapter.ReadOnly(a.Role) && !a.Peer:
		resume(2, resumeLabel) // read-only agents: twice the size
	default: // a peer
		resume(1, resumeLabel)
	}
	// A plan waiting for approval is compacted when it is approved onto another model, whatever the agent's role.
	if a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING && d.rt.adapters.HasCapability(a.Kind, capCompactLive) {
		mark("compact.approve_switch", 1, "The mesh compacts this plan when it is approved onto another model")
	}
	slices.SortFunc(marks, func(x, y *v1.ContextMark) int { return int(x.Tokens - y.Tokens) })
	return marks
}
