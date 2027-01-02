package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"github.com/Luisotee/agent-mesh/daemon/internal/version"
)

// Sharing rating evidence: one host sees too few jobs on most models to tell a rating is wrong, so each host sends the
// maintainers the counts behind `mesh ratings`, anonymously, once a day since its last successful send (at most 30
// days). Only counts leave the host, per model of the signed catalog (a host's own pinned or local model never), CLI,
// job and level and model version, with size-band counts, the signed catalog's rating for that cell, the daemon's
// version, the chains serial and the window's length: no repo, path, run, agent, task, PR, exact size, incident text,
// account, host id or time of day. The payload is built here from those fields alone (no agent writes any of it),
// shown in full by `mesh ratings share`, and POSTed without any credential to `ratings.share_url` (the maintainers'
// collector, daemon/packaging/ratings-collector). On by default (the user's decision, disclosed by install.sh, a
// lead that helps set up and docs/configuration.md); `ratings.share` false turns it off, as DO_NOT_TRACK does. A missing or
// failing collector is a log line, never a notice, a retry storm or a block.
const (
	ratingsShareWindow    = 30 * 24 * time.Hour        // the most a share counts back: since the last successful send, at most this
	ratingsShareEvery     = 24 * time.Hour             // one share per host in this time
	ratingsShareRetry     = 24 * time.Hour             // after a failed send, the next try
	ratingsShareTick      = time.Hour                  // how often the loop looks whether a share is due
	ratingsShareFirst     = time.Hour                  // the loop's first look after the daemon starts
	ratingsShareFirstWait = 24 * time.Hour             // a host\'s very first share waits this after the user is told (shareIntro)
	ratingsShareMax       = 256 << 10                  // the payload's size cap (the collector's own is the same)
	ratingsShareMeta      = "ratings.share.next"       // meta: unix seconds before which no share is sent
	ratingsShareLast      = "ratings.share.last"       // meta: unix seconds of the last successful send
	ratingsShareTold      = "ratings.share.told"       // meta: set once the user was told sharing is on (a new or an upgraded host)
	ratingsShareToldDaily = "ratings.share.told_daily" // meta: set once told the daily pace and version/size-band facts (hosts first told weekly get this once)
	ratingsShareSchema    = 2                          // the payload's format, checked by the collector (schema 1 still accepted)
)

// ratingsShareOn reports `ratings.share` (on by default), off under DO_NOT_TRACK (any value but empty, 0 or false).
func (d *Daemon) ratingsShareOn(ctx context.Context) bool {
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("DO_NOT_TRACK"))); v != "" && v != "0" && v != "false" {
		return false
	}
	v, err := d.Setting(d.store.Read(ctx), "ratings.share")
	on, ok := v.(bool)
	return err == nil && ok && on // an unreadable setting is off
}

// sharedBand is one size band's counts: changed lines up to 100, 300, 800, or more.
type sharedBand struct {
	Band    string `json:"band"`
	N       int64  `json:"n,omitempty"`
	Serious int64  `json:"serious,omitempty"`
}

var sharedBandNames = []string{"le100", "le300", "le800", "gt800"}

func sharedBands(b *v1.RatingBands) []sharedBand {
	if b == nil {
		return nil
	}
	var out []sharedBand
	for i, name := range sharedBandNames {
		var n, s int64
		if i < len(b.Counts) {
			n = b.Counts[i]
		}
		if i < len(b.Serious) {
			s = b.Serious[i]
		}
		if n > 0 {
			out = append(out, sharedBand{Band: name, N: n, Serious: s})
		}
	}
	return out
}

// shareVersion keeps only versions the collector's pattern takes (strip a "[1m]" style suffix first); anything
// else is omitted rather than refusing the whole payload.
func shareVersion(v string) string {
	if i := strings.Index(v, "["); i >= 0 {
		v = v[:i]
	}
	if v == "" || len(v) > 64 {
		return ""
	}
	for _, r := range v {
		switch {
		case r >= '0' && r <= '9', r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r == '.', r == '_', r == '+', r == '-':
		default:
			return ""
		}
	}
	return v
}

// sharedCell is what one cell sends: counts and the catalog's names, nothing of the host's.
type sharedCell struct {
	Model          string       `json:"model"`
	CLI            string       `json:"cli"`
	Job            string       `json:"job"`
	Level          string       `json:"level"`
	Version        string       `json:"version,omitempty"`
	AuthorBands    []sharedBand `json:"author_bands,omitempty"`
	ReviewerBands  []sharedBand `json:"reviewer_bands,omitempty"`
	Rating         string       `json:"rating,omitempty"`
	PRs            int64        `json:"prs,omitempty"`
	Rounds         int64        `json:"rounds,omitempty"`
	FixRounds      int64        `json:"fix_rounds,omitempty"`
	Findings       int64        `json:"findings,omitempty"`
	Agreed         int64        `json:"agreed,omitempty"`
	Blocking       int64        `json:"blocking,omitempty"`
	Reviews        int64        `json:"reviews,omitempty"`
	ReviewFindings int64        `json:"review_findings,omitempty"`
	ReviewAgreed   int64        `json:"review_agreed,omitempty"`
	UpSwitches     int64        `json:"up_switches,omitempty"`
	Failed         int64        `json:"failed,omitempty"`
	ClosedUnmerged int64        `json:"closed_unmerged,omitempty"`
	Overruled      int64        `json:"overruled,omitempty"`
}

type sharePayload struct {
	Schema  int          `json:"schema"`
	Version string       `json:"version"`
	Serial  int64        `json:"chains_serial"`
	Days    int          `json:"window_days"`
	Cells   []sharedCell `json:"cells"`
}

// sharedCells keeps the cells of models the signed catalog names, on a CLI route it names (including signed-catalog
// local models expanded onto their real CLIs, never the synthetic `local` key or host-pinned local models), at a
// known level, with the signed catalog's rating (never this host's pin: the evidence is against the rating everyone
// gets), and drops everything a cell holds beyond the counts.
func (d *Daemon) sharedCells(cells []*v1.RatingCell) []sharedCell {
	base := d.appliedModels()
	signed := make(map[string]settings.CatalogModel, len(base))
	for k, m := range base {
		cp := m
		if m.Routes != nil {
			cp.Routes = make(map[string]settings.CatalogRoute, len(m.Routes))
			for cli, rt := range m.Routes {
				cp.Routes[cli] = rt
			}
		}
		signed[k] = cp
	}
	signed = expandLocalRoutes(signed)
	levels := map[string]bool{"light": true, "mid": true, "strong": true}
	var out []sharedCell
	for _, c := range cells {
		m, ok := signed[c.CatalogModel]
		if !ok || c.Cli == "local" || !levels[c.Level] {
			continue
		}
		if c.Prs+c.Reviews+c.UpSwitches+c.Failed+c.ClosedUnmerged+c.Overruled == 0 {
			continue // a worker cell with only guidance or notes, which stay local
		}
		if rt, rok := m.Routes[c.Cli]; !rok || rt.ID != c.Model {
			continue
		}
		rating := ""
		if lvl, rated := ratingOf(signed, c.Cli, c.Model, routing.Kind(c.Job)); rated {
			rating = lvl.String()
		}
		out = append(out, sharedCell{Model: c.CatalogModel, CLI: c.Cli, Job: c.Job, Level: c.Level, Version: shareVersion(c.Version),
			AuthorBands: sharedBands(c.AuthorBands), ReviewerBands: sharedBands(c.ReviewerBands), Rating: rating,
			PRs: c.Prs, Rounds: c.Rounds, FixRounds: c.FixRounds, Findings: c.Findings, Agreed: c.Agreed, Blocking: c.Blocking,
			Reviews: c.Reviews, ReviewFindings: c.ReviewFindings, ReviewAgreed: c.ReviewAgreed,
			UpSwitches: c.UpSwitches, Failed: c.Failed, ClosedUnmerged: c.ClosedUnmerged, Overruled: c.Overruled})
	}
	return out
}

// shareSince is the window's start: the last successful send, at most ratingsShareWindow back (no send yet: the
// full window, whatever a preview's --since).
func (d *Daemon) shareSince(r store.Reader, until time.Time) time.Time {
	since := until.Add(-ratingsShareWindow)
	if v, err := r.Meta(ratingsShareLast); err == nil {
		if n, perr := strconv.ParseInt(v, 10, 64); perr == nil && time.Unix(n, 0).After(since) {
			return time.Unix(n, 0)
		}
	}
	return since
}

// sharePayloadJSON builds the payload since the last successful send (at most ratingsShareWindow), and how many
// cells it holds.
func (d *Daemon) sharePayloadJSON(r store.Reader) ([]byte, int, error) {
	until := d.nowTime()
	since := d.shareSince(r, until)
	cells, err := d.ratingCells(r, since, until)
	if err != nil {
		return nil, 0, err
	}
	shared := d.sharedCells(cells)
	if shared == nil {
		shared = []sharedCell{}
	}
	days := int(until.Sub(since).Round(24*time.Hour) / (24 * time.Hour))
	if days < 1 {
		days = 1
	}
	body, err := json.MarshalIndent(sharePayload{Schema: ratingsShareSchema, Version: version.Version, Serial: d.appliedSerial(),
		Days: days, Cells: shared}, "", " ")
	if err != nil {
		return nil, 0, err
	}
	if len(body) > ratingsShareMax {
		return nil, 0, fmt.Errorf("the payload is %d bytes, over the %d the collector takes", len(body), ratingsShareMax)
	}
	return body, len(shared), nil
}

func (d *Daemon) ratingsShareURL(r store.Reader) string {
	v, err := d.Setting(r, "ratings.share_url")
	if err != nil {
		return ""
	}
	s, _ := v.(string)
	return strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(s), "/"), "/v1/evidence") // the path is added on send
}

// recordShareSent stamps the last successful send, so the next share counts only what came since.
func (d *Daemon) recordShareSent(ctx context.Context, now time.Time) {
	_ = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		return tx.PutMeta(ratingsShareLast, strconv.FormatInt(now.Unix(), 10))
	})
}

// claimShare takes the daily budget: one write checks the share is due and moves `ratings.share.next` a day ahead,
// so two callers (the loop and `--send`) cannot both send. false with why when it is not due or the store fails.
func (d *Daemon) claimShare(ctx context.Context, now time.Time) (bool, string) {
	claimed, why := false, ""
	err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		v, err := tx.Meta(ratingsShareMeta)
		switch {
		case err == nil:
			if next, perr := strconv.ParseInt(v, 10, 64); perr == nil && now.Unix() < next {
				why = "not due: the next share is after " + time.Unix(next, 0).Local().Format("2006-01-02 15:04")
				return nil
			}
		case !errors.Is(err, store.ErrNotFound):
			return err
		}
		claimed = true
		return tx.PutMeta(ratingsShareMeta, strconv.FormatInt(now.Add(ratingsShareEvery).Unix(), 10))
	})
	if err != nil {
		return false, "the share's record could not be read or written: " + err.Error()
	}
	return claimed, why
}

// retryShareSoon moves the next share to ratingsShareRetry from now after a failed send, so a dead collector is tried
// once a day, not every hour and not a week later.
func (d *Daemon) retryShareSoon(ctx context.Context, now time.Time) {
	_ = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		return tx.PutMeta(ratingsShareMeta, strconv.FormatInt(now.Add(ratingsShareRetry).Unix(), 10))
	})
}

// deferShare sets the next share to until when none is set, or (orPast) when the one set is already due; it never
// shortens a budget a share has set.
func (d *Daemon) deferShare(ctx context.Context, now, until time.Time, orPast bool) {
	_ = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		v, err := tx.Meta(ratingsShareMeta)
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return err
		case !orPast || !shareDue(v, now):
			return nil
		}
		return tx.PutMeta(ratingsShareMeta, strconv.FormatInt(until.Unix(), 10))
	})
}

// postShare sends the payload, with no credential and no redirect followed; nil when the collector took it.
func postShare(ctx context.Context, url string, body []byte) error {
	rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, url+"/v1/evidence", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("the collector answered %s", resp.Status)
	}
	return nil
}

// shareIntro tells the user once, on a host's first run with sharing on (a new install or an upgrade from a
// release without it), that rating evidence is shared daily and how to turn it off, and starts the day the
// first share waits, so the notice always comes first, whoever sends. A host first told the old weekly pace
// gets one more notice of the daily pace and the two new facts sent (model version, size bands) before its
// first daily share; off stays off either way.
func (d *Daemon) shareIntro(ctx context.Context) {
	now := d.nowTime()
	if _, err := d.store.Read(ctx).Meta(ratingsShareTold); errors.Is(err, store.ErrNotFound) {
		d.deferShare(ctx, now, now.Add(ratingsShareFirstWait), false)
		n := &notice.Notice{Kind: notice.Notify, Title: say.Say("Model rating evidence is shared daily"),
			Body: say.Say("From tomorrow, once a day, agent-mesh sends its maintainers anonymous counts of how each catalog model did on this host since the last send (per model, CLI, job, level, version and size band; no repo, path, task, agent, PR, exact size, account or host id; your address is seen in transit and not stored), to correct model ratings for everyone. `mesh ratings share` shows the exact payload; `mesh set --key ratings.share --value false` turns it off."),
			Tab:  notice.TabOverview, ForUser: true, Tag: "ratings-share"}
		if d.push != nil {
			d.push.announce(ctx, &v1.Event{}, n)
		} else {
			_, _ = d.record(ctx, "", n)
		}
		_ = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
			if err := tx.PutMeta(ratingsShareTold, "1"); err != nil {
				return err
			}
			return tx.PutMeta(ratingsShareToldDaily, "1")
		})
		return
	}
	if _, err := d.store.Read(ctx).Meta(ratingsShareToldDaily); errors.Is(err, store.ErrNotFound) {
		d.deferShare(ctx, now, now.Add(ratingsShareFirstWait), true)
		n := &notice.Notice{Kind: notice.Notify, Title: say.Say("Model rating evidence is now shared daily"),
			Body: say.Say("Sharing changed from once a week to once a day since the last send (at most 30 days), and the counts now also carry the model version and size band. Still anonymous counts only (no repo, path, task, agent, PR, exact size, account or host id; your address is seen in transit and not stored). `mesh ratings share` shows the exact payload; `mesh set --key ratings.share --value false` turns it off."),
			Tab:  notice.TabOverview, ForUser: true, Tag: "ratings-share-daily"}
		if d.push != nil {
			d.push.announce(ctx, &v1.Event{}, n)
		} else {
			_, _ = d.record(ctx, "", n)
		}
		_ = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error { return tx.PutMeta(ratingsShareToldDaily, "1") })
	}
}

// shareNow sends today's share if it is on, due and holds anything. action is posted or skipped.
func (d *Daemon) shareNow(ctx context.Context) (action, reason string) {
	if !d.ratingsShareOn(ctx) {
		return "skipped", "sharing is off here (`ratings.share` false, or DO_NOT_TRACK); nothing was sent"
	}
	d.shareIntro(ctx) // a --send before the loop's first look still waits the first day
	r := d.store.Read(ctx)
	url := d.ratingsShareURL(r)
	if !strings.HasPrefix(url, "https://") {
		return "skipped", "`ratings.share_url` is not an https address; nothing was sent"
	}
	body, n, err := d.sharePayloadJSON(r)
	if err != nil {
		now := d.nowTime()
		d.deferShare(ctx, now, now.Add(ratingsShareRetry), true) // a store error or an oversize payload: again in a day
		d.log.Info("ratings: share not built; tried again in a day", "err", err)
		return "skipped", err.Error()
	}
	if n == 0 {
		now := d.nowTime()
		d.deferShare(ctx, now, now.Add(ratingsShareRetry), true) // nothing yet: look again in a day, not every hour
		return "skipped", "no cell of a signed-catalog model has data since the last share; nothing was sent"
	}
	now := d.nowTime()
	if ok, why := d.claimShare(ctx, now); !ok {
		return "skipped", why
	}
	if err := postShare(ctx, url, body); err != nil {
		d.retryShareSoon(ctx, now)
		d.log.Info("ratings: share not sent; tried again in a day", "url", url, "err", err)
		return "skipped", "the collector could not take it (" + err.Error() + "); tried again in a day"
	}
	d.recordShareSent(ctx, now)
	d.log.Info("ratings: shared the day's rating evidence", "url", url, "cells", n)
	return "posted", ""
}

// ratingsShareLoop sends the day's share when it is due: silent apart from a log line, whatever the collector does.
func (d *Daemon) ratingsShareLoop(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(ratingsShareFirst):
	}
	t := time.NewTicker(ratingsShareTick)
	defer t.Stop()
	for {
		if d.ratingsShareOn(ctx) {
			d.shareIntro(ctx)
			if v, err := d.store.Read(ctx).Meta(ratingsShareMeta); err != nil || shareDue(v, d.nowTime()) {
				d.shareNow(ctx)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func shareDue(next string, now time.Time) bool {
	n, err := strconv.ParseInt(next, 10, 64)
	return err != nil || now.Unix() >= n
}

// ShareRatings shows the exact payload a share sends, or with send sends it now (within the daily budget).
func (d *Daemon) ShareRatings(ctx context.Context, req *connect.Request[v1.ShareRatingsRequest]) (*connect.Response[v1.ShareRatingsResponse], error) {
	r := d.store.Read(ctx)
	if err := d.ratingsCaller(ctx, r); err != nil {
		return nil, err
	}
	body, _, err := d.sharePayloadJSON(r)
	if err != nil {
		return nil, err
	}
	resp := &v1.ShareRatingsResponse{Action: "preview", Text: string(body), Url: d.ratingsShareURL(r)}
	if req.Msg.Send {
		resp.Action, resp.Reason = d.shareNow(ctx)
		return connect.NewResponse(resp), nil
	}
	if !d.ratingsShareOn(ctx) {
		resp.Reason = "nothing was sent; sharing is off here (`ratings.share` false, or DO_NOT_TRACK)"
		return connect.NewResponse(resp), nil
	}
	next := "none sent yet: the first goes a day after the daemon's one-time notice about it"
	if v, merr := r.Meta(ratingsShareMeta); merr == nil {
		if n, perr := strconv.ParseInt(v, 10, 64); perr == nil {
			next = "the next is due after " + time.Unix(n, 0).Local().Format("2006-01-02 15:04")
		}
	}
	resp.Reason = "nothing was sent now; this is what the next share sends (" + next + ")"
	return connect.NewResponse(resp), nil
}
