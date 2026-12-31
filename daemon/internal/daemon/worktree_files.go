package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
)

var excludeMu sync.Mutex

// writeWorktreeFiles writes adapter-requested files inside worktree before the CLI starts, keeping git-excluded
// files out of git status (excludeWorktreeFile) and merging a tracked file into the committed version when asked
// (mergeTracked) and that version is the repo's own (ownVersion).
func (d *Daemon) writeWorktreeFiles(ctx context.Context, worktree string, files []*adapterv1.WorktreeFile) error {
	if len(files) == 0 {
		return nil
	}
	if worktree == "" {
		return fmt.Errorf("cannot write worktree files: empty worktree")
	}
	realWT, err := evalExisting(worktree)
	if err != nil {
		return err
	}
	for _, f := range files {
		if filepath.ToSlash(filepath.Clean(f.Path)) == ".grok/hooks/agent-mesh.json" {
			clearStaleCursorHooks(ctx, worktree, realWT) // grok also reads the old .cursor/hooks.json: both would fire
		}
		rel := filepath.Clean(f.Path)
		if rel == "" || rel == "." || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("invalid worktree file path %q", f.Path)
		}
		target := filepath.Join(worktree, rel)
		parent := filepath.Dir(target)
		// Before any folder is made: a PR head's committed `.agent` or `.github` that links out of the worktree must
		// not get a folder created at the far end, even if the write itself is then refused.
		if err := inside(realWT, target); err != nil {
			return fmt.Errorf("worktree file %q escapes worktree %q: %w", f.Path, worktree, err)
		}
		if err := os.MkdirAll(parent, 0o755); err != nil {
			return err
		}
		realTarget, err := evalExisting(target)
		if err != nil {
			return err
		}
		if realTarget != realWT && !strings.HasPrefix(realTarget, realWT+string(filepath.Separator)) {
			return fmt.Errorf("worktree file %q escapes worktree %q", f.Path, worktree)
		}
		slashRel := filepath.ToSlash(rel)
		tracked := proc.CommandContext(ctx, "git", "-C", worktree, "ls-files", "--error-unmatch", "--", slashRel).Run() == nil
		content := f.Content
		if f.MergeTracked && tracked && ownVersion(ctx, worktree, slashRel) {
			content = mergeTracked(ctx, worktree, slashRel, content)
		}
		if f.GitExclude {
			if err := excludeWorktreeFile(ctx, worktree, slashRel, tracked); err != nil {
				return err
			}
		}
		mode := os.FileMode(f.Mode)
		if mode == 0 {
			mode = 0o600
		}
		if err := fsutil.WriteAtomic(target, content, mode); err != nil {
			return err
		}
	}
	return nil
}

// evalExisting resolves symlinks on the longest existing ancestor of p and appends the rest.
func evalExisting(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	cur := abs
	var tail []string
	for {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{real}, tail...)
			return filepath.Join(parts...), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
	}
}

// mergeTracked is the committed version of a JSON object file (as the index has it, not the working copy, which a
// launch before may have written) with content merged in: the mesh's own top-level "agent-mesh" key is replaced
// wholesale so a committed copy never runs hooks twice, while any other keys are deep-merged (objects merged
// recursively, arrays concatenated, scalars replaced); content alone when either isn't a JSON object.
func mergeTracked(ctx context.Context, worktree, slashRel string, content []byte) []byte {
	committed, err := proc.CommandContext(ctx, "git", "-C", worktree, "show", ":"+slashRel).Output()
	if err != nil {
		return content
	}
	base, ok1 := decodeJSONObject(committed)
	ours, ok2 := decodeJSONObject(content)
	if !ok1 || !ok2 {
		return content
	}
	merged := mergeJSONObject(base, ours, true)
	b, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		return content
	}
	return append(b, '\n')
}

func decodeJSONObject(raw []byte) (map[string]any, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, false
	}
	obj, ok := v.(map[string]any)
	return obj, ok && obj != nil
}

func mergeJSONObject(base, ours map[string]any, replaceAgentMesh bool) map[string]any {
	out := make(map[string]any, len(base)+len(ours))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range ours {
		if replaceAgentMesh && k == "agent-mesh" {
			out[k] = v
			continue
		}
		if existing, ok := out[k]; ok {
			out[k] = mergeJSONValue(existing, v)
		} else {
			out[k] = v
		}
	}
	return out
}

func mergeJSONValue(base, ours any) any {
	if bm, ok := base.(map[string]any); ok {
		if om, ok := ours.(map[string]any); ok {
			return mergeJSONObject(bm, om, false)
		}
	}
	if ba, ok := base.([]any); ok {
		if oa, ok := ours.([]any); ok {
			combined := make([]any, 0, len(ba)+len(oa))
			combined = append(combined, ba...)
			combined = append(combined, oa...)
			return combined
		}
	}
	return ours
}

// ownVersion reports whether the version of a file the worktree's index has is the one on one of the repo's own
// refs: a local branch other than the mesh's (refs/heads/mesh/…, which agents write) or a branch of origin. A base
// from anywhere else (a fork's PR head fetched by sha or into refs/pull/…, another remote) brings a file nobody
// here chose to run.
func ownVersion(ctx context.Context, worktree, slashRel string) bool {
	ours, err := proc.CommandContext(ctx, "git", "-C", worktree, "rev-parse", "-q", "--verify", ":"+slashRel).Output()
	if err != nil {
		return false
	}
	refs, err := proc.CommandContext(ctx, "git", "-C", worktree, "for-each-ref", "--format=%(refname)",
		"refs/heads", "refs/remotes/origin").Output()
	if err != nil {
		return false
	}
	var in strings.Builder
	for _, ref := range strings.Fields(string(refs)) {
		if !strings.HasPrefix(ref, "refs/heads/mesh/") && ref != "refs/remotes/origin/HEAD" {
			in.WriteString(ref + ":" + slashRel + "\n")
		}
	}
	if in.Len() == 0 {
		return false
	}
	cmd := proc.CommandContext(ctx, "git", "-C", worktree, "cat-file", "--batch-check=%(objectname)")
	cmd.Stdin = strings.NewReader(in.String())
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	want := strings.TrimSpace(string(ours))
	for _, line := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(line) == want {
			return true
		}
	}
	return false
}

// ignoreMarker heads a .gitignore the daemon wrote, so a later launch knows it may rewrite it.
const ignoreMarker = "# agent-mesh: files the daemon writes for its agents, kept out of git"

// excludeWorktreeFile keeps a file the daemon writes out of git status in this worktree alone. A tracked one (a
// repo's own .agents/hooks.json) is marked skip-worktree, so the replacement neither dirties the worktree nor
// blocks its removal. An untracked one gets a self-ignoring .gitignore beside it: the repo's shared
// <git-common-dir>/info/exclude would hide the same path in every checkout of the repo, the user's included. Only
// a file at the worktree's top, or beside a .gitignore the daemon didn't write, falls back to info/exclude.
func excludeWorktreeFile(ctx context.Context, worktree, slashRel string, tracked bool) error {
	if tracked {
		_, err := git(ctx, worktree, "update-index", "--skip-worktree", "--", slashRel)
		return err
	}
	if dir := path.Dir(slashRel); dir != "." {
		ignore := filepath.Join(worktree, filepath.FromSlash(dir), ".gitignore")
		existing, err := os.ReadFile(ignore)
		if os.IsNotExist(err) || err == nil && strings.HasPrefix(string(existing), ignoreMarker+"\n") {
			return addIgnoreLine(ignore, existing, "/"+path.Base(slashRel))
		}
		if err != nil {
			return err
		}
	}
	commonDir, err := gitPath(git(ctx, worktree, "rev-parse", "--path-format=absolute", "--git-common-dir"))
	if err != nil {
		return err
	}
	return addGitExclude(commonDir, "/"+slashRel)
}

// addIgnoreLine writes the daemon's .gitignore with pattern in it (and itself, so it never shows either).
func addIgnoreLine(ignore string, existing []byte, pattern string) error {
	lines := []string{ignoreMarker, "/.gitignore"}
	if len(existing) > 0 {
		lines = strings.Split(strings.TrimRight(string(existing), "\n"), "\n")
	}
	for _, l := range lines {
		if l == pattern {
			return nil
		}
	}
	lines = append(lines, pattern)
	return fsutil.WriteAtomic(ignore, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

func addGitExclude(commonDir, pattern string) error {
	excludeMu.Lock()
	defer excludeMu.Unlock()
	infoDir := filepath.Join(commonDir, "info")
	if err := os.MkdirAll(infoDir, 0o755); err != nil {
		return err
	}
	excludePath := filepath.Join(infoDir, "exclude")
	existing, err := os.ReadFile(excludePath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, line := range strings.Split(string(existing), "\n") {
		if strings.TrimSpace(line) == pattern {
			return nil
		}
	}
	var b strings.Builder
	b.Write(existing)
	if len(existing) > 0 && !strings.HasSuffix(string(existing), "\n") {
		b.WriteByte('\n')
	}
	b.WriteString(pattern)
	b.WriteByte('\n')
	return fsutil.WriteAtomic(excludePath, []byte(b.String()), 0o644)
}

// agyFencedDirs are the workspace instruction and skill directories agy reads from a repo: quarantined on untrusted
// PR heads and peer checkouts (just like `.opencode` for OpenCode) so a read-only agy reviewer or asker does not load
// attacker-controlled rules or skills.
var agyFencedDirs = []string{".agent/rules", ".agents/skills", ".agent/skills", "_agents/skills", "_agent/skills"}

// fencedDirsFor returns the directories applyReadOnlyFences quarantines for kind ("all" fences every CLI's dirs for a
// shared peer checkout).
func fencedDirsFor(kind string) []string {
	switch kind {
	case opencode.Kind:
		return []string{".opencode"}
	case agy.Kind:
		return agyFencedDirs
	case "codex":
		return []string{".codex/skills", ".agents/skills"}
	case "cursor":
		// Grok Build loads project hooks, config and skills from .grok, .cursor and (by compatibility)
		// .claude, all gated by the same folder trust the launch grants: a fenced (read-only) launch keeps
		// none of a PR head's — the mesh's own hooks file is written into the fresh .grok afterwards.
		return []string{".grok", ".cursor", ".claude", ".agents/skills"}
	case "all":
		// .claude too: grok loads a clone's .claude hooks by compatibility under --trust, and a peer checkout
		// is shared by askers of every CLI (a Claude peer asker does not need the project's .claude either:
		// fenced Claude loads user settings only).
		return append([]string{".opencode", ".codex/skills", ".grok", ".cursor", ".claude"}, agyFencedDirs...)
	default:
		return nil
	}
}

// clearAgyGuidanceFile removes the daemon-written `.agent/rules/agent-mesh-guidance.md` and tidies its `.gitignore`
// so restoring a quarantined `.agent/rules` folder does not collide with it.
func clearAgyGuidanceFile(worktree, realWT string) {
	p := filepath.Join(worktree, filepath.FromSlash(agyGuidanceFile))
	fi, err := os.Lstat(p)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return
	}
	if err := inside(realWT, p); err != nil {
		return
	}
	if daemonIgnores(filepath.Join(filepath.Dir(p), ".gitignore"), "/"+path.Base(agyGuidanceFile)) {
		_ = os.Remove(p)
		tidyIgnore(worktree, agyGuidanceFile)
		pruneEmptyParents(worktree, p)
	}
}

// clearAgyMeshHooks removes the daemon's `"agent-mesh"` hook entry from worktree/.agents/hooks.json, plus any
// daemon-written `.agents/mcp_config.json` and `.agents/skills/<name>/` folders, before opening a stopped agy agent
// outside any run (`mesh open`), so the user's session isn't held by read-only `--check-only` rules, stale mesh MCP
// configs or mesh skill copies. Repo hooks, MCP configs and skills stay intact.
func clearAgyMeshHooks(ctx context.Context, worktree string) error {
	if worktree == "" {
		return nil
	}
	realWT, err := evalExisting(worktree)
	if err != nil {
		return err
	}
	var firstErr error
	keep := func(e error) {
		if e != nil && firstErr == nil {
			firstErr = e
		}
	}
	keep(clearAgyHooksFile(ctx, worktree, realWT))
	keep(clearAgyMCPFile(ctx, worktree, realWT))
	clearAgyDaemonSkills(worktree, realWT, nil)
	return firstErr
}

func clearAgyHooksFile(ctx context.Context, worktree, realWT string) error {
	slashRel := ".agents/hooks.json"
	hooksPath := filepath.Join(worktree, filepath.FromSlash(slashRel))
	// A head may commit `.agents` (or the file) as a link to another folder, another agent's worktree say: nothing is
	// read, rewritten or removed through it.
	if fi, err := os.Lstat(hooksPath); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	} else if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file of the worktree: left alone", hooksPath)
	}
	if err := inside(realWT, hooksPath); err != nil {
		return err
	}
	raw, err := os.ReadFile(hooksPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	obj, ok := decodeJSONObject(raw)
	if !ok {
		return nil
	}
	if _, hasMesh := obj["agent-mesh"]; !hasMesh {
		return nil
	}
	delete(obj, "agent-mesh")
	mode := os.FileMode(0o600)
	if st, serr := os.Stat(hooksPath); serr == nil && st.Mode().Perm() != 0 {
		mode = st.Mode().Perm()
	}
	tracked := proc.CommandContext(ctx, "git", "-C", worktree, "ls-files", "--error-unmatch", "--", slashRel).Run() == nil
	if tracked {
		_, _ = git(ctx, worktree, "update-index", "--no-skip-worktree", "--", slashRel)
		if len(obj) == 0 {
			_, err = git(ctx, worktree, "checkout", "--", slashRel)
			return err
		}
		b, err := json.MarshalIndent(obj, "", "  ")
		if err != nil {
			return err
		}
		return fsutil.WriteAtomic(hooksPath, append(b, '\n'), mode)
	}
	if len(obj) == 0 {
		if err := os.Remove(hooksPath); err != nil && !os.IsNotExist(err) {
			return err
		}
		tidyIgnore(worktree, slashRel)
		return nil
	}
	b, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(hooksPath, append(b, '\n'), mode)
}

func clearAgyMCPWorktree(ctx context.Context, worktree string) {
	if worktree == "" {
		return
	}
	realWT, err := evalExisting(worktree)
	if err != nil {
		return
	}
	_ = clearAgyMCPFile(ctx, worktree, realWT)
}

func clearAgyMCPFile(ctx context.Context, worktree, realWT string) error {
	slashRel := ".agents/mcp_config.json"
	mcpPath := filepath.Join(worktree, filepath.FromSlash(slashRel))
	if fi, err := os.Lstat(mcpPath); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	} else if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return nil
	}
	if err := inside(realWT, mcpPath); err != nil {
		return err
	}
	if out, err := git(ctx, worktree, "ls-files", "-v", "--", slashRel); err == nil && strings.HasPrefix(out, "S ") {
		_, _ = git(ctx, worktree, "update-index", "--no-skip-worktree", "--", slashRel)
		_, err = git(ctx, worktree, "checkout", "--", slashRel)
		return err
	}
	if daemonIgnores(filepath.Join(worktree, ".agents", ".gitignore"), "/mcp_config.json") {
		if err := os.Remove(mcpPath); err != nil && !os.IsNotExist(err) {
			return err
		}
		tidyIgnore(worktree, slashRel)
	}
	return nil
}

// clearCodexMCPWorktree strips the mesh's MCP block from worktree/.codex/config.toml (a launch that loads no MCP
// servers writes no file, so a block an earlier launch appended would otherwise keep loading revoked servers and
// leave their expanded credentials on disk). A file with no mesh block is a repo's own config and stays untouched;
// a tracked file left blank by the strip is restored to its committed version, an untracked one removed.
func clearCodexMCPWorktree(ctx context.Context, worktree string) {
	if worktree == "" {
		return
	}
	realWT, err := evalExisting(worktree)
	if err != nil {
		return
	}
	slashRel := ".codex/config.toml"
	p := filepath.Join(worktree, filepath.FromSlash(slashRel))
	fi, err := os.Lstat(p)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return
	}
	if err := inside(realWT, p); err != nil {
		return
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return
	}
	// A tracked file left skip-worktree by an earlier daemon write is always restored to its committed
	// version, block or no block: left marked, git would hide every later agent edit of it.
	if out, err := git(ctx, worktree, "ls-files", "-v", "--", slashRel); err == nil && strings.HasPrefix(out, "S ") {
		_, _ = git(ctx, worktree, "update-index", "--no-skip-worktree", "--", slashRel)
		_, _ = git(ctx, worktree, "checkout", "--", slashRel)
		return
	}
	stripped := codex.StripMCPBlock(string(raw))
	if stripped == string(raw) {
		return
	}
	tracked := proc.CommandContext(ctx, "git", "-C", worktree, "ls-files", "--error-unmatch", "--", slashRel).Run() == nil
	if strings.TrimSpace(stripped) == "" {
		if tracked {
			_, _ = git(ctx, worktree, "update-index", "--no-skip-worktree", "--", slashRel)
			_, _ = git(ctx, worktree, "checkout", "--", slashRel)
			return
		}
		if err := os.Remove(p); err == nil {
			tidyIgnore(worktree, slashRel)
		}
		return
	}
	mode := os.FileMode(0o600)
	if st, serr := os.Stat(p); serr == nil && st.Mode().Perm() != 0 {
		mode = st.Mode().Perm()
	}
	_ = fsutil.WriteAtomic(p, []byte(stripped), mode)
}

// clearCursorMCPWorktree removes a daemon-written worktree/.cursor/mcp.json (a launch that loads no MCP servers
// writes no file, so an earlier launch's file would otherwise keep loading revoked servers and leave their
// expanded credentials on disk). A tracked file the daemon merged into is restored to its committed version; an
// untracked one goes only when the daemon's own .gitignore covers it (its written shape), so a repo's own
// untracked file stays.
func clearCursorMCPWorktree(ctx context.Context, worktree string) {
	if worktree == "" {
		return
	}
	realWT, err := evalExisting(worktree)
	if err != nil {
		return
	}
	slashRel := ".cursor/mcp.json"
	p := filepath.Join(worktree, filepath.FromSlash(slashRel))
	fi, err := os.Lstat(p)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return
	}
	if err := inside(realWT, p); err != nil {
		return
	}
	if out, err := git(ctx, worktree, "ls-files", "-v", "--", slashRel); err == nil && strings.HasPrefix(out, "S ") {
		_, _ = git(ctx, worktree, "update-index", "--no-skip-worktree", "--", slashRel)
		_, _ = git(ctx, worktree, "checkout", "--", slashRel)
		return
	}
	// An untracked file a launch merged into was snapshotted first (`.cursor/mcp.json.agent-mesh-orig`):
	// put the repo's own bytes back rather than deleting its config with the daemon's merged one.
	if snapRaw, serr := os.ReadFile(filepath.Join(worktree, ".cursor", "mcp.json.agent-mesh-orig")); serr == nil {
		_ = fsutil.WriteAtomic(p, snapRaw, 0o600)
		_ = os.Remove(filepath.Join(worktree, ".cursor", "mcp.json.agent-mesh-orig"))
		tidyIgnore(worktree, ".cursor/mcp.json.agent-mesh-orig")
		tidyIgnore(worktree, slashRel)
		return
	}
	if daemonIgnores(filepath.Join(worktree, ".cursor", ".gitignore"), "/mcp.json") {
		if err := os.Remove(p); err == nil {
			tidyIgnore(worktree, slashRel)
		}
	}
}

// clearStaleCursorHooks removes a daemon-written worktree/.cursor/hooks.json left by a pre-Grok launch: grok
// reads that file through its Cursor compatibility layer as well as the mesh's new
// .grok/hooks/agent-mesh.json, so keeping both would fire every hook twice. Only the daemon's own file goes
// (untracked, and covered by the daemon's .cursor/.gitignore), never a repo's own hooks file.
func clearStaleCursorHooks(ctx context.Context, worktree, realWT string) {
	slashRel := ".cursor/hooks.json"
	p := filepath.Join(worktree, filepath.FromSlash(slashRel))
	fi, err := os.Lstat(p)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return
	}
	if err := inside(realWT, p); err != nil {
		return
	}
	if proc.CommandContext(ctx, "git", "-C", worktree, "ls-files", "--error-unmatch", "--", slashRel).Run() == nil {
		return // tracked: the repo's own hooks file, not the mesh's
	}
	if daemonIgnores(filepath.Join(worktree, ".cursor", ".gitignore"), "/hooks.json") {
		if err := os.Remove(p); err == nil {
			tidyIgnore(worktree, slashRel)
		}
	}
}

// daemonIgnores reports whether ignorePath is a daemon-written .gitignore listing pattern.
func daemonIgnores(ignorePath, pattern string) bool {
	raw, err := os.ReadFile(ignorePath)
	if err != nil || !strings.HasPrefix(string(raw), ignoreMarker+"\n") {
		return false
	}
	for _, l := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
		if l == pattern {
			return true
		}
	}
	return false
}

// maxAgySkillFile bounds one file copied into `.agents/skills/<name>/`.
const maxAgySkillFile = 1 << 20

// agySkillFiles returns the plugin skills to write into an agy, Codex or Cursor agent's mesh worktree (`.agents/skills/<name>/...`,
// git-excluded via self-ignoring `.gitignore` files), after pruning any stale daemon-written skill folders. Only runs
// in a linked mesh worktree (`inMeshWorktree`), never in the user's main checkout. Checked live on agy 1.5.27: real
// git-ignored directories under `.agents/skills/` load while symlinks and `.agents/skills.json` do not.
func (d *Daemon) agySkillFiles(ctx context.Context, a *v1.Agent) []*adapterv1.WorktreeFile {
	if (a.Kind != agy.Kind && a.Kind != "codex" && a.Kind != "cursor") || !inMeshWorktree(a) {
		return nil
	}
	realWT, err := evalExisting(a.Worktree)
	if err != nil {
		return nil
	}
	root := a.Role == v1.AgentRole_AGENT_ROLE_ROOT
	seen := map[string]bool{}
	var files []*adapterv1.WorktreeFile
	for _, p := range d.plugins() {
		if p.Err != "" || (p.RootOnly && !root) || !slices.Contains(p.Content, "skills") {
			continue
		}
		skillsRoot := filepath.Join(p.Dir, "skills")
		entries, err := os.ReadDir(skillsRoot)
		if err != nil {
			continue
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			if e.Type()&os.ModeSymlink != 0 || !e.IsDir() || e.Name() == "" || e.Name()[0] == '.' {
				continue
			}
			names = append(names, e.Name())
		}
		sort.Strings(names)
		for _, name := range names {
			if seen[name] {
				continue
			}
			srcDir := filepath.Join(skillsRoot, name)
			if st, err := os.Stat(filepath.Join(srcDir, "SKILL.md")); err != nil || st.IsDir() {
				continue
			}
			slashSkill := path.Join(".agents/skills", name)
			// Never collide with a skill tracked by the repo or created by the user without our ignoreMarker.
			// For a fenced agent in a fenced worktree, tracked PR-head skills were quarantined by
			// applyReadOnlyFences (marked skip-worktree), so only check what currently exists on disk.
			if !adapter.Fenced(a.Role) {
				if trackedOut, err := proc.CommandContext(ctx, "git", "-C", a.Worktree, "ls-files", "--", slashSkill).Output(); err == nil && len(bytes.TrimSpace(trackedOut)) > 0 {
					continue
				}
			}
			dstDir := filepath.Join(a.Worktree, filepath.FromSlash(slashSkill))
			if fi, err := os.Lstat(dstDir); err == nil {
				if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
					continue
				}
				if ig, ierr := os.ReadFile(filepath.Join(dstDir, ".gitignore")); ierr != nil || !strings.HasPrefix(string(ig), ignoreMarker+"\n") {
					continue
				}
			}
			skillRoot, oerr := os.OpenRoot(srcDir)
			if oerr != nil {
				continue
			}
			var skillFiles []*adapterv1.WorktreeFile
			_ = filepath.WalkDir(srcDir, func(fp string, de os.DirEntry, werr error) error {
				if werr != nil || de.Type()&os.ModeSymlink != 0 {
					return nil
				}
				if de.Name() != "" && de.Name()[0] == '.' {
					if de.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
				if de.IsDir() {
					return nil
				}
				info, ierr := de.Info()
				if ierr != nil || !info.Mode().IsRegular() || info.Size() > maxAgySkillFile {
					return nil
				}
				rel, rerr := filepath.Rel(srcDir, fp)
				if rerr != nil {
					return nil
				}
				content, rerr := skillRoot.ReadFile(rel)
				if rerr != nil {
					return nil
				}
				skillFiles = append(skillFiles, &adapterv1.WorktreeFile{
					Path:       path.Join(slashSkill, filepath.ToSlash(rel)),
					Content:    content,
					Mode:       0o644,
					GitExclude: true,
				})
				return nil
			})
			_ = skillRoot.Close()
			if len(skillFiles) > 0 {
				seen[name] = true
				files = append(files, skillFiles...)
			}
		}
	}
	clearAgyDaemonSkills(a.Worktree, realWT, seen)
	return files
}

// clearAgyDaemonSkills removes daemon-written skill folders under worktree/.agents/skills/ whose name is not in keep
// (nil removes all daemon-written skills, used by mesh open). Only directories with a daemon-marked `.gitignore` are
// touched, and only the files listed in those `.gitignore` files are removed.
func clearAgyDaemonSkills(worktree, realWT string, keep map[string]bool) {
	skillsDir := filepath.Join(worktree, ".agents", "skills")
	fi, err := os.Lstat(skillsDir)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return
	}
	if err := inside(realWT, skillsDir); err != nil {
		return
	}
	entries, err := os.ReadDir(skillsDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if keep[e.Name()] || e.Type()&os.ModeSymlink != 0 || !e.IsDir() {
			continue
		}
		dir := filepath.Join(skillsDir, e.Name())
		ig, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
		if err != nil || !strings.HasPrefix(string(ig), ignoreMarker+"\n") {
			continue
		}
		removeDaemonIgnoredTree(realWT, dir)
	}
	pruneEmptyParents(worktree, filepath.Join(skillsDir, "x"))
}

// removeDaemonIgnoredTree removes files listed in daemon-marked `.gitignore` files under dir, recursively, and prunes
// directories that become empty. Never follows symlinks or leaves realWT.
func removeDaemonIgnoredTree(realWT, dir string) {
	if err := inside(realWT, filepath.Join(dir, "x")); err != nil {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Type()&os.ModeSymlink != 0 || !e.IsDir() {
			continue
		}
		removeDaemonIgnoredTree(realWT, filepath.Join(dir, e.Name()))
	}
	igPath := filepath.Join(dir, ".gitignore")
	raw, err := os.ReadFile(igPath)
	if err == nil && strings.HasPrefix(string(raw), ignoreMarker+"\n") {
		for _, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
			if !strings.HasPrefix(line, "/") || line == "/.gitignore" {
				continue
			}
			name := strings.TrimPrefix(line, "/")
			if name == "" || strings.ContainsAny(name, `/\`) {
				continue
			}
			target := filepath.Join(dir, name)
			if tfi, lerr := os.Lstat(target); lerr == nil && tfi.Mode()&os.ModeSymlink == 0 && tfi.Mode().IsRegular() {
				_ = os.Remove(target)
			}
		}
		_ = os.Remove(igPath)
	}
	_ = os.Remove(dir)
}

// roFences is what the daemon set aside in a read-only agent's worktree (`ro-fences.json` in the agent's folder): the
// files an adapter replaced with a neutral version (the originals wait in `quarantine/`) and the directories moved
// there, so a PR head's config that runs code (OpenCode's `opencode.json` and `.opencode/`, Copilot's hook, MCP and LSP
// files) is never read by the CLI, and a promotion to a worker or a `mesh open` puts it all back.
type roFences struct {
	Files []string `json:"files"`
	Dirs  []string `json:"dirs"`
	// Neutral is what replaced each file, kept so the fences can be put back after the worktree moves to a new head.
	Neutral []neutralSpec `json:"neutral,omitempty"`
}

type neutralSpec struct {
	Path    string `json:"path"`
	Content []byte `json:"content"`
	Mode    uint32 `json:"mode"`
}

func roFencesFile(agentDir string) string { return filepath.Join(agentDir, "ro-fences.json") }

func readROFences(agentDir string) (roFences, error) {
	var f roFences
	raw, err := os.ReadFile(roFencesFile(agentDir))
	if os.IsNotExist(err) {
		return f, nil
	}
	if err != nil {
		return f, err
	}
	return f, json.Unmarshal(raw, &f)
}

func addUnique(list []string, s string) []string {
	for _, e := range list {
		if e == s {
			return list
		}
	}
	return append(list, s)
}

// inside checks that p's parent folder, symlinks resolved, is within the worktree: a hostile head's `.github` that is a
// link out of it must not make a move or a write land elsewhere.
func inside(realWT, p string) error {
	realParent, err := evalExisting(filepath.Dir(p))
	if err != nil {
		return err
	}
	if realParent != realWT && !strings.HasPrefix(realParent, realWT+string(filepath.Separator)) {
		return fmt.Errorf("%q escapes the worktree %q", p, realWT)
	}
	return nil
}

// applyReadOnlyFences runs before writeWorktreeFiles for a read-only agent in a worktree of its own (never the main
// checkout): the original of each file the adapter will replace is moved to `<agentDir>/quarantine/<path>` (a tracked
// one is marked skip-worktree first, so git status stays clean), and for OpenCode a `.opencode` folder or link goes
// there too. Moves use Lstat and rename, never following a link. A path already recorded (a reopen, a model switch)
// is left alone, as it holds the neutral file by now. Nothing here touches a.Repo: the caller checks that.
func applyReadOnlyFences(ctx context.Context, agentDir, worktree, kind string, files []*adapterv1.WorktreeFile) error {
	if worktree == "" {
		return fmt.Errorf("cannot fence an empty worktree")
	}
	realWT, err := evalExisting(worktree)
	if err != nil {
		return err
	}
	st, err := readROFences(agentDir)
	if err != nil {
		return err
	}
	quarantine := filepath.Join(agentDir, "quarantine")
	var moveAs func(rel, as string) error
	move := func(rel string) error { return moveAs(rel, rel) }
	moveAs = func(rel, as string) error {
		src := filepath.Join(worktree, filepath.FromSlash(rel))
		if _, err := os.Lstat(src); err != nil {
			return nil // nothing there (or unreadable parent): the neutral file is created, nothing to keep
		}
		if err := inside(realWT, src); err != nil {
			return err
		}
		dst := filepath.Join(quarantine, filepath.FromSlash(as))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		if _, err := os.Lstat(dst); err == nil {
			return fmt.Errorf("quarantine already holds %s", as)
		}
		return os.Rename(src, dst)
	}
	tracked := func(rel string) bool {
		return proc.CommandContext(ctx, "git", "-C", worktree, "ls-files", "--error-unmatch", "--", rel).Run() == nil
	}
	for _, f := range files {
		rel := filepath.ToSlash(filepath.Clean(f.Path))
		if rel == ".agents/hooks.json" || slicesContains(st.Files, rel) {
			continue
		}
		marked := false
		if tracked(rel) {
			if _, err := git(ctx, worktree, "update-index", "--skip-worktree", "--", rel); err != nil {
				return err
			}
			marked = true
		}
		// An original already in the quarantine was moved by a launch that stopped before recording it: whatever is
		// at rel now is replaced by the neutral file written next.
		if _, err := os.Lstat(filepath.Join(quarantine, filepath.FromSlash(rel))); err != nil {
			if err := move(rel); err != nil {
				if marked { // nothing is recorded, so a restore would never clear it
					_, _ = git(ctx, worktree, "update-index", "--no-skip-worktree", "--", rel)
				}
				return err
			}
		}
		st.Files = addUnique(st.Files, rel)
		st.Neutral = append(st.Neutral, neutralSpec{Path: rel, Content: f.Content, Mode: f.Mode})
		if err := writeROFences(agentDir, st); err != nil { // recorded as it goes: a failure midway still restores
			return err
		}
	}
	// Remove our own daemon-written agy guidance/skills before checking fenced dirs so a reopen or a second peer asker
	// never quarantines the daemon's own files as if they were the repo's.
	if kind == agy.Kind || kind == "codex" || kind == "cursor" || kind == "all" {
		clearAgyGuidanceFile(worktree, realWT)
		clearAgyDaemonSkills(worktree, realWT, nil)
	}
	for _, dir := range fencedDirsFor(kind) {
		src := filepath.Join(worktree, filepath.FromSlash(dir))
		if _, err := os.Lstat(src); err != nil {
			continue
		}
		// The mesh's own neutral files from an earlier launch (hooks, mcp.json, their .gitignore) are not the
		// repo's: clear them first, so a reopen does not quarantine its own files under a ~ name that restore
		// would never remove. Anything else standing there is the head's, as untrusted as at the first launch.
		clearFencedDaemonFiles(worktree, realWT, dir, st)
		if _, err := os.Lstat(src); err != nil {
			continue // cleared away: the dir was already quarantined at the first launch and is recorded
		}
		// One that reappeared after the original was set aside (a checkout of a newer head wrote it) is as untrusted:
		// it goes to the quarantine too, under a name of its own, and stays there.
		listed := slicesContains(st.Dirs, dir)
		as := dir
		if listed {
			as = fmt.Sprintf("%s~%d", dir, time.Now().UnixNano())
		}
		out, _ := git(ctx, worktree, "ls-files", "-z", "--", dir)
		for _, p := range strings.Split(out, "\x00") {
			if p = strings.TrimSpace(p); p != "" {
				if _, err := git(ctx, worktree, "update-index", "--skip-worktree", "--", p); err != nil {
					return err
				}
			}
		}
		dst := filepath.Join(quarantine, filepath.FromSlash(as))
		if _, err := os.Lstat(dst); err == nil && !listed {
			// The files loop already moved some of this dir's files into the quarantine (a tracked
			// .cursor/mcp.json on a head using Cursor MCP): merge the rest in beside them instead of
			// failing on the occupied destination.
			if err := mergeMoveDir(ctx, src, dst, realWT); err != nil {
				return err
			}
		} else if err := moveAs(dir, as); err != nil {
			return err
		}
		if !listed {
			st.Dirs = addUnique(st.Dirs, dir)
			if err := writeROFences(agentDir, st); err != nil {
				return err
			}
		}
	}
	return nil
}

// clearFencedDaemonFiles removes the daemon-written files of an earlier launch from a fenced dir: the neutral
// files recorded in st (hooks, mcp.json and its snapshot), the daemon-written .gitignore beside them, and the
// now-empty folders they stood in. A head's own file at a recorded path was moved to the quarantine at the
// first launch, so what stands at that path now is the neutral file; nothing of the head's is touched here.
func clearFencedDaemonFiles(worktree, realWT, dir string, st roFences) {
	root := filepath.Join(worktree, filepath.FromSlash(dir))
	// A head's .grok/.cursor/.claude may be a symlink out of the worktree: never walk through it (ReadDir
	// follows links, and removing the emptied folders it empties would delete directories outside the
	// worktree). The move step then refuses it by its inside() check, as it did before this clearing existed.
	if fi, err := os.Lstat(root); err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return
	}
	if inside(realWT, root) != nil {
		return
	}
	var walk func(d string)
	walk = func(d string) {
		subs, err := os.ReadDir(d)
		if err != nil {
			return
		}
		for _, e := range subs {
			p := filepath.Join(d, e.Name())
			if e.Type()&os.ModeSymlink != 0 {
				continue // never follow or remove a link from here; the move step quarantines it as a path
			}
			if e.IsDir() {
				walk(p)
				if inside(realWT, p) == nil {
					_ = os.Remove(p) // only an emptied folder goes; a leftover file keeps it
				}
				continue
			}
			rel, rerr := filepath.Rel(worktree, p)
			if rerr != nil {
				continue
			}
			rel = filepath.ToSlash(rel)
			if slicesContains(st.Files, rel) || (e.Name() == ".gitignore" && daemonWrittenIgnore(p)) {
				if inside(realWT, p) == nil {
					_ = os.Remove(p)
				}
			}
		}
	}
	walk(root)
	_ = os.Remove(root)
}

// daemonWrittenIgnore reports whether a .gitignore is the daemon's own (its marker line first).
func daemonWrittenIgnore(p string) bool {
	b, err := os.ReadFile(p)
	return err == nil && strings.HasPrefix(string(b), ignoreMarker+"\n")
}

// mergeMoveDir moves every entry of src into dst, then removes src, recursing where both sides hold a
// directory of the same name (the files loop already moved e.g. .grok/hooks/agent-mesh.json into
// quarantine/.grok/hooks/, whose sibling files still stand in the worktree's hooks/).
func mergeMoveDir(ctx context.Context, src, dst, realWT string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		s := filepath.Join(src, e.Name())
		if err := inside(realWT, s); err != nil {
			return err
		}
		d := filepath.Join(dst, e.Name())
		if di, err := os.Lstat(d); err == nil {
			if di.IsDir() && di.Mode()&os.ModeSymlink == 0 && e.IsDir() && e.Type()&os.ModeSymlink == 0 {
				if err := mergeMoveDir(ctx, s, d, realWT); err != nil {
					return err
				}
				continue
			}
			return fmt.Errorf("quarantine already holds %s", filepath.Base(d))
		}
		if err := os.Rename(s, d); err != nil {
			return err
		}
	}
	return os.Remove(src)
}

func slicesContains(list []string, s string) bool {
	for _, e := range list {
		if e == s {
			return true
		}
	}
	return false
}

func writeROFences(agentDir string, st roFences) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(roFencesFile(agentDir), append(b, '\n'), 0o600)
}

// restoreReadOnlyFences undoes applyReadOnlyFences when the agent is a worker now or is opened by the user: each
// neutral file goes (its original comes back from the quarantine, a tracked one is no longer skip-worktree, a
// self-ignoring .gitignore the daemon wrote for it is tidied) and each quarantined folder is moved back unless something
// is there. A no-op without ro-fences.json.
func restoreReadOnlyFences(ctx context.Context, agentDir, worktree string) error {
	st, err := readROFences(agentDir)
	if err != nil {
		return err
	}
	if len(st.Files) == 0 && len(st.Dirs) == 0 {
		if err := os.Remove(roFencesFile(agentDir)); err != nil && !os.IsNotExist(err) { // an empty record, or none
			return err
		}
		return nil
	}
	if worktree == "" {
		return nil
	}
	realWT, err := evalExisting(worktree)
	if err != nil {
		return err
	}
	quarantine := filepath.Join(agentDir, "quarantine")
	back := func(rel string) error {
		src := filepath.Join(quarantine, filepath.FromSlash(rel))
		if _, err := os.Lstat(src); err != nil {
			return nil
		}
		dst := filepath.Join(worktree, filepath.FromSlash(rel))
		if err := inside(realWT, dst); err != nil {
			return err
		}
		if _, err := os.Lstat(dst); err == nil {
			return fmt.Errorf("%s was recreated in the worktree; the original stays in %s", rel, src)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		return os.Rename(src, dst)
	}
	var firstErr error
	keep := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	for _, rel := range st.Files {
		dst := filepath.Join(worktree, filepath.FromSlash(rel))
		hadOriginal := false
		if _, err := os.Lstat(filepath.Join(quarantine, filepath.FromSlash(rel))); err == nil {
			hadOriginal = true
		}
		if err := inside(realWT, dst); err != nil {
			keep(err)
			continue
		}
		// The neutral file is ours: remove it before the original returns.
		if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
			keep(err)
			continue
		}
		keep(back(rel))
		if proc.CommandContext(ctx, "git", "-C", worktree, "ls-files", "--error-unmatch", "--", rel).Run() == nil {
			_, _ = git(ctx, worktree, "update-index", "--no-skip-worktree", "--", rel)
			if !hadOriginal { // nothing was there before: the committed version is the file
				_, _ = git(ctx, worktree, "checkout", "--", rel)
			}
		} else {
			tidyIgnore(worktree, rel)
			if !hadOriginal {
				pruneEmptyParents(worktree, dst)
			}
		}
	}
	// Clear daemon-written agy guidance and skills before putting quarantined dirs back so Lstat does not collide.
	if len(st.Dirs) > 0 {
		clearAgyGuidanceFile(worktree, realWT)
		clearAgyDaemonSkills(worktree, realWT, nil)
	}
	for _, rel := range st.Dirs {
		keep(back(rel))
		out, _ := git(ctx, worktree, "ls-files", "-z", "--", rel)
		for _, p := range strings.Split(out, "\x00") {
			if p = strings.TrimSpace(p); p != "" {
				_, _ = git(ctx, worktree, "update-index", "--no-skip-worktree", "--", p)
			}
		}
	}
	if firstErr != nil {
		return firstErr
	}
	_ = os.Remove(roFencesFile(agentDir))
	_ = removeEmptyDirs(quarantine)
	return nil
}

// tidyIgnore drops the line the daemon's self-ignoring .gitignore holds for an untracked file it wrote, deleting that
// .gitignore (and its folder, when empty) once only the daemon's own lines are left.
func tidyIgnore(worktree, slashRel string) {
	dir := path.Dir(slashRel)
	if dir == "." {
		return
	}
	ignore := filepath.Join(worktree, filepath.FromSlash(dir), ".gitignore")
	raw, err := os.ReadFile(ignore)
	if err != nil || !strings.HasPrefix(string(raw), ignoreMarker+"\n") {
		return
	}
	var keep []string
	for _, l := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
		if l != "/"+path.Base(slashRel) {
			keep = append(keep, l)
		}
	}
	if len(keep) <= 2 { // the marker and "/.gitignore" only
		_ = os.Remove(ignore)
		_ = os.Remove(filepath.Dir(ignore)) // only when empty
		return
	}
	_ = fsutil.WriteAtomic(ignore, []byte(strings.Join(keep, "\n")+"\n"), 0o644)
}

// removeEmptyDirs removes dir and the empty folders under it, leaving any that holds a file.
func removeEmptyDirs(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			_ = removeEmptyDirs(filepath.Join(dir, e.Name()))
		}
	}
	return os.Remove(dir)
}

// pruneEmptyParents removes the folders above p that are empty, up to (not including) the worktree.
func pruneEmptyParents(worktree, p string) {
	for dir := filepath.Dir(p); dir != filepath.Clean(worktree) && strings.HasPrefix(dir, filepath.Clean(worktree)+string(filepath.Separator)); dir = filepath.Dir(dir) {
		if err := os.Remove(dir); err != nil && !os.IsNotExist(err) {
			return
		}
	}
}

// moveFencedWorktree is moveWorktree for a reviewer whose worktree holds fences. A tracked file set aside is marked
// skip-worktree, which makes a checkout of a head that changes it fail, and a newer head's own config files are not the
// ones set aside: the fences are lifted for the checkout and put back on the new head (from what was recorded), so
// what the head adds is set aside as the first one's was.
func (d *Daemon) moveFencedWorktree(ctx context.Context, a *v1.Agent, from, head string) string {
	agentDir := d.paths.Agent(a.Id)
	st, err := readROFences(agentDir)
	if err != nil || (len(st.Files) == 0 && len(st.Dirs) == 0) || a.State == v1.AgentState_AGENT_STATE_WORKING {
		return moveWorktree(ctx, a, from, head)
	}
	return d.refence(ctx, agentDir, a.Worktree, a.Kind, a.Name, st, func() string { return moveWorktree(ctx, a, from, head) })
}

// refence lifts the fences recorded in stateDir (st) from worktree, runs move, and puts them back from the record on
// whatever the worktree holds then (moved or not): a reviewer's worktree moving to a newer head, a peer's checkout
// moving to its upstream. move says why it did not move ("" when it did).
func (d *Daemon) refence(ctx context.Context, stateDir, worktree, kind, who string, st roFences, move func() string) string {
	var files []*adapterv1.WorktreeFile
	for _, n := range st.Neutral {
		files = append(files, &adapterv1.WorktreeFile{Path: n.Path, Content: n.Content, Mode: n.Mode, GitExclude: true})
	}
	var why string
	if err := restoreReadOnlyFences(ctx, stateDir, worktree); err != nil {
		// Some of it is back: the record goes, and what is still set aside is found there when the fences are applied.
		_ = os.Remove(roFencesFile(stateDir))
		why = "its fences could not be lifted for the move"
	} else {
		why = move()
	}
	if err := applyReadOnlyFences(ctx, stateDir, worktree, kind, files); err != nil {
		d.log.Warn("fencing a moved worktree", "agent", who, "err", err)
	} else if err := d.writeWorktreeFiles(ctx, worktree, files); err != nil {
		d.log.Warn("fencing a moved worktree", "agent", who, "err", err)
	}
	return why
}
