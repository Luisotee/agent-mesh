package settings

// llmLeaves are the one-shot calls' settings (`mesh llm`; daemon README, "One-shot calls").
func llmLeaves() []Leaf {
	return []Leaf{
		{Key: "llm.concurrency", Label: "One-shot calls at once per CLI", Group: GroupAgents, Advanced: true, Type: Int, Default: 4.0,
			Summary: "how many one-shot calls (`mesh llm`) run at once through one CLI's headless mode; more wait their turn within their own timeout. A local engine takes calls up to its slots (`max_agents`), shared with the agents on it"},
	}
}
