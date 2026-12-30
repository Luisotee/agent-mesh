package daemon

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/clifiles"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
)

// cliFilesName is a kind's name in package clifiles; "" for one that gets no files (Copilot).
func cliFilesName(kind string) string {
	switch kind {
	case claude.Kind, "agy", opencode.Kind, codex.Kind:
		return kind
	case cursor.Kind:
		return "grok"
	}
	return ""
}

// installRoot is the install this daemon keeps the user's CLI files for, by the path the installer used; "" when it isn't
// this daemon's to do: a dev one, or one whose HOME is another's.
func (d *Daemon) installRoot() string {
	root, home := d.cfg.InstallRoot, d.userHome()
	if root == "" || home == "" || !d.ownsUserFiles() {
		return ""
	}
	if isWindows {
		if !within(root, home) {
			return ""
		}
		return root
	}
	// meshd knows its own path with every link resolved (/home can be one), while the installer's links name $HOME's.
	if named := filepath.Join(home, ".local", "lib", "agent-mesh"); sameDir(named, root) {
		return named
	}
	return ""
}

// addCLIFiles gives a CLI installed since the last install its skills, rules and hooks. One that failed is tried again by
// the next meshd or installer.
func (d *Daemon) addCLIFiles(ctx context.Context) {
	root := d.installRoot()
	if root == "" {
		return
	}
	d.cliFilesMu.Lock()
	defer d.cliFilesMu.Unlock()
	rec, err := clifiles.ReadRecord(root)
	if err != nil || rec.CLIs == nil {
		return // the installer has not got to it yet
	}
	var fresh []string
	for _, kind := range d.rt.adapters.Kinds() {
		cli := cliFilesName(kind)
		if cli != "" && d.cliFilesFailed[cli] == "" && !slices.Contains(rec.CLIs, cli) && d.installed(kind) {
			fresh = append(fresh, cli)
		}
	}
	if len(fresh) == 0 {
		return
	}
	err = clifiles.Add(clifiles.Options{Home: d.userHome(), Lib: root, Getenv: os.Getenv, Out: io.Discard,
		Has: func(cli string) bool {
			return slices.ContainsFunc(d.rt.adapters.Kinds(), func(k string) bool { return cliFilesName(k) == cli && d.installed(k) })
		}}, fresh)
	if err != nil {
		d.log.Warn("the skills, rules and hooks of new CLIs", "clis", fresh, "err", err)
		if rec, rerr := clifiles.ReadRecord(root); rerr == nil {
			for _, cli := range fresh {
				if !slices.Contains(rec.CLIs, cli) {
					if d.cliFilesFailed == nil {
						d.cliFilesFailed = map[string]string{}
					}
					d.cliFilesFailed[cli] = err.Error()
				}
			}
		}
		return
	}
	d.syncRulesBlocks(ctx) // the knowledge block goes where a CLI's folder is
	d.log.Info("new CLIs have agent-mesh's skills, rules and hooks", "clis", fresh)
}

// cliFilesState says, for an installed kind, whether the user's own sessions have those files, and if not why.
func (d *Daemon) cliFilesState() func(kind string) (bool, string) {
	root := d.installRoot()
	var rec clifiles.Record
	var err error
	if root != "" {
		rec, err = clifiles.ReadRecord(root)
	}
	return func(kind string) (bool, string) {
		cli := cliFilesName(kind)
		switch {
		case cli == "":
			return false, say.Say("agent-mesh adds nothing to your own sessions of this CLI.")
		case root == "":
			return false, say.Say("agent-mesh’s installer didn’t set it up here, so it adds nothing to your own sessions of this CLI.")
		case err != nil:
			return false, err.Error()
		case slices.Contains(rec.CLIs, cli):
			return true, ""
		}
		if !d.cliFilesMu.TryLock() {
			return false, "" // being written now
		}
		defer d.cliFilesMu.Unlock()
		return false, d.cliFilesFailed[cli]
	}
}
