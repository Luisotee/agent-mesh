package dev.agentmesh.android.ui

import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.derive.LeadRow
import dev.agentmesh.android.derive.SidebarHost
import dev.agentmesh.android.derive.leadRowOf
import dev.agentmesh.android.derive.messagesOf
import dev.agentmesh.android.derive.promptsFor
import dev.agentmesh.android.derive.waitingAllFor
import dev.agentmesh.android.store.ConnState
import dev.agentmesh.android.store.HostState
import dev.agentmesh.android.ui.chat.isReadOnlyDevice
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.Account
import dev.agentmesh.gen.agentmesh.v1.AgentState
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
    val prompts: List<PendingPermission>,
    val loaded: Boolean,
    val queued: List<QueuedPrompt>,
    val snapshots: Int,
    val clockSkewMs: Long,
    val readOnly: Boolean,
    /** The host's accounts, so the model chip can name the added one an agent is bound to. */
    val accounts: List<Account>,
)

fun HostState.chatScreenState(agentId: String): ChatScreenState {
    val agent = agents[agentId]?.forScreen()
    val runId = agent?.runId.orEmpty()
    return ChatScreenState(
        agent = agent,
        connected = conn is ConnState.Ready,
        messages = messagesOf(messages, agentId),
        messagesFailed = runId in messagesFailed,
        waitingOn = waitingAllFor(this).filter { it.agent.id == agentId }.mapNotNull { it.message?.id }.toSet(),
        prompts = promptsFor(permissions, agentId),
        loaded = runId in messagesLoaded,
        queued = prompts[agentId].orEmpty(),
        snapshots = snapshots,
        clockSkewMs = clockSkewMs,
        readOnly = isReadOnlyDevice(this),
        accounts = accounts,
    )
}

/** What the agent screen reads: its agent and run, the tree strip's row, and the two values its controls need. */
data class AgentScreenState(
    val agent: Agent?,
    val run: Run?,
    val row: LeadRow?,
    /** What each idle agent waits on (`ListAgentWaits`): the header's words and the strip's liveness. */
    val waits: Map<String, AgentWait>,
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
        row = agent?.let {
            val waiting = waitingAllFor(this).mapTo(HashSet()) { w -> w.agent.id }
            leadRowOf(SidebarHost(hostId, "", true, false, runs, shown, waiting, agentWaits = agentWaits), agentId)
        },
        clockSkewMs = clockSkewMs,
        readOnly = isReadOnlyDevice(this),
    )
}

/** The one line under the chat: the working detail is live, so it is read here and not in [ChatScreenState]. */
data class StatusLine(val working: Boolean, val detail: String)

fun HostState.statusLine(agentId: String): StatusLine {
    val a = agents[agentId]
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
