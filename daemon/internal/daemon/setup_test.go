package daemon_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/statedir"
	"github.com/Luisotee/agent-mesh/daemon/internal/testutil/shortdir"
)

// shareWithSetup makes a share folder that holds the setup agent's instructions.
func shareWithSetup(t *testing.T) string {
	t.Helper()
	share := t.TempDir()
	if err := os.MkdirAll(filepath.Join(share, "protocol"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"PROTOCOL.md", "SETUP.md"} {
		if err := os.WriteFile(filepath.Join(share, "protocol", f), []byte("# "+f+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return share
}

func startSetup(t *testing.T, h *agentsHarness) *v1.StartSetupResponse {
	t.Helper()
	res, err := h.device.Mesh.StartSetup(context.Background(), connect.NewRequest(&v1.StartSetupRequest{Meta: meta("setup-" + t.Name())}))
	if err != nil {
		t.Fatal(err)
	}
	return res.Msg
}

func TestStartSetupStartsOnceAndResumes(t *testing.T) {
	t.Parallel()
	share := shareWithSetup(t)
	h := startWithAgents(t, shortdir.State(t), t.TempDir(), func(c *daemon.AgentConfig) { c.Share = share })
	ctx := context.Background()

	first := startSetup(t, h)
	if first.AlreadyRunning || !first.Run.Setup || first.Run.Title != "Setup" {
		t.Fatalf("first StartSetup = run %+v, already running %v", first.Run, first.AlreadyRunning)
	}
	a := first.Agent
	if a.Role != v1.AgentRole_AGENT_ROLE_ROOT || a.Name != "setup-agent" || a.Tier != "mid" || a.Kind != "claude" || a.RunId != first.Run.Id {
		t.Fatalf("setup agent = role %v name %q tier %q kind %q run %q", a.Role, a.Name, a.Tier, a.Kind, a.RunId)
	}
	// Its first message is the one-line task; the instructions are SETUP.md, which its first doorbell names.
	msgs, err := h.device.Mesh.ListMessages(ctx, connect.NewRequest(&v1.ListMessagesRequest{RunId: first.Run.Id}))
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs.Msg.Messages) != 1 || msgs.Msg.Messages[0].Type != v1.MessageType_MESSAGE_TYPE_TASK || msgs.Msg.Messages[0].ToId != a.Id {
		t.Fatalf("messages = %+v", msgs.Msg.Messages)
	}

	// Again, from another app: the same agent, no second run.
	again, err := h.device.Mesh.StartSetup(ctx, connect.NewRequest(&v1.StartSetupRequest{Meta: meta("setup-again")}))
	if err != nil {
		t.Fatal(err)
	}
	if !again.Msg.AlreadyRunning || again.Msg.Agent.Id != a.Id || again.Msg.Run.Id != first.Run.Id {
		t.Fatalf("second StartSetup = %+v", again.Msg)
	}
	runs, err := h.device.Mesh.ListRuns(ctx, connect.NewRequest(&v1.ListRunsRequest{}))
	if err != nil || len(runs.Msg.Runs) != 1 {
		t.Fatalf("runs = %v, %v", runs, err)
	}

	// Retired, it is resumed on the next call, with its conversation.
	h.waitState(a.Id, v1.AgentState_AGENT_STATE_IDLE)
	if _, err := h.device.Mesh.RetireAgent(ctx, connect.NewRequest(&v1.RetireAgentRequest{Meta: meta("retire-setup"), Agent: a.Id})); err != nil {
		t.Fatal(err)
	}
	h.waitState(a.Id, v1.AgentState_AGENT_STATE_RETIRED)
	back, err := h.device.Mesh.StartSetup(ctx, connect.NewRequest(&v1.StartSetupRequest{Meta: meta("setup-resume")}))
	if err != nil {
		t.Fatal(err)
	}
	if back.Msg.AlreadyRunning || back.Msg.Agent.Id != a.Id {
		t.Fatalf("resumed StartSetup = %+v", back.Msg)
	}
	// The reopen finishes in the background: the agent leaves RETIRED shortly after the call returns.
	waitFor(t, "the setup agent to leave retired", func() bool { return h.agent(a.Id).State != v1.AgentState_AGENT_STATE_RETIRED })
}

func TestStartSetupNeedsItsInstructions(t *testing.T) {
	t.Parallel()
	// No share folder at all.
	h := startWithAgents(t, shortdir.State(t), t.TempDir())
	_, err := h.device.Mesh.StartSetup(context.Background(), connect.NewRequest(&v1.StartSetupRequest{Meta: meta("s1")}))
	if code(err) != connect.CodeFailedPrecondition {
		t.Fatalf("no share: %v, want failed precondition", err)
	}
	// A share folder without SETUP.md (an old install).
	old := t.TempDir()
	os.MkdirAll(filepath.Join(old, "protocol"), 0o755)
	h2 := startWithAgents(t, shortdir.State(t), t.TempDir(), func(c *daemon.AgentConfig) { c.Share = old })
	_, err = h2.device.Mesh.StartSetup(context.Background(), connect.NewRequest(&v1.StartSetupRequest{Meta: meta("s2")}))
	if code(err) != connect.CodeFailedPrecondition {
		t.Fatalf("no SETUP.md: %v, want failed precondition", err)
	}
	// And nothing was made.
	runs, _ := h2.device.Mesh.ListRuns(context.Background(), connect.NewRequest(&v1.ListRunsRequest{}))
	if len(runs.Msg.Runs) != 0 {
		t.Fatalf("a refused StartSetup left runs: %+v", runs.Msg.Runs)
	}
}

func TestOnlyDevicesStartSetup(t *testing.T) {
	t.Parallel()
	h := start(t, "")
	run := startRun(t, h.device.Mesh, "r")
	tok := h.seedAgent(run.Id, "a-root", "lead", "", v1.AgentRole_AGENT_ROLE_ROOT)
	_, err := h.as(tok).StartSetup(context.Background(), connect.NewRequest(&v1.StartSetupRequest{Meta: meta("x")}))
	if code(err) != connect.CodePermissionDenied {
		t.Fatalf("a root starting the setup: %v, want permission denied", err)
	}
}

func TestSetupRootMayPairButOthersMayNot(t *testing.T) {
	t.Parallel()
	share := shareWithSetup(t)
	h := startWithAgents(t, shortdir.State(t), t.TempDir(), func(c *daemon.AgentConfig) { c.Share = share })
	ctx := context.Background()
	setup := startSetup(t, h)
	tok, err := fsutil.ReadSecret(statedir.Paths{Dir: h.state}.AgentToken(setup.Agent.Id))
	if err != nil {
		t.Fatal(err)
	}
	asSetup := h.as(tok)

	// The setup agent pairs and lists devices, and reads the tailnet.
	if _, err := asSetup.CreatePairing(ctx, connect.NewRequest(&v1.CreatePairingRequest{DirectUrl: testDirectURL, Meta: meta("p1"), Name: "phone"})); err != nil {
		t.Fatalf("setup root CreatePairing: %v", err)
	}
	if _, err := asSetup.ListDevices(ctx, connect.NewRequest(&v1.ListDevicesRequest{})); err != nil {
		t.Fatalf("setup root ListDevices: %v", err)
	}
	if _, err := asSetup.TailnetStatus(ctx, connect.NewRequest(&v1.TailnetStatusRequest{})); err != nil {
		t.Fatalf("setup root TailnetStatus: %v", err)
	}
	// But it can't revoke a device or start a run: those stay the host device's.
	if _, err := asSetup.RevokeDevice(ctx, connect.NewRequest(&v1.RevokeDeviceRequest{Meta: meta("r1"), DeviceId: "dev-x"})); code(err) != connect.CodePermissionDenied {
		t.Fatalf("setup root RevokeDevice: %v, want permission denied", err)
	}
	if _, err := asSetup.StartRun(ctx, connect.NewRequest(&v1.StartRunRequest{Meta: meta("sr"), Title: "x"})); code(err) != connect.CodePermissionDenied {
		t.Fatalf("setup root StartRun: %v, want permission denied", err)
	}

	// It sets the settings that decide what agents are told (on the user's yes in the chat); an ordinary root may not.
	// (`private.files` went with the knowledge store; `preferences.file` is the same kind of user-only setting.)
	files := val(t, "/srv/preferences.md")
	if _, err := asSetup.SetSetting(ctx, connect.NewRequest(&v1.SetSettingRequest{Meta: meta("pf"), Key: "preferences.file", Value: files})); err != nil {
		t.Fatalf("setup root SetSetting preferences.file: %v", err)
	}

	// An ordinary root, and a worker of the setup run's... of any run, may not.
	run := startRun(t, h.device.Mesh, "r")
	rootTok := h.seedAgent(run.Id, "a-root", "lead", "", v1.AgentRole_AGENT_ROLE_ROOT)
	if _, err := h.as(rootTok).SetSetting(ctx, connect.NewRequest(&v1.SetSettingRequest{Meta: meta("pf2"), Key: "preferences.file", Value: files})); code(err) != connect.CodePermissionDenied {
		t.Fatalf("an ordinary root SetSetting preferences.file: %v, want permission denied", err)
	}
	for _, c := range []struct {
		who string
		cl  func() error
	}{
		{"root", func() error {
			_, err := h.as(rootTok).CreatePairing(ctx, connect.NewRequest(&v1.CreatePairingRequest{DirectUrl: testDirectURL, Meta: meta("p2")}))
			return err
		}},
		{"root devices", func() error {
			_, err := h.as(rootTok).ListDevices(ctx, connect.NewRequest(&v1.ListDevicesRequest{}))
			return err
		}},
		{"root tailnet", func() error {
			_, err := h.as(rootTok).TailnetStatus(ctx, connect.NewRequest(&v1.TailnetStatusRequest{}))
			return err
		}},
	} {
		if err := c.cl(); code(err) != connect.CodePermissionDenied {
			t.Fatalf("an ordinary %s: %v, want permission denied", c.who, err)
		}
	}
}

// The setup agent is a root, but its first doorbell names SETUP.md, not the root card.
func TestSetupAgentFirstDoorbellNamesItsInstructions(t *testing.T) {
	t.Parallel()
	share := shareWithSetup(t)
	w := startReopen(t, func(c *daemon.AgentConfig) { c.Share = share })
	res, err := w.device.Mesh.StartSetup(context.Background(), connect.NewRequest(&v1.StartSetupRequest{Meta: meta("setup-bell")}))
	if err != nil {
		t.Fatal(err)
	}
	a := res.Msg.Agent
	waitFor(t, "the first doorbell rung", func() bool { return w.delivered(t, a.Id, taskIDTo(t, w, a.Id)) })
	want := "firstonehere:read" + flat(filepath.Join(share, "protocol", "PROTOCOL.md")) + "once,then" + flat(filepath.Join(share, "protocol", "SETUP.md")) + ",andfollowit"
	waitFor(t, "the doorbell on the screen", func() bool { return strings.Contains(flat(w.screen(t, a)), want) })
	if strings.Contains(flat(w.screen(t, a)), "ROOT_CARD") {
		t.Errorf("the setup agent was pointed at the root card:\n%s", w.screen(t, a))
	}
}

// A scratch repo left with no commit (a first try cut off after `git init`, or whose commit a hook or a signing setting
// refused) is finished by the next StartSetup, not handed to SpawnAgent as it is.
func TestStartSetupFinishesAHalfMadeScratchRepo(t *testing.T) {
	t.Parallel()
	share := shareWithSetup(t)
	state := shortdir.State(t)
	scratch := filepath.Join(state, "setup")
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", scratch, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	h := startWithAgents(t, state, t.TempDir(), func(c *daemon.AgentConfig) { c.Share = share })
	got := startSetup(t, h)
	if got.Agent == nil || got.Agent.Name != "setup-agent" {
		t.Fatalf("StartSetup on a half-made repo = %+v", got)
	}
	if out, err := exec.Command("git", "-C", scratch, "rev-parse", "--verify", "HEAD").CombinedOutput(); err != nil {
		t.Fatalf("the scratch repo still has no commit: %v %s", err, out)
	} // Let the agent finish starting, so the daemon isn't still writing into the state dir when the test's cleanup runs.
	h.waitState(got.Agent.Id, v1.AgentState_AGENT_STATE_IDLE)
}

// With no kind named, StartSetup picks the first CLI that can run, not the first with an adapter: claude and agy
// always have one.
func TestStartSetupPicksACLIThatIsInstalled(t *testing.T) {
	t.Parallel()
	share := shareWithSetup(t)
	h := startWithAgents(t, shortdir.State(t), t.TempDir(), func(c *daemon.AgentConfig) {
		c.Share = share
		c.Binaries = map[string]string{"agy": filepath.Join(bins, "agy")} // no claude, and LookPath finds nothing
	})
	got := startSetup(t, h)
	if got.Agent.Kind != "agy" {
		t.Fatalf("setup agent kind = %q, want agy (the only CLI installed)", got.Agent.Kind)
	}
	h.waitState(got.Agent.Id, v1.AgentState_AGENT_STATE_IDLE)
}

func TestStartSetupWithNoCLIInstalledSaysSo(t *testing.T) {
	t.Parallel()
	share := shareWithSetup(t)
	h := startWithAgents(t, shortdir.State(t), t.TempDir(), func(c *daemon.AgentConfig) {
		c.Share = share
		c.Binaries = map[string]string{}
	})
	_, err := h.device.Mesh.StartSetup(context.Background(), connect.NewRequest(&v1.StartSetupRequest{Meta: meta("setup-none")}))
	if connect.CodeOf(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "no agent CLI is installed") {
		t.Fatalf("StartSetup with no CLI = %v", err)
	}
	if runs, err := h.device.Mesh.ListRuns(context.Background(), connect.NewRequest(&v1.ListRunsRequest{})); err != nil || len(runs.Msg.Runs) != 0 {
		t.Fatalf("runs after the refusal = %v, %v", runs, err)
	}
}

// A scratch folder with no .git of its own, inside a repo that has commits (a dotfiles repo around the state dir),
// is not ready: the setup worktree must not be made in the enclosing repo.
func TestStartSetupDoesNotUseAnEnclosingRepo(t *testing.T) {
	t.Parallel()
	share := shareWithSetup(t)
	outer := shortdir.New(t)
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "outer"}} {
		if out, err := exec.Command("git", append([]string{"-C", outer}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	state := filepath.Join(outer, "state")
	scratch := filepath.Join(state, "setup")
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	h := startWithAgents(t, state, t.TempDir(), func(c *daemon.AgentConfig) { c.Share = share })
	got := startSetup(t, h)
	if _, err := os.Stat(filepath.Join(scratch, ".git")); err != nil {
		t.Fatalf("the scratch folder was not made a repo of its own: %v", err)
	}
	if out, err := exec.Command("git", "-C", outer, "branch", "--list", "mesh/*").CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "" {
		t.Fatalf("branches made in the enclosing repo: %q %v", out, err)
	}
	h.waitState(got.Agent.Id, v1.AgentState_AGENT_STATE_IDLE)
}

// The setup agent's reminder follows the root's rule: silent while its reset is typing.
func TestTheSetupAgentsReminderIsSilentWhileItsResetTypes(t *testing.T) {
	t.Parallel()
	share := shareWithSetup(t)
	h := startWithAgents(t, shortdir.State(t), t.TempDir(), func(c *daemon.AgentConfig) { c.Share = share })
	ctx := context.Background()
	got := startSetup(t, h)
	h.waitState(got.Agent.Id, v1.AgentState_AGENT_STATE_IDLE)
	if text := h.d.ReminderText(ctx, h.agent(got.Agent.Id), "compact"); !strings.Contains(text, "the setup agent of run "+got.Run.Id) {
		t.Fatalf("reminder = %q", text)
	}
	// The reset is on the agent value only, not in the store: a stored reset is one the daemon's own reset step
	// (a doorbell's deliver) may finish between the write and the check.
	typing := h.agent(got.Agent.Id)
	typing.PendingReset = &v1.RootReset{Id: "r-test", Via: "command", RequestedAt: timestamppb.Now(), TypedAt: timestamppb.Now()}
	text := h.d.ReminderText(ctx, typing, "clear")
	if text != "" {
		t.Fatalf("a reminder while the reset types: %q", text)
	}
}

// A chat the user opens in the setup project (the scratch repo `<state>/setup`) is the setup agent, not a plain
// conversation with none of its rights or instructions; one that is gone comes back, and a spawn elsewhere is
// untouched.
func TestAChatOpenedInTheSetupProjectIsTheSetupAgent(t *testing.T) {
	t.Parallel()
	share := shareWithSetup(t)
	state := shortdir.State(t)
	h := startWithAgents(t, state, t.TempDir(), func(c *daemon.AgentConfig) { c.Share = share })
	ctx := context.Background()
	first := startSetup(t, h)
	a := h.waitState(first.Agent.Id, v1.AgentState_AGENT_STATE_IDLE)
	setupRepo := filepath.Join(state, "setup")

	plain := func(mid string) (*v1.Agent, error) {
		run, err := h.device.Mesh.StartRun(ctx, connect.NewRequest(&v1.StartRunRequest{Meta: meta("run-" + mid), Title: "claude in setup"}))
		if err != nil {
			return nil, err
		}
		res, err := h.device.Mesh.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{Meta: meta(mid), RunId: run.Msg.Run.Id, Repo: setupRepo,
			Slug: "claude", Role: v1.AgentRole_AGENT_ROLE_ROOT, Kind: "claude", Plain: true}))
		if err != nil {
			return nil, err
		}
		return res.Msg.Agent, nil
	}
	got, err := plain("chat-1")
	if err != nil || got.Id != a.Id || got.Plain {
		t.Fatalf("a new chat in the setup project = %+v, %v; want the setup agent %s", got, err, a.Id)
	}
	// The run the caller made for the chat is left empty: the host stops it, whatever the client.
	runs, err := h.device.Mesh.ListRuns(ctx, connect.NewRequest(&v1.ListRunsRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range runs.Msg.Runs {
		if r.Id != first.Run.Id && r.Status == v1.RunStatus_RUN_STATUS_OPEN {
			t.Errorf("run %s (%q) was left open and empty", r.Id, r.Title)
		}
	}

	// Gone (retired), it comes back with its conversation, even if it never had a first turn.
	if _, err := h.device.Mesh.RetireAgent(ctx, connect.NewRequest(&v1.RetireAgentRequest{Meta: meta("retire-setup"), Agent: a.Id})); err != nil {
		t.Fatal(err)
	}
	h.waitState(a.Id, v1.AgentState_AGENT_STATE_RETIRED)
	back, err := plain("chat-2")
	if err != nil || back.Id != a.Id {
		t.Fatalf("a chat in the setup project after the setup agent was retired = %+v, %v", back, err)
	}
	waitFor(t, "the setup agent to come back", func() bool {
		s := h.agent(a.Id).State
		return s != v1.AgentState_AGENT_STATE_RETIRED && s != v1.AgentState_AGENT_STATE_EXITED
	})

	// Another project's chat is still plain.
	repo := gitRepo(t)
	run, err := h.device.Mesh.StartRun(ctx, connect.NewRequest(&v1.StartRunRequest{Meta: meta("run-other"), Title: "claude in other"}))
	if err != nil {
		t.Fatal(err)
	}
	res, err := h.device.Mesh.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{Meta: meta("chat-other"), RunId: run.Msg.Run.Id, Repo: repo,
		Slug: "claude", Role: v1.AgentRole_AGENT_ROLE_ROOT, Kind: "claude", Plain: true}))
	if err != nil || !res.Msg.Agent.Plain || res.Msg.Agent.Id == a.Id {
		t.Fatalf("a chat elsewhere = %+v, %v; want its own plain agent", res, err)
	}
}
