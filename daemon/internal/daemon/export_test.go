package daemon

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"

	termv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/term/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/term/v1/termv1connect"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// OnLaunched sets reopen's test seam (nil clears it).
func OnLaunched(f func(agentID string, die func() bool)) { launchedHook = f }

// OnSpawn*, OnStopRunLocked, and OnStopAgentLocked set test seams (nil clears them).
func OnSpawnPlanned(f func())         { spawnPlannedHook = f }
func OnSpawnCommitted(f func(string)) { spawnCommittedHook = f }
func OnStopRunLocked(f func())        { stopRunLockedHook = f }
func OnStopAgentLocked(f func())      { stopAgentLockedHook = f }

// OnPermissionPlanned sets RequestPermission's test seam (nil clears it).
func OnPermissionPlanned(f func()) { permissionPlannedHook = f }

// FollowBranch runs followBranch for the agent's stored row now, where the idle hook runs it in the background.
func (d *Daemon) FollowBranch(ctx context.Context, agentID string) {
	if a, err := d.store.Read(ctx).GetAgent(agentID); err == nil {
		d.followBranch(ctx, a)
	}
}

// Reserve and Reserved put and read an agent's memory reservation, as a resume that passed the guard leaves it.
func (d *Daemon) Reserve(agentID string) {
	d.rt.guard.mu.Lock()
	defer d.rt.guard.mu.Unlock()
	if d.rt.guard.reserved == nil {
		d.rt.guard.reserved = map[string]time.Time{}
	}
	d.rt.guard.reserved[agentID] = d.now()
}

func (d *Daemon) Reserved(agentID string) bool {
	d.rt.guard.mu.Lock()
	defer d.rt.guard.mu.Unlock()
	_, ok := d.rt.guard.reserved[agentID]
	return ok
}

// SameRelayURL exposes sameRelayURL.
func SameRelayURL(a, b string) bool { return sameRelayURL(a, b) }

// Accountability runs one pass of the accountability loop (nudges and alerts to parents).
func (d *Daemon) Accountability(ctx context.Context) { d.accountability(ctx) }

// Release, Refresh, and Seed expose guard methods for tests.
// HoldDeliveries keeps the retry tick's delivery to an agent (and so a stored reopen's launch or cancel) from
// running until the returned release is called, once any delivery already running has ended.
func (d *Daemon) HoldDeliveries(agentID string) (release func()) {
	mu := d.agentLock(agentID)
	mu.Lock()
	return sync.OnceFunc(mu.Unlock)
}

func (d *Daemon) Release(agentID string) { d.rt.guard.release(agentID) }
func (d *Daemon) Refresh(agentID string) { d.rt.guard.refresh(agentID, d.now()) }
func (d *Daemon) Seed(agentID string, startedAt time.Time) {
	d.rt.guard.seed(agentID, startedAt, d.now())
}

// ConfineAgentForTest exposes confineAgent for tests.
func ConfineAgentForTest(d *Daemon, ctx context.Context, pid int, startTicks uint64, name string) {
	d.confineAgent(ctx, pid, startTicks, name)
}

// LeftoverProcessesForTest exposes leftoverProcesses for tests.
func LeftoverProcessesForTest(top string, table []proc.Info) []proc.Info {
	return leftoverProcesses(top, table)
}

// SweepableForTest exposes sweepable for tests.
func SweepableForTest(worktreesRoot string, a *v1.Agent, rootCwds []string) (string, bool) {
	return sweepable(worktreesRoot, a, rootCwds)
}

// OwnAgentForTest exposes ownAgent for tests.
func OwnAgentForTest(p proc.Info, a *v1.Agent) bool {
	return ownAgent(p, a)
}

// AdoptCPUHolderForTest exposes adoptCPUHolder for tests.
func AdoptCPUHolderForTest(d *Daemon, ctx context.Context, a *v1.Agent, pid int, startTicks uint64) {
	d.adoptCPUHolder(ctx, a, pid, startTicks)
}

// SeedModelNotice saves a model check, fresh now, with new families no tier names (what ModelNotice then says).
func (d *Daemon) SeedModelNotice(ctx context.Context, kind string, families ...string) error {
	return d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		return saveModelCheckState(tx, modelCheckState{At: d.now().Unix(), New: map[string][]string{kind: families}})
	})
}

// flakyTerm is the terminal host's client whose ListTerminals fails while fail is set.
type flakyTerm struct {
	termv1connect.TermHostServiceClient
	fail *atomic.Bool
}

func (f *flakyTerm) ListTerminals(ctx context.Context, req *connect.Request[termv1.ListTerminalsRequest]) (*connect.Response[termv1.ListTerminalsResponse], error) {
	if f.fail.Load() {
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("host down"))
	}
	return f.TermHostServiceClient.ListTerminals(ctx, req)
}

// FlakyTerminalList returns an AgentConfig option that makes the daemon's terminal host fail ListTerminals while
// fail is set.
func FlakyTerminalList(fail *atomic.Bool) func(*AgentConfig) {
	return func(c *AgentConfig) {
		prev := c.WrapTermAPI
		c.WrapTermAPI = func(api termv1connect.TermHostServiceClient) termv1connect.TermHostServiceClient {
			if prev != nil {
				api = prev(api)
			}
			return &flakyTerm{api, fail}
		}
	}
}

// RepoTop is repoTop for the tests.
func (d *Daemon) RepoTop(ctx context.Context, arg string) (string, error) { return d.repoTop(ctx, arg) }

// ChecksWord exposes checksWord.
func ChecksWord(rollup []map[string]any) string { return checksWord(rollup) }

// ChecksWordWith exposes checksWordWith: the word with the check runs' steps read (name → ran a job step).
func ChecksWordWith(rollup []map[string]any, ran map[string]bool) string {
	return checksWordWith(rollup, ran)
}

// EvidenceText exposes evidenceText.
func EvidenceText(ev *v1.WorkEvidence, prs []*v1.PullRequest, prsRead bool) string {
	return evidenceText(ev, prs, prsRead)
}

// SetBriefGitHubWait shortens how long a brief waits for GitHub; the returned func restores it.
func SetBriefGitHubWait(d time.Duration) func() {
	old := briefGitHubWait
	briefGitHubWait = d
	return func() { briefGitHubWait = old }
}

// PRText exposes prText.
func PRText(row *v1.AgentPullRequests, done bool) string { return prText(row, done) }

// SampleCapacityAt runs one capacity pass as if it were `now`; CapacityLine is what the root is told.
func (d *Daemon) SampleCapacityAt(ctx context.Context, now time.Time) { d.sampleCapacityAt(ctx, now) }
func (d *Daemon) CapacityLine(ctx context.Context) string             { return d.capacityLine(ctx) }

// OnSendPlanned sets SendMessage's test seam: called after its preparation, before the write that stores the message.
func OnSendPlanned(f func()) { sendPlannedHook = f }

// PushSenders is how many push senders were started and how many still run.
func (d *Daemon) PushSenders() (started, live int64) {
	return d.push.started.Load(), d.push.live.Load()
}

// OnPushLeave sets the sender's seam for an endpoint that stopped matching (nil clears it).
func OnPushLeave(f func()) { onPushLeave = f }

// TailnetURL is the URL a pairing link carries for a tailnet node with these addresses.
func TailnetURL(addresses []string, port uint16) string { return tailnetURL(addresses, port) }

// SetBackgroundGrace sets how long a background command is let run before its agent is nudged (until the test ends
// is the caller's to restore: it returns the old one).
func SetBackgroundGrace(d time.Duration) time.Duration {
	old := backgroundGrace
	backgroundGrace = d
	return old
}

// ReminderText is what a session of agent a that started again (source: compact, clear or resume) is told.
func (d *Daemon) ReminderText(ctx context.Context, a *v1.Agent, source string) string {
	return d.reminderText(ctx, a, source)
}

// RecordStopped records an agent's exit as StopAgent does for one whose process is already gone.
func (d *Daemon) RecordStopped(ctx context.Context, agentID string) error {
	return d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		a, err := tx.GetAgent(agentID)
		if err != nil {
			return err
		}
		if _, err := d.recordStopped(tx, a, ""); err != nil {
			return err
		}
		return tx.PutAgent(a)
	})
}

// RunDirForTest is a run's dir (reports, plans, notes).
func (d *Daemon) RunDirForTest(run string) string { return d.paths.RunDir(run) }

// CopyWorktreeInclude is copyWorktreeInclude: the files of a repo's .worktreeinclude copied into a worktree.
func CopyWorktreeInclude(ctx context.Context, repo, worktree string, maxBytes int64) WorktreeInclude {
	return copyWorktreeInclude(ctx, repo, worktree, maxBytes)
}

// SetRoomPoll sets how often a review round waits for room looks again; it returns the old one.
func SetRoomPoll(d time.Duration) time.Duration {
	old := roomPoll
	roomPoll = d
	return old
}

// LostIn is lostIn: the bytes, files and whether the count stopped early, under a path of a worktree that a restore would not give back.
func LostIn(ctx context.Context, worktree, rel string, safe func(string) bool) (int64, int, bool) {
	return lostIn(ctx, worktree, rel, safe)
}

// PRFeedbackPass runs the feedback watch once (it runs every `prs.watch_every` in a daemon).
func (d *Daemon) PRFeedbackPass(ctx context.Context) { d.prFeedbackPass(ctx) }

// PRLastRead is when an agent's PRs were last read in full (zero after a failed read).
func (d *Daemon) PRLastRead(agentID string) time.Time { return d.prs.lastRead(agentID) }

// SetNeedsInputGrace shortens how long a worker's "needs input" waits for a held prompt to be listed before the user is told;
// the returned func restores it.
func SetNeedsInputGrace(d time.Duration) func() {
	old := needsInputGrace
	needsInputGrace = d
	return func() { needsInputGrace = old }
}

// FailingChecks exposes failingChecks.
func FailingChecks(rollup []map[string]any) []string { return failingChecks(rollup) }

// FailingChecksWith exposes failingChecksWith: the named failures with the check runs' steps read.
func FailingChecksWith(rollup []map[string]any, ran map[string]bool) []string {
	return failingChecksWith(rollup, ran)
}

// PushPending is how many batches of events the push dispatcher has taken and not yet dispatched.
func (d *Daemon) PushPending() int64 { return d.push.pending.Load() }

// SchedulePass runs one pass of the schedule loop (due cron slots and new events).
func (d *Daemon) SchedulePass(ctx context.Context) { d.schedulePass(ctx) }

// ScheduleReconcile settles interrupted fires and repairs next fires, as the daemon does at start.
func (d *Daemon) ScheduleReconcile(ctx context.Context) { d.reconcileSchedules(ctx) }

// ScheduleNext exposes scheduleNextFire, and ScheduleSlug scheduleSlug.
func ScheduleNext(s *v1.Schedule, t time.Time) (time.Time, error) { return scheduleNextFire(s, t) }
func ScheduleSlug(name string) string                             { return scheduleSlug(name) }

// ArchiveRetiredAt is the retired-worker TTL pass as of a time.
func (d *Daemon) ArchiveRetiredAt(ctx context.Context, now time.Time) { d.archiveRetiredAt(ctx, now) }

// LostAfterRestart runs what the restart pass does for an agent it could not bring back.
func (d *Daemon) LostAfterRestart(ctx context.Context, id string, why error) {
	d.lostAfterRestart(ctx, id, why)
}

// MirrorOnceForTest runs one mirror pass for a guest run, as the mirror loop does.
func (d *Daemon) MirrorOnceForTest(ctx context.Context, hostID, runID string) error {
	l, err := d.remoteRunLinkFile(hostID, runID)
	if err != nil {
		return err
	}
	after := ""
	return d.mirrorOnce(ctx, l, &after)
}

// ImportRemoteMessageForTest runs the mirror import of one message from a guest run's worker, as the mirror loop does.
func (d *Daemon) ImportRemoteMessageForTest(ctx context.Context, runID, hostID, mirrorID string, msg *v1.Message) error {
	r := d.store.Read(ctx)
	h, err := r.GetHostByHostID(hostID)
	if err != nil {
		return err
	}
	mirror, err := r.GetAgent(mirrorID)
	if err != nil {
		return err
	}
	return d.importRemoteMessage(ctx, r, h, runID, mirror, msg)
}

// SameLine is sameLine for the tests.
func SameLine(box, want string) bool { return sameLine(box, want) }

// TypingError is typingError for the tests.
func TypingError(a *v1.Agent, err error) error { return typingError(a, err) }

// ErrNotSubmitted is errNotSubmitted for the tests.
var ErrNotSubmitted = errNotSubmitted
