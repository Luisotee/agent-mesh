package dev.agentmesh.android.derive

import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentPhase
import dev.agentmesh.gen.agentmesh.v1.AgentRole

/**
 * What the Approve of a plan may change: the planner's CLI ([kind]) and preset execution tier, and the CLIs the plan can go
 * to ([kinds], the planner's first) with the tiers each has. Another CLI hands the plan to a new worker of that CLI.
 */
data class ApproveChoice(val kind: String, val execTier: String, val kinds: List<String>, val tiers: Map<String, List<String>>) {
    /**
     * The tier a CLI starts on: "" on the planner's own (the preset one), and on another CLI the preset's namesake, else
     * the usual default, since the host has no default model for a new worker.
     */
    fun startTier(cli: String): String {
        if (cli == kind) return ""
        val have = tiers[cli].orEmpty()
        return if (execTier in have) execTier else defaultTier(AgentRole.AGENT_ROLE_WORKER, have)
    }
}

/** The choice for a plan's author, or null when approving takes no tier: only a worker still planning, on this host, does. */
fun approveChoice(a: Agent?, settingKeys: Collection<String>, installed: List<String>?): ApproveChoice? {
    if (a == null || a.role != AgentRole.AGENT_ROLE_WORKER || a.phase != AgentPhase.AGENT_PHASE_PLANNING || a.remoteId.isNotEmpty()) return null
    val kinds = listOf(a.kind) + cliKinds(settingKeys, installed).filter { it != a.kind }
    return ApproveChoice(a.kind, a.execTier, kinds, kinds.associateWith { tiersOf(settingKeys, it) })
}
