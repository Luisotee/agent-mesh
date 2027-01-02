package dev.agentmesh.android.store

import dev.agentmesh.gen.agentmesh.v1.PermissionAnswer
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentPullRequests
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.AgentStop
import dev.agentmesh.gen.agentmesh.v1.AgentWait
import dev.agentmesh.gen.agentmesh.v1.AgentWaitKind
import dev.agentmesh.gen.agentmesh.v1.AgentWaitRow
import dev.agentmesh.gen.agentmesh.v1.LeadLastMessage
import dev.agentmesh.gen.agentmesh.v1.Cursor
import dev.agentmesh.gen.agentmesh.v1.Event
import dev.agentmesh.gen.agentmesh.v1.HelloResponse
import dev.agentmesh.gen.agentmesh.v1.Message
import dev.agentmesh.gen.agentmesh.v1.PendingPermission
import dev.agentmesh.gen.agentmesh.v1.Profile
import dev.agentmesh.gen.agentmesh.v1.QueuedPrompt
import dev.agentmesh.gen.agentmesh.v1.Run
import dev.agentmesh.gen.agentmesh.v1.RunStatus
import dev.agentmesh.gen.agentmesh.v1.Setting
import dev.agentmesh.gen.agentmesh.v1.Waiting
import dev.agentmesh.gen.agentmesh.v1.SubscribeEventsResponse

/** The state of a host's connection, as the user sees it. */
sealed interface ConnState {
    data object Connecting : ConnState
    data class Ready(val hello: HelloResponse) : ConnState

    /** Not connected; trying again at [retryAtMs] (ms since the epoch). */
    data class Reconnecting(val attempt: Int, val retryAtMs: Long, val error: String) : ConnState

    /** Won't retry until asked: the host refused the token or speaks another protocol, or the route can't be used. */
    data class Stopped(val reason: Reason, val message: String) : ConnState

    enum class Reason { Auth, Incompatible, Config, Pin }
}

data class LogLine(val atMs: Long, val text: String)

/** One entry of the Activity list: a notice the host made, `forUser` or not; [seq] is its event's, [atMs] by the host's clock. */
data class ActivityItem(val seq: Long, val atMs: Long, val notice: dev.agentmesh.gen.agentmesh.v1.UserNotice)

const val MAX_ACTIVITY = 200
const val MAX_UNREAD = 500

/** The host's unread list with a new notice: one with its own tag replaces the earlier (an agent's id as tag keeps them all). */
private fun keptUnread(list: List<ActivityItem>, item: ActivityItem): List<ActivityItem> {
    val tag = item.notice.tag
    val rest = if (tag.isNotEmpty() && tag != item.notice.agentId) list.filter { it.notice.tag != tag } else list
    return if (item.notice.kept) (rest + item).takeLast(MAX_UNREAD) else rest
}

/** These notices were read or cleared. */
fun HostState.dropNotices(seqs: Collection<Long>): HostState {
    val gone = seqs.toHashSet()
    return unread?.let { list -> copy(unread = list.filterNot { it.seq in gone }) } ?: copy(hidden = hidden + gone)
}

/** One host as the app knows it: what its snapshot and event stream said, and the state of the connection. */
data class HostState(
    val conn: ConnState = ConnState.Connecting,
    /** What the host last said about itself, kept while it is unreachable so the view doesn't change under the user. */
    val daemon: HelloResponse? = null,
    /** How far the host's clock is ahead of ours, in ms (negative: behind), from its last `Hello`. */
    val clockSkewMs: Long = 0,
    /** True once a snapshot or a resume arrived on the current connection. */
    val synced: Boolean = false,
    val runs: Map<String, Run> = emptyMap(),
    val agents: Map<String, Agent> = emptyMap(),
    /** Every message seen: the events add them as they happen, and [dev.agentmesh.android.store.MessageLoader] pages in the history. */
    val messages: Map<String, Message> = emptyMap(),
    /** The open runs whose stored messages loaded completely on this connection; until then a run's history may be missing. */
    val messagesLoaded: Set<String> = emptySet(),
    /** How held prompts were answered, oldest first, by run id: listed when a chat of the run is shown, then kept by `PERMISSION_CHANGED` events. */
    val answers: Map<String, List<PermissionAnswer>> = emptyMap(),
    /** The runs whose load gave up (the host answered with an error): the history is unknown, not empty. */
    val messagesFailed: Set<String> = emptySet(),
    /** When messages we hadn't loaded yet were delivered: applied when the page that holds them arrives. */
    val earlyDeliveries: Map<String, com.google.protobuf.Timestamp> = emptyMap(),
    /**
     * What waits on the user, as the host says (`ListWaiting`, read again when an event could change it); null until the
     * host first answered, or when it can't (an older daemon): the screens then derive it from the messages.
     */
    val waiting: List<Waiting>? = null,
    /**
     * The permission prompts the host holds (`ListPermissions`), read at connect and when the host says one changed: the
     * chat shows the ones only the user answers as cards.
     */
    val permissions: List<PendingPermission> = emptyList(),
    /**
     * What each idle agent waits on (`ListAgentWaits`), by agent id, kept up to date by `HostRefresher`; an agent with no
     * entry is worded as waiting for a message (or as the screens derive it, on an older host). One of no kind: its turn has
     * just ended and the host was not asked yet.
     */
    val agentWaits: Map<String, AgentWait> = emptyMap(),
    /**
     * Each lead's last completed chat entry (`ListLeadLastMessages`), by agent id: the row's line and time. Empty on an
     * older host, which doesn't know the action; the row then falls back as before.
     */
    val leadLastMessages: Map<String, LeadLastMessage> = emptyMap(),
    /** Why each agent at a limit or after a failed turn can't answer, by agent id: said with the waits, gone once its state changes. */
    val stops: Map<String, AgentStop> = emptyMap(),
    /** The host answered the last time it was asked for them. */
    val waitsRead: Boolean = false,
    /** Each change worker's pull requests (`ListPullRequests`) by agent id: read at connect and every minute, and kept by `PullRequestChanged`. */
    val pullRequests: Map<String, AgentPullRequests> = emptyMap(),
    /** The host's settings with their schemas, by key. */
    val settings: Map<String, Setting> = emptyMap(),
    /** The host's agent profiles (`ListProfiles`), loaded when a connection syncs and again when the `profiles` setting changes. */
    val profiles: List<Profile> = emptyList(),
    /**
     * Each installed CLI's accounts (`ListAccounts`) in pick order, the implicit default first: loaded when a connection
     * syncs, and read again by the Accounts screen after each write (accounts emit no event).
     */
    val accounts: List<dev.agentmesh.gen.agentmesh.v1.Account> = emptyList(),
    /**
     * The prompts sent to an agent's chat that wait to be typed, by agent id, oldest first: read with `ListPrompts` when
     * its chat is shown (and again after a snapshot), then kept by the `Prompt*` events.
     */
    val prompts: Map<String, List<QueuedPrompt>> = emptyMap(),
    /** Ids of prompts the host said were typed or taken back: a listing or an answer older than that event never brings one back. */
    val promptsDone: Set<String> = emptySet(),
    /** How many times each agent's queue changed here: a listing asked before a change is older than what we hold. */
    val promptTouch: Map<String, Int> = emptyMap(),
    /**
     * What the host decided to tell the user (`UserNotice` events), oldest first, the last [MAX_ACTIVITY]: the Activity list, the ones
     * that were for the user and the ones that only informed. Kept as they arrive on this connection (a snapshot keeps them).
     */
    val activity: List<ActivityItem> = emptyList(),
    /** The notices for the user that the host keeps until they are opened or cleared, oldest first; null from a host that keeps no list. */
    val unread: List<ActivityItem>? = null,
    /** What was opened or cleared here, of a host that keeps no list. */
    val hidden: Set<Long> = emptySet(),
    /**
     * The host's project shells (`ListShells`, read after a snapshot) kept by `ShellChange` frames: null until the host
     * answered. An ended shell stays, marked exited, until the next listing: a screen showing it keeps its last output.
     */
    val shells: List<dev.agentmesh.gen.agentmesh.v1.Shell>? = null,
    /** The closed runs whose agents were not read yet, newest first: the older ones wait until somebody looks for them. */
    val unreadRuns: List<Run> = emptyList(),
    /** How many of them could not be read on this connection: given up until the next one. */
    val unreadable: Int = 0,
    /** The last read of the shells failed (an older host, a bad answer): a screen that waits for the list says so instead of waiting. */
    val shellsFailed: Boolean = false,
    /** The newest notice the user has read on any device (`Snapshot.activity_read`, `ReadMarked`); null from a host that keeps no marks. */
    val activityRead: Long? = null,
    /** The projects the host is making ready for a lead, or could not (`ListProjectStarts`): read after a snapshot and while one is at work. */
    val starts: List<dev.agentmesh.gen.agentmesh.v1.ProjectStart> = emptyList(),
    /** How many `ShellChange` frames arrived: a listing asked before one is older than what we hold. */
    val shellTouch: Int = 0,
    /** How many snapshots arrived: what an event carries can have been missed across one, so a screen reads again. */
    val snapshots: Int = 0,
    /** How many events each run saw (by run id): a screen showing its overview reads it again (debounced) when this moves. */
    val runEpoch: Map<String, Int> = emptyMap(),
    /** How many project-mode changes (`ModeChanged` with a repo) were seen: a screen showing a project's mode reads it again. */
    val modeEpoch: Int = 0,
    val cursor: Cursor? = null,
    val log: List<LogLine> = emptyList(),
) {
    /** The folder of General, the place for work of no project; empty on a host from before it, which has an Operator. */
    val generalPath: String get() = daemon?.takeIf { "general" in it.capabilitiesList }?.generalPath.orEmpty()
}

/** [r] as the app keeps it. A host with General marks a run as its Operator (`Run.setup`) for older apps only: here it is a lead like any other. */
private fun HostState.plain(r: Run): Run = if (r.setup && generalPath.isNotEmpty()) r.toBuilder().clearSetup().build() else r

const val MAX_LOG = 200

/** How many typed or withdrawn prompt ids are remembered, so a stale listing never brings one back: the newest. */
private const val MAX_DONE = 500

typealias Frame = SubscribeEventsResponse

/**
 * Applies one frame of the event stream. A snapshot replaces the open runs and their agents (a resync; the closed ones, which it leaves out, stay and are read beside it, [withClosedRuns]); a resume keeps them; an
 * event changes one thing. Pure, so the stream and its replay can be checked to give the same state.
 */
fun applyFrame(s: HostState, frame: Frame): HostState = when (frame.frameCase) {
    SubscribeEventsResponse.FrameCase.SNAPSHOT -> {
        val snap = frame.snapshot
        val runs = s.runs.filterValues { it.status == RunStatus.RUN_STATUS_CLOSED } + snap.runsList.associate { it.id to s.plain(it) }
        val agents = s.agents.filterValues { runs[it.runId]?.status == RunStatus.RUN_STATUS_CLOSED } + snap.agentsList.associateBy { it.id }
        // Messages of runs the host no longer lists go; those of the others stay (and are topped up by the loader).
        s.copy(
            synced = true, runs = runs, agents = agents, messages = s.messages.filterValues { it.runId in runs },
            messagesLoaded = s.messagesLoaded.filterTo(HashSet()) { it in runs }, messagesFailed = s.messagesFailed.filterTo(HashSet()) { it in runs },
            earlyDeliveries = emptyMap(), answers = s.answers.filterKeys { it in runs }, cursor = snap.cursor, prompts = s.prompts.filterKeys { it in agents }, snapshots = s.snapshots + 1,
            activityRead = if (snap.hasActivityRead()) snap.activityRead.seq else null,
            unread = if (snap.hasUnread()) snap.unread.noticesList.map { ActivityItem(it.seq, if (it.hasTime()) it.time.toMillis() else 0L, it.userNotice) } else null,
            // What was typed or taken back before the snapshot may have been requeued since, so the ids are forgotten, and a
            // listing asked before it is stale (the screens list again after a snapshot).
            promptsDone = emptySet(), promptTouch = s.promptTouch.filterKeys { it in agents }.mapValues { it.value + 1 },
        )
    }
    SubscribeEventsResponse.FrameCase.RESUMED -> s.copy(synced = true)
    SubscribeEventsResponse.FrameCase.EVENT -> applyEvent(s, frame.event)
    // What a working agent is running now: it changes the agent's state detail and no event is written for it. Never
    // replayed and not stored, so a resume or a snapshot is what the last event said.
    SubscribeEventsResponse.FrameCase.ACTIVITY -> {
        val a = s.agents[frame.activity.agentId]
        if (a == null || a.state != AgentState.AGENT_STATE_WORKING) s
        else s.withAgent(a.id) {
            it.setStateDetail(frame.activity.detail)
            if (frame.activity.hasTime()) it.setLastActivity(frame.activity.time)
        }
    }
    // A project shell opened or ended: ephemeral, like an activity frame (never replayed), so the list is read again after a snapshot.
    SubscribeEventsResponse.FrameCase.SHELL -> applyShell(s, frame.shell)
    else -> s
}

/** A `ShellChange`: an opened shell joins the list, an ended one stays marked exited. A list not read yet is left to its read, which is told to ask again. */
fun applyShell(s: HostState, c: dev.agentmesh.gen.agentmesh.v1.ShellChange): HostState {
    val touched = s.copy(shellTouch = s.shellTouch + 1)
    val shell = if (c.hasShell()) c.shell else return touched
    val list = s.shells ?: return touched
    val next = if (c.closed) list.map { if (it.id == shell.id) it.toBuilder().setExited(true).build() else it }
    else list.filter { it.id != shell.id } + shell
    return touched.copy(shells = next)
}

/** The user has read up to [seq]: of a run, or, with none, of the notices. It only moves forward. */
fun HostState.markedRead(runId: String, seq: Long): HostState {
    if (runId.isEmpty()) return copy(activityRead = activityRead?.coerceAtLeast(seq))
    // A lead's chat on screen reads its run's notices with its news.
    val left = unread?.filter { it.seq > seq || agents[it.notice.agentId]?.runId != runId }
    val run = runs[runId]?.takeIf { it.readSeq < seq } ?: return if (left == null || left.size == unread.size) this else copy(unread = left)
    return copy(unread = left, runs = runs + (runId to run.toBuilder().setReadSeq(seq).build()))
}

private fun applyEvent(s: HostState, e: Event): HostState {
    // Every event of a run may change its overview (an agent's state, a plan, a report, a pull request): a screen showing
    // it reads again, debounced, when this moves (never on a timer).
    val next = s.copy(
        cursor = Cursor.newBuilder().setGeneration(e.generation).setSeq(e.seq).build(),
        // What is new and what was read change nothing a screen reads again.
        runEpoch = if (e.runId.isNotEmpty() && !e.hasRunNews() && !e.hasRunUserWrote() && !e.hasReadMarked()) s.runEpoch + (e.runId to ((s.runEpoch[e.runId] ?: 0) + 1)) else s.runEpoch,
    )
    return when (e.payloadCase) {
        // Something new for the user in this run: its white dot.
        Event.PayloadCase.RUN_NEWS -> next.runs[e.runId]?.let { next.copy(runs = next.runs + (e.runId to it.toBuilder().setNewsSeq(e.seq).build())) } ?: next
        // The user wrote to this run's lead: its place in the leads' order.
        Event.PayloadCase.RUN_USER_WROTE -> if (e.runUserWrote.hasAt()) next.runs[e.runId]?.let { next.copy(runs = next.runs + (e.runId to it.toBuilder().setUserWroteAt(e.runUserWrote.at).build())) } ?: next else next
        // Read or cleared on some device. What was only seen stays.
        Event.PayloadCase.READ_MARKED -> when {
            e.readMarked.seenCount > 0 -> next
            e.readMarked.noticesCount > 0 -> next.dropNotices(e.readMarked.noticesList)
            else -> next.markedRead(e.runId, e.readMarked.seq)
        }
        // A run that starts while we listen has no history before this event: everything said in it comes as events,
        // so there is nothing for the loader to fetch and its messages are complete as they arrive.
        Event.PayloadCase.RUN_STARTED -> if (e.runStarted.hasRun()) {
            val r = s.plain(e.runStarted.run)
            next.copy(runs = s.runs + (r.id to r), messagesLoaded = if (r.id in s.runs) s.messagesLoaded else s.messagesLoaded + r.id)
        } else next
        Event.PayloadCase.PERMISSION_CHANGED -> if (e.permissionChanged.hasAnswer()) withAnswers(next, e.permissionChanged.answer.runId, listOf(e.permissionChanged.answer)) else next
        Event.PayloadCase.MESSAGE_SENT -> if (e.messageSent.hasMessage()) next.copy(messages = s.messages + (e.messageSent.message.id to e.messageSent.message)) else next
        Event.PayloadCase.MESSAGE_DELIVERED -> {
            val m = s.messages[e.messageDelivered.messageId]
            when {
                m != null -> next.copy(messages = s.messages + (m.id to m.toBuilder().apply { if (e.hasTime()) setDeliveredAt(e.time) }.build()))
                // Not loaded yet: remember it for the page that brings the message.
                // The oldest goes when there are too many: a delivery the page needs is more likely a recent one.
                e.hasTime() -> next.copy(earlyDeliveries = (if (s.earlyDeliveries.size >= MAX_EARLY) s.earlyDeliveries.entries.drop(1).associate { it.key to it.value } else s.earlyDeliveries) + (e.messageDelivered.messageId to e.time))
                else -> next
            }
        }
        Event.PayloadCase.SETTING_CHANGED -> {
            val ch = e.settingChanged
            val cur = s.settings[ch.key] ?: return next
            // The event carries the effective value now; a reset means the default applies again.
            val b = cur.toBuilder().setIsSet(!ch.toDefault)
            if (ch.hasValue()) b.setValue(ch.value) else if (ch.toDefault) b.setValue(cur.default)
            if (e.hasActor()) b.setUpdatedBy(e.actor)
            if (e.hasTime()) b.setUpdatedAt(e.time)
            next.copy(settings = s.settings + (cur.key to b.build()))
        }
        Event.PayloadCase.AGENT_SPAWNED -> if (e.agentSpawned.hasAgent()) next.copy(agents = s.agents + (e.agentSpawned.agent.id to e.agentSpawned.agent)) else next
        Event.PayloadCase.AGENT_STATE_CHANGED -> {
            val a = s.agents[e.agentId] ?: return next
            val ch = e.agentStateChanged
            val b = a.toBuilder().setState(ch.to).setStateDetail(ch.detail).setNeedsInput(ch.needsInput)
            // Gone quiet is no activity.
            if (e.hasTime() && ch.to != AgentState.AGENT_STATE_UNKNOWN) b.setLastActivity(e.time)
            next.copy(agents = s.agents + (a.id to b.build()), agentWaits = waitsAfter(s, a, ch.to), stops = s.stops - a.id)
        }
        Event.PayloadCase.AGENT_EXITED -> {
            val a = s.agents[e.agentId] ?: return next
            val b = a.toBuilder().setState(AgentState.AGENT_STATE_EXITED).setExitCode(e.agentExited.exitCode)
                .setStateDetail(e.agentExited.reason).setNeedsInput(0)
            if (e.hasTime()) b.setLastActivity(e.time)
            next.copy(agents = s.agents + (a.id to b.build()))
        }
        Event.PayloadCase.AGENT_ADOPTED -> {
            val a = s.agents[e.agentId] ?: return next
            next.copy(agents = s.agents + (a.id to a.toBuilder().setTerminalId(e.agentAdopted.terminalId).build()))
        }
        // A model change is a reopen of the same conversation (daemon/internal/daemon/reopen.go): the agent keeps its
        // identity and gets the new model, deny list, terminal and phase.
        Event.PayloadCase.AGENT_REOPEN_REQUESTED -> next.withAgent(e.agentId) { it.setPendingReopen(e.agentReopenRequested.reopen) }
        Event.PayloadCase.AGENT_REOPEN_DROPPED -> next.withAgent(e.agentId) { it.clearPendingReopen() }
        Event.PayloadCase.AGENT_REOPENED -> next.withAgent(e.agentId) {
            val r = e.agentReopened.reopen
            it.clearPendingReopen().setTerminalId(e.agentReopened.terminalId).setSessionId(e.agentReopened.sessionId)
                .setModel(r.model).setEffort(r.effort).setDenyEdits(r.denyEdits)
        }
        // Stopped on purpose (daemon/internal/daemon/retire.go): the process is gone, a message brings it back.
        Event.PayloadCase.AGENT_RETIRED -> next.withAgent(e.agentId) {
            it.setState(AgentState.AGENT_STATE_RETIRED).setNeedsInput(0).setStateDetail("").clearPendingReopen()
            if (e.hasTime()) it.setLastActivity(e.time)
        }
        Event.PayloadCase.RUN_STOPPED -> s.runs[e.runId]?.let { r ->
            next.copy(runs = s.runs + (r.id to r.toBuilder().setStatus(RunStatus.RUN_STATUS_CLOSED).build()))
        } ?: next
        // The host forgot a run (`DeleteRun`): it, its agents and what is held for them go.
        Event.PayloadCase.RUN_DELETED -> {
            val gone = s.agents.values.filter { it.runId == e.runId }.map { it.id }.toSet()
            next.copy(
                runs = s.runs - e.runId,
                unreadRuns = s.unreadRuns.filter { it.id != e.runId },
                agents = s.agents - gone,
                messages = s.messages.filterValues { it.runId != e.runId },
                prompts = s.prompts - gone,
                pullRequests = s.pullRequests - gone,
                leadLastMessages = s.leadLastMessages - gone,
                waiting = s.waiting?.filter { it.runId != e.runId },
                runEpoch = s.runEpoch - e.runId,
                answers = s.answers - e.runId,
            )
        }
        // Agents were deleted (`DeleteAgent`): they and what is held for them go.
        Event.PayloadCase.AGENTS_DELETED -> {
            val gone = e.agentsDeleted.agentIdsList.toSet()
            next.copy(
                agents = s.agents - gone,
                messages = s.messages.filterValues { it.from.id !in gone && it.toId !in gone },
                answers = s.answers.mapValues { (_, l) -> l.filter { it.agentId !in gone } },
                prompts = s.prompts - gone,
                pullRequests = s.pullRequests - gone,
                leadLastMessages = s.leadLastMessages - gone,
                waiting = s.waiting?.filter { it.agentId !in gone },
            )
        }
        // A PR's state or checks changed: it replaces what we hold for it (or is added), so the buckets follow a merge at once.
        Event.PayloadCase.PULL_REQUEST_CHANGED -> if (e.pullRequestChanged.hasPullRequest()) {
            val pr = e.pullRequestChanged.pullRequest
            next.copy(pullRequests = s.pullRequests + (pr.agentId to withPullRequest(s.pullRequests[pr.agentId], pr)))
        } else next
        // A run's title changed (`RenameRun`).
        Event.PayloadCase.RUN_RENAMED -> s.runs[e.runId]?.let { r ->
            next.copy(runs = s.runs + (r.id to r.toBuilder().setTitle(e.runRenamed.title).clearPastTitles().addAllPastTitles(e.runRenamed.pastTitlesList).build()))
        } ?: next
        // Another lead took the run, gave it back, or asks to (`mesh hand-over`); its agents' new parent comes with the next list (HostRefresher).
        Event.PayloadCase.RUN_LEAD_CHANGED -> if (e.runLeadChanged.hasRun()) next.copy(runs = s.runs + (e.runLeadChanged.run.id to s.plain(e.runLeadChanged.run))) else next
        // The lead's headline for the user (`mesh headline`): the home card and the overview show it.
        Event.PayloadCase.RUN_HEADLINE_CHANGED -> s.runs[e.runId]?.let { r ->
            val b = r.toBuilder().setHeadline(e.runHeadlineChanged.headline).setHeadlineSeq(e.seq)
            if (e.hasTime()) b.setHeadlineAt(e.time)
            next.copy(runs = s.runs + (r.id to b.build()))
        } ?: next
        // A mode changed (`SetMode`): a run's own is on its record (the event names the run); a project's has no run, so a
        // screen showing it reads again when the count moves.
        Event.PayloadCase.MODE_CHANGED -> if (e.modeChanged.repo.isEmpty()) s.runs[e.runId]?.let { r ->
            next.copy(runs = s.runs + (r.id to r.toBuilder().setMode(e.modeChanged.mode).setPace(e.modeChanged.pace).build()))
        } ?: next else next.copy(modeEpoch = s.modeEpoch + 1)
        // The language the user dictates in (`mesh language`): for one agent when the event names it, else for the run.
        Event.PayloadCase.LANGUAGE_CHANGED -> if (e.agentId.isNotEmpty()) next.withAgent(e.agentId) { it.setLanguage(e.languageChanged.language) }
        else s.runs[e.runId]?.let { r -> next.copy(runs = s.runs + (r.id to r.toBuilder().setLanguage(e.languageChanged.language).build())) } ?: next
        // What an agent is for (`mesh about`, or derived from its plan or task): its row in the tree and its header show it.
        Event.PayloadCase.AGENT_ABOUT_CHANGED -> next.withAgent(e.agentId) {
            it.setAbout(e.agentAboutChanged.about).setAboutSource(e.agentAboutChanged.source)
        }
        // The Activity list. A host's event always has a seq (without one it could not be ordered, keyed or marked seen); a frame
        // seen twice (a resume replays) is listed once; a later notice with the same tag replaces the earlier (`UserNotice.tag`).
        Event.PayloadCase.USER_NOTICE -> if (e.seq <= 0 || s.activity.any { it.seq == e.seq }) next
        else {
            val tag = e.userNotice.tag
            val kept = if (tag.isEmpty()) s.activity else s.activity.filter { it.notice.tag != tag }
            val item = ActivityItem(e.seq, if (e.hasTime()) e.time.toMillis() else 0L, e.userNotice)
            next.copy(activity = (kept + item).takeLast(MAX_ACTIVITY), unread = s.unread?.let { keptUnread(it, item) })
        }
        // The chat's queue: a prompt joins it, and leaves it once typed or taken back.
        Event.PayloadCase.PROMPT_QUEUED -> if (e.promptQueued.hasPrompt()) {
            val q = e.promptQueued.prompt
            // A requeue (its typing never reached the terminal) is queued again, so it is no longer done.
            val list = (s.prompts[q.agentId].orEmpty().filter { it.id != q.id } + q).sortedBy { it.createdMillis() }
            next.copy(promptsDone = s.promptsDone - q.id, prompts = s.prompts + (q.agentId to list), promptTouch = s.touched(q.agentId))
        } else next
        Event.PayloadCase.PROMPT_TYPED -> next.promptGone(e.agentId, e.promptTyped.promptId)
        Event.PayloadCase.PROMPT_WITHDRAWN -> next.promptGone(e.agentId, e.promptWithdrawn.promptId)
        Event.PayloadCase.AGENT_PHASE_CHANGED -> next.withAgent(e.agentId) { it.setPhase(e.agentPhaseChanged.to) }
        Event.PayloadCase.AGENT_WAITS_CHANGED -> next.withAgent(e.agentId) { if (e.agentWaitsChanged.hasWaits()) it.setWaits(e.agentWaitsChanged.waits) else it.clearWaits() }
        Event.PayloadCase.AGENT_STEP_CHANGED -> next.withAgent(e.agentId) { it.setStep(e.agentStepChanged.to) }
        Event.PayloadCase.AGENT_ATIS_CHANGED -> next.withAgent(e.agentId) { it.setAtis(e.agentAtisChanged.to) }
        // An asker or reviewer given a change task is a worker from now on (daemon takeChange).
        Event.PayloadCase.AGENT_ROLE_CHANGED -> next.withAgent(e.agentId) { it.setRole(e.agentRoleChanged.to) }
        else -> next
    }
}

private fun QueuedPrompt.createdMillis(): Long = if (hasCreatedAt()) createdAt.seconds * 1000 + createdAt.nanos / 1_000_000 else 0L

private fun HostState.touched(agentId: String): Map<String, Int> = promptTouch + (agentId to ((promptTouch[agentId] ?: 0) + 1))

private fun HostState.promptGone(agentId: String, id: String): HostState {
    val list = prompts[agentId]
    return copy(
        prompts = if (list?.any { it.id == id } == true) prompts + (agentId to list.filter { it.id != id }) else prompts,
        promptsDone = (promptsDone + id).let { if (it.size > MAX_DONE) it.toList().takeLast(MAX_DONE).toSet() else it }, promptTouch = touched(agentId),
    )
}

/**
 * An agent's queue as the host listed it, which replaces what we hold for it, unless the queue changed here since the
 * listing was asked for ([touchedAt], the agent's `promptTouch` then): what we hold is newer than the answer.
 */
fun withPrompts(s: HostState, agentId: String, list: List<QueuedPrompt>, touchedAt: Int): HostState =
    if ((s.promptTouch[agentId] ?: 0) != touchedAt) s else s.copy(prompts = s.prompts + (agentId to list.filter { it.id !in s.promptsDone }))

/** A prompt the host answered as queued, added before its event arrives (the event replaces it). */
fun withQueued(s: HostState, q: QueuedPrompt): HostState {
    val list = s.prompts[q.agentId].orEmpty()
    return if (list.any { it.id == q.id } || q.id in s.promptsDone) s else s.copy(prompts = s.prompts + (q.agentId to list + q), promptTouch = s.touched(q.agentId))
}

/** A prompt taken back, removed at once and for good (its event follows; an older listing does not bring it back). */
fun withoutPrompt(s: HostState, agentId: String, id: String): HostState = s.promptGone(agentId, id)

private fun HostState.withAgent(id: String, change: (Agent.Builder) -> Unit): HostState {
    val a = agents[id] ?: return this
    return copy(agents = agents + (id to a.toBuilder().also(change).build()))
}

/** Adds messages (a loaded page) to the ones we have; one we already have, which events may have updated, is kept. */
fun mergeMessages(s: HostState, page: List<Message>): HostState {
    val merged = s.messages.toMutableMap()
    var early = s.earlyDeliveries
    for (m in page) {
        if (m.id in merged) continue
        val at = early[m.id]
        merged[m.id] = if (at != null && !m.hasDeliveredAt()) m.toBuilder().setDeliveredAt(at).build() else m
        if (at != null) early = early - m.id
    }
    return s.copy(messages = merged, earlyDeliveries = early)
}

private const val MAX_EARLY = 200

/** A fresh listing of settings replaces what we have (the schema can differ after a daemon update). */
fun withSettings(s: HostState, list: List<Setting>): HostState = s.copy(settings = list.associateBy { it.key })

/** [mine] (or a new entry for the agent) with [pr] replacing the PR of its url, or added. */
fun withPullRequest(mine: AgentPullRequests?, pr: dev.agentmesh.gen.agentmesh.v1.PullRequest): AgentPullRequests {
    val b = (mine ?: AgentPullRequests.newBuilder().setAgentId(pr.agentId).build()).toBuilder()
    val i = b.pullRequestsList.indexOfFirst { it.url == pr.url }
    if (i >= 0) b.setPullRequests(i, pr) else b.addPullRequests(pr)
    return b.build()
}

/** The host's answer to `ListWaiting`, which replaces the last one. */
fun withWaiting(s: HostState, list: List<Waiting>): HostState = s.copy(waiting = list)

/** A run's listed answers, put together with those the events brought. */
fun withAnswers(s: HostState, runId: String, list: List<PermissionAnswer>): HostState {
    val byId = LinkedHashMap<String, PermissionAnswer>()
    (s.answers[runId].orEmpty() + list).forEach { byId[it.id] = it }
    return s.copy(answers = s.answers + (runId to byId.values.sortedWith(compareBy({ it.at.seconds }, { it.at.nanos }))))
}

/** The host's answer to `ListPermissions`, which replaces the last one. */
fun withPermissions(s: HostState, list: List<PendingPermission>): HostState = s.copy(permissions = list)

/**
 * The host's answer to `ListAgentWaits`, which replaces the last one; a wait that did not change keeps its object, so a
 * row that shows it is not redrawn (`AgentWait` is a generated message with value equality, so this only skips the copy).
 * [asked] is what was known when the host was asked: a turn that ended since is not in the answer, and the host is asked
 * again for that one.
 */
fun withAgentWaits(s: HostState, rows: List<AgentWaitRow>, asked: Map<String, AgentWait>): HostState {
    val next = LinkedHashMap<String, AgentWait>(rows.size)
    for (r in rows) if (r.hasWait()) {
        // Everything that shows or compares its end does so by this device's clock.
        val wait = if (r.wait.hasUntil()) r.wait.toBuilder().apply { until = until.toBuilder().setSeconds(until.seconds - s.clockSkewMs / 1000).build() }.build() else r.wait
        next[r.agentId] = s.agentWaits[r.agentId]?.takeIf { it == wait } ?: wait
    }
    for ((id, w) in s.agentWaits) if (w.kind == AgentWaitKind.AGENT_WAIT_KIND_UNSPECIFIED && asked[id]?.kind != w.kind) next[id] = w
    if (next.keys == s.agentWaits.keys && next.all { (k, v) -> s.agentWaits[k] === v }) return if (s.waitsRead) s else s.copy(waitsRead = true)
    return s.copy(agentWaits = next, waitsRead = true)
}

/** The host's answer to `ListLeadLastMessages`, which replaces the last one; an unchanged entry keeps its object. */
fun withLeadLastMessages(s: HostState, list: List<LeadLastMessage>): HostState {
    val next = LinkedHashMap<String, LeadLastMessage>(list.size)
    for (m in list) next[m.agentId] = s.leadLastMessages[m.agentId]?.takeIf { it == m } ?: m
    return if (next == s.leadLastMessages) s else s.copy(leadLastMessages = next)
}

/** The rows of the same answer that say why an agent can't answer. */
fun withStops(s: HostState, rows: List<AgentStop>): HostState =
    rows.associateBy { it.agentId }.let { if (it == s.stops) s else s.copy(stops = it) }

/** The host could not say them: an agent whose turn ended meanwhile is idle, as far as anyone knows. */
fun withoutAgentWaits(s: HostState): HostState = s.copy(waitsRead = false, agentWaits = s.agentWaits.filterValues { it.kind != AgentWaitKind.AGENT_WAIT_KIND_UNSPECIFIED })

/**
 * A wait is of the turn before it. Until the host says the new one, which it is asked at once, the agent is not shown as
 * idle for a moment: it may be waiting.
 */
private fun waitsAfter(s: HostState, a: Agent, to: AgentState): Map<String, AgentWait> = when {
    to != AgentState.AGENT_STATE_IDLE -> s.agentWaits - a.id
    s.waitsRead && a.state == AgentState.AGENT_STATE_WORKING -> s.agentWaits + (a.id to AgentWait.getDefaultInstance())
    else -> s.agentWaits
}

/**
 * Takes a full listing's word on the closed runs: those the host no longer has go, with their agents. What is still to be read
 * (a run not held, or held with another record) is [HostState.unreadRuns], newest first.
 */
fun withClosedRuns(s: HostState, runs: List<Run>): HostState {
    val all = runs.map(s::plain)
    val listed = all.mapTo(HashSet()) { it.id }
    val gone = s.runs.values.filter { it.status == RunStatus.RUN_STATUS_CLOSED && it.id !in listed }.mapTo(HashSet()) { it.id }
    val unread = all.filter { it.status == RunStatus.RUN_STATUS_CLOSED && s.runs[it.id].let { held -> held == null || held.status == RunStatus.RUN_STATUS_CLOSED && held != it } }
    return s.copy(
        runs = if (gone.isEmpty()) s.runs else s.runs - gone, agents = if (gone.isEmpty()) s.agents else s.agents.filterValues { it.runId !in gone },
        unreadRuns = unread.sortedByDescending { it.createdAt.toMillis() }, unreadable = 0,
    )
}

/** Takes closed runs in with their agents; one that was opened again meanwhile is left to its events. */
fun withRunAgents(s: HostState, read: List<Pair<Run, List<Agent>>>): HostState {
    val ids = read.mapTo(HashSet()) { it.first.id }
    // One deleted while it was read is no longer among the unread.
    val taken = read.filter { (r, _) -> s.unreadRuns.any { it.id == r.id } && s.runs[r.id]?.status != RunStatus.RUN_STATUS_OPEN }
    val replaced = taken.mapTo(HashSet()) { it.first.id }
    return s.copy(
        runs = s.runs + taken.associate { it.first.id to it.first },
        agents = s.agents.filterValues { it.runId !in replaced } + taken.flatMap { it.second }.associateBy { it.id },
        unreadRuns = s.unreadRuns.filter { it.id !in ids },
    )
}

/** The host's answer to `ListPullRequests`, which replaces the last one. */
fun withPullRequests(s: HostState, list: List<AgentPullRequests>): HostState = s.copy(pullRequests = list.associateBy { it.agentId })
