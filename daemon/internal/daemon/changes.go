package daemon

import (
	"bytes"
	"context"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
)

// maxChangedFiles bounds the file list of one answer.
const maxChangedFiles = 200

// GetAgentChanges says what an agent's work holds that no remote has yet: the files that differ from the commit its
// branch started at (uncommitted work included), how many files are uncommitted, and the commits no remote branch has. It
// reads only (git with no optional locks), so it never disturbs the agent.
func (d *Daemon) GetAgentChanges(ctx context.Context, req *connect.Request[v1.GetAgentChangesRequest]) (*connect.Response[v1.GetAgentChangesResponse], error) {
	a, err := d.findAgentCrossRun(d.store.Read(ctx), auth.ActorFrom(ctx), req.Msg.Agent)
	if err != nil {
		return nil, err
	}
	out := agentChanges(ctx, a)
	// What archiving would delete, when the caller asks (it walks the worktree): only a worktree on disk has any.
	if req.Msg.WithIgnored && out.Available {
		if st, err := os.Stat(a.Worktree); err == nil && st.IsDir() {
			out.Ignored, out.IgnoredMore = ignoredEntries(ctx, a.Repo, a.Worktree)
		}
	}
	return connect.NewResponse(out), nil
}

// agentChanges is what an agent changed, its files sorted and at most maxChangedFiles of them.
func agentChanges(ctx context.Context, a *v1.Agent) *v1.GetAgentChangesResponse {
	ch := readChanges(ctx, a, false)
	out := ch.answer
	for path, f := range ch.files {
		f.Path = wirePath(path)
		out.Files = append(out.Files, f)
	}
	sort.Slice(out.Files, func(i, j int) bool {
		wi, wj := out.Files[i].Additions+out.Files[i].Deletions, out.Files[j].Additions+out.Files[j].Deletions
		if wi != wj {
			return wi > wj
		}
		return out.Files[i].Path < out.Files[j].Path
	})
	if len(out.Files) > maxChangedFiles {
		out.Files, out.Truncated = out.Files[:maxChangedFiles], true
	}
	return out
}

// changes is an agent's work as git has it.
type changes struct {
	// The answer without its files.
	answer *v1.GetAgentChangesResponse
	// The changed files by path, as git spells it (which need not be UTF-8), and a renamed one's path before.
	files map[string]*v1.ChangedFile
	from  map[string]string
	// Where to diff (the worktree, or the repo when that is gone), and what: the base, and then the branch when it is not on disk.
	dir    string
	target []string
	// git's options before the command (pinWorktree); none in the repo.
	pin []string
}

// ignoreSubmoduleWork is git's option to compare a submodule by its commit alone.
const ignoreSubmoduleWork = "--ignore-submodules=dirty"

// wirePath is a path as an answer carries it: a proto string must be UTF-8.
func wirePath(path string) string { return strings.ToValidUTF8(path, "\uFFFD") }

// readChanges reads an agent's worktree, or, when that is gone (archived), its branch in the repo. git looks for uncommitted work
// inside a submodule by running itself there, with that repo's config and filters: `shallow` leaves that work out, for a caller
// that shows none of it. Archiving needs it.
func readChanges(ctx context.Context, a *v1.Agent, shallow bool) *changes {
	a = onItsBranch(ctx, a)
	out := &v1.GetAgentChangesResponse{}
	ch := &changes{answer: out}
	unreadable := func(why string) *changes { return &changes{answer: &v1.GetAgentChangesResponse{Reason: why}} }
	if a.Peer || a.Repo == "" || a.Worktree == "" || a.Branch == "" {
		return unreadable("it has no worktree of its own")
	}
	base := a.BaseCommit
	dir, tip := a.Worktree, "HEAD"
	onDisk := true
	if st, err := os.Stat(a.Worktree); err != nil || !st.IsDir() {
		onDisk = false
		// Archived, or removed by hand: the branch is still in the repo.
		if _, err := gitRO(ctx, a.Repo, "rev-parse", "--verify", "-q", "refs/heads/"+a.Branch+"^{commit}"); err != nil {
			return unreadable("its worktree and its branch are gone")
		}
		dir, tip = a.Repo, "refs/heads/"+a.Branch
		out.Reason = "its worktree is not on disk: showing its branch"
	}
	if base == "" {
		base = defaultBaseRO(ctx, a.Repo)
	}
	var pin []string
	if onDisk {
		var err error
		if pin, err = pinWorktree(ctx, a.Repo, dir); err != nil {
			return unreadable("its worktree can't be read: " + clip(wirePath(firstLine(err.Error())), 300))
		}
	}
	// What git can't read is not "nothing": a count that fails makes the answer unavailable, so nothing is archived on a guess.
	var err1, err2 error
	out.Commits, err1 = countCommits(ctx, dir, pin, base+".."+tip)
	out.Unpushed, err2 = countCommits(ctx, dir, pin, tip, "--not", base, "--remotes")
	if err1 != nil || err2 != nil {
		return unreadable("git could not count its commits (is its base commit gone?)")
	}
	out.Available = true
	files := map[string]*v1.ChangedFile{}
	ch.files, ch.dir, ch.pin = files, dir, pin
	// Against the commit the branch started at: what the branch changed, and what is uncommitted on top of it.
	diffTarget := []string{base}
	if !onDisk {
		diffTarget = []string{base, tip}
	}
	ch.target = diffTarget
	var inside []string
	if shallow {
		inside = []string{ignoreSubmoduleWork}
		// As trackedDiff compares: what counts as text decides what a large file was renamed from.
		pin = append(pin[:len(pin):len(pin)], bigFiles...)
	}
	diffTarget = append(diffTarget[:len(diffTarget):len(diffTarget)], "--")
	if raw, _, _, err := gitRORaw(ctx, dir, slices.Concat(pin, []string{"diff", "--numstat", "-z", "-M"}, inside, diffTarget)...); err == nil {
		for _, f := range parseNumstat(string(raw)) {
			files[f.Path] = f
		}
	}
	nameStatus := func(renames string) ([]byte, error) {
		raw, _, _, err := gitRORaw(ctx, dir, slices.Concat(pin, []string{"diff", "--name-status", "-z", renames}, inside, diffTarget)...)
		return raw, err
	}
	raw, err := nameStatus("-M")
	if err != nil {
		raw, err = nameStatus("--no-renames") // needs no file contents, which a partial clone may lack: the files without counts
	}
	if err == nil {
		var statuses map[string]string
		statuses, ch.from = parseNameStatus(string(raw))
		for path, status := range statuses {
			if files[path] == nil {
				files[path] = &v1.ChangedFile{Path: path}
			}
			files[path].Status = status
		}
	}
	if onDisk {
		raw, _, _, err := gitRORaw(ctx, dir, slices.Concat(pin, []string{"status", "--porcelain=v1", "-z", "--untracked-files=all"}, inside)...)
		if err != nil {
			return unreadable("git could not read its worktree's status")
		}
		var unknown []*v1.ChangedFile
		for path, xy := range parseStatus(string(raw)) {
			out.Uncommitted++
			f := files[path]
			if f == nil {
				// Not in the diff against the base: a new file git doesn't know, or one a commit changed and the working tree put
				// back (still uncommitted, and tracked).
				f = &v1.ChangedFile{Path: path, Status: statusWord(xy)}
				files[path] = f
				if f.Status == "untracked" {
					unknown = append(unknown, f)
				}
			}
			f.Uncommitted = true
		}
		countNew(dir, unknown)
	}
	for _, f := range files {
		if f.Status == "" {
			f.Status = "modified"
		}
	}
	return ch
}

// The files git doesn't know are read to be counted, on every look: each up to newFileCounted, all together up to
// newFilesRead. One past either counts no line.
const (
	newFileCounted = 4 << 20
	newFilesRead   = 16 << 20
)

// countNew gives the files git doesn't know their lines, which no diff of git's counts.
func countNew(worktree string, files []*v1.ChangedFile) {
	root, err := os.OpenRoot(worktree)
	if err != nil {
		return
	}
	defer root.Close()
	// The same files are counted each time, whatever the order they came in.
	slices.SortFunc(files, func(a, b *v1.ChangedFile) int { return strings.Compare(a.Path, b.Path) })
	left := int64(newFilesRead)
	for _, f := range files {
		if left <= 0 {
			return
		}
		most := min(left, newFileCounted)
		// A binary file is known by its head: the rest of it is not read.
		head := min(most+1, binaryLook)
		_, body, err := readNew(root, f.Path, head)
		binary := bytes.IndexByte(body, 0) >= 0
		if err == nil && !binary && int64(len(body)) == head && head <= most {
			_, body, err = readNew(root, f.Path, most+1)
		}
		left -= int64(len(body))
		if err != nil || binary || int64(len(body)) > most {
			continue
		}
		lines := bytes.Count(body, []byte("\n"))
		if len(body) > 0 && body[len(body)-1] != '\n' {
			lines++
		}
		f.Additions = int32Clamped(lines)
	}
}

func countCommits(ctx context.Context, dir string, pin []string, args ...string) (int32, error) {
	s, err := gitRO(ctx, dir, slices.Concat(pin, []string{"rev-list", "--count"}, args)...)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(s)
	return int32Clamped(n), err
}

// parseNumstat reads `git diff --numstat -z`: `<added>\t<deleted>\t<path>\0`, and for a rename `<a>\t<d>\t\0<old>\0<new>\0`.
// A binary file has `-` for both counts.
func parseNumstat(raw string) []*v1.ChangedFile {
	var out []*v1.ChangedFile
	parts := strings.Split(raw, "\x00")
	for i := 0; i < len(parts); i++ {
		rec := parts[i]
		if rec == "" {
			continue
		}
		cols := strings.SplitN(rec, "\t", 3)
		if len(cols) < 3 {
			continue
		}
		path := cols[2]
		if path == "" && i+2 < len(parts) { // a rename: the old path, then the new one
			path = parts[i+2]
			i += 2
		}
		add, _ := strconv.Atoi(cols[0])
		del, _ := strconv.Atoi(cols[1])
		out = append(out, &v1.ChangedFile{Path: path, Additions: int32Clamped(add), Deletions: int32Clamped(del)})
	}
	return out
}

// parseNameStatus reads `git diff --name-status -z`: `<status>\0<path>\0`, a rename or copy `R<score>\0<old>\0<new>\0`:
// each path's status, and a renamed one's path before.
func parseNameStatus(raw string) (out, from map[string]string) {
	out, from = map[string]string{}, map[string]string{}
	parts := strings.Split(raw, "\x00")
	for i := 0; i+1 < len(parts); i++ {
		st := parts[i]
		if st == "" {
			continue
		}
		word := map[byte]string{'A': "added", 'M': "modified", 'D': "deleted", 'R': "renamed", 'C': "added", 'T': "modified"}[st[0]]
		if word == "" {
			word = "modified"
		}
		if st[0] == 'R' || st[0] == 'C' {
			if i+2 >= len(parts) {
				break
			}
			out[parts[i+2]] = word
			if st[0] == 'R' {
				from[parts[i+2]] = parts[i+1]
			}
			i += 2
			continue
		}
		out[parts[i+1]] = word
		i++
	}
	return out, from
}

// statusWord is the word for a porcelain status pair: "??" untracked, else by its first letter that is set.
func statusWord(xy string) string {
	if xy == "??" {
		return "untracked"
	}
	for _, c := range []byte{xy[1], xy[0]} {
		switch c {
		case 'D':
			return "deleted"
		case 'A':
			return "added"
		case 'R':
			return "renamed"
		}
	}
	return "modified"
}

// parseStatus reads `git status --porcelain=v1 -z`: the paths with uncommitted changes, and each one's status pair.
func parseStatus(raw string) map[string]string {
	out := map[string]string{}
	parts := strings.Split(raw, "\x00")
	for i := 0; i < len(parts); i++ {
		rec := parts[i]
		if len(rec) < 4 {
			continue
		}
		xy, path := rec[:2], rec[3:]
		out[path] = xy
		if xy[0] == 'R' || xy[0] == 'C' {
			i++ // the rename's source follows
		}
	}
	return out
}
