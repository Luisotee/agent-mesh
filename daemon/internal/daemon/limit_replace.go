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
	"encoding/json"
	"errors"
	"fmt"
	neturl "net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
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
// last `SUBMITTED: <url> <mode>` line the courier sent since its last task. Only lines after the last task count:
// a courier restarted before sending a later prompt (a follow-up) must not be told an earlier prompt was sent.
// "" when it submitted nothing for its current task.
func submittedChatOf(msgs []*v1.Message, a *v1.Agent) (url, mode string) {
	for _, m := range msgs {
		if foreignMsg(m) {
			continue
		}
		if m.ToId == a.Id && m.Type == v1.MessageType_MESSAGE_TYPE_TASK {
			url, mode = "", ""
			continue
		}
		if m.From.GetId() != a.Id || m.Type != v1.MessageType_MESSAGE_TYPE_INFO {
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

// followupMark opens the reference line a follow-up task carries, so a retried ask (the same mutation id) is
// recognised and a failed follow-up is told apart from the courier's first question.
const followupMark = "Follow-up reference:"

// isFollowupTask is whether a task to a courier is a follow-up in its existing chat.
func isFollowupTask(body string) bool { return strings.Contains(body, followupMark) }

// courierIsFollowup is whether a courier's newest task is a follow-up in its existing chat.
func courierIsFollowup(r store.Reader, a *v1.Agent) bool {
	t := lastTask(r, a)
	return t != nil && isFollowupTask(t.Body)
}

// courierResumeNote is the courier state a swapped or restarted courier needs in its new turn: its prompt file (only
// that text may be sent), its tab group, and whether its prompt was already submitted (its `SUBMITTED:` line) — so a
// resumed courier reopens that chat or submits its file by the recipe's verified step, and never clicks a suggestion
// chip or guesses from a page it has not checked. With nothing stored it still names the group and the fail-closed rule.
func (d *Daemon) courierResumeNote(r store.Reader, a *v1.Agent) string {
	file, _ := r.Meta(courierPromptKey(a.Id))
	url, mode := "", ""
	if msgs, err := r.RunMessages(a.RunId, "", -1); err == nil {
		url, mode = submittedChatOf(msgs, a)
	}
	var b strings.Builder
	b.WriteString("Courier resume (a model swap or restart in the same conversation): ")
	if file != "" {
		fmt.Fprintf(&b, "your prompt file is %s (send only that file, nothing else); ", file)
	}
	fmt.Fprintf(&b, "your tab group is %q. ", browseGroupOf(a))
	if courierIsFollowup(r, a) {
		// A follow-up: whether it was sent is the turn record's word, not a SUBMITTED line's (a courier
		// restarted before sending must not be told an earlier prompt was sent, and one whose page reload
		// hid its turn must not send again).
		chat, _ := r.Meta(courierChatKey(a.Id))
		if chat == "" {
			chat = url
		}
		fmt.Fprintf(&b, "Your latest task is a follow-up in %s: open that chat in your group and run the recipe's submit script for your prompt file, which knows from its turn record whether this follow-up was already sent — if so, send the two-line `SUBMITTED:` info for this chat and end your turn (the daemon collects the answer after our turn there), else send it there; never click a suggestion chip or starter prompt. ", chat)
	} else if url != "" {
		if mode == "" {
			mode = "chat"
		}
		fmt.Fprintf(&b, "Your prompt was already submitted in %s (%s): reopen that chat in your group, send the two-line `SUBMITTED:` info for it and end your turn (the daemon collects there — except a file tool, which you wait for and report yourself); do not submit again and never click a suggestion chip or starter prompt. ", url, mode)
	} else {
		b.WriteString("Nothing was submitted yet: submit only your prompt file by the recipe's verified submit step, and never click a suggestion chip or starter prompt. ")
	}
	b.WriteString("Check the page state first; if it is uncertain, failed rather than guess or submit something else.")
	return b.String()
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
			if err := d.retireReplaced(ctx, a.Id, "replaced by a fresh ask on another CLI: it "+agentHit(a)); err != nil {
				d.log.Warn("retiring a replaced asker", "agent", a.Name, "err", err)
			}
			continue
		}
		if rep, err := lastReport(r, a); err != nil || rep != nil {
			// It answered already (or cannot be read): a limit on a follow-up is not the question it answered.
			if rep != nil && d.limitOutlasts(r, a) && !d.movesInPlace(r, a) {
				d.tellBlocked(ctx, r, a, "a follow-up stays in its conversation")
			}
			continue
		}
		if limitChainFull(r, a) {
			d.capLimitedChain(ctx, r, a)
			continue
		}
		if !d.limitOutlasts(r, a) || d.movesInPlace(r, a) {
			continue // its own reopen takes it: the limit ends in a moment, or another model of its chain is free
		}
		if localNamed(a) {
			d.tellLocalWait(ctx, r, a)
			continue
		}
		if namedByCaller(a) {
			d.tellOnce(ctx, r, a, limitPinnedKey(a.Id), fmt.Sprintf("%s %s on a model its caller named: it is not moved to another model or CLI, so it waits.", a.Name, agentHit(a)))
			continue
		}
		if ok, why := carryable(a); !ok {
			d.tellOnce(ctx, r, a, limitCarryKey(a.Id), fmt.Sprintf("%s %s and %s, so it waits.", a.Name, agentHit(a), why))
			continue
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
		actor := askerActor(caller, ask)
		actx := withDaemonPick(auth.WithActor(withoutWebApp(ctx), actor)) // routing's pick, not the caller's
		research := a.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER
		actx, services := d.stillConnected(actx, r, a)
		// Carry the tier (or profile) and the stored question type, so a strong or critique ask restarts at its
		// level, not as a light lookup; a judge names no tier or profile.
		repTier, repProfile := a.Tier, a.Profile
		if settings.IsJudgeKind(questionOfAsk(ask, a)) {
			repTier, repProfile = "", ""
		}
		res, err := d.askFresh(actx, &v1.AskRequest{Repo: ask.Repo, Slug: rerunSlug(a), Question: questionOfAsk(ask, a), Tier: repTier, Profile: repProfile,
			Mcp: slices.Concat(a.Mcp, services)}, ask.Body, research) // with the user's services it was given
		if err != nil {
			d.rerunUntry(a.Id) // no CLI usable now: the next pass tries again
			d.log.Debug("replacing a limited asker", "agent", a.Name, "err", err)
			var pw *patientWaitErr
			if errors.As(err, &pw) {
				d.patientRemind(actor.RunId, pw.rem) // a local slot waited for: kept for the run
			}
			d.tellBlocked(ctx, r, a, "no other model can take its question now ("+errMessage(err)+"): it is replaced as soon as one can")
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
		if err := d.retireReplaced(ctx, a.Id, "replaced by a fresh ask on another CLI: it "+agentHit(a)); err != nil {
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
		d.rerunUntry(a.Id)
		return false, false
	}
	url, mode := submittedChatOf(msgs, a)
	// The submit script's own record says the prompt was sent even when the courier stopped before its
	// `SUBMITTED:` line: that chat is reopened, and with no address for it nothing is sent again.
	if turn, ok := d.courierTurnOf(r, a.Id); url == "" && ok && turn.Sent {
		if url = turn.URL; url == "" {
			d.tellBlocked(ctx, r, a, "its prompt was sent and the chat's address is not known, so nothing is sent a second time")
			return false, false
		}
	}
	if url != "" && !onOrigins(url, w.Origins) {
		d.log.Warn("a limited courier's submitted chat is not on its recipe's origins: not reopened", "courier", a.Name)
		d.tellBlocked(ctx, r, a, "its submitted chat is not on the app's origins, so it is not reopened")
		return false, false
	}
	if mode != "Deep Research" {
		mode = "chat" // the line's mode is free text from the page: only the two modes are passed on
	}
	deep := mode == "Deep Research"
	if v, merr := r.Meta(courierDeepKey(a.Id)); merr == nil && v == "1" {
		deep, mode = true, "Deep Research"
	}
	resume := ""
	if url != "" {
		resume = url + " (" + mode + ")"
	}
	actor := askerActor(caller, ask)
	pk := d.courierPickOf(ctx, r, w, a.Repo, a)
	ag, _, err := d.startCourier(auth.WithActor(ctx, actor), actor, nil, a.Repo, "rerun", w, ask.Body, deep, "", pk, resume)
	if err != nil || ag == nil {
		d.rerunUntry(a.Id)
		d.log.Debug("replacing a limited courier", "courier", a.Name, "err", err)
		why := "no courier can take its place now: it is replaced as soon as one can"
		if err != nil {
			why = "no courier can take its place now (" + errMessage(err) + "): it is replaced as soon as one can"
		}
		d.tellBlocked(ctx, r, a, why)
		return false, false
	}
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

// onOrigins is whether a URL is on one of the recipe's origins. An origin may name a bare host
// (`gemini.google.com`, as the recipes do) or a full origin (`https://gemini.google.com`); only https counts.
func onOrigins(url string, origins []string) bool {
	u, err := neturl.Parse(url)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
		return false
	}
	for _, o := range origins {
		host := o
		if i := strings.Index(host, "://"); i >= 0 {
			if !strings.EqualFold(host[:i], "https") {
				continue // https only: an http origin never matches
			}
			host = host[i+3:]
		}
		if h, _, ok := strings.Cut(host, "/"); ok {
			host = h
		}
		if strings.EqualFold(u.Host, strings.TrimSpace(host)) {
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

// capLimitedChain tells a's caller once that its chain of replacements is used up: a waits for its reset.
func (d *Daemon) capLimitedChain(ctx context.Context, r store.Reader, a *v1.Agent) {
	until, err := d.limitEnd(r, a, d.now())
	when := "its reset"
	if err == nil && !until.IsZero() {
		when = until.UTC().Format(time.RFC3339)
	}
	d.tellOnce(ctx, r, a, limitCappedKey(a.Id), fmt.Sprintf("%s hit its usage limit and its replacements are used up (%d): it waits for its reset (%s), and no other CLI takes its question.", a.Name, limitChainMax, when))
}

// tellOnce tells a's caller `text` once, the mark `key` says it was told: an agent that waits on purpose (a named model, a
// question no replacement can carry, a chain used up) says so once, not on every pass.
func (d *Daemon) tellOnce(ctx context.Context, r store.Reader, a *v1.Agent, key, text string) {
	if _, err := r.Meta(key); err == nil {
		return
	}
	var ring *v1.Message
	err := d.store.Write(context.WithoutCancel(ctx), meshActor, "", func(tx *store.Tx) error {
		if err := tx.PutMeta(key, "1"); err != nil {
			return err
		}
		var err error
		ring, err = d.alertParentTx(tx, a, "limited", text, d.now(), false)
		return err
	})
	if err != nil {
		d.log.Warn("telling a caller that a limited agent waits", "agent", a.Name, "err", err)
	}
	d.ringMsg(ring)
}

// carryable is whether a limited plain question can be replayed as a fresh ask on another CLI, and if not, why: the ask
// carries the question's role, its profile and its MCP servers, but not a launch flag, which no ask names. `--chrome`
// alone is no loss: a researcher's launch gets it back from its role (withResearchBrowser), so its browser tools
// return (its tabs do not: they go with a successor, not a fresh ask).
func carryable(a *v1.Agent) (bool, string) {
	if launchPins(a.LaunchArgs) {
		return false, "its launch flags cannot be carried to another CLI by a question"
	}
	return true, ""
}

// questionOf is the question a replacement asks: the role of a judge or understand question (a plain asker has none).
func questionOf(a *v1.Agent) string {
	if a.AskerRole == "understand" || settings.IsJudgeKind(a.AskerRole) {
		return a.AskerRole
	}
	return ""
}

// questionOfAsk is the stored question type a replacement asks: the ask record's as named ("" for a plain ask,
// which then follows the agent's role), else the agent's role.
func questionOfAsk(ask *v1.Ask, a *v1.Agent) string {
	if ask != nil && ask.AskerRole != "" {
		return ask.AskerRole
	}
	return questionOf(a)
}

// namedByCaller is whether the caller named an agent's CLI or model, so it is not moved off it. `Pinned` is not
// that: it is set for every spawn carrying a model, the daemon's own picks too.
func namedByCaller(a *v1.Agent) bool { return a.PinBy != "" }

// limitWaitMax is the longest an agent that something else can take over waits for its own limit to end.
const limitWaitMax = 2 * time.Minute

// limitWait is how much of a limit is waited out before an agent is replaced: limitWaitMax under `limits.auto`
// `switch`; `continue` and `off` ask for waiting, so there it is `ask.timeout`.
func (d *Daemon) limitWait(r store.Reader) time.Duration {
	if d.limitsAuto(r) == "switch" {
		return limitWaitMax
	}
	return d.askTimeoutOf(r)
}

// askTimeoutOf is `ask.timeout`.
func (d *Daemon) askTimeoutOf(r store.Reader) time.Duration {
	return d.secondsLeaf(r, "ask.timeout")
}

// limitOutlasts is whether a limited agent's limit lasts longer than limitWait from now: only then is it replaced.
func (d *Daemon) limitOutlasts(r store.Reader, a *v1.Agent) bool {
	until, ok := d.stoppedLimitEnd(r, a)
	return ok && until.Sub(d.now()) >= d.limitWait(r)
}

// stoppedLimitEnd is when the limit of an agent stopped at one ends.
func (d *Daemon) stoppedLimitEnd(r store.Reader, a *v1.Agent) (time.Time, bool) {
	if until, ok := limitRetiredUntil(a); ok {
		return until, true
	}
	until, err := d.limitEnd(r, a, d.now())
	return until, err == nil && !until.IsZero()
}

// limitEndsInRound is whether a round's limited member is back before its round's deadline.
func (d *Daemon) limitEndsInRound(r store.Reader, a *v1.Ask, agentID string) bool {
	ag, err := d.getAgent(r, agentID)
	if err != nil || !courierAtLimit(ag) || a.Deadline == nil {
		return false
	}
	until, ok := d.stoppedLimitEnd(r, ag)
	return ok && !until.After(a.Deadline.AsTime())
}

// limitRetry is how often a limited reviewer that nothing could replace is looked at again: a look reads its PR.
const limitRetry = time.Minute

// limitRetryDue is whether a limited agent's replacement (a reviewer's, or a worker's move to another CLI) may be tried
// now, and records the try.
func (d *Daemon) limitRetryDue(agentID string) bool {
	now := d.now()
	if at, ok := d.limitTried.Load(agentID); ok && now.Sub(at.(time.Time)) < limitRetry {
		return false
	}
	d.limitTried.Store(agentID, now)
	return true
}

// movesInPlace is whether limitPass (or wakeLimitedPass) reopens a limited agent on another model of its own chain,
// in its own conversation: that is preferred to a replacement.
func (d *Daemon) movesInPlace(r store.Reader, a *v1.Agent) bool {
	if a.SessionId == "" || d.limitsAuto(r) != "switch" {
		return false
	}
	model, effort, _ := target(a)
	next, _, err := d.nextAtLimit(r, a, model, effort)
	return err == nil && next.Model != ""
}

// tellBlocked tells a's caller once why an agent at its limit waits for its reset.
func (d *Daemon) tellBlocked(ctx context.Context, r store.Reader, a *v1.Agent, why string) {
	when := "its reset"
	if until, ok := d.stoppedLimitEnd(r, a); ok {
		when = until.UTC().Format(time.RFC3339)
	}
	if isLocalModel(a.Model) {
		d.tellOnce(ctx, r, a, "limitBlocked:"+a.Id, fmt.Sprintf("%s %s and waits until its model can run: %s.", a.Name, agentHit(a), why))
		return
	}
	d.tellOnce(ctx, r, a, "limitBlocked:"+a.Id, fmt.Sprintf("%s is at its usage limit and waits until %s: %s.", a.Name, when, why))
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

// limitPinnedKey and limitCarryKey are the marks that an agent waiting on purpose was told why.
func limitPinnedKey(agentID string) string { return "limitPinned:" + agentID }
func limitCarryKey(agentID string) string  { return "limitCarry:" + agentID }

// courierPickKey is the meta key of the pick a courier started with (its job, tier, size, model, effort and tool), so a
// replacement starts with the same one.
func courierPickKey(agentID string) string { return "courierPick:" + agentID }

// courierPick is what a courier started with, stored by startCourier. Its tool is the tool's name, resolved again.
type courierPick struct {
	Job, Tier, Size, Model, Effort, Tool string
}

// courierPickOf is the pick a courier started with, its tool resolved for its site (a tool held now comes back with no
// use, as a courier's own start would say): an empty pick for a courier that predates the stored pick.
func (d *Daemon) courierPickOf(ctx context.Context, r store.Reader, w *webappRecipe, top string, a *v1.Agent) webappPickReq {
	var p courierPick
	v, err := r.Meta(courierPickKey(a.Id))
	if err != nil || json.Unmarshal([]byte(v), &p) != nil {
		return webappPickReq{}
	}
	pk := webappPickReq{Job: p.Job, Tier: p.Tier, Size: p.Size, Model: p.Model, Effort: p.Effort}
	if p.Tool != "" {
		pk.Tool, _ = d.webappToolFor(ctx, r, w, top, p.Tool, "")
	}
	return pk
}

// limitCappedKey is the meta key marking that a capped chain's caller was told.
func limitCappedKey(agentID string) string { return "limitCapped:" + agentID }

// courierPromptKey is the meta key of the prompt file a courier started with, so a swap or restart in its own
// conversation can tell its new model which file (and only that file) it may send.
func courierPromptKey(agentID string) string { return "courierPrompt:" + agentID }

// courierChatKey is the meta key of the chat a courier's prompt was submitted in, stored when it took a chat over
// (a replacement courier reopening its predecessor's chat, or a follow-up in an existing chat), so a later
// follow-up finds the chat even when the courier's own lines no longer name it.
func courierChatKey(agentID string) string { return "courierChat:" + agentID }

// courierDeepKey is the meta key of a courier started for a Deep Research report.
func courierDeepKey(agentID string) string { return "courierDeep:" + agentID }

// courierReplacedKey is the meta key naming the courier that replaced a limited one (so a re-run is not started twice).
func courierReplacedKey(agentID string) string { return "courierReplaced:" + agentID }
