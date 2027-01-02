package daemon

// Starts that wait for room. The guards (guard.go) refuse while the host is short of memory, at its cap on agents or
// with a local model busy, and each of those passes by itself. So a start that may wait is kept instead of refused:
// a person's new agent as a WAITING project start (the row keeps the message), a stopped agent they asked for as
// `Agent.waits`, an agent's spawn as a held task (held.go). reviewQueueLoop runs them, people's first, one at a
// time, roomGap apart.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// roomGap is how long after one waited start the next is tried: a new agent's memory takes a while to show.
const roomGap = 15 * time.Second

// roomWait is what a refusal waits for, nil for one that does not pass by itself.
func roomWait(err error) *v1.StartWait {
	var room *roomErr
	if errors.As(err, &room) {
		return proto.CloneOf(room.wait)
	}
	var pw *patientWaitErr
	if errors.As(err, &pw) && pw.rem.local != "" {
		return &v1.StartWait{Kind: v1.StartWaitKind_START_WAIT_KIND_MODEL, Text: pw.why}
	}
	return nil
}

// roomNow is what keeps the host from starting one more agent now, nil when nothing does.
func (d *Daemon) roomNow(r store.Reader, except string) *v1.StartWait {
	err := d.capGuard(r, "an agent", except)
	if err == nil {
		err = d.checkMemoryGuard(r, "an agent")
	}
	return roomWait(err)
}

// waitsAs keeps a wait's start and asker across new numbers.
func waitsAs(w, was *v1.StartWait) *v1.StartWait {
	w.Since, w.By = was.GetSince(), was.GetBy()
	return w
}

// overAPIKey marks a spawn a caller asked for over the API.
type overAPIKey struct{}

// behindPerson refuses an agent's new spawn while a person's start waits for room: people go first.
func (d *Daemon) behindPerson(actor *v1.Actor, m *v1.SpawnAgentRequest) error {
	if !IsAgent(actor.GetClass()) || m.Host != "" || !d.personWaits.Load() {
		return nil
	}
	return noRoom(connect.CodeResourceExhausted, &v1.StartWait{Kind: v1.StartWaitKind_START_WAIT_KIND_AGENTS},
		"not starting an agent: a start a person asked for is waiting for room, and goes first")
}

// spawnNoRoom is what a spawn over the API does with its refusal: one that passes by itself is kept for later, for a
// person who asked to wait and for an agent. m is the request as it was given.
func (d *Daemon) spawnNoRoom(ctx context.Context, m *v1.SpawnAgentRequest, refused error) (*connect.Response[v1.SpawnAgentResponse], error) {
	w := roomWait(refused)
	actor := auth.ActorFrom(ctx)
	if w == nil || m.Host != "" {
		return nil, refused
	}
	var res *connect.Response[v1.SpawnAgentResponse]
	var err error
	switch {
	case IsAgent(actor.GetClass()):
		res, err = d.holdForRoom(ctx, actor, m, w)
	case m.Wait && actor.GetClass() == v1.ActorClass_ACTOR_CLASS_DEVICE:
		res, err = d.waitStart(ctx, actor, m, w)
	}
	if res == nil && err == nil {
		return nil, refused
	}
	return res, err
}

// startPlace is the place a waiting start's card stands for. A group has no path: `lead.group` names it.
func (d *Daemon) startPlace(ctx context.Context, m *v1.SpawnAgentRequest) *v1.Place {
	if m.Group != "" {
		return &v1.Place{Kind: v1.PlaceKind_PLACE_KIND_REPO, Name: m.Group, Project: true}
	}
	path := m.Repo
	if top, err := d.repoTop(ctx, path); err == nil && top != "" {
		path = top
	}
	return &v1.Place{Kind: v1.PlaceKind_PLACE_KIND_REPO, Path: path, ShownPath: shownPath(path), Name: filepath.Base(path), Project: true}
}

// waitStart keeps a person's new agent until there is room for it. nil, nil leaves the refusal as it was.
func (d *Daemon) waitStart(ctx context.Context, actor *v1.Actor, m *v1.SpawnAgentRequest, w *v1.StartWait) (*connect.Response[v1.SpawnAgentResponse], error) {
	if m.RunId == "" {
		return nil, nil
	}
	lead := proto.CloneOf(m)
	lead.Meta = nil
	w.By = &v1.Actor{Id: actor.Id, Class: actor.Class, Name: actor.Name}
	start := &v1.ProjectStart{Id: ids.New("j", 10), Place: d.startPlace(ctx, m), State: v1.ProjectStartState_PROJECT_START_STATE_WAITING,
		RunId: m.RunId, Lead: lead, Wait: w}
	out := &v1.SpawnAgentResponse{}
	_, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceSpawnAgentProcedure, out, func(t *store.Tx) error {
		run, err := t.GetRun(m.RunId)
		if err != nil {
			return err
		}
		if run.Status != v1.RunStatus_RUN_STATUS_OPEN {
			return failedPrecondition("run %s is closed", run.Id)
		}
		all, err := t.ListProjectStarts()
		if err != nil {
			return err
		}
		for _, s := range all {
			if s.RunId != m.RunId || m.Role != v1.AgentRole_AGENT_ROLE_ROOT {
				continue
			}
			if s.State != v1.ProjectStartState_PROJECT_START_STATE_FAILED {
				return failedPrecondition("run %s has a start waiting already", run.Id)
			}
			if err := t.DeleteProjectStart(s.Id); err != nil { // tried again
				return err
			}
		}
		start.CreatedAt = timestamppb.New(t.Now())
		w.Since = start.CreatedAt
		out.Start = start
		return t.PutProjectStart(start)
	})
	if err != nil {
		return nil, err
	}
	d.personWaits.Store(true)
	return connect.NewResponse(out), nil
}

// launchStart starts the agent of a start row, as the actor of ctx, and settles the row: DONE, FAILED with the
// message kept, or WAITING again when there is no room and the start may wait.
func (d *Daemon) launchStart(ctx context.Context, s *v1.ProjectStart) {
	actor := auth.ActorFrom(ctx)
	mid := "project-start-" + s.Id
	spawn := proto.CloneOf(s.Lead)
	spawn.Meta, spawn.Wait, spawn.Prompt = &v1.RequestMeta{MutationId: mid}, false, ""
	if spawn.Repo == "" && spawn.Group == "" {
		spawn.Repo = s.Place.GetPath()
	}
	sctx := ctx
	if by := s.StartedBy; by != nil {
		sctx = asStarter(ctx, by, s.RunId)
		spawn.Task = leadsWords("You lead a new run in this project, started for you by another lead.", by.Name, spawn.Task)
	}
	res, err := d.spawnAgent(sctx, connect.NewRequest(spawn))
	if w := roomWait(err); w != nil && s.Lead.Wait && ctx.Err() == nil {
		told := s.Wait != nil
		if told {
			w = waitsAs(w, s.Wait)
		} else {
			w.Since, w.By = timestamppb.New(d.now()), &v1.Actor{Id: actor.Id, Class: actor.Class, Name: actor.Name}
		}
		s.State, s.Wait = v1.ProjectStartState_PROJECT_START_STATE_WAITING, w
		if err := d.putStart(ctx, s, nil); err != nil && !errors.Is(err, store.ErrNotFound) {
			d.log.Error("storing a waiting start", "start", s.Id, "err", err)
		} else if err == nil && !told {
			d.tellProjectStart(ctx, s)
		}
		d.personWaits.Store(true)
		return
	}
	if err != nil {
		d.failStart(ctx, s, err)
		return
	}
	d.startedAs(ctx, s, res.Msg.Agent)
}

// startedAs settles a start whose agent runs.
func (d *Daemon) startedAs(ctx context.Context, s *v1.ProjectStart, agent *v1.Agent) {
	if s.StartedBy == nil { // else a lead wrote it, whoever tried it again
		d.keepSent(ctx, auth.ActorFrom(ctx), agent.GetId(), s.Lead.GetTask())
	}
	if prompt := s.Lead.GetPrompt(); prompt != "" {
		req := &v1.PromptAgentRequest{Meta: &v1.RequestMeta{MutationId: "project-start-prompt-" + s.Id}, Agent: agent.GetId(), Text: prompt}
		if _, err := d.PromptAgent(ctx, connect.NewRequest(req)); err != nil {
			d.failStart(ctx, s, err) // the message stays on the card
			return
		}
		d.keepSent(ctx, auth.ActorFrom(ctx), agent.GetId(), prompt)
	}
	if s.Wait == nil { // else the user was told when it began to wait
		d.tellProjectStart(ctx, s)
	}
	s.State, s.AgentId, s.Lead, s.Wait = v1.ProjectStartState_PROJECT_START_STATE_DONE, agent.GetId(), nil, nil
	d.tellStarter(ctx, s, fmt.Sprintf("its lead %s runs in run %s, in %s", agent.GetName(), s.RunId, s.Place.GetPath()))
	if err := d.putStart(ctx, s, nil); err != nil && !errors.Is(err, store.ErrNotFound) {
		d.log.Error("storing a project start", "start", s.Id, "err", err)
	}
}

func (d *Daemon) failStart(ctx context.Context, s *v1.ProjectStart, why error) {
	s.State, s.Error, s.Wait = v1.ProjectStartState_PROJECT_START_STATE_FAILED, errWords(why), nil
	if ctx.Err() != nil {
		s.Error = "agent-mesh was stopped meanwhile: start it again"
	}
	if err := d.putStart(ctx, s, nil); err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			d.log.Error("storing a failed project start", "start", s.Id, "err", err)
		}
		return // ended meanwhile: nobody waits for it
	}
	again := "then start it again"
	if s.Lead.GetGroup() == "" && isDir(s.Place.GetPath()) {
		again += " with `--path " + s.Place.Path + "`: its folder is there already"
	}
	d.tellStarter(ctx, s, "it failed: "+s.Error+". `mesh end-project-start --id "+s.Id+"` clears it; "+again)
	d.tellProjectLeft(ctx, s)
}

// runWaitingStart runs a waiting start there is room for, holding its job so a cancel can't cross it.
func (d *Daemon) runWaitingStart(ctx context.Context, s *v1.ProjectStart) {
	job := &projectJob{cancel: func() {}, done: make(chan struct{}), starting: true}
	if !d.projectJobs.add(s.Id, job) {
		return
	}
	defer close(job.done)
	defer d.projectJobs.remove(s.Id)
	by := s.Wait.GetBy()
	actx := auth.WithActor(ctx, by)
	r := d.store.Read(ctx)
	if run, err := r.GetRun(s.RunId); err != nil || run.Status != v1.RunStatus_RUN_STATUS_OPEN {
		d.failStart(actx, s, errors.New("its run was closed meanwhile"))
		return
	}
	// The daemon may have stopped between the agent's start and the row's: then it is there already.
	as := by.GetId()
	if s.StartedBy != nil {
		as = s.StartedBy.Id // it spawns in that lead's name (launchStart)
	}
	if _, resp, err := r.Mutation(as, "project-start-"+s.Id); err == nil {
		out := &v1.SpawnAgentResponse{}
		if proto.Unmarshal(resp, out) == nil && out.Agent != nil {
			d.startedAs(actx, s, out.Agent)
			return
		}
	}
	s.State = v1.ProjectStartState_PROJECT_START_STATE_STARTING
	err := d.putStart(actx, s, func(t *store.Tx) error {
		if ok, err := t.HasActiveToken(by.GetId()); err != nil {
			return err
		} else if !ok {
			return errors.New("who started it is gone from this computer meanwhile")
		}
		return nil
	})
	if errors.Is(err, store.ErrNotFound) {
		return // cancelled meanwhile
	}
	if err != nil {
		d.failStart(actx, s, err)
		return
	}
	d.launchStart(actx, s)
}

// holdForRoom holds an agent's spawn until there is room, as a patient one is held for a model (held.go). nil, nil
// leaves the refusal as it was.
func (d *Daemon) holdForRoom(ctx context.Context, actor *v1.Actor, m *v1.SpawnAgentRequest, w *v1.StartWait) (*connect.Response[v1.SpawnAgentResponse], error) {
	runID := cmp.Or(m.RunId, actor.RunId)
	role := m.Role
	if role == v1.AgentRole_AGENT_ROLE_UNSPECIFIED {
		role = v1.AgentRole_AGENT_ROLE_WORKER
	}
	run, err := d.store.Read(ctx).GetRun(runID)
	if err != nil || run.CreatedBy.GetClass() == v1.ActorClass_ACTOR_CLASS_HOST {
		return nil, nil // a guest run's lead mirrors a started agent, and a held answer has none
	}
	why := "this computer is short of memory"
	switch w.Kind {
	case v1.StartWaitKind_START_WAIT_KIND_AGENTS:
		why = "the host is at its limit of agents, or a person's start goes first"
	case v1.StartWaitKind_START_WAIT_KIND_MODEL:
		why = w.Text
	}
	return d.holdSpawn(ctx, actor, m, role, runID, m.Repo, why, "", true)
}

// roomGapOpen reports whether the last waited start is long enough ago for the next.
func (d *Daemon) roomGapOpen() bool {
	return d.now().UnixNano()-d.roomStarted.Load() >= int64(roomGap)
}

// modelDue reports whether a wait is due another try. Room is read before trying; whether a local model is busy is
// only learnt by trying, so that one is tried a gap apart, not at every look.
func (d *Daemon) modelDue(id string, w *v1.StartWait) bool {
	if w.GetKind() != v1.StartWaitKind_START_WAIT_KIND_MODEL {
		return true
	}
	if at, ok := d.modelTried.Load(id); ok && d.now().Sub(at.(time.Time)) < roomGap {
		return false
	}
	d.modelTried.Store(id, d.now())
	return true
}

// startWaiting runs what people and stopped agents wait with, oldest first: one start a gap. It reports whether one
// still waits for room or has just started, so what agents queued waits behind it.
func (d *Daemon) startWaiting(ctx context.Context) (blocked bool) {
	r := d.store.Read(ctx)
	starts, err := r.ListProjectStarts()
	if err != nil {
		d.log.Warn("reading the waiting starts", "err", err)
		return false
	}
	agents, err := r.ListAgents("")
	if err != nil {
		d.log.Warn("reading the waiting agents", "err", err)
		return false
	}
	starts = slices.DeleteFunc(starts, func(s *v1.ProjectStart) bool {
		return s.State != v1.ProjectStartState_PROJECT_START_STATE_WAITING || d.projectJobs.get(s.Id) != nil
	})
	slices.SortStableFunc(starts, func(a, b *v1.ProjectStart) int { return a.CreatedAt.AsTime().Compare(b.CreatedAt.AsTime()) })
	agents = slices.DeleteFunc(agents, func(a *v1.Agent) bool { return a.Waits == nil })
	person := func(a *v1.Agent) int {
		if a.Waits.GetBy().GetClass() == v1.ActorClass_ACTOR_CLASS_DEVICE {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(agents, func(a, b *v1.Agent) int {
		return cmp.Or(person(a)-person(b), a.Waits.GetSince().AsTime().Compare(b.Waits.GetSince().AsTime()))
	})
	personWaits := false
	defer func() { d.personWaits.Store(personWaits) }()
	for _, s := range starts {
		if ctx.Err() != nil {
			return true
		}
		if w := d.roomNow(d.store.Read(ctx), ""); w != nil {
			personWaits, blocked = true, true
			d.keepStartWait(ctx, s, w)
			continue
		}
		if !d.roomGapOpen() {
			personWaits, blocked = true, true
			continue
		}
		if !d.modelDue(s.Id, s.Wait) {
			continue
		}
		d.runWaitingStart(ctx, s)
		if s.State == v1.ProjectStartState_PROJECT_START_STATE_DONE {
			d.roomStarted.Store(d.now().UnixNano())
			blocked = true
		} else if s.State == v1.ProjectStartState_PROJECT_START_STATE_WAITING &&
			s.Wait.GetKind() != v1.StartWaitKind_START_WAIT_KIND_MODEL {
			personWaits, blocked = true, true
		}
	}
	for _, a := range agents {
		if ctx.Err() != nil {
			return true
		}
		isPerson := person(a) == 0
		if w := d.roomNow(d.store.Read(ctx), a.Id); w != nil {
			personWaits, blocked = personWaits || isPerson, true
			d.keepAgentWait(ctx, a.Id, w)
			continue
		}
		if !d.roomGapOpen() {
			personWaits, blocked = personWaits || isPerson, true
			continue
		}
		if !d.modelDue(a.Id, a.Waits) {
			continue
		}
		if d.resumeWaiting(ctx, a) {
			d.roomStarted.Store(d.now().UnixNano())
			blocked = true
		}
	}
	return blocked
}

// sameWait reports whether new numbers say nothing the row doesn't.
func sameWait(a, b *v1.StartWait) bool { return proto.Equal(a, waitsAs(proto.CloneOf(b), a)) }

func (d *Daemon) keepStartWait(ctx context.Context, s *v1.ProjectStart, w *v1.StartWait) {
	if sameWait(s.Wait, w) {
		return
	}
	s.Wait = waitsAs(w, s.Wait)
	if err := d.putStart(auth.WithActor(ctx, meshdActor), s, nil); err != nil && !errors.Is(err, store.ErrNotFound) {
		d.log.Warn("storing what a start waits for", "start", s.Id, "err", err)
	}
}

// setWaitsTx records on a stopped agent what it waits for, nil for nothing, and tells the apps. The caller stores
// the agent.
func setWaitsTx(tx *store.Tx, a *v1.Agent, w *v1.StartWait) error {
	a.Waits = w
	_, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id,
		Payload: &v1.Event_AgentWaitsChanged{AgentWaitsChanged: &v1.AgentWaitsChanged{Waits: w}}})
	return err
}

// waitForRoomTx marks a stopped agent to be resumed once there is room, as by.
func (d *Daemon) waitForRoomTx(tx *store.Tx, a *v1.Agent, w *v1.StartWait, by *v1.Actor) error {
	w.Since, w.By = timestamppb.New(tx.Now()), &v1.Actor{Id: by.GetId(), Class: by.GetClass(), Name: by.GetName()}
	if a.Waits != nil && a.Waits.By.GetClass() == v1.ActorClass_ACTOR_CLASS_DEVICE {
		w.Since, w.By = a.Waits.Since, a.Waits.By // a person's wait stays theirs
	}
	if err := setWaitsTx(tx, a, w); err != nil {
		return err
	}
	return tx.PutAgent(a)
}

// keepAgentWait stores new numbers on a waiting agent, or with nil ends its wait.
func (d *Daemon) keepAgentWait(ctx context.Context, id string, w *v1.StartWait) {
	err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		a, err := tx.GetAgent(id)
		if err != nil || a.Waits == nil {
			return err
		}
		if w != nil {
			if sameWait(a.Waits, w) {
				return nil
			}
			w = waitsAs(w, a.Waits)
		}
		if err := setWaitsTx(tx, a, w); err != nil {
			return err
		}
		return tx.PutAgent(a)
	})
	if err != nil && ctx.Err() == nil {
		d.log.Warn("storing what an agent waits for", "agent", id, "err", err)
	}
}

// resumeWaiting resumes an agent there is room for: as the person who asked, else as the daemon. It reports whether
// the agent was asked back.
func (d *Daemon) resumeWaiting(ctx context.Context, a *v1.Agent) bool {
	if !stopped(a) && !asleep(a) || a.PendingReopen != nil {
		d.keepAgentWait(ctx, a.Id, nil)
		return false
	}
	by := a.Waits.GetBy()
	if by.GetClass() != v1.ActorClass_ACTOR_CLASS_DEVICE {
		by = meshdActor
	}
	mid := "waitresume:" + a.Id + ":" + strconv.FormatInt(a.Waits.GetSince().AsTime().UnixNano(), 36)
	_, err := d.resumeAgent(auth.WithActor(ctx, by), connect.NewRequest(&v1.ResumeAgentRequest{
		Meta: &v1.RequestMeta{MutationId: mid}, Agent: a.Id}), false)
	if ctx.Err() != nil {
		return false
	}
	if w := roomWait(err); w != nil {
		d.keepAgentWait(ctx, a.Id, w)
		return false
	}
	if err != nil {
		d.log.Info("a waiting agent was not resumed", "agent", a.Name, "err", err)
	}
	d.keepAgentWait(ctx, a.Id, nil) // back, or refused for good: its queued message stays
	return err == nil
}
