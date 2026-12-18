package dev.agentmesh.android.derive

import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentPhase
import dev.agentmesh.gen.agentmesh.v1.AgentRole
import dev.agentmesh.gen.agentmesh.v1.CliModels

/** The author of a plan when approving it moves it on (`ApproveAgent`): a worker still planning. A lead's plan is a plain answer. */
fun plannerOf(a: Agent?): Agent? = a?.takeIf { it.role == AgentRole.AGENT_ROLE_WORKER && it.phase == AgentPhase.AGENT_PHASE_PLANNING }

/** What an Approve sends besides the CLI: at most one of a tier, a model (with an effort) or keeping the planning model. */
data class ApprovePick(val tier: String = "", val model: String = "", val effort: String = "", val keepModel: Boolean = false)

/**
 * The Approve for what the model changer shows (the desktop's `approvePick`, case for case): the planner's own planning
 * model keeps it; a named model is sent with its effort. Automatic on its own CLI names nothing when the planner has a
 * preset execution tier or profile (the host honours it; a remote planner's settings are its host's); otherwise the tier
 * the host's automatic pick uses ([cli]'s default), else the model it names (a planner with no preset is refused without one).
 */
fun approvePick(planner: Agent, kind: String, model: String, effort: String, cli: CliModels?): ApprovePick {
    if (model.isNotEmpty()) return if (model == planner.model && kind == planner.kind && effort.isEmpty()) ApprovePick(keepModel = true) else ApprovePick(model = model, effort = effort)
    val preset = kind == planner.kind && (planner.execTier.isNotEmpty() || planner.execProfile.isNotEmpty() || planner.remoteId.isNotEmpty())
    if (preset) return ApprovePick(effort = effort)
    val d = cli?.default
    if (d != null && d.tier.isNotEmpty()) return ApprovePick(tier = d.tier, effort = effort)
    if (d != null && d.model.isNotEmpty()) return ApprovePick(model = d.model, effort = effort.ifEmpty { d.effort })
    return ApprovePick(effort = effort)
}
