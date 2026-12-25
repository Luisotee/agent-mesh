package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// OpenCode Go's model watch: a daily (and at-start) check of the Go catalog
// (`GET https://opencode.ai/inference/go/v1/models`) and the free `opencode/`
// models, with the last good reading in the state dir (`go-models.json`). One
// check that finds changes tells the user and the roots once: added or removed
// models, price, cap (context, output, monthly usage) or peak-multiplier
// changes, a free promo that ended, and training or retention changes. A fetch
// that fails is only logged and retried next time, never a notice.

const (
	goModelsURL       = "https://opencode.ai/inference/go/v1/models"
	goWatchNoticeMeta = "go_watch_notice"
	goWatchEveryDef   = 24 * time.Hour
)

// goWatched is one Go catalog model's watched fields: its price per 1M tokens,
// its caps, its peak-multiplier schedule (normalized, not the raw hash), and
// its Go flags (training, zero-data-retention, limited regions, featured).
type goWatched struct {
	In       float64        `json:"in"`
	Out      float64        `json:"out"`
	Cache    float64        `json:"cache,omitempty"`
	HasCache bool           `json:"has_cache,omitempty"`
	Context  int            `json:"context,omitempty"`
	Output   int            `json:"output,omitempty"`
	Monthly  map[string]any `json:"monthly,omitempty"`
	Training bool           `json:"training"`
	ZDR      bool           `json:"zdr"`
	// HasTraining/HasZDR say the catalog stated the field: an absent `go` object parses as false, which must
	// not be read as "known not to train" over a feed entry that says otherwise (pickfilter's factsFor).
	HasTraining bool   `json:"has_training,omitempty"`
	HasZDR      bool   `json:"has_zdr,omitempty"`
	Peak        string `json:"peak,omitempty"`
}

// goWatchSnapshot is the last good watch reading on disk.
type goWatchSnapshot struct {
	At     int64                `json:"at"`
	Models map[string]goWatched `json:"models,omitempty"`
	Free   []string             `json:"free,omitempty"`
}

// fetchGoCatalog reads the Go model catalog. Errors name the URL and status only.
func (d *Daemon) fetchGoCatalog(ctx context.Context) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, goModelsURL, nil)
	if err != nil {
		return nil, err
	}
	res, err := d.goHTTPClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", goModelsURL, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: HTTP %d", goModelsURL, res.StatusCode)
	}
	return io.ReadAll(io.LimitReader(res.Body, 4<<20))
}

// parseGoCatalog reads the catalog body into the watched fields, keyed by the
// `opencode-go/<id>` model name the rest of the daemon uses.
func parseGoCatalog(body []byte) (map[string]goWatched, error) {
	var doc struct {
		Data []struct {
			ID    string `json:"id"`
			Limit struct {
				Context int `json:"context"`
				Output  int `json:"output"`
			} `json:"limit"`
			Cost struct {
				Text struct {
					Input struct {
						Price float64 `json:"price"`
						Cache *struct {
							Read *float64 `json:"read"`
						} `json:"cache"`
					} `json:"input"`
					Output struct {
						Price float64 `json:"price"`
					} `json:"output"`
				} `json:"text"`
				Multipliers []struct {
					When   any     `json:"when"`
					Factor float64 `json:"factor"`
				} `json:"multipliers"`
			} `json:"cost"`
			Go struct {
				MonthlyUsage map[string]any `json:"monthly_usage"`
				Training     *bool          `json:"training"`
				ZDR          *bool          `json:"zdr"`
			} `json:"go"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, err
	}
	out := make(map[string]goWatched, len(doc.Data))
	for _, m := range doc.Data {
		if m.ID == "" {
			continue
		}
		w := goWatched{
			In: m.Cost.Text.Input.Price, Out: m.Cost.Text.Output.Price,
			Context: m.Limit.Context, Output: m.Limit.Output,
			Monthly: m.Go.MonthlyUsage,
		}
		if m.Go.Training != nil {
			w.Training, w.HasTraining = *m.Go.Training, true
		}
		if m.Go.ZDR != nil {
			w.ZDR, w.HasZDR = *m.Go.ZDR, true
		}
		if m.Cost.Text.Input.Cache != nil && m.Cost.Text.Input.Cache.Read != nil {
			w.Cache = *m.Cost.Text.Input.Cache.Read
			w.HasCache = true
		}
		w.Peak = normalizePeak(m.Cost.Multipliers)
		out[opencodeGoPrefix+m.ID] = w
	}
	return out, nil
}

// canonJSON is a value's canonical form: maps with sorted keys, slices sorted
// by their own canonical form, so the same schedule compares equal whatever
// order the catalog listed its windows and factors in.
func canonJSON(v any) string {
	switch t := v.(type) {
	case nil:
		return "null"
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var sb strings.Builder
		sb.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				sb.WriteByte(',')
			}
			kb, _ := json.Marshal(k)
			sb.Write(kb)
			sb.WriteByte(':')
			sb.WriteString(canonJSON(t[k]))
		}
		sb.WriteByte('}')
		return sb.String()
	case []any:
		parts := make([]string, 0, len(t))
		for _, e := range t {
			parts = append(parts, canonJSON(e))
		}
		sort.Strings(parts)
		return "[" + strings.Join(parts, ",") + "]"
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

// normalizePeak is the peak-multiplier schedule as one comparable string: each
// window's normalized `when` with its factor, sorted, so a reorder alone is no
// change.
func normalizePeak(mults []struct {
	When   any     `json:"when"`
	Factor float64 `json:"factor"`
}) string {
	if len(mults) == 0 {
		return ""
	}
	parts := make([]string, 0, len(mults))
	for _, m := range mults {
		b, _ := json.Marshal(m.When)
		var v any
		if json.Unmarshal(b, &v) != nil {
			v = m.When
		}
		parts = append(parts, fmt.Sprintf("%s x%v", canonJSON(v), m.Factor))
	}
	sort.Strings(parts)
	return strings.Join(parts, "; ")
}

func monthlyEqual(a, b map[string]any) bool {
	return canonJSON(map[string]any(a)) == canonJSON(map[string]any(b))
}

// goWatchNamed collects the Go models the host cares about: `opencode.go_models`,
// `opencode.go_cheap`, every `tiers.opencode.*.model` and `roles.*.*.model`
// chain, and every `review.reviewers.*` and `review.relay*` slot entry. A
// change to one of these is loud; so is a newcomer priced at or below
// the cheap line.
func (d *Daemon) goWatchNamed(r store.Reader) map[string]bool {
	out := map[string]bool{}
	add := func(m string) {
		if strings.HasPrefix(m, opencodeGoPrefix) || strings.HasPrefix(m, "opencode/") {
			out[m] = true
		}
	}
	for _, key := range []string{"opencode.go_models", "opencode.go_cheap"} {
		if list, err := d.goModels(r, key); err == nil {
			for _, m := range list {
				add(m)
			}
		}
	}
	for _, prefix := range []string{"tiers.opencode.", "roles."} {
		for _, k := range d.schema.Keys(prefix) {
			if !strings.HasSuffix(k, ".model") {
				continue
			}
			v, err := d.Setting(r, k)
			if err != nil {
				continue
			}
			if list, ok := v.([]any); ok {
				for _, item := range list {
					if m, _ := item.(string); m != "" {
						add(m)
					}
				}
				continue
			}
			if m, ok := v.(string); ok {
				add(m)
			}
		}
	}
	for _, key := range []string{"review.reviewers.small", "review.reviewers.large", "review.relay", "review.relay.security"} {
		v, err := d.Setting(r, key)
		if err != nil {
			continue
		}
		slots, ok := v.([]any)
		if !ok {
			continue
		}
		for _, sl := range slots {
			chain, ok := sl.([]any)
			if !ok {
				continue
			}
			for _, x := range chain {
				e, _ := x.(string)
				if e == "" {
					continue
				}
				_, model := splitSlot(e)
				if model != "" {
					add(model)
				}
			}
		}
	}
	return out
}

func goWatchCheap(w goWatched) bool { return w.In <= goCheapIn && w.Out <= goCheapOut }

// freeGoModel is the Go model a free `opencode/<id>-free` model belongs to, or
// "": the free variant a review chain adds for `opencode-go/<id>` is
// `opencode/<id>-free`.
func freeGoModel(free string) string {
	id, ok := strings.CutPrefix(free, "opencode/")
	if !ok {
		return ""
	}
	id, ok = strings.CutSuffix(id, "-free")
	if !ok {
		return ""
	}
	return opencodeGoPrefix + id
}

// diffGoWatch compares the last good snapshot with the new one: one line per
// change in plain words (model name, old to new), and whether it is loud.
func diffGoWatch(named map[string]bool, prev, next goWatchSnapshot) (lines []string, loud bool) {
	for _, m := range sortedGoKeys(prev.Models, next.Models) {
		p, pok := prev.Models[m]
		n, nok := next.Models[m]
		short := strings.TrimPrefix(m, opencodeGoPrefix)
		switch {
		case !pok:
			lines = append(lines, fmt.Sprintf("%s added (in %.4g, out %.4g per 1M)", short, n.In, n.Out))
			if named[m] || goWatchCheap(n) {
				loud = true
			}
		case !nok:
			lines = append(lines, fmt.Sprintf("%s removed", short))
			if named[m] {
				loud = true
			}
		default:
			before := len(lines)
			if p.In != n.In || p.Out != n.Out {
				lines = append(lines, fmt.Sprintf("%s price %.4g/%.4g to %.4g/%.4g per 1M", short, p.In, p.Out, n.In, n.Out))
			}
			if p.Cache != n.Cache || p.HasCache != n.HasCache {
				lines = append(lines, fmt.Sprintf("%s cache price %.4g to %.4g per 1M", short, p.Cache, n.Cache))
			}
			if p.Context != n.Context || p.Output != n.Output {
				lines = append(lines, fmt.Sprintf("%s cap changed (context %d to %d, output %d to %d)", short, p.Context, n.Context, p.Output, n.Output))
			}
			if !monthlyEqual(p.Monthly, n.Monthly) {
				lines = append(lines, fmt.Sprintf("%s monthly usage changed", short))
			}
			if p.Peak != n.Peak {
				lines = append(lines, fmt.Sprintf("%s peak schedule changed", short))
			}
			if p.Training != n.Training || p.ZDR != n.ZDR {
				lines = append(lines, fmt.Sprintf("%s training/retention changed", short))
			}
			if len(lines) > before && named[m] {
				loud = true
			}
		}
	}
	pf, nf := toSet(prev.Free), toSet(next.Free)
	for _, m := range sortedKeys(pf) {
		if !nf[m] {
			lines = append(lines, fmt.Sprintf("%s free promo ended", strings.TrimPrefix(m, "opencode/")))
			if gm := freeGoModel(m); named[gm] || named[m] {
				loud = true
			}
		}
	}
	for _, m := range sortedKeys(nf) {
		if !pf[m] {
			lines = append(lines, fmt.Sprintf("%s free promo started", strings.TrimPrefix(m, "opencode/")))
		}
	}
	return lines, loud
}

func sortedGoKeys(a, b map[string]goWatched) []string {
	set := map[string]bool{}
	for k := range a {
		set[k] = true
	}
	for k := range b {
		set[k] = true
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// mergeGoCatalog refreshes the in-memory prices and windows from the Go catalog,
// so openCodePrice and the priced-cheap allow-list follow the catalog
// even when the OpenCode listing is stale. The reading is also kept as the
// overlay `warmOpenCodeModels` re-applies after every listing refresh, and the
// snapshot on disk stays the diff's source.
func (d *Daemon) mergeGoCatalog(models map[string]goWatched) {
	d.rt.openCode.mu.Lock()
	defer d.rt.openCode.mu.Unlock()
	d.rt.openCode.goCatalog = models
	if d.rt.openCode.prices == nil {
		d.rt.openCode.prices = map[string]goPrice{}
	}
	if d.rt.openCode.windows == nil {
		d.rt.openCode.windows = map[string]int{}
	}
	for m, w := range models {
		p := d.rt.openCode.prices[m]
		p.in, p.out, p.cacheRead, p.hasCache = w.In, w.Out, w.Cache, w.HasCache
		d.rt.openCode.prices[m] = p
		if w.Context > 0 {
			d.rt.openCode.windows[m] = w.Context
		}
	}
}

func loadGoWatchSnapshot(path string) goWatchSnapshot {
	var s goWatchSnapshot
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &s) != nil {
		return goWatchSnapshot{Models: map[string]goWatched{}}
	}
	if s.Models == nil {
		s.Models = map[string]goWatched{}
	}
	return s
}

// goWatchNotice reads the stored watch notice for roots (brief, StartRun).
func (d *Daemon) goWatchNotice(r store.Reader) string {
	s, err := r.Meta(goWatchNoticeMeta)
	if err != nil {
		return ""
	}
	return s
}

// checkGoWatch fetches the catalog and the free models, diffs them against the
// snapshot, and tells the user and the roots once when something changed. A
// fetch that fails is logged and retried next time, never a notice.
func (d *Daemon) checkGoWatch(ctx context.Context) {
	d.warmOpenCodeModels(ctx, opencode.Kind)
	d.rt.openCode.mu.Lock()
	free := append([]string(nil), d.rt.openCode.freeModels...)
	warmErr := d.rt.openCode.lastWarmErr
	d.rt.openCode.mu.Unlock()

	body, err := d.fetchGoCatalog(ctx)
	if err != nil {
		d.log.Warn("go model watch: fetching the catalog", "err", err)
		return
	}
	models, err := parseGoCatalog(body)
	if err != nil {
		d.log.Warn("go model watch: parsing the catalog", "err", err)
		return
	}
	d.mergeGoCatalog(models)
	path := d.paths.GoModels()
	prev := loadGoWatchSnapshot(path)
	if warmErr != "" {
		// The listing failed: in-memory free models are stale, so keep the
		// snapshot's rather than crying that every free promo ended.
		free = append([]string(nil), prev.Free...)
	}
	next := goWatchSnapshot{At: d.nowTime().Unix(), Models: models, Free: free}
	r := d.store.Read(ctx)
	if len(prev.Models) == 0 && len(prev.Free) == 0 {
		b, _ := json.Marshal(next)
		_ = os.MkdirAll(filepath.Dir(path), 0o700)
		_ = fsutil.WriteAtomic(path, b, 0o600)
		_ = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
			return tx.PutMeta(goWatchNoticeMeta, "")
		})
		return
	}
	named := d.goWatchNamed(r)
	lines, loud := diffGoWatch(named, prev, next)
	b, _ := json.Marshal(next)
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	_ = fsutil.WriteAtomic(path, b, 0o600)
	if len(lines) == 0 {
		_ = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
			return tx.PutMeta(goWatchNoticeMeta, "")
		})
		return
	}
	title := say.Say("OpenCode Go models changed")
	if loud {
		title = say.Say("OpenCode Go models changed (a chain or allowed model)")
	}
	plain := title + ": " + strings.Join(lines, "; ")
	if err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		return tx.PutMeta(goWatchNoticeMeta, plain)
	}); err != nil {
		d.log.Warn("go model watch: storing the notice", "err", err)
	}
	d.tellGoWatch(ctx, title, lines)
}

// tellGoWatch tells the user (one notice) and the root of each open run (one info).
func (d *Daemon) tellGoWatch(ctx context.Context, title string, lines []string) {
	suffix := "The maintainers' chains will follow, nothing to do."
	quiet := true
	if v, err := d.Setting(d.store.Read(ctx), "defaults.maintain"); err == nil {
		if on, _ := v.(bool); on {
			suffix = "Propose a PR to the maintainers' chains file (bump `serial`, sign with scripts/sign-defaults.sh), or a research ask to the user (ORCHESTRATE \"New models\") once decided."
			quiet = false
		}
	}
	body := "[mesh alert go-models] " + strings.Join(lines, "; ") + ". " + suffix
	r := d.store.Read(ctx)
	runs, err := r.ListRuns(false)
	if err != nil {
		return
	}
	agents, err := r.ListAgents("")
	if err != nil {
		return
	}
	open := map[string]bool{}
	firstRun := ""
	for _, run := range runs {
		open[run.Id] = true
		if firstRun == "" {
			firstRun = run.Id
		}
	}
	for _, a := range agents {
		if a.Role != v1.AgentRole_AGENT_ROLE_ROOT || !open[a.RunId] || stopped(a) {
			continue
		}
		_ = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
			cur, err := tx.GetAgent(a.Id)
			if err != nil || stopped(cur) {
				return nil
			}
			if quiet {
				_, _ = d.tellQuietTx(tx, cur, nil, body)
			} else {
				_, _ = storeMessage(tx, cur, v1.MessageType_MESSAGE_TYPE_INFO, body)
			}
			return nil
		})
	}
	n := &notice.Notice{Kind: notice.Notify, Title: title, Body: strings.Join(lines, "; "),
		Tab: notice.TabOverview, ForUser: true, Tag: "go-models"}
	if d.push != nil {
		d.push.announce(ctx, &v1.Event{RunId: firstRun}, n)
	} else {
		_, _ = d.record(ctx, firstRun, n)
	}
}

// goWatchLoop checks at start, then every `opencode.go_watch_every` (0: no
// periodic check, the at-start one still runs).
func (d *Daemon) goWatchLoop(ctx context.Context) {
	d.checkGoWatch(ctx)
	for {
		every, err := d.secondsSetting(ctx, "opencode.go_watch_every")
		if err != nil || every <= 0 {
			if err == nil {
				return
			}
			every = goWatchEveryDef
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
			d.checkGoWatch(ctx)
		}
	}
}
