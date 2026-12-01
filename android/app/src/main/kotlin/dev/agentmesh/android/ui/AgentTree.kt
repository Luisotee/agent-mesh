package dev.agentmesh.android.ui

import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.derive.LeadRow
import dev.agentmesh.android.derive.WorkerRow
import dev.agentmesh.android.derive.anyWorking
import dev.agentmesh.android.derive.helpersLabel
import dev.agentmesh.android.derive.isActive
import dev.agentmesh.android.derive.statusSentence
import dev.agentmesh.android.derive.workersBusy
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentWait

/**
 * What the strip lists of a run: the agents that are live (working, starting, needing input, limited, in error, or an idle
 * one that waits on something), its lead and the open one always; a reviewer or asker that is over rests too. With
 * [showResting] every agent is listed. The desktop's tree and dock follow the same rule.
 */
fun stripAgents(row: LeadRow, current: Agent, waits: Map<String, AgentWait>, showResting: Boolean): List<Agent> {
    fun live(a: Agent) = isActive(a, a.id in row.waiting, waits[a.id], a.id == current.id)
    fun workerLive(w: WorkerRow): Boolean = live(w.agent) || w.helpers.any(::live) || w.workers.any(::workerLive)
    val out = ArrayList<Agent>()
    fun walk(w: WorkerRow) {
        out.add(w.agent)
        // A reviewer or asker is the last chip's count, never a chip of its own.
        w.workers.filter { showResting || workerLive(it) }.forEach(::walk)
    }
    row.lead?.let { out.add(it) }
    row.workers.filter { showResting || workerLive(it) }.forEach(::walk)
    // The open agent is always reachable, even when it is over and folded away.
    if (out.none { it.id == current.id }) out.add(current)
    return out
}

/** Every reviewer and asker of the run, as the strip's last chip counts them ("·2 reviews"): they are not rows of their own. */
fun stripHelpers(row: LeadRow): List<Agent> = row.helpers + row.workers.flatMap { allHelpers(it) }

private fun allHelpers(w: WorkerRow): List<Agent> = w.helpers + w.workers.flatMap(::allHelpers)

/**
 * How many workers the strip keeps out as resting, by the same rule it walks with (a reviewer or asker is always in the
 * chip, never counted here). The open agent is shown even when it rests, so it is not counted; one under a hidden worker
 * is still shown as the open one, and its own resting children stay hidden.
 */
fun restingCount(row: LeadRow, waits: Map<String, AgentWait>, current: Agent): Int {
    fun live(a: Agent) = isActive(a, a.id in row.waiting, waits[a.id], false)
    fun workerLive(w: WorkerRow): Boolean = live(w.agent) || w.helpers.any(::live) || w.workers.any(::workerLive)
    var hidden = 0
    fun count(w: WorkerRow, walked: Boolean) {
        val shown = walked && (workerLive(w) || w.agent.id == current.id)
        if (!shown && w.agent.id != current.id) hidden++
        w.workers.forEach { count(it, shown) }
    }
    row.workers.forEach { count(it, true) }
    return hidden
}

/**
 * The open agent's tree as a strip under the top bar: its live agents, each with its state, the open one marked;
 * reviewers and askers as one chip ("·2 reviews") that opens the details, and the resting ones behind a toggle. A tap
 * switches agent in place, so another lead's strip is its own. Nothing shows for a lone agent: there is nothing to switch to.
 */
@Composable
fun TreeStrip(
    row: LeadRow?, current: Agent, waits: Map<String, AgentWait> = emptyMap(), onOpen: (Agent) -> Unit, onHelpers: () -> Unit,
    modifier: Modifier = Modifier,
) {
    if (row == null) return
    // Asking for the resting ones holds for this run only: another run or host starts folded again.
    val scope = "${row.hostId}/${row.run.id}"
    var asked by rememberSaveable { mutableStateOf("") }
    val showResting = asked == scope
    val agents = stripAgents(row, current, waits, showResting)
    val helpers = stripHelpers(row)
    val resting = restingCount(row, waits, current)
    if (agents.size < 2 && helpers.isEmpty() && resting == 0) return
    Row(
        modifier.fillMaxWidth().horizontalScroll(rememberScrollState()).padding(horizontal = 12.dp, vertical = 6.dp).testTag("tree-strip"),
        horizontalArrangement = Arrangement.spacedBy(8.dp), verticalAlignment = Alignment.CenterVertically,
    ) {
        agents.forEach { a ->
            val here = a.id == current.id
            val busy = if (a.id == row.lead?.id) row.workersBusy(waits) else 0
            Surface(
                shape = CircleShape, color = if (here) MaterialTheme.colorScheme.secondaryContainer else MaterialTheme.colorScheme.surfaceContainer,
                modifier = Modifier.clickable(enabled = !here) { onOpen(a) }.semantics { contentDescription = "${a.name}, ${statusSentence(a, waits[a.id], busy)}" }.testTag("tree-${a.id}"),
            ) {
                Row(Modifier.padding(start = 10.dp, end = 12.dp, top = 6.dp, bottom = 6.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    StateIcon(a.state, a.exitCode, a.stateDetail, statusSentence(a, waits[a.id], busy), size = 14.dp, workers = busy)
                    Column {
                        Text(a.name, style = MaterialTheme.typography.labelLarge, maxLines = 1, overflow = TextOverflow.Ellipsis)
                        // What the agent is for, as its row in the sidebar and the overview show it.
                        if (a.about.isNotEmpty()) Text(a.about, style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                    }
                }
            }
        }
        if (helpers.isNotEmpty()) {
            Surface(shape = CircleShape, color = MaterialTheme.colorScheme.surfaceContainer, modifier = Modifier.clickable(onClick = onHelpers).testTag("tree-helpers")) {
                Text(
                    "·${helpersLabel(helpers)}", Modifier.padding(horizontal = 12.dp, vertical = 6.dp), style = MaterialTheme.typography.labelLarge,
                    color = if (anyWorking(helpers)) stateColors.working else MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1,
                )
            }
        }
        if (resting > 0 || showResting) {
            Surface(
                shape = CircleShape, color = MaterialTheme.colorScheme.surfaceContainer,
                modifier = Modifier.clickable { asked = if (showResting) "" else scope }.testTag("tree-resting"),
            ) {
                Text(
                    if (showResting) "Hide resting" else "$resting resting", Modifier.padding(horizontal = 12.dp, vertical = 6.dp),
                    style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1,
                )
            }
        }
    }
}
