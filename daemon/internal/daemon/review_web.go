package daemon

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// webCourierHow is the How of a round's member that is a web app's courier (`addCourierMember`, a slot's courier).
const webCourierHow = "web app courier"

// placeWebSlot gives a web app's courier a slot of a review round when the app ranks first for it: its best candidate
// (webAppBest) rates at least the weakest CLI pick's strength. It replaces the weakest pick (ties go to the app: its
// quota is its own) and returns the slot index. false: no app wins a slot, and the round is as it was.
func (d *Daemon) placeWebSlot(ctx context.Context, r store.Reader, actor *v1.Actor, top string, pr *prInfo, tier string, author reviewerAuthor, picks []reviewerPick) (int, reviewerPick, bool) {
	if len(picks) == 0 {
		return 0, reviewerPick{}, false
	}
	lvl := levelOfTier(tier)
	weak, weakStrength := 0, routing.Level(0)
	for i, p := range picks {
		if s := d.reviewStrength(r, p.Kind, p.Model, lvl); i == 0 || s < weakStrength {
			weak, weakStrength = i, s
		}
	}
	taken := map[string]bool{} // the families the round keeps: the replaced pick's own family is free again
	for i, p := range picks {
		if i != weak {
			taken[p.Family] = true
		}
	}
	best, bestLevel, ok := d.webAppBest(ctx, r, actor, top, pr, tier, author, taken)
	if !ok || bestLevel < weakStrength {
		return 0, reviewerPick{}, false
	}
	return weak, best, true
}

// webAppBest is the web app's best candidate for one review slot: the best-rated catalog model that a site in
// `webapps.sites` offers (its review rating at the job's level, capped as a CLI reviewer's is), whose family is not in
// `taken` or the author's, on a site that can take this PR now. The PR must be from the run's repository and the site's
// Import Code must be allowed for it (the courier imports the PR's branch). false: no candidate.
func (d *Daemon) webAppBest(ctx context.Context, r store.Reader, actor *v1.Actor, top string, pr *prInfo, tier string, author reviewerAuthor, taken map[string]bool) (reviewerPick, routing.Level, bool) {
	sites := d.webappSites(r)
	if len(sites) == 0 {
		return reviewerPick{}, 0, false
	}
	lvl := levelOfTier(tier)
	af := author.family()
	cat := d.catalog(r)
	keys := slices.Sorted(maps.Keys(cat))
	now := d.nowTime()
	var best reviewerPick
	bestLevel, found := routing.Level(0), false
	// A slot's courier imports the pull request's own branch, so only a PR from the run's repository (not a fork's
	// branch, which is not on origin) and a site whose Import Code the repository allows can fill one.
	slug := d.githubRepoOf(ctx, top)
	if slug == "" || !strings.HasPrefix(pr.URL, "https://github.com/"+slug+"/pull/") || !safeBranch(pr.HeadRef) {
		return reviewerPick{}, 0, false
	}
	// The PR's own branch on origin must be at the PR's head: a fork's branch with the same name is other code.
	if !originHas(ctx, top, pr.HeadRef, pr.Head) {
		return reviewerPick{}, 0, false
	}
	for _, w := range sites {
		if d.webappRefusal(r, w, top, now) != "" {
			continue
		}
		if _, ok := w.tool(toolImportCode); !ok {
			continue
		}
		if use, _ := d.webappToolFor(ctx, r, w, top, toolImportCode, pr.HeadRef); use == nil {
			continue
		}
		slug := fmt.Sprintf("%s-courier-review-%d", w.Name, pr.Number)
		if prior, _ := r.AgentsNamed(actor.RunId, filepath.Base(top)+"-"+slug); len(prior) > 0 {
			continue // its review of this PR already ran in this run
		}
		for _, key := range keys {
			cm := cat[key]
			wa, ok := cm.Webapps[w.Name]
			if !ok || strings.TrimSpace(wa.Label) == "" {
				continue // the app's picker has no label for it
			}
			if until, _, err := r.ModelHoldExact(webappKind, "", webappModelHold(w.Name, wa.Label), now); err == nil && until.After(now) {
				continue // held at the app's limit
			}
			cell, ok := cm.Fit["review"]
			if !ok {
				continue
			}
			l, ok := ratingLevel(cell.Rating)
			if !ok || l == routing.Unsuitable {
				continue
			}
			l = capLevel(l, lvl)
			fam := modelFamily("agy", key)
			if taken[fam] || (af != "" && fam == af) {
				continue
			}
			if !found || l > bestLevel {
				best = reviewerPick{Kind: w.Name, Model: key, Family: fam, pinned: true}
				bestLevel, found = l, true
			}
		}
	}
	return best, bestLevel, found
}

// safeBranch is a branch name that can go into an Import Code URL and a courier's task: no backtick and no control
// character (the author chose the name).
func safeBranch(branch string) bool {
	if branch == "" {
		return false
	}
	for _, c := range branch {
		if c == '`' || c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

// originHas is whether origin has the branch at the commit: the courier imports the branch, so only then the code it
// reads is the PR's.
func originHas(ctx context.Context, top, branch, head string) bool {
	out, err := git(ctx, top, "ls-remote", "origin", "refs/heads/"+branch)
	if err != nil {
		return false
	}
	f := strings.Fields(out)
	return len(f) > 0 && f[0] == head
}

// startSlotCourier brings a web app's courier into a round as a slot's member: the courier's own `done` is its
// review, advisory. A courier that cannot start is a member with a line saying why, so the slot falls to a CLI
// reviewer the same way a refused reviewer does.
func (d *Daemon) startSlotCourier(ctx context.Context, actor *v1.Actor, meta *v1.RequestMeta, top string, pr *prInfo, p reviewerPick, size, tier string) (*v1.AskMember, *v1.Agent, string) {
	member := &v1.AskMember{Kind: p.Kind, Model: p.Model, Head: pr.Head, How: webCourierHow, Status: v1.AskMemberStatus_ASK_MEMBER_STATUS_NOT_ASKED, Name: p.Kind}
	w := d.webappRecipes()[p.Kind]
	if w == nil {
		member.Line = "no such web app: " + p.Kind
		return member, nil, fmt.Sprintf("%s: %s", p.Kind, member.Line)
	}
	note, ag, cut := d.courierReview(ctx, actor, meta, top, pr, "", w, webappPickReq{Size: size, Tier: tier, Model: p.Model})
	if ag == nil {
		member.Line = note
		return member, nil, note
	}
	member.Name, member.AgentId, member.Status = ag.Name, ag.Id, v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING
	member.Line = "the web app's review: advisory, its `done` is the findings"
	if len(cut) > 0 {
		member.Line = materialCut + " " + strings.Join(cut, ", ") + "; " + member.Line
	}
	member.Tier, member.Effort = ag.Tier, ag.Effort
	return member, ag, note
}
