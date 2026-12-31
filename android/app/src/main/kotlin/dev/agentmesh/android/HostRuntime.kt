package dev.agentmesh.android

import dev.agentmesh.android.store.withAnswers
import com.google.protobuf.Value
import dev.agentmesh.android.notify.Notice
import dev.agentmesh.android.notify.noticeFor
import dev.agentmesh.android.store.withClosedRuns
import dev.agentmesh.android.store.withRunAgents
import dev.agentmesh.android.store.MessageLoader
import dev.agentmesh.android.store.mergeMessages
import dev.agentmesh.android.store.withPermissions
import dev.agentmesh.android.store.withPrompts
import dev.agentmesh.android.store.withQueued
import dev.agentmesh.android.store.withoutPrompt
import dev.agentmesh.gen.agentmesh.v1.GetLocalMemoryResponse
import dev.agentmesh.gen.agentmesh.v1.MemoryChoice
import dev.agentmesh.gen.agentmesh.v1.MemoryPromptChoice
import dev.agentmesh.gen.agentmesh.v1.SetLocalMemoryRequest
import dev.agentmesh.gen.agentmesh.v1.QueuedPrompt
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentPhase
import dev.agentmesh.gen.agentmesh.v1.RunStatus
import dev.agentmesh.gen.agentmesh.v1.StartSetupResponse
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.delay
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.first
import dev.agentmesh.gen.agentmesh.v1.Message
import dev.agentmesh.gen.agentmesh.v1.MessageType
import dev.agentmesh.gen.agentmesh.v1.SendMessageResponse
import kotlinx.coroutines.channels.BufferOverflow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.SharedFlow
import dev.agentmesh.android.derive.startAtWork
import dev.agentmesh.android.hosts.Host
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.hosts.HostRepository
import dev.agentmesh.android.net.ApiException
import dev.agentmesh.android.net.ConnectionSink
import dev.agentmesh.android.net.HostConnection
import dev.agentmesh.android.net.MeshApi
import dev.agentmesh.android.net.Route
import dev.agentmesh.android.net.RouteException
import dev.agentmesh.android.net.isPreambleWord
import dev.agentmesh.android.net.splitHostPort
import dev.agentmesh.android.store.ConnState
import dev.agentmesh.android.store.Frame
import dev.agentmesh.android.store.HostState
import dev.agentmesh.android.store.HostRefresher
import dev.agentmesh.android.store.LogLine
import dev.agentmesh.android.store.MAX_LOG
import dev.agentmesh.android.store.applyFrame
import dev.agentmesh.android.store.applyShell
import dev.agentmesh.android.store.markedRead
import dev.agentmesh.android.store.dropNotices
import dev.agentmesh.android.store.withSettings
import dev.agentmesh.android.store.toMillis
import dev.agentmesh.gen.agentmesh.v1.Cursor
import dev.agentmesh.gen.agentmesh.v1.HelloResponse
import dev.agentmesh.gen.agentmesh.v1.Setting
import dev.agentmesh.gen.agentmesh.v1.UpdateDaemonResponse
import dev.agentmesh.gen.agentmesh.v1.ViewRequest
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.flow.updateAndGet
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withTimeoutOrNull
import kotlinx.coroutines.launch
import java.util.concurrent.atomic.AtomicInteger

/** How many of the runs that are over are read by themselves, and how many at a time. */
private const val CLOSED_AT_ONCE = 30
private const val CLOSED_BESIDE = 6
/** How long before a notice already told as seen is told again. */
private const val SEEN_AGAIN_NS = 60_000_000_000L

/** The plan or question the action is about was answered meanwhile (by the lead or on another device). */
class AlreadyAnswered(message: String = t("This was already answered")) : Exception(message)

/** The host isn't connected, so an action that would be sent now can't be (and isn't kept to be sent on a later connection). */
class NotConnected : Exception(t("Not connected to the host"))

/** The agent has no plan or question waiting for an answer, so there is nothing for this action to answer. */
class NothingToAnswer(message: String) : Exception(message)

/** The app doesn't know this agent's conversation (yet), so it can't tell what an answer would answer. */
class NotLoaded(message: String) : Exception(message)

/**
 * One host as the app runs it: its connection, and the state built only from that connection's snapshot and
 * events. The UI reads [state] and calls [api] for its actions; nothing else reaches the host.
 */
class HostRuntime(
    val hostId: String,
    private val repo: HostRepository,
    /** The client for one route; may throw [RouteException]. The token is read when a request is made. */
    private val newApi: (Route, () -> String) -> MeshApi,
    private val scope: CoroutineScope,
    private val now: () -> Long = System::currentTimeMillis,
    random: () -> Double = Math::random,
    heartbeatMs: Long = 15_000,
    messageRetryMs: Long = 1_000,
    private val outboxStore: dev.agentmesh.android.chat.OutboxStore? = null,
) : ConnectionSink {
    private val _state = MutableStateFlow(HostState())
    val state: StateFlow<HostState> get() = _state

    /** The route in use: the one that last worked, and the next after each failure. */
    private val route = AtomicInteger(0)
    @Volatile private var current: MeshApi? = null

    private val _notices = MutableSharedFlow<Notice>(extraBufferCapacity = 64, onBufferOverflow = BufferOverflow.DROP_OLDEST)

    /** What just happened that the user may want to know: live events only (see [noticeFor]). */
    val notices: SharedFlow<Notice> get() = _notices

    /** Whether a person is at a computer, as the host says: this phone's own notifications of it wait, as its pushes do. */
    @Volatile var elsewhere = false
        private set
    private val _left = MutableSharedFlow<Unit>(extraBufferCapacity = 1, onBufferOverflow = BufferOverflow.DROP_OLDEST)

    /** Nobody is at a computer any more. */
    val left: SharedFlow<Unit> get() = _left

    private val _marks = MutableSharedFlow<Pair<String, dev.agentmesh.gen.agentmesh.v1.ReadMarked>>(extraBufferCapacity = 64, onBufferOverflow = BufferOverflow.DROP_OLDEST)

    /** Read, cleared or seen on some device, live: the run it was, and what. */
    val marks: SharedFlow<Pair<String, dev.agentmesh.gen.agentmesh.v1.ReadMarked>> get() = _marks

    private val _sent = MutableSharedFlow<Message>(extraBufferCapacity = 16, onBufferOverflow = BufferOverflow.DROP_OLDEST)

    /** Each message one agent sent another, as it is sent: live ones only, for the light that shows it on its way. */
    val sent: SharedFlow<Message> get() = _sent

    private val _connected = MutableSharedFlow<Unit>(extraBufferCapacity = 1, onBufferOverflow = BufferOverflow.DROP_OLDEST)

    /** Once per connection that became ready (a state flow would fold a quick reconnect into "still ready"). */
    val connected: SharedFlow<Unit> get() = _connected

    private val _viewAsks = MutableSharedFlow<ViewRequest>(extraBufferCapacity = 16, onBufferOverflow = BufferOverflow.DROP_OLDEST)

    /**
     * An agent or the CLI asked the app to show a view (`OpenView`): ephemeral, like the desktop's `view` frame, so it
     * rides a flow of its own and never the snapshot state (a replayed stream must not ask again). The UI acts on it as a
     * toast it opens or dismisses, or at once when this host's `app.open_views` is on.
     */
    val viewAsks: SharedFlow<ViewRequest> get() = _viewAsks

    // One per snapshot or resume: what is loaded for a connection is loaded for each one, however quickly a drop and a
    // return follow each other (a state flow of "synced" would fold them into "still synced").
    // The replay is for a connection that is there before the first reader is.
    private val _synced = MutableSharedFlow<Unit>(replay = 1, onBufferOverflow = BufferOverflow.DROP_OLDEST)

    private val loader = MessageLoader(scope, { current }, { _state.value }, { f -> _state.update(f) }, ::log, messageRetryMs)

    val connection = HostConnection(scope, ::buildApi, this, now, random, heartbeatMs = heartbeatMs, routeCount = { host?.routes?.size ?: 1 })
    /** What the stream doesn't carry (who waits on the user, the pull requests, quiet agents), read again when it may have changed. */
    private val refresher = HostRefresher(scope, { current }, { _state.value }, { f -> _state.update(f) }, ::log)
    private var watcher: Job? = null
    private var settingsReload: Job? = null
    private val settingsGen = AtomicInteger(0)

    val host: Host? get() = repo.get(hostId)

    private fun buildApi(): MeshApi {
        val h = host ?: throw RouteException(t("this host was removed"))
        if (h.routes.isEmpty()) throw RouteException(t("this host has no route"))
        // A token the Keystore can no longer open (a restored backup, a new lock screen) is the user's to re-enter.
        if (repo.token(hostId) == null) throw RouteException(t("this device can't read the saved token: edit the host and enter it again"))
        // The route that last worked, then the others in order: one that can't be used at all (a bad address) is
        // skipped here, so it doesn't stop the host while another route would do.
        var firstError: RouteException? = null
        for (i in h.routes.indices) {
            val r = h.routes[(route.get() + i) % h.routes.size]
            try {
                val api = newApi(r) { repo.token(hostId) ?: "" }
                route.set((route.get() + i) % h.routes.size)
                current = api
                return api
            } catch (e: RouteException) {
                if (firstError == null) firstError = e
            }
        }
        throw firstError!!
    }

    fun start() {
        connection.start()
        refresher.start()
        resumeOutbox()
        // The host's settings come once a connection is synced.
        watcher = scope.launch {
            _synced.collect {
                loadMessages()
                scope.launch { loadClosedRuns() }
                loadSettings()
                loadProfiles()
                reloadAccounts()
            }
        }
    }

    fun stop() {
        connection.stop()
        refresher.stop()
        watcher?.cancel()
        sendJobs.values.forEach { it.cancel() }
    }

    fun nudge() = connection.nudge()

    /** Load the stored messages of every open run (a synced connection does it by itself). */
    fun loadMessages() = loader.load(_state.value.runs.values.filter { it.status == RunStatus.RUN_STATUS_OPEN })

    /** The messages of the run a chat is open on, when they are not here: a closed run's are read only then. */
    fun needMessages(runId: String) { if (runId.isNotEmpty()) loader.ensure(runId) }

    /**
     * The runs that are over, which no snapshot has: a closed run changes no more, so after a reconnect only those not held (or with
     * another record) are read, the newest [CLOSED_AT_ONCE] now and the older ones with [loadOlderRuns].
     */
    private suspend fun loadClosedRuns() {
        val all = try { awaitApi().listRuns() } catch (e: CancellationException) { throw e } catch (e: Exception) { return log("couldn't read the runs that are over: ${e.message ?: e.javaClass.simpleName}") }
        _state.update { withClosedRuns(it, all) }
        readClosed(CLOSED_AT_ONCE)
    }

    /** Reads the runs that are over and not read yet: somebody opened the list of them, searches, or came by the address of one. */
    fun loadOlderRuns() { if (_state.value.unreadRuns.isNotEmpty()) scope.launch { readClosed(Int.MAX_VALUE) } }

    private val closedReads = kotlinx.coroutines.sync.Mutex()

    private suspend fun readClosed(most: Int) = closedReads.withLock {
        for (some in _state.value.unreadRuns.take(most).chunked(CLOSED_BESIDE)) {
            val read = kotlinx.coroutines.coroutineScope { some.map { run -> async { run to runAgents(run.id) } }.awaitAll() }
            val failed = read.filter { it.second == null }.mapTo(HashSet()) { it.first.id }
            _state.update { s ->
                withRunAgents(s, read.mapNotNull { (run, agents) -> agents?.let { run to it } })
                    .let { it.copy(unreadRuns = it.unreadRuns.filter { r -> r.id !in failed }, unreadable = it.unreadable + failed.size) }
            }
        }
    }

    /** The agents of a run that is over, tried twice; null when they can't be read. */
    private suspend fun runAgents(runId: String): List<Agent>? {
        repeat(2) {
            try { return awaitApi().listRunAgents(runId) } catch (e: CancellationException) { throw e } catch (e: Exception) { log("couldn't read a run that is over: ${e.message ?: e.javaClass.simpleName}") }
        }
        return null
    }

    /** Try again the runs whose load gave up; the others are left as they are. */
    /** Reads how a run's held prompts were answered; a failure leaves what the events brought. */
    suspend fun loadAnswers(runId: String) {
        val list = try { awaitApi().listAnswers(runId) } catch (e: CancellationException) { throw e } catch (e: Exception) { return }
        _state.update { withAnswers(it, runId, list) }
    }

    fun reloadMessages() = loader.load(_state.value.runs.values.filter { it.id in _state.value.messagesFailed })

    /**
     * Reads an agent's queued prompts ([MeshApi.listPrompts]) into the state. A listing asked before the queue changed here
     * is stale: it asks again (a few times at most) until one isn't. A failure leaves what is held (the events keep it).
     */
    suspend fun refreshPrompts(agentId: String) {
        repeat(5) {
            val asked = _state.value.promptTouch[agentId] ?: 0
            val list = try { awaitApi().listPrompts(agentId) } catch (e: CancellationException) { throw e } catch (e: Exception) { return }
            if ((_state.value.promptTouch[agentId] ?: 0) == asked) { _state.update { withPrompts(it, agentId, list, asked) }; return }
        }
    }

    /**
     * Reads the host's project shells (`ListShells`). A `ShellChange` frame that arrives while the answer is out makes it older
     * than what is held, so it is asked again (a few times), and the last answer stands.
     */
    suspend fun refreshShells(again: Boolean = true, tries: Int = 3) {
        repeat(tries) { attempt ->
            val asked = _state.value.shellTouch
            val list = try { awaitApi().listShells() } catch (e: CancellationException) { throw e } catch (e: Exception) { log("couldn't list the host's shells: ${e.message ?: e.javaClass.simpleName}"); _state.update { it.copy(shellsFailed = true) }; return }
            if (_state.value.shellTouch == asked || attempt == tries - 1) {
                _state.update { it.copy(shells = list, shellsFailed = false) }
                // The last try is kept even if a frame came meanwhile, and the list is read once more behind it.
                if (again && _state.value.shellTouch != asked) scope.launch { refreshShells(again = false, tries = 1) }
                return
            }
        }
    }

    /** Starts a shell in [repo] and shows it at once (its `ShellChange` frame brings it too, and is the same shell). */
    suspend fun openShell(repo: String, group: String = ""): dev.agentmesh.gen.agentmesh.v1.Shell {
        val shell = connectedApi().openShell(repo, group)
        val unread = _state.value.shells == null
        _state.update { s -> applyShell(s, dev.agentmesh.gen.agentmesh.v1.ShellChange.newBuilder().setShell(shell).build()).let { if (it.shells == null) it.copy(shells = listOf(shell)) else it } }
        // A list never read (the read after the snapshot failed): this shell shows at once (its screen must not say the list can't be read),
        // and the host's others are read now, the failure staying until a read succeeds.
        if (unread) scope.launch { refreshShells() }
        return shell
    }

    /** Ends a shell: gone from the list at once. */
    suspend fun closeShell(id: String) {
        connectedApi().closeShell(id)
        // Counted as a change: a list that was out meanwhile may still hold it, and is asked for again.
        _state.update { s -> s.copy(shells = s.shells?.filter { it.id != id }, shellTouch = s.shellTouch + 1) }
    }

    /**
     * The user reads up to [seq] of a run (or, with none, of the notices): at once here, then on their other devices. A write
     * that fails is tried again: a stream that resumes would not correct what shows here.
     */
    fun markRead(runId: String, seq: Long) {
        val s = _state.value
        val had = (if (runId.isEmpty()) s.activityRead else s.runs[runId]?.readSeq) ?: return
        if (seq <= had || s.daemon?.actor?.class_ == dev.agentmesh.gen.agentmesh.v1.ActorClass.ACTOR_CLASS_READ_ONLY_DEVICE) return
        _state.update { it.markedRead(runId, seq) }
        send { markRead(runId, seq) }
    }

    /** These notices were opened or cleared: they leave at once, and the host is told when it keeps the list. */
    fun markNotices(seqs: List<Long>) {
        if (seqs.isEmpty()) return
        val keeps = _state.value.unread != null
        _state.update { it.dropNotices(seqs) }
        if (keeps && !readOnly()) send { markNotices(seqs) }
    }

    /** The notices this phone told the host it saw: its own notifications of them stay up. */
    val saw: MutableMap<Long, Long> = java.util.concurrent.ConcurrentHashMap()

    /** The user saw these here, without reading them. */
    fun markSeen(seqs: List<Long>) {
        if (_state.value.unread == null || readOnly()) return
        // Told again after a while: a question comes back to the phone when the user leaves it unanswered.
        val now = System.nanoTime()
        val fresh = seqs.distinct().filter { it > 0 && saw[it].let { at -> at == null || now - at >= SEEN_AGAIN_NS } }
        fresh.forEach { saw[it] = now }
        if (fresh.isNotEmpty()) send { markSeen(fresh) }
    }

    private fun readOnly() = _state.value.daemon?.actor?.class_ == dev.agentmesh.gen.agentmesh.v1.ActorClass.ACTOR_CLASS_READ_ONLY_DEVICE

    /** A mark that fails is tried again: a stream that resumes would not correct what shows here. */
    private fun send(mark: suspend MeshApi.() -> Unit) {
        scope.launch {
            for (wait in listOf(2_000L, 15_000L, 120_000L)) {
                try { awaitApi().mark(); return@launch } catch (e: CancellationException) { throw e } catch (e: Exception) { log("couldn't mark it read: ${e.message ?: e.javaClass.simpleName}") }
                delay(wait)
            }
        }
    }

    /** Whether the host can clone, create or adopt a project for a lead (an older one starts leads only in the projects it knows). */
    val startsProjects: Boolean get() = "project_start" in _state.value.daemon?.capabilitiesList.orEmpty()

    private var startsJob: Job? = null

    /** Reads the project starts, then each second while one is at work: a start made before the app was closed shows again too. */
    @Synchronized
    private fun followStarts() {
        if (!startsProjects) return
        startsJob?.cancel()
        startsJob = scope.launch {
            while (true) {
                val list = try { awaitApi().listProjectStarts() } catch (e: CancellationException) { throw e } catch (e: Exception) { log("couldn't read the project starts: ${e.message ?: e.javaClass.simpleName}"); null }
                if (list != null) _state.update { it.copy(starts = list) }
                val busy = (list ?: _state.value.starts).filter(::startAtWork)
                if (busy.isEmpty()) return@launch
                // One that only waits for room is looked at seldom.
                delay(if (busy.all { it.state == dev.agentmesh.gen.agentmesh.v1.ProjectStartState.PROJECT_START_STATE_WAITING }) 4_000 else 1_000)
            }
        }
    }

    /**
     * Starts a lead in a place that is no project yet ([place], as `CheckPlace` answered; [name] when the user gave the folder
     * one). The host does the work and keeps the message, so it goes on when the app closes. A refusal stops the run made for it.
     */
    suspend fun startProject(text: String, c: dev.agentmesh.android.derive.DraftChoice, place: dev.agentmesh.gen.agentmesh.v1.CheckPlaceResponse, name: String, github: Boolean = false): String {
        val api = connectedApi()
        val msg = text.trim()
        require(msg.isNotEmpty()) { t("Write the first message.") }
        val run = api.startRun(dev.agentmesh.android.derive.titleOf(msg), autoTitle = true)
        try {
            prepareRun(api, run.id, c)
            val p = place.place
            val new = p.kind == dev.agentmesh.gen.agentmesh.v1.PlaceKind.PLACE_KIND_NEW
            val remote = p.kind == dev.agentmesh.gen.agentmesh.v1.PlaceKind.PLACE_KIND_REMOTE
            val start = api.startProject(
                if (new || remote) "" else p.path, if (remote) p.url else "", if (new) name.ifEmpty { p.name } else if (remote) name else "", place.firstCommit.seen,
                dev.agentmesh.android.net.SpawnSpec(run.id, "", "lead", dev.agentmesh.gen.agentmesh.v1.AgentRole.AGENT_ROLE_ROOT, c.kind, c.tier, c.model, c.effort, msg, launch = c.launch, account = c.account),
                github = new && github, expectedPath = if (new) p.path else "",
            )
            _state.update { s -> s.copy(starts = listOf(start) + s.starts.filter { it.id != start.id }) }
            followStarts()
            return start.id
        } catch (e: Exception) {
            runCatching { api.stopRun(run.id) }
            throw e
        }
    }

    /** Cancels a project start or forgets a failed one; its empty run is stopped with it. */
    suspend fun endStart(id: String, keepRun: Boolean = false) {
        connectedApi().endProjectStart(id, keepRun)
        _state.update { s -> s.copy(starts = s.starts.filter { it.id != id }) }
        followStarts()
    }

    /** What a draft's run keeps of its own before its lead starts: the mode, the pace and the language the user picked. */
    private suspend fun prepareRun(api: MeshApi, runId: String, c: dev.agentmesh.android.derive.DraftChoice) {
        if (c.mode.isNotEmpty() || c.pace.isNotEmpty()) api.setMode(runId = runId, mode = c.mode, pace = c.pace)
        if (c.language.isNotEmpty()) api.setLanguage(runId = runId, language = c.language)
    }

    /**
     * Sends a prompt to an agent's terminal ([MeshApi.promptAgent]) and shows it in the queue when the host queued it. It
     * runs in the runtime's own scope, so leaving the chat while it is in flight neither cancels it nor repeats it: a caller
     * that is gone gets no answer, and the prompt is either sent or not.
     */
    suspend fun prompt(agentId: String, text: String): QueuedPrompt? {
        val api = connectedApi()
        // A failure reaches the caller only: the runtime's scope is not cancelled by it (a scope without a supervisor would be).
        return scope.async(SupervisorJob(scope.coroutineContext[Job])) { api.promptAgent(agentId, text)?.also(::noteQueued) }.await()
    }

    // ── The prompts sent from the chat, until the host has them ──

    private val _outbox = MutableStateFlow(dev.agentmesh.android.chat.outgoingFromJson(outboxStore?.load(hostId)))

    /** What the user sent and the host has not taken yet (sending, waiting for a connection, refused) or has typed and the record not shown yet. */
    val outbox: StateFlow<List<dev.agentmesh.android.chat.Outgoing>> get() = _outbox

    private val sendLock = kotlinx.coroutines.sync.Mutex()
    private val sendJobs = java.util.concurrent.ConcurrentHashMap<String, Job>()
    private val outSeq = AtomicInteger(0)
    private val outboxLock = Any()

    private fun changeOutbox(change: (List<dev.agentmesh.android.chat.Outgoing>) -> List<dev.agentmesh.android.chat.Outgoing>) {
        // The update and the save are one step: two changes close together must not be stored out of order.
        synchronized(outboxLock) {
            val after = _outbox.updateAndGet(change)
            outboxStore?.save(hostId, dev.agentmesh.android.chat.outgoingToJson(after))
        }
    }

    private fun changeOne(id: String, change: (dev.agentmesh.android.chat.Outgoing) -> dev.agentmesh.android.chat.Outgoing) =
        changeOutbox { l -> l.map { if (it.id == id) change(it) else it } }

    /**
     * A prompt from the chat, shown at once as the user's bubble and sent in order with the others: now when connected, else when
     * the connection is back (it can be taken back meanwhile). The host's copy (its queue, or the record) takes its place.
     */
    fun say(agentId: String, text: String, sendNow: Boolean = false): String {
        val id = "out-${now()}-${outSeq.incrementAndGet()}"
        val ready = _state.value.conn is ConnState.Ready
        // "Now" is for now: with no connection it waits as a plain prompt (queued when it goes), not an interruption of a turn that may be over.
        changeOutbox { it + dev.agentmesh.android.chat.Outgoing(id, agentId, text, now(), if (ready) dev.agentmesh.android.chat.OutState.Sending else dev.agentmesh.android.chat.OutState.Waiting, sendNow = sendNow && ready) }
        deliver(id)
        return id
    }

    /** Sends the prompts restored from the device that were waiting for a connection. Once, at start. */
    private fun resumeOutbox() { _outbox.value.filter { it.state == dev.agentmesh.android.chat.OutState.Waiting }.forEach { deliver(it.id) } }

    private fun deliver(id: String) {
        // Lazy, so the job is in the map before it can finish (and remove itself).
        val job = scope.launch(start = kotlinx.coroutines.CoroutineStart.LAZY) {
            try {
                sendLock.withLock {
                    while (true) {
                        val o = _outbox.value.firstOrNull { it.id == id } ?: return@withLock
                        // Nothing for a connection to wait for in a refused prompt.
                        if (o.state == dev.agentmesh.android.chat.OutState.Failed || o.state == dev.agentmesh.android.chat.OutState.Sent) return@withLock
                        if (_state.value.conn !is ConnState.Ready) {
                            // A prompt that waits for the connection is no longer "now": it is queued when it goes.
                            changeOne(id) { it.with(state = dev.agentmesh.android.chat.OutState.Waiting, sendNow = false) }
                            _state.first { it.conn is ConnState.Ready }
                            continue
                        }
                        changeOne(id) { it.with(state = dev.agentmesh.android.chat.OutState.Sending) }
                        try {
                            val api = connectedApi()
                            val call = scope.async(SupervisorJob(scope.coroutineContext[Job])) { api.promptAgent(o.agentId, o.text, o.sendNow) }
                            // A call with no answer must not hold every later prompt behind it: the host may or may not have this one.
                            val answered = kotlinx.coroutines.withTimeoutOrNull(dev.agentmesh.android.chat.SEND_TIMEOUT_MS) { call.await() to true }
                            if (answered == null) {
                                call.cancel()
                                changeOne(id) { it.with(state = dev.agentmesh.android.chat.OutState.Failed, error = t("No answer from the host in {s} s: it may or may not have this: look in the chat before sending it again.", "s" to dev.agentmesh.android.chat.SEND_TIMEOUT_MS / 1000)) }
                                return@withLock
                            }
                            val q = answered.first
                            if (q != null) {
                                // Queued by the host: its bubble takes this one's place.
                                noteQueued(q)
                                changeOutbox { l -> l.filter { it.id != id } }
                            } else changeOne(id) { it.with(state = dev.agentmesh.android.chat.OutState.Sent, sentMs = now()) }
                        } catch (e: NotConnected) {
                            continue
                        } catch (e: kotlinx.coroutines.CancellationException) {
                            throw e
                        } catch (e: Exception) {
                            changeOne(id) { it.with(state = dev.agentmesh.android.chat.OutState.Failed, error = dev.agentmesh.android.chat.say(e)) }
                        }
                        return@withLock
                    }
                }
            } finally {
                sendJobs.remove(id, coroutineContext[Job])
            }
        }
        sendJobs[id] = job
        job.start()
    }

    /** Sends a refused prompt again. */
    fun retryOutgoing(id: String) {
        if (_outbox.value.none { it.id == id && it.state == dev.agentmesh.android.chat.OutState.Failed }) return
        changeOne(id) { it.with(state = dev.agentmesh.android.chat.OutState.Sending, error = "", seen = null) }
        deliver(id)
    }

    /** Takes a prompt back (it is not sent if it has not been): the text, or null when there is none by that id. */
    fun takeOutgoing(id: String): String? {
        val o = _outbox.value.firstOrNull { it.id == id } ?: return null
        // One that is out (Sending) or typed (Sent) is the host's already: taking it back would send it twice.
        if (o.state != dev.agentmesh.android.chat.OutState.Waiting && o.state != dev.agentmesh.android.chat.OutState.Failed) return null
        sendJobs.remove(id)?.cancel()
        changeOutbox { l -> l.filter { it.id != id } }
        return o.text
    }

    /** The chat's view of what it has shown: ends the typed prompts the record now has, and gives the new ones their snapshot. */
    fun settleOutbox(agentId: String, blocks: List<dev.agentmesh.android.chat.Block>, loaded: Boolean, restedMs: Long?) {
        val cur = _outbox.value
        if (cur.none { it.agentId == agentId && (it.state == dev.agentmesh.android.chat.OutState.Sent || it.state == dev.agentmesh.android.chat.OutState.Sending) }) return
        changeOutbox { all ->
            val mine = all.filter { it.agentId == agentId }
            var next = mine
            // The snapshot is of what the chat held when the prompt went out (as the desktop's, taken at the tap), not after the call.
            fun open(o: dev.agentmesh.android.chat.Outgoing) = o.seen == null && (o.state == dev.agentmesh.android.chat.OutState.Sent || o.state == dev.agentmesh.android.chat.OutState.Sending)
            if (loaded && next.any(::open)) {
                val snap = dev.agentmesh.android.chat.snapshotOf(blocks)
                next = next.map { if (open(it)) it.with(seen = snap) else it }
            }
            next = dev.agentmesh.android.chat.settleSent(next, blocks, now(), restedMs)
            if (next == mine) all else all.filter { it.agentId != agentId } + next
        }
    }

    /** A prompt the host answered as queued, shown before its event arrives. */
    fun noteQueued(q: QueuedPrompt) { _state.update { withQueued(it, q) } }

    /** A permission prompt that was answered (or is gone): its card goes now, not at the next listing. */
    fun noteAnswered(id: String) { _state.update { s -> withPermissions(s, s.permissions.filter { it.id != id }) } }

    /** A prompt taken back, gone at once and for good. */
    fun noteWithdrawn(agentId: String, id: String) { _state.update { withoutPrompt(it, agentId, id) } }

    /** Reconnect now, on the host's current routes and token (they were edited). */
    fun reconnect() = connection.restart()

    /** The client for an action, or null while no attempt has built one. */
    fun api(): MeshApi? = current

    private suspend fun loadProfiles() {
        val api = current ?: return
        try {
            val list = api.listProfiles()
            _state.update { it.copy(profiles = list) }
        } catch (e: ApiException) {
            log("couldn't load the host's profiles: ${e.message}")
        }
    }

    /** Reads each CLI's accounts again (`ListAccounts`): the Accounts screen calls it on open and after every write. */
    suspend fun reloadAccounts() {
        val api = current ?: return
        try {
            val list = api.listAccounts()
            _state.update { it.copy(accounts = list) }
        } catch (e: ApiException) {
            log("couldn't load the host's accounts: ${e.message}")
        }
    }

    private suspend fun loadSettings() {
        val api = current ?: return
        // Only the latest list wins: a slower earlier list (say a reconnect's, answering before a feed
        // update landed) must not overwrite a fresher reload's defaults and sources.
        val gen = settingsGen.incrementAndGet()
        try {
            val list = api.listSettings()
            if (gen != settingsGen.get()) return
            _state.update { withSettings(it, list) }
        } catch (e: ApiException) {
            log("couldn't load the host's settings: ${e.message}")
        }
    }

    suspend fun setSetting(key: String, value: Value): Setting = checkNotNull(current) { t("not connected") }.setSetting(key, value).also { s ->
        _state.update { it.copy(settings = it.settings + (s.key to s)) }
    }

    suspend fun localMemory(): GetLocalMemoryResponse = checkNotNull(current) { t("not connected") }.localMemory()

    suspend fun setLocalMemory(request: SetLocalMemoryRequest.Builder) = checkNotNull(current) { t("not connected") }.setLocalMemory(request)

    /** A notification's button, maybe in a process just started: waits for the host, then answers the question it has up. */
    suspend fun chooseMemory(choice: MemoryChoice) {
        _state.first { it.synced && it.conn is ConnState.Ready }
        val prompt = localMemory().takeIf { it.hasPrompt() }?.prompt ?: return
        setLocalMemory(SetLocalMemoryRequest.newBuilder().setChoice(MemoryPromptChoice.newBuilder().setPromptId(prompt.id).setChoice(choice)))
    }

    suspend fun resetSetting(key: String): Setting = checkNotNull(current) { t("not connected") }.resetSetting(key).also { s ->
        _state.update { it.copy(settings = it.settings + (s.key to s)) }
    }

    /** Asks a released, service-managed host about a newer version ([check]) or installs it ([force]); meshd restarts itself. */
    suspend fun updateDaemon(check: Boolean = false, force: Boolean = false): UpdateDaemonResponse =
        checkNotNull(current) { t("not connected") }.updateDaemon(check, force)

    // ── What the user does: each is an action of the registry, and its stored message joins the state at once ──

    /** The client once the connection is ready (a terminal attaches only to a host that answered). */
    suspend fun awaitApi(): MeshApi {
        _state.first { it.conn is ConnState.Ready }
        return live()
    }

    /** Waits up to [timeoutMs] for the connection to be ready: false when it never came up (a just-paired host may be unreachable). */
    suspend fun awaitReady(timeoutMs: Long = 15_000): Boolean =
        withTimeoutOrNull(timeoutMs) { _state.first { it.conn is ConnState.Ready } } != null

    private fun live(): MeshApi = current ?: throw IllegalStateException(t("Not connected to the host"))

    /**
     * The client for something the user just did, when the connection is ready now, and [NotConnected] at once when it
     * isn't: an action waiting for a connection would hang its screen and run, stale, whenever one came back.
     */
    fun connectedApi(): MeshApi {
        if (_state.value.conn !is ConnState.Ready) throw NotConnected()
        return live()
    }

    private fun stored(m: Message): Message {
        _state.update { mergeMessages(it, listOf(m)) }
        return m
    }

    /** The stored message; `resumeError` is the host's reason it could not resume a stopped agent it was sent to. */
    suspend fun send(to: String, type: MessageType, body: String, plan: Boolean = false, tier: String = ""): SendMessageResponse =
        live().sendMessage(to, type, body, plan, tier).also { stored(it.message) }

    /**
     * The first message of a draft chat (the desktop's `sendDraft`): starts the run (a worker's has one; a lead's or a plain
     * agent's is made here, titled by the host from the message once it has read it) and the agent with what the composer chose.
     * A plain agent is the user's own conversation (a taskless root the mesh never resets or briefs): its message is a prompt,
     * which the host queues until the CLI is up. A refused start stops a run made for it, so a try that fails leaves nothing
     * behind; a refused first prompt of an agent that did start is told in [DraftStart.promptError], not undone.
     */
    suspend fun startDraft(d: dev.agentmesh.android.derive.DraftSpec, text: String, c: dev.agentmesh.android.derive.DraftChoice): dev.agentmesh.android.derive.DraftStart {
        val api = connectedApi()
        val msg = text.trim()
        require(msg.isNotEmpty()) { t("Write the first message.") }
        val plain = d.role == dev.agentmesh.android.derive.DraftRole.Agent
        val worker = d.role == dev.agentmesh.android.derive.DraftRole.Worker
        val kind = c.kind.ifEmpty { d.kind }
        // A start taken back to be edited keeps its run, where its files are.
        val run = if (worker || c.run.isNotEmpty()) null else api.startRun(dev.agentmesh.android.derive.titleOf(msg), autoTitle = true)
        val runId = if (worker) d.runId else run?.id ?: c.run
        var started = false
        try {
            if (run != null) prepareRun(api, run.id, c.copy(language = ""))
            val role = if (worker) dev.agentmesh.gen.agentmesh.v1.AgentRole.AGENT_ROLE_WORKER else dev.agentmesh.gen.agentmesh.v1.AgentRole.AGENT_ROLE_ROOT
            val slug = if (plain) kind else if (worker) dev.agentmesh.android.derive.draftSlug(msg) else "lead"
            // A paired host resolves a bare name in its own repos.dir; our absolute path is this host's.
            val remote = worker && c.host.isNotEmpty()
            val repo = if (remote && d.repo.isNotEmpty()) dev.agentmesh.android.derive.repoName(d.repo) else d.repo
            val spawned = api.spawn(
                dev.agentmesh.android.net.SpawnSpec(runId, repo, slug, role, kind, c.tier, c.model, c.effort, if (plain) "" else msg, "", plain, c.base, c.launch, d.group, if (worker) c.host else "", c.account, prompt = if (plain) msg else ""),
            )
            // No room for it yet: the host keeps the message and starts it once there is.
            if (spawned.hasStart()) {
                val start = spawned.start
                _state.update { s -> s.copy(starts = listOf(start) + s.starts.filter { it.id != start.id }) }
                followStarts()
                return dev.agentmesh.android.derive.DraftStart(null, waiting = start.id)
            }
            val agent = spawned.agent.let { made ->
                // The chip's choice is stored with the agent once it exists; a refusal leaves the host's default, which the chip shows.
                if (c.language.isEmpty()) made else runCatching { api.setLanguage(agent = made.id, language = c.language).agent }.getOrNull() ?: made
            }
            started = true
            // A chat in the setup project is the setup agent, which has a run of its own: the one made for this try is empty.
            if (run != null && agent.runId.isNotEmpty() && agent.runId != run.id) runCatching { api.stopRun(run.id) }
            var promptError: String? = null
            if (plain) try { api.promptAgent(agent.id, msg) } catch (e: kotlinx.coroutines.CancellationException) { throw e } catch (e: Exception) { promptError = dev.agentmesh.android.chat.say(e) }
            return dev.agentmesh.android.derive.DraftStart(agent, promptError)
        } catch (e: Exception) {
            // Only an agent that never started leaves an empty run to stop; a cancelled first prompt leaves the agent running.
            if (run != null && !started) runCatching { api.stopRun(run.id) }
            throw e
        }
    }

    @Volatile private var hostsAt = 0L
    @Volatile private var hostsCache: List<dev.agentmesh.gen.agentmesh.v1.Host> = emptyList()

    /**
     * The hosts paired to this one, cached for a minute: a draft's "runs on" picker reads it. A failed read keeps the
     * last list, so the picker simply doesn't offer a host.
     */
    suspend fun listHosts(): List<dev.agentmesh.gen.agentmesh.v1.Host> {
        if (System.currentTimeMillis() - hostsAt < 60_000) return hostsCache
        return runCatching {
            connectedApi().listHosts().also {
                hostsCache = it
                hostsAt = System.currentTimeMillis()
            }
        }.getOrDefault(hostsCache)
    }

    /** Restarts a live agent with other CLI arguments (`SwitchAgent.launch`), in the same conversation; an empty list clears them. */
    suspend fun restartWith(agentId: String, launch: List<String>) { connectedApi().restartWith(agentId, launch) }

    /** Starts (or finds) the first-run setup assistant on [kind] and returns its agent, which the drawer's Setup row opens, with the host's note (`tr`) when it is not back as it was. */
    suspend fun startSetup(kind: String = ""): StartSetupResponse = connectedApi().startSetup(kind)

    /** Asks the host again what it has: an install or sign-in shows at once rather than at the next heartbeat. */
    suspend fun refreshHello() = onHello(connectedApi().hello())

    /**
     * Approves the plan an agent is waiting on (`ApproveAgent`: a planning worker moves to its execution model in the same
     * conversation, any other agent just gets the approval; the host takes it only while the agent's newest report is a
     * plan nobody has answered, so a root that answered first wins). With [askId], the plan the user was shown: it must still
     * be the one that waits. With nothing waiting on an answer it throws [AlreadyAnswered] or [NothingToAnswer] and sends
     * nothing; while the conversation isn't known, [NotLoaded]. [tier] is the execution tier ("" for the one preset) and
     * [kind] another CLI to hand the plan to ("" to approve the planner itself).
     */
    suspend fun approve(agentId: String, askId: String? = null, tier: String = "", kind: String = "", model: String = "", effort: String = "", keepModel: Boolean = false): Message {
        unansweredAsk(agentId, askId)
        val done = live().approveAgent(agentId, tier, kind, model, effort, keepModel)
        // No event says who a plan was handed to: only this answer does, before the next listing of the agents.
        if (done.hasExecutor()) _state.update { s ->
            val planner = s.agents[agentId]?.toBuilder()?.setExecutorId(done.executor.id)?.build()
            s.copy(agents = mapOf(done.executor.id to done.executor) + s.agents + listOfNotNull(planner).associateBy { it.id })
        }
        val m = done.message
        // A hand-over to another CLI answers with no message: what it told the planner arrives as an event.
        return if (m.id.isEmpty()) m else stored(m)
    }

    /**
     * Waits until this connection has the agent's conversation: the snapshot is in and its run's messages loaded.
     * A notification's action may run in a process that was just started, where the state is still empty and a
     * guard would see no plan at all. Throws [NotLoaded] when the run's messages can't be loaded.
     */
    suspend fun awaitFresh(agentId: String) {
        _state.first { it.synced && it.conn is ConnState.Ready && (it.agents[agentId]?.let { a -> historyKnown(it, a) } ?: true) }
        notLoaded(_state.value, agentId)?.let { throw NotLoaded(it) }
    }

    /**
     * Why an action on [agentId] is waiting, for a message when it gave up: its conversation couldn't be loaded
     * (or is still loading) on a connection that is up; null when the host itself can't be reached.
     */
    fun waitingReason(agentId: String): String? {
        val s = _state.value
        if (s.conn !is ConnState.Ready || !s.synced) return null
        return notLoaded(s, agentId)
    }

    private fun historyKnown(s: HostState, a: Agent): Boolean {
        val run = s.runs[a.runId]
        return run == null || run.status != RunStatus.RUN_STATUS_OPEN || a.runId in s.messagesLoaded || a.runId in s.messagesFailed
    }

    /** Why the conversation of [agentId] can't be relied on right now, or null when it can. */
    private fun notLoaded(s: HostState, agentId: String): String? {
        val a = s.agents[agentId] ?: return if (s.synced) t("That agent isn't on the host any more.") else t("Not synced with the host yet.")
        if (!s.synced) return t("Not synced with the host yet.")
        if (a.runId in s.messagesFailed) return t("Couldn't load this agent's messages. Open the app to answer there.")
        if (!historyKnown(s, a)) return t("Still loading this agent's messages. Try again in a moment.")
        return null
    }

    /**
     * The plan or question an action answers, or an exception when it shouldn't be answered: the agent's latest one when
     * nobody has answered it since (the user on another device, the lead): a notification's Approve or Reply on anything
     * else is stale and must not send a second answer. With [askId] (the row the user opened: the host's `ListWaiting` is the
     * authority for it, whether or not its messages are loaded), that very ask, and not a newer one the author sent since.
     * Throws [NotLoaded] while the conversation isn't known, and [AlreadyAnswered] when there is nothing to answer.
     */
    private fun unansweredAsk(agentId: String, askId: String? = null): Message {
        val s = _state.value
        val msgs = s.messages.values
        if (askId != null) {
            val listed = s.waiting?.firstOrNull { it.hasMessage() && it.message.id == askId }?.message
            if (s.waiting != null && listed == null) throw AlreadyAnswered()
            val ask = listed ?: s.messages[askId] ?: run {
                notLoaded(s, agentId)?.let { throw NotLoaded(it) }
                throw AlreadyAnswered()
            }
            // The author wrote another plan or question since: what the user read is not what waits now.
            if (msgs.any { it.from.id == agentId && (it.type == MessageType.MESSAGE_TYPE_PLAN || it.type == MessageType.MESSAGE_TYPE_QUESTION) && dev.agentmesh.android.store.isBefore(ask, it) }) {
                throw AlreadyAnswered(t("{name} sent a newer plan or question since: open it to read it first", "name" to (s.agents[agentId]?.name ?: t("The agent"))))
            }
            if (msgs.any { it.toId == agentId && it.type == MessageType.MESSAGE_TYPE_ANSWER && dev.agentmesh.android.store.isBefore(ask, it) }) throw AlreadyAnswered()
            if (listed == null) notLoaded(s, agentId)?.let { throw NotLoaded(it) }
            return ask
        }
        notLoaded(s, agentId)?.let { throw NotLoaded(it) }
        val ask = msgs.filter { it.from.id == agentId && (it.type == MessageType.MESSAGE_TYPE_PLAN || it.type == MessageType.MESSAGE_TYPE_QUESTION) }
            .maxWithOrNull(dev.agentmesh.android.store.MessageOrder)
            ?: throw NothingToAnswer(t("{name} has no plan or question waiting for an answer, so nothing was sent.", "name" to (s.agents[agentId]?.name ?: t("The agent"))))
        if (msgs.any { it.toId == agentId && it.type == MessageType.MESSAGE_TYPE_ANSWER && dev.agentmesh.android.store.isBefore(ask, it) }) throw AlreadyAnswered()
        return ask
    }

    suspend fun requestChanges(agentId: String, text: String, askId: String? = null): Message {
        unansweredAsk(agentId, askId)
        return send(agentId, MessageType.MESSAGE_TYPE_ANSWER, "changes: ${text.trim()}").message
    }

    suspend fun answer(agentId: String, text: String, askId: String? = null): Message {
        unansweredAsk(agentId, askId)
        return send(agentId, MessageType.MESSAGE_TYPE_ANSWER, text.trim()).message
    }

    // ── ConnectionSink ──

    override fun onState(state: ConnState) {
        // Another route only after a real failure to connect: an End frame (attempt 0) is the host restarting.
        if (state is ConnState.Reconnecting && state.attempt > 0) route.incrementAndGet()
        _state.update {
            when (state) {
                is ConnState.Ready -> it.copy(conn = state, daemon = state.hello)
                else -> it.copy(conn = state, synced = false, messagesLoaded = emptySet(), messagesFailed = emptySet())
            }
        }
        if (state is ConnState.Ready) _connected.tryEmit(Unit)
    }

    override fun onHello(hello: HelloResponse) {
        val skew = if (hello.hasServerTime()) hello.serverTime.seconds * 1000 + hello.serverTime.nanos / 1_000_000 - now() else null
        val known = host?.daemonId
        if (known != null && known != hello.daemonId) {
            // Another daemon answers at this address: nothing we hold is about it.
            log("the host at this address is a different daemon ($known before, ${hello.daemonId} now): starting over")
            loader.reset()
            refresher.reset()
            _state.update { HostState(conn = it.conn, daemon = hello, log = it.log) }
        }
        if (known != hello.daemonId) repo.setDaemonId(hostId, hello.daemonId)
        // Each heartbeat is the host's latest word on its version and a newer release (it may have restarted for one).
        _state.update { it.copy(daemon = hello) }
        // A host that moved its relay says where it is now, with this device's token for it: keep both in one
        // stored write, so the pairing survives (docs/relay.md). An empty token (an older host) keeps the stored one.
        // Unchecked on a phone.
        val relayTcp = hello.relayTcp
        if (relayTcp.isNotEmpty() && isPreambleWord(relayTcp) && splitHostPort(relayTcp) != null) repo.setRelay(hostId, relayTcp, hello.relayClientToken)
        // The time on the way moves it a little: only a real change counts.
        if (skew != null) _state.update { if (kotlin.math.abs(skew - it.clockSkewMs) > 1000) it.copy(clockSkewMs = skew) else it }
    }

    override fun onFrame(frame: Frame) {
        // Straight off the frame, never stored: a reconnect would fold a state flow, and a replay must not re-ask.
        if (frame.hasView()) _viewAsks.tryEmit(frame.view)
        if (frame.hasElsewhere()) {
            elsewhere = frame.elsewhere.present
            if (!elsewhere) _left.tryEmit(Unit)
        }
        if (frame.hasEvent()) {
            val s = _state.value
            noticeFor(frame.event, now(), s.clockSkewMs)?.let { _notices.tryEmit(it) }
            if (frame.event.hasReadMarked()) _marks.tryEmit(frame.event.runId to frame.event.readMarked)
            val m = frame.event.messageSent.message
            if (frame.event.hasMessageSent() && m.from.id.isNotEmpty() && now() + s.clockSkewMs - m.createdAt.toMillis() < 10_000) _sent.tryEmit(m)
        }
        _state.update { applyFrame(it, frame) }
        if (frame.hasEvent()) {
            refresher.event(frame.event)
            if (frame.event.hasSettingChanged() && frame.event.settingChanged.key == "profiles") scope.launch { loadProfiles() }
            // A feed update or a defaults.follow switch changes many settings' defaults and sources at once; the
            // event carries only the value, so list again (coalesced: a feed serial emits one event per key).
            if (frame.event.hasSettingChanged() && (frame.event.settingChanged.key == "defaults.follow" || frame.event.settingChanged.toDefault)) {
                settingsReload?.cancel()
                settingsReload = scope.launch { delay(250); loadSettings() }
            }
        }
        // Straight from the frame, as the desktop does: a quick reconnect would be folded away in a state flow.
        if (frame.hasSnapshot() || frame.hasResumed()) {
            refresher.synced()
            _synced.tryEmit(Unit)
            // The shells are the host's to list (a frame for one is never replayed).
            scope.launch { refreshShells() }
            followStarts()
        }
    }

    override fun cursor(): Cursor? = _state.value.cursor

    override fun log(line: String) {
        _state.update { it.copy(log = (it.log + LogLine(now(), line)).takeLast(MAX_LOG)) }
    }
}
