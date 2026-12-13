package daemon

import (
	"context"
	"fmt"
	"strings"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// securityAsksMax is how many security reviews a worker may ask of one PR: the first, and one more of the fixes
// it made for it. The root and the user ask as many as they judge.
const securityAsksMax = 2

// securityOptedIn reports whether the repo is in `review.security.repos`: only a repo the user opted in gets the
// security step on its own, and only there may a worker ask for it.
func (d *Daemon) securityOptedIn(r store.Reader, repo string) bool {
	return repo != "" && inRepoList(d.strings(r, "review.security.repos"), repo)
}

// securityGuard refuses a worker's security review of a repo that did not opt in (`review.security.repos`): the
// step is the user's choice per repo, so a worker may not start it elsewhere. The root and the user may ask for
// one of any PR.
func (d *Daemon) securityGuard(_ context.Context, r store.Reader, actor *v1.Actor, top string) error {
	if d.selfWorker(r, actor) == nil || d.securityOptedIn(r, top) {
		return nil
	}
	return denied("%s has not opted in to a security review (`review.security.repos`): only your parent asks one of a repo that did not", top)
}

// securityCeiling refuses a worker's security review past securityAsksMax for the PR. A review that gave nothing and
// will not (a limit, an exit) uses none up.
func (d *Daemon) securityCeiling(r store.Reader, actor *v1.Actor, pr *prInfo) error {
	if d.selfWorker(r, actor) == nil {
		return nil
	}
	all, err := r.PRAsks(pr.URL)
	if err != nil {
		return err
	}
	n := 0
	for _, a := range all {
		if !a.Security || a.CallerId != actor.Id || gaveNoReview(r, a) {
			continue
		}
		n++
	}
	if n >= securityAsksMax {
		return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
			"PR #%d has had %d of at most %d security reviews: fix what you agree with from them and report `done`; your parent decides on more",
			pr.Number, n, securityAsksMax))
	}
	return nil
}

// securitySplit separates a PR's security reviews from its ordinary rounds.
func securitySplit(asks []*v1.Ask) (rounds, sec []*v1.Ask) {
	for _, a := range asks {
		if a.Security {
			sec = append(sec, a)
		} else {
			rounds = append(rounds, a)
		}
	}
	return rounds, sec
}

// securityRequired reports whether the PR of a worker must have a security review before it is settled: the root
// marked the worker security-sensitive (`--security` at spawn or approve) in a repo that opted in, or a security
// review of it exists (someone judged it to need one).
func (d *Daemon) securityRequired(r store.Reader, self *v1.Agent, sec []*v1.Ask) bool {
	return len(sec) > 0 || self.Security && d.securityOptedIn(r, self.Repo)
}

// securityOutcome is what a PR's security reviews add to its outcome line: why it is not settled (no review, one
// not judged yet, a blocking finding declined) and the fragment SETTLED shows. required says the PR needs one.
func securityOutcome(self *v1.Agent, pr string, sec []*v1.Ask, required, noClaude bool) (why []string, settled string) {
	if len(sec) == 0 {
		if required && noClaude {
			why = append(why, "security review not run: no Claude on this host (the PR's own review went on without it)")
		} else if required {
			why = append(why, fmt.Sprintf("it is security-sensitive and has no security review: `mesh ask --repo %s --review %s --security`", self.Repo, pr))
		}
		return why, ""
	}
	// Oldest first; the last one stands for the PR's head.
	last := sec[len(sec)-1]
	var findings, agreed, other, disagreed int32
	for _, a := range sec {
		for _, v := range a.Verdicts {
			findings += v.Agree + v.Other + v.Disagree
			agreed += v.Agree
			other += v.Other
			disagreed += v.Disagree
		}
	}
	var names []string
	for _, m := range last.Members {
		names = append(names, m.Name)
		judged := false
		for _, v := range last.Verdicts {
			if v.Reviewer == m.Name {
				judged = true
			}
		}
		if !judged {
			why = append(why, "the security review by "+m.Name+" has no verdict recorded (it is not a clean one until it does)")
		}
	}
	if len(names) == 0 && last.Status != v1.AskStatus_ASK_STATUS_QUEUED {
		why = append(why, "no security reviewer could be asked")
	}
	return why, fmt.Sprintf("security by %s at %s (%d finding(s): %d agreed, %d other, %d disagreed)",
		strings.Join(names, ", "), short(last.Head), findings, agreed, other, disagreed)
}

// securityReported is whether a security review's reviewer has sent its `done`: the review is not collected, so no
// member is marked answered, and the report is what says it finished.
func securityReported(r store.Reader, a *v1.Ask) bool {
	for _, m := range a.Members {
		ag, err := r.GetAgent(m.AgentId)
		if err != nil {
			continue
		}
		if rep, err := lastReport(r, ag); err == nil && rep != nil && rep.Type == v1.MessageType_MESSAGE_TYPE_DONE {
			return true
		}
	}
	return false
}

// securityHoldMeta is the key under which a held step's question is remembered, so the user is asked once for a step of a
// PR, not at every retry.
func securityHoldMeta(runID, pr, step string) string {
	return "security_hold:" + runID + ":" + pr + ":" + step
}

// holdSecurityStep is the answer to a Claude step of a security-sensitive PR that cannot run now (Claude is at a limit or
// its reserve): the daemon never swaps in another model for it (the user's rule: a risky, security-sensitive PR does not go
// on without Claude's security review, and agy is the only fallback of a relay's Claude steps, taken by the
// slot itself). The step is held: the run's lead is told, and the user is asked, once per step of the PR, what is blocked and
// why, to postpone it until Claude's quota returns or to decide otherwise. The returned error is the caller's answer:
// nothing was started, and it is not to review the PR another way.
func (d *Daemon) holdSecurityStep(ctx context.Context, actor *v1.Actor, pr *prInfo, repo, step, why string, agyFallback bool) error {
	r := d.store.Read(ctx)
	key := securityHoldMeta(actor.RunId, pr.URL, step)
	if v, err := r.Meta(key); err == nil && v != "" {
		return d.securityHeldError(pr, step, why, false)
	}
	asked := false
	var root *v1.Agent
	if agents, err := r.ListAgents(actor.RunId); err == nil {
		for _, a := range agents {
			if a.Role == v1.AgentRole_AGENT_ROLE_ROOT && !stopped(a) {
				root = a
				break
			}
		}
	}
	fallback := "The daemon does not use another model for it"
	if agyFallback {
		fallback = "The daemon does not use another model for it beyond agy, the fallback of a relay's Claude step, which could not run either"
	}
	// A logged-out Claude is fixed by logging in, not by waiting for the window; the question says which.
	next := "Postpone it until Claude's quota returns, or the run's lead lets Claude run past its reserve (`mesh reserve off` for this run), or decide otherwise (" +
		"or take the repo out of `review.security.repos`, which ends the security requirement for it)."
	if strings.Contains(why, "not logged in") {
		next = "Log in to Claude on the host and start the step again, or decide otherwise " +
			"(take the repo out of `review.security.repos`, which ends the security requirement for it)."
	}
	question := fmt.Sprintf("[mesh hold] PR #%d of %s is risky and security-sensitive, so its %s must run on Claude, and Claude cannot now: %s. "+
		"%s, so the step is held. %s", pr.Number, repo, step, why, fallback, next)
	if root != nil {
		var told *v1.Message
		err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
			if err := tx.PutMeta(key, "1"); err != nil {
				return err
			}
			// Put as a question of the run's lead to the user, so it waits in the user's list and the apps' notice as any
			// lead's question does.
			msg := &v1.Message{Id: ids.New("m", 10), RunId: root.RunId, ToId: userRecipient, ToName: userRecipient,
				From: &v1.Actor{Id: root.Id, Name: root.Name, Class: v1.ActorClass_ACTOR_CLASS_ROOT, RunId: root.RunId},
				Type: v1.MessageType_MESSAGE_TYPE_QUESTION, Body: question, CreatedAt: tsOf(tx.Now()), DeliveredAt: tsOf(tx.Now())}
			if err := tx.PutMessage(msg); err != nil {
				return err
			}
			if _, err := tx.AppendEvent(&v1.Event{RunId: root.RunId, AgentId: root.Id,
				Payload: &v1.Event_MessageSent{MessageSent: &v1.MessageSent{Message: msg}}}); err != nil {
				return err
			}
			cur, err := tx.GetAgent(root.Id)
			if err != nil || stopped(cur) {
				return nil
			}
			told, err = tellTx(tx, cur, fmt.Sprintf("The %s of PR #%d is held (Claude cannot run it: %s) and the user was asked what to do. "+
				"Do not review the PR another way; wait for the user's answer.", step, pr.Number, why))
			return err
		})
		if err != nil {
			d.log.Warn("could not ask the user about a held security step", "pr", pr.URL, "step", step, "err", err)
		} else {
			asked = true
			if told != nil && d.notify != nil {
				d.notify(root.Id)
			}
		}
	}
	return d.securityHeldError(pr, step, why, asked)
}

// clearSecurityHold forgets that a step was held, once it could start: a later block of the same step asks again.
func (d *Daemon) clearSecurityHold(ctx context.Context, runID, pr, step string) {
	key := securityHoldMeta(runID, pr, step)
	if v, err := d.store.Read(ctx).Meta(key); err != nil || v == "" {
		return
	}
	_ = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error { return tx.PutMeta(key, "") })
}

func (d *Daemon) securityHeldError(pr *prInfo, step, why string, asked bool) error {
	told := "the user was asked earlier"
	if asked {
		told = "the user was asked what to do"
	}
	return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
		"held: PR #%d is security-sensitive and its %s needs Claude, which cannot now (%s); %s. Do not review it another way: report `done` saying the step is held and wait for the user's answer",
		pr.Number, step, why, told))
}

// claudeBlocked says why Claude cannot start a reviewer now for a run: its models are all held at a limit, or its quota
// is at the reserve (`ReserveGuard`). "" when it can.
func (d *Daemon) claudeBlocked(ctx context.Context, r store.Reader, runID string) string {
	if !d.installed("claude") {
		return "" // not a wait that ends: a host with no Claude is not held (the caller says so)
	}
	if until, err := d.anyAccountFree(r, "claude", holdAll, d.now()); err == nil && !until.IsZero() {
		return "Claude is at its usage limit until " + until.Local().Format("2006-01-02 15:04 -0700")
	}
	if err := d.ReserveGuard(ctx, r, runID, "claude", "", "", "", "the security review", true); err != nil {
		return firstLine(strings.TrimPrefix(err.Error(), "resource_exhausted: "))
	}
	return ""
}
