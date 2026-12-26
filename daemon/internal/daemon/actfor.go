package daemon

// Acting for a run one was given to lead (runlead.go). An agent's token is of its own run, and every check in the daemon
// compares that run with the one a call is about. So a lead's call about a run it leads is made as that run's: the actor
// keeps its id and takes the run's id. This file is the one place that decides it, from Run.lead_id alone, and `write` asks
// again inside the transaction (stillLeads).

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// actsAsItself are the actions that are never made as another run's: they name a run for another reason, or are the user's
// in a run one was given (stopping it, putting a session in its lead's place).
var actsAsItself = map[string]bool{
	"HandOverRun": true, "StopRun": true, "AdoptSession": true, "ReportHook": true, "ReadInbox": true,
	"ReopenRecording": true, "NameRecordingSpeakers": true, "ResetRoot": true,
	"HoldLease": true, "LeaseHeld": true, "DropLease": true,
}

// stoodDownMay are the writes left to a lead whose run another leads: its own mail and session, and taking the run back.
var stoodDownMay = map[string]bool{
	"HandOverRun": true, "ReportHook": true, "ReadInbox": true, "SendMessage": true, "AddTools": true,
	"ReleaseLocalEngine": true, "ReportBug": true, "RequestFeature": true, "Complete": true,
	"TakeShared": true, "FreeShared": true,
}

// lendsAccess are the actions that write nothing here but act outside, with what the user lends an agent: a stored secret, a
// server, a connected service. A lead whose run another leads has them only while it leads a run itself.
var lendsAccess = map[string]bool{
	"RunWithSecret": true, "RequestSecretUse": true, "SSHSign": true, "SSHSudo": true, "CallConnector": true,
}

type (
	actingCtxKey struct{} // the led run a call is made for
	ownRunCtxKey struct{} // the caller's own run, for a write that a lead which handed it over may not make
	asLeadCtxKey struct{} // an asLead: the daemon acts as a run's lead, on what that lead left to be done later
)

// asLead is the lead a held task or a schedule acts as, its run, and whether that lead must be live too.
type asLead struct {
	run, lead string
	live      bool
}

// actingFor is the run a call is made for by a lead of another run, "" for every other call.
func actingFor(ctx context.Context) string {
	id, _ := ctx.Value(actingCtxKey{}).(string)
	return id
}

// leadsNow reports whether that lead leads its run now and, with live, is not stopped. What a lead left to be done later acts in its
// name without its token, so it goes out only while this holds.
func leadsNow(r store.Reader, as asLead) (bool, error) {
	lead, err := runRoot(r, as.run)
	if err != nil {
		return false, err
	}
	return lead.Id == as.lead && !(as.live && stopped(lead)), nil
}

// stillLeads refuses a call made for a run that changed lead since it began.
func stillLeads(ctx context.Context, r store.Reader) error {
	if as, ok := ctx.Value(asLeadCtxKey{}).(asLead); ok {
		if leads, err := leadsNow(r, as); err != nil || leads {
			return err
		}
		return failedPrecondition("%s does not lead run %s any more", auth.ActorFrom(ctx).GetName(), as.run)
	}
	id, own := actingFor(ctx), false
	if id == "" {
		if id, own = ctx.Value(ownRunCtxKey{}).(string); !own {
			return nil
		}
	}
	run, err := r.GetRun(id)
	if own && errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if run.LeadId != auth.ActorFrom(ctx).GetId() && (!own || run.LeadId != "") {
		return failedPrecondition("%s changed lead meanwhile: nothing was done", runLabel(run))
	}
	return nil
}

type leadInterceptor struct{ d *Daemon }

func (l leadInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		if req.Spec().IsClient {
			return next(ctx, req)
		}
		msg, _ := req.Any().(proto.Message)
		ctx, err := l.d.actAs(ctx, req.Spec().Procedure, msg)
		if err != nil {
			return nil, err
		}
		return next(ctx, req)
	}
}

func (l leadInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

// A stream names no run to act for: a root may read other runs already. Only what a stood-down lead may not do is refused.
func (l leadInterceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		ctx, err := l.d.actAs(ctx, conn.Spec().Procedure, nil)
		if err != nil {
			return err
		}
		return next(ctx, conn)
	}
}

// actAs is the context a root's call runs under: as itself, or as the lead of the run the call is about.
func (d *Daemon) actAs(ctx context.Context, procedure string, msg proto.Message) (context.Context, error) {
	actor := auth.ActorFrom(ctx)
	name := path.Base(procedure)
	if actor.GetClass() != v1.ActorClass_ACTOR_CLASS_ROOT || actor.RunId == "" || name == "ReportHook" {
		return ctx, nil
	}
	r := d.store.Read(ctx)
	led, err := ledRuns(r, actor.Id)
	if err != nil {
		return ctx, err
	}
	if len(led) > 0 && !actsAsItself[name] && msg != nil {
		id, err := d.runNamed(r, actor, led, name, msg)
		if err != nil {
			return ctx, err
		}
		if id != "" {
			as := proto.Clone(actor).(*v1.Actor)
			as.RunId = id
			return context.WithValue(auth.WithActor(ctx, as), actingCtxKey{}, id), nil
		}
	}
	if act := d.reg.Get(procedure); act != nil && act.Write && !stoodDownMay[name] || lendsAccess[name] && len(led) == 0 {
		run, err := r.GetRun(actor.RunId)
		if err == nil && run.LeadId != "" && run.LeadId != actor.Id {
			lead := run.LeadId
			if a, err := r.GetAgent(lead); err == nil {
				lead = a.Name
			}
			return ctx, denied("%s leads your run now: it acts on it, not you (`mesh hand-over --run-id %s --why \"…\"` asks for it back)", lead, run.Id)
		}
		return context.WithValue(ctx, ownRunCtxKey{}, actor.RunId), nil
	}
	return ctx, nil
}

// runNamed is the led run a request is about, "" when it is about none: the run it names, else the run of the agent, the
// held task, the backlog item or the pull request it names. One about the run's own lead is never made as the run's: what a lead
// may do to its run's agents (type into them, stop them, watch them) is not its to do to another lead, whose session may be
// the user's own or lead runs this one does not.
func (d *Daemon) runNamed(r store.Reader, actor *v1.Actor, led []*v1.Run, name string, msg proto.Message) (string, error) {
	leads := func(id string) string {
		for _, run := range led {
			if run.Id == id {
				return id
			}
		}
		return ""
	}
	field := func(n string) string {
		f := msg.ProtoReflect().Descriptor().Fields().ByName(protoreflect.Name(n))
		if f == nil || f.Kind() != protoreflect.StringKind || f.IsList() {
			return ""
		}
		return strings.TrimSpace(msg.ProtoReflect().Get(f).String())
	}
	run := field("run_id")
	if name == "Ask" {
		run = field("run")
	}
	if run != "" {
		if leads(run) == "" {
			return "", nil
		}
		led = slices.DeleteFunc(slices.Clone(led), func(l *v1.Run) bool { return l.Id != run })
	}
	for _, n := range []string{"agent", "to"} {
		ref := field(n)
		if ref == "" || ref == "parent" || ref == userRecipient {
			continue
		}
		a, err := agentNamed(r, actor, led, ref, run != "")
		switch {
		case err != nil:
			return "", err
		case a != nil && a.Role == v1.AgentRole_AGENT_ROLE_ROOT:
			return "", nil
		case a != nil:
			return a.RunId, nil
		}
		return run, nil
	}
	if run != "" {
		return run, nil
	}
	switch name {
	case "CancelHeldTask", "SendHeldTask":
		if h, err := r.GetHeldTask(field("id")); err == nil {
			return leads(h.RunId), nil
		}
		if a, err := r.GetAsk(field("id")); name == "CancelHeldTask" && err == nil {
			return leads(a.RunId), nil // a queued question's id
		}
	case "RemoveBacklogItem", "RequestBacklogStart":
		if b, err := r.GetBacklogItem(field("id")); err == nil {
			return leads(b.RunId), nil
		}
	case "HoldPullRequest", "SetPullRequestClass", "RecordVerdict":
		url := field("url")
		if url == "" {
			url = field("pr")
		}
		if !strings.Contains(url, "://") {
			return "", nil // a number is one of the caller's own run's; --run-id names another
		}
		prs, err := r.PRsByURL(url)
		if err != nil {
			return "", err
		}
		for _, p := range prs {
			if a, err := r.GetAgent(p.AgentId); err == nil && leads(a.RunId) != "" {
				return a.RunId, nil
			}
		}
	}
	return "", nil
}

// agentNamed is the agent of a led run that a reference names, nil for none: an id, `<run>/<name>`, or a name. A name that is in
// the caller's own run and in one it leads is refused, not guessed, unless the call names the run.
func agentNamed(r store.Reader, actor *v1.Actor, led []*v1.Run, ref string, inRun bool) (*v1.Agent, error) {
	a, err := r.GetAgent(ref)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if err == nil {
		if slices.ContainsFunc(led, func(run *v1.Run) bool { return run.Id == a.RunId }) {
			return a, nil
		}
		return nil, nil
	}
	in, short, qualified := strings.Cut(ref, "/")
	if !qualified {
		short = ref
	}
	var found []*v1.Agent
	for _, run := range led {
		if qualified && run.Id != in {
			continue
		}
		as, err := r.AgentsNamed(run.Id, short)
		if err != nil {
			return nil, err
		}
		found = append(found, as...)
	}
	if len(found) == 0 {
		return nil, nil
	}
	if !qualified && !inRun {
		own, err := r.AgentsNamed(actor.RunId, short)
		if err != nil {
			return nil, err
		}
		found = append(found, own...)
	}
	if len(found) > 1 {
		ids := make([]string, len(found))
		for i, a := range found {
			ids[i] = a.Id + " (run " + a.RunId + ")"
		}
		return nil, invalid("%q is in several runs you lead: name it by id: %s", ref, strings.Join(ids, ", "))
	}
	return found[0], nil
}
