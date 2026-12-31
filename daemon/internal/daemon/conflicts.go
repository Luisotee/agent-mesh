package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// conflictBranch tracks one branch in a repo for CheckConflicts.
type conflictBranch struct {
	repo      string
	worktree  string
	branch    string
	base      string
	tip       string
	committed bool
}

// CheckConflicts finds which run branches with commits conflict with their repo's default branch or with each
// other (via `git merge-tree --write-tree`), and which workers' changes, committed or not, touch the same files.
func (d *Daemon) CheckConflicts(ctx context.Context, req *connect.Request[v1.CheckConflictsRequest]) (*connect.Response[v1.CheckConflictsResponse], error) {
	runID, err := scopedRun(auth.ActorFrom(ctx), req.Msg.RunId)
	if err != nil {
		return nil, err
	}
	if runID == "" {
		return nil, invalid("no run given")
	}
	r := d.store.Read(ctx)
	if _, err := r.GetRun(runID); errors.Is(err, store.ErrNotFound) {
		return nil, notFound("no run %s", runID)
	} else if err != nil {
		return nil, err
	}
	agents, err := r.ListAgents(runID)
	if err != nil {
		return nil, err
	}
	wts, err := r.ListWorktrees(runID)
	if err != nil {
		return nil, err
	}

	byRepo := map[string]map[string]conflictBranch{}
	addBranch := func(repo, worktree, branch, base string) {
		if branch == "" || repo == "" {
			return // e.g. a peer in a detached worktree
		}
		tip, err := gitRO(ctx, repo, "rev-parse", "--verify", "refs/heads/"+branch)
		if err != nil {
			return // deleted
		}
		seen := byRepo[repo]
		if seen == nil {
			seen = map[string]conflictBranch{}
			byRepo[repo] = seen
		}
		prev, exists := seen[branch]
		if !exists || (!isDir(prev.worktree) && isDir(worktree)) {
			seen[branch] = conflictBranch{
				repo:      repo,
				worktree:  worktree,
				branch:    branch,
				base:      base,
				tip:       tip,
				committed: tip != base,
			}
		}
	}
	for _, a := range agents {
		addBranch(a.Repo, a.Worktree, a.Branch, a.BaseCommit)
	}
	for _, wt := range wts {
		addBranch(wt.Repo, wt.Path, wt.Branch, wt.BaseCommit)
	}

	repos := make([]string, 0, len(byRepo))
	for repo := range byRepo {
		repos = append(repos, repo)
	}
	sort.Strings(repos)

	out := &v1.CheckConflictsResponse{}
	for _, repo := range repos {
		wts := byRepo[repo]
		target := defaultBaseRO(ctx, repo)
		tips := map[string]string{}
		branches := make([]string, 0, len(wts))
		for b, wt := range wts {
			tips[b] = wt.tip
			branches = append(branches, b)
		}
		sort.Strings(branches)
		anc := newAncestry(repo, tips)

		var committed []string
		for _, b := range branches {
			if wts[b].committed {
				committed = append(committed, b)
				out.CheckedBranches++
			}
		}

		// Stacked branches (one built on the other's commits) are meant to overlap: skip those pairs.
		type pair struct{ a, b string }
		var apart []pair
		for i, a := range branches {
			for _, b := range branches[i+1:] {
				s1, err := stacked(ctx, anc, wts[a], wts[b], target)
				if err != nil {
					return nil, err
				}
				s2, err := stacked(ctx, anc, wts[b], wts[a], target)
				if err != nil {
					return nil, err
				}
				if !s1 && !s2 {
					apart = append(apart, pair{a, b})
				}
			}
		}

		var mergePairs []pair
		for _, b := range committed {
			mergePairs = append(mergePairs, pair{b, target})
		}
		for i, a := range committed {
			for _, b := range committed[i+1:] {
				ab, err := anc.contains(ctx, a, b)
				if err != nil {
					return nil, err
				}
				ba, err := anc.contains(ctx, b, a)
				if err != nil {
					return nil, err
				}
				if !ab && !ba {
					mergePairs = append(mergePairs, pair{a, b})
				}
			}
		}

		conflicting := map[pair]map[string]bool{}
		repoName := filepath.Base(repo)
		for _, p := range mergePairs {
			ours := p.b
			if wt, ok := wts[p.b]; ok {
				ours = wt.tip
			}
			files, hasConflict, err := mergeConflicts(ctx, repo, ours, wts[p.a].tip)
			if err != nil && ctx.Err() == nil && partialClone(ctx, repo) {
				// Reading fetches nothing (gitROEnv): the other branches are still compared, and the user's own git gets the rest.
				out.Warnings = append(out.Warnings, fmt.Sprintf("%s: %s was not compared with %s: this repo is a partial clone and lacks some file contents, which agent-mesh does not fetch. `%s` fetches them; then check again.",
					repoName, p.a, p.b, adapter.ShellQuote("git", "-C", repo, "merge-tree", "--write-tree", ours, wts[p.a].tip)))
				continue
			}
			if err != nil {
				return nil, err
			}
			if hasConflict {
				out.Conflicts = append(out.Conflicts, &v1.BranchConflict{
					Repo:    repoName,
					Branch:  p.a,
					Against: p.b,
					Files:   files,
					Kind:    v1.ConflictKind_CONFLICT_KIND_CONFLICT,
				})
				set := map[string]bool{}
				for _, f := range files {
					set[f] = true
				}
				conflicting[p] = set
			}
		}

		touched, warnings := touchedBranches(ctx, "mesh conflicts", anc, wts, branches, target)
		out.Warnings = append(out.Warnings, warnings...)
		for _, p := range apart {
			ta, oka := touched[p.a]
			tb, okb := touched[p.b]
			if !oka || !okb {
				continue
			}
			cset := conflicting[p]
			var shared []string
			for f := range ta {
				if tb[f] && !cset[f] {
					shared = append(shared, f)
				}
			}
			sort.Strings(shared)
			if len(shared) > 0 {
				out.Overlaps = append(out.Overlaps, &v1.BranchConflict{
					Repo:    repoName,
					Branch:  p.a,
					Against: p.b,
					Files:   shared,
					Kind:    v1.ConflictKind_CONFLICT_KIND_OVERLAP,
				})
			}
		}
	}
	return connect.NewResponse(out), nil
}

func isDir(p string) bool {
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// gitROInherited is what a git command that only reads gets of meshd's environment. A clean filter of the repo still runs, and
// a worker may write one, so this is a list of what git and git-lfs need, with no login or token on it.
var gitROInherited = slices.Concat([]string{"HOME", "PATH", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "LC_CTYPE", "LC_MESSAGES", "TZ",
	"TMPDIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR",
	"GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM", "GIT_CONFIG_NOSYSTEM", "GIT_EXEC_PATH"}, platformEnv)

// gitROEnv is the environment of a git command that only reads a repo. It takes no index.lock of a worker's, and fetches
// nothing: in a partial clone git would get a missing object from the remote, by the program and transport the repo's config
// names.
func gitROEnv() []string {
	var out []string
	for _, k := range gitROInherited {
		if v, ok := os.LookupEnv(k); ok {
			out = append(out, k+"="+v)
		}
	}
	return append(out, "GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=", "GIT_TERMINAL_PROMPT=0")
}

// pinWorktree is git's options that hold it to a worktree of repo, whatever the files an agent may write there say: core.worktree
// may name another folder, and the worktree's `.git` file a git dir of the agent's making, whose config has git run a program
// that hands back any file of the host as one of the worktree's. The repo's own config counts, git-lfs's filter in it included.
// The git dir must name the worktree back, or the `.git` file could lead to another worktree's HEAD and index.
func pinWorktree(ctx context.Context, repo, worktree string) ([]string, error) {
	tree := "--work-tree=" + worktree
	if sameDir(repo, worktree) {
		return []string{tree}, nil // the repo's main checkout
	}
	common, err := gitRO(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	foreign := errors.New("the worktree's .git file does not lead to the project's repository")
	link, ok := strings.CutPrefix(smallFile(filepath.Join(worktree, ".git")), "gitdir: ")
	if !ok {
		return nil, foreign
	}
	gitDir, err := filepath.EvalSymlinks(under(worktree, link))
	if err != nil || !sameDir(filepath.Dir(gitDir), filepath.Join(common, "worktrees")) ||
		!sameDir(under(gitDir, smallFile(filepath.Join(gitDir, "commondir"))), common) {
		return nil, foreign
	}
	if back := under(gitDir, smallFile(filepath.Join(gitDir, "gitdir"))); filepath.Base(back) != ".git" || !sameDir(filepath.Dir(back), worktree) {
		return nil, foreign
	}
	return []string{"--git-dir=" + gitDir, tree}, nil
}

// smallFile is the text of one of git's one-line files without its line end, "" when it is no such file.
func smallFile(path string) string {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) // not waiting, were it a pipe
	if err != nil {
		return ""
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(f, 8<<10))
	if err != nil {
		return ""
	}
	return strings.TrimRight(string(b), "\r\n")
}

// under is a path git wrote in one of its files: absolute, or from dir.
func under(dir, path string) string {
	path = filepath.FromSlash(path)
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(dir, path)
}

// gitROCmd is a git command that only reads. Read-only mesh queries must not run a repo's fsmonitor or hooks: a worker's
// config must not run a command in the daemon process unattended (the overlap sweep runs every 2 minutes).
func gitROCmd(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := proc.CommandContext(ctx, "git", append([]string{"-C", dir, "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
	cmd.Env = gitROEnv()
	cmd.WaitDelay = 2 * time.Second // a filter git started may hold its output open once git was stopped
	return cmd
}

// firstBytes keeps the first 4 KiB written to it: a program git runs may write without end.
type firstBytes struct{ kept []byte }

func (b *firstBytes) Write(p []byte) (int, error) {
	b.kept = append(b.kept, p[:min(len(p), 4<<10-len(b.kept))]...)
	return len(p), nil
}

func (b *firstBytes) String() string { return string(b.kept) }

func gitRORaw(ctx context.Context, dir string, args ...string) (stdout []byte, stderr string, code int, err error) {
	cmd := gitROCmd(ctx, dir, args...)
	var outBuf bytes.Buffer
	var errBuf firstBytes
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	runErr := cmd.Run()
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			return outBuf.Bytes(), errBuf.String(), ee.ExitCode(), runErr
		}
		return outBuf.Bytes(), errBuf.String(), -1, runErr
	}
	return outBuf.Bytes(), errBuf.String(), 0, nil
}

func gitRO(ctx context.Context, dir string, args ...string) (string, error) {
	out, stderr, _, err := gitRORaw(ctx, dir, args...)
	if err != nil {
		msg := strings.TrimSpace(stderr)
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	return strings.TrimSpace(string(out)), nil
}

func defaultBaseRO(ctx context.Context, top string) string {
	if ref, err := gitRO(ctx, top, "rev-parse", "--abbrev-ref", "origin/HEAD"); err == nil && ref != "" && ref != "origin/HEAD" {
		if _, err := gitRO(ctx, top, "rev-parse", "--verify", "-q", ref+"^{commit}"); err == nil {
			return ref
		}
	}
	return "HEAD"
}

func mergeConflicts(ctx context.Context, repo, ours, theirs string) ([]string, bool, error) {
	// -z: names come NUL-separated and unquoted (without it git C-quotes a non-ASCII name); the first record is
	// the merged tree's OID.
	stdout, stderr, code, err := gitRORaw(ctx, repo, "merge-tree", "--write-tree", "--name-only", "--no-messages", "-z", ours, theirs)
	if code == 0 && err == nil {
		return nil, false, nil
	}
	if code == 1 {
		records := strings.Split(string(stdout), "\x00")
		var files []string
		if len(records) > 1 {
			for _, rec := range records[1:] {
				if rec != "" {
					files = append(files, rec)
				}
			}
		}
		return files, true, nil
	}
	if strings.Contains(stderr, "write-tree") || strings.Contains(stderr, "usage") {
		return nil, false, failedPrecondition("`mesh conflicts` needs git 2.38 or newer (`git merge-tree --write-tree`)")
	}
	return nil, false, fmt.Errorf("git merge-tree %s %s: %s", ours, theirs, strings.TrimSpace(stderr))
}

type commitPair struct{ a, b string }

type ancestry struct {
	repo    string
	commits map[string]string
	known   map[commitPair]bool
}

func newAncestry(repo string, tips map[string]string) *ancestry {
	commits := make(map[string]string, len(tips)*2)
	for ref, tip := range tips {
		commits[ref] = tip
		commits[tip] = tip
	}
	return &ancestry{
		repo:    repo,
		commits: commits,
		known:   map[commitPair]bool{},
	}
}

func (a *ancestry) commit(ctx context.Context, ref string) string {
	if ref == "" {
		return ""
	}
	if c, ok := a.commits[ref]; ok {
		return c
	}
	c, err := gitRO(ctx, a.repo, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		c = ""
	}
	a.commits[ref] = c
	return c
}

func (a *ancestry) contains(ctx context.Context, ancestorRef, descRef string) (bool, error) {
	cA, cB := a.commit(ctx, ancestorRef), a.commit(ctx, descRef)
	if cA == "" || cB == "" {
		return false, nil
	}
	if cA == cB {
		return true, nil
	}
	pair := commitPair{cA, cB}
	if v, ok := a.known[pair]; ok {
		return v, nil
	}
	_, stderr, code, err := gitRORaw(ctx, a.repo, "merge-base", "--is-ancestor", cA, cB)
	if code != 0 && code != 1 {
		msg := strings.TrimSpace(stderr)
		if msg == "" && err != nil {
			msg = err.Error()
		}
		return false, fmt.Errorf("git merge-base --is-ancestor %s %s: %s", cA, cB, msg)
	}
	ans := code == 0
	a.known[pair] = ans
	return ans, nil
}

func stacked(ctx context.Context, anc *ancestry, parent, child conflictBranch, target string) (bool, error) {
	if parent.committed {
		inTarget, err := anc.contains(ctx, parent.branch, target)
		if err != nil {
			return false, err
		}
		if !inTarget {
			inChild, err := anc.contains(ctx, parent.branch, child.branch)
			if err != nil {
				return false, err
			}
			if inChild {
				return true, nil
			}
		}
	}
	if child.base == "" || parent.base == "" || child.base == parent.base {
		return false, nil
	}
	ownInBase, err := anc.contains(ctx, parent.base, child.base)
	if err != nil || !ownInBase {
		return false, err
	}
	baseInTarget, err := anc.contains(ctx, child.base, target)
	if err != nil || baseInTarget {
		return false, err
	}
	return anc.contains(ctx, child.base, parent.branch)
}

// touchedBranches computes each named branch's changed files (committed or not) against target; a branch whose diff
// fails is left out and gets a warning.
func touchedBranches(ctx context.Context, label string, anc *ancestry, wts map[string]conflictBranch, branches []string, target string) (map[string]map[string]bool, []string) {
	touched := map[string]map[string]bool{}
	var warnings []string
	for _, b := range branches {
		files, err := changedFiles(ctx, anc, wts[b], target)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: no overlap check for %s: %v", label, b, err))
			continue
		}
		touched[b] = files
	}
	return touched, warnings
}

func changedFiles(ctx context.Context, anc *ancestry, wt conflictBranch, target string) (map[string]bool, error) {
	start, err := gitRO(ctx, anc.repo, "merge-base", target, wt.tip)
	if err != nil {
		return nil, err
	}
	if wt.base != "" {
		own, err := gitRO(ctx, anc.repo, "merge-base", wt.base, wt.tip)
		if err != nil {
			return nil, err
		}
		inStart, err := anc.contains(ctx, own, start)
		if err != nil {
			return nil, err
		}
		if !inStart {
			start = own
		}
	}
	diffOut, stderr, code, err := gitRORaw(ctx, anc.repo, "diff", "--name-only", "-z", "--no-renames", start, wt.tip)
	if code != 0 || err != nil {
		return nil, fmt.Errorf("git diff %s %s: %s", start, wt.tip, strings.TrimSpace(stderr))
	}
	files := map[string]bool{}
	for _, raw := range bytes.Split(diffOut, []byte{0}) {
		if len(raw) > 0 {
			files[string(raw)] = true
		}
	}
	if isDir(wt.worktree) {
		pin, sErr := pinWorktree(ctx, anc.repo, wt.worktree)
		var statusOut []byte
		if sErr == nil {
			statusOut, _, _, sErr = gitRORaw(ctx, wt.worktree, append(pin, "status", "--porcelain=v2", "-z", "--untracked-files=all")...)
		}
		if sErr == nil {
			fields := bytes.Split(statusOut, []byte{0})
			for i := 0; i < len(fields); i++ {
				field := string(fields[i])
				if field == "" {
					continue
				}
				switch field[0] {
				case '1':
					parts := strings.SplitN(field, " ", 9)
					if len(parts) == 9 && parts[8] != "" {
						files[parts[8]] = true
					}
				case '2':
					parts := strings.SplitN(field, " ", 10)
					if len(parts) == 10 && parts[9] != "" {
						files[parts[9]] = true
					}
					if i+1 < len(fields) {
						i++
						if orig := string(fields[i]); orig != "" {
							files[orig] = true
						}
					}
				case 'u':
					parts := strings.SplitN(field, " ", 11)
					if len(parts) == 11 && parts[10] != "" {
						files[parts[10]] = true
					}
				case '?':
					if len(field) > 2 {
						files[field[2:]] = true
					}
				}
			}
		}
	}
	return files, nil
}
