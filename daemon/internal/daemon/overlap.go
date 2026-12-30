package daemon

// Early warning for live workers of one run whose changes touch the same files: the daemon checks every
// overlapSweepEvery and, for a pair of live workers of one run in one repo that share changed files (committed or
// not; stacked pairs skipped), sends each worker one `[mesh overlap <otherId>]` info (told in its running turn
// through the busy channel, so no tool call is cut, and rung at its next prompt otherwise) telling it to settle order
// with the other, and gives its lead a quiet alert (one per
// worker per task). One note per pair per task (`delivery.overlap_notes`), so it holds across restarts and new shared
// files do not ring again.

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// overlapMark starts the daemon's `[mesh overlap <id>]` note. It is a [mesh ...] line, so the busy notice
// (busynotice.go) and the checkpoint episode measure from it, and latestUserPrompt leaves it out.
const overlapMark = "[mesh overlap "

// overlapSweepEvery is how often live workers' changes are compared for shared files.
const overlapSweepEvery = 2 * time.Minute

// overlapLoop scans for overlapping live workers now and then, until the daemon stops.
func (d *Daemon) overlapLoop(ctx context.Context) {
	t := time.NewTicker(overlapSweepEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			d.scanOverlaps(ctx)
		}
	}
}

// scanOverlaps checks live workers across open runs; off when delivery.overlap_notes is false.
func (d *Daemon) scanOverlaps(ctx context.Context) {
	r := d.store.Read(ctx)
	if !d.settingBool(r, "delivery.overlap_notes") {
		return
	}
	runs, err := r.ListRuns(false)
	if err != nil {
		d.log.Warn("overlap sweep: listing runs", "err", err)
		return
	}
	var agents []*v1.Agent
	for _, run := range runs {
		if ctx.Err() != nil {
			return
		}
		if d.recordingRun(r, run.Id) || d.isSetupRun(r, run.Id) || run.Setup || run.CreatedBy.GetClass() == v1.ActorClass_ACTOR_CLASS_HOST {
			continue
		}
		as, err := r.ListAgents(run.Id)
		if err != nil {
			d.log.Warn("overlap sweep: listing agents", "run", run.Id, "err", err)
			continue
		}
		agents = append(agents, as...)
	}
	d.scanAgentOverlaps(ctx, r, agents)
}

// scanAgentOverlaps compares live workers per repo (across open runs) and notes each overlapping pair.
func (d *Daemon) scanAgentOverlaps(ctx context.Context, r store.Reader, agents []*v1.Agent) {
	byRepo := map[string][]*v1.Agent{}
	for _, a := range agents {
		if a.Role != v1.AgentRole_AGENT_ROLE_WORKER || stopped(a) || a.Repo == "" || a.Branch == "" || !isDir(a.Worktree) {
			continue
		}
		byRepo[a.Repo] = append(byRepo[a.Repo], a)
	}
	repos := make([]string, 0, len(byRepo))
	for repo := range byRepo {
		repos = append(repos, repo)
	}
	sort.Strings(repos)
	for _, repo := range repos {
		if ctx.Err() != nil {
			return
		}
		ws := byRepo[repo]
		if len(ws) < 2 {
			continue
		}
		target := defaultBaseRO(ctx, repo)
		branches := map[string]conflictBranch{}
		tips := map[string]string{}
		for _, a := range ws {
			tip, err := gitRO(ctx, repo, "rev-parse", "--verify", "refs/heads/"+a.Branch)
			if err != nil {
				continue
			}
			branches[a.Id] = conflictBranch{repo: repo, worktree: a.Worktree, branch: a.Branch, base: a.BaseCommit, tip: tip, committed: tip != a.BaseCommit}
			tips[a.Branch] = tip
		}
		if len(branches) < 2 {
			continue
		}
		anc := newAncestry(repo, tips)
		ids := make([]string, 0, len(branches))
		for id := range branches {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		touched, warnings := touchedBranches(ctx, "overlap", anc, branches, ids, target)
		for _, w := range warnings {
			d.log.Debug("overlap sweep", "repo", repo, "warning", w)
		}
		for i, aid := range ids {
			for _, bid := range ids[i+1:] {
				if ctx.Err() != nil {
					return
				}
				s1, err := stacked(ctx, anc, branches[aid], branches[bid], target)
				if err != nil {
					continue
				}
				s2, err := stacked(ctx, anc, branches[bid], branches[aid], target)
				if err != nil || s1 || s2 {
					continue
				}
				ta, tb := touched[aid], touched[bid]
				var shared []string
				for f := range ta {
					if tb[f] {
						shared = append(shared, f)
					}
				}
				if len(shared) == 0 {
					continue
				}
				sort.Strings(shared)
				a1, err := r.GetAgent(aid)
				if err != nil {
					continue
				}
				a2, err := r.GetAgent(bid)
				if err != nil {
					continue
				}
				d.sendOverlapNote(ctx, a1, a2, shared)
				d.sendOverlapNote(ctx, a2, a1, shared)
			}
		}
	}
}

// overlapSafe strips control characters from text another worker controls (file names, names, about) and caps it, so
// an overlap note cannot carry instructions disguised as the daemon's own text.
func overlapSafe(s string, max int) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			r = ' '
		case r < 0x20 || r == 0x7f:
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if r := []rune(out); len(r) > max {
		out = string(r[:max]) + "…"
	}
	return out
}

// overlapNote is the info one worker gets about the other, and leadNote the quiet alert its lead gets.
func overlapNote(self, other *v1.Agent, shared []string, canAsk bool) (body, lead string) {
	files := make([]string, len(shared))
	for i, f := range shared {
		files[i] = overlapSafe(f, 80)
	}
	var more string
	if len(files) > 2 {
		more = fmt.Sprintf(" (+%d)", len(files)-2)
		files = files[:2]
	}
	otherName := overlapSafe(other.Name, 80)
	who := otherName
	if about := overlapSafe(other.About, 80); about != "" {
		who += " (" + about + ")"
	}
	ref := other.Id
	if other.RunId != "" && other.Name != "" {
		ref = other.RunId + "/" + other.Name
	}
	action := fmt.Sprintf("Send it one message to settle who changes what and who goes first (`mesh send %s --type question`); don't wait on a reply.", ref)
	if !canAsk {
		action = "Coordinate through your lead (a cross-run question is not available here); don't wait on a reply."
	}
	body = fmt.Sprintf("[mesh overlap %s] %s also changes: %s%s. %s",
		other.Id, who, strings.Join(files, ", "), more, action)
	lead = fmt.Sprintf("%s and %s both change %s%s; each was sent a `[mesh overlap]` note to settle order.",
		overlapSafe(self.Name, 80), otherName, strings.Join(files, ", "), more)
	return body, lead
}

// overlapTold reports whether an agent already got a `[mesh overlap <otherId>]` note since its current task.
func overlapTold(r store.Reader, selfID string, task *v1.Message, otherID string) (bool, error) {
	since := time.Time{}
	if task != nil && task.CreatedAt != nil {
		since = task.CreatedAt.AsTime()
	}
	msgs, err := r.Inbox(selfID, true)
	if err != nil {
		return false, err
	}
	head := overlapMark + otherID + "]"
	for _, m := range msgs {
		if m.From.GetId() == meshActor.Id && strings.HasPrefix(m.Body, head) && (m.CreatedAt == nil || !m.CreatedAt.AsTime().Before(since)) {
			return true, nil
		}
	}
	return false, nil
}

func (d *Daemon) overlapCanAsk(r store.Reader, self, other *v1.Agent) bool {
	if self == nil || other == nil {
		return false
	}
	if self.RunId == other.RunId {
		return true
	}
	if !d.settingBool(r, "delivery.cross_run_questions") {
		return false
	}
	if d.freeAgent(self) && (!d.trainingAcceptAll(r) || d.freeModelsOff(r, other.Repo) != "") {
		return false
	}
	return true
}

// sendOverlapNote stores one overlap note for self (unless it already has one about other since its current task) and
// its lead's quiet alert, and tells the note in the agent's running turn through the busy channel (never by typing,
// so no tool call is cut), ringing at its next prompt otherwise. The note is peer data, not an instruction.
func (d *Daemon) sendOverlapNote(ctx context.Context, self, other *v1.Agent, shared []string) {
	mu := d.agentLock(self.Id)
	mu.Lock()
	var stored, told *v1.Message
	err := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(self.Id)
		if err != nil {
			return err
		}
		otherCur, err := tx.GetAgent(other.Id)
		if err != nil {
			return err
		}
		if cur.Role != v1.AgentRole_AGENT_ROLE_WORKER || stopped(cur) || stopped(otherCur) {
			return nil
		}
		body, leadText := overlapNote(cur, otherCur, shared, d.overlapCanAsk(tx.Reader, cur, otherCur))
		task, _, err := currentTask(tx.Reader, cur)
		if err != nil {
			return err
		}
		toldNote, err := overlapTold(tx.Reader, cur.Id, task, otherCur.Id)
		if toldNote || err != nil {
			return err
		}
		if stored, err = storeMessage(tx, cur, v1.MessageType_MESSAGE_TYPE_INFO, body); err != nil {
			return err
		}
		since := time.Time{}
		if task != nil && task.CreatedAt != nil {
			since = task.CreatedAt.AsTime()
		}
		// One quiet alert per worker per task (alertParentTx dedups on kind + worker), however many workers it overlaps.
		told, err = d.alertParentTx(tx, cur, "overlap", leadText, since, true)
		return err
	})
	mu.Unlock()
	if err != nil {
		if ctx.Err() == nil {
			d.log.Warn("sending an overlap note", "agent", self.Name, "other", other.Name, "err", err)
		}
		return
	}
	if stored == nil {
		return
	}
	d.ringMsg(told)
	d.noticeInTurn(ctx, self, stored, false)
}
