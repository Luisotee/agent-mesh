package settings

// AskerKinds are the CLIs a fresh asker may run on, in the order `roles.asker.kinds` tries them by default.
var AskerKinds = []string{"opencode", "claude"}

// askerDefaults are the shipped models of the asker role (docs/model-routing-research.md, section 6.4): the free
// models first, at high effort, so a question costs no Claude quota and DeepSeek's cap stays for reviews; Claude's
// Sonnet is the fallback. A CLI the default kind list leaves out (agy, Copilot) still has a list, for a host that adds
// it to `roles.asker.kinds`.
var askerDefaults = []struct {
	kind   string
	models []string
	effort string
}{
	{"opencode", []string{"opencode/hy4-flash-free", "opencode/seaglass-alpha-free", "opencode/deepseek-v4.1-flash-free", "free"}, "high"},
	{"claude", []string{"sonnet"}, "medium"},
	{"agy", []string{"hydrogen"}, "high"},
	{"copilot", []string{"auto"}, "medium"},
}

// UnderstandKinds are the CLIs of the `understand` asker role, in the order `roles.understand.kinds` tries them.
var UnderstandKinds = []string{"claude", "agy"}

// understandDefaults are the shipped models of the understand role: a question about how or why a peer's code works,
// which a free model answers less well than a lookup. Sonnet at medium, then agy's Neon; the other CLIs copy the
// asker's lists, for a host that adds them to `roles.understand.kinds`.
var understandDefaults = []struct {
	kind   string
	models []string
	effort string
}{
	{"claude", []string{"sonnet"}, "medium"},
	{"agy", []string{"neon"}, "high"},
	{"opencode", askerDefaults[0].models, "high"},
	{"copilot", []string{"auto"}, "medium"},
}

// roleLeaves are the settings of the asker roles: which CLIs a fresh asker (a plain ask, or a peer's) runs on when the
// ask names no tier and no model, and the models and effort on each. `asker` answers a lookup (the default question
// type: where is X, what does Y do), `understand` a question that needs the code read and reasoned about
// (`mesh ask --question understand`).
func roleLeaves() []Leaf {
	ls := []Leaf{{Key: "roles.asker.kinds", Label: "CLIs of a fresh asker", Group: GroupAgents, Type: Kinds, Default: chain(AskerKinds...), Choices: AgentKinds,
		Summary: "the CLIs a fresh asker (an `ask` or an `ask --peers` that names no tier and no model) tries in order: the first that is installed, allowed for the repo (`repos.no_free_models`) and has a model with quota; a tier or a model named in the ask takes the tier path instead (a kind alone only narrows this list to that CLI)"},
		{Key: "roles.understand.kinds", Label: "CLIs of an asker of an understanding question", Group: GroupAgents, Type: Kinds, Default: chain(UnderstandKinds...), Choices: AgentKinds,
			Summary: "the CLIs a fresh asker takes for `mesh ask --question understand` (how or why code works, not where it is), tried in order like `roles.asker.kinds`"}}
	for _, r := range askerDefaults {
		ls = append(ls, roleKindLeaves("asker", "asker", r.kind, r.models, r.effort)...)
	}
	for _, r := range understandDefaults {
		ls = append(ls, roleKindLeaves("understand", "understanding asker", r.kind, r.models, r.effort)...)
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
