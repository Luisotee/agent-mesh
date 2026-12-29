package daemon

import (
	"context"
	"sort"
	"strconv"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
)

// before is the store's order of messages: time to the nanosecond, then id as bytes.
func before(a, b *v1.Message) bool {
	ta, tb := a.CreatedAt.AsTime(), b.CreatedAt.AsTime()
	if !ta.Equal(tb) {
		return ta.Before(tb)
	}
	return a.Id < b.Id
}

// leadFirst orders a run's agents the way the apps do: the lead (a root) first, then by start, then by name. A live
// root comes before a retired one: after a switch the run keeps its retired old lead, and the live one speaks for it.
func leadFirst(agents []*v1.Agent) {
	sort.SliceStable(agents, func(i, j int) bool {
		a, b := agents[i], agents[j]
		ar, br := a.Role == v1.AgentRole_AGENT_ROLE_ROOT, b.Role == v1.AgentRole_AGENT_ROLE_ROOT
		if ar != br {
			return ar
		}
		if ar {
			al, bl := a.State != v1.AgentState_AGENT_STATE_RETIRED, b.State != v1.AgentState_AGENT_STATE_RETIRED
			if al != bl {
				return al
			}
		}
		if !a.CreatedAt.AsTime().Equal(b.CreatedAt.AsTime()) {
			return a.CreatedAt.AsTime().Before(b.CreatedAt.AsTime())
		}
		return a.Name < b.Name
	})
}

// readyToMerge reports whether a pull request is open, not a draft, its checks pass and the read is fresh: ready for
// whoever merges it. `decide` tells a PR becoming so, and `ListWaiting` lists it until it is merged.
func readyToMerge(pr *v1.PullRequest) bool {
	return pr.State == "open" && !pr.Draft && pr.Checks == "pass" && !pr.Stale
}

func waitingKind(m *v1.Message) v1.WaitingKind {
	if m.Type == v1.MessageType_MESSAGE_TYPE_PLAN {
		return v1.WaitingKind_WAITING_KIND_PLAN
	}
	return v1.WaitingKind_WAITING_KIND_QUESTION
}

// ListWaiting lists what waits on the user, each marked `for_user` when the user is the one to act (the rest is what
// the run's lead handles: a worker's plan or question to a lead the user lets decide). In an open run: a plan or a question sent to the run's lead that no
// answer to its author followed, unless the author has exited (nobody is left to hear the answer; a retired one
// is woken by the answer, so it still counts); and every agent stopped at a prompt, by the state it shows (a
// prompt left unanswered past the unknown threshold shows as unknown, and drops out, as it does in a listing).
// The user may answer in the lead's place, and the lead answering first closes the item.
func (d *Daemon) ListWaiting(ctx context.Context, req *connect.Request[v1.ListWaitingRequest]) (*connect.Response[v1.ListWaitingResponse], error) {
	runID, err := scopedRun(auth.ActorFrom(ctx), req.Msg.RunId)
	if err != nil {
		return nil, err
	}
	r := d.store.Read(ctx)
	runs, err := r.ListRuns(false)
	if err != nil {
		return nil, err
	}
	type item struct {
		w *v1.Waiting
		m *v1.Message
	}
	var items []item
	var prompts, mergeable []*v1.Waiting
	asked, err := r.Waiting(userRecipient)
	if err != nil {
		return nil, err
	}
	askedOf := map[string][]*v1.Message{}
	for _, m := range asked {
		askedOf[m.RunId] = append(askedOf[m.RunId], m)
	}
	for _, run := range runs {
		if runID != "" && run.Id != runID {
			continue
		}
		agents, err := r.ListAgents(run.Id)
		if err != nil {
			return nil, err
		}
		byID := map[string]*v1.Agent{}
		for i, a := range agents {
			agents[i] = d.agentView(a)
			byID[a.Id] = agents[i]
		}
		leadFirst(agents)
		if len(agents) == 0 {
			continue
		}
		if req := run.LeadRequest; req != nil {
			mergeable = append(mergeable, &v1.Waiting{Kind: v1.WaitingKind_WAITING_KIND_HAND_OVER, RunId: run.Id, AgentId: req.LeadId,
				Detail: req.AgentName + " asks to lead this run: " + req.Why, ForUser: req.WaitsFor == v1.LeadWait_LEAD_WAIT_USER})
		}
		if lead, err := d.runRoot(r, run.Id); err == nil {
			if byID[lead.Id] == nil { // another run's lead leads it
				byID[lead.Id] = d.agentView(lead)
			}
			// The store keeps what waits (plans and questions no answer has followed): a read of the open items,
			// not of the lead's and each author's whole inbox.
			open, err := r.Waiting(lead.Id)
			if err != nil {
				return nil, err
			}
			// What the lead put to the user (`mesh send user`) waits on the user alone.
			for _, m := range askedOf[run.Id] {
				if a := byID[m.From.GetId()]; a != nil && a.State != v1.AgentState_AGENT_STATE_EXITED {
					items = append(items, item{&v1.Waiting{Kind: waitingKind(m), RunId: run.Id, AgentId: m.From.GetId(), Message: m, ForUser: true}, m})
				}
			}
			for _, m := range open {
				author := byID[m.From.GetId()]
				if author == nil || author.State == v1.AgentState_AGENT_STATE_EXITED {
					continue
				}
				// A plan is the user's where the user approves plans; a worker's question to its lead is the lead's.
				forUser := m.Type == v1.MessageType_MESSAGE_TYPE_PLAN && d.userApprovesPlans(r, run, author.Repo)
				items = append(items, item{&v1.Waiting{Kind: waitingKind(m), RunId: run.Id, AgentId: author.Id, Message: m, ForUser: forUser}, m})
			}
			// A worker that stands still on a person waits on the lead, who can settle it (standstill.go).
			standing, err := personWaits(r, run.Id, agents)
			if err != nil {
				return nil, err
			}
			for _, m := range standing {
				items = append(items, item{&v1.Waiting{Kind: waitingKind(m), RunId: run.Id, AgentId: m.From.GetId(), Message: m}, m})
			}
		}
		for _, a := range agents {
			if a.State == v1.AgentState_AGENT_STATE_NEEDS_INPUT {
				// A worker's tool prompt its lead holds is the lead's to answer: the user's only once the hold ends.
				prompts = append(prompts, &v1.Waiting{Kind: v1.WaitingKind_WAITING_KIND_INPUT, RunId: run.Id, AgentId: a.Id, Detail: orDefault(d.perms.asks(a.Id), a.StateDetail), ForUser: !d.perms.heldForParent(a.Id)})
			}
			// A request the daemon holds for the user on the agent's call (a root pairing a host): the agent itself
			// went on, so its state says nothing of it.
			for _, p := range d.perms.daemonHeldFor(a.Id) {
				prompts = append(prompts, &v1.Waiting{Kind: v1.WaitingKind_WAITING_KIND_INPUT, RunId: run.Id, AgentId: a.Id, Detail: p.Tool + ": " + p.Summary, ForUser: true})
			}
		}
		// A pull request ready to merge that the user merges.
		for _, a := range agents {
			if a.Role == v1.AgentRole_AGENT_ROLE_ROOT || a.State == v1.AgentState_AGENT_STATE_RETIRED {
				continue
			}
			prs, err := r.AgentPRs(a.Id)
			if err != nil {
				return nil, err
			}
			for _, pr := range prs {
				if readyToMerge(pr) && (pr.Held || d.userMerges(r, run, a.Repo)) {
					mergeable = append(mergeable, &v1.Waiting{Kind: v1.WaitingKind_WAITING_KIND_PR, RunId: run.Id, AgentId: a.Id,
						Detail: "#" + strconv.Itoa(int(pr.Number)), ForUser: true, PrUrl: pr.Url})
				}
			}
		}
	}
	sort.SliceStable(items, func(i, j int) bool { return before(items[i].m, items[j].m) })
	out := &v1.ListWaitingResponse{}
	for _, it := range items {
		out.Waiting = append(out.Waiting, it.w)
	}
	out.Waiting = append(out.Waiting, prompts...)
	out.Waiting = append(out.Waiting, mergeable...)
	asks, err := r.AskedNotices(false)
	if err != nil {
		return nil, err
	}
	ready, err := r.AskedNotices(true)
	if err != nil {
		return nil, err
	}
	for _, w := range out.Waiting {
		switch {
		case !w.ForUser:
		case w.Kind == v1.WaitingKind_WAITING_KIND_PR:
			w.NoticeSeq = ready[w.AgentId]
		default:
			w.NoticeSeq = asks[w.AgentId]
		}
	}
	return connect.NewResponse(out), nil
}
