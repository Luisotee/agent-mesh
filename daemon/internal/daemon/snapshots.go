package daemon

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/snapshot"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Snapshots of agents' worktrees (internal/snapshot), taken around each turn so their files can be taken back.

const (
	// snapshotWait is how long a turn waits for the snapshot before it; snapshotLong is what one behind it gets (a
	// project's first reads every file).
	snapshotWait = 2 * time.Second
	snapshotLong = 2 * time.Minute
	// snapshotsKept is how many of an agent's snapshots are kept.
	snapshotsKept = 500
	// entrySlack is how much later than its prompt a turn's first snapshot may be: the prompt's time is when it was sent.
	entrySlack = snapshotWait + time.Second
)

// recorded is where one agent's files are recorded, and the worktree they are read from.
type recorded struct {
	store *snapshot.Store
	src   snapshot.Source
}

func (d *Daemon) snapshotDir() string { return filepath.Join(d.paths.Dir, "snapshots") }

// recordedFiles is where an agent's files are recorded; the error says why they are not, in words for the user.
func (d *Daemon) recordedFiles(ctx context.Context, r store.Reader, a *v1.Agent) (recorded, error) {
	var none recorded
	switch {
	case !d.settingOn(r, "rewind.files", true):
		return none, errors.New("recording files is turned off (the rewind.files setting)")
	case isAdopted(a):
		return none, errors.New("the files of your own session are not recorded")
	case a.Worktree == "":
		return none, errors.New("it has no folder")
	}
	if home, err := os.UserHomeDir(); err == nil && sameDir(home, a.Worktree) {
		return none, errors.New("its folder is your home folder, which is not recorded")
	}
	notGit := errors.New("its folder is not the top of a git repository")
	if top, err := gitRO(ctx, a.Worktree, "rev-parse", "--show-toplevel"); err != nil || !sameDir(top, a.Worktree) {
		return none, notGit
	}
	repo := cmp.Or(a.Repo, a.Worktree)
	pin, err := pinWorktree(ctx, repo, a.Worktree)
	if err != nil {
		return none, err
	}
	common, err := gitRO(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return none, notGit
	}
	sum := sha256.Sum256([]byte(common)) // as git prints it: the name of a store that exists already
	return recorded{
		store: snapshot.At(filepath.Join(d.snapshotDir(), hex.EncodeToString(sum[:8])+".git")),
		src:   snapshot.Source{Dir: a.Worktree, Pin: pin, Exclude: filepath.Join(common, "info", "exclude")},
	}, nil
}

// lockFiles holds an agent's snapshots: one git at its index at a time.
func (d *Daemon) lockFiles(ctx context.Context, agentID string) (unlock func(), err error) {
	v, _ := d.snapLocks.LoadOrStore(agentID, make(chan struct{}, 1))
	ch := v.(chan struct{})
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// turnOver reports whether an agent in this state is between turns, so what its folder holds is no turn's work under way.
func turnOver(s v1.AgentState) bool {
	return atPrompt(s) || s == v1.AgentState_AGENT_STATE_EXITED || s == v1.AgentState_AGENT_STATE_RETIRED
}

// turnMayStart reports whether a turn can begin from this state.
func turnMayStart(s v1.AgentState) bool {
	return turnOver(s) || s == v1.AgentState_AGENT_STATE_STARTING
}

// markTurn records that a turn began at `at` without a snapshot of its own (a CLI that reports a typed prompt late, a
// snapshot that took too long): what changes up to its end is the agent's.
func (d *Daemon) markTurn(agentID string, at time.Time) {
	d.recordBehind(agentID, func(ctx context.Context, rec recorded, _ *v1.Agent) error {
		return rec.store.Mark(ctx, agentID, at)
	})
}

// recordFilesLater takes one behind the caller: an agent's start and its turns' ends, `ended` being when.
func (d *Daemon) recordFilesLater(agentID string, ended time.Time) {
	d.recordBehind(agentID, func(ctx context.Context, rec recorded, a *v1.Agent) error {
		// The next turn may have begun already: its first snapshot is then what this one ended with.
		if closed, err := rec.store.CloseTurn(ctx, agentID, ended); err != nil || closed || !turnMayStart(a.State) {
			return err
		}
		_, err := rec.store.Take(ctx, agentID, rec.src, snapshot.End, d.now())
		return err
	})
}

// recordBehind runs do on an agent's snapshots behind the caller, in the order asked for.
func (d *Daemon) recordBehind(agentID string, do func(context.Context, recorded, *v1.Agent) error) {
	d.goBG(func() {
		stop, cancelStop := d.stopCtx()
		defer cancelStop()
		ctx, cancel := context.WithTimeout(stop, snapshotLong)
		defer cancel()
		unlock, err := d.lockFiles(ctx, agentID)
		if err != nil {
			return
		}
		defer unlock()
		r := d.store.Read(ctx)
		a, err := r.GetAgent(agentID)
		if err != nil {
			return
		}
		rec, err := d.recordedFiles(ctx, r, a)
		if err != nil {
			return
		}
		if err := do(ctx, rec, a); err != nil && stop.Err() == nil {
			d.log.Warn("recording an agent's files", "agent", a.Name, "err", err)
		}
	})
}

// recordTurnStart takes the snapshot before a turn. The turn waits for it snapshotWait at most and goes on without one.
// A project's first reads every file, so it is left to a turn's end; an agent's first mostly fits in the wait. forget drops
// the snapshot again, for a prompt that did not go out.
func (d *Daemon) recordTurnStart(ctx context.Context, a *v1.Agent) (forget func()) {
	forget = func() {}
	ctx, cancel := context.WithTimeout(ctx, snapshotWait)
	defer cancel()
	rec, err := d.recordedFiles(ctx, d.store.Read(ctx), a)
	if err != nil {
		return forget
	}
	unlock, err := d.lockFiles(ctx, a.Id)
	if err != nil {
		return forget
	}
	defer unlock()
	if !rec.store.Exists() {
		return forget
	}
	snap, err := rec.store.Take(ctx, a.Id, rec.src, snapshot.Start, d.now())
	if err != nil {
		d.log.Warn("recording an agent's files before a turn", "agent", a.Name, "err", err)
		return forget
	}
	ctx = context.WithoutCancel(ctx)
	return func() {
		if err := rec.store.Drop(ctx, a.Id, snap); err != nil {
			d.log.Debug("dropping the snapshot of a turn that did not begin", "agent", a.Name, "err", err)
		}
	}
}

// targetSnapshot is the snapshot of what the files held as the prompt sent at `at` began; approximate when none was taken
// then, and it is the last one before.
func targetSnapshot(snaps []snapshot.Snapshot, at time.Time) (i int, approximate, ok bool) {
	end := -1
	for i, s := range snaps {
		if s.Kind == snapshot.End && s.At.Before(at) {
			end = i
		}
	}
	start := -1
	for i := end + 1; i < len(snaps) && !snaps[i].At.After(at.Add(entrySlack)); i++ {
		switch {
		case snaps[i].Kind != snapshot.Start:
		case snaps[i].At.Before(at.Add(-entrySlack)):
			start = i // the turn the prompt was sent into
		default:
			// Taken as the prompt was sent. The first such: the daemon records before it types and the CLI's hook records
			// again, and a short turn's successor may start within the slack.
			return i, false, true
		}
	}
	if start >= 0 {
		return start, true, true
	}
	return max(end, 0), true, end >= 0
}

// betweenTurns is the stretches from one snapshot to the next in which no turn of the agent's ran: what changed in them
// is someone else's. snaps ends with the state now.
func betweenTurns(snaps []snapshot.Snapshot, working bool) [][2]snapshot.Snapshot {
	var out [][2]snapshot.Snapshot
	open := false
	for i, s := range snaps {
		if i > 0 {
			prev := snaps[i-1]
			// Two starts far apart are a turn whose end was missed, and so is one still open on an agent at rest.
			turn := open && (s.Kind != snapshot.Start || prev.Kind != snapshot.Start || s.At.Sub(prev.At) <= time.Minute) &&
				(i < len(snaps)-1 || working)
			restore := prev.Kind == snapshot.Saved && s.Kind == snapshot.Restored // the daemon's own doing
			if !turn && !restore {
				out = append(out, [2]snapshot.Snapshot{prev, s})
			}
		}
		switch s.Kind {
		case snapshot.Start, snapshot.Begun:
			open = true
		case snapshot.End:
			open = false
		}
	}
	return out
}

// fileRewind is what taking an agent's files back would change. It holds the agent's snapshots until unlock.
type fileRewind struct {
	rec         recorded
	target, now snapshot.Snapshot
	// files would go back; kept also changed between the agent's turns, and stay unless included.
	files, kept []*v1.RewindFile
	approximate bool
	unlock      func()
}

// paths is the files that go back.
func (f *fileRewind) paths() []string {
	paths := make([]string, len(f.files))
	for i, file := range f.files {
		paths[i] = file.Path
	}
	return paths
}

// filesBusy is why an agent's files can't be written now, or nil.
func (d *Daemon) filesBusy(ctx context.Context, r store.Reader, a *v1.Agent, rec recorded) error {
	gitDir, err := gitRO(ctx, rec.src.Dir, slices.Concat(rec.src.Pin, []string{"rev-parse", "--absolute-git-dir"})...)
	if err != nil {
		return err
	}
	for _, name := range []string{"MERGE_HEAD", "rebase-merge", "rebase-apply", "CHERRY_PICK_HEAD", "REVERT_HEAD"} {
		if _, err := os.Lstat(filepath.Join(gitDir, name)); err == nil {
			return errors.New("a merge or rebase is under way in its folder")
		}
	}
	all, err := r.AllAgents()
	if err != nil {
		return err
	}
	for _, o := range all {
		if o.Id != a.Id && o.Worktree != "" && !stopped(o) && !atPrompt(o.State) && sameDir(o.Worktree, a.Worktree) {
			return fmt.Errorf("%s is working in the same folder", o.Name)
		}
	}
	return nil
}

// holdFiles holds an agent's snapshots to write its files, and has plan work out what would change from those it has.
// The error says why files can't go back, in words for the user.
func (d *Daemon) holdFiles(ctx context.Context, a *v1.Agent, plan func(context.Context, *fileRewind, []snapshot.Snapshot) error) (*fileRewind, error) {
	ctx, cancel := context.WithTimeout(ctx, snapshotLong)
	defer cancel()
	r := d.store.Read(ctx)
	rec, err := d.recordedFiles(ctx, r, a)
	if err != nil {
		return nil, err
	}
	if err := d.filesBusy(ctx, r, a, rec); err != nil {
		return nil, err
	}
	unlock, err := d.lockFiles(ctx, a.Id)
	if err != nil {
		return nil, err
	}
	f := &fileRewind{rec: rec, unlock: unlock}
	snaps, err := rec.store.List(ctx, a.Id)
	if err == nil {
		err = plan(ctx, f, snaps)
	}
	if err != nil {
		unlock()
		return nil, err
	}
	return f, nil
}

// planFiles works out what taking an agent's files back to before the prompt sent at `at` would change, from a snapshot
// of the worktree taken now. include names files to take back although they changed between turns too.
func (d *Daemon) planFiles(ctx context.Context, a *v1.Agent, at time.Time, include []string) (*fileRewind, error) {
	return d.holdFiles(ctx, a, func(ctx context.Context, f *fileRewind, snaps []snapshot.Snapshot) error {
		i, approximate, ok := targetSnapshot(snaps, at)
		if !ok {
			return errors.New("its files were not recorded that far back")
		}
		f.approximate = approximate
		var err error
		if f.target, err = f.rec.store.Read(ctx, snaps[i]); err != nil {
			return err
		}
		if f.now, err = f.rec.store.Take(ctx, a.Id, f.rec.src, snapshot.Saved, d.now()); err != nil {
			return err
		}
		others, err := f.rec.store.Touched(ctx, betweenTurns(append(snaps[i:], f.now), !stopped(a) && !atPrompt(a.State)))
		if err != nil {
			return err
		}
		changes, err := f.rec.store.Diff(ctx, f.target.ID, f.now.ID)
		if err != nil {
			return err
		}
		f.split(changes, others, include)
		return nil
	})
}

// turnsSince reports whether an agent began a turn after t, as far as the record of its files tells.
func (d *Daemon) turnsSince(ctx context.Context, a *v1.Agent, t time.Time) bool {
	rec, err := d.recordedFiles(ctx, d.store.Read(ctx), a)
	if err != nil {
		return false
	}
	snaps, err := rec.store.List(ctx, a.Id)
	return err == nil && slices.ContainsFunc(snaps, func(s snapshot.Snapshot) bool {
		return (s.Kind == snapshot.Start || s.Kind == snapshot.Begun) && s.At.After(t)
	})
}

// split sorts changed files into those that go back and those kept for having changed between turns.
func (f *fileRewind) split(changes []snapshot.Change, others map[string]bool, include []string) {
	for _, c := range changes {
		// Ignored, too large or a repository of its own at either end: not the record's to write.
		if snapshot.Covered(f.target.Skipped, c.Path) || snapshot.Covered(f.now.Skipped, c.Path) {
			continue
		}
		file := &v1.RewindFile{Path: c.Path, Added: c.Added, Removed: c.Removed,
			Binary: c.Binary, Created: c.Status == 'A', Deleted: c.Status == 'D'}
		if others[c.Path] && !slices.Contains(include, c.Path) {
			f.kept = append(f.kept, file)
		} else {
			f.files = append(f.files, file)
		}
	}
}

// commitsSince counts the branch's commits made since head, and those of them a remote has.
func commitsSince(ctx context.Context, rec recorded, head string) (all, pushed int32) {
	if head == "" {
		return 0, 0
	}
	count := func(extra ...string) int32 {
		out, err := gitRO(ctx, rec.src.Dir, slices.Concat(rec.src.Pin, []string{"rev-list", "--count", head + "..HEAD"}, extra)...)
		n, perr := strconv.ParseInt(strings.TrimSpace(out), 10, 32)
		if err != nil || perr != nil {
			return 0
		}
		return int32(n)
	}
	all = count()
	return all, max(all-count("--not", "--remotes"), 0)
}

// forgetSnapshots drops the snapshots of agents that are gone and those past rewind.keep_days.
func (d *Daemon) forgetSnapshots(ctx context.Context, apply bool) []*v1.HousekeepingItem {
	r := d.store.Read(ctx)
	days, err := d.settingInt(r, "rewind.keep_days")
	if err != nil || !apply {
		return nil // what is left is counted by no one: it goes with the next pass
	}
	cutoff := d.now().AddDate(0, 0, -max(days, 1))
	stores, _ := filepath.Glob(filepath.Join(d.snapshotDir(), "*.git"))
	var out []*v1.HousekeepingItem
	for _, dir := range stores {
		st := snapshot.At(dir)
		agents, err := st.Agents(ctx)
		if err != nil {
			d.log.Warn("reading a snapshot store", "dir", dir, "err", err)
			continue
		}
		left := 0
		for _, id := range agents {
			unlock, err := d.lockFiles(ctx, id)
			if err != nil {
				return out
			}
			a, err := r.GetAgent(id)
			switch {
			case errors.Is(err, store.ErrNotFound):
				err = st.Forget(ctx, id)
			case err != nil:
				left++
			case stopped(a) && a.LastActivity.AsTime().Before(cutoff):
				err = st.Forget(ctx, id)
			default:
				left++
				err = st.Prune(ctx, id, cutoff, snapshotsKept)
			}
			unlock()
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				d.log.Warn("dropping snapshots", "agent", id, "err", err)
			}
		}
		if left == 0 {
			if err := os.RemoveAll(dir); err == nil {
				out = append(out, removeItem("snapshots", dir, 0))
			}
		} else if err := st.Compact(ctx); err != nil {
			d.log.Warn("compacting a snapshot store", "dir", dir, "err", err)
		}
	}
	return out
}
