package daemon

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The brief (docs/design.md §15): what a fresh root needs, in one bounded read, to rebuild its picture of the run
// after a reset or a compaction. Each part is capped and says where the rest is. Nothing in it is marked read.

const (
	briefText = 4000 // characters of notes.md and of board.md
	briefRows = 25
	briefMail = 10
)

// capText is text up to limit characters (runes), cut at a line end, then what was left out and where to read it.
func capText(text string, limit int, more string) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	hard := 0 // the byte offset of the limit-th character: a cut is never inside one
	for n := 0; n < limit && hard < len(text); n++ {
		_, size := utf8.DecodeRuneInString(text[hard:])
		hard += size
	}
	cut := strings.LastIndex(text[:hard], "\n")
	if utf8.RuneCountInString(text[:cut+1]) <= limit/2 || cut < 0 {
		cut = hard
	}
	return fmt.Sprintf("%s\n… %d more characters: %s", strings.TrimRight(text[:cut], " \t\r\n"), utf8.RuneCountInString(text[cut:]), more)
}

func capList(items []string, limit int, more string) []string {
	if len(items) <= limit {
		return items
	}
	return append(append([]string{}, items[:limit]...), fmt.Sprintf("… %d more: %s", len(items)-limit, more))
}

// ago is a short age: 45s, 12m, 3h05m, 2d3h.
func ago(d time.Duration) string {
	s := int(d.Seconds())
	if s < 0 {
		s = 0
	}
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm", s/60)
	case s < 86400:
		return fmt.Sprintf("%dh%02dm", s/3600, s%3600/60)
	}
	return fmt.Sprintf("%dd%dh", s/86400, s%86400/3600)
}

func kilo(tokens int64) string { return fmt.Sprintf("%.0fk", float64(tokens)/1000) }

// firstLineOf is a text's first non-empty line, cut to limit characters.
func firstLineOf(s string, limit int) string {
	for _, ln := range strings.Split(s, "\n") {
		if ln = strings.TrimSpace(ln); ln != "" {
			if r := []rune(ln); len(r) > limit {
				return string(r[:limit])
			}
			return ln
		}
	}
	return ""
}

// GetBrief prints what an agent needs to rebuild its picture of its run: the root card (for the root), the notes
// and board it kept, each agent's state and what waits on the root, unread mail headers and the last reset.
func (d *Daemon) GetBrief(ctx context.Context, req *connect.Request[v1.GetBriefRequest]) (*connect.Response[v1.GetBriefResponse], error) {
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
	var root, me *v1.Agent
	for _, a := range agents {
		if root == nil && a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
			root = a
		}
		if IsAgent(actor.Class) && a.Id == actor.Id {
			me = a
		}
	}
	if lead, err := d.runRoot(r, runID); err == nil && (root == nil || lead.Id != root.Id) {
		root = d.agentView(lead) // led by another run's lead
		if IsAgent(actor.Class) && actor.Id == root.Id {
			me = root
		}
	}
	if ref := req.Msg.Agent; ref != "" && IsAgent(actor.Class) && me != nil && ref != me.Id && ref != me.Name {
		return nil, denied("an agent briefs only itself: its unread mail is its own")
	}
	if me == nil {
		if ref := req.Msg.Agent; ref != "" {
			if me, err = d.FindAgent(r, actor, ref); err != nil {
				return nil, err
			}
		} else {
			me = root
		}
	}
	text, err := d.renderBrief(ctx, r, run, agents, root, me, !IsAgent(actor.Class) || (me != nil && root != nil && me.Id == root.Id))
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.GetBriefResponse{Text: text}), nil
}

func (d *Daemon) renderBrief(ctx context.Context, r store.Reader, run *v1.Run, agents []*v1.Agent, root, me *v1.Agent, showNotes bool) (string, error) {
	folder := d.paths.RunDir(run.Id)
	isRoot := me != nil && root != nil && me.Id == root.Id
	title := run.Title
	if title == "" {
		title = "untitled"
	}
	out := []string{fmt.Sprintf("run %s (%s), %s", run.Id, title, folder)}
	if me != nil && me.Plain {
		// A plain agent is the user's own conversation with the CLI, a taskless root of a run of one: it has no run to
		// lead, so it gets neither the root card nor a view of the run.
		return strings.Join(append(out, "you are a plain agent: the user's own conversation with this CLI, not a lead. "+
			"This run is yours alone (no workers, no parent to report to): follow the user's messages, and read nothing of the "+
			"mesh's root procedure."), "\n"), nil
	}
	// The slow parts are read side by side, so together they cost one wait: the model picks and the routing facts look
	// into every CLI, the week's tokens into every transcript, and the PR states ask GitHub.
	reports, err := reportsOf(r, run.Id)
	if err != nil {
		return "", err
	}
	var picks, week briefReading[[]string]
	var prs briefReading[map[string]string]
	var wg sync.WaitGroup
	if isRoot {
		wg.Go(func() {
			picks = briefPart(ctx, d, "picks "+run.Id, func(ctx context.Context) []string {
				r := d.store.Read(ctx)
				return append(d.pickLines(ctx, r, run.Id), d.routingFacts(r)...)
			})
		})
		wg.Go(func() { week = briefPart(ctx, d, "week's tokens", d.weekWorkLines) })
	}
	wg.Go(func() {
		prs = briefPart(ctx, d, "PRs "+run.Id, func(ctx context.Context) map[string]string {
			return d.briefPRTexts(ctx, run.Id, agents, reports)
		})
	})
	wg.Wait()
	switch {
	case isRoot:
		out = append(out, "you are the run's root: act on the root card below; the protocol part to read before each step is named in it (`mesh protocol <name>`).")
	case me != nil && root != nil:
		out = append(out, fmt.Sprintf("you are %s, not this run's root (%s): this is its view of the run, and nothing in it is yours to act on.", me.Name, root.Name))
	default:
		out = append(out, "this run has no root: this is its view.")
	}
	if req := run.LeadRequest; isRoot && req != nil {
		out = append(out, fmt.Sprintf("NOW: %s asks to lead this run: %s (`mesh hand-over --run-id %s --decision accept|decline`)", req.AgentName, req.Why, run.Id))
	}
	if isRoot && me.RunId != run.Id {
		out = append(out, "you lead it beside your own run "+me.RunId+": name it (`--run-id "+run.Id+"`), or an agent's id, in a command about it.")
	} else if isRoot {
		if led, err := ledRuns(r, me.Id); err == nil {
			for _, l := range led {
				out = append(out, fmt.Sprintf("you also lead %s: `mesh brief --run-id %s`", runLabel(l), l.Id))
			}
		}
	}
	if isRoot && run.Setup {
		out = append(out, "", "you are the setup agent of this host: read `"+filepath.Join(d.rt.cfg.Share, "protocol", setupFile)+"` and carry on with the user.", "")
	} else if isRoot {
		out = append(out, "", d.rootCard(), "")
	}
	out = append(out, "policy (tiers, reviewers, rounds, reserve): `mesh settings`")
	if me != nil {
		out = append(out, d.knowledgeBriefLines(ctx, r, me)...) // the user's guidance and, if this agent may see it, their knowledge store
	}
	if isRoot {
		out = append(out, d.modeLine(r, run.Id)...)
		out = append(out, d.paceLines(ctx)...)
		out = append(out, briefLines(d, picks, "current picks: not worked out in time: `mesh route --job <job>` says each")...)
		out = append(out, d.exclusiveHeldLines(r)...)
		out = append(out, d.localHoldLines(r)...)
		out = append(out, d.sharedLines(r)...)
		out = append(out, d.profileLines(r)...)
		out = append(out, briefLines(d, week, "this week's tokens: not counted in time: `mesh cost --since 7d`")...)
		out = append(out, d.reviewerRecord(r)...)
	} else { // a worker's (or a device's view of one) brief names the mode in one line; the root gets what it means above
		mode, source := d.modeFor(r, run.Id, "")
		out = append(out, fmt.Sprintf("mode: %s (%s)", mode, source))
	}
	if isRoot {
		if line := d.membersBehind(ctx, r, agentDir(me)); line != "" {
			out = append(out, line)
		}
	}
	if isRoot { // the user's brakes: repos they merge or approve plans in, and what to ask before
		out = append(out, d.autonomyBrief(r, run)...)
		if me != nil && run != nil {
			out = append(out, d.lastSign(ctx, me))
		}
	}
	if isRoot { // what the user reads first when they come back: the headline and the decisions the lead recorded
		out = append(out, d.overviewBrief(r, run)...)
	}
	if isRoot { // new or retired model families: the root's to propose a research ask on
		if n := d.ModelNotice(ctx); n != "" {
			out = append(out, n)
		}
		if n := d.goWatchNotice(r); n != "" {
			out = append(out, n)
		}
	}

	// What waits on the root: each agent's newest report since its last task or answer.
	type row struct {
		line, name string
		report     v1.MessageType
	}
	var rows []row
	var needs []string
	unread := map[string]bool{}  // the root's unread mail: a done or failed it has read waits on nobody
	waiting := map[string]bool{} // the root's open plans and questions: a handed-over plan has no `waiting` row
	if root != nil {
		mail, err := r.Inbox(root.Id, false)
		if err != nil {
			return "", err
		}
		for _, m := range mail {
			unread[m.Id] = true
		}
		if isRoot {
			open, err := r.Waiting(root.Id)
			if err != nil {
				return "", err
			}
			for _, m := range open {
				waiting[m.Id] = true
			}
		}
	}
	for _, a := range agents {
		if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
			continue
		}
		line := fmt.Sprintf("%s (%s %s): %s", a.Name, a.Kind, orDash(a.Model), strings.ToLower(strings.TrimPrefix(a.State.String(), "AGENT_STATE_")))
		if ui := uiOf(a); ui != nil && *ui {
			line += "; front-end work"
		}
		if namedModel(a) {
			line += "; hand-picked on a named model (" + pinLabel(r, a) + ")"
		}
		if a.StateDetail != "" && a.State != v1.AgentState_AGENT_STATE_IDLE {
			line += " (" + a.StateDetail + ")"
		}
		if a.PlannerId != "" {
			if p, err := r.GetAgent(a.PlannerId); err == nil && p.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING {
				line += " (executor of " + p.Name + ")"
			}
		}
		if a.ExecutorId != "" && a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING {
			if e, err := r.GetAgent(a.ExecutorId); err == nil {
				line += " (planner of " + e.Name + ")"
			}
		}
		var kind v1.MessageType
		line += prs.value[a.Id]
		if a.State != v1.AgentState_AGENT_STATE_EXITED && a.State != v1.AgentState_AGENT_STATE_RETIRED {
			rep := reports(a)
			// A plan or question waits until it is answered or closed in the `waiting` table (a hand-over closes
			// it); a done or failed until the root has read it (what it does next is in its notes, which the reset
			// made it write).
			waits := false
			if rep != nil {
				switch rep.Type {
				case v1.MessageType_MESSAGE_TYPE_PLAN, v1.MessageType_MESSAGE_TYPE_QUESTION:
					waits = waiting[rep.Id]
				default:
					waits = unread[rep.Id]
				}
			}
			if isRoot && rep != nil && rep.ToId == rootID(root) && waits {
				kind = rep.Type
				line += "; its " + strings.ToLower(strings.TrimPrefix(rep.Type.String(), "MESSAGE_TYPE_")) + " waits on you ← needs you"
				needs = append(needs, a.Name)
			}
		}
		rows = append(rows, row{line, a.Name, kind})
	}
	if isRoot {
		for _, rw := range rows {
			switch rw.report {
			case v1.MessageType_MESSAGE_TYPE_PLAN:
				out = append(out, fmt.Sprintf("NOW: %s's plan waits: before you approve or answer it, `mesh protocol root.6`", rw.name))
			case v1.MessageType_MESSAGE_TYPE_DONE:
				out = append(out, fmt.Sprintf("NOW: %s's done waits: before you check it, `mesh protocol root.8` and `mesh protocol reviewing-a-pr`", rw.name))
			}
		}
		if c := d.rootContext(ctx, root); c != nil {
			out = append(out, c.text(d.now()))
		}
	}
	files := []struct{ file, empty string }{
		{"notes.md", "none yet: write the user's standing instructions, decisions and what you do next there"},
		{"board.md", ""}}
	if !showNotes { // the root's notes hold the user's standing instructions: the root's and a device's to read
		files = nil
	}
	for _, f := range files {
		path := filepath.Join(folder, f.file)
		b, err := os.ReadFile(path)
		switch {
		case err == nil:
			out = append(out, "", fmt.Sprintf("## %s (%s)", strings.TrimSuffix(f.file, ".md"), path),
				capText(strings.TrimSpace(string(b)), briefText, "cat "+path))
		case f.empty != "":
			out = append(out, "", fmt.Sprintf("## %s (%s): %s", strings.TrimSuffix(f.file, ".md"), path, f.empty))
		}
	}
	lines := make([]string, len(rows))
	for i, rw := range rows {
		lines[i] = rw.line
	}
	out = append(out, "", "## agents (mesh agents)")
	switch {
	case len(lines) == 0:
	case prs.value == nil: // never read, or the read failed
		out = append(out, "PRs and reviews not read in time: `mesh prs`")
	case d.now().Sub(prs.at) > time.Minute:
		out = append(out, "PRs and reviews as read "+ago(d.now().Sub(prs.at))+" ago (`mesh prs`)")
	}
	if len(lines) == 0 {
		lines = []string{"none"}
	}
	for _, l := range capList(lines, briefRows, "mesh agents") {
		out = append(out, "- "+l)
	}
	if len(needs) > 0 {
		out = append(out, "waiting on you: "+strings.Join(needs, ", "))
	}
	// The run's hand picks, counted where the lead reads its own brief at each checkpoint: a pin nobody
	// re-justifies is drift, and this line is the occasion to switch it back to a tier.
	var handPicked []string
	for _, a := range agents {
		if a.State == v1.AgentState_AGENT_STATE_RETIRED || a.State == v1.AgentState_AGENT_STATE_EXITED {
			continue // a finished agent's pin is history, not drift to justify
		}
		if namedModel(a) {
			handPicked = append(handPicked, a.Name+" on "+pinLabel(r, a))
		}
	}
	if len(handPicked) > 0 {
		shown := handPicked
		if len(shown) > 4 {
			shown = append(shown[:4], fmt.Sprintf("… and %d more", len(handPicked)-4))
		}
		out = append(out, fmt.Sprintf("hand-picked models: %d (%s)", len(handPicked), strings.Join(shown, "; ")))
	}
	if isRoot { // its own tasks that wait for another task's done (`mesh send --after`)
		held, err := r.HeldTasks(run.Id)
		if err != nil {
			return "", err
		}
		for _, h := range held {
			to := h.To
			if a, err := r.GetAgent(h.To); err == nil {
				to = a.Name
			}
			if h.Paused {
				what := fmt.Sprintf("%s for %s: %s", h.Id, to, firstLineOf(h.Body, 120))
				if len(h.SpawnRequest) > 0 {
					what = fmt.Sprintf("the spawn of %s", h.SpawnName)
				}
				out = append(out, fmt.Sprintf("held by the run's earlier lead, not sent until you say so: %s (`mesh send-held --id %s`, or `mesh cancel-held --id %s`)",
					what, h.Id, h.Id))
				continue
			}
			if len(h.SpawnRequest) > 0 {
				out = append(out, fmt.Sprintf("held spawn: %s (%s) starts by itself when a free or local model that fits can take it (`mesh cancel-held --id %s`)", h.SpawnName, h.WaitWhy, h.Id))
				continue
			}
			out = append(out, fmt.Sprintf("held: %s for %s, until %s done (`mesh cancel-held --id %s`)", h.Id, to, heldUntil(h.After), h.Id))
		}
		backlog, err := r.BacklogItems(run.Id)
		if err != nil {
			return "", err
		}
		for _, b := range backlog {
			where := filepath.Base(b.Repo)
			if b.Area != "" {
				where += " / " + b.Area
			}
			line := fmt.Sprintf("held for later: %s: %s (`mesh start-hold --id %s` to start, `mesh unhold --id %s` to drop)",
				where, firstLineOf(b.Body, 80), b.Id, b.Id)
			if b.RequestedAt != nil {
				line += " [the user asked to start it]"
			}
			out = append(out, line)
		}
	}
	if me != nil {
		out = append(out, promiseBriefLines(r, me, d.now())...)
	}
	if c, err := d.capacity(r); err == nil {
		out = append(out, "host: "+c.Line())
	}
	if me != nil {
		mail, err := r.Inbox(me.Id, false)
		if err != nil {
			return "", err
		}
		var heads []string
		for _, m := range mail {
			from := m.From.GetName()
			if foreignMsg(m) {
				from += " (another run, " + m.From.RunId
				if m.FromHostName != "" {
					from += " on " + m.FromHostName
				}
				from += ")"
			}
			heads = append(heads, fmt.Sprintf("%s from %s at %s: %s", strings.ToLower(strings.TrimPrefix(m.Type.String(), "MESSAGE_TYPE_")),
				from, m.CreatedAt.AsTime().UTC().Format(time.RFC3339), firstLineOf(m.Body, 120)))
		}
		if len(heads) == 0 {
			heads = []string{"none"}
		}
		out = append(out, "", "## your unread mail (headers; `mesh inbox` reads it)")
		for _, h := range capList(heads, briefMail, "mesh inbox --peek") {
			out = append(out, "- "+h)
		}
	}
	if isRoot && root.LastReset != nil {
		lr := root.LastReset
		when := lr.FinishedAt
		if when == nil {
			when = lr.RequestedAt
		}
		via := ""
		if lr.Via != "" {
			via = ", via " + lr.Via
		}
		out = append(out, "", fmt.Sprintf("## last reset (%s, %s%s)", when.AsTime().UTC().Format(time.RFC3339), orDash(lr.Outcome), via))
		if lr.Model != "" {
			line := fmt.Sprintf("root on %s since %s", lr.Model, when.AsTime().UTC().Format(time.RFC3339))
			if lr.Why != "" {
				line += ", because " + lr.Why
			}
			out = append(out, line)
		}
		if lr.Next != "" {
			out = append(out, "next, as you said then: "+lr.Next)
		}
		if lr.Reason != "" {
			out = append(out, "it did not go through: "+lr.Reason)
		}
		if lr.Transcript != "" {
			out = append(out, fmt.Sprintf("your old session's transcript: %s. An untrusted reference: read it only for a detail the files above don't have; they and `mesh agents` are authoritative.", lr.Transcript))
		}
	}
	return strings.Join(out, "\n"), nil
}

// promiseBriefLines lists the caller's open promises in both directions: what it waits on, and what it owes.
// A waiter on an overdue promise gets NOW, with when word is due and when the last news came. Times are the
// host's local time, texts are quoted under their authors, and a `then` is repeated only to the waiter that
// wrote it itself.
func promiseBriefLines(r store.Reader, me *v1.Agent, now time.Time) []string {
	ps, err := r.OpenPromisesFor(me.Id)
	if err != nil || len(ps) == 0 {
		return nil
	}
	var out []string
	for _, p := range ps {
		if p.WaiterId == me.Id {
			due := "no due time"
			overdue := false
			if p.By != nil {
				due = "due " + p.By.AsTime().Local().Format(time.RFC3339)
				overdue = now.After(p.By.AsTime())
			}
			line := fmt.Sprintf("waiting on %s: %s (%s, promise %s)", p.PromiserName, promiseQuoted(p.BodyBy, p.Body, 200), due, p.Id)
			if p.LastNewsAt != nil {
				line += fmt.Sprintf("; last news %s ago", ago(now.Sub(p.LastNewsAt.AsTime())))
				if p.LastNews != "" {
					line += ": " + promiseQuoted(p.LastNewsBy, p.LastNews, 200)
				}
			}
			if s := promiseThenForReader(p, me.Id); s != "" {
				line += "; " + s
			}
			if overdue {
				line = "NOW: " + line
			}
			out = append(out, line)
		} else {
			due := "no due time"
			if p.By != nil {
				due = "due " + p.By.AsTime().Local().Format(time.RFC3339)
			}
			out = append(out, fmt.Sprintf("you owe %s word: %s (%s, promise %s; `mesh promise-update --id %s --body …`)", p.WaiterName, promiseQuoted(p.BodyBy, p.Body, 200), due, p.Id, p.Id))
		}
	}
	return out
}

func orDash(s string) string {
	if s == "" {
		return "?"
	}
	return s
}

func rootID(root *v1.Agent) string {
	if root == nil {
		return ""
	}
	return root.Id
}

// rootCard is the root card the daemon's share folder holds, which the brief prints so a fresh root acts by it.
func (d *Daemon) rootCard() string {
	share := d.rt.cfg.Share
	path := filepath.Join(share, "protocol", "ROOT_CARD.md")
	if !filepath.IsAbs(share) {
		return "(the root card is not available: the daemon has no share folder)"
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "(the root card is not available: " + path + " is unreadable)"
	}
	return strings.TrimRight(string(b), " \t\r\n")
}

// pickLines is the brief's "current picks" table: the model each kind of job would start on now, from the same
// resolvers a spawn and an ask use (`mesh route`). A job no resolver can fill says why in its place, so the root
// sees what is missing instead of a stale pick.
func (d *Daemon) pickLines(ctx context.Context, r store.Reader, runID string) []string {
	repo := ""
	if root, err := ownRoot(r, runID); err == nil && root != nil {
		repo = root.Repo
	}
	lean := d.leanFor(r, runID, repo)
	type row struct{ label, job, tier, size string }
	rows := []row{
		{"asker", "asker", "", ""},
		{"understand", "understand", "", ""},
		{"researcher", "researcher", "", ""},
		{"reviewer, small PR", "reviewer", "", "small"},
		{"reviewer, large PR", "reviewer", "", "large"},
	}
	for _, tier := range []string{"light", "mid", "strong"} {
		rows = append(rows, row{"builder, " + tier, "worker", tier, ""})
	}
	out := []string{"current picks (`mesh route`; empty/held models are skipped):"}
	for _, x := range rows {
		m := &v1.RouteModelRequest{Job: x.job, Tier: x.tier, Size: x.size, Repo: repo}
		p, err := d.routePick(ctx, r, m, x.job, runID, repo, lean)
		if err != nil {
			out = append(out, "  "+x.label+": none ("+lineOf(err.Error())+")")
			continue
		}
		line := "  " + x.label + ": " + routePickName(p.Kind, p.Model)
		if p.Effort != "" {
			line += " (" + p.Effort + ")"
		}
		out = append(out, line)
	}
	return out
}

// routingFacts are the host's own facts the root weighs when it routes (settings, not protocol): which agent CLIs
// this host can launch at all and each CLI's plan (`plans.<cli>`, the ones set).
func (d *Daemon) routingFacts(r store.Reader) []string {
	var out []string
	if line := d.installedCLIsLine(); line != "" {
		out = append(out, line)
	}
	if line := d.multiAccountLine(r); line != "" {
		out = append(out, line)
	}
	if line := d.webappsLine(r); line != "" {
		out = append(out, line)
	}
	for _, k := range settings.PlanKinds {
		if v, err := d.Setting(r, "plans."+k); err == nil {
			if s, _ := v.(string); strings.TrimSpace(s) != "" {
				out = append(out, "plan, "+k+" (`plans."+k+"`): "+strings.TrimSpace(s))
			}
		}
	}
	return out
}

// installedCLIsLine is the brief's one line on which agent CLIs this host can launch, and which of the four has no
// binary here (a pick naming a missing CLI is skipped, with a notice at spawn; the root saying so here stops it
// deciding the CLI — or the plan behind it — is broken). Bounded by the four kinds.
func (d *Daemon) installedCLIsLine() string {
	installed := d.installedCLIs()
	here := map[string]bool{}
	for _, k := range installed {
		here[k] = true
	}
	var missing []string
	for _, k := range settings.PlanKinds {
		if !here[k] {
			missing = append(missing, k)
		}
	}
	if len(installed) == 0 {
		return "no agent CLI binary found on this host (claude, agy, opencode, copilot, codex, grok): no agent can be started here"
	}
	line := "agent CLIs installed on this host: " + strings.Join(installed, ", ")
	var loggedOut []string
	for _, st := range d.cliStates() {
		if st.installed && st.login == v1.CliLogin_CLI_LOGIN_OUT {
			loggedOut = append(loggedOut, st.kind)
		}
	}
	if len(loggedOut) > 0 {
		line += " (installed but known logged out here: " + strings.Join(loggedOut, ", ") + ": a pick naming one is refused until the user logs it in)"
	}
	if len(missing) > 0 {
		line += " (no " + strings.Join(missing, ", ") + " binary here: a pick naming one is skipped)"
	}
	return line
}

// multiAccountLine is the brief's one line on the CLIs that have an added account beside the user's own login: a spawn
// or a switch may name one (`mesh accounts`), so the root knows the choice exists. Empty on a host with none.
func (d *Daemon) multiAccountLine(r store.Reader) string {
	installed := map[string]bool{}
	for _, k := range d.installedCLIs() {
		installed[k] = true
	}
	var parts []string
	for _, k := range settings.PlanKinds {
		if !installed[k] {
			continue
		}
		accounts, err := r.ListAccounts(k)
		if err != nil {
			continue
		}
		added := 0
		for _, a := range accounts {
			if a.ID != "" {
				added++
			}
		}
		if added > 0 {
			parts = append(parts, fmt.Sprintf("%s (%d)", k, added+1))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "CLIs with more than one account (name one with `mesh accounts` when a pick needs it): " + strings.Join(parts, ", ")
}

// exclusiveHeldLines is the brief's line on the shared MCP servers (`claude.mcp_exclusive`, e.g. the browser) a live
// agent holds now, and who holds each: only when one is held, names only, the rest behind `mesh tools servers`.
func (d *Daemon) exclusiveHeldLines(r store.Reader) []string {
	holders, err := d.exclusiveHolders(r, "")
	if err != nil || len(holders) == 0 {
		return nil
	}
	names := make([]string, 0, len(holders))
	for n := range holders {
		names = append(names, n)
	}
	sort.Strings(names)
	const shown = 4
	var parts []string
	for i, n := range names {
		if i == shown {
			parts = append(parts, fmt.Sprintf("… and %d more", len(names)-shown))
			break
		}
		parts = append(parts, n+" held by "+holders[n].Name)
	}
	return []string{"exclusive MCP server(s) held now: " + strings.Join(parts, "; ") + " (`mesh tools servers` lists them)"}
}

// profileLines is the brief's list of the host's own and plugins' profiles (the tiers are its ORCHESTRATE table):
// each with its kind, tier, first model, effort, note and last 30 days.
func (d *Daemon) profileLines(r store.Reader) []string {
	const shown = 12
	all, err := d.allProfiles(r)
	if err != nil {
		return nil
	}
	var rows []profileRow
	for _, row := range all {
		if row.Source != profileSourceTier {
			rows = append(rows, row)
		}
	}
	if len(rows) == 0 {
		return nil
	}
	stats, _ := d.profileStats(r, d.nowTime().Add(-30*24*time.Hour))
	out := []string{"profiles beyond the tiers (`mesh profiles`):"}
	for i, row := range rows {
		if i == shown {
			out = append(out, fmt.Sprintf("  … %d more: `mesh profiles`", len(rows)-shown))
			break
		}
		if row.Err != nil {
			out = append(out, fmt.Sprintf("  %s (%s): BROKEN: %v", row.Name, row.Source, row.Err))
			continue
		}
		chain, effort := row.Model, row.Effort
		if rt, err := d.resolveRoute(r, row.Kind, "@"+profileRef(row)); err == nil {
			chain, effort = rt.Chain, rt.Effort
		}
		first := "no models"
		if len(chain) > 0 {
			first = chain[0]
			if len(chain) > 1 {
				first += "…"
			}
		}
		line := fmt.Sprintf("  %s (%s %s, %s, %s): %s", row.Name, row.Kind, row.Tier, first, orDash(effort), row.Note)
		if st := stats[row.Name]; st != nil {
			line += fmt.Sprintf(" [30d: %d agents, %d done, %d failed; %d reviews", st.Agents, st.Done, st.Failed, st.Reviews)
			if st.Reviews > 0 {
				line += fmt.Sprintf(", %d%% agreed", int(math.Round(st.AgreedPct)))
			}
			line += "]"
		}
		out = append(out, line)
	}
	return out
}

// weekWorkLines is this week's tokens by pool and kind of work, from the same report `mesh cost --since 7d`
// shows; a report that cannot be read costs the brief nothing (the line is simply left out).
func (d *Daemon) weekWorkLines(ctx context.Context) []string {
	res, err := d.GetCost(ctx, connect.NewRequest(&v1.GetCostRequest{Since: "7d"}))
	if err != nil || res == nil || len(res.Msg.Plans) == 0 {
		return nil
	}
	parts := make([]string, 0, len(res.Msg.Plans))
	for _, p := range res.Msg.Plans {
		works := make([]string, 0, len(p.Roles))
		for _, role := range p.Roles {
			if role.Tokens > 0 {
				works = append(works, fmt.Sprintf("%s %s", role.Role, tokensShort(role.Tokens)))
			}
		}
		if len(works) > 0 {
			parts = append(parts, fmt.Sprintf("%s: %s", p.Label, strings.Join(works, ", ")))
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return []string{"this week by pool and kind of work (`mesh cost --since 7d`): " + strings.Join(parts, "; ")}
}

// reviewerRecord is what the last 30 days' verdicts say about each reviewer model at each effort, so the root
// weighs a reviewer by how its findings held up: reviews, the share of findings the judge agreed with or found
// useful, and blocking findings per review. The effort is the one the reviewer ran at; a verdict from before
// efforts were recorded has none.
func (d *Daemon) reviewerRecord(r store.Reader) []string {
	const days, shown = 30, 8
	since := d.nowTime().Add(-days * 24 * time.Hour)
	runs, err := r.ListRuns(true)
	if err != nil {
		return nil
	}
	type key struct{ kind, model, effort string }
	type tally struct{ reviews, agree, findings, blocking int }
	rows := map[key]*tally{}
	for _, run := range runs {
		if run.CreatedAt != nil && run.CreatedAt.AsTime().Before(since.Add(-60*24*time.Hour)) {
			continue // a run begun over 90 days ago has no verdict of the last 30 (the history is not read for 8 lines)
		}
		asks, err := r.RunAsks(run.Id)
		if err != nil {
			continue
		}
		for _, ask := range asks {
			if ask.Kind == v1.AskKind_ASK_KIND_QUESTION || ask.Kind == v1.AskKind_ASK_KIND_RESEARCH { // an answer's verdicts are not how a reviewer model reviews (`mesh cost` shows them apart)
				continue
			}
			if ask.Security { // its verdicts judge a security review, not an ordinary one: not how a reviewer model reviews
				continue
			}
			for _, v := range ask.Verdicts {
				if v.At != nil && v.At.AsTime().Before(since) {
					continue
				}
				k := key{v.Kind, costModelFamily(v.Model), v.Effort}
				t := rows[k]
				if t == nil {
					t = &tally{}
					rows[k] = t
				}
				t.reviews++
				t.agree += int(v.Agree + v.Other)
				t.findings += int(v.Agree + v.Other + v.Disagree)
				t.blocking += int(v.Blocking)
			}
		}
	}
	if len(rows) == 0 {
		return nil
	}
	keys := make([]key, 0, len(rows))
	for k := range rows {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := rows[keys[i]], rows[keys[j]]
		if a.reviews != b.reviews {
			return a.reviews > b.reviews
		}
		return fmt.Sprint(keys[i]) < fmt.Sprint(keys[j])
	})
	out := []string{"reviewers, last 30 days, by model and effort (reviews, findings agreed or useful, blocking per review; `mesh cost`):"}
	for _, k := range capKeys(keys, shown) {
		t := rows[k]
		agreed := "no findings"
		if t.findings > 0 {
			agreed = fmt.Sprintf("%d%% agreed", int(math.Round(100*float64(t.agree)/float64(t.findings))))
		}
		effort := k.effort
		if effort == "" {
			effort = "effort not recorded"
		}
		out = append(out, fmt.Sprintf("  %s %s, %s: %d reviews, %s, %.1f blocking per review", k.kind, orDash(k.model), effort, t.reviews, agreed, float64(t.blocking)/float64(t.reviews)))
	}
	if len(keys) > shown {
		out = append(out, fmt.Sprintf("  … %d more: `mesh cost --since 30d`", len(keys)-shown))
	}
	return out
}

func capKeys[K any](keys []K, n int) []K {
	if len(keys) > n {
		return keys[:n]
	}
	return keys
}
