package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
)

// What git ignores is not always disposable: a data set, renders or a cloned repository can sit in a folder the repo
// ignores, and `git worktree remove` deletes it without a word when nothing else is uncommitted. So every path that
// removes a worktree (archive and retire, stopping or deleting a run, deleting an agent, the orphan sweep, a peer's
// removal and slimming) asks ignoredData first, and keeps the worktree when it says why. A launch that failed, which
// removes the worktree it made a moment ago, is the one that doesn't ask.

// ignoredKeepBytes is how much git-ignored data a worktree may lose with its removal: caches and settings a tool or the
// user can make again stay under it, a data set does not.
const ignoredKeepBytes = 50 << 20

// ignoredData says why the git-ignored files of a worktree must be kept ("" when none must): more than ignoredKeepBytes
// that no install or build makes again, a repository of its own with work in it, or files that can't be read. Copies
// made from the repo by `.worktreeinclude` don't count.
func ignoredData(ctx context.Context, repo, wt string) string {
	s := ignoredScan{top: wt, repo: repo, sizes: map[string]int64{}}
	if fi, err := os.Lstat(filepath.Join(wt, ".git")); err == nil {
		s.made = fi.ModTime()
	}
	if why := s.checkout(ctx, wt); why != "" {
		return why
	}
	var total int64
	var names []string
	for name, n := range s.sizes {
		total += n
		names = append(names, name)
	}
	if total <= ignoredKeepBytes {
		return ""
	}
	sort.Slice(names, func(i, j int) bool { return s.sizes[names[i]] > s.sizes[names[j]] })
	return fmt.Sprintf("%s holds %s that git ignores and no build makes again", listSome(names, 3), sizeText(total))
}

// ignoredScan adds up the git-ignored files of a worktree and of the repositories inside its ignored folders.
type ignoredScan struct {
	top, repo string
	made      time.Time        // when the worktree was made
	sizes     map[string]int64 // by the ignored path git named, from the worktree's top
}

func (s *ignoredScan) checkout(ctx context.Context, dir string) string {
	raw, stderr, _, err := gitRORaw(ctx, dir, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		if msg := strings.TrimSpace(stderr); msg != "" {
			err = errors.New(msg)
		}
		return "its git-ignored files can't be read: " + firstLine(err.Error())
	}
	for _, line := range strings.Split(string(raw), "\x00") {
		if line == "" {
			continue
		}
		if why := s.path(ctx, filepath.Join(dir, filepath.FromSlash(strings.TrimSuffix(line, "/")))); why != "" {
			return why
		}
	}
	return ""
}

// path adds one ignored file or folder.
func (s *ignoredScan) path(ctx context.Context, root string) string {
	name, why := relTo(s.top, root), ""
	err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if e.IsDir() {
			if remadeFolder(p) {
				if why = clonedWork(ctx, s.top, p); why != "" {
					return fs.SkipAll
				}
				return filepath.SkipDir
			}
			if pathExists(filepath.Join(p, ".git")) {
				if why = clonedWork(ctx, s.top, p); why == "" {
					why = s.checkout(ctx, p)
				}
				if why != "" {
					return fs.SkipAll
				}
				return filepath.SkipDir
			}
			return nil
		}
		if !e.Type().IsRegular() {
			return nil
		}
		fi, err := e.Info()
		if err != nil {
			return err
		}
		if !s.included(p, fi) {
			s.sizes[name] += fi.Size()
		}
		return nil
	})
	if why == "" && err != nil {
		return name + " can't be read: " + firstLine(err.Error())
	}
	return why
}

// included says whether a file is still the copy `.worktreeinclude` made from the repo when the worktree was made.
func (s *ignoredScan) included(p string, fi fs.FileInfo) bool {
	if s.repo == "" || s.made.IsZero() || fi.ModTime().After(s.made.Add(10*time.Minute)) {
		return false
	}
	src, err := os.Lstat(filepath.Join(s.repo, filepath.FromSlash(relTo(s.top, p))))
	return err == nil && src.Mode().IsRegular() && src.Size() == fi.Size()
}

// clonedWork names the first repository with work in it that is cloned at or in an ignored folder of the worktree top ("" when none
// is). A build's output folder can be one (a `dist` checked out from the pages branch), and pip clones into `.venv/src`.
// Of `node_modules` only the folder itself is looked at: installs leave no repository in it.
func clonedWork(ctx context.Context, top, dir string) string {
	repos := []string{dir}
	if filepath.Base(dir) != "node_modules" {
		repos, _ = findCheckouts(ctx, dir)
	}
	for _, r := range repos {
		if !pathExists(filepath.Join(r, ".git")) {
			continue
		}
		if w := nestedWork(ctx, r); w != "" {
			return fmt.Sprintf("the repository %s in it, which git ignores, holds work: %s", relTo(top, r), w)
		}
	}
	return ""
}

// nestedWork is checkoutWork for a repository inside an ignored folder. One with its own `.git` folder goes with all its
// branches and stashes, so each of their commits counts, not only the ones checked out.
func nestedWork(ctx context.Context, dir string) string {
	if why := checkoutWork(ctx, dir); why != "" {
		return why
	}
	if fi, err := os.Lstat(filepath.Join(dir, ".git")); err != nil || !fi.IsDir() {
		return ""
	}
	cnt, err := gitRO(ctx, dir, "rev-list", "--count", "--all", "--not", "--remotes")
	if err != nil {
		return "its commits can't be read: " + firstLine(err.Error())
	}
	if n, _ := strconv.Atoi(cnt); n > 0 {
		return strconv.Itoa(n) + " commit(s) or stashes no remote has"
	}
	return ""
}

// remadeFolder says whether a git-ignored folder is one an install, a build or a tool makes again: what depFolder names,
// and the output folders of the common toolchains, told by the project file beside them.
func remadeFolder(p string) bool {
	parent, name := filepath.Dir(p), filepath.Base(p)
	if depFolder(parent, name) {
		return true
	}
	beside := func(names ...string) bool {
		for _, n := range names {
			if m, _ := filepath.Glob(filepath.Join(globEscape(parent), n)); len(m) > 0 {
				return true
			}
		}
		return false
	}
	switch name {
	case "__pycache__", ".pytest_cache", ".ruff_cache", ".mypy_cache", ".tox", ".nox", ".turbo", ".parcel-cache", ".vite",
		".svelte-kit", ".nuxt", ".kotlin", ".cxx":
		return true
	case ".venv", "venv":
		return pathExists(filepath.Join(p, "pyvenv.cfg"))
	case "bin":
		return beside("go.mod", "*.csproj")
	case "obj":
		return beside("*.csproj")
	case "target":
		return beside("pom.xml")
	case "Pods":
		return beside("Podfile")
	case "build":
		return beside("package.json", "pyproject.toml", "setup.py", "CMakeLists.txt", "pubspec.yaml")
	case "coverage", "test-results", "playwright-report", "storybook-static":
		return beside("package.json")
	}
	return (name == "dist" || strings.HasPrefix(name, "dist-")) && beside("package.json", "pyproject.toml", "setup.py")
}

// globEscape makes a path match only itself in filepath.Glob.
func globEscape(p string) string {
	if os.PathSeparator == '\\' {
		return p // no escape there; `[` in a folder's name only makes the pattern match nothing
	}
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(p)
}

func listSome(names []string, n int) string {
	if len(names) <= n {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:n], ", "), len(names)-n)
}

func sizeText(n int64) string {
	if n >= 1<<30 {
		return humanGB(n)
	}
	return fmt.Sprintf("%d MB", n>>20)
}

// removeCommand is what a person runs to remove a worktree the daemon keeps, with everything in it.
func removeCommand(repo, wt string) string {
	if repo == "" {
		return adapter.ShellQuote("rm", "-rf", wt)
	}
	return adapter.ShellQuote("git", "-C", repo, "worktree", "remove", "--force", wt)
}

// keptWorktrees lists the worktrees of closed and deleted runs that the daemon does not remove by itself, with what
// blocks each: a person decides on them.
func (d *Daemon) keptWorktrees(ctx context.Context) []*v1.KeptWorktree {
	r := d.store.Read(ctx)
	runs, err := r.ListRuns(true)
	if err != nil {
		return nil
	}
	agents, err := r.AllAgents()
	if err != nil {
		return nil
	}
	open := map[string]bool{}
	for _, run := range runs {
		open[run.Id] = run.Status != v1.RunStatus_RUN_STATUS_CLOSED
	}
	type use struct {
		busy bool
		last time.Time
	}
	uses := map[string]*use{}
	for _, a := range agents {
		if a.Worktree == "" {
			continue
		}
		p := filepath.Clean(a.Worktree)
		if uses[p] == nil {
			uses[p] = &use{}
		}
		u := uses[p]
		u.busy = u.busy || hasProcess(a) || a.Bridge || open[a.RunId]
		if t := a.LastActivity.AsTime(); a.LastActivity != nil && t.After(u.last) {
			u.last = t
		}
	}
	var out []*v1.KeptWorktree
	entries, _ := os.ReadDir(d.worktrees())
	for _, e := range entries {
		if !e.IsDir() || e.Name() == "peers" || open[e.Name()] {
			continue
		}
		kids, _ := os.ReadDir(filepath.Join(d.worktrees(), e.Name()))
		for _, k := range kids {
			p := filepath.Join(d.worktrees(), e.Name(), k.Name())
			u := uses[p]
			if ctx.Err() != nil || !k.IsDir() || u != nil && u.busy {
				continue
			}
			repo := repoOfWorktree(ctx, p)
			why := "it is not a git worktree"
			if pathExists(filepath.Join(p, ".git")) {
				if why = checkoutWork(ctx, p); why == "" {
					why = ignoredData(ctx, repo, p)
				}
				if why == "" && repo == "" {
					why = "its repository can't be found"
				}
			}
			if why == "" {
				continue // it goes by itself
			}
			w := &v1.KeptWorktree{RunId: e.Name(), Path: p, Bytes: cachedSize(ctx, p), Reason: why, RemoveCommand: removeCommand(repo, p)}
			if u != nil && !u.last.IsZero() {
				w.LastUsed = timestamppb.New(u.last)
			} else if fi, err := k.Info(); err == nil {
				w.LastUsed = timestamppb.New(fi.ModTime())
			}
			out = append(out, w)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Bytes > out[j].Bytes })
	return out
}
