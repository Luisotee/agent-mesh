// Package notice holds what a notification is made of: its kinds, tabs and plain-text bodies. What deserves one is
// decided in internal/daemon (notify.go), once, as a UserNotice event that the apps and the phones' pushes follow.
// A notice carries `Notify`, the host's one decision that it notifies (app.notify.enabled and app.notify.events), which
// the apps and the pushes follow with no copy of the rule.
package notice

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The kinds of a notice. `Class` maps one to the choice of the host's app.notify.events (settings.NotifyEvents) that lets it notify.
const (
	Input    = "input"
	Plan     = "plan"
	Question = "question"
	// Notify: a one-way notification the sender chose to push (`mesh send user --type notify`): it toasts at once,
	// asks nothing and never waits.
	Notify  = "notify"
	Report  = "report"
	Failed  = "failed"
	Exited  = "exited"
	Limited = "limited"
	Error   = "error"
	// Finished: an agent with no parent ended a turn, or a run finished (nothing of it is left to do or wait for).
	Finished = "finished"
	// Ready: a pull request is ready to merge where the user merges, or is one the user holds.
	Ready = "ready"
	// Answered: an agent's turn ended after the user's own prompt from an app (the answer to it).
	Answered = "answered"
	// Guidance: an agent changed the user's guidance (`mesh guidance log` shows it, `mesh guidance revert` undoes it).
	Guidance = "guidance"
	// Experiments: the server-side experiment Claude Code latched for an agent's session (`atis`) first
	// appeared or changed. Watch-only.
	Experiments = "experiments"
	// Memory asks what to close so a local model fits; Game warns that it is turned off for a game. Both can be
	// answered in the apps.
	Memory = "memory"
	Game   = "game"
)

// The screen a notification opens, as the apps name their tabs.
const (
	TabOverview = "overview"
	TabMessages = "messages"
	TabTerminal = "terminal"
	// TabChat is the agent's chat, the tab of a UserNotice (a phone's payload says TabMessages for it).
	TabChat = "chat"
)

// Notice is one notification.
type Notice struct {
	Kind    string
	Title   string
	Body    string
	AgentID string
	Tab     string
	// ForUser: the user has something to do or to know. False: only the apps' Activity list shows it.
	ForUser bool
	// Tag: a later notice with the same tag replaces the earlier one on a screen.
	Tag string
	// Notify: ForUser, and its Class is one the host's app.notify.events lists with app.notify.enabled on. Set when it is recorded.
	Notify bool
	// Worker: a worker's own notify while its run has a lead to tell the user. It is listed, and notifies only when
	// app.notify.events lists `workers`.
	Worker bool
	// NewsOn is the run this is new for the user on; empty for none.
	NewsOn string
}

// Class is the choice of app.notify.events a kind belongs to: a prompt, plan, question, failure or error is `stuck`
// (something only the user can clear), an `answered` is its own, a `notify` is its own (a one-way push the sender
// asked for), and the rest are their own.
func Class(kind string) string {
	switch kind {
	case Input, Plan, Question, Failed, Error, Memory, Game:
		return "stuck"
	}
	return kind
}

// Class is the choice of app.notify.events this notice needs to notify.
func (n *Notice) Class() string {
	if n.Worker {
		return Workers
	}
	return Class(n.Kind)
}

// Workers is the choice that lets a worker's own notify interrupt the user.
const Workers = "workers"

// Waiting reports whether the notice asks something of the user (a plan, a question, a prompt).
func (n *Notice) Waiting() bool { return n.Kind == Input || n.Kind == Plan || n.Kind == Question }

// Resolved replaces a pending notice that carries the same tag: the apps keep one
// entry per tag, so recording this clears the pending one from the user's view.
// It never notifies and is never for the user: it is history for the Activity list.
func Resolved(tag, title, body string) *Notice {
	return &Notice{Kind: Notify, Title: title, Body: body, Tab: TabOverview, Tag: tag}
}

const (
	maxBody = 200
	maxScan = 4000
)

var (
	lineMark = regexp.MustCompile(`^\s*(#{1,6}\s+|>\s*|[-*+]\s+|\d+\.\s+)`)
	fence    = regexp.MustCompile("^\\s*```\\w*\\s*$")
	code     = regexp.MustCompile("`([^`\n]+)`")
	spaces   = regexp.MustCompile(`\s+`)
)

// Line is a command or a path on one line, cut as a body is: no Markdown is read out of it.
func Line(text string) string {
	flat := strings.Join(strings.Fields(text), " ")
	if r := []rune(flat); len(r) > maxBody {
		return string(r[:maxBody-1]) + "…"
	}
	return flat
}

// Brief makes a message body a notification's plain text: the Markdown's own marks dropped (headings, bullets,
// quotes, fences, paired emphasis and code ticks), cut to 200 characters. A lone `*` or backtick stays: it is
// the author's own character ("does 2*3 equal 6?").
func Brief(text string) string {
	if utf8.RuneCountInString(text) > maxScan {
		text = string([]rune(text)[:maxScan])
	}
	var parts []string
	for _, l := range strings.Split(text, "\n") {
		if fence.MatchString(l) {
			continue
		}
		parts = append(parts, lineMark.ReplaceAllString(l, ""))
	}
	flat := code.ReplaceAllString(strings.Join(parts, " "), "$1")
	flat = strings.TrimSpace(spaces.ReplaceAllString(stripEmphasis(flat), " "))
	if r := []rune(flat); len(r) > maxBody {
		return string(r[:maxBody-1]) + "…"
	}
	return flat
}

// stripEmphasis drops paired runs of one to three `*` around text, as Notice.kt's BOLD_ITALIC regex does (RE2
// has no lookaround or backreference): an opening run not after a word character or `*` and before a non-space,
// closed by the first run of the same length after a non-space and not before a word character or `*`.
func stripEmphasis(s string) string {
	r := []rune(s)
	var out []rune
	word := func(c rune) bool { return c == '_' || unicode.IsLetter(c) || unicode.IsDigit(c) }
	runAt := func(i int) int {
		n := 0
		for i+n < len(r) && r[i+n] == '*' {
			n++
		}
		return n
	}
	for i := 0; i < len(r); {
		n := runAt(i)
		if n == 0 {
			out = append(out, r[i])
			i++
			continue
		}
		open := n <= 3 && (i == 0 || !(word(r[i-1]) || r[i-1] == '*')) && i+n < len(r) && !unicode.IsSpace(r[i+n])
		if open {
			if j := closing(r, i+n, n, word); j >= 0 {
				out = append(out, r[i+n:j]...)
				i = j + n
				continue
			}
		}
		out = append(out, r[i:i+n]...)
		i += n
	}
	return string(out)
}

// closing finds the first run of exactly n `*` at or after from+1 that closes an emphasis, or -1.
func closing(r []rune, from, n int, word func(rune) bool) int {
	for j := from + 1; j < len(r); j++ {
		if r[j] != '*' {
			continue
		}
		k := j
		for k < len(r) && r[k] == '*' {
			k++
		}
		if k-j == n && !unicode.IsSpace(r[j-1]) && (k == len(r) || !(word(r[k]) || r[k] == '*')) {
			return j
		}
		j = k - 1
	}
	return -1
}
