package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"github.com/santhosh-tekuri/jsonschema/v6"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"google.golang.org/protobuf/proto"
)

// One-shot calls (`mesh llm`, README "One-shot calls"): one prompt, no agent. The model is picked as a worker's is
// (the catalog ranking for the job and tier, the caller's mode and pace, holds, reserves, peak windows, the
// acceptance filters and `repos.no_free_models`), reached through a local engine's HTTP API or a CLI's headless
// one-shot mode (llm_backends.go), and its answer is checked against the caller's JSON Schema, with one repair turn
// on the same model and then the next model. A limit the call meets holds the model as an agent's would.

const (
	llmPromptMax       = 1 << 20
	llmDefaultTimeout  = 10 * time.Minute
	llmMaxTimeout      = 24 * time.Hour
	llmDefaultAttempts = 3
	llmWaitPoll        = 10 * time.Second
	llmMemoryPoll      = 3 * time.Second  // how often a call held back for memory looks again
	llmMemorySettle    = 15 * time.Second // how long a one-shot CLI process takes to reach its working set in MemAvailable
	llmShareMax        = 10 * time.Minute // the longest a model is waited for before the next is asked beside it
)

// llmRuntime is what one-shot calls share: the calls running on each local engine (counted with its agents against
// its slots) and a semaphore per CLI (`llm.concurrency`).
type llmRuntime struct {
	mu    sync.Mutex
	local map[string][]string      // engine → who makes each call in flight
	sem   map[string]chan struct{} // CLI kind → its slots
	freed chan struct{}            // closed (and replaced) when a call gives a local slot back: waiting calls look again
	// starts counts the CLI processes calls asked memory for: it names each one's reservation.
	starts atomic.Int64
}

// llmFreed is the channel closed when a call next gives a local slot back.
func (d *Daemon) llmFreed() <-chan struct{} {
	l := &d.rt.llm
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.freed == nil {
		l.freed = make(chan struct{})
	}
	return l.freed
}

// oneShotPickKey marks the ranking of a one-shot call: another call in an engine's slot counts against it, as it does
// not against an agent's pick (localUnavailableBut).
type oneShotPickKey struct{}

func withOneShotPick(ctx context.Context) context.Context {
	return context.WithValue(ctx, oneShotPickKey{}, true)
}

func oneShotPick(ctx context.Context) bool { return ctx.Value(oneShotPickKey{}) != nil }

// localCalls is how many one-shot calls run on an engine now.
func (d *Daemon) localCalls(engine string) int {
	d.rt.llm.mu.Lock()
	defer d.rt.llm.mu.Unlock()
	return len(d.rt.llm.local[engine])
}

// localCallers names who makes each of those calls.
func (d *Daemon) localCallers(engine string) []string {
	d.rt.llm.mu.Lock()
	defer d.rt.llm.mu.Unlock()
	return slices.Clone(d.rt.llm.local[engine])
}

// claimLocalCall takes one of an engine's slots for a call of `who`, if its agents, calls and GPU-pool peers leave
// one; release gives it back.
func (d *Daemon) claimLocalCall(r store.Reader, runID, engine, who string, bypassCooldown bool) (release func(), ok bool) {
	views := d.localViews()
	var view localView
	found := false
	for _, v := range views {
		if v.name == engine {
			view, found = v, true
		}
	}
	if !found || view.off || view.drain {
		return nil, false
	}
	var peers []localView
	if !view.up {
		gpus := d.cachedHostGPUs(context.Background(), views)
		if why, _ := d.poolSwapBlock(r, view, views, gpus, "", runID, bypassCooldown); why != "" {
			return nil, false
		}
		peers = poolPeers(engine, views, gpus)
	}
	agents := d.localAgentsBusy(r, view) + outsideBusy(view)
	swapDue := d.swapDue(r, view, runID) != ""
	d.markLocalUse(engine) // a call about to run: a counter growth at the next probe is the mesh's
	l := &d.rt.llm
	l.mu.Lock()
	defer l.mu.Unlock()
	if d.swappingOut(engine) || swapDue || agents+len(l.local[engine]) >= engineSlots(view) {
		return nil, false
	}
	for _, p := range peers {
		if len(l.local[p.name]) > 0 {
			return nil, false // another one-shot call already claimed an engine in the same GPU pool
		}
	}
	if l.local == nil {
		l.local = map[string][]string{}
	}
	l.local[engine] = append(l.local[engine], who)
	drop := func() { // under the lock
		if i := slices.Index(l.local[engine], who); i >= 0 {
			l.local[engine] = slices.Delete(l.local[engine], i, i+1)
		}
	}
	// A hold sets its drain before it counts the calls: re-read it now that this call is counted, so either the hold
	// sees the call or the call sees the drain.
	if v, ok := d.engineView(engine); ok && (v.drain || v.held != "") {
		drop()
		return nil, false
	}
	return func() {
		l.mu.Lock()
		drop()
		if l.freed != nil {
			close(l.freed)
			l.freed = nil
		}
		l.mu.Unlock()
		d.markLocalUse(engine) // its answer's requests count as new growth at the next probe
		d.pokeLocal()
	}, true
}

// claimCLICall waits for one of a CLI's one-shot slots (`llm.concurrency`) until ctx ends.
func (d *Daemon) claimCLICall(ctx context.Context, r store.Reader, kind string) (func(), error) {
	n, err := d.settingInt(r, "llm.concurrency")
	if err != nil || n < 1 {
		n = 4
	}
	l := &d.rt.llm
	l.mu.Lock()
	if l.sem == nil {
		l.sem = map[string]chan struct{}{}
	}
	ch := l.sem[kind]
	if ch == nil || cap(ch) != n {
		ch = make(chan struct{}, n) // a changed setting takes a new semaphore; calls on the old one finish there
		l.sem[kind] = ch
	}
	l.mu.Unlock()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("every one of %s's %d one-shot slots stayed busy (`llm.concurrency`)", kind, n)
	}
}

// llmCandidate is one model a call may try, in rank order.
type llmCandidate struct {
	kind, model, effort, label string
}

// llmCall is a resolved request.
type llmCall struct {
	runID, repo, pace, job, tier string
	effortJob                    string
	ln                           lean
	named                        bool
	kind, model, effort          string
	q                            oneShotReq
	schema                       *jsonschema.Schema
	attempts                     int
	trusted                      bool   // a device or a root: the callers allowed the backends that can read files
	who                          string // the caller, as a call it keeps waiting is told
	// background: a call of the daemon's own that nobody waits for (a run's title): a local engine only when nothing else
	// takes it and it is up, and no model that may train on prompts unless `models.training` accepts that.
	background bool
	// waitOver: a patient call's wait reached `pace.patient.max_wait`, so the paid routes come back (never locked out).
	waitOver  bool
	reasoning int64 // the reasoning tokens its attempts reported
}

// Complete is `mesh llm`.
func (d *Daemon) Complete(ctx context.Context, req *connect.Request[v1.CompleteRequest]) (*connect.Response[v1.CompleteResponse], error) {
	m := req.Msg
	proc := agentmeshv1connect.MeshServiceCompleteProcedure
	if raw, ok, err := d.replayedMutation(ctx, m.Meta, proc); err != nil {
		return nil, err
	} else if ok {
		out := &v1.CompleteResponse{}
		if err := proto.Unmarshal(raw, out); err != nil {
			return nil, err
		}
		return connect.NewResponse(out), nil
	}
	c, err := d.resolveLLMCall(ctx, m)
	if err != nil {
		return nil, err
	}
	timeout := llmDefaultTimeout
	if m.TimeoutSeconds > 0 {
		timeout = min(time.Duration(m.TimeoutSeconds)*time.Second, llmMaxTimeout)
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := d.now()
	out, kind, model, runErr := d.runLLMCall(cctx, c)
	out.DurationMs = d.now().Sub(start).Milliseconds()
	actor := auth.ActorFrom(ctx)
	rec := store.LLMCall{At: d.now(), RunID: c.runID, Repo: c.repo, Label: strings.TrimSpace(m.Label), Kind: kind, Model: model,
		Backend: out.Backend, InputTokens: out.InputTokens, OutputTokens: out.OutputTokens, CostUSD: out.CostUsd,
		DurationMS: out.DurationMs, OK: runErr == nil, Attempts: int(out.Attempts),
		Effort: out.Effort, ReasoningTokens: c.reasoning}
	if actor != nil {
		rec.Actor = actor.Name
	}
	if runErr != nil {
		// A failed call is recorded too (what it tried shows in `mesh usage`), outside the mutation: a retry may run.
		if err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error { return tx.PutLLMCall(rec) }); err != nil && ctx.Err() == nil {
			d.log.Warn("recording a one-shot call", "err", err)
		}
		return nil, runErr
	}
	if _, err := d.write(ctx, m.Meta, proc, out, func(tx *store.Tx) error { return tx.PutLLMCall(rec) }); err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// resolveLLMCall checks a request and resolves whose rules it runs under.
func (d *Daemon) resolveLLMCall(ctx context.Context, m *v1.CompleteRequest) (*llmCall, error) {
	c := &llmCall{q: oneShotReq{System: m.System, Prompt: m.Prompt, Schema: strings.TrimSpace(m.Schema), MaxOutput: int(m.MaxOutputTokens)}}
	if strings.TrimSpace(m.Prompt) == "" {
		return nil, invalid("give the prompt (--prompt, @file reads a file, @- stdin)")
	}
	if len(m.Prompt)+len(m.System)+len(m.Schema) > llmPromptMax {
		return nil, invalid("the prompt, system prompt and schema come to %d bytes: at most %d", len(m.Prompt)+len(m.System)+len(m.Schema), llmPromptMax)
	}
	imgs, err := checkCallImages(m.Images)
	if err != nil {
		return nil, invalid("images: %v", err)
	}
	c.q.Images = imgs
	if c.q.Schema != "" {
		sch, err := compileCallSchema(c.q.Schema)
		if err != nil {
			return nil, invalid("schema: %v", err)
		}
		c.schema = sch
		var compact bytes.Buffer
		if json.Compact(&compact, []byte(c.q.Schema)) == nil {
			c.q.Schema = compact.String()
		}
	}
	c.job = strings.TrimSpace(m.Job)
	if c.job == "" {
		c.job = string(routing.Lookup)
	}
	effortJob, ok := catalogKindJobs[routing.Kind(c.job)]
	if !ok || c.job == string(routing.Lead) {
		var kinds []string
		for k := range catalogKindJobs {
			if k != routing.Lead {
				kinds = append(kinds, string(k))
			}
		}
		sort.Strings(kinds)
		return nil, invalid("job %q: one of %s", c.job, strings.Join(kinds, ", "))
	}
	if settings.IsJudgeKind(c.job) {
		effortJob = c.job
	} else if effortJob == "ask" {
		effortJob = roleEffortJob("asker")
	} else if c.job == string(routing.Understand) {
		effortJob = "understand"
	}
	c.effortJob = effortJob
	c.tier = strings.ToLower(strings.TrimSpace(m.Tier))
	c.model = strings.TrimSpace(m.Model)
	c.kind = strings.TrimSpace(m.Kind)
	c.effort = strings.TrimSpace(m.Effort)
	if c.effort != "" && !validEffort(c.effort) {
		return nil, invalid("effort %q: one of low, medium, high, xhigh, max", c.effort)
	}
	switch c.tier {
	case "", "light", "mid", "strong", "top":
	default:
		return nil, invalid("tier %q: light, mid, strong or top", m.Tier)
	}
	if c.tier == "" && c.model == "" {
		return nil, invalid("name the tier (--tier light, mid, strong or top) or a model (--model): a one-shot call has no default, as a spawn has none")
	}
	c.attempts = int(m.Attempts)
	if c.attempts <= 0 {
		c.attempts = llmDefaultAttempts
	}
	r := d.store.Read(ctx)
	actor := auth.ActorFrom(ctx)
	agent := actor != nil && IsAgent(actor.Class)
	c.trusted = actor == nil || !agent || actor.Class == v1.ActorClass_ACTOR_CLASS_ROOT
	c.who = "the user's own program"
	if agent {
		c.who = actor.Name + " (run " + actor.RunId + ")"
		c.runID = actor.RunId
		if a, err := r.GetAgent(actor.Id); err == nil {
			c.repo = a.Repo
		}
	}
	if strings.TrimSpace(m.Repo) != "" {
		top, err := d.repoTop(ctx, m.Repo)
		if err != nil {
			return nil, err
		}
		if agent && c.repo != "" && top != c.repo {
			return nil, invalid("repo %q: an agent's one-shot call takes its own repo's rules (%s), never another repo's", m.Repo, c.repo)
		}
		c.repo = top
	}
	c.ln = d.leanFor(r, c.runID, c.repo)
	if p := strings.TrimSpace(m.Pace); p != "" {
		n := settings.NormalPace(strings.ToLower(p))
		if n == "" {
			return nil, invalid("pace %q: patient, normal or urgent", p)
		}
		c.ln.pace = n
	}
	c.pace = d.resolvePace(r, c.ln.pace)
	if c.model != "" {
		c.named = true
		if k, mm, ok := strings.Cut(c.model, ":"); ok && k != "" && mm != "" && c.kind == "" && !isLocalModel(c.model) {
			c.kind, c.model = k, mm
		}
		if isLocalModel(c.model) {
			if c.kind == "" || c.kind == "local" {
				c.kind = opencode.Kind
			}
		} else if c.kind == "" || c.kind == "local" {
			return nil, invalid("name the CLI of model %q (--kind, or --model <cli>:<model>), or a local model as local/<id>", c.model)
		} else if _, err := d.rt.adapters.Get(c.kind); err != nil {
			return nil, invalid("unknown CLI %q for model %q (--kind, or --model <cli>:<model>)", c.kind, c.model)
		}
		if !d.goAllowed(r, c.model) {
			return nil, d.goRefusal(c.model)
		}
		if ok, why := d.pickAllowed(r, c.kind, c.model); !ok {
			return nil, invalid("%s %s: %s", c.kind, c.model, why)
		}
		if len(c.q.Images) > 0 {
			if why := d.imageSkip(ctx, c.kind, c.model, d.routeImages(c.kind, c.model, d.catalogImagesFor(r, c.kind, c.model))); why != "" {
				return nil, invalid("%s %s takes no images: %s", c.kind, c.model, why)
			}
		}
		// `repos.no_free_models` holds for a named model as for a spawn: a free OpenCode model, or a local one served
		// from another machine, never gets the repo's text.
		if freeOff := d.freeOffFor(r, c.kind, c.repo); freeOff != "" && c.kind == opencode.Kind {
			if err := d.checkNotFree(c.repo, freeOff, c.model); err != nil {
				return nil, err
			}
		}
		if listed := d.freeModelsOff(r, c.repo); listed != "" && d.lanLocal(c.model) {
			return nil, invalid("%s is served from another machine, and %s keeps its code on this host (`repos.no_free_models`)", c.model, listed)
		}
	}
	return c, nil
}

// oneShotQuota says why a model can't take a call now on its CLI's default login ("" when it can): one-shot calls run
// on each CLI's default login, so its holds and reserves are the ones checked, after modelsWithQuota's own filters.
func (d *Daemon) oneShotQuota(r store.Reader, c *llmCall, kind, model, effort string) string {
	if !c.trusted && (kind == codex.Kind || kind == cursor.Kind || kind == agy.Kind) {
		return "its CLI may read this host's files in a one-shot turn (agy: not verified live), so only a device or a root may call it"
	}
	if !d.goAllowed(r, model) {
		return lineOf(d.goRefusal(model).Error())
	}
	if d.isLocal(kind, model) {
		if c.pace != routing.PacePatient && d.localHeldForPatient(r, model, c.runID) {
			return "local slot held for a waiting patient run"
		}
		if why := d.localKeptOff(r, c.runID, c.repo); why != "" {
			return why // `local.order`, a reservation, or `local.skip`
		}
	}
	if len(d.modelsWithQuota(r, kind, effort, []string{model}, c.runID, c.pace)) == 0 {
		return "held or at its limit"
	}
	if d.isLocal(kind, model) {
		return ""
	}
	if until, _, err := d.modelHoldFor(r, kind, "", model, d.now()); err != nil || !until.IsZero() {
		return "held on its default login (one-shot calls use each CLI's default login)"
	}
	if lim := d.reserveLimits(r, kind); kind == agy.Kind && !lim.off() && d.agyModelAtReserveCached("", model, effort, lim, false) != nil {
		return "its default login is at its reserve"
	}
	if goLim := d.reserveLimits(r, opencode.Kind); goModel(kind, model) && !goLim.off() &&
		d.goModelAtReserveCached(goHoldAccount(kind, ""), model, goLim, false) != nil {
		return "OpenCode Go is at its reserve"
	}
	if err := d.reserveCheck(r, c.runID, kind, "", model, effort, "a one-shot call", false); err != nil {
		return lineOf(err.Error())
	}
	return ""
}

// heldPastCall says the model's hold on its default login ends only after the call's own time is up: waiting for it can
// only use that time up, so a patient call fails at once and its caller can go on to another model.
func (d *Daemon) heldPastCall(ctx context.Context, r store.Reader, kind, model string) bool {
	end, ok := ctx.Deadline()
	if !ok {
		return false
	}
	now := d.now()
	until, _, err := d.modelHoldFor(r, kind, "", model, now)
	return err == nil && until.Sub(now) > time.Until(end)
}

// llmCandidates are the models a call may try now, in rank order, and why each other one was passed over; waitable
// says one of those may come back on its own (a held model, a busy or sleeping engine), so a patient call may wait.
func (d *Daemon) llmCandidates(ctx context.Context, r store.Reader, c *llmCall) (cands []llmCandidate, why []string, waitable bool) {
	if c.named {
		eff := c.effort
		if eff == "" {
			lvl, level := "", routing.Mid // a call with no tier is mid, as the ranked path below
			if c.tier != "" {
				level = levelOfTier(c.tier)
				lvl = level.String()
			}
			// The job a spawn of this work runs as (build_ui, review_risky, …), as the ranked path below takes it.
			eff, _ = d.jobEffortAt(ctx, r, c.kind, c.model, catalogEffortJob(routing.Kind(c.job), level), lvl, "", "", "", c.ln.mode)
		}
		if why := d.backgroundSkip(r, c, c.kind, c.model, c.model); why != "" {
			return nil, []string{routePickName(c.kind, c.model) + ": " + why}, false
		}
		if why := d.localUnavailableFor(r, c.runID, c.model, "", c.pace == routing.PacePatient, true, true); why != "" {
			return nil, []string{routePickName(c.kind, c.model) + ": " + why}, d.localWaitable(c.model)
		}
		if why := d.oneShotQuota(r, c, c.kind, c.model, eff); why != "" {
			return nil, []string{routePickName(c.kind, c.model) + ": " + why}, !d.heldPastCall(ctx, r, c.kind, c.model)
		}
		return []llmCandidate{{kind: c.kind, model: c.model, effort: eff, label: routePickName(c.kind, c.model)}}, nil, false
	}
	kind := routing.Kind(c.job)
	level, namedOnly := routing.Mid, false
	switch c.tier {
	case "light":
		level = routing.Light
	case "strong":
		level = routing.Strong
	case "top":
		level, namedOnly = routing.Strong, true
	}
	strength := kind == routing.Plan || (kind == routing.Review && level == routing.Strong)
	freeFirst := d.kindListed(r, "routing.free_first", kind) || routing.CostFirst(c.pace) && kind != routing.Lead
	band := c.ln.band
	if band == "" {
		band = d.modeBand(r, d.repoMode(r, c.repo))
	}
	job := routing.Job{Kind: kind, Level: level, Strength: strength, Band: band, NamedOnly: namedOnly, Pace: c.pace,
		FreeFirst: freeFirst, NarrowFirst: d.kindListed(r, "routing.narrow_first", kind), LevelWorth: d.levelWorth(r)}
	narrow := c.kind
	if narrow == "local" {
		narrow = ""
	}
	effJob := catalogEffortJob(kind, level) // the job a spawn of this work runs as (build_ui, review_risky, …)
	ranked, notes := d.rankedCandidates(withOneShotPick(ctx), r, job, narrow, c.repo, c.ln)
	why = append(why, notes...)
	var out []llmCandidate
	seenLocal := map[string]bool{}
	// Patient pace: a free or local route that comes back by itself, ranked above a paid one, is waited for (within
	// `pace.patient.max_wait`) instead of the paid one being called (patientRankWait's rule).
	now := d.now()
	maxWait := d.secondsLeaf(r, "pace.patient.max_wait")
	patientCut := c.pace == routing.PacePatient && !c.waitOver && maxWait > 0
	waitAbove := false
	for _, cand := range ranked {
		name := routePickName(cand.CLI, cand.Model)
		if c.kind == "local" && !d.isLocal(cand.CLI, cand.ID) {
			continue
		}
		if d.isLocal(cand.CLI, cand.ID) {
			if seenLocal[cand.ID] {
				continue // one engine call, whichever CLI lists it
			}
			seenLocal[cand.ID] = true
		}
		if reason := d.backgroundSkip(r, c, cand.CLI, cand.ID, cand.Model); reason != "" {
			why = append(why, name+": "+reason)
			continue
		}
		if off, reason := d.kindFiltered(r, cand.CLI, "ask"); off && narrow == "" {
			why = append(why, name+": "+reason)
			continue
		}
		if ok, note := d.kindAvailableModel(r, cand.CLI, cand.ID, c.repo, d.freeOffFor(r, cand.CLI, c.repo), c.effortJob); !ok {
			why = append(why, name+": "+note)
			continue
		}
		if d.skipForJob(r, cand.CLI, cand.ID, effJob) {
			why = append(why, name+": `models.efforts` passes it over for "+effJob)
			continue
		}
		e := c.effort
		if e == "" {
			e = cand.Effort
		}
		eff, _ := d.jobEffortAt(ctx, r, cand.CLI, cand.ID, effJob, level.String(), c.effort, e, cand.Effort, c.ln.mode)
		if len(c.q.Images) > 0 {
			if reason := d.imageSkip(ctx, cand.CLI, cand.ID, d.routeImages(cand.CLI, cand.ID, cand.Images)); reason != "" {
				why = append(why, name+": "+reason)
				continue
			}
		}
		if cand.Waiting != "" {
			why = append(why, name+": "+cand.Waiting)
			waitable = true
			waitAbove = waitAbove || patientCut
			continue
		}
		if reason := d.oneShotQuota(r, c, cand.CLI, cand.ID, eff); reason != "" {
			why = append(why, name+": "+reason)
			waitable = waitable || !d.heldPastCall(ctx, r, cand.CLI, cand.ID)
			if until := d.modelHeldOnAll(r, cand.CLI, cand.ID, now); patientCut && (cand.Free || cand.Local) && !until.IsZero() && until.Sub(now) <= maxWait {
				waitAbove = true
			}
			continue
		}
		if pk := d.peakOf(r, cand.CLI, cand.ID); pk.ok() {
			why = append(why, name+": in its peak window")
			continue
		}
		if waitAbove && !cand.Free && !cand.Local {
			why = append(why, name+" and the paid routes after it: patient pace waits for a free or local route ranked above them")
			break
		}
		out = append(out, llmCandidate{kind: cand.CLI, model: cand.ID, effort: eff, label: name})
	}
	if len(out) == 0 && !waitable {
		// The ranking drops a local model on a full, held or draining engine without saying so: a patient call waits.
		for _, v := range d.localViews() {
			if !v.off && (v.drain || v.held != "" || d.localAgentsBusy(r, v)+d.localCalls(v.name)+outsideBusy(v) >= engineSlots(v)) {
				waitable = true
			}
		}
	}
	if c.background {
		sort.SliceStable(out, func(i, j int) bool {
			return !d.isLocal(out[i].kind, out[i].model) && d.isLocal(out[j].kind, out[j].model)
		})
	}
	return out, why, waitable
}

// backgroundSkip is why a call of the daemon's own leaves a model out ("" when it may take it).
func (d *Daemon) backgroundSkip(r store.Reader, c *llmCall, kind, model, name string) string {
	if !c.background {
		return ""
	}
	if listed := d.freeModelsOff(r, c.repo); listed != "" && (d.lanLocal(model) || kind == opencode.Kind && d.checkNotFree(c.repo, listed, model) != nil) {
		return name + ": " + listed + " keeps its code from free models and other machines (`repos.no_free_models`)"
	}
	if d.isLocal(kind, model) {
		if _, v, ok := d.localSpec(model); !ok || !v.up {
			return "its engine is not up, and a background call never wakes one"
		}
		return ""
	}
	if f := d.factsFor(r, model); !d.trainingAccept(r) && (f.unreadable || f.hasTrain && f.trains || !f.hasTrain && openCodeModel(kind, model)) {
		return name + " may train on prompts (`models.training` has not accepted that)"
	}
	return ""
}

// llmAttempt is one model a call asked, and how it ended.
type llmAttempt struct {
	cand       llmCandidate
	b          oneShotBackend
	since      time.Time
	memWait    *atomic.Bool // non-nil and true while waiting for host memory before starting a CLI process
	unstarted  bool         // its engine never came up, or its CLI had no free slot: the model was not asked
	text, json string
	spent      oneShotOut
	err        error
	cut        bool // the call's end stopped it: err is not its own failure
}

// startLLMAttempt asks one model in the background and sends how it ended to done, which has room for it. release
// gives a local engine's slot back; a CLI's slot is waited for here, so that wait is the attempt's own time. memReady
// is signalled once a CLI attempt passes its memory wait.
func (d *Daemon) startLLMAttempt(ctx context.Context, c *llmCall, a llmAttempt, release func(), memReady chan<- struct{}, done chan<- llmAttempt) {
	go func() {
		defer func() { done <- a }()
		defer func() { a.cut = a.err != nil && ctx.Err() != nil }()
		if release == nil {
			if release, a.err = d.claimCLICall(ctx, d.store.Read(ctx), a.b.kind); a.err != nil {
				a.unstarted = true
				return
			}
		}
		defer release()
		if a.b.via == "cli" {
			free, err := d.waitLLMMemory(ctx, a.b.kind)
			if err != nil {
				a.err, a.unstarted = err, true
				return
			}
			// Release once the process has started and settled into MemAvailable (or sooner when the call ends),
			// so running CLI calls do not hold 400 MB reservations on top of their real RSS.
			var freeOnce sync.Once
			releaseMem := func() { freeOnce.Do(free) }
			settle := time.AfterFunc(llmMemorySettle, releaseMem)
			defer func() {
				settle.Stop()
				releaseMem()
			}()
			if a.memWait != nil {
				a.memWait.Store(false)
				select {
				case memReady <- struct{}{}:
				default:
				}
			}
		}
		if a.b.engine != "" {
			if a.err = d.wakeLocal(ctx, nil, a.b.model); a.err != nil {
				a.unstarted = true
				return
			}
		}
		a.text, a.json, a.spent, a.err = d.tryLLMCandidate(ctx, c, a.b)
	}()
}

// waitingMem reports whether any running attempt is still blocked on host memory before starting its CLI process.
func waitingMem(running map[string]llmAttempt) bool {
	for _, a := range running {
		if a.memWait != nil && a.memWait.Load() {
			return true
		}
	}
	return false
}

// waitLLMMemory holds a call back while the machine has no room for one more CLI process, by the check an agent's launch
// passes, until the call's own time is over. Calls come in dozens, each a process of some hundred MB, and a machine that
// swaps answers nobody.
func (d *Daemon) waitLLMMemory(ctx context.Context, kind string) (release func(), err error) {
	id := fmt.Sprintf("llm %d", d.rt.llm.starts.Add(1))
	var lastErr error
	for {
		if err = d.checkMemory(d.store.Read(ctx), "a one-shot "+kind+" call", id, true); err == nil {
			return func() { d.rt.guard.release(id) }, nil
		}
		if ctx.Err() == nil || lastErr == nil {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return nil, lastErr
		case <-time.After(llmMemoryPoll):
		}
	}
}

// runLLMCall asks the candidates until one answers (checked against the schema when there is one), the attempts run
// out or the call's time does. A model that fails is followed by the next at once. One still without an answer when its
// share of the time is over (what is left, divided by the attempts left, at most llmShareMax) keeps running and the
// next is asked beside it: the first answer wins and the others are stopped, so a stuck model leaves time for the
// ones after it and a slow one is never cut off. A patient call waits for a local slot or a free reset instead of
// failing.
func (d *Daemon) runLLMCall(ctx context.Context, c *llmCall) (*v1.CompleteResponse, string, string, error) {
	out := &v1.CompleteResponse{}
	tried := map[string]bool{}
	// passed is why each model gave no answer, its latest reason only: a wait's first look ("in use by …") is no longer
	// true once the call went on, and read beside the last one it says the engine is in use when it is off.
	var passed []string
	notePassed := func(name, why string) {
		s := name + ": " + why
		for i, p := range passed {
			if was, _, _ := strings.Cut(p, ": "); was == name {
				passed[i] = s
				return
			}
		}
		passed = append(passed, s)
	}
	maxWait := d.secondsLeaf(d.store.Read(ctx), "pace.patient.max_wait")
	begun := d.now()
	waitUntil := begun.Add(maxWait)
	var lastKind, lastModel string

	actx, stop := context.WithCancel(ctx)
	running := map[string]llmAttempt{}
	done := make(chan llmAttempt)
	memReady := make(chan struct{}, 1)
	// count takes an attempt that ended off the running ones and adds what it spent.
	count := func(a llmAttempt) {
		delete(running, a.cand.label)
		out.InputTokens += a.spent.In
		out.OutputTokens += a.spent.Out
		out.CostUsd += a.spent.Cost
		c.reasoning += a.spent.Reasoning
	}
	defer func() { // the attempts another one beat: stopped, and waited for
		stop()
		for len(running) > 0 {
			count(<-done)
		}
	}()
	noteFailed := func(a llmAttempt) {
		why := lineOf(a.err.Error())
		if a.cut {
			// Ended by the call, not by itself: the CLI's own words ("signal: killed") would hide that.
			why = "no answer in " + roundSecs(d.now().Sub(a.since)) + ", when the call's time ran out (" + roundSecs(d.now().Sub(begun)) + " in all)"
			if a.unstarted {
				why += "; " + lineOf(a.err.Error())
			}
		}
		notePassed(a.cand.label, why)
	}
	timedOut := func() error {
		return connect.NewError(connect.CodeDeadlineExceeded, d.llmFailed(c, passed))
	}
	asleep := map[string]bool{} // engines that did not come up since the last wait: not asked again before the next one
	needStart := true
	for {
		freed := d.llmFreed() // taken before the look, so a slot freed during it is not missed
		c.waitOver = !d.now().Before(waitUntil)
		waitable := len(asleep) > 0
		if needStart && int(out.Attempts) < c.attempts {
			needStart = false
			r := d.store.Read(ctx)
			cands, why, mayWait := d.llmCandidates(ctx, r, c)
			waitable = waitable || mayWait
			goUsable := sync.OnceValue(func() string { return d.goGatewayReason(ctx) })
			started := false
			for _, cand := range cands {
				if tried[cand.label] || asleep[cand.label] {
					continue
				}
				b, err := d.oneShotBackendFor(ctx, cand.kind, cand.model, cand.effort, goUsable)
				if err != nil {
					tried[cand.label] = true
					notePassed(cand.label, err.Error())
					continue
				}
				if b.argvPrompt && len(promptWithSchema(c.q, true, true)) > argvPromptMax() {
					tried[cand.label] = true
					notePassed(cand.label, "its CLI takes the prompt as an argument, and this one is too long for that")
					continue
				}
				var release func()
				if b.engine != "" {
					rel, ok := d.claimLocalCall(r, c.runID, b.engine, c.who, c.named)
					if !ok {
						notePassed(cand.label, "engine "+b.engine+" has no free slot")
						waitable = true
						continue // not tried: a patient call may wait for it
					}
					release = rel
				}
				tried[cand.label], started = true, true
				out.Attempts++
				lastKind, lastModel = b.kind, b.model
				out.Effort, out.Backend = b.effort, b.via
				a := llmAttempt{cand: cand, b: b, since: d.now()}
				if b.via == "cli" {
					a.memWait = new(atomic.Bool)
					a.memWait.Store(true)
				}
				running[cand.label] = a
				d.startLLMAttempt(actx, c, a, release, memReady, done)
				break
			}
			if !started {
				for _, w := range why {
					if name, reason, _ := strings.Cut(w, ": "); !tried[name] && !asleep[name] {
						notePassed(name, reason) // a tried one keeps its failure
					}
				}
			}
		}
		if len(running) == 0 {
			// Nothing could start. A patient call waits for a local slot or a free reset; any other call fails now.
			if int(out.Attempts) >= c.attempts || c.pace != routing.PacePatient || !waitable || !d.now().Before(waitUntil) {
				return out, lastKind, lastModel, d.llmFailed(c, passed)
			}
			select {
			case <-ctx.Done():
				return out, lastKind, lastModel, timedOut()
			case <-freed:
			case <-time.After(llmWaitPoll):
			}
			clear(asleep)
			needStart = true
			continue
		}
		var share <-chan time.Time
		if left := c.attempts - int(out.Attempts); left > 0 && !c.named && !waitingMem(running) {
			share = time.After(llmShare(ctx, left+1))
		}
		select {
		case <-memReady:
			for label, a := range running {
				if a.memWait != nil && !a.memWait.Load() {
					a.memWait = nil
					a.since = d.now()
					running[label] = a
				}
			}
		case <-share: // the next one is asked beside those still running
			needStart = true
		case a := <-done:
			for {
				count(a)
				if a.err == nil {
					for _, o := range running {
						notePassed(o.cand.label, "still no answer after "+roundSecs(d.now().Sub(o.since))+", when a model asked beside it answered")
					}
					out.Text, out.Json = a.text, a.json
					out.Kind, out.Model, out.Effort, out.Backend = a.b.kind, a.b.model, a.b.effort, a.b.via
					out.Passed = passed
					return out, a.b.kind, a.b.model, nil
				}
				noteFailed(a)
				if ctx.Err() == nil || len(running) == 0 {
					break
				}
				a = <-done // the call's time is over: the others end now too, and one may still have answered
			}
			if ctx.Err() != nil {
				return out, lastKind, lastModel, timedOut()
			}
			if a.unstarted {
				// Not asked: a patient call waits for the engine's next start.
				delete(tried, a.cand.label)
				asleep[a.cand.label] = true
				out.Attempts--
			}
			needStart = true
		}
	}
}

// llmShare is how long a model is waited for before the next is asked beside it: the call's time left, divided by the
// attempts left (this one included), between llmWaitPoll and llmShareMax.
func llmShare(ctx context.Context, attempts int) time.Duration {
	dl, ok := ctx.Deadline()
	if !ok {
		return llmShareMax
	}
	return max(llmWaitPoll, min(time.Until(dl)/time.Duration(attempts), llmShareMax))
}

func roundSecs(t time.Duration) string { return t.Round(time.Second).String() }

// llmFailed is a call's error once every candidate was passed over or failed.
func (d *Daemon) llmFailed(c *llmCall, passed []string) error {
	what := c.job
	if c.tier != "" {
		what += " at " + c.tier
	}
	if c.named {
		what = routePickName(c.kind, c.model)
	}
	if len(passed) == 0 {
		passed = []string{"no model on this host fits"}
	}
	return connect.NewError(connect.CodeUnavailable, fmt.Errorf("no model could answer the one-shot call (%s): %s", what, strings.Join(passed, "; ")))
}

// tryLLMCandidate asks one model, with one repair turn when its answer does not match the schema. A limit it meets
// holds the model as an agent's would.
func (d *Daemon) tryLLMCandidate(ctx context.Context, c *llmCall, b oneShotBackend) (text, structured string, spent oneShotOut, err error) {
	q := c.q
	q.Effort = b.effort
	for turn := 0; turn < 2; turn++ {
		if b.argvPrompt && turn == 1 && len(promptWithSchema(q, true, true)) > argvPromptMax() {
			return "", "", spent, errors.New("the repair prompt is too long for a CLI that takes the prompt as an argument")
		}
		res, rerr := b.run(ctx, q)
		spent.In += res.In
		spent.Out += res.Out
		spent.Reasoning += res.Reasoning
		spent.Cost += res.Cost
		if rerr != nil {
			d.noteLLMLimit(ctx, b, rerr)
			return "", "", spent, rerr
		}
		if c.schema == nil {
			if strings.TrimSpace(res.Text) == "" {
				return "", "", spent, errors.New("an empty answer")
			}
			d.clearLLMFreeHold(ctx, b)
			return res.Text, "", spent, nil
		}
		raw := res.Structured
		if raw == "" {
			raw = res.Text
		}
		val, verr := checkAgainstSchema(c.schema, raw)
		if verr == nil {
			d.clearLLMFreeHold(ctx, b)
			return res.Text, val, spent, nil
		}
		if turn == 1 {
			return "", "", spent, fmt.Errorf("the answer did not match the schema after a repair turn: %v", verr)
		}
		q.Prompt = c.q.Prompt + "\n\nYour previous answer was:\n" + lastChars(raw, 4000) +
			"\n\nIt does not match the required JSON Schema: " + lastChars(verr.Error(), 1000) +
			"\nAnswer again with only the corrected JSON value."
	}
	return "", "", spent, errors.New("no answer")
}

// llmLimitRE is how a CLI or engine words a usage or rate limit, or a model it won't serve now.
var llmLimitRE = regexp.MustCompile(`(?i)usage limit|rate.?limit|\b429\b|quota|limit reached|limit exceeded|FreeUsageLimitError|model is unavailable|model unavailable|too many requests|overloaded`)

// noteLLMLimit holds a model a call met a limit on, as an agent's limit would (noteLimit): the model, Go's group or
// OpenCode's free pool, until its reset or for `limits.hold`. A local engine has no vendor limit: nothing to hold.
func (d *Daemon) noteLLMLimit(ctx context.Context, b oneShotBackend, err error) {
	if b.engine != "" || !llmLimitRE.MatchString(err.Error()) {
		return
	}
	kind := b.kind
	a := &v1.Agent{Kind: kind, Model: b.model}
	// The text has no reset time: OpenCode's own short hold for an OpenCode model, else noteLimit's fallback for the
	// CLI (`limits.hold`, or Grok Build's pool reset).
	rl := &adapterv1.RateLimited{Message: lastChars(err.Error(), 500)}
	if kind == opencode.Kind && !goModel(kind, b.model) {
		rl.ResetIn = opencode.DefaultRateHold.String()
	}
	if werr := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error { return d.noteLimit(tx, a, rl, tx.Now()) }); werr != nil && ctx.Err() == nil {
		d.log.Warn("holding a model a one-shot call met a limit on", "kind", kind, "model", b.model, "err", werr)
	}
}

// clearLLMFreeHold lifts a free model's hold once a call was served on it, as an agent's served reply does.
func (d *Daemon) clearLLMFreeHold(ctx context.Context, b oneShotBackend) {
	if b.engine != "" || !d.planFree(b.kind, b.model) {
		return
	}
	a := &v1.Agent{Kind: b.kind, Model: b.model}
	if err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error { return d.clearFreeHold(tx, a) }); err != nil && ctx.Err() == nil {
		d.log.Warn("lifting a free model's hold after a one-shot call", "model", b.model, "err", err)
	}
}

// goGatewayReason says why an OpenCode Go model can't run through Claude Code's gateway now ("" when it can): no Go
// key, Claude Code not usable, or Go's meter at its limit.
func (d *Daemon) goGatewayReason(ctx context.Context) string {
	if _, err := d.goKey(); err != nil {
		return "no OpenCode Go key on this host"
	}
	if reason := d.cliSkipReason(claude.Kind); reason != "" {
		return "Claude Code is " + reason
	}
	if m, ok := d.goUsage(ctx, "", false, false); ok && goMeterLocked(m, d.now()) {
		return "OpenCode Go's usage limit is reached"
	}
	return ""
}

// denyLoader refuses every schema that is not the call's own: a `$ref` never reads a file or the network.
type denyLoader struct{}

func (denyLoader) Load(url string) (any, error) {
	return nil, fmt.Errorf("a $ref to %s: only references inside the schema itself are allowed", url)
}

// compileCallSchema compiles a call's JSON Schema with no loader: a `$ref` outside it is refused.
func compileCallSchema(text string) (*jsonschema.Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(strings.NewReader(text))
	if err != nil {
		return nil, fmt.Errorf("not JSON: %w", err)
	}
	c := jsonschema.NewCompiler()
	c.UseLoader(denyLoader{})
	const url = "https://mesh.invalid/call-schema.json"
	if err := c.AddResource(url, doc); err != nil {
		return nil, err
	}
	return c.Compile(url)
}

// fencedJSON is a JSON value a model wrapped in a code fence.
var fencedJSON = regexp.MustCompile("(?s)```(?:json)?\\s*(.*?)\\s*```")

// checkAgainstSchema reads a JSON value from a model's answer (the whole answer, else a fenced block, else the
// outermost object or array) and checks it against the schema; it returns the value compact.
func checkAgainstSchema(sch *jsonschema.Schema, answer string) (string, error) {
	s := strings.TrimSpace(answer)
	tries := []string{s}
	if m := fencedJSON.FindStringSubmatch(s); m != nil {
		tries = append(tries, m[1])
	}
	for _, pair := range [][2]string{{"{", "}"}, {"[", "]"}} {
		if i, j := strings.Index(s, pair[0]), strings.LastIndex(s, pair[1]); i >= 0 && j > i {
			tries = append(tries, s[i:j+1])
		}
	}
	var lastErr error = errors.New("the answer holds no JSON value")
	for _, t := range tries {
		v, err := jsonschema.UnmarshalJSON(strings.NewReader(t))
		if err != nil {
			continue
		}
		if err := sch.Validate(v); err != nil {
			lastErr = errors.New(strings.Join(strings.Fields(strings.TrimPrefix(err.Error(), "jsonschema validation failed with 'https://mesh.invalid/call-schema.json#'")), " "))
			continue
		}
		var b bytes.Buffer
		if err := json.Compact(&b, []byte(t)); err != nil {
			return t, nil
		}
		return b.String(), nil
	}
	return "", lastErr
}

// llmUsage is `mesh usage`'s one-shot lines: calls and tokens by CLI and model over a day and a week.
func llmUsage(r store.Reader, now time.Time) []*v1.OneShotUsage {
	week, err := r.LLMCallTotals(now.Add(-7 * 24 * time.Hour))
	if err != nil || len(week) == 0 {
		return nil
	}
	day, _ := r.LLMCallTotals(now.Add(-24 * time.Hour))
	byKey := map[string]store.LLMCallTotal{}
	for _, t := range day {
		byKey[t.Kind+"\x00"+t.Model] = t
	}
	var out []*v1.OneShotUsage
	for _, t := range week {
		dt := byKey[t.Kind+"\x00"+t.Model]
		out = append(out, &v1.OneShotUsage{Kind: t.Kind, Model: t.Model,
			CallsDay: int32(dt.Calls), InputTokensDay: dt.InputTokens, OutputTokensDay: dt.OutputTokens, //nolint:gosec // G115: call counts are small
			CallsWeek: int32(t.Calls), InputTokensWeek: t.InputTokens, OutputTokensWeek: t.OutputTokens, //nolint:gosec // G115: call counts are small
			CostUsdWeek: t.CostUSD, FailedWeek: int32(t.Failed)}) //nolint:gosec // G115: call counts are small
	}
	return out
}
