package daemon

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// reviewerPick is one reviewer of a round: its CLI, the model it runs on and that model's family (family.go). A
// round has at most one reviewer of a family, so two reviewers are two independent opinions. Model is the model
// the pick resolved to at the round's tier ("" when none could be told); pinned says it is passed to the spawn (a
// slot named it, or the first model of the chain was the author's family or one already in the round) instead of
// the spawn walking the tier's chain itself.
type reviewerPick struct {
	Kind, Model, Family string
	pinned              bool
	fromChain           bool       // the model came from the tier's chain (not a profile or a `kind:model` name)
	note                string     // why this pick is not the slot's own model ("" when it is)
	wait                peakChoice // the limit this pick waits for, when nothing of its slot can start now
	// A slot entry `@<profile>` (or `kind:@<profile>`) names a profile: it sets the kind and tier class, and its
	// chain's first model, review effort and MCP servers are this pick's.
	Profile, Tier, Effort string
}

func newPick(kind, model string, pinned bool) reviewerPick {
	return reviewerPick{Kind: kind, Model: model, Family: modelFamily(kind, model), pinned: pinned}
}

// chainPick is a pick from the tier's chain: it keeps its tier on the agent record when its model is pinned.
func chainPick(kind, model string, pinned bool) reviewerPick {
	p := newPick(kind, model, pinned)
	p.fromChain = true
	return p
}

// reviewKey names a reviewer of a round for a retry of the round: its CLI and its family.
func reviewKey(kind, model string) string { return kind + "|" + modelFamily(kind, model) }

func (p reviewerPick) key() string { return p.Kind + "|" + p.Family }

// profileEntry reports whether a slot entry is a profile: `@name`, or a kind whose model part is `@name`.
func profileEntry(kind, model string) bool {
	return strings.HasPrefix(kind, "@") || strings.HasPrefix(model, "@")
}

// splitSlot splits a slot's entry: `kind`, or `kind:model` to name the model (`opencode:opencode/hy4-flash-free`).
func splitSlot(entry string) (kind, model string) {
	kind, model, _ = strings.Cut(entry, ":")
	return kind, model
}

var slugUnsafe = regexp.MustCompile(`[^a-z0-9-]+`)

// pickTags names each pick of a round in the slug and the mutation ids of its reviewer: the kind, and the family
// too when the round has two of a kind, so a single OpenCode reviewer keeps the name it always had.
func pickTags(picks []reviewerPick) []string {
	n := map[string]int{}
	for _, p := range picks {
		n[p.Kind]++
	}
	out := make([]string, len(picks))
	for i, p := range picks {
		out[i] = p.Kind
		if n[p.Kind] > 1 {
			out[i] += "-" + strings.Trim(slugUnsafe.ReplaceAllString(p.Family, "-"), "-")
		}
	}
	return out
}

// reviewerAuthor is the CLI and model that wrote a PR ("" kind: unknown).
type reviewerAuthor struct{ Kind, Model string }

func (a reviewerAuthor) family() string {
	if a.Kind == "" {
		return ""
	}
	return modelFamily(a.Kind, a.Model)
}

// reviewAuthor is who wrote the PR (prAuthorAgent), or the asking worker itself when no worker's branch says whose
// the PR is: a worker is let ask rounds only on its own PR (`workerGuard`), including one from a branch of its run
// it made a worktree for, which no agent's branch names.
func (d *Daemon) reviewAuthor(ctx context.Context, r store.Reader, actor *v1.Actor, top, headRef string) reviewerAuthor {
	a := d.prAuthorAgent(ctx, r, top, headRef)
	if a == nil {
		a = d.selfWorker(r, actor)
	}
	if a == nil {
		return reviewerAuthor{}
	}
	model, _, _ := target(a) // what it runs on once a pending reopen is done
	return reviewerAuthor{Kind: a.Kind, Model: orDefault(model, a.Model)}
}

// reviewerModel is the model a reviewer of the kind starts on at the tier: the spawn's own walk of the tier's chain
// (pickChain, then holds and reserves, firstFree), without the models `skip` names. "" when none can be told (no
// tier, a tier the kind lacks, or every model skipped).
// The bool reports the chain itself unusable (pickChain refused it, e.g. every model filtered out): a slot
// must fall through to its next entry then, not spawn the CLI's default model on an empty pick.
// ln presets the mode's band and the pace on the computed tier chain (a zero lean leaves the rank to the
// host's, as in rankedCandidates).
func (d *Daemon) reviewerModel(r store.Reader, kind, tier, top, freeOff, job string, skip func(model string) bool, ln lean) (string, bool) {
	if tier == "" {
		return "", false
	}
	chain, effort, _, err := d.pickChainEfforts(r, top, freeOff, kind, tier, true, job, ln, catKindOfJob(job, true))
	if err != nil {
		return "", true
	}
	if e, err := d.reviewEffort(r, kind, tier, false); err == nil && e != "" {
		effort = e
	}
	if skip != nil {
		kept := make([]string, 0, len(chain))
		for _, m := range chain {
			if !skip(m) {
				kept = append(kept, m)
			}
		}
		chain = kept
	}
	if len(chain) == 0 {
		return "", false
	}
	pace := d.resolvePace(r, ln.pace)
	if routing.CostFirst(pace) {
		kept, w := d.patientChain(r, kind, chain, "", &patientJob{kind: routing.Review, level: d.patientLevel(r, kind, tier)}, pace == routing.PacePatient, ln.run)
		if len(kept) > 0 {
			chain = kept
		} else if len(w.yielded) > 0 {
			return "", true // only a local slot a patient run waits for was left: this slot defers to its next entry
		} else if w.waiting() && ln.pace == routing.PacePatient {
			return w.local, false // a patient round waits for this local slot (roundPeak queues it, patientPickWait)
		}
	} else if pace == routing.PaceNormal {
		// A free pool left to a cost-first run on its OpenCode account is passed over here too; a slot with no
		// other model falls through to its next entry.
		chain = d.normalYieldChain(r, kind, chain, "", ln.run, d.now())
		if len(chain) == 0 {
			return "", true
		}
	}
	if chain = d.orderYieldChain(r, kind, chain, ln.run); len(chain) == 0 {
		return "", true // only local models were left, and a run before this one in `local.order` keeps them
	}
	// A review has other entries to fall to, so it never takes the held or spent pair freed first (as work does): the
	// first model of the walk that some account can start now, else this kind is unusable and the slot moves on.
	rejected := false
	for len(chain) > 0 {
		m := d.firstFreeJobAs(pace == routing.PacePatient, r, kind, effort, chain, true, job, "").Model
		if m == "" {
			return "", rejected // nothing launchable at all is as it was; one that was refused here leaves the kind unusable
		}
		eff := effort
		if kind == agy.Kind && job != "" {
			eff, _ = d.jobEffortAt(context.Background(), r, kind, m, job, d.levelOfRoute(r, kind, tier), "", effort, "", ln.mode) // the run's mode, at the slot's level
		}
		if _, why := d.usableAccount(r, ln.run, kind, m, eff, true, ""); why == "" {
			return m, false
		}
		if d.patientPickWait(r, ln, kind, m).ok() {
			return m, false // a patient round waits for this free model's reset (roundPeak queues it)
		}
		rejected = true
		chain = slices.DeleteFunc(slices.Clone(chain), func(x string) bool { return x == m })
	}
	return "", true
}

// reviewRating is the catalog's review rating of the route a CLI runs a model on (kind and route id), with the
// route's `fit_delta` for review. rated is false when the catalog has no route for that model on that CLI or no
// review cell for it: a pick then counts as equal to the band of the job it is taken for (reviewStrength), so a
// missing rating never lets a later entry jump an earlier one.
func (d *Daemon) reviewRating(r store.Reader, kind, model string) (level routing.Level, rated bool) {
	level, rated, _ = d.catalogRating(r, kind, model, routing.Review)
	return level, rated
}

// catalogRating is the catalog's rating of the route a CLI runs a model on for a kind of work, with the route's
// `fit_delta`. found is false when the catalog has no route for that model on that CLI; rated is false when it has
// one but no cell for the kind (or one with an unknown rating).
func (d *Daemon) catalogRating(r store.Reader, kind, model string, ck routing.Kind) (level routing.Level, rated, found bool) {
	return ratingIn(d.catalog(r), kind, model, ck)
}

// ratingIn is catalogRating over a catalog already fetched, for a caller that asks about many routes.
func ratingIn(cat map[string]settings.CatalogModel, kind, model string, ck routing.Kind) (level routing.Level, rated, found bool) {
	for _, m := range cat {
		rt, ok := m.Routes[kind]
		if !ok || rt.ID != model {
			continue
		}
		cell, has := m.Fit[string(ck)]
		if !has {
			return routing.Light, false, true
		}
		level, ok := ratingLevel(cell.Rating)
		if !ok {
			return routing.Light, false, true
		}
		if dv, ok := rt.FitDelta[string(ck)]; ok {
			level += routing.Level(dv)
			if level < routing.Unsuitable {
				level = routing.Unsuitable
			}
			if level > routing.Strong {
				level = routing.Strong
			}
		}
		return level, true, true
	}
	return routing.Light, false, false
}

// ratingLevel maps a catalog review rating to a level; false for an empty or unknown rating, which counts as
// unrated like a missing cell.
func ratingLevel(s string) (routing.Level, bool) {
	switch s {
	case "unsuitable":
		return routing.Unsuitable, true
	case "light":
		return routing.Light, true
	case "mid":
		return routing.Mid, true
	case "strong":
		return routing.Strong, true
	}
	return routing.Light, false
}

// capLevel caps a review rating at the level of the job it is taken for: at a mid-tier job a strong model counts
// no stronger than a mid one, so a routine round keeps taking the cheaper other-family pick.
func capLevel(l, level routing.Level) routing.Level {
	if l > level {
		return level
	}
	return l
}

// reviewStrength is a model's review strength for a job at level: its capped catalog rating, or level itself when
// the catalog doesn't rate it (an unrated entry sits at the band of the job and is never displaced over a missing
// rating).
func (d *Daemon) reviewStrength(r store.Reader, kind, model string, level routing.Level) routing.Level {
	l, _ := d.reviewStrengthLabel(r, kind, model, level)
	return l
}

// reviewStrengthLabel is reviewStrength with the label the notes use: "review strong" (the capped rating) or
// "unrated, counted strong" for a model the catalog does not rate.
func (d *Daemon) reviewStrengthLabel(r store.Reader, kind, model string, level routing.Level) (routing.Level, string) {
	l, rated := d.reviewRating(r, kind, model)
	if !rated {
		return level, fmt.Sprintf("unrated, counted %s", level)
	}
	c := capLevel(l, level)
	return c, "review " + c.String()
}

// resolvePickBand is the reviewer of a CLI at the tier whose family is not in `taken` (the round's, so far): the
// spawn's own pick when its family is new and not the author's, else the first model of the chain that is. When only
// the author's family is left it is still the pick (a fresh session; another family only swaps for it at equal or
// greater review strength, and the slot defers this pick when it has another entry), on a model other than the
// author's own when the chain has one. false: nothing of this CLI adds a family.
// A lean presets the band and pace on the tier chain, and its run is the run whose reserve setting applies (a zero lean leaves the host's).
func (d *Daemon) resolvePickBand(r store.Reader, kind, tier, top, off, job string, taken map[string]bool, author reviewerAuthor, ln lean) (reviewerPick, bool) {
	af := author.family()
	m0, unusable := d.reviewerModel(r, kind, tier, top, off, job, nil, ln)
	if m0 == "" && unusable {
		return reviewerPick{}, false // the chain is refused (e.g. every model filtered): this CLI is not the pick
	}
	f0 := modelFamily(kind, m0)
	if m0 == "" {
		return chainPick(kind, "", false), !taken[f0]
	}
	if !taken[f0] && f0 != af {
		return chainPick(kind, m0, false), true
	}
	other := func(m string) bool { f := modelFamily(kind, m); return taken[f] || f == af }
	offPeak := func(m string) bool { return other(m) || d.peakOf(r, kind, m).ok() }
	if m1, _ := d.reviewerModel(r, kind, tier, top, off, job, offPeak, ln); m1 != "" {
		// A swap away from a family the round already has stays as it is; a swap away from the author's
		// family only when the other family is at least as strong for review at the job's band.
		if taken[f0] || d.reviewStrength(r, kind, m1, levelOfTier(tier)) >= d.reviewStrength(r, kind, m0, levelOfTier(tier)) {
			return chainPick(kind, m1, true), true
		}
	}
	if taken[f0] {
		// A second family only in its peak window is still a pick: the slot ranks it last, and the round waits.
		if m1, _ := d.reviewerModel(r, kind, tier, top, off, job, other, ln); m1 != "" {
			return chainPick(kind, m1, true), true
		}
		// The round has the chain's first family; the author's own family may still be left in it, on a model of
		// the author's own other than the author's.
		if af != "" && !taken[af] {
			if m3, _ := d.reviewerModel(r, kind, tier, top, off, job, func(m string) bool { return m == author.Model || modelFamily(kind, m) != af }, ln); m3 != "" {
				return chainPick(kind, m3, true), true
			}
		}
		return reviewerPick{}, false
	}
	if kind != author.Kind || m0 != author.Model {
		return chainPick(kind, m0, false), true
	}
	if m2, _ := d.reviewerModel(r, kind, tier, top, off, job, func(m string) bool { return m == author.Model }, ln); m2 != "" {
		// Another model of the same family is a fresh session; another family only swaps
		// for the author's own model when it is at least as strong for review.
		if modelFamily(kind, m2) == f0 || d.reviewStrength(r, kind, m2, levelOfTier(tier)) >= d.reviewStrength(r, kind, m0, levelOfTier(tier)) {
			return chainPick(kind, m2, true), true
		}
	}
	return chainPick(kind, m0, false), true
}

// profilePick is a slot's `@profile`: the profile's kind, its chain's first model (allowed, not held: a named model's
// checks), its review effort and its MCP servers. why says what is wrong with it, "" when it is fine.
func (d *Daemon) profilePick(r store.Reader, kind, key, top, off, run string) (reviewerPick, string) {
	if strings.HasPrefix(kind, "@") {
		kind = "" // a bare `@profile`: the kind is the profile's own, not `@name`
	}
	rt, err := d.resolveRoute(r, kind, key)
	if err != nil {
		var ce *connect.Error
		if errors.As(err, &ce) {
			return reviewerPick{}, ce.Message()
		}
		return reviewerPick{}, err.Error()
	}
	if reason := d.cliSkipReason(rt.Kind); reason != "" {
		return reviewerPick{}, rt.Kind + " is " + reason
	}
	if len(rt.Chain) == 0 || rt.Chain[0] == "" {
		// No explicit model: the profile's base tier, computed from the catalog (or its pin).
		chain, _, _, err := d.tierChainFor(r, rt.Kind, rt.Tier, routing.Review)
		if err != nil {
			return reviewerPick{}, err.Error()
		}
		rt.Chain = chain
	}
	if len(rt.Chain) == 0 || rt.Chain[0] == "" {
		return reviewerPick{}, key + " names no model"
	}
	p, why := d.pinnedPick(r, rt.Kind, rt.Chain[0], top, off, run, false, false)
	if why != "" {
		return reviewerPick{}, why
	}
	p.Profile, p.Tier, p.Effort = rt.Profile, rt.Tier, rt.ReviewEffort
	if p.Effort == "" {
		p.Effort = rt.Effort
	}
	return p, ""
}

// pinnedPick is a slot's `kind:model`: the named model, if the host allows it, the repo may use it and some account
// can start it now (not held, offered, not at its reserve).
// The second result is why not, "" when it is fine: a held model is passed over, so the slot's walk tries its next
// entry (the cheap paid Go model only where the chain itself reaches it).
// patient applies a patient round's slot rule to a local model: an idle agent of another pace does not hold it
// (localBusyAs), as the patient ranking and patientPickWait count it.
func (d *Daemon) pinnedPick(r store.Reader, kind, model, top, freeOff, run string, patient, asked bool) (reviewerPick, string) {
	if !d.goAllowed(r, model) {
		return reviewerPick{}, model + " is an OpenCode Go model the host doesn't allow (opencode.go_models)"
	}
	if freeOff != "" && kind == "opencode" {
		if err := d.checkNotFree(top, freeOff, model); err != nil {
			return reviewerPick{}, model + " is a free model its repo keeps code from (repos.no_free_models)"
		}
	}
	if err := d.checkAvoidExplicit(r, kind, model); err != nil {
		return reviewerPick{}, lineOf(err.Error())
	}
	if kind == agy.Kind && d.agyNoneListsAnyEffort(r, model, "") {
		// A named agy model no account here lists at any effort is passed over with the reason (the slot's walk moves
		// on). The effort it launches at is decided later, so an effort-level miss is caught at launch, not here.
		return reviewerPick{}, fmt.Sprintf("%s is not listed by agy on any account here", model)
	}
	// A local model whose engine can't take a reviewer now (busy, loading, GPU-held, off) is passed over with the
	// engine's reason; a patient round may wait for it (patientPickWait). One the caller asked for by name (asked) is
	// refused only for an engine that is off or down, as a spawn naming it is: a full engine is a turn to wait for.
	if d.isLocal(kind, model) {
		why := d.localUnavailableAs(r, model, "", patient)
		if asked {
			why = d.localDownReason(model)
		}
		if why != "" {
			return reviewerPick{}, model + " on " + kind + ": " + why
		}
	}
	// Usable on some account, not merely unheld on one: a model held where the launch would put it (or whose agy
	// listing the other account doesn't offer, or at its reserve) is passed over, so the slot's walk tries its next entry.
	if _, why := d.usableAccount(r, run, kind, model, "", true, ""); why != "" {
		return reviewerPick{}, why
	}
	return newPick(kind, model, true), ""
}
