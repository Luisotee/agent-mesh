package dev.agentmesh.android.ui

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Close
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.Surface
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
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
import dev.agentmesh.android.derive.isLead
import dev.agentmesh.android.derive.modelLine
import dev.agentmesh.android.derive.repoName
import dev.agentmesh.android.derive.roleLabel
import dev.agentmesh.android.derive.statusSentence
import dev.agentmesh.android.derive.workersBusy
import dev.agentmesh.android.store.toMillis
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.Run
import dev.agentmesh.gen.agentmesh.v1.RunStatus
import java.text.DateFormat
import java.util.Date

/**
 * What the chat leaves out, in a bottom sheet (or, with [panel] on a tablet's wide window, a side panel beside the chat): the agent's pull requests (with Hold), its tree with the reviewers and askers,
 * the run's block (what it does now, its mode, what it cost each subscription), its branch, worktree and conversation, a mesh message to it, and Stop or Retire. A read-only
 * device sees all of it and none of the actions.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun DetailsSheet(
    runtime: HostRuntime, agent: Agent, run: Run?, row: LeadRow?, skewMs: Long, canAct: Boolean,
    onOpen: (Agent) -> Unit, onSend: () -> Unit, onDismiss: () -> Unit, panel: Boolean = false,
) {
    val context = LocalContext.current
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val waits = state.agentWaits
    var action by remember { mutableStateOf<AgentAction?>(null) }
    var options by remember { mutableStateOf(false) }
    val live = agent.state != AgentState.AGENT_STATE_EXITED && agent.state != AgentState.AGENT_STATE_RETIRED
    // Its run was handed to another run's lead: it comes back by giving the run back.
    val ledElsewhere = isLead(agent) && !run?.leadId.isNullOrEmpty()
    val runTitle = run?.title.orEmpty().ifEmpty { agent.name }
    val body: @Composable () -> Unit = {
        Column(Modifier.fillMaxWidth().verticalScroll(rememberScrollState()).navigationBarsPadding().padding(bottom = 16.dp).testTag("details")) {
            Row(Modifier.padding(horizontal = 16.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                val busy = workersBusy(agent, state.agents.values, waits)
                StateIcon(agent.state, agent.exitCode, agent.stateDetail, statusSentence(agent, waits[agent.id], busy), size = 22.dp, workers = busy)
                Column(Modifier.weight(1f)) {
                    Text(agent.name, style = MaterialTheme.typography.titleMedium)
                    Text("${roleLabel(agent.role)} · ${statusSentence(agent, waits[agent.id], busy)}", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
            }
            if (agent.runId.isNotEmpty()) RunBlock(runtime, agent.runId, row?.lead?.repo?.ifEmpty { agent.repo } ?: agent.repo, canAct, agent.id) { id -> state.agents[id]?.let(onOpen) }
            PullRequestsSection(runtime, agent.id, canAct)
            HorizontalDivider(Modifier.padding(vertical = 8.dp))
            KeyValue("Run", run?.title?.ifEmpty { run.id } ?: agent.runId)
            KeyValue("Project", repoName(agent.repo))
            KeyValue("Runs on", modelLine(agent))
            if (agent.atis.isNotEmpty()) KeyValue("Experiment", "atis ${agent.atis}", mono = true)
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
                    OutlinedButton(onClick = { if (!panel) onDismiss(); onSend() }, Modifier.fillMaxWidth().testTag("details-send")) { Text("Send a message…") }
                    OutlinedButton(onClick = { options = true }, enabled = live && agent.adoptedPid == 0, modifier = Modifier.fillMaxWidth().testTag("details-launch")) { Text("Launch options…") }
                    if (isLead(agent) && run != null && !run.setup && !ledElsewhere && run.status == RunStatus.RUN_STATUS_OPEN)
                        OutlinedButton(onClick = { action = AgentAction.HandOver(agent.runId, runTitle) }, Modifier.fillMaxWidth().testTag("details-hand-over")) { Text("Hand over to…") }
                    if (live) Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        if (agent.adoptedPid == 0) OutlinedButton(onClick = { action = AgentAction.StopAgent(agent.id, agent.name) }, modifier = Modifier.weight(1f).testTag("details-stop")) { Text("Shut down…") }
                        OutlinedButton(onClick = { action = AgentAction.RetireAgent(agent.id, agent.name) }, modifier = Modifier.weight(1f).testTag("details-retire")) { Text("Retire") }
                    } else if (ledElsewhere) OutlinedButton(onClick = { action = AgentAction.GiveBack(agent.runId, runTitle, agent.name) }, Modifier.fillMaxWidth().testTag("details-give-back")) { Text("Give its run back…") }
                    else OutlinedButton(onClick = { action = AgentAction.ResumeAgent(agent.id, agent.name) }, Modifier.fillMaxWidth().testTag("details-resume")) { Text("Resume…") }
                }
            }
        }
    }
    if (panel) {
        // Beside the chat: always there until closed, its own scroll, the status bar's room kept.
        Surface(Modifier.width(SidePanelWidth).fillMaxHeight().testTag("details-panel"), color = MaterialTheme.colorScheme.surfaceContainerLow) {
            Column(Modifier.statusBarsPadding()) {
                Row(Modifier.fillMaxWidth().padding(start = 16.dp, end = 4.dp), verticalAlignment = Alignment.CenterVertically) {
                    Text("Details", Modifier.weight(1f), style = MaterialTheme.typography.titleSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    IconButton(onClick = onDismiss, Modifier.testTag("details-close")) { Icon(Icons.Default.Close, "Close the details") }
                }
                Box(Modifier.weight(1f)) { body() }
            }
        }
    } else ModalBottomSheet(onDismissRequest = onDismiss) { body() }
    action?.let { a -> AgentActionDialog(runtime, a) { ok -> action = null; if (ok) onDismiss() } }
    // The agent's own arguments (`Agent.launch_args`): applying restarts it in the same conversation.
    if (options) LaunchOptionsSheet(
        agent.kind, agent.launchArgsList, onDismiss = { options = false }, applyLabel = "Restart with these", note = "The agent restarts in the same conversation.",
        onApply = { c -> try { runtime.restartWith(agent.id, c.args); null } catch (e: kotlinx.coroutines.CancellationException) { throw e } catch (e: Exception) { dev.agentmesh.android.chat.say(e) } },
    )
}
