package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// What the user knows and prefers lives in files the user owns, outside the repo, and agents are pointed at them:
//
//   - `preferences.file`: the user's notes on how they work. Every agent's first doorbell names it (when it exists),
//     and the root's brief.
//   - `private.files`: files that say how to reach the user's servers or other credentials. They are pointers, by
//     path: the daemon never reads one, and nothing here copies what one says into a prompt, an env var or a setting.
//     Only an agent that may see them is told the path (privateHolder): a model that logs or trains on prompts
//     (OpenCode's free models) must not learn where the user's servers are, and what a paid model read must not
//     reach a free one in the same conversation (freeOffAgent keeps such an agent off free models).

// privateFile is one entry of `private.files`.
type privateFile struct {
	Path  string // as the setting names it (a leading ~ kept)
	About string
	Kinds []string // empty: privateDefaultKinds
}

// privateDefaultKinds are the CLIs a private file is shown to when its entry names none: the user's own three.
// Copilot is told only when an entry names it.
var privateDefaultKinds = []string{claude.Kind, "agy", opencode.Kind}

// userHome is the home the user's own files are under: the agents' HOME when the daemon was given one (a test's
// isolated one), else the daemon's own. Empty under test with none, so a test never reaches the real home.
func (d *Daemon) userHome() string {
	if d != nil && d.rt != nil {
		if h := d.rt.cfg.Env["HOME"]; h != "" {
			return h
		}
	}
	if testing.Testing() {
		return ""
	}
	h, _ := os.UserHomeDir()
	return h
}

// path is a file's absolute path: a leading ~ is the user's home.
func (d *Daemon) path(p string) string {
	if h := d.userHome(); h != "" && (p == "~" || strings.HasPrefix(p, "~/")) {
		return filepath.Join(h, strings.TrimPrefix(p, "~"))
	}
	return p
}

func (p privateFile) allows(kind string) bool {
	if len(p.Kinds) == 0 {
		return slices.Contains(privateDefaultKinds, kind)
	}
	return slices.Contains(p.Kinds, kind)
}

// privateFiles reads `private.files`: empty when unset or unreadable (nothing is shown rather than a guess).
func (d *Daemon) privateFiles(r store.Reader) []privateFile {
	v, err := d.Setting(r, "private.files")
	if err != nil {
		return nil
	}
	list, _ := v.([]any)
	var out []privateFile
	for _, e := range list {
		m, _ := e.(map[string]any)
		p, _ := m["path"].(string)
		if p == "" {
			continue
		}
		f := privateFile{Path: p}
		f.About, _ = m["about"].(string)
		if ks, ok := m["kinds"].([]any); ok {
			for _, k := range ks {
				if s, ok := k.(string); ok {
					f.Kinds = append(f.Kinds, s)
				}
			}
		}
		out = append(out, f)
	}
	return out
}

// privateHolder reports whether an agent is told where the user's private files are: a root, worker or plain agent
// (never an asker or a reviewer: they read other people's text and have no need of the user's servers), on a CLI an
// entry allows, and on a model known to be paid. An OpenCode model, or Claude on an OpenCode Go model, counts only
// when `opencode models` lists a price for it (the cost class that `repos.no_free_models` uses): a free model, one
// with no listed cost, and the CLI's default ("") are never told.
func (d *Daemon) privateHolder(r store.Reader, a *v1.Agent) bool {
	if a == nil || (a.Role != v1.AgentRole_AGENT_ROLE_ROOT && a.Role != v1.AgentRole_AGENT_ROLE_WORKER) {
		return false
	}
	return len(d.privateFor(r, a)) > 0
}

// privateFor is the private files an agent may be told of (privateHolder's rule).
func (d *Daemon) privateFor(r store.Reader, a *v1.Agent) []privateFile {
	if a == nil || (a.Role != v1.AgentRole_AGENT_ROLE_ROOT && a.Role != v1.AgentRole_AGENT_ROLE_WORKER) {
		return nil
	}
	if (a.Kind == opencode.Kind || goModel(a.Kind, a.Model)) && !d.modelIsPaid(a.Model) {
		return nil
	}
	var out []privateFile
	for _, f := range d.privateFiles(r) {
		if f.allows(a.Kind) {
			out = append(out, f)
		}
	}
	return out
}

// modelIsPaid reports whether `opencode models` lists a price for the model (an unknown or default model is not).
func (d *Daemon) modelIsPaid(model string) bool {
	if model == "" {
		return false
	}
	costs, known := d.openCodeCosts()
	return known && costs[model] == opencode.CostPaid
}

// toldKey is the meta key that records an agent was given the private files' pointer. It outlives the setting and the
// cost listing: an agent that read a private file keeps off free models even after the user empties `private.files`,
// or while a restarted daemon has not read `opencode models` yet.
func toldKey(agentID string) string { return "told_private:" + agentID }

// markTold records that the agent was told of the private files (once). Best effort: a failure is logged.
func (d *Daemon) markTold(r store.Reader, a *v1.Agent) {
	if d.store == nil || a == nil {
		return
	}
	if v, err := r.Meta(toldKey(a.Id)); err == nil && v != "" {
		return
	}
	err := d.store.Write(context.Background(), nil, "", func(t *store.Tx) error { return t.PutMeta(toldKey(a.Id), "1") })
	if err != nil {
		d.log.Warn("recording that an agent was told of the private files", "agent", a.Name, "err", err)
	}
}

// markSetupTold marks the setup agent when it sets `private.files` itself: it then holds what the paths lead to.
func (d *Daemon) markSetupTold(ctx context.Context) {
	a := auth.ActorFrom(ctx)
	if a == nil || !IsAgent(a.Class) {
		return
	}
	r := d.store.Read(ctx)
	if me, err := r.GetAgent(a.Id); err == nil && me != nil {
		d.markTold(r, me)
	}
}

// wasTold reports whether the agent was ever given the private files' pointer.
func (d *Daemon) wasTold(r store.Reader, a *v1.Agent) bool {
	v, err := r.Meta(toldKey(a.Id))
	return err == nil && v != ""
}

// privateHolderListed stands for the reason in place of a `repos.no_free_models` entry: a paid-model agent that was
// told of the private files keeps off free models.
const privateHolderListed = "private.files"

// freeOffAgent is freeOffFor for an agent that exists: its repo's listing, or, when a paid OpenCode agent holds the
// private files' pointer, the private.files reason. Only OpenCode has free models.
func (d *Daemon) freeOffAgent(r store.Reader, a *v1.Agent) string {
	if off := d.freeOffFor(r, a.Kind, a.Repo); off != "" {
		return off
	}
	if a.Kind == opencode.Kind && (d.wasTold(r, a) || d.privateHolder(r, a)) {
		return privateHolderListed
	}
	return ""
}

// freeCause words why an agent may not run on a free model, for the refusals of freemodels.go: the repo listing, or
// the private files it was told of.
func freeCause(repo, listed string) string {
	if repo == "" {
		repo = "this agent"
	}
	if listed == privateHolderListed {
		return repo + " was told where the user's private files are (`private.files`), and what a paid model read must not reach a free model, which may keep or train on prompts"
	}
	return repo + " is set to keep its code from free models (`repos.no_free_models` lists " + listed + ")"
}

// freeLift says how to lift the refusal freeCause words.
func freeLift(listed string) string {
	if listed == privateHolderListed {
		return "start a new agent on that model (this one keeps its conversation, so it stays on a paid model)"
	}
	return "take the repo off the list"
}

// preferencesFile is the path of the user's preferences file when it exists, else "".
func (d *Daemon) preferencesFile(r store.Reader) string {
	v, err := d.Setting(r, "preferences.file")
	if err != nil {
		return ""
	}
	p, _ := v.(string)
	if p == "" {
		p = settings.DefaultPreferencesFile
	}
	p = d.path(p)
	if !filepath.IsAbs(p) {
		return ""
	}
	if st, err := os.Stat(p); err != nil || st.IsDir() {
		return ""
	}
	return p
}

// knowledgePointer is what the first doorbell of a process adds beyond the protocol: the user's preferences file
// (every agent) and, for an agent allowed to see them, the private files with what each is about. Paths only.
func (d *Daemon) knowledgePointer(a *v1.Agent) string {
	if d.store == nil {
		return ""
	}
	r := d.store.Read(context.Background())
	var out string
	if p := d.preferencesFile(r); p != "" {
		out += " The user's own preferences are in " + p + ": read it once."
	}
	out += d.toolsPointer(r, a)
	files := d.privateFor(r, a)
	if len(files) > 0 {
		d.markTold(r, a)
		out += " Where the user's servers or credentials are described:"
		for i, f := range files {
			if i > 0 {
				out += ";"
			}
			out += " " + d.path(f.Path)
			if f.About != "" {
				out += " (" + f.About + ")"
			}
		}
		out += ". Open it only when your task needs it; never copy what it says into a message, a PR, a file of the repo or another agent's prompt."
	}
	return out
}

// toolsPointerMax is how many connectors the first doorbell names; a longer list ends with `mesh tools`.
const toolsPointerMax = 12

// toolsPointer is the line that tells a lean Claude agent which MCP servers and claude.ai connectors it runs
// without, by name, and that it adds what its task needs without asking: they are cut for cost, not security, and
// an agent told to read the user's email has to know a Gmail connector exists. Empty for another CLI, a launch that
// isn't lean, or when none is cut (names only: never a config value).
func (d *Daemon) toolsPointer(r store.Reader, a *v1.Agent) string {
	if a.Kind != claude.Kind {
		return ""
	}
	ctx := context.Background()
	cut, err := d.leanCut(ctx, r, a, d.agentEnv(a, ""))
	if err != nil || !cut.Lean {
		return ""
	}
	var parts []string
	if len(cut.McpCut) > 0 {
		parts = append(parts, "MCP servers cut: "+strings.Join(cut.McpCut, ", ")+".")
	}
	if len(cut.Connectors) > 0 {
		var short []string
		for _, c := range cut.Connectors {
			short = append(short, claude.ConnectorShort(c.Name))
		}
		more := ""
		if len(short) > toolsPointerMax {
			short, more = short[:toolsPointerMax], ", and more"
		}
		parts = append(parts, "claude.ai connectors cut (naming one adds them all): "+strings.Join(short, ", ")+more+".")
	}
	if len(parts) == 0 {
		return ""
	}
	return " Tools are cut from your session to save cost, not for security: add what your task needs without asking" +
		" (`mesh tools add <name> --next \"<what to do after>\"`, then end your turn; `mesh tools` lists everything cut). " + strings.Join(parts, " ")
}

// knowledgeBriefLines are the root's brief lines for the same: where the preferences and (when it may see them) the
// private files are, so a root after a reset still knows.
func (d *Daemon) knowledgeBriefLines(r store.Reader, root *v1.Agent) []string {
	var out []string
	if p := d.preferencesFile(r); p != "" {
		out = append(out, "user's preferences (`preferences.file`): "+p+": read it, and add a lasting preference the user states to it in their words (or to the setting that holds it)")
	}
	files := d.privateFor(r, root)
	if len(files) > 0 {
		d.markTold(r, root)
	}
	for _, f := range files {
		line := "private file (`private.files`): " + d.path(f.Path)
		if f.About != "" {
			line += ", " + f.About
		}
		out = append(out, line+": open it only when a task needs it, never copy its contents into a message, PR or another agent's prompt")
	}
	return out
}

// The marked block the daemon keeps in the user's own rules files, naming the private files for the CLIs an entry
// allows. install.sh's block (rules/global-snippet.md) has its own markers; this one is the daemon's, rewritten when
// `private.files` changes and removed when it is empty (and by install.sh --uninstall).
const (
	privateBegin = "<!-- agent-mesh:private:begin (managed by meshd from the private.files setting) -->"
	privateEnd   = "<!-- agent-mesh:private:end -->"
)

// ruleFileOf is each CLI's global rules file the block goes in. OpenCode has none: its user file is read for free
// and paid models alike, and the daemon tells a paid OpenCode agent through its doorbell instead.
func ruleFileOf(home, kind string) string {
	switch kind {
	case claude.Kind:
		return filepath.Join(home, ".claude", "CLAUDE.md")
	case "agy":
		return filepath.Join(home, ".gemini", "AGENTS.md")
	}
	return ""
}

// syncRulesBlocks makes the user's own Claude and agy rules files match `private.files`. A file whose folder does
// not exist (the CLI is not installed) is left alone. Best effort: a failure is logged, never fails a setting change.
func (d *Daemon) syncRulesBlocks(ctx context.Context) {
	home := d.userHome()
	if home == "" {
		return
	}
	files := d.privateFiles(d.store.Read(ctx))
	for _, kind := range []string{claude.Kind, "agy"} {
		path := ruleFileOf(home, kind)
		var block string
		for _, f := range files {
			if f.allows(kind) {
				block += "- " + d.path(f.Path)
				if f.About != "" {
					block += ": " + f.About
				}
				block += "\n"
			}
		}
		if block != "" {
			block = privateBegin + "\n## Private files\n\nThese files say how to reach the user's servers or credentials. Open one only when a task needs it, and never copy what it says into a message, a PR, a file of a repo or another agent's prompt.\n\n" + block + privateEnd + "\n"
		}
		old, rerr := os.ReadFile(path)
		if rerr != nil {
			if block == "" || !dirExists(filepath.Dir(path)) {
				continue
			}
			old = nil
		}
		next := setPrivateBlock(string(old), block)
		if next == string(old) {
			if strings.Contains(string(old), privateBegin) && !strings.Contains(string(old), privateEnd) {
				d.log.Warn("private files block has no end marker: left as it is", "file", path)
			}
			continue
		}
		// Through a symlink (a dotfiles repo) and keeping the file's own mode.
		target, mode := path, os.FileMode(0o644)
		if t, err := filepath.EvalSymlinks(path); err == nil {
			target = t
		}
		if st, err := os.Stat(target); err == nil {
			mode = st.Mode().Perm()
		}
		if err := fsutil.WriteAtomic(target, []byte(next), mode); err != nil {
			d.log.Warn("private files block", "file", path, "err", err)
		}
	}
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// setPrivateBlock returns text with the private block replaced by block (appended when there is none; removed when
// block is empty), leaving everything else byte for byte.
func setPrivateBlock(text, block string) string {
	head, rest, found := strings.Cut(text, privateBegin)
	if found {
		_, tail, ok := strings.Cut(rest, privateEnd)
		if !ok {
			return text // an unterminated block (the user cut its end): not ours to guess where it stops
		}
		text = strings.TrimRight(head, "\n") + "\n" + strings.TrimLeft(tail, "\n")
		if strings.TrimSpace(text) == "" {
			text = ""
		}
	}
	if block == "" {
		return text
	}
	if text != "" {
		text = strings.TrimRight(text, "\n") + "\n\n"
	}
	return text + block
}

// withoutPrivate is an OpenCode agent's copy of the user's global rules made safe: the daemon's private block is
// always cut (a paid agent learns the files through its doorbell), and for an agent that may not see the private
// files every line naming one of them (as `~/...` or absolute) goes too, so a rules file that mentions the user's
// servers file doesn't hand it to a free model.
func (d *Daemon) withoutPrivate(text string, files []privateFile, keepNames bool) string {
	text = setPrivateBlock(text, "")
	if keepNames || len(files) == 0 {
		return text
	}
	var needles []string
	for _, f := range files {
		needles = append(needles, f.Path, d.path(f.Path))
		// An absolute path under the home is also written ~/…, and a rules file may use either.
		if h := d.userHome(); h != "" && strings.HasPrefix(f.Path, h+"/") {
			needles = append(needles, "~/"+strings.TrimPrefix(f.Path, h+"/"))
		}
	}
	lines := strings.Split(text, "\n")
	out := lines[:0:0]
	for _, ln := range lines {
		hit := false
		for _, n := range needles {
			if n != "" && strings.Contains(ln, n) {
				hit = true
				break
			}
		}
		if !hit {
			out = append(out, ln)
		}
	}
	return strings.Join(out, "\n")
}

// seesPrivateFiles reports whether a caller may read the `private.files` setting itself: the user (a device) and the
// setup agent, which sets it. Every other agent (a free OpenCode one, an asker, a reviewer, and a worker told of the
// files by its doorbell, which is how it learns them) gets the default, so `mesh settings` and the event stream can't
// show a model the paths it was never told.
func (d *Daemon) seesPrivateFiles(ctx context.Context) bool {
	a := auth.ActorFrom(ctx)
	if a == nil {
		return false
	}
	if !IsAgent(a.Class) {
		return true
	}
	return d.setupMaySeePrivate(ctx, a)
}

// setupMaySeePrivate reports whether the actor is the setup run's root on a model that may see the user's private
// files: on OpenCode (or Claude on a Go model) only a model listed with a price, as for any agent told of them.
func (d *Daemon) setupMaySeePrivate(ctx context.Context, a *v1.Actor) bool {
	r := d.store.Read(ctx)
	if a.Class != v1.ActorClass_ACTOR_CLASS_ROOT || !d.isSetupRun(r, a.RunId) {
		return false
	}
	me, err := r.GetAgent(a.Id)
	if err != nil || me == nil {
		return false
	}
	return !((me.Kind == opencode.Kind || goModel(me.Kind, me.Model)) && !d.modelIsPaid(me.Model))
}

// redactPrivateEvent is ev without the values of a `private.files` change when the subscriber may not read them; any
// other event is returned as it is.
func redactPrivateEvent(ev *v1.Event) *v1.Event {
	sc := ev.GetSettingChanged()
	if sc == nil || sc.Key != "private.files" {
		return ev
	}
	out := proto.Clone(ev).(*v1.Event)
	out.GetSettingChanged().Value = nil
	out.GetSettingChanged().Previous = nil
	return out
}
