package dev.agentmesh.android.ui

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.PlainTooltip
import androidx.compose.material3.TooltipBox
import androidx.compose.material3.TooltipDefaults
import androidx.compose.material3.rememberTooltipState
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.compositeOver
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.derive.modelLine
import dev.agentmesh.android.derive.DockHost
import dev.agentmesh.android.derive.Tile
import dev.agentmesh.android.derive.dockTilesAcross
import dev.agentmesh.android.derive.doneLong
import dev.agentmesh.android.derive.Stage
import dev.agentmesh.android.derive.TodoBar
import dev.agentmesh.android.derive.isBackground
import dev.agentmesh.android.derive.backgroundLabel
import dev.agentmesh.android.derive.isLead
import dev.agentmesh.android.derive.repoName
import dev.agentmesh.android.derive.sameRepo
import dev.agentmesh.android.derive.shortName
import dev.agentmesh.android.derive.stageNote
import dev.agentmesh.android.derive.stageTab
import dev.agentmesh.android.derive.todoBar
import dev.agentmesh.android.derive.waitingFor
import dev.agentmesh.android.derive.statusSentence
import dev.agentmesh.android.notify.Tab
import dev.agentmesh.gen.agentmesh.v1.AgentState
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.delay
import androidx.lifecycle.repeatOnLifecycle

/** The colour of a stage, from the theme's existing state tokens. Never the only sign: the word says it too. */
@Composable
internal fun stageColor(stage: Stage): Color = when (stage) {
    Stage.Planning -> MaterialTheme.colorScheme.primary
    Stage.Building -> stateColors.working
    Stage.Review -> stateColors.unknown
    Stage.Checks -> stateColors.idle
    Stage.Needs -> stateColors.needs
    Stage.Done -> stateColors.done
    Stage.Failed -> stateColors.failed
}

/**
 * How strong a whole-surface tint is, as the desktop's `--tint` and `--tint-raised` (`theme.ts`): a light theme's surfaces take less
 * before muted text drops under 4.5:1, and a raised card sits on the lighter popover surface, which takes less still (dark only).
 * The cards' stage tint and the drawer's selected row share it.
 */
@Composable
internal fun tintAlpha(raised: Boolean = false): Float = if (!LocalMeshTheme.current.dark) 0.06f else if (raised) 0.08f else 0.12f

/** The solid "Needs you" pill of a card that waits on the user: the theme's glow colour, never a border or an edge. */
@Composable
internal fun NeedsYouPill(modifier: Modifier = Modifier) {
    Surface(modifier.testTag("tile-needs"), shape = CircleShape, color = LocalMeshTheme.current.glow) {
        Text(
            "Needs you", Modifier.padding(horizontal = 6.dp, vertical = 1.dp),
            style = MaterialTheme.typography.labelSmall, fontWeight = FontWeight.SemiBold, color = MaterialTheme.colorScheme.onPrimary, maxLines = 1,
        )
    }
}

/**
 * The agent card (the desktop's, on its dock and in Watch all): the stage colour as a faint tint of the whole card, a short name (a crown on a lead)
 * whose long press shows the full `about`, the stage word (a link where it goes somewhere) with what the agent does now, how far
 * its todo list is (read only while the card is on screen and the agent works, from a CLI the host can read) and the model as a
 * footnote. The repo is named only when it differs from the run's lead's, the host when the dock spans several.
 * A card with no stage has no tint (a project's hue shares the stage palette, so it would read as one). The selected card is
 * raised: the lighter surface and a shadow, never a coloured ring, border or edge bar. A card waiting on the user says so in a
 * solid "Needs you" pill, and a long press on the stage word says what the stage means.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun TileCard(t: Tile, runtime: HostRuntime?, onClick: () -> Unit, onStage: (Tab) -> Unit = { onClick() }, selected: Boolean = false) {
    val a = t.agent
    val stage = t.stage
    val doing = t.activity.ifEmpty { if (stage != null) stageNote(stage, a, t.facts) else statusSentence(a, t.facts.wait, t.workers) }
    val tab = stageTab(stage, t.facts)
    val todo = rememberTodoBar(runtime, a.id, a.state == AgentState.AGENT_STATE_WORKING)
    val base = if (selected) MaterialTheme.colorScheme.surfaceContainerHigh else MaterialTheme.colorScheme.surfaceContainer
    val tint = tintAlpha(raised = selected)
    Card(
        Modifier.fillMaxWidth().clickable(onClick = onClick).testTag("tile"),
        colors = CardDefaults.cardColors(containerColor = if (stage != null) stageColor(stage).copy(alpha = tint).compositeOver(base) else base),
        elevation = CardDefaults.cardElevation(defaultElevation = if (selected) 6.dp else 0.dp),
    ) {
        Column(Modifier.padding(12.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                StateIcon(a.state, a.exitCode, a.stateDetail, statusSentence(a, null, t.workers), workers = t.workers)
                TooltipBox(
                    positionProvider = TooltipDefaults.rememberPlainTooltipPositionProvider(),
                    tooltip = { PlainTooltip { Text(a.about.ifEmpty { a.name }) } },
                    state = rememberTooltipState(),
                    modifier = Modifier.weight(1f),
                ) {
                    Text(shortName(a), Modifier.testTag("tile-name"), style = MaterialTheme.typography.titleSmall, maxLines = 1, overflow = TextOverflow.Ellipsis)
                }
                // What a background agent is (Planner, Asker, Reviewer, Security review, Relay step N), as the desktop's background cards say.
                if (isBackground(a) || t.standby) Text(backgroundLabel(a), Modifier.testTag("tile-role"), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1)
                if (a.needsInput > 0 || stage == Stage.Needs) NeedsYouPill()
                if (isLead(a)) Text("\u265B", Modifier.semantics { contentDescription = "Lead" }.testTag("tile-crown"), color = stateColors.needs, style = MaterialTheme.typography.titleSmall)
            }
            Row(verticalAlignment = Alignment.CenterVertically) {
                if (stage != null) {
                    val tone = stageColor(stage)
                    Text("\u25CF ", color = tone, style = MaterialTheme.typography.labelSmall)
                    TooltipBox(
                        positionProvider = TooltipDefaults.rememberPlainTooltipPositionProvider(),
                        tooltip = { PlainTooltip { Text("${stage.word}: ${stage.hint}") } },
                        state = rememberTooltipState(),
                    ) {
                        Text(
                            stage.word,
                            (if (tab != null) Modifier.clickable { onStage(tab) } else Modifier).testTag("tile-stage"),
                            color = tone, style = MaterialTheme.typography.labelLarge, fontWeight = FontWeight.SemiBold,
                            textDecoration = if (tab != null) TextDecoration.Underline else null,
                        )
                    }
                    if (doing.isNotEmpty()) Text(" \u00B7 ", color = MaterialTheme.colorScheme.onSurfaceVariant, style = MaterialTheme.typography.bodyMedium)
                }
                Text(
                    doing, Modifier.weight(1f, fill = false).testTag("tile-status"), style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurface, maxLines = 2, overflow = TextOverflow.Ellipsis,
                )
            }
            todo?.let { b ->
                Column(Modifier.testTag("tile-todo"), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                    LinearProgressIndicator(progress = { b.done.toFloat() / b.total }, Modifier.fillMaxWidth())
                    Text(
                        listOfNotNull("${b.done} of ${b.total}", b.current).joinToString(" \u00B7 "),
                        style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis,
                    )
                }
            }
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(4.dp)) {
                // The vendor's mark before the model, as the desktop's card draws it (a local engine's model shows the local mark).
                VendorIcon(a.kind, a.model, size = 12.dp)
                if (a.atis.isNotEmpty()) ExperimentIcon("Running in a Claude A/B experiment (atis ${a.atis})", size = 12.dp)
                Text(
                    listOfNotNull(modelLine(a), repoName(a.repo).ifEmpty { null }?.takeIf { t.leadRepo != null && !sameRepo(a.repo, t.leadRepo) }, a.hostName.ifEmpty { null }?.let { "on $it" }, t.hostName.ifEmpty { null }).joinToString(" \u00B7 "),
                    Modifier.weight(1f, fill = false).testTag("tile-foot"), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis,
                )
            }
        }
    }
}

/** How far a working agent's todo list is, read every 20 s while the card is composed (on screen) and the screen is started; null when the host cannot read it. */
@Composable
internal fun rememberTodoBar(runtime: HostRuntime?, agentId: String, working: Boolean): TodoBar? {
    var bar by remember(agentId) { mutableStateOf<TodoBar?>(null) }
    val lifecycle = androidx.lifecycle.compose.LocalLifecycleOwner.current.lifecycle
    LaunchedEffect(runtime, agentId, working) {
        if (runtime == null || !working) { bar = null; return@LaunchedEffect }
        lifecycle.repeatOnLifecycle(androidx.lifecycle.Lifecycle.State.STARTED) {
            while (true) {
                try {
                    val p = runtime.awaitApi().getAgentProgress(agentId)
                    bar = if (p.supported) todoBar(p.planList) else null
                } catch (e: CancellationException) { throw e } catch (e: Exception) { }
                delay(20_000)
            }
        }
    }
    return bar
}

/**
 * The live dock of every host at once: a tile for each live agent of each host's open runs, the ones that need you first,
 * with the host's name on each. A tap opens the agent on its host. A host that isn't connected shows what it last said, and
 * a banner above says how many are not reachable.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun AllHostsDockScreen(onBack: () -> Unit, onAgent: (hostId: String, agentId: String, tab: Tab) -> Unit) {
    val container = LocalContainer.current
    val runtimes by container.runtimes.collectAsStateWithLifecycleCompat()
    // A host's name is the list's, which changes on a rename without any host's state changing.
    val hostList by container.hosts.hosts.collectAsStateWithLifecycleCompat()
    val list = remember(runtimes) { runtimes.values.toList() }
    // Every host's state in one list: it changes when any of them does. Collected only while the screen is on show, and from what
    // the hosts hold now, so there is no empty frame before the first answer.
    val statesFlow = remember(list) {
        if (list.isEmpty()) kotlinx.coroutines.flow.flowOf(emptyList<Pair<HostRuntime, dev.agentmesh.android.store.HostState>>())
        else kotlinx.coroutines.flow.combine(list.map { rt -> rt.state }) { arr -> list.zip(arr.toList()) }
    }
    // The current values are only the first frame's: after it the flow is what is read.
    @Suppress("StateFlowValueCalledInComposition")
    val first = list.map { it to it.state.value }
    val states by statesFlow.collectAsStateWithLifecycleCompat(first)
    val tiles = remember(states, hostList) {
        dockTilesAcross(states.map { (rt, st) -> DockHost(rt.hostId, hostList.firstOrNull { it.id == rt.hostId }?.name ?: rt.host?.name ?: "", st.clockSkewMs, st.runs, st.agents, st.messages, st.agentWaits, waitingFor(st), st.pullRequests) })
    }
    // The card last opened, raised when the user comes back: the dock fills the window, so there is no agent beside it to follow.
    var opened by rememberSaveable { mutableStateOf<String?>(null) }
    var now by remember { mutableStateOf(System.currentTimeMillis()) }
    LaunchedEffect(Unit) {
        while (true) {
            delay(5_000)
            now = System.currentTimeMillis()
        }
    }
    // A card that reported done leaves after about a minute (the one last opened stays), as on the desktop's dock.
    val shown = tiles.filter { !doneLong(it, now) || it.hostId + "/" + it.agent.id == opened }
    val unreachable = states.count { (_, st) -> st.conn !is dev.agentmesh.android.store.ConnState.Ready }
    Scaffold(topBar = {
        TopAppBar(
            title = { Text("Live · all hosts") },
            navigationIcon = { IconButton(onClick = onBack) { Icon(Icons.AutoMirrored.Filled.ArrowBack, "Back") } },
        )
    }) { pad ->
        Column(Modifier.padding(pad).fillMaxSize()) {
            if (unreachable > 0) Text(
                "$unreachable of ${states.size} hosts not connected: their tiles show what they last said.",
                Modifier.padding(horizontal = 16.dp, vertical = 8.dp).testTag("dock-unreachable"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            if (shown.isEmpty()) {
                Text(
                    if (states.isEmpty()) "No hosts yet." else "No live agents on any host. Agents of an open run show here while they work.",
                    Modifier.padding(16.dp).testTag("dock-empty"), color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            LazyColumn(Modifier.fillMaxSize(), contentPadding = androidx.compose.foundation.layout.PaddingValues(12.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                items(shown, key = { it.hostId + "/" + it.agent.id }) { t ->
                    val key = t.hostId + "/" + t.agent.id
                    TileCard(
                        t, runtimes[t.hostId],
                        onClick = { opened = key; onAgent(t.hostId, t.agent.id, if (t.agent.state == AgentState.AGENT_STATE_NEEDS_INPUT) Tab.Terminal else Tab.Chat) },
                        onStage = { tab -> opened = key; onAgent(t.hostId, t.agent.id, tab) },
                        selected = opened == key,
                    )
                }
            }
        }
    }
}
