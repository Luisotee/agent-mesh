package daemon

// Reopens: the core rule of agent-mesh is that a model change reopens the agent's own conversation (`claude
// --resume <session> --model … --effort …`), never a fresh agent briefed again, so the agent keeps what it
// learned. Approve (plan → execution tier), switch (another tier, model or effort, or the next model of a chain
// on a quota) and resume (a stopped agent) all come down to one path: a Reopen stored on the agent, carried out
// by reopen at its next IDLE (or at once when it is idle or stopped), before any doorbell.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	termv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/term/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/reducer"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// StopWait bounds how long a reopen waits for the old process to exit after SIGTERM (the host sends SIGKILL
// after its own grace).
var StopWait = 15 * time.Second

// Test seams (nil in production): called at the points a race needs to be forced at.
var (
	spawnPlannedHook      func()               // SpawnAgent: planned, before the agent is stored
	sendPlannedHook       func()               // SendMessage: prepared, before the write that stores the message
	spawnCommittedHook    func(agentID string) // SpawnAgent: stored, before its terminal starts (its lock held)
	stopRunLockedHook     func()               // StopRun: the run's agents locked, before the run is closed
	stopAgentLockedHook   func()               // StopAgent: the agent locked, before cancelling its pending reopen
	permissionPlannedHook func()               // RequestPermission: the parent read, before the message to it is stored
)

// launchedHook is a test seam: called once a reopen's terminal is started and before it is recorded, with a
// function that kills that process and reports whether its exit was seen.
var launchedHook func(agentID string, die func() bool)

// namedEffort is the effort of a model named without one (bin/mesh's NAMED_EFFORT).
const namedEffort = "high"

func failedPrecondition(format string, args ...any) error {
	return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(format, args...))
}

// ── tiers ──

// tierChain is a tier's model chain and effort for a kind, from the settings, ranked for build work: an agent's
// chain is agentTierChain, a job's tierChainFor with its kind. A tier the kind doesn't have is
// InvalidArgument, naming the ones it has. An `@<profile>` key resolves through the profile (profiles.go).
// An empty (unset) tier chain is computed from the model catalog for that CLI at the tier's level
// (tierChainFor with the build kind); a set chain is a pin, used as-is.
func (d *Daemon) tierChain(r store.Reader, kind, tier string) ([]string, string, error) {
	chain, effort, _, err := d.tierChainFor(r, kind, tier, routing.Build)
	return chain, effort, err
}

// tierChainFor is tierChain for one catalog kind of work (build for spawns, review for reviewers):
// the pinned chain when set, else the catalog-ranked ids for the CLI at the tier's level, with each
// candidate's cell effort. `top` is strong with named-only routes allowed.
func (d *Daemon) tierChainFor(r store.Reader, kind, tier string, catKind routing.Kind) ([]string, string, map[string]string, error) {
	return d.tierChainForBand(r, kind, tier, catKind, lean{})
}

// tierChainForBand is tierChainFor with a lean preset on the ranked job (a zero lean leaves the
// rank to the host, as in rankedCandidates).
func (d *Daemon) tierChainForBand(r store.Reader, kind, tier string, catKind routing.Kind, ln lean) ([]string, string, map[string]string, error) {
	if strings.HasPrefix(tier, "@") {
		rt, err := d.resolveRoute(r, kind, tier)
		if err != nil {
			return nil, "", nil, err
		}
		if len(rt.Chain) == 0 {
			// No explicit model: the profile stands for its base tier, computed from the catalog
			// like any unset tier (a profile's own effort still wins).
			chain, effort, efforts, err := d.tierChainForBand(r, rt.Kind, rt.Tier, catKind, ln)
			if err != nil {
				return nil, "", nil, err
			}
			if rt.Effort != "" {
				effort = rt.Effort
			}
			return chain, effort, efforts, nil
		}
		return rt.Chain, rt.Effort, nil, nil
	}
	key := "tiers." + kind + "." + tier + "."
	if _, ok := d.schema.Lookup(key + "model"); !ok {
		var have []string
		for _, k := range d.schema.Keys("tiers." + kind + ".") {
			if t, ok := strings.CutSuffix(strings.TrimPrefix(k, "tiers."+kind+"."), ".model"); ok {
				have = append(have, t)
			}
		}
		if len(have) == 0 {
			return nil, "", nil, invalid("%s has no tiers in the settings: name a model", kind)
		}
		return nil, "", nil, invalid("%s has no %q tier: one of %s", kind, tier, strings.Join(have, ", "))
	}
	models, err := d.Setting(r, key+"model")
	if err != nil {
		return nil, "", nil, err
	}
	effort, err := d.Setting(r, key+"effort")
	if err != nil {
		return nil, "", nil, err
	}
	var chain []string
	for _, m := range models.([]any) {
		chain = append(chain, m.(string))
	}
	if len(chain) > 0 {
		return chain, effort.(string), nil, nil
	}
	// Computed from the catalog: ranked ids for this CLI at the tier's level.
	job := routing.Job{Kind: catKind, Level: levelOfTier(tier), NamedOnly: tier == "top", Strength: catKind == routing.Plan || catKind == routing.Lead}
	if ln.band != "" && job.Level != routing.Strong && !job.Strength {
		job.Band = ln.band // a mode's band shapes good-enough tiers only: never a strong (strength) pick
	}
	ranked, notes := d.rankedCandidates(context.Background(), r, job, kind, "", ln)
	if len(ranked) == 0 {
		// What the user answered about training rules them all out: that answer, in words, not a reason per model.
		if d.trainingMode(r) == "avoid" && slices.ContainsFunc(notes, func(n string) bool { return strings.Contains(n, "`models.training`") }) {
			return nil, "", nil, invalid("you chose that models that may train on prompts must not see your code, and %s has no other model ready here. "+
				"Sign in to a plan, or set \"Models that train on prompts\" to accept in Settings (`models.training`; `mesh route` says why each model is left out)", kind)
		}
		return nil, "", nil, invalid("no catalog model for %s %s can run (%s): name a model, or set tiers.%s.%s.model", kind, tier, strings.Join(notes, "; "), kind, tier)
	}
	efforts := map[string]string{}
	for _, c := range ranked {
		chain = append(chain, c.ID)
		efforts[c.ID] = c.Effort
	}
	return chain, effort.(string), efforts, nil
}

// roleChain is a role's model chain for one CLI: the pinned `roles.<role>.<cli>.model` when set, else
// the catalog-ranked ids for the role's kind of work on that CLI, with each candidate's cell effort.
func (d *Daemon) roleChain(ctx context.Context, r store.Reader, role, kind, repo string, ln lean) ([]string, string, map[string]string, error) {
	var models []string
	effort := "medium" // a judge role has no `roles.*` leaves: its models come from the catalog ranking (and `models.pins`)
	if !settings.IsJudgeKind(role) && role != courierRole {
		var err error
		if models, err = d.settingStrings(r, "roles."+role+"."+kind+".model"); err != nil {
			return nil, "", nil, err
		}
		if effort, err = d.settingString(r, "roles."+role+"."+kind+".effort"); err != nil {
			return nil, "", nil, err
		}
		if len(models) > 0 {
			return models, effort, nil, nil
		}
	}
	catKind, level := routing.Lookup, routing.Light
	switch role {
	case "understand":
		catKind, level = routing.Understand, routing.Mid
	case "researcher":
		catKind, level = routing.Research, routing.Mid
	default:
		if settings.IsJudgeKind(role) || role == courierRole {
			catKind, level = roleCatalogKind(role), roleDefaultLevel(role)
		}
	}
	job := routing.Job{Kind: catKind, Level: level}
	ln = d.leanOr(r, ln, "", repo)
	ranked, notes := d.rankedCandidates(ctx, r, job, kind, repo, ln)
	efforts := map[string]string{}
	for _, c := range ranked {
		models = append(models, c.ID)
		efforts[c.ID] = c.Effort
	}
	if len(models) == 0 {
		return nil, effort, nil, invalid("no catalog model for the %s role on %s (%s)", role, kind, strings.Join(notes, "; "))
	}
	return models, effort, efforts, nil
}

// pickJob resolves what an agent runs on: a tier's first model with quota left (limits.go) at its effort, or a
// named model (at the effort named, else the one its name fixes, as an exact agy id does, else the tier's, else
// high), with named and fallback kept apart for a `models.efforts` job: a named effort wins, else
// the map's effort for the picked model and job, else the fallback (the tier's effort here).
func (d *Daemon) pickJob(r store.Reader, kind, tier, model, named, fallback, what, job string, reviewer bool) (string, string, error) {
	return d.pickInJob(r, "", "", kind, tier, model, named, fallback, what, reviewer, job)
}

// pickInJobOn is the pick for work in a repo that may be set to keep its code from OpenCode's free models
// (freemodels.go): `freeOff` is the setting's entry that lists the repo ("" when it may use them), and `repo`
// names it in the error. Only the zero-cost models are held back: a named one that is free (or can't be told
// from one) is refused, and a tier's chain loses its free models. It takes a `models.efforts` job and a fallback
// effort kept apart from a named one: the effort is decided once the model is picked (jobEffort). A fallback of ""
// leaves the tier's own effort (its chain's), then a named model's own fixed effort, then `high`, as before. It also
// returns the account the model was picked on (a pin when one is given: a pinned agent stays on its account).
func (d *Daemon) pickInJob(r store.Reader, repo, freeOff, kind, tier, model, named, fallback, what string, reviewer bool, job string) (string, string, error) {
	m, e, _, err := d.pickInJobOn(r, repo, freeOff, kind, tier, model, named, fallback, what, reviewer, job, "", lean{})
	return m, e, err
}

// pickInJobOn is pickInJob, and the account it picked the model on. It is pickInJobNote without the fit note.
func (d *Daemon) pickInJobOn(r store.Reader, repo, freeOff, kind, tier, model, named, fallback, what string, reviewer bool, job, pin string, ln lean) (string, string, string, error) {
	m, e, account, _, err := d.pickInJobNote(r, repo, freeOff, kind, tier, model, named, fallback, what, reviewer, job, pin, ln)
	return m, e, account, err
}

func (d *Daemon) pickInJobNote(r store.Reader, repo, freeOff, kind, tier, model, named, fallback, what string, reviewer bool, job, pin string, ln lean) (string, string, string, string, error) {
	return d.pickInJobNoteFor(r, repo, freeOff, kind, tier, model, named, fallback, what, reviewer, job, pin, ln, "")
}

func (d *Daemon) pickInJobNoteFor(r store.Reader, repo, freeOff, kind, tier, model, named, fallback, what string, reviewer bool, job, pin string, ln lean, catKind routing.Kind) (string, string, string, string, error) {
	// A stayPin default-account sentinel stays in pickPin (firstFreeJob and patientChain understand it); the raw
	// account uses here (goEntryHold, the named model's account) take "" for the default account.
	pickPin := pin
	if pin == accountDefaultName {
		pin = ""
	}
	ln = d.leanOr(r, ln, "", repo)
	if freeOff != "" && kind == opencode.Kind && model != "" {
		if err := d.checkNotFree(repo, freeOff, model); err != nil {
			return "", "", "", "", err
		}
	}
	// A named model a `models.avoid`/`models.training` rule matches is refused with the reason, never swapped.
	if model != "" && model != opencode.FreeFamily {
		if err := d.checkAvoidExplicit(r, kind, model); err != nil {
			return "", "", "", "", err
		}
	}
	if named != "" && !validEffort(named) {
		return "", "", "", "", invalid("effort %q: one of %s", named, strings.Join(settings.Efforts, ", "))
	}
	if model != "" {
		if !d.goAllowed(r, model) {
			return "", "", "", "", d.goRefusal(model)
		}
		if kind == claude.Kind && goModel(kind, model) {
			// Naming a Go model is no way around a Go lockout, its 429 or the canary hold: the chain walk skips these,
			// and a launch on a held model would fail or bypass the update check.
			if until, _, err := d.goEntryHold(r, kind, pin, model, d.now()); err != nil {
				return "", "", "", "", err
			} else if !until.IsZero() {
				return "", "", "", "", invalid("%s is held until %s (the Go meter, its 429 or the Claude Code canary): pick another model or wait for the reset",
					model, until.UTC().Format(time.RFC3339))
			}
		}
		// An exact id's own level (agy) is the model's own named effort. The fallback is the caller's
		// (exec/review) effort, else the tier's, else `high`; the map for this job sits between named and fallback.
		effNamed := named
		if effNamed == "" && !(kind == opencode.Kind && model == opencode.FreeFamily) {
			effNamed = d.rt.adapters.ModelEffort(context.Background(), kind, model)
		}
		fb := fallback
		if tier != "" {
			_, e, err := d.tierChain(r, kind, tier)
			if err != nil && !strings.Contains(err.Error(), "no catalog model") {
				// A named model needs no ranked chain: the tier only lends its fallback effort.
				// A CLI with no catalog model for the tier (Copilot on a cleared pin) still runs
				// the named model; a tier that does not exist is still refused above.
				return "", "", "", "", err
			}
			if fb == "" {
				fb = e
			}
		}
		if fb == "" {
			fb = namedEffort
		}
		if kind == opencode.Kind && model == opencode.FreeFamily {
			expanded := d.expandChain(kind, []string{model})
			expanded, skipped := d.filterChain(r, kind, expanded)
			if len(expanded) == 0 {
				return "", "", "", "", invalid("no free model passes `models.avoid`/`models.training`: %s", strings.Join(skipped, "; "))
			}
			chosen := d.firstFreeJob(r, kind, fb, expanded, reviewer, job, pickPin)
			if chosen.Model == "" {
				return "", "", "", "", invalid("%s", d.openCodeNoFreeError())
			}
			eff, note := d.jobEffortAt(context.Background(), r, kind, chosen.Model, job, d.levelOfRoute(r, kind, tier), named, fb, "", ln.mode)
			return chosen.Model, eff, chosen.Account, withNote(note, d.skippedHoldNote(r, kind, expanded, chosen.Model, job)), nil
		}
		eff, note := d.jobEffortAt(context.Background(), r, kind, model, job, d.levelOfRoute(r, kind, tier), effNamed, fb, "", ln.mode)
		// agy: a named model no account here lists at the effort it launches at is refused now, not at launch (`no agy
		// model matches`); an account whose listing is not cached yet is not counted against it. A pinned account that
		// does not list it is refused there too, since the pin cannot move.
		if kind == agy.Kind {
			if d.agyNoneOffers(r, model, eff, pickPin) {
				return "", "", "", "", invalid("%s is not listed by agy at %s on any account here (`agy models`): pick a model agy lists, or another effort", model, eff)
			}
		}
		// A named model is the user's choice: a hold does not refuse it, but the record says it may fail again.
		// With no account pinned, the first account in try order on which the model is not held takes it (a model
		// held on the default login may be free on an added one); every account held keeps it on the first
		// account, with the hold note (usableAccount: an account at its reserve, or whose agy listing doesn't offer the
		// model, is passed over too, or the launch would refuse the spawn though a later account could run it). A pin still
		// wins: only that account is ever tried.
		account := pin
		if pin == "" && pickPin == "" {
			if acct, why := d.usableAccount(r, "", kind, model, eff, reviewer, ""); why == "" {
				account = acct
			}
		}
		if pickPin != "" && !d.loginOffers(kind, account, model, orDefault(eff, namedEffort)) {
			return "", "", "", "", loginLacks(d, r, kind, account, model, eff)
		}
		if until, _, err := d.modelHoldFor(r, kind, account, model, d.now()); err == nil && !until.IsZero() {
			note = withNote(note, heldPickNote(model, until, d.now()))
		}
		return model, eff, account, note, nil
	}
	if tier == "" {
		return "", "", "", "", invalid("give a tier for %s (light, mid, strong, …: `mesh settings --prefix tiers.%s.` shows "+
			"what each is for), or a model if the user named one: there is no default model", what, kind)
	}
	chain, e, chainEfforts, err := d.pickChainEfforts(r, repo, freeOff, kind, tier, reviewer, job, ln, catKind)
	if err != nil {
		return "", "", "", "", err
	}
	fb := fallback
	if fb == "" {
		fb = e
	}
	pace := d.resolvePace(r, ln.pace)
	var yieldNote string
	if routing.CostFirst(pace) {
		kept, w := d.patientChain(r, kind, chain, pickPin, &patientJob{kind: orKind(catKind, catKindOfJob(job, reviewer)), level: d.patientLevel(r, kind, tier)}, pace == routing.PacePatient, ln.run)
		if len(kept) == 0 && w.waiting() {
			return "", "", "", "", patientRefusal(w)
		}
		if len(kept) == 0 && len(w.yielded) > 0 {
			return "", "", "", "", invalid("%s pace: every model for %s is a local slot left to a patient run waiting for it; name a model or set the run's pace", pace, what)
		}
		chain = kept
		if len(w.yielded) > 0 {
			yieldNote = strings.Join(w.yielded, ", ") + " left to a patient run waiting for its local slot"
		}
	} else {
		// urgent: only `local.order` holds a run back from a local model (the cost-first paces applied it above)
		if kept := d.orderYieldChain(r, kind, chain, ln.run); len(kept) != len(chain) {
			if len(kept) == 0 {
				return "", "", "", "", invalid("every model for %s is a local model kept for a run that comes first in `local.order`; name a model or change the order", what)
			}
			chain = kept
		}
	}
	chosen := d.firstFreeJobAs(pace == routing.PacePatient, r, kind, fb, chain, reviewer, job, pickPin)
	if chosen.Model == "" {
		return "", "", "", "", invalid("%s", d.openCodeNoFreeError())
	}
	if pace == routing.PacePatient && d.isLocal(kind, chosen.Model) {
		d.patientWait.Delete(ln.run) // the run took the slot it waited for
	}
	eff, note := d.jobEffortAt(context.Background(), r, kind, chosen.Model, job, d.levelOfRoute(r, kind, tier), named, fb, chainEfforts[chosen.Model], ln.mode)
	if ln.pace == routing.PaceUrgent {
		if est := d.speedEstimate(kind, chosen.Model, catKind, levelOfTier(tier).String()); est.haveB {
			note = withNote(note, "urgent pace: "+chosen.Model+" "+est.text(catKind, false))
		}
	}
	return chosen.Model, eff, chosen.Account, withNote(withNote(note, yieldNote), d.skippedHoldNote(r, kind, chain, chosen.Model, job)), nil
}

// holdWhen is a hold's end as a note says it: the clock when it is today, with the date when it is not (a hold can
// run up to eight days, so "until 15:04" would read as today).
func holdWhen(until, now time.Time) string {
	u, n := until.Local(), now.Local()
	if u.Year() == n.Year() && u.YearDay() == n.YearDay() {
		return u.Format("15:04")
	}
	return u.Format("2006-01-02 15:04")
}

// heldPickNote says why a named model at a limit runs anyway: the user chose it, so it is not refused, but the spawn
// record warns that the limit may take it down again.
func heldPickNote(model string, until, now time.Time) string {
	return fmt.Sprintf("%s is held until %s (a limit: it may fail again)", model, holdWhen(until, now))
}

// skippedHoldNote names what a chain walk passed because it is held at a limit, so the spawn or review record says
// which was skipped and until when. When the whole chain was held (the walk took the one freed first), it says that
// instead. A model skipped for any other reason is not named here: its refusal or note is its own.
func (d *Daemon) skippedHoldNote(r store.Reader, kind string, chain []string, chosen, job string) string {
	// The walk firstFreeJob made: a model its job skips, or a Go one the host doesn't allow, never reaches the
	// hold test, so naming it as held would be wrong.
	if job != "" {
		var kept []string
		for _, m := range chain {
			if !d.skipForJob(r, kind, m, job) {
				kept = append(kept, m)
			}
		}
		if len(kept) > 0 {
			chain = kept
		}
	}
	chain = d.allowGoChain(r, chain)
	now := d.now()
	heldUntil := func(m string) time.Time {
		return d.modelHeldOnAll(r, kind, m, now)
	}
	if until := heldUntil(chosen); !until.IsZero() {
		return fmt.Sprintf("%s is held until %s (no model of the chain had quota: it may fail again)", chosen, holdWhen(until, now))
	}
	for _, m := range chain {
		if m == chosen {
			return ""
		}
		if until := heldUntil(m); !until.IsZero() {
			return fmt.Sprintf("%s held until %s (a limit), so %s was picked", m, holdWhen(until, now), chosen)
		}
	}
	return ""
}

// pickChainEfforts is the chain a pick of a tier walks (and the tier's effort): the tier's models expanded, for a reviewer on
// OpenCode in the review order (reviewChain), without the free ones a repo keeps its code from. A reviewer's pick
// (reviewerModel) and the spawn's own share it.
// pickChainEfforts is pickChain plus the catalog cell effort per model when the chain was computed
// (nil for a pin), so the pick runs at its cell's effort for the tier's level.
// job (a `models.efforts` job) controls effort/skip; catKind ranks the chain for that kind of work, as `mesh route` does.
func (d *Daemon) pickChainEfforts(r store.Reader, repo, freeOff, kind, tier string, reviewer bool, job string, ln lean, catKind routing.Kind) ([]string, string, map[string]string, error) {
	if catKind == "" {
		catKind = catKindOfJob(job, reviewer)
	}
	ln = d.leanOr(r, ln, "", repo)
	chain, e, efforts, err := d.tierChainForBand(r, kind, tier, catKind, ln)
	if err != nil {
		return nil, "", nil, err
	}
	chain = d.expandChain(kind, chain)
	if reviewer && kind == opencode.Kind {
		chain = d.reviewChain(kind, chain)
		if tier == "strong" {
			chain = d.dropFreeKeepPaid(chain, nil)
		}
	}
	// The acceptance rules hold whatever chain is in force, after every expansion (reviewChain adds the free
	// variant of each Go model): a model a rule matches (or an OpenCode model no facts clear) is dropped before
	// the walk, and a chain it empties is refused here with the reasons.
	{
		kept, skipped := d.filterChain(r, kind, chain)
		if len(skipped) > 0 && len(kept) == 0 {
			return nil, "", nil, invalid("every model of the %s %s chain is refused by `models.avoid`/`models.training`: %s", kind, tier, strings.Join(skipped, "; "))
		}
		chain = kept
	}
	if freeOff != "" && kind == opencode.Kind {
		if chain, err = d.dropFree(repo, freeOff, chain); err != nil {
			return nil, "", nil, err
		}
	}
	return chain, e, efforts, nil
}

func validEffort(e string) bool {
	for _, x := range settings.Efforts {
		if e == x {
			return true
		}
	}
	return false
}

// ── the agent's target ──

// target is what an agent runs on once any pending reopen is done: a second request builds on the first.
func target(a *v1.Agent) (model, effort string, deny bool) {
	if p := a.PendingReopen; p != nil {
		return p.Model, p.Effort, p.DenyEdits
	}
	return a.Model, a.Effort, a.DenyEdits
}

// setPhase changes an agent's phase, with its event.
func setPhase(tx *store.Tx, a *v1.Agent, to v1.AgentPhase, why string) error {
	if a.Phase == to {
		return nil
	}
	from := a.Phase
	a.Phase = to
	_, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id, Payload: &v1.Event_AgentPhaseChanged{
		AgentPhaseChanged: &v1.AgentPhaseChanged{From: from, To: to, Why: why}}})
	return err
}

// endExecution settles an agent's tier when its execution phase ends (a new task, or a plan): the model it
// runs on is its execution tier's, so that tier is the chain `switch --next` walks, never the planning tier's.
func endExecution(a *v1.Agent) {
	if a.Phase == v1.AgentPhase_AGENT_PHASE_EXECUTING {
		a.Tier, a.Profile = a.ExecTier, a.ExecProfile
	}
	a.ExecTier, a.ExecProfile = "", ""
}

// endPlanPhase is a direct task: the plan phase, if any, is over (setPhase to UNSPECIFIED, with its tier settled).
func endPlanPhase(tx *store.Tx, a *v1.Agent, why string) error {
	endExecution(a)
	return setPhase(tx, a, v1.AgentPhase_AGENT_PHASE_UNSPECIFIED, why)
}

// backTier is the tier an agent goes back to when it executes after a re-plan: the one it executes on now, or has run
// on (none for a named model, which approve then names). A planner keeps the one it has.
func backTier(a *v1.Agent) string {
	switch a.Phase {
	case v1.AgentPhase_AGENT_PHASE_EXECUTING, v1.AgentPhase_AGENT_PHASE_PLANNING:
		return routeKey(a.ExecTier, a.ExecProfile)
	}
	return routeKey(a.Tier, a.Profile)
}

// replanTarget is the model, effort and tier an agent plans on again. The tier is required: which one fits is the
// task's, the risk's and the quota's call, not a default. A model a resume also names is taken (the tier still decides
// its default effort and is recorded), and an effort steps up on it.
func (d *Daemon) replanTarget(r store.Reader, a *v1.Agent, tier, model, effort string) (string, string, string, error) {
	if tier == "" {
		return "", "", "", invalid("a re-plan names the tier to plan on: add --tier <tier>")
	}
	m, e, err := d.pickForJob(r, a, tier, model, effort, "", a.Name+"'s planning", "plan")
	return m, e, tier, err
}

// replanTask puts a live worker back into planning in its own conversation: its plan phase, the planning deny list
// and the plan tier's model (or the effort given), by a reopen; ApproveAgent then moves it to execution as after a
// first plan. A worker already planning under the deny list, with nothing to change, takes the task as more work for its plan (one that entered planning by sending a plan, with no deny list, is reopened under it).
func (d *Daemon) replanTask(tx *store.Tx, a *v1.Agent, tier, effort string) error {
	cm, ce, cd := target(a)
	away := asleep(a) // the task wakes it, into planning
	model, eff, err := d.replanPhase(tx, a, tier, effort, away)
	if err != nil {
		return err
	}
	if away {
		if err := d.reserveCheck(tx.Reader, a.RunId, a.Kind, a.Account, model, eff, "re-planning "+a.Name, isReviewer(a)); err != nil {
			return err
		}
		return tx.PutAgent(a)
	}
	if model != cm || eff != ce || !cd {
		if _, err := requestReopen(tx, a, model, eff, true, "re-plan", ""); err != nil {
			return err
		}
	}
	return tx.PutAgent(a)
}

// replanPhase puts a worker in its plan phase again and answers the model and effort it plans on. away is for a stopped
// one that can't be resumed now: it has no process to reopen, so the next resume, which brings it back as it was, finds
// it a planner on that model under the edit block. Nothing is changed when it is refused. The caller stores the agent.
func (d *Daemon) replanPhase(tx *store.Tx, a *v1.Agent, tier, effort string, away bool) (string, string, error) {
	cm, ce, cd := target(a)
	back := backTier(a)
	model, eff, planTier, err := d.replanTarget(tx.Reader, a, tier, "", effort)
	if err != nil {
		return "", "", err
	}
	if !away {
		if err := d.reserveCheck(tx.Reader, a.RunId, a.Kind, a.Account, model, eff, "re-planning "+a.Name, isReviewer(a)); err != nil {
			return "", "", err
		}
		if (model != cm || eff != ce || !cd) && a.SessionId == "" {
			return "", "", failedPrecondition("%s's conversation id is not known yet, so it can't be reopened into planning: "+
				"send the task again once it has started", a.Name)
		}
	}
	tier, prof, err := d.splitRoute(tx.Reader, a.Kind, planTier)
	if err != nil {
		return "", "", err
	}
	backT, backP, err := d.splitRoute(tx.Reader, a.Kind, back)
	if err != nil {
		return "", "", err
	}
	a.Tier, a.Profile, a.ExecTier, a.ExecProfile, a.Pinned = tier, prof, backT, backP, false
	replanned(a)
	if a.Role == v1.AgentRole_AGENT_ROLE_WORKER {
		a.Job = "plan" // as a stopped worker's re-plan (reviveAs): its effort and limit moves are a planner's
	}
	if away {
		a.Model, a.Effort, a.DenyEdits = model, eff, true
	}
	return model, eff, setPhase(tx, a, v1.AgentPhase_AGENT_PHASE_PLANNING, "re-plan")
}

// directStartRe is how a direct task begins (bin/mesh's DIRECT_RE, DIRECT_PREFIX): "Direct task" and then
// "(no plan)", a colon, a period before whitespace or the end, or the end of its line. The daemon reads it as
// bin/mesh does, to tell a task with no plan phase from one the agent plans: "Direct tasks are…" and "Direct
// task.md…" are planned.
var directStartRe = regexp.MustCompile(`^Direct task(?:\s*\(no plan\)|:|\.(?:\s|$)|[ \t\r]*(?:\n|$))`)

func isDirectTask(body string) bool { return directStartRe.MatchString(strings.TrimSpace(body)) }

// readOnlyStartRe is how a read-only task begins (bin/mesh's ASK_PREFIX and REVIEW_PREFIX): PROTOCOL.md rule 6.
var readOnlyStartRe = regexp.MustCompile(`^(?:Question|Review|Research) \(read-only\)`)

func isReadOnlyTask(body string) bool { return readOnlyStartRe.MatchString(strings.TrimSpace(body)) }

// becomesWorker reports whether a task with this body, sent to this agent, gives an asker or reviewer a change
// to make: any task that is not a read-only one, unless a worker started the agent. A worker never gets a change
// worker (mayStart), so a plain task to its asker stays a read-only follow-up, as it was before roles changed.
func (d *Daemon) becomesWorker(r store.Reader, a *v1.Agent, body string) bool {
	if !adapter.ReadOnly(a.Role) || isReadOnlyTask(body) || a.Peer {
		return false // a peer's asker only answers, whatever it is sent
	}
	parent := v1.ActorClass_ACTOR_CLASS_DEVICE // started by a device: no parent agent
	if a.ParentId != "" {
		p, err := d.getAgent(r, a.ParentId)
		if err != nil {
			return false
		}
		parent = ClassOf(p.Role)
	}
	return mayStart(parent, v1.AgentRole_AGENT_ROLE_WORKER)
}

// takeChange turns an asker or reviewer that was given a change task into a worker, in the same conversation
// (bin/mesh does the same: the role is the agent's, not its start): its role and its live tokens' class change,
// and a planned task puts it in the plan phase, still under the planning deny list its read-only start gave it
// (approve then reopens it without, on the execution tier; a direct task lifts it through directTask or
// revive). It stores the agent. A task that is read-only, one sent to any other role, and one to an agent a
// worker started change nothing. On a stopped agent whose resume is then refused, the conversion stays with the
// stored task: the next resume brings it back as the worker the task is for.
func (d *Daemon) takeChange(tx *store.Tx, a *v1.Agent, body string, planned bool) error {
	if !d.becomesWorker(tx.Reader, a, body) {
		return nil
	}
	from := a.Role
	why := "change task"
	if planned {
		why = "planned change task"
	}
	a.Role = v1.AgentRole_AGENT_ROLE_WORKER
	if planned {
		replanned(a)
		a.Job = "plan" // a planned change task plans first, as a spawn in the plan phase does
	} else {
		tier := a.Tier
		if a.Phase == v1.AgentPhase_AGENT_PHASE_EXECUTING {
			tier = a.ExecTier
		}
		a.Job = buildJob(a, tier)
	}
	a.DenyEdits = true // it was launched under the read-only list: until it is lifted, the list is its own
	if err := tx.SetTokenClass(a.Id, ClassOf(a.Role)); err != nil {
		return err
	}
	if _, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id, Payload: &v1.Event_AgentRoleChanged{
		AgentRoleChanged: &v1.AgentRoleChanged{From: from, To: a.Role, Why: why}}}); err != nil {
		return err
	}
	if planned {
		a.Pinned = false // a named model covers the whole task, but a plan phase now exists to approve into a tier
		endExecution(a)
		if err := setPhase(tx, a, v1.AgentPhase_AGENT_PHASE_PLANNING, why); err != nil {
			return err
		}
	}
	return tx.PutAgent(a)
}

// directTask applies a direct task sent to an agent outside resume: the plan phase it was in ends, and the
// planning deny list goes unless the role is read-only. A running process can't change its deny list, so that
// is a reopen of the same model and effort; a stopped or asleep agent just launches without it when it next starts.
func (d *Daemon) directTask(tx *store.Tx, a *v1.Agent) error {
	model, effort, deny := target(a)
	lift := deny && !adapter.ReadOnly(a.Role)
	if a.Phase == v1.AgentPhase_AGENT_PHASE_UNSPECIFIED && !lift {
		return nil
	}
	// Lifting a running planner's deny list reopens it on the model it has: not onto a free one its repo now refuses
	// (a stopped one is checked when it is resumed). Before anything is written.
	if lift && (a.PendingReopen != nil || !stopped(a) && !asleep(a)) {
		if err := d.checkKept(tx.Reader, a, model); err != nil {
			return err
		}
	}
	wasPlanning := a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING
	if err := endPlanPhase(tx, a, "direct task"); err != nil {
		return err
	}
	if wasPlanning && !adapter.ReadOnly(a.Role) {
		a.Job = buildJob(a, a.Tier) // the plan phase is over: it executes now
	}
	if lift {
		switch {
		case a.PendingReopen != nil || !stopped(a) && !asleep(a):
			if a.SessionId == "" {
				return failedPrecondition("%s's conversation id is not known yet, so it can't be reopened without its "+
					"planning deny list: send the task again once it has started", a.Name)
			}
			if _, err := requestReopen(tx, a, model, effort, false, "direct task", ""); err != nil {
				return err
			}
		default:
			a.DenyEdits = false
		}
	}
	return tx.PutAgent(a)
}

// requestReopen stores a reopen on the agent (replacing one not done yet), with its event. The caller stores the
// agent and, after the commit, calls deliverSoon.
func requestReopen(tx *store.Tx, a *v1.Agent, model, effort string, deny bool, why, reason string) (*v1.Reopen, error) {
	return requestReopenWith(tx, a, model, effort, deny, why, reason, false)
}

// requestReopenWith is requestReopen for a reopen that starts a fresh conversation (a root's reset) when fresh: the
// event it records says so.
func requestReopenWith(tx *store.Tx, a *v1.Agent, model, effort string, deny bool, why, reason string, fresh bool) (*v1.Reopen, error) {
	return requestReopenAs(tx, a, model, effort, deny, why, reason, fresh, a.Account)
}

// requestReopenOn is requestReopen onto another account: the agent keeps its own until the launch succeeds (the reopen
// applies the account), so a failed move leaves it on the login it had.
func requestReopenOn(tx *store.Tx, a *v1.Agent, model, effort string, deny bool, why, reason, account string) (*v1.Reopen, error) {
	return requestReopenAs(tx, a, model, effort, deny, why, reason, false, account)
}

func requestReopenAs(tx *store.Tx, a *v1.Agent, model, effort string, deny bool, why, reason string, fresh bool, account string) (*v1.Reopen, error) {
	r := &v1.Reopen{Id: ids.New("o", 10), Model: model, Effort: effort, DenyEdits: deny, Why: why, Reason: reason,
		RequestedAt: timestamppb.New(tx.Now()), RequestedBy: tx.Actor, Fresh: fresh, Account: account}
	a.PendingReopen = r
	_, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id, Payload: &v1.Event_AgentReopenRequested{
		AgentReopenRequested: &v1.AgentReopenRequested{Reopen: r}}})
	return r, err
}

// storeMessage stores a message to an agent from the transaction's actor, with its event. An info is the host's own
// note, whoever's action it follows, so it is the mesh's: from a device it would read as the user's own words.
func storeMessage(tx *store.Tx, a *v1.Agent, typ v1.MessageType, body string) (*v1.Message, error) {
	return storeMessageLateral(tx, a, typ, body, false)
}

// storeMessageLateral is storeMessage with the message marked as peer talk between workers of one run
// (`Lateral`, so it reads as peer data, never a parent's answer).
func storeMessageLateral(tx *store.Tx, a *v1.Agent, typ v1.MessageType, body string, lateral bool) (*v1.Message, error) {
	from := tx.Actor
	if typ == v1.MessageType_MESSAGE_TYPE_INFO {
		from = meshActor
	}
	m := &v1.Message{Id: ids.New("m", 10), RunId: a.RunId, From: from, ToId: a.Id, ToName: a.Name, Type: typ,
		Body: body, CreatedAt: timestamppb.New(tx.Now()), Lateral: lateral}
	if err := tx.PutMessage(m); err != nil {
		return nil, err
	}
	_, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id, Payload: &v1.Event_MessageSent{
		MessageSent: &v1.MessageSent{Message: m}}})
	return m, err
}

// isReport is a message type an agent reports with; info and wait don't answer a task.
func isReport(t v1.MessageType) bool {
	switch t {
	case v1.MessageType_MESSAGE_TYPE_PLAN, v1.MessageType_MESSAGE_TYPE_QUESTION,
		v1.MessageType_MESSAGE_TYPE_DONE, v1.MessageType_MESSAGE_TYPE_FAILED:
		return true
	}
	return false
}

// lastReport is an agent's newest report to its parent since its last task or answer, or nil (a question to
// one of its own children is no report).
func lastReport(r store.Reader, a *v1.Agent) (*v1.Message, error) {
	msgs, err := r.RunMessages(a.RunId, "", -1) // -1: no limit
	if err != nil {
		return nil, err
	}
	return lastReportOf(msgs, a), nil
}

// lastReportOf is lastReport over the run's messages already read.
func lastReportOf(msgs []*v1.Message, a *v1.Agent) *v1.Message {
	var report *v1.Message
	for _, m := range msgs {
		if foreignMsg(m) {
			continue // another run's message resets nothing of this agent's reports
		}
		switch {
		case m.ToId == a.Id && (m.Type == v1.MessageType_MESSAGE_TYPE_TASK || m.Type == v1.MessageType_MESSAGE_TYPE_ANSWER):
			report = nil
		case m.From.GetId() == a.Id && m.ToId == a.ParentId && isReport(m.Type):
			report = m
		}
	}
	return report
}

// plannerOwesItsPlan reports whether the agent is a planner at work on its plan: in its plan phase, with no report
// (plan, question, done or failed) since its last task or answer, and either starting, in a turn (WORKING) or held at a
// prompt (NEEDS_INPUT: a permission dialog is part of the turn), or idle
// with that task still unread (it has not seen it yet). A task sent to it now is an addition to the plan it is
// making. One that finds it idle with its task read and no plan (its turn ended: a silent stop), or after its
// plan, is not: that is the parent's own choice to skip the plan.
func plannerOwesItsPlan(r store.Reader, a *v1.Agent) (bool, error) {
	if a.Phase != v1.AgentPhase_AGENT_PHASE_PLANNING {
		return false, nil
	}
	switch a.State {
	case v1.AgentState_AGENT_STATE_STARTING, v1.AgentState_AGENT_STATE_WORKING, v1.AgentState_AGENT_STATE_NEEDS_INPUT,
		v1.AgentState_AGENT_STATE_IDLE:
	default:
		return false, nil
	}
	report, err := lastReport(r, a)
	if err != nil || report != nil {
		return false, err
	}
	if a.State != v1.AgentState_AGENT_STATE_IDLE {
		return true, nil
	}
	unread, err := r.Inbox(a.Id, false)
	if err != nil {
		return false, err
	}
	for _, m := range unread {
		if !foreignMsg(m) && (m.Type == v1.MessageType_MESSAGE_TYPE_TASK || m.Type == v1.MessageType_MESSAGE_TYPE_ANSWER) {
			return true, nil
		}
	}
	return false, nil
}

// additionNote is what a planner hears when a direct task reaches it mid-plan: the task is more work for its plan.
const additionNote = "The task you were just sent runs directly, but you are still planning: it is an addition to " +
	"your task, not a decision to skip the plan. Cover it in your plan and send the plan; editing stays off until your " +
	"parent approves it, and if the approval lands while you are still in your turn, end your turn to pick up edit rights."

// mayMove is who may approve, switch or resume an agent: a device, or the agent's parent.
func mayMove(actor *v1.Actor, a *v1.Agent, what string) error {
	if IsAgent(actor.Class) && a.ParentId != actor.Id {
		return denied("only %s's parent or a device may %s it", a.Name, what)
	}
	return nil
}

// switchTargetKind is the CLI a switch moves an agent to, and whether that is another CLI: the kind named, or
// the one a model id's prefix names (`opencode/…` on a non-OpenCode agent is OpenCode, the askKind precedent).
// `opencode-go/…` is also a Claude model id, so on an agent of another CLI it names no CLI and is refused:
// name --kind. A kind that contradicts the model's prefix is refused, as askKind refuses it.
func switchTargetKind(a *v1.Agent, m *v1.SwitchAgentRequest) (string, bool, error) {
	if m.Kind != "" {
		if _, err := askKind(m.Kind, m.Model); err != nil {
			return "", false, err
		}
		return m.Kind, m.Kind != a.Kind, nil
	}
	if m.Model != "" && a.Kind != opencode.Kind && (strings.HasPrefix(m.Model, "opencode/") || isLocalModel(m.Model) && !slices.Contains(localKinds, a.Kind)) {
		return opencode.Kind, true, nil
	}
	if strings.HasPrefix(m.Model, "opencode-go/") && a.Kind != opencode.Kind && a.Kind != "claude" {
		return "", false, invalid("--model %q is an OpenCode Go model id: name --kind opencode or claude, or give a model of %s's own", m.Model, a.Kind)
	}
	return a.Kind, false, nil
}

// switchKindRefusal refuses a cross-CLI switch of an agent that has no successor the daemon can start: a plain
// agent (the user's own conversation), a peer's agent, and the short-lived read-only roles (they start fresh
// anyway). A root is not refused: it moves by a new root in the same run (switchRoot). Same-CLI switching is
// unaffected for all of them.
func switchKindRefusal(a *v1.Agent) error {
	switch {
	case a.Plain:
		return failedPrecondition("%s is a plain agent (your own conversation): it cannot be switched to another CLI", a.Name)
	case a.Peer:
		return failedPrecondition("%s is a peer's agent: it cannot be switched to another CLI", a.Name)
	case a.Role != v1.AgentRole_AGENT_ROLE_WORKER && a.Role != v1.AgentRole_AGENT_ROLE_ROOT:
		return failedPrecondition("%s is a %s: only a worker or a run's lead can be switched to another CLI, as its successor takes its work over",
			a.Name, strings.ToLower(strings.TrimPrefix(a.Role.String(), "AGENT_ROLE_")))
	}
	return nil
}

// ── the actions ──

// ApproveAgent approves an agent's plan: the answer is stored, the agent executes, and it is reopened on its
// execution tier without the planning deny list.
func (d *Daemon) ApproveAgent(ctx context.Context, req *connect.Request[v1.ApproveAgentRequest]) (*connect.Response[v1.ApproveAgentResponse], error) {
	m := req.Msg
	if m.KeepModel && (m.Tier != "" || m.Model != "" || m.Profile != "") {
		return nil, invalid("keep_model executes on the planning model: give no tier, model or profile with it")
	}
	if m.Profile != "" && (m.Tier != "" || m.Model != "") {
		return nil, invalid("give a tier, a model or a profile, not more than one: the profile sets its tier")
	}
	if m.Effort != "" && !validEffort(m.Effort) {
		return nil, invalid("effort %q: one of %s", m.Effort, strings.Join(settings.Efforts, ", "))
	}
	if err := checkReviewBy(m.Reviews); err != nil {
		return nil, err
	}
	if err := checkReviewRiskValue(m.Risk); err != nil {
		return nil, err
	}
	out := &v1.ApproveAgentResponse{}
	actor := auth.ActorFrom(ctx)
	// An agent approving onto a CLI or model it names by hand (a hand-over, or a named execution model) says
	// why; --keep-model and a --tier need none. The context is then marked, so the executor this approval
	// hands over to is not refused as a fresh hand pick, and the pick is recorded on it.
	approvePicked := m.Kind != "" || m.Model != ""
	if err := handPickWhy(ctx, actor, "approve --kind/--model", m.Why, approvePicked); err != nil {
		return nil, err
	}
	ctx = withDaemonPick(ctx)
	if approvePicked {
		ctx = withPinCarry(ctx, m.Why, actorName(actor))
	}
	// `--security` at approve is a root's or the user's extra force on top of the diff class,
	// stored on the worker when securityForcedBy(actor); a worker's own marking is ignored below
	// (recorded as a decision on the run); neither is refused.
	if a, err := d.FindAgent(d.store.Read(ctx), actor, m.Agent); err == nil && a.RemoteId != "" {
		if err := mayMove(actor, a, "approve"); err != nil {
			return nil, err
		}
		if m.Kind != "" && m.Kind != a.Kind {
			// A handover makes a new agent on the host; this run has no mirror of it, so the old mirror would
			// stand in for an executor it does not track.
			return nil, failedPrecondition("%s runs on another host: its kind cannot be changed by an approval", a.Name)
		}
		if err := checkReviewRisk(m.Reviews, orDefault(m.Risk, a.ReviewRisk)); err != nil {
			return nil, err
		}
		if !securityForcedBy(actor) {
			m.Security = false // a worker's marking never reaches the worker's host as a force
		}
		return d.approveRemote(ctx, a, m)
	}
	// What kind of work the build is, decided once, from the plan as it is now: the CLI, the model and what the
	// builder is given all follow it.
	work := &buildWork{}
	if a, err := d.FindAgent(d.store.Read(ctx), actor, m.Agent); err == nil && a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING {
		work = d.workOf(ctx, d.store.Read(ctx), a, m.Ui)
		ctx = withWork(ctx, work)
	}
	if m.Kind != "" {
		r := d.store.Read(ctx)
		a, err := d.FindAgent(r, actor, m.Agent)
		if err != nil {
			return nil, err
		}
		if err := mayMove(actor, a, "approve"); err != nil {
			return nil, err
		}
		if a.Kind != m.Kind {
			if d.holdsPrivate(d.store.Read(ctx), a) {
				ctx = context.WithValue(ctx, paidOnlyCtxKey{}, true)
			}
			return d.handOver(ctx, actor, a, m)
		}
	}
	// Nothing named: the build ranking says where the plan is executed, which may be another CLI.
	picked := ""
	if m.Kind == "" && m.Model == "" && m.Profile == "" && !m.KeepModel {
		r := d.store.Read(ctx)
		if a, err := d.FindAgent(r, actor, m.Agent); err == nil && mayMove(actor, a, "approve") == nil {
			// A plan already handed over is not built twice by an approval that names nothing.
			if a.ExecutorId != "" && a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING {
				if ex, err := r.GetAgent(a.ExecutorId); err == nil && !stopped(ex) {
					return nil, failedPrecondition("%s already handed its plan to %s, which is still running: let it finish or retire it, or approve %s itself with --keep-model",
						a.Name, ex.Name, a.Name)
				}
			}
			kind, tier, why, pickErr := d.execPick(ctx, a, m)
			if pickErr != nil {
				var pw *patientWaitErr
				if errors.As(pickErr, &pw) {
					d.patientRemind(a.RunId, pw.rem)
				}
				return nil, pickErr
			}
			picked = why
			if kind != "" && kind != a.Kind {
				m.Kind, m.Tier = kind, tier
				if d.holdsPrivate(d.store.Read(ctx), a) {
					ctx = context.WithValue(ctx, paidOnlyCtxKey{}, true)
				}
				res, err := d.handOver(ctx, actor, a, m)
				if err != nil {
					return nil, err
				}
				e := res.Msg.Executor
				res.Msg.Note = withNote(executesNote(e.Kind, e.Model, e.Effort, why), res.Msg.Note)
				return res, nil
			}
		}
	}
	{
		r := d.store.Read(ctx)
		if a, err := d.FindAgent(r, actor, m.Agent); err == nil {
			d.warmUsage(ctx, r, a.Kind, a.Account, agyResolveKey{model: m.Model, effort: m.Effort})
			d.warmOpenCodeModels(ctx, a.Kind)
		}
	}
	d.learnSession(ctx, actor, m.Agent, func(a *v1.Agent) bool { return mayMove(actor, a, "approve") == nil && !stopped(a) })
	woken := "" // the idle-retired planner this approval launches: its place in the host's cap is held until the write is stored
	if a, err := d.FindAgent(d.store.Read(ctx), actor, m.Agent); err == nil && stopped(a) && d.retiredAwaitingPlan(d.store.Read(ctx), a) {
		// Its worktree comes back first, as a resume's does (an archive may have removed it); the write runs under its lock.
		done, err := d.prepareWake(ctx, a)
		if err != nil {
			return nil, err
		}
		defer func() { done(woken == "") }() // a worktree made for an approval that woke nothing goes again
	}
	_, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceApproveAgentProcedure, out, func(tx *store.Tx) error {
		woken = ""
		a, err := d.FindAgent(tx.Reader, tx.Actor, m.Agent)
		if err != nil {
			return err
		}
		if err := mayMove(tx.Actor, a, "approve"); err != nil {
			return err
		}
		// A planner the idle pass retired while its plan waited comes back with the approval, on the execution model
		// (`retireIdle`); one stopped any other way stays stopped: approving must not undo a stop.
		wakes := stopped(a) && d.retiredAwaitingPlan(tx.Reader, a)
		if stopped(a) && !wakes {
			return failedPrecondition("%s has stopped: resume it, then approve its plan", a.Name)
		}
		report, err := lastReport(tx.Reader, a)
		if err != nil {
			return err
		}
		// A planner with no plan yet (none since its last task or answer) can still be approved: that is the
		// parent skipping its plan, and the answer says so. An agent with no plan phase has nothing to skip.
		skipped := report == nil && a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING
		switch {
		case skipped:
		case report == nil:
			return failedPrecondition("%s has sent no plan since its last task or answer: nothing to approve", a.Name)
		case report.Type != v1.MessageType_MESSAGE_TYPE_PLAN:
			return failedPrecondition("%s's newest report since its last task or answer is a %s, not a plan",
				a.Name, strings.ToLower(strings.TrimPrefix(report.Type.String(), "MESSAGE_TYPE_")))
		}
		model, effort, _ := target(a)
		executes := a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING
		execTier, execProfile := a.ExecTier, a.ExecProfile
		execJob := "" // the execution job (`models.efforts`) approve moves the agent to
		switch {
		case !executes && (m.Tier != "" || m.Model != "" || m.Effort != "" || m.Profile != "" || m.KeepModel):
			return failedPrecondition("%s has no plan phase (it started on a named model or effort, which covers the "+
				"whole task): approve it without a tier, model or effort, or switch it", a.Name)
		case !executes:
		case m.KeepModel:
			// Executes on what it planned on; only the deny list goes, which still takes a reopen.
			if m.Effort != "" {
				effort, _ = d.fitEffort(ctx, tx.Reader, a.Kind, model, m.Effort)
			}
			if err := d.checkKept(tx.Reader, a, model); err != nil {
				return err
			}
			execTier, execProfile = a.Tier, a.Profile
			execJob = effortJobOf("worker", false, a.Tier, work.isUI(), "")
		default:
			tier, prof := m.Tier, ""
			var profRow profileRow
			if m.Profile != "" {
				row, err := d.pickProfile(tx.Reader, a.Kind, m.Profile)
				if err != nil {
					return err
				}
				profRow, tier, prof = row, row.Tier, profileRef(row)
			} else if m.Tier == "" && m.Model == "" {
				// No request names one: a preset execution profile wins over a preset execution tier.
				if a.ExecProfile != "" {
					row, err := d.pickProfile(tx.Reader, a.Kind, a.ExecProfile)
					if err != nil {
						return err
					}
					profRow, tier, prof = row, row.Tier, profileRef(row)
				} else {
					tier = a.ExecTier
				}
			}
			if tier == "" && m.Model == "" && prof == "" {
				return invalid("name %s's execution tier (read its plan first), or a model", a.Name)
			}
			if m.Profile != "" || prof != "" {
				if err := d.addProfileTools(ctx, tx, a, profRow); err != nil {
					return err
				}
			}
			// A tier picked with no effort executes at its own execution effort (Opus after a plan at medium): a
			// fallback, not a named effort, so the model's entry for the execution job sits above it.
			execJob = effortJobOf("worker", false, tier, work.isUI(), "")
			fallback := ""
			if m.Effort == "" && m.Model == "" {
				if fallback, err = d.execEffort(tx.Reader, a.Kind, routeKey(tier, prof)); err != nil {
					return err
				}
			}
			if model, effort, err = d.pickForJob(tx.Reader, a, routeKey(tier, prof), m.Model, m.Effort, fallback, a.Name+"'s execution", execJob); err != nil {
				return err
			}
			execTier, execProfile = tier, prof
			if m.Model != "" {
				execTier, execProfile = "", "" // a named model has no chain to walk
			}
		}
		deny := adapter.ReadOnly(a.Role) // the planning reason goes; a read-only role keeps its list
		cm, ce, cd := target(a)
		// A planner whose CLI's plan mode is set at its launch (Claude's own plan mode, always, since it can be entered by
		// the worker itself; opencode's plan agent and agy's `--mode plan` when `plan_mode.<kind>` is on) goes on in a
		// relaunch: only a new process leaves that mode for sure. A CLI whose planning is only the deny list (codex,
		// cursor) is covered by the deny change above.
		launchPlanned := executes && a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING && a.Role == v1.AgentRole_AGENT_ROLE_WORKER && !a.Plain &&
			(a.Kind == claude.Kind || d.planModeFor(tx.Reader, a.Kind))
		reopen := wakes || launchPlanned || model != cm || effort != ce || deny != cd
		if reopen && a.SessionId == "" {
			return failedPrecondition("%s's conversation id is not known yet, so it can't be reopened on its "+
				"execution model: approve it again once it has started", a.Name)
		}
		if wakes {
			if err := d.mayWake(tx, a, "waking"); err != nil {
				return err
			}
			woken = a.Id
		}
		if err := d.reserveCheck(tx.Reader, a.RunId, a.Kind, a.Account, model, effort, "approving "+a.Name, isReviewer(a)); err != nil {
			return err
		}
		if reopen {
			if err := d.mayStart(tx.Reader, a, "waking"); err != nil {
				return err
			}
			if err := d.localSlotError(tx.Reader, a.RunId, a.Repo, a.Kind, model, a.Id, a.Name, d.agentPatient(tx.Reader, a), true, true); err != nil {
				return err
			}
		}
		body := "approved"
		if skipped {
			body += ": you had not sent a plan, so your plan phase is skipped. Make the change, verify it, open the PR and report `done`."
		}
		if extra := strings.TrimSpace(m.Body); extra != "" {
			body += "\n\n" + extra
		}
		if executes {
			a.Ui, a.UiBy = work.ui, work.by
			had := len(a.AddedTools) + len(a.Mcp)
			if told := d.giveWork(ctx, tx.Reader, a, work); told != "" {
				body += "\n\n" + told
			}
			// What it was given loads at a launch, which a CLI with no plan mode of its own may not need otherwise.
			reopen = reopen || a.SessionId != "" && len(a.AddedTools)+len(a.Mcp) != had
		}
		if out.Message, err = storeMessage(tx, a, v1.MessageType_MESSAGE_TYPE_ANSWER, body); err != nil {
			return err
		}
		pinNote := ""
		if executes {
			// A planner spawned on a named model (no tier behind it) carries that pick into approval: say so in
			// the answer, so approving it --keep-model does not silently keep the spawn-time model, and record
			// the execution pick the same way: a named model pins it, a tier or the ranking clears the pin.
			if a.Tier == "" && a.Profile == "" && a.Model != "" {
				outcome := "execution was picked at approval"
				switch {
				case m.KeepModel:
					outcome = "kept on that model for execution (--keep-model)"
				case m.Model != "":
					outcome = "execution is on the model named at approval"
				}
				pinNote = fmt.Sprintf("%s planned on a model named at spawn (%s), not a tier pick: %s", a.Name, pinLabel(tx.Reader, a), outcome)
			}
			switch {
			case m.KeepModel:
			case m.Model != "":
				a.PinWhy, a.PinBy = m.Why, actorName(tx.Actor)
			default:
				a.PinWhy, a.PinBy = "", ""
			}
			a.ExecTier, a.ExecProfile = execTier, execProfile
			if execJob != "" {
				a.Job = execJob // approval rewrites the job: planning is over
			}
			if err := setPhase(tx, a, v1.AgentPhase_AGENT_PHASE_EXECUTING, "plan approved"); err != nil {
				return err
			}
		}
		if reopen {
			if out.Reopen, err = requestReopen(tx, a, model, effort, deny, "plan approved", m.Why); err != nil {
				return err
			}
			if err := d.requestApproveCompaction(tx, a, model, skipped); err != nil {
				return err
			}
		}
		if err := checkReviewRisk(m.Reviews, orDefault(m.Risk, a.ReviewRisk)); err != nil {
			return err
		}
		if m.Reviews != "" {
			a.ReviewBy = m.Reviews
		}
		if strings.TrimSpace(m.Risk) != "" {
			a.ReviewRisk = strings.TrimSpace(m.Risk)
		}
		if m.Security && securityForcedBy(actor) {
			a.Security = true
		} else if m.Security {
			// The ignore is recorded as a decision on the run.
			if _, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id, Payload: &v1.Event_DecisionRecorded{DecisionRecorded: &v1.DecisionRecorded{Decision: &v1.RunDecision{By: tx.Actor, Text: "--security is ignored from a worker: the daemon classes each PR head from its diff, and only a root or the user can force a security review at approve"}}}}); err != nil {
				return err
			}
		}
		out.Agent = a
		if picked != "" && executes {
			out.Note = executesNote(a.Kind, model, effort, picked)
		}
		if executes {
			out.Note = withNote(out.Note, work.note(a.Name))
		} else if m.Ui != nil {
			out.Note = withNote(out.Note, "--ui changed nothing: "+a.Name+" builds already; `mesh switch "+a.Name+" --ui` moves it")
		}
		if pinNote != "" {
			if out.Note != "" {
				out.Note += "; "
			}
			out.Note += pinNote
		}
		return tx.PutAgent(a)
	})
	if err != nil {
		if woken != "" {
			d.rt.guard.release(woken) // the write failed after the guard passed: nothing was requested
			woken = ""                // so the worktree made for it goes again
		}
		return nil, err
	}
	d.deliverSoon(out.Agent.Id)
	out.Agent = d.view(out.Agent)
	return connect.NewResponse(out), nil
}

// SwitchAgent moves an agent to another tier, model or effort, or to the next model of its chain, in its own
// conversation. A move to another CLI (--kind, or a model whose prefix names one) hands the work to a linked
// successor there instead: a planning agent's plan goes as an approve hand-over does, an executing worker's
// committed work is its successor's base and it is retired, and a run's root gets a new root in the same run
// (switchRoot). The response says whether the prompt cache was lost.
func (d *Daemon) SwitchAgent(ctx context.Context, req *connect.Request[v1.SwitchAgentRequest]) (*connect.Response[v1.SwitchAgentResponse], error) {
	m := req.Msg
	picks := 0
	for _, set := range []bool{m.Tier != "", m.Model != "", m.Next, m.Profile != ""} {
		if set {
			picks++
		}
	}
	if picks > 1 {
		return nil, invalid("give one of a tier, a model, a profile or next")
	}
	if ctx.Value(daemonPickCtxKey{}) == nil {
		d.retryNamed(m.Model)
	}
	if m.Kind != "" && (m.Profile != "" || m.Next || m.Launch != nil) {
		return nil, invalid("a --kind switch takes a tier, a model or an effort, not a profile, next or launch arguments")
	}
	if m.Chain && (m.Ui != nil || picks > 0 || m.Kind != "" || m.Effort != "" || m.Account != "" || m.Launch != nil) {
		return nil, invalid("--chain takes no tier, model, effort, account, kind, profile, next or launch arguments: it puts a run's root onto `leads.chain` as picked")
	}
	if m.Now && (m.Chain || m.Launch != nil || m.Account != "" || m.Profile != "") {
		return nil, invalid("--now moves the agent to another model, effort or CLI: it takes no --chain, profile, account or launch arguments")
	}
	if m.RunId != "" && !m.Chain {
		return nil, invalid("--run-id goes with --chain only: it names the run whose root to put on `leads.chain`")
	}
	if m.Fresh {
		if picks > 0 || m.Kind != "" || m.Effort != "" || m.Account != "" || m.Launch != nil || m.Chain || m.Now || m.Ui != nil || m.RunId != "" {
			return nil, invalid("--fresh goes alone, with --why: the work moves to a new conversation on the same CLI and model")
		}
		return d.switchFresh(ctx, m)
	}
	if picks == 0 && m.Effort == "" && m.Launch == nil && m.Kind == "" && m.Account == "" && !m.Chain && m.Ui == nil {
		return nil, invalid("give a tier, a model, an effort, an account, launch arguments, a kind, --ui, or next (the next model of its chain)")
	}
	if m.Effort != "" && !validEffort(m.Effort) {
		return nil, invalid("effort %q: one of %s", m.Effort, strings.Join(settings.Efforts, ", "))
	}
	out := &v1.SwitchAgentResponse{}
	actor := auth.ActorFrom(ctx)
	// An agent moving a worker onto a CLI or model it names by hand says why; a tier, effort, profile or
	// next move (routing's picks) needs none. The context is then marked, so a successor this switch starts
	// on another CLI is not refused as a fresh hand pick, and the pick is recorded on it.
	switchPicked := m.Model != "" || m.Kind != ""
	if err := handPickWhy(ctx, actor, "switch --kind/--model", m.Why, switchPicked); err != nil {
		return nil, err
	}
	ctx = withDaemonPick(ctx)
	if switchPicked {
		ctx = withPinCarry(ctx, m.Why, actorName(actor))
	}
	if m.Chain {
		r := d.store.Read(ctx)
		var a *v1.Agent
		var err error
		if m.RunId != "" {
			// Naming another run is the cross-run `--chain` case: only a run's root (or a device, which
			// mayMove already allows) may look outside its own run, and only to put that run's root on
			// the chain (switchRootToChain refuses anything else).
			if IsAgent(actor.Class) && actor.Class != v1.ActorClass_ACTOR_CLASS_ROOT {
				return nil, denied("only a run's root or a device may put another run's lead onto the chain")
			}
			a, err = d.FindAgentInRun(r, m.Agent, m.RunId)
		} else {
			ref := m.Agent
			if ref == "" && IsAgent(actor.Class) {
				ref = actor.Id // `mesh switch --chain` with no agent: the caller itself (case 1)
			}
			a, err = d.FindAgent(r, actor, ref)
		}
		if err != nil {
			return nil, err
		}
		return d.switchRootToChain(ctx, actor, a, m)
	}
	{
		r := d.store.Read(ctx)
		if a, err := d.FindAgent(r, actor, m.Agent); err == nil {
			target, cross, terr := switchTargetKind(a, m)
			if terr != nil {
				return nil, terr
			}
			if cross && m.Launch != nil {
				return nil, invalid("a switch to another CLI takes no launch arguments: they are %s flags and do not carry to %s (the successor starts with its own)", a.Kind, target)
			}
			if m.Ui != nil && a.Role != v1.AgentRole_AGENT_ROLE_WORKER {
				return nil, invalid("%s is not a worker: --ui says what kind of work a worker's build is", a.Name)
			}
			if !cross && m.Kind != "" && m.Tier == "" && m.Model == "" && m.Effort == "" && m.Ui == nil {
				return nil, invalid("%s is already on %s: give a tier, a model or an effort with --kind %s", a.Name, a.Kind, m.Kind)
			}
			if a.RemoteId != "" {
				if err := mayMove(actor, a, "switch"); err != nil {
					return nil, err
				}
				if cross {
					// A cross-CLI move makes a new agent on the host; this run has no mirror of it, so the old
					// mirror would stand in for a successor it does not track (the approve precedent).
					return nil, failedPrecondition("%s runs on another host: it cannot be switched to another CLI from here; switch it in its host's own run instead", a.Name)
				}
				return d.switchRemote(ctx, a, m)
			}
			if cross {
				if err := mayMove(actor, a, "switch"); err != nil {
					return nil, err
				}
				if err := switchKindRefusal(a); err != nil {
					return nil, err
				}
				if m.Ui != nil {
					w := builtWork(r, a)
					w.ui, w.by = m.Ui, uiNamed
					if a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING {
						w = d.workOf(ctx, r, a, m.Ui) // with what its plan needs
					}
					ctx = withWork(ctx, w)
				}
				if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
					// A root has no branch or worker task to hand over: a new root in the same run takes the lead
					// and rebuilds its picture (switchRoot).
					if m.Now {
						return nil, invalid("--now does not apply to a run's lead: its own hand-over (`mesh switch %s --kind %s`) starts a new lead", a.Name, target)
					}
					return d.switchRoot(ctx, actor, a, target, m)
				}
				noted := func(res *connect.Response[v1.SwitchAgentResponse], err error) (*connect.Response[v1.SwitchAgentResponse], error) {
					if err == nil && m.Ui != nil {
						res.Msg.Note = workFrom(ctx).note(res.Msg.Executor.GetName())
					}
					return res, err
				}
				if err := d.mayMoveOn(ctx, actor, a); err != nil {
					return nil, err
				}
				if m.Now {
					return noted(d.switchNow(ctx, actor, a, target, m))
				}
				if a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING {
					// A planning agent with a plan is handed over exactly as an approve is (it stays read-only
					// and answers the executor); handOver refuses one with no plan.
					res, err := d.handOver(ctx, actor, a, &v1.ApproveAgentRequest{
						Meta: m.Meta, Agent: m.Agent, Kind: target, Tier: m.Tier, Model: m.Model,
						Effort: m.Effort, Reviews: a.ReviewBy, Security: a.Security, Why: m.Why,
					})
					if err != nil {
						return nil, err
					}
					return connect.NewResponse(&v1.SwitchAgentResponse{
						Agent: res.Msg.Agent, Message: res.Msg.Message, Executor: res.Msg.Executor, CacheLost: true, Note: res.Msg.Note,
					}), nil
				}
				return noted(d.switchExecuting(ctx, actor, a, target, m))
			}
			d.warmUsage(ctx, r, a.Kind, a.Account, agyResolveKey{model: m.Model, effort: m.Effort})
			d.warmOpenCodeModels(ctx, a.Kind)
		}
	}
	d.learnSession(ctx, actor, m.Agent, func(a *v1.Agent) bool { return mayMove(actor, a, "switch") == nil && !stopped(a) })
	var work *buildWork // what `--ui` says
	_, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceSwitchAgentProcedure, out, func(tx *store.Tx) error {
		a, err := d.FindAgent(tx.Reader, tx.Actor, m.Agent)
		if err != nil {
			return err
		}
		if err := mayMove(tx.Actor, a, "switch"); err != nil {
			return err
		}
		if stopped(a) {
			return failedPrecondition("%s has stopped: resume it (with a tier or model) instead", a.Name)
		}
		if a.SessionId == "" {
			return failedPrecondition("%s's conversation id is not known yet, so it can't be reopened", a.Name)
		}
		was, wasEffort, deny := target(a)
		wasAccount := a.Account
		account := a.Account
		swMode, _ := d.modeFor(tx.Reader, a.RunId, a.Repo)
		model, effort := was, wasEffort
		executing := a.Phase == v1.AgentPhase_AGENT_PHASE_EXECUTING
		if m.Account != "" {
			// A named added account pins the agent to it: a pinned agent is never walked off it at a limit. Naming
			// `default` moves it back to the user's own login, unpinned, so the pick may pass it at a limit again.
			if account, err = d.resolveAccount(tx.Reader, a.Kind, m.Account); err != nil {
				return err
			}
			a.AccountPinned = account != ""
		}
		// A pinned account stays the only one a pick is made on.
		pin := ""
		if a.AccountPinned {
			pin = account
		}
		// A named account in the request is the user's choice; otherwise a staying CLI keeps an unpinned agent's
		// own account when the switch picks a new model (`--next` keeps it in nextFreeJob). Naming `default` on a
		// staying CLI keeps the pick on the default account, never landing on one the user did not name.
		pickPin := pin
		if m.Account == "" {
			if s := d.stayPin(tx.Reader, a, a.Kind); s != "" {
				pickPin = s
			}
		} else if account == "" && d.accountStays(tx.Reader, a.Kind) {
			pickPin = accountDefaultName
		}
		wasProfile := a.Profile
		if executing {
			wasProfile = a.ExecProfile
		}
		phaseTier := phaseRoute(a)
		toolsChanged, workTold := false, ""
		if m.Ui != nil {
			work = &buildWork{ui: m.Ui, by: uiNamed}
			a.Ui, a.UiBy = m.Ui, uiNamed
			if a.Phase != v1.AgentPhase_AGENT_PHASE_PLANNING {
				a.Job = buildJob(a, orDefault(a.ExecTier, a.Tier))
			}
			had := len(a.AddedTools)
			workTold = d.giveWork(ctx, tx.Reader, a, work)
			toolsChanged = len(a.AddedTools) != had
		}
		switch {
		case m.Tier != "":
			revFb := ""
			if isReviewer(a) && m.Effort == "" {
				if revFb, err = d.reviewEffort(tx.Reader, a.Kind, m.Tier, false); err != nil {
					return err
				}
			}
			a.Job = switchJob(a, m.Tier)
			if model, effort, account, err = d.pickForJobOn(tx.Reader, a, m.Tier, "", m.Effort, revFb, a.Name, a.Job, pickPin); err != nil {
				return err
			}
			if executing {
				a.ExecTier, a.ExecProfile = m.Tier, ""
			} else {
				a.Tier, a.Profile = m.Tier, ""
			}
		case m.Profile != "":
			row, err := d.pickProfile(tx.Reader, a.Kind, m.Profile)
			if err != nil {
				return err
			}
			key := routeKey(row.Tier, profileRef(row))
			if err := d.addProfileTools(ctx, tx, a, row); err != nil {
				return err
			}
			revFb := ""
			if isReviewer(a) && m.Effort == "" {
				if revFb, err = d.reviewEffort(tx.Reader, a.Kind, key, false); err != nil {
					return err
				}
			}
			a.Job = switchJob(a, row.Tier)
			if model, effort, account, err = d.pickForJobOn(tx.Reader, a, key, "", m.Effort, revFb, a.Name, a.Job, pickPin); err != nil {
				return err
			}
			if executing {
				a.ExecTier, a.ExecProfile = row.Tier, profileRef(row)
			} else {
				a.Tier, a.Profile = row.Tier, profileRef(row)
			}
		case m.Model != "":
			model = m.Model
			if !d.goAllowed(tx.Reader, model) {
				return d.goRefusal(model)
			}
			// A repo set against free models (freemodels.go) is moved onto none, named or by the `free` family.
			if off := d.freeOffAgent(tx.Reader, a); off != "" {
				if err := d.checkNotFree(a.Repo, off, model); err != nil {
					return err
				}
			}
			if model != opencode.FreeFamily {
				if err := d.checkAvoidExplicit(tx.Reader, a.Kind, model); err != nil {
					return err
				}
			}
			if a.Kind == opencode.Kind && model == opencode.FreeFamily {
				if m.Effort != "" {
					effort = m.Effort
				} else if effort == "" {
					effort = namedEffort
				}
				expanded := d.expandChain(a.Kind, []string{model})
				expanded, skipped := d.filterChain(tx.Reader, a.Kind, expanded)
				if len(expanded) == 0 {
					return invalid("no free model passes `models.avoid`/`models.training`: %s", strings.Join(skipped, "; "))
				}
				next := d.firstFreeJob(tx.Reader, a.Kind, effort, expanded, isReviewer(a), a.Job, pickPin)
				if next.Model == "" {
					return failedPrecondition("%s", d.openCodeNoFreeError())
				}
				model, account = next.Model, next.Account
				if m.Effort != "" {
					effort, _ = d.jobEffort(ctx, tx.Reader, a.Kind, model, a.Job, m.Effort, "", swMode)
				} else {
					effort = d.effortForAgent(ctx, tx.Reader, a, a.Kind, model, effort, swMode)
				}
			} else if m.Effort != "" {
				effort = m.Effort
			} else if own := d.rt.adapters.ModelEffort(ctx, a.Kind, model); own != "" {
				effort = own // an exact id names its effort: the old one would move it to another model
			} else {
				// The old model's effort would move onto this one: derive this model's for the agent's job.
				effort = d.effortForAgent(ctx, tx.Reader, a, a.Kind, model, effort, swMode)
			}
			// A named model has no chain: `next` from it would go back to the tier's first model.
			if executing {
				a.ExecTier, a.ExecProfile = "", ""
			} else {
				a.Tier, a.Profile = "", ""
			}
		case m.Next:
			if phaseTier == "" {
				return failedPrecondition("%s runs on a named model, with no chain to walk: switch it to a tier or a model", a.Name)
			}
			chain, _, err := d.agentTierChain(tx.Reader, a, phaseTier)
			if err != nil {
				return err
			}
			chain = d.expandChain(a.Kind, chain)
			chain, skipped := d.filterChain(tx.Reader, a.Kind, chain)
			chain = d.keepLed(tx.Reader, a, chain)
			if len(skipped) > 0 && len(chain) == 0 {
				return failedPrecondition("every model of the %s chain is refused by `models.avoid`/`models.training`: %s", phaseTier, strings.Join(skipped, "; "))
			}
			if len(chain) == 0 {
				return failedPrecondition("%s", d.openCodeNoFreeError())
			}
			// A repo set against free models (freemodels.go) walks only the paid part of the chain.
			if off := d.freeOffAgent(tx.Reader, a); off != "" {
				if chain, err = d.dropFree(a.Repo, off, chain); err != nil {
					return err
				}
			}
			if m.Effort != "" {
				effort = m.Effort
			}
			i := index(chain, was)
			switch {
			case i < 0:
				if a.Kind == opencode.Kind {
					// OpenCode's expanded `free` chain can change while running: take the first unheld model,
					// or refuse with the soonest reset when every model in the chain is held.
					next := d.nextFreeJob(tx.Reader, a.Kind, effort, chain, -1, isReviewer(a), a.Job, wasAccount, pin)
					model = next.Model
					if model != "" {
						account = next.Account
					}
					if model == "" {
						if soonest := d.soonestHold(tx.Reader, a.Kind, chain, pin); !soonest.IsZero() {
							return failedPrecondition("every model of the %s %s chain (%s) is held; soonest reset at %s",
								a.Kind, phaseTier, strings.Join(chain, ", "), soonest.UTC().Format(time.RFC3339))
						}
						return failedPrecondition("no model of the %s %s chain (%s) may run (held, or an OpenCode Go model not in `opencode.go_models`); nothing to move %s to",
							a.Kind, phaseTier, strings.Join(chain, ", "), a.Name)
					}
				} else {
					model = chain[0] // the chain changed since it started: its first model
				}
			case i+1 < len(chain):
				// Never back to one before: they were tried. The first with quota left, else the next one
				// (OpenCode refuses instead of reopening onto a held model).
				next := d.nextFreeJob(tx.Reader, a.Kind, effort, chain, i, isReviewer(a), a.Job, wasAccount, pin)
				model = next.Model
				if model != "" {
					account = next.Account
				}
				if model == "" {
					if a.Kind == opencode.Kind {
						if soonest := d.soonestHold(tx.Reader, a.Kind, chain[i+1:], pin); !soonest.IsZero() {
							return failedPrecondition("every remaining model of the %s %s chain (%s) is held; soonest reset at %s",
								a.Kind, phaseTier, strings.Join(chain[i+1:], ", "), soonest.UTC().Format(time.RFC3339))
						}
						// Never fall back onto chain[i+1]: it may be a Go model the host refuses to run.
						return failedPrecondition("no model of the %s %s chain (%s) may run (held, or an OpenCode Go model not in `opencode.go_models`); nothing to move %s to",
							a.Kind, phaseTier, strings.Join(chain[i+1:], ", "), a.Name)
					}
					model = chain[i+1]
				}
			default:
				return failedPrecondition("%s is the last model of the %s %s chain (%s): nothing to move %s to",
					was, a.Kind, phaseTier, strings.Join(chain, ", "), a.Name)
			}
		case m.Ui != nil && m.Effort == "" && m.Launch == nil && m.Account == "":
			// The mark alone: a build picks again on the tier it is on. A planner's applies at its approval, and a
			// named model stays.
			if a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING || phaseTier == "" {
				break
			}
			if model, effort, account, err = d.pickForJobOn(tx.Reader, a, phaseTier, "", "", "", a.Name, a.Job, pickPin); err != nil {
				return err
			}
		default:
			if m.Effort != "" || m.Launch == nil {
				effort = m.Effort
			} // else: launch arguments alone keep the model and its effort
			// The same model, so a free one its repo now refuses stays refused.
			if err := d.checkKept(tx.Reader, a, model); err != nil {
				return err
			}
		}
		if err := d.ledRefusal(tx.Reader, a, model); err != nil {
			return err
		}
		if model != was && d.recordingRun(tx.Reader, a.RunId) && d.recordingTrainsModel(tx.Reader, a.Kind, model) {
			return failedPrecondition("%s", recordingTrainsWhy(model))
		}
		// No level the new model would silently drop is sent, whichever path above set the effort
		// (a named effort on a switch or `next` reaches here unfitted; the fitted paths are no-ops).
		effort, _ = d.fitEffort(ctx, tx.Reader, a.Kind, model, effort)
		// `next` carries no effort of its own: the new model's effort for this job, never the old model's.
		if m.Next && m.Effort == "" {
			effort = d.effortForAgent(ctx, tx.Reader, a, a.Kind, model, effort, swMode)
		}
		nowProfile := a.Profile
		if executing {
			nowProfile = a.ExecProfile
		}
		launchChanged := false
		if m.Launch != nil {
			if err := d.checkLaunch(a.Kind, m.Launch.Args); err != nil {
				return err
			}
			next := d.keepGroupDirs(a, m.Launch.Args)
			launchChanged = !slices.Equal(a.LaunchArgs, next)
			a.LaunchArgs = next
		}
		if workTold != "" {
			if _, err := tellTx(tx, a, workTold); err != nil {
				return err
			}
		}
		if model == was && effort == wasEffort && account == wasAccount && nowProfile == wasProfile && !launchChanged && !toolsChanged {
			if m.Ui != nil && (!m.Now || a.PendingReopen == nil) {
				out.Agent = a // it runs on what the work asks for already: only the mark changes
				return tx.PutAgent(a)
			}
			if m.Launch != nil {
				return failedPrecondition("%s already starts with these launch arguments", a.Name)
			}
			// The same move may already be queued behind a running turn: `--now` is the one reopen that cuts
			// one short, so it re-requests the queued move with that why instead of being refused ("already
			// runs on X" is about the stored model, which the first switch already changed).
			if m.Now && a.PendingReopen != nil && a.PendingReopen.Model == model && a.PendingReopen.Effort == effort {
				if out.Reopen, err = requestReopen(tx, a, model, effort, deny, stuckWhy, m.Why); err != nil {
					return err
				}
				out.Agent = a
				return tx.PutAgent(a)
			}
			return failedPrecondition("%s already runs on %s at %s effort", a.Name, model, effort)
		}
		why := "moved"
		if m.Next {
			why = "quota"
		}
		if (launchChanged || toolsChanged) && model == was && effort == wasEffort {
			why = "launch"
		}
		if m.Now {
			why = stuckWhy // the one reopen that stops a turn in progress (reopen)
		}
		// The cache verdict, by the model-change rule: a new model re-reads the prefix cold even though the
		// conversation survives; the same model (an effort-only or launch-only switch) keeps it.
		out.CacheLost = model != was
		// The hand pick this switch made, recorded until a routing pick moves it: a named model pins it, a
		// tier, profile or next move (routing's picks) clears it, an effort-only move keeps it.
		switch {
		case m.Model != "":
			a.PinWhy, a.PinBy = m.Why, actorName(tx.Actor)
		case m.Tier != "" || m.Profile != "" || m.Next:
			a.PinWhy, a.PinBy = "", ""
		}
		a.Account = account
		// No info is stored for a switch in general: the switch is silent. The reopen moves the agent in its own
		// conversation and the run's events plus this call's response say where it went; a doorbell would force a
		// turn of its own for what needs no reply. A courier excepted: its new model needs its resume state
		// (prompt file, tab group, submitted chat) before it touches the page again.
		if isCourier(a) {
			if _, err := storeMessage(tx, a, v1.MessageType_MESSAGE_TYPE_INFO, d.courierResumeNote(tx.Reader, a)); err != nil {
				return err
			}
		}
		// Nothing would start its turn again: the user moved it off its limit so that it goes on.
		if a.State == v1.AgentState_AGENT_STATE_LIMITED && isUser(tx.Reader, tx.Actor) && !a.Plain && !isCourier(a) && (model != was || account != wasAccount) {
			if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
				err = storeTookOver(tx, a, was, model)
			} else {
				_, err = storeMessage(tx, a, v1.MessageType_MESSAGE_TYPE_INFO, movedOffLimit(was, model))
			}
			if err != nil {
				return err
			}
		}
		if (account != wasAccount || model != was || effort != wasEffort) && !d.loginOffers(a.Kind, account, model, orDefault(effort, namedEffort)) {
			return loginLacks(d, tx.Reader, a.Kind, account, model, effort) // the launch would fail once its process is closed
		}
		if err := d.localSlotError(tx.Reader, a.RunId, a.Repo, a.Kind, model, a.Id, a.Name, d.agentPatient(tx.Reader, a), true, true); err != nil {
			return err
		}
		if err := d.mayStart(tx.Reader, a, "moving"); err != nil {
			return err
		}
		if out.Reopen, err = requestReopen(tx, a, model, effort, deny, why, m.Why); err != nil {
			return err
		}
		out.Agent = a
		return tx.PutAgent(a)
	})
	if err != nil {
		return nil, err
	}
	d.deliverSoon(out.Agent.Id)
	if work != nil {
		out.Note = d.switchNote(ctx, out.Agent, work)
	}
	out.Agent = d.view(out.Agent)
	return connect.NewResponse(out), nil
}

func index(xs []string, x string) int {
	for i, y := range xs {
		if y == x {
			return i
		}
	}
	return -1
}

// ResumeAgent reopens a stopped agent's conversation: with a task (planned under the deny list on a tier, or
// direct), or as it was.
func (d *Daemon) hasProcessOnSessionOrWorktree(r store.Reader, a *v1.Agent) error {
	all, err := r.AllAgents()
	if err != nil {
		return err
	}
	for _, other := range all {
		if other.Id == a.Id || !runs(other) {
			continue
		}
		if a.SessionId != "" && other.SessionId == a.SessionId {
			return failedPrecondition("conversation %s is already running in %s (run %s): stop it before resuming",
				a.SessionId, other.Name, other.RunId)
		}
		// Askers of one peer share its checkout (their conversations differ).
		if a.Worktree != "" && other.Worktree == a.Worktree && !(a.Peer && other.Peer && !(a.Kind == "agy" && other.Kind == "agy")) { // agy writes its hooks per checkout: one agent id
			return failedPrecondition("worktree %s is already in use by %s (run %s): stop it before resuming",
				a.Worktree, other.Name, other.RunId)
		}
	}
	return nil
}

func uniqueAgentName(r store.Reader, runID, base string) (string, error) {
	same, err := r.AgentsNamed(runID, base)
	if err != nil {
		return "", err
	}
	if len(same) == 0 {
		return base, nil
	}
	for i := 2; ; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		same, err := r.AgentsNamed(runID, cand)
		if err != nil {
			return "", err
		}
		if len(same) == 0 {
			return cand, nil
		}
	}
}

// canResume says whether actor may resume a into targetRunID. followUp is a review round bringing back the reviewer
// of its PR's last round (resumeReviewer): the round's caller may do that whatever its class, from a closed run.
func canResume(r store.Reader, actor *v1.Actor, a *v1.Agent, targetRunID string) error {
	return canResumeAs(r, actor, a, targetRunID, false)
}

func canResumeAs(r store.Reader, actor *v1.Actor, a *v1.Agent, targetRunID string, followUp bool) error {
	if targetRunID == "" || a.RunId == targetRunID {
		return mayMove(actor, a, "resume")
	}
	if followUp && a.Role != v1.AgentRole_AGENT_ROLE_REVIEWER {
		return denied("only a reviewer follows its PR into another run")
	}
	if !followUp && IsAgent(actor.Class) && (actor.Class != v1.ActorClass_ACTOR_CLASS_ROOT || actor.RunId == "") {
		return denied("only a root or device may resume an agent across runs")
	}
	if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
		return denied("only non-root agents may be resumed across runs")
	}
	src, err := r.GetRun(a.RunId)
	if errors.Is(err, store.ErrNotFound) {
		return notFound("no run %q", a.RunId)
	}
	if err != nil {
		return err
	}
	if src.Status == v1.RunStatus_RUN_STATUS_OPEN {
		return denied("cannot resume %s from open run %s into %s: cross-run resume is only from closed runs",
			a.Name, a.RunId, targetRunID)
	}
	return nil
}

// replacedLeadRefusal refuses resuming a run's lead that a successor replaced (switchRoot): the run has its lead, and a
// second live one would answer to the same workers. A retired lead of a run whose roots are all retired (a stopped run,
// never switched) resumes as before, since runRoot then names that same agent.
func (d *Daemon) replacedLeadRefusal(r store.Reader, a *v1.Agent) error {
	if _, down := stoodDown(r, a); a.Role != v1.AgentRole_AGENT_ROLE_ROOT || a.State != v1.AgentState_AGENT_STATE_RETIRED && !down {
		return nil
	}
	cur, err := d.runRoot(r, a.RunId)
	if err != nil || cur.Id == a.Id {
		return nil
	}
	if cur.RunId != a.RunId {
		return failedPrecondition("%s handed its run to %s, which leads it now: give the run back to resume it (`mesh hand-over --run-id %s --back`)", a.Name, cur.Name, a.RunId)
	}
	return failedPrecondition("%s was replaced as this run's lead by %s: it stays retired (switch %s to %s to lead with that CLI again)",
		a.Name, cur.Name, cur.Name, cliLabel(a.Kind))
}

// previewReviveTarget is the model, effort and account a resume would run on, as reviveAs settles them.
func (d *Daemon) previewReviveTarget(r store.Reader, a *v1.Agent, spec reviveSpec) (string, string, string, error) {
	model, effort, _ := target(a)
	// A caller-named effort on the kept model is fitted for it here, as reviveAs fits it, so the
	// reserve check this preview feeds judges the effort the agent will actually run at.
	kept := func() (string, string, string, error) {
		on, err := d.keepOrMove(r, a, model, effort)
		if err != nil {
			return model, effort, a.Account, err
		}
		if spec.effort == "" {
			effort = on.effort
		}
		fitted, _ := d.fitEffort(context.Background(), r, a.Kind, on.model, effort)
		return on.model, fitted, on.account, nil
	}
	switch {
	case spec.plan:
		m, e, _, err := d.replanTarget(r, a, spec.tier, spec.model, spec.effort)
		return m, e, a.Account, err
	case spec.task:
		if spec.tier != "" || spec.model != "" {
			tierForJob := ""
			if spec.model == "" {
				if t, _, err := d.splitRoute(r, a.Kind, spec.tier); err == nil {
					tierForJob = t
				}
			}
			as := proto.Clone(a).(*v1.Agent)
			taskSaid(as, spec.taskText)
			m, e, err := d.pickForJob(r, a, spec.tier, spec.model, spec.effort, "", a.Name, buildJob(as, tierForJob))
			return m, e, a.Account, err
		}
		if spec.effort != "" {
			effort = spec.effort
		}
		return kept()
	case spec.tier != "" || spec.model != "":
		m, e, err := d.pickFor(r, a, spec.tier, spec.model, spec.effort, a.Name)
		return m, e, a.Account, err
	case spec.effort != "":
		effort = spec.effort
	}
	return kept()
}

// capFreedFor is how long an agent a failed switch left stopped may be resumed into the place it had in the cap.
const capFreedFor = time.Hour

// ResumeAgent brings an exited or retired agent back, in its own conversation. A task gives it new work (under
// the planning deny list when `plan`, else direct); a tier, model or effort moves it without changing phase.
// A root may resume a stopped non-root worker from an earlier run into its own open run.
func (d *Daemon) ResumeAgent(ctx context.Context, req *connect.Request[v1.ResumeAgentRequest]) (*connect.Response[v1.ResumeAgentResponse], error) {
	res, err := d.resumeAgent(ctx, req, false)
	actor, m := auth.ActorFrom(ctx), req.Msg
	w := roomWait(err)
	if w == nil || !m.Wait || m.Task != "" || actor.Class != v1.ActorClass_ACTOR_CLASS_DEVICE {
		return res, err
	}
	// A person asked: the agent is resumed once there is room (start_wait.go).
	found, ferr := d.findAgentCrossRun(d.store.Read(ctx), actor, m.Agent)
	if ferr != nil {
		return nil, err
	}
	out := &v1.ResumeAgentResponse{}
	if _, werr := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceResumeAgentProcedure, out, func(tx *store.Tx) error {
		a, gerr := tx.GetAgent(found.Id)
		if gerr != nil {
			return gerr
		}
		out.Agent = a
		return d.waitForRoomTx(tx, a, w, actor)
	}); werr != nil {
		return nil, werr
	}
	d.personWaits.Store(true)
	return connect.NewResponse(out), nil
}

func (d *Daemon) resumeAgent(ctx context.Context, req *connect.Request[v1.ResumeAgentRequest], followUp bool) (*connect.Response[v1.ResumeAgentResponse], error) {
	m := req.Msg
	task := strings.TrimSpace(m.Task)
	if m.Plan && task == "" {
		return nil, invalid("plan is for a task: give the task it plans")
	}
	if m.Plan && m.Tier == "" {
		return nil, invalid("a re-plan names the tier to plan on: add --tier <tier>")
	}
	if m.Plan && m.Direct {
		return nil, invalid("give one of --plan or --direct, not both")
	}
	if task == "" && strings.TrimSpace(m.About) != "" {
		return nil, invalid("--about goes with a task (to change an agent's line alone: `mesh about <agent> --text …`)")
	}
	if m.Effort != "" && !validEffort(m.Effort) {
		return nil, invalid("effort %q: one of %s", m.Effort, strings.Join(settings.Efforts, ", "))
	}
	reqMCP, clearMCP, err := parseMCPArg(m.Mcp)
	if err != nil {
		return nil, err
	}
	if m.Compact != "" && m.Compact != "auto" && m.Compact != "yes" && m.Compact != "no" {
		return nil, invalid("compact %q: auto, yes or no", m.Compact)
	}
	actor := auth.ActorFrom(ctx)
	if IsAgent(actor.Class) {
		if actor.RunId == "" {
			return nil, denied("caller has no run")
		}
	}
	r0 := d.store.Read(ctx)
	if mid := m.Meta.GetMutationId(); mid != "" {
		if _, resp, err := r0.Mutation(actor.Id, mid); err == nil {
			out := &v1.ResumeAgentResponse{}
			if err := proto.Unmarshal(resp, out); err != nil {
				return nil, err
			}
			return connect.NewResponse(out), nil
		}
	}
	// A follow-up names the reviewer by the id its PR's round recorded, so a worker's own lookup (its run only) is not asked.
	find := func(r store.Reader, actor *v1.Actor, ref string) (*v1.Agent, error) {
		if followUp {
			return r.GetAgent(ref)
		}
		return d.findAgentCrossRun(r, actor, ref)
	}
	a0, err := find(r0, actor, m.Agent)
	if err != nil {
		return nil, err
	}
	// Another run's lead, brought back as it was because the user just asked for it (runlead.go).
	asked := proto.Clone(m).(*v1.ResumeAgentRequest)
	broughtBackBy, err := d.revivesLead(r0, actor, a0, asked)
	if err != nil {
		return nil, err
	}
	if IsAgent(actor.Class) && !broughtBackBy && m.RunId != "" && m.RunId != actor.RunId {
		return nil, denied("a root resumes agents only into its own run")
	}
	mayResume := func(r store.Reader, actor *v1.Actor, a *v1.Agent, targetRunID string) error {
		if broughtBackBy {
			_, err := d.revivesLead(r, actor, a, asked)
			return err
		}
		return canResumeAs(r, actor, a, targetRunID, followUp)
	}
	// An agent resuming onto a different named model says why, as at a switch; resuming on the model it had
	// (the unstick reopen) needs none.
	if err := handPickWhy(ctx, actor, "resume --model", m.Why, m.Model != "" && m.Model != a0.Model); err != nil {
		return nil, err
	}
	targetRunID := m.RunId
	if IsAgent(actor.Class) && !broughtBackBy {
		targetRunID = actor.RunId
	} else if targetRunID == "" {
		targetRunID = a0.RunId
	}
	if err := mayResume(r0, actor, a0, targetRunID); err != nil {
		return nil, err
	}
	// A lead resuming its worker with a task says whether it plans or runs directly (as at a spawn or a
	// send); a resume with no task keeps the agent's stored phase, and a device's needs neither flag. The
	// daemon's own follow-up resumes (a reviewer brought into a round) are not a lead's task.
	if task != "" && IsAgent(actor.Class) && !broughtBackBy && !followUp && !m.Plan && !m.Direct &&
		!isReadOnlyTask(task) && (a0.Role == v1.AgentRole_AGENT_ROLE_WORKER || d.becomesWorker(r0, a0, task)) {
		return nil, invalid("%s", planOrDirectWanted)
	}
	if !stopped(a0) && !asleep(a0) {
		return nil, failedPrecondition("%s is running: resume is for a stopped agent (switch moves a running one)", a0.Name)
	}
	if err := d.replacedLeadRefusal(r0, a0); err != nil {
		return nil, err
	}
	if m.Launch != nil {
		if err := d.checkLaunch(a0.Kind, m.Launch.Args); err != nil {
			return nil, err
		}
	}
	// Connected services are added beside what it has: only `none` takes them away (connectors.go).
	services, reqMCP, err := d.takeServices(ctx, r0, a0.Role, projectOf(a0), a0.Connectors, reqMCP)
	if err != nil {
		return nil, err
	}
	if len(services) > 0 && m.Tier == "" && m.Model == "" && !d.connectorHolder(r0, a0) { // on another model the call itself is checked
		return nil, denied("%s may not use the user's connected services (a free model may when `models.training` is `accept_all`)", a0.Name)
	}
	hasMCPFlag := len(reqMCP) > 0 || clearMCP // an empty or comma-only value is no flag
	if hasMCPFlag {
		if !clearMCP {
			if err := d.checkMCP(ctx, r0, a0.Kind, a0.Role, a0.Repo, reqMCP); err != nil {
				return nil, err
			}
			servers, connectors, all := d.splitMCP(r0, a0.Repo, reqMCP)
			leaseServers, err := d.leaseNames(r0, servers, everyServer(all, connectors))
			if err != nil {
				return nil, err
			}
			if err := d.checkMCPLease(r0, leaseServers, a0.Id, auth.ActorFrom(ctx)); err != nil {
				return nil, err
			}
		} else if a0.Kind != claude.Kind && len(a0.Connectors) == 0 {
			return nil, invalid("mcp is for Claude agents: %s has no lean session to clear servers on", a0.Kind)
		}
	}
	if task != "" {
		d.warmUsage(ctx, r0, a0.Kind, a0.Account, agyResolveKey{model: a0.Model, effort: a0.Effort}, agyResolveKey{model: m.Model, effort: m.Effort})
	}
	d.warmKept(ctx, a0)
	d.learnSession(ctx, actor, a0.Id, func(a *v1.Agent) bool {
		return mayResume(d.store.Read(ctx), actor, a, targetRunID) == nil && stopped(a)
	})
	r1 := d.store.Read(ctx)
	a0, err = find(r1, actor, a0.Id)
	if err != nil {
		return nil, err
	}
	if err := mayResume(r1, actor, a0, targetRunID); err != nil {
		return nil, err
	}
	if !stopped(a0) && !asleep(a0) {
		return nil, failedPrecondition("%s is running: resume is for a stopped agent (switch moves a running one)", a0.Name)
	}
	// Same run only: a cross-run resume gives the follow-up the resumer as its parent, so a retired parent in the
	// earlier run is no reason to refuse it.
	if targetRunID == a0.RunId {
		if name, gone, err := parentRetired(r1, a0); err != nil {
			return nil, err
		} else if gone {
			return nil, failedPrecondition("%s's parent %s was retired: an asker, reviewer or researcher does not outlive its parent, so it is not resumed; start a fresh one", a0.Name, name)
		}
	}
	if a0.SessionId == "" {
		return nil, failedPrecondition("%s never reported a conversation id, so there is nothing to resume", a0.Name)
	}
	// Every check above has passed: the user resuming an agent of a closed run opens the run again (`closeIdleRunsPass`).
	if targetRunID == a0.RunId {
		if err := d.reopenRunForUser(ctx, actor, a0); err != nil {
			return nil, err
		}
		r1 = d.store.Read(ctx)
	}
	run, err := r1.GetRun(targetRunID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound("no run %q", targetRunID)
	}
	if err != nil {
		return nil, err
	}
	if run.Status != v1.RunStatus_RUN_STATUS_OPEN {
		return nil, failedPrecondition("run %s is closed", targetRunID)
	}
	if err := d.hasProcessOnSessionOrWorktree(r1, a0); err != nil {
		return nil, err
	}
	if at, ok := d.capFreed.Load(a0.Id); ok && d.nowTime().Sub(at.(time.Time)) < capFreedFor {
		ctx = withCapReplacing(ctx, a0.Id)
	}
	// What this call asks for beside the task: a repeat that asks for nothing else leaves the pending resume as it is.
	asksMore := m.Plan || m.Direct || m.Tier != "" || m.Model != "" || m.Effort != "" || m.Compact != "" || m.Focus != "" ||
		m.Launch != nil || hasMCPFlag || len(services) > 0 || broughtBackBy
	// An asker or reviewer that this task makes a worker (takeChange, or the cross-run follow-up below) is prepared as
	// one: its worktree recreated if StopRun removed it, moved off a finished PR's branch.
	probe := a0
	if targetRunID != a0.RunId {
		probe = proto.Clone(a0).(*v1.Agent) // the follow-up's parent is whoever resumes it
		probe.ParentId = ""
		if IsAgent(actor.Class) {
			probe.ParentId = actor.Id
		}
	}
	// No task wording asks for a plan here, and none ends one either: `--plan` plans (reviveAs picks on its
	// tier), an explicit direct (`--direct`, or a device's own `Direct task` marker) runs directly, and any
	// other task to a worker in a stored plan phase keeps that phase — it comes back planning, on its plan
	// tier (or `strong`), with a pending reopen's effort, as it was coming back to one. A stored plan phase
	// ends only by an approval or that explicit direct, never because a device's task said nothing. No task
	// at all likewise keeps its stored phase (a pending reopen to planning stands, with its effort).
	deviceDirect := !IsAgent(actor.Class) && isDirectTask(task) // a device's own marker is an explicit direct
	if task != "" && !m.Plan && !m.Direct && !deviceDirect && a0.Role == v1.AgentRole_AGENT_ROLE_WORKER &&
		a0.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING && !isReadOnlyTask(task) {
		m = proto.CloneOf(m)
		m.Plan = true
		if m.Tier == "" {
			if tier := routeKey(a0.Tier, a0.Profile); tier != "" {
				m.Tier = tier
			} else {
				m.Tier = "strong"
			}
		}
		if m.Effort == "" && a0.PendingReopen != nil {
			m.Effort = a0.PendingReopen.Effort // the plan phase it is coming back to, as it was asked for
		}
	}
	spec := reviveSpec{task: task != "", plan: m.Plan, tier: m.Tier, model: m.Model, effort: m.Effort, why: m.Why,
		compact: m.Compact, focus: strings.TrimSpace(m.Focus), taskText: task, capShared: capShared(ctx)}
	if task != "" && a0.Role != v1.AgentRole_AGENT_ROLE_ROOT {
		pm, pe, acct, err := d.previewReviveTarget(r1, a0, spec)
		if err != nil {
			return nil, err
		}
		// Held as the work it will be: a change task makes a reviewer a worker, so past the reviews-only line it is refused.
		if err := d.reserveCheck(r1, targetRunID, a0.Kind, acct, pm, pe, "resuming "+a0.Name, d.reviewWork(r1, probe, task)); err != nil {
			return nil, err
		}
	}
	if err := d.capGuard(r1, "resuming "+a0.Name, a0.Id, capShared(ctx)...); err != nil {
		return nil, err
	}
	if err := d.checkMemoryGuard(r1, "resuming "+a0.Name); err != nil {
		return nil, err
	}

	out := &v1.ResumeAgentResponse{}
	err = func() error {
		if a0.Worktree != "" {
			mu := d.worktreeLock(a0.Worktree)
			mu.Lock()
			defer mu.Unlock()
		}
		asWorker := a0
		if task != "" && d.becomesWorker(r1, probe, task) {
			asWorker = proto.Clone(a0).(*v1.Agent)
			asWorker.Role = v1.AgentRole_AGENT_ROLE_WORKER
		}
		prep, perr := d.prepareWorktreeForTask(ctx, asWorker, targetRunID, task != "")
		if perr != nil {
			return failedPrecondition("preparing worktree for %s: %v", a0.Name, perr)
		}
		d.lastRefusal(ctx, a0) // a person's that nothing has read yet is kept, and goes with the conversation
		_, werr := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceResumeAgentProcedure, out, func(tx *store.Tx) error {
			a, err := find(tx.Reader, tx.Actor, a0.Id)
			if err != nil {
				return err
			}
			if err := mayResume(tx.Reader, tx.Actor, a, targetRunID); err != nil {
				return err
			}
			if !stopped(a) && !asleep(a) {
				return failedPrecondition("%s is running: resume is for a stopped agent (switch moves a running one)", a.Name)
			}
			if err := d.replacedLeadRefusal(tx.Reader, a); err != nil {
				return err
			}
			if err := d.hasProcessOnSessionOrWorktree(tx.Reader, a); err != nil {
				return err
			}
			if tr, err := tx.GetRun(targetRunID); errors.Is(err, store.ErrNotFound) {
				return notFound("no run %q", targetRunID)
			} else if err != nil {
				return err
			} else if tr.Status != v1.RunStatus_RUN_STATUS_OPEN {
				return failedPrecondition("run %s is closed", targetRunID)
			}
			if a.Role != v1.AgentRole_AGENT_ROLE_ROOT {
				if err := d.joinsLed(tx.Reader, targetRunID, a); err != nil {
					return err
				}
			}
			taskBody := withOpenCodeBodyNote(a.Kind, task)
			if taskBody != "" && prep.taskNote != "" {
				taskBody += "\n\n" + prep.taskNote
			}
			planNote := ""
			if m.Plan {
				planNote = d.replanNote(tx.Reader, a)
				taskBody += "\n\n" + planNote
			}
			if prep.note != "" {
				out.Notes = []string{prep.note}
			}
			out.LeftPr = prep.leftPR
			// A task that waits for it unread already is not stored twice, and when it is coming back with nothing more asked
			// for, the pending resume stands.
			again := comingTask(tx.Reader, a, tx.Actor, task, false)
			if again != nil || task == "" && comingBack(a) {
				out.Notes = append(out.Notes, repeatNote(comingBack(a)))
			}
			if !asksMore && prep.newBranch == "" && targetRunID == a.RunId && comingBack(a) && (again != nil || task == "") {
				out.Message, out.Reopen, out.Agent = again, a.PendingReopen, a
				if again != nil && m.About != "" {
					if out.AboutNote, err = taskAboutOn(tx, a, m.About, again.Body); err != nil {
						return err
					}
					return tx.PutAgent(a)
				}
				return nil
			}

			if targetRunID == a.RunId {
				// A change task makes an asker or reviewer the worker for it, before it is revived (takeChange).
				if task != "" {
					if err := d.takeChange(tx, a, task, m.Plan); err != nil {
						return err
					}
				}
				if m.Launch != nil {
					a.LaunchArgs = d.keepGroupDirs(a, m.Launch.Args) // an empty list clears them, but a super project's folders stay
				}
				a.Connectors = dedupe(append(a.Connectors, services...))
				if hasMCPFlag {
					if clearMCP {
						a.Mcp, a.McpAll, a.McpConnectors, a.Connectors = nil, false, nil, nil
					} else {
						servers, connectors, all := d.splitMCP(tx.Reader, a.Repo, reqMCP)
						leaseServers, err := d.leaseNames(tx.Reader, servers, everyServer(all, connectors))
						if err != nil {
							return err
						}
						if err := d.checkMCPLease(tx.Reader, leaseServers, a.Id, tx.Actor); err != nil {
							return err
						}
						a.Mcp, a.McpAll = servers, all
						a.McpConnectors = connectors
						if err := keepClaudeOwn(ctx, tx, a.Id, connectors); err != nil {
							return err
						}
						if all {
							out.Notes = append(out.Notes, connectorsNote)
						} else if len(connectors) > 0 {
							out.Notes = append(out.Notes, connectorNote)
						}
					}
				} else if dropNote, dropped, err := d.dropHeldExclusiveMCP(tx.Reader, a); err != nil {
					return err
				} else if dropped {
					out.Notes = append(out.Notes, dropNote)
				}
				if prep.newBranch != "" {
					a.Branch = prep.newBranch
					a.BaseCommit = prep.newBaseCommit
				}
				if taskBody != "" {
					if out.Message = again; again != nil {
						if err := tellMissingTx(tx, a, again, planNote, prep.taskNote); err != nil {
							return err
						}
					} else {
						if out.Message, err = storeMessage(tx, a, v1.MessageType_MESSAGE_TYPE_TASK, taskBody); err != nil {
							return err
						}
						if err := noteComingTask(tx, a, out.Message, task, false); err != nil {
							return err
						}
					}
					if isCourier(a) {
						// A resume-with-task is a new task stored outside SendMessage: it ends any daemon
						// collection of the courier's last one (webapp_collect.go).
						if err := tx.PutMeta(courierCollectKey(a.Id), ""); err != nil {
							return err
						}
					}
					if out.AboutNote, err = taskAboutOn(tx, a, m.About, taskBody); err != nil {
						return err
					}
				}
				if text := d.leadBack(tx, a, broughtBackBy, task != ""); text != "" {
					told, err := tellTx(tx, a, text)
					if err != nil {
						return err
					}
					tx.AfterCommit(func() { d.ringMsg(told) })
				}
				was, _, _ := target(a)
				if out.Reopen, err = d.revive(tx, a, spec); err != nil {
					return err
				}
				if now := out.Reopen.GetModel(); m.Model == "" && m.Tier == "" && now != "" && now != was {
					out.Notes = append(out.Notes, backOn(was, now))
				}
				out.Agent = a
				return tx.PutAgent(a)
			}

			// Cross-run resume: keep the earlier run's agent intact and spawn a follow-up agent in targetRunID
			// pointing at the same conversation session and worktree.
			name, err := uniqueAgentName(tx.Reader, targetRunID, a.Name)
			if err != nil {
				return err
			}
			parentID := ""
			if IsAgent(tx.Actor.Class) {
				parentID = tx.Actor.Id
			}
			branch, baseCommit := a.Branch, a.BaseCommit
			if prep.newBranch != "" {
				branch = prep.newBranch
				baseCommit = prep.newBaseCommit
			}
			now := tsOf(tx.Now())
			created := &v1.Agent{
				Id:                 ids.New("a", 10),
				RunId:              targetRunID,
				ParentId:           parentID,
				Name:               name,
				Kind:               a.Kind,
				Role:               a.Role,
				Model:              a.Model,
				Effort:             a.Effort,
				Tier:               a.Tier,
				ExecTier:           a.ExecTier,
				Job:                a.Job,
				Ui:                 a.Ui,
				UiBy:               a.UiBy,
				Phase:              a.Phase,
				Peer:               a.Peer, // a peer stays a peer in the new run: read-only, its worktree kept
				Pinned:             a.Pinned,
				About:              a.About, // the job it was started for goes on, unless this task says otherwise
				AboutSource:        a.AboutSource,
				Title:              a.Title,
				Mcp:                slices.Clone(a.Mcp), // the servers its spawn named: the new launch loads them too
				McpConnectors:      slices.Clone(a.McpConnectors),
				Connectors:         dedupe(append(slices.Clone(a.Connectors), services...)),
				LaunchArgs:         slices.Clone(a.LaunchArgs),
				AddedTools:         slices.Clone(a.AddedTools),
				ToolsAdded:         a.ToolsAdded,
				McpAll:             a.McpAll,
				DenyEdits:          a.DenyEdits,
				State:              a.State,
				Repo:               a.Repo,
				Worktree:           a.Worktree,
				Branch:             branch,
				BaseCommit:         baseCommit,
				SessionId:          a.SessionId,
				CreatedAt:          now,
				LastActivity:       now,
				ResumedFromRunId:   a.RunId,
				ResumedFromAgentId: a.Id,
			}
			// The follow-up of an asker or reviewer given a change task is a worker from its start (reviveAs then
			// lifts or keeps its list as the task says).
			if task != "" && d.becomesWorker(tx.Reader, created, task) {
				created.Role = v1.AgentRole_AGENT_ROLE_WORKER
				tier := created.Tier
				if created.Phase == v1.AgentPhase_AGENT_PHASE_EXECUTING {
					tier = created.ExecTier
				}
				created.Job = buildJob(created, tier)
				if created.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING {
					created.Job = "plan"
				}
			}
			if m.Launch != nil {
				created.LaunchArgs = d.keepGroupDirs(a, m.Launch.Args)
			}
			if hasMCPFlag {
				if clearMCP {
					created.Mcp, created.McpAll, created.McpConnectors, created.Connectors = nil, false, nil, nil
				} else {
					servers, connectors, all := d.splitMCP(tx.Reader, created.Repo, reqMCP)
					leaseServers, err := d.leaseNames(tx.Reader, servers, everyServer(all, connectors))
					if err != nil {
						return err
					}
					if err := d.checkMCPLease(tx.Reader, leaseServers, a.Id, tx.Actor); err != nil {
						return err
					}
					created.Mcp, created.McpAll = servers, all
					created.McpConnectors = connectors
					if err := keepClaudeOwn(ctx, tx, created.Id, connectors); err != nil {
						return err
					}
					if all {
						out.Notes = append(out.Notes, connectorsNote)
					} else if len(connectors) > 0 {
						out.Notes = append(out.Notes, connectorNote)
					}
				}
			} else if dropNote, dropped, err := d.dropHeldExclusiveMCP(tx.Reader, created); err != nil {
				return err
			} else if dropped {
				out.Notes = append(out.Notes, dropNote)
			}
			out.Agent = created
			if err := d.mayLaunch(tx.Reader, "resuming "+created.Name, created.Id, capShared(ctx)...); err != nil {
				return err
			}
			waited := created.Waits != nil
			created.Waits = nil
			rv, err := d.reviveAs(tx, created, spec)
			if err != nil {
				d.rt.guard.release(created.Id)
				return err
			}
			if waited {
				if err := setWaitsTx(tx, created, nil); err != nil {
					return err
				}
			}
			out.Reopen = rv
			if was := a.Model; m.Model == "" && m.Tier == "" && rv.GetModel() != was {
				out.Notes = append(out.Notes, backOn(was, rv.GetModel()))
			}
			if err := tx.PutAgent(created); err != nil {
				d.rt.guard.release(created.Id)
				return err
			}
			if k, stands := keptRefusalOf(tx.Reader, a.Id); stands { // the same conversation: what a person refused in it stands
				if err := keepRefusalTx(tx, created.Id, k); err != nil {
					d.rt.guard.release(created.Id)
					return err
				}
			}
			if _, err := tx.AppendEvent(&v1.Event{
				RunId:   created.RunId,
				AgentId: created.Id,
				Payload: &v1.Event_AgentSpawned{AgentSpawned: &v1.AgentSpawned{Agent: created}},
			}); err != nil {
				d.rt.guard.release(created.Id)
				return err
			}
			if taskBody != "" {
				if out.Message, err = storeMessage(tx, created, v1.MessageType_MESSAGE_TYPE_TASK, taskBody); err != nil {
					d.rt.guard.release(created.Id)
					return err
				}
				if err := noteComingTask(tx, created, out.Message, task, false); err != nil {
					d.rt.guard.release(created.Id)
					return err
				}
				if out.AboutNote, err = taskAboutOn(tx, created, m.About, taskBody); err != nil {
					d.rt.guard.release(created.Id)
					return err
				}
			}
			return nil
		})
		if werr != nil {
			prep.rollback(d, ctx, a0.Repo, a0.Worktree)
		}
		return werr
	}()
	if err != nil {
		if out.Reopen != nil {
			d.rt.guard.release(out.Agent.GetId()) // the write failed after the guard passed: nothing was requested
		}
		return nil, err
	}
	d.capFreed.Delete(a0.Id) // the freed place is taken: once
	if note := d.compactsFirst(ctx, out.Agent); note != "" {
		out.Notes = append(out.Notes, note)
	}
	d.deliverSoon(out.Agent.Id)
	out.Agent = d.view(out.Agent)
	return connect.NewResponse(out), nil
}

// atPrompt reports whether an agent's CLI is at its input box between turns: idle, or stopped by a usage limit or
// an API error (agy's Stop with terminationReason ERROR). All three take a reopen and an idle retire; only a turn
// in progress (or a prompt it waits on) holds them.
func atPrompt(s v1.AgentState) bool {
	return s == v1.AgentState_AGENT_STATE_IDLE || s == v1.AgentState_AGENT_STATE_LIMITED ||
		s == v1.AgentState_AGENT_STATE_ERROR
}

// takesDoorbell reports whether a doorbell may be typed into an agent: at its prompt, but not at a usage limit,
// where the turn it starts would fail on the same quota and use the doorbell up. Its messages wait for the switch
// (or the `continue` at the reset) that moves it off the limit.
func takesDoorbell(s v1.AgentState) bool {
	return atPrompt(s) && s != v1.AgentState_AGENT_STATE_LIMITED
}

// stopped reports whether an agent has no process and may be resumed: it exited, or was retired.
func stopped(a *v1.Agent) bool {
	return a.State == v1.AgentState_AGENT_STATE_EXITED || a.State == v1.AgentState_AGENT_STATE_RETIRED
}

// reviveSpec says how a stopped agent comes back. Nothing set brings it back as it was; a task decides its phase
// and deny list (plan: it plans, under the list, on the tier given or the one it had; else a direct task, which
// ends a plan phase), as `mesh resume --task` does; a tier, model or effort alone moves it.
type reviveSpec struct {
	task                bool
	plan                bool
	tier, model, effort string
	why                 string
	// compact is `--compact`: "" or "auto" (when it pays), "yes" or "no"; focus overrides what it keeps. taskText
	// is the task the resume is for, which the default focus names.
	compact, focus, taskText string
	// capShared are the agents the launch shares its place in the host's cap with (a review round's members).
	capShared []string
}

// parentRetired reports whether a is a read-only agent whose parent was retired: nothing is waiting on its
// answer, so it is never revived (not by hand and not by a machine restart). The parent's name is returned with it.
func parentRetired(r store.Reader, a *v1.Agent) (string, bool, error) {
	if a.ParentId == "" || !adapter.ReadOnly(a.Role) {
		return "", false, nil
	}
	p, err := r.GetAgent(a.ParentId)
	if errors.Is(err, store.ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if p.State == v1.AgentState_AGENT_STATE_RETIRED {
		return p.Name, true, nil
	}
	return "", false, nil
}

// revive requests the reopen that brings a stopped agent back, applying spec to the agent (the caller stores
// it). The launch is refused (ResourceExhausted) when it would pass the host's agent cap or its memory floor.
func (d *Daemon) revive(tx *store.Tx, a *v1.Agent, spec reviveSpec) (*v1.Reopen, error) {
	if name, gone, err := parentRetired(tx.Reader, a); err != nil {
		return nil, err
	} else if gone {
		return nil, failedPrecondition("%s's parent %s was retired: an asker, reviewer or researcher does not outlive its parent, so it is not resumed; start a fresh one", a.Name, name)
	}
	if isAdopted(a) {
		if a.Kind == agy.Kind {
			return nil, failedPrecondition("%s was your own Antigravity (agy) session (process %d): it is not the daemon's to resume; resume it yourself in agy and adopt it again", a.Name, a.AdoptedPid)
		}
		what, how := "your own Claude Code session", fmt.Sprintf("`claude --resume %s`", a.SessionId)
		if a.Kind == opencode.Kind {
			what, how = "your own OpenCode session", fmt.Sprintf("`opencode --session %s`", a.SessionId)
		}
		return nil, failedPrecondition("%s was %s (process %d): it is not the daemon's to resume; resume it yourself "+
			"(%s) and adopt it again", a.Name, what, a.AdoptedPid, how)
	}
	if a.SessionId == "" {
		return nil, failedPrecondition("%s never reported a conversation id, so there is nothing to resume", a.Name)
	}
	if run, err := tx.GetRun(a.RunId); err == nil && run.Status != v1.RunStatus_RUN_STATUS_OPEN {
		return nil, failedPrecondition("run %s is closed", a.RunId)
	}
	if err := d.hasProcessOnSessionOrWorktree(tx.Reader, a); err != nil {
		return nil, err
	}
	if err := d.workMoved(tx.Reader, a); err != nil {
		return nil, err
	}
	if err := d.mayLaunch(tx.Reader, "resuming "+a.Name, a.Id, spec.capShared...); err != nil {
		return nil, err
	}
	d.wakeTried.Delete(a.Id)
	waits := a.Waits
	a.Waits = nil
	rv, err := d.reviveAs(tx, a, spec)
	if err != nil {
		a.Waits = waits
		d.rt.guard.release(a.Id) // the guard passed but nothing was requested
		return rv, err
	}
	if waits != nil {
		if err := setWaitsTx(tx, a, nil); err != nil {
			return rv, err
		}
		if err := tx.PutAgent(a); err != nil {
			return rv, err
		}
	}
	d.bootRelease(a.Id) // a resume, by hand or by a message, ends the hold a machine restart put on its exit alert (restart.go)
	return rv, d.takeBackTx(tx, a)
}

// workMoved refuses to bring back a stopped agent whose work is another agent's: the work has one owner at any
// moment, and a resume never answers yes and then does nothing. Every way back passes here (`mesh resume`, a task, an
// answer or a question to a stopped agent), in the write that would bring it back, so nothing lands between the two
// writes of a move (handOverStopped retires it, then links its successor: the "moving" mark of the first is what
// this reads). After the move the successor has the work while it runs; once it has stopped the agent may take the
// work back (takeBackTx). Not a root (a run's lead is given back by `mesh switch`), and not a planner whose
// executor an approval started: that pair is no move.
func (d *Daemon) workMoved(r store.Reader, a *v1.Agent) error {
	if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
		return nil
	}
	next, moving := d.browseHeirOf(r, a.Id)
	if moving {
		return failedPrecondition("%s is being moved to a successor right now, so it is not resumed: wait for the move to end (`mesh agents`), then write to the agent that has its work", a.Name)
	}
	if next == "" || a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING && a.ExecutorId == next {
		return nil
	}
	succ, err := r.GetAgent(next)
	if err != nil || stopped(succ) {
		return nil
	}
	return failedPrecondition("%s handed its work over to %s, which carries it on, so it is not resumed: write to %s. To give the work back, `mesh retire %s` first, then resume %s",
		a.Name, succ.Name, succ.Name, succ.Name, a.Name)
}

// takeBackTx gives a resumed agent its work back from a successor that has stopped (a move whose successor was retired
// unused): the mark of the move goes (handedOver), and so does the link to that successor, so its next stop and move
// are its own again. A successor still at work keeps both (workMoved refuses that resume, but for a root and for a
// planner beside the executor an approval gave it).
func (d *Daemon) takeBackTx(tx *store.Tx, a *v1.Agent) error {
	next, _ := d.browseHeirOf(tx.Reader, a.Id)
	if next == "" {
		return nil
	}
	if succ, err := tx.Reader.GetAgent(next); err == nil && !stopped(succ) {
		return nil
	}
	if err := putBrowseHeirTx(tx, a.Id, ""); err != nil {
		return err
	}
	if a.ExecutorId != next {
		return nil
	}
	a.ExecutorId = ""
	return tx.PutAgent(a)
}

// reviveAs is revive past its guards.
func (d *Daemon) reviveAs(tx *store.Tx, a *v1.Agent, spec reviveSpec) (*v1.Reopen, error) {
	model, effort, deny := target(a)
	wasModel := model
	said := false // the task says what kind of work it is
	var err error
	// Asked before the first write of each path below: a refusal is stored as the send's resume_error, not rolled back.
	slot := func() error {
		return d.localSlotError(tx.Reader, a.RunId, a.Repo, a.Kind, model, a.Id, a.Name, d.agentPatient(tx.Reader, a), true, true)
	}
	// A resume that names no tier or model keeps the model the agent had (a task, or an effort, on it), or takes its
	// tier's pick when that one can't run any more: settled first, before the phase changes below write anything, so a
	// refusal leaves the agent exactly as it was. The move is recorded last (movedTx). A tier or a model named is
	// checked where it is picked (pickFor).
	on := keptOn{account: a.Account}
	if !spec.plan && spec.tier == "" && spec.model == "" {
		if on, err = d.keepOrMove(tx.Reader, a, model, effort); err != nil {
			return nil, err
		}
		model, effort = on.model, on.effort
	}
	switch {
	case spec.plan:
		// A task it plans: on the tier it names (replanTarget).
		back := backTier(a)
		var tierKey string
		if model, effort, tierKey, err = d.replanTarget(tx.Reader, a, spec.tier, spec.model, spec.effort); err != nil {
			return nil, err
		}
		tier, prof, perr := d.splitRoute(tx.Reader, a.Kind, tierKey)
		if perr != nil {
			return nil, perr
		}
		backT, backP, perr := d.splitRoute(tx.Reader, a.Kind, back)
		if perr != nil {
			return nil, perr
		}
		a.Tier, a.Profile, a.ExecTier, a.ExecProfile, a.Pinned, deny = tier, prof, backT, backP, false, true
		replanned(a)
		said = taskSaid(a, spec.taskText)
		a.Job = "plan" // going back to planning: the effort job follows the phase, as approve rewrites it
		if a.Role != v1.AgentRole_AGENT_ROLE_ROOT {
			if err := d.reserveCheck(tx.Reader, a.RunId, a.Kind, a.Account, model, effort, "resuming "+a.Name, isReviewer(a)); err != nil {
				return nil, err
			}
		}
		if err := slot(); err != nil {
			return nil, err
		}
		if err := setPhase(tx, a, v1.AgentPhase_AGENT_PHASE_PLANNING, "planned task"); err != nil {
			return nil, err
		}
	case spec.task:
		// The phase ends: the chain `next` walks is the one of the tier it runs on (the execution tier, if it
		// was executing), or none when the model is named.
		endExecution(a)
		said = taskSaid(a, spec.taskText)
		if spec.tier != "" || spec.model != "" {
			tier, prof, perr := d.splitRoute(tx.Reader, a.Kind, spec.tier)
			if perr != nil {
				return nil, perr
			}
			job := buildJob(a, tier)
			if model, effort, err = d.pickForJob(tx.Reader, a, routeKey(tier, prof), spec.model, spec.effort, "", a.Name, job); err != nil {
				return nil, err
			}
			a.Job = job // a direct task executes: the job follows, as approve rewrites it
			a.Tier, a.Profile = tier, prof
			if spec.model != "" {
				a.Tier, a.Profile = "", ""
			}
		} else {
			if a.Role == v1.AgentRole_AGENT_ROLE_WORKER {
				a.Job = buildJob(a, a.Tier) // it builds on the model it has; a limit move walks the build's chain
			}
			if spec.effort != "" {
				effort, _ = d.fitEffort(context.Background(), tx.Reader, a.Kind, model, spec.effort)
			}
		}
		a.Pinned, deny = spec.model != "" || spec.effort != "", adapter.ReadOnly(a.Role)
		if a.Role != v1.AgentRole_AGENT_ROLE_ROOT {
			if err := d.reserveCheck(tx.Reader, a.RunId, a.Kind, on.account, model, effort, "resuming "+a.Name, isReviewer(a)); err != nil {
				return nil, err
			}
		}
		if err := slot(); err != nil {
			return nil, err
		}
		if err := setPhase(tx, a, v1.AgentPhase_AGENT_PHASE_UNSPECIFIED, "direct task"); err != nil {
			return nil, err
		}
	case spec.tier != "" || spec.model != "":
		tier, prof, perr := d.splitRoute(tx.Reader, a.Kind, spec.tier)
		if perr != nil {
			return nil, perr
		}
		if model, effort, err = d.pickFor(tx.Reader, a, routeKey(tier, prof), spec.model, spec.effort, a.Name); err != nil {
			return nil, err
		}
		if spec.model != "" {
			tier, prof = "", "" // a named model has no chain to walk
		}
		if a.Phase == v1.AgentPhase_AGENT_PHASE_EXECUTING {
			a.ExecTier, a.ExecProfile = tier, prof
		} else {
			a.Tier, a.Profile = tier, prof
		}
	case spec.effort != "":
		effort, _ = d.fitEffort(context.Background(), tx.Reader, a.Kind, model, spec.effort)
	}
	if !spec.plan && !spec.task {
		if err := slot(); err != nil {
			return nil, err
		}
	}
	// A resume onto a model it did not already run on is a hand pick, recorded as at a switch; a tier is
	// routing's and clears it. Resuming on the model it had (the unstick reopen) keeps its pin.
	switch {
	case spec.model != "" && spec.model != wasModel:
		a.PinWhy, a.PinBy = spec.why, actorName(tx.Actor)
	case spec.tier != "":
		a.PinWhy, a.PinBy = "", ""
	}
	// No level the model would silently drop is sent, whichever path above set the effort
	// (the fitted paths are no-ops), as in SwitchAgent.
	effort, _ = d.fitEffort(context.Background(), tx.Reader, a.Kind, model, effort)
	// An executor executes without the planning deny list: a retire that dropped approve's reopen leaves the stored
	// deny stale true, so a resume that does not go back to planning comes back with the role's own list (false for a
	// worker). A planner resumed without a new task keeps its list.
	if !spec.plan && (a.Phase == v1.AgentPhase_AGENT_PHASE_EXECUTING || a.Phase == v1.AgentPhase_AGENT_PHASE_UNSPECIFIED) {
		deny = adapter.ReadOnly(a.Role)
	}
	// As at a switch. On the model it had it comes back: a price not read yet after a restart must not keep a lead down, and
	// releaseUnfit gives the run back when it really may not have it.
	if model != wasModel {
		if err := d.ledRefusal(tx.Reader, a, model); err != nil {
			return nil, err
		}
	}
	if said {
		if told := d.giveWork(context.Background(), tx.Reader, a, &buildWork{ui: a.Ui, by: uiTask}); told != "" {
			if _, err := tellTx(tx, a, told); err != nil {
				return nil, err
			}
		}
	}
	if on.moved() {
		if err := d.movedTx(tx, a, on); err != nil {
			return nil, err
		}
		a.Pinned = spec.effort != "" // the effort the task named stays the caller's
	}
	rv, err := requestReopenOn(tx, a, model, effort, deny, "resumed", spec.why, on.account)
	if err != nil {
		return nil, err
	}
	return rv, d.requestResumeCompaction(tx, a, spec) // a resume re-reads the conversation: compact it first when it pays
}

// ── carrying a reopen out ──

// reopen carries out an agent's pending reopen, under its agent lock: once it is idle (or its process is gone),
// and no user is typing into it, the old process is stopped, a new token minted, and the conversation
// relaunched with --resume in a new terminal labelled with the reopen's id. The agent keeps its id, name,
// worktree and session.
func (d *Daemon) reopen(ctx context.Context, a *v1.Agent) error {
	return d.reopenAs(ctx, a, a.PendingReopen.Why == stuckWhy)
}

// reopenNow is reopen for a turn that is to end now, whatever the reopen was asked for (interruptByReopen).
func (d *Daemon) reopenNow(ctx context.Context, a *v1.Agent) error { return d.reopenAs(ctx, a, true) }

// reopenAs is reopen; cut says it may stop a turn in progress.
func (d *Daemon) reopenAs(ctx context.Context, a *v1.Agent, cut bool) error {
	r := a.PendingReopen
	// A retired agent is marked before its process is stopped, so one that still has a terminal may have a live
	// process (its retire failed, or its caller gave up): it is stopped here, whatever it is doing.
	leftover := a.State == v1.AgentState_AGENT_STATE_RETIRED && a.TerminalId != ""
	gone := a.TerminalId == "" || a.State == v1.AgentState_AGENT_STATE_EXITED || (stopped(a) && !leftover)
	if !gone && !leftover && !atPrompt(a.State) && !cut {
		return nil // at its next IDLE (or once stopped on a limit or an error): never cut a turn short, but a loop's
	}
	if d.rt.term == nil {
		return nil
	}
	if !gone {
		if !leftover {
			if typing, err := d.userTyping(ctx, a.TerminalId); err != nil || typing {
				return err
			}
		}
		d.lastRefusal(ctx, a) // a person's that nothing has read yet is kept
		// OpenCode 2 takes up in its next process a turn its last one was killed in, one waiting to retry at a limit
		// included, and the doorbell then has it answer again: the turn is ended first, as the user's own stop ends it.
		// 1.x resumes nothing, and its plugin refuses the command.
		if a.Kind == opencode.Kind && exists(d.openCodeV2Marker(a)) {
			if _, err := opencode.SendControl(ctx, d.agentEnv(a, ""), opencode.ControlCommand{Op: "interrupt"}); err != nil &&
				!errors.Is(err, opencode.ErrControlNotReady) { // no plugin yet: it has no turn
				d.log.Warn("ending an OpenCode turn before its reopen", "agent", a.Name, "err", err)
			}
		}
		if err := d.stopTerminal(ctx, a.TerminalId); err != nil {
			return fmt.Errorf("stopping %s for its reopen: %w", a.Name, err)
		}
	}
	ad, err := d.rt.adapters.Get(a.Kind)
	if err != nil {
		return d.dropReopen(ctx, a.Id, r, err.Error())
	}
	token := auth.NewToken()
	var cur *v1.Agent
	cancelledClosed := false
	err = d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		if cur, err = tx.GetAgent(a.Id); err != nil {
			return err
		}
		if !gone && cur.TerminalId == a.TerminalId {
			cur.TerminalId = "" // stopped above: no process to wait for any more
		}
		if cur.PendingReopen == nil || cur.PendingReopen.Id != r.Id {
			// Replaced by a newer request meanwhile: that one runs next, from here.
			err := tx.PutAgent(cur)
			cur = nil
			return err
		}
		if run, err := tx.GetRun(cur.RunId); err == nil && run.Status != v1.RunStatus_RUN_STATUS_OPEN {
			// Nothing starts in a closed run (StopRun drops the requests it finds; this one slipped past).
			err := cancelReopen(tx, cur, "its run is closed")
			if err == nil {
				err = tx.PutAgent(cur)
			}
			cancelledClosed = err == nil
			cur = nil
			return err
		}
		// No terminal until the new one is recorded: a new process that dies at once is then found by its
		// labels, and its exit recorded.
		cur.TerminalId = ""
		if err := tx.RevokeTokens(cur.Id); err != nil {
			return err
		}
		if err := tx.PutToken(auth.Hash(token), store.TokenRecord{Class: ClassOf(cur.Role), SubjectID: cur.Id,
			Name: cur.Name, RunID: cur.RunId}); err != nil {
			return err
		}
		// STARTING before the launch: the new process's first hook (its resumed session, idle) can come before
		// its terminal is recorded, and must find it starting.
		before := cur.State
		st := reducer.Start(tx.Now())
		cur.State, cur.NeedsInput, cur.StateDetail, cur.ExitCode = st.State, 0, "", 0
		cur.StateBeforeCompact = v1.AgentState_AGENT_STATE_UNSPECIFIED
		if r.Fresh {
			cur.SessionId = ""
			cur.HadTurn = false // a new conversation has had no turn yet
		}
		cur.LastActivity = timestamppb.New(tx.Now())
		if err := tx.PutAgent(cur); err != nil {
			return err
		}
		if before == cur.State {
			return nil
		}
		_, err := tx.AppendEvent(&v1.Event{RunId: cur.RunId, AgentId: cur.Id, Payload: &v1.Event_AgentStateChanged{
			AgentStateChanged: &v1.AgentStateChanged{From: before, To: cur.State}}})
		return err
	})
	if err != nil || cur == nil {
		if cancelledClosed {
			d.rt.guard.release(a.Id)
		} else if err == nil {
			d.deliverSoon(a.Id)
		}
		return err
	}
	next := proto.Clone(cur).(*v1.Agent)
	next.Model, next.Effort, next.DenyEdits = r.Model, r.Effort, r.DenyEdits
	next.Account = r.Account
	resume := cur.SessionId
	if r.Fresh {
		resume = "" // a root's reset: a new conversation; the new process records its own id
	}
	plan, _, err := d.planLaunch(ctx, ad, next, token, resume)
	if err != nil {
		return d.dropReopen(ctx, a.Id, r, "planning the launch: "+err.Error())
	}
	// Registered before the process exists: if it dies at once while a newer request has replaced this one,
	// recordExit marks it so finishReopen doesn't record a terminal that is already gone.
	d.rt.mu.Lock()
	d.rt.launching[r.Id] = false
	d.rt.mu.Unlock()
	defer func() {
		d.rt.mu.Lock()
		delete(d.rt.launching, r.Id)
		d.rt.mu.Unlock()
	}()
	d.rt.guard.refresh(a.Id, d.now())
	tid, err := d.startTerminal(ctx, next, token, plan, r.Id)
	if err != nil {
		return d.dropReopen(ctx, a.Id, r, "starting its terminal: "+err.Error())
	}
	if launchedHook != nil {
		launchedHook(a.Id, func() bool {
			_, _ = d.rt.term.API.KillTerminal(ctx, connect.NewRequest(&termv1.KillTerminalRequest{Id: tid}))
			for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
				d.rt.mu.Lock()
				died := d.rt.launching[r.Id]
				d.rt.mu.Unlock()
				cur, err := d.store.Read(ctx).GetAgent(a.Id)
				if died || (err == nil && cur.TerminalId == tid && cur.State == v1.AgentState_AGENT_STATE_EXITED) {
					return true // the exit was seen: marked for the replaced reopen, or recorded as the agent's
				}
			}
			return false
		})
	}
	return d.finishReopen(ctx, a.Id, r, tid, plan)
}

// finishReopen records a reopen's new terminal: the agent starts again on the reopen's model, effort and deny
// list. Also run at boot for a terminal a reopen started just before the daemon died.
func (d *Daemon) finishReopen(ctx context.Context, agentID string, r *v1.Reopen, tid string, plan *adapterv1.PlanLaunchResponse) error {
	stale, died := false, false
	var told []string // agents told their context is gone, to ring
	err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		a, err := tx.GetAgent(agentID)
		if err != nil {
			return err
		}
		if a.PendingReopen == nil || a.PendingReopen.Id != r.Id {
			if a.TerminalId == tid && a.State == v1.AgentState_AGENT_STATE_EXITED {
				return nil // its process died at once, and that exit is recorded (a newer request may be pending)
			}
			stale = a.PendingReopen == nil // stopped meanwhile: the new process goes too
			if stale {
				return nil
			}
			// Replaced by a newer request, and the new process died at once: recordExit found no terminal to
			// match and left a mark. Recording it would leave the agent starting on a process that is gone,
			// and the newer reopen never run.
			d.rt.mu.Lock()
			died = d.rt.launching[r.Id]
			d.rt.mu.Unlock()
			if died {
				_, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id, Payload: &v1.Event_AgentReopenDropped{
					AgentReopenDropped: &v1.AgentReopenDropped{Reopen: r, Reason: "its process exited before it was recorded"}}})
				return err
			}
		} else {
			a.PendingReopen = nil
		}
		// The state is what the new process's hooks made it: it was set STARTING before the launch.
		a.TerminalId, a.Model, a.Effort, a.DenyEdits = tid, r.Model, r.Effort, r.DenyEdits
		a.Account = r.Account
		a.Archived = false // its worktree was made again before the launch
		// The old process's doorbells it never read are the new one's to be rung for, and so is any other unread mail:
		// this process has never been rung for it, however long ago the old one was told.
		if err := undeliverAllUnread(tx, a.Id); err != nil {
			return err
		}
		// An adapter that could not resume launches fresh: on the same id when the conversation is gone, on a new id
		// when its CLI won't continue it under this launch's sign-in (Claude's owner check, #690).
		old := a.SessionId
		lost := plan != nil && plan.ResumeMissing && a.HadTurn && !r.Fresh
		moved := lost && old != "" && plan.SessionId != "" && plan.SessionId != old
		if plan != nil && plan.SessionId != "" {
			a.SessionId = plan.SessionId
		}
		if moved {
			a.HadTurn = false // a new conversation: its first turn is still to come
		}
		if err := tx.PutAgent(a); err != nil {
			return err
		}
		_, err = tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id, Payload: &v1.Event_AgentReopened{
			AgentReopened: &v1.AgentReopened{Reopen: r, TerminalId: tid, SessionId: a.SessionId}}})
		if err != nil {
			return err
		}
		if lost {
			told, err = d.tellContextLost(tx, a, old, moved)
		}
		return err
	})
	if err != nil {
		// Without its terminal recorded the agent would sit starting for good: give the reopen up (its event
		// says why) before the process goes, so its exit isn't taken for the agent's own.
		// Not on ctx: a failed write may be a daemon shutting down, which the drop must outlive.
		if derr := d.dropReopen(context.WithoutCancel(ctx), agentID, r, "recording its terminal: "+err.Error()); derr != nil {
			d.log.Error("giving up a reopen", "agent", agentID, "err", derr)
		}
	}
	if err != nil || stale {
		// A terminal no agent records would run on unseen.
		_, _ = d.rt.term.API.KillTerminal(context.Background(), connect.NewRequest(&termv1.KillTerminalRequest{Id: tid}))
	}
	if died {
		d.deliverSoon(agentID) // the newer reopen runs now
	}
	for _, id := range told {
		d.deliverSoon(id)
	}
	return err
}

// tellContextLost tells an agent whose conversation its CLI no longer has (Claude Code deletes transcripts older
// than `cleanupPeriodDays`, 30 by default; any CLI can lose one) that it starts with no memory, and its parent. Its
// adapter launched fresh and the agent is given its last task again (`handover.go`), so the task is never lost. A
// plain agent is the user's own chat: it is told nothing (its chat shows an empty conversation). Returns the agents
// to ring.
//
// moved is the other case: the conversation (old) is there, but its CLI won't continue it under the sign-in this launch
// runs on (Claude Code's "belongs to another account", a move between the login and a gateway model), so the adapter
// started a new one.
func (d *Daemon) tellContextLost(tx *store.Tx, a *v1.Agent, old string, moved bool) ([]string, error) {
	if a.Plain {
		return nil, nil
	}
	label := cliLabel(a.Kind)
	lost := "was not found where " + label + " keeps it"
	if moved {
		lost = "ran under another sign-in, and " + label + " won't continue it on " + a.Model
	}
	text := "Your earlier conversation (session " + old + ") " + lost + ", so you start fresh " +
		"with no memory of it. Run `mesh inbox` and re-read your task and the messages you have; look at your worktree " +
		"(`git log`, `git status`) for what is already done, and carry on from there."
	if body := strings.TrimSpace(lastTaskBody(tx.Reader, a)); body != "" {
		text += "\n\nYour last task was:\n\n" + body
	}
	if _, err := tellTx(tx, a, text); err != nil {
		return nil, err
	}
	ring := []string{a.Id}
	why := "its earlier conversation was not found"
	switch {
	case moved:
		why = "its earlier conversation ran under another sign-in, which " + label + " won't continue on " + a.Model +
			" (moving between the login and a gateway model starts a new conversation)"
	case a.Kind == claude.Kind:
		why = "its earlier Claude conversation was not found (Claude Code deletes transcripts after 30 days, by default)"
	}
	if alert, err := d.alertParentTx(tx, a, "context", a.Name+" was resumed with no memory: "+why+
		". It was told, and starts from its task and its worktree. Check what it has before relying on it.", tx.Now(), true); err != nil {
		return nil, err
	} else if alert != nil {
		ring = append(ring, alert.ToId)
	}
	return ring, nil
}

// dropReopen gives up a reopen whose relaunch failed: the old process is already gone, so the agent is EXITED,
// with its token revoked; ResumeAgent tries again.
func (d *Daemon) dropReopen(ctx context.Context, agentID string, r *v1.Reopen, reason string) error {
	d.log.Error("reopen failed", "agent", agentID, "reason", reason)
	d.rt.guard.release(agentID)
	var alert *v1.Message
	cur, _ := d.store.Read(ctx).GetAgent(agentID)
	words := d.exitWords(ctx, cur) // read before the write that records the exit
	err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		a, err := tx.GetAgent(agentID)
		if err != nil {
			return err
		}
		if a.PendingReopen == nil || a.PendingReopen.Id != r.Id {
			return nil
		}
		a.PendingReopen = nil
		lastSaid := a.StateDetail // the exit event below overwrites it
		if _, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id, Payload: &v1.Event_AgentReopenDropped{
			AgentReopenDropped: &v1.AgentReopenDropped{Reopen: r, Reason: reason}}}); err != nil {
			return err
		}
		ev := &adapterv1.AgentEvent{Time: timestamppb.New(tx.Now()),
			Kind: &adapterv1.AgentEvent_ProcessExited{ProcessExited: &adapterv1.ProcessExited{ExitCode: -1}}}
		if err := d.applyEvents(tx, a, []*adapterv1.AgentEvent{ev}); err != nil {
			return err
		}
		// meshd's own move off a usage limit that failed to launch (an entry it can't run after all) does not leave the
		// agent EXITED with its work stranded: it is parked as retired at its limit, on the model and account it had,
		// and wakeLimitedPass brings it back on the next entry it can run, or on its own model at the reset.
		if parked, told, err := d.parkFailedMove(tx, a, r, reason); err != nil || parked {
			alert = told
			return err
		}
		if err := setExitDetail(tx, a, "reopen failed: "+reason); err != nil {
			return err
		}
		if _, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id, Payload: &v1.Event_AgentExited{
			AgentExited: &v1.AgentExited{ExitCode: -1, Reason: "reopen failed: " + reason}}}); err != nil {
			return err
		}
		if alert, err = d.alertExitTx(tx, a, lastSaid, words, "", -1, 0, "reopen failed: "+reason); err != nil {
			return err
		}
		return tx.RevokeTokens(a.Id)
	})
	if err == nil {
		d.ringMsg(alert)
	}
	return err
}

// parkFailedMove retires an agent whose automatic limit move (meshd's `quota` or `limit reset` reopen) failed to
// launch, marked to be woken at the end of its limit (limitRetiredDetail), and tells its parent (the message to ring).
// It changes nothing and reports false when the reopen was not such a move, or no hold is left to wait for (the exit
// path runs then).
func (d *Daemon) parkFailedMove(tx *store.Tx, a *v1.Agent, r *v1.Reopen, reason string) (bool, *v1.Message, error) {
	if r.GetRequestedBy().GetId() != meshdActor.Id || (r.Why != "quota" && r.Why != "limit reset") || a.SessionId == "" {
		return false, nil, nil
	}
	// One park per limit: a wake's own move (its reason is wakeLimited's) that fails too goes EXITED, as before, so a
	// launch that keeps failing never loops park → wake → park until the reset.
	if r.Reason == wakeReopenReason {
		return false, nil, nil
	}
	if _, gone, _ := parentRetired(tx.Reader, a); gone {
		return false, nil, nil
	}
	until, err := d.limitEnd(tx.Reader, a, tx.Now())
	if err != nil || until.IsZero() {
		return false, nil, err
	}
	if err := d.retireStoppedTx(tx, a, "its move off a usage limit failed: "+reason); err != nil {
		return false, nil, err
	}
	a.StateDetail = limitRetiredDetail(until)
	if err := tx.PutAgent(a); err != nil {
		return false, nil, err
	}
	text := fmt.Sprintf("%s could not be moved to %s (%s). It is parked at its usage limit on %s, its worktree and "+
		"conversation kept, and is resumed on the next model it can run, or at the reset (%s).", a.Name, r.Model, reason,
		a.Model, until.Local().Format("2006-01-02 15:04"))
	told, err := d.noteParentTx(tx, a, "moved", text, false)
	return true, told, err
}

// cancelReopen drops a pending reopen because the agent is being stopped on purpose.
func cancelReopen(tx *store.Tx, a *v1.Agent, reason string) error {
	a.PendingCompaction = nil // a compaction asked for with it goes too
	r := a.PendingReopen
	if r == nil {
		return nil
	}
	a.PendingReopen = nil
	_, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id, Payload: &v1.Event_AgentReopenDropped{
		AgentReopenDropped: &v1.AgentReopenDropped{Reopen: r, Reason: reason}}})
	return err
}

// stopTerminal stops a terminal's process group (SIGTERM, then the host's SIGKILL), waits until it has exited,
// and lets the host forget it.
func (d *Daemon) stopTerminal(ctx context.Context, id string) error {
	api := d.rt.term.API
	if _, err := api.KillTerminal(ctx, connect.NewRequest(&termv1.KillTerminalRequest{Id: id})); err != nil {
		if connect.CodeOf(err) == connect.CodeNotFound {
			return nil
		}
		return err
	}
	deadline := time.Now().Add(StopWait)
	for {
		res, err := api.ListTerminals(ctx, connect.NewRequest(&termv1.ListTerminalsRequest{}))
		if err != nil {
			return err
		}
		exited := true
		for _, t := range res.Msg.Terminals {
			if t.Id == id && !t.Exited {
				exited = false
			}
		}
		if exited {
			break
		}
		if time.Now().After(deadline) {
			return errors.New("its process did not exit")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := api.AckExit(ctx, connect.NewRequest(&termv1.AckExitRequest{Id: id})); err != nil &&
		connect.CodeOf(err) != connect.CodeNotFound {
		return err
	}
	return nil
}

// adoptReopens finishes, at boot, the reopens a daemon died in the middle of: a running terminal labelled with
// the pending reopen is the relaunch (recorded, never started twice); an exited one is the relaunch that died.
// The rest run from the background loop.
func (d *Daemon) adoptReopens(ctx context.Context, terminals []*termv1.Terminal, claimed map[string]bool) error {
	pending, err := d.store.Read(ctx).AgentsWithPendingReopen()
	if err != nil {
		return err
	}
	for _, a := range pending {
		for _, t := range terminals {
			if t.Labels["agent"] != a.Id || t.Labels["reopen"] != a.PendingReopen.Id {
				continue
			}
			claimed[t.Id] = true
			if t.Exited {
				err = d.recordExit(ctx, t.Id, a.Id, t.Labels["reopen"], t.ExitCode, t.Signal, "")
			} else {
				err = d.finishReopen(ctx, a.Id, a.PendingReopen, t.Id, nil)
				if err == nil {
					if t.StartedAt != nil {
						d.rt.guard.seed(a.Id, t.StartedAt.AsTime(), d.now())
					}
					if t.Pid > 0 {
						d.adoptCPUHolder(ctx, a, int(t.Pid), t.PidStartTicks)
					}
				}
				d.log.Info("adopted a reopen's terminal", "agent", a.Name, "terminal", t.Id)
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// reportTask is the task a report of agent a to its parent answers: its current task, which the daemon stamps on the
// report (Message.re). A report that names a task (--re) must name that one: a late or retried report for an older
// task is refused, and so is any report after a done for it, or a second failed (a task or answer since starts the
// work again; a done after a failed goes through). A report that names none is stamped and let through, as every report was before.
func reportTask(r store.Reader, a *v1.Agent, typ v1.MessageType, re string) (string, error) {
	cur, _, err := currentTask(r, a)
	if err != nil || cur == nil {
		if err == nil && re != "" {
			return "", failedPrecondition("you named task %s, but no task was sent to you", re)
		}
		return "", err
	}
	if re == "" {
		return cur.Id, nil
	}
	if re != cur.Id {
		return "", failedPrecondition("your current task is %s (%s), not %s: that report would answer an older task "+
			"(read it with `mesh inbox --id %s`; nothing was sent)", cur.Id, firstLineOf(cur.Body, 60), re, cur.Id)
	}
	sent, err := reportsSinceWork(r, a)
	if err != nil {
		return "", err
	}
	// A done is final: no report follows it. A failed may be followed by a done (the work was finished after
	// all), a plan or a question, not by another failed.
	if sent[v1.MessageType_MESSAGE_TYPE_DONE] || sent[v1.MessageType_MESSAGE_TYPE_FAILED] && typ == v1.MessageType_MESSAGE_TYPE_FAILED {
		last := v1.MessageType_MESSAGE_TYPE_DONE
		if !sent[last] {
			last = v1.MessageType_MESSAGE_TYPE_FAILED
		}
		return "", failedPrecondition("task %s was already reported %s: nothing was sent (a new task or an answer opens it again)",
			cur.Id, strings.ToLower(strings.TrimPrefix(last.String(), "MESSAGE_TYPE_")))
	}
	return cur.Id, nil
}

// reportsSinceWork is the types of the reports an agent sent to its parent since its last task, answer or PR feedback.
func reportsSinceWork(r store.Reader, a *v1.Agent) (map[v1.MessageType]bool, error) {
	msgs, err := r.RunMessages(a.RunId, "", -1) // -1: no limit
	if err != nil {
		return nil, err
	}
	sent := map[v1.MessageType]bool{}
	for _, m := range msgs {
		if foreignMsg(m) {
			continue // another run's message is data: it ends no task, wait or report of this run
		}
		switch {
		case m.ToId == a.Id && (m.Type == v1.MessageType_MESSAGE_TYPE_TASK || m.Type == v1.MessageType_MESSAGE_TYPE_ANSWER):
			clear(sent)
		case m.ToId == a.Id && m.From.GetId() == meshActor.Id && strings.HasPrefix(m.Body, prFeedbackTag):
			clear(sent) // feedback on its PR asks for a new report on the same task (prfeedback.go)
		case m.From.GetId() == a.Id && m.ToId == a.ParentId && isReport(m.Type):
			sent[m.Type] = true
		}
	}
	return sent, nil
}

// agentCatKind is the catalog kind of work an agent's chain is ranked for, as its spawn ranked it: an asker or
// researcher by its role, anyone else by its current `models.efforts` job (which follows the phase).
func agentCatKind(a *v1.Agent) routing.Kind {
	switch a.Role {
	case v1.AgentRole_AGENT_ROLE_RESEARCHER:
		if a.AskerRole == courierRole {
			return roleCatalogKind(courierRole)
		}
		return roleCatalogKind("researcher")
	case v1.AgentRole_AGENT_ROLE_ASKER:
		return roleCatalogKind(askerRole(a.AskerRole))
	}
	return catKindOfJob(a.Job, isReviewer(a))
}

// agentJobKind is the catalog kind an agent's pick for job ranks on: an asker's or researcher's role kind
// (agentCatKind), else the job's own, so a switch or limit move ranks the work the agent does as its spawn did.
func agentJobKind(a *v1.Agent, job string) routing.Kind {
	if a.Role == v1.AgentRole_AGENT_ROLE_ASKER || a.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER {
		return agentCatKind(a)
	}
	return catKindOfJob(job, isReviewer(a))
}

// switchJob is the `models.efforts` job an agent runs after a switch to tier: a build moves to trivial on the
// light tier and back on any other; an asker's stored role is already decided at its spawn (a plain ask at a
// tier above `light` was stored as understand, an explicit lookup as asker), so a switch does not re-derive it.
// A plan, UI work or a review keeps its job.
func switchJob(a *v1.Agent, tier string) string {
	if a.Role == v1.AgentRole_AGENT_ROLE_ASKER {
		a.AskerRole = askerRoleAt(a.AskerRole, tier)
		return roleEffortJob(a.AskerRole)
	}
	if a.Role != v1.AgentRole_AGENT_ROLE_WORKER || (a.Job != "build" && a.Job != "trivial") {
		return a.Job
	}
	return buildJob(a, tier)
}

// agentTierChain is the chain an agent walks on a tier: ranked for its own job (agentCatKind) and its run's mode
// band, as its spawn ranked it, so a limit move or `switch --next` never walks another job's ranking (the build
// ranking puts Claude's Haiku first).
func (d *Daemon) agentTierChain(r store.Reader, a *v1.Agent, tier string) ([]string, string, error) {
	chain, effort, _, err := d.tierChainForBand(r, a.Kind, tier, agentCatKind(a), d.leanFor(r, a.RunId, a.Repo))
	return chain, effort, err
}

// catKindOfJob is the catalog's kind of work for a `models.efforts` job ("" or an unknown job: build,
// or review for a reviewer). Role callers should pass the role's catalog kind when effort job and
// catalog kind differ (asker/understand/researcher share the "research" effort job).
func catKindOfJob(job string, reviewer bool) routing.Kind {
	switch job {
	case "plan":
		return routing.Plan
	case "build_ui":
		return routing.BuildUI
	case "research":
		return routing.Research
	case "understand":
		return routing.Understand
	case "ask", "asker", "lookup":
		return routing.Lookup
	}
	if settings.IsJudgeKind(job) {
		return routing.Kind(job)
	}
	if reviewer || strings.HasPrefix(job, "review") {
		return routing.Review
	}
	return routing.Build
}
