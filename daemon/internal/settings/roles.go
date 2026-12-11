package settings

// AskerKinds are the CLIs a fresh asker may run on, in the order `roles.asker.kinds` tries them by default:
// the free pool first, then the small plan, then the big pool.
var AskerKinds = []string{"opencode", "agy", "claude"}

// askerDefaults are the shipped models of the asker role: the free pool first, at high effort, so a question
// costs nothing and the cheap pool's cap stays for reviews; when they are spent the same CLI's cheap paid pool
// takes over, then the small plan, then the big pool. A CLI the default kind list leaves out (Copilot) still
// has a list, for a host that adds it to `roles.asker.kinds`.
var askerDefaults = []struct {
	kind   string
	models []string
	effort string
}{
	{"opencode", []string{"opencode/hy4-flash-free", "opencode/seaglass-alpha-free", "opencode/deepseek-v4.1-flash-free", "free", "opencode-go/deepseek-v4.1-flash"}, "high"},
	{"claude", []string{"sonnet"}, "medium"},
	{"agy", []string{"hydrogen"}, "high"},
	{"copilot", []string{"auto"}, "medium"},
}

// UnderstandKinds are the CLIs of the `understand` asker role, in the order `roles.understand.kinds` tries them:
// the small plan first, then the big pool.
var UnderstandKinds = []string{"agy", "claude"}

// ResearcherKinds are the CLIs a fresh researcher runs on, in the order `roles.researcher.kinds` tries them:
// the small plan first, then the big pool, then the cheap paid pool. Never the free pool: free models cannot
// read private project guidance and do weaker synthesis and browser work.
var ResearcherKinds = []string{"agy", "claude", "opencode"}

// understandDefaults are the shipped models of the understand role: a question about how or why code works,
// which a free model answers less well than a lookup. The other CLIs copy the asker's lists, for a host that
// adds them to `roles.understand.kinds`.
var understandDefaults = []struct {
	kind   string
	models []string
	effort string
}{
	{"claude", []string{"sonnet"}, "medium"},
	{"agy", []string{"hydrogen"}, "high"},
	{"opencode", askerDefaults[0].models, "high"},
	{"copilot", []string{"auto"}, "medium"},
}

// researcherDefaults are the shipped models of the researcher role: paid research-grade models only, at high
// effort. agy tries neon (strong) first, then hydrogen; the other CLIs copy the understand lists at high effort,
// except opencode which uses the cheap paid Go model. A CLI the default kind list leaves out (Copilot) still
// has a list, for a host that adds it to `roles.researcher.kinds`.
var researcherDefaults = []struct {
	kind   string
	models []string
	effort string
}{
	{"agy", []string{"neon", "hydrogen"}, "high"},
	{"claude", []string{"sonnet"}, "high"},
	{"opencode", opencodeGoFirst, "high"},
	{"copilot", []string{"auto"}, "high"},
}

// roleLeaves are the settings of the asker roles (asker, understand, researcher): which CLIs a fresh asker (a plain ask, or a peer's) runs on when the
// ask names no tier and no model, and the models and effort on each. `asker` answers a lookup (the default question
// type: where is X, what does Y do), `understand` a question that needs the code read and reasoned about
// (`mesh ask --question understand`).
func roleLeaves() []Leaf {
	ls := []Leaf{{Key: "roles.asker.kinds", Label: "CLIs of a fresh asker", Group: GroupAgents, Type: Kinds, Default: chain(AskerKinds...), Choices: AgentKinds,
		Summary: "the CLIs a fresh asker (an `ask` or an `ask --peers` that names no tier and no model) tries in order: the first that is installed, allowed for the repo (`repos.no_free_models`) and has a model with quota; a tier or a model named in the ask takes the tier path instead (a kind alone only narrows this list to that CLI)"},
		{Key: "roles.understand.kinds", Label: "CLIs of an asker of an understanding question", Group: GroupAgents, Type: Kinds, Default: chain(UnderstandKinds...), Choices: AgentKinds,
			Summary: "the CLIs a fresh asker takes for `mesh ask --question understand` (how or why code works, not where it is), tried in order like `roles.asker.kinds`"},
		{Key: "roles.researcher.kinds", Label: "CLIs of a fresh researcher", Group: GroupAgents, Type: Kinds, Default: chain(ResearcherKinds...), Choices: AgentKinds,
			Summary: "the CLIs a fresh researcher takes for `mesh ask --research` (research on the run's own repo, never a PR head or peer), tried in order like `roles.asker.kinds`"}}
	for _, r := range askerDefaults {
		ls = append(ls, roleKindLeaves("asker", "asker", r.kind, r.models, r.effort)...)
	}
	for _, r := range understandDefaults {
		ls = append(ls, roleKindLeaves("understand", "understanding asker", r.kind, r.models, r.effort)...)
	}
	for _, r := range researcherDefaults {
		ls = append(ls, roleKindLeaves("researcher", "researcher", r.kind, r.models, r.effort)...)
	}
	return ls
}

func roleKindLeaves(role, what, kind string, models []string, effort string) []Leaf {
	p := "roles." + role + "." + kind + "."
	name := tierKindNames[kind] + ", " + what + ": "
	return []Leaf{
		{Key: p + "model", Label: name + "models", Group: GroupAgents, Type: Chain, Default: chain(models...),
			Summary: kind + " " + what + ": the models to try in order (the next when one is at its quota)"},
		{Key: p + "effort", Label: name + "effort", Group: GroupAgents, Type: Effort, Default: effort, Choices: Efforts,
			Summary: kind + " " + what + ": reasoning effort"}}
}
