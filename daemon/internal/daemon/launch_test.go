package daemon_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// spawnWith starts a worker in repo with a spawn's own launch arguments (nil: none given) and waits for it to idle.
func (w *reopenWorld) spawnWith(t *testing.T, run, repo, slug string, launch *v1.LaunchArgs) (*v1.Agent, error) {
	t.Helper()
	res, err := w.device.Mesh.SpawnAgent(context.Background(), connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker",
		Meta: meta("spawn-" + slug), RunId: run, Repo: repo, Slug: slug, Tier: "mid", Launch: launch}))
	if err != nil {
		return nil, err
	}
	return w.waitState(res.Msg.Agent.Id, v1.AgentState_AGENT_STATE_IDLE), nil
}

// lastLaunch is the newest launch of a conversation.
func (w *reopenWorld) lastLaunch(t *testing.T, session string) []string {
	t.Helper()
	all := w.launches(t, session)
	if len(all) == 0 {
		t.Fatalf("no launch of %s", session)
	}
	return all[len(all)-1]
}

// exitAgent types /exit until the agent has exited: a resumed agent shows idle a moment before its box takes input, and
// the first /exit can land in that gap.
func (w *reopenWorld) exitAgent(t *testing.T, a *v1.Agent) {
	t.Helper()
	for try := 0; try < 6; try++ {
		w.typeInto(a, "/exit\r")
		for i := 0; i < 30; i++ {
			if w.agent(a.Id).State == v1.AgentState_AGENT_STATE_EXITED {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	w.waitState(a.Id, v1.AgentState_AGENT_STATE_EXITED)
}

func TestAnAgentKeepsItsLaunchArgumentsThroughASwitchAndAResume(t *testing.T) {
	w := startReopen(t)
	ctx := context.Background()
	run := startRun(t, w.device.Mesh, "")
	a, err := w.spawnWith(t, run.Id, gitRepo(t), "chrome", &v1.LaunchArgs{Args: []string{"--chrome", "--add-dir", "/tmp"}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a.LaunchArgs, []string{"--chrome", "--add-dir", "/tmp"}) {
		t.Fatalf("the agent's launch arguments %v", a.LaunchArgs)
	}
	first := w.lastLaunch(t, a.SessionId)
	if got := first[len(first)-3:]; !slices.Equal(got, []string{"--chrome", "--add-dir", "/tmp"}) {
		t.Errorf("the spawn's argv ends %v: %v", got, first)
	}

	// A model switch reopens it with the same arguments, last.
	if _, err := w.device.Mesh.SwitchAgent(ctx, connect.NewRequest(&v1.SwitchAgentRequest{Agent: a.Id, Model: "opus"})); err != nil {
		t.Fatal(err)
	}
	b := w.waitReopened(t, a.Id, a.TerminalId)
	if got := w.lastLaunch(t, a.SessionId); !slices.Equal(got[len(got)-3:], []string{"--chrome", "--add-dir", "/tmp"}) {
		t.Errorf("the reopen's argv %v", got)
	}

	// Launch arguments alone restart it in its conversation, on the model it had, with a message-free change of args.
	sw, err := w.device.Mesh.SwitchAgent(ctx, connect.NewRequest(&v1.SwitchAgentRequest{Agent: a.Id, Launch: &v1.LaunchArgs{Args: []string{"--chrome"}}}))
	if err != nil {
		t.Fatal(err)
	}
	if sw.Msg.Reopen.Why != "launch" || sw.Msg.Reopen.Model != b.Model {
		t.Errorf("the reopen %v", sw.Msg.Reopen)
	}
	c := w.waitReopened(t, a.Id, b.TerminalId)
	if !slices.Equal(c.LaunchArgs, []string{"--chrome"}) || c.Model != b.Model {
		t.Errorf("after the launch switch %v (model was %s)", c, b.Model)
	}
	if got := w.lastLaunch(t, a.SessionId); got[len(got)-1] != "--chrome" || slices.Contains(got, "--add-dir") {
		t.Errorf("the launch switch's argv %v", got)
	}
	if _, err := w.device.Mesh.SwitchAgent(ctx, connect.NewRequest(&v1.SwitchAgentRequest{Agent: a.Id, Launch: &v1.LaunchArgs{Args: []string{"--chrome"}}})); code(err) != connect.CodeFailedPrecondition {
		t.Errorf("the same arguments again: %v", err)
	}

	// A resume keeps them, and replaces them when it names some (an empty list clears them).
	waitFor(t, "the restart message delivered", func() bool { return w.delivered(t, a.Id, sw.Msg.Message.Id) })
	w.exitAgent(t, c)
	rr, err := w.device.Mesh.ResumeAgent(ctx, connect.NewRequest(&v1.ResumeAgentRequest{Agent: a.Id}))
	if err != nil {
		t.Fatal(err)
	}
	d := w.waitReopened(t, a.Id, c.TerminalId)
	if rr.Msg.Message != nil {
		waitFor(t, "the resume message delivered", func() bool { return w.delivered(t, a.Id, rr.Msg.Message.Id) })
	}
	if !slices.Equal(d.LaunchArgs, []string{"--chrome"}) || w.lastLaunch(t, a.SessionId)[len(w.lastLaunch(t, a.SessionId))-1] != "--chrome" {
		t.Errorf("after the resume %v", d.LaunchArgs)
	}
	w.exitAgent(t, d)
	if _, err := w.device.Mesh.ResumeAgent(ctx, connect.NewRequest(&v1.ResumeAgentRequest{Agent: a.Id, Launch: &v1.LaunchArgs{}})); err != nil {
		t.Fatal(err)
	}
	e := w.waitReopened(t, a.Id, d.TerminalId)
	if len(e.LaunchArgs) != 0 || slices.Contains(w.lastLaunch(t, a.SessionId), "--chrome") {
		t.Errorf("after a resume with none: %v, argv %v", e.LaunchArgs, w.lastLaunch(t, a.SessionId))
	}
}

func TestTheDaemonRefusesALaunchArgumentItOwns(t *testing.T) {
	w := startReopen(t)
	ctx := context.Background()
	run := startRun(t, w.device.Mesh, "")
	for _, arg := range []string{"--model", "--model=haiku", "--resume", "--dangerously-skip-permissions", "--permission-mode=plan", "--plugin-dir", "--settings", "-p"} {
		_, err := w.spawnWith(t, run.Id, gitRepo(t), "own", &v1.LaunchArgs{Args: []string{arg}})
		if code(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), "set by the mesh") {
			t.Errorf("spawn with %s: %v", arg, err)
		}
	}
	a, err := w.spawnWith(t, run.Id, gitRepo(t), "fine", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.device.Mesh.SwitchAgent(ctx, connect.NewRequest(&v1.SwitchAgentRequest{Agent: a.Id, Launch: &v1.LaunchArgs{Args: []string{"--session-id", "x"}}})); code(err) != connect.CodeInvalidArgument {
		t.Errorf("a switch with --session-id: %v", err)
	}
	// The settings refuse them too, so a default can't smuggle one in.
	if _, err := w.device.Mesh.SetSetting(ctx, connect.NewRequest(&v1.SetSettingRequest{Key: "launch.args.claude", Value: val(t, []any{"--model", "opus"})})); err == nil {
		t.Errorf("launch.args.claude took --model")
	}
	if _, err := w.device.Mesh.SetSetting(ctx, connect.NewRequest(&v1.SetSettingRequest{Key: "launch.projects",
		Value: val(t, map[string]any{"web": map[string]any{"claude": []any{"--effort=max"}}})})); err == nil {
		t.Errorf("launch.projects took --effort")
	}
}

func TestANewAgentTakesItsProjectsLaunchArgumentsThenTheHosts(t *testing.T) {
	w := startReopen(t)
	ctx := context.Background()
	run := startRun(t, w.device.Mesh, "")
	repo, other := gitRepo(t), gitRepo(t)
	w.set(t, "launch.args.claude", []any{"--host-default"})
	w.set(t, "launch.projects", map[string]any{repo: map[string]any{"claude": []any{"--project-own"}}})
	ends := func(slug, repo string, launch *v1.LaunchArgs) []string {
		a, err := w.spawnWith(t, run.Id, repo, slug, launch)
		if err != nil {
			t.Fatal(err)
		}
		got := w.lastLaunch(t, a.SessionId)
		var extra []string
		for _, x := range got {
			if strings.HasPrefix(x, "--host-") || strings.HasPrefix(x, "--project-") || strings.HasPrefix(x, "--spawn-") {
				extra = append(extra, x)
			}
		}
		return extra
	}
	if got := ends("proj", repo, nil); !slices.Equal(got, []string{"--project-own"}) {
		t.Errorf("a project with its own entry: %v", got)
	}
	if got := ends("host", other, nil); !slices.Equal(got, []string{"--host-default"}) {
		t.Errorf("a project with none: %v", got)
	}
	if got := ends("spawn", repo, &v1.LaunchArgs{Args: []string{"--spawn-own"}}); !slices.Equal(got, []string{"--spawn-own"}) {
		t.Errorf("the spawn's own: %v", got)
	}
	if got := ends("none", repo, &v1.LaunchArgs{}); len(got) != 0 {
		t.Errorf("a spawn that asked for none: %v", got)
	}
	_ = ctx
}

func TestAClaudeAgentWithAnAddedFolderLoadsItsRules(t *testing.T) {
	envLog := filepath.Join(t.TempDir(), "env.jsonl")
	w := startReopen(t, func(c *daemon.AgentConfig) { c.Env["FAKECLAUDE_ENV_LOG"] = envLog })
	run := startRun(t, w.device.Mesh, "")
	a, err := w.spawnWith(t, run.Id, gitRepo(t), "group", &v1.LaunchArgs{Args: []string{"--add-dir", "/tmp"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := envOf(t, envLog, a.Id)["CLAUDE_CODE_ADDITIONAL_DIRECTORIES_CLAUDE_MD"]; got != "1" {
		t.Errorf("an added folder's CLAUDE.md is not loaded: %q", got)
	}
	b, err := w.spawnWith(t, run.Id, gitRepo(t), "single", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := envOf(t, envLog, b.Id)["CLAUDE_CODE_ADDITIONAL_DIRECTORIES_CLAUDE_MD"]; ok {
		t.Errorf("an agent with no added folder got the variable")
	}
}

// A super project's agent runs in a scratch repo naming each member and its rules, its CLI gets each member as a
// folder, it keeps them through a reopen, and neither the scratch repo nor the setup one is listed as a project.
func TestASuperProjectAgentRunsInItsOwnFolderWithEachMemberAdded(t *testing.T) {
	envLog := filepath.Join(t.TempDir(), "env.jsonl")
	w := startReopen(t, func(c *daemon.AgentConfig) { c.Env["FAKECLAUDE_ENV_LOG"] = envLog })
	ctx := context.Background()
	run := startRun(t, w.device.Mesh, "")
	a, b := gitRepo(t), gitRepo(t)
	writeFile(t, filepath.Join(a, "CLAUDE.md"), "rules of a\n", 0o644)
	w.set(t, "projects.groups", map[string]any{"shop": []any{a, b}})

	res, err := w.device.Mesh.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker", RunId: run.Id,
		Group: "shop", Slug: "all", Role: v1.AgentRole_AGENT_ROLE_ROOT, Kind: "claude", Plain: true}))
	if err != nil {
		t.Fatal(err)
	}
	ag := w.waitState(res.Msg.Agent.Id, v1.AgentState_AGENT_STATE_IDLE)
	if !strings.HasSuffix(ag.Repo, "/groups/shop") || !slices.Equal(ag.LaunchArgs, []string{"--add-dir", a, "--add-dir", b}) {
		t.Fatalf("repo %s, launch %v", ag.Repo, ag.LaunchArgs)
	}
	rules, err := os.ReadFile(filepath.Join(ag.Worktree, "AGENTS.md"))
	if err != nil || !strings.Contains(string(rules), filepath.Join(a, "CLAUDE.md")) || !strings.Contains(string(rules), b) {
		t.Errorf("the group's AGENTS.md: %q %v", rules, err)
	}
	if got := envOf(t, envLog, ag.Id)["CLAUDE_CODE_ADDITIONAL_DIRECTORIES_CLAUDE_MD"]; got != "1" {
		t.Errorf("member rules are not loaded: %q", got)
	}
	if _, err := w.device.Mesh.SwitchAgent(ctx, connect.NewRequest(&v1.SwitchAgentRequest{Agent: ag.Id, Model: "opus"})); err != nil {
		t.Fatal(err)
	}
	re := w.waitReopened(t, ag.Id, ag.TerminalId)
	if got := w.lastLaunch(t, ag.SessionId); !slices.Contains(got, b) {
		t.Errorf("a reopen lost the members: %v", got)
	}
	// New launch arguments replace the user's, never the member folders the group gave the agent.
	if _, err := w.device.Mesh.SwitchAgent(ctx, connect.NewRequest(&v1.SwitchAgentRequest{Agent: ag.Id, Launch: &v1.LaunchArgs{Args: []string{"--chrome"}}})); err != nil {
		t.Fatal(err)
	}
	re = w.waitReopened(t, ag.Id, re.TerminalId)
	if want := []string{"--chrome", "--add-dir", a, "--add-dir", b}; !slices.Equal(re.LaunchArgs, want) {
		t.Errorf("after a launch switch %v, want %v", re.LaunchArgs, want)
	}
	if got := w.lastLaunch(t, ag.SessionId); !slices.Contains(got, b) || !slices.Contains(got, "--chrome") {
		t.Errorf("the launch switch's argv lost the members: %v", got)
	}
	if got := envOf(t, envLog, ag.Id)["CLAUDE_CODE_ADDITIONAL_DIRECTORIES_CLAUDE_MD"]; got != "1" {
		t.Errorf("member rules are not loaded after the launch switch: %q", got)
	}

	// A spawn that is refused (a run that is not there) makes no scratch repo.
	w.set(t, "projects.groups", map[string]any{"shop": []any{a, b}, "other": []any{a, b}})
	if _, err := w.device.Mesh.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker", RunId: "nope", Group: "other", Slug: "x", Role: v1.AgentRole_AGENT_ROLE_ROOT, Kind: "claude", Plain: true})); err == nil {
		t.Error("a spawn into a run that is not there was taken")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(ag.Repo), "other")); err == nil {
		t.Error("a refused spawn left a scratch repo behind")
	}

	// Refusals: a repo with a group, an unknown group.
	for name, req := range map[string]*v1.SpawnAgentRequest{
		"a repo too": {Group: "shop", Repo: a},
		"unknown":    {Group: "nope"},
	} {
		req.About, req.RunId, req.Slug = "test worker", run.Id, "x"
		if _, err := w.device.Mesh.SpawnAgent(ctx, connect.NewRequest(req)); err == nil {
			t.Errorf("%s was taken", name)
		}
	}

	projects, err := w.device.Mesh.ListProjects(ctx, connect.NewRequest(&v1.ListProjectsRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range projects.Msg.Projects {
		if strings.Contains(p.Path, "/groups/") || strings.HasSuffix(p.Path, "/setup") {
			t.Errorf("a scratch repo is listed as a project: %s", p.Path)
		}
	}
}

// Claude Code stops an agent's background commands with SIGTERM when the host is low on memory, killing a gate the
// queue admitted: a mesh agent launches with that off unless `claude.bg_shell_reaper` is true. Other agents get nothing.
func TestAClaudeAgentLaunchesWithClaudesBackgroundShellReaperOffUnlessTheSettingIsOn(t *testing.T) {
	t.Parallel()
	const reap = "CLAUDE_CODE_DISABLE_BG_SHELL_PRESSURE_REAP"
	envLog := filepath.Join(t.TempDir(), "env.jsonl")
	w := startReopen(t, func(c *daemon.AgentConfig) { c.Env["FAKECLAUDE_ENV_LOG"] = envLog })
	run := startRun(t, w.device.Mesh, "")
	a, err := w.spawnWith(t, run.Id, gitRepo(t), "group", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := envOf(t, envLog, a.Id)[reap]; got != "1" {
		t.Errorf("the default launch leaves Claude's reaper on: %s=%q", reap, got)
	}
	w.set(t, "claude.bg_shell_reaper", true)
	b, err := w.spawnWith(t, run.Id, gitRepo(t), "single", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := envOf(t, envLog, b.Id)[reap]; ok {
		t.Errorf("claude.bg_shell_reaper=true still sets %s=%q", reap, got)
	}
}

// The user's gate settings reach every agent through its launch env: the protocol reads AGENT_MESH_GATES_WHEN, a repo's
// check scripts GATES_SCOPE. Defaults: once, relevant.
func TestEveryAgentLaunchesWithTheGateSettingsInItsEnv(t *testing.T) {
	t.Parallel()
	envLog := filepath.Join(t.TempDir(), "env.jsonl")
	w := startReopen(t, func(c *daemon.AgentConfig) { c.Env["FAKECLAUDE_ENV_LOG"] = envLog })
	run := startRun(t, w.device.Mesh, "")
	a, err := w.spawnWith(t, run.Id, gitRepo(t), "group", nil)
	if err != nil {
		t.Fatal(err)
	}
	env := envOf(t, envLog, a.Id)
	if env["AGENT_MESH_GATES_WHEN"] != "once" || env["GATES_SCOPE"] != "relevant" {
		t.Errorf("the default launch has AGENT_MESH_GATES_WHEN=%q GATES_SCOPE=%q, want once and relevant", env["AGENT_MESH_GATES_WHEN"], env["GATES_SCOPE"])
	}
	w.set(t, "gates.when", "every")
	w.set(t, "gates.scope", "full")
	b, err := w.spawnWith(t, run.Id, gitRepo(t), "single", nil)
	if err != nil {
		t.Fatal(err)
	}
	env = envOf(t, envLog, b.Id)
	if env["AGENT_MESH_GATES_WHEN"] != "every" || env["GATES_SCOPE"] != "full" {
		t.Errorf("after the settings changed: AGENT_MESH_GATES_WHEN=%q GATES_SCOPE=%q, want every and full", env["AGENT_MESH_GATES_WHEN"], env["GATES_SCOPE"])
	}
}
