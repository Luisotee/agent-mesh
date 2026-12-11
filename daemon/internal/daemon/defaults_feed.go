package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"github.com/Luisotee/agent-mesh/daemon/internal/update"
)

const defaultsPinsMeta = "defaults_equal_pins_dropped"

// feedMu guards the feed fields below (declared on Daemon in daemon.go).
// feedValues holds validated applied live values; feedSerial 0 means none applied beyond embedded.

// effectiveDefault returns the default layer value and its source for a leaf.
func (d *Daemon) effectiveDefault(l settings.Leaf) (any, string) {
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
	vals, err := settings.ValidateFeed(doc, d.schema, false)
	if err != nil {
		d.log.Warn("persisted defaults feed is invalid; ignoring it", "err", err)
		return
	}
	d.feedMu.Lock()
	d.feedValues, d.feedSerial, d.feedNote = vals, doc.Serial, doc.Note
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
		d.tellFeed(ctx, "Model chains: equal pins dropped", lines)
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
	vals, err := settings.ValidateFeed(doc, d.schema, false)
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
	d.feedMu.RLock()
	for k, v := range d.feedValues {
		oldVals[k] = v
	}
	d.feedMu.RUnlock()
	hadLive := last > settings.EmbeddedSerial()
	effective := func(k string, from map[string]any, live bool) any {
		l, _ := d.schema.Lookup(k)
		if live {
			if v, ok := from[k]; ok {
				return v
			}
		}
		return l.Default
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
	for k := range union {
		ov := effective(k, oldVals, hadLive)
		nv := effective(k, vals, true)
		if jsonEqual(ov, nv) {
			continue
		}
		if _, ok := vals[k]; !ok && !pinned[k] {
			dropped = append(dropped, k)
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
	d.feedValues, d.feedSerial, d.feedNote = vals, doc.Serial, doc.Note
	d.feedFetchedAt = d.nowTime()
	d.feedLastErr = ""
	d.feedMu.Unlock()
	// SettingChanged per changed effective value. `changed` holds only unpinned keys, so each event is
	// ToDefault: the value is the (new) default layer's, not a user pin — clients read toDefault=false as "Yours".
	if len(changed) > 0 {
		_ = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
			for _, k := range changed {
				nv := effective(k, vals, true)
				ov := effective(k, oldVals, hadLive)
				av, _ := structpbValue(nv)
				pv, _ := structpbValue(ov)
				_, _ = tx.AppendEvent(&v1.Event{Payload: &v1.Event_SettingChanged{SettingChanged: &v1.SettingChanged{Key: k, Value: av, Previous: pv, ToDefault: true}}})
			}
			return nil
		})
		title := fmt.Sprintf("Model chains updated (serial %d: %s)", doc.Serial, doc.Note)
		lines := []string{fmt.Sprintf("now following for: %s", strings.Join(changed, ", "))}
		if len(dropped) > 0 {
			lines = append(lines, fmt.Sprintf("dropped from the feed, back to the built-in chains: %s", strings.Join(dropped, ", ")))
		}
		if len(pinnedChanged) > 0 {
			lines = append(lines, fmt.Sprintf("pinned by you, not applied: %s", strings.Join(pinnedChanged, ", ")))
		}
		d.tellFeed(ctx, title, lines)
	} else if len(pinnedChanged) > 0 {
		d.tellFeed(ctx, fmt.Sprintf("Model chains updated (serial %d: %s)", doc.Serial, doc.Note),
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
			_, _ = storeMessage(tx, cur, v1.MessageType_MESSAGE_TYPE_INFO, body)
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
