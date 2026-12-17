package shellmatch

import (
	"net"
	"os"
	"regexp"
	"strings"
)

// sshValueFlags are ssh's options that take a value (as in internal/cli's sshValueFlags).
const sshValueFlags = "BbcDEeFIiJLlmOoPpQRSWw"

// remoteSSHLocalPart is the part of a simple command (seg, read as words) that runs on this machine: for a plain
// `ssh` to another host, the command word and its options only (an option such as ProxyCommand runs here, so it stays
// for ExposeSSHLocalCommands), because the remote command runs there. An ssh to this machine (isLocalHost) runs it
// here: the segment is returned with the remote command read as a command of its own. Any other command, an ssh with
// no destination found, and a segment with a command substitution (the local shell runs it) are returned whole.
func remoteSSHLocalPart(seg string, words []string) string {
	i := commandIndex(words)
	if i >= len(words) || CommandName(words[i]) != "ssh" || strings.Contains(seg, "$(") || strings.Contains(seg, "`") {
		return seg
	}
	opts, dest, ok := sshDestination(words[i+1:])
	switch {
	case !ok:
		return seg
	case isLocalHost(dest):
		// It runs here: its remote command is read as a command of its own (`ssh localhost systemctl … stop agent-mesh`).
		return seg + " ; " + strings.Join(words[i+1+len(opts)+1:], " ") + " ; "
	}
	return " " + strings.Join(words[:i+1+len(opts)], " ") + " "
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
// form ssh would read as an address (`127.1`, `0x7f000001`) that does not parse as one here: all read as local, the
// careful side. A name is never resolved (a hook must not wait on DNS), so an ssh config alias of this machine passes.
func isLocalHost(dest string) bool {
	h := strings.ToLower(strings.TrimSpace(dest))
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
	case h == "" || h == "localhost" || strings.HasSuffix(h, ".localhost"):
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

// withoutHeredocData is the line with the bodies of its data heredocs taken out: a heredoc whose command is `cat` or
// `tee` (a script an agent writes) or an ssh to another host (its stdin runs there) and whose line goes on to no
// pipe. The body of one with an unquoted delimiter that holds `$(` or a backquote stays (the local shell runs those),
// as does a body fed to anything else (`bash <<EOF`, `cat <<EOF | bash`), one with no terminator, and every body of a
// line with more than one heredoc or a `<<<`. The operator itself is blanked so the line is no longer read whole.
func withoutHeredocData(line string) string {
	if !strings.Contains(line, "<<") || strings.Contains(line, "<<<") {
		return line
	}
	lines := strings.Split(line, "\n")
	var out []string
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		locs := heredocRE.FindAllStringSubmatchIndex(l, -1)
		if len(locs) != 1 {
			out = append(out, l)
			continue
		}
		m := locs[0]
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
		if end < 0 || !dataHeredocFeeder(l[:m[0]]) || strings.Contains(l[m[1]:], "|") ||
			(!quoted && (strings.Contains(body, "$(") || strings.Contains(body, "`"))) {
			out = append(out, l)
			continue
		}
		out = append(out, l[:m[0]]+" "+l[m[1]:])
		i = end
	}
	return strings.Join(out, "\n")
}

// dataHeredocFeeder says whether the text before a heredoc operator ends in a command that takes its stdin as data:
// `cat`, `tee`, or an ssh to another host.
func dataHeredocFeeder(before string) bool {
	if i := strings.LastIndexAny(before, ";&|(){}`"); i >= 0 {
		before = before[i+1:]
	}
	words := shellWords(before)
	i := commandIndex(words)
	if i >= len(words) {
		return false
	}
	switch CommandName(words[i]) {
	case "cat", "tee":
		return true
	case "ssh":
		_, dest, ok := sshDestination(words[i+1:])
		return ok && !isLocalHost(dest)
	}
	return false
}
