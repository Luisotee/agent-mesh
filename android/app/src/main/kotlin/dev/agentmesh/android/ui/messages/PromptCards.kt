package dev.agentmesh.android.ui.messages

import dev.agentmesh.android.ui.collectAsStateWithLifecycleCompat
import dev.agentmesh.android.store.ConnState
import dev.agentmesh.android.ui.Lucide
import androidx.compose.foundation.layout.size
import androidx.compose.material3.Icon
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.withStyle
import androidx.compose.ui.text.buildAnnotatedString
import dev.agentmesh.gen.agentmesh.v1.ActorClass
import dev.agentmesh.gen.agentmesh.v1.PermissionAnswer
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Checkbox
import androidx.compose.material3.FilterChip
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.RadioButton
import androidx.compose.material3.Text
import androidx.compose.material3.Surface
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
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.ui.unit.dp
import com.connectrpc.Code
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.Deed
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
import dev.agentmesh.android.derive.isLead
import dev.agentmesh.android.derive.pickOption
import dev.agentmesh.android.derive.shortName
import dev.agentmesh.android.derive.previewOf
import dev.agentmesh.android.derive.previewed
import dev.agentmesh.android.derive.valuesOf
import dev.agentmesh.android.derive.writeOther
import dev.agentmesh.android.ui.MonoSmall
import dev.agentmesh.android.ui.LocalTone
import dev.agentmesh.android.ui.rail
import dev.agentmesh.gen.agentmesh.v1.ElicitationField
import dev.agentmesh.gen.agentmesh.v1.ElicitationValue
import dev.agentmesh.gen.agentmesh.v1.PendingPermission
import dev.agentmesh.gen.agentmesh.v1.PermissionKind
import dev.agentmesh.gen.agentmesh.v1.PromptAnswer
import dev.agentmesh.gen.agentmesh.v1.PromptQuestion
import dev.agentmesh.android.net.ApiException
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tn
import dev.agentmesh.android.lang.tr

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
                        error = t("Already answered (at its terminal, from another device, or it ran out).")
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

@Composable
private fun cardName(runtime: HostRuntime, p: PendingPermission): String {
    val agent = remember(p.agentId) { runtime.state.value.agents[p.agentId] }
    return agent?.let { if (isLead(it)) t("Lead") else shortName(it) } ?: p.agentName
}

/** The shell of a card: who is asking, and what. */
@Composable
private fun Card(runtime: HostRuntime, p: PendingPermission, title: String, children: @Composable () -> Unit) {
    val agent = remember(p.agentId) { runtime.state.value.agents[p.agentId] }
    AskShell(agent, title, "prompt-card", children)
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

@Composable
private fun QuestionCard(runtime: HostRuntime, p: PendingPermission, canAct: Boolean) {
    var picks by remember(p.id) { mutableStateOf<Picks>(emptyMap()) }
    val d = rememberDecide(runtime, p)
    val complete = isComplete(p.questionsList, picks)
    val off = !canAct || !runtime.online() || d.busy || d.gone
    // One question with a few plain options is answered by tapping one of them.
    val quick = p.questionsList.singleOrNull()?.takeIf { !it.multiSelect && it.optionsList.size in 1..4 && !hasPreviews(it) }
    var own by rememberSaveable(p.id) { mutableStateOf(false) }
    fun send(picks: Picks) = d.send("allow", "", answersOf(p.questionsList, picks), "")
    val who = cardName(runtime, p)
    Card(runtime, p, if (p.questionsList.size == 1) t("{name} asks", "name" to who) else tn("{name} asks {n} question", "{name} asks {n} questions", p.questionsList.size, "name" to who)) {
        Column(Modifier.testTag("question-card"), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            if (quick != null) {
                AskText(quick.question)
                val short = quick.optionsList.size == 2 && quick.optionsList.all { it.label.length <= 14 && it.description.isEmpty() } && LocalDensity.current.fontScale <= 1.3f
                @Composable
                fun option(i: Int, modifier: Modifier) = quick.optionsList[i].let { o -> AskButton(o.label, i == 0, { send(pickOption(emptyMap(), quick, o.label)) }, modifier.testTag("option-0-${o.label}"), !off, o.description) }
                if (short) AskButtons { option(0, Modifier.weight(1f)); option(1, Modifier.weight(1f)) }
                else Column(verticalArrangement = Arrangement.spacedBy(8.dp)) { quick.optionsList.indices.forEach { option(it, Modifier.fillMaxWidth()) } }
                if (own) Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    OutlinedTextField(picks[quick.question]?.other.orEmpty(), { picks = writeOther(picks, quick, it) }, Modifier.weight(1f).testTag("other-0"), enabled = !off, placeholder = { Text(t("Your answer")) }, shape = RoundedCornerShape(24.dp))
                    AskButton(t("Send"), true, { send(picks) }, Modifier.testTag("prompt-answer"), complete && !off)
                }
            } else {
                p.questionsList.forEachIndexed { i, q -> Question(q, i, picks, { picks = it }, off) }
                AskButtons { AskButton(t("Send answers"), true, { send(picks) }, Modifier.weight(1f).testTag("prompt-answer"), complete && !off) }
            }
            Row {
                if (quick != null && !own) TextButton(onClick = { own = true }, enabled = !off, modifier = Modifier.testTag("answer-own")) { Text(t("Write an answer")) }
                TextButton(onClick = { d.send("deny", "The user dismissed the question without answering. Carry on without it, or ask in your reply instead." /* lang:ok: sent to the agent */, emptyList(), "") }, enabled = !off, modifier = Modifier.testTag("prompt-dismiss")) { Text(t("Dismiss")) }
            }
            AskNotes(canAct, d.error)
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
            AskText(q.question)
        }
        q.optionsList.forEach { o ->
            Row(
                Modifier.fillMaxWidth().heightIn(min = 48.dp).clickable(enabled = !disabled) { onPicks(pickOption(picks, q, o.label)) }.padding(vertical = 6.dp).testTag("option-$index-${o.label}"),
                verticalAlignment = Alignment.Top, horizontalArrangement = Arrangement.spacedBy(10.dp),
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
            enabled = !disabled, singleLine = true, placeholder = { Text(t("Another answer")) }, shape = RoundedCornerShape(24.dp),
        )
        if (hasPreviews(q)) {
            Column(Modifier.fillMaxWidth().background(MaterialTheme.colorScheme.surface, RoundedCornerShape(14.dp)).padding(12.dp).testTag("preview-$index")) {
                previewed(q, picks)?.let { Text(t("Preview: {option}", "option" to it), Modifier.padding(bottom = 4.dp), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant) }
                if (preview.isNotEmpty()) MarkdownText(preview) else Text(t("No preview for this option."), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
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
    val off = !canAct || !runtime.online() || d.busy || d.gone
    val link = e.mode == "url"
    val uri = LocalUriHandler.current
    val who = cardName(runtime, p)
    Card(runtime, p, if (link) t("{name} wants you to open a link", "name" to who) else t("{name} needs something from you", "name" to who)) {
        Column(Modifier.testTag("elicitation-card"), verticalArrangement = Arrangement.spacedBy(10.dp)) {
            AskText(e.server)
            if (e.message.isNotEmpty()) Text(e.message, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            if (link) {
                Text(e.url, Modifier.fillMaxWidth().background(MaterialTheme.colorScheme.surface, RoundedCornerShape(6.dp)).padding(8.dp), style = MonoSmall)
                @OptIn(ExperimentalLayoutApi::class)
                FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp), itemVerticalAlignment = Alignment.CenterVertically) {
                    AskButton(t("Open the link"), true, { if (e.url.startsWith("https://") || e.url.startsWith("http://")) uri.openUri(e.url) }, Modifier.testTag("elicitation-open"), !off)
                    AskButton(t("Done"), false, { d.send("allow", "", emptyList(), "") }, Modifier.testTag("elicitation-done"), !off)
                    TextButton(onClick = { d.send("deny", "", emptyList(), "") }, enabled = !off, modifier = Modifier.testTag("elicitation-decline")) { Text(t("Decline")) }
                }
            } else {
                fields.forEach { f -> FormField(f, values[f.name].orEmpty(), { v -> values = values + (f.name to v) }, off) }
                Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    AskButton(t("Accept"), true, { d.send("allow", "", emptyList(), "", valuesOf(fields, values)) }, Modifier.testTag("elicitation-accept"), isFilled(fields, values) && !off)
                    TextButton(onClick = { d.send("deny", "", emptyList(), "") }, enabled = !off, modifier = Modifier.testTag("elicitation-decline")) { Text(t("Decline")) }
                }
            }
            AskNotes(canAct, d.error)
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
    val off = !canAct || !runtime.online() || d.busy || d.gone
    val who = cardName(runtime, p)
    Card(runtime, p, t("{name} has a plan", "name" to who)) {
        Column(Modifier.testTag("plan-card"), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            // No scroll of its own inside the chat's list (a drag that began on it would be taken from the list): the
            // card grows and the conversation scrolls.
            Column(Modifier.fillMaxWidth().testTag("plan-text")) { MarkdownText(p.plan) }
            if (changing) {
                OutlinedTextField(why, { why = it }, Modifier.fillMaxWidth().testTag("plan-why"), placeholder = { Text(t("What should change?")) }, shape = RoundedCornerShape(24.dp))
                AskButtons {
                    AskButton(t("Send back"), true, { d.send("deny", why, emptyList(), "") }, Modifier.weight(1f).testTag("plan-send-back"), !off && why.isNotBlank())
                    AskButton(t("Cancel"), false, { changing = false }, Modifier.weight(1f))
                }
            } else {
                AskButtons {
                    AskButton(t("Approve"), true, { d.send("allow", "", emptyList(), mode) }, Modifier.weight(1f).testTag("plan-approve"), !off)
                    AskButton(t("Change it"), false, { changing = true }, Modifier.weight(1f).testTag("plan-changes"), !off)
                }
                @OptIn(ExperimentalLayoutApi::class)
                FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp), itemVerticalAlignment = Alignment.CenterVertically) {
                    for ((id, label) in listOf("" to t("Same mode"), "default" to t("Ask before edits"), "acceptEdits" to t("Accept edits"), "auto" to t("Auto")))
                        FilterChip(mode == id, { mode = id }, label = { Text(label) }, enabled = !off, modifier = Modifier.testTag("plan-mode-${id.ifEmpty { "same" }}"))
                }
            }
            AskNotes(canAct, d.error)
        }
    }
}

@Composable
private fun ToolCard(runtime: HostRuntime, p: PendingPermission, canAct: Boolean) {
    var denying by remember(p.id) { mutableStateOf(false) }
    var why by remember(p.id) { mutableStateOf("") }
    val d = rememberDecide(runtime, p)
    val off = !canAct || !runtime.online() || d.busy || d.gone
    val deed = Deed.of(p.tool)
    val who = cardName(runtime, p)
    Card(runtime, p, if (deed == Deed.Other) t("{name} wants to use {tool}", "name" to who, "tool" to p.tool) else deed.wants(who)) {
        Column(Modifier.testTag("tool-card"), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            if (p.summary.isNotEmpty()) Text(p.summary, Modifier.fillMaxWidth().background(MaterialTheme.colorScheme.surface, RoundedCornerShape(14.dp)).padding(12.dp), style = MonoSmall)
            if (denying) {
                OutlinedTextField(why, { why = it }, Modifier.fillMaxWidth().testTag("tool-why"), placeholder = { Text(t("Why, and what to do instead")) }, shape = RoundedCornerShape(24.dp))
                AskButtons {
                    AskButton(t("Deny"), true, { d.send("deny", why, emptyList(), "") }, Modifier.weight(1f).testTag("tool-deny-send"), !off && why.isNotBlank())
                    AskButton(t("Cancel"), false, { denying = false }, Modifier.weight(1f))
                }
            } else AskButtons {
                AskButton(t("Allow"), true, { d.send("allow", "", emptyList(), "") }, Modifier.weight(1f).testTag("tool-allow"), !off)
                AskButton(t("Deny…"), false, { denying = true }, Modifier.weight(1f).testTag("tool-deny"), !off)
            }
            AskNotes(canAct, d.error)
        }
    }
}

/** A question the agent asked, in the conversation: what it asked and what was answered (at the terminal or here). */
@Composable
fun AskedRow(call: ToolCall, waiting: Boolean) {
    val result = call.result
    val answers = remember(result, call.questions) { result?.let { answersFromResult(it.text, call.questions) }.orEmpty() }
    Column(Modifier.fillMaxWidth().padding(vertical = 4.dp).testTag("asked-row"), verticalArrangement = Arrangement.spacedBy(4.dp)) {
        call.questions.forEach { q ->
            Text(q.question, style = MaterialTheme.typography.bodyLarge, fontWeight = androidx.compose.ui.text.font.FontWeight.SemiBold)
            answers[q.question]?.let { Text(it, style = MaterialTheme.typography.bodyLarge, color = LocalTone.current.color) }
        }
        // A result in another shape says itself why there is no answer; an error is written for the agent, not the user.
        if (result != null && answers.isEmpty()) Text(if (result.isError) t("Not answered") else result.text, style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
        if (result == null) Text(if (waiting) t("Waiting for you") else t("No answer yet"), style = MaterialTheme.typography.bodySmall, color = if (waiting) rail.needText else MaterialTheme.colorScheme.onSurfaceVariant)
    }
}

/** The line a permission card leaves: who allowed or denied what, with the command it was about. */
@Composable
internal fun AnswerLine(a: PermissionAnswer, name: String) {
    val you = a.by.class_ == ActorClass.ACTOR_CLASS_DEVICE
    val allow = a.decision == "allow"
    val head = when (a.kind) {
        "question" -> if (allow) {
            if (you) t("You answered {name}", "name" to name) else t("The lead answered {name}", "name" to name)
        } else {
            if (you) t("You dismissed {name}\u2019s question", "name" to name) else t("The lead dismissed {name}\u2019s question", "name" to name)
        }
        "plan" -> when {
            name.isEmpty() && allow -> if (you) t("You approved the plan") else t("The lead approved the plan")
            name.isEmpty() -> if (you) t("You sent the plan back") else t("The lead sent the plan back")
            allow -> if (you) t("You approved {name}\u2019s plan", "name" to name) else t("The lead approved {name}\u2019s plan", "name" to name)
            else -> if (you) t("You sent {name}\u2019s plan back", "name" to name) else t("The lead sent {name}\u2019s plan back", "name" to name)
        }
        else -> when {
            name.isEmpty() && allow -> if (you) t("You allowed") else t("The lead allowed")
            name.isEmpty() -> if (you) t("You denied") else t("The lead denied")
            allow -> if (you) t("You allowed {name}", "name" to name) else t("The lead allowed {name}", "name" to name)
            else -> if (you) t("You denied {name}", "name" to name) else t("The lead denied {name}", "name" to name)
        }
    }
    // What the app's own deny sends when nothing was typed is not the user's reason.
    val reason = a.reason.takeIf {
        it != "The user said no." /* lang:ok: sent to the agent */ &&
            it != "The user dismissed the question without answering. Carry on without it, or ask in your reply instead." /* lang:ok: sent to the agent */
    }.orEmpty()
    val text = buildAnnotatedString {
        withStyle(SpanStyle(fontWeight = FontWeight.SemiBold, color = MaterialTheme.colorScheme.onSurface)) { append(head) }
        if (a.summary.isNotEmpty()) {
            append(": ")
            withStyle(SpanStyle(fontFamily = if (a.kind == "tool") FontFamily.Monospace else null)) { append(a.summary) }
        }
        if (reason.isNotEmpty()) append("\n" + if (a.kind == "question") reason else t("\u201c{reason}\u201d", "reason" to reason))
    }
    Row(Modifier.fillMaxWidth().padding(vertical = 4.dp).testTag("answer-${a.id}"), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
        Icon(if (a.kind == "question") Lucide.MessageCircleQuestionMark else if (allow) Lucide.Check else Lucide.X, null, Modifier.padding(top = 2.dp).size(16.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant)
        Text(text, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
    }
}

/** Whether the host is reachable: what needs it is off until then, and what was typed stays. */
@Composable
private fun HostRuntime.online(): Boolean = state.collectAsStateWithLifecycleCompat().value.conn is ConnState.Ready
