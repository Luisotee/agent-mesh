package dev.agentmesh.android.ui

import dev.agentmesh.android.derive.shortWhen
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.material3.Icon
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.notify.Tab
import dev.agentmesh.android.store.ActivityItem
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.flowOf

/** One row of the Activity list, on the host it came from. */
data class ActivityRow(val hostId: String, val hostName: String, val item: ActivityItem)

/** What each kind of notice is called in the list (the desktop's words). */
val ACTIVITY_KINDS = mapOf(
    "input" to "Needs you", "plan" to "Plan", "question" to "Question", "report" to "Report", "failed" to "Failed", "exited" to "Exited",
    "limited" to "Usage limit", "error" to "Error", "finished" to "Finished", "ready" to "Ready to merge",
    "guidance" to "Guidance or knowledge changed", "answered" to "Answered you", "experiments" to "Claude experiment",
)

/** The rows of every host, newest first (by the host's clock, then the event's number). */
fun activityRows(rows: List<ActivityRow>): List<ActivityRow> = rows.sortedWith(compareByDescending<ActivityRow> { it.item.atMs }.thenByDescending { it.item.seq })

/**
 * Activity: what the hosts decided to tell the user (`UserNotice` events since the app connected), the ones that were for
 * them and the ones that only informed (a worker's plan to a lead that decides it). The desktop's Activity list. A tap opens
 * the agent; looking at the list counts everything on it as read (the bell's mark).
 */
@Composable
fun ActivityScreen(onBack: () -> Unit, onOpen: (hostId: String, agentId: String, tab: Tab) -> Unit) {
    val container = LocalContainer.current
    val runtimes by container.runtimes.collectAsStateWithLifecycleCompat()
    val hosts by container.hosts.hosts.collectAsStateWithLifecycleCompat()
    val rows by remember(runtimes) {
        if (runtimes.isEmpty()) flowOf(emptyList())
        else combine(runtimes.values.map { rt -> rt.state }) { states ->
            runtimes.values.toList().flatMapIndexed { i, rt -> states[i].activity.map { ActivityRow(rt.hostId, rt.host?.name ?: rt.hostId, it) } }
        }
    }.collectAsStateWithLifecycleCompat(emptyList())
    // Open, everything shown counts as read.
    LaunchedEffect(rows) { rows.groupBy { it.hostId }.forEach { (h, r) -> val newest = r.maxOf { it.item.seq }; container.prefs.markActivitySeen(h, newest); container.runtimes.value[h]?.markRead("", newest) } }
    val shown = remember(rows) { activityRows(rows) }
    val many = hosts.size > 1
    val now = rememberNowMs(false)
    Scaffold(topBar = { PageBar("Activity", onBack) }) { pad ->
        if (shown.isEmpty()) {
            Text("Nothing yet.", Modifier.inScaffold(pad).padding(16.dp).testTag("activity-empty"), color = MaterialTheme.colorScheme.onSurfaceVariant)
        } else LazyColumn(Modifier.inScaffold(pad).fillMaxSize().testTag("activity")) {
            items(shown, key = { "${it.hostId}:${it.item.seq}" }) { r ->
                val n = r.item.notice
                val open = { onOpen(r.hostId, n.agentId, if (n.kind == "ready") Tab.Details else if (n.tab == "terminal") Tab.Terminal else Tab.Chat) }
                Row(Modifier.fillMaxWidth().clickable(enabled = n.agentId.isNotEmpty(), onClick = open).padding(horizontal = 20.dp, vertical = 12.dp).testTag("activity-row"), horizontalArrangement = Arrangement.spacedBy(16.dp)) {
                    Icon(kindIcon(n.kind), ACTIVITY_KINDS[n.kind] ?: n.kind, Modifier.padding(top = 2.dp).size(20.dp), tint = if (n.forUser) rail.needText else MaterialTheme.colorScheme.onSurfaceVariant)
                    Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                        Text(n.title, style = MaterialTheme.typography.titleSmall, maxLines = 3, overflow = TextOverflow.Ellipsis)
                        if (n.body.isNotEmpty()) Text(n.body, style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 2, overflow = TextOverflow.Ellipsis)
                        if (many) Text(r.hostName, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                    if (r.item.atMs > 0) Text(shortWhen(r.item.atMs, now), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
            }
        }
    }
}

private fun kindIcon(kind: String): ImageVector = when (kind) {
    "input", "question" -> Lucide.MessageCircleQuestionMark
    "plan" -> Lucide.ListChecks
    "ready" -> Lucide.GitPullRequest
    "failed", "error", "limited" -> Lucide.TriangleAlert
    "exited" -> Lucide.CircleX
    "guidance" -> Lucide.BookOpen
    "experiments" -> Lucide.FlaskConical
    else -> Lucide.CircleCheck
}
