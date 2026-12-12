package settings

// AskerKinds are the CLIs a fresh asker may run on, in the order `roles.asker.kinds` tries them by default:
// the free pool first, then the small plan, then the big pool. The shipped order lives in defaults/chains.json;
// this is the fallback order for naming.
var AskerKinds = []string{"opencode", "agy", "claude", "codex", "cursor"}

// UnderstandKinds are the CLIs of the `understand` asker role.
var UnderstandKinds = []string{"agy", "claude"}

// ResearcherKinds are the CLIs a fresh researcher runs on, in the order `roles.researcher.kinds` tries them:
// the small plan first, then the big pool, then the cheap paid pool. Never the free pool: free models cannot
// read private project guidance and do weaker synthesis and browser work.
var ResearcherKinds = []string{"agy", "claude", "opencode"}

// roleLeaves are the settings of the asker roles (asker, understand, researcher). Their defaults live in
// defaults/chains.json.
func roleLeaves() []Leaf {
	ls := []Leaf{{Key: "roles.asker.kinds", Label: "CLIs of a fresh asker", Group: GroupAgents, Type: Kinds, Feed: true, Default: FeedDefault("roles.asker.kinds", chain(AskerKinds...)), Choices: AgentKinds,
		Summary: "the CLIs a fresh asker (an `ask` or an `ask --peers` that names no tier and no model) tries in order: the first that is installed, allowed for the repo (`repos.no_free_models`) and has a model with quota; a tier or a model named in the ask takes the tier path instead (a kind alone only narrows this list to that CLI)"},
		{Key: "roles.understand.kinds", Label: "CLIs of an asker of an understanding question", Group: GroupAgents, Type: Kinds, Feed: true, Default: FeedDefault("roles.understand.kinds", chain(UnderstandKinds...)), Choices: AgentKinds,
			Summary: "the CLIs a fresh asker takes for `mesh ask --question understand` (how or why code works, not where it is), tried in order like `roles.asker.kinds`"},
		{Key: "roles.researcher.kinds", Label: "CLIs of a fresh researcher", Group: GroupAgents, Type: Kinds, Feed: true, Default: FeedDefault("roles.researcher.kinds", chain(ResearcherKinds...)), Choices: AgentKinds,
			Summary: "the CLIs a fresh researcher takes for `mesh ask --research` (research on the run's own repo, never a PR head or peer), tried in order like `roles.asker.kinds`"}}
	for _, kind := range AgentKinds {
		ls = append(ls, roleKindLeaves("asker", "asker", kind)...)
	}
	for _, kind := range AgentKinds {
		ls = append(ls, roleKindLeaves("understand", "understanding asker", kind)...)
	}
	for _, kind := range AgentKinds {
		ls = append(ls, roleKindLeaves("researcher", "researcher", kind)...)
	}
	return ls
}

func roleKindLeaves(role, what, kind string) []Leaf {
	p := "roles." + role + "." + kind + "."
	name := tierKindNames[kind] + ", " + what + ": "
	return []Leaf{
		{Key: p + "model", Label: name + "models", Group: GroupAgents, Type: Chain, Feed: true, Default: FeedDefault(p+"model", []any{""}),
			Summary: kind + " " + what + ": the models to try in order (the next when one is at its quota)"},
		{Key: p + "effort", Label: name + "effort", Group: GroupAgents, Type: Effort, Feed: true, Default: FeedDefault(p+"effort", "medium"), Choices: Efforts,
			Summary: kind + " " + what + ": reasoning effort"}}
}
