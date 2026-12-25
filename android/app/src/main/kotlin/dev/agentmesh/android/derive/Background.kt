package dev.agentmesh.android.derive

import dev.agentmesh.android.lang.t

import dev.agentmesh.android.store.createdMillis
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentPhase
import dev.agentmesh.gen.agentmesh.v1.AgentRole
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.AgentWait

/** A background agent: everything of a run that is neither its lead nor a change worker (an asker, a reviewer, any other role). The desktop's `isBackground`. */
fun isBackground(a: Agent) = !a.plain && a.role != AgentRole.AGENT_ROLE_ROOT && a.role != AgentRole.AGENT_ROLE_WORKER

private val relayStep = Regex("^Relay step (\\d+) of #") /* lang:ok: the daemon's English about text */
private val reviewOf = Regex("^(?:Security review|Relay step \\d+|Review) of (#\\d+)(, a later round)?") /* lang:ok: the daemon's English about text */

/**
 * What a background agent is, in words: Planner, Asker, Researcher, Reviewer, Security review or Relay step N. The daemon writes the fixed opening of a
 * reviewer's `about` ("Security review of #N", "Relay step K of #N": `reviewAbout` in `about.go`), so the label reads that opening
 * only, never free text. The desktop's `backgroundLabel`.
 */
fun backgroundLabel(a: Agent): String {
    if (a.phase == AgentPhase.AGENT_PHASE_PLANNING && a.executorId.isNotEmpty() && a.state != AgentState.AGENT_STATE_NEEDS_INPUT && a.state != AgentState.AGENT_STATE_ERROR) return t("Planner")
    return when (a.role) {
        AgentRole.AGENT_ROLE_REVIEWER -> when {
            a.about.startsWith("Security review of #") -> t("Security review")
            else -> relayStep.find(a.about)?.let { t("Relay step {step}", "step" to it.groupValues[1]) } ?: t("Reviewer")
        }
        AgentRole.AGENT_ROLE_ASKER -> t("Asker")
        AgentRole.AGENT_ROLE_RESEARCHER -> t("Researcher")
        else -> t("Agent")
    }
}

/** What a background agent works on, where its `about` says: "PR #522" for a reviewer, the question for an asker, the research topic for a researcher. */
fun backgroundSubject(a: Agent): String {
    val about = a.about.trim()
    if (a.role == AgentRole.AGENT_ROLE_REVIEWER) {
        val m = reviewOf.find(about) ?: return about
        return "PR ${m.groupValues[1]}${m.groupValues[2]}"
    }
    return about.removePrefix("Question: " /* lang:ok: the daemon's English about prefix */).removePrefix("Research: " /* lang:ok: the daemon's English about prefix */)
}

/** The live background agents of one run (and its standby planners), newest first (a finished or stopped one rests; an idle one shows only while something waits on it, or while it is the open agent). */
fun backgroundOfRun(runId: String, agents: Map<String, Agent>, waits: Map<String, AgentWait>, waiting: Set<String>, open: String = ""): List<Agent> =
    agents.values.filter { it.runId == runId && (isBackground(it) || isStandbyPlanner(it, agents)) && isActive(it, it.id in waiting, waits[it.id], keep = it.id == open) }
        .sortedWith(compareByDescending<Agent> { it.createdMillis }.thenBy { it.id })
