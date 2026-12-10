package dev.agentmesh.android.ui

import androidx.compose.animation.core.RepeatMode
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.tween
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.State
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.derive.BackgroundHelper
import dev.agentmesh.android.derive.modelLine
import dev.agentmesh.android.derive.modelVendor
import dev.agentmesh.android.derive.ranFor
import dev.agentmesh.android.derive.roleLabel
import dev.agentmesh.android.derive.statusSentence
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.AgentWait

/** How many icons a row or the Background section draws before it says how many more there are (the desktop's `MAX_ROW`, `MAX_STRIP`). */
const val MAX_ROW_HELPERS = 4
const val MAX_BACKGROUND_HELPERS = 8

/** The dot on a helper's icon: its state by colour, the one thing the small form shows of it (the desktop's `dotClass`). */
private fun dotColor(a: Agent, c: dev.agentmesh.android.theme.StateColors): Color = when (a.state) {
    AgentState.AGENT_STATE_WORKING, AgentState.AGENT_STATE_STARTING -> c.working
    AgentState.AGENT_STATE_NEEDS_INPUT, AgentState.AGENT_STATE_LIMITED -> c.needs
    AgentState.AGENT_STATE_ERROR -> c.failed
    AgentState.AGENT_STATE_EXITED -> c.done
    AgentState.AGENT_STATE_IDLE -> c.idle
    else -> c.unknown
}

/**
 * A background agent (an asker or a reviewer) in its smallest form: its model's provider mark with a dot for its state. A tap
 * says what it is (role, model and effort), what it does in one line (its about), what it waits on or does, and how long it has
 * run, with Open to go to its chat. The row it hangs on, or the Background section, holds a few of these in place of a count.
 */
@Composable
fun HelperIcon(a: Agent, wait: AgentWait?, skewMs: Long, onOpen: () -> Unit, modifier: Modifier = Modifier) {
    var open by remember { mutableStateOf(false) }
    val state = statusSentence(a, wait, 0)
    val about = a.about.trim()
    val colors = stateColors
    // Read in the draw phase (graphicsLayer below), so the pulse redraws the dot and recomposes nothing.
    val pulse: State<Float>? = if ((a.state == AgentState.AGENT_STATE_WORKING || a.state == AgentState.AGENT_STATE_STARTING) && !LocalReducedMotion.current) {
        rememberInfiniteTransition(label = "helper-dot").animateFloat(0.45f, 1f, infiniteRepeatable(tween(900), RepeatMode.Reverse), label = "alpha")
    } else null
    Box(modifier) {
        Box(
            Modifier.size(32.dp).clip(RoundedCornerShape(8.dp)).clickable { open = true }
                .semantics { contentDescription = "${roleLabel(a.role)} ${a.name}: ${about.ifEmpty { state }}" }.testTag("helper-${a.id}"),
            contentAlignment = Alignment.Center,
        ) {
            // The model's own provider (the desktop's `modelVendor`), the observed one for an agent on the CLI's default.
            VendorIcon(vendor = modelVendor(a.kind, a.model.ifEmpty { a.observedModel }), kind = a.kind, size = 15.dp)
            Box(
                Modifier.align(Alignment.BottomEnd).padding(3.dp).size(8.dp).graphicsLayer { alpha = pulse?.value ?: 1f }
                    .background(dotColor(a, colors), CircleShape).border(1.dp, MaterialTheme.colorScheme.surface, CircleShape),
            )
        }
        DropdownMenu(open, { open = false }) {
            // The time is read when it opens: a card that is looked at for a moment needs no timer.
            val ran = remember(open) { ranFor(a, System.currentTimeMillis(), skewMs) }
            Column(Modifier.widthIn(max = 260.dp).padding(horizontal = 16.dp, vertical = 8.dp).testTag("helper-card"), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                Text("${roleLabel(a.role).replaceFirstChar { it.uppercase() }} · ${modelLine(a)}", style = MaterialTheme.typography.labelLarge)
                if (about.isNotEmpty()) Text(about, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 2, overflow = TextOverflow.Ellipsis)
                Text(listOf(state, if (ran.isEmpty()) "" else "running $ran").filter { it.isNotEmpty() }.joinToString(" · "), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                TextButton(onClick = { open = false; onOpen() }, Modifier.testTag("helper-open")) { Text("Open ${a.name}") }
            }
        }
    }
}

/** A row's helpers: one icon each at the row's end, up to [MAX_ROW_HELPERS] and then "+N". */
@Composable
fun HelperIcons(helpers: List<Agent>, waits: Map<String, AgentWait>, skewMs: Long, onOpen: (Agent) -> Unit) {
    if (helpers.isEmpty()) return
    val shown = helpers.take(MAX_ROW_HELPERS)
    Row(Modifier.semantics { contentDescription = "Reviewers and askers" }.testTag("helper-icons"), verticalAlignment = Alignment.CenterVertically) {
        shown.forEach { a -> HelperIcon(a, waits[a.id], skewMs, { onOpen(a) }) }
        if (helpers.size > shown.size) Text("+${helpers.size - shown.size}", Modifier.padding(horizontal = 2.dp), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
    }
}

/**
 * The drawer's Background section: every asker and reviewer working now, across the runs and hosts, in the same small form as
 * on a row, so the helpers are not lost when their row is folded away. It is not there when none works.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun BackgroundSection(list: List<BackgroundHelper>, waits: Map<String, Map<String, AgentWait>>, onOpen: (hostId: String, agentId: String) -> Unit) {
    if (list.isEmpty()) return
    val shown = list.take(MAX_BACKGROUND_HELPERS)
    Row(Modifier.fillMaxWidth().padding(horizontal = 16.dp, vertical = 2.dp).testTag("sidebar-background"), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
        Text("Background", style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
        FlowRow(Modifier.weight(1f), verticalArrangement = Arrangement.Center) {
            shown.forEach { h -> HelperIcon(h.agent, waits[h.hostId]?.get(h.agent.id), h.skewMs, { onOpen(h.hostId, h.agent.id) }) }
            if (list.size > shown.size) Text("+${list.size - shown.size}", Modifier.padding(horizontal = 2.dp).align(Alignment.CenterVertically), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
    }
}
