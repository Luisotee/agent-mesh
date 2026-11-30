package daemon_test

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/pairing"
	"github.com/Luisotee/agent-mesh/daemon/internal/statedir"
	"github.com/Luisotee/agent-mesh/daemon/internal/testutil/shortdir"
)

// startAgentDaemon starts a daemon with the fake CLIs, so it can run agents, on a loopback port it can be paired.
func startAgentDaemon(t *testing.T, home string) *agentsHarness {
	t.Helper()
	state := shortdir.State(t)
	cfg := agentConfig(t, home)
	d, err := daemon.New(daemon.Config{StateDir: state, TCP: "127.0.0.1:0", Listen: "127.0.0.1:0",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Agents: cfg})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopTermHost(t, state) })
	return &agentsHarness{harness: serve(t, d, state), home: home}
}

// pairAgents pairs A and B by a host link, as pairedHosts does for bare daemons.
func pairAgents(t *testing.T, a, b *agentsHarness) *v1.Host {
	t.Helper()
	cp, err := b.device.Mesh.CreatePairing(context.Background(), connect.NewRequest(&v1.CreatePairingRequest{
		Meta: meta("remote-host-link"), Name: "b-host", ForHost: true,
	}))
	if err != nil {
		t.Fatalf("B CreatePairing --for-host: %v", err)
	}
	if _, err := pairing.ParseURI(cp.Msg.Uri); err != nil {
		t.Fatalf("parse host link: %v", err)
	}
	add, err := a.device.Mesh.AddHost(context.Background(), connect.NewRequest(&v1.AddHostRequest{
		Meta: meta("remote-host-add"), Uri: cp.Msg.Uri, Name: "b",
	}))
	if err != nil {
		t.Fatalf("A AddHost: %v", err)
	}
	return add.Msg.Host
}

// TestRemoteSpawnMirrorsAndForwards starts a worker on B from A: A keeps a mirror agent, the task reaches B, a
// message to the mirror reaches the worker there, and a stop reaches it too.
func TestRemoteSpawnMirrorsAndForwards(t *testing.T) {
	a := startAgentDaemon(t, t.TempDir())
	b := startAgentDaemon(t, t.TempDir())
	host := pairAgents(t, a, b)
	repo := gitRepo(t)
	run := startRun(t, a.device.Mesh, "remote-run")

	res, err := a.device.Mesh.SpawnAgent(context.Background(), connect.NewRequest(&v1.SpawnAgentRequest{
		Meta: meta("remote-spawn"), RunId: run.Id, Repo: repo, Slug: "remote-one", Task: "say hello",
		Tier: "mid", Host: host.Id,
	}))
	if err != nil {
		t.Fatalf("A SpawnAgent on B: %v", err)
	}
	mirror := res.Msg.Agent
	if mirror.HostId != host.Id || mirror.RemoteId == "" || mirror.Worktree != "" || mirror.TerminalId != "" {
		t.Fatalf("mirror = %+v", mirror)
	}
	if mirror.ParentId != "" {
		t.Fatalf("a device's remote worker has parent %q, want none", mirror.ParentId)
	}
	// B has the guest run, its bridge root and the worker the task started.
	runs, err := b.device.Mesh.ListRuns(context.Background(), connect.NewRequest(&v1.ListRunsRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	var guest *v1.Run
	for _, r := range runs.Msg.Runs {
		if r.Title == "remote: demo" {
			guest = r
		}
	}
	if guest == nil {
		t.Fatalf("B has no guest run for A's run: %+v", runs.Msg.Runs)
	}
	agents, err := b.device.Mesh.ListAgents(context.Background(), connect.NewRequest(&v1.ListAgentsRequest{RunId: guest.Id}))
	if err != nil {
		t.Fatal(err)
	}
	var bridge, worker *v1.Agent
	for _, ag := range agents.Msg.Agents {
		if ag.Bridge {
			bridge = ag
		} else {
			worker = ag
		}
	}
	if bridge == nil || worker == nil || worker.Id != mirror.RemoteId {
		t.Fatalf("B agents = %+v, want a bridge root and the worker %s", agents.Msg.Agents, mirror.RemoteId)
	}
	msgs, err := b.device.Mesh.ListMessages(context.Background(), connect.NewRequest(&v1.ListMessagesRequest{RunId: guest.Id}))
	if err != nil {
		t.Fatal(err)
	}
	tasked := false
	for _, m := range msgs.Msg.Messages {
		if m.ToId == worker.Id && m.Type == v1.MessageType_MESSAGE_TYPE_TASK && m.Body == "say hello" {
			tasked = true
		}
	}
	if !tasked {
		t.Fatalf("the task never reached B's worker: %+v", msgs.Msg.Messages)
	}
	// The mirror loop follows the guest run by the other daemon's id (not this host's row id) and imports the
	// worker's report: the bug that killed the loop on its first pass.
	wtok, err := fsutil.ReadSecret(statedir.Paths{Dir: b.state}.AgentToken(worker.Id))
	if err != nil {
		t.Fatal(err)
	}
	wc := b.as(wtok)
	if _, err := wc.ReadInbox(context.Background(), connect.NewRequest(&v1.ReadInboxRequest{})); err != nil {
		t.Fatalf("B worker read its task: %v", err)
	}
	if _, err := wc.SendMessage(context.Background(), connect.NewRequest(&v1.SendMessageRequest{
		Meta: meta("remote-report"), To: bridge.Id, Type: v1.MessageType_MESSAGE_TYPE_DONE, Body: "first report",
	})); err != nil {
		t.Fatalf("B worker report: %v", err)
	}
	if err := a.d.MirrorOnceForTest(context.Background(), host.HostId, guest.Id); err != nil {
		t.Fatalf("A mirror pass: %v", err)
	}
	mirrored, err := a.device.Mesh.ListMessages(context.Background(), connect.NewRequest(&v1.ListMessagesRequest{RunId: run.Id}))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range mirrored.Msg.Messages {
		if m.Body == "first report" && m.From != nil && m.From.Id == mirror.Id && m.RemoteId != "" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the worker's report never reached A's run: %+v", mirrored.Msg.Messages)
	}
	// A message to the mirror goes over to the worker.
	if _, err := a.device.Mesh.SendMessage(context.Background(), connect.NewRequest(&v1.SendMessageRequest{
		Meta: meta("remote-send"), To: mirror.Id, Type: v1.MessageType_MESSAGE_TYPE_TASK, Body: "one more thing",
	})); err != nil {
		t.Fatalf("A SendMessage to mirror: %v", err)
	}
	msgs, err = b.device.Mesh.ListMessages(context.Background(), connect.NewRequest(&v1.ListMessagesRequest{RunId: guest.Id}))
	if err != nil {
		t.Fatal(err)
	}
	sent := false
	for _, m := range msgs.Msg.Messages {
		if m.ToId == worker.Id && m.Body == "one more thing" {
			sent = true
		}
	}
	if !sent {
		t.Fatalf("the message never reached B's worker: %+v", msgs.Msg.Messages)
	}
	// The mirror keeps the local trace of both.
	local, err := a.device.Mesh.ListMessages(context.Background(), connect.NewRequest(&v1.ListMessagesRequest{RunId: run.Id}))
	if err != nil {
		t.Fatal(err)
	}
	remoteIDs := 0
	for _, m := range local.Msg.Messages {
		if m.ToId == mirror.Id && m.RemoteId != "" {
			remoteIDs++
		}
	}
	if remoteIDs != 3 {
		t.Fatalf("local mirrors of the two sent messages and the report = %d, want 3: %+v", remoteIDs, local.Msg.Messages)
	}
	// A worker's report on B comes back as a message from the mirror in A's run, once.
	ctx := context.Background()
	report := &v1.Message{Id: "b-report-1", Type: v1.MessageType_MESSAGE_TYPE_DONE, Body: "all done"}
	if err := a.d.ImportRemoteMessageForTest(ctx, run.Id, host.HostId, mirror.Id, report); err != nil {
		t.Fatalf("import a remote report: %v", err)
	}
	if err := a.d.ImportRemoteMessageForTest(ctx, run.Id, host.HostId, mirror.Id, report); err != nil {
		t.Fatalf("re-import the same report: %v", err)
	}
	imported, err := a.device.Mesh.ListMessages(ctx, connect.NewRequest(&v1.ListMessagesRequest{RunId: run.Id}))
	if err != nil {
		t.Fatal(err)
	}
	reports := 0
	for _, m := range imported.Msg.Messages {
		if m.Body == "all done" {
			reports++
			if m.From == nil || m.From.Id != mirror.Id || m.RemoteId != "b-report-1" {
				t.Fatalf("imported report = %+v", m)
			}
		}
	}
	if reports != 1 {
		t.Fatalf("imported reports = %d, want 1 (a second import of the same id is skipped): %+v", reports, imported.Msg.Messages)
	}
	// A stop reaches the worker on B.
	if _, err := a.device.Mesh.StopAgent(context.Background(), connect.NewRequest(&v1.StopAgentRequest{
		Meta: meta("remote-stop"), Agent: mirror.Id,
	})); err != nil {
		t.Fatalf("A StopAgent on mirror: %v", err)
	}
	waitFor(t, "B worker stopped", func() bool {
		ag, err := b.device.Mesh.GetAgent(context.Background(), connect.NewRequest(&v1.GetAgentRequest{Agent: worker.Id}))
		return err == nil && stoppedState(ag.Msg.Agent.State)
	})
}

func stoppedState(s v1.AgentState) bool {
	return s == v1.AgentState_AGENT_STATE_EXITED || s == v1.AgentState_AGENT_STATE_RETIRED ||
		s == v1.AgentState_AGENT_STATE_ERROR
}
