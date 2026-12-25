package dev.agentmesh.android.ui.home

import androidx.compose.animation.core.Animatable
import androidx.compose.animation.core.LinearEasing
import androidx.compose.animation.core.tween
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.ScrollState
import androidx.compose.foundation.background
import androidx.compose.foundation.interaction.DragInteraction
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyListItemInfo
import androidx.compose.foundation.lazy.LazyListState
import androidx.compose.foundation.pager.PagerState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshotFlow
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.Path
import androidx.compose.ui.graphics.PathEffect
import androidx.compose.ui.graphics.PathMeasure
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.StrokeJoin
import androidx.compose.ui.graphics.drawscope.DrawScope
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.layout.onSizeChanged
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Density
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.compose.ui.unit.toSize
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.repeatOnLifecycle
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.derive.LeadItem
import dev.agentmesh.android.derive.ProjectTab
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.ui.LocalMeshTheme
import dev.agentmesh.android.ui.LocalReducedMotion
import dev.agentmesh.android.ui.ReadingWidth
import dev.agentmesh.android.ui.rail
import dev.agentmesh.gen.agentmesh.v1.Message
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Job
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.drop
import kotlinx.coroutines.launch

/*
 * The light that runs from one lead to another as it writes to it (the desktop's `lead_lights.rs`): down the page's left
 * edge between two leads on it, else along the seam under the tabs, to the other project's tab. It leaves a trace for a few
 * seconds, and a word in the rows that says with whom.
 */

/** Lights that move at once; of any more only the trace is shown. */
private const val AT_ONCE = 3
/** Traces at once, those with no light of their own among them. */
private const val TRACES = 6
/** How long a trace stays, from the start of its light, and what it takes to come, to settle and to go (ms). */
private const val LASTS = 6000
private const val COMES = 250
private const val SETTLES = 400
private const val GOES = 600
/** How strong a trace is while its light runs, after it, with no light at all, and as one of too many. */
private const val FRESH = .82f
private const val RESTS = .36f
private const val STILL = .46f
private const val EXTRA = .28f

private val GUTTER = 10.dp
/** Where a lead's disc begins in its row: on the Leads tab, and in a card on its project's page. */
private val ROW_DISC = 18.dp
private val CARD_DISC = 28.dp
/** The seam and the tabs' ends over it, from the tabs' foot. */
private val SEAM = 2.dp
private val TAB_END = 8.dp

/** One end of a message: a lead, and the project it is in. */
private class End(val lead: LeadItem, val agent: String, val project: ProjectTab)

private class Trace(val from: End, val to: End, /** When its light arrives (ms); 0 has none. */ val lands: Int, /** One of too many: its line is dashed. */ val extra: Boolean, /** Nothing moves. */ val still: Boolean) {
    /** How long it is there (ms); read as it is drawn, so only that is done again. */
    val age = Animatable(0f)
    var job: Job? = null
}

/** What a lead's row says of the last message to or from another. */
class LeadWord(val with: String, val color: Color, val out: Boolean)

/** What the lights between leads are drawn from: where the tabs are, each page's list, and what is under way. */
class LeadLightsState(val tabScroll: ScrollState) {
    /** Where each project's tab is in the row. */
    val tabs = mutableStateMapOf<String, IntRange>()
    /** How high the row of tabs is. */
    var tabsHeight by mutableIntStateOf(0)
    /** The list of each page, by its tab's key; the Leads tab's is [LEADS]. */
    val lists = mutableStateMapOf<String, LazyListState>()
    val words = mutableStateMapOf<String, LeadWord>()
    private val traces = mutableStateListOf<Trace>()
    /** The room of the tabs and the pages together. */
    var area by mutableStateOf(Size.Zero)

    internal fun clear() = traces.toList().forEach { it.job?.cancel() }

    internal fun DrawScope.draw(model: HomeModel, page: () -> String, colors: (ProjectTab) -> Color, head: Color) = traces.forEach { x ->
        way(x.from, x.to, model, page())?.let { drawTrace(x, it, colors(x.from.project), colors(x.to.project), head) }
    }

    private fun end(model: HomeModel, host: String?, agent: String): End? {
        for (tab in model.tabs.tabs.flatMap { it.inside + it }) {
            val lead = tab.leads.firstOrNull { it.row.hostId == host && it.row.leader?.id == agent } ?: continue
            return End(lead, agent, tab)
        }
        return null
    }

    /** Takes up a message [host] tells of. One from a lead of another computer is told by the computer it went to; the sender's own copy names a lead that is not there. */
    internal fun hear(m: Message, host: String, daemons: Map<String, String?>, model: HomeModel, page: String, colors: (ProjectTab) -> Color, reduced: Boolean, /** The pages are being swiped: no line would lie right. */ moving: Boolean, density: Density, scope: CoroutineScope) {
        if (m.from.id == m.toId) return
        val sender = if (m.fromHostId.isEmpty()) host else daemons.entries.firstOrNull { it.value == m.fromHostId }?.key
        val from = end(model, sender, m.from.id) ?: return
        val to = end(model, host, m.toId) ?: return
        val flying = traces.filter { it.age.value < it.lands }
        fun Trace.runs(a: End, b: End) = this.from.agent == a.agent && this.to.agent == b.agent
        if (flying.any { it.runs(from, to) }) return
        val extra = !reduced && flying.size >= AT_ONCE
        val way = if (moving) null else density.way(from, to, model, page)
        val lands = if (way == null || reduced || extra) 0 else (way.length / density.density / 360 * 1000).toInt().coerceIn(700, 1500)
        scope.launch { say(from, to, lands, colors) }
        if (way == null) return
        // The line is one for both directions.
        traces.filter { it.runs(from, to) || it.runs(to, from) }.forEach { it.job?.cancel(); traces.remove(it) }
        if (traces.size >= TRACES) return
        val x = Trace(from, to, lands, extra, still = reduced)
        traces.add(x)
        // It runs up to its first wait at once: a job ended before it ran would leave its trace there.
        x.job = scope.launch(start = CoroutineStart.UNDISPATCHED) {
            try {
                if (x.still) return@launch delay(LASTS.toLong())
                // Nothing is drawn again while the trace only stands there.
                val settled = if (lands > 0) lands + SETTLES else COMES
                x.age.animateTo(settled.toFloat(), tween(settled, easing = LinearEasing))
                delay((LASTS - GOES - settled).toLong())
                x.age.snapTo((LASTS - GOES).toFloat())
                x.age.animateTo(LASTS.toFloat(), tween(GOES, easing = LinearEasing))
            } finally {
                traces.remove(x)
            }
        }
    }

    /** The words come as the light arrives, and go with the trace. */
    private suspend fun say(from: End, to: End, lands: Int, colors: (ProjectTab) -> Color) {
        // Two leads of one project are told apart by their titles; one end says it, or both rows would say the same.
        val near = from.project.key == to.project.key
        fun word(end: End, out: Boolean) = LeadWord(if (near) end.lead.row.title else end.project.name, colors(end.project), out)
        val said = listOfNotNull(if (near) null else from.agent to word(to, true), to.agent to word(from, false))
        try {
            delay(lands.toLong())
            words.putAll(said)
            delay((LASTS - lands).toLong())
        } finally {
            said.forEach { (id, w) -> if (words[id] === w) words.remove(id) }
        }
    }

    /** Where an end is drawn: a lead's row on the open page, else its project's tab; [cut] is which way it is scrolled off, and it is then on that edge. */
    private class Spot(val at: Offset, val row: Boolean, val cut: Offset)
    private class Way(val points: List<Offset>, val cuts: Pair<Offset, Offset>) {
        val length get() = points.zipWithNext { p, q -> (q - p).getDistance() }.sum()
    }

    private fun Density.spot(end: End, model: HomeModel, page: String): Spot? {
        val tab = model.tabs.tabs.firstOrNull { it.key == page }
        val leads = if (page == LEADS) model.tabs.leads.map { it.second } else tab?.let { (it.sections + it.below).flatMap { s -> s.leads } }.orEmpty()
        val mine = leads.indexOfFirst { it.key == end.lead.key }
        if (mine >= 0) lists[page]?.let { return row(end, leads, mine, it, page) }
        val at = model.tabs.tabs.firstOrNull { t -> t.leads.any { it.key == end.lead.key } }?.let { tabs[it.key] } ?: return null
        val x = (at.first + at.last) / 2f - tabScroll.value
        val edge = TAB_END.toPx()
        return Spot(Offset(x.coerceIn(edge, area.width - edge), tabsHeight - edge), false, Offset(if (x < 0) -1f else if (x > area.width) 1f else 0f, 0f))
    }

    private fun Density.row(end: End, leads: List<LeadItem>, mine: Int, list: LazyListState, page: String): Spot? {
        val info = list.layoutInfo
        val (low, high) = tabsHeight + 4.dp.toPx() to area.height - 8.dp.toPx()
        val x = (area.width - ReadingWidth.toPx()).coerceAtLeast(0f) / 2 + (if (page == LEADS) ROW_DISC else CARD_DISC).toPx()
        val key = if (page == LEADS) end.lead.key else "l:${end.lead.key}"
        fun top(i: LazyListItemInfo) = tabsHeight + (i.offset - info.viewportStartOffset).toFloat()
        val y = info.visibleItemsInfo.firstOrNull { it.key == key }?.let { top(it) + it.size / 2f + if (page == LEADS) 0f else 2.dp.toPx() }
        if (y != null && y in low..high) return Spot(Offset(x, y), true, Offset.Zero)
        // Scrolled away: over the top when a lead that comes later, or one of its own agents, is on screen, or only what
        // comes after the leads.
        val seen = info.visibleItemsInfo.maxOfOrNull { i -> leads.indexOfFirst { (i.key as? String)?.contains(it.key) == true } } ?: return null
        val above = if (y != null) y < low else if (seen < 0) list.firstVisibleItemIndex > 0 else mine <= seen
        return Spot(Offset(x, if (above) low else high), true, Offset(0f, if (above) -1f else 1f))
    }

    private fun Density.way(from: End, to: End, model: HomeModel, page: String): Way? {
        val a = spot(from, model, page) ?: return null
        val b = spot(to, model, page) ?: return null
        // On one tab, or both past the same edge: there is nothing between them to see.
        if (a.at == b.at || a.row == b.row && a.cut != Offset.Zero && a.cut == b.cut) return null
        val seam = tabsHeight - SEAM.toPx()
        val left = (area.width - ReadingWidth.toPx()).coerceAtLeast(0f) / 2 + GUTTER.toPx()
        fun out(s: Spot): List<Offset> = buildList {
            if (s.cut == Offset.Zero) add(s.at)
            if (s.row) { add(Offset(left, s.at.y)); if (!(a.row && b.row)) add(Offset(left, seam)) } else add(Offset(s.at.x, seam))
        }
        val points = out(a) + out(b).reversed()
        return Way(points.filterIndexed { i, p -> i == 0 || p != points[i - 1] }, a.cut to b.cut)
    }

    /** The sender's colour going over into the receiver's, with a dot at the receiver once the light is there. */
    private fun DrawScope.drawTrace(x: Trace, way: Way, from: Color, to: Color, head: Color) {
        val age = x.age.value
        fun along(start: Float, over: Int) = ((age - start) / over).coerceIn(0f, 1f)
        val goes = 1 - along((LASTS - GOES).toFloat(), GOES)
        val line = when {
            x.still -> STILL
            x.extra -> EXTRA * along(0f, COMES)
            else -> FRESH * along(0f, COMES) + (RESTS - FRESH) * along(x.lands.toFloat(), SETTLES)
        } * goes
        val (first, last) = way.points.first() to way.points.last()
        val path = Path().apply { moveTo(first.x, first.y); way.points.drop(1).forEach { lineTo(it.x, it.y) } }
        val dash = if (x.extra) PathEffect.dashPathEffect(floatArrayOf(3.dp.toPx(), 3.dp.toPx())) else null
        drawPath(path, Brush.linearGradient(listOf(from, to), first, last), line, Stroke((if (x.extra) 1.5 else 2.0).dp.toPx(), cap = StrokeCap.Round, join = StrokeJoin.Round, pathEffect = dash))
        drawEnd(first, way.cuts.first, 2.2f, from.copy(alpha = line * .7f))
        if (age >= x.lands) drawEnd(last, way.cuts.second, 3.5f, to.copy(alpha = goes))
        if (age < x.lands) drawLight(path, age / x.lands, from, to, head)
    }

    /** An end past the edge of its list, or of the tabs, is an arrow over that edge. */
    private fun DrawScope.drawEnd(at: Offset, cut: Offset, r: Float, color: Color) {
        if (cut == Offset.Zero) return drawCircle(color, r.dp.toPx(), at)
        val wing = Offset(cut.y, cut.x) * 4.dp.toPx()
        val back = at - cut * 5.dp.toPx()
        val arrow = Path().apply { (back - wing).let { moveTo(it.x, it.y) }; lineTo(at.x, at.y); (back + wing).let { lineTo(it.x, it.y) } }
        drawPath(arrow, color, style = Stroke(2.dp.toPx(), cap = StrokeCap.Round, join = StrokeJoin.Round))
    }

    private fun DrawScope.drawLight(path: Path, gone: Float, from: Color, to: Color, head: Color) {
        val line = PathMeasure().apply { setPath(path, false) }
        val at = line.length * gone
        val start = (at - 26.dp.toPx()).coerceAtLeast(0f)
        val (here, behind) = line.getPosition(at) to line.getPosition(start)
        val tail = Path().also { line.getSegment(start, at, it, true) }
        if (here != behind) drawPath(tail, Brush.linearGradient(listOf(from.copy(alpha = 0f), from), behind, here), style = Stroke(3.dp.toPx(), cap = StrokeCap.Round))
        drawCircle(Brush.radialGradient(0.4f to to.copy(alpha = .55f), 1f to to.copy(alpha = 0f), center = here, radius = 8.dp.toPx()), 8.dp.toPx(), here)
        drawCircle(head, 3.5.dp.toPx(), here)
    }

    companion object {
        /** The Leads tab, among the pages' keys. */
        const val LEADS = "leads"
    }
}

/** What the lights know of the page in use, for the rows' words. */
val LocalLeadLights = staticCompositionLocalOf<LeadLightsState?> { null }

/** Draws the lights over the tabs and the pages. It hears the hosts only while the app is in front. */
@Composable
fun LeadLights(state: LeadLightsState, model: HomeModel, runtimes: Map<String, HostRuntime>, daemons: Map<String, String?>, folds: Any, pager: PagerState, modifier: Modifier = Modifier) {
    val tones = LocalMeshTheme.current.tones
    val colors = { p: ProjectTab -> tones[p.colour % tones.size].color }
    val reduced = LocalReducedMotion.current
    val head = rail.drawn
    fun page(m: HomeModel) = if (pager.currentPage == 0) LeadLightsState.LEADS else m.tabs.tabs.getOrNull(pager.currentPage - 1)?.key.orEmpty()
    val now by rememberUpdatedState(model)
    val look by rememberUpdatedState(colors)
    val density = LocalDensity.current
    val owner = LocalLifecycleOwner.current
    LaunchedEffect(runtimes, daemons, reduced, density) {
        owner.lifecycle.repeatOnLifecycle(Lifecycle.State.RESUMED) {
            coroutineScope {
                runtimes.forEach { (id, r) -> launch { r.sent.collect { m -> state.hear(m, id, daemons, now, page(now), look, reduced, pager.isScrollInProgress, density, this@coroutineScope) } } }
            }
        }
    }
    // What the user moves ends the lights: they would lie beside what they run between. The tabs also move by themselves (a
    // tab that asks comes into view, a host changes their order), and the lines go along.
    LaunchedEffect(folds) { state.clear() }
    LaunchedEffect(state) {
        snapshotFlow { listOf(pager.isScrollInProgress, state.area, state.lists[page(now)]?.isScrollInProgress) }.drop(1).collect { state.clear() }
    }
    LaunchedEffect(state) { state.tabScroll.interactionSource.interactions.collect { if (it is DragInteraction.Start) state.clear() } }
    Canvas(modifier.onSizeChanged { state.area = it.toSize() }.graphicsLayer { clip = true }) { with(state) { draw(now, { page(now) }, colors, head) } }
}

/** The word in a lead's row: with whom it just wrote. */
@Composable
fun LeadSaid(agent: String, modifier: Modifier = Modifier) {
    val said = LocalLeadLights.current?.words?.get(agent) ?: return
    val reduced = LocalReducedMotion.current
    val comes = remember(said) { Animatable(if (reduced) 1f else 0f) }
    LaunchedEffect(said) { comes.animateTo(1f, tween(180)) }
    val words = if (said.out) t("Wrote to {name}", "name" to said.with) else t("Heard from {name}", "name" to said.with)
    Row(
        modifier.graphicsLayer { alpha = comes.value }.background(rail.soft, CircleShape).padding(horizontal = 7.dp, vertical = 1.dp).clearAndSetSemantics { contentDescription = words },
        horizontalArrangement = Arrangement.spacedBy(4.dp), verticalAlignment = Alignment.CenterVertically,
    ) {
        Box(Modifier.size(6.dp).background(said.color, CircleShape))
        Text("${if (said.out) "→" else "←"} ${said.with}", Modifier.widthIn(max = 130.dp), style = MaterialTheme.typography.labelSmall.copy(fontSize = 11.sp, lineHeight = 14.sp), fontWeight = FontWeight.SemiBold, maxLines = 1, overflow = TextOverflow.Ellipsis)
    }
}
