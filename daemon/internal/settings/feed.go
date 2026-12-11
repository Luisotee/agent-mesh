package settings

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
)

//go:embed defaults/chains.json
var embeddedChains []byte

// FeedDoc is the maintainers' signed chains file (daemon/internal/settings/defaults/chains.json). It is both the
// built-in layer (embedded) and the shape of the fetched live layer.
type FeedDoc struct {
	Format     int            `json:"format"`
	Serial     int64          `json:"serial"`
	MinVersion string         `json:"min_version"`
	Note       string         `json:"note"`
	Settings   map[string]any `json:"settings"`
	Facts      map[string]any `json:"facts"`
}

// EmbeddedFeed parses the built-in chains file.
func EmbeddedFeed() (FeedDoc, error) {
	return ParseFeed(embeddedChains)
}

// ParseFeed parses a chains document without validating it against a schema.
func ParseFeed(b []byte) (FeedDoc, error) {
	var d FeedDoc
	if err := json.Unmarshal(b, &d); err != nil {
		return d, err
	}
	if d.Format != 1 {
		return d, fmt.Errorf("chains format %d: only format 1 is read", d.Format)
	}
	if d.Serial <= 0 {
		return d, fmt.Errorf("chains serial %d must be positive", d.Serial)
	}
	if d.Settings == nil {
		d.Settings = map[string]any{}
	}
	if d.Facts == nil {
		d.Facts = map[string]any{}
	}
	return d, nil
}

var embedded = func() FeedDoc {
	d, err := EmbeddedFeed()
	if err != nil {
		panic("settings: embedded chains.json: " + err.Error())
	}
	return d
}()

// EmbeddedSerial is the built-in feed serial.
func EmbeddedSerial() int64 { return embedded.Serial }

// FeedDefault returns the embedded value for key, or fallback when the built-in file has none.
func FeedDefault(key string, fallback any) any {
	if v, ok := embedded.Settings[key]; ok {
		return v
	}
	return fallback
}

// FeedFacts returns the built-in model facts.
func FeedFacts() map[string]any { return embedded.Facts }

// ValidateFeed checks a fetched document whole-or-nothing against s: every named key must exist, be feed-eligible
// and pass its leaf's Check, and a list the built-in has non-empty must stay non-empty. Unknown keys are skipped
// by the caller before validation if it prefers; here an unknown key is an error only when strict is set, so the
// daemon can validate an older daemon's view. Returns the checked values by key.
func ValidateFeed(d FeedDoc, s *Schema, strict bool) (map[string]any, error) {
	out := map[string]any{}
	for k, v := range d.Settings {
		l, ok := s.Lookup(k)
		if !ok {
			if strict {
				return nil, fmt.Errorf("chains: unknown setting %q", k)
			}
			continue
		}
		if !l.Feed {
			return nil, fmt.Errorf("chains: %q is not a maintainers' setting", k)
		}
		cv, err := Check(l, v)
		if err != nil {
			return nil, fmt.Errorf("chains: %w", err)
		}
		if isNonEmptyList(FeedDefault(k, nil)) && isEmptyList(cv) {
			return nil, fmt.Errorf("chains: %s must not be emptied", k)
		}
		out[k] = cv
	}
	facts, err := checkModelFacts(d.Facts)
	if err != nil {
		return nil, err
	}
	if l, ok := s.Lookup("models.facts"); ok && l.Feed {
		out["models.facts"] = facts
	}
	return out, nil
}

// checkStrengths validates `models.strengths`: an object from a model name to its one line. The leaf is
// free-form JSON, so without this the feed gate cannot catch a shape mistake a brief would swallow silently.
func checkStrengths(v any) error {
	m, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("models.strengths must be a JSON object from a model to one line about it")
	}
	for model, line := range m {
		if strings.TrimSpace(model) == "" {
			return fmt.Errorf("models.strengths has an empty model name")
		}
		if s, ok := line.(string); !ok || strings.TrimSpace(s) == "" {
			return fmt.Errorf("models.strengths[%q] must be a non-empty string", model)
		}
	}
	return nil
}

// checkAvoid validates a `models.avoid` rule list: `trains`, `hosted:<CC>` or `vendor:<name>`.
func checkAvoid(v any) error {
	l, _ := v.([]any)
	for _, x := range l {
		s, _ := x.(string)
		switch {
		case s == "trains":
		case strings.HasPrefix(s, "hosted:") && strings.TrimSpace(strings.TrimPrefix(s, "hosted:")) != "" && !strings.ContainsAny(strings.TrimPrefix(s, "hosted:"), " \t"):
		case strings.HasPrefix(s, "vendor:") && strings.TrimSpace(strings.TrimPrefix(s, "vendor:")) != "":
		default:
			return fmt.Errorf("models.avoid names %q: one of trains, hosted:<country code>, vendor:<name>", s)
		}
	}
	return nil
}

func isNonEmptyList(v any) bool {
	l, ok := v.([]any)
	return ok && len(l) > 0
}
func isEmptyList(v any) bool {
	l, ok := v.([]any)
	return ok && len(l) == 0
}

// CheckEmbedded validates the built-in document against a schema built from DefaultLeaves (used by
// meshd --check-defaults and the check script). Strict means complete too: every feed leaf must be
// present in the document, because a leaf's fallback default would otherwise hide a maintainer's
// deletion (an empty chain, a one-entry empty-string chain) behind a passing check. `models.facts`
// (when a leaf for it exists) is satisfied by the document's facts block instead of its settings.
func CheckEmbedded(s *Schema) error {
	if _, err := ValidateFeed(embedded, s, true); err != nil {
		return err
	}
	var missing []string
	for _, k := range s.keys {
		l := s.leaves[k]
		if !l.Feed {
			continue
		}
		if k == "models.facts" {
			if embedded.Facts == nil {
				missing = append(missing, k)
			}
			continue
		}
		if _, ok := embedded.Settings[k]; !ok {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("chains: the embedded file omits feed setting(s) %s; a missing key silently falls back to a leaf default", strings.Join(missing, ", "))
	}
	return nil
}

// checkModelFacts validates models.facts / feed facts: an object from model to an object with trains/zdr bools,
// hosted_in a list of country codes, vendor a string.
func checkModelFacts(v any) (any, error) {
	if v == nil {
		return map[string]any{}, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("models.facts must be a JSON object from a model to its facts")
	}
	for model, fv := range m {
		if strings.TrimSpace(model) == "" {
			return nil, fmt.Errorf("models.facts has an empty model")
		}
		f, ok := fv.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("models.facts[%q] must be an object", model)
		}
		for k, x := range f {
			switch k {
			case "trains", "zdr":
				if _, ok := x.(bool); !ok {
					return nil, fmt.Errorf("models.facts[%q][%q] must be true or false", model, k)
				}
			case "hosted_in":
				l, ok := x.([]any)
				if !ok {
					return nil, fmt.Errorf("models.facts[%q][\"hosted_in\"] must be a list of country codes", model)
				}
				for _, c := range l {
					if s, ok := c.(string); !ok || s == "" {
						return nil, fmt.Errorf("models.facts[%q][\"hosted_in\"] must be a list of country codes", model)
					}
				}
			case "vendor":
				if s, ok := x.(string); !ok || s == "" {
					return nil, fmt.Errorf("models.facts[%q][\"vendor\"] must be a non-empty string", model)
				}
			default:
				return nil, fmt.Errorf("models.facts[%q] names %q: one of trains, zdr, hosted_in, vendor", model, k)
			}
		}
	}
	return v, nil
}
