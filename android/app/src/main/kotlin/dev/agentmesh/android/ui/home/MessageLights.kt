package dev.agentmesh.android.ui.home

import androidx.compose.animation.core.Animatable
import androidx.compose.animation.core.CubicBezierEasing
import androidx.compose.animation.core.tween
import androidx.compose.foundation.lazy.LazyListItemInfo
import androidx.compose.foundation.lazy.LazyListState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clipToBounds
import androidx.compose.ui.draw.drawWithContent
import androidx.compose.ui.graphics.Path
import androidx.compose.ui.graphics.PathMeasure
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.drawscope.DrawScope
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import dev.agentmesh.android.derive.LeadItem
import dev.agentmesh.android.ui.LocalReducedMotion
import dev.agentmesh.android.ui.rail
import dev.agentmesh.gen.agentmesh.v1.Message
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.launch
import kotlin.math.abs
import kotlin.math.min

/** Where the line of the tree runs down a page, and where its bend to an agent's disc ends; an agent of an agent's is [DEEPER] further in. */
val TRUNK = 42.dp
val ARM = 21.dp
val DEEPER = 24.dp
private val EDGE = 12.dp

/** How many messages run at once on a page. Any more run no light: the agents' chats have them all. */
private const val LIGHTS = 3

/** A message on its way: the lead it is under, and who sent it to whom (null is the lead itself). */
private class Light(val lead: String, val from: String?, val to: String?) { val run = Animatable(0f) }

/**
 * A light that runs once along the tree's lines for each message between a lead and its agents, from who sent it to who
 * gets it. It is drawn over the list, so nothing under it recomposes or draws again but while one runs; none runs under
 * reduced motion, and a way that has one already gets no second.
 */
@Composable
fun Modifier.messageLights(sent: Flow<Message>, leads: List<LeadItem>, list: LazyListState): Modifier {
    if (LocalReducedMotion.current) return this
    val now by rememberUpdatedState(leads)
    val lights = remember { mutableStateListOf<Light>() }
    val owner = LocalLifecycleOwner.current
    LaunchedEffect(sent) {
        sent.collect { m ->
            if (!owner.lifecycle.currentState.isAtLeast(Lifecycle.State.RESUMED) || lights.size >= LIGHTS) return@collect
            fun LeadItem.has(id: String) = id == row.leader?.id || agents.any { it.agent.id == id }
            val l = now.firstOrNull { it.has(m.from.id) && it.has(m.toId) } ?: return@collect
            fun end(id: String) = if (id == l.row.leader?.id) null else id
            val light = Light(l.key, end(m.from.id), end(m.toId))
            if (light.from == light.to || lights.any { it.lead == light.lead && it.from == light.from && it.to == light.to }) return@collect
            lights.add(light)
            launch { try { light.run.animateTo(1f, tween(1100, easing = CubicBezierEasing(.45f, .05f, .55f, .95f))) } finally { lights.remove(light) } }
        }
    }
    val color = rail.drawn
    return this.clipToBounds().drawWithContent {
        drawContent()
        for (light in lights) {
            val way = now.firstOrNull { it.key == light.lead }?.let { way(light, it, list) } ?: continue
            val line = PathMeasure().apply { setPath(way, false) }
            val tail = 30.dp.toPx()
            val head = light.run.value * (line.length + tail)
            val trace = Path()
            line.getSegment((head - tail).coerceAtLeast(0f), min(head, line.length), trace, true)
            drawPath(trace, color.copy(alpha = .6f), style = Stroke(3.dp.toPx(), cap = StrokeCap.Round))
            if (head <= line.length) drawCircle(color, 4.dp.toPx(), line.getPosition(head))
        }
    }
}

/** The way of a light along the lines as they are on screen now; an end that is scrolled away is just past the edge it went over. */
private fun DrawScope.way(light: Light, l: LeadItem, list: LazyListState): Path? {
    val info = list.layoutInfo
    val seen = HashMap<Any, LazyListItemInfo>()
    info.visibleItemsInfo.associateByTo(seen) { it.key }
    val rows = l.agents.map { seen["a:${l.key}:${it.agent.id}"] }
    val card = seen["l:${l.key}"]
    val first = rows.indexOfFirst { it != null }
    if (card == null && first < 0) return null
    fun top(i: LazyListItemInfo) = (i.offset - info.viewportStartOffset).toFloat()
    val past = 40.dp.toPx()
    fun mid(k: Int): Float = rows[k]?.let { top(it) + it.size / 2f } ?: if (first < 0 || k > first) size.height + past else -past
    val x = (EDGE + TRUNK).toPx()
    val bend = 12.dp.toPx()
    val ends = listOf(light.from, light.to).map { id -> if (id == null) null else l.agents.indexOfFirst { it.agent.id == id }.also { if (it < 0) return null } }
    val start = card?.let { top(it) + it.size } ?: -past
    fun arm(k: Int) = x + (ARM + DEEPER * l.agents[k].depth.coerceAtMost(3)).toPx()
    val (from, to) = ends
    return Path().apply {
        val y = from?.let(::mid) ?: start
        val end = to?.let(::mid) ?: start
        if (abs(end - y) < 1f) return null
        val down = if (end > y) 1 else -1
        if (from == null) moveTo(x, y) else { moveTo(arm(from), y); lineTo(x + bend, y); quadraticTo(x, y, x, y + bend * down) }
        if (to == null) lineTo(x, end) else { lineTo(x, end - bend * down); quadraticTo(x, end, x + bend, end); lineTo(arm(to), end) }
    }
}
