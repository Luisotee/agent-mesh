package dev.agentmesh.android.ui

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.derive.LeadRow
import dev.agentmesh.android.derive.WorkerRow
import dev.agentmesh.android.derive.modelLine
import dev.agentmesh.android.derive.repoName
import dev.agentmesh.android.derive.roleLabel
import dev.agentmesh.android.derive.statusSentence
import dev.agentmesh.android.derive.workersBusy
import dev.agentmesh.android.store.toMillis
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.AgentWait
import dev.agentmesh.gen.agentmesh.v1.Run
import java.text.DateFormat
import java.util.Date

/**
 * What the chat leaves out, in a bottom sheet: the agent's pull requests (with Hold), its tree with the reviewers and askers,
 * the run's block (what it does now, its mode, what it cost each subscription), its branch, worktree and conversation, a mesh message to it, and Stop or Retire. A read-only
 * device sees all of it and none of the actions.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun DetailsSheet(
    runtime: HostRuntime, agent: Agent, run: Run?, row: LeadRow?, skewMs: Long, canAct: Boolean,
    onOpen: (Agent) -> Unit, onSend: () -> Unit, onDismiss: () -> Unit,
) {
    val context = LocalContext.current
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val waits = state.agentWaits
    var action by remember { mutableStateOf<AgentAction?>(null) }
    var options by remember { mutableStateOf(false) }
    val live = agent.state != AgentState.AGENT_STATE_EXITED && agent.state != AgentState.AGENT_STATE_RETIRED
    ModalBottomSheet(onDismissRequest = onDismiss) {
        Column(Modifier.fillMaxWidth().verticalScroll(rememberScrollState()).navigationBarsPadding().padding(bottom = 16.dp).testTag("details")) {
            Row(Modifier.padding(horizontal = 16.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                val busy = workersBusy(agent, state.agents.values, waits)
                StateIcon(agent.state, agent.exitCode, agent.stateDetail, statusSentence(agent, waits[agent.id], busy), size = 22.dp, workers = busy)
                Column(Modifier.weight(1f)) {
                    Text(agent.name, style = MaterialTheme.typography.titleMedium)
                    Text("${roleLabel(agent.role)} · ${statusSentence(agent, waits[agent.id], busy)}", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
            }
            if (agent.runId.isNotEmpty()) RunBlock(runtime, agent.runId, row?.lead?.repo?.ifEmpty { agent.repo } ?: agent.repo, canAct) { id -> state.agents[id]?.let(onOpen) }
            PullRequestsSection(runtime, agent.id, canAct)
            if (row != null) AgentsSection(row, agent, waits, onOpen)
            HorizontalDivider(Modifier.padding(vertical = 8.dp))
            KeyValue("Run", run?.title?.ifEmpty { run.id } ?: agent.runId)
            KeyValue("Project", repoName(agent.repo))
            KeyValue("Runs on", modelLine(agent))
            KeyValue("Branch", agent.branch, mono = true)
            KeyValue("Last activity", if (agent.hasLastActivity()) DateFormat.getDateTimeInstance().format(Date(agent.lastActivity.toMillis() - skewMs)) else "")
            Row(verticalAlignment = Alignment.CenterVertically) {
                Column(Modifier.weight(1f)) { KeyValue("Worktree", agent.worktree, mono = true) }
                if (agent.worktree.isNotEmpty()) TextButton(onClick = { copyToClipboard(context, agent.worktree, "path") }, Modifier.padding(end = 8.dp).testTag("copy-worktree")) { Text("Copy") }
            }
            KeyValue("Conversation", agent.sessionId, mono = true)
            if (canAct) {
                HorizontalDivider(Modifier.padding(vertical = 8.dp))
                Column(Modifier.padding(horizontal = 16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    OutlinedButton(onClick = { onDismiss(); onSend() }, Modifier.fillMaxWidth().testTag("details-send")) { Text("Send a message…") }
                    OutlinedButton(onClick = { options = true }, enabled = live, modifier = Modifier.fillMaxWidth().testTag("details-launch")) { Text("Launch options…") }
                    if (live) Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        OutlinedButton(onClick = { action = AgentAction.StopAgent(agent.id, agent.name) }, modifier = Modifier.weight(1f).testTag("details-stop")) { Text("Shut down…") }
                        OutlinedButton(onClick = { action = AgentAction.RetireAgent(agent.id, agent.name) }, modifier = Modifier.weight(1f).testTag("details-retire")) { Text("Retire") }
                    } else OutlinedButton(onClick = { action = AgentAction.ResumeAgent(agent.id, agent.name) }, Modifier.fillMaxWidth().testTag("details-resume")) { Text("Resume…") }
                }
            }
        }
    }
    action?.let { a -> AgentActionDialog(runtime, a) { ok -> action = null; if (ok) onDismiss() } }
    // The agent's own arguments (`Agent.launch_args`): applying restarts it in the same conversation.
    if (options) LaunchOptionsSheet(
        agent.kind, agent.launchArgsList, onDismiss = { options = false }, applyLabel = "Restart with these", note = "The agent restarts in the same conversation.",
        onApply = { c -> try { runtime.restartWith(agent.id, c.args); null } catch (e: kotlinx.coroutines.CancellationException) { throw e } catch (e: Exception) { dev.agentmesh.android.chat.say(e) } },
    )
}

/** The run's agents: the lead, its workers (nested as they were started), and each one's reviewers and askers under it. A tap opens one. */
@Composable
private fun AgentsSection(row: LeadRow, current: Agent, waits: Map<String, AgentWait>, onOpen: (Agent) -> Unit) {
    SectionHeader("Agents")
    Column(Modifier.testTag("details-agents")) {
        row.lead?.let { AgentRow(row, it, 0, current, waits, onOpen) }
        row.helpers.forEach { AgentRow(row, it, 1, current, waits, onOpen) }
        row.workers.forEach { WorkerRows(row, it, 1, current, waits, onOpen) }
    }
}

@Composable
private fun WorkerRows(row: LeadRow, w: WorkerRow, depth: Int, current: Agent, waits: Map<String, AgentWait>, onOpen: (Agent) -> Unit) {
    AgentRow(row, w.agent, depth, current, waits, onOpen)
    w.helpers.forEach { AgentRow(row, it, depth + 1, current, waits, onOpen) }
    w.workers.forEach { WorkerRows(row, it, depth + 1, current, waits, onOpen) }
}

@Composable
private fun AgentRow(row: LeadRow, a: Agent, depth: Int, current: Agent, waits: Map<String, AgentWait>, onOpen: (Agent) -> Unit) {
    val here = a.id == current.id
    val busy = if (a.id == row.lead?.id) row.workersBusy(waits) else 0
    Row(
        Modifier.fillMaxWidth().heightIn(min = 44.dp).clickable(enabled = !here) { onOpen(a) }.padding(start = 16.dp + 16.dp * depth, end = 16.dp).testTag("details-agent-${a.id}"),
        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        StateIcon(a.state, a.exitCode, a.stateDetail, statusSentence(a, waits[a.id], busy), size = 16.dp, workers = busy)
        Column(Modifier.weight(1f)) {
            Text(a.name, style = MaterialTheme.typography.bodyMedium)
            Text("${roleLabel(a.role)} · ${statusSentence(a, waits[a.id], busy)}", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1)
        }
        VendorIcon(a.kind, a.model, size = 16.dp)
    }
}
