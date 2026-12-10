package dev.agentmesh.android.derive

import dev.agentmesh.android.store.createdMillis
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentRole
import dev.agentmesh.gen.agentmesh.v1.AgentState

/** An asker or a reviewer (the desktop's `helper-icons.tsx`: a background agent, shown in its smallest form). */
fun isHelper(a: Agent) = a.role == AgentRole.AGENT_ROLE_REVIEWER || a.role == AgentRole.AGENT_ROLE_ASKER

private fun working(a: Agent) = a.state == AgentState.AGENT_STATE_WORKING || a.state == AgentState.AGENT_STATE_STARTING

/** A helper working now, with the clock skew of the host it is on. */
data class BackgroundHelper(val hostId: String, val agent: Agent, val skewMs: Long)

/** Every asker and reviewer working now on one host, for the drawer's Background section (sorted across hosts by [backgroundSorted]). */
fun backgroundOf(hostId: String, agents: Collection<Agent>, skewMs: Long): List<BackgroundHelper> =
    agents.filter { isHelper(it) && working(it) }.map { BackgroundHelper(hostId, it, skewMs) }

/** The Background section's order across hosts: the newest started first, then by id so equal times keep a stable place. */
fun backgroundSorted(all: List<BackgroundHelper>): List<BackgroundHelper> =
    all.sortedWith(compareByDescending<BackgroundHelper> { it.agent.createdMillis }.thenBy { it.agent.id })

/**
 * "4 min" of running time from when the agent was created, the host's clock moved by [skewMs] (how far it is ahead of ours: our
 * `now` plus the skew is the host's now); empty when it has no start time. The desktop's `ran`.
 */
fun ranFor(a: Agent, nowMs: Long, skewMs: Long): String {
    if (!a.hasCreatedAt()) return ""
    val s = maxOf(0L, Math.round((nowMs + skewMs - a.createdMillis) / 1000.0))
    return when {
        s < 60 -> "$s s"
        s < 3600 -> "${s / 60} min"
        else -> "${s / 3600} h ${(s % 3600) / 60} min"
    }
}
