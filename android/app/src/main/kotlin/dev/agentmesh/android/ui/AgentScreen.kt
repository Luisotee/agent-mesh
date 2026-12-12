package dev.agentmesh.android.ui

import androidx.activity.compose.BackHandler
import androidx.compose.animation.AnimatedContent
import androidx.compose.animation.ContentTransform
import androidx.compose.animation.EnterTransition
import androidx.compose.animation.ExitTransition
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.core.tween
import androidx.compose.animation.togetherWith
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.filled.Menu
import androidx.compose.material.icons.filled.MoreVert
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import kotlinx.coroutines.flow.drop
import kotlinx.coroutines.flow.debounce
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.snapshotFlow
import androidx.compose.foundation.text.input.rememberTextFieldState
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.LifecycleResumeEffect
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.derive.modelLine
import dev.agentmesh.android.derive.LeadRow
import dev.agentmesh.android.derive.statusSentence
import dev.agentmesh.android.derive.agents
import dev.agentmesh.android.derive.workersBusy
import dev.agentmesh.android.derive.waitingAllFor
import dev.agentmesh.android.notify.Tab
import dev.agentmesh.android.ui.chat.ChatTab
import dev.agentmesh.android.ui.messages.SendMessageSheet
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.Run

/**
 * One agent, chat first: its conversation is the screen, with the mesh's messages to and from it as cards in place. The top
 * bar has its vendor and state, `>_` to swap the chat for its terminal, and ⋯ for the details
 * (pull requests, the agent tree, cost, branch, a message to it, Shut down). Under it, a strip with the agent's tree: a
 * tap switches agent. The composer bar below holds the model, the file attach and the context meter. [initialTab] only
 * says which view opens: the terminal, or else the chat.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun AgentScreen(
    runtime: HostRuntime, agentId: String, onBack: () -> Unit, initialTab: Tab = Tab.Chat, onMenu: (() -> Unit)? = null,
    onAgent: (String) -> Unit = {},
) {
    val container = LocalContainer.current
    val screen = rememberAgentScreenState(runtime, agentId)
    val agent = screen.agent
    val run = screen.run
    var terminal by rememberSaveable { mutableStateOf(initialTab == Tab.Terminal) }
    var details by rememberSaveable { mutableStateOf(initialTab == Tab.Details) }
    var send by rememberSaveable { mutableStateOf(false) }
    // The draft lives here, so switching to the terminal and back keeps it (the chat leaves composition), and in the
    // device's prefs, so leaving the screen or the app does too: a moment after typing stops, and cleared when it is sent.
    val prefs = LocalContainer.current.prefs
    val actionScope = androidx.compose.runtime.rememberCoroutineScope()
    val draft = rememberTextFieldState(remember(runtime.hostId, agentId) { prefs.draft(runtime.hostId, agentId) })
    // Staged files live here beside the draft, so the chat↔terminal toggle (which disposes the chat) doesn't lose them.
    val attachments = remember(runtime.hostId, agentId) { androidx.compose.runtime.mutableStateOf(emptyList<dev.agentmesh.android.chat.Attached>()) }
    LaunchedEffect(draft, runtime.hostId, agentId) {
        snapshotFlow { draft.text.toString() }.drop(1).debounce(400).collect { prefs.setDraft(runtime.hostId, agentId, it) }
    }
    DisposableEffect(draft, runtime.hostId, agentId) { onDispose { prefs.setDraft(runtime.hostId, agentId, draft.text.toString()) } }
    // Looking at an agent answers its notification.
    LaunchedEffect(agentId) { container.notifier.cancel(runtime.hostId, agentId) }
    // While it is on screen and the app resumed, nothing new is posted for it (see AppContainer.viewing).
    LifecycleResumeEffect(agentId) {
        val me = runtime.hostId to agentId
        container.viewing.value = me
        container.notifier.cancel(runtime.hostId, agentId)
        onPauseOrDispose { container.viewing.compareAndSet(me, null) }
    }
    // Back from the terminal is the chat; the drawer's handler (registered later) still wins while it is open.
    BackHandler(enabled = terminal) { terminal = false }
    val canAct = !screen.readOnly
    val reduced = LocalReducedMotion.current
    BoxWithConstraints(Modifier.fillMaxSize()) {
    // A tablet in landscape has the room: Details sits beside the chat as a panel instead of covering it.
    val panel = rememberWindowLayout().listBeside && maxWidth >= SidePanelMinWidth
    // Back closes the panel first, as it dismissed the bottom sheet it replaces.
    BackHandler(enabled = panel && details) { details = false }
    Row(Modifier.fillMaxSize()) {
    Scaffold(Modifier.weight(1f), topBar = {
        TopAppBar(
            title = {
                if (agent != null) Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                    VendorIcon(agent.kind, agent.model, size = 22.dp)
                    Column {
                        // The name, then the model and effort it runs on, short ("Opus 5.5 · high"); an agent on the CLI's default says so.
                        Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                            Text(agent.name, Modifier.weight(1f, fill = false), style = MaterialTheme.typography.titleMedium, maxLines = 1, overflow = TextOverflow.Ellipsis)
                            Text(modelLine(agent) + if (agent.hostName.isNotEmpty()) " · on ${agent.hostName}" else "", Modifier.widthIn(max = 100.dp).testTag("agent-model"), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                        }
                        // What it is doing and what it is for wrap, up to two lines each: the header is as tall as both need.
                        Row(verticalAlignment = Alignment.Top, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                            val busy = workersBusy(agent, screen.row?.agents().orEmpty(), screen.waits)
                            val status = statusSentence(agent, screen.waits[agent.id], busy)
                            StateIcon(agent.state, agent.exitCode, agent.stateDetail, status, size = 12.dp, workers = busy, modifier = Modifier.padding(top = 2.dp))
                            Text(status, Modifier.testTag("agent-status"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 2, overflow = TextOverflow.Ellipsis)
                        }
                        // What it is for (the parent's line, or the daemon's derived one), under its state.
                        if (agent.about.isNotEmpty()) {
                            Text(agent.about, Modifier.testTag("agent-about"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 2, overflow = TextOverflow.Ellipsis)
                        }
                    }
                } else Text("Agent")
            },
            // With the drawer, the menu opens it (the system's Back goes home); at a width where it is always open, Back goes home.
            navigationIcon = {
                if (onMenu != null) IconButton(onClick = onMenu, Modifier.testTag("open-drawer")) { Icon(Icons.Default.Menu, "Menu") }
                else IconButton(onClick = onBack) { Icon(Icons.AutoMirrored.Filled.ArrowBack, "Back") }
            },
            actions = {
                if (agent != null) {
                    IconButton(onClick = { terminal = !terminal }, Modifier.testTag("terminal-toggle").semantics { contentDescription = if (terminal) "Show the chat" else "Show the terminal" }) {
                        Text(">_", fontFamily = FontFamily.Monospace, color = if (terminal) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.onSurfaceVariant, style = MaterialTheme.typography.titleMedium)
                    }
                    IconButton(onClick = { details = if (panel) !details else true }, Modifier.testTag("details-open")) { Icon(Icons.Default.MoreVert, "Details") }
                }
            },
            // Room for a status and a subject of two lines each under the name (a fixed height: the bar takes no unspecified one).
            expandedHeight = (96 * LocalDensity.current.fontScale.coerceIn(1f, 2f)).dp,
        )
    }) { pad ->
        if (agent == null) {
            Text("This agent isn't on the host (any more).", Modifier.padding(pad).padding(16.dp), color = MaterialTheme.colorScheme.onSurfaceVariant)
            return@Scaffold
        }
        val row = screen.row
        Column(Modifier.inScaffold(pad).fillMaxSize()) {
            TreeStrip(row, agent, waits = screen.waits, onOpen = { onAgent(it.id) }, onHelpers = { details = true })
            AnimatedContent(
                terminal, Modifier.weight(1f), contentAlignment = Alignment.TopCenter,
                transitionSpec = { if (reduced) ContentTransform(EnterTransition.None, ExitTransition.None) else fadeIn(tween(160)) togetherWith fadeOut(tween(100)) },
                label = "chat-or-terminal",
            ) { showTerminal ->
                if (showTerminal) TerminalTab(runtime, agentId, Modifier.fillMaxSize())
                else ChatTab(runtime, agentId, Modifier.widthIn(max = ReadingWidth).fillMaxSize(), openTerminal = { terminal = true }, draftState = draft, actionScope = actionScope, attachments = attachments, onOpenAgent = onAgent)
            }
        }
        if (details && !panel) DetailsSheetLive(
            runtime, agentId, run, row, screen.clockSkewMs, canAct,
            onOpen = { details = false; onAgent(it.id) }, onSend = { send = true }, onDismiss = { details = false },
        )
        if (send) SendMessageSheet(runtime, agentId) { send = false }
    }
    if (details && panel && agent != null) DetailsSheetLive(
        runtime, agentId, run, screen.row, screen.clockSkewMs, canAct,
        onOpen = { onAgent(it.id) }, onSend = { send = true }, onDismiss = { details = false }, panel = true,
    )
    }
    }
}

/** The sheet reads the live agent (its detail and last activity); the screen behind it keeps its detail-free slice. */
@Composable
private fun DetailsSheetLive(
    runtime: HostRuntime, agentId: String, run: Run?, row: LeadRow?, skewMs: Long, canAct: Boolean,
    onOpen: (Agent) -> Unit, onSend: () -> Unit, onDismiss: () -> Unit, panel: Boolean = false,
) {
    val initial = remember(runtime, agentId) { runtime.state.value.agents[agentId] }
    val live by remember(runtime, agentId) { runtime.state.map { it.agents[agentId] }.distinctUntilChanged() }
        .collectAsStateWithLifecycleCompat(initial)
    val a = live ?: return
    DetailsSheet(runtime, a, run, row, skewMs, canAct, onOpen, onSend, onDismiss, panel)
}
