// Package plugin reads a declarative plugin: a folder with a plugin.json manifest at its root and the
// content folders it declares (`skills/`, `profiles/`) under it. It holds no daemon state: the daemon
// decides where plugins live and which of them are built in.
//
// A plugin is content, never code in v1: an install copies the folder, and nothing in it runs. Skills are
// loaded by Claude Code from the plugin folder (`--plugin-dir`), so a plugin that ships them also carries
// `.claude-plugin/plugin.json`; profiles are read by the daemon. Claude Code also runs what a plugin folder
// holds besides skills (hooks, MCP and LSP servers, monitors, `bin/` on the shell's PATH): ClaudeExecutables
// finds it, and such a plugin fails to load (only the share, the daemon's own, carries hooks).
package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
)

const (
	// ManifestFile is the daemon's manifest, at a plugin folder's root.
	ManifestFile = "plugin.json"
	// ClaudeManifest is Claude Code's own manifest, which a folder needs to load there (and so to ship skills).
	ClaudeManifest = ".claude-plugin/plugin.json"
	// LockFile records where a plugin came from, beside its installed content.
	LockFile = "plugin.lock.json"
	// APIVersion is the manifest/API major this daemon understands.
	APIVersion = 1
	// BuiltinName is the share folder's plugin: the install refuses a user or bundled plugin of that name.
	BuiltinName = "agent-mesh"
	// MaxCount is the install's cap on installed plugins, so an agent's `--plugin-dir` argv stays short.
	MaxCount = 20
	// KindDeclarative is the only kind v1 runs: data only, no plugin code.
	KindDeclarative = "declarative"
)

// NameRE is a plugin name: the same grammar as a profile name.
var NameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// Content kinds a manifest may declare.
var (
	// KnownContent are the content folders the manifest may name.
	KnownContent = []string{"skills", "profiles", "themes", "prompts", "protocol", "settings"}
	// LoadedContent are the ones this daemon reads; the rest are refused at install for now.
	LoadedContent = []string{"skills", "profiles"}
)

// Manifest is plugin.json.
type Manifest struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	API         int      `json:"api"`
	Kind        string   `json:"kind"`
	Content     []string `json:"content"`
	About       string   `json:"about,omitempty"`
	// RootOnly keeps the plugin out of every agent's launch but a root's (a root-only skill set a lean worker's
	// listing should not carry: Claude Code's skillOverrides does not reach a plugin's skills).
	RootOnly bool `json:"root_only,omitempty"`
}

// Lock is plugin.lock.json: where an installed plugin came from. A built-in plugin has none.
type Lock struct {
	Source      string    `json:"source,omitempty"`
	Commit      string    `json:"commit,omitempty"`
	InstalledAt time.Time `json:"installed_at"`
	Content     []string  `json:"content,omitempty"`
}

// Plugin is a loaded plugin. Err is set (and the plugin is still listed) when its manifest or a declared
// folder is broken, so `mesh plugin list` can say why instead of hiding it.
type Plugin struct {
	Name        string
	Description string
	Kind        string
	Dir         string
	Builtin     bool
	Content     []string
	About       string
	RootOnly    bool
	Lock        *Lock
	Err         string
	Warnings    []string
}

// ErrReserved is a user or bundled plugin taking the share plugin's name.
var ErrReserved = fmt.Errorf("the name %q is the built-in share plugin", BuiltinName)

// Parse reads and checks a manifest's data. Unknown keys are warnings on the plugin, never an error here
// (the caller passes them along); a missing or broken required field is.
func Parse(data []byte) (Manifest, []string, error) {
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return m, nil, fmt.Errorf("%s: %w", ManifestFile, err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err == nil {
		known := []string{"name", "description", "api", "kind", "content", "about", "root_only"}
		var unknown []string
		for k := range raw {
			if !slices.Contains(known, k) {
				unknown = append(unknown, k)
			}
		}
		slices.Sort(unknown)
		var warnings []string
		for _, k := range unknown {
			warnings = append(warnings, fmt.Sprintf("unknown key %q (ignored)", k))
		}
		if len(warnings) > 0 {
			return m, warnings, validate(m)
		}
	}
	return m, nil, validate(m)
}

func validate(m Manifest) error {
	if !NameRE.MatchString(m.Name) {
		return fmt.Errorf("name %q: use lower-case letters, digits and dashes, starting with a letter or digit (at most 40)", m.Name)
	}
	if strings.TrimSpace(m.Description) == "" {
		return errors.New("description is required (one line)")
	}
	if m.API != APIVersion {
		return fmt.Errorf("api %d: this agent-mesh understands %d (upgrade agent-mesh or the plugin)", m.API, APIVersion)
	}
	if m.Kind != KindDeclarative {
		return fmt.Errorf("kind %q: only %q plugins are supported yet", m.Kind, KindDeclarative)
	}
	if len(m.Content) == 0 {
		return errors.New(`content is required: the folders it carries, such as ["skills"]`)
	}
	seen := map[string]bool{}
	for _, c := range m.Content {
		if !slices.Contains(KnownContent, c) {
			return fmt.Errorf("content %q: known kinds are %s", c, strings.Join(KnownContent, ", "))
		}
		if seen[c] {
			return fmt.Errorf("content %q is listed twice", c)
		}
		seen[c] = true
	}
	return nil
}

// Unloaded returns the declared content kinds this daemon does not read yet.
func Unloaded(m Manifest) []string {
	var out []string
	for _, c := range m.Content {
		if !slices.Contains(LoadedContent, c) {
			out = append(out, c)
		}
	}
	return out
}

// Inert parts of a plugin folder, beside its content: what Claude Code never runs. Anything else at the top is
// refused (an allowlist, so a folder Claude Code starts running in a later version is refused too), and so is a
// Claude manifest key that is not plain metadata (`hooks`, `mcpServers`, `lspServers`, `commands` and `agents`, whose
// frontmatter may carry hooks and MCP servers, `dependencies`, `userConfig`, and `skills`, which could point the
// skill loader at a folder whose SKILL.md files are not checked here: Claude Code finds `skills/` by itself).
var (
	inertDirs       = []string{"skills", "profiles", ".claude-plugin", "docs", "assets", "images", "examples", ".github"}
	inertFiles      = []string{ManifestFile, LockFile, ".gitignore", ".gitattributes"}
	inertFilePrefix = []string{"readme", "license", "licence", "changelog"}
	claudeInertKeys = []string{"$schema", "name", "displayName", "version", "description", "author", "homepage", "repository", "license", "keywords", "metadata", "icon", "documentationUrl", "supportUrl", "privacyPolicyUrl", "termsOfServiceUrl", "defaultEnabled", "engines", "network"}
)

// ClaudeExecutables lists what in a plugin folder with a Claude manifest Claude Code may run or load beyond
// skills (`hooks/`, `.mcp.json`, `.lsp.json`, `bin/`, `settings.json`, a manifest's `hooks` or `mcpServers`, …),
// or anything not known to be inert; empty when the folder is skills and inert files only. A folder without a
// Claude manifest is not a Claude plugin: nil.
func ClaudeExecutables(dir string) []string {
	if !HasClaudeManifest(dir) {
		return nil
	}
	var out []string
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []string{err.Error()}
	}
	for _, e := range entries {
		name := e.Name()
		switch {
		case name == ".git": // removed by an install; a bundled checkout's is no plugin part
		case name == ".claude-plugin" && e.Type().IsDir():
			out = append(out, claudeDirExtras(filepath.Join(dir, name))...)
		case name == "skills" && e.Type().IsDir():
			out = append(out, skillHooks(filepath.Join(dir, name))...)
		case e.Type().IsDir() && slices.Contains(inertDirs, name):
		case e.Type().IsRegular() && (slices.Contains(inertFiles, name) || hasPrefixFold(name, inertFilePrefix)):
		case e.IsDir():
			out = append(out, name+"/")
		default:
			out = append(out, name)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(ClaudeManifest)))
	var keys map[string]json.RawMessage
	if err == nil {
		err = json.Unmarshal(data, &keys)
	}
	if err != nil {
		return append(out, ClaudeManifest+" (unreadable)")
	}
	var bad []string
	for k := range keys {
		if !slices.Contains(claudeInertKeys, k) {
			bad = append(bad, fmt.Sprintf("%s key %q", ClaudeManifest, k))
		}
	}
	slices.Sort(bad)
	return append(out, bad...)
}

// claudeDirExtras is what `.claude-plugin/` holds besides Claude Code's manifest and a marketplace file.
func claudeDirExtras(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []string{".claude-plugin/ (unreadable)"}
	}
	var out []string
	for _, e := range entries {
		if !e.Type().IsRegular() || e.Name() != "plugin.json" && e.Name() != "marketplace.json" {
			out = append(out, ".claude-plugin/"+e.Name())
		}
	}
	return out
}

// skillHooksRE is a top-level `hooks:` key of a SKILL.md's frontmatter (quoted or not): hooks Claude Code runs on its
// own while the skill is active. The frontmatter must parse as YAML (one that does not is refused: an escaped key
// would pass a line match); the line match is a second net over the parsed keys.
var skillHooksRE = regexp.MustCompile(`(?m)^["']?hooks["']?\s*:`)

// skillFenceRE is a frontmatter fence line (`---`, trailing blanks allowed).
var skillFenceRE = regexp.MustCompile(`(?m)^---[ \t]*(\n|$)`)

// skillShellRE is a command Claude Code runs while it loads a skill, before the model reads it: an inline `!` then a
// backtick at a line's start or after a blank, or a fence opened with three backticks and `!`.
var skillShellRE = regexp.MustCompile("(?m)(^|[ \t])!`|^[ \t]*```!")

// skillHooks lists what under dir Claude Code would run on its own: a SKILL.md whose frontmatter declares hooks or
// does not parse, a Markdown file holding a shell command Claude Code runs as it loads the skill (the daemon's agents
// also run with `disableSkillShellExecution`; this keeps such a plugin out of the user's own sessions' reach too), and
// any link (a walk does not follow one, and Claude Code may: an install refuses links, so one is an edit made since).
func skillHooks(dir string) []string {
	var out []string
	_ = filepath.WalkDir(dir, func(p string, de os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(filepath.Dir(dir), p)
		rel = filepath.ToSlash(rel)
		if de.Type()&os.ModeSymlink != 0 {
			out = append(out, rel+" (a link)")
			return nil
		}
		if de.IsDir() || !strings.EqualFold(filepath.Ext(de.Name()), ".md") {
			return nil
		}
		data, err := os.ReadFile(p) //nolint:gosec // G122: reads a file of a plugin folder the user installed; the text is only parsed
		if err != nil {
			return nil
		}
		text := strings.TrimPrefix(string(data), "\ufeff")
		text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
		if skillShellRE.MatchString(text) {
			out = append(out, rel+" (a shell command run as the skill loads)")
		}
		if de.Name() != "SKILL.md" {
			return nil
		}
		open := skillFenceRE.FindStringIndex(text)
		if open == nil || open[0] != 0 {
			return nil
		}
		front := text[open[1]:]
		if end := skillFenceRE.FindStringIndex(front); end != nil {
			front = front[:end[0]]
		}
		var keys map[string]any
		if err := yaml.Unmarshal([]byte(front), &keys); err != nil {
			out = append(out, rel+" (frontmatter that does not parse as YAML)")
			return nil
		}
		if _, ok := keys["hooks"]; ok || skillHooksRE.MatchString(front) {
			out = append(out, rel+" (frontmatter hooks)")
		}
		return nil
	})
	return out
}

func hasPrefixFold(name string, prefixes []string) bool {
	lower := strings.ToLower(name)
	for _, p := range prefixes {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}
	return false
}

// HasClaudeManifest reports whether dir can load as a Claude Code plugin (and so ship skills).
func HasClaudeManifest(dir string) bool {
	st, err := os.Stat(filepath.Join(dir, filepath.FromSlash(ClaudeManifest)))
	return err == nil && !st.IsDir()
}

// Load reads the plugin at dir. It returns nil when dir holds no plugin.json (it is not a plugin, not an
// error: the daemon scans folders). A broken manifest or a declared folder that is missing sets Err; a
// warning (an unknown key, content not loaded yet, skills without the Claude manifest) does not fail a load.
func Load(dir string, builtin bool) *Plugin {
	data, err := os.ReadFile(filepath.Join(dir, ManifestFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	p := &Plugin{Dir: dir, Builtin: builtin, Name: filepath.Base(dir)}
	if err != nil {
		p.Err = err.Error()
		return p
	}
	m, warnings, err := Parse(data)
	p.Warnings = warnings
	if err != nil {
		p.Err = err.Error()
		return p
	}
	p.Name, p.Description, p.Kind, p.Content, p.About = m.Name, m.Description, m.Kind, m.Content, m.About
	p.RootOnly = m.RootOnly
	for _, c := range Unloaded(m) {
		p.Warnings = append(p.Warnings, fmt.Sprintf("content %q is declared but not loaded yet", c))
	}
	for _, c := range m.Content {
		if !slices.Contains(LoadedContent, c) {
			continue
		}
		st, err := os.Stat(filepath.Join(dir, c))
		if err != nil || !st.IsDir() {
			p.Err = fmt.Sprintf("content %q: the %s/ folder is missing", c, c)
			return p
		}
	}
	if slices.Contains(m.Content, "skills") && !HasClaudeManifest(dir) {
		p.Warnings = append(p.Warnings, "content \"skills\" without "+ClaudeManifest+": Claude Code will not load them")
	}
	// Checked at every load, not only at install: a folder edited since, or installed by an older daemon, is not
	// passed to Claude Code either (the daemon leaves a plugin with an error out of `--plugin-dir`).
	if !(builtin && p.Name == BuiltinName) {
		if ex := ClaudeExecutables(dir); len(ex) > 0 {
			p.Err = "it ships what Claude Code would run, not declarative content: " + strings.Join(ex, ", ") +
				" (a plugin carries skills, profiles and inert files such as docs/, assets/, README, LICENSE)"
			return p
		}
	}
	if l, err := ReadLock(dir); err != nil {
		p.Warnings = append(p.Warnings, "lock file: "+err.Error())
	} else {
		p.Lock = l
	}
	return p
}

// ReadLock reads an installed plugin's lock file; a missing one is (nil, nil).
func ReadLock(dir string) (*Lock, error) {
	data, err := os.ReadFile(filepath.Join(dir, LockFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var l Lock
	if err := json.Unmarshal(data, &l); err != nil {
		return nil, fmt.Errorf("%s: %w", LockFile, err)
	}
	return &l, nil
}

// WriteLock writes an installed plugin's lock file.
func WriteLock(dir string, l Lock) error {
	data, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(filepath.Join(dir, LockFile), append(data, '\n'), 0o644)
}

// Skills are a plugin's skill names (`skills/<name>/SKILL.md`), sorted. A plugin that declares "skills"
// but has none is not an error: the folder exists and may be filled later.
func (p *Plugin) Skills() []string {
	entries, err := os.ReadDir(filepath.Join(p.Dir, "skills"))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && NameRE.MatchString(e.Name()) {
			if _, err := os.Stat(filepath.Join(p.Dir, "skills", e.Name(), "SKILL.md")); err == nil {
				out = append(out, e.Name())
			}
		}
	}
	return out
}

// ProfileFiles are a plugin's profile files (`profiles/<name>.md`), sorted by path.
func (p *Plugin) ProfileFiles() []string {
	entries, err := os.ReadDir(filepath.Join(p.Dir, "profiles"))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".md" {
			continue
		}
		if NameRE.MatchString(strings.TrimSuffix(e.Name(), ".md")) {
			out = append(out, filepath.Join(p.Dir, "profiles", e.Name()))
		}
	}
	return out
}
