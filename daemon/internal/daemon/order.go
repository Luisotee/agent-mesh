package daemon

// The order of runs on the local engines and the GPU (`local.order`). The pace rules decide who gets a local slot
// among runs of one rank; this decides between ranks. A run that comes first in the order and is using a local
// engine (an agent of it on a local model in a turn or active within `local.order_release`, a pick of it waiting
// for a slot) is the holder: every run after it, and every run the order does not name, yields. A yielding run's
// new picks skip local models with the holder's name as the reason (localKeptFor), and orderPass moves its idle
// agents on a local model to the next model of their chain, between turns only. When the holder has no claim left
// the next one in the order is the holder, with nobody having to say so.

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// orderDefaultRelease is `local.order_release` when the setting cannot be read.
const orderDefaultRelease = 10 * time.Minute

// orderSnap is the order at one moment: each open run's rank, the runs that use a local engine, and who holds it.
type orderSnap struct {
	n          int            // entries in the order: an unnamed run ranks n
	rank       map[string]int // open run id -> rank
	usesLocal  map[string]bool
	holderRank int // -1: nobody ranked claims the engines
	holderRun  string
	holderName string
}

// localOrder is `local.order`, blanks dropped.
func (d *Daemon) localOrder(r store.Reader) []string {
	l, err := d.settingStrings(r, "local.order")
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(l))
	for _, e := range l {
		if e = strings.TrimSpace(e); e != "" {
			out = append(out, e)
		}
	}
	return out
}

// orderRelease is `local.order_release` (orderDefaultRelease when it can't be read): how long a run that comes
// first keeps the engines after its last use, and how long an engine's outside use lingers (localengines.go).
func (d *Daemon) orderRelease(r store.Reader) time.Duration {
	if v, err := d.Setting(r, "local.order_release"); err == nil {
		if f, ok := v.(float64); ok && f >= 0 {
			return time.Duration(f * float64(time.Minute))
		}
	}
	return orderDefaultRelease
}

// orderMatches reports whether an entry of `local.order` names a run: its id, its root's repo (the folder name or
// the absolute path), or a super project the root sits in (the project's own scratch folder, or one of its repos).
func (d *Daemon) orderMatches(r store.Reader, entry, runID, repo string) bool {
	if entry == runID {
		return true
	}
	if repo == "" {
		return false
	}
	repo = filepath.Clean(repo)
	if strings.EqualFold(filepath.Base(repo), entry) {
		return true
	}
	if p := filepath.Clean(expandHome(entry)); filepath.IsAbs(p) && p == repo {
		return true
	}
	if v, err := d.Setting(r, "projects.groups"); err == nil {
		if groups, ok := v.(map[string]any); ok {
			if list, ok := groups[entry]; ok {
				if repos, err := settings.LaunchArgsOf(list); err == nil {
					for _, p := range repos {
						if filepath.Clean(expandHome(p)) == repo {
							return true
						}
					}
				}
			}
		}
	}
	return false
}

// orderRepoOf is the folder a root's repo stands for: the main checkout of a linked worktree, else the folder itself.
func orderRepoOf(repo string) string {
	if repo == "" {
		return ""
	}
	if main := mainCheckout(repo); main != "" {
		return main
	}
	return repo
}

// orderCacheFor is how long a snapshot is reused: a pick asks several times and a claim changes in minutes.
const orderCacheFor = 3 * time.Second

type orderCached struct {
	at   time.Time
	snap *orderSnap
}

// orderSnapshot is the order and who claims the engines now (nil when no order is set), reused for orderCacheFor.
func (d *Daemon) orderSnapshot(r store.Reader) *orderSnap {
	if len(d.localOrder(r)) == 0 {
		return nil
	}
	now := d.now()
	d.orderMu.Lock()
	defer d.orderMu.Unlock()
	if !d.orderCache.at.IsZero() && now.Sub(d.orderCache.at) < orderCacheFor && now.After(d.orderCache.at.Add(-time.Second)) {
		return d.orderCache.snap
	}
	s := d.readOrder(r)
	d.orderCache = orderCached{at: now, snap: s}
	return s
}

// readOrder reads the order and who claims the engines now; nil when it cannot.
func (d *Daemon) readOrder(r store.Reader) *orderSnap {
	order := d.localOrder(r)
	if len(order) == 0 {
		return nil
	}
	runs, err := r.ListRuns(false)
	if err != nil {
		return nil
	}
	agents, err := r.ListAgents("")
	if err != nil {
		return nil
	}
	now := d.now()
	release := d.orderRelease(r)
	s := &orderSnap{n: len(order), rank: map[string]int{}, usesLocal: map[string]bool{}, holderRank: -1}
	repos := map[string]string{}
	for _, a := range agents {
		if a.Role == v1.AgentRole_AGENT_ROLE_ROOT && a.RemoteId == "" && (repos[a.RunId] == "" || !stopped(a)) {
			repos[a.RunId] = orderRepoOf(a.Repo)
		}
	}
	title := map[string]string{}
	for _, run := range runs {
		s.rank[run.Id] = s.n
		title[run.Id] = run.Title
		for i, e := range order {
			if d.orderMatches(r, e, run.Id, repos[run.Id]) {
				s.rank[run.Id] = i
				break
			}
		}
	}
	claim := func(run string, active bool) {
		if name, ok := strings.CutPrefix(run, projectClaim); ok {
			s.rank[run] = d.projectRank(r, order, name)
		}
		rk, ok := s.rank[run]
		if !ok {
			return
		}
		s.usesLocal[run] = true
		if active && rk < s.n && (s.holderRank < 0 || rk < s.holderRank) {
			s.holderRank, s.holderRun = rk, run
		}
	}
	for _, a := range agents {
		if !d.isLocal(a.Kind, a.Model) || stopped(a) || a.State == v1.AgentState_AGENT_STATE_LIMITED || a.RemoteId != "" {
			continue
		}
		active := localTurnInFlight(a) || a.State == v1.AgentState_AGENT_STATE_NEEDS_INPUT ||
			(a.LastActivity != nil && now.Sub(a.LastActivity.AsTime()) < release)
		claim(a.RunId, active)
	}
	// A run's GPU hold, its hold request waiting for the engine to drain, and an agent of it waiting for a hold are claims
	// too: a device's hold has no run and never yields.
	if holds, err := r.ActiveLocalHolds(""); err == nil {
		for _, h := range holds {
			switch {
			case h.RunID != "":
				claim(h.RunID, true)
			case h.Project != "":
				claim(projectClaim+h.Project, true)
			}
		}
	}
	for _, run := range d.holdDrainRuns() {
		claim(run, true)
	}
	if waiters, err := r.LocalHoldWaiters(); err == nil {
		for id, since := range waiters {
			if now.Sub(since) > patientActiveWindow {
				continue // a waiter that never asked again stops claiming
			}
			if a, err := r.GetAgent(id); err == nil && !stopped(a) {
				claim(a.RunId, true)
			}
		}
	}
	for _, project := range d.holdProjectWaits() {
		claim(projectClaim+project, true)
	}
	d.patientWait.Range(func(_, val any) bool {
		rem := val.(patientReminder)
		if now.Sub(rem.at) < patientActiveWindow && d.localWaitable(rem.local) {
			claim(rem.run, true)
		}
		return true
	})
	if s.holderRun != "" {
		s.holderName = strings.TrimSpace(title[s.holderRun])
		if len([]rune(s.holderName)) > 60 {
			s.holderName = string([]rune(s.holderName)[:60]) + "…"
		}
		if s.holderName == "" {
			s.holderName = s.holderRun
		}
	}
	return s
}

// projectClaim prefixes the claim key of a device hold that names a project (a run's key is its id).
const projectClaim = "project:"

// projectRank is the rank a project has in the order (its length when no entry names it): the first entry that is the
// project's name (a project, a folder name or a group) or matches the folder it stands for.
func (d *Daemon) projectRank(r store.Reader, order []string, project string) int {
	repo := filepath.Clean(expandHome(project))
	if filepath.IsAbs(repo) {
		repo = orderRepoOf(repo) // a linked worktree stands for its main checkout, as a root's repo does
	}
	for i, e := range order {
		if strings.EqualFold(e, project) || d.orderMatches(r, e, "", repo) || (!filepath.IsAbs(repo) && d.orderNamesFolder(r, e, project)) {
			return i
		}
	}
	return len(order)
}

// orderNamesFolder reports whether an entry (an absolute path, or a group of `projects.groups`) holds a folder of
// that bare name, for a project given by its folder name alone.
func (d *Daemon) orderNamesFolder(r store.Reader, entry, name string) bool {
	if p := filepath.Clean(expandHome(entry)); filepath.IsAbs(p) && strings.EqualFold(filepath.Base(p), name) {
		return true
	}
	if v, err := d.Setting(r, "projects.groups"); err == nil {
		if groups, ok := v.(map[string]any); ok {
			if list, ok := groups[entry]; ok {
				if repos, err := settings.LaunchArgsOf(list); err == nil {
					for _, p := range repos {
						if strings.EqualFold(filepath.Base(filepath.Clean(expandHome(p))), name) {
							return true
						}
					}
				}
			}
		}
	}
	return false
}

// yields says why a run gives way on the local engines: empty when it holds them or none comes before it.
func (s *orderSnap) yields(runID string) string {
	if s == nil || s.holderRank < 0 {
		return ""
	}
	rk, ok := s.rank[runID]
	if !ok {
		rk = s.n
	}
	return s.yieldsRank(rk)
}

// yieldsRank is yields for a caller of that rank (an unnamed one ranks s.n).
func (s *orderSnap) yieldsRank(rk int) string {
	if s == nil || s.holderRank < 0 || rk <= s.holderRank {
		return ""
	}
	if name, ok := strings.CutPrefix(s.holderRun, projectClaim); ok {
		return fmt.Sprintf("the local engines are kept for project %s (a device's GPU hold), which comes first in `local.order` and is using them", name)
	}
	return fmt.Sprintf("the local engines are kept for run %s (%q), which comes first in `local.order` and is using them", s.holderRun, s.holderName)
}

// keptFor is the holder's run and title for the apps ("" when no run yields to it).
func (s *orderSnap) keptFor() string {
	if s == nil || s.holderRun == "" {
		return ""
	}
	for run := range s.usesLocal {
		if s.yields(run) != "" {
			if name, ok := strings.CutPrefix(s.holderRun, projectClaim); ok {
				return "project " + name
			}
			if s.holderName == s.holderRun {
				return "run " + s.holderRun
			}
			return fmt.Sprintf("run %s (%s)", s.holderRun, s.holderName)
		}
	}
	return ""
}

// below reports whether run a ranks after run b (the order only; equal ranks and no order are not below).
func (s *orderSnap) below(a, b string) bool {
	if s == nil {
		return false
	}
	ra, ok := s.rank[a]
	if !ok {
		ra = s.n
	}
	rb, ok := s.rank[b]
	if !ok {
		rb = s.n
	}
	return ra > rb
}

// localKeptFor is why a run's picks skip the local models now: a run that comes before it in `local.order` is using
// them. Empty with no order, and for the holder and the runs before it.
func (d *Daemon) localKeptFor(r store.Reader, runID string) string {
	return d.orderSnapshot(r).yields(runID)
}

// orderYieldChain drops the local models from a chain for a run that yields them; the chain comes back whole
// otherwise. Dropped entries are not resurrected: a run whose chain empties is refused by the caller.
func (d *Daemon) orderYieldChain(r store.Reader, kind string, chain []string, runID string) []string {
	why := d.localKeptOff(r, runID, "")
	if why == "" {
		return chain
	}
	kept := make([]string, 0, len(chain))
	for _, m := range chain {
		if !d.isLocal(kind, m) {
			kept = append(kept, m)
		}
	}
	return kept
}

// orderWait remembers that a ranked run's pick found a busy local engine, as a claim: the run is waiting for it, so
// the runs after it yield and the slot frees. Kept `patientActiveWindow` after the pick last showed.
func (d *Daemon) orderWait(r store.Reader, runID, model string) {
	if runID == "" {
		return
	}
	if s := d.orderSnapshot(r); s == nil || s.rank[runID] >= s.n {
		return
	}
	d.patientWait.Store("order:"+runID, patientReminder{local: model, run: runID, at: d.now(), notified: true})
}

// orderPass is the between-turns half of the order: it moves the idle agents of a run that yields off their local
// model (the next entry of their chain, in the same conversation), and tells each affected run's lead once when it
// starts yielding and once when the engines are free for it again. A lead stays on its model (it finishes its work;
// its workers and new picks yield), and an agent in a turn is left to finish it.
func (d *Daemon) orderPass(ctx context.Context, auto string) {
	r := d.store.Read(ctx)
	snap := d.orderSnapshot(r)
	d.orderNotes(r, snap)
	d.orderWaiters(ctx, r, snap)
	if auto != "switch" {
		return
	}
	agents, err := r.ListAgents("")
	if err != nil {
		return
	}
	for _, a := range agents {
		if ctx.Err() != nil {
			return
		}
		if !d.isLocal(a.Kind, a.Model) || stopped(a) || a.RemoteId != "" || a.Role == v1.AgentRole_AGENT_ROLE_ROOT ||
			a.State != v1.AgentState_AGENT_STATE_IDLE || a.PendingReopen != nil || a.SessionId == "" {
			continue
		}
		// The order, or a reservation: an agent already on an engine another run reserved gives way too,
		// with no `local.order` set.
		why := ""
		if snap != nil {
			why = snap.yields(a.RunId)
		}
		if why == "" {
			why = d.localReservedFor(r, a.RunId, a.Repo)
		}
		if why == "" {
			continue
		}
		if until, ok := d.peakSkip.Load(a.Id); ok && d.nowTime().Before(until.(time.Time)) {
			continue
		}
		if d.backgroundWork(ctx, a) {
			d.peakSkip.Store(a.Id, d.nowTime().Add(time.Minute))
			continue
		}
		_, stuck, err := d.moveIdle(ctx, a.Id, why, "local order", func(r store.Reader, a *v1.Agent, model string) bool {
			return d.isLocal(a.Kind, model) && d.localKeptOff(r, a.RunId, a.Repo) != ""
		})
		if stuck || err != nil {
			d.peakSkip.Store(a.Id, d.nowTime().Add(time.Minute))
		}
		if err != nil && ctx.Err() == nil {
			d.log.Warn("order move", "agent", a.Name, "err", err)
		}
	}
}

// orderNotes tells a yielding run's lead once, and again when the engines are free for it. Only runs that use a
// local model or wait for one are told.
func (d *Daemon) orderNotes(r store.Reader, snap *orderSnap) {
	d.orderTold.Range(func(k, v any) bool {
		run := k.(string)
		if snap == nil || snap.yields(run) == "" {
			d.orderTold.Delete(k)
			if root, err := d.runRoot(r, run); err == nil && !stopped(root) {
				d.tellRootQuiet(inRun(root, run), "local order: the local engines are free for this run again.")
			}
		}
		return true
	})
	if snap == nil {
		return
	}
	for run := range snap.usesLocal {
		why := snap.yields(run)
		if why == "" {
			continue
		}
		if _, told := d.orderTold.LoadOrStore(run, snap.holderRun); told {
			continue
		}
		if root, err := d.runRoot(r, run); err == nil && !stopped(root) {
			d.tellRootQuiet(inRun(root, run), "local order: "+why+". Your agents on a local model finish their turn and move to their next model, and new picks skip local models until it is done; nothing to do.")
		}
	}
}

// orderWaiters tells an agent on a GPU hold's waiting list when its run no longer has to give way (the run before it
// stopped using the engines) and takes it off the list, and drops the ones that stopped or waited past the claim window.
func (d *Daemon) orderWaiters(ctx context.Context, r store.Reader, snap *orderSnap) {
	waiters, err := r.LocalHoldWaiters()
	if err != nil || len(waiters) == 0 {
		return
	}
	now := d.now()
	for id, since := range waiters {
		a, err := r.GetAgent(id)
		drop := err != nil || stopped(a) || now.Sub(since) > patientActiveWindow
		free := !drop && snap != nil && snap.yields(a.RunId) == ""
		if holds, _ := r.ActiveLocalHolds(""); free && len(holds) > 0 {
			free = false // a hold still lasts: its end tells this agent
		}
		if !drop && !free {
			continue
		}
		var msg *v1.Message
		_ = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
			if err := tx.DropLocalHoldWaiter(id); err != nil {
				return err
			}
			if free {
				msg, err = tellTx(tx, a, "[mesh] local engines: it is your run's turn in `local.order`; ask for the GPU hold again (`mesh local-hold`).")
			}
			return err
		})
		if msg != nil {
			d.ringMsg(msg)
		}
	}
}
