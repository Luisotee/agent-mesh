package plugin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func pluginDir(t *testing.T, manifest string) string {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, ManifestFile, manifest)
	return dir
}

const goodManifest = `{"name":"demo","description":"a demo","api":1,"kind":"declarative","content":["skills","profiles"]}`

func TestLoadReadsAManifestAndItsContent(t *testing.T) {
	dir := pluginDir(t, goodManifest)
	write(t, dir, ClaudeManifest, `{"name":"demo"}`)
	write(t, dir, "skills/one/SKILL.md", "---\nname: one\n---\n")
	write(t, dir, "profiles/frontend.md", "---\nname: frontend\n---\n")
	write(t, dir, "profiles/not a profile.txt", "x")

	p := Load(dir, false)
	if p == nil || p.Err != "" {
		t.Fatalf("Load: %+v", p)
	}
	if p.Name != "demo" || p.Description != "a demo" || p.Kind != KindDeclarative || p.Builtin {
		t.Errorf("plugin: name %q, description %q, kind %q, builtin %v", p.Name, p.Description, p.Kind, p.Builtin)
	}
	if len(p.Warnings) != 0 {
		t.Errorf("warnings: %v", p.Warnings)
	}
	if got := p.Skills(); len(got) != 1 || got[0] != "one" {
		t.Errorf("skills %v", got)
	}
	if got := p.ProfileFiles(); len(got) != 1 || filepath.Base(got[0]) != "frontend.md" {
		t.Errorf("profiles %v", got)
	}
}

func TestLoadReturnsNilForAFolderThatIsNotAPlugin(t *testing.T) {
	if p := Load(t.TempDir(), false); p != nil {
		t.Fatalf("Load: %+v", p)
	}
}

func TestBrokenManifestsAreListedWithTheirError(t *testing.T) {
	for name, tc := range map[string]struct{ manifest, want string }{
		"bad json":        {`{`, "plugin.json"},
		"no name":         {`{"description":"d","api":1,"kind":"declarative","content":["skills"]}`, "name"},
		"bad name":        {`{"name":"Demo!","description":"d","api":1,"kind":"declarative","content":["skills"]}`, "name"},
		"no description":  {`{"name":"demo","api":1,"kind":"declarative","content":["skills"]}`, "description"},
		"future api":      {`{"name":"demo","description":"d","api":2,"kind":"declarative","content":["skills"]}`, "api"},
		"process kind":    {`{"name":"demo","description":"d","api":1,"kind":"process","content":["skills"]}`, "kind"},
		"no content":      {`{"name":"demo","description":"d","api":1,"kind":"declarative"}`, "content"},
		"unknown content": {`{"name":"demo","description":"d","api":1,"kind":"declarative","content":["hooks"]}`, "hooks"},
		"twice":           {`{"name":"demo","description":"d","api":1,"kind":"declarative","content":["skills","skills"]}`, "twice"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := pluginDir(t, tc.manifest)
			write(t, dir, ClaudeManifest, `{"name":"demo"}`)
			write(t, dir, "skills/x/SKILL.md", "")
			p := Load(dir, false)
			if p == nil || p.Err == "" || !strings.Contains(p.Err, tc.want) {
				t.Fatalf("Load: %+v", p)
			}
		})
	}
}

func TestAMissingDeclaredFolderIsAnErrorAndUnloadedContentWarns(t *testing.T) {
	dir := pluginDir(t, `{"name":"demo","description":"d","api":1,"kind":"declarative","content":["skills","themes"]}`)
	p := Load(dir, false)
	if p == nil || !strings.Contains(p.Err, "skills/") {
		t.Fatalf("Load: %+v", p)
	}
	if err := os.MkdirAll(filepath.Join(dir, "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	p = Load(dir, false)
	if p == nil || p.Err != "" {
		t.Fatalf("Load: %+v", p)
	}
	found := false
	for _, w := range p.Warnings {
		found = found || strings.Contains(w, "themes")
	}
	if !found {
		t.Errorf("warnings: %v", p.Warnings)
	}
}

func TestSkillsWithoutTheClaudeManifestWarn(t *testing.T) {
	dir := pluginDir(t, `{"name":"demo","description":"d","api":1,"kind":"declarative","content":["skills"]}`)
	if err := os.MkdirAll(filepath.Join(dir, "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := Load(dir, false)
	if p == nil || p.Err != "" {
		t.Fatalf("Load: %+v", p)
	}
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], ClaudeManifest) {
		t.Errorf("warnings: %v", p.Warnings)
	}
}

func TestUnknownKeysWarnAndNeverFail(t *testing.T) {
	dir := pluginDir(t, `{"name":"demo","description":"d","api":1,"kind":"declarative","content":["themes"],"capabilities":["x"]}`)
	if err := os.MkdirAll(filepath.Join(dir, "themes"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := Load(dir, false)
	if p == nil || p.Err != "" {
		t.Fatalf("Load: %+v", p)
	}
	found := false
	for _, w := range p.Warnings {
		found = found || strings.Contains(w, `"capabilities"`)
	}
	if !found {
		t.Errorf("warnings: %v", p.Warnings)
	}
}

func TestALockFileRoundTrips(t *testing.T) {
	dir := t.TempDir()
	if p := Load(dir, false); p != nil {
		t.Fatal("an empty dir loaded as a plugin")
	}
	want := Lock{Source: "https://example.com/p.git", Commit: strings.Repeat("a", 40), Content: []string{"skills"}}
	if err := WriteLock(dir, want); err != nil {
		t.Fatal(err)
	}
	got, err := ReadLock(dir)
	if err != nil || got.Source != want.Source || got.Commit != want.Commit {
		t.Fatalf("ReadLock: %+v, %v", got, err)
	}
	write(t, dir, LockFile, "{")
	if _, err := ReadLock(dir); err == nil {
		t.Error("a broken lock file read as valid")
	}
	os.Remove(filepath.Join(dir, LockFile))
	if l, err := ReadLock(dir); l != nil || err != nil {
		t.Errorf("a missing lock file: %+v, %v", l, err)
	}
}

func TestUnloadedListsWhatIsNotReadYet(t *testing.T) {
	m := Manifest{Content: []string{"skills", "themes", "profiles", "settings"}}
	got := Unloaded(m)
	if len(got) != 2 || got[0] != "themes" || got[1] != "settings" {
		t.Errorf("Unloaded: %v", got)
	}
}
