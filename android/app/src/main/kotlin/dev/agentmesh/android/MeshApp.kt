package dev.agentmesh.android

import android.app.Application
import android.content.Context
import android.content.res.Configuration
import android.net.ConnectivityManager
import android.net.Network
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import androidx.lifecycle.ProcessLifecycleOwner
import androidx.lifecycle.Lifecycle
import android.os.PowerManager
import dev.agentmesh.android.derive.shownTitle
import dev.agentmesh.android.derive.waitingFor
import dev.agentmesh.android.hosts.HostRepository
import dev.agentmesh.android.hosts.KeystoreSecretBox
import dev.agentmesh.android.notify.NoticeKind
import dev.agentmesh.android.lang.loadLanguage
import dev.agentmesh.android.lang.tr
import dev.agentmesh.android.net.ConnectMeshApi
import dev.agentmesh.android.net.DefaultRouteConnector
import dev.agentmesh.android.net.RouteConnector
import dev.agentmesh.android.notify.DeepLink
import dev.agentmesh.android.notify.EndpointStore
import dev.agentmesh.android.notify.Notice
import dev.agentmesh.android.notify.Notifier
import dev.agentmesh.android.notify.PrefsEndpointStore
import dev.agentmesh.android.notify.PushChannel
import dev.agentmesh.android.notify.PushPayload
import dev.agentmesh.android.notify.PushRegistrar
import dev.agentmesh.android.notify.UnifiedPushChannel
import dev.agentmesh.android.theme.ThemeStore
import dev.agentmesh.android.theme.followedTheme
import dev.agentmesh.gen.agentmesh.v1.ViewRequest
import java.io.File
import kotlinx.coroutines.delay
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.flatMapLatest
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.launch

/** An `OpenView` ask and the host it came from: where the UI takes it (a toast, or at once when `app.open_views` is on). */
data class ViewAsk(val hostId: String, val request: ViewRequest)

/** What asks something of the user, which stays until it is dealt with. */
private val ASK_KINDS = setOf(NoticeKind.Plan, NoticeKind.Question, NoticeKind.Input)

/** How long a question nobody saw waits for the person at the computer (the host's own cap on a push). */
private const val HELD_ASKS_MS = 10 * 60_000L

/**
 * What lives as long as the process: the host list and one [HostRuntime] per host, kept connected while the app
 * is in front (a foreground service for the background comes with notifications). The connection hints
 * (the app came to the foreground, a network came up) go to every host.
 */
class AppContainer(
    context: Context,
    secrets: dev.agentmesh.android.hosts.SecretBox,
    connector: RouteConnector = DefaultRouteConnector(),
    /** The client for a route; tests put a fake host here. */
    private val newApi: (dev.agentmesh.android.net.Route, () -> String) -> dev.agentmesh.android.net.MeshApi =
        { route, token -> ConnectMeshApi(connector.connect(route, token)) },
    /** How a pairing call reaches a route; tests put a fake host here. */
    pairingClients: dev.agentmesh.android.hosts.PairingClients = dev.agentmesh.android.hosts.PairingClients.Default,
    /** The UnifiedPush distributor; tests put a fake one here. */
    val push: PushChannel = UnifiedPushChannel(context),
    pushStore: EndpointStore = PrefsEndpointStore(context, secrets),
) {
    val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
    val hosts = HostRepository(File(context.filesDir, "hosts.json"), secrets)
    val pairing = dev.agentmesh.android.hosts.PairingFlow(hosts, pairingClients)
    val themes = ThemeStore(context)
    val prefs = DevicePrefs(context)
    val notifier = Notifier(context)
    private val power = context.getSystemService(PowerManager::class.java)

    /** The app is on screen and the screen is on: what comes up now is seen. */
    private fun inFront() = ProcessLifecycleOwner.get().lifecycle.currentState.isAtLeast(Lifecycle.State.STARTED) && power.isInteractive

    /** Where to go once the UI is up: a tapped notification's agent. */
    val deepLink = MutableStateFlow<DeepLink?>(null)

    /** The latest `OpenView` ask from any host, until the UI has taken it (the last one wins, as a toast would). */
    val viewAsk = MutableStateFlow<ViewAsk?>(null)

    /** A pairing link opened from outside (an `agentmesh://pair` link): the pairing screen takes it, and asks before using it. */
    val pairLink = MutableStateFlow<String?>(null)

    /** A browser's sign-in code opened from outside (an `agentmesh://browser` link): its screen asks before approving it. */
    val browserLink = MutableStateFlow<String?>(null)

    /** The (host, agent) whose screen is on top while the app is resumed: its notifications aren't posted, the user is looking. */
    val viewing = MutableStateFlow<Pair<String, String>?>(null)

    private val _runtimes = MutableStateFlow<Map<String, HostRuntime>>(emptyMap())
    val runtimes: StateFlow<Map<String, HostRuntime>> get() = _runtimes

    /** Gives each host this device's push endpoint, while push is on. */
    val pushRegistrar = PushRegistrar(pushStore, runtimes, prefs.push, scope, connect = ::connect)

    /**
     * The hosts whose connection is started. The process also starts for a push, a notification's action or a
     * distributor's endpoint, and then only the host it concerns connects ([connect]); every host connects once the
     * app is in front or its connection service runs ([connectAll]).
     */
    private val started = HashSet<String>()
    @Volatile private var everyHost = false

    init {
        // The host's `app.theme`: the first host (in list order) that has set one itself (followedTheme).
        scope.launch {
            _runtimes.flatMapLatest { rts ->
                if (rts.isEmpty()) flowOf(null)
                else combine(rts.values.map { it.state }) { states -> followedTheme(states.toList()) }
            }.collect { themes.setHostTheme(it) }
        }
        scope.launch {
            hosts.hosts.collect { list ->
                val old = _runtimes.value
                val next = LinkedHashMap<String, HostRuntime>()
                for (h in list) next[h.id] = old[h.id] ?: HostRuntime(h.id, hosts, newApi, scope, outboxStore = prefs).also {
                    watchNotices(it)
                    if (everyHost) startOnce(it)
                    // UnifiedPush asks an app to register on every start: the library sends the endpoint again
                    // only when it changed.
                    if (prefs.push.value) runCatching { push.register(h.id, h.name) }
                }
                for ((id, rt) in old) if (id !in next) {
                    if (synchronized(started) { started.remove(id) }) rt.stop()
                    noticeJobs.remove(id)?.cancel()
                    // The host learns the endpoint is gone at its next push (404/410) and drops it.
                    runCatching { push.unregister(id) }
                    pushRegistrar.forget(id)
                }
                _runtimes.value = next
            }
        }
    }

    private val noticeJobs = HashMap<String, Job>()

    private fun startOnce(rt: HostRuntime) {
        if (synchronized(started) { started.add(rt.hostId) }) rt.start()
    }

    /** Connects one host (a push wake that needs it: an action on its notification, a new endpoint to register). */
    fun connect(hostId: String) {
        val rt = _runtimes.value[hostId]
        if (rt != null) return startOnce(rt)
        // The saved hosts' runtimes are built a moment after the process starts: connect it as soon as it is.
        scope.launch { startOnce(_runtimes.first { it.containsKey(hostId) }.getValue(hostId)) }
    }

    /** Connects every host, and every host added from now on: the app is in front, or its connection service runs. */
    fun connectAll() {
        everyHost = true
        _runtimes.value.values.forEach(::startOnce)
    }

    /** What happens on a host that the user may want to hear about: the notices the host marked `notify` (its own settings). */
    private fun watchNotices(rt: HostRuntime) {
        noticeJobs[rt.hostId] = scope.launch {
            kotlinx.coroutines.coroutineScope {
                // While someone is at a computer, what the stream tells waits; a push is the host's to hold.
                launch { rt.notices.collect { n -> if (rt.elsewhere && !inFront()) hold(rt.hostId, n) else show(rt.hostId, n) } }
                launch { rt.left.collect { release(rt.hostId) } }
                launch { rt.marks.collect { (run, mark) -> withdraw(rt, run, mark) } }
                launch { rt.viewAsks.collect { viewAsk.value = ViewAsk(rt.hostId, it) } }
            }
        }
    }

    /** What was read, cleared or seen elsewhere leaves this phone's notifications. */
    private fun withdraw(rt: HostRuntime, run: String, mark: dev.agentmesh.gen.agentmesh.v1.ReadMarked) {
        val seen = mark.seenList.toSet() - rt.saw.keys
        val read = mark.noticesList.toSet()
        val state = rt.state.value
        val agents = state.agents
        // A phone set to ring while the user is at a computer keeps what was only seen there.
        val rings = state.settings["app.notify.phone_when_present"]?.value?.boolValue == true
        synchronized(heldBack) {
            val held = heldBack[rt.hostId]
            for (seq in seen) {
                val n = held?.get(seq) ?: continue
                if (n.kind in ASK_KINDS) heldSeen.add(rt.hostId to seq) else held.remove(seq)
            }
        }
        // A question seen there goes only where it comes again: someone is at a computer and the host pushes here.
        val again = rt.elsewhere && prefs.push.value
        notifier.withdraw(rt.hostId) { seq, agent, asks ->
            seq in seen && !rings && (!asks || again) || seq in read || (!asks && run.isNotEmpty() && seq <= mark.seq && agents[agent]?.runId == run)
        }
    }

    /** The notices kept back while someone is at a computer, by host and number. */
    private val heldBack = HashMap<String, LinkedHashMap<Long, Notice>>()

    /** The held questions seen at a computer: they come when the user leaves, not by their time. */
    private val heldSeen = HashSet<Pair<String, Long>>()

    private fun hold(hostId: String, n: Notice) {
        synchronized(heldBack) { heldBack.getOrPut(hostId) { LinkedHashMap() }[n.seq] = n }
        // A question left unseen this long comes after all.
        if (n.kind in ASK_KINDS) scope.launch {
            delay(HELD_ASKS_MS)
            release(hostId, n.seq)
        }
    }

    /** Posts what was kept back and still waits or is unread, questions first; [only] one of them. */
    private fun release(hostId: String, only: Long? = null) {
        val due = synchronized(heldBack) {
            val held = heldBack[hostId] ?: return
            if (only != null && (hostId to only) in heldSeen) return
            if (only == null) heldSeen.removeAll { it.first == hostId }
            if (only == null) held.values.toList().also { held.clear() } else listOfNotNull(held.remove(only))
        }
        val s = _runtimes.value[hostId]?.state?.value ?: return
        val asking = waitingFor(s).mapTo(HashSet()) { it.agent.id }
        val unread = s.unread?.mapTo(HashSet()) { it.seq }
        // An agent has one notification here: its news would take its question's place.
        due.filter { if (it.kind in ASK_KINDS) it.agentId in asking else it.agentId !in asking && (unread == null || it.seq in unread) }
            .sortedWith(compareBy({ it.kind !in ASK_KINDS }, { it.seq }))
            .forEach { show(hostId, Notice(it.kind, it.title, it.body, it.agentId, it.tab, it.seq, held = true)) }
    }

    /** Posts a notice unless the user is looking at that agent now. */
    private fun show(hostId: String, n: Notice) {
        if (viewing.value == (hostId to n.agentId)) return
        val many = hosts.hosts.value.size > 1
        val s = _runtimes.value[hostId]?.state?.value
        val a = s?.agents?.get(n.agentId)
        notifier.post(hostId, if (many) hosts.get(hostId)?.name else null, Notice(n.kind, shownTitle(n.title, a, s?.runs?.get(a?.runId)), n.body, n.agentId, n.tab, n.seq, n.held))
        // It came up while the user is in the app: other devices need not say it too.
        if (inFront()) _runtimes.value[hostId]?.markSeen(listOf(n.seq))
    }

    /**
     * A push from host [hostId] (its UnifiedPush instance), decrypted. The host already applied its notify
     * settings; a push from a daemon other than the one this host is now is dropped, and so is any while push is off.
     */
    fun onPush(hostId: String, p: PushPayload) {
        // A push the server held while the phone was offline can arrive after push was turned off.
        if (!prefs.push.value) return
        val host = hosts.get(hostId) ?: return
        if (host.daemonId != null && p.daemon != host.daemonId) return
        if (p.isTest) return notifier.showInfo(hostId, tr(p.title), tr(p.body))
        // The plan or question it announced is answered elsewhere: clear it. Nothing to connect for it.
        if (p.isCancel) return notifier.cancel(hostId, p.agent)
        p.toNotice()?.let { show(hostId, it) }
    }

    /** Turns push on: picks the distributor (asking the user when there are several), then registers every host. */
    fun enablePush(activity: android.app.Activity, done: (Boolean) -> Unit) = push.pick(activity) { ok ->
        if (ok) {
            prefs.setPush(true)
            for (h in hosts.hosts.value) runCatching { push.register(h.id, h.name) }
        }
        done(ok)
    }

    /**
     * Turns push off: the distributor drops the registrations at once, then each reachable host is told to stop (all
     * at the same time, in the background; a host registers again only once its call is answered or timed out).
     */
    fun disablePush() {
        prefs.setPush(false)
        val ids = hosts.hosts.value.map { it.id }
        for (id in ids) {
            runCatching { push.unregister(id) }
            pushRegistrar.forget(id)
        }
        pushRegistrar.unregisterAt(ids)
    }

    /** A hint that the network or the app changed: the hosts already connecting try again now. */
    fun nudgeAll() = _runtimes.value.values.filter { synchronized(started) { it.hostId in started } }.forEach { it.nudge() }

    fun watchProcess(context: Context) {
        ProcessLifecycleOwner.get().lifecycle.addObserver(object : DefaultLifecycleObserver {
            override fun onStart(owner: LifecycleOwner) {
                connectAll()
                nudgeAll()
            }
        })
        val cm = context.getSystemService(ConnectivityManager::class.java)
        cm.registerDefaultNetworkCallback(object : ConnectivityManager.NetworkCallback() {
            override fun onAvailable(network: Network) = nudgeAll()
        })
    }
}

open class MeshApp : Application() {
    lateinit var container: AppContainer
        private set

    /** What the app runs on; a test application replaces the Keystore and the network. */
    protected open fun createContainer(): AppContainer = AppContainer(this, KeystoreSecretBox())

    override fun onCreate() {
        super.onCreate()
        loadLanguage(this)
        container = createContainer()
        container.watchProcess(this)
    }

    override fun onConfigurationChanged(newConfig: Configuration) {
        super.onConfigurationChanged(newConfig)
        loadLanguage(this) // the system's language may be what changed
        container.notifier.createChannels()
    }
}
