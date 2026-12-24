package daemon

// Pace: cost-first paces' rules for local and free models and their waits (the ranking half is routing.Rank; the
// resolver is mode.go). Patient never lowers a job's level, and takes the models that fit the job in this order: a
// local model, then a free one, never a paid one while a fitting free entry is only held (a wait that ends at its
// reset, or at `pace.patient.max_wait`). It waits for a fitting local engine's slot (uncapped) or a free reset within
// the cap. Frugal ranks the same way but never waits: a busy local engine or a free pool at its limit is skipped and
// the pick goes on to the rest (usually a paid model) without holding the work back. Normal picks take the
// fitting models in their chain's order, except that a free OpenCode model is passed over while a run on a cost-first
// pace is active on the same OpenCode account (`freeYielded`); urgent is unchanged. Patient and frugal use free pools
// up to their own limits, so whichever run gets there first uses the quota.

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// patientJob is what a cost-first pick is for: the kind of work and the level its models must fit.
type patientJob struct {
	kind  routing.Kind
	level routing.Level
}

// patientJobOf is the job a running agent's next move is for: its own kind of work at the level of the tier or
// profile of its current phase (a named model has none: mid).
func (d *Daemon) patientJobOf(r store.Reader, a *v1.Agent) *patientJob {
	return &patientJob{kind: agentCatKind(a), level: d.patientLevel(r, a.Kind, phaseRoute(a))}
}

// orKind is k, or fallback when k is empty (a pick that left its catalog kind to be worked out from its job).
func orKind(k, fallback routing.Kind) routing.Kind {
	if k != "" {
		return k
	}
	return fallback
}

// patientLevel is the level a route key (a tier, or an `@profile`) asks of its models: the tier's level, a profile's
// base tier's, and for a profile that names its own models none (they were chosen for it). No key is mid.
func (d *Daemon) patientLevel(r store.Reader, kind, key string) routing.Level {
	switch {
	case key == "":
		return routing.Mid
	case strings.HasPrefix(key, "@"):
		rt, err := d.resolveRoute(r, kind, key)
		if err != nil {
			return routing.Mid
		}
		if len(rt.Chain) > 0 {
			return routing.Unsuitable
		}
		return levelOfTier(rt.Tier)
	}
	return levelOfTier(key)
}

// fits reports whether the catalog rates a route of a CLI at the job's level for its kind (with the route's
// `fit_delta`). A model the catalog has no route for was pinned by the user for the tier: it fits, as does anything
// when no job is known; a model with no cell for the kind counts as light, as the ranking does.
func fits(cat map[string]settings.CatalogModel, kind, model string, pj *patientJob) bool {
	if pj == nil {
		return true
	}
	level, _, found := ratingIn(cat, kind, model, pj.kind)
	return !found || level >= pj.level
}

// patientActiveWindow is how recently an agent must have done something for its run to count as active.
const patientActiveWindow = 30 * time.Minute

// medianCap is the estimated daily cap of a free model: the median of its counted hits' tokens, 0 with fewer than 3
// (`mesh usage` shows the same number as EstDailyTokens).
func medianCap(tokens []int64) int64 {
	if len(tokens) < 3 {
		return 0
	}
	sorted := append([]int64(nil), tokens...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	return sorted[len(sorted)/2]
}

// freeYielded reports whether a normal pick passes over a free, non-local OpenCode model because a run on a cost-first
// pace (patient or frugal) is active on every account the model could be tried on. An account is claimed by an agent
// of another open run (not a paired host's mirror) on that OpenCode account whose run is on a cost-first pace and
// that is active: working, waiting on input, or seen in the last `patientActiveWindow`. With no run known every
// active run is another. A model with no account unclaimed is not yielded; with no such run normal still uses free
// models.
func (d *Daemon) freeYielded(r store.Reader, kind, model string, accounts []string, runID string, now time.Time) bool {
	if kind != opencode.Kind || model == "" || len(accounts) == 0 || d.isLocal(kind, model) || !d.planFree(kind, model) || goModel(kind, model) {
		return false
	}
	runs, err := r.ListRuns(false)
	if err != nil {
		return true // cannot tell: leave the pool to them
	}
	open := make(map[string]bool, len(runs))
	for _, run := range runs {
		open[run.Id] = true
	}
	agents, err := r.ListAgents("")
	if err != nil {
		return true
	}
	claimed := make(map[string]bool, len(accounts))
	for _, a := range agents {
		if a.RunId == runID || !open[a.RunId] || a.RemoteId != "" || stopped(a) || a.Kind != opencode.Kind {
			continue
		}
		active := a.State == v1.AgentState_AGENT_STATE_WORKING || a.State == v1.AgentState_AGENT_STATE_NEEDS_INPUT ||
			(a.LastActivity != nil && now.Sub(a.LastActivity.AsTime()) < patientActiveWindow)
		if !active {
			continue
		}
		if p, _ := d.paceFor(r, a.RunId, a.Repo); routing.CostFirst(p) {
			claimed[a.Account] = true
		}
	}
	for _, account := range accounts {
		if !claimed[account] {
			return false
		}
	}
	return true
}

// normalYieldChain drops from a normal pick's chain the free entries `freeYielded` passes over for the run and pin
// given; a chain left empty is returned empty so the caller decides (no free model is picked while a cost-first run
// holds the account).
func (d *Daemon) normalYieldChain(r store.Reader, kind string, chain []string, pin, runID string, now time.Time) []string {
	kept := make([]string, 0, len(chain))
	for _, m := range chain {
		if d.freeYielded(r, kind, m, d.accountTryOrder(r, kind, m, pin), runID, now) ||
			(d.isLocal(kind, m) && (d.localHeldForPatient(r, m, runID) || d.localKeptOff(r, runID, "") != "")) {
			continue
		}
		kept = append(kept, m)
	}
	return kept
}

// paceWait is what patientChain found when it had to hold a pick back: the local model whose slot is waited for with
// the reason its engine gave.
type paceWait struct {
	local string
	why   string
	// yielded are the local models a frugal pick left to a patient run waiting for their slot (localHeldForPatient).
	yielded []string
}

// waiting is whether the pick is held back at all: a local slot is waited for.
func (w paceWait) waiting() bool { return w.local != "" }

// patientChain applies a cost-first pace to a computed chain: the entries that fit the job come local first, then
// free, then the rest in their order. With wait (patient pace) a fitting local model that is busy (its engine at
// `max_agents`), loading or not answering yet is waited for, never given up for paid: its slot has no known end, so
// that wait is not capped. While such a wait is live, every fitting free entry stays in the kept chain whatever its
// reset time, so the job takes whichever comes back first. With no local wait, the free entries are kept only while
// one is back within `pace.patient.max_wait`. A wait for a local slot alone returns an empty chain with the wait
// (nothing launchable is left to walk), and the spawn is refused with the engine's reason. Past the cap, or with no
// fitting local or free entry at all, the chain is returned whole: nothing is ever locked out, and a job's level is
// never lowered. Without wait (frugal pace) nothing is ever waited for: a busy or loading local model is dropped, a
// free entry at its limit stays in its place (the walk skips a held entry), and the fitting usable local and free
// entries come first with the rest after them, whole chain when that would be empty.
func (d *Daemon) patientChain(r store.Reader, kind string, chain []string, pin string, pj *patientJob, wait bool, runID string) ([]string, paceWait) {
	now := d.now()
	maxWait := d.secondsLeaf(r, "pace.patient.max_wait")
	var fitLocal, fitFree, freeOK, others, waitLocal, yielded []string
	var cat map[string]settings.CatalogModel
	if pj != nil {
		cat = d.catalog(r) // fetched once: it is copied whole each time
	}
	var w paceWait
	usable, freeWithin := false, false
	for _, m := range chain {
		if m == "" || (kind == opencode.Kind && m == opencode.FreeFamily) || !(d.isLocal(kind, m) || d.planFree(kind, m)) {
			others = append(others, m)
			continue
		}
		fit := fits(cat, kind, m, pj)
		if d.isLocal(kind, m) {
			if d.localSkipped(r, runID, "") != "" {
				continue // kept off by choice: no wait for an engine it will never use
			}
			if kept := d.localKeptOff(r, runID, ""); kept != "" {
				// a run before this one in `local.order` is using the engines: patient waits for them, the rest go on
				// Never part of a launchable chain, even when a slot is physically free: the holder keeps the engine.
				if wait && fit && d.localWaitable(m) && w.local == "" {
					w.local, w.why = m, kept // patient waits for the engines: the refusal names the holder
				}
				yielded = append(yielded, m)
				continue
			}
			if !wait && d.localHeldForPatient(r, m, runID) {
				yielded = append(yielded, m) // a patient run waits for this slot: it goes first
				continue
			}
			why := d.localUnavailableAs(r, m, "", wait)
			switch {
			case why != "":
				// a busy, loading or not-yet-answering engine: patient waits for its slot, while an off one or
				// none is never waited for, and frugal drops a busy one (it goes on to the rest)
				if wait && fit && d.localWaitable(m) {
					waitLocal = append(waitLocal, m)
					if w.local == "" {
						w.local, w.why = m, why
					}
				} else if !wait && fit && d.localWaitable(m) {
					d.orderWait(r, runID, m) // a ranked run's pick waits for the engine: a claim for the order
				}
			case fit:
				usable = true
				fitLocal = append(fitLocal, m)
			default:
				others = append(others, m) // below the job's level: only after every fitting entry
			}
			continue
		}
		if !fit {
			others = append(others, m)
			continue
		}
		var held time.Time // the earliest the model's own holds end on any account (zero: free on one)
		for _, account := range d.accountTryOrder(r, kind, m, pin) {
			until, _, err := d.modelHoldFor(r, kind, account, m, now)
			if err != nil {
				continue
			}
			if until.IsZero() {
				held = time.Time{}
				break
			}
			if held.IsZero() || until.Before(held) {
				held = until
			}
		}
		fitFree = append(fitFree, m) // a limit's hold may be waited for
		if held.IsZero() {
			usable = true
		} else if wait && maxWait > 0 && held.Sub(now) <= maxWait {
			freeOK = append(freeOK, m)
			freeWithin = true
		}
	}
	if !wait {
		if len(fitLocal) > 0 || len(fitFree) > 0 || len(others) > 0 {
			return append(append(fitLocal, fitFree...), others...), paceWait{yielded: yielded}
		}
		if len(yielded) > 0 {
			return nil, paceWait{yielded: yielded} // only a slot a patient run waits for was left: never resurrected
		}
		return d.orderYieldChain(r, kind, chain, runID), paceWait{} // everything fitting was busy: the whole chain, never empty
	}
	if usable {
		return append(append(fitLocal, fitFree...), others...), paceWait{}
	}
	if len(waitLocal) > 0 || w.local != "" {
		// A local slot is waited for uncapped; beside it a free model is taken only if it comes back within the cap
		// (`pace.patient.max_wait`), so a free reset days away never parks the job.
		if len(freeOK) == 0 {
			return nil, w // only a local slot: nothing launchable is left, and no paid entry comes back
		}
		return append(append([]string(nil), waitLocal...), freeOK...), w
	}
	if freeWithin {
		return fitFree, w // wait for a fitting free entry rather than go paid
	}
	return d.orderYieldChain(r, kind, chain, runID), paceWait{} // past max_wait (or 0), or nothing fits: never locked out, the paid entries and the spent free ones come back
}

// localWaitable is whether a local model's slot is worth waiting for: an engine that serves it can come back (it
// answers, is starting, or can be started now or soon, `comesBack`), so a busy, loading or restarting engine is waited
// for, while an off one, a down one with no start command or that keeps failing to start, or no engine at all is not.
func (d *Daemon) localWaitable(model string) bool {
	now := d.now()
	for _, v := range d.localEnginesOf(model) {
		if v.comesBack(now) {
			return true
		}
		// A GPU hold ends on its own (its TTL, or its turns ending), so its engine is waited for until then. The hold
		// keeps the engine off: this only lets a patient pick wait, never wakes it.
		if v.held != "" && v.heldUntil.After(now) {
			return true
		}
	}
	return false
}

// rankWait is the entry of a ranking a patient pick waits for: a fitting local route whose engine comes back by itself
// (Candidate.Waiting), or a free one held on every account until a reset within `pace.patient.max_wait`, ranked
// above the first paid route that could start now.
type rankWait struct {
	cand  routing.Candidate
	until time.Time // when its hold ends; zero for a local slot (it comes back when the engine does)
	why   string
}

func (w rankWait) ok() bool { return w.cand.CLI != "" }

// label names the entry and why it can't start now, for a note or a refusal.
func (w rankWait) label() string {
	name := routePickName(w.cand.CLI, w.cand.Model)
	if w.cand.Local {
		name = w.cand.ID + " on " + w.cand.CLI
	}
	return name + ": " + w.why
}

// patientRankWait is what a ranked walk (the CLI a spawn or an ask runs on, an approval's executor, a one-shot call)
// waits for under patient pace instead of taking a paid route: the first waitable free or local entry, when it ranks
// above the first entry that could start now and that entry is paid (of several held free ones, the one back first;
// a local slot ranked above them stays the wait). A free or local entry that can start now ranks
// first and is taken as before (nothing to wait for); with no waitable entry above it a paid route is the pick, as a
// job no free or local model fits goes paid. A free hold past `pace.patient.max_wait` is not waited for. With every
// entry unable to start, the waitable one is still the wait. Other paces never wait here. skip drops the entries the
// walk itself passes over (a CLI turned off for the job, …).
func (d *Daemon) patientRankWait(r store.Reader, pace string, ranked []routing.Candidate, skip func(routing.Candidate) bool) rankWait {
	if pace != routing.PacePatient {
		return rankWait{}
	}
	now := d.now()
	maxWait := d.secondsLeaf(r, "pace.patient.max_wait")
	var first rankWait
	for _, c := range ranked {
		if skip != nil && skip(c) {
			continue
		}
		if c.Waiting != "" {
			if !first.ok() {
				first = rankWait{cand: c, why: c.Waiting}
			}
			continue
		}
		if until := d.modelHeldOnAll(r, c.CLI, c.ID, now); !until.IsZero() {
			// Of the held free entries, the one back first (whichever comes back first); a local slot ranked above
			// them, whose end is not known, stays the wait.
			if (c.Free || c.Local) && maxWait > 0 && until.Sub(now) <= maxWait && (!first.ok() || !first.until.IsZero() && until.Before(first.until)) {
				first = rankWait{cand: c, until: until, why: "held until " + holdWhen(until, now)}
			}
			continue
		}
		if c.Free || c.Local {
			return rankWait{} // a free or local entry starts now: nothing to wait for
		}
		return first // the first that could start is paid: wait for a free or local entry above it, if any
	}
	return first
}

// costFreeRoute is whether a route costs nothing, as the ranking's Candidate.Free and Local say: a local model, one
// free on its plan (planFree), or one free on a fee-less plan whose pool is still metered (planPoolFree).
func (d *Daemon) costFreeRoute(r store.Reader, kind, model string) bool {
	if d.planFree(kind, model) {
		return true
	}
	for key, m := range d.catalog(r) {
		if rt, ok := m.Routes[kind]; ok && rt.ID == model {
			_, free := d.planPoolFree(r, kind, key, model)
			return free
		}
	}
	return false
}

// waitOverCtxKey marks the start of a queued ask that has waited as long as its pace lets it (waitedOut).
type waitOverCtxKey struct{}

func withWaitOver(ctx context.Context) context.Context {
	return context.WithValue(ctx, waitOverCtxKey{}, true)
}

// waitedOut is whether a queued ask has waited `pace.patient.max_wait` since it was asked: its next start waits for no
// free or local model any more. False with the setting at 0 (no end is set).
func (d *Daemon) waitedOut(r store.Reader, a *v1.Ask) bool {
	limit := d.secondsLeaf(r, "pace.patient.max_wait")
	return limit > 0 && d.now().Sub(a.CreatedAt.AsTime()) >= limit
}

// waitedNote says, for the message that a queued ask started, that its wait was over.
func (d *Daemon) waitedNote(a *v1.Ask) string {
	return fmt.Sprintf("It waited %s, the longest it may (`pace.patient.max_wait`), so it took what can run now, paid included.",
		d.now().Sub(a.CreatedAt.AsTime()).Round(time.Minute))
}

// leanNow is ln for this start: a patient ask whose wait is over (withWaitOver) picks as a frugal one does, cost-first
// with nothing waited for.
func (d *Daemon) leanNow(ctx context.Context, r store.Reader, ln lean) lean {
	if ctx.Value(waitOverCtxKey{}) != nil && d.resolvePace(r, ln.pace) == routing.PacePatient {
		ln.pace = routing.PaceFrugal
	}
	return ln
}

// patientRoundPoll is how soon a round that waits looks again, whatever it waits for: another model that fits may be
// free before the one it waits for.
const patientRoundPoll = 2 * time.Minute

// patientPickWait is the wait of a patient round's reviewer that reviewerModel left on a model that can't start yet
// (zero when it can, or the round is not patient): a local model whose engine comes back by itself, or a free one held on
// every account within `pace.patient.max_wait`. Either is looked at again after patientRoundPoll at the latest.
func (d *Daemon) patientPickWait(r store.Reader, ln lean, kind, model string) peakChoice {
	if ln.pace != routing.PacePatient || model == "" {
		return peakChoice{}
	}
	now := d.now()
	if d.isLocal(kind, model) {
		why := d.localUnavailableAs(r, model, "", true)
		if why == "" || !d.localWaitable(model) {
			return peakChoice{}
		}
		// A GPU hold can end early (its job exits), so the round looks again soon rather than at the hold's TTL.
		return peakChoice{kind: kind, model: model, releaseAt: now.Add(patientRoundPoll), patient: "waits for its engine (" + why + ")"}
	}
	if !d.costFreeRoute(r, kind, model) {
		return peakChoice{}
	}
	until := d.modelHeldOnAll(r, kind, model, now)
	if maxWait := d.secondsLeaf(r, "pace.patient.max_wait"); until.IsZero() || maxWait <= 0 || until.Sub(now) > maxWait {
		return peakChoice{}
	}
	return peakChoice{kind: kind, model: model, releaseAt: soonerOf(until, now.Add(patientRoundPoll)), patient: "is held until " + holdWhen(until, now)}
}

// patientRankRefusal is a patient pick's refusal for a wait patientRankWait found: a local slot is kept for the run and
// its root told when it is free (patientRemind, as for patientChain's wait); a held free model names its reset.
func patientRankRefusal(w rankWait) error {
	if w.cand.Local {
		return patientRefusal(paceWait{local: w.cand.ID, why: w.label()})
	}
	return connect.NewError(connect.CodeResourceExhausted, &patientWaitErr{
		why: "patient pace: " + w.label(),
		text: fmt.Sprintf("patient pace: %s, ranked above the first paid model that could run this; waiting rather than going paid. "+
			"Try again then, name a model, or set the run's pace to normal (`mesh mode --pace normal`)", w.label()),
	})
}

// soonerOf is the earlier of two times.
func soonerOf(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// patientWaitErr is the spawn refusal for a patient pick that finds only a wait: a local slot. The spawn handler
// reads rem from it to remember the reminder.
type patientWaitErr struct {
	rem  patientReminder
	why  string // what the slot waits for, with no advice: a queued ask's note
	text string
}

func (e *patientWaitErr) Error() string { return e.text }

// patientReminder is a patient wait for a local slot: a refused spawn or approval (keyed by its run) or a running
// agent that finds no slot for its next move (keyed `agent:<id>`). It is also the reservation of the slot: for
// `patientActiveWindow` after the wait last showed, a pick of another pace leaves that slot alone
// (localHeldForPatient), so the patient run, told or not, gets it before a frugal or normal one.
type patientReminder struct {
	local    string
	run      string
	repo     string
	at       time.Time
	notified bool // the root was told the slot is free
}

func patientRefusal(w paceWait) error {
	return connect.NewError(connect.CodeResourceExhausted, &patientWaitErr{
		rem: patientReminder{local: w.local},
		why: "patient pace: " + w.why,
		text: fmt.Sprintf("patient pace: %s; waiting rather than going paid, and the slot is kept for this run for %d minutes, ahead of frugal and normal picks. "+
			"Try again when it is back (spawn or approve again), name a model, or set the run's pace to normal (`mesh mode --pace normal`)", w.why, int(patientActiveWindow/time.Minute)),
	})
}

// patientRemind remembers a patient wait for a local slot of a run's refused spawn, so the root is told once it is
// free and the slot is kept for it.
func (d *Daemon) patientRemind(runID string, rem patientReminder) {
	if runID != "" && rem.local != "" {
		rem.run, rem.at = runID, d.now()
		d.patientWait.Store(runID, rem)
	}
}

// agentWaitKey is the patientWait key of a running agent's wait.
func agentWaitKey(a *v1.Agent) string { return "agent:" + a.Id }

// patientLive reports whether a wait still keeps its slot: seen within the window, its engine can come back, and its
// run (or agent) still on the patient pace.
func (d *Daemon) patientLive(r store.Reader, key string, rem patientReminder, now time.Time) bool {
	if now.Sub(rem.at) >= patientActiveWindow || !d.localWaitable(rem.local) {
		return false
	}
	if id, ok := strings.CutPrefix(key, "agent:"); ok {
		a, err := r.GetAgent(id)
		if err != nil || stopped(a) || d.isLocal(a.Kind, a.Model) {
			return false // gone, or it took a local model
		}
	}
	if strings.HasPrefix(key, "order:") {
		return true // a ranked run's wait of any pace (orderWait)
	}
	p, _ := d.paceFor(r, rem.run, rem.repo)
	return p == routing.PacePatient
}

// agentPatient is whether an agent's run is on the patient pace.
func (d *Daemon) agentPatient(r store.Reader, a *v1.Agent) bool {
	p, _ := d.paceFor(r, a.RunId, a.Repo)
	return p == routing.PacePatient
}

// localWaiters counts the live patient waits for a slot of an engine, those of `exceptRun` left out.
func (d *Daemon) localWaiters(r store.Reader, v localView, exceptRun string) int {
	now := d.now()
	n := 0
	snap := d.orderSnapshot(r)
	d.patientWait.Range(func(key, val any) bool {
		rem := val.(patientReminder)
		if _, ok := v.models[localServedID(rem.local)]; ok && rem.run != exceptRun && !snap.below(rem.run, exceptRun) && d.patientLive(r, key.(string), rem, now) {
			n++
		}
		return true
	})
	return n
}

// localHeldForPatient reports whether a local model's slots are all spoken for once the patient runs waiting for
// them (other than runID's) are counted: busy agents plus those waiters fill every engine that serves it. A pick of
// another pace than patient passes it over, so the patient run gets the slot first; with no patient waiter it is
// false and nobody is held back. A named model is the user's word and never asks this.
func (d *Daemon) localHeldForPatient(r store.Reader, model, runID string) bool {
	now := d.now()
	engines := 0
	for _, v := range d.localEnginesOf(model) {
		if v.off || !v.canWake(now) {
			continue
		}
		engines++
		w := d.localWaiters(r, v, runID)
		if w == 0 || d.localBusy(r, v, "")+w < engineSlots(v) {
			return false
		}
	}
	return engines > 0
}

// patientReminderPass tells a run's root, once, that the local slot it was refused for is free, and drops the waits
// that no longer keep a slot. The slot stays kept for the run until it takes it or the window ends. In memory only: a
// daemon restart forgets it.
func (d *Daemon) patientReminderPass(ctx context.Context) {
	r := d.store.Read(ctx)
	now := d.now()
	d.patientWait.Range(func(key, v any) bool {
		rem := v.(patientReminder)
		if !d.patientLive(r, key.(string), rem, now) {
			d.patientWait.Delete(key) // expired, its engine is off or gone, the agent moved, or the pace changed
			return true
		}
		if rem.notified || strings.HasPrefix(key.(string), "agent:") || d.localUnavailableAs(r, rem.local, "", true) != "" || d.localKeptOff(r, rem.run, "") != "" {
			return true
		}
		rem.notified, rem.at = true, now // the window runs from the notice, so a root told late still has it
		d.patientWait.Store(key, rem)
		if root, err := d.runRoot(r, rem.run); err == nil && root != nil {
			d.tellRootQuiet(inRun(root, rem.run), "patient pace: the local slot is free and kept for this run; try again.")
		}
		return true
	})
}

// patientAgentChain is patientChain for a running agent's next move, and the normal pace's free yield: an agent of a
// cost-first run never goes paid inside a patient wait, and a normal agent passes over a free OpenCode model a
// cost-first run holds on the same account. patient is true when the pace changed the chain (a local slot or a free
// entry moved ahead, or one was dropped): the walk then starts from the top, so a freed local slot ahead of the
// agent's own model is taken. An unchanged chain keeps the walk from the agent's own model. A patient agent that
// finds only a local slot to wait for keeps that slot reserved (patientWait). Other paces get the chain back.
func (d *Daemon) patientAgentChain(r store.Reader, a *v1.Agent, chain []string, pin string) (kept []string, patient bool) {
	p, _ := d.paceFor(r, a.RunId, a.Repo)
	if routing.CostFirst(p) {
		var w paceWait
		kept, w = d.patientChain(r, a.Kind, chain, pin, d.patientJobOf(r, a), p == routing.PacePatient, a.RunId)
		if w.waiting() {
			d.patientWait.Store(agentWaitKey(a), patientReminder{local: w.local, run: a.RunId, repo: a.Repo, at: d.now(), notified: true})
		}
		return kept, !sameChain(kept, chain)
	}
	if p == routing.PaceNormal {
		kept = d.normalYieldChain(r, a.Kind, chain, pin, a.RunId, d.now())
		return kept, !sameChain(kept, chain)
	}
	kept = d.orderYieldChain(r, a.Kind, chain, a.RunId) // urgent: only the order holds a run back
	return kept, !sameChain(kept, chain)
}

// sameChain is whether two chains hold the same models in the same order.
func sameChain(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// slotPass takes the local slot a patient run got from an idle agent of another pace: an engine with a patient
// agent on it that holds more agents than slots has its idle non-patient ones moved, under `limits.auto` `switch`,
// frugal after the rest, one at a time and no more than the excess, to the next entry of their chain (the local entry
// is taken, so it is passed over). Nothing moves for an engine nobody patient uses, nor mid-turn.
func (d *Daemon) slotPass(ctx context.Context, auto string) {
	if auto != "switch" {
		return
	}
	r := d.store.Read(ctx)
	agents, err := r.ListAgents("")
	if err != nil {
		return
	}
	for _, v := range d.localViews() {
		if v.off {
			continue
		}
		excess := d.localBusy(r, v, "") - engineSlots(v)
		if excess <= 0 {
			continue
		}
		var idle []*v1.Agent
		patientHere := false
		for _, a := range agents {
			if !d.isLocal(a.Kind, a.Model) || stopped(a) || a.State == v1.AgentState_AGENT_STATE_LIMITED {
				continue
			}
			if d.courierCollecting(r, a) {
				continue // collected by script: it holds no slot to take (webapp_collect.go)
			}
			if _, ok := v.models[localServedID(a.Model)]; !ok {
				continue
			}
			switch {
			case a.PendingReopen != nil && !d.agentPatient(r, a):
				excess-- // already asked to move off: it still counts as busy until its reopen runs
			case d.agentPatient(r, a):
				patientHere = true
			case a.State == v1.AgentState_AGENT_STATE_IDLE && a.PendingReopen == nil && a.SessionId != "" && a.Role != v1.AgentRole_AGENT_ROLE_ROOT:
				if until, ok := d.peakSkip.Load(a.Id); !ok || !d.nowTime().Before(until.(time.Time)) {
					idle = append(idle, a)
				}
			}
		}
		if !patientHere {
			continue
		}
		frugal := func(a *v1.Agent) bool { p, _ := d.paceFor(r, a.RunId, a.Repo); return p == routing.PaceFrugal }
		sort.SliceStable(idle, func(i, j int) bool { return !frugal(idle[i]) && frugal(idle[j]) })
		for _, a := range idle {
			if excess <= 0 || ctx.Err() != nil {
				break
			}
			if d.backgroundWork(ctx, a) {
				d.peakSkip.Store(a.Id, d.nowTime().Add(time.Minute))
				continue
			}
			reason := a.Model + "'s slot is wanted by a patient run, which takes the local model before other paces"
			moved, stuck, err := d.moveIdle(ctx, a.Id, reason, "local slot", func(r store.Reader, a *v1.Agent, model string) bool {
				return d.isLocal(a.Kind, model) && d.localBusy(r, v, "") > engineSlots(v)
			})
			if stuck || err != nil {
				d.peakSkip.Store(a.Id, d.nowTime().Add(time.Minute))
			}
			if err != nil && ctx.Err() == nil {
				d.log.Warn("slot move", "agent", a.Name, "err", err)
			}
			if moved {
				excess-- // its reopen is only requested: the agent still counts as busy until it runs
			}
		}
	}
}
