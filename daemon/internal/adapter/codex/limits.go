package codex

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
)

// Codex at a usage limit (from its source, openai/codex main via context7, 2026-12-19; unverified live, as the rest
// of this adapter): Codex has no StopFailure hook, and the only hook that carries an API error is PostModelRequest
// (`status: "failed"`, `error`: the error's Display). A usage limit is not retried, and its Display is
// UsageLimitReachedError's: "You’ve hit your usage limit. <promo>, or try again at 3:04 PM." (a reset today, in the
// host's local time), "… try again at Dec 12th, 2026 3:04 PM." (a later day), "… try again later." (none), or, for
// one model's limit, "You’ve hit your usage limit for <name>. Switch to another model now, or try again at …".
// Older versions said "… or try again in 4 days 3 hours 2 minutes.". An API key's spent quota is "Quota exceeded".
// Every other failed request (a retry, a capacity error, a bad request) is Codex's own to handle: no event.

var (
	usageLimitRE = regexp.MustCompile(`(?i)you[’']ve hit your usage limit(?:\s+for\s+([^.\n]+))?|\bquota exceeded\b`)
	// resetAtRE reads "try again at 3:04 PM" or "try again at Dec 12th, 2026 3:04 PM".
	resetAtRE = regexp.MustCompile(`(?i)try again at\s+(?:([a-z]{3})\s+(\d{1,2})(?:st|nd|rd|th)?,\s+(\d{4})\s+)?(\d{1,2}):(\d{2})\s*([ap])m\b`)
	// resetInRE reads "try again in 4 days 3 hours 2 minutes" (any of its parts).
	resetInRE   = regexp.MustCompile(`(?i)try again in\s+((?:\d+\s*(?:days?|hours?|minutes?|mins?|seconds?|secs?)[\s,and]*)+)`)
	resetPartRE = regexp.MustCompile(`(?i)(\d+)\s*(day|hour|min|sec)`)
)

var months = map[string]time.Month{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8,
	"sep": 9, "oct": 10, "nov": 11, "dec": 12}

// limitOf reads a failed PostModelRequest's error as a usage limit, with the reset it names.
func limitOf(errText string, fired time.Time) (*adapterv1.RateLimited, bool) {
	m := usageLimitRE.FindStringSubmatch(errText)
	if m == nil {
		return nil, false
	}
	out := &adapterv1.RateLimited{Message: firstLine(errText), AllModels: strings.TrimSpace(m[1]) == ""}
	if at, ok := resetAt(errText, fired); ok {
		out.ResetAt = timestamppb.New(at)
	} else if in, ok := resetIn(errText); ok {
		out.ResetIn = in.String()
	}
	return out, true
}

// resetAt is the "try again at" time, in the host's local zone (Codex formats it in its own, the same host's). A bare
// time of day already past is tomorrow's.
func resetAt(text string, fired time.Time) (time.Time, bool) {
	m := resetAtRE.FindStringSubmatch(text)
	if m == nil {
		return time.Time{}, false
	}
	hour, _ := strconv.Atoi(m[4])
	minute, _ := strconv.Atoi(m[5])
	if hour < 1 || hour > 12 || minute > 59 {
		return time.Time{}, false
	}
	hour %= 12
	if strings.EqualFold(m[6], "p") {
		hour += 12
	}
	now := fired.In(time.Local)
	if m[1] == "" {
		at := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, time.Local)
		if !at.After(now) {
			at = at.AddDate(0, 0, 1)
		}
		return at, true
	}
	month, ok := months[strings.ToLower(m[1])]
	if !ok {
		return time.Time{}, false
	}
	day, _ := strconv.Atoi(m[2])
	year, _ := strconv.Atoi(m[3])
	return time.Date(year, month, day, hour, minute, 0, 0, time.Local), true
}

// resetIn is the "try again in" duration.
func resetIn(text string) (time.Duration, bool) {
	m := resetInRE.FindStringSubmatch(text)
	if m == nil {
		return 0, false
	}
	var d time.Duration
	for _, p := range resetPartRE.FindAllStringSubmatch(m[1], -1) {
		n, _ := strconv.Atoi(p[1])
		switch strings.ToLower(p[2]) {
		case "day":
			d += time.Duration(n) * 24 * time.Hour
		case "hour":
			d += time.Duration(n) * time.Hour
		case "min":
			d += time.Duration(n) * time.Minute
		case "sec":
			d += time.Duration(n) * time.Second
		}
	}
	return d, d > 0
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}
