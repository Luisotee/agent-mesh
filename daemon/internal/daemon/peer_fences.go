package daemon

// A registered peer is a third party's project: its checkout's config that runs code (OpenCode's `opencode.json` and
// `.opencode/`, Copilot's hook, MCP and LSP files) is set aside for its askers exactly as a reviewer's PR head is
// (`applyReadOnlyFences`), with one difference: the checkout is shared by every asker of the peer, so the record of
// what was set aside belongs to the checkout (`<state>/peer-fences/<key>`), not to an agent. Fences are only ever
// added while the checkout stays where it is; a move to another commit lifts them, checks out and puts them back
// (`movePeerCheckout`), as `moveFencedWorktree` does for a reviewer. The clone's own checkout (`--in-clone`) is the
// user's and is never rewritten, as the user's main checkout never is for a reviewer.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// peerFenced reports whether an agent is a peer's asker in a checkout of the daemon's (never the clone's own).
func peerFenced(a *v1.Agent) bool {
	return a.Peer && a.Worktree != "" && filepath.Clean(a.Worktree) != filepath.Clean(a.Repo)
}

// peerFenceKey names a peer checkout's fence record: by the checkout, so two peers that share one folder (an import
// from bin/mesh) share one record.
func peerFenceKey(worktree string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(worktree)))
	return filepath.Base(filepath.Clean(worktree)) + "-" + hex.EncodeToString(sum[:6])
}

func (d *Daemon) peerFenceDir(worktree string) string {
	return d.paths.PeerFences(peerFenceKey(worktree))
}

// peerFenceLock serializes what changes a peer checkout's fences: an asker's launch, a move to another commit.
func (d *Daemon) peerFenceLock(worktree string) *sync.Mutex {
	return d.agentLock("peer-fence:" + filepath.Clean(worktree))
}

// fencePeerLaunch sets aside, in a peer asker's checkout, what its CLI would run (fenced: the adapter's neutral files,
// adding to what earlier askers of any CLI set aside) and writes all its files, under the checkout's fence lock so a
// move never runs between the two.
func (d *Daemon) fencePeerLaunch(ctx context.Context, a *v1.Agent, fenced, files []*adapterv1.WorktreeFile) error {
	mu := d.peerFenceLock(a.Worktree)
	mu.Lock()
	defer mu.Unlock()
	dir := d.peerFenceDir(a.Worktree)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// Fence every CLI's instruction/plugin folders (`.opencode/`, agy's `.agent/rules` and workspace skill folders)
	// whatever this asker's CLI is, because askers of different CLIs share one peer checkout.
	if err := applyReadOnlyFences(ctx, dir, a.Worktree, "all", neutralizePeerMCPFiles(fenced)); err != nil {
		return fmt.Errorf("fencing %s's checkout: %w", a.Name, err)
	}
	allFiles := append(append([]*adapterv1.WorktreeFile{}, neutralizePeerMCPFiles(files)...), d.agySkillFiles(ctx, a)...)
	return d.writeWorktreeFiles(ctx, a.Worktree, allFiles)
}

// neutralizePeerMCPFiles replaces a peer asker's daemon MCP files (Codex's `.codex/config.toml` with its mesh
// block, Cursor's `.cursor/mcp.json`, agy's `.agents/mcp_config.json`) with empty ones. The checkout is shared by
// every asker of a third-party peer and the fence record persists each file's content (`st.Neutral`), so a granted
// user server's expanded credentials must never be written there for a later asker to read: a peer asker gets no
// user MCP servers in its checkout, whatever the launch named.
func neutralizePeerMCPFiles(files []*adapterv1.WorktreeFile) []*adapterv1.WorktreeFile {
	out := make([]*adapterv1.WorktreeFile, len(files))
	for i, f := range files {
		cp := &adapterv1.WorktreeFile{Path: f.Path, Content: f.Content, Mode: f.Mode, GitExclude: f.GitExclude, MergeTracked: f.MergeTracked}
		switch filepath.ToSlash(filepath.Clean(f.Path)) {
		case ".codex/config.toml":
			cp.Content = nil
		case ".cursor/mcp.json", ".agents/mcp_config.json":
			cp.Content = []byte("{\"mcpServers\":{}}\n")
		}
		out[i] = cp
	}
	return out
}

// movePeerCheckout moves a peer's own checkout to commit (detached), lifting its fences for the checkout (a tracked file
// set aside is skip-worktree, which a checkout that changes it refuses) and putting them back on the new commit, so what
// it adds is set aside too and the checkout is never left unfenced.
func (d *Daemon) movePeerCheckout(ctx context.Context, p *v1.Peer, commit string) error {
	checkout := func() string {
		if _, err := git(ctx, p.Worktree, "checkout", "--quiet", "--detach", commit); err != nil {
			return err.Error()
		}
		return ""
	}
	if p.InClone || filepath.Clean(p.Worktree) == filepath.Clean(p.Repo) {
		if why := checkout(); why != "" {
			return fmt.Errorf("%s", why)
		}
		return nil
	}
	mu := d.peerFenceLock(p.Worktree)
	mu.Lock()
	defer mu.Unlock()
	dir := d.peerFenceDir(p.Worktree)
	st, err := readROFences(dir)
	var why string
	if err != nil || len(st.Files) == 0 && len(st.Dirs) == 0 {
		why = checkout()
	} else {
		why = d.refence(ctx, dir, p.Worktree, "all", p.Name, st, checkout) // every CLI's fenced dirs, as at a launch
	}
	if why != "" {
		return fmt.Errorf("%s", why)
	}
	return nil
}

// dropPeerFences forgets a peer checkout's fence record: the checkout is new (its old one was removed) or gone. With
// restore the originals go back first (a folder the daemon leaves in place, which must be as it found it).
func (d *Daemon) dropPeerFences(ctx context.Context, worktree string, restore bool) {
	mu := d.peerFenceLock(worktree)
	mu.Lock()
	defer mu.Unlock()
	dir := d.peerFenceDir(worktree)
	if restore {
		if err := restoreReadOnlyFences(ctx, dir, worktree); err != nil {
			d.log.Warn("restoring a peer checkout's files", "worktree", worktree, "err", err)
			return // the originals stay in the quarantine
		}
	}
	_ = os.RemoveAll(dir)
}
