package termhost

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/vt"
)

// Ring keeps the newest output bytes of a terminal, numbered from 0 since the terminal started.
type Ring struct {
	buf   []byte
	start uint64 // the number of the oldest byte kept
	end   uint64 // one past the newest byte
}

// NewRing returns a ring keeping up to size bytes.
func NewRing(size int) *Ring { return &Ring{buf: make([]byte, 0, size)} }

// Append adds output.
func (r *Ring) Append(p []byte) {
	capacity := cap(r.buf)
	if len(p) >= capacity {
		r.buf = append(r.buf[:0], p[len(p)-capacity:]...)
		r.end += uint64(len(p))
		r.start = r.end - uint64(capacity)
		return
	}
	if over := len(r.buf) + len(p) - capacity; over > 0 {
		copy(r.buf, r.buf[over:])
		r.buf = r.buf[:len(r.buf)-over]
		r.start += uint64(over)
	}
	r.buf = append(r.buf, p...)
	r.end += uint64(len(p))
}

// Start is the number of the oldest byte kept; End is one past the newest.
func (r *Ring) Start() uint64 { return r.start }
func (r *Ring) End() uint64   { return r.end }

// Since returns a copy of the bytes from offset to the end, or false when offset is no longer (or not yet) in
// the ring.
func (r *Ring) Since(offset uint64) ([]byte, bool) {
	if offset < r.start || offset > r.end {
		return nil, false
	}
	return append([]byte(nil), r.buf[offset-r.start:]...), true
}

// Screen is the host's model of what a terminal shows, fed the same bytes as the ring. It answers terminal
// queries (DA1/DA2, cursor position) through the reply function it was made with, and renders a repaint for a
// client that has no screen. Callers serialize every method.
type Screen interface {
	Write(p []byte)
	Resize(cols, rows int)
	// Repaint returns bytes that make a fresh terminal of the same size show the same screen: the mode
	// preamble, the screen's content, and the cursor.
	Repaint() []byte
	// Preamble is the mode preamble alone.
	Preamble() []byte
	Close()
}

// NewScreenFunc makes a terminal's screen; reply receives its answers to queries (nil drops them).
type NewScreenFunc func(cols, rows int, reply func([]byte)) Screen

// DEC private modes a client must have set to behave like the program expects. The alternate screen (47,
// 1047, 1049) and the cursor's visibility (25) are handled on their own.
var preambleModes = map[int]bool{
	1:    true,                                                             // application cursor keys
	1000: true, 1002: true, 1003: true, 1005: true, 1006: true, 1015: true, // mouse reporting
	1004: true, // focus events
	2004: true, // bracketed paste
}

type vtScreen struct {
	emu     *vt.Emulator
	osc     oscFilter
	rep     repScan
	modes   map[int]bool // DEC private modes the program set
	closing atomic.Bool
	pumped  chan struct{}
}

// NewScreen returns the charmbracelet/x/vt-backed screen.
func NewScreen(cols, rows int, reply func([]byte)) Screen {
	s := &vtScreen{emu: vt.NewEmulator(cols, rows), modes: map[int]bool{}, pumped: make(chan struct{})}
	// Nothing reads the emulator's scrollback (a repaint renders the visible screen, a client replays the ring and
	// keeps its own scrollback), and its default of 10,000 lines holds 220 MB of heap (~440 MB of RSS) for a 200x50 terminal that has
	// scrolled that far. The library ignores 0, so keep one line.
	s.emu.SetScrollbackSize(1)
	s.emu.SetCallbacks(vt.Callbacks{
		EnableMode: func(m ansi.Mode) {
			if dm, ok := m.(ansi.DECMode); ok {
				s.modes[int(dm)] = true
			}
		},
		DisableMode: func(m ansi.Mode) {
			if dm, ok := m.(ansi.DECMode); ok {
				delete(s.modes, int(dm))
			}
		},
	})
	// vt repeats its last one-byte character for CSI n b (REP) and misses a multi-byte one: Claude Code draws its
	// input-box rules as `─ ESC[118b ─` after a turn, and vt repeated the last ASCII letter instead, so the box read
	// as gone. The emulator's REP is off: Write consumes the sequence and repeats the last character printed.
	s.emu.RegisterCsiHandler('b', func(ansi.Params) bool { return true })
	go s.pump(reply)
	return s
}

// pump drains the emulator's answers; the emulator writes them to a pipe, so its Write blocks until they are
// read.
func (s *vtScreen) pump(reply func([]byte)) {
	defer close(s.pumped)
	buf := make([]byte, 4096)
	for {
		n, err := s.emu.Read(buf)
		if s.closing.Load() || err != nil {
			return
		}
		if n > 0 && reply != nil {
			reply(append([]byte(nil), buf[:n]...))
		}
	}
}

func (s *vtScreen) Write(p []byte) {
	out := s.osc.filter(p)
	at := 0
	for _, r := range s.rep.scan(out) {
		_, _ = s.emu.Write(out[at:r.end])
		s.repeat(r.last, r.n)
		at = r.end
	}
	if at < len(out) {
		_, _ = s.emu.Write(out[at:])
	}
}

// repeat prints the last character printed n more times, as REP does, through the emulator's print path: the pen,
// the wrap at the last column (a pending wrap included) and the character sets all apply. Nothing before any print.
func (s *vtScreen) repeat(r rune, n int) {
	if r == 0 {
		return
	}
	if most := s.emu.Width() * s.emu.Height(); n > most {
		n = most
	}
	_, _ = s.emu.Write([]byte(strings.Repeat(string(r), n)))
}

// repScan finds the CSI n b (REP) sequences in the output, across writes, with the count and the last character
// printed before each. It follows the parser's rules where they decide whether a sequence is REP: CAN and SUB
// abort a sequence, DEL and the C0 controls are ignored inside one, and a private marker counts only before the
// parameters. The emulator's parser keeps its own state across writes, so this one does too.
type repScan struct {
	state  int    // 0 ground, 1 after ESC, 2 in a CSI
	params []byte // the parameter bytes of the CSI being read
	marked bool   // a private marker or an intermediate byte: not REP
	utf    []byte // a printed character cut across writes
	last   rune   // the last character printed (0 before any)
}

type repAt struct {
	end, n int
	last   rune
}

func (r *repScan) scan(p []byte) []repAt {
	var out []repAt
	for i, b := range p {
		switch r.state {
		case 0:
			switch {
			case b == 0x1b:
				r.state, r.utf = 1, r.utf[:0]
			case b < 0x20 || b == 0x7f:
				r.utf = r.utf[:0]
			default:
				r.utf = append(r.utf, b)
				if utf8.FullRune(r.utf) {
					if c, _ := utf8.DecodeRune(r.utf); c != utf8.RuneError {
						r.last = c
					}
					r.utf = r.utf[:0]
				}
			}
		case 1:
			switch {
			case b == '[':
				r.state, r.params, r.marked = 2, r.params[:0], false
			case b != 0x1b:
				r.state = 0
			}
		case 2:
			switch {
			case b == 0x18 || b == 0x1a || b >= 0x80:
				r.state = 0
			case b == 0x1b:
				r.state = 1
			case b < 0x20 || b == 0x7f:
			case b >= 0x30 && b <= 0x3b:
				r.params = append(r.params, b)
			case b >= 0x3c && b <= 0x3f:
				if len(r.params) == 0 {
					r.marked = true
				}
			case b >= 0x20 && b <= 0x2f:
				r.marked = true
			case b >= 0x40 && b <= 0x7e:
				r.state = 0
				if b == 'b' && !r.marked {
					out = append(out, repAt{end: i + 1, n: repCount(r.params), last: r.last})
				}
			}
		}
	}
	return out
}

// repCount is REP's count: its first parameter, 1 when absent or 0.
func repCount(params []byte) int {
	first, _, _ := strings.Cut(string(params), ";")
	n, err := strconv.Atoi(first)
	if err != nil || n < 1 {
		return 1
	}
	return n
}

func (s *vtScreen) Resize(cols, rows int) { s.emu.Resize(cols, rows) }

// Close stops the pump, then the emulator. The emulator's Close and Read race on an unguarded flag, so the
// pump is woken with a query of our own and gone before Close runs.
func (s *vtScreen) Close() {
	if s.closing.Swap(true) {
		return
	}
	_, _ = s.emu.Write([]byte("\x1b[c"))
	<-s.pumped
	s.emu.Close()
}

func (s *vtScreen) Preamble() []byte {
	var b strings.Builder
	if s.emu.IsAltScreen() {
		b.WriteString("\x1b[?1049h")
	}
	modes := make([]int, 0, len(s.modes))
	for m := range s.modes {
		if preambleModes[m] {
			modes = append(modes, m)
		}
	}
	sort.Ints(modes)
	for _, m := range modes {
		fmt.Fprintf(&b, "\x1b[?%dh", m)
	}
	return []byte(b.String())
}

// Repaint returns bytes that make a fresh terminal of the same size show the same screen: the mode preamble, the
// screen content, and the cursor. Each row is drawn at its column-1 position, except a row that continues a
// soft-wrapped line: the emulator (charmbracelet/x/vt) keeps no per-row wrap flag, so a row is taken as wrapped
// when it fills to the last column with text that is not a box-drawing or block character (U+2500-U+259F). In
// that case the CUP before the next row is skipped so the client carries the pending-wrap state and records the
// row as a soft wrap, which makes a copied long line (a URL, a command) come out whole. A line that wrapped
// exactly at a space, or a wide glyph pushed to the next row leaving the last column empty, still copies with a
// newline; a full-width non-box text row followed by an unrelated row copies joined.
func (s *vtScreen) Repaint() []byte {
	var b strings.Builder
	b.Write(s.Preamble())
	b.WriteString("\x1b[?25l\x1b[m\x1b[H\x1b[2J")
	for i, line := range strings.Split(strings.TrimSuffix(s.emu.Render(), "\n"), "\n") {
		if i >= s.emu.Height() {
			break
		}
		if i == 0 || !s.wrapsAt(i-1) {
			fmt.Fprintf(&b, "\x1b[%d;1H%s\x1b[m", i+1, line)
		} else {
			fmt.Fprintf(&b, "%s\x1b[m", line)
		}
	}
	pos := s.emu.CursorPosition()
	fmt.Fprintf(&b, "\x1b[%d;%dH", pos.Y+1, pos.X+1)
	if !s.emu.CursorHidden() {
		b.WriteString("\x1b[?25h")
	}
	return []byte(b.String())
}

// wrapsAt reports whether row y continues onto y+1 as a soft wrap. vt exposes no per-row wrap flag, so this is
// a heuristic: a row filled to the last column with a non-blank glyph that is not box drawing or a block element
// is treated as wrapped. The last screen row never wraps onto a next screen row.
func (s *vtScreen) wrapsAt(y int) bool {
	w := s.emu.Width()
	h := s.emu.Height()
	if y < 0 || y+1 >= h || w <= 0 {
		return false
	}
	cell := s.emu.CellAt(w-1, y)
	if cell == nil {
		return false
	}
	if cell.Width == 0 { // wide glyph whose tail sits in the last column
		if w < 2 {
			return false
		}
		cell = s.emu.CellAt(w-2, y)
		if cell == nil || cell.Width != 2 {
			return false
		}
	}
	if cell.Content == "" || cell.Content == " " {
		return false
	}
	r := []rune(cell.Content)
	if len(r) == 0 {
		return false
	}
	// Box Drawing (U+2500-U+257F) and Block Elements (U+2580-U+259F): borders and separators, not wrapped text.
	if r[0] >= 0x2500 && r[0] <= 0x259F {
		return false
	}
	return true
}

// oscFilter drops every OSC string (`ESC ] … BEL` or `ESC ] … ESC \`) that holds a non-ASCII byte before it
// reaches the emulator. The pinned charmbracelet/x/vt (and its main of 2026-11-26) ends an OSC at the first
// UTF-8 byte and prints the rest as text, so Claude Code's window title (`ESC ] 0 ; ✳ Claude Code BEL`, sent
// whenever the cursor sits in the prompt) showed as " Claude Code" typed into the input box, and the box read as
// a draft (found live, docs/design.md-era "Claude Code 2.1.332"). Only a title or a link can carry such text, and
// no client needs either from a repaint; an ASCII OSC (a colour query, a hyperlink) passes through whole. It holds
// an OSC until it ends, across writes, and gives one that never ends to the emulator as it came after oscMax
// bytes.
type oscFilter struct {
	state int    // 0 text, 1 after ESC, 2 inside an OSC string, 3 after ESC inside an OSC string
	held  []byte // the OSC string so far, with its introducer
	wide  bool   // it holds a byte of 0x80 or more
}

const oscMax = 4096

func (f *oscFilter) filter(p []byte) []byte {
	var out []byte
	for _, b := range p {
		switch f.state {
		case 0:
			if b == 0x1b {
				f.state = 1
				f.held = append(f.held[:0], b)
				continue
			}
			out = append(out, b)
		case 1:
			if b == ']' {
				f.state = 2
				f.wide = false
				f.held = append(f.held, b)
				continue
			}
			// Not an OSC: the held ESC and this byte go on (an ESC ESC keeps waiting on the second).
			out = append(out, f.held...)
			f.held = f.held[:0]
			if b == 0x1b {
				f.held = append(f.held, b)
				continue
			}
			f.state = 0
			out = append(out, b)
		case 2, 3:
			f.held = append(f.held, b)
			switch {
			case f.state == 3 && b == '\\', f.state == 2 && b == 0x07:
				if !f.wide {
					out = append(out, f.held...)
				}
				f.reset()
				continue
			case b == 0x1b:
				f.state = 3
			case f.state == 3 && b == ']': // ESC ] cuts the string short and starts the next one
				if !f.wide { // end it properly: the next one is ours to judge, and the emulator must not stay inside this one
					out = append(append(out, f.held[:len(f.held)-2]...), 0x1b, '\\')
				}
				f.state, f.wide = 2, false
				f.held = append(f.held[:0], 0x1b, ']')
				continue
			case f.state == 3: // ESC then something else: the string ends there, as the emulator ends it
				if !f.wide {
					out = append(out, f.held...)
				} else {
					out = append(out, 0x1b, b) // the string goes, the escape sequence that cut it short stays
				}
				f.reset()
				continue
			default:
				f.state = 2
			}
			if b >= 0x80 {
				f.wide = true
			}
			if len(f.held) > oscMax {
				out = append(out, f.held...)
				f.reset()
			}
		}
	}
	return out
}

func (f *oscFilter) reset() { f.state, f.held, f.wide = 0, f.held[:0], false }
