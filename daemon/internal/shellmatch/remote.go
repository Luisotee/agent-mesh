package shellmatch

import (
	"net"
	"os"
	"regexp"
	"slices"
	"strings"
)

// sshValueFlags are ssh's options that take a value (as in internal/cli's sshValueFlags).
const sshValueFlags = "BbcDEeFIiJLlmOoPpQRSWw"

// remoteSSHLocalPart is the part of a simple command (seg, read as words) that runs on this machine: for a plain
// `ssh` to another host, the command word and its options only (an option such as ProxyCommand runs here, so it stays
// for ExposeSSHLocalCommands), because the remote command runs there. An ssh to this machine (isLocalHost) runs it
// here: the segment is returned with the remote command read as a command of its own. Any other command, an ssh with
// no destination found, one with an option after the destination that runs a command here, and a segment with a
// command substitution (the local shell runs it) are returned whole.
func remoteSSHLocalPart(seg string, words []string) string {
	i := commandIndex(words)
	if i >= len(words) || CommandName(words[i]) != "ssh" || strings.Contains(seg, "$(") || strings.Contains(seg, "`") {
		return seg
	}
	opts, dest, ok := sshDestination(words[i+1:])
	if !ok {
		return seg
	}
	rest := words[i+1+len(opts)+1:]
	switch {
	case sshLocalCommandRE.MatchString(strings.Join(rest, " ")):
		return seg // ssh reads options after the destination too: one that runs a command here is read with the line
	case sshRunsHere(dest, seg):
		// It runs here: its remote command is read as a command of its own (`ssh localhost systemctl … stop agent-mesh`).
		return seg + " ; " + strings.Join(rest, " ") + " ; "
	}
	return " " + strings.Join(words[:i+1+len(opts)], " ") + " "
}

// hostNameOptionRE is an ssh `-o HostName=…` option: where the connection really goes.
var hostNameOptionRE = regexp.MustCompile(`(?i)hostname(?:\s*=\s*|\s+)["']?([^\s"';]+)`)

// sshRunsHere says whether an ssh to dest (in the command text) connects to this machine: its destination is local
// (isLocalHost), or a `-o HostName=` option is.
func sshRunsHere(dest, text string) bool {
	if isLocalHost(dest) {
		return true
	}
	for _, m := range hostNameOptionRE.FindAllStringSubmatch(text, -1) {
		if isLocalHost(m[1]) {
			return true
		}
	}
	return false
}

// sshDestination splits the words after `ssh` into its options and the destination (the first word that is no option,
// or the one after `--`). ok is false when there is none.
func sshDestination(args []string) (opts []string, dest string, ok bool) {
	for i := 0; i < len(args); i++ {
		w := args[i]
		if w == "--" {
			if i+1 < len(args) {
				return args[:i+1], args[i+1], true
			}
			return nil, "", false
		}
		if len(w) < 2 || w[0] != '-' {
			return args[:i], w, true
		}
		for j := 1; j < len(w); j++ {
			if !strings.ContainsRune(sshValueFlags, rune(w[j])) {
				continue
			}
			if j+1 == len(w) {
				i++ // the value is the next word
			}
			break
		}
	}
	return nil, "", false
}

var numericHostRE = regexp.MustCompile(`^(?:0x[0-9a-f]+|[0-9]+)(?:\.(?:0x[0-9a-f]+|[0-9]+))*$`)

// isLocalHost says whether an ssh destination (`user@host`, `ssh://user@host:port`, `[::1]`) is this machine: `localhost`,
// a loopback or unspecified address, one of its interfaces' addresses, its own host name (full or short), or a numeric
// form ssh would read as an address (`127.1`, `0x7f000001`, `0177.0.0.1`) that does not parse as one here, the
// standard /etc/hosts names of it, and a destination the shell expands: all read as local, the careful side. A name is never resolved (a hook must not wait on DNS), so an ssh config alias of this machine passes.
func isLocalHost(dest string) bool {
	h := strings.ToLower(strings.TrimSpace(dest))
	// A destination the shell or ssh expands (`$HOST`, `~`, a glob) is unknown: read as local.
	if strings.ContainsAny(h, "$~*?{}`\\") || strings.Index(h, "[") > 0 {
		return true
	}
	h = strings.TrimPrefix(h, "ssh://")
	if i := strings.LastIndex(h, "@"); i >= 0 {
		h = h[i+1:]
	}
	if i := strings.IndexAny(h, "/?"); i >= 0 {
		h = h[:i]
	}
	if strings.HasPrefix(h, "[") {
		if i := strings.Index(h, "]"); i > 0 {
			h = h[1:i]
		}
	} else if strings.Count(h, ":") == 1 {
		h = h[:strings.Index(h, ":")] // a port
	}
	h = strings.TrimSuffix(h, ".")
	if i := strings.Index(h, "%"); i >= 0 {
		h = h[:i] // an IPv6 zone
	}
	switch {
	case h == "" || h == "localhost" || strings.HasSuffix(h, ".localhost") || h == "localhost.localdomain" ||
		h == "ip6-localhost" || h == "ip6-loopback":
		return true
	case numericHostRE.MatchString(h) && net.ParseIP(h) == nil:
		return true
	}
	if hn, err := os.Hostname(); err == nil {
		hn = strings.ToLower(hn)
		if h == hn || h == strings.SplitN(hn, ".", 2)[0] {
			return true
		}
	}
	ip := net.ParseIP(h)
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsUnspecified() {
		return true
	}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
			return true
		}
	}
	return false
}

var heredocRE = regexp.MustCompile(`<<(-?)[ \t]*(?:'([^'\n]+)'|"([^"\n]+)"|\\?([A-Za-z0-9_]+))`)

// heredocText is which heredocs, beside those of `cat` and `tee`, a check takes for text it need not read.
type heredocText int

const (
	textOnly   heredocText = iota // a message's (`git commit -F -`, `mesh send --body -`); code an interpreter is fed is read, its strings too
	textRemote                    // what an ssh runs on another host
	textCode                      // all of them, and what an interpreter is fed
)

// interpreterRE is an interpreter on a heredoc's line, behind a wrapper or a pipe too.
var interpreterRE = regexp.MustCompile(`(?:^|[\s/;&|(])(?:python[\d.]*|node|bun|deno|ruby|perl|php)(?:\.exe)?(?:\s|$)`)

// withoutHeredocData is the line with the bodies of its data heredocs taken out: a heredoc whose command is `cat` or
// `tee` (a script an agent writes), or another that `text` names, and whose line goes on to no pipe or `>(…)`. The body of one with an unquoted delimiter that holds `$(` or a backquote stays (the local shell runs those),
// as does a body fed to anything else (`bash <<EOF`, `cat <<EOF | bash`), one with no terminator, and every body of a
// line with more than one heredoc or a `<<<`. The operator itself is blanked so the line is no longer read whole.
// With textOnly, code fed to an interpreter is also read string by string: `os.system("…")` runs what it quotes.
func withoutHeredocData(line string, text heredocText) string {
	if !strings.Contains(line, "<<") || strings.Contains(line, "<<<") {
		return line
	}
	lines := strings.Split(line, "\n")
	var out []string
	var open byte // the quote a line starts in
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		locs := heredocRE.FindAllStringSubmatchIndex(l, -1)
		if open != 0 || len(locs) != 1 {
			open, _ = quoteScan(open, l)
			out = append(out, l)
			continue
		}
		m := locs[0]
		// The operator must be one the shell reads: outside quotes and before any comment, and its delimiter word must
		// end where bash's does (`<<E"O"F` is the delimiter EOF).
		st, tainted := quoteScan(0, l[:m[0]])
		if st != 0 || tainted || (m[1] < len(l) && !strings.ContainsRune(" \t\r;|&<>()", rune(l[m[1]]))) {
			open, _ = quoteScan(open, l)
			out = append(out, l)
			continue
		}
		dash, quoted := l[m[2]:m[3]] == "-", m[4] >= 0 || m[6] >= 0
		delim := ""
		for _, g := range []int{4, 6, 8} {
			if m[g] >= 0 {
				delim = l[m[g]:m[g+1]]
			}
		}
		end := -1
		for j := i + 1; j < len(lines); j++ {
			t := strings.TrimRight(lines[j], "\r")
			if dash {
				t = strings.TrimLeft(t, "\t")
			}
			if t == delim {
				end = j
				break
			}
		}
		body := ""
		if end > i {
			body = strings.Join(lines[i+1:end], "\n")
		}
		if end < 0 || !dataHeredocFeeder(l[:m[0]], text) || strings.Contains(l[m[1]:], "|") || strings.Contains(l[m[1]:], ">(") ||
			(!quoted && (strings.Contains(body, "$(") || strings.Contains(body, "`"))) {
			open, _ = quoteScan(open, l)
			out = append(out, l)
			if text == textOnly && interpreterRE.MatchString(l[:m[0]]+" "+l[m[1]:]) {
				out = append(out, strings.NewReplacer(`"`, "\n", "'", "\n").Replace(body))
			}
			continue
		}
		kept := l[:m[0]] + " " + l[m[1]:]
		open, _ = quoteScan(open, kept)
		out = append(out, kept)
		i = end
	}
	return strings.Join(out, "\n")
}

// quoteScan reads s from the quote state open (0, ' or ") and returns the state at its end, and whether it met a
// backslash or a `#` outside quotes, which withoutHeredocData does not try to follow.
func quoteScan(open byte, s string) (byte, bool) {
	tainted := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case open == '\'':
			if c == '\'' {
				open = 0
			}
		case c == '\\':
			tainted = true
			i++
		case open == '"':
			if c == '"' {
				open = 0
			}
		case c == '\'' || c == '"':
			open = c
		case c == '#':
			tainted = true
		}
	}
	return open, tainted
}

// dataHeredocFeeder says whether the text before a heredoc operator ends in a command that takes its stdin as data:
// `cat`, `tee`, or one that `text` names.
func dataHeredocFeeder(before string, text heredocText) bool {
	var quote byte
	for i := 0; i < len(before); i++ { // the last separator outside quotes starts the command
		switch c := before[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '(' || c == '`':
			return false // a command or process substitution: its output may be run (`eval $(cat <<EOF`)
		case strings.IndexByte(";&|){}", c) >= 0:
			before = before[i+1:]
			i = -1
		}
	}
	words := shellWords(before)
	i := commandIndex(words)
	if i >= len(words) {
		return false
	}
	args := words[i+1:]
	switch CommandName(words[i]) {
	case "cat", "tee":
		return true
	case "python", "python3", "node", "ruby", "perl", "php":
		return text == textCode
	case "git":
		return text != textRemote && (slices.Contains(args, "commit") || slices.Contains(args, "tag") || slices.Contains(args, "notes"))
	case "gh":
		return text != textRemote && len(args) > 0 && slices.Contains([]string{"pr", "issue", "release", "api"}, args[0])
	case "mesh":
		return text != textRemote && len(args) > 0 && slices.Contains([]string{"send", "ask", "spawn"}, args[0])
	case "ssh":
		_, dest, ok := sshDestination(args)
		return text != textOnly && ok && !sshRunsHere(dest, before)
	}
	return false
}
