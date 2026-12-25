package dev.agentmesh.android.ui

import dev.agentmesh.android.store.toMillis
import kotlinx.coroutines.flow.flowOn
import kotlinx.coroutines.Dispatchers
import androidx.compose.runtime.setValue
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.mutableStateOf
import dev.agentmesh.android.store.HostState
import dev.agentmesh.android.derive.waitingFor
import dev.agentmesh.android.derive.tab
import dev.agentmesh.android.derive.shortName
import dev.agentmesh.android.derive.shownTitle
import dev.agentmesh.android.derive.lastActivityMillis
import dev.agentmesh.android.derive.isLead
import dev.agentmesh.android.derive.askText
import dev.agentmesh.android.derive.WaitingKind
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
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tr

/** One line of the bell's panel: what waits for the user, or what a host told them ([key] by its event). */
data class BellLine(val key: String, val hostId: String, val hostName: String, val agentId: String, val kind: String, val title: String, val body: String, val atMs: Long, val tab: Tab, val unread: Boolean = false, /** The host's notice, whose texts are drawn through `tr`; a waiting line's are names and messages. */ val notice: Boolean = false)

/** The notices for the user that none of their devices has read, in the panel or in their run's chat; from a host that keeps no marks, those since [seen] here. */
fun unreadNotices(s: HostState, seen: Long): List<ActivityItem> = s.activity.filter { n ->
    n.notice.forUser && n.seq > maxOf(s.activityRead ?: seen, s.runs[s.agents[n.notice.agentId]?.runId]?.readSeq ?: 0L)
}

private val ASKS = setOf("question", "plan", "permission", "needs", "input")

/** A host's part of the panel: what waits for the user, every notice for them (the unread ones marked), and the newest notice these lines were built from. */
private class Bell(val hostId: String, val waiting: List<BellLine>, val told: List<BellLine>, val upTo: Long)

private fun bellOf(hostId: String, name: String, s: HostState, seen: Long): Bell {
    val waits = waitingFor(s).distinctBy { it.kind to it.key }
    val waiting = waits.map { w ->
        val lead = isLead(w.agent) && !w.run?.title.isNullOrEmpty()
        BellLine("$hostId:w:${w.kind}:${w.key}", hostId, name, w.agent.id, if (w.kind == WaitingKind.Plan) "plan" else if (w.kind == WaitingKind.Pr) "ready" else "question", if (lead) w.run!!.title else shortName(w.agent), askText(w), (w.message?.createdAt?.toMillis() ?: w.agent.lastActivityMillis()) - s.clockSkewMs, w.tab())
    }
    val asking = waits.mapTo(HashSet()) { it.agent.id }
    val unread = unreadNotices(s, seen).mapTo(HashSet()) { it.seq }
    // What waits says it already, at the top.
    val told = s.activity.filter { it.notice.forUser && !(it.notice.agentId in asking && it.notice.kind in ASKS) }.map {
        val n = it.notice
        BellLine("$hostId:${it.seq}", hostId, name, n.agentId, n.kind, s.agents[n.agentId].let { a -> shownTitle(n.title, a, s.runs[a?.runId]) }, n.body, it.atMs, if (n.kind == "ready") Tab.Details else if (n.tab == "terminal") Tab.Terminal else Tab.Chat, it.seq in unread, notice = true)
    }
    return Bell(hostId, waiting, told, s.activity.maxOfOrNull { it.seq } ?: 0L)
}

/**
 * The bell's panel: what waits for the user, until it is answered, and what is new to them, which is read by being shown
 * here: it stays while the panel is open and is gone the next time. What was read is not kept in sight.
 */
@Composable
fun ActivityScreen(onBack: () -> Unit, onOpen: (hostId: String, agentId: String, tab: Tab) -> Unit) {
    val container = LocalContainer.current
    val runtimes by container.runtimes.collectAsStateWithLifecycleCompat()
    val seen by container.prefs.activitySeen.collectAsStateWithLifecycleCompat()
    val lines by remember(runtimes, seen) {
        val rts = runtimes.values.toList()
        if (rts.isEmpty()) flowOf(emptyList())
        else combine(rts.map { it.state }) { states -> rts.mapIndexed { i, rt -> bellOf(rt.hostId, rt.host?.name ?: rt.hostId, states[i], seen[rt.hostId] ?: 0L) } }.flowOn(Dispatchers.Default)
    }.collectAsStateWithLifecycleCompat(null)
    // What was new at some time while the panel is open.
    var kept by rememberSaveable { mutableStateOf(emptyList<String>()) }
    LaunchedEffect(lines) {
        // Only what the panel shows is read: a notice that came since is in the next lines.
        val shown = lines ?: return@LaunchedEffect
        kept = kept + shown.flatMap { it.told }.filter { it.unread && it.key !in kept }.map { it.key }
        shown.filter { it.upTo > 0 }.forEach { b -> container.prefs.markActivitySeen(b.hostId, b.upTo); runtimes[b.hostId]?.markRead("", b.upTo) }
    }
    val waiting = lines.orEmpty().flatMap { it.waiting }.sortedByDescending { it.atMs }
    val new = lines.orEmpty().flatMap { it.told }.filter { it.unread || it.key in kept }.sortedByDescending { it.atMs }
    val many = runtimes.size > 1
    val now = rememberNowMs(false)
    Scaffold(topBar = { PageBar(t("Activity"), onBack) }) { pad ->
        LazyColumn(Modifier.inScaffold(pad).fillMaxSize().testTag("activity")) {
            if (lines != null && waiting.isEmpty() && new.isEmpty()) item { Text(t("Nothing new."), Modifier.padding(20.dp).testTag("activity-empty"), color = MaterialTheme.colorScheme.onSurfaceVariant) }
            fun group(title: String, of: List<BellLine>, waits: Boolean) {
                if (of.isEmpty()) return
                item(key = title, contentType = "title") { Text(title, Modifier.padding(start = 20.dp, top = 16.dp, bottom = 4.dp), style = MaterialTheme.typography.titleSmall, color = if (waits) rail.needText else MaterialTheme.colorScheme.onSurfaceVariant) }
                items(of, key = { it.key }, contentType = { "line" }) { BellRow(it, waits, many, now) { onOpen(it.hostId, it.agentId, it.tab) } }
            }
            group(t("Waiting for you"), waiting, true)
            group(t("New"), new, false)
        }
    }
}

@Composable
private fun BellRow(l: BellLine, waits: Boolean, many: Boolean, now: Long, onClick: () -> Unit) {
    Row(Modifier.fillMaxWidth().clickable(enabled = l.agentId.isNotEmpty(), onClick = onClick).padding(horizontal = 20.dp, vertical = 12.dp).testTag("activity-row"), horizontalArrangement = Arrangement.spacedBy(16.dp)) {
        Icon(kindIcon(l.kind), null, Modifier.padding(top = 2.dp).size(20.dp), tint = if (waits) rail.needText else MaterialTheme.colorScheme.onSurfaceVariant)
        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
            Text(if (l.notice) tr(l.title) else l.title, style = MaterialTheme.typography.titleSmall, maxLines = 3, overflow = TextOverflow.Ellipsis)
            if (l.body.isNotEmpty()) Text(if (l.notice) tr(l.body) else l.body, style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 2, overflow = TextOverflow.Ellipsis)
            if (many) Text(l.hostName, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
        if (l.atMs > 0) Text(shortWhen(l.atMs, now), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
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
