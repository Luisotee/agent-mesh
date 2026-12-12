package daemon

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Every plan row carries its tokens and how far they can be trusted: agy's are an estimate, the rest are the CLI's own.
func TestPlanRowsSayHowTheirTokensAreKnown(t *testing.T) {
	ct := &costTally{plans: map[planRoleKey]int64{
		{planClaude, "root"}: 10, {planAgy, "worker"}: 20, {planOpenCodeGo, "worker"}: 30, {planOpenCodeFree, "worker"}: 40,
	}}
	for _, row := range planRows(ct) {
		want := basisMeasured
		if row.Plan == planAgy {
			want = basisEstimated
		}
		if row.TokensBasis != want || row.TokensNote == "" {
			t.Errorf("%s: tokens %q, note %q (want %q and a note)", row.Plan, row.TokensBasis, row.TokensNote, want)
		}
	}
}

// A Go model runs under OpenCode or under Claude Code, so Go's token note names neither alone.
func TestGoTokensNoteSaysEitherCLICountedThem(t *testing.T) {
	ct := &costTally{plans: map[planRoleKey]int64{{planOpenCodeGo, "worker"}: 30}}
	rows := planRows(ct)
	if len(rows) != 1 || !strings.Contains(rows[0].TokensNote, "Claude Code") || !strings.Contains(rows[0].TokensNote, "OpenCode") {
		t.Errorf("Go tokens note: %+v", rows)
	}
}

// Go's weekly and five-hour windows are pools of their own, sized from their meter readings against the Go tokens the report counts.
func TestGoWeeklyPoolIsSizedFromItsReadingsAndTheGoPlanTokens(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/s.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	d := &Daemon{store: st, now: func() time.Time { return now }, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx := context.Background()
	reset := now.Add(72 * time.Hour)
	// A live reading is kept for the weekly and five-hour windows (and a window with no reset time is not).
	d.recordGoUsage(ctx, goMeter{FetchedAt: now.Add(-time.Hour), Windows: []goWindow{
		{Key: "rolling", Percent: 50, ResetsAt: reset}, {Key: "weekly", Percent: 10, ResetsAt: reset}, {Key: "monthly", Percent: 3},
	}})
	pools, err := st.Read(ctx).UsagePools()
	if err != nil || len(pools) != 2 || pools[0] != goRollingPool || pools[1] != goWeeklyPool {
		t.Fatalf("pools %v (%v): the rolling and weekly windows are kept", pools, err)
	}
	if got := planPool(st.Read(ctx), planOpenCodeGo); got != goWeeklyPool {
		t.Errorf("the Go plan's pool is %q", got)
	}
	if got := planPool(st.Read(ctx), planOpenCodeFree); got != "" {
		t.Errorf("the free tier has a pool: %q", got)
	}
	tokens := func(_ context.Context, kind string, from, to time.Time) (int64, bool) {
		if kind != planOpenCodeGo || !from.Equal(reset.Add(-weeklyWindow)) {
			t.Errorf("tokens asked for %s from %v", kind, from)
		}
		return 2_000_000, true
	}
	sz, basis := d.planSize(ctx, st.Read(ctx), goWeeklyPool, tokens)
	if basis != basisEstimated || sz.TokensPerPercent != 200_000 {
		t.Fatalf("Go size %+v %q", sz, basis)
	}
}

// The Go plan's tokens come from the report's plans (a Claude worker on a Go model counts there), the others from the CLI rows.
func TestCostTokensOfAGoPoolReadsThePlanRows(t *testing.T) {
	res := &v1.GetCostResponse{
		Clis:  []*v1.CliCost{{Cli: "opencode", Total: 5}, {Cli: "claude", Total: 100}},
		Plans: []*v1.PlanCost{{Plan: planClaude, Tokens: 70}, {Plan: planOpenCodeGo, Tokens: 30}},
	}
	if n, ok := costTokensOf(res, planOpenCodeGo); !ok || n != 30 {
		t.Errorf("go: %d %v", n, ok)
	}
	if n, ok := costTokensOf(res, "claude"); !ok || n != 100 {
		t.Errorf("claude: %d %v", n, ok)
	}
	if _, ok := costTokensOf(&v1.GetCostResponse{}, planOpenCodeGo); ok {
		t.Error("a report with no Go tokens answered")
	}
}

// Each note says how the share was worked out, or why there is none, in words a tooltip can show.
func TestPlanPercentNotes(t *testing.T) {
	est := sizeNote("Claude", poolSize{TokensPerPercent: 500_000, Points: 8, Tokens: 4_000_000}, basisEstimated)
	for _, want := range []string{"Estimated", "8%", "4.0M", "500k", "outside the mesh"} {
		if !strings.Contains(est, want) {
			t.Errorf("estimate note %q lacks %q", est, want)
		}
	}
	if m := sizeNote("Claude", poolSize{TokensPerPercent: 250_000, Points: 20, Tokens: 5_000_000}, basisMeasured); !strings.HasPrefix(m, "Measured") {
		t.Errorf("measured note %q", m)
	}
	for _, plan := range []string{planOpenCodeFree, planAgy, planCopilot, planOpenCode} {
		if noPoolNote(plan) == "" {
			t.Errorf("no note for %s without a pool", plan)
		}
	}
	if !strings.Contains(noPoolNote(planOpenCodeFree), "no usage meter") || !strings.Contains(noSizeNote(planOpenCodeGo), "Not known yet") {
		t.Error("the free tier's and Go's notes lost their reason")
	}
}
