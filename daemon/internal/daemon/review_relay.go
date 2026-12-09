package daemon

// A relay for a risky PR (ORCHESTRATE.md, "Reviewing a PR"): reviewers go one at a time, each on code the earlier
// one's findings already fixed. One command, `mesh ask --review <PR> --relay`, run again after the author has
// pushed each step's fixes, starts the next step; the daemon keeps the state (which kind reviewed, at which
// head, how many steps) so the root passes no --since and no note, and a step is no round of the PR's
// (`roundsOf` leaves it out).
//
// Each step's reviewer is its slot of `review.relay` (a security-sensitive PR's: `review.relay.security`), the slot's first
// entry that is installed, free and has not failed in this step: a reviewer that exited with no report, or hit a limit,
// sends the same step to the next entry.
//
//	step 1: A reviews the whole PR.
//	step 2: B reviews the whole PR at the new head, told which commits fixed an earlier review.
//	step 3: slot 3, on the fix commits only: A's own agent again when slot 3 names A's CLI and family, else a fresh one.

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// relaySteps is at most this many.
const relaySteps = 3

// relayJob is what a relay step tells reviewRoundOf: its number, the first step's ask, the commit to review from
// ("" for the whole PR) and the earlier ask whose reviewer is resumed.
type relayJob struct {
	step  int
	of    string
	since string
	reuse *v1.Ask
	pick  *reviewerPick // the reviewer and model the step chose (relayStep)
	// alts are the later entries of the slot that could start (installed, free, not held, not at a reserve): when the
	// chosen reviewer cannot be started (its spawn is refused), the next of them is tried, and the step fails only when
	// the whole slot is used up (reviewRoundOf).
	alts  []reviewerPick
	skips []string // why the entries that could not even be picked were passed by, named in a failure
	notes []string // what the answer tells the root about the choice (a slot's model that is the author's own family, an entry that failed)
}

// relayStepsOf are a relay's asks on a PR in this run, oldest first.
func (d *Daemon) relayStepsOf(r interface {
	PRAsks(string) ([]*v1.Ask, error)
}, runID, pr string) ([]*v1.Ask, error) {
	all, err := r.PRAsks(pr)
	if err != nil {
		return nil, err
	}
	var out []*v1.Ask
	for _, a := range all {
		if a.RelayStep > 0 && a.RunId == runID {
			out = append(out, a)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.AsTime().Before(out[j].CreatedAt.AsTime()) })
	return out, nil
}

// openRelayStep refuses while a step of the relay is still collecting its answer.
func openRelayStep(steps []*v1.Ask) error {
	for _, a := range steps {
		if a.Status == v1.AskStatus_ASK_STATUS_OPEN {
			return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
				"relay step %d of this PR is still collecting its answer (%s): its message comes when the reviewer has answered", a.RelayStep, a.Id))
		}
	}
	return nil
}

// relayOpenStep reads the PR's relay steps and refuses while one is open.
func (d *Daemon) relayOpenStep(r store.Reader, runID, pr string) error {
	steps, err := d.relayStepsOf(r, runID, pr)
	if err != nil {
		return err
	}
	return openRelayStep(steps)
}

// relayStep runs the next step of a PR's relay.
func (d *Daemon) relayStep(ctx context.Context, actor *v1.Actor, m *v1.AskRequest, body string) (*connect.Response[v1.AskResponse], error) {
	if m.Reviewers != "" || m.Kind != "" || m.Model != "" || m.Since != "" || len(m.Mcp) > 0 {
		return nil, invalid("a relay picks its reviewer, its model and its --since itself: give the repo, the PR (--review) and optionally --size, --tier and --body")
	}
	cm := proto.Clone(m).(*v1.AskRequest)
	if cm.Size == "" {
		cm.Size = "large"
	}
	if _, ok := sizes[cm.Size]; !ok {
		return nil, invalid("size %q: trivial, small or large", cm.Size)
	}
	top, err := d.repoTop(ctx, m.Repo)
	if err != nil {
		return nil, err
	}
	pr, err := d.resolvePR(ctx, top, m.Review)
	if err != nil {
		return nil, err
	}
	r := d.store.Read(ctx)
	steps, err := d.relayStepsOf(r, actor.RunId, pr.URL)
	if err != nil {
		return nil, err
	}
	if err := openRelayStep(steps); err != nil {
		return nil, err
	}
	var done []*v1.Ask // the steps that counted: finished with an answer
	for _, a := range steps {
		if answered(a) > 0 {
			done = append(done, a)
		}
	}
	n := len(done)
	if n == 0 {
		// A security-sensitive PR gets its security review before relay step 1: the ordinary reviewers then read the
		// code its findings already fixed.
		if self := d.selfWorker(r, actor); self != nil && d.securityRequired(r, self, nil) && d.installed("claude") { // with no Claude on the host the security review is skipped (the outcome says "no Claude")
			if all, err := r.PRAsks(pr.URL); err == nil {
				_, sec := securitySplit(all)
				if !slices.ContainsFunc(sec, func(a *v1.Ask) bool { return securityReported(r, a) }) {
					if slices.ContainsFunc(sec, func(a *v1.Ask) bool { return !gaveNoReview(r, a) }) {
						return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
							"PR #%d is security-sensitive: its security review has not reported yet; fix what you agree with when it does, then start the relay",
							pr.Number))
					}
					return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
						"PR #%d is security-sensitive: run its security review first (`mesh ask --repo %s --review %s --security`), fix what you agree with, then start the relay",
						pr.Number, top, m.Review))
				}
			}
		}
	}
	if n >= relaySteps {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
			"the relay is complete (%d steps): check the author's fix commits yourself (`git diff %s..<new head>`); no further review unless the user asks",
			relaySteps, short(done[n-1].Head)))
	}
	if n > 0 && done[n-1].Head == pr.Head {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
			"no commits since relay step %d reviewed %s: the author pushes the fixes for its findings first (when nothing is worth fixing, the relay is over)",
			n, short(pr.Head)))
	}
	job := &relayJob{step: n + 1}
	if n > 0 {
		job.of = done[0].Id
	}
	if cm.Tier == "" {
		cm.Tier = "strong" // only for a slot entry that names a kind and no model: a named model needs no tier
	}
	author := d.reviewAuthor(ctx, r, actor, top, pr.HeadRef)
	off := d.freeModelsOff(r, top)
	// The entries of this step's slot that already ran without a report: the step goes on to the next one.
	var failed []reviewerPick
	for _, a := range steps {
		if int(a.RelayStep) == job.step && answered(a) == 0 && a.Status != v1.AskStatus_ASK_STATUS_OPEN {
			for _, mem := range a.Members {
				if mem.Status != v1.AskMemberStatus_ASK_MEMBER_STATUS_NOT_ASKED {
					failed = append(failed, newPick(mem.Kind, mem.Model, false))
				}
			}
		}
	}
	relayKey := d.relaySetting(ctx, r, actor, top, pr.HeadRef)
	slot, err := d.relaySlot(r, relayKey, job.step)
	if err != nil {
		return nil, err
	}
	cands, notes, why := d.relayCandidates(r, actor.RunId, slot, failed, cm.Tier, top, off)
	if len(cands) == 0 && len(failed) > 0 { // every entry ran without a report: the first that can start tries again
		cands, notes, why = d.relayCandidates(r, actor.RunId, slot, nil, cm.Tier, top, off)
	}
	var pick reviewerPick
	if len(cands) > 0 {
		pick, job.alts, job.skips = cands[0], cands[1:], why
	}
	step := fmt.Sprintf("relay step %d", job.step)
	if pick.Kind == "" && relayKey == "review.relay.security" && len(slot) > 0 && strings.HasPrefix(slot[0], "claude") && d.installed("claude") {
		// A Claude step of a security-sensitive PR's relay on a host that has Claude: its slot's own fallback (agy) was
		// passed by too, and nothing else may stand in for it.
		return nil, d.holdSecurityStep(ctx, actor, pr, top, step, strings.Join(why, "; "), true)
	}
	if pick.Kind == "" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
			"relay step %d: no entry of its slot (`%s`) can review now: %s. Wait, change the setting, or review it yourself",
			job.step, relayKey, strings.Join(append(why, "(installed, free and not failed in this step: none)"), "; ")))
	}
	note := ""
	switch job.step {
	case 1:
	case 2:
		note = fmt.Sprintf("commits %s..%s fixed an earlier review; don't re-report what they fixed unless the fix is wrong", short(done[0].Head), short(pr.Head))
	default:
		note = fmt.Sprintf("commits %s..%s fixed an earlier review; don't re-report what they fixed unless the fix is wrong", short(done[0].Head), short(pr.Head))
		first := answeringPick(done[0])
		job.since = done[0].Head
		if first.Kind == pick.Kind && first.Family == pick.Family {
			job.reuse = done[0]
		}
	}
	if af := author.family(); af != "" && pick.Family == af {
		notes = append(notes, fmt.Sprintf("step %d runs on %s, the author's own model family: `%s` names it, so it is used as a fresh session with its own context", job.step, pick.Family, relayKey))
	}
	if relayKey == "review.relay.security" {
		d.clearSecurityHold(ctx, actor.RunId, pr.URL, step)
	}
	job.notes = notes
	job.pick = &pick
	job.skips = why
	cm.Reviewers = pick.Kind
	if note != "" {
		if body != "" {
			body = note + "\n\n" + body
		} else {
			body = note
		}
	}
	cm.Body = body
	return d.reviewRoundOf(ctx, actor, cm, body, job)
}

// answeringPick is the reviewer of an ask's first member that answered: its CLI and the model it ran on.
func answeringPick(a *v1.Ask) reviewerPick {
	for _, m := range a.Members {
		if m.Status == v1.AskMemberStatus_ASK_MEMBER_STATUS_ANSWERED {
			return newPick(m.Kind, m.Model, false)
		}
	}
	return reviewerPick{}
}

// relaySetting is the setting that names a PR's relay reviewers: `review.relay.security` when its author's worker was
// started with `--security` and its repo opted in (`review.security.repos`), else `review.relay`. The author is found as
// reviewAuthor finds it: the worker whose branch the PR is from, else the caller when it is a worker.
func (d *Daemon) relaySetting(ctx context.Context, r store.Reader, actor *v1.Actor, top, headRef string) string {
	a := prAuthorAgent(ctx, r, top, headRef)
	if a == nil {
		a = d.selfWorker(r, actor)
	}
	if a != nil && a.Security && d.securityOptedIn(r, a.Repo) {
		return "review.relay.security"
	}
	return "review.relay"
}

// relaySlot is the entries of step n's slot of the relay setting `key` (the last slot serves a step beyond the list).
func (d *Daemon) relaySlot(r store.Reader, key string, step int) ([]string, error) {
	v, err := d.Setting(r, key)
	if err != nil {
		return nil, err
	}
	slots, _ := v.([]any)
	if len(slots) == 0 {
		return nil, invalid("%s has no slot", key)
	}
	sl, _ := slots[min(step, len(slots))-1].([]any)
	var out []string
	for _, x := range sl {
		if e, ok := x.(string); ok {
			out = append(out, e)
		}
	}
	return out, nil
}

// relayCandidates are the entries of a slot that can review now, in the slot's order: each one is judged alone (relaySlotPick
// of a one-entry slot), so an entry that cannot start (not installed, held, at a reserve or quota stop) is passed by with
// its reason and the next one is looked at, and every entry that can is kept as a fallback for the one before it, in case
// its spawn is refused after all. why names each entry that could not be picked, and notes, when the first candidate
// was not the slot's first entry, says what it replaced.
func (d *Daemon) relayCandidates(r store.Reader, runID string, slot []string, failed []reviewerPick, tier, top, off string) (picks []reviewerPick, notes, why []string) {
	for _, e := range slot {
		p, _, w := d.relaySlotPick(r, runID, []string{e}, failed, tier, top, off)
		if p.Kind == "" {
			if len(w) == 0 {
				w = []string{e + " has no model to start on"}
			}
			why = append(why, w...)
			continue
		}
		if len(picks) == 0 && len(why) > 0 {
			notes = append(notes, "relay slot: "+strings.Join(why, "; ")+": takes "+e)
		}
		picks = append(picks, p)
	}
	return picks, notes, why
}

// relaySlotPick is the first entry of a slot that can review now: its CLI is installed and not held, the model it names
// (or the kind's pick at the tier) is allowed and not held, and it is not one that already ran in this step without a
// report (failed). The author's family does not exclude it: the setting names it. why says what passed an entry by.
func (d *Daemon) relaySlotPick(r store.Reader, runID string, slot []string, failed []reviewerPick, tier, top, off string) (pick reviewerPick, notes, why []string) {
	for _, e := range slot {
		k, model := splitSlot(e)
		if !d.installed(k) {
			why = append(why, k+" is not installed")
			continue
		}
		if slices.ContainsFunc(failed, func(f reviewerPick) bool {
			return f.Kind == k && (model == "" || f.Model == model || f.Family == modelFamily(k, model))
		}) {
			why = append(why, e+" already ran in this step without a report")
			continue
		}
		// An entry whose CLI is at its reserve is passed by like a held one, so the slot's next entry takes the step
		// (the fallback a security relay's Claude step has is agy's Hydrogen).
		if err := d.reserveCheck(r, runID, k, model, "", "a relay reviewer in "+top, true); err != nil {
			why = append(why, e+": "+firstLine(strings.TrimPrefix(err.Error(), "resource_exhausted: ")))
			continue
		}
		var p reviewerPick
		if model != "" {
			var w string
			if p, w = d.pinnedPick(r, k, model, top, off); w != "" {
				why = append(why, w)
				continue
			}
		} else {
			if ok, w := d.kindAvailable(r, k, tier, top, off); !ok {
				if w != "" {
					why = append(why, w)
				}
				continue
			}
			var ok bool
			if p, ok = d.resolvePick(r, k, tier, top, off, map[string]bool{}, reviewerAuthor{}); !ok {
				continue
			}
		}
		if len(why) > 0 {
			notes = append(notes, "relay slot: "+strings.Join(why, "; ")+": takes "+e)
		}
		if p.note != "" {
			notes = append(notes, "relay slot: "+p.note)
		}
		return p, notes, nil
	}
	return reviewerPick{}, nil, why
}

// relayHint is the line under a relay step's result: what the root does next.
func relayHint(a *v1.Ask, finished bool) string {
	next := fmt.Sprintf("`mesh ask --repo %s --review %d --relay`", a.Repo, a.PrNumber)
	switch {
	case finished && answered(a) == 0:
		return fmt.Sprintf("(relay step %d didn't count: no reviewer answered; run %s again)", a.RelayStep, next)
	case a.RelayStep >= relaySteps:
		return fmt.Sprintf("(relay step %d of %d, its last: check the author's fix commits yourself, `git diff %s..<new head>`; no further review unless the user asks)",
			a.RelayStep, relaySteps, short(a.Head))
	}
	return fmt.Sprintf("(relay step %d of %d: the author fixes what you agree with and pushes; then run %s for step %d. Nothing worth fixing: the relay is over)",
		a.RelayStep, relaySteps, next, a.RelayStep+1)
}
