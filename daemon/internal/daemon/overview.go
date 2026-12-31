package daemon

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The run overview (`GetRunOverview`): one run as the user who comes back to it needs it. Everything in it is read from
// stored state (agents, messages, pull requests the refresher already keeps, held tasks, decisions, events): no GitHub
// call, no transcript read, no read of a screen (the process table is, for a background job). The lead writes
// only what needs judgment (the headline, the decisions).
const (
	overviewReportChars = 160  // characters of a report's first line
	overviewDonePRs     = 30   // merged or closed pull requests listed
	overviewEventLimit  = 5000 // events read after a cursor
)

// overviewAgent is one agent's row: its about line, what it does now, its pull requests and its last report.
func (d *Daemon) overviewAgent(a *v1.Agent, wait *v1.AgentWait, prs []*v1.PullRequest, report *v1.Message, f stageFacts) *v1.OverviewAgent {
	row := &v1.OverviewAgent{AgentId: a.Id, Name: a.Name, Role: a.Role, Kind: a.Kind, State: a.State, About: a.About, Title: a.Title,
		Now: nowText(a, wait), PullRequests: prs, LastActivity: a.LastActivity}
	if d.knownDialog(a) {
		row.Now, wait = atDialogLine, &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_DIALOG}
	}
	if report != nil && (report.Type == v1.MessageType_MESSAGE_TYPE_DONE || report.Type == v1.MessageType_MESSAGE_TYPE_FAILED) {
		row.Report, row.ReportType = firstLineOf(report.Body, overviewReportChars), report.Type
		f.report = report
	}
	f.wait = wait
	f.pr = hasOpenPR(prs)
	row.Stage, row.StageDetail = stageOf(a, f)
	return row
}

// hasOpenPR says whether one of the pull requests is open (or not yet read): the road to a merge is still ahead.
func hasOpenPR(prs []*v1.PullRequest) bool {
	for _, p := range prs {
		if p.State == "open" || p.State == "unknown" {
			return true
		}
	}
	return false
}

// reviewedPR says whether a review round or relay step (not a security review) answered on one of the open pull requests.
func reviewedPR(r store.Reader, prs []*v1.PullRequest) bool {
	for _, p := range prs {
		if p.State != "open" && p.State != "unknown" {
			continue
		}
		asks, err := r.PRAsks(p.Url)
		if err != nil {
			continue
		}
		for _, a := range asks {
			if a.Kind == v1.AskKind_ASK_KIND_REVIEW && !a.Security && answered(a) > 0 {
				return true
			}
		}
	}
	return false
}

// nowText is what an agent does or waits for, as one sentence (the apps' status sentence, from the host's own facts).
func nowText(a *v1.Agent, w *v1.AgentWait) string {
	detail := func(prefix string) string {
		if a.StateDetail == "" {
			return prefix
		}
		return prefix + ": " + a.StateDetail
	}
	switch a.State {
	case v1.AgentState_AGENT_STATE_STARTING:
		return "Starting up"
	case v1.AgentState_AGENT_STATE_WORKING:
		return "Working"
	case v1.AgentState_AGENT_STATE_NEEDS_INPUT:
		return detail("Needs you")
	case v1.AgentState_AGENT_STATE_IDLE:
		return waitText(w)
	case v1.AgentState_AGENT_STATE_LIMITED:
		if isLocalModel(a.Model) {
			return detail("Waits for its local model")
		}
		return detail("Hit a usage limit")
	case v1.AgentState_AGENT_STATE_ERROR:
		return detail("Its last turn ended in an error")
	case v1.AgentState_AGENT_STATE_UNKNOWN:
		return "Quiet for a while: state unknown"
	case v1.AgentState_AGENT_STATE_EXITED:
		if a.ExitCode == 0 && (a.StateDetail == "" || a.StateDetail == "exited") {
			return "Finished"
		}
		if a.StateDetail == "lost" || a.ExitCode < 0 {
			return "Lost: its terminal is gone"
		}
		return fmt.Sprintf("Exited with code %d", a.ExitCode)
	case v1.AgentState_AGENT_STATE_RETIRED:
		return "Retired"
	}
	return ""
}

// waitText is what an idle agent waits on, as a sentence.
func waitText(w *v1.AgentWait) string {
	about := func(text string) string {
		if w.Detail == "" {
			return text
		}
		return text + ": " + w.Detail
	}
	switch w.GetKind() {
	case v1.AgentWaitKind_AGENT_WAIT_KIND_BACKGROUND:
		return about("Waiting on its background job")
	case v1.AgentWaitKind_AGENT_WAIT_KIND_DIALOG:
		return atDialogLine
	case v1.AgentWaitKind_AGENT_WAIT_KIND_CONTINUING:
		return "Goes on in a moment"
	case v1.AgentWaitKind_AGENT_WAIT_KIND_SUBAGENT:
		return "Waiting on its subagent"
	case v1.AgentWaitKind_AGENT_WAIT_KIND_DECLARED:
		return about("Waiting")
	case v1.AgentWaitKind_AGENT_WAIT_KIND_ANSWER:
		return "Asked " + orDefault(w.From, "its parent") + ", waiting for the answer"
	case v1.AgentWaitKind_AGENT_WAIT_KIND_ASK:
		return about("Waiting for an answer")
	case v1.AgentWaitKind_AGENT_WAIT_KIND_QUEUED:
		return about("Waiting in a queue")
	case v1.AgentWaitKind_AGENT_WAIT_KIND_AGENTS:
		if w.Count == 1 {
			return "Waiting on " + orDefault(w.From, "1 agent")
		}
		return fmt.Sprintf("Waiting on %d agents", w.Count)
	case v1.AgentWaitKind_AGENT_WAIT_KIND_NEXT_TASK:
		return about("Next task queued")
	case v1.AgentWaitKind_AGENT_WAIT_KIND_NO_REPORT:
		return "No report yet"
	case v1.AgentWaitKind_AGENT_WAIT_KIND_PROMISE:
		return "Waiting on " + orDefault(w.From, "another agent") + ": " + w.Detail
	case v1.AgentWaitKind_AGENT_WAIT_KIND_REPORTED:
		return "Reported to " + orDefault(w.From, "its parent") + ", nothing owed"
	}
	return "Idle"
}

// givenUpText says what a given-up doorbell leaves: unread mail nobody announced, and when it is rung again.
func givenUpText(g givenUpInfo, now time.Time) string {
	s := fmt.Sprintf("a doorbell for %d unread message(s) was given up after %d tries", g.messages, g.tries)
	switch {
	case g.again.IsZero():
		return s + "; rung again only if the agent moves"
	case g.again.After(now):
		in := "in under a minute"
		if m := int(g.again.Sub(now).Round(time.Minute) / time.Minute); m >= 1 {
			in = fmt.Sprintf("in %d min", m)
		}
		if g.onEmpty {
			in = "when its box reads empty, or " + in
		}
		return s + "; rung again " + in
	}
	return s + "; rung again at the next pass"
}

// inTrouble says whether an agent's state asks the user to look: it failed, was lost, hit a usage limit or ended a turn
// in an error. (A pull request with failing checks shows in `open_prs`.)
func inTrouble(a *v1.Agent) bool {
	switch a.State {
	case v1.AgentState_AGENT_STATE_LIMITED, v1.AgentState_AGENT_STATE_ERROR, v1.AgentState_AGENT_STATE_UNKNOWN:
		return true
	case v1.AgentState_AGENT_STATE_EXITED:
		return a.ExitCode != 0 || a.StateDetail == "lost"
	}
	return false
}

// matters says whether an event is one of the few the overview counts as something that happened: an agent started, a
// pull request changed state, a plan, question, done or failed.
func matters(ev *v1.Event) bool {
	switch p := ev.Payload.(type) {
	case *v1.Event_AgentSpawned:
		return !p.AgentSpawned.GetAgent().GetPeer()
	case *v1.Event_PullRequestChanged:
		return p.PullRequestChanged.GetPullRequest().GetState() != p.PullRequestChanged.GetFromState()
	case *v1.Event_MessageSent:
		switch p.MessageSent.GetMessage().GetType() {
		case v1.MessageType_MESSAGE_TYPE_PLAN, v1.MessageType_MESSAGE_TYPE_QUESTION,
			v1.MessageType_MESSAGE_TYPE_DONE, v1.MessageType_MESSAGE_TYPE_FAILED:
			return true
		}
	}
	return false
}

// GetRunOverview builds the overview of one run (see the constants above for what it reads).
func (d *Daemon) GetRunOverview(ctx context.Context, req *connect.Request[v1.GetRunOverviewRequest]) (*connect.Response[v1.GetRunOverviewResponse], error) {
	actor := auth.ActorFrom(ctx)
	runID, err := scopedRun(actor, req.Msg.RunId)
	if err != nil {
		return nil, err
	}
	if runID == "" {
		return nil, invalid("name the run (run_id)")
	}
	r := d.store.Read(ctx)
	run, err := r.GetRun(runID)
	if err != nil {
		return nil, notFound("no run %q", runID)
	}
	agents, err := r.ListAgents(runID)
	if err != nil {
		return nil, err
	}
	for i, a := range agents {
		agents[i] = d.agentView(a)
	}
	leadFirst(agents)
	byID := map[string]*v1.Agent{}
	for _, a := range agents {
		byID[a.Id] = a
	}
	msgs, err := r.RunMessages(runID, "", -1) // once for every agent's last report and wait
	if err != nil {
		return nil, err
	}
	reports := lastReports(msgs)
	waits := d.newWaitReader(ctx, r)
	waits.still = true
	waits.msgs[runID] = msgs
	now := d.now()
	seq, err := r.LastSeq()
	if err != nil {
		return nil, err
	}
	out := &v1.RunOverview{RunId: run.Id, Title: run.Title, Status: run.Status, Seq: seq, Headline: run.Headline, HeadlineAt: run.HeadlineAt}

	w, err := d.ListWaiting(ctx, connect.NewRequest(&v1.ListWaitingRequest{RunId: runID}))
	if err != nil {
		return nil, err
	}
	out.NeedsYou = w.Msg.Waiting
	userWaits := map[string]*v1.Waiting{}
	for _, nw := range w.Msg.Waiting {
		if nw.ForUser && nw.Kind != v1.WaitingKind_WAITING_KIND_PR && nw.Kind != v1.WaitingKind_WAITING_KIND_HAND_OVER && userWaits[nw.AgentId] == nil {
			userWaits[nw.AgentId] = nw
		}
	}
	reviewers := map[string][]*v1.Agent{} // the live reviewers and askers, by the agent they work for
	for _, ra := range agents {
		if (ra.Role == v1.AgentRole_AGENT_ROLE_REVIEWER || ra.Role == v1.AgentRole_AGENT_ROLE_ASKER || ra.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER) && ra.ParentId != "" &&
			ra.State != v1.AgentState_AGENT_STATE_EXITED && ra.State != v1.AgentState_AGENT_STATE_RETIRED && ra.State != v1.AgentState_AGENT_STATE_IDLE {
			reviewers[ra.ParentId] = append(reviewers[ra.ParentId], ra)
		}
	}

	for _, a := range agents {
		prs, err := r.AgentPRs(a.Id)
		if err != nil {
			return nil, err
		}
		wait := d.messageWait(ctx, r, a, msgs, waits.parents)
		if a.State == v1.AgentState_AGENT_STATE_IDLE {
			wait = waits.of(a)
		}
		row := d.overviewAgent(a, wait, prs, reports[a.Id], stageFacts{user: userWaits[a.Id], reviewers: reviewers[a.Id]})
		given, doorbellGivenUp := d.givenUpOf(a)
		if doorbellGivenUp {
			if row.Now != "" {
				row.Now += ": "
			}
			row.Now += givenUpText(given, now)
		}
		row.Reviewed = reviewedPR(r, prs)
		for _, p := range prs {
			op := &v1.OverviewPR{PullRequest: p, AgentName: a.Name, About: a.About}
			switch p.State {
			case "merged", "closed":
				out.DonePrs = append(out.DonePrs, op)
			default:
				out.OpenPrs = append(out.OpenPrs, op)
			}
		}
		switch {
		case a.State == v1.AgentState_AGENT_STATE_RETIRED || a.State == v1.AgentState_AGENT_STATE_EXITED && !inTrouble(a):
			// Over: what it did shows in the pull requests and reports below.
		case inTrouble(a), doorbellGivenUp:
			out.Trouble = append(out.Trouble, row)
		case a.Peer && a.State == v1.AgentState_AGENT_STATE_IDLE:
			// A peer's asker between asks is standing by, not part of the run's work.
		case a.State == v1.AgentState_AGENT_STATE_IDLE:
			row.Wait = wait
			out.Idle = append(out.Idle, row)
		default:
			out.Working = append(out.Working, row)
		}
		if a.Role == v1.AgentRole_AGENT_ROLE_WORKER && len(prs) == 0 && row.ReportType == v1.MessageType_MESSAGE_TYPE_DONE {
			out.DoneReports = append(out.DoneReports, row)
		}
	}
	sort.SliceStable(out.DonePrs, func(i, j int) bool {
		return out.DonePrs[i].PullRequest.CheckedAt.AsTime().After(out.DonePrs[j].PullRequest.CheckedAt.AsTime())
	})
	if len(out.DonePrs) > overviewDonePRs {
		out.DonePrs = out.DonePrs[:overviewDonePRs]
	}
	if out.Backlog, err = r.BacklogItems(runID); err != nil {
		return nil, err
	}
	if out.Held, err = r.HeldTasks(runID); err != nil {
		return nil, err
	}
	if out.Decisions, err = r.Decisions(runID, overviewDecide); err != nil {
		return nil, err
	}
	if ps, err := r.OpenPromises(); err != nil {
		return nil, err
	} else {
		for _, p := range ps {
			if p.WaiterRunId == runID || p.PromiserRunId == runID {
				out.Promises = append(out.Promises, p)
			}
		}
	}
	if run.HeadlineSeq > 0 {
		if out.EventsSinceHeadline, err = d.sinceHeadline(r, run); err != nil {
			return nil, err
		}
	}
	if since := req.Msg.SinceSeq; since > 0 {
		out.Since = &v1.OverviewSince{}
		if err := eachEventAfter(r, since, runID, func(ev *v1.Event) {
			switch p := ev.Payload.(type) {
			case *v1.Event_AgentSpawned:
				if !p.AgentSpawned.GetAgent().GetPeer() {
					out.Since.Started++
				}
			case *v1.Event_PullRequestChanged:
				if pr := p.PullRequestChanged.GetPullRequest(); pr.GetState() != p.PullRequestChanged.GetFromState() {
					switch pr.GetState() {
					case "merged":
						out.Since.Merged++
					case "closed":
						out.Since.Closed++
					}
				}
			case *v1.Event_MessageSent:
				switch p.MessageSent.GetMessage().GetType() {
				case v1.MessageType_MESSAGE_TYPE_DONE:
					out.Since.Done++
				case v1.MessageType_MESSAGE_TYPE_FAILED:
					out.Since.Failed++
				}
			}
		}); err != nil {
			return nil, err
		}
	}
	if viewer := d.restrictedViewer(ctx, actor); viewer != "" {
		withholdFromViewer(out, viewer)
	}
	return connect.NewResponse(&v1.GetRunOverviewResponse{Overview: out}), nil
}

// withholdFromViewer cuts an overview to what an asker or a reviewer may read (restrictedViewer): the run's shape
// (agents, states, stages, pull requests) and its own text, never another agent's plan, question, report or wait,
// the headline written from them, a held task, the backlog or the lead's decisions (ListWaiting, ListHeldTasks,
// ListBacklog and ListMessages are the root's and the user's devices', not theirs).
func withholdFromViewer(out *v1.RunOverview, viewer string) {
	var waits []*v1.Waiting
	for _, w := range out.NeedsYou {
		if w.AgentId == viewer {
			waits = append(waits, w)
		}
	}
	out.NeedsYou = waits
	out.Backlog, out.Held, out.Decisions = nil, nil, nil
	out.Headline = "" // written from the run's messages
	var kept []*v1.Promise
	for _, p := range out.Promises {
		if p.WaiterId == viewer || p.PromiserId == viewer {
			kept = append(kept, p)
		}
	}
	out.Promises = kept
	for _, rows := range [][]*v1.OverviewAgent{out.Working, out.Idle, out.Trouble, out.DoneReports} {
		for _, row := range rows {
			if row.AgentId != viewer {
				row.Report, row.Now, row.StageDetail, row.Wait = "", "", "", nil
			}
		}
	}
}

// headlineCount is how many events that matter a run had since its headline, up to an event: the log only grows, so the
// next count reads what came after it.
type headlineCount struct {
	headline, upTo, deletes int64
	n                       int32
}

// sinceHeadline counts the run's events that matter since its headline was written. The apps ask at every change of a run,
// and a headline may be thousands of events old.
func (d *Daemon) sinceHeadline(r store.Reader, run *v1.Run) (int32, error) {
	c := headlineCount{headline: run.HeadlineSeq, upTo: run.HeadlineSeq, deletes: d.store.EventDeletes()}
	if v, ok := d.headlines.Load(run.Id); ok {
		if had := v.(headlineCount); had.headline == c.headline && had.deletes == c.deletes {
			c = had
		}
	}
	if err := eachEventAfter(r, c.upTo, run.Id, func(ev *v1.Event) {
		if matters(ev) {
			c.n++
		}
		c.upTo = ev.Seq
	}); err != nil {
		return 0, err
	}
	d.headlines.Store(run.Id, c)
	return c.n, nil
}

// eachEventAfter calls fn for every event of the run (every run's with no runID) after seq, a page at a time: a busy run
// holds more events than one page, a count of what happened since must not stop at the first, and the whole log decoded at
// once takes several times its size in memory.
func eachEventAfter(r store.Reader, seq int64, runID string, fn func(*v1.Event)) error {
	for {
		evs, err := r.EventsAfter(seq, runID, overviewEventLimit)
		if err != nil {
			return err
		}
		for _, ev := range evs {
			if runID == "" || ev.RunId == runID {
				fn(ev)
			}
			seq = ev.Seq
		}
		if len(evs) < overviewEventLimit {
			return nil
		}
	}
}

// lastReports is each agent's newest report to its parent (plan, question, done or failed) since the last task or answer
// it got, read in one pass over the run's messages.
func lastReports(msgs []*v1.Message) map[string]*v1.Message {
	out := map[string]*v1.Message{}
	for _, m := range msgs {
		if foreignMsg(m) {
			continue // another run's message is data: it clears no report of this run's agents
		}
		if (m.Type == v1.MessageType_MESSAGE_TYPE_TASK || m.Type == v1.MessageType_MESSAGE_TYPE_ANSWER) && m.ToId != "" {
			delete(out, m.ToId)
		}
		if id := m.From.GetId(); id != "" && isReport(m.Type) {
			out[id] = m
		}
	}
	return out
}

// overviewBrief is the part of a lead's brief that the overview adds: the headline with its age, and the decisions.
func (d *Daemon) overviewBrief(r store.Reader, run *v1.Run) []string {
	var out []string
	if run.Headline != "" {
		age := ago(d.now().Sub(run.HeadlineAt.AsTime()))
		stale := ""
		if run.HeadlineSeq > 0 {
			if n, err := d.sinceHeadline(r, run); err == nil && n > 0 {
				stale = fmt.Sprintf(", %d things happened since: update it with `mesh headline`", n)
			}
		}
		out = append(out, fmt.Sprintf("headline (what the user reads first; written %s ago%s): %s", age, stale, strings.ReplaceAll(run.Headline, "\n", " / ")))
	} else {
		out = append(out, "headline: none yet. The user reads it first when they come back: `mesh headline --text \"<where the run is; what comes next>\"` at each phase boundary.")
	}
	if (run.TitleSource == "auto" || run.TitleSource == "" && unnamed(run.Title)) && !run.Setup {
		out = append(out, "title: none yet (it names this run in the user's list of leads): add `--title \"<what the conversation is about, 3 to 6 words>\"` to your next `mesh headline`.")
	}
	if decs, err := r.Decisions(run.Id, overviewDecide); err == nil && len(decs) > 0 {
		out = append(out, "decisions you recorded for the user (`mesh decision`; newest first):")
		for _, dec := range decs {
			out = append(out, fmt.Sprintf("- %s: %s", dec.At.AsTime().UTC().Format("01-02 15:04Z"), strings.ReplaceAll(dec.Text, "\n", " / ")))
		}
	}
	return out
}
