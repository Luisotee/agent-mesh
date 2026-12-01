package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// A deploying command's subcommand is found wherever it stands in its shell segment: after the global flags of
// kubectl, terraform and helm, behind a wrapper, in a later segment. Reads and builds are not kept.
func TestNeverForwardFindsADeployingCommandsSubcommandAfterItsFlags(t *testing.T) {
	t.Parallel()
	wt := t.TempDir()
	for _, tc := range []struct {
		cmd  string
		kept bool
	}{
		{"kubectl apply -f k8s.yaml", true},
		{"kubectl -n prod apply -f k8s.yaml", true},
		{"kubectl --context prod delete pod web", true},
		{"terraform -chdir=infra apply -auto-approve", true},
		{"terraform apply", true},
		{"helm -n prod upgrade app ./chart", true},
		{"helm --namespace=prod --kube-context x install app ./chart", true},
		{"cd infra && sudo env X=1 terraform -chdir=. destroy", true},
		{"echo ok; /usr/local/bin/kubectl -n a rollout restart deploy/web", true},
		{"kubectl get pods -n prod", false},
		{"kubectl -n prod describe pod web", false},
		{"terraform plan -chdir=infra", false},
		{"helm -n prod list", false},
		{"kubectl get pods; terraform plan", false},
		{"go test ./...", false},
		// A heredoc read as text is no command: a script that edits a test about "deploy" is no deploy.
		{"python3 - <<'E'\nsrc = 'a deploy or publish'\nE\ngo test ./...", false},
		{"cat > notes.md <<EOF\nwe publish on friday\nEOF", false},
		{"cat <<-'X'\n\tdeploy\n\tX\n", false},
		// What follows the heredoc still counts, and so does a heredoc a shell runs, or one never closed.
		{"python3 - <<'E'\nprint(1)\nE\nnpm publish", true},
		{"bash <<EOF\nnpm publish\nEOF", true},
		{"ssh host <<EOF\nkubectl apply -f x\nEOF", true},
		{"cat <<EOF | bash\nkubectl apply -f prod.yaml\nEOF", true}, // a shell reads it after the `<<`
		{"cat <<EOF | ssh prod\nnpm publish\nEOF", true},
		{"python3 - <<'E'\nsubprocess.run('deploy')", true},
	} {
		got := neverForward(wt, "", "Bash", tc.cmd)
		if (got != "") != tc.kept {
			t.Errorf("neverForward(%q) = %q, kept = %v", tc.cmd, got, tc.kept)
		}
	}
}

// A file write that can't be placed inside the worktree (or the run's dir) stays with the person: ~ paths (expanded
// against the home), no path, no worktree, a path that goes up out of it.
func TestNeverForwardFailsClosedOnAWriteThatCantBePlaced(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	wt := filepath.Join(home, "wt")
	runDir := filepath.Join(home, "state", "runs", "r1")
	for _, tc := range []struct {
		name, worktree, tool, path string
		kept                       bool
	}{
		{"tilde into the ssh dir", wt, "Write", "~/.ssh/authorized_keys", true},
		{"tilde alone", wt, "Edit", "~", true},
		{"tilde into the claude settings", wt, "MultiEdit", "~/.claude/settings.json", true},
		{"another user's home", wt, "Write", "~root/.bashrc", true},
		{"tilde that leads into the worktree", wt, "Write", "~/wt/a.go", false},
		{"tilde that leads into the run dir", wt, "Write", "~/state/runs/r1/reports/w.md", false},
		{"no path", wt, "Write", "", true},
		{"a blank path", wt, "NotebookEdit", "   ", true},
		{"no worktree", "", "Edit", filepath.Join(wt, "a.go"), true},
		{"no worktree, relative", "", "Edit", "a.go", true},
		{"up out of the worktree", wt, "Edit", "../other/a.go", true},
		{"a relative path inside", wt, "Edit", "internal/a.go", false},
		{"an absolute path inside", wt, "Write", filepath.Join(wt, "docs", "a.md"), false},
	} {
		if got := neverForward(tc.worktree, runDir, tc.tool, tc.path); (got != "") != tc.kept {
			t.Errorf("%s: neverForward(%q, %q) = %q, kept = %v", tc.name, tc.worktree, tc.path, got, tc.kept)
		}
	}
	// With no home to expand against, a ~ path stays.
	t.Setenv("HOME", "")
	if os.Getenv("HOME") == "" {
		if got := neverForward(wt, runDir, "Write", "~/x"); got == "" {
			// UserHomeDir may fall back to the passwd entry: then the path is outside the worktree anyway.
			t.Error("a ~ path with no HOME was forwarded")
		}
	}
}

// OpenCode's permission names and its multi-line path summaries are held to the same rules as Claude's tools: a
// command is read as a shell command, and every path of a write must be the worktree's or the run dir's.
func TestNeverForwardKnowsOpenCodesPermissionNames(t *testing.T) {
	wt := t.TempDir()
	run := t.TempDir()
	for _, tc := range []struct {
		name, tool, summary string
		kept                bool
	}{
		{"a push", "bash", "git push origin main", true},
		{"a deploy", "bash", "make deploy", true},
		{"a build", "bash", "go test ./...", false},
		{"an edit inside", "edit", "internal/x.go", false},
		{"an edit outside", "edit", "/etc/hosts", true},
		{"a patch of two files, one outside", "patch", "a.go\n../elsewhere/b.go", true},
		{"a patch of two files inside", "patch", "a.go\nsub/b.go", false},
		{"a write into the run dir", "write", filepath.Join(run, "reports", "w.md"), false},
		{"a folder inside the worktree", "external_directory", filepath.Join(wt, "sub") + "/*", false},
		{"a folder beside the worktree", "external_directory", filepath.Join(filepath.Dir(wt), "other") + "/*", true},
		{"a folder under the home", "external_directory", "~/.ssh/*", true},
		{"no folder", "external_directory", "", true},
		{"a tool it doesn't know", "webfetch", "https://example.com", false},
	} {
		if got := neverForward(wt, run, tc.tool, tc.summary); (got != "") != tc.kept {
			t.Errorf("%s: neverForward(%q, %q) = %q, kept = %v", tc.name, tc.tool, tc.summary, got, tc.kept)
		}
	}
}

// The question tool of OpenCode and agy makes a QUESTION prompt, read with that CLI's own shape; Claude's tool of
// the same job is still Claude's; a shape that can't be read is not forwarded.
func TestAQuestionToolMakesAQuestionPromptReadWithItsCLIsShape(t *testing.T) {
	oc := `{"questions":[{"question":"Q?","header":"H","options":[{"label":"A","description":"a"},{"label":"B","description":"b"}]}]}`
	agy := `{"questions":[{"question":"Q?","is_multi_select":true,"options":["A","B"]}]}`
	for _, tc := range []struct {
		kind, tool, input string
		want              v1.PermissionKind
		ok, multi         bool
	}{
		{"opencode", "question", oc, v1.PermissionKind_PERMISSION_KIND_QUESTION, true, false},
		{"agy", "ask_question", agy, v1.PermissionKind_PERMISSION_KIND_QUESTION, true, true},
		{"opencode", "question", agy, v1.PermissionKind_PERMISSION_KIND_QUESTION, false, false},
		{"opencode", "bash", "", v1.PermissionKind_PERMISSION_KIND_TOOL, true, false},
		{"opencode", "AskUserQuestion", oc, v1.PermissionKind_PERMISSION_KIND_TOOL, true, false},
		{"claude", "question", oc, v1.PermissionKind_PERMISSION_KIND_TOOL, true, false},
	} {
		p := &v1.PendingPermission{Kind: promptKind(tc.kind, tc.tool)}
		if p.Kind != tc.want {
			t.Errorf("%s %s: kind %v, want %v", tc.kind, tc.tool, p.Kind, tc.want)
			continue
		}
		if ok := readForm(tc.kind, p, tc.input); ok != tc.ok {
			t.Errorf("%s %s: readForm = %v, want %v (%v)", tc.kind, tc.tool, ok, tc.ok, p.Questions)
		}
		if tc.ok && tc.want == v1.PermissionKind_PERMISSION_KIND_QUESTION && (len(p.Questions) != 1 || p.Questions[0].MultiSelect != tc.multi) {
			t.Errorf("%s %s: questions %v", tc.kind, tc.tool, p.Questions)
		}
	}
}

// A prompt is ended by the CLI's own id for the call (an OpenCode request id, an agy tool call id), only for its agent.
func TestAPromptIsEndedByItsCallIDForItsAgentOnly(t *testing.T) {
	var tab permTable
	mk := func(id, agent, call string) *pendingPermission {
		p := &pendingPermission{ch: make(chan permDecision, 1)}
		p.Id, p.AgentId, p.ToolUseId = id, agent, call
		tab.add(p)
		return p
	}
	a, b, c := mk("p1", "a1", "per_1"), mk("p2", "a1", "per_2"), mk("p3", "a2", "per_1")
	if !tab.hasFor("a1") || !tab.hasFor("a2") || tab.hasFor("a3") {
		t.Fatal("hasFor")
	}
	if got := tab.endCall("a1", ""); len(got) != 0 {
		t.Errorf("an empty call id ended %v", got)
	}
	if got := tab.endCall("a1", "per_1"); len(got) != 1 || got[0] != a {
		t.Fatalf("ended %v, want the first prompt of a1", got)
	}
	if got := tab.endCall("a1", "per_1"); len(got) != 0 {
		t.Errorf("ended twice: %v", got)
	}
	if _, ok := tab.get("p3"); !ok {
		t.Error("another agent's prompt of the same call id was ended")
	}
	if d := <-a.ch; d.decision != "" {
		t.Errorf("an ended prompt got the decision %q", d.decision)
	}
	if !strings.Contains(strings.Join([]string{b.Id, c.Id}, ","), "p2,p3") || !tab.hasFor("a1") {
		t.Error("the other prompts are gone")
	}
}
