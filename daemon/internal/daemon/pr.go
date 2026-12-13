package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
)

// prInfo is a pull request as a review needs it: its head commit, local in the repo.
type prInfo struct {
	Number  int32
	URL     string
	Head    string // the full commit id
	HeadRef string
	BaseRef string
	Base    string // the merge base of head and baseRef, full id, when known
	Title   string
	Body    string
	// Show is the command that shows the change: a git diff from the merge base when that is known, else gh's.
	Show string
}

func short(sha string) string {
	if len(sha) > 9 {
		return sha[:9]
	}
	return sha
}

// ghBinary is the gh CLI: tests point Binaries["gh"] at a fake. The daemon only ever runs `gh pr view`: it
// reads, and never posts.
func (d *Daemon) ghBinary() string {
	if b := d.rt.cfg.Binaries["gh"]; b != "" {
		return b
	}
	if pathList := d.cliBaseEnv()["PATH"]; pathList != "" {
		if bin, ok := lookPath("gh", pathList); ok {
			return bin
		}
	}
	return "gh"
}

// resolvePR reads a pull request (its number in the repo, or its URL) and makes its head commit local, so a
// reviewer's worktree can start on it and a re-review can diff against an earlier head. A fetch that fails
// is an error: a reviewer on another commit would review the wrong code. A bare number resolves against the
// checkout's own GitHub remote (its branch's, else origin), not gh's default remote detection, so a fork
// checkout with origin (the fork) and upstream (the mirror) reviews the PR of the remote it works on.
func (d *Daemon) resolvePR(ctx context.Context, repo, ref string) (*prInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	trim := strings.TrimSpace(ref)
	bare := false
	if n, err := strconv.Atoi(trim); err == nil && n > 0 && strconv.Itoa(n) == trim {
		bare = true
	}
	remotes := githubRepos(ctx, repo)
	fetchRemote := ""
	ghRepo := ""
	if bare && len(remotes) > 0 {
		branch, _ := git(ctx, repo, "branch", "--show-current")
		if rn := prRemote(ctx, repo, branch, remotes); rn != "" {
			fetchRemote = rn
			ghRepo = remotes[rn]
		}
	}
	args := []string{"pr", "view", ref, "--json", "number,url,headRefOid,headRefName,baseRefName,title,body"}
	if ghRepo != "" {
		args = append(args[:2], append([]string{"--repo", ghRepo}, args[2:]...)...)
	}
	cmd := exec.CommandContext(ctx, d.ghBinary(), args...)
	cmd.Dir = repo
	out, err := cmd.Output()
	if err != nil {
		msg := err.Error()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			msg = strings.TrimSpace(string(ee.Stderr))
		}
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("gh pr view %s in %s: %s", ref, repo, msg))
	}
	var v struct {
		Number      int32  `json:"number"`
		URL         string `json:"url"`
		HeadRefOid  string `json:"headRefOid"`
		HeadRefName string `json:"headRefName"`
		BaseRefName string `json:"baseRefName"`
		Title       string `json:"title"`
		Body        string `json:"body"`
	}
	if err := json.Unmarshal(out, &v); err != nil || v.Number == 0 || v.HeadRefOid == "" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("gh pr view %s: unexpected answer %q", ref, strings.TrimSpace(string(out))))
	}
	pr := &prInfo{Number: v.Number, URL: v.URL, Head: v.HeadRefOid, HeadRef: v.HeadRefName, BaseRef: v.BaseRefName, Title: v.Title, Body: v.Body}
	if pr.URL == "" {
		pr.URL = "#" + strconv.Itoa(int(pr.Number))
	}
	if slug := githubRepoOf(pr.URL); slug != "" {
		for name, have := range remotes {
			if strings.EqualFold(have, slug) {
				fetchRemote = name
				break
			}
		}
	}
	if fetchRemote == "" {
		fetchRemote = "origin"
	}
	if err := fetchCommit(ctx, repo, pr.Head, fetchRemote, pr.Number); err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	}
	pr.Show = "gh pr diff " + strconv.Itoa(int(pr.Number))
	if pr.BaseRef != "" {
		_, _ = git(ctx, repo, "fetch", "--quiet", fetchRemote, pr.BaseRef) // best effort: the merge base needs it
		if mb, err := git(ctx, repo, "merge-base", pr.Head, fetchRemote+"/"+pr.BaseRef); err == nil && mb != "" {
			pr.Base = mb
			pr.Show = "git diff " + short(mb) + ".." + short(pr.Head)
		}
	}
	return pr, nil
}

// ensureOriginHead points `origin/HEAD` at the PR's base branch when the repo has none: the security review
// (Claude's `/security-review` and the bundled skill alike) runs `git log origin/HEAD...` and fails without it (live, 2026-12-03: a repo made by
// `git init` and `git remote add`, or cloned while its remote was empty, has no such ref; a clone of a hosted repo
// does). Best effort, never over a value the repo already has, and only a ref: no file or config of the user's changes.
func ensureOriginHead(ctx context.Context, repo string, pr *prInfo) {
	if pr.BaseRef == "" || !plainRef(pr.BaseRef) {
		return
	}
	if _, err := git(ctx, repo, "symbolic-ref", "-q", "refs/remotes/origin/HEAD"); err == nil {
		return
	}
	_, _ = git(ctx, repo, "remote", "set-head", "origin", pr.BaseRef)
}

// fetchCommit makes a commit available in the repo: by its id, else by the PR's head ref, fetched from the
// remote the PR belongs to (its URL's slug matched against the checkout's GitHub remotes, else the bare-number
// remote, else origin).
func fetchCommit(ctx context.Context, repo, sha, remote string, number int32) error {
	have := func() bool { _, err := git(ctx, repo, "cat-file", "-e", sha+"^{commit}"); return err == nil }
	if have() {
		return nil
	}
	_, _ = git(ctx, repo, "fetch", "--quiet", remote, sha)
	if have() {
		return nil
	}
	if _, err := git(ctx, repo, "fetch", "--quiet", remote, fmt.Sprintf("pull/%d/head", number)); err != nil {
		return fmt.Errorf("the PR's head %s is not in %s and could not be fetched: %v", short(sha), repo, err)
	}
	if !have() {
		return fmt.Errorf("the PR's head %s is not in %s after fetching pull/%d/head", short(sha), repo, number)
	}
	return nil
}

// narrowSince reports whether `last` is an ancestor of `head` with no merge commits between them: then
// `git diff last head` holds exactly the fixes since, and a reviewer may read only that.
func narrowSince(ctx context.Context, repo, last, head string) bool {
	if last == "" {
		return false
	}
	if _, err := git(ctx, repo, "merge-base", "--is-ancestor", last, head); err != nil {
		return false
	}
	merges, err := git(ctx, repo, "rev-list", "--merges", last+".."+head)
	return err == nil && merges == ""
}
