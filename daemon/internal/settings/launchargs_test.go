package settings

import (
	"slices"
	"strings"
	"testing"
)

func TestCheckLaunchArgsRefusesTheFlagsTheMeshOwns(t *testing.T) {
	for kind, flags := range ownedLaunchFlags {
		for _, f := range flags {
			if err := CheckLaunchArgs(kind, []string{f}); err == nil || !strings.Contains(err.Error(), "set by the mesh") {
				t.Errorf("%s %s: %v", kind, f, err)
			}
			if err := CheckLaunchArgs(kind, []string{"--x", f + "=v"}); err == nil && strings.HasPrefix(f, "--") {
				t.Errorf("%s %s=v was taken", kind, f)
			}
		}
	}
	for _, c := range []struct {
		kind string
		args []string
	}{
		{"claude", []string{"--chrome", "--add-dir", "/a b"}},
		{"claude", []string{"--add-dir=/x"}},
		{"agy", []string{"--sandbox"}},
		{"opencode", []string{"--print-logs"}},
		{"copilot", []string{"--add-dir", "/x"}},
		{"unknown", []string{"--model"}},
		{"claude", nil},
	} {
		if err := CheckLaunchArgs(c.kind, c.args); err != nil {
			t.Errorf("%s %v: %v", c.kind, c.args, err)
		}
	}
	// A short flag with its value joined to it is the owned flag too.
	if err := CheckLaunchArgs("opencode", []string{"-mfoo"}); err == nil {
		t.Error("-mfoo was taken")
	}
	if err := CheckLaunchArgs("claude", []string{"-pfoo"}); err == nil {
		t.Error("-pfoo was taken")
	}
	for name, args := range map[string][]string{"empty": {" "}, "control": {"a\nb"}, "long": {strings.Repeat("x", 1025)}, "many": make([]string, 33)} {
		if name == "many" {
			for i := range args {
				args[i] = "--x"
			}
		}
		if err := CheckLaunchArgs("claude", args); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
}

func TestSplitLaunchArgsKeepsQuotedWordsWhole(t *testing.T) {
	got, err := SplitLaunchArgs(`--chrome --add-dir "/a b" 'c d'  ""`)
	if err != nil || !slices.Equal(got, []string{"--chrome", "--add-dir", "/a b", "c d", ""}) {
		t.Errorf("%q %v", got, err)
	}
	if _, err := SplitLaunchArgs(`--x "open`); err == nil {
		t.Errorf("an unclosed quote was taken")
	}
}

func TestLaunchProjectsAndGroupsLeavesValidate(t *testing.T) {
	ok := map[string]any{"/r": map[string]any{"claude": []any{"--chrome"}}}
	if err := checkLaunchProjects(ok); err != nil {
		t.Error(err)
	}
	for name, v := range map[string]any{
		"not an object": []any{},
		"bad kind":      map[string]any{"/r": map[string]any{"vim": []any{"--x"}}},
		"owned":         map[string]any{"/r": map[string]any{"claude": []any{"--model", "x"}}},
		"not a list":    map[string]any{"/r": map[string]any{"claude": "--chrome"}},
	} {
		if err := checkLaunchProjects(v); err == nil {
			t.Errorf("launch.projects took %s", name)
		}
	}
	if err := checkProjectGroups(map[string]any{"shop": []any{"/a", "/b"}}); err != nil {
		t.Error(err)
	}
	for name, v := range map[string]any{
		"one repo":  map[string]any{"shop": []any{"/a"}},
		"a slash":   map[string]any{"a/b": []any{"/a", "/b"}},
		"not a map": []any{},
	} {
		if err := checkProjectGroups(v); err == nil {
			t.Errorf("projects.groups took %s", name)
		}
	}
}
