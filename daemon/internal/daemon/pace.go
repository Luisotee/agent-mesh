package daemon

// Pace: patient pace's rules for the free pools and its waits (the ranking half is routing.Rank; the resolver is
// mode.go). Patient never lowers a job's level: it takes local and free models first, drops the paid entries of a
// chain while a free one is only held (a wait that ends at its reset, or at `pace.patient.max_wait`), and stops
// drawing a free model once its spend in the current window reaches `pace.patient.free_share` of its estimated
// daily cap, so the other runs, which can't wait, keep the rest.

import (
	"context"
	"fmt"
	"sort"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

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

// freeShareHold is when a free OpenCode model is left to the other runs by patient pace: zero while its spend in
// the current window is under `pace.patient.free_share` of its estimated cap, the window's end once it is at it. A
// model with no estimate, a local one or one that is not free has no share check.
func (d *Daemon) freeShareHold(r store.Reader, kind, model string, now time.Time) time.Time {
	if kind != opencode.Kind || model == "" || d.isLocal(kind, model) || !d.planFree(kind, model) || goModel(kind, model) {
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

// patientChain applies patient pace to a computed chain: a free entry past its share is dropped (the other runs'
// pool); and when no free or local entry is usable now but a free one is back within `pace.patient.max_wait`, the
// paid entries are dropped too, so the pick lands on the free model freed first and waits at its limit through the
// usual LIMITED/retire/wake path. Past `max_wait` (or with it at 0) the chain is returned whole: nothing is ever
// locked out. A non-zero wait.until with an empty chain means the free entries are only past their share.
func (d *Daemon) patientChain(r store.Reader, kind string, chain []string, pin string) ([]string, paceWait) {
	now := d.now()
	maxWait := d.secondsLeaf(r, "pace.patient.max_wait")
	var out, free []string
	var w paceWait
	usable, canWait := false, false
	for _, m := range chain {
		if m == "" || (kind == opencode.Kind && m == opencode.FreeFamily) || !(d.isLocal(kind, m) || d.planFree(kind, m)) {
			out = append(out, m)
			continue
		}
		if d.isLocal(kind, m) {
			if d.localUnavailable(r, m, "") == "" { // a full or down engine is never waited for: it stays out
				usable = true
				out, free = append(out, m), append(free, m)
			}
			continue
		}
		share := d.freeShareHold(r, kind, m, now)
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
			out, free = append(out, m), append(free, m) // a limit's hold may be waited for; a share is not drawn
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
		return out, paceWait{}
	}
	if !canWait {
		return chain, paceWait{} // past max_wait (or 0): never locked out, the paid entries and the spent free ones come back
	}
	return free, w // wait for a free entry rather than go paid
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
		until := d.freeShareHold(r, a.Kind, a.Model, now)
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
		until := d.freeShareHold(tx.Reader, a.Kind, model, tx.Now())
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
	kept, _ := d.patientChain(r, a.Kind, chain, pin)
	return kept
}
