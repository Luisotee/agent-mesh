package dev.agentmesh.android.ui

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
import androidx.compose.material.icons.filled.Refresh
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.store.ConnState
import dev.agentmesh.gen.agentmesh.v1.Schedule
import dev.agentmesh.gen.agentmesh.v1.ScheduleEventKind
import dev.agentmesh.gen.agentmesh.v1.ScheduleMode
import dev.agentmesh.gen.agentmesh.v1.ScheduleRun
import dev.agentmesh.gen.agentmesh.v1.ScheduleTrigger
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

private fun scheduleTime(seconds: Long): String = SimpleDateFormat("MM-dd HH:mm", Locale.getDefault()).format(Date(seconds * 1000))

private fun triggerText(s: Schedule): String =
    when (s.trigger.triggerCase) {
        ScheduleTrigger.TriggerCase.CRON -> {
            val c = s.trigger.cron
            "cron ${c.spec}" + if (c.timezone.isNotEmpty()) " (${c.timezone})" else ""
        }
        ScheduleTrigger.TriggerCase.EVENT -> {
            val e = s.trigger.event
            val kind = when (e.kind) {
                ScheduleEventKind.SCHEDULE_EVENT_KIND_PR_OPENED -> "pr_opened"
                ScheduleEventKind.SCHEDULE_EVENT_KIND_CI_FAILED -> "ci_failed"
                ScheduleEventKind.SCHEDULE_EVENT_KIND_RUN_FINISHED -> "run_finished"
                else -> "event"
            }
            listOf(kind, e.repo, e.runId).filter { it.isNotEmpty() }.joinToString(" ")
        }
        else -> "—"
    }

private fun targetText(s: Schedule): String =
    if (s.target.mode == ScheduleMode.SCHEDULE_MODE_WORKER) "worker in ${s.target.runId} (${s.target.repo})"
    else "run \"${s.target.title}\" in ${s.target.repo}"

private fun statusText(r: ScheduleRun): String =
    r.status.name.removePrefix("SCHEDULE_RUN_STATUS_").lowercase() + " · " + scheduleTime(r.at.seconds)

/**
 * The host's schedules: each trigger, what it starts and its newest firing, with Enable/Disable and the run history.
 * Editing and creating one are the desktop's for now; the phone shows and steers.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun SchedulesScreen(runtime: HostRuntime, onBack: () -> Unit) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val connected = state.conn is ConnState.Ready
    val scope = rememberCoroutineScope()
    var schedules by remember { mutableStateOf<List<Schedule>>(emptyList()) }
    var error by remember { mutableStateOf("") }
    var loading by remember { mutableStateOf(true) }
    var reload by remember { mutableIntStateOf(0) }
    var historyFor by remember { mutableStateOf<String?>(null) }
    var history by remember { mutableStateOf<List<ScheduleRun>>(emptyList()) }

    LaunchedEffect(connected, reload) {
        if (!connected) return@LaunchedEffect
        loading = true
        try {
            schedules = runtime.awaitApi().listSchedules()
            error = ""
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            error = say(e)
        } finally {
            loading = false
        }
    }

    Scaffold(topBar = {
        TopAppBar(
            title = { Text("Schedules · ${runtime.host?.name ?: "Host"}") },
            navigationIcon = { IconButton(onClick = onBack) { Icon(Icons.AutoMirrored.Filled.ArrowBack, "Back") } },
            actions = { IconButton(onClick = { reload++ }, enabled = connected) { Icon(Icons.Default.Refresh, "Refresh") } },
        )
    }) { pad ->
        when {
            !connected -> Text("Connect to the host to see its schedules.", Modifier.padding(pad).padding(16.dp), color = MaterialTheme.colorScheme.onSurfaceVariant)
            loading && schedules.isEmpty() -> SkeletonRows("Loading the schedules", Modifier.padding(pad).padding(16.dp), rows = 4)
            schedules.isEmpty() && error.isNotEmpty() -> Text(error, Modifier.padding(pad).padding(16.dp), color = MaterialTheme.colorScheme.error)
            schedules.isEmpty() -> Text("No schedules yet. Make one from the desktop app or `mesh schedule add`.", Modifier.padding(pad).padding(16.dp), color = MaterialTheme.colorScheme.onSurfaceVariant)
            else -> Column(Modifier.padding(pad)) {
                if (error.isNotEmpty()) {
                    Text(error, Modifier.padding(horizontal = 16.dp, vertical = 8.dp), color = MaterialTheme.colorScheme.error)
                }
                LazyColumn(Modifier.fillMaxSize().testTag("schedules")) {
                    items(schedules, key = { it.id }) { s ->
                        Column(Modifier.fillMaxWidth().padding(horizontal = 16.dp, vertical = 10.dp), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                            Row(Modifier.fillMaxWidth()) {
                                Text(s.name, style = MaterialTheme.typography.titleMedium, modifier = Modifier.weight(1f))
                                Text(if (s.enabled) "on" else "off", style = MaterialTheme.typography.labelMedium, color = if (s.enabled) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.onSurfaceVariant)
                            }
                            Text(triggerText(s), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                            Text(targetText(s), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                            Text(if (s.hasLastRun()) statusText(s.lastRun) else "never fired", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                            Row {
                                TextButton(onClick = {
                                    scope.launch {
                                        try {
                                            if (s.enabled) runtime.awaitApi().disableSchedule(s.id) else runtime.awaitApi().enableSchedule(s.id)
                                            error = ""
                                            reload++
                                        } catch (e: CancellationException) {
                                            throw e
                                        } catch (e: Exception) {
                                            error = say(e)
                                        }
                                    }
                                }) { Text(if (s.enabled) "Disable" else "Enable") }
                                TextButton(onClick = {
                                    scope.launch {
                                        if (historyFor == s.id) { historyFor = null; return@launch }
                                        try {
                                            history = runtime.awaitApi().listScheduleRuns(s.id)
                                            historyFor = s.id
                                            error = ""
                                        } catch (e: CancellationException) {
                                            throw e
                                        } catch (e: Exception) {
                                            error = say(e)
                                        }
                                    }
                                }) { Text("History") }
                            }
                            if (historyFor == s.id) {
                                if (history.isEmpty()) Text("No runs yet.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                                history.forEach { r ->
                                    Text(
                                        "${scheduleTime(r.at.seconds)}  ${r.status.name.removePrefix("SCHEDULE_RUN_STATUS_").lowercase()}" +
                                            (if (r.runId.isNotEmpty()) "  run ${r.runId}" else if (r.detail.isNotEmpty()) "  ${r.detail}" else ""),
                                        style = MaterialTheme.typography.bodySmall,
                                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                                    )
                                }
                            }
                        }
                        HorizontalDivider()
                    }
                }
            }
        }
    }
}
