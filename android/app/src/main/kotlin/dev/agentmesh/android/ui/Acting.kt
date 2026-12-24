package dev.agentmesh.android.ui

import androidx.compose.animation.core.Animatable
import androidx.compose.animation.core.LinearEasing
import androidx.compose.animation.core.tween
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.Box
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.State
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.drawWithCache
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.Path
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.StrokeJoin
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.graphics.drawscope.withTransform
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.graphics.vector.PathParser
import androidx.compose.ui.unit.Dp
import dev.agentmesh.android.derive.Act
import kotlin.math.PI
import kotlin.math.cos
import kotlin.math.exp
import kotlin.math.min

/** The picture of what an agent does; a lead's disc has the lead's own instead (`leadIconOf`). */
fun actIcon(a: Act): ImageVector = when (a) {
    Act.Build, Act.Team -> Lucide.Hammer
    Act.Fix -> Lucide.Wrench
    Act.Review -> Lucide.ScanEye
    Act.Research -> Lucide.BookOpen
    Act.Plan -> Lucide.PencilLine
    Act.Check -> Lucide.ListChecks
    Act.Answer -> Lucide.MessageCircle
    Act.Wait -> Lucide.Clock
    Act.Quiet -> Lucide.Ellipsis
    Act.Idle -> Lucide.Moon
    Act.Need -> Lucide.MessageCircleQuestionMark
    Act.Limit -> Lucide.Hourglass
    Act.Failed -> Lucide.X
    Act.Done -> Lucide.Check
}

/** How long an icon acts, once, when what it stands for changes. */
private const val ACT_MS = 1600

/**
 * Runs from 0 to 1 once each time [what] changes while it is on screen, and rests at 1: nothing moves when a row first shows
 * or comes back into view, nor under reduced motion. Read it in the draw phase only, so the act recomposes nothing.
 */
@Composable
fun rememberAct(what: Any?): State<Float> {
    val reduced = LocalReducedMotion.current
    val run = remember { Animatable(1f) }
    var shown by remember { mutableStateOf(what) }
    LaunchedEffect(what, reduced) {
        if (reduced) { shown = what; run.snapTo(1f) }
        else if (shown != what) { shown = what; run.snapTo(0f); run.animateTo(1f, tween(ACT_MS, easing = LinearEasing)) }
    }
    return run.asState()
}

/** The scale of something that has just changed: it grows to its size in the first [ms] of an act. */
fun arrival(t: Float, from: Float, ms: Int): Float {
    val x = min(1f, t * ACT_MS / ms)
    return 1f - (1f - from) * (1f - x) * (1f - x) * (1f - x)
}

/** What a part of an icon does in an act, about the point [x], [y] of its 24 by 24: two beats and a rest, or there and back twice. */
private class Move(
    val x: Float, val y: Float, val beats: Boolean = false, /** Degrees it starts from and turns. */ val from: Float = 0f, val turn: Float = 0f,
    val wide: Float = 0f, val tall: Float = 0f, val across: Float = 0f, val fade: Float = 0f, /** It begins where the others end. */ val late: Boolean = false,
) {
    fun at(t: Float): Float = when {
        beats -> exp(-((t - .2f) / .06f).let { it * it }) + .58f * exp(-((t - .4f) / .05f).let { it * it })
        else -> ((1f - cos(4 * PI.toFloat() * t)) / 2f).let { if (late) 1f - it else it }
    }
}

private class Part(data: String, val move: Move? = null) { val path: Path by lazy { PathParser().parsePathString(data).toPath() } }

/** The icons that act, in the parts that move (Lucide's own paths). */
private val PARTS: Map<Act, List<Part>> by lazy {
    mapOf(
        Act.Build to listOf(Part("M15 12L5.627 21.373A1 1 0 0 1 2.626 18.373L12 9M18 15L22 11M21.5 11.5L19.586 9.586A2 2 0 0 1 19 8.172V7.828A2 2 0 0 0 18.414 6.414L16.757 4.757A6 6 0 0 0 12.516 3H9L10.243 4.243A6 6 0 0 1 12 8.485V10L14 12H15.172A2 2 0 0 1 16.586 12.586L18.5 14.5", Move(4f, 20f, beats = true, from = -16f, turn = 40f))),
        Act.Fix to listOf(Part(WRENCH, Move(17f, 7f, beats = true, from = 8f, turn = -42f))),
        Act.Review to listOf(
            Part("M3 7V5a2 2 0 0 1 2 -2h2M17 3h2a2 2 0 0 1 2 2v2M21 17v2a2 2 0 0 1 -2 2h-2M7 21H5a2 2 0 0 1 -2 -2v-2"),
            Part("M11 12a1 1 0 1 0 2 0a1 1 0 1 0 -2 0M18.944 12.33a1 1 0 0 0 0 -.66a7.5 7.5 0 0 0 -13.888 0a1 1 0 0 0 0 .66a7.5 7.5 0 0 0 13.888 0", Move(12f, 12f, beats = true, tall = -.88f)),
        ),
        Act.Research to listOf(
            Part("M12 21a5 5 0 0 0 -4 -2H4a2 2 0 0 1 -2 -2V5a2 2 0 0 1 2 -2h4a5 5 0 0 1 4 2M12 21a5 5 0 0 1 4 -2h4a2 2 0 0 0 2 -2V5a2 2 0 0 0 -2 -2h-4a5 5 0 0 0 -4 2", Move(12f, 12f, wide = -.72f)),
            Part("M12 5v16"),
        ),
        Act.Plan to listOf(Part("M13 21h8", Move(13f, 21f, wide = -.8f)), Part(PENCIL, Move(12f, 12f, across = -4f, turn = -5f))),
        Act.Check to listOf(Part("M13 5h8M13 12h8M13 19h8"), Part("M3 7l2 2l4 -4", Move(6f, 7f, fade = -.9f)), Part("M3 17l2 2l4 -4", Move(6f, 17f, fade = -.9f, late = true))),
        Act.Answer to listOf(Part(BUBBLE), Part("M8 12h.01M16 12h.01", Move(12f, 12f, fade = -.8f)), Part("M12 12h.01", Move(12f, 12f, fade = -.8f, late = true))),
    )
}

/** What an agent does, as its icon; [run] is where it is in its act ([rememberAct]). */
@Composable
fun ActIcon(act: Act, size: Dp, tint: Color, run: State<Float>) {
    val parts = PARTS[act] ?: return androidx.compose.material3.Icon(actIcon(act), null, Modifier.size(size), tint = tint)
    Box(
        Modifier.size(size).drawWithCache {
            val k = this.size.minDimension / 24f
            val stroke = Stroke(2f, cap = StrokeCap.Round, join = StrokeJoin.Round)
            onDrawBehind {
                val t = run.value
                withTransform({ scale(k, k, Offset.Zero) }) {
                    for (p in parts) {
                        val m = p.move
                        if (m == null || t >= 1f) { drawPath(p.path, tint, style = stroke); continue }
                        // It leaves its rest and comes back to it without a jump.
                        val ease = min(1f, min(t, 1f - t) * 12f)
                        val v = m.at(t) * ease
                        val at = Offset(m.x, m.y)
                        withTransform({ translate(m.across * v, 0f); rotate(m.from * ease + m.turn * v, at); scale(1f + m.wide * v, 1f + m.tall * v, at) }) {
                            drawPath(p.path, tint, alpha = (1f + m.fade * v).coerceIn(0f, 1f), style = stroke)
                        }
                    }
                }
            }
        },
    )
}
