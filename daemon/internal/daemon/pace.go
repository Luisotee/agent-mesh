package daemon

// Pace: cost-first paces' rules for local and free models and their waits (the ranking half is routing.Rank; the
// resolver is mode.go). Patient never lowers a job's level, and takes the models that fit the job in this order: a
// local model, then a free one, never a paid one while a fitting free entry is only held (a wait that ends at its
// reset, or at `pace.patient.max_wait`). A local engine runs one or two agents, so a free model may also run beside
// it as extra speed; that is the one place a free pool is shared: while another run could draw on it, a cost-first
// run stops at `pace.patient.free_share` of its estimated daily cap and leaves the rest to that run. With no fitting
// local model the free model is the main pick and only its own limit stops it. Frugal ranks the same way but never
// waits: a busy local engine, a free pool at its limit or a free pool at its share is skipped and the pick goes on to
// the rest (usually a paid model) without holding the work back.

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

// patientJob is what a patient pick is for: the run it is made for ("" when none is known), the kind of work and the
// level its models must fit.
type patientJob struct {
	run   string
	kind  routing.Kind
	level routing.Level
}

// patientJobOf is the job a running agent's next move is for: its own kind of work at the level of the tier or
// profile of its current phase (a named model has none: mid).
func (d *Daemon) patientJobOf(r store.Reader, a *v1.Agent) *patientJob {
	return &patientJob{run: a.RunId, kind: agentCatKind(a), level: d.patientLevel(r, a.Kind, phaseRoute(a))}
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

// patientOf is the cost-first job of a pick made for a run (patient or frugal), nil unless the run is on one of them.
func patientOf(ln lean, runID string, job routing.Job) *patientJob {
	if !routing.CostFirst(ln.pace) {
		return nil
	}
	return &patientJob{run: runID, kind: job.Kind, level: job.Level}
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

// cachedBool reads a yes/no that is worked out at most once a minute under key (the share cache holds it).
func (d *Daemon) cachedBool(key string, now time.Time, work func() bool) bool {
	if v, ok := d.shareCache.Load(key); ok {
		if sr := v.(shareReading); now.Sub(sr.at) < shareCacheTTL {
			return sr.spent == 1
		}
	}
	yes := work()
	var n int64
	if yes {
		n = 1
	}
	d.shareCache.Store(key, shareReading{at: now, spent: n})
	return yes
}

// localFits reports whether a local model fits the job and its engine is up (a full engine counts: the free model
// then runs beside it, as extra speed, and a down one is not there to run beside).
func (d *Daemon) localFits(r store.Reader, pj *patientJob, now time.Time) bool {
	if pj == nil {
		return false
	}
	return d.cachedBool("local\x00"+string(pj.kind)+"\x00"+pj.level.String(), now, func() bool {
		cat := d.catalog(r)
		for _, m := range cat {
			for cli, rt := range m.Routes {
				if d.isLocal(cli, rt.ID) && fits(cat, cli, rt.ID, pj) && d.localDownReason(rt.ID) == "" {
					return true
				}
			}
		}
		return false
	})
}

// otherRunWouldUse reports whether a run other than the pick's could draw on a free model now: an agent of an open
// run (not a paired host's mirror) that is on the model, or is active (working, waiting on an answer, or seen in the
// last `patientActiveWindow`) in a run that doesn't take free models last (urgent does). With no run known every
// active run is another.
func (d *Daemon) otherRunWouldUse(r store.Reader, runID, kind, model string, now time.Time) bool {
	return d.cachedBool("others\x00"+runID+"\x00"+kind+"\x00"+model, now, func() bool {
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
		for _, a := range agents {
			if a.RunId == runID || !open[a.RunId] || a.RemoteId != "" || stopped(a) {
				continue
			}
			if a.Kind == kind && a.Model == model {
				return true
			}
			active := a.State == v1.AgentState_AGENT_STATE_WORKING || a.State == v1.AgentState_AGENT_STATE_NEEDS_INPUT ||
				(a.LastActivity != nil && now.Sub(a.LastActivity.AsTime()) < patientActiveWindow)
			if !active {
				continue
			}
			if p, _ := d.paceFor(r, a.RunId, a.Repo); p != routing.PaceUrgent {
				return true
			}
		}
		return false
	})
}

// shareCacheTTL is how long a free model's spend reading is reused: it opens OpenCode's database.
const shareCacheTTL = time.Minute

type shareReading struct {
	at    time.Time
	spent int64
}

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

// freeShareHold is when a free OpenCode model is left to the other runs by a cost-first pace (patient or frugal):
// zero unless the model runs as extra speed beside a local model that fits the job (`localFits`) while another run
// could draw on it (`otherRunWouldUse`), and then zero while its spend in the current window is under
// `pace.patient.free_share` of its estimated cap, the window's end once it is at it. A model with no estimate, a
// local one or one that is not free has no share check, nor has a pick for no known job.
func (d *Daemon) freeShareHold(r store.Reader, kind, model string, pj *patientJob, now time.Time) time.Time {
	if pj == nil || kind != opencode.Kind || model == "" || d.isLocal(kind, model) || !d.planFree(kind, model) || goModel(kind, model) {
		return time.Time{}
	}
	if !d.localFits(r, pj, now) || !d.otherRunWouldUse(r, pj.run, kind, model, now) {
		return time.Time{}
	}
	pct := 50.0
	if v, err := d.Setting(r, "pace.patient.free_share"); err == nil {
		if f, ok := v.(float64); ok {
			pct = f
		}
	}
	hits, err := r.ModelLimitHits(opencode.Kind, now.Add(-7*24*time.Hour))
	if err != nil {
		return time.Time{}
	}
	var tokens []int64
	for _, h := range hits {
		if h.Model == model && h.TokensSinceReset > 0 {
			tokens = append(tokens, h.TokensSinceReset)
		}
	}
	capTokens := medianCap(tokens)
	if capTokens <= 0 {
		return time.Time{}
	}
	since, _ := d.limitWindowStart(r, model, now)
	if float64(d.freeSpent(model, since, now)) < pct/100*float64(capTokens) {
		return time.Time{}
	}
	end := since.Add(24 * time.Hour)
	if !end.After(now) {
		end = now.Add(time.Hour) // a rolling day: looked at again within the hour
	}
	return end
}

// freeSpent is what a model spent since `since` in OpenCode's databases, read at most once a minute.
func (d *Daemon) freeSpent(model string, since, now time.Time) int64 {
	key := model + "\x00" + since.Format(time.RFC3339)
	if v, ok := d.shareCache.Load(key); ok {
		if sr := v.(shareReading); now.Sub(sr.at) < shareCacheTTL {
			return sr.spent
		}
	}
	var n int64
	for _, p := range d.opencodeDBPathsForCost() {
		n += opencode.ModelTokensSince(p, model, since)
	}
	d.shareCache.Store(key, shareReading{at: now, spent: n})
	return n
}

// paceWait is what patientChain found when it had to hold a pick back: the earliest a free entry is usable again
// (until, zero when only a local slot is waited for), whether every such entry is only at its share (share), and the
// local model whose slot is waited for with the reason its engine gave (local, why).
type paceWait struct {
	until time.Time
	share bool
	local string
	why   string
}

// waiting is whether the pick is held back at all: a free entry comes back, or a local slot does.
func (w paceWait) waiting() bool { return !w.until.IsZero() || w.local != "" }

// patientChain applies a cost-first pace to a computed chain: the entries that fit the job come local first, then
// free, then the rest in their order; a free entry past its share is dropped (the other runs' pool). With wait
// (patient pace) a fitting local model that is busy (its engine at `max_agents`), loading or not answering yet is
// waited for, never given up for paid: its slot has no known end, so that wait is not capped. While such a wait is
// live, every fitting free entry stays in the kept chain whatever its reset time, so the job takes whichever comes
// back first. With no local wait, the free entries are kept only while one is back within `pace.patient.max_wait`.
// A wait for a local slot alone returns an empty chain with the wait (nothing launchable is left to walk). Past the
// cap, or with no fitting local or free entry at all, the chain is returned whole: nothing is ever locked out, and a
// job's level is never lowered. A non-zero wait.until with an empty chain means the free entries are only past
// their share. Without wait (frugal pace) nothing is ever waited for: a busy or loading local model is dropped, a
// free entry at its limit stays in its place (the walk skips a held entry) and one at its share is dropped, and the
// fitting usable local and free entries come first with the rest after them, whole chain when that would be empty
// (the share is waived then rather than return an empty chain).
func (d *Daemon) patientChain(r store.Reader, kind string, chain []string, pin string, pj *patientJob, wait bool) ([]string, paceWait) {
	now := d.now()
	maxWait := d.secondsLeaf(r, "pace.patient.max_wait")
	var fitLocal, fitFree, freeOK, others, waitLocal []string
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
			why := d.localUnavailable(r, m, "")
			switch {
			case why != "":
				// a busy, loading or not-yet-answering engine: patient waits for its slot, while an off one or
				// none is never waited for, and frugal drops a busy one (it goes on to the rest)
				if wait && fit && d.localWaitable(m) {
					waitLocal = append(waitLocal, m)
					if w.local == "" {
						w.local, w.why = m, why
					}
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
		share := d.freeShareHold(r, kind, m, pj, now)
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
		back, byShare := held, false
		if share.After(held) {
			back, byShare = share, true
		}
		if share.IsZero() {
			fitFree = append(fitFree, m) // a limit's hold may be waited for; a share is not drawn
		}
		if back.IsZero() {
			usable = true
		} else if wait && maxWait > 0 && back.Sub(now) <= maxWait && share.IsZero() {
			freeOK = append(freeOK, m)
		}
		if wait && !back.IsZero() && maxWait > 0 && back.Sub(now) <= maxWait {
			freeWithin = true
			if w.until.IsZero() || back.Before(w.until) {
				w.until, w.share = back, byShare
			}
		}
	}
	if !wait {
		if len(fitLocal) > 0 || len(fitFree) > 0 || len(others) > 0 {
			return append(append(fitLocal, fitFree...), others...), paceWait{}
		}
		return chain, paceWait{} // everything fitting was at its share or busy: the whole chain (the share is waived), never empty
	}
	if usable {
		return append(append(fitLocal, fitFree...), others...), paceWait{}
	}
	if len(waitLocal) > 0 {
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
	return chain, paceWait{} // past max_wait (or 0), or nothing fits: never locked out, the paid entries and the spent free ones come back
}

// localWaitable is whether a local model's slot is worth waiting for: an engine that serves it can come back (it
// answers, is starting, or can be started now, `canWake`), so a busy, loading or restarting engine is waited for,
// while an off one, a down one with no start command, or no engine at all is not.
func (d *Daemon) localWaitable(model string) bool {
	now := d.now()
	for _, v := range d.localEnginesOf(model) {
		if v.canWake(now) {
			return true
		}
	}
	return false
}

// patientWaitErr is the spawn refusal for a patient pick that finds only a wait: a local slot, or free pools at this
// run's share; the spawn handler reads rem from it to remember the reminder.
type patientWaitErr struct {
	rem  patientReminder
	text string
}

func (e *patientWaitErr) Error() string { return e.text }

// patientReminder is what a refused spawn waits for: a free pool's end (until) and a local model's slot (local).
type patientReminder struct {
	until time.Time
	local string
}

func patientRefusal(what string, w paceWait, now time.Time) error {
	var held []string
	if w.local != "" {
		held = append(held, w.why)
	}
	if !w.until.IsZero() {
		held = append(held, fmt.Sprintf("the free pools for %s are at this run's share until %s", what, holdWhen(w.until, now)))
	}
	return connect.NewError(connect.CodeResourceExhausted, &patientWaitErr{
		rem: patientReminder{until: w.until, local: w.local},
		text: fmt.Sprintf("patient pace: %s; waiting rather than going paid. "+
			"Spawn again when it is back, name a model, or set the run's pace to normal (`mesh mode --pace normal`)", strings.Join(held, "; ")),
	})
}

// patientRemind remembers that a run's spawn was refused for a wait (a free pool's share until its end, or a local
// slot) so the root is told once it is over.
func (d *Daemon) patientRemind(runID string, rem patientReminder) {
	if runID != "" && (!rem.until.IsZero() || rem.local != "") {
		d.patientWait.Store(runID, rem)
	}
}

// patientReminderPass tells a run's root, once, that the wait it was refused for is over: its free pool is back or
// its local slot is free. In memory only: a daemon restart forgets it.
func (d *Daemon) patientReminderPass(ctx context.Context) {
	r := d.store.Read(ctx)
	now := d.now()
	d.patientWait.Range(func(runID, v any) bool {
		rem := v.(patientReminder)
		if rem.local != "" && !d.localWaitable(rem.local) {
			rem.local = "" // its engine is off or gone: nothing to wait for on that side, and no slot to tell about
			if rem.until.IsZero() {
				d.patientWait.Delete(runID)
				return true
			}
			d.patientWait.Store(runID, rem)
		}
		back := !rem.until.IsZero() && !now.Before(rem.until)
		if !back && (rem.local == "" || d.localUnavailable(r, rem.local, "") != "") {
			return true
		}
		d.patientWait.Delete(runID)
		if root, err := d.runRoot(r, runID.(string)); err == nil && root != nil {
			d.tellRootQuiet(root, "patient pace: the wait is over (a free pool is back or a local slot is free); spawn again.")
		}
		return true
	})
}

// patientSharePass moves an idle agent of a cost-first run (patient or frugal) off a free model that is past its
// share: to the next usable entry of its chain, else it is retired until the window's end (`wakeLimitedPass`
// resumes it in the same conversation). Never mid-turn.
func (d *Daemon) patientSharePass(ctx context.Context, auto string) {
	if auto == "off" {
		return
	}
	r := d.store.Read(ctx)
	agents, err := r.ListAgents("")
	if err != nil {
		return
	}
	now := d.now()
	for _, a := range agents {
		if a.Role == v1.AgentRole_AGENT_ROLE_ROOT || a.Plain || a.State != v1.AgentState_AGENT_STATE_IDLE ||
			a.PendingReopen != nil || a.SessionId == "" || a.RemoteId != "" {
			continue
		}
		if p, _ := d.paceFor(r, a.RunId, a.Repo); !routing.CostFirst(p) {
			continue
		}
		until := d.freeShareHold(r, a.Kind, a.Model, d.patientJobOf(r, a), now)
		if until.IsZero() {
			continue
		}
		if d.backgroundWork(ctx, a) {
			continue
		}
		if err := d.movePatient(ctx, a.Id, auto); err != nil && ctx.Err() == nil {
			d.log.Warn("pace share move", "agent", a.Name, "err", err)
		}
	}
}

// movePatient reopens one idle agent past its share on the next usable entry of its chain (for frugal that includes
// the paid ones), else retires it until the window's end.
func (d *Daemon) movePatient(ctx context.Context, agentID, auto string) error {
	mu := d.agentLock(agentID)
	mu.Lock()
	defer mu.Unlock()
	var told *v1.Message
	retired, moved := false, false
	err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		a, err := tx.GetAgent(agentID)
		if err != nil || a.State != v1.AgentState_AGENT_STATE_IDLE || a.PendingReopen != nil {
			return err
		}
		pace, _ := d.paceFor(tx.Reader, a.RunId, a.Repo)
		if !routing.CostFirst(pace) {
			return nil
		}
		model, effort, deny := target(a)
		until := d.freeShareHold(tx.Reader, a.Kind, model, d.patientJobOf(tx.Reader, a), tx.Now())
		if until.IsZero() {
			return nil
		}
		reason := fmt.Sprintf("%s pace: %s is at this run's share of its free pool until %s", pace, model, holdWhen(until, tx.Now()))
		next, _, err := d.nextOnChain(tx.Reader, a, model, effort)
		if err != nil {
			return err
		}
		if next.Model != "" && next.Model != model {
			mode, _ := d.modeFor(tx.Reader, a.RunId, a.Repo)
			effort = d.effortForModelMode(ctx, tx.Reader, a.Kind, next.Model, a.Job, effort, mode)
			a.Account = next.Account
			if _, err := requestReopen(tx, a, next.Model, effort, deny, pace+" share", "automatic: "+reason); err != nil {
				return err
			}
			note := fmt.Sprintf("%s is moved to %s, in the same conversation: %s.", a.Name, next.Model, reason)
			if told, err = d.noteParentTx(tx, a, "moved", note, true); err != nil {
				return err
			}
			moved = true
			return tx.PutAgent(a)
		}
		if a.TerminalId == "" {
			return nil
		}
		if retired, err = d.retireTx(tx, a, reason); err != nil || !retired {
			return err
		}
		if _, gone, _ := parentRetired(tx.Reader, a); !gone {
			a.StateDetail = limitRetiredDetail(until)
		}
		return tx.PutAgent(a)
	})
	if err != nil {
		return err
	}
	if moved {
		d.ringMsg(told)
		d.deliverSoon(agentID)
		return nil
	}
	if retired {
		return d.finishRetire(ctx, agentID)
	}
	return nil
}

// patientAgentChain is patientChain for a running agent's next move: an agent of a cost-first run (patient or
// frugal) never moves onto a free pool at its share, and a patient run's agent never goes paid inside the wait.
// patient is true when the pace changed the chain (a local slot or a free entry moved ahead, or one was dropped): the
// walk then starts from the top, so a freed local slot ahead of the agent's own model is taken. An unchanged chain
// keeps the walk from the agent's own model. Other paces get the chain back.
func (d *Daemon) patientAgentChain(r store.Reader, a *v1.Agent, chain []string, pin string) (kept []string, patient bool) {
	p, _ := d.paceFor(r, a.RunId, a.Repo)
	if !routing.CostFirst(p) {
		return chain, false
	}
	kept, _ = d.patientChain(r, a.Kind, chain, pin, d.patientJobOf(r, a), p == routing.PacePatient)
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
