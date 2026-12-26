package dev.agentmesh.android.ui

import dev.agentmesh.gen.agentmesh.v1.AgentWaitKind
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.android.derive.isDone
import dev.agentmesh.android.derive.endedWords
import androidx.compose.foundation.layout.FlowRow
import androidx.lifecycle.repeatOnLifecycle
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.activity.compose.BackHandler
import androidx.compose.animation.AnimatedContent
import androidx.compose.animation.ContentTransform
import androidx.compose.animation.EnterTransition
import androidx.compose.animation.ExitTransition
import androidx.compose.animation.core.tween
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.togetherWith
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.text.input.rememberTextFieldState
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshotFlow
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.lifecycle.compose.LifecycleResumeEffect
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.Attached
import dev.agentmesh.android.derive.actOf
import dev.agentmesh.android.derive.workOf
import dev.agentmesh.android.derive.LeadRow
import dev.agentmesh.android.derive.agents
import dev.agentmesh.android.derive.ProjectTab
import dev.agentmesh.android.derive.isLead
import dev.agentmesh.android.derive.isWorking
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.derive.shortName
import dev.agentmesh.android.derive.shownName
import dev.agentmesh.android.derive.statusSentence
import dev.agentmesh.android.derive.workersBusy
import dev.agentmesh.android.notify.Tab
import dev.agentmesh.android.theme.Tone
import dev.agentmesh.android.ui.chat.ChatTab
import dev.agentmesh.android.ui.home.MenuItem
import dev.agentmesh.android.ui.home.ModelMark
import dev.agentmesh.android.ui.home.WithMenu
import dev.agentmesh.android.ui.home.projectOf
import dev.agentmesh.android.ui.messages.SendMessageSheet
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.Run
import kotlinx.coroutines.flow.debounce
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.drop
import kotlinx.coroutines.flow.map

/**
 * One agent, chat first: its conversation is the screen, on its project's colour, with its run's agents one tap away under
 * its title. Its terminal takes the chat's place, and ⋯ opens its details. [initialTab] only says which view opens.
 */
@OptIn(kotlinx.coroutines.FlowPreview::class)
@Composable
fun AgentScreen(
    runtime: HostRuntime, agentId: String, onBack: () -> Unit, initialTab: Tab = Tab.Chat, tone: Tone = toneOf(0),
    /** Beside the home screen on a wide window: no way back is needed. */
    beside: Boolean = false, onAgent: (String, Tab) -> Unit = { _, _ -> },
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
    val prefs = container.prefs
    val actionScope = rememberCoroutineScope()
    val draft = rememberTextFieldState(remember(runtime.hostId, agentId) { prefs.draft(runtime.hostId, agentId) })
    // Staged files live here beside the draft, so the chat↔terminal toggle (which disposes the chat) doesn't lose them.
    val attachments = remember(runtime.hostId, agentId) { mutableStateOf(emptyList<Attached>()) }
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
    // A lead's chat in front of the user is read, for all their devices: its run's news and its notices.
    val lifecycle = LocalLifecycleOwner.current
    val reads = agent != null && isLead(agent) && !terminal
    LaunchedEffect(runtime, agent?.runId, reads) {
        val runId = agent?.runId?.takeIf { reads } ?: return@LaunchedEffect
        lifecycle.repeatOnLifecycle(Lifecycle.State.RESUMED) {
            runtime.state.map { s ->
                val run = s.runs[runId]
                // A snapshot brings the unread notices but no activity, so the unread ones count too.
                val told = (s.unread.orEmpty() + s.activity).filter { s.agents[it.notice.agentId]?.runId == runId }.maxOfOrNull { it.seq } ?: 0L
                if (run == null) 0L else maxOf(run.newsSeq, told)
            }.distinctUntilChanged().collect { if (it > 0) runtime.markRead(runId, it) }
        }
    }
    // What waits on the user in the chat on screen is seen: the other devices' notifications of it go.
    LaunchedEffect(runtime, agent?.runId, agentId, reads) {
        val runId = agent?.runId ?: return@LaunchedEffect
        lifecycle.repeatOnLifecycle(Lifecycle.State.RESUMED) {
            runtime.state.map { s -> s.waiting.orEmpty().filter { it.forUser && if (reads) it.runId == runId else it.agentId == agentId }.map { it.noticeSeq } }
                .distinctUntilChanged().collect { runtime.markSeen(it) }
        }
    }
    // A worker's chat on screen reads that worker's notices.
    val own = agent != null && !isLead(agent) && !terminal
    LaunchedEffect(runtime, agentId, own) {
        if (!own) return@LaunchedEffect
        lifecycle.repeatOnLifecycle(Lifecycle.State.RESUMED) {
            runtime.state.map { s -> s.unread.orEmpty().filter { it.notice.agentId == agentId }.map { it.seq } }.distinctUntilChanged().collect { runtime.markNotices(it) }
        }
    }
    // An address can name an agent of a run that is over and not read yet.
    val older by remember(runtime) { runtime.state.map { if (it.synced) it.unreadRuns.size else 0 }.distinctUntilChanged() }.collectAsStateWithLifecycleCompat(0)
    LaunchedEffect(agent == null, older) { if (agent == null && older > 0) runtime.loadOlderRuns() }
    // Back from the terminal is the chat.
    BackHandler(enabled = terminal) { terminal = false }
    val canAct = !screen.readOnly
    val reduced = LocalReducedMotion.current
    BoxWithConstraints(Modifier.fillMaxSize()) {
    // A tablet in landscape has the room: Details sits beside the chat as a panel instead of covering it.
    val panel = rememberWindowLayout().listBeside && maxWidth >= SidePanelMinWidth
    // Back closes the panel first, as it dismissed the bottom sheet it replaces.
    BackHandler(enabled = panel && details) { details = false }
    Row(Modifier.fillMaxSize()) {
    CompositionLocalProvider(LocalTone provides tone) {
        SheetFrame(tone.tint, Modifier.weight(1f), head = {
            Header(agent, agent?.let { projectOf(runtime.hostId, it) }, run, screen, terminal, beside, onBack, onTerminal = { terminal = !terminal }) { details = if (panel) !details else true }
            if (agent != null) AgentSwitch(runtime, screen, agent) { onAgent(it.id, Tab.Chat) }
        }) {
                if (agent == null) Text(if (older > 0) t("Looking for it among the runs that are over.") else if (runtime.state.value.unreadable > 0) t("This agent is not on the host, or its run could not be read.") else t("This agent is no longer on the host."), Modifier.padding(24.dp), color = MaterialTheme.colorScheme.onSurfaceVariant)
                else AnimatedContent(
                    terminal, Modifier.fillMaxSize(), contentAlignment = Alignment.TopCenter,
                    transitionSpec = { if (reduced) ContentTransform(EnterTransition.None, ExitTransition.None) else fadeIn(tween(160)) togetherWith fadeOut(tween(100)) },
                    label = "chat-or-terminal",
                ) { showTerminal ->
                    if (showTerminal) TerminalTab(runtime, agentId, Modifier.fillMaxSize())
                    else ChatTab(runtime, agentId, Modifier.widthIn(max = ReadingWidth).fillMaxSize(), openTerminal = { terminal = true }, draftState = draft, actionScope = actionScope, attachments = attachments, onOpenAgent = onAgent)
                }
        }
        if (details && !panel && agent != null) DetailsSheetLive(
            runtime, agentId, run, screen.row, screen.clockSkewMs, canAct,
            onOpen = { details = false; onAgent(it.id, Tab.Chat) }, onSend = { send = true }, onDismiss = { details = false },
        )
        if (send) SendMessageSheet(runtime, agentId) { send = false }
    }
    if (details && panel && agent != null) DetailsSheetLive(
        runtime, agentId, run, screen.row, screen.clockSkewMs, canAct,
        onOpen = { onAgent(it.id, Tab.Chat) }, onSend = { send = true }, onDismiss = { details = false }, panel = true,
    )
    }
    }
}

/** Who is on screen: a lead by its run's title, another agent by its own, with the exact model and what it is doing now. */
@Composable
private fun Header(agent: Agent?, project: ProjectTab?, run: Run?, screen: AgentScreenState, terminal: Boolean, beside: Boolean, onBack: () -> Unit, onTerminal: () -> Unit, onDetails: () -> Unit) {
    val lead = agent != null && isLead(agent)
    HeadRow(beside, onBack) {
        if (agent != null) {
            val busy = workersBusy(agent, screen.row?.agents().orEmpty(), screen.waits)
            AgentAvatar(agent, actOf(agent, screen.waits[agent.id], asks = false, busy = busy > 0), LocalTone.current, 44.dp)
            Column(Modifier.padding(start = 14.dp).weight(1f)) {
                val title = shownName(agent, run)
                Text(title, Modifier.testTag("agent-title"), style = MaterialTheme.typography.titleMedium.copy(fontSize = 16.5.sp), maxLines = 2, overflow = TextOverflow.Ellipsis)
                FlowRow(horizontalArrangement = Arrangement.spacedBy(9.dp), itemVerticalAlignment = Alignment.CenterVertically) {
                    // A worker of another repo than its lead's says which, as its row does.
                    if (project != null && !lead && agent.repo != screen.row?.leader?.repo) Text(project.name, Modifier.testTag("agent-project"), style = MaterialTheme.typography.bodySmall, fontWeight = FontWeight.SemiBold, color = LocalTone.current.color, maxLines = 1)
                    ModelMark(agent, Modifier.testTag("agent-model"))
                    // The disc shows that it works or rests; what else there is to say is said in words.
                    val plain = isWorking(agent) || agent.state == AgentState.AGENT_STATE_IDLE && screen.waits[agent.id]?.let { it.kind == AgentWaitKind.AGENT_WAIT_KIND_MESSAGE || it.kind == AgentWaitKind.AGENT_WAIT_KIND_UNSPECIFIED } != false && busy == 0
                    val status = listOfNotNull(when {
                        plain -> null
                        // A dismissed prompt can age to unknown while its card still waits: the card wins.
                        agent.state == AgentState.AGENT_STATE_UNKNOWN && screen.row?.waiting?.contains(agent.id) == true -> t("Needs you")
                        else -> statusSentence(agent, screen.waits[agent.id], busy, screen.who)
                    }, agent.hostName.ifEmpty { null }?.let { t("on {host}", "host" to it) }).joinToString(" ")
                    if (status.isNotEmpty()) Text(status, Modifier.testTag("agent-status"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 2, overflow = TextOverflow.Ellipsis)
                    if (agent.atis.isNotEmpty()) ExperimentIcon(t("Running in a Claude A/B experiment (atis {atis})", "atis" to agent.atis), size = 14.dp)
                }
            }
            IconButton(onClick = onTerminal, Modifier.size(48.dp).testTag("terminal-toggle")) {
                Icon(if (terminal) Lucide.MessageSquare else Lucide.SquareTerminal, if (terminal) t("Show the chat") else t("Show the terminal"), Modifier.size(22.dp), tint = if (terminal) LocalTone.current.color else MaterialTheme.colorScheme.onSurfaceVariant)
            }
            IconButton(onClick = onDetails, Modifier.size(48.dp).testTag("details-open")) { Icon(Lucide.Ellipsis, t("Details"), Modifier.size(22.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant) }
        }
    }
}

/** The lead and its agents, one tap from each other: the live ones, then those that are done in one menu. */
@Composable
private fun AgentSwitch(runtime: HostRuntime, screen: AgentScreenState, agent: Agent, onOpen: (Agent) -> Unit) {
    val row = screen.row ?: return
    val lead = row.leader
    val all = remember(row) { listOfNotNull(lead) + row.agents().filter { it.id != lead?.id } }
    val (live, done) = all.partition { it.id == agent.id || it.id == lead?.id || !isDone(it, it.id in row.waiting) }
    if (all.size < 2) return
    val busy = row.workersBusy(screen.waits) > 0
    val list = rememberLazyListState()
    LaunchedEffect(agent.id) { live.indexOfFirst { it.id == agent.id }.let { if (it > 0) list.scrollToItem(it - 1) } }
    val tone = LocalTone.current
    LazyRow(Modifier.fillMaxWidth().padding(bottom = 8.dp).selectableGroup().testTag("agent-switch"), state = list, contentPadding = PaddingValues(horizontal = 12.dp), horizontalArrangement = Arrangement.spacedBy(4.dp)) {
        items(live, key = { it.id }) { a ->
            val on = a.id == agent.id
            val isLead = a.id == lead?.id
            Surface(selected = on, onClick = { if (!on) onOpen(a) }, modifier = Modifier.heightIn(min = 48.dp).testTag("switch-${a.name}"), shape = CircleShape, color = if (on) rail.sunk else Color.Transparent) {
                Row(Modifier.padding(start = 7.dp, end = 16.dp, top = 6.dp, bottom = 6.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(11.dp)) {
                    AgentAvatar(a, actOf(a, screen.waits[a.id], a.id in row.waiting && !on, busy = isLead && busy), projectOf(runtime.hostId, a)?.let { toneOf(it.colour) } ?: tone, 34.dp, crown = false)
                    Text(if (isLead) t("Lead") else shortName(a), Modifier.widthIn(max = 180.dp), style = MaterialTheme.typography.bodyMedium, fontWeight = FontWeight.SemiBold, color = if (on) MaterialTheme.colorScheme.onSurface else MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                }
            }
        }
        if (done.isNotEmpty()) item(key = "done") {
            WithMenu({ d -> done.forEach { a -> MenuItem(shortName(a), actIcon(workOf(a)), tag = "done-${a.name}") { d(); onOpen(a) } } }) { open ->
                Surface(onClick = open, modifier = Modifier.heightIn(min = 48.dp).testTag("switch-done"), shape = CircleShape, color = Color.Transparent) {
                    Row(Modifier.heightIn(min = 48.dp).padding(horizontal = 14.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        Text(endedWords(done), style = MaterialTheme.typography.bodyMedium, fontWeight = FontWeight.Medium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                        Icon(Lucide.ChevronDown, null, Modifier.size(14.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                }
            }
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
