package daemon

// A reviewer that never starts: its CLI did not take the task (a login, a trust dialog, a hung install, a doorbell
// that was never read), so the round would wait for `ask.timeout` (30 minutes) for an answer that is not coming.
// replaceStuckReviewers is the pass beside settleOverdueAsks: a pending member of a collected review that has begun
// no work `review.stuck_after` seconds after its task was sent is settled as `stuck` and retired, and one
// replacement, another model family from the round's own, joins the same ask with a fresh deadline. A member is
// replaced once and an ask has at most stuckReplacements replacements, so a host where every CLI is stuck ends in the
// round's timeout and not in a loop. A pending member that settleLimitedMember marked `limited` (its usage limit
// outlasts the round) or `exited` (its process ended with no answer) is replaced the same way at once, setting or not: another CLI answers where the limit holds this
// one (a round with nothing left to ask settles the member as `limited`, as before). So is a member `retired` (retired
// before it answered) or `failed` (it sent `failed`): the router replaces it under the run's pace, so no caller
// improvises a provider or re-asks a round by hand. So is a member `silent`: it ended
// a turn without reporting and again after the daemon's nudge (a free model that returns an empty turn when it should
// write its report does it again in the same conversation, seen on seaglass-alpha-free); another family takes its place,
// and a round with nothing left to ask settles it as no answer, as before.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

const stuckReplacements = 2

// toolRunningMax bounds how long an OpenCode agent's running tool call keeps it from being judged quiet: a gate, a
// suite or a build is the agent at work, but a tool hung past this is not.
const toolRunningMax = 10 * time.Minute

// replacedMark is in the line of a member that another reviewer took the place of.
const replacedMark = "replaced by "

// stuckMember is whether a pending member has begun no work since its task was sent at `sent`. A fresh agent has
// begun when its CLI ran a turn (HadTurn); one asked again (its conversation has turns already) when it showed
// activity after the task. An agent working now has begun.
func stuckMember(a *v1.Agent, m *v1.AskMember, ask *v1.Ask, after time.Duration, now time.Time) bool {
	if a == nil || stopped(a) || a.State == v1.AgentState_AGENT_STATE_WORKING {
		return false
	}
	sent := ask.CreatedAt.AsTime()
	if (m.How == "fresh" || m.How == webCourierHow) && a.CreatedAt != nil && a.CreatedAt.AsTime().After(sent) {
		sent = a.CreatedAt.AsTime() // a replacement, spawned later than its ask
	}
	if now.Sub(sent) < after {
		return false
	}
	if m.How == "fresh" || m.How == webCourierHow {
		return !a.HadTurn
	}
	return a.LastActivity == nil || !a.LastActivity.AsTime().After(ask.CreatedAt.AsTime())
}

// lastOutputOf is when an agent's terminal last drew anything: a CLI running a long tool call (a build, a test suite)
// still draws its spinner and timer, so output is how a running tool shows; a hung one draws nothing.
func (d *Daemon) lastOutputOf(a *v1.Agent) time.Time {
	d.rt.mu.Lock()
	defer d.rt.mu.Unlock()
	out := d.rt.lastOutput[a.TerminalId]
	if out.Before(d.startedAt) {
		out = d.startedAt // the watch has not reported this terminal since meshd started: its quiet starts then, not at the epoch
	}
	return out
}

// troubleCfg is the windows memberTrouble judges by; a zero one is off.
type troubleCfg struct{ stuck, idle time.Duration }

// errorGrace is how long a reviewer whose turn failed is left at its prompt before it is replaced.
const errorGrace = 30 * time.Second

// openCodeToolRunning reports whether the agent's open OpenCode reply is a tool call still running, and when that reply
// last moved: a long gate is activity, not a quiet agent (up to toolRunningMax). False for another CLI or no database.
func (d *Daemon) openCodeToolRunning(a *v1.Agent) (bool, time.Time) {
	if a.Kind != opencode.Kind || a.SessionId == "" {
		return false, time.Time{}
	}
	oc := d.opencodeAdapter()
	if oc == nil {
		return false, time.Time{}
	}
	info, err := opencode.InspectSession(oc.DBPath(d.agentEnv(a, "")), a.SessionId, a.Worktree, a.Repo, a.Model, time.Time{}, sessionNotBefore(a, time.Time{}))
	if err != nil {
		return false, time.Time{}
	}
	return info.ToolRunning, info.UpdatedAt
}

// memberTrouble says why a pending member of a collected review can't be waited for, and in words, or "" when it is
// fine: it never began (stuck), began and has gone quiet (idle: no hook, no message and nothing drawn on its terminal,
// so a long tool call that draws its spinner is not), its turn failed (errored), or it sits at a prompt (prompt). A
// usage limit is not here: limitPass moves the agent in its conversation, and marks the member `limited` when it can't.
func memberTrouble(a *v1.Agent, m *v1.AskMember, ask *v1.Ask, c troubleCfg, now, lastOut, toolMoved time.Time, toolRunning bool) (why, reason string) {
	if a == nil || stopped(a) {
		return "", ""
	}
	quiet := func() time.Duration {
		last := now
		if a.LastActivity != nil {
			last = a.LastActivity.AsTime()
		}
		if lastOut.After(last) {
			last = lastOut
		}
		if toolMoved.After(last) {
			last = toolMoved
		}
		return now.Sub(last)
	}
	switch {
	case c.stuck > 0 && stuckMember(a, m, ask, c.stuck, now):
		return "stuck", fmt.Sprintf("began no work in %s (review.stuck_after)", c.stuck.Round(time.Second))
	case a.State == v1.AgentState_AGENT_STATE_ERROR && quiet() >= errorGrace:
		return "errored", fmt.Sprintf("its turn failed (%s)", orDash(a.StateDetail))
	case a.State == v1.AgentState_AGENT_STATE_NEEDS_INPUT && c.stuck > 0 && quiet() >= c.stuck:
		return "prompt", fmt.Sprintf("sat at a prompt for %s (review.stuck_after)", c.stuck.Round(time.Second))
	case a.State == v1.AgentState_AGENT_STATE_WORKING && c.idle > 0 && quiet() >= c.idle && (!toolRunning || quiet() >= toolRunningMax):
		if toolRunning {
			return "idle", fmt.Sprintf("has had a tool call running with no change for %s (a tool past %s is a hang)", quiet().Round(time.Second), toolRunningMax)
		}
		return "idle", fmt.Sprintf("had no activity and drew nothing for %s (review.idle_after)", c.idle.Round(time.Second))
	}
	return "", ""
}

// replacedIn is how many members of the ask were replaced already (stuck or limited).
func replacedIn(a *v1.Ask) int {
	n := 0
	for _, m := range a.Members {
		if strings.Contains(m.Line, replacedMark) {
			n++
		}
	}
	return n
}

func (d *Daemon) replaceStuckReviewers(ctx context.Context) {
	r := d.store.Read(ctx)
	secs, _ := d.Setting(r, "review.stuck_after")
	f, _ := secs.(float64)
	idleSecs, _ := d.Setting(r, "review.idle_after")
	idleF, _ := idleSecs.(float64)
	cfg := troubleCfg{stuck: time.Duration(f * float64(time.Second)), idle: time.Duration(idleF * float64(time.Second))} // 0: that check is off; a limited member is still replaced
	asks, err := r.OpenAsks()
	if err != nil {
		return
	}
	now := d.now()
	for _, a := range asks {
		if (a.Kind != v1.AskKind_ASK_KIND_REVIEW && a.Kind != v1.AskKind_ASK_KIND_PEERS) || !a.Collected || a.Starting || ctx.Err() != nil {
			continue
		}
		// A stuck member waits for the timeout; a limited one is settled. A peer ask from before its spec was kept has
		// nothing to start a replacement with, so its askers wait or settle as before too.
		capped := replacedIn(a) >= stuckReplacements || a.Kind == v1.AskKind_ASK_KIND_PEERS && len(a.PeerRequest) == 0
		for _, m := range a.Members {
			if m.Status != v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING || m.AgentId == "" {
				continue
			}
			ag, err := d.getAgent(r, m.AgentId)
			if err != nil {
				continue
			}
			why, reason := "", ""
			switch {
			case m.How == webCourierHow && courierImportFailed(r, ag): // its Import Code of the PR's branch failed: the slot goes on
				why, reason = "import_failed", importFailedLine
			case m.Type == "retired": // marked by RetireAgent: retired before it answered
				if !stopped(ag) {
					continue // resumed since (`mesh resume`): it answers for itself
				}
				why, reason = "retired", "was retired before it answered"
			case m.Type == "failed": // marked by settleReport: it sent `failed` instead of an answer
				why, reason = "failed", orDash(m.Line)
			case m.Type == "cut": // marked by settleReport: its prompt was missing code and the app read no repository
				why, reason = "cut", "could not see all the code it reviewed"
			case m.Type == "limited": // marked by settleLimitedMember: its limit is too long to wait out
				// One moved or resumed since answers for itself; a replacement that was not to be had is tried again later.
				if !courierAtLimit(ag) || ag.PendingReopen != nil || !d.limitRetryDue(ag.Id) {
					continue
				}
				why, reason = "limited", "was at its usage limit"
			case m.Type == "exited": // marked by alertAsMember: its process ended with no answer
				if !stopped(ag) {
					continue // resumed since (`mesh resume`): it answers for itself
				}
				why, reason = "exited", "exited before it answered"
			case m.Type == "silent": // marked by alertAsMember: it ended a turn without reporting, and again after the nudge
				if stopped(ag) || ag.State == v1.AgentState_AGENT_STATE_WORKING {
					continue // retired, or at work again: it answers for itself
				}
				if text := d.partialAnswer(ctx, ag); text != "" {
					var ring *v1.Message
					if err := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
						cur, err := tx.GetAsk(a.Id)
						if err != nil || cur.Status != v1.AskStatus_ASK_STATUS_OPEN {
							return err
						}
						for i, mm := range cur.Members {
							if mm.AgentId == ag.Id && mm.Status == v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING {
								ring, err = d.settleMember(tx, cur, i, v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED, "partial", "ended its turn without reporting (no shell?): its last words are kept, partial", text)
								return err
							}
						}
						return nil
					}); err != nil {
						d.log.Warn("settling a silent reviewer as partial", "ask", a.Id, "agent", ag.Name, "err", err)
					}
					d.ringMsg(ring)
					why = ""
					break // settled as partial: skip replacement below
				}
				why, reason = "silent", "ended a turn without reporting, and again after a nudge"
			case !capped:
				toolRunning, toolMoved := d.openCodeToolRunning(ag)
				if toolRunning && toolMoved.IsZero() {
					toolMoved = now // the reply's clock is unknown: judge it from this pass
				}
				if !toolRunning {
					toolMoved = time.Time{}
				}
				if why, reason = memberTrouble(ag, m, a, cfg, now, d.lastOutputOf(ag), toolMoved, toolRunning); why == "" {
					continue
				}
			default:
				continue
			}
			if why == "" {
				break // the ask changed: the next pass looks at it again
			}
			if a.Kind == v1.AskKind_ASK_KIND_PEERS {
				d.replaceStuckPeer(ctx, a.Id, m.AgentId, why, reason)
			} else {
				d.replaceStuck(ctx, a.Id, m.AgentId, why, reason)
			}
			break // the ask changed: the next pass looks at it again
		}
	}
}

// movedSince is whether a member picked for replacement at its limit was reopened or resumed since.
func movedSince(tx *store.Tx, agentID string) bool {
	a, err := tx.GetAgent(agentID)
	return err == nil && (a.PendingReopen != nil || !courierAtLimit(a))
}

// replaceStuck replaces one member of an ask: the pick, the new reviewer, then in one write the settled member, the
// new one and the fresh deadline.
func (d *Daemon) replaceStuck(ctx context.Context, askID, stuckID, why, reason string) {
	r := d.store.Read(ctx)
	a, err := r.GetAsk(askID)
	if err != nil {
		return
	}
	// A limited or exited member nothing can replace is settled as it was before (`limited`, `lost`): the round does not
	// wait out its timeout.
	giveUp := func() {
		if why == "limited" && d.limitEndsInRound(r, a, stuckID) {
			return // nothing can take its place now: it stays pending and answers within the round
		}
		if why != "limited" && why != "exited" && why != "silent" && why != "retired" && why != "failed" && why != "cut" && why != "import_failed" {
			return
		}
		var ring *v1.Message
		err := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
			cur, err := tx.GetAsk(askID)
			if err != nil || cur.Status != v1.AskStatus_ASK_STATUS_OPEN {
				return err
			}
			for i, m := range cur.Members {
				if m.AgentId == stuckID && m.Status == v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING {
					line := m.Line // the reason settleLimitedMember or alertAsMember gave
					if why == "exited" {
						ring, err = d.settleMember(tx, cur, i, v1.AskMemberStatus_ASK_MEMBER_STATUS_LOST, "lost", orDash(line), "")
						return err
					}
					if why == "silent" { // as it was settled before a replacement was tried: no answer
						ring, err = d.settleMember(tx, cur, i, v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED, "silent", orDash(line), "")
						return err
					}
					if why == "retired" || why == "failed" || why == "cut" { // its replacements are used up (or nothing can take its place): settled as marked
						ring, err = d.settleMember(tx, cur, i, v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED, why, orDash(line), m.Text)
						return err
					}
					if why == "import_failed" { // its report says so, the member carries no mark
						ring, err = d.settleMember(tx, cur, i, v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED, why, reason, "")
						return err
					}
					if line == "" {
						line = "at its usage limit, and no other reviewer could take its place"
					}
					ring, err = d.settleMember(tx, cur, i, v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED, "limited", line, "")
					return err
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
		giveUp() // the ask's replacements are used up
		return
	}
	caller, err := d.getAgent(r, a.CallerId)
	if err != nil {
		giveUp()
		return
	}
	actor := askerActor(caller, a)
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
		giveUp() // the PR moved on: a stuck member is left to the round's own timeout
		return
	}
	author := d.reviewAuthor(ctx, r, actor, a.Repo, pr.HeadRef)
	var pick reviewerPick
	if a.RelayStep > 0 {
		slot, err := d.relaySlot(r, d.relaySetting(ctx, r, actor, a.Repo, pr, d.classifyPR(ctx, r, a.Repo, pr)), int(a.RelayStep), a.RunId, a.Repo)
		if err != nil {
			giveUp()
			return
		}
		cands, _, _ := d.relayCandidates(r, a.RunId, slot, inRound, a.Tier, a.Repo, d.freeModelsOff(r, a.Repo))
		if len(cands) > 0 && !d.peakOf(r, cands[0].Kind, cands[0].Model).ok() {
			pick = cands[0]
		}
	} else if picks, _, err := d.pickReviewers(r, "auto", a.Size, a.Tier, author, nil, a.Repo, d.leanFor(r, a.RunId, a.Repo), inRound...); err == nil {
		if i := slices.IndexFunc(picks, func(p reviewerPick) bool { return !d.peakOf(r, p.Kind, p.Model).ok() }); i >= 0 {
			pick = picks[i]
		}
	}
	// The web app is a candidate too, rated beside the CLI pick (a tie goes to the app): not on a re-review (its courier
	// reviews the whole diff), a relay's step, or urgent pace.
	web := false
	if a.RelayStep == 0 && a.Since == "" && d.leanFor(r, a.RunId, a.Repo).pace != paceUrgent {
		taken := map[string]bool{}
		for _, p := range inRound {
			taken[p.Family] = true
		}
		if best, bl, ok := d.webAppBest(actx, r, actor, a.Repo, pr, a.Tier, author, taken); ok && (pick.Kind == "" || bl >= d.reviewStrength(r, pick.Kind, pick.Model, levelOfTier(a.Tier))) {
			pick, web = best, true
		}
	}
	if pick.Kind == "" {
		giveUp() // nothing else to ask: a stuck member waits for the timeout as before
		return
	}
	if !web {
		if pw := d.patientPickWait(r, d.leanFor(r, a.RunId, a.Repo), pick.Kind, pick.Model); pw.ok() {
			// Patient pace: the replacement is a fitting free or local reviewer that cannot start yet but comes back
			// by itself. Wait for it — keep the member pending and push the round's deadline past its release (only
			// when the deadline no longer covers it, so a pass a minute later does not extend it again) — rather
			// than giving up or taking a paid reviewer in its place. A local engine has no known release (it is
			// polled every patientRoundPoll): the round's own deadline bounds that wait, so it is not extended.
			if d.isLocal(pick.Kind, pick.Model) {
				return
			}
			if werr := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
				cur, err := tx.GetAsk(askID)
				if err != nil || cur.Status != v1.AskStatus_ASK_STATUS_OPEN || cur.Deadline == nil {
					return err
				}
				for _, m := range cur.Members {
					if m.AgentId == stuckID && m.Status == v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING && !cur.Deadline.AsTime().After(pw.releaseAt) {
						cur.Deadline = timestamppb.New(pw.releaseAt.Add(cur.Deadline.AsTime().Sub(cur.CreatedAt.AsTime())))
						return tx.PutAsk(cur)
					}
				}
				return nil
			}); werr != nil {
				d.log.Warn("extending a round past a patient reviewer's release", "ask", askID, "err", werr)
			}
			return
		}
	}
	level, _ := d.settingString(r, "review.level."+sizeKey(a.Size))
	tier, effort := a.Tier, ""
	if pick.Profile != "" {
		tier, effort = pick.Tier, pick.Effort // a slot's `@profile` names both
	}
	var member *v1.AskMember
	var agent *v1.Agent
	if web {
		member, agent, _ = d.startSlotCourier(withCapShared(actx, shared), actor, &v1.RequestMeta{MutationId: why + ":" + a.Id + ":" + stuckID}, a.Repo, pr, pick, a.Size, a.Tier)
	} else {
		member, agent, _ = d.startReviewer(withCapShared(actx, shared), actor, reviewJob{kind: pick.Kind, model: pick.Model, family: pick.Family, pin: pick.pinned, fromChain: pick.fromChain,
			tag: pick.Kind + "-2", pr: pr, top: a.Repo, level: level, tier: tier, fallback: effort, job: reviewJobOf(a.Size, tier, a.RelayStep > 0, false), profile: pick.Profile, body: a.Body, relay: a.RelayStep > 0,
			since: a.Since, narrow: a.Since != "" && narrowSince(ctx, a.Repo, a.Since, pr.Head), // a round on the fix commits stays one
			meta: &v1.RequestMeta{MutationId: why + ":" + a.Id + ":" + stuckID}})
	}
	if agent == nil {
		giveUp()
		return
	}
	var ring, told *v1.Message
	var kept bool
	// Under the stuck reviewer's lock, as settleLimit moves it: one moved meanwhile answers for itself, and the
	// replacement just started is the one retired.
	mu := d.agentLock(stuckID)
	mu.Lock()
	err = d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
		cur, err := tx.GetAsk(a.Id)
		if err != nil || cur.Status != v1.AskStatus_ASK_STATUS_OPEN {
			return err
		}
		if why == "limited" && movedSince(tx, stuckID) {
			return nil
		}
		for _, m := range cur.Members {
			if m.AgentId == stuckID && m.Status == v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING {
				m.Status, m.Type = v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED, why
				m.Line = fmt.Sprintf("%s and was "+replacedMark+"%s (%s)", reason, member.Name, pick.Kind)
				// The asker hears it now, not in the round's message at the end.
				if sa, gerr := tx.GetAgent(stuckID); gerr == nil {
					var terr error
					if told, terr = d.noteParentTx(tx, sa, "replaced", fmt.Sprintf("%s %s; %s (%s) takes its place in the same round.", sa.Name, reason, member.Name, pick.Kind), true); terr != nil {
						return terr
					}
				}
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
	mu.Unlock()
	if err != nil {
		d.log.Warn("replacing a stuck reviewer", "ask", a.Id, "err", err)
	}
	d.ringMsg(ring)
	d.ringMsg(told)
	retire := stuckID
	if !kept {
		retire = agent.Id
	}
	if _, err := d.RetireAgent(actx, connect.NewRequest(&v1.RetireAgentRequest{Meta: &v1.RequestMeta{MutationId: why + "-retire:" + a.Id + ":" + retire}, Agent: retire})); err != nil {
		d.log.Warn("retiring a reviewer", "agent", retire, "err", err)
	}
}
