package daemon

// Usage limits: an agent whose CLI reported one (a `RateLimited` event: agy's 429 `Stop`, Claude's `StopFailure`)
// sits at LIMITED, where doorbells wait because the turn they start would fail on the same quota. The daemon
// persists which models are held (until when) in SQLite (`model_limits`) so a restart never forgets them, and
// acts on it twice:
//
//   - A tier's chain is walked past held models (and agy models at the reserve): a new agent, an approve and a
//     switch to a tier take the first model with quota left (bin/mesh's plan_model), and `SwitchAgent next` the
//     first free one after the agent's own.
//   - limitPass moves a LIMITED agent on its own (setting `limits.auto`): to the next free model of its chain when
//     the limit is its model's (`switch`), else, once the limit is over, it reopens the agent on the same model with
//     a note to carry on (`switch` and `continue`). Both are reopens of the agent's own conversation.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// holdAll is the model key of a hold on every model of a kind: an account-wide limit.
const holdAll = "*"

// holdGroup is the provider group a model belongs to ("opencode-go/*"): a hold on the group holds every model of that
// provider (its allowance is shared). "" when the model names no provider.
func holdGroup(model string) string {
	if i := strings.IndexByte(model, '/'); i > 0 {
		return model[:i] + "/*"
	}
	return ""
}

// modelHoldFor is a model's active hold as that model sees it: a model free on its plan (planFree) is outside its
// plan's shared allowance, so only a hold on the model itself stops it, never the kind-wide "*" or its provider
// group; any other model also sees those.
func (d *Daemon) modelHoldFor(r store.Reader, kind, model string, now time.Time) (time.Time, bool, error) {
	if d.planFree(kind, model) {
		return r.ModelHoldExact(kind, model, now)
	}
	return r.ModelHold(kind, model, now)
}

// modelHoldLine is the line `mesh usage` shows for an active hold.
func modelHoldLine(l store.ModelLimit) string {
	until := l.Until.UTC().Format(time.RFC3339)
	switch {
	case l.Kind == opencode.Kind && l.Model == goGroup:
		return fmt.Sprintf("every OpenCode Go model until %s", until)
	case l.Kind == claude.Kind && strings.HasPrefix(l.Model, opencodeGoPrefix):
		return fmt.Sprintf("Claude Code on %s failed the canary until %s", bareGoModel(l.Model), until)
	case l.Model == holdAll:
		return fmt.Sprintf("%s every model until %s", l.Kind, until)
	case l.Kind == opencode.Kind:
		return fmt.Sprintf("opencode %s until %s", l.Model, until)
	default:
		return fmt.Sprintf("%s %s until %s", l.Kind, l.Model, until)
	}
}

// activeModelHolds lists every model held at a limit now, of any kind, each with its `mesh usage` line.
func activeModelHolds(r store.Reader, now time.Time) ([]*v1.ModelHold, error) {
	limits, err := r.ModelLimits("")
	if err != nil {
		return nil, err
	}
	var out []*v1.ModelHold
	for _, l := range limits {
		if l.Until.After(now) {
			out = append(out, &v1.ModelHold{Kind: l.Kind, Model: l.Model, Until: timestamppb.New(l.Until), About: modelHoldLine(l)})
		}
	}
	return out, nil
}

// holdTime is how long a limit that named no reset holds its model.
func (d *Daemon) holdTime(r store.Reader) time.Duration {
	v, err := d.Setting(r, "limits.hold")
	if err != nil {
		return 30 * time.Minute
	}
	return time.Duration(v.(float64) * float64(time.Second))
}

// limitHoldMax is the longest hold a reported limit writes: past the longest real window (Claude's week), so an
// agent's report, which it can forge, can't hold a model for every run for good.
const limitHoldMax = 8 * 24 * time.Hour

// limitUntil is when a reported limit ends: the reset time it named (Claude), else its relative reset (agy's
// "Resets in 1h2m3s"), else `hold` after it was reported.
func limitUntil(rl *adapterv1.RateLimited, at time.Time, hold time.Duration) time.Time {
	// A reset time already past belongs to an earlier window (the CLI repeated an old line, or the report arrived
	// after its reset): it is no reset for this report, so fall through to the relative reset or the hold instead of
	// writing a hold that is already over (settle would wake "limit reset" at once, #442).
	if rl.ResetAt != nil {
		if t := rl.ResetAt.AsTime(); t.After(at) {
			return t
		}
	}
	if rl.ResetIn != "" {
		if d, err := time.ParseDuration(rl.ResetIn); err == nil && d > 0 {
			return at.Add(d)
		}
	}
	return at.Add(hold)
}

// noteLimit records the limit an agent's CLI reported: its model is held until the reset the CLI named, else for
// `limits.hold`; an account-wide limit holds every model of the kind. A model free on its plan is outside the
// plan's shared allowance, so even an account-wide report holds only that model.
//
// The report is the agent's to send (ReportHook), so what it says is bounded: the hold ends at most limitHoldMax from
// now. A longer real limit is held again when the CLI meets it again.
func (d *Daemon) noteLimit(tx *store.Tx, a *v1.Agent, rl *adapterv1.RateLimited, at time.Time) error {
	until := limitUntil(rl, at, d.holdTime(tx.Reader))
	now := d.now()
	// A model free on its plan is capped per model for the day, not by a short rate window: a plain rate limit that
	// named no reset (the classifier's DefaultRateHold) holds it like the plan's own usage limit, hours not minutes.
	// One that named a reset keeps it (the traffic is back then, and a retry still in flight is the CLI's), and the
	// cap below still bounds the hold.
	if d.planFree(a.Kind, a.Model) && rl.ResetAt == nil && rl.ResetIn == opencode.DefaultRateHold.String() {
		if _, named := opencode.NamedReset(rl.Message); !named {
			if t := at.Add(opencode.DefaultLimitHold); t.After(until) {
				until = t
			}
		}
	}
	if !until.After(now) {
		return nil // nothing to hold: the reset it named is already past
	}
	if most := now.Add(limitHoldMax); until.After(most) {
		until = most
	}
	if goModel(a.Kind, a.Model) {
		return d.noteGoLimit(tx, a, rl, until)
	}
	model := a.Model
	if (rl.AllModels || model == "") && !d.planFree(a.Kind, a.Model) {
		model = holdAll
	}
	if err := tx.PutModelLimit(a.Kind, model, until); err != nil {
		return err
	}
	// An OpenCode free model's daily cap is worth showing: record the hit, and count the tokens the model spent
	// toward it once the write has committed (a scan of OpenCode's database, never on the write path).
	if a.Kind == opencode.Kind && a.Model != "" && !goModel(a.Kind, a.Model) {
		if costs, ok := d.openCodeCosts(); ok && costs[a.Model] == opencode.CostZero {
			since, counts := d.limitWindowStart(tx.Reader, a.Model, at)
			if err := tx.AddModelLimitHit(a.Kind, a.Model, at, until, 0); err != nil {
				return err
			}
			if counts {
				tx.AfterCommit(func() { d.countLimitHitTokens(a.Model, at, since) })
			}
			if err := tx.PruneModelLimitHits(at.Add(-8 * 24 * time.Hour)); err != nil {
				return err
			}
		}
	}
	return nil
}

// limitWindowStart is when the tokens that a free model's hit at `at` counts began: the reset of its last hit, else a
// day before (its cap is daily). A hit while the last one still holds the model (the reset is after `at`) is a
// repeat of that limit, not a new window: counts is false for it.
func (d *Daemon) limitWindowStart(r store.Reader, model string, at time.Time) (since time.Time, counts bool) {
	since = at.Add(-24 * time.Hour)
	hits, err := r.ModelLimitHits(opencode.Kind, at.Add(-8*24*time.Hour))
	if err != nil {
		return since, true
	}
	for _, h := range hits {
		if h.Model != model || !h.HitAt.Before(at) {
			continue
		}
		if h.ResetsAt.After(at) {
			return since, false
		}
		if h.ResetsAt.After(since) {
			since = h.ResetsAt
		}
	}
	return since, true
}

// countLimitHitTokens counts what `model` spent since `since` in OpenCode's database and writes it onto the hit
// recorded at `hitAt`, in the background (the daemon's quota estimate reads it back: `mesh usage`).
func (d *Daemon) countLimitHitTokens(model string, hitAt, since time.Time) {
	dbPath := d.opencodeDBPathForCost()
	if dbPath == "" {
		return
	}
	d.goBG(func() {
		n := opencode.ModelTokensSince(dbPath, model, since)
		if n <= 0 {
			return
		}
		ctx, cancel := d.stopCtx()
		defer cancel()
		if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
			return tx.SetModelLimitHitTokens(opencode.Kind, model, hitAt, n)
		}); err != nil && ctx.Err() == nil {
			d.log.Warn("counting a free model's tokens at its limit", "model", model, "err", err)
		}
	})
}

// noteGoLimit records a limit an agent on a Go model reported. Every Go model shares one allowance, so a usage-window
// limit (or a kind-wide one) holds them all at once on (opencode, goGroup), while a plain 429 holds only its own model;
// it is never a hold on the Claude plan, which would stop the Claude agents on Anthropic models. A Go model free on
// its plan is outside that allowance, so even a usage-window report holds only its own model. The Go meter is
// refreshed in the background: the write is inside a store transaction, and goUsage opens its own.
func (d *Daemon) noteGoLimit(tx *store.Tx, a *v1.Agent, rl *adapterv1.RateLimited, until time.Time) error {
	group := rl.AllModels || a.Model == "" || goUsageWindow(rl.Message)
	if d.planFree(a.Kind, a.Model) {
		group = false
	}
	model := a.Model
	if group {
		model = goGroup
	}
	if err := tx.PutModelLimit(opencode.Kind, model, until); err != nil {
		return err
	}
	if group {
		d.goBG(func() { d.goUsage(context.Background(), true, true) })
	}
	return nil
}

// turnServed is a turn's end as the caller saw it: the model that served the reply and when it completed. A poll
// knows both; a hook fires at the turn's end and knows neither.
type turnServed struct {
	model     string
	completed time.Time
}

// clearFreeHold lifts a free model's hold once a turn through it ended on its own: the answer shows the cap is back.
// Only the exact model row is read and deleted, never a paid model's, a kind-wide "*" or a provider group's (a model
// free on its plan is outside those holds anyway). The poller never turns a failed turn into TurnEnded and the report
// path drops a late idle on a limited agent, so a failure cannot clear its own hold (an interrupted turn can, once).
// A poll's TurnEnded carries the reply it read (turnServed): only a reply that model served, completed after the hold
// was written, is the model answering again. A teammate's reply on the same model, or one that finished before the
// hold, is polled late and must not lift it.
func (d *Daemon) clearFreeHold(tx *store.Tx, a *v1.Agent, served ...turnServed) error {
	if a.Kind != opencode.Kind || a.Model == "" || !d.planFree(a.Kind, a.Model) {
		return nil
	}
	hold, known, err := tx.ModelHoldRow(a.Kind, a.Model)
	if err != nil || !known {
		return err
	}
	if len(served) > 0 {
		if served[0].model != "" && served[0].model != a.Model {
			return nil
		}
		if served[0].completed.IsZero() || !served[0].completed.After(hold.UpdatedAt) {
			return nil
		}
	}
	if err := tx.DeleteModelLimit(a.Kind, a.Model); err != nil {
		return err
	}
	// The cap is over for `mesh usage` too: a hit that still says it resets later would show that reset and make
	// the next cap inside it count as a repeat (no tokens counted).
	return tx.CloseModelLimitHit(a.Kind, a.Model, d.now())
}

// ClearModelHold lifts a usage-limit hold now instead of at its reset, for a limit that turned out not to be one: the
// named model and its provider group, or every hold of the kind when the model is empty. A device's call: an agent
// must not lift its own limit.
func (d *Daemon) ClearModelHold(ctx context.Context, req *connect.Request[v1.ClearModelHoldRequest]) (*connect.Response[v1.ClearModelHoldResponse], error) {
	m := req.Msg
	kind := strings.ToLower(strings.TrimSpace(m.Kind))
	if kind == "" {
		return nil, invalid("kind is required")
	}
	model := strings.TrimSpace(m.Model)
	out := &v1.ClearModelHoldResponse{}
	_, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceClearModelHoldProcedure, out, func(tx *store.Tx) error {
		now := d.nowTime()
		out.Released, out.Holds = nil, nil
		limits, err := tx.ModelLimits(kind)
		if err != nil {
			return err
		}
		targets := map[string]bool{}
		if model == "" {
			for _, l := range limits {
				targets[l.Model] = true
			}
		} else {
			targets[model] = true
			if g := holdGroup(model); g != "" {
				targets[g] = true
			}
		}
		for _, l := range limits {
			if !targets[l.Model] {
				continue
			}
			if err := tx.DeleteModelLimit(l.Kind, l.Model); err != nil {
				return err
			}
			if l.Until.After(now) {
				out.Released = append(out.Released, &v1.ModelHold{Kind: l.Kind, Model: l.Model, Until: timestamppb.New(l.Until), About: modelHoldLine(l)})
			}
		}
		out.Holds, err = activeModelHolds(tx.Reader, now)
		return err
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// firstFreeJob is the first model of a chain with quota left (not held in SQLite and not under agy's reserve); with
// every one held or spent, the one freed first (or with the most quota left). Returns "" when no launchable
// model is in `chain` (never the literal unexpanded `free` family). For a `models.efforts` job, a model whose entry is `skip` is passed
// over when another model of the chain is not (never locking anyone out: a chain of only skipped models
// still walks), and agy's reserve is checked at the effort the model would run at for this job.
func (d *Daemon) firstFreeJob(r store.Reader, kind, effort string, chain []string, reviewer bool, job string) string {
	if job != "" {
		var kept []string
		for _, m := range chain {
			if !d.skipForJob(r, kind, m, job) {
				kept = append(kept, m)
			}
		}
		if len(kept) > 0 {
			chain = kept
		}
	}
	chain = d.allowGoChain(r, chain) // a Go model the host doesn't allow is skipped, never picked
	now := d.nowTime()
	var best string
	var bestAt time.Time
	var agySpent *struct {
		left  int
		model string
	}
	lim := d.reserveLimits(r, kind)
	for _, m := range chain {
		if m == "" || (kind == opencode.Kind && m == opencode.FreeFamily) {
			continue
		}
		if goModel(kind, m) {
			// A Go entry draws the Go plan, not the agent kind's, and is stopped by the Go lockout and a canary
			// hold, never by a hold on the Claude plan. A Claude worker also needs the key the daemon injects; an
			// OpenCode one gets its own as before.
			if kind == claude.Kind {
				if _, err := d.goKey(); err != nil {
					continue
				}
			}
			glim := d.reserveLimits(r, opencode.Kind)
			until, _, err := d.goEntryHold(r, kind, m, now)
			if err != nil {
				continue
			}
			if until.IsZero() {
				if !glim.off() && d.goModelAtReserveCached(m, glim, reviewer) != nil {
					continue // at its plan's reserve: fall to the next model (a free one, or another CLI)
				}
				return m
			}
			if best == "" || until.Before(bestAt) {
				best, bestAt = m, until
			}
			continue
		}
		until, _, err := d.modelHoldFor(r, kind, m, now)
		if err != nil {
			continue
		}
		if until.IsZero() {
			if kind == "agy" && !lim.off() {
				eff := effort
				if job != "" {
					eff = d.effortForModel(context.Background(), r, kind, m, job, effort)
				}
				if hit := d.agyModelAtReserveCached(m, eff, lim, reviewer); hit != nil {
					if agySpent == nil || hit.left > agySpent.left {
						agySpent = &struct {
							left  int
							model string
						}{hit.left, m}
					}
					continue
				}
			}
			return m
		}
		if best == "" || until.Before(bestAt) {
			best, bestAt = m, until
		}
	}
	if agySpent != nil {
		return agySpent.model
	}
	return best
}

// goEntryHold is the end of the latest hold that stops a Go chain entry: the Go lockout on (opencode, goGroup), which
// every Go model shares, a plain 429's hold on the model itself, and, for a Claude worker, a canary hold on
// (claude, <model>). A hold on the Claude plan does not stop it.
func (d *Daemon) goEntryHold(r store.Reader, kind, model string, now time.Time) (time.Time, bool, error) {
	if kind != claude.Kind {
		return d.modelHoldFor(r, kind, model, now)
	}
	// A Go model free on its plan is outside Go's shared allowance, so the group lockout does not stop it.
	var until time.Time
	known := false
	if !d.planFree(kind, model) {
		var err error
		until, known, err = r.ModelHoldExact(opencode.Kind, goGroup, now)
		if err != nil {
			return time.Time{}, false, err
		}
	}
	for _, key := range [][2]string{{opencode.Kind, model}, {claude.Kind, model}} {
		u, k, err := r.ModelHoldExact(key[0], key[1], now)
		if err != nil {
			return time.Time{}, false, err
		}
		known = known || k
		if u.After(until) {
			until = u
		}
	}
	return until, known, nil
}

// limitHolds is the active hold that decides what a limited agent does next, and the account-wide hold of its kind:
// a Go model is stopped by the Go lockout, its own 429 and a canary hold, never by a Claude hold, and has no separate
// account-wide entry because the group covers every Go model.
func (d *Daemon) limitHolds(r store.Reader, a *v1.Agent, now time.Time) (held, allHeld time.Time, known bool, err error) {
	if goModel(a.Kind, a.Model) {
		held, known, err = d.goEntryHold(r, a.Kind, a.Model, now)
		return
	}
	if d.planFree(a.Kind, a.Model) {
		// A model free on its plan is outside the plan's shared allowance: only its own hold stops it, and there
		// is no account-wide hold for it.
		held, known, err = r.ModelHoldExact(a.Kind, a.Model, now)
		return
	}
	if held, known, err = r.ModelHold(a.Kind, a.Model, now); err != nil {
		return
	}
	allHeld, _, err = r.ModelHold(a.Kind, holdAll, now)
	return
}

// soonestHold returns the earliest active hold expiry among models in `chain`, or zero if none are held.
func (d *Daemon) soonestHold(r store.Reader, kind string, chain []string) time.Time {
	now := d.now()
	var soonest time.Time
	for _, m := range chain {
		until, _, err := d.modelHoldFor(r, kind, m, now)
		if goModel(kind, m) {
			until, _, err = d.goEntryHold(r, kind, m, now)
		}
		if err == nil && !until.IsZero() && (soonest.IsZero() || until.Before(soonest)) {
			soonest = until
		}
	}
	return soonest
}

// nextFreeJob is the first model after position i of a chain with quota left (not held and not under agy's
// reserve), or "". For a `models.efforts` job, models after i whose entry for the job is `skip` are
// passed over when another is not, and agy's reserve is checked at each model's mapped effort.
func (d *Daemon) nextFreeJob(r store.Reader, kind, effort string, chain []string, i int, reviewer bool, job string) string {
	now := d.now()
	lim := d.reserveLimits(r, kind)
	rest := chain[i+1:]
	if job != "" {
		var kept []string
		for _, m := range rest {
			if !d.skipForJob(r, kind, m, job) {
				kept = append(kept, m)
			}
		}
		if len(kept) > 0 {
			rest = kept
		}
	}
	for _, m := range rest {
		if m == "" || (kind == opencode.Kind && m == opencode.FreeFamily) || !d.goAllowed(r, m) {
			continue
		}
		if goModel(kind, m) {
			if kind == claude.Kind {
				if _, err := d.goKey(); err != nil {
					continue // no key: the allowance can't be spent
				}
			}
			glim := d.reserveLimits(r, opencode.Kind)
			until, _, err := d.goEntryHold(r, kind, m, now)
			if err != nil || !until.IsZero() {
				continue
			}
			if !glim.off() && d.goModelAtReserveCached(m, glim, reviewer) != nil {
				continue
			}
			return m
		}
		until, _, err := d.modelHoldFor(r, kind, m, now)
		if err != nil || !until.IsZero() {
			continue
		}
		if kind == "agy" && !lim.off() {
			eff := effort
			if job != "" {
				eff = d.effortForModel(context.Background(), r, kind, m, job, effort)
			}
			if d.agyModelAtReserveCached(m, eff, lim, reviewer) != nil {
				continue
			}
		}
		return m
	}
	return ""
}

// limitsAuto is the `limits.auto` policy: "off", "continue" or "switch"; anything else counts as off.
func (d *Daemon) limitsAuto(r store.Reader) string {
	// A value stored before `Choices` were enforced and outside them (a host that wrote "none") is off, as it always
	// was, not the default: Setting would answer "switch" and start moving limited agents.
	if rec, err := r.Setting("limits.auto"); err == nil {
		var s string
		if json.Unmarshal([]byte(rec.Value), &s) == nil && (s == "continue" || s == "switch") {
			return s
		}
		return "off"
	}
	v, err := d.Setting(r, "limits.auto")
	if err != nil {
		return "off"
	}
	switch s, _ := v.(string); s {
	case "continue", "switch":
		return s
	}
	return "off"
}

// limitPass moves the agents at a usage limit on, as `limits.auto` says (with "off" it moves none, but still
// settles a round member that can't answer in time). It looks at each non-root LIMITED agent with no reopen
// pending; the root's model is the user's, so the root or the user moves a root.
func (d *Daemon) limitPass(ctx context.Context) {
	r := d.store.Read(ctx)
	auto := d.limitsAuto(r)
	agents, err := r.ListAgents("")
	if err != nil {
		return
	}
	warmedOpenCode := false
	warmedUsage := map[string]bool{}
	for _, a := range agents {
		if a.State != v1.AgentState_AGENT_STATE_LIMITED || a.Role == v1.AgentRole_AGENT_ROLE_ROOT || a.PendingReopen != nil {
			continue
		}
		if a.SessionId == "" && !noConversation(a, d.now()) {
			continue // its id is likely still coming: moved in its conversation once it is known
		}
		if auto == "off" || a.SessionId == "" {
			// Nothing to move: only a pending member of a round can be settled, so no write for any other.
			if ask, _, err := collecting(r, a.Id, a.ParentId); err != nil || ask == nil {
				continue
			}
		}
		if a.Kind == opencode.Kind && !warmedOpenCode && auto != "off" {
			d.warmOpenCodeModels(ctx, opencode.Kind)
			warmedOpenCode = true
		}
		if (a.Kind == claude.Kind || a.Kind == agy.Kind) && !warmedUsage[a.Kind] {
			// A fresh reading lifts a hold the plan has since reset early, before the agent is settled by it.
			d.warmUsage(ctx, r, a.Kind)
			warmedUsage[a.Kind] = true
		}
		if err := d.settleLimit(ctx, a.Id, auto); err != nil && ctx.Err() == nil {
			d.log.Warn("limit pass", "agent", a.Name, "err", err)
		}
	}
}

// noSessionGrace is how long a LIMITED agent may be without a conversation id before it is taken to have none: a fresh
// OpenCode agent has no id until the poll reads its database (a loaded host takes seconds), and meshd moves it in
// the same conversation once it has one.
const noSessionGrace = time.Minute

// noConversation is whether a LIMITED agent really has no conversation to move: it has had no id for the grace after
// its limit (its last activity).
func noConversation(a *v1.Agent, now time.Time) bool {
	return a.SessionId == "" && a.LastActivity != nil && now.Sub(a.LastActivity.AsTime()) >= noSessionGrace
}

// meshdActor is who the daemon's own moves are made by.
var meshdActor = &v1.Actor{Id: "meshd", Name: "meshd"}

// settleLimit moves one LIMITED agent on, re-checking under its lock and inside the transaction that it is still
// at the limit with nothing pending.
func (d *Daemon) settleLimit(ctx context.Context, agentID, auto string) error {
	mu := d.agentLock(agentID)
	mu.Lock()
	defer mu.Unlock()
	moved := false
	var told, settled *v1.Message
	err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		a, err := tx.GetAgent(agentID)
		if err != nil {
			return err
		}
		if a.State != v1.AgentState_AGENT_STATE_LIMITED || a.PendingReopen != nil {
			return nil
		}
		now := tx.Now()
		held, allHeld, known, err := d.limitHolds(tx.Reader, a, now)
		if err != nil {
			return err
		}
		if a.SessionId == "" {
			if !noConversation(a, now) {
				return nil
			}
			// Opened at its limit, before its CLI had a conversation: there is nothing to reopen on another model. A
			// member of a round is settled at once, so the round replaces it (replaceStuckReviewers) and does not wait;
			// its parent was told by the alert, which says it is not moved.
			until := held
			if allHeld.After(until) {
				until = allHeld
			}
			settled, err = d.settleLimitedMember(tx, a, until, "it was at its usage limit from the start and has no conversation to move", true)
			return err
		}
		if auto == "off" {
			// Nothing is moved: a round member that is held past its round's deadline is still settled.
			until := held
			if allHeld.After(until) {
				until = allHeld
			}
			// Whatever the limit's end: with `off` nothing continues the agent at its reset.
			settled, err = d.settleLimitedMember(tx, a, until, "limits.auto is off, so nothing moves it or continues it", true)
			return err
		}
		if held.IsZero() && !known {
			// A limit with no recorded hold (e.g. a legacy DB before migration): hold it briefly, on the Go group for
			// a Go model: a Claude hold on the model would read as a canary failure and never stop the Go entry.
			kind, model := a.Kind, a.Model
			if goModel(a.Kind, a.Model) {
				kind = opencode.Kind
			}
			if err := tx.PutModelLimit(kind, model, now.Add(d.holdTime(tx.Reader))); err != nil {
				return err
			}
			held, allHeld, _, err = d.limitHolds(tx.Reader, a, now)
			if err != nil {
				return err
			}
		}
		model, effort, deny := target(a)
		var body, why string
		switch {
		case auto == "switch" && !held.IsZero() && allHeld.IsZero():
			// The limit is the model's own: the next model of the chain that has quota left.
			next, skipped, err := d.nextOnChain(tx.Reader, a, model, effort)
			if err != nil {
				return err
			}
			if next == "" { // no chain, or nothing free after it: wait for the reset
				reason := "no other model to move to"
				if len(skipped) > 0 {
					reason = "every other model is refused by `models.avoid`/`models.training`: " + strings.Join(skipped, "; ")
				}
				settled, err = d.settleLimitedMember(tx, a, held, reason, false)
				return err
			}
			why = "quota"
			body = fmt.Sprintf("Your previous model (%s) hit its usage limit; you are now on %s, in the same "+
				"conversation. Continue exactly where you stopped.", model, next)
			model = next
			effort = d.effortForModel(ctx, tx.Reader, a.Kind, next, a.Job, effort)
		case held.IsZero():
			// Back on the model it had: not when that is a free one and its repo has since been set against them
			// (freemodels.go). It stays at its limit, and its parent is told once why, and what to do.
			if kerr := d.checkKept(tx.Reader, a, model); kerr != nil {
				since := time.Time{}
				if a.LastActivity != nil {
					since = a.LastActivity.AsTime()
				}
				lift := "take its repo off `repos.no_free_models`"
				if ok, _ := d.pickAllowed(tx.Reader, a.Kind, model); !ok {
					lift = "take the rule off `models.avoid`/`models.training`"
				}
				text := fmt.Sprintf("%s's usage limit on %s is over, but it is not reopened (%s). Switch it to a paid model "+
					"(`mesh switch --agent %s --model <model>`), or %s.", a.Name, model, errMessage(kerr), a.Name, lift)
				if told, err = d.alertParentTx(tx, a, "kept", text, since); err != nil {
					return err
				}
				return nil
			}
			why = "limit reset"
			body = fmt.Sprintf("Your usage limit has reset; you are back on %s, in the same conversation. "+
				"Continue exactly where you stopped.", model)
		default: // the limit isn't over and no other model is free
			until := held
			if allHeld.After(until) {
				until = allHeld
			}
			reason := "no other model to move to"
			switch {
			case auto == "continue":
				reason = "limits.auto is continue, so it waits for the reset"
			case !allHeld.IsZero():
				reason = "the account or CLI is at its limit, on every model"
			}
			settled, err = d.settleLimitedMember(tx, a, until, reason, false)
			return err
		}
		if _, err := storeMessage(tx, a, v1.MessageType_MESSAGE_TYPE_INFO, body); err != nil {
			return err
		}
		if _, err := requestReopen(tx, a, model, effort, deny, why, "automatic: "+limitDetail(a)); err != nil {
			return err
		}
		// Its parent was told it stopped at the limit; now it is told what meshd did about it.
		note := fmt.Sprintf("%s's usage limit on %s was dealt with: it is reopened on %s (%s), in the same conversation, and carries on.",
			a.Name, a.Model, model, why)
		if told, err = d.noteParentTx(tx, a, "moved", note); err != nil {
			return err
		}
		moved = true
		return tx.PutAgent(a)
	})
	if err == nil && settled != nil && d.notify != nil {
		d.notify(settled.ToId)
	}
	if err != nil {
		return err
	}
	if told != nil && d.notify != nil {
		d.notify(told.ToId)
	}
	if !moved {
		return nil
	}
	d.deliverSoon(agentID)
	return nil
}

// settleLimitedMember settles an agent stopped at a usage limit that lasts until `until` and that it is not
// moved off (`reason` says why, in the member's line), when it is a pending member of its parent's collected
// ask and `until` is past the ask's deadline (or `always`, when nothing will bring it back): the round would wait out `ask.timeout` for a reviewer that cannot answer. The member's own work is untouched
// (a later report still reaches its parent as an ordinary one). It returns the message that rings the caller when
// this was the last member pending.
func (d *Daemon) settleLimitedMember(tx *store.Tx, a *v1.Agent, until time.Time, reason string, always bool) (*v1.Message, error) {
	ask, idx, err := collecting(tx.Reader, a.Id, a.ParentId)
	if err != nil || ask == nil || !always && (ask.Deadline == nil || !until.After(ask.Deadline.AsTime())) {
		return nil, err
	}
	line := "at its usage limit"
	if !until.IsZero() {
		line += " until " + until.UTC().Format(time.RFC3339)
	}
	line += ", and " + reason
	if (ask.Kind == v1.AskKind_ASK_KIND_REVIEW || ask.Kind == v1.AskKind_ASK_KIND_PEERS && len(ask.PeerRequest) > 0) && ask.Collected && !ask.Starting && replacedIn(ask) < stuckReplacements {
		// Another CLI takes the place of a limited reviewer: marked here, done by replaceStuckReviewers (which settles it
		// as limited when none can).
		ask.Members[idx].Type, ask.Members[idx].Line = "limited", line
		return nil, tx.PutAsk(ask)
	}
	return d.settleMember(tx, ask, idx, v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED, "limited", line, "")
}

func limitDetail(a *v1.Agent) string {
	if s := strings.TrimSpace(a.StateDetail); s != "" {
		return s
	}
	return "usage limit"
}

// nextOnChain is the model after the agent's own on its phase tier's chain that has quota left, "" when there is
// none, and an error only for a store failure; an agent on a named model has no chain. The models the acceptance
// rules refused come back too when they emptied the chain (not when kept models were merely held), so a
// chain they emptied settles with the reason, not a generic line.
func (d *Daemon) nextOnChain(r store.Reader, a *v1.Agent, model, effort string) (string, []string, error) {
	tier := phaseRoute(a)
	if tier == "" {
		// A role-path asker or researcher (no tier: `roles.asker.*`, `roles.understand.*` or `roles.researcher.*`)
		// walks its role's chain, so a free model that is spent falls to the next of the same CLI (the cheap paid
		// Go model), then agy, then Claude on a fresh ask. A reviewer and a worker always have a tier; a named-model
		// asker has no chain.
		if a.Role != v1.AgentRole_AGENT_ROLE_ASKER && a.Role != v1.AgentRole_AGENT_ROLE_RESEARCHER {
			return "", nil, nil
		}
		role := a.AskerRole
		if role == "" {
			role = "asker"
			if a.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER {
				role = "researcher"
			}
		}
		chain, serr := d.settingStrings(r, "roles."+role+"."+a.Kind+".model")
		if serr != nil || len(chain) == 0 {
			return "", nil, nil
		}
		chain = d.expandChain(a.Kind, chain)
		chain, skipped := d.filterChain(r, a.Kind, chain)
		var refused []string
		if len(chain) == 0 {
			refused = skipped // the rules emptied this chain: the reasons are the settle text, whoever else held
		}
		if off := d.freeOffAgent(r, a); off != "" {
			kept, derr := d.dropFree(a.Repo, off, chain)
			if derr != nil {
				return "", nil, nil
			}
			chain = kept
		}
		if len(chain) == 0 {
			return "", refused, nil
		}
		if effort == "" {
			effort, _ = d.settingString(r, "roles."+role+"."+a.Kind+".effort")
		}
		i := index(chain, model)
		if i < 0 {
			// The agent was named a model outside its role's chain (`--kind claude --model opus`): it has no
			// place on that chain, so it must not be moved to its first entry (`sonnet`, `hydrogen`, a free one).
			return "", nil, nil
		}
		return d.nextFreeJob(r, a.Kind, effort, chain, i, false, a.Job), nil, nil
	}
	chain, tierEffort, err := d.tierChain(r, a.Kind, tier)
	if err != nil {
		return "", nil, nil // a tier the settings no longer have: nothing to walk
	}
	chain = d.expandChain(a.Kind, chain)
	if isReviewer(a) && a.Kind == opencode.Kind {
		chain = d.reviewChain(a.Kind, chain) // a reviewer may move on to a free model, but not a strong-tier one
		if tier == "strong" {
			chain = d.dropFreeKeepPaid(chain, nil)
		}
	}
	// After every expansion (reviewChain adds free models), as in pickChain.
	chain, skipped := d.filterChain(r, a.Kind, chain)
	var refused []string
	if len(chain) == 0 {
		refused = skipped // the rules emptied this chain: kept-but-held models must not borrow this wording
	}
	// A repo set against free models (freemodels.go) never moves on to one: the next paid model, or none.
	if off := d.freeOffAgent(r, a); off != "" {
		kept, err := d.dropFree(a.Repo, off, chain)
		if err != nil {
			return "", nil, nil
		}
		chain = kept
	}
	if len(chain) == 0 {
		return "", refused, nil
	}
	if effort == "" {
		effort = tierEffort
	}
	i := index(chain, model)
	if i < 0 {
		if a.Kind == opencode.Kind && len(chain) > 0 {
			return d.nextFreeJob(r, a.Kind, effort, chain, -1, isReviewer(a), a.Job), nil, nil
		}
		return "", nil, nil
	}
	return d.nextFreeJob(r, a.Kind, effort, chain, i, isReviewer(a), a.Job), nil, nil
}

// isReviewer reports whether an agent is a PR reviewer: the one sort of work a model at its reviews-only line
// (`quota_reviews_only.<kind>`) still starts.
func isReviewer(a *v1.Agent) bool { return a != nil && a.Role == v1.AgentRole_AGENT_ROLE_REVIEWER }

// reviewWork reports whether a task with this body, sent to this agent, is still review work once it has arrived:
// the agent is a reviewer and the task does not make it a worker (a change task does, `takeChange`), so a change
// task to an idle reviewer is held to the reviews-only line as the task it is.
func (d *Daemon) reviewWork(r store.Reader, a *v1.Agent, body string) bool {
	return isReviewer(a) && !d.becomesWorker(r, a, body)
}
