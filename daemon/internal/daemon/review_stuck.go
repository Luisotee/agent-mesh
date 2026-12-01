package daemon

// A reviewer that never starts: its CLI did not take the task (a login, a trust dialog, a hung install, a doorbell
// that was never read), so the round would wait for `ask.timeout` (30 minutes) for an answer that is not coming.
// replaceStuckReviewers is the pass beside settleOverdueAsks: a pending member of a collected review that has begun
// no work `review.stuck_after` seconds after its task was sent is settled as `stuck` and retired, and one
// replacement, another model family from the round's own, joins the same ask with a fresh deadline. A member is
// replaced once and an ask has at most stuckReplacements replacements, so a host where every CLI is stuck ends in the
// round's timeout and not in a loop.

import (
	"context"
	"fmt"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

const stuckReplacements = 2

// stuckMember is whether a pending member has begun no work since its task was sent at `sent`. A fresh agent has
// begun when its CLI ran a turn (HadTurn); one asked again (its conversation has turns already) when it showed
// activity after the task. An agent working now has begun.
func stuckMember(a *v1.Agent, m *v1.AskMember, ask *v1.Ask, after time.Duration, now time.Time) bool {
	if a == nil || stopped(a) || a.State == v1.AgentState_AGENT_STATE_WORKING {
		return false
	}
	sent := ask.CreatedAt.AsTime()
	if m.How == "fresh" && a.CreatedAt != nil && a.CreatedAt.AsTime().After(sent) {
		sent = a.CreatedAt.AsTime() // a replacement, spawned later than its ask
	}
	if now.Sub(sent) < after {
		return false
	}
	if m.How == "fresh" {
		return !a.HadTurn
	}
	return a.LastActivity == nil || !a.LastActivity.AsTime().After(ask.CreatedAt.AsTime())
}

func (d *Daemon) replaceStuckReviewers(ctx context.Context) {
	r := d.store.Read(ctx)
	secs, err := d.Setting(r, "review.stuck_after")
	f, _ := secs.(float64)
	if err != nil || f <= 0 {
		return
	}
	after := time.Duration(f * float64(time.Second))
	asks, err := r.OpenAsks()
	if err != nil {
		return
	}
	now := d.now()
	for _, a := range asks {
		if a.Kind != v1.AskKind_ASK_KIND_REVIEW || !a.Collected || a.Starting || ctx.Err() != nil {
			continue
		}
		replaced := 0
		for _, m := range a.Members {
			if m.Type == "stuck" {
				replaced++
			}
		}
		if replaced >= stuckReplacements {
			continue
		}
		for _, m := range a.Members {
			if m.Status != v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING || m.AgentId == "" {
				continue
			}
			ag, err := d.getAgent(r, m.AgentId)
			if err != nil || !stuckMember(ag, m, a, after, now) {
				continue
			}
			d.replaceStuck(ctx, a.Id, m.AgentId, after)
			break // the ask changed: the next pass looks at it again
		}
	}
}

// replaceStuck replaces one member of an ask: the pick, the new reviewer, then in one write the settled member, the
// new one and the fresh deadline.
func (d *Daemon) replaceStuck(ctx context.Context, askID, stuckID string, after time.Duration) {
	r := d.store.Read(ctx)
	a, err := r.GetAsk(askID)
	if err != nil {
		return
	}
	caller, err := d.getAgent(r, a.CallerId)
	if err != nil {
		return
	}
	actor := &v1.Actor{Class: ClassOf(caller.Role), Id: caller.Id, Name: caller.Name, RunId: caller.RunId}
	actx := auth.WithActor(ctx, actor)
	var inRound []reviewerPick
	var shared []string
	for _, m := range a.Members {
		if m.AgentId != "" {
			inRound = append(inRound, newPick(m.Kind, m.Model, false))
			shared = append(shared, m.AgentId)
		}
	}
	pr, err := d.resolvePR(ctx, a.Repo, a.Pr)
	if err != nil || pr.Head != a.Head {
		return // the PR moved on: the round's own timeout settles it
	}
	author := d.reviewAuthor(ctx, r, actor, a.Repo, pr.HeadRef)
	var pick reviewerPick
	if a.RelayStep > 0 {
		slot, err := d.relaySlot(r, int(a.RelayStep))
		if err != nil {
			return
		}
		pick, _, _ = d.relaySlotPick(r, slot, inRound, a.Tier, a.Repo, d.freeModelsOff(r, a.Repo))
	} else if picks, _, err := d.pickReviewers(r, "auto", a.Size, a.Tier, author, nil, a.Repo, leanOf(d.modeFor(r, a.RunId, a.Repo)), inRound...); err == nil && len(picks) > 0 {
		pick = picks[0]
	}
	if pick.Kind == "" {
		return // nothing else to ask: the member waits for the timeout as before
	}
	level, _ := d.settingString(r, "review.level."+sizeKey(a.Size))
	member, agent, _ := d.startReviewer(withCapShared(actx, shared), actor, reviewJob{kind: pick.Kind, model: pick.Model, family: pick.Family, pin: pick.pinned,
		tag: pick.Kind + "-2", pr: pr, top: a.Repo, level: level, tier: a.Tier, body: a.Body, relay: a.RelayStep > 0,
		meta: &v1.RequestMeta{MutationId: "stuck:" + a.Id + ":" + stuckID}})
	if agent == nil {
		return
	}
	var ring *v1.Message
	var kept bool
	err = d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
		cur, err := tx.GetAsk(a.Id)
		if err != nil || cur.Status != v1.AskStatus_ASK_STATUS_OPEN {
			return err
		}
		for _, m := range cur.Members {
			if m.AgentId == stuckID && m.Status == v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING {
				m.Status, m.Type = v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED, "stuck"
				m.Line = fmt.Sprintf("began no work in %s (review.stuck_after) and was replaced by %s (%s)", after.Round(time.Second), member.Name, pick.Kind)
				cur.Members = append(cur.Members, member)
				if cur.Deadline != nil {
					cur.Deadline = timestamppb.New(tx.Now().Add(cur.Deadline.AsTime().Sub(cur.CreatedAt.AsTime())))
				}
				kept = true
				ring, err = d.finishIfDone(tx, cur)
				return err
			}
		}
		return nil // it answered in the meantime: the replacement is not needed
	})
	if err != nil {
		d.log.Warn("replacing a stuck reviewer", "ask", a.Id, "err", err)
	}
	if ring != nil && d.notify != nil {
		d.notify(ring.ToId)
	}
	retire := stuckID
	if !kept {
		retire = agent.Id
	}
	if _, err := d.RetireAgent(actx, connect.NewRequest(&v1.RetireAgentRequest{Meta: &v1.RequestMeta{MutationId: "stuck-retire:" + a.Id + ":" + retire}, Agent: retire})); err != nil {
		d.log.Warn("retiring a reviewer", "agent", retire, "err", err)
	}
}
