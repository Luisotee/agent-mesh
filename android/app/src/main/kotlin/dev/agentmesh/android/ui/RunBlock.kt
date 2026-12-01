package dev.agentmesh.android.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.SegmentedButton
import androidx.compose.material3.SegmentedButtonDefaults
import androidx.compose.material3.SingleChoiceSegmentedButtonRow
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.Mode
import dev.agentmesh.android.derive.PlanLine
import dev.agentmesh.android.derive.RunSummary
import dev.agentmesh.android.derive.modeOf
import dev.agentmesh.android.derive.modeSourceText
import dev.agentmesh.android.derive.planLines
import dev.agentmesh.android.derive.projectModeValue
import dev.agentmesh.android.derive.repoName
import dev.agentmesh.android.derive.runSummary
import dev.agentmesh.gen.agentmesh.v1.GetCostResponse
import dev.agentmesh.gen.agentmesh.v1.OverviewSince
import dev.agentmesh.gen.agentmesh.v1.RunOverview
import dev.agentmesh.gen.agentmesh.v1.SetModeResponse
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch

/**
 * The run's part of the Details sheet, in a few lines: what it is doing now, which mode it runs in (and its project's), and
 * what it cost each subscription by role, the work the lead holds for later, whether the run may pass the quota reserve and what
 * the lead decided (read-only). Everything is the host's (`GetRunOverview`, `SetMode`, `GetCost`, `ListBacklog`, `SetReserve`), read
 * again (debounced) when the run's events move it, never on a timer. A read-only device sees the mode but cannot change it.
 */
@Composable
fun RunBlock(runtime: HostRuntime, runId: String, repo: String, canAct: Boolean, onOpen: (String) -> Unit) {
    val setup = runtime.state.collectAsStateWithLifecycleCompat().value.runs[runId]?.setup == true
    val skew = runtime.state.collectAsStateWithLifecycleCompat().value.clockSkewMs
    var overview by remember(runtime.hostId, runId) { mutableStateOf<RunOverview?>(null) }
    Column(Modifier.testTag("run-block")) {
        NowSection(runtime, runId, onOpen) { overview = it }
        BacklogSection(runtime, runId, canAct)
        if (!setup) ModeSection(runtime, runId, repo, canAct)
        UsageSection(runtime, runId)
        if (canAct) ReserveSection(runtime, runId, canAct)
        DecisionsSection(overview?.decisionsList.orEmpty(), skew)
    }
}

@Composable
private fun BlockHeader(title: String) = SectionHeader(title)

@Composable
private fun NowSection(runtime: HostRuntime, runId: String, onOpen: (String) -> Unit, onRead: (RunOverview) -> Unit) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val container = LocalContainer.current
    val epoch = state.runEpoch[runId] ?: 0
    // The look before this sheet opened: what `since_seq` counts from, and when it was (read once, so later events
    // while the sheet stays open are never labelled "since you looked").
    val seen = remember(runtime.hostId, runId) { container.prefs.overviewSeen.value["${runtime.hostId}/$runId"] }
    var overview by remember(runtime.hostId, runId) { mutableStateOf<RunOverview?>(null) }
    var error by remember(runtime.hostId, runId) { mutableStateOf("") }
    var lastSeq by remember(runtime.hostId, runId) { mutableLongStateOf(seen?.first ?: 0L) }
    var since by remember(runtime.hostId, runId) { mutableStateOf<OverviewSince?>(null) }
    var first by remember(runtime.hostId, runId) { mutableStateOf(true) }
    LaunchedEffect(runtime.hostId, runId, epoch, state.snapshots) {
        delay(if (first) 0 else 250)
        val opening = first
        first = false
        try {
            val o = runtime.awaitApi().getRunOverview(runId, lastSeq)
            // Only the opening read says what happened since the last look.
            if (opening && seen != null && o.hasSince()) since = o.since
            overview = o
            onRead(o)
            lastSeq = o.seq
            container.prefs.markOverviewSeen(runtime.hostId, runId, o.seq, System.currentTimeMillis())
            error = ""
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            error = say(e)
        }
    }
    BlockHeader("Now")
    val o = overview
    Column(Modifier.padding(horizontal = 16.dp).testTag("run-now"), verticalArrangement = Arrangement.spacedBy(6.dp)) {
        if (o == null) {
            if (error.isNotEmpty()) Text("Couldn't read the run: $error", color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            else SkeletonLines("Reading the run", lines = 3)
            return@Column
        }
        val s = runSummary(o, seen?.second, since)
        NowBody(s, onOpen)
    }
}

@Composable
private fun NowBody(s: RunSummary, onOpen: (String) -> Unit) {
    Text(s.headline, Modifier.testTag("run-headline"), style = MaterialTheme.typography.bodyMedium)
    if (s.counts.isNotEmpty()) Text(s.counts, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
    if (s.stale.isNotEmpty()) Text(s.stale, style = MaterialTheme.typography.bodySmall, color = stateColors.needs)
    s.working.forEach { w ->
        Column(Modifier.fillMaxWidth().heightIn(min = 44.dp).clickable { onOpen(w.agentId) }.testTag("run-now-${w.agentId}"), verticalArrangement = Arrangement.Center) {
            Text(w.name, style = MaterialTheme.typography.bodyMedium)
            if (w.now.isNotEmpty()) Text(w.now, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
        }
    }
    if (s.more > 0) Text("and ${s.more} more", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
    if (s.since.isNotEmpty()) Text(s.since, Modifier.testTag("run-since"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.primary)
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun ModeSection(runtime: HostRuntime, runId: String, repo: String, canAct: Boolean) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val own = state.runs[runId]?.mode.orEmpty()
    val epoch = state.modeEpoch
    val hostMode = state.settings["mode"]?.value?.takeIf { it.hasStringValue() }?.stringValue.orEmpty()
    var run by remember(runtime.hostId, runId) { mutableStateOf<SetModeResponse?>(null) }
    var project by remember(runtime.hostId, repo) { mutableStateOf<SetModeResponse?>(null) }
    var error by remember(runtime.hostId, runId) { mutableStateOf("") }
    var again by remember { mutableIntStateOf(0) }
    LaunchedEffect(runtime.hostId, runId, repo, own, epoch, hostMode, again) {
        try {
            val api = runtime.awaitApi()
            run = api.setMode(runId = runId)
            project = if (repo.isNotEmpty()) api.setMode(repo = repo) else null
            error = ""
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            error = say(e)
        }
    }
    val scope = rememberCoroutineScope()
    var failed by remember { mutableStateOf("") }
    fun pick(mode: String, repoScope: String = "") {
        failed = ""
        scope.launch {
            try {
                val api = runtime.awaitApi()
                if (repoScope.isEmpty()) api.setMode(mode = mode, runId = runId) else api.setMode(mode = mode, repo = repoScope)
                again++
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                failed = say(e)
            }
        }
    }
    BlockHeader("Mode")
    Column(Modifier.padding(horizontal = 16.dp).testTag("run-mode"), verticalArrangement = Arrangement.spacedBy(6.dp)) {
        val r = run
        if (r == null) {
            if (error.isNotEmpty()) Text("Couldn't read the mode: $error", color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            else { Skeleton(Modifier.fillMaxWidth().semantics { contentDescription = "Reading the mode" }, height = 40.dp, radius = 20.dp); Skeleton(Modifier.fillMaxWidth(0.6f)) }
            return@Column
        }
        val current = modeOf(r.mode)
        Text("This run: the lead and its workers", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        SingleChoiceSegmentedButtonRow(Modifier.fillMaxWidth()) {
            Mode.entries.forEachIndexed { i, m ->
                SegmentedButton(
                    selected = m == current, onClick = { pick(m.id) }, enabled = canAct,
                    shape = SegmentedButtonDefaults.itemShape(i, Mode.entries.size), modifier = Modifier.testTag("mode-${m.id}"),
                    icon = {},
                ) { Text(m.label, maxLines = 1) }
            }
        }
        Row(verticalAlignment = Alignment.CenterVertically) {
            Text(modeSourceText(r.source, r.mode, repoName(repo)), Modifier.weight(1f, fill = false), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            if (canAct && r.source == "run") TextButton(onClick = { pick("inherit") }, Modifier.testTag("mode-inherit")) { Text("Follow the project") }
        }
        if (repo.isNotEmpty()) ProjectMode(repoName(repo), projectModeValue(project?.projectMode.orEmpty()), canAct) { pick(it, repoScope = repo) }
        val problem = failed.ifEmpty { error }
        if (problem.isNotEmpty()) Text(problem, Modifier.testTag("run-mode-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
    }
}

@Composable
private fun ProjectMode(name: String, value: String, canAct: Boolean, onPick: (String) -> Unit) {
    var open by remember { mutableStateOf(false) }
    val options = listOf("inherit" to "Host default") + Mode.entries.map { it.id to it.label }
    Row(verticalAlignment = Alignment.CenterVertically) {
        Column(Modifier.weight(1f)) {
            Text("$name project's default", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
            Text("All its runs without their own mode", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
        Box {
            TextButton(onClick = { open = true }, enabled = canAct, modifier = Modifier.testTag("project-mode")) { Text(options.first { it.first == value }.second) }
            DropdownMenu(open, onDismissRequest = { open = false }) {
                options.forEach { (id, label) -> DropdownMenuItem(text = { Text(label) }, onClick = { open = false; onPick(id) }, modifier = Modifier.testTag("project-mode-$id")) }
            }
        }
    }
}

@Composable
private fun UsageSection(runtime: HostRuntime, runId: String) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val epoch = state.runEpoch[runId] ?: 0
    var cost by remember(runtime.hostId, runId) { mutableStateOf<GetCostResponse?>(null) }
    var error by remember(runtime.hostId, runId) { mutableStateOf("") }
    LaunchedEffect(runtime.hostId, runId, epoch) {
        // The daemon tallies calls to answer, so it is asked after the run goes quiet, not on every event.
        if (cost != null) delay(2_000)
        try {
            cost = runtime.awaitApi().getCost(runId = runId)
            error = ""
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            error = say(e)
        }
    }
    BlockHeader("Usage")
    Column(Modifier.padding(horizontal = 16.dp).padding(bottom = 8.dp).testTag("run-usage"), verticalArrangement = Arrangement.spacedBy(12.dp)) {
        val c = cost
        when {
            c == null && error.isNotEmpty() -> Text("Couldn't read the usage: $error", color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            c == null -> SkeletonLines("Reading the usage", lines = 2)
            else -> {
                val lines = planLines(c.plansList)
                if (lines.isEmpty()) Text("Nothing used yet.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                lines.forEach { PlanRow(it) }
            }
        }
    }
}

@Composable
private fun roleColor(role: String): Color = when (role) {
    "root" -> MaterialTheme.colorScheme.primary
    "worker" -> stateColors.done
    "reviewer" -> stateColors.needs
    "asker" -> MaterialTheme.colorScheme.tertiary
    "peer" -> MaterialTheme.colorScheme.onSurfaceVariant
    else -> MaterialTheme.colorScheme.outline
}

@Composable
private fun PlanRow(l: PlanLine) {
    val where = l.roles.joinToString(", ") { "${it.name} ${Math.round(it.share * 100)}%" }
    Column(Modifier.fillMaxWidth().testTag("plan-${l.plan}"), verticalArrangement = Arrangement.spacedBy(4.dp)) {
        Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            VendorIcon(kind = if (l.plan.startsWith("opencode")) "opencode" else l.plan, size = 16.dp)
            Text(l.label, Modifier.weight(1f), style = MaterialTheme.typography.bodyMedium, maxLines = 1, overflow = TextOverflow.Ellipsis)
            Text(l.tokensText, Modifier.testTag("plan-tokens-${l.plan}"), style = MaterialTheme.typography.bodyMedium)
            Text(l.percentText, Modifier.width(52.dp).testTag("plan-percent-${l.plan}"), style = MaterialTheme.typography.bodyMedium, textAlign = TextAlign.End, color = if (l.basis == PlanLine.Basis.None) MaterialTheme.colorScheme.onSurfaceVariant else MaterialTheme.colorScheme.onSurface)
        }
        if (l.roles.isNotEmpty()) {
            Row(Modifier.fillMaxWidth().height(6.dp).clip(RoundedCornerShape(3.dp)).background(MaterialTheme.colorScheme.surfaceVariant).semantics { contentDescription = "Where it went: $where" }) {
                l.roles.forEach { r -> Box(Modifier.weight(r.share.coerceAtLeast(0.01f)).fillMaxHeight().background(roleColor(r.role))) }
            }
            Row(horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                l.roles.forEach { r ->
                    Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(4.dp)) {
                        Box(Modifier.width(8.dp).height(8.dp).clip(RoundedCornerShape(4.dp)).background(roleColor(r.role)))
                        Text("${r.name} ${Math.round(r.share * 100)}%", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                }
            }
        }
        // No hover on a phone: an estimate says how it was made, and a missing share says why, under the row.
        l.notes.forEach { Text(it, Modifier.testTag("plan-note-${l.plan}"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant) }
    }
}
