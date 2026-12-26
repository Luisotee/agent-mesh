package termhost

import (
	"bytes"
	"fmt"
	"math"
	"strings"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/vt"
)

// What a terminal keeps of the rows that scrolled off its screen, for a client that opens it later. Kept as text with its
// colours: the emulator's own scrollback keeps cells, about a hundred times as large.
const (
	historyRows  = 5000
	historyBytes = 1 << 20
	rowOverhead  = 32 // what a row costs beside its text, so that empty rows count too
)

// row is one row that scrolled off, as bytes a terminal renders.
type row struct {
	text string
	// width is the columns it fills, solid those up to where only one repeated rule or blank is left: a narrower client gets
	// the rule cut instead of wrapped.
	width, solid uint16
	wraps        bool // the next row continues it
}

// history is the newest rows that scrolled off, oldest first.
type history struct {
	rows  []row
	bytes int
}

func newRow(line uv.Line, cols int) row {
	for len(line) > 0 && (line[len(line)-1].IsZero() || line[len(line)-1].Equal(&uv.EmptyCell)) {
		if line[len(line)-1].IsZero() && len(line) > 1 && line[len(line)-2].Width > 1 {
			break // the second half of a wide character
		}
		line = line[:len(line)-1]
	}
	return row{text: line.Render(), width: columns(len(line)), solid: columns(solid(line)), wraps: len(line) == cols && wraps(line)}
}

func (h *history) push(r row) {
	h.rows = append(h.rows, r)
	h.bytes += len(r.text) + rowOverhead
	for len(h.rows) > historyRows || h.bytes > historyBytes {
		h.bytes -= len(h.rows[0].text) + rowOverhead
		h.rows[0] = row{}
		h.rows = h.rows[1:]
	}
}

// take removes the newest n rows and returns them.
func (h *history) take(n int) []row {
	at := len(h.rows) - n
	out := append([]row(nil), h.rows[at:]...)
	for i, r := range out {
		h.bytes -= len(r.text) + rowOverhead
		h.rows[at+i] = row{}
	}
	h.rows = h.rows[:at]
	return out
}

// tellingWidth is how wide a row is that hardly comes twice in a row by itself, as a lone bracket does.
const tellingWidth = 8

// dropRepeated removes the newest rows that next starts with, if one of them at least is wide enough to tell.
func (h *history) dropRepeated(next []row) {
	for n := min(len(next), len(h.rows)); n > 0; n-- {
		same, telling := true, false
		for i, r := range h.rows[len(h.rows)-n:] {
			same = same && r.text == next[i].text
			telling = telling || r.width >= tellingWidth
		}
		if same && telling {
			h.take(n)
			return
		}
	}
}

func (h *history) clear() { h.rows, h.bytes = nil, 0 }

// render is the newest n rows for a terminal of cols columns, each ended by a new line, a wrapped line in one piece so that
// the client wraps it at its own width.
func (h *history) render(n, cols int) []byte {
	var b bytes.Buffer
	rows := h.rows[max(0, len(h.rows)-n):]
	for i, r := range rows {
		text := r.text
		if int(r.width) > cols && int(r.solid) <= cols {
			text = ansi.Truncate(text, cols, "")
		}
		b.WriteString(text)
		b.WriteString("\x1b[m")
		if !r.wraps || i == len(rows)-1 {
			b.WriteString("\r\n")
		}
	}
	return b.Bytes()
}

func columns(n int) uint16 { return uint16(min(max(n, 0), math.MaxUint16)) } //nolint:gosec // G115: clamped

// solid is the columns of a line without the run of one box-drawing character or blank it ends in.
func solid(line uv.Line) int {
	n := len(line)
	if n == 0 {
		return 0
	}
	last := line[n-1].Content
	if last != " " && !boxDrawing(last) {
		return n
	}
	for n > 0 && line[n-1].Content == last {
		n--
	}
	return n
}

func boxDrawing(content string) bool {
	for _, r := range content {
		return r >= 0x2500 && r <= 0x259F
	}
	return false
}

// wraps reports whether a line that fills its row goes on in the next one. vt exposes no per-row wrap flag, so this is a
// heuristic: a row filled to the last column with a non-blank glyph that is not box drawing or a block element (U+2500-U+259F:
// borders and separators) is taken as wrapped.
func wraps(line uv.Line) bool {
	if len(line) == 0 {
		return false
	}
	cell := line[len(line)-1]
	if cell.Width == 0 { // a wide glyph whose tail sits in the last column
		if len(line) < 2 || line[len(line)-2].Width != 2 {
			return false
		}
		cell = line[len(line)-2]
	}
	return cell.Content != "" && cell.Content != " " && !boxDrawing(cell.Content)
}

// feedMost is how much the emulator takes before the rows it scrolled off are collected: each byte scrolls off a row at most
// (but for a sequence that scrolls several, which is only blank rows from its second screen on).
const feedMost = 4096

// feed gives the emulator output and collects what scrolled off.
func (s *vtScreen) feed(p []byte) {
	for len(p) > feedMost {
		at := bytes.LastIndexByte(p[:feedMost], '\n') + 1 // not inside a character that is still being put together
		if at == 0 {
			at = feedMost
		}
		_, _ = s.emu.Write(p[:at])
		s.collect()
		p = p[at:]
	}
	_, _ = s.emu.Write(p)
	s.collect()
}

// collect moves the rows the emulator scrolled off into the history, but for those a terminal would not keep: the emulator
// also saves what scrolls inside a region below the top row, and what an erase or a deleted line removes.
func (s *vtScreen) collect() {
	sb := s.emu.Scrollback()
	lines := sb.Lines()
	if off := lines[min(s.skip, len(lines)):]; len(off) > 0 && s.top == 0 {
		rows := make([]row, len(off))
		for i, line := range off {
			rows[i] = newRow(line, s.emu.Width())
		}
		if s.resized {
			s.past.dropRepeated(append(rows, s.shown()...))
			s.resized = false
		}
		for _, r := range rows {
			s.past.push(r)
		}
	}
	s.skip = 0
	clear(lines) // the emulator keeps the slice, and with it the cells
	sb.Clear()
}

// followHistory watches the sequences that decide what scrolls into the history. Each handler leaves the sequence to the
// emulator's own, which runs after it.
func (s *vtScreen) followHistory() {
	s.emu.RegisterCsiHandler('r', func(params ansi.Params) bool {
		s.collect()
		top, _, _ := params.Param(0, 1)
		bottom, _, _ := params.Param(1, 0)
		if bottom < 1 {
			bottom = s.emu.Height()
		}
		if top = max(top, 1); top < bottom && !s.emu.IsAltScreen() {
			s.top, s.bottom = top-1, bottom
		}
		return false
	})
	s.emu.RegisterCsiHandler('J', func(params ansi.Params) bool {
		if s.emu.IsAltScreen() {
			return false
		}
		switch n, _, _ := params.Param(0, 0); n {
		case 2:
			s.collect()
			for y := range s.emu.Height() {
				if !s.blank(y) {
					s.skip++
				}
			}
		case 3:
			s.past.clear()
		}
		return false
	})
	s.emu.RegisterCsiHandler('M', func(params ansi.Params) bool {
		if n, _, _ := params.Param(0, 1); n > 0 && !s.emu.IsAltScreen() && s.top == 0 && s.emu.CursorPosition().Y == 0 {
			s.collect()
			s.skip = min(n, s.bottom)
		}
		return false
	})
	s.emu.RegisterEscHandler('c', func() bool {
		s.emu.ClearScrollback()
		s.past.clear()
		s.top, s.bottom = 0, s.emu.Height()
		return false
	})
}

func (s *vtScreen) History(rows, cols int) []byte {
	if s.resized && !s.emu.IsAltScreen() {
		s.past.dropRepeated(s.shown())
	}
	return s.past.render(rows, cols)
}

// shown is the rows on the screen, as the history keeps them.
func (s *vtScreen) shown() []row {
	rows := make([]row, s.emu.Height())
	for y := range rows {
		rows[y] = newRow(s.line(y), s.emu.Width())
	}
	return rows
}

func (s *vtScreen) line(y int) uv.Line {
	line := make(uv.Line, s.emu.Width())
	for x := range line {
		if c := s.emu.CellAt(x, y); c != nil {
			line[x] = *c
		}
	}
	return line
}

func (s *vtScreen) blank(y int) bool {
	for x := range s.emu.Width() {
		if c := s.emu.CellAt(x, y); c != nil && c.Content != "" && c.Content != " " {
			return false
		}
	}
	return true
}

// Resize does what terminals do and the emulator doesn't: rows that no longer fit go off the top, into the history, and a
// full screen that grows gets the newest ones back. A program that redraws after a resize counts on it: Claude Code draws the
// last rows of its conversation anew over a taller screen, which would otherwise show them twice. Where it counts them otherwise
// (its lines wrap at another width), the few it repeats are dropped once it has drawn them (`resized`).
func (s *vtScreen) Resize(cols, rows int) {
	was := s.emu.Height()
	s.resized = true
	// Between two sequences only, since the cursor is moved with one; and never the rows of a full-screen program.
	if s.emu.IsAltScreen() || s.rep.state != 0 || s.osc.state != 0 || len(s.rep.utf) > 0 {
		s.emu.Resize(cols, rows)
		s.top, s.bottom = 0, rows
		return
	}
	used := was
	for used > 0 && s.blank(used-1) {
		used--
	}
	used = max(used, s.emu.CursorPosition().Y+1)
	if used == was-1 && len(s.past.rows) > 0 {
		used = was // Claude Code leaves the last row of a full screen empty, and counts it
	}
	if up := used - rows; up > 0 {
		for y := range up {
			s.past.push(newRow(s.line(y), s.emu.Width()))
		}
		for y := up; y < used; y++ {
			s.put(y-up, s.line(y))
		}
		s.moveCursor(-up)
	}
	s.emu.Resize(cols, rows)
	s.top, s.bottom = 0, rows
	if down := min(rows-was, len(s.past.rows)); used == was && down > 0 {
		for y := used - 1; y >= 0; y-- {
			s.put(y+down, s.line(y))
		}
		for y, r := range s.past.take(down) {
			s.put(y, parse(r.text, cols))
		}
		s.moveCursor(down)
	}
}

func (s *vtScreen) moveCursor(by int) {
	at := s.emu.CursorPosition()
	_, _ = fmt.Fprintf(s.emu, "\x1b[%d;%dH", max(at.Y+by, 0)+1, at.X+1)
}

func (s *vtScreen) put(y int, line uv.Line) {
	for x := range s.emu.Width() {
		switch {
		case x >= len(line):
			s.emu.SetCell(x, y, nil)
		case !line[x].IsZero(): // the second half of a wide character comes with its first
			s.emu.SetCell(x, y, &line[x])
		}
	}
}

// parse is a rendered row as cells.
func parse(text string, cols int) uv.Line {
	emu := vt.NewEmulator(cols, 1)
	defer func() { _ = emu.Close() }()
	_, _ = emu.WriteString(strings.TrimRight(ansi.Truncate(text, cols, ""), "\r\n"))
	line := make(uv.Line, cols)
	for x := range line {
		if c := emu.CellAt(x, 0); c != nil {
			line[x] = *c
		}
	}
	return line
}
