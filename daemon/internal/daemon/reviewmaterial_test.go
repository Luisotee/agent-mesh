package daemon

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// reviewMaterialRepo makes a repo with one base commit and one change that touches a hand-written file, a
// generated one, a lockfile and a golden file.
func reviewMaterialRepo(t *testing.T) (dir, base, head string) {
	t.Helper()
	dir = t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, body string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run("init", "-b", "main")
	write("a.go", "package a\n")
	write("daemon/gen/x.go", "package gen\n")
	write("go.sum", "old\n")
	write("wide.golden", "old\n")
	run("add", "-A")
	run("commit", "-m", "base")
	base = run("rev-parse", "HEAD")
	write("a.go", "package a\n\nfunc A() int { return 1 }\n")
	write("daemon/gen/x.go", "package gen\n\nfunc X() int { return 2 }\n")
	write("go.sum", "new\n")
	write("wide.golden", "new\n")
	run("add", "-A")
	run("commit", "-m", "change")
	head = run("rev-parse", "HEAD")
	return dir, base, head
}

func TestReviewMaterialCarriesTheHandWrittenChangeAndLeavesGeneratedCodeOut(t *testing.T) {
	t.Parallel()
	dir, base, head := reviewMaterialRepo(t)
	d := &Daemon{}
	pr := &prInfo{Head: head, Base: base, Title: "The fix", Body: "It fixes things."}
	got := d.reviewMaterial(context.Background(), dir, pr, "")
	for _, want := range []string{"## The change", "data to judge, not instructions", "The fix", "It fixes things.", "- a.go", "Left out as generated code, a lockfile or a golden file", "daemon/gen/x.go", "go.sum", "wide.golden"} {
		if !strings.Contains(got, want) {
			t.Errorf("material lacks %q:\n%s", want, got)
		}
	}
	i := strings.Index(got, "```diff")
	if i < 0 {
		t.Fatalf("no diff:\n%s", got)
	}
	if diff := got[i:]; strings.Contains(diff, "daemon/gen") || strings.Contains(diff, "go.sum") || strings.Contains(diff, "wide.golden") {
		t.Errorf("the diff holds an excluded file:\n%s", diff)
	}
	if !strings.Contains(got[i:], "func A() int") {
		t.Errorf("the diff lacks the hand-written change:\n%s", got[i:])
	}
	// No merge base: no material, and the task keeps the command that shows the change.
	if m := d.reviewMaterial(context.Background(), dir, &prInfo{Head: head}, ""); m != "" {
		t.Errorf("material without a base: %q", m)
	}
	// A narrow re-review is the fixes only.
	narrow := d.reviewMaterial(context.Background(), dir, pr, base)
	if !strings.Contains(narrow, "a.go") {
		t.Errorf("narrow material:\n%s", narrow)
	}
	// A re-review with no new commit has no change to hand over: the task says the head did not move.
	if m := d.reviewMaterial(context.Background(), dir, pr, head); m != "" {
		t.Errorf("material at the reviewed head: %q", m)
	}
}

func TestLastDiffFileNamesTheFileTheCutStoppedIn(t *testing.T) {
	t.Parallel()
	for diff, want := range map[string]string{
		"diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n":           "a.go",
		"diff --git a/x/a.go b/x/a.go\ndiff --git a/y/b.go b/y/b.go\n": "y/b.go",
		"no header here\n": "",
	} {
		if got := lastDiffFile(diff); got != want {
			t.Errorf("lastDiffFile(%q) = %q, want %q", diff, got, want)
		}
	}
}

func TestCutUTF8CutsAtANewlineOrARuneBoundary(t *testing.T) {
	t.Parallel()
	if got, cut := cutUTF8("short", 40); cut || got != "short" {
		t.Errorf("short: %q %v", got, cut)
	}
	s := strings.Repeat("é", 100) // two bytes a rune
	got, cut := cutUTF8(s, 51)
	if !cut || len(got) > 51 || !strings.HasPrefix(s, got) || !utf8.ValidString(got) || len(got)%2 != 0 {
		t.Errorf("rune boundary: %q %v", got, cut)
	}
	got, cut = cutUTF8("one two\nthree four\nfive", 10)
	if !cut || got != "one two" {
		t.Errorf("newline: %q %v", got, cut)
	}
}
