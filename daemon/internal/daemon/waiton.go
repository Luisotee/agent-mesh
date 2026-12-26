package daemon

import (
	"context"
	"fmt"
	"strings"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// eventWaitPass ends the open event waits (`mesh send parent --type wait --on-pr <url>`) that the daemon can see end.
// It reads each waited-on PR by its URL (any repo, not only the waiter's own: `viewPR`), and when the PR merged, its
// checks passed (for `--on checks`), or it closed unmerged, wakes the worker with its wait's body as the next task. A
// wait the worker outlived (a later message of its own) is superseded; one nothing ended within `waitOnPRLimit` expires
// and tells its parent. An action that fails is kept open and tried at the next pass.
func (d *Daemon) eventWaitPass(ctx context.Context) {
	ctx = ghPatient(ctx) // paced by the gh read gate, like the PR watch
	r := d.store.Read(ctx)
	runs, err := r.ListRuns(true) // a closed run's waits end with it, below, so closed runs are read too
	if err != nil {
		return
	}
	for _, run := range runs {
		closed := run.Status != v1.RunStatus_RUN_STATUS_OPEN
		if !closed {
			delete(d.waitsOver, run.Id) // open, or open again
		} else if d.waitsOver[run.Id] {
			continue
		}
		msgs, err := r.RunMessages(run.Id, "", -1)
		if err != nil {
			continue
		}
		waits := openEventWaits(msgs)
		if closed && len(waits) == 0 {
			// Nothing is sent in a closed run, so it has no wait to end until it is opened again.
			if d.waitsOver == nil {
				d.waitsOver = map[string]bool{}
			}
			d.waitsOver[run.Id] = true
		}
		for _, w := range waits {
			if ctx.Err() != nil {
				return
			}
			if closed {
				// Nothing can wake a worker of a closed run (its messages are refused), so its wait ends with it.
				d.endEventWait(ctx, w, "run closed")
				continue
			}
			d.checkEventWait(ctx, w, msgs)
		}
	}
}

// openEventWaits lists the event waits not yet ended, one per waiter: its latest, when nothing of its own came after it.
func openEventWaits(msgs []*v1.Message) []*v1.Message {
	latest := map[string]*v1.Message{}
	for _, m := range msgs {
		if m.Type == v1.MessageType_MESSAGE_TYPE_WAIT && m.WaitOnPr != "" && m.WaitEnded == "" {
			if cur := latest[m.From.GetId()]; cur == nil || before(cur, m) {
				latest[m.From.GetId()] = m
			}
		}
	}
	var out []*v1.Message
	for _, w := range latest {
		out = append(out, w)
	}
	return out
}

// checkEventWait reads one open event wait's PR and acts when it ended.
func (d *Daemon) checkEventWait(ctx context.Context, w *v1.Message, msgs []*v1.Message) {
	r := d.store.Read(ctx)
	a, err := r.GetAgent(w.From.GetId())
	if err != nil || a == nil {
		return
	}
	if d.waitSuperseded(w, msgs) {
		d.endEventWait(ctx, w, "superseded")
		return
	}
	now := d.now()
	outcome := ""
	p, err := d.viewPR(ctx, a, w.WaitOnPr)
	switch {
	case err == nil && strings.EqualFold(p.State, "MERGED"):
		outcome = "merged"
	case err == nil && strings.EqualFold(p.State, "CLOSED"):
		outcome = "closed"
	case err == nil && w.WaitOn == "checks" && d.checksPassed(ctx, a, w.WaitOnPr, p):
		outcome = "checks passed @" + p.HeadRefOid
	case w.CreatedAt.AsTime().Add(waitOnPRLimit).Before(now):
		outcome = "expired"
	}
	if outcome == "" {
		if err != nil && ctx.Err() == nil {
			d.log.Debug("event wait", "agent", a.Name, "pr", w.WaitOnPr, "err", err)
		}
		return
	}
	if err := d.fireEventWait(ctx, a, w, outcome); err != nil {
		if ctx.Err() == nil {
			d.log.Warn("event wait", "agent", a.Name, "outcome", outcome, "err", err)
		}
		if w.CreatedAt.AsTime().Add(waitOnPRLimit).Before(now) {
			// The wake can't be delivered and the wait is at its cap: it expires now, and the parent is told once.
			if d.alertEventWait(ctx, a, w, "eventwait:"+w.Id+":expired", fmt.Sprintf("%s's wait on %s ended at its 7-day cap without its wake (%s) delivered, so it expired.", a.Name, w.WaitOnPr, outcome)) == nil {
				d.endEventWait(ctx, w, "expired")
			}
		}
		return // otherwise kept open: tried at the next pass
	}
	d.endEventWait(ctx, w, outcome)
}

// checksPassed reads a PR's checks as the PR feedback does: a check that failed without running its steps (checkRunsRan)
// is not a pass, and a failing one is not.
func (d *Daemon) checksPassed(ctx context.Context, a *v1.Agent, url string, p ghPRState) bool {
	m := prRepoRE.FindStringSubmatch(url)
	if m == nil {
		return false
	}
	ran := d.checkRunsRan(ctx, ghDir(a), m[1], p.HeadRefOid, p.Rollup)
	return checksWordWith(p.Rollup, ran) == "pass"
}

// waitSuperseded reports whether the waiter declared a newer event wait after this one: that one replaces it. Any
// other message of the waiter (a report, a question, an info, a plain wait) leaves the wait open, since the worker may
// report or ask while it waits; the wake then still comes when the PR ends.
func (d *Daemon) waitSuperseded(w *v1.Message, msgs []*v1.Message) bool {
	for _, m := range msgs {
		if m.From.GetId() == w.From.GetId() && m.ToId == w.ToId && m.WaitOnPr != "" && before(w, m) {
			return true
		}
	}
	return false
}

// fireEventWait sends the worker its wake (a task that resumes it, as the PR feedback does) or, for an expiry or a
// close, the note and the parent's alert. Idempotent per wait: the mutation id keeps a retried pass from waking twice.
func (d *Daemon) fireEventWait(ctx context.Context, a *v1.Agent, w *v1.Message, outcome string) error {
	mid := "eventwait:" + w.Id
	if outcome == "expired" {
		return d.alertEventWait(ctx, a, w, mid, fmt.Sprintf("%s waited on %s for 7 days and nothing ended the wait, so it expired.",
			a.Name, w.WaitOnPr))
	}
	body := fmt.Sprintf("PR %s %s; continue: %s", w.WaitOnPr, outcome, w.Body)
	if outcome == "closed" {
		body = fmt.Sprintf("PR %s was closed without merging, so your wait ends. Ask your parent (`mesh send parent --type question`) before you act on: %s", w.WaitOnPr, w.Body)
		if err := d.alertEventWait(ctx, a, w, mid+":alert", fmt.Sprintf("%s's wait on %s ended: the PR was closed without merging.", a.Name, w.WaitOnPr)); err != nil {
			return err
		}
	}
	_, err := d.SendMessage(auth.WithActor(ctx, meshActor), connect.NewRequest(&v1.SendMessageRequest{
		Meta: &v1.RequestMeta{MutationId: mid}, To: a.Id, Type: v1.MessageType_MESSAGE_TYPE_TASK,
		Body: "Direct task (no plan)\n\n" + body}))
	return err
}

// alertEventWait tells a worker's parent something about its wait (an info, which rings no doorbell unless it matters).
func (d *Daemon) alertEventWait(ctx context.Context, a *v1.Agent, w *v1.Message, mid, text string) error {
	if a.ParentId == "" {
		return nil
	}
	_, err := d.SendMessage(auth.WithActor(ctx, meshActor), connect.NewRequest(&v1.SendMessageRequest{
		Meta: &v1.RequestMeta{MutationId: mid}, To: a.ParentId, Type: v1.MessageType_MESSAGE_TYPE_INFO, Body: text}))
	return err
}

// endEventWait marks a wait ended, so no later pass acts on it again.
func (d *Daemon) endEventWait(ctx context.Context, w *v1.Message, outcome string) {
	err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		cur, err := tx.Reader.RunMessages(w.RunId, "", -1)
		if err != nil {
			return err
		}
		for _, m := range cur {
			if m.Id == w.Id {
				m = proto.Clone(m).(*v1.Message) // the list is shared
				m.WaitEnded = outcome
				return tx.PutMessage(m)
			}
		}
		return nil
	})
	if err != nil && ctx.Err() == nil {
		d.log.Warn("event wait end", "wait", w.Id, "err", err)
	}
}
