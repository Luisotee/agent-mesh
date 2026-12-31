package daemon

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// The first commit of a folder without git, so that a lead can work in it: a worktree has only what is committed. The
// user sees the files first (CheckPlace), and exactly those are committed (`seen`).

const (
	firstCommitShown = 1000
	firstCommitMax   = 20000
	firstCommitLarge = 100 << 20 // GitHub refuses a file of this size
	firstCommitTime  = 30 * time.Second
)

// secretFileRE are names of files that hold keys or logins. A guess by name alone: the user sees the list.
var secretFileRE = regexp.MustCompile(`(?i)(^|/)([^/]*\.env(\.[^/]*)?|\.envrc|\.netrc|\.npmrc|\.pypirc|\.pgpass|\.htpasswd|\.git-credentials|\.dockercfg|id_(rsa|dsa|ecdsa|ed25519)[^/]*|` +
	`client_secret[^/]*\.json|(secrets?|credentials?)(\.(json|ya?ml|toml|ini|txt|env))?|service[-_]?account[^/]*\.json|[^/]*\.(pem|key|p12|pfx|jks|keystore|kdbx|ppk|p8|ovpn|tfvars|tfstate(\.backup)?))$`)

// exampleFileRE are the files of those names that are there to be shared.
var exampleFileRE = regexp.MustCompile(`(?i)\.(example|sample|template|dist)$`)

// firstCommitGit is a git command in a folder that runs nothing of the folder's: no hook, no file monitor, no clean-up
// (which has a hook of its own). ownConfig refuses what flags can't turn off.
func firstCommitGit(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := proc.CommandContext(ctx, "git", append([]string{"-C", dir, "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "commit.gpgsign=false", "-c", "gc.auto=0", "-c", "maintenance.auto=false"}, args...)...) //nolint:gosec // G204: the daemon's own argv, never through a shell
	cmd.Env = append(os.Environ(), "GIT_LITERAL_PATHSPECS=1", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	return cmd
}

func firstCommitRun(cmd *exec.Cmd) error {
	if out, err := cmd.CombinedOutput(); err != nil {
		return problem("git could not make the first commit: %s", gitSaid(string(out), err))
	}
	return nil
}

// firstCommitOf lists what the first commit of dir would hold, and all its files by name.
func firstCommitOf(ctx context.Context, dir string) (*v1.FirstCommit, []string, error) {
	ctx, cancel := context.WithTimeout(ctx, firstCommitTime)
	defer cancel()
	args := []string{"ls-files", "-z", "--cached", "--others", "--exclude-standard"}
	if hasGit(dir) {
		key, err := ownConfig(ctx, dir)
		if err != nil {
			return nil, nil, problem("git could not read the .git/config of %s: make its first commit yourself", shownPath(dir))
		}
		if key != "" {
			return nil, nil, problem("the .git/config of %s sets %s, which could make git run something: make its first commit yourself", shownPath(dir), key)
		}
	} else {
		// git reads the folder's .gitignore files only for a repo: one elsewhere, with this folder as its files.
		tmp, err := os.MkdirTemp("", "mesh-first-commit-")
		if err != nil {
			return nil, nil, err
		}
		defer os.RemoveAll(tmp)
		if out, err := proc.CommandContext(ctx, "git", "init", "-q", "--bare", tmp).CombinedOutput(); err != nil {
			return nil, nil, fmt.Errorf("git init: %v: %s", err, out)
		}
		args = append([]string{"--git-dir=" + tmp, "--work-tree=" + dir, "-c", "core.bare=false"}, args...)
	}
	cmd := firstCommitGit(ctx, dir, args...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	var names []string
	in := bufio.NewReader(out)
	for {
		name, err := in.ReadString(0)
		if err != nil {
			break
		}
		if names = append(names, strings.TrimSuffix(name, "\x00")); len(names) > firstCommitMax {
			cancel()
			_ = cmd.Wait()
			return nil, nil, problem("%s holds more than %d files: name what is not the project's in a .gitignore first", shownPath(dir), firstCommitMax)
		}
	}
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return nil, nil, problem("%s takes too long to read: name what is not the project's in a .gitignore first", shownPath(dir))
		}
		return nil, nil, problem("git could not read %s: %v", shownPath(dir), err)
	}
	slices.Sort(names)
	names = slices.Compact(names)

	fc := &v1.FirstCommit{}
	var add []string
	sum := sha256.New()
	for _, name := range names {
		st, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil {
			continue // in the index, and gone from the folder
		}
		f := &v1.FirstCommitFile{Path: name}
		if !st.IsDir() {
			f.Size = st.Size()
		}
		switch {
		case st.IsDir():
			f.Why = "repo" // git names a folder only for a repo inside this one
		case secretFileRE.MatchString(name) && !exampleFileRE.MatchString(name):
			f.Why = "secret"
		case st.Size() >= firstCommitLarge:
			f.Why = "large"
		}
		fmt.Fprintf(sum, "%s\x00%d\x00%d\x00%s\x00", name, f.Size, st.ModTime().UnixNano(), f.Why)
		if f.Why != "" {
			if len(fc.LeftOut) < firstCommitShown {
				fc.LeftOut = append(fc.LeftOut, f)
			}
			continue
		}
		add = append(add, name)
		fc.Count++
		fc.Size += f.Size
		if len(fc.Files) < firstCommitShown {
			fc.Files = append(fc.Files, f)
		}
	}
	fc.Seen = hex.EncodeToString(sum.Sum(nil))
	return fc, add, nil
}

// checkSeen refuses a first commit of other files than the user saw.
func checkSeen(fc *v1.FirstCommit, seen string) error {
	switch seen {
	case fc.Seen:
		return nil
	case "":
		return problem("The folder needs a first commit: look at its files first")
	}
	return problem("The folder's files changed since you saw them: look again")
}

// makeFirstCommit makes dir a repo, if it is none, with one commit of the files the user saw. What failed is undone.
func makeFirstCommit(ctx context.Context, dir, seen string) (err error) {
	fc, add, err := firstCommitOf(ctx, dir)
	if err != nil {
		return err
	}
	if err := checkSeen(fc, seen); err != nil {
		return err
	}
	return commitAll(ctx, dir, add)
}

// commitAll is the first commit of dir with these files (none: an empty one). It is made in an index of its own, so
// nothing that was staged before comes along, and a failure leaves the repo's own index as it was.
func commitAll(ctx context.Context, dir string, files []string) (err error) {
	if !hasGit(dir) {
		defer func() {
			if err != nil {
				_ = os.RemoveAll(filepath.Join(dir, ".git"))
			}
		}()
		initArgs := []string{"init", "-q"}
		if out, err := proc.CommandContext(ctx, "git", "-C", dir, "config", "--get", "init.defaultBranch").Output(); err != nil || strings.TrimSpace(string(out)) == "" {
			initArgs = append([]string{"-c", "init.defaultBranch=main"}, initArgs...)
		}
		if err := firstCommitRun(firstCommitGit(ctx, dir, initArgs...)); err != nil {
			return err
		}
	}
	tmp, err := os.MkdirTemp("", "mesh-first-commit-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	own := func(args ...string) *exec.Cmd {
		cmd := firstCommitGit(ctx, dir, args...)
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+filepath.Join(tmp, "index"))
		return cmd
	}
	if len(files) > 0 {
		// By force: one staged before counts although a .gitignore names it now.
		cmd := own("add", "--force", "--pathspec-from-file=-", "--pathspec-file-nul")
		cmd.Stdin = strings.NewReader(strings.Join(files, "\x00"))
		if err := firstCommitRun(cmd); err != nil {
			return err
		}
	}
	args := []string{"commit", "-q", "--allow-empty", "--no-verify", "-m", "First commit"}
	if out, err := firstCommitGit(ctx, dir, "config", "user.email").Output(); err != nil || strings.TrimSpace(string(out)) == "" {
		args = append([]string{"-c", "user.name=agent-mesh", "-c", "user.email=meshd@localhost"}, args...)
	}
	if err := firstCommitRun(own(args...)); err != nil {
		return err
	}
	return firstCommitRun(firstCommitGit(ctx, dir, "read-tree", "HEAD"))
}

// plainConfigRE are the settings of a repo's own config that only say how and where it keeps things: what `git init`, a
// remote and a name leave there.
var plainConfigRE = regexp.MustCompile(`^(core\.(repositoryformatversion|filemode|bare|logallrefupdates|ignorecase|precomposeunicode|symlinks|autocrlf|eol|safecrlf|quotepath|longpaths|protectntfs|protecthfs)|` +
	`extensions\.(objectformat|refstorage)|remote\..*\.(url|pushurl|fetch)|branch\..*|user\.(name|email)|init\.defaultbranch|pull\.(rebase|ff)|push\.(default|autosetupremote)|lfs\.repositoryformatversion)$`)

// ownConfig names a setting of a repo's own config that is not a plain one. Git runs commands from many of them (filters,
// hooks, a clean-up's), more with each version, and the repo may have come out of somebody's archive. The user's global
// ones (git-lfs) are theirs.
func ownConfig(ctx context.Context, dir string) (string, error) {
	out, err := firstCommitGit(ctx, dir, "config", "--show-scope", "--includes", "--name-only", "--list").Output()
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(out)) {
		scope, key, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		if (scope == "local" || scope == "worktree") && !plainConfigRE.MatchString(key) {
			return key, nil
		}
	}
	return "", nil
}
