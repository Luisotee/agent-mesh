package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Getting a repo ready for agents is a procedure agents follow (ORCHESTRATE.md, "Getting a repo ready"). The daemon only
// says when it is worth doing: one line, no model call, and only where somebody starts work, so a quiet project costs
// nothing. It is said when a repo has no AGENTS.md, and when many commits landed since anybody last looked at its rules
// files (those of people who do not use the mesh are seen by nothing else).
const (
	upkeepCommits = 100
	upkeepEvery   = 30 * 24 * time.Hour
	// upkeepShared is how far back another person's commit makes a repo one that is shared.
	upkeepShared = 180 * 24 * time.Hour
	// upkeepWait bounds the git and GitHub reads: they hold up a spawn or a session's start. Out of time, nothing is said.
	upkeepWait = 3 * time.Second

	upkeepAtSpawn = "spawn"
	upkeepAtStart = "start"

	upkeepPart = "`mesh protocol getting-a-repo-ready`"
)

// upkeepSaid is what was last said of a repo in one place (a spawn's answer, a session's start), kept in the store and
// never in the repo.
type upkeepSaid struct {
	Missing time.Time `json:"missing,omitzero"`
	Looked  time.Time `json:"looked,omitzero"`
	Head    string    `json:"head,omitempty"`
}

// upkeepLine is the line about the repo dir is in, or "", and records that it was said. A read that fails is "".
func (d *Daemon) upkeepLine(ctx context.Context, r store.Reader, dir, place string) string {
	mode, _ := d.Setting(r, "repos.upkeep")
	if mode == "off" || dir == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, upkeepWait)
	defer cancel()
	top := repoOfWorktree(ctx, dir)
	if top == "" || d.meshOwnFolder(r, top) || inRepoList(d.strings(r, "repos.upkeep_skip"), top) {
		return ""
	}
	base := defaultBaseRO(ctx, top)
	names, err := gitRO(ctx, top, "ls-tree", "--name-only", base)
	if err != nil {
		return ""
	}
	files := strings.Split(names, "\n")
	if !slices.ContainsFunc(files, isContent) {
		return "" // nothing in it yet to say anything about
	}
	key := "upkeep:" + place + ":" + top
	var said upkeepSaid
	if v, err := r.Meta(key); err == nil {
		_ = json.Unmarshal([]byte(v), &said)
	}
	now := d.nowTime()
	what := ""
	if !slices.Contains(files, "AGENTS.md") && !pathExists(filepath.Join(top, "AGENTS.md")) {
		if now.Sub(said.Missing) < upkeepEvery {
			return ""
		}
		what = filepath.Base(top) + " has no AGENTS.md, so some agents find no rules there"
		said.Missing = now
	} else {
		n := rulesBehind(ctx, top, base, said, now)
		if n == 0 {
			return ""
		}
		head, err := gitRO(ctx, top, "rev-parse", base)
		if err != nil {
			return ""
		}
		what = fmt.Sprintf("%d commits have landed in %s since its rules files were last looked at", n, filepath.Base(top))
		said.Looked, said.Head = now, head
	}
	works, shared := d.whoseRepo(ctx, top, base)
	if !works || ctx.Err() != nil {
		return ""
	}
	whose := "the user's own repo"
	if shared || mode == "ask" {
		whose = "ask the user before any change, as in a shared repo"
	}
	b, err := json.Marshal(said)
	if err != nil {
		return ""
	}
	if err := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error { return tx.PutMeta(key, string(b)) }); err != nil {
		return "" // unrecorded, it would be said at every start
	}
	return what + ": " + upkeepPart + " (" + whose + ")."
}

// upkeepAtSessionStart is the line for a session that begins: a lead's or a plain agent's own, or the user's. A worker, an
// asker and a reviewer have a task of their own.
func (d *Daemon) upkeepAtSessionStart(ctx context.Context, r store.Reader, who gcaller, dir string) string {
	if who.host || who.agent != nil && who.agent.Role != v1.AgentRole_AGENT_ROLE_ROOT {
		return ""
	}
	line := d.upkeepLine(ctx, r, dir, upkeepAtStart)
	if line == "" {
		return ""
	}
	return "agent-mesh: " + line + " Say so once, after what you were asked."
}

// meshOwnFolder reports whether a repo is the mesh's (a scratch repo, a worktree) or a peer's clone, which is only read.
func (d *Daemon) meshOwnFolder(r store.Reader, top string) bool {
	if d.isGroupFolder(top) || d.isSetupFolder(top) || d.isRecordingsFolder(top) || within(top, d.worktrees()) {
		return true
	}
	peers, err := r.ListPeers("")
	return err != nil || slices.ContainsFunc(peers, func(p *v1.Peer) bool { return sameDir(top, p.Repo) || sameDir(top, p.Worktree) })
}

// isContent reports whether a top-level name is more than what a new repo is made with.
func isContent(name string) bool {
	up := strings.ToUpper(name)
	return name != "" && !strings.HasPrefix(name, ".") && !strings.HasPrefix(up, "README") && !strings.HasPrefix(up, "LICENSE")
}

// rulesBehind is how many commits landed since the rules files were last changed or looked at, or 0 while that is not
// long enough ago, in commits and in days.
func rulesBehind(ctx context.Context, top, base string, said upkeepSaid, now time.Time) int {
	last, err := gitRO(ctx, top, "log", "-1", "--format=%H %ct", base, "--", ":(glob)**/AGENTS.md", ":(glob)**/CLAUDE.md")
	if err != nil {
		return 0
	}
	from, at, _ := strings.Cut(last, " ")
	secs, err := strconv.ParseInt(at, 10, 64)
	if err != nil {
		return 0 // only in the user's checkout, not committed: nothing to count from
	}
	if when := time.Unix(secs, 0); said.Looked.After(when) {
		if _, err := gitRO(ctx, top, "merge-base", "--is-ancestor", said.Head, base); err == nil {
			from, secs = said.Head, said.Looked.Unix()
		}
	}
	if now.Sub(time.Unix(secs, 0)) < upkeepEvery || now.Sub(said.Looked) < upkeepEvery {
		return 0
	}
	n, ok := commitsPast(ctx, top, from, base)
	if !ok || n < upkeepCommits {
		return 0
	}
	return int(n)
}

// whoseRepo reports whether the user works on a repo at all (a clone they only read is nobody's to change), and whether
// others do too. What can't be told counts as shared: asking once too often is the safe mistake.
func (d *Daemon) whoseRepo(ctx context.Context, top, base string) (works, shared bool) {
	email, _ := gitRO(ctx, top, "config", "user.email")
	name, _ := gitRO(ctx, top, "config", "user.name")
	remotes, err := gitRO(ctx, top, "remote")
	if err != nil {
		return false, true
	}
	login := ""
	if remotes != "" {
		url, err := gitRO(ctx, top, "remote", "get-url", "origin")
		login = d.githubLoginWithin(ctx, time.Second)
		if own := err == nil && login != "" && d.usersOwnRepo(ctx, url); !own {
			var by []string
			if email != "" {
				by = append(by, "--author=<"+email+">")
			}
			if login != "" {
				by = append(by, "--author=<"+noreplyOf(login)+">", "--author=+"+noreplyOf(login)+">")
			}
			if len(by) == 0 {
				return false, true
			}
			args := append([]string{"log", "-1", "--format=%H", "--fixed-strings", "--regexp-ignore-case"}, by...)
			if mine, err := gitRO(ctx, top, append(args, base)...); err != nil || mine == "" {
				return false, true
			}
			return true, true
		}
	}
	since := d.nowTime().Add(-upkeepShared).Format(time.RFC3339)
	authors, err := gitRO(ctx, top, "log", "--since="+since, "--format=%ae%x09%an", base)
	if err != nil {
		return true, true
	}
	for _, line := range strings.Split(authors, "\n") {
		mail, who, _ := strings.Cut(line, "\t")
		switch {
		case mail == "" || strings.Contains(mail, "[bot]") || strings.Contains(who, "[bot]"):
		case strings.EqualFold(mail, email), name != "" && strings.EqualFold(who, name):
		case login != "" && (strings.EqualFold(mail, noreplyOf(login)) || strings.HasSuffix(strings.ToLower(mail), "+"+strings.ToLower(noreplyOf(login)))):
		default:
			return true, true
		}
	}
	return true, false
}

// noreplyOf is the address GitHub gives a login's commits made on its site; newer ones have a number and a plus before it
// (`123+name@users.noreply.github.com`).
func noreplyOf(login string) string {
	return login + "@users.noreply.github.com"
}
