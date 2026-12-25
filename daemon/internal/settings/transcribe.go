package settings

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// TranscribeProviders are the speech-to-text service kinds a transcription target can name, in the order the
// provider setting lists them.
var TranscribeProviders = []string{"groq", "openai", "custom", "cloudflare", "deepgram", "local"}

// checkTranscribeFallbacks is the `transcribe.fallbacks` leaf's check: a list of at most 8 fallback targets, each
// either a bare model name (the same provider, URL and key as the main target) or an object naming only
// provider, url, model, key_secret and diarize_model. A url belongs to a custom server, so it needs provider custom.
func checkTranscribeFallbacks(v any) error {
	list, ok := v.([]any)
	if !ok {
		return fmt.Errorf("transcribe.fallbacks must be a JSON list of fallback targets")
	}
	if len(list) > 8 {
		return fmt.Errorf("transcribe.fallbacks has %d entries: at most 8", len(list))
	}
	for i, x := range list {
		at := fmt.Sprintf("transcribe.fallbacks[%d]", i)
		switch e := x.(type) {
		case string:
			if strings.TrimSpace(e) == "" {
				return fmt.Errorf("%s is an empty model name", at)
			}
		case map[string]any:
			if len(e) == 0 {
				return fmt.Errorf("%s is an empty object: name a model, a provider or both", at)
			}
			for k, raw := range e {
				switch k {
				case "provider", "url", "model", "key_secret", "diarize_model":
				default:
					return fmt.Errorf("%s names %q: allowed keys are provider, url, model, key_secret and diarize_model", at, k)
				}
				s, ok := raw.(string)
				if !ok {
					return fmt.Errorf("%s.%s must be a string", at, k)
				}
				if strings.TrimSpace(s) == "" {
					return fmt.Errorf("%s.%s is empty", at, k)
				}
				if k == "provider" && !slices.Contains(TranscribeProviders, strings.TrimSpace(s)) {
					return fmt.Errorf("%s.provider %q: one of %s", at, s, strings.Join(TranscribeProviders, ", "))
				}
				if k == "url" {
					if p, _ := e["provider"].(string); strings.TrimSpace(p) != "custom" {
						return fmt.Errorf("%s.url is only for a custom server: set \"provider\": \"custom\" as well", at)
					}
					u, err := url.Parse(strings.TrimSpace(s))
					if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
						return fmt.Errorf("%s.url %q: an http:// or https:// URL with a host", at, s)
					}
				}
				if k == "key_secret" {
					if p, _ := e["provider"].(string); strings.TrimSpace(p) == "local" {
						return fmt.Errorf("%s.key_secret is not used by the local provider", at)
					}
				}
			}
		default:
			return fmt.Errorf("%s must be a model name or an object from provider, url, model, key_secret and diarize_model", at)
		}
	}
	return nil
}
