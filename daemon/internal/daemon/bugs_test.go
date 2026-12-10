package daemon_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"
	"github.com/Luisotee/agent-mesh/daemon/internal/version"
)

// fakeGitHub answers the daemon's `gh` calls: issues kept in memory, and what was posted.
type fakeGitHub struct {
	mu       sync.Mutex
	loggedIn bool
	login    string // the account `gh api user` names
	lag      bool   // the search index has not caught up: signature searches find nothing
	issues   []*fakeIssue
	calls    []string
	posts    []string // "issue: <title>" and "comment #n"
}

type fakeIssue struct {
	number         int
	title, body    string
	state, closeAt string
	pr, locked     bool
}

func newFakeGitHub() *fakeGitHub { return &fakeGitHub{loggedIn: true, login: "octocat"} }

func (g *fakeGitHub) tweak(c *daemon.AgentConfig) {
	c.Usage = &daemon.UsageOps{DisableClaudeNetwork: true, RunGH: g.run}
}

func (g *fakeGitHub) run(_ context.Context, _ string, args ...string) ([]byte, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, strings.Join(args, " "))
	if len(args) > 0 && args[0] == "auth" {
		if !g.loggedIn {
			return nil, fmt.Errorf("not logged in")
		}
		return []byte("ok"), nil
	}
	field := func(name string) string {
		for i, a := range args {
			if a == "-f" && i+1 < len(args) && strings.HasPrefix(args[i+1], name+"=") {
				return strings.TrimPrefix(args[i+1], name+"=")
			}
		}
		return ""
	}
	has := func(s string) bool {
		for _, a := range args {
			if a == s {
				return true
			}
		}
		return false
	}
	var path string
	for _, a := range args {
		if strings.HasPrefix(a, "repos/") || a == "search/issues" || a == "user" {
			path = a
		}
	}
	out := func(v any) ([]byte, error) { return json.Marshal(v) }
	switch {
	case path == "user":
		return []byte(g.login + "\n"), nil
	case path == "search/issues":
		q := field("q")
		var items []map[string]any
		for _, i := range g.issues {
			if strings.Contains(q, "mesh-bug-signature:") {
				if g.lag {
					continue
				}
				sig := q[strings.Index(q, "mesh-bug-signature: ")+len("mesh-bug-signature: "):]
				sig = sig[:strings.Index(sig, `"`)]
				if !strings.Contains(i.body, "mesh-bug-signature: "+sig) {
					continue
				}
			}
			items = append(items, map[string]any{"number": i.number, "title": i.title, "state": i.state, "closed_at": i.closeAt,
				"html_url": fmt.Sprintf("https://github.com/Luisotee/agent-mesh/issues/%d", i.number)})
		}
		return out(map[string]any{"items": items})
	case strings.HasPrefix(path, "repos/Luisotee/agent-mesh/issues/") && !strings.HasSuffix(path, "/comments") && !has("POST"):
		var n int
		fmt.Sscanf(path, "repos/Luisotee/agent-mesh/issues/%d", &n)
		for _, i := range g.issues {
			if i.number == n {
				m := map[string]any{"number": i.number, "title": i.title, "state": i.state, "closed_at": i.closeAt, "locked": i.locked,
					"html_url": fmt.Sprintf("https://github.com/Luisotee/agent-mesh/issues/%d", i.number)}
				if i.pr {
					m["pull_request"] = map[string]any{}
				}
				return out(m)
			}
		}
		return nil, &exec.ExitError{Stderr: []byte("Not Found")}
	case path == "repos/Luisotee/agent-mesh/issues" && has("POST"):
		n := 100 + len(g.issues)
		g.issues = append(g.issues, &fakeIssue{number: n, title: field("title"), body: field("body"), state: "open"})
		g.posts = append(g.posts, "issue: "+field("title"))
		return out(map[string]any{"number": n, "html_url": fmt.Sprintf("https://github.com/Luisotee/agent-mesh/issues/%d", n)})
	case strings.HasSuffix(path, "/comments") && has("POST"):
		var n int
		fmt.Sscanf(path, "repos/Luisotee/agent-mesh/issues/%d/comments", &n)
		for _, i := range g.issues {
			if i.number == n {
				i.body += "\n---\n" + field("body")
			}
		}
		g.posts = append(g.posts, fmt.Sprintf("comment #%d", n))
		return out(map[string]any{"html_url": fmt.Sprintf("https://github.com/Luisotee/agent-mesh/issues/%d#c1", n)})
	}
	return nil, fmt.Errorf("fake gh: unexpected %v", args)
}

func (g *fakeGitHub) snapshot() (calls, posts []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.calls...), append([]string(nil), g.posts...)
}

func (g *fakeGitHub) seed(number int, title, body, state, closedAt string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.issues = append(g.issues, &fakeIssue{number: number, title: title, body: body, state: state, closeAt: closedAt})
}

type bugWorld struct {
	*reopenWorld
	gh    *fakeGitHub
	lead  *v1.Agent
	agent agentmeshv1connect.MeshServiceClient
	run   *v1.Run
}

func startBugs(t *testing.T) *bugWorld {
	t.Helper()
	gh := newFakeGitHub()
	w := startReopen(t, gh.tweak)
	run := startRun(t, w.device.Mesh, "")
	lead, asLead := w.root(t, run.Id)
	bw := &bugWorld{reopenWorld: w, gh: gh, lead: lead, agent: asLead, run: run}
	bw.set(t, "bugs.report", true) // opt-in: the tests describe the on path
	return bw
}

func (w *bugWorld) report(t *testing.T, req *v1.ReportBugRequest) *v1.ReportBugResponse {
	t.Helper()
	if req.Part == "" {
		req.Part = "daemon"
	}
	res, err := w.agent.ReportBug(context.Background(), connect.NewRequest(req))
	if err != nil {
		t.Fatalf("ReportBug: %v", err)
	}
	return res.Msg
}

// userNotes are the messages meshd told the user in the run.
func (w *bugWorld) userNotes(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, e := range w.events(t, w.run.Id) {
		if m := e.GetMessageSent(); m != nil && m.Message.ToId == "user" && strings.Contains(m.Message.Body, "agent-mesh bug report") {
			out = append(out, m.Message.Body)
		}
	}
	return out
}

func TestABugReportIsRedactedFiledAndToldToTheUser(t *testing.T) {
	t.Parallel()
	w := startBugs(t)
	secret := "ghp_" + strings.Repeat("a1B2c3D4e5", 4)
	res := w.report(t, &v1.ReportBugRequest{
		Command: "mesh send parent",
		Error: "open " + w.home + "/notes/todo.txt: no such file\nrepo " + w.lead.Repo + " by " + w.lead.Name +
			" token " + secret + " mail me@example.com from 10.1.2.3 see https://evil.example/x?a=1 cc @someone <script>x</script>",
		What:  "send failed\r\nexpected: delivered",
		Steps: "1. run it",
	})
	if res.Action != "filed" || res.Issue == 0 || res.Signature == "" {
		t.Fatalf("response = %+v", res)
	}
	if got := w.gh.issues[0]; !strings.HasPrefix(got.title, "[auto] daemon: ") {
		t.Errorf("title = %q", got.title)
	}
	body := w.gh.issues[0].body + w.gh.issues[0].title
	for _, leak := range []string{w.home, w.lead.Repo, secret, "me@example.com", "10.1.2.3", "evil.example", "@someone", "<script>"} {
		if strings.Contains(body, leak) {
			t.Errorf("the issue leaks %q:\n%s", leak, body)
		}
	}
	for _, want := range []string{"mesh-bug-signature: " + res.Signature, "**Part:** daemon", "&lt;secret>", "&lt;email>", "&lt;ip>", "&lt;url>", "agent-mesh: "} {
		if !strings.Contains(body, want) {
			t.Errorf("the issue lacks %q:\n%s", want, body)
		}
	}
	notes := w.userNotes(t)
	if len(notes) != 1 || !strings.Contains(notes[0], "filed") || !strings.Contains(notes[0], "bugs.report") {
		t.Errorf("the user was told %q (want one note naming the opt-out on the first report)", notes)
	}
}

func TestTheSameBugWithOtherNumbersIsKnownToThisHostAndFiledOnce(t *testing.T) {
	t.Parallel()
	w := startBugs(t)
	first := w.report(t, &v1.ReportBugRequest{Command: "mesh send", Error: "send failed for agent a-1234567 after 30 s"})
	if first.Action != "filed" {
		t.Fatalf("first = %+v", first)
	}
	again := w.report(t, &v1.ReportBugRequest{Command: "mesh send", Error: "send failed for agent a-7654321 after 45 s"})
	if again.Action != "known" || again.Issue != first.Issue || again.Signature != first.Signature {
		t.Errorf("again = %+v, want known #%d", again, first.Issue)
	}
	if _, posts := w.gh.snapshot(); len(posts) != 1 {
		t.Errorf("posts = %v, want the one issue", posts)
	}
}

func TestAnOpenMatchOnGitHubGetsACommentAndAClosedOneOnlyWhenTheBuildIsNewer(t *testing.T) {
	t.Parallel()
	w := startBugs(t)
	probe := w.report(t, &v1.ReportBugRequest{Command: "mesh x", Error: "boom one", DryRun: true})
	w.gh.seed(7, "[auto] daemon: boom one", "text\nmesh-bug-signature: "+probe.Signature+"\n", "open", "")
	res := w.report(t, &v1.ReportBugRequest{Command: "mesh x", Error: "boom one"})
	if res.Action != "commented" || res.Issue != 7 {
		t.Fatalf("open match: %+v", res)
	}
	if _, posts := w.gh.snapshot(); len(posts) != 1 || posts[0] != "comment #7" {
		t.Errorf("posts = %v", posts)
	}

	// A closed match: this test build has no commit time, so it can't say it is newer: nothing is posted.
	probe2 := w.report(t, &v1.ReportBugRequest{Command: "mesh y", Error: "boom two", DryRun: true})
	w.gh.seed(8, "[auto] daemon: boom two", "mesh-bug-signature: "+probe2.Signature+"\n", "closed", "2026-01-01T00:00:00Z")
	res = w.report(t, &v1.ReportBugRequest{Command: "mesh y", Error: "boom two"})
	if res.Action != "known" || res.Issue != 8 {
		t.Errorf("closed match: %+v", res)
	}
	if _, posts := w.gh.snapshot(); len(posts) != 1 {
		t.Errorf("a closed issue was posted to: %v", posts)
	}
}

func TestTheLocalRecordBeatsSearchLag(t *testing.T) {
	t.Parallel()
	w := startBugs(t)
	w.gh.lag = true
	a := w.report(t, &v1.ReportBugRequest{Command: "mesh z", Error: "lagging"})
	b := w.report(t, &v1.ReportBugRequest{Command: "mesh z", Error: "lagging"})
	if a.Action != "filed" || b.Action != "known" || b.Issue != a.Issue {
		t.Errorf("a = %+v, b = %+v", a, b)
	}
}

func TestIssueNamedByTheAgentGetsTheComment(t *testing.T) {
	t.Parallel()
	w := startBugs(t)
	w.gh.seed(5, "A human's issue", "plain text", "open", "")
	res := w.report(t, &v1.ReportBugRequest{Command: "mesh q", Error: "same thing here", Issue: 5})
	if res.Action != "commented" || res.Issue != 5 {
		t.Fatalf("res = %+v", res)
	}
	if !strings.Contains(w.gh.issues[0].body, "Seen again") {
		t.Errorf("body = %q", w.gh.issues[0].body)
	}
}

func TestBugReportsAreLimitedPerHost(t *testing.T) {
	t.Parallel()
	w := startBugs(t)
	for i := 0; i < 15; i++ {
		res := w.report(t, &v1.ReportBugRequest{Command: "mesh a", Error: fmt.Sprintf("distinct failure %c here", 'a'+i)})
		if res.Action != "filed" {
			t.Fatalf("issue %d: %+v", i, res)
		}
	}
	res := w.report(t, &v1.ReportBugRequest{Command: "mesh a", Error: "distinct failure z here"})
	if res.Action != "skipped" || !strings.Contains(res.Reason, "15 issues") {
		t.Errorf("the 16th issue: %+v", res)
	}
	w.gh.seed(3, "old", "x", "open", "")
	for i := 0; i < 40; i++ {
		res := w.report(t, &v1.ReportBugRequest{Command: "mesh b", Error: fmt.Sprintf("another failure %c%c", 'a'+i/26, 'a'+i%26), Issue: 3})
		if res.Action != "commented" {
			t.Fatalf("comment %d: %+v", i, res)
		}
	}
	res = w.report(t, &v1.ReportBugRequest{Command: "mesh b", Error: "another failure over", Issue: 3})
	if res.Action != "skipped" || !strings.Contains(res.Reason, "40 comments") {
		t.Errorf("the 41st comment: %+v", res)
	}
}

func TestBugReportsAreOffWithTheSettingAndMakeNoGitHubCall(t *testing.T) {
	t.Parallel()
	w := startBugs(t)
	w.set(t, "bugs.report", false)
	rep := w.report(t, &v1.ReportBugRequest{Command: "mesh a", Error: "boom"})
	srch, err := w.agent.SearchBugs(context.Background(), connect.NewRequest(&v1.SearchBugsRequest{Query: "boom"}))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Action != "skipped" || !strings.Contains(rep.Reason, "bugs.report") || !strings.Contains(srch.Msg.Skipped, "bugs.report") {
		t.Errorf("report = %+v, search = %+v", rep, srch.Msg)
	}
	if calls, _ := w.gh.snapshot(); len(calls) != 0 {
		t.Errorf("gh was called: %v", calls)
	}
}

func TestWithoutAGhLoginNothingIsSentOrQueued(t *testing.T) {
	t.Parallel()
	w := startBugs(t)
	w.gh.loggedIn = false
	rep := w.report(t, &v1.ReportBugRequest{Command: "mesh a", Error: "boom"})
	srch, err := w.agent.SearchBugs(context.Background(), connect.NewRequest(&v1.SearchBugsRequest{Query: "boom"}))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Action != "skipped" || rep.Reason != "no gh login" || srch.Msg.Skipped != "no gh login" {
		t.Errorf("report = %+v, search = %+v", rep, srch.Msg)
	}
	if _, posts := w.gh.snapshot(); len(posts) != 0 {
		t.Errorf("posts = %v", posts)
	}
	if n := w.userNotes(t); len(n) != 0 {
		t.Errorf("the user was told: %v", n)
	}
	w.gh.loggedIn = true
	if res := w.report(t, &v1.ReportBugRequest{Command: "mesh a", Error: "boom"}); res.Action != "filed" {
		t.Errorf("after login: %+v (nothing was queued, so a report is a fresh one)", res)
	}
}

func TestADryRunPostsNothingAndShowsTheText(t *testing.T) {
	t.Parallel()
	w := startBugs(t)
	res := w.report(t, &v1.ReportBugRequest{Command: "mesh a", Error: "boom in " + w.home + "/x", DryRun: true})
	if res.Action != "dry_run" || !strings.Contains(res.Text, "boom in") || strings.Contains(res.Text, w.home) {
		t.Errorf("res = %+v", res)
	}
	if _, posts := w.gh.snapshot(); len(posts) != 0 {
		t.Errorf("posts = %v", posts)
	}
}

func TestFreeModelsAndOtherRolesMayReportToo(t *testing.T) {
	t.Parallel()
	w := startBugs(t)
	res, err := w.agent.SpawnAgent(context.Background(), connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker", Repo: gitRepo(t),
		Slug: "free", Kind: "opencode", Model: "opencode/big-pickle"}))
	if err != nil {
		t.Skipf("no free OpenCode worker in this harness: %v", err)
	}
	a := w.waitState(res.Msg.Agent.Id, v1.AgentState_AGENT_STATE_IDLE)
	out, err := w.as(w.token(t, a.Id)).ReportBug(context.Background(), connect.NewRequest(&v1.ReportBugRequest{Part: "cli", Command: "mesh a", Error: "free boom"}))
	if err != nil || out.Msg.Action != "filed" {
		t.Errorf("free worker: %+v, %v", out, err)
	}
}

func TestTheReporterIsNotReportedAndBadInputIsRefused(t *testing.T) {
	t.Parallel()
	w := startBugs(t)
	res := w.report(t, &v1.ReportBugRequest{Command: "mesh bug report", Error: "boom"})
	if res.Action != "skipped" {
		t.Errorf("a bug command: %+v", res)
	}
	for name, req := range map[string]*v1.ReportBugRequest{
		"no such part": {Part: "kitchen", Error: "x"},
		"empty":        {Part: "daemon"},
	} {
		if _, err := w.agent.ReportBug(context.Background(), connect.NewRequest(req)); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	if _, err := w.agent.SearchBugs(context.Background(), connect.NewRequest(&v1.SearchBugsRequest{})); err == nil {
		t.Error("an empty search: want an error")
	}
	if _, posts := w.gh.snapshot(); len(posts) != 0 {
		t.Errorf("posts = %v", posts)
	}
}

func TestSearchListsTheMatchingIssues(t *testing.T) {
	t.Parallel()
	w := startBugs(t)
	w.gh.seed(2, "[auto] daemon: doorbell lost", "x", "open", "")
	w.gh.seed(3, "A human's report", "y", "closed", "2026-02-02T00:00:00Z")
	res, err := w.agent.SearchBugs(context.Background(), connect.NewRequest(&v1.SearchBugsRequest{Query: `doorbell "lost" repo:other/x`}))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Msg.Issues) != 2 || !res.Msg.Issues[0].AutoReported || res.Msg.Issues[1].AutoReported || res.Msg.Issues[1].State != "closed" {
		t.Errorf("issues = %+v", res.Msg.Issues)
	}
	calls, _ := w.gh.snapshot()
	for _, c := range calls {
		if strings.Contains(c, "repo:other/x") || strings.Contains(c, `"lost"`) {
			t.Errorf("the query was not neutralised: %s", c)
		}
	}
}

// A closed issue gets a comment when this build is newer than its close: the bug is back. It sets the package's build
// stamp, so it stays serial (no t.Parallel).
func TestAClosedMatchGetsACommentWhenThisBuildIsNewerThanTheClose(t *testing.T) {
	old := version.CommitTime
	version.CommitTime = "2026-12-01T10:00:00-03:00"
	t.Cleanup(func() { version.CommitTime = old })
	w := startBugs(t)
	probe := w.report(t, &v1.ReportBugRequest{Command: "mesh y", Error: "back again", DryRun: true})
	w.gh.seed(9, "[auto] daemon: back again", "mesh-bug-signature: "+probe.Signature+"\n", "closed", "2026-11-01T00:00:00Z")
	res := w.report(t, &v1.ReportBugRequest{Command: "mesh y", Error: "back again"})
	if res.Action != "commented" || res.Issue != 9 {
		t.Errorf("newer build: %+v", res)
	}
	w.gh.seed(10, "[auto] daemon: stale", "mesh-bug-signature: "+w.report(t, &v1.ReportBugRequest{Command: "mesh z", Error: "stale", DryRun: true}).Signature+"\n", "closed", "2026-12-02T00:00:00Z")
	if res := w.report(t, &v1.ReportBugRequest{Command: "mesh z", Error: "stale"}); res.Action != "known" || res.Issue != 10 {
		t.Errorf("older build: %+v", res)
	}
}

func TestOnlyAgentMeshsOwnPathsAndAddressesSurviveRedaction(t *testing.T) {
	t.Parallel()
	w := startBugs(t)
	res := w.report(t, &v1.ReportBugRequest{Command: "mesh a", DryRun: true,
		Error: "call /agentmesh.v1.MeshService/ReportBug failed reading ~/.config/agent-mesh/PROTOCOL.md and /srv/private/data and https://github.com/Luisotee/agent-mesh/issues/3"})
	for _, keep := range []string{"/agentmesh.v1.MeshService/ReportBug", "~/.config/agent-mesh/PROTOCOL.md", "https://github.com/Luisotee/agent-mesh/issues/3"} {
		if !strings.Contains(res.Text, keep) {
			t.Errorf("redaction removed %q:\n%s", keep, res.Text)
		}
	}
	if strings.Contains(res.Text, "/srv/private") || !strings.Contains(res.Text, "&lt;path>") {
		t.Errorf("a private path survived:\n%s", res.Text)
	}
}

func TestAnIssueNamedByTheAgentMustBeARealOpenIssueNotAPullRequestOrALockedThread(t *testing.T) {
	t.Parallel()
	w := startBugs(t)
	w.gh.mu.Lock()
	w.gh.issues = append(w.gh.issues, &fakeIssue{number: 7, title: "a PR", state: "open", pr: true}, &fakeIssue{number: 8, title: "locked", state: "open", locked: true}, &fakeIssue{number: 9, title: "closed", state: "closed", closeAt: "2026-11-01T00:00:00Z"})
	w.gh.mu.Unlock()
	for _, n := range []int32{7, 8, 9, 99} {
		res := w.report(t, &v1.ReportBugRequest{Command: "mesh q", Error: "same thing here", Issue: n})
		if res.Action != "skipped" {
			t.Errorf("--issue %d: %+v", n, res)
		}
	}
	if _, posts := w.gh.snapshot(); len(posts) != 0 {
		t.Errorf("posted %v", posts)
	}
}

func TestRedactionKeepsNoCLIFolderNamedAfterAProjectAndHidesShortNames(t *testing.T) {
	t.Parallel()
	w := startBugs(t)
	w.gh.login = "ana"
	res := w.report(t, &v1.ReportBugRequest{Command: "mesh a", DryRun: false,
		Error: "read ~/.claude/projects/-home-u-clients-acme/memory/MEMORY.md and ~/.claude/settings.json; user ana not found; banana is fine; " +
			w.state + "-private/x and " + w.state + "/ok",
		What: "mesh-bug-signature: 0123456789ab was here"})
	body := w.gh.issues[0].body
	for _, leak := range []string{"acme", "clients", "user ana", w.state, "-private"} {
		if strings.Contains(body, leak) {
			t.Errorf("the issue leaks %q:\n%s", leak, body)
		}
	}
	for _, want := range []string{"~/.claude/settings.json", "banana is fine", "&lt;user> not found"} {
		if !strings.Contains(body, want) {
			t.Errorf("the issue lacks %q:\n%s", want, body)
		}
	}
	if n := strings.Count(body, "mesh-bug-signature"); n != 1 || !strings.Contains(body, "mesh-bug-signature: "+res.Signature) {
		t.Errorf("the signature line must be the daemon's alone (%d):\n%s", n, body)
	}
}

func TestADryRunMakesNoGitHubCall(t *testing.T) {
	t.Parallel()
	w := startBugs(t)
	res := w.report(t, &v1.ReportBugRequest{Command: "mesh a", Error: "boom", DryRun: true})
	if res.Action != "dry_run" {
		t.Fatalf("res = %+v", res)
	}
	if calls, _ := w.gh.snapshot(); len(calls) != 0 {
		t.Errorf("a dry run called gh: %v", calls)
	}
}
