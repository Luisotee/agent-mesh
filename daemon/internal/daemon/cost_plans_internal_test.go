package daemon

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

func TestCostPlanAndRoleOfACall(t *testing.T) {
	goBare := map[string]bool{"deepseek-v4.1-flash": true}
	for _, c := range []struct {
		cli, model, plan string
	}{
		{"", "claude-opus-5-5", planClaude},
		{"", "deepseek-v4.1-flash", planOpenCodeGo}, // a Claude worker on a Go model: OpenCode Go bills it
		{"agy", "gemini-4-neon", planAgy},
		{"copilot", "gpt-5", planCopilot},
		{"opencode", "opencode-go/deepseek-v4.1-flash", planOpenCodeGo},
		{"opencode", "opencode/deepseek-v4.1-flash-free", planOpenCodeFree},
		{"opencode", "p/some-model-free", planOpenCodeFree},
		{"opencode", "p/m", planOpenCode},
	} {
		if got := costPlanOf(c.cli, c.model, goBare); got != c.plan {
			t.Errorf("%s %s: plan %s, want %s", c.cli, c.model, got, c.plan)
		}
	}
	for kind, want := range map[string]string{
		"root": "root", "worker": "worker", "agy reviewer": "reviewer", "opencode asker": "asker", "peer": "peer",
		"user": "other", "headless": "other", "worker (unmapped)": "other", "agy user": "other", "": "other",
	} {
		if got := roleOf(kind); got != want {
			t.Errorf("kind %q: role %s, want %s", kind, got, want)
		}
	}
}

// A report splits its tokens by plan and role, largest first, cache reads left out like total_tokens.
func TestCostReportListsPlansWithTheirRoles(t *testing.T) {
	ct := newCostTally(true)
	ct.add("s1", costCall{model: "claude-opus-5-5", input: 10, w1: 20, read: 9_999, output: 30}, "root", agentKey{run: "r", name: "lead"}, "", false, false, false, "", "", "", "")
	ct.add("s2", costCall{model: "claude-opus-5-5", input: 100, output: 100}, "worker", agentKey{run: "r", name: "w"}, "", false, false, false, "", "", "", "")
	ct.add("s2", costCall{model: "claude-opus-5-5", input: 5, output: 5}, "worker", agentKey{run: "r", name: "w"}, "", true, false, false, "", "", "", "") // a subagent's calls are the agent's
	tok := newCostTally(false)
	tok.add("s3", costCall{model: "opencode/deepseek-v4.1-flash-free", cli: "opencode", input: 1_000, output: 500}, "opencode reviewer", agentKey{run: "r", name: "rev"}, "", false, false, false, "", "", "", "")
	tok.add("s4", costCall{model: "opencode-go/deepseek-v4.1-flash", cli: "opencode", input: 40, output: 10}, "opencode worker", agentKey{run: "r", name: "ow"}, "", false, false, false, "", "", "", "")

	got := buildCostReport("run r", ct, tok, nil, 0, nil, nil).Plans
	type row struct {
		plan   string
		tokens int64
		roles  string
	}
	var rows []row
	for _, p := range got {
		roles := ""
		for _, r := range p.Roles {
			roles += r.Role + ":" + itoa(r.Tokens) + " "
		}
		rows = append(rows, row{p.Plan, p.Tokens, roles})
	}
	want := []row{
		{planOpenCodeFree, 1_500, "reviewer:1500 "},
		{planClaude, 270, "worker:210 root:60 "},
		{planOpenCodeGo, 50, "worker:50 "},
	}
	if len(rows) != len(want) {
		t.Fatalf("plans %+v", rows)
	}
	for i := range want {
		if rows[i] != want[i] {
			t.Errorf("plan %d: %+v, want %+v", i, rows[i], want[i])
		}
		if got[i].Label == "" || got[i].Percent != 0 || got[i].PercentBasis != "" {
			t.Errorf("plan %d: label %q percent %v %q (the percent comes apart)", i, got[i].Label, got[i].Percent, got[i].PercentBasis)
		}
	}
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

// A pool's percent is its measured size when there is one; else an estimate from the current window (the mesh's
// tokens since its start over the percent used), cached per reading; else none.
func TestPlanSizeIsMeasuredThenEstimatedThenNone(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/s.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	d := &Daemon{store: st, now: func() time.Time { return now }, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx := context.Background()
	reset := now.Add(48 * time.Hour)
	put := func(pool string, hoursAgo int, used float64) {
		s := store.UsageSample{Pool: pool, At: now.Add(-time.Duration(hoursAgo) * time.Hour), Used: used, Resets: reset}
		if err := st.Write(ctx, nil, "", func(tx *store.Tx) error { return tx.PutUsageSample(s, time.Minute, usageSampleKeep) }); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	tokens := func(_ context.Context, kind string, from, to time.Time) (int64, bool) {
		calls++
		if kind != "claude" || !from.Equal(reset.Add(-weeklyWindow)) || !to.Equal(now.Add(-time.Hour)) {
			t.Errorf("tokens asked for %s between %v and %v", kind, from, to)
		}
		return 4_000_000, true
	}

	put("claude:seven_day", 3, 5)
	put("claude:seven_day", 1, 8) // the latest reading: 8% used
	r := st.Read(ctx)
	sz, basis := d.planSize(ctx, r, "claude:seven_day", tokens)
	if basis != basisEstimated || sz.TokensPerPercent != 500_000 {
		t.Fatalf("estimate: %+v %q", sz, basis)
	}
	if _, basis := d.planSize(ctx, r, "claude:seven_day", tokens); basis != basisEstimated || calls != 1 {
		t.Errorf("not cached: %d scans (%q)", calls, basis)
	}

	// A measured size wins over an estimate.
	meas := `{"tokens_per_percent":250000,"points":20,"tokens":5000000}`
	if err := st.Write(ctx, nil, "", func(tx *store.Tx) error { return tx.PutMeta(poolSizeKey("claude:seven_day"), meas) }); err != nil {
		t.Fatal(err)
	}
	if sz, basis := d.planSize(ctx, st.Read(ctx), "claude:seven_day", tokens); basis != basisMeasured || sz.TokensPerPercent != 250_000 {
		t.Errorf("measured: %+v %q", sz, basis)
	}

	// Under estimateMinUsed percent used there is nothing to divide by.
	put("agy:Gemini:Weekly", 1, 1)
	if _, basis := d.planSize(ctx, st.Read(ctx), "agy:Gemini:Weekly", tokens); basis != "" {
		t.Errorf("an unused window was estimated: %q", basis)
	}
}

// Only one weekly agy pool is unambiguous: agy's tokens are not split by group.
func TestPlanPoolOfAPlan(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/s.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	put := func(pool string) {
		s := store.UsageSample{Pool: pool, At: now, Used: 1}
		if err := st.Write(ctx, nil, "", func(tx *store.Tx) error { return tx.PutUsageSample(s, time.Minute, usageSampleKeep) }); err != nil {
			t.Fatal(err)
		}
	}
	if got := planPool(st.Read(ctx), planClaude); got != refPool {
		t.Errorf("claude: %q", got)
	}
	if got := planPool(st.Read(ctx), planOpenCodeGo); got != goWeeklyPool {
		t.Errorf("go: %q", got)
	}
	for _, p := range []string{planOpenCodeFree, planCopilot} {
		if got := planPool(st.Read(ctx), p); got != "" {
			t.Errorf("%s has no pool, got %q", p, got)
		}
	}
	put("agy:Gemini:Weekly Limit Remaining")
	put("agy:Gemini:Five Hour")
	if got := planPool(st.Read(ctx), planAgy); got != "agy:Gemini:Weekly Limit Remaining" {
		t.Errorf("one weekly agy pool: %q", got)
	}
	put("agy:Claude:Weekly Limit Remaining")
	if got := planPool(st.Read(ctx), planAgy); got != "" {
		t.Errorf("two weekly agy pools are ambiguous, got %q", got)
	}
}
