package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"github.com/Luisotee/agent-mesh/daemon/internal/version"
)

// Bug reports: an agent that hits a bug in agent-mesh itself searches the project's issues and adds to the matching
// one or files a new one, through the user's own `gh` login. The daemon holds the path so that nothing private
// leaves the host: every agent-written field is redacted (secrets, the host's own names and paths, addresses,
// URLs) and put into a fixed template, and the calls are limited per host. With no `gh` login nothing is sent and
// nothing is queued. `bugs.report` is opt-in (off until the user turns it on, a lead that helps set up asks), and DO_NOT_TRACK in the daemon's
// environment turns it off even then.

const (
	bugRepo         = "Luisotee/agent-mesh"
	bugMarker       = "mesh-bug-signature" // the dedupe line of a filed bug report
	bugMaxNew       = 15                   // new issues per host per rolling day
	bugMaxComments  = 40                   // comments per host per rolling day
	bugDay          = 24 * time.Hour       // the window of the two limits
	bugSigWindow    = 7 * 24 * time.Hour   // one post per signature per host in this time
	bugErrorMax     = 1500                 // characters of each agent-written field
	bugFieldMax     = 1000
	bugTitleMax     = 100
	bugQueryMax     = 200
	bugSearchLimit  = 5
	bugGHTimeout    = 20 * time.Second
	bugVersionProbe = 5 * time.Second
)

// bugParts are the parts a report may name.
var bugParts = []string{"daemon", "cli", "protocol", "skill", "desktop", "web", "android", "installer", "relay"}

// bugsOn reports `bugs.report`, off too under DO_NOT_TRACK (any value but empty, 0 or false).
func (d *Daemon) bugsOn(ctx context.Context) bool {
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("DO_NOT_TRACK"))); v != "" && v != "0" && v != "false" {
		return false
	}
	v, err := d.Setting(d.store.Read(ctx), "bugs.report")
	on, ok := v.(bool)
	return err == nil && ok && on // opt-in: an unreadable setting is off
}

// ── redaction ──

type bugReplace struct {
	from, to string
	word     *regexp.Regexp // for a name: matched as a whole word, any case; nil for a path or an exact string
	kind     string         // what the source was, for the final blocked check's reason (never posted)
}

// bugScrub hides what is the host's own in a text that is going to a public tracker.
type bugScrub struct{ pairs []bugReplace }

var (
	bugEmailRE   = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+`)
	bugIPv4RE    = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	bugIPv6RE    = regexp.MustCompile(`(?i)\b(?:[0-9a-f]{1,4}:){3,7}[0-9a-f]{1,4}\b|\bfe80::[0-9a-f:%\w]*`)
	bugURLRE     = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s)\]"'` + "`" + `]+`)
	bugWinPathRE = regexp.MustCompile(`\b[A-Za-z]:\\[^\s"'` + "`" + `]+`)
	// A UNC or WSL-share path (`\\server\share\dir`, `\\wsl.localhost\Ubuntu\home\bob`, `\\wsl$\Ubuntu\...`).
	bugUNCPathRE = regexp.MustCompile(`\\\\[A-Za-z0-9_.$-]+(?:\\[^\s\\"'` + "`" + `]+)*`)
	// A path goes on through a placeholder (`~/.claude/projects/-home-[user]-acme`): the names were replaced first.
	bugTildeRE   = regexp.MustCompile(`~/[\w.@+%/\[\]<>-]+`)
	bugAbsPathRE = regexp.MustCompile("(^|[\\s\"'`(=,\\[])(/[\\w.@+%\\[\\]<>-]+(?:/[\\w.@+%\\[\\]<>-]+)+)")
	bugMentionRE = regexp.MustCompile(`@([A-Za-z0-9_-])`)
	bugNumRE     = regexp.MustCompile(`[0-9]+`)
	bugHexRE     = regexp.MustCompile(`\b[0-9a-f]{8,}\b`)
	bugQuotedRE  = regexp.MustCompile(`"[^"\n]*"|'[^'\n]*'`)
	bugSpaceRE   = regexp.MustCompile(`\s+`)
	bugMarkerRE  = regexp.MustCompile(`(?i)mesh-(?:bug|feature)-signature`)

	// New identifiers, all folded to typed `<...>` placeholders (rendered as `&lt;...>` on GitHub,
	// since `<` is escaped after). bugSHARE needs a digit as well (checked in clean): `decade` is not a SHA.
	bugSHARE        = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)
	bugPRRE         = regexp.MustCompile(`(?i)\bPR\s+#?(\d+)\b`)
	bugIssueRE      = regexp.MustCompile(`(?i)\bissues?\s+#?(\d+)\b`)
	bugHashRE       = regexp.MustCompile(`#(\d+)\b`)
	bugPullRE       = regexp.MustCompile(`\bpull/(\d+)/head\b`)
	bugReviewRE     = regexp.MustCompile(`(?i)(--review\s+)(\d+)\b`)
	bugHeadBranchRE = regexp.MustCompile(`(?i)(head branch\s+)([^\s,;` + "`'\"" + `]+)`)
	bugBranchArgRE  = regexp.MustCompile(`(?i)\bbranch\s+["'` + "`" + `][^"'` + "`" + `\n]+["'` + "`" + `]`)
	// A branch of the `mesh/<run>/<slug>` shape (also `agents/<...>` worktree names).
	bugMeshBranchRE = regexp.MustCompile(`\bmesh/[A-Za-z0-9_.-]+/[A-Za-z0-9_./-]*[A-Za-z0-9_.-]`)
	// `a public mirror source` must not match: the remote words below need an `owner/name` after them.
	bugRemoteRE      = regexp.MustCompile(`(?i)(remotes?\s+[A-Za-z0-9_.-]+\s*\(?\s*|origin\s*\(?\s*|upstream\s*\(?\s*|fork\s+of\s+|github\.com[/:]\s*)(<org>|\[org\]|&lt;org(?:&gt;|>)|[A-Za-z0-9_][A-Za-z0-9_.-]*)/(<repo>|\[repo\]|&lt;repo(?:&gt;|>)|[A-Za-z0-9_][A-Za-z0-9_.-]*)`)
	bugPartialRepoRE = regexp.MustCompile(`([A-Za-z0-9_][A-Za-z0-9_.-]*)/(<repo>|\[repo\]|&lt;repo(?:&gt;|>))`)
	bugPartialOrgRE  = regexp.MustCompile(`(<org>|\[org\]|&lt;org(?:&gt;|>))/([A-Za-z0-9_][A-Za-z0-9_.-]*)`)
	bugIssuesSlashRE = regexp.MustCompile(`(?i)(Luisotee/agent-mesh/)?\b(issues?)/(\d+)\b`)
	bugWSLRE         = regexp.MustCompile(`(?i)/mnt/[a-z]/Users/[^/\s"'` + "`" + `]+(?:/[^/\s"'` + "`" + `]+)*`)
	bugWinUserRE     = regexp.MustCompile(`(?i)\b[A-Za-z]:\\Users\\[^\\\s"'` + "`" + `]+(?:\\[^\\\s"'` + "`" + `]+)*`)
	bugHomeUserRE    = regexp.MustCompile(`/home/[^/\s"'` + "`" + `]+(?:/[^/\s"'` + "`" + `]+)*|/Users/[^/\s"'` + "`" + `]+(?:/[^/\s"'` + "`" + `]+)*`)

	// bugTLDs are the endings a bare hostname may have. `sh` and `so` are real TLDs but read as code
	// files (`main.sh`, `lib.so`), so they stay out, as do the generic words that read as code
	// (`slog.Info`, `cfg.Home`, `t.Test`): a host under one is still hidden in a URL or an address.
	// Matching is lowercase-only: real hostnames are lowercase, while `Info`, `Home` and `Test` are code.
	bugTLDs   = `com|org|net|io|dev|ai|co|br|xyz|site|online|tech|cloud|gg|blog|shop|pro|biz|us|uk|de|fr|jp|cn|ru|au|ca|nl|se|ch|es|eu|edu|gov|tv|cc|example|internal|lan`
	bugFQDNRE = regexp.MustCompile(`\b(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+(?:` + bugTLDs + `)\b`)
	// The allowlisted repo URL: the base (`.../agent-mesh`, optionally `.git`) plus a tail of plain
	// path segments under the tracker's own pages (`/issues/3`, `/pull/1/files`, `/blob/...`, `/tree/...`,
	// `/commit/...`). No query, fragment or other page: `?ref=https://gitlab.acme.corp/...` stays for the
	// patterns, so the foreign URL is redacted. A match glued to a longer name (`.../agent-mesh-private`,
	// `.../agent-mesh.evil.example`) is not the project's URL: it stays for the patterns (checked where it
	// is hidden, since RE2 has no lookahead).
	// The match must start at the text start or after whitespace or an opener (quote, backtick,
	// bracket, paren, brace, `<`): notably not after `=`, `/`, `?`, `&` or `:`, so an allowlisted
	// URL embedded in a foreign one (`https://evil.example/?x=https://github.com/Luisotee/agent-mesh`)
	// is not allowlisted and the whole foreign URL redacts as one. The one boundary char is consumed
	// (RE2 has no lookbehind) and kept where the match is hidden. A match glued to a longer name
	// stays for the patterns via bugGlued, the right-side bound.
	bugAllowRepoURLRE = regexp.MustCompile(`(?i)(^|[\s"'` + "`" + `({\[<])https://github\.com/Luisotee/agent-mesh(?:\.git)?(?:/(?:issues|pull|blob|tree|commit)(?:/[A-Za-z0-9_.\-/]*)?)?`)
	// A rendered placeholder (`&lt;repo>`): blanked before the final blocked check, so a known
	// name equal to a placeholder word (`repo`, `host`) does not block every report.
	bugPlaceholderRE = regexp.MustCompile(`&lt;[a-z]+>`)
	// Either placeholder style, for a signature that is stable across them.
	bugSigPlaceRE = regexp.MustCompile(`(?i)&lt;[a-z]+>|<[a-z]+>|\[[a-z]+\]`)
)

// bugKeepPaths are the places of agent-mesh's own install that may stay in a report: they say nothing of the user.
var bugKeepPaths = []string{"~/.local/lib/agent-mesh", "~/.config/agent-mesh"}

// bugKeepFiles are the CLIs' own rules and settings files: never the folders beside them, which are named after the
// user's projects (`~/.claude/projects/-home-u-clients-acme/`).
var bugKeepFiles = []string{"~/.claude/CLAUDE.md", "~/.claude/settings.json", "~/.gemini/AGENTS.md", "~/.gemini/settings.json"}

func bugKeepPath(p string) bool {
	if strings.HasPrefix(p, "/agentmesh.v1.") { // an API procedure, `/agentmesh.v1.MeshService/ReportBug`
		return true
	}
	if containsStr(bugKeepFiles, p) {
		return true
	}
	for _, k := range bugKeepPaths {
		if p == k || strings.HasPrefix(p, k+"/") {
			return true
		}
	}
	return false
}

// bugAllowHosts are the public names that may stay in a report: agent-mesh's own relay hosts.
var bugAllowHosts = []string{"agent-mesh.luisotee.com", "relay.agent-mesh.luisotee.com", "github.com"}

// bugOrgRepoFromURL splits a clone URL's `org/repo` off (`git@github.com:org/repo.git`,
// `https://github.com/org/repo`, `ssh://git@host/org/repo`). Empty when it has none.
func bugOrgRepoFromURL(u string) (org, repo string) {
	u = strings.TrimSpace(u)
	u = strings.TrimSuffix(u, ".git")
	u = strings.TrimSuffix(u, "/")
	if u == "" {
		return "", ""
	}
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
		if j := strings.Index(u, "/"); j >= 0 {
			u = u[j+1:]
		} else {
			return "", ""
		}
	} else if i := strings.LastIndex(u, ":"); i >= 0 && strings.Contains(u[:i], "@") {
		u = u[i+1:] // scp-like `[user@]host:org/repo`
	}
	parts := strings.Split(u, "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", ""
	}
	return parts[0], strings.TrimSuffix(parts[1], ".git")
}

// bugHostOfURL names the host of a URL (`https://host:port/path` -> `host`). Empty when none.
func bugHostOfURL(u string) string {
	u = strings.TrimSpace(strings.ToLower(u))
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
	} else {
		return ""
	}
	if j := strings.IndexAny(u, "/?#"); j >= 0 {
		u = u[:j]
	}
	if j := strings.LastIndex(u, "@"); j >= 0 {
		u = u[j+1:]
	}
	if h, _, ok := strings.Cut(u, ":"); ok {
		u = h
	}
	u = strings.Trim(u, ".")
	if u == "" || !strings.Contains(u, ".") {
		return ""
	}
	return u
}

// bugPathChar is a character a path's folder name goes on with.
func bugPathChar(r rune) bool {
	return r == '_' || r == '@' || r == '+' || r == '%' || r == '-' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

// bugGlued reports whether an allowlisted URL match runs on into a longer name (`-private`,
// `.evil.example`): a sentence period followed by a space, a closer or the end is fine.
func bugGlued(text string, end int) bool {
	if end >= len(text) {
		return false
	}
	if c := text[end]; c == '.' {
		after := text[end+1:]
		if len(after) > 0 && after[0] != ' ' && after[0] != '\n' && after[0] != '\t' &&
			!strings.ContainsAny(string(after[0]), `)]}"'`+"`,:;!?") {
			return true
		}
		return false
	} else if c == '-' || c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
		return true
	}
	return false
}

// bugUnallow removes the allowlisted repo URL spans that are not glued to a longer name.
// The leading boundary char the pattern consumes is kept; only the URL itself is cut.
func bugUnallow(text string) string {
	idx := bugAllowRepoURLRE.FindAllStringSubmatchIndex(text, -1)
	if len(idx) == 0 {
		return text
	}
	var b strings.Builder
	prev := 0
	for _, loc := range idx {
		inner := loc[3] // end of the leading-boundary group: the URL starts here
		if inner < loc[0] {
			inner = loc[0]
		}
		if bugGlued(text, loc[1]) {
			continue
		}
		b.WriteString(text[prev:inner])
		prev = loc[1]
	}
	b.WriteString(text[prev:])
	return b.String()
}

// bugReplacePath replaces a folder's path where it ends: at the end of the text, a slash or anything that is not
// the next character of a name, so `/home/u/projects` does not take half of `/home/u/projects-private`.
func bugReplacePath(text, from, to string) string {
	var b strings.Builder
	for {
		i := strings.Index(text, from)
		if i < 0 {
			break
		}
		rest := []rune(text[i+len(from):])
		ends := len(rest) == 0 || !bugPathChar(rest[0]) && (rest[0] != '.' || len(rest) == 1 || !bugPathChar(rest[1]))
		b.WriteString(text[:i])
		if ends {
			b.WriteString(to)
		} else {
			b.WriteString(from)
		}
		text = text[i+len(from):]
	}
	b.WriteString(text)
	return b.String()
}

// bugPathHit reports whether from occurs in text ending at a path boundary (the same rule
// bugReplacePath replaces by), case already folded by the caller.
func bugPathHit(text, from string) bool {
	for {
		i := strings.Index(text, from)
		if i < 0 {
			return false
		}
		rest := []rune(text[i+len(from):])
		if len(rest) == 0 || !bugPathChar(rest[0]) && (rest[0] != '.' || len(rest) == 1 || !bugPathChar(rest[1])) {
			return true
		}
		text = text[i+len(from):]
	}
}

// bugLogin is the user's GitHub login, asked of gh once and kept; with fetch false (a dry run, which makes no call)
// only a kept one.
func (d *Daemon) bugLogin(ctx context.Context, fetch bool) string {
	d.bugLoginMu.Lock()
	defer d.bugLoginMu.Unlock()
	if d.bugLoginV == "" && fetch {
		rctx, cancel := context.WithTimeout(ctx, bugGHTimeout)
		defer cancel()
		if out, err := d.runGH(rctx, "", "api", "--hostname", "github.com", "user", "--jq", ".login"); err == nil {
			d.bugLoginV = strings.TrimSpace(string(out))
		}
	}
	return d.bugLoginV
}

// newBugScrub collects this host's own identifiers: its home, user, host name, state folder, the repos
// folders and the repos and agents it knows, the run ids and titles, paired hosts, knowledge hosts and note
// names, peer repos, and the orgs and repos of the clones it knows. Bodies of guidance and knowledge notes are
// never taken: only their distinctive identifiers (note names, scopes' repo keys, host names and addresses).
func (d *Daemon) newBugScrub(ctx context.Context, fetchLogin bool) *bugScrub {
	s := &bugScrub{}
	path := func(p, to, kind string) {
		p = filepath.Clean(strings.TrimSpace(p))
		if len(p) <= 1 || p == "." {
			return
		}
		if !filepath.IsAbs(p) && !strings.HasPrefix(p, "~") && len(p) < 4 {
			return // a short name is not a distinctive path; blocked() would match it everywhere
		}
		s.pairs = append(s.pairs, bugReplace{from: p, to: to, kind: kind})
	}
	// bugDefaultBranch reports the branch names shared by every repo: redacting the word `main`
	// would turn `func main` into `func <branch>`.
	bugDefaultBranch := func(b string) bool {
		switch strings.ToLower(strings.TrimSpace(b)) {
		case "main", "master", "develop", "trunk", "head":
			return true
		}
		return false
	}
	// bugDefaultRemote reports the remote names shared by every clone: generic words, not identifiers.
	bugDefaultRemote := func(remote string) bool {
		switch strings.ToLower(strings.TrimSpace(remote)) {
		case "origin", "upstream":
			return true
		}
		return false
	}
	name := func(n, to, kind string) {
		n = strings.TrimSpace(n)
		if len(n) < 4 {
			return
		}
		switch strings.ToLower(n) {
		case "agent-mesh", "mesh", "meshd", "claude", "agy", "opencode", "copilot", "codex", "cursor", "root", "worker", "reviewer", "asker":
			return // the project's own words
		}
		s.pairs = append(s.pairs, bugReplace{from: n, to: to, word: regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(n) + `\b`), kind: kind})
	}
	// The user's own names (login, host, gh account) go even when short, case-sensitively as whole words: a user `ana`
	// is not in `banana`. A project's or an agent's name needs four characters.
	ident := func(n, to, kind string) {
		n = strings.TrimSpace(n)
		switch {
		case len(n) >= 4:
			name(n, to, kind)
		case len(n) >= 2:
			s.pairs = append(s.pairs, bugReplace{from: n, to: to, word: regexp.MustCompile(`\b` + regexp.QuoteMeta(n) + `\b`), kind: kind})
		}
	}
	// An exact phrase (a run title): replaced wherever it appears.
	phrase := func(p, to, kind string) {
		p = strings.TrimSpace(p)
		if len(p) < 4 {
			return
		}
		s.pairs = append(s.pairs, bugReplace{from: p, to: to, kind: kind})
	}
	orgRepo := func(org, repo string) {
		org = strings.TrimSpace(org)
		repo = strings.TrimSpace(repo)
		if org != "" && !strings.EqualFold(org, "Luisotee") {
			name(org, "<org>", "org name")
		}
		if repo != "" && !strings.EqualFold(repo, "agent-mesh") {
			name(repo, "<repo>", "repo name")
		}
	}
	home := d.userHome()
	if d.paths.Dir != "" {
		path(d.paths.Dir, "<state>", "state path")
	}
	var repoDirs []string
	r := d.store.Read(ctx)
	if dirs, err := d.Setting(r, "repos.dir"); err == nil {
		if list, ok := dirs.([]any); ok {
			for _, e := range list {
				if str, ok := e.(string); ok {
					dir := expandHome(str)
					path(dir, "<repos>", "repos path")
					repoDirs = append(repoDirs, dir)
					if ents, err := os.ReadDir(dir); err == nil {
						for i, e := range ents {
							if i >= 300 {
								break
							}
							if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
								name(e.Name(), "<repo>", "repo name")
							}
						}
					}
				}
			}
		}
	}
	if agents, err := r.AllAgents(); err == nil {
		for _, a := range agents {
			path(a.Repo, "<repo>", "repo path")
			path(a.Worktree, "<repo>", "repo path")
			name(filepath.Base(a.Repo), "<repo>", "repo name")
			if a.Branch != "" && !bugDefaultBranch(a.Branch) {
				name(a.Branch, "<branch>", "branch name")
			}
			name(a.Name, "<agent>", "agent name")
			name(a.RunId, "<run>", "run id")
		}
	}
	if runs, err := r.ListRuns(true); err == nil {
		for _, ru := range runs {
			name(ru.Id, "<run>", "run id")
			if ru.Title != "" {
				phrase(ru.Title, "<run>", "run title")
			}
		}
	}
	if hosts, err := r.ListHosts(); err == nil {
		for _, h := range hosts {
			name(h.Name, "<host>", "paired host")
			if h.HostId != "" {
				name(h.HostId, "<host>", "paired host")
			}
			for _, u := range []string{h.DirectUrl, h.RelayUrl, h.RelayTcp} {
				if host := bugHostOfURL(u); host != "" {
					name(host, "<host>", "paired host")
				} else if strings.TrimSpace(u) != "" {
					name(strings.TrimSpace(u), "<host>", "paired host")
				}
			}
		}
	}
	if khosts, err := r.ListKnowledgeHosts(); err == nil {
		for _, h := range khosts {
			name(h.Name, "<host>", "knowledge host")
			name(h.Address, "<host>", "knowledge host")
			name(h.User, "<user>", "knowledge user")
			for _, p := range h.Projects {
				if strings.Contains(p.Repo, "/") {
					org, repo := bugOrgRepoFromURL(p.Repo)
					if org == "" && repo == "" {
						parts := strings.SplitN(p.Repo, "/", 2)
						org, repo = strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
					}
					orgRepo(org, repo)
				} else {
					name(p.Repo, "<repo>", "repo name")
				}
				path(expandHome(p.Repo), "<repo>", "repo path")
			}
		}
	}
	if notes, err := r.ListKnowledgeNotes(); err == nil {
		for _, n := range notes {
			name(n.Name, "<note>", "knowledge note")
		}
	}
	if guides, err := r.ListGuidance(); err == nil {
		for _, g := range guides {
			if rest, ok := strings.CutPrefix(g.Scope, "repo:"); ok {
				name(strings.TrimSpace(rest), "<repo>", "repo name")
			} else if rest, ok := strings.CutPrefix(g.Scope, "group:"); ok {
				name(strings.TrimSpace(rest), "<repo>", "repo name")
			}
		}
	}
	if peers, err := r.ListPeers(""); err == nil {
		for _, p := range peers {
			name(p.Name, "<repo>", "repo name")
			if org, repo := bugOrgRepoFromURL(p.Repo); org != "" || repo != "" {
				orgRepo(org, repo)
			} else {
				name(p.Repo, "<repo>", "repo name")
			}
			if p.Upstream != nil {
				if remote := strings.TrimSpace(p.Upstream.Remote); remote != "" && !bugDefaultRemote(remote) {
					name(remote, "<repo>", "repo name")
				}
				if branch := strings.TrimSpace(p.Upstream.Branch); branch != "" && !bugDefaultBranch(branch) {
					name(branch, "<branch>", "branch name")
				}
			}
		}
	}
	// The orgs and repos of the clones this host works in, from their own remotes.
	// The lookups run in parallel: serially a broken remote could hold an error path for 40 s.
	seenRemotes := map[string]bool{}
	var remoteDirs []string
	addRemoteDir := func(dir string) {
		dir = filepath.Clean(strings.TrimSpace(dir))
		if dir == "" || dir == "." || seenRemotes[dir] || len(seenRemotes) >= 20 {
			return
		}
		seenRemotes[dir] = true
		remoteDirs = append(remoteDirs, dir)
	}
	for _, dir := range repoDirs {
		if ents, err := os.ReadDir(dir); err == nil {
			for i, e := range ents {
				if i >= 60 {
					break
				}
				if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
					addRemoteDir(filepath.Join(dir, e.Name()))
				}
			}
		}
	}
	if agents, err := r.AllAgents(); err == nil {
		seen := map[string]bool{}
		for _, a := range agents {
			if a.Repo != "" && !seen[a.Repo] && len(seen) < 20 {
				seen[a.Repo] = true
				addRemoteDir(a.Repo)
			}
		}
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, dir := range remoteDirs {
		wg.Add(1)
		go func(dir string) {
			defer wg.Done()
			rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			out, err := git(rctx, dir, "remote", "get-url", "origin")
			if err != nil {
				return
			}
			if org, repo := bugOrgRepoFromURL(out); org != "" || repo != "" {
				mu.Lock()
				orgRepo(org, repo)
				mu.Unlock()
			}
		}(dir)
	}
	wg.Wait()
	if home != "" {
		path(home, "~", "home path")
	}
	if host, err := os.Hostname(); err == nil {
		ident(host, "<host>", "host name")
	}
	if u := os.Getenv("USER"); u != "" {
		ident(u, "<user>", "user name")
	}
	if home != "" {
		ident(filepath.Base(home), "<user>", "user name")
	}
	if login := d.bugLogin(ctx, fetchLogin); login != "" && !strings.EqualFold(login, "Luisotee") {
		ident(login, "<user>", "user name") // the project's own org is no identifier (it stays readable below)
	}
	// Longest first, so a folder wins over the home that holds it.
	sort.SliceStable(s.pairs, func(i, j int) bool { return len(s.pairs[i].from) > len(s.pairs[j].from) })
	return s
}

// clean redacts text and cuts it to max characters. Order: likely secrets, the host's own identifiers, then
// patterns (orgs and repos, SHAs, branches, issue numbers, addresses, URLs, paths), then what could ping
// someone or hide text in the Markdown. Placeholders are typed `<...>` (GitHub shows them as `&lt;...>`,
// since `<` is escaped after): `<org>`, `<repo>`, `<branch>`, `<sha>`, `<n>`, `<user>`, `<host>`, `<agent>`,
// `<run>`, `<note>`, `<email>`, `<ip>`, `<url>`, `<path>`, `<secret>`, `<state>`, `<marker>`.
func (s *bugScrub) clean(text string, max int) string {
	text = strings.ToValidUTF8(text, "")
	text = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		// Control characters and Unicode format characters (Cf: U+00AD, U+200B-U+200D, U+2060,
		// U+FEFF and the rest) are stripped before scanning: a name split by one renders intact
		// on GitHub but would get past both clean and blocked.
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, text)
	text = strings.ReplaceAll(text, "\r", "")
	// A secret first: its span is cut out by position, before any other replacement moves the text.
	found := findSecrets(text)
	for i := len(found) - 1; i >= 0; i-- {
		text = text[:found[i].start] + "<secret>" + text[found[i].end:]
	}
	for _, p := range s.pairs {
		if p.word != nil {
			text = p.word.ReplaceAllLiteralString(text, p.to)
		} else if strings.ContainsAny(p.from, " \t\n") {
			text = strings.ReplaceAll(text, p.from, p.to)
		} else {
			text = bugReplacePath(text, p.from, p.to)
		}
	}
	// The allowlisted repo URL stays readable however long (`.../issues/3` included): hide it while the
	// patterns run, then put it back. A match glued to a longer name (`.../agent-mesh-private`,
	// `.../agent-mesh.evil.example`) is not the project's URL: it stays for the patterns.
	var allowed []string
	hideAllowed := func(text string) string {
		idx := bugAllowRepoURLRE.FindAllStringSubmatchIndex(text, -1)
		if len(idx) == 0 {
			return text
		}
		var b strings.Builder
		prev := 0
		for _, loc := range idx {
			inner := loc[3] // end of the leading-boundary group: the URL starts here
			if inner < loc[0] {
				inner = loc[0]
			}
			end := loc[1]
			if bugGlued(text, end) {
				continue
			}
			allowed = append(allowed, text[inner:end])
			b.WriteString(text[prev:inner])
			b.WriteString("\x00allow" + strconv.Itoa(len(allowed)-1) + "\x00")
			prev = end
		}
		b.WriteString(text[prev:])
		return b.String()
	}
	text = hideAllowed(text)
	restoreAllowed := func(t string) string {
		for i, u := range allowed {
			t = strings.ReplaceAll(t, "\x00allow"+strconv.Itoa(i)+"\x00", u)
		}
		return t
	}
	// Known shapes of `org/repo`: after the pairs ran, one side may already be a placeholder.
	text = bugRemoteRE.ReplaceAllStringFunc(text, func(m string) string {
		loc := bugRemoteRE.FindStringSubmatchIndex(m)
		if len(loc) != 8 {
			return m
		}
		org, repo := m[loc[4]:loc[5]], m[loc[6]:loc[7]]
		if strings.EqualFold(org, "Luisotee") && strings.EqualFold(repo, "agent-mesh") {
			return m
		}
		return m[:loc[4]] + "<org>/<repo>" + m[loc[7]:]
	})
	text = bugPartialRepoRE.ReplaceAllString(text, "$1/<repo>")
	text = bugPartialOrgRE.ReplaceAllString(text, "<org>/$2")
	// Branches: `mesh/<run>/<slug>`, `branch "x"`, `head branch x`.
	text = bugMeshBranchRE.ReplaceAllString(text, "<branch>")
	text = bugBranchArgRE.ReplaceAllString(text, `branch "<branch>"`)
	text = bugHeadBranchRE.ReplaceAllString(text, "${1}<branch>")
	// SHAs (seven to forty hex characters with both a digit and a letter): commit ids, not words
	// (`decade` has no digit) and not counts or timestamps (pure digits stay readable).
	text = bugSHARE.ReplaceAllStringFunc(text, func(m string) string {
		if !strings.ContainsAny(m, "0123456789") || !strings.ContainsAny(strings.ToLower(m), "abcdef") {
			return m
		}
		return "<sha>"
	})
	// Issue and PR numbers of other repos: the shape alone says nothing of this repo, so every one goes.
	// (This repo's own URL was hidden above and is put back after.)
	text = bugPullRE.ReplaceAllString(text, "pull/<n>/head")
	text = bugReviewRE.ReplaceAllString(text, "${1}<n>")
	text = bugPRRE.ReplaceAllString(text, "PR <n>")
	text = bugIssueRE.ReplaceAllString(text, "issue <n>")
	text = bugIssuesSlashRE.ReplaceAllString(text, "issue/<n>")
	text = bugHashRE.ReplaceAllString(text, "#<n>")
	text = bugURLRE.ReplaceAllString(text, "<url>")
	text = restoreAllowed(text)
	text = bugEmailRE.ReplaceAllString(text, "<email>")
	text = bugIPv4RE.ReplaceAllString(text, "<ip>")
	text = bugIPv6RE.ReplaceAllString(text, "<ip>")
	text = bugFQDNRE.ReplaceAllStringFunc(text, func(h string) string {
		for _, a := range bugAllowHosts {
			if strings.EqualFold(h, a) || strings.HasSuffix(strings.ToLower(h), "."+a) {
				return h
			}
		}
		// A repo file is not a host (`main.sh` stays out of the TLD list already; guard the rest).
		if strings.Contains(h, "/") {
			return h
		}
		return "<host>"
	})
	text = bugUNCPathRE.ReplaceAllString(text, "<path>")
	text = bugWSLRE.ReplaceAllString(text, "<path>")
	text = bugWinUserRE.ReplaceAllString(text, "<path>")
	text = bugHomeUserRE.ReplaceAllStringFunc(text, func(m string) string {
		if bugKeepPath(m) {
			return m
		}
		return "<path>"
	})
	text = bugWinPathRE.ReplaceAllString(text, "<path>")
	text = bugTildeRE.ReplaceAllStringFunc(text, func(p string) string {
		if bugKeepPath(strings.TrimRight(p, ".,:;)]")) {
			return p
		}
		return "~/<path>"
	})
	text = bugAbsPathRE.ReplaceAllStringFunc(text, func(m string) string {
		lead := ""
		if m != "" && m[0] != '/' {
			lead, m = m[:1], m[1:]
		}
		if bugKeepPath(m) {
			return lead + m
		}
		return lead + "<path>"
	})
	text = bugMarkerRE.ReplaceAllString(text, "<marker>") // the dedupe line is the daemon's alone
	text = strings.ReplaceAll(text, "<", "&lt;")
	text = bugMentionRE.ReplaceAllString(text, "@\u200b$1")
	text = strings.TrimSpace(text)
	if r := []rune(text); len(r) > max {
		text = string(r[:max]) + "…"
	}
	return text
}

// bugScrubbed holds the redacted field values before they go into the template: the final blocked
// check runs on these, never on the template, so an agent line starting with a template prefix
// (`- OS:`, `**Error**`, `[auto] x:`) cannot dodge it. The daemon's own template lines (Part's
// validated enum, the Where versions) never reach the check, so a repo named like one cannot block
// every report.
type bugScrubbed struct{ errText, what, steps, command, titleCore string }

// scrubFields redacts the request's agent-written fields. bugBuild renders these into the template;
// blocked checks them before they go in.
func (s *bugScrub) scrubFields(req *v1.ReportBugRequest) bugScrubbed {
	errText := s.clean(req.Error, bugErrorMax)
	what := s.clean(req.What, bugFieldMax)
	steps := s.clean(req.Steps, bugFieldMax)
	command := strings.ReplaceAll(s.oneLine(req.Command, 80), "`", "")
	first := errText
	if first == "" {
		first = what
	}
	first, _, _ = strings.Cut(first, "\n")
	return bugScrubbed{errText: errText, what: what, steps: steps, command: command, titleCore: s.oneLine(first, bugTitleMax)}
}

// blocked reports the kind of a known identifier that survived clean (never the value: the reason is posted).
// Allowlisted spans (this repo's slug and URLs, its relay hosts) and rendered placeholders do not count:
// the check is over the scrubbed field values with those blanked, and paths use the same
// boundary rule clean replaces by, so a project `app` does not match `happened`.
func (s *bugScrub) blocked(fields ...string) string {
	text := strings.Join(fields, "\n")
	lower := strings.ToLower(text)
	strip := func(t string) string {
		t = strings.ReplaceAll(t, "luisotee/agent-mesh", "")
		t = bugUnallow(t)
		for _, a := range bugAllowHosts {
			t = strings.ReplaceAll(strings.ToLower(t), a, "")
		}
		return t
	}
	cleaned := strip(lower)
	cleaned = bugPlaceholderRE.ReplaceAllString(cleaned, " ")
	for _, p := range s.pairs {
		if p.from == "" || p.kind == "" {
			continue
		}
		from := strings.ToLower(strings.TrimSpace(p.from))
		if len(from) < 2 {
			continue
		}
		hit := false
		switch {
		case p.word != nil:
			// Word pairs match case-insensitively here, the backstop: a short user name
			// compiled case-sensitively would otherwise never fire against the lowered text.
			pat := p.word.String()
			if !strings.HasPrefix(pat, "(?i)") {
				pat = "(?i)" + pat
			}
			if ok, _ := regexp.MatchString(pat, cleaned); ok {
				hit = true
			}
		case strings.ContainsAny(from, " \t\n"):
			// An exact phrase (a run title): a plain substring says enough.
			if strings.Contains(cleaned, from) {
				hit = true
			}
		default:
			// A path: the same boundary rule clean replaces by. Short relative names are
			// not distinctive (`app` would match `happened`); clean leaves them too.
			if len(from) >= 4 || strings.ContainsAny(from, `/\`) || strings.HasPrefix(from, "~") {
				hit = bugPathHit(cleaned, from)
			}
		}
		if hit {
			return p.kind
		}
	}
	return ""
}

// oneLine is a redacted text on one line, cut to max characters.
func (s *bugScrub) oneLine(text string, max int) string {
	return bugSpaceRE.ReplaceAllString(s.clean(text, max*2), " ")
}

// ── the report ──

// bugSignature identifies a bug across hosts and agents: the part, the command and the first line of the redacted
// error, lower-cased with numbers, long hex strings and quoted text folded. Twelve hex characters.
// Placeholders fold to one form, so the `[...]` reports filed before the `<...>` redaction still dedupe.
func bugSignature(part, command, errLine string) string {
	norm := func(s string) string {
		s = strings.ToLower(s)
		s = bugQuotedRE.ReplaceAllString(s, "Q")
		s = bugHexRE.ReplaceAllString(s, "N")
		s = bugNumRE.ReplaceAllString(s, "N")
		s = bugSigPlaceRE.ReplaceAllString(s, "P")
		return strings.TrimSpace(bugSpaceRE.ReplaceAllString(s, " "))
	}
	sum := sha256.Sum256([]byte(norm(part) + "|" + norm(command) + "|" + norm(errLine)))
	return hex.EncodeToString(sum[:])[:12]
}

// fence wraps text in a code fence longer than any run of backticks in it.
func bugFence(text string) string {
	longest, run := 0, 0
	for _, r := range text {
		if r == '`' {
			run++
			if run > longest {
				longest = run
			}
		} else {
			run = 0
		}
	}
	f := strings.Repeat("`", max(3, longest+1))
	return f + "\n" + text + "\n" + f
}

// bugText is a redacted report: the title (empty for a comment) and the body.
type bugText struct{ title, body string }

func (d *Daemon) bugWhere(ctx context.Context, caller *v1.Agent) string {
	var b strings.Builder
	fmt.Fprintf(&b, "- agent-mesh: %s\n", version.String())
	osName := goruntime.GOOS + "/" + goruntime.GOARCH
	if _, err := os.Stat("/proc/sys/fs/binfmt_misc/WSLInterop"); err == nil {
		osName += " (WSL)"
	}
	fmt.Fprintf(&b, "- OS: %s\n", osName)
	if caller != nil {
		role := strings.ToLower(strings.TrimPrefix(caller.Role.String(), "AGENT_ROLE_"))
		cli := caller.Kind
		if v := d.cliVersionOf(ctx, caller.Kind, bugVersionProbe); v != "" {
			cli += " " + v
		}
		fmt.Fprintf(&b, "- Reporting agent: %s, role %s\n", cli, role)
	}
	return strings.TrimRight(b.String(), "\n")
}

// bugBuild builds the report's text from the request's redacted fields, and returns the scrubbed
// fields beside it for the blocked check.
func (d *Daemon) bugBuild(ctx context.Context, s *bugScrub, req *v1.ReportBugRequest, caller *v1.Agent, sig string, comment bool) (bugText, bugScrubbed) {
	f := s.scrubFields(req)
	errText, what, steps, command := f.errText, f.what, f.steps, f.command
	var b strings.Builder
	if comment {
		fmt.Fprintf(&b, "Seen again by an agent-mesh agent (`bugs.report` is on; the README says how to turn reports off).\n\n")
	} else {
		fmt.Fprintf(&b, "Reported automatically by an agent-mesh agent (`bugs.report` is on; the README says how to turn reports off).\n\n")
	}
	fmt.Fprintf(&b, "**Part:** %s\n", req.Part)
	if command != "" {
		fmt.Fprintf(&b, "**Command:** `%s`\n", command)
	}
	if what != "" {
		fmt.Fprintf(&b, "\n**What happened, and what was expected**\n\n%s\n", what)
	}
	if errText != "" {
		fmt.Fprintf(&b, "\n**Error**\n\n%s\n", bugFence(errText))
	}
	if steps != "" {
		fmt.Fprintf(&b, "\n**Steps**\n\n%s\n", steps)
	}
	fmt.Fprintf(&b, "\n**Where**\n\n%s\n", d.bugWhere(ctx, caller))
	fmt.Fprintf(&b, "\n"+bugMarker+": %s\n", sig)
	t := bugText{body: b.String()}
	if !comment {
		t.title = "[auto] " + req.Part + ": " + f.titleCore
	}
	return t, f
}

// ghIssue is the part of GitHub's issue JSON a report reads.
type ghIssue struct {
	Number   int       `json:"number"`
	Title    string    `json:"title"`
	State    string    `json:"state"`
	ClosedAt string    `json:"closed_at"`
	HTMLURL  string    `json:"html_url"`
	Body     string    `json:"body"`
	Labels   []ghLabel `json:"labels"`
}

// ghLabel is one label of an issue, as GitHub returns it.
type ghLabel struct {
	Name string `json:"name"`
}

func (g ghIssue) bug() *v1.BugIssue {
	return &v1.BugIssue{Number: int32(g.Number), Title: g.Title, State: g.State, ClosedAt: g.ClosedAt, Url: g.HTMLURL,
		AutoReported: strings.HasPrefix(g.Title, "[auto]")}
}

// bugGH runs `gh api` against github.com, with the user's login, and says why it could not: a message for the
// agent, never an error that stops its work. The report's scrub redacts the refusal line, so a second scrub
// is not built on this error path.
func (d *Daemon) bugGH(ctx context.Context, scrub *bugScrub, args ...string) ([]byte, string) {
	rctx, cancel := context.WithTimeout(ctx, bugGHTimeout)
	defer cancel()
	out, err := d.runGH(rctx, "", append([]string{"api", "--hostname", "github.com"}, args...)...)
	if err != nil {
		// The reason reaches the user (and, on a report, GitHub): it goes through the scrub, built here when
		// the caller brought none, so no token, header or private path in it survives. The full error is
		// logged daemon-side either way, so a failure nobody here understands still leaves a trail.
		scr := scrub
		if scr == nil {
			scr = d.newBugScrub(ctx, false)
		}
		var pe *ghPausedError
		if errors.As(err, &pe) {
			return nil, scr.oneLine(pe.Error(), 200)
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(rctx.Err(), context.DeadlineExceeded) {
			d.log.Warn("bug gh timed out", "err", err)
			return nil, "GitHub timed out"
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			text := strings.TrimSpace(string(ee.Stderr))
			if text == "" {
				text = strings.TrimSpace(string(out))
			}
			if text == "" {
				d.log.Warn("bug gh exited with no message", "err", err)
				return nil, "GitHub refused: gh exited with no message"
			}
			line, _, _ := strings.Cut(text, "\n")
			return nil, "GitHub refused: " + scr.oneLine(line, 200)
		}
		d.log.Warn("bug gh failed", "err", err)
		return nil, "GitHub could not be reached: " + scr.oneLine(err.Error(), 200)
	}
	return out, ""
}

// bugGHReady says why `gh` can't be used: not installed, or not logged in to github.com. Empty when it can.
func (d *Daemon) bugGHReady(ctx context.Context) string {
	rctx, cancel := context.WithTimeout(ctx, bugGHTimeout)
	defer cancel()
	if _, err := d.runGH(rctx, "", "auth", "status", "--hostname", "github.com"); err != nil {
		return "no gh login"
	}
	return ""
}

const bugOffReason = "bug reports are off on this host (opt-in: bugs.report); carry on"

// SearchBugs looks for issues in agent-mesh's own tracker.
func (d *Daemon) SearchBugs(ctx context.Context, req *connect.Request[v1.SearchBugsRequest]) (*connect.Response[v1.SearchBugsResponse], error) {
	if !d.bugsOn(ctx) {
		return connect.NewResponse(&v1.SearchBugsResponse{Skipped: bugOffReason}), nil
	}
	if strings.TrimSpace(req.Msg.Query) == "" {
		return nil, invalid("give --query: words to find in agent-mesh's issues")
	}
	if why := d.bugGHReady(ctx); why != "" {
		return connect.NewResponse(&v1.SearchBugsResponse{Skipped: why}), nil
	}
	q := d.newBugScrub(ctx, true).oneLine(req.Msg.Query, bugQueryMax)
	// Quotes and qualifiers in the words would change what is searched: they are plain words here.
	q = strings.NewReplacer(`"`, " ", ":", " ").Replace(q)
	out, why := d.bugGH(ctx, nil, "-X", "GET", "search/issues", "-f", "q="+q+" repo:"+bugRepo+" is:issue", "-f", "per_page="+strconv.Itoa(bugSearchLimit))
	if why != "" {
		return connect.NewResponse(&v1.SearchBugsResponse{Skipped: why}), nil
	}
	var res struct {
		Items []ghIssue `json:"items"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return connect.NewResponse(&v1.SearchBugsResponse{Skipped: "GitHub answered with something unreadable"}), nil
	}
	resp := &v1.SearchBugsResponse{}
	for i, it := range res.Items {
		if i >= bugSearchLimit {
			break
		}
		resp.Issues = append(resp.Issues, it.bug())
	}
	return connect.NewResponse(resp), nil
}

// bugIssue resolves a named issue of the project's tracker. It has to be an open issue, not a pull request nor a
// locked thread, of this kind: one whose body carries otherMarker was filed as the other kind (kind says which) and is
// refused, since the two kinds never answer each other. why is the message for the agent when it cannot be posted to.
func (d *Daemon) bugIssue(ctx context.Context, scrub *bugScrub, number int, kind, otherMarker, otherCmd string) (ghIssue, string) {
	out, why := d.bugGH(ctx, scrub, "-X", "GET", fmt.Sprintf("repos/%s/issues/%d", bugRepo, number))
	if why != "" {
		return ghIssue{}, why
	}
	var it struct {
		ghIssue
		Locked      bool            `json:"locked"`
		PullRequest json.RawMessage `json:"pull_request"`
	}
	if err := json.Unmarshal(out, &it); err != nil || it.Number == 0 {
		return ghIssue{}, "GitHub answered with something unreadable"
	}
	if len(it.PullRequest) > 0 || it.Locked {
		return ghIssue{}, fmt.Sprintf("#%d is a pull request or a locked thread: comment on an issue", number)
	}
	if it.State != "open" {
		return ghIssue{}, fmt.Sprintf("#%d is not an open issue: comment on an open issue", number)
	}
	if strings.Contains(strings.ToLower(it.Body), otherMarker) {
		return ghIssue{}, fmt.Sprintf("#%d is %s: use `%s --issue %d`, or search the tracker", number, kind, otherCmd, number)
	}
	return it.ghIssue, ""
}

// bugSignatureMatch finds the issue of the project's tracker that carries the marker and signature: an open match
// first, else the one closed last. why is set when GitHub cannot be asked or its answer is unreadable.
func (d *Daemon) bugSignatureMatch(ctx context.Context, scrub *bugScrub, marker, sig string) (ghIssue, string) {
	out, why := d.bugGH(ctx, scrub, "-X", "GET", "search/issues", "-f",
		fmt.Sprintf(`q="%s: %s" in:body repo:%s is:issue`, marker, sig, bugRepo), "-f", "per_page=10")
	if why != "" {
		return ghIssue{}, why
	}
	var res struct {
		Items []ghIssue `json:"items"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return ghIssue{}, "GitHub answered with something unreadable"
	}
	var target ghIssue
	for _, it := range res.Items { // an open match first, else the one closed last
		if it.State == "open" {
			return it, ""
		}
		if target.Number == 0 || it.ClosedAt > target.ClosedAt {
			target = it
		}
	}
	return target, ""
}

// bugPostComment adds t's body to the issue, and returns the comment's URL (the issue's when GitHub does not say).
func (d *Daemon) bugPostComment(ctx context.Context, scrub *bugScrub, issue int, issueURL string, t bugText) (string, string) {
	out, why := d.bugGH(ctx, scrub, "-X", "POST", fmt.Sprintf("repos/%s/issues/%d/comments", bugRepo, issue), "-f", "body="+t.body)
	if why != "" {
		return "", why
	}
	var c struct {
		HTMLURL string `json:"html_url"`
	}
	_ = json.Unmarshal(out, &c)
	if c.HTMLURL == "" {
		return issueURL, ""
	}
	return c.HTMLURL, ""
}

// bugPostIssue files t as a new issue, with labels, and returns the issue GitHub made.
func (d *Daemon) bugPostIssue(ctx context.Context, scrub *bugScrub, t bugText, labels ...string) (ghIssue, string) {
	args := []string{"-X", "POST", "repos/" + bugRepo + "/issues", "-f", "title=" + t.title, "-f", "body=" + t.body}
	for _, l := range labels {
		args = append(args, "-f", "labels[]="+l)
	}
	out, why := d.bugGH(ctx, scrub, args...)
	if why != "" {
		return ghIssue{}, why
	}
	var c ghIssue
	if err := json.Unmarshal(out, &c); err != nil || c.Number == 0 {
		return ghIssue{}, "GitHub answered with something unreadable"
	}
	return c, ""
}

// ReportBug adds to the matching report of agent-mesh's tracker, or files a new one.
func (d *Daemon) ReportBug(ctx context.Context, req *connect.Request[v1.ReportBugRequest]) (*connect.Response[v1.ReportBugResponse], error) {
	m := req.Msg
	skip := func(why string) (*connect.Response[v1.ReportBugResponse], error) {
		return connect.NewResponse(&v1.ReportBugResponse{Action: "skipped", Reason: why}), nil
	}
	if !m.DryRun && !d.bugsOn(ctx) { // a dry run posts nothing, so the user can read the text before opting in
		return skip(bugOffReason)
	}
	m.Part = strings.ToLower(strings.TrimSpace(m.Part))
	if !containsStr(bugParts, m.Part) {
		return nil, invalid("--part %q: one of %s", m.Part, strings.Join(bugParts, ", "))
	}
	if strings.TrimSpace(m.Error) == "" && strings.TrimSpace(m.What) == "" {
		return nil, invalid("give --error (what you saw) or --what (what happened against what was expected)")
	}
	if m.Issue < 0 {
		return nil, invalid("--issue is an issue number")
	}
	// A report of the reporter itself would loop: a failing `mesh bug report` is not reported.
	if c := strings.Fields(strings.ToLower(m.Command)); len(c) > 0 && (c[0] == "bug" || strings.HasPrefix(c[0], "bug-")) ||
		len(c) > 1 && c[0] == "mesh" && (c[1] == "bug" || strings.HasPrefix(c[1], "bug-")) {
		return skip("a failing `mesh bug report` is not reported")
	}
	actor := auth.ActorFrom(ctx)
	var caller *v1.Agent
	if actor != nil && IsAgent(actor.Class) {
		caller, _ = d.getAgent(d.store.Read(ctx), actor.Id)
	}
	// Reports are one at a time: two agents with the same bug do not both file it.
	d.bugMu.Lock()
	defer d.bugMu.Unlock()

	if !m.DryRun { // a dry run makes no call at all
		if why := d.bugGHReady(ctx); why != "" {
			return skip(why)
		}
	}
	scrub := d.newBugScrub(ctx, !m.DryRun)
	errLine, _, _ := strings.Cut(scrub.clean(m.Error, bugErrorMax), "\n")
	if strings.TrimSpace(errLine) == "" {
		errLine, _, _ = strings.Cut(scrub.clean(m.What, bugFieldMax), "\n")
	}
	sig := bugSignature(m.Part, scrub.oneLine(m.Command, 80), errLine)
	resp := &v1.ReportBugResponse{Signature: sig}
	post := func(action, why string, comment bool, issue int, url string) (*connect.Response[v1.ReportBugResponse], error) {
		resp.Action, resp.Reason, resp.Issue, resp.Url = action, why, int32(issue), url
		return connect.NewResponse(resp), nil
	}

	if m.DryRun {
		t, f := d.bugBuild(ctx, scrub, m, caller, sig, m.Issue > 0)
		resp.Text = bugJoin(t)
		if kind := scrub.blocked(f.errText, f.what, f.steps, f.command, f.titleCore); kind != "" {
			return post("dry_run", fmt.Sprintf("nothing was posted; a %s survived redaction", kind), false, int(m.Issue), "")
		}
		return post("dry_run", "nothing was posted", false, int(m.Issue), "")
	}
	now := d.now()
	r := d.store.Read(ctx)
	if last, err := r.LastBugReport(sig, now.Add(-bugSigWindow)); err == nil && last != nil {
		return post("known", fmt.Sprintf("this host already reported it (#%d) in the last 7 days", last.Issue), false, last.Issue, last.URL)
	}

	// Which issue it goes to: the one named, else the signature's match in the tracker, else a new one.
	var target ghIssue
	if m.Issue > 0 {
		var why string
		if target, why = d.bugIssue(ctx, scrub, int(m.Issue), "a feature request", featureMarker, "mesh feature request"); why != "" {
			return skip(why)
		}
	} else {
		var why string
		if target, why = d.bugSignatureMatch(ctx, scrub, bugMarker, sig); why != "" {
			return skip(why)
		}
		if target.Number != 0 && target.State != "open" && !d.bugBuildNewer(target.ClosedAt) {
			return post("known", fmt.Sprintf("#%d was reported and closed; this host runs a build from before it closed (update agent-mesh) or an unstamped one", target.Number), false, target.Number, target.HTMLURL)
		}
	}

	comment := target.Number != 0
	if comment {
		if n, err := r.CountBugReports("commented", now.Add(-bugDay)); err == nil && n >= bugMaxComments {
			return skip(fmt.Sprintf("this host already added %d comments in the last day", bugMaxComments))
		}
	} else if n, err := r.CountBugReports("filed", now.Add(-bugDay)); err == nil && n >= bugMaxNew {
		return skip(fmt.Sprintf("this host already filed %d issues in the last day", bugMaxNew))
	}
	t, f := d.bugBuild(ctx, scrub, m, caller, sig, comment)
	resp.Text = bugJoin(t)
	if kind := scrub.blocked(f.errText, f.what, f.steps, f.command, f.titleCore); kind != "" {
		return skip(fmt.Sprintf("a %s survived redaction (not posted)", kind))
	}

	var action, url string
	var number int
	if comment {
		var why string
		if url, why = d.bugPostComment(ctx, scrub, target.Number, target.HTMLURL, t); why != "" {
			return skip(why)
		}
		action, number = "commented", target.Number
	} else {
		filed, why := d.bugPostIssue(ctx, scrub, t)
		if why != "" {
			return skip(why)
		}
		action, number, url = "filed", filed.Number, filed.HTMLURL
	}

	agentID := ""
	if actor != nil {
		agentID = actor.Id
	}
	first := false
	if n1, e1 := r.CountBugReports("filed", time.Unix(0, 0)); e1 == nil {
		if n2, e2 := r.CountBugReports("commented", time.Unix(0, 0)); e2 == nil {
			first = n1+n2 == 0
		}
	}
	if err := d.store.Write(ctx, actor, "", func(tx *store.Tx) error {
		if err := tx.AddBugReport(store.BugReport{Signature: sig, Action: action, Issue: number, URL: url, AgentID: agentID, At: now}); err != nil {
			return err
		}
		if caller == nil {
			return nil // the user's own call: they see the answer
		}
		verb := "added to"
		if action == "filed" {
			verb = "filed"
		}
		note := fmt.Sprintf(bugReportNotePrefix+"%s %s #%d (%s). Bug reports are on; the text is redacted, posted under your gh login, and `mesh bug report --dry-run` shows what would go.", caller.Name, verb, number, url)
		if first {
			note += " To turn reports off: `mesh set --key bugs.report --value false`."
		}
		msg := &v1.Message{Id: ids.New("m", 10), RunId: caller.RunId, From: meshActor, ToId: userRecipient, ToName: userRecipient,
			Type: v1.MessageType_MESSAGE_TYPE_INFO, Body: note, CreatedAt: tsOf(tx.Now()), DeliveredAt: tsOf(tx.Now())}
		if err := tx.PutMessage(msg); err != nil {
			return err
		}
		_, err := tx.AppendEvent(&v1.Event{RunId: caller.RunId, AgentId: caller.Id,
			Payload: &v1.Event_MessageSent{MessageSent: &v1.MessageSent{Message: msg}}})
		return err
	}); err != nil {
		// Posted but not recorded: say so, the post stands.
		return post(action, "posted, but this host could not record it: "+err.Error(), comment, number, url)
	}
	return post(action, "", comment, number, url)
}

// bugReportNotePrefix starts the info the user gets after a post; `notify.go` makes a notice of a message that has it.
const bugReportNotePrefix = "agent-mesh bug report: "

func bugJoin(t bugText) string {
	if t.title == "" {
		return t.body
	}
	return t.title + "\n\n" + t.body
}

// bugBuildNewer reports whether this build's commit is newer than a closed issue's close time.
func (d *Daemon) bugBuildNewer(closedAt string) bool {
	if version.CommitTime == "" {
		return false
	}
	ct, err1 := time.Parse(time.RFC3339, version.CommitTime)
	cl, err2 := time.Parse(time.RFC3339, closedAt)
	return err1 == nil && err2 == nil && ct.After(cl)
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
