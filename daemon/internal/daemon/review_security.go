package daemon

import (
	"context"
	"fmt"
	"strings"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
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
func securityOutcome(self *v1.Agent, pr string, sec []*v1.Ask, required bool) (why []string, settled string) {
	if len(sec) == 0 {
		if required {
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
	if len(names) == 0 {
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
