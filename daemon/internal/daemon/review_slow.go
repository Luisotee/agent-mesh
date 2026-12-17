package daemon

// A reviewer that works but has sent nothing: the soft deadline (`review.soft_after.<size>`) asks it once for its
// findings now, with what it has, and tells its asker; at the hard deadline (`ask.timeout`) the round keeps the last
// words of a member that is still silent, marked partial, instead of dropping it with nothing. (A reviewer that is
// stuck, idle, failed or at a prompt is replaced by review_stuck.go.)

import (
	"context"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"github.com/Luisotee/agent-mesh/daemon/internal/transcript"
)

// nudgePeerText is what a slow peer's asker is told.
const nudgePeerText = "[meshd] Time is running out for this question. Write your answer now, with what you have so far: send it " +
	"to your parent as your `done` (`mesh send parent --type done --body @<file>`) and stop. A partial answer sent now is " +
	"worth more than a complete one that does not arrive."

// nudgeText is what a slow reviewer is told.
const nudgeText = "[meshd] Time is running out for this review. Write your findings now, with what you have so far: send them " +
	"to your parent as your `done` (`mesh send parent --type done --body @<file>`) and stop. A partial review sent now is " +
	"worth more than a complete one that does not arrive."

// nudgeSlowReviewers asks each pending member of a collected review that is working past the soft deadline for its
// findings, once. The asker is told as it happens. A peers ask has no size: its soft deadline is half of `ask.timeout`.
func (d *Daemon) nudgeSlowReviewers(ctx context.Context) {
	r := d.store.Read(ctx)
	asks, err := r.OpenAsks()
	if err != nil {
		return
	}
	now := d.now()
	for _, ask := range asks {
		if (ask.Kind != v1.AskKind_ASK_KIND_REVIEW && ask.Kind != v1.AskKind_ASK_KIND_PEERS) || !ask.Collected || ask.Starting || ctx.Err() != nil {
			continue
		}
		peers := ask.Kind == v1.AskKind_ASK_KIND_PEERS
		var soft time.Duration
		if peers {
			if ask.Deadline == nil || ask.CreatedAt == nil {
				continue
			}
			soft = ask.Deadline.AsTime().Sub(ask.CreatedAt.AsTime()) / 2
		} else {
			v, _ := d.Setting(r, "review.soft_after."+sizeKey(ask.Size))
			secs, _ := v.(float64)
			soft = time.Duration(secs * float64(time.Second))
		}
		if soft <= 0 {
			continue
		}
		for _, m := range ask.Members {
			if m.Status != v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING || m.AgentId == "" {
				continue
			}
			ag, err := d.getAgent(r, m.AgentId)
			if err != nil || stopped(ag) || ag.State != v1.AgentState_AGENT_STATE_WORKING { // not one that is idle, failed, limited or at a prompt: those are replaced or settled elsewhere
				continue
			}
			since := ask.CreatedAt.AsTime()
			if ag.CreatedAt != nil && ag.CreatedAt.AsTime().After(since) {
				since = ag.CreatedAt.AsTime() // a replacement starts its own clock
			}
			if now.Sub(since) < soft {
				continue
			}
			if nudgedAlready(r, ag, since) {
				continue
			}
			d.nudgeReviewer(ctx, ask.Id, ag.Id, soft, peers)
		}
	}
}

// nudgedAlready reports whether the reviewer was asked for its findings since it started on this ask: the nudge is
// a stored info to it, so the daemon's restart keeps the once-only promise.
func nudgedAlready(r store.Reader, a *v1.Agent, since time.Time) bool {
	msgs, err := r.RunMessages(a.RunId, "", -1)
	if err != nil {
		return false
	}
	for _, m := range msgs {
		if m.ToId != a.Id || m.CreatedAt == nil || m.CreatedAt.AsTime().Before(since) {
			continue
		}
		if m.Type == v1.MessageType_MESSAGE_TYPE_INFO && (m.Body == nudgeText || m.Body == nudgePeerText) {
			return true
		}
	}
	return false
}

// nudgeReviewer reports whether it is done with this reviewer (told, or nothing left to tell); false means try again.
func (d *Daemon) nudgeReviewer(ctx context.Context, askID, agentID string, soft time.Duration, peers bool) bool {
	mu := d.agentLock(agentID)
	mu.Lock()
	var told, stored *v1.Message
	var reviewer *v1.Agent
	err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		ask, err := tx.GetAsk(askID)
		if err != nil || ask.Status != v1.AskStatus_ASK_STATUS_OPEN {
			return err
		}
		a, err := tx.GetAgent(agentID)
		if err != nil || stopped(a) {
			return err
		}
		pending := false
		for _, m := range ask.Members {
			pending = pending || m.AgentId == agentID && m.Status == v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING
		}
		if !pending {
			return nil // it answered in the meantime
		}
		text, how := nudgeText, "it was asked to write its findings now with what it has (review.soft_after). If it sends nothing by the round's deadline (ask.timeout), its last words are kept as a partial answer."
		if peers {
			text, how = nudgePeerText, "it was asked to write its answer now with what it has (half of ask.timeout). If it sends nothing by the ask's deadline (ask.timeout), its last words are kept as a partial answer."
		}
		if stored, err = storeMessage(tx, a, v1.MessageType_MESSAGE_TYPE_INFO, text); err != nil {
			return err
		}
		reviewer = a
		told, err = d.noteParentTx(tx, a, "nudged", fmt.Sprintf("%s is still working %s into the round with nothing sent: %s", a.Name, soft.Round(time.Second), how))
		return err
	})
	mu.Unlock()
	if err != nil {
		if ctx.Err() == nil {
			d.log.Warn("asking a slow reviewer for its findings", "agent", agentID, "err", err)
		}
		return ctx.Err() != nil
	}
	if told != nil && d.notify != nil {
		d.notify(told.ToId)
	}
	if stored != nil && reviewer != nil {
		if err := d.pushIntoTurn(ctx, reviewer, stored, true); err != nil && ctx.Err() == nil {
			d.log.Warn("pushing a slow-reviewer nudge into its turn", "agent", reviewer.Name, "err", err)
		}
	}
	return true
}

const (
	partialMax  = 6000
	partialRead = 2 * time.Second
	partialSize = 256 << 10
)

// partialAnswer is what a still-working reviewer last said: the end of its conversation's replies, read through its
// adapter, cut to partialMax characters (newest kept); "" when its CLI keeps no record we read or nothing was said.
func (d *Daemon) partialAnswer(ctx context.Context, a *v1.Agent) string {
	if a == nil || a.SessionId == "" || !d.rt.adapters.HasCapability(a.Kind, transcript.Cap) {
		return ""
	}
	ad, err := d.rt.adapters.Get(a.Kind)
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, partialRead)
	defer cancel()
	res, err := ad.ReadTranscript(ctx, connect.NewRequest(&adapterv1.ReadTranscriptRequest{
		SessionId: a.SessionId, Cwd: a.Worktree, Env: d.agentEnv(a, ""), Offset: -1, Backward: true, MaxBytes: partialSize}))
	if err != nil {
		return ""
	}
	var parts []string
	total := 0
	es := res.Msg.Entries
	for i := len(es) - 1; i >= 0 && total < partialMax; i-- {
		if es[i].Kind != v1.TranscriptKind_TRANSCRIPT_KIND_ASSISTANT {
			continue
		}
		if t := strings.TrimSpace(es[i].Text); t != "" {
			parts = append([]string{t}, parts...)
			total += len(t)
		}
	}
	text := strings.Join(parts, "\n\n")
	if r := []rune(text); len(r) > partialMax {
		text = "…" + string(r[len(r)-partialMax:])
	}
	return text
}
