package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Luisotee/agent-mesh/daemon/internal/auth"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

const (
	projectBranches = 40  // branches listed for a project
	projectLimit    = 300 // projects listed
	projectPRs      = "30"
	projectGit      = 8 // repos asked of git at once
)

// ListProjects lists the repos work can start in (not the scratch repos of the setup agent and of the super projects):
// the git folders directly under the `repos.dir` folders, those of `projects.shown`, and every repo an agent has worked in, each with its default branch and branches (from git, no network). With `repo` set it is that
// one of those, fetched from its origin first, with its open pull requests read from GitHub (the workspace dialog
// starts from one): a read-only device gets the refs last fetched and no pull requests, and only for a listed repo.
func (d *Daemon) ListProjects(ctx context.Context, req *connect.Request[v1.ListProjectsRequest]) (*connect.Response[v1.ListProjectsResponse], error) {
	actor := auth.ActorFrom(ctx)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	paths, used, inDir, err := d.projectPaths(ctx)
	if err != nil {
		return nil, err
	}
	// The scratch repos of the setup agent and of the super projects are the daemon's own, not projects of the user's:
	// the apps show the setup chat and the groups themselves.
	if req.Msg.Repo == "" {
		paths = slices.DeleteFunc(paths, func(p string) bool { return d.isSetupFolder(p) || d.isGroupFolder(p) })
	}
	// A look round the home is the user's own: a read-only device reads only what the host lists already.
	var found map[string]time.Time
	if req.Msg.Find && req.Msg.Repo == "" && actor.GetClass() != v1.ActorClass_ACTOR_CLASS_READ_ONLY_DEVICE {
		found = findRepos(ctx)
		for p := range found {
			paths = append(paths, p)
		}
	}
	// With `repo`, that one project, by the path the list gives it when it is listed (git's resolved top may differ
	// through a symlink). A read-only device reads only listed projects, and updates nothing: it gets the refs last
	// fetched and no pull requests (they come from GitHub). A device (the user) may name any repo on the host, and a
	// root too: they get fresh refs, so a branch or a PR's head they pick is there to start from (a failed fetch is not
	// an error: the refs last fetched are listed). With `quick` neither: it only says whether the repo is one.
	fetch := false
	if repo := expandHome(req.Msg.Repo); repo != "" {
		top, err := d.repoTop(ctx, repo)
		if err != nil {
			return nil, err
		}
		readOnly := actor.GetClass() == v1.ActorClass_ACTOR_CLASS_READ_ONLY_DEVICE
		if i := slices.IndexFunc(paths, func(p string) bool { return sameDir(p, top) }); i >= 0 {
			top = paths[i]
		} else if readOnly {
			return nil, notFound("%s is not one of the projects the host lists (`mesh projects`)", repo)
		}
		paths = []string{top}
		if fetch = !readOnly && !req.Msg.Quick; fetch {
			fctx, stop := context.WithTimeout(ctx, 15*time.Second)
			_, _ = git(fctx, top, "fetch", "--quiet", "origin")
			stop()
		}
	}
	seen := map[string]bool{}
	var uniq []string
	for _, p := range paths {
		if !seen[p] {
			seen[p] = true
			uniq = append(uniq, p)
		}
	}
	sort.Slice(uniq, func(i, j int) bool {
		a, b := used[uniq[i]], used[uniq[j]]
		if a.Equal(b) {
			a, b = found[uniq[i]], found[uniq[j]]
		}
		return a.After(b) || (a.Equal(b) && strings.ToLower(filepath.Base(uniq[i])) < strings.ToLower(filepath.Base(uniq[j])))
	})
	if len(uniq) > projectLimit {
		uniq = uniq[:projectLimit]
	}
	out := make([]*v1.Project, len(uniq))
	sem := make(chan struct{}, projectGit)
	var wg sync.WaitGroup
	for i, p := range uniq {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			pm, _ := d.projectMode(d.store.Read(ctx), p)
			pr := &v1.Project{Path: p, Name: filepath.Base(p), InReposDir: inDir[p], Mode: pm}
			if t, ok := used[p]; ok {
				pr.LastUsed = timestamppb.New(t)
			}
			pr.DefaultBranch, pr.Branches = projectBranchesOf(ctx, p)
			if fetch {
				pr.PullRequests = d.projectPullRequests(ctx, p)
			}
			out[i] = pr
		}()
	}
	wg.Wait()
	// A path that stopped being a repo (git found no branches and no default) is still listed: the folder is there.
	return connect.NewResponse(&v1.ListProjectsResponse{Projects: out}), nil
}

// projectPaths are the repos work can start in (the list `ListProjects` shows, before it is sorted and cut): the git
// folders under the `repos.dir` folders (`inDir`), the repos of `projects.shown` and every repo an agent worked in, with when each was last used.
func (d *Daemon) projectPaths(ctx context.Context) (paths []string, used map[string]time.Time, inDir map[string]bool, err error) {
	r := d.store.Read(ctx)
	used = map[string]time.Time{}
	agents, err := r.AllAgents()
	if err != nil {
		return nil, nil, nil, err
	}
	for _, a := range agents {
		if a.Repo != "" {
			if t := a.CreatedAt.AsTime(); t.After(used[filepath.Clean(a.Repo)]) {
				used[filepath.Clean(a.Repo)] = t
			}
		}
	}
	inDir = map[string]bool{}
	dirs, err := d.Setting(r, "repos.dir")
	if err != nil {
		return nil, nil, nil, err
	}
	for _, e := range dirs.([]any) {
		for _, p := range gitFolders(expandHome(e.(string))) {
			inDir[p] = true
			paths = append(paths, p)
		}
	}
	shown, err := d.Setting(r, "projects.shown")
	if err != nil {
		return nil, nil, nil, err
	}
	for _, e := range shown.([]any) {
		paths = append(paths, nativePath(e.(string)))
	}
	for p := range used {
		paths = append(paths, p)
	}
	return paths, used, inDir, nil
}

// gitFolders are the folders directly under dir that are a git repo's top (a `.git` folder, or a file for a worktree).
func gitFolders(dir string) []string {
	dir = nativePath(dir)
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, e.Name(), ".git")); err == nil {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

// projectBranchesOf is a repo's default branch (the remote's HEAD as last fetched) and its newest branches by commit
// date, as refs a worktree can start from: a local branch by its name, the remote's as origin/<name>.
func projectBranchesOf(ctx context.Context, dir string) (string, []string) {
	def := ""
	if ref, err := git(ctx, dir, "symbolic-ref", "-q", "--short", "refs/remotes/origin/HEAD"); err == nil {
		def = strings.TrimPrefix(ref, "origin/")
	}
	out, err := git(ctx, dir, "for-each-ref", "--sort=-committerdate", "--format=%(refname:short)", "refs/heads", "refs/remotes/origin")
	if err != nil {
		return def, nil
	}
	seen := map[string]bool{}
	var branches []string
	for _, line := range strings.Split(out, "\n") {
		b := strings.TrimSpace(line)
		if b == "" || b == "origin" || b == "origin/HEAD" || seen[b] {
			continue
		}
		seen[b] = true
		branches = append(branches, b)
		if len(branches) == projectBranches {
			break
		}
	}
	return def, branches
}

// projectPullRequests are a repo's open pull requests as GitHub says (`gh` infers the repo from the remote); none when
// `gh` can't be run or says nothing usable, so a workspace can still start from a branch.
func (d *Daemon) projectPullRequests(ctx context.Context, dir string) []*v1.ProjectPullRequest {
	args := []string{"pr", "list", "--state", "open", "--json", "number,title,headRefName,url,isDraft,isCrossRepository", "--limit", projectPRs}
	out, err := d.ghPRJSON(ctx, dir, args, func(ctx context.Context) ([]byte, error) {
		limit := 30
		if n, err := strconv.Atoi(projectPRs); err == nil {
			limit = n
		}
		return d.restPRListJSON(ctx, dir, "", "open", "", limit, ghFields(args))
	})
	if err != nil {
		d.log.Debug("project pull requests", "repo", dir, "err", err)
		return nil
	}
	var rows []struct {
		Number      int32  `json:"number"`
		Title       string `json:"title"`
		HeadRefName string `json:"headRefName"`
		URL         string `json:"url"`
		IsDraft     bool   `json:"isDraft"`
		CrossRepo   bool   `json:"isCrossRepository"`
	}
	if json.Unmarshal(out, &rows) != nil {
		return nil
	}
	prs := make([]*v1.ProjectPullRequest, 0, len(rows))
	var forks []int32
	for _, p := range rows {
		prs = append(prs, &v1.ProjectPullRequest{Number: p.Number, Title: p.Title, HeadRef: "origin/" + p.HeadRefName, Url: p.URL, Draft: p.IsDraft, CrossRepository: p.CrossRepo})
		if p.CrossRepo {
			forks = append(forks, p.Number)
		}
	}
	// A fork's branch is not a ref of the repo's remote: GitHub keeps every PR's head at `pull/<n>/head` of the base
	// repo, so those are fetched (one call) into `refs/pull/<n>/head`, which `base` of SpawnAgent takes like a branch.
	// A fork PR whose head could not be fetched has no head_ref: it can't be started from.
	fetched := fetchForkPullHeads(ctx, dir, forks)
	for _, pr := range prs {
		if pr.CrossRepository {
			pr.HeadRef = fetched[pr.Number]
		}
	}
	return prs
}

// forkPullRefsMax caps how many fork pull requests have their heads fetched in one listing.
const forkPullRefsMax = 20

// forkPullRef is the local ref a fork pull request's head is fetched into.
func forkPullRef(n int32) string { return fmt.Sprintf("refs/pull/%d/head", n) }

// fetchForkPullHeads fetches the heads of pull requests from forks from the repo's origin and returns the ref each one
// is at (a number absent from the result could not be fetched).
func fetchForkPullHeads(ctx context.Context, dir string, numbers []int32) map[int32]string {
	if len(numbers) == 0 {
		return nil
	}
	if len(numbers) > forkPullRefsMax {
		numbers = numbers[:forkPullRefsMax]
	}
	args := []string{"fetch", "--quiet", "origin"}
	for _, n := range numbers {
		args = append(args, fmt.Sprintf("+pull/%d/head:%s", n, forkPullRef(n)))
	}
	fctx, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	// A failed fetch is not all or nothing: a head that is already there from an earlier listing still stands.
	_, _ = git(fctx, dir, args...)
	got := map[int32]string{}
	for _, n := range numbers {
		if _, err := git(ctx, dir, "rev-parse", "--verify", "--quiet", forkPullRef(n)+"^{commit}"); err == nil {
			got[n] = forkPullRef(n)
		}
	}
	return got
}
