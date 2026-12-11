package settings

import (
	"strings"
	"testing"
)

func TestTheDefaultTableIsValid(t *testing.T) {
	s := Default() // panics on a default that fails its own rule, a duplicate key or a missing summary
	for _, key := range []string{"tiers.claude.mid.model", "tiers.claude.top.effort", "tiers.agy.strong.model",
		"tiers.opencode.mid.note", "review.rounds.large", "review.reviewers.small", "quota_stop", "idle_retire",
		"skip_permissions", "min_free_mb", "memory_pressure_max", "worker_cpus", "worker_memory_high", "caps.agents"} {
		if _, ok := s.Lookup(key); !ok {
			t.Errorf("no setting %s", key)
		}
	}
	// Only Claude has a top tier.
	if got := s.Keys("tiers.agy.top"); len(got) != 0 {
		t.Errorf("agy top tier: %v", got)
	}
	if got := s.Keys("tiers.claude.mid."); len(got) != 5 {
		t.Errorf("a tier has model, effort, exec_effort, review_effort and note: %v", got)
	}
	if l, _ := s.Lookup("caps.agents"); l.Type != IntOrAuto || l.Default != "auto" {
		t.Errorf("the agent cap = %+v, want int_or_auto defaulting to auto", l)
	}
	if l, _ := s.Lookup("caps.working"); l.Type != IntOrAuto || l.Default != "auto" {
		t.Errorf("the working cap = %+v, want int_or_auto defaulting to auto", l)
	}
	if l, _ := s.Lookup("worker_cpus"); l.Type != Percent || l.Default != 25.0 {
		t.Errorf("worker_cpus = %+v", l)
	}
	if l, _ := s.Lookup("worker_memory_high"); l.Type != Int || l.Default != 0.0 {
		t.Errorf("worker_memory_high = %+v", l)
	}
}

func TestTheProfilesLeaf(t *testing.T) {
	s := Default()
	l, ok := s.Lookup("profiles")
	if !ok || l.Type != JSON || l.Validate == nil {
		t.Fatalf("profiles = %+v", l)
	}
	for _, ok := range []map[string]any{
		{},
		{"frontend": map[string]any{"note": "ui", "kind": "claude", "tier": "mid"}},
		{"frontend": map[string]any{"note": "ui", "kind": "claude", "tier": "mid", "colour": "red"}}, // unknown key: a warning
	} {
		if _, err := Check(l, ok); err != nil {
			t.Errorf("%v: %v", ok, err)
		}
	}
	for name, bad := range map[string]map[string]any{
		"a bad kind":      {"frontend": map[string]any{"note": "ui", "kind": "codex", "tier": "mid"}},
		"no note":         {"frontend": map[string]any{"kind": "claude", "tier": "mid"}},
		"a built-in name": {"claude-mid": map[string]any{"note": "ui", "kind": "claude", "tier": "mid"}},
		"not an object":   {"frontend": "nope"},
	} {
		if _, err := Check(l, bad); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestTheAppRowsAreInTheTable(t *testing.T) {
	s := Default()
	got := s.Keys("app.")
	want := []string{"app.chat_keys.interrupt", "app.chat_keys.recall", "app.dock.new_agents", "app.keys.chat_toggle", "app.keys.composer", "app.keys.dock", "app.keys.find", "app.keys.palette", "app.keys.panel", "app.keys.rename", "app.keys.search", "app.keys.settings", "app.keys.sidebar", "app.keys.sidebar_next", "app.keys.sidebar_prev", "app.keys.tab_1", "app.keys.tab_2", "app.keys.tab_3", "app.keys.tab_4", "app.keys.tab_5", "app.keys.tab_6", "app.keys.tab_7", "app.keys.tab_8", "app.keys.tab_close", "app.keys.tab_last", "app.keys.tab_new", "app.keys.tab_next", "app.keys.tab_next_page", "app.keys.tab_prev", "app.keys.tab_prev_page", "app.keys.tab_reopen", "app.keys.waiting_next", "app.notify.enabled", "app.notify.events", "app.notify.sound", "app.open_views", "app.theme", "app.tray.close_to_tray"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("app rows %v, want %v", got, want)
	}
	if l, _ := s.Lookup("app.tray.close_to_tray"); l.Default != false {
		t.Errorf("close to tray defaults to %v: a desktop without a tray would strand the window", l.Default)
	}
	if l, _ := s.Lookup("app.theme"); l.Default != "Dracula" {
		t.Errorf("the theme defaults to %v, want Dracula", l.Default)
	}
	l, _ := s.Lookup("app.notify.events")
	if _, err := Check(l, []any{"plan", "failed"}); err != nil {
		t.Error(err)
	}
	if _, err := Check(l, []any{"limited", "error"}); err != nil {
		t.Error(err)
	}
	// An agent in error notifies out of the box; one at its usage limit (the daemon usually moves it on) doesn't.
	def := strings.Join(DefaultNotifyEvents, ",")
	if !strings.Contains(","+def+",", ",error,") || strings.Contains(","+def+",", ",limited,") {
		t.Errorf("default notify events %v", DefaultNotifyEvents)
	}
	if _, err := Check(l, []any{"claude"}); err == nil {
		t.Error("an event outside the choices was accepted")
	}
}

func TestACheckNamesItsRule(t *testing.T) {
	leaf := func(ty Type) Leaf { return Leaf{Key: "k", Type: ty} }
	list := func(xs ...any) []any { return xs }
	cases := []struct {
		ty   Type
		ok   []any
		bad  []any
		rule string
	}{
		{String, []any{"x"}, []any{"", 1.0, nil, list("x")}, "a non-empty string"},
		{Strings, []any{list(), list("a", "b")}, []any{"a", list(""), list(1.0), nil}, "a list of non-empty strings"},
		{Int, []any{0.0, 7.0}, []any{-1.0, 1.5, "3", true, nil}, "a whole number, 0 or more"},
		{Percent, []any{0.0, 100.0}, []any{101.0, -1.0, 0.5}, "a whole number 0 to 100"},
		{Bool, []any{true, false}, []any{"true", 1.0, nil}, "true or false"},
		{Seconds, []any{0.0, 2.5, 300.0, 1e9}, []any{-1.0, "5", nil, 1e300, 1e9 + 1}, "a finite number of seconds"},
		{Effort, []any{"low", "max"}, []any{"ultra", "", 1.0}, "one of low, medium, high, xhigh, max"},
		{Chain, []any{list("sonnet"), list("a", "b")}, []any{list(), "sonnet", list("a", 2.0)}, "a non-empty list of model names"},
		{Kinds, []any{list(), list("claude", "agy")}, []any{list("gpt"), "claude"}, "a list of claude, agy, copilot, opencode"},
		{Slots, []any{list(list("claude")), list(), list(list("opencode:opencode/hy4-flash-free", "claude"))}, []any{list(list()), list("claude"), list(list("nope")), list(list("opencode:")), list(list("nope:x")), list(list("opencode: x"))}, "a list of slots"},
		{MBOrAuto, []any{"auto", 0.0, 2048.0}, []any{"fast", -5.0, 1.5, true}, `"auto" or a whole number of MB`},
		{IntOrAuto, []any{"auto", 0.0, 16.0}, []any{"fast", -5.0, 1.5, true}, `"auto" or a whole number, 0 or more`},
		{JSON, []any{nil, 1.0, "x", list(1.0), map[string]any{"a": 1.0}}, nil, ""},
	}
	for _, c := range cases {
		for _, v := range c.ok {
			if _, err := Check(leaf(c.ty), v); err != nil {
				t.Errorf("%s: %v refused: %v", c.ty, v, err)
			}
		}
		for _, v := range c.bad {
			_, err := Check(leaf(c.ty), v)
			if err == nil || !strings.Contains(err.Error(), "k must be "+c.rule) {
				t.Errorf("%s: %v gave %v, want an error naming %q", c.ty, v, err, c.rule)
			}
		}
	}
}

func TestAKindsLeafTakesItsOwnChoices(t *testing.T) {
	l := Leaf{Key: "k", Type: Kinds, Choices: []string{"a", "b"}}
	if _, err := Check(l, []any{"a"}); err != nil {
		t.Error(err)
	}
	if _, err := Check(l, []any{"claude"}); err == nil || !strings.Contains(err.Error(), "a list of a, b") {
		t.Errorf("a kind outside the choices: %v", err)
	}
}

func TestAStringLeafWithChoicesTakesOnlyThem(t *testing.T) {
	l, _ := Default().Lookup("app.dock.new_agents")
	for _, v := range []string{"dock", "badge", "tab", "none"} {
		if _, err := Check(l, v); err != nil {
			t.Errorf("%q refused: %v", v, err)
		}
	}
	if _, err := Check(l, "popup"); err == nil || !strings.Contains(err.Error(), "one of dock, badge, tab, none") {
		t.Errorf("a string outside the choices: %v", err)
	}
	// The other string with choices keeps working, and is checked now too.
	mcp, _ := Default().Lookup("claude.mcp")
	if _, err := Check(mcp, "inherit"); err != nil {
		t.Error(err)
	}
	if _, err := Check(mcp, "everything"); err == nil {
		t.Error("claude.mcp took a value outside its choices")
	}
}

func TestAChatKeyIsANamedKeyAloneOrAChord(t *testing.T) {
	for _, ok := range []string{"Escape", "ArrowUp", "Mod+Shift+P", "F5", "Alt+ArrowUp"} {
		if !ValidChatKey(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	// A bare letter would fire while typing in the composer.
	for _, bad := range []string{"P", "Shift+P", "k", "Nope", "Mod+", "Space", "Enter", "Backspace", "Delete", "Tab", "Home", "ArrowLeft"} {
		if ValidChatKey(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
	l := Leaf{Key: "k", Type: ChatKey}
	for _, v := range []any{"", "Escape"} {
		if _, err := Check(l, v); err != nil {
			t.Errorf("%q: %v", v, err)
		}
	}
	if _, err := Check(l, "a"); err == nil {
		t.Error("a bare letter accepted")
	}
}

func TestAShortcutIsAKeyChord(t *testing.T) {
	for _, ok := range []string{"Mod+Shift+P", "Mod+,", "Ctrl+Tab", "Ctrl+Shift+Tab", "Alt+ArrowLeft", "F5", "Shift+F12", "Mod+Plus", "Mod+1", "Mod+/", "Meta+k", "Ctrl+Alt+Delete", "Ctrl+Space"} {
		if !ValidShortcut(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"P", "Shift+P", "Mod+", "+P", "Mod+Mod+P", "Cmd+P", "mod+P", "Mod+Shift", "Mod+PP", "Mod++", "Mod+ ", "F25", "F0", "F01", "Mod+Shift+Nope", "Mod+Shift+P+Q", "Tab"} {
		if ValidShortcut(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
	l := Leaf{Key: "k", Type: Shortcut}
	if _, err := Check(l, ""); err != nil {
		t.Errorf("an unbound shortcut: %v", err)
	}
	for _, v := range []any{"Shift+P", 1.0, nil, true, []any{"Mod+P"}} {
		if _, err := Check(l, v); err == nil || !strings.Contains(err.Error(), "k must be a key chord such as Mod+Shift+P") {
			t.Errorf("%v gave %v", v, err)
		}
	}
	// The defaults don't clash with each other.
	seen := map[string]string{}
	for _, k := range Default().Keys("app.keys.") {
		l, _ := Default().Lookup(k)
		if other, dup := seen[l.Default.(string)]; dup {
			t.Errorf("%s and %s share %s", k, other, l.Default)
		}
		seen[l.Default.(string)] = k
	}
}

func TestASchemaRefusesABadTable(t *testing.T) {
	ok := Leaf{Key: "a", Type: Bool, Default: true, Summary: "s", Label: "A", Group: GroupAgents}
	for name, ls := range map[string][]Leaf{
		"duplicate":         {ok, ok},
		"no summary":        {{Key: "a", Type: Bool, Default: true}},
		"default fails":     {{Key: "a", Type: Percent, Default: 200.0, Summary: "s", Label: "A", Group: GroupAgents}},
		"unknown type":      {{Key: "a", Type: "nope", Default: true, Summary: "s", Label: "A", Group: GroupAgents}},
		"key with a space":  {{Key: "a b", Type: Bool, Default: true, Summary: "s", Label: "A", Group: GroupAgents}},
		"no label":          {{Key: "a", Type: Bool, Default: true, Summary: "s", Group: GroupAgents}},
		"lower-case label":  {{Key: "a", Type: Bool, Default: true, Summary: "s", Label: "retire idle agents", Group: GroupAgents}},
		"label with a stop": {{Key: "a", Type: Bool, Default: true, Summary: "s", Label: "Retire idle agents.", Group: GroupAgents}},
		"no group":          {{Key: "a", Type: Bool, Default: true, Summary: "s", Label: "A"}},
		"unknown group":     {{Key: "a", Type: Bool, Default: true, Summary: "s", Label: "A", Group: "Misc"}},
		"empty key":         {{Key: "", Type: Bool, Default: true, Summary: "s", Label: "A", Group: GroupAgents}},
	} {
		if _, err := NewSchema(ls); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestEveryLeafHasALabelAndAGroupAndTheScreenHasEachGroup(t *testing.T) {
	s := Default()
	used := map[string]int{}
	labels := map[string]string{}
	for _, k := range s.Keys("") {
		l, _ := s.Lookup(k)
		used[l.Group]++
		if other, dup := labels[l.Label]; dup {
			t.Errorf("%s and %s are both labelled %q", k, other, l.Label)
		}
		labels[l.Label] = k
	}
	for _, g := range Groups {
		if used[g] == 0 {
			t.Errorf("no setting is in the group %s", g)
		}
	}
	if l, _ := s.Lookup("tiers.agy.mid.model"); l.Label != "Agy, mid tier: models" || l.Advanced {
		t.Errorf("a tier's model = %+v", l)
	}
	if l, _ := s.Lookup("tiers.claude.top.note"); !l.Advanced {
		t.Errorf("a tier's note is advanced: %+v", l)
	}
	if l, _ := s.Lookup("app.keys.tab_3"); l.Group != GroupShortcuts || l.Label != "Go to the third tab" {
		t.Errorf("a tab shortcut = %+v", l)
	}
	if l, _ := s.Lookup("app.theme"); l.Group != GroupAppearance || l.Advanced {
		t.Errorf("the theme = %+v", l)
	}
}

// The shipped routing (docs/model-routing-research.md, section 5): the pins a change of the table has to touch on purpose.
func TestTheShippedRoutingFollowsTheResearch(t *testing.T) {
	s := Default()
	def := func(key string) any {
		l, ok := s.Lookup(key)
		if !ok {
			t.Fatalf("no setting %s", key)
		}
		return l.Default
	}
	chainOf := func(key string) []string {
		var out []string
		for _, m := range def(key).([]any) {
			out = append(out, m.(string))
		}
		return out
	}
	// Free models never build: an OpenCode build tier is Go only (a host without Go has no OpenCode build model).
	for _, tier := range []string{"light", "mid", "strong"} {
		got := chainOf("tiers.opencode." + tier + ".model")
		if len(got) != 1 || got[0] != "opencode-go/deepseek-v4.1-flash" {
			t.Errorf("opencode %s chain = %v: want DeepSeek on Go only (free models are for askers and reviewers)", tier, got)
		}
	}
	allowed := def("opencode.go_models").([]any)
	if len(allowed) != len(opencodeGoAllowed) {
		t.Fatalf("opencode.go_models = %v, want the shipped DeepSeek-or-cheaper list %v", allowed, opencodeGoAllowed)
	}
	for i, m := range opencodeGoAllowed {
		if allowed[i] != m {
			t.Errorf("opencode.go_models[%d] = %v, want %s", i, allowed[i], m)
		}
	}
	for key, want := range map[string]any{
		"quota_stop.claude":                 90.0,
		"quota_stop_weekly.claude":          90.0,
		"quota_stop.agy":                    100.0, // may run out
		"quota_stop_weekly.agy":             100.0,
		"quota_stop.opencode-go":            100.0,
		"quota_stop_weekly.opencode-go":     100.0,
		"opencode.compact_at":               110000.0,
		"tiers.agy.light.effort":            "medium",
		"tiers.claude.strong.effort":        "high",
		"tiers.claude.strong.exec_effort":   "medium", // Opus executes a plan at medium
		"tiers.claude.mid.exec_effort":      "high",   // and Sonnet never at medium
		"tiers.claude.mid.review_effort":    "high",
		"tiers.claude.strong.review_effort": "medium",
		"tiers.agy.strong.review_effort":    "medium",
		"tiers.opencode.mid.review_effort":  "high",
		"tiers.claude.top.effort":           "medium",
		"tiers.claude.top.exec_effort":      "high",
		"review.effort.relay":               "high",
		"review.tier.large":                 "mid",
		"review.tier.small":                 "mid",
		"review.rounds.large":               1.0,
	} {
		if got := def(key); got != want {
			t.Errorf("%s = %v, want %v", key, got, want)
		}
	}
	if _, ok := s.Lookup("review.effort"); ok {
		t.Error("review.effort is gone: a reviewer's effort comes from its tier, or review.effort.relay in a relay")
	}
	if got := def("review.reviewers.small").([]any); len(got) != 1 {
		t.Errorf("a small PR has one reviewer slot: %v", got)
	}
	if got := def("review.reviewers.large").([]any); len(got) != 1 {
		t.Errorf("a large PR has one reviewer slot like a small one: %v", got)
	}
	for _, tier := range []string{"light", "mid", "strong"} {
		if l, _ := s.Lookup("tiers.agy." + tier + ".note"); tier == "light" && !strings.Contains(l.Default.(string), "agy's plan is small") {
			t.Errorf("agy light's note = %q", l.Default)
		}
	}
}

// A leaf whose default is empty is optional: "" is its unset state, and a leaf with a default still refuses "".
func TestAStringLeafWithAnEmptyDefaultTakesAnEmptyString(t *testing.T) {
	s, err := NewSchema(DefaultLeaves())
	if err != nil {
		t.Fatal(err)
	}
	plan, _ := s.Lookup("plans.claude")
	if _, err := Check(plan, ""); err != nil {
		t.Errorf("an empty plan: %v", err)
	}
	if _, err := Check(plan, "Max 5x"); err != nil {
		t.Errorf("a plan: %v", err)
	}
	note, _ := s.Lookup("tiers.claude.mid.note")
	if _, err := Check(note, ""); err == nil {
		t.Error("a note with a default took an empty string")
	}
	if _, ok := s.Lookup("models.strengths"); ok {
		t.Error("models.strengths is gone: per-model prose notes were removed (2026-12-11); the chains are what a pick follows")
	}
}

func TestTheClaudeAutoCompactWindow(t *testing.T) {
	l, ok := Default().Lookup("compact.claude_window")
	if !ok || l.Type != Int || l.Default != 200000.0 {
		t.Fatalf("compact.claude_window = %+v", l)
	}
	for _, v := range []float64{0, 100000, 200000, 999999} {
		if _, err := Check(l, v); err != nil {
			t.Errorf("%v: %v", v, err)
		}
	}
	for _, v := range []float64{1, 99999} {
		if _, err := Check(l, v); err == nil || !strings.Contains(err.Error(), "compact.claude_window must be 0 or at least 100000") {
			t.Errorf("%v gave %v", v, err)
		}
	}
}

func TestThePrivateFilesLeafTakesPathsAboutAndKindsOnly(t *testing.T) {
	s, err := NewSchema(DefaultLeaves())
	if err != nil {
		t.Fatal(err)
	}
	l, ok := s.Lookup("private.files")
	if !ok {
		t.Fatal("no private.files leaf")
	}
	if list, _ := l.Default.([]any); len(list) != 0 {
		t.Errorf("the generic install ships private files: %v", l.Default)
	}
	good := []any{map[string]any{"path": "~/projects/CLAUDE.md", "about": "my servers", "kinds": []any{"claude", "opencode"}}, map[string]any{"path": "/etc/x"}}
	if _, err := Check(l, good); err != nil {
		t.Errorf("a good list: %v", err)
	}
	for name, bad := range map[string]any{
		"not a list":    "~/x",
		"not an object": []any{"~/x"},
		"relative path": []any{map[string]any{"path": "x/y"}},
		"no path":       []any{map[string]any{"about": "a"}},
		"extra field":   []any{map[string]any{"path": "/x", "secret": "hunter2"}},
		"multi-line":    []any{map[string]any{"path": "/x", "about": "a\nb"}},
		"unknown kind":  []any{map[string]any{"path": "/x", "kinds": []any{"gemini"}}},
		"empty kinds":   []any{map[string]any{"path": "/x", "kinds": []any{}}},
		"home alone":    []any{map[string]any{"path": "~"}},
		"root alone":    []any{map[string]any{"path": "/"}},
		"newline path":  []any{map[string]any{"path": "/x\ny"}},
	} {
		if _, err := Check(l, bad); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if p, ok := s.Lookup("preferences.file"); !ok || p.Default != DefaultPreferencesFile {
		t.Errorf("preferences.file: %v %v", p, ok)
	}
}
