package dev.agentmesh.android.ui

import androidx.compose.animation.core.LinearEasing
import androidx.compose.animation.core.RepeatMode
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.tween
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.layout.size
import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.Path
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.drawscope.DrawScope
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.graphics.drawscope.rotate
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.derive.ExitKind
import dev.agentmesh.android.derive.exitKind
import dev.agentmesh.gen.agentmesh.v1.AgentState

/** The shape that stands for a state, so colour is never the only difference. */
enum class StateShape { Spinner, Triangle, Check, Cross, Dashed, Dot, Pause, Moon, Hourglass, Gauge, Stop }

fun shapeOf(state: AgentState): StateShape = when (state) {
    AgentState.AGENT_STATE_WORKING -> StateShape.Spinner
    AgentState.AGENT_STATE_NEEDS_INPUT -> StateShape.Triangle
    AgentState.AGENT_STATE_IDLE -> StateShape.Pause
    AgentState.AGENT_STATE_EXITED -> StateShape.Check
    AgentState.AGENT_STATE_UNKNOWN -> StateShape.Dashed
    AgentState.AGENT_STATE_RETIRED -> StateShape.Moon
    AgentState.AGENT_STATE_LIMITED -> StateShape.Gauge
    AgentState.AGENT_STATE_ERROR -> StateShape.Cross
    else -> StateShape.Dot
}

/** The shape of an agent's state: a lead that is idle while [workers] of its run work is not paused, it waits on them (an hourglass). */
fun shapeOf(state: AgentState, workers: Int): StateShape =
    if (state == AgentState.AGENT_STATE_IDLE && workers > 0) StateShape.Hourglass else shapeOf(state)

fun colorOf(state: AgentState, exitCode: Int, detail: String, c: dev.agentmesh.android.theme.StateColors): Color = when (state) {
    AgentState.AGENT_STATE_WORKING -> c.working
    AgentState.AGENT_STATE_NEEDS_INPUT, AgentState.AGENT_STATE_LIMITED -> c.needs
    AgentState.AGENT_STATE_ERROR -> c.failed
    AgentState.AGENT_STATE_IDLE -> c.idle
    AgentState.AGENT_STATE_EXITED -> when (exitKind(detail, exitCode)) {
        ExitKind.Finished -> c.done
        ExitKind.Stopped -> c.idle
        ExitKind.Failed -> c.failed
    }
    AgentState.AGENT_STATE_UNKNOWN, AgentState.AGENT_STATE_RETIRED -> c.unknown
    else -> c.idle
}

/**
 * An agent's state as an icon: working spins, needs-you is a triangle, idle a pause, finished a check (a cross when
 * it failed), unknown a dashed ring, retired a moon, an idle lead whose [workers] work an hourglass, starting a dot. The shapes differ, and stay static under reduced motion.
 */
@Composable
fun StateIcon(state: AgentState, exitCode: Int, detail: String, description: String, size: Dp = 20.dp, modifier: Modifier = Modifier, workers: Int = 0) {
    val colors = stateColors
    var shape = shapeOf(state, workers)
    val color = if (shape == StateShape.Hourglass) colors.working else colorOf(state, exitCode, detail, colors)
    // The check means finished: an agent that failed or was stopped wears its own shape.
    if (shape == StateShape.Check) shape = when (exitKind(detail, exitCode)) {
        ExitKind.Finished -> StateShape.Check
        ExitKind.Stopped -> StateShape.Stop
        ExitKind.Failed -> StateShape.Cross
    }
    val still = LocalReducedMotion.current
    val angle = if (shape == StateShape.Spinner && !still) {
        rememberInfiniteTransition(label = "spin").animateFloat(0f, 360f, infiniteRepeatable(tween(1200, easing = LinearEasing), RepeatMode.Restart), label = "angle").value
    } else 0f
    // A state that needs the user glows: a soft halo in the theme's glow colour, which breathes unless motion is reduced.
    val glow = if (shape == StateShape.Triangle) stateGlow(still) else null
    val glowColor = LocalMeshTheme.current.glow
    Canvas(modifier.size(size).semantics { contentDescription = description }) {
        // The alpha is read here, in the draw phase: the breathing redraws the icon and never recomposes it.
        if (glow != null) drawCircle(glowColor.copy(alpha = glow.value), radius = this.size.minDimension * 0.5f)
        drawShape(shape, color, angle)
    }
}

private fun DrawScope.drawShape(shape: StateShape, color: Color, angle: Float) {
    val w = size.minDimension
    val stroke = Stroke(width = w * 0.12f, cap = StrokeCap.Round)
    val inset = w * 0.1f
    val box = Size(w - 2 * inset, w - 2 * inset)
    when (shape) {
        StateShape.Spinner -> rotate(angle) {
            drawArc(color.copy(alpha = 0.25f), 0f, 360f, false, Offset(inset, inset), box, style = stroke)
            drawArc(color, 0f, 100f, false, Offset(inset, inset), box, style = stroke)
        }
        StateShape.Pause -> {
            drawCircle(color, radius = box.width / 2, style = stroke)
            drawLine(color, Offset(w * 0.4f, w * 0.33f), Offset(w * 0.4f, w * 0.67f), strokeWidth = w * 0.1f, cap = StrokeCap.Round)
            drawLine(color, Offset(w * 0.6f, w * 0.33f), Offset(w * 0.6f, w * 0.67f), strokeWidth = w * 0.1f, cap = StrokeCap.Round)
        }
        // A crescent: the disc less a disc shifted to the upper right.
        StateShape.Moon -> {
            val disc = Path().apply { addOval(androidx.compose.ui.geometry.Rect(Offset(inset, inset), box)) }
            val bite = Path().apply { addOval(androidx.compose.ui.geometry.Rect(Offset(inset + w * 0.28f, inset - w * 0.1f), box)) }
            drawPath(Path.combine(androidx.compose.ui.graphics.PathOperation.Difference, disc, bite), color)
        }
        // Two bars and the glass between them: sand still to fall.
        StateShape.Hourglass -> {
            drawLine(color, Offset(w * 0.28f, w * 0.18f), Offset(w * 0.72f, w * 0.18f), strokeWidth = w * 0.1f, cap = StrokeCap.Round)
            drawLine(color, Offset(w * 0.28f, w * 0.82f), Offset(w * 0.72f, w * 0.82f), strokeWidth = w * 0.1f, cap = StrokeCap.Round)
            val glass = Path().apply { moveTo(w * 0.32f, w * 0.18f); lineTo(w * 0.68f, w * 0.18f); lineTo(w * 0.5f, w * 0.5f); lineTo(w * 0.68f, w * 0.82f); lineTo(w * 0.32f, w * 0.82f); lineTo(w * 0.5f, w * 0.5f); close() }
            drawPath(glass, color, style = Stroke(width = w * 0.1f, cap = StrokeCap.Round))
        }
        StateShape.Dot -> drawCircle(color, radius = w * 0.22f)
        // A ring around a square, as the browser's stopped mark.
        StateShape.Stop -> {
            drawCircle(color, radius = box.width / 2, style = stroke)
            drawRect(color, Offset(w * 0.35f, w * 0.35f), Size(w * 0.3f, w * 0.3f))
        }
        StateShape.Dashed -> drawCircle(color, radius = box.width / 2, style = Stroke(width = w * 0.12f, pathEffect = androidx.compose.ui.graphics.PathEffect.dashPathEffect(floatArrayOf(w * 0.14f, w * 0.12f))))
        StateShape.Triangle -> {
            val p = Path().apply {
                moveTo(w / 2, inset); lineTo(w - inset, w - inset); lineTo(inset, w - inset); close()
            }
            drawPath(p, color)
            drawLine(Color.Black.copy(alpha = 0.7f), Offset(w / 2, w * 0.38f), Offset(w / 2, w * 0.62f), strokeWidth = w * 0.1f, cap = StrokeCap.Round)
            drawCircle(Color.Black.copy(alpha = 0.7f), radius = w * 0.055f, center = Offset(w / 2, w * 0.76f))
        }
        StateShape.Check -> {
            drawCircle(color, radius = box.width / 2, style = stroke)
            val p = Path().apply { moveTo(w * 0.3f, w * 0.52f); lineTo(w * 0.44f, w * 0.66f); lineTo(w * 0.72f, w * 0.36f) }
            drawPath(p, color, style = stroke)
        }
        // A ring filled to a bar: a quota at its end.
        StateShape.Gauge -> {
            drawCircle(color, radius = box.width / 2, style = stroke)
            drawLine(color, Offset(w * 0.3f, w * 0.5f), Offset(w * 0.7f, w * 0.5f), strokeWidth = w * 0.14f, cap = StrokeCap.Round)
        }
        StateShape.Cross -> {
            drawCircle(color, radius = box.width / 2, style = stroke)
            drawLine(color, Offset(w * 0.33f, w * 0.33f), Offset(w * 0.67f, w * 0.67f), strokeWidth = w * 0.12f, cap = StrokeCap.Round)
            drawLine(color, Offset(w * 0.67f, w * 0.33f), Offset(w * 0.33f, w * 0.67f), strokeWidth = w * 0.12f, cap = StrokeCap.Round)
        }
    }
}

/** The needs-you halo's alpha: breathing between a quiet and a clear glow, or a steady one under reduced motion. */
@Composable
private fun stateGlow(still: Boolean): androidx.compose.runtime.State<Float> {
    if (still) return androidx.compose.runtime.remember { androidx.compose.runtime.mutableFloatStateOf(0.28f) }
    return rememberInfiniteTransition(label = "glow").animateFloat(0.14f, 0.38f, infiniteRepeatable(tween(1400, easing = androidx.compose.animation.core.FastOutSlowInEasing), RepeatMode.Reverse), label = "glow-alpha")
}
