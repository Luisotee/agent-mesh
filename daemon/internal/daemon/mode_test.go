package daemon_test

import (
	"context"
	"strings"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

func (w *reviewWorld) mode(t *testing.T, req *v1.SetModeRequest) *v1.SetModeResponse {
	t.Helper()
	res, err := w.asRoot.SetMode(context.Background(), connect.NewRequest(req))
	if err != nil {
		t.Fatal(err)
	}
	return res.Msg
}

// The mode is the run's own, else its repo's, else the host's; `inherit` drops a run's or a repo's own value.
func TestTheModeIsTheRunsThenTheReposThenTheHosts(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	if r := w.mode(t, &v1.SetModeRequest{}); r.Mode != "standard" || r.Source != "host" {
		t.Errorf("default %v", r)
	}
	w.set(t, "mode", "budget")
	if r := w.mode(t, &v1.SetModeRequest{Repo: w.pr.repo}); r.Mode != "budget" || r.Source != "host" || r.ProjectMode != "" {
		t.Errorf("host budget %v", r)
	}
	// A repo of its own.
	r := w.mode(t, &v1.SetModeRequest{Repo: w.pr.repo, Mode: "standard"})
	if r.Mode != "standard" || !strings.HasPrefix(r.Source, "project ") || r.ProjectMode != "standard" {
		t.Errorf("repo standard %v", r)
	}
	if r := w.mode(t, &v1.SetModeRequest{}); r.Mode != "budget" || r.Source != "host" {
		t.Errorf("the run still follows the host: %v", r)
	}
	if r := w.mode(t, &v1.SetModeRequest{Repo: w.pr.repo}); r.Mode != "standard" {
		t.Errorf("the repo's own mode in the run: %v", r)
	}
	// A run with no mode of its own is in its lead's repo: a lead started in a budget repo is a budget run (what the
	// root's brief and the apps' Mode block read), not the host's mode.
	if w.lead.Repo == "" || w.lead.Repo == w.pr.repo {
		t.Fatalf("the lead's repo %q must be one of its own for this check", w.lead.Repo)
	}
	w.mode(t, &v1.SetModeRequest{Repo: w.lead.Repo, Mode: "standard"})
	if r := w.mode(t, &v1.SetModeRequest{}); r.Mode != "standard" || !strings.HasPrefix(r.Source, "project ") {
		t.Errorf("the run follows its lead's repo: %v", r)
	}
	if r := w.mode(t, &v1.SetModeRequest{Mode: "budget"}); r.Mode != "budget" || r.Source != "run" {
		t.Errorf("the run's own beats its lead's repo: %v", r)
	}
	w.mode(t, &v1.SetModeRequest{Mode: "inherit"})
	w.mode(t, &v1.SetModeRequest{Repo: w.lead.Repo, Mode: "inherit"})
	if r := w.mode(t, &v1.SetModeRequest{}); r.Mode != "budget" || r.Source != "host" {
		t.Errorf("the lead's repo inherits: %v", r)
	}
	// The run's own beats the repo's.
	if r := w.mode(t, &v1.SetModeRequest{Mode: "budget"}); r.Mode != "budget" || r.Source != "run" || r.Run.Mode != "budget" {
		t.Errorf("run budget %v", r)
	}
	if r := w.mode(t, &v1.SetModeRequest{Repo: w.pr.repo}); r.Mode != "budget" || r.Source != "run" || r.ProjectMode != "standard" {
		t.Errorf("the run beats the repo: %v", r)
	}
	// Inherit drops them one by one.
	w.mode(t, &v1.SetModeRequest{Mode: "inherit"})
	if r := w.mode(t, &v1.SetModeRequest{Repo: w.pr.repo}); r.Mode != "standard" {
		t.Errorf("run inherit %v", r)
	}
	w.mode(t, &v1.SetModeRequest{Repo: w.pr.repo, Mode: "inherit"})
	if r := w.mode(t, &v1.SetModeRequest{Repo: w.pr.repo}); r.Mode != "budget" || r.Source != "host" || r.ProjectMode != "" {
		t.Errorf("repo inherit %v", r)
	}
	// A bad mode, a bad project value and the old name are refused.
	if _, err := w.asRoot.SetMode(context.Background(), connect.NewRequest(&v1.SetModeRequest{Mode: "cheap"})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("a bad mode: %v", err)
	}
	if _, err := w.device.Mesh.SetSetting(context.Background(), connect.NewRequest(&v1.SetSettingRequest{Key: "tier_lean"})); connect.CodeOf(err) != connect.CodeNotFound || !strings.Contains(err.Error(), "`mode`") {
		t.Errorf("tier_lean: %v", err)
	}
}

// A mode set on a repo is the project's `mode` in ListProjects, and the settings screen sees it too.
func TestAReposModeIsInTheSettingsAndTheProjects(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	w.mode(t, &v1.SetModeRequest{Repo: w.pr.repo, Mode: "budget"})
	res, err := w.asRoot.ListSettings(context.Background(), connect.NewRequest(&v1.ListSettingsRequest{Prefix: "mode"}))
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, s := range res.Msg.Settings {
		if s.Key == "mode.projects" && s.IsSet && strings.Contains(s.Value.String(), "budget") {
			found = true
		}
	}
	if !found {
		t.Errorf("mode.projects not set: %v", res.Msg.Settings)
	}
	ps, err := w.asRoot.ListProjects(context.Background(), connect.NewRequest(&v1.ListProjectsRequest{Repo: w.pr.repo, Quick: true}))
	if err != nil || len(ps.Msg.Projects) != 1 || ps.Msg.Projects[0].Mode != "budget" {
		t.Errorf("projects %v, %v", ps, err)
	}
	if _, err := w.device.Mesh.SetSetting(context.Background(), connect.NewRequest(&v1.SetSettingRequest{Key: "mode.projects", Value: mustValue(t, map[string]any{"x": "cheap"})})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("a bad project value: %v", err)
	}
}

// Budget mode takes a review with no tier down to mid at most (the slot rules are in mode_internal_test.go).
func TestTheModeShapesAReviewsTierAndSlots(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	w.set(t, "review.tier.large", "strong")
	w.pr.push(t, "the feature")
	round := func(mode string, req *v1.AskRequest) *v1.Ask {
		t.Helper()
		w.mode(t, &v1.SetModeRequest{Mode: mode})
		req.Repo, req.Review = w.pr.repo, "7"
		res := w.ask(t, req)
		return res.Ask
	}
	if a := round("budget", &v1.AskRequest{Size: "large", Reviewers: "auto"}); a.Tier != "mid" {
		t.Errorf("budget caps a strong review at mid: %s", a.Tier)
	}
}

// A budget-mode lookup asker with no --kind runs on OpenCode, never Claude or agy; a named --kind is still the caller's.
func TestABudgetAskerRunsOnOpenCodeOnlyAndAKindStillWins(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	w.mode(t, &v1.SetModeRequest{Mode: "budget"})
	res := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Body: "Where is the retry logic?"})
	if len(res.Agents) != 1 || res.Agents[0].Kind != "opencode" {
		t.Fatalf("budget asker %v", res.Agents)
	}
	if res = w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Kind: "claude", Tier: "mid", Body: "Where is the retry logic, again?"}); res.Agents[0].Kind != "claude" {
		t.Errorf("a named kind: %s", res.Agents[0].Kind)
	}
}

// A review round that names no tier: budget caps `review.tier.large` at mid, standard leaves it, and
// `--tier` is the caller's own even where the mode would cap it.
func TestTheModeMovesAReviewsDefaultTierAndAnExplicitTierWins(t *testing.T) {
	t.Parallel()
	for mode, want := range map[string]string{"budget": "mid", "standard": "strong"} {
		a := startAuthor(t, "")
		a.set(t, "review.tier.large", "strong")
		a.mode(t, &v1.SetModeRequest{Mode: mode})
		a.pr.push(t, "the feature")
		res, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "large", Reviewers: "auto"})
		if err != nil {
			t.Fatal(err)
		}
		if res.Ask.Tier != want {
			t.Errorf("%s: tier %q, want %q", mode, res.Ask.Tier, want)
		}
	}
	a := startAuthor(t, "")
	a.set(t, "review.tier.large", "strong")
	a.mode(t, &v1.SetModeRequest{Mode: "budget"})
	a.pr.push(t, "the feature")
	res, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "large", Reviewers: "auto", Tier: "strong"})
	if err != nil || res.Ask.Tier != "strong" {
		t.Errorf("an explicit tier: %v, %v", res.GetAsk().GetTier(), err)
	}
}

// A relay keeps its own strong tier whatever the mode and the size named: the mode's default tier is for rounds.
func TestARelaysTierIsNotTheModesDefault(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	w.mode(t, &v1.SetModeRequest{Mode: "budget"})
	w.pr.push(t, "the feature")
	res := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Review: "7", Relay: true, Risk: "security", Size: "large"})
	if res.Ask.Tier != "strong" || res.Ask.RelayStep != 1 {
		t.Errorf("relay step %d at tier %q, want step 1 at strong", res.Ask.RelayStep, res.Ask.Tier)
	}
}
