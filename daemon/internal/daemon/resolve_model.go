package daemon

import (
	"context"
	"fmt"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// ResolveModel (`mesh model`, bin/mesh's `mesh model`) says what a spawn of a kind and tier would run now. It
// asks `pick`, the function a spawn calls, so the two cannot disagree; the chain lists each model's standing so
// the ones a spawn would skip are visible.
// It takes no repo, so `repos.no_free_models` (freemodels.go) does not apply to what it reports.
func (d *Daemon) ResolveModel(ctx context.Context, req *connect.Request[v1.ResolveModelRequest]) (*connect.Response[v1.ResolveModelResponse], error) {
	m := req.Msg
	kind := m.Kind
	if kind == "" {
		kind = "claude"
	}
	tier, prof := m.Tier, ""
	if m.Profile != "" {
		if m.Tier != "" {
			return nil, invalid("give a tier or a profile, not both: the profile sets its tier")
		}
		row, err := d.pickProfile(d.store.Read(ctx), m.Kind, m.Profile)
		if err != nil {
			return nil, err
		}
		kind, tier, prof = row.Kind, row.Tier, profileRef(row)
	}
	key := routeKey(tier, prof)
	out := &v1.ResolveModelResponse{Kind: kind, Tier: tier, Profile: prof}
	d.warmForPick(ctx, kind, tier, m.Model, m.Effort)
	err := d.store.Snapshot(ctx, func(r store.Reader) error {
		model, effort, err := d.pickJob(r, kind, key, m.Model, m.Effort, "", "the model a spawn would use", effortJobOf("worker", false, tier, false, ""), false)
		if err != nil {
			return err
		}
		out.Model, out.Effort = model, effort
		if m.Model != "" {
			return nil
		}
		chain, _, err := d.tierChain(r, kind, key)
		if err != nil {
			return err
		}
		lim := d.reserveLimits(r, kind)
		now := d.now()
		for _, c := range d.allowGoChain(r, d.expandChain(kind, chain)) {
			if c == "" || (kind == opencode.Kind && c == opencode.FreeFamily) {
				continue
			}
			out.Chain = append(out.Chain, &v1.ChainModel{Model: c, Standing: d.standing(r, kind, c, effort, lim, now)})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// warmForPick does what SpawnAgent does before it picks (`warmUsage`, `warmOpenCodeModels`), outside the snapshot,
// so the answer is the spawn's: agy's usage and display names are read (a model at the reserve is skipped) and
// OpenCode's `free` family is expanded. warmUsage resolves each agy tier's chain at the tier's own effort, so
// when another effort is asked for the tier's chain is warmed at that one too.
func (d *Daemon) warmForPick(ctx context.Context, kind, tier, model, effort string) {
	r := d.store.Read(ctx)
	extra := []agyResolveKey{{model: model, effort: effort}}
	if tier != "" && effort != "" {
		if chain, _, err := d.tierChain(r, kind, tier); err == nil {
			for _, c := range chain {
				extra = append(extra, agyResolveKey{model: c, effort: effort})
			}
		}
	}
	d.warmUsage(ctx, r, kind, "", extra...)
	d.warmOpenCodeModels(ctx, kind)
}

// modelHeldOnAll is when a model is free again if every account a pick would try holds it (the earliest such end),
// or zero when one of them has it free now or a reading fails: never claim a hold otherwise. An agy account whose
// listing doesn't offer the model is not one that has it free.
func (d *Daemon) modelHeldOnAll(r store.Reader, kind, model string, now time.Time) time.Time {
	var heldUntil time.Time
	for _, account := range d.accountTryOrder(r, kind, model, "") {
		var until time.Time
		var err error
		if goModel(kind, model) {
			until, _, err = d.goEntryHold(r, kind, account, model, now)
		} else {
			until, _, err = d.modelHoldFor(r, kind, account, model, now)
		}
		if err != nil {
			return time.Time{}
		}
		if until.IsZero() {
			// agy: an account whose listing offers the model at no effort can't run it, so it is not the free one.
			if kind == "agy" && !d.agyListsAnyEffort(account, model) {
				continue
			}
			return time.Time{}
		}
		if heldUntil.IsZero() || until.Before(heldUntil) {
			heldUntil = until
		}
	}
	return heldUntil // zero too when every account is unlisted and none held: unknown here, the launch probes
}

// standing is why a spawn would skip a model of a chain: held at a limit, or (agy) at the quota reserve; empty
// when it has quota.
func (d *Daemon) standing(r store.Reader, kind, model, effort string, lim reserveLimits, now time.Time) string {
	if ok, why := d.pickAllowed(r, kind, model); !ok {
		return "refused by `models.avoid`/`models.training`: " + why
	}
	// Any account a pick would use with quota keeps a model standing: the caller picks the account later
	// (firstFreeJob). Held on every such account, it says the first time one of them frees it.
	if heldUntil := d.modelHeldOnAll(r, kind, model, now); !heldUntil.IsZero() {
		return "held until " + holdWhen(heldUntil, now)
	}
	if kind == "agy" && !lim.off() {
		if hit := d.agyModelAtReserveCached("", model, effort, lim, false); hit != nil {
			if hit.reviewsOnly {
				return fmt.Sprintf("takes only PR reviews (%d%% left)", hit.left)
			}
			return fmt.Sprintf("at the reserve (%d%% left)", hit.left)
		}
	}
	if goModel(kind, model) && !lim.off() {
		if hit := d.goModelAtReserveCached("", model, lim, false); hit != nil {
			return fmt.Sprintf("at the reserve (%s at %.0f%%)", hit.key, hit.used)
		}
	}
	return ""
}
