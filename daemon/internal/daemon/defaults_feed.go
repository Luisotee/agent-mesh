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

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"github.com/Luisotee/agent-mesh/daemon/internal/update"
)

const defaultsPinsMeta = "defaults_equal_pins_dropped"

// feedMu guards the feed fields below (declared on Daemon in daemon.go).
// feedValues holds validated applied live values; feedSerial 0 means none applied beyond embedded.

// effectiveDefault returns the default layer value and its source for a leaf. Resolution for a feed
// key: the host's pin (applied by Setting, above this), then the variant of the host's plan for the
// key's kind (`maintainers:<serial>:<kind>:<id>`), then the applied feed base, then the built-in leaf
// default. The `plans.<kind>` note is not feed-eligible, but a variant's note supplies its default the
// same way, so `mesh brief` describes the user's own plan until they write their own text.
func (d *Daemon) effectiveDefault(r store.Reader, l settings.Leaf) (any, string) {
	if v, src, ok := d.variantDefault(r, l); ok {
		return v, src
	}
	if !l.Feed {
		return l.Default, ""
	}
	d.feedMu.RLock()
	defer d.feedMu.RUnlock()
	if d.feedFollow && d.feedSerial > settings.EmbeddedSerial() {
		if v, ok := d.feedValues[l.Key]; ok {
			return v, fmt.Sprintf("maintainers:%d", d.feedSerial)
		}
	}
	return l.Default, "built-in"
}

// appliedPlans is the plan catalog in force: the applied live feed's when following a newer serial,
// else the built-in one.
func (d *Daemon) appliedPlans() map[string]map[string]settings.PlanVariant {
	d.feedMu.RLock()
	defer d.feedMu.RUnlock()
	if d.feedFollow && d.feedSerial > settings.EmbeddedSerial() && d.feedPlans != nil {
		return d.feedPlans
	}
	return settings.EmbeddedPlans()
}

// appliedModels is the model catalog in force: the applied live feed's when following a newer
// serial, else the built-in one.
func (d *Daemon) appliedModels() map[string]settings.CatalogModel {
	d.feedMu.RLock()
	defer d.feedMu.RUnlock()
	if d.feedFollow && d.feedSerial > settings.EmbeddedSerial() && d.feedModels != nil {
		return d.feedModels
	}
	return settings.EmbeddedModels()
}

// appliedSerial is the feed serial in force (the snapshot's, without the note).
func (d *Daemon) appliedSerial() int64 {
	serial, _, _, _, _ := d.feedSnapshot()
	return serial
}

// planIDOf is the host's named plan id for a kind, read from the store record directly (no Setting
// call, so effectiveDefault can ask it while holding feedMu and without recursing on the id leaf).
func (d *Daemon) planIDOf(kind string) string {
	if d.store == nil {
		return ""
	}
	return d.planIDFrom(d.store.Read(context.Background()), kind)
}

// planIDFrom is planIDOf against a reader already held.
func (d *Daemon) planIDFrom(r store.Reader, kind string) string {
	if r.Zero() {
		return ""
	}
	rec, err := r.Setting("plans." + kind + ".id")
	if err != nil {
		return ""
	}
	var s string
	if json.Unmarshal([]byte(rec.Value), &s) != nil {
		return ""
	}
	return s
}

// hostVariant is the variant of the host's named plan for kind, or nil when the host named none (or
// the catalog names none under that id: a feed update dropped it, and the base applies again).
func (d *Daemon) hostVariant(r store.Reader, kind string) (settings.PlanVariant, string, bool) {
	id := d.planIDFrom(r, kind)
	if id == "" && r.Zero() {
		id = d.planIDOf(kind)
	}
	if id == "" {
		return settings.PlanVariant{}, "", false
	}
	v, ok := d.appliedPlans()[kind][id]
	return v, id, ok
}

// variantDefault is the variant layer of effectiveDefault for one leaf.
func (d *Daemon) variantDefault(r store.Reader, l settings.Leaf) (any, string, bool) {
	kind := settings.KeyKind(l.Key)
	if kind == "" {
		return nil, "", false
	}
	v, id, ok := d.hostVariant(r, kind)
	if !ok {
		return nil, "", false
	}
	src := fmt.Sprintf("maintainers:%d:%s:%s", d.appliedSerial(), kind, id)
	if val, held := v.Settings[l.Key]; held {
		if cv, err := settings.Check(l, val); err == nil {
			return cv, src, true
		}
		return nil, "", false
	}
	if l.Key == "plans."+kind && strings.TrimSpace(v.Note) != "" {
		return v.Note, src, true
	}
	return nil, "", false
}

func (d *Daemon) feedSnapshot() (serial int64, note string, fetched time.Time, lastErr string, follow bool) {
	d.feedMu.RLock()
	defer d.feedMu.RUnlock()
	serial = settings.EmbeddedSerial()
	note = ""
	if emb, err := settings.EmbeddedFeed(); err == nil {
		note = emb.Note
	}
	if d.feedFollow && d.feedSerial > serial {
		serial = d.feedSerial
		note = d.feedNote
	}
	follow = d.feedFollow
	if !d.feedLoaded {
		follow = true
	}
	return serial, note, d.feedFetchedAt, d.feedLastErr, follow
}

// refreshFeedFollow re-reads defaults.follow from the store into memory.
func (d *Daemon) refreshFeedFollow(r store.Reader) {
	v, err := d.Setting(r, "defaults.follow")
	d.feedMu.Lock()
	defer d.feedMu.Unlock()
	d.feedLoaded = true
	if err == nil {
		if b, ok := v.(bool); ok {
			d.feedFollow = b
		}
	} else {
		d.feedFollow = true
	}
}

func feedVersionOK(minVersion string) bool {
	if strings.TrimSpace(minVersion) == "" {
		return true
	}
	cur := Version
	if i := strings.Index(cur, "-"); i >= 0 {
		cur = cur[:i]
	}
	return update.CompareVersions(minVersion, cur) <= 0
}

// loadPersistedFeed loads <state>/defaults-feed.json at start (offline restart keeps it), but only
// after re-verifying its signature against the pinned key: the file is on the same user's disk, so
// presence is not trust. A copy with no signature beside it (written before signatures were kept) is
// ignored; the start-up check fetches a fresh one.
func (d *Daemon) loadPersistedFeed() {
	b, err := os.ReadFile(d.paths.DefaultsFeed())
	if err != nil {
		return
	}
	sig, err := os.ReadFile(d.paths.DefaultsFeedSig())
	if err != nil {
		d.log.Warn("persisted defaults feed has no signature; ignoring it", "err", err)
		return
	}
	pk, err := update.PinnedKey()
	if err != nil {
		d.log.Warn("persisted defaults feed cannot be verified; ignoring it", "err", err)
		return
	}
	if err := update.VerifyMinisign(pk, b, string(sig)); err != nil {
		d.log.Warn("persisted defaults feed fails verification; ignoring it", "err", err)
		return
	}
	doc, err := settings.ParseFeed(b)
	if err != nil {
		return
	}
	if doc.Serial <= settings.EmbeddedSerial() || !feedVersionOK(doc.MinVersion) {
		return
	}
	vals, plans, models, err := settings.ValidateFeedFull(doc, d.schema, false)
	if err != nil {
		d.log.Warn("persisted defaults feed is invalid; ignoring it", "err", err)
		return
	}
	d.feedMu.Lock()
	d.feedValues, d.feedPlans, d.feedModels, d.feedSerial, d.feedNote = vals, plans, models, doc.Serial, doc.Note
	d.feedMu.Unlock()
}

// pinnedFeedKeys returns feed-eligible keys this host has overridden.
func (d *Daemon) pinnedFeedKeys(r store.Reader) []string {
	recs, err := r.Settings()
	if err != nil {
		return nil
	}
	var out []string
	for _, rec := range recs {
		if l, ok := d.schema.Lookup(rec.Key); ok && l.Feed {
			out = append(out, rec.Key)
		}
	}
	sort.Strings(out)
	return out
}

func jsonEqual(a, b any) bool {
	ab, err1 := json.Marshal(a)
	bb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(ab) == string(bb)
}

// dropEqualPins is the one-time upgrade step: drop overrides of feed keys equal to the embedded default.
func (d *Daemon) dropEqualPins(ctx context.Context) {
	r := d.store.Read(ctx)
	if v, err := r.Meta(defaultsPinsMeta); err == nil && v == "1" {
		return
	}
	recs, err := r.Settings()
	if err != nil {
		return
	}
	type drop struct{ key string }
	var drops []drop
	for _, rec := range recs {
		l, ok := d.schema.Lookup(rec.Key)
		if !ok || !l.Feed {
			continue
		}
		var v any
		if json.Unmarshal([]byte(rec.Value), &v) != nil {
			continue
		}
		cv, cerr := settings.Check(l, v)
		if cerr != nil {
			continue
		}
		if jsonEqual(cv, l.Default) {
			drops = append(drops, drop{rec.Key})
		}
	}
	var droppedKeys []string
	if len(drops) > 0 {
		err = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
			for _, dr := range drops {
				l, _ := d.schema.Lookup(dr.key)
				before, err := d.effectiveSettingValue(tx.Reader, l)
				if err != nil {
					return err
				}
				if err := tx.DeleteSetting(dr.key); err != nil {
					return err
				}
				after, err := d.effectiveSettingValue(tx.Reader, l)
				if err != nil {
					return err
				}
				droppedKeys = append(droppedKeys, dr.key)
				if !jsonEqual(before, after) {
					av, _ := structpbValue(after)
					pv, _ := structpbValue(before)
					_, _ = tx.AppendEvent(&v1.Event{Payload: &v1.Event_SettingChanged{SettingChanged: &v1.SettingChanged{Key: dr.key, Value: av, Previous: pv, ToDefault: true}}})
				}
			}
			return tx.PutMeta(defaultsPinsMeta, "1")
		})
		if err != nil {
			d.log.Warn("defaults: dropping equal pins", "err", err)
			return
		}
	} else {
		_ = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error { return tx.PutMeta(defaultsPinsMeta, "1") })
	}
	if len(droppedKeys) > 0 {
		remaining := d.pinnedFeedKeys(d.store.Read(ctx))
		lines := []string{fmt.Sprintf("dropped %d pin(s) equal to the built-in chains, so they follow the maintainers again: %s", len(droppedKeys), strings.Join(droppedKeys, ", "))}
		if len(remaining) > 0 {
			lines = append(lines, fmt.Sprintf("still pinned by you (Reset to follow): %s", strings.Join(remaining, ", ")))
		}
		d.tellFeed(ctx, say.Say("Model chains: equal pins dropped"), lines)
	}
}

func (d *Daemon) feedHTTP(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "agent-mesh")
	res, err := update.HTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: HTTP %d", url, res.StatusCode)
	}
	return io.ReadAll(io.LimitReader(res.Body, 4<<20))
}

// checkDefaultsFeed fetches, verifies and applies a newer feed. Called at start, on the loop, and by CheckDefaultsFeed.
// One at a time: a concurrent caller (mesh defaults-check while the loop's check is in flight) waits for the
// running one, then its own fetch sees the serial already applied and applies nothing, so one serial emits
// its events and notice once.
func (d *Daemon) checkDefaultsFeed(ctx context.Context) {
	d.feedCheckMu.Lock()
	defer d.feedCheckMu.Unlock()
	// A caller cancelled while waiting on the lock must not fetch with its dead context and write that
	// failure over the running check's success.
	if ctx.Err() != nil {
		return
	}
	d.checkDefaultsFeedLocked(ctx)
}

func (d *Daemon) checkDefaultsFeedLocked(ctx context.Context) {
	r := d.store.Read(ctx)
	d.refreshFeedFollow(r)
	_, _, _, _, follow := d.feedSnapshot()
	url := "https://raw.githubusercontent.com/Luisotee/agent-mesh/main/daemon/internal/settings/defaults/chains.json"
	if v, err := d.Setting(r, "defaults.url"); err == nil {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			url = strings.TrimSpace(s)
		}
	}
	setErr := func(e error) {
		d.feedMu.Lock()
		d.feedLastErr = e.Error()
		d.feedMu.Unlock()
		d.log.Warn("defaults feed: not applied", "err", e)
	}
	if !follow {
		return
	}
	body, err := d.feedHTTP(ctx, url)
	if err != nil {
		setErr(err)
		return
	}
	sig, err := d.feedHTTP(ctx, url+".minisig")
	if err != nil {
		setErr(err)
		return
	}
	pk, err := update.PinnedKey()
	if err != nil {
		setErr(err)
		return
	}
	if err := update.VerifyMinisign(pk, body, string(sig)); err != nil {
		setErr(err)
		return
	}
	doc, err := settings.ParseFeed(body)
	if err != nil {
		setErr(err)
		return
	}
	if !feedVersionOK(doc.MinVersion) {
		setErr(fmt.Errorf("chains serial %d needs daemon %s or newer (this is %s)", doc.Serial, doc.MinVersion, Version))
		return
	}
	vals, plans, models, err := settings.ValidateFeedFull(doc, d.schema, false)
	if err != nil {
		setErr(err)
		return
	}
	d.feedMu.RLock()
	last := d.feedSerial
	d.feedMu.RUnlock()
	if doc.Serial <= settings.EmbeddedSerial() || doc.Serial <= last {
		d.feedMu.Lock()
		d.feedFetchedAt = d.nowTime()
		d.feedLastErr = ""
		d.feedMu.Unlock()
		return
	}
	// Persist the verified copy and its signature before applying, so a restart re-verifies the same pair.
	_ = os.MkdirAll(d.paths.Dir, 0o700)
	if werr := fsutil.WriteAtomic(d.paths.DefaultsFeedSig(), sig, 0o600); werr != nil {
		setErr(werr)
		return
	}
	if werr := fsutil.WriteAtomic(d.paths.DefaultsFeed(), body, 0o600); werr != nil {
		setErr(werr)
		return
	}
	// Diff against previous effective defaults (embedded or previous live), over the union of old and
	// new keys: a key the new document drops reverts to the embedded default, and that revert is a
	// change like any other, with its event and notice line. Pinned keys are re-read now, after the
	// fetch, so a pin made during the fetch is not misclassified as followed.
	pinned := map[string]bool{}
	for _, k := range d.pinnedFeedKeys(d.store.Read(ctx)) {
		pinned[k] = true
	}
	var changed, pinnedChanged, dropped []string
	oldVals := map[string]any{}
	hadLive := last > settings.EmbeddedSerial()
	oldPlans := settings.EmbeddedPlans()
	d.feedMu.RLock()
	for k, v := range d.feedValues {
		oldVals[k] = v
	}
	if hadLive && d.feedPlans != nil {
		oldPlans = d.feedPlans
	}
	d.feedMu.RUnlock()
	effective := func(k string, from map[string]any, live bool) any {
		l, _ := d.schema.Lookup(k)
		if live {
			if v, ok := from[k]; ok {
				return v
			}
		}
		return l.Default
	}
	// The plan variants in force on this host (old catalog and new one alike): a serial that changes
	// only a variant of the host's named plan changes that key's effective default here, so the diff
	// runs over effective values (variant > base > leaf), not the base documents alone.
	planIDs := map[string]string{}
	rNow := d.store.Read(ctx)
	for _, kind := range settings.PlanKinds {
		if id := d.planIDFrom(rNow, kind); id != "" {
			planIDs[kind] = id
		}
	}
	variantVal := func(catalog map[string]map[string]settings.PlanVariant, k string) (any, bool) {
		kind := settings.KeyKind(k)
		id, named := planIDs[kind]
		if kind == "" || !named {
			return nil, false
		}
		v, ok := catalog[kind][id]
		if !ok {
			return nil, false
		}
		if val, held := v.Settings[k]; held {
			if l, lok := d.schema.Lookup(k); lok {
				if cv, err := settings.Check(l, val); err == nil {
					return cv, true
				}
			}
			return val, true
		}
		if k == "plans."+kind && strings.TrimSpace(v.Note) != "" {
			return v.Note, true
		}
		return nil, false
	}
	effOld := func(k string) any {
		if v, ok := variantVal(oldPlans, k); ok {
			return v
		}
		return effective(k, oldVals, hadLive)
	}
	effNew := func(k string) any {
		if v, ok := variantVal(plans, k); ok {
			return v
		}
		return effective(k, vals, true)
	}
	union := map[string]bool{}
	for k := range vals {
		union[k] = true
	}
	if hadLive {
		for k := range oldVals {
			union[k] = true
		}
	}
	for kind, id := range planIDs {
		for _, catalog := range []map[string]map[string]settings.PlanVariant{oldPlans, plans} {
			v, ok := catalog[kind][id]
			if !ok {
				continue
			}
			for k := range v.Settings {
				union[k] = true
			}
			if strings.TrimSpace(v.Note) != "" {
				union["plans."+kind] = true
			}
		}
	}
	for k := range union {
		ov := effOld(k)
		nv := effNew(k)
		if jsonEqual(ov, nv) {
			continue
		}
		if _, inNew := variantVal(plans, k); !inNew {
			if _, ok := vals[k]; !ok && !pinned[k] {
				if _, wasLive := oldVals[k]; wasLive {
					dropped = append(dropped, k)
				}
			}
		}
		if pinned[k] {
			pinnedChanged = append(pinnedChanged, k)
		} else {
			changed = append(changed, k)
		}
	}
	sort.Strings(changed)
	sort.Strings(pinnedChanged)
	sort.Strings(dropped)
	d.feedMu.Lock()
	d.feedValues, d.feedPlans, d.feedModels, d.feedSerial, d.feedNote = vals, plans, models, doc.Serial, doc.Note
	d.feedFetchedAt = d.nowTime()
	d.feedLastErr = ""
	d.feedMu.Unlock()
	// On the maintaining host, pins the applied serial now equals are dropped so they follow again.
	d.dropNowEqualPins(ctx)
	// SettingChanged per changed effective value. `changed` holds only unpinned keys, so each event is
	// ToDefault: the value is the (new) default layer's, not a user pin — clients read toDefault=false as "Yours".
	if len(changed) > 0 {
		_ = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
			for _, k := range changed {
				nv := effNew(k)
				ov := effOld(k)
				av, _ := structpbValue(nv)
				pv, _ := structpbValue(ov)
				_, _ = tx.AppendEvent(&v1.Event{Payload: &v1.Event_SettingChanged{SettingChanged: &v1.SettingChanged{Key: k, Value: av, Previous: pv, ToDefault: true}}})
			}
			return nil
		})
		title := say.Say("Model chains updated (serial {serial}: {note})", doc.Serial, doc.Note)
		lines := []string{fmt.Sprintf("now following for: %s", strings.Join(changed, ", "))}
		if len(dropped) > 0 {
			lines = append(lines, fmt.Sprintf("dropped from the feed, back to the built-in chains: %s", strings.Join(dropped, ", ")))
		}
		if len(pinnedChanged) > 0 {
			lines = append(lines, fmt.Sprintf("pinned by you, not applied: %s", strings.Join(pinnedChanged, ", ")))
		}
		d.tellFeed(ctx, title, lines)
	} else if len(pinnedChanged) > 0 {
		d.tellFeed(ctx, say.Say("Model chains updated (serial {serial}: {note})", doc.Serial, doc.Note),
			[]string{fmt.Sprintf("pinned by you, not applied: %s", strings.Join(pinnedChanged, ", "))})
	}
}

func (d *Daemon) tellFeed(ctx context.Context, title string, lines []string) {
	body := "[mesh alert defaults] " + strings.Join(lines, "; ") + ". Reset a pinned chain (`mesh unset --key <key>`) to follow the maintainers again."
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
			_, _ = d.tellQuietTx(tx, cur, nil, body)
			return nil
		})
	}
	n := &notice.Notice{Kind: notice.Notify, Title: title, Body: strings.Join(lines, "; "), Tab: notice.TabOverview, ForUser: true, Tag: "defaults-feed"}
	if d.push != nil {
		d.push.announce(ctx, &v1.Event{RunId: firstRun}, n)
	} else {
		_, _ = d.record(ctx, firstRun, n)
	}
}

func (d *Daemon) defaultsFeedProto(ctx context.Context) *v1.DefaultsFeed {
	r := d.store.Read(ctx)
	d.refreshFeedFollow(r)
	serial, note, fetched, lastErr, follow := d.feedSnapshot()
	url := ""
	if v, err := d.Setting(r, "defaults.url"); err == nil {
		url, _ = v.(string)
	}
	out := &v1.DefaultsFeed{Serial: serial, EmbeddedSerial: settings.EmbeddedSerial(), Note: note, Follow: follow, Url: url, LastError: lastErr, PinnedKeys: d.pinnedFeedKeys(r)}
	if !fetched.IsZero() {
		out.FetchedAt = timestamppb.New(fetched)
	}
	return out
}

// GetDefaultsFeed shows the feed state.
func (d *Daemon) GetDefaultsFeed(ctx context.Context, req *connect.Request[v1.GetDefaultsFeedRequest]) (*connect.Response[v1.GetDefaultsFeedResponse], error) {
	return connect.NewResponse(&v1.GetDefaultsFeedResponse{Feed: d.defaultsFeedProto(ctx)}), nil
}

// CheckDefaultsFeed fetches now.
func (d *Daemon) CheckDefaultsFeed(ctx context.Context, req *connect.Request[v1.CheckDefaultsFeedRequest]) (*connect.Response[v1.CheckDefaultsFeedResponse], error) {
	d.checkDefaultsFeed(ctx)
	return connect.NewResponse(&v1.CheckDefaultsFeedResponse{Feed: d.defaultsFeedProto(ctx)}), nil
}

func (d *Daemon) defaultsFeedLoop(ctx context.Context) {
	d.dropEqualPins(ctx)
	d.checkDefaultsFeed(ctx)
	// Sleep in bounded slices, re-reading the interval each slice: 0 (`defaults.check_every` off) waits
	// without dying, so setting it back resumes the periodic check without a restart, and shortening the
	// interval takes effect at the next slice instead of after the old remainder.
	var waited time.Duration
	for {
		every, err := d.secondsSetting(ctx, "defaults.check_every")
		if err != nil {
			every = 6 * time.Hour
		}
		if every <= 0 {
			waited = 0
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Minute):
			}
			continue
		}
		if every < 300*time.Second {
			every = 300 * time.Second
		}
		if waited >= every {
			waited = 0
			d.checkDefaultsFeed(ctx)
			continue
		}
		slice := every - waited
		if slice > 5*time.Minute {
			slice = 5 * time.Minute
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(slice):
			waited += slice
		}
	}
}

// tellMaintainerOfFeedChange tells each open root, once, that a feed-key pin on a maintaining host
// should be proposed so every user gets it. Nothing on a host that does not maintain the chains.
func (d *Daemon) tellMaintainerOfFeedChange(ctx context.Context, key string) {
	if d.store == nil {
		return
	}
	r := d.store.Read(ctx)
	v, err := d.Setting(r, "defaults.maintain")
	if err != nil {
		return
	}
	if b, _ := v.(bool); !b {
		return
	}
	body := "[mesh alert defaults] you changed a maintainers' chain (" + key + "): propose it (`mesh defaults propose`) so every user gets it"
	runs, err := r.ListRuns(false)
	if err != nil {
		return
	}
	agents, err := r.ListAgents("")
	if err != nil {
		return
	}
	open := map[string]bool{}
	for _, run := range runs {
		open[run.Id] = true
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
			_, _ = storeMessage(tx, cur, v1.MessageType_MESSAGE_TYPE_INFO, body)
			return nil
		})
	}
}

// dropNowEqualPins drops this host's pins that now equal the effective (maintainers') value, on a
// maintaining host only: after the feed carrying the maintainer's own proposal applies, those pins
// would otherwise stay pinned forever and stop following.
func (d *Daemon) dropNowEqualPins(ctx context.Context) {
	if d.store == nil {
		return
	}
	r := d.store.Read(ctx)
	v, err := d.Setting(r, "defaults.maintain")
	if err != nil {
		return
	}
	if b, _ := v.(bool); !b {
		return
	}
	recs, err := r.Settings()
	if err != nil {
		return
	}
	var drops []string
	for _, rec := range recs {
		l, ok := d.schema.Lookup(rec.Key)
		if !ok || !l.Feed {
			continue
		}
		var pv any
		if json.Unmarshal([]byte(rec.Value), &pv) != nil {
			continue
		}
		cv, cerr := settings.Check(l, pv)
		if cerr != nil {
			continue
		}
		if eff, _ := d.effectiveDefault(r, l); jsonEqual(cv, eff) {
			drops = append(drops, rec.Key)
		}
	}
	if len(drops) == 0 {
		return
	}
	sort.Strings(drops)
	err = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		for _, k := range drops {
			if err := tx.DeleteSetting(k); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		d.log.Warn("defaults: dropping now-equal pins on the maintaining host", "err", err)
		return
	}
	d.tellFeed(ctx, say.Say("Model chains: pins dropped"), []string{fmt.Sprintf("dropped %d pin(s) now equal to the maintainers' chains, so they follow again: %s", len(drops), strings.Join(drops, ", "))})
}

// isBaseVariant reports whether a variant changes nothing from the base (every held key already holds
// the base value, and its jobs are every job): folding a pin into it would wrongly scope the pin to
// that plan alone, so such a variant is treated as the base itself.
func isBaseVariant(v settings.PlanVariant, base map[string]any) bool {
	for key, val := range v.Settings {
		bv, ok := base[key]
		if !ok || !jsonEqual(val, bv) {
			return false
		}
	}
	if v.Jobs != nil && len(v.Jobs) != len(settings.PlanJobs) {
		return false
	}
	if len(v.JobsWhen) > 0 {
		return false
	}
	return true
}

func mustJSONString(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}

// resolvedPath returns p absolute and cleaned, with the symlinks of its longest existing ancestor (or of p
// itself when it exists) evaluated, so a confinement check sees where a write would really land.
func resolvedPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	} else {
		abs = filepath.Clean(abs)
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		return r
	}
	var rest []string
	dir := abs
	for {
		parent := filepath.Dir(dir)
		if parent == dir {
			return abs
		}
		rest = append([]string{filepath.Base(dir)}, rest...)
		dir = parent
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(append([]string{r}, rest...)...)
		}
	}
}

// proposalPath resolves where ProposeDefaults may write: the state dir's `defaults-proposal.json` by
// default, or a caller-named `.json` file inside the state dir or inside a maintainer checkout's
// `daemon/internal/settings/defaults/` folder. Anything else is refused, so the RPC is no arbitrary-write
// primitive (a guest run's bridge root, barred in ProposeDefaults, has no shell here to fall back on).
func (d *Daemon) proposalPath(reqPath string) (string, error) {
	if strings.TrimSpace(reqPath) == "" {
		return filepath.Join(d.paths.Dir, "defaults-proposal.json"), nil
	}
	resolved := resolvedPath(strings.TrimSpace(reqPath))
	if !strings.EqualFold(filepath.Ext(resolved), ".json") {
		return "", invalid("the proposal path must name a .json file: %s", reqPath)
	}
	if st, err := os.Stat(resolved); err == nil && st.IsDir() {
		return "", invalid("the proposal path is a folder, not a file: %s", reqPath)
	}
	dir := filepath.Dir(resolved)
	suffix := string(filepath.Separator) + "daemon" + string(filepath.Separator) + "internal" + string(filepath.Separator) + "settings" + string(filepath.Separator) + "defaults"
	if (d.paths.Dir != "" && within(resolved, resolvedPath(d.paths.Dir))) || dir == strings.TrimPrefix(suffix, string(filepath.Separator)) || strings.HasSuffix(dir, suffix) {
		return resolved, nil
	}
	return "", invalid("the proposal may only be written in the daemon's state dir or in a maintainer checkout's daemon/internal/settings/defaults/ folder: %s", reqPath)
}

// ProposeDefaults builds the next maintainers' chains file from the applied feed with this host's
// pins of feed keys folded into the base (or into the variant of this host's plan for that kind,
// when that variant differs from the base), bumps the serial, validates it as the fetcher would,
// and writes it, returning a key-by-key diff. Only a `defaults.maintain` host may call it: the
// caller (the owner or their root) copies the file over chains.json, signs it, and opens the PR.
// A guest run's bridge root (and any agent it leads while barred) may not call it at all, and the
// write path is confined by proposalPath.
func (d *Daemon) ProposeDefaults(ctx context.Context, req *connect.Request[v1.ProposeDefaultsRequest]) (*connect.Response[v1.ProposeDefaultsResponse], error) {
	r := d.store.Read(ctx)
	mv, err := d.Setting(r, "defaults.maintain")
	if err != nil {
		return nil, err
	}
	if b, _ := mv.(bool); !b {
		return nil, denied("this host does not maintain the chains (`defaults.maintain` is off): only the maintainers' host proposes the maintainers' file")
	}
	if a := auth.ActorFrom(ctx); a != nil && IsAgent(a.Class) {
		ag, gerr := r.GetAgent(a.Id)
		if gerr != nil || d.guestBarred(r, ag) {
			return nil, denied("a guest run's bridge root, or an agent of a barred guest run, may not propose the maintainers' file")
		}
	}
	emb, err := settings.EmbeddedFeed()
	if err != nil {
		return nil, err
	}
	doc := emb
	doc.Settings = map[string]any{}
	for k, v := range emb.Settings {
		doc.Settings[k] = v
	}
	// The applied catalog, deep-copied so folding a pin into a variant never touches the live one.
	doc.Plans = map[string]map[string]settings.PlanVariant{}
	for kind, variants := range d.appliedPlans() {
		vo := map[string]settings.PlanVariant{}
		for id, v := range variants {
			s := map[string]any{}
			for k, val := range v.Settings {
				s[k] = val
			}
			v.Settings = s
			vo[id] = v
		}
		doc.Plans[kind] = vo
	}
	// The applied live layer, when this host follows a newer serial, is the base being proposed from.
	d.feedMu.RLock()
	live := d.feedFollow && d.feedSerial > settings.EmbeddedSerial()
	vals := map[string]any{}
	for k, v := range d.feedValues {
		vals[k] = v
	}
	d.feedMu.RUnlock()
	if live {
		for k, v := range vals {
			if k == "models.facts" {
				if m, ok := v.(map[string]any); ok {
					doc.Facts = m
				}
				continue
			}
			doc.Settings[k] = v
		}
	}
	doc.Serial = d.appliedSerial() + 1
	if note := strings.TrimSpace(req.Msg.Note); note != "" {
		doc.Note = note
	} else {
		doc.Note = fmt.Sprintf("maintainers' chains as of %s (serial %d: this host's pins folded in)", d.nowTime().Format("2006-01-02"), doc.Serial)
	}
	oldBase := map[string]any{}
	for k, v := range doc.Settings {
		oldBase[k] = v
	}
	diffByLabel := map[string]string{}
	for _, key := range d.pinnedFeedKeys(r) {
		v, serr := d.Setting(r, key)
		if serr != nil {
			continue
		}
		l, _ := d.schema.Lookup(key)
		if key == "models.facts" {
			// `models.facts` lives in the document's `facts` block, not its settings (as the live
			// layer above folds it): a pin here replaces `doc.Facts`, diffed against the applied one.
			var old any = doc.Facts
			if doc.Facts == nil {
				old = l.Default
			}
			if !jsonEqual(old, v) {
				diffByLabel[key] = key + ": " + mustJSONString(old) + " -> " + mustJSONString(v)
			}
			if m, ok := v.(map[string]any); ok {
				doc.Facts = m
			}
			continue
		}
		folded := false
		if kind := settings.KeyKind(key); kind != "" {
			if id := d.planIDFrom(r, kind); id != "" {
				if verbatim, ok := doc.Plans[kind][id]; ok && !isBaseVariant(verbatim, oldBase) {
					old, held := verbatim.Settings[key]
					if !held {
						// The variant does not hold the key, so the prior value is the base's
						// applied one (`oldBase`), falling back to the leaf default.
						if bv, bok := oldBase[key]; bok {
							old = bv
						} else {
							old = l.Default
						}
					}
					if !jsonEqual(old, v) {
						label := "plans." + kind + "." + id + " " + key
						diffByLabel[label] = label + ": " + mustJSONString(old) + " -> " + mustJSONString(v)
					}
					if verbatim.Settings == nil {
						verbatim.Settings = map[string]any{}
					}
					verbatim.Settings[key] = v
					doc.Plans[kind][id] = verbatim
					folded = true
				}
			}
		}
		if folded {
			continue
		}
		if old, held := oldBase[key]; !held || !jsonEqual(old, v) {
			if !held {
				old = l.Default
			}
			diffByLabel[key] = key + ": " + mustJSONString(old) + " -> " + mustJSONString(v)
		}
		doc.Settings[key] = v
	}
	for _, line := range d.foldCatalogPins(r, &doc) {
		diffByLabel[line] = line
	}
	if _, _, _, verr := settings.ValidateFeedFull(doc, d.schema, false); verr != nil {
		return nil, invalid("the proposal does not validate as the fetcher would: %v", verr)
	}
	path, perr := d.proposalPath(req.Msg.Path)
	if perr != nil {
		return nil, perr
	}
	body, merr := json.MarshalIndent(doc, "", "  ")
	if merr != nil {
		return nil, merr
	}
	body = append(body, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := fsutil.WriteAtomic(path, body, 0o644); err != nil {
		return nil, err
	}
	labels := make([]string, 0, len(diffByLabel))
	for label := range diffByLabel {
		labels = append(labels, label)
	}
	sort.Strings(labels)
	diff := make([]string, 0, len(labels))
	for _, label := range labels {
		diff = append(diff, diffByLabel[label])
	}
	if len(diff) == 0 {
		diff = append(diff, "no pins differ from the applied chains: the proposal is the applied file at the next serial")
	}
	return connect.NewResponse(&v1.ProposeDefaultsResponse{Path: path, Serial: doc.Serial, Diff: diff}), nil
}

// foldCatalogPins sets the proposal's catalog to the applied one and lays the fit cells of this host's `models.pins`
// over it, so a rating the host corrected (`mesh ratings`, docs/model-routing.md "Checking ratings") reaches the
// maintainers' file.
// Only fit cells of models the catalog already has are folded: a pin's routes and a model of the host's own (a local
// engine's) stay host config. It returns one diff line per changed cell, and one per pinned model left out.
func (d *Daemon) foldCatalogPins(r store.Reader, doc *settings.FeedDoc) []string {
	applied := d.appliedModels()
	models := make(map[string]settings.CatalogModel, len(applied))
	for k, m := range applied {
		cp := m
		cp.Fit = make(map[string]settings.CatalogCell, len(m.Fit))
		for kind, cell := range m.Fit {
			cp.Fit[kind] = cell
		}
		models[k] = cp
	}
	doc.Models = models // the applied catalog, as the settings above are the applied ones
	v, err := d.Setting(r, "models.pins")
	if err != nil || v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var pins map[string]settings.CatalogModel
	if json.Unmarshal(b, &pins) != nil {
		return nil
	}
	var lines []string
	for key, pin := range pins {
		m, ok := models[key]
		if !ok {
			lines = append(lines, "models."+key+": not in the catalog, left out (a host's own model stays a pin)")
			continue
		}
		for kind, cell := range pin.Fit {
			old := m.Fit[kind]
			merged := mergeFitCell(old, cell)
			if merged.Rating == "" || merged.Evidence == "" || (merged.Rating != "unsuitable" && !merged.Effort.Has()) {
				// A feed cell needs a rating, an evidence tag and (unless unsuitable) an effort: a partial pin over a
				// cell the catalog lacks would fail the whole proposal, so it stays a pin until it names them.
				lines = append(lines, "models."+key+".fit."+kind+": the pin lacks a rating, evidence or effort the catalog has no cell to supply, left out")
				continue
			}
			if !jsonEqual(old, merged) {
				lines = append(lines, "models."+key+".fit."+kind+": "+mustJSONString(old)+" -> "+mustJSONString(merged))
				if merged.Evidence == "mesh" {
					lines = append(lines, "models."+key+".fit."+kind+": evidence `mesh` is new: raise min_version to a release that knows it before signing")
				}
			}
			m.Fit[kind] = merged
		}
		models[key] = m
	}
	return lines
}
