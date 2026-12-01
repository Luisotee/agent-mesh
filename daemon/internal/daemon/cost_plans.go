package daemon

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// A report's tokens by subscription and by role (v1.PlanCost): where a run's spend went, for the apps' right
// sidebar. The plan is told from the CLI and the model (a Claude worker on a Go model is billed by OpenCode Go, an
// OpenCode `-free` model is the free tier); the role is the agent's, the last word of its cost kind.

const (
	planClaude       = "claude"
	planAgy          = "agy"
	planOpenCodeGo   = "opencode-go"
	planOpenCodeFree = "opencode-free"
	planOpenCode     = "opencode"
	planCopilot      = "copilot"
)

var planLabels = map[string]string{
	planClaude:       "Claude",
	planAgy:          "agy",
	planOpenCodeGo:   "OpenCode Go",
	planOpenCodeFree: "OpenCode free",
	planOpenCode:     "OpenCode",
	planCopilot:      "Copilot",
}

// planOrder is the order the plans list in at equal tokens.
var planOrder = []string{planClaude, planAgy, planOpenCodeGo, planOpenCodeFree, planOpenCode, planCopilot}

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

// roleOf is the role of a cost kind ("opencode worker" is a worker): "other" for a session outside the agents.
func roleOf(kind string) string {
	f := strings.Fields(kind)
	if len(f) == 0 {
		return "other"
	}
	switch last := f[len(f)-1]; last {
	case "root", "peer", "reviewer", "asker", "worker":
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
		row := &v1.PlanCost{Plan: plan, Label: planLabels[plan]}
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

// planPool is the usage pool whose weekly window a plan's percent is of: Claude's seven-day window, or agy's weekly
// row when there is exactly one (its tokens are not split by group, so with two the share is not told). Go and the
// free tier record no pool.
func planPool(r store.Reader, plan string) string {
	switch plan {
	case planClaude:
		return refPool
	case planAgy:
		pools, err := r.UsagePools()
		if err != nil {
			return ""
		}
		var found string
		for _, p := range pools {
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

// fillPlanPercents sets each plan's share of its weekly window: the measured pool size when there is one, else an
// estimate from the current window (the mesh's tokens since its start over the percent used).
func (d *Daemon) fillPlanPercents(ctx context.Context, rows []*v1.PlanCost) {
	r := d.store.Read(ctx)
	for _, row := range rows {
		pool := planPool(r, row.Plan)
		if pool == "" {
			continue
		}
		size, basis := d.planSize(ctx, r, pool, d.costTokens)
		if size.TokensPerPercent <= 0 {
			continue
		}
		row.Percent = float64(row.Tokens) / size.TokensPerPercent
		row.PercentBasis = basis
	}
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
	for _, c := range res.Clis {
		if c.Cli == cli {
			return c.Total, true
		}
	}
	return 0, false
}
