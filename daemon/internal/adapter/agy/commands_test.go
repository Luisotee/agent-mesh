package agy

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"connectrpc.com/connect"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
)

func TestListCommandsHasTheBuiltInsAndTheSkillsAgyReadsFromDisk(t *testing.T) {
	home := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(home, ".gemini", "config", rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("skills/delegate/SKILL.md", "---\nname: delegate\ndescription: hands work to agents\n---\n")
	write("plugins/gdocs/skills/gdocs/SKILL.md", "---\nname: gdocs\ndescription: Google Docs\n---\n")
	res, err := New().ListCommands(context.Background(), connect.NewRequest(&adapterv1.ListCommandsRequest{Env: map[string]string{"HOME": home}}))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]*v1.AgentCommand{}
	for _, c := range res.Msg.Commands {
		if got[c.Name] != nil {
			t.Errorf("%s listed twice", c.Name)
		}
		got[c.Name] = c
	}
	if c := got["delegate"]; c == nil || c.Source != "skill" || c.Description != "hands work to agents" {
		t.Errorf("/delegate: %v", c)
	}
	if c := got["gdocs:gdocs"]; c == nil || c.Source != "plugin" {
		t.Errorf("/gdocs:gdocs: %v", c)
	}
	if c := got["exit"]; c == nil || !c.Danger || c.Aliases[0] != "quit" {
		t.Errorf("/exit: %v", c)
	}
	if c := got["resume"]; c == nil || c.Dialog != v1.CommandDialog_COMMAND_DIALOG_ALWAYS {
		t.Errorf("/resume: %v", c)
	}
	// No HOME: the built-ins only.
	res, _ = New().ListCommands(context.Background(), connect.NewRequest(&adapterv1.ListCommandsRequest{}))
	if len(res.Msg.Commands) != len(builtinCommands) {
		t.Errorf("without a home: %d commands, want %d", len(res.Msg.Commands), len(builtinCommands))
	}
}

func TestTheBuiltInTableHasNoRepeatedNameOrAlias(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range builtinCommands {
		for _, n := range append([]string{c.Name}, c.Aliases...) {
			if n == "" || seen[n] {
				t.Errorf("empty or repeated %q", n)
			}
			seen[n] = true
		}
		if c.Desc == "" {
			t.Errorf("%s has no description", c.Name)
		}
	}
}

// Live on 1.5.20: `/ws-` listed a skill of `.agents/skills` and one of `.agent/skills`; a workspace skill overrides
// a global one of the same name, and a built-in is never shadowed.
func TestListCommandsReadsTheWorkspaceSkillFoldersAheadOfTheGlobalOnes(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	for p, body := range map[string]string{
		filepath.Join(cwd, ".agents", "skills", "ws-demo", "SKILL.md"):           "---\nname: ws-demo\ndescription: from .agents\n---\n",
		filepath.Join(cwd, ".agent", "skills", "ws-alt-demo", "SKILL.md"):        "---\nname: ws-alt-demo\ndescription: from .agent\n---\n",
		filepath.Join(cwd, "_agents", "skills", "under", "SKILL.md"):             "---\nname: under\ndescription: from _agents\n---\n",
		filepath.Join(cwd, ".agents", "skills", "help", "SKILL.md"):              "---\nname: help\ndescription: not the built-in\n---\n",
		filepath.Join(cwd, ".agents", "skills", "shared", "SKILL.md"):            "---\nname: shared\ndescription: workspace\n---\n",
		filepath.Join(home, ".gemini", "config", "skills", "shared", "SKILL.md"): "---\nname: shared\ndescription: global\n---\n",
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	res, err := New().ListCommands(context.Background(), connect.NewRequest(&adapterv1.ListCommandsRequest{Cwd: cwd, Env: map[string]string{"HOME": home}}))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]*v1.AgentCommand{}
	for _, c := range res.Msg.Commands {
		got[c.Name] = c
	}
	for _, n := range []string{"ws-demo", "ws-alt-demo", "under"} {
		if c := got[n]; c == nil || c.Source != "project" {
			t.Errorf("/%s: %v", n, c)
		}
	}
	if c := got["shared"]; c == nil || c.Description != "workspace" {
		t.Errorf("the workspace skill should win: %v", c)
	}
	if c := got["help"]; c == nil || c.Source != "builtin" {
		t.Errorf("a skill shadowed a built-in: %v", c)
	}
}

func TestSearchIsAnAliasOfCodesearchAndTheLiveCheckedDialogsAreKept(t *testing.T) {
	byName := map[string]*v1.AgentCommand{}
	for _, c := range adapter.Commands(builtinCommands) {
		byName[c.Name] = c
	}
	if c := byName["codesearch"]; c == nil || len(c.Aliases) != 2 || c.Aliases[1] != "search" {
		t.Errorf("/codesearch: %v", c)
	}
	for name, want := range map[string]v1.CommandDialog{
		"feedback": adapter.DialogAlways, "open": adapter.DialogAlways, "add-dir": adapter.DialogNo, "btw": adapter.DialogNo,
		"remote-control": adapter.DialogNo, "rename": adapter.DialogNo, "effort": adapter.DialogBare, "model": adapter.DialogBare,
		"context": adapter.DialogAlways, "usage": adapter.DialogAlways, "skills": adapter.DialogAlways,
	} {
		if byName[name].Dialog != want {
			t.Errorf("/%s dialog %v, want %v", name, byName[name].Dialog, want)
		}
	}
}
