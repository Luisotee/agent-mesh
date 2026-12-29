package dev.agentmesh.android.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarDuration
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.SnackbarResult
import androidx.compose.material3.SwipeToDismissBox
import androidx.compose.material3.SwipeToDismissBoxValue
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.rememberSwipeToDismissBoxState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.CustomAccessibilityAction
import androidx.compose.ui.semantics.customActions
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.repeatOnLifecycle
import dev.agentmesh.android.derive.WaitingKind
import dev.agentmesh.android.derive.answerTab
import dev.agentmesh.android.derive.askText
import dev.agentmesh.android.derive.isLead
import dev.agentmesh.android.derive.lastActivityMillis
import dev.agentmesh.android.derive.shortWhen
import dev.agentmesh.android.derive.shownName
import dev.agentmesh.android.derive.shownTitle
import dev.agentmesh.android.derive.tab
import dev.agentmesh.android.derive.waitingFor
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tr
import dev.agentmesh.android.notify.Tab
import dev.agentmesh.android.notify.brief
import dev.agentmesh.android.store.ActivityItem
import dev.agentmesh.android.store.HostState
import dev.agentmesh.android.store.toMillis
import dev.agentmesh.android.ui.home.projectOf
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.flow.flowOn
import kotlinx.coroutines.launch

/**
 * One row of the bell: what waits for the user, or what a lead's run told them ([key] by its newest event). [seqs] are
 * the notices the row stands for, which opening or clearing it reads; none for what waits.
 */
data class BellLine(
    val key: String, val hostId: String, val hostName: String, val agentId: String, val title: String, val body: String, val atMs: Long, val tab: Tab,
    val seqs: List<Long> = emptyList(), val failed: Boolean = false, val run: String = "",
)

private val ASKS = setOf("question", "plan", "permission", "needs", "input")

/**
 * What the user was told and has neither opened nor cleared, oldest first. A host that keeps no list is read from what it
 * told and how far the user has read, or than [seen] here where it keeps no marks either.
 */
fun news(s: HostState, seen: Long): List<ActivityItem> = s.unread ?: s.activity.filter { n ->
    n.notice.forUser && n.notice.kind !in ASKS && n.seq !in s.hidden && n.seq > maxOf(s.activityRead ?: seen, s.runs[s.agents[n.notice.agentId]?.runId]?.readSeq ?: 0L)
}

/** A host's part of the bell, and the notices behind what waits, which a look at it has seen. */
private class Bell(val waiting: List<BellLine>, val told: List<BellLine>, val asked: List<Long>)

private fun bellOf(hostId: String, name: String, s: HostState, seen: Long, cleared: Set<Pair<String, Long>>): Bell {
    val waits = waitingFor(s).distinctBy { it.kind to it.key }
    val waiting = waits.map { w ->
        val lead = isLead(w.agent) && !w.run?.title.isNullOrEmpty()
        BellLine("$hostId:w:${w.kind}:${w.key}", hostId, name, w.agent.id, if (lead) w.run!!.title else shownName(w.agent, w.run), askText(w), (w.message?.createdAt?.toMillis() ?: w.agent.lastActivityMillis()) - s.clockSkewMs, w.tab(s.permissions), run = w.agent.runId)
    }
    val asking = waits.mapTo(HashSet()) { it.agent.id }
    val leads = s.agents.values.filter(::isLead).associateBy { it.runId }
    val rows = LinkedHashMap<String, BellLine>()
    // Newest first, so that a row says the last word of its lead. A pull request that waits for the user's merge is at the top already.
    for (item in news(s, seen).asReversed()) {
        val n = item.notice
        if (hostId to item.seq in cleared || (n.kind == "ready" && n.agentId in asking)) continue
        val a = s.agents[n.agentId]
        val run = a?.let { s.runs[it.runId] }
        val runId = a?.runId.orEmpty()
        val had = rows[runId]
        val failed = n.kind == "failed" || n.kind == "error"
        if (runId.isNotEmpty() && had != null) {
            rows[runId] = had.copy(seqs = had.seqs + item.seq, failed = had.failed || failed)
            continue
        }
        val own = a?.let { shownName(it, run) }
        val title = leads[runId]?.let { shownName(it, run) } ?: own ?: tr(n.title)
        val said = brief(tr(n.body))
        // Under the lead's own title, its name is not said again.
        val told = if (n.kind == "answered" && own == title) t("Answered you") else tr(shownTitle(n.title, a, run))
        val body = when {
            said.isNotEmpty() && (own == null || own == title) -> said
            said.isNotEmpty() -> "$own: $said"
            a != null -> told
            else -> ""
        }
        val tab = if (n.kind == "ready") Tab.Details else if (n.tab == "terminal") answerTab(Tab.Terminal, s.permissions, n.agentId) else Tab.Chat
        rows[runId.ifEmpty { "${item.seq}" }] = BellLine("$hostId:${item.seq}", hostId, name, a?.id.orEmpty(), title, body, item.atMs - s.clockSkewMs, tab, listOf(item.seq), failed, runId)
    }
    // By the number each row carries, so one that came before the app was opened is seen too.
    val asked = s.waiting.orEmpty().filter { it.forUser && it.noticeSeq > 0 }.map { it.noticeSeq }
    return Bell(waiting, rows.values.toList(), asked)
}

/**
 * The bell: what waits for the user, until it is answered, and what they were told and have neither opened nor cleared,
 * one row a lead. Looking reads nothing: a row goes when it is opened or cleared (undone for a moment).
 */
@Composable
fun ActivityScreen(onBack: () -> Unit, onOpen: (hostId: String, agentId: String, tab: Tab) -> Unit) {
    val container = LocalContainer.current
    val runtimes by container.runtimes.collectAsStateWithLifecycleCompat()
    val seen by container.prefs.activitySeen.collectAsStateWithLifecycleCompat()
    // What was cleared and the hosts are not told of yet, as host and notice.
    val cleared = remember { mutableStateListOf<Pair<String, Long>>() }
    val unfolded = remember { mutableStateListOf<BellLine>() }
    val hidden = cleared.toSet()
    val bells by remember(runtimes, seen, hidden) {
        val rts = runtimes.values.toList()
        if (rts.isEmpty()) flowOf(emptyList())
        else combine(rts.map { it.state }) { states -> rts.mapIndexed { i, rt -> bellOf(rt.hostId, rt.host?.name ?: rt.hostId, states[i], seen[rt.hostId] ?: 0L, hidden) } }.flowOn(Dispatchers.Default)
    }.collectAsStateWithLifecycleCompat(null)
    fun tell(rows: List<Pair<String, Long>>) {
        rows.groupBy({ it.first }, { it.second }).forEach { (host, seqs) -> container.runtimes.value[host]?.markNotices(seqs) }
    }
    DisposableEffect(Unit) {
        onDispose {
            tell(cleared.toList() + unfolded.flatMap { l -> l.seqs.map { l.hostId to it } })
        }
    }
    val waiting = bells.orEmpty().flatMap { it.waiting }.sortedByDescending { it.atMs }
    val new = bells.orEmpty().flatMap { it.told }.sortedByDescending { it.atMs }
    // What is shown here has been seen: its notifications go, here and on the other devices.
    val lifecycle = LocalLifecycleOwner.current
    val shown = runtimes.keys.zip(bells.orEmpty()).associate { (host, b) -> host to (b.asked + b.told.flatMap { it.seqs }) }
    LaunchedEffect(shown) {
        lifecycle.repeatOnLifecycle(Lifecycle.State.RESUMED) {
            shown.forEach { (host, seqs) ->
                container.notifier.withdraw(host) { seq, _, _ -> seq in seqs }
                container.runtimes.value[host]?.markSeen(seqs)
            }
        }
    }
    val snackbar = remember { SnackbarHostState() }
    val scope = rememberCoroutineScope()
    fun clear(lines: List<BellLine>) {
        val rows = lines.flatMap { l -> l.seqs.map { l.hostId to it } }
        if (rows.isEmpty()) return
        cleared.addAll(rows)
        // An earlier clear's time is up: it is told now.
        snackbar.currentSnackbarData?.dismiss()
        scope.launch {
            if (snackbar.showSnackbar(t("Cleared {n}", "n" to lines.size), actionLabel = t("Undo"), duration = SnackbarDuration.Short) == SnackbarResult.Dismissed) tell(rows)
            cleared.removeAll(rows.toSet())
        }
    }
    val many = runtimes.size > 1
    val now = rememberNowMs(false)
    Scaffold(topBar = { PageBar(t("Activity"), onBack) }, snackbarHost = { SnackbarHost(snackbar) }) { pad ->
        LazyColumn(Modifier.inScaffold(pad).fillMaxSize().testTag("activity")) {
            if (bells != null && waiting.isEmpty() && new.isEmpty()) item { Text(t("Nothing new."), Modifier.padding(20.dp).testTag("activity-empty"), color = MaterialTheme.colorScheme.onSurfaceVariant) }
            if (waiting.isNotEmpty()) {
                item(key = "waiting", contentType = "title") { Heading(t("Waiting for you"), waits = true) }
                items(waiting, key = { it.key }, contentType = { "line" }) { l -> BellRow(l, true, many, now, false) { onOpen(l.hostId, l.agentId, l.tab) } }
            }
            if (new.isNotEmpty()) {
                item(key = "new", contentType = "title") { Heading(t("New"), waits = false) { TextButton({ clear(new) }) { Text(t("Clear")) } } }
                items(new, key = { it.key }, contentType = { "new" }) { l ->
                    val swipe = rememberSwipeToDismissBoxState()
                    LaunchedEffect(swipe.currentValue) {
                        if (swipe.currentValue != SwipeToDismissBoxValue.Settled) {
                            swipe.snapTo(SwipeToDismissBoxValue.Settled)
                            clear(listOf(l))
                        }
                    }
                    val label = t("Clear this one")
                    SwipeToDismissBox(
                        swipe,
                        backgroundContent = { Box(Modifier.fillMaxSize().background(MaterialTheme.colorScheme.surfaceVariant).padding(horizontal = 24.dp), contentAlignment = Alignment.CenterEnd) { Icon(Lucide.Check, null) } },
                        Modifier.semantics { customActions = listOf(CustomAccessibilityAction(label) { clear(listOf(l)); true }) },
                    ) {
                        BellRow(l, false, many, now, unfolded.any { it.key == l.key }) {
                            // With nowhere to go it shows whole, and is read as the screen is left.
                            if (l.agentId.isEmpty()) {
                                if (unfolded.none { it.key == l.key }) unfolded.add(l)
                            } else {
                                container.runtimes.value[l.hostId]?.markNotices(l.seqs)
                                onOpen(l.hostId, l.agentId, l.tab)
                            }
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun Heading(title: String, waits: Boolean, action: @Composable () -> Unit = {}) {
    Row(Modifier.fillMaxWidth().heightIn(min = 48.dp).padding(start = 20.dp, end = 8.dp), verticalAlignment = Alignment.CenterVertically) {
        Text(title, Modifier.weight(1f), style = MaterialTheme.typography.titleSmall, color = if (waits) rail.needText else MaterialTheme.colorScheme.onSurfaceVariant)
        action()
    }
}

@Composable
private fun BellRow(l: BellLine, waits: Boolean, many: Boolean, now: Long, whole: Boolean, onClick: () -> Unit) {
    val runtimes by LocalContainer.current.runtimes.collectAsStateWithLifecycleCompat()
    val project = runtimes[l.hostId]?.state?.value?.agents?.get(l.agentId)?.let { projectOf(l.hostId, it) }
    // Opaque, so the swipe's ground shows only where the row has left.
    Row(Modifier.fillMaxWidth().background(MaterialTheme.colorScheme.background).clickable(onClick = onClick).padding(horizontal = 20.dp, vertical = 12.dp).testTag("activity-row"), horizontalArrangement = Arrangement.spacedBy(14.dp)) {
        Box(Modifier.padding(top = 2.dp).size(36.dp).background(project?.let { toneOf(it.colour).color } ?: rail.agent, RoundedCornerShape(11.dp)), contentAlignment = Alignment.Center) {
            Icon(project?.let { projectIcon(it.icon) } ?: Lucide.Bell, null, Modifier.size(20.dp), tint = rail.ink)
        }
        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalAlignment = Alignment.CenterVertically) {
                if (l.failed) Icon(Lucide.TriangleAlert, t("Failed"), Modifier.size(16.dp), tint = MaterialTheme.colorScheme.error)
                Text(l.title, Modifier.weight(1f, fill = false), style = MaterialTheme.typography.titleSmall, color = if (waits) rail.needText else MaterialTheme.colorScheme.onSurface, maxLines = if (l.agentId.isEmpty()) 3 else 1, overflow = TextOverflow.Ellipsis)
                if (l.seqs.size > 1) Text("×${l.seqs.size}", style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            if (l.body.isNotEmpty()) Text(l.body, style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = if (whole) Int.MAX_VALUE else 2, overflow = TextOverflow.Ellipsis)
            if (many) Text(l.hostName, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
        if (l.atMs > 0) Text(shortWhen(l.atMs, now), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
    }
}
