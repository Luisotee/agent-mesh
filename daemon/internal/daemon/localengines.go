package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Local engines: a model server this host runs itself (Basalt, llama-server, Ollama, LM Studio, vLLM), named in
// `local.engines`. Its models run as `local/<served id>` on OpenCode (its OpenAI-compatible API), Claude Code (the
// Anthropic API, `/v1/messages`) and Codex (the Responses API), and the engine is resolved at launch, so a chain or a
// pin names the model, never the server. A local model is free (nothing is billed), private when its engine is on
// this machine (loopback: trusted like a paid model) and has no vendor limit: its only limits are its engine
// answering and its slots.
//
// A probe reads each engine every localProbeEvery: its health, its models, and (to stop it when idle) its activity.
// An engine is up, starting (the daemon ran its `start` and waits for the model to load), asleep (not running, and
// the daemon starts it when a pick or a doorbell needs it), down (not answering and not startable now: no `start`, or
// its last start failed and the next try is not due, localRetryIn) or stopped (`local.off`: never started). While one
// is down its models are skipped by a pick with the reason and the agents on it with a turn in flight are held at a
// limit (so `limits.auto` moves them on, in the same conversation); the holds end when it answers or may be started
// again, never later: a hold that waited for an answer from an engine nobody starts would keep it off for good. The
// user is told once, of one with no `start` at once, of one whose model does not load at its first failure (localload.go)
// and of one whose start command fails at the localTellFails-th failure in a row. After `local.idle_stop` minutes with no request the daemon runs its `stop`, so it gives back the GPU.

const (
	localProbeEvery   = 20 * time.Second
	localProbeTimeout = 3 * time.Second
	// localDownHold is how long a hold on a local model lasts when its engine, one with no `start`, stops answering
	// (one with a `start` is held until its next try, downUntil). It is renewed while the engine stays down and lifted
	// when it answers, so it is only the bound if the daemon stops meanwhile.
	localDownHold = 24 * time.Hour
	// localWakeTimeout is how long a start may go without progress: no answer after the command, or a load whose
	// percent (where the engine reports one) does not grow. Basalt loads Qwen4-35B-A3B in about 45 s, in 5 min on a
	// machine short of memory. localLoadMax bounds one load however it advances.
	localWakeTimeout = 3 * time.Minute
	localLoadMax     = 15 * time.Minute
	localWakePoll    = 2 * time.Second
	// localCmdTimeout bounds a start or stop command itself (a script that hands the server to a service manager).
	localCmdTimeout = 60 * time.Second
	// localTellFails is the failed start in a row the user is told of, and from which a patient pick stops waiting for
	// the engine: the ones before it are often a passing reason (memory short, WSL's connection to Windows).
	localTellFails = 3
	localRetryMax  = 30 * time.Minute // the longest localRetryIn
	// localStartTries is how many times a failing start command is run, localStartRetry apart.
	localStartTries  = 3
	localStartRetry  = 5 * time.Second
	localDetectEvery = 5 * time.Minute
	// localOutsideLinger is how long an engine stays "in outside use" after the last sight of it: short, since a
	// wrong busy must not shut users out (and `local.order_release` may be longer for the order's own reasons).
	localOutsideLinger = 2 * time.Minute
	// defaultLocalLoadPenalty is the assumed cold-load duration added to urgent speed estimates when an asleep or
	// loading local engine has not been timed waking yet.
	defaultLocalLoadPenalty = 60 * time.Second
)

const localLoadingWhy = "the model is not loaded yet"

// localRetryIn is how long an engine's failed start keeps it down before work that needs it starts it again, by how
// many failed in a row. It never gives up: a start is only tried when work needs one.
func localRetryIn(fails int) time.Duration {
	steps := []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, localRetryMax}
	return steps[min(max(fails, 1), len(steps))-1]
}

// localKinds are the CLIs that can run a local model: those that reach a custom OpenAI or Anthropic endpoint.
// Antigravity and Cursor have no such setting.
var localKinds = []string{opencode.Kind, claude.Kind, codex.Kind}

// localDetectPorts are the ports a model server usually listens on: llama-server and Basalt, Ollama, LM Studio, vLLM.
var localDetectPorts = []int{8080, 11434, 1234, 8000}

type localEngineRT struct {
	spec   settings.LocalEngine
	served map[string]settings.LocalModel // what the engine said it serves, at its last answer
	slots  int                            // its parallel slots, as it reported them; 0 when it did not say

	probed        bool      // a probe has read it since the daemon started
	up            bool      // the last probe found it answering with its model loaded
	why           string    // why it is not up
	since         time.Time // when it went down
	told          bool      // the user was told it is down, so its return is told too
	waking        chan struct{}
	wakeSince     time.Time
	failed        time.Time            // its last start failed then (localRetryIn)
	fails         int                  // starts that failed in a row
	failWhy       string               // why the last one failed
	loadFail      *loadFail            // its command ran and the model did not load (localload.go); replaced, never changed
	modelFails    map[string]*loadFail // the same of one model of a server that is up, by served id
	loadingSince  time.Time            // when this loading spell began (why is localLoadingWhy)
	percent       float64              // how far the load is, where the engine says; 0 unknown
	progressAt    time.Time            // when the load last advanced (its start, or its percent grew)
	restarted     bool                 // this loading spell already got one stop+start
	lastWakeDur   time.Duration        // duration of the last cold start or loading wait, for urgent speed estimates
	deferWhy      string               // why its last start was put off (a peer on its GPU); "" once it starts
	startedByMesh bool                 // started by meshd via `start` (never stop hand-started engines on a swap)
	vramMiB       int64                // observed VRAM footprint in MiB (0 unknown)
	excludes      []string             // same-host peers this engine failed to start beside
	coexists      []string             // same-host peers observed UP alongside this engine
	loaded        map[string]bool
	hasLoadedInfo bool
	llamaRouter   bool

	lastActive time.Time
	counter    int64
	hasCounter bool
	stopDone   chan struct{} // a stop command runs; closed when it ends (a wake waits for it)

	// What the engine itself said at the last probe, and how much of it was the mesh's own (busyRequests is how
	// many requests it serves, meshAt the mesh's own last use): a growth of the counter, or busy requests, with no
	// use of ours for two probes is someone outside the mesh using it, and outsideUntil keeps that true for
	// localOutsideLinger after the last sight (a script sends requests in gaps).
	busyRequests int
	meshAt       time.Time // when the mesh itself last used it (a call, an agent's activity)
	outsideUntil time.Time
}

// noteLoading records that the engine is loading, percent of the way (0 when it does not say). Called under the lock.
func (e *localEngineRT) noteLoading(percent float64, now time.Time) {
	if e.loadingSince.IsZero() {
		e.loadingSince, e.progressAt, e.percent = now, now, 0
	}
	if percent > e.percent {
		e.percent, e.progressAt = percent, now
	}
}

// loadStuck reports whether a load stopped advancing, or runs past localLoadMax.
func (e *localEngineRT) loadStuck(now time.Time) bool {
	return now.Sub(e.progressAt) >= localWakeTimeout || now.Sub(e.loadingSince) >= localLoadMax
}

type localFound struct {
	name   string
	url    string
	models []string
}

// localRuntime is what the daemon knows of the host's engines: their specs (synced from the settings on every probe
// and on a change), their state, and the engines found on the machine that `local.engines` does not name.
type localRuntime struct {
	// mu is held only to read or change these fields. Under it take no other lock but localHold.mu (localViews), and
	// call nothing that takes mu again.
	mu         sync.Mutex
	engines    map[string]*localEngineRT
	off        map[string]bool
	held       map[string]string    // engine → its GPU hold's line (localhold.go); held engines are in off too
	heldUntil  map[string]time.Time // engine → when its GPU hold ends (its latest active hold); a patient pick waits for it
	reserved   map[string]string    // engine → the line of its keep-running hold (a reservation); its owner may use it
	found      []localFound
	lastDetect time.Time
	synced     bool
	poke       chan struct{}
	diskMu     sync.Mutex // orders the writes of local-served.json (saveLocalServed)
	// userConfigSig is the providers last written into the user's OpenCode configs (opencodeuser.go).
	userConfigSig string
	// userConfigTold is set once a failed look for the Windows config was logged.
	userConfigTold atomic.Bool
	// bound is the engine each agent's last launch on a local model reached, loopback or LAN, by agent id
	// (bindLocalAgent; kept in local-bound.json across a restart, read at the first sync).
	bound map[string]localBinding
	// seats are the agents being given a turn on a local engine right now (claimLocalSeat), under seatMu, taken after
	// an agent's lock and before mu.
	seatMu sync.Mutex
	seats  map[string]bool
	// GPU pool coordination (localgpu.go).
	poolSwapping  map[string][]string   // engine being started → the peers stopped for it
	poolSwappedAt map[string]time.Time  // engine → when it last took its GPU from another model
	swapWaiters   map[string]swapWaiter // sleeping engine → the work that waits for its GPU
	lastGPUs      []gpuMem
	lastGPUsAt    time.Time
	// aliases are the verified served-id aliases (syncLocalAliases), outside mu: engineServes is asked everywhere, under
	// mu too. A stored value is never changed, only replaced.
	aliases atomic.Pointer[localAliases]
}

// localAliases are the lookup tables between a model's canonical id and the ids engines serve it by.
type localAliases struct {
	served map[string][]string // canonical id → its verified aliases
	key    map[string]string   // canonical id or alias, in lower case → the catalog key
}

// localView is a copy of an engine's state, for a reader outside the lock.
type localView struct {
	name   string
	spec   settings.LocalEngine
	models map[string]settings.LocalModel
	slots  int
	up     bool
	probed bool
	off    bool
	waking bool
	// stopping: its stop command runs, so an answer now does not last (a wake waits for the stop, then starts it).
	stopping bool
	why      string
	failed   time.Time // its last start failed then; fails in a row, the last for failWhy
	fails    int
	failWhy  string
	// loadFail and modelFails: loads that failed, of the engine and of single models on it (localload.go).
	loadFail   *loadFail
	modelFails map[string]*loadFail
	// loading: the engine is answering but its model is still loading (a short wait, not down).
	loading bool
	// startingSince is when its start or load began, percent how far the load is (0 unknown).
	startingSince time.Time
	percent       float64
	// held: the line of a GPU hold that keeps it off, or of one waiting for its turns to end (localhold.go).
	held  string
	drain bool // a hold waits for its turns: no new pick, call or wake
	// outside: something outside the mesh used it lately (its own reading, not the daemon's agents or calls).
	outside bool
	// reserved: a keep-running hold (a reservation) is active: its owner may use the engine and others are kept off.
	reserved bool
	// heldUntil: when the GPU hold on the engine ends (zero: none). A patient pick waits for it (localWaitable); it is
	// never woken before then.
	heldUntil     time.Time
	lastWakeDur   time.Duration
	deferWhy      string
	startedByMesh bool
	vramMiB       int64
	excludes      []string
	coexists      []string
	loaded        map[string]bool
	hasLoadedInfo bool
	llamaRouter   bool
}

// canWake reports whether a pick may count on the engine: up, starting, or startable (a `start`, and no failed start
// within localRetryIn). An engine never probed yet counts as up, so a restart skips nothing before its first probe.
func (v localView) canWake(now time.Time) bool {
	if v.off || v.drain {
		return false
	}
	if v.up || v.waking || !v.probed {
		return true
	}
	return len(v.spec.Start) > 0 && !v.loadFail.blocks(now) && !now.Before(v.retryAt())
}

// retryAt is when an engine whose last start failed may be started again; zero when none failed.
func (v localView) retryAt() time.Time {
	if v.loadFail != nil {
		return v.loadFail.retryAt()
	}
	if v.failed.IsZero() {
		return time.Time{}
	}
	return v.failed.Add(localRetryIn(v.fails))
}

// comesBack reports whether an engine is worth waiting for: a pick may count on it, or it will be started again soon
// (its last starts failed, fewer than localTellFails of them).
func (v localView) comesBack(now time.Time) bool {
	return v.canWake(now) || !v.off && !v.drain && len(v.spec.Start) > 0 && v.loadFail == nil && v.fails < localTellFails
}

// downUntil is when a hold for a down engine ends: at its next try, else localDownHold from now (renewed).
func (v localView) downUntil(now time.Time) time.Time {
	if at := v.retryAt(); len(v.spec.Start) > 0 && at.After(now) {
		return at
	}
	return now.Add(localDownHold)
}

// state is what the engine does now and, in words, what happens next: the one text of the apps, `mesh local-hold
// --check`, a refused pick, a failed launch and a reservation's answer ("" for one that is up).
func (v localView) state(now time.Time) (v1.LocalEngineState, string) {
	clock := func(t time.Time) string { return t.Local().Format("15:04") }
	switch {
	case v.off && v.held != "":
		return v1.LocalEngineState_LOCAL_ENGINE_STATE_STOPPED, v.held
	case v.off:
		return v1.LocalEngineState_LOCAL_ENGINE_STATE_STOPPED, "turned off on this host by the user (`local.off`)"
	case v.waking || v.loading:
		s := "its model is loading"
		if v.percent > 0 {
			s += fmt.Sprintf(", %.0f%%", v.percent)
		}
		if !v.startingSince.IsZero() {
			s += " (since " + clock(v.startingSince) + ")"
		}
		return v1.LocalEngineState_LOCAL_ENGINE_STATE_STARTING, s
	case v.up || !v.probed:
		return v1.LocalEngineState_LOCAL_ENGINE_STATE_UP, ""
	}
	failed := ""
	if v.loadFail.blocks(now) {
		return v1.LocalEngineState_LOCAL_ENGINE_STATE_DOWN, v.loadFail.says()
	} else if v.loadFail != nil {
		failed = fmt.Sprintf("could not load its model at %s (%s)", clock(v.loadFail.At), v.loadFail.Why)
	} else if !v.failed.IsZero() {
		failed = fmt.Sprintf("failed to start at %s (%s)", clock(v.failed), v.failWhy)
		if v.fails > 1 {
			failed = fmt.Sprintf("failed to start %d times in a row, last at %s (%s)", v.fails, clock(v.failed), v.failWhy)
		}
	}
	switch {
	case v.canWake(now) && failed != "":
		return v1.LocalEngineState_LOCAL_ENGINE_STATE_ASLEEP, "off, starts by itself when work needs it; it " + failed
	case v.canWake(now):
		return v1.LocalEngineState_LOCAL_ENGINE_STATE_ASLEEP, "off, starts by itself when work needs it"
	case failed != "" && len(v.spec.Start) > 0:
		return v1.LocalEngineState_LOCAL_ENGINE_STATE_DOWN, failed + "; work that needs it starts it again from " + v.retryAt().Local().Format("15:04:05")
	}
	return v1.LocalEngineState_LOCAL_ENGINE_STATE_DOWN, "does not answer (" + v.why + ") and has no `start` command: it must be started by hand on its machine"
}

// says is the engine's state as a line of its own, for a pick or a call it can't take.
func (v localView) says(now time.Time) string {
	if v.held != "" {
		return "engine " + v.name + ": " + v.held + "; it can be used again when that ends"
	}
	_, state := v.state(now)
	if state == "" {
		state = "running"
	}
	return "engine " + v.name + ": " + state
}

// asleep reports whether the engine is not running and would be started on demand (not down).
func (v localView) asleep(now time.Time) bool {
	return !v.off && v.probed && !v.up && !v.waking && v.canWake(now)
}

// LocalModelID is the id an engine serves a local model by (`local/<id>` → `<id>`).
func localServedID(model string) string { return strings.TrimPrefix(model, settings.LocalPrefix) }

// isLocalModel reports whether a model id names a local model (`local/…`), whatever engines this host has.
func isLocalModel(model string) bool {
	return strings.HasPrefix(model, settings.LocalPrefix) && len(model) > len(settings.LocalPrefix)
}

// isLocal reports whether `model` of `kind` is a local model: a `local/` id on a CLI that can reach a local engine.
// It holds on a host with no engine too, so such a route is skipped with the reason (localUnavailableAs), never run on
// the CLI's own provider.
func (d *Daemon) isLocal(kind, model string) bool {
	return slices.Contains(localKinds, kind) && isLocalModel(model)
}

// syncLocal brings the runtime's engines in line with the settings: new engines are added, changed specs replace
// the old, removed engines are dropped (their holds lifted by the caller), and `local.off` is read. It returns the
// engines newly turned off, those turned back on and the models of engines removed.
func (d *Daemon) syncLocal(r store.Reader) (turnedOff, turnedOn, gone []string) {
	specs := map[string]settings.LocalEngine{}
	if v, err := d.Setting(r, "local.engines"); err == nil {
		specs = settings.ParseLocalEngines(v)
	}
	off := map[string]bool{}
	if l, err := d.settingStrings(r, "local.off"); err == nil {
		for _, n := range l {
			off[n] = true
		}
	}
	heldUntil := d.heldEnginesUntil(r)
	for n := range off {
		delete(heldUntil, n) // turned off in `local.off` too: it does not come back when its hold ends
	}
	held := d.heldEngines(r) // a GPU hold turns its engine off as `local.off` does, without touching the setting
	// A game on this computer keeps its own engines off the same way, as long as it runs.
	if line := d.memoryGame(); line != "" {
		for n, s := range specs {
			if s.OnHost() && held[n] == "" {
				if held == nil {
					held = map[string]string{}
				}
				held[n] = line
			}
		}
	}
	for n := range held {
		off[n] = true
	}
	reserved := d.reservedEngines(r) // before the lock, as held and heldUntil: it reads the store and takes localHold.mu
	d.syncLocalAliases(r)
	lr := &d.rt.local
	lr.mu.Lock()
	defer lr.mu.Unlock()
	lr.held = held
	lr.heldUntil = heldUntil
	lr.reserved = reserved // keep-running holds: no engine off, but its owner alone may use it
	if lr.engines == nil {
		lr.engines = map[string]*localEngineRT{}
	}
	saveLearned := false
	for name, e := range lr.engines {
		if _, ok := specs[name]; !ok {
			for id := range e.served {
				gone = append(gone, settings.LocalPrefix+id)
			}
			for id := range e.spec.Models {
				gone = append(gone, settings.LocalPrefix+id)
			}
			if forgetEngineLearningLocked(lr, name) {
				saveLearned = true
			}
			delete(lr.engines, name)
		}
	}
	var disk map[string]localServedRec
	if !lr.synced {
		disk = d.loadLocalServed()
		lr.bound = d.loadLocalBound()
	}
	for name, spec := range specs {
		e := lr.engines[name]
		if e == nil {
			e = &localEngineRT{lastActive: d.now()}
			if rec, ok := disk[name]; ok && rec.URL == spec.URL {
				e.served, e.slots = rec.Models, rec.Slots // what it served before the restart, until a probe says
				e.vramMiB, e.excludes, e.coexists = rec.VRAMMiB, rec.Excludes, rec.Coexists
				e.startedByMesh = rec.StartedByMesh && rec.Boot == bootID() // a probe that finds it gone forgets it
				e.loadFail, e.modelFails = rec.LoadFail, rec.ModelFails
			}
			lr.engines[name] = e
		}
		specChanged := lr.synced && (e.spec.URL != spec.URL || !slices.Equal(e.spec.Start, spec.Start) ||
			!slices.Equal(e.spec.Stop, spec.Stop) || e.spec.GPU != spec.GPU || !jsonEqualAny(e.spec.Models, spec.Models))
		if specChanged && forgetEngineLearningLocked(lr, name) {
			saveLearned = true
		}
		if e.spec.URL != spec.URL {
			e.served, e.slots, e.probed, e.up, e.hasCounter = nil, 0, false, false, false
			e.loaded, e.hasLoadedInfo, e.llamaRouter = nil, false, false
		}
		if !slices.Equal(e.spec.Start, spec.Start) {
			e.failed, e.fails = time.Time{}, 0 // another command: the old one's failures say nothing of it
		}
		if specChanged {
			e.loadFail, e.modelFails = nil, nil
		}
		e.spec = spec
		switch {
		case !lr.synced:
		case off[name] && !lr.off[name]:
			turnedOff = append(turnedOff, name)
		case !off[name] && lr.off[name]:
			turnedOn = append(turnedOn, name)
			e.failed, e.fails, e.loadFail, e.modelFails = time.Time{}, 0, nil, nil
		}
	}
	lr.off = off
	lr.synced = true
	sort.Strings(turnedOff)
	sort.Strings(turnedOn)
	if saveLearned {
		d.goBG(func() { d.saveLocalServed() })
	}
	return turnedOff, turnedOn, gone
}

// localViews is a copy of every engine's state, sorted by name.
func (d *Daemon) localViews() []localView {
	lr := &d.rt.local
	lr.mu.Lock()
	defer lr.mu.Unlock()
	now := d.now()
	out := make([]localView, 0, len(lr.engines))
	for name, e := range lr.engines {
		models := map[string]settings.LocalModel{}
		for id, m := range e.served {
			models[id] = m
		}
		for id, m := range e.spec.Models { // the user's word wins where the engine said something else
			cur := models[id]
			if m.Context > 0 {
				cur.Context = m.Context
			}
			if m.Output > 0 {
				cur.Output = m.Output
			}
			if m.Images {
				cur.Images = true
			}
			if len(m.Efforts) > 0 {
				cur.Efforts = append([]string(nil), m.Efforts...)
			}
			models[id] = cur
		}
		loading := !e.up && e.why == localLoadingWhy && e.loadFail == nil && !e.loadingSince.IsZero() && !e.loadStuck(now)
		since, percent := e.loadingSince, e.percent
		if e.waking != nil {
			since = e.wakeSince
		}
		if e.loadingSince.IsZero() {
			percent = 0
		}
		out = append(out, localView{name: name, spec: e.spec, models: models, slots: e.slots, up: e.up, probed: e.probed,
			off: lr.off[name], waking: e.waking != nil, stopping: e.stopDone != nil, why: e.why,
			failed: e.failed, fails: e.fails, failWhy: e.failWhy, loadFail: e.loadFail, modelFails: maps.Clone(e.modelFails), loading: loading, startingSince: since, percent: percent,
			held: lr.held[name], heldUntil: lr.heldUntil[name], outside: now.Before(e.outsideUntil), reserved: lr.reserved[name] != "",
			lastWakeDur: e.lastWakeDur, deferWhy: e.deferWhy, startedByMesh: e.startedByMesh, vramMiB: e.vramMiB,
			excludes: slices.Clone(e.excludes), coexists: slices.Clone(e.coexists),
			loaded: maps.Clone(e.loaded), hasLoadedInfo: e.hasLoadedInfo, llamaRouter: e.llamaRouter})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	for i := range out {
		if line := d.localHoldDraining(out[i].name); line != "" && out[i].held == "" {
			out[i].held, out[i].drain = line, true
		}
	}
	return out
}

// localEnginesOf lists the engines that serve a local model (by exact id or verified catalog alias), the ones a pick may count on first.
func (d *Daemon) localEnginesOf(model string) []localView {
	now := d.now()
	var out []localView
	for _, v := range d.localViews() {
		if _, _, ok := d.engineServes(v, model); ok {
			out = append(out, v)
		}
	}
	rank := func(v localView) int {
		switch {
		case v.off:
			return 3
		case v.modelFail(d.servedOn(v, model), now) != nil:
			return 2
		case v.up || !v.probed:
			return 0
		case v.canWake(now):
			return 1
		}
		return 2
	}
	// Among engines as ready as each other, one on this machine first: a launch on it keeps its agent trusted.
	sort.SliceStable(out, func(i, j int) bool {
		if ri, rj := rank(out[i]), rank(out[j]); ri != rj {
			return ri < rj
		}
		return out[i].spec.OnHost() && !out[j].spec.OnHost()
	})
	return out
}

// localSpec is the server a launch of `model` reaches: the first engine that serves it and is not off (an answering
// one first, a loopback one before a LAN one), with what is known of the model. False for a model no such engine
// serves.
func (d *Daemon) localSpec(model string) (settings.CatalogLocal, localView, bool) {
	if !isLocalModel(model) {
		return settings.CatalogLocal{}, localView{}, false
	}
	for _, v := range d.localEnginesOf(model) {
		if !v.off {
			return d.localSpecOf(v, model), v, true
		}
	}
	return settings.CatalogLocal{}, localView{}, false
}

// servedOn is the id an engine serves a local model by ("" when it does not).
func (d *Daemon) servedOn(v localView, model string) string {
	served, _, _ := d.engineServes(v, model)
	return served
}

func (d *Daemon) localSpecOf(v localView, model string) settings.CatalogLocal {
	served, m, ok := d.engineServes(v, model)
	if !ok {
		served = localServedID(model)
		m = v.models[served]
	}
	return settings.CatalogLocal{BaseURL: v.spec.URL, HealthURL: v.spec.HealthURL(), ServedID: served,
		Context: m.Context, Output: m.Output, Images: m.Images, Efforts: m.Efforts, MaxAgents: engineSlots(v)}
}

// localEngineFor is the engine a launch of `model` for agent `a` reaches: localSpec's, or for an agent whose
// conversation stays on this machine (localKeepsHost) the first loopback engine that serves it and is not off,
// asleep or not (the caller wakes it). An error says why there is none.
func (d *Daemon) localEngineFor(r store.Reader, a *v1.Agent, model string) (settings.CatalogLocal, localView, error) {
	if a != nil {
		// The last word for a named local model: another run's reservation keeps it off (a default pick
		// skipped it already, localKeptOff).
		if why := d.localReservedFor(r, a.RunId, a.Repo); why != "" {
			return settings.CatalogLocal{}, localView{}, errors.New(why)
		}
	}
	if a == nil || !d.localKeepsHost(r, a) {
		spec, v, ok := d.localSpec(model)
		if !ok {
			return spec, v, errors.New(d.localDownReason(model))
		}
		return spec, v, nil
	}
	for _, v := range d.localEnginesOf(model) {
		if !v.off && v.spec.OnHost() {
			return d.localSpecOf(v, model), v, nil
		}
	}
	if _, _, ok := d.localSpec(model); !ok {
		return settings.CatalogLocal{}, localView{}, errors.New(d.localDownReason(model))
	}
	return settings.CatalogLocal{}, localView{}, fmt.Errorf("%s's conversation stays on this machine (it was trusted on a "+
		"loopback engine, or read the knowledge store or private guidance), and only an engine on the LAN serves %s now", a.Name, model)
}

// localKeepsHost reports whether an agent's conversation may not go to a LAN engine, which is trusted no more than a
// free model: its last launch reached a loopback engine (it was trusted), or it holds the knowledge store or private
// guidance (holdsPrivate, as for a move onto a free model). `models.training` `accept_all` lifts it.
func (d *Daemon) localKeepsHost(r store.Reader, a *v1.Agent) bool {
	if d.trainingAcceptAll(r) {
		return false
	}
	lr := &d.rt.local
	lr.mu.Lock()
	b, ok := lr.bound[a.Id]
	lr.mu.Unlock()
	return ok && b.OnHost || d.holdsPrivate(r, a)
}

func engineSlots(v localView) int {
	switch {
	case v.spec.MaxAgents > 0:
		return v.spec.MaxAgents
	case v.slots > 0:
		return v.slots
	}
	return 1
}

// lanLocal reports a local model that is not private (a LAN engine serves it, or no engine is known to): on any CLI
// it is trusted no more than a free model (freeModel, sshSocketHolder, the catalog's `repos.no_free_models` filter).
func (d *Daemon) lanLocal(model string) bool {
	return isLocalModel(model) && !d.localPrivate(opencode.Kind, model)
}

// localPrivate reports whether `model` of `kind` runs only on engines on this machine itself (loopback): nothing it
// is told leaves the machine, so it is trusted as a paid model is and may read a repo kept from free models. A model
// a LAN engine serves is free but not trusted (settings.LocalEngine.OnHost). A running agent is judged by the engine
// its launch reached instead (localAgentPrivate).
func (d *Daemon) localPrivate(kind, model string) bool {
	if !d.isLocal(kind, model) {
		return false
	}
	engines := d.localEnginesOf(model)
	if len(engines) == 0 {
		return false
	}
	for _, v := range engines {
		if !v.spec.OnHost() {
			return false
		}
	}
	return true
}

// localUnavailableAs is why a pick skips a local model now: no engine serves it, every one is off or down, or every
// slot is taken by an agent (one not stopped and not held at a limit). Empty when it may be picked (an asleep engine
// counts: the launch starts it). `except` is an agent that does not count (the one being moved). With patient set (a
// patient pick) a patient run gets the slot before any other pace, so an idle agent of another pace does not hold
// one against it (localBusyAs).
func (d *Daemon) localUnavailableAs(r store.Reader, model, except string, patient bool) string {
	return d.localUnavailableBut(r, model, except, patient, true)
}

// localUnavailableBut is localUnavailableAs; with calls unset the one-shot calls on an engine take no slot from the
// pick. An agent's pick on normal pace asks it so (candidates): a call ends in seconds and the engine serves
// the agent after it, and once the agent holds the slot the next call goes behind it (claimLocalCall counts agents).
func (d *Daemon) localUnavailableBut(r store.Reader, model, except string, patient, calls bool) string {
	return d.localUnavailableFor(r, "", model, except, patient, calls, false)
}

// localUnavailableFor is localUnavailableBut with runID (for `local.order` swap priority) and bypassCooldown
// (true for explicit device/user switches).
func (d *Daemon) localUnavailableFor(r store.Reader, runID, model, except string, patient, calls, bypassCooldown bool) string {
	if !isLocalModel(model) {
		return ""
	}
	views := d.localViews()
	gpus := d.cachedHostGPUs(context.Background(), views)
	why := d.localReason(model, func(v localView) string {
		users, slots := d.localUsers(r, v, except, patient, calls), engineSlots(v)
		if len(users) >= slots {
			why := fmt.Sprintf("engine %s is in use by %s (%d of %d slots, `max_agents`): ask again when that ends", v.name, strings.Join(users, ", "), len(users), slots)
			if !patient {
				why += ", or set the run to wait for its turn with `mesh mode --pace patient`"
			}
			return why
		}
		pwhy, waits := d.poolSwapBlock(r, v, views, gpus, except, runID, bypassCooldown)
		if pwhy == "" {
			pwhy, waits = d.routerSwapBlock(r, v, model, runID, bypassCooldown), true
		}
		if pwhy == "" {
			if to := d.swapDue(r, v, runID); to != "" {
				pwhy = "its GPU goes to engine " + to + " next, which has waited for it longest"
			}
		}
		if pwhy != "" {
			pwhy = "engine " + v.name + ": " + pwhy
			if !patient && waits {
				return pwhy + ", or set the run to wait for its turn with `mesh mode --pace patient`"
			}
			return pwhy
		}
		return ""
	})
	if why != "" {
		return why
	}
	// A hold the store keeps (a turn that failed on a connection error, or one left from before a restart until the
	// first probe answers) holds new picks too.
	if until, _, err := r.ModelHoldExact(opencode.Kind, "", model, d.now()); err == nil && !until.IsZero() {
		return fmt.Sprintf("its engine did not answer an agent's last call and is being checked: ask again in %d s", int(localProbeEvery.Seconds()))
	}
	return ""
}

// localBusy counts the agents running on any model of an engine (any CLI; not stopped, not held at a limit).
func (d *Daemon) localBusy(r store.Reader, v localView, except string) int {
	return d.localBusyAs(r, v, except, false)
}

// localBusyAs is localBusy; for a patient asker an idle agent of a run that is not on the patient pace does not count
// (its slot is free for the patient run, and `slotPass` moves that agent off when the engine is over its slots).
func (d *Daemon) localBusyAs(r store.Reader, v localView, except string, patient bool) int {
	return len(d.localUsers(r, v, except, patient, true))
}

// localUsers names what takes a slot of the engine now, one entry each: agents, one-shot calls, an outside program.
func (d *Daemon) localUsers(r store.Reader, v localView, except string, patient, calls bool) []string {
	var out []string
	for _, a := range d.localAgentsOn(r, v, except, patient) {
		out = append(out, a.Name+" (run "+a.RunId+")")
	}
	for _, who := range d.localCallers(v.name) {
		if calls {
			out = append(out, "a one-shot call of "+who)
		}
	}
	if outsideBusy(v) > 0 {
		out = append(out, "a program outside agent-mesh")
	}
	return out
}

// markLocalUse notes that the mesh itself used an engine now: a counter growth since the last probe is then
// the mesh's, not an outside program's (localProbePass). Called outside any other lock of the local runtime.
func (d *Daemon) markLocalUse(engine string) {
	lr := &d.rt.local
	lr.mu.Lock()
	if e := lr.engines[engine]; e != nil {
		e.meshAt = d.now()
	}
	lr.mu.Unlock()
}

// outsideBusy is one request's worth of busy when something outside the mesh used the engine lately and no
// reservation gives it to a project (then the outside use is presumed the owner's own program). An engine that
// reports nothing, or whose reading is old, is free.
func outsideBusy(v localView) int {
	if v.outside && !v.reserved {
		return 1
	}
	return 0
}

// localAgentsBusy counts the agents alone on an engine (localBusy without its one-shot calls).
func (d *Daemon) localAgentsBusy(r store.Reader, v localView) int {
	return d.localAgentsBusyAs(r, v, "", false)
}

// localAgentsBusyAs is localBusyAs without the one-shot calls running on the engine.
func (d *Daemon) localAgentsBusyAs(r store.Reader, v localView, except string, patient bool) int {
	return len(d.localAgentsOn(r, v, except, patient))
}

// localAgentsOn are the agents localAgentsBusyAs counts, including any agent whose pending reopen targets a local
// model (a just-resumed or switched agent holds its slot before its new process has started).
func (d *Daemon) localAgentsOn(r store.Reader, v localView, except string, patient bool) []*v1.Agent {
	agents, err := r.ListAgents("")
	if err != nil {
		return nil
	}
	var on []*v1.Agent
	snap := d.orderSnapshot(r)
	for _, a := range agents {
		if a.Id == except {
			continue
		}
		if d.reopensOn(a, v) {
			on = append(on, a)
			continue
		}
		if !d.servedBy(a.Kind, a.Model, v) || stopped(a) || asleep(a) || a.State == v1.AgentState_AGENT_STATE_LIMITED {
			continue
		}
		if d.courierCollecting(r, a) {
			continue // the daemon collects its answer by script: no model, no slot (webapp_collect.go)
		}
		if patient && a.State == v1.AgentState_AGENT_STATE_IDLE && !d.agentPatient(r, a) {
			continue
		}
		if a.State == v1.AgentState_AGENT_STATE_IDLE && snap.yields(a.RunId) != "" {
			continue // an idle agent of a run that gives way (`local.order`) holds no slot against the run that comes first
		}
		on = append(on, a)
	}
	return on
}

// servedBy reports whether a model of a CLI is a local one this engine serves (by exact id or verified catalog alias).
func (d *Daemon) servedBy(kind, model string, v localView) bool {
	if !d.isLocal(kind, model) {
		return false
	}
	_, _, ok := d.engineServes(v, model)
	return ok
}

// reopensOn reports whether an agent's pending reopen lands on this engine.
func (d *Daemon) reopensOn(a *v1.Agent, v localView) bool {
	return a.PendingReopen != nil && d.servedBy(a.Kind, orDefault(a.PendingReopen.Model, a.Model), v)
}

// claimLocalSeat asks whether an idle agent on a local model may be given a turn now, and claims it until release is
// called, so two waiting agents rung at the same moment don't both start one: by the release the turn shows as a
// doorbell in flight or a working agent. An agent on no local model always may.
func (d *Daemon) claimLocalSeat(ctx context.Context, a *v1.Agent) (ok bool, release func()) {
	if a.State != v1.AgentState_AGENT_STATE_IDLE || a.PendingReopen != nil || !d.isLocal(a.Kind, a.Model) || isAdopted(a) {
		return true, func() {}
	}
	lr := &d.rt.local
	lr.seatMu.Lock()
	defer lr.seatMu.Unlock()
	if _, v, ok := d.localSpec(a.Model); ok {
		r := d.store.Read(ctx)
		if d.swappingOut(v.name) || d.swapDue(r, v, a.RunId) != "" || d.routerSwapBlock(r, v, a.Model, a.RunId, false) != "" {
			return false, func() {} // its engine is being stopped or waited for by another, or its server just changed models
		}
	}
	// The doorbells are read before the store: one that ended since shows as its agent's turn there.
	starting := d.doorbellsInFlight()
	for id := range lr.seats {
		starting[id] = true
	}
	if d.localSeatTaken(d.store.Read(ctx), a, starting) {
		return false, func() {}
	}
	if lr.seats == nil {
		lr.seats = map[string]bool{}
	}
	lr.seats[a.Id] = true
	return true, func() {
		lr.seatMu.Lock()
		delete(lr.seats, a.Id)
		lr.seatMu.Unlock()
	}
}

// localSeatTaken reports whether an idle agent's doorbell must wait: it kept no slot of its engine while it sat idle (a
// patient run or `local.order` took it), and other agents in a turn, or about to start one (starting), fill every engine
// that serves its model. An idle holder never counts, so two agents can't wait for each other. retryDoorbells rings
// again once a turn ends.
func (d *Daemon) localSeatTaken(r store.Reader, a *v1.Agent, starting map[string]bool) bool {
	agents, err := r.ListAgents("")
	if err != nil {
		return false
	}
	engines := 0
	for _, v := range d.localEnginesOf(a.Model) {
		if v.off {
			continue
		}
		engines++
		busy := 0
		for _, o := range agents {
			if o.Id != a.Id && (localTurnInFlight(o) || starting[o.Id] && !stopped(o)) && d.servedBy(o.Kind, o.Model, v) && !d.courierCollecting(r, o) {
				busy++
			}
		}
		if busy < engineSlots(v) {
			return false
		}
	}
	return engines > 0
}

// localUnreachableRE is how a CLI words a call that never reached a server: refused, reset or timed out.
var localUnreachableRE = regexp.MustCompile(`(?i)ECONNREFUSED|ECONNRESET|ETIMEDOUT|EHOSTUNREACH|connection refused|` +
	`cannot connect|unable to connect|fetch failed|socket hang up|other side closed|timed? ?out|error sending request`)

// localFailHold turns a failed turn of an agent on a local model into a limit when its engine did not answer (the
// error says so, or the probe saw it down), so the agent moves like one at a usage limit. Nil otherwise, and nil
// when the engine can be started: the next probe starts it for the turn in flight instead.
func (d *Daemon) localFailHold(a *v1.Agent, errText string) *adapterv1.RateLimited {
	if !d.isLocal(a.Kind, a.Model) {
		return nil
	}
	_, v, ok := d.localSpec(a.Model)
	if ok && v.up && loadErrorRE.MatchString(errText) {
		// The server is up and could not load this model for the turn (Ollama, LM Studio, a router). A turn that ran out of
		// memory is no such proof: its prompt may have been too long. No GPU is read here, under a store write, so it is tried
		// again by time; a launch reads it (loadOnRequest).
		f := d.noteModelFail(v.name, d.servedOn(v, a.Model), errText, 0)
		return localLoadHold(a.Model, f, d.now())
	}
	if f := d.localLoadFail(a.Model); f != nil {
		d.pokeLocal()
		return localLoadHold(a.Model, f, d.now())
	}
	if ok && v.probed && !v.up && v.loading {
		d.pokeLocal()
		return nil
	}
	if ok && v.probed && !v.up && v.canWake(d.now()) {
		d.pokeLocal()
		return nil
	}
	isDown := ok && v.probed && !v.up
	if !isDown && !localUnreachableRE.MatchString(errText) {
		return nil
	}
	why := firstLineOf(errText, 200)
	if isDown {
		// Confirmed down by the last probe: held as holdLocalAgents holds it, and the probe is asked to confirm.
		d.pokeLocal()
		now := d.now()
		return localHoldFor(a.Model, why, v.downUntil(now).Sub(now))
	}
	if ok {
		// The engine was last seen up or has not been probed yet: a reload can drop connections
		// before the probe sees it. Hold briefly and re-probe now; the probe lifts the hold when
		// the engine is loading or back up, or sets the real down hold if it is gone.
		d.pokeLocal()
		return localHoldFor(a.Model, why, localWakeTimeout)
	}
	return localHoldFor(a.Model, why, localDownHold)
}

func localHoldFor(model, why string, dur time.Duration) *adapterv1.RateLimited {
	if why == "" {
		why = "not answering"
	}
	return &adapterv1.RateLimited{Message: "local model " + model + "'s engine: " + why, ResetIn: dur.String()}
}

// localLoadHold is the limit of an agent whose local model could not load. The probe lifts it when the model may be tried
// again.
func localLoadHold(model string, f *loadFail, now time.Time) *adapterv1.RateLimited {
	dur := localDownHold
	if at := f.retryAt(); at.After(now) {
		dur = at.Sub(now)
	}
	return &adapterv1.RateLimited{Message: "local model " + model + " could not load: " + f.Why, ResetIn: dur.String()}
}

func (d *Daemon) markLocalDown(name, why string) {
	lr := &d.rt.local
	lr.mu.Lock()
	defer lr.mu.Unlock()
	if e := lr.engines[name]; e != nil && e.up {
		e.up, e.probed, e.why, e.since = false, true, why, d.now()
	}
}

// pokeLocal asks the probe loop for a pass now (a setting changed, a turn failed on a startable engine).
func (d *Daemon) pokeLocal() {
	lr := &d.rt.local
	lr.mu.Lock()
	if lr.poke == nil {
		lr.poke = make(chan struct{}, 1)
	}
	ch := lr.poke
	lr.mu.Unlock()
	select {
	case ch <- struct{}{}:
	default:
	}
}

// localProbeLoop probes every engine at start, every localProbeEvery, and when poked.
func (d *Daemon) localProbeLoop(ctx context.Context) {
	lr := &d.rt.local
	lr.mu.Lock()
	if lr.poke == nil {
		lr.poke = make(chan struct{}, 1)
	}
	poke := lr.poke
	lr.mu.Unlock()
	for {
		d.localProbePass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(localProbeEvery):
		case <-poke:
		}
	}
}

func (d *Daemon) localProbePass(ctx context.Context) {
	d.localHoldPass(ctx, d.store.Read(ctx)) // a hold whose holder exited ends before the sync, so the engine comes back now
	r := d.store.Read(ctx)
	turnedOff, turnedOn, gone := d.syncLocal(r)
	d.pruneLocalBound(r)
	for _, m := range gone {
		d.clearLocalHolds(ctx, m)
	}
	for _, name := range turnedOff {
		why := "turned off (`local.off`)"
		if v, ok := d.engineView(name); ok && v.held != "" {
			why = "held: " + v.held
		}
		d.stopEngine(name, why, 0)
	}
	for _, name := range turnedOn {
		d.deliverLocal(ctx, name) // the doorbells that waited while it was off: their delivery wakes it
	}
	idle := 0
	if v, err := d.Setting(r, "local.idle_stop"); err == nil {
		if f, ok := v.(float64); ok && f > 0 {
			idle = int(f)
		}
	}
	agents, _ := r.ListAgents("")
	d.localRoomPass(ctx)
	d.memoryPass(ctx)
	for _, v := range d.localViews() {
		if v.waking {
			continue
		}
		p := probeEngine(ctx, v.spec)
		served, why := p.served, p.why
		d.noteEngineProbe(ctx, v.name, p)
		inTurn := false
		for _, a := range agents {
			if d.isLocal(a.Kind, a.Model) && localTurnInFlight(a) {
				if d.servedBy(a.Kind, a.Model, v) {
					inTurn = true
				} else if _, ok := served[localServedID(a.Model)]; ok {
					inTurn = true
				}
			}
		}
		if d.localCalls(v.name) > 0 {
			inTurn = true // a one-shot call in flight keeps it awake as a turn does
		}
		now := d.now()
		if why != "" {
			if v.canWake(now) && (inTurn || v.reserved || why == localLoadingWhy) {
				d.startWake(v.name) // a turn needs it (it crashed, or was stopped under a running agent), a reservation keeps it running, or a loading engine needs watching/restart
			}
			continue
		}
		// The engine's own reading, kept for the picks: how many requests it serves, and how many of the mesh's
		// own were in flight beside it (an agent's turn, a pending compaction, a one-shot call).
		busy, counter, hasCounter := readEngineActivity(ctx, v.spec)
		mine := d.localCalls(v.name)
		for _, a := range agents {
			if d.servedBy(a.Kind, a.Model, v) && (localTurnInFlight(a) || a.PendingCompaction != nil) {
				mine++
			}
		}
		linger := min(d.orderRelease(r), localOutsideLinger) // read before the lock: it reads the store
		d.rt.local.mu.Lock()
		e := d.rt.local.engines[v.name]
		if e != nil {
			// The mesh's own use since the last reading: a call claimed or released (marked there), or an
			// agent on it active since. A counter growth in such an interval is the mesh's, not outside.
			for _, a := range agents {
				if d.servedBy(a.Kind, a.Model, v) && a.LastActivity != nil && now.Sub(a.LastActivity.AsTime()) < 2*localProbeEvery {
					if a.LastActivity.AsTime().After(e.meshAt) {
						e.meshAt = a.LastActivity.AsTime()
					}
				}
			}
			if mine > 0 {
				e.meshAt = now // still in flight: a call or turn may run far longer than two probes
			}
			grew := hasCounter && e.hasCounter && counter > e.counter
			// No use of ours since the last reading, and the engine served something: someone outside the
			// mesh. A wrong busy only skips a new pick or call, bounded by the linger, never holds or moves
			// an agent, and the engine going idle ends it.
			if now.Sub(e.meshAt) >= 2*localProbeEvery && (busy > 0 || grew) {
				e.outsideUntil = now.Add(linger)
			}
			if busy > 0 || inTurn || grew {
				e.lastActive = now
			}
			e.counter, e.hasCounter, e.busyRequests = counter, hasCounter, busy
		}
		d.rt.local.mu.Unlock()
		if v.off || len(v.spec.Stop) == 0 || len(v.spec.Start) == 0 || idle <= 0 {
			continue
		}
		d.stopEngine(v.name, fmt.Sprintf("no request for %d min (`local.idle_stop`)", idle), time.Duration(idle)*time.Minute)
	}
	d.recordEngineCoexistence(d.localViews())
	d.detectLocal(ctx, r)
	d.syncUserOpenCode(ctx, r)
}

// noteEngineProbe acts on one probe: an engine that answers lifts any hold on its models and, after an outage, says
// it is back; one still loading its model is a wait (no hold, no "not answering" notice); one that stopped answering
// is asleep when it can be started (any hold is lifted too: work that needs it starts it), else down: its models and
// the agents on them with a turn in flight are held, and the user is told once (localTellFails).
func (d *Daemon) noteEngineProbe(ctx context.Context, name string, p engineProbe) {
	served, slots, why := p.served, p.slots, p.why
	now := d.now()
	lr := &d.rt.local
	lr.mu.Lock()
	e := lr.engines[name]
	if e == nil {
		lr.mu.Unlock()
		return
	}
	wasDown, wasTold := e.probed && !e.up, e.told
	e.probed = true
	save := false
	if why == "" && e.loadFail != nil && p.nothingLoaded(e.served) != "" {
		// Its last load failed and it answers with no model in memory: a server started again by its own supervisor, or in
		// the moment before it ends. No proof that it can load now.
		why = "it answers, with no model in memory"
	}
	if why == "" {
		save = e.loadFail != nil
		e.loadFail = nil
		for id := range p.loaded {
			if e.modelFails[id] != nil {
				delete(e.modelFails, id)
				save = true
			}
		}
		e.up, e.why, e.told, e.failed, e.fails = true, "", false, time.Time{}, 0
		e.loadingSince, e.restarted = time.Time{}, false
		if served != nil {
			save = save || !jsonEqualAny(e.served, served)
			e.served = served
		}
		if slots > 0 {
			e.slots = slots
		}
		if p.hasLoadedInfo {
			// Detect a model swap inside a single multi-model router server (one was unloaded while another is loaded).
			if len(p.loaded) > 0 {
				for id := range e.loaded {
					if !p.loaded[id] {
						lr.noteSwap(name, now)
						break
					}
				}
			}
			e.loaded, e.hasLoadedInfo, e.llamaRouter = p.loaded, true, p.llamaRouter
		} else {
			e.loaded, e.hasLoadedInfo, e.llamaRouter = nil, false, false
		}
		if p.vramMiB >= gpuMinVRAMRecordMiB && e.vramMiB != p.vramMiB {
			e.vramMiB = p.vramMiB
			save = true
		}
	} else {
		if !wasDown {
			e.since = now
		}
		e.up, e.why = false, why
		if why == localLoadingWhy {
			e.noteLoading(p.percent, now)
		} else {
			e.loadingSince, e.restarted = time.Time{}, false
			if wasDown && e.waking == nil {
				save = save || e.startedByMesh
				e.startedByMesh = false // gone for two probes, not one slow answer: the next one up may be the user's
			}
			e.loaded, e.hasLoadedInfo = nil, false
		}
	}
	spec := e.spec
	off := lr.off[name]
	v := localView{name: name, spec: spec, up: e.up, probed: true, off: off, failed: e.failed, fails: e.fails, failWhy: e.failWhy, loadFail: e.loadFail, why: e.why}
	failing := maps.Clone(e.modelFails)
	models := map[string]bool{}
	for id := range e.served {
		models[settings.LocalPrefix+id] = true
	}
	for id := range spec.Models {
		models[settings.LocalPrefix+id] = true
	}
	loading := why == localLoadingWhy && e.loadFail == nil
	if loading && e.loadStuck(now) {
		canRestart := len(spec.Stop) > 0 && len(spec.Start) > 0 && !e.restarted
		if !canRestart {
			loading = false // no restart possible: the wait is over, treat as down
		}
	}
	down := why != "" && !loading && !off && !v.canWake(now)
	tell := down && !e.told && (len(spec.Start) == 0 || e.loadFail != nil || e.fails >= localTellFails)
	if tell {
		e.told = true
	}
	lr.mu.Unlock()
	if save {
		d.saveLocalServed()
	}
	ids := make([]string, 0, len(models))
	for m := range models {
		ids = append(ids, m)
	}
	sort.Strings(ids)
	if why == "" || loading {
		for _, m := range ids {
			if f := failing[localServedID(m)]; f.blocks(now) {
				d.holdLocalAgents(ctx, m, localLoadHold(m, f, now))
				continue
			}
			d.clearLocalHolds(ctx, m)
		}
		if why == "" {
			if wasDown {
				d.deliverLocal(ctx, name) // the doorbells that waited for it (localWakeStep)
			}
			if wasDown && wasTold {
				d.announceLocal(ctx, name, notice.Notify, say.Say("The local engine {engine} is back", name),
					say.Say("It answers again at {url}: new work may pick its models, and agents that waited for it go back to it.", spec.HealthURL()))
			}
		}
		return
	}
	if off {
		return // nothing is wrong, and nothing starts it
	}
	if !down {
		// Asleep. A hold left from when it was down, or from before a restart, would keep off the very work that starts it.
		for _, m := range ids {
			d.clearLocalHolds(ctx, m)
		}
		return
	}
	if v.fails > 0 {
		why = "it did not start: " + v.failWhy
	}
	for _, m := range ids {
		if v.loadFail != nil {
			d.holdLocalAgents(ctx, m, localLoadHold(m, v.loadFail, now))
			continue
		}
		d.holdLocalAgents(ctx, m, localHoldFor(m, why, v.downUntil(now).Sub(now)))
	}
	if !tell {
		return
	}
	title := say.Say("The local engine {engine} is not answering", name)
	body := say.Say("Its server at {url} gives: {why}. Picks skip its models and agents on them move to the next model of their chain (`limits.auto`) until it answers again; check the server on the machine that runs it.",
		spec.HealthURL(), why)
	if f := v.loadFail; f != nil {
		title = say.Say("The local engine {engine} could not load its model", name)
		switch {
		case len(spec.Stop) == 0:
			body = say.Say("It says: {reason}. New work goes to other models. It has no stop command, so its server may go on trying by itself.", f.Why)
		case f.FreeMiB > 0:
			body = say.Say("It says: {reason}. New work goes to other models, and it is tried again once more GPU memory is free: closing other programs helps.", f.Why)
		default:
			body = say.Say("It says: {reason}. New work goes to other models, and it is tried again later, when work needs it.", f.Why)
		}
	} else if v.fails > 0 {
		_, state := v.state(now)
		title = say.Say("The local engine {engine} does not start", name)
		body = say.Say("It {state}, and at most every {minutes} min after that. Picks skip its models and agents on them move to the next model of their chain (`limits.auto`) until it answers again; check the server on the machine that runs it.",
			state, int(localRetryMax.Minutes()))
	}
	d.announceLocal(ctx, name, notice.Error, title, body)
}

// localProbeClient follows no redirect: a probe stays on the address the setting names (settings.privateURL).
var localProbeClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func localGet(ctx context.Context, u string, timeout time.Duration) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, nil, err
	}
	resp, err := localProbeClient.Do(req) //nolint:gosec // G107: the URL is the user's engine, validated loopback/private (settings.privateURL)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, body, nil
}

// engineProbe is one reading of an engine: why it can't take work ("" when it can), how far its load is (0 unknown)
// and, when it is up, its models, slots, and (for multi-model routers) per-model residency.
type engineProbe struct {
	served        map[string]settings.LocalModel
	slots         int
	why           string
	percent       float64
	loaded        map[string]bool
	hasLoadedInfo bool
	llamaRouter   bool
	vramMiB       int64
	noAnswer      bool // nothing answered at all
	refused       bool // nothing listens on its port
}

// nothingLoaded is the one model of a server that answers and says the model is not in memory; "" otherwise. known is what
// the server listed before, for an answer without its list. A server of several models loads each at its first request
// (loadOnRequest).
func (p engineProbe) nothingLoaded(known map[string]settings.LocalModel) string {
	served := p.served
	if len(served) == 0 {
		served = known
	}
	if p.why != "" || !p.hasLoadedInfo || len(p.loaded) > 0 || len(served) != 1 {
		return ""
	}
	for id := range served {
		return id
	}
	return ""
}

// probeEngine reads an engine's health (up when it answers 200 and does not say its model is loading,
// localLoadingReason) and, when it is up, its models and slots.
func probeEngine(ctx context.Context, spec settings.LocalEngine) engineProbe {
	code, body, err := localGet(ctx, spec.HealthURL(), localProbeTimeout)
	if err != nil {
		refused := errors.Is(err, syscall.ECONNREFUSED)
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		// Without the address: an agent reads this.
		var op *net.OpError
		var dns *net.DNSError
		if errors.As(err, &dns) {
			err = errors.New("its address does not resolve")
		} else if errors.As(err, &op) {
			err = op.Err
		}
		return engineProbe{why: firstLineOf(err.Error(), 200), noAnswer: true, refused: refused}
	}
	if code == http.StatusNotFound && spec.Health == "" {
		// Ollama and LM Studio serve no `/health`: one that lists its models is up.
		if served, slots, rinfo := discoverEngine(ctx, spec, true); len(served) > 0 {
			return engineProbe{served: served, slots: slots, loaded: rinfo.loaded, hasLoadedInfo: rinfo.hasLoadedInfo, llamaRouter: rinfo.llamaRouter, vramMiB: rinfo.vramMiB}
		}
		return engineProbe{why: "HTTP 404 from /health, and /v1/models lists no model"}
	}
	if why := localLoadingReason(code, body); why != "" {
		var load struct {
			Percent float64 `json:"percent"`
		}
		_ = json.Unmarshal(body, &load) // Basalt's; an engine that says nothing leaves it 0
		return engineProbe{why: why, percent: load.Percent}
	}
	if code != http.StatusOK {
		return engineProbe{why: fmt.Sprintf("HTTP %d", code)}
	}
	served, slots, rinfo := discoverEngine(ctx, spec, false)
	var health struct {
		Loaded *bool `json:"loaded"`
	}
	if json.Unmarshal(body, &health) == nil && health.Loaded != nil && !*health.Loaded {
		rinfo.loaded, rinfo.hasLoadedInfo = map[string]bool{}, true // it answers with its model out of memory (Basalt)
	}
	return engineProbe{served: served, slots: slots, loaded: rinfo.loaded, hasLoadedInfo: rinfo.hasLoadedInfo, llamaRouter: rinfo.llamaRouter, vramMiB: rinfo.vramMiB}
}

// localLoadingReason reports whether an engine's health response means its model is still loading: Basalt's
// `"loading": true`, a `"loaded": false` from one that does not say whether it loads, or an HTTP 503 whose body says it
// is loading (llama-server). `"loaded": false` beside `"loading": false` is an engine that answers with its model out
// of memory (Basalt after its own idle time, or once its worker crashed): it loads at the next request, so it is up.
// Read as loading it was waited on for a load nobody had asked for, then restarted as stuck.
func localLoadingReason(code int, body []byte) string {
	if code == http.StatusOK || code == http.StatusServiceUnavailable {
		var health struct {
			Loaded  *bool `json:"loaded"`
			Loading *bool `json:"loading"`
		}
		if json.Unmarshal(body, &health) == nil {
			if health.Loading != nil && *health.Loading {
				return localLoadingWhy
			}
			if health.Loading != nil {
				return ""
			}
			if health.Loaded != nil && !*health.Loaded {
				return localLoadingWhy
			}
		}
	}
	if code == http.StatusServiceUnavailable && localLoadingBody(body) {
		return localLoadingWhy
	}
	return ""
}

func localLoadingBody(body []byte) bool {
	s := strings.ToLower(string(body))
	return strings.Contains(s, "loading model") || strings.Contains(s, "is loading") || strings.Contains(s, "\"loading\"")
}

// discoverEngine reads what an engine serves: `/v1/models` (Basalt adds each model's window, inputs, efforts and
// slots; llama-server its `meta.n_ctx_train` and router `status.value`), then llama-server's `/props` for its slots,
// window and vision, and Ollama/LM Studio residency APIs when applicable. Nil when the engine lists nothing readable.
func discoverEngine(ctx context.Context, spec settings.LocalEngine, health404 bool) (map[string]settings.LocalModel, int, routerLoadedInfo) {
	code, body, err := localGet(ctx, strings.TrimRight(spec.URL, "/")+"/models", localProbeTimeout)
	if err != nil || code != http.StatusOK {
		return nil, 0, routerLoadedInfo{}
	}
	var list struct {
		Data []struct {
			ID            string `json:"id"`
			ContextLength int    `json:"context_length"`
			Meta          struct {
				NCtx      int `json:"n_ctx"`
				NCtxTrain int `json:"n_ctx_train"`
			} `json:"meta"`
			Architecture struct {
				Input []string `json:"input_modalities"`
			} `json:"architecture"`
			Reasoning struct {
				Efforts []string `json:"supported_efforts"`
			} `json:"reasoning"`
			Basalt struct {
				Slots int `json:"slots"`
			} `json:"basalt"`
			Status struct {
				Value    string `json:"value"`
				Failed   bool   `json:"failed"`
				ExitCode int    `json:"exit_code"`
			} `json:"status"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &list) != nil || len(list.Data) == 0 {
		return nil, 0, routerLoadedInfo{}
	}
	out := map[string]settings.LocalModel{}
	slots := 0
	var rinfo routerLoadedInfo
	for _, m := range list.Data {
		if m.ID == "" {
			continue
		}
		lm := settings.LocalModel{Context: m.ContextLength, Images: slices.Contains(m.Architecture.Input, "image")}
		if lm.Context == 0 {
			lm.Context = max(m.Meta.NCtx, 0)
		}
		for _, e := range m.Reasoning.Efforts {
			if slices.Contains(settings.Efforts, e) {
				lm.Efforts = append(lm.Efforts, e)
			}
		}
		out[m.ID] = lm
		slots = max(slots, m.Basalt.Slots)
		if m.Status.Value != "" {
			if rinfo.loaded == nil {
				rinfo.loaded = map[string]bool{}
			}
			rinfo.hasLoadedInfo, rinfo.llamaRouter = true, true
			if strings.EqualFold(m.Status.Value, "loaded") {
				rinfo.loaded[m.ID] = true
			}
			if m.Status.Failed {
				if rinfo.failed == nil {
					rinfo.failed = map[string]int{}
				}
				rinfo.failed[m.ID] = m.Status.ExitCode
			}
		}
	}
	if slots == 0 { // llama-server: its slots and per-slot window are in /props
		if code, body, err := localGet(ctx, spec.Root()+"/props", localProbeTimeout); err == nil && code == http.StatusOK {
			var props struct {
				TotalSlots int `json:"total_slots"`
				Gen        struct {
					NCtx int `json:"n_ctx"`
				} `json:"default_generation_settings"`
				Modalities struct {
					Vision bool `json:"vision"`
				} `json:"modalities"`
			}
			if json.Unmarshal(body, &props) == nil {
				slots = props.TotalSlots
				for id, m := range out {
					if props.Gen.NCtx > 0 {
						m.Context = props.Gen.NCtx
					}
					m.Images = m.Images || props.Modalities.Vision
					out[id] = m
				}
			}
		}
	}
	if !rinfo.hasLoadedInfo {
		rinfo = probeRouterResidency(ctx, spec, out, health404)
	}
	return out, slots, rinfo
}

// readEngineActivity reads whether an engine is serving now and a counter that moves with each request: Basalt's
// `/metrics` (`live.state`, `totals.requests`), else llama-server's `/slots` (`is_processing`, the highest task id).
// An engine with neither reads as idle with no counter: only the daemon's own agents then keep it awake.
func readEngineActivity(ctx context.Context, spec settings.LocalEngine) (busy int, counter int64, ok bool) {
	if code, body, err := localGet(ctx, spec.Root()+"/metrics", localProbeTimeout); err == nil && code == http.StatusOK {
		var m struct {
			Live *struct {
				State string `json:"state"`
			} `json:"live"`
			Totals *struct {
				Requests int64 `json:"requests"`
			} `json:"totals"`
		}
		if json.Unmarshal(body, &m) == nil && m.Live != nil && m.Totals != nil {
			switch m.Live.State {
			case "", "idle", "asleep", "unloaded": // the last two: the model is out of memory, no request is served
			default:
				busy = 1 // a word, not a count: at least one request is being served
			}
			return busy, m.Totals.Requests, true
		}
	}
	if code, body, err := localGet(ctx, spec.Root()+"/slots", localProbeTimeout); err == nil && code == http.StatusOK {
		var slots []struct {
			IDTask       int64 `json:"id_task"`
			IsProcessing bool  `json:"is_processing"`
		}
		if json.Unmarshal(body, &slots) == nil && len(slots) > 0 {
			for _, s := range slots {
				if s.IsProcessing {
					busy++
				}
				counter = max(counter, s.IDTask)
			}
			return busy, counter, true
		}
	}
	return 0, 0, false
}

// startWake starts an engine (its `start` command, then a wait for its model to load) unless one start is already
// running, and returns the channel closed when it ends. Nil when the engine can't be started.
func (d *Daemon) startWake(name string) chan struct{} { return d.startWakeFor(name, "") }

// startWakeFor is startWake for an agent that leaves its engine for this one: it does not count as a user of the engine
// a swap stops.
func (d *Daemon) startWakeFor(name, leaving string) chan struct{} {
	lr := &d.rt.local
	lr.mu.Lock()
	e := lr.engines[name]
	if e == nil || lr.off[name] || len(e.spec.Start) == 0 {
		lr.mu.Unlock()
		return nil
	}
	if e.waking != nil {
		ch := e.waking
		lr.mu.Unlock()
		return ch
	}
	if !e.failed.IsZero() {
		if d.now().Before(e.failed.Add(localRetryIn(e.fails))) {
			lr.mu.Unlock()
			return nil
		}
		e.restarted = false // a new try may restart a load that is still stuck
	}
	if e.loadFail.blocks(d.now()) {
		lr.mu.Unlock()
		return nil
	}
	if e.loadFail != nil {
		e.restarted = false
	}
	ch := make(chan struct{})
	e.waking, e.wakeSince, e.deferWhy = ch, d.now(), ""
	spec, stopping := e.spec, e.stopDone
	lr.mu.Unlock()
	started := d.goBG(func() {
		ctx, cancel := d.stopCtx()
		defer cancel()
		if stopping != nil { // a stop still runs: the engine may answer until it ends, so the start waits for it
			select {
			case <-stopping:
			case <-ctx.Done():
			}
		}
		relSwap, swapErr := d.swapPoolFor(ctx, name, leaving)
		var err error
		var runningPeers []string
		if swapErr != nil {
			err = swapErr
		} else {
			// Snapshot any same-host auto peers still UP beside us (we didn't stop them because we thought they fit).
			for _, v := range d.localViews() {
				if v.name != name && v.up && v.spec.GPU == "" && engineHostKey(v.spec) == engineHostKey(spec) {
					runningPeers = append(runningPeers, v.name)
				}
			}
			err = d.runWake(ctx, name, spec)
		}
		var le *loadErr
		if errors.As(err, &le) && ctx.Err() == nil {
			d.endFailedLoad(ctx, name, spec) // before the GPU is another engine's turn
			if d.makeRoom(ctx, name, le) && !d.engineOff(name) {
				le, err = nil, d.runWake(ctx, name, spec)
				if errors.As(err, &le) && ctx.Err() == nil {
					d.endFailedLoad(ctx, name, spec)
				}
			}
		}
		relSwap(err == nil)
		lr.mu.Lock()
		if lr.off[name] {
			err = errEngineOff // however its start ended: the stop of the turn-off may have run before the engine was up
		}
		if e := lr.engines[name]; e != nil {
			e.waking, stopping = nil, e.stopDone
			if err == nil {
				e.loadFail = nil
			}
			switch {
			case err == nil:
				e.lastActive = d.now()
			case swapErr != nil:
				e.deferWhy = swapErr.Error()
			case le != nil && !errors.Is(err, errEngineOff):
				if ctx.Err() == nil {
					e.loadFail = e.loadFail.next(d.now(), le.why, le.freeMiB)
				}
			case !errors.Is(err, errEngineOff):
				e.failed, e.failWhy = d.now(), firstLineOf(err.Error(), 300)
				e.fails++
			}
		}
		lr.mu.Unlock()
		close(ch)
		if errors.Is(err, errEngineOff) {
			// Its stop may have run before its start took effect: once more, or it would hold the GPU it was asked to leave.
			if stopping != nil {
				select {
				case <-stopping:
				case <-ctx.Done():
				}
			}
			d.stopEngine(name, err.Error(), 0)
			return
		}
		if swapErr != nil {
			d.log.Info("local engine swap deferred", "engine", name, "why", swapErr)
			return
		}
		if err != nil {
			// A command that could not run, or a daemon that stops, says nothing about the GPU.
			var notRun *exec.Error
			var noFile *os.PathError
			if ctx.Err() == nil && !errors.As(err, &notRun) && !errors.As(err, &noFile) && !strings.Contains(err.Error(), wslInteropTimeout) {
				if le == nil || shortOfGPU(le.why) {
					d.recordStartFailureBesidePeers(name, runningPeers)
				}
			}
			if le != nil {
				d.saveLocalServed()
			}
			d.log.Warn("starting a local engine", "engine", name, "err", err)
			d.markLocalDown(name, err.Error())
			d.pokeLocal() // the probe holds its agents and tells the user, as for any engine down
			return
		}
		d.log.Info("local engine started", "engine", name)
		d.pokeLocal()
		d.deliverLocal(ctx, name) // the doorbells that waited for it
	})
	if !started {
		lr.mu.Lock()
		if e := lr.engines[name]; e != nil && e.waking == ch {
			e.waking = nil
		}
		lr.mu.Unlock()
		close(ch)
	}
	return ch
}

// endFailedLoad runs the `stop` of an engine meshd started whose model did not load: a supervisor that keeps starting its
// server again, or a server that is stuck, would hold the GPU for nothing.
func (d *Daemon) endFailedLoad(ctx context.Context, name string, spec settings.LocalEngine) {
	lr := &d.rt.local
	lr.mu.Lock()
	e := lr.engines[name]
	ours := e != nil && e.startedByMesh && e.stopDone == nil
	lr.mu.Unlock()
	if !ours || len(spec.Stop) == 0 {
		return
	}
	d.log.Info("stopping a local engine whose model did not load", "engine", name)
	err := stopEngineCommand(ctx, spec.Stop)
	if err != nil {
		d.log.Warn("stopping a local engine whose model did not load", "engine", name, "err", err)
		return
	}
	lr.mu.Lock()
	if e := lr.engines[name]; e != nil {
		e.startedByMesh = false
	}
	lr.mu.Unlock()
}

// errEngineOff ends a start whose engine was turned off (`local.off`, a GPU hold) while it ran: no failure of its own.
var errEngineOff = errors.New("it was turned off while it started")

func (d *Daemon) engineOff(name string) bool {
	d.rt.local.mu.Lock()
	defer d.rt.local.mu.Unlock()
	return d.rt.local.off[name]
}

// startEngineCommand runs an engine's `start`, up to localStartTries times: one run through WSL interop (a Windows
// engine's script) fails before it begins while the WSL kernel is short of contiguous memory (wslInteropTimeout).
// Starting is idempotent. An engine turned off meanwhile is not started.
func (d *Daemon) startEngineCommand(ctx context.Context, name string, argv []string) error {
	for try := 1; ; try++ {
		if d.engineOff(name) {
			return errEngineOff
		}
		err := runEngineCommand(ctx, argv)
		if err == nil {
			return nil
		}
		d.log.Warn("a local engine's start command failed", "engine", name, "try", try, "err", err)
		if try == localStartTries {
			return fmt.Errorf("its start command failed: %w", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(localStartRetry):
		}
	}
}

// stopEngineCommand runs an engine's `stop`, once more when it fails: a server giving back gigabytes of memory can
// outlive its kill by seconds, and its script then reports it as still running.
func stopEngineCommand(ctx context.Context, argv []string) error {
	err := runEngineCommand(ctx, argv)
	if err == nil {
		return nil
	}
	select {
	case <-ctx.Done():
		return err
	case <-time.After(localStartRetry):
	}
	return runEngineCommand(ctx, argv)
}

// runWake runs an engine's `start` and waits for it to answer with its model loaded, for as long as the load advances
// (localWakeTimeout, localLoadMax). A server that answers with nothing in memory is asked for one token first, and one that
// stops answering while it loads has failed (localload.go). A *loadErr when the command ran and the model did not load. A loading engine is not started again: it is waited on, and a stuck load is
// restarted once (stop+start) when the engine can be restarted.
func (d *Daemon) runWake(ctx context.Context, name string, spec settings.LocalEngine) error {
	lr := &d.rt.local
	// noteLoad records a load's percent and returns when it last advanced.
	noteLoad := func(percent float64) time.Time {
		lr.mu.Lock()
		defer lr.mu.Unlock()
		e := lr.engines[name]
		if e == nil {
			return time.Time{}
		}
		e.noteLoading(percent, d.now())
		return e.progressAt
	}
	var beforeGPUs []gpuMem
	if spec.OnHost() {
		beforeGPUs = readHostGPUs(ctx) // what was free, if the load turns out short of it
	}
	failed := func(why string) error { return &loadErr{why: why, freeMiB: freeGPUMiB(beforeGPUs)} }
	said := logBefore(spec)
	// up settles a server that answers: done, and noted as up, when its model is loaded, with an error when it can't be. Not
	// done: look again.
	up := func(p engineProbe) (bool, error) {
		lr.mu.Lock()
		id := ""
		if e := lr.engines[name]; e != nil {
			id = p.nothingLoaded(e.served)
		}
		lr.mu.Unlock()
		if id != "" {
			d.markLocalUse(name)
			answer, err := askOneToken(ctx, spec, id, localWakeTimeout)
			d.markLocalUse(name)
			if err != nil {
				return false, nil
			}
			if answer != "" {
				return true, failed(answer)
			}
			if p = probeEngine(ctx, spec); p.why != "" {
				return false, nil
			}
		}
		lr.mu.Lock()
		hadFail := false
		if e := lr.engines[name]; e != nil {
			hadFail, e.loadFail = e.loadFail != nil, nil
		}
		lr.mu.Unlock()
		d.noteEngineProbe(ctx, name, p)
		if hadFail {
			d.saveLocalServed() // or a restart would read the old failure back
		}
		return true, nil
	}
	p := probeEngine(ctx, spec)
	if p.why == "" {
		if done, err := up(p); err != nil {
			return err
		} else if done {
			return nil // up already (started by hand meanwhile)
		}
		p.why = localLoadingWhy // it answers, and its model is not ready: waited for, not started again
	}
	from := d.now()
	startedAt := from // before the start command: some return only once the model is loaded
	measure := false
	if p.why == localLoadingWhy {
		d.log.Info("waiting for a local engine to load", "engine", name)
		if at := noteLoad(p.percent); !at.IsZero() {
			from = at
		}
		lr.mu.Lock()
		if e := lr.engines[name]; e != nil && !e.loadingSince.IsZero() {
			startedAt = e.loadingSince
		}
		lr.mu.Unlock()
	} else {
		measure = len(beforeGPUs) > 0 && len(d.localViews()) >= 2
		d.log.Info("starting a local engine", "engine", name)
		if err := d.startEngineCommand(ctx, name, spec.Start); err != nil {
			return err
		}
		lr.mu.Lock()
		if e := lr.engines[name]; e != nil {
			e.startedByMesh = true
		}
		lr.mu.Unlock()
		d.saveLocalServed()
		from = d.now()
	}
	noteWakeDur := func() {
		dur := min(max(d.now().Sub(startedAt), 5*time.Second), localLoadMax)
		lr.mu.Lock()
		if e := lr.engines[name]; e != nil {
			e.lastWakeDur = dur
		}
		lr.mu.Unlock()
		if measure {
			d.recordEngineVRAMDelta(name, beforeGPUs, readHostGPUs(ctx))
		}
	}
	// wait returns why the engine is still not up once nothing advanced for localWakeTimeout, "" when it is.
	wait := func(from time.Time) (string, error) {
		end := from.Add(localLoadMax)
		seen, refused := false, 0 // it was loading; polls in a row that found nothing on its port
		var silent time.Time      // since when it gives no answer
		var best float64
		for {
			p := probeEngine(ctx, spec)
			if p.why == "" {
				done, err := up(p)
				if err != nil {
					return "", err
				}
				if done {
					noteWakeDur()
					return "", nil
				}
				seen, p.why = true, "it answers, but not a request"
			}
			gap := !silent.IsZero()
			switch {
			case !p.noAnswer:
				silent, refused = time.Time{}, 0
			case silent.IsZero():
				silent = d.now()
			}
			if p.refused {
				refused++
			}
			// Its server ended while it loaded: nothing on its port, no answer for long, or another load begun after a gap.
			if seen && (refused >= 2 || !silent.IsZero() && d.now().Sub(silent) >= localSilence || gap && p.why == localLoadingWhy && p.percent < best) {
				return "", failed(stoppedWhy(said, beforeGPUs))
			}
			if !silent.IsZero() && d.now().Sub(silent) >= localLogSilence {
				if s := said.last(shortMemoryRE, loadErrorRE); s != "" {
					return "", failed(s)
				}
			}
			if p.why == localLoadingWhy {
				seen, best = true, max(best, p.percent)
				if at := noteLoad(p.percent); at.After(from) {
					from = at
				}
			}
			if d.engineOff(name) {
				return p.why, errEngineOff
			}
			if now := d.now(); !now.Before(from.Add(localWakeTimeout)) || !now.Before(end) {
				return p.why, nil
			}
			select {
			case <-ctx.Done():
				return p.why, ctx.Err()
			case <-time.After(localWakePoll):
			}
		}
	}
	last, err := wait(from)
	if err != nil || last == "" {
		return err
	}
	if last != localLoadingWhy || len(spec.Stop) == 0 {
		if s := said.lastError(); s != "" {
			return failed(s)
		}
		return failed(fmt.Sprintf("it did not load in time after its start command (last: %s)", last))
	}
	// A stuck load gets one restart (stop+start), its progress counted afresh.
	lr.mu.Lock()
	again := false
	if e := lr.engines[name]; e != nil {
		again, e.restarted = e.restarted, true
		e.loadingSince = time.Time{}
	}
	lr.mu.Unlock()
	if again {
		return failed(fmt.Sprintf("its load is stuck, even after a restart (last: %s)", last))
	}
	d.log.Warn("a local engine's load is stuck; restarting it", "engine", name)
	stopErr := stopEngineCommand(ctx, spec.Stop)
	if stopErr != nil {
		d.log.Warn("a stuck local engine's stop command failed", "engine", name, "err", stopErr)
	}
	if err = d.startEngineCommand(ctx, name, spec.Start); err == nil {
		if last, err = wait(d.now()); err == nil && last == "" {
			return nil
		}
		if err == nil {
			err = failed(fmt.Sprintf("it did not load in time (last: %s)", last))
		}
	}
	var le *loadErr
	if errors.As(err, &le) {
		return err // its own words
	}
	err = fmt.Errorf("its load was stuck, and after a restart %w", err)
	if stopErr != nil {
		err = fmt.Errorf("%w; the old process may still run: its stop command failed: %v", err, stopErr)
	}
	return err
}

// localLoadPenalty is the estimated wait to load a local model before it can answer under urgent pace: 0 when an
// enabled engine serving it is already up with the model loaded (or not probed yet), else the shortest measured wake
// time (plus peer stop overhead when swapping a shared GPU, remaining when already loading) or defaultLocalLoadPenalty.
func (d *Daemon) localLoadPenalty(model string) time.Duration {
	if !isLocalModel(model) {
		return 0
	}
	now := d.now()
	views := d.localViews()
	gpus := d.cachedHostGPUs(context.Background(), views)
	var best time.Duration
	for _, v := range d.localEnginesOf(model) {
		if v.off || v.drain {
			continue
		}
		served, _, ok := d.engineServes(v, model)
		if !ok {
			continue
		}
		if (v.up && (!v.hasLoadedInfo || v.loaded[served])) || !v.probed {
			return 0
		}
		if !v.up && !v.canWake(now) {
			continue
		}
		pen := v.lastWakeDur
		if pen <= 0 {
			pen = defaultLocalLoadPenalty
		}
		if (v.loading || v.waking) && !v.startingSince.IsZero() {
			pen = max(pen-now.Sub(v.startingSince), 10*time.Second)
		}
		pen += d.poolSwapPenalty(v, views, gpus)
		if best == 0 || pen < best {
			best = pen
		}
	}
	return best
}

// wakeLocal makes sure the engine of a local model is up before a launch on it: it starts an asleep engine and waits
// for it (ctx bounds the wait, not the start). Nil when an engine serving it is up (or not probed yet); an error
// when none is enabled, or it is down and can't be started.
func (d *Daemon) wakeLocal(ctx context.Context, a *v1.Agent, model string) error {
	_, v, err := d.localEngineFor(d.store.Read(ctx), a, model)
	if err != nil {
		return err // every engine serving it is off, none does, or only a LAN one for an agent kept on this machine
	}
	if !v.stopping && (v.up || !v.probed && !v.waking) {
		return d.loadOnRequest(ctx, v, model, a.GetId())
	}
	stateErr := func() error {
		if now, ok := d.engineView(v.name); ok {
			v = now
		}
		if v.deferWhy != "" && !v.up && !v.off {
			return fmt.Errorf("local engine %s was not started: %s", v.name, v.deferWhy)
		}
		return errors.New("local " + v.says(d.now()))
	}
	if !v.waking && !v.canWake(d.now()) {
		return stateErr()
	}
	ch := d.startWakeFor(v.name, a.GetId())
	if ch == nil {
		return stateErr() // turned off, or its last start failed, since the look above
	}
	select {
	case <-ch:
	case <-ctx.Done():
		return fmt.Errorf("%w: ask again, or allow more time (%w)", stateErr(), ctx.Err())
	}
	now, ok := d.engineView(v.name)
	if !ok || !now.up || now.off {
		return stateErr()
	}
	return d.loadOnRequest(ctx, now, model, a.GetId())
}

// localWakeErr is a launch that failed because the engine of its local model did not come up: a default pick is then
// made again, without that engine (SpawnAgent, orQueue).
type localWakeErr struct{ err error }

func (e *localWakeErr) Error() string { return e.err.Error() }
func (e *localWakeErr) Unwrap() error { return e.err }

// localPassedStart is how localPassedNote begins: it ends a spawn's note, after anything else the spawn said.
const localPassedStart = "The local model it was first given"

// localPassedNote tells the caller of a pick made again what took the work, and why the local model did not.
func localPassedNote(lw *localWakeErr, a *v1.Agent) string {
	return say.Say("The local model it was first given did not load ({reason}), so {model} took it.", lineOf(lw.Error()), routePickName(a.GetKind(), orDefaultModel(a.GetModel())))
}

// localPassedWhy is why a pick of the daemon's that took another model passed over each local model rated for the
// agent's work (Agent.local_passed): the engine's reason, or that it could run and ranked below the pick. Empty when
// the agent runs on a local model, none is rated for its work, or its level is not known (no tier, no role's).
func (d *Daemon) localPassedWhy(r store.Reader, a *v1.Agent) string {
	if d.isLocal(a.Kind, a.Model) {
		return ""
	}
	need, known := workLevel(a)
	if !known {
		return ""
	}
	ck := agentJobKind(a, orDefault(a.Job, "build"))
	patient := d.leanFor(r, a.RunId, a.Repo).pace == routing.PacePatient
	cat := d.catalog(r)
	var out []string
	for _, m := range cat {
		for _, kind := range localKinds {
			rt, ok := m.Routes[kind]
			if !ok || !d.isLocal(kind, rt.ID) {
				continue
			}
			if level, rated, _ := ratingIn(cat, kind, rt.ID, ck); !rated || level < need {
				continue
			}
			why := d.localUnavailableFor(r, a.RunId, rt.ID, "", patient, false, false)
			if why == "" {
				why = "it could run, and ranked below " + routePickName(a.Kind, orDefaultModel(a.Model))
			}
			if line := rt.ID + ": " + why; !slices.Contains(out, line) {
				out = append(out, line)
			}
		}
	}
	sort.Strings(out)
	return strings.Join(out, "; ")
}

// localWakeStep holds a doorbell for an agent whose local engine does not answer, as it waits for a reset or a
// compaction: an asleep engine is started, and the doorbell waits for it; one that is off, down or backing off
// from a failed start keeps it waiting (a turn typed into a CLI whose engine is gone only fails). deliverLocal
// rings it again once an engine serving the model answers or is turned back on.
func (d *Daemon) localWakeStep(ctx context.Context, a *v1.Agent) bool {
	model := a.Model
	if a.PendingReopen != nil && a.PendingReopen.Model != "" {
		model = a.PendingReopen.Model // the reopen's model is the one the new process needs
	}
	if !d.isLocal(a.Kind, model) || stopped(a) && a.PendingReopen == nil || isAdopted(a) {
		return false
	}
	engines := d.localEnginesOf(model)
	if len(engines) == 0 {
		return false // no engine serves it: the launch or the CLI says so
	}
	for _, v := range engines {
		if !v.off && !v.stopping && (v.up || !v.probed) {
			return false // one answers (or is not probed yet), and is not being stopped
		}
	}
	if a.PendingReopen == nil {
		if msgs, err := d.store.Read(ctx).Undelivered(a.Id); err != nil || len(ringable(msgs)) == 0 {
			return false
		}
	}
	// A turn of its own on the engine it leaves is not cut by the swap, unless its reopen would cut it too (reopenAs).
	leaving := a.Id
	if a.PendingReopen != nil && a.PendingReopen.Why != stuckWhy && localTurnInFlight(a) {
		leaving = ""
	}
	r, views := d.store.Read(ctx), d.localViews()
	gpus := d.cachedHostGPUs(ctx, views)
	for _, v := range engines {
		if v.off {
			continue
		}
		if why, waits := d.poolSwapBlock(r, v, views, gpus, leaving, a.RunId, false); why != "" {
			if waits {
				d.noteSwapWaiter(v, poolPeers(v.name, views, gpus), a.RunId)
			}
			continue // another engine has its GPU: retryDoorbells asks again
		}
		if d.startWakeFor(v.name, leaving) != nil {
			break
		}
	}
	return true
}

// deliverLocal rings the agents on an engine's models once it is up.
func (d *Daemon) deliverLocal(ctx context.Context, name string) {
	agents, err := d.store.Read(ctx).ListAgents("")
	if err != nil {
		return
	}
	v, ok := d.engineView(name)
	if !ok {
		return
	}
	for _, a := range agents {
		if !stopped(a) && d.servedBy(a.Kind, a.Model, v) {
			d.deliverSoon(a.Id)
		}
	}
}

// stopEngine runs an engine's `stop` in the background (turned off, or idle); an engine with none is left as is.
// idleFor > 0 is an idle stop: it runs only while no wake runs, no reservation keeps the engine running and nothing
// used it for that long, checked under the same lock a wake starts under, so a pick that just woke it is never cut off.
func (d *Daemon) stopEngine(name, why string, idleFor time.Duration) {
	lr := &d.rt.local
	lr.mu.Lock()
	e := lr.engines[name]
	if e == nil || len(e.spec.Stop) == 0 || e.stopDone != nil ||
		(idleFor > 0 && (e.waking != nil || lr.reserved[name] != "" || d.now().Sub(e.lastActive) < idleFor)) {
		lr.mu.Unlock()
		return
	}
	done := make(chan struct{})
	e.stopDone = done
	argv := e.spec.Stop
	lr.mu.Unlock()
	d.goBG(func() {
		ctx, cancel := d.stopCtx()
		defer cancel()
		d.log.Info("stopping a local engine", "engine", name, "why", why)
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
			d.log.Warn("stopping a local engine", "engine", name, "err", err)
			d.announceLocal(ctx, name, notice.Error, say.Say("The local engine {engine} did not stop", name),
				say.Say("Its stop command failed: {error}. It may still hold the GPU; the apps show its state from the probe.", firstLineOf(err.Error(), 300)))
		}
		d.pokeLocal()
	})
}

// runEngineCommand runs a start or stop command with no shell, bounded by localCmdTimeout.
func runEngineCommand(ctx context.Context, argv []string) error {
	if len(argv) == 0 {
		return errors.New("no command")
	}
	ctx, cancel := context.WithTimeout(ctx, localCmdTimeout)
	defer cancel()
	var out bytes.Buffer
	cmd := proc.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // G204: the host's own `local.engines` command (host-only setting), run with no shell
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		s := strings.TrimSpace(out.String())
		if strings.Contains(s, wslInteropTimeout) {
			return fmt.Errorf("%w: %s (%s)", err, firstLineOf(s, 300), wslInteropHint)
		}
		if s != "" {
			return fmt.Errorf("%w: %s", err, firstLineOf(s, 300))
		}
		return err
	}
	return nil
}

// wslInteropTimeout is what WSL prints when a Windows program it was asked to run never connected back. On the host
// where it was diagnosed the cause was the WSL kernel being out of 512 KB contiguous blocks for the new channel's
// ring (`page allocation failure: order:7` in `vmbus_alloc_ring`); a retry seconds later often fails the same way.
const (
	wslInteropTimeout = "accept4 failed 110"
	wslInteropHint    = "WSL could not open its connection to Windows: the WSL kernel is likely short of contiguous " +
		"memory; docs/install.md, \"Windows (WSL)\", has the fix"
)

// holdLocalAgents holds a local model whose engine is down and marks each agent on it with a turn in flight
// (working or starting) as at a limit, so the limit pass moves it on. After a load that failed (localload.go), one that is
// idle with mail or a prompt waiting is marked too, and so is a root: it would wait for a model that does not come, and at
// its limit its chat says why and what else can take over. A root is otherwise left alone, its model being the user's. An agent
// already at that limit (a brief localFailHold hold, say) is re-held too, so its own (kind, account) row gets the long
// hold instead of expiring back onto a dead engine. An idle agent is left alone: its next turn fails on the connection
// and localFailHold moves it then. The hold lasts as long as rl says and is renewed each probe.
func (d *Daemon) holdLocalAgents(ctx context.Context, model string, rl *adapterv1.RateLimited) {
	r := d.store.Read(ctx)
	agents, err := r.ListAgents("")
	if err != nil {
		return
	}
	dur, _ := time.ParseDuration(rl.ResetIn)
	until := d.now().Add(dur)
	noLoad := d.localLoadFail(model) != nil
	stops := func(r store.Reader, a *v1.Agent) bool {
		if a.Model != model || a.PendingReopen != nil || a.Role == v1.AgentRole_AGENT_ROLE_ROOT && (!noLoad || isAdopted(a)) {
			return false
		}
		if localTurnInFlight(a) || a.State == v1.AgentState_AGENT_STATE_LIMITED {
			return true
		}
		if !noLoad || a.State != v1.AgentState_AGENT_STATE_IDLE {
			return false
		}
		msgs, err := r.Undelivered(a.Id)
		queued, qerr := r.QueuedPrompts(a.Id)
		return err == nil && qerr == nil && len(ringable(msgs))+len(queued) > 0
	}
	// The model itself, on the default login: a pick checks this hold, so the model stays skipped across a restart.
	if err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		return tx.PutModelLimit(opencode.Kind, "", model, until)
	}); err != nil && ctx.Err() == nil {
		d.log.Warn("holding a local model", "model", model, "err", err)
	}
	for _, a := range agents {
		if !d.isLocal(a.Kind, a.Model) || !stops(r, a) {
			continue
		}
		mu := d.agentLock(a.Id)
		mu.Lock()
		err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
			cur, err := tx.GetAgent(a.Id)
			if err != nil || !stops(tx.Reader, cur) {
				return nil
			}
			ev := &adapterv1.AgentEvent{Time: timestamppb.New(tx.Now()),
				Kind: &adapterv1.AgentEvent_RateLimited{RateLimited: rl}}
			return d.applyEvents(tx, cur, []*adapterv1.AgentEvent{ev})
		})
		mu.Unlock()
		if err != nil && ctx.Err() == nil {
			d.log.Warn("holding an agent on a local model", "agent", a.Name, "model", model, "err", err)
		}
	}
}

// localTurnInFlight reports whether an agent is in a turn that needs its model's engine now.
func localTurnInFlight(a *v1.Agent) bool {
	return a.State == v1.AgentState_AGENT_STATE_WORKING || a.State == v1.AgentState_AGENT_STATE_STARTING
}

// clearLocalHolds lifts every active hold on a local model (any CLI, any account): its engine answers, so the limit
// pass takes the agents that waited for it back to it. A hold is ended in place, not deleted: a missing row reads as
// a limit nothing recorded and is held again (store.ReviseModelLimit).
func (d *Daemon) clearLocalHolds(ctx context.Context, model string) {
	r := d.store.Read(ctx)
	now := d.now()
	var held []store.ModelLimit
	for _, kind := range localKinds {
		limits, err := r.ModelLimits(kind)
		if err != nil {
			continue
		}
		for _, l := range limits {
			if l.Model == model && l.Until.After(now) {
				held = append(held, l)
			}
		}
	}
	if len(held) == 0 {
		return
	}
	if err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		for _, l := range held {
			if _, err := tx.ReviseModelLimit(l.Kind, l.Account, l.Model, now, tx.Now()); err != nil {
				return err
			}
		}
		return nil
	}); err != nil && ctx.Err() == nil {
		d.log.Warn("lifting a local model's hold", "model", model, "err", err)
	}
}

// announceLocal tells the user of a local engine going down, coming back or failing to stop.
func (d *Daemon) announceLocal(ctx context.Context, name, kind, title, body string) {
	d.tellHostNotice(ctx, &notice.Notice{Kind: kind, Title: title, Body: body, Tag: "local:" + name})
}

// localLaunchEnv sets what a launch on a local model needs, by CLI: for OpenCode and Codex the daemon-only variable
// that carries the engine to the adapter (which writes the launch's provider config and strips the variable); for
// Claude Code the Anthropic endpoint, a placeholder key and the model on every tier (claudeGatewayEnv). Nothing for another
// model. An error when no enabled engine
// serves it: the launch must fail, or the CLI would send the turn to its own vendor under the served id.
func (d *Daemon) localLaunchEnv(r store.Reader, a *v1.Agent, kind, model string, env map[string]string, headless bool) error {
	if !d.isLocal(kind, model) {
		return nil
	}
	spec, v, err := d.localEngineFor(r, a, model)
	if err != nil {
		return err
	}
	if !v.spec.OnHost() {
		// The pick judged the model before the engine was resolved (a wake may have changed what each engine
		// lists): a repo kept from free models never goes to a LAN engine.
		if off := d.freeModelsOff(r, a.Repo); off != "" {
			return fmt.Errorf("local engine %s is on the LAN, and %s is kept from free models (`repos.no_free_models`)", v.name, off)
		}
	}
	// A headless compaction records only a LAN engine: it never makes the agent's running process count as trusted.
	if !headless || !v.spec.OnHost() {
		d.bindLocalAgent(a.Id, model, v.spec.OnHost())
	}
	if !headless && engineSlots(v) <= 1 {
		env[adapter.LocalSoloEnv] = "1"
	}
	switch kind {
	case claude.Kind:
		claudeGatewayEnv(env, v.spec.Root(), "local", spec.ServedID, int64(spec.Context))
	case opencode.Kind, codex.Kind:
		b, err := json.Marshal(spec)
		if err != nil {
			return err
		}
		key := opencode.LocalModelEnv
		if kind == codex.Kind {
			key = codex.LocalModelEnv
		}
		env[key] = string(b)
	}
	return nil
}

// localBareModel is the id a CLI is launched with: the id its engine serves it by (an alias of the catalog's, for
// some) for Claude Code and Codex (the provider is in the launch's config), the `local/` id for OpenCode (its provider
// is `local`).
func (d *Daemon) localBareModel(ctx context.Context, a *v1.Agent, model string) string {
	if (a.Kind == claude.Kind || a.Kind == codex.Kind) && isLocalModel(model) {
		if spec, _, err := d.localEngineFor(d.store.Read(ctx), a, model); err == nil {
			return spec.ServedID
		}
		return localServedID(model)
	}
	return model
}

// localEnginesInfoAll is every engine for the apps: each configured one with its state and models, then the ones found
// on the machine that `local.engines` does not name. It holds server addresses: Hello gives it to no agent, and the
// hold calls strip the address for one.
func (d *Daemon) localEnginesInfoAll(ctx context.Context) []*v1.LocalEngine {
	r := d.store.Read(ctx)
	now := d.now()
	views := d.localViews()
	gpus := d.cachedHostGPUs(ctx, views)
	d.rt.local.mu.Lock()
	swapping := map[string]string{} // engine being stopped → the one that takes its GPU
	for target, out := range d.rt.local.poolSwapping {
		for _, n := range out {
			swapping[n] = target
		}
	}
	d.rt.local.mu.Unlock()
	var out []*v1.LocalEngine
	for _, v := range views {
		le := &v1.LocalEngine{Name: v.name, Url: v.spec.URL, Slots: int32(engineSlots(v)), Busy: int32(d.localBusy(r, v, "")), //nolint:gosec // G115: slots and agents are small counts
			CanStop: len(v.spec.Stop) > 0, CanStart: len(v.spec.Start) > 0, VramMib: v.vramMiB}
		peers := poolPeers(v.name, views, gpus)
		if len(peers) > 0 {
			le.GpuPool = gpuPoolLabel(v, peers)
			for _, p := range peers {
				le.Excludes = append(le.Excludes, p.name)
			}
			le.SwappingTo = swapping[v.name]
		}
		d.localHoldInfo(r, v, le)
		le.KeptFor = d.orderSnapshot(r).keptFor()
		le.State, le.Reason = v.state(now)
		ids := make([]string, 0, len(v.models))
		for id := range v.models {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			loaded := v.up && (!v.hasLoadedInfo || v.loaded[id])
			le.Models = append(le.Models, &v1.LocalEngineModel{Id: id, Context: int64(v.models[id].Context), Images: v.models[id].Images,
				Loaded: loaded, CatalogModel: d.catalogModelForServed(id)})
		}
		out = append(out, le)
	}
	d.rt.local.mu.Lock()
	found := append([]localFound(nil), d.rt.local.found...)
	d.rt.local.mu.Unlock()
	for _, f := range found {
		le := &v1.LocalEngine{Name: f.name, Url: f.url, State: v1.LocalEngineState_LOCAL_ENGINE_STATE_FOUND,
			Reason: "found on this machine: add it to use its models"}
		for _, id := range f.models {
			le.Models = append(le.Models, &v1.LocalEngineModel{Id: id})
		}
		out = append(out, le)
	}
	return out
}

// detectLocal looks for model servers on this machine's usual ports that `local.engines` does not name, every
// localDetectEvery while `local.detect` is on. What it finds is only shown: loopback ports are reachable by every
// user of the machine, so nothing is routed until the user adds it.
func (d *Daemon) detectLocal(ctx context.Context, r store.Reader) {
	on := true
	if v, err := d.Setting(r, "local.detect"); err == nil {
		if b, ok := v.(bool); ok {
			on = b
		}
	}
	lr := &d.rt.local
	lr.mu.Lock()
	due := d.now().Sub(lr.lastDetect) >= localDetectEvery
	if !on {
		lr.found = nil
	}
	if !on || !due {
		lr.mu.Unlock()
		return
	}
	lr.lastDetect = d.now()
	taken := map[string]bool{}
	names := map[string]bool{}
	for name, e := range lr.engines {
		names[name] = true
		if u, err := url.Parse(e.spec.URL); err == nil {
			taken[u.Port()] = true
		}
	}
	lr.mu.Unlock()
	var found []localFound
	for _, port := range localDetectPorts {
		p := fmt.Sprint(port)
		if taken[p] {
			continue
		}
		base := "http://127.0.0.1:" + p + "/v1"
		code, body, err := localGet(ctx, base+"/models", time.Second)
		if err != nil || code != http.StatusOK {
			continue
		}
		var list struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if json.Unmarshal(body, &list) != nil || len(list.Data) == 0 {
			continue
		}
		f := localFound{url: base, name: detectedName(ctx, port, "http://127.0.0.1:"+p)}
		for n := 2; names[f.name]; n++ {
			f.name = fmt.Sprintf("%s-%d", strings.TrimSuffix(f.name, fmt.Sprintf("-%d", n-1)), n)
		}
		names[f.name] = true
		for _, m := range list.Data {
			if m.ID != "" {
				f.models = append(f.models, m.ID)
			}
		}
		found = append(found, f)
	}
	lr.mu.Lock()
	lr.found = found
	lr.mu.Unlock()
}

// detectedName is the name a found engine would be added under: the service its health names (Basalt says
// `"service": "basalt"`), else the usual server of its port.
func detectedName(ctx context.Context, port int, root string) string {
	if s := healthService(ctx, root+"/health"); s != "" {
		return s
	}
	switch port {
	case 11434:
		return "ollama"
	case 1234:
		return "lmstudio"
	case 8000:
		return "vllm"
	}
	return "llama"
}

// localDownReason is why an agent can't run on a local model now (a kept model, or a move onto one): no engine on
// this host serves it, or every engine that does is off or down and can't be started. Empty otherwise: an asleep
// engine counts (the launch starts it), and a full engine is not a reason to refuse an agent its own model.
func (d *Daemon) localDownReason(model string) string {
	if !isLocalModel(model) {
		return ""
	}
	return d.localReason(model, nil)
}

// localSlotCheck is why an agent may not take a local model now, however it gets there: its engine is off or down, a
// reservation or `local.order` keeps it for another run, or its slots (`max_agents`) are taken. waitable reports a
// refusal that clears by itself; named is a model the caller chose, which waits for no `local.swap_cooldown`. `local.skip` only keeps the daemon's own picks off the engine, so a named model passes it.
func (d *Daemon) localSlotCheck(r store.Reader, runID, repo, model, except string, patient, named bool) (why string, waitable bool) {
	if !isLocalModel(model) {
		return "", false
	}
	if down := d.localDownReason(model); down != "" {
		return down, false
	}
	why = d.localReservedFor(r, runID, repo)
	if why == "" {
		why = d.localKeptFor(r, runID)
	}
	if why == "" {
		why = d.localUnavailableFor(r, runID, model, except, patient, false, named)
	}
	if why != "" {
		// A block caused by a hand-started or stop-less peer in the same GPU pool does not clear on its own.
		waitable = d.localWaitable(model)
		return why, waitable
	}
	return "", false
}

// localSlotError checks localSlotCheck and returns the error for a spawn (waitable -> CodeResourceExhausted wrapping
// patientWaitErr so `orQueue` queues single asks while `mesh spawn` shows a clear refusal) or for a resume/switch/
// approve (asPrecondition -> CodeFailedPrecondition, so SendMessage to a stopped agent keeps the message and reports
// ResumeError). When waitable, it also records an `orderWait` claim so lower-ranked idle agents yield.
func (d *Daemon) localSlotError(r store.Reader, runID, repo, kind, model, except, what string, patient, named, asPrecondition bool) error {
	if !d.isLocal(kind, model) {
		return nil
	}
	why, waitable := d.localSlotCheck(r, runID, repo, model, except, patient, named)
	if why == "" {
		return nil
	}
	if waitable {
		d.orderWait(r, runID, model)
	}
	if named && d.localLoadFail(model) != nil {
		return failedPrecondition("%s can't run on %s: %s. %s", what, model, why, d.localElse(r, model))
	}
	if asPrecondition && waitable {
		return noRoom(connect.CodeFailedPrecondition, &v1.StartWait{Kind: v1.StartWaitKind_START_WAIT_KIND_MODEL, Text: model + ": " + why},
			"%s can't run on %s: %s (retire or switch the holder, pick another model, or raise `max_agents`)", what, model, why)
	}
	if asPrecondition {
		return failedPrecondition("%s can't run on %s: %s (retire or switch the holder, pick another model, or raise `max_agents`)", what, model, why)
	}
	if waitable {
		return connect.NewError(connect.CodeResourceExhausted, &patientWaitErr{
			rem:  patientReminder{local: model, run: runID, repo: repo},
			why:  why,
			text: fmt.Sprintf("%s can't start on %s: %s (wait for it to finish, retire or switch the holder, pick another model, or raise `max_agents`)", what, model, why),
		})
	}
	return failedPrecondition("%s can't start on %s: %s", what, model, why)
}

// localReason is why no engine serving a local model can take it, one reason per engine; "" when one can. busy, when
// given, says why an engine that answers (or can be started) still can't ("" when it can).
func (d *Daemon) localReason(model string, busy func(localView) string) string {
	engines := d.localEnginesOf(model)
	if len(engines) == 0 {
		return "no local engine on this host serves " + localServedID(model) + " (`local.engines`)"
	}
	now := d.now()
	var reasons []string
	for _, v := range engines {
		switch {
		case v.held != "" || !v.canWake(now):
			reasons = append(reasons, v.says(now))
		case v.modelFail(d.servedOn(v, model), now) != nil:
			reasons = append(reasons, "engine "+v.name+" "+v.modelFail(d.servedOn(v, model), now).says())
		default:
			if busy == nil {
				return ""
			}
			why := busy(v)
			if why == "" {
				return ""
			}
			reasons = append(reasons, why)
		}
	}
	return strings.Join(reasons, "; ")
}

// kickLocal starts the engine of a local model that sleeps (when its GPU pool is clear to swap), or preloads it on a
// llama-server router, without waiting: a spawn calls it once its pick is made so the model loads while the spawn goes on.
func (d *Daemon) kickLocal(kind, model string) {
	if !d.isLocal(kind, model) {
		return
	}
	spec, v, ok := d.localSpec(model)
	if !ok {
		return
	}
	if v.up && v.llamaRouter && !v.loaded[spec.ServedID] {
		d.preloadLlamaRouter(v, spec.ServedID)
		return
	}
	if v.asleep(d.now()) {
		views := d.localViews()
		gpus := d.cachedHostGPUs(context.Background(), views)
		if why, _ := d.poolSwapBlock(d.store.Read(context.Background()), v, views, gpus, "", "", true); why == "" {
			d.startWake(v.name)
		}
	}
}

// healthService is the service a health URL names (`"service": "basalt"`), when it is a valid engine name; "" else.
func healthService(ctx context.Context, health string) string {
	code, body, err := localGet(ctx, health, time.Second)
	if err != nil || code != http.StatusOK {
		return ""
	}
	var h struct {
		Service string `json:"service"`
	}
	if json.Unmarshal(body, &h) != nil {
		return ""
	}
	if s := strings.ToLower(strings.TrimSpace(h.Service)); settings.ValidEngineName(s) {
		return s
	}
	return ""
}

// localServedRec is one engine's entry in local-served.json: what it served at its last answer and learned GPU facts,
// kept across a restart so an asleep engine still offers its models and remembers its card sharing.
type localServedRec struct {
	URL      string                         `json:"url"`
	Models   map[string]settings.LocalModel `json:"models"`
	Slots    int                            `json:"slots,omitempty"`
	VRAMMiB  int64                          `json:"vram_mib,omitempty"`
	Excludes []string                       `json:"excludes,omitempty"`
	Coexists []string                       `json:"coexists,omitempty"`
	// meshd started it, so after a restart it may still stop it to make room.
	StartedByMesh bool `json:"started_by_mesh,omitempty"`
	// Loads that failed: not tried again just because meshd restarted.
	LoadFail   *loadFail            `json:"load_fail,omitempty"`
	ModelFails map[string]*loadFail `json:"model_fails,omitempty"`
	// The boot it was saved in: after a reboot, an engine that is up was not started by this meshd.
	Boot string `json:"boot,omitempty"`
}

// bootID names the running boot (Linux; empty elsewhere).
func bootID() string {
	b, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(b))
}

func (d *Daemon) localServedPath() string { return filepath.Join(d.cfg.StateDir, "local-served.json") }

// loadLocalServed reads local-served.json; nil when there is none or it does not parse.
func (d *Daemon) loadLocalServed() map[string]localServedRec {
	b, err := os.ReadFile(d.localServedPath())
	if err != nil {
		return nil
	}
	var out map[string]localServedRec
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return out
}

// saveLocalServed writes what each engine served at its last answer (loadLocalServed reads it at start).
func (d *Daemon) saveLocalServed() {
	lr := &d.rt.local
	lr.diskMu.Lock()
	defer lr.diskMu.Unlock()
	lr.mu.Lock()
	out := map[string]localServedRec{}
	for name, e := range lr.engines {
		if len(e.served) > 0 || e.vramMiB > 0 || len(e.excludes) > 0 || len(e.coexists) > 0 || e.startedByMesh || e.loadFail != nil || len(e.modelFails) > 0 {
			out[name] = localServedRec{URL: e.spec.URL, Models: e.served, Slots: e.slots,
				VRAMMiB: e.vramMiB, Excludes: slices.Clone(e.excludes), Coexists: slices.Clone(e.coexists), StartedByMesh: e.startedByMesh, Boot: bootID(),
				LoadFail: e.loadFail, ModelFails: e.modelFails}
		}
	}
	b, err := json.Marshal(out)
	lr.mu.Unlock()
	if err != nil {
		return
	}
	if err := fsutil.WriteAtomic(d.localServedPath(), b, 0o600); err != nil {
		d.log.Warn("keeping the local engines' models", "err", err)
	}
}

// jsonEqualAny reports whether two values marshal to the same JSON.
func jsonEqualAny(a, b any) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(x, y)
}

// bindLocalAgent records the engine an agent's launch reached, which decides its trust while it runs that model
// (localAgentPrivate) and keeps a trusted conversation on this machine (localKeepsHost), whatever the engines list
// later. Kept in local-bound.json, so a terminal that outlives a daemon restart keeps its record.
func (d *Daemon) bindLocalAgent(agentID, model string, onHost bool) {
	if agentID == "" {
		return
	}
	lr := &d.rt.local
	lr.mu.Lock()
	if b, ok := lr.bound[agentID]; ok && b.Model == model && b.OnHost == onHost {
		lr.mu.Unlock()
		return
	}
	if lr.bound == nil {
		lr.bound = map[string]localBinding{}
	}
	lr.bound[agentID] = localBinding{Model: model, OnHost: onHost, At: d.now()}
	lr.mu.Unlock()
	d.saveLocalBound()
}

// localAgentPrivate is localPrivate for a running agent: the engine its launch reached decides (bindLocalAgent), and
// an agent with no record of one on its model is judged by the model.
func (d *Daemon) localAgentPrivate(a *v1.Agent) bool {
	if !d.isLocal(a.Kind, a.Model) {
		return false
	}
	lr := &d.rt.local
	lr.mu.Lock()
	b, ok := lr.bound[a.Id]
	lr.mu.Unlock()
	if ok && b.Model == a.Model {
		return b.OnHost
	}
	return d.localPrivate(a.Kind, a.Model)
}

// freeAgent is freeModel for a running agent: a local model is judged by the engine its launch reached.
func (d *Daemon) freeAgent(a *v1.Agent) bool {
	if isLocalModel(a.Model) {
		return !d.localAgentPrivate(a)
	}
	return d.freeModel(a.Kind, a.Model)
}

// localBinding is an agent's last launch on a local model: the model, whether its engine is on this machine, and
// when (localBindingGrace).
type localBinding struct {
	Model  string    `json:"model"`
	OnHost bool      `json:"on_host"`
	At     time.Time `json:"at"`
}

// localBindingGrace is how long a binding of an agent the store does not hold (yet) is kept: a spawn launches before
// its row is written. Longer than any launch.
const localBindingGrace = time.Hour

// pruneLocalBound drops the bindings of agents that are gone (after localBindingGrace) or run another model now
// (neither the stored one nor a reopen's under way): a relaunch records its own. A stopped agent keeps its binding,
// as `mesh open` may run its conversation again.
func (d *Daemon) pruneLocalBound(r store.Reader) {
	agents, err := r.ListAgents("")
	if err != nil {
		return
	}
	byID := map[string]*v1.Agent{}
	for _, a := range agents {
		byID[a.Id] = a
	}
	now := d.now()
	lr := &d.rt.local
	lr.mu.Lock()
	changed := false
	for id, b := range lr.bound {
		a := byID[id]
		var drop bool
		if a == nil {
			drop = now.Sub(b.At) > localBindingGrace
		} else {
			drop = a.Model != b.Model && (a.PendingReopen == nil || a.PendingReopen.Model != b.Model)
		}
		if drop {
			delete(lr.bound, id)
			changed = true
		}
	}
	lr.mu.Unlock()
	if changed {
		d.saveLocalBound()
	}
}

func (d *Daemon) localBoundPath() string { return filepath.Join(d.cfg.StateDir, "local-bound.json") }

// loadLocalBound reads local-bound.json; nil when there is none or it does not parse.
func (d *Daemon) loadLocalBound() map[string]localBinding {
	b, err := os.ReadFile(d.localBoundPath())
	if err != nil {
		return nil
	}
	var out map[string]localBinding
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return out
}

// saveLocalBound writes the bindings (loadLocalBound reads them at start).
func (d *Daemon) saveLocalBound() {
	lr := &d.rt.local
	lr.diskMu.Lock()
	defer lr.diskMu.Unlock()
	lr.mu.Lock()
	b, err := json.Marshal(lr.bound)
	lr.mu.Unlock()
	if err != nil {
		return
	}
	if err := fsutil.WriteAtomic(d.localBoundPath(), b, 0o600); err != nil {
		d.log.Warn("keeping the local engines' agent bindings", "err", err)
	}
}
