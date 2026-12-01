package dev.agentmesh.android.ui

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.ago
import dev.agentmesh.android.derive.repoName
import dev.agentmesh.android.store.toMillis
import dev.agentmesh.gen.agentmesh.v1.BacklogItem
import dev.agentmesh.gen.agentmesh.v1.RunDecision
import dev.agentmesh.gen.agentmesh.v1.SetReserveResponse
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch

/**
 * What the lead holds for later, with a way to ask for a piece now (the lead is told and starts it or not) or to drop it
 * (asked first). Nothing shows while nothing is held. The host has no event for the backlog, so it is read again when the
 * run's events move it and after each action.
 */
@Composable
fun BacklogSection(runtime: HostRuntime, runId: String, canAct: Boolean) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val epoch = state.runEpoch[runId] ?: 0
    var items by remember(runtime.hostId, runId) { mutableStateOf<List<BacklogItem>?>(null) }
    var error by remember(runtime.hostId, runId) { mutableStateOf("") }
    var again by remember { mutableIntStateOf(0) }
    var failed by remember(runtime.hostId, runId) { mutableStateOf("") }
    var dropping by remember(runtime.hostId, runId) { mutableStateOf<AgentAction.RemoveBacklogItem?>(null) }
    val now = rememberNowMs(true)
    val scope = rememberCoroutineScope()
    LaunchedEffect(runtime.hostId, runId, epoch, again) {
        try {
            items = runtime.awaitApi().listBacklog(runId)
            error = ""
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            error = say(e)
        }
    }
    val list = items
    if (list.isNullOrEmpty() && error.isEmpty()) return
    SectionHeader("Held for later")
    Column(Modifier.padding(horizontal = 16.dp).testTag("run-backlog"), verticalArrangement = Arrangement.spacedBy(10.dp)) {
        if (list.isNullOrEmpty()) Text("Couldn't read the held work: $error", color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
        list?.forEach { it ->
            val asked = if (it.hasRequestedAt()) it.requestedAt.toMillis() - state.clockSkewMs else 0L
            Column(Modifier.fillMaxWidth().testTag("backlog-${it.id}"), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                Text(it.body, style = MaterialTheme.typography.bodyMedium, maxLines = 3, overflow = TextOverflow.Ellipsis)
                val where = if (it.area.isNotEmpty()) "${repoName(it.repo)} · ${it.area}" else repoName(it.repo)
                Text(
                    if (asked > 0) "$where · asked to start ${ago(asked, now)} ago" else where,
                    style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                if (it.why.isNotEmpty()) Text(it.why, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                if (canAct) Row(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalAlignment = Alignment.CenterVertically) {
                    OutlinedButton(
                        onClick = {
                            failed = ""
                            scope.launch {
                                try {
                                    runtime.awaitApi().requestBacklogStart(it.id)
                                    again++
                                } catch (e: CancellationException) {
                                    throw e
                                } catch (e: Exception) {
                                    failed = say(e)
                                }
                            }
                        },
                        enabled = asked <= 0, modifier = Modifier.heightIn(min = 44.dp).testTag("backlog-start-${it.id}"),
                    ) { Text("Start now") }
                    TextButton(onClick = { dropping = AgentAction.RemoveBacklogItem(it.id, it.body) }, Modifier.heightIn(min = 44.dp).testTag("backlog-remove-${it.id}")) { Text("Remove…") }
                }
            }
        }
        if (failed.isNotEmpty()) Text(failed, Modifier.testTag("backlog-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
    }
    dropping?.let { a -> AgentActionDialog(runtime, a) { ok -> dropping = null; if (ok) again++ } }
}

/**
 * Whether one open run may go past the plans' quota reserve: the host's own summary of where it stands, and one button
 * to flip it. It sits on Usage and cost, one row per open run, not in the run's details.
 */
@Composable
fun ReserveRow(runtime: HostRuntime, runId: String, title: String) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val epoch = state.runEpoch[runId] ?: 0
    var res by remember(runtime.hostId, runId) { mutableStateOf<SetReserveResponse?>(null) }
    var error by remember(runtime.hostId, runId) { mutableStateOf("") }
    var again by remember { mutableIntStateOf(0) }
    val scope = rememberCoroutineScope()
    LaunchedEffect(runtime.hostId, runId, epoch, again) {
        try {
            res = runtime.awaitApi().setReserve(runId)
            error = ""
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            error = say(e)
        }
    }
    Column(Modifier.padding(horizontal = 16.dp).padding(bottom = 8.dp).testTag("run-reserve-$runId"), verticalArrangement = Arrangement.spacedBy(6.dp)) {
        Text(title, style = MaterialTheme.typography.labelLarge, maxLines = 1, overflow = TextOverflow.Ellipsis)
        val r = res
        if (r == null) {
            if (error.isNotEmpty()) Text("Couldn't read the reserve: $error", color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            else SkeletonLines("Reading the reserve", lines = 1)
            return@Column
        }
        Text(r.summary, Modifier.testTag("reserve-summary"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        OutlinedButton(
            onClick = {
                scope.launch {
                    try {
                        runtime.awaitApi().setReserve(runId, if (r.overReserve) "on" else "off")
                        again++
                    } catch (e: CancellationException) {
                        throw e
                    } catch (e: Exception) {
                        error = say(e)
                    }
                }
            },
            modifier = Modifier.heightIn(min = 44.dp).testTag("reserve-flip"),
        ) { Text(if (r.overReserve) "Hold to the reserve" else "Let past the reserve") }
        if (error.isNotEmpty()) Text(error, Modifier.testTag("reserve-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
    }
}

/** What the lead decided in the run and why: read-only (the lead records them; the user tells the lead), folded to one line until opened. */
@Composable
fun DecisionsSection(decisions: List<RunDecision>, skewMs: Long) {
    if (decisions.isEmpty()) return
    var open by remember { mutableStateOf(false) }
    val now = rememberNowMs(open)
    Column(Modifier.testTag("run-decisions")) {
        Row(Modifier.fillMaxWidth().heightIn(min = 44.dp).clickable { open = !open }.padding(horizontal = 16.dp).testTag("decisions-toggle"), verticalAlignment = Alignment.CenterVertically) {
            Text("Decisions", Modifier.weight(1f), style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.onSurfaceVariant)
            Text(if (open) "Hide" else "${decisions.size}", style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
        if (open) Column(Modifier.padding(horizontal = 16.dp).padding(bottom = 8.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
            decisions.forEach { d ->
                Column(Modifier.testTag("decision-${d.id}")) {
                    Text(d.text, style = MaterialTheme.typography.bodyMedium)
                    val at = if (d.hasAt()) ago(d.at.toMillis() - skewMs, now) else ""
                    val who = if (d.hasBy() && d.by.name.isNotEmpty()) d.by.name else ""
                    val line = listOf(who, if (at.isNotEmpty()) "$at ago" else "").filter { it.isNotEmpty() }.joinToString(", ")
                    if (line.isNotEmpty()) Text(line, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
            }
        }
    }
}
