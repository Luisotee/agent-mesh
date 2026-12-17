package dev.agentmesh.android.ui.chat

import android.content.Context
import android.net.Uri
import android.provider.OpenableColumns
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.activity.result.PickVisualMediaRequest
import androidx.compose.foundation.content.MediaType
import androidx.compose.foundation.content.ReceiveContentListener
import androidx.compose.foundation.content.consume
import androidx.compose.foundation.content.contentReceiver
import androidx.compose.foundation.content.hasMediaType
import androidx.compose.runtime.rememberUpdatedState
import dev.agentmesh.android.chat.IMAGE_TYPES
import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.combinedClickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.gestures.scrollBy
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.text.input.TextFieldState
import androidx.compose.material.icons.filled.KeyboardArrowDown
import androidx.compose.material.icons.filled.KeyboardArrowUp
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.OutlinedTextFieldDefaults
import androidx.compose.runtime.produceState
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.input.KeyboardType
import dev.agentmesh.android.chat.Entry
import dev.agentmesh.android.chat.messageDateTime
import dev.agentmesh.android.chat.messageTime
import dev.agentmesh.android.chat.indexOfEntry
import dev.agentmesh.android.chat.reanchor
import dev.agentmesh.android.chat.unseenCount
import dev.agentmesh.android.chat.mergeTimeline
import dev.agentmesh.android.chat.quoteReply
import dev.agentmesh.android.ui.copyToClipboard
import dev.agentmesh.android.ui.messages.MessageCard
import dev.agentmesh.android.ui.messages.PromptCards
import dev.agentmesh.android.ui.messages.AskedRow
import dev.agentmesh.android.ui.LocalReducedMotion
import dev.agentmesh.android.ui.stateColors
import androidx.compose.animation.shrinkVertically
import androidx.compose.animation.expandVertically
import androidx.compose.animation.fadeOut
import androidx.compose.animation.fadeIn
import androidx.compose.animation.ExitTransition
import androidx.compose.animation.EnterTransition
import dev.agentmesh.android.ui.motionItem
import dev.agentmesh.android.ui.SkeletonLines
import dev.agentmesh.android.ui.Skeleton
import dev.agentmesh.android.ui.LocalMeshTheme
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import dev.agentmesh.android.derive.hueOf
import dev.agentmesh.android.derive.accountName
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.Send
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.alpha
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.widthIn
import androidx.compose.material.icons.filled.Add
import androidx.compose.material.icons.filled.Close
import androidx.compose.material.icons.filled.Edit
import dev.agentmesh.gen.agentmesh.v1.QueuedPrompt
import androidx.compose.ui.text.TextRange
import androidx.compose.foundation.text.input.clearText
import androidx.compose.foundation.text.input.rememberTextFieldState
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.MutableState
import androidx.compose.runtime.mutableIntStateOf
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
import androidx.compose.ui.unit.sp
import androidx.lifecycle.repeatOnLifecycle
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.Block
import dev.agentmesh.android.chat.OutState
import dev.agentmesh.android.chat.Outgoing
import dev.agentmesh.android.chat.SENT_SHOWN_MS
import dev.agentmesh.android.chat.ChatSync
import dev.agentmesh.android.chat.POLL_MS
import dev.agentmesh.android.chat.SETTLE_MS
import dev.agentmesh.android.chat.ToolCall
import dev.agentmesh.android.chat.indexOfBlock
import dev.agentmesh.android.chat.Attached
import dev.agentmesh.android.chat.attachName
import dev.agentmesh.android.chat.attachProblem
import dev.agentmesh.android.chat.attachmentsUnsupported
import dev.agentmesh.android.chat.attachBase
import dev.agentmesh.android.chat.attachRef
import dev.agentmesh.android.chat.attachedOf
import dev.agentmesh.android.chat.isImagePath
import dev.agentmesh.android.chat.complete
import dev.agentmesh.android.chat.endsSession
import dev.agentmesh.android.chat.filterCommands
import dev.agentmesh.android.chat.invoked
import dev.agentmesh.android.chat.opensDialog
import dev.agentmesh.android.chat.popupKey
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.chat.slashQuery
import dev.agentmesh.android.chat.splitRefs
import dev.agentmesh.android.chat.toBlocks
import dev.agentmesh.android.chat.toolsSummary
import dev.agentmesh.android.derive.ContextMeter
import dev.agentmesh.android.derive.contextMeter
import dev.agentmesh.android.derive.tidyDoorbell
import dev.agentmesh.android.derive.contextTone
import dev.agentmesh.android.derive.markPct
import dev.agentmesh.android.derive.sizeText
import dev.agentmesh.android.derive.statusSentence
import dev.agentmesh.android.store.HostState
import dev.agentmesh.android.net.toJson
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonPrimitive
import dev.agentmesh.android.ui.MonoSmall
import dev.agentmesh.android.ui.collectAsStateWithLifecycleCompat
import dev.agentmesh.android.ui.messages.MarkdownCache
import dev.agentmesh.android.ui.rememberChatScreenState
import dev.agentmesh.android.ui.statusLine
import dev.agentmesh.android.ui.messages.MarkdownText
import dev.agentmesh.android.ui.messages.isLong
import dev.agentmesh.android.ui.messages.preview
import dev.agentmesh.android.ui.ModelChip
import dev.agentmesh.gen.agentmesh.v1.ActorClass
import dev.agentmesh.gen.agentmesh.v1.Account
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentCommand
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.GetAgentProgressResponse
import androidx.compose.ui.input.key.Key
import androidx.compose.ui.input.key.KeyEvent
import androidx.compose.ui.input.key.KeyEventType
import androidx.compose.ui.input.key.isAltPressed
import androidx.compose.ui.input.key.isCtrlPressed
import androidx.compose.ui.input.key.isMetaPressed
import androidx.compose.ui.input.key.isShiftPressed
import androidx.compose.ui.input.key.key
import androidx.compose.ui.input.key.type
import androidx.compose.ui.text.TextRange as ComposeTextRange
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.withContext
import kotlinx.coroutines.flow.collect
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.launch

/** The CLIs whose send sends now while the agent works, until the host's settings arrive (the daemon's `app.send_now` default). */
val DEFAULT_SEND_NOW = setOf("claude", "agy")

/** Whether the primary send sends now for a [kind] while its agent works (the host's `app.send_now`): its later send queues. */
fun sendsNow(s: HostState, kind: String): Boolean {
    val list = s.settings["app.send_now"]?.value?.toJson() as? JsonArray ?: return kind in DEFAULT_SEND_NOW
    return list.any { (it as? JsonPrimitive)?.content == kind }
}

/** True for a device the host lets read but not act (it refuses a prompt, a switch or a hold). */
fun isReadOnlyDevice(s: HostState): Boolean = s.daemon?.actor?.class_ == ActorClass.ACTOR_CLASS_READ_ONLY_DEVICE

/** Why the composer is off, or empty when it is on. */
fun promptRefusal(agent: Agent, readOnly: Boolean): String = when {
    readOnly -> "This device is read-only: it can read the conversation, not type into the agent."
    agent.state == AgentState.AGENT_STATE_EXITED || agent.state == AgentState.AGENT_STATE_RETIRED || (agent.terminalId.isEmpty() && agent.adoptedPid == 0) ->
        "The agent has stopped, so there is no terminal to type into. Send it a message from its details (⋯) to bring it back."
    else -> ""
}

/**
 * The chat view of an agent: its conversation as readable blocks (what was asked, the reply as Markdown, tool calls
 * folded) with the mesh's messages to and from it as cards in their place by time, and a composer that types into the
 * same running process, as typing in its terminal does. Reads only while it is on screen.
 */
@Composable
fun ChatTab(
    runtime: HostRuntime, agentId: String, modifier: Modifier = Modifier, openTerminal: () -> Unit = {},
    draftState: TextFieldState = rememberTextFieldState(),
    /** Where a send and a take-back run: the screen's, which outlives this view (the terminal toggle leaves it), so a refusal can still put the text back. */
    actionScope: kotlinx.coroutines.CoroutineScope? = null,
    /** The files staged for this chat: held by the screen beside the draft, so the terminal toggle doesn't lose them. */
    attachments: androidx.compose.runtime.MutableState<List<Attached>> = remember { mutableStateOf(emptyList()) },
    /** Opens another agent on this screen: a run's lead that moved to another CLI hands the screen to its successor. */
    onOpenAgent: (String) -> Unit = {},
) {
    val ownScope = rememberCoroutineScope()
    val scope = actionScope ?: ownScope
    val sync = remember(runtime, agentId) { ChatSync(ownScope, runtime::api, agentId, warm = { MarkdownCache.warm(it) }) }
    DisposableEffect(sync) { onDispose { sync.stop() } }
    val screen = rememberChatScreenState(runtime, agentId)
    val agent = screen.agent ?: return
    val chat by sync.state.collectAsStateWithLifecycleCompat()
    val connected = screen.connected

    // Another conversation (a reopen, /clear): what was held is not it.
    LaunchedEffect(sync, agent.sessionId) { sync.reset() }
    LaunchedEffect(sync, agent.sessionId, connected) { if (connected) sync.sync() }
    // Read on when the agent's events say it did something (a burst is one read), and every couple of seconds while it
    // works: a reply fires no event of its own.
    // Keyed on what an event changes about the conversation, not the whole agent: an activity frame changes the agent a few
    // times a second, and each change would start the pause again.
    LaunchedEffect(sync, agent.state, agent.needsInput, agent.phase, agent.terminalId, agent.model, agent.effort) {
        if (connected && chat.loaded) {
            delay(SETTLE_MS)
            sync.sync()
        }
    }
    val working = agent.state == AgentState.AGENT_STATE_WORKING
    LaunchedEffect(sync, working, connected) {
        while (working && connected) {
            delay(POLL_MS)
            sync.sync()
        }
    }

    val blocks = remember(chat.transcript.entries) { toBlocks(chat.transcript.entries) }
    // The mesh's messages stand in the chat at their time, once any are held or the run's history has loaded: the CLI's own
    // doorbell lines stay until then (and for a closed run, whose messages are not loaded), and a reconnect, which keeps what
    // is held, does not flash them back.
    val runId = agent.runId
    val messages = screen.messages
    val messagesFailed = screen.messagesFailed
    val waitingOn = screen.waitingOn
    // The prompts this agent waits on that only the user answers: cards at the foot of the conversation.
    val prompts = screen.prompts
    // The tool calls a held prompt names, so a question's row says it is the one waiting.
    val waitingTools = remember(prompts) { prompts.mapNotNullTo(HashSet()) { it.toolUseId.ifEmpty { null } } }
    // Cards stand in for the doorbell lines only once the run's history has loaded, and stay so over a reconnect (which
    // keeps what is held): a live message before the load must not hide the older lines, nor a failed load all of them.
    val loaded = screen.loaded
    var loadedOnce by remember(runId) { mutableStateOf(false) }
    LaunchedEffect(loaded) { if (loaded) loadedOnce = true }
    val known = loaded || loadedOnce
    val whole = chat.transcript.atStart || !chat.transcript.supported
    val entries = remember(blocks, messages, known, whole, waitingOn) { mergeTimeline(blocks, if (known) messages else emptyList(), cards = known, whole = whole, keep = { it.id in waitingOn }) }
    // What was sent from here and the host has not taken yet, or has typed and the record does not show yet.
    val outbox by runtime.outbox.collectAsStateWithLifecycleCompat()
    val outgoing = remember(outbox, agentId) { outbox.filter { it.agentId == agentId } }
    val sentCount = outgoing.count { it.state == OutState.Sent }
    val sendingCount = outgoing.count { it.state == OutState.Sending }
    // A prompt the host typed is shown until the record has it (read again shortly after it was sent), and for 30 s at most.
    LaunchedEffect(blocks, chat.loaded, sentCount, sendingCount) { runtime.settleOutbox(agentId, blocks, chat.loaded) }
    LaunchedEffect(sentCount) { if (sentCount > 0) { sync.afterSend(); delay(SENT_SHOWN_MS + 500); runtime.settleOutbox(agentId, blocks, chat.loaded) } }
    // The cards' bodies are parsed ahead as well (the newest first), as the transcript's replies are by the sync.
    LaunchedEffect(messages) { MarkdownCache.warm(messages.takeLast(30).reversed().map { if (isLong(it.body)) preview(it.body) else it.body }) }
    val readOnly = screen.readOnly
    val now by produceState(System.currentTimeMillis()) { while (true) { delay(60_000); value = System.currentTimeMillis() } }
    // The user's own words are tinted with the project's identity hue (the same colour on the desktop).
    val s = MaterialTheme.colorScheme
    val hue = LocalMeshTheme.current.hues[hueOf(agent.repo) - 1]
    val bubble = remember(s, hue) { androidx.compose.ui.graphics.lerp(s.surfaceContainerHigh, hue, 0.22f) }
    val list = rememberLazyListState()
    // Follow the end while the reader is at it; keep the place when earlier entries come in above (items are keyed).
    var stick by remember { mutableStateOf(true) }
    LaunchedEffect(list) {
        androidx.compose.runtime.snapshotFlow { list.isScrollInProgress to !list.canScrollForward }.collect { (scrolling, atEnd) ->
            if (scrolling || atEnd) stick = atEnd
        }
    }
    // The end follows new entries (the last one changed, or its tool calls grew), not earlier ones coming in above: the
    // header is item 0, so the last entry is item `entries.size`.
    val last = entries.lastOrNull()
    val queued = screen.queued
    // What a take-back said (the host refused, or the prompt was already typed): here, not in the queue, which may be gone by then.
    var queueNote by remember { mutableStateOf("") }
    // The queue stands under the conversation as one more item: the end is that, when there is a queue.
    val tail = entries.size + (if (prompts.isNotEmpty()) 1 else 0) + if (queued.isNotEmpty() || outgoing.isNotEmpty()) 1 else 0
    val lastChat = entries.lastOrNull { it is Entry.Chat }
    // A tool block above a trailing card grows too: follow that as well.
    val lastTools = (lastChat as? Entry.Chat)?.block as? Block.Tools
    LaunchedEffect(last?.id, ((last as? Entry.Chat)?.block as? Block.Tools)?.calls?.size, lastTools?.calls?.size, queued.size, outgoing.size, prompts.size) {
        if (stick && tail > 0) list.scrollToItem(tail)
    }
    // A card or a block that grows after it was placed (Markdown parsed off the main thread, an answer form) keeps the end in view.
    LaunchedEffect(list) {
        // Only the last entry's own growth counts: a list scrolled elsewhere is left where it is.
        androidx.compose.runtime.snapshotFlow { list.layoutInfo.visibleItemsInfo.lastOrNull()?.takeIf { it.index == list.layoutInfo.totalItemsCount - 1 }?.size }.collect { size ->
            if (size != null && stick && !list.isScrollInProgress && list.layoutInfo.totalItemsCount > 1) list.scrollBy(1_000_000f)
        }
    }
    // "Load earlier" keeps the place: the entry that was first on screen stays where it was, whatever came in above it.
    var anchor by remember { mutableStateOf<Pair<String, Int>?>(null) }
    LaunchedEffect(entries.firstOrNull()?.id, blocks.firstOrNull()?.id) {
        val a = anchor ?: return@LaunchedEffect
        val i = indexOfEntry(entries, a.first)
        if (i >= 0) list.scrollToItem(i + 1, a.second)
        anchor = null
    }
    // A load that added nothing above (or failed) leaves no stale place behind.
    LaunchedEffect(chat.earlierBusy) { if (!chat.earlierBusy) anchor = null }
    fun loadEarlier() {
        anchor = list.layoutInfo.visibleItemsInfo.firstOrNull { it.key != "head" }?.let { (it.key as String) to -it.offset }
        stick = false
        sync.loadEarlier()
    }
    // A quoted message opens the reply with its lines marked, above what was already typed.
    // Offered only where the composer takes it (a read-only device or a stopped agent has no field to show it in).
    val quote: ((String) -> Unit)? = if (promptRefusal(agent, readOnly).isEmpty()) ({ text -> draftState.edit { val q = quoteReply(text); replace(0, 0, q); selection = TextRange(q.length) } }) else null
    // What waits to be typed: listed when the chat is shown and again when the agent's state changes (what it waits for
    // follows it) or after a snapshot, kept by the host's events in between.
    LaunchedEffect(runtime, agentId, agent.state, screen.snapshots, connected) { if (connected) runtime.refreshPrompts(agentId) }

    // What came in below while the reader was up in the history: the entries after the last one they were at the end for.
    var seenLast by remember { mutableStateOf<String?>(null) }
    // (And again when a reload took that entry away: the pill counts from the new tail, not from something that is not there.)
    LaunchedEffect(stick, last?.id) { if (stick || reanchor(entries, seenLast)) seenLast = last?.id }
    val unseen = unseenCount(entries, seenLast, stick)
    val reduced = LocalReducedMotion.current
    Column(modifier.fillMaxSize().imePadding()) {
        Box(Modifier.weight(1f).fillMaxWidth()) {
        LazyColumn(Modifier.fillMaxSize().testTag("chat"), state = list, contentPadding = PaddingValues(horizontal = 14.dp, vertical = 12.dp), verticalArrangement = Arrangement.spacedBy(14.dp)) {
            item(key = "head") {
                Column(Modifier.fillMaxWidth(), horizontalAlignment = Alignment.CenterHorizontally) {
                    if (!chat.transcript.supported) {
                        Text(
                            "The chat view reads Claude Code's record of a conversation; ${agent.kind} has none we read yet. Its terminal shows the whole of it, and what you send here is typed into it.",
                            style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, modifier = Modifier.testTag("chat-unsupported"),
                        )
                        TextButton(onClick = openTerminal) { Text("Open the terminal") }
                    } else if (!chat.loaded && chat.error.isEmpty()) {
                        SkeletonLines("Loading the conversation", Modifier.fillMaxWidth().padding(vertical = 24.dp).testTag("chat-loading"), lines = 5)
                    }
                    if (chat.error.isNotEmpty()) {
                        Row(verticalAlignment = Alignment.CenterVertically, modifier = Modifier.testTag("chat-error")) {
                            Text("Couldn't read the conversation: ${chat.error}", Modifier.weight(1f), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
                            TextButton(onClick = { sync.sync() }) { Text("Try again") }
                        }
                    }
                    if (messagesFailed) {
                        Row(verticalAlignment = Alignment.CenterVertically, modifier = Modifier.testTag("messages-failed")) {
                            Text("The mesh's messages didn't load.", Modifier.weight(1f), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
                            TextButton(onClick = runtime::reloadMessages, Modifier.testTag("reload-messages")) { Text("Try again") }
                        }
                    }
                    if (chat.loaded && chat.transcript.supported && !chat.transcript.atStart) {
                        TextButton(onClick = ::loadEarlier, enabled = !chat.earlierBusy, modifier = Modifier.testTag("load-earlier")) { Text(if (chat.earlierBusy) "Loading…" else "Load earlier") }
                    }
                    if (chat.loaded && chat.transcript.supported && entries.isEmpty()) {
                        Text("Nothing said yet.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, modifier = Modifier.padding(vertical = 24.dp))
                    }
                }
            }
            items(entries, key = { it.id }, contentType = { if (it is Entry.Card) "card" else "chat" }) { e ->
                Box(motionItem(glide = false)) {
                    Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                        when (e) {
                            is Entry.Chat -> ChatBlock(e.block, bubble, quote, running = working && e === lastChat, waitingTools = waitingTools, skewMs = screen.clockSkewMs, now = now, agentKey = "${runtime.hostId}:$agentId", fetchThumb = if (connected) ({ p -> runtime.api()?.getAttachment(agentId, p) }) else null)
                            is Entry.Card -> MessageCard(runtime, e.message, agentId, open = e.message.id in waitingOn, skewMs = screen.clockSkewMs, canAnswer = !readOnly)
                        }
                    }
                }
            }
            if (prompts.isNotEmpty()) item(key = "prompts", contentType = "prompts") { PromptCards(runtime, prompts, canAct = !readOnly) }
            if (queued.isNotEmpty() || outgoing.isNotEmpty()) item(key = "queued", contentType = "queued") { QueuedList(runtime, agentId, queued, outgoing, bubble, canTake = !readOnly, canFill = promptRefusal(agent, readOnly).isEmpty(), connected = connected, scope, draftState, attachments) { queueNote = it } }
        }
        // The reader is up in the history and the chat has moved on below: one tap goes to the end (and follows it again).
        androidx.compose.animation.AnimatedVisibility(
            unseen > 0, Modifier.align(Alignment.BottomCenter).padding(bottom = 10.dp),
            enter = if (reduced) androidx.compose.animation.EnterTransition.None else androidx.compose.animation.fadeIn() + androidx.compose.animation.slideInVertically { it / 2 },
            exit = if (reduced) androidx.compose.animation.ExitTransition.None else androidx.compose.animation.fadeOut(),
        ) {
            androidx.compose.material3.ExtendedFloatingActionButton(
                onClick = { stick = true; scope.launch { if (reduced) list.scrollToItem(tail) else list.animateScrollToItem(tail) } },
                modifier = Modifier.testTag("jump-to-latest"),
                icon = { Icon(Icons.Default.KeyboardArrowDown, null) },
                text = { Text(if (unseen == 1) "1 new" else "$unseen new") },
            )
        }
        }
        // One line under the chat, always present: an empty line of the same style sets the height at any font scale, so the
        // list above never changes size when the working detail (or a skeleton) fills the slot (the desktop's status row).
        Box(Modifier.fillMaxWidth().padding(horizontal = 16.dp)) {
            Text(" ", style = MaterialTheme.typography.bodySmall, maxLines = 1, modifier = Modifier.clearAndSetSemantics {})
            ChatStatusLine(runtime, agentId, Modifier.align(Alignment.CenterStart))
        }
        if (queueNote.isNotEmpty()) Text(queueNote, Modifier.fillMaxWidth().padding(horizontal = 16.dp).testTag("queued-error"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error)
        // Sending is following the end again, as on the desktop: the bubble just sent is in view (the tail effect scrolls to it).
        PromptComposer(runtime, agent, screen.accounts, readOnly, connected, draftState, hue, scope, attachments, onSending = { stick = true }, openTerminal = openTerminal, onOpenAgent = onOpenAgent)
    }
}

/** What a queued prompt waits for, as the host says (`QueuedPrompt.held`). */
private fun heldText(held: String): String = when (held) {
    "working" -> "Sent when it finishes its turn"
    "starting" -> "Sent once it has started"
    "at_prompt" -> "Sent once the prompt in its terminal is answered"
    "limited" -> "Sent once it is off its usage limit"
    "stopped" -> "Sent when it runs again"
    "draft" -> "Held: its input box holds a draft. Clear it in the terminal, or send this anyway"
    "typing" -> "Held: someone is typing in its terminal"
    "no_box" -> "Held: its screen shows no input box (a dialog may be open in the terminal)"
    else -> "Queued: sent when it is idle"
}

/**
 * Puts a taken-back prompt back: its words in the box (never over what was typed meanwhile, which stays above them) and
 * its `[file:]`/`[image:]` lines as the staged attachments again, not as text, as the desktop's `composerFill` does.
 */
private fun TextFieldState.fillPrompt(prompt: String, staged: androidx.compose.runtime.MutableState<List<Attached>>) {
    val (paths, words) = splitRefs(prompt)
    if (paths.isNotEmpty()) staged.value = staged.value + attachedOf(paths.distinct().filter { p -> staged.value.none { it.path == p } })
    if (words.isNotBlank()) fill(words)
}

private fun TextFieldState.fill(text: String) {
    edit {
        val cur = asCharSequence().toString()
        if (cur.isBlank()) { replace(0, length, text); selection = TextRange(text.length) }
        else { val joined = cur.trimEnd() + "\n\n" + text; replace(0, length, joined); selection = TextRange(joined.length) }
    }
}

/** The prompts that wait to be typed, under the conversation: dimmed bubbles that say what they wait for, each taken back to edit or dropped. */
@Composable
private fun QueuedList(runtime: HostRuntime, agentId: String, prompts: List<QueuedPrompt>, outgoing: List<Outgoing>, bubble: Color, canTake: Boolean, canFill: Boolean, connected: Boolean, scope: kotlinx.coroutines.CoroutineScope, draft: TextFieldState, staged: androidx.compose.runtime.MutableState<List<Attached>>, note: (String) -> Unit) {
    var busy by remember { mutableStateOf(false) }
    // A prompt the user is being asked to send over the draft in the agent's box.
    var over by remember { mutableStateOf<QueuedPrompt?>(null) }
    fun sendAnyway(p: QueuedPrompt) {
        if (busy) return
        busy = true
        note("")
        scope.launch {
            try {
                runtime.connectedApi().sendPromptAnyway(agentId, p.id, p.heldText)
                runtime.noteWithdrawn(agentId, p.id)
            } catch (e: kotlinx.coroutines.CancellationException) {
                throw e
            } catch (e: Exception) {
                note(say(e)) // the draft changed, someone types, or the agent is not at its prompt: the host says which
            } finally {
                busy = false
            }
        }
    }
    over?.let { p ->
        AlertDialog(
            onDismissRequest = { over = null },
            title = { Text("Send over the draft?") },
            text = { Text("Its input box holds this draft: \u201c${p.heldText}\u201d. Sending clears it and types your prompt instead. The draft is lost.", Modifier.testTag("send-anyway-draft")) },
            confirmButton = { TextButton(onClick = { over = null; sendAnyway(p) }, Modifier.testTag("send-anyway-confirm")) { Text("Send anyway") } },
            dismissButton = { TextButton(onClick = { over = null }) { Text("Cancel") } },
        )
    }
    fun take(p: QueuedPrompt, edit: Boolean) {
        if (busy) return
        busy = true
        note("")
        scope.launch {
            try {
                val got = runtime.connectedApi().withdrawPrompt(agentId, p.id)
                runtime.noteWithdrawn(agentId, p.id)
                // Taken back into the box. A prompt the host typed just before is no longer there to take.
                if (edit && got != null) draft.fillPrompt(got.text, staged) else if (edit) note("It was already sent.")
            } catch (e: kotlinx.coroutines.CancellationException) {
                throw e
            } catch (e: Exception) {
                // Typing it had started: it is not withdrawn, and the host says so.
                note(say(e))
            } finally {
                busy = false
            }
        }
    }
    Column(Modifier.fillMaxWidth().testTag("queued"), horizontalAlignment = Alignment.End, verticalArrangement = Arrangement.spacedBy(8.dp)) {
        prompts.forEach { p ->
            Column(Modifier.widthIn(max = 320.dp).testTag("queued-${p.id}"), horizontalAlignment = Alignment.End, verticalArrangement = Arrangement.spacedBy(2.dp)) {
                val (refs, words) = remember(p.text) { splitRefs(p.text) }
                if (refs.isNotEmpty()) RefChips(refs, Modifier.alpha(0.8f), agentKey = "${runtime.hostId}:$agentId", fetchThumb = if (connected) ({ path -> runtime.api()?.getAttachment(agentId, path) }) else null)
                if (words.isNotEmpty() || refs.isEmpty()) Text(
                    words, Modifier.clip(RoundedCornerShape(18.dp, 18.dp, 4.dp, 18.dp)).border(1.dp, MaterialTheme.colorScheme.outline.copy(alpha = 0.6f), RoundedCornerShape(18.dp, 18.dp, 4.dp, 18.dp))
                        .background(MaterialTheme.colorScheme.surfaceContainerHigh.copy(alpha = 0.5f)).padding(horizontal = 14.dp, vertical = 10.dp).alpha(0.8f),
                    style = MaterialTheme.typography.bodyLarge,
                )
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Text(heldText(p.held), Modifier.weight(1f, fill = false).testTag("queued-held"), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    if (canTake) {
                        if (p.held == "draft" && p.heldText.isNotEmpty()) TextButton(onClick = { over = p }, Modifier.testTag("queued-anyway-${p.id}")) { Text("Send anyway", style = MaterialTheme.typography.labelSmall) }
                        if (canFill) IconButton(onClick = { take(p, edit = true) }, Modifier.size(32.dp).testTag("queued-edit-${p.id}")) { Icon(Icons.Default.Edit, "Take it back to edit", Modifier.size(16.dp)) }
                        IconButton(onClick = { take(p, edit = false) }, Modifier.size(32.dp).testTag("queued-drop-${p.id}")) { Icon(Icons.Default.Close, "Take it back", Modifier.size(16.dp)) }
                    }
                }
            }
        }
        // What was just sent and is not in the host's queue: newer than all of it, so under it.
        outgoing.forEach { o -> OutgoingBubble(o, bubble, canTake, canFill, agentKey = "${runtime.hostId}:$agentId", fetchThumb = if (connected) ({ path -> runtime.api()?.getAttachment(agentId, path) }) else null, onRetry = { runtime.retryOutgoing(o.id) }, onEdit = { runtime.takeOutgoing(o.id)?.let { draft.fillPrompt(it, staged) } }, onDrop = { runtime.takeOutgoing(o.id) }) }
    }
}

/**
 * A prompt sent from here that the host has not taken yet, the way the desktop shows it ("sending…"): the user's bubble at
 * once, solid while it is on its way or typed, dashed while it waits for a connection, with what became of it under it.
 */
@Composable
private fun OutgoingBubble(o: Outgoing, bubble: Color, canTake: Boolean, canFill: Boolean, agentKey: String, fetchThumb: (suspend (String) -> ByteArray?)?, onRetry: () -> Unit, onEdit: () -> Unit, onDrop: () -> Unit) {
    val shape = RoundedCornerShape(18.dp, 18.dp, 4.dp, 18.dp)
    val failed = o.state == OutState.Failed
    val waiting = o.state == OutState.Waiting
    Column(Modifier.widthIn(max = 320.dp).testTag("outgoing-${o.state.name.lowercase()}"), horizontalAlignment = Alignment.End, verticalArrangement = Arrangement.spacedBy(2.dp)) {
        val (refs, words) = remember(o.text) { splitRefs(o.text) }
        if (refs.isNotEmpty()) RefChips(refs, Modifier.alpha(if (o.state == OutState.Sent) 1f else 0.85f), agentKey = agentKey, fetchThumb = fetchThumb)
        if (words.isNotEmpty() || refs.isEmpty()) Text(
            words,
            (if (waiting || failed) Modifier.clip(shape).border(1.dp, (if (failed) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.outline).copy(alpha = 0.7f), shape).background(MaterialTheme.colorScheme.surfaceContainerHigh.copy(alpha = 0.5f))
            else Modifier.clip(shape).background(bubble)).padding(horizontal = 14.dp, vertical = 10.dp).alpha(if (o.state == OutState.Sent) 1f else 0.85f).testTag("outgoing-text"),
            style = MaterialTheme.typography.bodyLarge,
        )
        Row(verticalAlignment = Alignment.CenterVertically) {
            Text(
                when (o.state) {
                    OutState.Sending -> "Sending\u2026"
                    OutState.Waiting -> "Not connected: sent when it is back"
                    OutState.Sent -> "Sent"
                    OutState.Failed -> "Not sent: ${o.error}"
                },
                Modifier.weight(1f, fill = false).testTag("outgoing-state"), style = MaterialTheme.typography.labelSmall,
                color = if (failed) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurfaceVariant,
            )
            if (canTake && (failed || waiting)) {
                if (failed) TextButton(onClick = onRetry, Modifier.testTag("outgoing-retry")) { Text("Retry", style = MaterialTheme.typography.labelSmall) }
                if (canFill) IconButton(onClick = onEdit, Modifier.size(32.dp).testTag("outgoing-edit")) { Icon(Icons.Default.Edit, "Take it back to edit", Modifier.size(16.dp)) }
                IconButton(onClick = onDrop, Modifier.size(32.dp).testTag("outgoing-drop")) { Icon(Icons.Default.Close, "Drop it", Modifier.size(16.dp)) }
            }
        }
    }
}

@Composable
@OptIn(ExperimentalFoundationApi::class)
private fun PromptComposer(
    runtime: HostRuntime, agent: Agent, accounts: List<Account>, readOnly: Boolean, connected: Boolean, draft: TextFieldState, hue: Color,
    scope: kotlinx.coroutines.CoroutineScope, attachmentsState: androidx.compose.runtime.MutableState<List<Attached>>,
    onSending: () -> Unit, openTerminal: () -> Unit, onOpenAgent: (String) -> Unit,
) {
    var stopping by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf("") }
    val why = promptRefusal(agent, readOnly)
    val atPrompt = agent.state == AgentState.AGENT_STATE_NEEDS_INPUT
    // Quiet for a while, a working agent shows as unknown: it may still be at work, so Stop stays. Only Claude Code's
    // interrupt key is known to the host (the desktop's Stop shows for it alone as well).
    val working = agent.state == AgentState.AGENT_STATE_WORKING || agent.state == AgentState.AGENT_STATE_UNKNOWN || atPrompt
    val canStop = agent.kind == "claude" && agent.adoptedPid == 0
    // Files the prompt names (uploaded at the pick, so Send is quick); the box may be empty when one is attached. The
    // screen holds them beside the draft, so the chat↔terminal toggle doesn't lose them.
    val attachments = attachmentsState.value
    val blank = draft.text.isBlank() && attachments.isEmpty()
    // Not at a prompt: Esc there would deny or dismiss the dialog the agent waits on, not stop a turn.
    // Not for a moment after a send either: the box is empty then, and a second tap on the same spot must not stop the turn.
    var sends by remember { mutableIntStateOf(0) }
    var justSent by remember { mutableStateOf(false) }
    // Keyed on the count, so a second send within the second restarts the wait.
    LaunchedEffect(sends) { if (sends > 0) { justSent = true; delay(1_000); justSent = false } }
    // Send now: ahead of a running turn, for the CLIs the host can do it for (all but Copilot), never at a prompt the agent waits at.
    // The host queues it itself where it can't (a draft, a start).
    val canSendNow = working && !atPrompt && agent.kind != "copilot" && agent.adoptedPid == 0 && connected && why.isEmpty() && !blank
    // For the CLIs the host lists (`app.send_now`) the send button sends now and "Later" queues; for the others "Now" sends now and the send button queues.
    val listed by remember(runtime, agent.kind) { runtime.state.map { sendsNow(it, agent.kind) }.distinctUntilChanged() }
        .collectAsStateWithLifecycleCompat(sendsNow(runtime.state.value, agent.kind))
    val nowFirst = canSendNow && listed
    // The hint in the empty box says what the send does, so it can't wait for text (nowFirst needs some).
    val nowFirstKind = working && !atPrompt && agent.kind != "copilot" && listed
    val asStop = working && !atPrompt && canStop && blank && !justSent && why.isEmpty()

    // ── Files the prompt names ──
    val context = LocalContext.current
    // How many uploads are under way: a keyboard can insert an image while a picked one is still going.
    var uploading by remember { mutableIntStateOf(0) }
    val attaching = uploading > 0
    val canAttach = why.isEmpty() && attachmentsUnsupported(agent.kind).isEmpty()
    fun attach(uris: List<Uri>) {
        if (uris.isEmpty()) return
        uploading++
        error = ""
        scope.launch {
            try {
                for (uri in uris) {
                    // The read can be a multi-MB document (from a cloud provider: a network fetch): never on the main thread.
                    val picked = withContext(Dispatchers.IO) { readPicked(context, uri) } ?: throw IllegalArgumentException("That file couldn't be read.")
                    val problem = attachProblem(picked.bytes.size.toLong())
                    if (problem.isNotEmpty()) throw IllegalArgumentException(problem)
                    val path = runtime.connectedApi().addAttachment(agent.id, attachName(picked.name, picked.type), picked.bytes)
                    if (picked.type in IMAGE_TYPES) withContext(Dispatchers.Default) { Thumbnails.keep(path, picked.bytes) }
                    attachmentsState.value = attachmentsState.value + Attached(path, picked.name)
                }
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                error = say(e)
            } finally {
                uploading--
            }
        }
    }
    val files = rememberLauncherForActivityResult(ActivityResultContracts.OpenDocument()) { uri -> attach(listOfNotNull(uri)) }
    val photos = rememberLauncherForActivityResult(ActivityResultContracts.PickVisualMedia()) { uri -> attach(listOfNotNull(uri)) }
    var attachMenu by remember { mutableStateOf(false) }
    // Images the keyboard inserts or the clipboard pastes into the box are attached, as on the desktop; text goes on to the box.
    val attachNow by rememberUpdatedState<(List<Uri>) -> Unit> { attach(it) }
    val receiver = remember {
        ReceiveContentListener { content ->
            // A copy that carries words too (a browser's, an editor's) pastes its words, as on the desktop.
            if (!content.hasMediaType(MediaType.Image) || content.hasMediaType(MediaType.PlainText)) return@ReceiveContentListener content
            val images = ArrayList<Uri>()
            val rest = content.consume { item -> item.uri?.also { images.add(it) } != null }
            attachNow(images)
            rest
        }
    }

    // ── The `/` popup: the agent's own commands, from the host ──
    var commands by remember(agent.id) { mutableStateOf(emptyList<AgentCommand>()) }
    var commandsAt by remember(agent.id) { mutableStateOf(0L) }
    var loadingCommands by remember(agent.id) { mutableStateOf(false) }
    suspend fun loadCommands() {
        if (loadingCommands) return
        if (commands.isNotEmpty() && System.currentTimeMillis() - commandsAt < 20_000) return
        loadingCommands = true
        try {
            val res = runtime.awaitApi().listAgentCommands(agent.id)
            commands = if (res.supported) res.commandsList else emptyList()
            commandsAt = System.currentTimeMillis()
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            // The next `/` asks again.
        } finally {
            loadingCommands = false
        }
    }
    LaunchedEffect(runtime, agent.id, connected) { if (connected) loadCommands() }
    val text = draft.text.toString()
    val typed = slashQuery(text, draft.selection.max)
    val items = remember(typed, commands) { typed?.let { filterCommands(commands, it) } ?: emptyList() }
    var active by remember { mutableStateOf(0) }
    LaunchedEffect(typed) { active = 0 }
    var closedFor by remember { mutableStateOf<String?>(null) }
    LaunchedEffect(typed) { if (typed != null) loadCommands() }
    val popupOpen = why.isEmpty() && typed != null && closedFor != typed && (items.isNotEmpty() || (loadingCommands && commands.isEmpty()))
    fun pick(c: AgentCommand) {
        val (value, caret) = complete(text, c)
        draft.edit { replace(0, length, value); selection = ComposeTextRange(caret) }
        active = 0
    }
    // ── Claude Code's suggested next prompt, read while the agent is idle with an empty box ──
    var suggestion by remember(agent.id) { mutableStateOf("") }
    // One dropped with Esc or its ✕ stays dropped for the idle it was read in (the desktop's `usePromptSuggestion`): the next idle shows its own.
    var dismissed by remember(agent.id) { mutableStateOf("") }
    LaunchedEffect(agent.id, agent.state) { if (agent.state != AgentState.AGENT_STATE_IDLE) dismissed = "" }
    LaunchedEffect(agent.id, agent.state, draft.text.isEmpty(), connected) {
        suggestion = ""
        if (!connected || why.isNotEmpty() || agent.kind != "claude" || agent.state != AgentState.AGENT_STATE_IDLE || !draft.text.isEmpty()) return@LaunchedEffect
        // The CLI writes it a moment after the turn ends: a few reads, the first soon.
        for (gap in listOf(800L, 1_700L, 3_500L, 6_000L)) {
            delay(gap)
            try {
                val s = runtime.awaitApi().getPromptSuggestion(agent.id)
                if (s.isNotEmpty()) { suggestion = s; break }
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                // Tried again like a read that found nothing.
            }
        }
    }
    val suggested = suggestion.isNotEmpty() && suggestion != dismissed && why.isEmpty() && draft.text.isEmpty()
    fun takeSuggestion() { draft.edit { replace(0, length, suggestion); selection = ComposeTextRange(suggestion.length) }; suggestion = "" }

    val onKey: (KeyEvent) -> Boolean = { e ->
        if (e.type != KeyEventType.KeyDown) false
        // The suggestion, in an empty box with no popup: Tab takes it, Esc drops it, as on the desktop.
        else if (!popupOpen) when {
            suggested && e.key == Key.Tab && !e.isShiftPressed && !e.isCtrlPressed && !e.isMetaPressed && !e.isAltPressed -> { takeSuggestion(); true }
            suggested && e.key == Key.Escape && !e.isCtrlPressed && !e.isMetaPressed && !e.isAltPressed -> { dismissed = suggestion; true }
            else -> false
        }
        else {
            val key = when (e.key) {
                Key.DirectionDown -> "ArrowDown"
                Key.DirectionUp -> "ArrowUp"
                Key.Tab -> "Tab"
                Key.Enter, Key.NumPadEnter -> "Enter"
                Key.Escape -> "Escape"
                else -> ""
            }
            val top = items.getOrNull(minOf(active, items.size - 1))
            val exact = top != null && (listOf(top.name) + top.aliasesList).any { it.equals(typed, ignoreCase = true) }
            when (val k = popupKey(key, e.isShiftPressed, e.isCtrlPressed || e.isMetaPressed, e.isAltPressed, active, items.size, exact)) {
                is dev.agentmesh.android.chat.PopupKey.Move -> { active = k.to; true }
                dev.agentmesh.android.chat.PopupKey.Complete -> { if (top != null) pick(top); true }
                dev.agentmesh.android.chat.PopupKey.Close -> { closedFor = typed; true }
                dev.agentmesh.android.chat.PopupKey.None -> false
            }
        }
    }

    // ── What was typed, as the host's commands read it ──
    var confirming by remember { mutableStateOf<String?>(null) }
    var confirmingNow by remember { mutableStateOf(false) }
    var commandNote by remember { mutableStateOf("") }
    fun commit(body: String, now: Boolean = false) {
        error = ""
        commandNote = ""
        // The box is emptied at the tap and the prompt is a bubble under the conversation at once, sent in order with the others
        // (now, or when the connection is back): what is typed meanwhile is a new prompt, and a draft saved when the screen is
        // left is not the one in flight. A refusal stays on its bubble, with Retry and Edit.
        draft.clearText()
        attachmentsState.value = emptyList()
        justSent = true
        sends++
        onSending()
        runtime.say(agent.id, body, now)
        // Only what was typed can be a command: an attachment line comes first and never starts with `/`.
        val cmd = invoked(splitRefs(body).second, commands)
        if (cmd != null && opensDialog(cmd.command, cmd.args)) commandNote = "That command opens a dialog in the terminal, which the chat can't show."
    }
    // [byButton]: the send button, which still queues a `/command` (those are for the agent's idle prompt).
    fun send(now: Boolean = false, byButton: Boolean = false) {
        val typedBody = draft.text.toString().trim()
        val asNow = now && !(byButton && typedBody.startsWith("/"))
        val body = (attachments.map { attachRef(it.path) } + listOfNotNull(typedBody.ifEmpty { null })).joinToString("\n")
        if (body.isEmpty()) return
        // `/exit` and the like end the CLI: ask first. Only the typed words can be a command (an attachment line is not),
        // and the list may not be here yet, so the question is still asked for the commands the CLIs have.
        if (endsSession(splitRefs(body).second, commands)) { confirming = body; confirmingNow = asNow; return }
        commit(body, asNow)
    }
    fun stop() {
        // One at a time: a second Esc at an agent that already stopped would open Claude's rewind menu.
        if (stopping) return
        stopping = true
        error = ""
        scope.launch {
            try {
                if (!runtime.connectedApi().interruptAgent(agent.id)) error = "Sent Esc, but it hasn't stopped yet: look at its terminal."
            } catch (e: kotlinx.coroutines.CancellationException) {
                throw e
            } catch (e: Exception) {
                error = say(e)
            } finally {
                stopping = false
            }
        }
    }
    confirming?.let { body ->
        AlertDialog(
            onDismissRequest = { confirming = null },
            title = { Text("End the session?") },
            text = { Text("${body.trim()} ends ${agent.name}'s CLI (or signs it out). A message to it later brings it back, in a new conversation.", Modifier.testTag("end-session-why")) },
            confirmButton = { TextButton(onClick = { confirming = null; commit(body, confirmingNow) }, Modifier.testTag("end-session-confirm")) { Text("End it") } },
            dismissButton = { TextButton(onClick = { confirming = null }) { Text("Cancel") } },
        )
    }
    Column(Modifier.fillMaxWidth().padding(horizontal = 12.dp, vertical = 8.dp)) {
        if (atPrompt && why.isEmpty()) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Text("It is waiting at a prompt in its terminal: answer it there. What you send now waits until then.", Modifier.weight(1f).testTag("prompt-at-prompt"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.tertiary)
                if (agent.adoptedPid == 0) OutlinedButton(onClick = openTerminal) { Text("Open the terminal") }
            }
        }
        // The composer's bar: attach, the model it runs on, and how full its context is.
        Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
            Box {
                IconButton(onClick = { attachMenu = true }, enabled = canAttach && !attaching, modifier = Modifier.testTag("attach")) {
                    Icon(Icons.Default.Add, "Attach a photo or a file")
                }
                DropdownMenu(attachMenu, { attachMenu = false }) {
                    DropdownMenuItem(text = { Text("Photo") }, modifier = Modifier.testTag("attach-photo"), onClick = {
                        attachMenu = false
                        photos.launch(PickVisualMediaRequest(ActivityResultContracts.PickVisualMedia.ImageOnly))
                    })
                    DropdownMenuItem(text = { Text("File") }, modifier = Modifier.testTag("attach-file"), onClick = { attachMenu = false; files.launch(arrayOf("*/*")) })
                }
            }
            ModelChip(runtime, agent, canChange = why.isEmpty() && agent.adoptedPid == 0, account = accountName(accounts, agent.kind, agent.account), modifier = Modifier.widthIn(max = 190.dp), onOpenAgent = onOpenAgent)
            DictationLanguage(runtime, agent, enabled = why.isEmpty() && connected)
            Box(Modifier.weight(1f))
            ContextMeterBar(runtime, agent)
        }
        if (attaching) Text("Uploading the file…", Modifier.testTag("attaching"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        if (why.isEmpty() && attachmentsUnsupported(agent.kind).isNotEmpty()) Text(attachmentsUnsupported(agent.kind), Modifier.testTag("attach-unsupported"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        if (attachments.isNotEmpty()) {
            Row(Modifier.fillMaxWidth().horizontalScroll(rememberScrollState()).testTag("attachments"), horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                attachments.forEach { a ->
                    Surface(shape = RoundedCornerShape(12.dp), color = MaterialTheme.colorScheme.surfaceContainerHigh) {
                        Row(Modifier.padding(start = 10.dp), verticalAlignment = Alignment.CenterVertically) {
                            Thumbnail(a.path, Modifier.padding(end = 6.dp), agentKey = "${runtime.hostId}:${agent.id}", fetch = if (connected) ({ p -> runtime.api()?.getAttachment(agent.id, p) }) else null)
                            // The name it was picked by; the host's own path is an id (the sent bubble can only show that basename).
                            Text(a.name, style = MaterialTheme.typography.labelMedium, maxLines = 1)
                            IconButton(onClick = { attachmentsState.value = attachmentsState.value.filter { it.path != a.path } }, Modifier.size(32.dp).testTag("detach")) { Icon(Icons.Default.Close, "Remove the file", Modifier.size(16.dp)) }
                        }
                    }
                }
            }
        }
        if (suggested) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                TextButton(onClick = ::takeSuggestion, Modifier.weight(1f, fill = false).testTag("use-suggestion")) {
                    Text("Use: $suggestion", style = MaterialTheme.typography.bodySmall, maxLines = 1, overflow = TextOverflow.Ellipsis)
                }
                IconButton(onClick = { dismissed = suggestion }, Modifier.size(32.dp).testTag("dismiss-suggestion")) { Icon(Icons.Default.Close, "Drop the suggestion", Modifier.size(16.dp)) }
            }
        }
        if (popupOpen) CommandPopup(items, active, onPick = ::pick, loading = loadingCommands)
        // The line round the box takes the project's colour while it is focused. A box that is empty while the agent
        // works has Stop where Send is; typing turns it back into Send, which queues.
        MarkdownField(
            draft, modifier = if (canAttach) Modifier.contentReceiver(receiver) else Modifier, tag = "prompt", enabled = why.isEmpty(), accent = hue, shape = RoundedCornerShape(24.dp), onKey = onKey,
            placeholder = when { why.isNotEmpty() -> ""; working -> (if (nowFirstKind) "Write to the agent: it is sent now; Later waits for its turn." else "Write to the agent: it is sent when it finishes its turn.") + if (canStop && !atPrompt) " The square stops it." else ""; else -> "Write to the agent" },
            trailing = {
                // Send (or Stop) first and the mic after it, always there: typing moves nothing.
                Row(verticalAlignment = Alignment.CenterVertically) {
                    if (asStop) IconButton(onClick = ::stop, enabled = !stopping && connected, modifier = Modifier.testTag("stop")) { Box(Modifier.size(16.dp).background(androidx.compose.material3.LocalContentColor.current, RoundedCornerShape(3.dp)).semantics { contentDescription = "Stop the agent" }) }
                else Row(verticalAlignment = Alignment.CenterVertically) {
                    if (nowFirst) TextButton(onClick = { send(now = false) }, Modifier.testTag("queue").semantics { contentDescription = "Queue: send when its turn ends" }) { Text("Later") }
                    else if (canSendNow) TextButton(onClick = { send(now = true) }, Modifier.testTag("send-now").semantics { contentDescription = "Send now" }) { Text("Now") }
                    if (!blank) IconButton(onClick = { send(now = nowFirst, byButton = true) }, enabled = why.isEmpty(), modifier = Modifier.testTag("send")) { Icon(Icons.AutoMirrored.Filled.Send, if (nowFirst) "Send now" else if (working) "Queue" else "Send") }
                }
                    VoiceButton(runtime, enabled = why.isEmpty() && connected, agentId = agent.id, runId = agent.runId, onText = { t -> draft.edit { if (length > 0 && !asCharSequence().last().isWhitespace()) append(" "); append(t) } }, onError = { error = it })
                }
            },
        )
        if (commandNote.isNotEmpty()) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Text(commandNote, Modifier.weight(1f).testTag("command-note"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                if (agent.adoptedPid == 0) TextButton(onClick = openTerminal) { Text("Open the terminal") }
            }
        }
        // Offline a prompt is still sent: it is a bubble that waits, and goes when the connection is back.
        if (why.isEmpty() && !connected) Text("Not connected to the host: what you send waits here and goes when it is back.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, modifier = Modifier.testTag("prompt-offline"))
        if (why.isNotEmpty()) Text(why, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, modifier = Modifier.testTag("prompt-why"))
        if (error.isNotEmpty()) Text(error, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error, modifier = Modifier.testTag("prompt-error"))
    }
}

/** What a picked document gives the prompt: its name, its type and its bytes (read up to the host's limit, so a huge file is refused, not loaded). */
private class Picked(val name: String, val type: String, val bytes: ByteArray)

private fun readPicked(context: Context, uri: Uri): Picked? {
    val resolver = context.contentResolver
    var name = "file"
    resolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME), null, null, null)?.use { c ->
        if (c.moveToFirst() && !c.isNull(0)) name = c.getString(0)
    }
    val type = resolver.getType(uri).orEmpty()
    val bytes = resolver.openInputStream(uri)?.use { input ->
        val out = java.io.ByteArrayOutputStream()
        val buf = ByteArray(64 * 1024)
        while (true) {
            val n = input.read(buf)
            if (n < 0) break
            out.write(buf, 0, n)
            if (out.size() > dev.agentmesh.android.chat.MAX_ATTACHMENT) break
        }
        out.toByteArray()
    } ?: return null
    return Picked(name, type, bytes)
}

/** The attachment lines of a prompt as chips, above its words: the file's name, marked whether the CLI reads it as an image. */
@Composable
@OptIn(ExperimentalLayoutApi::class)
private fun RefChips(paths: List<String>, modifier: Modifier = Modifier, agentKey: String = "", fetchThumb: (suspend (String) -> ByteArray?)? = null) {
    FlowRow(horizontalArrangement = Arrangement.spacedBy(6.dp, Alignment.End), verticalArrangement = Arrangement.spacedBy(6.dp), modifier = modifier.testTag("chat-refs")) {
        paths.forEach { path ->
            Surface(shape = RoundedCornerShape(10.dp), color = MaterialTheme.colorScheme.surfaceContainerHigh) {
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Thumbnail(path, Modifier.padding(start = 4.dp, top = 4.dp, bottom = 4.dp), agentKey = agentKey, fetch = fetchThumb)
                    Text(
                        (if (isImagePath(path)) "image: " else "file: ") + attachBase(path),
                        Modifier.padding(horizontal = 10.dp, vertical = 4.dp), style = MaterialTheme.typography.labelSmall, maxLines = 1, overflow = TextOverflow.Ellipsis,
                    )
                }
            }
        }
    }
}

/**
 * How much of the agent's context window its conversation fills, by the composer: "84k / 200k", a bar with a tick where the
 * daemon acts on it (a lead's reset, a compaction), amber from the first tick and red from 90%. A tap says what the ticks are.
 */
@Composable
private fun ContextMeterBar(runtime: HostRuntime, agent: Agent) {
    var progress by remember(agent.id) { mutableStateOf<GetAgentProgressResponse?>(null) }
    val lifecycle = androidx.lifecycle.compose.LocalLifecycleOwner.current.lifecycle
    LaunchedEffect(runtime, agent.id, agent.state) {
        lifecycle.repeatOnLifecycle(androidx.lifecycle.Lifecycle.State.STARTED) {
            while (true) {
                try { progress = runtime.awaitApi().getAgentProgress(agent.id) } catch (e: CancellationException) { throw e } catch (e: Exception) { }
                delay(30_000)
            }
        }
    }
    val p = progress ?: return
    val meter: ContextMeter = contextMeter(p.contextTokens, p.contextWindow) ?: return
    val marks = p.marksList.filter { markPct(it.tokens, p.contextWindow) != null }
    val tone = contextTone(p.contextTokens, p.contextWindow, marks.map { it.tokens })
    var open by remember { mutableStateOf(false) }
    val color = when (tone) { dev.agentmesh.android.derive.QuotaTone.Over -> MaterialTheme.colorScheme.error; dev.agentmesh.android.derive.QuotaTone.Warn -> stateColors.needs; dev.agentmesh.android.derive.QuotaTone.Ok -> MaterialTheme.colorScheme.primary }
    Row(
        Modifier.clickable { open = true }.padding(horizontal = 4.dp, vertical = 4.dp).testTag("context-meter"),
        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp),
    ) {
        BoxWithConstraints(Modifier.size(54.dp, 6.dp).clip(RoundedCornerShape(3.dp)).background(MaterialTheme.colorScheme.surfaceContainerHighest)) {
            Box(Modifier.fillMaxHeight().fillMaxWidth((meter.pct / 100f).coerceIn(0f, 1f)).background(color))
            marks.forEach { m ->
                val at = markPct(m.tokens, p.contextWindow) ?: return@forEach
                Box(Modifier.offset(x = maxWidth * (at / 100f).toFloat()).width(1.dp).fillMaxHeight().background(MaterialTheme.colorScheme.onSurface.copy(alpha = 0.6f)))
            }
        }
        Text("${sizeText(p.contextTokens)} / ${sizeText(p.contextWindow)}", style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1)
    }
    if (open) AlertDialog(
        onDismissRequest = { open = false },
        title = { Text("Context") },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                Text(meter.text, Modifier.testTag("context-text"))
                marks.forEach { m -> Text("${m.label} at ${sizeText(m.tokens)}", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, modifier = Modifier.testTag("context-mark-${m.setting}")) }
                Text("The CLI also compacts on its own when it nears full.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
        },
        confirmButton = { TextButton(onClick = { open = false }) { Text("Close") } },
    )
}

/**
 * The `/` popup above the composer: the commands that match what is typed, each with its argument hint and description, the
 * highlighted one taken by a tap or by Tab/Enter on a keyboard. What the host lists, nothing of the app's own.
 */
@Composable
private fun CommandPopup(items: List<AgentCommand>, active: Int, onPick: (AgentCommand) -> Unit, loading: Boolean) {
    Surface(shape = RoundedCornerShape(12.dp), color = MaterialTheme.colorScheme.surfaceContainerHigh, modifier = Modifier.fillMaxWidth().testTag("command-popup")) {
        if (loading && items.isEmpty()) {
            SkeletonLines("Loading the commands", Modifier.padding(12.dp), lines = 2)
        } else {
            LazyColumn(Modifier.heightIn(max = 220.dp).padding(vertical = 4.dp)) {
                items(items.size, key = { i -> "cmd-${items[i].name}" }) { i ->
                    val c = items[i]
                    Row(
                        Modifier.fillMaxWidth().clickable { onPick(c) }.then(if (i == active) Modifier.background(MaterialTheme.colorScheme.secondaryContainer) else Modifier)
                            .padding(horizontal = 12.dp, vertical = 8.dp).testTag("command-${c.name}"),
                        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        Text("/${c.name}", style = MonoSmall, color = MaterialTheme.colorScheme.onSurface)
                        if (c.argumentHint.isNotEmpty()) Text(c.argumentHint, style = MonoSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                        Text(c.description, Modifier.weight(1f), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                        if (c.danger) Text("ends it", style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.error)
                        else if (c.dialog != dev.agentmesh.gen.agentmesh.v1.CommandDialog.COMMAND_DIALOG_UNSPECIFIED) Text("terminal", style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                        if (c.source.isNotEmpty() && c.source != "builtin") Text(c.source, style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                }
            }
        }
    }
}

/**
 * What a held-down message offers: when it was said in full, then copy it, quote it into the reply, or select part of it (a long
 * press would otherwise be taken by the menu).
 */
@Composable
private fun MessageMenu(open: Boolean, onDismiss: () -> Unit, text: String, quote: ((String) -> Unit)?, whenSaid: String?, onSelect: () -> Unit) {
    val context = LocalContext.current
    DropdownMenu(open, onDismiss) {
        if (whenSaid != null) Text(whenSaid, Modifier.padding(horizontal = 12.dp, vertical = 6.dp).testTag("msg-when"), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
        DropdownMenuItem(text = { Text("Copy") }, onClick = { onDismiss(); copyToClipboard(context, text, "message") }, modifier = Modifier.testTag("msg-copy"))
        if (quote != null) DropdownMenuItem(text = { Text("Quote in reply") }, onClick = { onDismiss(); quote(text) }, modifier = Modifier.testTag("msg-quote"))
        DropdownMenuItem(text = { Text("Select text") }, onClick = { onDismiss(); onSelect() }, modifier = Modifier.testTag("msg-select"))
    }
}

@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun ChatBlock(block: Block, bubble: Color, quote: ((String) -> Unit)?, running: Boolean, waitingTools: Set<String>, skewMs: Long, now: Long, agentKey: String = "", fetchThumb: (suspend (String) -> ByteArray?)? = null) {
    var menu by remember { mutableStateOf(false) }
    var select by remember { mutableStateOf(false) }
    // When it was said, by this device's clock (the host's differs by `skewMs`); a long press shows it in full. Nothing for a block with no time.
    val said = block.at.takeIf { it > 0 }?.let { it - skewMs }
    val whenShort = said?.let { messageTime(it, now) }
    val whenFull = said?.let { messageDateTime(it) }
    val whenStyle = MaterialTheme.typography.labelSmall
    val whenColor = MaterialTheme.colorScheme.onSurfaceVariant
    when (block) {
        // The user's words: a bubble on the right in the project's colour, its corner toward the reader squared off.
        // Its time stands to the left of the bubble's foot, in the room the bubble leaves, so it takes no line of its own.
        is Block.User -> Box(Modifier.fillMaxWidth(), contentAlignment = Alignment.CenterEnd) {
            val (paths, rest) = remember(block.entry.text) { splitRefs(block.entry.text) }
            Row(Modifier.padding(start = 8.dp), verticalAlignment = Alignment.Bottom, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                if (whenShort != null) Text(whenShort, Modifier.padding(bottom = 6.dp).testTag("chat-time"), style = whenStyle, color = whenColor, maxLines = 1)
                Box(Modifier.weight(1f, fill = false)) {
                    Column(horizontalAlignment = Alignment.End, verticalArrangement = Arrangement.spacedBy(4.dp)) {
                        if (paths.isNotEmpty()) RefChips(paths, agentKey = agentKey, fetchThumb = fetchThumb)
                        if (rest.isNotEmpty()) Surface(
                            shape = RoundedCornerShape(topStart = 18.dp, topEnd = 18.dp, bottomStart = 18.dp, bottomEnd = 4.dp), color = bubble,
                            modifier = Modifier.combinedClickable(onClick = {}, onLongClick = { menu = true }).testTag("chat-user"),
                        ) {
                            Maybe(select) { Text(rest, Modifier.padding(horizontal = 14.dp, vertical = 10.dp), style = MaterialTheme.typography.bodyLarge) }
                        }
                        if (block.entry.truncated) Text("… cut here", style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                    MessageMenu(menu, { menu = false }, block.entry.text, quote, whenFull) { select = true }
                }
            }
        }
        // Only when the run's messages are not known yet: a line saying a message came, in place of its card.
        is Block.Mesh -> Text(
            "From the mesh: ${tidyDoorbell(block.entry.text)}",
            Modifier.fillMaxWidth().testTag("chat-mesh"), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
        // What the CLI wrote into the conversation itself (a background job's notification, an interrupted turn): an
        // event, not the user's prompt.
        is Block.Event -> Text(
            block.entry.text,
            Modifier.fillMaxWidth().testTag("chat-event"), style = MaterialTheme.typography.labelMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant, textAlign = TextAlign.Center,
        )
        // The reply: prose, no bubble and no avatar; its time stands at the top right, beside the first line.
        is Block.Assistant -> Box(Modifier.fillMaxWidth()) {
            Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                Column(Modifier.weight(1f).combinedClickable(onClick = {}, onLongClick = { menu = true }).testTag("chat-assistant")) {
                    Maybe(select) { MarkdownText(block.entry.text) }
                    if (block.entry.truncated) Text("… cut here", style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
                if (whenShort != null) Text(whenShort, Modifier.padding(top = 4.dp).testTag("chat-time"), style = whenStyle, color = whenColor, maxLines = 1)
            }
            MessageMenu(menu, { menu = false }, block.entry.text, quote, whenFull) { select = true }
        }
        is Block.Asked -> AskedRow(block.call, waiting = block.call.result == null && block.call.toolUseId in waitingTools)
        // What a command the user typed printed (`/context`, `/usage`): the CLI's own words, not the model's.
        is Block.Output -> Surface(
            shape = RoundedCornerShape(8.dp), color = MaterialTheme.colorScheme.surfaceContainer,
            modifier = Modifier.fillMaxWidth().testTag("chat-output"),
        ) {
            Text(
                block.entry.text, Modifier.padding(10.dp), style = MonoSmall,
                color = if (block.entry.isError) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
        is Block.Tools -> ToolsBlock(block, running)
    }
}

/** [content], selectable word by word once the user asked to select; otherwise plain, so a long press opens the message's menu. */
@Composable
private fun Maybe(select: Boolean, content: @Composable () -> Unit) {
    if (select) SelectionContainer { content() } else content()
}

@Composable
private fun ToolsBlock(block: Block.Tools, running: Boolean) {
    val reduced = LocalReducedMotion.current
    var open by rememberSaveable(block.id) { mutableStateOf(false) }
    // A call that has not answered yet, in the last block while the agent works, is still running.
    val busy = running && block.calls.any { it.result == null }
    Surface(shape = RoundedCornerShape(12.dp), color = MaterialTheme.colorScheme.surfaceContainer, modifier = Modifier.fillMaxWidth().testTag("chat-tools")) {
        Column {
            Row(Modifier.fillMaxWidth().clickable { open = !open }.heightIn(min = 44.dp).padding(horizontal = 12.dp), verticalAlignment = Alignment.CenterVertically) {
                Icon(if (open) Icons.Default.KeyboardArrowUp else Icons.Default.KeyboardArrowDown, if (open) "Fold the tool calls" else "Open the tool calls", Modifier.padding(end = 8.dp).size(18.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant)
                Text(toolsSummary(block.calls), Modifier.weight(1f, fill = false), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                if (busy) Skeleton(Modifier.padding(start = 12.dp).width(40.dp).semantics { contentDescription = "Running" }.testTag("tools-running"), height = 8.dp, radius = 4.dp)
            }
            AnimatedVisibility(open, enter = if (reduced) EnterTransition.None else fadeIn() + expandVertically(), exit = if (reduced) ExitTransition.None else fadeOut() + shrinkVertically()) { Column(Modifier.padding(12.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) { block.calls.forEach { ToolCallRow(it) } } }
        }
    }
}

/** The lines of a tool's answer shown before Show all. */
private const val TOOL_RESULT_LINES = 8

@Composable
private fun ChatStatusLine(runtime: HostRuntime, agentId: String, modifier: Modifier = Modifier) {
    val initial = remember(runtime, agentId) { runtime.state.value.statusLine(agentId) }
    val line by remember(runtime, agentId) { runtime.state.map { it.statusLine(agentId) }.distinctUntilChanged() }
        .collectAsStateWithLifecycleCompat(initial)
    if (!line.working) return
    if (line.detail.isNotEmpty()) {
        Text(
            "Working: ${tidyDoorbell(line.detail)}", modifier.fillMaxWidth().testTag("chat-status"),
            style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis,
        )
    } else {
        Skeleton(modifier.width(120.dp).semantics { contentDescription = "Working" }.testTag("chat-status-skeleton"), height = 8.dp, radius = 4.dp)
    }
}

@Composable
private fun ToolCallRow(call: ToolCall) {
    Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            Text(call.tool, style = MonoSmall, color = MaterialTheme.colorScheme.onSurface)
            Text(call.input, style = MonoSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
        }
        val r = call.result
        if (r == null) Skeleton(Modifier.fillMaxWidth(0.4f).semantics { contentDescription = "Running" }, height = 10.dp)
        else if (r.text.isNotEmpty()) {
            // No scroll of its own inside the chat's list (a drag that began on it would be taken from the list): a few lines, and Show all.
            var all by rememberSaveable(call.id) { mutableStateOf(false) }
            // Whether the eight lines cut something (a long line wraps: counting characters or newlines would miss it).
            var cut by remember { mutableStateOf(false) }
            Column(Modifier.fillMaxWidth().background(MaterialTheme.colorScheme.surface, RoundedCornerShape(4.dp)).padding(8.dp)) {
                Text(
                    r.text, style = MonoSmall, color = if (r.isError) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurface,
                    maxLines = if (all) Int.MAX_VALUE else TOOL_RESULT_LINES, overflow = TextOverflow.Ellipsis,
                    onTextLayout = { if (!all) cut = it.hasVisualOverflow },
                )
                if (r.truncated) Text("… cut here", style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                if (all || cut) Text(
                    if (all) "Show less" else "Show all", Modifier.clickable { all = !all }.padding(top = 6.dp).testTag("tool-result-toggle"),
                    style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.primary,
                )
            }
        }
    }
}
