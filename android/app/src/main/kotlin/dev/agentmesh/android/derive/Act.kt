package dev.agentmesh.android.derive

import dev.agentmesh.android.lang.en
import dev.agentmesh.android.lang.tn
import dev.agentmesh.android.lang.tr

import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentPhase
import dev.agentmesh.gen.agentmesh.v1.AgentRole
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.AgentStep
import dev.agentmesh.gen.agentmesh.v1.AgentWait
import dev.agentmesh.gen.agentmesh.v1.AgentWaitKind

/** How an agent's disc is drawn: lit while it works, yellow when it asks, only drawn round while it rests, dim when it is over or stuck. */
enum class ActKind { Work, Need, Rest, Over }

/** What an agent does now, as its disc shows it (`ui/Acting.kt` has the pictures). */
enum class Act(val kind: ActKind) {
    Plan(ActKind.Work), Build(ActKind.Work), Fix(ActKind.Work), Check(ActKind.Work), Review(ActKind.Work), Research(ActKind.Work), Answer(ActKind.Work),
    /** A lead whose agents work while it waits for them. */
    Team(ActKind.Work),
    Need(ActKind.Need),
    Wait(ActKind.Rest), Quiet(ActKind.Rest), Idle(ActKind.Rest),
    Limit(ActKind.Over), Failed(ActKind.Over), Done(ActKind.Over),
}

/** What an agent works at when it works. */
fun workOf(a: Agent): Act = when {
    a.role == AgentRole.AGENT_ROLE_REVIEWER -> Act.Review
    a.role == AgentRole.AGENT_ROLE_RESEARCHER -> Act.Research
    a.role == AgentRole.AGENT_ROLE_ASKER -> Act.Answer
    a.phase == AgentPhase.AGENT_PHASE_PLANNING -> Act.Plan
    a.step == AgentStep.AGENT_STEP_REVIEW -> Act.Fix
    a.step == AgentStep.AGENT_STEP_CHECKS -> Act.Check
    else -> Act.Build
}

/** [asks]: something of it waits for the user; [busy]: agents of a lead are at work. */
fun actOf(a: Agent, wait: AgentWait?, asks: Boolean, busy: Boolean = false): Act = if (asks || a.state == AgentState.AGENT_STATE_NEEDS_INPUT && a.parentId.isEmpty()) Act.Need else when (a.state) {
    AgentState.AGENT_STATE_STARTING, AgentState.AGENT_STATE_WORKING -> workOf(a)
    AgentState.AGENT_STATE_IDLE -> if (worksInBackground(a, wait)) workOf(a) else if (busy) Act.Team else if (waitsForMore(wait) || wait?.kind == AgentWaitKind.AGENT_WAIT_KIND_DIALOG) Act.Wait else Act.Idle
    AgentState.AGENT_STATE_NEEDS_INPUT -> Act.Wait
    AgentState.AGENT_STATE_LIMITED -> Act.Limit
    AgentState.AGENT_STATE_ERROR -> Act.Failed
    AgentState.AGENT_STATE_EXITED -> if (exitKind(a) == ExitKind.Failed) Act.Failed else Act.Done
    AgentState.AGENT_STATE_RETIRED -> Act.Done
    else -> Act.Quiet
}

/** The parts of a worker's task, as the ring round its disc counts them. */
val STEPS = listOf(en("plan"), en("build"), en("review"), en("checks"))

/** Which of [STEPS] a worker's task is in, all of them behind it once it is done; null for any other agent, which has no such task. */
fun stepOf(a: Agent): Int? {
    if (a.role != AgentRole.AGENT_ROLE_WORKER || a.plain) return null
    val said = when (a.step) {
        AgentStep.AGENT_STEP_REVIEW -> 2
        AgentStep.AGENT_STEP_CHECKS -> 3
        AgentStep.AGENT_STEP_DONE -> 4
        else -> 0
    }
    return maxOf(said, if (a.phase == AgentPhase.AGENT_PHASE_PLANNING) 0 else 1)
}

/** A lead as its project's tile shows it, the most pressing first. */
enum class LeadMark {
    Need, Failed, Working,
    /** Nothing to do: before those that go on by themselves, so that it isn't lost in the number after the badges. */
    Idle,
    Held, Waiting;

    /** How many of a project's leads are so, in words. */
    fun said(n: Int): String = when (this) {
        Need -> tn("{n} lead needs you", "{n} leads need you", n)
        Failed -> tn("{n} lead failed", "{n} leads failed", n)
        Working -> tn("{n} lead working", "{n} leads working", n)
        Idle -> tn("{n} lead idle", "{n} leads idle", n)
        Held -> tn("{n} lead at a limit", "{n} leads at a limit", n)
        Waiting -> tn("{n} lead waiting for something else", "{n} leads waiting for something else", n)
    }
}

fun leadMark(l: LeadItem): LeadMark {
    val a = l.row.leader
    return when {
        l.asks > 0 -> LeadMark.Need
        a == null -> LeadMark.Idle
        // A dialog only its terminal answers is the user's too.
        a.state == AgentState.AGENT_STATE_IDLE && l.wait?.kind == AgentWaitKind.AGENT_WAIT_KIND_DIALOG -> LeadMark.Need
        else -> when (actOf(a, l.wait, asks = false, busy = l.busy > 0)) {
            Act.Need -> LeadMark.Need
            Act.Failed -> LeadMark.Failed
            Act.Limit -> LeadMark.Held
            Act.Wait -> if (l.busy > 0) LeadMark.Working else LeadMark.Waiting
            Act.Quiet, Act.Idle, Act.Done -> if (l.busy > 0) LeadMark.Working else LeadMark.Idle
            else -> LeadMark.Working
        }
    }
}
