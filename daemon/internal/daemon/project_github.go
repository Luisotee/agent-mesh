package daemon

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"time"
)

// A new project's private GitHub repo (StartProject with github): made with `gh`, the first commit pushed to it, and
// reused when a failed start left it empty. Nothing on GitHub is ever deleted.

const githubPushTime = 10 * time.Minute

// githubRepo is what GitHub answers about a repo this daemon makes or reuses.
type githubRepo struct {
	FullName string `json:"full_name"`
	CloneURL string `json:"clone_url"`
	Private  bool   `json:"private"`
	Owner    struct {
		Login string `json:"login"`
	} `json:"owner"`
	Permissions struct {
		Push bool `json:"push"`
	} `json:"permissions"`
}

// githubNameProblem says why a new project cannot use name in login's GitHub account: nil when it is free, or when
// the repo there is the user's own, private and empty (left by a failed push or a cancel).
func (d *Daemon) githubNameProblem(ctx context.Context, login, name string) error {
	var g githubRepo
	if err := d.ghAPIDecode(ctx, "", "repos/"+login+"/"+name, &g); err != nil {
		// 404 is free; no gh, or it can't say, leaves the answer to the create at Start.
		return nil
	}
	if d.githubRepoReusable(ctx, login, name, g) {
		return nil
	}
	return problem("GitHub already has %s", cmpOr(g.FullName, login+"/"+name))
}

func cmpOr(s, fallback string) string {
	if s != "" {
		return s
	}
	return fallback
}

// githubRepoReusable reports whether g is the user's own, private and holds no refs: a repo a failed start left.
func (d *Daemon) githubRepoReusable(ctx context.Context, login, name string, g githubRepo) bool {
	full := cmpOr(g.FullName, login+"/"+name)
	if !strings.EqualFold(g.Owner.Login, login) || !g.Private || full == "" {
		return false
	}
	out, err := d.runGH(ctx, "", "api", "repos/"+full+"/branches?per_page=1")
	if err != nil {
		text := ghErrorText(err)
		return strings.Contains(text, "409") || strings.Contains(strings.ToLower(text), "empty")
	}
	var branches []json.RawMessage
	if err := json.Unmarshal(out, &branches); err != nil {
		return false
	}
	return len(branches) == 0
}

// publishProject makes a private GitHub repo for the new project in dir and pushes its first commit there. The repo
// is made before the folder is renamed into place; a failure leaves only an empty repo, used again on the retry.
func (d *Daemon) publishProject(ctx context.Context, dir, name string) error {
	login := d.githubLogin(ctx)
	if login == "" {
		return problem("GitHub's `gh` is not signed in on this computer: sign in, or turn GitHub off and try again")
	}
	repo, err := d.githubCreateRepo(ctx, login, name)
	if err != nil {
		return err
	}
	if _, err := gitRO(ctx, dir, "remote", "add", "origin", repo.CloneURL); err != nil {
		return problem("git could not add origin: %v", err)
	}
	// Keep the helper clones keep, so the project's agents fetch and push with the same login.
	if auth := d.cloneAuth(ctx, repo.CloneURL); len(auth) >= 2 {
		if key, val, ok := strings.Cut(auth[1], "="); ok {
			if err := runProjectGit(ctx, dir, "-c", "core.hooksPath=/dev/null", "config", key, val); err != nil {
				return err
			}
		}
	}
	if err := runProjectGit(ctx, dir, "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "push", "-u", "origin", "HEAD"); err != nil {
		return err
	}
	branch, err := gitRO(ctx, dir, "symbolic-ref", "--short", "HEAD")
	if err != nil || branch == "" {
		return nil
	}
	if _, err := gitRO(ctx, dir, "rev-parse", "--verify", "-q", "refs/remotes/origin/"+branch); err != nil {
		if _, err := gitRO(ctx, dir, "update-ref", "refs/remotes/origin/"+branch, "HEAD"); err != nil {
			return nil
		}
	}
	_, _ = gitRO(ctx, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/"+branch)
	return nil
}

// runProjectGit runs a git command in a new project's folder: no hook, no prompt, and the clone transports only.
func runProjectGit(ctx context.Context, dir string, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, githubPushTime)
	defer cancel()
	argv := append([]string{"-C", dir, "-c", "commit.gpgsign=false", "-c", "gc.auto=0", "-c", "maintenance.auto=false"}, args...)
	cmd := exec.CommandContext(ctx, "git", argv...) //nolint:gosec // G204: the daemon's own argv, never through a shell
	cmd.Env = placeCloneEnv(ctx)
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ctx.Err() != nil {
			return problem("Pushing to GitHub took longer than %d minutes", int(githubPushTime.Minutes()))
		}
		return problem("Pushing to GitHub failed: %s", gitSaid(string(out), err))
	}
	return nil
}

// githubCreateRepo makes the private repo through `gh api`, or takes back the user's own private empty one of that name.
func (d *Daemon) githubCreateRepo(ctx context.Context, login, name string) (*githubRepo, error) {
	out, err := d.runGHWithin(ctx, 30*time.Second, "", "api", "-X", "POST", "user/repos", "-f", "name="+name, "-F", "private=true")
	if err == nil {
		var g githubRepo
		if err := json.Unmarshal(out, &g); err == nil && g.CloneURL != "" {
			return &g, nil
		}
		return nil, problem("GitHub answered without a repo for %s", name)
	}
	// Already there? Take it back only when a failed push or a cancel left it empty.
	var g githubRepo
	if rerr := d.ghAPIDecode(ctx, "", "repos/"+login+"/"+name, &g); rerr == nil {
		if d.githubRepoReusable(ctx, login, name, g) {
			return &g, nil
		}
		return nil, problem("GitHub already has %s", cmpOr(g.FullName, login+"/"+name))
	}
	return nil, problem("GitHub could not make the repo %s: %s", name, strings.TrimSpace(ghErrorText(err)))
}
