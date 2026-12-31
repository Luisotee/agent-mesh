package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	// webappUsageStale is how old a site's meter reading may be before a pick or a view starts a new read in the background.
	webappUsageStale = 5 * time.Minute
	// webappUsageTimeout ends one read of a site's meter, however far it got.
	webappUsageTimeout = 3 * time.Minute
	// webappUsageGroup is the browser tab group the meter read's tab is opened in (a group of its own, never a courier's).
	webappUsageGroup = "agent-mesh-usage"
)

// webappWindow is one quota window of a web app's own meter, as its page shows it.
type webappWindow struct {
	Name       string // "rolling" (5 hours) or "weekly"
	Used       float64
	Resets     time.Time
	ResetsText string
}

// webappReading is a site's meter as read: its windows, when, and why there is none (`Why`, empty when there are windows).
type webappReading struct {
	Windows   []webappWindow
	FetchedAt time.Time
	Why       string
}

// webappUsageRead is the site's meter as last read. It never waits for the page: a reading older than webappUsageStale (or
// none yet) starts a read in the background, and the caller gets what is cached now. A site whose recipe says `none` has no
// meter and no reading.
func (d *Daemon) webappUsageRead(w *webappRecipe) webappReading {
	if w.Usage == "none" || w.Usage == "" {
		return webappReading{Why: "none: the app shows no meter"}
	}
	d.webappUsageMu.Lock()
	if d.webappUsage == nil {
		d.webappUsage = map[string]webappReading{}
		d.webappBusy = map[string]bool{}
	}
	rd, have := d.webappUsage[w.Name]
	stale := !have || d.nowTime().Sub(rd.FetchedAt) > webappUsageStale
	start := stale && !d.webappBusy[w.Name]
	if start {
		d.webappBusy[w.Name] = true
	}
	d.webappUsageMu.Unlock()
	if start {
		d.goBG(func() { d.refreshWebappUsage(w) })
	}
	if !have {
		return webappReading{Why: "not read yet"}
	}
	return rd
}

// webappUsageNow reads the site's meter now and waits for it (webappUsageTimeout at most): for a collector's own
// goroutine that must know, never for a request. No windows when the site has no meter or the read failed.
func (d *Daemon) webappUsageNow(ctx context.Context, w *webappRecipe) webappReading {
	if w.Usage == "none" || w.Usage == "" {
		return webappReading{}
	}
	ctx, cancel := context.WithTimeout(ctx, webappUsageTimeout)
	defer cancel()
	rd := d.readWebappUsage(ctx, w)
	rd.FetchedAt = d.nowTime()
	if len(rd.Windows) > 0 {
		d.webappUsageMu.Lock()
		if d.webappUsage == nil {
			d.webappUsage = map[string]webappReading{}
			d.webappBusy = map[string]bool{}
		}
		d.webappUsage[w.Name] = rd
		d.webappUsageMu.Unlock()
	}
	return rd
}

// refreshWebappUsage reads a site's meter once and caches it. A failed read caches its reason, so a view shows why.
func (d *Daemon) refreshWebappUsage(w *webappRecipe) {
	ctx, cancel := d.stopCtx()
	defer cancel()
	ctx, cancel2 := context.WithTimeout(ctx, webappUsageTimeout)
	defer cancel2()
	started := d.nowTime()
	rd := d.readWebappUsage(ctx, w)
	rd.FetchedAt = d.nowTime()
	d.webappUsageMu.Lock()
	if cur := d.webappUsage[w.Name]; len(rd.Windows) > 0 || !cur.FetchedAt.After(started) {
		d.webappUsage[w.Name] = rd // a failed read never replaces one that worked meanwhile (webappUsageNow)
	}
	d.webappBusy[w.Name] = false
	d.webappUsageMu.Unlock()
}

// readWebappUsage opens the recipe's meter page in its own tab, runs the recipe's script there and closes the tab. Read
// only: the script clicks nothing and sends nothing.
func (d *Daemon) readWebappUsage(ctx context.Context, w *webappRecipe) webappReading {
	r := d.store.Read(ctx)
	bin, ok := d.browseBinary(r)
	browser := d.webappBrowser(r)
	if !ok || browser == "" {
		return webappReading{Why: "none: no browse binary or no web app browser set"}
	}
	if filepath.Base(w.UsageScript) != w.UsageScript {
		return webappReading{Why: "the recipe's usage_script names a path"}
	}
	script := filepath.Join(d.rt.cfg.Share, "webapps", w.UsageScript)
	if _, err := os.Stat(script); err != nil {
		return webappReading{Why: "the recipe's usage_script is missing"}
	}
	nav, err := runBrowse(ctx, bin, "navigate", w.Usage, "--browser", browser, "--group", webappUsageGroup, "--readOnly")
	if err != nil {
		return webappReading{Why: "reading the meter: " + err.Error()}
	}
	tab := tabIDOf(nav)
	if tab == "" {
		return webappReading{Why: "reading the meter: the browser gave no tab"}
	}
	defer func() { _, _ = runBrowse(context.Background(), bin, "tabs", "close", "--tab", tab) }()
	out, err := runBrowse(ctx, bin, "execute", "--file", script, "--tab", tab)
	if err != nil {
		return webappReading{Why: "reading the meter: " + err.Error()}
	}
	return parseWebappUsage(out, d.nowTime())
}

// runBrowse runs the browse binary with its own fixed arguments and returns its stdout.
func runBrowse(ctx context.Context, bin string, args ...string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd := proc.CommandContext(ctx, bin, args...) //nolint:gosec // G204: the browse binary the daemon resolved, with fixed arguments and recipe values
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("browse %s: %w: %s", args[0], err, bytes.TrimSpace(stderr.Bytes()))
	}
	return out, nil
}

// tabIDOf reads the tab a browse command opened from its JSON output (`tab`, `tabId` or `id`).
func tabIDOf(out []byte) string {
	var m map[string]any
	if json.Unmarshal(bytes.TrimSpace(out), &m) != nil {
		return ""
	}
	for _, k := range []string{"tab", "tabId", "id"} {
		switch v := m[k].(type) {
		case string:
			if v != "" {
				return v
			}
		case float64: // the browse prints a tab's id as a number
			return strconv.FormatInt(int64(v), 10)
		}
	}
	return ""
}

// parseWebappUsage reads the script's JSON out of the browse output: {"windows":[…]} or {"none":"why"}. Anything else is
// no reading (never a guessed number).
func parseWebappUsage(out []byte, now time.Time) webappReading {
	s := string(out)
	i, j := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if i < 0 || j < i {
		return webappReading{Why: "none: the page gave no meter"}
	}
	var got struct {
		Windows []struct {
			Name   string  `json:"name"`
			Used   float64 `json:"used"`
			Resets string  `json:"resets"`
		} `json:"windows"`
		None string `json:"none"`
	}
	if err := json.Unmarshal([]byte(s[i:j+1]), &got); err != nil {
		return webappReading{Why: "none: the page's meter did not parse"}
	}
	if got.None != "" {
		return webappReading{Why: "none: " + got.None}
	}
	var rd webappReading
	for _, w := range got.Windows {
		if w.Name != "rolling" && w.Name != "weekly" {
			continue
		}
		rd.Windows = append(rd.Windows, webappWindow{Name: w.Name, Used: w.Used, Resets: parseWebappResets(w.Resets, now), ResetsText: w.Resets})
	}
	if len(rd.Windows) == 0 {
		rd.Why = "none: the page shows no window"
	}
	return rd
}

var (
	resetsAtRe = regexp.MustCompile(`^Resets at (\d{1,2}):(\d{2})$`)
	resetsOnRe = regexp.MustCompile(`^Resets on (\d{1,2}) (\w{3,9}) at (\d{1,2}):(\d{2})$`)
)

// parseWebappResets reads a window's reset as the page words it (`Resets at 18:07`, `Resets on 22 Dec at 18:07`) in the
// daemon's local time: the next such time after now. A text it does not know is the zero time (no reserve from it).
func parseWebappResets(text string, now time.Time) time.Time {
	loc := now.Location()
	text = strings.TrimSpace(text)
	if m := resetsAtRe.FindStringSubmatch(text); m != nil {
		var h, mi int
		fmt.Sscanf(m[1]+" "+m[2], "%d %d", &h, &mi)
		t := time.Date(now.Year(), now.Month(), now.Day(), h, mi, 0, 0, loc)
		if !t.After(now) {
			t = t.AddDate(0, 0, 1)
		}
		return t
	}
	if m := resetsOnRe.FindStringSubmatch(text); m != nil {
		day, mon := m[1], m[2]
		var h, mi int
		fmt.Sscanf(m[3]+" "+m[4], "%d %d", &h, &mi)
		for year := now.Year(); year <= now.Year()+1; year++ {
			t, err := time.ParseInLocation("2 Jan 2006 15:04", fmt.Sprintf("%s %s %d %02d:%02d", day, monthAbbrev(mon), year, h, mi), loc)
			if err == nil && t.After(now) {
				return t
			}
		}
	}
	return time.Time{}
}

// monthAbbrev is the three-letter English month a page's `22 December` or `22 Dec` names.
func monthAbbrev(m string) string {
	if len(m) >= 3 {
		return strings.ToUpper(m[:1]) + strings.ToLower(m[1:3])
	}
	return m
}

// webappUsageHold is the reserve check for a site's own meter: a window at or over its reserve (`quota_stop` for the
// rolling one, `quota_stop_weekly` for the weekly one: the same settings the CLIs use, 90 by default) holds the site until
// that window resets. A window with no reset time holds nothing; a site with no reading holds nothing (never a lock-out).
func (d *Daemon) webappUsageHold(r store.Reader, rd webappReading, now time.Time) time.Time {
	short := d.percentSetting(r, "quota_stop", 90)
	weekly := d.percentSetting(r, "quota_stop_weekly", 90)
	var until time.Time
	for _, w := range rd.Windows {
		lim := short
		if w.Name == "weekly" {
			lim = weekly
		}
		if w.Used >= lim && w.Resets.After(now) && w.Resets.After(until) {
			until = w.Resets
		}
	}
	return until
}

// webappQuotaView is a reading's windows as the view shows them.
func webappQuotaView(rd webappReading, now time.Time) []*v1.WebappWindow {
	var out []*v1.WebappWindow
	for _, w := range rd.Windows {
		out = append(out, &v1.WebappWindow{Name: w.Name, UsedPercent: w.Used, ResetsAt: timestampOrNil(w.Resets),
			ResetsText: w.ResetsText, ReadAt: timestampOrNil(rd.FetchedAt)})
	}
	return out
}

func timestampOrNil(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}
