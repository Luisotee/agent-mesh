package daemon

// A worker that loops, or works long without progress: WORKING, so nothing nudges or alerts it, but reading the
// same things again and again (a loop), or making many tool calls with no edit, commit or message (no progress).
// A loop moves the agent at once to the next usable model on its ranking: in its own conversation on the same CLI,
// else a successor on the other CLI from a commit of its work. Each entry is left once and at most stuckMovesMax
// times, then its lead is alerted. No progress first sends a checkpoint; if the next window passes the same way an
// alert goes to its parent/lead, who judges from the transcript and moves it with `mesh switch` (meshd does not move
// or retire it), and a lead is reported to the user. All of it is judged from the store, git and the transcript, so
// it holds across a restart and for every CLI whose conversation the daemon reads.

import (
	"context"
	"errors"
	"fmt"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"github.com/Luisotee/agent-mesh/daemon/internal/transcript"
)

const (
	// stuckWhy marks the reopen that moves a looping agent: unlike any other, it stops a turn in progress.
	stuckWhy = "stuck"
	// stuckMark starts the daemon's line about a loop; stuckLeft names the entry it was moved off.
	stuckMark = "[mesh stuck]"
	stuckLeft = stuckMark + " left "
	// checkpointMark starts the daemon's checkpoint line for a working agent with no progress; it is a [mesh ...]
	// line, so it resets the episode it was sent in.
	checkpointMark = "[mesh checkpoint]"
	// checkpointReopenReason is the reason on the same-model reopen noticeInTurn keeps for a CLI with no busy
	// channel (Copilot): the reopen is part of the checkpoint, so the episode still starts at the checkpoint message.
	checkpointReopenReason = "automatic: no progress checkpoint"

	stuckEvery       = time.Minute
	stuckMinCalls    = 30
	stuckRepeatShare = 0.7
	stuckMovesMax    = 3
	// stuckUntimed is how many calls are judged where the CLI's record gives no times.
	stuckUntimed    = 60
	stuckPages      = 8
	stuckPage       = 1 << 20
	stuckWords      = 2000
	stuckListed     = 20              // untracked files named at most
	stuckCommitWait = 5 * time.Minute // for the WIP commit and the repo's hooks
)

// loopRead is what a working agent's recent tool calls show.
type loopRead struct {
	calls, distinct int
	top             []string // the most repeated calls, most first
	why             string   // "" for a loop; otherwise the cause (no progress since the checkpoint)
}

func (l loopRead) String() string {
	if l.why != "" {
		return fmt.Sprintf("%d tool calls, %d different, %s", l.calls, l.distinct, l.why)
	}
	return fmt.Sprintf("%d tool calls, only %d different", l.calls, l.distinct)
}

// loopWhat is how texts name the episode: looping for repeated calls, making no progress after a checkpoint.
func loopWhat(l loopRead) string {
	if l.why != "" {
		return "making no progress"
	}
	return "looping"
}

// stuckPick is the chain entry a looping agent moves to.
type stuckPick struct{ kind, model, effort, account string }

// stuckCandidate is an agent the pass judges: a worker (a planner included), an asker, a researcher or a lead of
// this host, working in a conversation the daemon can read, with no reopen on its way.
func (d *Daemon) stuckCandidate(a *v1.Agent) bool {
	switch a.Role {
	case v1.AgentRole_AGENT_ROLE_WORKER, v1.AgentRole_AGENT_ROLE_ROOT,
		v1.AgentRole_AGENT_ROLE_ASKER, v1.AgentRole_AGENT_ROLE_RESEARCHER:
	default:
		return false
	}
	return a.State == v1.AgentState_AGENT_STATE_WORKING && a.RemoteId == "" && !a.Bridge && !a.Plain && !isAdopted(a) &&
		a.SessionId != "" && a.PendingReopen == nil && d.rt.adapters.HasCapability(a.Kind, transcript.Cap)
}

// limitedCandidate is a worker the usage-limit pass moves on: at its limit (LIMITED, or retired there until its reset),
// on this host, not a peer's, a bridge's or an adopted agent (the same kinds of agent a stuck move leaves alone).
func limitedCandidate(a *v1.Agent) bool {
	return a.Role == v1.AgentRole_AGENT_ROLE_WORKER && courierAtLimit(a) && a.RemoteId == "" &&
		!a.Bridge && !a.Plain && !isAdopted(a) && a.PendingReopen == nil
}

// limitReport is what a successor moved off a usage limit is told about its predecessor.
func limitReport(a *v1.Agent) string {
	return fmt.Sprintf("meshd moved you here because %s %s on %s and no other model of its own CLI was "+
		"usable. Don't redo what its commits and last words show it did: carry on from there.", a.Name, agentHit(a), orDefaultModel(a.Model))
}

// collectedMember reports whether the agent is a pending member of an open collected ask: those keep their own soft
// and hard deadlines and settle in collect.go, not here.
func (d *Daemon) collectedMember(r store.Reader, a *v1.Agent) bool {
	asks, err := r.OpenAsks()
	if err != nil {
		return false
	}
	for _, k := range asks {
		if !k.Collected {
			continue
		}
		for _, m := range k.Members {
			if m.AgentId == a.Id && m.Status == v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING {
				return true
			}
		}
	}
	return false
}

// stuckPass moves each looping or stalled worker on, checkpoints an agent that works without progress, and reports
// a lead and a read-only agent that do the same.
func (d *Daemon) stuckPass(ctx context.Context) {
	r := d.store.Read(ctx).WithMessageCache()
	v, err := d.Setting(r, "accountability.stuck_after")
	if err != nil {
		return
	}
	after := time.Duration(v.(float64) * float64(time.Second))
	pv, err := d.Setting(r, "accountability.progress_after")
	if err != nil {
		return
	}
	pAfter := time.Duration(pv.(float64) * float64(time.Second))
	cv, err := d.Setting(r, "accountability.progress_calls")
	if err != nil {
		return
	}
	pCalls, _ := cv.(float64)
	mv, err := d.Setting(r, "accountability.compactions_max")
	if err != nil {
		return
	}
	maxCompactions, _ := mv.(float64)
	if after <= 0 && pAfter <= 0 {
		return
	}
	agents, err := r.ListAgents("")
	if err != nil {
		return
	}
	for _, a := range agents {
		if ctx.Err() != nil {
			return
		}
		if !d.stuckCandidate(a) || d.collectedMember(r, a) {
			continue
		}
		now := d.nowTime()
		if d.openOwnAsk(r, a, now) {
			continue
		}
		if d.courierCollecting(r, a) {
			continue // the daemon collects its answer by script (webapp_collect.go)
		}
		since, events := heardSince(r, a)
		if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
			// A prompt the user typed in the lead's own chat is something new to do, on every CLI (its
			// transcript reader marks user text USER and doorbells MESH): the episode restarts there, so
			// time spent talking with the user is not work without progress. A daemon line typed into
			// the turn (`[mesh checkpoint]`, `[mesh stuck]`) starts with `[mesh ` and never counts.
			if at := d.latestUserPrompt(ctx, a); at.After(since) {
				since = at
			}
		}
		if edit := lastEdit(ctx, a.Worktree); edit.After(since) { // git, so only once the store says quiet
			since = edit
		}
		wall := now.Sub(since)
		if (after <= 0 || wall < after) && (pAfter <= 0 || wall < pAfter) {
			continue // the cheap filter only: the worked time below can only be shorter
		}
		// What counts is worked time: the agent's WORKING spans since `since`, summed over its idle gaps.
		// Time idle between turns (waiting for a schedule, woken long after) is not work without progress.
		spans := workedSpans(events, a, since, now)
		quiet := workedTotal(spans)
		if (after <= 0 || quiet < after) && (pAfter <= 0 || quiet < pAfter) {
			continue
		}
		// A courier waits on its page (a Deep Research run), not on a call it repeats: it is judged only after courierQuietMax.
		if isCourier(a) && quiet < courierQuietMax {
			continue
		}
		if running, moved := d.openCodeToolRunning(a); running && (moved.IsZero() || now.Sub(moved) < toolRunningMax) {
			continue
		}
		if d.visibleWork(ctx, a) {
			continue
		}
		// The loop window starts where the last stuck_after of worked time began (idle gaps inside it do
		// not push it out, so a loop interrupted by idle time is still caught); progress is counted over
		// the whole quiet stretch.
		loopCutoff := since
		if after > 0 && quiet >= after {
			loopCutoff = workedCutoff(spans, after, since)
		}
		w := d.walkCalls(ctx, a, since, loopCutoff, now)
		// The repeat test fires first, at stuck_after, with no checkpoint.
		if after > 0 && quiet >= after {
			if loop, stuck := w.asLoop(); stuck {
				d.escalateStuck(ctx, a, loop, quiet, since)
				continue
			}
		}
		// Compaction thrash: the CLI emptied the context again and again since the last progress, so the agent
		// read whole windows and acted on none. Moved as a loop is, once the progress window has passed.
		window := pAfter
		if window <= 0 {
			window = after
		}
		if maxCompactions > 0 && w.read && !w.running && w.compactions >= int(maxCompactions) && quiet >= window {
			d.escalateStuck(ctx, a, loopRead{calls: w.progressCalls, distinct: w.progressDistinct,
				why: fmt.Sprintf("%d compactions with no progress", w.compactions)}, quiet, since)
			continue
		}
		if pAfter <= 0 {
			continue
		}
		checkpointed := checkpointedAt(r, a, since)
		// A walk that ran out of pages before the cutoff saw only part of the calls: the true count is higher.
		calls := !w.running && (pCalls <= 0 || w.read && (float64(w.progressCalls) >= pCalls || w.capped))
		switch {
		case !checkpointed && quiet >= pAfter && (calls || quiet >= 3*pAfter):
			d.checkpointAgent(ctx, a, w, quiet)
		case checkpointed && quiet >= pAfter && calls:
			d.stuckNoProgress(ctx, a, w, quiet, since)
		}
	}
}

// heardSince is when the store last shows an agent with progress or something new to do: its start, a reopen, a
// task or answer to it, the daemon's last loop or checkpoint line ([mesh stuck]/[mesh checkpoint]), or a message
// from it. It also returns the agent's events it read, for the worked-time spans of workedSpans.
func heardSince(r store.Reader, a *v1.Agent) (time.Time, []*v1.Event) {
	since := a.CreatedAt.AsTime()
	msgs, err := r.RunMessages(a.RunId, "", -1) // -1: no limit
	if err != nil {
		return time.Now(), nil
	}
	for _, m := range msgs {
		given := m.ToId == a.Id && !foreignMsg(m) && (m.Type == v1.MessageType_MESSAGE_TYPE_TASK || m.Type == v1.MessageType_MESSAGE_TYPE_ANSWER)
		told := m.ToId == a.Id && m.From.GetId() == meshActor.Id &&
			(strings.HasPrefix(m.Body, stuckMark) || strings.HasPrefix(m.Body, checkpointMark))
		if at := m.CreatedAt.AsTime(); (given || told || m.From.GetId() == a.Id) && at.After(since) {
			since = at
		}
	}
	events, err := r.AgentEvents(a.Id)
	if err != nil {
		return time.Now(), nil // unreadable events: fail closed (no worked time this pass), never wall time
	}
	{
		for _, e := range events {
			if e.AgentId != a.Id {
				continue
			}
			var rp *v1.Reopen
			switch {
			case e.GetAgentReopenRequested() != nil:
				rp = e.GetAgentReopenRequested().GetReopen()
			case e.GetAgentReopened() != nil:
				rp = e.GetAgentReopened().GetReopen()
			default:
				continue
			}
			if rp.GetReason() == checkpointReopenReason {
				continue // part of the checkpoint itself: the episode starts at the checkpoint line
			}
			if at := e.GetTime().AsTime(); at.After(since) {
				since = at
			}
		}
	}
	return since, events
}

// workSpan is one stretch an agent spent WORKING, clipped to the window it was read for.
type workSpan struct{ start, end time.Time }

// workedSpans sums an agent's WORKING spans after `since` from its AgentStateChanged events (stored for every
// CLI), as speed.go does for finished tasks. If the agent is WORKING now but its last state event says
// otherwise, the missed WORKING transition is taken to have happened at that event, so an open span still
// counts from there and a stuck agent cannot hide behind a missed event.
func workedSpans(events []*v1.Event, a *v1.Agent, since, now time.Time) []workSpan {
	var spans []workSpan
	var open time.Time
	var lastEvent time.Time
	clip := func(start, end time.Time) {
		if start.Before(since) {
			start = since
		}
		if end.After(now) {
			end = now
		}
		if end.After(start) {
			spans = append(spans, workSpan{start, end})
		}
	}
	for _, e := range events {
		if e.AgentId != a.Id {
			continue
		}
		ch := e.GetAgentStateChanged()
		if ch == nil || ch.To == v1.AgentState_AGENT_STATE_UNKNOWN { // quiet is how a turn is shown, not its end
			continue
		}
		at := e.GetTime().AsTime()
		lastEvent = at
		if ch.To == v1.AgentState_AGENT_STATE_WORKING {
			if open.IsZero() {
				open = at
			}
		} else if !open.IsZero() {
			clip(open, at)
			open = time.Time{}
		}
	}
	switch {
	case a.State == v1.AgentState_AGENT_STATE_WORKING:
		if open.IsZero() {
			// A missed WORKING event: the open span starts at the last state event (or `since` with none).
			open = lastEvent
			if open.IsZero() || open.Before(since) {
				open = since
			}
		}
		clip(open, now)
	case !open.IsZero():
		clip(open, lastEvent)
	}
	return spans
}

// workedTotal is the summed length of spans.
func workedTotal(spans []workSpan) time.Duration {
	var total time.Duration
	for _, s := range spans {
		total += s.end.Sub(s.start)
	}
	return total
}

// workedCutoff is when the last `amount` of worked time began: walk the spans backwards accumulating their
// length until `amount` is covered; with less worked than that, the window starts at `since`.
func workedCutoff(spans []workSpan, amount time.Duration, since time.Time) time.Time {
	left := amount
	for i := len(spans) - 1; i >= 0; i-- {
		d := spans[i].end.Sub(spans[i].start)
		if left > d {
			left -= d
			continue
		}
		return spans[i].end.Add(-left)
	}
	return since
}

// latestUserPrompt is when the user last typed a prompt in the agent's own chat, from its transcript: the
// newest USER entry not starting `[mesh `. Doorbell entries are kind MESH on every CLI, so they never count;
// a daemon line that is USER text starting `[mesh ` (an older build's typed notice, or any such line) is
// excluded the same way, so only a person's prompt counts. Zero when there is none to read.
func (d *Daemon) latestUserPrompt(ctx context.Context, a *v1.Agent) time.Time {
	ad, err := d.rt.adapters.Get(a.Kind)
	if err != nil {
		return time.Time{}
	}
	rctx, cancel := context.WithTimeout(ctx, exitWordsRead)
	defer cancel()
	off := int64(-1)
pages:
	for page := 0; page < stuckPages; page++ {
		res, err := ad.ReadTranscript(rctx, connect.NewRequest(&adapterv1.ReadTranscriptRequest{
			SessionId: a.SessionId, Cwd: d.agentCwd(a), Env: d.agentEnv(a, ""), Offset: off, Backward: true, MaxBytes: stuckPage}))
		if err != nil {
			return time.Time{}
		}
		es := append(res.Msg.Entries, res.Msg.Pending...) // a prompt sent into a running turn is the newest
		for i := len(es) - 1; i >= 0; i-- {
			e := es[i]
			if e.Kind != v1.TranscriptKind_TRANSCRIPT_KIND_USER {
				continue
			}
			text := strings.TrimSpace(e.Text)
			if text == "" || strings.HasPrefix(text, "[mesh ") {
				continue
			}
			if e.Time != nil {
				return e.Time.AsTime()
			}
			break pages // no time on the newest user prompt: nothing to restart from
		}
		if res.Msg.AtStart || res.Msg.StartOffset <= 0 {
			break
		}
		off = res.Msg.StartOffset
	}
	return time.Time{}
}

// checkpointedAt reports whether the agent's progress at `since` was a checkpoint line: the next window with no
// progress is step 2 (stuck), not another checkpoint.
func checkpointedAt(r store.Reader, a *v1.Agent, since time.Time) bool {
	msgs, err := r.RunMessages(a.RunId, "", -1)
	if err != nil {
		return false
	}
	for _, m := range msgs {
		if m.ToId == a.Id && m.CreatedAt != nil && m.CreatedAt.AsTime().Equal(since) &&
			m.From.GetId() == meshActor.Id && strings.HasPrefix(m.Body, checkpointMark) {
			return true
		}
	}
	return false
}

// lastEdit is the newer of a worktree's HEAD commit and its uncommitted files; zero when there is none to read.
func lastEdit(ctx context.Context, wt string) time.Time {
	var last time.Time
	if wt == "" {
		return last
	}
	if out, err := gitRO(ctx, wt, "log", "-1", "--format=%ct"); err == nil {
		if sec, err := strconv.ParseInt(out, 10, 64); err == nil {
			last = time.Unix(sec, 0)
		}
	}
	out, _, _, err := gitRORaw(ctx, wt, "status", "--porcelain", "-z", "-uall")
	if err != nil {
		return last
	}
	records := strings.Split(string(out), "\x00")
	for i := 0; i < len(records); i++ {
		rec := records[i]
		if len(rec) < 4 {
			continue
		}
		if rec[0] == 'R' || rec[0] == 'C' {
			i++ // the old name follows
		}
		path := filepath.Join(wt, rec[3:])
		info, err := os.Lstat(path)
		if err != nil {
			info, err = os.Lstat(filepath.Dir(path)) // deleted: its folder changed
		}
		if err == nil && info.ModTime().After(last) {
			last = info.ModTime()
		}
	}
	return last
}

// callWalk is one backward read of an agent's transcript back to cutoff: the loop window's tool calls and their
// distinct keys, the calls and distinct files of the whole progress window, and whether the transcript could be
// read or a call is still running (a long build, not a loop or a burn).
type callWalk struct {
	loopRead
	count            map[string]int
	order            []string
	progressCalls    int  // tool calls since the progress cutoff
	progressDistinct int  // distinct tool+input among those calls
	files            int  // distinct file paths among those calls
	compactions      int  // the CLI's own compactions of the conversation since the progress cutoff
	capped           bool // the page budget ran out before the cutoff: the true call count is higher
	read             bool // the transcript could be read at all
	running          bool // a tool call is still running and younger than toolRunningMax
}

// walkCalls reads the agent's tool calls back to cutoff, counting its loop statistics only for calls at or after
// loopCutoff (the loop window), and its total calls and distinct files over the whole progress window. A call still
// running and younger than toolRunningMax is a long build, not a loop.
func (d *Daemon) walkCalls(ctx context.Context, a *v1.Agent, cutoff, loopCutoff, now time.Time) callWalk {
	ad, err := d.rt.adapters.Get(a.Kind)
	if err != nil {
		return callWalk{}
	}
	rctx, cancel := context.WithTimeout(ctx, exitWordsRead)
	defer cancel()
	count := map[string]int{}
	var order []string
	calls, progressCalls, progressUnnamed, unnamed, running := 0, 0, 0, 0, false
	files, progressKeys := map[string]bool{}, map[string]bool{}
	compactions := 0
	reached := false // the walk got to the cutoff or the start of the record
	off := int64(-1)
pages:
	for page := 0; page < stuckPages; page++ {
		res, err := ad.ReadTranscript(rctx, connect.NewRequest(&adapterv1.ReadTranscriptRequest{
			SessionId: a.SessionId, Cwd: d.agentCwd(a), Env: d.agentEnv(a, ""), Offset: off, Backward: true, MaxBytes: stuckPage}))
		if err != nil {
			return callWalk{}
		}
		es := res.Msg.Entries
		if page == 0 && len(es) > 0 {
			e := es[len(es)-1]
			if e.Kind == v1.TranscriptKind_TRANSCRIPT_KIND_TOOL_CALL && e.Time != nil && now.Sub(e.Time.AsTime()) < toolRunningMax {
				running = true
			}
		}
		for i := len(es) - 1; i >= 0; i-- {
			e := es[i]
			if e.Time != nil && e.Time.AsTime().Before(cutoff) {
				reached = true
				break pages
			}
			if e.Kind == v1.TranscriptKind_TRANSCRIPT_KIND_EVENT && e.Text == transcript.CompactedText {
				compactions++
				continue
			}
			if e.Kind != v1.TranscriptKind_TRANSCRIPT_KIND_TOOL_CALL {
				continue
			}
			progressCalls++
			if e.ToolInput == "" {
				progressUnnamed++
			} else {
				progressKeys[e.Tool+" "+e.ToolInput] = true
			}
			if looksLikeFile(e.ToolInput) {
				files[e.ToolInput] = true
			}
			if e.Time == nil || !e.Time.AsTime().Before(loopCutoff) {
				calls++
				if e.ToolInput == "" {
					unnamed++ // nothing says two of these are the same
				} else {
					key := e.Tool + " " + e.ToolInput
					if count[key] == 0 {
						order = append(order, key)
					}
					count[key]++
				}
			}
			if e.Time == nil && progressCalls >= stuckUntimed {
				reached = true // where the CLI's record gives no times, this many calls is the window
				break pages
			}
		}
		if res.Msg.AtStart || res.Msg.StartOffset <= 0 {
			reached = true
			break
		}
		off = res.Msg.StartOffset
	}
	return callWalk{
		loopRead: loopRead{calls: calls, distinct: len(order) + unnamed},
		count:    count, order: order, progressCalls: progressCalls, progressDistinct: len(progressKeys) + progressUnnamed,
		files: len(files), compactions: compactions, capped: !reached, read: true, running: running,
	}
}

// looksLikeFile reports whether a tool call's one-line summary names a file path rather than a command, pattern or
// query: no whitespace or shell punctuation, a path separator or file extension, and not a placeholder or a URL.
func looksLikeFile(s string) bool {
	if s == "" || s == "." || s == ".." || strings.ContainsAny(s, " \t\n\r|;&<>()$`'\"\\*?[]{}") ||
		strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		return false
	}
	return strings.ContainsAny(s, "/.")
}

// asLoop says whether the walk is a loop: enough calls, most of them repeats, with the most repeated listed.
func (w callWalk) asLoop() (loopRead, bool) {
	if !w.read || w.running || w.calls < stuckMinCalls || float64(w.calls-w.distinct) < stuckRepeatShare*float64(w.calls) {
		return loopRead{}, false
	}
	loop := w.loopRead
	sort.SliceStable(w.order, func(i, j int) bool { return w.count[w.order[i]] > w.count[w.order[j]] })
	for _, key := range w.order[:min(len(w.order), 5)] {
		line := strings.Join(strings.Fields(key), " ")
		if r := []rune(line); len(r) > 120 {
			line = string(r[:120]) + "…"
		}
		loop.top = append(loop.top, fmt.Sprintf("%s (%d times)", line, w.count[key]))
	}
	return loop, true
}

// stuckTried are the entries (`kind/model`) a loop moved this agent, or a predecessor it took over from, off.
func stuckTried(r store.Reader, a *v1.Agent) ([]string, error) {
	msgs, err := r.RunMessages(a.RunId, "", -1)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, m := range msgs {
		if m.ToId != a.Id || (m.Type != v1.MessageType_MESSAGE_TYPE_TASK && m.From.GetId() != meshActor.Id) {
			continue
		}
		for _, line := range strings.Split(m.Body, "\n") {
			if rest, ok := strings.CutPrefix(line, stuckLeft); ok {
				if f := strings.Fields(rest); len(f) > 0 && !seen[f[0]] {
					seen[f[0]] = true
					out = append(out, f[0])
				}
			}
		}
	}
	return out, nil
}

// sameModel reports whether a model id is one of names: the same id, or, for a family alias (`sonnet`, `argon`), an
// id of that family.
func sameModel(have string, names ...string) bool {
	if have == "" {
		return false
	}
	for _, n := range names {
		if n == have || (n != "" && !strings.ContainsAny(n, "-/") && strings.Contains("-"+have+"-", "-"+n+"-")) {
			return true
		}
	}
	return false
}

// leftEntry reports whether any of names on kind is an entry a loop already moved the agent off.
func leftEntry(tried []string, kind string, names ...string) bool {
	for _, e := range tried {
		if k, m, _ := strings.Cut(e, "/"); k == kind && sameModel(m, names...) {
			return true
		}
	}
	return false
}

// modelOf is the model an agent runs: the one set on it, else the one its CLI was seen on.
func modelOf(a *v1.Agent) string { return orDefault(a.Model, a.ObservedModel) }

// workTier is the tier an agent's work is at: its phase's own, else, for a worker started on a named model (it has no
// tier), the level the catalog rates that model at for its job. A move reads it and picks as a new agent of that level
// would at the run's pace (nextEntry: the same ranking, no stricter and no looser): models that fit the level first,
// a weaker one only as that ranking's own fallback when nothing at the level can run. "" when neither is known.
func (d *Daemon) workTier(r store.Reader, a *v1.Agent) string {
	tier := a.Tier
	if a.Phase == v1.AgentPhase_AGENT_PHASE_EXECUTING && a.ExecTier != "" {
		tier = a.ExecTier
	}
	if tier != "" || a.Role != v1.AgentRole_AGENT_ROLE_WORKER {
		return tier
	}
	if level, rated, _ := d.catalogRating(r, a.Kind, a.Model, agentJobKind(a, orDefault(a.Job, "build"))); rated && level >= routing.Light {
		return level.String()
	}
	return ""
}

// nextEntry is the first entry of the agent's ranking it can move to now: at its tier's level, not the one it is on
// or left before, and past the filters, holds and reserves a default pick keeps to. sameKind keeps it on its CLI.
// The notes say what was passed over. Under patient pace a local-slot wait, or a free model held within the cap, is
// not passed over for a paid model: the move is left to the stuck alert instead of parking a looping worker on a held
// model (waiting suits approve/spawn, which name the wait in their answer).
func (d *Daemon) nextEntry(ctx context.Context, r store.Reader, a *v1.Agent, tried []string, sameKind bool) (stuckPick, []string, bool) {
	tier := d.workTier(r, a)
	job := a.Job
	if job == "" {
		job = effortJobOf("worker", a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING, tier, false, "")
	}
	rjob := routing.Job{Kind: agentJobKind(a, job), Level: levelOfTier(tier), Strength: job == "plan", NamedOnly: tier == "top"}
	if tier == "" && !rjob.Strength {
		rjob.Level = routing.Mid
	}
	ln := d.leanFor(r, a.RunId, a.Repo)
	if !rjob.Strength && rjob.Level != routing.Strong {
		rjob.Band = ln.band
	}
	mode := ln.mode
	ranked, notes := d.rankedCandidates(ctx, r, rjob, "", a.Repo, ln)
	paidOnly := d.holdsPrivate(r, a)
	patientWait := false
	for _, c := range ranked {
		label := c.CLI + "/" + c.ID
		on := func(names ...string) bool {
			return c.CLI == a.Kind && (sameModel(a.Model, names...) || sameModel(a.ObservedModel, names...))
		}
		if on(c.ID, c.Model) {
			// Its own model is never a move (the same-CLI walk handles it), but under patient pace it is a wait
			// when it would come back by itself: a free one held within the cap on the accounts the move could
			// use, or a local one that cannot answer now but whose engine can come back. A healthy local model
			// it loops on is no wait: waiting there gains nothing, and the move goes on (its alert rings).
			if ln.pace == routing.PacePatient {
				switch {
				case d.isLocal(c.CLI, c.ID) && d.localUnavailableAs(r, c.ID, a.Id, true) != "" && d.localWaitable(c.ID):
					patientWait = true
					notes = append(notes, label+" skipped: patient pace: waiting for its local slot")
				case d.costFreeRoute(r, c.CLI, c.ID):
					pin := d.stayPin(r, a, c.CLI)
					if a.AccountPinned {
						pin = a.Account
					}
					if until, usable := d.freeModelWait(r, a.RunId, c.CLI, c.ID, pin); !usable && !until.IsZero() {
						if maxWait := d.secondsLeaf(r, "pace.patient.max_wait"); maxWait > 0 && until.Sub(d.nowTime()) <= maxWait {
							patientWait = true
							notes = append(notes, label+" skipped: patient pace: waiting for "+c.ID+" held until "+holdWhen(until, d.nowTime()))
						}
					}
				}
			}
			continue
		}
		if (sameKind && c.CLI != a.Kind) || leftEntry(tried, c.CLI, c.ID, c.Model) ||
			(paidOnly && c.CLI == opencode.Kind && c.Free) {
			continue
		}
		skip := func(why string) { notes = append(notes, label+" skipped: "+why) }
		paid := !c.Free && !isLocalModel(c.ID)
		if ln.pace == routing.PacePatient && paid && patientWait {
			skip("patient pace: waiting for a local or free model rather than going paid")
			continue
		}
		pin := ""
		if a.AccountPinned && c.CLI == a.Kind {
			pin = a.Account // never walked off its login on its own CLI; another CLI has its own logins, picked as usual
		}
		freeOff := d.freeOffFor(r, c.CLI, a.Repo)
		if freeOff == "" && paidOnly && c.CLI == opencode.Kind {
			freeOff = privateHolderListed
		}
		pickPin := pin
		if s := d.stayPin(r, a, c.CLI); s != "" {
			pickPin = s
		}
		warmAccount := pickPin
		if warmAccount == accountDefaultName {
			warmAccount = ""
		}
		d.warmUsage(ctx, r, c.CLI, warmAccount, agyResolveKey{model: c.ID, effort: c.Effort})
		r = d.store.Read(ctx)
		// A local model this run is kept off (`local.order`, a reservation) is never picked under patient pace:
		// its spawn would refuse it. Worth waiting for, it counts as the wait instead.
		if ln.pace == routing.PacePatient && d.isLocal(c.CLI, c.ID) {
			if kept := d.localKeptOff(r, a.RunId, a.Repo); kept != "" {
				if d.localWaitable(c.ID) {
					patientWait = true
				}
				skip(kept)
				continue
			}
		}
		chain, _ := d.filterChain(r, c.CLI, d.expandChain(c.CLI, []string{c.ID}))
		chosen := d.firstFreeJobAs(ln.pace == routing.PacePatient, r, c.CLI, c.Effort, chain, false, job, pickPin)
		if chosen.Model == "" {
			if ln.pace == routing.PacePatient && isLocalModel(c.ID) && d.localWaitable(c.ID) {
				// A local model worth waiting for: wait, don't go paid.
				patientWait = true
				skip("patient pace: waiting for a local slot")
				continue
			}
			skip("no usable model (held, at its reserve, or not allowed)")
			continue
		}
		if leftEntry(tried, c.CLI, chosen.Model) || on(chosen.Model) {
			continue
		}
		if freeOff != "" {
			if err := d.checkNotFree(a.Repo, freeOff, chosen.Model); err != nil {
				skip(err.Error())
				continue
			}
		}
		if until, cause := d.entryHold(r, c.CLI, chosen.Account, chosen.Model, d.nowTime()); !until.IsZero() {
			if ln.pace == routing.PacePatient && d.costFreeRoute(r, c.CLI, chosen.Model) {
				maxWait := d.secondsLeaf(r, "pace.patient.max_wait")
				if maxWait > 0 && until.Sub(d.nowTime()) <= maxWait {
					// A held free pick within the cap: do not move a looping worker onto it (it would park LIMITED
					// for hours with no stuck alert), and do not fall through to a paid model either. Mark the wait;
					// with no pick left, moveStuck alerts the lead.
					patientWait = true
					skip("patient pace: waiting for " + chosen.Model + " held until " + holdWhen(until, d.nowTime()))
					continue
				}
				// Held past the cap (or cap off): patientChain lets paid come back; don't mark a wait.
			}
			skip("held by " + cause)
			continue
		}
		effort, _ := d.jobEffortAt(ctx, r, c.CLI, chosen.Model, job, rjob.Level.String(), "", "", c.Effort, mode)
		if !d.planFree(c.CLI, chosen.Model) {
			if err := d.reserveCheck(r, a.RunId, c.CLI, chosen.Account, chosen.Model, effort, "moving "+a.Name, false); err != nil {
				skip(err.Error())
				continue
			}
		}
		return stuckPick{kind: c.CLI, model: chosen.Model, effort: effort, account: chosen.Account}, notes, true
	}
	if patientWait {
		notes = append(notes, "patient pace: a local or free model is waited for, so no paid model was taken")
	}
	return stuckPick{}, notes, false
}

// stuckSameKindOnly is whether an agent may only move within its CLI: its profile, launch flags or role keep it
// there, its executor asks it about the plan (only the same conversation holds it), it has no commit a successor could start from, or its parent can't have an agent spawned for it here.
func stuckSameKindOnly(r store.Reader, a *v1.Agent) bool {
	if switchKindRefusal(a) != nil || a.Profile != "" || a.ExecProfile != "" || launchPins(a.LaunchArgs) ||
		a.ExecutorId != "" || (a.Worktree == "" && a.BaseCommit == "") {
		return true
	}
	p, err := r.GetAgent(executorParent(r, a))
	return err == nil && (p.RemoteId != "" || p.Kind == "")
}

// moveStuck moves a looping worker to its next entry, or alerts its lead when there is none.
func (d *Daemon) moveStuck(ctx context.Context, agentID string, loop loopRead, quiet time.Duration) {
	r := d.store.Read(ctx)
	a, err := r.GetAgent(agentID)
	if err != nil || !d.stuckCandidate(a) {
		return
	}
	tried, err := stuckTried(r, a)
	if err != nil {
		return
	}
	var pick stuckPick
	var notes []string
	ok := false
	if len(tried) < stuckMovesMax {
		pick, notes, ok = d.nextEntry(ctx, r, a, tried, stuckSameKindOnly(r, a))
	}
	if !ok {
		why := "no other model on its ranking can take it now"
		if len(tried) >= stuckMovesMax {
			why = fmt.Sprintf("it was already moved %d times", len(tried))
		} else if len(notes) > 0 {
			why += " (" + strings.Join(notes, "; ") + ")"
		}
		since := a.CreatedAt.AsTime()
		if task := lastTask(r, a); task != nil {
			since = task.CreatedAt.AsTime() // once per task
		}
		most := "; most: " + loop.most()
		if loop.why != "" {
			most = ""
		}
		d.alertStuck(ctx, a, loop, since, fmt.Sprintf("%s has been %s for %s of work on %s/%s (%s%s) and was not moved: %s. "+
			"Look at its terminal.", a.Name, loopWhat(loop), quiet, a.Kind, orDefaultModel(a.Model), loop, most, why))
		return
	}
	d.log.Info("moving a looping agent", "agent", a.Name, "from", a.Kind+"/"+a.Model, "to", pick.kind+"/"+pick.model, "loop", loop.String())
	if pick.kind == a.Kind {
		err = d.moveStuckSame(ctx, a, pick, loop, quiet)
	} else {
		err = d.handOverStuck(ctx, a, pick, tried, loop, quiet)
	}
	if err != nil && ctx.Err() == nil {
		d.log.Warn("moving a looping agent", "agent", a.Name, "err", err)
		if cur, gerr := d.store.Read(ctx).GetAgent(a.Id); gerr == nil && !stopped(cur) {
			// Refused before the stop: it still loops, and its lead hears it once per task.
			since := a.CreatedAt.AsTime()
			if task := lastTask(r, a); task != nil {
				since = task.CreatedAt.AsTime()
			}
			d.alertStuck(ctx, a, loop, since, fmt.Sprintf("%s has been %s for %s of work on %s/%s (%s) and could not be moved: %v. "+
				"Look at its terminal.", a.Name, loopWhat(loop), quiet, a.Kind, orDefaultModel(a.Model), loop, err))
		}
	}
}

func (l loopRead) most() string {
	if len(l.top) == 0 {
		return "unnamed calls"
	}
	return l.top[0]
}

// stuckReport is what an agent that takes a looping one's work on is told about the loop.
func stuckReport(a *v1.Agent, loop loopRead, quiet time.Duration) string {
	what := "meshd stopped a loop:"
	if loop.why != "" {
		what = "meshd stopped it:"
	}
	s := fmt.Sprintf("%s%s/%s\n%s for %s of work there was no edit, commit or message, and the last %s.",
		stuckLeft, a.Kind, modelOf(a), what, quiet, loop)
	if len(loop.top) > 0 {
		s += " Most repeated:\n- " + strings.Join(loop.top, "\n- ")
	}
	return s + "\nDon't read these again: edit and commit, or send a `question` saying what blocks you."
}

// moveStuckSame reopens a looping agent on another model of its own CLI, in its conversation, stopping its turn.
func (d *Daemon) moveStuckSame(ctx context.Context, a *v1.Agent, pick stuckPick, loop loopRead, quiet time.Duration) error {
	mu := d.agentLock(a.Id)
	mu.Lock()
	var told *v1.Message
	var paidNote string
	moved := false
	err := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(a.Id)
		if err != nil || !d.stuckCandidate(cur) || cur.Model != a.Model {
			return err
		}
		if _, err := storeMessage(tx, cur, v1.MessageType_MESSAGE_TYPE_INFO, stuckReport(cur, loop, quiet)); err != nil {
			return err
		}
		cur.Account = pick.account
		if _, err := requestReopen(tx, cur, pick.model, pick.effort, cur.DenyEdits, stuckWhy,
			"automatic: "+loopWhat(loop)+" on "+orDefaultModel(cur.Model)); err != nil {
			return err
		}
		note := fmt.Sprintf("%s was %s on %s (%s): it is reopened on %s, in the same conversation.",
			cur.Name, loopWhat(loop), orDefaultModel(cur.Model), loop, pick.model)
		quiet := true
		if paidNote = d.patientPaidMoveNote(tx.Reader, cur, cur.Kind, cur.Model, pick.kind, pick.model, pick.account); paidNote != "" {
			note, quiet = paidNote, false // a patient run moved from free or local to paid rings its lead at once
		}
		if told, err = d.noteParentTx(tx, cur, "moved", note, quiet); err != nil {
			return err
		}
		moved = true
		return tx.PutAgent(cur)
	})
	mu.Unlock()
	if err != nil || !moved {
		return err
	}
	if paidNote != "" {
		d.log.Info("patient run moved from a free model to a paid one", "agent", a.Name, "note", paidNote)
	}
	if told != nil {
		d.deliverSoon(told.ToId)
	}
	d.deliverSoon(a.Id)
	return nil
}

// commitWIP commits the changes to tracked files in a stopped agent's worktree, with the repo's own hooks, and returns
// its HEAD and the untracked files it left there: meshd can't tell which of those belong in a commit (a secret).
func commitWIP(ctx context.Context, a *v1.Agent, msg string) (head string, untracked []string, err error) {
	if a.Worktree == "" {
		return a.BaseCommit, nil, nil
	}
	head, files, err := workHead(ctx, a)
	if err != nil || len(files) == 0 {
		return head, nil, err
	}
	if a.Worktree == a.Repo {
		return "", nil, errors.New("it works in the main checkout, which meshd does not commit in")
	}
	others, err := gitRO(ctx, a.Worktree, "ls-files", "--others", "--exclude-standard") // unusual names come quoted
	if err != nil {
		return head, nil, err
	}
	if others != "" {
		untracked = strings.Split(others, "\n")
	}
	if _, err := git(ctx, a.Worktree, "add", "-u"); err != nil {
		return head, untracked, err
	}
	if staged, err := gitRO(ctx, a.Worktree, "diff", "--cached", "--name-only"); err != nil || staged == "" {
		return head, untracked, err
	}
	args := []string{"-C", a.Worktree, "-c", "commit.gpgsign=false"}
	if _, err := git(ctx, a.Worktree, "var", "GIT_COMMITTER_IDENT"); err != nil {
		args = append(args, "-c", "user.name=agent-mesh", "-c", "user.email=meshd@localhost")
	}
	cctx, cancel := context.WithTimeout(ctx, stuckCommitWait) // a hung hook would end the loop pass for good
	defer cancel()
	cmd := proc.CommandContext(cctx, "git", append(args, "commit", "-m", msg)...) //nolint:gosec // G702: git runs with the daemon own argv, never through a shell
	// What a hook printed is left out of the error: a secret scanner's output goes into no message.
	if err := cmd.Run(); err != nil {
		return head, untracked, fmt.Errorf("its WIP commit was refused, by a hook of the repo or by git: %w", err)
	}
	head, err = git(ctx, a.Worktree, "rev-parse", "HEAD")
	return head, untracked, err
}

// untrackedNote names the untracked files a hand-over left in its predecessor's worktree, or is "".
func untrackedNote(worktree string, files []string) string {
	if len(files) == 0 {
		return ""
	}
	more := ""
	if n := len(files) - stuckListed; n > 0 {
		files, more = files[:stuckListed], fmt.Sprintf(" and %d more", n)
	}
	return fmt.Sprintf(" Untracked files were not committed and are still in %s: %s%s.", worktree, strings.Join(files, ", "), more)
}

// stopMove is why an agent is stopped for a successor (on another CLI, or a fresh conversation on its own) and how the texts about it name that.
type stopMove struct {
	what, detail string   // "was <what> on kind/model (<detail>)"; no detail, no parentheses
	report       string   // what the successor is told about it
	why          string   // the successor's spawn reason
	key          string   // the successor's spawn mutation id prefix
	tier         string   // the successor's tier when the caller named one; else the predecessor's
	tried        []string // entries a loop left before, carried on
	loop         loopRead // the loop an automatic move alerts about
	manual       bool     // a caller asked (`mesh switch --now`): a failure after the stop is its error, not an alert
	limited      bool     // the worker is at its usage limit (not looping): it is LIMITED, not working
}

// movedBackNote tells a lead how to put a worker back on the CLI or model that was named for it, when meshd moved it off.
func movedBackNote(p, e *v1.Agent, mv stopMove) string {
	if mv.manual || !namedByCaller(p) {
		return ""
	}
	return fmt.Sprintf(" %s named %s for it: `mesh switch %s --kind %s --model %s --why <why>` puts it back once that model has quota.",
		p.PinBy, routePickName(p.Kind, orDefaultModel(p.Model)), e.Name, p.Kind, orDefaultModel(p.Model))
}

// detailParen is the parenthesised detail of a text, or nothing.
func detailParen(s string) string {
	if s == "" {
		return ""
	}
	return " (" + s + ")"
}

// handOverStuck moves a looping agent to another CLI: it is retired first, so nothing edits while its work is
// committed and its successor starts from that commit.
func (d *Daemon) handOverStuck(ctx context.Context, a *v1.Agent, pick stuckPick, tried []string, loop loopRead, quiet time.Duration) error {
	_, err := d.handOverStopped(ctx, a, pick, stopMove{what: loopWhat(loop), detail: loop.String(), report: stuckReport(a, loop, quiet),
		why: "automatic: its predecessor was " + loopWhat(loop), key: "stuck", tried: tried, loop: loop})
	return err
}

// handedOver is the refusal of a move for a stopped agent whose work a successor already has, or is being given (the
// heir mark every handOverStopped leaves, browsetabs.go): a planner's move links no executor, so the mark is the only
// record of it. Nil when its work is still its own: never moved, a move that failed, or a successor since deleted.
func (d *Daemon) handedOver(r store.Reader, a *v1.Agent) error {
	if !stopped(a) {
		return nil
	}
	next, moving := d.browseHeirOf(r, a.Id)
	if moving {
		return failedPrecondition("%s is being moved to a successor right now: wait for it (`mesh agents`)", a.Name)
	}
	if next == "" {
		return nil
	}
	succ, err := r.GetAgent(next)
	if err != nil {
		return nil
	}
	return failedPrecondition("%s has handed its work over already, to %s (`mesh agents`): switch the agent that has it now", a.Name, succ.Name)
}

// handOverStopped stops an agent and hands its work to a successor on another CLI: the agent is retired first (with
// its helpers), so it cannot start a turn meanwhile, its tracked changes are committed, and the successor starts from
// that commit. It returns the successor. Everything that can refuse the successor is checked before the stop, so a
// refusal leaves the agent at work. Past the stop only the launch can fail: a manual move brings the agent back
// (bringBack) and returns the error, an automatic one (the agent was looping or limited) alerts the lead, naming where
// the work is. An agent that had stopped already is moved by hand only, and stays as it is on a failure.
func (d *Daemon) handOverStopped(ctx context.Context, a *v1.Agent, pick stuckPick, mv stopMove) (*v1.Agent, error) {
	wasStopped := stopped(a)
	if at, _, err := workHead(ctx, a); err != nil {
		return nil, fmt.Errorf("%s was not moved, its work can't be read: %w", a.Name, err)
	} else if at == "" {
		return nil, failedPrecondition("%s was not moved: it has no commit to start a successor from", a.Name)
	} else if _, err := d.stoppedSuccessor(context.WithValue(ctx, spawnCheckCtxKey{}, true), a, pick, mv, at, nil, ""); err != nil {
		if wasStopped {
			return nil, err
		}
		code := connect.CodeOf(err)
		if ce := new(connect.Error); errors.As(err, &ce) {
			err = ce.Unwrap() // its text without the code in front
		}
		return nil, connect.NewError(code, fmt.Errorf("%s was not stopped, as its successor on %s can't start: %w", a.Name, pick.kind, err))
	}
	words := d.partialAnswer(ctx, a)
	mu := d.agentLock(a.Id)
	mu.Lock()
	retired := false
	head := ""
	var untracked, helpers []string
	var taken error
	err := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(a.Id)
		if err != nil {
			return err
		}
		candidate := d.stuckCandidate(cur)
		if mv.limited {
			candidate = limitedCandidate(cur)
		}
		if cur.Model != a.Model || (mv.manual && stopped(cur) != wasStopped) || (!mv.manual && !candidate) {
			return nil
		}
		// A stopped agent that was moved before has its work with that successor: a second move of it would start
		// a second one beside the first. Checked here, under its lock, so two moves at once can't both pass.
		if taken = d.handedOver(tx.Reader, cur); taken != nil {
			return nil
		}
		// Its reviewers and askers go with it, but not a planner waiting on questions (retireWithHelpersTx): the
		// successor has them too.
		hs, err := helpersOf(tx.Reader, cur)
		if err != nil {
			return err
		}
		reason := a.Name + " was " + mv.what + " on " + orDefaultModel(a.Model)
		for _, x := range hs {
			helpers = append(helpers, x.Name)
			if _, err := d.retireTx(tx, x, reason); err != nil {
				return err
			}
		}
		if cur.State == v1.AgentState_AGENT_STATE_EXITED {
			err = d.retireStoppedTx(tx, cur, reason) // its work is another's: no exit left to resume from
		} else {
			_, err = d.retireTx(tx, cur, reason)
		}
		if err != nil {
			return err
		}
		// Its browser tabs pass to its successor (browsetabs.go): marked now, while it is retired, so a pass in
		// between does not close them; linked to the successor below.
		if err := tx.PutMeta(browseHeirKey(cur.Id), browseMovingHeir(d.now())); err != nil {
			return err
		}
		retired = true
		return nil
	})
	retired = retired && err == nil // a rolled-back write retired nothing
	if retired {
		if err = d.finishRetire(ctx, a.Id); err == nil {
			head, untracked, err = commitWIP(ctx, a, fmt.Sprintf("WIP: %s stopped by meshd (%s on %s/%s)", a.Name, mv.what, a.Kind, orDefaultModel(a.Model)))
		}
	}
	mu.Unlock()
	if !retired {
		if err == nil {
			err = taken
		}
		if err == nil && mv.manual {
			err = failedPrecondition("%s changed while it was being stopped: not moved; look at it and switch it again", a.Name)
		}
		return nil, err
	}
	// Past here the agent is gone: whatever fails, it comes back or its lead hears where its work is.
	stoppedWith := func(err error) error {
		d.putBrowseMeta(ctx, a.Id, browseHeirKey(a.Id), "") // no successor: its tabs close like any ended agent's
		if _, parked := limitRetiredUntil(a); parked && !mv.manual {
			// It was parked at its limit and nothing took its work: it is parked again, and resumed at its reset as
			// before (the stop took the mark off, retireTx), so its lead has nothing to do.
			werr := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
				cur, gerr := tx.GetAgent(a.Id)
				if gerr != nil || cur.State != v1.AgentState_AGENT_STATE_RETIRED || cur.StateDetail != "" || cur.PendingReopen != nil {
					return gerr
				}
				cur.StateDetail = a.StateDetail
				return tx.PutAgent(cur)
			})
			if werr == nil {
				return err
			}
		}
		lost := ""
		if len(helpers) > 0 {
			lost = " Its helpers were retired: " + strings.Join(helpers, ", ") + "."
		}
		if mv.manual && !wasStopped {
			berr := d.bringBack(ctx, a, pick, head, lost, err)
			if berr == nil {
				return failedPrecondition("%s was not moved: its successor on %s could not start (%v). It is back on %s/%s in its own conversation and told to carry on.%s",
					a.Name, pick.kind, err, a.Kind, orDefaultModel(a.Model), lost)
			}
			lost += fmt.Sprintf(" It could not be brought back either (%v).", berr)
		}
		if !wasStopped {
			d.capFreed.Store(a.Id, d.nowTime()) // its place is still free for `mesh resume`, though the host may be over its cap
		}
		text := fmt.Sprintf("%s was %s on %s/%s and is stopped, with no successor (%v). Its work is on %s "+
			"(%s) and in %s: `mesh resume %s`.%s%s", a.Name, mv.what, a.Kind, orDefaultModel(a.Model), err, a.Branch, orDash(head),
			a.Worktree, a.Name, untrackedNote(a.Worktree, untracked), lost)
		if mv.manual {
			return failedPrecondition("%s", text)
		}
		d.alertStuck(ctx, a, mv.loop, d.nowTime(), text)
		return err
	}
	if err == nil && head == "" {
		err = errors.New("no commit to start a successor from")
	}
	if err != nil {
		return nil, stoppedWith(err)
	}
	succ, err := d.stoppedSuccessor(ctx, a, pick, mv, head, untracked, words)
	if err != nil {
		return nil, stoppedWith(err)
	}
	r := d.store.Read(ctx)
	parentID := executorParent(r, a)
	planning := a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING
	paidOnly := d.holdsPrivate(r, a)
	var told *v1.Message
	var paidNote string
	err = d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
		p, err := tx.GetAgent(a.Id)
		if err != nil {
			return err
		}
		e, err := tx.GetAgent(succ.Id)
		if err != nil {
			return err
		}
		if planning { // a planner has no planner: the successor only answers to the same parent
			if e.ParentId == "" {
				e.ParentId = parentID
			}
			if err := tx.PutAgent(e); err != nil {
				return err
			}
			// Promised word moves to the successor here too, as in linkSuccessorTx.
			if _, err := d.movePromisePartyTx(tx, p, e, p.RunId); err != nil {
				return err
			}
		} else if err := d.linkSuccessorTx(tx, p, e, parentID); err != nil {
			return err
		}
		// Its browser tabs are its successor's now (browsetabs.go).
		if err := putBrowseHeirTx(tx, p.Id, e.Id); err != nil {
			return err
		}
		// The successor holds what its predecessor was told: its later moves keep off free models too.
		if paidOnly {
			key := toldKey(e.Id)
			if d.readStore(tx.Reader, p) {
				key = storeReadKey(e.Id)
			}
			if err := tx.PutMeta(key, "1"); err != nil {
				return err
			}
		}
		note := fmt.Sprintf("%s was %s on %s/%s%s: it is retired, and %s (%s/%s) takes its work over from %s.%s",
			p.Name, mv.what, p.Kind, orDefaultModel(p.Model), detailParen(mv.detail), e.Name, pick.kind, pick.model, head, untrackedNote(p.Worktree, untracked)+movedBackNote(p, e, mv))
		quiet := true
		if paidNote = d.patientPaidMoveNote(tx.Reader, p, p.Kind, p.Model, pick.kind, pick.model, pick.account); paidNote != "" {
			note, quiet = paidNote, false // a patient run moved from free or local to paid rings its lead at once
		}
		told, err = d.noteParentTx(tx, p, "moved", note, quiet)
		return err
	})
	if err != nil {
		// As switchExecuting: a successor that could not be linked is not left running.
		_ = d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
			e, gerr := tx.GetAgent(succ.Id)
			if gerr != nil {
				return gerr
			}
			_, rerr := d.retireTx(tx, e, "its take-over from "+a.Name+" did not complete")
			return rerr
		})
		_ = d.finishRetire(ctx, succ.Id)
		return nil, stoppedWith(err)
	}
	if paidNote != "" {
		d.log.Info("patient run moved from a free model to a paid one", "agent", succ.Name, "note", paidNote)
	}
	if told != nil {
		d.deliverSoon(told.ToId)
	}
	return succ, nil
}

// stoppedSuccessor spawns the successor of an agent handOverStopped stopped, from its commit head, or under
// spawnCheckCtxKey only checks that it could. A running agent's successor takes its place in the cap; one that had
// stopped has none to give.
func (d *Daemon) stoppedSuccessor(ctx context.Context, a *v1.Agent, pick stuckPick, mv stopMove, head string, untracked []string, words string) (*v1.Agent, error) {
	r := d.store.Read(ctx)
	slug, err := execSlug(r, a)
	if err != nil {
		return nil, err
	}
	parentID := executorParent(r, a)
	planning := a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING
	prefix := "Direct task (no plan): "
	tier := a.Tier
	if planning {
		prefix = ""
	} else if a.ExecTier != "" {
		tier = a.ExecTier
	}
	if tier == "" {
		tier = d.workTier(r, a) // started on a named model: its successor works at that model's level
	}
	if mv.tier != "" {
		tier = mv.tier
	}
	intro := fmt.Sprintf("%syou take over from %s (%s/%s), which meshd stopped because it was %s. Start from its "+
		"committed work at %s on its branch %s (the last commit may be its unfinished work; a PR it opened is on that branch); "+
		"its transcript and messages stay readable in this run. Report to your parent as usual.\n\n%s", prefix, a.Name, a.Kind,
		orDefaultModel(a.Model), mv.what, head, a.Branch, mv.report)
	if note := untrackedNote(a.Worktree, untracked); note != "" {
		intro += "\n\n" + strings.TrimSpace(note) + " Copy over what the work needs, never a secret."
	}
	for _, e := range mv.tried { // carried on, so the next move leaves these out too
		intro += "\n" + stuckLeft + e
	}
	if words != "" {
		if w := []rune(words); len(w) > stuckWords {
			words = "…" + string(w[len(w)-stuckWords:])
		}
		intro += "\n\nIts last words:\n\n" + words
	}
	req := &v1.SpawnAgentRequest{Meta: &v1.RequestMeta{MutationId: mv.key + ":" + a.Id + ":" + ids.New("s", 8)},
		Slug: slug, Kind: pick.kind, Tier: tier, Model: pick.model, Effort: pick.effort, Base: head,
		Task: d.takeoverTask(r, a, intro), Why: mv.why, Reviews: a.ReviewBy, Risk: a.ReviewRisk,
		Security: a.Security, Plan: planning,
		About: "takes over " + a.Name + "'s work"} // used when the predecessor has none
	if planning {
		req.ExecTier = a.ExecTier
	}
	// A login named by hand, or the pinned one on the same CLI: naming it pins the successor to it.
	if mv.manual || a.AccountPinned && pick.kind == a.Kind {
		req.Account = pick.account
	}
	// With no parent to act as (a device's spawn in a run with no lead), meshd spawns as the lead chain does.
	actor := &v1.Actor{Id: meshdActor.Id, Name: meshdActor.Name, Class: v1.ActorClass_ACTOR_CLASS_DEVICE, RunId: a.RunId}
	if p, perr := r.GetAgent(parentID); perr == nil {
		actor = &v1.Actor{Class: ClassOf(p.Role), Id: p.Id, Name: p.Name, RunId: a.RunId} // its parent may lead this run from another
	}
	sctx := withDaemonPick(auth.WithActor(ctx, actor)) // the takeover pick above is routing's, not the parent's hand pick: it records no pin
	if d.holdsPrivate(r, a) {
		sctx = context.WithValue(sctx, paidOnlyCtxKey{}, true)
	}
	if !stopped(a) {
		sctx = withCapReplacing(sctx, a.Id)
	}
	return d.spawnSuccessor(sctx, a, req, true)
}

// workHead is the commit an agent's work is at: its worktree's HEAD, or its branch's once the worktree was removed.
func workHead(ctx context.Context, a *v1.Agent) (head string, files []string, err error) {
	if a.Worktree == "" {
		return a.BaseCommit, nil, nil
	}
	if _, err := os.Stat(a.Worktree); errors.Is(err, os.ErrNotExist) {
		head, err := gitRO(ctx, a.Repo, "rev-parse", "--verify", "refs/heads/"+a.Branch)
		return strings.TrimSpace(head), nil, err
	}
	files, head, err = worktreeState(ctx, a.Worktree)
	return head, files, err
}

// bringBack resumes an agent a switch stopped and could not replace: on its own model, in its conversation, with a
// message that says so and starts its next turn. It takes the place it just left, so the cap does not refuse it.
func (d *Daemon) bringBack(ctx context.Context, a *v1.Agent, pick stuckPick, head, lost string, cause error) error {
	err := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(a.Id)
		if err != nil {
			return err
		}
		if _, err := storeMessage(tx, cur, v1.MessageType_MESSAGE_TYPE_INFO, fmt.Sprintf("meshd stopped you to move your work to a successor on %s, "+
			"but the successor could not start (%v), so the work is still yours: carry on from where you were stopped. Your "+
			"uncommitted changes to tracked files are in the last commit of your branch (%s), and commands you had running ended.%s",
			pick.kind, cause, orDash(head), lost)); err != nil {
			return err
		}
		if _, err := d.revive(tx, cur, reviveSpec{why: "its switch to " + pick.kind + " failed", compact: "no", capShared: []string{capReplaces}}); err != nil {
			return err
		}
		return tx.PutAgent(cur)
	})
	if err == nil {
		d.deliverSoon(a.Id)
	}
	return err
}

// alertStuck tells a looping or stalled agent's lead what meshd could not do, once since `since`; the user when it
// has none.
func (d *Daemon) alertStuck(ctx context.Context, a *v1.Agent, loop loopRead, since time.Time, text string) {
	if !owesParent(a) {
		d.noticeStuck(ctx, a, stuckTitle(a, loop), text, since)
		return
	}
	var ring *v1.Message
	err := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) (err error) {
		ring, err = d.alertParentTx(tx, a, "stuck", text, since, false)
		return err
	})
	if err != nil {
		d.log.Warn("alerting about a stuck agent", "agent", a.Name, "err", err)
		return
	}
	if ring != nil {
		d.deliverSoon(ring.ToId)
	}
}

func (d *Daemon) noticeStuckRoot(ctx context.Context, a *v1.Agent, loop loopRead, since time.Time) {
	most := ", most " + loop.most()
	if loop.why != "" {
		most = ""
	}
	d.noticeStuck(ctx, a, stuckTitle(a, loop), fmt.Sprintf("The run's lead (%s, %s/%s) seems to be %s: %s%s. meshd does not move a lead: "+
		"look at its terminal.", a.Name, a.Kind, orDefaultModel(a.Model), loopWhat(loop), loop, most), since)
}

// stuckTitle is the user notification's title for a loop or no progress.
func stuckTitle(a *v1.Agent, loop loopRead) string {
	if loop.why != "" {
		return say.Say("{agent} is making no progress", a.Name)
	}
	return say.Say("{agent} is looping", a.Name)
}

// noticeStuck tells the user about a loop or no progress, once per episode (the progress time it started from).
func (d *Daemon) noticeStuck(ctx context.Context, a *v1.Agent, title, text string, since time.Time) {
	if d.push == nil {
		return
	}
	d.rt.mu.Lock()
	sent := d.rt.stuckNoticed[a.Id].Equal(since)
	d.rt.stuckNoticed[a.Id] = since
	d.rt.mu.Unlock()
	if sent {
		return
	}
	d.push.announce(ctx, &v1.Event{RunId: a.RunId, AgentId: a.Id}, &notice.Notice{
		Kind: notice.Notify, Title: title, Body: notice.Brief(text),
		AgentID: a.Id, Tab: notice.TabChat, ForUser: true, Tag: "stuck:" + a.Id})
}
