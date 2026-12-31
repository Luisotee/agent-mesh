package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// GPU pools, router-server residency, verified served-id aliases and safe swapping between local models.
//
// Two local models share a GPU either because they run on two separate engines on the same card (Basalt, llama-server)
// or because one multi-model router server (Ollama, LM Studio, llama-server router mode) swaps them in VRAM.
// A host with 0 or 1 configured local model pays no overhead: no GPU probe, no swap logic, no extra UI.

const (
	gpuCacheTTL         = 15 * time.Second
	gpuSwapSettle       = time.Second     // brief settle after a peer's stop command ends so CUDA releases VRAM
	gpuDefaultCooldown  = 2 * time.Minute // default `local.swap_cooldown` when unreadable
	gpuStopOverhead     = 5 * time.Second // assumed stop overhead added to urgent swap-time estimates
	gpuMinVRAMRecordMiB = 512             // ignore smaller deltas (desktop/DWM noise)
	gpuVRAMHeadroomMiB  = 512             // extra room required beside a peer's recorded VRAM
	gpuMinUnknownNeed   = 4096            // conservative free-VRAM threshold when the target's footprint is unmeasured
)

// gpuMem is one GPU's memory reading in MiB.
type gpuMem struct {
	index    int
	totalMiB int64
	usedMiB  int64
	freeMiB  int64
}

// readHostGPUs reads GPU VRAM on this host (NVIDIA via nvidia-smi, Linux AMD via DRM sysfs).
// Returns nil on macOS (total unified memory says nothing about what is free) or when no VRAM reader exists.
func readHostGPUs(ctx context.Context) []gpuMem {
	if goruntime.GOOS == "darwin" {
		return nil
	}
	if gpus := readNvidiaGPUs(ctx); len(gpus) > 0 {
		return gpus
	}
	if goruntime.GOOS == "linux" {
		return readLinuxDRMGPUs()
	}
	return nil
}

func readNvidiaGPUs(ctx context.Context) []gpuMem {
	bin, err := exec.LookPath("nvidia-smi")
	if err != nil {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := proc.CommandContext(cctx, bin, "--query-gpu=index,memory.total,memory.used,memory.free", "--format=csv,noheader,nounits").Output() //nolint:gosec // G204: fixed argv
	if err != nil {
		return nil
	}
	var gpus []gpuMem
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		parts := strings.Split(line, ",")
		if len(parts) < 4 {
			continue
		}
		idx, err0 := strconv.Atoi(strings.TrimSpace(parts[0]))
		tot, err1 := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
		used, err2 := strconv.ParseInt(strings.TrimSpace(parts[2]), 10, 64)
		free, err3 := strconv.ParseInt(strings.TrimSpace(parts[3]), 10, 64)
		if err0 != nil || err1 != nil || err2 != nil || err3 != nil || tot <= 0 {
			continue
		}
		gpus = append(gpus, gpuMem{index: idx, totalMiB: tot, usedMiB: used, freeMiB: free})
	}
	return gpus
}

func readLinuxDRMGPUs() []gpuMem {
	paths, err := filepath.Glob("/sys/class/drm/card*/device/mem_info_vram_total")
	if err != nil || len(paths) == 0 {
		return nil
	}
	sort.Strings(paths)
	var gpus []gpuMem
	for i, totPath := range paths {
		usedPath := filepath.Join(filepath.Dir(totPath), "mem_info_vram_used")
		tb, err1 := os.ReadFile(totPath)  //nolint:gosec // G304: fixed /sys/class/drm glob
		ub, err2 := os.ReadFile(usedPath) //nolint:gosec // G304: fixed /sys/class/drm glob
		if err1 != nil || err2 != nil {
			continue
		}
		tot, err1 := strconv.ParseInt(strings.TrimSpace(string(tb)), 10, 64)
		used, err2 := strconv.ParseInt(strings.TrimSpace(string(ub)), 10, 64)
		if err1 != nil || err2 != nil || tot <= 0 {
			continue
		}
		totMiB, usedMiB := tot/(1024*1024), used/(1024*1024)
		gpus = append(gpus, gpuMem{index: i, totalMiB: totMiB, usedMiB: usedMiB, freeMiB: max(totMiB-usedMiB, 0)})
	}
	return gpus
}

// cachedHostGPUs returns the cached host GPU memory reading, refreshing at most every gpuCacheTTL and only when 2+
// loopback engines exist on this host (zero overhead on 0–1 engine hosts).
func (d *Daemon) cachedHostGPUs(ctx context.Context, views []localView) []gpuMem {
	loopback := 0
	for _, v := range views {
		if v.spec.OnHost() {
			loopback++
		}
	}
	if loopback < 2 {
		return nil
	}
	lr := &d.rt.local
	now := d.now()
	lr.mu.Lock()
	if !lr.lastGPUsAt.IsZero() && now.Sub(lr.lastGPUsAt) < gpuCacheTTL {
		out := slices.Clone(lr.lastGPUs)
		lr.mu.Unlock()
		return out
	}
	lr.mu.Unlock()
	gpus := readHostGPUs(ctx)
	lr.mu.Lock()
	lr.lastGPUs, lr.lastGPUsAt = gpus, d.now()
	lr.mu.Unlock()
	return gpus
}

// engineHostKey identifies the machine an engine runs on: "local" for any loopback address, else its host IP.
func engineHostKey(spec settings.LocalEngine) string {
	if spec.OnHost() {
		return "local"
	}
	if u, err := url.Parse(spec.URL); err == nil && u.Hostname() != "" {
		return strings.ToLower(u.Hostname())
	}
	return spec.URL
}

// resident reports whether an engine answers with a model in memory: a server can be up with none loaded.
func (v localView) resident() bool { return v.up && (!v.hasLoadedInfo || len(v.loaded) > 0) }

// leftAlone reports whether a swap passes over a peer that is up: it holds no model, and may not be stopped.
func leftAlone(p localView) bool { return p.up && !p.resident() && !canStopForSwap(p) }

func gpuIndependent(gpu string) bool { return gpu == "none" || gpu == "independent" }

// enginesExclude reports whether two configured engines share a GPU and cannot run simultaneously.
func enginesExclude(a, b localView, gpus []gpuMem) bool {
	if a.name == b.name || engineHostKey(a.spec) != engineHostKey(b.spec) {
		return false
	}
	if gpuIndependent(a.spec.GPU) || gpuIndependent(b.spec.GPU) {
		return false
	}
	// Explicit pool names always decide: same non-empty name excludes, different names never exclude.
	if a.spec.GPU != "" || b.spec.GPU != "" {
		return a.spec.GPU != "" && a.spec.GPU == b.spec.GPU
	}
	// Learned records (forgotten when an engine's settings change).
	if slices.Contains(a.excludes, b.name) || slices.Contains(b.excludes, a.name) {
		return true
	}
	if slices.Contains(a.coexists, b.name) || slices.Contains(b.coexists, a.name) {
		return false
	}
	// Live VRAM check on this host when GPU telemetry is available.
	if a.spec.OnHost() && len(gpus) > 0 {
		if a.up != b.up && (a.resident() || b.resident()) { // a server with no model loaded leaves the card free: that says nothing
			upEng, other := a, b
			if b.up {
				upEng, other = b, a
			}
			need := int64(gpuMinUnknownNeed)
			if other.vramMiB > 0 {
				need = other.vramMiB + gpuVRAMHeadroomMiB
			} else if upEng.vramMiB > 0 {
				need = max(int64(gpuMinUnknownNeed), upEng.vramMiB/2)
			}
			for _, g := range gpus {
				if g.freeMiB >= need {
					return false
				}
			}
			return true
		}
		// Neither is up (or both are up): check recorded footprints, else single <=24 GB card heuristic.
		if a.vramMiB > 0 && b.vramMiB > 0 {
			fitSingle := false
			fitTwo := 0
			bigNeed := max(a.vramMiB, b.vramMiB) + gpuVRAMHeadroomMiB
			smallNeed := min(a.vramMiB, b.vramMiB) + gpuVRAMHeadroomMiB
			for _, g := range gpus {
				if g.totalMiB >= a.vramMiB+b.vramMiB+2048 {
					fitSingle = true
				}
				if g.totalMiB >= smallNeed {
					fitTwo++
				}
			}
			if fitSingle || (fitTwo >= 2 && slices.ContainsFunc(gpus, func(g gpuMem) bool { return g.totalMiB >= bigNeed })) {
				return false
			}
			return true
		}
		if len(gpus) == 1 && gpus[0].totalMiB <= 24576 {
			return true
		}
		if len(gpus) >= 2 {
			return false
		}
	}
	// No VRAM telemetry (macOS, LAN same-host, or no GPU tool): managed start+stop engines share unless seen up together.
	return len(a.spec.Start) > 0 && len(a.spec.Stop) > 0 && len(b.spec.Start) > 0 && len(b.spec.Stop) > 0
}

// poolPeers returns every other configured engine that shares a GPU with name.
func poolPeers(name string, views []localView, gpus []gpuMem) []localView {
	var me localView
	found := false
	for _, v := range views {
		if v.name == name {
			me, found = v, true
			break
		}
	}
	if !found {
		return nil
	}
	var peers []localView
	for _, o := range views {
		if o.name != name && enginesExclude(me, o, gpus) {
			peers = append(peers, o)
		}
	}
	return peers
}

// gpuPoolLabel is the short human-readable pool name for Hello.local_engines ("" when independent).
func gpuPoolLabel(v localView, peers []localView) string {
	if len(peers) == 0 {
		return ""
	}
	if v.spec.GPU != "" && !gpuIndependent(v.spec.GPU) {
		return v.spec.GPU
	}
	return "shared"
}

// canStopForSwap reports whether an engine may be stopped by an automatic GPU swap:
// never an engine without `stop`, and never one started outside agent-mesh by hand.
func canStopForSwap(v localView) bool {
	return len(v.spec.Stop) > 0 && v.startedByMesh
}

// swapCooldown returns `local.swap_cooldown` (default gpuDefaultCooldown).
func (d *Daemon) swapCooldown(r store.Reader) time.Duration {
	if v, err := d.Setting(r, "local.swap_cooldown"); err == nil {
		if f, ok := v.(float64); ok && f >= 0 {
			return time.Duration(f * float64(time.Second))
		}
	}
	return gpuDefaultCooldown
}

// localPreferModel returns the configured `local.prefer` id (trimmed, without `local/`), or "" for automatic.
func (d *Daemon) localPreferModel(r store.Reader) string {
	if v, err := d.Setting(r, "local.prefer"); err == nil {
		if s, ok := v.(string); ok {
			return strings.TrimPrefix(strings.TrimSpace(s), settings.LocalPrefix)
		}
	}
	return ""
}

// localActiveUsers lists what is actively using engine v right now and must never be cut off by a swap:
// agents mid-turn/starting/compacting, pending reopens, claimed doorbell seats, one-shot calls, or outside use.
func (d *Daemon) localActiveUsers(r store.Reader, v localView, except string) []string {
	var out []string
	// Seats, then doorbells, then agents: a turn that starts meanwhile moves on in that order, so one read sees it.
	d.rt.local.seatMu.Lock()
	seats := maps.Clone(d.rt.local.seats)
	d.rt.local.seatMu.Unlock()
	ringing := d.doorbellsInFlight()
	if agents, err := r.ListAgents(""); err == nil {
		for _, a := range agents {
			if a.Id == except {
				continue
			}
			if d.reopensOn(a, v) {
				out = append(out, a.Name+" (run "+a.RunId+")")
				continue
			}
			if !d.servedBy(a.Kind, a.Model, v) || stopped(a) || a.State == v1.AgentState_AGENT_STATE_LIMITED || d.courierCollecting(r, a) {
				continue
			}
			if localTurnInFlight(a) || a.PendingCompaction != nil || seats[a.Id] || ringing[a.Id] {
				out = append(out, a.Name+" (run "+a.RunId+")")
			}
		}
	}
	for _, who := range d.localCallers(v.name) {
		out = append(out, "a one-shot call of "+who)
	}
	if outsideBusy(v) > 0 {
		out = append(out, "a program outside agent-mesh")
	}
	return out
}

// outranksEngine reports whether runID is ranked in `local.order` and strictly outranks every live local agent
// currently on engine p (including when p has no live local agents left).
func (d *Daemon) outranksEngine(r store.Reader, runID string, p localView) bool {
	if runID == "" {
		return false
	}
	snap := d.orderSnapshot(r)
	if snap == nil {
		return false
	}
	rk, ok := snap.rank[runID]
	if !ok || rk >= snap.n {
		return false
	}
	agents, err := r.ListAgents("")
	if err != nil {
		return false
	}
	for _, a := range agents {
		if stopped(a) || !d.servedBy(a.Kind, a.Model, p) {
			continue
		}
		if !snap.below(a.RunId, runID) {
			return false
		}
	}
	return true
}

// poolSwapBlock reports why engine v cannot take work right now because of a peer in its GPU pool ("" when it can),
// and whether the block clears by itself (waitable for patient pace).
// When v is already UP, its pool peers are already compatible or off so it returns "", false.
func (d *Daemon) poolSwapBlock(r store.Reader, v localView, views []localView, gpus []gpuMem, except, runID string, bypassCooldown bool) (why string, waitable bool) {
	if v.up {
		return "", false
	}
	peers := poolPeers(v.name, views, gpus)
	if len(peers) == 0 {
		return "", false
	}
	lr := &d.rt.local
	lr.mu.Lock()
	swapping := lr.swapConflict(v.name, peers)
	swappedAt := maps.Clone(lr.poolSwappedAt)
	lr.mu.Unlock()
	if swapping != "" {
		return "its GPU is being switched to engine " + swapping, true
	}
	now := d.now()
	for _, p := range peers {
		if p.drain || (p.off && p.held != "") {
			return "GPU pool shared with engine " + p.name + ": " + p.held, p.heldUntil.After(now) || p.drain
		}
		if p.waking || p.loading {
			return "GPU pool shared with engine " + p.name + ", which is loading", true
		}
		if !p.up || leftAlone(p) {
			continue
		}
		if p.reserved {
			return "GPU pool shared with engine " + p.name + ", which is reserved", true
		}
		if active := d.localActiveUsers(r, p, except); len(active) > 0 {
			return fmt.Sprintf("GPU pool shared with engine %s, in use by %s", p.name, strings.Join(active, ", ")), true
		}
		if !canStopForSwap(p) {
			if len(p.spec.Stop) == 0 {
				return "GPU pool shared with engine " + p.name + " (running, and has no `stop` command)", false
			}
			return "GPU pool shared with engine " + p.name + " (started outside agent-mesh; not stopped by a swap)", false
		}
		if !bypassCooldown && !d.outranksEngine(r, runID, p) {
			if at := swappedAt[p.name]; !at.IsZero() && now.Sub(at) < d.swapCooldown(r) {
				return cooldownWhy(p.name, now.Sub(at), d.swapCooldown(r)), true
			}
		}
	}
	return "", false
}

// cooldownWhy says a shared GPU was given to `to` too recently to be taken from it (`local.swap_cooldown`).
func cooldownWhy(to string, ago, cooldown time.Duration) string {
	return fmt.Sprintf("its GPU was switched to %s %s ago (`local.swap_cooldown`: %s left)", to, roundSecs(ago), roundSecs(cooldown-ago))
}

// routerSwapBlock is poolSwapBlock's cooldown for a server that swaps its models itself (Ollama, LM Studio,
// llama-server's router): why a model it does not have loaded must wait, "" when it need not. Its turns in flight are
// protected by its slots.
func (d *Daemon) routerSwapBlock(r store.Reader, v localView, model, runID string, bypassCooldown bool) string {
	served, _, ok := d.engineServes(v, model)
	if !ok || bypassCooldown || !v.up || !v.hasLoadedInfo || len(v.loaded) == 0 || v.loaded[served] {
		return ""
	}
	lr := &d.rt.local
	lr.mu.Lock()
	at := lr.poolSwappedAt[v.name]
	lr.mu.Unlock()
	if ago, cd := d.now().Sub(at), d.swapCooldown(r); !at.IsZero() && ago < cd && !d.outranksEngine(r, runID, v) {
		return cooldownWhy("another model of engine "+v.name, ago, cd)
	}
	return ""
}

// swapWaiter is work kept off a sleeping engine by a busy one on its GPU: since when, last seen when, and its run.
type swapWaiter struct {
	since, seen time.Time
	run         string
	peers       []string
}

// swapWaiterFresh is how long a waiter counts after its last look: its doorbells are retried well within it.
const swapWaiterFresh = time.Minute

// noteSwapWaiter records that a message for an agent on engine v waits for the peers on its GPU. Not when a peer is one
// that waiting does not move (reserved, or not to be stopped).
func (d *Daemon) noteSwapWaiter(v localView, peers []localView, run string) {
	var names []string
	for _, p := range peers {
		if p.reserved || p.up && !canStopForSwap(p) {
			return
		}
		names = append(names, p.name)
	}
	lr, now := &d.rt.local, d.now()
	lr.mu.Lock()
	defer lr.mu.Unlock()
	w, ok := lr.swapWaiters[v.name]
	if !ok || now.Sub(w.seen) > swapWaiterFresh {
		w = swapWaiter{since: now}
	}
	w.seen, w.run, w.peers = now, run, names
	if lr.swapWaiters == nil {
		lr.swapWaiters = map[string]swapWaiter{}
	}
	lr.swapWaiters[v.name] = w
}

// swapDue names the engine whose work has waited for v's GPU longer than `local.swap_cooldown`: nothing new starts on v
// then, so steady work on one model never keeps another's waiting for good. "" when none does, or it ranks below runID.
func (d *Daemon) swapDue(r store.Reader, v localView, runID string) string {
	lr, now := &d.rt.local, d.now()
	lr.mu.Lock()
	waiters := maps.Clone(lr.swapWaiters)
	lr.mu.Unlock()
	if !v.up || v.reserved || len(waiters) == 0 {
		return ""
	}
	cooldown, snap := max(d.swapCooldown(r), swapWaiterFresh), d.orderSnapshot(r)
	for to, w := range waiters {
		if slices.Contains(w.peers, v.name) && now.Sub(w.seen) <= swapWaiterFresh && now.Sub(w.since) >= cooldown && !snap.below(w.run, runID) {
			return to
		}
	}
	return ""
}

// swapConflict names the engine whose swap in progress keeps `name` from starting: a peer being started, or one that
// is stopping `name` for its place. "" when none does. Caller holds mu.
func (lr *localRuntime) swapConflict(name string, peers []localView) string {
	for target, out := range lr.poolSwapping {
		if target != name && (slices.Contains(out, name) || slices.ContainsFunc(peers, func(p localView) bool { return p.name == target })) {
			return target
		}
	}
	return ""
}

// swappingOut reports whether engine `name` is being stopped to make room for another: nothing new may start on it.
func (d *Daemon) swappingOut(name string) bool {
	d.rt.local.mu.Lock()
	defer d.rt.local.mu.Unlock()
	for _, out := range d.rt.local.poolSwapping {
		if slices.Contains(out, name) {
			return true
		}
	}
	return false
}

// freshHostGPUs is cachedHostGPUs with the cached reading dropped first.
func (d *Daemon) freshHostGPUs(ctx context.Context, views []localView) []gpuMem {
	d.rt.local.mu.Lock()
	d.rt.local.lastGPUsAt = time.Time{}
	d.rt.local.mu.Unlock()
	return d.cachedHostGPUs(ctx, views)
}

// poolSwapPenalty adds the expected peer stop overhead when starting v requires stopping a running peer in its GPU pool.
func (d *Daemon) poolSwapPenalty(v localView, views []localView, gpus []gpuMem) time.Duration {
	if v.up {
		return 0
	}
	for _, p := range poolPeers(v.name, views, gpus) {
		if p.up || p.waking || p.loading {
			return gpuStopOverhead
		}
	}
	return 0
}

// swapPoolFor makes room on target's GPU before it starts: it claims the GPU until release is called (so two sleeping
// engines that share it never load at once), then stops the peers that run. It stops none when one of them is busy,
// reserved, without `stop` or started by hand. The claim is taken before the peers' users are read, and a doorbell or a
// call checks it (swappingOut) before it takes a seat, so no turn starts on an engine about to be stopped. leaving is the
// agent the start is for, when it leaves a peer: it does not keep that peer busy.
func (d *Daemon) swapPoolFor(ctx context.Context, name, leaving string) (release func(started bool), err error) {
	noop := func(bool) {}
	views := d.localViews()
	peers := poolPeers(name, views, d.freshHostGPUs(ctx, views))
	if len(peers) == 0 {
		return noop, nil
	}
	var toStop []localView
	var out []string
	for _, p := range peers {
		if (p.up || p.loading) && !leftAlone(p) {
			toStop, out = append(toStop, p), append(out, p.name)
		}
	}
	lr := &d.rt.local
	lr.mu.Lock()
	if cur := lr.swapConflict(name, peers); cur != "" {
		lr.mu.Unlock()
		return noop, fmt.Errorf("its GPU is being switched to engine %s", cur)
	}
	if lr.poolSwapping == nil {
		lr.poolSwapping = map[string][]string{}
	}
	lr.poolSwapping[name] = out
	delete(lr.swapWaiters, name)
	lr.mu.Unlock()

	rel := func(started bool) {
		lr.mu.Lock()
		defer lr.mu.Unlock()
		delete(lr.poolSwapping, name)
		if started && len(toStop) > 0 {
			lr.noteSwap(name, d.now())
		}
	}
	r := d.store.Read(ctx)
	for _, p := range toStop {
		switch active := d.localActiveUsers(r, p, leaving); {
		case p.reserved:
			err = fmt.Errorf("it shares a GPU with engine %s, which is reserved", p.name)
		case len(active) > 0:
			err = fmt.Errorf("it shares a GPU with engine %s, in use by %s", p.name, strings.Join(active, ", "))
		case !canStopForSwap(p):
			err = fmt.Errorf("it shares a GPU with engine %s, which a swap may not stop (started by hand, or no `stop` command)", p.name)
		}
		if err != nil {
			rel(false)
			return noop, err
		}
	}
	for _, p := range toStop {
		if err := d.stopEngineSync(ctx, p.name, "swapping GPU to "+name); err != nil {
			rel(false)
			return noop, fmt.Errorf("stopping engine %s, which shares its GPU: %w", p.name, err)
		}
	}
	return rel, nil
}

// noteSwap records when engine `name` last took its GPU from another model. Caller holds mu.
func (lr *localRuntime) noteSwap(name string, now time.Time) {
	if lr.poolSwappedAt == nil {
		lr.poolSwappedAt = map[string]time.Time{}
	}
	lr.poolSwappedAt[name] = now
}

// stopEngineSync runs engine's stop command and waits for it to exit and stop answering, plus a brief VRAM settle.
func (d *Daemon) stopEngineSync(ctx context.Context, name, why string) error {
	lr := &d.rt.local
	lr.mu.Lock()
	e := lr.engines[name]
	if e == nil || len(e.spec.Stop) == 0 {
		lr.mu.Unlock()
		return errors.New("no stop command")
	}
	spec := e.spec
	if e.stopDone != nil {
		wait := e.stopDone
		lr.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return ctx.Err()
		}
		if v, ok := d.engineView(name); ok && v.up {
			return errors.New("its stop command failed")
		}
		return stoppedAnswering(ctx, spec)
	}
	done := make(chan struct{})
	e.stopDone = done
	argv := spec.Stop
	lr.mu.Unlock()

	d.log.Info("stopping a local engine for GPU swap", "engine", name, "why", why)
	err := stopEngineCommand(ctx, argv)

	lr.mu.Lock()
	if e := lr.engines[name]; e != nil {
		e.stopDone = nil
		if err == nil {
			e.up = false
			e.startedByMesh = false
		}
	}
	lr.mu.Unlock()
	d.saveLocalServed()
	close(done)
	if err != nil {
		d.log.Warn("stopping a local engine for GPU swap", "engine", name, "err", err)
		return err
	}
	return stoppedAnswering(ctx, spec)
}

// stoppedAnswering waits until a stopped engine's server is gone, and a moment more for its VRAM; an error when it
// still answers.
func stoppedAnswering(ctx context.Context, spec settings.LocalEngine) error {
	for i := 0; ; i++ {
		if _, _, err := localGet(ctx, spec.HealthURL(), localProbeTimeout); err != nil {
			break
		}
		if i == 20 {
			return errors.New("it still answers after its stop command")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(gpuSwapSettle):
	}
	return nil
}

// recordEngineCoexistence records that two same-host auto engines were observed UP at the same time.
func (d *Daemon) recordEngineCoexistence(views []localView) {
	var up []localView
	for _, v := range views {
		if v.resident() && v.spec.GPU == "" {
			up = append(up, v)
		}
	}
	if len(up) < 2 {
		return
	}
	changed := false
	lr := &d.rt.local
	lr.mu.Lock()
	for i := 0; i < len(up); i++ {
		for j := i + 1; j < len(up); j++ {
			a, b := up[i], up[j]
			if engineHostKey(a.spec) != engineHostKey(b.spec) {
				continue
			}
			ea, eb := lr.engines[a.name], lr.engines[b.name]
			if ea == nil || eb == nil {
				continue
			}
			if !slices.Contains(ea.coexists, b.name) {
				ea.coexists = append(ea.coexists, b.name)
				sort.Strings(ea.coexists)
				ea.excludes = removeString(ea.excludes, b.name)
				changed = true
			}
			if !slices.Contains(eb.coexists, a.name) {
				eb.coexists = append(eb.coexists, a.name)
				sort.Strings(eb.coexists)
				eb.excludes = removeString(eb.excludes, a.name)
				changed = true
			}
		}
	}
	lr.mu.Unlock()
	if changed {
		d.saveLocalServed()
	}
}

// recordStartFailureBesidePeers records that engine `name` failed to start while one or more same-host auto engines
// were UP: from now on they are treated as sharing the card (cleared if either engine's settings change).
func (d *Daemon) recordStartFailureBesidePeers(name string, runningPeers []string) {
	if len(runningPeers) == 0 {
		return
	}
	changed := false
	lr := &d.rt.local
	lr.mu.Lock()
	e := lr.engines[name]
	if e != nil && e.spec.GPU == "" {
		for _, peer := range runningPeers {
			p := lr.engines[peer]
			if p == nil || p.spec.GPU != "" {
				continue
			}
			if !slices.Contains(e.excludes, peer) {
				e.excludes = append(e.excludes, peer)
				sort.Strings(e.excludes)
				e.coexists = removeString(e.coexists, peer)
				changed = true
			}
			if !slices.Contains(p.excludes, name) {
				p.excludes = append(p.excludes, name)
				sort.Strings(p.excludes)
				p.coexists = removeString(p.coexists, name)
				changed = true
			}
		}
	}
	lr.mu.Unlock()
	if changed {
		d.log.Info("recorded shared-GPU exclusion after start failed beside running peer", "engine", name, "peers", strings.Join(runningPeers, ","))
		d.saveLocalServed()
	}
}

// forgetEngineLearning clears learned VRAM/exclusion/coexistence records for an engine whose settings changed.
// Caller must hold d.rt.local.mu.
func forgetEngineLearningLocked(lr *localRuntime, name string) bool {
	changed := false
	if e := lr.engines[name]; e != nil {
		if e.vramMiB != 0 || len(e.excludes) > 0 || len(e.coexists) > 0 {
			e.vramMiB, e.excludes, e.coexists = 0, nil, nil
			changed = true
		}
	}
	for other, e := range lr.engines {
		if other == name {
			continue
		}
		if slices.Contains(e.excludes, name) {
			e.excludes = removeString(e.excludes, name)
			changed = true
		}
		if slices.Contains(e.coexists, name) {
			e.coexists = removeString(e.coexists, name)
			changed = true
		}
	}
	return changed
}

func removeString(list []string, target string) []string {
	out := make([]string, 0, len(list))
	for _, s := range list {
		if s != target {
			out = append(out, s)
		}
	}
	return out
}

// recordEngineVRAMDelta computes the largest GPU memory growth across a clean wake and saves it on the engine.
func (d *Daemon) recordEngineVRAMDelta(name string, before, after []gpuMem) {
	if len(before) == 0 || len(after) == 0 {
		return
	}
	byIdx := make(map[int]gpuMem, len(before))
	for _, g := range before {
		byIdx[g.index] = g
	}
	var best int64
	for _, g := range after {
		if b, ok := byIdx[g.index]; ok {
			if delta := g.usedMiB - b.usedMiB; delta > best {
				best = delta
			}
		}
	}
	if best < gpuMinVRAMRecordMiB {
		return
	}
	lr := &d.rt.local
	lr.mu.Lock()
	changed := false
	if e := lr.engines[name]; e != nil && e.vramMiB != best {
		e.vramMiB = best
		changed = true
	}
	lr.mu.Unlock()
	if changed {
		d.saveLocalServed()
	}
}

// syncLocalAliases builds canonical <-> verified alias lookup tables from the merged catalog (applied feed + pins).
func (d *Daemon) syncLocalAliases(r store.Reader) {
	cat := d.catalog(r)
	aliases := map[string][]string{}
	aliasToCanon := map[string]string{}
	for key, m := range cat {
		// expandLocalRoutes already expanded `routes.local` into localKinds with `local/<id>` and carried Aliases.
		for _, cli := range localKinds {
			rt, ok := m.Routes[cli]
			if !ok || !isLocalModel(rt.ID) {
				continue
			}
			canon := localServedID(rt.ID)
			aliasToCanon[strings.ToLower(canon)] = key
			for _, al := range rt.Aliases {
				al = strings.TrimPrefix(strings.TrimSpace(al), settings.LocalPrefix)
				if al == "" {
					continue
				}
				if !slices.Contains(aliases[canon], al) {
					aliases[canon] = append(aliases[canon], al)
				}
				aliasToCanon[strings.ToLower(al)] = key
			}
			break
		}
	}
	d.rt.local.aliases.Store(&localAliases{served: aliases, key: aliasToCanon})
}

// engineServes reports whether engine v serves logical model (`local/<id>` or bare `<id>`), checking exact match first,
// then verified catalog aliases (case-insensitive for HF org/repo ids and optional `:latest` on single-size models).
// Returns the actual wire id the engine serves, its metadata, and true when matched. It takes no lock, so it may be
// called under any.
func (d *Daemon) engineServes(v localView, model string) (servedID string, m settings.LocalModel, ok bool) {
	id := localServedID(model)
	if id == "" {
		return "", settings.LocalModel{}, false
	}
	if lm, exact := v.models[id]; exact {
		return id, lm, true
	}
	var als []string
	if t := d.rt.local.aliases.Load(); t != nil {
		als = t.served[id]
	}
	// Exact alias match first.
	for _, al := range als {
		if lm, hit := v.models[al]; hit {
			return al, lm, true
		}
	}
	// Case-insensitive match against canonical id and verified aliases (and `:latest` when canonical has no tag).
	wantLower := make(map[string]bool, len(als)+2)
	wantLower[strings.ToLower(id)] = true
	if !strings.Contains(id, ":") {
		wantLower[strings.ToLower(id)+":latest"] = true
	}
	for _, al := range als {
		wantLower[strings.ToLower(al)] = true
	}
	keys := make([]string, 0, len(v.models))
	for k := range v.models {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if wantLower[strings.ToLower(k)] {
			return k, v.models[k], true
		}
	}
	return "", settings.LocalModel{}, false
}

// catalogModelForServed returns the catalog model key matched by an engine's served id ("" when uncatalogued).
func (d *Daemon) catalogModelForServed(servedID string) string {
	low := strings.ToLower(strings.TrimSpace(servedID))
	t := d.rt.local.aliases.Load()
	if t == nil {
		return ""
	}
	if key, ok := t.key[low]; ok {
		return key
	}
	if base, ok := strings.CutSuffix(low, ":latest"); ok {
		if key, ok := t.key[base]; ok {
			return key
		}
	}
	return ""
}

// isModelHot reports whether local model `model` is currently loaded in VRAM on at least one enabled engine.
func (d *Daemon) isModelHot(model string) bool {
	if !isLocalModel(model) {
		return false
	}
	for _, v := range d.localEnginesOf(model) {
		if v.off || !v.up {
			continue
		}
		served, _, ok := d.engineServes(v, model)
		if !ok {
			continue
		}
		if !v.hasLoadedInfo || v.loaded[served] {
			return true
		}
	}
	return false
}

// matchesLocalPrefer reports whether `prefer` (the `local.prefer` setting) matches catalog key or local model id.
func (d *Daemon) matchesLocalPrefer(prefer, catKey, model string) bool {
	if prefer == "" || !isLocalModel(model) {
		return false
	}
	id := localServedID(model)
	if strings.EqualFold(prefer, catKey) || strings.EqualFold(prefer, id) {
		return true
	}
	if canon := d.catalogModelForServed(prefer); canon != "" && strings.EqualFold(canon, catKey) {
		return true
	}
	return false
}

// routerLoadedInfo holds per-model residency discovered from a multi-model router server.
type routerLoadedInfo struct {
	loaded        map[string]bool
	hasLoadedInfo bool
	llamaRouter   bool
	failed        map[string]int // a llama-server router's models whose last load failed → the exit code
	vramMiB       int64          // Ollama `/api/ps` reports exact size_vram
}

// probeRouterResidency queries Ollama (`/api/ps`) or LM Studio (`/api/v1/models`, fallback `/api/v0/models`)
// when `/v1/models` did not already supply `llama-server` router status. Fails open (hasLoadedInfo=false) on any error.
func probeRouterResidency(ctx context.Context, spec settings.LocalEngine, served map[string]settings.LocalModel, health404 bool) routerLoadedInfo {
	if len(served) == 0 || (!health404 && len(served) < 2) {
		return routerLoadedInfo{}
	}
	// 1. Ollama: GET <root>/api/ps
	if code, body, err := localGet(ctx, spec.Root()+"/api/ps", time.Second); err == nil && code == http.StatusOK {
		var ps struct {
			Models []struct {
				Name     string `json:"name"`
				Model    string `json:"model"`
				SizeVRAM int64  `json:"size_vram"`
			} `json:"models"`
		}
		if json.Unmarshal(body, &ps) == nil && ps.Models != nil {
			loaded := make(map[string]bool, len(ps.Models))
			var vram int64
			for _, m := range ps.Models {
				if m.Name != "" {
					loaded[m.Name] = true
				}
				if m.Model != "" {
					loaded[m.Model] = true
				}
				vram += m.SizeVRAM
			}
			return routerLoadedInfo{loaded: loaded, hasLoadedInfo: true, vramMiB: vram / (1024 * 1024)}
		}
	}
	// 2. LM Studio native v1 API: GET <root>/api/v1/models (loaded_instances non-empty)
	if code, body, err := localGet(ctx, spec.Root()+"/api/v1/models", time.Second); err == nil && code == http.StatusOK {
		var v1m struct {
			Models []struct {
				Key             string            `json:"key"`
				ID              string            `json:"id"`
				LoadedInstances []json.RawMessage `json:"loaded_instances"`
			} `json:"models"`
		}
		if json.Unmarshal(body, &v1m) == nil && len(v1m.Models) > 0 {
			loaded := make(map[string]bool)
			for _, m := range v1m.Models {
				if len(m.LoadedInstances) > 0 {
					if m.Key != "" {
						loaded[m.Key] = true
					}
					if m.ID != "" {
						loaded[m.ID] = true
					}
				}
			}
			return routerLoadedInfo{loaded: loaded, hasLoadedInfo: true}
		}
	}
	// 3. LM Studio legacy v0 API: GET <root>/api/v0/models (state == "loaded")
	if code, body, err := localGet(ctx, spec.Root()+"/api/v0/models", time.Second); err == nil && code == http.StatusOK {
		var v0m struct {
			Data []struct {
				ID    string `json:"id"`
				State string `json:"state"`
			} `json:"data"`
		}
		if json.Unmarshal(body, &v0m) == nil && len(v0m.Data) > 0 {
			loaded := make(map[string]bool)
			for _, m := range v0m.Data {
				if strings.EqualFold(m.State, "loaded") && m.ID != "" {
					loaded[m.ID] = true
				}
			}
			return routerLoadedInfo{loaded: loaded, hasLoadedInfo: true}
		}
	}
	return routerLoadedInfo{}
}

// preloadLlamaRouter sends a best-effort async POST /models/load for llama-server router mode (never for LM Studio).
func (d *Daemon) preloadLlamaRouter(v localView, servedID string) {
	if !v.up || !v.llamaRouter || v.loaded[servedID] {
		return
	}
	d.goBG(func() {
		sctx, scancel := d.stopCtx()
		defer scancel()
		ctx, cancel := context.WithTimeout(sctx, 10*time.Second)
		defer cancel()
		raw, _ := json.Marshal(map[string]string{"model": servedID})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.spec.Root()+"/models/load", bytes.NewReader(raw))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := localProbeClient.Do(req) //nolint:gosec // G107: validated loopback/private engine URL
		if err == nil {
			_ = resp.Body.Close()
		}
	})
}
