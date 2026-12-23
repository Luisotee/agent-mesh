package dev.agentmesh.android.ui

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Button
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.Waiting
import dev.agentmesh.android.derive.atCliPrompt
import dev.agentmesh.android.derive.WaitingKind
import dev.agentmesh.android.ui.messages.AnswerForm
import dev.agentmesh.android.ui.messages.MarkdownText
import dev.agentmesh.android.ui.messages.isLong
import dev.agentmesh.android.ui.messages.preview
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch

/**
 * One thing that waits on the user. A plan or a question opens in place (what it says, and the Approve or the answer),
 * so the user needn't leave the list; a prompt in a terminal opens the agent's terminal.
 */
@Composable
fun WaitingRow(runtime: HostRuntime, w: Waiting, canAct: Boolean, onOpen: () -> Unit) {
    val what = when (w.kind) {
        WaitingKind.Plan -> "sent a plan"
        WaitingKind.Question -> "asked a question"
        WaitingKind.Input -> if (w.atCliPrompt()) "needs you in its terminal" else "asks for your approval"
        WaitingKind.Pr -> "has a pull request to merge"
        WaitingKind.Lead -> "asks to lead"
    }
    // A take-over is told by who asks; the row's agent is the run's own lead.
    val who = if (w.kind == WaitingKind.Lead) w.run?.leadRequest?.agentName.orEmpty().ifEmpty { "Another lead" } else w.agent.name
    val detail = if (w.kind == WaitingKind.Lead) w.run?.leadRequest?.why.orEmpty() else w.detail
    val answerable = (w.kind == WaitingKind.Plan || w.kind == WaitingKind.Question) && w.message != null
    var open by rememberSaveable(w.message?.id ?: w.agent.id) { mutableStateOf(false) }
    Column(Modifier.fillMaxWidth().testTag("waiting-row")) {
        Row(
            Modifier.fillMaxWidth().clickable(onClick = { if (answerable) open = !open else onOpen() }).padding(horizontal = 16.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            StateIcon(w.agent.state, w.agent.exitCode, w.agent.stateDetail, "needs you")
            Column(Modifier.padding(start = 12.dp).weight(1f)) {
                Text("$who $what", maxLines = 1, overflow = TextOverflow.Ellipsis)
                if (detail.isNotEmpty()) Text(detail, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = if (w.kind == WaitingKind.Lead) 4 else 1, overflow = TextOverflow.Ellipsis)
                w.run?.let { Text(it.title.ifEmpty { it.id }, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis) }
            }
            if (answerable) Text(if (open) "▾" else "▸", color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
        if (w.kind == WaitingKind.Lead && canAct) w.run?.let { LeadAnswer(runtime, it.id) }
        if (answerable && open) {
            val m = w.message!!
            Column(Modifier.padding(start = 52.dp, end = 16.dp, bottom = 12.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                var all by rememberSaveable(m.id) { mutableStateOf(false) }
                val long = isLong(m.body)
                MarkdownText(if (long && !all) preview(m.body) else m.body)
                if (long) TextButton(onClick = { all = !all }) { Text(if (all) "Show less" else "Show all") }
                if (canAct) AnswerForm(runtime, m) else Text("This device is read-only: it can read, not answer.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                TextButton(onClick = onOpen) { Text("Open the conversation") }
            }
        }
    }
}

/** Allow or deny a lead that asks to take over the run: its agents work on until the user answers. */
@Composable
private fun LeadAnswer(runtime: HostRuntime, runId: String) {
    var busy by remember(runId) { mutableStateOf(false) }
    var error by remember(runId) { mutableStateOf("") }
    val scope = rememberCoroutineScope()
    fun decide(decision: String) {
        if (busy) return
        busy = true
        error = ""
        scope.launch {
            try {
                runtime.connectedApi().handOverRun(runId, decision = decision)
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                error = say(e)
            } finally {
                busy = false
            }
        }
    }
    Column(Modifier.padding(start = 52.dp, end = 16.dp, bottom = 8.dp)) {
        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            Button(onClick = { decide("accept") }, enabled = !busy, modifier = Modifier.testTag("lead-allow")) { Text("Allow") }
            OutlinedButton(onClick = { decide("decline") }, enabled = !busy, modifier = Modifier.testTag("lead-deny")) { Text("Deny") }
        }
        if (error.isNotEmpty()) Text(error, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
    }
}
