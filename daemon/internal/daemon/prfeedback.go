package daemon

// PR feedback to the worker that owns the PR. A review, a comment or a failing CI on a worker's open PR is told to
// that worker (an `info` from the daemon), never relayed by the root: the root's context stays out of the loop, and
// the worker, which knows the change, fixes it (PROTOCOL.md rule 8: findings are claims). A pass every
// `prs.watch_every` looks at the open PRs of the change workers of the open runs (one `gh pr view` and one inline
// comments read per open PR; GitHub is read for no one else) and is told of what is newer than the PR's cursor
// (PullRequest.feedback_cursor). The first look at a PR only sets the cursor, so a PR with old comments tells
// nothing. `prs.feedback` says what is done with it: off, notify (the worker; a retired worker's parent, one
// line, no text) or resume (a retired worker is reopened with the text as a direct task, at most
// feedbackResumeMax times per PR, past the usual resume guards; a refusal tells its parent as notify does).
//
// All agents share the user's GitHub account, so an agent's own comment looks like a person's. A comment from a
// bot, or one that carries an agent's attribution line, is skipped, as are the daemon's own: that, the cursor and
// the resume cap stop a worker answering its own comment in a loop.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

const (
	feedbackResumeMax = 3  // resumes of a retired worker per PR
	feedbackItemMax   = 10 // items told at once (a time group is not cut: the cursor is a time)
	feedbackItemBulk  = 40 // past this many items in one message each is cut to feedbackBulkText characters
	feedbackBulkText  = 200
	feedbackTextMax   = 600  // characters of one item's text
	feedbackBodyMax   = 4000 // bytes of the item lines
	prWatchCheckEvery = 5 * time.Second
)

// feedbackItem is one review, comment or failing check told to a worker.
type feedbackItem struct {
	at     time.Time
	author string
	where  string // "path:line" of an inline comment, "review (changes requested)", "" for a comment
	text   string
}

// ghFeedback is what `gh pr view --json createdAt,headRefOid,headRefName,headRepository,headRepositoryOwner,statusCheckRollup,reviews,comments` says.
type ghFeedback struct {
	CreatedAt   time.Time        `json:"createdAt"`
	HeadRefOid  string           `json:"headRefOid"`
	HeadRefName string           `json:"headRefName"`
	HeadRepo    ghHeadRepo       `json:"headRepository"`
	HeadOwner   ghHeadOwner      `json:"headRepositoryOwner"`
	Rollup      []map[string]any `json:"statusCheckRollup"`
	Reviews     []struct {
		Author      ghAuthor  `json:"author"`
		Assoc       string    `json:"authorAssociation"`
		Body        string    `json:"body"`
		State       string    `json:"state"`
		SubmittedAt time.Time `json:"submittedAt"`
	} `json:"reviews"`
	Comments []struct {
		Author    ghAuthor  `json:"author"`
		Assoc     string    `json:"authorAssociation"`
		Body      string    `json:"body"`
		CreatedAt time.Time `json:"createdAt"`
	} `json:"comments"`
}

// ghAuthor is who wrote a review or comment: GraphQL gives a bot's login without the `[bot]` suffix.
type ghAuthor struct {
	Login string `json:"login"`
	IsBot bool   `json:"is_bot"`
}

// ghInline is one inline comment of `gh api repos/<o>/<r>/pulls/<n>/comments`.
type ghInline struct {
	User struct {
		Login string `json:"login"`
	} `json:"user"`
	Assoc        string    `json:"author_association"`
	Body         string    `json:"body"`
	Path         string    `json:"path"`
	Line         int       `json:"line"`
	OriginalLine int       `json:"original_line"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

var prRepoRE = regexp.MustCompile(`^https://github\.com/([\w.-]+/[\w.-]+)/pull/(\d+)`)

// agentAuthored is a comment an agent (or a bot) wrote: not feedback for a worker. An agent's attribution is the
// last line of what it wrote (Claude's, or the `[mesh <name>]` line PROTOCOL.md has a worker sign its PR comments
// with), so a person quoting one mid-comment is still heard.
func agentAuthored(login, body string) bool {
	body = strings.TrimSpace(body)
	last := strings.TrimSpace(body[strings.LastIndex(body, "\n")+1:])
	return strings.HasSuffix(login, "[bot]") || strings.Contains(last, "Generated with [Claude Code]") ||
		strings.HasPrefix(last, "Co-Authored-By:") || strings.HasPrefix(last, "[mesh") || strings.HasPrefix(body, "[mesh")
}

// newestTime is the newest time GitHub gave of anything on the PR (its creation, a review, a comment), skipped or
// not: where the cursor starts, on GitHub's clock and not the daemon's.
func newestTime(v ghFeedback, inline []ghInline) time.Time {
	t := v.CreatedAt
	for _, rv := range v.Reviews {
		if rv.SubmittedAt.After(t) {
			t = rv.SubmittedAt
		}
	}
	for _, c := range v.Comments {
		if c.CreatedAt.After(t) {
			t = c.CreatedAt
		}
	}
	for _, c := range inline {
		if c.CreatedAt.After(t) {
			t = c.CreatedAt
		}
		if c.UpdatedAt.After(t) {
			t = c.UpdatedAt
		}
	}
	return t
}

// trusted is the first cut of who may give a worker work through a PR: the repo's owner, its members and
// collaborators. Anyone else (a drive-by commenter on a public repo, a first-time contributor) is skipped, and so is
// a comment whose association GitHub did not say: what a worker is told is acted on, and on `resume` unattended. An
// association is a relationship, not a right (a read-only collaborator is COLLABORATOR, any org member MEMBER), so
// watchPR also asks GitHub for a member's or collaborator's permission on the repo (writeAccess).
func trusted(assoc string) bool {
	switch strings.ToUpper(assoc) {
	case "OWNER", "MEMBER", "COLLABORATOR":
		return true
	}
	return false
}

// ghLoginRE is a GitHub login, checked before it goes into an API path.
var ghLoginRE = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)

// writeAccess tells whether login may push to repo ("owner/name"): GitHub's permission on it is admin or write
// (maintain counts as write, triage as read). GitHub's refusal (403, 404: not a collaborator, or a repo whose
// collaborators the user can't read) is a no, so the comment is skipped; any other failure is an error, and the
// caller looks again at the next pass instead of moving past the comment.
func (d *Daemon) writeAccess(ctx context.Context, dir, repo, login string) (bool, error) {
	if !ghLoginRE.MatchString(login) {
		return false, nil
	}
	out, err := d.runGH(ctx, dir, "api", "repos/"+repo+"/collaborators/"+login+"/permission", "--jq", ".permission")
	if err != nil {
		msg := err.Error()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			msg += " " + string(exit.Stderr) // gh says "(HTTP 404)" on stderr; the exit error is "exit status 1"
		}
		// A 403 is a refusal unless it is GitHub's rate limit, which is a wait: that leaves the cursor too.
		if strings.Contains(msg, "HTTP 404") || strings.Contains(msg, "HTTP 403") && !strings.Contains(strings.ToLower(msg), "rate limit") {
			d.log.Info("PR feedback: GitHub gives no permission for the commenter, so the comment is skipped", "repo", repo, "login", login, "err", err)
			return false, nil
		}
		return false, err
	}
	switch strings.TrimSpace(string(out)) {
	case "admin", "write":
		return true, nil
	}
	return false, nil
}

// ownHead tells whether the PR's head is the worker's branch (for a PR found from a branch, that branch) in one of its
// repo's GitHub remotes (its own repo or the user's fork): a PR from a branch of the same name in someone else's repo or
// fork is not its own, whoever owns that repo.
func ownHead(ctx context.Context, a *v1.Agent, p *v1.PullRequest, v ghFeedback) bool {
	want := a.Branch
	if p.Source == "branch" && p.HeadRef != "" {
		want = p.HeadRef // a stacked `-2`, `-3` branch
	}
	return v.HeadRefName != "" && v.HeadRefName == want && headInRemotes(v.HeadOwner, v.HeadRepo, githubRepos(ctx, a.Repo))
}

// clip cuts text to n characters, on a rune.
func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// feedbackSince is what the PR's reviews and comments hold that is newer than the cursor and is not an agent's: the
// items in time order, and the newest time seen of any (the cursor's next place, skipped ones included). canWrite
// says whether an author GitHub calls by that association may push to the repo (asked last, only for an item kept).
func feedbackSince(v ghFeedback, inline []ghInline, cursor time.Time, canWrite func(login, assoc string) bool) (items []feedbackItem, newest time.Time) {
	newest = cursor
	add := func(at time.Time, login, assoc, where, body string) {
		if at.IsZero() || !at.After(cursor) {
			return
		}
		if at.After(newest) {
			newest = at
		}
		if strings.TrimSpace(body) == "" || !trusted(assoc) || agentAuthored(login, body) || !canWrite(login, assoc) {
			return
		}
		items = append(items, feedbackItem{at: at, author: login, where: where, text: body})
	}
	for _, rv := range v.Reviews {
		if st := strings.ToUpper(rv.State); st == "PENDING" || st == "APPROVED" || rv.Author.IsBot { // an approval is no work
			add(rv.SubmittedAt, "", "", "", "") // moves the cursor on, tells nothing
			continue
		}
		where := "review"
		if s := strings.ToLower(strings.ReplaceAll(rv.State, "_", " ")); s != "" && s != "commented" {
			where += " (" + s + ")"
		}
		add(rv.SubmittedAt, rv.Author.Login, rv.Assoc, where, rv.Body)
	}
	for _, c := range v.Comments {
		if c.Author.IsBot {
			add(c.CreatedAt, "", "", "", "")
			continue
		}
		add(c.CreatedAt, c.Author.Login, c.Assoc, "", c.Body)
	}
	for _, c := range inline {
		line := c.Line
		if line == 0 {
			line = c.OriginalLine
		}
		where := c.Path
		if line > 0 {
			where = fmt.Sprintf("%s:%d", c.Path, line)
		}
		at := c.CreatedAt // a draft's comment is created when drafted: its submit moves the update time
		if c.UpdatedAt.After(at) {
			at = c.UpdatedAt
		}
		add(at, c.User.Login, c.Assoc, where, c.Body)
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].at.Before(items[j].at) })
	return items, newest
}

// failingChecks names the failed checks of a rollup, with their conclusions and links.
func failingChecks(rollup []map[string]any) []string { return failingChecksWith(rollup, nil) }

// failingChecksWith is failingChecks with the check runs' steps, when they were read (checkRunsRan).
func failingChecksWith(rollup []map[string]any, ran map[string]bool) []string {
	str := func(c map[string]any, k string) string { s, _ := c[k].(string); return s }
	var out []string
	for _, c := range rollup {
		var name, outcome, link string
		if _, run := c["conclusion"]; run || c["status"] != nil {
			if !strings.EqualFold(str(c, "status"), "COMPLETED") {
				continue
			}
			if neverRan(c, ran) {
				continue // no job ran: no result to tell (checksWord)
			}
			name, outcome, link = str(c, "name"), str(c, "conclusion"), str(c, "detailsUrl")
		} else {
			name, outcome, link = str(c, "context"), str(c, "state"), str(c, "targetUrl")
		}
		if !failedOutcomes[strings.ToUpper(outcome)] {
			continue
		}
		t := name + " " + strings.ToLower(outcome)
		if link != "" {
			t += " " + link
		}
		out = append(out, t)
	}
	return out
}

// feedbackText is what a worker is told: each item, the failing checks, and what to do with them.
func feedbackText(p *v1.PullRequest, items []feedbackItem, checks []string, head string) (text string, included int, what string) {
	included = len(items)
	var b strings.Builder
	fmt.Fprintf(&b, prFeedbackTag+" #%d] %s has", p.Number, p.Url)
	var parts []string
	if len(items) > 0 {
		parts = append(parts, fmt.Sprintf("%d new review comment(s)", len(items)))
	}
	if len(checks) > 0 {
		parts = append(parts, "failing checks")
		if len(head) >= 7 {
			parts[len(parts)-1] += " on " + head[:7]
		}
	}
	what = strings.Join(parts, " and ")
	b.WriteString(" " + what + ".\n")
	used := 0
	for i, it := range items {
		where := it.author
		if it.where != "" {
			where += ", " + it.where
		}
		textMax := feedbackTextMax
		if len(items) > feedbackItemBulk {
			textMax = feedbackBulkText
		}
		line := "- " + where + ": " + strings.ReplaceAll(clip(it.text, textMax), "\n", "\n  ") + "\n"
		// Cut only between times: the cursor is a time, so an item cut from the middle of a group would be lost (a
		// big group is told whole, each item shorter).
		if i > 0 && (i >= feedbackItemMax || used+len(line) > feedbackBodyMax) && !it.at.Equal(items[i-1].at) {
			fmt.Fprintf(&b, "- … %d more follow at the next look (or read the PR).\n", len(items)-i)
			included = i
			break
		}
		used += len(line)
		b.WriteString(line)
	}
	for _, c := range checks {
		b.WriteString("- CI: " + c + "\n")
	}
	b.WriteString("Treat each as a claim (PROTOCOL.md rule 8): check it against the code, fix what holds, push, " +
		"and say in your next report what you fixed and what you declined and why. If you comment on the PR yourself, " +
		"end the comment with a line `[mesh <your name>]`, so it is not told back to you.")
	return b.String(), included, what
}

// prWatchEvery is the seconds between passes (`prs.watch_every`; 0 is off).
func (d *Daemon) prWatchEvery(ctx context.Context) time.Duration {
	v, err := d.Setting(d.store.Read(ctx), "prs.watch_every")
	f, _ := v.(float64)
	if err != nil || f <= 0 {
		return 0
	}
	return time.Duration(f * float64(time.Second))
}

// prFeedbackPass looks at the open PRs of the change workers of the open runs and tells their workers what is new.
func (d *Daemon) prFeedbackPass(ctx context.Context) {
	ctx = ghPatient(ctx) // paced by waiting for a read token, so a long walk reaches every agent (ghgate.go)
	r := d.store.Read(ctx)
	mode, _ := d.settingString(r, "prs.feedback")
	if mode == "off" {
		return
	}
	runs, err := r.ListRuns(false)
	if err != nil || len(runs) == 0 {
		return
	}
	for _, run := range runs {
		agents, err := r.ListAgents(run.Id)
		if err != nil {
			continue
		}
		for _, a := range agents {
			if ctx.Err() != nil {
				return
			}
			if localPRs(a) {
				d.watchAgentPRs(ctx, a, mode)
			}
		}
	}
}

// watchAgentPRs refreshes an agent's PRs when one is open (or when it reported a done and none is known yet: its PR
// is not found until something reads), then looks at each open one.
func (d *Daemon) watchAgentPRs(ctx context.Context, a *v1.Agent, mode string) {
	r := d.store.Read(ctx)
	rows, err := r.AgentPRs(a.Id)
	if err != nil {
		return
	}
	open := false
	for _, p := range rows {
		open = open || p.State == "open"
	}
	if !open {
		// No PR is open: look again only for a `done` newer than the last read (it may name a new PR, or the branch
		// may have one opened after a merge), not at every pass of a finished worker.
		rep, err := lastReport(r, a)
		if err != nil || rep == nil || rep.Type != v1.MessageType_MESSAGE_TYPE_DONE || !rep.CreatedAt.AsTime().After(d.prs.lastRead(a.Id)) {
			return
		}
	}
	d.refreshPRs(ctx, ctx, a, false)
	rows, err = d.store.Read(ctx).AgentPRs(a.Id)
	if err != nil {
		return
	}
	for _, p := range rows {
		// Its own PRs only: one a `done` merely names (a dependency, a sibling's) is no one's to fix here. The head branch
		// recorded is only a first cut: watchPR also wants the head in one of the worker repo's remotes (ownHead).
		if p.State == "open" && (p.Source == "branch" || p.HeadRef == a.Branch) && prRepoRE.MatchString(p.Url) {
			if !d.prs.gate.readToken(ctx) {
				return // the pass ended
			}
			d.watchPR(ctx, a, p, mode)
		}
	}
}

// watchPR reads one open PR and tells what is new on it.
func (d *Daemon) watchPR(ctx context.Context, a *v1.Agent, p *v1.PullRequest, mode string) {
	m := prRepoRE.FindStringSubmatch(p.Url)
	if m == nil {
		return
	}
	args := []string{"pr", "view", p.Url, "--json",
		"createdAt,headRefOid,headRefName,headRepository,headRepositoryOwner,statusCheckRollup,reviews,comments"}
	dir := ghDir(a)
	out, err := d.ghPRJSON(ctx, dir, args, func(ctx context.Context) ([]byte, error) {
		return d.restPRJSON(ctx, dir, m[1], m[2], ghFields(args))
	})
	if err != nil {
		return // tried again at the next pass; the cursor stays
	}
	var v ghFeedback
	if json.Unmarshal(out, &v) != nil {
		return
	}
	// Only when its head is the worker's branch in the worker's own repo or fork, never a same-named branch of another
	// repo or fork (whose owner would pass trusted), whether the branch lookup or a `done` found it.
	if !ownHead(ctx, a, p, v) {
		return
	}
	ran := d.checkRunsRan(ctx, ghDir(a), m[1], v.HeadRefOid, v.Rollup)
	failing := checksWordWith(v.Rollup, ran) == "failing"
	out, err = d.runGH(ctx, ghDir(a), "api", "repos/"+m[1]+"/pulls/"+m[2]+"/comments?per_page=100&sort=created&direction=desc")
	if err != nil {
		return
	}
	var inline []ghInline
	if json.Unmarshal(out, &inline) != nil {
		return
	}
	var cursor time.Time
	if p.FeedbackCursor == nil {
		// First look. A PR opened since the worker's current task is its work in progress: all of it is news, from
		// its creation. An older one (a restart, an upgrade) is not: what is there already is not news, and the
		// cursor starts at the newest time GitHub gave (GitHub's clock, never the daemon's).
		if task, _, err := currentTask(d.store.Read(ctx), a); err == nil && task != nil && !v.CreatedAt.IsZero() &&
			v.CreatedAt.After(task.CreatedAt.AsTime()) {
			cursor = v.CreatedAt
		} else {
			start := newestTime(v, inline)
			if start.IsZero() {
				start = d.nowTime()
			}
			d.saveCursor(ctx, a, p, start, ternary(failing, v.HeadRefOid, ""), 0, nil, "")
			return
		}
	} else {
		cursor = p.FeedbackCursor.AsTime()
	}
	perms := map[string]bool{} // asked once per author per look
	var lookupErr error
	canWrite := func(login, assoc string) bool {
		if strings.EqualFold(assoc, "OWNER") {
			return true
		}
		ok, seen := perms[login]
		if !seen {
			var err error
			if ok, err = d.writeAccess(ctx, ghDir(a), m[1], login); err != nil {
				lookupErr = err
				return false
			}
			perms[login] = ok
		}
		return ok
	}
	items, newest := feedbackSince(v, inline, cursor, canWrite)
	if lookupErr != nil {
		return // a permission GitHub did not answer: the cursor stays, so the comment is not lost
	}
	var checks []string
	if failing && v.HeadRefOid != "" && v.HeadRefOid != p.FailingHead {
		checks = failingChecksWith(v.Rollup, ran)
	}
	failedHead := p.FailingHead
	if !failing {
		failedHead = "" // a later failure of the same commit (a rerun) is news again
	} else if checks != nil {
		failedHead = v.HeadRefOid
	}
	if len(items) == 0 && len(checks) == 0 {
		if p.FeedbackCursor == nil || !newest.Equal(cursor) || failedHead != p.FailingHead {
			d.saveCursor(ctx, a, p, newest, failedHead, 0, nil, "")
		}
		return
	}
	body, included, what := feedbackText(p, items, checks, v.HeadRefOid)
	if included < len(items) { // the rest is told at the next look: the cursor stops at the last one told
		newest = items[included-1].at
	}
	d.tellFeedback(ctx, a, p, mode, body, what, newest, failedHead)
}

func ternary(c bool, a, b string) string {
	if c {
		return a
	}
	return b
}

// saveCursor moves a PR's cursor (and the head whose failure was told, and its resume count by `resumed`) and, in
// the same write, tells the one who is told: a message to the worker, or a line to its parent.
func (d *Daemon) saveCursor(ctx context.Context, a *v1.Agent, p *v1.PullRequest, at time.Time, failingHead string, resumed int32,
	toWorker *string, toParent string) {
	var ring []string
	err := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
		cur, err := tx.AgentPRs(a.Id)
		if err != nil {
			return err
		}
		var row *v1.PullRequest
		for _, c := range cur {
			if prKey(c.Url) == prKey(p.Url) {
				row = c
			}
		}
		if row == nil {
			return nil // its row went (a branch rewritten): nothing to move
		}
		row.FeedbackCursor, row.FailingHead = timestamppb.New(at), failingHead
		row.FeedbackResumes += resumed
		if err := tx.PutAgentPR(row); err != nil {
			return err
		}
		live, err := tx.GetAgent(a.Id)
		if err != nil {
			return err
		}
		// The text goes to the worker's own inbox whether it runs or not: a retired one finds it when it is resumed
		// (an info starts nothing), and rings only a live one.
		if toWorker != nil {
			if _, err := tellTx(tx, live, *toWorker); err != nil {
				return err
			}
			if !stopped(live) {
				ring = append(ring, live.Id)
			}
		}
		if toParent != "" && stopped(live) { // a retired worker's parent is told in a line, with no text
			if m, err := d.noteParentTx(tx, live, "pr-feedback", toParent, false); err != nil {
				return err
			} else if m != nil {
				ring = append(ring, m.ToId)
			}
		}
		return nil
	})
	if err != nil {
		if ctx.Err() == nil {
			d.log.Warn("pr feedback", "agent", a.Name, "err", err)
		}
		return
	}
	for _, id := range ring {
		d.deliverSoon(id)
	}
}

// tellFeedback delivers what is new: to a live worker as an info (it rings when the worker is idle); for a retired
// one by `prs.feedback`: its parent is told in one line (notify), or the worker is reopened with the text (resume).
func (d *Daemon) tellFeedback(ctx context.Context, a *v1.Agent, p *v1.PullRequest, mode, body, what string, newest time.Time, failedHead string) {
	live, err := d.getAgent(d.store.Read(ctx), a.Id)
	if err != nil {
		return
	}
	line := fmt.Sprintf("PR #%d has %s; %s is retired and its inbox holds the text: `mesh resume %s` brings it back to act on it.",
		p.Number, what, a.Name, a.Name)
	if !stopped(live) { // the line is sent only if it retires before the write
		d.saveCursor(ctx, a, p, newest, failedHead, 0, &body, line)
		return
	}
	if mode == "resume" {
		if p.FeedbackResumes >= feedbackResumeMax {
			line = fmt.Sprintf("PR #%d has %s; %s was resumed for this PR %d times already, its inbox holds the text: `mesh resume %s` yourself.",
				p.Number, what, a.Name, feedbackResumeMax, a.Name)
		} else {
			mid := fmt.Sprintf("prfb:%s:%s:%s:%s", a.Id, prKey(p.Url), newest.UTC().Format(time.RFC3339Nano), failedHead)
			res, err := d.SendMessage(auth.WithActor(ctx, meshActor), connect.NewRequest(&v1.SendMessageRequest{
				Meta: &v1.RequestMeta{MutationId: mid}, To: a.Id, Type: v1.MessageType_MESSAGE_TYPE_TASK,
				Body: "Direct task (no plan)\n\n" + body}))
			switch {
			case err == nil && res.Msg.Resumed != nil:
				d.saveCursor(ctx, a, p, newest, failedHead, 1, nil, "")
				return
			case err == nil: // the task is stored in its inbox, with the text
				d.saveCursor(ctx, a, p, newest, failedHead, 0, nil, line+" (It could not be resumed here.)")
				return
			default:
				line += " (Resuming it was refused: " + clip(err.Error(), 200) + ")"
			}
		}
	}
	d.saveCursor(ctx, a, p, newest, failedHead, 0, &body, line)
}
