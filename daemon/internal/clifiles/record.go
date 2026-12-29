package clifiles

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
)

// Record is what an install wrote outside its own folder, kept in <lib>/installed.json.
type Record struct {
	// CLIs are those whose files were written; nil in a record from before meshd wrote any. meshd adds only the others,
	// so a skill the user deleted stays deleted until the next install.
	CLIs []string `json:"clis"`
	// Plugin is the installer's --plugin.
	Plugin bool `json:"plugin,omitempty"`
	// Env is where the user's shell moves the CLIs' folders (folderEnv): meshd's own environment may lack it.
	Env map[string]string `json:"env,omitempty"`
	// Dirs and Files are copies (Windows).
	Dirs     []string `json:"dirs,omitempty"`
	Files    []string `json:"files,omitempty"`
	Rules    []string `json:"rules,omitempty"`
	Settings []string `json:"settings,omitempty"`
}

func recordPath(lib string) string { return filepath.Join(lib, "installed.json") }

// ReadRecord reads an install's record: an empty one when there is none.
func ReadRecord(lib string) (Record, error) {
	var r Record
	raw, err := os.ReadFile(recordPath(lib))
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return Record{}, fmt.Errorf("%s: %w", recordPath(lib), err)
	}
	return r, nil
}

func (r Record) write(lib string) error {
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(recordPath(lib), append(raw, '\n'), 0o644)
}

// folderEnv are the variables that move a CLI's folder.
var folderEnv = []string{"XDG_CONFIG_HOME", "CODEX_HOME", "GROK_HOME", "COPILOT_HOME"}

// homes reads folderEnv, without what the mesh set for an agent (an account's home, a lean config): an installer that an
// agent runs writes the user's folders, not the agent's.
func homes(o Options) map[string]string {
	state := o.Getenv("AGENT_MESH_STATE")
	out := map[string]string{}
	for _, k := range folderEnv {
		v := o.Getenv(k)
		if !filepath.IsAbs(v) || state != "" && strings.HasPrefix(filepath.Clean(v), filepath.Clean(state)+string(os.PathSeparator)) {
			continue
		}
		out[k] = v
	}
	return out
}

type paths struct {
	claudeSkills, claudeRules, claudeSettings string
	agySkills, agyRules                       string
	openCode, openCodeSkills, openCodeRules   string
	codexSkills                               string
	codexRules                                []string // AGENTS.md, then the override
	grokSkills, grokRules                     string
	copilotRules                              string
}

// rules are the files that may hold the block.
func (p paths) rules() []string {
	return append([]string{p.claudeRules, p.agyRules, p.openCodeRules, p.grokRules}, p.codexRules...)
}

func (w *work) paths() paths {
	env := w.rec.Env
	if env == nil {
		env = homes(w.o)
	}
	at := func(key, def string) string {
		if v := env[key]; v != "" {
			return v
		}
		return filepath.Join(w.o.Home, def)
	}
	claude, gemini := filepath.Join(w.o.Home, ".claude"), filepath.Join(w.o.Home, ".gemini")
	oc := filepath.Join(at("XDG_CONFIG_HOME", ".config"), "opencode")
	codex, grok := at("CODEX_HOME", ".codex"), at("GROK_HOME", ".grok")
	return paths{
		claudeSkills: filepath.Join(claude, "skills"), claudeRules: filepath.Join(claude, "CLAUDE.md"),
		claudeSettings: filepath.Join(claude, "settings.json"),
		agySkills:      filepath.Join(gemini, "config", "skills"), agyRules: filepath.Join(gemini, "AGENTS.md"),
		openCode: oc, openCodeSkills: filepath.Join(oc, "skills"), openCodeRules: filepath.Join(oc, "AGENTS.md"),
		// Codex's older folder, which it still reads. The one it names now, ~/.agents/skills, is read by Antigravity,
		// OpenCode, Copilot and Grok too: each would list every skill twice.
		codexSkills: filepath.Join(codex, "skills"),
		codexRules:  []string{filepath.Join(codex, "AGENTS.md"), filepath.Join(codex, "AGENTS.override.md")},
		grokSkills:  filepath.Join(grok, "skills"), grokRules: filepath.Join(grok, "AGENTS.md"),
		copilotRules: filepath.Join(at("COPILOT_HOME", ".copilot"), "copilot-instructions.md"),
	}
}

// CopyTree copies the regular files under src into dst (made as needed), overwriting, and returns their paths
// relative to src with forward slashes. A link is not followed.
func CopyTree(src, dst string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755) //nolint:gosec // G301: the install's own files, readable like any program's
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if err := CopyFile(p, filepath.Join(dst, rel)); err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	slices.Sort(files)
	return files, err
}

// CopyFile copies src over dst in one rename.
func CopyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".new-agent-mesh"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}
