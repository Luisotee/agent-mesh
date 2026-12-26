package dev.agentmesh.android.ui.chat

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.SegmentedButton
import androidx.compose.material3.SegmentedButtonDefaults
import androidx.compose.material3.SingleChoiceSegmentedButtonRow
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.SwitchDefaults
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.MutableState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.text.withStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import com.connectrpc.Code
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.Block
import dev.agentmesh.android.chat.messageTime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.lang.en
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tn
import dev.agentmesh.android.lang.tr
import dev.agentmesh.android.net.ApiException
import dev.agentmesh.android.store.toMillis
import dev.agentmesh.android.ui.LocalTone
import dev.agentmesh.android.ui.Lucide
import dev.agentmesh.android.ui.SkeletonLines
import dev.agentmesh.android.ui.rail
import dev.agentmesh.android.derive.shortName
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.PreviewRewindResponse
import dev.agentmesh.gen.agentmesh.v1.Rewind
import dev.agentmesh.gen.agentmesh.v1.RewindFile
import dev.agentmesh.gen.agentmesh.v1.RewindWhat
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch

/** What the card may offer, and what the host says of going back there: nothing yet, its answer, or why it has none. */
data class Preview(val value: PreviewRewindResponse? = null, val error: String = "") {
    private val talkOk = value == null || value.conversationUnavailable.isEmpty()
    private val filesOk = value != null && value.filesUnavailable.isEmpty()
    fun allows(what: RewindWhat) = when (what) {
        RewindWhat.REWIND_WHAT_FILES -> filesOk
        RewindWhat.REWIND_WHAT_BOTH -> talkOk && filesOk
        else -> talkOk
    }
}

private val CHOICES = listOf(RewindWhat.REWIND_WHAT_CONVERSATION to en("Conversation"), RewindWhat.REWIND_WHAT_FILES to en("Files"), RewindWhat.REWIND_WHAT_BOTH to en("Both"))

/** A line across the chat in the project's colour. */
@Composable
fun MarkedLine(modifier: Modifier = Modifier, content: @Composable () -> Unit) {
    val tone = LocalTone.current.color
    Row(modifier.fillMaxWidth().padding(vertical = 6.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(12.dp)) {
        Box(Modifier.weight(1f).height(1.5.dp).background(tone))
        content()
        Box(Modifier.weight(1f).height(1.5.dp).background(tone))
    }
}

/** "You went back here", with the way back. */
@Composable
fun WentBack(runtime: HostRuntime, rewind: Rewind, skewMs: Long, now: Long, scope: CoroutineScope, note: (String) -> Unit, onDone: () -> Unit) {
    var busy by remember(rewind.id) { mutableStateOf(false) }
    val at = messageTime(rewind.time.toMillis() - skewMs, now)
    val says = if (rewind.what == RewindWhat.REWIND_WHAT_FILES) t("Files went back to before {before}, at {when}", "before" to messageTime(rewind.at.toMillis() - skewMs, now), "when" to at) else t("You went back here at {when}", "when" to at)
    // What can't come back of it, and whether anything can.
    val stuck = rewind.undoUnavailable.isNotEmpty()
    Column(Modifier.fillMaxWidth().testTag("went-back"), horizontalAlignment = Alignment.CenterHorizontally) {
        MarkedLine {
            Text(
                says + if (rewind.files > 0) ", " + tn("{n} file", "{n} files", rewind.files) else "",
                Modifier.widthIn(max = 300.dp), style = MaterialTheme.typography.labelMedium, fontWeight = FontWeight.Bold,
                color = MaterialTheme.colorScheme.onSurfaceVariant, textAlign = TextAlign.Center,
            )
        }
        if (stuck) Text(rewind.undoUnavailable, style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant, textAlign = TextAlign.Center)
        if (!stuck || rewind.files > 0) TextButton(
            enabled = !busy, modifier = Modifier.testTag("put-back"),
            onClick = {
                busy = true
                scope.launch {
                    try {
                        val res = runtime.connectedApi().undoRewind(rewind.agentId, rewind.id)
                        if (res.leftCount > 0) note(t("Left as they are: {files}", "files" to res.leftList.joinToString()))
                        onDone()
                    } catch (e: CancellationException) {
                        throw e
                    } catch (e: Exception) {
                        note(say(e))
                    } finally {
                        busy = false
                    }
                }
            },
        ) { Text(if (stuck) t("Put files back") else t("Put it back")) }
    }
}

/**
 * The card that takes the message box's place: what going back to before [chosen] would change, and the choice.
 * [onText] gets the message that comes back to the box.
 */
@Composable
fun GoBackCard(
    runtime: HostRuntime, agent: Agent, connected: Boolean,
    /** How many of the user's messages go, [chosen] counted. */
    gone: Int,
    chosen: Block.User, preview: Preview?, onPreview: (Preview?) -> Unit,
    what: RewindWhat, onWhat: (RewindWhat) -> Unit,
    rewinding: MutableState<Boolean>, skewMs: Long, now: Long, scope: CoroutineScope,
    onText: (String) -> Unit, note: (String) -> Unit, onClose: () -> Unit, onDone: () -> Unit, openTerminal: () -> Unit,
) {
    var include by remember(chosen.id) { mutableStateOf(false) }
    var listed by remember(chosen.id) { mutableStateOf(false) }
    var busy by rewinding
    var failed by remember(chosen.id) { mutableStateOf("") }
    val entry = chosen.entry
    val at = if (entry.hasTime()) entry.time else null
    // Asked again once the agent did more: what would go is never older than what is shown.
    LaunchedEffect(chosen.id, connected, agent.state, gone) {
        if (!connected) return@LaunchedEffect
        onPreview(
            try {
                Preview(runtime.connectedApi().previewRewind(agent.id, entry.id, at))
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                Preview(error = say(e))
            },
        )
    }
    val p = preview?.value
    LaunchedEffect(preview, what) {
        if (preview != null && !preview.allows(what)) onWhat(if (preview.allows(RewindWhat.REWIND_WHAT_FILES)) RewindWhat.REWIND_WHAT_FILES else RewindWhat.REWIND_WHAT_CONVERSATION)
    }
    val allowed = preview?.allows(what) == true
    val talks = what != RewindWhat.REWIND_WHAT_FILES
    val files = what != RewindWhat.REWIND_WHAT_CONVERSATION
    val working = agent.terminalId.isNotEmpty() && agent.adoptedPid == 0 &&
        (agent.state == AgentState.AGENT_STATE_WORKING || agent.state == AgentState.AGENT_STATE_UNKNOWN || agent.state == AgentState.AGENT_STATE_NEEDS_INPUT)
    val lead = agent.parentId.isEmpty()
    val time = if (chosen.at > 0) messageTime(chosen.at - skewMs, now) else ""

    fun confirm() {
        busy = true
        failed = ""
        scope.launch {
            var sent = false
            // A refusal changed nothing; any other failure of the rewind itself may have stopped partway.
            fun refusal(e: Exception) = (e as? ApiException)?.code == Code.FAILED_PRECONDITION
            try {
                val api = runtime.connectedApi()
                if (working && !api.interruptAgent(agent.id)) error(t("Esc is sent, but it hasn't stopped yet: see its terminal."))
                sent = true
                // The host may hear of a turn's end a moment after it stopped.
                var tries = if (working) 3 else 1
                while (true) {
                    try {
                        val kept = if (include && files) p?.keptList?.map { it.path }.orEmpty() else emptyList()
                        val res = api.rewindAgent(agent.id, entry.id, what, at, kept)
                        if (res.text.isNotEmpty()) onText(res.text)
                        if (res.leftCount > 0) note(t("Left as they are: {files}", "files" to res.leftList.joinToString()))
                        busy = false
                        onClose()
                        onDone()
                        return@launch
                    } catch (e: CancellationException) {
                        throw e
                    } catch (e: Exception) {
                        if (--tries == 0 || !refusal(e)) throw e
                        delay(1_000)
                    }
                }
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                busy = false
                if (!sent || refusal(e)) {
                    failed = say(e)
                } else {
                    // Said outside the card: its message may be gone, and "Put it back" is what the chat shows next.
                    note(say(e))
                    onClose()
                    onDone()
                }
            }
        }
    }

    val muted = MaterialTheme.colorScheme.onSurfaceVariant
    val body = MaterialTheme.typography.bodyMedium
    Surface(
        shape = RoundedCornerShape(22.dp), color = rail.field, border = BorderStroke(1.5.dp, LocalTone.current.color),
        modifier = Modifier.fillMaxWidth().padding(horizontal = 12.dp).padding(bottom = 10.dp).testTag("go-back"),
    ) {
        // The choice scrolls where it is taller than its share of the screen; the buttons stay.
        Column(Modifier.heightIn(max = (LocalConfiguration.current.screenHeightDp * 0.55f).dp).padding(14.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
            Column(Modifier.weight(1f, fill = false).verticalScroll(rememberScrollState()), verticalArrangement = Arrangement.spacedBy(10.dp)) {
                SingleChoiceSegmentedButtonRow(Modifier.fillMaxWidth()) {
                    CHOICES.forEachIndexed { i, (w, label) ->
                        SegmentedButton(
                            selected = w == what, onClick = { onWhat(w) }, enabled = !busy && preview?.allows(w) == true,
                            shape = SegmentedButtonDefaults.itemShape(i, CHOICES.size), modifier = Modifier.testTag("go-back-${label.lowercase()}"), icon = {},
                            colors = SegmentedButtonDefaults.colors(activeContainerColor = MaterialTheme.colorScheme.onSurface, activeContentColor = MaterialTheme.colorScheme.surface),
                        ) { Text(tr(label), maxLines = 1) }
                    }
                }
                if (time.isNotEmpty()) Text(t("Back to before your {time} message", "time" to time), style = MaterialTheme.typography.labelMedium, color = muted)
                if (preview == null) SkeletonLines(t("Looking at what would change"), Modifier.fillMaxWidth(), lines = 2)
                if (preview?.error?.isNotEmpty() == true) Amber(t("What would change can't be shown: {why}", "why" to preview.error))
                if (p != null && p.conversationUnavailable.isNotEmpty()) {
                    Text(t("Conversation: {why}.", "why" to p.conversationUnavailable), style = body, color = muted)
                    TextButton(onClick = { onClose(); openTerminal() }) {
                        Icon(Lucide.SquareTerminal, null, Modifier.size(18.dp))
                        Spacer(Modifier.width(8.dp))
                        Text(t("Open its terminal"))
                    }
                }
                if (p != null && p.filesUnavailable.isNotEmpty()) Amber(t("Files stay as they are: {why}.", "why" to p.filesUnavailable))
                if (p != null && talks) {
                    Said(
                        if (gone <= 1) t("Your message and the replies to it go.") else tn("{n} of your messages and the replies go.", "{n} of your messages and the replies go.", gone),
                        if (gone <= 1 || time.isEmpty()) t("It returns to the box.") else t("The {time} one returns to the box.", "time" to time),
                    )
                }
                if (p != null && files && p.filesUnavailable.isEmpty()) {
                    Files(p, include, { include = it }, listed, { listed = !listed }, lead, !busy)
                }
                if (p != null && p.approximate && files && p.filesUnavailable.isEmpty()) {
                    Text(t("Nothing was recorded as that message was sent: files go back to how the turn before left them."), style = MaterialTheme.typography.labelMedium, color = muted)
                }
                val stays = p?.let { stays(it, files, runtime.state.value.let { s -> s.agents.values.filter { a -> a.runId == agent.runId || s.runs[a.runId]?.leadId == agent.id } }) }.orEmpty()
                if (stays.isNotEmpty()) Said(t("Stays:"), stays)
                if (working) Said(if (lead) t("This lead is working.") else t("This agent is working."), t("Going back ends its turn first."))
            }
            if (failed.isNotEmpty()) Amber(failed)
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                Icon(Lucide.History, null, Modifier.size(16.dp), tint = muted)
                Text(
                    if (talks && p?.conversationForGood == true) t("OpenCode 1 can't bring the conversation back: only /redo in its terminal.") else t("You can put it back afterwards."),
                    style = MaterialTheme.typography.labelMedium, color = muted,
                )
            }
            Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(8.dp, Alignment.End), verticalAlignment = Alignment.CenterVertically) {
                TextButton(onClick = onClose, enabled = !busy) { Text(t("Cancel"), color = muted) }
                Button(onClick = ::confirm, enabled = !busy && allowed && connected, modifier = Modifier.testTag("go-back-confirm")) {
                    Text(if (busy) t("Going back…") else if (working) t("Stop and go back") else t("Go back"))
                }
            }
        }
    }
}

@Composable
private fun Said(what: String, rest: String) {
    val muted = MaterialTheme.colorScheme.onSurfaceVariant
    Text(
        buildAnnotatedString {
            withStyle(SpanStyle(fontWeight = FontWeight.Bold)) { append(what) }
            append(" ")
            withStyle(SpanStyle(color = muted)) { append(rest) }
        },
        style = MaterialTheme.typography.bodyMedium,
    )
}

@Composable
private fun Amber(text: String) = Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
    Icon(Lucide.TriangleAlert, null, Modifier.size(16.dp), tint = rail.needText)
    Text(text, style = MaterialTheme.typography.bodyMedium, color = rail.needText)
}

@Composable
private fun Lines(added: Int, removed: Int) {
    val states = dev.agentmesh.android.ui.LocalMeshTheme.current.states
    Row(horizontalArrangement = Arrangement.spacedBy(6.dp)) {
        Text("+$added", style = MaterialTheme.typography.labelLarge, color = states.done, fontWeight = FontWeight.Bold)
        Text("\u2212$removed", style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.error, fontWeight = FontWeight.Bold)
    }
}

/** How many files go back, the list of them, and those kept for having changed outside the agent's turns. */
@Composable
private fun Files(p: PreviewRewindResponse, include: Boolean, onInclude: (Boolean) -> Unit, listed: Boolean, onListed: () -> Unit, lead: Boolean, enabled: Boolean) {
    val back: List<RewindFile> = if (include) p.filesList + p.keptList else p.filesList
    if (back.isEmpty()) {
        Text(t("No file changed since then."), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
    } else {
        Column {
            Row(Modifier.clickable(onClick = onListed).heightIn(min = 48.dp).testTag("go-back-files-count"), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                Text(tn("{n} file goes back", "{n} files go back", back.size), style = MaterialTheme.typography.bodyMedium, fontWeight = FontWeight.Bold)
                Lines(back.sumOf { it.added }, back.sumOf { it.removed })
                Icon(if (listed) Lucide.ChevronDown else Lucide.ChevronRight, if (listed) t("Hide the files") else t("Show the files"), Modifier.size(16.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            if (listed) back.forEach { f ->
                Row(Modifier.fillMaxWidth().padding(vertical = 2.dp), horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                    Text(if (f.created) t("{path} (removed)", "path" to f.path) else if (f.deleted) t("{path} (brought back)", "path" to f.path) else f.path, Modifier.weight(1f), style = dev.agentmesh.android.ui.MonoSmall)
                    if (f.binary) Text(t("binary"), style = dev.agentmesh.android.ui.MonoSmall, color = MaterialTheme.colorScheme.onSurfaceVariant) else Lines(f.added, f.removed)
                }
            }
        }
    }
    if (p.keptCount > 0) {
        val one = p.keptCount == 1
        val changed = if (one) {
            val path = p.getKept(0).path
            if (lead) t("{path} was also changed outside this lead’s turns.", "path" to path) else t("{path} was also changed outside this agent’s turns.", "path" to path)
        } else if (lead) {
            tn("{n} files were also changed outside this lead’s turns.", "{n} files were also changed outside this lead’s turns.", p.keptCount)
        } else {
            tn("{n} files were also changed outside this agent’s turns.", "{n} files were also changed outside this agent’s turns.", p.keptCount)
        }
        val then = if (include) { if (one) t("It goes back too.") else t("They go back too.") } else if (one) t("It is kept as it is.") else t("They are kept as they are.")
        Surface(shape = RoundedCornerShape(14.dp), color = rail.need.copy(alpha = 0.14f), modifier = Modifier.fillMaxWidth()) {
            Row(Modifier.padding(horizontal = 12.dp, vertical = 8.dp), horizontalArrangement = Arrangement.spacedBy(10.dp), verticalAlignment = Alignment.CenterVertically) {
                Box(Modifier.weight(1f)) { Amber("$changed $then") }
                Column(horizontalAlignment = Alignment.CenterHorizontally) {
                    Text(t("Include"), style = MaterialTheme.typography.labelMedium, color = rail.needText)
                    Switch(
                        checked = include, onCheckedChange = onInclude, enabled = enabled, modifier = Modifier.testTag("go-back-include"),
                        colors = SwitchDefaults.colors(uncheckedThumbColor = rail.needText, uncheckedBorderColor = rail.needText, uncheckedTrackColor = rail.field),
                    )
                }
            }
        }
    }
}

/** What going back leaves as it is. */
private fun stays(p: PreviewRewindResponse, files: Boolean, agents: Collection<Agent>): String = buildList {
    // The host answers with agent names: they are said as the lists say them, each once.
    fun said(names: List<String>) = names.joinToString { n -> agents.firstOrNull { it.name == n }?.let(::shortName) ?: n }
    val sentTo = p.sentToList.filter { it !in p.workersList }
    if (p.commits > 0) add(
        if (p.commitsPushed > 0) tn("{n} commit ({pushed} pushed)", "{n} commits ({pushed} pushed)", p.commits, "pushed" to p.commitsPushed)
        else tn("{n} commit", "{n} commits", p.commits),
    )
    if (sentTo.isNotEmpty()) add(t("what it sent to {names}", "names" to said(sentTo)))
    if (p.workersCount > 0) add(t("the workers it started ({names})", "names" to said(p.workersList)))
    if (files) add(t("ignored files such as .env"))
}.joinToString().let { if (it.isEmpty()) it else "$it." }
