package dev.agentmesh.android.ui.messages

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Button
import androidx.compose.material3.Checkbox
import androidx.compose.material3.FilterChip
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.RadioButton
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.connectrpc.Code
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.ToolCall
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.FormValues
import dev.agentmesh.android.derive.Picks
import dev.agentmesh.android.derive.answersFromResult
import dev.agentmesh.android.derive.answersOf
import dev.agentmesh.android.derive.defaultValues
import dev.agentmesh.android.derive.hasPreviews
import dev.agentmesh.android.derive.isComplete
import dev.agentmesh.android.derive.isFilled
import dev.agentmesh.android.derive.pickOption
import dev.agentmesh.android.derive.previewOf
import dev.agentmesh.android.derive.valuesOf
import dev.agentmesh.android.derive.writeOther
import dev.agentmesh.android.ui.MonoSmall
import dev.agentmesh.android.ui.stateColors
import dev.agentmesh.gen.agentmesh.v1.ElicitationField
import dev.agentmesh.gen.agentmesh.v1.ElicitationValue
import dev.agentmesh.gen.agentmesh.v1.PendingPermission
import dev.agentmesh.gen.agentmesh.v1.PermissionKind
import dev.agentmesh.gen.agentmesh.v1.PromptAnswer
import dev.agentmesh.gen.agentmesh.v1.PromptQuestion
import dev.agentmesh.android.net.ApiException
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch

/** What a card does: send the answer, drop the prompt from the list on success, say what went wrong otherwise. */
private class Decide(val busy: Boolean, val error: String, val gone: Boolean, val run: (String, String, List<PromptAnswer>, String, List<ElicitationValue>) -> Unit) {
    fun send(decision: String, why: String, answers: List<PromptAnswer>, mode: String, values: List<ElicitationValue> = emptyList()) = run(decision, why, answers, mode, values)
}

@Composable
private fun rememberDecide(runtime: HostRuntime, p: PendingPermission): Decide {
    var busy by remember(p.id) { mutableStateOf(false) }
    var error by remember(p.id) { mutableStateOf("") }
    var gone by remember(p.id) { mutableStateOf(false) }
    val scope = rememberCoroutineScope()
    val send: (String, String, List<PromptAnswer>, String, List<ElicitationValue>) -> Unit = { decision, why, answers, mode, values ->
        if (!busy && !gone) {
            busy = true
            error = ""
            scope.launch {
                try {
                    runtime.connectedApi().decidePermission(p.id, decision, why.trim(), answers, mode, values)
                    runtime.noteAnswered(p.id)
                } catch (e: CancellationException) {
                    throw e
                } catch (e: Exception) {
                    // A prompt someone else answered first (at the terminal, from another device) is not an error to retry.
                    if (e is ApiException && e.code == Code.NOT_FOUND) {
                        // The card stays with this line (every button off) until the next listing takes it away.
                        gone = true
                        error = "Already answered (at its terminal, from another device, or it ran out)."
                    } else {
                        error = say(e)
                    }
                } finally {
                    busy = false
                }
            }
        }
    }
    return Decide(busy, error, gone, send)
}

/** The shell of a card: who is asking, what, and that it waits for the user. */
@Composable
private fun Card(p: PendingPermission, title: String, children: @Composable () -> Unit) {
    Surface(
        shape = RoundedCornerShape(12.dp), color = MaterialTheme.colorScheme.surfaceContainerLow,
        modifier = Modifier.fillMaxWidth().border(1.dp, stateColors.needs, RoundedCornerShape(12.dp)).testTag("prompt-card"),
    ) {
        Column(Modifier.padding(12.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                // The title and "waiting for you" keep one line each; the agent's name takes the rest and is cut with an ellipsis.
                Text(title, style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.onSurface, maxLines = 1, softWrap = false)
                Text(p.agentName, Modifier.weight(1f), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                Text("waiting for you", style = MaterialTheme.typography.labelSmall, color = stateColors.needs, maxLines = 1, softWrap = false)
            }
            children()
        }
    }
}

/**
 * The prompts an agent waits on that only the user answers, as cards in its chat: a question (its options, an "Other"
 * write-in, previews), a plan (approve, and the mode it goes on in; or send it back with what to change), and a tool it
 * wants to run (allow, or deny with the reason it reads). The desktop's `prompt-cards.tsx`.
 */
@Composable
fun PromptCards(runtime: HostRuntime, prompts: List<PendingPermission>, canAct: Boolean) {
    if (prompts.isEmpty()) return
    Column(Modifier.fillMaxWidth().testTag("prompt-cards"), verticalArrangement = Arrangement.spacedBy(10.dp)) {
        prompts.forEach { p ->
            when (p.kind) {
                PermissionKind.PERMISSION_KIND_QUESTION -> QuestionCard(runtime, p, canAct)
                PermissionKind.PERMISSION_KIND_PLAN -> PlanCard(runtime, p, canAct)
                PermissionKind.PERMISSION_KIND_ELICITATION -> if (p.hasElicitation()) ElicitationCard(runtime, p, canAct) else ToolCard(runtime, p, canAct)
                else -> ToolCard(runtime, p, canAct)
            }
        }
    }
}

private const val READ_ONLY = "This device is read-only: answer it from another device, or at the agent's terminal."

@Composable
private fun QuestionCard(runtime: HostRuntime, p: PendingPermission, canAct: Boolean) {
    var picks by remember(p.id) { mutableStateOf<Picks>(emptyMap()) }
    val d = rememberDecide(runtime, p)
    val complete = isComplete(p.questionsList, picks)
    val off = !canAct || d.busy || d.gone
    Card(p, if (p.questionsList.size == 1) "Question" else "${p.questionsList.size} questions") {
        Column(Modifier.testTag("question-card"), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            p.questionsList.forEachIndexed { i, q -> Question(q, i, picks, { picks = it }, off) }
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                Button(onClick = { d.send("allow", "", answersOf(p.questionsList, picks), "") }, enabled = complete && !off, modifier = Modifier.testTag("prompt-answer")) { Text("Send answers") }
                TextButton(onClick = { d.send("deny", "The user dismissed the question without answering. Carry on without it, or ask in your reply instead.", emptyList(), "") }, enabled = !off, modifier = Modifier.testTag("prompt-dismiss")) { Text("Dismiss") }
            }
            if (!canAct) Text(READ_ONLY, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            if (d.error.isNotEmpty()) Text(d.error, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error)
        }
    }
}

/** One question: its header and text, its options (radio or checkbox), the "Other" row, and a preview of the option looked at. */
@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun Question(q: PromptQuestion, index: Int, picks: Picks, onPicks: (Picks) -> Unit, disabled: Boolean) {
    val pick = picks[q.question]
    val chosen = pick?.labels.orEmpty()
    val preview = previewOf(q, picks)
    Column(Modifier.testTag("question-$index"), verticalArrangement = Arrangement.spacedBy(6.dp)) {
        Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
            if (q.header.isNotEmpty()) Surface(shape = RoundedCornerShape(6.dp), color = MaterialTheme.colorScheme.surfaceContainerHigh) {
                Text(q.header, Modifier.padding(horizontal = 6.dp, vertical = 1.dp), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            Text(q.question, style = MaterialTheme.typography.bodyMedium)
        }
        q.optionsList.forEach { o ->
            Row(
                Modifier.fillMaxWidth().clickable(enabled = !disabled) { onPicks(pickOption(picks, q, o.label)) }.padding(vertical = 2.dp).testTag("option-$index-${o.label}"),
                verticalAlignment = Alignment.Top, horizontalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                if (q.multiSelect) Checkbox(chosen.contains(o.label), null, enabled = !disabled)
                else RadioButton(chosen.contains(o.label), null, enabled = !disabled)
                Column {
                    Text(o.label, style = MaterialTheme.typography.bodyMedium)
                    if (o.description.isNotEmpty()) Text(o.description, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
            }
        }
        OutlinedTextField(
            pick?.other.orEmpty(), { onPicks(writeOther(picks, q, it)) }, Modifier.fillMaxWidth().testTag("other-$index"),
            enabled = !disabled, singleLine = true, label = { Text("Other: write your own") },
        )
        if (hasPreviews(q)) {
            Column(Modifier.fillMaxWidth().background(MaterialTheme.colorScheme.surface, RoundedCornerShape(8.dp)).padding(8.dp).testTag("preview-$index")) {
                if (preview.isNotEmpty()) MarkdownText(preview) else Text("No preview for this option.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
        }
    }
}

/** An MCP server's `Elicitation`: its form (or the link it wants opened), accepted with the values or declined. */
@Composable
private fun ElicitationCard(runtime: HostRuntime, p: PendingPermission, canAct: Boolean) {
    val e = p.elicitation
    val fields = e.fieldsList
    var values by remember(p.id) { mutableStateOf<FormValues>(defaultValues(fields)) }
    val d = rememberDecide(runtime, p)
    val off = !canAct || d.busy || d.gone
    val link = e.mode == "url"
    val uri = LocalUriHandler.current
    Card(p, if (link) "Link" else "Input") {
        Column(Modifier.testTag("elicitation-card"), verticalArrangement = Arrangement.spacedBy(10.dp)) {
            Text("${e.server} asks" + if (link) " you to open a link" else " for input", style = MaterialTheme.typography.bodyMedium)
            if (e.message.isNotEmpty()) Text(e.message, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            if (link) {
                Text(e.url, Modifier.fillMaxWidth().background(MaterialTheme.colorScheme.surface, RoundedCornerShape(6.dp)).padding(8.dp), style = MonoSmall)
                @OptIn(ExperimentalLayoutApi::class)
                FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp), itemVerticalAlignment = Alignment.CenterVertically) {
                    OutlinedButton(onClick = { if (e.url.startsWith("https://") || e.url.startsWith("http://")) uri.openUri(e.url) }, enabled = !off, modifier = Modifier.testTag("elicitation-open")) { Text("Open link") }
                    Button(onClick = { d.send("allow", "", emptyList(), "") }, enabled = !off, modifier = Modifier.testTag("elicitation-done")) { Text("Done") }
                    TextButton(onClick = { d.send("deny", "", emptyList(), "") }, enabled = !off, modifier = Modifier.testTag("elicitation-decline")) { Text("Decline") }
                }
            } else {
                fields.forEach { f -> FormField(f, values[f.name].orEmpty(), { v -> values = values + (f.name to v) }, off) }
                Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    Button(onClick = { d.send("allow", "", emptyList(), "", valuesOf(fields, values)) }, enabled = isFilled(fields, values) && !off, modifier = Modifier.testTag("elicitation-accept")) { Text("Accept") }
                    TextButton(onClick = { d.send("deny", "", emptyList(), "") }, enabled = !off, modifier = Modifier.testTag("elicitation-decline")) { Text("Decline") }
                }
            }
            if (!canAct) Text(READ_ONLY, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            if (d.error.isNotEmpty()) Text(d.error, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error)
        }
    }
}

/** One field of an MCP server's form, by its schema type: text, a number, a checkbox, a choice, or choices. */
@Composable
private fun FormField(f: ElicitationField, value: List<String>, onValue: (List<String>) -> Unit, disabled: Boolean) {
    val one = value.firstOrNull().orEmpty()
    val title = if (f.required) "${f.title} *" else f.title
    Column(Modifier.testTag("field-${f.name}"), verticalArrangement = Arrangement.spacedBy(2.dp)) {
        when (f.type) {
            "boolean" -> Row(
                Modifier.fillMaxWidth().clickable(enabled = !disabled) { onValue(listOf(if (one == "true") "false" else "true")) },
                verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                Checkbox(one == "true", null, enabled = !disabled)
                Text(title, style = MaterialTheme.typography.bodyMedium)
            }
            "enum", "multi_enum" -> {
                val multi = f.type == "multi_enum"
                Text(title, style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                f.optionsList.forEach { o ->
                    val on = value.contains(o.value)
                    Row(
                        Modifier.fillMaxWidth().clickable(enabled = !disabled) {
                            onValue(if (multi) (if (on) value - o.value else value + o.value) else if (on && !f.required) emptyList() else listOf(o.value))
                        }.padding(vertical = 2.dp).testTag("choice-${f.name}-${o.value}"),
                        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        if (multi) Checkbox(on, null, enabled = !disabled) else RadioButton(on, null, enabled = !disabled)
                        Text(o.label, style = MaterialTheme.typography.bodyMedium)
                    }
                }
            }
            else -> {
                val number = f.type == "number" || f.type == "integer"
                val keyboard = when {
                    number -> KeyboardOptions(keyboardType = KeyboardType.Number)
                    f.format == "email" -> KeyboardOptions(keyboardType = KeyboardType.Email)
                    f.format == "uri" -> KeyboardOptions(keyboardType = KeyboardType.Uri)
                    else -> KeyboardOptions.Default
                }
                OutlinedTextField(
                    one, { onValue(listOf(it)) }, Modifier.fillMaxWidth().testTag("input-${f.name}"),
                    enabled = !disabled, singleLine = true, label = { Text(title) }, keyboardOptions = keyboard,
                    placeholder = if (f.format == "date-time") ({ Text("2026-12-31T09:00:00Z") }) else if (f.format == "date") ({ Text("2026-12-31") }) else null,
                )
            }
        }
        if (f.description.isNotEmpty()) Text(f.description, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
    }
}

@Composable
private fun PlanCard(runtime: HostRuntime, p: PendingPermission, canAct: Boolean) {
    var mode by remember(p.id) { mutableStateOf("") }
    var changing by remember(p.id) { mutableStateOf(false) }
    var why by remember(p.id) { mutableStateOf("") }
    val d = rememberDecide(runtime, p)
    val off = !canAct || d.busy || d.gone
    Card(p, "Plan") {
        Column(Modifier.testTag("plan-card"), verticalArrangement = Arrangement.spacedBy(8.dp)) {
            // No scroll of its own inside the chat's list (a drag that began on it would be taken from the list): the
            // card grows and the conversation scrolls.
            Column(Modifier.fillMaxWidth().border(1.dp, MaterialTheme.colorScheme.outlineVariant, RoundedCornerShape(8.dp)).padding(10.dp).testTag("plan-text")) {
                MarkdownText(p.plan)
            }
            if (changing) {
                Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                    OutlinedTextField(why, { why = it }, Modifier.weight(1f).testTag("plan-why"), singleLine = true, placeholder = { Text("What to change in the plan") })
                    Button(onClick = { d.send("deny", why, emptyList(), "") }, enabled = !off && why.isNotBlank(), modifier = Modifier.testTag("plan-send-back")) { Text("Send back") }
                    TextButton(onClick = { changing = false }) { Text("Cancel") }
                }
            } else {
                @OptIn(ExperimentalLayoutApi::class)
                FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp), itemVerticalAlignment = Alignment.CenterVertically) {
                    Button(onClick = { d.send("allow", "", emptyList(), mode) }, enabled = !off, modifier = Modifier.testTag("plan-approve")) { Text("Approve") }
                    FilterChip(mode == "", { mode = "" }, label = { Text("keep the mode") }, enabled = !off)
                    FilterChip(mode == "default", { mode = "default" }, label = { Text("then ask before each edit") }, enabled = !off)
                    FilterChip(mode == "acceptEdits", { mode = "acceptEdits" }, label = { Text("then accept edits") }, enabled = !off, modifier = Modifier.testTag("plan-mode-accept"))
                    FilterChip(mode == "auto", { mode = "auto" }, label = { Text("then use auto mode") }, enabled = !off)
                    OutlinedButton(onClick = { changing = true }, enabled = !off, modifier = Modifier.testTag("plan-changes")) { Text("Ask for changes…") }
                }
            }
            if (!canAct) Text(READ_ONLY, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            if (d.error.isNotEmpty()) Text(d.error, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error)
        }
    }
}

@Composable
private fun ToolCard(runtime: HostRuntime, p: PendingPermission, canAct: Boolean) {
    var denying by remember(p.id) { mutableStateOf(false) }
    var why by remember(p.id) { mutableStateOf("") }
    val d = rememberDecide(runtime, p)
    val off = !canAct || d.busy || d.gone
    Card(p, "Permission") {
        Column(Modifier.testTag("tool-card"), verticalArrangement = Arrangement.spacedBy(8.dp)) {
            Text("wants to use ${p.tool}", style = MaterialTheme.typography.bodyMedium)
            if (p.summary.isNotEmpty()) Text(p.summary, Modifier.fillMaxWidth().background(MaterialTheme.colorScheme.surface, RoundedCornerShape(6.dp)).padding(8.dp), style = MonoSmall)
            if (denying) {
                Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                    OutlinedTextField(why, { why = it }, Modifier.weight(1f).testTag("tool-why"), singleLine = true, placeholder = { Text("Why, and what to do instead") })
                    Button(onClick = { d.send("deny", why, emptyList(), "") }, enabled = !off && why.isNotBlank(), modifier = Modifier.testTag("tool-deny-send")) { Text("Deny") }
                    TextButton(onClick = { denying = false }) { Text("Cancel") }
                }
            } else {
                Row(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalAlignment = Alignment.CenterVertically) {
                    Button(onClick = { d.send("allow", "", emptyList(), "") }, enabled = !off, modifier = Modifier.testTag("tool-allow")) { Text("Allow") }
                    OutlinedButton(onClick = { denying = true }, enabled = !off, modifier = Modifier.testTag("tool-deny")) { Text("Deny…") }
                }
            }
            if (!canAct) Text(READ_ONLY, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            if (d.error.isNotEmpty()) Text(d.error, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error)
        }
    }
}

/** A question the agent asked, in the conversation: what it asked and what was answered (at the terminal or here). */
@Composable
fun AskedRow(call: ToolCall, waiting: Boolean) {
    val result = call.result
    val answers = remember(result, call.questions) { result?.let { answersFromResult(it.text, call.questions) }.orEmpty() }
    Column(Modifier.fillMaxWidth().border(1.dp, MaterialTheme.colorScheme.outlineVariant, RoundedCornerShape(8.dp)).padding(10.dp).testTag("asked-row"), verticalArrangement = Arrangement.spacedBy(4.dp)) {
        Text(
            (if (call.questions.size == 1) "Asked a question" else "Asked ${call.questions.size} questions") + when {
                call.result == null && waiting -> " · waiting for you"
                call.result == null -> " · no answer yet"
                else -> ""
            },
            style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
        call.questions.forEach { q ->
            Text(q.question, style = MaterialTheme.typography.bodySmall)
            answers[q.question]?.let { Text("→ $it", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant) }
        }
        if (result != null && answers.isEmpty()) Text(result.text, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
    }
}
