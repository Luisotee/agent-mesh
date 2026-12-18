package dev.agentmesh.android.ui.messages

import dev.agentmesh.android.ui.motionSize
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.runtime.collectAsState
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.foundation.shape.RoundedCornerShape
import dev.agentmesh.android.ui.chat.MarkdownField
import androidx.compose.foundation.text.input.clearText
import androidx.compose.foundation.text.input.rememberTextFieldState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.derive.approvePick
import dev.agentmesh.android.derive.messageLabel
import dev.agentmesh.android.derive.plannerOf
import dev.agentmesh.android.ui.DraftModelChip
import dev.agentmesh.android.ui.ModelSheet
import dev.agentmesh.android.ui.rememberModelChoices
import dev.agentmesh.android.store.toMillis
import dev.agentmesh.android.ui.stateColors
import dev.agentmesh.gen.agentmesh.v1.Message
import dev.agentmesh.gen.agentmesh.v1.MessageType
import kotlinx.coroutines.launch
import java.text.DateFormat
import java.util.Date

/** A body longer than this is shown cut to [PREVIEW_LINES] lines until the user asks for all of it. */
const val PREVIEW_CHARS = 700
const val PREVIEW_LINES = 12

/** The part of [body] a collapsed card shows: its first lines, cut at a line end. */
fun preview(body: String): String {
    val lines = body.lines()
    val cut = lines.take(PREVIEW_LINES).joinToString("\n")
    return if (lines.size > PREVIEW_LINES || body.length > PREVIEW_CHARS) cut.take(PREVIEW_CHARS).trimEnd() + "\n…" else body
}

fun isLong(body: String) = body.length > PREVIEW_CHARS || body.count { it == '\n' } >= PREVIEW_LINES

@Composable
fun MessageCard(runtime: HostRuntime, m: Message, viewing: String, open: Boolean, skewMs: Long, canAnswer: Boolean = true) {
    val colors = stateColors
    val accent = when (m.type) {
        MessageType.MESSAGE_TYPE_PLAN -> MaterialTheme.colorScheme.primary
        MessageType.MESSAGE_TYPE_QUESTION -> colors.needs
        MessageType.MESSAGE_TYPE_DONE -> colors.done
        MessageType.MESSAGE_TYPE_FAILED -> colors.failed
        else -> MaterialTheme.colorScheme.onSurfaceVariant
    }
    val mine = m.from.id == viewing
    var expanded by rememberSaveable(m.id) { mutableStateOf(false) }
    // The size animates only for the user's own Show all / Show less: a card that scrolls into view is laid out at its height at once.
    var toggled by remember { mutableStateOf(false) }
    val long = isLong(m.body)
    Card(
        Modifier.fillMaxWidth().motionSize(animate = toggled).testTag("message"),
        colors = CardDefaults.cardColors(containerColor = if (open) MaterialTheme.colorScheme.surfaceContainerHigh else MaterialTheme.colorScheme.surfaceContainer),
    ) {
        Column(Modifier.padding(12.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                // The type, "waiting for you" and the time keep their width on one line each; the name takes what is left and
                // is cut with an ellipsis (a long name beside the chip used to wrap in the middle of a word).
                Text(messageLabel(m.type), color = accent, style = MaterialTheme.typography.labelLarge, maxLines = 1, softWrap = false)
                Text(if (mine) "to ${m.toName.ifEmpty { m.toId }}" else "from ${m.from.name.ifEmpty { m.from.id }}${fromWhere(m)}", Modifier.weight(1f), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                if (open) Text("waiting for you", style = MaterialTheme.typography.labelSmall, color = colors.needs, maxLines = 1, softWrap = false)
                Text(stamp(m, skewMs), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, softWrap = false)
            }
            MarkdownText(if (long && !expanded) preview(m.body) else m.body)
            if (long) TextButton(onClick = { toggled = true; expanded = !expanded }) { Text(if (expanded) "Show less" else "Show all") }
            if (open && canAnswer) AnswerForm(runtime, m)
        }
    }
}

/** Where a sender of another run or host runs: names repeat across runs, and a foreign one says its host too. */
private fun fromWhere(m: Message): String {
    val parts = ArrayList<String>(2)
    if (m.from.runId.isNotEmpty() && m.from.runId != m.runId) parts += "run ${m.from.runId}"
    if (m.fromHostName.isNotEmpty()) parts += "host ${m.fromHostName}"
    return if (parts.isEmpty()) "" else " (${parts.joinToString(", ")})"
}

private fun stamp(m: Message, skewMs: Long): String =
    if (!m.hasCreatedAt()) "" else DateFormat.getDateTimeInstance(DateFormat.SHORT, DateFormat.SHORT).format(Date(m.createdAt.toMillis() - skewMs))

/** The user's reply to a plan (approve it, or ask for changes) or a question (answer it): all go to the author. */
@Composable
fun AnswerForm(runtime: HostRuntime, m: Message) {
    val author = m.from.id
    val isPlan = m.type == MessageType.MESSAGE_TYPE_PLAN
    val box = rememberTextFieldState()
    val text = box.text.toString()
    var busy by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf<String?>(null) }
    val scope = rememberCoroutineScope()
    fun run(block: suspend () -> Unit) {
        if (busy) return
        busy = true; error = null
        scope.launch {
            try { block(); box.clearText() } catch (e: kotlinx.coroutines.CancellationException) { throw e } catch (e: Exception) { error = refusal(dev.agentmesh.android.chat.say(e)) }
            busy = false
        }
    }
    val planner by remember(runtime, author) {
        runtime.state.map { if (isPlan) plannerOf(it.agents[author]) else null }.distinctUntilChanged()
    }.collectAsState(initial = if (isPlan) plannerOf(runtime.state.value.agents[author]) else null)
    // What carries the plan out, from the model changer: the CLI ("" the planner's own), a model and an effort ("" the automatic pick).
    var cli by rememberSaveable(m.id) { mutableStateOf("") }
    var model by rememberSaveable(m.id) { mutableStateOf("") }
    var effort by rememberSaveable(m.id) { mutableStateOf("") }
    var picking by remember { mutableStateOf(false) }
    val clis = planner?.let { rememberModelChoices(runtime, agent = it.id) }
    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
        MarkdownField(box, Modifier.fillMaxWidth(), tag = "answer", placeholder = if (isPlan) "What should change?" else "Your answer", minLines = 2, shape = RoundedCornerShape(12.dp))
        if (isPlan) Text("To approve, leave this empty.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            if (isPlan) {
                // Typed changes are not an approval: they go with Request changes.
                Button(enabled = !busy && text.isBlank(), onClick = {
                    val p = planner
                    if (p == null) run { runtime.approve(author, m.id) }
                    else {
                        val kind = cli.ifEmpty { p.kind }
                        val pick = approvePick(p, kind, model, effort, clis?.firstOrNull { it.kind == kind })
                        run { runtime.approve(author, m.id, pick.tier, if (kind == p.kind) "" else kind, pick.model, pick.effort, pick.keepModel) }
                    }
                }) { Text("Approve") }
                OutlinedButton(enabled = !busy && text.isNotBlank(), onClick = { run { runtime.requestChanges(author, text, m.id) } }) { Text("Request changes") }
            } else {
                Button(enabled = !busy && text.isNotBlank(), onClick = { run { runtime.answer(author, text, m.id) } }) { Text("Send answer") }
            }
        }
        // A refusal sits by the buttons it answers, above the picks that may fix it.
        error?.let { Text(it, Modifier.testTag("answer-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall) }
        planner?.let { p ->
            val kind = cli.ifEmpty { p.kind }
            val auto = clis?.firstOrNull { it.kind == kind }?.default
            // What carries the plan out: the same model changer as the composer's, its "Automatic" the execution tier's pick.
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                Text("Carried out on", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                DraftModelChip(kind, model, effort, defaultModel = auto?.model.orEmpty(), defaultEffort = auto?.effort.orEmpty(), modifier = Modifier.testTag("approve-model")) { picking = true }
            }
            if (picking) ModelSheet(
                title = "Carry the plan out on", note = "Automatic is its execution tier's pick; another CLI hands the plan to a new worker there.",
                clis = clis, kind = kind, model = model, effort = effort, automatic = true, enabled = !busy, error = "", offline = false,
                onModel = { k, mm -> if (k != kind) effort = ""; cli = k; model = mm; picking = false },
                onEffort = { e -> effort = e; picking = false },
                onDismiss = { picking = false },
            )
        }
    }
}

/** The host's refusal of an Approve that names no execution tier, as the user reads it; any other refusal in its own words. */
private fun refusal(said: String): String = if ("execution tier" in said && "read its plan first" in said) "Pick what this plan runs on, then approve." else said
