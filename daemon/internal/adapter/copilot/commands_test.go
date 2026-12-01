package copilot

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"connectrpc.com/connect"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
)

func TestListCommandsHasTheBuiltInsAndTheSkillsOfTheUserAndTheWorktree(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	for p, body := range map[string]string{
		filepath.Join(home, ".copilot", "skills", "mine", "SKILL.md"):  "---\nname: mine\ndescription: user skill\n---\n",
		filepath.Join(cwd, ".github", "skills", "ship", "SKILL.md"):    "---\nname: ship\ndescription: project skill\n---\n",
		filepath.Join(cwd, ".claude", "skills", "review2", "SKILL.md"): "---\nname: review2\ndescription: from claude's folder\n---\n",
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
	src := map[string]string{}
	for _, c := range res.Msg.Commands {
		if _, dup := src[c.Name]; dup {
			t.Errorf("%s listed twice", c.Name)
		}
		src[c.Name] = c.Source
	}
	if src["mine"] != "user" || src["ship"] != "project" || src["review2"] != "project" || src["model"] != "builtin" || src["exit"] != "builtin" {
		t.Errorf("sources: mine %q ship %q review2 %q model %q", src["mine"], src["ship"], src["review2"], src["model"])
	}
}

func TestTheBuiltInTableHasNoRepeatedNameOrEmptyDescription(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range builtinCommands {
		if c.Name == "" || c.Desc == "" || seen[c.Name] {
			t.Errorf("bad or repeated entry %q", c.Name)
		}
		seen[c.Name] = true
	}
}

// Live on 1.0.117: `copilot skill list` and `/skills` showed a `.claude/commands/*.md` file and not a
// `.github/prompts/*.prompt.md` one; personal skills are `$COPILOT_HOME/skills` (else `~/.copilot/skills`, and
// `~/.agents/skills` only while `COPILOT_HOME` is unset).
func TestListCommandsReadsClaudeCommandsAndTheRightPersonalFolders(t *testing.T) {
	home, cwd, ch := t.TempDir(), t.TempDir(), t.TempDir()
	for p, body := range map[string]string{
		filepath.Join(cwd, ".claude", "commands", "demo-cmd.md"):             "---\ndescription: a command\n---\nbody\n",
		filepath.Join(cwd, ".claude", "commands", "no-front.md"):             "just a body\n",
		filepath.Join(cwd, ".github", "prompts", "demo-prompt.prompt.md"):    "a prompt file Copilot ignores\n",
		filepath.Join(home, ".agents", "skills", "agents-skill", "SKILL.md"): "---\nname: agents-skill\ndescription: x\n---\n",
		filepath.Join(home, ".copilot", "skills", "cp-skill", "SKILL.md"):    "---\nname: cp-skill\ndescription: x\n---\n",
		filepath.Join(ch, "skills", "home-skill", "SKILL.md"):                "---\nname: home-skill\ndescription: x\n---\n",
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	list := func(env map[string]string) map[string]string {
		res, err := New().ListCommands(context.Background(), connect.NewRequest(&adapterv1.ListCommandsRequest{Cwd: cwd, Env: env}))
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, c := range res.Msg.Commands {
			out[c.Name] = c.Description
		}
		return out
	}
	got := list(map[string]string{"HOME": home})
	if d, ok := got["demo-cmd"]; !ok || d != "a command" {
		t.Errorf("/demo-cmd: %q, %v", d, ok)
	}
	if _, ok := got["no-front"]; !ok {
		t.Error("a command file without front matter is still a command")
	}
	if _, ok := got["demo-prompt.prompt"]; ok {
		t.Error("a .prompt.md file is not read")
	}
	if _, ok := got["demo-prompt"]; ok {
		t.Error("a .prompt.md file is not read")
	}
	if _, ok := got["agents-skill"]; !ok {
		t.Error("~/.agents/skills is read while COPILOT_HOME is unset")
	}
	if _, ok := got["cp-skill"]; !ok {
		t.Error("~/.copilot/skills is read while COPILOT_HOME is unset")
	}
	got = list(map[string]string{"HOME": home, "COPILOT_HOME": ch})
	if _, ok := got["home-skill"]; !ok {
		t.Error("$COPILOT_HOME/skills is read")
	}
	if _, ok := got["agents-skill"]; ok {
		t.Error("~/.agents/skills is not read once COPILOT_HOME is set")
	}
	if _, ok := got["cp-skill"]; ok {
		t.Error("~/.copilot/skills is not read once COPILOT_HOME is set")
	}
}
