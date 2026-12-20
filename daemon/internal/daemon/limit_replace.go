package daemon

// A limited asker, researcher or courier is replaced, not waited for (the one rule for the roles that carry no worktree).
// Each is replaced, at most limitChainMax times in a chain, by a fresh agent on another CLI that takes its question, and
// the limited one is retired, so no
// late `done` comes after its reset. A courier whose prompt the app already has is replaced by a courier that reopens
// that chat (its `SUBMITTED:` line, COURIER.md) and collects the answer there, a started Deep Research included; a
// courier with nothing submitted starts a new chat. A site that is held falls back to a CLI researcher. A worker moves
// by `moveLimitedCrossCLI`, a root by `switchLead`, and a member of a round by `replaceStuckReviewers` and
// `replaceLimitedReviewers` (a reviewer asked alone): those paths are not here.

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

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
		if d.courierRerun(r, a) {
			// Replaced already: its limit is the replaced one's, so retire it if the retire did not land (a daemon that died
			// between the start and the retire would otherwise let it resume at its reset and answer twice).
			if err := d.retireReplaced(ctx, a.Id, "replaced by a fresh ask on another CLI: its usage limit"); err != nil {
				d.log.Warn("retiring a replaced asker", "agent", a.Name, "err", err)
			}
			continue
		}
		if !replacedAsker(a) {
			continue // a judge, a profile or a launch flag: the question alone would not be the same question
		}
		if rep, err := lastReport(r, a); err != nil || rep != nil {
			continue // it answered already (or cannot be read): a limit on a follow-up is not the question it answered
		}
		if limitChainFull(r, a) {
			d.capLimitedChain(ctx, r, a)
			continue
		}
		if !d.limitOutlasts(r, a, d.askTimeoutOf(r)) {
			continue // the limit ends within the wait: its own reopen takes it
		}
		if ask, _, err := collecting(r, a.Id, a.ParentId); err != nil || ask != nil {
			continue // a round's member: the round replaces it (replaceStuckReviewers) or settles it
		}
		ask := courierAskOf(r, a)
		if ask == nil || (ask.Kind != v1.AskKind_ASK_KIND_QUESTION && ask.Kind != v1.AskKind_ASK_KIND_RESEARCH) {
			continue
		}
		if !d.rerunTry(a.Id) {
			continue // tried once in this daemon's life
		}
		caller, err := d.getAgent(r, ask.CallerId)
		if err != nil || stopped(caller) || caller.State == v1.AgentState_AGENT_STATE_ERROR {
			continue // its answer would reach nobody
		}
		actor := &v1.Actor{Class: ClassOf(caller.Role), Id: caller.Id, Name: caller.Name, RunId: caller.RunId}
		actx := auth.WithActor(withoutWebApp(ctx), actor)
		research := a.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER
		res, err := d.askFresh(actx, &v1.AskRequest{Repo: ask.Repo, Slug: rerunSlug(a)}, ask.Body, research)
		if err != nil {
			d.rerunUntry(a.Id) // no CLI usable now: the next pass tries again
			d.log.Debug("replacing a limited asker", "agent", a.Name, "err", err)
			continue
		}
		if len(res.Msg.Agents) > 0 {
			err := d.store.Write(context.WithoutCancel(ctx), meshActor, "", func(tx *store.Tx) error {
				return recordReplacement(tx, r, a, res.Msg.Agents[0].Id)
			})
			if err != nil {
				d.log.Warn("recording an asker's replacement", "agent", a.Name, "err", err)
			}
		}
		if err := d.retireReplaced(ctx, a.Id, "replaced by a fresh ask on another CLI: its usage limit"); err != nil {
			d.log.Warn("retiring a replaced asker", "agent", a.Name, "err", err)
		}
	}
}

// replaceLimitedCourier starts the replacement of a courier at its usage limit: a courier of the same site that reopens
// the chat its prompt was submitted in when it had submitted (its `SUBMITTED:` line), else one with a new chat. It
// reports started when the replacement runs, and fallback when the site is held or its recipe is gone, so the caller
// takes a CLI researcher; any other failure is retried on a later pass. A submitted chat that is not on one of the
// recipe's origins is not reopened (the prompt may be running there): the replacement waits.
func (d *Daemon) replaceLimitedCourier(ctx context.Context, r store.Reader, a *v1.Agent, caller *v1.Agent, ask *v1.Ask) (started, fallback bool) {
	site := courierSiteOf(a)
	w, err := d.webappOn(r, site)
	if site == "" || err != nil || !d.webappHeld(r, site, d.now()).IsZero() {
		return false, true
	}
	msgs, err := r.RunMessages(a.RunId, "", -1)
	if err != nil {
		return false, false
	}
	url, mode := submittedChatOf(msgs, a)
	if url != "" && !onOrigins(url, w.Origins) {
		d.log.Warn("a limited courier's submitted chat is not on its recipe's origins: not reopened", "courier", a.Name)
		return false, false
	}
	if mode != "Deep Research" {
		mode = "chat" // the line's mode is free text from the page: only the two modes are passed on
	}
	deep := mode == "Deep Research"
	if v, merr := r.Meta(courierDeepKey(a.Id)); merr == nil && v == "1" {
		deep = true
	}
	resume := ""
	if url != "" {
		resume = url + " (" + mode + ")"
	}
	actor := &v1.Actor{Class: ClassOf(caller.Role), Id: caller.Id, Name: caller.Name, RunId: caller.RunId}
	ag, _, err := d.startCourier(auth.WithActor(ctx, actor), actor, nil, a.Repo, "rerun", w, ask.Body, deep, "", webappPickReq{}, resume)
	if err != nil || ag == nil {
		d.rerunUntry(a.Id)
		d.log.Debug("replacing a limited courier", "courier", a.Name, "err", err)
		return false, false
	}
	d.markRouted(ag.Id) // a replacement that hits its limit is replaced in turn (and a restart keeps it: limitChainOrigin)
	err = d.store.Write(context.WithoutCancel(ctx), meshActor, "", func(tx *store.Tx) error {
		if err := tx.PutMeta(courierReplacedKey(a.Id), ag.Id); err != nil {
			return err
		}
		return recordReplacement(tx, r, a, ag.Id)
	})
	if err != nil {
		d.log.Warn("recording a courier's replacement", "courier", a.Name, "err", err)
	}
	return true, false
}

// onOrigins is whether a URL is on one of the recipe's origins.
func onOrigins(url string, origins []string) bool {
	for _, o := range origins {
		if url == o || strings.HasPrefix(url, strings.TrimSuffix(o, "/")+"/") {
			return true
		}
	}
	return false
}

// limitChainMax is how many times a limited asker, researcher or courier is replaced in one chain: its original and this
// many replacements. A chain that is used up waits for its reset, and its caller is told once (limitChainFull).
const limitChainMax = 2

// limitOriginKey is the meta key of the first agent of a replacement chain, on each agent of the chain.
func limitOriginKey(agentID string) string { return "limitOrigin:" + agentID }

// limitChainKey is the meta key counting the replacements of a chain, on its first agent.
func limitChainKey(originID string) string { return "limitChain:" + originID }

// limitChainOrigin is the first agent of a's replacement chain (a itself when it is not a replacement).
func limitChainOrigin(r store.Reader, a *v1.Agent) string {
	if o, err := r.Meta(limitOriginKey(a.Id)); err == nil && o != "" {
		return o
	}
	return a.Id
}

// limitChainFull is whether a's chain has used up its replacements.
func limitChainFull(r store.Reader, a *v1.Agent) bool {
	n := 0
	if v, err := r.Meta(limitChainKey(limitChainOrigin(r, a))); err == nil {
		n, _ = strconv.Atoi(v)
	}
	return n >= limitChainMax
}

// recordReplacement writes that newID replaces old in old's chain (its count goes up by one), in the store's write
// transaction tx.
func recordReplacement(tx *store.Tx, r store.Reader, old *v1.Agent, newID string) error {
	origin := limitChainOrigin(r, old)
	n := 0
	if v, err := r.Meta(limitChainKey(origin)); err == nil {
		n, _ = strconv.Atoi(v)
	}
	if err := tx.PutMeta(limitOriginKey(newID), origin); err != nil {
		return err
	}
	return tx.PutMeta(limitChainKey(origin), strconv.Itoa(n+1))
}

// capLimitedChain tells a's caller once that its chain of replacements is used up: a waits for its reset (LIMITED or
// retired at its limit), as it would with no replacement. It writes the mark that says it was told.
func (d *Daemon) capLimitedChain(ctx context.Context, r store.Reader, a *v1.Agent) {
	if _, err := r.Meta(limitCappedKey(a.Id)); err == nil {
		return
	}
	until, err := d.limitEnd(r, a, d.now())
	when := "its reset"
	if err == nil && !until.IsZero() {
		when = until.UTC().Format(time.RFC3339)
	}
	text := fmt.Sprintf("%s hit its usage limit and its replacements are used up (%d): it waits for its reset (%s), and no other CLI takes its question.", a.Name, limitChainMax, when)
	var ring *v1.Message
	err = d.store.Write(context.WithoutCancel(ctx), meshActor, "", func(tx *store.Tx) error {
		if err := tx.PutMeta(limitCappedKey(a.Id), "1"); err != nil {
			return err
		}
		ring, err = d.alertParentTx(tx, a, "limited", text, d.now(), false)
		return err
	})
	if err != nil {
		d.log.Warn("telling a caller its replacements are used up", "agent", a.Name, "err", err)
	}
	d.ringMsg(ring)
}

// askTimeoutOf is `ask.timeout`: a limit that ends within it is the agent's own (settleLimit wakes it), not a replacement's.
func (d *Daemon) askTimeoutOf(r store.Reader) time.Duration {
	wait, err := d.Setting(r, "ask.timeout")
	if err != nil {
		return 0
	}
	f, _ := wait.(float64)
	return time.Duration(f * float64(time.Second))
}

// limitOutlasts is whether a limited agent's limit lasts at least `timeout` from now: only then is it replaced.
func (d *Daemon) limitOutlasts(r store.Reader, a *v1.Agent, timeout time.Duration) bool {
	until, ok := limitRetiredUntil(a)
	if !ok {
		var err error
		if until, err = d.limitEnd(r, a, d.now()); err != nil {
			return false
		}
	}
	return until.Sub(d.now()) >= timeout
}

// replacedAsker is whether a plain question (no judge or critique role, no profile, no launch flags, no MCP servers)
// can be replayed as a fresh ask on another CLI: a replacement carries the question only, so anything else waits.
func replacedAsker(a *v1.Agent) bool {
	switch a.AskerRole {
	case "", "asker", "researcher":
	default:
		return false
	}
	return a.Profile == "" && len(a.LaunchArgs) == 0
}

// courierAskOfChain is the ask a courier's chain answers: its origin's, since a replacement is not a member of it.
func courierAskOfChain(r store.Reader, a *v1.Agent) *v1.Ask {
	origin := limitChainOrigin(r, a)
	if origin == a.Id {
		return courierAskOf(r, a)
	}
	o, err := r.GetAgent(origin)
	if err != nil {
		return nil
	}
	return courierAskOf(r, o)
}

// limitCappedKey is the meta key marking that a capped chain's caller was told.
func limitCappedKey(agentID string) string { return "limitCapped:" + agentID }

// courierDeepKey is the meta key of a courier started for a Deep Research report.
func courierDeepKey(agentID string) string { return "courierDeep:" + agentID }

// courierReplacedKey is the meta key naming the courier that replaced a limited one (so a re-run is not started twice).
func courierReplacedKey(agentID string) string { return "courierReplaced:" + agentID }
