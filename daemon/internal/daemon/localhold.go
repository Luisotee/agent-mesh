package daemon

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// GPU holds (`mesh local-hold`, README "GPU holds"): a program that needs the GPU a local engine uses holds the
// engine. Once no turn and no one-shot call is in flight on it, the engine is treated as turned off (as `local.off`
// does, without touching that setting): stopped with its `stop` command, never started by a pick or a doorbell, its
// models skipped with the holder named. Every hold is bound to a process on this host and ends within one probe of
// that process exiting, when its agent stops, or at its TTL; a holder alive but with the GPU idle under it is
// reported, never released by the daemon. When a hold ends, the agents that waited and the roots of the runs with
// agents on the engine are told it is free, and the user too when the holder died or the TTL ran out.

const (
	localHoldDefaultTTL = 12 * time.Hour
	localHoldMaxTTL     = 24 * time.Hour
	localHoldDefaultWay = 30 * time.Minute
	localHoldPoll       = 2 * time.Second
	localHoldKeep       = 7 * 24 * time.Hour
	// localHoldProjWindow is how long a refused project's claim outlives its last ask: the CLI asks every 30 s, so a
	// device that stopped asking stops claiming within three polls.
	localHoldProjWindow = 90 * time.Second
)

// localHoldRT is what the daemon keeps of the holds in memory: the engines a hold waits to drain (no new pick or call
// goes to them meanwhile), the GPU's last reading and each hold's quiet stretch.
type localHoldRT struct {
	mu       sync.Mutex
	draining map[string]string    // engine → the holder line of the hold that waits for it
	drainRun map[string]string    // engine → the claim key of that hold's holder: a run id, or projectClaim+project (`local.order` counts it)
	projWait map[string]time.Time // project → when a device hold naming it was last refused for its place in the order
	gpu      int                  // the GPU's use at the last reading, percent; -1 unread
	gpuAt    time.Time
	quiet    map[string]time.Time // hold id → since when the GPU has been quiet under it
	loud     map[string]int       // hold id → readings in a row at or over the threshold (two end a quiet stretch)
	alerted  map[string]bool      // hold id → its quiet stretch was told
}

// localHoldDraining is the holder line of a hold waiting for an engine's turns and calls to end ("" when none).
func (d *Daemon) localHoldDraining(engine string) string {
	h := &d.rt.localHold
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.draining[engine]
}

// holdDrainRuns are the runs whose hold request waits for an engine to drain.
func (d *Daemon) holdDrainRuns() []string {
	h := &d.rt.localHold
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, run := range h.drainRun {
		if run != "" {
			out = append(out, run)
		}
	}
	return out
}

// projectYields says why a device hold naming a project must wait for its turn in `local.order` ("" when it need not).
func (d *Daemon) projectYields(r store.Reader, project string) string {
	snap := d.readOrder(r)
	if snap == nil {
		return ""
	}
	return snap.yieldsRank(d.projectRank(r, d.localOrder(r), project))
}

// holdProjectWaits are the projects whose device hold asked within `localHoldProjWindow` and was refused for its place
// in the order: a claim like a waiting agent's, so the runs after it yield while it waits to retry.
func (d *Daemon) holdProjectWaits() []string {
	h := &d.rt.localHold
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for p, at := range h.projWait {
		if d.now().Sub(at) > localHoldProjWindow {
			delete(h.projWait, p)
			continue
		}
		out = append(out, p)
	}
	return out
}

// holdAbout is the line every refusal, `mesh brief` and `--check` show for a hold.
func (d *Daemon) holdAbout(h store.LocalHold) string {
	verb := "held by"
	if h.KeepRunning {
		verb = "reserved by"
	}
	s := fmt.Sprintf("%s %s %s (hold %s)", h.Engine, verb, h.Holder, h.ID) // never the holder's `why`: other runs read this line
	s += " since " + h.Since.Local().Format("15:04")
	if h.PID > 0 {
		state := "alive"
		if !proc.Same(h.PID, h.PIDStart) {
			state = "gone"
		}
		s += fmt.Sprintf(", process %d %s", h.PID, state)
	}
	lh := &d.rt.localHold
	lh.mu.Lock()
	gpu, gpuAt, quiet := lh.gpu, lh.gpuAt, lh.quiet[h.ID]
	lh.mu.Unlock()
	if gpu >= 0 && !gpuAt.IsZero() {
		s += fmt.Sprintf(", GPU %d%%", gpu)
		if !quiet.IsZero() {
			s += fmt.Sprintf(" for %d min", int(d.now().Sub(quiet).Minutes()))
		}
	}
	s += " (`mesh local-release --hold " + h.ID + "` ends it)"
	return s
}

// heldEngines is each engine with an active hold and its first hold's line, for syncLocal. A reservation
// (KeepRunning) is no GPU hold: it keeps the engine running (reservedEngines).
func (d *Daemon) heldEngines(r store.Reader) map[string]string {
	holds, err := r.ActiveLocalHolds("")
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for _, h := range holds {
		if h.KeepRunning {
			continue
		}
		for _, e := range append([]string{h.Engine}, h.Peers...) {
			if _, ok := out[e]; !ok {
				out[e] = d.holdAbout(h)
			}
		}
	}
	return out
}

// reservedEngines is each engine with an active reservation (a keep-running hold) and its line: the owner may use
// it, everyone else is kept off it.
func (d *Daemon) reservedEngines(r store.Reader) map[string]string {
	holds, err := r.ActiveLocalHolds("")
	if err != nil {
		return nil
	}
	now := d.now()
	out := map[string]string{}
	for _, h := range holds {
		if !h.KeepRunning || !now.Before(h.Until) {
			continue
		}
		if _, ok := out[h.Engine]; !ok {
			out[h.Engine] = d.holdAbout(h)
		}
	}
	return out
}

// localReservedFor is why a run's picks skip the local engines now: one is reserved (a keep-running hold) for
// another run or project. Empty when none, or when it is the caller's own.
func (d *Daemon) localReservedFor(r store.Reader, runID, repo string) string {
	holds, err := r.ActiveLocalHolds("")
	if err != nil {
		return ""
	}
	now := d.now()
	for _, h := range holds {
		if !h.KeepRunning || !now.Before(h.Until) {
			continue
		}
		if h.RunID == "" && h.Project == "" {
			continue // the user's own hold: never yields, as in `local.order`
		}
		if runID != "" && h.RunID == runID {
			continue
		}
		if h.Project != "" {
			// The caller's repo when it has one, else its run's (a pick that knows only its run), matched
			// as `local.order` matches a project entry: a path, a folder name or a super project.
			dir := repo
			if dir == "" {
				dir = d.runRepo(r, runID)
			}
			if dir != "" && d.orderMatches(r, h.Project, "", orderRepoOf(dir)) {
				continue
			}
		}
		return fmt.Sprintf("engine %s is reserved: %s until %s", h.Engine, h.Holder, holdWhen(h.Until, d.now()))
	}
	return ""
}

// runRepo is a run's root repo, its main checkout ("" when unknown or no run): for matching a project entry
// to a pick that knows only its run.
func (d *Daemon) runRepo(r store.Reader, runID string) string {
	if runID == "" {
		return ""
	}
	agents, err := r.ListAgents(runID)
	if err != nil {
		return ""
	}
	for _, a := range agents {
		if a.Role == v1.AgentRole_AGENT_ROLE_ROOT && a.RemoteId == "" {
			return orderRepoOf(a.Repo)
		}
	}
	return ""
}

// localKeptOff is why a run's picks skip the local models now, from any reason: the project's own choice
// (`local.skip`), another run's reservation, or a run before it in `local.order` using the engines.
func (d *Daemon) localKeptOff(r store.Reader, runID, repo string) string {
	if why := d.localSkipped(r, runID, repo); why != "" {
		return why
	}
	if why := d.localReservedFor(r, runID, repo); why != "" {
		return why
	}
	return d.localKeptFor(r, runID)
}

// localSkipped is why a run's picks take no local model: its run, project or group is in `local.skip` (the user's
// or a lead's choice to stay off the local engines).
func (d *Daemon) localSkipped(r store.Reader, runID, repo string) string {
	if repo == "" {
		repo = d.runRepo(r, runID)
	}
	entries, err := d.settingStrings(r, "local.skip")
	if err != nil || len(entries) == 0 {
		return ""
	}
	for _, e := range entries {
		if d.orderMatches(r, e, runID, repo) {
			return fmt.Sprintf("local engines are turned off for %s (`local.skip`)", e)
		}
	}
	return ""
}

// heldEnginesUntil is the latest end of the active GPU holds of each engine (localhold.go's holds, the ones heldEngines
// names): the time a patient pick may wait for before the engine can come back.
func (d *Daemon) heldEnginesUntil(r store.Reader) map[string]time.Time {
	holds, err := r.ActiveLocalHolds("")
	if err != nil {
		return nil
	}
	out := map[string]time.Time{}
	for _, h := range holds {
		if h.KeepRunning {
			continue // a reservation keeps the engine running; it is no wait for a slot to end
		}
		for _, e := range append([]string{h.Engine}, h.Peers...) {
			if h.Until.After(out[e]) {
				out[e] = h.Until
			}
		}
	}
	return out
}

// localEngineActivity counts the turns in flight and the idle agents on an engine.
func (d *Daemon) localEngineActivity(r store.Reader, v localView) (turns, idle int, roots map[string]bool) {
	roots = map[string]bool{}
	agents, err := r.ListAgents("")
	if err != nil {
		return 0, 0, roots
	}
	for _, a := range agents {
		if stopped(a) || !d.isLocal(a.Kind, a.Model) {
			continue
		}
		if !d.servedBy(a.Kind, a.Model, v) {
			continue
		}
		roots[a.RunId] = true
		if localTurnInFlight(a) {
			turns++
		} else {
			idle++
		}
	}
	return turns, idle, roots
}

// holdProto is a hold for the API.
func (d *Daemon) holdProto(h store.LocalHold) *v1.LocalHold {
	out := &v1.LocalHold{Id: h.ID, Engine: h.Engine, Why: h.Why, Holder: h.Holder, HolderAgentId: h.AgentID, RunId: h.RunID, Project: h.Project,
		Pid: int32(h.PID), Command: h.Command, Since: timestamppb.New(h.Since), Until: timestamppb.New(h.Until), //nolint:gosec // G115: a pid fits an int32
		KeepRunning: h.KeepRunning,
		EndReason:   h.EndReason, About: d.holdAbout(h), GpuPercent: -1}
	if !h.EndedAt.IsZero() {
		out.EndedAt = timestamppb.New(h.EndedAt)
		out.About = fmt.Sprintf("%s held by %s ended %s (%s)", h.Engine, h.Holder, h.EndedAt.Local().Format("15:04"), h.EndReason)
	}
	lh := &d.rt.localHold
	lh.mu.Lock()
	if !lh.gpuAt.IsZero() {
		out.GpuPercent = int32(lh.gpu) //nolint:gosec // G115: a percent
	}
	if q := lh.quiet[h.ID]; !q.IsZero() {
		out.QuietSince = timestamppb.New(q)
	}
	lh.mu.Unlock()
	return out
}

// localHoldInfo fills an engine's activity and holds into its API view.
func (d *Daemon) localHoldInfo(r store.Reader, v localView, le *v1.LocalEngine) {
	turns, idle, _ := d.localEngineActivity(r, v)
	le.TurnsInFlight, le.IdleAgents, le.CallsInFlight = int32(turns), int32(idle), int32(d.localCalls(v.name)) //nolint:gosec // G115: small counts
	holds, _ := r.ActiveLocalHolds(v.name)
	for _, h := range holds {
		le.Holds = append(le.Holds, d.holdProto(h))
	}
}

// engineView is one engine's view by name.
func (d *Daemon) engineView(name string) (localView, bool) {
	for _, v := range d.localViews() {
		if v.name == name {
			return v, true
		}
	}
	return localView{}, false
}

// engineInfo is one engine's API view (localEnginesInfoAll's entry).
func (d *Daemon) engineInfo(ctx context.Context, name string) *v1.LocalEngine {
	agent := false
	if a := auth.ActorFrom(ctx); a == nil || IsAgent(a.Class) {
		agent = true
	}
	for _, le := range d.localEnginesInfoAll(ctx) {
		if le.Name == name {
			if agent {
				le.Url = "" // an agent is never told a server address
			}
			return le
		}
	}
	return &v1.LocalEngine{Name: name}
}

// HoldLocalEngine is `mesh local-hold` (and its `--check`).
func (d *Daemon) HoldLocalEngine(ctx context.Context, req *connect.Request[v1.HoldLocalEngineRequest]) (*connect.Response[v1.HoldLocalEngineResponse], error) {
	m := req.Msg
	actor := auth.ActorFrom(ctx)
	if actor == nil {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("no actor"))
	}
	name := strings.TrimSpace(m.Engine)
	r := d.store.Read(ctx)
	specs := map[string]settings.LocalEngine{}
	if v, err := d.Setting(r, "local.engines"); err == nil {
		specs = settings.ParseLocalEngines(v)
	}
	if _, ok := specs[name]; !ok {
		var names []string
		for n := range specs {
			names = append(names, n)
		}
		sort.Strings(names)
		return nil, invalid("engine %q: not in `local.engines` (%s)", name, strings.Join(names, ", "))
	}
	project := strings.TrimSpace(m.Project)
	if project != "" && IsAgent(actor.Class) {
		return nil, invalid("--project is for the user's own programs (the device token): an agent's hold is ranked by its run")
	}
	if m.Check {
		var note string
		switch {
		case IsAgent(actor.Class):
			if why := d.readOrder(r).yields(actor.RunId); why != "" {
				note = "a hold is refused to this run now: " + why
			}
		case project != "":
			if why := d.projectYields(r, project); why != "" {
				note = "a hold is refused to project " + project + " now: " + why
			}
		}
		if m.TellMe {
			if err := d.addHoldWaiter(ctx, actor, name); err != nil {
				return nil, err
			}
		}
		return connect.NewResponse(&v1.HoldLocalEngineResponse{Engine: d.engineInfo(ctx, name), Note: note}), nil
	}
	if id := strings.TrimSpace(m.Renew); id != "" {
		return d.renewLocalHold(ctx, actor, m, id)
	}
	if m.Pid <= 0 && !m.KeepRunning {
		return nil, invalid("bind the hold to a process: run the job through it (`mesh local-hold --engine %s --why … -- <command>`) "+
			"or give a long-lived program's own pid (`--pid <pid>`); the hold ends when that process exits", name)
	}
	start := m.PidStart
	if !m.KeepRunning { // a reservation has no process: its owner's use of the engine is no holder
		if start == 0 {
			t, err := proc.StartTicks(int(m.Pid))
			if err != nil {
				return nil, invalid("process %d is not running on this host (a hold must name a process of the daemon's own host)", m.Pid)
			}
			start = t
		}
		if !proc.Same(int(m.Pid), start) {
			return nil, invalid("process %d is not running on this host (or is another process now)", m.Pid)
		}
	}
	ttl := localHoldDefaultTTL
	if m.TtlSeconds > 0 {
		ttl = min(time.Duration(m.TtlSeconds)*time.Second, localHoldMaxTTL)
	}
	holder, agentID, runID := "device", "", ""
	if IsAgent(actor.Class) {
		holder, agentID, runID = actor.Name+" (run "+actor.RunId+")", actor.Id, actor.RunId
	} else if project != "" {
		holder = "device (project " + project + ")"
	}
	now := d.now()
	h := store.LocalHold{ID: ids.New("lh", 8), Engine: name, Why: holdWhy(m.Why), ActorID: actor.Id, AgentID: agentID,
		Holder: holder, RunID: runID, Project: project, PID: int(m.Pid), PIDStart: start, Command: lastChars(strings.TrimSpace(m.Command), 300),
		Since: now, Until: now.Add(ttl), KeepRunning: m.KeepRunning}
	if m.KeepRunning {
		h.PID, h.PIDStart, h.Command = 0, 0, "" // no process: the owner's use is no holder, and the TTL ends it
	}
	// `local.order`: a run that comes after the one using the engines waits its turn, without draining anything.
	if runID != "" {
		if why := d.readOrder(r).yields(runID); why != "" {
			if err := d.addHoldWaiter(ctx, actor, name); err != nil {
				return nil, err
			}
			note := "not held: " + why + "; ask again (you are told when it is your turn, or when the hold ends)"
			return connect.NewResponse(&v1.HoldLocalEngineResponse{Engine: d.engineInfo(ctx, name), Note: note}), nil
		}
	}
	if project != "" {
		if why := d.projectYields(r, project); why != "" {
			lh := &d.rt.localHold // the retry is the device's inbox: until it stops asking, the project's place in the order is claimed
			lh.mu.Lock()
			if lh.projWait == nil {
				lh.projWait = map[string]time.Time{}
			}
			lh.projWait[project] = d.now()
			lh.mu.Unlock()
			note := "not held: " + why + "; ask again (a device has no inbox: `mesh local-hold --project` retries by itself until --wait)"
			return connect.NewResponse(&v1.HoldLocalEngineResponse{Engine: d.engineInfo(ctx, name), Note: note, Queued: true}), nil
		}
	}
	if m.KeepRunning {
		return d.reserveLocalEngine(ctx, r, actor, m, name, h)
	}
	// Drain: no new pick or call goes to the engine or any peer sharing its GPU while the hold waits for turns and calls in flight.
	views := d.localViews()
	gpus := d.cachedHostGPUs(ctx, views)
	targets := []string{name}
	for _, p := range poolPeers(name, views, gpus) {
		targets, h.Peers = append(targets, p.name), append(h.Peers, p.name)
	}
	// Holding this engine stops the ones on its GPU too: never one that is reserved for somebody else.
	if holds, err := r.ActiveLocalHolds(""); err == nil {
		for _, o := range holds {
			if o.KeepRunning && now.Before(o.Until) && slices.Contains(h.Peers, o.Engine) && !sameHoldOwner(h, o) {
				return nil, connect.NewError(connect.CodeAlreadyExists, fmt.Errorf("%s shares its GPU with %s, which is reserved: %s", name, o.Engine, d.holdAbout(o)))
			}
		}
	}
	about := d.holdAbout(h)
	lh := &d.rt.localHold
	lh.mu.Lock()
	if lh.draining == nil {
		lh.draining = map[string]string{}
	}
	for _, t := range targets {
		if cur := lh.draining[t]; cur != "" {
			lh.mu.Unlock()
			return nil, connect.NewError(connect.CodeAlreadyExists, fmt.Errorf("another hold waits for %s already: %s", t, cur))
		}
	}
	if lh.drainRun == nil {
		lh.drainRun = map[string]string{}
	}
	for _, t := range targets {
		lh.draining[t] = "a GPU hold waits for its turns to end: " + about
		switch {
		case runID != "":
			lh.drainRun[t] = runID
		case project != "":
			lh.drainRun[t] = projectClaim + project
		}
	}
	if project != "" {
		delete(lh.projWait, project) // its turn came: the drain is its claim now
	}
	lh.mu.Unlock()
	defer func() {
		lh.mu.Lock()
		for _, t := range targets {
			delete(lh.draining, t)
			delete(lh.drainRun, t)
		}
		lh.mu.Unlock()
	}()
	wait := localHoldDefaultWay
	if m.WaitSeconds > 0 {
		wait = time.Duration(m.WaitSeconds) * time.Second
	} else if m.WaitSeconds < 0 {
		wait = 0
	}
	deadline := now.Add(wait)
	for {
		rNow := d.store.Read(ctx)
		turns, calls := 0, 0
		for _, t := range targets {
			if v, ok := d.engineView(t); ok {
				tr, _, _ := d.localEngineActivity(rNow, v)
				turns += tr
			}
			calls += d.localCalls(t)
		}
		if turns == 0 && calls == 0 {
			break
		}
		if !d.now().Before(deadline) || !proc.Same(h.PID, h.PIDStart) {
			if err := d.addHoldWaiter(ctx, actor, name); err != nil {
				return nil, err
			}
			note := fmt.Sprintf("not held: %d turn(s) and %d one-shot call(s) are still in flight on %s; ask again (you are told when it is free)", turns, calls, strings.Join(targets, "/"))
			return connect.NewResponse(&v1.HoldLocalEngineResponse{Engine: d.engineInfo(ctx, name), Note: note}), nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(localHoldPoll):
		}
	}
	out := &v1.HoldLocalEngineResponse{Granted: true}
	replayed, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceHoldLocalEngineProcedure, out, func(tx *store.Tx) error {
		if err := tx.PutLocalHold(h); err != nil {
			return err
		}
		out.Hold = d.holdProto(h)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if replayed { // a retry of a hold already granted: that hold stands, nothing more to stop
		out.Engine = d.engineInfo(ctx, name)
		return connect.NewResponse(out), nil
	}
	// Off now, as the next sync will have it (so it sees no change to act on): stopped at once, and the answer waits for
	// every GPU-pool engine's stop.
	d.rt.local.mu.Lock()
	if d.rt.local.off == nil {
		d.rt.local.off = map[string]bool{}
	}
	if d.rt.local.held == nil {
		d.rt.local.held = map[string]string{}
	}
	if d.rt.local.heldUntil == nil {
		d.rt.local.heldUntil = map[string]time.Time{}
	}
	for _, t := range targets {
		offBySetting := d.rt.local.off[t] && d.rt.local.held[t] == "" // turned off in `local.off` before this hold
		d.rt.local.off[t], d.rt.local.held[t] = true, about
		if !offBySetting && h.Until.After(d.rt.local.heldUntil[t]) {
			d.rt.local.heldUntil[t] = h.Until // waited for at once, before the next sync (localWaitable)
		}
	}
	d.rt.local.mu.Unlock()
	var dones []chan struct{}
	var noStop []string
	for _, t := range targets {
		if len(specs[t].Stop) == 0 {
			if t == name {
				noStop = append(noStop, t)
			} else if v, ok := d.engineView(t); ok && (v.up || v.loading) {
				noStop = append(noStop, t)
			}
			continue
		}
		d.stopEngine(t, "held: "+about, 0)
		d.rt.local.mu.Lock()
		if e := d.rt.local.engines[t]; e != nil && e.stopDone != nil {
			dones = append(dones, e.stopDone)
		}
		d.rt.local.mu.Unlock()
	}
	stopDeadline := time.After(localCmdTimeout)
	for _, done := range dones {
		select {
		case <-done:
		case <-stopDeadline:
			out.Note = "the stop command still runs"
		case <-ctx.Done():
		}
	}
	if len(noStop) > 0 {
		out.Note = "held, but " + strings.Join(noStop, ", ") + " has no `stop` command: it still runs and holds its memory; stop it yourself"
	}
	out.Engine = d.engineInfo(ctx, name)
	return connect.NewResponse(out), nil
}

// sameHoldOwner reports whether two holds are one owner's: the same actor, run or (for devices) project.
func sameHoldOwner(a, b store.LocalHold) bool {
	return a.ActorID == b.ActorID || a.RunID != "" && a.RunID == b.RunID ||
		a.RunID == "" && b.RunID == "" && a.Project != "" && a.Project == b.Project
}

// reserveLocalEngine takes a keep-running hold: a reservation (the engine keeps serving its owner, everyone else
// is kept off it as under a hold). One owner at a time: another's active reservation is refused, the same
// owner's is extended. It ends at its TTL, by its owner's release, or by the user's.
func (d *Daemon) reserveLocalEngine(ctx context.Context, r store.Reader, actor *v1.Actor, m *v1.HoldLocalEngineRequest, name string, h store.LocalHold) (*connect.Response[v1.HoldLocalEngineResponse], error) {
	now := d.now()
	if holds, err := r.ActiveLocalHolds(name); err == nil {
		for _, o := range holds {
			if !o.KeepRunning || !now.Before(o.Until) {
				continue
			}
			if !sameHoldOwner(h, o) {
				return nil, connect.NewError(connect.CodeAlreadyExists, fmt.Errorf("%s is reserved already: %s", name, d.holdAbout(o)))
			}
			h.ID, h.Since = o.ID, o.Since // the same owner asks again: extend it
		}
	}
	out := &v1.HoldLocalEngineResponse{Granted: true}
	replayed, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceHoldLocalEngineProcedure, out, func(tx *store.Tx) error {
		if err := tx.PutLocalHold(h); err != nil {
			return err
		}
		out.Hold = d.holdProto(h)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !replayed {
		line := d.holdAbout(h)
		d.rt.local.mu.Lock()
		if d.rt.local.reserved == nil {
			d.rt.local.reserved = map[string]string{}
		}
		d.rt.local.reserved[name] = line
		if e := d.rt.local.engines[name]; e != nil {
			e.failed, e.restarted = time.Time{}, false // asked for by name: a start is tried now, whatever the last one did
		}
		d.rt.local.mu.Unlock()
		if v, ok := d.engineView(name); ok && !v.up && v.canWake(now) {
			d.startWake(name) // it keeps running, so it runs: one that sleeps is started, and the probe keeps it up
		}
		d.pokeLocal()
	}
	out.Note = fmt.Sprintf("reserved for %s until %s: everyone else is kept off it", h.Holder, holdWhen(h.Until, now))
	if v, ok := d.engineView(name); ok {
		switch st, text := v.state(d.now()); st {
		case v1.LocalEngineState_LOCAL_ENGINE_STATE_UP:
			out.Note += ", and it stays running"
		case v1.LocalEngineState_LOCAL_ENGINE_STATE_STARTING:
			out.Note += ", and it stays running once it is up; work on its models waits for the load"
		default:
			out.Note += ", but it is NOT running: " + text
		}
	}
	out.Engine = d.engineInfo(ctx, name)
	return connect.NewResponse(out), nil
}

// renewLocalHold starts a hold's TTL again (its holder's call).
func (d *Daemon) renewLocalHold(ctx context.Context, actor *v1.Actor, m *v1.HoldLocalEngineRequest, id string) (*connect.Response[v1.HoldLocalEngineResponse], error) {
	ttl := localHoldDefaultTTL
	if m.TtlSeconds > 0 {
		ttl = min(time.Duration(m.TtlSeconds)*time.Second, localHoldMaxTTL)
	}
	out := &v1.HoldLocalEngineResponse{Granted: true}
	_, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceHoldLocalEngineProcedure, out, func(tx *store.Tx) error {
		h, err := tx.LocalHold(id)
		if err != nil {
			return notFound("no hold %q", id)
		}
		if !h.Active() {
			return invalid("hold %s ended (%s): take a new one", id, h.EndReason)
		}
		if h.ActorID != actor.Id {
			return denied("hold %s is %s's: only its holder renews it", id, h.Holder)
		}
		h.Until = tx.Now().Add(ttl)
		if err := tx.PutLocalHold(h); err != nil {
			return err
		}
		out.Hold = d.holdProto(h)
		return nil
	})
	if err != nil {
		return nil, err
	}
	out.Engine = d.engineInfo(ctx, out.Hold.GetEngine())
	return connect.NewResponse(out), nil
}

// addHoldWaiter records an agent to tell once the engine is free (a device is the user: the apps show the engine).
func (d *Daemon) addHoldWaiter(ctx context.Context, actor *v1.Actor, engine string) error {
	if !IsAgent(actor.Class) {
		return nil
	}
	return d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error { return tx.AddLocalHoldWaiter(engine, actor.Id, tx.Now()) })
}

// ReleaseLocalEngine is `mesh local-release`.
func (d *Daemon) ReleaseLocalEngine(ctx context.Context, req *connect.Request[v1.ReleaseLocalEngineRequest]) (*connect.Response[v1.ReleaseLocalEngineResponse], error) {
	m := req.Msg
	actor := auth.ActorFrom(ctx)
	if actor == nil {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("no actor"))
	}
	id := strings.TrimSpace(m.Hold)
	h, err := d.store.Read(ctx).LocalHold(id)
	if err != nil {
		return nil, notFound("no hold %q", id)
	}
	if !h.Active() {
		return connect.NewResponse(&v1.ReleaseLocalEngineResponse{Hold: d.holdProto(h)}), nil
	}
	reason := "released"
	if actor.Id != h.ActorID {
		// A reservation has no process: it is not gone, so only its owner, its run's lead or the user ends it.
		holderGone := !h.KeepRunning && h.PID > 0 && !proc.Same(h.PID, h.PIDStart)
		switch {
		case actor.Class == v1.ActorClass_ACTOR_CLASS_DEVICE:
			reason = "released by the user"
		case actor.Class == v1.ActorClass_ACTOR_CLASS_ROOT && (actor.RunId == h.RunID || holderGone):
			reason = "released by " + actor.Name
		default:
			return nil, denied("hold %s is %s's: its holder, its run's lead, the user, or any lead once its process is gone ends it", id, h.Holder)
		}
	}
	told, err := d.endLocalHold(ctx, h, reason, false)
	if err != nil {
		return nil, err
	}
	h, _ = d.store.Read(ctx).LocalHold(id)
	return connect.NewResponse(&v1.ReleaseLocalEngineResponse{Hold: d.holdProto(h), Told: int32(told)}), nil //nolint:gosec // G115: a small count
}

// endLocalHold ends a hold and, once its engine has no other hold, tells who waited that it is free; abnormal (the
// holder died, its agent stopped, the TTL ran out) also tells the holder's parent and the user. It returns how many
// agents were told.
func (d *Daemon) endLocalHold(ctx context.Context, h store.LocalHold, reason string, abnormal bool) (int, error) {
	var ended bool
	if err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		var err error
		ended, err = tx.EndLocalHold(h.ID, reason, tx.Now())
		return err
	}); err != nil || !ended {
		return 0, err
	}
	lh := &d.rt.localHold
	lh.mu.Lock()
	delete(lh.quiet, h.ID)
	delete(lh.loud, h.ID)
	delete(lh.alerted, h.ID)
	lh.mu.Unlock()
	d.log.Info("a GPU hold ended", "engine", h.Engine, "hold", h.ID, "holder", h.Holder, "reason", reason)
	r := d.store.Read(ctx)
	if rest, _ := r.ActiveLocalHolds(h.Engine); len(rest) > 0 {
		return 0, nil // still held by another: the last one's end tells them
	}
	d.pokeLocal()                                                                                 // the probe sees it turned on and delivers the doorbells that waited (deliverLocal)
	text := fmt.Sprintf("[mesh] local engine %s is free: the GPU hold by %s", h.Engine, h.Holder) // no `why`: other runs read it
	text += " ended (" + reason + "). Spawns and picks may use it again; it starts when work needs it."
	targets := map[string]bool{}
	again := map[string]string{} // waiter → why it must still wait (`local.order`)
	var told []*v1.Message
	err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		waiters, err := tx.TakeLocalHoldWaiters(h.Engine)
		if err != nil {
			return err
		}
		snap := d.readOrder(tx.Reader) // not the cached one: it may still show the hold that just ended
		// The waiters' own claims went with the take: the best-ranked waiter's run is free to ask, the ones below it wait on.
		runOf, best := map[string]string{}, ""
		for _, id := range waiters {
			targets[id] = true
			if w, err := tx.GetAgent(id); err == nil {
				runOf[id] = w.RunId
				if best == "" || snap.below(best, w.RunId) {
					best = w.RunId
				}
			}
		}
		for id, run := range runOf {
			switch {
			case snap.yields(run) != "":
				again[id] = snap.yields(run)
			case snap.below(run, best):
				again[id] = fmt.Sprintf("the engines are kept for run %s, which comes first in `local.order`", best)
			}
		}
		for _, e := range append([]string{h.Engine}, h.Peers...) {
			v, ok := d.engineView(e)
			if !ok {
				continue
			}
			_, _, runs := d.localEngineActivity(tx.Reader, v)
			for run := range runs {
				if root, err := d.runRoot(tx.Reader, run); err == nil && !stopped(root) {
					targets[root.Id] = true
				}
			}
		}
		if abnormal && h.AgentID != "" {
			if a, err := tx.GetAgent(h.AgentID); err == nil && a.ParentId != "" {
				targets[a.ParentId] = true
			}
		}
		for id := range targets {
			a, err := tx.GetAgent(id)
			if err != nil || stopped(a) {
				continue
			}
			body := text
			if why, wait := again[id]; wait {
				body = fmt.Sprintf("[mesh] local engine %s: the GPU hold by %s ended, but %s: you stay on the waiting list and are told when it is your turn.", h.Engine, h.Holder, why)
				if err := tx.AddLocalHoldWaiter(h.Engine, id, tx.Now()); err != nil {
					return err
				}
			}
			msg, err := tellTx(tx, a, body)
			if err != nil {
				return err
			}
			told = append(told, msg)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	for _, msg := range told {
		d.ringMsg(msg)
	}
	if abnormal {
		d.announceLocal(ctx, h.Engine, notice.Notify, say.Say("The local engine {engine} is free again", h.Engine),
			say.Say("The GPU hold by {holder} ended: {reason}. {count} waiting agent(s) were told.", h.Holder, reason, len(told)))
	}
	return len(told), nil
}

// localHoldPass runs with every local probe: a hold whose process exited, whose agent stopped or whose TTL ran out
// ends; a granted hold over a GPU that has been quiet for `local.hold.quiet_minutes` is reported once per quiet
// stretch.
func (d *Daemon) localHoldPass(ctx context.Context, r store.Reader) {
	holds, err := r.ActiveLocalHolds("")
	if err != nil || len(holds) == 0 {
		return
	}
	now := d.now()
	for _, h := range holds {
		switch {
		case h.PID > 0 && !proc.Same(h.PID, h.PIDStart):
			_, _ = d.endLocalHold(ctx, h, fmt.Sprintf("holder exited: process %d ended", h.PID), true)
			continue
		case h.AgentID != "":
			if a, err := r.GetAgent(h.AgentID); err != nil || stopped(a) {
				_, _ = d.endLocalHold(ctx, h, "its agent stopped", true)
				continue
			}
		}
		if !now.Before(h.Until) {
			_, _ = d.endLocalHold(ctx, h, "its TTL ran out", true)
		}
	}
	d.localHoldQuietPass(ctx, r)
	_ = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error { return tx.PruneLocalHolds(tx.Now().Add(-localHoldKeep)) })
}

// localHoldQuietPass reads the GPU's use while a hold keeps its engine stopped, and tells the holder, its parent and
// the user once when it has been quiet for `local.hold.quiet_minutes`.
func (d *Daemon) localHoldQuietPass(ctx context.Context, r store.Reader) {
	holds, _ := r.ActiveLocalHolds("")
	if len(holds) == 0 {
		return
	}
	minutes, err := d.settingInt(r, "local.hold.quiet_minutes")
	if err != nil {
		minutes = 10
	}
	pct, err := d.settingInt(r, "local.hold.quiet_percent")
	if err != nil {
		pct = 5
	}
	gpu, ok := gpuUse(ctx)
	lh := &d.rt.localHold
	now := d.now()
	lh.mu.Lock()
	if lh.quiet == nil {
		lh.quiet, lh.loud, lh.alerted = map[string]time.Time{}, map[string]int{}, map[string]bool{}
	}
	lh.gpu, lh.gpuAt = -1, time.Time{}
	if ok {
		lh.gpu, lh.gpuAt = gpu, now
	}
	var alert []store.LocalHold
	for _, h := range holds {
		if !ok {
			delete(lh.quiet, h.ID)
			continue
		}
		if gpu >= pct {
			// One reading over it is a desktop's flicker, not the job: two in a row end the quiet stretch.
			if lh.loud[h.ID]++; lh.loud[h.ID] >= 2 {
				delete(lh.quiet, h.ID)
				delete(lh.alerted, h.ID)
			}
			continue
		}
		lh.loud[h.ID] = 0
		if lh.quiet[h.ID].IsZero() {
			lh.quiet[h.ID] = now
		}
		if minutes > 0 && !lh.alerted[h.ID] && now.Sub(lh.quiet[h.ID]) >= time.Duration(minutes)*time.Minute {
			lh.alerted[h.ID] = true
			alert = append(alert, h)
		}
	}
	lh.mu.Unlock()
	for _, h := range alert {
		d.tellQuietHold(ctx, h, gpu, minutes)
	}
}

// tellQuietHold tells a quiet hold's holder (an agent), its parent and the user, with the command that ends it.
func (d *Daemon) tellQuietHold(ctx context.Context, h store.LocalHold, gpu, minutes int) {
	text := fmt.Sprintf("[mesh] the GPU hold on %s by %s", h.Engine, h.Holder)
	if h.Why != "" {
		text += " for " + h.Why
	}
	text += fmt.Sprintf(" looks unused: the GPU has been at %d%% for %d min or more, and %s stays stopped while it lasts. "+
		"If the job is done or stuck, end it: `mesh local-release --hold %s`.", gpu, minutes, h.Engine, h.ID)
	d.log.Info("a GPU hold looks unused", "engine", h.Engine, "hold", h.ID, "holder", h.Holder, "gpu", gpu)
	var told []*v1.Message
	_ = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		if h.AgentID == "" {
			return nil
		}
		a, err := tx.GetAgent(h.AgentID)
		if err != nil {
			return nil
		}
		targets := []string{a.Id}
		if a.ParentId != "" {
			targets = append(targets, a.ParentId)
		}
		for _, id := range targets {
			to, err := tx.GetAgent(id)
			if err != nil || stopped(to) {
				continue
			}
			msg, err := tellTx(tx, to, text)
			if err != nil {
				return err
			}
			told = append(told, msg)
		}
		return nil
	})
	for _, msg := range told {
		d.ringMsg(msg)
	}
	d.announceLocal(ctx, h.Engine, notice.Notify, say.Say("A GPU hold on {engine} looks unused", h.Engine), text)
}

// gpuUse is the GPU's use now in percent (the busiest GPU), read with nvidia-smi; false when it can't be read (no
// NVIDIA tools, another vendor's GPU).
func gpuUse(ctx context.Context) (int, bool) {
	bin, err := exec.LookPath("nvidia-smi")
	if err != nil {
		return 0, false
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, bin, "--query-gpu=utilization.gpu", "--format=csv,noheader,nounits").Output() //nolint:gosec // G204: a fixed argv
	if err != nil {
		return 0, false
	}
	best, found := 0, false
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		n, err := strconv.Atoi(strings.TrimSpace(line))
		if err != nil {
			continue
		}
		if !found || n > best {
			best, found = n, true
		}
	}
	return best, found
}

// localHoldLines is `mesh brief`'s lines for the holds active now (none when there are none).
func (d *Daemon) localHoldLines(r store.Reader) []string {
	holds, err := r.ActiveLocalHolds("")
	if err != nil || len(holds) == 0 {
		return nil
	}
	out := []string{"GPU holds (a local engine kept stopped for a program; `mesh local-hold --engine <e> --check`):"}
	for _, h := range holds {
		out = append(out, "  "+d.holdAbout(h))
	}
	return out
}

// holdWhy is a holder's reason as data for the messages that quote it: one short line, no control characters, so it
// cannot pass for a `[mesh]` line or an instruction.
func holdWhy(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if len([]rune(s)) > 120 {
		s = string([]rune(s)[:120]) + "…"
	}
	return strings.ReplaceAll(s, "[mesh", "(mesh")
}
