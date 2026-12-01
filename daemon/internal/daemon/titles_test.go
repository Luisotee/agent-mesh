package daemon_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// titleCLI stands for the headless `claude -p` that names a run: it records each call and answers like the CLI's
// `--output-format json`.
type titleCLI struct {
	mu     sync.Mutex
	calls  [][]string
	envs   []map[string]string
	answer string
}

func (c *titleCLI) run(_ context.Context, argv []string, env map[string]string, _ string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, argv)
	c.envs = append(c.envs, env)
	return `{"result":` + strings.TrimSpace(strings.ReplaceAll(`"`+c.answer+`"`, "\n", `\n`)) + `,"is_error":false}`, nil
}

func (c *titleCLI) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.calls)
}

func (w *reopenWorld) runOf(t *testing.T, id string) *v1.Run {
	t.Helper()
	res, err := w.device.Mesh.ListRuns(context.Background(), connect.NewRequest(&v1.ListRunsRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res.Msg.Runs {
		if r.Id == id {
			return r
		}
	}
	t.Fatalf("no run %s", id)
	return nil
}

func startTitled(t *testing.T) (*reopenWorld, *titleCLI) {
	cli := &titleCLI{answer: "Fix the login redirect"}
	return startReopen(t, func(c *daemon.AgentConfig) { c.RunCLI = cli.run }), cli
}

func (w *reopenWorld) autoRun(t *testing.T) *v1.Run {
	t.Helper()
	res, err := w.device.Mesh.StartRun(context.Background(), connect.NewRequest(&v1.StartRunRequest{Meta: meta(""), Title: "fix the login", AutoTitle: true}))
	if err != nil {
		t.Fatal(err)
	}
	if res.Msg.Run.TitleSource != "auto" {
		t.Fatalf("title source %q", res.Msg.Run.TitleSource)
	}
	return res.Msg.Run
}

func TestALeadsTaskNamesItsRunWithASmallModel(t *testing.T) {
	w, cli := startTitled(t)
	run := w.autoRun(t)
	if _, err := w.device.Mesh.SpawnAgent(context.Background(), connect.NewRequest(&v1.SpawnAgentRequest{About: "lead", RunId: run.Id,
		Repo: gitRepo(t), Slug: "lead", Role: v1.AgentRole_AGENT_ROLE_ROOT, Tier: "strong", Task: "Users land on /home after login, not where they came from"})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the AI title", func() bool { return w.runOf(t, run.Id).Title == "Fix the login redirect" })
	if got := w.runOf(t, run.Id).TitleSource; got != "ai" {
		t.Errorf("title source %q, want ai", got)
	}
	argv := cli.calls[0]
	if i := slices.Index(argv, "--"); i < 0 || i != len(argv)-2 || !strings.HasPrefix(argv[i+1], "Users land") {
		t.Errorf("the text is not the last argument after --: %v", argv)
	}
	for _, want := range []string{"-p", "--tools", "--setting-sources", "--strict-mcp-config", "--no-session-persistence"} {
		if !slices.Contains(argv, want) {
			t.Errorf("argv lacks %s: %v", want, argv)
		}
	}
	if i := slices.Index(argv, "--model"); i < 0 || argv[i+1] != "haiku" {
		t.Errorf("with no Go key the model is Haiku: %v", argv)
	}
	for k := range cli.envs[0] {
		if strings.HasPrefix(k, "AGENT_MESH_") {
			t.Errorf("the title turn carries %s", k)
		}
	}
}

func TestAUserRenameIsNeverReplacedByATitle(t *testing.T) {
	w, cli := startTitled(t)
	run := w.autoRun(t)
	if _, err := w.device.Mesh.RenameRun(context.Background(), connect.NewRequest(&v1.RenameRunRequest{Meta: meta(""), RunId: run.Id, Title: "Mine"})); err != nil {
		t.Fatal(err)
	}
	if got := w.runOf(t, run.Id); got.Title != "Mine" || got.TitleSource != "user" {
		t.Fatalf("after a rename: %q (%s)", got.Title, got.TitleSource)
	}
	if _, err := w.device.Mesh.SpawnAgent(context.Background(), connect.NewRequest(&v1.SpawnAgentRequest{About: "lead", RunId: run.Id,
		Repo: gitRepo(t), Slug: "lead", Role: v1.AgentRole_AGENT_ROLE_ROOT, Tier: "strong", Task: "do it"})); err != nil {
		t.Fatal(err)
	}
	if n := cli.count(); n != 0 {
		t.Errorf("a renamed run was sent to the model %d times", n)
	}
	if got := w.runOf(t, run.Id); got.Title != "Mine" {
		t.Errorf("title %q", got.Title)
	}
}

func TestTitlesOffKeepsTheFirstLineAndAPlainRunIsNeverSent(t *testing.T) {
	w, cli := startTitled(t)
	w.set(t, "titles.model", "off")
	run := w.autoRun(t)
	if _, err := w.device.Mesh.SpawnAgent(context.Background(), connect.NewRequest(&v1.SpawnAgentRequest{About: "lead", RunId: run.Id,
		Repo: gitRepo(t), Slug: "lead", Role: v1.AgentRole_AGENT_ROLE_ROOT, Tier: "strong", Task: "do it"})); err != nil {
		t.Fatal(err)
	}
	// A run started without auto_title is not named either.
	plain := startRun(t, w.device.Mesh, "")
	if _, err := w.device.Mesh.SpawnAgent(context.Background(), connect.NewRequest(&v1.SpawnAgentRequest{About: "lead", RunId: plain.Id,
		Repo: gitRepo(t), Slug: "lead2", Role: v1.AgentRole_AGENT_ROLE_ROOT, Tier: "strong", Task: "other"})); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // a title pass would have run by now
	if n := cli.count(); n != 0 {
		t.Errorf("the model ran %d times", n)
	}
	if got := w.runOf(t, run.Id).Title; got != "fix the login" {
		t.Errorf("title %q", got)
	}
}

func TestAPlainAgentsFirstMessageNamesItsRun(t *testing.T) {
	w, cli := startTitled(t)
	run := w.autoRun(t)
	res, err := w.device.Mesh.SpawnAgent(context.Background(), connect.NewRequest(&v1.SpawnAgentRequest{About: "chat", RunId: run.Id,
		Repo: gitRepo(t), Slug: "chat", Role: v1.AgentRole_AGENT_ROLE_ROOT, Kind: "claude", Plain: true}))
	if err != nil {
		t.Fatal(err)
	}
	w.waitState(res.Msg.Agent.Id, v1.AgentState_AGENT_STATE_IDLE)
	if n := cli.count(); n != 0 {
		t.Fatalf("a plain agent with no message was named (%d calls)", n)
	}
	if _, err := w.device.Mesh.PromptAgent(context.Background(), connect.NewRequest(&v1.PromptAgentRequest{Meta: meta(""),
		Agent: res.Msg.Agent.Id, Text: "why does login redirect to /home?"})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the AI title", func() bool { return w.runOf(t, run.Id).TitleSource == "ai" })
}
