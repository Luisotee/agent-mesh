package daemon

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// A peer's clone is read, never built, so its file contents are fetched on demand (`--filter=blob:none`): a full clone's
// history of every file ever committed is most of its size. New clones are made that way (`AddPeer`); `hkPeers` converts
// the daemon's older full clones once, by cloning again beside the old one and swapping when nothing reads the peer.

// peerCloneEnv is the environment of a clone or fetch of a peer: never a prompt for a password or a passphrase.
func peerCloneEnv() []string {
	return append(os.Environ(), "GIT_ALLOW_PROTOCOL=https:http:ssh:git:file", "GIT_TERMINAL_PROMPT=0", "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
}

// peerIsBlobless says whether a peer's clone already has its file contents fetched on demand.
func peerIsBlobless(ctx context.Context, repo string) bool {
	f, _ := gitRO(ctx, repo, "config", "--get-regexp", `^remote\..*\.partialclonefilter$`)
	return strings.TrimSpace(f) != ""
}

// hkPeers converts the daemon's own full peer clones to blobless ones (`action: "convert"`, the bytes the clone holds now in a
// plan, the bytes saved when applied). A clone is left when it is the user's own checkout or a folder added by path, has a
// worktree with changes, a commit no remote has, or has an asker with a process.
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
	var items []*v1.HousekeepingItem
	for _, p := range peers {
		if ctx.Err() != nil {
			break
		}
		if !p.Cloned || p.InClone || !pathExists(p.Repo) || peerIsBlobless(ctx, p.Repo) {
			continue
		}
		size := dirSize(ctx, p.Repo)
		why := ""
		for _, a := range agents {
			if peerOwns(a, p) && hasProcess(a) {
				why = "an asker is reading it (" + a.Name + ")"
				break
			}
		}
		if why == "" && pathExists(p.Worktree) {
			if st, err := gitRO(ctx, p.Worktree, "status", "--porcelain"); err != nil || st != "" {
				why = "its checkout has local changes or can't be read"
			}
		}
		if why == "" {
			if cnt, err := gitRO(ctx, p.Repo, "rev-list", "--count", "--branches", "--not", "--remotes"); err != nil || cnt != "0" {
				why = "its clone has a commit no remote has, or can't be read"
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
		return 0, fmt.Errorf("cloning again: %v: %s", err, strings.TrimSpace(string(out)))
	}
	if !peerIsBlobless(ctx, next) {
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
	// Looked at again under the lock: the peer's checkout must still be clean and hold no commit no remote has.
	if st, err := gitRO(ctx, p.Worktree, "status", "--porcelain"); pathExists(p.Worktree) && (err != nil || st != "") {
		_ = os.RemoveAll(next)
		return 0, fmt.Errorf("its checkout has changes")
	}
	if cnt, err := gitRO(ctx, p.Repo, "rev-list", "--count", "--branches", "--not", "--remotes"); err != nil || cnt != "0" {
		_ = os.RemoveAll(next)
		return 0, fmt.Errorf("its clone has a commit no remote has")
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
