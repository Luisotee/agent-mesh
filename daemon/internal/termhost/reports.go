package termhost

import (
	"bytes"
	"regexp"
	"unicode"
	"unicode/utf8"
)

// What a terminal emulator sends on its own, not from a key pressed: focus reports (`ESC [ I`, `ESC [ O`, sent on
// every focus change once the program turned mode 1004 on, as Claude Code does), a cursor position report
// (`ESC [ row ; col R`, or `ESC [ ? row ; col R`), a private mode's state (DECRPM, `ESC [ ? mode ; value $ y`), the
// kitty keyboard flags (`ESC [ ? flags u`), device attributes (`ESC [ ? … c`, `ESC [ > … c`), a status report (`ESC [ 0 n`),
// a mouse report (`ESC [ < button ; col ; row M`, or `ESC [ M` and three bytes: the wheel, a click, a move), and OSC
// replies such as a colour query's (`ESC ] 11 ; rgb:… BEL` or `ST`). xterm.js sends them while a user only looks at a
// terminal (clicking into the window, switching tabs), so they must not count as someone typing. A cursor position
// report has the same bytes as a modified F3 (`ESC [ 1 ; 2 R`, Shift+F3): such a key still reaches the program, it
// only doesn't count as typing.
var report = regexp.MustCompile(`^(?s:\x1b\[[IO]|\x1b\[<\d+;\d+;\d+[Mm]|\x1b\[M...|\x1b\[\??\d+;\d+R|\x1b\[[?>][\d;]*c|\x1b\[\d+n|\x1b\[\?[\d;]*\$y|\x1b\[\?\d*u|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\))+$`)

// OnlyReports reports whether a client's input is nothing but terminal replies: no key a person pressed.
func OnlyReports(data []byte) bool {
	return len(data) > 0 && report.Match(data)
}

// scroll is turns of the mouse wheel alone (buttons 64 to 67, with Shift, Alt or Ctrl), in the SGR form or the old one, or the
// up and down arrow keys that stand for them in a full-screen program that doesn't take the mouse.
var scroll = regexp.MustCompile(`^(?s:\x1b[\[O][AB]|\x1b\[<(?:6[4-9]|[78]\d|9[0-5]);\d+;\d+M|\x1b\[M[\x60-\x7f]..)+$`)

// OnlyScroll reports whether a client's input does nothing but scroll.
func OnlyScroll(data []byte) bool { return scroll.Match(data) }

// typedLine follows what attached clients type, to tell a line a person wrote and submitted from an Enter that only
// answers a dialog. An agent can't reach it: only frames of a client with input rights feed it.
type typedLine struct {
	chars   int
	pasting bool
}

// submitMin is how many characters make a line: a dialog is answered by one key and an Enter.
const submitMin = 2

var (
	pasteStart = []byte("\x1b[200~")
	pasteEnd   = []byte("\x1b[201~")
	// escapeSeq is a key that is no character: an arrow, a function key, a report.
	escapeSeq = regexp.MustCompile(`^\x1b(?:\[[0-?]*[ -/]*[@-~]|O.|\][^\x07\x1b]*(?:\x07|\x1b\\)|\r)`)
)

// submitted takes a client's input and reports whether it submits a line typed since the last Enter. Esc and Ctrl-C or
// Ctrl-U clear the line.
func (l *typedLine) submitted(data []byte) bool {
	done := false
	for len(data) > 0 {
		switch {
		case bytes.HasPrefix(data, pasteStart):
			l.pasting, data = true, data[len(pasteStart):]
			continue
		case bytes.HasPrefix(data, pasteEnd):
			l.pasting, data = false, data[len(pasteEnd):]
			continue
		}
		if m := escapeSeq.Find(data); m != nil && !l.pasting {
			data = data[len(m):]
			continue
		}
		r, n := utf8.DecodeRune(data)
		data = data[n:]
		switch {
		case r == '\r' && !l.pasting:
			done = done || l.chars >= submitMin
			l.chars = 0
		case !l.pasting && (r == 0x1b || r == 0x03 || r == 0x15):
			l.chars = 0
		case r == 0x7f || r == '\b':
			l.chars = max(l.chars-1, 0)
		case unicode.IsPrint(r) && !unicode.IsSpace(r):
			l.chars++
		}
	}
	return done
}
