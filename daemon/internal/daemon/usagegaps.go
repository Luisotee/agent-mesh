package daemon

import (
	"maps"
	"os"
	"slices"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// The windows a plan's meter may have, as CliUsageWindow.label, GoUsageWindow.label and UsageGap.window name them.
const (
	usageWindowShort = "5h"
	usageWindowWeek  = "week"
	usageWindowMonth = "month"
)

// windowWord is a long window's label as prose ("weekly"/"monthly"), for messages and notes.
func windowWord(label string) string {
	if label == usageWindowMonth {
		return "monthly"
	}
	return "weekly"
}

// noSuchLimit is what a CLI's own docs or meter rule out for all of its plans. A window that is not here and has no figure
// is "not reported": several plans lack one (Codex Pro and agy's free plan have no five-hour limit), and the meter
// doesn't say which it is.
//
//   - Claude: "a five-hour session limit and a weekly limit" (support.claude.com, 11145838).
//   - agy: 5-hour and weekly, or weekly alone (its bundled plans-and-billing.md).
//   - Codex: a monthly spend limit only where a workspace sets one, which its meter then sends (codexSpendLimit).
//   - Grok Build: `grok usage --json` has one pool, weekly or monthly by plan (the reading's window decides
//     which of the other long window the plan lacks; see usageGaps).
var noSuchLimit = map[string]map[string]string{
	claude.Kind: {usageWindowMonth: "Claude's plans have a five-hour and a weekly limit, no monthly one"},
	agy.Kind:    {usageWindowMonth: "Antigravity's plans have no monthly limit"},
	codex.Kind:  {usageWindowMonth: "Codex reports no monthly spend limit for this account"},
	cursor.Kind: {
		usageWindowShort: "Grok Build has one pool limit, no five-hour one",
	},
}

// usageGaps names, for every meter with a reading in the answer, the windows it has no figure for, and why. oldSpend has the
// accounts whose Codex spend limit was left out because its reading is from before the reset.
func (d *Daemon) usageGaps(u *v1.GetUsageResponse, oldSpend map[string]bool) []*v1.UsageGap {
	var out []*v1.UsageGap
	add := func(cli, account string, read bool, has []string) {
		if !read {
			return // no reading at all: the account has no meter to complete
		}
		for _, window := range []string{usageWindowShort, usageWindowWeek, usageWindowMonth} {
			if slices.Contains(has, window) {
				continue
			}
			gap := &v1.UsageGap{Cli: cli, Account: account, Window: window, Reason: v1.UsageGapReason_USAGE_GAP_REASON_NOT_REPORTED, About: "The last reading doesn't give this limit; the plan may not have it"}
			if cli == cursor.Kind && window != usageWindowShort {
				// Grok Build's one pool is weekly or monthly in this reading (its label is in has): the other
				// long window has no limit on this plan, not merely no figure this time.
				other := usageWindowWeek
				if slices.Contains(has, usageWindowMonth) {
					other = usageWindowMonth
				}
				if window != other {
					gap.Reason = v1.UsageGapReason_USAGE_GAP_REASON_NO_LIMIT
					gap.About = "Grok Build's pool is " + windowWord(other) + " in this reading, with no " + windowWord(window) + " limit"
				}
			} else if cli == codex.Kind && window == usageWindowMonth && oldSpend[account] {
				gap.About = "The monthly spend limit has reset since the last reading"
			} else if about := noSuchLimit[cli][window]; about != "" {
				gap.Reason, gap.About = v1.UsageGapReason_USAGE_GAP_REASON_NO_LIMIT, about
			} else if cli == agy.Kind && window == usageWindowShort && d.agyShortWindowOff(account) {
				gap.Reason, gap.About = v1.UsageGapReason_USAGE_GAP_REASON_OFF, "Antigravity reports its five-hour limit as disabled, as it does once the weekly limit is spent"
			}
			out = append(out, gap)
		}
	}
	of := func(account string, c *v1.ClaudeUsage, rows []*v1.AgyUsageRow, meter []*v1.GoUsageWindow, windows []*v1.CliUsageWindow) {
		var has []string
		for _, w := range c.GetWindows() {
			if w.Key == "five_hour" {
				has = append(has, usageWindowShort)
			} else if w.Key == "seven_day" {
				has = append(has, usageWindowWeek)
			}
		}
		add(claude.Kind, account, len(c.GetWindows()) > 0, has)
		add(agy.Kind, account, len(rows) > 0, agyWindows(rows))
		has = nil
		for _, w := range meter {
			has = append(has, w.Label)
		}
		add(opencode.Kind, account, len(has) > 0, has)
		for _, kind := range []string{codex.Kind, cursor.Kind} {
			has = nil
			for _, w := range windows {
				if w.Cli == kind {
					has = append(has, w.Label)
				}
			}
			add(kind, account, len(has) > 0, has)
		}
	}
	of("", u.Claude, u.AgyRows, u.Go, u.CliWindows)
	for _, a := range u.Accounts {
		of(a.Account, a.Claude, a.AgyRows, a.Go, a.CliWindows)
	}
	return out
}

// agyWindows is the windows every pool of an agy reading has a figure for. One that a single pool lacks counts as missing:
// a client shows the pool in use, and leaves a gap aside where that one has the figure.
func agyWindows(rows []*v1.AgyUsageRow) []string {
	pools := map[string][]string{}
	for _, r := range rows {
		window := usageWindowShort
		if (agy.UsageRow{Label: r.Label}).Weekly() {
			window = usageWindowWeek
		}
		pools[r.Group] = append(pools[r.Group], window)
	}
	var has []string
	for _, window := range []string{usageWindowShort, usageWindowWeek} {
		if !slices.ContainsFunc(slices.Collect(maps.Values(pools)), func(w []string) bool { return !slices.Contains(w, window) }) {
			has = append(has, window)
		}
	}
	return has
}

// agyShortWindowOff reads the account's stored report, which keeps the rows ParseUsage leaves out.
func (d *Daemon) agyShortWindowOff(account string) bool {
	b, err := os.ReadFile(d.paths.AgyUsageFor(account))
	return err == nil && agy.ShortWindowOff(string(b))
}
