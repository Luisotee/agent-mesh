package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Extra write folders (`projects.write_dirs`): folders outside its worktree a project's workers
// may write in, their data folders beside the repo. The OpenCode edit permission
// (externalPermission) and its shell guard (share/opencode/edit-guard.js) allow them alike, through
// AGENT_MESH_WRITE_DIRS; a read-only or planning agent never gets one.
//
// A folder is refused after its links are resolved: `/`, the home folder itself or one that holds
// it, the state folder or one that holds it or sits inside it, a hidden folder of the home
// (~/.ssh, ~/.config: logins and keys live there) and anything touching the host's secret files.
// A folder inside the home is fine, which is the usual case (~/career-data beside ~/career).

// writeDirsPath is one `projects.write_dirs` entry, expanded (`~` is the daemon's home) and
// resolved where its links lead, or why it may not be an agent's write folder.
func (d *Daemon) writeDirsPath(entry string) (string, error) {
	if !filepath.IsAbs(entry) && entry != "~" && !strings.HasPrefix(entry, "~/") {
		return "", fmt.Errorf("%q is not an absolute path (or ~/ for the daemon's home)", entry)
	}
	// The agent's list is joined with the path-list separator: a folder holding one would split into others.
	if strings.ContainsRune(entry, os.PathListSeparator) {
		return "", fmt.Errorf("%q holds %q, which separates a list of folders", entry, os.PathListSeparator)
	}
	p := resolvePath(expandHome(entry))
	if p == "" {
		return "", fmt.Errorf("%q resolves to nothing", entry)
	}
	if strings.ContainsRune(p, os.PathListSeparator) {
		return "", fmt.Errorf("%q resolves to %q, which holds %q, the list separator", entry, p, os.PathListSeparator)
	}
	if filepath.Clean(p) == string(filepath.Separator) {
		return "", fmt.Errorf("%q is the root folder", entry)
	}
	if st, err := os.Stat(p); err == nil && !st.IsDir() {
		return "", fmt.Errorf("%q is a file, not a folder", entry)
	}
	home := ""
	if h, err := os.UserHomeDir(); err == nil && filepath.IsAbs(h) {
		home = resolvePath(h)
	}
	if home != "" {
		if pathInside(p, home) && pathInside(home, p) {
			return "", fmt.Errorf("%q is the home folder", entry)
		}
		if pathInside(home, p) {
			return "", fmt.Errorf("%q holds the home folder", entry)
		}
	}
	state := resolvePath(d.paths.Dir)
	if pathInside(p, state) {
		return "", fmt.Errorf("%q is in the mesh's state folder", entry)
	}
	if pathInside(state, p) {
		return "", fmt.Errorf("%q holds the mesh's state folder", entry)
	}
	if home != "" {
		// The spelling as written too, not only where its links lead: ~/.ssh may itself be a link into a dotfiles repo.
		for _, x := range []string{p, filepath.Clean(expandHome(entry))} {
			rel, err := filepath.Rel(home, x)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				continue
			}
			for _, part := range strings.Split(rel, string(filepath.Separator)) {
				if strings.HasPrefix(part, ".") {
					return "", fmt.Errorf("%q is a hidden folder of the home (%s): logins and keys live there", entry, part)
				}
			}
		}
	}
	for _, s := range adapter.SecretPathsOf(d.paths.Dir) {
		if pathInside(p, s) || pathInside(s, p) {
			return "", fmt.Errorf("%q touches a secret file of this host", entry)
		}
	}
	return p, nil
}

// checkWriteDirsSetting checks a `projects.write_dirs` value as it is set: every folder, by
// writeDirsPath (the leaf's own check has the shape).
func (d *Daemon) checkWriteDirsSetting(v any) error {
	m, _ := v.(map[string]any)
	repos := make([]string, 0, len(m))
	for k := range m {
		repos = append(repos, k)
	}
	sort.Strings(repos)
	for _, repo := range repos {
		list, _ := m[repo].([]any)
		for _, e := range list {
			s, _ := e.(string)
			if _, err := d.writeDirsPath(s); err != nil {
				return invalid("projects.write_dirs[%s]: %v", repo, err)
			}
		}
	}
	return nil
}

// projectWriteDirs is the extra write folders of repo's workers: its entry in
// `projects.write_dirs` (matched as `mode.projects` matches a repo: a path, a bare folder name, a
// worktree by its main checkout), each folder checked again now, and dropped (with a log) when
// writeDirsPath refuses it or it is, holds or sits inside the repo's main checkout, which stays
// read-only.
func (d *Daemon) projectWriteDirs(r store.Reader, repo string) []string {
	if repo == "" {
		return nil
	}
	v, err := d.Setting(r, "projects.write_dirs")
	if err != nil {
		return nil
	}
	m, _ := v.(map[string]any)
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	find := func(dir string) ([]any, bool) {
		for _, k := range keys {
			if !inRepoList([]string{k}, dir) {
				continue
			}
			list, _ := m[k].([]any)
			return list, true // an empty list is an answer: none
		}
		return nil, false
	}
	main := mainCheckout(repo)
	if main == "" {
		main = repo // no git answer (a submodule, a separate git dir, a failed git): the repo itself is the read-only one
	}
	raw, ok := find(repo)
	if !ok && main != "" && main != repo {
		raw, _ = find(main)
	}
	var out []string
	seen := map[string]bool{}
	for _, e := range raw {
		s, _ := e.(string)
		p, err := d.writeDirsPath(s)
		if err != nil {
			d.log.Warn("extra write folder dropped", "repo", repo, "err", err)
			continue
		}
		if main != "" && (pathInside(p, main) || pathInside(main, p)) {
			d.log.Warn("extra write folder dropped: it is, holds or sits inside the repo's main checkout", "repo", repo, "folder", p)
			continue
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// writeDirsEnv gives an OpenCode agent that may edit (not a read-only role, not a planner under
// the deny list) its project's extra write folders, as AGENT_MESH_WRITE_DIRS: the edit permission
// and the shell guard read the same list.
func (d *Daemon) writeDirsEnv(ctx context.Context, a *v1.Agent, env map[string]string) {
	if a.Kind != opencode.Kind || adapter.ReadOnly(a.Role) || a.DenyEdits {
		return
	}
	dirs := d.projectWriteDirs(d.store.Read(ctx), a.Repo)
	if len(dirs) == 0 {
		return
	}
	// A list the host gave (`--agent-env`) stays in front.
	if v := env["AGENT_MESH_WRITE_DIRS"]; v != "" {
		dirs = append([]string{v}, dirs...)
	}
	env["AGENT_MESH_WRITE_DIRS"] = strings.Join(dirs, string(os.PathListSeparator))
}
