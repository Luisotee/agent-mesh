package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"sort"

	"github.com/Luisotee/agent-mesh/daemon/internal/plugin"
)

// Declarative plugins (`internal/plugin`): the share folder is the built-in `agent-mesh` plugin, the
// folders under `<share>/plugins/` are bundled ones, and `<state>/plugins/<name>` holds what a device
// installed. Each folder carries plugin.json; nothing in a plugin runs.

// pluginCandidate is a folder the daemon reads a plugin from.
type pluginCandidate struct {
	dir     string
	builtin bool
}

// pluginCandidates lists the share, its bundled plugins then the installed ones, each group in name order.
func (d *Daemon) pluginCandidates() []pluginCandidate {
	var out []pluginCandidate
	if share := d.rt.cfg.Share; share != "" {
		out = append(out, pluginCandidate{dir: share, builtin: true})
		for _, dir := range pluginSubdirs(filepath.Join(share, "plugins")) {
			out = append(out, pluginCandidate{dir: dir, builtin: true})
		}
	}
	for _, dir := range pluginSubdirs(d.paths.Plugins()) {
		out = append(out, pluginCandidate{dir: dir})
	}
	return out
}

// pluginSubdirs are the folders in root, sorted, skipping hidden ones.
func pluginSubdirs(root string) []string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && e.Name() != "" && e.Name()[0] != '.' {
			out = append(out, filepath.Join(root, e.Name()))
		}
	}
	sort.Strings(out)
	return out
}

// plugins loads every plugin folder in the daemon's order (share, then bundled, then installed): a folder
// with no plugin.json is skipped, a broken one is listed with its error. A name seen earlier wins, and the
// winner says the later folder is ignored.
func (d *Daemon) plugins() []*plugin.Plugin {
	var out []*plugin.Plugin
	seen := map[string]*plugin.Plugin{}
	for _, c := range d.pluginCandidates() {
		p := plugin.Load(c.dir, c.builtin)
		if p == nil {
			continue
		}
		if prev, dup := seen[p.Name]; dup {
			ignored := "another plugin of the same name is ignored: " + c.dir
			if p.Err != "" {
				ignored += " (" + p.Err + ")"
			}
			prev.Warnings = append(prev.Warnings, ignored)
			continue
		}
		seen[p.Name] = p
		out = append(out, p)
	}
	return out
}

// pluginDirs are the folders an agent's CLI loads as plugins, in the daemon's order (the share first): a
// plugin is a Claude Code plugin only with its own manifest, and a folder without one has nothing to load.
// Relative paths are left out: an agent's terminal does not share the daemon's working directory. A root-only
// plugin (`root_only` in its manifest) is loaded for a root alone, so a worker's skill listing doesn't carry it.
func (d *Daemon) pluginDirs(root bool) []string {
	var out []string
	for _, p := range d.plugins() {
		if p.RootOnly && !root {
			continue
		}
		if p.Err != "" || !filepath.IsAbs(p.Dir) || !plugin.HasClaudeManifest(p.Dir) {
			continue
		}
		out = append(out, p.Dir)
	}
	return out
}

// pluginProfileDirs are the `profiles/` folders of the loaded plugins. It is the hook the agent-profiles work
// calls from its `d.profileDirs()` (its PR adds the call): a plugin's profile is then `<plugin>:<name>`. Until
// that lands the folders are discovered but nothing picks a plugin profile.
func (d *Daemon) pluginProfileDirs() []string {
	var out []string
	for _, p := range d.plugins() {
		if p.Err != "" || !slices.Contains(p.Content, "profiles") {
			continue
		}
		dir := filepath.Join(p.Dir, "profiles")
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			out = append(out, dir)
		}
	}
	return out
}
