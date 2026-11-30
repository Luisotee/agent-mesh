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
import androidx.compose.material.icons.filled.Menu
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.derive.ago
import dev.agentmesh.android.derive.countsLine
import dev.agentmesh.android.derive.tokens
import dev.agentmesh.android.notify.Tab
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.MessageType
import dev.agentmesh.gen.agentmesh.v1.OverviewAgent
import dev.agentmesh.gen.agentmesh.v1.OverviewPR
import dev.agentmesh.gen.agentmesh.v1.OverviewSince
import dev.agentmesh.gen.agentmesh.v1.RunOverview
import dev.agentmesh.gen.agentmesh.v1.WaitingKind
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.delay
import dev.agentmesh.android.chat.say

/**
 * One run as the user who comes back to it needs it: what waits on them, what broke, the lead's headline, who works now
 * and on what, what finished, what is next and what the lead decided. The host derives it (`GetRunOverview`: stored rows
 * only), and it is read again, debounced, when the run's events move it (never on a timer).
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun RunOverviewScreen(runtime: HostRuntime, runId: String, onBack: () -> Unit, onMenu: (() -> Unit)?, onAgent: (String, Tab) -> Unit) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val container = LocalContainer.current
    val run = state.runs[runId]
    val epoch = state.runEpoch[runId] ?: 0
    // The look before this screen was opened on this device: what `since_seq` counts from, and when it was.
    val seen = remember(runtime.hostId, runId) { container.prefs.overviewSeen.value["${runtime.hostId}/$runId"] }
    var sinceText by remember(runtime.hostId, runId) { mutableStateOf("") }
    var lastSeq by remember(runtime.hostId, runId) { mutableLongStateOf(0L) }
    var overview by remember(runtime.hostId, runId) { mutableStateOf<RunOverview?>(null) }
    var error by remember(runtime.hostId, runId) { mutableStateOf("") }
    var loading by remember(runtime.hostId, runId) { mutableStateOf(true) }
    var total by remember(runtime.hostId, runId) { mutableLongStateOf(0L) }
    var first by remember(runtime.hostId, runId) { mutableStateOf(true) }
    LaunchedEffect(runtime.hostId, runId, epoch, state.snapshots) {
        delay(if (first) 0 else 250)
        first = false
        loading = true
        try {
            val api = runtime.connectedApi()
            val o = api.getRunOverview(runId, if (lastSeq > 0) lastSeq else (seen?.first ?: 0L))
            if (sinceText.isEmpty() && seen != null && o.hasSince()) sinceText = sinceLine(o.since, seen.second)
            lastSeq = o.seq
            container.prefs.markOverviewSeen(runtime.hostId, runId, o.seq, System.currentTimeMillis())
            overview = o
            error = ""
            total = runCatching { api.getCost(runId = runId).totalTokens }.getOrDefault(0L)
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            error = say(e)
        } finally {
            loading = false
        }
    }
    val o = overview
    // The header says what merged, not what is done: the host's Done section counts closed pull requests too.
    val counts = o?.let { countsLine(it.workingCount, it.donePrsList.count { p -> p.pullRequest.state == "merged" }, it.troubleCount, it.needsYouCount) }.orEmpty()
    Scaffold(topBar = {
        TopAppBar(
            title = {
                Column {
                    Text(o?.title?.ifEmpty { run?.title ?: "Run" } ?: (run?.title ?: "Run"), style = MaterialTheme.typography.titleMedium, maxLines = 1, overflow = TextOverflow.Ellipsis)
                    if (counts.isNotEmpty()) Text(counts, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1)
                }
            },
            navigationIcon = {
                if (onMenu != null) IconButton(onClick = onMenu, Modifier.testTag("open-drawer")) { Icon(Icons.Default.Menu, "Menu") }
                else IconButton(onClick = onBack) { Icon(Icons.AutoMirrored.Filled.ArrowBack, "Back") }
            },
        )
    }) { pad ->
        if (o == null) {
            Column(Modifier.padding(pad).fillMaxSize().padding(24.dp), horizontalAlignment = Alignment.CenterHorizontally, verticalArrangement = Arrangement.spacedBy(12.dp)) {
                if (error.isNotEmpty()) Text(error, Modifier.testTag("run-overview-error"), color = MaterialTheme.colorScheme.error)
                else if (loading) CircularProgressIndicator()
            }
            return@Scaffold
        }
        val agents = state.agents
        val now = System.currentTimeMillis()
        LazyColumn(Modifier.padding(pad).fillMaxSize().testTag("run-overview")) {
            if (error.isNotEmpty()) item("refresh-error") {
                Text("Couldn't refresh: $error", Modifier.fillMaxWidth().padding(horizontal = 16.dp, vertical = 6.dp).testTag("run-overview-error"), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.error)
            }
            item("headline") {
                val at = if (o.hasHeadlineAt()) o.headlineAt.seconds * 1000 else 0L
                Column(Modifier.fillMaxWidth().padding(16.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                    Text(o.headline.ifEmpty { "The lead hasn't written a headline yet." }, style = MaterialTheme.typography.bodyMedium)
                    if (sinceText.isNotEmpty()) Text(sinceText, Modifier.testTag("overview-since"), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.primary)
                    Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        if (at > 0) Text("The lead says this, ${ago(at - state.clockSkewMs, now)} ago", style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                        if (o.eventsSinceHeadline > 0) Text("${o.eventsSinceHeadline} ${if (o.eventsSinceHeadline == 1) "event" else "events"} since the headline", style = MaterialTheme.typography.labelSmall, color = stateColors.needs)
                    }
                    if (total > 0) Text("${tokens(total)} tokens", style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
            }
            if (o.needsYouCount > 0) {
                item("needs-header") { SectionHeader("Needs you (${o.needsYouCount})") }
                items(o.needsYouList, key = { "needs:${it.agentId}:${it.kind}:${it.message.id}" }) { w ->
                    Row(
                        Modifier.fillMaxWidth().clickable { onAgent(w.agentId, if (w.kind == WaitingKind.WAITING_KIND_INPUT) Tab.Terminal else Tab.Chat) }.padding(horizontal = 16.dp, vertical = 8.dp),
                        horizontalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                            Text(agents[w.agentId]?.name ?: w.agentId, style = MaterialTheme.typography.bodyMedium)
                            Text(
                                if (w.kind == WaitingKind.WAITING_KIND_INPUT) "is waiting in its terminal${if (w.detail.isNotEmpty()) ": ${w.detail}" else ""}"
                                else if (w.kind == WaitingKind.WAITING_KIND_PLAN) "sent a plan" else "asked a question",
                                style = MaterialTheme.typography.bodySmall, color = if (w.forUser) stateColors.needs else MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                            if (w.hasMessage() && w.message.body.isNotEmpty()) Text(w.message.body.lineSequence().firstOrNull { it.isNotBlank() }.orEmpty(), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 2, overflow = TextOverflow.Ellipsis)
                        }
                    }
                }
            }
            if (o.troubleCount > 0) {
                item("trouble-header") { SectionHeader("Trouble (${o.troubleCount})") }
                items(o.troubleList, key = { "trouble:${it.agentId}" }) { AgentRow(it, agents[it.agentId], onAgent) }
            }
            if (o.workingCount > 0) {
                item("working-header") { SectionHeader("Working now (${o.workingCount})") }
                items(o.workingList, key = { "working:${it.agentId}" }) { AgentRow(it, agents[it.agentId], onAgent) }
            }
            if (o.idleCount > 0) {
                item("idle-header") { SectionHeader("Idle (${o.idleCount})") }
                items(o.idleList, key = { "idle:${it.agentId}" }) { AgentRow(it, agents[it.agentId], onAgent) }
            }
            if (o.donePrsCount > 0 || o.doneReportsCount > 0) {
                item("done-header") { SectionHeader("Done (${o.donePrsCount + o.doneReportsCount})") }
                items(o.donePrsList, key = { "donepr:${it.pullRequest.url}#${it.pullRequest.number}" }) { PrRow(it, onAgent) }
                items(o.doneReportsList, key = { "donerep:${it.agentId}" }) { AgentRow(it, agents[it.agentId], onAgent, showReport = true) }
            }
            if (o.openPrsCount > 0 || o.heldCount > 0) {
                item("next-header") { SectionHeader("Up next (${o.openPrsCount + o.heldCount})") }
                items(o.openPrsList, key = { "openpr:${it.pullRequest.url}#${it.pullRequest.number}" }) { PrRow(it, onAgent) }
                items(o.heldList, key = { "held:${it.id}" }) { h ->
                    Text(h.body.lineSequence().firstOrNull { it.isNotBlank() }.orEmpty(), Modifier.fillMaxWidth().clickable { onAgent(h.to, Tab.Chat) }.padding(horizontal = 16.dp, vertical = 6.dp), style = MaterialTheme.typography.bodySmall, maxLines = 2, overflow = TextOverflow.Ellipsis)
                }
            }
            if (o.decisionsCount > 0) {
                item("decisions-header") { SectionHeader("Decisions (${o.decisionsCount})") }
                items(o.decisionsList, key = { "decision:${it.id}" }) { d ->
                    Column(Modifier.fillMaxWidth().padding(horizontal = 16.dp, vertical = 6.dp), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                        Text(d.text, style = MaterialTheme.typography.bodySmall)
                        val at = if (d.hasAt()) d.at.seconds * 1000 else 0L
                        Text(listOfNotNull(d.by.name.takeIf { it.isNotEmpty() }, if (at > 0) "${ago(at - state.clockSkewMs, now)} ago" else null).joinToString(", "), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                }
            }
        }
    }
}

@Composable
private fun AgentRow(a: OverviewAgent, agent: Agent?, onAgent: (String, Tab) -> Unit, showReport: Boolean = false) {
    Row(
        Modifier.fillMaxWidth().clickable { onAgent(a.agentId, Tab.Chat) }.padding(horizontal = 16.dp, vertical = 6.dp).testTag("overview-agent-${a.agentId}"),
        horizontalArrangement = Arrangement.spacedBy(10.dp), verticalAlignment = Alignment.Top,
    ) {
        // The overview row carries no exit code; the store's record does, so a failed exit is not drawn as finished.
        StateIcon(a.state, agent?.exitCode ?: if (a.state == AgentState.AGENT_STATE_EXITED) 1 else 0, agent?.stateDetail ?: "", a.now, size = 16.dp, modifier = Modifier.padding(top = 2.dp))
        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(1.dp)) {
            val about = a.about.ifEmpty { agent?.about.orEmpty() }
            Row(horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                Text(a.name, style = MaterialTheme.typography.bodyMedium, maxLines = 1, overflow = TextOverflow.Ellipsis)
                if (about.isNotEmpty()) Text(about, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
            }
            Text(a.now, style = MaterialTheme.typography.bodySmall, maxLines = 1, overflow = TextOverflow.Ellipsis)
            if ((showReport || a.report.isNotEmpty()) && a.report.isNotEmpty()) {
                Text(if (a.reportType == MessageType.MESSAGE_TYPE_FAILED) "Failed: ${a.report}" else "Reported: ${a.report}", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 2, overflow = TextOverflow.Ellipsis)
            }
            if (a.pullRequestsCount > 0) {
                Text(a.pullRequestsList.joinToString(" · ") { "#${it.number} ${it.state}${if (it.checks.isNotEmpty()) " · ${it.checks}" else ""}" }, style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
            }
        }
    }
}

@Composable
private fun PrRow(pr: OverviewPR, onAgent: (String, Tab) -> Unit) {
    val p = pr.pullRequest
    Row(
        Modifier.fillMaxWidth().clickable { onAgent(p.agentId, Tab.Chat) }.padding(horizontal = 16.dp, vertical = 6.dp),
        horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Column(Modifier.weight(1f)) {
            Text("#${p.number}", style = MaterialTheme.typography.bodyMedium)
            Text(listOfNotNull(pr.agentName.takeIf { it.isNotEmpty() }, pr.about.takeIf { it.isNotEmpty() }).joinToString(" · "), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1)
        }
        Text("${p.state}${if (p.checks.isNotEmpty()) " · ${p.checks}" else ""}${if (p.held) " · held" else ""}", style = MaterialTheme.typography.labelSmall, color = if (p.state == "open" && p.checks == "failing") stateColors.failed else MaterialTheme.colorScheme.onSurfaceVariant)
    }
}

/** "Since 14:02: 2 merged, 1 failed", or "" when nothing of it happened. */
private fun sinceLine(s: OverviewSince, at: Long): String {
    val parts = listOfNotNull(
        if (s.merged > 0) "${s.merged} merged" else null,
        if (s.closed > 0) "${s.closed} closed" else null,
        if (s.started > 0) "${s.started} started" else null,
        if (s.done > 0) "${s.done} done" else null,
        if (s.failed > 0) "${s.failed} failed" else null,
    )
    if (parts.isEmpty()) return ""
    val time = java.text.DateFormat.getTimeInstance(java.text.DateFormat.SHORT).format(java.util.Date(at))
    return "Since $time: ${parts.joinToString(", ")}"
}
