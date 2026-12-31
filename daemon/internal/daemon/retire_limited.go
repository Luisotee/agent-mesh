package daemon

// An agent held at a far-off usage limit: a LIMITED agent whose limit will last a long time keeps its process (300-550
// MB) for nothing, so `retireLimitedPass` retires it and `wakeLimitedPass` resumes it in its own conversation once the
// limit is over (or, with `limits.auto` `switch`, as soon as another model of its chain is free), as `limitPass` would
// have reopened it. Both run right after `limitPass`, in its goroutine, so a LIMITED agent it could move is moved
// before this looks at it. The retire is told by the agent's `state_detail` (`retired at its usage limit until <time>`),
// which is also what finds it again: no pass reads the events.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

const limitRetiredPrefix = "retired at its usage limit until "

// wakeReopenReason is the reason of the reopen wakeLimited requests: parkFailedMove tells a wake's failed move by it.
const wakeReopenReason = "automatic: its usage limit"

// limitRetiredDetail is the state detail of an agent retired at a limit that lasts until `until` (in the host's local
// time, which the user reads; the offset keeps it parseable).
func limitRetiredDetail(until time.Time) string {
	return limitRetiredPrefix + until.Local().Format(time.RFC3339) + ", resumed when it is over"
}

// limitRetiredUntil is when the limit ends that an agent was retired at, and whether it was.
func limitRetiredUntil(a *v1.Agent) (time.Time, bool) {
	if a.State != v1.AgentState_AGENT_STATE_RETIRED || !strings.HasPrefix(a.StateDetail, limitRetiredPrefix) {
		return time.Time{}, false
	}
	rest := strings.TrimPrefix(a.StateDetail, limitRetiredPrefix)
	if i := strings.IndexByte(rest, ','); i >= 0 {
		rest = rest[:i]
	}
	t, err := time.Parse(time.RFC3339, rest)
	return t, err == nil
}

// limitEnd is when the longest hold on an agent's model ends, zero when none holds it.
func (d *Daemon) limitEnd(r store.Reader, a *v1.Agent, now time.Time) (time.Time, error) {
	held, allHeld, _, err := d.limitHolds(r, a, now)
	if err != nil {
		return time.Time{}, err
	}
	if allHeld.After(held) {
		held = allHeld
	}
	return held, nil
}

// retireLimitedPass retires the agents held at a usage limit that still has `idle_retire.limited` seconds to go, once
// they have sat at it `idle_retire` seconds (their parent may move one by hand meanwhile). Not a root, a plain agent,
// a pending member of a review round (the round settles it), one with a reopen pending, a queued prompt, an open ask it
// called, a background command or a viewer (what `holdsWaiting` guards), nor any with `limits.auto` off, which would
// never bring it back.
func (d *Daemon) retireLimitedPass(ctx context.Context) {
	if d.rt.term == nil {
		return
	}
	r := d.store.Read(ctx)
	v, err := d.Setting(r, "idle_retire")
	if err != nil {
		return
	}
	grace := time.Duration(v.(float64) * float64(time.Second))
	far := time.Duration(0)
	if v, err := d.Setting(r, "idle_retire.limited"); err == nil {
		if f, ok := v.(float64); ok {
			far = time.Duration(f * float64(time.Second))
		}
	}
	if grace <= 0 || far <= 0 || d.limitsAuto(r) == "off" {
		return
	}
	agents, err := r.ListAgents("")
	if err != nil {
		return
	}
	now := d.now()
	var viewed map[string]bool
	for _, a := range agents {
		if a.State != v1.AgentState_AGENT_STATE_LIMITED || a.Role == v1.AgentRole_AGENT_ROLE_ROOT || a.PendingReopen != nil ||
			a.TerminalId == "" || a.SessionId == "" || a.Plain || a.RemoteId != "" || a.LastActivity == nil || isLocalModel(a.Model) || // its model may load at any moment
			now.Sub(a.LastActivity.AsTime()) < grace {
			continue
		}
		if d.courierCollectWaiting(r, a) {
			continue // collected by script: retiring it would strand its answer (webapp_collect.go)
		}
		until, err := d.limitEnd(r, a, now)
		if err != nil || until.IsZero() || until.Sub(now) < far {
			continue
		}
		if ask, _, err := collecting(r, a.Id, a.ParentId); err != nil || ask != nil {
			continue
		}
		if viewed == nil {
			if viewed, err = d.viewedTerminals(ctx); err != nil {
				return
			}
		}
		if viewed[a.TerminalId] || holdsWaitingInStore(r, a, agents, d.now()) {
			continue
		}
		if err := d.retireLimited(ctx, a.Id, grace, far); err != nil && ctx.Err() == nil {
			d.log.Warn("retire at a usage limit", "agent", a.Name, "err", err)
		}
	}
}

// retireLimited retires one agent the pass found due, re-checking under the agent's lock and inside the write what
// the pass read: a reopen, a message, a viewer or a turn since keeps it open.
func (d *Daemon) retireLimited(ctx context.Context, agentID string, grace, far time.Duration) error {
	mu := d.agentLock(agentID)
	mu.Lock()
	defer mu.Unlock()
	if cur, err := d.store.Read(ctx).GetAgent(agentID); err == nil && cur.TerminalId != "" {
		if viewed, err := d.viewedTerminals(ctx); err != nil || viewed[cur.TerminalId] {
			return err
		}
		if d.backgroundWork(ctx, cur) {
			return nil
		}
	}
	retired := false
	err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		a, err := tx.GetAgent(agentID)
		if err != nil {
			return err
		}
		now := tx.Now()
		if a.State != v1.AgentState_AGENT_STATE_LIMITED || a.PendingReopen != nil || a.LastActivity == nil ||
			now.Sub(a.LastActivity.AsTime()) < grace || a.TerminalId == "" || a.SessionId == "" ||
			a.Role == v1.AgentRole_AGENT_ROLE_ROOT || a.Plain || a.RemoteId != "" {
			return nil
		}
		if d.courierCollectWaiting(tx.Reader, a) {
			return nil // collected by script (webapp_collect.go)
		}
		until, err := d.limitEnd(tx.Reader, a, now)
		if err != nil || until.IsZero() || until.Sub(now) < far {
			return err
		}
		if ask, _, err := collecting(tx.Reader, a.Id, a.ParentId); err != nil || ask != nil {
			return err
		}
		all, err := tx.Reader.ListAgents("")
		if err != nil {
			return err
		}
		if holdsWaitingInStore(tx.Reader, a, all, tx.Now()) {
			return nil
		}
		_, gone, _ := parentRetired(tx.Reader, a) // an asker or reviewer of a retired parent is never woken
		retired, err = d.retireAgentTx(tx, a, "at its usage limit until "+until.UTC().Format(time.RFC3339), !gone)
		if err != nil || !retired {
			return err
		}
		if !gone {
			a.StateDetail = limitRetiredDetail(until)
		}
		return tx.PutAgent(a)
	})
	if err != nil || !retired {
		return err
	}
	return d.finishRetire(ctx, agentID)
}

// wakeLimitedPass resumes the agents retired at a usage limit whose limit is over, or that another model of their
// chain can take over (`limits.auto` `switch`), as `limitPass` reopens a LIMITED agent.
func (d *Daemon) wakeLimitedPass(ctx context.Context) {
	r := d.store.Read(ctx)
	auto := d.limitsAuto(r)
	if auto == "off" {
		return
	}
	agents, err := r.ListAgents("")
	if err != nil {
		return
	}
	now := d.now()
	warmed := map[string]bool{}
	for _, a := range agents {
		if _, ok := limitRetiredUntil(a); !ok || a.PendingReopen != nil {
			continue
		}
		if key := a.Kind + "\x00" + a.Account; !warmed[key] {
			d.warmKept(ctx, a)
			d.warmUsage(ctx, r, a.Kind, a.Account) // a fresh reading lifts a hold the plan has since reset early
			warmed[key] = true
			r = d.store.Read(ctx)
		}
		w := d.limitWake(r, a, now, auto)
		if w.noSlot {
			continue // its limit is over: it waits for its engine's slot, and moves nowhere else meanwhile
		}
		if w.err != nil || !w.ok && w.kept == nil {
			// Its own CLI has nothing for it yet: another CLI's model that fits takes its work, as for a worker still
			// LIMITED (settleLimit), instead of the wait for its reset.
			if w.err == nil && auto == "switch" && limitedCandidate(a) && d.limitedMoveOK(r, a) {
				if err := d.moveLimitedCrossCLI(ctx, a.Id); err != nil && ctx.Err() == nil {
					d.log.Debug("move at a usage limit", "agent", a.Name, "err", err)
				}
				r = d.store.Read(ctx)
			}
			continue
		}
		if err := d.wakeLimited(ctx, a.Id, auto); err != nil && ctx.Err() == nil {
			d.log.Warn("wake at a usage limit", "agent", a.Name, "err", err)
		}
	}
}

// wake is what limitWake decided for a retired agent.
type wake struct {
	ok                          bool
	model, effort, account, why string
	deny                        bool
	body                        string
	noSlot                      bool  // the limit is over but another agent has its local engine's slot: the next pass asks again
	kept                        error // the limit is over but the agent may not go back on its model (a free one its repo is set against)
	moved                       bool  // its own model can't run any more: it wakes on routing's pick (keepOrMove)
	err                         error
}

// limitWake decides whether an agent retired at a limit comes back now, and on which model: its own once its limit
// is over, the next free one of its chain when only its model is held and `limits.auto` is `switch`; never while the
// account or CLI is held on every model.
func (d *Daemon) limitWake(r store.Reader, a *v1.Agent, now time.Time, auto string) wake {
	held, allHeld, _, err := d.limitHolds(r, a, now)
	if err != nil {
		return wake{err: err}
	}
	model, effort, deny := target(a)
	w := wake{model: model, effort: effort, deny: deny}
	switch {
	case !allHeld.IsZero():
	case held.IsZero():
		on, err := d.keepOrMove(r, a, model, effort)
		if w.kept = err; err != nil {
			break
		}
		if busy, _ := d.localSlotCheck(r, a.RunId, a.Repo, on.model, a.Id, d.agentPatient(r, a), false); busy != "" {
			w.noSlot = true
			break
		}
		w.ok, w.why = true, "limit reset"
		if on.moved() {
			w.model, w.effort, w.account, w.moved = on.model, on.effort, on.account, true
			w.why += "; " + movedWhy(on)
			w.body = "Your usage limit has reset. " + movedNote(on) + ". Continue exactly where you stopped."
		} else {
			w.body = fmt.Sprintf("Your usage limit has reset; you are back on %s, in the same conversation. "+
				"Continue exactly where you stopped.", model)
		}
	case auto == "switch":
		next, skipped, err := d.nextAtLimit(r, a, model, effort)
		if err != nil {
			return wake{err: err}
		}
		if next.Model == "" && len(skipped) > 0 {
			w.why = "every other model is refused by `models.avoid`/`models.training`: " + strings.Join(skipped, "; ")
		}
		if next.Model != "" {
			w.ok, w.why, w.model = true, "quota", next.Model
			mode, _ := d.modeFor(r, a.RunId, a.Repo)
			w.effort = d.effortForAgent(context.Background(), r, a, a.Kind, next.Model, effort, mode)
			if next.Account != a.Account {
				w.account = next.Account
				w.body = fmt.Sprintf("Your account (%s) hit its usage limit; you are now on %s on account %s, in the "+
					"same conversation. Continue exactly where you stopped.", accountLabel(r, a.Kind, a.Account),
					next.Model, accountLabel(r, a.Kind, next.Account))
			} else {
				w.body = fmt.Sprintf("Your previous model (%s) hit its usage limit; you are now on %s, in the same "+
					"conversation. Continue exactly where you stopped.", model, next.Model)
			}
		}
	}
	if w.ok && isCourier(a) {
		w.body += "\n" + d.courierResumeNote(r, a) // a woken courier must not guess at the page (or click a chip)
	}
	return w
}

// wakeLimited resumes one agent retired at a limit, under its lock and inside the write that re-reads the limit.
// A launch the host's cap or memory refuses is tried again at the next pass; any other refusal (its run closed, its
// worktree can't be made again) ends the wait, so it is not tried again every pass: the agent stays retired, and resumes by hand.
func (d *Daemon) wakeLimited(ctx context.Context, agentID, auto string) error {
	mu := d.agentLock(agentID)
	mu.Lock()
	defer mu.Unlock()
	a0, err := d.store.Read(ctx).GetAgent(agentID)
	if err != nil {
		return err
	}
	if _, ok := limitRetiredUntil(a0); !ok || a0.PendingReopen != nil {
		return nil
	}
	pre := d.limitWake(d.store.Read(ctx), a0, d.now(), auto)
	if pre.err != nil || !pre.ok && pre.kept == nil {
		return pre.err
	}
	woken := ""
	if pre.ok {
		// The host's cap and memory floor first, as ResumeAgent does: a full host refuses this at every pass, and the
		// worktree is not made and removed again each time.
		r := d.store.Read(ctx)
		if err := d.capGuard(r, "waking "+a0.Name, a0.Id); err != nil {
			return nil
		}
		if err := d.checkMemoryGuard(r, "waking "+a0.Name); err != nil {
			return nil
		}
		// Its worktree comes back first, as a resume's does (an archive removes a retired reader's at once); the write
		// runs under its lock, and a worktree made for a wake that did not happen goes again.
		done, err := d.prepareWake(ctx, a0)
		if err != nil {
			// Not tried again every pass: it stays retired, to resume by hand.
			d.log.Warn("wake at a usage limit refused", "agent", a0.Name, "err", err)
			var told *v1.Message
			werr := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
				cur, gerr := tx.GetAgent(agentID)
				if gerr != nil || cur.PendingReopen != nil || !strings.HasPrefix(cur.StateDetail, limitRetiredPrefix) {
					return gerr
				}
				cur.StateDetail = ""
				var terr error
				if told, terr = d.noteParentTx(tx, cur, "moved", fmt.Sprintf("%s's usage limit is over but it is not woken (%v). Resume it by hand: `mesh resume %s`.", cur.Name, err, cur.Name), false); terr != nil {
					return terr
				}
				if serr := settleSingleMember(tx, cur, v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED, "retired", "limit ended but could not be woken: "+lineOf(err.Error())); serr != nil {
					return serr
				}
				return tx.PutAgent(cur)
			})
			d.ringMsg(told)
			return werr
		}
		defer func() { done(woken == "") }()
	}
	var told *v1.Message
	var gaveUp error
	var paidNote string
	err = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		woken, told, gaveUp = "", nil, nil
		a, err := tx.GetAgent(agentID)
		if err != nil {
			return err
		}
		if _, ok := limitRetiredUntil(a); !ok || a.PendingReopen != nil {
			return nil
		}
		w := d.limitWake(tx.Reader, a, tx.Now(), auto)
		if w.err != nil {
			return w.err
		}
		if w.kept != nil {
			since := time.Time{}
			if a.LastActivity != nil {
				since = a.LastActivity.AsTime()
			}
			text := fmt.Sprintf("%s's usage limit on %s is over, but it is not woken (%s). Switch it to a paid model "+
				"(`mesh switch --agent %s --model <model>`), or take its repo off `repos.no_free_models`.", a.Name, w.model, errMessage(w.kept), a.Name)
			told, err = d.alertParentTx(tx, a, "kept", text, since, false)
			return err
		}
		if !w.ok {
			return nil
		}
		if err := d.mayWake(tx, a, "waking at the end of its usage limit"); err != nil {
			if connect.CodeOf(err) == connect.CodeResourceExhausted {
				return nil
			}
			gaveUp = err
			a.StateDetail = ""
			if told, err = d.noteParentTx(tx, a, "moved", fmt.Sprintf("%s's usage limit is over but it is not woken (%s). Resume it by hand: `mesh resume %s`.", a.Name, errMessage(err), a.Name), false); err != nil {
				return err
			}
			if serr := settleSingleMember(tx, a, v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED, "retired", "limit ended but could not be woken: "+lineOf(errMessage(gaveUp))); serr != nil {
				return serr
			}
			return tx.PutAgent(a)
		}
		woken = a.Id
		if _, err := storeMessage(tx, a, v1.MessageType_MESSAGE_TYPE_INFO, w.body); err != nil {
			return err
		}
		account := a.Account
		if w.account != "" || w.moved {
			account = w.account // applied by the reopen once its launch succeeds
		}
		if w.moved {
			movedTo(a)
		}
		if _, err := requestReopenOn(tx, a, w.model, w.effort, w.deny, w.why, wakeReopenReason, account); err != nil {
			return err
		}
		if w.why != "quota" { // a switch never compacts (the new model writes the whole context anyway), as limitPass's does not
			if err := d.requestResumeCompaction(tx, a, reviveSpec{}); err != nil {
				return err
			}
		}
		note := fmt.Sprintf("%s was retired at its usage limit and is resumed on %s (%s), in the same conversation, and carries on.",
			a.Name, w.model, w.why)
		quiet := true
		if paidNote = d.patientPaidMoveNote(tx.Reader, a, a.Kind, a.Model, a.Kind, w.model, account); paidNote != "" {
			note, quiet = paidNote, false // a patient run moved from free or local to paid rings its lead at once
		}
		if told, err = d.noteParentTx(tx, a, "moved", note, quiet); err != nil {
			return err
		}
		a.StateDetail = ""
		return tx.PutAgent(a)
	})
	if err != nil {
		if woken != "" {
			d.rt.guard.release(woken) // the write failed after the guard passed: nothing was requested
			woken = ""                // so the worktree made for it goes again
		}
		return err
	}
	d.ringMsg(told)
	if gaveUp != nil {
		d.log.Warn("wake at a usage limit refused", "agent", agentID, "err", gaveUp)
	}
	if woken != "" {
		if paidNote != "" {
			d.log.Info("patient run moved from a free model to a paid one", "agent", agentID, "note", paidNote)
		}
		d.deliverSoon(woken)
	}
	return nil
}
