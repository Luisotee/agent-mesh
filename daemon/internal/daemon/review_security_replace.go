package daemon

// A security reviewer that hits a usage limit. A security review is asked alone and stored finished, so no round
// collects it and settleLimitedMember has nothing to mark: its asker would wait for a `done` that a limit keeps for
// hours (the incident of 2026-12-20: three agy passes retired at their limit, each started by hand again on another
// CLI). replaceLimitedReviewers is the pass beside replaceStuckReviewers: a pending reviewer asked alone (security or not) whose limit
// outlasts limitWait is replaced by the next usable entry of `review.security.chain` (the pick sees the hold the
// limit left), in the same ask, and its asker is told. An ask has at most stuckReplacements replacements; with none
// usable the reviewer waits for its reset and is continued then (its limit notice says so, and it is the one message:
// issue #833, where the member was settled as "not run" five seconds before that notice and nothing ran for hours),
// while each pass looks again for a free or local model that can take the review sooner. Only a review nobody reads
// any more (its asker gone, a newer review on the PR's new head) is settled as not run; a PR that only got new commits
// is reviewed on its new head.

import (
	"context"
	"fmt"
	"slices"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// securityReplaceWindow is how far back the pass looks for a security ask whose reviewer was limited.
const securityReplaceWindow = 6 * time.Hour

// replaceLimitedReviewers is the pass for a reviewer asked alone (a security review, or any single review of a PR that no
// round collects): one at its usage limit is replaced in its ask (replaceSingleReviewer). A round's members are
// replaceStuckReviewers'; a relay step has its own path.
func (d *Daemon) replaceLimitedReviewers(ctx context.Context) {
	r := d.store.Read(ctx)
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
		// One that ends in a moment, or with another model of its chain free, is the agent's own: settleLimit moves it.
		if !courierAtLimit(ag) || ag.PendingReopen != nil || !d.limitOutlasts(r, ag) || d.movesInPlace(r, ag) {
			continue
		}
		if until, ok := d.stoppedLimitEnd(r, ag); ok && d.limitRetryDue(ag.Id) {
			d.replaceSingleReviewer(ctx, a.Id, ag, until)
		}
	}
}

// replaceSingleReviewer takes the place of a limited reviewer asked alone: a security reviewer with the pick of
// `review.security.chain`, any other with the round's own pick for the ask's size and tier. With nothing else to
// review, or the ask's replacements used up (stuckReplacements, as a round's), the reviewer waits for its reset.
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
	// wait leaves the reviewer to its reset: nothing is settled, so meshd continues it then (settleLimit, or
	// wakeLimitedPass for one parked meanwhile) and its `done` still comes, and a later pass looks again for a model that
	// can take the review sooner. Its limit notice already says so: with no other reason to give, nothing more is told.
	wait := func(why string) {
		if why != "" {
			d.tellBlocked(ctx, r, old, why)
		}
	}
	// giveUp settles a review nobody will read (its asker is gone, a newer one covers the PR) as not run.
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
		wait("the ask's replacements are used up")
		return
	}
	if namedByCaller(old) {
		wait("its model was named by the user, so it is not moved to another one")
		return
	}
	caller, err := d.getAgent(r, a.CallerId)
	if err != nil {
		giveUp("its asker is gone")
		return
	}
	actor := askerActor(caller, a)
	pr, err := d.resolvePR(ctx, a.Repo, a.Pr)
	if err != nil {
		if d.now().Sub(a.CreatedAt.AsTime()) > 24*time.Hour {
			giveUp("its PR can't be read any more")
			return
		}
		d.log.Debug("a limited reviewer's PR can't be read: the next pass tries again", "ask", askID, "err", err)
		return
	}
	// A PR that got commits since still needs its review: the one that takes over reads the new head. Only a newer review
	// of that head makes this one needless.
	if pr.Head != a.Head && d.reviewedSince(r, a, pr.Head) {
		giveUp("a newer review covers the PR's new commits")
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
	if !ok || pick.wait.ok() || d.peakOf(r, pick.Kind, pick.Model).ok() || sameModel(old.Model, pick.Model) || sameModel(old.ObservedModel, pick.Model) {
		wait("") // no other reviewer can take it now
		d.log.Debug("no replacement for a limited reviewer", "ask", askID, "notes", notes)
		return
	}
	tier := orDefault(pick.Tier, a.Tier)
	member, agent, _ := d.startReviewer(withDaemonPick(auth.WithActor(ctx, actor)), actor, reviewJob{kind: pick.Kind, model: pick.Model, family: pick.Family,
		pin: pick.pinned, fromChain: pick.fromChain, tag: tag, pr: pr, top: a.Repo, tier: tier, fallback: pick.Effort,
		job: reviewJobOf(a.Size, tier, false, a.Security), profile: pick.Profile, body: a.Body, class: d.classifyPR(ctx, r, a.Repo, pr),
		security: a.Security, meta: &v1.RequestMeta{MutationId: "single-limited:" + a.Id + ":" + old.Id}})
	if agent == nil {
		wait("the next reviewer could not start: " + firstLine(member.Line))
		return
	}
	onHead := ""
	if pr.Head != a.Head {
		onHead = " and reviews the PR's new head " + short(pr.Head)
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
					if told, err = d.noteParentTx(tx, sa, "replaced", fmt.Sprintf("%s's %s %s; %s (%s) takes its place%s.", sa.Name, what, reason, member.Name, pick.Kind, onHead), true); err != nil {
						return err
					}
				}
				cur.Members = append(cur.Members, member)
				cur.Head = pr.Head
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

// reviewedSince reports whether a later ask of the same kind already has a PR's head reviewed.
func (d *Daemon) reviewedSince(r store.Reader, a *v1.Ask, head string) bool {
	asks, err := r.PRAsks(a.Pr)
	return err == nil && slices.ContainsFunc(asks, func(o *v1.Ask) bool {
		return o.Id != a.Id && o.Kind == a.Kind && o.Security == a.Security && o.Head == head && o.CreatedAt.AsTime().After(a.CreatedAt.AsTime())
	})
}
