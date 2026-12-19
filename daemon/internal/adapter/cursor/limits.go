package cursor

import (
	"regexp"
	"strings"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
)

// Grok Build at a usage limit (read live from grok 2.0.25's logs, 2026-12-19, the Free plan): the turn ends on a
// StopFailure whose `error` is the class `rate_limit`, `lastAssistantMessage` the rendered error ("You've hit your
// usage limit Premium gives you more Agent usage, …") and `errorDetails` the raw one (`Rate limited: {"message":
// "You've hit your usage limit: …","failure":"rate_limited_changeable","limitHit":{…}}`). It names no reset time, and
// `grok usage --json` read 51.5% of the weekly pool at that moment, so the hold is the daemon's `limits.hold` unless
// the pool reading shows it spent (noteLimit). Grok classifies a capacity error (503/529) as `rate_limit` too: one
// that names no usage limit stays a plain failure, as Claude's capacity 429 does.

// usageLimitRE matches the limit's own words or one of the usage failure codes grok's binary carries.
var usageLimitRE = regexp.MustCompile(`(?i)hit your usage limit|"failure"\s*:\s*"(?:rate_limited|rate_limited_changeable|free_user_usage_limit|pro_user_usage_limit|free_user_rate_limit_exceeded|pro_user_rate_limit_exceeded)"`)

// detailMessageRE is the `"message"` of the raw error detail's JSON, its readable line.
var detailMessageRE = regexp.MustCompile(`"message"\s*:\s*"([^"\n]+)"`)

// limitOf reads a StopFailure as a usage limit. The limit is the account's (one weekly pool behind every grok model),
// so it holds every model of the kind.
func limitOf(p payload) (*adapterv1.RateLimited, bool) {
	if p.Error != "" && p.Error != "rate_limit" {
		return nil, false
	}
	for _, text := range []string{p.lastMessage(), p.errorDetails()} {
		if usageLimitRE.MatchString(text) {
			detail := p.errorDetails()
			if m := detailMessageRE.FindStringSubmatch(detail); m != nil {
				detail = m[1]
			}
			return &adapterv1.RateLimited{Message: firstLine(p.lastMessage(), detail), AllModels: true}, true
		}
	}
	return nil, false
}

// failureText is what a StopFailure that isn't a usage limit says: its rendered message, else its details, else its
// class.
func failureText(p payload) string {
	if t := firstLine(p.lastMessage(), p.errorDetails(), p.Message, p.Error); t != "" {
		return t
	}
	return "error"
}

// firstLine is the first line of the first non-empty text.
func firstLine(texts ...string) string {
	for _, s := range texts {
		s = strings.TrimSpace(s)
		if i := strings.IndexByte(s, '\n'); i >= 0 {
			s = strings.TrimSpace(s[:i])
		}
		if s != "" {
			return s
		}
	}
	return ""
}
