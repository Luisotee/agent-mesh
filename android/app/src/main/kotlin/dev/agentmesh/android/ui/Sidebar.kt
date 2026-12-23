package dev.agentmesh.android.ui

import android.content.Context
import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.combinedClickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Add
import androidx.compose.material.icons.filled.Close
import androidx.compose.material.icons.filled.MoreVert
import androidx.compose.material.icons.filled.Search
import androidx.compose.material.icons.filled.Settings
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.listSaver
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.derive.GroupRow
import dev.agentmesh.android.derive.HostSection
import dev.agentmesh.android.derive.modelLine
import dev.agentmesh.android.derive.LeadRow
import dev.agentmesh.android.derive.buildHosts
import dev.agentmesh.android.derive.groupsOf
import dev.agentmesh.android.derive.isLead
import dev.agentmesh.android.net.toJson
import dev.agentmesh.android.derive.ProjectRow
import dev.agentmesh.android.derive.QuotaTone
import dev.agentmesh.android.derive.ShellRow
import dev.agentmesh.android.derive.SidebarHost
import dev.agentmesh.android.derive.Waiting
import dev.agentmesh.android.derive.tab
import dev.agentmesh.android.derive.WorkerRow
import dev.agentmesh.android.derive.buildProjects
import dev.agentmesh.android.derive.cliChoices
import dev.agentmesh.android.derive.CliStateInfo
import dev.agentmesh.android.derive.cliName
import dev.agentmesh.android.derive.cliUnavailable
import androidx.lifecycle.repeatOnLifecycle
import dev.agentmesh.android.derive.anyWorking
import dev.agentmesh.android.derive.helpersLabel
import dev.agentmesh.android.derive.hueOf
import dev.agentmesh.android.derive.QuotaSection
import dev.agentmesh.android.derive.quotaSections
import dev.agentmesh.android.derive.quotaTip
import dev.agentmesh.android.derive.FooterBar
import dev.agentmesh.android.derive.quotaBars
import dev.agentmesh.android.derive.quotaColumns
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale
import dev.agentmesh.android.derive.repoName
import dev.agentmesh.android.derive.searchHosts
import dev.agentmesh.android.derive.statusSentence
import dev.agentmesh.android.derive.workersBusy
import dev.agentmesh.android.derive.tone
import dev.agentmesh.android.derive.visibleProjects
import dev.agentmesh.android.derive.waitingFor
import dev.agentmesh.android.notify.Tab
import dev.agentmesh.android.store.ConnState
import dev.agentmesh.android.ui.chat.isReadOnlyDevice
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.AgentWait
import dev.agentmesh.gen.agentmesh.v1.RunStatus
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.flow.flowOn
import kotlinx.coroutines.Dispatchers

/** A host as the drawer shows it: [note] says why it is down, empty while it is up. */
data class HostStatus(
    val hostId: String, val name: String, val up: Boolean, val loading: Boolean, val readOnly: Boolean, val note: String,
    /** The CLIs it can launch a plain agent on, each with its detected state (`HelloResponse.cli_info`, else `clis`, else its tiers on an older daemon). */
    val choices: List<CliStateInfo> = emptyList(),
)

/** One thing waiting on the user, on the host whose [runtime] it is. */
data class WaitingItem(val runtime: HostRuntime, val w: Waiting)

/** Everything the drawer and the home screen draw, across hosts: built from each host's state, equal when nothing a row shows changed. */
data class SidebarModel(
    val hosts: List<HostStatus>, val projects: List<ProjectRow>, val waiting: List<WaitingItem>, val unread: Int = 0,
    /** What each idle agent waits on, by host: the row's words, and which idle ones are live. */
    val agentWaits: Map<String, Map<String, AgentWait>> = emptyMap(),
    /** The same projects by host: its Setup chat, its super projects, then the projects no group holds (what the drawer draws when not searching). */
    val sections: List<HostSection> = emptyList(),
) {
    /** More than one host is paired: rows carry a host badge. */
    val many: Boolean get() = hosts.size > 1
    /** Hosts are paired but none has said anything yet. */
    val loading: Boolean get() = hosts.isNotEmpty() && hosts.all { it.loading }
    val runs: List<LeadRow> get() = projects.flatMap { it.runs }.distinctBy { it.hostId to it.run.id }.sortedWith(compareByDescending<LeadRow> { it.created }.thenBy { it.run.id })
}

private fun noteOf(c: ConnState): String = when (c) {
    is ConnState.Reconnecting -> "Offline: ${c.error}"
    is ConnState.Stopped -> connSentence(c)
    else -> ""
}

/** The model of every paired host, kept current while the screen is started. */
@Composable
fun rememberSidebar(): SidebarModel {
    val container = LocalContainer.current
    val hosts by container.hosts.hosts.collectAsStateWithLifecycleCompat()
    val runtimes by container.runtimes.collectAsStateWithLifecycleCompat()
    val pins by container.prefs.pins.collectAsStateWithLifecycleCompat()
    val seen by container.prefs.activitySeen.collectAsStateWithLifecycleCompat()
    val flow = remember(hosts, runtimes, pins, seen) {
        val rts = hosts.mapNotNull { runtimes[it.id] }
        // Hosts paired but their runtimes not built yet: still loading, not "no hosts".
        val loading = SidebarModel(hosts.map { HostStatus(it.id, it.name, up = false, loading = true, readOnly = false, note = "") }, emptyList(), emptyList())
        if (rts.isEmpty()) flowOf(loading)
        else combine(rts.map { it.state }) { states ->
            val side = ArrayList<SidebarHost>()
            val status = ArrayList<HostStatus>()
            val waiting = ArrayList<WaitingItem>()
            val waitsByHost = LinkedHashMap<String, Map<String, AgentWait>>()
            var unread = 0
            rts.forEachIndexed { i, rt ->
                val s = states[i]
                val w = waitingFor(s)
                val name = rt.host?.name ?: rt.hostId
                val up = s.conn is ConnState.Ready
                side.add(SidebarHost(rt.hostId, name, up, !s.synced && s.conn !is ConnState.Stopped && s.conn !is ConnState.Reconnecting, s.runs, s.agents, w.mapTo(HashSet()) { it.agent.id }, s.agentWaits, s.shells.orEmpty().map { ShellRow(it.id, it.repo, if (it.hasStartedAt()) it.startedAt.seconds * 1000 else 0L, it.exited) }, s.pullRequests, groupsOf(s.settings["projects.groups"]?.takeIf { it.isSet }?.value?.toJson())))
                status.add(
                    HostStatus(
                        rt.hostId, name, up, !s.synced && s.conn !is ConnState.Stopped && s.conn !is ConnState.Reconnecting, isReadOnlyDevice(s), noteOf(s.conn),
                        cliChoices(s.settings.keys, s.daemon),
                    ),
                )
                w.forEach { waiting.add(WaitingItem(rt, it)) }
                // Only what is for the user counts: the rest is in the list, but is no news.
                unread += s.activity.count { it.notice.forUser && it.seq > (seen[rt.hostId] ?: 0L) }
            }
            rts.forEachIndexed { i, rt -> waitsByHost[rt.hostId] = states[i].agentWaits }
            SidebarModel(status, buildProjects(side, pins), waiting, unread, waitsByHost, buildHosts(side, pins))
        }.flowOn(Dispatchers.Default).distinctUntilChanged()
    }
    // Until the first model is built, the paired hosts are loading (not "no hosts").
    return flow.collectAsStateWithLifecycleCompat(SidebarModel(hosts.map { HostStatus(it.id, it.name, up = false, loading = true, readOnly = false, note = "") }, emptyList(), emptyList())).value
}

/** What the drawer can do: each is a navigation or a sheet the app's root owns. */
class SidebarActions(
    val openAgent: (hostId: String, agentId: String, tab: Tab) -> Unit,
    val home: () -> Unit,
    val settings: () -> Unit,
    val live: () -> Unit,
    val newLead: (hostId: String, repo: String) -> Unit,
    val addAgent: (hostId: String, runId: String) -> Unit,
    val addProject: (hostId: String) -> Unit,
    /** A draft in a super project: a lead when [kind] is empty, else a plain agent on that CLI. */
    val newInGroup: (hostId: String, group: String, kind: String) -> Unit = { _, _, _ -> },
    /** The Setup row: starts the first-run assistant on [kind] (empty: the first CLI that can run here), or finds the one that runs, and opens its chat. */
    val startSetup: (hostId: String, kind: String) -> Unit = { _, _ -> },
    /** A plain agent on [kind] in the project at [repo]: a CLI like in a terminal, no task and no mesh. */
    val newAgent: (hostId: String, repo: String, kind: String) -> Unit = { _, _, _ -> },
    /** The Activity list: what the hosts decided to tell the user. */
    val activity: () -> Unit = {},
    /** A project's shell: open it, or start one in a folder (ending one is asked in a dialog, like stopping an agent). */
    val openShell: (hostId: String, shellId: String) -> Unit = { _, _ -> },
    /** [group] (a super project's name) instead of [repo]: the shell opens in the group's own folder. */
    val newShell: (hostId: String, repo: String, group: String) -> Unit = { _, _, _ -> },
)

private val stringSet = listSaver<Set<String>, String>(save = { it.toList() }, restore = { it.toSet() })

/** The drawer's content: search, what waits on the user, every project with its leads and their workers, and the quota. */
/** [active]: the drawer is in view (open, or always open); the quota is read only then. */
@Composable
fun SidebarContent(model: SidebarModel, current: Pair<String, String>?, a: SidebarActions, modifier: Modifier = Modifier, active: Boolean = true) {
    val container = LocalContainer.current
    val hidden by container.prefs.hidden.collectAsStateWithLifecycleCompat()
    var query by rememberSaveable { mutableStateOf("") }
    // The projects whose default fold the user flipped; a search opens everything it finds.
    var flipped by rememberSaveable(stateSaver = stringSet) { mutableStateOf(emptySet<String>()) }
    val searching = query.isNotBlank()
    // Opening the drawer must not raise the keyboard: the search field is for a tap, and the keyboard would cover the quota and the Settings row.
    val focus = androidx.compose.ui.platform.LocalFocusManager.current
    LaunchedEffect(active) {
        if (!active) return@LaunchedEffect
        androidx.compose.runtime.withFrameNanos {}
        focus.clearFocus()
        // Again once the slide has settled, where a focus request made on open would land.
        kotlinx.coroutines.delay(400)
        focus.clearFocus()
    }
    val found = remember(model.sections, query) { searchHosts(model.sections, query) }
    val hiddenRows = remember(model.projects, hidden) { if (searching) emptyList() else visibleProjects(model.projects, hidden).second }
    var showHidden by rememberSaveable { mutableStateOf(false) }
    // A run whose ended agents the user opened: device-local, keyed by host and run.
    var endedOpen by rememberSaveable(stateSaver = stringSet) { mutableStateOf(emptySet<String>()) }
    // An action that ends or renames something waits here for the user's yes.
    var pending by remember { mutableStateOf<Pair<String, AgentAction>?>(null) }
    val runtimes by container.runtimes.collectAsStateWithLifecycleCompat()
    pending?.let { (hostId, action) ->
        val rt = runtimes[hostId]
        if (rt == null) pending = null else AgentActionDialog(rt, action) { _ -> pending = null }
    }
    androidx.compose.runtime.CompositionLocalProvider(LocalAgentAction provides { host, action -> pending = host to action }) {
    Column(modifier.fillMaxHeight().testTag("sidebar")) {
        Row(Modifier.padding(start = 20.dp, end = 8.dp, top = 12.dp), verticalAlignment = Alignment.CenterVertically) {
            Text("agent-mesh", Modifier.weight(1f).clickable(onClick = a.home).testTag("sidebar-title"), style = MaterialTheme.typography.titleMedium, fontWeight = FontWeight.SemiBold)
        }
        OutlinedTextField(
            query, { query = it }, Modifier.fillMaxWidth().padding(horizontal = 12.dp, vertical = 8.dp).testTag("sidebar-search"), singleLine = true,
            placeholder = { Text("Search runs and agents") }, leadingIcon = { Icon(Icons.Default.Search, null) },
            trailingIcon = { if (searching) IconButton(onClick = { query = "" }) { Icon(Icons.Default.Close, "Clear the search") } },
            shape = RoundedCornerShape(24.dp),
        )
        LazyColumn(Modifier.weight(1f)) {
            model.hosts.filter { !it.up && it.note.isNotEmpty() }.forEach { h ->
                item(key = "off:${h.hostId}") {
                    Text("${h.name}: ${h.note}", Modifier.padding(horizontal = 20.dp, vertical = 4.dp).testTag("host-offline"), style = MaterialTheme.typography.labelMedium, color = stateColors.needs, maxLines = 1, overflow = TextOverflow.Ellipsis)
                }
            }
            if (model.waiting.isNotEmpty() && !searching) {
                item(key = "waiting-header") { SectionHeader("Waiting on you (${model.waiting.size})", Modifier.testTag("sidebar-waiting")) }
                items(model.waiting.size, key = { i -> model.waiting[i].let { "wait:${it.runtime.hostId}:${it.w.kind}:${it.w.key}" } }) { i ->
                    val w = model.waiting[i]
                    WaitingRow(w.runtime, w.w, canAct = model.hosts.none { it.hostId == w.runtime.hostId && it.readOnly }) {
                        a.openAgent(w.runtime.hostId, w.w.agent.id, w.w.tab())
                    }
                }
                item(key = "waiting-divider") { HorizontalDivider(Modifier.padding(vertical = 8.dp)) }
            }
            if (model.loading) item(key = "loading") { SkeletonRows("Loading the projects", Modifier.padding(horizontal = 16.dp), rows = 4) }
            else if ((if (searching) found.isEmpty() else model.sections.all { it.groups.isEmpty() && it.projects.isEmpty() }) && hiddenRows.isEmpty() && model.hosts.isNotEmpty()) item(key = "none") {
                Text(if (searching) "Nothing matches." else "No projects yet. Start a lead with +.", Modifier.padding(20.dp), color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            found.forEach { sec -> sectionItems(sec, model, current, a, hidden, flipped, { k -> flipped = if (k in flipped) flipped - k else flipped + k }, endedOpen, { k -> endedOpen = if (k in endedOpen) endedOpen - k else endedOpen + k }, searching) }
            if (hiddenRows.isNotEmpty()) {
                item(key = "hidden") {
                    TextButton(onClick = { showHidden = !showHidden }, Modifier.padding(horizontal = 8.dp).testTag("hidden-fold")) { Text("${if (showHidden) "▾" else "▸"} Hidden projects (${hiddenRows.size})") }
                }
                if (showHidden) items(hiddenRows.size, key = { "hid:${hiddenRows[it].key}" }) { i ->
                    val p = hiddenRows[i]
                    Row(Modifier.fillMaxWidth().padding(start = 20.dp, end = 8.dp), verticalAlignment = Alignment.CenterVertically) {
                        Text(p.name, Modifier.weight(1f), color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                        TextButton(onClick = { container.prefs.unhide(p.key) }) { Text("Show") }
                    }
                }
            }
        }
        QuotaFooter(model, active)
        HorizontalDivider()
        Row(Modifier.padding(horizontal = 8.dp, vertical = 4.dp), verticalAlignment = Alignment.CenterVertically) {
            IconButton(onClick = a.settings, Modifier.testTag("open-settings")) { Icon(Icons.Default.Settings, "Settings") }
            TextButton(onClick = a.live, Modifier.testTag("open-dock")) { Text("Live") }
            TextButton(onClick = a.activity, Modifier.testTag("open-activity")) { Text(if (model.unread > 0) "Activity (${if (model.unread > 99) "99+" else model.unread})" else "Activity") }
            Box(Modifier.weight(1f))
            var menu by remember { mutableStateOf(false) }
            Box {
                IconButton(onClick = { menu = true }, Modifier.testTag("sidebar-new")) { Icon(Icons.Default.Add, "New") }
                DropdownMenu(menu, { menu = false }) {
                    val writable = model.hosts.filter { !it.readOnly }
                    writable.forEach { h -> NewMenuItems(h, model.many, a) { menu = false } }
                    if (writable.isEmpty()) DropdownMenuItem(text = { Text(if (model.hosts.isEmpty()) "Pair a host in Settings first" else "This device is read-only") }, enabled = false, onClick = {})
                }
            }
        }
    }
    }
}

/** A host's "new" entries: a lead, a plain agent per CLI it has (each opens a draft chat, nothing starts before the first message), a project. */
@Composable
private fun NewMenuItems(h: HostStatus, many: Boolean, a: SidebarActions, dismiss: () -> Unit) {
    val on = if (many) " on ${h.name}" else ""
    DropdownMenuItem(text = { Text("New lead$on") }, onClick = { dismiss(); a.newLead(h.hostId, "") }, modifier = Modifier.testTag("new-lead-${h.hostId}"))
    h.choices.forEach { c ->
        val why = cliUnavailable(c)
        DropdownMenuItem(
            text = {
                Column {
                    Text("New ${cliName(c.kind)} agent$on")
                    if (why != null) Text(why, style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
            },
            enabled = why == null,
            onClick = { dismiss(); a.newAgent(h.hostId, "", c.kind) }, modifier = Modifier.testTag("new-agent-${h.hostId}-${c.kind}"),
        )
    }
    DropdownMenuItem(text = { Text(if (many) "Add a project on ${h.name}…" else "Add a project…") }, onClick = { dismiss(); a.addProject(h.hostId) })
}

/** One host in the drawer: its name (always), an offline chip and its + menu, the Setup chat, its super projects as trees, then its other projects. */
private fun androidx.compose.foundation.lazy.LazyListScope.sectionItems(
    sec: HostSection, model: SidebarModel, current: Pair<String, String>?, a: SidebarActions, hidden: Set<String>,
    flipped: Set<String>, flip: (String) -> Unit, endedOpen: Set<String>, flipEnded: (String) -> Unit, searching: Boolean = false,
) {
    val host = model.hosts.firstOrNull { it.hostId == sec.hostId }
    val readOnly = host?.readOnly == true
    item(key = "host:${sec.hostId}", contentType = "host") { HostHeader(sec, host, model.many, readOnly, a) }
    // A search keeps the Setup chat only when it matched; the row that starts one is not a result.
    if (!searching || sec.setup != null) item(key = "setup:${sec.hostId}", contentType = "setup") { SetupRow(sec, model.many, current, readOnly, a, model.agentWaits[sec.hostId].orEmpty(), host?.choices.orEmpty()) }
    sec.groups.forEach { g ->
        val open = searching || (listOfNotNull(g.own) + g.projects).any { it.runs.isNotEmpty() || it.shells.isNotEmpty() } != (g.key in flipped)
        item(key = "g:${g.key}", contentType = "group") { GroupHeader(g, host, open, readOnly, a) { flip(g.key) } }
        if (open) {
            // The group's own runs come straight after its header, then its repos (each folded while it has no run).
            g.own?.let { projectBody(it, model, current, a, searching, flipped, flip, endedOpen, flipEnded) }
            g.projects.forEach { p -> projectItems(p, model, current, a, searching, flipped, flip, endedOpen, flipEnded, inset = 12) }
        }
    }
    sec.projects.filter { searching || it.needs > 0 || it.key !in hidden }.forEach { p -> projectItems(p, model, current, a, searching, flipped, flip, endedOpen, flipEnded) }
}

@Composable
private fun HostHeader(sec: HostSection, host: HostStatus?, many: Boolean, readOnly: Boolean, a: SidebarActions) {
    var menu by remember { mutableStateOf(false) }
    Row(Modifier.fillMaxWidth().padding(start = 20.dp, end = 4.dp, top = 8.dp).testTag("host-${sec.hostName}"), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
        Text(sec.hostName.uppercase(), Modifier.weight(1f, fill = false), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
        if (!sec.up && !sec.loading) Chip("offline", stateColors.needs)
        Box(Modifier.weight(1f))
        if (!readOnly && host != null) dev.agentmesh.android.ui.record.RecordButton(sec.hostId, sec.hostName, enabled = host.up)
        if (!readOnly && host != null) Box {
            IconButton(onClick = { menu = true }, Modifier.size(36.dp).testTag("host-new-${sec.hostName}")) { Icon(Icons.Default.Add, "New on ${sec.hostName}", Modifier.size(18.dp)) }
            DropdownMenu(menu, { menu = false }) { NewMenuItems(host, false, a) { menu = false } }
        }
    }
}

/**
 * The first-run assistant, above the projects: a chat of its own. Tapping opens it, or offers its CLI when none exists
 * yet; a long press, or the ⋮, offers that CLI too, every CLI the host reports listed with its reason when it cannot
 * start (missing or logged out) and never hidden.
 */
@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun SetupRow(
    sec: HostSection, many: Boolean, current: Pair<String, String>?, readOnly: Boolean, a: SidebarActions, waits: Map<String, AgentWait>,
    choices: List<CliStateInfo>,
) {
    val lead = sec.setup?.lead
    val workers = sec.setup?.workersBusy(waits) ?: 0
    val here = lead != null && current == (sec.hostId to lead.id)
    var menu by remember { mutableStateOf(false) }
    var confirming by remember { mutableStateOf<CliStateInfo?>(null) }
    fun start(c: CliStateInfo) {
        // A setup already runs on another CLI: it is retired and started again on this one, said before it is touched.
        if (lead != null && lead.kind != c.kind) confirming = c else a.startSetup(sec.hostId, c.kind)
    }
    Box {
        Row(
            Modifier.fillMaxWidth().then(if (here) Modifier.background(MaterialTheme.colorScheme.secondaryContainer) else Modifier)
                .combinedClickable(
                    enabled = lead != null || (!readOnly && sec.up),
                    onClick = { if (lead != null) a.openAgent(sec.hostId, lead.id, Tab.Chat) else if (!readOnly && sec.up) menu = true },
                    onLongClick = { if (!readOnly && sec.up) menu = true },
                )
                .padding(start = 20.dp, end = 4.dp, top = 6.dp, bottom = 6.dp).testTag("setup-${sec.hostName}"),
            verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            if (lead != null) StateIcon(lead.state, lead.exitCode, lead.stateDetail, statusSentence(lead, null, workers), size = 18.dp, workers = workers)
            else Text("✦", Modifier.width(18.dp), color = MaterialTheme.colorScheme.primary, style = MaterialTheme.typography.titleSmall)
            Text(if (many) "Setup · ${sec.hostName}" else "Setup", Modifier.weight(1f), style = MaterialTheme.typography.bodyLarge, maxLines = 1, overflow = TextOverflow.Ellipsis)
            if (!readOnly && sec.up) IconButton(onClick = { menu = true }, Modifier.size(32.dp).testTag("setup-cli-${sec.hostName}")) {
                Icon(Icons.Default.MoreVert, "The CLI setup runs on", Modifier.size(18.dp))
            }
        }
        DropdownMenu(menu, { menu = false }) {
            choices.forEach { c ->
                val why = cliUnavailable(c)
                DropdownMenuItem(
                    text = { Text(if (why == null) "Setup on ${cliName(c.kind)}" else "Setup on ${cliName(c.kind)} ($why)") },
                    enabled = why == null,
                    onClick = { menu = false; start(c) }, modifier = Modifier.testTag("setup-on-${c.kind}"),
                )
            }
        }
        confirming?.let { c ->
            AlertDialog(
                onDismissRequest = { confirming = null },
                title = { Text("Restart setup on ${cliName(c.kind)}?") },
                text = { Text("This restarts setup on ${cliName(c.kind)}; the current setup chat ends.") },
                confirmButton = {
                    TextButton(onClick = { confirming = null; a.startSetup(sec.hostId, c.kind) }) { Text("Restart setup") }
                },
                dismissButton = { TextButton(onClick = { confirming = null }) { Text("Cancel") } },
            )
        }
    }
}

/** A super project: the folders it holds as one tree, with a lead or an agent at the group. */
@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun GroupHeader(g: GroupRow, host: HostStatus?, open: Boolean, readOnly: Boolean, a: SidebarActions, onToggle: () -> Unit) {
    var menu by remember { mutableStateOf(false) }
    Row(
        Modifier.fillMaxWidth().combinedClickable(onClick = onToggle, onLongClick = { menu = true }).padding(start = 16.dp, end = 4.dp, top = 4.dp, bottom = 4.dp).testTag("group-${g.name}"),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Text(if (open) "▾" else "▸", Modifier.width(24.dp), color = MaterialTheme.colorScheme.onSurfaceVariant)
        Column(Modifier.weight(1f)) {
            Text(g.name, style = MaterialTheme.typography.titleSmall, maxLines = 1, overflow = TextOverflow.Ellipsis)
            Text(
                "Super project · ${g.projects.size} folders" + if (g.needs > 0) ", ${g.needs} need you" else "",
                style = MaterialTheme.typography.bodySmall, color = if (g.needs > 0) stateColors.needs else MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis,
            )
        }
        // A terminal in the group's own folder, like a project's.
        if (!readOnly && host != null && host.up) IconButton(onClick = { a.newShell(g.hostId, "", g.name) }, Modifier.testTag("group-new-shell-${g.name}")) {
            Text(">_", fontFamily = androidx.compose.ui.text.font.FontFamily.Monospace, color = MaterialTheme.colorScheme.onSurfaceVariant, style = MaterialTheme.typography.titleSmall)
        }
        if (!readOnly && host != null) Box {
            IconButton(onClick = { menu = true }) { Icon(Icons.Default.MoreVert, "Menu of ${g.name}") }
            DropdownMenu(menu, { menu = false }) {
                DropdownMenuItem(text = { Text("New lead here") }, onClick = { menu = false; a.newInGroup(g.hostId, g.name, "") }, modifier = Modifier.testTag("group-new-lead-${g.name}"))
                host.choices.forEach { c ->
                    val why = cliUnavailable(c)
                    DropdownMenuItem(
                        text = { Text(if (why == null) "New ${cliName(c.kind)} agent here" else "New ${cliName(c.kind)} agent here ($why)") },
                        enabled = why == null,
                        onClick = { menu = false; a.newInGroup(g.hostId, g.name, c.kind) }, modifier = Modifier.testTag("group-new-agent-${g.name}-${c.kind}"),
                    )
                }
                if (host.up) DropdownMenuItem(text = { Text("New terminal here") }, onClick = { menu = false; a.newShell(g.hostId, "", g.name) }, modifier = Modifier.testTag("group-new-shell-menu-${g.name}"))
            }
        }
    }
}

private fun androidx.compose.foundation.lazy.LazyListScope.projectItems(
    p: ProjectRow, model: SidebarModel, current: Pair<String, String>?, a: SidebarActions,
    searching: Boolean, flipped: Set<String>, flip: (String) -> Unit,
    endedOpen: Set<String>, flipEnded: (String) -> Unit, inset: Int = 0,
) {
    // Open by default while something in it lives; a search shows what it found.
    val open = searching || ((p.runs.isNotEmpty() || p.shells.isNotEmpty()) != (p.key in flipped))
    item(key = "p:${p.key}", contentType = "project") { ProjectHeader(p, model, open, a, inset) { flip(p.key) } }
    if (open) projectBody(p, model, current, a, searching, flipped, flip, endedOpen, flipEnded)
}

/** A project's body: its shells, its runs as their leads, then the folded "Also working here" and "Earlier". A super project's own runs hang off its header with this. */
private fun androidx.compose.foundation.lazy.LazyListScope.projectBody(
    p: ProjectRow, model: SidebarModel, current: Pair<String, String>?, a: SidebarActions,
    searching: Boolean, flipped: Set<String>, flip: (String) -> Unit,
    endedOpen: Set<String>, flipEnded: (String) -> Unit,
) {
    p.shells.forEachIndexed { i, sh -> item(key = "s:${p.key}:${sh.id}", contentType = "shell") { ShellItem(p.hostId, sh, shellLabel(sh, p.shells.size > 1, i), current, a, canAct = model.hosts.none { it.hostId == p.hostId && it.readOnly }) } }
    p.runs.forEach { r -> leadItems(r, p, current, a, model, endedOpen, flipEnded) }
    if (p.also.isNotEmpty()) foldItems("Also working here", "also:${p.key}", p.also, p, current, a, model, searching, flipped, flip, endedOpen, flipEnded)
    if (p.earlier.isNotEmpty()) foldItems("Earlier", "earlier:${p.key}", p.earlier, p, current, a, model, searching, flipped, flip, endedOpen, flipEnded)
}

private fun androidx.compose.foundation.lazy.LazyListScope.foldItems(
    title: String, key: String, rows: List<LeadRow>, p: ProjectRow, current: Pair<String, String>?, a: SidebarActions, model: SidebarModel,
    searching: Boolean, flipped: Set<String>, flip: (String) -> Unit,
    endedOpen: Set<String>, flipEnded: (String) -> Unit,
) {
    // Closed unless flipped (or searching).
    val open = searching || key in flipped
    item(key = "fold:$key", contentType = "fold") {
        Row(Modifier.fillMaxWidth().clickable { flip(key) }.padding(start = 64.dp, end = 16.dp, top = 4.dp, bottom = 4.dp).testTag("fold-$title"), verticalAlignment = Alignment.CenterVertically) {
            Text("${if (open) "▾" else "▸"} $title (${rows.size})", style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
    }
    if (open) rows.forEach { r -> leadItems(r, p, current, a, model, endedOpen, flipEnded, prefix = key) }
}

private fun androidx.compose.foundation.lazy.LazyListScope.leadItems(
    r: LeadRow, p: ProjectRow, current: Pair<String, String>?, a: SidebarActions, model: SidebarModel,
    endedOpen: Set<String>, flipEnded: (String) -> Unit, prefix: String = "",
) {
    val waits = model.agentWaits[r.hostId].orEmpty()
    val canAct = model.hosts.none { it.hostId == r.hostId && it.readOnly }
    item(key = "l:$prefix:${p.key}:${r.run.id}", contentType = "lead") { LeadItem(r, p.repo, current, a, canAct, waits) }
    flatWorkers(r.workers, 0).forEach { (w, depth) ->
        item(key = "w:$prefix:${p.key}:${w.agent.id}", contentType = "worker") { WorkerItem(r.hostId, w, if (w.elsewhere) w.agent.repo else p.repo, depth, current, a, canAct, waits) }
    }
    if (r.ended.isNotEmpty()) {
        val key = "ended:${r.hostId}:${r.run.id}"
        val open = key in endedOpen
        item(key = "fold:$prefix:$key", contentType = "fold") {
            Row(Modifier.fillMaxWidth().clickable { flipEnded(key) }.padding(start = 60.dp, end = 16.dp, top = 4.dp, bottom = 4.dp).testTag("fold-ended-${r.run.id}"), verticalAlignment = Alignment.CenterVertically) {
                Text("${if (open) "▾" else "▸"} Ended (${r.ended.size})", style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
        }
        if (open) r.ended.forEach { e ->
            item(key = "e:$prefix:${p.key}:${e.id}", contentType = "ended") { EndedItem(r.hostId, e, p.repo, current, a, canAct, waits) }
        }
    }
}

private fun flatWorkers(rows: List<WorkerRow>, depth: Int): List<Pair<WorkerRow, Int>> = rows.flatMap { listOf(it to depth) + flatWorkers(it.workers, depth + 1) }

@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun ProjectHeader(p: ProjectRow, model: SidebarModel, open: Boolean, a: SidebarActions, inset: Int, onToggle: () -> Unit) {
    val container = LocalContainer.current
    val context = LocalContext.current
    var menu by remember { mutableStateOf(false) }
    val hidden by container.prefs.hidden.collectAsStateWithLifecycleCompat()
    val hue = LocalMeshTheme.current.hues[hueOf(p.repo) - 1]
    val live = p.runs.size
    val readOnly = model.hosts.any { it.hostId == p.hostId && it.readOnly }
    Row(
        Modifier.fillMaxWidth().combinedClickable(onClick = onToggle, onLongClick = { menu = true }).padding(start = (16 + inset).dp, end = 4.dp, top = 4.dp, bottom = 4.dp)
            .testTag("project-${p.name}"),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Box(Modifier.size(32.dp).clip(RoundedCornerShape(8.dp)).background(hue.copy(alpha = if (p.up) 0.22f else 0.1f)), contentAlignment = Alignment.Center) {
            Text(p.name.take(1).uppercase(), color = hue, fontWeight = FontWeight.Bold, style = MaterialTheme.typography.labelLarge)
        }
        Column(Modifier.padding(start = 12.dp).weight(1f)) {
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                Text(p.name, style = MaterialTheme.typography.titleSmall, maxLines = 1, overflow = TextOverflow.Ellipsis, modifier = Modifier.weight(1f, fill = false), color = if (p.up) MaterialTheme.colorScheme.onSurface else MaterialTheme.colorScheme.onSurfaceVariant)
                if (p.pinned) Text("pinned", style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                if (model.many) Chip(p.hostName)
            }
            Text(
                buildString {
                    append(if (live == 0) "No live runs" else if (live == 1) "1 live run" else "$live live runs")
                    if (p.shells.isNotEmpty()) append(if (p.shells.size == 1) ", 1 terminal" else ", ${p.shells.size} terminals")
                    if (p.needs > 0) append(", ${p.needs} need you")
                },
                style = MaterialTheme.typography.bodySmall, color = if (p.needs > 0) stateColors.needs else MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis,
            )
        }
        Text(if (open) "▾" else "▸", color = MaterialTheme.colorScheme.onSurfaceVariant)
        // A terminal in this folder: one tap, as the desktop's project row has.
        if (!readOnly && p.repo.isNotEmpty() && p.up) IconButton(onClick = { a.newShell(p.hostId, p.repo, "") }, Modifier.testTag("new-shell-${p.name}")) {
            Text(">_", fontFamily = androidx.compose.ui.text.font.FontFamily.Monospace, color = MaterialTheme.colorScheme.onSurfaceVariant, style = MaterialTheme.typography.titleSmall)
        }
        Box {
            IconButton(onClick = { menu = true }) { Icon(Icons.Default.MoreVert, "Menu of ${p.name}") }
            DropdownMenu(menu, { menu = false }) {
                // A plain agent per CLI the host has installed: like claude in a terminal (no task, no mesh), in a worktree of its own.
                val choices = model.hosts.firstOrNull { it.hostId == p.hostId }?.choices.orEmpty()
                choices.forEach { c ->
                    val why = cliUnavailable(c)
                    DropdownMenuItem(
                        text = { Text(if (why == null) "New ${cliName(c.kind)} agent" else "New ${cliName(c.kind)} agent ($why)") }, enabled = !readOnly && p.repo.isNotEmpty() && p.up && why == null,
                        onClick = { menu = false; a.newAgent(p.hostId, p.repo, c.kind) }, modifier = Modifier.testTag("new-agent-${c.kind}"),
                    )
                }
                if (choices.isNotEmpty()) HorizontalDivider()
                DropdownMenuItem(text = { Text("New lead here") }, enabled = !readOnly && p.repo.isNotEmpty(), onClick = { menu = false; a.newLead(p.hostId, p.repo) })
                DropdownMenuItem(text = { Text("New terminal here") }, enabled = !readOnly && p.repo.isNotEmpty() && p.up, onClick = { menu = false; a.newShell(p.hostId, p.repo, "") })
                DropdownMenuItem(text = { Text(if (p.pinned) "Unpin" else "Pin to the top") }, enabled = p.repo.isNotEmpty(), onClick = { menu = false; if (p.pinned) container.prefs.unpin(p.hostId, p.repo) else container.prefs.pin(p.hostId, p.repo) })
                DropdownMenuItem(text = { Text(if (p.key in hidden) "Show again" else "Hide") }, enabled = p.repo.isNotEmpty(), onClick = { menu = false; if (p.key in hidden) container.prefs.unhide(p.key) else container.prefs.hide(p.key) })
                DropdownMenuItem(text = { Text("Copy the path") }, enabled = p.repo.isNotEmpty(), onClick = { menu = false; copy(context, p.repo) })
            }
        }
    }
}

private fun copy(context: Context, text: String) = copyToClipboard(context, text, "path")

@Composable
private fun Chip(text: String, color: Color = MaterialTheme.colorScheme.onSurfaceVariant) {
    Surface(shape = CircleShape, color = MaterialTheme.colorScheme.surfaceContainerHighest) {
        Text(text, Modifier.padding(horizontal = 8.dp, vertical = 1.dp), style = MaterialTheme.typography.labelSmall, color = color, maxLines = 1)
    }
}

/**
 * An agent row's background, as the desktop's `AgentButtonView`: the open one takes its project's hue as a faint tint (the same
 * strength as a card's stage tint), and one that waits on the user a faint glow. An open row that also waits shows both (the glow
 * over the hue), so the open one is never lost. No ring, border or edge bar.
 */
@Composable
private fun Modifier.agentRowTint(here: Boolean, repo: String, needsInput: Int): Modifier {
    val theme = LocalMeshTheme.current
    val tint = tintAlpha()
    return this
        .then(if (here) Modifier.background(theme.hues[hueOf(repo) - 1].copy(alpha = tint)) else Modifier)
        .then(if (needsInput > 0) Modifier.background(theme.glow.copy(alpha = 0.10f)) else Modifier)
}

/** A project's shell in the drawer: a terminal in its folder on the host, which keeps running when the app is closed. A long press offers to end it. */
@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun ShellItem(hostId: String, sh: ShellRow, label: String, current: Pair<String, String>?, a: SidebarActions, canAct: Boolean) {
    var menu by remember { mutableStateOf(false) }
    val act = LocalAgentAction.current
    val selected = current == hostId to shellScreenId(sh.id)
    Box {
        Row(
            Modifier.fillMaxWidth().background(if (selected) MaterialTheme.colorScheme.secondaryContainer.copy(alpha = 0.5f) else Color.Transparent)
                .combinedClickable(onClick = { a.openShell(hostId, sh.id) }, onLongClick = { if (canAct) menu = true })
                .padding(start = 64.dp, end = 8.dp, top = 8.dp, bottom = 8.dp).testTag("shell-${sh.id}"),
            verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text(">_", fontFamily = androidx.compose.ui.text.font.FontFamily.Monospace, color = MaterialTheme.colorScheme.primary, style = MaterialTheme.typography.titleSmall)
            Text(label, Modifier.weight(1f), style = MaterialTheme.typography.bodyMedium, maxLines = 1)
            if (canAct) IconButton(onClick = { menu = true }, Modifier.size(32.dp)) { Icon(Icons.Default.MoreVert, "Menu of the terminal", Modifier.size(18.dp)) }
        }
        DropdownMenu(menu, { menu = false }) {
            DropdownMenuItem(text = { Text("End the terminal…") }, onClick = { menu = false; act(hostId, AgentAction.EndShell(sh.id, repoName(sh.repo))) }, modifier = Modifier.testTag("shell-end-${sh.id}"))
        }
    }
}

/** "Terminal", or with several in a project "Terminal · 14:02" (when it started, which does not change as others end). */
private fun shellLabel(sh: ShellRow, several: Boolean, index: Int): String =
    if (!several) "Terminal" else if (sh.startedMs > 0) "Terminal · " + java.text.DateFormat.getTimeInstance(java.text.DateFormat.MEDIUM).format(java.util.Date(sh.startedMs)) else "Terminal ${index + 1}"

/** What the drawer's `current` says for a shell's screen (an agent's id is the other kind). */
fun shellScreenId(shellId: String) = "shell:$shellId"

@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun LeadItem(r: LeadRow, repo: String, current: Pair<String, String>?, a: SidebarActions, canAct: Boolean, waits: Map<String, AgentWait>) {
    // Another run's lead may lead this one: the row is then its way in, and what is done to that lead is on its own row.
    val lead = r.leader
    // The lead's own row is marked when its chat is open.
    val here = (lead != null && r.ledBy == null && current == (r.hostId to lead.id))
    var menu by remember { mutableStateOf(false) }
    val canAdd = canAct && r.run.status == RunStatus.RUN_STATUS_OPEN
    // The host counts a reopen that is on its way as a process: it refuses to delete the run.
    val reopening = (listOfNotNull(lead) + r.helpers + flatWorkers(r.workers, 0).flatMap { listOf(it.first.agent) + it.first.helpers }).any { it.hasPendingReopen() }
    val act = LocalAgentAction.current
    Box {
        Row(
            Modifier.fillMaxWidth().agentRowTint(here, repo, lead?.needsInput ?: 0)
                .combinedClickable(enabled = lead != null || canAdd, onClick = { lead?.let { a.openAgent(r.hostId, it.id, Tab.Chat) } ?: run { menu = true } }, onLongClick = { menu = true })
                .padding(start = 28.dp, end = 16.dp, top = 6.dp, bottom = 6.dp).testTag("lead-${r.run.id}"),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            val busy = r.workersBusy(waits)
            if (lead != null) StateIcon(lead.state, lead.exitCode, lead.stateDetail, statusSentence(lead, waits[lead.id], busy), size = 18.dp, workers = busy) else Box(Modifier.size(18.dp))
            Column(Modifier.padding(start = 12.dp).weight(1f)) {
                Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                    Text(r.title, Modifier.weight(1f, fill = false), style = MaterialTheme.typography.bodyLarge, maxLines = 1, overflow = TextOverflow.Ellipsis)
                    // Only a run's lead is one: a plain agent is the user's own conversation.
                    r.ledBy?.let { Chip("led by ${it.name}") } ?: if (r.withoutLead) Chip("no lead") else if (lead != null && isLead(lead)) Chip("lead") else Unit
                }
                Row(horizontalArrangement = Arrangement.spacedBy(6.dp), verticalAlignment = Alignment.CenterVertically) {
                    Text(
                        lead?.let { statusSentence(it, waits[it.id], busy) } ?: "No agent yet", style = MaterialTheme.typography.bodySmall, maxLines = 1, overflow = TextOverflow.Ellipsis, modifier = Modifier.weight(1f, fill = false),
                        color = if (r.needs > 0) stateColors.needs else MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                    HelperChip(r.helpers)
                }
                // The lead's model and effort, short ("Opus 5.5 · high"), so the run says what it runs on.
                if (lead != null) Text(modelLine(lead), Modifier.testTag("lead-model-${r.run.id}"), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
            }
            if (lead != null) VendorIcon(lead.kind, lead.model, size = 16.dp)
        }
        // Held down, a run offers what a run can do, and its lead what an agent can. A read-only device sees only what reads.
        DropdownMenu(menu, { menu = false }) {
            if (canAct) {
                DropdownMenuItem(text = { Text("Add an agent") }, enabled = canAdd, onClick = { menu = false; a.addAgent(r.hostId, r.run.id) }, modifier = Modifier.testTag("menu-add-agent"))
                if (canAdd && !r.run.setup && lead != null) {
                    if (r.ledBy != null) DropdownMenuItem(text = { Text("Give back to ${r.lead?.name ?: "its own lead"}…") }, onClick = { menu = false; act(r.hostId, AgentAction.GiveBack(r.run.id, r.title, r.lead?.name ?: "Its own lead")) }, modifier = Modifier.testTag("menu-give-back"))
                    DropdownMenuItem(text = { Text("Hand over to…") }, onClick = { menu = false; act(r.hostId, AgentAction.HandOver(r.run.id, r.title)) }, modifier = Modifier.testTag("menu-hand-over"))
                }
                DropdownMenuItem(text = { Text("Rename the run…") }, onClick = { menu = false; act(r.hostId, AgentAction.RenameRun(r.run.id, r.run.title.ifEmpty { r.title })) }, modifier = Modifier.testTag("menu-rename-run"))
                DropdownMenuItem(text = { Text("Delete the run…") }, enabled = r.earlier && !reopening, onClick = { menu = false; act(r.hostId, AgentAction.DeleteRun(r.run.id, r.title)) }, modifier = Modifier.testTag("menu-delete-run"))
                DropdownMenuItem(text = { Text("Stop the run…") }, enabled = r.run.status == RunStatus.RUN_STATUS_OPEN, onClick = { menu = false; act(r.hostId, AgentAction.StopRun(r.run.id, r.title)) }, modifier = Modifier.testTag("menu-stop-run"))
            }
            if (lead != null && (r.ledBy == null || r.withoutLead)) AgentMenuItems(r.hostId, lead, canAct, a) { menu = false }
        }
    }
}

/** What an agent's row offers when held down: open it, open its terminal, stop or retire it, or resume it when it has ended (each asks first), copy its worktree path. */
@Composable
private fun AgentMenuItems(hostId: String, agent: Agent, canAct: Boolean, a: SidebarActions, dismiss: () -> Unit) {
    val act = LocalAgentAction.current
    val context = LocalContext.current
    val live = agent.state != AgentState.AGENT_STATE_EXITED && agent.state != AgentState.AGENT_STATE_RETIRED
    DropdownMenuItem(text = { Text("Open") }, onClick = { dismiss(); a.openAgent(hostId, agent.id, Tab.Chat) }, modifier = Modifier.testTag("menu-open"))
    if (canAct) {
        DropdownMenuItem(text = { Text("Open its terminal") }, enabled = live && agent.terminalId.isNotEmpty(), onClick = { dismiss(); a.openAgent(hostId, agent.id, Tab.Terminal) }, modifier = Modifier.testTag("menu-terminal"))
        if (live) {
            if (agent.adoptedPid == 0) DropdownMenuItem(text = { Text("Shut down ${agent.name}…") }, onClick = { dismiss(); act(hostId, AgentAction.StopAgent(agent.id, agent.name)) }, modifier = Modifier.testTag("menu-stop-agent"))
            DropdownMenuItem(text = { Text("Retire ${agent.name}…") }, onClick = { dismiss(); act(hostId, AgentAction.RetireAgent(agent.id, agent.name)) }, modifier = Modifier.testTag("menu-retire-agent"))
        } else {
            DropdownMenuItem(text = { Text("Resume ${agent.name}…") }, onClick = { dismiss(); act(hostId, AgentAction.ResumeAgent(agent.id, agent.name)) }, modifier = Modifier.testTag("menu-resume-agent"))
        }
    }
    DropdownMenuItem(text = { Text("Copy the worktree path") }, enabled = agent.worktree.isNotEmpty(), onClick = { dismiss(); copy(context, agent.worktree) }, modifier = Modifier.testTag("menu-copy-worktree"))
}

/** What the drawer asks for when the user picks an action that must be confirmed: the host it is on, and the action. */
private val LocalAgentAction = androidx.compose.runtime.staticCompositionLocalOf<(String, AgentAction) -> Unit> { { _, _ -> } }

@Composable
private fun WorkerItem(hostId: String, w: WorkerRow, repo: String, depth: Int, current: Pair<String, String>?, a: SidebarActions, canAct: Boolean, waits: Map<String, AgentWait>) {
    val agent: Agent = w.agent
    val here = current == (hostId to agent.id)
    var menu by remember { mutableStateOf(false) }
    Box {
    Row(
        Modifier.fillMaxWidth().agentRowTint(here, repo, agent.needsInput)
            .combinedClickable(onClick = { a.openAgent(hostId, agent.id, Tab.Chat) }, onLongClick = { menu = true })
            .padding(start = 52.dp + 16.dp * depth, end = 16.dp, top = 4.dp, bottom = 4.dp).testTag("worker-${agent.id}"),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        StateIcon(agent.state, agent.exitCode, agent.stateDetail, statusSentence(agent, waits[agent.id]), size = 14.dp)
        Row(Modifier.padding(start = 10.dp).weight(1f), horizontalArrangement = Arrangement.spacedBy(6.dp), verticalAlignment = Alignment.CenterVertically) {
            Text(agent.name, style = MaterialTheme.typography.bodyMedium, maxLines = 1, overflow = TextOverflow.Ellipsis, modifier = Modifier.weight(1f, fill = false))
            if (w.elsewhere) Chip(dev.agentmesh.android.derive.repoName(agent.repo))
            HelperChip(w.helpers)
        }
        VendorIcon(agent.kind, agent.model, size = 14.dp)
    }
    DropdownMenu(menu, { menu = false }) { AgentMenuItems(hostId, agent, canAct, a) { menu = false } }
    }
}

/** "2 reviews, 1 asker": the read-only agents folded into a row, as one chip that takes the working colour while one of them works. */
@Composable
private fun HelperChip(helpers: List<Agent>) {
    val label = helpersLabel(helpers)
    if (label.isEmpty()) return
    Chip("·$label", if (anyWorking(helpers)) stateColors.working else MaterialTheme.colorScheme.onSurfaceVariant)
}

/**
 * An ended agent (exited or retired), listed in its run's "Ended" fold: a quiet row that still opens it, with what it does
 * now and its menu.
 */
@Composable
private fun EndedItem(hostId: String, agent: Agent, repo: String, current: Pair<String, String>?, a: SidebarActions, canAct: Boolean, waits: Map<String, AgentWait>) {
    val here = current == (hostId to agent.id)
    var menu by remember { mutableStateOf(false) }
    Box {
        Row(
            Modifier.fillMaxWidth().agentRowTint(here, repo, agent.needsInput)
                .combinedClickable(onClick = { a.openAgent(hostId, agent.id, Tab.Chat) }, onLongClick = { menu = true })
                .padding(start = 84.dp, end = 16.dp, top = 2.dp, bottom = 2.dp).testTag("ended-${agent.id}"),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            StateIcon(agent.state, agent.exitCode, agent.stateDetail, statusSentence(agent, waits[agent.id]), size = 12.dp)
            Column(Modifier.padding(start = 10.dp).weight(1f)) {
                Text(agent.name, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                Text(statusSentence(agent, waits[agent.id]), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
            }
            VendorIcon(agent.kind, agent.model, size = 12.dp)
        }
        DropdownMenu(menu, { menu = false }) { AgentMenuItems(hostId, agent, canAct, a) { menu = false } }
    }
}

private val quotaDayAndTime = SimpleDateFormat("EEE d MMM HH:mm", Locale.getDefault())

/**
 * One row per provider of each host, read every minute while the host is up: the provider's mark and name, then a small ring
 * and its percent in the column of each window length (five-hour, weekly, and monthly when a provider has one; the desktop's
 * footer, `quotaBars`). The red arc of a ring is the reserve, from where the host starts nothing new; a window with no reserve
 * has none. Amber says the host sees the window running ahead of its pace, red that it is near the reserve. Every window, its
 * reset and the reserve are in the row's description for a screen reader. A
 * host that is up shows a skeleton row until its first reading, so the list above never jumps when it lands.
 */
@Composable
private fun QuotaFooter(model: SidebarModel, active: Boolean) {
    val lifecycle = androidx.lifecycle.compose.LocalLifecycleOwner.current.lifecycle
    val container = LocalContainer.current
    val runtimes by container.runtimes.collectAsStateWithLifecycleCompat()
    val quotas = remember { mutableStateMapOf<String, List<QuotaSection>>() }
    // A host whose reading failed shows nothing, not a skeleton that never ends.
    val failed = remember { mutableStateMapOf<String, Boolean>() }
    model.hosts.forEach { h ->
        val rt = runtimes[h.hostId]
        androidx.compose.runtime.key(h.hostId) {
            LaunchedEffect(h.hostId, h.up, rt, active) {
                // A host that is down has no reading to show: a frozen figure would pass for the current one.
                if (!h.up || rt == null) { quotas.remove(h.hostId); return@LaunchedEffect }
                // Out of view the reading goes: a reopened drawer shows nothing until a new one lands, not a stale figure.
                if (!active) { quotas.remove(h.hostId); failed.remove(h.hostId); return@LaunchedEffect }
                // Read while the drawer is in view and the app started, not for a drawer nobody can see.
                lifecycle.repeatOnLifecycle(androidx.lifecycle.Lifecycle.State.STARTED) {
                  while (true) {
                    try { quotas[h.hostId] = quotaSections(rt.awaitApi().getUsage(refresh = false)); failed.remove(h.hostId) } catch (e: CancellationException) { throw e } catch (e: Exception) { quotas.remove(h.hostId); failed[h.hostId] = true }
                    delay(60_000)
                  }
                }
            }
        }
    }
    // A host that is up and has not answered yet holds its place with a skeleton; one that failed or has nothing to show leaves none.
    val shown = model.hosts.filter { it.up && failed[it.hostId] != true && (quotas[it.hostId] == null || quotas[it.hostId].orEmpty().isNotEmpty()) }
    if (shown.isEmpty()) return
    HorizontalDivider()
    Column(Modifier.padding(vertical = 4.dp).testTag("quota-footer")) {
        shown.forEach { h ->
            val sections = quotas[h.hostId]
            Column(Modifier.fillMaxWidth().padding(horizontal = 20.dp, vertical = 2.dp).testTag("quota-${h.name}"), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                if (model.many) Text(h.name, style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                if (sections == null) QuotaSkeleton()
                else {
                    val rows = sections.map { it to quotaBars(it.lines) }
                    val columns = if (rows.any { it.second[2] != null }) 3 else 2
                    Row(horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                        Spacer(Modifier.width(QUOTA_ICON + 6.dp + QUOTA_NAME))
                        quotaColumns.take(columns).forEach { Text(it, Modifier.weight(1f), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant) }
                    }
                    rows.forEach { (section, bars) ->
                        Row(
                            verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp),
                            modifier = Modifier.testTag("quota-section-${section.name}").semantics {
                                contentDescription = "${section.name}: " + section.lines.joinToString("; ") { quotaTip(it, System.currentTimeMillis()) { ms -> quotaDayAndTime.format(Date(ms)) } }
                            },
                        ) {
                            VendorIcon(kind = section.vendor, size = QUOTA_ICON)
                            Text(if (section.name == "OpenCode Go") "Go" else section.name, Modifier.width(QUOTA_NAME).testTag("quota-line"), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                            // The columns, then any window of another length near its stop, on further lines of the same columns.
                            // A provider with no window of a column's length starts at the first one.
                            val cells = if (bars.take(quotaColumns.size).any { it != null }) bars.take(columns) + bars.drop(quotaColumns.size) else bars.drop(quotaColumns.size)
                            Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                                cells.chunked(columns).forEachIndexed { line, part ->
                                    Row(horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                                        repeat(columns) { i ->
                                            val bar = part.getOrNull(i)
                                            if (bar == null) Spacer(Modifier.weight(1f))
                                            else QuotaBarCell(bar, if (line == 0) quotaColumns[i] else null, Modifier.weight(1f))
                                        }
                                    }
                                }
                            }
                        }
                    }
                }
            }
        }
    }
}

private val QUOTA_ICON = 14.dp
private val QUOTA_NAME = 48.dp
private val QUOTA_RING = 20.dp

/** One window of a provider's row: a ring with the reserve arc and its percent, named when its column does not say what it is. */
@Composable
private fun QuotaBarCell(bar: FooterBar, column: String?, modifier: Modifier = Modifier) {
    val l = bar.line
    val color = when (l.tone) { QuotaTone.Ok -> stateColors.done; QuotaTone.Warn -> stateColors.needs; QuotaTone.Over -> stateColors.failed }
    val track = MaterialTheme.colorScheme.surfaceContainerHighest
    val reserve = stateColors.failed.copy(alpha = 0.55f)
    Row(modifier.testTag("quota-bar-${bar.label}"), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(4.dp)) {
        if (bar.label != column) Text(bar.label, Modifier.widthIn(max = 32.dp), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
        // A ring keeps its size where a bar took what the row left over. The reserve arc runs from where the host starts nothing new
        // (never the window's elapsed time) to the end, under the fill; none for a window it does not stop on.
        Canvas(Modifier.size(QUOTA_RING)) {
            val stroke = Stroke(width = 3.dp.toPx())
            val inset = stroke.width / 2
            val arc = Size(size.width - stroke.width, size.height - stroke.width)
            drawCircle(track, radius = arc.width / 2, style = stroke)
            if (l.reserve in 1..99) drawArc(reserve, startAngle = -90f + 360f * l.reserve / 100f, sweepAngle = 360f * (100 - l.reserve) / 100f, useCenter = false, topLeft = Offset(inset, inset), size = arc, style = stroke)
            drawArc(color, startAngle = -90f, sweepAngle = 360f * (l.used / 100).coerceIn(0.0, 1.0).toFloat(), useCenter = false, topLeft = Offset(inset, inset), size = arc, style = stroke)
        }
        Text("${Math.round(l.used)}%", Modifier.width(32.dp), style = MaterialTheme.typography.labelSmall, color = if (l.tone == QuotaTone.Ok) MaterialTheme.colorScheme.onSurfaceVariant else color, fontWeight = if (l.tone == QuotaTone.Ok) FontWeight.Normal else FontWeight.SemiBold)
    }
}

/** The footer's row while the first reading is out: a mark, a name and three rings, as the reading will be. */
@Composable
private fun QuotaSkeleton() {
    Row(
        Modifier.fillMaxWidth().testTag("quota-skeleton").semantics { contentDescription = "Reading the quotas" },
        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Skeleton(Modifier.width(14.dp), height = 14.dp, radius = 7.dp)
        Skeleton(Modifier.width(QUOTA_NAME))
        repeat(3) {
            Row(Modifier.weight(1f), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(4.dp)) {
                Skeleton(Modifier.size(QUOTA_RING), height = QUOTA_RING, radius = QUOTA_RING / 2)
                Skeleton(Modifier.width(28.dp), height = 10.dp)
            }
        }
    }
}
