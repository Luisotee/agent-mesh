package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"github.com/Luisotee/agent-mesh/daemon/internal/version"
)

// Sharing rating evidence (`mesh ratings share`): one host sees too few jobs on most models to tell a rating is wrong,
// so a host sends the maintainers the counts behind `mesh ratings`. Only counts leave the host, per
// model of the signed catalog (a host's own pinned or local model never), CLI, job and level, with the daemon's
// version, the chains serial and the window's length: no repo, path, run, agent, task, PR, incident text or time of
// day. The text is built here from those fields alone (no agent writes any of it), shown in full without `send`,
// and posted as a comment on the project's evidence issue under the user's own `gh` login, at most once per
// ratingsShareEvery. On by default, disclosed at install and first run; `ratings.share` false turns it off, as
// DO_NOT_TRACK does.
const (
	ratingsShareMarker = "mesh-ratings-evidence"
	ratingsShareSig    = "v1"                    // the evidence issue's format: a new format files a new issue
	ratingsShareEvery  = 6 * 24 * time.Hour      // one share per host in this time
	ratingsShareTitle  = "Model rating evidence" // the evidence issue, filed by the first share when none is open
	ratingsShareAction = "shared"                // its rows in bug_reports, apart from bug and feature posts
)

// ratingsShareOn reports `ratings.share` (on by default), off under DO_NOT_TRACK (any value but empty, 0 or false).
func (d *Daemon) ratingsShareOn(ctx context.Context) bool {
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("DO_NOT_TRACK"))); v != "" && v != "0" && v != "false" {
		return false
	}
	v, err := d.Setting(d.store.Read(ctx), "ratings.share")
	on, ok := v.(bool)
	return err == nil && ok && on // an unreadable setting is off
}

// sharedCell is what one cell sends: counts and the catalog's names, nothing of the host's.
type sharedCell struct {
	Model          string `json:"model"`
	CLI            string `json:"cli"`
	Job            string `json:"job"`
	Level          string `json:"level"`
	Rating         string `json:"rating,omitempty"`
	PRs            int64  `json:"prs,omitempty"`
	Rounds         int64  `json:"rounds,omitempty"`
	FixRounds      int64  `json:"fix_rounds,omitempty"`
	Findings       int64  `json:"findings,omitempty"`
	Agreed         int64  `json:"agreed,omitempty"`
	Blocking       int64  `json:"blocking,omitempty"`
	Reviews        int64  `json:"reviews,omitempty"`
	ReviewFindings int64  `json:"review_findings,omitempty"`
	ReviewAgreed   int64  `json:"review_agreed,omitempty"`
	UpSwitches     int64  `json:"up_switches,omitempty"`
	Failed         int64  `json:"failed,omitempty"`
	ClosedUnmerged int64  `json:"closed_unmerged,omitempty"`
	Overruled      int64  `json:"overruled,omitempty"`
}

// sharedCells keeps the cells of models the signed catalog names, on a CLI route it names (never `local`), at a
// known level, and drops everything a cell holds beyond the counts.
func (d *Daemon) sharedCells(cells []*v1.RatingCell) []sharedCell {
	signed := d.appliedModels()
	levels := map[string]bool{"light": true, "mid": true, "strong": true}
	var out []sharedCell
	for _, c := range cells {
		m, ok := signed[c.CatalogModel]
		if !ok || c.Cli == "local" || !levels[c.Level] {
			continue
		}
		if rt, rok := m.Routes[c.Cli]; !rok || rt.ID != c.Model {
			continue
		}
		out = append(out, sharedCell{Model: c.CatalogModel, CLI: c.Cli, Job: c.Job, Level: c.Level, Rating: c.Rating,
			PRs: c.Prs, Rounds: c.Rounds, FixRounds: c.FixRounds, Findings: c.Findings, Agreed: c.Agreed, Blocking: c.Blocking,
			Reviews: c.Reviews, ReviewFindings: c.ReviewFindings, ReviewAgreed: c.ReviewAgreed,
			UpSwitches: c.UpSwitches, Failed: c.Failed, ClosedUnmerged: c.ClosedUnmerged, Overruled: c.Overruled})
	}
	return out
}

// ratingsShareText is the comment: a short head, a table to read and the same rows as JSON to tally.
func (d *Daemon) ratingsShareText(cells []sharedCell, days int) (string, error) {
	js, err := json.MarshalIndent(struct {
		Version string       `json:"version"`
		Serial  int64        `json:"chains_serial"`
		Days    int          `json:"window_days"`
		Cells   []sharedCell `json:"cells"`
	}{version.String(), d.appliedSerial(), days, cells}, "", " ")
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s\n\nRating evidence from one host (`mesh ratings share`; `ratings.share` false turns it off): counts per catalog model, CLI, job and level over %d days. Author columns are its PRs' reviews; review columns its own reviews' verdicts.\n\n",
		ratingsShareMarker, ratingsShareSig, days)
	b.WriteString("| model | cli | job | level | rating | PRs | rounds | fix rounds | blocking | reviews | agreed of findings | up-switches | failed | closed | overruled |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, c := range cells {
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %d | %d | %d | %d | %d | %d/%d | %d | %d | %d | %d |\n", c.Model, c.CLI, c.Job, c.Level,
			c.Rating, c.PRs, c.Rounds, c.FixRounds, c.Blocking, c.Reviews, c.ReviewAgreed, c.ReviewFindings, c.UpSwitches, c.Failed,
			c.ClosedUnmerged, c.Overruled)
	}
	b.WriteString("\n```json\n")
	b.Write(js)
	b.WriteString("\n```\n")
	return b.String(), nil
}

// ShareRatings shows, or with send posts, this host's rating evidence for the maintainers.
func (d *Daemon) ShareRatings(ctx context.Context, req *connect.Request[v1.ShareRatingsRequest]) (*connect.Response[v1.ShareRatingsResponse], error) {
	m := req.Msg
	r := d.store.Read(ctx)
	if err := d.ratingsCaller(ctx, r); err != nil {
		return nil, err
	}
	since, until, err := d.ratingsWindow(m.Since, "")
	if err != nil {
		return nil, err
	}
	cells, err := d.ratingCells(r, since, until)
	if err != nil {
		return nil, err
	}
	shared := d.sharedCells(cells)
	days := int(until.Sub(since).Round(24*time.Hour) / (24 * time.Hour))
	text, err := d.ratingsShareText(shared, days)
	if err != nil {
		return nil, err
	}
	resp := &v1.ShareRatingsResponse{Action: "preview", Text: text}
	skip := func(why string) (*connect.Response[v1.ShareRatingsResponse], error) {
		resp.Action, resp.Reason = "skipped", why
		return connect.NewResponse(resp), nil
	}
	if !m.Send {
		if !d.ratingsShareOn(ctx) {
			resp.Reason = "nothing was sent; sharing is off here (`ratings.share` false, or DO_NOT_TRACK)"
		} else {
			resp.Reason = "nothing was sent; --send posts this text"
		}
		return connect.NewResponse(resp), nil
	}
	if !d.ratingsShareOn(ctx) {
		return skip("sharing is off on this host (`ratings.share` false, or DO_NOT_TRACK); nothing was sent")
	}
	if len(shared) == 0 {
		return skip("no cell of a signed-catalog model has data in the window; nothing was sent")
	}
	now := d.nowTime()
	if last, lerr := r.LastBugReport(ratingsShareMarker, now.Add(-ratingsShareEvery)); lerr == nil && last != nil {
		return skip(fmt.Sprintf("shared on %s (%s); once per %d days", last.At.Local().Format("2006-01-02"), last.URL, int(ratingsShareEvery.Hours()/24)))
	}
	if why := d.bugGHReady(ctx); why != "" {
		return skip(why + "; nothing was sent")
	}
	scrub := d.newBugScrub(ctx, true)
	if why := scrub.blocked(text); why != "" {
		return skip("the text holds something of this host's (" + why + "); nothing was sent")
	}
	issue, why := d.bugSignatureMatch(ctx, scrub, ratingsShareMarker, ratingsShareSig)
	if why != "" {
		return skip(why)
	}
	if issue.Number == 0 || issue.State != "open" {
		filed, fwhy := d.bugPostIssue(ctx, scrub, bugText{title: ratingsShareTitle, body: fmt.Sprintf(
			"%s: %s\n\nHosts that share (`ratings.share`, on by default, false turns it off) post the counts behind `mesh ratings` here, one comment each at most once a week: evidence for a catalog rating that is too high or too low (docs/model-routing.md, \"Checking ratings\").\n",
			ratingsShareMarker, ratingsShareSig)})
		if fwhy != "" {
			return skip(fwhy)
		}
		issue = filed
	}
	url, cwhy := d.bugPostComment(ctx, scrub, issue.Number, issue.HTMLURL, bugText{body: text})
	if cwhy != "" {
		return skip(cwhy)
	}
	actor := auth.ActorFrom(ctx)
	agentID := ""
	if actor != nil {
		agentID = actor.Id
	}
	if err := d.store.Write(ctx, actor, "", func(tx *store.Tx) error {
		return tx.AddBugReport(store.BugReport{Signature: ratingsShareMarker, Action: ratingsShareAction, Issue: issue.Number,
			URL: url, AgentID: agentID, At: now})
	}); err != nil {
		return nil, err
	}
	resp.Action, resp.Url, resp.Reason = "posted", url, ""
	return connect.NewResponse(resp), nil
}
