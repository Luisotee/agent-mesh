package daemon

// An agent that stopped on a refusal of its own tool call — Claude Code's "The user doesn't want to …" — with no
// sign of a person around it is told about, at once: the stop may be the CLI's own or a delivery's, not the user's
// (an overlap note typed into a turn once cancelled a running call and was reported as the user's refusal). When a
// Claude agent goes idle, its last turn is read; a refusal there with no known human input gets its parent one
// loud info and the user one notice: which agent, when, that no human input is known, and that only the user's
// word in its chat releases it. The agent itself is told nothing and never moved: a real refusal stands, and
// nothing resumes, prompts or reassures it. The other CLIs write no refusal text of this shape (checked against
// their records on this host, 2026-12-24), so none is read here.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

const (
	// refusalAlertMeta is the meta key that holds, per agent, the refusal entry it was told about: the same
	// entry is not told twice, a newer one is.
	refusalAlertMeta = "refusal_alerted:"
	// refusalQuiet is the window a person's sign falls in: terminal input from this much before the refusal
	// onward, and events from this much before it.
	refusalQuiet = 10 * time.Second
	// refusalRead bounds the transcript read and the terminal read of the check: the end of the conversation,
	// for at most this long.
	refusalRead  = 2 * time.Second
	refusalPage  = 1 << 20
	refusalPages = 4
	// refusalSweepEvery is how often the sweep looks for a Claude agent an aborted turn left WORKING or UNKNOWN at
	// its prompt with a refusal ending the turn (no Stop hook fired for it). Off the spool loop: it reads screens
	// and transcripts.
	refusalSweepEvery = 5 * time.Second
)

// refusalFound is the refusal at the end of an agent's last turn: its entry's id and when it was written.
type refusalFound struct {
	id string
	at time.Time
}

// checkRefusal reads the end of a Claude agent's conversation when it goes idle, and from the sweep when an aborted
// turn left it WORKING or UNKNOWN at its prompt. A refusal of a tool call there with no sign of a person around it
// is told to its parent and the user, once per refusal. The agent is left stopped: nothing here resumes, prompts or
// reassures it. It reports whether the last turn ends on a refusal, so the sweep can end that turn too.
func (d *Daemon) checkRefusal(ctx context.Context, a *v1.Agent) (refusalFound, bool) {
	if a == nil || a.Kind != claude.Kind || a.SessionId == "" || stopped(a) || isAdopted(a) {
		return refusalFound{}, false
	}
	refusal, interrupted, ok := d.lastTurnRefusal(ctx, a)
	if !ok {
		return refusalFound{}, false
	}
	r := d.store.Read(ctx)
	key := refusalAlertMeta + a.Id
	v, err := r.Meta(key)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return refusal, true // unread: an alert is not sent on a guess
	}
	if v == refusal.id {
		return refusal, true // told already
	}
	if d.refusalSign(ctx, r, a, refusal.at, interrupted) {
		return refusal, true // a person is behind it
	}
	// Checked and set in one write, so two idle hook reports that land close together tell once, not twice: the
	// second finds the mark set and stops. Marked before it is told (the disk alert's rule): a failed send does not
	// repeat, a restart in between is told once more at most.
	marked := false
	if err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		v, err := tx.Meta(key)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if v == refusal.id {
			return nil // told between the read above and this write
		}
		if err := tx.PutMeta(key, refusal.id); err != nil {
			return err
		}
		marked = true
		return nil
	}); err == nil && marked {
		d.sendRefusalAlert(ctx, a, refusal)
	}
	return refusal, true
}

// settleRefusedTurns sweeps for a Claude agent an aborted turn left WORKING or UNKNOWN: the turn ended on a refusal
// but fired no Stop hook, so the state was never moved and the next Stop would follow a newer prompt and skip it.
// One at its prompt (an idle screen) with a refusal ending the turn is told about (checkRefusal) and its turn is
// ended, as a dismissed prompt's is. It is otherwise left stopped: nothing here resumes it.
func (d *Daemon) settleRefusedTurns(ctx context.Context) {
	agents, err := d.store.Read(ctx).OpenAgentsWithTerminals()
	if err != nil {
		return
	}
	for _, a := range agents {
		if ctx.Err() != nil {
			return
		}
		if a.Kind != claude.Kind || a.SessionId == "" || a.TerminalId == "" || a.RemoteId != "" || isAdopted(a) || stopped(a) {
			continue
		}
		shown := d.view(a)
		if shown.State != v1.AgentState_AGENT_STATE_WORKING && shown.State != v1.AgentState_AGENT_STATE_UNKNOWN {
			continue
		}
		if !d.atIdleScreen(ctx, a) {
			continue
		}
		if _, found := d.checkRefusal(ctx, a); found {
			d.endRefusedTurn(ctx, a)
		}
	}
}

// endRefusedTurn ends the turn of an agent the sweep found stopped on a refusal: the aborted turn fired no Stop hook,
// so it is still WORKING or UNKNOWN at its prompt. The turn is ended through the reducer as a dismissed prompt's is
// (recordDismissedPrompt), but only while the agent is still the one the sweep looked at — still WORKING or UNKNOWN,
// on the same LastActivity — so a new turn that started meanwhile is left alone. No doorbell follows: the agent stays
// stopped until a person speaks (clearRefusalMark).
func (d *Daemon) endRefusedTurn(ctx context.Context, want *v1.Agent) {
	done := false
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		a, err := tx.GetAgent(want.Id)
		if err != nil {
			return err
		}
		if a.State != v1.AgentState_AGENT_STATE_WORKING && a.State != v1.AgentState_AGENT_STATE_UNKNOWN {
			return nil // a hook or a prompt got there first: the turn is not ours to end
		}
		if !proto.Equal(a.LastActivity, want.LastActivity) {
			return nil // a new turn started while the check ran
		}
		done = true
		return d.applyEvents(tx, a, []*adapterv1.AgentEvent{{Time: timestamppb.New(tx.Now()),
			Kind: &adapterv1.AgentEvent_TurnEnded{TurnEnded: &adapterv1.TurnEnded{}}}})
	}); err != nil {
		d.log.Warn("ending a turn that stopped on a refusal", "agent", want.Name, "err", err)
		return
	}
	if done {
		d.endedPermissions(d.perms.endFor(want.Id, "", "", "")) // after the write: the apps drop the question
	}
}

// clearRefusalMark drops an agent's refusal mark when a person speaks to it: the refusal-stopped agent is released,
// and its later turns are nudged and doorbelled as any other's are. The mark is only dropped when one is set.
func (d *Daemon) clearRefusalMark(ctx context.Context, agentID string) {
	key := refusalAlertMeta + agentID
	v, err := d.store.Read(ctx).Meta(key)
	if err != nil || v == "" {
		return // no mark to drop
	}
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error { return tx.PutMeta(key, "") }); err != nil {
		d.log.Warn("clearing a refusal mark", "agent", agentID, "err", err)
	}
}

// lastTurnRefusal reads the end of the agent's conversation and reports the refusal that ends its last turn: the
// newest error tool result of Claude Code's refusal words, in the entries after the newest prompt or doorbell (a
// refusal before one was in an older turn, and that turn ended its own way). interrupted is any interrupt marker
// of the turn — a person's Esc, in the terminal or from an app: an interrupt cancels a running call, so its marker
// can be written before the refusal the cancel left, and the whole turn is read for it, not only up to the
// refusal. ok is false when the last turn holds no refusal, or when the agent carried on past the refusal: an
// assistant reply or a tool call written after it (the scan, newest first, reaches those before the refusal) shows
// it went on — another call, a commit, a `done` — so it is not stopped on the refusal and is told nothing.
func (d *Daemon) lastTurnRefusal(ctx context.Context, a *v1.Agent) (refusal refusalFound, interrupted, ok bool) {
	ad, err := d.rt.adapters.Get(a.Kind)
	if err != nil {
		return refusalFound{}, false, false
	}
	rctx, cancel := context.WithTimeout(ctx, refusalRead)
	defer cancel()
	off := int64(-1)
	carriedOn := false
pages:
	for page := 0; page < refusalPages; page++ {
		res, err := ad.ReadTranscript(rctx, connect.NewRequest(&adapterv1.ReadTranscriptRequest{
			SessionId: a.SessionId, Cwd: d.agentCwd(a), Env: d.agentEnv(a, ""), Offset: off, Backward: true, MaxBytes: refusalPage}))
		if err != nil {
			return refusalFound{}, false, false
		}
		es := res.Msg.Entries
		for i := len(es) - 1; i >= 0; i-- {
			e := es[i]
			switch e.Kind {
			case v1.TranscriptKind_TRANSCRIPT_KIND_USER, v1.TranscriptKind_TRANSCRIPT_KIND_MESH:
				break pages // the newest prompt or doorbell begins the last turn: a refusal before it is an older turn's
			case v1.TranscriptKind_TRANSCRIPT_KIND_ASSISTANT, v1.TranscriptKind_TRANSCRIPT_KIND_TOOL_CALL:
				// Reached before the refusal (the scan is newest first), so written after it: the agent carried on.
				if refusal.id == "" {
					carriedOn = true
				}
			case v1.TranscriptKind_TRANSCRIPT_KIND_EVENT:
				if e.Text == claude.InterruptedTurnText || e.Text == claude.InterruptedToolText {
					interrupted = true
				}
			case v1.TranscriptKind_TRANSCRIPT_KIND_TOOL_RESULT:
				if refusal.id == "" && e.IsError && claude.Refusal(e.Text) {
					at := d.now()
					if e.Time != nil {
						at = e.Time.AsTime()
					}
					refusal = refusalFound{id: e.Id, at: at}
				}
			}
		}
		if carriedOn {
			break // the agent went on past the refusal: nothing to tell
		}
		if refusal.id != "" && interrupted {
			break // both found: the turn's newest refusal and its interrupt marker
		}
		if res.Msg.AtStart || res.Msg.StartOffset <= 0 {
			break
		}
		off = res.Msg.StartOffset
	}
	if refusal.id == "" || carriedOn {
		return refusalFound{}, false, false
	}
	return refusal, interrupted, true
}

// refusalSign reports whether a person is behind the refusal: keys they pressed in the terminal from this much
// before it onward (LastClientInput — an Esc, a send-now chord, any typing of their own), a prompt they sent
// (queued; the text typed at once is keys of their own or, from an app, their prompt in the record ahead of the
// refusal), or a permission denied near it. An interrupt marker in the turn is one too (asked by the caller).
// Events that cannot be read are no sign: the alert is not sent on a guess, as the disk alert's is not.
func (d *Daemon) refusalSign(ctx context.Context, r store.Reader, a *v1.Agent, at time.Time, interrupted bool) bool {
	if interrupted {
		return true
	}
	if a.TerminalId != "" && d.rt.term != nil {
		tctx, cancel := context.WithTimeout(ctx, refusalRead)
		defer cancel()
		t, err := d.terminalInfo(tctx, a.TerminalId)
		if err != nil {
			// The terminal can't be read (the host timed out or is unreachable): whether a person pressed a key
			// is unknown, and an alert is not sent on a guess — as an unread event's is not.
			return true
		}
		if t != nil && t.LastClientInput != nil && at.Sub(t.LastClientInput.AsTime()) <= refusalQuiet {
			return true // input at the refusal or within 10 s before it (or after it)
		}
	}
	from := at.Add(-refusalQuiet)
	evs, err := r.ListEvents(a.RunId)
	if err != nil {
		return true // unread: no alert on a guess
	}
	for _, ev := range evs {
		if ev.AgentId != a.Id || ev.Time == nil || ev.Time.AsTime().Before(from) {
			continue
		}
		switch p := ev.Payload.(type) {
		case *v1.Event_PromptQueued:
			if isUser(r, ev.Actor) {
				return true // a prompt the person sent, send-now included
			}
		case *v1.Event_PermissionChanged:
			if p.PermissionChanged.State == "denied" {
				return true // a permission denied near the refusal
			}
		}
	}
	return false
}

// sendRefusalAlert tells the agent's parent one loud info and the user one notice: which agent, when it stopped,
// that no human input is known around it, and that only the user's word in its chat releases it. The agent itself
// gets nothing: nothing resumes, prompts or reassures it.
func (d *Daemon) sendRefusalAlert(ctx context.Context, a *v1.Agent, refusal refusalFound) {
	when := refusal.at.Local().Format("2006-01-02 15:04")
	text := fmt.Sprintf("%s stopped at %s: its turn ended with a tool call refused (Claude Code's "+
		"\"The user doesn't want to …\"), and no human input is known around it: no terminal input, prompt, "+
		"interrupt or denied permission near it. It may have taken a delivery or its CLI's own stop for the user's "+
		"words. It stays stopped: send it nothing, prompt it nothing, resume it nothing — only the user's word in "+
		"its chat releases it.", a.Name, when)
	var ring *v1.Message
	err := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(a.Id)
		if err != nil {
			return err
		}
		if stopped(cur) {
			return nil
		}
		ring, err = d.alertParentTx(tx, cur, "refusal", text, refusal.at, false)
		return err
	})
	if err != nil {
		d.log.Warn("telling a parent about a refusal with no human input known", "agent", a.Name, "err", err)
	}
	d.ringMsg(ring)
	n := &notice.Notice{Kind: notice.Error,
		Title:   a.Name + " stopped on a refusal, no human input known",
		Body:    notice.Brief(text),
		AgentID: a.Id, Tab: notice.TabChat, ForUser: true, Tag: "refusal:" + a.Id}
	if d.push != nil {
		d.push.announce(ctx, &v1.Event{RunId: a.RunId}, n)
	} else {
		_, _ = d.record(ctx, a.RunId, n)
	}
}
