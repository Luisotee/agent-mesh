package daemon

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Luisotee/agent-mesh/daemon/internal/testutil/shortdir"
)

func writePlugin(t *testing.T, dir, name string, content []string, withClaude bool) {
	t.Helper()
	manifest := `{"name":"` + name + `","description":"` + name + ` plugin","api":1,"kind":"declarative","content":["` +
		joinQuoted(content) + `"]}`
	writeFile(t, filepath.Join(dir, "plugin.json"), manifest)
	if withClaude {
		writeFile(t, filepath.Join(dir, ".claude-plugin", "plugin.json"), `{"name":"`+name+`"}`)
	}
	for _, c := range content {
		switch c {
		case "skills":
			writeFile(t, filepath.Join(dir, "skills", "one", "SKILL.md"), "---\nname: one\n---\n")
		case "profiles":
			writeFile(t, filepath.Join(dir, "profiles", "one.md"), "---\nname: one\n---\n")
		default:
			writeFile(t, filepath.Join(dir, c, ".keep"), "")
		}
	}
}

func joinQuoted(xs []string) string {
	out := ""
	for i, x := range xs {
		if i > 0 {
			out += `","`
		}
		out += x
	}
	return out
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func pluginState(t *testing.T) (state, share string) {
	t.Helper()
	for _, dir := range []*string{&state, &share} {
		p, err := shortdir.Make("plg-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(p) })
		*dir = p
	}
	return state, share
}

func newPluginDaemon(t *testing.T, state, share string) *Daemon {
	t.Helper()
	d, err := New(Config{StateDir: state, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Agents: AgentConfig{Share: share}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.close)
	return d
}

func TestPluginsLoadTheBuiltinBundledAndInstalledFolders(t *testing.T) {
	t.Parallel()
	state, share := pluginState(t)
	writePlugin(t, share, "agent-mesh", []string{"skills"}, true)
	writePlugin(t, filepath.Join(share, "plugins", "make-concise"), "make-concise", []string{"skills"}, true)
	// A name that sorts before the share's: the list keeps the daemon's order, not an alphabetical one.
	writePlugin(t, filepath.Join(state, "plugins", "aaa"), "aaa", []string{"skills", "profiles"}, true)
	d := newPluginDaemon(t, state, share)

	ps := d.plugins()
	var names []string
	for _, p := range ps {
		if p.Err != "" {
			t.Errorf("%s: %s", p.Name, p.Err)
		}
		names = append(names, p.Name)
	}
	if want := []string{"agent-mesh", "make-concise", "aaa"}; !slices.Equal(names, want) {
		t.Errorf("plugins %v, want %v", names, want)
	}
	if got := d.pluginDirs(true); len(got) != 3 {
		t.Errorf("plugin dirs %v", got)
	} else if got[0] != share {
		t.Errorf("the share is not first in %v", got)
	}
	if got := d.pluginProfileDirs(); len(got) != 1 || got[0] != filepath.Join(state, "plugins", "aaa", "profiles") {
		t.Errorf("profile dirs %v", got)
	}
}

func TestAPluginWithoutTheClaudeManifestIsNotLoadedByACLI(t *testing.T) {
	t.Parallel()
	state, share := pluginState(t)
	writePlugin(t, share, "agent-mesh", []string{"skills"}, true)
	writePlugin(t, filepath.Join(state, "plugins", "profile-only"), "profile-only", []string{"profiles"}, false)
	d := newPluginDaemon(t, state, share)
	if got := d.pluginDirs(true); len(got) != 1 || got[0] != share {
		t.Errorf("plugin dirs %v", got)
	}
	if got := d.pluginProfileDirs(); len(got) != 1 {
		t.Errorf("profile dirs %v", got)
	}
}

func TestASameNamedLaterPluginIsIgnoredAndTheWinnerSaysSo(t *testing.T) {
	t.Parallel()
	state, share := pluginState(t)
	writePlugin(t, share, "agent-mesh", []string{"skills"}, true)
	writePlugin(t, filepath.Join(state, "plugins", "agent-mesh"), "agent-mesh", []string{"skills"}, true)
	d := newPluginDaemon(t, state, share)
	ps := d.plugins()
	if len(ps) != 1 || ps[0].Name != "agent-mesh" {
		t.Fatalf("plugins %+v", ps)
	}
	if len(ps[0].Warnings) == 0 {
		t.Errorf("the winner does not say the other was ignored: %+v", ps[0].Warnings)
	}
}

func TestABrokenFolderLosingTheNameKeepsItsErrorOnTheWinner(t *testing.T) {
	t.Parallel()
	state, share := pluginState(t)
	writePlugin(t, share, "agent-mesh", []string{"skills"}, true)
	writeFile(t, filepath.Join(state, "plugins", "agent-mesh", "plugin.json"), `{"name":"agent-mesh"}`)
	d := newPluginDaemon(t, state, share)
	ps := d.plugins()
	if len(ps) != 1 || ps[0].Name != "agent-mesh" {
		t.Fatalf("plugins %+v", ps)
	}
	if !strings.Contains(strings.Join(ps[0].Warnings, "\n"), "description is required") {
		t.Errorf("the ignored folder's parse error is lost: %+v", ps[0].Warnings)
	}
}

func TestABrokenPluginIsListedWithItsErrorAndNotLoaded(t *testing.T) {
	t.Parallel()
	state, share := pluginState(t)
	writePlugin(t, share, "agent-mesh", []string{"skills"}, true)
	writeFile(t, filepath.Join(state, "plugins", "broken", "plugin.json"), `{"name":"broken"}`)
	d := newPluginDaemon(t, state, share)
	ps := d.plugins()
	if len(ps) != 2 {
		t.Fatalf("plugins %+v", ps)
	}
	if ps[1].Name != "broken" || ps[1].Err == "" {
		t.Errorf("the broken plugin: %+v", ps[1])
	}
	if got := d.pluginDirs(true); len(got) != 1 {
		t.Errorf("plugin dirs %v", got)
	}
}
