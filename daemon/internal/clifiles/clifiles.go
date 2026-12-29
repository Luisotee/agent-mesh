// Package clifiles puts agent-mesh's skills, rules block and guidance hooks into the folders of the CLIs a user has, for
// the sessions they start themselves, and takes them out again. The installers run it (`mesh cli-files`, `mesh service`)
// and so does the installed meshd, when a CLI turns up that was not there before.
//
// It edits files that are the user's own, so: a skill, command or link that is not ours is never replaced; a rules file
// or settings.json is rewritten only when something changes, through a symlink, atomically, with the text before kept as
// <file>.bak-agent-mesh; and one that can't be read as what it should be is left as it is.
package clifiles

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
)

// Skills are the skills a user's own sessions get. tests/test_plugin.py checks the plugins ship exactly these.
var Skills = []string{"delegate", "delegate-review", "check-plan", "self-review", "find-peers", "harvest-peers",
	"server-audit", "make-concise", "interpret-recording", "code-simplification", "code-review-and-quality", "diagnosing-bugs",
	"verification-before-completion", "codebase-design", "frontend-ui-engineering", "frontend-design", "animate", "source-driven-development"}

// RetiredSkills are the bin/mesh era's: their links are removed.
var RetiredSkills = []string{"delegate-claude-agy", "delegate-claude", "delegate-agy"}

// noOpenCode are the skills OpenCode gets neither as a skill nor as a command.
var noOpenCode = []string{"interpret-recording"}

// CLIs are the programs whose folders this package writes, by the name on PATH. Copilot is not one: it gets nothing.
var CLIs = []string{"claude", "agy", "opencode", "codex", "grok"}

// Options say where things are. Home, Lib, Has, Getenv and Out are required.
type Options struct {
	Home string
	// Lib is the install root, which holds the record (installed.json) and the lock.
	Lib string
	// From is the checkout install.sh runs from: a link into it is an old install's, so it is ours.
	From string
	// Plugin says the user takes Claude Code's skills and hook from the agent-mesh plugins (install.sh --plugin).
	Plugin bool
	// Has reports whether a CLI of CLIs is installed.
	Has    func(cli string) bool
	Getenv func(string) string
	Out    io.Writer
}

// Current is the tree in use under an install root: its bin, share and rules.
func Current(lib string) string {
	if runtime.GOOS == "windows" {
		return lib
	}
	return filepath.Join(lib, "current")
}

// InstallRoot is the install root of a meshd that runs from one (<root>/releases/<name>/bin, or <root>/bin).
func InstallRoot(exe string) string {
	tree := filepath.Dir(filepath.Dir(exe))
	if parent := filepath.Dir(tree); filepath.Base(parent) == "releases" {
		return filepath.Dir(parent)
	}
	return tree
}

// lockWait is how long a writer waits for another one.
const lockWait = 10 * time.Second

// Lock keeps two writers of the user's files apart: an installer and the meshd that runs.
func Lock(lib string) (*fsutil.Lock, error) {
	for deadline := time.Now().Add(lockWait); ; time.Sleep(50 * time.Millisecond) {
		l, err := fsutil.TryLock(filepath.Join(lib, "cli-files.lock"))
		if err == nil || !errors.Is(err, fsutil.ErrLocked) || time.Now().After(deadline) {
			return l, err
		}
	}
}

// Install writes the files of every CLI that is installed, clears what older installs left, and records what it did.
// The error joins what went wrong; whatever else could be written was.
func Install(o Options) error {
	w, unlock, err := open(o)
	if err != nil {
		return err
	}
	defer unlock()
	w.rec.Plugin, w.rec.Env = o.Plugin, homes(o)
	w.rec.CLIs = []string{}
	var here []string
	for _, cli := range CLIs {
		if o.Has(cli) {
			here = append(here, cli)
		} else {
			fmt.Fprintf(o.Out, "skip: %s is not on PATH, so nothing new goes into its folders (meshd adds it once %s is installed)\n", cli, cli)
		}
	}
	failed := w.add(here)
	w.cleanOld()
	return w.finish(failed)
}

// Add writes the files of CLIs that were installed since, in an install that has a record.
func Add(o Options, clis []string) error {
	w, unlock, err := open(o)
	if err != nil {
		return err
	}
	defer unlock()
	if w.rec.CLIs == nil {
		return errors.New("no installer has recorded what it wrote")
	}
	w.o.Plugin = w.rec.Plugin
	clis = slices.DeleteFunc(slices.Clone(clis), func(c string) bool { return slices.Contains(w.rec.CLIs, c) })
	return w.finish(w.add(clis))
}

// Remove takes out everything Install and Add wrote, for every CLI, whether it is still installed or not.
func Remove(o Options) error {
	w, unlock, err := open(o)
	if err != nil {
		return err
	}
	defer unlock()
	p := w.paths()
	for _, root := range []string{p.claudeSkills, p.agySkills, p.openCodeSkills, p.codexSkills, p.grokSkills} {
		for _, s := range Skills {
			w.take(filepath.Join(root, s))
		}
	}
	for _, s := range Skills {
		w.take(filepath.Join(p.openCode, "commands", s+".md"))
	}
	for _, g := range openCodePlugins {
		w.take(filepath.Join(p.openCode, "plugins", g[1]))
	}
	w.cleanOld()
	for _, f := range p.rules() {
		w.note(w.rules(f, false))
	}
	w.note(w.claudeHooks(p.claudeSettings, false))
	if len(w.errs) == 0 {
		_ = os.Remove(recordPath(o.Lib))
		_ = os.Remove(filepath.Join(o.Lib, "cli-files.lock"))
	}
	return errors.Join(w.errs...)
}

// work is one run.
type work struct {
	o     Options
	rec   Record
	share string
	block string // the rules block's text, without its markers
	errs  []error
}

func open(o Options) (*work, func(), error) {
	if o.Home == "" || !filepath.IsAbs(o.Home) {
		return nil, nil, errors.New("the home folder is not known: no skills, rules or hooks changed")
	}
	if err := os.MkdirAll(o.Lib, 0o755); err != nil { //nolint:gosec // G301: the install root, readable like any program's
		return nil, nil, err
	}
	lock, err := Lock(o.Lib)
	if err != nil {
		return nil, nil, fmt.Errorf("locking %s: %w", o.Lib, err)
	}
	rec, err := ReadRecord(o.Lib)
	if err != nil {
		lock.Release()
		return nil, nil, err
	}
	w := &work{o: o, rec: rec, share: filepath.Join(Current(o.Lib), "share")}
	w.trim()
	return w, lock.Release, nil
}

// trim drops from the record every path this package never writes: what is in it may be removed whole, so a damaged or
// planted record must not name anything else.
func (w *work) trim() {
	p := w.paths()
	copies := map[string]bool{}
	if runtime.GOOS == "windows" { // elsewhere everything is a link, and a link says itself whose it is
		for _, s := range slices.Concat(Skills, RetiredSkills) {
			for _, root := range []string{p.claudeSkills, p.agySkills, p.openCodeSkills, p.codexSkills, p.grokSkills} {
				copies[filepath.Join(root, s)] = true
			}
			copies[filepath.Join(p.openCode, "commands", s+".md")] = true
		}
		for _, g := range openCodePlugins {
			copies[filepath.Join(p.openCode, "plugins", g[1])] = true
		}
	}
	notCopy := func(path string) bool { return !copies[path] }
	w.rec.Dirs = slices.DeleteFunc(w.rec.Dirs, notCopy)
	w.rec.Files = slices.DeleteFunc(w.rec.Files, notCopy)
	w.rec.Rules = slices.DeleteFunc(w.rec.Rules, func(f string) bool { return !slices.Contains(p.rules(), f) })
	w.rec.Settings = slices.DeleteFunc(w.rec.Settings, func(f string) bool { return f != p.claudeSettings })
}

func (w *work) note(err error) {
	if err != nil {
		w.errs = append(w.errs, err)
	}
}

// add writes the files of some CLIs and returns those that failed.
func (w *work) add(clis []string) []string {
	raw, err := os.ReadFile(filepath.Join(Current(w.o.Lib), "rules", "global-snippet.md"))
	if err != nil {
		w.note(err)
		return clis
	}
	w.block = strings.TrimSpace(string(raw))
	var failed []string
	for _, cli := range clis {
		before := len(w.errs)
		switch cli {
		case "claude":
			w.addClaude()
		case "agy":
			w.addAgy()
		case "opencode":
			w.addOpenCode()
		case "codex":
			w.addCodex()
		}
		if len(w.errs) > before {
			failed = append(failed, cli)
		}
	}
	// Grok last: what it gets depends on Claude's files, which a Claude Code that just came changes too.
	if slices.Contains(clis, "grok") || slices.Contains(clis, "claude") {
		before := len(w.errs)
		w.addGrok(slices.Contains(clis, "grok"))
		if len(w.errs) > before && slices.Contains(clis, "grok") {
			failed = append(failed, "grok")
		}
	}
	for _, cli := range clis {
		if !slices.Contains(failed, cli) {
			w.rec.CLIs = once(w.rec.CLIs, cli)
		}
	}
	return failed
}

func (w *work) finish(failed []string) error {
	w.note(w.rec.write(w.o.Lib))
	if len(failed) > 0 {
		return fmt.Errorf("%s: %w", strings.Join(failed, ", "), errors.Join(w.errs...))
	}
	return errors.Join(w.errs...)
}

func (w *work) addClaude() {
	p := w.paths()
	w.note(w.rules(p.claudeRules, true))
	for _, s := range Skills {
		// A skill whose plugin the user installed comes from the plugin. For frontend-design that is also the official
		// plugin of that name: it stays theirs, and a lean mesh launch turns it off so a worker gets ours.
		if w.o.Plugin || w.claudePlugin(skillPlugin(s)) || s == "frontend-design" && w.claudePlugin("frontend-design") {
			w.take(filepath.Join(p.claudeSkills, s))
			continue
		}
		w.skill(p.claudeSkills, s)
	}
	// The plugin carries the guidance hook too.
	w.note(w.claudeHooks(p.claudeSettings, !w.o.Plugin && !w.claudePlugin("agent-mesh")))
}

func (w *work) addAgy() {
	p := w.paths()
	w.note(w.rules(p.agyRules, true))
	for _, s := range Skills {
		w.skill(p.agySkills, s)
	}
}

// openCodePlugins are the share's plugins for the user's own OpenCode sessions, and their names there: the guidance, and
// what serves a session `mesh adopt` took. OpenCode 1 loads a lone .js and skips a folder, OpenCode 2 the reverse.
var openCodePlugins = [][2]string{
	{"guidance-plugin.js", "agent-mesh-guidance.js"},
	{filepath.Join("v2", "guidance"), "agent-mesh-guidance-v2"},
	{"adopt-plugin.js", "agent-mesh-adopt.js"},
	{filepath.Join("v2", "adopt"), "agent-mesh-adopt-v2"},
}

func (w *work) addOpenCode() {
	p := w.paths()
	for _, g := range openCodePlugins {
		w.put(filepath.Join(w.share, "opencode", g[0]), filepath.Join(p.openCode, "plugins", g[1]))
	}
	for _, s := range Skills {
		if slices.Contains(noOpenCode, s) {
			continue
		}
		w.skill(p.openCodeSkills, s)
		w.put(filepath.Join(w.share, "opencode", "commands", s+".md"), filepath.Join(p.openCode, "commands", s+".md"))
	}
	// OpenCode reads the first of its own AGENTS.md and Claude's CLAUDE.md: one of ours must not hide a CLAUDE.md.
	switch {
	case isFile(p.openCodeRules):
		w.note(w.rules(p.openCodeRules, true))
	case w.o.Has("claude"):
	case nonEmpty(p.claudeRules):
		w.note(w.rules(p.claudeRules, true))
	default:
		w.note(w.rules(p.openCodeRules, true))
	}
}

func (w *work) addCodex() {
	p := w.paths()
	// Codex reads the override alone when there is one.
	file := p.codexRules[0]
	if nonEmpty(p.codexRules[1]) {
		file = p.codexRules[1]
	}
	w.note(w.rules(file, true))
	for _, s := range Skills {
		w.skill(p.codexSkills, s)
	}
}

// addGrok writes Grok Build's files where Claude Code isn't here. Where it is, Grok reads Claude's, so ours are taken out.
func (w *work) addGrok(add bool) {
	p := w.paths()
	if w.o.Has("claude") {
		for _, s := range Skills {
			w.take(filepath.Join(p.grokSkills, s))
		}
		w.note(w.rules(p.grokRules, false))
		return
	}
	if !add {
		return
	}
	for _, s := range Skills {
		w.skill(p.grokSkills, s)
	}
	if raw, err := os.ReadFile(p.claudeRules); err != nil || !strings.Contains(string(raw), rulesBegin) {
		w.note(w.rules(p.grokRules, true))
	}
}

// cleanOld removes what installs of the bin/mesh era left, and OpenCode's block where OpenCode is gone.
func (w *work) cleanOld() {
	p := w.paths()
	for _, root := range []string{p.claudeSkills, p.agySkills, p.openCodeSkills} {
		for _, s := range RetiredSkills {
			w.take(filepath.Join(root, s))
		}
		if w.o.From == "" {
			continue
		}
		for _, s := range Skills {
			if path := filepath.Join(root, s); linksInto(path, filepath.Join(w.o.From, "skills")) {
				w.take(path)
			}
		}
	}
	w.note(w.rules(p.copilotRules, false)) // the old block names the herdr mesh
	if !w.o.Has("opencode") {
		w.note(w.rules(p.openCodeRules, false))
	}
}

// skillPlugin is the Claude Code plugin that ships a skill: the four only a root uses have one of their own, which
// meshd loads for a root's launch alone.
func skillPlugin(skill string) string {
	switch skill {
	case "make-concise":
		return "make-concise"
	case "delegate", "delegate-review", "find-peers", "harvest-peers":
		return "agent-mesh-root"
	}
	return "agent-mesh"
}

func (w *work) skill(root, skill string) {
	dst := filepath.Join(root, skill)
	// frontend-design and animate are community skills a user may have in ~/.agents/skills, which most CLIs read beside
	// their own folder: ours there too would be a second copy. A mesh agent gets ours at its launch.
	if (skill == "frontend-design" || skill == "animate") && exists(filepath.Join(w.o.Home, ".agents", "skills", skill)) {
		fmt.Fprintf(w.o.Out, "skip: %s: you have your own %s skill in ~/.agents/skills (a mesh agent still gets ours)\n", dst, skill)
		w.take(dst)
		return
	}
	src := filepath.Join(w.share, "skills", skill)
	if p := skillPlugin(skill); p != "agent-mesh" {
		src = filepath.Join(w.share, "plugins", p, "skills", skill)
	}
	w.put(src, dst)
}

// put places a file or folder of the share at dst, unless something of the user's own is there: a link on Linux and
// macOS, so an update needs no new one, and a recorded copy on Windows, where a link needs developer mode.
func (w *work) put(src, dst string) {
	st, err := os.Stat(src)
	if err != nil {
		w.note(err)
		return
	}
	if exists(dst) && !w.ours(dst) {
		fmt.Fprintf(w.o.Out, "skip: %s is your own, so ours is not put there (a mesh agent still gets ours)\n", dst)
		return
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil { //nolint:gosec // G301: a folder of the user's CLI, with the mode the CLI gives it
		w.note(err)
		return
	}
	if runtime.GOOS != "windows" {
		if to, err := os.Readlink(dst); err == nil && to == src {
			return
		}
		if exists(dst) {
			if err := os.Remove(dst); err != nil {
				w.note(err)
				return
			}
		}
		if err := os.Symlink(src, dst); err != nil {
			w.note(err)
			return
		}
		fmt.Fprintf(w.o.Out, "linked %s -> %s\n", dst, src)
		return
	}
	if st.IsDir() {
		w.rec.Dirs = once(w.rec.Dirs, dst) // before the copy: half a copy is ours to replace
		if err := os.RemoveAll(dst); err != nil {
			w.note(err)
			return
		}
		_, err = CopyTree(src, dst)
	} else {
		w.rec.Files = once(w.rec.Files, dst)
		err = CopyFile(src, dst)
	}
	w.note(err)
}

// ours reports whether what is at path was put there by an install: a link into the install root or the checkout, or a
// copy in the record.
func (w *work) ours(path string) bool {
	if st, err := os.Lstat(path); err == nil && st.Mode()&os.ModeSymlink != 0 {
		return linksInto(path, w.o.Lib) || w.o.From != "" && linksInto(path, w.o.From)
	}
	return slices.Contains(w.rec.Dirs, path) || slices.Contains(w.rec.Files, path)
}

// take removes what is at path if it is ours.
func (w *work) take(path string) {
	if !exists(path) || !w.ours(path) {
		return
	}
	if err := os.RemoveAll(path); err != nil { // a link goes, never what it points at
		w.note(err)
		return
	}
	w.rec.Dirs = slices.DeleteFunc(w.rec.Dirs, func(p string) bool { return p == path })
	w.rec.Files = slices.DeleteFunc(w.rec.Files, func(p string) bool { return p == path })
	fmt.Fprintln(w.o.Out, "removed", path)
}

func linksInto(path, dir string) bool {
	to, err := os.Readlink(path)
	return err == nil && (to == dir || strings.HasPrefix(to, dir+string(os.PathSeparator)))
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

func isFile(path string) bool { st, err := os.Stat(path); return err == nil && st.Mode().IsRegular() }

func nonEmpty(path string) bool { st, err := os.Stat(path); return err == nil && st.Size() > 0 }

func once(list []string, p string) []string {
	if slices.Contains(list, p) {
		return list
	}
	return append(list, p)
}
