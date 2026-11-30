package daemon

import (
	"strings"

	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// OpenCode Go's models all draw one shared allowance, and the dearer ones spend it many times faster than DeepSeek
// V4.1 Flash for similar work (the user measured about $9.80 for Kimi and $6.90 for GLM against $0.25 for DeepSeek).
// So the host allows only the Go models it lists (`opencode.go_models`, DeepSeek only by default): anything that
// would land on another one is refused, or skipped in a chain. Free models and other CLIs are unaffected.

// opencodeGoPrefix is the provider prefix an OpenCode Go model carries.
const opencodeGoPrefix = "opencode-go/"

// goModels is the host's allowed OpenCode Go models (`opencode.go_models`).
func (d *Daemon) goModels(r store.Reader) ([]string, error) {
	v, err := d.Setting(r, "opencode.go_models")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range v.([]any) {
		if s, _ := e.(string); s != "" {
			out = append(out, s)
		}
	}
	return out, nil
}

// goAllowed reports whether model may run: anything that is not an OpenCode Go model passes, and a Go model must be
// on the host's list. A read error refuses the Go model (the safe side: it never spends the allowance by mistake).
func (d *Daemon) goAllowed(r store.Reader, model string) bool {
	if !strings.HasPrefix(model, opencodeGoPrefix) {
		return true
	}
	list, err := d.goModels(r)
	if err != nil {
		return false
	}
	for _, m := range list {
		if m == model {
			return true
		}
	}
	return false
}

// goRefusal is the error for a Go model the host doesn't allow.
func (d *Daemon) goRefusal(r store.Reader, model string) error {
	list, _ := d.goModels(r)
	allowed := strings.Join(list, ", ")
	if allowed == "" {
		allowed = "none"
	}
	return invalid("%s is an OpenCode Go model this host doesn't allow (`opencode.go_models` lists %s): every Go model "+
		"draws one shared allowance, and the others cost many times more for similar work, so only a listed one may run; "+
		"use DeepSeek V4.1 Flash, a free model, another CLI, or add %s to `opencode.go_models`", model, allowed, model)
}

// allowGoChain drops the Go models the host doesn't allow from a chain, so a pick falls through to the next model.
func (d *Daemon) allowGoChain(r store.Reader, chain []string) []string {
	if len(chain) == 0 {
		return chain
	}
	var out []string
	for _, m := range chain {
		if d.goAllowed(r, m) {
			out = append(out, m)
		}
	}
	return out
}
