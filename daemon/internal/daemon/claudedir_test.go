package daemon_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"

	termv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/term/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"
	"github.com/Luisotee/agent-mesh/daemon/internal/statedir"
	"github.com/Luisotee/agent-mesh/daemon/internal/termclient"
)

// claudeAddDir starts a world whose fake Claude draws the "Adding a new directory" dialog for a folder no config
// trusts, and spawns a worker launched with `--add-dir <dir>`.
func claudeAddDir(t *testing.T, config bool, extra string) (w *reopenWorld, dir string, spawn func() *v1.Agent) {
	t.Helper()
	w = startReopen(t, func(c *daemon.AgentConfig) {
		c.Env["FAKECLAUDE_ADDDIR_DIALOG"] = "1"
		if extra != "" {
			c.Env["FAKECLAUDE_ADDDIR_EXTRA"] = extra
		}
	})
	if config { // Pretrust writes only to a config file that exists (Claude's first run shows its onboarding anyway)
		if err := os.WriteFile(filepath.Join(w.home, ".claude.json"), []byte(`{"numStartups": 3}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dir = t.TempDir()
	run := startRun(t, w.device.Mesh, "")
	return w, dir, func() *v1.Agent {
		res, err := w.device.Mesh.SpawnAgent(context.Background(), connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker",
			Meta: meta("adddir"), RunId: run.Id, Repo: gitRepo(t), Slug: "adddir", Tier: "mid",
			Launch: &v1.LaunchArgs{Args: []string{"--add-dir", dir}}}))
		if err != nil {
			t.Fatal(err)
		}
		return res.Msg.Agent
	}
}

// A folder the launch adds is trusted in ~/.claude.json before the launch: its dialog never shows.
func TestClaudeAddedFolderIsTrustedBeforeItsLaunch(t *testing.T) {
	t.Parallel()
	w, dir, spawn := claudeAddDir(t, true, "")
	a := w.waitState(spawn().Id, v1.AgentState_AGENT_STATE_IDLE)
	b, _ := os.ReadFile(filepath.Join(w.home, ".claude.json"))
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"`+real+`"`) || !strings.Contains(string(b), `"numStartups": 3`) {
		t.Errorf("the config after the launch: %s", b)
	}
	if strings.Contains(w.screen(t, a), "Adding a new directory") {
		t.Error("the dialog was shown")
	}
}

// Backstop: a dialog that shows anyway (here the config file is missing, so nothing was written) is answered for a
// folder the launch itself added: ↓ off "No, exit", then Enter.
func TestClaudeAddDirDialogIsAnsweredForAFolderTheLaunchAdded(t *testing.T) {
	t.Parallel()
	w, _, spawn := claudeAddDir(t, false, "")
	a := w.waitState(spawn().Id, v1.AgentState_AGENT_STATE_IDLE)
	if strings.Contains(w.screen(t, a), "Adding a new directory") {
		t.Error("the dialog is still up")
	}
}

// A dialog for a folder the launch did not add (a settings file's, say) is never answered by the daemon: the agent
// needs input, with the folder in its detail, and goes on once a person answers.
func TestClaudeAddDirDialogForAnotherFolderIsLeftForAPerson(t *testing.T) {
	t.Parallel()
	extra := filepath.Join(t.TempDir(), "unexpected")
	w, _, spawn := claudeAddDir(t, false, extra)
	a := w.waitState(spawn().Id, v1.AgentState_AGENT_STATE_NEEDS_INPUT)
	if !strings.Contains(a.StateDetail, "Adding a new directory dialog not answered") ||
		!strings.Contains(a.StateDetail, "did not add") || !strings.Contains(a.StateDetail, extra) {
		t.Fatalf("detail %q", a.StateDetail)
	}
	// The folder's long path wraps over two screen rows, so its tail is what the screen shows whole; the detail
	// above already pins the full path the daemon read off the wrapped dialog.
	if s := w.screen(t, a); !strings.Contains(s, "unexpected") || strings.Contains(s, "❯ Yes") {
		t.Fatalf("the daemon touched the dialog for %s:\n%s", extra, s)
	}
	tc, err := termclient.New(statedir.Paths{Dir: w.state}.Term())
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"\x1b[B", "\r"} {
		if _, err := tc.API.WriteTerminal(context.Background(), connect.NewRequest(&termv1.WriteTerminalRequest{Id: a.TerminalId,
			Data: []byte(key)})); err != nil {
			t.Fatal(err)
		}
	}
	w.waitState(a.Id, v1.AgentState_AGENT_STATE_IDLE)
}
