package daemon

// A limited asker, researcher or courier is replaced, not waited for (the one rule for the roles that carry no worktree).
// Each is replaced once, by a fresh agent on another CLI that takes its question, and the limited one is retired, so no
// late `done` comes after its reset. A courier whose prompt the app already has is replaced by a courier that reopens
// that chat (its `SUBMITTED:` line, COURIER.md) and collects the answer there, a started Deep Research included; a
// courier with nothing submitted starts a new chat. A site that is held falls back to a CLI researcher. A worker moves
// by `moveLimitedCrossCLI`, a root by `switchLead`, and a member of a round by `replaceStuckReviewers` and
// `replaceLimitedSecurity`: those paths are not here.

import (
	"context"
	"path/filepath"
	"strings"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// submittedPrefix opens a courier's line that names the chat its prompt was submitted in (COURIER.md).
const submittedPrefix = "SUBMITTED:"

// courierAtLimit is whether an agent is at its usage limit now: LIMITED, or retired at one to be resumed when it ends
// (retireLimitedPass), which a replacement must stop for good.
func courierAtLimit(a *v1.Agent) bool {
	if a.State == v1.AgentState_AGENT_STATE_LIMITED {
		return true
	}
	_, retired := limitRetiredUntil(a)
	return retired
}

// courierSiteOf is the site a courier serves, from its name `<repo>-<site>-courier-…`, "" when the name has no site.
func courierSiteOf(a *v1.Agent) string {
	prefix := filepath.Base(a.Repo) + "-"
	i := strings.Index(a.Name, "-courier-")
	if !strings.HasPrefix(a.Name, prefix) || i < len(prefix) {
		return ""
	}
	return a.Name[len(prefix):i]
}

// submittedChatOf is the chat a courier's prompt was submitted in, and its mode ("chat" or "Deep Research"), from the
// last `SUBMITTED: <url> <mode>` line the courier sent. "" when it submitted nothing.
func submittedChatOf(msgs []*v1.Message, a *v1.Agent) (url, mode string) {
	for _, m := range msgs {
		if foreignMsg(m) || m.From.GetId() != a.Id || m.Type != v1.MessageType_MESSAGE_TYPE_INFO {
			continue
		}
		body := strings.TrimSpace(m.Body)
		if !strings.HasPrefix(body, submittedPrefix) {
			continue
		}
		fields := strings.Fields(strings.TrimPrefix(body, submittedPrefix))
		if len(fields) == 0 || !strings.HasPrefix(fields[0], "https://") {
			continue
		}
		url, mode = fields[0], strings.Join(fields[1:], " ")
	}
	return url, mode
}

// retireReplaced retires a limited agent its replacement has taken over (it stops for good, a limit-retired one loses
// the mark that would resume it), under its lock.
func (d *Daemon) retireReplaced(ctx context.Context, agentID, reason string) error {
	mu := d.agentLock(agentID)
	mu.Lock()
	defer mu.Unlock()
	err := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
		a, err := tx.GetAgent(agentID)
		if err != nil {
			return err
		}
		_, err = d.retireTx(tx, a, reason)
		return err
	})
	if err != nil {
		return err
	}
	return d.finishRetire(ctx, agentID)
}

// replaceLimitedAskers is the periodic pass for askers and researchers (not couriers, not a round's members): a limited
// one is replaced once by a fresh ask on another CLI with its question, the replacement's `done` going to the same
// caller, and the limited one is retired. The routing pick skips the model the limit holds.
func (d *Daemon) replaceLimitedAskers(ctx context.Context) {
	r := d.store.Read(ctx)
	all, err := r.AllAgents()
	if err != nil {
		return
	}
	for _, a := range all {
		if ctx.Err() != nil {
			return
		}
		if (a.Role != v1.AgentRole_AGENT_ROLE_ASKER && a.Role != v1.AgentRole_AGENT_ROLE_RESEARCHER) || isCourier(a) ||
			a.RemoteId != "" || !courierAtLimit(a) || a.PendingReopen != nil {
			continue
		}
		if ask, _, err := collecting(r, a.Id, a.ParentId); err != nil || ask != nil {
			continue // a round's member: the round replaces it (replaceStuckReviewers) or settles it
		}
		ask := courierAskOf(r, a)
		if ask == nil || (ask.Kind != v1.AskKind_ASK_KIND_QUESTION && ask.Kind != v1.AskKind_ASK_KIND_RESEARCH) {
			continue
		}
		if d.courierRerun(r, a) || !d.rerunTry(a.Id) {
			continue // replaced already, or tried once in this daemon's life
		}
		caller, err := d.getAgent(r, ask.CallerId)
		if err != nil || stopped(caller) || caller.State == v1.AgentState_AGENT_STATE_ERROR {
			continue // its answer would reach nobody
		}
		actor := &v1.Actor{Class: ClassOf(caller.Role), Id: caller.Id, Name: caller.Name, RunId: caller.RunId}
		actx := auth.WithActor(withoutWebApp(ctx), actor)
		research := a.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER
		if _, err := d.askFresh(actx, &v1.AskRequest{Repo: ask.Repo, Slug: rerunSlug(a)}, ask.Body, research); err != nil {
			d.rerunUntry(a.Id) // no CLI usable now: the next pass tries again
			d.log.Debug("replacing a limited asker", "agent", a.Name, "err", err)
			continue
		}
		if err := d.retireReplaced(ctx, a.Id, "replaced by a fresh ask on another CLI: its usage limit"); err != nil {
			d.log.Warn("retiring a replaced asker", "agent", a.Name, "err", err)
		}
	}
}

// replaceLimitedCourier starts the replacement of a courier at its usage limit: a courier of the same site that reopens
// the chat its prompt was submitted in when it had submitted (its `SUBMITTED:` line), else one with a new chat. It
// reports false, starting nothing, when the site is held or its recipe is gone: the caller then falls back to a CLI
// researcher. The replacement is recorded on the limited courier (courierReplacedKey) before the caller retires it.
func (d *Daemon) replaceLimitedCourier(ctx context.Context, r store.Reader, a *v1.Agent, caller *v1.Agent, ask *v1.Ask) bool {
	site := courierSiteOf(a)
	w, err := d.webappOn(r, site)
	if site == "" || err != nil || !d.webappHeld(r, site, d.now()).IsZero() {
		return false
	}
	msgs, err := r.RunMessages(a.RunId, "", -1)
	if err != nil {
		return false
	}
	url, mode := submittedChatOf(msgs, a)
	deep := mode == "Deep Research"
	if v, merr := r.Meta(courierDeepKey(a.Id)); merr == nil && v == "1" {
		deep = true
	}
	resume := ""
	if url != "" {
		resume = url
		if mode != "" {
			resume += " (" + mode + ")"
		}
	}
	actor := &v1.Actor{Class: ClassOf(caller.Role), Id: caller.Id, Name: caller.Name, RunId: caller.RunId}
	ag, _, err := d.startCourier(auth.WithActor(ctx, actor), actor, nil, a.Repo, "rerun", w, ask.Body, deep, "", webappPickReq{}, resume)
	if err != nil || ag == nil {
		d.rerunUntry(a.Id)
		d.log.Debug("replacing a limited courier", "courier", a.Name, "err", err)
		return false
	}
	err = d.store.Write(context.WithoutCancel(ctx), meshActor, "", func(tx *store.Tx) error {
		return tx.PutMeta(courierReplacedKey(a.Id), ag.Id)
	})
	if err != nil {
		d.log.Warn("recording a courier's replacement", "courier", a.Name, "err", err)
	}
	return true
}

// courierDeepKey is the meta key of a courier started for a Deep Research report.
func courierDeepKey(agentID string) string { return "courierDeep:" + agentID }

// courierReplacedKey is the meta key naming the courier that replaced a limited one (so a re-run is not started twice).
func courierReplacedKey(agentID string) string { return "courierReplaced:" + agentID }
