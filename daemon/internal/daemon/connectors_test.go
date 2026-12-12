package daemon_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"
)

// userConnectors writes the user's Claude config with MCP servers and the claude.ai connectors a session on this
// machine connected (`claudeAiMcpEverConnected`, the only list Claude keeps).
func (w *reopenWorld) userConnectors(t *testing.T, servers, connectors []string) {
	t.Helper()
	m := map[string]any{}
	for _, s := range servers {
		m[s] = map[string]any{"type": "stdio", "command": s + "-cmd", "env": map[string]string{"TOKEN": "secret-" + s}}
	}
	b, _ := json.Marshal(map[string]any{"mcpServers": m, "claudeAiMcpEverConnected": connectors})
	if err := os.WriteFile(filepath.Join(w.home, ".claude.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

var testConnectors = []string{"claude.ai Gmail", "claude.ai Google Drive", "claude.ai Devflow"}

// `mesh tools` names each cut connector with a description (the user's own over the built-in one, none for an
// unknown connector), `mesh tools servers` lists them too, and an unknown name's error offers them.
func TestToolsListsTheCutConnectorsByNameWithTheirDescriptions(t *testing.T) {
	t.Parallel()
	w := startReopen(t)
	w.userConnectors(t, []string{"sentry"}, testConnectors)
	w.set(t, "claude.mcp_about", map[string]any{"Google Drive": "the team's drive"})
	ctx := context.Background()
	run := startRun(t, w.device.Mesh, "")
	_, asLead := w.root(t, run.Id)
	worker := w.spawnUnder(t, asLead, "ui", &v1.SpawnAgentRequest{About: "test worker", Repo: gitRepo(t), Tier: "mid", Task: "inspect"})
	asWorker := w.as(w.token(t, worker.Id))

	listed, err := asWorker.ListTools(ctx, connect.NewRequest(&v1.ListToolsRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	about := map[string]string{}
	for _, c := range listed.Msg.Connectors {
		about[c.Name] = c.About
	}
	if listed.Msg.ClaudeaiConnectors != "claude.ai" || len(about) != 3 || about["claude.ai Gmail"] != "read, search and draft email" ||
		about["claude.ai Google Drive"] != "the team's drive" || about["claude.ai Devflow"] != "" {
		t.Fatalf("connectors: %+v (%v)", listed.Msg.Connectors, about)
	}

	servers, err := asWorker.ListMCPServers(ctx, connect.NewRequest(&v1.ListMCPServersRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	for _, s := range servers.Msg.Servers {
		if s.Scope == "claude.ai" {
			seen = append(seen, s.Name)
		}
	}
	if !slices.Equal(seen, testConnectors) {
		t.Errorf("mesh tools servers lists connectors %v, want %v", seen, testConnectors)
	}

	_, err = asWorker.AddTools(ctx, connect.NewRequest(&v1.AddToolsRequest{Names: []string{"slack"}}))
	if code(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), "Gmail, Google Drive, Devflow") {
		t.Errorf("an unknown name's error should offer the connectors: %v", err)
	}
}

// One connector's name adds just that connector (the user's whole MCP config loads beside it, the others denied),
// and the result says so.
func TestAddingAConnectorByNameAddsJustThatOneAndSaysSo(t *testing.T) {
	t.Parallel()
	w := startReopen(t)
	w.userConnectors(t, []string{"sentry"}, testConnectors)
	ctx := context.Background()
	run := startRun(t, w.device.Mesh, "")
	_, asLead := w.root(t, run.Id)
	worker := w.spawnUnder(t, asLead, "ui", &v1.SpawnAgentRequest{About: "test worker", Repo: gitRepo(t), Tier: "mid", Task: "inspect"})
	asWorker := w.as(w.token(t, worker.Id))

	res, err := asWorker.AddTools(ctx, connect.NewRequest(&v1.AddToolsRequest{Names: []string{"gmail"}, Next: "read the mail"}))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Msg.Added, []string{"Gmail"}) || len(res.Msg.Notes) != 1 || !strings.Contains(res.Msg.Notes[0], "has no flag of its own") {
		t.Fatalf("added=%v notes=%v", res.Msg.Added, res.Msg.Notes)
	}
	back := w.waitReopened(t, worker.Id, worker.TerminalId)
	if back.McpAll || len(back.McpConnectors) != 1 || !strings.Contains(back.McpConnectors[0], "Gmail") {
		t.Errorf("McpConnectors after adding a connector: %v (all %v)", back.McpConnectors, back.McpAll)
	}
	launches := w.launches(t, back.SessionId)
	if _, _, strict := leanArgs(launches[len(launches)-1]); strict {
		t.Error("--strict-mcp-config is still there after adding a connector")
	}
}

// A connector's name is accepted the way `claude.ai` is, at spawn and on resume, and kept out of the server list.
func TestSpawnAndResumeAcceptConnectorNamesAsMCP(t *testing.T) {
	t.Parallel()
	w := startReopen(t)
	w.userConnectors(t, []string{"sentry", "playwright"}, testConnectors)
	w.set(t, "claude.mcp_exclusive", []any{}) // a connector takes the exclusive servers too: none, so the three can coexist
	ctx := context.Background()
	run := startRun(t, w.device.Mesh, "")
	_, asLead := w.root(t, run.Id)
	for slug, mcp := range map[string][]string{"mail": {"gmail"}, "all": {"claude.ai"}, "both": {"sentry", "Google Drive"}} {
		a := w.spawnUnder(t, asLead, slug, &v1.SpawnAgentRequest{About: "test worker", Repo: gitRepo(t), Tier: "mid", Task: "read my mail", Mcp: mcp})
		// A named connector is kept apart from the servers (by its full name); `claude.ai` itself means every
		// server and connector (McpAll, no connector list).
		wantAll := slug == "all"
		var wantConnectors []string
		switch slug {
		case "mail":
			wantConnectors = []string{"claude.ai Gmail"}
		case "both":
			wantConnectors = []string{"claude.ai Google Drive"}
		}
		if a.McpAll != wantAll || !slices.Equal(a.McpConnectors, wantConnectors) || slices.Contains(a.Mcp, "gmail") || slices.Contains(a.Mcp, "claude.ai") || slices.Contains(a.Mcp, "Google Drive") {
			t.Errorf("--mcp %v: McpAll=%v Mcp=%v McpConnectors=%v", mcp, a.McpAll, a.Mcp, a.McpConnectors)
		}
		if slug == "both" && !slices.Equal(a.Mcp, []string{"sentry"}) {
			t.Errorf("--mcp sentry,Google Drive keeps the server: %v", a.Mcp)
		}
		launches := w.launches(t, a.SessionId)
		if len(launches) == 0 {
			t.Fatalf("%s never launched", slug)
		}
		if _, _, strict := leanArgs(launches[len(launches)-1]); strict {
			t.Errorf("--mcp %v: the launch is still strict about MCP", mcp)
		}
	}

	// An unknown name is still refused, and says what exists.
	_, err := asLead.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker", Repo: gitRepo(t), Slug: "nope", Tier: "mid", Task: "x", Mcp: []string{"slack"}}))
	if code(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), "claude.ai connectors: `claude.ai`, Gmail") {
		t.Errorf("unknown --mcp name: %v", err)
	}

	// A connector takes the exclusive servers with it: the agents above hold playwright now, so another is refused.
	w.set(t, "claude.mcp_exclusive", []any{"playwright"})
	_, err = asLead.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker", Repo: gitRepo(t), Slug: "mail-2", Tier: "mid", Task: "x", Mcp: []string{"gmail"}}))
	if code(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "playwright") {
		t.Errorf("--mcp gmail while another agent's connectors hold playwright: %v", err)
	}

	// Nothing to add when every server loads already.
	w.set(t, "claude.mcp", "inherit")
	_, err = asLead.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker", Repo: gitRepo(t), Slug: "inh", Tier: "mid", Task: "x", Mcp: []string{"gmail"}}))
	if code(err) != connect.CodeFailedPrecondition {
		t.Errorf("--mcp gmail with claude.mcp inherit: %v", err)
	}
}

// The first doorbell of a lean Claude agent names the MCP servers and connectors it runs without, and says to add
// what the task needs without asking; nothing when none is cut.
func TestTheFirstDoorbellNamesTheCutServersAndConnectors(t *testing.T) {
	t.Parallel()
	share := t.TempDir()
	w, log := boxWorld(t, map[string]string{}, func(c *daemon.AgentConfig) { c.Share = share })
	w.userConnectors(t, []string{"sentry"}, testConnectors)
	run := startRun(t, w.device.Mesh, "")
	res, err := w.device.Mesh.SpawnAgent(context.Background(), connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker",
		RunId: run.Id, Repo: gitRepo(t), Slug: "chat", Role: v1.AgentRole_AGENT_ROLE_ROOT, Kind: "claude", Plain: true}))
	if err != nil {
		t.Fatal(err)
	}
	send(t, w.device.Mesh, res.Msg.Agent.Id, v1.MessageType_MESSAGE_TYPE_INFO, "a note from the user")
	waitFor(t, "the doorbell", func() bool { return len(doorbells(lines(t, log))) >= 1 })
	d := doorbells(lines(t, log))[0]
	for _, want := range []string{"to save cost, not for security", "without asking", "mesh tools add", "MCP servers a worker lacks: sentry.",
		"claude.ai connectors a worker lacks (a name turns one on alone, with the user's whole MCP config): Gmail, Google Drive, Devflow."} {
		if !strings.Contains(d, want) {
			t.Errorf("the doorbell %q lacks %q", d, want)
		}
	}
	if strings.Contains(d, "secret-sentry") || strings.Contains(d, "sentry-cmd") {
		t.Errorf("the doorbell leaks a server's config: %q", d)
	}
}

// A resume with a connector's name keeps the servers apart from it, turns on that connector, and says so.
func TestResumeWithAConnectorNameTurnsOnThatConnectorAndSaysSo(t *testing.T) {
	t.Parallel()
	w := startReopen(t)
	w.userConnectors(t, []string{"sentry"}, testConnectors)
	w.set(t, "claude.mcp_exclusive", []any{})
	ctx := context.Background()
	run := startRun(t, w.device.Mesh, "")
	_, asLead := w.root(t, run.Id)
	a := w.spawnUnder(t, asLead, "ui", &v1.SpawnAgentRequest{About: "test worker", Repo: gitRepo(t), Tier: "mid", Task: "inspect"})
	if _, err := asLead.RetireAgent(ctx, connect.NewRequest(&v1.RetireAgentRequest{Agent: a.Id})); err != nil {
		t.Fatal(err)
	}
	res, err := asLead.ResumeAgent(ctx, connect.NewRequest(&v1.ResumeAgentRequest{Agent: a.Id, Task: "read my mail", Mcp: []string{"sentry", "gmail"}}))
	if err != nil {
		t.Fatal(err)
	}
	if res.Msg.Agent.McpAll || !slices.Equal(res.Msg.Agent.Mcp, []string{"sentry"}) || !slices.Equal(res.Msg.Agent.McpConnectors, []string{"claude.ai Gmail"}) || !strings.Contains(strings.Join(res.Msg.Notes, " "), "has no flag of its own") {
		t.Errorf("resume --mcp sentry,gmail: McpAll=%v Mcp=%v McpConnectors=%v notes=%v", res.Msg.Agent.McpAll, res.Msg.Agent.Mcp, res.Msg.Agent.McpConnectors, res.Msg.Notes)
	}
}

// A spawn with a connector name takes the exclusive servers with it: refused while another agent holds one, and
// concurrent spawns cannot both get them (the check is repeated inside the spawn's transaction, on the same lease names).
func TestConnectorSpawnsAreSerializedOnTheExclusiveServers(t *testing.T) {
	t.Parallel()
	w := startReopen(t)
	w.userConnectors(t, []string{"playwright"}, testConnectors) // claude.mcp_exclusive defaults to playwright
	run := startRun(t, w.device.Mesh, "")
	_, asLead := w.root(t, run.Id)
	spawn := func(slug string, mcp []string) error {
		_, err := asLead.SpawnAgent(context.Background(), connect.NewRequest(&v1.SpawnAgentRequest{RunId: run.Id, Slug: slug, About: "test worker", Repo: gitRepo(t), Tier: "mid", Task: "x", Mcp: mcp}))
		return err
	}
	holder := w.spawnUnder(t, asLead, "holder", &v1.SpawnAgentRequest{About: "test worker", Repo: gitRepo(t), Tier: "mid", Task: "x", Mcp: []string{"playwright"}})
	if err := spawn("claude-ai", []string{"claude.ai"}); err == nil || !strings.Contains(err.Error(), "playwright") {
		t.Errorf("--mcp claude.ai while another agent holds playwright: %v", err)
	}
	// Free the lease, then race four connector spawns: exactly one may hold the exclusive set.
	if _, err := asLead.RetireAgent(context.Background(), connect.NewRequest(&v1.RetireAgentRequest{Agent: holder.Id})); err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		go func(i int) { errs <- spawn("racer"+string(rune('a'+i)), []string{"gmail"}) }(i)
	}
	ok := 0
	for i := 0; i < 4; i++ {
		if err := <-errs; err == nil {
			ok++
		}
	}
	if ok != 1 {
		t.Errorf("%d of 4 concurrent connector spawns got the exclusive set, want exactly 1", ok)
	}
}
