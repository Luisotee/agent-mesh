package daemon

// The host's limits on what it launches (design §17): a cap on live agent processes, a memory floor and a limit on
// memory pressure. Each refuses with ResourceExhausted and a `roomErr`, which says the refusal passes by itself: a
// start that may wait for room is kept and run later (start_wait.go).

import (
	"context"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

const (
	// AgentMB is what one idle agent with its MCP servers holds (22 sessions held 8.4 GB on 2026-10-27).
	AgentMB = 400
	// ReserveFor is how long a launched agent counts as AgentMB used: about how long it takes to reach its idle
	// size, until when MemAvailable doesn't show it yet, so four launches in a row don't read the same free memory.
	ReserveFor = 120 * time.Second
	// minFreeHeadroomMB and minFreeLeastMB shape `min_free_mb: auto`: 10% of RAM plus 10% of swap, plus room for
	// the agent itself and a build in it, and at least this.
	minFreeHeadroomMB = 1024
	minFreeLeastMB    = 2048
)

// guard is the memory reservations and the lock that keeps a check and its reservation together.
type guard struct {
	mu sync.Mutex
	// reserved is when each agent being launched was reserved for, by agent id: one agent holds one reservation
	// however often its launch is tried, and a launch that fails releases it.
	reserved map[string]time.Time
}

// release gives back an agent's reservation (its launch failed after the guard passed).
func (g *guard) release(agentID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.reserved, agentID)
}

// refresh restarts an existing reservation's clock at the actual launch (reopen may wait after the resume
// requested it). Swaps that took no reservation (approve, switch) stay unreserved.
func (g *guard) refresh(agentID string, now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.reserved[agentID]; ok {
		g.reserved[agentID] = now
	}
}

// seed restores a reservation for a live terminal adopted at boot if it is still within ReserveFor.
func (g *guard) seed(agentID string, startedAt, now time.Time) {
	if startedAt.IsZero() || now.Sub(startedAt) >= ReserveFor {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.reserved == nil {
		g.reserved = map[string]time.Time{}
	}
	if _, ok := g.reserved[agentID]; !ok {
		g.reserved[agentID] = startedAt
	}
}

func exhausted(format string, args ...any) error {
	return connect.NewError(connect.CodeResourceExhausted, fmt.Errorf(format, args...))
}

// roomErr is a refusal that passes by itself: the host has no room for the agent yet. wait says what is short.
type roomErr struct {
	wait *v1.StartWait
	text string
}

func (e *roomErr) Error() string { return e.text }

func noRoom(code connect.Code, wait *v1.StartWait, format string, args ...any) error {
	return connect.NewError(code, &roomErr{wait: wait, text: fmt.Sprintf(format, args...)})
}

// hasProcess reports whether an agent counts against the host's cap: its process runs, is starting, or a reopen
// of a stopped agent was asked for and hasn't launched yet. A bridge root is a row for a guest run led from
// another host and has no process here, so it never counts.
func hasProcess(a *v1.Agent) bool {
	if a.Bridge {
		return false
	}
	return !stopped(a) || a.PendingReopen != nil
}

// liveAgents counts the agent processes of every run, except the agent named (the one being resumed: it adds one
// process, however many reopens it has pending).
func liveAgents(r store.Reader, except string, shared ...string) (int, error) {
	agents, err := r.ListAgents("")
	if err != nil {
		return 0, err
	}
	n := 0
	for _, a := range agents {
		if a.Id != except && hasProcess(a) && !isAdopted(a) && !slices.Contains(shared, a.Id) { // an adopted session is the user's own process
			n++
		}
	}
	return n, nil
}

type capSharedKey struct{}

// withCapShared marks agents that a launch under ctx shares its place in `caps.agents` with: the members of a
// review round already started count as one agent for the round's other reviewers, so a round that fits the
// cap at its first reviewer is never cut short at its second (README, "caps.agents").
func withCapShared(ctx context.Context, ids []string) context.Context {
	if len(ids) == 0 {
		return ctx
	}
	return context.WithValue(ctx, capSharedKey{}, slices.Clone(ids))
}

// capShared is the agents ctx shares its place in the cap with (nil for any launch not part of a round).
func capShared(ctx context.Context) []string {
	ids, _ := ctx.Value(capSharedKey{}).([]string)
	return ids
}

// capReplaces among the agents a launch shares its place with says that it takes the place of an agent that stops for it
// (a switch's successor, a worker brought back after a failed one): it adds none, so the cap does not refuse it even on a
// host already over it. The memory floor still counts.
const capReplaces = "*"

// withCapReplacing marks ctx for a launch that takes the place of a running agent (its predecessor, which retires as
// it takes over): in `caps.agents` (capReplaces) and on its local engine (seatFromCtxKey).
func withCapReplacing(ctx context.Context, predecessor string) context.Context {
	return context.WithValue(withCapShared(ctx, []string{capReplaces}), seatFromCtxKey{}, predecessor)
}

// capGuard refuses a launch that would add an agent process past the cap (`caps.agents`; agents still starting
// count, so a burst of spawns can't all pass).
func (d *Daemon) capGuard(r store.Reader, what, except string, shared ...string) error {
	if slices.Contains(shared, capReplaces) {
		return nil
	}
	c, err := d.capacity(r)
	if err != nil {
		return err
	}
	if c.Agents <= 0 {
		return nil
	}
	n, err := liveAgents(r, except, shared...)
	if err != nil {
		return err
	}
	if n >= c.Agents {
		return noRoom(connect.CodeResourceExhausted, &v1.StartWait{Kind: v1.StartWaitKind_START_WAIT_KIND_AGENTS,
			Agents: int32(n), Cap: int32(c.Agents)}, //nolint:gosec // G115: counts of agents
			"not starting %s: %d agents run on this host, at the limit (caps.agents %d%s). Retire agents "+
				"that have reported, or set the cap (`mesh set --key caps.agents --value <n>`; 0 is no cap)",
			what, n, c.Agents, c.autoNote(c.AgentsAuto))
	}
	return nil
}

// mayLaunch is capGuard and the memory guard, for a launch that adds a process: a spawn, a resume. Called inside
// the write that stores the new agent or its reopen, where the store's one writer makes the count and the
// record one step: two launches can't both read the cap with room left.
func (d *Daemon) mayLaunch(r store.Reader, what, agentID string, shared ...string) error {
	if err := d.capGuard(r, what, agentID, shared...); err != nil {
		return err
	}
	return d.memoryGuard(r, what, agentID)
}

// memInfo reads /proc/meminfo (or the configured file; on Windows, the system's counters in the same fields) in kB
// by field; nil where it can't be read.
func (d *Daemon) memInfo() map[string]int64 {
	path := d.rt.cfg.MeminfoPath
	if path == "" {
		if info := hostMemInfo(); info != nil {
			return info
		}
		path = "/proc/meminfo"
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	info := map[string]int64{}
	for _, line := range strings.Split(string(b), "\n") {
		key, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		if f := strings.Fields(rest); len(f) > 0 {
			if n, err := strconv.ParseInt(f[0], 10, 64); err == nil {
				info[strings.TrimSpace(key)] = n
			}
		}
	}
	return info
}

// memFloorMB is the floor of `min_free_mb` in MB: the number set, or for "auto" 10% of RAM plus 10% of swap plus
// 1 GB, at least 2 GB.
func memFloorMB(v any, info map[string]int64) int64 {
	if f, ok := v.(float64); ok {
		return int64(f)
	}
	total := info["MemTotal"] + info["SwapTotal"]
	return max(minFreeLeastMB, total/10/1024+minFreeHeadroomMB)
}

// memoryPressure is the share of the last minute in which every runnable task stalled on memory (`full avg60`
// of /proc/pressure/memory), in percent; ok is false without the file (no PSI: no signal).
func (d *Daemon) memoryPressure() (float64, bool) {
	path := d.rt.cfg.PressurePath
	if path == "" {
		path = "/proc/pressure/memory"
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || f[0] != "full" {
			continue
		}
		for _, kv := range f[1:] {
			if v, ok := strings.CutPrefix(kv, "avg60="); ok {
				n, err := strconv.ParseFloat(v, 64)
				return n, err == nil
			}
		}
	}
	return 0, false
}

// memoryGuard refuses a launch while memory plus swap is under the floor (`min_free_mb`: MB, "auto", or 0 for
// off) or while the memory pressure is over `memory_pressure_max`: with a large swap, memory plus swap stays
// over the floor long after the machine has started thrashing. A launch that passes reserves AgentMB for
// ReserveFor, under its agent's id.
func (d *Daemon) memoryGuard(r store.Reader, what, agentID string) error {
	return d.checkMemory(r, what, agentID, true)
}

// checkMemoryGuard checks the memory floor and pressure without taking a reservation (used early in SpawnAgent
// before creating a worktree).
func (d *Daemon) checkMemoryGuard(r store.Reader, what string) error {
	return d.checkMemory(r, what, "", false)
}

func (d *Daemon) checkMemory(r store.Reader, what, agentID string, reserve bool) error {
	pmax, err := d.Setting(r, "memory_pressure_max")
	if err != nil {
		return err
	}
	if limit := pmax.(float64); limit > 0 {
		if p, ok := d.memoryPressure(); ok && p > limit {
			return noRoom(connect.CodeResourceExhausted, &v1.StartWait{Kind: v1.StartWaitKind_START_WAIT_KIND_PRESSURE,
				Pressure: math.Ceil(p), PressureMax: limit},
				"not starting %s: this computer is short of memory (memory pressure %.0f%%, limit %.0f%%, "+
					"memory_pressure_max). Try again once it eases; retiring agents that have reported helps", what, math.Ceil(p), limit)
		}
	}
	floorV, err := d.Setting(r, "min_free_mb")
	if err != nil {
		return err
	}
	info := d.memInfo()
	if _, ok := info["MemAvailable"]; !ok {
		return nil // no /proc: nothing to tell by
	}
	floor := memFloorMB(floorV, info)
	if floor == 0 {
		return nil
	}
	g := &d.rt.guard
	g.mu.Lock()
	defer g.mu.Unlock()
	now := d.now()
	if g.reserved == nil {
		g.reserved = map[string]time.Time{}
	}
	held := 0
	for id, t := range g.reserved {
		switch {
		case now.Sub(t) >= ReserveFor:
			delete(g.reserved, id)
		case !reserve || id != agentID:
			held++
		}
	}
	free := (info["MemAvailable"]+info["SwapFree"])/1024 - int64(held)*AgentMB
	if free < floor {
		starting := ""
		if held > 0 {
			starting = fmt.Sprintf(", %d agent(s) still starting", held)
		}
		return noRoom(connect.CodeResourceExhausted, &v1.StartWait{Kind: v1.StartWaitKind_START_WAIT_KIND_MEMORY,
			FreeMb: max(free, 0) / 100 * 100, NeedMb: floor},
			"not starting %s: %d MB of memory and swap left%s, under the %d MB floor (min_free_mb). Retire "+
				"agents that have reported and stop leftover dev servers, then try again, or lower `min_free_mb` (0 turns the "+
				"guard off)", what, max(free, 0), starting, floor)
	}
	if reserve {
		g.reserved[agentID] = now
	}
	return nil
}
