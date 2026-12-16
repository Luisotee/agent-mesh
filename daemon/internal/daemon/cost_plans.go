package daemon

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// A report's tokens by subscription (pool) and by kind of work (v1.PlanCost): where a run's spend went, for the
// apps' right sidebar. The plan is told from the CLI and the model (a Claude worker on a Go model is billed by
// OpenCode Go, an OpenCode `-free` model is the free tier); the kind of work comes from the agent's role and,
// for a worker, its phase (plan vs build) — `workKindOf`.

const (
	planClaude       = "claude"
	planAgy          = "agy"
	planOpenCodeGo   = "opencode-go"
	planOpenCodeFree = "opencode-free"
	planOpenCode     = "opencode"
	planCopilot      = "copilot"
	planLocal        = "local" // a model this host serves itself (`models.pins` `local`): nothing is billed
)

var planLabels = map[string]string{
	planClaude:       "Claude",
	planAgy:          "agy",
	planOpenCodeGo:   "OpenCode Go",
	planOpenCodeFree: "OpenCode free",
	planOpenCode:     "OpenCode",
	planCopilot:      "Copilot",
	planLocal:        "Local",
}

// planOrder is the order the plans list in at equal tokens.
var planOrder = []string{planClaude, planAgy, planOpenCodeGo, planOpenCodeFree, planOpenCode, planCopilot, planLocal}

// planCLI is the CLI whose records count a plan's tokens (the key of cliBasis).
func planCLI(plan string) string {
	switch plan {
	case planAgy:
		return "agy"
	case planCopilot:
		return "copilot"
	case planClaude:
		return "claude"
	}
	return "opencode"
}

type planRoleKey struct{ plan, role string }

// costPlanOf is the subscription a call was spent on. cli is the call's CLI ("" for Claude), goBare the bare ids of the
// Go models the run ran.
func costPlanOf(cli, model string, goBare map[string]bool) string {
	switch cli {
	case "agy":
		return planAgy
	case "copilot":
		return planCopilot
	case "opencode":
		switch {
		case strings.HasPrefix(model, opencodeGoPrefix):
			return planOpenCodeGo
		case strings.HasPrefix(model, settings.LocalProviderPrefix):
			return planLocal
		case strings.HasPrefix(model, "opencode/") || strings.HasSuffix(model, "-free"):
			return planOpenCodeFree
		}
		return planOpenCode
	}
	if model != "" && goBare[bareGoModel(model)] {
		return planOpenCodeGo
	}
	return planClaude
}

// workKindOf is the kind of work a call was: a worker's plan phase is plan, its execution build; an
// asker is a lookup (its question type is not told here, so understand stays inside lookup).
func workKindOf(role, phase string) string {
	switch role {
	case "root":
		return "lead"
	case "worker":
		if phase == "plan" {
			return "plan"
		}
		return "build"
	case "reviewer":
		return "review"
	case "researcher":
		return "research"
	case "asker", "peer":
		return "lookup"
	}
	return "other"
}

// roleOf is the role of a cost kind ("opencode worker" is a worker): "other" for a session outside the agents.
func roleOf(kind string) string {
	f := strings.Fields(kind)
	if len(f) == 0 {
		return "other"
	}
	switch last := f[len(f)-1]; last {
	case "root", "peer", "reviewer", "researcher", "asker", "worker":
		if len(f) > 1 && f[len(f)-2] == "(unmapped)" {
			return "other"
		}
		return last
	}
	return "other"
}

// planRows are the report's plans, largest first, each with its roles largest first. Percents are filled apart
// (fillPlanPercents), where the daemon's readings are.
func planRows(tallies ...*costTally) []*v1.PlanCost {
	byPlan := map[string]map[string]int64{}
	for _, ct := range tallies {
		for k, n := range ct.plans {
			if n <= 0 {
				continue
			}
			if byPlan[k.plan] == nil {
				byPlan[k.plan] = map[string]int64{}
			}
			byPlan[k.plan][k.role] += n
		}
	}
	rows := make([]*v1.PlanCost, 0, len(byPlan))
	for plan, roles := range byPlan {
		row := &v1.PlanCost{Plan: plan, Label: planLabels[plan], TokensBasis: basisMeasured, TokensNote: cliBasis[planCLI(plan)]}
		switch plan {
		case planAgy:
			row.TokensBasis = basisEstimated // agy records no cache-write split: read its counts as an estimate
		case planOpenCodeGo:
			// A Go model runs under OpenCode or under Claude Code, and each records its own calls.
			row.TokensNote = "exact: counted by the CLI that ran the model (OpenCode, or Claude Code on a Go model), as it reports each call"
		}
		for role, n := range roles {
			row.Roles = append(row.Roles, &v1.RoleCost{Role: role, Tokens: n})
			row.Tokens += n
		}
		sort.Slice(row.Roles, func(i, j int) bool {
			if row.Roles[i].Tokens != row.Roles[j].Tokens {
				return row.Roles[i].Tokens > row.Roles[j].Tokens
			}
			return row.Roles[i].Role < row.Roles[j].Role
		})
		rows = append(rows, row)
	}
	rank := func(p string) int {
		for i, q := range planOrder {
			if q == p {
				return i
			}
		}
		return len(planOrder)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Tokens != rows[j].Tokens {
			return rows[i].Tokens > rows[j].Tokens
		}
		return rank(rows[i].Plan) < rank(rows[j].Plan)
	})
	return rows
}

const (
	basisMeasured  = "measured"
	basisEstimated = "estimated"
	// estimateMinUsed is the percent a window must have used before its size is worked out from it: under it the
	// tokens-per-percent is mostly rounding.
	estimateMinUsed = 2.0
)

// planPool is the usage pool whose weekly window a plan's percent is of: Claude's seven-day window, Go's weekly window,
// or agy's weekly row when there is exactly one (its tokens are not split by group, so with two the share is not told).
// The free tier has no meter and records no pool.
func planPool(r store.Reader, plan string) string {
	switch plan {
	case planClaude:
		return refPool
	case planOpenCodeGo:
		return goWeeklyPool
	case planAgy:
		pools, err := r.UsagePools()
		if err != nil {
			return ""
		}
		var found string
		for _, p := range pools {
			// An added account's row keeps its samples (pace, resets) but is not the plan's share of the default
			// login's window: the account's tokens have no attribution yet (TODO.md).
			if accountOfPool(p) != "" {
				continue
			}
			if kindOfPool(p) == "agy" && strings.Contains(strings.ToLower(p), "week") {
				if found != "" {
					return ""
				}
				found = p
			}
		}
		return found
	}
	return ""
}

// sizeEstimates caches a pool's estimated size by the reading it was worked out at, so the sidebar's refresh does
// not scan every transcript each time.
type sizeEstimates struct {
	mu sync.Mutex
	m  map[string]poolSize // pool|reading time
}

// fillPlanPercents sets each plan's share of its weekly window and says in a sentence how it was worked out, or why
// there is none: the measured pool size when there is one, else an estimate from the current window (the mesh's tokens
// since its start over the percent used).
func (d *Daemon) fillPlanPercents(ctx context.Context, rows []*v1.PlanCost) {
	r := d.store.Read(ctx)
	for _, row := range rows {
		pool := planPool(r, row.Plan)
		if pool == "" {
			row.PercentNote = noPoolNote(row.Plan)
			continue
		}
		size, basis := d.planSize(ctx, r, pool, d.costTokens)
		if size.TokensPerPercent <= 0 {
			row.PercentNote = noSizeNote(row.Plan)
			continue
		}
		row.Percent = float64(row.Tokens) / size.TokensPerPercent
		row.PercentBasis = basis
		row.PercentNote = sizeNote(row.Label, size, basis)
	}
}

// sizeNote says where a plan's percent comes from.
func sizeNote(label string, s poolSize, basis string) string {
	per := tokensShort(int64(math.Round(s.TokensPerPercent)))
	if basis == basisMeasured {
		return fmt.Sprintf("Measured: %s's week is about %s tokens per 1%%, from %.0f%% of it observed over %s tokens.", label, per, s.Points, tokensShort(s.Tokens))
	}
	return fmt.Sprintf("Estimated from the current window: %.0f%% of %s's week was used over %s tokens the mesh counted in it (about %s per 1%%). Use outside the mesh counts in the window but not here, so it may read high.", s.Points, label, tokensShort(s.Tokens), per)
}

// noPoolNote is why a plan has no weekly window to take a share of.
func noPoolNote(plan string) string {
	switch plan {
	case planOpenCodeFree:
		return "OpenCode's free models have no usage meter and publish no limit, so a share of one can't be worked out."
	case planAgy:
		return "agy lists more than one weekly pool (or none is read yet) and its tokens are not split by pool, so a share can't be told."
	case planCopilot:
		return "Copilot bills premium requests per call, not a share of a window."
	}
	return "The mesh reads no usage meter for this provider, so a share can't be worked out."
}

// noSizeNote is why a plan with a weekly window has no size yet.
func noSizeNote(plan string) string {
	switch plan {
	case planOpenCodeGo:
		return "Not known yet: the size of Go's week is learned from its meter readings, taken while Go models run and compared with the tokens counted."
	case planAgy:
		return "Not known yet: the size of agy's week is learned from its readings while the mesh spends."
	}
	return "Not known yet: the size of the plan's week is learned from its readings while the mesh spends."
}

// tokensShort is a count for a sentence: 1.2M, 340k, 900.
func tokensShort(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1_000:
		return fmt.Sprintf("%.0fk", float64(n)/1e3)
	}
	return fmt.Sprintf("%d", n)
}

// planSize is a pool's tokens per percent and how it is known: measured, else estimated, else zero.
func (d *Daemon) planSize(ctx context.Context, r store.Reader, pool string,
	tokensBetween func(ctx context.Context, kind string, from, to time.Time) (int64, bool)) (poolSize, string) {
	if s, ok := d.sizeOf(r, pool); ok {
		return s, basisMeasured
	}
	now := d.nowTime()
	samples, err := r.UsageSamples(pool, now.Add(-weeklyWindow))
	if err != nil || len(samples) == 0 {
		return poolSize{}, ""
	}
	last := samples[len(samples)-1]
	if last.Used < estimateMinUsed || last.Resets.IsZero() {
		return poolSize{}, ""
	}
	start := last.Resets.Add(-windowOf(true))
	key := fmt.Sprintf("%s|%d", pool, last.At.UnixNano())
	d.sizeEst.mu.Lock()
	if s, ok := d.sizeEst.m[key]; ok {
		d.sizeEst.mu.Unlock()
		return s, basisEstimated
	}
	d.sizeEst.mu.Unlock()
	tokens, ok := tokensBetween(ctx, kindOfPool(pool), start, last.At)
	if !ok || tokens <= 0 {
		return poolSize{}, ""
	}
	s := poolSize{TokensPerPercent: float64(tokens) / last.Used, Points: last.Used, Tokens: tokens, At: now}
	d.sizeEst.mu.Lock()
	if d.sizeEst.m == nil {
		d.sizeEst.m = map[string]poolSize{}
	}
	if len(d.sizeEst.m) > 32 {
		d.sizeEst.m = map[string]poolSize{}
	}
	d.sizeEst.m[key] = s
	d.sizeEst.mu.Unlock()
	return s, basisEstimated
}

// costTokensOf is the tokens a report counts for a CLI ("claude", "agy", ...), from its per-CLI rows.
func costTokensOf(res *v1.GetCostResponse, cli string) (int64, bool) {
	if cli == planOpenCodeGo { // a pool of the Go plan: its tokens are the plan's, whichever CLI spent them
		for _, p := range res.Plans {
			if p.Plan == planOpenCodeGo {
				return p.Tokens, true
			}
		}
		return 0, false
	}
	for _, c := range res.Clis {
		if c.Cli == cli {
			return c.Total, true
		}
	}
	return 0, false
}
