package daemon_test

import (
	"context"
	"strings"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// Two OpenCode slots are two reviewers of two families (not one OpenCode reviewer, the kind falling to Claude), each
// with a name of its own, both collected.
func TestTwoOpenCodeSlotsAreTwoFamilies(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	w.set(t, "review.reviewers.large", []any{[]any{"opencode"}, []any{"opencode"}})
	w.pr.push(t, "the feature")
	res := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "large", Tier: "mid", Reviewers: "auto"})
	if len(res.Ask.Members) != 2 || len(res.Agents) != 2 {
		t.Fatalf("members %v", res.Ask.Members)
	}
	a, b := res.Ask.Members[0], res.Ask.Members[1]
	if a.Kind != "opencode" || b.Kind != "opencode" || a.Model == b.Model || a.Name == b.Name || a.AgentId == b.AgentId {
		t.Errorf("two OpenCode reviewers of two models expected: %v / %v", a, b)
	}
	if strings.Contains(a.Model, "deepseek") == strings.Contains(b.Model, "deepseek") {
		t.Errorf("one of them is DeepSeek, the other not: %s, %s", a.Model, b.Model)
	}
	if !res.Ask.Collected {
		t.Errorf("not collected")
	}
}

// A slot entry `kind:model` names the model the reviewer runs on.
func TestASlotNamesAModel(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	w.set(t, "review.reviewers.small", []any{[]any{"opencode:opencode/big-pickle", "claude"}})
	w.pr.push(t, "the feature")
	res := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "auto"})
	if len(res.Ask.Members) != 1 || res.Ask.Members[0].Kind != "opencode" || res.Ask.Members[0].Model != "opencode/big-pickle" {
		t.Errorf("members %v", res.Ask.Members)
	}
}

// A comma list takes `kind:model` too.
func TestAReviewersListNamesAModel(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	w.pr.push(t, "the feature")
	res := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "large", Tier: "mid", Reviewers: "opencode:opencode/big-pickle,claude"})
	if len(res.Ask.Members) != 2 || res.Ask.Members[0].Model != "opencode/big-pickle" || res.Ask.Members[1].Kind != "claude" {
		t.Errorf("members %v", res.Ask.Members)
	}
}

// A question of type `understand` takes the understand role (agy first in the signed feed), `lookup` and no type the asker role
// (OpenCode's free models first); the type is refused on a review and with a tier.
func TestAQuestionTypePicksTheAskerRole(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	ctx := context.Background()
	lookup := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Body: "where is X?", Question: "lookup", Slug: "q-lookup"}).Agents[0]
	if lookup.Kind != "opencode" {
		t.Errorf("a lookup runs on the asker role: %v", lookup)
	}
	plain := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Body: "where is Y?", Slug: "q-plain"}).Agents[0]
	if plain.Kind != "opencode" {
		t.Errorf("no type is a lookup: %v", plain)
	}
	u := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Body: "how does Z work?", Question: "understand", Slug: "q-understand"}).Agents[0]
	if u.Kind != "agy" || u.Model != "hydrogen" || u.Effort != "high" {
		t.Errorf("an understanding question runs on agy's hydrogen at high: %v", u)
	}
	w.set(t, "roles.understand.kinds", []any{"agy"})
	a := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Body: "how does W work?", Question: "understand", Slug: "q-agy"}).Agents[0]
	if a.Kind != "agy" || a.Effort != "high" {
		t.Errorf("the understand role follows its own kinds: %v", a)
	}
	for name, req := range map[string]*v1.AskRequest{
		"unknown":   {Repo: w.pr.repo, Body: "q", Question: "guess"},
		"a review":  {Repo: w.pr.repo, Review: "7", Question: "understand"},
		"with tier": {Repo: w.pr.repo, Body: "q", Question: "understand", Tier: "mid"},
	} {
		if _, err := w.asRoot.Ask(ctx, connect.NewRequest(req)); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
}
