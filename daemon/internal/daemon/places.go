package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"connectrpc.com/connect"
	"golang.org/x/text/unicode/norm"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/repoarg"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Where a new lead could work: what the apps' "Where?" field lists (ListPlaces) and what starting there would do
// (CheckPlace). Nothing here changes anything; project_start.go does.

const (
	placesMax      = 50
	foundFor       = 30 * time.Second // a look round the home is good for this long: the list is asked for at every key typed
	githubListFor  = 5 * time.Minute
	remoteCheckFor = 20 * time.Second
)

// placeCache keeps the two slow lists between the keys typed in the search box.
type placeCache struct {
	mu        sync.Mutex
	found     map[string]time.Time
	foundAt   time.Time
	github    []*v1.Place
	githubAt  time.Time
	loginAt   time.Time
	login     string
	loginMiss time.Time
	loginBusy bool
}

func homeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}

// shownPath is a path with the home as `~`.
func shownPath(p string) string {
	if home := homeDir(); home != "" && within(p, home) {
		return "~" + strings.TrimPrefix(filepath.Clean(p), filepath.Clean(home))
	}
	return p
}

func hasGit(p string) bool {
	_, err := os.Lstat(filepath.Join(p, ".git"))
	return err == nil
}

func diskPlace(p string) *v1.Place {
	kind := v1.PlaceKind_PLACE_KIND_FOLDER
	if hasGit(p) {
		kind = v1.PlaceKind_PLACE_KIND_REPO
	}
	return &v1.Place{Kind: kind, Path: p, ShownPath: shownPath(p), Name: filepath.Base(p)}
}

// hostRepos are the repos of this host a lead could start in, each with when it was last used and whether the host
// lists it: those of ListProjects and those found round the home, without the daemon's own and the peers' clones.
func (d *Daemon) hostRepos(ctx context.Context) ([]*v1.Place, error) {
	paths, used, _, err := d.projectPaths(ctx)
	if err != nil {
		return nil, err
	}
	d.places.mu.Lock()
	if d.places.found == nil || d.now().Sub(d.places.foundAt) > foundFor {
		if found := findRepos(ctx); ctx.Err() == nil { // one cut short by its caller is not the whole list
			d.places.found, d.places.foundAt = found, d.now()
		}
	}
	found := d.places.found
	d.places.mu.Unlock()
	skip := map[string]bool{}
	peers, err := d.store.Read(ctx).ListPeers("")
	if err != nil {
		return nil, err
	}
	for _, p := range peers {
		skip[filepath.Clean(p.Repo)] = true
	}
	var out []*v1.Place
	add := func(p string, at time.Time, project bool) {
		p = filepath.Clean(p)
		if skip[p] || within(p, d.paths.Dir) || !hasGit(p) {
			return
		}
		skip[p] = true
		pl := diskPlace(p)
		pl.Project = project
		if !at.IsZero() {
			pl.LastUsed = timestamppb.New(at)
		}
		out = append(out, pl)
	}
	for _, p := range paths {
		at := used[filepath.Clean(p)]
		if at.IsZero() {
			at = found[filepath.Clean(p)]
		}
		add(p, at, true)
	}
	for p, at := range found {
		add(p, at, false)
	}
	slices.SortFunc(out, func(a, b *v1.Place) int {
		return cmp.Or(b.LastUsed.AsTime().Compare(a.LastUsed.AsTime()), strings.Compare(a.Path, b.Path))
	})
	return out, nil
}

// matchPlaces keeps the places every word of the query is in, those with all of them in the name first.
func matchPlaces(places []*v1.Place, query string) []*v1.Place {
	words := strings.Fields(strings.ToLower(query))
	has := func(text string) bool {
		text = strings.ToLower(text)
		return !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(text, w) })
	}
	var named, rest []*v1.Place
	for _, p := range places {
		if has(p.Name) {
			named = append(named, p)
		} else if has(cmp.Or(p.ShownPath, p.Owner+"/"+p.Name)) {
			rest = append(rest, p)
		}
	}
	return append(named, rest...)
}

func firstPlaces(places []*v1.Place) []*v1.Place { return places[:min(len(places), placesMax)] }

func isPathQuery(q string) bool {
	return q == "~" || strings.HasPrefix(q, "~/") || strings.HasPrefix(q, `~\`) || filepath.IsAbs(q)
}

// completePath are the folders a path being typed may become: the folder itself, then those in it, or those beside it
// that start the same. Hidden ones only once a dot is typed.
func completePath(q string) []*v1.Place {
	full := expandHome(q)
	dir, prefix := filepath.Dir(full), strings.ToLower(filepath.Base(full))
	var out []*v1.Place
	if last := q[len(q)-1]; q == "~" || os.IsPathSeparator(last) {
		dir, prefix = filepath.Clean(full), ""
		if isDir(dir) && filepath.Dir(dir) != dir && dir != filepath.Clean(homeDir()) {
			out = append(out, diskPlace(dir))
		}
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, e := range ents {
		name := strings.ToLower(e.Name())
		if !strings.HasPrefix(name, prefix) || strings.HasPrefix(name, ".") && !strings.HasPrefix(prefix, ".") {
			continue
		}
		if p := filepath.Join(dir, e.Name()); isDir(p) {
			pl := diskPlace(p)
			if name == prefix {
				out = slices.Insert(out, 0, pl)
			} else {
				out = append(out, pl)
			}
		}
		if len(out) >= placesMax {
			break
		}
	}
	return out
}

// ListPlaces lists where a new lead could work, from one source at a time.
func (d *Daemon) ListPlaces(ctx context.Context, req *connect.Request[v1.ListPlacesRequest]) (*connect.Response[v1.ListPlacesResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	q := strings.TrimSpace(req.Msg.Query)
	if len(q) > 4096 || strings.ContainsRune(q, 0) {
		return nil, invalid("the query is no name or path")
	}
	if req.Msg.Source == v1.PlaceSource_PLACE_SOURCE_GITHUB {
		if isPathQuery(q) {
			return connect.NewResponse(&v1.ListPlacesResponse{}), nil
		}
		repos, problem := d.githubPlaces(ctx)
		// One that is cloned here is listed as the folder it is.
		here := d.clonedFrom(ctx)
		repos = slices.DeleteFunc(slices.Clone(repos), func(p *v1.Place) bool {
			_, host, path, err := cloneSource(p.Url)
			return err == nil && here[cloneKey(host, path)] != nil
		})
		return connect.NewResponse(&v1.ListPlacesResponse{Places: firstPlaces(matchPlaces(repos, q)), Problem: problem}), nil
	}
	if isPathQuery(q) {
		out := &v1.ListPlacesResponse{Places: completePath(q)}
		if full := filepath.Clean(expandHome(q)); len(out.Places) == 0 && !isDir(full) {
			out.Problem = fmt.Sprintf("There is no folder %s", shownPath(full))
		}
		return connect.NewResponse(out), nil
	}
	repos, err := d.hostRepos(ctx)
	if err != nil {
		return nil, err
	}
	if q != "" {
		// A folder without git beside the user's repos is found by its name too; elsewhere, by its path.
		root := d.projectsRoot(ctx, d.store.Read(ctx))
		if ents, err := os.ReadDir(root); err == nil {
			for _, e := range ents {
				if p := filepath.Join(root, e.Name()); e.IsDir() && !strings.HasPrefix(e.Name(), ".") && !hasGit(p) {
					repos = append(repos, diskPlace(p))
				}
			}
		}
	}
	return connect.NewResponse(&v1.ListPlacesResponse{Places: firstPlaces(matchPlaces(repos, q))}), nil
}

// projectsRoot is where clones and new projects go: the first `repos.dir` folder; else the folder that directly
// holds the most of the host's projects (at least two, outside the mesh's and the peers' folders); else ~/projects.
func (d *Daemon) projectsRoot(ctx context.Context, r store.Reader) string {
	if v, err := d.Setting(r, "repos.dir"); err == nil {
		dirs, _ := v.([]any)
		for _, e := range dirs {
			if dir, _ := e.(string); filepath.IsAbs(expandHome(dir)) {
				return nativePath(expandHome(dir))
			}
		}
	}
	count := map[string]int{}
	latest := map[string]time.Time{}
	places, err := d.hostRepos(ctx)
	if err == nil {
		for _, p := range places {
			dir := filepath.Dir(filepath.Clean(p.Path))
			if dir == filepath.Clean(homeDir()) || dir == string(filepath.Separator) {
				continue
			}
			if _, err := d.writeDirsPath(dir); err != nil {
				continue
			}
			count[dir]++
			if t := p.LastUsed.AsTime(); t.After(latest[dir]) {
				latest[dir] = t
			}
		}
	}
	best, bestN := "", 0
	for dir, n := range count {
		if n < 2 {
			continue
		}
		if n > bestN || n == bestN && (latest[dir].After(latest[best]) || latest[dir].Equal(latest[best]) && dir < best) {
			best, bestN = dir, n
		}
	}
	if best != "" {
		return best
	}
	return filepath.Join(homeDir(), "projects")
}

// freeFolder is dir/name, or dir/name-2, … when that is taken on disk or by a start at work.
func (d *Daemon) freeFolder(dir, name string) string {
	p := filepath.Join(dir, name)
	for i := 2; d.folderTaken(p); i++ {
		p = filepath.Join(dir, fmt.Sprintf("%s-%d", name, i))
	}
	return p
}

func (d *Daemon) folderTaken(p string) bool {
	if _, err := os.Lstat(p); err == nil {
		return true
	}
	return d.projectJobs.making(p)
}

var folderNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// folderName is a typed name as a folder's: accents dropped, spaces as dashes. Empty when nothing usable is left.
func folderName(typed string) string {
	var b strings.Builder
	for _, r := range norm.NFD.String(strings.TrimSpace(typed)) {
		switch {
		case r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)) || r == '.' || r == '_' || r == '-':
			b.WriteRune(r)
		case unicode.IsSpace(r):
			b.WriteByte('-')
		}
	}
	name := strings.TrimLeft(b.String(), "._-")
	name = strings.TrimRight(name[:min(len(name), 64)], "._-")
	if !folderNameRE.MatchString(name) {
		return ""
	}
	return name
}

// Words of a first message that name no project, and those a name ends before once it has a word.
var (
	namelessWords = strings.Fields(`a an the i we you me my our your want need would like please can could help let lets to of is it this
		make build create write start develop design code do new simple small little quick some something
		um uma o os as eu quero queria preciso gostaria por favor pode me ajuda de do da faz faca fazer criar crie cria construir novo nova simples`)
	nameEnds = strings.Fields(`for with that which who using in on at so where when and or para com que quem usando em no na e ou onde quando`)
)

// nameOfTask is a folder name for a new project from its first message: "Build a recipe website for my family" is
// recipe-website.
func nameOfTask(task string) string {
	var words []string
	size := 0
	for _, w := range strings.Fields(task) {
		if strings.Contains(w, "://") {
			continue
		}
		ends := strings.ContainsAny(w[len(w)-1:], ".,:;!?")
		w = strings.ToLower(strings.Trim(folderName(w), "._-"))
		switch {
		case w == "" || len(words) == 0 && slices.Contains(nameEnds, w) || slices.Contains(namelessWords, w):
			continue
		case slices.Contains(nameEnds, w) || size+len(w) > 40:
			ends = true
		default:
			words = append(words, w)
			size += len(w) + 1
		}
		if len(words) == 3 || ends && len(words) > 0 {
			break
		}
	}
	return cmp.Or(strings.Join(words, "-"), "new-project")
}

// ── what a place is ──

// placeProblem is why a lead can't start in a place, in words for the user: CheckPlace gives it as its answer.
type placeProblem string

func (p placeProblem) Error() string { return string(p) }

func problem(format string, args ...any) error { return placeProblem(fmt.Sprintf(format, args...)) }

// CheckPlace says what starting in a place would do.
func (d *Daemon) CheckPlace(ctx context.Context, req *connect.Request[v1.CheckPlaceRequest]) (*connect.Response[v1.CheckPlaceResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	m := req.Msg
	name := m.Name
	isNew := m.Path == "" && m.Url == ""
	if isNew && name == "" {
		name = filepath.Base(d.freeFolder(d.projectsRoot(ctx, d.store.Read(ctx)), nameOfTask(m.Task)))
	}
	out := &v1.CheckPlaceResponse{}
	var err error
	out.Place, err = d.resolvePlace(ctx, m.Path, m.Url, name)
	if err == nil {
		switch out.Place.Kind {
		case v1.PlaceKind_PLACE_KIND_REMOTE:
			err = d.checkRemote(ctx, out.Place)
		case v1.PlaceKind_PLACE_KIND_FOLDER:
			out.FirstCommit, _, err = firstCommitOf(ctx, out.Place.Path)
		}
	}
	if isNew {
		out.GithubLogin = d.githubLoginWithin(ctx, githubLoginWait)
		if err == nil && m.Github && out.GithubLogin != "" {
			err = d.githubNameProblem(ctx, out.GithubLogin, out.Place.Name)
		}
	}
	var why placeProblem
	if errors.As(err, &why) {
		out.Problem = string(why)
	} else if err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// resolvePlace reads the place a request names, asking this host alone. With a placeProblem the place is what is known of it.
func (d *Daemon) resolvePlace(ctx context.Context, path, source, name string) (*v1.Place, error) {
	switch {
	case path != "" && source != "":
		return nil, invalid("give a path or a URL, not both")
	case path != "":
		return d.resolveFolder(ctx, path)
	case source != "":
		return d.resolveRemote(ctx, source, name)
	}
	if isPathQuery(strings.TrimSpace(name)) {
		return d.resolveNewPath(ctx, name)
	}
	root := d.projectsRoot(ctx, d.store.Read(ctx))
	p := &v1.Place{Kind: v1.PlaceKind_PLACE_KIND_NEW, Name: folderName(name)}
	if p.Name == "" {
		return p, problem("A name needs a letter or a digit")
	}
	p.Path = filepath.Join(root, p.Name)
	p.ShownPath = shownPath(p.Path)
	if d.folderTaken(p.Path) {
		return p, problem("%s exists already", p.ShownPath)
	}
	return p, nil
}

// resolveNewPath is a new project whose folder was typed as a path: its parent must be a folder outside any repo,
// the last part a name, and the whole a folder a project may be made in.
func (d *Daemon) resolveNewPath(ctx context.Context, typed string) (*v1.Place, error) {
	full := nativePath(filepath.Clean(expandHome(strings.TrimSpace(typed))))
	p := &v1.Place{Kind: v1.PlaceKind_PLACE_KIND_NEW}
	if strings.ContainsRune(full, 0) || !filepath.IsAbs(full) {
		return p, problem("A name needs a letter or a digit")
	}
	parent, base := filepath.Dir(full), folderName(filepath.Base(full))
	if base == "" {
		p.Path, p.ShownPath = full, shownPath(full)
		return p, problem("A name needs a letter or a digit")
	}
	p.Name, p.Path, p.ShownPath = base, filepath.Join(parent, base), shownPath(filepath.Join(parent, base))
	if !isDir(parent) {
		return p, problem("There is no folder %s", shownPath(parent))
	}
	if top, err := gitPath(gitRO(ctx, parent, "rev-parse", "--show-toplevel")); err == nil {
		if home := homeDir(); home == "" || !within(home, top) {
			return p, problem("%s is inside a repo (%s): make the project in its own folder outside it", shownPath(parent), shownPath(top))
		}
	}
	if _, err := d.writeDirsPath(p.Path); err != nil {
		return p, problem("Can't make a project there: %v", err)
	}
	if d.folderTaken(p.Path) {
		return p, problem("%s exists already", p.ShownPath)
	}
	return p, nil
}

func (d *Daemon) resolveFolder(ctx context.Context, path string) (*v1.Place, error) {
	full := nativePath(filepath.Clean(expandHome(strings.TrimSpace(path))))
	if !filepath.IsAbs(full) || strings.ContainsRune(full, 0) {
		return nil, invalid("%q is not an absolute path (or one from ~)", path)
	}
	if d.isGeneral(full) { // the spawn there makes it
		return &v1.Place{Kind: v1.PlaceKind_PLACE_KIND_REPO, Path: full, ShownPath: shownPath(full), Name: "General"}, nil
	}
	if !isDir(full) {
		return &v1.Place{Path: full, ShownPath: shownPath(full), Name: filepath.Base(full)}, problem("There is no folder %s", shownPath(full))
	}
	place := diskPlace(full)
	if within(full, d.paths.Dir) {
		return place, problem("That is agent-mesh's own folder")
	}
	top, err := gitPath(gitRO(ctx, full, "rev-parse", "--show-toplevel"))
	home := homeDir()
	switch {
	case err == nil && (home == "" || !within(home, top)):
		place = diskPlace(top)
		if _, err := gitRO(ctx, top, "rev-parse", "--verify", "-q", "HEAD^{commit}"); err == nil {
			place.Kind = v1.PlaceKind_PLACE_KIND_REPO
			return place, nil
		}
	case err != nil && strings.Contains(err.Error(), "dubious ownership"):
		return place, problem("%s belongs to another user of this computer, so git does not open it", shownPath(full))
	case err != nil && strings.Contains(err.Error(), "work tree"):
		return place, problem("%s is git's own folder: pick the project's", shownPath(full))
	}
	// Its files are about to be committed: never the home, a hidden folder of it or anything that holds keys.
	place.Kind = v1.PlaceKind_PLACE_KIND_FOLDER
	if _, err := d.writeDirsPath(place.Path); err != nil {
		return place, problem("Can't make a project of it: %v", err)
	}
	return place, nil
}

// cloneURLRE is what a place's URL may be: never git's `ext::` (which runs a command), an option or a local path.
var cloneURLRE = regexp.MustCompile(`^(https?://|ssh://)[A-Za-z0-9\[]|^[A-Za-z0-9._][A-Za-z0-9._-]*@[A-Za-z0-9][A-Za-z0-9.-]*:[^:]`)

// cloneSource is a pasted repo as a URL git may clone, with its host and its path there ("owner/repo").
func cloneSource(typed string) (source, host, path string, err error) {
	s := strings.TrimSpace(typed)
	if repoarg.IsOwnerName(s) {
		s = "https://github.com/" + s
	} else if strings.HasPrefix(s, "github.com/") {
		s = "https://" + s
	}
	if len(s) > 1000 || !cloneURLRE.MatchString(s) || strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return "", "", "", problem("That is no repo's URL: paste one that starts with https:// or git@, or owner/repo")
	}
	if strings.Contains(s, "://") {
		u, perr := url.Parse(s)
		if perr != nil || u.Hostname() == "" || strings.HasPrefix(u.Hostname(), "-") || strings.HasPrefix(u.User.Username(), "-") {
			return "", "", "", problem("That is no repo's URL")
		}
		if _, secret := u.User.Password(); secret || u.User != nil && u.Scheme != "ssh" {
			return "", "", "", problem("Take the login out of the URL: it would be kept in the project. This computer's own git login is used")
		}
		host, path = strings.ToLower(u.Hostname()), strings.Trim(u.Path, "/")
		if u.Scheme != "ssh" {
			u.RawQuery, u.Fragment = "", ""
			if host == "github.com" || host == "www.github.com" {
				// A page of the repo names it as well: …/tree/main, …/pull/3.
				host = "github.com"
				if parts := strings.Split(path, "/"); len(parts) > 2 {
					path = strings.Join(parts[:2], "/")
				}
				u.Host, u.Path = host, "/"+strings.TrimSuffix(path, ".git")+".git"
			}
		}
		s = u.String()
	} else {
		login, p, _ := strings.Cut(s, ":")
		_, host, _ = strings.Cut(strings.ToLower(login), "@")
		path = strings.Trim(p, "/")
	}
	path = strings.TrimSuffix(path, ".git")
	if path == "" || host == "github.com" && !repoarg.IsOwnerName(path) {
		return "", "", "", problem("That URL names no repo")
	}
	return s, host, path, nil
}

// originRE finds origin's URL in a .git/config: a submodule's or a fork's upstream is another repo.
var originRE = regexp.MustCompile(`(?m)^\s*\[remote "origin"\][^\[]*?^\s*url\s*=\s*"?([^"\s]+)`)

// clonedFrom are this host's repos by where they were cloned from (cloneKey).
func (d *Daemon) clonedFrom(ctx context.Context) map[string]*v1.Place {
	repos, err := d.hostRepos(ctx)
	if err != nil {
		return nil
	}
	out := map[string]*v1.Place{}
	for _, p := range repos {
		if m := originRE.FindStringSubmatch(smallFile(filepath.Join(p.Path, ".git", "config"))); m != nil {
			if _, host, path, err := cloneSource(m[1]); err == nil && out[cloneKey(host, path)] == nil {
				out[cloneKey(host, path)] = p
			}
		}
	}
	return out
}

func cloneKey(host, path string) string { return host + "/" + strings.ToLower(path) }

func (d *Daemon) resolveRemote(ctx context.Context, typed, name string) (*v1.Place, error) {
	place := &v1.Place{Kind: v1.PlaceKind_PLACE_KIND_REMOTE}
	source, host, path, err := cloneSource(typed)
	if err != nil {
		return place, err
	}
	place.Url = source
	place.Owner = host
	if owner, _, more := strings.Cut(path, "/"); more && host == "github.com" {
		place.Owner = owner
	} else if more {
		place.Owner = host + "/" + owner // an account of the same name elsewhere may be anybody's
	}
	if name == "" {
		if here := d.clonedFrom(ctx)[cloneKey(host, path)]; here != nil {
			return here, nil
		}
	}
	root := d.projectsRoot(ctx, d.store.Read(ctx))
	place.Name = folderName(cmp.Or(name, filepath.Base(path)))
	if place.Name == "" {
		return place, problem("Give the folder a name")
	}
	place.Path = filepath.Join(root, place.Name)
	if d.folderTaken(place.Path) {
		if name != "" {
			return place, problem("%s exists already", shownPath(place.Path))
		}
		place.Path = d.freeFolder(root, place.Name)
	}
	place.ShownPath = shownPath(place.Path)
	return place, nil
}

// ── GitHub ──

type ghPlace struct {
	Name        string    `json:"name"`
	CloneURL    string    `json:"clone_url"`
	Private     bool      `json:"private"`
	Size        int64     `json:"size"` // KiB
	PushedAt    time.Time `json:"pushed_at"`
	Permissions struct {
		Push bool `json:"push"`
	} `json:"permissions"`
	Owner struct {
		Login string `json:"login"`
	} `json:"owner"`
}

func (g ghPlace) fill(p *v1.Place, login string) {
	p.Owner, p.Private, p.Size = g.Owner.Login, g.Private, g.Size*1024
	p.Yours = g.Permissions.Push || login != "" && strings.EqualFold(g.Owner.Login, login)
}

// githubProblem is a failed read of GitHub in a line for the user.
func (d *Daemon) githubProblem(err error) string {
	text := ghErrorText(err)
	switch {
	case errors.Is(err, exec.ErrNotFound):
		return "GitHub's `gh` is not installed on this computer: paste a repo's URL"
	case strings.Contains(text, "gh auth login") || strings.Contains(text, "401"):
		return "`gh` is not signed in on this computer: run `gh auth login`, or paste a repo's URL"
	}
	d.log.Warn("listing the user's GitHub repos", "err", text)
	if ghLooksLimited(err) {
		return "GitHub's limit for this computer is used up for now: try again later, or paste a repo's URL"
	}
	return "Your GitHub repos can't be listed right now: try again later, or paste a repo's URL"
}

// githubPlaces are the repos of the host's `gh` login, the last pushed first.
func (d *Daemon) githubPlaces(ctx context.Context) ([]*v1.Place, string) {
	d.places.mu.Lock()
	list, at := d.places.github, d.places.githubAt
	d.places.mu.Unlock()
	if list != nil && d.now().Sub(at) < githubListFor {
		return list, ""
	}
	list = []*v1.Place{}
	login := d.githubLogin(ctx)
	for page := 1; page <= 3; page++ {
		var rows []ghPlace
		if err := d.ghAPIDecode(ctx, "", fmt.Sprintf("user/repos?sort=pushed&per_page=100&page=%d", page), &rows); err != nil {
			if page > 1 {
				break // the newest are here
			}
			return nil, d.githubProblem(err)
		}
		for _, g := range rows {
			p := &v1.Place{Kind: v1.PlaceKind_PLACE_KIND_REMOTE, Name: g.Name, Url: g.CloneURL}
			g.fill(p, login)
			if !g.PushedAt.IsZero() {
				p.LastUsed = timestamppb.New(g.PushedAt)
			}
			list = append(list, p)
		}
		if len(rows) < 100 {
			break
		}
	}
	d.places.mu.Lock()
	d.places.github, d.places.githubAt = list, d.now()
	d.places.mu.Unlock()
	return list, ""
}

// How long a new-project check waits for `gh`'s login, and how long a miss is remembered so typing doesn't ask again.
const (
	githubLoginWait = 2 * time.Second
	githubMissFor   = 10 * time.Second
)

// githubLogin is the account `gh` is signed in to, "" when it can't be told. It does not cache a miss.
func (d *Daemon) githubLogin(ctx context.Context) string {
	d.places.mu.Lock()
	login, at := d.places.login, d.places.loginAt
	d.places.mu.Unlock()
	if login != "" && d.now().Sub(at) < githubListFor {
		return login
	}
	return d.lookupGithubLogin(ctx)
}

// githubLoginWithin is githubLogin waiting at most wait; still unanswered, the lookup finishes in the background.
func (d *Daemon) githubLoginWithin(ctx context.Context, wait time.Duration) string {
	d.places.mu.Lock()
	login, at, miss, busy := d.places.login, d.places.loginAt, d.places.loginMiss, d.places.loginBusy
	d.places.mu.Unlock()
	if login != "" && d.now().Sub(at) < githubListFor {
		return login
	}
	if login == "" && !miss.IsZero() && d.now().Sub(miss) < githubMissFor || busy {
		return ""
	}
	lctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if login = d.lookupGithubLogin(lctx); login != "" {
		return login
	}
	if lctx.Err() == nil && ctx.Err() == nil {
		// gh answered no (no gh, not signed in): remembered briefly, not for githubListFor.
		d.places.mu.Lock()
		d.places.loginMiss = d.now()
		d.places.mu.Unlock()
		return ""
	}
	d.places.mu.Lock()
	d.places.loginBusy = true
	d.places.mu.Unlock()
	stop := func() {
		d.places.mu.Lock()
		d.places.loginBusy = false
		d.places.mu.Unlock()
	}
	if !d.goBG(func() {
		defer stop()
		base, end := d.stopCtx()
		defer end()
		bctx, bcancel := context.WithTimeout(base, 15*time.Second)
		defer bcancel()
		login := d.lookupGithubLogin(bctx)
		d.places.mu.Lock()
		if login != "" {
			d.places.login, d.places.loginAt, d.places.loginMiss = login, d.now(), time.Time{}
		} else {
			d.places.loginMiss = d.now()
		}
		d.places.mu.Unlock()
	}) {
		stop()
	}
	return ""
}

func (d *Daemon) lookupGithubLogin(ctx context.Context) string {
	var me struct {
		Login string `json:"login"`
	}
	if err := d.ghAPIDecode(ctx, "", "user", &me); err != nil || me.Login == "" {
		return ""
	}
	d.places.mu.Lock()
	d.places.login, d.places.loginAt = me.Login, d.now()
	d.places.mu.Unlock()
	return me.Login
}

// checkRemote asks whether this host can read a repo, and whose it is.
func (d *Daemon) checkRemote(ctx context.Context, place *v1.Place) error {
	_, host, path, err := cloneSource(place.Url)
	if err != nil {
		return err
	}
	if host == "github.com" {
		var g ghPlace
		err := d.ghAPIDecode(ctx, "", "repos/"+path, &g)
		if err == nil {
			g.fill(place, d.githubLogin(ctx))
			return nil
		}
		if strings.Contains(ghErrorText(err), "404") {
			return problem("GitHub has no %s, or this computer's `gh` login can't see it", path)
		}
		// No `gh`, or it can't say: git may still have a login of its own.
	}
	ctx, cancel := context.WithTimeout(ctx, remoteCheckFor)
	defer cancel()
	args := append(d.cloneAuth(ctx, place.Url), "ls-remote", "--", place.Url, "HEAD")
	cmd := proc.CommandContext(ctx, "git", args...) //nolint:gosec // G204: a URL cloneSource passed, after `--`, never through a shell
	cmd.Env = placeCloneEnv(ctx)
	cmd.WaitDelay = 2 * time.Second
	if out, err := cmd.CombinedOutput(); err != nil {
		if ctx.Err() != nil {
			return problem("%s did not answer", host)
		}
		return problem("This computer can't read that repo: %s", gitSaid(string(out), err))
	}
	return nil
}

// placeCloneEnv is the environment of git reading a place's URL: only the transports cloneURLRE takes, never a prompt.
// The user's own ssh command (core.sshCommand, such as ssh.exe under WSL) stays in force.
func placeCloneEnv(ctx context.Context) []string {
	env := append(os.Environ(), "GIT_ALLOW_PROTOCOL=https:http:ssh", "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "SSH_ASKPASS_REQUIRE=never",
		"GCM_INTERACTIVE=never", "LC_ALL=C")
	if os.Getenv("GIT_SSH_COMMAND") == "" && proc.CommandContext(ctx, "git", "config", "--get", "core.sshCommand").Run() != nil {
		env = append(env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
	}
	return env
}

// cloneAuth is git's options that let it use `gh`'s login for a GitHub URL when git has no login of its own there.
func (d *Daemon) cloneAuth(ctx context.Context, source string) []string {
	const site = "https://github.com"
	if !strings.HasPrefix(source, site+"/") {
		return nil
	}
	if out, err := proc.CommandContext(ctx, "git", "config", "--get-urlmatch", "credential.helper", site).Output(); err == nil && strings.TrimSpace(string(out)) != "" {
		return nil
	}
	if d.githubLogin(ctx) == "" {
		return nil
	}
	return []string{"-c", "credential." + site + ".helper=!gh auth git-credential"}
}

// gitSaid is the line of git's output that says what went wrong.
func gitSaid(out string, err error) string {
	said := ""
	for _, line := range strings.FieldsFunc(out, func(r rune) bool { return r == '\n' || r == '\r' }) {
		line = strings.TrimSpace(line)
		for _, p := range []string{"fatal: ", "error: ", "remote: ", "ERROR: "} {
			// The first is the cause; the lines after it are what followed from it.
			if rest, ok := strings.CutPrefix(line, p); ok && rest != "" && said == "" {
				said = rest
			}
		}
		if strings.HasPrefix(line, "ssh: ") || strings.Contains(line, "Permission denied") || strings.Contains(line, "Host key verification failed") {
			return line
		}
	}
	return cmp.Or(said, err.Error())
}
