package dev.agentmesh.android.derive

import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentPhase
import dev.agentmesh.gen.agentmesh.v1.AgentRole
import dev.agentmesh.gen.agentmesh.v1.HelloResponse

/**
 * What the Approve of a plan may change: the planner's CLI ([kind]) and preset execution tier, and the CLIs the plan can go
 * to ([kinds], the planner's first) with the tiers each has. Another CLI hands the plan to a new worker of that CLI.
 */
data class ApproveChoice(val kind: String, val execTier: String, val kinds: List<String>, val tiers: Map<String, List<String>>, val execProfile: String = "", val unavailable: Map<String, String> = emptyMap()) {
    /** The planner named its execution tier or profile: Approve with nothing picked runs on that. Without one the host refuses an Approve that names nothing. */
    val hasPreset: Boolean get() = execTier.isNotEmpty() || execProfile.isNotEmpty()

    /**
     * The tier a CLI starts on: "" on the planner's own when it has a preset (the preset one), else the preset's namesake
     * if the CLI has it, else the usual default, since the host has no default model for a new worker.
     */
    fun startTier(cli: String): String {
        if (cli == kind && hasPreset) return ""
        val have = tiers[cli].orEmpty()
        return if (execTier in have) execTier else defaultTier(AgentRole.AGENT_ROLE_WORKER, have)
    }

    /** The tier an Approve sends for the CLI picked ([cli] "" is the planner's own) and the tier picked so far ("" if none): what [startTier] says when nothing was picked and "as set" isn't there. */
    fun tierFor(cli: String, picked: String): String {
        val c = cli.ifEmpty { kind }
        return if (picked.isEmpty() && !(c == kind && hasPreset)) startTier(c) else picked
    }
}

/** The choice for a plan's author, or null when approving takes no tier: only a worker still planning, on this host, does. */
fun approveChoice(a: Agent?, settingKeys: Collection<String>, daemon: HelloResponse?): ApproveChoice? {
    if (a == null || a.role != AgentRole.AGENT_ROLE_WORKER || a.phase != AgentPhase.AGENT_PHASE_PLANNING || a.remoteId.isNotEmpty()) return null
    // Every CLI the host reports, the planner's own first: one that cannot start here stays listed, greyed with its reason.
    val choices = cliChoices(settingKeys, daemon)
    val kinds = listOf(a.kind) + choices.map { it.kind }.filter { it != a.kind }
    val unavailable = choices.mapNotNull { c -> cliUnavailable(c)?.let { c.kind to it } }.toMap()
    return ApproveChoice(a.kind, a.execTier, kinds, kinds.associateWith { tiersOf(settingKeys, it) }, a.execProfile, unavailable)
}
