package daemon

import (
	"strings"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// OpenCode Go's models all draw one shared allowance, and the dearer ones spend it many times faster than the cheap
// paid model (DeepSeek V4.1 Flash in 2026-12) for similar work (the user measured about $9.80 for Kimi and $6.90 for GLM against $0.25 for the cheap model).
// So the host allows only the Go models it lists (`opencode.go_models`, the cheap paid model only by default): anything that
// would land on another one is refused, or skipped in a chain. Free models and other CLIs are unaffected.

// opencodeGoPrefix is the provider prefix an OpenCode Go model carries.
const opencodeGoPrefix = "opencode-go/"

// goCheapModel is the cheap paid Go model the daemon uses wherever one is needed (titles, recording picks, the
// Go reserve alert): the first model of the host's `opencode.go_cheap` list, which
// ships as the cheap paid Go model (DeepSeek V4.1 Flash in 2026-12). A host that changes `opencode.go_cheap` moves
// every cheap-line pick at once, without a code change.
func (d *Daemon) goCheapModel(r store.Reader) string {
	if list, err := d.goModels(r, "opencode.go_cheap"); err == nil && len(list) > 0 {
		return list[0]
	}
	return shippedCheapGoModel
}

// goModels is a list setting of Go models (`opencode.go_models` or `opencode.go_cheap`).
func (d *Daemon) goModels(r store.Reader, key string) ([]string, error) {
	v, err := d.Setting(r, key)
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

// goAllowed reports whether model may run: anything that is not an OpenCode Go model passes; a Go model must be on
// the host's `opencode.go_models` or `opencode.go_cheap` list, or be priced at or below the cheap paid Go model ("or
// cheaper"). A "*" entry in `opencode.go_models` passes every Go model the live Go catalog prices: the cost ranking
// puts a dear one after every cheaper fitting model, so it is used only when those are held, never blocked. A read
// error refuses the Go model (the safe side: it never spends the allowance by mistake).
func (d *Daemon) goAllowed(r store.Reader, model string) bool {
	if !strings.HasPrefix(model, opencodeGoPrefix) {
		return true
	}
	for _, key := range []string{"opencode.go_models", "opencode.go_cheap"} {
		list, err := d.goModels(r, key)
		if err != nil {
			return false
		}
		for _, m := range list {
			if m == model || (m == "*" && key == "opencode.go_models" && d.goModelPriced(model)) {
				return true
			}
		}
	}
	return d.goModelPricedCheap(model)
}

// goRefusal is the error for a Go model the host doesn't allow.
func (d *Daemon) goRefusal(model string) error {
	// What matters first, and short: an app shows this beside the model or on a card.
	if why := d.openCodeDelisted("", model); why != "" {
		return invalid("%s: pick another model", why)
	}
	if _, read := d.openCodeCosts(); !read && !d.goModelPriced(model) {
		return invalid("The price of %s isn't known yet (`opencode models` gave no list), so it can't be checked against `opencode.go_models`: try again, or pick another model", model)
	}
	return invalid("Not in `opencode.go_models`: %s is an OpenCode Go model this host doesn't allow. Pick another model, or add it there", model)
}

// openCodeDelisted says that OpenCode's own catalogs (Zen and Go) no longer have a model, as when a free one's time is
// over. "" while they do, and when that isn't known: no listing read yet, a model of another provider, an added account
// (its listing is its own), or a listing cut short by a login that is gone. That shows only in what is left: Go lists
// nothing then, and Zen only what is free, so a model that isn't named free counts as dropped only beside a paid one.
func (d *Daemon) openCodeDelisted(account, model string) string {
	if account != "" || model == opencode.FreeFamily || !strings.HasPrefix(model, opencodeGoPrefix) && !strings.HasPrefix(model, "opencode/") {
		return ""
	}
	d.rt.openCode.mu.Lock()
	defer d.rt.openCode.mu.Unlock()
	if d.rt.openCode.listed[model] {
		return ""
	}
	provider, _, _ := strings.Cut(model, "/")
	for m := range d.rt.openCode.listed {
		if strings.HasPrefix(m, provider+"/") && (strings.HasSuffix(model, "-free") || d.rt.openCode.costs[m] == opencode.CostPaid) {
			return "OpenCode no longer lists " + model
		}
	}
	return ""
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

// dropFreeKeepPaid is a strong-tier review's chain without its free models while a paid one is left: free models are
// weak in the long tool loops of a big or risky review (a free model worked 30 minutes on a relay step and wrote
// nothing), so such a review takes the next family when the paid models are held, and a free model only when the chain
// has no paid one at all.
func (d *Daemon) dropFreeKeepPaid(chain []string, usable func(string) bool) []string {
	d.rt.openCode.mu.Lock()
	free := make(map[string]bool, len(d.rt.openCode.freeModels))
	for _, m := range d.rt.openCode.freeModels {
		free[m] = true
	}
	d.rt.openCode.mu.Unlock()
	var paid []string
	for _, m := range chain {
		if free[m] || m == opencode.FreeFamily || strings.HasSuffix(m, "-free") || (usable != nil && !usable(m)) {
			continue
		}
		paid = append(paid, m)
	}
	if len(paid) == 0 {
		return chain
	}
	return paid
}

// reviewChain is the OpenCode order for a review: the free variant of each build model first (when the listing has
// it, e.g. the cheap paid Go model → its free variant), then the build model, then the free models. A review may run on
// a free model (its quota is unknown, so it is not a builder); a worker, planner or executor never does. A free model
// the PR's diff won't fit falls to the next in the order, the paid one.
func (d *Daemon) reviewChain(kind string, chain []string) []string {
	if kind != opencode.Kind {
		return chain
	}
	d.rt.openCode.mu.Lock()
	listed := make(map[string]bool, len(d.rt.openCode.listed))
	for k, v := range d.rt.openCode.listed {
		listed[k] = v
	}
	free := append([]string(nil), d.rt.openCode.freeModels...)
	d.rt.openCode.mu.Unlock()
	var out []string
	seen := map[string]bool{}
	add := func(m string) {
		if m == "" || seen[m] || (len(listed) > 0 && !listed[m] && !d.isLocal(opencode.Kind, m)) { // a local model's provider is the launch's
			return
		}
		seen[m] = true
		out = append(out, m)
	}
	for _, m := range chain {
		if id, ok := strings.CutPrefix(m, opencodeGoPrefix); ok {
			add("opencode/" + id + "-free")
		}
		add(m)
	}
	for _, m := range free {
		add(m)
	}
	return out
}
