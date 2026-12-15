package daemon

import (
	"context"
	"fmt"
	"strings"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// securityAsksMax is how many security reviews a worker may ask of one PR: the first, and one more of the fixes
// it made for it. The root and the user ask as many as they judge.
const securityAsksMax = 2

// securityEnabled reports whether the repo gets the security step: it is on by default in every repo, and
// `review.security.skip` is the user's opt-out list.
func (d *Daemon) securityEnabled(r store.Reader, repo string) bool {
	return repo != "" && !inRepoList(d.strings(r, "review.security.skip"), repo)
}

// securityGuard refuses a worker's security review of a repo in `review.security.skip`: the step is off there
// by the user's choice, so a worker may not start it there. The root and the user may ask for one of any PR.
func (d *Daemon) securityGuard(_ context.Context, r store.Reader, actor *v1.Actor, top string) error {
	if d.selfWorker(r, actor) == nil || d.securityEnabled(r, top) {
		return nil
	}
	return denied("%s is in `review.security.skip`, so it has no security review: only your parent asks one of a repo that opted out", top)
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
// marked the worker security-sensitive (`--security` at spawn or approve) in a repo the security review is on
// for, or a security review of it exists (someone judged it to need one).
func (d *Daemon) securityRequired(r store.Reader, self *v1.Agent, sec []*v1.Ask) bool {
	return len(sec) > 0 || self.Security && d.securityEnabled(r, self.Repo)
}

// securityOutcome is what a PR's security reviews add to its outcome line: why it is not settled (no review, one
// not judged yet, a blocking finding declined) and the fragment SETTLED shows. required says the PR needs one.
func securityOutcome(self *v1.Agent, pr string, sec []*v1.Ask, required, noUsableReviewer bool) (why []string, settled string) {
	if len(sec) == 0 {
		if required && noUsableReviewer {
			why = append(why, "security review not run: no usable reviewer on this host (the PR's own review went on without it)")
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

// The security chain's scoring (`review.security.chain`): strength class times quota headroom, in one place.
const (
	securityStrengthStrong = 3
	securityStrengthMid    = 2
	securityStrengthLight  = 1
	// A bare kind entry takes its strong class.
	securityStrengthBare = securityStrengthStrong

	securityHeadroomFull    = 1.0
	securityHeadroomNear    = 0.4
	securityHeadroomBlocked = 0.0
	// securityNearReservePct is how many points under a window's reserve line count as near it.
	securityNearReservePct = 10.0
)

// securityChain is the one slot of `review.security.chain` (a flat list of entries is read the same way).
// repo is the PR's repo top, for a computed chain's `repos.no_free_models` rule.
func (d *Daemon) securityChain(r store.Reader, repo string) []string {
	v, err := d.Setting(r, "review.security.chain")
	if err != nil {
		return nil
	}
	slots, _ := v.([]any)
	if len(slots) == 0 {
		chain := d.catalogReviewChain(r, routing.Strong, true, "", repo)
		// A security reviewer is the strongest fitting model, not the cheapest: routing.free_first
		// lists review, so a computed chain can rank a free model first. Keep free entries in the
		// chain as fallbacks (never lock a host out), but behind every paid one.
		var paid, free []string
		for _, e := range chain {
			k, m := splitSlot(e)
			if d.planFree(k, m) {
				free = append(free, e)
			} else {
				paid = append(paid, e)
			}
		}
		return append(paid, free...)
	}
	if sl, ok := slots[0].([]any); ok {
		var out []string
		for _, x := range sl {
			if e, ok := x.(string); ok && e != "" {
				out = append(out, e)
			}
		}
		return out
	}
	var out []string
	for _, x := range slots {
		if e, ok := x.(string); ok && e != "" {
			out = append(out, e)
		}
	}
	return out
}

func sameTierModel(a, b string) bool {
	return a == b || strings.HasSuffix(a, "/"+b) || strings.HasSuffix(b, "/"+a)
}

// securityStrength is an entry's strength class: tier membership in the feed's tier chains (strong 3, mid 2,
// light 1), or, for a bare kind with no model to tell, its tier's class (a bare kind: its strong class).
func (d *Daemon) securityStrength(r store.Reader, kind, model, tier string) int {
	if model != "" {
		for _, tc := range []struct {
			name  string
			score int
		}{{"strong", securityStrengthStrong}, {"mid", securityStrengthMid}, {"light", securityStrengthLight}} {
			chain, _, err := d.tierChain(r, kind, tc.name)
			if err != nil {
				continue
			}
			for _, m := range chain {
				if sameTierModel(m, model) {
					return tc.score
				}
			}
		}
		return securityStrengthLight
	}
	switch tier {
	case "strong", "top":
		return securityStrengthBare
	case "mid":
		return securityStrengthMid
	default:
		return securityStrengthLight
	}
}

// securityNearReserve reports whether a window the model draws on is within securityNearReservePct points of
// its reserve line, on the readings the reserve check already uses.
func (d *Daemon) securityNearReserve(ctx context.Context, r store.Reader, kind, model string) bool {
	limKind := kind
	if goModel(kind, model) {
		limKind = "opencode"
	}
	lim := d.reserveLimits(r, limKind)
	if lim.off() {
		return false
	}
	near := func(used float64, weekly bool) bool {
		return used >= lim.stopLine(weekly)-securityNearReservePct
	}
	switch {
	case goModel(kind, model):
		meter, _ := d.goUsage(ctx, goHoldAccount(kind, ""), false, false)
		for _, w := range meter.Windows {
			if near(w.Percent, w.Key != "rolling") {
				return true
			}
		}
	case kind == "claude":
		snap := d.claudeUsage(ctx, "", false, false)
		if snap == nil {
			return false
		}
		now := d.now()
		for key, w := range snap.Windows {
			if claudeWindowApplies(key, model) && !claudeWindowStale(w, now) && near(w.Used, key != "five_hour") {
				return true
			}
		}
	case kind == codex.Kind:
		if r := d.codexRateLimitsCached(""); r != nil {
			now := d.now()
			for _, w := range r.windows {
				if !codexWindowStale(w.resets, now) && near(w.used, w.weekly) {
					return true
				}
			}
		}
	case kind == "agy":
		rows, _ := d.cachedAgyUsageRows("", d.now())
		// Only the entry's own model rows count, as in agyModelAtReserveCached: another model's near-reserve
		// row must not drop this entry's headroom.
		id, disp := d.resolveAgyModelDisplay(ctx, model, "", false)
		lim = lim.forModel(id, disp)
		for _, row := range agy.ModelRows(id, disp, rows) {
			if near(100-float64(row.Left), row.Weekly()) {
				return true
			}
		}
	}
	return false
}

// securityHeadroom is an entry's quota headroom: 0 when ReserveGuard refuses it (at a limit or its reserve,
// held pools included via the pick checks), 0.4 near a reserve, 1 otherwise.
func (d *Daemon) securityHeadroom(ctx context.Context, r store.Reader, runID, kind, model string) float64 {
	if err := d.ReserveGuard(ctx, r, runID, kind, "", model, "", "the security review", true); err != nil {
		return securityHeadroomBlocked
	}
	if d.securityNearReserve(ctx, r, kind, model) {
		return securityHeadroomNear
	}
	return securityHeadroomFull
}

// pickSecurityReviewer chooses the one fresh security reviewer from `review.security.chain`: mode shaping
// and `authorLast` first, then each usable entry scored strength times
// headroom, ties by chain order. Entries that cannot run now are passed by with their reason in notes,
// never held; a CLI off for reviews by default is used only when nothing else is usable (never lock the
// host out). ok is false with every entry's reason in notes when none is usable.
func (d *Daemon) pickSecurityReviewer(ctx context.Context, r store.Reader, runID, top, explicitTier string, author reviewerAuthor) (reviewerPick, []string, bool) {
	chain := d.securityChain(r, top)
	if len(chain) == 0 {
		return reviewerPick{}, []string{"`review.security.chain` names no reviewer"}, false
	}
	tierBase := explicitTier
	if tierBase == "" {
		tierBase = "strong"
	}
	tier := tierBase
	chain = authorLast(chain, author)
	off := d.freeModelsOff(r, top)
	resolveEntry := func(e string) (reviewerPick, string) {
		k, model := splitSlot(e)
		if profileEntry(k, model) {
			p, why := d.profilePick(r, k, orDefault(model, k), top, off)
			if why != "" {
				return reviewerPick{}, why
			}
			if p.Tier == "" {
				p.Tier = tier
			}
			return p, ""
		}
		if reason := d.cliSkipReason(k); reason != "" {
			return reviewerPick{}, k + " is " + reason
		}
		if model != "" {
			return d.pinnedPick(r, k, model, top, off)
		}
		if ok, why := d.kindAvailableJob(r, k, tier, top, off, "review_risky"); !ok {
			if why != "" {
				return reviewerPick{}, why
			}
			return reviewerPick{}, e + " has no model to start on now"
		}
		p, ok := d.resolvePick(r, k, tier, top, off, "review_risky", map[string]bool{}, author)
		if !ok {
			return reviewerPick{}, e + " has no model to start on now"
		}
		p.Tier = tier
		return p, ""
	}
	var notes []string
	var best, offBest reviewerPick
	bestScore, offBestScore := -1.0, -1.0
	for _, e := range chain {
		p, why := resolveEntry(e)
		if p.Kind == "" {
			if why != "" {
				notes = append(notes, why)
			}
			continue
		}
		model := p.Model
		if model == "" {
			_, model = splitSlot(e)
		}
		headroom := d.securityHeadroom(ctx, r, runID, p.Kind, model)
		if headroom == securityHeadroomBlocked {
			notes = append(notes, fmt.Sprintf("%s (%s) is at its limit or reserve: passed by", e, p.Kind))
			continue
		}
		score := float64(d.securityStrength(r, p.Kind, model, p.Tier)) * headroom
		if offForReview, _ := d.kindFiltered(r, p.Kind, "review"); offForReview {
			if score > offBestScore {
				offBest, offBestScore = p, score
			}
			continue
		}
		if score > bestScore {
			best, bestScore = p, score
		}
	}
	if best.Kind == "" && offBest.Kind != "" {
		best = offBest
		notes = append(notes, fmt.Sprintf("%s is not used for review by default, and no other entry of `review.security.chain` is usable: it is asked anyway", offBest.Kind))
	}
	if best.Kind == "" {
		if len(notes) == 0 {
			notes = []string{"no entry of `review.security.chain` is installed or free"}
		}
		return reviewerPick{}, notes, false
	}
	return best, notes, true
}

// hasUsableSecurityReviewer reports whether the chain pick would find a reviewer now (used to skip, never
// hold, a step that needs one on a host with none).
func (d *Daemon) hasUsableSecurityReviewer(ctx context.Context, r store.Reader, runID, top string) bool {
	_, _, ok := d.pickSecurityReviewer(ctx, r, runID, top, "", reviewerAuthor{})
	return ok
}
