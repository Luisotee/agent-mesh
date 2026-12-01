package daemon_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"
)

// addKnowledgeHost puts a host in the world's knowledge store, as the user's device would.
func addKnowledgeHost(t *testing.T, mesh interface {
	SetKnowledgeHost(context.Context, *connect.Request[v1.SetKnowledgeHostRequest]) (*connect.Response[v1.SetKnowledgeHostResponse], error)
}, name string) {
	t.Helper()
	_, err := mesh.SetKnowledgeHost(context.Background(), connect.NewRequest(&v1.SetKnowledgeHostRequest{Meta: meta("kh-" + name), Name: name,
		Address: "10.0.0.7", User: "ops", About: "the " + name + " box", Services: []*v1.KnowledgeService{{Name: "web", Port: 8080}}}))
	if err != nil {
		t.Fatal(err)
	}
}

// The user's knowledge store is told only to agents allowed to be told: workers and roots on Claude, agy, copilot and
// a paid OpenCode model get the commands in their brief, a free or unknown-cost model never does, and an agent that
// was told is not moved onto a free model. Everything is under the test's own HOME.
func TestKnowledgeReachesOnlyAgentsAllowedToBeTold(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	ctx := context.Background()
	addKnowledgeHost(t, w.device.Mesh, "vps")

	run := startRun(t, w.device.Mesh, "")
	_, asLead := w.root(t, run.Id)
	spawn := func(slug, kind, model string) *v1.Agent {
		t.Helper()
		tier := ""
		if model == "" {
			tier = "light"
		}
		res, err := asLead.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker", Repo: gitRepo(t),
			Slug: slug, Kind: kind, Model: model, Tier: tier}))
		if err != nil {
			t.Fatal(err)
		}
		return w.waitState(res.Msg.Agent.Id, v1.AgentState_AGENT_STATE_IDLE)
	}
	brief := func(a *v1.Agent) string {
		t.Helper()
		res, err := w.as(w.token(t, a.Id)).GetBrief(ctx, connect.NewRequest(&v1.GetBriefRequest{RunId: run.Id}))
		if err != nil {
			t.Fatal(err)
		}
		return res.Msg.Text
	}
	cases := []struct {
		slug, kind, model string
		told              bool
	}{
		{"cl", "claude", "", true},
		{"ag", "agy", "", true},
		{"paid", "opencode", "opencode/gpt-paid", true},
		{"free", "opencode", "opencode/beam-free", false},
	}
	agents := map[string]*v1.Agent{}
	for _, c := range cases {
		agents[c.slug] = spawn(c.slug, c.kind, c.model)
		got := strings.Contains(brief(agents[c.slug]), "mesh knowledge")
		if got != c.told {
			t.Errorf("%s (%s %q): told = %v, want %v", c.slug, c.kind, c.model, got, c.told)
		}
		// What the brief carries is the command, never what the store holds.
		if strings.Contains(brief(agents[c.slug]), "10.0.0.7") {
			t.Errorf("%s: the brief carries the store's contents", c.slug)
		}
	}
	if b := brief(agents["cl"]); !strings.Contains(b, "never copy") {
		t.Errorf("the brief line lacks the rule:\n%s", b)
	}

	// The same rule answers `mesh knowledge`: a holder reads, a free model is refused.
	read := func(a *v1.Agent) error {
		_, err := w.as(w.token(t, a.Id)).ListKnowledge(ctx, connect.NewRequest(&v1.ListKnowledgeRequest{}))
		return err
	}
	if err := read(agents["cl"]); err != nil {
		t.Errorf("a claude worker reads the store: %v", err)
	}
	if err := read(agents["free"]); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("a free-model agent reads the store: %v", err)
	}

	// A paid OpenCode agent that was told keeps off free models (the switch needs a conversation to reopen).
	agents["paid"] = w.opencodeTurn(t, agents["paid"], "hello")
	agents["free"] = w.opencodeTurn(t, agents["free"], "hello")
	_, err := w.device.Mesh.SwitchAgent(ctx, connect.NewRequest(&v1.SwitchAgentRequest{Agent: agents["paid"].Id, Model: "opencode/beam-free"}))
	if err == nil || !strings.Contains(err.Error(), "knowledge") {
		t.Errorf("a told agent moved onto a free model: %v", err)
	}
	// The free agent was never told, so it may go on as before (and to a paid model too).
	if _, err := w.device.Mesh.SwitchAgent(ctx, connect.NewRequest(&v1.SwitchAgentRequest{Agent: agents["free"].Id, Model: "opencode/gpt-paid"})); err != nil {
		t.Errorf("a free agent to a paid model: %v", err)
	}

	// With the store empty, nobody is told.
	if _, err := w.device.Mesh.DeleteKnowledgeHost(ctx, connect.NewRequest(&v1.DeleteKnowledgeHostRequest{Meta: meta("kd"), Name: "vps"})); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(brief(agents["cl"]), "mesh knowledge") {
		t.Error("the brief still names the store after it was emptied")
	}
	// The agent that was told stays off free models though the store is empty now: what it read is in its conversation.
	_, err = w.device.Mesh.SwitchAgent(ctx, connect.NewRequest(&v1.SwitchAgentRequest{Agent: agents["paid"].Id, Model: "opencode/beam-free"}))
	if err == nil || !strings.Contains(err.Error(), "knowledge") {
		t.Errorf("a told agent moved onto a free model after the store was emptied: %v", err)
	}
}

// An agent never changes what the others are pointed at: a worker's `mesh set private.files` is refused, and the
// settings that decide it are the user's (or the setup agent's).
func TestAnAgentCannotSetPrivateFilesOrThePreferencesFile(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	for _, key := range []string{"private.files", "preferences.file"} {
		var v any = []any{map[string]any{"path": "/etc/passwd"}}
		if key == "preferences.file" {
			v = "/etc/passwd"
		}
		_, err := w.asRoot.SetSetting(context.Background(), connect.NewRequest(&v1.SetSettingRequest{Meta: meta(""), Key: key, Value: val(t, v)}))
		if connect.CodeOf(err) != connect.CodePermissionDenied {
			t.Errorf("%s set by a root: want PermissionDenied, got %v", key, err)
		}
	}
	if _, err := w.asRoot.ResetSetting(context.Background(), connect.NewRequest(&v1.ResetSettingRequest{Meta: meta(""), Key: "private.files"})); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("reset by a root: %v", err)
	}
	// The user may.
	w.set(t, "private.files", []any{map[string]any{"path": "/etc/hosts"}})
}

// The daemon keeps a marked block in the user's own Claude and agy rules files while the host has a knowledge store,
// removes it when the store empties, and replaces the older private-files block; the rest of the file is untouched,
// and a CLI that isn't installed (no folder) gets none.
func TestTheKnowledgeBlockFollowsTheStoreInTheUsersRulesFiles(t *testing.T) {
	t.Parallel()
	w := startReopen(t)
	claudeMD := filepath.Join(w.home, ".claude", "CLAUDE.md")
	if err := os.MkdirAll(filepath.Dir(claudeMD), 0o700); err != nil {
		t.Fatal(err)
	}
	mine := "# my rules\n\nkeep this line\n"
	old := "<!-- agent-mesh:private:begin (managed by meshd from the private.files setting) -->\n- /srv/old.md\n<!-- agent-mesh:private:end -->\n"
	if err := os.WriteFile(claudeMD, []byte(mine+"\n"+old), 0o600); err != nil {
		t.Fatal(err)
	}
	read := func(p string) string { b, _ := os.ReadFile(p); return string(b) }

	addKnowledgeHost(t, w.device.Mesh, "vps")
	got := read(claudeMD)
	if !strings.HasPrefix(got, mine) || strings.Count(got, "agent-mesh:knowledge:begin") != 1 || !strings.Contains(got, "`mesh knowledge`") ||
		strings.Contains(got, "agent-mesh:private") || strings.Contains(got, "old.md") || strings.Contains(got, "10.0.0.7") {
		t.Errorf("claude's rules file:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(w.home, ".gemini", "AGENTS.md")); err == nil {
		t.Error("agy's rules file was created though its folder does not exist")
	}
	addKnowledgeHost(t, w.device.Mesh, "other")
	if got := read(claudeMD); strings.Count(got, "agent-mesh:knowledge:begin") != 1 {
		t.Errorf("a second entry doubled the block:\n%s", got)
	}

	for _, n := range []string{"vps", "other"} {
		if _, err := w.device.Mesh.DeleteKnowledgeHost(context.Background(), connect.NewRequest(&v1.DeleteKnowledgeHostRequest{Meta: meta("d" + n), Name: n})); err != nil {
			t.Fatal(err)
		}
	}
	if got := read(claudeMD); got != mine {
		t.Errorf("an empty store should leave the user's file as it was, got:\n%s", got)
	}
}

// The first doorbell of a process names the user's preferences file when it exists and, for an agent allowed to be
// told, the knowledge command; a free OpenCode agent's copy of the user's rules never carries the block or a line
// naming one of the older private files.
func TestTheFirstDoorbellAndTheOpenCodeCopyFollowThePointers(t *testing.T) {
	t.Parallel()
	share := t.TempDir()
	w, log := boxWorld(t, map[string]string{}, func(c *daemon.AgentConfig) { c.Share = share })
	prefs := filepath.Join(w.home, ".config", "agent-mesh-user", "PREFERENCES.md")
	if err := os.MkdirAll(filepath.Dir(prefs), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prefs, []byte("times in my local time\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	addKnowledgeHost(t, w.device.Mesh, "vps")
	run := startRun(t, w.device.Mesh, "")
	res, err := w.device.Mesh.SpawnAgent(context.Background(), connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker",
		RunId: run.Id, Repo: gitRepo(t), Slug: "chat", Role: v1.AgentRole_AGENT_ROLE_ROOT, Kind: "claude", Plain: true}))
	if err != nil {
		t.Fatal(err)
	}
	send(t, w.device.Mesh, res.Msg.Agent.Id, v1.MessageType_MESSAGE_TYPE_INFO, "a note from the user")
	waitFor(t, "the doorbell", func() bool { return len(doorbells(lines(t, log))) >= 1 })
	d := doorbells(lines(t, log))[0]
	for _, want := range []string{prefs, "`mesh knowledge`", "never copy"} {
		if !strings.Contains(d, want) {
			t.Errorf("the doorbell %q lacks %q", d, want)
		}
	}
}

func TestAFreeOpenCodeAgentsCopyOfTheUsersRulesLosesThePrivateFileLines(t *testing.T) {
	t.Parallel()
	argvLog := filepath.Join(t.TempDir(), "oc.jsonl")
	w := startReopen(t, func(c *daemon.AgentConfig) { c.Env["FAKEOPENCODE_ARGV_LOG"] = argvLog })
	servers := filepath.Join(w.home, "projects", "CLAUDE.md")
	rules := "general rule\n- servers are in " + servers + "\nother rule\n"
	if err := os.MkdirAll(filepath.Join(w.home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.home, ".claude", "CLAUDE.md"), []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
	w.set(t, "private.files", []any{map[string]any{"path": servers}}) // the older setting: only its lines are cut from a free agent's copy
	addKnowledgeHost(t, w.device.Mesh, "vps")                         // also writes the block into ~/.claude/CLAUDE.md
	ctx := context.Background()
	run := startRun(t, w.device.Mesh, "")
	_, asLead := w.root(t, run.Id)
	copyOf := func(slug, model string) string {
		t.Helper()
		res, err := asLead.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "test", Repo: gitRepo(t), Slug: slug, Kind: "opencode", Model: model}))
		if err != nil {
			t.Fatal(err)
		}
		w.waitState(res.Msg.Agent.Id, v1.AgentState_AGENT_STATE_IDLE)
		ls := readOpenCodeLaunches(t, argvLog)
		b, err := os.ReadFile(filepath.Join(ls[len(ls)-1].XdgConfig, "opencode", "AGENTS.md"))
		if err != nil {
			t.Fatalf("%s: %v", slug, err)
		}
		return string(b)
	}
	free := copyOf("free", "opencode/beam-free")
	if strings.Contains(free, servers) || strings.Contains(free, "agent-mesh:") || !strings.Contains(free, "general rule") || !strings.Contains(free, "other rule") {
		t.Errorf("a free agent's copy:\n%s", free)
	}
	paid := copyOf("paid", "opencode/gpt-paid")
	if strings.Contains(paid, "agent-mesh:") || !strings.Contains(paid, "general rule") {
		t.Errorf("a paid agent's copy keeps the daemon's block or loses the user's rules:\n%s", paid)
	}
}

// The paths in the older `private.files` are shown to the user (and the setup agent) only: an agent that lists the settings gets
// the default, so a model that was never told a file's path can't read it there.
func TestAnAgentListsPrivateFilesAsTheDefault(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	ctx := context.Background()
	w.set(t, "private.files", []any{map[string]any{"path": "/srv/servers.md", "about": "my servers"}})
	list := func(c interface {
		ListSettings(context.Context, *connect.Request[v1.ListSettingsRequest]) (*connect.Response[v1.ListSettingsResponse], error)
	}) string {
		t.Helper()
		res, err := c.ListSettings(ctx, connect.NewRequest(&v1.ListSettingsRequest{Prefix: "private."}))
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Msg.Settings) != 1 {
			t.Fatalf("settings: %v", res.Msg.Settings)
		}
		return res.Msg.Settings[0].Value.String()
	}
	if got := list(w.device.Mesh); !strings.Contains(got, "/srv/servers.md") {
		t.Errorf("the user sees %s", got)
	}
	if got := list(w.asRoot); strings.Contains(got, "servers.md") {
		t.Errorf("a root sees the paths: %s", got)
	}
}
