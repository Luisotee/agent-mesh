package settings

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"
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
	// Plans is the per-plan variant catalog: kind -> plan id -> variant. A format-1 daemon that does not
	// know it ignores the field (plain json.Unmarshal), so `format` stays 1.
	Plans map[string]map[string]PlanVariant `json:"plans,omitempty"`
	// Models is the signed model catalog: a stable model key to its description (family, fit ratings) and
	// its routes (one invoke id per CLI). A format-1 daemon that does not know it ignores the field, so
	// `format` stays 1.
	Models map[string]CatalogModel `json:"models,omitempty"`
	// MemoryOff names built-in instructions for making room for local models (the desktop app's, by id) that are
	// switched off. The list can only switch them off: what an instruction does is written in the app.
	MemoryOff []string `json:"memory_off,omitempty"`
}

// WorkKinds are the kinds of work that change or study code: what a model's breadth (how many jobs it fits)
// counts, so adding a judge kind never reorders a build or review pick.
var WorkKinds = []string{"lead", "plan", "build", "build_ui", "review", "lookup", "understand", "research"}

// JudgeKinds are the kinds of judging a model is asked for (`mesh ask --question judge_*`): a verdict on
// given material, never a change.
var JudgeKinds = []string{"judge_classify", "judge_rubric", "judge_ui", "judge_app"}

// CatalogKinds are the kinds of work a catalog cell rates a model for.
var CatalogKinds = append(append([]string{}, WorkKinds...), JudgeKinds...)

// IsJudgeKind reports whether kind is one of JudgeKinds.
func IsJudgeKind(kind string) bool {
	for _, k := range JudgeKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// CatalogRatings are the ratings a cell may carry, lowest first, with Unsuitable below Light.
var CatalogRatings = []string{"unsuitable", "light", "mid", "strong"}

// CatalogEvidence are the evidence tags a cell may carry: `mesh` is the mesh's own record of the model's jobs
// (`mesh ratings`, a paired calibration), which a feed may use only with a `min_version` that knows it.
var CatalogEvidence = []string{"measured", "practitioner", "vendor", "inference", "mesh"}

// CellEffort is a cell's effort: one effort for every size, or one per size (`light`, `mid`, `strong`).
type CellEffort struct {
	Single string
	BySize map[string]string
}

// Has reports whether the cell names an effort at all.
func (e CellEffort) Has() bool { return e.Single != "" || len(e.BySize) > 0 }

// EffortFor returns the effort for a size (`light`, `mid` or `strong`), or the single effort.
func (e CellEffort) EffortFor(size string) string {
	if len(e.BySize) > 0 {
		return e.BySize[size]
	}
	return e.Single
}

// UnmarshalJSON reads a string effort or a per-size object.
func (e *CellEffort) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		e.Single = s
		return nil
	}
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		return fmt.Errorf("effort must be a string or an object keyed by light, mid and strong")
	}
	e.BySize = m
	return nil
}

// MarshalJSON writes the single form, or the per-size object when set.
func (e CellEffort) MarshalJSON() ([]byte, error) {
	if len(e.BySize) > 0 {
		return json.Marshal(e.BySize)
	}
	return json.Marshal(e.Single)
}

// CatalogCell is one model's rating for one kind of work, with the effort it runs at, the effort a stuck
// worker steps up to (`raise`), and where the rating comes from (`evidence`).
type CatalogCell struct {
	Rating   string     `json:"rating"`
	Effort   CellEffort `json:"effort,omitempty"`
	Raise    string     `json:"raise,omitempty"`
	Evidence string     `json:"evidence,omitempty"`
}

// CatalogRoute is how one CLI reaches a model: its invoke id there, a per-kind fit change in levels for a
// weaker harness (`fit_delta`), whether only a caller who names it may use it (`named_only`), and whether
// using it bills per use from prepaid credit (`pay_per_use`: Grok Build's third-party models), which a
// default or top-tier pick may use only when that credit is configured.
type CatalogRoute struct {
	ID        string         `json:"id"`
	Aliases   []string       `json:"aliases,omitempty"`
	FitDelta  map[string]int `json:"fit_delta,omitempty"`
	NamedOnly bool           `json:"named_only,omitempty"`
	PayPerUse bool           `json:"pay_per_use,omitempty"`
	Note      string         `json:"note,omitempty"`
	// Price is this route's own list price when it differs from the model's (a vendor's markup, say).
	Price *CatalogPrice `json:"price,omitempty"`
	// Images overrides the model's `images` for this route (a gateway that strips image input). Nil takes the model's.
	Images *bool `json:"images,omitempty"`
}

// CatalogWebapp is a model as a web chat app's picker names it: the visible label the courier chooses (never a
// selector), and, when the picker's effort or thinking choice differs from the catalog's names, a note for the recipe.
type CatalogWebapp struct {
	Label string `json:"label"`
	Note  string `json:"note,omitempty"`
	// FitDelta raises or lowers this app's fit for a kind, as a route's does (−3..3, clamped to the ratings), without
	// touching the shared catalog cell the CLI copy of the model rates by.
	FitDelta map[string]int `json:"fit_delta,omitempty"`
}

// CatalogPrice is a model's list price in US dollars per million tokens (input, output, cache reads), with where it
// was read and when. Free marks a model that costs nothing anywhere (a free stealth model), so the check of the feed
// does not take its zero price for a missing one.
type CatalogPrice struct {
	In        float64 `json:"in"`
	Out       float64 `json:"out"`
	CacheRead float64 `json:"cache_read"`
	Free      bool    `json:"free,omitempty"`
	Source    string  `json:"source,omitempty"`
	AsOf      string  `json:"as_of,omitempty"`
}

// Task shape: the tokens one task takes, the same for every model and CLI (docs/cost-research/tokens-2026-12.md,
// rounded): what a list price is turned into a task's cost by.
const (
	TaskInputM     = 0.25
	TaskOutputM    = 0.03
	TaskCacheReadM = 10.0
)

// TaskCost is the list price of one task at this price.
func (p CatalogPrice) TaskCost() float64 {
	return p.In*TaskInputM + p.Out*TaskOutputM + p.CacheRead*TaskCacheReadM
}

// CatalogModel is one catalog entry: a stable key (not any CLI's id), its vendor family, its fit per kind
// and its routes per CLI. A kind missing from Fit counts as `light`.
type CatalogModel struct {
	Family string                  `json:"family,omitempty"`
	AsOf   string                  `json:"as_of,omitempty"`
	Fit    map[string]CatalogCell  `json:"fit,omitempty"`
	Note   string                  `json:"note,omitempty"`
	Routes map[string]CatalogRoute `json:"routes,omitempty"`
	// Webapps is where a web chat app (`webapps.sites`) offers this model: a site name to the label its model picker
	// shows. The ratings in Fit rank it for a courier's job; a model with no entry for a site is never picked there.
	Webapps map[string]CatalogWebapp `json:"webapps,omitempty"`
	// Price is the model's list price at its vendor (a route may carry its own).
	Price *CatalogPrice `json:"price,omitempty"`
	// Images is whether the model takes image input (a `mesh llm` call with images). Nil is unknown, which counts as no.
	Images *bool `json:"images,omitempty"`
	// Local is the old form of a local model (a pin's server, before `local.engines`): read only so the daemon can
	// move it to `local.engines` and `routes.local`, and refused in a new pin.
	Local *CatalogLocal `json:"local,omitempty"`
}

// CatalogLocal is how the daemon reaches a local model's OpenAI-compatible server: its base URL, the URL it asks
// whether the model is loaded, the id the server knows the model by, the model's limits and inputs, the efforts it
// takes, and how many agents may run on it at once (its server's parallel slots).
type CatalogLocal struct {
	BaseURL   string   `json:"base_url"`
	HealthURL string   `json:"health_url,omitempty"`
	ServedID  string   `json:"served_id,omitempty"`
	Context   int      `json:"context,omitempty"`
	Output    int      `json:"output,omitempty"`
	Images    bool     `json:"images,omitempty"`
	Efforts   []string `json:"efforts,omitempty"`
	MaxAgents int      `json:"max_agents,omitempty"`
}

// Slots is how many agents may run on the model at once: max_agents, at least one.
func (l CatalogLocal) Slots() int {
	if l.MaxAgents < 1 {
		return 1
	}
	return l.MaxAgents
}

// OnHost reports whether the server is on this machine itself (a loopback address or `localhost`): only then is
// the model trusted as private. A LAN server is reached in plain HTTP with no key, so anyone on that network could
// read its prompts or answer for it: it is routed and free, but trusted no more than a free model.
func (l CatalogLocal) OnHost() bool {
	u, err := url.Parse(l.BaseURL)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Health is the URL a probe reads: health_url, else the base URL's `/models`.
func (l CatalogLocal) Health() string {
	if l.HealthURL != "" {
		return l.HealthURL
	}
	return strings.TrimRight(l.BaseURL, "/") + "/models"
}

// checkLocal validates a local model's server: an http(s) URL on a loopback or private address (the machine, its
// LAN or the user's tailnet), so a model marked local, and trusted as private, never sends a prompt off them.
func checkLocal(key string, m CatalogModel) error {
	l := m.Local
	route, ok := m.Routes["opencode"]
	provider, model, slash := strings.Cut(route.ID, "/")
	name := strings.TrimPrefix(provider, LocalProviderPrefix)
	if !ok || !slash || !strings.HasPrefix(provider, LocalProviderPrefix) || name == "" || model == "" ||
		strings.ContainsAny(route.ID, " \t\n") {
		return fmt.Errorf("models[%q].local needs an opencode route whose id is `%s<name>/<model>`", key, LocalProviderPrefix)
	}
	urls := []string{l.BaseURL}
	if l.HealthURL != "" {
		urls = append(urls, l.HealthURL)
	}
	for _, u := range urls {
		if err := privateURL(u); err != nil {
			return fmt.Errorf("models[%q].local: %w", key, err)
		}
	}
	if l.Context < 0 || l.Output < 0 || l.MaxAgents < 0 || l.MaxAgents > 16 {
		return fmt.Errorf("models[%q].local: context and output are token counts, max_agents 1 to 16", key)
	}
	for _, e := range l.Efforts {
		if !slices.Contains([]string{"none", "low", "medium", "high", "xhigh", "max"}, e) {
			return fmt.Errorf("models[%q].local.efforts names %q: none, low, medium, high, xhigh or max", key, e)
		}
	}
	return nil
}

// privateURL refuses a URL that is not http(s) to a loopback, private (RFC 1918, ULA) or CGNAT (tailnet) address,
// or `localhost`. Link-local is refused: on a cloud VM it is the metadata service. A host name other than localhost is refused: it could resolve anywhere.
func privateURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%q is no http(s) URL", raw)
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("%q names a host, not an address: give the server's IP (loopback, private or tailnet) so nothing leaves the machine or the LAN", raw)
	}
	_, cgnat, _ := net.ParseCIDR("100.64.0.0/10")
	if ip.IsLoopback() || ip.IsPrivate() || cgnat.Contains(ip) {
		return nil
	}
	return fmt.Errorf("%q is a public address: a local model's server must be on the machine, the LAN or the tailnet", raw)
}

// PlanVariant is one subscription plan's difference from the maintainers' base: only keys of its own kind,
// plus the plan's note (the `plans.<kind>` text `mesh brief` prints), and the jobs a default pick may use
// the CLI for on this plan (nil: all jobs; an empty list: none by default).
type PlanVariant struct {
	Label    string         `json:"label"`
	Note     string         `json:"note,omitempty"`
	Settings map[string]any `json:"settings,omitempty"`
	Jobs     []string       `json:"jobs,omitzero"`
	// JobsWhen narrows Jobs when the host's plan for another CLI is a named one: other kind -> that
	// kind's plan id -> the jobs that then apply instead of Jobs. Several matches intersect. It exists
	// for a combination of plans, such as a small agy plan kept for the lead while OpenCode Go (which
	// has no good cheap strong model) takes reviews, asks and research.
	JobsWhen map[string]map[string][]string `json:"jobs_when,omitempty"`
	// Fee is the plan's monthly fee in US dollars; Covers is how many times its fee the plan's quota is worth at
	// list price (0: not known, 30 assumed). Pools are the plan's separately metered pools, each with its own
	// multiple and the catalog model keys that draw from it. PayPerUse names the catalog model keys this plan bills
	// at list price outside its quota. Fallback marks the variant a host that names none is taken to have when the
	// CLI's meter has readings. Source and AsOf say where the figures were read and when.
	Fee       float64    `json:"fee,omitempty"`
	Covers    float64    `json:"covers,omitempty"`
	Pools     []PlanPool `json:"pools,omitempty"`
	PayPerUse []string   `json:"pay_per_use,omitempty"`
	Fallback  bool       `json:"fallback,omitempty"`
	// Free marks a plan with no fee whose pool is still metered: a route it covers (not pay per use) costs nothing
	// to the ranking, while the pool's reserve and holds still stop it. Older daemons ignore the field.
	Free   bool   `json:"free,omitempty"`
	Source string `json:"source,omitempty"`
	AsOf   string `json:"as_of,omitempty"`
}

// PlanPool is one separately metered pool of a plan: its name, its multiple of the fee (0: the plan's), and the
// catalog model keys that draw from it.
type PlanPool struct {
	Name   string   `json:"name"`
	Covers float64  `json:"covers,omitempty"`
	Models []string `json:"models"`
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
	if d.Plans == nil {
		d.Plans = map[string]map[string]PlanVariant{}
	}
	if d.Models == nil {
		d.Models = map[string]CatalogModel{}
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

// EmbeddedPlans returns the built-in plan catalog (kind -> plan id -> variant).
func EmbeddedPlans() map[string]map[string]PlanVariant { return embedded.Plans }

// EmbeddedModels returns the built-in model catalog (model key -> entry).
func EmbeddedModels() map[string]CatalogModel { return embedded.Models }

// checkCatalogCell validates one fit cell. Strict (a feed cell) requires a rating and an evidence tag and,
// unless the rating is unsuitable, an effort; a user pin cell may name only some fields, but every field it
// names must be known.
func checkCatalogCell(model, kind string, c CatalogCell, strict bool) error {
	where := fmt.Sprintf("chains: models[%q].fit[%q]", model, kind)
	if c.Rating != "" && !slices.Contains(CatalogRatings, c.Rating) {
		return fmt.Errorf("%s names rating %q: one of %s", where, c.Rating, strings.Join(CatalogRatings, ", "))
	}
	if strict && c.Rating == "" {
		return fmt.Errorf("%s has no rating", where)
	}
	if c.Effort.Has() {
		if len(c.Effort.BySize) > 0 {
			for _, size := range []string{"light", "mid", "strong"} {
				e, ok := c.Effort.BySize[size]
				if !ok {
					return fmt.Errorf("%s effort by size must name light, mid and strong (missing %s)", where, size)
				}
				if !slices.Contains(Efforts, e) {
					return fmt.Errorf("%s effort[%s] names %q: one of %s", where, size, e, strings.Join(Efforts, ", "))
				}
			}
			for size := range c.Effort.BySize {
				if size != "light" && size != "mid" && size != "strong" {
					return fmt.Errorf("%s effort names size %q: light, mid or strong", where, size)
				}
			}
		} else if !slices.Contains(Efforts, c.Effort.Single) {
			return fmt.Errorf("%s effort names %q: one of %s", where, c.Effort.Single, strings.Join(Efforts, ", "))
		}
	} else if strict && c.Rating != "unsuitable" {
		return fmt.Errorf("%s has no effort", where)
	}
	if c.Raise != "" && !slices.Contains(Efforts, c.Raise) {
		return fmt.Errorf("%s raise names %q: one of %s", where, c.Raise, strings.Join(Efforts, ", "))
	}
	if c.Evidence != "" && !slices.Contains(CatalogEvidence, c.Evidence) {
		return fmt.Errorf("%s evidence names %q: one of %s", where, c.Evidence, strings.Join(CatalogEvidence, ", "))
	}
	if strict && c.Evidence == "" {
		return fmt.Errorf("%s has no evidence tag", where)
	}
	return nil
}

// checkCatalog validates a model catalog whole: known kinds and CLIs, known ratings, efforts and evidence
// tags, and sane fit deltas. It is the one check both the feed and a `models.pins` value pass (pins leniently).
func checkCatalog(models map[string]CatalogModel) error {
	return validateCatalog(models, true)
}

func validateCatalog(models map[string]CatalogModel, strict bool) error {
	for key, m := range models {
		if strings.TrimSpace(key) == "" {
			return fmt.Errorf("chains: models has an empty model key")
		}
		for kind, c := range m.Fit {
			if !slices.Contains(CatalogKinds, kind) {
				return fmt.Errorf("chains: models[%q].fit names kind %q: one of %s", key, kind, strings.Join(CatalogKinds, ", "))
			}
			if err := checkCatalogCell(key, kind, c, strict); err != nil {
				return err
			}
		}
		if m.Local != nil {
			// A local model is this host's own: the signed feed, which every host follows, never names one.
			if strict {
				return fmt.Errorf("chains: models[%q] is marked local: only a host's `models.pins` may", key)
			}
			if err := checkLocal(key, m); err != nil {
				return err
			}
		}
		if strict && len(m.Routes) == 0 {
			return fmt.Errorf("chains: models[%q] has no routes", key)
		}
		if err := checkPrice(fmt.Sprintf("chains: models[%q].price", key), m.Price, strict); err != nil {
			return err
		}
		for site, w := range m.Webapps {
			if strings.TrimSpace(site) == "" || strings.TrimSpace(w.Label) == "" && strict {
				return fmt.Errorf("chains: models[%q].webapps[%q] names no site or no picker label", key, site)
			}
			for kind, delta := range w.FitDelta {
				if !slices.Contains(CatalogKinds, kind) {
					return fmt.Errorf("chains: models[%q].webapps[%q].fit_delta names kind %q: one of %s", key, site, kind, strings.Join(CatalogKinds, ", "))
				}
				if delta < -3 || delta > 3 {
					return fmt.Errorf("chains: models[%q].webapps[%q].fit_delta[%q] = %d: between -3 and 3", key, site, kind, delta)
				}
			}
		}
		for cli, rt := range m.Routes {
			if err := checkPrice(fmt.Sprintf("chains: models[%q].routes[%q].price", key, cli), rt.Price, strict); err != nil {
				return err
			}
			// The feed prices every paid route a default pick may take: one with no price would rank as unknown cost,
			// after every priced one, which no maintainer means. A named-only route is never ranked.
			if strict && cli != LocalRoute && !rt.NamedOnly && !strings.HasSuffix(rt.ID, "-free") {
				p := rt.Price
				if p == nil {
					p = m.Price
				}
				if p == nil || (!p.Free && p.TaskCost() <= 0) {
					return fmt.Errorf("chains: models[%q].routes[%q] (%s) is a paid route with no price: give the model or the route a `price`", key, cli, rt.ID)
				}
			}
			if !slices.Contains(AgentKinds, cli) && cli != LocalRoute {
				return fmt.Errorf("chains: models[%q].routes names CLI %q: one of %s, or %s", key, cli, strings.Join(AgentKinds, ", "), LocalRoute)
			}
			// A pin may patch one route field (say fit_delta) without re-naming the id the feed
			// route already has, so only a strict catalog (the feed) must name every route's id.
			if strict && strings.TrimSpace(rt.ID) == "" {
				return fmt.Errorf("chains: models[%q].routes[%q] has no id", key, cli)
			}
			for _, al := range rt.Aliases {
				if strings.TrimSpace(al) == "" || strings.ContainsAny(al, " \t\n") {
					return fmt.Errorf("chains: models[%q].routes[%q].aliases names %q: non-empty model id with no spaces", key, cli, al)
				}
			}
			for kind, delta := range rt.FitDelta {
				if !slices.Contains(CatalogKinds, kind) {
					return fmt.Errorf("chains: models[%q].routes[%q].fit_delta names kind %q: one of %s", key, cli, kind, strings.Join(CatalogKinds, ", "))
				}
				if delta < -3 || delta > 3 {
					return fmt.Errorf("chains: models[%q].routes[%q].fit_delta[%q] = %d: between -3 and 3", key, cli, kind, delta)
				}
			}
		}
	}
	return nil
}

// checkPrice refuses a negative or non-finite price or a bad date and, in the feed (strict), a price with no
// source: a host's pin may price a model without one.
func checkPrice(where string, p *CatalogPrice, strict bool) error {
	if p == nil {
		return nil
	}
	if strict && strings.TrimSpace(p.Source) == "" {
		return fmt.Errorf("%s has no source: say where the price was read", where)
	}
	for _, v := range []float64{p.In, p.Out, p.CacheRead} {
		if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return fmt.Errorf("%s: prices are dollars per million tokens, 0 or more", where)
		}
	}
	if p.AsOf != "" {
		if _, err := time.Parse("2006-01-02", p.AsOf); err != nil {
			return fmt.Errorf("%s.as_of %q: a date, YYYY-MM-DD", where, p.AsOf)
		}
	}
	return nil
}

// PriceAgeLimit is how old a feed price may be before `meshd --check-defaults` warns: prices change, and a stale one
// misranks quietly.
const PriceAgeLimit = 90 * 24 * time.Hour

// EmbeddedPriceWarnings are the built-in feed's prices and plan figures older than PriceAgeLimit at now, or with no
// date or source, one line each (a warning: the check still passes).
func EmbeddedPriceWarnings(now time.Time) []string {
	var out []string
	look := func(where string, src, asOf string) {
		if src == "" {
			out = append(out, where+" has no source")
		}
		t, err := time.Parse("2006-01-02", asOf)
		switch {
		case asOf == "" || err != nil:
			out = append(out, where+" has no date (as_of)")
		case now.Sub(t) > PriceAgeLimit:
			out = append(out, fmt.Sprintf("%s was read %s, over %d days ago: re-check it", where, asOf, int(PriceAgeLimit.Hours()/24)))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(embedded.Models)) {
		m := embedded.Models[key]
		if m.Price != nil && !m.Price.Free {
			look(fmt.Sprintf("models[%q].price", key), m.Price.Source, m.Price.AsOf)
		}
		for _, cli := range slices.Sorted(maps.Keys(m.Routes)) {
			if p := m.Routes[cli].Price; p != nil && !p.Free {
				look(fmt.Sprintf("models[%q].routes[%q].price", key, cli), p.Source, p.AsOf)
			}
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(embedded.Plans)) {
		for _, id := range slices.Sorted(maps.Keys(embedded.Plans[kind])) {
			if v := embedded.Plans[kind][id]; v.Fee > 0 {
				look(fmt.Sprintf("plans.%s.%s", kind, id), v.Source, v.AsOf)
			}
		}
	}
	return out
}

// checkCatalogPins validates a `models.pins` value: a catalog-shaped object merged over the feed catalog.
func checkCatalogPins(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("models.pins must be a JSON object from a model to its fit and routes pins")
	}
	var m map[string]CatalogModel
	if err := json.Unmarshal(b, &m); err != nil {
		return fmt.Errorf("models.pins must be a JSON object from a model to its fit and routes pins")
	}
	if err := validateCatalog(m, false); err != nil {
		return err
	}
	return nil
}

// checkPrefer validates `models.prefer`: an object from a kind to a list of families.
func checkPrefer(v any) error {
	m, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("models.prefer must be a JSON object from a kind to a list of families")
	}
	for kind, x := range m {
		if !slices.Contains(CatalogKinds, kind) {
			return fmt.Errorf("models.prefer names kind %q: one of %s", kind, strings.Join(CatalogKinds, ", "))
		}
		l, ok := x.([]any)
		if !ok {
			return fmt.Errorf("models.prefer[%q] must be a list of families", kind)
		}
		for _, c := range l {
			if s, ok := c.(string); !ok || strings.TrimSpace(s) == "" {
				return fmt.Errorf("models.prefer[%q] must name families", kind)
			}
		}
	}
	return nil
}

// checkRoutingOrder validates `routing.order`: an object from a kind or kind.size to a list of model keys.
func checkRoutingOrder(v any) error {
	m, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("routing.order must be a JSON object from a kind to a list of model keys")
	}
	for key, x := range m {
		kind, size, hasSize := strings.Cut(key, ".")
		if !slices.Contains(CatalogKinds, kind) || (hasSize && size != "light" && size != "mid" && size != "strong") {
			return fmt.Errorf("routing.order names %q: a kind (%s) or kind.size (light, mid, strong)", key, strings.Join(CatalogKinds, ", "))
		}
		l, ok := x.([]any)
		if !ok {
			return fmt.Errorf("routing.order[%q] must be a list of model keys", key)
		}
		for _, c := range l {
			if s, ok := c.(string); !ok || strings.TrimSpace(s) == "" {
				return fmt.Errorf("routing.order[%q] must name model keys", key)
			}
		}
	}
	return nil
}

// checkKindList validates a kind-list setting (routing.free_first, routing.narrow_first): a list of kinds.
func checkKindList(key string) func(any) error {
	return func(v any) error {
		l, _ := v.([]any)
		for _, x := range l {
			s, _ := x.(string)
			if !slices.Contains(CatalogKinds, s) {
				return fmt.Errorf("%s names %q: one of %s", key, s, strings.Join(CatalogKinds, ", "))
			}
		}
		return nil
	}
}

// PlanJobs are the jobs a plan variant (or `agents.kind_jobs`) may allow a CLI for on a default pick.
var PlanJobs = []string{"plan", "build", "review", "ask", "research"}

// ValidJob reports whether job is one a variant or `agents.kind_jobs` may name.
func ValidJob(job string) bool {
	for _, j := range PlanJobs {
		if j == job {
			return true
		}
	}
	return false
}

// KeyKind is the CLI a setting key belongs to: `tiers.<kind>.*`, `roles.<role>.<kind>.*` or
// `plans.<kind>` (not `plans.<kind>.id`, a host fact). "" for a cross-CLI or other key. A plan variant
// may only hold keys of its own kind, so variants of different CLIs never touch the same key.
func KeyKind(key string) string {
	parts := strings.Split(key, ".")
	switch {
	case len(parts) >= 2 && parts[0] == "tiers":
		return parts[1]
	case len(parts) >= 4 && parts[0] == "roles":
		return parts[2]
	case len(parts) == 2 && parts[0] == "plans":
		return parts[1]
	}
	return ""
}

// checkPlanCatalog validates a feed document's `plans` catalog against s, whole-or-nothing like the
// settings: every kind and variant named, every held key a key of that kind (or the kind's `plans.<kind>`
// note) that passes its leaf's Check and is not an emptied chain, and jobs only known ones. It returns
// the catalog with each value checked (normalized), so the daemon can apply it as-is.
func checkPlanCatalog(plans map[string]map[string]PlanVariant, s *Schema) (map[string]map[string]PlanVariant, error) {
	out := map[string]map[string]PlanVariant{}
	for kind, variants := range plans {
		known := false
		for _, k := range PlanKinds {
			if k == kind {
				known = true
			}
		}
		if !known {
			return nil, fmt.Errorf("chains: plans names unknown CLI %q", kind)
		}
		vo := map[string]PlanVariant{}
		for id, v := range variants {
			if strings.TrimSpace(id) == "" {
				return nil, fmt.Errorf("chains: plans.%s has an empty plan id", kind)
			}
			if strings.TrimSpace(v.Label) == "" {
				return nil, fmt.Errorf("chains: plans.%s.%s has no label", kind, id)
			}
			if v.Fee < 0 || v.Covers < 0 {
				return nil, fmt.Errorf("chains: plans.%s.%s: fee and covers are 0 or more", kind, id)
			}
			for _, pool := range v.Pools {
				if strings.TrimSpace(pool.Name) == "" || len(pool.Models) == 0 || pool.Covers < 0 {
					return nil, fmt.Errorf("chains: plans.%s.%s pools: each pool has a name, its models and a covers of 0 or more", kind, id)
				}
			}
			for _, j := range v.Jobs {
				if !ValidJob(j) {
					return nil, fmt.Errorf("chains: plans.%s.%s jobs names %q: one of %s", kind, id, j, strings.Join(PlanJobs, ", "))
				}
			}
			for otherKind, byID := range v.JobsWhen {
				if otherKind == kind {
					return nil, fmt.Errorf("chains: plans.%s.%s jobs_when names its own kind %q (Jobs already scopes this plan)", kind, id, otherKind)
				}
				known := false
				for _, k := range PlanKinds {
					if k == otherKind {
						known = true
					}
				}
				if !known {
					return nil, fmt.Errorf("chains: plans.%s.%s jobs_when names unknown CLI %q", kind, id, otherKind)
				}
				for otherID, jobs := range byID {
					if _, ok := plans[otherKind][otherID]; !ok {
						return nil, fmt.Errorf("chains: plans.%s.%s jobs_when names %s plan %q, which the catalog does not have", kind, id, otherKind, otherID)
					}
					for _, j := range jobs {
						if !ValidJob(j) {
							return nil, fmt.Errorf("chains: plans.%s.%s jobs_when[%s=%s] names %q: one of %s", kind, id, otherKind, otherID, j, strings.Join(PlanJobs, ", "))
						}
					}
				}
			}
			settings := map[string]any{}
			for key, val := range v.Settings {
				l, ok := s.Lookup(key)
				if !ok {
					return nil, fmt.Errorf("chains: plans.%s.%s names unknown setting %q", kind, id, key)
				}
				if key == "plans."+kind+".id" {
					return nil, fmt.Errorf("chains: plans.%s.%s may not set %q (a host fact, not the maintainers')", kind, id, key)
				}
				if KeyKind(key) != kind {
					return nil, fmt.Errorf("chains: plans.%s.%s holds %q, which is not a %s setting (a variant changes only its own CLI's keys, plus its note)", kind, id, key, kind)
				}
				if !l.Feed && key != "plans."+kind {
					return nil, fmt.Errorf("chains: plans.%s.%s holds %q, which is not a maintainers' setting", kind, id, key)
				}
				cv, err := Check(l, val)
				if err != nil {
					return nil, fmt.Errorf("chains: plans.%s.%s: %w", kind, id, err)
				}
				if isEmptyList(cv) {
					return nil, fmt.Errorf("chains: plans.%s.%s empties %s; a variant may not empty a chain", kind, id, key)
				}
				settings[key] = cv
			}
			v.Settings = settings
			vo[id] = v
		}
		out[kind] = vo
	}
	return out, nil
}

// checkKindJobs validates `agents.kind_jobs`: a JSON object from a CLI to a list of jobs.
func checkKindJobs(v any) error {
	m, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("agents.kind_jobs must be a JSON object from a CLI to a list of jobs (%s)", strings.Join(PlanJobs, ", "))
	}
	for kind, x := range m {
		known := false
		for _, k := range AgentKinds {
			if k == kind {
				known = true
			}
		}
		if !known {
			return fmt.Errorf("agents.kind_jobs names %q: one of %s", kind, strings.Join(AgentKinds, ", "))
		}
		l, ok := x.([]any)
		if !ok {
			return fmt.Errorf("agents.kind_jobs[%q] must be a list of jobs (%s)", kind, strings.Join(PlanJobs, ", "))
		}
		for _, j := range l {
			s, _ := j.(string)
			if !ValidJob(s) {
				return fmt.Errorf("agents.kind_jobs[%q] names %q: one of %s", kind, s, strings.Join(PlanJobs, ", "))
			}
		}
	}
	return nil
}

// ValidateFeed checks a fetched document whole-or-nothing against s: every named key must exist, be feed-eligible
// and pass its leaf's Check, and a list the built-in has non-empty must stay non-empty. Unknown keys are skipped
// by the caller before validation if it prefers; here an unknown key is an error only when strict is set, so the
// daemon can validate an older daemon's view. Returns the checked values by key.
func ValidateFeed(d FeedDoc, s *Schema, strict bool) (map[string]any, error) {
	vals, _, _, err := ValidateFeedFull(d, s, strict)
	return vals, err
}

// ValidateFeedFull is ValidateFeed plus the checked plan and model catalogs.
func ValidateFeedFull(d FeedDoc, s *Schema, strict bool) (map[string]any, map[string]map[string]PlanVariant, map[string]CatalogModel, error) {
	out := map[string]any{}
	for k, v := range d.Settings {
		l, ok := s.Lookup(k)
		if !ok {
			if strict {
				return nil, nil, nil, fmt.Errorf("chains: unknown setting %q", k)
			}
			continue
		}
		if !l.Feed {
			return nil, nil, nil, fmt.Errorf("chains: %q is not a maintainers' setting", k)
		}
		cv, err := Check(l, v)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("chains: %w", err)
		}
		if isNonEmptyList(FeedDefault(k, nil)) && isEmptyList(cv) {
			return nil, nil, nil, fmt.Errorf("chains: %s must not be emptied", k)
		}
		out[k] = cv
	}
	facts, err := checkModelFacts(d.Facts)
	if err != nil {
		return nil, nil, nil, err
	}
	if l, ok := s.Lookup("models.facts"); ok && l.Feed {
		out["models.facts"] = facts
	}
	plans, err := checkPlanCatalog(d.Plans, s)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := checkCatalog(d.Models); err != nil {
		return nil, nil, nil, err
	}
	return out, plans, d.Models, nil
}

// EffortJobs are the jobs `models.efforts` may name. They are the daemon's effort jobs, kept apart from
// PlanJobs (the jobs a plan variant lets a CLI be picked for).
var EffortJobs = []string{"plan", "build", "build_ui", "trivial", "review", "review_small", "review_large", "review_risky", "research",
	"judge_classify", "judge_rubric", "judge_ui", "judge_app"}

// ValidEffortJob reports whether job is one `models.efforts` may name.
func ValidEffortJob(job string) bool {
	for _, j := range EffortJobs {
		if j == job {
			return true
		}
	}
	return false
}

// checkEfforts validates `models.efforts`: an object from a model to an object from a job to an effort
// (or `skip`). A level outside the model's `levels` fact (the built-in feed's) is rejected when it has one.
func checkEfforts(v any) error {
	m, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("models.efforts must be a JSON object from a model to its effort per job")
	}
	for model, jv := range m {
		if strings.TrimSpace(model) == "" {
			return fmt.Errorf("models.efforts has an empty model name")
		}
		jobs, ok := jv.(map[string]any)
		if !ok {
			return fmt.Errorf("models.efforts[%q] must be an object from a job to an effort", model)
		}
		var levels []string
		if f, ok := FeedFacts()[model].(map[string]any); ok {
			if l, ok := f["levels"].([]any); ok {
				for _, c := range l {
					if s, ok := c.(string); ok {
						levels = append(levels, s)
					}
				}
			}
		}
		for job, ev := range jobs {
			if !ValidEffortJob(job) {
				return fmt.Errorf("models.efforts[%q] names job %q: one of %s", model, job, strings.Join(EffortJobs, ", "))
			}
			s, ok := ev.(string)
			if !ok || (s != "skip" && !slices.Contains(Efforts, s)) {
				return fmt.Errorf("models.efforts[%q][%q] names %v: one of %s, or skip", model, job, ev, strings.Join(Efforts, ", "))
			}
			if s != "skip" && len(levels) > 0 && !slices.Contains(levels, s) {
				return fmt.Errorf("models.efforts[%q][%q] = %s: the model offers only %s (`models.facts` levels)", model, job, s, strings.Join(levels, ", "))
			}
		}
	}
	return nil
}

var peakDays = map[string]int{"Mon": 0, "Tue": 1, "Wed": 2, "Thu": 3, "Fri": 4, "Sat": 5, "Sun": 6}

// validPeakWindow reports whether s is a window like "Mon-Fri 01:00-04:00" (or a single day, "Wed 01:00-04:00").
func validPeakWindow(s string) bool {
	day, rest, ok := strings.Cut(s, " ")
	if !ok || rest == "" {
		return false
	}
	lo, hi, ok := strings.Cut(rest, "-")
	if !ok {
		return false
	}
	parse := func(t string) (int, bool) {
		var hv, mv int
		p, err := fmt.Sscanf(t, "%d:%d", &hv, &mv)
		if err != nil || p != 2 || len(t) != 5 || t[2] != ':' || hv < 0 || hv > 23 || mv < 0 || mv > 59 {
			return 0, false
		}
		return hv*60 + mv, true
	}
	loM, ok1 := parse(lo)
	hiM, ok2 := parse(hi)
	if !ok1 || !ok2 || loM >= hiM { // no overnight or empty windows: a range that never holds
		return false
	}
	start, end, ok := strings.Cut(day, "-")
	if !ok {
		_, isDay := peakDays[day]
		return isDay
	}
	ai, a := peakDays[start]
	bi, b := peakDays[end]
	return a && b && ai <= bi // no wraparound day ranges ("Fri-Mon" would never hold)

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
			case "levels":
				l, ok := x.([]any)
				if !ok || len(l) == 0 {
					return nil, fmt.Errorf("models.facts[%q][\"levels\"] must be a non-empty list of efforts", model)
				}
				for _, c := range l {
					s, ok := c.(string)
					if !ok || !slices.Contains(Efforts, s) {
						return nil, fmt.Errorf("models.facts[%q][\"levels\"] names %v: one of %s", model, c, strings.Join(Efforts, ", "))
					}
				}
			case "peak_utc":
				l, ok := x.([]any)
				if !ok {
					return nil, fmt.Errorf("models.facts[%q][\"peak_utc\"] must be a list of \"Mon-Fri 01:00-04:00\" windows", model)
				}
				for _, c := range l {
					s, ok := c.(string)
					if !ok || !validPeakWindow(s) {
						return nil, fmt.Errorf("models.facts[%q][\"peak_utc\"] names %v: a window like \"Mon-Fri 01:00-04:00\"", model, c)
					}
				}
			case "min_output":
				switch n := x.(type) {
				case float64:
					if n <= 0 {
						return nil, fmt.Errorf("models.facts[%q][\"min_output\"] must be positive", model)
					}
				default:
					return nil, fmt.Errorf("models.facts[%q][\"min_output\"] must be a number", model)
				}
			default:
				return nil, fmt.Errorf("models.facts[%q] names %q: one of trains, zdr, hosted_in, vendor, levels, peak_utc, min_output", model, k)
			}
		}
	}
	return v, nil
}

// EmbeddedMemoryOff is the built-in layer's `memory_off`.
func EmbeddedMemoryOff() []string {
	var doc FeedDoc
	if json.Unmarshal(embeddedChains, &doc) != nil {
		return nil
	}
	return doc.MemoryOff
}
