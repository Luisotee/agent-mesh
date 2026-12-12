package daemon

import (
	"context"
	"fmt"
	"strings"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// routeJobs are the jobs `mesh route` previews: the choices a caller would otherwise ask the daemon for. The asker
// and understand roles, a reviewer slot, and a builder by tier, with the frontend and backend shorthands the mode
// guidance uses.
var routeJobs = map[string]bool{"asker": true, "understand": true, "researcher": true, "reviewer": true, "worker": true, "frontend": true, "backend": true, "plan": true}

// RouteModel (`mesh route`) reports the model a job would run on now, without spawning: it calls the same
// resolvers the spawn would (`askerChoiceIn`, `pickReviewers`, `pick`, `tierChain`), so preview and spawn cannot
// drift. A caller that names a kind or a model sees that pick, with basis "named"; otherwise the job's own default.
func (d *Daemon) RouteModel(ctx context.Context, req *connect.Request[v1.RouteModelRequest]) (*connect.Response[v1.RouteModelResponse], error) {
	m := req.Msg
	job := strings.ToLower(strings.TrimSpace(m.Job))
	if job == "" {
		job = "worker"
	}
	if !routeJobs[job] {
		return nil, invalid("job %q: asker, understand, researcher, reviewer, worker, frontend, backend or plan", m.Job)
	}
	if m.Mode != "" && !validMode(m.Mode) {
		return nil, invalid("mode %q: one of %s", m.Mode, strings.Join(settings.Modes, ", "))
	}
	if q := strings.TrimSpace(m.Question); q != "" && q != "lookup" && q != "understand" {
		return nil, invalid("question %q: lookup or understand", m.Question)
	}
	runID, repo := "", strings.TrimSpace(m.Repo)
	if actor := auth.ActorFrom(ctx); actor != nil {
		runID = actor.RunId
		if repo == "" {
			if self := d.selfWorker(d.store.Read(ctx), actor); self != nil {
				repo = self.Repo
			}
		}
	}
	if repo == "" && runID != "" {
		if root, err := d.runRoot(d.store.Read(ctx), runID); err == nil && root != nil {
			repo = root.Repo
		}
	}
	m.Repo = repo
	out := &v1.RouteModelResponse{}
	err := d.store.Snapshot(ctx, func(r store.Reader) error {
		mode, source := m.Mode, "named"
		if mode == "" {
			mode, source = d.modeFor(r, runID, repo)
		}
		lean := leanOf(mode, "")
		p, err := d.routePick(ctx, r, m, job, runID, repo, lean)
		if err != nil {
			return err
		}
		out.Pick, out.Basis = routePickName(p.Kind, p.Model), p.Basis
		out.Reason = p.Reason
		if p.Tier != "" {
			out.Reason = strings.TrimSpace(out.Reason + fmt.Sprintf(" (%s mode from %s; tier %s)", mode, source, p.Tier))
		}
		if len(p.Chain) > 0 {
			lim := d.reserveLimits(r, p.Kind)
			now := d.now()
			for _, c := range d.allowGoChain(r, d.expandChain(p.Kind, p.Chain)) {
				if c == "" {
					continue
				}
				out.Chain = append(out.Chain, &v1.ChainModel{Model: c, Standing: d.standing(r, p.Kind, c, p.Effort, lim, now)})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// routePick is one job's resolved pick, and the settings it rests on.
type routePick struct {
	Kind, Model, Effort, Tier, Basis, Reason string
	Chain                                    []string
}

func (d *Daemon) routePick(ctx context.Context, r store.Reader, m *v1.RouteModelRequest, job, runID, repo, lean string) (routePick, error) {
	switch job {
	case "asker", "understand", "researcher":
		role := job
		if m.Question != "" {
			role = askerRole(m.Question)
		}
		if m.Model == "" {
			kind := m.Kind
			kind, model, effort, err := d.askerChoiceIn(ctx, r, role, runID, repo, kind, m.Effort, "a `mesh route` preview", nil, lean)
			if err != nil {
				return routePick{}, err
			}
			chain, _, _ := d.tierChainOfRole(r, role, kind)
			reason := "first of roles." + role + "." + kind + " with quota"
			if m.Kind == "" {
				// Say why an earlier listed CLI, or every listed CLI, was passed over: the pick's note
				// is where a fallback (none of the listed CLIs installed) or a plan-jobs skip is told.
				if listed, lerr := d.settingStrings(r, "roles."+role+".kinds"); lerr == nil {
					if lean == modeBudget {
						listed = budgetKinds(role, listed)
					}
					askJob := "ask"
					if role == "understand" || role == "researcher" {
						askJob = "research"
					}
					pickedListed := false
					for _, k := range listed {
						if k == kind {
							pickedListed = true
						}
					}
					var skipped []string
					for _, k := range listed {
						if k == kind {
							break
						}
						if reason := d.cliSkipReason(k); reason != "" {
							skipped = append(skipped, k+": "+reason)
						} else if off, why := d.kindFiltered(r, k, askJob); off {
							skipped = append(skipped, why)
						}
					}
					if !pickedListed {
						reason = "roles." + role + ".kinds names " + strings.Join(listed, ", ") + ", none of them installed; fell back to " + kind
						if len(skipped) > 0 {
							reason += " (" + strings.Join(skipped, "; ") + ")"
						}
					} else if len(skipped) > 0 {
						reason += "; skipped: " + strings.Join(skipped, "; ")
					}
				}
			}
			return routePick{Kind: kind, Model: model, Effort: effort, Basis: "role", Reason: reason, Chain: chain}, nil
		}
		kind := m.Kind
		if kind == "" {
			job := "ask"
			if role == "understand" || role == "researcher" {
				job = "research"
			}
			kind = d.defaultKindJob(r, runID, repo, lean, job)
		}
		var err error
		if kind, err = askKind(kind, m.Model); err != nil {
			return routePick{}, err
		}
		model, effort, err := d.pickInJob(r, repo, d.freeOffFor(r, kind, repo), kind, "", m.Model, m.Effort, "", "a `mesh route` preview", false, "research")
		if err != nil {
			return routePick{}, err
		}
		chain, _, _ := d.tierChainOfRole(r, role, kind)
		if len(chain) == 0 {
			chain = []string{m.Model}
		}
		return routePick{Kind: kind, Model: model, Effort: effort, Basis: "named", Reason: "named by the caller", Chain: chain}, nil
	case "reviewer":
		size := m.Size
		if size == "" {
			size = "small"
		}
		if _, ok := sizes[size]; !ok {
			return routePick{}, invalid("size %q: trivial, small or large", size)
		}
		tier := m.Tier
		if tier == "" {
			var err error
			if tier, err = d.reviewTier(r, size); err != nil {
				return routePick{}, err
			}
		}
		tier = modeTier(lean, tier)
		if m.Kind != "" || m.Model != "" {
			return d.routeNamedJob(r, m, tier, runID, lean, "review", reviewJobOf(size, tier, false, false))
		}
		ak, am := splitSlot(strings.TrimSpace(m.Author))
		picks, notes, err := d.pickReviewers(r, "auto", size, tier, reviewerAuthor{Kind: ak, Model: am}, nil, repo, lean)
		if err != nil {
			return routePick{}, err
		}
		reason := "first slot of review.reviewers." + sizeKey(size)
		if len(notes) > 0 {
			reason += "; " + notes[0]
		}
		if len(picks) == 0 {
			return routePick{}, invalid("no reviewer of a %s PR can start now (%s)", size, reason)
		}
		p := picks[0]
		chain, effort, _ := d.tierChain(r, p.Kind, tier)
		fb := effort
		if e2, err := d.reviewEffort(r, p.Kind, tier, false); err == nil && e2 != "" {
			fb = e2
		}
		if p.Effort != "" {
			fb = p.Effort
		}
		effort, _ = d.jobEffort(ctx, r, p.Kind, p.Model, reviewJobOf(size, tier, false, false), "", fb)
		return routePick{Kind: p.Kind, Model: p.Model, Effort: effort, Tier: tier, Basis: "review", Reason: reason, Chain: chain}, nil
	default: // worker, frontend, backend, plan
		// A builder runs the tier it is given: SpawnAgent never applies modeTier to one (only an ask or a
		// review caps its tier by mode), so the preview must not either.
		tier := m.Tier
		if tier == "" {
			tier = "mid"
		}
		if m.Kind == "" && m.Model == "" && job == "frontend" && d.usableCLI("claude") && !d.kindOffFor(r, "claude", "build") {
			m = &v1.RouteModelRequest{Kind: "claude", Effort: m.Effort}
		}
		kindJob := "build"
		if job == "plan" {
			kindJob = "plan"
		}
		effJob := "build"
		if job == "plan" {
			effJob = "plan"
		} else if job == "frontend" {
			effJob = "build_ui"
		} else if tier == "light" {
			effJob = "trivial"
		}
		p, err := d.routeNamedJob(r, m, tier, runID, lean, kindJob, effJob)
		if err != nil {
			return routePick{}, err
		}
		p.Tier = tier
		p.Reason = "first of tiers." + p.Kind + "." + tier + " with quota"
		if m.Kind != "" || m.Model != "" {
			p.Basis, p.Reason = "named", "named by the caller"
		}
		p.Chain, _, _ = d.tierChain(r, p.Kind, tier)
		return p, nil
	}
}

// routeNamedJob resolves a caller-named kind or model at a tier, for one job's default kind when none is named.
func (d *Daemon) routeNamedJob(r store.Reader, m *v1.RouteModelRequest, tier, runID, lean, job, effJob string) (routePick, error) {
	kind := m.Kind
	if kind == "" {
		kind = d.defaultKindJob(r, runID, m.Repo, lean, job)
	}
	var err error
	if kind, err = askKind(kind, m.Model); err != nil {
		return routePick{}, err
	}
	model, effort, err := d.pickInJob(r, m.Repo, d.freeOffFor(r, kind, m.Repo), kind, tier, m.Model, m.Effort, "", "a `mesh route` preview", false, effJob)
	if err != nil {
		return routePick{}, err
	}
	return routePick{Kind: kind, Model: model, Effort: effort, Basis: "named", Reason: "named by the caller"}, nil
}

// tierChainOfRole is a role's chain for a kind (`roles.<role>.<kind>.model`).
func (d *Daemon) tierChainOfRole(r store.Reader, role, kind string) (chain []string, effort string, err error) {
	chain, err = d.settingStrings(r, "roles."+role+"."+kind+".model")
	if err != nil {
		return nil, "", err
	}
	effort, _ = d.settingString(r, "roles."+role+"."+kind+".effort")
	return chain, effort, nil
}

// routePickName names a pick as `<kind>/<model>`, or the model alone when it already says its CLI.
func routePickName(kind, model string) string {
	if model == "" {
		return kind
	}
	if strings.Contains(model, "/") {
		return model
	}
	return kind + "/" + model
}

// defaultFor is the pick the daemon would make for a job if the caller named nothing, and why: what a spawn or an
// ask puts in its response's "default:" line when the caller picks another model.
func (d *Daemon) defaultFor(ctx context.Context, r store.Reader, job, question, tier, size, runID, repo string) (kind, model, effort, reason string) {
	m := &v1.RouteModelRequest{Job: job, Question: question, Tier: tier, Size: size, Repo: repo}
	mode, _ := d.modeFor(r, runID, repo)
	p, err := d.routePick(ctx, r, m, job, runID, repo, leanOf(mode, ""))
	if err != nil {
		return "", "", "", ""
	}
	return p.Kind, p.Model, p.Effort, p.Reason
}

// recordModelWhy keeps the one-line reason a caller gave for a model pick as a decision the user may revisit.
// Best effort: a spawn that went through is not failed because its note could not be kept.
func (d *Daemon) recordModelWhy(ctx context.Context, actor *v1.Actor, ag *v1.Agent, why string) {
	if actor == nil || actor.RunId == "" || strings.TrimSpace(why) == "" {
		return
	}
	text := cutLines(fmt.Sprintf("model choice: %s on %s/%s — %s", ag.Name, ag.Kind, orDefault(ag.Model, "its tier"), why), 1, maxDecision)
	err := d.store.Write(ctx, actor, "", func(tx *store.Tx) error {
		_, err := tx.PutDecision(actor.RunId, &v1.RunDecision{By: tx.Actor, Text: text})
		return err
	})
	if err != nil {
		d.log.Warn("recording a model choice", "agent", ag.Name, "err", err)
	}
}
