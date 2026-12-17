package daemon

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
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
	fromChain           bool   // the model came from the tier's chain (not a profile or a `kind:model` name)
	note                string // why this pick is not the slot's own model ("" when it is)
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
// band presets the mode's band on the computed tier chain ("" leaves the rank to the host mode's band).
func (d *Daemon) reviewerModel(r store.Reader, kind, tier, top, freeOff, job string, skip func(model string) bool, band string) (string, bool) {
	if tier == "" {
		return "", false
	}
	chain, effort, _, err := d.pickChainEfforts(r, top, freeOff, kind, tier, true, job, band, catKindOfJob(job, true))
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
	return d.firstFreeJob(r, kind, effort, chain, true, job, "").Model, false
}

// resolvePick is the reviewer of a CLI at the tier whose family is not in `taken` (the round's, so far): the
// spawn's own pick when its family is new and not the author's, else the first model of the chain that is. When only
// the author's family is left it is still the pick (a fresh session; the slot already moved the author's named
// models last and defers this pick when the slot has another entry), on a model other than the author's own when
// the chain has one. false: nothing of this CLI adds a family.
func (d *Daemon) resolvePick(r store.Reader, kind, tier, top, off, job string, taken map[string]bool, author reviewerAuthor) (reviewerPick, bool) {
	return d.resolvePickBand(r, kind, tier, top, off, job, taken, author, "")
}

// resolvePickBand is resolvePick with the mode's band preset on the tier chain ("" as in resolvePick).
func (d *Daemon) resolvePickBand(r store.Reader, kind, tier, top, off, job string, taken map[string]bool, author reviewerAuthor, band string) (reviewerPick, bool) {
	af := author.family()
	m0, unusable := d.reviewerModel(r, kind, tier, top, off, job, nil, band)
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
	if m1, _ := d.reviewerModel(r, kind, tier, top, off, job, offPeak, band); m1 != "" {
		return chainPick(kind, m1, true), true
	}
	if taken[f0] {
		// A second family only in its peak window is still a pick: the slot ranks it last, and the round waits.
		if m1, _ := d.reviewerModel(r, kind, tier, top, off, job, other, band); m1 != "" {
			return chainPick(kind, m1, true), true
		}
		// The round has the chain's first family; the author's own family may still be left in it, on a model of
		// the author's own other than the author's.
		if af != "" && !taken[af] {
			if m3, _ := d.reviewerModel(r, kind, tier, top, off, job, func(m string) bool { return m == author.Model || modelFamily(kind, m) != af }, band); m3 != "" {
				return chainPick(kind, m3, true), true
			}
		}
		return reviewerPick{}, false
	}
	if kind != author.Kind || m0 != author.Model {
		return chainPick(kind, m0, false), true
	}
	if m2, _ := d.reviewerModel(r, kind, tier, top, off, job, func(m string) bool { return m == author.Model }, band); m2 != "" {
		return chainPick(kind, m2, true), true
	}
	return chainPick(kind, m0, false), true
}

// profilePick is a slot's `@profile`: the profile's kind, its chain's first model (allowed, not held: a named model's
// checks), its review effort and its MCP servers. why says what is wrong with it, "" when it is fine.
func (d *Daemon) profilePick(r store.Reader, kind, key, top, off string) (reviewerPick, string) {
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
	p, why := d.pinnedPick(r, rt.Kind, rt.Chain[0], top, off)
	if why != "" {
		return reviewerPick{}, why
	}
	p.Profile, p.Tier, p.Effort = rt.Profile, rt.Tier, rt.ReviewEffort
	if p.Effort == "" {
		p.Effort = rt.Effort
	}
	return p, ""
}

// pinnedPick is a slot's `kind:model`: the named model, if the host allows it, the repo may use it and it is not held.
// The second result is why not, "" when it is fine: a held model is passed over, so the slot's walk tries its next
// entry (the cheap paid Go model only where the chain itself reaches it).
func (d *Daemon) pinnedPick(r store.Reader, kind, model, top, freeOff string) (reviewerPick, string) {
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
	now := d.now()
	if until, err := d.anyAccountFree(r, kind, model, now); err == nil && !until.IsZero() {
		return reviewerPick{}, model + " is held until " + until.UTC().Format("2006-01-02T15:04:05Z")
	}
	return newPick(kind, model, true), ""
}
