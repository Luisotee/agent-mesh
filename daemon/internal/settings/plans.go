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
	return append(ls, Leaf{Key: "models.strengths", Label: "What each model is good at", Group: GroupAgents, Advanced: true, Type: JSON, Feed: true, Validate: checkStrengths, Default: FeedDefault("models.strengths", map[string]any{}),
		Summary: "one line per model, by the name a tier chain uses (`sonnet`, `neon`, `opencode/<free-model>`): what it is good and weak at, printed by `mesh brief` for the models this host's tiers name"})
}
