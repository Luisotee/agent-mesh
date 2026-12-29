package daemon

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/copilot"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// ListModelChoices is what every model, effort and CLI picker in the apps offers, worked out here once: each CLI's
// models (the catalog's routes, the CLI's own listing, the chains in the settings and the agent's own model), the
// pool each one draws from, the efforts it takes and why it can't be picked now; what a pick naming no model runs
// on; and which CLI moves the agent may make, by the rules SwitchAgent applies. It writes nothing.
func (d *Daemon) ListModelChoices(ctx context.Context, req *connect.Request[v1.ListModelChoicesRequest]) (*connect.Response[v1.ListModelChoicesResponse], error) {
	m := req.Msg
	actor := auth.ActorFrom(ctx)
	r := d.store.Read(ctx)
	var a *v1.Agent
	if m.Agent != "" {
		var err error
		if a, err = d.FindAgent(r, actor, m.Agent); err != nil {
			return nil, err
		}
	}
	role := m.Role
	switch {
	case a != nil:
		role = ""
	case role == "":
		role = "agent"
	case role != "lead" && role != "worker" && role != "agent":
		return nil, invalid("role %q: one of lead, worker, agent", role)
	}
	var kinds []string
	for _, k := range d.rt.adapters.Kinds() {
		if m.Kind == "" || settings.CanonicalKind(m.Kind) == k {
			kinds = append(kinds, k)
		}
	}
	if len(kinds) == 0 {
		return nil, invalid("kind %q: not a CLI this host knows", m.Kind)
	}
	repo := ""
	if a != nil {
		repo = a.Repo
	} else if strings.TrimSpace(m.Repo) != "" {
		top, err := d.repoTopR(ctx, r, m.Repo)
		if err != nil {
			return nil, err
		}
		repo = top
	}
	// Listings and warm-ups shell out or read caches: outside any transaction, as a spawn does.
	// Only a caller that may act (a root, a worker, a device) warms the quota reads (they record usage samples) or asks
	// for fresh listings; a read-only one gets what is cached.
	acts := false
	switch actor.GetClass() {
	case v1.ActorClass_ACTOR_CLASS_ROOT, v1.ActorClass_ACTOR_CLASS_WORKER, v1.ActorClass_ACTOR_CLASS_DEVICE:
		acts = true
	}
	listed := map[string]choiceListing{}
	for _, k := range kinds {
		listed[k] = d.choiceListing(ctx, k, m.Check && acts)
		if acts {
			d.warmForPick(ctx, k, "", "", "")
		}
	}
	r = d.store.Read(ctx)
	own := d.ownDefaults(r, listed)
	if role == "lead" || a != nil && a.Role == v1.AgentRole_AGENT_ROLE_ROOT && !a.Plain {
		ctx = d.withLeadChain(ctx, r)
	}
	out := &v1.ListModelChoicesResponse{}
	for _, k := range kinds {
		c := &v1.CliModels{Kind: k, Unavailable: d.cliUnavailableReason(k)}
		c.Move, c.MoveNote, c.Busy = d.choiceMove(r, actor, a, k)
		c.Default = d.choiceDefault(ctx, r, a, role, k, repo, own[k])
		c.Models = d.choiceModels(ctx, r, a, k, repo, listed[k])
		// A default on a model that takes no effort (Copilot's auto) runs at none.
		for _, mc := range c.Models {
			if mc.Id == c.Default.Model && len(mc.Efforts) == 0 {
				c.Default.Effort = ""
			}
		}
		out.Clis = append(out.Clis, c)
	}
	return connect.NewResponse(out), nil
}

// agyFamilyRE is an agy id with no effort (`gemini-3.8-flash`, `gemini-helium`): its family.
var agyFamilyRE = regexp.MustCompile(`^gemini-(?:[\d.]+-)?([a-z]+)$`)

// choiceListing is what a CLI lists itself, as a picker offers it (agy by family), and the model it marks as its
// default.
type choiceListing struct {
	ids    []string
	def    string
	costly map[string]bool // OpenCode: a listed model with a price (not free)
}

// shellListings keeps the listings that run a CLI (Codex, Grok Build, Copilot) for an hour, so a picker opened
// again does not wait on the CLI each time; `check` lists again.
var shellListings = struct {
	sync.Mutex
	m map[string]shellListing
}{m: map[string]shellListing{}}

type shellListing struct {
	at  time.Time
	ids []string
	def string
}

const shellListingTTL = time.Hour

func (d *Daemon) choiceListing(ctx context.Context, kind string, fresh bool) choiceListing {
	var out choiceListing
	if d == nil || d.rt == nil || d.rt.adapters == nil {
		return out
	}
	env := d.modelsEnv()
	ad, err := d.rt.adapters.Get(kind)
	if err != nil {
		return out
	}
	switch a := ad.(type) {
	case *agy.Adapter:
		if !d.modelKindInstalled(kind) {
			return out
		}
		bin, _ := d.agyBinary()
		fams, _ := a.ListedFamilies(ctx, bin, env, fresh)
		if len(fams) == 0 && !fresh {
			fams, _ = a.ListedFamilies(ctx, bin, env, true)
		}
		out.ids = fams
	case *opencode.Adapter:
		bin, have := d.opencodeBinary()
		if !have && a.ListModels == nil {
			return out
		}
		listing, err := a.Listing(ctx, bin, d.opencodeBaseEnv())
		if err != nil {
			return out
		}
		out.costly = map[string]bool{}
		costs := opencode.CostClasses(listing)
		for id := range listing {
			free := costs[id] == opencode.CostZero
			// Zen's free models and OpenCode Go's: the pools a person on OpenCode chooses between. Another
			// provider's model (or a priced Zen one) is offered when the catalog or a chain names it.
			if strings.HasPrefix(id, opencodeGoPrefix) || strings.HasPrefix(id, "opencode/") && free {
				out.ids = append(out.ids, id)
			}
			if !free {
				out.costly[id] = true
			}
		}
		sort.Strings(out.ids)
	case *codex.Adapter, *cursor.Adapter, *copilot.Adapter:
		if !d.hasModelListingBinary(kind) {
			return out
		}
		bin := d.rt.cfg.Binaries[kind]
		key := kind + "\x00" + bin
		shellListings.Lock()
		hit, ok := shellListings.m[key]
		shellListings.Unlock()
		if ok && !fresh && d.nowTime().Sub(hit.at) < shellListingTTL {
			return choiceListing{ids: hit.ids, def: hit.def}
		}
		var ids []string
		def := ""
		switch a := ad.(type) {
		case *codex.Adapter:
			ids, err = a.ListedModels(ctx, bin, env)
		case *cursor.Adapter:
			ids, def, err = a.ListedModelsDefault(ctx, bin, env)
		case *copilot.Adapter:
			ids, err = copilot.ListedModels(ctx, bin, env)
		}
		if err != nil {
			// A failed listing keeps the last good one, if any, rather than offering nothing.
			return choiceListing{ids: hit.ids, def: hit.def}
		}
		shellListings.Lock()
		shellListings.m[key] = shellListing{at: d.nowTime(), ids: ids, def: def}
		shellListings.Unlock()
		out.ids, out.def = ids, def
	}
	return out
}

// ownDefaults is what each CLI runs when nothing names a model, as far as the CLI says: its listing's marked
// default (Grok Build), its own setting (Copilot's `model`), else what its newest agent started on no model
// reported (the CLIs whose hooks or transcripts say the model). Empty model when nothing says.
func (d *Daemon) ownDefaults(r store.Reader, listed map[string]choiceListing) map[string]*v1.ModelDefault {
	out := map[string]*v1.ModelDefault{}
	for k, l := range listed {
		switch {
		case l.def != "":
			out[k] = &v1.ModelDefault{Model: l.def, Source: "the CLI's own default"}
		case k == copilot.Kind:
			if m := copilot.DefaultModel(d.modelsEnv()); m != "" {
				out[k] = &v1.ModelDefault{Model: m, Source: "the CLI's own default (its settings)"}
			}
		}
	}
	agents, _ := r.AllAgents()
	newest := map[string]*v1.Agent{}
	for _, a := range agents {
		if a.Model != "" || a.ObservedModel == "" {
			continue
		}
		if cur := newest[a.Kind]; cur == nil || a.GetCreatedAt().AsTime().After(cur.GetCreatedAt().AsTime()) {
			newest[a.Kind] = a
		}
	}
	for k, a := range newest {
		if out[k] == nil {
			out[k] = &v1.ModelDefault{Model: a.ObservedModel, Effort: a.ObservedEffort, Source: "the CLI's own default, as last seen"}
		}
	}
	return out
}

// choiceDefault is what a pick naming no model runs on `kind`: a lead's `leads.chain` entry for it, a worker's tier
// pick (a planner's execution tier), and otherwise (a plain agent, or a pick that names no model) the CLI's own.
func (d *Daemon) choiceDefault(ctx context.Context, r store.Reader, a *v1.Agent, role, kind, repo string, own *v1.ModelDefault) *v1.ModelDefault {
	ownOr := func(effort string) *v1.ModelDefault {
		if own == nil {
			return &v1.ModelDefault{Effort: effort, Source: "the CLI's own default (not known yet)"}
		}
		out := &v1.ModelDefault{Model: own.Model, Effort: own.Effort, Source: own.Source}
		if effort != "" {
			out.Effort = effort
		}
		return out
	}
	isLead := role == "lead" || a != nil && a.Role == v1.AgentRole_AGENT_ROLE_ROOT && !a.Plain
	plain := role == "agent" || a != nil && a.Plain
	switch {
	case isLead:
		runID, account := "", ""
		if a != nil {
			runID, account = a.RunId, a.Account
		}
		if pick := d.leadChoice(ctx, r, runID, repo, kind, "", nil, account, "", ""); pick.OK {
			if pick.Model == "" {
				return ownOr(pick.Effort)
			}
			return &v1.ModelDefault{Model: pick.Model, Effort: pick.Effort, Source: "the lead chain"}
		}
		return ownOr("")
	case plain:
		return ownOr("")
	}
	runID, tier, source := "", "", "the mode's pick"
	if a != nil {
		runID = a.RunId
		if a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING {
			// A planner's automatic pick is what an approve runs: its execution tier, else the mode's pick (never its
			// planning tier).
			if a.ExecTier != "" {
				tier, source = a.ExecTier, "its execution tier ("+a.ExecTier+")"
			}
		} else if tier = phaseRoute(a); tier != "" {
			source = "its tier (" + tier + ")"
		}
	}
	model, effort, tier := d.routeDefault(ctx, r, kind, tier, runID, repo)
	out := &v1.ModelDefault{Model: model, Effort: effort, Source: source}
	if model == "" {
		out = ownOr(effort)
	}
	out.Tier = tier
	return out
}

// routeDefault is a worker's pick on `kind` at `tier` ("" the mode's), as `mesh route` resolves it for the run's or
// the repo's mode and pace; empty when nothing on the CLI fits.
func (d *Daemon) routeDefault(ctx context.Context, r store.Reader, kind, tier, runID, repo string) (model, effort, at string) {
	mode, _ := d.modeFor(r, runID, repo)
	pace, _ := d.paceFor(r, runID, repo)
	ln := lean{mode: mode, band: d.modeBand(r, mode), pace: pace, run: runID}
	p, err := d.routePick(ctx, r, &v1.RouteModelRequest{Job: "worker", Kind: kind, Tier: tier, Repo: repo}, "worker", runID, repo, ln)
	if err != nil || p.Kind != kind {
		return "", "", ""
	}
	return p.Model, p.Effort, p.Tier
}

// choiceMove is how the agent would move to `kind`, by the rules SwitchAgent applies (switchTargetKind,
// switchKindRefusal, switchRoot, switchExecuting, handOver); a new agent starts on any CLI.
func (d *Daemon) choiceMove(r store.Reader, actor *v1.Actor, a *v1.Agent, kind string) (v1.ModelMove, string, bool) {
	if a == nil || kind == a.Kind {
		return v1.ModelMove_MODEL_MOVE_SAME, "", false
	}
	refused := func(format string, args ...any) (v1.ModelMove, string, bool) {
		return v1.ModelMove_MODEL_MOVE_REFUSED, fmt.Sprintf(format, args...), false
	}
	name := cliLabel(kind)
	if err := mayMove(actor, a, "switch"); err != nil {
		return refused("%s", errMessage(err))
	}
	if a.RemoteId != "" {
		return refused("%s runs on another host: switch it to another CLI in its host's own run", a.Name)
	}
	if err := switchKindRefusal(a); err != nil {
		return refused("%s", errMessage(err))
	}
	busy := !stopped(a) && !atPrompt(a.State)
	if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
		if a.Bridge || isAdopted(a) {
			return refused("the run's root is your own %s session: it cannot move to another CLI", cliLabel(a.Kind))
		}
		if busy {
			return refused("%s is mid-turn: it can move to %s once its turn ends", a.Name, name)
		}
		return v1.ModelMove_MODEL_MOVE_LEAD, fmt.Sprintf("The lead restarts on %s and rebuilds from the run's notes: workers, mail and notes carry over. Its conversation and any half-typed message stay behind.", name), false
	}
	if stopped(a) {
		return refused("%s has stopped: resume it on its own CLI first, then move it", a.Name)
	}
	now := ""
	if busy {
		now = fmt.Sprintf(" %s is mid-turn: moving now stops its turn and commits its tracked changes as a WIP commit for the successor.", a.Name)
	}
	// The cheap refusals of handOver and switchExecuting, said up front; a dirty worktree is left to the switch (a git
	// call per open), which refuses with the files.
	if a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING && !busy {
		if rep, err := lastReport(r, a); err == nil && (rep == nil || rep.Type != v1.MessageType_MESSAGE_TYPE_PLAN) {
			return refused("%s has no plan to hand over yet: it can move to %s once it has sent one", a.Name, name)
		}
		if a.ExecutorId != "" {
			if ex, err := r.GetAgent(a.ExecutorId); err == nil && !stopped(ex) {
				return refused("%s already handed its plan to %s, which is still running", a.Name, ex.Name)
			}
		}
	} else if hs, err := helpersOf(r, a); err == nil && len(hs) > 0 && !busy {
		// Moving now (busy) retires the helpers with it (handOverStopped); at its prompt the switch waits for them.
		return refused("%s still has %d helper(s) running (reviewers or askers): it can move once they finish", a.Name, len(hs))
	}
	if a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING && !busy {
		return v1.ModelMove_MODEL_MOVE_HANDOVER, fmt.Sprintf("A new worker on %s carries out %s's plan; %s stays to answer its questions.", name, a.Name, a.Name), false
	}
	return v1.ModelMove_MODEL_MOVE_HANDOVER, fmt.Sprintf("A new worker on %s takes over %s's work from its branch head, and %s retires.%s", name, a.Name, a.Name, now), busy
}

// choiceModels is every model offered on `kind`, once each: the catalog's routes, the CLI's listing, the models the
// chains in the settings name, OpenCode Go's on Claude when the host has the Go key, and the agent's own.
func (d *Daemon) choiceModels(ctx context.Context, r store.Reader, a *v1.Agent, kind, repo string, l choiceListing) []*v1.ModelChoice {
	type src struct {
		catKey string
		listed bool
	}
	ids := map[string]*src{}
	var order []string
	add := func(id, catKey string, listed bool) {
		id = strings.TrimSpace(id)
		if id == "" || kind == opencode.Kind && id == opencode.FreeFamily {
			return
		}
		// agy runs a family: a full id (a catalog route `gemini-3.8-flash`, an agent's `gemini-4-neon-high`) is the
		// family it lists, offered once.
		if kind == agy.Kind {
			if m := agyFamilyRE.FindStringSubmatch(id); m != nil {
				id = m[1]
			} else if fam, ok := agy.ModelFamily(id); ok {
				id = fam
			}
		}
		if s, ok := ids[id]; ok {
			s.listed = s.listed || listed
			if s.catKey == "" {
				s.catKey = catKey
			}
			return
		}
		ids[id] = &src{catKey: catKey, listed: listed}
		order = append(order, id)
	}
	if kind == copilot.Kind {
		add(copilot.AutoModel, "", true)
	}
	for _, id := range l.ids {
		add(id, "", true)
	}
	cat := d.catalog(r)
	keys := make([]string, 0, len(cat))
	for k := range cat {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		add(cat[k].Routes[kind].ID, k, false)
	}
	if kind == claude.Kind {
		if _, err := d.goKey(); err == nil {
			for _, id := range d.choiceListing(ctx, opencode.Kind, false).ids {
				if strings.HasPrefix(id, opencodeGoPrefix) {
					add(id, "", false)
				}
			}
		}
	}
	for _, id := range d.chainModels(r, kind) {
		add(id, "", false)
	}
	if a != nil && a.Kind == kind {
		add(a.Model, "", false)
	}
	// The catalog's key for a listed id, so its pool is found (agy lists families, which are the catalog's keys).
	for id, s := range ids {
		if s.catKey == "" {
			if _, ok := cat[id]; ok && cat[id].Routes[kind].ID != "" {
				s.catKey = id
			}
		}
	}
	freeOff := d.freeOffFor(r, kind, repo)
	if a != nil {
		freeOff = d.freeOffAgent(r, a)
	}
	listedAny := len(l.ids) > 0
	offered := d.offeredEfforts(ctx, false)
	views := d.localViews()
	localModelsCount := 0
	seenLocalChoice := map[string]bool{}
	for _, v := range views {
		if v.off {
			continue
		}
		for mid := range v.models {
			if !seenLocalChoice[mid] {
				seenLocalChoice[mid] = true
				localModelsCount++
			}
		}
	}
	var hostGPUs []gpuMem
	if localModelsCount >= 2 {
		hostGPUs = d.cachedHostGPUs(ctx, views)
	}
	out := make([]*v1.ModelChoice, 0, len(order))
	for _, id := range order {
		s := ids[id]
		c := &v1.ModelChoice{Id: id, Listed: s.listed || !listedAny, Pool: d.choicePool(r, kind, id, s.catKey, l)}
		if kind == copilot.Kind && id == copilot.AutoModel {
			c.Note = "Copilot picks a model for each prompt"
		} else {
			c.Efforts = d.levelsOffered(r, offered, kind, id)
			// An OpenCode model listed with no variants takes no effort (it runs on its own); only a model no listing
			// names is offered every level.
			if len(c.Efforts) == 0 && !(kind == opencode.Kind && opencodeListed(offered[opencode.Kind], id)) {
				c.Efforts = slices.Clone(settings.Efforts)
			}
		}
		if localModelsCount >= 2 && isLocalModel(id) && c.Note == "" {
			c.Note = d.localChoiceNote(id, views, hostGPUs)
		}
		c.WhyNot = d.choiceWhyNot(r, kind, id, repo, freeOff)
		if c.WhyNot == "" && a != nil && a.Kind == kind {
			if err := d.ledRefusal(r, a, id); err != nil {
				c.WhyNot = errMessage(err)
			}
		}
		if c.WhyNot == "" {
			if until := d.heldUntil(r, a, kind, id); !until.IsZero() {
				c.Note = withNote("at its limit until "+holdWhen(until, d.nowTime()), c.Note)
			}
		}
		out = append(out, c)
	}
	return out
}

// heldUntil is when a model at its limit on every login it could run on is back, zero when one has quota. For an agent
// already on that CLI only its own login counts: a pick of a model keeps it there.
func (d *Daemon) heldUntil(r store.Reader, a *v1.Agent, kind, id string) time.Time {
	accounts := []string{""}
	if a != nil && a.Kind == kind {
		accounts = []string{a.Account}
	} else if all := d.accountTryOrder(r, kind, id, ""); len(all) > 0 {
		accounts = all
	}
	var soonest time.Time
	for _, account := range accounts {
		until, _ := d.entryHold(r, kind, account, id, d.nowTime())
		if until.IsZero() {
			return time.Time{}
		}
		if soonest.IsZero() || until.Before(soonest) {
			soonest = until
		}
	}
	return soonest
}

// localChoiceNote is a short developer-facing residency tag on local model choices when 2+ local models exist.
func (d *Daemon) localChoiceNote(id string, views []localView, gpus []gpuMem) string {
	if d.isModelHot(id) {
		return "loaded"
	}
	for _, v := range d.localEnginesOf(id) {
		if v.off {
			continue
		}
		if v.waking || v.loading {
			return "loading"
		}
		if peers := poolPeers(v.name, views, gpus); len(peers) > 0 {
			names := make([]string, 0, len(peers))
			for _, p := range peers {
				names = append(names, p.name)
			}
			return "asleep · swaps with " + strings.Join(names, ", ")
		}
		return "asleep"
	}
	return ""
}

// chainModels is every model the settings' chains name for a CLI: its tiers, the roles and the lead chain.
func (d *Daemon) chainModels(r store.Reader, kind string) []string {
	var out []string
	for _, key := range d.schema.Keys("") {
		tier := strings.HasPrefix(key, "tiers."+kind+".") && strings.HasSuffix(key, ".model")
		role := strings.HasPrefix(key, "roles.") && strings.HasSuffix(key, "."+kind+".model")
		if !tier && !role {
			continue
		}
		v, err := d.Setting(r, key)
		if err != nil {
			continue
		}
		items, _ := v.([]any)
		for _, it := range items {
			if s, _ := it.(string); s != "" {
				out = append(out, s)
			}
		}
	}
	// The lead chain as set: an unset one is ranked from the catalog, whose models are offered already.
	if v, err := d.Setting(r, "leads.chain"); err == nil {
		chain, _ := settings.ParseLeadChain(v)
		for _, e := range chain {
			if e.Kind == kind && e.Model != "" {
				out = append(out, e.Model)
			}
		}
	}
	return out
}

// choicePool names the pool a model's use is drawn from: a local engine, OpenCode Go, OpenCode's free or paid Zen
// models (or another provider OpenCode reaches), else the CLI's plan and, when the plan meters pools apart, the pool
// the model is in.
func (d *Daemon) choicePool(r store.Reader, kind, id, catKey string, l choiceListing) string {
	switch {
	case isLocalModel(id):
		return "Local engine"
	case strings.HasPrefix(id, opencodeGoPrefix):
		return "OpenCode Go"
	case kind == opencode.Kind && strings.HasPrefix(id, "opencode/"):
		// Free when OpenCode lists it at no cost; one it doesn't list is free only by its `-free` name.
		if l.costly[id] || !slices.Contains(l.ids, id) && !strings.HasSuffix(id, "-free") {
			return "OpenCode Zen (pay per use)"
		}
		return "OpenCode free"
	case kind == opencode.Kind && strings.Contains(id, "/"):
		return id[:strings.Index(id, "/")]
	}
	plan, ok := d.appliedPlans()[kind][d.planIDFrom(r, kind)]
	if !ok {
		return cliLabel(kind)
	}
	for _, p := range plan.Pools {
		if catKey != "" && slices.Contains(p.Models, catKey) {
			return plan.Label + " · " + p.Name
		}
	}
	return plan.Label
}

// choiceWhyNot is why a pick of the model would be refused now, in the switch's own words, or "".
func (d *Daemon) choiceWhyNot(r store.Reader, kind, id, repo, freeOff string) string {
	if !d.goAllowed(r, id) {
		return errMessage(d.goRefusal(id))
	}
	if why := d.localDownReason(id); why != "" {
		return why
	}
	if ok, why := d.pickAllowed(r, kind, id); !ok {
		return why
	}
	if freeOff != "" {
		if err := d.checkNotFree(repo, freeOff, id); err != nil {
			return errMessage(err)
		}
	}
	if err := d.catalogReserveCheck(r, "", kind, id, ""); err != nil {
		return errMessage(err)
	}
	return ""
}

// opencodeListed reports whether OpenCode's listing names the model, looked up as levelsOffered does (its full id,
// else the part after the provider): a listed model with no variants takes no effort.
func opencodeListed(byModel map[string][]string, id string) bool {
	if _, ok := byModel[id]; ok {
		return true
	}
	if i := strings.LastIndex(id, "/"); i >= 0 {
		_, ok := byModel[id[i+1:]]
		return ok
	}
	return false
}
