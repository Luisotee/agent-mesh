package daemon

import (
	"context"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The lead chain (`leads.chain`, settings): every new run's lead is picked from this ordered list of
// (CLI, model, effort) entries, first usable wins. Usable means installed and logged in, not turned off
// for the `plan` job, allowed its model by `models.avoid`/`models.training`, allowed on the run's repo
// (no free models where the repo says so), not held, and not at its plan's reserve. Budget mode never
// shapes a lead: the picked entry runs at its own effort in every mode.
// When a lead picked from the chain (its `Agent.lead_entry` stamp) hits its pool's limit, or sits at its
// prompt with its pool at its reserve, and `limits.auto` is `switch`, the daemon moves the run to the
// next usable entry by itself (switchLead over switchRoot). A lead anyone named a CLI, model, tier or
// profile for carries no stamp and is never auto-moved; there is no automatic switch back, because a
// handover is lossy and would flap at every reset.

// leadChosenCtxKey marks a spawn the daemon itself drives (a failover successor): SpawnAgent must not
// re-walk the chain for it — the entry was already picked and is stamped by the caller.
type leadChosenCtxKey struct{}

// leadPick is one usable chain entry as picked.
type leadPick struct {
	Kind    string
	Model   string
	Effort  string
	Account string
	// Stamp is the entry's stored identity (`kind|model`), effort excluded: shaping, not identity.
	Stamp string
	// Note names what the walk skipped and why; "" when nothing was.
	Note string
	OK   bool
	// Peak is set, with OK false, when only entries in a peak window could have run: the first to end.
	Peak peakChoice
}

// leadChainKey carries a lead chain read once (withLeadChain) to every leadChoice of one request: an unset chain is
// ranked from the whole catalog, which costs seconds, and a walk per CLI would rank it once each.
type leadChainKey struct{}

// withLeadChain reads the lead chain once for the leadChoice calls made with the returned context.
func (d *Daemon) withLeadChain(ctx context.Context, r store.Reader) context.Context {
	chain, err := d.leadChain(r)
	if err != nil {
		return ctx
	}
	return context.WithValue(ctx, leadChainKey{}, chain)
}

// leadChainOf is the chain withLeadChain put in ctx, else leadChain.
func (d *Daemon) leadChainOf(ctx context.Context, r store.Reader) ([]settings.LeadEntry, error) {
	if chain, ok := ctx.Value(leadChainKey{}).([]settings.LeadEntry); ok {
		return chain, nil
	}
	return d.leadChain(r)
}

// leadChain reads the `leads.chain` setting through the one shared parser. An empty (unset) chain is
// computed from the model catalog: the ranked lead candidates (strong, strength) as entries, each at its
// cell's effort. A set chain is a pin, used as-is.
func (d *Daemon) leadChain(r store.Reader) ([]settings.LeadEntry, error) {
	v, err := d.Setting(r, "leads.chain")
	if err != nil {
		return nil, err
	}
	chain, err := settings.ParseLeadChain(v)
	if err != nil || len(chain) > 0 {
		return chain, err
	}
	ranked, _ := d.rankedCandidates(context.Background(), r, routing.Job{Kind: routing.Lead, Level: routing.Strong, Strength: true}, "", "", lean{pace: paceNormal})
	for _, c := range ranked {
		chain = append(chain, settings.LeadEntry{Kind: c.CLI, Model: c.ID, Effort: c.Effort})
	}
	return chain, nil
}

// leadEntryOf is a root's stored chain provenance: "" for a named, narrowed, fallback or plain lead,
// which are never auto-moved.
func leadEntryOf(a *v1.Agent) string {
	if a == nil {
		return ""
	}
	return a.LeadEntry
}

// leadChoice walks `leads.chain` in order and returns the first usable entry. `narrow` (a kind the
// caller named) restricts the walk to that CLI's entries. A named effort overrides the entry's.
// `exclude` holds `kind|model` identities to pass over (the entry a failover is
// leaving). `pin` optionally names an account (as typed) the lead must run on, resolved per entry's CLI.
// stayKind and stay are stayPin's kind and pin for a moving lead: entries of stayKind are pinned to `stay`
// (accountDefaultName included, which resolveAccount would take as unpinned) so a staying lead keeps its own
// account; other CLIs' entries are new picks.
// OK is false when no entry is usable: the caller falls back to today's pick, with Note naming every skip.
func (d *Daemon) leadChoice(ctx context.Context, r store.Reader, runID, repo, narrow, namedEffort string, exclude map[string]bool, pin, stayKind, stay string) leadPick {
	// `pin` is the named account as the caller typed it: it is resolved per entry below, since added
	// accounts belong to one CLI — an entry whose CLI has no such account is skipped, never borrowed.
	pinNamed := pin
	chain, err := d.leadChainOf(ctx, r)
	if err != nil {
		return leadPick{Note: "leads.chain could not be read (" + err.Error() + ")"}
	}
	var notes []string
	var peak peakChoice
	warmed := map[string]bool{}
	now := d.nowTime()
	for _, e := range chain {
		key := e.Kind + "|" + e.Model
		if exclude[key] {
			continue
		}
		if narrow != "" && e.Kind != narrow {
			continue
		}
		label := e.Kind + "/" + orDefaultModel(e.Model)
		if why := d.cliUnavailableReason(e.Kind); why != "" {
			notes = append(notes, label+" skipped: "+why)
			continue
		}
		if off, why := d.kindFiltered(r, e.Kind, "plan"); off {
			notes = append(notes, label+" skipped: "+why)
			continue
		}
		pinAccount, perr := d.resolveAccount(r, e.Kind, pinNamed)
		if perr != nil {
			notes = append(notes, label+" skipped: "+perr.Error())
			continue
		}
		// The stay pin is used as it comes: resolveAccount would read the default account's sentinel as no pin.
		pickPin := pinAccount
		if stayKind != "" && e.Kind == stayKind && stay != "" {
			pinAccount = stay
			if stay == accountDefaultName {
				pinAccount = ""
			}
			pickPin = stay
		}
		warmKey := e.Kind + "|" + e.Model + "|" + e.Effort + "|" + pinAccount
		if !warmed[warmKey] {
			d.warmOpenCodeModels(ctx, e.Kind)
			d.warmUsage(ctx, r, e.Kind, pinAccount, agyResolveKey{model: e.Model, effort: e.Effort})
			r = d.store.Read(ctx)
			warmed[warmKey] = true
		}
		// The repo's free-model rule, for an OpenCode entry: a CLI-default model may be a free one, so an
		// empty model is skipped there rather than risked (the caller's fallback keeps the refusal).
		freeOff, freeRepo := "", ""
		if e.Kind == opencode.Kind && strings.TrimSpace(repo) != "" {
			if top, terr := d.repoTopR(ctx, r, repo); terr == nil {
				freeRepo, freeOff = top, d.freeModelsOff(r, top)
			}
		}
		effort := e.Effort
		if namedEffort != "" {
			effort = namedEffort
		}
		if e.Model == "" {
			if freeOff != "" {
				notes = append(notes, label+" skipped: "+freeCause(freeRepo, freeOff)+", and the CLI's default model may be a free one")
				continue
			}
			if rerr := d.reserveCheck(r, runID, e.Kind, pinAccount, "", effort, "a lead in "+repo, false); rerr != nil {
				notes = append(notes, label+" skipped: "+rerr.Error())
				continue
			}
			return leadPick{Kind: e.Kind, Effort: effort, Account: pinAccount, Stamp: key, Note: strings.Join(notes, "; "), OK: true}
		}
		if d.skipForJob(r, e.Kind, e.Model, "plan") {
			notes = append(notes, label+" skipped: `models.efforts` passes this model over for planning")
			continue
		}
		if freeOff != "" {
			if ferr := d.checkNotFree(freeRepo, freeOff, e.Model); ferr != nil {
				notes = append(notes, label+" skipped: "+ferr.Error())
				continue
			}
		}
		if ok, why := d.pickAllowed(r, e.Kind, e.Model); !ok {
			notes = append(notes, label+" skipped: "+why)
			continue
		}
		expanded := d.expandChain(e.Kind, []string{e.Model})
		expanded, _ = d.filterChain(r, e.Kind, expanded)
		if len(expanded) == 0 {
			notes = append(notes, label+" skipped: no model of it passes `models.avoid`/`models.training`")
			continue
		}
		chosen := d.firstFreeJob(r, e.Kind, effort, expanded, false, "plan", pickPin)
		if chosen.Model == "" {
			notes = append(notes, label+" skipped: no usable model (held, at its reserve, or not allowed)")
			continue
		}
		if exclude[e.Kind+"|"+chosen.Model] {
			continue // the entry being left, by its resolved model: the stored stamp is resolved, the chain names a family
		}
		fitted, _ := d.fitEffort(ctx, r, e.Kind, chosen.Model, effort)
		// firstFreeJob hands back the earliest held (or most-spent) model when nothing is free: verify the
		// pick really is free before taking it, held and at-reserve alike.
		if until, cause := d.entryHold(r, e.Kind, chosen.Account, chosen.Model, now); !until.IsZero() {
			notes = append(notes, fmt.Sprintf("%s skipped: held until %s (%s)", label, until.UTC().Format("2006-01-02 15:04"), cause))
			continue
		}
		if rerr := d.reserveCheck(r, runID, e.Kind, chosen.Account, chosen.Model, fitted, "a lead in "+repo, false); rerr != nil {
			notes = append(notes, label+" skipped: "+rerr.Error())
			continue
		}
		if pk := d.peakOf(r, e.Kind, chosen.Model); pk.ok() {
			notes = append(notes, fmt.Sprintf("%s skipped: in a peak window until %s", label, holdWhen(pk.releaseAt, now)))
			peak = peak.sooner(pk)
			continue
		}
		return leadPick{Kind: e.Kind, Model: chosen.Model, Effort: fitted, Account: chosen.Account,
			Stamp: e.Kind + "|" + chosen.Model, Note: strings.Join(notes, "; "), OK: true}
	}
	return leadPick{Note: strings.Join(notes, "; "), Peak: peak}
}

// entryHold is the end of the hold that stops a chain entry now, and what holds it; zero when nothing does (or
// the hold can't be read).
func (d *Daemon) entryHold(r store.Reader, kind, account, model string, now time.Time) (time.Time, string) {
	hold, cause := d.modelHoldFor, "a limit"
	if goModel(kind, model) {
		hold, cause = d.goEntryHold, "its Go pool's limit"
	}
	until, _, err := hold(r, kind, account, model, now)
	if err != nil {
		return time.Time{}, ""
	}
	return until, cause
}

// switchLead moves a chain lead whose pool ran out (or sits at its reserve at its prompt) to the next
// usable entry, scanning from the top of the chain and excluding the entry it is on. There is no switch
// back: the successor keeps its entry for the run's life, and new runs re-pick from the top. It does
// nothing (nil) when no entry is usable, leaving the lead where it is: the existing limit notice stands.
func (d *Daemon) switchLead(ctx context.Context, pred *v1.Agent, reason string) error {
	if pred == nil || leadEntryOf(pred) == "" || pred.Plain {
		return nil
	}
	r := d.store.Read(ctx)
	cur, err := r.GetAgent(pred.Id)
	if err != nil {
		return err
	}
	pred = cur
	if leadEntryOf(pred) == "" || pred.Plain || stopped(pred) {
		return nil
	}
	exclude := map[string]bool{
		pred.LeadEntry:               true,
		pred.Kind + "|" + pred.Model: true,
	}
	// Only a pinned predecessor pins the walk (as nextOnChain does), and only on its own CLI: another CLI's entries
	// are picked on that CLI's logins. A merely
	// picked account does not pin: the walk may land on another account or CLI with headroom, and the pick's
	// account is still carried into the successor (without becoming its pin; switchRootFor restores the
	// predecessor's pinned status on it).
	pick := d.leadChoice(ctx, r, pred.RunId, pred.Repo, "", "", exclude, "", pred.Kind, d.leadStay(r, pred))
	if !pick.OK {
		d.log.Info("lead chain: no usable entry to move the lead to", "agent", pred.Name, "reason", reason, "note", pick.Note)
		return nil
	}
	m := &v1.SwitchAgentRequest{Model: pick.Model, Effort: pick.Effort, Account: pick.Account, Why: "automatic lead failover: " + reason}
	res, err := d.switchRootFor(ctx, meshdActor, ctx, pred, pick.Kind, m, reason, pick.Stamp)
	if err != nil {
		return err
	}
	succ := res.Msg.Executor
	dest := pick.Kind + "/" + orDefaultModel(pick.Model)
	d.pushLeadSwitch(context.WithoutCancel(ctx), pred, succ, dest, reason)
	return nil
}

// leadStay is the login a moving lead keeps on its own CLI: the one it is pinned to, else stayPin's.
func (d *Daemon) leadStay(r store.Reader, a *v1.Agent) string {
	if a.AccountPinned {
		return a.Account
	}
	return d.stayPin(r, a, a.Kind)
}

// switchRootToChain puts an already-running lead onto `leads.chain` (`mesh switch <root> --chain`): it
// walks the chain exactly as a spawn does (a pinned account pins the walk, as in switchLead) and takes the
// first usable entry. When that entry is the root's own CLI and model, the root keeps its conversation: it
// is stamped `lead_entry` in place, reopening only when the entry's effort differs from the one it runs on
// (a same-CLI effort switch). Otherwise the run hands over to a successor on that entry, stamped the same
// way (switchRootFor, as a failover does).
// mayChainSwitch is who may put a running lead onto `leads.chain`: the usual switch rule (a device, or
// the agent's parent), widened in exactly two narrow cases — a root putting itself on the chain, and a
// run's root putting another same-host run's root on it. The caller has already refused a non-root, a
// plain, a remote (another host's), a bridge or an adopted root, so neither widening reaches those.
func mayChainSwitch(actor *v1.Actor, pred *v1.Agent) error {
	if err := mayMove(actor, pred, "switch"); err == nil {
		return nil
	}
	if actor.Id == pred.Id {
		return nil // itself: a root has no parent, and the daemon itself does this at a failover
	}
	if actor.Class == v1.ActorClass_ACTOR_CLASS_ROOT && actor.RunId != "" && actor.RunId != pred.RunId {
		return nil // another run's root, on this host (a remote pred is refused by the caller)
	}
	return mayMove(actor, pred, "switch")
}

// chainAskedBy names who asked for a `--chain` switch, for the response (`asked_by`) and the recorded
// reason: the asking lead's name, with its run when it is another run's.
func chainAskedBy(actor *v1.Actor, pred *v1.Agent) string {
	if actor == nil || actor.Name == "" {
		return ""
	}
	if actor.RunId != "" && pred != nil && actor.RunId != pred.RunId {
		return actor.Name + " (run " + actor.RunId + ")"
	}
	return actor.Name
}

func (d *Daemon) switchRootToChain(ctx context.Context, actor *v1.Actor, pred *v1.Agent, m *v1.SwitchAgentRequest) (*connect.Response[v1.SwitchAgentResponse], error) {
	if pred.Role != v1.AgentRole_AGENT_ROLE_ROOT || pred.Plain {
		return nil, failedPrecondition("%s is not a run's lead: --chain puts a run's root onto `leads.chain`, so name the run's root", pred.Name)
	}
	if err := mayChainSwitch(actor, pred); err != nil {
		return nil, err
	}
	widened := mayMove(actor, pred, "switch") != nil
	askedBy := chainAskedBy(actor, pred)
	why := m.Why
	if askedBy != "" {
		if why != "" {
			why = "asked by " + askedBy + ": " + why
		} else {
			why = "asked by " + askedBy
		}
	}
	if pred.RemoteId != "" {
		return nil, failedPrecondition("%s runs on another host: it cannot be put onto this host's `leads.chain` from here; switch it to the chain in its host's own run instead", pred.Name)
	}
	if pred.Bridge || isAdopted(pred) {
		return nil, failedPrecondition("the run's root is your own %s session: it cannot be switched to another CLI", cliLabel(pred.Kind))
	}
	r := d.store.Read(ctx)
	if IsAgent(actor.Class) && actor.RunId != "" && actor.RunId != pred.RunId {
		// The cross-run widening reaches a run still going, never a closed one it would revive.
		run, gerr := r.GetRun(pred.RunId)
		if gerr != nil {
			return nil, gerr
		}
		if run.Status == v1.RunStatus_RUN_STATUS_CLOSED {
			return nil, failedPrecondition("%s's run (%s) is closed: its lead cannot be put onto the chain", pred.Name, pred.RunId)
		}
	}
	if widened && IsAgent(actor.Class) {
		// The two widenings are for an ordinary local lead, never a bridge root, a guest run's
		// agent, a recording interpreter, an unattended run's lead or a plain/adopted chat acting across runs (or on
		// itself): those callers never mutate another run's lead, and fail closed unread.
		caller, cerr := r.GetAgent(actor.Id)
		if cerr != nil || caller == nil || caller.Plain || caller.Bridge || isAdopted(caller) ||
			d.guestBarred(r, caller) || d.crossHostBarred(r, caller) || d.recordingRun(r, caller.RunId) || unattendedRun(r, caller.RunId) {
			return nil, denied("only an ordinary local run's lead may put a lead on `leads.chain` this way: a bridge, guest-run, recording, plain or adopted agent may not, nor the lead of a run nobody asked for")
		}
	}
	if widened && d.isSetupRun(r, pred.RunId) {
		// Neither widened case reaches the setup run — not another run's lead putting its root on
		// the chain, and not the setup root putting itself there. (A device, which may always
		// switch it, is not widened and keeps the usual path.)
		return nil, failedPrecondition("%s leads the setup run: it cannot be put on the chain by a lead's --chain switch", pred.Name)
	}
	pick := d.leadChoice(ctx, r, pred.RunId, pred.Repo, "", "", nil, "", pred.Kind, d.leadStay(r, pred))
	if !pick.OK {
		note := pick.Note
		if note == "" {
			note = "no usable entry (the chain is empty?)"
		}
		return nil, failedPrecondition("no usable entry on `leads.chain` to put %s on: %s", pred.Name, note)
	}
	wasModel, _, _ := target(pred)
	sameEntry := pick.Kind == pred.Kind && (pick.Model == "" || pick.Model == wasModel)
	if !sameEntry || stopped(pred) || pred.SessionId == "" {
		// Hand over the way a failover does, with the successor stamped from the picked entry.
		hm := &v1.SwitchAgentRequest{Meta: m.Meta, Model: pick.Model, Effort: pick.Effort, Account: pick.Account, Why: why}
		spawnCtx := ctx
		if widened {
			// Neither widened caller can spawn the successor root itself: a root may not start a
			// root, and an agent only in its own run. The daemon spawns it (as a failover does),
			// in the predecessor's run and name-checked; who asked stays in `why`/`asked_by`, and
			// the real actor still makes the handover's writes. The spawn runs under the shared
			// daemon actor, so the caller's mutation id is scoped to it and this run: forwarded
			// raw, another caller's same id would replay this run's successor into its own.
			spawnActor := &v1.Actor{Id: "meshd", Name: "meshd", Class: v1.ActorClass_ACTOR_CLASS_DEVICE, RunId: pred.RunId}
			spawnCtx = auth.WithActor(ctx, spawnActor)
			if mid := m.Meta.GetMutationId(); mid != "" {
				hm.Meta = &v1.RequestMeta{MutationId: actor.Id + ":" + pred.RunId + ":" + mid, ExpiresAt: m.Meta.GetExpiresAt()}
			} else {
				hm.Meta = nil
			}
		}
		res, herr := d.switchRootFor(ctx, actor, spawnCtx, pred, pick.Kind, hm, "", pick.Stamp)
		if herr != nil {
			return nil, herr
		}
		res.Msg.AskedBy = askedBy
		return res, nil
	}
	// In place: stamp the root, and set its effort to the entry's when it differs (a same-model effort
	// switch keeps its cache; no restart when nothing changes).
	effort := pick.Effort
	if pick.Model == "" {
		effort, _ = d.fitEffort(ctx, r, pred.Kind, wasModel, effort)
	}
	out := &v1.SwitchAgentResponse{AskedBy: askedBy}
	err := d.store.Write(ctx, actor, "", func(tx *store.Tx) error {
		e, gerr := tx.GetAgent(pred.Id)
		if gerr != nil {
			return gerr
		}
		wModel, wEffort, wDeny := target(e)
		e.LeadEntry = pick.Stamp
		// The walk's account is part of the pick (as at a spawn): apply it, so a root whose own login is
		// held moves to the free account the entry was usable on, instead of staying stamped on the held one.
		accountChanged := pick.Account != e.Account
		e.Account = pick.Account
		if effort != wEffort || accountChanged {
			if out.Reopen, gerr = requestReopen(tx, e, wModel, effort, wDeny, "moved", why); gerr != nil {
				return gerr
			}
		}
		out.CacheLost = wModel != wasModel
		out.Agent = e
		return tx.PutAgent(e)
	})
	if err != nil {
		return nil, err
	}
	if out.Reopen != nil {
		d.deliverSoon(out.Agent.Id)
	}
	out.Agent = d.view(out.Agent)
	return connect.NewResponse(out), nil
}

// pushLeadSwitch tells the user in one info line: a UserNotice through the pusher, so the host's
// `app.notify` decision decides whether it also pushes to phones, exactly as a permission expiry does.
func (d *Daemon) pushLeadSwitch(ctx context.Context, pred, succ *v1.Agent, dest, reason string) {
	if d.push == nil || succ == nil {
		return
	}
	body := say.Say("The run's lead moved from {cli}/{model} to {new} because {why}. The new lead ({agent}) takes over this run.",
		pred.Kind, orDefaultModel(pred.Model), dest, reason, succ.Name)
	d.push.announce(ctx, &v1.Event{RunId: pred.RunId, AgentId: succ.Id}, &notice.Notice{
		Kind: notice.Notify, Title: say.Say("Lead switched to {model}", dest), Body: notice.Brief(body),
		AgentID: succ.Id, Tab: notice.TabChat, ForUser: true, Tag: "lead-switch:" + pred.RunId})
}
