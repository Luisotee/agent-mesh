package claude

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestConnectorNamesComeFromTheGlobalConfigAndTolerateABadOne(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	env := map[string]string{"HOME": home}
	if got := ConnectorNames(env); got != nil {
		t.Errorf("no config: %v", got)
	}
	cfg := filepath.Join(home, ".claude.json")
	os.WriteFile(cfg, []byte(`{"claudeAiMcpEverConnected":["claude.ai Gmail"," claude.ai Gmail","claude.ai Google Drive",3,""]}`), 0o600)
	if got := ConnectorNames(env); !slices.Equal(got, []string{"claude.ai Gmail", "claude.ai Google Drive"}) {
		t.Errorf("names: %v", got)
	}
	os.WriteFile(cfg, []byte(`{"claudeAiMcpEverConnected":"claude.ai Gmail"}`), 0o600)
	if got := ConnectorNames(env); got != nil {
		t.Errorf("a wrong type is no list: %v", got)
	}
}

func TestAConnectorIsMatchedByItsShortOrFullNameInAnySpelling(t *testing.T) {
	t.Parallel()
	cs := []string{"claude.ai Gmail", "claude.ai Google Drive"}
	for in, want := range map[string]string{"gmail": "claude.ai Gmail", "Gmail": "claude.ai Gmail", "claude.ai Gmail": "claude.ai Gmail",
		"claude_ai_Gmail": "claude.ai Gmail", "google-drive": "claude.ai Google Drive", " Google  Drive ": "claude.ai Google Drive"} {
		if got, ok := MatchConnector(cs, in); !ok || got != want {
			t.Errorf("MatchConnector(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "claude.ai", "slack", "mail"} {
		if got, ok := MatchConnector(cs, in); ok {
			t.Errorf("MatchConnector(%q) = %q, want no match", in, got)
		}
	}
	for in, want := range map[string]string{"claude.ai Google Drive": "Google Drive", "claude.ai  Google  Drive": "Google  Drive", "claude_ai_Gmail": "Gmail", "Gmail": "Gmail"} {
		if got := ConnectorShort(in); got != want {
			t.Errorf("ConnectorShort(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAConnectorsDescriptionIsTheUsersThenTheBuiltInOne(t *testing.T) {
	t.Parallel()
	if got := ConnectorAbout("claude.ai Gmail", nil); got != "read, search and draft email" {
		t.Errorf("built-in: %q", got)
	}
	if got := ConnectorAbout("claude.ai Gmail", map[string]any{"Gmail": "mine"}); got != "mine" {
		t.Errorf("short-name override: %q", got)
	}
	if got := ConnectorAbout("claude.ai Gmail", map[string]any{"claude.ai Gmail": "full"}); got != "full" {
		t.Errorf("full-name override: %q", got)
	}
	if got := ConnectorAbout("claude.ai Devflow", nil); got != "" {
		t.Errorf("unknown: %q", got)
	}
}
