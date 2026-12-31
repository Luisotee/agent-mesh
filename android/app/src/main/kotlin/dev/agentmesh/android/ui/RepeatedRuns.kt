package dev.agentmesh.android.ui

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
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
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.ProjectTab
import dev.agentmesh.android.derive.isGroupFolder
import dev.agentmesh.android.lang.languageLocale
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.store.toMillis
import dev.agentmesh.gen.agentmesh.v1.Schedule
import dev.agentmesh.gen.agentmesh.v1.ScheduleEventKind
import dev.agentmesh.gen.agentmesh.v1.ScheduleRunStatus
import java.text.DateFormat
import java.util.Date
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch

/**
 * What starts by itself in a project, whoever set it up, with a switch and a way to delete it (asked first). Nothing shows
 * while there is none. The host has no event for it, so it is read on opening the page and after each act.
 */
@Composable
fun RepeatedRuns(runtime: HostRuntime, tab: ProjectTab, canAct: Boolean) {
    var items by remember(runtime.hostId) { mutableStateOf(emptyList<Schedule>()) }
    var error by remember(runtime.hostId) { mutableStateOf("") }
    var again by remember { mutableIntStateOf(0) }
    var busy by remember { mutableStateOf(false) }
    var deleting by remember { mutableStateOf<AgentAction.DeleteSchedule?>(null) }
    val scope = rememberCoroutineScope()
    LaunchedEffect(runtime.hostId, again) {
        try {
            items = runtime.awaitApi().listSchedules()
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            error = say(e)
        }
    }
    val list = items.filter { s -> inProject(s.target.repo, tab) || tab.inside.any { inProject(s.target.repo, it) } }
    if (list.isEmpty() && error.isEmpty()) return
    Column(Modifier.fillMaxWidth().padding(top = 14.dp, bottom = 6.dp).testTag("repeated-runs")) {
        Text(t("Repeated runs"), Modifier.padding(start = 28.dp, bottom = 6.dp), style = MaterialTheme.typography.titleSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        list.forEach { s ->
            Row(Modifier.fillMaxWidth().heightIn(min = 58.dp).padding(start = 26.dp, end = 12.dp, top = 6.dp, bottom = 6.dp).testTag("schedule-${s.id}"), Arrangement.spacedBy(12.dp), Alignment.CenterVertically) {
                Icon(Lucide.Repeat, null, Modifier.size(20.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant)
                Column(Modifier.weight(1f), Arrangement.spacedBy(2.dp)) {
                    Text(s.name, style = MaterialTheme.typography.bodyLarge, maxLines = 2, overflow = TextOverflow.Ellipsis)
                    Line(whenOf(s))
                    Line(timesOf(s))
                    val last = s.lastRun
                    if (last.detail.isNotEmpty()) {
                        if (last.status == ScheduleRunStatus.SCHEDULE_RUN_STATUS_FAILED) Line(t("The last one failed: {why}", "why" to last.detail), MaterialTheme.colorScheme.error)
                        else Line(t("The last one was skipped: {why}", "why" to last.detail))
                    }
                    if (s.createdBy.name.isNotEmpty()) Line(t("Set up by {name}", "name" to s.createdBy.name))
                    if (!s.enabled) {
                        if (s.offReason.isNotEmpty()) Line(t("Off: {why}", "why" to s.offReason))
                        else if (s.offBy.name.isNotEmpty()) Line(t("Switched off by {name}", "name" to s.offBy.name))
                    }
                }
                Switch(
                    s.enabled,
                    { on ->
                        busy = true
                        error = ""
                        scope.launch {
                            try {
                                runtime.awaitApi().switchSchedule(s.id, on)
                                again++
                            } catch (e: CancellationException) {
                                throw e
                            } catch (e: Exception) {
                                error = say(e)
                            } finally {
                                busy = false
                            }
                        }
                    },
                    Modifier.semantics { contentDescription = s.name }.testTag("schedule-on-${s.id}"), enabled = canAct && !busy,
                )
                if (canAct) IconButton(onClick = { deleting = AgentAction.DeleteSchedule(s.id, s.name) }, Modifier.size(48.dp).testTag("schedule-delete-${s.id}")) {
                    Icon(Lucide.Trash, t("Delete {name}", "name" to s.name), Modifier.size(20.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant)
                }
            }
        }
        if (error.isNotEmpty()) Text(error, Modifier.padding(horizontal = 28.dp).testTag("schedule-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
    }
    deleting?.let { a -> AgentActionDialog(runtime, a) { ok -> deleting = null; if (ok) again++ } }
}

@Composable
private fun Line(text: String, color: Color = MaterialTheme.colorScheme.onSurfaceVariant) {
    if (text.isNotEmpty()) Text(text, style = MaterialTheme.typography.bodySmall, color = color, maxLines = 3, overflow = TextOverflow.Ellipsis)
}

private fun inProject(repo: String, tab: ProjectTab): Boolean = if (tab.repo.isNotEmpty()) repo == tab.repo else tab.group.isNotEmpty() && isGroupFolder(repo, tab.group)

private fun whenOf(s: Schedule): String = when {
    s.trigger.hasCron() -> s.trigger.cron.let { if (it.timezone.isEmpty()) it.spec else "${it.spec} (${it.timezone})" }
    else -> when (s.trigger.event.kind) {
        ScheduleEventKind.SCHEDULE_EVENT_KIND_PR_OPENED -> t("When a pull request opens")
        ScheduleEventKind.SCHEDULE_EVENT_KIND_CI_FAILED -> t("When checks fail")
        ScheduleEventKind.SCHEDULE_EVENT_KIND_RUN_FINISHED -> t("When a run finishes")
        ScheduleEventKind.SCHEDULE_EVENT_KIND_DEPLOYED -> t("After a deploy")
        else -> ""
    }
}

private fun timesOf(s: Schedule): String {
    fun at(ms: Long) = DateFormat.getDateTimeInstance(DateFormat.SHORT, DateFormat.SHORT, languageLocale()).format(Date(ms))
    val next = if (s.hasNextFireAt()) at(s.nextFireAt.toMillis()) else ""
    val last = if (s.lastRun.hasAt()) at(s.lastRun.at.toMillis()) else ""
    return when {
        next.isNotEmpty() && last.isNotEmpty() -> t("Next {next}, last {last}", "next" to next, "last" to last)
        next.isNotEmpty() -> t("Next {next}", "next" to next)
        last.isNotEmpty() -> t("Last {last}", "last" to last)
        else -> ""
    }
}
