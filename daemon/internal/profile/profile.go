// Package profile parses agent profiles: a named pick beyond the tiers (a CLI, a tier class, a model chain,
// efforts, MCP servers and tools) with a one-line note on when to use it. A profile comes from a plugin file
// (`profiles/<name>.md`, its frontmatter and body) or from the `profiles` setting (a JSON object from name to
// profile). The package is pure parsing: it knows no settings, no tiers and no daemon.
package profile

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"
)

// Spec is one profile as a file or the setting holds it. About is the file's body (or the `about` key in JSON).
type Spec struct {
	Name         string   `json:"name" yaml:"name"`
	Note         string   `json:"note" yaml:"note"`
	Kind         string   `json:"kind" yaml:"kind"`
	Tier         string   `json:"tier" yaml:"tier"`
	Model        []string `json:"model" yaml:"model"`
	Effort       string   `json:"effort" yaml:"effort"`
	ExecEffort   string   `json:"exec_effort" yaml:"exec_effort"`
	ReviewEffort string   `json:"review_effort" yaml:"review_effort"`
	MCP          []string `json:"mcp" yaml:"mcp"`
	Tools        []string `json:"tools" yaml:"tools"`
	About        string   `json:"about" yaml:"-"`
}

// Loaded is a profile read from a plugin folder.
type Loaded struct {
	Spec
	Path     string
	Warnings []string
	Err      error
}

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// ValidName reports whether name is a profile name: lowercase letters, digits and `-`, starting with a letter or
// a digit, at most 40 characters.
func ValidName(name string) bool { return nameRE.MatchString(name) }

// knownKeys are the keys a profile object or a file's frontmatter may carry; anything else is a warning.
var knownKeys = map[string]bool{
	"name": true, "note": true, "kind": true, "tier": true, "model": true, "effort": true,
	"exec_effort": true, "review_effort": true, "mcp": true, "tools": true, "about": true,
}

// unknownKeys lists the keys of obj that no profile field has, sorted for a stable warning.
func unknownKeys(obj map[string]any) []string {
	var out []string
	for k := range obj {
		if !knownKeys[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// Check validates the static fields: a name, a note, a kind and a tier, the efforts and the entry lists. It has
// no tier lookup (the daemon knows which tiers a kind has); kinds and efforts are the sets a value may name.
func (s Spec) Check(kinds, efforts []string) error {
	if !ValidName(s.Name) {
		return fmt.Errorf("name %q must be lowercase letters, digits and `-`, starting with a letter or digit, at most 40 characters", s.Name)
	}
	note := strings.TrimSpace(s.Note)
	if note == "" {
		return fmt.Errorf("profile %q has no note: one line on when to pick it", s.Name)
	}
	if utf8.RuneCountInString(note) > 200 || strings.ContainsAny(note, "\r\n") {
		return fmt.Errorf("profile %q: its note must be one line of at most 200 characters", s.Name)
	}
	if !oneOf(s.Kind, kinds) {
		return fmt.Errorf("profile %q: kind %q must be one of %s", s.Name, s.Kind, strings.Join(kinds, ", "))
	}
	if s.Tier == "" {
		return fmt.Errorf("profile %q: a tier is required (the strength class)", s.Name)
	}
	if strings.ContainsAny(s.Tier, " \t\r\n.") {
		return fmt.Errorf("profile %q: tier %q is not a tier name", s.Name, s.Tier)
	}
	for field, e := range map[string]string{"effort": s.Effort, "exec_effort": s.ExecEffort, "review_effort": s.ReviewEffort} {
		if e != "" && !oneOf(e, efforts) {
			return fmt.Errorf("profile %q: %s %q must be one of %s", s.Name, field, e, strings.Join(efforts, ", "))
		}
	}
	for _, m := range s.Model {
		if strings.TrimSpace(m) == "" {
			return fmt.Errorf("profile %q: an empty model name in its chain", s.Name)
		}
	}
	for _, list := range [][]string{s.MCP, s.Tools} {
		for _, e := range list {
			if strings.TrimSpace(e) == "" {
				return fmt.Errorf("profile %q: an empty name in mcp or tools", s.Name)
			}
		}
	}
	return nil
}

func oneOf(v string, set []string) bool {
	for _, s := range set {
		if v == s {
			return true
		}
	}
	return false
}

// ParseFile reads one profile file: YAML frontmatter between `---` lines and a Markdown body (its about). The
// file's name, without `.md`, must be the profile's name. Unknown keys are warnings, never an error.
func ParseFile(path string) (Spec, []string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Spec{}, nil, err
	}
	return parseFile(path, string(raw))
}

func parseFile(path, text string) (Spec, []string, error) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return Spec{}, nil, fmt.Errorf("%s: a profile file starts with a `---` frontmatter line", filepath.Base(path))
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return Spec{}, nil, fmt.Errorf("%s: frontmatter is not closed by a `---` line", filepath.Base(path))
	}
	front := strings.Join(lines[1:end], "\n")
	body := strings.TrimSpace(strings.Join(lines[end+1:], "\n"))

	var spec Spec
	var warnings []string
	if strings.TrimSpace(front) != "" {
		var fields map[string]any
		if err := yaml.Load([]byte(front), &fields); err != nil {
			return Spec{}, nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
		warnings = unknownKeys(fields)
		if _, ok := fields["about"]; ok {
			warnings = append(warnings, "about") // the body is the about; a frontmatter key is ignored
			sort.Strings(warnings)
		}
		if err := yaml.Load([]byte(front), &spec); err != nil {
			return Spec{}, warnings, fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
	}
	if body != "" {
		spec.About = body
	}
	want := strings.TrimSuffix(filepath.Base(path), ".md")
	if spec.Name != want {
		return spec, warnings, fmt.Errorf("%s: names itself %q: a profile file's name is its profile's name (%s.md)",
			filepath.Base(path), spec.Name, want)
	}
	return spec, warnings, nil
}

// ParseJSON parses the `profiles` setting: an object from name to a profile (without its name). Per-profile
// unknown keys come back as warnings keyed by name; a value that is not an object, or a name inside that
// disagrees with its key, is an error.
func ParseJSON(m map[string]any) (map[string]Spec, map[string][]string, error) {
	specs := make(map[string]Spec, len(m))
	warnings := map[string][]string{}
	for name, raw := range m {
		obj, ok := raw.(map[string]any)
		if !ok {
			return nil, nil, fmt.Errorf("profile %q must be an object", name)
		}
		if w := unknownKeys(obj); len(w) > 0 {
			warnings[name] = w
		}
		b, err := json.Marshal(obj)
		if err != nil {
			return nil, nil, fmt.Errorf("profile %q: %w", name, err)
		}
		var spec Spec
		if err := json.Unmarshal(b, &spec); err != nil {
			return nil, nil, fmt.Errorf("profile %q: %w", name, err)
		}
		if spec.Name != "" && spec.Name != name {
			return nil, nil, fmt.Errorf("profile %q names itself %q: the key is its name", name, spec.Name)
		}
		spec.Name = name
		specs[name] = spec
	}
	return specs, warnings, nil
}

// LoadDir reads every `<name>.md` in dir. A missing dir is no profiles and no error; a file that does not parse
// is one Loaded with its Err, and the others still load.
func LoadDir(dir string) []Loaded {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []Loaded
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		spec, warnings, err := ParseFile(path)
		out = append(out, Loaded{Spec: spec, Path: path, Warnings: warnings, Err: err})
	}
	return out
}
