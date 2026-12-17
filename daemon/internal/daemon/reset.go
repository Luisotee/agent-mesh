package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Root reset (docs/design.md §15). A root's conversation grows for the whole run, and every turn re-reads it; once
// it is big and its cache has gone cold, a fresh session that rebuilds from the run's notes (`mesh brief`) is
// cheaper. Only `mesh reset` asks for one: the mesh never resets a root by itself, a root compacts as its CLI does.
//
// The daemon owns the root's terminal, so a reset is a step of `deliver`, under the agent's lock like a doorbell
// or a reopen: wait until the root is at its prompt with nobody typing, then relaunch it lean in a fresh
// conversation (a reopen with Fresh set), or type `/clear` (or `/compact`), then type the bootstrap line that
// tells it to run `mesh brief`. A reset never leaves the root without a process.

const (
	// resetConfirmWait is how long a reset waits for its `/clear` to show as a new session, or its fresh process
	// to come up at its prompt.
	resetConfirmWait = 120 * time.Second
	// clearSettle is how long after a `/clear` typed into an agy root its bootstrap waits (agy reports no new
	// conversation until its next turn).
	clearSettle = 3 * time.Second
)

// ResetTimings overrides the reset's timings (zero: the default); for tests.
type ResetTimings struct {
	Confirm, Settle time.Duration
}

func (d *Daemon) resetTimings() ResetTimings {
	t := d.rt.cfg.Reset
	t.Confirm = orDuration(t.Confirm, resetConfirmWait)
	t.Settle = orDuration(t.Settle, clearSettle)
	return t
}

// ── the root's context ──

// rootCtx is a root's context size and cache state.
type rootCtx struct {
	usage *v1.ContextUsage
	idle  time.Duration // since its last turn, when it is idle
}

// rootContext measures a root's conversation, or nil when it can't be read (an agy or OpenCode root before its
// first turn, a transcript not found, a CLI without `context`).
func (d *Daemon) rootContext(ctx context.Context, root *v1.Agent) *rootCtx {
	if root == nil || !d.rt.adapters.HasCapability(root.Kind, capContext) {
		return nil
	}
	u := d.measureContext(ctx, root)
	if !u.Measured {
		return nil
	}
	c := &rootCtx{usage: u}
	if root.State == v1.AgentState_AGENT_STATE_IDLE && root.LastActivity != nil {
		c.idle = d.now().Sub(root.LastActivity.AsTime())
	} else if u.WrittenAt != nil {
		c.idle = d.now().Sub(u.WrittenAt.AsTime())
	}
	return c
}

// text is `root context 452k, cache cold since 14:02`, or warm with how long it has been still.
func (c *rootCtx) text(now time.Time) string {
	out := "root context " + kilo(c.usage.Tokens)
	if c.usage.WrittenAt == nil {
		return out
	}
	if c.usage.Cold {
		since := c.usage.WrittenAt.AsTime().Add(time.Duration(c.usage.TtlSeconds) * time.Second)
		return fmt.Sprintf("%s, cache cold since %s", out, since.Local().Format("15:04"))
	}
	return fmt.Sprintf("%s, cache warm (%s since its last turn)", out, ago(c.idle))
}

// ── asking for a reset ──

// runRoot is a run's root agent: the first one not retired (a root waiting to reopen counts); a retired one is the
// fallback only when every root of the run is retired, as a run whose lead was switched to another CLI leaves behind.
func (d *Daemon) runRoot(r store.Reader, runID string) (*v1.Agent, error) {
	agents, err := r.ListAgents(runID)
	if err != nil {
		return nil, err
	}
	var root *v1.Agent
	for _, a := range agents {
		if a.Role != v1.AgentRole_AGENT_ROLE_ROOT {
			continue
		}
		switch {
		case root == nil:
			root = a
		case root.State == v1.AgentState_AGENT_STATE_RETIRED && a.State != v1.AgentState_AGENT_STATE_RETIRED:
			root = a
		}
	}
	if root == nil {
		return nil, failedPrecondition("run %s has no root", runID)
	}
	return root, nil
}

// unreadBlocking lists the root's unread plans and questions: a worker waits on each, and the root answers them
// before a reset.
func unreadBlocking(r store.Reader, root *v1.Agent) ([]*v1.Message, error) {
	mail, err := r.Inbox(root.Id, false)
	if err != nil {
		return nil, err
	}
	var out []*v1.Message
	for _, m := range mail {
		if !foreignMsg(m) && (m.Type == v1.MessageType_MESSAGE_TYPE_PLAN || m.Type == v1.MessageType_MESSAGE_TYPE_QUESTION) {
			out = append(out, m)
		}
	}
	return out, nil
}

func mailText(ms []*v1.Message) string {
	parts := make([]string, len(ms))
	for i, m := range ms {
		parts[i] = fmt.Sprintf("a %s from %s", strings.ToLower(strings.TrimPrefix(m.Type.String(), "MESSAGE_TYPE_")), m.From.GetName())
	}
	return strings.Join(parts, ", ")
}

// oneLine is text typed into a terminal as one line: control characters and runs of whitespace (a newline would be
// a keystroke for the CLI) become single spaces.
func oneLine(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
}

// requestReset stores a reset on the root, with its event. The caller stores the agent and calls deliverSoon.
func (d *Daemon) requestReset(tx *store.Tx, root *v1.Agent, via, next, focus, model, why string, compact bool, usage *v1.ContextUsage) (*v1.RootReset, error) {
	if !d.rt.adapters.HasCapability(root.Kind, capContext) {
		return nil, failedPrecondition("%s's CLI (%s) has no context measurement to reset", root.Name, root.Kind)
	}
	if compact && !d.rt.adapters.HasCapability(root.Kind, capCompactLive) {
		return nil, invalid("compact is for a Claude root: %s runs %s", root.Name, root.Kind)
	}
	if root.PendingReset != nil {
		return nil, failedPrecondition("a reset is already pending for %s", root.Name)
	}
	if stopped(root) || root.TerminalId == "" {
		return nil, failedPrecondition("%s has no process to reset: resume it", root.Name)
	}
	if waits, err := unreadBlocking(tx.Reader, root); err != nil {
		return nil, err
	} else if len(waits) > 0 {
		return nil, failedPrecondition("%s waits on you: answer it first (`mesh inbox`), then reset", mailText(waits))
	}
	rs := &v1.RootReset{Id: ids.New("r", 10), Via: via, Next: oneLine(next), Compact: compact, Focus: oneLine(focus),
		RequestedAt: tsOf(tx.Now()), OldSession: root.SessionId, Model: model, Why: oneLine(why)}
	if usage != nil {
		rs.Tokens, rs.Transcript = usage.Tokens, usage.Transcript
	}
	root.PendingReset = rs
	if _, err := tx.AppendEvent(&v1.Event{RunId: root.RunId, AgentId: root.Id, Payload: &v1.Event_RootResetRequested{
		RootResetRequested: &v1.RootResetRequested{RootReset: rs}}}); err != nil {
		return nil, err
	}
	return rs, tx.PutAgent(root)
}

// ResetRoot asks for the root's context to be reset: once its turn has ended (and nobody is typing) it starts a
// fresh session, which is told to rebuild from `mesh brief`.
func (d *Daemon) ResetRoot(ctx context.Context, req *connect.Request[v1.ResetRootRequest]) (*connect.Response[v1.ResetRootResponse], error) {
	m := req.Msg
	actor := auth.ActorFrom(ctx)
	runID, err := scopedRun(actor, m.RunId)
	if err != nil {
		return nil, err
	}
	if runID == "" {
		return nil, invalid("name the run (run_id)")
	}
	out := &v1.ResetRootResponse{}
	var rootID, freeOff string
	usage := func() *v1.ContextUsage { // read before the write: file/git/CLI reads never run inside the SQLite writer lock
		r := d.store.Read(ctx)
		root, err := d.runRoot(r, runID)
		if err != nil {
			return nil
		}
		d.warmOpenCodeModels(ctx, root.Kind)
		if m.Model != "" && root.Kind == opencode.Kind && root.Repo != "" {
			freeOff = d.freeModelsOff(r, root.Repo)
		}
		return d.measureContext(ctx, root)
	}()
	_, err = d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceResetRootProcedure, out, func(tx *store.Tx) error {
		root, err := d.runRoot(tx.Reader, runID)
		if err != nil {
			return err
		}
		if IsAgent(tx.Actor.Class) && tx.Actor.Id != root.Id {
			return denied("only the run's root resets itself")
		}
		if root.Plain {
			return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("%s is a plain agent, the user's own conversation: the mesh never resets it (type /clear in its chat)", root.Name))
		}
		run, err := tx.GetRun(runID)
		if err != nil {
			return err
		}
		if run.Status != v1.RunStatus_RUN_STATUS_OPEN {
			return failedPrecondition("run %s is closed", runID)
		}
		if isAdopted(root) {
			return failedPrecondition("the run's root is your own %s session: it resets itself (/clear, then `mesh brief`)", cliLabel(root.Kind))
		}
		rootID = root.Id
		if m.Why != "" && m.Model == "" {
			return invalid("--why says why the model changes: give --model too")
		}
		targetModel := m.Model
		if m.Model != "" {
			if targetModel, err = d.checkRootFamily(tx.Reader, root, m, freeOff); err != nil {
				return err
			}
		}
		if out.RootReset, err = d.requestReset(tx, root, "command", m.Next, m.Focus, targetModel, m.Why, m.Compact, usage); err != nil {
			return err
		}
		out.Notes = []string{"end your turn now: once it has ended (and nobody is typing), mesh starts the fresh session and types the prompt that runs `mesh brief`"}
		return nil
	})
	if err != nil {
		return nil, err
	}
	d.deliverSoon(rootID)
	return connect.NewResponse(out), nil
}

// claudeFamilies are the Anthropic model families the `tiers.claude.*` chains name (not their Go models): the names a root can be reset onto.
func (d *Daemon) claudeFamilies(r store.Reader) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, k := range d.schema.Keys("tiers." + claude.Kind + ".") {
		tier, ok := strings.CutSuffix(strings.TrimPrefix(k, "tiers."+claude.Kind+"."), ".model")
		if !ok {
			continue
		}
		chain, _, err := d.tierChain(r, claude.Kind, tier)
		if err != nil {
			return nil, err
		}
		for _, m := range chain {
			if goModel(claude.Kind, m) {
				continue // a Go model's endpoint is fixed in the process's launch env: /model can't move a root onto or off it
			}
			if !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	return out, nil
}

// checkRootFamily refuses a reset's model that the root can't take and resolves the model name when needed: a
// Claude root takes a family of `tiers.claude.*`, an OpenCode root validates against `opencode.go_models` and
// `repos.no_free_models` (requiring `root_reset.relaunch` since OpenCode's `/model` opens a dialog).
func (d *Daemon) checkRootFamily(r store.Reader, root *v1.Agent, m *v1.ResetRootRequest, freeOff string) (string, error) {
	if m.Compact {
		return "", invalid("--model does not go with --compact: a compaction keeps the conversation (and its model)")
	}
	if root.Kind == opencode.Kind {
		if relaunch, err := d.Setting(r, "root_reset.relaunch"); err != nil {
			return "", err
		} else if relaunch != true {
			return "", invalid("--model on an OpenCode root needs `root_reset.relaunch` on (OpenCode's /model opens a dialog)")
		}
		freeRepo := ""
		if root.Repo != "" {
			freeRepo = root.Repo
		}
		chosen, _, err := d.pickInJob(r, freeRepo, freeOff, opencode.Kind, "", m.Model, "", "", "the root", false, "plan")
		return chosen, err
	}
	if root.Kind != claude.Kind {
		return "", invalid("--model is for a Claude or OpenCode root: %s runs %s", root.Name, root.Kind)
	}
	if goModel(claude.Kind, root.Model) {
		return "", invalid("%s runs on a Go model (%s), whose endpoint is fixed at launch: switch it with `mesh switch`, not a reset", root.Name, root.Model)
	}
	fams, err := d.claudeFamilies(r)
	if err != nil {
		return "", err
	}
	found := false
	for _, f := range fams {
		found = found || f == m.Model
	}
	if !found {
		return "", invalid("model %q: one of %s (the families of `mesh settings --prefix tiers.claude.`)", m.Model, strings.Join(fams, ", "))
	}
	_, _, err = d.pickInJob(r, "", "", claude.Kind, "", m.Model, "", "", "the root", false, "plan")
	return m.Model, err
}

// ── carrying a reset out ──

// bootstrapText is the line a reset root wakes to: a doorbell (it begins like one), but a root's: it has no
// parent to report to.
func bootstrapText(root *v1.Agent, pr *v1.RootReset, compacted bool) string {
	what := "gave you a fresh session (your earlier context is gone)"
	if compacted {
		what = "compacted your session"
	}
	then := pr.Next
	if then == "" {
		then = "carry on from the next step in your notes"
	}
	return fmt.Sprintf("📬 [mesh] You are %s, the root of agent-mesh run %s, and `mesh reset` just %s. You have no parent to report to. "+
		"Run `mesh brief`, act by the root card it prints, and rebuild your picture from it, not from memory. Then: %s",
		root.Name, root.RunId, what, then)
}

// finishReset ends a reset: done, failed or cancelled. The root's last reset is kept for its brief and its hints.
func (d *Daemon) finishReset(ctx context.Context, agentID string, pr *v1.RootReset, outcome, reason, newSession string) error {
	return d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(agentID)
		if err != nil {
			return err
		}
		if cur.PendingReset == nil || cur.PendingReset.Id != pr.Id {
			return nil
		}
		done := proto.Clone(cur.PendingReset).(*v1.RootReset)
		done.Outcome, done.Reason, done.NewSession, done.FinishedAt = outcome, reason, newSession, tsOf(tx.Now())
		done.Model = cur.Model // what the root runs on now, whatever came of the change
		cur.PendingReset, cur.LastReset = nil, done
		if err := tx.PutAgent(cur); err != nil {
			return err
		}
		_, err = tx.AppendEvent(&v1.Event{RunId: cur.RunId, AgentId: cur.Id, Payload: &v1.Event_RootResetFinished{
			RootResetFinished: &v1.RootResetFinished{RootReset: done}}})
		return err
	})
}

// updateReset changes the agent's pending reset (and, with more, the agent) when it is still the one named.
func (d *Daemon) updateReset(ctx context.Context, agentID, id string, f func(*v1.Agent, *v1.RootReset)) error {
	return d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(agentID)
		if err != nil {
			return err
		}
		if cur.PendingReset == nil || cur.PendingReset.Id != id {
			return nil
		}
		f(cur, cur.PendingReset)
		return tx.PutAgent(cur)
	})
}

// resetStep is the reset part of deliver, under the root's lock: it reports whether the reset holds the root for
// now (no doorbell is typed and nothing else is reopened until it is done), and when it changed what deliver
// would act on, the caller runs deliver again.
func (d *Daemon) resetStep(ctx context.Context, a *v1.Agent) (bool, error) {
	pr := a.PendingReset
	if pr == nil {
		return false, nil
	}
	now := d.now()
	t := d.resetTimings()
	leftover := a.State == v1.AgentState_AGENT_STATE_RETIRED && a.TerminalId != ""
	gone := a.TerminalId == "" || a.State == v1.AgentState_AGENT_STATE_EXITED || (stopped(a) && !leftover)

	if pr.TypedAt == nil {
		return d.startReset(ctx, a, pr, gone, now)
	}
	switch pr.Mode {
	case "relaunch":
		if a.PendingReopen != nil {
			return false, nil // the reopen runs next in this deliver
		}
		if gone {
			return true, d.resumeAfterFailedRelaunch(ctx, a, pr, "the fresh session did not start; the old one was resumed")
		}
		if a.State != v1.AgentState_AGENT_STATE_IDLE {
			if now.Sub(pr.TypedAt.AsTime()) > t.Confirm {
				// Too slow (a dialog, memory pressure): the process would sit in an empty conversation, unbriefed.
				// It is stopped and the old conversation resumed, as for a launch that failed.
				if err := d.stopTerminal(ctx, a.TerminalId); err != nil {
					return true, err
				}
				return true, d.resumeAfterFailedRelaunch(ctx, a, pr, "the fresh session did not come up at its prompt in time; it was stopped and the old one resumed")
			}
			return true, nil
		}
		if (a.SessionId == "" && d.rt.adapters.HasCapability(a.Kind, "session-id")) ||
			(pr.OldSession != "" && a.SessionId == pr.OldSession) {
			// Another reopen (a model switch, an automatic limit switch) replaced the reset's fresh one, and the root
			// came back on its old conversation: it must not be told its context is gone.
			return false, d.finishReset(ctx, a.Id, pr, "failed", "another reopen replaced the reset's fresh session, so the root is still on its old conversation", a.SessionId)
		}
		return d.ringBootstrap(ctx, a, pr, false, a.SessionId)
	case "clear":
		if gone { // it ended after the /clear: holding it would block its reopen
			return false, d.finishReset(ctx, a.Id, pr, "failed", "its process ended before the prompt to run `mesh brief` was typed", "")
		}
		if a.Kind == claude.Kind {
			if a.SessionId == pr.OldSession || a.State != v1.AgentState_AGENT_STATE_IDLE {
				if now.Sub(pr.TypedAt.AsTime()) > t.Confirm {
					return false, d.finishReset(ctx, a.Id, pr, "failed", "the /clear didn't show up as a new session; no prompt typed", "")
				}
				return true, nil
			}
		} else if now.Sub(pr.TypedAt.AsTime()) < t.Settle || a.State != v1.AgentState_AGENT_STATE_IDLE {
			if now.Sub(pr.TypedAt.AsTime()) > t.Confirm { // never back at its prompt (a limit, an error): not held for good
				return false, d.finishReset(ctx, a.Id, pr, "failed", "the root did not come back to its prompt after /clear; no prompt typed", "")
			}
			return true, nil // agy reports no new conversation before its next turn: settle, then ring
		}
		newSession := ""
		if a.Kind == claude.Kind {
			newSession = a.SessionId // agy's is recorded by its next turn's hooks
			if held, err := d.typeModel(ctx, a, pr, t.Settle, now); held || err != nil {
				return held, err
			}
		}
		return d.ringBootstrap(ctx, a, pr, false, newSession)
	case "compact":
		if a.PendingCompaction != nil {
			return false, nil // the compaction step runs next in this deliver
		}
		if gone {
			return false, d.finishReset(ctx, a.Id, pr, "failed", "its process ended before the prompt to run `mesh brief` was typed", "")
		}
		if pr.Reason != "" { // its compaction did not complete
			return false, d.finishReset(ctx, a.Id, pr, "failed", pr.Reason, "")
		}
		if now.Sub(pr.TypedAt.AsTime()) > t.Confirm+compactTimeout {
			return false, d.finishReset(ctx, a.Id, pr, "failed", "the compaction did not finish", "")
		}
		if u := d.measureContext(ctx, a); u.Measured && pr.Tokens > 0 && u.Tokens >= pr.Tokens {
			return false, d.finishReset(ctx, a.Id, pr, "failed", "its context did not shrink", "")
		}
		if !takesDoorbell(a.State) {
			return true, nil // the CLI's own state has not come back to its prompt: bounded by the timeout above
		}
		return d.ringBootstrap(ctx, a, pr, true, a.SessionId)
	}
	return false, d.finishReset(ctx, a.Id, pr, "failed", "unknown reset mode "+pr.Mode, "")
}

// typeModel changes a cleared Claude root's model, in the fresh session before its bootstrap: `/model <family>`,
// typed at a quiet prompt like the bootstrap (a user's draft is never typed over). It reports whether the reset
// still holds the root: the line is not typed yet, or was typed a moment ago and needs to settle.
func (d *Daemon) typeModel(ctx context.Context, a *v1.Agent, pr *v1.RootReset, settle time.Duration, now time.Time) (bool, error) {
	if pr.ModelTypedAt != nil {
		return now.Sub(pr.ModelTypedAt.AsTime()) < settle, nil
	}
	if pr.Model == "" || pr.Model == a.Model {
		return false, nil
	}
	quiet, err := d.quietToType(ctx, a)
	if err != nil || !quiet {
		// The same bounded wait as the bootstrap's.
		blocked := "someone was typing into it"
		if err != nil {
			blocked = "the terminal host did not answer"
		}
		if pr.BootstrapWaitedSince == nil {
			return true, d.updateReset(ctx, a.Id, pr.Id, func(_ *v1.Agent, p *v1.RootReset) { p.BootstrapWaitedSince = timestamppb.New(now) })
		}
		wait, werr := d.Setting(d.store.Read(ctx), "root_reset.wait")
		if werr != nil {
			return true, werr
		}
		if secs, _ := wait.(float64); now.Sub(pr.BootstrapWaitedSince.AsTime()) > time.Duration(secs*float64(time.Second)) {
			return false, d.finishReset(ctx, a.Id, pr, "failed", "its session was cleared, but the model change was not typed: "+blocked+". Run `mesh brief` yourself", a.SessionId)
		}
		return true, err
	}
	if err := d.typeLineConfirmed(ctx, a, "/model "+pr.Model); err != nil {
		return false, d.finishReset(ctx, a.Id, pr, "failed", "its session was cleared, but typing /model failed: "+err.Error()+notSubmittedHint(err), a.SessionId)
	}
	err = d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(a.Id)
		if err != nil || cur.PendingReset == nil || cur.PendingReset.Id != pr.Id {
			return err
		}
		cur.PendingReset.ModelTypedAt, cur.PendingReset.BootstrapWaitedSince = timestamppb.New(now), nil
		cur.Model = pr.Model
		return tx.PutAgent(cur)
	})
	if err == nil {
		d.deliverSoon(a.Id)
	}
	return true, err
}

// startReset is the first stage: wait for a quiet prompt, then begin by the reset's mode.
func (d *Daemon) startReset(ctx context.Context, a *v1.Agent, pr *v1.RootReset, gone bool, now time.Time) (bool, error) {
	r := d.store.Read(ctx)
	if waits, err := unreadBlocking(r, a); err != nil {
		return true, err
	} else if len(waits) > 0 { // a report is on its way: it rings after this
		return false, d.finishReset(ctx, a.Id, pr, "cancelled", mailText(waits)+" arrived", "")
	}
	wait, err := d.Setting(r, "root_reset.wait")
	if err != nil {
		return true, err
	}
	why := "it never read idle"
	if gone {
		return false, d.finishReset(ctx, a.Id, pr, "failed", "its process is gone", "")
	}
	var checkErr error
	if takesDoorbell(a.State) {
		var quiet bool
		if quiet, checkErr = d.quietToType(ctx, a); checkErr == nil && quiet {
			return d.beginReset(ctx, a, pr)
		}
		why = "someone is typing into it"
		if checkErr != nil { // can't tell: the same wait, so a terminal host that stays down doesn't hold the root for good
			why = "the terminal host did not answer: " + checkErr.Error()
		}
	}
	if secs, _ := wait.(float64); now.Sub(pr.RequestedAt.AsTime()) > time.Duration(secs*float64(time.Second)) {
		return false, d.finishReset(ctx, a.Id, pr, "failed", fmt.Sprintf("gave up after waiting %s: %s", ago(time.Duration(secs*float64(time.Second))), why), "")
	}
	return true, checkErr
}

// beginReset starts the reset at a quiet prompt: relaunch the root lean in a fresh conversation (a Claude or OpenCode
// root under `root_reset.relaunch`), else type `/clear` (`agy` / `claude`) or `/new` (`opencode`), or `/compact` for a
// compacting reset.
func (d *Daemon) beginReset(ctx context.Context, a *v1.Agent, pr *v1.RootReset) (bool, error) {
	r := d.store.Read(ctx)
	relaunch, err := d.Setting(r, "root_reset.relaunch")
	if err != nil {
		return true, err
	}
	mode := "clear"
	switch {
	case pr.Compact:
		mode = "compact"
	case relaunch == true && (a.Kind == claude.Kind || a.Kind == opencode.Kind):
		mode = "relaunch"
	}
	now := d.now()
	switch mode {
	case "compact":
		err = d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
			cur, err := tx.GetAgent(a.Id)
			if err != nil || cur.PendingReset == nil || cur.PendingReset.Id != pr.Id {
				return err
			}
			cur.PendingReset.Mode, cur.PendingReset.TypedAt, cur.PendingReset.OldSession = mode, timestamppb.New(now), cur.SessionId
			if cur.PendingCompaction == nil {
				cur.PendingCompaction = &v1.PendingCompaction{Id: ids.New("c", 10), Why: "reset", Focus: pr.Focus,
					RequestedAt: timestamppb.New(now), Always: true}
			}
			return tx.PutAgent(cur)
		})
	case "relaunch":
		err = d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
			cur, err := tx.GetAgent(a.Id)
			if err != nil || cur.PendingReset == nil || cur.PendingReset.Id != pr.Id {
				return err
			}
			cur.PendingReset.Mode, cur.PendingReset.TypedAt, cur.PendingReset.OldSession = mode, timestamppb.New(now), cur.SessionId
			model, effort, deny := target(cur)
			if pr.Model != "" {
				model = pr.Model
			}
			if _, err := requestReopenWith(tx, cur, model, effort, deny, "reset", "mesh reset", true); err != nil {
				return err
			}
			return tx.PutAgent(cur)
		})
	default:
		// The mode is recorded first; for agy the old id goes once the clear is typed (below).
		err = d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
			cur, err := tx.GetAgent(a.Id)
			if err != nil || cur.PendingReset == nil || cur.PendingReset.Id != pr.Id {
				return err
			}
			cur.PendingReset.Mode, cur.PendingReset.TypedAt, cur.PendingReset.OldSession = mode, timestamppb.New(now), cur.SessionId
			return tx.PutAgent(cur)
		})
		if err == nil {
			clearCmd := "/clear"
			if a.Kind == opencode.Kind {
				clearCmd = "/new"
			}
			if terr := d.typeLineConfirmed(ctx, a, clearCmd); terr != nil {
				_ = d.finishReset(ctx, a.Id, pr, "failed", "typing "+clearCmd+" failed: "+terr.Error()+notSubmittedHint(terr), "")
				return false, nil
			}
			if a.Kind != claude.Kind {
				// agy drops hooks of a conversation other than its own, so the old id goes once the clear is typed: the
				// next turn's hooks record the new conversation. (A failed clear keeps the id.)
				err = d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
					cur, err := tx.GetAgent(a.Id)
					if err != nil || cur.PendingReset == nil || cur.PendingReset.Id != pr.Id {
						return err
					}
					cur.SessionId = ""
					return tx.PutAgent(cur)
				})
			}
		}
	}
	if err != nil {
		return true, err
	}
	d.deliverSoon(a.Id)
	return true, nil
}

// notSubmittedHint tells what to do when a line stayed in the input box: the reset is recorded failed with it (a root
// has no parent to alert, so the reset's outcome, in the apps and `mesh brief`, is where it is read), never done.
func notSubmittedHint(err error) string {
	if errors.Is(err, errNotSubmitted) {
		return ". Press Enter in its terminal to submit it, or clear the box"
	}
	return ""
}

// ringBootstrap types the bootstrap line into the reset root and finishes the reset.
func (d *Daemon) ringBootstrap(ctx context.Context, a *v1.Agent, pr *v1.RootReset, compacted bool, newSession string) (bool, error) {
	quiet, qerr := d.quietToType(ctx, a)
	if qerr != nil || !quiet {
		// Someone is typing into the root: the line waits, for as long as a reset waits for a quiet prompt, and no
		// longer: the root is not held for good (it holds doorbells while the reset is pending).
		now := d.now()
		blocked := "someone was typing into it"
		if qerr != nil {
			blocked = "the terminal host did not answer"
		}
		if pr.BootstrapWaitedSince == nil {
			return true, d.updateReset(ctx, a.Id, pr.Id, func(_ *v1.Agent, p *v1.RootReset) { p.BootstrapWaitedSince = timestamppb.New(now) })
		}
		wait, err := d.Setting(d.store.Read(ctx), "root_reset.wait")
		if err != nil {
			return true, err
		}
		if secs, _ := wait.(float64); now.Sub(pr.BootstrapWaitedSince.AsTime()) > time.Duration(secs*float64(time.Second)) {
			return false, d.finishReset(ctx, a.Id, pr, "failed", fmt.Sprintf("its session was reset, but the prompt to run `mesh brief` was not typed: %s for %s. Run `mesh brief` yourself",
				blocked, ago(time.Duration(secs*float64(time.Second)))), newSession)
		}
		return true, qerr
	}
	if err := d.typeLineConfirmed(ctx, a, bootstrapText(a, pr, compacted)); err != nil {
		return false, d.finishReset(ctx, a.Id, pr, "failed", "its session was reset, but the prompt to run `mesh brief` didn't get through: "+err.Error()+notSubmittedHint(err), newSession)
	}
	d.rt.mu.Lock()
	d.rt.introduced[a.TerminalId] = true
	d.rt.mu.Unlock()
	return true, d.finishReset(ctx, a.Id, pr, "done", "", newSession)
}

// resumeAfterFailedRelaunch brings the old conversation back when the fresh process did not start (or was too slow
// to, and was stopped): a reset never leaves the root without a process, nor with an unbriefed one.
func (d *Daemon) resumeAfterFailedRelaunch(ctx context.Context, a *v1.Agent, pr *v1.RootReset, why string) error {
	err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(a.Id)
		if err != nil || cur.PendingReset == nil || cur.PendingReset.Id != pr.Id {
			return err
		}
		// The fresh conversation never had a turn (its process died before the bootstrap): the old one is the
		// root's. A launch that was recorded sets its planned id even when the process died at once.
		if pr.OldSession != "" {
			cur.SessionId = pr.OldSession
		}
		if cur.PendingReopen == nil && cur.SessionId != "" {
			model, effort, deny := target(cur)
			if _, err := requestReopen(tx, cur, model, effort, deny, "resumed", "the fresh session of a reset did not start"); err != nil {
				return err
			}
		}
		return tx.PutAgent(cur)
	})
	if err != nil {
		return err
	}
	if err := d.finishReset(ctx, a.Id, pr, "failed", why, pr.OldSession); err != nil {
		return err
	}
	d.deliverSoon(a.Id)
	return nil
}

// ── the hint a root command prints ──

// rootHint is what a root command says about the root's own reset: only that a `mesh reset` it asked for failed or
// was cancelled, once (a root has no parent to tell it). The mesh never tells a root to reset for its size: a root
// compacts as its CLI does (design §15). failure says the line reports a failed or cancelled reset.
func (d *Daemon) rootHint(root *v1.Agent) (line string, failure bool) {
	if root == nil || root.PendingReset != nil {
		return "", false
	}
	lr := root.LastReset
	if lr == nil || (lr.Outcome != "failed" && lr.Outcome != "cancelled") || lr.Noted {
		return "", false
	}
	what := "failed"
	if lr.Outcome == "cancelled" {
		what = "was cancelled"
	}
	return fmt.Sprintf("the last `mesh reset` %s %s ago: %s", what, ago(d.now().Sub(lr.FinishedAt.AsTime())), lr.Reason), true
}

// HintHeader is the response header that carries a root command's hint to the CLI, which prints it on stderr.
const HintHeader = "Agent-Mesh-Hint"

// hintSilent are the root's calls that say nothing of its last reset: hooks fire all the time, and the brief
// carries the same text itself.
var hintSilent = map[string]bool{
	agentmeshv1connect.MeshServiceReportHookProcedure: true,
	agentmeshv1connect.MeshServiceGetBriefProcedure:   true,
	agentmeshv1connect.MeshServiceHelloProcedure:      true,
	agentmeshv1connect.MeshServiceResetRootProcedure:  true,
}

// hintInterceptor adds the root's context hint to the response of a root's call, as a header (no message, so no
// doorbell wakes the root to read it). It never fails the call.
func (d *Daemon) hintInterceptor() connect.Interceptor {
	return hintInterceptor{d}
}

type hintInterceptor struct{ d *Daemon }

func (h hintInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		res, err := next(ctx, req)
		if err != nil || req.Spec().IsClient || hintSilent[req.Spec().Procedure] {
			return res, err
		}
		actor := auth.ActorFrom(ctx)
		if actor == nil || actor.Class != v1.ActorClass_ACTOR_CLASS_ROOT {
			return res, err
		}
		root, gerr := h.d.store.Read(ctx).GetAgent(actor.Id)
		if gerr != nil || root.Role != v1.AgentRole_AGENT_ROLE_ROOT || root.Plain {
			return res, err
		}
		line, failure := h.d.rootHint(root)
		if line != "" {
			res.Header().Set(HintHeader, headerText(line))
		}
		if failure {
			h.d.noteResetFailure(root)
		}
		return res, err
	}
}

func (h hintInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (h hintInterceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return next
}

// noteResetFailure marks the last failed reset as told: a command shows it once.
func (d *Daemon) noteResetFailure(root *v1.Agent) {
	if root.LastReset == nil {
		return
	}
	id := root.LastReset.Id
	err := d.store.Write(context.Background(), nil, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(root.Id)
		if err != nil || cur.LastReset == nil || cur.LastReset.Id != id || cur.LastReset.Noted {
			return err
		}
		cur.LastReset.Noted = true
		return tx.PutAgent(cur)
	})
	if err != nil {
		d.log.Warn("noting a reset failure", "agent", root.Id, "err", err)
	}
}

// headerText is a line made safe for a header value: control characters (a failed reset's reason may hold a
// newline) become spaces, and it is cut to 1000 characters.
func headerText(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	if r := []rune(s); len(r) > 1000 {
		s = string(r[:1000]) + "…"
	}
	return s
}
