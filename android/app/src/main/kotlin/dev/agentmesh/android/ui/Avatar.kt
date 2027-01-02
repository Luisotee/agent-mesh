package dev.agentmesh.android.ui

import androidx.compose.ui.draw.drawBehind
import androidx.compose.ui.draw.clip
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.requiredSize
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.sizeIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.key
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.drawWithCache
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.Path
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.StrokeJoin
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.graphics.drawscope.rotate
import androidx.compose.ui.graphics.drawscope.scale
import androidx.compose.ui.graphics.drawscope.translate
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.graphics.vector.PathParser
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.derive.Act
import dev.agentmesh.android.derive.ActKind
import dev.agentmesh.android.derive.LeadMark
import dev.agentmesh.android.derive.PROJECT_ICONS
import dev.agentmesh.android.derive.STEPS
import dev.agentmesh.android.derive.isLead
import dev.agentmesh.android.derive.leadIcon
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tn
import dev.agentmesh.android.lang.tr
import dev.agentmesh.android.theme.Tone
import dev.agentmesh.android.derive.GENERAL_ICON
import dev.agentmesh.gen.agentmesh.v1.Agent

private val ProjectIcons = listOf(
    Lucide.Waypoints, Lucide.Clapperboard, Lucide.ShoppingBag, Lucide.MapPinned, Lucide.Sprout, Lucide.Briefcase, Lucide.Flame, Lucide.Truck,
    Lucide.SquareKanban, Lucide.MessageSquare, Lucide.Shield, Lucide.Leaf, Lucide.Footprints, Lucide.Archive, Lucide.FlaskConical, Lucide.Feather,
)
private val LeadIcons = listOf(
    Lucide.AppWindow, Lucide.Rocket, Lucide.Scissors, Lucide.Search, Lucide.Laptop, Lucide.Smartphone, Lucide.Bug, Lucide.Sparkles, Lucide.Compass, Lucide.Puzzle,
)

fun projectIcon(place: Int): ImageVector = if (place == GENERAL_ICON) Lucide.Waypoints else ProjectIcons[place % PROJECT_ICONS]
fun leadIconOf(runId: String): ImageVector = LeadIcons[leadIcon(runId)]

val rail @Composable get() = LocalMeshTheme.current.rail

/** The colour of a project's place in the theme in use. */
@Composable
fun toneOf(colour: Int): Tone = LocalMeshTheme.current.tones.let { it[colour % it.size] }

/** The project's colour of the screen in use: a chat's answers, its sends and its agents' icons are drawn in it. */
val LocalTone = androidx.compose.runtime.compositionLocalOf { Tone(Color.White, Color.Black) }

private val CROWN: Path by lazy { PathParser().parsePathString("M2 17V3L8 9L12 1L16 9L22 3V17z").toPath() }

/** What marks a lead: a small crown at the disc's upper left. */
@Composable
private fun Crown(modifier: Modifier = Modifier) {
    val color = rail.drawn
    Box(modifier.requiredSize(20.dp, 16.dp).drawWithCache {
        val k = size.width / 24f
        onDrawBehind { rotate(-22f) { translate(top = 0f) { scale(k, k, Offset.Zero) { drawPath(CROWN, color) } } } }
    })
}

/** What a lead's disc says at its lower right besides the lead's own picture: "!" when it asks, else why it does not work. */
@Composable
private fun LeadBadge(act: Act, modifier: Modifier = Modifier) {
    if (act.kind == ActKind.Work) return
    val r = rail
    val ground = when (act) { Act.Need -> r.need; Act.Idle -> r.drawn; Act.Failed -> stateColors.failed; else -> MaterialTheme.colorScheme.onSurfaceVariant }
    Box(modifier.requiredSize(18.dp).background(ground, CircleShape), contentAlignment = Alignment.Center) {
        if (act == Act.Need) BadgeText("!", r.onNeed) else Icon(actIcon(act), null, Modifier.size(12.dp), tint = MaterialTheme.colorScheme.background)
    }
}

/** A digit or a mark in a badge: sized in dp, so a large font scale does not push it out of its circle. */
@Composable
private fun BadgeText(text: String, color: Color) {
    val size = with(androidx.compose.ui.platform.LocalDensity.current) { 13.dp.toSp() }
    Text(text, color = color, fontSize = size, lineHeight = size, fontWeight = FontWeight.ExtraBold, maxLines = 1)
}

/** The number of questions that wait for the user. */
@Composable
fun NeedCount(n: Int, modifier: Modifier = Modifier) {
    if (n <= 0) return
    val words = tn("{n} question for you", "{n} questions for you", n)
    Box(
        modifier.sizeIn(minWidth = 22.dp, minHeight = 22.dp).background(rail.need, CircleShape).padding(horizontal = 6.dp).semantics { contentDescription = words },
        contentAlignment = Alignment.Center,
    ) { BadgeText(if (n > 99) "99+" else "$n", rail.onNeed) }
}

/** Equal slices of [colors], the first at the left. */
private fun Modifier.cut(colors: List<Color>): Modifier = drawBehind {
    val sweep = 360f / colors.size
    colors.forEachIndexed { i, c -> drawArc(c, 90f + i * sweep, sweep, useCenter = true) }
}

/**
 * An agent's disc. It is lit in its project's colour while the agent works, yellow when it asks, only drawn round while it
 * rests. A lead ([lead]: its own picture) wears a crown and says what it does in a badge; any other agent's picture is what
 * it does, and acts once when that changes. [step] draws how far a worker's task has got as a still ring of four parts.
 */
@Composable
fun AgentAvatar(
    act: Act, tone: Tone, modifier: Modifier = Modifier, size: Dp = 50.dp, lead: ImageVector? = null, crown: Boolean = lead != null, step: Int? = null,
    /** The colours of the repos a super project's lead works in: its disc is cut in as many parts. */ parts: List<Color> = emptyList(),
) {
    val r = rail
    val quiet = MaterialTheme.colorScheme.onSurfaceVariant
    val lit = act.kind == ActKind.Work || lead != null && act.kind == ActKind.Need
    val asks = act.kind == ActKind.Need && lead == null
    val run = rememberAct(act)
    val ground = if (lit) tone.color else if (asks) r.need else if (act.kind == ActKind.Over) r.soft else Color.Transparent
    val ink = if (lit) r.ink else if (asks) r.onNeed else if (act == Act.Failed && lead == null) stateColors.failed else if (lead != null && act.kind == ActKind.Rest) tone.color else quiet
    Box(modifier.size(size).then(if (step != null) Modifier.steps(step, act, tone) else Modifier), contentAlignment = Alignment.Center) {
        Box(
            Modifier.size(size).graphicsLayer { arrival(run.value, .8f, 280).let { scaleX = it; scaleY = it } }.then(
                if (lit && parts.size > 1) Modifier.clip(CircleShape).cut(parts) else if (act.kind == ActKind.Rest) Modifier.border(1.5.dp, tone.color.copy(alpha = .55f), CircleShape) else Modifier.background(ground, CircleShape),
            ),
        )
        Box(Modifier.graphicsLayer { arrival(run.value, .6f, 240).let { scaleX = it; scaleY = it } }) {
            if (lead != null) Icon(lead, null, Modifier.size(size * 0.46f), tint = ink) else ActIcon(act, size * 0.5f, ink, run)
        }
        if (crown) Crown(Modifier.align(Alignment.TopStart).offset((-7).dp, (-9).dp))
        if (lead != null) LeadBadge(act, Modifier.align(Alignment.BottomEnd).offset(4.dp, 3.dp))
    }
}

/** An agent of a run as every screen draws it: a lead by its own picture, any other by what it does. */
@Composable
fun AgentAvatar(a: Agent, act: Act, tone: Tone, size: Dp, modifier: Modifier = Modifier, crown: Boolean = true) {
    val lead = isLead(a)
    AgentAvatar(act, tone, modifier, size, lead = if (lead) leadIconOf(a.runId) else null, crown = lead && crown)
}

/** Plan, build, review, checks round a worker's disc: what is behind it in the project's colour, where it is now, and what is to come. */
@Composable
private fun Modifier.steps(step: Int, act: Act, tone: Tone): Modifier {
    val r = rail
    val now = if (act.kind == ActKind.Need) r.need else if (act.kind == ActKind.Work) r.drawn else MaterialTheme.colorScheme.onSurfaceVariant
    val to = r.track
    return drawWithCache {
        val stroke = Stroke(2.dp.toPx(), cap = StrokeCap.Round)
        val out = 3.dp.toPx()
        val box = Size(size.width + 2 * out, size.height + 2 * out)
        onDrawBehind { for (i in STEPS.indices) drawArc(if (i < step) tone.color else if (i == step) now else to, 90f * i - 90f + 8f, 74f, false, Offset(-out, -out), box, style = stroke) }
    }.semantics { contentDescription = if (step < STEPS.size) t("Step {step} of {total}: {name}", "step" to (step + 1), "total" to STEPS.size, "name" to tr(STEPS[step])) else t("Every step done") }
}

/** What stands for work in a lead's badge, and how far it turns, once, when the lead goes to work (two teeth of the gear): the one place to change it. */
private val WORKING_MARK get() = Lucide.Gear
private const val WORKING_TURN = 90f

/** A project's leads under its tile, one badge each; more than three are the three most pressing and how many more there are. */
@Composable
fun LeadMarks(marks: List<Pair<String, LeadMark>>, tone: Color, modifier: Modifier = Modifier) {
    Row(modifier.heightIn(min = 20.dp), Arrangement.spacedBy(3.dp), Alignment.CenterVertically) {
        marks.take(3).forEach { (lead, m) -> key(lead) { LeadMarkBadge(m, tone) } }
        if (marks.size > 3) Box(Modifier.heightIn(min = 20.dp).widthIn(min = 20.dp).background(rail.soft, CircleShape).padding(horizontal = 4.dp), Alignment.Center) { BadgeText("+${marks.size - 3}", MaterialTheme.colorScheme.onSurface) }
    }
}

@Composable
private fun LeadMarkBadge(m: LeadMark, tone: Color) {
    val r = rail
    val run = rememberAct(m)
    val disc = Modifier.graphicsLayer { arrival(run.value, .8f, 280).let { scaleX = it; scaleY = it } }
    val glyph = Modifier.graphicsLayer { arrival(run.value, .6f, 240).let { scaleX = it; scaleY = it } }
    val (failed, on) = stateColors.failed to MaterialTheme.colorScheme.background
    // A shape of its own as well as a colour and a sign.
    if (m == LeadMark.Failed) return Box(Modifier.size(20.dp).then(glyph).drawWithCache {
        val k = size.width / 24f
        val body = PathParser().parsePathString("M12 3.5L22 20.5H2z").toPath()
        onDrawBehind {
            scale(k, k, Offset.Zero) {
                drawPath(body, failed); drawPath(body, failed, style = Stroke(4f, join = StrokeJoin.Round))
                drawLine(on, Offset(12f, 8.5f), Offset(12f, 14f), 3.2f, StrokeCap.Round); drawCircle(on, 1.9f, Offset(12f, 18.6f))
            }
        }
    })
    val (ground, ink) = when (m) {
        LeadMark.Need -> r.need to r.onNeed
        LeadMark.Held, LeadMark.Waiting -> MaterialTheme.colorScheme.onSurfaceVariant to on
        LeadMark.Idle -> r.drawn to on
        else -> tone to r.ink
    }
    Box(Modifier.size(20.dp), contentAlignment = Alignment.Center) {
        Box(Modifier.size(20.dp).then(disc).background(ground, CircleShape))
        Icon(when (m) { LeadMark.Need -> Lucide.MessageCircleQuestionMark; LeadMark.Held -> Lucide.Hourglass; LeadMark.Idle -> Lucide.Moon; LeadMark.Waiting -> Lucide.Clock; else -> WORKING_MARK }, null, Modifier.size(14.dp).then(if (m == LeadMark.Working) Modifier.graphicsLayer { rotationZ = arrival(run.value, 0f, 900) * WORKING_TURN } else glyph), tint = ink)
    }
}
