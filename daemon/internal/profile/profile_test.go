package profile

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

var (
	testKinds   = []string{"claude", "agy", "copilot", "opencode"}
	testEfforts = []string{"low", "medium", "high", "xhigh", "max"}
)

func writeFile(t *testing.T, name, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestParseFile(t *testing.T) {
	good := `---
name: frontend
note: UI work in an app, components, layout, styling
kind: claude
tier: mid
model: [sonnet, opus]
effort: high
exec_effort: high
review_effort: medium
mcp: [playwright]
tools: []
---
Longer guidance for the root.
`
	cases := []struct {
		name     string
		file     string
		body     string
		wantWarn []string
		wantErr  string
		check    func(*testing.T, Spec)
	}{
		{name: "good", file: "frontend.md", body: good, check: func(t *testing.T, s Spec) {
			if s.Name != "frontend" || s.Kind != "claude" || s.Tier != "mid" || s.Effort != "high" ||
				s.ExecEffort != "high" || s.ReviewEffort != "medium" {
				t.Errorf("fields: %+v", s)
			}
			if !reflect.DeepEqual(s.Model, []string{"sonnet", "opus"}) || !reflect.DeepEqual(s.MCP, []string{"playwright"}) {
				t.Errorf("lists: %+v", s)
			}
			if s.About != "Longer guidance for the root." {
				t.Errorf("about %q", s.About)
			}
			if err := s.Check(testKinds, testEfforts); err != nil {
				t.Errorf("check: %v", err)
			}
		}},
		{name: "empty body", file: "frontend.md", body: "---\nname: frontend\nnote: x\nkind: claude\ntier: mid\n---\n",
			check: func(t *testing.T, s Spec) {
				if s.About != "" {
					t.Errorf("about %q", s.About)
				}
			}},
		{name: "CRLF", file: "frontend.md", body: strings.ReplaceAll(good, "\n", "\r\n"), check: func(t *testing.T, s Spec) {
			if s.Name != "frontend" || s.About != "Longer guidance for the root." {
				t.Errorf("%+v", s)
			}
		}},
		{name: "unknown key is a warning", file: "frontend.md",
			body:     "---\nname: frontend\nnote: x\nkind: claude\ntier: mid\ncolour: red\n---\n",
			wantWarn: []string{"colour"}},
		{name: "missing note", file: "frontend.md", body: "---\nname: frontend\nkind: claude\ntier: mid\n---\n",
			wantErr: "check"},
		{name: "bad name", file: "Frontend.md", body: "---\nname: Frontend\nnote: x\nkind: claude\ntier: mid\n---\n",
			wantErr: "check"},
		{name: "name is not the file's", file: "frontend.md", body: "---\nname: backend\nnote: x\nkind: claude\ntier: mid\n---\n",
			wantErr: "frontend.md"},
		{name: "model as a string", file: "frontend.md",
			body: "---\nname: frontend\nnote: x\nkind: claude\ntier: mid\nmodel: sonnet\n---\n", wantErr: "cannot construct"},
		{name: "no frontmatter", file: "frontend.md", body: "just text\n", wantErr: "---"},
		{name: "frontmatter not closed", file: "frontend.md", body: "---\nname: frontend\n", wantErr: "not closed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := writeFile(t, c.file, c.body)
			spec, warnings, err := ParseFile(path)
			switch {
			case c.wantErr == "check":
				if err := spec.Check(testKinds, testEfforts); err == nil {
					t.Fatalf("check accepted %+v", spec)
				}
			case c.wantErr != "":
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("err %v, want one naming %q", err, c.wantErr)
				}
			default:
				if err != nil {
					t.Fatalf("err %v", err)
				}
			}
			if !reflect.DeepEqual(warnings, c.wantWarn) {
				t.Errorf("warnings %v, want %v", warnings, c.wantWarn)
			}
			if c.check != nil {
				c.check(t, spec)
			}
		})
	}
}

func TestCheckRefusesTheStaticBadFields(t *testing.T) {
	base := Spec{Name: "x", Note: "n", Kind: "claude", Tier: "mid"}
	bad := map[string]Spec{
		"no name":   {Note: "n", Kind: "claude", Tier: "mid"},
		"no note":   {Name: "x", Kind: "claude", Tier: "mid"},
		"multiline": {Name: "x", Note: "a\nb", Kind: "claude", Tier: "mid"},
		"kind":      {Name: "x", Note: "n", Kind: "codex", Tier: "mid"},
		"no tier":   {Name: "x", Note: "n", Kind: "claude"},
		"bad tier":  {Name: "x", Note: "n", Kind: "claude", Tier: "a.b"},
		"effort":    {Name: "x", Note: "n", Kind: "claude", Tier: "mid", Effort: "turbo"},
		"exec":      {Name: "x", Note: "n", Kind: "claude", Tier: "mid", ExecEffort: "turbo"},
		"review":    {Name: "x", Note: "n", Kind: "claude", Tier: "mid", ReviewEffort: "turbo"},
		"model":     {Name: "x", Note: "n", Kind: "claude", Tier: "mid", Model: []string{""}},
		"mcp":       {Name: "x", Note: "n", Kind: "claude", Tier: "mid", MCP: []string{" "}},
		"tools":     {Name: "x", Note: "n", Kind: "claude", Tier: "mid", Tools: []string{""}},
		"long note": {Name: "x", Note: strings.Repeat("a", 201), Kind: "claude", Tier: "mid"},
	}
	if err := base.Check(testKinds, testEfforts); err != nil {
		t.Fatalf("base: %v", err)
	}
	multibyte := base
	multibyte.Note = strings.Repeat("é", 150) // 150 characters, 300 bytes
	if err := multibyte.Check(testKinds, testEfforts); err != nil {
		t.Errorf("a multibyte note of 150 characters: %v", err)
	}
	multibyte.Note = strings.Repeat("é", 201)
	if err := multibyte.Check(testKinds, testEfforts); err == nil {
		t.Error("a multibyte note of 201 characters was accepted")
	}
	for name, s := range bad {
		if err := s.Check(testKinds, testEfforts); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestParseJSON(t *testing.T) {
	m := map[string]any{
		"frontend": map[string]any{"note": "ui", "kind": "claude", "tier": "mid", "colour": "red"},
		"cheap":    map[string]any{"note": "cheap work", "kind": "opencode", "tier": "light"},
	}
	specs, warnings, err := ParseJSON(m)
	if err != nil {
		t.Fatal(err)
	}
	if specs["frontend"].Name != "frontend" || specs["frontend"].Kind != "claude" {
		t.Errorf("frontend: %+v", specs["frontend"])
	}
	if !reflect.DeepEqual(warnings["frontend"], []string{"colour"}) {
		t.Errorf("warnings %v", warnings)
	}
	if len(warnings["cheap"]) != 0 {
		t.Errorf("cheap warnings %v", warnings["cheap"])
	}
	for _, bad := range []map[string]any{
		{"x": "not an object"},
		{"x": map[string]any{"name": "y", "note": "n", "kind": "claude", "tier": "mid"}},
		{"x": map[string]any{"note": "n", "kind": "claude", "tier": "mid", "model": "sonnet"}},
	} {
		if _, _, err := ParseJSON(bad); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
}

func TestLoadDir(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.md"), []byte("---\nname: a\nnote: n\nkind: claude\ntier: mid\n---\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "b.md"), []byte("no frontmatter\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("ignored"), 0o644)
	loads := LoadDir(dir)
	if len(loads) != 2 {
		t.Fatalf("%d loaded: %+v", len(loads), loads)
	}
	byName := map[string]Loaded{}
	for _, l := range loads {
		byName[filepath.Base(l.Path)] = l
	}
	if l := byName["a.md"]; l.Err != nil || l.Name != "a" {
		t.Errorf("a: %+v", l)
	}
	if l := byName["b.md"]; l.Err == nil {
		t.Errorf("b loaded: %+v", l)
	}
	if got := LoadDir(filepath.Join(dir, "missing")); got != nil {
		t.Errorf("a missing dir gave %v", got)
	}
}
