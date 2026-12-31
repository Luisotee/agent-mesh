// Package snapshot records what a worktree holds at a moment and puts files back.
//
// A Store is a bare git repository of the daemon's own, one per project: nothing is written into the user's repository,
// so no push of theirs can carry a snapshot away and no gc of theirs can drop one. Files are stored byte for byte (no
// filter, no line-ending conversion) under one ref per snapshot, `refs/s/<agent>/<unix nanos>-<kind>`. Each agent keeps
// an index of its own, so a later snapshot reads only the files that changed.
//
// Not recorded, and listed on the snapshot so a restore never writes or deletes them: ignored files, files over
// MaxFile, and folders that are repositories of their own.
package snapshot

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// MaxFile is the largest file a snapshot records.
const MaxFile = 10 << 20

// maxSkipped bounds the list of unrecorded paths a snapshot carries.
const maxSkipped = 20000

// Kind says when a snapshot was taken.
type Kind string

const (
	Start Kind = "start" // before a turn
	End   Kind = "end"   // after a turn
	Saved Kind = "saved" // just before files were put back, so that can be undone
	// Restored is what a restore left behind; what differs from the Saved before it is the daemon's own doing.
	Restored Kind = "restored"
	// Begun marks a turn that began with nothing read; it holds what the snapshot before it does.
	Begun Kind = "begun"
)

// Source is the worktree to record or restore.
type Source struct {
	Dir     string   // its root
	Pin     []string // git options that hold git to it, whatever an agent wrote in it
	Exclude string   // the repository's info/exclude file, whose patterns are ignored too
}

// Snapshot is what a worktree held at a moment.
type Snapshot struct {
	ID      string // the commit in the store
	At      time.Time
	Kind    Kind
	Head    string   // the worktree's HEAD commit then, "" before the first commit
	Skipped []string // paths that were there and not recorded; a folder ends in "/"
	// Perms are the permissions of the files that had others than a new file gets, which git doesn't keep.
	Perms map[string]fs.FileMode
}

// Change is a file that differs between two snapshots.
type Change struct {
	Path           string
	Status         byte // 'A' added, 'D' deleted, 'M' modified, 'T' changed type
	Added, Removed int32
	Binary         bool
}

// Exists reports whether a store has been created: the first Take of a project reads every file.
func (s *Store) Exists() bool {
	_, err := os.Stat(filepath.Join(s.dir, "HEAD"))
	return err == nil
}

// Store is one project's snapshots. The caller serialises Take and Restore of one agent.
type Store struct{ dir string }

// At is the store kept in dir; nothing is created until the first Take.
func At(dir string) *Store { return &Store{dir: dir} }

func (s *Store) index(agent string) string { return filepath.Join(s.dir, "index-"+agent) }

// primed reports whether an agent has taken a snapshot here: its next one reads only what changed.
func (s *Store) primed(agent string) bool {
	_, err := os.Stat(s.index(agent))
	return err == nil
}

// count is a number of lines from git; 0 for a binary file's "-".
func count(s string) int32 {
	n, _ := strconv.ParseInt(s, 10, 32)
	return int32(n)
}

func validAgent(agent string) error {
	if agent == "" || strings.ContainsFunc(agent, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_')
	}) {
		return fmt.Errorf("agent id %q is not a name for a ref", agent)
	}
	return nil
}

// env is the daemon's own environment without what would point git somewhere else.
func env(extra ...string) []string {
	out := slices.DeleteFunc(os.Environ(), func(v string) bool {
		return strings.HasPrefix(v, "GIT_") || strings.HasPrefix(v, "AGENT_MESH_")
	})
	out = append(out, "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "GIT_AUTHOR_NAME=agent-mesh", "GIT_AUTHOR_EMAIL=agent-mesh@localhost",
		"GIT_COMMITTER_NAME=agent-mesh", "GIT_COMMITTER_EMAIL=agent-mesh@localhost")
	return append(out, extra...)
}

var fixed = []string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "-c", "core.autocrlf=false", "-c", "core.longpaths=true"}

func run(ctx context.Context, dir string, environ []string, in []byte, args ...string) ([]byte, error) {
	cmd := proc.CommandContext(ctx, "git", args...) //nolint:gosec // G204: git with arguments built here, never a shell
	cmd.Dir, cmd.Env, cmd.WaitDelay = dir, environ, 2*time.Second
	if in != nil {
		cmd.Stdin = bytes.NewReader(in)
	}
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		msg := strings.TrimSpace(errOut.String())
		if len(msg) > 400 {
			msg = msg[:400]
		}
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, msg)
	}
	return out.Bytes(), nil
}

// store runs git on the store alone.
func (s *Store) store(ctx context.Context, in []byte, args ...string) ([]byte, error) {
	return run(ctx, s.dir, env(), in, slices.Concat([]string{"--git-dir=" + s.dir}, fixed, args)...)
}

// tree runs git on the store with a worktree and an agent's index.
func (s *Store) tree(ctx context.Context, dir, agent string, in []byte, args ...string) ([]byte, error) {
	return run(ctx, dir, env("GIT_INDEX_FILE="+s.index(agent)), in, slices.Concat([]string{"--git-dir=" + s.dir, "--work-tree=" + dir}, fixed, args)...)
}

// theirs reads the user's repository. It writes nothing there.
func theirs(ctx context.Context, src Source, args ...string) ([]byte, error) {
	return run(ctx, src.Dir, env("GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL="), nil, slices.Concat([]string{"-C", src.Dir}, fixed, src.Pin, args)...)
}

func (s *Store) create(ctx context.Context) error {
	if _, err := os.Stat(filepath.Join(s.dir, "HEAD")); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.dir), 0o700); err != nil {
		return err
	}
	if _, err := run(ctx, filepath.Dir(s.dir), env(), nil, "init", "--quiet", "--bare", s.dir); err != nil {
		return err
	}
	if err := os.Chmod(s.dir, 0o700); err != nil { //nolint:gosec // G302: a folder, the owner's alone
		return err
	}
	if err := os.MkdirAll(filepath.Join(s.dir, "info"), 0o700); err != nil {
		return err
	}
	// Above any .gitattributes of the worktree: the bytes as they are, and no program run over them.
	return os.WriteFile(filepath.Join(s.dir, "info", "attributes"), []byte("* -text -filter -ident -working-tree-encoding\n"), 0o600)
}

func split(out []byte) []string {
	var names []string
	for n := range strings.SplitSeq(string(out), "\x00") {
		if n != "" {
			names = append(names, n)
		}
	}
	return names
}

func joined(names []string) []byte {
	var b bytes.Buffer
	for _, n := range names {
		b.WriteString(n)
		b.WriteByte(0)
	}
	return b.Bytes()
}

// Take records what src holds now for an agent.
func (s *Store) Take(ctx context.Context, agent string, src Source, kind Kind, at time.Time) (Snapshot, error) {
	var none Snapshot
	if err := validAgent(agent); err != nil {
		return none, err
	}
	if err := s.create(ctx); err != nil {
		return none, err
	}
	// A git stopped halfway leaves its lock; the caller holds the agent, so no other git is at this index.
	_ = os.Remove(s.index(agent) + ".lock")
	exclude, err := os.ReadFile(src.Exclude)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return none, err
	}
	if have, _ := os.ReadFile(filepath.Join(s.dir, "info", "exclude")); !bytes.Equal(have, exclude) {
		if err := os.WriteFile(filepath.Join(s.dir, "info", "exclude"), exclude, 0o600); err != nil {
			return none, err
		}
	}

	// What their index tracks is recorded although a pattern may ignore it.
	first := !s.primed(agent)
	var tracked []byte
	if first {
		tracked, err = theirs(ctx, src, "ls-files", "-z", "--cached")
	} else {
		tracked, err = theirs(ctx, src, "ls-files", "-z", "--cached", "--ignored", "--exclude-standard")
	}
	if err != nil {
		return none, err
	}
	list := []string{"ls-files", "-z", "--others", "--exclude-standard"}
	if !first {
		list = append(list, "--modified", "--deleted")
	}
	changed, err := s.tree(ctx, src.Dir, agent, nil, list...)
	if err != nil {
		return none, err
	}
	var add, drop, skipped []string
	ignoredNow := map[string]bool{}
	if !first {
		// Recorded before a pattern came to ignore it: it leaves the record, unless their index tracks it.
		mine, err := s.tree(ctx, src.Dir, agent, nil, "ls-files", "-z", "--cached", "--ignored", "--exclude-standard")
		if err != nil {
			return none, err
		}
		theirsIgnored := map[string]bool{}
		for _, n := range split(tracked) {
			theirsIgnored[n] = true
		}
		for _, n := range split(mine) {
			if !theirsIgnored[n] {
				ignoredNow[n], drop = true, append(drop, n)
			}
		}
	}
	links := map[string]bool{} // folders on the way to a path: whether each is a link
	underLink := func(n string) bool {
		for i := range len(n) - 1 {
			if n[i] != '/' {
				continue
			}
			link, seen := links[n[:i]]
			if !seen {
				info, err := os.Lstat(filepath.Join(src.Dir, filepath.FromSlash(n[:i])))
				link = err == nil && info.Mode()&fs.ModeSymlink != 0
				links[n[:i]] = link
			}
			if link {
				return true
			}
		}
		return false
	}
	names := append(split(tracked), split(changed)...)
	slices.Sort(names)
	for _, n := range slices.Compact(names) {
		if ignoredNow[n] {
			continue
		}
		info, err := os.Lstat(filepath.Join(src.Dir, filepath.FromSlash(n)))
		switch {
		case underLink(n):
			drop = append(drop, n)
		case strings.HasSuffix(n, "/"):
			skipped = append(skipped, n) // a repository of its own
		case err != nil:
			add = append(add, n) // gone: --remove takes it out
		case info.IsDir():
			if _, err := os.Lstat(filepath.Join(src.Dir, filepath.FromSlash(n), ".git")); err == nil {
				skipped = append(skipped, n+"/") // a submodule
			} else {
				drop = append(drop, n) // a folder where a file was
			}
		case info.Mode().IsRegular() && info.Size() > MaxFile:
			skipped, drop = append(skipped, n), append(drop, n)
		case info.Mode().IsRegular() || info.Mode()&fs.ModeSymlink != 0:
			add = append(add, n)
		}
	}
	if len(drop) > 0 {
		if _, err := s.tree(ctx, src.Dir, agent, joined(drop), "update-index", "--force-remove", "-z", "--stdin"); err != nil {
			return none, err
		}
	}
	// --replace: a file may have become a folder, or a folder a file.
	if _, err := s.tree(ctx, src.Dir, agent, joined(add), "update-index", "--add", "--remove", "--replace", "-z", "--stdin"); err != nil {
		return none, err
	}
	ignored, err := s.tree(ctx, src.Dir, agent, nil, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		return none, err
	}
	skipped = append(skipped, split(ignored)...)
	if len(skipped) > maxSkipped {
		return none, fmt.Errorf("%d files here are ignored or too large to record, more than the %d a snapshot can list", len(skipped), maxSkipped)
	}
	head, _ := theirs(ctx, src, "rev-parse", "-q", "--verify", "HEAD")
	out, err := s.tree(ctx, src.Dir, agent, nil, "write-tree")
	if err != nil {
		_ = os.Remove(s.index(agent)) // an index that no tree can be written from: the next snapshot reads everything
		return none, err
	}
	perms, err := s.perms(ctx, src.Dir, agent)
	if err != nil {
		return none, err
	}
	snap := Snapshot{At: at, Kind: kind, Head: strings.TrimSpace(string(head)), Skipped: skipped, Perms: perms}
	var msg strings.Builder
	// The time too: two of the same files are still two commits.
	fmt.Fprintf(&msg, "snapshot\n\nat %d\nhead %s\n", at.UnixNano(), snap.Head)
	for _, p := range skipped {
		fmt.Fprintf(&msg, "skip %s\n", strconv.Quote(p))
	}
	for _, p := range slices.Sorted(maps.Keys(perms)) {
		fmt.Fprintf(&msg, "perm %o %s\n", perms[p], strconv.Quote(p))
	}
	commit, err := s.store(ctx, []byte(msg.String()), "commit-tree", strings.TrimSpace(string(out)), "-F", "-")
	if err != nil {
		return none, err
	}
	snap.ID = strings.TrimSpace(string(commit))
	// What the index names, held for gc, which does not read this index, whatever becomes of the snapshot's own ref.
	if _, err := s.store(ctx, nil, "update-ref", "refs/i/"+agent, snap.ID); err != nil {
		return none, err
	}
	return snap, s.ref(ctx, agent, kind, at, snap.ID)
}

// Mark records that a turn began at `at` where nothing was read for it: a Start or a mark since the last turn's end says
// otherwise, one taken a moment after `at` included.
func (s *Store) Mark(ctx context.Context, agent string, at time.Time) error {
	snaps, err := s.List(ctx, agent)
	if err != nil {
		return err
	}
	var newest string
	opened := false
	for _, snap := range snaps {
		switch {
		case snap.Kind == End && !snap.At.After(at):
			opened = false
		case snap.Kind == Start || snap.Kind == Begun:
			opened = true
		}
		if !snap.At.After(at) {
			newest = snap.ID
		}
	}
	if opened || newest == "" {
		return nil
	}
	return s.ref(ctx, agent, Begun, at, newest)
}

// CloseTurn records the end of a turn that ended at `ended` as what the next turn's first snapshot holds, where one was
// taken before the end could be; it reports whether there was one.
func (s *Store) CloseTurn(ctx context.Context, agent string, ended time.Time) (bool, error) {
	snaps, err := s.List(ctx, agent)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(snaps, func(snap Snapshot) bool { return snap.Kind == Start && snap.At.After(ended) })
	if i < 0 {
		return false, nil
	}
	return true, s.ref(ctx, agent, End, snaps[i].At.Add(-time.Nanosecond), snaps[i].ID)
}

func (s *Store) ref(ctx context.Context, agent string, kind Kind, at time.Time, commit string) error {
	_, err := s.store(ctx, nil, "update-ref", fmt.Sprintf("refs/s/%s/%d-%s", agent, at.UnixNano(), kind), commit)
	return err
}

// note reads what a snapshot's message says of it.
func note(message []byte) Snapshot {
	snap := Snapshot{Perms: map[string]fs.FileMode{}}
	for line := range strings.SplitSeq(string(message), "\n") {
		switch word, rest, _ := strings.Cut(line, " "); word {
		case "head":
			snap.Head = rest
		case "skip":
			if p, err := strconv.Unquote(rest); err == nil {
				snap.Skipped = append(snap.Skipped, p)
			}
		case "perm":
			mode, quoted, _ := strings.Cut(rest, " ")
			perm, err := strconv.ParseUint(mode, 8, 32)
			if p, uerr := strconv.Unquote(quoted); err == nil && uerr == nil {
				snap.Perms[p] = fs.FileMode(perm).Perm()
			}
		}
	}
	return snap
}

// perms reads the permissions of every recorded file that differ from a new file's: git keeps none but whether it is a
// program, and a change of them alone is not one it lists.
func (s *Store) perms(ctx context.Context, dir, agent string) (map[string]fs.FileMode, error) {
	usual, err := s.newFile()
	if err != nil {
		return nil, err
	}
	out, err := s.tree(ctx, dir, agent, nil, "ls-files", "-z", "--cached")
	if err != nil {
		return nil, err
	}
	perms := map[string]fs.FileMode{}
	for _, n := range split(out) {
		info, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(n)))
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		want := usual
		if info.Mode()&0o100 == 0 { // not a program
			want &^= 0o111
		}
		if info.Mode().Perm() != want {
			perms[n] = info.Mode().Perm()
		}
	}
	return perms, nil
}

// newFile is the permissions a new program gets here, as the umask cuts them.
func (s *Store) newFile() (fs.FileMode, error) {
	probe := filepath.Join(s.dir, "umask")
	_ = os.Remove(probe)
	f, err := os.OpenFile(probe, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o777) //nolint:gosec // G302: what the umask leaves of it is what is asked
	if err != nil {
		return 0, err
	}
	info, err := f.Stat()
	if err = errors.Join(err, f.Close(), os.Remove(probe)); err != nil {
		return 0, err
	}
	return info.Mode().Perm(), nil
}

// List is an agent's snapshots, oldest first, without what their messages say (Head, Skipped, Perms: Read). A message names
// every skipped path and unusual permission, a megabyte in a big folder, and every turn's end lists hundreds of snapshots.
func (s *Store) List(ctx context.Context, agent string) ([]Snapshot, error) {
	if err := validAgent(agent); err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(s.dir, "HEAD")); err != nil {
		return nil, nil
	}
	out, err := s.store(ctx, nil, "for-each-ref", "--format=%(refname:lstrip=3) %(objectname)", "refs/s/"+agent+"/")
	if err != nil {
		return nil, err
	}
	var snaps []Snapshot
	for line := range strings.Lines(string(out)) {
		name, id, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		nanos, kind, ok := strings.Cut(name, "-")
		n, err := strconv.ParseInt(nanos, 10, 64)
		if !ok || err != nil {
			continue
		}
		snaps = append(snaps, Snapshot{ID: id, At: time.Unix(0, n), Kind: Kind(kind)})
	}
	slices.SortFunc(snaps, func(a, b Snapshot) int { return a.At.Compare(b.At) })
	return snaps, nil
}

// Read is a listed snapshot with what its message says: what a restore from it needs.
func (s *Store) Read(ctx context.Context, snap Snapshot) (Snapshot, error) {
	out, err := s.store(ctx, nil, "cat-file", "commit", snap.ID)
	if err != nil {
		return Snapshot{}, err
	}
	_, message, _ := bytes.Cut(out, []byte("\n\n")) // after the commit's own header
	full := note(message)
	full.ID, full.At, full.Kind = snap.ID, snap.At, snap.Kind
	return full, nil
}

// Diff is the files that differ between two snapshots, by path.
func (s *Store) Diff(ctx context.Context, from, to string) ([]Change, error) {
	raw, err := s.store(ctx, nil, "diff-tree", "-r", "-z", "--no-renames", "--raw", from, to)
	if err != nil {
		return nil, err
	}
	var changes []Change
	at := map[string]int{}
	fields := split(raw)
	for i := 0; i+1 < len(fields); i += 2 {
		meta := strings.Fields(fields[i])
		if len(meta) < 5 {
			continue
		}
		at[fields[i+1]] = len(changes)
		changes = append(changes, Change{Path: fields[i+1], Status: meta[4][0]})
	}
	if len(changes) == 0 {
		return nil, nil
	}
	num, err := s.store(ctx, nil, "diff-tree", "-r", "-z", "--no-renames", "--numstat", from, to)
	if err != nil {
		return nil, err
	}
	for _, line := range split(num) {
		f := strings.SplitN(line, "\t", 3)
		if len(f) != 3 {
			continue
		}
		i, ok := at[f[2]]
		if !ok {
			continue
		}
		if f[0] == "-" {
			changes[i].Binary = true
			continue
		}
		changes[i].Added = count(f[0])
		changes[i].Removed = count(f[1])
	}
	return changes, nil
}

// Touched is the paths that differ within any of the pairs of snapshots.
func (s *Store) Touched(ctx context.Context, pairs [][2]Snapshot) (map[string]bool, error) {
	touched := map[string]bool{}
	if len(pairs) == 0 {
		return touched, nil
	}
	var in strings.Builder
	for _, p := range pairs {
		in.WriteString(p[1].ID + " " + p[0].ID + "\n") // a commit and the one to compare it with
	}
	out, err := s.store(ctx, []byte(in.String()), "diff-tree", "--stdin", "-r", "-z", "--no-renames", "--name-only", "--no-commit-id")
	if err != nil {
		return nil, err
	}
	for _, name := range split(out) {
		touched[name] = true
	}
	return touched, nil
}

// Covered reports whether a list of unrecorded paths holds p, a folder above it, or something inside it.
func Covered(skipped []string, p string) bool {
	return slices.ContainsFunc(skipped, func(s string) bool {
		if strings.HasSuffix(s, "/") && strings.HasPrefix(p+"/", s) {
			return true
		}
		return s == p || strings.HasPrefix(s, p+"/")
	})
}

type entry struct {
	mode, id string
}

func (s *Store) entries(ctx context.Context, commit string) (map[string]entry, error) {
	out, err := s.store(ctx, nil, "ls-tree", "-r", "-z", "--full-tree", commit)
	if err != nil {
		return nil, err
	}
	m := map[string]entry{}
	for _, line := range split(out) {
		meta, name, ok := strings.Cut(line, "\t")
		if f := strings.Fields(meta); ok && len(f) == 3 {
			m[name] = entry{mode: f[0], id: f[2]}
		}
	}
	return m, nil
}

// Restore makes each of paths in src what it was in target: written, or deleted where it was not there. `now` must be a
// snapshot of src just taken: nothing it could not record is touched, so whatever is overwritten can be put back. The
// paths left alone are returned.
func (s *Store) Restore(ctx context.Context, src Source, target, now Snapshot, paths []string) (left []string, err error) {
	want, err := s.entries(ctx, target.ID)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(src.Dir) // no path, and no link in one, leads out of the worktree
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var write []string
	for _, p := range paths {
		if !filepath.IsLocal(p) || slices.ContainsFunc(strings.Split(p, "/"), func(part string) bool { return strings.EqualFold(part, ".git") }) {
			left = append(left, p)
			continue
		}
		if _, ok := want[p]; ok {
			write = append(write, p)
			continue
		}
		// Deletions go first: a folder may have to make way for a file.
		if Covered(target.Skipped, p) || Covered(now.Skipped, p) || linked(root, p) {
			left = append(left, p)
			continue
		}
		info, err := root.Lstat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil || info.IsDir():
			left = append(left, p)
		default:
			if err := root.Remove(p); err != nil {
				return left, err
			}
			for d := path.Dir(p); d != "." && root.Remove(d) == nil; d = path.Dir(d) {
			}
		}
	}
	write = slices.DeleteFunc(write, func(p string) bool {
		skip := Covered(now.Skipped, p) || want[p].mode == "160000"
		if skip {
			left = append(left, p)
		}
		return skip
	})
	if len(write) == 0 {
		return left, nil
	}

	var ids strings.Builder
	for _, p := range write {
		ids.WriteString(want[p].id + "\n")
	}
	cmd := proc.CommandContext(ctx, "git", "--git-dir="+s.dir, "cat-file", "--batch") //nolint:gosec // G204: fixed arguments
	cmd.Env, cmd.Stdin = env(), strings.NewReader(ids.String())
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return left, err
	}
	if err := cmd.Start(); err != nil {
		return left, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, pipe)
		_ = cmd.Wait()
	}()
	blobs := bufio.NewReader(pipe)
	for _, p := range write {
		header, err := blobs.ReadString('\n')
		if err != nil {
			return left, err
		}
		f := strings.Fields(header)
		if len(f) != 3 {
			return left, fmt.Errorf("the snapshot's copy of %s is missing", p)
		}
		size, err := strconv.ParseInt(f[2], 10, 64)
		if err != nil || size > MaxFile {
			return left, fmt.Errorf("the snapshot's copy of %s has an unreadable size", p)
		}
		data := make([]byte, size+1) // and the newline after it
		if _, err := io.ReadFull(blobs, data); err != nil {
			return left, err
		}
		// A folder that is a link now would take the file to wherever it points.
		if linked(root, p) || put(root, p, want[p].mode, target.Perms[p], data[:size]) != nil {
			left = append(left, p)
		}
	}
	return left, nil
}

// linked reports whether a folder on the way to p is a symbolic link.
func linked(root *os.Root, p string) bool {
	for d := path.Dir(p); d != "."; d = path.Dir(d) {
		if info, err := root.Lstat(d); err == nil && info.Mode()&fs.ModeSymlink != 0 {
			return true
		}
	}
	return false
}

// put writes one file, whole or not at all. One that is there keeps its permissions; one that is gone comes back with
// `was`, where its snapshot noted them.
func put(root *os.Root, p, mode string, was fs.FileMode, data []byte) error {
	if dir := path.Dir(p); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	perm, existed := fs.FileMode(0o666), false // a new file's mode is the umask's to cut
	if info, err := root.Lstat(p); err == nil {
		switch {
		case info.IsDir():
			if err := root.Remove(p); err != nil { // only an empty one
				return err
			}
		case info.Mode().IsRegular():
			perm, existed = info.Mode().Perm(), true
		}
	}
	if !existed && was != 0 {
		perm, existed = was, true
	}
	switch {
	case mode != "120000" && existed && (perm&0o100 != 0) == (mode == "100755"):
		// Its permissions already say what git's mode does.
	case mode == "120000":
		if err := root.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return root.Symlink(string(data), p)
	case mode == "100755":
		perm |= 0o111
	default:
		perm &^= 0o111
	}
	tmp := path.Join(path.Dir(p), ".agent-mesh-restore-"+strconv.FormatInt(time.Now().UnixNano(), 36))
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if existed {
		err = errors.Join(err, f.Chmod(perm)) // as it was, whatever the umask
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = root.Rename(tmp, p)
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}

// Prune drops an agent's snapshots taken before cutoff, and all but the newest `most`.
func (s *Store) Prune(ctx context.Context, agent string, cutoff time.Time, most int) error {
	snaps, err := s.List(ctx, agent)
	if err != nil {
		return err
	}
	var del strings.Builder
	for i, snap := range snaps {
		if snap.At.Before(cutoff) || len(snaps)-i > most {
			fmt.Fprintf(&del, "delete refs/s/%s/%d-%s\n", agent, snap.At.UnixNano(), snap.Kind)
		}
	}
	if del.Len() == 0 {
		return nil
	}
	_, err = s.store(ctx, []byte(del.String()), "update-ref", "--stdin")
	return err
}

// Drop removes one snapshot.
func (s *Store) Drop(ctx context.Context, agent string, snap Snapshot) error {
	if err := validAgent(agent); err != nil {
		return err
	}
	_, err := s.store(ctx, nil, "update-ref", "-d", fmt.Sprintf("refs/s/%s/%d-%s", agent, snap.At.UnixNano(), snap.Kind))
	return err
}

// Forget drops everything of an agent.
func (s *Store) Forget(ctx context.Context, agent string) error {
	if err := s.Prune(ctx, agent, time.Now().Add(time.Hour), 0); err != nil {
		return err
	}
	if s.Exists() {
		if _, err := s.store(ctx, nil, "update-ref", "-d", "refs/i/"+agent); err != nil {
			return err
		}
	}
	for _, f := range []string{s.index(agent), s.index(agent) + ".lock"} {
		if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// Agents is the agents that have snapshots or an index here.
func (s *Store) Agents(ctx context.Context) ([]string, error) {
	if _, err := os.Stat(filepath.Join(s.dir, "HEAD")); err != nil {
		return nil, nil
	}
	out, err := s.store(ctx, nil, "for-each-ref", "--format=%(refname:lstrip=2)", "refs/s/")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for line := range strings.SplitSeq(string(out), "\n") {
		if agent, _, ok := strings.Cut(line, "/"); ok {
			seen[agent] = true
		}
	}
	indexes, err := filepath.Glob(filepath.Join(s.dir, "index-*"))
	if err != nil {
		return nil, err
	}
	for _, f := range indexes {
		seen[strings.TrimSuffix(strings.TrimPrefix(filepath.Base(f), "index-"), ".lock")] = true
	}
	agents := make([]string, 0, len(seen))
	for a := range seen {
		agents = append(agents, a)
	}
	slices.Sort(agents)
	return agents, nil
}

// compactEvery is how often at most a store is compacted: git writes the whole store anew each time.
const compactEvery = 24 * time.Hour

// Compact drops what no snapshot reaches any more. What was written in the last hour stays: a snapshot under way. It does
// nothing while the snapshots are those of the last time, or that was less than a day ago (compactEvery).
func (s *Store) Compact(ctx context.Context) error {
	if !s.Exists() {
		return nil
	}
	mark := filepath.Join(s.dir, "agent-mesh-compacted") // what the refs were, and by its time when
	if info, err := os.Stat(mark); err == nil && time.Since(info.ModTime()).Abs() < compactEvery {
		return nil
	}
	refs, err := s.store(ctx, nil, "for-each-ref", "--format=%(objectname) %(refname)")
	if err != nil {
		return err
	}
	now := fmt.Appendf(nil, "%x\n", sha256.Sum256(refs))
	if had, err := os.ReadFile(mark); err == nil && bytes.Equal(had, now) {
		return nil
	}
	if _, err := s.store(ctx, nil, "gc", "--quiet", "--prune=1.hour.ago"); err != nil {
		return err
	}
	return os.WriteFile(mark, now, 0o600)
}
