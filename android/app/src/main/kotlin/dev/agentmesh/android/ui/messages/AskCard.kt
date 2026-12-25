package dev.agentmesh.android.ui.messages

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.RowScope
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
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
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.Act
import dev.agentmesh.android.derive.Waiting
import dev.agentmesh.android.derive.WaitingKind
import dev.agentmesh.android.derive.askText
import dev.agentmesh.android.derive.isLead
import dev.agentmesh.android.derive.shortName
import dev.agentmesh.android.notify.Tab
import dev.agentmesh.android.ui.AgentAvatar
import dev.agentmesh.android.ui.LocalTone
import dev.agentmesh.android.ui.Lucide
import dev.agentmesh.android.ui.rail
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.PendingPermission
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch
import dev.agentmesh.android.lang.en
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tr

/** A read-only device sees what waits, and not the way to answer it. */
val READ_ONLY = en("This device is read-only.")

/** What waits for the user, as a card at the foot of the chat: who asks, what, and its answers. */
@Composable
fun AskShell(agent: Agent?, title: String, tag: String = "ask-card", content: @Composable () -> Unit) {
    val r = rail
    Surface(shape = RoundedCornerShape(22.dp), color = r.field, modifier = Modifier.fillMaxWidth().testTag(tag)) {
        Column(Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(12.dp)) {
                if (agent != null) AgentAvatar(agent, Act.Need, LocalTone.current, 32.dp, crown = false)
                Text(title, Modifier.weight(1f), style = MaterialTheme.typography.bodyMedium, fontWeight = FontWeight.Bold, color = r.needText, maxLines = 2, overflow = TextOverflow.Ellipsis)
            }
            content()
        }
    }
}

/** One answer of an ask: as tall as a thumb, the first in the project's colour. */
@Composable
fun AskButton(text: String, primary: Boolean, onClick: () -> Unit, modifier: Modifier = Modifier, enabled: Boolean = true, note: String = "") {
    val r = rail
    val tone = LocalTone.current
    Button(
        onClick, modifier.heightIn(min = 48.dp), enabled = enabled, shape = RoundedCornerShape(24.dp),
        colors = ButtonDefaults.buttonColors(containerColor = if (primary) tone.color else r.soft, contentColor = if (primary) r.ink else MaterialTheme.colorScheme.onSurface),
    ) {
        Column(horizontalAlignment = Alignment.CenterHorizontally) {
            Text(text, style = MaterialTheme.typography.labelLarge, textAlign = TextAlign.Center)
            if (note.isNotEmpty()) Text(note, style = MaterialTheme.typography.labelSmall, textAlign = TextAlign.Center)
        }
    }
}

@Composable
fun AskButtons(content: @Composable RowScope.() -> Unit) = Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(8.dp), verticalAlignment = Alignment.CenterVertically, content = content)

/** The question itself, large. */
@Composable
fun AskText(text: String) = Text(text, style = MaterialTheme.typography.titleMedium, fontWeight = FontWeight.SemiBold)

@Composable
fun AskNotes(canAct: Boolean, error: String) {
    if (!canAct) Text(tr(READ_ONLY), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
    if (error.isNotEmpty()) Text(error, Modifier.testTag("ask-error"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error)
}

/**
 * What another agent of the run waits for, in its lead's chat: answered here, without leaving it. [prompts] are the held
 * prompts of that agent; [onOpen] goes to the agent (its terminal, for a prompt only the terminal shows).
 */
@Composable
fun RunAsk(runtime: HostRuntime, w: Waiting, prompts: List<PendingPermission>, canAct: Boolean, onOpen: (Agent, Tab) -> Unit) {
    val name = if (isLead(w.agent)) t("Lead") else shortName(w.agent)
    val m = w.message
    when {
        w.kind == WaitingKind.Input && prompts.isNotEmpty() -> PromptCards(runtime, prompts, canAct)
        w.kind == WaitingKind.Lead -> AskShell(null, w.run?.leadRequest?.agentName.orEmpty().takeIf { it.isNotEmpty() }?.let { t("{name} asks to lead this", "name" to it) } ?: t("Another lead asks to lead this")) { TakeOver(runtime, w, canAct) }
        (w.kind == WaitingKind.Plan || w.kind == WaitingKind.Question) && m != null -> AskShell(w.agent, if (w.kind == WaitingKind.Plan) t("{name} has a plan", "name" to name) else t("{name} asks", "name" to name)) {
            var all by rememberSaveable(m.id) { mutableStateOf(false) }
            val long = isLong(m.body)
            MarkdownText(if (long && !all) preview(m.body) else m.body)
            if (long) TextButton(onClick = { all = !all }) { Text(if (all) t("Show less") else t("Show all")) }
            if (canAct) AnswerForm(runtime, m) else AskNotes(false, "")
        }
        w.kind == WaitingKind.Pr -> AskShell(w.agent, t("{name} has a pull request to merge", "name" to name)) {
            if (w.detail.isNotEmpty()) AskText(w.detail)
            AskButtons { AskButton(t("Open it"), true, { onOpen(w.agent, Tab.Details) }, Modifier.weight(1f)) }
        }
        else -> AskShell(w.agent, t("{name} asks", "name" to name)) {
            AskText(askText(w))
            AskButtons { AskButton(t("Open its terminal"), true, { onOpen(w.agent, Tab.Terminal) }, Modifier.weight(1f)) }
        }
    }
}

/** Another lead asks to take this run over: its agents work on until the user answers. */
@Composable
private fun TakeOver(runtime: HostRuntime, w: Waiting, canAct: Boolean) {
    val runId = w.run?.id.orEmpty()
    var busy by remember(runId) { mutableStateOf(false) }
    var error by remember(runId) { mutableStateOf("") }
    val scope = rememberCoroutineScope()
    fun decide(decision: String) {
        if (busy) return
        busy = true
        error = ""
        scope.launch { try { runtime.connectedApi().handOverRun(runId, decision = decision) } catch (e: CancellationException) { throw e } catch (e: Exception) { error = say(e) } finally { busy = false } }
    }
    w.run?.leadRequest?.why.orEmpty().let { if (it.isNotEmpty()) AskText(it) }
    if (canAct) AskButtons {
        AskButton(t("Allow"), true, { decide("accept") }, Modifier.weight(1f).testTag("lead-allow"), !busy)
        AskButton(t("Deny"), false, { decide("decline") }, Modifier.weight(1f).testTag("lead-deny"), !busy)
    }
    AskNotes(canAct, error)
}

/** A line of the chat that is not talk: a tool run, or a message between agents; it opens what it stands for. */
@Composable
fun ChatLine(icon: ImageVector, text: String, open: Boolean, onToggle: () -> Unit, modifier: Modifier = Modifier, tint: Color = MaterialTheme.colorScheme.onSurfaceVariant, trailing: @Composable () -> Unit = {}) {
    Row(
        modifier.heightIn(min = 48.dp).clip(RoundedCornerShape(12.dp)).clickable(onClickLabel = if (open) t("Fold") else t("Open"), onClick = onToggle).padding(end = 8.dp),
        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Icon(icon, null, Modifier.size(16.dp), tint = tint)
        Text(text, Modifier.weight(1f, fill = false), style = MaterialTheme.typography.bodyMedium, fontWeight = FontWeight.Medium, color = tint, maxLines = 2, overflow = TextOverflow.Ellipsis)
        Icon(if (open) Lucide.ChevronDown else Lucide.ChevronRight, null, Modifier.size(14.dp), tint = tint)
        trailing()
    }
}
