package daemon

import (
	"strings"
	"unicode"
)

// modelFamily is the vendor line a model belongs to: what a review round keeps apart so two reviewers are two
// independent opinions (two models of one vendor are one family, Sonnet and a Go-hosted model on Claude Code are two).
// The model id decides first (a Claude worker may run a Go model, an agy one a Claude model); a model that says
// nothing falls to its CLI's own family (Claude, agy: Gemini), else the id itself, so an unknown model is its own
// family. "" model is the CLI's default model, so a kind with one vendor answers by kind.
func modelFamily(kind, model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	// Only the model name counts, not the provider that hosts it: `opencode-go/<model>`, `opencode/…-free`.
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}
	for _, f := range familyWords {
		for _, w := range f.words {
			if strings.Contains(m, w) {
				return f.family
			}
		}
	}
	if hasHy(m) {
		return "hunyuan"
	}
	switch kind {
	case "claude":
		return "claude"
	case "agy":
		return "gemini"
	case "copilot":
		if m == "" {
			return "copilot"
		}
	case "codex":
		if m == "" {
			return "openai"
		}
	case "cursor":
		if m == "" {
			return "xai"
		}
	}
	if m == "" {
		return kind
	}
	return m
}

// familyWords: lower-case words of a model id and the family they mean, in the order they are tried.
var familyWords = []struct {
	family string
	words  []string
}{
	{"claude", []string{"claude", "opus", "sonnet", "haiku", "fable"}},
	{"gemini", []string{"gemini", "neon", "argon", "hydrogen", "helium", "carbon"}},
	{"deepseek", []string{"deepseek"}},
	{"glm", []string{"glm"}},
	{"kimi", []string{"kimi"}},
	{"qwen", []string{"qwen"}},
	{"mimo", []string{"mimo"}},
	{"minimax", []string{"minimax"}},
	{"seaglass", []string{"seaglass"}},
	{"openai", []string{"gpt", "codex"}},
	{"xai", []string{"grok"}},
	{"muse", []string{"muse"}},
}

// hasHy is a Hunyuan id: `hy` then a digit, at the start or after a dash (`hy4-flash-free`, `tencent-hy3`).
func hasHy(m string) bool {
	for i := 0; i+2 < len(m); i++ {
		if m[i] == 'h' && m[i+1] == 'y' && unicode.IsDigit(rune(m[i+2])) && (i == 0 || m[i-1] == '-') {
			return true
		}
	}
	return false
}
