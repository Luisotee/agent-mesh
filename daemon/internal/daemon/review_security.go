package daemon

import (
	"context"
	"fmt"
	"strings"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/reviewclass"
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

// securityRequired reports whether the PR of a worker must have a security review before it is settled: its
// class in force is security (classifyPR: an agent's record, or the diff where the author has no lead) in a repo
// the security review is on for, a root or the user
// forced one at spawn/approve (`--security`, stored on the worker — a worker's own marking is never stored),
// or a security review of it exists (someone judged it to need one). The force stacks on top of the
// class; a Failed classification never counts as security, and its outcome stays NEEDS YOU on its own word.
// hasClass is false only where no classification was read (a merged/closed PR, or a read path that
// skipped it): the stored force and an existing security review still make one required there, and
// reviewOutcome fails an open PR with no class closed instead of trusting that fallback.
func (d *Daemon) securityRequired(r store.Reader, self *v1.Agent, repo string, sec []*v1.Ask, class reviewclass.Result, hasClass bool) bool {
	if len(sec) > 0 {
		return true
	}
	if self == nil {
		return false
	}
	if repo == "" {
		repo = self.Repo
	}
	if !d.securityEnabled(r, repo) {
		return false
	}
	return self.Security || hasClass && !class.Failed && class.Has(reviewclass.Security)
}

// securityForcedBy reports whether the actor may force a security review onto a worker with
// `--security` at spawn/approve: the user (a device), a run's lead (a root), or the host bridging
// for one. A worker's own `--security` is ignored (recorded with a notice, never stored), so a
// worker cannot mark its own PR — or clear a lead's marking — either way.
func securityForcedBy(actor *v1.Actor) bool {
	if actor == nil {
		return false
	}
	switch actor.Class {
	case v1.ActorClass_ACTOR_CLASS_DEVICE, v1.ActorClass_ACTOR_CLASS_ROOT, v1.ActorClass_ACTOR_CLASS_HOST:
		return true
	}
	return false
}

// securityOutcome is what a PR's security reviews add to its outcome line: why it is not settled (no review, one
// not judged yet, a blocking finding declined) and the fragment SETTLED shows. required says the PR needs one.
func securityOutcome(repo, pr string, sec []*v1.Ask, required, noUsableReviewer bool) (why []string, settled string) {
	if len(sec) == 0 {
		if required && noUsableReviewer {
			why = append(why, "security review not run: no usable reviewer on this host (the PR's own review went on without it)")
		} else if required {
			why = append(why, fmt.Sprintf("it needs a security review (its class is security, or a root/user forced one with `--security`) and has none: `mesh ask --repo %s --review %s --security`", repo, pr))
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
	notRun := false
	for _, m := range last.Members {
		if strings.Contains(m.Line, replacedMark) {
			continue // a reviewer another took the place of (limited): the one that took it is the review
		}
		if m.Type == "limited" && m.Status == v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED {
			notRun = true // at a usage limit with no other reviewer to take its place: no review was given
			why = append(why, "security review not run: "+m.Name+" was at a usage limit and no other reviewer could take its place")
			continue
		}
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
	if len(names) == 0 && notRun {
		return why, ""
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

// computedSecurityChain is the computed security ordering when no chain/setting is pinned: the catalog's
// (review, strong, strength) ranking for the repo. It is the one shared ordering for the security pass and
// for `review.relay.security`'s computed slot — and it never reorders by price: a free model is a full
// agent here, so no entry is demoted for being free (the old paid-first partition is gone). Under urgent pace,
// the strong-rated candidates are ordered by speed without ever lowering the strong level.
func (d *Daemon) computedSecurityChain(r store.Reader, runID, repo string) []string {
	var ln lean
	if p, _ := d.paceFor(r, runID, repo); p == paceUrgent {
		ln = lean{pace: paceUrgent, run: runID}
	}
	return d.catalogReviewChainBand(r, routing.Strong, true, "", repo, ln)
}

// securityChain is the one slot of `review.security.chain` (a flat list of entries is read the same way),
// or the computed ordering when none is pinned. repo is the PR's repo top, for a computed chain's
// `repos.no_free_models` rule.
func (d *Daemon) securityChain(r store.Reader, runID, repo string) []string {
	v, err := d.Setting(r, "review.security.chain")
	if err != nil {
		return nil
	}
	slots, _ := v.([]any)
	if len(slots) == 0 {
		return d.computedSecurityChain(r, runID, repo)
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

// roundFamilies are the model families of a PR's ordinary reviewers so far (every non-security review ask's
// members that were asked): the security reviewer prefers another family at the same review strength.
func roundFamilies(r store.Reader, pr string) map[string]bool {
	out := map[string]bool{}
	asks, err := r.PRAsks(pr)
	if err != nil {
		return out
	}
	rounds, _ := securitySplit(asks)
	for _, a := range rounds {
		for _, m := range a.Members {
			if m.Status != v1.AskMemberStatus_ASK_MEMBER_STATUS_NOT_ASKED {
				out[modelFamily(m.Kind, m.Model)] = true
			}
		}
	}
	delete(out, "")
	return out
}

// pickSecurityReviewer chooses the one fresh security reviewer from `review.security.chain`: the chain order
// (a pinned chain as the user set it, or the computed catalog ordering) is kept, and strength only decides
// between entries. The first normal usable entry F sets the strength band R (its catalog review rating, capped
// at the job's level; a model the catalog does not rate counts as that band). The pick is the first normal
// usable entry, in chain order, at least as strong as R whose family is neither the author's nor one the PR's
// ordinary reviewers already had; failing that, the first as strong that is not the author's family; failing
// that, F itself (a fresh session). Another family thus wins only among entries of about the same review
// strength, never by being weaker; a family the round had is a second-pass addition, not a substitute for the
// security pass. Entries that cannot run now are passed by with their reason in notes, never held; a CLI off for
// reviews by default is used only when nothing else is usable (never lock the host out). ok is false with every
// entry's reason in notes when none is usable.
func (d *Daemon) pickSecurityReviewer(ctx context.Context, r store.Reader, runID, top, explicitTier string, author reviewerAuthor, taken map[string]bool) (reviewerPick, []string, bool) {
	chain := d.securityChain(r, runID, top)
	if len(chain) == 0 {
		return reviewerPick{}, []string{"`review.security.chain` names no reviewer"}, false
	}
	secLean := lean{run: runID}
	if p, _ := d.paceFor(r, runID, top); p == paceUrgent {
		secLean.pace = paceUrgent
	}
	tierBase := explicitTier
	if tierBase == "" {
		tierBase = "strong"
	}
	tier := tierBase
	level := levelOfTier(tier)
	af := author.family()
	off := d.freeModelsOff(r, top)
	d.warmReviewUsage(ctx, r) // every entry below is tested against meters this fresh (usableAccount)
	resolveEntry := func(e string) (reviewerPick, string) {
		k, model := splitSlot(e)
		if profileEntry(k, model) {
			p, why := d.profilePick(r, k, orDefault(model, k), top, off, runID)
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
			return d.pinnedPick(r, k, model, top, off, runID, false, false)
		}
		if ok, why := d.kindAvailableJob(r, k, tier, top, off, "review_risky", runID); !ok {
			if why != "" {
				return reviewerPick{}, why
			}
			return reviewerPick{}, e + " has no model to start on now"
		}
		// A bare kind resolves to a model of a family the round hasn't had when one exists;
		// a family the round did have is passed over across entries by the walk below.
		p, ok := d.resolvePickBand(r, k, tier, top, off, "review_risky", taken, author, secLean)
		if !ok {
			return reviewerPick{}, e + " has no model to start on now"
		}
		p.Tier = tier
		return p, ""
	}
	familyNote := func(f string) string {
		switch {
		case af != "" && f == af:
			return " of the author's family"
		case taken[f]:
			return " of the round's family"
		}
		return " of another family"
	}
	var notes []string
	var fallback reviewerPick // the first usable entry a CLI turned off for reviews: asked only if nothing else is
	var peak reviewerPick     // the first usable entry in a peak window: the caller waits for it
	var base reviewerPick     // F: the first normal usable entry, which sets the strength band
	var baseEntry, baseLabel string
	var baseStrength routing.Level
	var alt reviewerPick // first normal usable non-author entry at least as strong as F (else F itself when non-author)
	var altEntry, altLabel string
	for ci := 0; ci < len(chain); ci++ {
		e := chain[ci]
		p, why := resolveEntry(e)
		if p.Kind == "" {
			if why != "" {
				notes = append(notes, why)
			}
			if k, m := splitSlot(e); m != "" && !profileEntry(k, m) {
				d.nextOnSameCLI(r, chain, ci, k, m, level) // a held model's CLI tries its next model first
			}
			continue
		}
		model := p.Model
		if model == "" {
			_, model = splitSlot(e)
		}
		strength, label := d.reviewStrengthLabel(r, p.Kind, model, level)
		if base.Kind != "" && strength < baseStrength {
			notes = append(notes, fmt.Sprintf("kept %s (%s) over weaker %s (%s)%s: a fresh session", baseEntry, baseLabel, e, label, familyNote(p.Family)))
			continue
		}
		if offForReview, _ := d.kindFiltered(r, p.Kind, "review"); offForReview {
			if fallback.Kind == "" {
				fallback = p
			}
			continue
		}
		if d.peakOf(r, p.Kind, model).ok() {
			if peak.Kind == "" {
				peak = p
				peak.Model = model
			}
			continue
		}
		authorFamily := af != "" && p.Family == af
		if base.Kind == "" {
			base, baseEntry, baseLabel, baseStrength = p, e, label, strength
			if !authorFamily && !taken[p.Family] {
				return p, notes, true // F itself is ideal: first in chain order, other family at its own strength
			}
			if !authorFamily {
				alt, altEntry, altLabel = p, e, label
			}
			continue
		}
		if authorFamily {
			notes = append(notes, fmt.Sprintf("%s (%s) is of the author's family: passed over", e, label))
			continue
		}
		if !taken[p.Family] {
			return p, notes, true // another family at F's strength or better: the ideal pick
		}
		notes = append(notes, fmt.Sprintf("%s (%s) is a family the PR's reviewers already had: passed over", e, label))
		if alt.Kind == "" {
			alt, altEntry, altLabel = p, e, label
		}
	}
	if base.Kind != "" {
		if alt.Kind != "" {
			notes = append(notes, fmt.Sprintf("no entry of another family than the author's and the PR's reviewers could run at the review strength of %s (%s): %s (%s) reviews it again, as a fresh session", baseEntry, baseLabel, altEntry, altLabel))
			return alt, notes, true
		}
		notes = append(notes, fmt.Sprintf("no entry of another family could run at the review strength of %s (%s): %s reviews it as a fresh session", baseEntry, baseLabel, base.Family))
		return base, notes, true
	}
	if peak.Kind != "" {
		return peak, notes, true
	}
	if fallback.Kind != "" {
		notes = append(notes, fmt.Sprintf("%s is not used for review by default, and no other entry of `review.security.chain` is usable: it is asked anyway", fallback.Kind))
		return fallback, notes, true
	}
	if len(notes) == 0 {
		notes = []string{"no entry of `review.security.chain` is installed or free"}
	}
	return reviewerPick{}, notes, false
}

// hasUsableSecurityReviewer reports whether the chain pick would find a reviewer now (used to skip, never
// hold, a step that needs one on a host with none).
func (d *Daemon) hasUsableSecurityReviewer(ctx context.Context, r store.Reader, runID, top string) bool {
	_, _, ok := d.pickSecurityReviewer(ctx, r, runID, top, "", reviewerAuthor{}, nil)
	return ok
}
