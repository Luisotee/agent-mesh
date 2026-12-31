package daemon

import (
	"context"
	"encoding/json"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
)

// OpenCode installs `@opencode-ai/plugin` into its config directory on every start, and an agent's own config
// directory (`opencode.lean`, lean.go) is a new one each time: a 64 MB `npm install` that takes seconds on a warm
// network and minutes on a slow one (checked live 2026-12-01: OpenCode writes `.gitignore` and `opencode.jsonc` at
// once, draws its input box a second later, installs, and writes `package.json` and the lock when the install is done).
// The TUI takes no input until then, so a doorbell typed once the screen is quiet is lost: the free-model reviewers
// of PR #292 gave up after four tries while their install ran, and never took the task.
//
// Two things follow. A launch is seeded with a copy of an earlier install (`seedOpenCodeDeps`: the first finished
// install is kept under the state dir as the template, one version at a time), so OpenCode finds `node_modules` and
// has nothing to fetch. And an agent is not idle while its install runs (`openCodeInstalling`, read by
// `settleStartingAgents`), so a first launch with no template waits instead of ringing a dead input. With no template
// at all (a new machine, a new OpenCode version) the daemon builds one at start (`seedOpenCodeTemplate`), so no launch waits.

// openCodeInstallCap is the longest a starting agent is held for its install, counted from its first output.
const openCodeInstallCap = 5 * time.Minute

const openCodePluginPackage = "node_modules/@opencode-ai/plugin/package.json"

// openCodeConfig is an OpenCode agent's own config folder (`opencodeConfigDir` makes it).
func (d *Daemon) openCodeConfig(a *v1.Agent) string {
	return filepath.Join(d.paths.Agent(a.Id), "opencode-xdg", "opencode")
}

// openCodeTemplate is the kept install: the config folder's `node_modules`, `package.json` and lock.
func (d *Daemon) openCodeTemplate() string {
	return filepath.Join(d.paths.Dir, "opencode-deps", "current")
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// openCodeInstalling reports an OpenCode agent with a config folder of its own whose install has not finished:
// OpenCode writes `package.json` once `node_modules` is in place. A launch with no folder of its own (the user's
// config, `opencode.lean` off) installs nothing for the daemon to wait on.
func (d *Daemon) openCodeInstalling(a *v1.Agent) bool {
	if exists(d.openCodeV2Marker(a)) {
		return false
	}
	cfg := d.openCodeConfig(a)
	if !exists(cfg) {
		return false
	}
	return !exists(filepath.Join(cfg, "package.json")) || !exists(filepath.Join(cfg, openCodePluginPackage))
}

// openCodeV2Marker is the file that says an agent runs OpenCode 2, which installs no plugin package (its plugins import
// nothing) and so has nothing to wait for.
func (d *Daemon) openCodeV2Marker(a *v1.Agent) string {
	return filepath.Join(d.paths.Agent(a.Id), "opencode-v2")
}

// markOpenCodeV2 records the line of an agent's launch: an agent moved back to OpenCode 1 waits for its install again.
func (d *Daemon) markOpenCodeV2(a *v1.Agent, v2 bool) {
	if v2 {
		_ = os.WriteFile(d.openCodeV2Marker(a), nil, 0o600)
	} else {
		_ = os.Remove(d.openCodeV2Marker(a))
	}
}

// opencodeLine is the line (OpenCode 1 or 2) of the binary a launch with this env runs; the adapter keeps the answer
// for two minutes.
func (d *Daemon) opencodeLine(ctx context.Context, env map[string]string) opencode.Line {
	bin := d.rt.cfg.Binaries[opencode.Kind]
	if bin == "" {
		bin = opencode.Kind
	}
	return (*opencode.Adapter)(nil).LineOf(ctx, bin, env)
}

// pluginVersion is the version of `@opencode-ai/plugin` installed under a folder, "" when there is none.
func pluginVersion(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, openCodePluginPackage))
	if err != nil {
		return ""
	}
	var p struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(b, &p) != nil {
		return ""
	}
	return p.Version
}

var openCodeDepFiles = []string{"node_modules", "package.json", "package-lock.json"}

// copyTree copies the install's files from one folder to another, links and modes kept (`cp -a`; a copy-on-write one
// where the file system has it). The install is copied, never linked: OpenCode may rewrite files in `node_modules`.
func copyTree(from, to string) error {
	if err := os.MkdirAll(to, 0o700); err != nil {
		return err
	}
	for _, name := range openCodeDepFiles {
		src := filepath.Join(from, name)
		if !exists(src) {
			continue
		}
		cp := proc.Command("cp", "-a", "--reflink=auto", src, to+"/")
		if err := cp.Run(); err != nil {
			if err := proc.Command("cp", "-a", src, to+"/").Run(); err != nil {
				return err
			}
		}
	}
	return nil
}

// seedOpenCodeDeps puts the kept install into a new agent's config folder, best effort: with no template, or a copy
// that fails, OpenCode installs as before (and the agent waits for it, `openCodeInstalling`).
func (d *Daemon) seedOpenCodeDeps(cfg string) {
	tmpl := d.openCodeTemplate()
	if pluginVersion(tmpl) == "" || exists(filepath.Join(cfg, "node_modules")) {
		return
	}
	if err := copyTree(tmpl, cfg); err != nil {
		d.log.Warn("seeding an OpenCode install", "err", err)
		for _, name := range openCodeDepFiles {
			os.RemoveAll(filepath.Join(cfg, name)) // never a half install: OpenCode would trust it
		}
	}
}

// keepOpenCodeDeps keeps a finished install as the template when it is of another version than the one kept (one
// version is kept). It is copied beside the template and renamed into place: two agents that finish together both
// build a copy, the first rename wins, the other finds the place taken, drops its copy and says nothing (a failed
// keep leaves the launch it came from untouched, and the next agent tries again).
func (d *Daemon) keepOpenCodeDeps(a *v1.Agent) {
	cfg := d.openCodeConfig(a)
	version := pluginVersion(cfg)
	if version == "" || version == pluginVersion(d.openCodeTemplate()) {
		return
	}
	root := filepath.Dir(d.openCodeTemplate())
	if err := os.MkdirAll(root, 0o700); err != nil {
		return
	}
	tmp, err := os.MkdirTemp(root, "tmp-")
	if err != nil {
		return
	}
	defer os.RemoveAll(tmp) // what is left: a failed copy, or the loser's
	if copyTree(cfg, tmp) != nil || pluginVersion(tmp) != version {
		return
	}
	if d.placeOpenCodeTemplate(tmp) {
		d.log.Info("kept an OpenCode install as the seed of the next launches", "plugin", version)
	}
}

// placeOpenCodeTemplate renames a finished install in `tmp` (beside the template) into the template's place, an older
// version moved aside first (a rename onto a folder with content fails). False when another agent kept its install first.
func (d *Daemon) placeOpenCodeTemplate(tmp string) bool {
	old := d.openCodeTemplate()
	if exists(old) {
		aside := tmp + "-old"
		if os.Rename(old, aside) != nil {
			return false
		}
		defer os.RemoveAll(aside)
	}
	return os.Rename(tmp, old) == nil
}

var openCodeVersion = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// seedOpenCodeTemplate builds the template at daemon start when none of the installed OpenCode's version is kept: with
// no agent having finished an install yet (a new machine, or a new OpenCode version), the first launch would wait for
// the real `npm install`. OpenCode installs `@opencode-ai/plugin` of its own version, so that version is installed here,
// in a folder beside the template and renamed into place as `keepOpenCodeDeps` does. Best effort and silent: with no
// OpenCode or no `npm` on the PATH, a failed install or a version OpenCode does not report plainly, a launch installs
// as before.
func (d *Daemon) seedOpenCodeTemplate(ctx context.Context) {
	if _, have := d.opencodeBinary(); !have {
		return
	}
	version := d.cliVersionOf(ctx, opencode.Kind, 30*time.Second)
	if !openCodeVersion.MatchString(version) || pluginVersion(d.openCodeTemplate()) == version {
		return
	}
	if opencode.LineOfVersion(version) == opencode.LineV2 {
		return // OpenCode 2 has no `@opencode-ai/plugin` of its version to keep, and installs nothing at start
	}
	npm, ok := d.cliBinary("npm")
	if !ok {
		return
	}
	root := filepath.Dir(d.openCodeTemplate())
	if err := os.MkdirAll(root, 0o700); err != nil {
		return
	}
	tmp, err := os.MkdirTemp(root, "tmp-")
	if err != nil {
		return
	}
	defer os.RemoveAll(tmp)
	manifest := "{\n  \"dependencies\": {\n    \"@opencode-ai/plugin\": \"" + version + "\"\n  }\n}\n" // as OpenCode writes it
	if os.WriteFile(filepath.Join(tmp, "package.json"), []byte(manifest), 0o600) != nil {
		return
	}
	ictx, cancel := context.WithTimeout(ctx, openCodeInstallCap*2)
	defer cancel()
	cmd := proc.CommandContext(ictx, npm, "install", "--no-audit", "--no-fund", "--ignore-scripts", "--loglevel=error")
	cmd.Dir = tmp
	cmd.Env = envSlice(d.cliBaseEnv())
	if out, err := cmd.CombinedOutput(); err != nil {
		if ctx.Err() == nil {
			d.log.Warn("building the OpenCode install template", "plugin", version, "err", err, "output", strings.TrimSpace(string(out)))
		}
		return
	}
	// Another agent may have kept an install of this version while npm ran.
	if pluginVersion(tmp) != version || pluginVersion(d.openCodeTemplate()) == version {
		return
	}
	if d.placeOpenCodeTemplate(tmp) {
		d.log.Info("built the OpenCode install template at start", "plugin", version)
	}
}
