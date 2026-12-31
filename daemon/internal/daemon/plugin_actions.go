package daemon

import (
	"context"
	"errors"
	"fmt"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/plugin"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// pluginInstallMu serializes the cap check and the rename of an install; one daemon owns one plugins folder.
var pluginInstallMu sync.Mutex

// The plugin actions: list what this host carries (any actor), and install or remove a declarative plugin
// (a device only). Installing copies the folder, never runs it; a git URL is resolved to a full commit and
// pinned in the lock file beside the content.

// ListPlugins lists the share plugin, its bundled plugins and what a device installed.
func (d *Daemon) ListPlugins(ctx context.Context, req *connect.Request[v1.ListPluginsRequest]) (*connect.Response[v1.ListPluginsResponse], error) {
	out := &v1.ListPluginsResponse{}
	for _, p := range d.plugins() {
		out.Plugins = append(out.Plugins, pluginMessage(p))
	}
	return connect.NewResponse(out), nil
}

// pluginMessage is a loaded plugin as the API shows it.
func pluginMessage(p *plugin.Plugin) *v1.Plugin {
	m := &v1.Plugin{Name: p.Name, Description: p.Description, Kind: p.Kind, Dir: p.Dir, Builtin: p.Builtin,
		Content: p.Content, Skills: p.Skills(), Error: p.Err, Warnings: p.Warnings}
	for _, f := range p.ProfileFiles() {
		m.Profiles = append(m.Profiles, strings.TrimSuffix(filepath.Base(f), ".md"))
	}
	if p.Lock != nil {
		m.Source, m.Commit = p.Lock.Source, p.Lock.Commit
	}
	return m
}

// InstallPlugin installs a declarative plugin from a folder or a git URL, under <state>/plugins/<name>.
func (d *Daemon) InstallPlugin(ctx context.Context, req *connect.Request[v1.InstallPluginRequest]) (*connect.Response[v1.InstallPluginResponse], error) {
	m := req.Msg
	procedure := agentmeshv1connect.MeshServiceInstallPluginProcedure
	replayed := &v1.InstallPluginResponse{}
	if ok, err := replayPluginWrite(ctx, d, m.Meta, procedure, replayed); err != nil {
		return nil, err
	} else if ok {
		return connect.NewResponse(replayed), nil
	}
	lead, err := d.mayTrust(ctx, byWord)
	if err != nil {
		return nil, err
	}
	src := strings.TrimSpace(m.Source)
	if src == "" || strings.HasPrefix(src, "-") {
		return nil, invalid("give the plugin folder or the git URL to install")
	}
	display := redactedSource(src) // errors and the stored source must not carry a URL's credentials
	ref := m.Ref
	if ref == "" {
		ref = "HEAD"
	}
	if strings.HasPrefix(ref, "-") || !refPartRE.MatchString(ref) {
		return nil, invalid("ref %q: a branch, tag or commit name", ref)
	}
	if err := os.MkdirAll(d.paths.Plugins(), 0o700); err != nil {
		return nil, err
	}
	staging, err := os.MkdirTemp(d.paths.Plugins(), ".install-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(staging)
	tree := filepath.Join(staging, "tree")
	source, commit := "", ""
	if isURL(src) {
		if !cloneURLOK.MatchString(src) {
			return nil, invalid("%q is not a URL git may clone from here (https, ssh, git, file or user@host:path)", display)
		}
		cctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		cmd := proc.CommandContext(cctx, "git", "clone", "--quiet", "--", src, tree)
		cmd.Env = append(os.Environ(), "GIT_ALLOW_PROTOCOL=https:http:ssh:git:file", "GIT_TERMINAL_PROMPT=0",
			"GIT_SSH_COMMAND=ssh -o BatchMode=yes")
		if out, err := cmd.CombinedOutput(); err != nil {
			message := strings.TrimSpace(string(out))
			if display != src {
				message = strings.ReplaceAll(message, src, display)
			}
			return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("cloning %s: %v: %s", display, err, message))
		}
		sha, err := resolvePluginRef(ctx, tree, ref)
		if err != nil {
			return nil, invalid("%s has no branch, tag or commit %q", display, ref)
		}
		commit = sha
		if _, err := git(ctx, tree, "checkout", "--quiet", "--detach", commit); err != nil {
			return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("checking out %s at %s: %w", display, commit, err))
		}
		os.RemoveAll(filepath.Join(tree, ".git"))
		if err := checkPluginTree(tree); err != nil {
			return nil, invalid("plugin %s: %v", display, err)
		}
		source = redactedSource(src)
	} else {
		abs, err := filepath.Abs(expandHome(src))
		if err != nil {
			return nil, invalid("source: %v", err)
		}
		if st, err := os.Stat(abs); err != nil || !st.IsDir() {
			return nil, invalid("%s is not a folder", display)
		}
		if err := copyPluginTree(abs, tree); err != nil {
			return nil, invalid("copying %s: %v", display, err)
		}
		source = abs
	}
	p := plugin.Load(tree, false)
	if p == nil {
		return nil, invalid("%s has no %s at its root", display, plugin.ManifestFile)
	}
	if p.Err != "" {
		return nil, invalid("plugin %s: %s", p.Name, p.Err)
	}
	if p.Name == plugin.BuiltinName {
		return nil, invalid("%s is the name of the built-in share plugin", p.Name)
	}
	if un := plugin.Unloaded(plugin.Manifest{Content: p.Content}); len(un) > 0 {
		return nil, invalid("plugin %s declares %s, which this agent-mesh does not load yet", p.Name, strings.Join(un, ", "))
	}
	if slices.Contains(p.Content, "skills") && !plugin.HasClaudeManifest(tree) {
		return nil, invalid("plugin %s declares skills without %s, so Claude Code would not load them", p.Name, plugin.ClaudeManifest)
	}
	if lead != nil {
		if runs := plugin.ClaudeExecutables(tree); len(runs) > 0 {
			return nil, denied("plugin %s holds what a CLI may run by itself (%s): installing it stays for the user (Settings › Plugins)", p.Name, strings.Join(runs, ", "))
		}
	}
	// One install at a time for the count and the rename: two concurrent installs at 19 plugins would both
	// pass the cap and leave 21 folders (and an over-long agent argv). The clone and copy above are outside it.
	pluginInstallMu.Lock()
	defer pluginInstallMu.Unlock()
	installed := 0
	for _, q := range d.plugins() {
		if q.Name == p.Name {
			if q.Builtin {
				return nil, invalid("a built-in plugin is named %s", p.Name)
			}
			return nil, connect.NewError(connect.CodeAlreadyExists, fmt.Errorf("a plugin named %s is installed: remove it first", p.Name))
		}
		if !q.Builtin {
			installed++
		}
	}
	if installed >= plugin.MaxCount {
		return nil, connect.NewError(connect.CodeResourceExhausted,
			fmt.Errorf("this host has %d installed plugins (the cap): remove one first", plugin.MaxCount))
	}
	if err := d.takeTrust(ctx, lead); err != nil {
		return nil, err
	}
	if err := plugin.WriteLock(tree, plugin.Lock{Source: source, Commit: commit, InstalledAt: d.now(), Content: p.Content}); err != nil {
		return nil, err
	}
	final := d.paths.Plugin(p.Name)
	if err := os.Rename(tree, final); err != nil {
		return nil, connect.NewError(connect.CodeAlreadyExists, fmt.Errorf("a folder named %s is already in %s", p.Name, d.paths.Plugins()))
	}
	installedPlugin := plugin.Load(final, false)
	if installedPlugin == nil {
		os.RemoveAll(final)
		return nil, connect.NewError(connect.CodeInternal, errors.New("the installed plugin disappeared before it could be read"))
	}
	out := &v1.InstallPluginResponse{Plugin: pluginMessage(installedPlugin)}
	if _, err := d.write(ctx, m.Meta, procedure, out, func(*store.Tx) error { return nil }); err != nil {
		os.RemoveAll(final)
		return nil, err
	}
	if lead != nil {
		d.tellTrust(ctx, lead, say.Say("{agent} installed the plugin {plugin}", lead.Name, p.Name), say.Say("Undo: remove it in Settings, under Plugins."), false)
	}
	return connect.NewResponse(out), nil
}

// RemovePlugin removes an installed plugin's folder. A built-in or bundled plugin cannot be removed.
func (d *Daemon) RemovePlugin(ctx context.Context, req *connect.Request[v1.RemovePluginRequest]) (*connect.Response[v1.RemovePluginResponse], error) {
	m := req.Msg
	procedure := agentmeshv1connect.MeshServiceRemovePluginProcedure
	replayed := &v1.RemovePluginResponse{}
	if ok, err := replayPluginWrite(ctx, d, m.Meta, procedure, replayed); err != nil {
		return nil, err
	} else if ok {
		return connect.NewResponse(replayed), nil
	}
	lead, err := d.mayTrust(ctx, byWord)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(m.Name)
	if !plugin.NameRE.MatchString(name) {
		return nil, invalid("name %q: use lower-case letters, digits and dashes", name)
	}
	for _, p := range d.plugins() {
		if p.Name == name && p.Builtin {
			return nil, invalid("the built-in plugin %s cannot be removed", name)
		}
	}
	dir := d.paths.Plugin(name)
	if rel, err := filepath.Rel(d.paths.Plugins(), dir); err != nil || strings.HasPrefix(rel, "..") {
		return nil, invalid("name %q is not a plugin folder", name)
	}
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("no plugin named %s", name))
	} else if err != nil {
		return nil, err
	}
	if err := d.takeTrust(ctx, lead); err != nil {
		return nil, err
	}
	source := ""
	if lock, err := plugin.ReadLock(dir); err == nil && lock != nil {
		source = lock.Source
	}
	// Move the folder aside first: a refused request (expired, a store error) must not have destroyed it, and a
	// retry that replays a recorded removal must not see it listed. A hidden tombstone is not a plugin.
	tomb := filepath.Join(d.paths.Plugins(), fmt.Sprintf(".removing-%s-%d", name, d.now().UnixNano()))
	if err := os.Rename(dir, tomb); err != nil {
		return nil, err
	}
	out := &v1.RemovePluginResponse{Name: name}
	if _, err := d.write(ctx, m.Meta, procedure, out, func(*store.Tx) error { return nil }); err != nil {
		_ = os.Rename(tomb, dir) // put it back: nothing was removed
		return nil, err
	}
	if lead != nil {
		d.tellTrust(ctx, lead, say.Say("{agent} removed the plugin {plugin}", lead.Name, name), say.Say("Undo: install it again from {source}.", orDefault(source, name)), false)
	}
	if err := os.RemoveAll(tomb); err != nil {
		d.log.Warn("plugin removed but its folder could not be deleted", "plugin", name, "folder", tomb, "error", err)
	}
	return connect.NewResponse(out), nil
}

// replayPluginWrite fills out with a write's stored response for a mutation id it already ran, as the peers'
// actions do, and reports whether it did.
func replayPluginWrite(ctx context.Context, d *Daemon, meta *v1.RequestMeta, procedure string, out proto.Message) (bool, error) {
	actor := auth.ActorFrom(ctx)
	mid := meta.GetMutationId()
	if actor == nil || mid == "" {
		return false, nil
	}
	proc, resp, err := d.store.Read(ctx).Mutation(actor.Id, mid)
	if err != nil || proc != procedure {
		return false, nil
	}
	if err := proto.Unmarshal(resp, out); err != nil {
		return false, err
	}
	return true, nil
}

// resolvePluginRef resolves a branch, tag or commit in a fresh clone. A clone has a local branch only for the
// remote's default one; every other branch is a remote-tracking ref, which a bare name does not reach.
func resolvePluginRef(ctx context.Context, tree, ref string) (string, error) {
	for _, cand := range []string{ref, "origin/" + ref} {
		if sha, err := git(ctx, tree, "rev-parse", "--verify", cand+"^{commit}"); err == nil {
			if s := strings.TrimSpace(sha); s != "" {
				return s, nil
			}
		}
	}
	return "", fmt.Errorf("no branch, tag or commit %q", ref)
}

// redactedSource is a plugin's source with any URL credentials stripped: a token in an install URL must not be
// written to the lock file or handed to every agent that lists the plugins.
//
// A password always goes. A bare user name stays where it is the login and nothing more (`ssh://git@host/x`: without
// it the clone would log in as the local user), but not over http(s), where a token is often given as the user name
// (`https://<token>@github.com/x`).
func redactedSource(src string) string {
	u, err := url.Parse(src)
	if err != nil || u.User == nil {
		return src
	}
	_, hasPassword := u.User.Password()
	if name := u.User.Username(); !hasPassword && name != "" && u.Scheme != "http" && u.Scheme != "https" {
		u.User = url.User(name)
	} else {
		u.User = nil
	}
	return u.String()
}

// checkPluginTree refuses what copyPluginTree already refuses while copying: a symlink or a special file
// anywhere in a checked-out plugin tree.
func checkPluginTree(root string) error {
	return filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			rel, _ := filepath.Rel(root, path)
			return fmt.Errorf("%s is a symlink: a plugin folder may not contain one", rel)
		}
		if !info.Mode().IsRegular() {
			rel, _ := filepath.Rel(root, path)
			return fmt.Errorf("%s is not a regular file or folder", rel)
		}
		return nil
	})
}

// copyPluginTree copies a plugin folder: directories and regular files only (a symlink anywhere is refused),
// `.git` left out, modes kept.
func copyPluginTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return os.MkdirAll(dst, 0o755)
		}
		if e.IsDir() && e.Name() == ".git" {
			return filepath.SkipDir
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			return fmt.Errorf("%s is a symlink: a plugin folder may not contain one", rel)
		case e.IsDir():
			return os.MkdirAll(target, info.Mode().Perm())
		case info.Mode().IsRegular():
			return copyPluginFile(path, target, info.Mode().Perm())
		default:
			return fmt.Errorf("%s is not a regular file or folder", rel)
		}
	})
}

func copyPluginFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
