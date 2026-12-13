package settings

import (
	"fmt"
	"strings"
)

// LeadEntry is one entry of the `leads.chain` setting: a CLI, the model family it runs on ("" for that
// CLI's own default model) and the effort it runs at ("" for the CLI's default effort).
type LeadEntry struct {
	Kind   string
	Model  string
	Effort string
}

// ParseLeadChain reads a `leads.chain` value: a non-empty JSON list of {kind, model, effort} objects.
// It is the one parser shared by the leaf's check and the daemon's pick, so a value the settings screen
// accepts is exactly a value the pick walks.
func ParseLeadChain(v any) ([]LeadEntry, error) {
	l, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("leads.chain must be a JSON list of {\"kind\", \"model\", \"effort\"} entries")
	}
	if len(l) == 0 {
		return nil, fmt.Errorf("leads.chain must name at least one entry")
	}
	var out []LeadEntry
	seen := map[LeadEntry]bool{}
	for i, x := range l {
		m, ok := x.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("leads.chain entry %d must be a JSON object with kind, model and effort", i+1)
		}
		for k := range m {
			if k != "kind" && k != "model" && k != "effort" {
				return nil, fmt.Errorf("leads.chain entry %d names %q: one of kind, model, effort", i+1, k)
			}
		}
		kind, ok := m["kind"].(string)
		if !ok || strings.TrimSpace(kind) == "" {
			return nil, fmt.Errorf("leads.chain entry %d must name a kind (one of %s)", i+1, strings.Join(AgentKinds, ", "))
		}
		if !contains(AgentKinds, kind) {
			return nil, fmt.Errorf("leads.chain entry %d: kind %q is not one of %s", i+1, kind, strings.Join(AgentKinds, ", "))
		}
		model, _ := m["model"].(string)
		if _, named := m["model"]; named && model == "" && !isEmptyString(m["model"]) {
			return nil, fmt.Errorf("leads.chain entry %d: model must be a string (\"\" for the CLI's own default)", i+1)
		}
		effort, _ := m["effort"].(string)
		if _, named := m["effort"]; named && effort == "" && !isEmptyString(m["effort"]) {
			return nil, fmt.Errorf("leads.chain entry %d: effort must be a string (\"\" for the CLI's own default)", i+1)
		}
		if effort != "" && !contains(Efforts, effort) {
			return nil, fmt.Errorf("leads.chain entry %d: effort %q is not one of %s", i+1, effort, strings.Join(Efforts, ", "))
		}
		e := LeadEntry{Kind: kind, Model: model, Effort: effort}
		if seen[e] {
			return nil, fmt.Errorf("leads.chain entry %d duplicates %s/%s at %s: entries must differ in kind, model or effort", i+1, e.Kind, e.Model, e.Effort)
		}
		seen[e] = true
		out = append(out, e)
	}
	return out, nil
}

func isEmptyString(v any) bool {
	s, ok := v.(string)
	return ok && s == ""
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// checkLeadChain is the `leads.chain` leaf's check.
func checkLeadChain(v any) error {
	_, err := ParseLeadChain(v)
	return err
}
