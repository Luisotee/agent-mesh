package daemon

import (
	"reflect"
	"testing"
)

func TestModeTier(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ mode, tier, want string }{
		{"budget", "strong", "mid"}, {"budget", "mid", "mid"}, {"budget", "light", "light"},
		{"standard", "light", "light"}, {"standard", "mid", "mid"}, {"standard", "strong", "strong"},
		{"balanced", "strong", "strong"}, {"quality", "light", "light"}, {"", "light", "light"},
	} {
		if got := modeTier(c.mode, c.tier); got != c.want {
			t.Errorf("modeTier(%s, %s) = %s, want %s", c.mode, c.tier, got, c.want)
		}
	}
}

func TestModeSlot(t *testing.T) {
	t.Parallel()
	in := []string{"claude", "agy", "opencode:deepseek-v4-flash"}
	for mode, want := range map[string][]string{
		"budget":   {"agy", "opencode:deepseek-v4-flash", "claude"},
		"standard": in,
		"balanced": in,
	} {
		if got := modeSlot(mode, append([]string(nil), in...)); !reflect.DeepEqual(got, want) {
			t.Errorf("modeSlot(%s) = %v, want %v", mode, got, want)
		}
	}
	if got := modeSlot("budget", []string{"agy", "opencode"}); !reflect.DeepEqual(got, []string{"agy", "opencode"}) {
		t.Errorf("no Claude: %v", got)
	}
	// The author's CLI last still wins in budget mode (the mode put Claude last already).
	if got := authorLast(modeSlot("budget", []string{"agy", "claude"}), reviewerAuthor{Kind: "claude"}); !reflect.DeepEqual(got, []string{"agy", "claude"}) {
		t.Errorf("a Claude author in budget mode: %v", got)
	}
}

func TestBudgetKinds(t *testing.T) {
	t.Parallel()
	all := []string{"claude", "agy", "opencode", "copilot"}
	if got := budgetKinds("asker", all); !reflect.DeepEqual(got, []string{"opencode", "claude", "agy", "copilot"}) {
		t.Errorf("asker: %v", got)
	}
	if got := budgetKinds("understand", all); !reflect.DeepEqual(got, []string{"agy", "claude", "opencode", "copilot"}) {
		t.Errorf("understand: %v", got)
	}
}

func TestPaceLean(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		used, elapsed float64
		want          string
	}{
		{60, 30, "ahead"}, {20, 0, ""}, {29, 5, ""}, {40, 30, ""}, {20, 80, "under"}, {50, 80, ""}, {10, 40, ""},
	} {
		if got := paceLean(c.used, c.elapsed); got != c.want {
			t.Errorf("paceLean(%v, %v) = %q, want %q", c.used, c.elapsed, got, c.want)
		}
	}
}
