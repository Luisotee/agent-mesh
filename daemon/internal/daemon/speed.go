package daemon

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/transcript"
)

// Urgent pace ranks the models of one fit by the time they take to finish this kind of job, measured from what
// agents already did (no test call, no extra token):
//
//   - B, the busy time of a finished task: the minutes an agent spent WORKING between a task (or its approved plan)
//     and its done, from the daemon's own events. It covers reading, thinking and tool runs and leaves out waits,
//     so it is the same measure on every CLI. Its median over the last 14 days is kept per (CLI, model, kind, level).
//   - F, how much slower or faster the model runs now: its median call time over the last 3 hours against the last
//     24, from the Claude transcripts and OpenCode's database (the CLIs whose files say when a call began).
//
// The expected time is B × F. A model with too few finished tasks has no B and takes the family order.
const (
	speedEvery      = 10 * time.Minute    // one pass: new events, new transcript bytes, the snapshot
	speedHistory    = 14 * 24 * time.Hour // how far back tasks count
	speedMinTasks   = 3                   // finished tasks a cell needs for a value of its own
	speedShrink     = 8                   // weight, in tasks, of the kind's median a cell is pulled toward
	speedSpanCap    = 3 * time.Hour       // one WORKING span counts at most this (a daemon that died while it ran)
	speedMinBusy    = 5 * time.Second     // a done sooner than this after its task measures nothing
	speedRecent     = 3 * time.Hour       // the window of "now" for F
	speedDay        = 24 * time.Hour      // the window F is compared with
	speedMinCalls   = 20                  // calls F needs in the recent window
	speedCallCap    = 10 * time.Minute    // a call longer than this is a stall, not a speed
	speedBucketStep = 1.25                // expected times within 25% of each other rank as equal
	speedReworkMin  = 5                   // finished/rework outcomes a cell needs before rework penalises its time
	speedReworkMax  = 2.0                 // cap on the rework multiplier (1 + rework rate)
)

// speedCell is what busy time is grouped by: tasks of one kind at one level on one model of one CLI.
type speedCell struct {
	cli, model string
	kind       routing.Kind
	level      string
}

type speedStat struct {
	n   int
	med float64 // minutes
}

type speedSlow struct {
	factor float64 // median call time of the last 3 h over the last 24 h, 0.5 to 4
}

// speedSnap is what picks read: built by a pass, never changed after.
type speedSnap struct {
	cells   map[speedCell]speedStat
	kinds   map[[2]string]speedStat // (kind, level) over every model; level "" is the kind alone
	rework  map[speedCell]float64   // rework multiplier (1..speedReworkMax) when outcomes >= speedReworkMin
	slow    map[string]speedSlow
	builtAt time.Time
}

// speedEst is the expected time to finish one kind of job on a model.
type speedEst struct {
	haveB    bool
	minutes  float64 // B (shrunk), before F and rework
	n        int     // finished tasks behind B
	haveF    bool
	factor   float64 // F; 1 without it
	rework   float64 // rework multiplier from redos, non-infra failures and up-switches; 1 without enough data
	loadMins float64 // cold-load minutes added when a local engine is asleep or loading
	expected float64 // minutes × factor × rework + loadMins
}

type speedSample struct {
	at   time.Time
	cell speedCell
	mins float64
}

type speedOutcome struct {
	at     time.Time
	cell   speedCell
	rework bool
}

type speedAgent struct {
	model   string
	busy    time.Duration
	since   time.Time     // WORKING since; zero while not
	redo    bool          // current task was sent with --redo: its done does not add a short speed sample
	outcome *speedOutcome // how the current task ended so far; a --redo is the same task, so it stays
}

type callPoint struct {
	end time.Time
	dur time.Duration
}

// speedState is the pass's own memory between runs (one goroutine, so no lock).
type speedState struct {
	started   bool
	seq       int64
	agents    map[string]*speedAgent
	samples   []speedSample
	outcomes  []*speedOutcome
	cursors   map[string]claude.CallCursor
	marks     map[string]transcript.Mark // of each cursor, for speed_saved.go
	fileCalls map[string]map[string][]callPoint
	claude    map[string][]callPoint
	oc        map[string][]callPoint
}

// speedCallKey is what the call times of a model are kept under. Claude's transcripts carry full ids
// ("claude-opus-5-5") where the catalog carries the alias a Claude agent launches on ("opus"), and only a route on
// the Claude CLI is what those transcripts timed: agy's "opus" is another service. OpenCode keeps its model refs.
// "" for a route whose CLI gives no call times.
func speedCallKey(cli, model string) string {
	switch {
	case cli == claude.Kind:
		l := strings.ToLower(model)
		for _, fam := range []string{"opus", "sonnet", "haiku", "fable"} {
			if strings.Contains(l, fam) {
				return "claude/" + fam
			}
		}
		return "claude/" + model
	case cli == opencode.Kind || strings.HasPrefix(cli, "opencode-"):
		return model
	}
	return ""
}

// speedLoop runs the pass every speedEvery until the daemon stops.
func (d *Daemon) speedLoop(ctx context.Context) {
	st := &speedState{agents: map[string]*speedAgent{}, cursors: map[string]claude.CallCursor{}, marks: map[string]transcript.Mark{},
		fileCalls: map[string]map[string][]callPoint{}, claude: map[string][]callPoint{}, oc: map[string][]callPoint{}}
	select {
	case <-ctx.Done():
		return
	case <-time.After(30 * time.Second): // after the boot's own reads
	}
	st.load(d.paths.SpeedCalls())
	d.pruneCostReads(d.nowTime())
	t := time.NewTicker(speedEvery)
	defer t.Stop()
	for {
		d.speedPass(ctx, st)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// speedPass reads what happened since the last pass and publishes the snapshot.
func (d *Daemon) speedPass(ctx context.Context, st *speedState) {
	now := d.nowTime()
	d.speedEvents(ctx, st, now)
	if ctx.Err() != nil {
		return
	}
	d.speedCalls(st, now)
	d.speed.Store(st.snapshot(now))
}

// speedEvents folds the events written since the last pass into the busy time of finished tasks.
func (d *Daemon) speedEvents(ctx context.Context, st *speedState, now time.Time) {
	r := d.store.Read(ctx)
	if !st.started {
		seq, err := r.SeqBefore(now.Add(-speedHistory))
		if err != nil {
			d.log.Warn("speed: find the first event of the window", "err", err)
			return
		}
		st.seq, st.started = seq, true
	}
	cat := d.catalog(r)
	for ctx.Err() == nil {
		evs, err := r.EventsAfter(st.seq, "", 2000)
		if err != nil {
			d.log.Warn("speed: read the events", "err", err)
			return
		}
		for _, ev := range evs {
			st.apply(ev, cat, func(id string) *v1.Agent {
				a, err := r.GetAgent(id)
				if err != nil {
					return nil
				}
				return a
			})
			st.seq = ev.Seq
		}
		if len(evs) < 2000 {
			break
		}
	}
	cut := now.Add(-speedHistory)
	keep := st.samples[:0]
	for _, s := range st.samples {
		if s.at.After(cut) {
			keep = append(keep, s)
		}
	}
	st.samples = keep
	keepOut := st.outcomes[:0]
	for _, o := range st.outcomes {
		if o.at.After(cut) {
			keepOut = append(keepOut, o)
		}
	}
	st.outcomes = keepOut
}

func speedCellOf(a *v1.Agent, model string) (speedCell, bool) {
	if a == nil || a.Kind == "" || model == "" {
		return speedCell{}, false
	}
	level := a.ExecTier
	if level == "" {
		level = a.Tier
	}
	return speedCell{cli: a.Kind, model: model, kind: agentCatKind(a), level: level}, true
}

// apply folds one event in. An agent spawned before the window is not followed: its model at the time is not known.
func (st *speedState) apply(ev *v1.Event, cat map[string]settings.CatalogModel, agent func(id string) *v1.Agent) {
	at := ev.Time.AsTime()
	switch p := ev.Payload.(type) {
	case *v1.Event_AgentSpawned:
		if a := p.AgentSpawned.GetAgent(); a != nil && a.Model != "" {
			st.agents[a.Id] = &speedAgent{model: a.Model}
		}
	case *v1.Event_AgentReopenRequested:
		ag := st.agents[ev.AgentId]
		ro := p.AgentReopenRequested.GetReopen()
		if ag == nil || ro == nil || ro.Model == "" || ro.Model == ag.model || ro.Why != "moved" {
			return
		}
		by := ro.GetRequestedBy().GetClass()
		if by != v1.ActorClass_ACTOR_CLASS_ROOT && by != v1.ActorClass_ACTOR_CLASS_DEVICE {
			return
		}
		if a := agent(ev.AgentId); a != nil && isWorker(a) {
			job := agentCatKind(a)
			oldLvl, oldOK := ratingOf(cat, a.Kind, ag.model, job)
			newLvl, newOK := ratingOf(cat, a.Kind, ro.Model, job)
			if oldOK && newOK && newLvl > oldLvl {
				if cell, ok := speedCellOf(a, ag.model); ok {
					st.outcomeOf(ag, cell, at).rework = true
				}
			}
		}
	case *v1.Event_AgentReopened:
		ag := st.agents[ev.AgentId]
		if ro := p.AgentReopened.GetReopen(); ag != nil && ro.GetModel() != "" && ro.Model != ag.model {
			// The model changed: the time to finish counts from here, on the model that finishes.
			ag.model = ro.Model
			ag.redo = false
			ag.restart(at)
		}
	case *v1.Event_AgentPhaseChanged:
		if ag := st.agents[ev.AgentId]; ag != nil && p.AgentPhaseChanged.To == v1.AgentPhase_AGENT_PHASE_EXECUTING {
			ag.redo = false
			ag.restart(at) // an approved plan: the build is what this model is timed on
		}
	case *v1.Event_AgentStateChanged:
		ag := st.agents[ev.AgentId]
		if ag == nil {
			return
		}
		if p.AgentStateChanged.To == v1.AgentState_AGENT_STATE_WORKING {
			if ag.since.IsZero() {
				ag.since = at
			}
		} else if p.AgentStateChanged.To != v1.AgentState_AGENT_STATE_UNKNOWN { // gone quiet, the turn goes on
			ag.close(at, false)
		}
	case *v1.Event_MessageSent:
		m := p.MessageSent.GetMessage()
		switch m.GetType() {
		case v1.MessageType_MESSAGE_TYPE_TASK:
			if ag := st.agents[m.ToId]; ag != nil {
				ag.redo = m.GetRedo()
				switch {
				case !ag.redo:
					ag.outcome = nil
				case ag.outcome != nil:
					ag.outcome.rework = true // the model whose work was sent back
				}
				ag.restart(at)
			}
		case v1.MessageType_MESSAGE_TYPE_FAILED:
			if ag := st.agents[m.GetFrom().GetId()]; ag != nil {
				if !ratingsInfraFailRE.MatchString(m.Body) {
					if a := agent(m.From.Id); a != nil && isWorker(a) {
						if cell, ok := speedCellOf(a, ag.model); ok {
							st.outcomeOf(ag, cell, at).rework = true
						}
					}
				}
				ag.redo = false
				ag.restart(at)
			}
		case v1.MessageType_MESSAGE_TYPE_DONE:
			ag := st.agents[m.GetFrom().GetId()]
			if ag == nil {
				return
			}
			ag.close(at, true)
			busy := ag.busy
			wasRedo := ag.redo
			ag.redo = false
			ag.restart(at)
			if wasRedo {
				return
			}
			cell, ok := speedCellOf(agent(m.From.Id), ag.model)
			if !ok {
				return
			}
			st.outcomeOf(ag, cell, at)
			if busy >= speedMinBusy {
				st.samples = append(st.samples, speedSample{at: at, mins: busy.Minutes(), cell: cell})
			}
		}
	}
}

// outcomeOf is the one outcome of the agent's current task on its current model, recorded when it has none: a task done,
// sent back and failed counts once.
func (st *speedState) outcomeOf(ag *speedAgent, cell speedCell, at time.Time) *speedOutcome {
	if ag.outcome == nil || ag.outcome.cell.model != cell.model {
		ag.outcome = &speedOutcome{at: at, cell: cell}
		st.outcomes = append(st.outcomes, ag.outcome)
	}
	return ag.outcome
}

// restart begins a new measured stretch at at, keeping the span in progress (it counts from now).
func (ag *speedAgent) restart(at time.Time) {
	ag.busy = 0
	if !ag.since.IsZero() {
		ag.since = at
	}
}

// close ends the WORKING span in progress at at. A done sent in the middle of a turn keeps the turn open (stay).
func (ag *speedAgent) close(at time.Time, stay bool) {
	if ag.since.IsZero() {
		return
	}
	span := at.Sub(ag.since)
	if span > speedSpanCap {
		span = speedSpanCap
	}
	if span > 0 {
		ag.busy += span
	}
	if stay {
		ag.since = at
	} else {
		ag.since = time.Time{}
	}
}

// speedCalls reads the calls of the last day that the Claude transcripts and OpenCode's databases record.
func (d *Daemon) speedCalls(st *speedState, now time.Time) {
	day := now.Add(-speedDay)
	moved := false
	if dir := d.claudeProjectsDir(); dir != "" {
		files, _ := filepath.Glob(filepath.Join(dir, "*", "*.jsonl"))
		seen := make(map[string]bool, len(files))
		for _, f := range files {
			info, err := os.Stat(f)
			if err != nil || info.ModTime().Before(day) {
				continue
			}
			seen[f] = true
			if info.Size() == st.cursors[f].Offset {
				continue // read to its end
			}
			if info.Size() < st.cursors[f].Offset {
				delete(st.fileCalls, f)
			}
			calls, cur, err := claude.CallTimes(f, st.cursors[f])
			if err != nil {
				continue
			}
			if cur != st.cursors[f] {
				moved = true
				st.cursors[f] = cur
				if mark, ok := markOf(f, cur.Offset); ok {
					st.marks[f] = mark
				} else {
					delete(st.marks, f)
				}
			}
			if len(calls) > 0 {
				if st.fileCalls[f] == nil {
					st.fileCalls[f] = map[string][]callPoint{}
				}
				for _, c := range calls {
					k := speedCallKey(claude.Kind, c.Model)
					st.fileCalls[f][k] = append(st.fileCalls[f][k], callPoint{end: c.End, dur: c.End.Sub(c.Start)})
				}
			}
		}
		for f := range st.cursors {
			if !seen[f] {
				delete(st.cursors, f)
				delete(st.marks, f)
				delete(st.fileCalls, f)
			}
		}
		for f := range st.fileCalls {
			if !seen[f] {
				delete(st.fileCalls, f)
			}
		}
	}
	oc := map[string][]callPoint{}
	for _, db := range d.opencodeDBPathsForCost() {
		for _, c := range opencode.CallTimes(db, day) {
			oc[c.Model] = append(oc[c.Model], callPoint{end: c.End, dur: c.End.Sub(c.Start)})
		}
	}
	st.oc = oc
	st.claude = map[string][]callPoint{}
	for f, byModel := range st.fileCalls {
		for k, pts := range byModel {
			keep := pts[:0]
			for _, p := range pts {
				if p.end.After(day) {
					keep = append(keep, p)
				}
			}
			if len(keep) == 0 {
				delete(byModel, k)
			} else {
				byModel[k] = keep
				st.claude[k] = append(st.claude[k], keep...)
			}
		}
		if len(byModel) == 0 {
			delete(st.fileCalls, f)
		}
	}
	if moved {
		if err := st.save(d.paths.SpeedCalls()); err != nil {
			d.log.Warn("keeping the call times read", "err", err)
		}
	}
}

func medianOf(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	sort.Float64s(v)
	if len(v)%2 == 1 {
		return v[len(v)/2]
	}
	return (v[len(v)/2-1] + v[len(v)/2]) / 2
}

func (st *speedState) snapshot(now time.Time) *speedSnap {
	snap := &speedSnap{
		cells:   map[speedCell]speedStat{},
		kinds:   map[[2]string]speedStat{},
		rework:  map[speedCell]float64{},
		slow:    map[string]speedSlow{},
		builtAt: now,
	}
	byCell := map[speedCell][]float64{}
	byKind := map[[2]string][]float64{}
	for _, s := range st.samples {
		byCell[s.cell] = append(byCell[s.cell], s.mins)
		kindOnly := s.cell
		kindOnly.level = ""
		if kindOnly != s.cell {
			byCell[kindOnly] = append(byCell[kindOnly], s.mins)
		}
		k := string(s.cell.kind)
		byKind[[2]string{k, s.cell.level}] = append(byKind[[2]string{k, s.cell.level}], s.mins)
		if s.cell.level != "" {
			byKind[[2]string{k, ""}] = append(byKind[[2]string{k, ""}], s.mins)
		}
	}
	for c, v := range byCell {
		snap.cells[c] = speedStat{n: len(v), med: medianOf(v)}
	}
	for k, v := range byKind {
		snap.kinds[k] = speedStat{n: len(v), med: medianOf(v)}
	}
	type rwCount struct{ total, reworks int }
	byRW := map[speedCell]rwCount{}
	addRW := func(c speedCell, rw bool) {
		cur := byRW[c]
		cur.total++
		if rw {
			cur.reworks++
		}
		byRW[c] = cur
	}
	for _, o := range st.outcomes {
		addRW(o.cell, o.rework)
		kindOnly := o.cell
		kindOnly.level = ""
		if kindOnly != o.cell {
			addRW(kindOnly, o.rework)
		}
	}
	for c, rc := range byRW {
		if rc.total >= speedReworkMin { // 1 for a clean cell, so it never borrows another level's
			snap.rework[c] = math.Min(speedReworkMax, 1+float64(rc.reworks)/float64(rc.total))
		}
	}
	recent := now.Add(-speedRecent)
	slowOf := func(all map[string][]callPoint) {
		for model, pts := range all {
			var r, dday []float64
			for _, p := range pts {
				if p.dur <= 0 || p.dur > speedCallCap {
					continue
				}
				dday = append(dday, p.dur.Seconds())
				if p.end.After(recent) {
					r = append(r, p.dur.Seconds())
				}
			}
			if len(r) < speedMinCalls {
				continue
			}
			if d := medianOf(dday); d > 0 {
				snap.slow[model] = speedSlow{factor: math.Min(4, math.Max(0.5, medianOf(r)/d))}
			}
		}
	}
	slowOf(st.claude)
	slowOf(st.oc)
	return snap
}

// speedEstimate is the expected time of a model for a job, from the last snapshot (none yet: no estimate).
// For an asleep or loading local engine, its cold-load penalty is added onto expected time.
func (d *Daemon) speedEstimate(cli, model string, kind routing.Kind, level string) speedEst {
	snap := d.speed.Load()
	est := speedEst{factor: 1, rework: 1}
	if snap == nil {
		return est
	}
	own, ok := snap.cells[speedCell{cli: cli, model: model, kind: kind, level: level}]
	if !ok || own.n < speedMinTasks {
		own, ok = snap.cells[speedCell{cli: cli, model: model, kind: kind}]
	}
	if ok && own.n >= speedMinTasks {
		est.haveB, est.n, est.minutes = true, own.n, own.med
		base, bok := snap.kinds[[2]string{string(kind), level}]
		if !bok || base.n < 2*speedMinTasks {
			base, bok = snap.kinds[[2]string{string(kind), ""}]
		}
		if bok && base.med > 0 {
			est.minutes = (float64(own.n)*own.med + speedShrink*base.med) / float64(own.n+speedShrink)
		}
	}
	if rw, ok := snap.rework[speedCell{cli: cli, model: model, kind: kind, level: level}]; ok {
		est.rework = rw
	} else if rw, ok := snap.rework[speedCell{cli: cli, model: model, kind: kind}]; ok {
		est.rework = rw
	}
	if k := speedCallKey(cli, model); k != "" {
		if s, ok := snap.slow[k]; ok {
			est.haveF, est.factor = true, s.factor
		}
	}
	if d.isLocal(cli, model) {
		if pen := d.localLoadPenalty(model); pen > 0 {
			est.loadMins = pen.Minutes()
		}
	}
	est.expected = est.minutes*est.factor*est.rework + est.loadMins
	return est
}

// bucket is the speed class of an expected time: classes are speedBucketStep wide, so models within 25% tie.
func (e speedEst) bucket() int {
	return int(math.Floor(math.Log(math.Max(e.expected, 0.01)) / math.Log(speedBucketStep)))
}

// text says what a pick rests on, for `mesh route` and the spawn note; fast is whether the family list would
// put the model first.
func (e speedEst) text(kind routing.Kind, fast bool) string {
	var b strings.Builder
	if e.haveB {
		fmt.Fprintf(&b, "≈ %s a %s task (%d tasks)", speedMinutes(e.minutes), kind, e.n)
	} else if fast {
		b.WriteString("no data: family order")
	} else {
		b.WriteString("no data")
	}
	if e.haveF {
		switch {
		case e.factor >= 1.15:
			fmt.Fprintf(&b, ", %.1f× slower now", e.factor)
		case e.factor <= 0.87:
			fmt.Fprintf(&b, ", %.1f× faster now", 1/e.factor)
		}
	}
	if e.rework >= 1.10 {
		fmt.Fprintf(&b, ", %.1f× rework", e.rework)
	}
	if e.loadMins > 0 {
		fmt.Fprintf(&b, ", +%s cold load", speedMinutes(e.loadMins))
	}
	return b.String()
}

func speedMinutes(m float64) string {
	switch {
	case m < 1:
		return "<1 min"
	case m < 10:
		return fmt.Sprintf("%.1f min", m)
	}
	return fmt.Sprintf("%.0f min", m)
}
