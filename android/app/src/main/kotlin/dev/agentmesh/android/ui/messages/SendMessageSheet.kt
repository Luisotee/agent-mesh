package dev.agentmesh.android.ui.messages

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Button
import androidx.compose.material3.Checkbox
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.SheetValue
import androidx.compose.material3.rememberBottomSheetState
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.foundation.shape.RoundedCornerShape
import dev.agentmesh.android.ui.chat.MarkdownField
import androidx.compose.foundation.text.input.clearText
import androidx.compose.foundation.text.input.rememberTextFieldState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.ui.collectAsStateWithLifecycleCompat
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.messageLabel
import dev.agentmesh.android.derive.tiersOf
import dev.agentmesh.gen.agentmesh.v1.AgentRole
import dev.agentmesh.gen.agentmesh.v1.MessageType
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch
import dev.agentmesh.android.lang.t

private val COMPOSE_TYPES = listOf(MessageType.MESSAGE_TYPE_TASK, MessageType.MESSAGE_TYPE_ANSWER, MessageType.MESSAGE_TYPE_INFO)

/**
 * A mesh message to the agent (a task, an answer or some information), as the host's mailbox takes it: not the same as
 * typing into its terminal, which the chat's composer does. A sheet, since it is rarer than chatting.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun SendMessageSheet(runtime: HostRuntime, agentId: String, onDismiss: () -> Unit) {
    val text = rememberTextFieldState()
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val agent = state.agents[agentId]
    val tiers = remember(state.settings.keys, agent?.kind) { tiersOf(state.settings.keys, agent?.kind.orEmpty()) }
    var type by rememberSaveable(agentId) { mutableStateOf(MessageType.MESSAGE_TYPE_TASK) }
    // A root, an asker and a reviewer have no plan phase to go back to.
    var plan by rememberSaveable(agentId) { mutableStateOf(false) }
    // The host wants the tier named: the one the agent planned on, else what a plan usually takes.
    var picked by rememberSaveable(agentId) { mutableStateOf("") }
    val tier = picked.ifEmpty { listOf(agent?.tier.orEmpty(), "strong").firstOrNull { it in tiers } ?: tiers.firstOrNull().orEmpty() }
    val canPlan = type == MessageType.MESSAGE_TYPE_TASK && agent?.role == AgentRole.AGENT_ROLE_WORKER
    var busy by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf("") }
    val scope = rememberCoroutineScope()
    fun send() {
        if (busy || text.text.isBlank()) return
        busy = true
        error = ""
        scope.launch {
            try {
                val sent = runtime.send(agentId, type, text.text.toString().trim(), plan = plan && canPlan, tier = if (plan && canPlan) tier else "")
                text.clearText()
                // The host took the message but could not resume the agent it was sent to (a cap, a worktree that failed):
                // the sheet stays open with the host's words, as the desktop does.
                if (sent.resumeError.isNotEmpty()) error = sent.resumeError else onDismiss()
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                error = say(e)
            } finally {
                busy = false
            }
        }
    }
    // At its whole height from the start: half open, Send was under the edge.
    ModalBottomSheet(onDismissRequest = { if (!busy) onDismiss() }, sheetState = rememberBottomSheetState(SheetValue.Hidden, setOf(SheetValue.Hidden, SheetValue.Expanded))) {
        Column(Modifier.fillMaxWidth().padding(horizontal = 16.dp).padding(bottom = 16.dp).navigationBarsPadding().imePadding().testTag("send-message-sheet"), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            Text(t("Send a message"), style = MaterialTheme.typography.titleMedium)
            Text(t("It goes to the agent's mailbox, as the mesh's own messages do."), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalAlignment = Alignment.CenterVertically) {
                COMPOSE_TYPES.forEach { t -> FilterChip(selected = type == t, onClick = { type = t }, label = { Text(messageLabel(t)) }, modifier = Modifier.testTag("type-${messageLabel(t)}")) }
            }
            if (canPlan) {
                Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(4.dp), modifier = Modifier.testTag("plan-first-row")) {
                    Checkbox(plan, { plan = it }, Modifier.testTag("plan-first"))
                    Text(t("Plan first"), Modifier.clickable { plan = !plan })
                }
                if (plan) {
                    Row(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalAlignment = Alignment.CenterVertically) {
                        tiers.forEach { t -> FilterChip(selected = tier == t, onClick = { picked = t }, label = { Text(t) }, modifier = Modifier.testTag("plan-tier-$t")) }
                    }
                }
            }
            MarkdownField(text, Modifier.fillMaxWidth(), tag = "message-text", placeholder = t("Message the agent"), minLines = 3, shape = RoundedCornerShape(12.dp))
            if (error.isNotEmpty()) Text(error, Modifier.testTag("message-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            Button(onClick = ::send, enabled = !busy && text.text.isNotBlank(), modifier = Modifier.fillMaxWidth().testTag("message-send")) { Text(t("Send")) }
        }
    }
}
