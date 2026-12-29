package daemon

import (
	"context"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// agentWait is what an agent waits on now, for the apps to word an idle state truthfully (waits.go).
func (d *Daemon) agentWait(ctx context.Context, a *v1.Agent) *v1.AgentWait {
	return d.newWaitReader(ctx, d.store.Read(ctx)).of(a)
}

// messageWait is what the messages between an agent and its parent say it waits on: a wait it declared, an answer to its
// newest question or plan, a report it sent for its current task, else a message. `msgs` is the run's messages when the
// caller has read them already (a list of agents reads them once per run), else nil and read here.
func (d *Daemon) messageWait(ctx context.Context, r store.Reader, a *v1.Agent, msgs []*v1.Message, parents parentFacts) *v1.AgentWait {
	if isCourier(a) {
		if w := d.collectWaitOf(r, a); w != nil {
			// A courier the daemon collects by script waits on the app, with the collection's latest end
			// (webapp_collect.go): shown as a declared wait, so no app change is needed.
			return w
		}
	}
	p := parents.of(r, a.ParentId)
	parent := p.name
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
	w := waitFrom(a, parent, msgs, d.now(), waitMax, unseen, func(wait time.Time) bool { return d.waits.peek(a, wait) }, p.waiting)
	w.FromId = a.ParentId
	return w
}

// parentFacts is what messageWait asks of an agent's parent, by its id: a lead with hundreds of workers is read once for
// an answer about all of them. nil keeps nothing.
type parentFacts map[string]parentFact

type parentFact struct {
	name    string
	waiting map[string]bool // the ids of the messages that wait on it; nil when they can't be read
}

func (f parentFacts) of(r store.Reader, id string) parentFact {
	if id == "" {
		return parentFact{name: "user"}
	}
	if p, ok := f[id]; ok {
		return p
	}
	p := parentFact{name: id}
	if a, err := r.GetAgent(id); err == nil && a != nil {
		p.name = a.Name
	}
	if open, err := r.WaitingIDs(id); err == nil {
		p.waiting = make(map[string]bool, len(open))
		for _, m := range open {
			p.waiting[m] = true
		}
	}
	if f != nil {
		f[id] = p
	}
	return p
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
	w := d.newWaitReader(ctx, r)
	for _, id := range runs {
		agents, err := r.ListAgents(id)
		if err != nil {
			return nil, err
		}
		w.add(id, agents)
		for _, a := range agents {
			if a.Archived {
				continue
			}
			switch d.agentView(a).State {
			case v1.AgentState_AGENT_STATE_STARTING:
				if d.atDialog(ctx, a) {
					out.Waits = append(out.Waits, &v1.AgentWaitRow{AgentId: a.Id, Wait: &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_DIALOG}})
				}
			case v1.AgentState_AGENT_STATE_IDLE:
				out.Waits = append(out.Waits, &v1.AgentWaitRow{AgentId: a.Id, Wait: w.of(a)})
			case v1.AgentState_AGENT_STATE_LIMITED, v1.AgentState_AGENT_STATE_ERROR:
				out.Stops = append(out.Stops, d.agentStop(r, auth.ActorFrom(ctx), a))
			}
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
// only: for Claude the compaction a cold resume, or an approve onto
// another model, does at Claude Code's own idle-compaction size (requestResumeCompaction). A plain agent is the user's
// own conversation: nothing is done to it, so it has none.
func (d *Daemon) contextMarks(r store.Reader, a *v1.Agent, window int64) []*v1.ContextMark {
	if a.Plain || !d.rt.adapters.HasCapability(a.Kind, capContext) {
		return nil
	}
	var marks []*v1.ContextMark
	if d.rt.adapters.HasCapability(a.Kind, capCompactLive) {
		if at := d.claudeIdleCompactAt(a); at > 0 && at < window {
			marks = append(marks, &v1.ContextMark{Tokens: at,
				Label:   "The mesh compacts this conversation when it is resumed after its cache expired, or moved to another model (Claude Code's own idle-compaction size)",
				Setting: "CLAUDE_CODE_IDLE_COMPACT_MIN_TOKENS"})
		}
	}
	slices.SortFunc(marks, func(x, y *v1.ContextMark) int { return int(x.Tokens - y.Tokens) })
	return marks
}
