package dev.agentmesh.android.ui

import androidx.compose.ui.draw.drawBehind
import androidx.compose.ui.draw.clip
import androidx.compose.animation.core.LinearEasing
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.tween
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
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
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.State
import androidx.compose.runtime.remember
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.drawWithCache
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.Path
import androidx.compose.ui.graphics.StrokeCap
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
import dev.agentmesh.android.derive.PROJECT_ICONS
import dev.agentmesh.android.derive.leadIcon
import dev.agentmesh.android.theme.Tone
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentPhase
import dev.agentmesh.gen.agentmesh.v1.AgentRole
import dev.agentmesh.gen.agentmesh.v1.AgentState

private val ProjectIcons = listOf(
    Lucide.Waypoints, Lucide.Clapperboard, Lucide.ShoppingBag, Lucide.MapPinned, Lucide.Sprout, Lucide.Briefcase, Lucide.Flame, Lucide.Truck,
    Lucide.SquareKanban, Lucide.MessageSquare, Lucide.Shield, Lucide.Leaf, Lucide.Footprints, Lucide.Archive, Lucide.FlaskConical, Lucide.Feather,
)
private val LeadIcons = listOf(
    Lucide.AppWindow, Lucide.Rocket, Lucide.Scissors, Lucide.Search, Lucide.Laptop, Lucide.Smartphone, Lucide.Bug, Lucide.Sparkles, Lucide.Compass, Lucide.Puzzle,
)

fun projectIcon(place: Int): ImageVector = ProjectIcons[place % PROJECT_ICONS]
fun leadIconOf(runId: String): ImageVector = LeadIcons[leadIcon(runId)]

/** What an agent that is not a lead is, as its disc's icon (the desktop's `role_icon`). */
fun roleIcon(a: Agent): ImageVector = when {
    a.role == AgentRole.AGENT_ROLE_RESEARCHER -> Lucide.Search
    a.role == AgentRole.AGENT_ROLE_REVIEWER -> Lucide.ScanEye
    a.role == AgentRole.AGENT_ROLE_ASKER -> Lucide.MessageCircleQuestionMark
    a.role == AgentRole.AGENT_ROLE_ROOT -> Lucide.Terminal
    a.phase == AgentPhase.AGENT_PHASE_PLANNING -> Lucide.ListChecks
    else -> Lucide.Hammer
}

val rail @Composable get() = LocalMeshTheme.current.rail

/** The colour of a project's place in the theme in use. */
@Composable
fun toneOf(colour: Int): Tone = LocalMeshTheme.current.tones.let { it[colour % it.size] }

/** The project's colour of the screen in use: a chat's answers, its sends and its agents' icons are drawn in it. */
val LocalTone = androidx.compose.runtime.compositionLocalOf { Tone(Color.White, Color.Black) }

/** The turn of every working ring, one clock for the whole window: read in the draw phase only, so a turning ring recomposes nothing. */
private val LocalTurn = staticCompositionLocalOf<State<Float>> { mutableFloatStateOf(0f) }

@Composable
fun RingClock(content: @Composable () -> Unit) {
    val turn = if (LocalReducedMotion.current) remember { mutableFloatStateOf(0f) }
    else rememberInfiniteTransition(label = "rings").animateFloat(0f, 360f, infiniteRepeatable(tween(1600, easing = LinearEasing)), label = "turn")
    CompositionLocalProvider(LocalTurn provides turn, content = content)
}

/** A third of a circle that turns while something works; it stands still under reduced motion. */
@Composable
fun WorkingRing(size: Dp, modifier: Modifier = Modifier, color: Color = rail.drawn) {
    val turn = LocalTurn.current
    Box(
        modifier.requiredSize(size).drawWithCache {
            val stroke = Stroke(this.size.minDimension * 0.045f, cap = StrokeCap.Round)
            val inset = stroke.width / 2
            val box = Size(this.size.width - stroke.width, this.size.height - stroke.width)
            onDrawBehind { rotate(turn.value) { drawArc(color, 0f, 106f, false, Offset(inset, inset), box, style = stroke) } }
        },
    )
}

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

/** The small mark at a disc's lower right. */
enum class Badge(val words: String) { None(""), Need("Needs you"), Idle("Idle"), Stopped("Failed"), Limit("At a limit"), Done("Done") }

fun badgeOf(a: Agent, asks: Boolean, busy: Boolean): Badge = when {
    asks -> Badge.Need
    a.state == AgentState.AGENT_STATE_LIMITED -> Badge.Limit
    a.state == AgentState.AGENT_STATE_ERROR || a.state == AgentState.AGENT_STATE_EXITED && dev.agentmesh.android.derive.exitKind(a) == dev.agentmesh.android.derive.ExitKind.Failed -> Badge.Stopped
    a.state == AgentState.AGENT_STATE_EXITED || a.state == AgentState.AGENT_STATE_RETIRED -> Badge.Done
    a.state == AgentState.AGENT_STATE_IDLE && !busy -> Badge.Idle
    else -> Badge.None
}

@Composable
private fun BadgeMark(badge: Badge, modifier: Modifier = Modifier) {
    if (badge == Badge.None) return
    val r = rail
    val states = stateColors
    val (ground, icon) = when (badge) {
        Badge.Need -> r.need to null
        Badge.Idle -> r.drawn to Lucide.Moon
        Badge.Done -> states.done to Lucide.Check
        Badge.Limit -> r.need to Lucide.Hourglass
        else -> states.failed to Lucide.X
    }
    val on = if (badge == Badge.Need || badge == Badge.Limit) r.onNeed else MaterialTheme.colorScheme.background
    Box(modifier.requiredSize(18.dp).background(ground, CircleShape), contentAlignment = Alignment.Center) {
        if (icon != null) Icon(icon, null, Modifier.size(12.dp), tint = on) else BadgeText("!", on)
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
    val words = if (n == 1) "1 question for you" else "$n questions for you"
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
 * An agent's disc: a lead's in its project's colour with a crown, any other agent's quiet with the icon of what it does. A
 * ring turns round it while it works, and a badge says what else there is to say; [description] says all of it in words.
 */
@Composable
fun AgentAvatar(
    icon: ImageVector, tone: Tone, lead: Boolean, modifier: Modifier = Modifier, size: Dp = 50.dp, working: Boolean = false, badge: Badge = Badge.None,
    crown: Boolean = lead, description: String? = null, /** The colours of the repos a super project's lead works in: its disc is cut in as many parts. */ parts: List<Color> = emptyList(),
) {
    val r = rail
    Box(modifier.size(size).then(if (description != null) Modifier.semantics { contentDescription = description } else Modifier), contentAlignment = Alignment.Center) {
        Box(Modifier.size(size).then(if (parts.size > 1) Modifier.clip(CircleShape).cut(parts) else Modifier.background(if (lead) tone.color else r.agent, CircleShape)), contentAlignment = Alignment.Center) {
            Icon(icon, null, Modifier.size(size * 0.44f), tint = if (lead) r.ink else tone.color)
        }
        if (working) WorkingRing(size + 8.dp)
        if (crown) Crown(Modifier.align(Alignment.TopStart).offset((-7).dp, (-9).dp))
        BadgeMark(badge, Modifier.align(Alignment.BottomEnd).offset(4.dp, 3.dp))
    }
}
