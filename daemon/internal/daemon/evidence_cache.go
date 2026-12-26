package daemon

import (
	"context"
	"os"
	"strings"
	"sync"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// The work evidence of a whole run (ListPullRequests). Every open app asks for it once a minute, and a long run has
// hundreds of workers that stopped long ago: four git processes for each of them cost more than the rest of the daemon.
// So a repository's branches are read once per answer, the commits between two commits are counted once, and a stopped
// worker's worktree is looked at again only after stoppedDirtyFor. An answer asked to be fresh takes nothing kept.

const (
	// stoppedDirtyFor is how long a stopped worker's "uncommitted changes" stands: only a person changes them now.
	stoppedDirtyFor = 10 * time.Minute
	// maxKeptEvidence bounds each of the kept maps: past it, it starts over.
	maxKeptEvidence = 4096
)

// evidenceCache is what one answer leaves for the next. The zero value is ready.
type evidenceCache struct {
	mu     sync.Mutex
	counts map[[3]string]int32 // repository, base and tip: never changes
	dirty  map[string]keptDirty
}

type keptDirty struct { // by worktree
	at    time.Time
	dirty bool
}

// evidenceReader measures the agents of one answer.
type evidenceReader struct {
	d     *Daemon
	fresh bool
	repos map[string]map[string]repoRef // by repository, then full ref name; nil when they can't be read
}

type repoRef struct{ commit, upstream string }

func (d *Daemon) newEvidenceReader(fresh bool) *evidenceReader {
	return &evidenceReader{d: d, fresh: fresh, repos: map[string]map[string]repoRef{}}
}

// of is workEvidence of an agent.
func (e *evidenceReader) of(ctx context.Context, a *v1.Agent) *v1.WorkEvidence {
	if e.fresh || a.Repo == "" || a.Branch == "" || movedBranch(a) != "" {
		return e.measure(ctx, a)
	}
	refs := e.refs(ctx, a.Repo)
	if refs == nil {
		return e.measure(ctx, a)
	}
	ev := &v1.WorkEvidence{}
	if b, ok := refs["refs/heads/"+a.Branch]; ok {
		if a.BaseCommit != "" {
			ev.Commits, ev.HasCommits = e.count(ctx, a.Repo, a.BaseCommit, b.commit)
		}
		ev.Pushed, ev.HasPushed = b.upstream != "" && refs[b.upstream].commit == b.commit, true // no upstream: not pushed
	}
	ev.Dirty, ev.HasDirty = e.dirty(ctx, a)
	return ev
}

// measure is workEvidence, whose look at the worktree the next answers go on from.
func (e *evidenceReader) measure(ctx context.Context, a *v1.Agent) *v1.WorkEvidence {
	at := time.Now()
	ev := workEvidence(ctx, a)
	if ev.HasDirty {
		e.d.evidence.keepDirty(a.Worktree, keptDirty{at, ev.Dirty})
	}
	return ev
}

// refs is a repository's branches and what its remotes' were when last fetched.
func (e *evidenceReader) refs(ctx context.Context, repo string) map[string]repoRef {
	if refs, ok := e.repos[repo]; ok {
		return refs
	}
	out, err := gitRO(ctx, repo, "for-each-ref", "--format=%(refname) %(objectname) %(upstream)", "refs/heads", "refs/remotes")
	if err != nil {
		e.repos[repo] = nil
		return nil
	}
	refs := map[string]repoRef{}
	for line := range strings.Lines(out) {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		r := repoRef{commit: f[1]}
		if len(f) > 2 {
			r.upstream = f[2]
		}
		refs[f[0]] = r
	}
	e.repos[repo] = refs
	return refs
}

func (e *evidenceReader) count(ctx context.Context, repo, base, tip string) (int32, bool) {
	c, key := &e.d.evidence, [3]string{repo, base, tip}
	c.mu.Lock()
	n, ok := c.counts[key]
	c.mu.Unlock()
	if ok {
		return n, true
	}
	n, ok = commitsPast(ctx, repo, base, tip)
	if !ok {
		return 0, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.counts == nil || len(c.counts) >= maxKeptEvidence {
		c.counts = map[[3]string]int32{}
	}
	c.counts[key] = n
	return n, true
}

func (e *evidenceReader) dirty(ctx context.Context, a *v1.Agent) (dirty, known bool) {
	if a.Worktree == "" {
		return false, false
	}
	c := &e.d.evidence
	if stopped(a) {
		c.mu.Lock()
		had, ok := c.dirty[a.Worktree]
		c.mu.Unlock()
		// The folder may have gone since (an archive), and the agent may have worked in it.
		if ok && time.Since(had.at) < stoppedDirtyFor && a.LastActivity.AsTime().Before(had.at) {
			if st, err := os.Stat(a.Worktree); err == nil && st.IsDir() {
				return had.dirty, true
			}
		}
	}
	at := time.Now()
	dirty, known = worktreeDirty(ctx, a.Worktree)
	if known {
		c.keepDirty(a.Worktree, keptDirty{at, dirty})
	}
	return dirty, known
}

func (c *evidenceCache) keepDirty(worktree string, k keptDirty) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dirty == nil || len(c.dirty) >= maxKeptEvidence {
		c.dirty = map[string]keptDirty{}
	}
	c.dirty[worktree] = k
}
