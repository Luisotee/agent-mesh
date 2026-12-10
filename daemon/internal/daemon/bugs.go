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
// nothing is queued. `bugs.report` is opt-in (off until the user turns it on, the setup agent asks), and DO_NOT_TRACK in the daemon's
// environment turns it off even then.

const (
	bugRepo         = "Luisotee/agent-mesh"
	bugMaxNew       = 15                 // new issues per host per rolling day
	bugMaxComments  = 40                 // comments per host per rolling day
	bugDay          = 24 * time.Hour     // the window of the two limits
	bugSigWindow    = 7 * 24 * time.Hour // one post per signature per host in this time
	bugErrorMax     = 1500               // characters of each agent-written field
	bugFieldMax     = 1000
	bugTitleMax     = 100
	bugQueryMax     = 200
	bugSearchLimit  = 5
	bugGHTimeout    = 20 * time.Second
	bugVersionProbe = 5 * time.Second
)

// bugParts are the parts a report may name.
var bugParts = []string{"daemon", "cli", "protocol", "skill", "desktop", "android", "installer", "relay"}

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
}

// bugScrub hides what is the host's own in a text that is going to a public tracker.
type bugScrub struct{ pairs []bugReplace }

var (
	bugEmailRE   = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+`)
	bugIPv4RE    = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	bugIPv6RE    = regexp.MustCompile(`(?i)\b(?:[0-9a-f]{1,4}:){3,7}[0-9a-f]{1,4}\b|\bfe80::[0-9a-f:%\w]*`)
	bugURLRE     = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s)>\]"'` + "`" + `]+`)
	bugWinPathRE = regexp.MustCompile(`\b[A-Za-z]:\\[^\s"'` + "`" + `]+`)
	// A path goes on through a placeholder (`~/.claude/projects/-home-[user]-acme`): the names were replaced first.
	bugTildeRE   = regexp.MustCompile(`~/[\w.@+%/\[\]-]+`)
	bugAbsPathRE = regexp.MustCompile("(^|[\\s\"'`(=,\\[])(/[\\w.@+%\\[\\]-]+(?:/[\\w.@+%\\[\\]-]+)+)")
	bugMentionRE = regexp.MustCompile(`@([A-Za-z0-9_-])`)
	bugNumRE     = regexp.MustCompile(`[0-9]+`)
	bugHexRE     = regexp.MustCompile(`\b[0-9a-f]{8,}\b`)
	bugQuotedRE  = regexp.MustCompile(`"[^"\n]*"|'[^'\n]*'`)
	bugSpaceRE   = regexp.MustCompile(`\s+`)
	bugMarkerRE  = regexp.MustCompile(`(?i)mesh-bug-signature`)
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

// bugPathChar is a character a path's folder name goes on with.
func bugPathChar(r rune) bool {
	return r == '_' || r == '@' || r == '+' || r == '%' || r == '-' || unicode.IsLetter(r) || unicode.IsDigit(r)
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

// newBugScrub collects this host's own names: its home, user, host name, state folder, the repos folders and the
// repos and agents it knows, the run ids.
func (d *Daemon) newBugScrub(ctx context.Context, fetchLogin bool) *bugScrub {
	s := &bugScrub{}
	path := func(p, to string) {
		p = filepath.Clean(strings.TrimSpace(p))
		if len(p) > 1 && p != "." {
			s.pairs = append(s.pairs, bugReplace{from: p, to: to})
		}
	}
	name := func(n, to string) {
		n = strings.TrimSpace(n)
		if len(n) < 4 {
			return
		}
		switch strings.ToLower(n) {
		case "agent-mesh", "mesh", "meshd", "claude", "agy", "opencode", "copilot", "root", "worker", "reviewer", "asker":
			return // the project's own words
		}
		s.pairs = append(s.pairs, bugReplace{from: n, to: to, word: regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(n) + `\b`)})
	}
	// The user's own names (login, host, gh account) go even when short, case-sensitively as whole words: a user `ana`
	// is not in `banana`. A project's or an agent's name needs four characters.
	ident := func(n, to string) {
		n = strings.TrimSpace(n)
		switch {
		case len(n) >= 4:
			name(n, to)
		case len(n) >= 2:
			s.pairs = append(s.pairs, bugReplace{from: n, to: to, word: regexp.MustCompile(`\b` + regexp.QuoteMeta(n) + `\b`)})
		}
	}
	home := d.userHome()
	if d.paths.Dir != "" {
		path(d.paths.Dir, "[state]")
	}
	r := d.store.Read(ctx)
	if dirs, err := d.Setting(r, "repos.dir"); err == nil {
		if list, ok := dirs.([]any); ok {
			for _, e := range list {
				if str, ok := e.(string); ok {
					dir := expandHome(str)
					path(dir, "[repos]")
					if ents, err := os.ReadDir(dir); err == nil {
						for i, e := range ents {
							if i >= 300 {
								break
							}
							if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
								name(e.Name(), "[repo]")
							}
						}
					}
				}
			}
		}
	}
	if agents, err := r.AllAgents(); err == nil {
		for _, a := range agents {
			path(a.Repo, "[repo]")
			path(a.Worktree, "[repo]")
			name(filepath.Base(a.Repo), "[repo]")
			name(a.Name, "[agent]")
			name(a.RunId, "[run]")
		}
	}
	if home != "" {
		path(home, "~")
	}
	if host, err := os.Hostname(); err == nil {
		ident(host, "[host]")
	}
	if u := os.Getenv("USER"); u != "" {
		ident(u, "[user]")
	}
	if home != "" {
		ident(filepath.Base(home), "[user]")
	}
	if login := d.bugLogin(ctx, fetchLogin); login != "" {
		ident(login, "[user]")
	}
	// Longest first, so a folder wins over the home that holds it.
	sort.SliceStable(s.pairs, func(i, j int) bool { return len(s.pairs[i].from) > len(s.pairs[j].from) })
	return s
}

// clean redacts text and cuts it to max characters. Order: likely secrets, the host's own names, then patterns
// (addresses, URLs, paths), then what could ping someone or hide text in the Markdown. Placeholders are in square
// brackets: GitHub drops an unknown `<tag>`.
func (s *bugScrub) clean(text string, max int) string {
	text = strings.ToValidUTF8(text, "")
	text = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || r == 0x200b || r == 0x202e || r == 0xfeff {
			return -1
		}
		return r
	}, text)
	text = strings.ReplaceAll(text, "\r", "")
	// A secret first: its span is cut out by position, before any other replacement moves the text.
	found := findSecrets(text)
	for i := len(found) - 1; i >= 0; i-- {
		text = text[:found[i].start] + "[secret]" + text[found[i].end:]
	}
	for _, p := range s.pairs {
		if p.word != nil {
			text = p.word.ReplaceAllLiteralString(text, p.to)
		} else {
			text = bugReplacePath(text, p.from, p.to)
		}
	}
	text = bugURLRE.ReplaceAllStringFunc(text, func(u string) string {
		if strings.HasPrefix(strings.ToLower(u), "https://github.com/luisotee/agent-mesh") {
			return u
		}
		return "[url]"
	})
	text = bugEmailRE.ReplaceAllString(text, "[email]")
	text = bugIPv4RE.ReplaceAllString(text, "[ip]")
	text = bugIPv6RE.ReplaceAllString(text, "[ip]")
	text = bugWinPathRE.ReplaceAllString(text, "[path]")
	text = bugTildeRE.ReplaceAllStringFunc(text, func(p string) string {
		if bugKeepPath(strings.TrimRight(p, ".,:;)]")) {
			return p
		}
		return "~/[path]"
	})
	text = bugAbsPathRE.ReplaceAllStringFunc(text, func(m string) string {
		lead := ""
		if m != "" && m[0] != '/' {
			lead, m = m[:1], m[1:]
		}
		if bugKeepPath(m) {
			return lead + m
		}
		return lead + "[path]"
	})
	text = bugMarkerRE.ReplaceAllString(text, "[marker]") // the dedupe line is the daemon's alone
	text = strings.ReplaceAll(text, "<", "&lt;")
	text = bugMentionRE.ReplaceAllString(text, "@\u200b$1")
	text = strings.TrimSpace(text)
	if r := []rune(text); len(r) > max {
		text = string(r[:max]) + "…"
	}
	return text
}

// oneLine is a redacted text on one line, cut to max characters.
func (s *bugScrub) oneLine(text string, max int) string {
	return bugSpaceRE.ReplaceAllString(s.clean(text, max*2), " ")
}

// ── the report ──

// bugSignature identifies a bug across hosts and agents: the part, the command and the first line of the redacted
// error, lower-cased with numbers, long hex strings and quoted text folded. Twelve hex characters.
func bugSignature(part, command, errLine string) string {
	norm := func(s string) string {
		s = strings.ToLower(s)
		s = bugQuotedRE.ReplaceAllString(s, "Q")
		s = bugHexRE.ReplaceAllString(s, "N")
		s = bugNumRE.ReplaceAllString(s, "N")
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

// bugBuild builds the report's text from the request's redacted fields.
func (d *Daemon) bugBuild(ctx context.Context, s *bugScrub, req *v1.ReportBugRequest, caller *v1.Agent, sig string, comment bool) bugText {
	errText := s.clean(req.Error, bugErrorMax)
	what := s.clean(req.What, bugFieldMax)
	steps := s.clean(req.Steps, bugFieldMax)
	command := strings.ReplaceAll(s.oneLine(req.Command, 80), "`", "")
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
	fmt.Fprintf(&b, "\nmesh-bug-signature: %s\n", sig)
	t := bugText{body: b.String()}
	if !comment {
		first := errText
		if first == "" {
			first = what
		}
		first, _, _ = strings.Cut(first, "\n")
		t.title = "[auto] " + req.Part + ": " + s.oneLine(first, bugTitleMax)
	}
	return t
}

// ghIssue is the part of GitHub's issue JSON a report reads.
type ghIssue struct {
	Number   int    `json:"number"`
	Title    string `json:"title"`
	State    string `json:"state"`
	ClosedAt string `json:"closed_at"`
	HTMLURL  string `json:"html_url"`
}

func (g ghIssue) bug() *v1.BugIssue {
	return &v1.BugIssue{Number: int32(g.Number), Title: g.Title, State: g.State, ClosedAt: g.ClosedAt, Url: g.HTMLURL,
		AutoReported: strings.HasPrefix(g.Title, "[auto]")}
}

// bugGH runs `gh api` against github.com, with the user's login, and says why it could not: a message for the
// agent, never an error that stops its work.
func (d *Daemon) bugGH(ctx context.Context, args ...string) ([]byte, string) {
	rctx, cancel := context.WithTimeout(ctx, bugGHTimeout)
	defer cancel()
	out, err := d.runGH(rctx, "", append([]string{"api", "--hostname", "github.com"}, args...)...)
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			line, _, _ := strings.Cut(strings.TrimSpace(string(ee.Stderr)), "\n")
			return nil, "GitHub refused: " + d.newBugScrub(ctx, true).oneLine(line, 200)
		}
		return nil, "GitHub could not be reached"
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
	out, why := d.bugGH(ctx, "-X", "GET", "search/issues", "-f", "q="+q+" repo:"+bugRepo+" is:issue", "-f", "per_page="+strconv.Itoa(bugSearchLimit))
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
		t := d.bugBuild(ctx, scrub, m, caller, sig, m.Issue > 0)
		resp.Text = bugJoin(t)
		return post("dry_run", "nothing was posted", false, int(m.Issue), "")
	}
	now := d.now()
	r := d.store.Read(ctx)
	if last, err := r.LastBugReport(sig, now.Add(-bugSigWindow)); err == nil && last != nil {
		return post("known", fmt.Sprintf("this host already reported it (#%d) in the last 7 days", last.Issue), false, last.Issue, last.URL)
	}

	// Which issue it goes to: the one named, else the signature's match in the tracker, else a new one.
	target := ghIssue{Number: int(m.Issue)}
	if target.Number != 0 {
		out, why := d.bugGH(ctx, "-X", "GET", fmt.Sprintf("repos/%s/issues/%d", bugRepo, target.Number))
		if why != "" {
			return skip(why)
		}
		var it struct {
			ghIssue
			Locked      bool            `json:"locked"`
			PullRequest json.RawMessage `json:"pull_request"`
		}
		if err := json.Unmarshal(out, &it); err != nil || it.Number == 0 {
			return skip("GitHub answered with something unreadable")
		}
		if len(it.PullRequest) > 0 || it.Locked {
			return skip(fmt.Sprintf("#%d is a pull request or a locked thread: comment on an issue", target.Number))
		}
		if it.State != "open" {
			return skip(fmt.Sprintf("#%d is not an open issue: comment on an open issue", target.Number))
		}
		target = it.ghIssue
	} else {
		out, why := d.bugGH(ctx, "-X", "GET", "search/issues", "-f",
			fmt.Sprintf(`q="mesh-bug-signature: %s" in:body repo:%s is:issue`, sig, bugRepo), "-f", "per_page=10")
		if why != "" {
			return skip(why)
		}
		var res struct {
			Items []ghIssue `json:"items"`
		}
		if err := json.Unmarshal(out, &res); err != nil {
			return skip("GitHub answered with something unreadable")
		}
		for _, it := range res.Items { // an open match first, else the one closed last
			if it.State == "open" {
				target = it
				break
			}
			if target.Number == 0 || it.ClosedAt > target.ClosedAt {
				target = it
			}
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
	t := d.bugBuild(ctx, scrub, m, caller, sig, comment)
	resp.Text = bugJoin(t)

	var action, url string
	var number int
	if comment {
		out, why := d.bugGH(ctx, "-X", "POST", fmt.Sprintf("repos/%s/issues/%d/comments", bugRepo, target.Number), "-f", "body="+t.body)
		if why != "" {
			return skip(why)
		}
		var c struct {
			HTMLURL string `json:"html_url"`
		}
		_ = json.Unmarshal(out, &c)
		action, number, url = "commented", target.Number, c.HTMLURL
		if url == "" {
			url = target.HTMLURL
		}
	} else {
		out, why := d.bugGH(ctx, "-X", "POST", "repos/"+bugRepo+"/issues", "-f", "title="+t.title, "-f", "body="+t.body)
		if why != "" {
			return skip(why)
		}
		var c ghIssue
		if err := json.Unmarshal(out, &c); err != nil || c.Number == 0 {
			return skip("GitHub answered with something unreadable")
		}
		action, number, url = "filed", c.Number, c.HTMLURL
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
