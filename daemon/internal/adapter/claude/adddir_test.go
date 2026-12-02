package claude

import (
	"slices"
	"testing"
)

func TestAddDirsReadsEveryFormOfTheFlag(t *testing.T) {
	args := []string{"--chrome", "--add-dir", "/a", "--add-dir", "rel", "/b", "--add-dir=/c", "--add-dir", "--x", "--add-dir=/a/../d/"}
	got := AddDirs(args, "/work")
	want := []string{"/a", "/work/rel", "/b", "/c", "/d"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := AddDirs(nil, "/work"); len(got) != 0 {
		t.Fatalf("no arguments: %v", got)
	}
}

func screen(cursorYes bool, path ...string) []string {
	no, yes := "❯ No, exit", "  Yes, add it"
	if cursorYes {
		no, yes = "  No, exit", "❯ Yes, add it"
	}
	lines := []string{"──────", " Adding a new directory:"}
	lines = append(lines, path...)
	return append(lines, " This session hasn't worked here before. Is this a directory you created or one you trust?",
		" Claude Code'll be able to read, edit, and execute files here.", " Security guide", " "+no, " "+yes, " Enter to confirm · Esc to cancel")
}

func TestAddDirDialogNamesTheFolderAndTheCursor(t *testing.T) {
	dir, onYes, ok := AddDirDialog(screen(false, " /home/ubuntu/projects/teia-admin"))
	if !ok || dir != "/home/ubuntu/projects/teia-admin" || onYes {
		t.Fatalf("got %q %v %v", dir, onYes, ok)
	}
	// A long path wraps over lines.
	dir, onYes, ok = AddDirDialog(screen(true, " /tmp/claude-1000/scratch", " pad/extra"))
	if !ok || dir != "/tmp/claude-1000/scratchpad/extra" || !onYes {
		t.Fatalf("wrapped: got %q %v %v", dir, onYes, ok)
	}
}

func TestAddDirDialogIgnoresOtherScreens(t *testing.T) {
	for name, lines := range map[string][]string{
		"empty":       nil,
		"the prompt":  {"❯ Try \"create a util\"", "  ⏵⏵ bypass permissions on"},
		"trust":       {"Quick safety check", "❯ 1. No, exit", "  2. Yes, I trust this folder"},
		"no options":  {" Adding a new directory:", " /a", " This session hasn't worked here before."},
		"no question": {" Adding a new directory:", " /a", "❯ No, exit", "  Yes, add it"},
	} {
		if dir, _, ok := AddDirDialog(lines); ok {
			t.Errorf("%s: read %q", name, dir)
		}
	}
}

func TestPretrustTrustsAnAddedFolder(t *testing.T) {
	env, file := claudeHome(t, `{"projects": {}}`)
	cwd, extra := realDir(t, t.TempDir()), realDir(t, t.TempDir())
	for _, d := range AddDirs([]string{"--add-dir", extra}, cwd) {
		if err := Pretrust(env, d); err != nil {
			t.Fatal(err)
		}
	}
	if projects(t, file)[extra]["hasTrustDialogAccepted"] != true {
		t.Errorf("the added folder is not trusted: %v", projects(t, file))
	}
}
