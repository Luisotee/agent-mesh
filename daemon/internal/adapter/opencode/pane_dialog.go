package opencode

import (
	"regexp"
	"strings"
)

// OpenCode 2 asks some first-use choices in an interactive form (`forms.ask`): the web search provider of a first
// search ("Web Search"), the provider picker behind "Choose another provider", and whatever the next such form is.
// None of them is a permission, so no mesh role is asked, nothing holds it and OpenCode's database shows the turn as
// working while the agent sits there for good. The poll reads the screen for one; these are its shapes.

var (
	// paneDialogFooterRE is a form's key footer: `esc dismiss`, or `esc close` while a text field is edited
	// (packages/tui/src/routes/session/form.tsx).
	paneDialogFooterRE = regexp.MustCompile(`esc (?:dismiss|close)\b`)
	// paneDialogEnterRE is the `enter <action>` hint of that same footer row: the row is drawn as one line of hints,
	// `⇆ tab  ↑↓ select  enter Allow  esc dismiss`, so a dialogue the transcript merely quotes (a numbered list and a
	// stray `esc dismiss`) does not carry it.
	paneDialogEnterRE = regexp.MustCompile(`\benter\b`)
	// paneDialogOptionRE is one numbered option of a form's field: `1. Allow search via Exa, Firecrawl, …`.
	paneDialogOptionRE = regexp.MustCompile(`^\d{1,2}[.)]\s+\S`)
)

const (
	// paneDialogDecoration is what a dialog's lines may start with: its border, the transcript's gutter and the
	// prompt's cells.
	paneDialogDecoration = " \t│┃▌▐●|"
	// paneDialogFooterLines is how many non-blank lines from the bottom the footer may sit on: the TUI draws it right
	// under the fields, with the status bar and the input box below.
	paneDialogFooterLines = 10
	// paneDialogSpan caps how far above the footer the options are looked for.
	paneDialogSpan = 40
	// paneDialogGap is the most lines one option may sit from the next (a long label wraps and a description sits
	// between two).
	paneDialogGap = 8
	// paneDialogNameLines is the window above the options a form without a known description is named from.
	paneDialogNameLines = 12
	// paneDialogNameRunes caps that name.
	paneDialogNameRunes = 60
)

// MatchPaneDialog inspects a whole terminal screen (a form can sit above the input box, so not only the tail
// MatchPaneLimit reads) for a choice form waiting on an answer, and names it: the known web-search forms by their
// description, else the longest line above the options. A screen with no numbered option under a form footer is not a
// dialog. A form with only a text field (no numbered option) is not matched: it is not a choice prompt, and its
// footer alone is what a quoted screen would carry.
func MatchPaneDialog(lines []string) (string, bool) {
	footer := -1
	seen := 0
	for i := len(lines) - 1; i >= 0 && seen < paneDialogFooterLines; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		seen++
		if paneDialogFooterRE.MatchString(lines[i]) && paneDialogEnterRE.MatchString(lines[i]) {
			footer = i
			break
		}
	}
	if footer < 0 {
		return "", false
	}

	// The run of options of the field above the footer, nearest first: the first lies within paneDialogGap of the
	// footer, each next one within that of the one before, and the run ends at the first gap. A numbered list from
	// the transcript is beyond such a gap; a wrapped option's continuation line is not numbered and is passed over.
	var options []int
	prev := footer
	for i := footer - 1; i >= 0 && footer-i <= paneDialogSpan; i-- {
		if !paneDialogOptionRE.MatchString(strings.TrimLeft(lines[i], paneDialogDecoration)) {
			continue
		}
		if prev-i > paneDialogGap {
			break
		}
		options = append(options, i)
		prev = i
	}
	if len(options) == 0 {
		return "", false
	}
	top := options[len(options)-1]

	for _, line := range lines {
		if strings.Contains(line, "Allow OpenCode to search the web") {
			return "Web Search", true
		}
	}
	for _, line := range lines {
		if strings.Contains(line, "Choose a provider for web search") {
			return "web search provider", true
		}
	}
	reason := ""
	for i := top - 1; i >= 0 && top-i <= paneDialogNameLines; i-- {
		t := strings.TrimSpace(strings.TrimLeft(lines[i], paneDialogDecoration))
		if t == "" || paneDialogOptionRE.MatchString(t) || paneDialogFooterRE.MatchString(t) {
			continue
		}
		if len([]rune(t)) > len([]rune(reason)) {
			reason = t
		}
	}
	if r := []rune(reason); len(r) > paneDialogNameRunes {
		reason = strings.TrimSpace(string(r[:paneDialogNameRunes]))
	}
	if reason == "" {
		reason = "a form"
	}
	return reason, true
}
