package daemon

// Pace: patient pace's rules for local and free models and its waits (the ranking half is routing.Rank; the resolver
// is mode.go). Patient never lowers a job's level, and takes the models that fit the job in this order: a local model,
// then a free one, never a paid one while a fitting free entry is only held (a wait that ends at its reset, or at
// `pace.patient.max_wait`). A local engine runs one or two agents, so a free model may also run beside it as extra
// speed; that is the one place a free pool is shared: while another run could draw on it, a patient run stops at
// `pace.patient.free_share` of its estimated daily cap and leaves the rest to that run. With no fitting local model
// the free model is the main pick and only its own limit stops it.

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

// patientOf is the patient job of a pick made for a run, nil unless the run is on patient pace.
func patientOf(ln lean, runID string, job routing.Job) *patientJob {
	if ln.pace != routing.PacePatient {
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

// freeShareHold is when a free OpenCode model is left to the other runs by patient pace: zero unless the model runs as
// extra speed beside a local model that fits the job (`localFits`) while another run could draw on it
// (`otherRunWouldUse`), and then zero while its spend in the current window is under `pace.patient.free_share` of its
// estimated cap, the window's end once it is at it. A model with no estimate, a local one or one that is not free has
// no share check, nor has a pick for no known job.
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

// paceWait is what patientChain found when it had to hold a pick back: the earliest a free entry is usable again, and
// whether every such entry is only at its share (nothing is held, so nothing would hit a limit and wait).
type paceWait struct {
	until time.Time
	share bool
}

// patientChain applies patient pace to a computed chain: the entries that fit the job come local first, then free,
// then the rest in their order; a free entry past its share is dropped (the other runs' pool); and when no fitting
// local or free entry is usable now but a fitting free one is back within `pace.patient.max_wait`, the paid entries
// and the ones below the job's level are dropped too, so the pick lands on the free model freed first and waits at its
// limit through the usual LIMITED/retire/wake path. Past `max_wait` (or with it at 0), or with no fitting local or free
// entry at all, the chain is returned whole: nothing is ever locked out, and a job's level is never lowered. A
// non-zero wait.until with an empty chain means the free entries are only past their share.
func (d *Daemon) patientChain(r store.Reader, kind string, chain []string, pin string, pj *patientJob) ([]string, paceWait) {
	now := d.now()
	maxWait := d.secondsLeaf(r, "pace.patient.max_wait")
	var fitLocal, fitFree, others, free []string
	var cat map[string]settings.CatalogModel
	if pj != nil {
		cat = d.catalog(r) // fetched once: it is copied whole each time
	}
	var w paceWait
	usable, canWait := false, false
	for _, m := range chain {
		if m == "" || (kind == opencode.Kind && m == opencode.FreeFamily) || !(d.isLocal(kind, m) || d.planFree(kind, m)) {
			others = append(others, m)
			continue
		}
		fit := fits(cat, kind, m, pj)
		if d.isLocal(kind, m) {
			switch {
			case d.localUnavailable(r, m, "") != "":
				// a full or down engine is never waited for: it stays out
			case fit:
				usable = true
				fitLocal, free = append(fitLocal, m), append(free, m)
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
			fitFree, free = append(fitFree, m), append(free, m) // a limit's hold may be waited for; a share is not drawn
		}
		if back.IsZero() {
			usable = true
		} else if maxWait > 0 && back.Sub(now) <= maxWait {
			canWait = true
			if w.until.IsZero() || back.Before(w.until) {
				w.until, w.share = back, byShare
			}
		}
	}
	if usable {
		return append(append(fitLocal, fitFree...), others...), paceWait{}
	}
	if !canWait {
		return chain, paceWait{} // past max_wait (or 0), or nothing fits: never locked out, the paid entries and the spent free ones come back
	}
	return free, w // wait for a fitting free entry rather than go paid
}

// patientWaitErr is the spawn refusal for a patient pick that finds only free pools at this run's share; the spawn
// handler reads until from it to remember the reminder.
type patientWaitErr struct {
	until time.Time
	text  string
}

func (e *patientWaitErr) Error() string { return e.text }

func patientRefusal(what string, w paceWait, now time.Time) error {
	return connect.NewError(connect.CodeResourceExhausted, &patientWaitErr{until: w.until, text: fmt.Sprintf(
		"patient pace: the free pools for %s are at this run's share until %s; waiting rather than going paid. "+
			"Spawn again then, name a model, or set the run's pace to normal (`mesh mode --pace normal`)", what, holdWhen(w.until, now))})
}

// patientRemind remembers that a run's spawn was refused for a free pool's share until `until`.
func (d *Daemon) patientRemind(runID string, until time.Time) {
	if runID != "" {
		d.patientWait.Store(runID, until)
	}
}

// patientReminderPass tells a run's root, once, that the free pools it was refused are back. In memory only: a
// daemon restart forgets it.
func (d *Daemon) patientReminderPass(ctx context.Context) {
	r := d.store.Read(ctx)
	now := d.now()
	d.patientWait.Range(func(runID, until any) bool {
		if now.Before(until.(time.Time)) {
			return true
		}
		d.patientWait.Delete(runID)
		if root, err := d.runRoot(r, runID.(string)); err == nil && root != nil {
			d.tellRootQuiet(root, "patient pace: the free pools are back; spawn again.")
		}
		return true
	})
}

// patientSharePass moves an idle agent of a patient run off a free model that is past its share: to the next usable
// entry of its chain, else it is retired until the window's end (`wakeLimitedPass` resumes it in the same conversation).
// Never mid-turn.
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
		if p, _ := d.paceFor(r, a.RunId, a.Repo); p != routing.PacePatient {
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
			d.log.Warn("patient share move", "agent", a.Name, "err", err)
		}
	}
}

// movePatient reopens one idle agent past its share on the next usable entry of its chain, else retires it until the
// window's end.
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
		model, effort, deny := target(a)
		until := d.freeShareHold(tx.Reader, a.Kind, model, d.patientJobOf(tx.Reader, a), tx.Now())
		if until.IsZero() {
			return nil
		}
		reason := fmt.Sprintf("patient pace: %s is at this run's share of its free pool until %s", model, holdWhen(until, tx.Now()))
		next, _, err := d.nextOnChain(tx.Reader, a, model, effort)
		if err != nil {
			return err
		}
		if next.Model != "" && next.Model != model {
			mode, _ := d.modeFor(tx.Reader, a.RunId, a.Repo)
			effort = d.effortForModelMode(ctx, tx.Reader, a.Kind, next.Model, a.Job, effort, mode)
			a.Account = next.Account
			if _, err := requestReopen(tx, a, next.Model, effort, deny, "patient share", "automatic: "+reason); err != nil {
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

// patientAgentChain is patientChain for a running agent's next move: a patient run's agent never goes paid inside the
// wait, and never moves onto a free pool at its share. Other paces get the chain back.
func (d *Daemon) patientAgentChain(r store.Reader, a *v1.Agent, chain []string, pin string) []string {
	if p, _ := d.paceFor(r, a.RunId, a.Repo); p != routing.PacePatient {
		return chain
	}
	kept, _ := d.patientChain(r, a.Kind, chain, pin, d.patientJobOf(r, a))
	return kept
}
