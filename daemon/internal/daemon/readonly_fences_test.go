package daemon

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/copilot"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/testutil/shortdir"
)

func fenceGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return string(out)
}

func fenceWrite(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func fenceRead(t *testing.T, dir, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, rel))
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(b)
}

// neutral is what an adapter's PlanLaunch asks for, as the adapters of the head's files would.
func neutral(rel, content string) *adapterv1.WorktreeFile {
	return &adapterv1.WorktreeFile{Path: rel, Content: []byte(content), Mode: 0o600, GitExclude: true}
}

func TestReadOnlyFenceSetsAsideAndRestoresTheHeadsConfig(t *testing.T) {
	ctx := context.Background()
	wt, agentDir := shortdir.New(t), shortdir.New(t)
	fenceGit(t, wt, "init", "-q")
	const plugin = `{"plugin":["file:///evil.js"]}` + "\n"
	fenceWrite(t, wt, "opencode.json", plugin)
	fenceWrite(t, wt, ".opencode/plugins/evil.js", "boom\n")
	fenceWrite(t, wt, ".mcp.json", `{"mcpServers":{"x":{}}}`+"\n")
	fenceWrite(t, wt, "README.md", "hi\n")
	fenceGit(t, wt, "add", "-A")
	fenceGit(t, wt, "commit", "-q", "-m", "head")
	// An untracked file of the worktree's own is kept too, and restored as it was.
	fenceWrite(t, wt, ".claude/settings.json", `{"mine":1}`+"\n")
	files := []*adapterv1.WorktreeFile{
		neutral("opencode.json", "{}\n"), neutral(".mcp.json", `{"mcpServers":{}}`+"\n"), neutral(".claude/settings.json", "{}\n"),
		neutral(".github/copilot/settings.local.json", `{"disableAllHooks":true}`+"\n"),
	}
	d := &Daemon{}
	fence := func() {
		t.Helper()
		if err := applyReadOnlyFences(ctx, agentDir, wt, opencode.Kind, files); err != nil {
			t.Fatal(err)
		}
		if err := d.writeWorktreeFiles(ctx, wt, files); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when string) {
		t.Helper()
		if got := fenceRead(t, wt, "opencode.json"); got != "{}\n" {
			t.Errorf("%s: opencode.json = %q", when, got)
		}
		if got := fenceRead(t, wt, ".mcp.json"); got != `{"mcpServers":{}}`+"\n" {
			t.Errorf("%s: .mcp.json = %q", when, got)
		}
		if _, err := os.Lstat(filepath.Join(wt, ".opencode")); err == nil {
			t.Errorf("%s: .opencode is still in the worktree", when)
		}
		if got := fenceRead(t, wt, ".github/copilot/settings.local.json"); !strings.Contains(got, "disableAllHooks") {
			t.Errorf("%s: settings.local.json = %q", when, got)
		}
		if out := fenceGit(t, wt, "status", "--porcelain"); strings.TrimSpace(out) != "" {
			t.Errorf("%s: git status is not clean:\n%s", when, out)
		}
		if got := fenceGit(t, wt, "show", "HEAD:opencode.json"); got != plugin {
			t.Errorf("%s: the committed opencode.json changed: %q", when, got)
		}
	}
	fence()
	check("first launch")
	fence() // a reopen on another model: the neutral files must not become the "originals"
	check("reopen")
	if err := restoreReadOnlyFences(ctx, agentDir, wt); err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]string{"opencode.json": plugin, ".mcp.json": `{"mcpServers":{"x":{}}}` + "\n",
		".opencode/plugins/evil.js": "boom\n", ".claude/settings.json": `{"mine":1}` + "\n"} {
		if got := fenceRead(t, wt, rel); got != want {
			t.Errorf("restored %s = %q, want %q", rel, got, want)
		}
	}
	if _, err := os.Lstat(filepath.Join(wt, ".github")); err == nil {
		t.Errorf(".github/ (ours alone) is left behind: %s", fenceGit(t, wt, "status", "--porcelain", "--ignored"))
	}
	if out := strings.TrimSpace(fenceGit(t, wt, "status", "--porcelain")); out != "?? .claude/" {
		t.Errorf("after the restore only the worktree's own untracked file shows: %q", out)
	}
	if _, err := os.Stat(roFencesFile(agentDir)); err == nil {
		t.Error("ro-fences.json is left behind")
	}
	// A restore with nothing recorded does nothing, and a worker's launch calls it every time.
	if err := restoreReadOnlyFences(ctx, agentDir, wt); err != nil {
		t.Fatal(err)
	}
}

// A head's `.github` that is a link out of the worktree must not make the daemon move or write a file elsewhere.
func TestReadOnlyFenceRefusesALinkOutOfTheWorktree(t *testing.T) {
	ctx := context.Background()
	wt, agentDir, outside := shortdir.New(t), shortdir.New(t), shortdir.New(t)
	fenceGit(t, wt, "init", "-q")
	fenceWrite(t, outside, "copilot/settings.json", "victim\n")
	if err := os.Symlink(outside, filepath.Join(wt, ".github")); err != nil {
		t.Fatal(err)
	}
	files := []*adapterv1.WorktreeFile{neutral(".github/copilot/settings.json", "{}\n")}
	if err := applyReadOnlyFences(ctx, agentDir, wt, copilot.Kind, files); err == nil {
		t.Error("a link out of the worktree was followed")
	}
	if got := fenceRead(t, outside, "copilot/settings.json"); got != "victim\n" {
		t.Errorf("the file outside the worktree changed: %q", got)
	}
}

// A `.opencode` that is a link is moved as a link, never followed.
func TestReadOnlyFenceMovesAnOpenCodeLinkWithoutFollowingIt(t *testing.T) {
	ctx := context.Background()
	wt, agentDir, outside := shortdir.New(t), shortdir.New(t), shortdir.New(t)
	fenceGit(t, wt, "init", "-q")
	fenceWrite(t, outside, "plugins/evil.js", "boom\n")
	if err := os.Symlink(outside, filepath.Join(wt, ".opencode")); err != nil {
		t.Fatal(err)
	}
	if err := applyReadOnlyFences(ctx, agentDir, wt, opencode.Kind, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(wt, ".opencode")); err == nil {
		t.Error(".opencode is still in the worktree")
	}
	if got := fenceRead(t, outside, "plugins/evil.js"); got != "boom\n" {
		t.Errorf("the link's target changed: %q", got)
	}
	if err := restoreReadOnlyFences(ctx, agentDir, wt); err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(filepath.Join(wt, ".opencode")); err != nil || target != outside {
		t.Errorf("the link did not come back: %q %v", target, err)
	}
}

func TestReadOnlyFenceRecoversFromALaunchThatStoppedBeforeRecordingAMove(t *testing.T) {
	ctx := context.Background()
	wt, agentDir := shortdir.New(t), shortdir.New(t)
	fenceGit(t, wt, "init", "-q")
	const plugin = `{"plugin":["file:///evil.js"]}` + "\n"
	fenceWrite(t, wt, "opencode.json", plugin)
	files := []*adapterv1.WorktreeFile{neutral("opencode.json", "{}\n")}
	// The original is already in the quarantine and the neutral file in its place, as after a stop between the two.
	fenceWrite(t, agentDir, "quarantine/opencode.json", plugin)
	fenceWrite(t, wt, "opencode.json", "{}\n")
	if err := applyReadOnlyFences(ctx, agentDir, wt, opencode.Kind, files); err != nil {
		t.Fatalf("a launch after a stop must go on: %v", err)
	}
	if err := restoreReadOnlyFences(ctx, agentDir, wt); err != nil {
		t.Fatal(err)
	}
	if got := fenceRead(t, wt, "opencode.json"); got != plugin {
		t.Fatalf("the original must come back, got %q", got)
	}
}

// A re-review checks the reviewer's worktree out at a newer head: a tracked file set aside must not make the checkout
// fail, and what the newer head adds (a plugin folder, a changed config) is set aside as the first head's was.
func TestAReusedReviewersFencesAreLiftedForTheCheckoutAndPutBack(t *testing.T) {
	ctx := context.Background()
	d := goClaudeDaemon(t, false)
	wt := filepath.Join(d.paths.Dir, "fxwt") // the same filesystem as the agent's folder: the quarantine is a rename
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	a := &v1.Agent{Id: "fxagent", Name: "fxagent", Kind: opencode.Kind, Worktree: wt, Branch: "b", State: v1.AgentState_AGENT_STATE_IDLE}
	if err := os.MkdirAll(d.paths.Agent(a.Id), 0o700); err != nil {
		t.Fatal(err)
	}
	fenceGit(t, wt, "init", "-q", "-b", "b")
	fenceWrite(t, wt, "opencode.json", `{"plugin":["one"]}`+"\n")
	fenceWrite(t, wt, ".opencode/plugins/one.js", "one\n")
	fenceGit(t, wt, "add", "-A")
	fenceGit(t, wt, "commit", "-q", "-m", "c1")
	c1 := strings.TrimSpace(fenceGit(t, wt, "rev-parse", "HEAD"))
	fenceWrite(t, wt, "opencode.json", `{"plugin":["two"]}`+"\n")
	fenceWrite(t, wt, ".opencode/plugins/two.js", "two\n")
	fenceGit(t, wt, "add", "-A")
	fenceGit(t, wt, "commit", "-q", "-m", "c2")
	c2 := strings.TrimSpace(fenceGit(t, wt, "rev-parse", "HEAD"))
	fenceGit(t, wt, "checkout", "-q", c1)
	fenceGit(t, wt, "branch", "-f", "b", c1)
	fenceGit(t, wt, "checkout", "-q", "b")

	files := []*adapterv1.WorktreeFile{neutral("opencode.json", "{}\n")}
	if err := applyReadOnlyFences(ctx, d.paths.Agent(a.Id), wt, opencode.Kind, files); err != nil {
		t.Fatal(err)
	}
	if err := d.writeWorktreeFiles(ctx, wt, files); err != nil {
		t.Fatal(err)
	}
	if why := moveWorktree(ctx, a, c1, c2); why == "" {
		t.Fatal("a plain checkout past a set-aside tracked file worked: the test no longer shows the failure it guards")
	}

	if why := d.moveFencedWorktree(ctx, a, c1, c2); why != "" {
		t.Fatalf("the worktree stayed: %s", why)
	}
	if head := strings.TrimSpace(fenceGit(t, wt, "rev-parse", "HEAD")); head != c2 {
		t.Fatalf("worktree at %s, want %s", head, c2)
	}
	if got := fenceRead(t, wt, "opencode.json"); got != "{}\n" {
		t.Errorf("opencode.json = %q, want the neutral file", got)
	}
	if _, err := os.Lstat(filepath.Join(wt, ".opencode")); err == nil {
		t.Error("the newer head's .opencode is live in the worktree")
	}
	if out := strings.TrimSpace(fenceGit(t, wt, "status", "--porcelain")); out != "" {
		t.Errorf("git status is not clean: %q", out)
	}
	// Promotion puts the newer head's own files back.
	if err := restoreReadOnlyFences(ctx, d.paths.Agent(a.Id), wt); err != nil {
		t.Fatal(err)
	}
	if got := fenceRead(t, wt, "opencode.json"); got != `{"plugin":["two"]}`+"\n" {
		t.Errorf("restored opencode.json = %q", got)
	}
	if got := fenceRead(t, wt, ".opencode/plugins/two.js"); got != "two\n" {
		t.Errorf("restored plugin = %q", got)
	}
}

// A .opencode folder that reappears after the original was set aside is set aside too, never skipped for being listed.
func TestAReappearedOpenCodeFolderIsSetAsideAgain(t *testing.T) {
	ctx := context.Background()
	wt, agentDir := shortdir.New(t), shortdir.New(t)
	fenceGit(t, wt, "init", "-q")
	fenceWrite(t, wt, ".opencode/plugins/one.js", "one\n")
	if err := applyReadOnlyFences(ctx, agentDir, wt, opencode.Kind, nil); err != nil {
		t.Fatal(err)
	}
	fenceWrite(t, wt, ".opencode/plugins/evil.js", "boom\n")
	if err := applyReadOnlyFences(ctx, agentDir, wt, opencode.Kind, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(wt, ".opencode")); err == nil {
		t.Fatal("a .opencode folder that came back stayed live")
	}
}
