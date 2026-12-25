package dev.agentmesh.android.ui

import kotlinx.coroutines.delay
import kotlinx.coroutines.CancellationException
import dev.agentmesh.android.derive.todoBar
import dev.agentmesh.android.derive.TodoBar
import androidx.compose.runtime.setValue
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.LaunchedEffect
import androidx.lifecycle.repeatOnLifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.Lifecycle
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.filled.Check
import androidx.compose.material3.Icon
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.derive.Pipeline
import dev.agentmesh.android.derive.PipelineRow
import dev.agentmesh.android.derive.Tone
import dev.agentmesh.android.derive.mergedText
import dev.agentmesh.android.derive.modelLine
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.RunOverview
import dev.agentmesh.gen.agentmesh.v1.Waiting
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tr
import dev.agentmesh.android.lang.tn

/**
 * The run's workers as a pipeline (the desktop's `pipeline.tsx`): for each change worker the road to a merged pull request
 * (Plan, Build, Review, Checks, Merged), a line on what it does there, and its model as a footnote. Read from the host's
 * overview (`derive/Pipeline.kt`); a tap opens the worker. Colour is never the only sign: the stage is a word, a passed step a
 * check, the current step a ring.
 */
@Composable
internal fun toneColor(t: Tone): Color = when (t) {
    Tone.Planning -> MaterialTheme.colorScheme.primary
    Tone.Building -> stateColors.working
    Tone.Review -> stateColors.unknown
    Tone.Checks -> stateColors.idle
    Tone.Needs -> stateColors.needs
    Tone.Done, Tone.Merged -> stateColors.done
    Tone.Failed -> stateColors.failed
    Tone.Rest -> MaterialTheme.colorScheme.onSurfaceVariant
}

private fun firstLine(s: String) = s.lineSequence().firstOrNull { it.isNotBlank() }?.trim().orEmpty()

private fun toneWord(t: Tone): String = when (t) {
    Tone.Planning -> t("planning")
    Tone.Building -> t("building")
    Tone.Review -> t("review")
    Tone.Checks -> t("checks")
    Tone.Needs -> t("needs")
    Tone.Done -> t("done")
    Tone.Failed -> t("failed")
    Tone.Merged -> t("merged")
    Tone.Rest -> t("rest")
}

/** The run's header: how many changes are merged, what waits in the backlog, one segment per change on a bar, and the lead's headline while it is fresh. */
@Composable
internal fun RunHeader(p: Pipeline, o: RunOverview, since: String, /** An agent of it rests on its own background job: that is no quiet run. */ background: Boolean) {
    val headline = o.headline.trim()
    val stale = headline.isNotEmpty() && o.eventsSinceHeadline > 0
    val merged = mergedText(p)
    val title = when {
        merged.isNotEmpty() && p.backlog > 0 -> t("{merged}, +{count} in backlog", "merged" to merged, "count" to p.backlog)
        merged.isNotEmpty() -> merged
        p.backlog > 0 -> t("+{count} in backlog", "count" to p.backlog)
        else -> ""
    }
    Column(Modifier.padding(horizontal = 20.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
        Text(title.ifEmpty { t("No changes yet") }, Modifier.testTag("run-progress"), style = MaterialTheme.typography.titleSmall)
        if (p.segments.isNotEmpty()) {
            val said = p.segments.groupingBy { it }.eachCount().entries.joinToString(", ") { t("{count} {tone}", "count" to it.value, "tone" to toneWord(it.key)) }
            Row(Modifier.fillMaxWidth().semantics { contentDescription = t("Changes of the run: {changes}", "changes" to said) }.testTag("run-bar"), horizontalArrangement = Arrangement.spacedBy(2.dp)) {
                p.segments.forEach { Box(Modifier.weight(1f).height(6.dp).clip(RoundedCornerShape(3.dp)).background(toneColor(it))) }
            }
        }
        if (headline.isNotEmpty()) {
            Text(headline, Modifier.testTag("run-headline"), style = MaterialTheme.typography.bodyMedium, color = if (stale) MaterialTheme.colorScheme.onSurfaceVariant else MaterialTheme.colorScheme.onSurface)
            if (stale) Text(tn("{n} event since the headline", "{n} events since the headline", o.eventsSinceHeadline), style = MaterialTheme.typography.bodySmall, color = stateColors.needs)
        } else if (merged.isEmpty() && !background && o.workingCount == 0 && o.troubleCount == 0) {
            Text(t("Nothing is running."), Modifier.testTag("run-headline"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
        if (since.isNotEmpty()) Text(since, Modifier.testTag("run-since"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.primary)
    }
}

/** What waits on the user, first: each item opens the agent it is for. */
@Composable
internal fun NeedsYou(items: List<Waiting>, onOpen: (String) -> Unit) {
    val mine = items.filter { it.forUser }
    if (mine.isEmpty()) return
    Column(Modifier.padding(top = 4.dp).testTag("run-needs")) {
        mine.take(3).forEach { w ->
            val text = firstLine(w.message.body).ifEmpty { w.detail }.ifEmpty { t("waiting for you") }
            Row(
                Modifier.fillMaxWidth().heightIn(min = 48.dp).clickable(enabled = w.agentId.isNotEmpty()) { onOpen(w.agentId) }.padding(horizontal = 20.dp).testTag("run-needs-${w.agentId}"),
                verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                Text(t("Needs you"), style = MaterialTheme.typography.bodySmall, fontWeight = FontWeight.SemiBold, color = stateColors.needs)
                Text(text, Modifier.weight(1f), style = MaterialTheme.typography.bodySmall, maxLines = 2, overflow = TextOverflow.Ellipsis)
            }
        }
        if (mine.size > 3) Text(t("and {count} more", "count" to (mine.size - 3)), Modifier.padding(horizontal = 20.dp), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
    }
}

/** The track: passed steps filled with a check, the current step a ring, the rest empty; its words are what a screen reader gets. */
@Composable
private fun Track(row: PipelineRow) {
    val tone = toneColor(row.tone)
    val line = MaterialTheme.colorScheme.outlineVariant
    val stepsText = row.steps.joinToString(", ") { tr(it) }
    val said = if (row.at >= row.steps.size) t("{steps}: all passed", "steps" to stepsText) else t("{steps}: now at {step}", "steps" to stepsText, "step" to tr(row.steps[row.at]))
    Row(Modifier.fillMaxWidth().semantics(mergeDescendants = true) { contentDescription = said }.testTag("track-${row.agentId}")) {
        row.steps.forEachIndexed { i, step ->
            val passed = i < row.at
            val current = i == row.at
            Column(Modifier.weight(1f).clearAndSetSemantics { }, horizontalAlignment = Alignment.CenterHorizontally) {
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Box(Modifier.weight(1f).height(1.dp).background(if (i == 0) Color.Transparent else if (i <= row.at) tone else line))
                    val dot = Modifier.size(16.dp).clip(CircleShape)
                    when {
                        passed -> Box(dot.background(tone), contentAlignment = Alignment.Center) { Icon(Lucide.Check, null, Modifier.size(12.dp), tint = MaterialTheme.colorScheme.surface) }
                        current -> Box(dot.border(BorderStroke(2.dp, tone), CircleShape))
                        else -> Box(dot.border(BorderStroke(1.dp, line), CircleShape))
                    }
                    Box(Modifier.weight(1f).height(1.dp).background(if (i == row.steps.lastIndex) Color.Transparent else if (i + 1 <= row.at) tone else line))
                }
                Text(
                    tr(step), style = MaterialTheme.typography.bodySmall, maxLines = 1, overflow = TextOverflow.Ellipsis,
                    fontWeight = if (current) FontWeight.SemiBold else null,
                    color = if (current) tone else if (passed) MaterialTheme.colorScheme.onSurface else MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }
    }
}

/** How far a working agent's todo list is, read every 20 s while its row is on screen and the screen is started; null when the host cannot read it. */
@Composable
private fun rememberTodoBar(runtime: HostRuntime, agentId: String, working: Boolean): TodoBar? {
    var bar by remember(agentId) { mutableStateOf<TodoBar?>(null) }
    val lifecycle = LocalLifecycleOwner.current.lifecycle
    LaunchedEffect(runtime, agentId, working) {
        if (!working) { bar = null; return@LaunchedEffect }
        lifecycle.repeatOnLifecycle(Lifecycle.State.STARTED) {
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

@Composable
private fun PipelineRowItem(runtime: HostRuntime, row: PipelineRow, onOpen: (String) -> Unit) {
    val agent = runtime.state.collectAsStateWithLifecycleCompat().value.agents[row.agentId]
    val todo = rememberTodoBar(runtime, row.agentId, row.tone == Tone.Building && agent?.state == AgentState.AGENT_STATE_WORKING)
    val tone = toneColor(row.tone)
    Column(
        Modifier.fillMaxWidth().heightIn(min = 48.dp).clickable { onOpen(row.agentId) }.padding(horizontal = 20.dp, vertical = 8.dp).testTag("run-row-${row.agentId}"),
        verticalArrangement = Arrangement.spacedBy(4.dp),
    ) {
        Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
            Text(row.title, Modifier.weight(1f), style = MaterialTheme.typography.bodyMedium, fontWeight = FontWeight.Medium, maxLines = 1, overflow = TextOverflow.Ellipsis)
            Text("●", Modifier.clearAndSetSemantics { }, color = tone, style = MaterialTheme.typography.bodySmall)
            Text(tr(row.word), Modifier.testTag("run-stage-${row.agentId}"), color = tone, style = MaterialTheme.typography.bodySmall, fontWeight = FontWeight.SemiBold)
        }
        Track(row)
        if (row.doing.isNotEmpty()) Text(row.doing, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 2, overflow = TextOverflow.Ellipsis)
        todo?.let { b ->
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                LinearProgressIndicator(progress = { b.done.toFloat() / b.total }, Modifier.weight(0.4f))
                Text(if (b.current != null) t("{done} of {total}, {current}", "done" to b.done, "total" to b.total, "current" to b.current) else t("{done} of {total}", "done" to b.done, "total" to b.total), Modifier.weight(0.6f), style = MaterialTheme.typography.bodySmall, maxLines = 1, overflow = TextOverflow.Ellipsis)
            }
        }
        if (agent != null) Text(if (agent.hostName.isNotEmpty()) t("{model} on {host}", "model" to modelLine(agent), "host" to agent.hostName) else modelLine(agent), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
    }
}

/**
 * The workers' rows, most urgent first (what needs the user, then what is on its way to them, then what works), and the
 * newest few merged pull requests as one line each. The rest of the merged ones are only in the run's count.
 */
@Composable
internal fun PipelineRows(runtime: HostRuntime, p: Pipeline, onOpen: (String) -> Unit) {
    Column(Modifier.testTag("run-rows")) {
        p.rows.forEach { PipelineRowItem(runtime, it, onOpen) }
        p.recent.take(3).forEach { m ->
            Row(
                Modifier.fillMaxWidth().heightIn(min = 48.dp).clickable(enabled = m.agentId.isNotEmpty()) { onOpen(m.agentId) }.padding(horizontal = 20.dp).testTag("run-merged-${m.number}"),
                verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                Icon(Lucide.Check, null, Modifier.size(14.dp), tint = stateColors.done)
                Text(t("{number} merged", "number" to "#${m.number}"), style = MaterialTheme.typography.bodySmall, fontWeight = FontWeight.SemiBold)
                Text(m.title, Modifier.weight(1f), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
            }
        }
    }
}
