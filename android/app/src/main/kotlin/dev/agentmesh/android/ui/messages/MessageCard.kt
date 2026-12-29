package dev.agentmesh.android.ui.messages

import dev.agentmesh.gen.agentmesh.v1.ActorClass
import dev.agentmesh.android.ui.motionSize
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.runtime.collectAsState
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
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
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.derive.cliRefusal
import dev.agentmesh.android.derive.keptEffort
import dev.agentmesh.android.derive.modelLabel
import dev.agentmesh.android.derive.approvePick
import dev.agentmesh.android.derive.isLead
import dev.agentmesh.android.derive.plannerOf
import dev.agentmesh.android.derive.shortName
import dev.agentmesh.android.ui.DraftModelChip
import dev.agentmesh.android.ui.Lucide
import dev.agentmesh.android.ui.ModelSheet
import dev.agentmesh.android.ui.fixCliOn
import dev.agentmesh.android.ui.rail
import dev.agentmesh.android.ui.rememberModelChoices
import dev.agentmesh.android.store.toMillis
import dev.agentmesh.android.ui.stateColors
import dev.agentmesh.gen.agentmesh.v1.Message
import dev.agentmesh.gen.agentmesh.v1.MessageType
import kotlinx.coroutines.launch
import java.text.DateFormat
import java.util.Date
import dev.agentmesh.android.lang.en
import dev.agentmesh.android.lang.languageLocale
import dev.agentmesh.android.lang.t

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

/** Why a lead's question needs the user, and how the run goes on without the answer; null for one that says neither. */
fun askedWhy(m: Message): String? {
    val only = when (m.only) {
        "hands" -> t("Only you can do this.")
        "brake" -> t("You asked to decide this.")
        "outward" -> t("Public or can't be undone.")
        "refusal" -> t("You may have refused this.")
        "choice" -> t("Your choice.")
        else -> null
    }
    return listOfNotNull(only, m.default.ifEmpty { null }?.let { t("Without an answer: {answer}", "answer" to it) }, m.meanwhile.ifEmpty { null }?.let { t("Meanwhile: {what}", "what" to it) })
        .joinToString(" ").ifEmpty { null }
}

/** "Sent App window a task", "Windows check sent a plan": a message between agents, in words. */
fun messageWords(m: Message, viewing: String, name: (id: String, name: String) -> String): String {
    val mine = m.from.id == viewing
    val who = if (mine) name(m.toId, m.toName) else name(m.from.id, m.from.name)
    // A device is the user's own: its name ("local") says nothing to them.
    if (!mine && m.from.class_ == ActorClass.ACTOR_CLASS_DEVICE) return when (m.type) {
        MessageType.MESSAGE_TYPE_ANSWER -> t("You answered")
        MessageType.MESSAGE_TYPE_TASK -> t("You sent a task")
        MessageType.MESSAGE_TYPE_PLAN -> t("You sent a plan")
        MessageType.MESSAGE_TYPE_QUESTION -> t("You sent a question")
        else -> t("You sent a message")
    }
    return when (m.type) {
        MessageType.MESSAGE_TYPE_ANSWER -> if (mine) t("Answered {who}", "who" to who) else t("{who} answered", "who" to who)
        MessageType.MESSAGE_TYPE_DONE -> if (mine) t("Reported to {who}", "who" to who) else t("{who} is done", "who" to who)
        MessageType.MESSAGE_TYPE_FAILED -> if (mine) t("Told {who} it failed", "who" to who) else t("{who} failed", "who" to who)
        MessageType.MESSAGE_TYPE_WAIT -> if (mine) t("Told {who} it is waiting", "who" to who) else t("{who} is waiting", "who" to who)
        MessageType.MESSAGE_TYPE_INFO, MessageType.MESSAGE_TYPE_NOTIFY -> if (mine) t("Told {who}", "who" to who) else t("Word from {who}", "who" to who)
        MessageType.MESSAGE_TYPE_TASK -> if (mine) t("Sent {who} a task", "who" to who) else t("{who} sent a task", "who" to who)
        MessageType.MESSAGE_TYPE_PLAN -> if (mine) t("Sent {who} a plan", "who" to who) else t("{who} sent a plan", "who" to who)
        MessageType.MESSAGE_TYPE_QUESTION -> if (mine) t("Sent {who} a question", "who" to who) else t("{who} sent a question", "who" to who)
        else -> if (mine) t("Sent {who} a message", "who" to who) else t("{who} sent a message", "who" to who)
    }
}

/**
 * A message of the mesh in the chat: one that waits for the user is a card with its answers; the others are the agents'
 * own talk, a line that opens.
 */
@Composable
fun MessageCard(runtime: HostRuntime, m: Message, viewing: String, open: Boolean, skewMs: Long, canAnswer: Boolean = true) {
    val agents = remember(m.id) { runtime.state.value.agents }
    fun name(id: String, said: String): String = agents[id]?.let { if (isLead(it)) t("the lead") else shortName(it) } ?: said.ifEmpty { if (id == "user") t("you") else id }
    // Which model goes on after a usage limit: a line, with nothing in it to open.
    if (m.tookOver.isNotEmpty()) {
        val quiet = MaterialTheme.colorScheme.onSurfaceVariant
        Row(Modifier.fillMaxWidth().padding(vertical = 6.dp).testTag("took-over"), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            Icon(Lucide.Info, null, Modifier.size(16.dp), tint = quiet)
            Text(
                if (m.limitModel == m.tookOver) t("The limit is over: {model} goes on.", "model" to modelLabel(m.tookOver))
                else t("{was} was at its limit. {model} took over.", "was" to modelLabel(m.limitModel), "model" to modelLabel(m.tookOver)),
                style = MaterialTheme.typography.bodyMedium, color = quiet,
            )
        }
        return
    }
    var expanded by rememberSaveable(m.id) { mutableStateOf(false) }
    val long = isLong(m.body)
    if (open) {
        val from = agents[m.from.id]
        val who = name(m.from.id, m.from.name).replaceFirstChar { it.uppercase() }
        AskShell(from, if (m.type == MessageType.MESSAGE_TYPE_PLAN) t("{who} has a plan", "who" to who) else t("{who} asks", "who" to who), "message") {
            MarkdownText(if (long && !expanded) preview(m.body) else m.body)
            if (long) TextButton(onClick = { expanded = !expanded }) { Text(if (expanded) t("Show less") else t("Show all")) }
            askedWhy(m)?.let { Text(it, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant) }
            if (canAnswer) AnswerForm(runtime, m)
        }
        return
    }
    Column(Modifier.fillMaxWidth().motionSize().testTag("message")) {
        val icon = when (m.type) {
            MessageType.MESSAGE_TYPE_TASK -> Lucide.Wrench
            MessageType.MESSAGE_TYPE_PLAN -> Lucide.ListChecks
            MessageType.MESSAGE_TYPE_DONE -> Lucide.CircleCheck
            MessageType.MESSAGE_TYPE_FAILED -> Lucide.CircleX
            else -> Lucide.MessageSquare
        }
        val quiet = MaterialTheme.colorScheme.onSurfaceVariant
        ChatLine(icon, messageWords(m, viewing, ::name).replaceFirstChar { it.uppercase() }, expanded, { expanded = !expanded }, tint = if (m.type == MessageType.MESSAGE_TYPE_FAILED) stateColors.failed else quiet)
        if (expanded) Column(Modifier.fillMaxWidth().background(rail.field, RoundedCornerShape(18.dp)).padding(14.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
            val where = fromWhere(m)
            Text(stamp(m, skewMs) + where, style = MaterialTheme.typography.labelSmall, color = quiet)
            MarkdownText(m.body)
        }
    }
}

/** Where a sender of another run or host runs: names repeat across runs, and a foreign one says its host too. */
private fun fromWhere(m: Message): String {
    val parts = ArrayList<String>(2)
    if (m.from.runId.isNotEmpty() && m.from.runId != m.runId) parts += t("run {id}", "id" to m.from.runId)
    if (m.fromHostName.isNotEmpty()) parts += t("host {host}", "host" to m.fromHostName)
    return if (parts.isEmpty()) "" else " (${parts.joinToString(", ")})"
}

private fun stamp(m: Message, skewMs: Long): String =
    if (!m.hasCreatedAt()) "" else DateFormat.getDateTimeInstance(DateFormat.SHORT, DateFormat.SHORT, languageLocale()).format(Date(m.createdAt.toMillis() - skewMs))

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
    // The one CLI that can carry it out, when there is no choice: it need not be the planner's.
    val only = clis?.filter { cliRefusal(it) == null }?.singleOrNull()?.kind
    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
        MarkdownField(box, Modifier.fillMaxWidth(), tag = "answer", placeholder = if (isPlan) t("What should change?") else t("Your answer"), minLines = 1, shape = RoundedCornerShape(24.dp))
        AskButtons {
            if (isPlan) {
                // Typed changes are not an approval: they go with Send changes.
                AskButton(t("Approve"), text.isBlank(), {
                    val p = planner
                    if (p == null) run { runtime.approve(author, m.id) }
                    else {
                        val kind = cli.ifEmpty { only ?: p.kind }
                        val pick = approvePick(p, kind, model, effort, clis?.firstOrNull { it.kind == kind })
                        run { runtime.approve(author, m.id, pick.tier, if (kind == p.kind && (cli.isEmpty() || pick.model.isNotEmpty() || pick.keepModel)) "" else kind, pick.model, pick.effort, pick.keepModel) }
                    }
                }, Modifier.weight(1f), !busy && text.isBlank())
                AskButton(t("Send changes"), text.isNotBlank(), { run { runtime.requestChanges(author, text, m.id) } }, Modifier.weight(1f), !busy && text.isNotBlank())
            } else AskButton(t("Send"), true, { run { runtime.answer(author, text, m.id) } }, Modifier.weight(1f), !busy && text.isNotBlank())
        }
        // A refusal sits by the buttons it answers, above the picks that may fix it.
        error?.let { Text(it, Modifier.testTag("answer-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall) }
        planner?.let { p ->
            // Nothing picked: the host's ranking chooses the CLI, so no model is promised where it has more than one to choose from.
            val kind = cli.ifEmpty { only.orEmpty() }
            val auto = clis?.firstOrNull { it.kind == kind }?.default
            // What carries the plan out: the same model changer as the composer's, its "Automatic" the execution tier's pick on that CLI.
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                Text(t("Carried out on"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                DraftModelChip(kind, model, effort, defaultModel = auto?.model.orEmpty(), defaultEffort = auto?.effort.orEmpty(), modifier = Modifier.testTag("approve-model")) { picking = true }
            }
            if (picking) ModelSheet(
                title = t("Carry the plan out on"), note = "",
                clis = clis, kind = kind, model = model, effort = effort, automatic = true, enabled = !busy, error = "", offline = false,
                onFix = fixCliOn(runtime),
                onModel = { k, mm -> effort = keptEffort(clis?.firstOrNull { it.kind == k }, mm, effort); cli = k; model = mm; picking = false },
                onEffort = { e -> effort = e; picking = false },
                onDismiss = { picking = false },
            )
        }
    }
}

/** The host's refusal of an Approve that names no execution tier, as the user reads it; any other refusal in its own words. */
private fun refusal(said: String): String = if ("execution tier" in said && "read its plan first" in said) /* lang:ok: fragments of the host's error */ t("Pick what this plan runs on, then approve.") else said
