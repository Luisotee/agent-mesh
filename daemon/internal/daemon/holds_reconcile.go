package daemon

import (
	"context"
	"strings"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/hook"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// A hold recorded at a CLI's usage limit (a 429 that says "resets in 60h") outlives a plan that resets its window
// early, so a fresh usage reading is held against it: a hold goes when every window it could be caused by shows room,
// and comes in to the reset of a window that is still spent. A reading older than the hold never lifts it.
const (
	// holdResetSlack is how far a window's reset may be from the hold's end for the two to be the same window.
	holdResetSlack = 10 * time.Minute
	// agyNearEmpty and agyEmptyMargin: agy answers 429 while /usage still shows 1% left in the same window (seen live), so
	// a row of the hold's own window with up to agyNearEmpty left is still spent, and one with up to agyEmptyMargin left
	// whose reset is unknown or no later than the hold's too.
	agyNearEmpty   = 5
	agyEmptyMargin = 2
	// claudeSpent and claudeNearSpent are the same for Claude's windows, by percent used.
	claudeSpent     = 98
	claudeNearSpent = 95
)

func absDur(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// agyRowStale reports whether a row's window has reset since the reading it came from: it is full again, whatever the
// reading says.
func agyRowStale(row agy.UsageRow, readingAt, now time.Time) bool {
	rt, ok := parseAgyReset(row.Resets, readingAt)
	return ok && !now.Before(rt)
}

// agyRowsExpired reports whether a window of the reading reset after it was taken, so the reading is worth taking again.
func agyRowsExpired(rows []agy.UsageRow, readingAt, now time.Time) bool {
	for _, row := range rows {
		if rt, ok := parseAgyReset(row.Resets, readingAt); ok && rt.After(readingAt) && !now.Before(rt) {
			return true
		}
	}
	return false
}

// liveAgyRows are the rows whose window has not reset since the reading.
func liveAgyRows(rows []agy.UsageRow, readingAt, now time.Time) []agy.UsageRow {
	var out []agy.UsageRow
	for _, row := range rows {
		if !agyRowStale(row, readingAt, now) {
			out = append(out, row)
		}
	}
	return out
}

// holdVerdict is what a reconciliation does to one hold.
type holdVerdict struct {
	account string
	model   string
	lift    bool
	// shorten, when not zero, is the earlier end to hold until instead.
	shorten time.Time
}

// decide turns what the windows a hold covers say into a verdict: spent[i] says whether window i is still spent, and
// reset[i] its reset (zero when unknown). Nothing live to read leaves the hold as it is.
func decide(h store.ModelLimit, spent []bool, resets []time.Time, now time.Time) (holdVerdict, bool) {
	if len(spent) == 0 {
		return holdVerdict{}, false
	}
	var latest time.Time
	any, unknown := false, false
	for i, sp := range spent {
		if !sp {
			continue
		}
		any = true
		if rt := resets[i]; !rt.After(now) {
			unknown = true // a spent window with no reset to read: the hold may still be right
		} else if rt.After(latest) {
			latest = rt
		}
	}
	switch {
	case !any:
		return holdVerdict{account: h.Account, model: h.Model, lift: true}, true
	case !unknown && !latest.IsZero() && latest.Before(h.Until):
		return holdVerdict{account: h.Account, model: h.Model, shorten: latest}, true
	}
	return holdVerdict{}, false
}

func (d *Daemon) applyHoldVerdicts(ctx context.Context, kind string, verdicts []holdVerdict, readingAt time.Time) {
	if len(verdicts) == 0 {
		return
	}
	err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		for _, v := range verdicts {
			until := tx.Now() // a lift: ended now, the row kept (see ReviseModelLimit)
			if !v.shorten.IsZero() {
				until = v.shorten
			}
			// Checked again in the transaction: a limit hit recorded while the reading was being read is newer than it.
			if _, err := tx.ReviseModelLimit(kind, v.account, v.model, until, readingAt); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil && ctx.Err() == nil {
		d.log.Warn("reconciling usage-limit holds", "kind", kind, "err", err)
	}
}

// reconcileAgyHolds checks agy's holds against a usage reading. It reads and resolves model names outside the store's
// writer lock (it may run `agy models`), and writes once.
func (d *Daemon) reconcileAgyHolds(ctx context.Context, account string, rows []agy.UsageRow, readingAt time.Time) {
	now := d.now()
	limits, err := d.store.Read(ctx).ModelLimits(agy.Kind)
	if err != nil {
		return
	}
	var verdicts []holdVerdict
	for _, h := range limits {
		// A reading speaks for one login: only that account's holds are checked against it.
		if h.Account != account || !h.Until.After(now) || !readingAt.After(h.UpdatedAt) {
			continue
		}
		cover := rows
		if h.Model != holdAll {
			id, disp := d.resolveAgyModelDisplay(ctx, h.Model, "", true)
			cover = agy.ModelRows(id, disp, rows)
		}
		var spent []bool
		var resets []time.Time
		for _, row := range cover {
			rt, has := parseAgyReset(row.Resets, readingAt)
			if has && !now.Before(rt) {
				continue // reset since the reading
			}
			if !has {
				rt = time.Time{}
			}
			near := has && absDur(rt.Sub(h.Until)) <= holdResetSlack
			sp := row.Left == 0 ||
				(row.Left <= agyNearEmpty && near) ||
				(row.Left <= agyEmptyMargin && (!has || !rt.After(h.Until.Add(holdResetSlack))))
			spent, resets = append(spent, sp), append(resets, rt)
		}
		if v, ok := decide(h, spent, resets, now); ok {
			verdicts = append(verdicts, v)
		}
	}
	d.applyHoldVerdicts(ctx, agy.Kind, verdicts, readingAt)
}

// reconcileClaudeHolds is the same for Claude's plan holds. A hold on a Go model (the canary's) is no plan hold and is
// left to the canary.
func (d *Daemon) reconcileClaudeHolds(ctx context.Context, account string, snap *hook.ClaudeUsageSnapshot) {
	snapAt := snapshotTime(snap)
	if snapAt.IsZero() {
		return
	}
	now := d.now()
	limits, err := d.store.Read(ctx).ModelLimits(claude.Kind)
	if err != nil {
		return
	}
	var verdicts []holdVerdict
	for _, h := range limits {
		// A snapshot speaks for one login: only that account's holds are checked against it.
		if h.Account != account || strings.HasPrefix(h.Model, opencodeGoPrefix) || !h.Until.After(now) || !snapAt.After(h.UpdatedAt) {
			continue
		}
		var spent []bool
		var resets []time.Time
		// A snapshot that leaves out a window the hold could be caused by says nothing about it: a missing window
		// is not an unspent one, so the hold stays (only a window it shows as reset since the reading may lift or
		// shorten it, #442).
		missing := false
		for _, meta := range claudeWindowOrder {
			if h.Model != holdAll && !claudeWindowApplies(meta.key, h.Model) {
				continue
			}
			w, ok := snap.Windows[meta.key]
			if !ok {
				// Claude reports the per-family weekly windows only when the family has usage; an absent
				// one is not applicable, not a gap in the reading (requiring it kept every hold forever).
				if meta.key != "five_hour" && meta.key != "seven_day" {
					continue
				}
				missing = true
				continue
			}
			if claudeWindowStale(w, now) {
				continue
			}
			rt, has := parseClaudeReset(w.Resets)
			sp := w.Used >= claudeSpent || (w.Used >= claudeNearSpent && has && absDur(rt.Sub(h.Until)) <= holdResetSlack)
			spent, resets = append(spent, sp), append(resets, rt)
		}
		if missing {
			spent, resets = append(spent, true), append(resets, time.Time{})
		}
		if v, ok := decide(h, spent, resets, now); ok {
			verdicts = append(verdicts, v)
		}
	}
	d.applyHoldVerdicts(ctx, claude.Kind, verdicts, snapAt)
}

// reconcileCodexHolds checks Codex holds against a fresh app-server reading, as the Claude and agy ones do: a
// hold goes when no window it could be caused by is still spent, and shortens to a still-spent window's reset.
func (d *Daemon) reconcileCodexHolds(ctx context.Context, account string, r *codexRateReading) {
	if r == nil || r.at.IsZero() {
		return
	}
	now := d.now()
	limits, err := d.store.Read(ctx).ModelLimits(codex.Kind)
	if err != nil {
		return
	}
	var verdicts []holdVerdict
	for _, h := range limits {
		// Only the account-wide hold is the account's windows' to judge: a hold on one model (Codex's "usage limit for
		// <model>") keeps the reset its limit named, which the account's reading does not measure.
		if h.Account != account || h.Model != holdAll || !h.Until.After(now) || !r.at.After(h.UpdatedAt) {
			continue
		}
		var spent []bool
		var resets []time.Time
		for _, w := range r.windows {
			if codexWindowStale(w.resets, now) {
				continue
			}
			sp := w.used >= claudeSpent || (w.used >= claudeNearSpent && !w.resets.IsZero() && absDur(w.resets.Sub(h.Until)) <= holdResetSlack)
			spent, resets = append(spent, sp), append(resets, w.resets)
		}
		if r.seen < 2 {
			// A response missing a window says nothing about it (as reconcileClaudeHolds treats a missing
			// core window): one non-spent window alone must not lift the hold.
			spent, resets = append(spent, true), append(resets, time.Time{})
		}
		if v, ok := decide(h, spent, resets, now); ok {
			verdicts = append(verdicts, v)
		}
	}
	d.applyHoldVerdicts(ctx, codex.Kind, verdicts, r.at)
}

// hasActiveHolds reports whether the kind has a usage-limit hold still running (a Go model's canary hold on Claude is
// not one).
func (d *Daemon) hasActiveHolds(r store.Reader, kind string) bool {
	limits, err := r.ModelLimits(kind)
	if err != nil {
		return false
	}
	now := d.now()
	for _, h := range limits {
		if h.Until.After(now) && !(kind == claude.Kind && strings.HasPrefix(h.Model, opencodeGoPrefix)) {
			return true
		}
	}
	return false
}
