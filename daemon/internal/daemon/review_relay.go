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
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/reviewclass"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// relayStepsMax is at most this many: a mode's `risky_steps` leaf (1..3) decides how many a relay
// runs (economy 1: the single strong pass after the standard round; balanced 2: mid, then strong;
// quality 3: mid, strong, then mid on the fixes).
const relayStepsMax = 3

// relayStepTier is the default tier of a relay step: economy's only step is the strong pass; with
// more steps, step 1 is mid, step 2 strong and step 3 (on the fixes) mid again.
func relayStepTier(step, steps int) string {
	switch {
	case steps <= 1, step == 2:
		return "strong"
	default:
		return "mid"
	}
}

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
	// req and body are the step as the caller asked it, for a step that is queued to run again (a peak window).
	req  *v1.AskRequest
	body string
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

// openRelayStep refuses while a step of the relay is still collecting its answer, and while one is queued for a hold
// unless it is `mine` (the retry of that very step finds its own queued ask; any other call waits for it).
func openRelayStep(steps []*v1.Ask, mine string) error {
	for _, a := range steps {
		switch a.Status {
		case v1.AskStatus_ASK_STATUS_OPEN:
			return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
				"relay step %d of this PR is still collecting its answer (%s): its message comes when the reviewer has answered", a.RelayStep, a.Id))
		case v1.AskStatus_ASK_STATUS_QUEUED:
			if a.Id != mine {
				return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
					"relay step %d of this PR is queued (ask %s): it waits for a reviewer that is held, starts when one frees, and its message comes then. Do not ask it again", a.RelayStep, a.Id))
			}
		}
	}
	return nil
}

// relayOpenStep reads the PR's relay steps and refuses while one is open (see openRelayStep; `mine` is the ask a retry
// replays, "" for a call that is not its retry).
func (d *Daemon) relayOpenStep(r store.Reader, runID, pr, mine string) error {
	steps, err := d.relayStepsOf(r, runID, pr)
	if err != nil {
		return err
	}
	return openRelayStep(steps, mine)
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
	top, err := d.reviewTop(ctx, actor, m.Repo, m.Review)
	if err != nil {
		return nil, err
	}
	if err := d.workerRepoGuard(ctx, d.store.Read(ctx), actor, top, m.Review); err != nil {
		return nil, err
	}
	pr, err := d.resolvePR(ctx, top, m.Review)
	if err != nil {
		return nil, err
	}
	r := d.store.Read(ctx)
	if err := d.workerGuard(ctx, r, actor, top, pr, true); err != nil {
		return nil, err
	}
	steps, err := d.relayStepsOf(r, actor.RunId, pr.URL)
	if err != nil {
		return nil, err
	}
	mine := ""
	if m.Meta.GetMutationId() != "" {
		mine = askIDFor(actor, m.Meta)
	}
	if err := openRelayStep(steps, mine); err != nil {
		return nil, err
	}
	// The retry of a step that was queued for a hold gets its queued ask back instead of counting the steps again.
	if q, err := queuedRoundOf(r, pr.URL, ""); err != nil {
		return nil, err
	} else if q != nil && q.Id == mine && !queuedRun(ctx) {
		return connect.NewResponse(&v1.AskResponse{Ask: q, Notes: []string{d.queuedNoteOf(q)}}), nil
	}
	var done []*v1.Ask // the steps that counted: finished with an answer
	for _, a := range steps {
		if answered(a) > 0 {
			done = append(done, a)
		}
	}
	n := len(done)
	// The class in force at this head (an agent's record over the diff's hints): a security-classed PR gets its
	// security review before relay step 1, below, and takes the security relay slot.
	class := d.classifyPR(ctx, r, top, pr)
	if err := d.proposalFirst(r, actor, pr, class); err != nil {
		return nil, err
	}
	if err := d.checkRelayRisk(r, actor, m.Risk, class); err != nil {
		return nil, err
	}
	if n == 0 && class.Failed {
		// Fail closed: without a class the security gate before step 1 cannot be decided, so the
		// relay does not start on a guessed standard.
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
			"PR #%d could not be classified (%s): the daemon reads the diff at each head before step 1, so fix the repo access (git/GitHub) and start the relay again", pr.Number, class.String()))
	}
	if n == 0 {
		// A security-classed PR gets its security review before relay step 1: the ordinary reviewers then read the
		// code its findings already fixed.
		self := d.selfWorker(r, actor)
		if self == nil {
			self = d.prAuthor(ctx, r, top, pr.URL, pr.HeadRef) // a root starting the relay: the author's force and class still gate it
		}
		// With no worker author, the class in force alone gates it in a repo the security review is on for.
		need := self != nil && d.securityRequired(r, self, top, nil, class, true) ||
			self == nil && !class.Failed && class.Has(reviewclass.Security) && d.securityEnabled(r, top)
		if need && d.hasUsableSecurityReviewer(ctx, r, actor.RunId, top) { // with no usable reviewer on the host the security review is skipped (the outcome says so), never held
			if all, err := r.PRAsks(pr.URL); err == nil {
				_, sec := securitySplit(all)
				if !slices.ContainsFunc(sec, func(a *v1.Ask) bool { return securityReported(r, a) }) {
					if slices.ContainsFunc(sec, func(a *v1.Ask) bool { return !gaveNoReview(r, a) }) {
						return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
							"PR #%d is security-classed (%s): its security review has not reported yet; fix what you agree with when it does, then start the relay",
							pr.Number, class.String()))
					}
					return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
						"PR #%d is security-classed (%s): run its security review first (`mesh ask --repo %s --review %s --security`), fix what you agree with, then start the relay",
						pr.Number, class.String(), top, m.Review))
				}
			}
		}
	}
	stepCount := d.modeRiskySteps(r, actor.RunId, top)
	for _, a := range steps { // a relay started under a wider mode keeps its count (as relayHint reads it)
		if int(a.RelayStep) > stepCount {
			stepCount = int(a.RelayStep)
		}
	}
	if n >= stepCount {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
			"the relay is complete (%d steps): check the author's fix commits yourself (`git diff %s..<new head>`); no further review unless the user asks",
			stepCount, short(done[n-1].Head)))
	}
	if n > 0 && done[n-1].Head == pr.Head {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
			"no commits since relay step %d reviewed %s: the author pushes the fixes for its findings first (when nothing is worth fixing, the relay is over)",
			n, short(pr.Head)))
	}
	job := &relayJob{step: n + 1, req: m, body: body}
	if n > 0 {
		job.of = done[0].Id
	}
	if cm.Tier == "" {
		cm.Tier = relayStepTier(job.step, stepCount) // only for a slot entry that names a kind and no model: a named model needs no tier
	}
	// What this step is told and what it reviews from (step 3 reads the fix commits): set before a hold queues it, so
	// the step starts the same way whenever it does.
	note := ""
	switch job.step {
	case 1:
	case 2:
		note = fmt.Sprintf("commits %s..%s fixed an earlier review; don't re-report what they fixed unless the fix is wrong", short(done[0].Head), short(pr.Head))
	default:
		note = fmt.Sprintf("commits %s..%s fixed an earlier review; don't re-report what they fixed unless the fix is wrong", short(done[0].Head), short(pr.Head))
		job.since = done[0].Head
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
	relayKey := d.relaySetting(ctx, r, actor, top, pr, class)
	slot, err := d.relaySlot(r, relayKey, job.step, actor.RunId, top)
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
	if job.step >= 3 && pick.Kind != "" {
		first := answeringPick(done[0])
		if first.Kind == pick.Kind && first.Family == pick.Family {
			job.reuse = done[0]
		}
	}
	if pick.Kind == "" {
		// Every entry passed by because its model is held: the step waits in the queue for the hold instead of ending
		// with no reviewer. A retry of the queue itself (queuedRun) reports the hold instead of queueing again.
		room, roomErr := d.secondsSetting(ctx, "review.wait_room")
		// Queueing is off (`review.wait_room` 0): the step fails now, as before, instead of waiting on an uncapped hold.
		if until := d.relayHoldEnd(why); !until.IsZero() && !queuedRun(ctx) && roomErr == nil && room > 0 {
			return d.queueRelayStep(ctx, actor, m, pr, top, cm, job, body, until, n)
		}
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
			"relay step %d: no entry of its slot (`%s`) can review now: %s. Wait, change the setting, or review it yourself",
			job.step, relayKey, strings.Join(append(why, "(installed, free and not failed in this step: none)"), "; ")))
	}
	if af := author.family(); af != "" && pick.Family == af {
		notes = append(notes, fmt.Sprintf("step %d runs on %s, the author's own model family: `%s` names it, so it is used as a fresh session with its own context", job.step, pick.Family, relayKey))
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

// queuedHoldUntilRE finds a hold's end in a slot entry's refusal ("… is held until 2006-01-02T15:04:05Z", "all agy
// strong models are held until …", "opencode is at its limit until …").
var queuedHoldUntilRE = regexp.MustCompile(`(?:held|limit) until (\S+)$`)

// relayHoldEnd is the soonest end of a hold among the reasons a relay's slot entries could not start, so the step waits
// for it instead of ending with no reviewer. Zero when none was refused for a hold.
func (d *Daemon) relayHoldEnd(why []string) time.Time {
	var out time.Time
	for _, w := range why {
		m := queuedHoldUntilRE.FindStringSubmatch(w)
		if m == nil {
			continue
		}
		t, err := time.Parse(time.RFC3339, m[1])
		if err != nil || !t.After(d.now()) || (!out.IsZero() && !t.Before(out)) {
			continue
		}
		out = t
	}
	return out
}

// queueRelayStep stores a relay step that cannot start because its slot's models are held as QUEUED, to be started when
// the hold ends (or the wait is over): the caller is told, and a retry of the call returns that queued step.
// `until` is the hold's end, capped by `review.wait_room` (plus a minute) so a long hold hands the step back instead of
// waiting for it.
func (d *Daemon) queueRelayStep(ctx context.Context, actor *v1.Actor, m *v1.AskRequest, pr *prInfo, top string, cm *v1.AskRequest,
	job *relayJob, body string, until time.Time, done int) (*connect.Response[v1.AskResponse], error) {
	now := d.now()
	if maxWait, err := d.secondsSetting(ctx, "review.wait_room"); err == nil && maxWait > 0 {
		if cap := now.Add(maxWait + time.Minute); cap.Before(until) {
			until = cap
		}
	}
	prFiles, prLines := prSizeAtStart(ctx, top, pr)
	ask := &v1.Ask{Id: askIDFor(actor, m.Meta), RunId: actor.RunId, CallerId: actor.Id, CallerName: actor.Name,
		Kind: v1.AskKind_ASK_KIND_REVIEW, Author: d.askAuthorSnap(ctx, actor, pr.URL), Status: v1.AskStatus_ASK_STATUS_OPEN, Pr: pr.URL, PrNumber: pr.Number, Repo: top,
		Head: pr.Head, Since: job.since, Size: cm.Size, Tier: cm.Tier, Body: body, Collected: true, Round: int32(done + 1),
		PrFiles: prFiles, PrLines: prLines,
		AnswersPath: d.answersPath(actor.RunId, pr.Number, now), CreatedAt: timestamppb.New(now), Deadline: timestamppb.New(until),
		RelayStep: int32(job.step), RelayOf: job.of}
	return d.queueRound(ctx, actor, m, ask, func(r store.Reader) error {
		return d.workerCeiling(r, actor, m.Meta, pr, top, cm.Size, true, false)
	})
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

// relaySetting is the setting that names a PR's relay reviewers: `review.relay.security` when the daemon
// classed the head's diff security (reviewclass) or a root/user forced a security review on its author
// (`--security` at spawn/approve, stored on the worker), and the PR's repo is not in
// `review.security.skip`, else `review.relay`. The author is the worker whose branch the PR is from or
// that records it (prAuthor), else the caller when it is a worker; with none, a security class in force in a
// repo the security review is on for still takes the security setting.
func (d *Daemon) relaySetting(ctx context.Context, r store.Reader, actor *v1.Actor, top string, pr *prInfo, class reviewclass.Result) string {
	a := d.prAuthor(ctx, r, top, pr.URL, pr.HeadRef)
	if a == nil {
		a = d.selfWorker(r, actor)
	}
	if a != nil && (a.Security || !class.Failed && class.Has(reviewclass.Security)) && d.securityEnabled(r, top) ||
		a == nil && !class.Failed && class.Has(reviewclass.Security) && d.securityEnabled(r, top) {
		return "review.relay.security"
	}
	return "review.relay"
}

// relaySlot is the entries of step n's slot of the relay setting `key` (the last slot serves a step beyond the list).
// repo is the PR's repo top, for a computed slot's `repos.no_free_models` rule.
func (d *Daemon) relaySlot(r store.Reader, key string, step int, runID, repo string) ([]string, error) {
	v, err := d.Setting(r, key)
	if err != nil {
		return nil, err
	}
	slots, _ := v.([]any)
	if len(slots) == 0 {
		// The one shared computed ordering: the security slot's computed chain is the same catalog
		// (review, strong, strength) ranking the security pass walks (computedSecurityChain).
		out := d.computedSecurityChain(r, runID, repo)
		if len(out) == 0 {
			return nil, invalid("%s has no slot and no catalog reviewer can run now", key)
		}
		return out, nil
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
	slot = append([]string(nil), slot...) // reordered below: the caller's slot stays as set
	for ci := 0; ci < len(slot); ci++ {
		e := slot[ci]
		p, _, w := d.relaySlotPick(r, runID, []string{e}, failed, tier, top, off)
		if p.Kind == "" {
			if len(w) == 0 {
				w = []string{e + " has no model to start on"}
			}
			why = append(why, w...)
			if k, m := splitSlot(e); m != "" && !profileEntry(k, m) {
				d.nextOnSameCLI(r, slot, ci, k, m, levelOfTier(tier)) // a held model's CLI tries its next model first
			}
			continue
		}
		if len(picks) == 0 && len(why) > 0 {
			notes = append(notes, "relay slot: "+strings.Join(why, "; ")+": takes "+e)
		}
		picks = append(picks, p)
	}
	// An entry in a peak window goes behind the others: the step waits only when nothing else can take it.
	picks = offPeakFirst(d, r, picks, func(p reviewerPick) (string, string) { return p.Kind, p.Model })
	return picks, notes, why
}

// relaySlotPick is the first entry of a slot that can review now: its CLI is installed and not held, the model it names
// (or the kind's pick at the tier) is allowed and not held, and it is not one that already ran in this step without a
// report (failed). The author's family does not exclude it: the setting names it. why says what passed an entry by.
func (d *Daemon) relaySlotPick(r store.Reader, runID string, slot []string, failed []reviewerPick, tier, top, off string) (pick reviewerPick, notes, why []string) {
	for _, e := range slot {
		k, model := splitSlot(e)
		if !profileEntry(k, model) {
			if reason := d.cliSkipReason(k); reason != "" {
				why = append(why, k+" is "+reason)
				continue
			}
		}
		var p reviewerPick
		if profileEntry(k, model) {
			var w string
			if p, w = d.profilePick(r, k, orDefault(model, k), top, off, runID); w != "" {
				why = append(why, w)
				continue
			}
			k, model = p.Kind, p.Model
		} else if model != "" {
			var w string
			if p, w = d.pinnedPick(r, k, model, top, off, runID, false); w != "" {
				why = append(why, w)
				continue
			}
		} else {
			if ok, w := d.kindAvailableJob(r, k, tier, top, off, "review_risky", runID); !ok {
				if w != "" {
					why = append(why, w)
				}
				continue
			}
			var ok bool
			if p, ok = d.resolvePickBand(r, k, tier, top, off, "review_risky", map[string]bool{}, reviewerAuthor{}, d.urgentLean(r, runID, top)); !ok {
				continue
			}
		}
		if slices.ContainsFunc(failed, func(f reviewerPick) bool {
			return f.Kind == k && (model == "" || f.Model == model || f.Family == p.Family)
		}) {
			why = append(why, e+" already ran in this step without a report")
			continue
		}
		// An entry whose CLI is at its reserve is passed by like a held one, so the slot's next entry takes the step.
		// (usableAccount: on any account, not only the default one, and held or not offered there too.)
		if m := orDefault(p.Model, model); m != "" {
			if _, w := d.usableAccount(r, runID, k, m, "", true, ""); w != "" {
				why = append(why, e+": "+w)
				continue
			}
		} else if err := d.reserveCheck(r, runID, k, "", model, "", "a relay reviewer in "+top, true); err != nil {
			why = append(why, e+": "+firstLine(strings.TrimPrefix(err.Error(), "resource_exhausted: ")))
			continue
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

// relayHint is the line under a relay step's result: what the root does next. The step count is the
// mode's `risky_steps` for the run and repo.
func (d *Daemon) relayHint(r store.Reader, a *v1.Ask, finished bool) string {
	steps := d.modeRiskySteps(r, a.RunId, a.Repo)
	if int(a.RelayStep) > steps {
		steps = int(a.RelayStep) // a relay started under a wider mode: its own count stands
	}
	next := fmt.Sprintf("`mesh ask --repo %s --review %d --relay`", a.Repo, a.PrNumber)
	switch {
	case finished && answered(a) == 0:
		return fmt.Sprintf("(relay step %d didn't count: no reviewer answered; run %s again)", a.RelayStep, next)
	case int(a.RelayStep) >= steps:
		return fmt.Sprintf("(relay step %d of %d, its last: check the author's fix commits yourself, `git diff %s..<new head>`; no further review unless the user asks)",
			a.RelayStep, steps, short(a.Head))
	}
	return fmt.Sprintf("(relay step %d of %d: the author fixes what you agree with and pushes; then run %s for step %d. Nothing worth fixing: the relay is over)",
		a.RelayStep, steps, next, a.RelayStep+1)
}
