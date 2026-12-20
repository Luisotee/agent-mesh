package daemon

// A security reviewer that hits a usage limit. A security review is asked alone and stored finished, so no round
// collects it and settleLimitedMember has nothing to mark: its asker would wait for a `done` that a limit keeps for
// hours (the incident of 2026-12-20: three agy passes retired at their limit, each started by hand again on another
// CLI). replaceLimitedReviewers is the pass beside replaceStuckReviewers: a pending reviewer asked alone (security or not) whose limit
// outlasts `ask.timeout` is replaced by the next usable entry of `review.security.chain` (the pick sees the hold the
// limit left), in the same ask, and its asker is told. An ask has at most stuckReplacements replacements; with none
// usable the member is settled as limited and the PR's line says the security review was not run.

import (
	"context"
	"fmt"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// securityReplaceWindow is how far back the pass looks for a security ask whose reviewer was limited.
const securityReplaceWindow = 6 * time.Hour

// securityLimitEnd is when the usage limit of a security reviewer ends, and whether it is stopped at one: limited with
// no move pending (settleLimit found no other model for it), or retired at the limit to be resumed when it is over.
func (d *Daemon) securityLimitEnd(r store.Reader, a *v1.Agent, now time.Time) (time.Time, bool) {
	if until, ok := limitRetiredUntil(a); ok {
		return until, true
	}
	if a.State != v1.AgentState_AGENT_STATE_LIMITED || a.PendingReopen != nil {
		return time.Time{}, false
	}
	until, err := d.limitEnd(r, a, now)
	return until, err == nil && !until.IsZero()
}

// replaceLimitedReviewers is the pass for a reviewer asked alone (a security review, or any single review of a PR that no
// round collects): one at its usage limit is replaced in its ask (replaceSingleReviewer). A round's members are
// replaceStuckReviewers'; a relay step has its own path.
func (d *Daemon) replaceLimitedReviewers(ctx context.Context) {
	r := d.store.Read(ctx)
	wait, err := d.Setting(r, "ask.timeout")
	if err != nil {
		return
	}
	timeout := time.Duration(wait.(float64) * float64(time.Second))
	now := d.now()
	asks, err := r.AsksSince(now.Add(-securityReplaceWindow))
	if err != nil {
		return
	}
	for _, a := range asks {
		single := a.Security || a.Kind == v1.AskKind_ASK_KIND_REVIEW && !a.Collected && a.RelayStep == 0
		if !single || len(a.Members) == 0 || ctx.Err() != nil {
			continue
		}
		last := a.Members[len(a.Members)-1]
		if last.Status != v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING || last.AgentId == "" {
			continue
		}
		ag, err := d.getAgent(r, last.AgentId)
		if err != nil {
			continue
		}
		// A limit that ends within the wait is the agent's own: settleLimit wakes it.
		if until, limited := d.securityLimitEnd(r, ag, now); limited && until.Sub(now) >= timeout {
			d.replaceSingleReviewer(ctx, a.Id, ag, until)
		}
	}
}

// replaceSingleReviewer takes the place of a limited reviewer asked alone: a security reviewer with the pick of
// `review.security.chain`, any other with the round's own pick for the ask's size and tier. It settles the member as
// limited when nothing else can review or the ask's replacements are used up (stuckReplacements, as a round's).
func (d *Daemon) replaceSingleReviewer(ctx context.Context, askID string, old *v1.Agent, until time.Time) {
	r := d.store.Read(ctx)
	a, err := r.GetAsk(askID)
	if err != nil {
		return
	}
	reason := "was at its usage limit until " + until.UTC().Format(time.RFC3339)
	what := "review"
	if a.Security {
		what = "security review"
	}
	giveUp := func(why string) {
		var ring *v1.Message
		err := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
			cur, err := tx.GetAsk(askID)
			if err != nil {
				return err
			}
			for _, m := range cur.Members {
				if m.AgentId == old.Id && m.Status == v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING {
					m.Status, m.Type, m.Line = v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED, "limited", reason+", and "+why
					if sa, gerr := tx.GetAgent(old.Id); gerr == nil {
						ring, err = d.noteParentTx(tx, sa, "limited", fmt.Sprintf("%s %s, and %s: its %s is not run.", sa.Name, reason, why, what), true)
						if err != nil {
							return err
						}
					}
					return tx.PutAsk(cur)
				}
			}
			return nil
		})
		if err != nil {
			d.log.Warn("settling a limited reviewer", "ask", askID, "err", err)
		}
		d.ringMsg(ring)
	}
	if replacedIn(a) >= stuckReplacements {
		giveUp("the ask's replacements are used up")
		return
	}
	if old.Pinned {
		giveUp("its model was named by the user, so it is not moved to another one")
		return
	}
	caller, err := d.getAgent(r, a.CallerId)
	if err != nil {
		giveUp("its asker is gone")
		return
	}
	actor := &v1.Actor{Class: ClassOf(caller.Role), Id: caller.Id, Name: caller.Name, RunId: caller.RunId}
	pr, err := d.resolvePR(ctx, a.Repo, a.Pr)
	if err != nil || pr.Head != a.Head {
		giveUp("the PR moved on")
		return
	}
	author := d.reviewAuthor(ctx, r, actor, a.Repo, pr.HeadRef)
	var pick reviewerPick
	var notes []string
	var ok bool
	tag := ""
	if a.Security {
		tag = "security"
		pick, notes, ok = d.pickSecurityReviewer(ctx, r, a.RunId, a.Repo, "", author, roundFamilies(r, pr.URL))
	} else {
		var picks []reviewerPick
		picks, notes, err = d.pickReviewers(r, "auto", a.Size, a.Tier, author, nil, a.Repo, d.leanFor(r, a.RunId, a.Repo))
		ok = err == nil && len(picks) > 0
		if ok {
			pick = picks[0]
		}
	}
	if !ok || d.peakOf(r, pick.Kind, pick.Model).ok() || sameModel(old.Model, pick.Model) || sameModel(old.ObservedModel, pick.Model) {
		giveUp("no other reviewer can take it now")
		d.log.Info("no replacement for a limited reviewer", "ask", askID, "notes", notes)
		return
	}
	tier := orDefault(pick.Tier, a.Tier)
	member, agent, _ := d.startReviewer(auth.WithActor(ctx, actor), actor, reviewJob{kind: pick.Kind, model: pick.Model, family: pick.Family,
		pin: pick.pinned, fromChain: pick.fromChain, tag: tag, pr: pr, top: a.Repo, tier: tier, fallback: pick.Effort,
		job: reviewJobOf(a.Size, tier, false, a.Security), profile: pick.Profile, body: a.Body, class: d.classifyPR(ctx, r, a.Repo, pr),
		security: a.Security, meta: &v1.RequestMeta{MutationId: "single-limited:" + a.Id + ":" + old.Id}})
	if agent == nil {
		giveUp("the next reviewer could not start: " + firstLine(member.Line))
		return
	}
	member.Line = "asked alone: its `done` comes to you directly"
	var told *v1.Message
	kept := false
	// Under the old reviewer's lock, as settleLimit moves it: a reviewer moved to another model meanwhile answers for
	// itself, and the replacement just started is the one retired.
	mu := d.agentLock(old.Id)
	mu.Lock()
	err = d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
		cur, err := tx.GetAsk(askID)
		if err != nil {
			return err
		}
		if oa, gerr := tx.GetAgent(old.Id); gerr == nil {
			if _, retiredAtLimit := limitRetiredUntil(oa); oa.PendingReopen != nil || (oa.State != v1.AgentState_AGENT_STATE_LIMITED && !retiredAtLimit) {
				return nil
			}
		}
		for _, m := range cur.Members {
			if m.AgentId == old.Id && m.Status == v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING {
				m.Status, m.Type = v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED, "limited"
				m.Line = fmt.Sprintf("%s and was "+replacedMark+"%s (%s)", reason, member.Name, pick.Kind)
				if sa, gerr := tx.GetAgent(old.Id); gerr == nil {
					if told, err = d.noteParentTx(tx, sa, "replaced", fmt.Sprintf("%s's %s %s; %s (%s) takes its place.", sa.Name, what, reason, member.Name, pick.Kind), true); err != nil {
						return err
					}
				}
				cur.Members = append(cur.Members, member)
				kept = true
				return tx.PutAsk(cur)
			}
		}
		return nil // it answered or was settled meanwhile: the replacement is not needed
	})
	mu.Unlock()
	if err != nil {
		d.log.Warn("replacing a limited reviewer", "ask", askID, "err", err)
	}
	d.ringMsg(told)
	retire := old.Id
	if !kept {
		retire = agent.Id
	}
	if _, err := d.RetireAgent(auth.WithActor(ctx, actor), connect.NewRequest(&v1.RetireAgentRequest{Meta: &v1.RequestMeta{MutationId: "security-limited-retire:" + a.Id + ":" + retire}, Agent: retire})); err != nil {
		d.log.Warn("retiring a limited reviewer", "agent", retire, "err", err)
	}
}
