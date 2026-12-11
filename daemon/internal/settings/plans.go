package settings

// PlanKinds are the CLIs a host may describe the plan of (`plans.<kind>`), in the order the brief lists them.
var PlanKinds = []string{"claude", "agy", "opencode", "copilot"}

// planLeaves are the host facts the root reads every run in `mesh brief`: what each CLI's plan is and what each
// model is good and weak at. `plans.opencode` and `models.strengths` defaults live in defaults/chains.json.
func planLeaves() []Leaf {
	var ls []Leaf
	for _, k := range PlanKinds {
		def := ""
		feed := false
		if k == "opencode" {
			def = ""
			if v, ok := FeedDefault("plans.opencode", "").(string); ok {
				def = v
			}
			feed = true
		}
		ls = append(ls, Leaf{Key: "plans." + k, Label: tierKindNames[k] + " plan", Group: GroupAgents, Type: String, Feed: feed, Default: def,
			Summary: "what this host's " + k + " plan is, for the root to weigh when it routes work (for example \"Max 5x\" or \"AI Pro, pragma\"); empty says nothing, and `mesh brief` prints it"})
	}
	return append(ls,
		Leaf{Key: "models.strengths", Label: "What each model is good at", Group: GroupAgents, Advanced: true, Type: JSON, Feed: true, Validate: checkStrengths, Default: FeedDefault("models.strengths", map[string]any{}),
			Summary: "one line per model, by the name a tier chain uses (`sonnet`, `neon`, `opencode/<free-model>`): what it is good and weak at, printed by `mesh brief` for the models this host's tiers name"},
		Leaf{Key: "models.facts", Label: "Model facts", Group: GroupAgents, Advanced: true, Type: JSON, Feed: true, Default: FeedFacts(),
			Validate: func(v any) error { _, err := checkModelFacts(v); return err },
			Summary:  "what is known about each model, by the name a chain uses it by: `trains` (may train on or keep prompts), `zdr`, `hosted_in` (country codes) and `vendor`; the maintainers' signed feed supplies it and a user pin replaces it. For `opencode-go/*` models the live OpenCode Go catalog's training and ZDR readings win over these facts. `models.avoid` and `models.training` are checked against it"},
		Leaf{Key: "models.avoid", Label: "Models to avoid", Group: GroupAgents, Type: Strings, Default: []any{}, Validate: checkAvoid,
			Summary: "acceptance rules a pick must hold, whatever chain is in force: `trains` (a model that may train on or keep prompts), `hosted:<CC>` (a country code, for example `hosted:US`) and `vendor:<name>`. A default pick skips a model that matches; for an OpenCode model with no facts to check a rule against, the pick fails closed (skips it, or refuses it when named) rather than guessing. An explicit `--model` that matches is refused with the reason; name another model, or remove the rule"},
		Leaf{Key: "models.training", Label: "Models that train on prompts", Group: GroupAgents, Type: String, Default: "unanswered", Choices: []string{"unanswered", "accept", "avoid"},
			Summary: "whether a model that may keep or train on prompts may be used: `unanswered` (the host has not said: free models get no private guidance and an agent told of it is not moved onto one, as before), `accept` (training is accepted: a free model may read the user's private project guidance and an agent may be switched from a paid model to a free one; the knowledge store, secrets and ssh stay paid-only whatever this says) or `avoid` (a model known to train is skipped on a default pick and refused when named, as if `trains` were in `models.avoid`)"},
	)
}
