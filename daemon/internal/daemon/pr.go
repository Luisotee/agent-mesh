package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
)

// prInfo is a pull request as a review needs it: its head commit, local in the repo.
type prInfo struct {
	Number  int32
	URL     string
	Head    string // the full commit id
	HeadRef string
	BaseRef string
	Base    string // the merge base of head and baseRef, full id, when known
	Title   string
	Body    string
	// Show is the command that shows the change: a git diff from the merge base when that is known, else git's.
	Show string
}

func short(sha string) string {
	if len(sha) > 9 {
		return sha[:9]
	}
	return sha
}

// ghBinary is the gh CLI: tests point Binaries["gh"] at a fake. The daemon only ever runs gh reads (`pr view`,
// `pr list`, `api`): it never posts or changes anything on GitHub.
func (d *Daemon) ghBinary() string {
	if b := d.rt.cfg.Binaries["gh"]; b != "" {
		return b
	}
	if pathList := d.cliBaseEnv()["PATH"]; pathList != "" {
		if bin, ok := lookPath("gh", pathList); ok {
			return bin
		}
	}
	return "gh"
}

// prStateCache holds a PR-state read (title, body, refs) for prTTL; a title, body or base-branch edit made
// meanwhile shows on the next read after the TTL. The head is in the key, so a new push reads at once.
type prStateCache struct {
	out []byte
	at  time.Time
}

func (d *Daemon) cachedPRState(key string, now time.Time) ([]byte, bool) {
	d.prs.stateMu.Lock()
	defer d.prs.stateMu.Unlock()
	e, ok := d.prs.states[key]
	if !ok || now.Sub(e.at) >= prTTL {
		return nil, false
	}
	return e.out, true
}

func (d *Daemon) cachePRState(key string, now time.Time, out []byte) {
	d.prs.stateMu.Lock()
	defer d.prs.stateMu.Unlock()
	if d.prs.states == nil {
		d.prs.states = map[string]prStateCache{}
	}
	for k, e := range d.prs.states {
		if now.Sub(e.at) >= prTTL {
			delete(d.prs.states, k)
		}
	}
	d.prs.states[key] = prStateCache{out: append([]byte(nil), out...), at: now}
}

// prStateKey names a PR's cached state: the repo slug (the directory when it has no GitHub remote) and the
// PR number at the head the state was read for.
func prStateKey(slug, repo string, number int32, head string) string {
	if slug == "" {
		slug = repo
	}
	return strings.ToLower(slug) + "#" + strconv.Itoa(int(number)) + "@" + head
}

// prStateErr reports a PR-state read error the way resolvePR does, passing a spent-budget error (with its
// reset time) through unchanged.
func prStateErr(err error, ref, repo string) error {
	var ce *connect.Error
	if errors.As(err, &ce) {
		return err
	}
	return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("gh pr view %s in %s: %s", ref, repo, ghErrorText(err)))
}

// resolvePR reads a pull request (its number in the repo, or its URL) and makes its head commit local, so a
// reviewer's worktree can start on it and a re-review can diff against an earlier head. A fetch that fails
// is an error: a reviewer on another commit would review the wrong code. A bare number resolves against the
// checkout's own GitHub remote (its branch's, else origin), not gh's default remote detection, so a fork
// checkout with origin (the fork) and upstream (the mirror) reviews the PR of the remote it works on.
// The head comes from git (`ls-remote` on the PR's ref, no API budget); the PR state is read through gh pr view
// with the REST fallback (ghread.go), cached in memory per slug#number@head for prTTL.
func (d *Daemon) resolvePR(ctx context.Context, repo, ref string) (*prInfo, error) {
	return d.resolvePRBase(ctx, repo, ref, 0)
}

// resolvePRBase is resolvePR for a caller that takes a base branch fetched up to baseAge ago.
func (d *Daemon) resolvePRBase(ctx context.Context, repo, ref string, baseAge time.Duration) (*prInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	trim := strings.TrimSpace(ref)
	remotes := githubRepos(ctx, repo)

	var number int32
	var slug string
	bare := false
	if n, err := strconv.ParseInt(trim, 10, 32); err == nil && n > 0 && strconv.FormatInt(n, 10) == trim {
		bare = true
		number = int32(n)
	} else if m := prRepoRE.FindStringSubmatch(trim); m != nil {
		slug = m[1]
		if n, err := strconv.ParseInt(m[2], 10, 32); err == nil { // out of int32 range: stays 0, an unknown number
			number = int32(n)
		}
	}
	known := bare || number > 0

	fetchRemote := ""
	if known {
		if slug != "" {
			for name, have := range remotes {
				if strings.EqualFold(have, slug) {
					fetchRemote = name
					break
				}
			}
		} else if len(remotes) > 0 {
			branch, _ := git(ctx, repo, "branch", "--show-current")
			if rn := prRemote(ctx, repo, branch, remotes); rn != "" {
				fetchRemote = rn
				slug = remotes[rn]
			}
		}
	}

	type state struct {
		Number      int32  `json:"number"`
		URL         string `json:"url"`
		HeadRefOid  string `json:"headRefOid"`
		HeadRefName string `json:"headRefName"`
		BaseRefName string `json:"baseRefName"`
		Title       string `json:"title"`
		Body        string `json:"body"`
	}
	const fields = "number,url,headRefOid,headRefName,baseRefName,title,body"

	// lsPRHead reads the PR's head from git's refs/pull/<n>/head on remote: no API budget and no shared
	// FETCH_HEAD race between concurrent asks. Only a remote known to host the PR's repo is used; for a PR of
	// another repo (a URL whose slug matches no remote) `<remote>`'s ref is a different PR's head.
	lsPRHead := func(remote string, n int32) string {
		if remote == "" {
			return ""
		}
		o, err := git(ctx, repo, "ls-remote", remote, fmt.Sprintf("refs/pull/%d/head", n))
		if err != nil {
			return ""
		}
		if f := strings.Fields(o); len(f) > 0 {
			return f[0]
		}
		return ""
	}

	var st state
	var out []byte
	var head string
	if known {
		// Title/body/refs are PR state (gh, else REST); git's PR ref on a remote that hosts the PR's repo is
		// the cache key before the read and the head only when gh gave none (a fresh answer's headRefOid wins:
		// the ref can lag a push).
		lsHead := lsPRHead(fetchRemote, number)
		if lsHead != "" {
			if cached, ok := d.cachedPRState(prStateKey(slug, repo, number, lsHead), d.nowTime()); ok {
				out = cached
			}
		}
		fresh := false
		if out == nil {
			ghRef := trim
			if bare {
				ghRef = strconv.Itoa(int(number))
			}
			args := []string{"pr", "view", ghRef, "--json", fields}
			if bare && slug != "" {
				args = append(args[:2], append([]string{"--repo", slug}, args[2:]...)...)
			}
			var err error
			out, err = d.ghPRJSON(ctx, repo, args, func(ctx context.Context) ([]byte, error) {
				return d.restPRJSON(ctx, repo, slug, strconv.Itoa(int(number)), ghFields(args))
			})
			if err != nil {
				return nil, prStateErr(err, ref, repo)
			}
			fresh = true
		}
		if err := json.Unmarshal(out, &st); err != nil || st.Number == 0 {
			return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("gh pr view %s: unexpected answer %q", ref, strings.TrimSpace(string(out))))
		}
		head = st.HeadRefOid
		if head == "" {
			head = lsHead
		}
		if fresh && head != "" {
			d.cachePRState(prStateKey(slug, repo, number, head), d.nowTime(), out)
		}
	} else {
		args := []string{"pr", "view", trim, "--json", fields}
		var err error
		out, err = d.ghPRJSON(ctx, repo, args, func(ctx context.Context) ([]byte, error) {
			return d.restPRJSONRef(ctx, repo, trim, ghFields(args))
		})
		if err != nil {
			return nil, prStateErr(err, ref, repo)
		}
		if err := json.Unmarshal(out, &st); err != nil || st.Number == 0 {
			return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("gh pr view %s: unexpected answer %q", ref, strings.TrimSpace(string(out))))
		}
		number = st.Number
		slug = githubRepoOf(st.URL)
		for name, have := range remotes {
			if slug != "" && strings.EqualFold(have, slug) {
				fetchRemote = name
				break
			}
		}
		head = st.HeadRefOid
		if head == "" {
			head = lsPRHead(fetchRemote, number)
		}
		if head != "" {
			d.cachePRState(prStateKey(slug, repo, number, head), d.nowTime(), out)
		}
	}

	if head == "" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("gh pr view %s in %s: unexpected answer %q", ref, repo, strings.TrimSpace(string(out))))
	}
	pr := &prInfo{Number: st.Number, URL: st.URL, Head: head, HeadRef: st.HeadRefName, BaseRef: st.BaseRefName, Title: st.Title, Body: st.Body}
	if pr.URL == "" {
		pr.URL = "#" + strconv.Itoa(int(pr.Number))
	}
	if slug := githubRepoOf(pr.URL); slug != "" {
		for name, have := range remotes {
			if strings.EqualFold(have, slug) {
				fetchRemote = name
				break
			}
		}
	}
	if fetchRemote == "" {
		fetchRemote = "origin"
	}
	if err := fetchCommit(ctx, repo, pr.Head, fetchRemote, pr.Number); err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	}
	pr.Show = "git diff " + fetchRemote + "..." + short(pr.Head)
	if pr.BaseRef != "" {
		if plainRef(pr.BaseRef) { // a ref shown as a shell command is only plain text: no `$(...)`
			pr.Show = "git diff " + fetchRemote + "/" + pr.BaseRef + "..." + short(pr.Head)
		}
		d.fetchBase(ctx, repo, fetchRemote, pr.BaseRef, baseAge) // best effort: the merge base needs it
		if mb, err := git(ctx, repo, "merge-base", pr.Head, fetchRemote+"/"+pr.BaseRef); err == nil && mb != "" {
			pr.Base = mb
			pr.Show = "git diff " + short(mb) + ".." + short(pr.Head)
		}
	}
	return pr, nil
}

// baseFetch is one base branch's last fetch.
type baseFetch struct {
	turn chan struct{} // holds one value while a fetch runs; it guards at
	at   time.Time     // when the last one that worked began
}

// fetchBase fetches a base branch unless that was done at most age ago. Several PRs of a repo are looked at together:
// a caller that waited for another's fetch, begun after it asked, takes that one.
func (d *Daemon) fetchBase(ctx context.Context, repo, remote, branch string, age time.Duration) {
	need := d.nowTime().Add(-age)
	key := strings.Join([]string{repo, remote, branch}, "\x00")
	d.prs.baseMu.Lock()
	b := d.prs.bases[key]
	if b == nil {
		b = &baseFetch{turn: make(chan struct{}, 1)}
		if d.prs.bases == nil {
			d.prs.bases = map[string]*baseFetch{}
		}
		d.prs.bases[key] = b
	}
	d.prs.baseMu.Unlock()
	select {
	case b.turn <- struct{}{}:
		defer func() { <-b.turn }()
	case <-ctx.Done():
		return
	}
	if !b.at.IsZero() && !b.at.Before(need) {
		return
	}
	began := d.nowTime()
	if _, err := git(ctx, repo, "fetch", "--quiet", remote, branch); err == nil {
		b.at = began
	}
}

// ensureOriginHead points `origin/HEAD` at the PR's base branch when the repo has none: the security review
// (Claude's `/security-review` and the bundled skill alike) runs `git log origin/HEAD...` and fails without it (live, 2026-12-03: a repo made by
// `git init` and `git remote add`, or cloned while its remote was empty, has no such ref; a clone of a hosted repo
// does). Best effort, never over a value the repo already has, and only a ref: no file or config of the user's changes.
func ensureOriginHead(ctx context.Context, repo string, pr *prInfo) {
	if pr.BaseRef == "" || !plainRef(pr.BaseRef) {
		return
	}
	if _, err := git(ctx, repo, "symbolic-ref", "-q", "refs/remotes/origin/HEAD"); err == nil {
		return
	}
	_, _ = git(ctx, repo, "remote", "set-head", "origin", pr.BaseRef)
}

// fetchCommit makes a commit available in the repo: by its id, else by the PR's head ref, fetched from the
// remote the PR belongs to (its URL's slug matched against the checkout's GitHub remotes, else the bare-number
// remote, else origin).
func fetchCommit(ctx context.Context, repo, sha, remote string, number int32) error {
	have := func() bool { _, err := git(ctx, repo, "cat-file", "-e", sha+"^{commit}"); return err == nil }
	if have() {
		return nil
	}
	_, _ = git(ctx, repo, "fetch", "--quiet", remote, sha)
	if have() {
		return nil
	}
	if _, err := git(ctx, repo, "fetch", "--quiet", remote, fmt.Sprintf("pull/%d/head", number)); err != nil {
		return fmt.Errorf("the PR's head %s is not in %s and could not be fetched: %v", short(sha), repo, err)
	}
	if !have() {
		return fmt.Errorf("the PR's head %s is not in %s after fetching pull/%d/head", short(sha), repo, number)
	}
	return nil
}

// narrowSince reports whether `last` is an ancestor of `head` with no merge commits between them: then
// `git diff last head` holds exactly the fixes since, and a reviewer may read only that.
func narrowSince(ctx context.Context, repo, last, head string) bool {
	if last == "" {
		return false
	}
	if _, err := git(ctx, repo, "merge-base", "--is-ancestor", last, head); err != nil {
		return false
	}
	merges, err := git(ctx, repo, "rev-list", "--merges", last+".."+head)
	return err == nil && merges == ""
}
