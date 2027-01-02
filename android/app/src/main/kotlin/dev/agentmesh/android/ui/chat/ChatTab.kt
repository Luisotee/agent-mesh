package dev.agentmesh.android.ui.chat

import androidx.compose.ui.platform.LocalSoftwareKeyboardController
import dev.agentmesh.android.ui.messages.AnswerLine
import androidx.activity.compose.BackHandler
import androidx.compose.ui.draw.clipToBounds
import androidx.compose.foundation.layout.height
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.animation.core.snap
import androidx.compose.animation.core.tween
import androidx.compose.foundation.BorderStroke
import androidx.compose.runtime.withFrameNanos
import androidx.compose.ui.platform.LocalFocusManager
import dev.agentmesh.android.store.toMillis
import dev.agentmesh.gen.agentmesh.v1.Rewind
import dev.agentmesh.gen.agentmesh.v1.RewindWhat
import dev.agentmesh.android.chat.Deed
import dev.agentmesh.android.net.REPORT_MAX_CHARS
import dev.agentmesh.android.ui.Menu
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
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.runtime.produceState
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.style.TextAlign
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
import dev.agentmesh.gen.agentmesh.v1.MessageType
import dev.agentmesh.android.ui.messages.PromptCards
import dev.agentmesh.android.ui.messages.AskedRow
import dev.agentmesh.android.ui.LocalReducedMotion
import androidx.compose.animation.shrinkVertically
import androidx.compose.animation.expandVertically
import androidx.compose.animation.fadeOut
import androidx.compose.animation.fadeIn
import androidx.compose.animation.ExitTransition
import androidx.compose.animation.EnterTransition
import dev.agentmesh.android.ui.motionItem
import dev.agentmesh.android.ui.SkeletonLines
import dev.agentmesh.android.ui.Skeleton
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.ui.graphics.compositeOver
import dev.agentmesh.android.derive.cliName
import dev.agentmesh.android.derive.isLead
import dev.agentmesh.android.derive.shortName
import dev.agentmesh.android.notify.Tab
import dev.agentmesh.android.ui.AgentAvatar
import dev.agentmesh.android.ui.LocalTone
import dev.agentmesh.android.ui.Lucide
import dev.agentmesh.android.ui.ModelChoice
import dev.agentmesh.android.ui.messages.ChatLine
import dev.agentmesh.android.ui.messages.RunAsk
import dev.agentmesh.android.ui.messages.StopCard
import dev.agentmesh.android.ui.messages.cantAnswer
import dev.agentmesh.android.ui.rail
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.material.icons.automirrored.filled.Send
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.alpha
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.widthIn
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
import androidx.compose.runtime.key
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
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.Block
import dev.agentmesh.android.chat.OutState
import dev.agentmesh.android.chat.Outgoing
import dev.agentmesh.android.chat.SENT_SHOWN_MS
import dev.agentmesh.android.chat.ChatSync
import dev.agentmesh.android.chat.POLL_MS
import dev.agentmesh.android.chat.SETTLE_MS
import dev.agentmesh.android.chat.ToolCall
import dev.agentmesh.android.chat.Attached
import dev.agentmesh.android.chat.REST_MS
import dev.agentmesh.android.chat.TURN_END_MS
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
import dev.agentmesh.android.derive.workOf
import dev.agentmesh.android.derive.tidyDoorbell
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
import dev.agentmesh.gen.agentmesh.v1.ActorClass
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentCommand
import dev.agentmesh.gen.agentmesh.v1.AgentState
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
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.repeatOnLifecycle
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.withContext
import kotlinx.coroutines.flow.collect
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.launch
import dev.agentmesh.android.lang.en
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tn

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
fun promptRefusal(agent: Agent, readOnly: Boolean, asksUser: Boolean): String = when {
    readOnly -> t("This device is read-only: it can read the conversation, not type into the agent.")
    // One that waits for room takes a message into its queue.
    agent.hasWaits() -> ""
    // A stopped lead that asked the user something takes the answer, which brings it back.
    asksUser -> ""
    // An idle agent with no terminal sleeps since the computer restarted: a message wakes it.
    agent.state == AgentState.AGENT_STATE_EXITED || agent.state == AgentState.AGENT_STATE_RETIRED ||
        (agent.terminalId.isEmpty() && agent.adoptedPid == 0 && agent.state != AgentState.AGENT_STATE_IDLE) ->
        t("The agent has stopped. Bring it back from its details (⋯) to go on where it was.")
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
    /** Opens another agent on this screen, on the view an ask of it needs: a run's lead that moved to another CLI hands the screen to its successor. */
    onOpenAgent: (String, Tab) -> Unit = { _, _ -> },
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
    LaunchedEffect(sync, agent.sessionId, connected) { if (connected) sync.restart() }
    // Read on when the agent's events say it did something (a burst is one read), and again a little after a turn's end.
    // Keyed on what an event changes about the conversation, not the whole agent: an activity frame changes a working agent a
    // few times a second, and each change would start the pause again. A resting one's last activity (`forScreen` keeps it)
    // tells of a turn that ran whole while nothing was collected here.
    val working = agent.state == AgentState.AGENT_STATE_WORKING
    LaunchedEffect(sync, agent.state, agent.needsInput, agent.phase, agent.terminalId, agent.model, agent.effort, agent.lastActivity, screen.snapshots) {
        if (!connected) return@LaunchedEffect
        delay(SETTLE_MS)
        sync.sync()
        if (!working) for (wait in TURN_END_MS) { delay(wait); sync.sync() }
    }
    // Every couple of seconds while it works (a reply fires no event of its own) and now and then while it rests, only with
    // the app in front; coming back to it reads at once.
    val lifecycle = LocalLifecycleOwner.current
    LaunchedEffect(sync, working, connected, lifecycle) {
        if (connected) lifecycle.repeatOnLifecycle(Lifecycle.State.STARTED) {
            while (true) {
                sync.sync()
                delay(if (working) POLL_MS else REST_MS)
            }
        }
    }
    var restedAt by remember(agentId) { mutableStateOf(System.currentTimeMillis()) }
    LaunchedEffect(working) { if (!working) restedAt = System.currentTimeMillis() }

    val blocks = remember(chat.transcript.entries, chat.transcript.pending) { toBlocks(chat.transcript.entries + chat.transcript.pending) }
    // The mesh's messages stand in the chat at their time, once any are held or the run's history has loaded: the CLI's own
    // doorbell lines stay until then, and a reconnect, which keeps what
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
    LaunchedEffect(runId, loaded, messagesFailed, screen.connected, screen.snapshots) { if (screen.connected && !loaded && !messagesFailed) runtime.needMessages(runId) }
    var loadedOnce by remember(runId) { mutableStateOf(false) }
    LaunchedEffect(loaded) { if (loaded) loadedOnce = true }
    val known = loaded || loadedOnce
    val whole = chat.transcript.atStart || !chat.transcript.supported
    val answers = screen.answers
    LaunchedEffect(runId, screen.connected, screen.snapshots) { if (screen.connected && runId.isNotEmpty()) runtime.loadAnswers(runId) }
    val entries = remember(blocks, messages, known, whole, waitingOn, answers) { mergeTimeline(blocks, if (known) messages else emptyList(), cards = known, whole = whole, keep = { it.id in waitingOn }, answers = answers) }
    // What was sent from here and the host has not taken yet, or has typed and the record does not show yet.
    val outbox by runtime.outbox.collectAsStateWithLifecycleCompat()
    // A lead that could take no prompt got it as the answer to what it asked: that message shows it.
    val outgoing = remember(outbox, agentId, messages) {
        outbox.filter { o -> o.agentId == agentId && !(o.state == OutState.Sent && messages.any { it.type == MessageType.MESSAGE_TYPE_ANSWER && it.toId == agentId && it.body.trim() == o.text.trim() && it.createdAt.toMillis() - screen.clockSkewMs > o.atMs - 60_000 }) }
    }
    val sentCount = outgoing.count { it.state == OutState.Sent }
    val sendingCount = outgoing.count { it.state == OutState.Sending }
    // A prompt the host typed is shown until the record has it (read again shortly after it was sent), and once the agent
    // rests for 30 s at most.
    fun settle() = runtime.settleOutbox(agentId, blocks, chat.loaded, if (working) null else restedAt)
    LaunchedEffect(blocks, chat.loaded, sentCount, sendingCount) { settle() }
    LaunchedEffect(sentCount) { if (sentCount > 0) sync.afterSend() }
    LaunchedEffect(sentCount, restedAt, working) { if (sentCount > 0 && !working) { delay(SENT_SHOWN_MS + 500); settle() } }
    // The cards' bodies are parsed ahead as well (the newest first), as the transcript's replies are by the sync.
    LaunchedEffect(messages) { MarkdownCache.warm(messages.takeLast(30).reversed().map { if (isLong(it.body)) preview(it.body) else it.body }) }
    val readOnly = screen.readOnly
    val now by produceState(System.currentTimeMillis()) { while (true) { delay(60_000); value = System.currentTimeMillis() } }
    val tone = LocalTone.current
    val bubble = remember(tone) { tone.color.copy(alpha = 0.13f).compositeOver(tone.tint) }
    val asks = screen.asks
    val list = rememberLazyListState()
    // Follow the end while the reader is at it; keep the place when earlier entries come in above (items are keyed).
    var stick by remember { mutableStateOf(true) }
    // The app's own way to the end passes places that are not it: only the reader's hand lets go of the end.
    var following by remember { mutableStateOf(false) }
    LaunchedEffect(list) {
        androidx.compose.runtime.snapshotFlow { list.isScrollInProgress to !list.canScrollForward }.collect { (scrolling, atEnd) ->
            if (atEnd) stick = true else if (scrolling && !following) stick = false
        }
    }
    // The end follows new entries (the last one changed, or its tool calls grew, or the run's messages took their places among
    // the replies); "Load earlier" lets go of it first. The header is item 0, so the last entry is item `entries.size`.
    val last = entries.lastOrNull()
    val queued = screen.queued
    // What a take-back said (the host refused, or the prompt was already typed): here, not in the queue, which may be gone by then.
    var queueNote by remember { mutableStateOf("") }
    // The queue stands under the conversation as one more item: the end is that, when there is a queue.
    val tail = entries.size + (if (prompts.isNotEmpty()) 1 else 0) + (if (cantAnswer(agent)) 1 else 0) + asks.size + if (queued.isNotEmpty() || outgoing.isNotEmpty()) 1 else 0
    val lastChat = entries.lastOrNull { it is Entry.Chat }
    // A tool block above a trailing card grows too: follow that as well.
    val lastTools = (lastChat as? Entry.Chat)?.block as? Block.Tools
    LaunchedEffect(last?.id, entries.size, ((last as? Entry.Chat)?.block as? Block.Tools)?.calls?.size, lastTools?.calls?.size, queued.size, outgoing.size, prompts.size, asks.size) {
        if (!stick || tail == 0) return@LaunchedEffect
        following = true
        // An item is scrolled to by its top: a tall last card (a plan) still has its end, with the buttons, below.
        try { list.scrollToItem(tail); list.scrollBy(1_000_000f) } finally { following = false }
    }
    // A card to answer takes the keyboard's place: under it, the question's top would be out of view.
    val keyboard = LocalSoftwareKeyboardController.current
    val focusManager = LocalFocusManager.current
    LaunchedEffect(prompts.firstOrNull()?.id) {
        if (prompts.isNotEmpty()) { keyboard?.hide(); focusManager.clearFocus() }
    }
    // A card or a block that grows after it was placed (Markdown parsed off the main thread, an answer form) keeps the end in
    // view, and so does the keyboard opening over it.
    LaunchedEffect(list) {
        var height = 0
        // Only the last entry's own growth counts: a list scrolled elsewhere is left where it is.
        androidx.compose.runtime.snapshotFlow { list.layoutInfo.let { l -> l.viewportSize.height to l.visibleItemsInfo.lastOrNull()?.takeIf { it.index == l.totalItemsCount - 1 }?.size } }.collect { (room, size) ->
            val moved = room != height
            height = room
            if ((size != null || moved) && stick && !list.isScrollInProgress && list.layoutInfo.totalItemsCount > 1) list.scrollBy(1_000_000f)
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
    val quote: ((String) -> Unit)? = if (promptRefusal(agent, readOnly, screen.asksUser).isEmpty()) ({ text -> draftState.edit { val q = quoteReply(text); replace(0, 0, q); selection = TextRange(q.length) } }) else null
    // What waits to be typed: listed when the chat is shown and again when the agent's state changes (what it waits for
    // follows it) or after a snapshot, kept by the host's events in between.
    LaunchedEffect(runtime, agentId, agent.state, screen.snapshots, connected) { if (connected) runtime.refreshPrompts(agentId) }

    // What came in below while the reader was up in the history: the entries after the last one they were at the end for.
    var seenLast by remember { mutableStateOf<String?>(null) }
    // (And again when a reload took that entry away: the pill counts from the new tail, not from something that is not there.)
    LaunchedEffect(stick, last?.id) { if (stick || reanchor(entries, seenLast)) seenLast = last?.id }
    val unseen = unseenCount(entries, seenLast, stick)
    val reduced = LocalReducedMotion.current
    // Going back: the message the card is on (its entry's id), and what goes.
    var going by rememberSaveable(agentId) { mutableStateOf<String?>(null) }
    // The reply being reported. Held here, not in its row: the list disposes a row that scrolls away.
    var reporting by rememberSaveable(agentId) { mutableStateOf<String?>(null) }
    reporting?.let { ReportDialog(it) { reporting = null } }
    var what by rememberSaveable(agentId) { mutableStateOf(RewindWhat.REWIND_WHAT_CONVERSATION) }
    val mine = remember(blocks) { blocks.filterIsInstance<Block.User>().filter { !it.entry.midTurn } }
    val chosen = going?.let { id -> mine.firstOrNull { it.id == id } }
    val canGoBack = !readOnly && agent.adoptedPid == 0
    // While it goes back, the card stays and keeps its message.
    val rewinding = remember(agentId) { mutableStateOf(false) }
    var preview by remember(going) { mutableStateOf<Preview?>(null) }
    val talks = what != RewindWhat.REWIND_WHAT_FILES
    val chosenAt = chosen?.let { c -> entries.indexOfFirst { it.id == c.id } } ?: -1
    val focus = LocalFocusManager.current
    fun closeGoBack() { going = null; stick = true; scope.launch { list.scrollToItem(tail); list.scrollBy(1_000_000f) } }
    BackHandler(enabled = chosen != null) { if (!rewinding.value) closeGoBack() }
    // Its message in view, again once the card has its whole height.
    LaunchedEffect(chosen?.id, preview, what) {
        if (chosenAt < 0) return@LaunchedEffect
        stick = false
        withFrameNanos {}
        list.scrollToItem(chosenAt + 1)
    }
    var rewinds by remember(agentId) { mutableStateOf(emptyList<Rewind>()) }
    var rewound by remember(agentId) { mutableStateOf(0) }
    LaunchedEffect(agentId, agent.sessionId, connected, rewound) {
        if (!connected) return@LaunchedEffect
        // A host that keeps none, or is too old to, leaves the chat without the line.
        try { rewinds = runtime.connectedApi().listRewinds(agentId) } catch (e: kotlinx.coroutines.CancellationException) { throw e } catch (_: Exception) {}
    }
    val went = rewinds.lastOrNull { !it.undone }
    // The line stands before the first thing said after it went back, else under the last of it (or alone, where nothing is left).
    val wentBefore = went?.let { w -> entries.indexOfFirst { ((it as? Entry.Chat)?.block?.at ?: 0L) > w.time.toMillis() } } ?: -1
    val wentUnder = if (went != null && wentBefore < 0) entries.lastIndex else -1
    fun afterRewind() { rewound++; sync.sync() }
    val wentLine: @Composable () -> Unit = { went?.let { w -> WentBack(runtime, w, screen.clockSkewMs, now, scope, note = { queueNote = it }, onDone = ::afterRewind) } }
    Column(modifier.fillMaxSize().imePadding()) {
        Box(Modifier.weight(1f).fillMaxWidth()) {
        LazyColumn(Modifier.fillMaxSize().testTag("chat"), state = list, contentPadding = PaddingValues(start = 18.dp, end = 18.dp, top = 22.dp, bottom = 12.dp), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            item(key = "head") {
                Column(Modifier.fillMaxWidth(), horizontalAlignment = Alignment.CenterHorizontally) {
                    if (!chat.transcript.supported) {
                        Text(
                            t("{cli} keeps no record the app can read. Its terminal shows the conversation.", "cli" to cliName(agent.kind)),
                            style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, modifier = Modifier.testTag("chat-unsupported"),
                        )
                        TextButton(onClick = openTerminal) { Text(t("Open the terminal")) }
                    } else if (!chat.loaded && chat.error.isEmpty() && !connected) {
                        Text(t("Not connected"), Modifier.padding(vertical = 24.dp).testTag("chat-offline"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    } else if (!chat.loaded && chat.error.isEmpty()) {
                        SkeletonLines(t("Loading the conversation"), Modifier.fillMaxWidth().padding(vertical = 24.dp).testTag("chat-loading"), lines = 5)
                    }
                    if (chat.error.isNotEmpty()) {
                        Row(verticalAlignment = Alignment.CenterVertically, modifier = Modifier.testTag("chat-error")) {
                            Text(t("Couldn't read the conversation: {error}", "error" to chat.error), Modifier.weight(1f), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
                            TextButton(onClick = { sync.sync() }) { Text(t("Try again")) }
                        }
                    }
                    if (messagesFailed) {
                        Row(verticalAlignment = Alignment.CenterVertically, modifier = Modifier.testTag("messages-failed")) {
                            Text(t("The mesh's messages didn't load."), Modifier.weight(1f), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
                            TextButton(onClick = runtime::reloadMessages, Modifier.testTag("reload-messages")) { Text(t("Try again")) }
                        }
                    }
                    if (chat.loaded && chat.transcript.supported && !chat.transcript.atStart) {
                        TextButton(onClick = ::loadEarlier, enabled = !chat.earlierBusy, modifier = Modifier.testTag("load-earlier")) { Text(if (chat.earlierBusy) t("Loading…") else t("Load earlier")) }
                    }
                    if (chat.loaded && chat.transcript.supported && entries.isEmpty()) {
                        Text(t("Nothing said yet."), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant, modifier = Modifier.padding(vertical = 24.dp))
                    }
                }
            }
            itemsIndexed(entries, key = { _, e -> e.id }, contentType = { _, e -> if (e is Entry.Card) "card" else "chat" }) { i, e ->
                // What going back would take is all but gone already.
                val seen by animateFloatAsState(if (talks && chosenAt >= 0 && i > chosenAt) 0.28f else 1f, if (reduced) snap() else tween(200), label = "goes")
                Column(motionItem(glide = false).alpha(seen)) {
                    if (i == wentBefore) wentLine()
                    if (i == chosenAt) MarkedLine { Text(if (talks) t("You\u2019ll be back here") else t("Files go back to here"), style = MaterialTheme.typography.labelMedium, fontWeight = androidx.compose.ui.text.font.FontWeight.Bold, color = LocalTone.current.color) }
                    // The agent's disc, name and time head what it says and does, up to the user's next word.
                    val head = speaks(e) && (i == 0 || !speaks(entries[i - 1]) || (e as? Entry.Chat)?.block is Block.Assistant && ((entries[i - 1] as? Entry.Chat)?.block !is Block.Assistant) || isSummary(e) != isSummary(entries[i - 1]))
                    AgentSide(agent, head = head, summary = isSummary(e), speaks = speaks(e), atMs = (e as? Entry.Chat)?.block?.at?.takeIf { it > 0 }?.minus(screen.clockSkewMs) ?: 0L, now = now) {
                        when (e) {
                            is Entry.Chat -> ChatBlock(
                                e.block, bubble, quote, running = working && e === lastChat, waitingTools = waitingTools, skewMs = screen.clockSkewMs, agentKey = "${runtime.hostId}:$agentId", fetchThumb = if (connected) ({ p -> runtime.api()?.getAttachment(agentId, p) }) else null,
                                // The task it started with is a message, no turn to go back to.
                                onBack = if (canGoBack && !e.id.startsWith("msg:") && (e.block as? Block.User)?.entry?.midTurn != true) ({ if (!rewinding.value) { focus.clearFocus(); going = e.id } }) else null, chosen = i == chosenAt, onReport = { reporting = it.take(REPORT_MAX_CHARS) },
                            )
                            is Entry.Answer -> AnswerLine(e.answer, if (e.answer.agentId == agentId) "" else runtime.state.value.agents[e.answer.agentId]?.let(::shortName) ?: e.answer.agentName)
                            is Entry.Card -> MessageCard(runtime, e.message, agentId, open = e.message.id in waitingOn, skewMs = screen.clockSkewMs, canAnswer = !readOnly)
                        }
                    }
                    if (i == wentUnder) wentLine()
                }
            }
            if (went != null && entries.isEmpty()) item(key = "went") { wentLine() }
            if (prompts.isNotEmpty()) item(key = "prompts", contentType = "prompts") { PromptCards(runtime, prompts, canAct = !readOnly) }
            if (cantAnswer(agent)) item(key = "stop", contentType = "stop") { StopCard(runtime, agent, screen.stop, canAct = !readOnly, enabled = connected) { onOpenAgent(it, Tab.Chat) } }
            // What the lead's agents wait for, answered here as well.
            items(asks, key = { "ask:${it.first.kind}:${it.first.key}" }, contentType = { "ask" }) { (w, held) -> Box(motionItem(glide = false)) { RunAsk(runtime, w, held, canAct = !readOnly) { a, tab -> onOpenAgent(a.id, tab) } } }
            if (queued.isNotEmpty() || outgoing.isNotEmpty()) item(key = "queued", contentType = "queued") { QueuedList(runtime, agentId, queued, outgoing, bubble, canTake = !readOnly, canFill = promptRefusal(agent, readOnly, screen.asksUser).isEmpty(), connected = connected, scope, draftState, attachments) { queueNote = it } }
        }
        // The reader is up in the history and the chat has moved on below: one tap goes to the end (and follows it again).
        androidx.compose.animation.AnimatedVisibility(
            unseen > 0, Modifier.align(Alignment.BottomCenter).padding(bottom = 10.dp),
            enter = if (reduced) androidx.compose.animation.EnterTransition.None else androidx.compose.animation.fadeIn() + androidx.compose.animation.slideInVertically { it / 2 },
            exit = if (reduced) androidx.compose.animation.ExitTransition.None else androidx.compose.animation.fadeOut(),
        ) {
            androidx.compose.material3.ExtendedFloatingActionButton(
                onClick = { stick = true; scope.launch { if (reduced) list.scrollToItem(tail) else list.animateScrollToItem(tail); list.scrollBy(1_000_000f) } },
                modifier = Modifier.testTag("jump-to-latest"),
                icon = { Icon(Lucide.ArrowDown, null, Modifier.size(18.dp)) }, containerColor = rail.drawn, contentColor = MaterialTheme.colorScheme.background,
                text = { Text(tn("1 new", "{n} new", unseen)) },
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
        val choosing = chosen != null && canGoBack
        // The composer stays while the card has its place: a voice recording and an open upload end with it.
        Box(if (choosing) Modifier.height(0.dp).clipToBounds().clearAndSetSemantics {} else Modifier) {
            PromptComposer(runtime, agent, readOnly, screen.asksUser, connected, draftState, scope, attachments, onSending = { stick = true }, cardShown = prompts.isNotEmpty(), openTerminal = openTerminal, onOpenAgent = { onOpenAgent(it, Tab.Chat) })
        }
        if (chosen != null && canGoBack) {
            GoBackCard(
                runtime, agent, connected, gone = mine.size - mine.indexOf(chosen), chosen = chosen, preview = preview, onPreview = { preview = it },
                what = what, onWhat = { what = it }, rewinding = rewinding, skewMs = screen.clockSkewMs, now = now, scope = scope,
                // The message comes back into the box, to edit and send again.
                onText = { draftState.fillPrompt(it, attachments) }, note = { queueNote = it }, onClose = ::closeGoBack, onDone = ::afterRewind, openTerminal = openTerminal,
            )
        }
    }
}

/** What a queued prompt waits for, as the host says (`QueuedPrompt.held`). */
private fun heldText(held: String): String = when (held) {
    "working" -> t("Sent when it finishes its turn")
    "starting" -> t("Sent once it has started")
    "at_prompt" -> t("Sent once the prompt in its terminal is answered")
    "limited" -> t("Sent once it is off its usage limit")
    "stopped" -> t("Sent when it runs again")
    "draft" -> t("Held: its input box holds a draft. Clear it in the terminal, or send this anyway")
    "typing" -> t("Held: someone is typing in its terminal")
    "no_box" -> t("Held: its screen shows no input box (a dialog may be open in the terminal)")
    else -> t("Queued: sent when it is idle")
}

/**
 * Puts a taken-back prompt back: its words in the box (never over what was typed meanwhile, which stays above them) and
 * its `[file:]`/`[image:]` lines as the staged attachments again, not as text, as the desktop's `composerFill` does.
 */
internal fun TextFieldState.fillPrompt(prompt: String, staged: androidx.compose.runtime.MutableState<List<Attached>>) {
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
            title = { Text(t("Send over the draft?")) },
            text = { Text(t("Its input box holds this draft: \u201c{draft}\u201d. Sending clears it and types your prompt instead. The draft is lost.", "draft" to p.heldText), Modifier.testTag("send-anyway-draft")) },
            confirmButton = { TextButton(onClick = { over = null; sendAnyway(p) }, Modifier.testTag("send-anyway-confirm")) { Text(t("Send anyway")) } },
            dismissButton = { TextButton(onClick = { over = null }) { Text(t("Cancel")) } },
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
                if (edit && got != null) draft.fillPrompt(got.text, staged) else if (edit) note(t("It was already sent."))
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
                    words, Modifier.clip(BUBBLE).border(1.dp, MaterialTheme.colorScheme.outline.copy(alpha = 0.6f), BUBBLE)
                        .background(MaterialTheme.colorScheme.surfaceContainerHigh.copy(alpha = 0.5f)).padding(horizontal = 16.dp, vertical = 11.dp).alpha(0.8f),
                    style = MaterialTheme.typography.bodyLarge,
                )
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Text(heldText(p.held), Modifier.weight(1f, fill = false).testTag("queued-held"), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    if (canTake) {
                        if (p.held == "draft" && p.heldText.isNotEmpty()) TextButton(onClick = { over = p }, Modifier.testTag("queued-anyway-${p.id}")) { Text(t("Send anyway"), style = MaterialTheme.typography.labelSmall) }
                        if (canFill) IconButton(onClick = { take(p, edit = true) }, Modifier.size(48.dp).testTag("queued-edit-${p.id}")) { Icon(Lucide.Pencil, t("Take it back to edit"), Modifier.size(16.dp)) }
                        IconButton(onClick = { take(p, edit = false) }, Modifier.size(48.dp).testTag("queued-drop-${p.id}")) { Icon(Lucide.X, t("Take it back"), Modifier.size(16.dp)) }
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
    val shape = BUBBLE
    val failed = o.state == OutState.Failed
    val waiting = o.state == OutState.Waiting
    Column(Modifier.widthIn(max = 320.dp).testTag("outgoing-${o.state.name.lowercase()}"), horizontalAlignment = Alignment.End, verticalArrangement = Arrangement.spacedBy(2.dp)) {
        val (refs, words) = remember(o.text) { splitRefs(o.text) }
        if (refs.isNotEmpty()) RefChips(refs, Modifier.alpha(if (o.state == OutState.Sent) 1f else 0.85f), agentKey = agentKey, fetchThumb = fetchThumb)
        if (words.isNotEmpty() || refs.isEmpty()) Text(
            words,
            (if (waiting || failed) Modifier.clip(shape).border(1.dp, (if (failed) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.outline).copy(alpha = 0.7f), shape).background(MaterialTheme.colorScheme.surfaceContainerHigh.copy(alpha = 0.5f))
            else Modifier.clip(shape).background(bubble)).padding(horizontal = 16.dp, vertical = 11.dp).alpha(if (o.state == OutState.Sent) 1f else 0.85f).testTag("outgoing-text"),
            style = MaterialTheme.typography.bodyLarge,
        )
        Row(verticalAlignment = Alignment.CenterVertically) {
            Text(
                when (o.state) {
                    OutState.Sending -> t("Sending\u2026")
                    OutState.Waiting -> t("Not connected: sent when it is back")
                    OutState.Sent -> t("Sent")
                    OutState.Failed -> t("Not sent: {error}", "error" to o.error)
                },
                Modifier.weight(1f, fill = false).testTag("outgoing-state"), style = MaterialTheme.typography.labelSmall,
                color = if (failed) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurfaceVariant,
            )
            if (canTake && (failed || waiting)) {
                if (failed) TextButton(onClick = onRetry, Modifier.testTag("outgoing-retry")) { Text(t("Retry"), style = MaterialTheme.typography.labelSmall) }
                if (canFill) IconButton(onClick = onEdit, Modifier.size(48.dp).testTag("outgoing-edit")) { Icon(Lucide.Pencil, t("Take it back to edit"), Modifier.size(16.dp)) }
                IconButton(onClick = onDrop, Modifier.size(48.dp).testTag("outgoing-drop")) { Icon(Lucide.X, t("Drop it"), Modifier.size(16.dp)) }
            }
        }
    }
}

@Composable
@OptIn(ExperimentalFoundationApi::class)
private fun PromptComposer(
    runtime: HostRuntime, agent: Agent, readOnly: Boolean, asksUser: Boolean, connected: Boolean, draft: TextFieldState,
    scope: kotlinx.coroutines.CoroutineScope, attachmentsState: androidx.compose.runtime.MutableState<List<Attached>>,
    onSending: () -> Unit, cardShown: Boolean, openTerminal: () -> Unit, onOpenAgent: (String) -> Unit,
) {
    val runPace by remember(runtime, agent.runId) { runtime.state.map { it.runs[agent.runId]?.pace.orEmpty() }.distinctUntilChanged() }.collectAsStateWithLifecycleCompat(runtime.state.value.runs[agent.runId]?.pace.orEmpty())
    var stopping by remember { mutableStateOf(false) }
    var error by remember(agent.id) { mutableStateOf("") }
    val why = promptRefusal(agent, readOnly, asksUser)
    val atPrompt = agent.state == AgentState.AGENT_STATE_NEEDS_INPUT
    // Quiet for a while, a working agent shows as unknown: it may still be at work, so Stop stays. It shows for
    // every CLI: the host knows whose interrupt key it has, and its refusal of another's is shown.
    val working = agent.state == AgentState.AGENT_STATE_WORKING || agent.state == AgentState.AGENT_STATE_UNKNOWN || atPrompt
    // It stopped after all, or had by the time the host answered.
    LaunchedEffect(working, error) { if (!working && error == notStoppedText()) error = "" }
    val canStop = agent.adoptedPid == 0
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
                    val picked = withContext(Dispatchers.IO) { readPicked(context, uri) } ?: throw IllegalArgumentException(t("That file couldn't be read."))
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
                Key.DirectionDown -> en("ArrowDown")
                Key.DirectionUp -> en("ArrowUp")
                Key.Tab -> en("Tab")
                Key.Enter, Key.NumPadEnter -> en("Enter")
                Key.Escape -> en("Escape")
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
        if (cmd != null && opensDialog(cmd.command, cmd.args)) commandNote = t("That command opens a dialog in the terminal, which the chat can't show.")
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
                if (!runtime.connectedApi().interruptAgent(agent.id)) error = notStoppedText()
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
            title = { Text(t("End the session?")) },
            text = { Text(t("{command} ends {name}'s CLI (or signs it out). A message to it later brings it back, in a new conversation.", "command" to body.trim(), "name" to shortName(agent)), Modifier.testTag("end-session-why")) },
            confirmButton = { TextButton(onClick = { confirming = null; commit(body, confirmingNow) }, Modifier.testTag("end-session-confirm")) { Text(t("End it")) } },
            dismissButton = { TextButton(onClick = { confirming = null }) { Text(t("Cancel")) } },
        )
    }
    val quiet = MaterialTheme.colorScheme.onSurfaceVariant
    Column(Modifier.fillMaxWidth().padding(horizontal = 12.dp).padding(bottom = 10.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
        // A card above already asks it, and a tap answers: the terminal is for a prompt no card shows.
        if (atPrompt && why.isEmpty() && !cardShown) {
            Row(Modifier.padding(horizontal = 8.dp), verticalAlignment = Alignment.CenterVertically) {
                Text(t("It waits at a prompt in its terminal."), Modifier.weight(1f).testTag("prompt-at-prompt"), style = MaterialTheme.typography.bodyMedium, color = rail.needText)
                if (agent.adoptedPid == 0) TextButton(onClick = openTerminal) { Text(t("Open the terminal")) }
            }
        }
        if (suggested) Row(verticalAlignment = Alignment.CenterVertically) {
            androidx.compose.material3.SuggestionChip(onClick = ::takeSuggestion, label = { Text(suggestion, maxLines = 2, overflow = TextOverflow.Ellipsis) }, modifier = Modifier.weight(1f, fill = false).testTag("use-suggestion"))
            IconButton(onClick = { dismissed = suggestion }, Modifier.size(48.dp).testTag("dismiss-suggestion")) { Icon(Lucide.X, t("Drop the suggestion"), Modifier.size(16.dp), tint = quiet) }
        }
        if (popupOpen) CommandPopup(items, active, onPick = ::pick, loading = loadingCommands)
        if (why.isEmpty() && agent.hasWaits()) {
            val (reason, numbers) = dev.agentmesh.android.derive.waitWords(agent.waits)
            Text(t("Waiting for room to start it again. {why} {numbers}", "why" to reason, "numbers" to numbers).trimEnd(), Modifier.padding(horizontal = 12.dp).testTag("prompt-waiting"), style = MaterialTheme.typography.bodyMedium, color = quiet)
        }
        if (why.isNotEmpty()) Text(why, Modifier.padding(horizontal = 12.dp, vertical = 14.dp).testTag("prompt-why"), style = MaterialTheme.typography.bodyMedium, color = quiet)
        else ComposerBox {
            ContextLine(rememberProgress(runtime, agent), Modifier.padding(horizontal = 24.dp))
            if (attachments.isNotEmpty() || attaching) Row(Modifier.fillMaxWidth().horizontalScroll(rememberScrollState()).padding(start = 14.dp, end = 14.dp, top = 10.dp).testTag("attachments"), horizontalArrangement = Arrangement.spacedBy(6.dp), verticalAlignment = Alignment.CenterVertically) {
                attachments.forEach { a ->
                    androidx.compose.material3.InputChip(
                        selected = false, onClick = { attachmentsState.value = attachmentsState.value.filter { it.path != a.path } }, modifier = Modifier.testTag("detach"),
                        // The name it was picked by; the host's own path is an id.
                        label = { Text(a.name, Modifier.widthIn(max = 160.dp), maxLines = 1, overflow = TextOverflow.Ellipsis) },
                        leadingIcon = { Thumbnail(a.path, Modifier, agentKey = "${runtime.hostId}:${agent.id}", fetch = if (connected) ({ p -> runtime.api()?.getAttachment(agent.id, p) }) else null) },
                        trailingIcon = { Icon(Lucide.X, t("Remove the file"), Modifier.size(16.dp)) },
                    )
                }
                if (attaching) Skeleton(Modifier.width(96.dp).semantics { contentDescription = t("Uploading the file") }.testTag("attaching"), height = 32.dp, radius = 12.dp)
            }
            MarkdownField(
                draft, Modifier.padding(start = 4.dp, end = 4.dp, top = 6.dp).then(if (canAttach) Modifier.contentReceiver(receiver) else Modifier), tag = "prompt", accent = LocalTone.current.color, onKey = onKey, framed = false, formatting = false,
                placeholder = if (isLead(agent)) t("Message the lead") else t("Message {name}", "name" to shortName(agent)),
            )
            // While it works, what is typed goes now or waits for the turn to end; the round button does the first of the two the host prefers.
            if (canSendNow) TextButton(onClick = { send(now = !nowFirst) }, Modifier.padding(start = 6.dp).testTag(if (nowFirst) "queue" else "send-now")) { Text(if (nowFirst) t("Send when its turn ends") else t("Send now")) }
            Row(Modifier.fillMaxWidth().padding(start = 10.dp, end = 4.dp, bottom = 3.dp), verticalAlignment = Alignment.CenterVertically) {
                BoxWithConstraints(Modifier.weight(1f)) {
                    val room = maxWidth / androidx.compose.ui.platform.LocalDensity.current.fontScale
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        val change = agent.adoptedPid == 0
                        ModelChoice(runtime, agent, change, Modifier.weight(1f, fill = false), short = room < 205.dp, onOpenAgent)
                        if (room >= 130.dp) EffortChoice(runtime, agent, change && connected, mark = room >= 262.dp, onError = { error = it })
                        if (isLead(agent) && room >= 170.dp) PaceChoice(runtime, agent.runId, runPace, connected, showValue = room >= 250.dp) { error = it }
                    }
                }
                Box {
                    IconButton(onClick = { attachMenu = true }, enabled = canAttach && !attaching, modifier = Modifier.size(48.dp).testTag("attach")) { Icon(Lucide.Paperclip, attachmentsUnsupported(agent.kind).ifEmpty { t("Attach a photo or a file") }, Modifier.size(20.dp)) }
                    Menu(attachMenu, { attachMenu = false }) {
                        CheckItem(t("Photo"), false, "attach-photo", Lucide.Image) { attachMenu = false; photos.launch(PickVisualMediaRequest(ActivityResultContracts.PickVisualMedia.ImageOnly)) }
                        CheckItem(t("File"), false, "attach-file", Lucide.File) { attachMenu = false; files.launch(arrayOf("*/*")) }
                    }
                }
                key(agent.id) { VoiceButton(runtime, enabled = connected, draft = { draft.text.toString() }, agentId = agent.id, runId = agent.runId, onText = { t -> draft.edit { if (length > 0 && !asCharSequence().last().isWhitespace()) append(" "); append(t) } }, onError = { error = it }) }
                // A box that is empty while the agent works has Stop where Send is; typing turns it back into Send.
                if (asStop) SendButton(true, t("Stop the agent"), ::stop, !stopping && connected, "stop")
                else SendButton(false, if (nowFirst) t("Send now") else if (working) t("Send when its turn ends") else t("Send"), { send(now = nowFirst, byButton = true) }, !blank, "send")
            }
        }
        if (commandNote.isNotEmpty()) Row(Modifier.padding(horizontal = 8.dp), verticalAlignment = Alignment.CenterVertically) {
            Text(commandNote, Modifier.weight(1f).testTag("command-note"), style = MaterialTheme.typography.bodySmall, color = quiet)
            if (agent.adoptedPid == 0) TextButton(onClick = openTerminal) { Text(t("Open the terminal")) }
        }
        // Offline a prompt is still sent: it is a bubble that waits, and goes when the connection is back.
        if (why.isEmpty() && !connected) Text(t("Not connected. What you send goes when it is back."), Modifier.padding(horizontal = 12.dp).testTag("prompt-offline"), style = MaterialTheme.typography.bodySmall, color = quiet)
        if (error.isNotEmpty()) Text(error, Modifier.padding(horizontal = 12.dp).testTag("prompt-error"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error)
    }
}

/** What a picked document gives the prompt: its name, its type and its bytes (read up to the host's limit, so a huge file is refused, not loaded). */
private class Picked(val name: String, val type: String, val bytes: ByteArray)

private fun readPicked(context: Context, uri: Uri): Picked? {
    val resolver = context.contentResolver
    var name = "file" /* lang:ok: fallback filename */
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
                        if (isImagePath(path)) t("image: {name}", "name" to attachBase(path)) else t("file: {name}", "name" to attachBase(path)),
                        Modifier.padding(horizontal = 10.dp, vertical = 4.dp), style = MaterialTheme.typography.labelSmall, maxLines = 1, overflow = TextOverflow.Ellipsis,
                    )
                }
            }
        }
    }
}

/**
 * The `/` popup above the composer: the commands that match what is typed, each with its argument hint and description, the
 * highlighted one taken by a tap or by Tab/Enter on a keyboard. What the host lists, nothing of the app's own.
 */
@Composable
private fun CommandPopup(items: List<AgentCommand>, active: Int, onPick: (AgentCommand) -> Unit, loading: Boolean) {
    Surface(shape = RoundedCornerShape(22.dp), color = rail.field, modifier = Modifier.fillMaxWidth().testTag("command-popup")) {
        if (loading && items.isEmpty()) {
            SkeletonLines(t("Loading the commands"), Modifier.padding(12.dp), lines = 2)
        } else {
            LazyColumn(Modifier.heightIn(max = 220.dp).padding(vertical = 4.dp)) {
                items(items.size, key = { i -> "cmd-$i-${items[i].name}" }) { i ->
                    val c = items[i]
                    Row(
                        Modifier.fillMaxWidth().heightIn(min = 48.dp).clickable { onPick(c) }.then(if (i == active) Modifier.background(MaterialTheme.colorScheme.secondaryContainer) else Modifier)
                            .padding(horizontal = 12.dp, vertical = 8.dp).testTag("command-${c.name}"),
                        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        Text("/${c.name}", style = MonoSmall, color = MaterialTheme.colorScheme.onSurface)
                        if (c.argumentHint.isNotEmpty()) Text(c.argumentHint, style = MonoSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                        Text(c.description, Modifier.weight(1f), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                        if (c.danger) Text(t("ends it"), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.error)
                        else if (c.dialog != dev.agentmesh.gen.agentmesh.v1.CommandDialog.COMMAND_DIALOG_UNSPECIFIED) Text(t("terminal"), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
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
private fun MessageMenu(open: Boolean, onDismiss: () -> Unit, text: String, quote: ((String) -> Unit)?, whenSaid: String?, onBack: (() -> Unit)? = null, onReport: (() -> Unit)? = null, onSelect: () -> Unit) {
    val context = LocalContext.current
    Menu(open, onDismiss) {
        if (whenSaid != null) Text(whenSaid, Modifier.padding(horizontal = 12.dp, vertical = 6.dp).testTag("msg-when"), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
        DropdownMenuItem(text = { Text(t("Copy")) }, onClick = { onDismiss(); copyToClipboard(context, text, t("message")) }, modifier = Modifier.testTag("msg-copy"))
        if (onBack != null) DropdownMenuItem(text = { Text(t("Go back to here")) }, onClick = { onDismiss(); onBack() }, modifier = Modifier.testTag("msg-go-back"))
        if (quote != null) DropdownMenuItem(text = { Text(t("Quote in reply")) }, onClick = { onDismiss(); quote(text) }, modifier = Modifier.testTag("msg-quote"))
        DropdownMenuItem(text = { Text(t("Select text")) }, onClick = { onDismiss(); onSelect() }, modifier = Modifier.testTag("msg-select"))
        if (onReport != null) DropdownMenuItem(text = { Text(t("Report this reply")) }, onClick = { onDismiss(); onReport() }, modifier = Modifier.testTag("msg-report"))
    }
}

private val BUBBLE = RoundedCornerShape(22.dp, 22.dp, 6.dp, 22.dp)

/** Whether an entry is the agent's own: what it said, did, or sent. */
private fun speaks(e: Entry): Boolean = when (e) {
    is Entry.Card -> e.message.tookOver.isEmpty()
    is Entry.Answer -> false
    is Entry.Chat -> e.block is Block.Assistant || e.block is Block.Tools || e.block is Block.Asked
}

/** An update the CLI shows as a summary, not a full answer. */
private fun isSummary(e: Entry): Boolean = ((e as? Entry.Chat)?.block as? Block.Assistant)?.entry?.summary == true

/** What the agent says and does stands beside its disc; the first of it has the disc, its name and the time. */
@Composable
private fun AgentSide(agent: Agent, head: Boolean, summary: Boolean, speaks: Boolean, atMs: Long, now: Long, content: @Composable () -> Unit) {
    if (!speaks) return content()
    val lead = isLead(agent)
    Row(Modifier.fillMaxWidth().padding(top = if (head) 6.dp else 0.dp), horizontalArrangement = Arrangement.spacedBy(12.dp)) {
        Box(Modifier.width(32.dp)) { if (head) AgentAvatar(agent, workOf(agent), LocalTone.current, 32.dp) }
        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(4.dp)) {
            if (head) Row(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalAlignment = Alignment.CenterVertically) {
                Text(if (lead) t("Lead") else shortName(agent), style = MaterialTheme.typography.bodyMedium, fontWeight = androidx.compose.ui.text.font.FontWeight.Bold, maxLines = 1, overflow = TextOverflow.Ellipsis, modifier = Modifier.weight(1f, fill = false))
                if (atMs > 0) Text(messageTime(atMs, now), Modifier.testTag("chat-time"), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1)
                if (summary) Text(t("summary"), Modifier.testTag("chat-summary"), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1)
            }
            content()
        }
    }
}

@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun ChatBlock(
    block: Block, bubble: Color, quote: ((String) -> Unit)?, running: Boolean, waitingTools: Set<String>, skewMs: Long, agentKey: String = "", fetchThumb: (suspend (String) -> ByteArray?)? = null,
    /** For a message the user typed: opens going back to before it. */
    onBack: (() -> Unit)? = null, chosen: Boolean = false, onReport: ((String) -> Unit)? = null,
) {
    var menu by remember { mutableStateOf(false) }
    var select by remember { mutableStateOf(false) }
    // When it was said, by this device's clock (the host's differs by `skewMs`); a long press shows it in full. Nothing for a block with no time.
    val said = block.at.takeIf { it > 0 }?.let { it - skewMs }
    val whenFull = said?.let { messageDateTime(it) }
    when (block) {
        // The user's words: a bubble on the right in the project's colour, its corner toward the reader squared off.
        is Block.User -> Box(Modifier.fillMaxWidth(), contentAlignment = Alignment.CenterEnd) {
            val (paths, rest) = remember(block.entry.text) { splitRefs(block.entry.text) }
            Row(Modifier.fillMaxWidth(if (onBack == null) 0.86f else 1f), horizontalArrangement = Arrangement.End, verticalAlignment = Alignment.CenterVertically) {
                if (onBack != null) IconButton(onClick = onBack, modifier = Modifier.testTag("chat-back")) {
                    Icon(Lucide.Undo2, t("Go back to before this message"), Modifier.size(18.dp), tint = if (chosen) LocalTone.current.color else MaterialTheme.colorScheme.onSurfaceVariant)
                }
                Box(Modifier.weight(1f, fill = false)) {
                    Column(horizontalAlignment = Alignment.End, verticalArrangement = Arrangement.spacedBy(4.dp)) {
                        if (paths.isNotEmpty()) RefChips(paths, agentKey = agentKey, fetchThumb = fetchThumb)
                        if (rest.isNotEmpty()) Surface(
                            shape = BUBBLE, color = bubble, border = if (chosen) BorderStroke(2.dp, LocalTone.current.color) else null,
                            modifier = Modifier.combinedClickable(onClick = {}, onLongClick = { menu = true }).testTag("chat-user"),
                        ) {
                            Maybe(select) {
                                // Typed code in a fence is a block with its copy button, as on the desktop; other words stay as typed.
                                if ("```" in rest) Box(Modifier.padding(horizontal = 16.dp, vertical = 11.dp)) { MarkdownText(rest) }
                                else Text(rest, Modifier.padding(horizontal = 16.dp, vertical = 11.dp), style = MaterialTheme.typography.bodyLarge)
                            }
                        }
                        if (block.entry.truncated) Text(t("… cut here"), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                    MessageMenu(menu, { menu = false }, block.entry.text, quote, whenFull, onBack) { select = true }
                }
            }
        }
        // Only when the run's messages are not known yet: a line saying a message came, in place of its card.
        is Block.Mesh -> Text(
            t("From the mesh: {text}", "text" to tidyDoorbell(block.entry.text)),
            Modifier.fillMaxWidth().testTag("chat-mesh"), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
        // What the CLI wrote into the conversation itself (a background job's notification, an interrupted turn): an
        // event, not the user's prompt.
        is Block.Event -> Text(
            block.entry.text,
            Modifier.fillMaxWidth().testTag("chat-event"), style = MaterialTheme.typography.labelMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant, textAlign = TextAlign.Center,
        )
        // The reply: prose, no bubble.
        is Block.Assistant -> Box(Modifier.fillMaxWidth()) {
            Row(Modifier.fillMaxWidth()) {
                Column(Modifier.weight(1f).combinedClickable(onClick = {}, onLongClick = { menu = true }).testTag("chat-assistant")) {
                    Maybe(select) { MarkdownText(block.entry.text) }
                    if (block.entry.truncated) Text(t("… cut here"), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
            }
            MessageMenu(menu, { menu = false }, block.entry.text, quote, whenFull, onReport = onReport?.let { { it(block.entry.text) } }) { select = true }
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
    Column(Modifier.fillMaxWidth().testTag("chat-tools")) {
        ChatLine(Lucide.Wrench, toolsSummary(block.calls, busy), open, { open = !open }) { if (busy) Skeleton(Modifier.width(40.dp).semantics { contentDescription = t("Running") }.testTag("tools-running"), height = 8.dp, radius = 4.dp) }
        AnimatedVisibility(open, enter = if (reduced) EnterTransition.None else fadeIn() + expandVertically(), exit = if (reduced) ExitTransition.None else fadeOut() + shrinkVertically()) {
            Column(Modifier.fillMaxWidth().background(rail.field, RoundedCornerShape(18.dp)).padding(14.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) { block.calls.forEach { ToolCallRow(it) } }
        }
    }
}

/** The lines of a tool's answer shown before Show all. */
private const val TOOL_RESULT_LINES = 8
private fun notStoppedText() = t("It was told to stop, but hasn't yet: look at its terminal.")

@Composable
private fun ChatStatusLine(runtime: HostRuntime, agentId: String, modifier: Modifier = Modifier) {
    val initial = remember(runtime, agentId) { runtime.state.value.statusLine(agentId) }
    val line by remember(runtime, agentId) { runtime.state.map { it.statusLine(agentId) }.distinctUntilChanged() }
        .collectAsStateWithLifecycleCompat(initial)
    if (!line.working) return
    if (line.detail.isNotEmpty()) {
        Text(
            Deed.saying(tidyDoorbell(line.detail)), modifier.fillMaxWidth().testTag("chat-status"),
            style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis,
        )
    } else {
        Skeleton(modifier.width(120.dp).semantics { contentDescription = t("Working") }.testTag("chat-status-skeleton"), height = 8.dp, radius = 4.dp)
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
        if (r == null) Skeleton(Modifier.fillMaxWidth(0.4f).semantics { contentDescription = t("Running") }, height = 10.dp)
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
                if (r.truncated) Text(t("… cut here"), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                if (all || cut) Text(
                    if (all) t("Show less") else t("Show all"), Modifier.clickable { all = !all }.padding(top = 6.dp).testTag("tool-result-toggle"),
                    style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.primary,
                )
            }
        }
    }
}
