package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
)

// The scan is how the setup agent reads one of the user's own notes without the notes' secrets entering its
// transcript: the daemon reads the file and hands back its text with each likely secret replaced by a placeholder
// (`[secret?:<scan>:<n>]`). What a placeholder stood for stays in this process's memory for scanKeep, so the user's
// yes can store it as a secret by its placeholder (the secrets feature); it is never in a response, a log or the
// database. The patterns are a heuristic: they miss a secret that looks like prose, and flag some that are not. The
// setup agent says so, and the user reviews what is stored.

const (
	scanKeep    = 30 * time.Minute
	scanMaxRead = 1 << 20 // bytes of a file read; the rest is cut and the response says so
	scanMaxHeld = 64      // scans kept at once
)

// scanFound is one likely secret in a scanned file.
type scanFound struct {
	kind       string
	line       int
	start, end int // the secret's bytes in the text
}

var scanPatterns = []struct {
	re    *regexp.Regexp
	kind  string
	group int // the capture group holding the secret (0: the whole match)
}{
	{regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY(?: BLOCK)?-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY(?: BLOCK)?-----`), "private key", 0},
	{regexp.MustCompile(`\b[a-z][a-z0-9+.-]*://[^\s/:@]+:([^\s/@]{3,})@`), "password in a URL", 1},
	{regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}`), "token", 0},
	{regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}`), "token", 0},
	{regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}`), "api key", 0},
	{regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`), "token", 0},
	{regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`), "api key", 0},
	{regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), "access key", 0},
	{regexp.MustCompile(`\bamt_[A-Za-z0-9_-]{16,}`), "token", 0},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`), "token", 0},
	{regexp.MustCompile(`(?i)\bbearer\s+([A-Za-z0-9._~+/=-]{16,})`), "token", 1},
	// `password: hunter2`, `API_KEY="..."`, `token = abc`: the value after the word.
	{regexp.MustCompile(`(?i)\b(?:password|passwd|pwd|passphrase|secret|token|api[_-]?key|apikey|access[_-]?key|private[_-]?key|authorization|credentials?)\*{0,2}["']?[ \t]*[:=][ \t]*(?:"([^"\n]+)"|'([^'\n]+)'|([^\s"',;]+))`), "", -1},
	// A Markdown table row: `| password | hunter2 |`.
	{regexp.MustCompile(`(?i)\|[ \t]*(?:password|passwd|passphrase|secret|token|api[_-]?key)[ \t]*\|[ \t]*([^|\n]+?)[ \t]*\|`), "password", 1},
	{regexp.MustCompile(`\b[0-9a-fA-F]{40,}\b`), "long hex string", 0},
	{regexp.MustCompile(`[A-Za-z0-9+_-]{40,}={0,2}`), "long random string", 0},
}

// scanPlaceholderish are values that name where a secret is rather than being one.
func scanPlaceholderish(v string) bool {
	v = strings.TrimSpace(v)
	if len(v) < 4 {
		return true
	}
	if strings.HasPrefix(v, "$") || strings.HasPrefix(v, "<") || strings.HasPrefix(v, "{") || strings.HasPrefix(v, "[") ||
		strings.HasPrefix(v, "%") || strings.HasPrefix(v, "*") || strings.HasPrefix(v, "(") || strings.HasPrefix(v, "`") {
		return true
	}
	l := strings.ToLower(v)
	for _, p := range []string{"xxx", "...", "changeme", "your", "example", "redacted", "none", "null", "true", "false", "todo"} {
		if strings.HasPrefix(l, p) {
			return true
		}
	}
	// A word of prose (a file name, a person) is not a secret: a secret has a digit or a symbol, or is long.
	if len(v) < 12 && strings.IndexFunc(v, func(r rune) bool { return (r >= '0' && r <= '9') || strings.ContainsRune("!@#%^&*_+=-", r) }) < 0 {
		return true
	}
	return false
}

// scanKindOf names what an assignment's key says the value is.
func scanKindOf(key string) string {
	k := strings.ToLower(key)
	switch {
	case strings.Contains(k, "pass") || strings.Contains(k, "pwd"):
		return "password"
	case strings.Contains(k, "token") || strings.Contains(k, "authorization"):
		return "token"
	case strings.Contains(k, "key"):
		return "api key"
	}
	return "secret"
}

// findSecrets returns the likely secrets of text, in order and without overlap (the earlier, then the longer, wins).
func findSecrets(text string) []scanFound {
	var all []scanFound
	for _, p := range scanPatterns {
		for _, m := range p.re.FindAllStringSubmatchIndex(text, -1) {
			s, e := m[0], m[1]
			kind := p.kind
			if p.group == -1 { // the assignment pattern: the first value group that matched
				for g := 1; g <= 3; g++ {
					if m[2*g] >= 0 {
						s, e = m[2*g], m[2*g+1]
						break
					}
				}
				kind = scanKindOf(text[m[0]:s])
				if scanPlaceholderish(text[s:e]) {
					continue
				}
			} else if p.group > 0 {
				if m[2*p.group] < 0 {
					continue
				}
				s, e = m[2*p.group], m[2*p.group+1]
				if p.kind == "password" && scanPlaceholderish(text[s:e]) {
					continue
				}
			}
			if kind == "long random string" || kind == "long hex string" {
				// A long word with no digit is a name; a path or a URL's body is not random.
				v := text[s:e]
				if !strings.ContainsAny(v, "0123456789") || strings.Count(v, "-") > 3 && !strings.ContainsAny(v, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") {
					continue
				}
				if s > 0 && (text[s-1] == '/' || text[s-1] == '.') {
					continue // part of a path or a host name
				}
			}
			if s >= e {
				continue
			}
			all = append(all, scanFound{kind: kind, start: s, end: e})
		}
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].start != all[j].start {
			return all[i].start < all[j].start
		}
		return all[i].end > all[j].end
	})
	var out []scanFound
	for _, f := range all {
		if len(out) > 0 && f.start < out[len(out)-1].end {
			continue
		}
		out = append(out, f)
	}
	for i := range out {
		out[i].line = 1 + strings.Count(text[:out[i].start], "\n")
	}
	return out
}

// scanned is one scan's candidates held in memory.
type scanned struct {
	values  []string
	expires time.Time
}

// scanStore holds the candidates of recent scans, in memory only.
type scanStore struct {
	mu sync.Mutex
	m  map[string]*scanned
}

func (s *scanStore) put(id string, values []string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]*scanned{}
	}
	for k, v := range s.m {
		if now.After(v.expires) {
			delete(s.m, k)
		}
	}
	// A bounded table: past the limit the oldest scan goes.
	for len(s.m) >= scanMaxHeld {
		var oldest string
		for k, v := range s.m {
			if oldest == "" || v.expires.Before(s.m[oldest].expires) {
				oldest = k
			}
		}
		delete(s.m, oldest)
	}
	s.m[id] = &scanned{values: values, expires: now.Add(scanKeep)}
}

// take returns candidate n (1-based) of a scan while it is kept. The value is for the secrets store to keep and
// forget: never for a response.
func (s *scanStore) take(id string, n int, now time.Time) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.m[id]
	if e == nil || now.After(e.expires) || n < 1 || n > len(e.values) {
		return "", false
	}
	return e.values[n-1], true
}

// scanText is text with its likely secrets replaced by placeholders, what they were, and the placeholders' list.
func scanText(id, text string) (string, []string, []*v1.ScanCandidate) {
	found := findSecrets(text)
	var b strings.Builder
	var values []string
	var cands []*v1.ScanCandidate
	last := 0
	for i, f := range found {
		b.WriteString(text[last:f.start])
		fmt.Fprintf(&b, "[secret?:%s:%d]", id, i+1)
		values = append(values, text[f.start:f.end])
		cands = append(cands, &v1.ScanCandidate{N: int32(i + 1), Kind: f.kind, Line: int32(f.line)})
		last = f.end
	}
	b.WriteString(text[last:])
	return b.String(), values, cands
}

// ScanKnowledgeFile reads one of the user's files for the knowledge store, without its secrets.
func (d *Daemon) ScanKnowledgeFile(ctx context.Context, req *connect.Request[v1.ScanKnowledgeFileRequest]) (*connect.Response[v1.ScanKnowledgeFileResponse], error) {
	actor := auth.ActorFrom(ctx)
	var lead *v1.Agent
	if actor != nil && IsAgent(actor.Class) {
		// The text is the user's own notes: only the setup agent or a lead they trust, and only on a model that may be told of them; it then
		// holds what the file said, so it stays off free models.
		if !d.setupMaySeePrivate(ctx, actor) {
			// So may a lead the user trusts: it reads the file itself anyway, and here without its secrets.
			var err error
			if lead, err = d.requireTrust(ctx, byTrust); err != nil {
				return nil, err
			}
		}
		if err := d.markSetupTold(ctx); err != nil {
			return nil, err
		}
	}
	p := d.path(strings.TrimSpace(req.Msg.Path))
	if p == "" || !filepath.IsAbs(p) {
		return nil, invalid("path %q: give an absolute path or one starting with ~/", req.Msg.Path)
	}
	p = filepath.Clean(p)
	if d.scanRefused(p) {
		return nil, denied("%s is this daemon's own state: it is not read", p)
	}
	st, err := os.Stat(p)
	if err != nil {
		return nil, notFound("%s: %v", p, err)
	}
	if !st.Mode().IsRegular() {
		return nil, invalid("%s is not a regular file", p)
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, notFound("%s: %v", p, err)
	}
	defer f.Close()
	buf := make([]byte, scanMaxRead+1)
	n, _ := readFull(f, buf)
	truncated := n > scanMaxRead
	if truncated {
		n = scanMaxRead
	}
	id := ids.New("scan", 6)
	text, values, cands := scanText(id, strings.ToValidUTF8(string(buf[:n]), "�"))
	d.scans.put(id, values, d.now())
	if lead != nil {
		d.tellTrust(ctx, lead, say.Say("{agent} read {file} for your knowledge store, with likely secrets hidden", lead.Name, p), say.Say("Reading changed nothing. What it stores from it is listed on its own."), false)
	}
	return connect.NewResponse(&v1.ScanKnowledgeFileResponse{ScanId: id, Text: text, Candidates: cands, Truncated: truncated}), nil
}

// scanRefused reports a path inside the daemon's own state dir: its token files, key and database are not notes.
func (d *Daemon) scanRefused(p string) bool {
	dir := filepath.Clean(d.paths.Dir)
	if dir == "" || dir == "." {
		return false
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator))
}

func readFull(f *os.File, buf []byte) (int, error) {
	total := 0
	for total < len(buf) {
		n, err := f.Read(buf[total:])
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}
