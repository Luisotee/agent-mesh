package daemon

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// A peer's clone is read, never built, so its file contents are fetched on demand (`--filter=blob:none`): a full clone's
// history of every file ever committed is most of its size. New clones are made that way (`AddPeer`); `hkPeers` converts
// the daemon's older full clones once, by cloning again beside the old one and swapping when nothing reads the peer.

// peerCloneEnv is the environment of a clone or fetch of a peer: never a prompt for a password or a passphrase.
func peerCloneEnv() []string {
	return append(os.Environ(), "GIT_ALLOW_PROTOCOL=https:http:ssh:git:file", "GIT_TERMINAL_PROMPT=0", "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
}

// partialClone says whether a clone has its file contents fetched on demand, as a slimmed peer's has.
func partialClone(ctx context.Context, repo string) bool {
	f, _ := gitRO(ctx, repo, "config", "--get-regexp", `^remote\..*\.partialclonefilter$`)
	return strings.TrimSpace(f) != ""
}

// peersDir is the folder peers are cloned under (`peers.dir`, `~` read as the home), "" when it can't be read.
func (d *Daemon) peersDir(r store.Reader) string {
	v, err := d.settingString(r, "peers.dir")
	if err != nil || v == "" {
		return ""
	}
	return filepath.Clean(expandHome(v))
}

// scpLike is git's `user@host:path` form of a remote.
var scpLike = regexp.MustCompile(`^[^/:]+:`)

// peerRemakeable says why the daemon may not remove or re-clone a peer's clone ("" when it may). A clone it made (`Cloned`) or one in
// `peers.dir` (the user's research folder, which the user has said is the daemon's to slim) qualifies only when it is clean: a real
// clone (a `.git` folder), a working tree with no uncommitted file, no commit on a
// local branch, on HEAD or in the peer's checkout that the remote it is cloned from again does not have, no stash, no other worktree of it than the peer's own, and an origin URL that answers
// `git ls-remote` (so the clone can be made again) and lists every tag the clone has. The user's own checkout (`InClone`) and a folder added by path elsewhere never do.
func (d *Daemon) peerRemakeable(ctx context.Context, peersDir string, p *v1.Peer) string {
	switch {
	case p.InClone:
		return "it works in your own checkout"
	case !p.Cloned && (peersDir == "" || !within(p.Repo, peersDir)):
		return "it is a folder added by path outside peers.dir"
	case p.Repo == "" || filepath.Clean(p.Repo) == filepath.Dir(filepath.Clean(p.Repo)):
		return "its folder is not a path"
	}
	if !p.Cloned {
		// Read through symlinks: a link inside peers.dir to a checkout elsewhere (your own project) is not the daemon's to slim.
		real, e1 := filepath.EvalSymlinks(p.Repo)
		root, e2 := filepath.EvalSymlinks(peersDir)
		if e1 != nil || e2 != nil || !within(real, root) {
			return "it resolves outside peers.dir (a symlink) or can't be read"
		}
	}
	if fi, err := os.Lstat(filepath.Join(p.Repo, ".git")); err != nil || !fi.IsDir() {
		return "it is not a clone (no .git folder)"
	}
	// Uncommitted files in the clone's own working tree, whoever made it (the daemon's first clones were checked out; one made again has no
	// index, which is how a never-checked-out clone is told from one whose files are all deleted).
	if pathExists(filepath.Join(p.Repo, ".git", "index")) {
		if st, err := gitRO(ctx, p.Repo, "status", "--porcelain"); err != nil || st != "" {
			return "its working tree has uncommitted files or can't be read"
		}
	}
	// The remote it would be cloned from again: only commits that remote has count as safe.
	remote := p.GetUpstream().GetRemote()
	if remote == "" {
		remote = "origin"
	}
	url, err := gitRO(ctx, p.Repo, "remote", "get-url", remote)
	if err != nil || url == "" {
		return "it has no origin URL"
	}
	if !strings.Contains(url, "://") && !strings.HasPrefix(url, "/") && !scpLike.MatchString(url) {
		return "its origin is a relative path, which a clone made by the daemon could not resolve"
	}
	here := "--remotes=" + remote
	checks := []struct {
		dir  string
		args []string
	}{
		{p.Repo, []string{"rev-list", "--count", "--branches", "--not", here}},
		{p.Repo, []string{"rev-list", "--count", "HEAD", "--not", here}},
	}
	if pathExists(p.Worktree) {
		// A commit made in the peer's own checkout (a detached HEAD no branch holds) is work too.
		checks = append(checks, struct {
			dir  string
			args []string
		}{p.Worktree, []string{"rev-list", "--count", "HEAD", "--not", here}})
	}
	for _, c := range checks {
		if cnt, err := gitRO(ctx, c.dir, c.args...); err != nil || cnt != "0" {
			return "it has commits that " + remote + " does not have, or they can't be read"
		}
	}
	if st, err := gitRO(ctx, p.Repo, "stash", "list"); err != nil || st != "" {
		return "it has a stash, or it can't be read"
	}
	if why := ignoredData(ctx, "", p.Repo); why != "" {
		return why
	}
	if pathExists(p.Worktree) {
		if why := ignoredData(ctx, p.Repo, p.Worktree); why != "" {
			return why
		}
	}
	wts, err := gitRO(ctx, p.Repo, "worktree", "list", "--porcelain")
	if err != nil {
		return "its worktrees can't be read"
	}
	for _, line := range strings.Split(wts, "\n") {
		if w, ok := strings.CutPrefix(line, "worktree "); ok && filepath.Clean(w) != filepath.Clean(p.Repo) && filepath.Clean(w) != filepath.Clean(p.Worktree) {
			return "it has another worktree (" + w + ")"
		}
	}
	lctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(lctx, "git", "ls-remote", "--tags", "--", url)
	cmd.Env, cmd.Dir = peerCloneEnv(), p.Repo
	out, err := cmd.Output()
	if err != nil {
		return "its origin URL does not answer (git ls-remote), so it could not be cloned again"
	}
	// A tag the remote does not have is local work too (a clone again would lose it).
	remoteTags := map[string]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		if _, ref, ok := strings.Cut(line, "\t"); ok {
			remoteTags[strings.TrimSuffix(ref, "^{}")] = true
		}
	}
	local, err := gitRO(ctx, p.Repo, "for-each-ref", "--format=%(refname)", "refs/tags")
	if err != nil {
		return "its tags can't be read"
	}
	for _, ref := range strings.Fields(local) {
		if !remoteTags[ref] {
			return "it has a tag the remote does not (" + strings.TrimPrefix(ref, "refs/tags/") + ")"
		}
	}
	return ""
}

// peerUnusedSince is when a peer was last asked (when it was added if never).
func peerUnusedSince(p *v1.Peer) time.Time {
	t := p.Added.AsTime()
	if p.Asked != nil && p.Asked.AsTime().After(t) {
		t = p.Asked.AsTime()
	}
	return t
}

// slimPerPass is how many clones one pass converts: each is a fresh clone that can take minutes, so the rest wait for the next pass.
const slimPerPass = 4

// hkPeers converts a peer's full clone to a blobless one (`action: "convert"`, the bytes the clone holds now in a plan, the bytes saved
// when applied): the daemon's own clones and those in `peers.dir`, when `peerRemakeable` allows it, no asker has a process, the peer's
// worktree is clean, and it is not past `housekeeping.peer_clone_ttl_days` (that one is removed instead). A clone that is left is
// listed with the reason.
func (d *Daemon) hkPeers(ctx context.Context, apply bool) []*v1.HousekeepingItem {
	r := d.store.Read(ctx)
	peers, err := r.ListPeers("")
	if err != nil {
		return nil
	}
	agents, err := r.AllAgents()
	if err != nil {
		return nil
	}
	ttl, _ := d.settingInt(r, "housekeeping.peer_clone_ttl_days")
	dir := d.peersDir(r)
	var items []*v1.HousekeepingItem
	converted := 0
	for _, p := range peers {
		if ctx.Err() != nil {
			break
		}
		if p.InClone || !pathExists(p.Repo) || partialClone(ctx, p.Repo) {
			continue
		}
		if ttl > 0 && peerUnusedSince(p).Before(d.now().Add(-time.Duration(ttl)*24*time.Hour)) && (p.Cloned || within(p.Repo, dir)) {
			continue // `peer_clones` removes it
		}
		size := dirSize(ctx, p.Repo)
		why := d.peerRemakeable(ctx, dir, p)
		for _, a := range agents {
			if why == "" && peerOwns(a, p) && hasProcess(a) {
				why = "an asker is reading it (" + a.Name + ")"
			}
		}
		if why == "" && pathExists(p.Worktree) {
			if st, err := gitRO(ctx, p.Worktree, "status", "--porcelain"); err != nil || st != "" {
				why = "its checkout has local changes or can't be read"
			}
		}
		if why != "" {
			items = append(items, keepItem("peers", p.Repo, size, "not converted to a blobless clone: "+why))
			continue
		}
		if !apply {
			items = append(items, &v1.HousekeepingItem{Rule: "peers", Path: p.Repo, Bytes: size, Action: "convert",
				Reason: "cloned again without file contents (the size shown is what it holds now)"})
			continue
		}
		if converted >= slimPerPass {
			continue
		}
		converted++
		saved, err := d.slimPeer(ctx, p)
		if err != nil {
			items = append(items, keepItem("peers", p.Repo, size, "not converted: "+firstLine(err.Error())))
			continue
		}
		items = append(items, &v1.HousekeepingItem{Rule: "peers", Path: p.Repo, Bytes: saved, Action: "convert"})
	}
	return items
}

// slimTried keeps the peers a conversion was tried for in this run of the daemon (by name and repo), whatever came of it: a remote
// that does not support filters would be cloned again every hour otherwise.
var slimTried sync.Map

// slimPeer clones a peer's repository again without file contents beside it (outside the peer's lock: it can take minutes), then
// swaps it in under the lock and makes the peer's worktree again. The old clone is kept until the new one works, and put back if
// it does not. It returns the bytes saved.
func (d *Daemon) slimPeer(ctx context.Context, p *v1.Peer) (int64, error) {
	if _, tried := slimTried.LoadOrStore(p.Name+"\x00"+p.Repo, true); tried {
		return 0, fmt.Errorf("tried already since the daemon started")
	}
	remote := p.GetUpstream().GetRemote()
	if remote == "" {
		remote = "origin"
	}
	url, err := git(ctx, p.Repo, "remote", "get-url", remote)
	if err != nil || url == "" {
		return 0, fmt.Errorf("its remote can't be read")
	}
	stamp := strconv.FormatInt(time.Now().Unix(), 10)
	next, old := p.Repo+".slim-"+stamp, p.Repo+".old-"+stamp
	cctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(cctx, "git", "clone", "--quiet", "--filter=blob:none", "--no-checkout", "--", url, next)
	cmd.Env = peerCloneEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = os.RemoveAll(next)
		return 0, fmt.Errorf("cloning again: %v: %s", err, redactURLsIn(strings.TrimSpace(string(out)), url))
	}
	if !partialClone(ctx, next) {
		_ = os.RemoveAll(next)
		return 0, fmt.Errorf("the remote does not serve a filtered clone")
	}
	mu := d.agentLock("peer:" + p.Name)
	mu.Lock()
	defer mu.Unlock()
	cur, err := d.store.Read(ctx).GetPeer(p.Name)
	if err != nil {
		_ = os.RemoveAll(next)
		return 0, err
	}
	p = cur
	if agents, err := d.store.Read(ctx).AllAgents(); err == nil {
		for _, a := range agents {
			if peerOwns(a, p) && hasProcess(a) {
				_ = os.RemoveAll(next)
				return 0, fmt.Errorf("an asker started meanwhile")
			}
		}
	}
	// Looked at again under the lock: the peer's checkout must still be clean and hold nothing no remote has.
	if st, err := gitRO(ctx, p.Worktree, "status", "--porcelain"); pathExists(p.Worktree) && (err != nil || st != "") {
		_ = os.RemoveAll(next)
		return 0, fmt.Errorf("its checkout has changes")
	}
	if why := d.peerRemakeable(ctx, d.peersDir(d.store.Read(ctx)), p); why != "" {
		_ = os.RemoveAll(next)
		return 0, fmt.Errorf("%s", why)
	}
	// The commit the peer last saw must be in the new clone, or the swap would lose the place its next ask compares with.
	if p.Seen != "" {
		if _, err := git(ctx, next, "cat-file", "-e", p.Seen+"^{commit}"); err != nil {
			_ = os.RemoveAll(next)
			return 0, fmt.Errorf("the commit it last saw is not in the new clone")
		}
	}
	before := dirSize(ctx, p.Repo)
	// Swap: the worktree (a linked one of the old clone) goes first, so nothing points into the folder moved away.
	if pathExists(p.Worktree) {
		if _, err := git(ctx, p.Repo, "worktree", "remove", p.Worktree); err != nil {
			_ = os.RemoveAll(next)
			return 0, fmt.Errorf("its worktree would not be removed: %s", firstLine(err.Error()))
		}
	}
	if err := os.Rename(p.Repo, old); err != nil {
		_ = os.RemoveAll(next)
		_ = d.ensurePeerWorktree(ctx, p)
		return 0, err
	}
	if err := os.Rename(next, p.Repo); err != nil {
		_ = os.Rename(old, p.Repo)
		_ = os.RemoveAll(next)
		_ = d.ensurePeerWorktree(ctx, p)
		return 0, err
	}
	if err := d.ensurePeerWorktree(ctx, p); err != nil {
		// Put the old clone back: a peer without a worktree answers nothing.
		_ = os.RemoveAll(p.Repo)
		_ = os.Rename(old, p.Repo)
		_ = d.ensurePeerWorktree(ctx, p)
		return 0, err
	}
	// It is the daemon's clone now (made by it, from this URL): a TTL removal can make it again, and the registry says so. Recorded
	// before the old clone goes: if it can't be, the old one stays beside the new.
	p.Cloned, p.CloneUrl = true, url
	if err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error { return tx.PutPeer(p) }); err != nil {
		return 0, fmt.Errorf("the swap is done but recording it failed (the old clone is kept at %s): %v", old, err)
	}
	_ = removeAllWritable(old)
	return before - dirSize(ctx, p.Repo), nil
}

// behindNote says how many commits a checkout is behind the upstream head when it could not be moved to it ("" when it is not behind).
func behindNote(ctx context.Context, p *v1.Peer, at, head, where string) string {
	if at == "" || head == "" || at == head {
		return ""
	}
	cnt, err := git(ctx, p.Repo, "rev-list", "--count", at+".."+head)
	if err != nil {
		return ""
	}
	n, _ := strconv.Atoi(cnt)
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("Your checkout is %d commit(s) behind %s (%s).", n, where, short(head))
}
