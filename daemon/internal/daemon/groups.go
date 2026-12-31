package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// A super project (`projects.groups`: a name and the repos it holds) is one tree in the apps and one agent for all of
// its repos. The agent runs in a scratch git repo of the daemon's (<state>/groups/<name>, as the setup agent does,
// because the worktree machinery needs a repo) whose AGENTS.md and CLAUDE.md name each member and the rule files in
// it, and its CLI gets each member as an extra folder (`--add-dir`): Claude Code then loads the member's skills,
// subagents and commands, and its CLAUDE.md and rules too (`launchEnv` sets the variable that turns that on); agy loads
// a member's AGENTS.md; copilot and codex take the folders, and OpenCode and Cursor / Grok Build get the file only, which tells
// each of them to read the rules it names.

// ruleFiles are the files of a repo an agent reads as its rules, in the order the generated file lists them.
var ruleFiles = []string{"CLAUDE.md", "AGENTS.md", "GEMINI.md", ".claude/rules", ".claude/agents", ".claude/skills", ".agents/skills"}

// groupMembers are the repos of a super project, as folders that exist.
func (d *Daemon) groupMembers(r store.Reader, name string) ([]string, error) {
	v, err := d.Setting(r, "projects.groups")
	if err != nil {
		return nil, err
	}
	groups, _ := v.(map[string]any)
	list, ok := groups[name]
	if !ok {
		return nil, notFound("no super project %q (`mesh set projects.groups`)", name)
	}
	repos, err := settings.LaunchArgsOf(list)
	if err != nil {
		return nil, invalid("projects.groups[%q]: %v", name, err)
	}
	var out []string
	for _, p := range repos {
		p = expandHome(p)
		if st, err := os.Stat(p); err != nil || !st.IsDir() {
			return nil, failedPrecondition("the super project %q holds %s, which is not a folder on this host", name, p)
		}
		out = append(out, filepath.Clean(p))
	}
	return out, nil
}

// groupDir is where a super project's scratch repo lives.
func (d *Daemon) groupDir(name string) string { return filepath.Join(d.paths.Dir, "groups", name) }

// isGroupFolder says whether a path is a super project's scratch repo (or the setup one): not a project of the user's.
func (d *Daemon) isGroupFolder(p string) bool {
	return within(filepath.Clean(p), filepath.Join(d.paths.Dir, "groups"))
}

// groupRepo makes (or brings up to date) the scratch repo of a super project and returns it. The generated files are
// committed, so the agent's worktree, made from the repo's HEAD, holds them.
func (d *Daemon) groupRepo(ctx context.Context, name string, members []string) (string, error) {
	return d.rulesRepo(ctx, d.groupDir(name), groupRules(name, members), "super project "+name)
}

// rulesRepo makes (or brings up to date) a scratch repo of the mesh's own that holds only the rules its agents' CLIs load.
func (d *Daemon) rulesRepo(ctx context.Context, dir, body, message string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		if _, err := git(ctx, dir, "init", "-q"); err != nil {
			return "", connect.NewError(connect.CodeFailedPrecondition, err)
		}
	}
	for _, f := range []string{"AGENTS.md", "CLAUDE.md"} {
		if cur, err := os.ReadFile(filepath.Join(dir, f)); err != nil || string(cur) != body {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(body), 0o644); err != nil {
				return "", err
			}
		}
	}
	if _, err := git(ctx, dir, "add", "AGENTS.md", "CLAUDE.md"); err != nil {
		return "", connect.NewError(connect.CodeFailedPrecondition, err)
	}
	_, headErr := git(ctx, dir, "rev-parse", "--verify", "-q", "HEAD^{commit}")
	if st, _ := git(ctx, dir, "status", "--porcelain"); headErr != nil || strings.TrimSpace(st) != "" {
		// The user's own git settings (signing, hooks) are for their repos, not this one.
		if _, err := git(ctx, dir, "-c", "user.name=agent-mesh", "-c", "user.email=meshd@localhost", "-c", "commit.gpgsign=false",
			"commit", "-q", "--allow-empty", "--no-verify", "-m", message); err != nil {
			return "", connect.NewError(connect.CodeFailedPrecondition, err)
		}
	}
	return dir, nil
}

// groupRules is the AGENTS.md / CLAUDE.md of a super project's scratch repo: its members, and where each one's rules are.
func groupRules(name string, members []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Super project %s\n\nYou work across %d repos at once, as one project. This folder is only a workspace the mesh made for you: "+
		"change the repos below, never this folder. Each repo has its own rules: read them before you work in it, and follow the nearest one.\n\n", name, len(members))
	for _, m := range members {
		fmt.Fprintf(&b, "## %s\n\nPath: `%s`\n", filepath.Base(m), m)
		var found []string
		for _, f := range ruleFiles {
			if _, err := os.Stat(filepath.Join(m, f)); err == nil {
				found = append(found, "`"+filepath.Join(m, f)+"`")
			}
		}
		if len(found) == 0 {
			b.WriteString("Rules: none written.\n\n")
		} else {
			fmt.Fprintf(&b, "Rules: %s\n\n", strings.Join(found, ", "))
		}
	}
	b.WriteString("These are the user's own checkouts, and may be behind their origin: `git fetch` in a repo and read `git show origin/<branch>:<file>` before you rely on what a file says, its rules included. Never switch or update a checkout.\n\n" +
		"A lead starts a worker in the repo a change belongs to (`mesh spawn --repo <path>`); a worker of the super project itself (`--group`) is for work that is in no single repo. " +
		"One that has to change a repo all the same makes a worktree of it (`git -C <path> worktree add`), on a branch with the name this folder is on (`git branch --show-current` here), runs the repo's commands there, and links its pull request in its report.\n")
	return b.String()
}

// groupLaunch resolves a spawn into a super project: the folders its CLI gets, and the members. It sets the request's
// repo to the scratch repo's path and makes nothing on disk: the spawn calls `groupRepo` once it is authorised.
func (d *Daemon) groupLaunch(r store.Reader, m *v1.SpawnAgentRequest, kind string) (args, members []string, err error) {
	if m.Group == "" {
		return nil, nil, nil
	}
	if strings.TrimSpace(m.Repo) != "" {
		return nil, nil, invalid("an agent of a super project runs in the group's own folder: give --group or --repo, not both")
	}
	if strings.ContainsAny(m.Group, "/\\") || m.Group == "." || m.Group == ".." {
		return nil, nil, invalid("%q is not a super project's name", m.Group)
	}
	members, err = d.groupMembers(r, m.Group)
	if err != nil {
		return nil, nil, err
	}
	m.Repo = d.groupDir(m.Group)
	switch kind {
	case "claude", "agy", "copilot", "codex":
		for _, mem := range members {
			args = append(args, "--add-dir", mem)
		}
	}
	return args, members, nil
}

// keepGroupDirs is a launch list for an agent that runs in a super project's folder, with the member folders the agent
// already had put back: a new `--launch` replaces the user's arguments, never the folders the group gave it.
func (d *Daemon) keepGroupDirs(old *v1.Agent, args []string) []string {
	out := slices.Clone(args)
	if !d.isGroupFolder(old.Repo) {
		return out
	}
	for i := 0; i+1 < len(old.LaunchArgs); i++ {
		if old.LaunchArgs[i] != "--add-dir" {
			continue
		}
		dir := old.LaunchArgs[i+1]
		has := false
		for j := 0; j+1 < len(out); j++ {
			if out[j] == "--add-dir" && out[j+1] == dir {
				has = true
			}
		}
		if !has {
			out = append(out, "--add-dir", dir)
		}
		i++
	}
	return out
}

// membersBehind says which members' checkouts lack commits of the default branch their origin had when last fetched, or
// "". A group's agent reads the user's checkouts, however old, where a repo's own agent starts from that branch.
func (d *Daemon) membersBehind(ctx context.Context, r store.Reader, dir string) string {
	top := repoOfWorktree(ctx, dir)
	if top == "" || !d.isGroupFolder(top) {
		return ""
	}
	members, err := d.groupMembers(r, filepath.Base(top))
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, upkeepWait)
	defer cancel()
	var behind []string
	for _, m := range members {
		base := defaultBaseRO(ctx, m)
		if n, ok := commitsPast(ctx, m, "HEAD", base); ok && n > 0 {
			behind = append(behind, fmt.Sprintf("%s lacks %d of %s", filepath.Base(m), n, base))
		}
	}
	if len(behind) == 0 {
		return ""
	}
	return "Commits the user's checkouts don't have, as last fetched: " + strings.Join(behind, ", ") +
		". What you were given of their rules may be as old: fetch, and read `git show <branch>:<file>`, not the checkout."
}

// membersBehindFor is membersBehind for a session that begins in a super project: its lead's, or a plain agent's.
func (d *Daemon) membersBehindFor(ctx context.Context, r store.Reader, who gcaller, dir string) string {
	if who.agent == nil || who.agent.Role != v1.AgentRole_AGENT_ROLE_ROOT {
		return ""
	}
	return d.membersBehind(ctx, r, dir)
}

// groupWork is what `mesh check` says first of a worker of a super project's own folder: what it changed in the members, on
// the branch of its name there.
func (d *Daemon) groupWork(ctx context.Context, r store.Reader, a *v1.Agent) []string {
	out := []string{"it works in the super project " + filepath.Base(a.Repo) + "; in the repos of it:"}
	members, err := d.groupMembers(r, filepath.Base(a.Repo))
	if err != nil {
		return append(out, "  they can't be read: "+err.Error())
	}
	for _, m := range members {
		tip, err := gitRO(ctx, m, "rev-parse", "--verify", "-q", "refs/heads/"+a.Branch)
		if err != nil {
			continue
		}
		base := defaultBaseRO(ctx, m)
		past := "commits past " + base + " could not be counted"
		if n, ok := commitsPast(ctx, m, base, tip); ok {
			past = fmt.Sprintf("%d commits past %s", n, base)
		}
		out = append(out, "  "+m+": branch "+a.Branch+", "+past)
	}
	if len(out) == 1 {
		out = append(out, "  none has a branch "+a.Branch+": if it changed one, its report says on which branch")
	}
	return out
}
