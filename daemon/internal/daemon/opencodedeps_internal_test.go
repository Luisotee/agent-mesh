package daemon

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/testutil/shortdir"
)

func depsDaemon(t *testing.T) *Daemon {
	t.Helper()
	return &Daemon{paths: Paths{Dir: shortdir.New(t)}, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// finishedInstall writes what OpenCode leaves in an agent's config folder when its plugin install is done.
func finishedInstall(t *testing.T, d *Daemon, id, version string) {
	t.Helper()
	cfg := d.openCodeConfig(&v1.Agent{Id: id})
	pkg := filepath.Join(cfg, "node_modules", "@opencode-ai", "plugin")
	if err := os.MkdirAll(pkg, 0o700); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{
		filepath.Join(pkg, "package.json"):         `{"version":"` + version + `"}`,
		filepath.Join(pkg, "index.js"):             "export {}",
		filepath.Join(cfg, "package.json"):         `{"dependencies":{}}`,
		filepath.Join(cfg, "package-lock.json"):    "{}",
		filepath.Join(cfg, "node_modules", "x.js"): version,
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAnAgentIsInstallingUntilOpenCodeWritesItsPackageJSON(t *testing.T) {
	t.Parallel()
	d := depsDaemon(t)
	a := &v1.Agent{Id: "a1"}
	if d.openCodeInstalling(a) {
		t.Error("an agent with no config folder of its own (opencode.lean off) is held for an install")
	}
	cfg := d.openCodeConfig(a)
	os.MkdirAll(cfg, 0o700)
	if !d.openCodeInstalling(a) {
		t.Error("a folder with no install is not installing")
	}
	finishedInstall(t, d, "a1", "1.19.6")
	if d.openCodeInstalling(a) {
		t.Error("a finished install is still waited for")
	}
}

func TestAFinishedInstallSeedsTheNextAgentAndOneVersionIsKept(t *testing.T) {
	t.Parallel()
	d := depsDaemon(t)
	finishedInstall(t, d, "a1", "1.19.6")
	d.keepOpenCodeDeps(&v1.Agent{Id: "a1"})
	if v := pluginVersion(d.openCodeTemplate()); v != "1.19.6" {
		t.Fatalf("the kept template is version %q", v)
	}
	b := d.openCodeConfig(&v1.Agent{Id: "a2"})
	os.MkdirAll(b, 0o700)
	d.seedOpenCodeDeps(b)
	if d.openCodeInstalling(&v1.Agent{Id: "a2"}) || pluginVersion(b) != "1.19.6" {
		t.Error("the second agent was not seeded with the install")
	}
	// The copy is the agent's own: a change in it never reaches the template.
	os.WriteFile(filepath.Join(b, "node_modules", "x.js"), []byte("changed"), 0o600)
	if got, _ := os.ReadFile(filepath.Join(d.openCodeTemplate(), "node_modules", "x.js")); string(got) != "1.19.6" {
		t.Errorf("a seeded agent's write reached the template: %q", got)
	}
	// A newer plugin replaces the template; nothing of the old one stays.
	finishedInstall(t, d, "a3", "1.20.0")
	d.keepOpenCodeDeps(&v1.Agent{Id: "a3"})
	if v := pluginVersion(d.openCodeTemplate()); v != "1.20.0" {
		t.Errorf("the template stayed at %q", v)
	}
	left, _ := os.ReadDir(filepath.Dir(d.openCodeTemplate()))
	if len(left) != 1 {
		t.Errorf("the deps folder holds %d entries, want only the template", len(left))
	}
}

func TestTwoAgentsKeepingTheirInstallsTogetherLeaveOneIntactTemplate(t *testing.T) {
	t.Parallel()
	d := depsDaemon(t)
	var wg sync.WaitGroup
	for _, id := range []string{"a1", "a2", "a3", "a4"} {
		finishedInstall(t, d, id, "1.19.6")
		wg.Add(1)
		go func() { defer wg.Done(); d.keepOpenCodeDeps(&v1.Agent{Id: id}) }()
	}
	wg.Wait()
	if v := pluginVersion(d.openCodeTemplate()); v != "1.19.6" {
		t.Errorf("the template is version %q", v)
	}
	left, _ := os.ReadDir(filepath.Dir(d.openCodeTemplate()))
	if len(left) != 1 {
		t.Errorf("the deps folder holds %d entries after the race, want only the template", len(left))
	}
	if _, err := os.Stat(filepath.Join(d.openCodeTemplate(), "package.json")); err != nil {
		t.Errorf("the template lacks its package.json: %v", err)
	}
}

func TestASeedThatCannotBeCopiedLeavesNoHalfInstall(t *testing.T) {
	t.Parallel()
	d := depsDaemon(t)
	b := d.openCodeConfig(&v1.Agent{Id: "a2"})
	os.MkdirAll(b, 0o700)
	// A template whose node_modules is unreadable-as-source: a dangling name that cp cannot copy.
	finishedInstall(t, d, "a1", "1.19.6")
	d.keepOpenCodeDeps(&v1.Agent{Id: "a1"})
	os.Chmod(filepath.Join(d.openCodeTemplate(), "node_modules"), 0)
	t.Cleanup(func() { os.Chmod(filepath.Join(d.openCodeTemplate(), "node_modules"), 0o700) })
	if os.Getuid() == 0 {
		t.Skip("root reads a mode-0 folder")
	}
	d.seedOpenCodeDeps(b)
	if _, err := os.Stat(filepath.Join(b, "node_modules")); err == nil {
		t.Error("a failed copy left a node_modules for OpenCode to trust")
	}
}
