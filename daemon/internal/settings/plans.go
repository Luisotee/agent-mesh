package settings

// PlanKinds are the CLIs a host may describe the plan of (`plans.<kind>`), in the order the brief lists them.
var PlanKinds = []string{"claude", "agy", "opencode", "copilot"}

// planLeaves are the host facts the root reads every run in `mesh brief`: what each CLI's plan is and what each
// model is good and weak at. `models.strengths` defaults live in defaults/chains.json. The `plans.<kind>`
// notes are host text (never feed-eligible: one account's words are not everyone's), except that a plan
// variant's note supplies the default when the user wrote none (daemon/internal/daemon settings.go).
func planLeaves() []Leaf {
	var ls []Leaf
	for _, k := range PlanKinds {
		def := ""
		if k == "opencode" {
			def = "free models at no cost, plus OpenCode Go if you subscribe to it"
		}
		ls = append(ls,
			Leaf{Key: "plans." + k, Label: tierKindNames[k] + " plan", Group: GroupAgents, Type: String, Default: def,
				Summary: "what this host's " + k + " plan is, for the root to weigh when it routes work (for example \"Max 5x\" or \"AI Pro, pragma\"); empty says nothing, and `mesh brief` prints it. Until you write your own, the note of the plan you named in `plans." + k + ".id` (the maintainers' variants) shows here"},
			Leaf{Key: "plans." + k + ".id", Label: tierKindNames[k] + " plan (which one)", Group: GroupAgents, Advanced: true, Type: String, Default: "",
				Summary: "which " + k + " plan this host has, by the id the maintainers' chains file names it by (for example `pro`, `max5`, `go`): the variant of that plan then supplies this CLI's chains and the jobs a default pick may use it for, and keeps following the maintainers' updates. Empty means not told: the base chains apply. This is a fact of your account, never taken from the feed; the choices are the ids in the applied chains file"})
	}
	return append(ls,
		Leaf{Key: "models.strengths", Label: "What each model is good at", Group: GroupAgents, Advanced: true, Type: JSON, Feed: true, Validate: checkStrengths, Default: FeedDefault("models.strengths", map[string]any{}),
			Summary: "one line per model, by the name a tier chain uses (`sonnet`, `neon`, `opencode/<free-model>`): what it is good and weak at, printed by `mesh brief` for the models this host's tiers name"},
		Leaf{Key: "models.efforts", Label: "Effort per model and job", Group: GroupAgents, Advanced: true, Type: JSON, Feed: true, Validate: checkEfforts, Default: FeedDefault("models.efforts", map[string]any{}),
			Summary: "the reasoning effort a picked model runs at for each job, by the name a chain uses it by (`sonnet`, `neon`, `opencode/<free-model>`, `opencode-go/<model>`): a model to a job (`plan`, `build`, `build_ui`, `trivial`, `review_small`, `review_large`, `review_risky`, `research`) to an effort (`low`, `medium`, `high`, `xhigh`, `max`), or `skip` to pass over that model for that job when walking a chain (a model named outright still runs). An effort a caller names wins over this map, and a model with no entry runs at the fallback (its tier's effort, `exec_effort` or `review_effort`); the result is fitted to the levels the model offers"},
		Leaf{Key: "models.facts", Label: "Model facts", Group: GroupAgents, Advanced: true, Type: JSON, Feed: true, Default: FeedFacts(),
			Validate: func(v any) error { _, err := checkModelFacts(v); return err },
			Summary:  "what is known about each model, by the name a chain uses it by: `trains` (may train on or keep prompts), `zdr`, `hosted_in` (country codes) and `vendor`; the maintainers' signed feed supplies it and a user pin replaces it. For `opencode-go/*` models the live OpenCode Go catalog's training and ZDR readings win over these facts. `models.avoid` and `models.training` are checked against it"},
		Leaf{Key: "models.avoid", Label: "Models to avoid", Group: GroupAgents, Type: Strings, Default: []any{}, Validate: checkAvoid,
			Summary: "acceptance rules a pick must hold, whatever chain is in force: `trains` (a model that may train on or keep prompts), `hosted:<CC>` (a country code, for example `hosted:US`) and `vendor:<name>`. A default pick skips a model that matches; for an OpenCode model with no facts to check a rule against, the pick fails closed (skips it, or refuses it when named) rather than guessing. An explicit `--model` that matches is refused with the reason; name another model, or remove the rule"},
		Leaf{Key: "models.training", Label: "Models that train on prompts", Group: GroupAgents, Type: String, Default: "unanswered", Choices: []string{"unanswered", "accept", "accept_all", "avoid"},
			Summary: "whether a model that may keep or train on prompts may be used: `unanswered` (the host has not said: free models get no private guidance and an agent told of it is not moved onto one, as before), `accept` (training is accepted: a free model may read the user's private project guidance and an agent may be switched from a paid model to a free one; the knowledge store, secrets and ssh stay paid-only), `accept_all` (as `accept`, and a free-model root or worker is also told of the knowledge store and may use stored secrets through agent-mesh, whose values it never sees; askers, reviewers and guests are still never told, and the user's own ssh agent is not kept) or `avoid` (a model known to train is skipped on a default pick and refused when named, as if `trains` were in `models.avoid`)"},
	)
}
