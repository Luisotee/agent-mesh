package dev.agentmesh.android.ui

import dev.agentmesh.android.ui.chat.DictationLanguage
import dev.agentmesh.android.ui.chat.ContextBlock
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.material3.AssistChip
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.ExperimentalLayoutApi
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
import dev.agentmesh.android.derive.actOf
import dev.agentmesh.android.derive.LeadRow
import dev.agentmesh.android.derive.isLead
import dev.agentmesh.android.derive.modelLine
import dev.agentmesh.android.derive.placeName
import dev.agentmesh.android.derive.roleLabel
import dev.agentmesh.android.derive.shownName
import dev.agentmesh.android.derive.statusSentence
import dev.agentmesh.android.derive.whoOf
import dev.agentmesh.android.derive.workersBusy
import dev.agentmesh.android.store.toMillis
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.Run
import dev.agentmesh.gen.agentmesh.v1.RunStatus
import java.text.DateFormat
import java.util.Date
import dev.agentmesh.android.lang.languageLocale
import dev.agentmesh.android.lang.t

/**
 * What the chat leaves out, in a bottom sheet (or, with [panel] on a tablet's wide window, a side panel beside the chat): the agent's pull requests (with Hold), its tree with the reviewers and askers,
 * the run's block (what it does now, its mode, what it cost each subscription), its branch, worktree and conversation, a mesh message to it, and Stop or Retire. A read-only
 * device sees all of it and none of the actions.
 */
@OptIn(ExperimentalMaterial3Api::class, ExperimentalLayoutApi::class)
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
    val name = shownName(agent, run)
    val runTitle = run?.title.orEmpty().ifEmpty { name }
    val body: @Composable () -> Unit = {
        Column(Modifier.fillMaxWidth().verticalScroll(rememberScrollState()).navigationBarsPadding().padding(bottom = 16.dp).testTag("details")) {
            Row(Modifier.padding(start = 20.dp, end = 20.dp, top = 10.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(14.dp)) {
                val busy = workersBusy(agent, state.agents.values, waits)
                AgentAvatar(agent, actOf(agent, waits[agent.id], asks = false, busy = busy > 0), LocalTone.current, 44.dp)
                Column(Modifier.weight(1f)) {
                    Text(name, style = MaterialTheme.typography.titleMedium)
                    Text(t("{role}. {status}", "role" to roleLabel(agent.role), "status" to statusSentence(agent, waits[agent.id], busy, whoOf(waits[agent.id], state.agents, state.runs))), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
            }
            if (canAct) FlowRow(Modifier.padding(horizontal = 20.dp, vertical = 10.dp).testTag("details-actions"), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                @Composable
                fun act(text: String, icon: ImageVector, tag: String, onClick: () -> Unit) =
                    AssistChip(onClick, { Text(text) }, Modifier.testTag(tag), leadingIcon = { Icon(icon, null, Modifier.size(16.dp)) })
                act(t("Send a message"), Lucide.Send, "details-send") { if (!panel) onDismiss(); onSend() }
                // A builder's planner has no row of its own while it stands by.
                state.agents.values.firstOrNull { it.executorId == agent.id }?.let { p -> act(t("Planner\u2019s chat"), Lucide.MessageSquare, "details-planner") { if (!panel) onDismiss(); onOpen(p) } }
                if (live && agent.adoptedPid == 0) act(t("Launch options"), Lucide.SlidersHorizontal, "details-launch") { options = true }
                if (isLead(agent) && run != null && !run.setup && !ledElsewhere && run.status == RunStatus.RUN_STATUS_OPEN)
                    act(t("Hand over"), Lucide.Workflow, "details-hand-over") { action = AgentAction.HandOver(agent.runId, runTitle) }
                if (live) {
                    if (agent.adoptedPid == 0) act(t("Shut down"), Lucide.CircleStop, "details-stop") { action = AgentAction.StopAgent(agent.id, name) }
                    act(t("Retire"), Lucide.Archive, "details-retire") { action = AgentAction.RetireAgent(agent.id, name) }
                } else if (ledElsewhere) act(t("Give its run back"), Lucide.Workflow, "details-give-back") { action = AgentAction.GiveBack(agent.runId, runTitle, name) }
                else act(t("Resume"), Lucide.Play, "details-resume") { action = AgentAction.ResumeAgent(agent.id, name) }
            }
            if (live) ContextBlock(runtime, agent)
            if (agent.runId.isNotEmpty()) RunBlock(runtime, agent.runId, row?.lead?.repo?.ifEmpty { agent.repo } ?: agent.repo, canAct, agent.id) { id -> state.agents[id]?.let(onOpen) }
            PullRequestsSection(runtime, agent.id, canAct)
            SectionHeader(t("Agent"))
            KeyValue(t("Run"), run?.title?.ifEmpty { run.id } ?: agent.runId)
            Row(verticalAlignment = Alignment.CenterVertically) {
                Column(Modifier.weight(1f)) { KeyValue(t("Name on the host"), agent.name, mono = true) }
                IconButton(onClick = { copyToClipboard(context, agent.name, t("name")) }, Modifier.padding(end = 8.dp).size(48.dp).testTag("copy-name")) { Icon(Lucide.Copy, t("Copy the name"), Modifier.size(20.dp)) }
            }
            KeyValue(t("Project"), state.placeName(agent.repo))
            KeyValue(t("Runs on"), modelLine(agent))
            if (agent.atis.isNotEmpty()) KeyValue(t("Experiment"), "atis ${agent.atis}" /* lang:ok: a technical value */, mono = true)
            if (agent.repo != state.generalPath) KeyValue(t("Branch"), agent.branch, mono = true)
            KeyValue(t("Last activity"), if (agent.hasLastActivity()) DateFormat.getDateTimeInstance(DateFormat.MEDIUM, DateFormat.MEDIUM, languageLocale()).format(Date(agent.lastActivity.toMillis() - skewMs)) else "")
            Row(verticalAlignment = Alignment.CenterVertically) {
                Column(Modifier.weight(1f)) { KeyValue(t("Worktree"), agent.worktree, mono = true) }
                if (agent.worktree.isNotEmpty()) IconButton(onClick = { copyToClipboard(context, agent.worktree, t("path")) }, Modifier.padding(end = 8.dp).size(48.dp).testTag("copy-worktree")) { Icon(Lucide.Copy, t("Copy the path"), Modifier.size(18.dp)) }
            }
            KeyValue(t("Conversation"), agent.sessionId, mono = true)
            if (canAct && agent.runId.isNotEmpty()) Row(Modifier.fillMaxWidth().padding(horizontal = 20.dp, vertical = 8.dp), verticalAlignment = Alignment.CenterVertically) {
                Text(t("Dictation"), Modifier.weight(1f), style = MaterialTheme.typography.bodyLarge)
                DictationLanguage(runtime, agent, enabled = true)
            }
        }
    }
    if (panel) {
        // Beside the chat: always there until closed, its own scroll, the status bar's room kept.
        Surface(Modifier.width(SidePanelWidth).fillMaxHeight().testTag("details-panel"), color = MaterialTheme.colorScheme.surfaceContainerLow) {
            Column(Modifier.statusBarsPadding()) {
                Row(Modifier.fillMaxWidth().padding(start = 16.dp, end = 4.dp), verticalAlignment = Alignment.CenterVertically) {
                    Text(t("Details"), Modifier.weight(1f), style = MaterialTheme.typography.titleSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    IconButton(onClick = onDismiss, Modifier.testTag("details-close")) { Icon(Lucide.X, t("Close the details")) }
                }
                Box(Modifier.weight(1f)) { body() }
            }
        }
    } else ModalBottomSheet(onDismissRequest = onDismiss) { body() }
    action?.let { a -> AgentActionDialog(runtime, a) { ok -> action = null; if (ok) onDismiss() } }
    // The agent's own arguments (`Agent.launch_args`): applying restarts it in the same conversation.
    if (options) LaunchOptionsSheet(
        agent.kind, agent.launchArgsList, onDismiss = { options = false }, applyLabel = t("Restart with these"), note = t("The agent restarts in the same conversation."),
        onApply = { c -> try { runtime.restartWith(agent.id, c.args); null } catch (e: kotlinx.coroutines.CancellationException) { throw e } catch (e: Exception) { dev.agentmesh.android.chat.say(e) } },
    )
}
