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

// The user's server info is a pointer (`private.files`) that only agents allowed to see it are told of: workers and
// roots on Claude, agy and a paid OpenCode model get the path in their brief, a free or unknown-cost model never does,
// and an agent that was told is not moved onto a free model. Everything is under the test's own HOME.
func TestPrivateFilesReachOnlyAgentsAllowedToSeeThem(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	ctx := context.Background()
	servers := filepath.Join(w.home, "projects", "CLAUDE.md")
	w.set(t, "private.files", []any{map[string]any{"path": servers, "about": "how to reach my servers"}})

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
		{"cp", "copilot", "", false}, // copilot only when an entry names it
	}
	agents := map[string]*v1.Agent{}
	for _, c := range cases {
		agents[c.slug] = spawn(c.slug, c.kind, c.model)
		got := strings.Contains(brief(agents[c.slug]), servers)
		if got != c.told {
			t.Errorf("%s (%s %q): told = %v, want %v", c.slug, c.kind, c.model, got, c.told)
		}
	}
	if b := brief(agents["cl"]); !strings.Contains(b, "how to reach my servers") || !strings.Contains(b, "never copy") {
		t.Errorf("the brief line lacks the about or the rule:\n%s", b)
	}

	// A paid OpenCode agent that was told keeps off free models (the switch needs a conversation to reopen).
	agents["paid"] = w.opencodeTurn(t, agents["paid"], "hello")
	agents["free"] = w.opencodeTurn(t, agents["free"], "hello")
	_, err := w.device.Mesh.SwitchAgent(ctx, connect.NewRequest(&v1.SwitchAgentRequest{Agent: agents["paid"].Id, Model: "opencode/beam-free"}))
	if err == nil || !strings.Contains(err.Error(), "private.files") {
		t.Errorf("a told agent moved onto a free model: %v", err)
	}
	// The free agent never got the pointer, so it may go on as before (and to a paid model too).
	if _, err := w.device.Mesh.SwitchAgent(ctx, connect.NewRequest(&v1.SwitchAgentRequest{Agent: agents["free"].Id, Model: "opencode/gpt-paid"})); err != nil {
		t.Errorf("a free agent to a paid model: %v", err)
	}

	// With no files listed, nobody is told.
	w.set(t, "private.files", []any{})
	if strings.Contains(brief(agents["cl"]), servers) {
		t.Error("the brief still names the file after it was taken off the list")
	}
	// The agent that was told stays off free models though the list is empty now: what it read is in its conversation.
	_, err = w.device.Mesh.SwitchAgent(ctx, connect.NewRequest(&v1.SwitchAgentRequest{Agent: agents["paid"].Id, Model: "opencode/beam-free"}))
	if err == nil || !strings.Contains(err.Error(), "private.files") {
		t.Errorf("a told agent moved onto a free model after the list was emptied: %v", err)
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

// The daemon keeps a marked block naming the files in the user's own Claude and agy rules files, rewritten with the
// setting and removed when it empties; the rest of the file is untouched, and a CLI that isn't installed (no folder)
// gets none.
func TestThePrivateFilesBlockFollowsTheSettingInTheUsersRulesFiles(t *testing.T) {
	t.Parallel()
	w := startReopen(t)
	claudeMD := filepath.Join(w.home, ".claude", "CLAUDE.md")
	if err := os.MkdirAll(filepath.Dir(claudeMD), 0o700); err != nil {
		t.Fatal(err)
	}
	mine := "# my rules\n\nkeep this line\n"
	if err := os.WriteFile(claudeMD, []byte(mine), 0o600); err != nil {
		t.Fatal(err)
	}
	read := func(p string) string { b, _ := os.ReadFile(p); return string(b) }

	w.set(t, "private.files", []any{
		map[string]any{"path": "/srv/servers.md", "about": "my servers"},
		map[string]any{"path": "/srv/agy-only.md", "kinds": []any{"agy"}},
	})
	got := read(claudeMD)
	if !strings.HasPrefix(got, mine) || !strings.Contains(got, "- /srv/servers.md: my servers") || strings.Contains(got, "agy-only") {
		t.Errorf("claude's rules file:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(w.home, ".gemini", "AGENTS.md")); err == nil {
		t.Error("agy's rules file was created though its folder does not exist")
	}

	w.set(t, "private.files", []any{map[string]any{"path": "/srv/other.md"}})
	if got := read(claudeMD); strings.Contains(got, "servers.md") || !strings.Contains(got, "/srv/other.md") || strings.Count(got, "agent-mesh:private:begin") != 1 {
		t.Errorf("after a change:\n%s", got)
	}

	w.set(t, "private.files", []any{})
	if got := read(claudeMD); got != mine {
		t.Errorf("an empty setting should leave the user's file as it was, got:\n%s", got)
	}
}

// The first doorbell of a process names the user's preferences file when it exists and, for an agent allowed to see
// them, the private files; a free OpenCode agent's copy of the user's rules never carries the block or a line naming
// a private file.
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
	servers := filepath.Join(w.home, "projects", "CLAUDE.md")
	w.set(t, "private.files", []any{map[string]any{"path": servers, "about": "my servers"}})
	run := startRun(t, w.device.Mesh, "")
	res, err := w.device.Mesh.SpawnAgent(context.Background(), connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker",
		RunId: run.Id, Repo: gitRepo(t), Slug: "chat", Role: v1.AgentRole_AGENT_ROLE_ROOT, Kind: "claude", Plain: true}))
	if err != nil {
		t.Fatal(err)
	}
	send(t, w.device.Mesh, res.Msg.Agent.Id, v1.MessageType_MESSAGE_TYPE_INFO, "a note from the user")
	waitFor(t, "the doorbell", func() bool { return len(doorbells(lines(t, log))) >= 1 })
	d := doorbells(lines(t, log))[0]
	for _, want := range []string{prefs, servers, "my servers", "never copy"} {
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
	w.set(t, "private.files", []any{map[string]any{"path": servers}}) // also writes the block into ~/.claude/CLAUDE.md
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
	if strings.Contains(free, servers) || strings.Contains(free, "agent-mesh:private") || !strings.Contains(free, "general rule") || !strings.Contains(free, "other rule") {
		t.Errorf("a free agent's copy:\n%s", free)
	}
	paid := copyOf("paid", "opencode/gpt-paid")
	if strings.Contains(paid, "agent-mesh:private") || !strings.Contains(paid, "general rule") {
		t.Errorf("a paid agent's copy keeps the daemon's block or loses the user's rules:\n%s", paid)
	}
}

// The paths in `private.files` are shown to the user (and the setup agent) only: an agent that lists the settings gets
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
