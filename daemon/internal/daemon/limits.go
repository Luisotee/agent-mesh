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
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// holdAll is the model key of a hold on every model of a kind: an account-wide limit.
const holdAll = "*"

// holdDenied is the model key of a hold on an added account its provider refuses (opencode.AccountDenied). Unlike
// holdAll it stops the models free on their plan too: the login is refused, not an allowance spent.
const holdDenied = "denied"

// holdFreeAll is the model key of a hold on every free OpenCode model of an account: the free tier is spent for the
// whole workspace, not just one model.
const holdFreeAll = "free"

// holdGroup is the provider group a model belongs to ("opencode-go/*"): a hold on the group holds every model of that
// provider (its allowance is shared). "" when the model names no provider.
func holdGroup(model string) string {
	if i := strings.IndexByte(model, '/'); i > 0 {
		return model[:i] + "/*"
	}
	return ""
}

// goHoldAccount is the account of the OpenCode login a Go model draws on: the agent's own account when the agent is an
// OpenCode one (each added OpenCode login has its own Go subscription), else the default OpenCode login, whose key the
// daemon injects for a Claude worker's Go entry (that worker's own account names a Claude login).
func goHoldAccount(kind, account string) string {
	if kind == opencode.Kind {
		return account
	}
	return ""
}

// modelHoldFor is a model's active hold as that model sees it on one account: a model free on its plan (planFree)
// is outside its plan's shared allowance, so only a hold on the model itself stops it, never the kind-wide "*" or
// its provider group; any other model also sees those. Every model sees the account's holdDenied. A workspace-wide
// free-tier cap holds every free OpenCode model of the account (holdFreeAll).
func (d *Daemon) modelHoldFor(r store.Reader, kind, account, model string, now time.Time) (time.Time, bool, error) {
	hold := r.ModelHold
	if d.planFree(kind, model) {
		hold = r.ModelHoldExact
	}
	until, known, err := hold(kind, account, model, now)
	if err != nil {
		return time.Time{}, false, err
	}
	denied, deniedKnown, err := r.ModelHoldExact(kind, account, holdDenied, now)
	if err != nil {
		return time.Time{}, false, err
	}
	if denied.After(until) {
		until = denied
	}
	known = known || deniedKnown
	if kind == opencode.Kind && d.planFree(kind, model) && !goModel(kind, model) && !d.isLocal(kind, model) && strings.HasPrefix(model, "opencode/") {
		freeAll, freeAllKnown, err := r.ModelHoldExact(kind, account, holdFreeAll, now)
		if err != nil {
			return time.Time{}, false, err
		}
		if freeAll.After(until) {
			until = freeAll
		}
		known = known || freeAllKnown
	}
	return until, known, nil
}

// modelHoldLine is the line `mesh usage` shows for an active hold.
func modelHoldLine(l store.ModelLimit) string {
	line := modelHoldText(l)
	if l.Account != "" {
		return fmt.Sprintf("%s (account %s)", line, l.Account)
	}
	return line
}

func modelHoldText(l store.ModelLimit) string {
	until := l.Until.UTC().Format(time.RFC3339)
	switch {
	case l.Kind == opencode.Kind && l.Model == goGroup:
		return fmt.Sprintf("every OpenCode Go model until %s", until)
	case l.Kind == opencode.Kind && l.Model == holdFreeAll:
		return fmt.Sprintf("every free OpenCode model until %s", until)
	case l.Kind == claude.Kind && strings.HasPrefix(l.Model, opencodeGoPrefix):
		return fmt.Sprintf("Claude Code on %s failed the canary until %s", bareGoModel(l.Model), until)
	case l.Model == holdDenied:
		return fmt.Sprintf("%s refused (access denied) until %s", l.Kind, until)
	case l.Kind == cursor.Kind && l.Model == holdAll:
		return fmt.Sprintf("Grok Build every model until %s", until)
	case l.Kind == cursor.Kind:
		return fmt.Sprintf("Grok Build %s until %s", l.Model, until)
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
			out = append(out, &v1.ModelHold{Kind: l.Kind, Account: l.Account, Model: l.Model,
				Until: timestamppb.New(l.Until), About: modelHoldLine(l)})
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

// freePoolWindow is the window before a free-pool block whose spend an event counts, and over which patient pace
// measures the pool's spend against the share: the pool's observed window is about an hour.
const freePoolWindow = time.Hour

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

// limitBackoffGrace is how long after an assumed hold ends a repeat of the limit still counts as the assumed reset
// being wrong; limitBackoffCap bounds the lengthened hold (30m, 1h, 2h, 4h, 8h, then 8h).
const (
	limitBackoffGrace = 15 * time.Minute
	limitBackoffCap   = 8 * time.Hour
)

// limitNamedReset reports whether a limit named a reset that limitUntil uses at `at`: an absolute reset still ahead,
// or a relative one that parses positive. An assumed default (the OpenCode hold a usage limit gets when it names none)
// is not named, so it is lengthened like the plain hold. Mirrors limitUntil: a past or unparsable reset is no reset.
func limitNamedReset(rl *adapterv1.RateLimited, at time.Time) bool {
	if rl.ResetAt != nil && rl.ResetAt.AsTime().After(at) {
		return true
	}
	if rl.ResetIn == "" {
		return false
	}
	if rl.ResetIn == opencode.DefaultRateHold.String() || rl.ResetIn == opencode.DefaultLimitHold.String() {
		_, named := opencode.NamedReset(rl.Message)
		return named
	}
	d, err := time.ParseDuration(rl.ResetIn)
	return err == nil && d > 0
}

// backoffHoldUntil lengthens an assumed hold that ended too early: an unnamed limit that recurs within the grace after
// its model's assumed hold ran out means the assumed reset was wrong (grok-4.7, 2026-12-20: held 30 m, hit again 12 s
// after the reopen). The new hold is twice the stored assumed length, floored at the assumed hold and capped at
// limitBackoffCap, so each repeat doubles it. A named hold stores no assumed length, so it never doubles.
func (d *Daemon) backoffHoldUntil(tx *store.Tx, kind, account, model string, rl *adapterv1.RateLimited, at, until time.Time) (time.Time, error) {
	if limitNamedReset(rl, at) {
		return until, nil
	}
	prev, known, err := tx.Reader.ModelHoldRow(kind, account, model)
	if err != nil || !known || prev.Assumed <= 0 {
		return until, err
	}
	if prev.Until.After(at) || at.After(prev.Until.Add(limitBackoffGrace)) {
		return until, nil
	}
	base := until.Sub(at)
	next := 2 * prev.Assumed
	if next > limitBackoffCap {
		next = limitBackoffCap
	}
	if next < base {
		next = base
	}
	if t := at.Add(next); t.After(until) {
		return t, nil
	}
	return until, nil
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
	// A model free on its plan is capped by its pool's window, not by a short rate window: a plain rate limit that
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
	// A refused workspace refuses every model, so an added account is held whole. The user's own login is held for
	// this model only, below: one error never takes it away.
	if a.Kind == opencode.Kind && a.Account != "" && opencode.AccountDenied(rl.Message) {
		return tx.PutModelLimit(a.Kind, a.Account, holdDenied, until)
	}
	if goModel(a.Kind, a.Model) {
		return d.noteGoLimit(tx, a, rl, until)
	}
	model := a.Model
	if (rl.AllModels || model == "") && !d.planFree(a.Kind, a.Model) {
		model = holdAll
	}
	if a.Kind == opencode.Kind && d.planFree(a.Kind, a.Model) && !goModel(a.Kind, a.Model) && !d.isLocal(a.Kind, a.Model) && strings.HasPrefix(a.Model, "opencode/") && opencode.FreeTierSpent(rl.Message) {
		model = holdFreeAll
	}
	backedOff, err := d.backoffHoldUntil(tx, a.Kind, a.Account, model, rl, at, until)
	if err != nil {
		return err
	}
	until = backedOff
	pool := model == holdFreeAll
	poolActive := false
	if pool {
		// Read the account's pool hold before PutModelLimit: a burst of failed replies on the whole pool is one event,
		// already recorded while the hold is active at `at`.
		if until0, _, err := tx.Reader.ModelHoldExact(opencode.Kind, a.Account, holdFreeAll, at); err == nil && until0.After(at) {
			poolActive = true
		}
	}
	// An unnamed limit's hold is assumed: its length is stored so a repeat right after it ends can lengthen it.
	var assumed time.Duration
	if !limitNamedReset(rl, at) {
		assumed = until.Sub(at)
	}
	if err := tx.PutAssumedModelLimit(a.Kind, a.Account, model, until, assumed); err != nil {
		return err
	}
	// Grok Build's limit names no reset: when its pool reads spent, the hold runs to the pool's reset. A fresh
	// reading is taken once the write has committed (a subprocess, never under the writer lock).
	if a.Kind == cursor.Kind && rl.ResetAt == nil && rl.ResetIn == "" {
		account := a.Account
		tx.AfterCommit(func() { d.holdGrokToPoolReset(account, model) })
	}
	// agy's quota is a pool's (agypool.go): a limit that names its reset spends every model of the pool on this account,
	// so each is held with it. A bare 429 (a rate or capacity error, no reset named) holds the model alone.
	if a.Kind == agy.Kind && model == a.Model && rl.ResetIn != "" && !d.planFree(a.Kind, a.Model) {
		for _, m := range d.agyPoolFamilies(a.Account, a.Model)[1:] {
			if err := tx.PutModelLimit(a.Kind, a.Account, m, until); err != nil {
				return err
			}
		}
	}
	// An OpenCode free model's pool window is worth showing: record the event once (one row for the whole pool on a
	// free-tier-spent report, its own row for a per-model hit, skipped when it repeats a limit still held), and count
	// the tokens spent toward it once the write has committed (a scan of OpenCode's database, never on the write
	// path).
	if a.Kind == opencode.Kind && a.Model != "" && !goModel(a.Kind, a.Model) && !opencode.AccountDenied(rl.Message) {
		if costs, ok := d.openCodeCosts(); ok && costs[a.Model] == opencode.CostZero {
			switch {
			case pool:
				if poolActive {
					break
				}
				if err := tx.AddModelLimitHit(a.Kind, a.Account, holdFreeAll, at, until, 0); err != nil {
					return err
				}
				tx.AfterCommit(func() { d.countLimitHitTokens(a.Account, holdFreeAll, at, at.Add(-freePoolWindow)) })
			default:
				since, counts := d.limitWindowStartForAccount(tx.Reader, a.Account, a.Model, at)
				if !counts {
					break
				}
				if err := tx.AddModelLimitHit(a.Kind, a.Account, a.Model, at, until, 0); err != nil {
					return err
				}
				tx.AfterCommit(func() { d.countLimitHitTokens(a.Account, a.Model, at, since) })
			}
			if err := tx.PruneModelLimitHits(at.Add(-8 * 24 * time.Hour)); err != nil {
				return err
			}
		}
	}
	return nil
}

// limitWindowStartForAccount is when the tokens that a free model's hit at `at` counts began on one account's
// per-model hits: the reset of its last hit, else a day before (its cap is daily). A hit while the last one still
// holds the model on that account (the reset is after `at`) is a repeat of that limit, not a new window: counts is
// false for it; another account's hold on the same model at `at` is not a repeat of this one.
func (d *Daemon) limitWindowStartForAccount(r store.Reader, account, model string, at time.Time) (since time.Time, counts bool) {
	return d.limitWindowStartOn(r, account, model, at, false)
}

func (d *Daemon) limitWindowStartOn(r store.Reader, account, model string, at time.Time, anyAccount bool) (since time.Time, counts bool) {
	since = at.Add(-24 * time.Hour)
	hits, err := r.ModelLimitHits(opencode.Kind, at.Add(-8*24*time.Hour))
	if err != nil {
		return since, true
	}
	for _, h := range hits {
		if h.Model != model || (!anyAccount && h.Account != account) || !h.HitAt.Before(at) {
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

// countLimitHitTokens counts what a model (or, for the pool, every free model of the account's provider) spent
// since `since` in OpenCode's databases and writes it onto the hit recorded at `hitAt`, in the background (the
// daemon's quota estimate and patient pace read it back: `mesh usage`).
func (d *Daemon) countLimitHitTokens(account, model string, hitAt, since time.Time) {
	dbPaths := d.opencodeDBPathsForCost()
	if len(dbPaths) == 0 {
		return
	}
	pool := model == holdFreeAll
	provider := ""
	var models []string
	if pool {
		provider = openCodePoolProvider(account)
		models = d.openCodeFreePoolModels()
		if len(models) == 0 {
			return
		}
	}
	d.goBG(func() {
		var n int64
		for _, dbPath := range dbPaths {
			if pool {
				n += opencode.FreeTokensSince(dbPath, provider, models, since)
			} else {
				n += opencode.ModelTokensSince(dbPath, model, since)
			}
		}
		if n <= 0 {
			return
		}
		ctx, cancel := d.stopCtx()
		defer cancel()
		if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
			return tx.SetModelLimitHitTokens(opencode.Kind, account, model, hitAt, n)
		}); err != nil && ctx.Err() == nil {
			d.log.Warn("counting a free model's tokens at its limit", "account", account, "model", model, "err", err)
		}
	})
}

// openCodePoolProvider is the provider ref a launch of OpenCode's free models records on `account`: `opencode` for
// the default login, the added account's Zen alias otherwise.
func openCodePoolProvider(account string) string {
	if account != "" {
		return opencode.ZenAccountProviderAlias
	}
	return "opencode"
}

// openCodeFreePoolModels are the canonical refs of OpenCode's zero-cost free pool models (`opencode/*`), the models
// one workspace's free pool holds.
func (d *Daemon) openCodeFreePoolModels() []string {
	costs, _ := d.openCodeCosts()
	seen := map[string]bool{}
	var out []string
	add := func(m string) {
		if m == "" || seen[m] || !strings.HasPrefix(m, "opencode/") {
			return
		}
		seen[m] = true
		out = append(out, m)
	}
	for m, class := range costs {
		if class == opencode.CostZero {
			add(m)
		}
	}
	d.rt.openCode.mu.Lock()
	free := append([]string(nil), d.rt.openCode.freeModels...)
	d.rt.openCode.mu.Unlock()
	for _, m := range free {
		add(m)
	}
	return out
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
	if err := tx.PutModelLimit(opencode.Kind, goHoldAccount(a.Kind, a.Account), model, until); err != nil {
		return err
	}
	if group {
		d.goBG(func() { d.goUsage(context.Background(), goHoldAccount(a.Kind, a.Account), true, true) })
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
	hold, known, err := tx.ModelHoldRow(a.Kind, a.Account, a.Model)
	if err != nil {
		return err
	}
	if known {
		clear := true
		if len(served) > 0 {
			if served[0].model != "" && served[0].model != a.Model {
				clear = false
			}
			if served[0].completed.IsZero() || !served[0].completed.After(hold.UpdatedAt) {
				clear = false
			}
		}
		if clear {
			if err := tx.DeleteModelLimit(a.Kind, a.Account, a.Model); err != nil {
				return err
			}
			// The cap is over for `mesh usage` too: a hit that still says it resets later would show that reset and make
			// the next cap inside it count as a repeat (no tokens counted).
			if err := tx.CloseModelLimitHit(a.Kind, a.Account, a.Model, d.now()); err != nil {
				return err
			}
		}
	}
	// A workspace-wide free-tier hold: a free turn served after it was set means the tier is back.
	if len(served) > 0 && !goModel(a.Kind, a.Model) && !d.isLocal(a.Kind, a.Model) && strings.HasPrefix(a.Model, "opencode/") {
		all, allKnown, err := tx.ModelHoldRow(a.Kind, a.Account, holdFreeAll)
		if err != nil {
			return err
		}
		if allKnown {
			clear := true
			if served[0].model != "" && served[0].model != a.Model {
				clear = false
			}
			if served[0].completed.IsZero() || !served[0].completed.After(all.UpdatedAt) {
				clear = false
			}
			if clear {
				if err := tx.DeleteModelLimit(a.Kind, a.Account, holdFreeAll); err != nil {
					return err
				}
				if err := tx.CloseModelLimitHit(a.Kind, a.Account, holdFreeAll, d.now()); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// ClearModelHold lifts a usage-limit hold now instead of at its reset, for a limit that turned out not to be one: the
// named model and its provider group, or every hold of the kind when the model is empty. A device's call: an agent
// must not lift its own limit.
func (d *Daemon) ClearModelHold(ctx context.Context, req *connect.Request[v1.ClearModelHoldRequest]) (*connect.Response[v1.ClearModelHoldResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	m := req.Msg
	kind := settings.CanonicalKind(m.Kind)
	if kind == "" {
		return nil, invalid("kind is required")
	}
	model := strings.TrimSpace(m.Model)
	account := strings.TrimSpace(m.Account)
	// "" on the wire means every account, so `default` names the implicit default account (id ""): the two meanings of
	// "" would otherwise collide, and `--account default` would lift the hold everywhere.
	onlyAccount := account != ""
	if account == accountDefaultName {
		account = ""
	}
	out := &v1.ClearModelHoldResponse{}
	_, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceClearModelHoldProcedure, out, func(tx *store.Tx) error {
		now := d.nowTime()
		out.Released, out.Holds = nil, nil
		limits, err := tx.ModelLimits(kind)
		if err != nil {
			return err
		}
		targets := map[string]bool{}
		group := holdGroup(model)
		for _, l := range limits {
			if onlyAccount && l.Account != account {
				continue
			}
			if model != "" && l.Model != model && (group == "" || l.Model != group) {
				continue
			}
			targets[l.Account+"\x00"+l.Model] = true
		}
		for _, l := range limits {
			if !targets[l.Account+"\x00"+l.Model] {
				continue
			}
			if err := tx.DeleteModelLimit(l.Kind, l.Account, l.Model); err != nil {
				return err
			}
			if l.Until.After(now) {
				out.Released = append(out.Released, &v1.ModelHold{Kind: l.Kind, Account: l.Account, Model: l.Model,
					Until: timestamppb.New(l.Until), About: modelHoldLine(l)})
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

// pickOn is a model and the account it runs on ("" is the CLI's implicit default account, the user's own login).
type pickOn struct{ Model, Account string }

// accountIDs is the order a CLI's accounts are tried: the user's own login (the default account, "") first, then
// the added accounts in their position order. A pinned account is the only one tried; accountDefaultName is
// stayPin's sentinel for the default account (accountIDs cannot hold that id).
func (d *Daemon) accountIDs(r store.Reader, kind, pin string) []string {
	if pin != "" {
		if pin == accountDefaultName {
			return []string{""}
		}
		return []string{pin}
	}
	ids := []string{""}
	accounts, err := r.ListAccounts(kind)
	if err != nil {
		return ids
	}
	for _, a := range accounts {
		ids = append(ids, a.ID)
	}
	return ids
}

// accountsAfter is the accounts tried after `account` in the pick order, ending with all of them when the account
// is not in it (an account removed meanwhile): the full order.
func (d *Daemon) accountsAfter(r store.Reader, kind, account string) []string {
	all := d.accountIDs(r, kind, "")
	for i, id := range all {
		if id == account {
			return all[i+1:]
		}
	}
	return all
}

// settingOn reads a boolean setting, falling back to `def` when it is missing or holds another type.
func (d *Daemon) settingOn(r store.Reader, key string, def bool) bool {
	v, err := d.Setting(r, key)
	if err != nil {
		return def
	}
	b, ok := v.(bool)
	if !ok {
		return def
	}
	return b
}

// accountName is an account's name for the user, its id when it has none, "" for the default account.
func accountName(r store.Reader, kind, id string) string {
	if id == "" {
		return ""
	}
	a, err := r.GetAccount(kind, id)
	if err != nil || a.Name == "" {
		return id
	}
	return a.Name
}

// accountLabel is accountName for a sentence: the default account is `default` (its id, "", has no name to print).
func accountLabel(r store.Reader, kind, id string) string {
	if id == "" {
		return accountDefaultName
	}
	return accountName(r, kind, id)
}

// accountRotates reports whether a model may be moved *to* this account (it is not the agent's own, or the first of
// a new pick) with `accounts.rotate_free` off (the default): a free account, or a model free on its plan, is never
// one of those, because opening extra free accounts to get around a free tier's cap can break a provider's terms. A
// paid account for a paid model always may.
func (d *Daemon) accountRotates(r store.Reader, kind, id, model string) bool {
	if id == "" {
		return true
	}
	if d.settingOn(r, "accounts.rotate_free", false) {
		return true
	}
	if d.planFree(kind, model) {
		return false
	}
	accounts, err := r.ListAccounts(kind)
	if err != nil {
		return false
	}
	for _, a := range accounts {
		if a.ID == id {
			return a.Paid
		}
	}
	return false
}

// accountStays reports whether a moving agent of this CLI keeps its own account: `accounts.switch` off stops every
// account move, and `accounts.stay` names the CLIs whose agents stay on their account while the others may rotate
// (agy by default, because switching a Google account by itself can get it suspended). A new agent may still start
// on any account.
func (d *Daemon) accountStays(r store.Reader, kind string) bool {
	if !d.settingOn(r, "accounts.switch", true) {
		return true
	}
	kinds, err := d.settingStrings(r, "accounts.stay")
	if err != nil {
		return true // a read error never moves an agent to another account
	}
	return slices.Contains(kinds, kind)
}

// stayPin is the pin a pick that moves an existing agent passes to firstFreeJob (or pickForJobOn) so it keeps its
// own account when its CLI stays: the agent's own account when it runs `kind`, is unpinned and accountStays; else
// "". The default account ("") is returned as accountDefaultName, the reserved name accountIDs maps back to [""],
// because "" as a pin means no pin.
func (d *Daemon) stayPin(r store.Reader, a *v1.Agent, kind string) string {
	if a == nil || a.Kind != kind || a.AccountPinned || !d.accountStays(r, kind) {
		return ""
	}
	if a.Account == "" {
		return accountDefaultName
	}
	return a.Account
}

// accountSignedOut reports whether an added account has no session its CLI knows: the pick skips it rather than start
// an agent at its login screen. The user's own login (the default account) is never read here, so a host with one
// account picks exactly as before.
func (d *Daemon) accountSignedOut(r store.Reader, kind, id string) bool {
	if id == "" {
		return false
	}
	a, err := r.GetAccount(kind, id)
	if err != nil {
		return true // a row the pick can't read is one it can't use
	}
	return d.accountAuth(kind, a) == v1.AccountAuth_ACCOUNT_AUTH_OUT
}

// accountTryOrder is the accounts a model is tried on when it is picked anew: every account in order, minus the ones
// the rotation gates keep out after the first and the added ones that are signed out.
func (d *Daemon) accountTryOrder(r store.Reader, kind, model, pin string) []string {
	ids := d.accountIDs(r, kind, pin)
	out := ids[:0:0]
	for i, id := range ids {
		if i > 0 && (!d.accountRotates(r, kind, id, model) || d.accountSignedOut(r, kind, id)) {
			continue
		}
		out = append(out, id)
	}
	return out
}

// firstFreeJob is the first (model, account) of a chain with quota left (not held in SQLite on that account and not
// under agy's reserve); with every pair held or spent, the one freed first (or with the most quota left). Each chain
// entry tries that CLI's accounts in their order (fill-first), and only then moves down the chain. Returns an empty
// model when no launchable model is in `chain` (never the literal unexpanded `free` family). For a `models.efforts`
// job, a model whose entry is `skip` is passed over when another model of the chain is not (never locking anyone
// out: a chain of only skipped models still walks), and agy's reserve is checked at the effort the model would run
// at for this job. A non-empty `pin` stays on that account. A model in its peak window is walked last.
func (d *Daemon) firstFreeJob(r store.Reader, kind, effort string, chain []string, reviewer bool, job, pin string) pickOn {
	return d.firstFreeJobAs(false, r, kind, effort, chain, reviewer, job, pin)
}

// firstFreeJobAs is firstFreeJob for a pick of a patient run when patient is set: an idle agent of another pace does
// not hold a local slot against it (localBusyAs).
func (d *Daemon) firstFreeJobAs(patient bool, r store.Reader, kind, effort string, chain []string, reviewer bool, job, pin string) pickOn {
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
	chain = offPeakFirst(d, r, chain, func(m string) (string, string) { return kind, m })
	now := d.nowTime()
	var best pickOn
	var bestAt time.Time
	var agySpent *struct {
		left int
		p    pickOn
	}
	lim := d.reserveLimits(r, kind)
	for _, m := range chain {
		if m == "" || (kind == opencode.Kind && m == opencode.FreeFamily) {
			continue
		}
		if d.isLocal(kind, m) {
			// No account and no plan: its server answering, with a slot free, is all it needs (localengines.go).
			if d.localUnavailableAs(r, m, "", patient) == "" {
				return pickOn{m, ""}
			}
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
			for _, account := range d.accountTryOrder(r, kind, m, pin) {
				until, _, err := d.goEntryHold(r, kind, account, m, now)
				if err != nil {
					continue
				}
				if until.IsZero() {
					if !glim.off() && d.goModelAtReserveCached(goHoldAccount(kind, account), m, glim, reviewer) != nil {
						continue // at its plan's reserve: fall to the next model (a free one, or another CLI)
					}
					return pickOn{m, account}
				}
				if best.Model == "" || until.Before(bestAt) {
					best, bestAt = pickOn{m, account}, until
				}
			}
			continue
		}
		// agy: the effort the model runs at for this job (it does not depend on the account).
		eff := effort
		if kind == "agy" && job != "" {
			eff = d.effortForModel(context.Background(), r, kind, m, job, effort)
		}
		for _, account := range d.accountTryOrder(r, kind, m, pin) {
			// agy: an account whose own listing does not offer the model at this job's effort is passed over, so the
			// walk moves on instead of the launch failing with `no agy model matches`.
			if !d.loginOffers(kind, account, m, orDefault(eff, namedEffort)) {
				continue
			}
			until, _, err := d.modelHoldFor(r, kind, account, m, now)
			if err != nil {
				continue
			}
			if until.IsZero() {
				if kind == "agy" && !lim.off() {
					if hit := d.agyModelAtReserveCached(account, m, eff, lim, reviewer); hit != nil {
						if agySpent == nil || hit.left > agySpent.left {
							agySpent = &struct {
								left int
								p    pickOn
							}{hit.left, pickOn{m, account}}
						}
						continue
					}
				}
				return pickOn{m, account}
			}
			if best.Model == "" || until.Before(bestAt) {
				best, bestAt = pickOn{m, account}, until
			}
		}
	}
	if agySpent != nil {
		return agySpent.p
	}
	return best
}

// goEntryHold is the end of the latest hold that stops a Go chain entry on one account: the Go group lockout of the
// login the entry draws on, a plain 429's hold on the model itself, and, for a Claude worker, a canary hold on
// (claude, <model>). An OpenCode agent draws its own account's Go subscription, so its lockout and model holds are on
// that account; any other kind draws the default OpenCode login's key, whose group lockout and model holds are on "".
// A hold on the Claude plan does not stop a Go entry.
func (d *Daemon) goEntryHold(r store.Reader, kind, account, model string, now time.Time) (time.Time, bool, error) {
	var until time.Time
	known := false
	if kind != claude.Kind {
		// An OpenCode agent sees its own account's model and group holds (modelHoldFor includes the group).
		var err error
		if until, known, err = d.modelHoldFor(r, kind, account, model, now); err != nil {
			return time.Time{}, false, err
		}
	}
	// A Go model free on its plan is outside Go's shared allowance, so the group lockout does not stop it.
	if kind == claude.Kind && !d.planFree(kind, model) {
		u, k, err := r.ModelHoldExact(opencode.Kind, "", goGroup, now)
		if err != nil {
			return time.Time{}, false, err
		}
		known = known || k
		if u.After(until) {
			until = u
		}
	}
	keys := [][2]string{{opencode.Kind, goHoldAccount(kind, account)}}
	if kind == claude.Kind {
		// A Claude worker's Go entry can also carry the daemon's canary hold, on the default account.
		keys = append(keys, [2]string{claude.Kind, ""})
	}
	for _, key := range keys {
		u, k, err := r.ModelHoldExact(key[0], key[1], model, now)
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

// limitHolds is the active hold that decides what a limited agent does next, and the account-wide hold of its
// account: a Go model is stopped by the Go lockout, its own 429 and a canary hold, never by a Claude hold, and has
// no separate account-wide entry because the group covers every Go model.
func (d *Daemon) limitHolds(r store.Reader, a *v1.Agent, now time.Time) (held, allHeld time.Time, known bool, err error) {
	if goModel(a.Kind, a.Model) {
		held, known, err = d.goEntryHold(r, a.Kind, a.Account, a.Model, now)
		return
	}
	// A model free on its plan is outside the plan's shared allowance: there is no account-wide hold for it.
	if held, known, err = d.modelHoldFor(r, a.Kind, a.Account, a.Model, now); err != nil || d.planFree(a.Kind, a.Model) {
		return
	}
	allHeld, _, err = r.ModelHold(a.Kind, a.Account, holdAll, now)
	return
}

// anyAccountFree is whether one account the pick would use has this model (or holdAll) free now: the "can this CLI run
// this model" checks use it, because a hold on one account never stops the model on another. It returns the earliest
// time the model would be free on any such account (zero when one has it free now).
func (d *Daemon) anyAccountFree(r store.Reader, kind, model string, now time.Time) (time.Time, error) {
	var soonest time.Time
	for _, account := range d.accountTryOrder(r, kind, model, "") {
		until, _, err := d.modelHoldFor(r, kind, account, model, now)
		if err != nil {
			return soonest, err
		}
		if until.IsZero() {
			return time.Time{}, nil
		}
		if soonest.IsZero() || until.Before(soonest) {
			soonest = until
		}
	}
	return soonest, nil
}

// usableAccount is the account a model can start on now: the first of the CLI's accounts in try order (`pin` keeps
// one) where the model is not held, the account's agy listing offers it at `effort` (at any effort when that is ""), and the account is not at the
// reserve of its window (the readings already taken: no meter is read here; a run on `mesh reserve off`, `run`, has none). why says what stopped every account when
// none can, "" when one can. It is the one test a pick and the launch share, so a pick never names a model the launch
// would put on a held or spent account; a work pick (firstFreeJobAs) may still settle for the pair freed first, a
// review has other entries to fall to and never does.
func (d *Daemon) usableAccount(r store.Reader, run, kind, model, effort string, reviewer bool, pin string) (account, why string) {
	now := d.now()
	accounts := d.accountTryOrder(r, kind, model, pin)
	var reasons []string
	for _, acct := range accounts {
		on := ""
		if len(accounts) > 1 {
			on = " on account " + accountLabel(r, kind, acct)
		}
		var until time.Time
		var err error
		if goModel(kind, model) {
			until, _, err = d.goEntryHold(r, kind, acct, model, now)
		} else {
			until, _, err = d.modelHoldFor(r, kind, acct, model, now)
		}
		switch {
		case err != nil:
			continue
		case !until.IsZero():
			reasons = append(reasons, fmt.Sprintf("%s is held until %s%s", model, holdWhen(until, now), on))
			continue
		case !d.loginOffers(kind, acct, model, effort):
			// With no effort yet (a named slot entry) the account must list the model at some effort.
			at := ""
			if kind == agy.Kind && effort != "" {
				at = " at " + effort
			}
			reasons = append(reasons, fmt.Sprintf("%s does not offer %s%s%s", kind, model, at, on))
			continue
		}
		if err := d.reserveCheck(r, run, kind, acct, model, effort, "a reviewer", reviewer); err != nil {
			reasons = append(reasons, lineOf(err.Error())+on)
			continue
		}
		return acct, ""
	}
	if len(reasons) == 0 {
		reasons = []string{model + " has no account to start on"}
	}
	return "", strings.Join(reasons, "; ")
}

// soonestHold returns the earliest active hold expiry among models in `chain` on any of the CLI's accounts (or only
// `pin`'s), or zero if none are held.
func (d *Daemon) soonestHold(r store.Reader, kind string, chain []string, pin string) time.Time {
	now := d.now()
	var soonest time.Time
	for _, account := range d.accountIDs(r, kind, pin) {
		for _, m := range chain {
			until, _, err := d.modelHoldFor(r, kind, account, m, now)
			if goModel(kind, m) {
				until, _, err = d.goEntryHold(r, kind, account, m, now)
			}
			if err == nil && !until.IsZero() && (soonest.IsZero() || until.Before(soonest)) {
				soonest = until
			}
		}
	}
	return soonest
}

// nextFreeJob is the first (model, account) with quota left after the current pair: the same model on the next
// account of the chain's entry first, then the following models across every account. `i` is the current model's
// position in `chain` (-1 when it is not in it) and `account` the account it runs on. Returns an empty model when
// nothing is free. For a `models.efforts` job, models after i whose entry for the job is `skip` are passed over when
// another is not, and agy's reserve is checked at each model's mapped effort. A non-empty `pin` stays on that
// account. A model in its peak window is passed over: this walk moves a running agent.
func (d *Daemon) nextFreeJob(r store.Reader, kind, effort string, chain []string, i int, reviewer bool, job, account, pin string) pickOn {
	return d.nextFreeJobAs(false, r, kind, effort, chain, i, reviewer, job, account, pin)
}

// nextFreeJobAs is nextFreeJob for a move of a patient run's agent when patient is set (see firstFreeJobAs).
func (d *Daemon) nextFreeJobAs(patient bool, r store.Reader, kind, effort string, chain []string, i int, reviewer bool, job, account, pin string) pickOn {
	return d.nextFreeJobSkip(patient, r, kind, effort, chain, i, reviewer, job, account, pin, nil)
}

// nextFreeJobSkip is nextFreeJobAs skipping the entries a loop already moved the agent off (`tried`, as
// stuckTried lists them): the patient return pass must not bring a worker back to a model that proved unfit,
// and must look past it to the next free or local entry below it.
func (d *Daemon) nextFreeJobSkip(patient bool, r store.Reader, kind, effort string, chain []string, i int, reviewer bool, job, account, pin string, tried []string) pickOn {
	now := d.now()
	lim := d.reserveLimits(r, kind)
	// rest is the models to walk, each with the accounts to try: the current model's remaining accounts, then every
	// account of every later model.
	type entry struct {
		model    string
		accounts []string
	}
	// `accounts.switch` off or a CLI in `accounts.stay` keeps a limited agent on its own login: only another model
	// is offered.
	switchOn := pin == "" && !d.accountStays(r, kind)
	var rest []entry
	if i >= 0 && i < len(chain) {
		if after := d.accountsAfter(r, kind, account); len(after) > 0 {
			kept := make([]string, 0, len(after))
			for _, id := range after {
				if switchOn && d.accountRotates(r, kind, id, chain[i]) && !d.accountSignedOut(r, kind, id) {
					kept = append(kept, id)
				}
			}
			if len(kept) > 0 {
				rest = append(rest, entry{chain[i], kept})
			}
		}
	}
	later := chain[i+1:]
	if job != "" {
		var kept []string
		for _, m := range later {
			if !d.skipForJob(r, kind, m, job) {
				kept = append(kept, m)
			}
		}
		if len(kept) > 0 {
			later = kept
		}
	}
	for _, m := range later {
		var all []string
		if pin != "" {
			all = []string{pin}
		} else if switchOn {
			all = d.accountTryOrder(r, kind, m, "")
		} else {
			all = []string{account}
		}
		rest = append(rest, entry{m, all})
	}
	for _, e := range rest {
		if e.model == "" || (kind == opencode.Kind && e.model == opencode.FreeFamily) || !d.goAllowed(r, e.model) ||
			d.peakOf(r, kind, e.model).ok() || len(tried) > 0 && leftEntry(tried, kind, e.model) {
			continue
		}
		if d.isLocal(kind, e.model) {
			// Never back onto the model it is leaving (the rest walk starts with that model's other accounts).
			if (i < 0 || i >= len(chain) || e.model != chain[i]) && d.localUnavailableAs(r, e.model, "", patient) == "" {
				return pickOn{e.model, ""}
			}
			continue
		}
		if goModel(kind, e.model) {
			if kind == claude.Kind {
				if _, err := d.goKey(); err != nil {
					continue // no key: the allowance can't be spent
				}
			}
			glim := d.reserveLimits(r, opencode.Kind)
			for _, acct := range e.accounts {
				until, _, err := d.goEntryHold(r, kind, acct, e.model, now)
				if err != nil || !until.IsZero() {
					continue
				}
				if !glim.off() && d.goModelAtReserveCached(goHoldAccount(kind, acct), e.model, glim, reviewer) != nil {
					continue
				}
				return pickOn{e.model, acct}
			}
			continue
		}
		// agy: the effort the model runs at for this job (it does not depend on the account).
		eff := effort
		if kind == "agy" && job != "" {
			eff = d.effortForModel(context.Background(), r, kind, e.model, job, effort)
		}
		for _, acct := range e.accounts {
			// agy: an account whose own listing does not offer the model at that effort can't launch it (`no agy model
			// matches`), as in firstFreeJobAs: a move skips it rather than fail the reopen.
			if !d.loginOffers(kind, acct, e.model, orDefault(eff, namedEffort)) {
				continue
			}
			until, _, err := d.modelHoldFor(r, kind, acct, e.model, now)
			if err != nil || !until.IsZero() {
				continue
			}
			if kind == "agy" && !lim.off() && d.agyModelAtReserveCached(acct, e.model, eff, lim, reviewer) != nil {
				continue
			}
			return pickOn{e.model, acct}
		}
	}
	return pickOn{}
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
// settles a round member that can't answer in time). It looks at each LIMITED agent with no reopen pending; a root is
// moved only while nobody named its model, and any lead is continued on its own model once its limit ends (stops.go).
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
		if a.State == v1.AgentState_AGENT_STATE_LIMITED && a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
			// A chain lead at its limit moves to the next usable entry under `limits.auto` `switch` — only
			// one stamped `lead_entry` at an unnamed-kind chain spawn. With no entry usable it stays LIMITED, like
			// every other root, until its reset (settleRoot).
			if auto == "switch" && !a.Plain && leadEntryOf(a) != "" && a.PendingReopen == nil && atPrompt(a.State) {
				reason := "its pool reached its usage limit"
				if isLocalModel(a.Model) {
					reason = "its local model can't run"
				}
				if s := strings.TrimSpace(a.StateDetail); s != "" {
					reason += ": " + s
				}
				if err := d.switchLead(ctx, a, reason); err != nil && ctx.Err() == nil {
					d.log.Warn("lead failover", "agent", a.Name, "err", err)
				}
			}
			if auto != "off" && a.PendingReopen == nil && !handsOff(a) {
				if a.Kind == opencode.Kind && !warmedOpenCode {
					d.warmOpenCodeModels(ctx, opencode.Kind)
					warmedOpenCode = true
				}
				if err := d.settleRoot(ctx, a.Id, auto); err != nil && ctx.Err() == nil {
					d.log.Warn("lead at its limit", "agent", a.Name, "err", err)
				}
			}
			continue
		}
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
		if (a.Kind == opencode.Kind || goModel(a.Kind, a.Model)) && !warmedOpenCode && auto != "off" {
			d.warmOpenCodeModels(ctx, opencode.Kind)
			warmedOpenCode = true
		}
		if (a.Kind == claude.Kind || a.Kind == agy.Kind || a.Kind == codex.Kind) && !warmedUsage[a.Kind+"\x00"+a.Account] {
			// A fresh reading lifts a hold the plan has since reset early, before the agent is settled by it.
			d.warmUsage(ctx, r, a.Kind, a.Account)
			warmedUsage[a.Kind+"\x00"+a.Account] = true
		}
		if err := d.settleLimit(ctx, a.Id, auto); err != nil && ctx.Err() == nil {
			d.log.Warn("limit pass", "agent", a.Name, "err", err)
		}
	}
	d.leadReservePass(ctx, auto)
	d.peakPass(ctx, auto)
	d.patientReturnPass(ctx, auto)
	d.slotPass(ctx, auto)
	d.orderPass(ctx, auto)
	d.patientReminderPass(ctx)
}

// peakPass moves an idle agent or chain lead off a model whose peak window opened while it ran on it, under
// `limits.auto` `switch`: to the next usable entry of its chain, an agent in the same conversation, a chain lead as at
// a usage limit (`switchLead`). Nothing moves back when
// the window ends. An agent that took the model inside the window (named there) stays, as does one with no other
// entry (retried on the next pass) or with a background command a reopen would kill.
func (d *Daemon) peakPass(ctx context.Context, auto string) {
	if auto != "switch" {
		return
	}
	r := d.store.Read(ctx)
	agents, err := r.ListAgents("")
	if err != nil {
		return
	}
	d.peakSkip.Range(func(id, until any) bool {
		if !d.nowTime().Before(until.(time.Time)) {
			d.peakSkip.Delete(id)
		}
		return true
	})
	for _, a := range agents {
		root := a.Role == v1.AgentRole_AGENT_ROLE_ROOT
		if a.State != v1.AgentState_AGENT_STATE_IDLE || a.PendingReopen != nil || asleep(a) ||
			root && (a.Plain || leadEntryOf(a) == "") || !root && a.SessionId == "" {
			continue
		}
		active, start, end := d.peakState(r, a.Kind, a.Model, d.nowTime())
		if !active {
			continue
		}
		if _, ok := d.peakSkip.Load(a.Id); ok { // the expired ones were dropped above
			continue
		}
		hist, err := modelHistory(ctx, r, a)
		if err != nil {
			continue
		}
		if n := len(hist); n > 0 && !hist[n-1].Time.AsTime().Before(start) {
			d.peakSkip.Store(a.Id, end)
			continue
		}
		// What lasts (a background command, no other entry) is tried again later, not on every pass.
		later := func() { d.peakSkip.Store(a.Id, d.nowTime().Add(time.Minute)) }
		if d.backgroundWork(ctx, a) {
			later()
			continue
		}
		reason := a.Model + " is in a peak window until " + holdWhen(end, d.nowTime())
		stuck := root // switchLead does not say whether it found an entry; a lead it moved is retired
		if root {
			err = d.switchLead(ctx, a, reason)
		} else {
			stuck, err = d.movePeak(ctx, a.Id, reason)
		}
		if stuck || err != nil {
			later()
		}
		if err != nil && ctx.Err() == nil {
			d.log.Warn("peak move", "agent", a.Name, "err", err)
		}
	}
}

// movePeak reopens one idle agent on the next off-peak entry of its chain, when it has one. No message is stored
// for the agent (a courier excepted, in moveIdle): it would start a turn an idle agent does not need. stuck is a
// chain with nothing to move to.
func (d *Daemon) movePeak(ctx context.Context, agentID, reason string) (stuck bool, err error) {
	_, stuck, err = d.moveIdle(ctx, agentID, reason, "peak window", func(r store.Reader, a *v1.Agent, model string) bool {
		return d.peakOf(r, a.Kind, model).ok()
	})
	return stuck, err
}

// moveIdle reopens one idle agent on the next entry of its chain when due says it must leave its model (the tx's
// reader, the agent and its model), as movePeak and slotPass do; why names the cause in the reopen's record.
func (d *Daemon) moveIdle(ctx context.Context, agentID, reason, why string, due func(store.Reader, *v1.Agent, string) bool) (moved, stuck bool, err error) {
	return d.moveIdleSkip(ctx, agentID, reason, why, nil, due)
}

// moveIdleSkip is moveIdle skipping the entries in `tried` (see nextFreeJobSkip) on the walk to the next entry.
func (d *Daemon) moveIdleSkip(ctx context.Context, agentID, reason, why string, tried []string, due func(store.Reader, *v1.Agent, string) bool) (moved, stuck bool, err error) {
	mu := d.agentLock(agentID)
	mu.Lock()
	defer mu.Unlock()
	var told *v1.Message
	var paidNote string
	err = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		a, err := tx.GetAgent(agentID)
		if err != nil || a.State != v1.AgentState_AGENT_STATE_IDLE || a.PendingReopen != nil || asleep(a) {
			return err // an asleep one picks its model again when it wakes (revive)
		}
		if d.courierCollecting(tx.Reader, a) {
			return nil // a move would start the turn the daemon's collection exists to avoid (webapp_collect.go)
		}
		model, effort, deny := target(a)
		if !due(tx.Reader, a, model) {
			return nil
		}
		next, _, err := d.nextOnChainSkip(tx.Reader, a, model, effort, tried)
		if err != nil || next.Model == "" {
			stuck = err == nil
			return err
		}
		mode, _ := d.modeFor(tx.Reader, a.RunId, a.Repo)
		effort = d.effortForAgent(ctx, tx.Reader, a, a.Kind, next.Model, effort, mode)
		a.Account = next.Account
		if _, err := requestReopen(tx, a, next.Model, effort, deny, why, "automatic: "+reason); err != nil {
			return err
		}
		note := fmt.Sprintf("%s is moved to %s, in the same conversation: %s.", a.Name, next.Model, reason)
		quiet := true
		if paidNote = d.patientPaidMoveNote(tx.Reader, a, a.Kind, a.Model, a.Kind, next.Model, next.Account); paidNote != "" {
			note, quiet = paidNote, false // a patient run moved from free or local to paid rings its lead at once
		}
		if isCourier(a) {
			// A courier's move is not silent for the courier itself: its new model needs its resume state before it
			// touches the page again (other agents keep the silent move above).
			if _, err := storeMessage(tx, a, v1.MessageType_MESSAGE_TYPE_INFO, d.courierResumeNote(tx.Reader, a)); err != nil {
				return err
			}
		}
		if told, err = d.noteParentTx(tx, a, "moved", note, quiet); err != nil {
			return err
		}
		moved = true
		return tx.PutAgent(a)
	})
	if err != nil || !moved {
		return false, stuck, err
	}
	if paidNote != "" {
		d.log.Info("patient run moved from a free model to a paid one", "agent", agentID, "note", paidNote)
	}
	d.ringMsg(told)
	d.deliverSoon(agentID)
	return true, false, nil
}

// leadReservePass is the between-turns half of lead failover: an idle chain lead at its prompt whose
// pool is at (or over) its plan's reserve is moved to the next usable entry before its next turn starts
// spending again. Never mid-turn (only IDLE here) and never for a root that carries no `lead_entry`.
// It runs on the limit pass's cadence, off the main loop (limitPass is called from a background
// goroutine), reusing reserveCheck's own cached readings, warmed once per kind/account like the workers.
func (d *Daemon) leadReservePass(ctx context.Context, auto string) {
	if auto != "switch" {
		return
	}
	r := d.store.Read(ctx)
	agents, err := r.ListAgents("")
	if err != nil {
		return
	}
	warmed := map[string]bool{}
	for _, a := range agents {
		if a.Role != v1.AgentRole_AGENT_ROLE_ROOT || a.Plain || leadEntryOf(a) == "" ||
			a.State != v1.AgentState_AGENT_STATE_IDLE || a.PendingReopen != nil || asleep(a) {
			continue
		}
		key := a.Kind + "\x00" + a.Account
		if !warmed[key] {
			d.warmUsage(ctx, r, a.Kind, a.Account)
			r = d.store.Read(ctx) // a reading can lift or set a hold: the checks below read the store again
			warmed[key] = true
		}
		if rerr := d.reserveCheck(r, a.RunId, a.Kind, a.Account, a.Model, a.Effort, "the lead "+a.Name, false); rerr != nil {
			if err := d.switchLead(ctx, a, "its pool is at its reserve between turns ("+rerr.Error()+")"); err != nil && ctx.Err() == nil {
				d.log.Warn("lead reserve failover", "agent", a.Name, "err", err)
			}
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
	cross, err := d.settleLimitTx(ctx, agentID, auto)
	if err == nil && cross {
		// Its own CLI's chain is spent: the next candidate routing picks across CLIs, else it waits for the reset.
		err = d.moveLimitedCrossCLI(ctx, agentID)
	} else if err == nil && auto == "switch" {
		d.tellPinnedWait(ctx, agentID)
	}
	return err
}

// userPinnedForReason is whether the user themself named an agent's CLI or model and said why: meshd does not give
// its work to another model by itself then. Who named it decides, never the reason's words: an agent's naming always
// carries a reason (handPickWhy), and a worker a lead named moves as a routed one does.
func userPinnedForReason(a *v1.Agent) bool {
	return a.PinBy == userActorName && strings.TrimSpace(a.PinWhy) != ""
}

// tellPinnedWait tells the lead and the user, once, of a worker that stays at its limit only because the user named
// its model for a reason: the move meshd would make otherwise is theirs to make or to leave.
func (d *Daemon) tellPinnedWait(ctx context.Context, agentID string) {
	r := d.store.Read(ctx)
	if _, err := r.Meta(limitPinnedKey(agentID)); err == nil {
		return
	}
	a, err := r.GetAgent(agentID)
	if err != nil || a.State != v1.AgentState_AGENT_STATE_LIMITED || a.Role != v1.AgentRole_AGENT_ROLE_WORKER || a.PendingReopen != nil ||
		!localNamed(a) && (phaseRoute(a) != "" || !userPinnedForReason(a) || d.workTier(r, a) == "" || stuckSameKindOnly(r, a)) {
		return
	}
	if localNamed(a) {
		d.tellLocalWait(ctx, r, a)
		return
	}
	text := fmt.Sprintf("%s hit its usage limit on %s, which the user named for a reason (%s): meshd does not move it to another model by "+
		"itself, so it waits for its reset. `mesh switch %s --next` moves it now.",
		a.Name, routePickName(a.Kind, orDefaultModel(a.Model)), lineOf(a.PinWhy), a.Name)
	d.tellOnce(ctx, r, a, limitPinnedKey(a.Id), text)
	if d.push != nil {
		d.push.announce(context.WithoutCancel(ctx), &v1.Event{RunId: a.RunId, AgentId: a.Id}, &notice.Notice{Kind: notice.Notify,
			Title: say.Say("{agent} waits at its usage limit", a.Name), Body: notice.Brief(text), AgentID: a.Id, Tab: notice.TabChat,
			ForUser: true, Tag: "limit-pinned:" + a.Id})
	}
}

// moveLimitedCrossCLI moves a worker at its usage limit to the first entry routing would pick across CLIs
// (`nextEntry`, the same ranking and pace rules a looping worker's move uses), in a successor that takes over
// its committed work. With no usable entry the worker stays at its limit and is reopened at its reset. A worker
// retired at its limit meanwhile (retireLimitedPass) moves the same way, as soon as an entry is usable
// (wakeLimitedPass asks at every pass).
func (d *Daemon) moveLimitedCrossCLI(ctx context.Context, agentID string) error {
	r := d.store.Read(ctx)
	a, err := r.GetAgent(agentID)
	if err != nil {
		return err
	}
	if !limitedCandidate(a) {
		return nil
	}
	// A parked one stays a candidate until its reset: it is looked at once per limitRetry, not at every pass, and its
	// lead, who knows it waits for its reset, is told nothing more while no entry can take it.
	parked := stopped(a)
	if parked && !d.limitRetryDue(a.Id) {
		return nil
	}
	pick, notes, ok := d.nextEntry(ctx, r, a, nil, false)
	if !ok && parked {
		return nil
	}
	if !ok {
		d.log.Debug("limit move", "agent", a.Name, "result", "waits for its reset", "notes", notes)
		why := "no other model or CLI can take its work now"
		if len(notes) > 0 {
			why += " (" + strings.Join(notes, "; ") + ")"
		}
		d.tellBlocked(ctx, r, a, why)
		return nil
	}
	if !parked && !d.limitRetryDue(a.Id) {
		return nil // refused a moment ago (the cap, memory): not asked again on every pass
	}
	_, err = d.handOverStopped(ctx, a, pick, stopMove{
		what: agentAt(a), report: limitReport(a),
		why: "automatic: its predecessor " + agentHit(a), key: "limit", limited: true,
	})
	if err != nil {
		if cur, gerr := d.store.Read(ctx).GetAgent(agentID); gerr == nil && !stopped(cur) {
			d.tellBlocked(ctx, r, a, lineOf(err.Error())) // refused before the stop: it waits for its reset
		} else if parked {
			d.limitTried.Store(agentID, d.now().Add(parkedMoveRetry)) // a refused move is not asked again for a while
		}
	}
	return err
}

// parkedMoveRetry is how long a worker retired at its limit waits after a refused move before the next try.
const parkedMoveRetry = 10 * time.Minute

// limitedMoveOK is whether a worker at its usage limit may move to another CLI: a worker on a routed tier, or one
// started on a named model whose level the catalog knows (workTier: it moves as a new agent of that level would) unless
// the user themself named the model for a reason (userPinnedForReason: lead and user are told once, tellPinnedWait), that a
// successor can start from (`stuckSameKindOnly` keeps the rest). One on a named local model never does (localNamed). The
// other roles are not moved but replaced at their limit (limit_replace.go): an asker, a researcher and a courier take
// their question to another CLI, a round's member is replaced by its round, and a root moves by `switchLead`.
func (d *Daemon) limitedMoveOK(r store.Reader, a *v1.Agent) bool {
	return a.Role == v1.AgentRole_AGENT_ROLE_WORKER && !localNamed(a) && (phaseRoute(a) != "" || d.workTier(r, a) != "" && !userPinnedForReason(a)) && !stuckSameKindOnly(r, a)
}

// settleLimitTx is settleLimit's store write. cross reports that the worker's own chain is spent and it may move
// across CLIs (`moveLimitedCrossCLI`), which runs once the write is done.
func (d *Daemon) settleLimitTx(ctx context.Context, agentID, auto string) (cross bool, err error) {
	mu := d.agentLock(agentID)
	mu.Lock()
	defer mu.Unlock()
	moved := false
	var told, settled *v1.Message
	var paidNote string
	err = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		a, err := tx.GetAgent(agentID)
		if err != nil {
			return err
		}
		if a.State != v1.AgentState_AGENT_STATE_LIMITED || a.PendingReopen != nil {
			return nil
		}
		now := tx.Now()
		if d.courierCollectWaiting(tx.Reader, a) {
			if until, lerr := d.limitEnd(tx.Reader, a, now); lerr == nil && until.After(now) {
				return nil // collected by script while its limit lasts: no model is needed (webapp_collect.go)
			}
		}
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
			settled, err = d.settleLimitedMember(tx, a, until, "it was so from the start and has no conversation to move", true)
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
			if err := d.holdUnrecorded(tx, a, now); err != nil {
				return err
			}
			if held, allHeld, _, err = d.limitHolds(tx.Reader, a, now); err != nil {
				return err
			}
		}
		model, effort, deny := target(a)
		account := a.Account // the reopen carries a new one: the agent keeps its own until the launch succeeds
		var body, why string
		switch {
		case auto == "switch" && !held.IsZero():
			// The limit is on the model, or on the account's whole allowance: the same model on the next account
			// that has quota left, then the next model of the chain.
			next, skipped, err := d.nextAtLimit(tx.Reader, a, model, effort)
			if err != nil {
				return err
			}
			if next.Model == "" { // no chain, or nothing free after it: another CLI, else wait for the reset
				reason := "no other model to move to"
				if len(skipped) > 0 {
					reason = "every other model is refused by `models.avoid`/`models.training`: " + strings.Join(skipped, "; ")
				}
				until := held
				if allHeld.After(until) {
					until = allHeld
				}
				if d.limitedMoveOK(tx.Reader, a) {
					// A worker that may move across CLIs is not settled here: the move (or its wait) decides, and a
					// worker is never a collected member the round would wait on.
					cross = true
					return nil
				}
				settled, err = d.settleLimitedMember(tx, a, until, reason, false)
				return err
			}
			why = "quota"
			if next.Account != a.Account {
				if next.Model == model {
					body = fmt.Sprintf("Your account (%s) hit its usage limit; you are now on the same model, %s, "+
						"on account %s, in the same conversation. Continue exactly where you stopped.",
						accountLabel(tx.Reader, a.Kind, a.Account), next.Model, accountLabel(tx.Reader, a.Kind, next.Account))
				} else {
					body = fmt.Sprintf("Your previous model (%s) %s; you are now on %s on account %s, "+
						"in the same conversation. Continue exactly where you stopped.", model, modelHit(model), next.Model,
						accountLabel(tx.Reader, a.Kind, next.Account))
				}
			} else if next.Model == model {
				// Same model, same account: nothing to move to (defensive; next is never the current pair).
				settled, err = d.settleLimitedMember(tx, a, held, "no other model to move to", false)
				return err
			} else {
				body = fmt.Sprintf("Your previous model (%s) %s; you are now on %s, in the same "+
					"conversation. Continue exactly where you stopped.", model, modelHit(model), next.Model)
			}
			account = next.Account
			model = next.Model
			mode, _ := d.modeFor(tx.Reader, a.RunId, a.Repo)
			effort = d.effortForAgent(ctx, tx.Reader, a, a.Kind, next.Model, effort, mode)
		case held.IsZero():
			// Back on the model it had: not when that is a free one and its repo has since been set against them
			// (freemodels.go). It stays at its limit, and its parent is told once why, and what to do.
			on, kerr := d.keepOrMove(tx.Reader, a, model, effort)
			if kerr != nil {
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
				if told, err = d.alertParentTx(tx, a, "kept", text, since, false); err != nil {
					return err
				}
				return nil
			}
			if busy, _ := d.localSlotCheck(tx.Reader, a.RunId, a.Repo, on.model, a.Id, d.agentPatient(tx.Reader, a), false); busy != "" {
				return nil // its local engine's slot went to another agent meanwhile: it waits, and the next pass asks again
			}
			why = "limit reset"
			if on.moved() {
				body = modelBack(model) + ". " + movedNote(on) + ". Continue exactly where you stopped."
				why += "; " + movedWhy(on)
				movedTo(a)
				model, effort, account = on.model, on.effort, on.account
			} else {
				body = fmt.Sprintf("%s; you are back on %s, in the same conversation. "+
					"Continue exactly where you stopped.", modelBack(model), model)
			}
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
		if isCourier(a) {
			body += "\n" + d.courierResumeNote(tx.Reader, a) // a swapped courier must not guess at the page (or click a chip)
		}
		if _, err := storeMessage(tx, a, v1.MessageType_MESSAGE_TYPE_INFO, body); err != nil {
			return err
		}
		if _, err := requestReopenOn(tx, a, model, effort, deny, why, "automatic: "+limitDetail(a), account); err != nil {
			return err
		}
		// Its parent was told it stopped at the limit; now it is told what meshd did about it.
		note := fmt.Sprintf("%s's usage limit on %s was dealt with: it is reopened on %s (%s), in the same conversation, and carries on.",
			a.Name, a.Model, model, why)
		if isLocalModel(a.Model) {
			note = fmt.Sprintf("%s, which was waiting for its local model %s, is reopened on %s, in the same conversation, and carries on.", a.Name, a.Model, model)
		}
		quiet := true
		if paidNote = d.patientPaidMoveNote(tx.Reader, a, a.Kind, a.Model, a.Kind, model, account); paidNote != "" {
			note, quiet = paidNote, false // a patient run moved from free or local to paid rings its lead at once
		}
		if told, err = d.noteParentTx(tx, a, "moved", note, quiet); err != nil {
			return err
		}
		moved = true
		return tx.PutAgent(a)
	})
	if err == nil {
		d.ringMsg(settled)
	}
	if err != nil {
		return cross, err
	}
	d.ringMsg(told)
	if !moved {
		return cross, nil
	}
	if paidNote != "" {
		d.log.Info("patient run moved from a free model to a paid one", "agent", agentID, "note", paidNote)
	}
	d.deliverSoon(agentID)
	return cross, nil
}

// settleLimitedMember settles an agent stopped at a usage limit that lasts until `until` and that it is not
// moved off (`reason` says why, in the member's line), when it is a pending member of its parent's collected
// ask and `until` is past the ask's deadline (or `always`, when nothing will bring it back): the round would wait out
// `ask.timeout` for a reviewer that cannot answer. A reviewer another can replace is marked for that once its limit
// lasts past limitWait, deadline or not. The member's own work is untouched
// (a later report still reaches its parent as an ordinary one). It returns the message that rings the caller when
// this was the last member pending.
func (d *Daemon) settleLimitedMember(tx *store.Tx, a *v1.Agent, until time.Time, reason string, always bool) (*v1.Message, error) {
	if d.courierCollecting(tx.Reader, a) {
		return nil, nil // collected by script: its own limit needs no replacement (webapp_collect.go)
	}
	ask, idx, err := collecting(tx.Reader, a.Id, a.ParentId)
	if err != nil || ask == nil {
		return nil, err
	}
	replaceable := (ask.Kind == v1.AskKind_ASK_KIND_REVIEW || ask.Kind == v1.AskKind_ASK_KIND_PEERS && len(ask.PeerRequest) > 0) &&
		ask.Collected && replacedIn(ask) < stuckReplacements
	past := always || ask.Deadline != nil && until.After(ask.Deadline.AsTime())
	if !past && (!replaceable || until.Sub(tx.Now()) < d.limitWait(tx.Reader)) {
		return nil, nil
	}
	line := agentAt(a)
	if !until.IsZero() {
		line += " until " + until.UTC().Format(time.RFC3339)
	}
	line += ", and " + reason
	if replaceable {
		// Another CLI takes the place of a limited reviewer: marked here, done by replaceStuckReviewers once the round has
		// finished starting (it skips a round that is still starting), which settles it as limited when none can. The
		// member stays pending meanwhile, so the round is not finished under it, even while it is still starting: a
		// reviewer that hits its limit during the start (PR #747's round, 2026-12-20) was settled at once, so nothing
		// replaced it and the round finished with no answer.
		ask.Members[idx].Type, ask.Members[idx].Line = "limited", line
		return nil, tx.PutAsk(ask)
	}
	return d.settleMember(tx, ask, idx, v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED, "limited", line, "")
}

// holdUnrecorded holds a limit that has no recorded hold (a legacy database before its migration) briefly, on the Go
// group for a Go model: a Claude hold on the model would read as a canary failure and never stop the Go entry.
func (d *Daemon) holdUnrecorded(tx *store.Tx, a *v1.Agent, now time.Time) error {
	kind, account := a.Kind, a.Account
	if goModel(a.Kind, a.Model) {
		kind, account = opencode.Kind, goHoldAccount(a.Kind, a.Account)
	}
	return tx.PutModelLimit(kind, account, a.Model, now.Add(d.holdTime(tx.Reader)))
}

func limitDetail(a *v1.Agent) string {
	if s := strings.TrimSpace(a.StateDetail); s != "" {
		return s
	}
	if isLocalModel(a.Model) {
		return "its local model does not answer"
	}
	return "usage limit"
}

// nextOnChain is the (model, account) after the agent's own on its phase tier's chain that has quota left: the same
// model on the next account first, then the next models. An empty model when there is none, and an error only for a
// store failure; an agent on a named model has no chain. The models the acceptance rules refused come back too when
// they emptied the chain (not when kept models were merely held), so a chain they emptied settles with the reason,
// not a generic line.
func (d *Daemon) nextOnChain(r store.Reader, a *v1.Agent, model, effort string) (pickOn, []string, error) {
	return d.nextOnChainSkip(r, a, model, effort, nil)
}

// nextOnChainSkip is nextOnChain skipping the entries in `tried` (see nextFreeJobSkip).
func (d *Daemon) nextOnChainSkip(r store.Reader, a *v1.Agent, model, effort string, tried []string) (pickOn, []string, error) {
	slotFirst := d.agentPatient(r, a)
	// A pinned agent stays on its account: only another model is offered, never another login.
	pin := ""
	if a.AccountPinned {
		pin = a.Account
	}
	tier := phaseRoute(a)
	if tier == "" {
		if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
			return pickOn{}, nil, nil // the root's model is the user's (a chain lead moves by switchLead)
		}
		if opencode.ModelUnavailable(a.StateDetail) {
			// A named model (or a role-path model) that cannot be served at all moves to its kind's strong
			// tier chain from the top, named-model askers and researchers included.
			return d.nextAfterUnavailable(r, a, model, effort)
		}
		// A role-path asker or researcher (no tier: `roles.asker.*`, `roles.understand.*` or `roles.researcher.*`)
		// walks its role's chain, so a free model that is spent falls to the next of the same CLI (the cheap paid
		// Go model), then agy, then Claude on a fresh ask. A reviewer and a worker always have a tier; a named-model
		// asker has no chain.
		if a.Role != v1.AgentRole_AGENT_ROLE_ASKER && a.Role != v1.AgentRole_AGENT_ROLE_RESEARCHER {
			return pickOn{}, nil, nil
		}
		role := a.AskerRole
		if role == "" {
			role = "asker"
			if a.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER {
				role = "researcher"
			}
		}
		chain, _, _, serr := d.roleChain(context.Background(), r, role, a.Kind, a.Repo, d.leanFor(r, a.RunId, a.Repo))
		if serr != nil || len(chain) == 0 {
			return pickOn{}, nil, nil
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
				return pickOn{}, nil, nil
			}
			chain = kept
		}
		if len(chain) == 0 {
			return pickOn{}, refused, nil
		}
		wasIn := index(chain, model) >= 0
		chain, patient := d.patientAgentChain(r, a, chain, pin)
		if effort == "" {
			effort, _ = d.settingString(r, "roles."+role+"."+a.Kind+".effort")
		}
		i := index(chain, model)
		if i < 0 && wasIn && len(chain) > 0 {
			// The pace changed or dropped the agent's own model from the chain: any entry is next.
			return d.nextFreeJobSkip(slotFirst, r, a.Kind, effort, chain, -1, false, a.Job, a.Account, pin, tried), nil, nil
		}
		if i < 0 {
			if d.isLocal(a.Kind, model) {
				// A catalog-picked local model leaves the role's chain while its server is down (candidates skips
				// it): the agent moves to the chain's first usable entry.
				return d.nextFreeJobSkip(slotFirst, r, a.Kind, effort, chain, -1, false, a.Job, a.Account, pin, tried), nil, nil
			}
			// The agent was named a model outside its role's chain (`--kind claude --model opus`): it has no
			// place on that chain, so it must not be moved to its first entry (`sonnet`, `hydrogen`, a free one).
			return pickOn{}, nil, nil
		}
		if d.peakOf(r, a.Kind, model).ok() || patient {
			i = -1 // a computed chain ranks a model in its peak window last, and a patient one puts local slots first: every other entry is a candidate
		}
		return d.nextFreeJobSkip(slotFirst, r, a.Kind, effort, chain, i, false, a.Job, a.Account, pin, tried), nil, nil
	}
	chain, tierEffort, err := d.agentTierChain(r, a, tier)
	if err != nil {
		return pickOn{}, nil, nil // a tier the settings no longer have: nothing to walk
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
			return pickOn{}, nil, nil
		}
		chain = kept
	}
	chain = d.keepLed(r, a, chain)
	if len(chain) == 0 {
		return pickOn{}, refused, nil
	}
	// Level floor: an unanswered, caller-unpinned asker or researcher that a fresh ask can replace does not
	// move to a model rated below its level; the replacement asks on another CLI instead. A follow-up, a
	// named CLI/model, a profile chain, or a replacement already tried moves as today.
	if need, ok := d.limitLevelFloor(r, a); ok {
		kept := chain[:0]
		for _, m := range chain {
			if lvl, rated, _ := d.catalogRating(r, a.Kind, m, agentCatKind(a)); !rated || lvl >= need {
				kept = append(kept, m)
			}
		}
		if len(kept) == 0 {
			return pickOn{}, nil, nil
		}
		chain = kept
	}
	wasIn := index(chain, model) >= 0
	chain, patient := d.patientAgentChain(r, a, chain, pin)
	if effort == "" {
		effort = tierEffort
	}
	i := index(chain, model)
	if i < 0 {
		if (a.Kind == opencode.Kind || wasIn) && len(chain) > 0 {
			return d.nextFreeJobSkip(slotFirst, r, a.Kind, effort, chain, -1, isReviewer(a), a.Job, a.Account, pin, tried), nil, nil
		}
		return pickOn{}, nil, nil
	}
	if d.peakOf(r, a.Kind, model).ok() || patient {
		i = -1 // as above
	}
	return d.nextFreeJobSkip(slotFirst, r, a.Kind, effort, chain, i, isReviewer(a), a.Job, a.Account, pin, tried), nil, nil
}

// limitLevelFloor is the level an asker or researcher must not move below on a limit move, when a fresh
// ask can still replace it. A caller-named model, a profile chain, or a pinned `tiers.<kind>.<tier>.model`
// chain is not filtered (the caller names them).
func (d *Daemon) limitLevelFloor(r store.Reader, a *v1.Agent) (routing.Level, bool) {
	if (a.Role != v1.AgentRole_AGENT_ROLE_ASKER && a.Role != v1.AgentRole_AGENT_ROLE_RESEARCHER) ||
		isCourier(a) || a.RemoteId != "" || a.Profile != "" || a.ExecProfile != "" || namedByCaller(a) {
		return 0, false
	}
	if tier := phaseRoute(a); tier != "" && !strings.HasPrefix(tier, "@") {
		if models, err := d.settingStrings(r, "tiers."+a.Kind+"."+tier+".model"); err == nil && len(models) > 0 {
			return 0, false // a pinned tiers chain: the user's own list, not filtered
		}
	}
	if rep, err := lastReport(r, a); err != nil || rep != nil {
		return 0, false // answered (a follow-up), or unreadable: move as today
	}
	if ask, _, err := collecting(r, a.Id, a.ParentId); err == nil && ask != nil {
		return 0, false // a round's member: the round replaces it
	}
	if d.courierRerun(r, a) || d.rerunTriedFor(a.Id) {
		return 0, false // replacement already tried: do not strand it
	}
	need, ok := workLevel(a)
	return need, ok && need > routing.Light
}

// rerunTriedFor is whether a replacement was already tried for an agent, without marking a new try.
func (d *Daemon) rerunTriedFor(id string) bool {
	d.rerunMu.Lock()
	defer d.rerunMu.Unlock()
	return d.rerunTried[id]
}

// nextAfterUnavailable moves an agent off a named model that cannot be served at all: it walks its kind's strong
// tier chain for its job from the top (reviewer rules applied), so it never lands on a weaker tier. The model's own
// hold is in the store by then, and the model is taken out here too so it is never moved onto the same one.
func (d *Daemon) nextAfterUnavailable(r store.Reader, a *v1.Agent, model, effort string) (pickOn, []string, error) {
	if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
		return pickOn{}, nil, nil // the root's model is the user's; a chain lead moves by switchLead
	}
	reviewer := isReviewer(a)
	slotFirst := d.agentPatient(r, a)
	chain, tierEffort, _, err := d.pickChainEfforts(r, a.Repo, d.freeModelsOff(r, a.Repo), a.Kind, "strong", reviewer,
		a.Job, d.leanFor(r, a.RunId, a.Repo), agentJobKind(a, a.Job))
	if err != nil {
		return pickOn{}, nil, nil
	}
	kept := make([]string, 0, len(chain))
	for _, m := range chain {
		if m != model {
			kept = append(kept, m)
		}
	}
	chain = kept
	if len(chain) == 0 {
		return pickOn{}, nil, nil
	}
	if effort == "" {
		effort = tierEffort
	}
	pin := ""
	if a.AccountPinned {
		pin = a.Account
	}
	chain, _ = d.patientAgentChain(r, a, chain, pin)
	if len(chain) == 0 {
		return pickOn{}, nil, nil
	}
	if chain = d.orderYieldChain(r, a.Kind, chain, a.RunId); len(chain) == 0 {
		return pickOn{}, nil, nil
	}
	return d.nextFreeJobAs(slotFirst, r, a.Kind, effort, chain, -1, reviewer, a.Job, a.Account, pin), nil, nil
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
