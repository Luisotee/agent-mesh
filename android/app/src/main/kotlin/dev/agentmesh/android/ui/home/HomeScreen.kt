package dev.agentmesh.android.ui.home

import android.Manifest
import android.os.Build
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import dev.agentmesh.android.ui.SetupCard
import dev.agentmesh.android.ui.rememberSetup
import androidx.compose.foundation.layout.Spacer
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.Role
import androidx.compose.foundation.border
import androidx.compose.foundation.combinedClickable
import dev.agentmesh.android.ui.GroupAsk
import androidx.activity.compose.BackHandler
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyListState
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.pager.HorizontalPager
import androidx.compose.foundation.pager.rememberPagerState
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.ExtendedFloatingActionButton
import androidx.compose.material3.FilledIconButton
import androidx.compose.material3.FilterChip
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.IconButtonDefaults
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.PrimaryScrollableTabRow
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.listSaver
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.rotate
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.layout.onSizeChanged
import androidx.compose.ui.layout.onPlaced
import androidx.compose.ui.layout.positionInParent
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.cliUnavailable
import dev.agentmesh.android.derive.cliName
import dev.agentmesh.android.derive.cliChoices
import dev.agentmesh.android.derive.LeadItem
import dev.agentmesh.android.derive.endedWords
import dev.agentmesh.android.derive.isGroupFolder
import dev.agentmesh.android.derive.Mode
import dev.agentmesh.android.derive.Notes
import dev.agentmesh.android.derive.Pace
import dev.agentmesh.android.derive.LeadMark
import dev.agentmesh.android.derive.ProjectTab
import dev.agentmesh.android.derive.ShellRow
import dev.agentmesh.android.derive.projectModeValue
import dev.agentmesh.android.derive.projectPaceValue
import dev.agentmesh.android.derive.repoName
import dev.agentmesh.android.notify.Tab
import dev.agentmesh.android.theme.Tone
import dev.agentmesh.android.ui.AgentAction
import dev.agentmesh.android.ui.AgentActionDialog
import dev.agentmesh.android.ui.EmptyHosts
import dev.agentmesh.android.ui.LocalContainer
import dev.agentmesh.android.ui.LocalReducedMotion
import dev.agentmesh.android.ui.Lucide
import dev.agentmesh.android.ui.NeedCount
import dev.agentmesh.android.ui.ReadingWidth
import dev.agentmesh.android.ui.SheetTitle
import dev.agentmesh.android.ui.Skeleton
import dev.agentmesh.android.ui.SkeletonRows
import dev.agentmesh.android.ui.LeadMarks
import dev.agentmesh.android.ui.clock
import dev.agentmesh.android.ui.collectAsStateWithLifecycleCompat
import dev.agentmesh.android.ui.copyToClipboard
import dev.agentmesh.android.ui.motionItem
import dev.agentmesh.android.ui.RepeatedRuns
import dev.agentmesh.android.ui.projectIcon
import dev.agentmesh.android.ui.rail
import dev.agentmesh.android.ui.record.RecordControl
import dev.agentmesh.android.ui.rememberNowMs
import dev.agentmesh.android.ui.toneOf
import dev.agentmesh.android.derive.startWords
import dev.agentmesh.gen.agentmesh.v1.ProjectStart
import dev.agentmesh.gen.agentmesh.v1.ProjectStartState
import dev.agentmesh.gen.agentmesh.v1.SetModeResponse
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tn
import dev.agentmesh.android.lang.tr
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.net.toValue
import kotlinx.serialization.json.JsonPrimitive

private val stringSet = listSaver<Set<String>, String>(save = { it.toList() }, restore = { it.toSet() })

/** The room the buttons at the foot of a page take over its list. */
private val FOOT = 116.dp

/**
 * The home screen: the plans' limits, the bell and the settings at the top; under them a tab with every lead, and one for
 * each project in its own icon and colour, whose page is its leads with their agents. [open] is the agent on screen beside
 * it, on a window wide enough for both.
 */
@Composable
fun HomeScreen(model: HomeModel, a: HomeActions, modifier: Modifier = Modifier, open: Pair<String, String>? = null, limits: Limits = rememberLimits(model), firstTab: Int = 0) {
    val container = LocalContainer.current
    val runtimes by container.runtimes.collectAsStateWithLifecycleCompat()
    var showLimits by remember { mutableStateOf(false) }
    // What ends or renames something waits here for the user's yes.
    var asking by remember { mutableStateOf<Pair<String, AgentAction>?>(null) }
    var recordOn by remember { mutableStateOf("") }
    val tabs = model.tabs.tabs
    val pager = rememberPagerState(firstTab) { tabs.size + 1 }
    val scope = rememberCoroutineScope()
    val reduced = LocalReducedMotion.current
    val tabScroll = rememberScrollState()
    val lights = remember { LeadLightsState(tabScroll) }
    val folds by container.prefs.folds.collectAsStateWithLifecycleCompat()
    val hosts by container.hosts.hosts.collectAsStateWithLifecycleCompat()
    val context = LocalContext.current
    val notesCycle by container.prefs.notes.collectAsStateWithLifecycleCompat()
    val releaseNotes = remember { Notes.releases(context) }
    val daemons = remember(hosts) { hosts.associate { it.id to it.daemonId } }
    fun go(i: Int) { lights.clear(); scope.launch { if (reduced) pager.scrollToPage(i) else pager.animateScrollToPage(i) } }
    BackHandler(enabled = pager.currentPage > 0) { go(0) }
    CompositionLocalProvider(LocalAsk provides { host, action -> asking = host to action }, LocalOpenAgent provides open, LocalProjects provides model.tabs.byKey) {
        Column(modifier.fillMaxSize().background(MaterialTheme.colorScheme.background).statusBarsPadding().testTag("home")) {
            TopRow(model, limits, a) { showLimits = true }
            model.hosts.forEach { h -> key(h.hostId) { RecordControl(h.hostId, h.name, asking = recordOn == h.hostId) { recordOn = "" } } }
            model.hosts.filter { !it.up && it.note.isNotEmpty() }.forEach { h ->
                Row(Modifier.fillMaxWidth().padding(start = 20.dp, end = 12.dp).testTag("host-offline"), verticalAlignment = Alignment.CenterVertically) {
                    Icon(Lucide.WifiOff, null, Modifier.size(16.dp), tint = rail.needText)
                    Text("${h.name}: ${h.note}", Modifier.padding(start = 10.dp).weight(1f), style = MaterialTheme.typography.bodySmall, color = rail.needText, maxLines = 2, overflow = TextOverflow.Ellipsis)
                    if (h.repair) TextButton(onClick = a.pair) { Text(t("Pair again")) }
                    else TextButton(onClick = { runtimes[h.hostId]?.nudge() }) { Text(t("Retry")) }
                }
            }
            if (model.hosts.isEmpty()) {
                EmptyHosts(Modifier.weight(1f), container.hosts.recoveredFrom != null, a.addHost, a.pair)
                return@Column
            }
            if (notesCycle?.let { Notes.button(releaseNotes, it) } == true) WhatsNewRow(a.openNews)
            CompositionLocalProvider(LocalLeadLights provides lights) {
                Box(Modifier.weight(1f)) {
                    Column {
                        ProjectTabs(model, a, pager.currentPage, lights, ::go)
                        HorizontalPager(pager, Modifier.weight(1f), key = { i -> if (i == 0) "leads" else tabs.getOrNull(i - 1)?.key ?: "gone-$i" }) { i ->
                            val tab = tabs.getOrNull(i - 1)
                            if (i == 0) LeadsPage(model, a, firstOpen = pager.currentPage == 0) { recordOn = it }
                            else if (tab != null) ProjectPage(tab, model, a)
                        }
                    }
                    LeadLights(lights, model, runtimes, daemons, folds, pager, Modifier.matchParentSize())
                }
            }
        }
    }
    if (showLimits) LimitsSheet(model, limits) { showLimits = false }
    asking?.let { (host, action) -> runtimes[host]?.let { AgentActionDialog(it, action) { asking = null } } ?: run { asking = null } }
}

/** "What's new": what changed since the version last used on this phone, for a look before it goes (opened, or after three days). */
@Composable
private fun WhatsNewRow(onClick: () -> Unit) {
    Row(
        Modifier.fillMaxWidth().clickable(onClick = onClick).padding(horizontal = 20.dp, vertical = 10.dp).testTag("whats-new"),
        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Icon(Lucide.Sparkles, null, Modifier.size(20.dp), tint = MaterialTheme.colorScheme.primary)
        Column(Modifier.weight(1f)) {
            Text(t("What's new"), style = MaterialTheme.typography.titleMedium)
            Text(t("What changed since the version you used last."), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
        Icon(Lucide.ChevronRight, null, Modifier.size(18.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant)
    }
}

@Composable
private fun TopRow(model: HomeModel, limits: Limits, a: HomeActions, onLimits: () -> Unit) {
    val large = LocalDensity.current.fontScale > 1.3f
    Row(Modifier.fillMaxWidth().heightIn(min = 56.dp).padding(start = 20.dp, end = 6.dp), verticalAlignment = Alignment.CenterVertically) {
        Icon(Lucide.Waypoints, null, Modifier.size(24.dp))
        // Beside many limit rings the mark stands alone rather than a cut name.
        var fits by remember(limits, large) { mutableStateOf(true) }
        if (fits) Text("agent-mesh" /* lang:ok: product name */, Modifier.padding(start = 10.dp, end = 8.dp).weight(1f), style = MaterialTheme.typography.titleLarge, maxLines = 1, softWrap = false, onTextLayout = { if (it.hasVisualOverflow) fits = false })
        else Spacer(Modifier.weight(1f))
        LimitRings(limits, max = if (large) 2 else 3, onClick = onLimits)
        val said = if (model.waiting > 0) t("Activity, {count} waiting for you", "count" to model.waiting) else if (model.unread > 0) t("Activity, {count} new", "count" to model.unread) else t("Activity")
        IconButton(onClick = a.activity, Modifier.padding(start = 4.dp).size(48.dp).testTag("open-activity").semantics { contentDescription = said }) {
            Box {
                Icon(Lucide.Bell, null, Modifier.size(22.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant)
                // The tabs' own marks: a yellow number for what needs the user, else a white dot for news.
                if (model.waiting > 0) Text("${model.waiting}", Modifier.align(Alignment.TopEnd).offset(8.dp, (-8).dp).background(rail.need, CircleShape).padding(horizontal = 4.dp), style = MaterialTheme.typography.labelSmall, color = rail.onNeed)
                else if (model.unread > 0) Box(Modifier.align(Alignment.TopEnd).offset(4.dp, (-4).dp).size(9.dp).background(MaterialTheme.colorScheme.onSurface, CircleShape))
            }
        }
        IconButton(onClick = a.settings, Modifier.size(48.dp).testTag("open-settings")) { Icon(Lucide.Settings, t("Settings"), Modifier.size(22.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant) }
    }
}

private val TAB = RoundedCornerShape(topStart = 26.dp, topEnd = 26.dp)

/**
 * The tabs: Leads, General, then each project. One that waits for the user is never out of sight unsaid: when its question comes
 * its tab scrolls into view, and while it is past an edge that edge says how many wait there.
 */
@Composable
private fun ProjectTabs(model: HomeModel, a: HomeActions, selected: Int, lights: LeadLightsState, onSelect: (Int) -> Unit) {
    val tabs = model.tabs.tabs
    val scroll = lights.tabScroll
    val scope = rememberCoroutineScope()
    val density = LocalDensity.current
    val reduced = LocalReducedMotion.current
    // Where each project's tab is in the row, to tell which are out of sight.
    val places = lights.tabs
    var width by remember { mutableStateOf(0) }
    val waiting = tabs.filter { it.asks > 0 }
    val before = waiting.filter { t -> places[t.key]?.let { it.last - it.first > 0 && (it.first + it.last) / 2 < scroll.value } == true }
    val after = waiting.filter { t -> places[t.key]?.let { (it.first + it.last) / 2 > scroll.value + width } == true }
    suspend fun show(t: ProjectTab, end: Boolean) {
        val at = places[t.key] ?: return
        val to = if (end) at.last - width + with(density) { 24.dp.roundToPx() } else at.first - with(density) { 24.dp.roundToPx() }
        if (reduced) scroll.scrollTo(to) else scroll.animateScrollTo(to)
    }
    val asked = waiting.joinToString("\n") { it.key }
    LaunchedEffect(asked, width > 0) { after.firstOrNull()?.let { show(it, end = true) } }
    Box(Modifier.fillMaxWidth().onSizeChanged { lights.tabsHeight = it.height }.padding(top = 8.dp).onSizeChanged { width = it.width }) {
        PrimaryScrollableTabRow(
            selected.coerceAtMost(tabs.size), Modifier.fillMaxWidth().testTag("project-tabs"), scrollState = scroll, containerColor = Color.Transparent,
            contentColor = MaterialTheme.colorScheme.onSurface, edgePadding = 14.dp, indicator = {}, divider = {}, minTabWidth = 88.dp,
        ) {
            LeadsTab(model, selected == 0) { onSelect(0) }
            tabs.forEachIndexed { i, t ->
                key(t.key) {
                    val tone = toneOf(t.colour)
                    val framed = t.group.isNotEmpty() && t.inside.isEmpty() || t.within.isNotEmpty()
                    val last = framed && tabs.getOrNull(i + 1)?.let { it.hostId == t.hostId && it.within.isNotEmpty() } != true
                    val canAct = model.canAct(t.hostId)
                    WithMenu({ d -> ProjectMenu(t, model, canAct, a, d) }, Modifier.padding(start = if (framed && t.group.isNotEmpty()) 6.dp else 0.dp, end = if (last) 6.dp else 0.dp).onPlaced { c -> places[t.key] = c.positionInParent().x.toInt().let { x -> x..x + c.size.width } }) { menu -> TabTile(
                        t.name, selected == i + 1, projectIcon(t.icon), tile = tone.color, ink = rail.ink, ground = tone.tint, label = if (selected == i + 1) tone.color else MaterialTheme.colorScheme.onSurfaceVariant,
                        asks = t.asks, fresh = t.fresh, marks = t.marks, up = t.up, host = if (model.many) t.hostName else "",
                        parts = t.inside.map { toneOf(it.colour).color }, open = t.group.isNotEmpty() && t.inside.isEmpty(),
                        frame = if (framed) RoundedCornerShape(topStart = if (t.group.isNotEmpty()) 24.dp else 0.dp, topEnd = if (last) 24.dp else 0.dp) else null,
                        // Holding a project groups it with others; a super project and what is in one show what else there is.
                        onHold = { if (canAct && t.group.isEmpty() && t.within.isEmpty()) a.group(t.hostId, GroupAsk.New(t.repo)) else menu() }.takeIf { !t.general },
                    ) { onSelect(i + 1) } }
                }
            }
            if (model.canNewProject) {
                val startable = model.writable.filter { it.up && it.startsProjects }
                key("new-project") {
                    WithMenu({ d -> startable.forEach { h -> MenuItem(t("On {host}", "host" to h.name), tag = "new-project-${h.name}") { d(); a.newProject(h.hostId) } } }) { open ->
                        TabTile(
                            t("New project"), false, Lucide.FolderPlus, tile = rail.agent, ink = MaterialTheme.colorScheme.onSurface, ground = rail.page,
                            label = MaterialTheme.colorScheme.onSurfaceVariant, asks = 0, fresh = false, marks = null, beside = true, up = true, host = "",
                        ) { startable.singleOrNull()?.let { a.newProject(it.hostId) } ?: open() }
                    }
                }
            }
        }
        if (before.isNotEmpty()) EdgeCount(before.sumOf { it.asks }, true, Modifier.align(Alignment.CenterStart)) { lights.clear(); scope.launch { show(before.last(), end = false) } }
        if (after.isNotEmpty()) EdgeCount(after.sumOf { it.asks }, false, Modifier.align(Alignment.CenterEnd)) { lights.clear(); scope.launch { show(after.first(), end = true) } }
    }
}

/** At an edge of the tabs: how many questions wait past it; a tap goes there. */
@Composable
private fun EdgeCount(n: Int, before: Boolean, modifier: Modifier, onClick: () -> Unit) {
    FilledIconButton(
        onClick, modifier.padding(horizontal = 4.dp).size(48.dp).semantics { contentDescription = tn("Show the projects with {n} more", "Show the projects with {n} more", n) }.testTag("tabs-edge"),
        colors = IconButtonDefaults.filledIconButtonColors(containerColor = rail.need, contentColor = rail.onNeed),
    ) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            if (before) Icon(Lucide.ChevronRight, null, Modifier.size(14.dp).rotate(180f))
            Text("$n", style = MaterialTheme.typography.labelLarge, fontWeight = FontWeight.ExtraBold)
            if (!before) Icon(Lucide.ChevronRight, null, Modifier.size(14.dp))
        }
    }
}

@Composable
private fun LeadsTab(model: HomeModel, selected: Boolean, onClick: () -> Unit) {
    val r = rail
    TabTile(
        t("Leads"), selected, Lucide.Crown, tile = if (selected) r.drawn else r.agent, ink = if (selected) MaterialTheme.colorScheme.background else MaterialTheme.colorScheme.onSurface, ground = r.page,
        label = if (selected) MaterialTheme.colorScheme.onSurface else MaterialTheme.colorScheme.onSurfaceVariant, asks = model.tabs.tabs.sumOf { it.asks } + model.tabs.operators.values.sumOf { it.asks }, fresh = model.tabs.tabs.any { it.fresh }, marks = null, beside = model.tabs.tabs.isNotEmpty(), up = true, host = "", onClick = onClick,
    )
}

@Composable
private fun TabTile(
    name: String, selected: Boolean, icon: ImageVector, tile: Color, ink: Color, ground: Color, label: Color, asks: Int, fresh: Boolean, /** Its leads, one badge each; null for the tab that is no project's. */ marks: List<Pair<String, LeadMark>>?, /** Projects stand beside it. */ beside: Boolean = true, up: Boolean, host: String,
    modifier: Modifier = Modifier, /** A folded super project's repos, as small tiles in one. */ parts: List<Color> = emptyList(), /** An open super project: its tile is only drawn round. */ open: Boolean = false,
    /** The frame it stands in with others of its super project. */ frame: RoundedCornerShape? = null, onHold: (() -> Unit)? = null, onClick: () -> Unit,
) {
    val words = listOfNotNull(name, host.ifEmpty { null }, if (asks > 0) t("{count} waiting for you", "count" to asks) else if (fresh) t("new for you") else null, marks?.groupBy({ it.second }, { it.first })?.entries?.joinToString { (m, l) -> m.said(l.size) }?.ifEmpty { null }, if (!up) t("offline") else null).joinToString()
    Box(
        modifier.then(if (frame != null) Modifier.background(rail.soft, frame) else Modifier).clip(TAB).background(if (selected) ground else Color.Transparent)
            .combinedClickable(role = Role.Tab, onLongClickLabel = if (onHold != null) t("Group it or change it") else null, onLongClick = onHold, onClick = onClick)
            .semantics { contentDescription = words; this.selected = selected }.testTag("tab-$name"),
        contentAlignment = Alignment.Center,
    ) {
        Column(
            Modifier.widthIn(min = 88.dp, max = (128 * LocalDensity.current.fontScale.coerceIn(1f, 1.8f)).dp).heightIn(min = 104.dp).padding(start = 10.dp, end = 10.dp, top = 14.dp, bottom = 11.dp).clearAndSetSemantics {},
            horizontalAlignment = Alignment.CenterHorizontally, verticalArrangement = Arrangement.spacedBy(7.dp),
        ) {
            Box(Modifier.size(52.dp), contentAlignment = Alignment.Center) {
                val shape = RoundedCornerShape(16.dp)
                if (parts.isNotEmpty()) Column(Modifier.size(52.dp).background(rail.agent, shape), Arrangement.spacedBy(3.dp, Alignment.CenterVertically), Alignment.CenterHorizontally) {
                    val across = if (parts.size > 4) 3 else 2
                    val side = if (across == 3) 11.dp else 16.dp
                    parts.take(9).chunked(across).forEach { row -> Row(horizontalArrangement = Arrangement.spacedBy(3.dp)) { repeat(across) { i -> Box(Modifier.size(side).background(row.getOrNull(i) ?: Color.Transparent, RoundedCornerShape(side * 0.28f))) } } }
                }
                else if (open) Box(Modifier.size(52.dp).border(2.dp, tile, shape), contentAlignment = Alignment.Center) { Icon(Lucide.LayoutGrid, null, Modifier.size(23.dp), tint = tile) }
                else Box(Modifier.size(52.dp).background(if (up) tile else tile.copy(alpha = 0.4f), shape), contentAlignment = Alignment.Center) { Icon(icon, null, Modifier.size(26.dp), tint = ink) }
                if (marks == null) NeedCount(asks, Modifier.align(Alignment.TopEnd).offset(8.dp, (-8).dp))
                // A project's dot is yellow while something of it waits for the user, white for news alone.
                if (if (asks > 0) marks != null else fresh) Box(Modifier.align(Alignment.TopEnd).offset(4.dp, (-4).dp).size(12.dp).background(if (asks > 0) rail.need else rail.drawn, CircleShape))
            }
            // The Leads tab keeps the row empty, so its name stands level with the projects'.
            if (marks != null || beside) LeadMarks(marks.orEmpty(), tile)
            Text(name, style = MaterialTheme.typography.labelMedium, fontWeight = if (selected) FontWeight.Bold else FontWeight.SemiBold, color = label, maxLines = 1, overflow = TextOverflow.Ellipsis)
        }
    }
}

/** The list of a page, which the lights between leads find its rows in. */
@Composable
private fun rememberLitList(page: String): LazyListState {
    val list = rememberLazyListState()
    val lights = LocalLeadLights.current
    DisposableEffect(lights, page, list) {
        lights?.lists?.put(page, list)
        onDispose { lights?.lists?.remove(page, list) }
    }
    return list
}

/** A tab's page: its ground meets the tab's, and the buttons float at its foot. */
@Composable
private fun Page(ground: Color, squareStart: Boolean, foot: @Composable androidx.compose.foundation.layout.RowScope.() -> Unit, list: LazyListState, over: @Composable (Modifier) -> Unit = {}, content: LazyListScope.() -> Unit) {
    Box(Modifier.fillMaxSize().clip(RoundedCornerShape(topStart = if (squareStart) 0.dp else 32.dp, topEnd = 32.dp)).background(ground), contentAlignment = Alignment.TopCenter) {
        val place = Modifier.widthIn(max = ReadingWidth).fillMaxSize()
        LazyColumn(place, list, contentPadding = PaddingValues(top = 14.dp, bottom = FOOT), content = content)
        over(place)
        // The buttons stand on their own ground, which the list fades into.
        Row(Modifier.align(Alignment.BottomCenter).widthIn(max = ReadingWidth).fillMaxWidth().background(Brush.verticalGradient(0f to ground.copy(alpha = 0f), 0.35f to ground)).navigationBarsPadding().padding(horizontal = 18.dp, vertical = 16.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) { foot() }
    }
}

@Composable
private fun FootButton(icon: ImageVector, what: String, tag: String, onClick: () -> Unit) {
    FilledIconButton(onClick, Modifier.size(48.dp).testTag(tag), colors = IconButtonDefaults.filledIconButtonColors(containerColor = rail.field, contentColor = MaterialTheme.colorScheme.onSurface)) { Icon(icon, what, Modifier.size(20.dp)) }
}

@Composable
private fun NewLead(container: Color, ink: Color, onClick: () -> Unit) {
    ExtendedFloatingActionButton(onClick, Modifier.heightIn(min = 64.dp).testTag("new-lead"), shape = RoundedCornerShape(22.dp), containerColor = container, contentColor = ink) {
        Icon(Lucide.Plus, null, Modifier.size(20.dp))
        Text(t("New lead"), Modifier.padding(start = 10.dp), style = MaterialTheme.typography.titleMedium.copy(fontSize = MaterialTheme.typography.titleMedium.fontSize * 1.06f))
    }
}

/**
 * Asked once, on the home of a paired phone: a card that says what the notifications are for, and the system's own
 * question only once it is tapped, so it never opens over what is being read.
 */
@Composable
private fun NotificationAsk() {
    val container = LocalContainer.current
    var show by remember { mutableStateOf(Build.VERSION.SDK_INT >= 33 && !container.prefs.askedForNotifications && !container.notifier.allowed()) }
    val ask = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) { }
    if (!show) return
    fun done() { container.prefs.askedForNotifications = true; show = false }
    Column(Modifier.fillMaxWidth().padding(horizontal = 12.dp).padding(bottom = 12.dp).background(MaterialTheme.colorScheme.surfaceContainerHigh, RoundedCornerShape(20.dp)).padding(start = 16.dp, end = 8.dp, top = 14.dp, bottom = 4.dp).testTag("ask-notifications")) {
        Text(t("Get a notification when an agent needs your answer or finishes."), style = MaterialTheme.typography.bodyLarge)
        FlowRow(Modifier.align(Alignment.End), horizontalArrangement = Arrangement.End) {
            TextButton(onClick = ::done, Modifier.heightIn(min = 48.dp)) { Text(t("Not now")) }
            TextButton(onClick = { done(); ask.launch(Manifest.permission.POST_NOTIFICATIONS) }, Modifier.heightIn(min = 48.dp).testTag("allow-notifications")) { Text(t("Allow notifications")) }
        }
    }
}

/** Asked once, until the user answers either way: whether leads may do what else waits for a press (`agents.trusted`). */
@Composable
private fun TrustAsk(runtime: HostRuntime) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val setting = state.settings["agents.trusted"]
    if (setting == null || setting.isSet) return
    val scope = rememberCoroutineScope()
    var busy by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf("") }
    fun answer(yes: Boolean) {
        busy = true
        error = ""
        scope.launch {
            try { runtime.setSetting("agents.trusted", JsonPrimitive(yes).toValue()) } catch (e: CancellationException) { throw e } catch (e: Exception) { error = say(e) } finally { busy = false }
        }
    }
    Column(Modifier.fillMaxWidth().padding(horizontal = 12.dp).padding(bottom = 12.dp).background(MaterialTheme.colorScheme.surfaceContainerHigh, RoundedCornerShape(20.dp)).padding(start = 16.dp, end = 12.dp, top = 14.dp, bottom = 4.dp).testTag("ask-trust"), verticalArrangement = Arrangement.spacedBy(6.dp)) {
        Text(t("Trust my agents?"), style = MaterialTheme.typography.titleMedium)
        Text(t("Leads you talk to then do by themselves what else waits for a press of yours, such as letting a program use a stored secret."), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
        Text(t("They also send, share, invite and delete in your connected accounts. You can turn that off alone in Settings."), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
        Text(t("A day has a limit, and Activity lists what they did."), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
        if (error.isNotEmpty()) Text(error, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error)
        FlowRow(Modifier.align(Alignment.End), horizontalArrangement = Arrangement.End) {
            TextButton(onClick = { answer(false) }, Modifier.heightIn(min = 48.dp), enabled = !busy) { Text(t("Not now")) }
            TextButton(onClick = { answer(true) }, Modifier.heightIn(min = 48.dp).testTag("trust-agents"), enabled = !busy) { Text(t("Trust my agents")) }
        }
    }
}

@Composable
private fun LeadsPage(model: HomeModel, a: HomeActions, firstOpen: Boolean, onRecord: (String) -> Unit) {
    val now = rememberNowMs(false)
    val leads = model.tabs.leads
    val earlier = remember(model.tabs) { model.tabs.earlier }
    var open by rememberSaveable { mutableStateOf(false) }
    val unread = model.hosts.sumOf { it.unread }
    val unreadable = model.hosts.sumOf { it.unreadable }
    OlderRuns(model, open)
    val starts = model.hosts.flatMap { h -> h.starts.map { h to it } }
    val list = rememberLitList(LeadLightsState.LEADS)
    // What a computer still lacks comes first: with nothing to run an agent on, its card is the one thing to do here.
    val runtimes by LocalContainer.current.runtimes.collectAsStateWithLifecycleCompat()
    val setups = model.hosts.filter { it.up }.mapNotNull { h -> runtimes[h.hostId]?.let { rt -> key(h.hostId) { rememberSetup(rt) }?.let { Triple(h, rt, it) } } }
    val unready = setups.filter { it.third.blocked }.map { it.first.hostId }.toSet()
    val startable = model.writable.filter { it.hostId !in unready }
    // The first time, what a lead is; with nothing to start one on, only that none runs.
    val noLead = when {
        startable.isEmpty() -> t("No lead is running.")
        earlier.size + unread + unreadable > 0 -> t("No lead is running. Tap New lead to start one.")
        else -> t("No lead is running. A lead is the agent you talk to: it works in one of your projects and can start more agents. Tap New lead to start one.")
    }
    Page(
        rail.page, squareStart = firstOpen,
        foot = {
            FootButton(Lucide.Search, t("Search"), "open-search", a.search)
            WithMenu({ d -> LeadsMenu(model, a, onRecord, d) }) { open ->
                // An older host's Operator has no row: what it asks shows on the button its entry is behind.
                Box { FootButton(Lucide.Ellipsis, t("More"), "leads-more", open); NeedCount(model.tabs.operators.values.sumOf { it.asks }, Modifier.align(Alignment.TopEnd).offset(4.dp, (-4).dp)) }
            }
            Box(Modifier.weight(1f))
            if (startable.isNotEmpty()) WithMenu({ d -> startable.forEach { h -> MenuItem(t("On {host}", "host" to h.name), tag = "new-lead-${h.name}") { d(); a.newLead(h.hostId, "", "") } } }) { open ->
                NewLead(rail.drawn, MaterialTheme.colorScheme.background) { startable.singleOrNull()?.let { a.newLead(it.hostId, "", "") } ?: open() }
            }
        },
        list = list,
    ) {
        item(key = "notify", contentType = "notify") { NotificationAsk() }
        items(setups, key = { "setup:${it.first.hostId}" }, contentType = { "setup" }) { (h, rt, setup) ->
            SetupCard(rt, h.name, setup, { kind, step -> a.setup(h.hostId, kind, step) }, Modifier.padding(horizontal = 12.dp).padding(bottom = 12.dp))
        }
        // One answer counts for all the user's computers, so one card asks.
        model.writable.firstOrNull { it.up && it.hostId !in unready }?.let { h -> runtimes[h.hostId] }?.let { rt -> item(key = "trust", contentType = "trust") { TrustAsk(rt) } }
        if (model.loading) item(key = "loading") { SkeletonRows(t("Loading the leads"), Modifier.padding(horizontal = 18.dp, vertical = 12.dp), rows = 6) }
        // With every host away the line above says so, and what runs there is not known.
        else if (leads.isEmpty() && starts.isEmpty() && setups.isEmpty() && model.hosts.any { it.up }) item(key = "empty") { Text(noLead, Modifier.padding(horizontal = 24.dp, vertical = 18.dp).testTag("home-empty"), style = MaterialTheme.typography.bodyLarge, color = MaterialTheme.colorScheme.onSurfaceVariant) }
        items(starts, key = { "start:${it.second.id}" }, contentType = { "start" }) { (h, s) -> Box(motionItem()) { StartRow(s, if (model.many) h.name else "") { a.openStart(h.hostId, s.id) } } }
        items(leads, key = { it.second.key }, contentType = { "lead" }) { (tab, l) -> Box(motionItem()) { LeadLineRow(l, tab, model.many, model.canAct(l.row.hostId), now, a) } }
        // The leads that are over, of every project: one with nothing else has no tab of its own.
        if (earlier.size + unread + unreadable > 0) item(key = "earlier", contentType = "fold") { FoldRow(t("Earlier ({count})", "count" to (earlier.size + unread)), open, { open = !open }, Modifier.padding(horizontal = 12.dp).testTag("leads-earlier")) }
        if (open) items(earlier, key = { "e:${it.second.key}" }, contentType = { "lead" }) { (tab, l) -> Box(motionItem()) { LeadLineRow(l, tab, model.many, model.canAct(l.row.hostId), now, a) } }
        if (open && unreadable > 0) item(key = "unreadable") { Text(tn("One more could not be read.", "{n} more could not be read.", unreadable), Modifier.padding(horizontal = 24.dp, vertical = 12.dp).testTag("leads-unreadable"), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant) }
    }
}

/** A project being made ready for its lead, or one that could not be: a tap opens the draft it came from. */
@Composable
private fun StartRow(s: ProjectStart, host: String, onClick: () -> Unit) {
    val failed = s.state == ProjectStartState.PROJECT_START_STATE_FAILED
    Row(
        Modifier.fillMaxWidth().clickable(onClick = onClick).padding(horizontal = 18.dp, vertical = 10.dp).testTag("project-start"),
        horizontalArrangement = Arrangement.spacedBy(14.dp), verticalAlignment = Alignment.CenterVertically,
    ) {
        Box(Modifier.size(48.dp).background(rail.agent, CircleShape), contentAlignment = Alignment.Center) {
            Icon(if (failed) Lucide.X else if (s.state == ProjectStartState.PROJECT_START_STATE_WAITING) Lucide.Hourglass else Lucide.FolderPlus, null, Modifier.size(20.dp), tint = if (failed) MaterialTheme.colorScheme.error else rail.drawn)
        }
        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(3.dp)) {
            Text(if (host.isEmpty()) s.place.name else t("{project} on {host}", "project" to s.place.name, "host" to host), style = MaterialTheme.typography.titleMedium, maxLines = 1, overflow = TextOverflow.Ellipsis)
            Text(startWords(s), style = MaterialTheme.typography.bodyMedium, color = if (failed) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 2, overflow = TextOverflow.Ellipsis)
        }
    }
}

/** What belongs to a host and no project: a recording, a super project, and the Operator of a host from before General. */
@Composable
private fun LeadsMenu(model: HomeModel, a: HomeActions, onRecord: (String) -> Unit, dismiss: () -> Unit) {
    val runtimes by LocalContainer.current.runtimes.collectAsStateWithLifecycleCompat()
    if (model.writable.isEmpty()) MenuItem(t("This device is read-only"), enabled = false) {}
    model.writable.forEachIndexed { i, h ->
        if (i > 0) HorizontalDivider()
        if (model.many) Text(h.name, Modifier.padding(horizontal = 14.dp, vertical = 8.dp), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
        if (!h.general) OperatorItems(h, model.tabs.operators[h.hostId], runtimes[h.hostId], a, dismiss)
        MenuItem(t("Record"), Lucide.Mic, enabled = h.up, tag = "record-${h.name}") { dismiss(); onRecord(h.hostId) }
        MenuItem(t("Group projects…"), Lucide.LayoutGrid, enabled = h.up, tag = "new-super") { dismiss(); a.group(h.hostId, GroupAsk.New()) }
    }
}

/** The Operator of a host from before General. */
@Composable
private fun OperatorItems(h: HostStatus, operator: LeadItem?, runtime: HostRuntime?, a: HomeActions, dismiss: () -> Unit) {
    val lead = operator?.row?.lead
    val clis = remember(h.hostId) { runtime?.state?.value?.let { cliChoices(it.settings.keys, it.daemon) }.orEmpty() }
    var choosing by remember(h.hostId) { mutableStateOf(false) }
    MenuItem(t("Operator"), Lucide.Sparkles, enabled = h.up || lead != null, tag = "operator-${h.name}", note = if ((operator?.asks ?: 0) > 0) t("Needs you") else "") {
        if (lead == null && clis.count { cliUnavailable(it) == null } > 1) { choosing = !choosing; return@MenuItem }
        dismiss()
        if (lead != null) a.openAgent(h.hostId, lead.id, Tab.Chat) else a.startOperator(h.hostId, "")
    }
    // None runs yet: the CLI it starts on, a missing or logged-out one with its reason. One that runs is moved from its chat.
    if (choosing) clis.forEach { c ->
        val why = cliUnavailable(c)
        MenuItem(t("On {cli}", "cli" to cliName(c.kind)), enabled = h.up && why == null, tag = "operator-on-${c.kind}", note = why.orEmpty()) { dismiss(); a.startOperator(h.hostId, c.kind) }
    }
    HorizontalDivider()
}

@Composable
private fun ProjectPage(tab: ProjectTab, model: HomeModel, a: HomeActions) {
    val tone = toneOf(tab.colour)
    val canAct = model.canAct(tab.hostId)
    val runtimes by LocalContainer.current.runtimes.collectAsStateWithLifecycleCompat()
    val waits = remember(tab) { runtimes[tab.hostId]?.state?.value?.agentWaits.orEmpty() }
    // The folds the user opened: a lead's ended agents, and the ends of the page.
    var opened by rememberSaveable(stateSaver = stringSet) { mutableStateOf(emptySet<String>()) }
    fun flip(k: String) { opened = if (k in opened) opened - k else opened + k }
    var options by remember { mutableStateOf(false) }
    OlderRuns(model, "earlier" in opened)
    val list = rememberLitList(tab.key)
    // General is where someone new starts: what this computer lacks is said there too.
    val runtime = runtimes[tab.hostId]
    val setup = if (tab.general && tab.up && runtime != null) rememberSetup(runtime) else null
    Page(tone.tint, squareStart = false, foot = { Box(Modifier.weight(1f)); if (canAct) NewLead(tone.color, rail.ink) { a.newLead(tab.hostId, tab.repo, tab.group) } }, list, over = { m -> runtimes[tab.hostId]?.let { MessageLights(it.sent, tab.leads, list, m) } }) {
        item(key = "title", contentType = "title") {
            Row(Modifier.fillMaxWidth().padding(start = 26.dp, end = 12.dp, bottom = 4.dp), verticalAlignment = Alignment.CenterVertically) {
                Column(Modifier.weight(1f)) {
                    Text(tab.name, style = MaterialTheme.typography.headlineLarge, color = tone.color, maxLines = 2, overflow = TextOverflow.Ellipsis)
                    if (tab.group.isNotEmpty() && (tab.inside.isNotEmpty() || tab.sections.any { it.leads.isNotEmpty() })) Text(if (tab.inside.isEmpty()) t("Leads across its projects") else tab.inside.joinToString { it.name }, style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    if (model.many) Text(tab.hostName, style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
                if (canAct && tab.repo.isNotEmpty() && !tab.general) IconButton(onClick = { options = true }, Modifier.size(48.dp).testTag("project-options")) { Icon(Lucide.SlidersHorizontal, t("Mode and pace"), Modifier.size(22.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant) }
                if (tab.group.isNotEmpty()) { val prefs = LocalContainer.current.prefs; val folded = tab.inside.isNotEmpty(); IconButton(onClick = { prefs.fold(tab.key, !folded) }, Modifier.size(48.dp).testTag("group-fold")) { Icon(if (folded) Lucide.Unfold else Lucide.Fold, if (folded) t("Show a tab for each project") else t("Fold into one tab"), Modifier.size(22.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant) } }
                if (!tab.general) WithMenu({ d -> ProjectMenu(tab, model, canAct, a, d) }) { open -> IconButton(onClick = open, Modifier.size(48.dp).testTag("project-more")) { Icon(Lucide.Ellipsis, t("More"), Modifier.size(22.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant) } }
            }
        }
        if ((tab.sections + tab.below).all { it.leads.isEmpty() && it.project.shells.isEmpty() && it.also.isEmpty() }) item(key = "none") { Text(if (tab.general) t("For work that belongs to no project: a search, your browser or mail, this computer, agent-mesh itself.") else if (tab.group.isNotEmpty() && tab.inside.isEmpty()) t("No lead works across these projects yet.") else t("No lead is running here."), Modifier.padding(horizontal = 26.dp, vertical = 14.dp), style = MaterialTheme.typography.bodyLarge, color = MaterialTheme.colorScheme.onSurfaceVariant) }
        if (setup != null && runtime != null) item(key = "setup", contentType = "setup") { SetupCard(runtime, tab.hostName, setup, { kind, step -> a.setup(tab.hostId, kind, step) }, Modifier.padding(horizontal = 12.dp).padding(bottom = 12.dp)) }
        val sections = tab.sections + tab.below
        val titled = sections.size > 1
        sections.forEach { s ->
            val p = s.project
            if (titled && (s.leads.isNotEmpty() || p.shells.isNotEmpty() || s.also.any { it.across.isEmpty() })) item(key = "s:${p.key}", contentType = "section") {
                Text(if (isGroupFolder(p.repo, tab.group)) tab.name else p.name, Modifier.padding(start = 28.dp, top = 14.dp, bottom = 6.dp), style = MaterialTheme.typography.titleSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            s.leads.forEach { l -> leadBlock(l, "", p.repo, tone, canAct, a, waits, opened, ::flip) }
            itemsIndexed(p.shells, key = { _, sh -> "sh:${sh.id}" }, contentType = { _, _ -> "shell" }) { i, sh -> Box(motionItem()) { ShellLine(tab.hostId, sh, p.shells.size > 1, i, canAct, a) } }
            // On a folded page the super project's own leads are at its top already.
            val across = if (tab.within.isEmpty()) emptyList() else s.also.filter { it.across.isNotEmpty() }
            val also = s.also.filter { it.across.isEmpty() }
            if (across.isNotEmpty()) {
                item(key = "across:${p.key}", contentType = "section") { Text(t("Works here from {group}", "group" to tab.within), Modifier.padding(start = 28.dp, top = 18.dp, bottom = 6.dp), style = MaterialTheme.typography.titleSmall, color = MaterialTheme.colorScheme.onSurfaceVariant) }
                items(across, key = { "across:${it.key}" }, contentType = { "lead" }) { l -> Box(motionItem().padding(horizontal = 12.dp)) { LeadCard(l, tone, canAct, a, waits) } }
            }
            if (also.isNotEmpty()) {
                val k = "also:${p.key}"
                item(key = k, contentType = "fold") { FoldRow(t("Also working here ({count})", "count" to also.size), k in opened, { flip(k) }, Modifier.padding(horizontal = 12.dp)) }
                if (k in opened) also.forEach { l -> leadBlock(l, "also:${p.key}:", p.repo, tone, canAct, a, waits, opened, ::flip) }
            }
        }
        runtimes[tab.hostId]?.let { r -> item(key = "repeated", contentType = "repeated") { RepeatedRuns(r, tab, canAct) } }
        val earlier = sections.flatMap { it.earlier }.distinctBy { it.key }
        if (earlier.isNotEmpty()) {
            item(key = "earlier", contentType = "fold") { FoldRow(t("Earlier ({count})", "count" to earlier.size), "earlier" in opened, { flip("earlier") }, Modifier.padding(horizontal = 12.dp)) }
            if ("earlier" in opened) items(earlier, key = { "e:${it.key}" }, contentType = { "lead" }) { l -> Box(motionItem().padding(horizontal = 12.dp)) { LeadCard(l, tone, canAct, a, waits) } }
        }
    }
    if (options) ProjectOptions(tab) { options = false }
}

/** A lead's card, its agents as a tree under it, and its ended ones in one fold. */
private fun LazyListScope.leadBlock(l: LeadItem, prefix: String, /** The project of the page; its agents of another say which. */ here: String, tone: Tone, canAct: Boolean, a: HomeActions, waits: Map<String, dev.agentmesh.gen.agentmesh.v1.AgentWait>, opened: Set<String>, flip: (String) -> Unit) {
    val k = prefix + l.key
    item(key = "l:$k", contentType = "card") { Box(motionItem().padding(horizontal = 12.dp).padding(top = 4.dp)) { LeadCard(l, tone, canAct, a, waits) } }
    itemsIndexed(l.agents, key = { _, x -> "a:$k:${x.agent.id}" }, contentType = { _, _ -> "agent" }) { i, x ->
        Box(motionItem().padding(horizontal = 12.dp)) { AgentTreeRow(l.row.hostId, x, tone, last = i == l.agents.lastIndex && l.done.isEmpty(), canAct, a, here = here) }
    }
    if (l.done.isEmpty()) return
    val open = "done:$k" in opened
    item(key = "d:$k", contentType = "fold") { Box(motionItem().padding(horizontal = 12.dp)) { FoldRow(endedWords(l.done.map { it.agent }), open, { flip("done:$k") }, tone = tone) } }
    if (open) items(l.done, key = { x -> "x:$k:${x.agent.id}" }, contentType = { "agent" }) { x -> Box(motionItem().padding(start = 76.dp, end = 12.dp)) { AgentTreeRow(l.row.hostId, x, tone, last = true, canAct, a, tree = false, here = here) } }
}

@Composable
private fun ShellLine(hostId: String, sh: ShellRow, several: Boolean, index: Int, canAct: Boolean, a: HomeActions) {
    val ask = LocalAsk.current
    Box(Modifier.padding(horizontal = 12.dp)) {
        WithMenu({ d -> MenuItem(t("End the terminal…"), Lucide.CircleX, enabled = canAct, tag = "shell-end") { d(); ask(hostId, AgentAction.EndShell(sh.id, repoName(sh.repo))) } }) { menu ->
            androidx.compose.material3.ListItem(
                onClick = { a.openShell(hostId, sh.id) }, onLongClick = menu, onLongClickLabel = t("Menu"), modifier = Modifier.fillMaxWidth().testTag("shell-${sh.id}"),
                shapes = androidx.compose.material3.ListItemDefaults.shapes(shape = RoundedCornerShape(22.dp)), colors = androidx.compose.material3.ListItemDefaults.colors(containerColor = Color.Transparent),
                contentPadding = PaddingValues(horizontal = 21.dp, vertical = 9.dp),
                leadingContent = { Box(Modifier.size(40.dp).background(rail.agent, CircleShape), contentAlignment = Alignment.Center) { Icon(Lucide.SquareTerminal, null, Modifier.size(18.dp)) } },
            ) { Text(if (!several) t("Terminal") else if (sh.startedMs > 0) t("Terminal, {time}", "time" to clock(sh.startedMs)) else t("Terminal {number}", "number" to (index + 1)), style = MaterialTheme.typography.titleSmall) }
        }
    }
}

@Composable
private fun ProjectMenu(tab: ProjectTab, model: HomeModel, canAct: Boolean, a: HomeActions, dismiss: () -> Unit) {
    val prefs = LocalContainer.current.prefs
    val context = LocalContext.current
    val hidden by prefs.hidden.collectAsStateWithLifecycleCompat()
    val pins by prefs.pins.collectAsStateWithLifecycleCompat()
    if (canAct) {
        MenuItem(t("New terminal"), Lucide.SquareTerminal, enabled = tab.up, tag = "new-shell") { dismiss(); a.newShell(tab.hostId, tab.repo, tab.group) }
        MenuItem(t("New plain agent"), Lucide.Terminal, enabled = tab.up, tag = "new-agent") { dismiss(); a.newAgent(tab.hostId, tab.repo, tab.group) }
    }
    if (tab.group.isNotEmpty()) {
        val folded = tab.inside.isNotEmpty()
        if (canAct) {
            MenuItem(t("Change its projects…"), Lucide.LayoutGrid, enabled = tab.up, tag = "group-change") { dismiss(); a.group(tab.hostId, GroupAsk.Edit(tab.group, tab.name)) }
            MenuItem(t("Rename…"), Lucide.Pencil, enabled = tab.up, tag = "group-rename") { dismiss(); a.group(tab.hostId, GroupAsk.Rename(tab.group, tab.name)) }
        }
        MenuItem(if (folded) t("Show a tab for each project") else t("Fold into one tab"), if (folded) Lucide.Unfold else Lucide.Fold, tag = "group-fold-menu") { dismiss(); prefs.fold(tab.key, !folded) }
        if (canAct) MenuItem(t("Split up…"), Lucide.Scissors, enabled = tab.up, tag = "group-split") { dismiss(); a.group(tab.hostId, GroupAsk.Split(tab.group, tab.name)) }
    } else if (canAct && tab.within.isEmpty()) MenuItem(t("Group with…"), Lucide.LayoutGrid, enabled = tab.up, tag = "group-with") { dismiss(); a.group(tab.hostId, GroupAsk.New(tab.repo)) }
    else if (canAct) {
        val holder = model.tabs.tabs.firstOrNull { it.hostId == tab.hostId && it.group.isNotEmpty() && it.name == tab.within }
        if (holder != null) MenuItem(t("Take out of {group}…", "group" to tab.within), Lucide.Scissors, enabled = tab.up, tag = "group-out") { dismiss(); a.group(tab.hostId, GroupAsk.TakeOut(holder.group, holder.name, tab.repo)) }
    }
    if (tab.repo.isNotEmpty() && tab.within.isNotEmpty()) MenuItem(t("Copy the path"), Lucide.Copy, tag = "project-copy") { dismiss(); copyToClipboard(context, tab.repo, t("path")) }
    else if (tab.repo.isNotEmpty()) {
        val pinned = tab.repo in pins[tab.hostId].orEmpty()
        MenuItem(if (pinned) t("Unpin") else t("Pin"), if (pinned) Lucide.PinOff else Lucide.Pin, tag = "project-pin") { dismiss(); if (pinned) prefs.unpin(tab.hostId, tab.repo) else prefs.pin(tab.hostId, tab.repo) }
        val key = dev.agentmesh.android.derive.projectKey(tab.hostId, tab.repo)
        MenuItem(if (key in hidden) t("Show again") else t("Hide"), if (key in hidden) Lucide.Eye else Lucide.EyeOff, tag = "project-hide") { dismiss(); if (key in hidden) prefs.unhide(key) else prefs.hide(key) }
        MenuItem(t("Copy the path"), Lucide.Copy, tag = "project-copy") { dismiss(); copyToClipboard(context, tab.repo, t("path")) }
    }
}

/** The mode and the pace of a project's runs that have none of their own. */
@OptIn(ExperimentalMaterial3Api::class, ExperimentalLayoutApi::class)
@Composable
private fun ProjectOptions(tab: ProjectTab, onDismiss: () -> Unit) {
    val runtime = LocalContainer.current.runtimes.collectAsStateWithLifecycleCompat().value[tab.hostId] ?: return
    var now by remember { mutableStateOf<SetModeResponse?>(null) }
    var error by remember { mutableStateOf("") }
    val scope = rememberCoroutineScope()
    fun set(mode: String = "", pace: String = "") {
        error = ""
        scope.launch { try { now = runtime.awaitApi().setMode(repo = tab.repo, mode = mode, pace = pace) } catch (e: CancellationException) { throw e } catch (e: Exception) { error = say(e) } }
    }
    LaunchedEffect(runtime, tab.repo) { set() }
    ModalBottomSheet(onDismissRequest = onDismiss) {
        Column(Modifier.fillMaxWidth().padding(start = 20.dp, end = 20.dp, bottom = 24.dp).testTag("project-options-sheet"), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            SheetTitle(tab.name)
            val r = now
            if (r == null && error.isEmpty()) repeat(2) { Skeleton(Modifier.fillMaxWidth(), height = 40.dp, radius = 20.dp) }
            if (r != null) {
                @Composable
                fun choices(title: String, value: String, all: List<Pair<String, String>>, pick: (String) -> Unit) {
                    Text(title, style = MaterialTheme.typography.titleSmall)
                    FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        (listOf("inherit" to t("Host default")) + all).forEach { (id, label) -> FilterChip(value == id, { pick(id) }, { Text(label) }, Modifier.testTag("project-$id")) }
                    }
                }
                choices(t("Mode"), projectModeValue(r.projectMode), Mode.entries.map { it.id to tr(it.label) }) { set(mode = it) }
                choices(t("Pace"), projectPaceValue(r.projectPace), Pace.entries.map { it.id to tr(it.label) }) { set(pace = it) }
            }
            if (error.isNotEmpty()) Text(error, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
        }
    }
}
