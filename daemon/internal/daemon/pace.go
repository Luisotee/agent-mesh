package daemon

// Pace: the cost-first paces' rules for local and free models and their waits (the ranking half is routing.Rank; the
// resolver is mode.go). Patient never lowers a job's level, and takes the models that fit the job in this order: a
// local model, then a free one, never a paid one while a fitting free entry is only held (a wait that ends at its
// reset, or at `pace.patient.max_wait`). It waits for a fitting local engine's slot (uncapped) or a free reset within
// the cap. Normal (the default) ranks the same way but never waits: a busy local engine or a free pool at its limit is
// skipped and the pick goes on to the rest (usually a paid model) without holding the work back. Patient and normal
// use free pools up to their own limits, so whichever run gets there first uses the quota; urgent is unchanged.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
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

// paceWait is what patientChain found when it had to hold a pick back: the local model whose slot is waited for with
// the reason its engine gave.
type paceWait struct {
	local string
	why   string
	// yielded are the local models a normal pick left to a patient run waiting for their slot (localHeldForPatient).
	yielded []string
}

// waiting is whether the pick is held back at all: a local slot is waited for.
func (w paceWait) waiting() bool { return w.local != "" }

// atReserveCached is whether a model's pool is at its reserve on one account, from the readings already taken (no
// meter is read here): the same test a pick's reserve check makes (the caller accounts for a run's
// `mesh reserve off` itself). A model free on its plan is outside its plan's shared allowance, so its reserve never
// stops it. The effort is "" (the model's own): only whether some account could take it now matters here, not the
// effort it would run at.
func (d *Daemon) atReserveCached(r store.Reader, kind, account, model string) bool {
	if d.planFree(kind, model) {
		return false
	}
	if goModel(kind, model) {
		lim := d.reserveLimits(r, opencode.Kind)
		return !lim.off() && d.goModelAtReserveCached(goHoldAccount(kind, account), model, lim, false) != nil
	}
	lim := d.reserveLimits(r, kind)
	if lim.off() {
		return false
	}
	ctx := context.Background()
	switch kind {
	case "agy":
		return d.agyModelAtReserveCached(account, model, "", lim, false) != nil
	case "claude":
		_, hit := d.claudeAtReserve(ctx, account, model, lim, false, false)
		return hit
	case "codex":
		return d.codexAtReserve(ctx, account, lim, false, false) != nil
	case "cursor":
		return d.grokAtReserve(ctx, account, lim, false, false) != nil
	}
	return false
}

// freeRouteOf is costFreeRoute over a catalog already fetched (patientChain copies it whole once): a model free on
// its plan, or free on a fee-less plan whose pool is still metered.
func (d *Daemon) freeRouteOf(cat map[string]settings.CatalogModel, r store.Reader, kind, model string) bool {
	if d.planFree(kind, model) {
		return true
	}
	for key, m := range cat {
		if rt, ok := m.Routes[kind]; ok && rt.ID == model {
			_, free := d.planPoolFree(r, kind, key, model)
			return free
		}
	}
	return false
}

// patientChain applies a cost-first pace to a computed chain: the entries that fit the job come local first, then
// free, then the rest in their order. With wait (patient pace) a fitting local model that is busy (its engine at
// `max_agents`), loading or not answering yet is waited for, never given up for paid: its slot has no known end, so
// that wait is not capped. While such a wait is live, every fitting free entry stays in the kept chain whatever its
// reset time, so the job takes whichever comes back first. With no local wait, the free entries are kept only while
// one is back within `pace.patient.max_wait`. While a fitting local or free entry is usable or waited for, the paid
// and below-level entries are left out entirely, so no walk falls through to a paid model when the entry above it
// is taken meanwhile. A wait for a local slot alone returns an empty chain with the wait
// (nothing launchable is left to walk), and the spawn is refused with the engine's reason. Past the cap, or with no
// fitting local or free entry at all, the chain is returned whole: nothing is ever locked out, and a job's level is
// never lowered. Without wait (normal pace) nothing is ever waited for: a busy or loading local model is dropped, a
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
	freeOf := func(m string) bool {
		if cat == nil {
			cat = d.catalog(r)
		}
		return d.freeRouteOf(cat, r, kind, m)
	}
	overReserve := false
	if runID != "" {
		if run, err := r.GetRun(runID); err == nil && run.OverReserve {
			overReserve = true // `mesh reserve off` for this run: a reserve stops nothing
		}
	}
	var w paceWait
	usable, freeWithin := false, false
	for _, m := range chain {
		if m == "" || (kind == opencode.Kind && m == opencode.FreeFamily) || !(d.isLocal(kind, m) || freeOf(m)) {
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
				// none is never waited for, and normal drops a busy one (it goes on to the rest)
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
		freeNow := false
		for _, account := range d.accountTryOrder(r, kind, m, pin) {
			until, _, err := d.modelHoldFor(r, kind, account, m, now)
			if err != nil {
				continue
			}
			if until.IsZero() {
				if !overReserve && d.atReserveCached(r, kind, account, m) {
					continue // at its reserve on this account: neither usable nor waited for here
				}
				freeNow = true
				break
			}
			if held.IsZero() || until.Before(held) {
				held = until
			}
		}
		// A limit's hold may be waited for; a model at its reserve on every tried account is neither usable nor
		// waited for under patient, so it leaves the kept chain (a walk that does not check reserves would
		// otherwise take it over a usable entry below it, and paid comes back only through the whole-chain
		// fall-through when nothing else fits).
		if !(wait && !freeNow && held.IsZero()) {
			fitFree = append(fitFree, m)
		}
		if freeNow {
			usable = true
		} else if !held.IsZero() && wait && maxWait > 0 && held.Sub(now) <= maxWait {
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
		// A fitting local or free entry can start now (or, with the walk's own skips, first): no paid or
		// below-level entry stays in the chain to be fallen through to when that entry is taken between
		// this check and the walk. They come back only past the cap with no local wait, or when nothing fits.
		return append(fitLocal, fitFree...), paceWait{}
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
// for, while an off one, a down one with no start command or that keeps failing to start, one blocked by a hand-started
// or stop-less GPU-pool peer, or no engine at all is not.
func (d *Daemon) localWaitable(model string) bool {
	now := d.now()
	views := d.localViews()
	gpus := d.cachedHostGPUs(context.Background(), views)
	for _, v := range d.localEnginesOf(model) {
		if v.modelFail(d.servedOn(v, model), now) != nil {
			continue // its load failed: what it waits for may never come
		}
		if v.comesBack(now) {
			if v.up {
				return true
			}
			blockedForever := false
			for _, p := range poolPeers(v.name, views, gpus) {
				if (p.up && !canStopForSwap(p)) || (p.off && p.held != "" && !p.heldUntil.After(now)) {
					blockedForever = true
					break
				}
			}
			if !blockedForever {
				return true
			}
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

// leanNow is ln for this start: a patient ask whose wait is over (withWaitOver) picks as a normal one does, cost-first
// with nothing waited for.
func (d *Daemon) leanNow(ctx context.Context, r store.Reader, ln lean) lean {
	if ctx.Value(waitOverCtxKey{}) != nil && d.resolvePace(r, ln.pace) == routing.PacePatient {
		ln.pace = routing.PaceNormal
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
		return peakChoice{kind: kind, model: model, releaseAt: now.Add(patientRoundPoll), patient: "waits for its engine (" + why + ")", locals: []string{model}}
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
// (localHeldForPatient), so the patient run, told or not, gets it before a normal one.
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
		text: fmt.Sprintf("patient pace: %s; waiting rather than going paid, and the slot is kept for this run for %d minutes, ahead of normal picks. "+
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

// patientRemindersKey is the meta row of the leads still to be told that a local slot is free.
const patientRemindersKey = "patient.reminders"

// storedReminder is a patientReminder of a run's refused spawn that its lead was not told about yet.
type storedReminder struct {
	Local string    `json:"local"`
	Run   string    `json:"run"`
	Repo  string    `json:"repo,omitempty"`
	At    time.Time `json:"at"`
}

// loadPatientReminders takes back, once, what the daemon before this one still had to tell.
func (d *Daemon) loadPatientReminders(r store.Reader) {
	if d.patientLoaded {
		return
	}
	d.patientLoaded = true
	v, err := r.Meta(patientRemindersKey)
	if err != nil || v == "" {
		return
	}
	d.patientKept = v
	var kept []storedReminder
	if err := json.Unmarshal([]byte(v), &kept); err != nil {
		d.log.Warn("reading the leads that wait for a local slot", "err", err)
		return
	}
	for _, k := range kept {
		d.patientWait.LoadOrStore(k.Run, patientReminder{local: k.Local, run: k.Run, repo: k.Repo, at: k.At})
	}
}

// keepPatientReminders stores them when they changed since the last pass.
func (d *Daemon) keepPatientReminders(ctx context.Context) {
	var keep []storedReminder
	d.patientWait.Range(func(key, v any) bool {
		if rem := v.(patientReminder); key == rem.run && !rem.notified {
			keep = append(keep, storedReminder{Local: rem.local, Run: rem.run, Repo: rem.repo, At: rem.at})
		}
		return true
	})
	now := ""
	if len(keep) > 0 {
		slices.SortFunc(keep, func(a, b storedReminder) int { return strings.Compare(a.Run, b.Run) })
		b, err := json.Marshal(keep)
		if err != nil {
			return
		}
		now = string(b)
	}
	if now == d.patientKept {
		return
	}
	if err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error { return tx.PutMeta(patientRemindersKey, now) }); err == nil {
		d.patientKept = now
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
		if _, _, ok := d.engineServes(v, rem.local); ok && rem.run != exceptRun && !snap.below(rem.run, exceptRun) && d.patientLive(r, key.(string), rem, now) {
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
// that no longer keep a slot. The slot stays kept for the run until it takes it or the window ends. What a
// lead is still to be told outlives the daemon (keepPatientReminders); the other waits are stored by their own passes.
func (d *Daemon) patientReminderPass(ctx context.Context) {
	r := d.store.Read(ctx)
	now := d.now()
	d.loadPatientReminders(r)
	defer d.keepPatientReminders(ctx)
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

// patientAgentChain applies a cost-first pace to a running agent's next move: an agent of a cost-first run never goes
// paid inside a patient wait, and a normal agent skips a busy local engine or a spent free pool instead of waiting.
// patient is true for every patient agent: the walk then starts from the top, so a freed local slot ahead of the
// agent's own model is taken (and a slot taken between the chain check and the walk cannot send it paid below).
// For a normal agent patient is true only when the pace changed the chain, and an unchanged chain keeps the walk
// from the agent's own model. The chain is judged on the accounts the walk itself can use: a moving agent that
// stays on its login (`stayPin`) is not shown a free model on an account it cannot rotate to. A patient agent
// that finds only a local slot to wait for keeps that slot reserved (patientWait). Urgent gets the chain back,
// only `local.order` holding it back.
func (d *Daemon) patientAgentChain(r store.Reader, a *v1.Agent, chain []string, pin string) (kept []string, patient bool) {
	p, _ := d.paceFor(r, a.RunId, a.Repo)
	if routing.CostFirst(p) {
		if pin == "" {
			pin = d.stayPin(r, a, a.Kind)
		}
		var w paceWait
		kept, w = d.patientChain(r, a.Kind, chain, pin, d.patientJobOf(r, a), p == routing.PacePatient, a.RunId)
		if w.waiting() {
			d.patientWait.Store(agentWaitKey(a), patientReminder{local: w.local, run: a.RunId, repo: a.Repo, at: d.now(), notified: true})
		}
		if p == routing.PacePatient {
			return kept, true
		}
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

// paidRouteOf is whether a pick costs money: not local and not free on its plan (costFreeRoute, which covers a
// model free on a fee-less plan too).
func (d *Daemon) paidRouteOf(r store.Reader, kind, model string) bool {
	return !d.isLocal(kind, model) && !d.costFreeRoute(r, kind, model)
}

// patientPaidReason is why a patient agent was moved onto a paid model, for the alert that rings its lead: the
// first reset of the free models that fit its job when every such reset is past `pace.patient.max_wait`, else that
// nothing free or local that fits could take it now. It scans the catalog's routes for the agent's CLI, on the
// accounts its stay pin allows.
func (d *Daemon) patientPaidReason(r store.Reader, a *v1.Agent) string {
	now := d.now()
	maxWait := d.secondsLeaf(r, "pace.patient.max_wait")
	cat := d.catalog(r)
	pj := d.patientJobOf(r, a)
	pin := d.stayPin(r, a, a.Kind)
	seen := map[string]bool{}
	var earliest time.Time
	for _, cm := range cat {
		rt, ok := cm.Routes[a.Kind]
		if !ok || seen[rt.ID] || d.isLocal(a.Kind, rt.ID) || !d.costFreeRoute(r, a.Kind, rt.ID) || !fits(cat, a.Kind, rt.ID, pj) {
			continue
		}
		seen[rt.ID] = true
		for _, account := range d.accountTryOrder(r, a.Kind, rt.ID, pin) {
			until, _, err := d.modelHoldFor(r, a.Kind, account, rt.ID, now)
			if err != nil || until.IsZero() {
				continue
			}
			if earliest.IsZero() || until.Before(earliest) {
				earliest = until
			}
		}
	}
	if !earliest.IsZero() && maxWait > 0 && earliest.Sub(now) > maxWait {
		return fmt.Sprintf("the first free reset is at %s, past `pace.patient.max_wait`", holdWhen(earliest, now))
	}
	return "nothing free or local that fits the job could take it now"
}

// patientPaidMoveNote is the alert text for a move from a free or local model to a paid one in a patient run, and
// "" for any other move: such a move rings the lead at once, never quietly. a is the agent before the move.
func (d *Daemon) patientPaidMoveNote(r store.Reader, a *v1.Agent, fromKind, fromModel, toKind, toModel, toAccount string) string {
	if a == nil || !d.agentPatient(r, a) || fromModel == "" || toModel == fromModel && toKind == fromKind {
		return ""
	}
	if d.paidRouteOf(r, fromKind, fromModel) || !d.paidRouteOf(r, toKind, toModel) {
		return ""
	}
	dest := routePickName(toKind, toModel)
	if toAccount != "" {
		dest += " (account " + accountName(r, toKind, toAccount) + ")"
	}
	return fmt.Sprintf("%s moved from a free model to a PAID one, %s, though its run is patient: %s. "+
		"It goes back by itself when a free or local model that fits can take it. `mesh switch %s --model <model>` moves it now.",
		a.Name, dest, d.patientPaidReason(r, a), a.Name)
}

// patientReturnPass is the way back from a paid model: an idle worker of a patient run on a paid model (one meshd
// or a pick put there, never one a person or lead named: PinBy) moves to a fitting local or free model of its own
// CLI that can start now, in the same conversation, under `limits.auto` `switch`. Never mid-turn, never with a
// background command running (a reopen would kill it), and never onto a local model whose window is smaller than
// the conversation already sends (when both are known). It cannot bounce: a free limit now waits instead of going
// paid. A worker with nowhere free to go is looked at again after a minute (peakSkip), not at every pass.
func (d *Daemon) patientReturnPass(ctx context.Context, auto string) {
	if auto != "switch" {
		return
	}
	r := d.store.Read(ctx)
	agents, err := r.ListAgents("")
	if err != nil {
		return
	}
	for _, a := range agents {
		if ctx.Err() != nil {
			return
		}
		if a.Role != v1.AgentRole_AGENT_ROLE_WORKER || a.State != v1.AgentState_AGENT_STATE_IDLE || a.PendingReopen != nil ||
			a.SessionId == "" || a.PinBy != "" || !d.agentPatient(r, a) || !d.paidRouteOf(r, a.Kind, a.Model) {
			continue
		}
		if until, ok := d.peakSkip.Load(a.Id); ok && d.nowTime().Before(until.(time.Time)) {
			continue
		}
		if d.courierCollecting(r, a) {
			continue
		}
		if d.backgroundWork(ctx, a) {
			d.peakSkip.Store(a.Id, d.nowTime().Add(time.Minute))
			continue
		}
		// Entries a loop already moved this agent (or a predecessor) off stay left: the way back must not undo
		// a stuck move and reopen the loop, and looks past them to the next free or local entry below.
		tried, _ := stuckTried(r, a)
		// Is there anywhere free or local to go at all, before measuring anything?
		{
			curModel, curEffort, _ := target(a)
			next, _, nerr := d.nextOnChainSkip(r, a, curModel, curEffort, tried)
			if nerr != nil || next.Model == "" || d.paidRouteOf(r, a.Kind, next.Model) {
				d.peakSkip.Store(a.Id, d.nowTime().Add(time.Minute))
				continue
			}
		}
		// The conversation's size, once: a local model whose window is smaller than what the agent already sends
		// cannot take it back (where the size is not measured the move goes ahead, as a limit move does).
		var tokens int64
		if u := d.measureContext(ctx, a); u != nil && u.Measured {
			tokens = u.Tokens
		}
		targetFree := func(rr store.Reader, ag *v1.Agent, model string) bool {
			if ag.PinBy != "" || !d.paidRouteOf(rr, ag.Kind, model) {
				return false
			}
			curModel, curEffort, _ := target(ag)
			next, _, nerr := d.nextOnChainSkip(rr, ag, curModel, curEffort, tried)
			if nerr != nil || next.Model == "" || d.paidRouteOf(rr, ag.Kind, next.Model) {
				return false
			}
			// A local slot another waiter (a held spawn, a queued ask, a patient agent) is live-waiting for is
			// theirs first: this worker stays paid until they have had it.
			if d.isLocal(ag.Kind, next.Model) && d.localWaitedForOther(rr, next.Model, ag.Id) {
				return false
			}
			if tokens > 0 && d.isLocal(ag.Kind, next.Model) {
				if spec, _, ok := d.localSpec(next.Model); ok && spec.Context > 0 && tokens > int64(spec.Context) {
					return false
				}
			}
			return true
		}
		if !targetFree(r, a, a.Model) {
			d.peakSkip.Store(a.Id, d.nowTime().Add(time.Minute))
			continue
		}
		reason := "its run is patient and " + orDefaultModel(a.Model) + " is a paid model, while a free or local model that fits can take it now"
		moved, stuck, err := d.moveIdleSkip(ctx, a.Id, reason, "patient pace", tried, targetFree)
		if !moved {
			d.peakSkip.Store(a.Id, d.nowTime().Add(time.Minute))
		}
		_ = stuck
		if err != nil && ctx.Err() == nil {
			d.log.Warn("patient return move", "agent", a.Name, "err", err)
		}
	}
}

// freeModelWait is when a free model is back on the accounts a pick with pin tries (the earliest hold end among
// them) and whether one of those accounts could take it now (not held, not at its reserve; a run `mesh reserve off`
// counts its reserve as nothing). until is zero when usable, or when no tried account is held (every one is at its
// reserve, or no account could be read): neither usable nor waited for.
func (d *Daemon) freeModelWait(r store.Reader, runID, kind, model, pin string) (until time.Time, usable bool) {
	now := d.now()
	overReserve := false
	if runID != "" {
		if run, err := r.GetRun(runID); err == nil && run.OverReserve {
			overReserve = true
		}
	}
	for _, account := range d.accountTryOrder(r, kind, model, pin) {
		u, _ := d.entryHold(r, kind, account, model, now)
		if u.IsZero() {
			if !overReserve && d.atReserveCached(r, kind, account, model) {
				continue
			}
			return time.Time{}, true
		}
		if until.IsZero() || u.Before(until) {
			until = u
		}
	}
	return until, false
}

// localWaitedForOther is whether live patient waits of others fill every slot of the engines serving model: a
// held spawn, a queued ask or a patient agent finding no slot for its next move. An idle paid worker's own peek
// wait (`agent:<id>` from the return pass looking) never counts: two such workers must not block each other for
// the 30-minute window while the slot sits idle. One waiter on an engine with spare slots blocks nobody.
func (d *Daemon) localWaitedForOther(r store.Reader, model, exceptID string) bool {
	now := d.now()
	serving := false
	for _, v := range d.localEnginesOf(model) {
		if v.off {
			continue
		}
		serving = true
		waiters := 0
		d.patientWait.Range(func(key, val any) bool {
			k := key.(string)
			if k == "agent:"+exceptID {
				return true
			}
			rem := val.(patientReminder)
			if _, _, ok := d.engineServes(v, rem.local); !ok || !d.patientLive(r, k, rem, now) {
				return true
			}
			if id, isAgent := strings.CutPrefix(k, "agent:"); isAgent {
				if w, err := r.GetAgent(id); err == nil && w.State == v1.AgentState_AGENT_STATE_IDLE && d.paidRouteOf(r, w.Kind, w.Model) {
					return true // another idle paid worker peeking, like this one: not a waiter for the slot
				}
			}
			waiters++
			return true
		})
		if len(d.localUsers(r, v, exceptID, true, true))+waiters < engineSlots(v) {
			return false // this engine still has a slot for the move
		}
	}
	return serving
}

// slotPass takes the local slot a patient run got from an idle agent of another pace: an engine with a patient
// agent on it that holds more agents than slots has its idle non-patient ones moved, under `limits.auto` `switch`,
// urgent before normal, one at a time and no more than the excess, to the next entry of their chain (the local entry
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
			if !d.servedBy(a.Kind, a.Model, v) {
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
		normal := func(a *v1.Agent) bool { p, _ := d.paceFor(r, a.RunId, a.Repo); return p == routing.PaceNormal }
		sort.SliceStable(idle, func(i, j int) bool { return !normal(idle[i]) && normal(idle[j]) })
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
