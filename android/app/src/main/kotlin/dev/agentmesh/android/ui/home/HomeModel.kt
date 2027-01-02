package dev.agentmesh.android.ui.home

import dev.agentmesh.android.derive.SetupStepName
import dev.agentmesh.android.ui.news
import androidx.compose.runtime.getValue
import dev.agentmesh.android.ui.GroupAsk
import dev.agentmesh.gen.agentmesh.v1.ProjectStart
import dev.agentmesh.gen.agentmesh.v1.ProjectStartState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.remember
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.derive.HomeHost
import dev.agentmesh.android.derive.HomeTabs
import dev.agentmesh.android.derive.ShellRow
import dev.agentmesh.android.derive.SidebarHost
import dev.agentmesh.android.derive.buildTabs
import dev.agentmesh.android.derive.groupsOf
import dev.agentmesh.android.derive.looks
import dev.agentmesh.android.derive.shownRepos
import dev.agentmesh.android.derive.waitingFor
import dev.agentmesh.android.net.toJson
import dev.agentmesh.android.notify.Tab
import dev.agentmesh.android.store.ConnState
import dev.agentmesh.android.store.HostState
import dev.agentmesh.android.ui.LocalContainer
import dev.agentmesh.android.ui.chat.isReadOnlyDevice
import dev.agentmesh.android.ui.collectAsStateWithLifecycleCompat
import dev.agentmesh.android.ui.connSentence
import dev.agentmesh.android.ui.forScreen
import dev.agentmesh.android.lang.t
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.flow.flowOn

/** A host as the home screen shows it: [note] says why it is down, empty while it is up. */
data class HostStatus(
    val hostId: String, val name: String, val up: Boolean, val loading: Boolean, val readOnly: Boolean, val note: String,
    /** The projects it is making ready for a lead, or could not. */
    val starts: List<ProjectStart> = emptyList(),
    /** How many runs that are over are not read yet ([HostRuntime.loadOlderRuns]). */
    val unread: Int = 0,
    /** How many of them could not be read. */
    val unreadable: Int = 0,
    /** Its certificate is not the paired one: only pairing again helps. */
    val repair: Boolean = false,
    /** It can start a lead in a place it does not have as a project yet. */
    val startsProjects: Boolean = false,
    /** It has General, and no Operator. */
    val general: Boolean = false,
)

/** Everything the home screen draws, across hosts: equal when nothing a row shows changed. */
data class HomeModel(val hosts: List<HostStatus>, val tabs: HomeTabs = HomeTabs(emptyList(), emptyList(), emptyMap()), /** Leads' rows of news not opened yet. */ val unread: Int = 0, /** What waits for the user. */ val waiting: Int = 0) {
    val many: Boolean get() = hosts.size > 1
    /** Hosts are paired but none has said anything yet. */
    val loading: Boolean get() = hosts.isNotEmpty() && hosts.all { it.loading }
    val writable: List<HostStatus> get() = hosts.filter { !it.readOnly }
    /** A connected computer can make a new project for this device. */
    val canNewProject: Boolean get() = hosts.any { it.up && !it.readOnly && it.startsProjects }
    fun host(id: String) = hosts.firstOrNull { it.hostId == id }
    fun canAct(id: String) = host(id)?.readOnly == false
}

private fun noteOf(c: ConnState): String = when (c) {
    is ConnState.Reconnecting -> t("Offline: {reason}", "reason" to c.error)
    is ConnState.Stopped -> connSentence(c)
    else -> ""
}

private fun loadingOf(s: HostState) = !s.synced && s.conn !is ConnState.Stopped && s.conn !is ConnState.Reconnecting

/** One host's state as [buildTabs] takes it. A working agent's live detail is left out ([forScreen]), so its frames redraw nothing here. */
fun homeHost(hostId: String, name: String, s: HostState): HomeHost {
    val waiting = waitingFor(s)
    return HomeHost(
        SidebarHost(
            hostId, name, s.conn is ConnState.Ready, loadingOf(s), s.runs, s.agents.mapValues { it.value.forScreen() }, waiting.mapTo(HashSet()) { it.agent.id }, s.agentWaits, s.leadLastMessages,
            s.shells.orEmpty().map { ShellRow(it.id, it.repo, if (it.hasStartedAt()) it.startedAt.seconds * 1000 else 0L, it.exited) }, s.pullRequests,
            groupsOf(s.settings["projects.groups"]?.takeIf { it.isSet }?.value?.toJson()), s.generalPath,
        ),
        waiting, s.activity, s.looks(), s.shownRepos(), s.clockSkewMs,
    )
}

/** The model of every paired host, kept current while the screen is started and built off the main thread. */
@Composable
fun rememberHome(): HomeModel {
    val container = LocalContainer.current
    val hosts by container.hosts.hosts.collectAsStateWithLifecycleCompat()
    val runtimes by container.runtimes.collectAsStateWithLifecycleCompat()
    val pins by container.prefs.pins.collectAsStateWithLifecycleCompat()
    val hidden by container.prefs.hidden.collectAsStateWithLifecycleCompat()
    val folds by container.prefs.folds.collectAsStateWithLifecycleCompat()
    val seen by container.prefs.activitySeen.collectAsStateWithLifecycleCompat()
    // Until the first model is built, the paired hosts are loading (not "no hosts").
    val loading = remember(hosts) { HomeModel(hosts.map { HostStatus(it.id, it.name, up = false, loading = true, readOnly = false, note = "") }) }
    val flow = remember(hosts, runtimes, pins, hidden, seen, folds) {
        val rts: List<HostRuntime> = hosts.mapNotNull { runtimes[it.id] }
        if (rts.isEmpty()) flowOf(loading)
        else combine(rts.map { it.state }) { states ->
            val status = rts.mapIndexed { i, rt ->
                val s = states[i]
                HostStatus(rt.hostId, rt.host?.name ?: rt.hostId, s.conn is ConnState.Ready, loadingOf(s), isReadOnlyDevice(s), noteOf(s.conn), s.starts.filter { it.state != ProjectStartState.PROJECT_START_STATE_DONE }, s.unreadRuns.size, s.unreadable, (s.conn as? ConnState.Stopped)?.reason == ConnState.Reason.Pin, "project_start" in s.daemon?.capabilitiesList.orEmpty(), s.generalPath.isNotEmpty())
            }
            HomeModel(
                status, buildTabs(rts.mapIndexed { i, rt -> homeHost(rt.hostId, status[i].name, states[i]) }, pins, hidden, folds),
                rts.withIndex().sumOf { (i, rt) -> news(states[i], seen[rt.hostId] ?: 0L).distinctBy { states[i].agents[it.notice.agentId]?.runId ?: it.seq }.size },
                states.sumOf { s -> waitingFor(s).distinctBy { it.agent.id }.size },
            )
        }.flowOn(Dispatchers.Default).distinctUntilChanged()
    }
    return flow.collectAsStateWithLifecycleCompat(loading).value
}

/** Reads every host's runs that are over and not here yet, while [wanted]. */
@Composable
fun OlderRuns(model: HomeModel, wanted: Boolean) {
    val runtimes by LocalContainer.current.runtimes.collectAsStateWithLifecycleCompat()
    val missing = model.hosts.filter { it.up && it.unread > 0 }.map { it.hostId }
    LaunchedEffect(wanted, missing) { if (wanted) missing.forEach { runtimes[it]?.loadOlderRuns() } }
}

/** What the home screen can do: each is a navigation or a sheet the app's root owns. */
class HomeActions(
    val openAgent: (hostId: String, agentId: String, tab: Tab) -> Unit,
    val settings: () -> Unit = {},
    val activity: () -> Unit = {},
    val search: () -> Unit = {},
    /** A draft lead: in the project at [repo], in the super project [group], or nowhere yet when both are empty. */
    val newLead: (hostId: String, repo: String, group: String) -> Unit = { _, _, _ -> },
    /** A draft lead in a new project. */
    val newProject: (hostId: String) -> Unit = {},
    /** A plain agent on [kind]: a CLI like in a terminal, no task and no mesh. */
    val newAgent: (hostId: String, repo: String, group: String) -> Unit = { _, _, _ -> },
    val addAgent: (hostId: String, runId: String) -> Unit = { _, _ -> },
    /** Opens a project start again: its progress, or its message after it failed. */
    val openStart: (hostId: String, startId: String) -> Unit = { _, _ -> },
    /** Makes, changes or takes apart a super project. */
    val group: (hostId: String, ask: GroupAsk) -> Unit = { _, _ -> },
    /** On a host from before General: starts the Operator on [kind] ("": the host's first usable CLI), or finds the one that runs, and opens its chat. */
    val startOperator: (hostId: String, kind: String) -> Unit = { _, _ -> },
    val openShell: (hostId: String, shellId: String) -> Unit = { _, _ -> },
    /** [group] (a super project's name) instead of [repo]: the shell opens in the group's own folder. */
    val newShell: (hostId: String, repo: String, group: String) -> Unit = { _, _, _ -> },
    /** Installs a CLI (or git) on the host, or signs it in. */
    val setup: (hostId: String, kind: String, step: SetupStepName) -> Unit = { _, _, _ -> },
    val pair: () -> Unit = {},
    val addHost: () -> Unit = {},
    /** What's new: the release notes the app carries. */
    val openNews: () -> Unit = {},
)
