package cli

import (
	"fmt"
	"io"
	"strings"
	"unicode"
)

// termSafe is the writer for what the CLI itself prints of the daemon's answers: message bodies, names and GitHub
// issue titles are other people's text, and an escape sequence in one would drive the reader's terminal. Every
// control character is spelled as `\u001b` (valid inside a JSON string too: protojson and encoding/json leave DEL
// and C1 raw), except newline, tab and the carriage return of a CRLF. Each Write must hold whole characters, which
// one fmt.Fprint call does. A program's own output (`mesh open`, `mesh ssh`, `mesh secret run`) is not filtered.
type termSafe struct{ w io.Writer }

func (t termSafe) Write(p []byte) (int, error) {
	s := string(p)
	var b strings.Builder
	for i, r := range s {
		if !unicode.IsControl(r) || r == '\n' || r == '\t' || (r == '\r' && strings.HasPrefix(s[i+1:], "\n")) {
			b.WriteRune(r)
			continue
		}
		fmt.Fprintf(&b, `\u%04x`, r)
	}
	if _, err := io.WriteString(t.w, b.String()); err != nil {
		return 0, err
	}
	return len(p), nil
}
