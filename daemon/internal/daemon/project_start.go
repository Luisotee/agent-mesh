package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Starting a lead in a project the host does not have yet (StartProject): the daemon clones, creates or commits, adds
// the project to `projects.shown` and spawns the lead as the device that asked, while that device may be gone. The row
// (`project_starts`) keeps the lead's message until it runs; how far a clone is stays in memory.

const (
	cloneTime      = 2 * time.Hour
	startDoneKept  = 24 * time.Hour
	startFailsKept = 30 * 24 * time.Hour
)

// projectJobs are the starts at work in this process.
type projectJobs struct {
	mu   sync.Mutex
	jobs map[string]*projectJob
}

type projectJob struct {
	folder  string // the folder it makes, "" for a repo that is there: several leads may start in one
	cancel  context.CancelFunc
	done    chan struct{}
	percent int32
	detail  string
	// The folder is made and the lead is starting: too late to cancel.
	starting bool
	ended    bool
}

// making reports whether a start at work will make this folder.
func (j *projectJobs) making(folder string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, job := range j.jobs {
		if job.folder == folder {
			return true
		}
	}
	return false
}

// add claims the job's folder; false when another job has it.
func (j *projectJobs) add(id string, job *projectJob) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, other := range j.jobs {
		if job.folder != "" && other.folder == job.folder {
			return false
		}
	}
	if j.jobs == nil {
		j.jobs = map[string]*projectJob{}
	}
	j.jobs[id] = job
	return true
}

func (j *projectJobs) remove(id string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	delete(j.jobs, id)
}

func (j *projectJobs) get(id string) *projectJob {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.jobs[id]
}

// end cancels a job that has not come to its lead; false when it has.
func (j *projectJobs) end(job *projectJob) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if job.starting {
		return false
	}
	job.ended = true
	job.cancel()
	return true
}

// toLead marks a job as starting its lead; false when it was ended.
func (j *projectJobs) toLead(job *projectJob) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	job.starting = !job.ended
	return job.starting
}

// StartProject makes a place a project of the host and starts a lead in it, in the background.
func (d *Daemon) StartProject(ctx context.Context, req *connect.Request[v1.StartProjectRequest]) (*connect.Response[v1.StartProjectResponse], error) {
	m, actor := req.Msg, auth.ActorFrom(ctx)
	if mid := m.Meta.GetMutationId(); mid != "" {
		if pr, resp, err := d.store.Read(ctx).Mutation(actor.Id, mid); err == nil && pr == agentmeshv1connect.MeshServiceStartProjectProcedure {
			out := &v1.StartProjectResponse{}
			if err := proto.Unmarshal(resp, out); err != nil {
				return nil, err
			}
			return connect.NewResponse(out), nil
		}
	}
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	me, err := scheduleLead(ctx, d.store.Read(ctx))
	if err != nil {
		return nil, err
	}
	lead := m.Lead
	if me != nil {
		if err := d.leadMayStartProject(ctx, me, lead); err != nil {
			return nil, err
		}
	}
	switch {
	case lead == nil || lead.RunId == "" && me == nil:
		return nil, invalid("give the lead to start, with its run")
	case lead.Repo != "" || lead.Group != "" || lead.Host != "" || lead.Meta != nil:
		return nil, invalid("the lead's repo, group, host and meta are not the caller's to give here")
	case lead.Role != v1.AgentRole_AGENT_ROLE_ROOT:
		return nil, invalid("a new project starts with a lead (role root)")
	}
	if !d.hasGit() {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errNoGit)
	}
	if lead.Kind != "" {
		if reason := d.cliUnavailableReason(lead.Kind); reason != "" {
			return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New(reason))
		}
	} else if !slices.ContainsFunc(setupKinds, d.usableCLI) {
		return nil, d.setupNoCLI()
	}
	if m.Github && (m.Path != "" || m.Url != "") {
		return nil, failedPrecondition("GitHub publishing is only for a new project")
	}
	if m.Github && d.githubLogin(ctx) == "" {
		return nil, failedPrecondition("GitHub's `gh` is not signed in on this computer: sign in, or turn GitHub off and try again")
	}
	all, err := d.store.Read(ctx).ListProjectStarts()
	if err != nil {
		return nil, err
	}
	place, err := d.resolvePlace(ctx, m.Path, m.Url, m.Name)
	if err != nil && place != nil {
		// Tried again after its lead did not start: the folder that is in the way is the one it made, of the same repo.
		for _, s := range all {
			if s.RunId == lead.RunId && s.State == v1.ProjectStartState_PROJECT_START_STATE_FAILED && s.Place.Kind == v1.PlaceKind_PLACE_KIND_REPO && s.Place.Path == place.Path && s.Place.Url == place.Url {
				place, err = s.Place, nil
				break
			}
		}
	}
	if err == nil && place.Kind == v1.PlaceKind_PLACE_KIND_NEW && m.ExpectedPath != "" {
		if want := filepath.Clean(expandHome(m.ExpectedPath)); want != filepath.Clean(place.Path) {
			err = problem("The project folder changed since it was checked: %s was shown, not %s", shownPath(want), place.ShownPath)
		}
	}
	if err == nil && place.Kind == v1.PlaceKind_PLACE_KIND_FOLDER {
		var fc *v1.FirstCommit
		if fc, _, err = firstCommitOf(ctx, place.Path); err == nil {
			err = checkSeen(fc, m.FirstCommitSeen)
		}
	}
	if err != nil {
		if why := placeProblem(""); errors.As(err, &why) {
			return nil, failedPrecondition("%s", string(why))
		}
		return nil, err
	}

	if me != nil && place.Kind == v1.PlaceKind_PLACE_KIND_REMOTE && !d.userSpoke(me) && !d.usersOwnRepo(ctx, place.Url) {
		return nil, denied("%s is not one of the user's own repos: its rules and hooks would run as the user. Clone it only when they ask you for it in your chat", place.Url)
	}

	id := ids.New("j", 10)
	jctx, cancel := d.stopCtx()
	job := &projectJob{folder: place.Path, cancel: cancel, done: make(chan struct{})}
	if place.Kind == v1.PlaceKind_PLACE_KIND_REPO {
		job.folder = ""
	}
	if !d.projectJobs.add(id, job) {
		cancel()
		return nil, failedPrecondition("another lead is being started in %s", place.ShownPath)
	}
	drop := func() { d.projectJobs.remove(id); cancel() }
	if me != nil {
		if err := d.runForProject(ctx, me, lead, place); err != nil {
			drop()
			return nil, err
		}
	}
	out := &v1.StartProjectResponse{}
	replayed, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceStartProjectProcedure, out, func(t *store.Tx) error {
		run, err := t.GetRun(lead.RunId)
		if errors.Is(err, store.ErrNotFound) {
			return notFound("no run %q", lead.RunId)
		} else if err != nil {
			return err
		}
		if run.Status != v1.RunStatus_RUN_STATUS_OPEN {
			return failedPrecondition("run %s is closed", run.Id)
		}
		all, err := t.ListProjectStarts()
		if err != nil {
			return err
		}
		var words *v1.Actor // the lead whose task is tried again
		for _, s := range all {
			if s.RunId != lead.RunId {
				if startIsOld(s, t.Now()) {
					if err := t.DeleteProjectStart(s.Id); err != nil {
						return err
					}
				}
				continue
			}
			if s.State != v1.ProjectStartState_PROJECT_START_STATE_FAILED {
				return failedPrecondition("run %s has a project start already", run.Id)
			}
			if err := t.DeleteProjectStart(s.Id); err != nil { // tried again
				return err
			}
			if s.StartedBy != nil && s.Lead.GetTask() == lead.GetTask() {
				words = s.StartedBy // a press of "Try again" makes no lead's text the user's word
			}
		}
		out.Start = &v1.ProjectStart{Id: id, Place: place, State: v1.ProjectStartState_PROJECT_START_STATE_PREPARING, RunId: lead.RunId, Lead: lead,
			Github: m.Github, StartedBy: words, CreatedAt: timestamppb.New(t.Now())}
		if me != nil {
			if err := d.countProjectStart(t); err != nil {
				return err
			}
			out.Start.StartedBy = &v1.Actor{Class: actor.Class, Id: actor.Id, Name: actor.Name, RunId: actor.RunId}
		}
		return t.PutProjectStart(out.Start)
	})
	if err != nil || replayed {
		drop()
		if err != nil {
			if me != nil {
				d.dropEmptyRun(ctx, lead.RunId)
			}
			return nil, err
		}
		return connect.NewResponse(out), nil
	}
	start := proto.CloneOf(out.Start)
	if !d.goBG(func() {
		defer close(job.done)
		defer drop()
		d.runProjectStart(auth.WithActor(jctx, actor), job, start, m.FirstCommitSeen)
	}) {
		drop() // the daemon is stopping: its next start says so on the row
	}
	return connect.NewResponse(out), nil
}

// putStart stores a start as it is now, unless it was ended meanwhile. It is written also while the daemon stops.
func (d *Daemon) putStart(ctx context.Context, s *v1.ProjectStart, also func(*store.Tx) error) error {
	ctx = context.WithoutCancel(ctx)
	return d.store.Write(ctx, auth.ActorFrom(ctx), "", func(t *store.Tx) error {
		if _, err := t.GetProjectStart(s.Id); err != nil {
			return err
		}
		if also != nil {
			if err := also(t); err != nil {
				return err
			}
		}
		return t.PutProjectStart(s)
	})
}

// errWords is an error for the user, without its code.
func errWords(err error) string {
	if ce := new(connect.Error); errors.As(err, &ce) {
		return ce.Message()
	}
	return err.Error()
}

func (d *Daemon) runProjectStart(ctx context.Context, job *projectJob, s *v1.ProjectStart, seen string) {
	actor := auth.ActorFrom(ctx)
	err := d.makeProject(ctx, job, s.Id, s.Place, seen, s.Github)
	if err == nil && !d.projectJobs.toLead(job) {
		return // ended just as it was ready: the folder stays
	}
	if err != nil {
		d.failStart(ctx, s, err) // of one the user ended, the row is deleted by EndProjectStart after this
		return
	}
	if top, err := topOf(ctx, s.Place.Path); err == nil {
		s.Place.Path = top // as its agents' repo is named, were a folder above it a link
	}
	s.Place.Kind, s.Place.Project = v1.PlaceKind_PLACE_KIND_REPO, true
	s.State, s.Percent = v1.ProjectStartState_PROJECT_START_STATE_STARTING, 100
	err = d.putStart(ctx, s, func(t *store.Tx) error {
		if ok, err := t.HasActiveToken(actor.Id); err != nil {
			return err
		} else if !ok {
			return errors.New("who started it is gone from this computer meanwhile")
		}
		if d.isGeneral(s.Place.Path) {
			return nil // the apps show General by itself
		}
		return d.showProject(t, s.Place.Path)
	})
	if err != nil {
		d.failStart(ctx, s, err)
		return
	}
	s.Lead.Repo = s.Place.Path
	d.launchStart(ctx, s)
}

// showProject keeps a repo in the apps' project lists.
func (d *Daemon) showProject(t *store.Tx, path string) error {
	l, err := d.leaf("projects.shown")
	if err != nil {
		return err
	}
	v, err := d.Setting(t.Reader, l.Key)
	if err != nil {
		return err
	}
	list, _ := v.([]any)
	if slices.Contains(list, any(path)) {
		return nil
	}
	_, _, err = d.changeSetting(t, l, append(slices.Clone(list), path), false)
	return err
}

// makeProject makes the folder of a place a repo with a commit in it; for a new project with github, also a private
// GitHub repo with that commit pushed to it.
func (d *Daemon) makeProject(ctx context.Context, job *projectJob, id string, place *v1.Place, seen string, github bool) error {
	switch place.Kind {
	case v1.PlaceKind_PLACE_KIND_FOLDER:
		return makeFirstCommit(ctx, place.Path, seen)
	case v1.PlaceKind_PLACE_KIND_NEW:
		return d.fillFolder(place.Path, id, func(tmp string) error {
			if err := commitAll(ctx, tmp, nil); err != nil {
				return err
			}
			if github {
				return d.publishProject(ctx, tmp, place.Name)
			}
			return nil
		})
	case v1.PlaceKind_PLACE_KIND_REMOTE:
		return d.fillFolder(place.Path, id, func(tmp string) error {
			if err := d.clonePlace(ctx, job, place.Url, tmp); err != nil {
				return err
			}
			if _, err := gitRO(ctx, tmp, "rev-parse", "--verify", "-q", "HEAD^{commit}"); err != nil {
				return commitAll(ctx, tmp, nil) // an empty repo
			}
			return nil
		})
	}
	return nil
}

func startFolder(path, id string) string { return filepath.Join(filepath.Dir(path), ".agent-mesh-"+id) }

// fillFolder has fill make a folder beside path, which becomes path once it is whole.
func (d *Daemon) fillFolder(path, id string, fill func(tmp string) error) error {
	tmp := startFolder(path, id)
	if err := os.MkdirAll(tmp, 0o755); err != nil { //nolint:gosec // G301: a project of the user's, as `git clone` makes it
		return err
	}
	defer os.RemoveAll(tmp)
	if err := fill(tmp); err != nil {
		return err
	}
	if _, err := os.Lstat(path); err == nil {
		return problem("%s exists already", shownPath(path))
	}
	return os.Rename(tmp, path)
}

// clonePlace clones a URL into an empty folder, telling the job how far it is.
func (d *Daemon) clonePlace(ctx context.Context, job *projectJob, source, dir string) error {
	ctx, cancel := context.WithTimeout(ctx, cloneTime)
	defer cancel()
	login := d.cloneAuth(ctx, source)
	args := []string{"clone", "--progress"}
	for i := 1; i < len(login); i += 2 {
		args = append(args, "--config", login[i]) // kept in the clone: its agents fetch and push with the same login
	}
	cmd := proc.CommandContext(ctx, "git", append(args, "--", source, dir)...) //nolint:gosec // G204: a URL cloneSource passed, after `--`, never through a shell
	cmd.Env = placeCloneEnv(ctx)
	group := proc.Isolate(cmd, true) // no terminal to ask at, and its ssh ends with it
	defer group.Close()
	cmd.Cancel = group.Kill
	cmd.WaitDelay = 5 * time.Second
	said, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	group.Started()
	last := d.followClone(job, said)
	if err := cmd.Wait(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return problem("The clone took longer than %d hours", int(cloneTime.Hours()))
		}
		return problem("The clone failed: %s", gitSaid(last, err))
	}
	return nil
}

var cloneStepRE = regexp.MustCompile(`^(?:remote: )?(Counting objects|Compressing objects|Receiving objects|Resolving deltas|Updating files|Filtering content):\s+(\d+)%[^,]*(?:, ([^|,]+))?`)

// cloneParts is where each step of git's progress lies on the way from 0 to 100.
var cloneParts = map[string][2]int{"Receiving objects": {0, 85}, "Resolving deltas": {85, 93}, "Updating files": {93, 100}, "Filtering content": {93, 100}}

// followClone reads git's progress to its end, and returns the last of what it said that was no progress.
func (d *Daemon) followClone(job *projectJob, said io.Reader) string {
	var line, kept []byte
	take := func() {
		text := strings.TrimSpace(string(line))
		line = line[:0]
		m := cloneStepRE.FindStringSubmatch(text)
		if m == nil {
			if kept = append(append(kept, text...), '\n'); len(kept) > 8<<10 {
				kept = bytes.Clone(kept[len(kept)-4<<10:])
			}
			return
		}
		at, _ := strconv.Atoi(m[2])
		part := cloneParts[m[1]]
		percent := int32(part[0] + (part[1]-part[0])*min(at, 100)/100) //nolint:gosec // G115: 0 to 100
		detail := m[1]
		if size := strings.TrimSpace(m[3]); size != "" && size != "done." {
			detail += ", " + size
		}
		d.projectJobs.mu.Lock()
		job.percent, job.detail = max(job.percent, percent), detail
		d.projectJobs.mu.Unlock()
	}
	buf := make([]byte, 4<<10)
	for {
		n, err := said.Read(buf)
		for _, c := range buf[:n] {
			if c == '\r' || c == '\n' {
				take()
			} else if len(line) < 1<<10 {
				line = append(line, c)
			}
		}
		if err != nil {
			take()
			return string(kept)
		}
	}
}

// startIsOld reports whether a start that is over has been kept long enough.
func startIsOld(s *v1.ProjectStart, now time.Time) bool {
	age := now.Sub(s.CreatedAt.AsTime())
	switch s.State {
	case v1.ProjectStartState_PROJECT_START_STATE_DONE:
		return age > startDoneKept
	case v1.ProjectStartState_PROJECT_START_STATE_FAILED:
		return age > startFailsKept
	}
	return false
}

// ListProjectStarts lists the starts, those at work with how far they are.
func (d *Daemon) ListProjectStarts(ctx context.Context, _ *connect.Request[v1.ListProjectStartsRequest]) (*connect.Response[v1.ListProjectStartsResponse], error) {
	all, err := d.store.Read(ctx).ListProjectStarts()
	if err != nil {
		return nil, err
	}
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	out := &v1.ListProjectStartsResponse{}
	for _, s := range all {
		if startIsOld(s, d.now()) || !startSeenBy(auth.ActorFrom(ctx), s) {
			continue
		}
		if job := d.projectJobs.get(s.Id); job != nil && s.State == v1.ProjectStartState_PROJECT_START_STATE_PREPARING {
			d.projectJobs.mu.Lock()
			s.Percent, s.Detail = job.percent, job.detail
			d.projectJobs.mu.Unlock()
		}
		if s.State == v1.ProjectStartState_PROJECT_START_STATE_WAITING {
			if w := d.roomNow(d.store.Read(ctx), ""); w != nil {
				s.Wait = waitsAs(w, s.Wait)
			}
		}
		out.Starts = append(out.Starts, s)
	}
	return connect.NewResponse(out), nil
}

// EndProjectStart cancels a start at work, or forgets one that is over.
func (d *Daemon) EndProjectStart(ctx context.Context, req *connect.Request[v1.EndProjectStartRequest]) (*connect.Response[v1.EndProjectStartResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	if s, err := d.store.Read(ctx).GetProjectStart(req.Msg.Id); err == nil && !startSeenBy(auth.ActorFrom(ctx), s) {
		return nil, denied("a lead ends only a project start of its own")
	}
	if job := d.projectJobs.get(req.Msg.Id); job != nil {
		if !d.projectJobs.end(job) {
			return nil, failedPrecondition("its lead is starting already: stop the lead instead")
		}
		select {
		case <-job.done: // the half-made folder is gone
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	out := &v1.EndProjectStartResponse{}
	run := ""
	_, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceEndProjectStartProcedure, out, func(t *store.Tx) error {
		s, err := t.GetProjectStart(req.Msg.Id)
		if errors.Is(err, store.ErrNotFound) {
			return nil // ended already
		} else if err != nil {
			return err
		}
		if s.State == v1.ProjectStartState_PROJECT_START_STATE_STARTING && d.projectJobs.get(s.Id) != nil {
			return failedPrecondition("its lead is starting already: stop the lead instead")
		}
		if err := t.DeleteProjectStart(s.Id); err != nil {
			return err
		}
		all, err := t.ListProjectStarts()
		if err != nil {
			return err
		}
		if agents, err := t.ListAgents(s.RunId); err != nil {
			return err
		} else if len(agents) == 0 && !req.Msg.KeepRun && !slices.ContainsFunc(all, func(o *v1.ProjectStart) bool { return o.RunId == s.RunId }) {
			run = s.RunId
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if run != "" {
		if _, _, err := d.stopRun(ctx, connect.NewRequest(&v1.StopRunRequest{Meta: &v1.RequestMeta{}, RunId: run}), false); err != nil {
			d.log.Info("the run of an ended project start was not stopped", "run", run, "err", err)
		}
	}
	return connect.NewResponse(out), nil
}

// settleStarts settles the starts the last daemon died in, and forgets old ones.
func (d *Daemon) settleStarts(ctx context.Context) {
	var ran, failed []*v1.ProjectStart // of ran, the leads ran before anyone was told
	err := d.store.Write(ctx, meshdActor, "", func(t *store.Tx) error {
		all, err := t.ListProjectStarts()
		if err != nil {
			return err
		}
		for _, s := range all {
			switch s.State {
			case v1.ProjectStartState_PROJECT_START_STATE_DONE, v1.ProjectStartState_PROJECT_START_STATE_FAILED:
				if startIsOld(s, t.Now()) {
					err = t.DeleteProjectStart(s.Id)
				}
			default:
				if d.projectJobs.get(s.Id) != nil {
					continue // one of this process
				}
				if s.Wait != nil { // it goes on waiting; one that was starting is looked up before it is started again
					s.State = v1.ProjectStartState_PROJECT_START_STATE_WAITING
					err = t.PutProjectStart(s)
					break
				}
				if s.Place.GetPath() != "" {
					_ = os.RemoveAll(startFolder(s.Place.Path, s.Id))
				}
				agents, aerr := t.ListAgents(s.RunId)
				if aerr != nil {
					return aerr
				}
				if at := slices.IndexFunc(agents, func(a *v1.Agent) bool { return a.Role == v1.AgentRole_AGENT_ROLE_ROOT }); at >= 0 {
					s.State, s.AgentId, s.Lead = v1.ProjectStartState_PROJECT_START_STATE_DONE, agents[at].Id, nil
					ran = append(ran, s)
				} else {
					s.State, s.Error = v1.ProjectStartState_PROJECT_START_STATE_FAILED, "agent-mesh was stopped meanwhile: start it again"
					failed = append(failed, s)
				}
				err = t.PutProjectStart(s)
			}
			if err != nil {
				return fmt.Errorf("start %s: %w", s.Id, err)
			}
		}
		return nil
	})
	if err != nil {
		d.log.Error("settling the project starts", "err", err)
		return
	}
	for _, s := range ran {
		d.tellProjectStart(auth.WithActor(ctx, meshdActor), s)
	}
	for _, s := range failed {
		d.tellProjectLeft(ctx, s)
	}
}
