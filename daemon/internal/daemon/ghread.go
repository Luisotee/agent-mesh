package daemon

// Reading pull request state from GitHub without spending GraphQL budget when it is out (ghread.go): every
// `gh pr view|list` is GraphQL, so when GitHub's GraphQL limit is spent the same read is made through `gh api`'s
// REST endpoints, returned in the JSON shape `gh --json` gives. When REST is out too, the error says when the
// later of the two budgets resets.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
)

// ghErrorText is what gh said: its stderr when it was an exit error, as resolvePR reports it.
func ghErrorText(err error) string {
	if err == nil {
		return ""
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if s := strings.TrimSpace(string(ee.Stderr)); s != "" {
			return s
		}
	}
	return err.Error()
}

// ghRateLimited reports whether gh's error is GitHub's rate limit (GraphQL on `gh pr`, REST on `gh api`).
func ghRateLimited(err error) bool {
	return strings.Contains(strings.ToLower(ghErrorText(err)), "rate limit")
}

// ghPRJSON runs a `gh pr view|list` read (gqlArgs); when gh's error is a rate limit (those commands only use
// GraphQL), it runs rest instead, which reads the same data with `gh api` and returns JSON in gh --json's shape.
func (d *Daemon) ghPRJSON(ctx context.Context, dir string, gqlArgs []string, rest func(context.Context) ([]byte, error)) ([]byte, error) {
	return d.ghPRJSONWithin(ctx, 15*time.Second, dir, gqlArgs, rest)
}

// ghPRJSONWithin is ghPRJSON with its own time limit for the GraphQL read and REST fallback (`readBranchPRs`
// lists up to 2000 PRs).
func (d *Daemon) ghPRJSONWithin(ctx context.Context, limit time.Duration, dir string, gqlArgs []string, rest func(context.Context) ([]byte, error)) ([]byte, error) {
	out, err := d.runGHWithin(ctx, limit, dir, gqlArgs...)
	if err == nil {
		return out, nil
	}
	if !ghRateLimited(err) {
		return nil, err
	}
	restCtx, cancel := context.WithTimeout(ctx, limit)
	out, rerr := rest(restCtx)
	cancel()
	if rerr == nil {
		return out, nil
	}
	if !ghRateLimited(rerr) {
		return nil, rerr
	}
	return nil, d.ghBudgetError(ctx, limit, dir)
}

// ghBudgetError says GitHub's GraphQL and REST budgets are both spent, with the later reset time when the free
// `gh api rate_limit` tells it.
func (d *Daemon) ghBudgetError(ctx context.Context, limit time.Duration, dir string) error {
	out, err := d.runGHWithin(ctx, limit, dir, "api", "rate_limit")
	var reset int64
	if err == nil {
		var rl struct {
			Resources map[string]struct {
				Remaining int64 `json:"remaining"`
				Reset     int64 `json:"reset"`
			} `json:"resources"`
		}
		if json.Unmarshal(out, &rl) == nil {
			for _, k := range []string{"core", "graphql"} {
				r := rl.Resources[k]
				if r.Remaining <= 0 && r.Reset > reset {
					reset = r.Reset
				}
			}
		}
	}
	if reset > 0 {
		when := time.Unix(reset, 0).Format("15:04 -07")
		return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("GitHub's API budget is spent (GraphQL and REST); it resets at %s", when))
	}
	return connect.NewError(connect.CodeFailedPrecondition, errors.New("GitHub's API budget is spent (GraphQL and REST)"))
}

// ghFields is the set of names in a gh --json argument.
func ghFields(args []string) map[string]bool {
	fields := map[string]bool{}
	for i := 0; i+1 < len(args); i++ {
		if args[i] != "--json" {
			continue
		}
		for _, f := range strings.Split(args[i+1], ",") {
			if f = strings.TrimSpace(f); f != "" {
				fields[f] = true
			}
		}
	}
	return fields
}

// ghRESTSlug is the repo path for a REST endpoint: gh expands `{owner}` and `{repo}` from the remote of the
// directory it runs in, as `gh pr list` does.
func ghRESTSlug(slug string) string {
	if slug == "" {
		return "{owner}/{repo}"
	}
	return slug
}

// prRefSlugNumber reads the slug ("" when only the number is given) and number from a PR URL or bare number.
func prRefSlugNumber(ref string) (slug, number string, ok bool) {
	ref = strings.TrimSpace(ref)
	if m := prRepoRE.FindStringSubmatch(ref); m != nil {
		return m[1], m[2], true
	}
	if n, err := strconv.Atoi(ref); err == nil && n > 0 && strconv.Itoa(n) == ref {
		return "", ref, true
	}
	return "", "", false
}

// restPRJSONRef reads a PR by its URL or bare number through REST, with the fields its --json arguments ask for.
func (d *Daemon) restPRJSONRef(ctx context.Context, dir, ref string, fields map[string]bool) ([]byte, error) {
	slug, number, ok := prRefSlugNumber(ref)
	if ok {
		return d.restPRJSON(ctx, dir, slug, number, fields)
	}
	// Another ref (e.g. a branch name): ask the repo's PR lists for it by head, once per owner of its remotes.
	out, err := d.restPRListJSON(ctx, dir, "", "all", strings.TrimSpace(ref), 1, fields)
	if err != nil {
		return nil, err
	}
	var rows []map[string]any
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, fmt.Errorf("gh api pulls for %s: unexpected answer: %w", ref, err)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("gh pr view %s: no pull request with that ref", ref)
	}
	return json.Marshal(rows[0])
}

// ghAPIDecode runs one `gh api` read through runGH (the tests' seam and binary) and decodes its JSON.
func (d *Daemon) ghAPIDecode(ctx context.Context, dir, endpoint string, v any) error {
	out, err := d.runGH(ctx, dir, "api", endpoint)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(out, v); err != nil {
		return fmt.Errorf("gh api %s: unexpected answer: %w", endpoint, err)
	}
	return nil
}

type ghRESTRepo struct {
	Name     string `json:"name"`
	FullName string `json:"full_name"`
	Owner    struct {
		Login string `json:"login"`
	} `json:"owner"`
}

type ghRESTPR struct {
	Number    int32      `json:"number"`
	HTMLURL   string     `json:"html_url"`
	State     string     `json:"state"`
	Draft     bool       `json:"draft"`
	IsDraft   bool       `json:"is_draft"`
	Title     string     `json:"title"`
	Body      string     `json:"body"`
	CreatedAt time.Time  `json:"created_at"`
	ClosedAt  *time.Time `json:"closed_at"`
	MergedAt  *time.Time `json:"merged_at"`
	Head      struct {
		SHA  string      `json:"sha"`
		Ref  string      `json:"ref"`
		Repo *ghRESTRepo `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref  string      `json:"ref"`
		Repo *ghRESTRepo `json:"repo"`
	} `json:"base"`
}

// ghRESTPRScalars maps a REST pull request to every scalar key gh --json names for a PR.
func ghRESTPRScalars(p ghRESTPR) map[string]any {
	headRepo, headOwner, headFull := "", "", ""
	if p.Head.Repo != nil {
		headRepo = p.Head.Repo.Name
		headOwner = p.Head.Repo.Owner.Login
		headFull = p.Head.Repo.FullName
	}
	baseFull := ""
	if p.Base.Repo != nil {
		baseFull = p.Base.Repo.FullName
	}
	state := strings.ToUpper(p.State)
	if p.MergedAt != nil {
		state = "MERGED"
	}
	var closedAt any
	if p.ClosedAt != nil {
		closedAt = restTime(p.ClosedAt)
	}
	return map[string]any{
		"number":      p.Number,
		"url":         p.HTMLURL,
		"state":       state,
		"isDraft":     p.Draft || p.IsDraft,
		"title":       p.Title,
		"body":        p.Body,
		"createdAt":   restTime(&p.CreatedAt),
		"closedAt":    closedAt,
		"headRefOid":  p.Head.SHA,
		"headRefName": p.Head.Ref,
		"baseRefName": p.Base.Ref,
		"headRepository": map[string]any{
			"name": headRepo,
		},
		"headRepositoryOwner": map[string]any{
			"login": headOwner,
		},
		"isCrossRepository": headFull != "" && baseFull != "" && !strings.EqualFold(headFull, baseFull),
	}
}

// restPRJSON reads one pull request through REST, with the extras its --json fields ask for.
func (d *Daemon) restPRJSON(ctx context.Context, dir, slug, number string, fields map[string]bool) ([]byte, error) {
	var p ghRESTPR
	endpoint := fmt.Sprintf("repos/%s/pulls/%s", ghRESTSlug(slug), number)
	if err := d.ghAPIDecode(ctx, dir, endpoint, &p); err != nil {
		return nil, err
	}
	obj, err := d.restPRMap(ctx, dir, slug, p, fields)
	if err != nil {
		return nil, err
	}
	return json.Marshal(obj)
}

// restPRListJSON reads a repo's pull requests through REST in the order and limit of `gh pr list`: with --head
// it asks once per owner of the repo's GitHub remotes (a fork's branch is a head owner of the base repo), else
// it pages the repo's list.
func (d *Daemon) restPRListJSON(ctx context.Context, dir, slug, state, head string, limit int, fields map[string]bool) ([]byte, error) {
	if state == "" {
		state = "open"
	}
	if limit <= 0 {
		limit = 30
	}
	var prs []ghRESTPR
	if head != "" {
		owners := restHeadOwners(ctx, dir, slug)
		if len(owners) == 0 {
			return nil, fmt.Errorf("gh api pulls for %s: no GitHub remote names the head's owner", head)
		}
		for _, owner := range owners {
			got, err := d.restPullsPages(ctx, dir, slug, state, owner+":"+head, limit)
			if err != nil {
				return nil, err
			}
			prs = append(prs, got...)
		}
	} else {
		got, err := d.restPullsPages(ctx, dir, slug, state, "", limit)
		if err != nil {
			return nil, err
		}
		prs = append(prs, got...)
	}
	seen := map[string]bool{}
	rows := make([]ghRESTPR, 0, len(prs))
	for _, p := range prs {
		key := p.HTMLURL
		if key == "" {
			key = strconv.Itoa(int(p.Number))
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		rows = append(rows, p)
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].CreatedAt.After(rows[j].CreatedAt) })
	if len(rows) > limit {
		rows = rows[:limit]
	}
	out := make([]map[string]any, 0, len(rows))
	for _, p := range rows {
		obj, err := d.restPRMap(ctx, dir, slug, p, fields)
		if err != nil {
			return nil, err
		}
		out = append(out, obj)
	}
	return json.Marshal(out)
}

// restPRMap adds the fields that cost extra REST calls only when the --json arguments asked for them.
func (d *Daemon) restPRMap(ctx context.Context, dir, slug string, p ghRESTPR, fields map[string]bool) (map[string]any, error) {
	obj := ghRESTPRScalars(p)
	number := strconv.Itoa(int(p.Number))
	if fields["statusCheckRollup"] {
		rollup, err := d.restRollup(ctx, dir, slug, p.Head.SHA)
		if err != nil {
			return nil, err
		}
		obj["statusCheckRollup"] = rollup
	}
	if fields["reviews"] {
		reviews, err := d.restReviews(ctx, dir, slug, number)
		if err != nil {
			return nil, err
		}
		obj["reviews"] = reviews
	}
	if fields["comments"] {
		comments, err := d.restComments(ctx, dir, slug, number)
		if err != nil {
			return nil, err
		}
		obj["comments"] = comments
	}
	if len(fields) > 0 {
		for k := range obj {
			if !fields[k] {
				delete(obj, k)
			}
		}
	}
	return obj, nil
}

// ghRemoteOwners is the distinct owners of a repo's GitHub remotes, sorted.
func ghRemoteOwners(ctx context.Context, dir string) []string {
	seen := map[string]bool{}
	var out []string
	for _, slug := range githubRepos(ctx, dir) {
		owner, _, ok := strings.Cut(slug, "/")
		if !ok || owner == "" || seen[strings.ToLower(owner)] {
			continue
		}
		seen[strings.ToLower(owner)] = true
		out = append(out, owner)
	}
	sort.Strings(out)
	return out
}

// restHeadOwners is ghRemoteOwners, plus the owner of an explicit repo slug when the directory has no such
// remote (`gh pr list --repo <slug> --head <branch>` finds a branch of that repo too). REST's `head` filter
// takes `owner:branch` and cannot match a branch name alone like GraphQL's `--head`: a PR from a fork owner not
// among these is not listed (the list callers also require the head repo to be one of the remotes).
func restHeadOwners(ctx context.Context, dir, slug string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(owner string) {
		k := strings.ToLower(owner)
		if owner == "" || seen[k] {
			return
		}
		seen[k] = true
		out = append(out, owner)
	}
	for _, owner := range ghRemoteOwners(ctx, dir) {
		add(owner)
	}
	if owner, _, ok := strings.Cut(slug, "/"); ok {
		add(owner)
	}
	sort.Strings(out)
	return out
}

// restPullsPages pages a repo's REST pull requests (100 a page) until it has limit of them or a short page.
func (d *Daemon) restPullsPages(ctx context.Context, dir, slug, state, head string, limit int) ([]ghRESTPR, error) {
	var out []ghRESTPR
	maxPages := (limit + 99) / 100
	if maxPages < 1 {
		maxPages = 1
	}
	for page := 1; page <= maxPages && len(out) < limit; page++ {
		endpoint := fmt.Sprintf("repos/%s/pulls?state=%s&per_page=100&page=%d", ghRESTSlug(slug), url.QueryEscape(state), page)
		if head != "" {
			owner, ref, ok := strings.Cut(head, ":")
			if ok {
				endpoint += "&head=" + url.QueryEscape(owner) + ":" + url.QueryEscape(ref)
			} else {
				endpoint += "&head=" + url.QueryEscape(head)
			}
		}
		var rows []ghRESTPR
		if err := d.ghAPIDecode(ctx, dir, endpoint, &rows); err != nil {
			return nil, err
		}
		out = append(out, rows...)
		if len(rows) < 100 {
			break
		}
	}
	return out, nil
}

// restTime is a REST timestamp in the RFC3339 shape gh --json gives (null when absent).
func restTime(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return t.UTC().Format(time.RFC3339)
}

// restRollup folds a commit's latest check runs and commit statuses into gh's statusCheckRollup items.
func (d *Daemon) restRollup(ctx context.Context, dir, slug, sha string) ([]map[string]any, error) {
	out := make([]map[string]any, 0)
	if sha == "" {
		return out, nil
	}
	base := fmt.Sprintf("repos/%s/commits/%s", ghRESTSlug(slug), sha)
	type checkRun struct {
		Name        string     `json:"name"`
		Status      string     `json:"status"`
		Conclusion  *string    `json:"conclusion"`
		StartedAt   *time.Time `json:"started_at"`
		CompletedAt *time.Time `json:"completed_at"`
		DetailsURL  string     `json:"details_url"`
	}
	for page := 1; page <= checkRunsMaxPages; page++ {
		var res struct {
			CheckRuns []checkRun `json:"check_runs"`
		}
		endpoint := fmt.Sprintf("%s/check-runs?filter=latest&per_page=100&page=%d", base, page)
		if err := d.ghAPIDecode(ctx, dir, endpoint, &res); err != nil {
			return nil, err
		}
		for _, cr := range res.CheckRuns {
			conclusion := ""
			if cr.Conclusion != nil {
				conclusion = strings.ToUpper(*cr.Conclusion)
			}
			out = append(out, map[string]any{
				"name":        cr.Name,
				"status":      strings.ToUpper(cr.Status),
				"conclusion":  conclusion,
				"startedAt":   restTime(cr.StartedAt),
				"completedAt": restTime(cr.CompletedAt),
				"detailsUrl":  cr.DetailsURL,
			})
		}
		if len(res.CheckRuns) < 100 {
			break
		}
	}
	var st struct {
		Statuses []struct {
			Context   string `json:"context"`
			State     string `json:"state"`
			TargetURL string `json:"target_url"`
		} `json:"statuses"`
	}
	if err := d.ghAPIDecode(ctx, dir, base+"/status", &st); err != nil {
		return nil, err
	}
	for _, s := range st.Statuses {
		out = append(out, map[string]any{
			"context":   s.Context,
			"state":     strings.ToUpper(s.State),
			"targetUrl": s.TargetURL,
		})
	}
	return out, nil
}

type ghRESTUser struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

// restAuthor maps a REST user to a review's or comment's author: GraphQL gives a bot's login without `[bot]`.
func restAuthor(u *ghRESTUser) map[string]any {
	login, isBot := "", false
	if u != nil {
		login = strings.TrimSuffix(u.Login, "[bot]")
		isBot = strings.EqualFold(u.Type, "Bot")
	}
	return map[string]any{"login": login, "is_bot": isBot}
}

const restPagesMax = 100

// restReviews reads a pull request's reviews through REST in gh's review item shape.
func (d *Daemon) restReviews(ctx context.Context, dir, slug, number string) ([]map[string]any, error) {
	out := make([]map[string]any, 0)
	type review struct {
		User              *ghRESTUser `json:"user"`
		AuthorAssociation string      `json:"author_association"`
		Body              string      `json:"body"`
		State             string      `json:"state"`
		SubmittedAt       *time.Time  `json:"submitted_at"`
	}
	base := fmt.Sprintf("repos/%s/pulls/%s/reviews", ghRESTSlug(slug), number)
	for page := 1; page <= restPagesMax; page++ {
		var rows []review
		if err := d.ghAPIDecode(ctx, dir, fmt.Sprintf("%s?per_page=100&page=%d", base, page), &rows); err != nil {
			return nil, err
		}
		for _, r := range rows {
			out = append(out, map[string]any{
				"author":            restAuthor(r.User),
				"authorAssociation": r.AuthorAssociation,
				"body":              r.Body,
				"state":             strings.ToUpper(r.State),
				"submittedAt":       restTime(r.SubmittedAt),
			})
		}
		if len(rows) < 100 {
			break
		}
	}
	return out, nil
}

// restComments reads a pull request's issue comments through REST in gh's comment item shape.
func (d *Daemon) restComments(ctx context.Context, dir, slug, number string) ([]map[string]any, error) {
	out := make([]map[string]any, 0)
	type comment struct {
		User              *ghRESTUser `json:"user"`
		AuthorAssociation string      `json:"author_association"`
		Body              string      `json:"body"`
		CreatedAt         *time.Time  `json:"created_at"`
	}
	base := fmt.Sprintf("repos/%s/issues/%s/comments", ghRESTSlug(slug), number)
	for page := 1; page <= restPagesMax; page++ {
		var rows []comment
		if err := d.ghAPIDecode(ctx, dir, fmt.Sprintf("%s?per_page=100&page=%d", base, page), &rows); err != nil {
			return nil, err
		}
		for _, c := range rows {
			out = append(out, map[string]any{
				"author":            restAuthor(c.User),
				"authorAssociation": c.AuthorAssociation,
				"body":              c.Body,
				"createdAt":         restTime(c.CreatedAt),
			})
		}
		if len(rows) < 100 {
			break
		}
	}
	return out, nil
}
