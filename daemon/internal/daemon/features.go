package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Feature requests: an agent that had to work around a real gap in agent-mesh itself asks for the feature through the
// daemon. The path is the bug report's (`bugs.go`): same redaction, same fixed template, same per-host limits, same
// `gh` login, same `bugs.report` opt-in; the difference is the fields, the `enhancement` label of a filed issue and a
// trail of its own, so a feature is never answered with a bug's issue or the other way around.

const (
	// featureMarker is the dedupe line of a filed feature request: the signature match looks for it, and `bugIssue`
	// refuses an issue that carries it when the post was meant as a bug report.
	featureMarker = "mesh-feature-signature"
	// featureLabel is the repo's own feature label (`.github/ISSUE_TEMPLATE/feature.md`).
	featureLabel = "enhancement"
)

const featureOffReason = "feature requests are off on this host (opt-in: bugs.report); carry on"

// SearchFeatures looks for feature requests in agent-mesh's own tracker.
func (d *Daemon) SearchFeatures(ctx context.Context, req *connect.Request[v1.SearchFeaturesRequest]) (*connect.Response[v1.SearchFeaturesResponse], error) {
	if !d.bugsOn(ctx) {
		return connect.NewResponse(&v1.SearchFeaturesResponse{Skipped: featureOffReason}), nil
	}
	if strings.TrimSpace(req.Msg.Query) == "" {
		return nil, invalid("give --query: words to find in agent-mesh's feature requests")
	}
	if why := d.bugGHReady(ctx); why != "" {
		return connect.NewResponse(&v1.SearchFeaturesResponse{Skipped: why}), nil
	}
	q := d.newBugScrub(ctx, true).oneLine(req.Msg.Query, bugQueryMax)
	// Quotes and qualifiers in the words would change what is searched: they are plain words here.
	q = strings.NewReplacer(`"`, " ", ":", " ").Replace(q)
	out, why := d.bugGH(ctx, nil, "-X", "GET", "search/issues", "-f", "q="+q+" repo:"+bugRepo+" is:issue", "-f", "per_page="+strconv.Itoa(bugSearchLimit))
	if why != "" {
		return connect.NewResponse(&v1.SearchFeaturesResponse{Skipped: why}), nil
	}
	var res struct {
		Items []ghIssue `json:"items"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return connect.NewResponse(&v1.SearchFeaturesResponse{Skipped: "GitHub answered with something unreadable"}), nil
	}
	resp := &v1.SearchFeaturesResponse{}
	for i, it := range res.Items {
		if i >= bugSearchLimit {
			break
		}
		resp.Issues = append(resp.Issues, it.bug())
	}
	return connect.NewResponse(resp), nil
}

// featureScrubbed holds the redacted field values before they go into the template; `blocked` runs on these.
type featureScrubbed struct{ tried, missing, workaround, command, titleCore string }

// scrubFeatureFields redacts the request's agent-written fields.
func (s *bugScrub) scrubFeatureFields(req *v1.RequestFeatureRequest) featureScrubbed {
	tried := s.clean(req.Tried, bugErrorMax)
	missing := s.clean(req.Missing, bugErrorMax)
	workaround := s.clean(req.Workaround, bugFieldMax)
	command := strings.ReplaceAll(s.oneLine(req.Command, 80), "`", "")
	first := missing
	if strings.TrimSpace(first) == "" {
		first = tried
	}
	first, _, _ = strings.Cut(first, "\n")
	return featureScrubbed{tried: tried, missing: missing, workaround: workaround, command: command,
		titleCore: s.oneLine(first, bugTitleMax)}
}

// featureBuild builds the request's text from the redacted fields, following the repo's own feature template, and
// returns the scrubbed fields beside it for the blocked check.
func (d *Daemon) featureBuild(ctx context.Context, s *bugScrub, req *v1.RequestFeatureRequest, caller *v1.Agent, sig string, comment bool) (bugText, featureScrubbed) {
	f := s.scrubFeatureFields(req)
	var b strings.Builder
	if comment {
		fmt.Fprintf(&b, "Asked for again by an agent-mesh agent (`bugs.report` is on; the README says how to turn it off).\n\n")
	} else {
		fmt.Fprintf(&b, "Requested automatically by an agent-mesh agent (`bugs.report` is on; the README says how to turn it off).\n\n")
	}
	fmt.Fprintf(&b, "**Part:** %s\n", req.Part)
	if f.command != "" {
		fmt.Fprintf(&b, "**Command:** `%s`\n", f.command)
	}
	if f.tried != "" {
		fmt.Fprintf(&b, "\n**What I was trying to do**\n\n%s\n", f.tried)
	}
	if f.missing != "" {
		fmt.Fprintf(&b, "\n**What agent-mesh has no command for, or does badly**\n\n%s\n", f.missing)
	}
	if f.workaround != "" {
		fmt.Fprintf(&b, "\n**What I did instead**\n\n%s\n", f.workaround)
	}
	fmt.Fprintf(&b, "\n**Where**\n\n%s\n", d.bugWhere(ctx, caller))
	fmt.Fprintf(&b, "\n%s: %s\n", featureMarker, sig)
	t := bugText{body: b.String()}
	if !comment {
		t.title = "[auto] " + req.Part + ": " + f.titleCore
	}
	return t, f
}

// RequestFeature adds to the matching feature request of agent-mesh's tracker, or files a new one.
func (d *Daemon) RequestFeature(ctx context.Context, req *connect.Request[v1.RequestFeatureRequest]) (*connect.Response[v1.RequestFeatureResponse], error) {
	m := req.Msg
	skip := func(why string) (*connect.Response[v1.RequestFeatureResponse], error) {
		return connect.NewResponse(&v1.RequestFeatureResponse{Action: "skipped", Reason: why}), nil
	}
	if !m.DryRun && !d.bugsOn(ctx) { // a dry run posts nothing, so the user can read the text before opting in
		return skip(featureOffReason)
	}
	m.Part = strings.ToLower(strings.TrimSpace(m.Part))
	if !containsStr(bugParts, m.Part) {
		return nil, invalid("--part %q: one of %s", m.Part, strings.Join(bugParts, ", "))
	}
	if strings.TrimSpace(m.Tried) == "" && strings.TrimSpace(m.Missing) == "" {
		return nil, invalid("give --missing (the step agent-mesh has no command for) or --tried (what you were trying to do)")
	}
	if m.Issue < 0 {
		return nil, invalid("--issue is an issue number")
	}
	// A request of the reporter itself would loop: a failing `mesh feature request` or `mesh bug report` is not asked for.
	if isReportCommand(strings.Fields(strings.ToLower(m.Command))) {
		return skip("a failing `mesh feature request` or `mesh bug report` is not asked for")
	}
	actor := auth.ActorFrom(ctx)
	var caller *v1.Agent
	if actor != nil && IsAgent(actor.Class) {
		caller, _ = d.getAgent(d.store.Read(ctx), actor.Id)
	}
	// Requests are one at a time: two agents with the same gap do not both file it.
	d.bugMu.Lock()
	defer d.bugMu.Unlock()

	if !m.DryRun { // a dry run makes no call at all
		if why := d.bugGHReady(ctx); why != "" {
			return skip(why)
		}
	}
	scrub := d.newBugScrub(ctx, !m.DryRun)
	firstLine := func(text string, max int) string {
		line, _, _ := strings.Cut(scrub.clean(text, max), "\n")
		return line
	}
	line := firstLine(m.Missing, bugErrorMax)
	if strings.TrimSpace(line) == "" {
		line = firstLine(m.Tried, bugErrorMax)
	}
	sig := bugSignature(m.Part, scrub.oneLine(m.Command, 80), line)
	resp := &v1.RequestFeatureResponse{Signature: sig}
	post := func(action, why string, comment bool, issue int, url string) (*connect.Response[v1.RequestFeatureResponse], error) {
		resp.Action, resp.Reason, resp.Issue, resp.Url = action, why, int32(issue), url
		return connect.NewResponse(resp), nil
	}

	if m.DryRun {
		t, f := d.featureBuild(ctx, scrub, m, caller, sig, m.Issue > 0)
		resp.Text = bugJoin(t)
		if kind := scrub.blocked(f.tried, f.missing, f.workaround, f.command, f.titleCore); kind != "" {
			return post("dry_run", fmt.Sprintf("nothing was posted; a %s survived redaction", kind), false, int(m.Issue), "")
		}
		return post("dry_run", "nothing was posted", false, int(m.Issue), "")
	}
	now := d.now()
	r := d.store.Read(ctx)
	if last, err := r.LastFeatureRequest(sig, now.Add(-bugSigWindow)); err == nil && last != nil {
		return post("known", fmt.Sprintf("this host already asked for it (#%d) in the last 7 days", last.Issue), false, last.Issue, last.URL)
	}

	// Which issue it goes to: the one named, else the signature's match in the tracker, else a new one.
	var target ghIssue
	if m.Issue > 0 {
		var why string
		if target, why = d.bugIssue(ctx, scrub, int(m.Issue), "a bug report", bugMarker, "mesh bug report"); why != "" {
			return skip(why)
		}
	} else {
		var why string
		if target, why = d.bugSignatureMatch(ctx, scrub, featureMarker, sig); why != "" {
			return skip(why)
		}
		if target.Number != 0 && target.State != "open" && !d.bugBuildNewer(target.ClosedAt) {
			return post("known", fmt.Sprintf("#%d was asked and closed; this host runs a build from before it closed (update agent-mesh) or an unstamped one", target.Number), false, target.Number, target.HTMLURL)
		}
	}

	comment := target.Number != 0
	if comment {
		if n, err := r.CountFeatureRequests("commented", now.Add(-bugDay)); err == nil && n >= bugMaxComments {
			return skip(fmt.Sprintf("this host already added %d comments in the last day", bugMaxComments))
		}
	} else if n, err := r.CountFeatureRequests("filed", now.Add(-bugDay)); err == nil && n >= bugMaxNew {
		return skip(fmt.Sprintf("this host already filed %d feature requests in the last day", bugMaxNew))
	}
	t, f := d.featureBuild(ctx, scrub, m, caller, sig, comment)
	resp.Text = bugJoin(t)
	if kind := scrub.blocked(f.tried, f.missing, f.workaround, f.command, f.titleCore); kind != "" {
		return skip(fmt.Sprintf("a %s survived redaction (not posted)", kind))
	}

	var action, url, labelWhy string
	var number int
	if comment {
		var why string
		if url, why = d.bugPostComment(ctx, scrub, target.Number, target.HTMLURL, t); why != "" {
			return skip(why)
		}
		action, number = "commented", target.Number
	} else {
		filed, why := d.bugPostIssue(ctx, scrub, t, featureLabel)
		if why != "" {
			return skip(why)
		}
		action, number, url = "filed", filed.Number, filed.HTMLURL
		if !ghHasLabel(filed, featureLabel) {
			labelWhy = fmt.Sprintf("filed, but the %q label did not come back (add it by hand)", featureLabel)
		}
	}

	agentID := ""
	if actor != nil {
		agentID = actor.Id
	}
	first := false
	if n1, e1 := r.CountFeatureRequests("filed", time.Unix(0, 0)); e1 == nil {
		if n2, e2 := r.CountFeatureRequests("commented", time.Unix(0, 0)); e2 == nil {
			first = n1+n2 == 0
		}
	}
	if err := d.store.Write(ctx, actor, "", func(tx *store.Tx) error {
		if err := tx.AddFeatureRequest(store.FeatureRequest{Signature: sig, Action: action, Issue: number, URL: url, AgentID: agentID, At: now}); err != nil {
			return err
		}
		if caller == nil {
			return nil // the user's own call: they see the answer
		}
		verb := "added to"
		if action == "filed" {
			verb = "filed"
		}
		note := fmt.Sprintf(featureNotePrefix+"%s %s #%d (%s). Feature requests are on; the text is redacted, posted under your gh login, and `mesh feature request --dry-run` shows what would go.", caller.Name, verb, number, url)
		if first {
			note += " To turn them off: `mesh set --key bugs.report --value false`."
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
	return post(action, labelWhy, comment, number, url)
}

// isReportCommand reports a call to the reporting pair itself (`bug report`, `feature-request`, `mesh bug-report`, …),
// which would loop; a search is not one of them.
func isReportCommand(words []string) bool {
	if len(words) > 0 && words[0] == "mesh" {
		words = words[1:]
	}
	if len(words) == 0 {
		return false
	}
	if words[0] == "bug-report" || words[0] == "feature-request" {
		return true
	}
	if len(words) < 2 {
		return false
	}
	return words[0] == "bug" && words[1] == "report" || words[0] == "feature" && words[1] == "request"
}

// ghHasLabel reports whether GitHub returned the label on the issue it created.
func ghHasLabel(it ghIssue, label string) bool {
	for _, l := range it.Labels {
		if strings.EqualFold(l.Name, label) {
			return true
		}
	}
	return false
}

// featureNotePrefix starts the info the user gets after a post; `notify.go` makes a notice of a message that has it.
const featureNotePrefix = "agent-mesh feature request: "
