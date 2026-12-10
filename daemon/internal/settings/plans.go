package settings

import "strings"

// PlanKinds are the CLIs a host may describe the plan of (`plans.<kind>`), in the order the brief lists them.
var PlanKinds = []string{"claude", "agy", "opencode", "copilot"}

// opencodePlanNote is OpenCode's shipped plan: the free models cost nothing, and Go ($10 a month) adds paid Go models at a
// listed price. Go deducts dollars against the model's monthly limit, and its 5-hour, weekly and monthly windows are
// shared by every Go model, so a lockout holds all of them at once.
const opencodePlanNote = "free models at no cost (a per-model daily cap), plus OpenCode Go at $10 a month: each Go model deducts its own list price against the monthly limit, and every Go model shares one 5-hour, weekly and monthly window"

// planLeaves are the host facts the root reads every run in `mesh brief`: what each CLI's plan is (its size and
// limits, which only the user knows) and what each model is good and weak at. They are settings, not protocol, so
// the protocol stays process-agnostic and a host (later a user) states its own.
func planLeaves() []Leaf {
	var ls []Leaf
	for _, k := range PlanKinds {
		def := ""
		if k == "opencode" {
			def = opencodePlanNote
		}
		ls = append(ls, Leaf{Key: "plans." + k, Label: tierKindNames[k] + " plan", Group: GroupAgents, Type: String, Default: def,
			Summary: "what this host's " + k + " plan is, for the root to weigh when it routes work (for example \"Max 5x\" or \"AI Pro, pragma\"); empty says nothing, and `mesh brief` prints it"})
	}
	return append(ls, Leaf{Key: "models.strengths", Label: "What each model is good at", Group: GroupAgents, Advanced: true, Type: JSON, Default: shippedStrengths(),
		Summary: "one line per model, by the name a tier chain uses (`sonnet`, `neon`, `opencode/<free-model>`): what it is good and weak at, printed by `mesh brief` for the models this host's tiers name"})
}

// shippedStrengths are one line per model for the models the shipped tiers name. A host edits them as new
// models arrive: the lines are facts of the day (what the model is good and weak at), never routing rules.
func shippedStrengths() map[string]any {
	m := map[string]any{
		"fable":                             "the hardest planning and must-be-right work; the most expensive per task: only when the user names it",
		"opus":                              "the best all-rounder: planning, review (best precision), frontend",
		"sonnet":                            "within a point of the strongest on agent tasks at about half the price: the executor; good routine reviews, not the hardest",
		"haiku":                             "searches, summaries, mechanical edits; weak in agent loops and at codebase questions",
		"carbon":                            "the small plan's strongest, best at multi-step web apps; slow (about 36 minutes a task)",
		"neon":                              "strongest-class value per task and a strong reviewer; a second CLI should review its work (it codes against retired APIs and rigs tests)",
		"hydrogen":                          "fast, cheap executor; weak at frontend",
		"argon":                             "overtaken by the newer strong models",
		"opencode-go/deepseek-v4.1-flash":   "the cheap paid pool's model: a good executor, reviewer and asker for work it is suited to",
		"opencode/deepseek-v4.1-flash-free": "the cheap pool's free variant, 200K context, 32K output; good reviewer and asker",
		"opencode/hy4-flash-free":           "fast, 1M context; weak in long tool loops; good in reviews",
		"opencode/seaglass-alpha-free":      "1M context; good in reviews",
		"opencode/mimo-v2.6-flash-free":     "a reasonable executor below the cheap paid pool",
		"opencode/beam-free":                "high vendor scores but weak in our reviews, so last resort",
		"opencode/flint-40b-free":           "last resort, little data",
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = strings.TrimSpace(v.(string))
	}
	return out
}
