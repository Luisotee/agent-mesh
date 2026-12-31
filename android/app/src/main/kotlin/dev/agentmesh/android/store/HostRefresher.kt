package dev.agentmesh.android.store

import dev.agentmesh.android.net.MeshApi
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentPullRequests
import dev.agentmesh.gen.agentmesh.v1.Event
import dev.agentmesh.gen.agentmesh.v1.MessageType
import dev.agentmesh.gen.agentmesh.v1.RunStatus
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger

private const val RETRY_PRS_MS = 1_000L

/**
 * Three things the event stream doesn't carry, read from the host again when they may have changed; the desktop's
 * `refresh.ts`, with the same rules.
 *
 * What waits on the user is the host's to say (`ListWaiting`), so it is listed again, after a short pause that folds a
 * burst of events into one call, whenever an event could change it: a plan, question or answer, an agent starting,
 * changing state, exiting or being retired, a run stopping. A list that was on its way while one of those arrived may be
 * stale: it is shown, and fetched again after the pause.
 *
 * What each idle agent waits on (`ListAgentWaits`: its background job, a wait it declared, an answer owed) is read on that
 * same pause and every [waitsEveryMs]: a job ends and a deadline passes with no event.
 *
 * The pull requests (`ListPullRequests`, which the host caches for two minutes) are read at connect and every
 * [prsEveryMs]; a PR that changes between is told by an event [applyFrame] applies itself.
 *
 * An agent that went quiet shows as `unknown` only when the host is asked (the state is derived from the time and the
 * terminal's output when read, never stored or sent as an event), so the agents are listed again every [agentsEveryMs];
 * an agent an event touched meanwhile keeps what the event said. A retire lists them again after the pause too: the
 * write that retires a replaced lead also re-parents the run's agents to its successor, and no event carries a parent.
 *
 * Unlike the desktop's single thread, events, the connection and the tickers come on several: the counters and flags are
 * atomic or kept under [lock], and everything it launches belongs to one job per lifetime, cancelled by [stop], so a
 * removed host asks for nothing more. A connection that syncs again ([synced]) or a daemon that was replaced ([reset])
 * starts a new epoch: an answer that was on its way from an earlier one is dropped, and doesn't hold up the new asks.
 */
class HostRefresher(
    private val scope: CoroutineScope,
    private val api: () -> MeshApi?,
    private val state: () -> HostState,
    private val update: ((HostState) -> HostState) -> Unit,
    private val log: (String) -> Unit,
    private val debounceMs: Long = 200,
    private val agentsEveryMs: Long = 30_000,
    private val prsEveryMs: Long = 60_000,
    private val waitsEveryMs: Long = 15_000,
) {
    private val lock = Any()
    private var life: Job = SupervisorJob(scope.coroutineContext[Job])
    @Volatile private var stopped = false
    private val epoch = AtomicInteger(0)
    private val waitingTouches = AtomicInteger(0)
    private val agentTouches = AtomicInteger(0)
    private val prTouches = AtomicInteger(0)
    private var pause: Job? = null
    private var agentsPause: Job? = null
    // The epoch of the call that is out, or -1: a call of an older epoch doesn't count, and its answer is dropped.
    private var waitingLoading = -1
    private var prsLoading = -1
    private var permLoading = -1
    private var permAgain = false
    private var waitsLoading = -1
    private var waitsAgain = false
    private var leadLastLoading = -1
    private var leadLastAgain = false
    private val leadLastComplained = AtomicBoolean(false)
    private val waitingFailed = AtomicBoolean(false)
    private val waitingComplained = AtomicBoolean(false)
    private val agentsComplained = AtomicBoolean(false)
    private val prsComplained = AtomicBoolean(false)
    private val permComplained = AtomicBoolean(false)
    private val waitsComplained = AtomicBoolean(false)
    private var tickers: List<Job> = emptyList()

    private fun launch(block: suspend CoroutineScope.() -> Unit): Job? = synchronized(lock) {
        if (stopped) null else CoroutineScope(scope.coroutineContext + life).launch { block() }
    }

    // A host that doesn't know an action (an older daemon) would say so every 30 s: once is enough, for each call apart.
    private fun complain(flag: AtomicBoolean, what: String, e: Throwable) {
        if (!flag.compareAndSet(false, true)) return
        log("couldn't $what: ${e.message ?: e.javaClass.simpleName}")
    }

    private val ready get() = state().let { it.conn is ConnState.Ready && it.synced }

    private suspend fun loadWaiting() {
        if (stopped) return
        // The epoch is read with the flag, under the lock a new epoch is made under: a call can't take the flag with an epoch that was replaced meanwhile.
        val e0 = synchronized(lock) {
            val e = epoch.get()
            if (waitingLoading == e) {
                // One call at a time; what changed meanwhile is asked for after the pause.
                schedule()
                return
            }
            waitingLoading = e
            e
        }
        val api = api()
        try {
            if (api == null) return
            val seen = waitingTouches.get()
            val list = api.listWaiting()
            if (stopped || epoch.get() != e0) return
            waitingFailed.set(false)
            waitingComplained.set(false)
            // Shown even if an event overtook it (a busy host answers slower than events come); the event scheduled a call,
            // or this one does, to correct it.
            update { withWaiting(it, list) }
            if (seen != waitingTouches.get()) schedule()
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            // The list stays as it was; the next tick asks again.
            if (epoch.get() == e0) {
                waitingFailed.set(true)
                complain(waitingComplained, "list what waits on you" /* lang:ok: a log line */, e)
            }
        } finally {
            synchronized(lock) { if (waitingLoading == e0) waitingLoading = -1 }
        }
    }

    /** At most one call per [debounceMs], however many events come: a burst is one call, and a steady stream can't starve it. */
    private fun schedule() {
        synchronized(lock) {
            if (stopped || pause?.isActive == true) return
            pause = launch {
                delay(debounceMs)
                synchronized(lock) { pause = null }
                loadWaiting()
                loadAgentWaits()
                loadLeadLastMessages()
            }
        }
    }

    /** A retire can re-parent the run's agents (a lead switched CLI): the list is read again, so the tree follows. */
    private fun scheduleAgents() {
        synchronized(lock) {
            if (stopped || agentsPause?.isActive == true) return
            agentsPause = launch {
                delay(debounceMs)
                synchronized(lock) { agentsPause = null }
                loadAgents()
            }
        }
    }

    /**
     * What each idle agent waits on (`ListAgentWaits`): a background job ends and a deadline passes with no event, so it is
     * read again every [waitsEveryMs] as well as whenever an event could change it.
     */
    private suspend fun loadAgentWaits() {
        if (stopped || !ready) return
        val e0 = synchronized(lock) {
            val e = epoch.get()
            if (waitsLoading == e) {
                // One call at a time; what changed meanwhile is asked for once this call is done.
                waitsAgain = true
                return
            }
            waitsLoading = e
            e
        }
        try {
            val api = api() ?: return
            val asked = state().agentWaits
            val said = api.listAgentWaits()
            if (stopped || epoch.get() != e0) return
            waitsComplained.set(false)
            update { withStops(withAgentWaits(it, said.waitsList, asked), said.stopsList) }
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            // An older host doesn't know the action; said once. The words stay as they were.
            if (epoch.get() == e0) {
                complain(waitsComplained, "list what the idle agents wait on" /* lang:ok: a log line */, e)
                update { withoutAgentWaits(it) }
            }
        } finally {
            synchronized(lock) { if (waitsLoading == e0) waitsLoading = -1 }
            // What changed while the call was out is asked for once it is done (the desktop's `waitsAgain`).
            if (waitsAgain && epoch.get() == e0 && !stopped) {
                waitsAgain = false
                loadAgentWaits()
            }
        }
    }

    /**
     * Each lead's last completed chat entry (`ListLeadLastMessages`): a finished turn changes it with no event of its own,
     * so it is read on the same pause and every [waitsEveryMs] as the waits.
     */
    private suspend fun loadLeadLastMessages() {
        if (stopped || !ready) return
        val e0 = synchronized(lock) {
            val e = epoch.get()
            if (leadLastLoading == e) {
                // One call at a time; what changed meanwhile is asked for once this call is done.
                leadLastAgain = true
                return
            }
            leadLastLoading = e
            e
        }
        try {
            val api = api() ?: return
            val said = api.listLeadLastMessages()
            if (stopped || epoch.get() != e0) return
            leadLastComplained.set(false)
            update { withLeadLastMessages(it, said) }
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            // An older host doesn't know the action; said once. The rows keep their fallback line.
            if (epoch.get() == e0) complain(leadLastComplained, "list the leads' last messages" /* lang:ok: a log line */, e)
        } finally {
            synchronized(lock) { if (leadLastLoading == e0) leadLastLoading = -1 }
            if (leadLastAgain && epoch.get() == e0 && !stopped) {
                leadLastAgain = false
                loadLeadLastMessages()
            }
        }
    }

    private suspend fun loadPullRequests() {
        if (stopped || !ready) return
        val e0 = synchronized(lock) {
            val e = epoch.get()
            if (prsLoading == e) return
            prsLoading = e
            e
        }
        val api = api()
        var again = false
        try {
            if (api == null) return
            // The host answers per run (a device names it): one call for each run still open, side by side.
            val runIds = state().runs.values.filter { it.status != RunStatus.RUN_STATUS_CLOSED }.map { it.id }
            val seen = prTouches.get()
            val results = coroutineScope { runIds.map { id -> async { runCatching { api.listPullRequests(id) } } }.awaitAll() }
            if (stopped || epoch.get() != e0) return
            results.firstNotNullOfOrNull { it.exceptionOrNull() as? CancellationException }?.let { throw it }
            if (seen != prTouches.get()) {
                // An event (a merge, a hold) came while the call was on its way: its answer may predate it. Keep what the event said, and ask again.
                again = true
                return
            }
            val got: List<AgentPullRequests> = results.flatMap { it.getOrNull().orEmpty() }
            val failed = results.firstNotNullOfOrNull { it.exceptionOrNull() }
            // A run that failed keeps what was known of its agents; the others are replaced.
            val failedRuns = runIds.filterIndexed { i, _ -> results[i].isFailure }.toSet()
            update { s ->
                val kept = s.pullRequests.values.filter { s.agents[it.agentId]?.runId in failedRuns }
                withPullRequests(s, got + kept)
            }
            if (failed != null) {
                // Said once (a host without `gh` or an older daemon would say it every minute); the buckets then lack "ready to review".
                if (prsComplained.compareAndSet(false, true)) log("couldn't read the pull requests: ${failed.message ?: failed.javaClass.simpleName}")
            } else prsComplained.set(false)
        } finally {
            synchronized(lock) { if (prsLoading == e0) prsLoading = -1 }
            // Not at once: under a steady stream of PR events that would be one call after another.
            if (again) launch { delay(RETRY_PRS_MS); loadPullRequests() }
        }
    }

    private suspend fun loadPermissions() {
        if (stopped || !ready) return
        val e0 = synchronized(lock) {
            val e = epoch.get()
            if (permLoading == e) {
                // One call at a time; a change that arrived meanwhile is read again once this call is done.
                permAgain = true
                return
            }
            permLoading = e
            e
        }
        try {
            val api = api() ?: return
            val list = api.listPermissions()
            if (stopped || epoch.get() != e0) return
            permComplained.set(false)
            update { withPermissions(it, list) }
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            // An older host doesn't know the action; said once. The cards stay as they were.
            if (epoch.get() == e0) complain(permComplained, "list the permission prompts" /* lang:ok: a log line */, e)
        } finally {
            synchronized(lock) { if (permLoading == e0) permLoading = -1 }
            if (permAgain && epoch.get() == e0 && !stopped) {
                permAgain = false
                loadPermissions()
            }
        }
    }

    private suspend fun loadAgents() {
        if (stopped || !ready) return
        val api = api() ?: return
        if (waitingFailed.compareAndSet(true, false)) {
            // One call per tick, so no pause is needed.
            waitingTouches.incrementAndGet()
            launch { loadWaiting() }
        }
        val e0 = synchronized(lock) { epoch.get() }
        val seen = agentTouches.get()
        try {
            val list = api.listAgents()
            if (stopped || epoch.get() != e0) return
            agentsComplained.set(false)
            if (seen != agentTouches.get()) return
            var changed = false
            update { s ->
                // The update may run again if another writer won (a compare and set): count afresh each time.
                changed = false
                val next = s.agents.toMutableMap()
                for (a: Agent in list) if (next[a.id] != a) { next[a.id] = a; changed = true }
                if (changed) s.copy(agents = next) else s
            }
            if (changed) {
                // A prompt aged into unknown, or the other way round, changes what waits.
                waitingTouches.incrementAndGet()
                schedule()
            }
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            if (epoch.get() == e0) complain(agentsComplained, "refresh the agents" /* lang:ok: a log line */, e)
        }
    }

    /** Call with every event of the stream, after it was applied to the state. */
    fun event(e: Event) {
        when (e.payloadCase) {
            Event.PayloadCase.MESSAGE_SENT -> {
                val t = e.messageSent.message.type
                val changesWaiting = t == MessageType.MESSAGE_TYPE_PLAN || t == MessageType.MESSAGE_TYPE_QUESTION || t == MessageType.MESSAGE_TYPE_ANSWER
                // These change what an idle agent waits on (`ListAgentWaits`), not what waits on the user.
                val changesWaits = t == MessageType.MESSAGE_TYPE_WAIT || t == MessageType.MESSAGE_TYPE_TASK || t == MessageType.MESSAGE_TYPE_DONE || t == MessageType.MESSAGE_TYPE_FAILED
                if (changesWaiting) waitingTouches.incrementAndGet()
                if (changesWaiting || changesWaits) schedule()
            }
            // A waiting row names the notice that told of it, which follows what made it wait.
            Event.PayloadCase.USER_NOTICE -> if (e.userNotice.notify) {
                waitingTouches.incrementAndGet()
                schedule()
            }
            Event.PayloadCase.AGENT_SPAWNED, Event.PayloadCase.AGENT_STATE_CHANGED, Event.PayloadCase.AGENT_EXITED -> {
                agentTouches.incrementAndGet()
                waitingTouches.incrementAndGet()
                schedule()
            }
            // A retire can re-parent the run's agents (daemon/internal/daemon/handover.go, a lead switched CLI), as another
            // lead taking the run does (runlead.go), and no event carries a parent: the list is read again, not only what waits.
            Event.PayloadCase.AGENT_RETIRED, Event.PayloadCase.RUN_LEAD_CHANGED -> {
                agentTouches.incrementAndGet()
                waitingTouches.incrementAndGet()
                schedule()
                scheduleAgents()
            }
            // These change an agent the state holds too, so a list of the agents that was on its way is older than them.
            Event.PayloadCase.AGENT_REOPEN_REQUESTED, Event.PayloadCase.AGENT_REOPEN_DROPPED, Event.PayloadCase.AGENT_REOPENED,
            Event.PayloadCase.AGENT_PHASE_CHANGED, Event.PayloadCase.AGENT_ATIS_CHANGED, Event.PayloadCase.AGENT_ROLE_CHANGED, Event.PayloadCase.AGENT_ADOPTED -> agentTouches.incrementAndGet()
            Event.PayloadCase.PULL_REQUEST_CHANGED -> prTouches.incrementAndGet()
            Event.PayloadCase.PERMISSION_CHANGED -> launch { loadPermissions() }
            Event.PayloadCase.RUN_STOPPED, Event.PayloadCase.RUN_DELETED -> {
                waitingTouches.incrementAndGet()
                schedule()
            }
            else -> {}
        }
    }

    /**
     * A snapshot or a resume arrived (the first connection, a drop and a reconnect, or a resync): a new epoch, so what an
     * earlier one had on its way is dropped, and what waits and the pull requests are listed at once.
     */
    fun synced() {
        if (stopped) return
        newEpoch()
        launch { loadWaiting() }
        launch { loadAgentWaits() }
        launch { loadLeadLastMessages() }
        launch { loadPullRequests() }
        launch { loadPermissions() }
    }

    /** The daemon at this address is another one: nothing asked of the old one counts any more. */
    fun reset() {
        newEpoch()
        waitingComplained.set(false)
        agentsComplained.set(false)
        prsComplained.set(false)
        permComplained.set(false)
        waitsComplained.set(false)
        leadLastComplained.set(false)
        waitingFailed.set(false)
    }

    private fun newEpoch() {
        synchronized(lock) {
            epoch.incrementAndGet()
            waitingTouches.incrementAndGet()
            agentTouches.incrementAndGet()
            prTouches.incrementAndGet()
            permAgain = false
            waitsAgain = false
            leadLastAgain = false
            pause?.cancel()
            pause = null
            agentsPause?.cancel()
            agentsPause = null
        }
    }

    fun start() {
        // All under the lock: two starts make one pair of tickers, and a stop can't land between launching them and keeping them.
        synchronized(lock) {
            if (tickers.isNotEmpty()) return
            if (stopped) {
                // Started again after a stop: a new lifetime.
                stopped = false
                life = SupervisorJob(scope.coroutineContext[Job])
            }
            tickers = listOfNotNull(
                launch { while (isActive) { delay(agentsEveryMs); loadAgents() } },
                launch { while (isActive) { delay(prsEveryMs); loadPullRequests() } },
                launch { while (isActive) { delay(waitsEveryMs); loadAgentWaits() } },
                launch { while (isActive) { delay(waitsEveryMs); loadLeadLastMessages() } },
            )
        }
    }

    /** Nothing more is asked after this, and what was on its way is cancelled. */
    fun stop() {
        synchronized(lock) {
            stopped = true
            // A new epoch too: whatever was out when this was stopped doesn't count for a start that follows.
            epoch.incrementAndGet()
            permAgain = false
            leadLastAgain = false
            life.cancel()
            pause = null
            agentsPause = null
            tickers = emptyList()
        }
    }
}
