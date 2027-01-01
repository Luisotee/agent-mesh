package dev.agentmesh.android.ui

import dev.agentmesh.android.ui.messages.asksUser
import dev.agentmesh.gen.agentmesh.v1.PermissionAnswer
import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.derive.waitingFor
import dev.agentmesh.android.derive.isLead
import dev.agentmesh.android.derive.shortName
import dev.agentmesh.android.chat.Deed
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.derive.WaitingKind
import dev.agentmesh.android.derive.Waiting
import dev.agentmesh.android.derive.LeadRow
import dev.agentmesh.android.derive.SidebarHost
import dev.agentmesh.android.derive.leadRowOf
import dev.agentmesh.android.derive.whoOf
import dev.agentmesh.android.derive.messagesOf
import dev.agentmesh.android.derive.promptsFor
import dev.agentmesh.android.derive.waitingAllFor
import dev.agentmesh.android.store.ConnState
import dev.agentmesh.android.store.HostState
import dev.agentmesh.android.ui.chat.isReadOnlyDevice
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.AgentStop
import dev.agentmesh.gen.agentmesh.v1.AgentWait
import dev.agentmesh.gen.agentmesh.v1.Message
import dev.agentmesh.gen.agentmesh.v1.PendingPermission
import dev.agentmesh.gen.agentmesh.v1.QueuedPrompt
import dev.agentmesh.gen.agentmesh.v1.Run
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map

/**
 * An agent as a screen reads it. An activity frame changes a working agent's detail and last activity several times a
 * second (`HostState.applyFrame`), and the screens show those in one small place each ([StatusLine], the Details sheet),
 * so here they are left out of a working agent: a slice that doesn't change means the chat is not laid out again.
 */
fun Agent.forScreen(): Agent =
    if (state == AgentState.AGENT_STATE_WORKING) toBuilder().clearStateDetail().clearLastActivity().build() else this

/** What the chat reads from a host: exactly its agent's parts, so `distinctUntilChanged` keeps it from recomposing for a change it doesn't show. */
data class ChatScreenState(
    val agent: Agent?,
    val connected: Boolean,
    val messages: List<Message>,
    val messagesFailed: Boolean,
    val waitingOn: Set<String>,
    /** A lead has a question to the user open: its reply says it, and the composer answers it. */
    val asksUser: Boolean,
    val prompts: List<PendingPermission>,
    val loaded: Boolean,
    val queued: List<QueuedPrompt>,
    val snapshots: Int,
    val clockSkewMs: Long,
    val readOnly: Boolean,
    /** In a lead's chat, what its agents (and another lead that would take over) wait on the user for, each with its held prompts. */
    val asks: List<Pair<Waiting, List<PendingPermission>>> = emptyList(),
    /** What was allowed or denied that this chat shows. */
    val answers: List<PermissionAnswer> = emptyList(),
    /** Why it can't answer, at a limit or after a failed turn; null from a host that doesn't say. */
    val stop: AgentStop? = null,
)

fun HostState.chatScreenState(agentId: String): ChatScreenState {
    val agent = agents[agentId]?.forScreen()
    val runId = agent?.runId.orEmpty()
    val open = waitingAllFor(this).filter { it.agent.id == agentId }.mapNotNull { it.message }
    return ChatScreenState(
        agent = agent,
        connected = conn is ConnState.Ready,
        messages = messagesOf(messages, agentId),
        messagesFailed = runId in messagesFailed,
        waitingOn = open.filter { it.toId != "user" }.map { it.id }.toSet(),
        asksUser = open.any(::asksUser),
        prompts = promptsFor(permissions, agentId),
        loaded = runId in messagesLoaded,
        queued = prompts[agentId].orEmpty(),
        snapshots = snapshots,
        clockSkewMs = clockSkewMs,
        readOnly = isReadOnlyDevice(this),
        asks = if (agent == null) emptyList() else runAsks(agent),
        // Its own (a question shows in its transcript already) and, in a lead's chat, its run's other agents'.
        answers = answers[runId].orEmpty().filter { if (it.agentId == agentId) it.kind != "question" else agent?.let(::isLead) == true },
        stop = stops[agentId],
    )
}

/** An agent's own messages and prompts are in its chat already; what is left is its pull requests, a take-over, and, for a lead, all that its agents ask. */
private fun HostState.runAsks(agent: Agent): List<Pair<Waiting, List<PendingPermission>>> {
    val leads = isLead(agent)
    return waitingFor(this).filter { w ->
        if (w.agent.id == agent.id) w.kind == WaitingKind.Pr || w.kind == WaitingKind.Lead
        else leads && (w.run?.id ?: w.agent.runId).let { r -> r == agent.runId || runs[r]?.leadId == agent.id }
    }.map { w -> w.copy(agent = w.agent.forScreen()) to if (w.kind == WaitingKind.Input) promptsFor(permissions, w.agent.id) else emptyList() }.distinctBy { it.first.kind to it.first.key }
}

/** What the agent screen reads: its agent and run, the tree strip's row, and the two values its controls need. */
data class AgentScreenState(
    val agent: Agent?,
    val run: Run?,
    val row: LeadRow?,
    /** What each idle agent waits on (`ListAgentWaits`): the header's words and the strip's liveness. */
    val waits: Map<String, AgentWait>,
    /** What the agent it waits on is called. */
    val who: String,
    val clockSkewMs: Long,
    val readOnly: Boolean,
)

fun HostState.agentScreenState(hostId: String, agentId: String): AgentScreenState {
    // The row's own `last` is read off `lastActivity`, so the agents are taken as the screen shows them (detail and
    // last activity of a working one left out): the row, and so the whole slice, then holds still under activity frames.
    val shown = agents.mapValues { it.value.forScreen() }
    val agent = shown[agentId]
    return AgentScreenState(
        agent = agent,
        run = agent?.let { runs[it.runId] },
        waits = agentWaits,
        who = whoOf(agentWaits[agentId], agents, runs),
        row = agent?.let {
            val waiting = waitingAllFor(this).mapTo(HashSet()) { w -> w.agent.id }
            leadRowOf(SidebarHost(hostId, "", true, false, runs, shown, waiting, agentWaits = agentWaits, leadLastMessages = leadLastMessages), agentId)
        },
        clockSkewMs = clockSkewMs,
        readOnly = isReadOnlyDevice(this),
    )
}

/** The one line under the chat: the working detail is live, so it is read here and not in [ChatScreenState]. */
data class StatusLine(val working: Boolean, val detail: String)

fun HostState.statusLine(agentId: String): StatusLine {
    val a = agents[agentId]
    // A lead that waits: what an agent of its run is at, so its own chat shows it getting on.
    if (a != null && isLead(a) && a.state == AgentState.AGENT_STATE_IDLE) {
        agents.values.filter { it.runId == a.runId && it.id != a.id && it.state == AgentState.AGENT_STATE_WORKING }.minByOrNull { it.id }
            ?.let { return StatusLine(true, "${shortName(it)}: ${Deed.saying(it.stateDetail).ifEmpty { t("Working") }}") }
    }
    return StatusLine(a?.state == AgentState.AGENT_STATE_WORKING, a?.stateDetail.orEmpty())
}

/** The host's state as the chat reads it, recomposing only when that slice changes. */
@Composable
fun rememberChatScreenState(runtime: HostRuntime, agentId: String): ChatScreenState {
    val initial = remember(runtime, agentId) { runtime.state.value.chatScreenState(agentId) }
    val flow = remember(runtime, agentId) { runtime.state.map { it.chatScreenState(agentId) }.distinctUntilChanged() }
    return flow.collectAsStateWithLifecycleCompat(initial).value
}

/** The host's state as the agent screen reads it, recomposing only when that slice changes. */
@Composable
fun rememberAgentScreenState(runtime: HostRuntime, agentId: String): AgentScreenState {
    val initial = remember(runtime, agentId) { runtime.state.value.agentScreenState(runtime.hostId, agentId) }
    val flow = remember(runtime, agentId) { runtime.state.map { it.agentScreenState(runtime.hostId, agentId) }.distinctUntilChanged() }
    return flow.collectAsStateWithLifecycleCompat(initial).value
}
