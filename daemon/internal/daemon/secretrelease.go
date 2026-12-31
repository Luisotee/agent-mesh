package daemon

import (
	"context"
	"fmt"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// Released code: a secret's use approved for a repo's script (`scripts/deploy-pages.sh`) wherever a clean checkout of
// the repo at a released commit is, instead of one exact path and directory. "Released" means every tracked file of
// the checkout is as its HEAD has it, and HEAD is on the repo's default branch as the remote has it now (`git
// ls-remote` of the URL the approval pinned, never the checkout's own refs or remote config, which any agent of the
// repo can write). It guards against a mistake (a worker's edited script run with a lead-approved secret), not against
// a process of the user's set on it: such a process can already read the secrets key (daemon/README.md, "Limits").
// Untracked and ignored files (node_modules, a build's output) are not checked.

// releasedLsRemoteTimeout bounds each `git ls-remote`: the run is refused, never loosened, when the remote does not
// answer in time.
const releasedLsRemoteTimeout = 30 * time.Second

// releasedCheckout is a program's checkout as releasedCheck found it.
type releasedCheckout struct {
	top string // the checkout's toplevel
	rel string // the program's path inside it, with forward slashes
}

// releasedCheckoutOf finds the checkout a program is in and the program's path inside it, and checks that the run
// directory (empty for a scratch directory) is inside it too: files there may configure the program.
func releasedCheckoutOf(ctx context.Context, prog, dir string) (releasedCheckout, error) {
	if !filepath.IsAbs(prog) || filepath.Clean(prog) != prog {
		return releasedCheckout{}, fmt.Errorf("%s: an absolute, clean path", prog)
	}
	st, err := os.Lstat(prog)
	if err != nil || !st.Mode().IsRegular() {
		return releasedCheckout{}, fmt.Errorf("%s is not a regular file", prog)
	}
	top, err := gitPath(gitRO(ctx, filepath.Dir(prog), "rev-parse", "--show-toplevel"))
	if err != nil {
		return releasedCheckout{}, fmt.Errorf("%s is not in a git checkout", prog)
	}
	rel, err := filepath.Rel(top, prog)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return releasedCheckout{}, fmt.Errorf("%s is not inside its checkout %s", prog, top)
	}
	if dir != "" {
		if d, err := filepath.Rel(top, dir); err != nil || strings.HasPrefix(d, "..") {
			return releasedCheckout{}, fmt.Errorf("the run directory %s is not inside the checkout %s", dir, top)
		}
	}
	return releasedCheckout{top: top, rel: filepath.ToSlash(rel)}, nil
}

// releasedCheck checks that the checkout is released code of repo's branch: the program is tracked, no tracked file
// differs from HEAD (index flags that hide a change, assume-unchanged and skip-worktree, are refused), and HEAD is an
// ancestor of the branch's tip as `git ls-remote` reads it from repo now (the tip must already be fetched).
func releasedCheck(ctx context.Context, c releasedCheckout, repo, branch string) error {
	if _, err := gitRO(ctx, c.top, "ls-files", "--error-unmatch", "--", c.rel); err != nil {
		return fmt.Errorf("%s is not tracked in %s", c.rel, c.top)
	}
	flags, err := gitRO(ctx, c.top, "ls-files", "-v")
	if err != nil {
		return err
	}
	for _, l := range strings.Split(flags, "\n") {
		if l != "" && (l[0] == 'S' || l[0] >= 'a' && l[0] <= 'z') {
			return fmt.Errorf("%s marks tracked files skip-worktree or assume-unchanged (%s): their changes would not show", c.top, strings.TrimSpace(l[1:]))
		}
	}
	// A clean filter of the repo's own config (with an untracked .gitattributes) could show an edited file as its
	// committed content; the user's global and system filters (git-lfs) are theirs.
	filters, _ := gitRO(ctx, c.top, "config", "--show-scope", "--get-regexp", `^filter\.`)
	for _, l := range strings.Split(filters, "\n") {
		if scope, kv, _ := strings.Cut(l, "\t"); scope == "local" || scope == "worktree" {
			return fmt.Errorf("%s's own git config sets a filter (%s): it could hide a change from git status", c.top, strings.Fields(kv)[0])
		}
	}
	changed, err := gitRO(ctx, c.top, "-c", "core.fsmonitor=false", "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return err
	}
	if changed != "" {
		return fmt.Errorf("%s has tracked or staged changes: only released code may run with this secret", c.top)
	}
	head, err := gitRO(ctx, c.top, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return err
	}
	tip, err := remoteBranchTip(ctx, repo, branch)
	if err != nil {
		return err
	}
	if _, err := gitRO(ctx, c.top, "cat-file", "-e", tip+"^{commit}"); err != nil {
		return fmt.Errorf("%s's tip %s is not in %s yet: `git fetch` first", branch, tip[:12], c.top)
	}
	if !gitIsAncestor(ctx, c.top, head, tip) {
		return fmt.Errorf("HEAD %s of %s is not on %s of %s", head[:12], c.top, branch, repo)
	}
	return nil
}

// releasedOrigin is what a released-code request is for: the checkout's origin as an https URL and the remote's
// default branch, read from the remote.
func releasedOrigin(ctx context.Context, c releasedCheckout) (repo, branch string, err error) {
	origin, err := gitRO(ctx, c.top, "config", "--get", "remote.origin.url")
	if err != nil || origin == "" {
		return "", "", fmt.Errorf("%s has no origin remote", c.top)
	}
	repo, err = httpsRepoURL(origin)
	if err != nil {
		return "", "", err
	}
	out, err := lsRemote(ctx, "--symref", repo, "HEAD")
	if err != nil {
		return "", "", err
	}
	for _, l := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(l, "ref: refs/heads/"); ok {
			if b, _, ok := strings.Cut(rest, "\t"); ok && b != "" {
				return repo, b, nil
			}
		}
	}
	return "", "", fmt.Errorf("%s names no default branch", repo)
}

var scpRepoRE = regexp.MustCompile(`^[\w.-]+@([\w.-]+):([\w./-]+)$`)

// httpsRepoURL is a remote URL as the https URL `git ls-remote` reads it from: an https URL as it is (with no user
// part), and `git@host:owner/repo` or `ssh://git@host/owner/repo` as `https://host/owner/repo`. meshd reads the
// remote over https, with the user's own git credentials for a private repo.
// validReleasedFields checks the released-code fields an owned host forwards: the repo as httpsRepoURL gives it, a
// branch name git accepts, and a clean path inside the repo; no control characters in any.
func validReleasedFields(repo, branch, prog string) bool {
	if u, err := httpsRepoURL(repo); err != nil || u != repo {
		return false
	}
	if branch == "" || strings.HasPrefix(branch, "-") || strings.Contains(branch, "..") || strings.ContainsAny(branch, " ~^:?*[\\") {
		return false
	}
	if prog == "" || path.IsAbs(prog) || path.Clean(prog) != prog || prog == ".." || strings.HasPrefix(prog, "../") {
		return false
	}
	return !strings.ContainsFunc(repo+branch+prog, unicode.IsControl)
}

func httpsRepoURL(u string) (string, error) {
	u = strings.TrimSpace(u)
	switch {
	case strings.HasPrefix(u, "https://"):
		if host, _, _ := strings.Cut(strings.TrimPrefix(u, "https://"), "/"); strings.Contains(host, "@") {
			return "", fmt.Errorf("the origin URL carries a user or token: give it without one")
		}
	case scpRepoRE.MatchString(u):
		m := scpRepoRE.FindStringSubmatch(u)
		u = "https://" + m[1] + "/" + m[2]
	case strings.HasPrefix(u, "ssh://"):
		rest := strings.TrimPrefix(u, "ssh://")
		if _, after, ok := strings.Cut(rest, "@"); ok {
			rest = after
		}
		host, path, ok := strings.Cut(rest, "/")
		if !ok {
			return "", fmt.Errorf("origin URL %s has no path", u)
		}
		host, _, _ = strings.Cut(host, ":") // an ssh port says nothing of https
		u = "https://" + host + "/" + path
	default:
		return "", fmt.Errorf("origin URL %s: released code needs an https or ssh remote", u)
	}
	return strings.TrimSuffix(strings.TrimSuffix(u, "/"), ".git"), nil
}

// remoteBranchTip is the commit a branch of repo points at now.
func remoteBranchTip(ctx context.Context, repo, branch string) (string, error) {
	out, err := lsRemote(ctx, repo, "refs/heads/"+branch)
	if err != nil {
		return "", err
	}
	sha, ref, _ := strings.Cut(strings.TrimSpace(out), "\t")
	if ref != "refs/heads/"+branch || len(sha) < 40 {
		return "", fmt.Errorf("%s has no branch %s", repo, branch)
	}
	return sha, nil
}

// lsRemote runs `git ls-remote` outside any checkout (so no repo's config redirects the URL) with no prompt.
func lsRemote(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, releasedLsRemoteTimeout)
	defer cancel()
	for _, a := range args[:len(args)-1] {
		if strings.HasPrefix(a, "-") && a != "--symref" {
			return "", fmt.Errorf("%q is not a repository URL", a)
		}
	}
	cmd := proc.CommandContext(ctx, "git", append([]string{"ls-remote"}, args...)...)
	cmd.Dir = "/"
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("git ls-remote %s did not answer in %s", args[len(args)-2], releasedLsRemoteTimeout)
		}
		msg := err.Error()
		if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
			msg = strings.TrimSpace(string(ee.Stderr))
		}
		return "", fmt.Errorf("git ls-remote: %s", msg)
	}
	return string(out), nil
}

// releasedGrant is the released-code grant of host that covers prog run in dir: one whose program is prog's path
// inside its checkout, and whose repo and branch the checkout is released code of. Nil when no released grant names
// the program; an error, saying why, when one does but the checkout is not released code of it.
func releasedGrant(ctx context.Context, grants []*v1.SecretGrant, prog, dir, host string) (*v1.SecretGrant, error) {
	if !slices.ContainsFunc(grants, func(g *v1.SecretGrant) bool { return g.GetRepo() != "" && g.GetHostDaemonId() == host }) {
		return nil, nil
	}
	c, err := releasedCheckoutOf(ctx, prog, dir)
	if err != nil {
		return nil, nil // not in a checkout: the usual refusal says what may run
	}
	var why error
	for _, g := range grants {
		if g.GetRepo() == "" || g.GetHostDaemonId() != host || g.GetProgram() != c.rel {
			continue
		}
		if why = releasedCheck(ctx, c, g.GetRepo(), g.GetBranch()); why == nil {
			return g, nil
		}
	}
	if why != nil {
		return nil, failedPrecondition("%s is approved as released code, but this checkout is not: %v", prog, why)
	}
	return nil, nil
}
