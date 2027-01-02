package dev.agentmesh.android.ui

import android.widget.Toast
import androidx.compose.ui.platform.LocalContext
import dev.agentmesh.android.derive.SetupStepName
import dev.agentmesh.android.derive.answerTab
import dev.agentmesh.android.derive.projectKey
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.animation.core.tween
import androidx.compose.animation.slideOutHorizontally
import androidx.compose.animation.slideInHorizontally
import androidx.compose.animation.ExitTransition
import androidx.compose.animation.EnterTransition
import androidx.compose.material3.Text
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.size
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.ui.Alignment
import dev.agentmesh.android.derive.preferredColour
import dev.agentmesh.android.lang.tr
import dev.agentmesh.android.ui.home.HomeActions
import dev.agentmesh.android.ui.home.HomeModel
import dev.agentmesh.android.ui.home.HomeScreen
import dev.agentmesh.android.ui.home.LocalProjects
import dev.agentmesh.android.ui.home.SearchScreen
import dev.agentmesh.android.ui.home.rememberHome
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.ui.platform.testTag
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import androidx.navigation.compose.currentBackStackEntryAsState
import kotlinx.coroutines.launch
import kotlinx.coroutines.withTimeoutOrNull
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import kotlinx.coroutines.flow.first
import androidx.compose.runtime.getValue
import androidx.navigation.NavHostController
import androidx.navigation.NavBackStackEntry
import androidx.navigation.NavType
import androidx.navigation.compose.NavHost
import androidx.navigation.navArgument
import dev.agentmesh.android.derive.DraftRole
import dev.agentmesh.android.derive.DraftSpec
import dev.agentmesh.android.derive.known
import dev.agentmesh.android.notify.Tab
import androidx.navigation.compose.composable
import androidx.navigation.compose.rememberNavController
import dev.agentmesh.android.ui.settings.DeviceSettingsScreen
import dev.agentmesh.android.ui.settings.AccountsScreen
import dev.agentmesh.android.ui.settings.HostSettingsScreen
import dev.agentmesh.android.ui.settings.KnowledgeScreen
import dev.agentmesh.android.net.toJson
import dev.agentmesh.android.ui.settings.LoginScreen
import dev.agentmesh.android.ui.settings.LocalEnginesScreen
import dev.agentmesh.android.ui.settings.PluginsScreen
import dev.agentmesh.android.ui.settings.asBool
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tr

object Routes {
    /** Home: the leads, and a page for each project. */
    const val HOME = "home"
    /** Settings › Hosts. */
    const val ADD = "host/new"
    const val PAIR = "pair"
    /** Sign in a browser (the hosted web client); with no host, a link from outside: the screen asks which one. */
    const val BROWSER = "browser?host={host}"
    /** Makes a link that pairs another device with the host. */
    const val PAIR_DEVICE = "host/{id}/pair"
    const val EDIT = "host/{id}/edit"
    const val LOG = "host/{id}/log"
    /** A host's settings; `key` (an `OpenView` ask's `--key`) names the setting to scroll to and mark, and `group`
     * (its `--target`) the section to scroll to when no key is named. */
    const val HOST_SETTINGS = "host/{id}/settings?key={key}&group={group}"
    const val PLUGINS = "host/{id}/plugins"
    const val LOCAL_ENGINES = "host/{id}/local"
    const val KNOWLEDGE = "host/{id}/knowledge"
    /** The host's accounts: each CLI's, in pick order (`AccountsScreen`). */
    const val ACCOUNTS = "host/{id}/accounts"
    /** An account's login terminal, started by `LoginAccount` (`LoginScreen`). */
    const val LOGIN = "host/{id}/login/{login}?url={url}"
    /** Installs `kind` (a CLI or git) on the host, or signs it in: the command, then its terminal (`SetupScreen`). */
    const val SETUP = "host/{id}/setup/{kind}/{step}"
    /** Every project, lead and agent by name. */
    const val SEARCH = "search"
    const val AGENT = "host/{id}/agent/{agent}?tab={tab}"
    const val SETTINGS = "settings"
    const val ACTIVITY = "activity"
    /** What's new: the release notes the app carries (`NewsScreen`). */
    const val NEWS = "news"
    const val SHELL = "host/{id}/shell/{shell}"
    /** A chat not started yet (`DraftScreen`): what it will start is in the route. */
    const val DRAFT = "host/{id}/draft/{role}?kind={kind}&repo={repo}&group={group}&run={run}&start={start}&newProject={newProject}"

    fun browser(id: String?) = "browser?host=${android.net.Uri.encode(id.orEmpty())}"
    fun pairDevice(id: String) = "host/$id/pair"
    fun edit(id: String) = "host/$id/edit"
    fun log(id: String) = "host/$id/log"
    fun hostSettings(id: String, key: String = "", group: String = "") =
        "host/$id/settings?key=${android.net.Uri.encode(key)}&group=${android.net.Uri.encode(group)}"
    fun plugins(id: String) = "host/$id/plugins"
    fun localEngines(id: String) = "host/$id/local"
    fun knowledge(id: String) = "host/$id/knowledge"
    fun accounts(id: String) = "host/$id/accounts"
    fun login(id: String, login: String, url: String = "") = "host/$id/login/$login?url=${android.net.Uri.encode(url)}"
    fun setup(id: String, kind: String, step: SetupStepName) = "host/$id/setup/$kind/${step.name}"
    fun shell(id: String, shell: String) = "host/$id/shell/$shell"
    fun agent(id: String, agent: String, tab: Tab = Tab.Chat) = "host/$id/agent/$agent?tab=${tab.name}"
    fun draft(d: DraftSpec): String {
        fun e(v: String) = android.net.Uri.encode(v)
        return "host/${d.hostId}/draft/${d.role.name}?kind=${e(d.kind)}&repo=${e(d.repo)}&group=${e(d.group)}&run=${e(d.runId)}&start=${e(d.start)}&newProject=${d.newProject}"
    }
}

/**
 * The app's screens over the home screen: a phone shows one at a time, a window from the medium width class on
 * (`WindowClass.kt`) keeps home on the left and shows an agent, a terminal or a draft beside it. Opening an agent replaces
 * the one on screen (`popUpTo` home), so Back from any agent goes home; a notification's agent opens the same way.
 */
@Composable
fun AppNav(nav: NavHostController = rememberNavController()) {
    val container = LocalContainer.current
    val context = LocalContext.current
    val runtimes by container.runtimes.collectAsStateWithLifecycleCompat()
    fun openAgent(host: String, agent: String, tab: Tab) {
        nav.navigate(Routes.agent(host, agent, tab)) { popUpTo(Routes.HOME) }
    }
    fun openShell(host: String, shell: String) {
        nav.navigate(Routes.shell(host, shell)) { popUpTo(Routes.HOME) }
    }
    // A tapped notification: home, then the agent on top of it, so Back goes home.
    val link by container.deepLink.collectAsStateWithLifecycleCompat()
    LaunchedEffect(link) {
        val l = link ?: return@LaunchedEffect
        // On a cold start the host's runtime isn't built yet: wait for it (a removed host never comes).
        val there = kotlinx.coroutines.withTimeoutOrNull(5_000) { container.runtimes.first { it.containsKey(l.hostId) } }
        container.deepLink.value = null
        if (there == null) return@LaunchedEffect
        // `popUpTo` drops whatever is open (an agent already on screen included), so the stack is always home, the agent,
        // however often a notification is tapped (NavTest).
        // The host's own questions about a local model's memory are of no agent: they are answered with its engines.
        if (l.agentId.isEmpty()) nav.navigate(Routes.localEngines(l.hostId)) { popUpTo(Routes.HOME) }
        else openAgent(l.hostId, l.agentId, answerTab(l.tab, there[l.hostId]?.state?.value?.permissions.orEmpty(), l.agentId))
    }
    // An agentmesh://pair link opened from outside: the pairing screen, with the link in its field (nothing is sent until Pair).
    val pairLink by container.pairLink.collectAsStateWithLifecycleCompat()
    LaunchedEffect(pairLink) {
        if (pairLink != null && nav.currentDestination?.route != Routes.PAIR) nav.navigate(Routes.PAIR) { launchSingleTop = true }
    }
    // An agentmesh://browser link opened from outside: the sign-in screen, with the code in its field (nothing is sent until the user confirms).
    val browserLink by container.browserLink.collectAsStateWithLifecycleCompat()
    LaunchedEffect(browserLink) {
        if (browserLink != null && nav.currentDestination?.route != Routes.BROWSER) nav.navigate(Routes.browser(null)) { launchSingleTop = true }
    }
    // An agent asked the app to show something (`OpenView`): the desktop's rule — a dialog the user opens or dismisses,
    // switching at once only when that host's `app.open_views` is on. Showing a login terminal pane asks nothing more:
    // the host validated it, and starting a login stays the device's.
    var pendingView by remember { mutableStateOf<dev.agentmesh.android.ViewAsk?>(null) }
    fun showView(ask: dev.agentmesh.android.ViewAsk) {
        val state = runtimes[ask.hostId]?.state?.value ?: return
        val v = ask.request
        val agent = state.agents[v.target]
        when (v.view) {
            "agent" -> if (agent != null) openAgent(ask.hostId, v.target, Tab.Chat)
            // A terminal view may name an account-login terminal instead of an agent (the host validated its
            // `kind=login` label): that is the login screen, as the desktop's LoginTerminalDialog shows it.
            "terminal" -> if (agent != null) openAgent(ask.hostId, v.target, Tab.Terminal)
                else nav.navigate(Routes.login(ask.hostId, v.target)) { popUpTo(Routes.HOME); launchSingleTop = true }
            "messages", "plan" -> if (agent != null) openAgent(ask.hostId, v.target, Tab.Chat)
            "pr" -> if (v.agentId in state.agents) openAgent(ask.hostId, v.agentId, Tab.Details)
            "run" -> state.runs[v.target]?.let { dev.agentmesh.android.derive.leaderOf(it, state.agents) }
                ?.let { openAgent(ask.hostId, it.id, Tab.Details) }
            "pair" -> nav.navigate(Routes.pairDevice(ask.hostId)) { launchSingleTop = true }
            // `key` names one setting to mark; `target` (a section) is where to land without one. The desktop
            // filters by the target as a search query; this screen has no search box, so it scrolls to the section.
            "settings" -> nav.navigate(Routes.hostSettings(ask.hostId, v.key, v.target)) { launchSingleTop = true }
            else -> nav.navigate(Routes.login(ask.hostId, v.target)) { popUpTo(Routes.HOME); launchSingleTop = true }
        }
    }
    val viewAsk by container.viewAsk.collectAsStateWithLifecycleCompat()
    LaunchedEffect(viewAsk) {
        val ask = viewAsk ?: return@LaunchedEffect
        container.viewAsk.value = null
        val openViews = runtimes[ask.hostId]?.state?.value?.settings?.get("app.open_views")?.value?.toJson()?.asBool() == true
        if (openViews) showView(ask) else pendingView = ask
    }
    pendingView?.let { ask ->
        val state = runtimes[ask.hostId]?.state?.value
        val v = ask.request
        fun name(id: String) = state?.agents?.get(id)?.name
        val who = v.from.ifEmpty { t("An agent") }
        val text = when (v.view) {
            "agent" -> name(v.target)?.let { t("{agent} wants to show you {name}'s chat.", "agent" to who, "name" to it) }
                ?: t("{agent} wants to show you an agent's chat.", "agent" to who)
            "terminal" -> if (v.target in state?.agents.orEmpty()) name(v.target)?.let { t("{agent} wants to show you {name}'s terminal.", "agent" to who, "name" to it) }
                ?: t("{agent} wants to show you an agent's terminal.", "agent" to who)
                else t("{agent} wants to show you a sign-in terminal.", "agent" to who)
            "messages" -> name(v.target)?.let { t("{agent} wants to show you {name}'s messages.", "agent" to who, "name" to it) }
                ?: t("{agent} wants to show you an agent's messages.", "agent" to who)
            "plan" -> name(v.target)?.let { t("{agent} wants to show you {name}'s plan.", "agent" to who, "name" to it) }
                ?: t("{agent} wants to show you an agent's plan.", "agent" to who)
            "pr" -> t("{agent} wants to show you pull request {number}.", "agent" to who, "number" to v.target.substringAfterLast('/'))
            "run" -> state?.runs?.get(v.target)?.title?.takeIf { it.isNotEmpty() }?.let { t("{agent} wants to show you the run {title}.", "agent" to who, "title" to it) }
                ?: t("{agent} wants to show you the run.", "agent" to who)
            "pair" -> t("{agent} wants to show you the screen that pairs a device.", "agent" to who)
            "settings" -> if (v.key.isNotEmpty()) t("{agent} wants to show you the settings ({where}).", "agent" to who, "where" to v.key)
                else if (v.target.isNotEmpty()) t("{agent} wants to show you the settings ({where}).", "agent" to who, "where" to tr(v.target))
                else t("{agent} wants to show you the settings.", "agent" to who)
            else -> t("{agent} wants to show you something.", "agent" to who)
        }
        androidx.compose.material3.AlertDialog(
            onDismissRequest = { pendingView = null },
            title = { Text(t("An agent asks for your attention")) },
            text = { Text(text) },
            confirmButton = {
                androidx.compose.material3.TextButton(onClick = { pendingView = null; showView(ask) }) { Text(t("Open")) }
            },
            dismissButton = {
                androidx.compose.material3.TextButton(onClick = { pendingView = null }) { Text(t("Dismiss")) }
            },
        )
    }
    val entry by nav.currentBackStackEntryAsState()
    val route = entry?.destination?.route
    val open = when (route) {
        Routes.AGENT -> entry?.arguments?.let { it.getString("id").orEmpty() to it.getString("agent").orEmpty() }
        else -> null
    }
    val layout = rememberWindowLayout()
    val beside = layout.listBeside && (route == null || route == Routes.HOME || route == Routes.AGENT || route == Routes.SHELL || route == Routes.DRAFT)
    val scope = rememberCoroutineScope()
    val model = rememberHome()
    var grouping by remember { mutableStateOf<Pair<String, GroupAsk>?>(null) }
    var shellProblem by remember { mutableStateOf<String?>(null) }
    var startProblem by remember { mutableStateOf<String?>(null) }
    // A draft chat: nothing exists on the host until its first message (DraftScreen).
    fun openDraft(d: DraftSpec) { nav.navigate(Routes.draft(d)) { launchSingleTop = true; if (layout.listBeside) popUpTo(Routes.HOME) } }
    val actions = HomeActions(
        openAgent = ::openAgent,
        settings = { nav.navigate(Routes.SETTINGS) { launchSingleTop = true } },
        activity = { nav.navigate(Routes.ACTIVITY) { launchSingleTop = true } },
        search = { nav.navigate(Routes.SEARCH) { launchSingleTop = true } },
        newLead = { h, repo, group -> openDraft(DraftSpec(h, DraftRole.Lead, repo = if (group.isEmpty()) repo else "", group = group)) },
        newProject = { h -> openDraft(DraftSpec(h, DraftRole.Lead, newProject = true)) },
        newAgent = { h, repo, group -> openDraft(DraftSpec(h, DraftRole.Agent, repo = if (group.isEmpty()) repo else "", group = group)) },
        addAgent = { h, run -> openDraft(DraftSpec(h, DraftRole.Worker, runId = run)) },
        openStart = { h, start ->
            val asked = runtimes[h]?.state?.value?.starts?.firstOrNull { it.id == start }
            val role = when {
                asked?.lead?.role == dev.agentmesh.gen.agentmesh.v1.AgentRole.AGENT_ROLE_WORKER -> DraftRole.Worker
                asked?.lead?.plain == true -> DraftRole.Agent
                else -> DraftRole.Lead
            }
            openDraft(DraftSpec(h, role, repo = asked?.place?.path.orEmpty(), runId = if (role == DraftRole.Worker) asked?.runId.orEmpty() else "", start = start))
        },
        group = { h, ask -> grouping = h to ask },
        startOperator = { h, kind ->
            scope.launch {
                try {
                    val started = runtimes[h]?.startSetup(kind) ?: return@launch
                    openAgent(h, started.agent.id, Tab.Chat)
                    if (started.note.isNotEmpty()) Toast.makeText(context, tr(started.note), Toast.LENGTH_LONG).show()
                } catch (e: kotlinx.coroutines.CancellationException) {
                    throw e
                } catch (e: Exception) {
                    startProblem = dev.agentmesh.android.chat.say(e)
                }
            }
        },
        openShell = ::openShell,
        setup = { h, kind, step -> nav.navigate(Routes.setup(h, kind, step)) { launchSingleTop = true } },
        // A terminal in the project's folder: started on the host, then its screen. A refusal (an unknown folder, a device that may not) is said.
        newShell = { h, repo, group ->
            scope.launch {
                try {
                    val sh = runtimes[h]?.openShell(repo, group) ?: return@launch
                    container.prefs.markPhoneShell(h, sh.id)
                    openShell(h, sh.id)
                } catch (e: kotlinx.coroutines.CancellationException) { throw e } catch (e: Exception) { shellProblem = dev.agentmesh.android.chat.say(e) }
            }
        },
        pair = { nav.navigate(Routes.PAIR) }, addHost = { nav.navigate(Routes.ADD) },
        openNews = { nav.navigate(Routes.NEWS) { launchSingleTop = true } },
    )
    // A CLI that is missing or signed out is installed or signed in from any model sheet: by the host itself, else (an
    // older one) by asking its Operator.
    val fixCli: (dev.agentmesh.android.HostRuntime, CliFix) -> Unit = fix@{ rt, (kind, step, request) ->
        val daemon = rt.state.value.daemon
        if ("setup_terminal" in daemon?.capabilitiesList.orEmpty()) {
            val cli = daemon?.cliInfoList?.firstOrNull { it.kind == kind }
            // A CLI with no command for that system has its vendor's page.
            if (step == SetupStepName.Install && cli != null && cli.installCommand.isEmpty()) {
                openWebPage(context, cli.installUrl)
            } else nav.navigate(Routes.setup(rt.hostId, kind, step)) { launchSingleTop = true }
            return@fix
        }
        scope.launch {
            try {
                val started = rt.startSetup()
                openAgent(rt.hostId, started.agent.id, Tab.Chat)
                if (started.note.isNotEmpty()) Toast.makeText(context, tr(started.note), Toast.LENGTH_LONG).show()
                rt.prompt(started.agent.id, request)
            } catch (e: kotlinx.coroutines.CancellationException) {
                throw e
            } catch (e: Exception) {
                startProblem = dev.agentmesh.android.chat.say(e)
            }
        }
    }
    CompositionLocalProvider(LocalFixCli provides fixCli) {
        Row(Modifier.fillMaxSize().background(MaterialTheme.colorScheme.background)) {
            if (beside) Box(Modifier.width(layout.listWidth).fillMaxHeight()) { HomeScreen(model, actions, open = open) }
            Box(Modifier.weight(1f).fillMaxHeight()) { Routed(nav, runtimes, model, actions, ::openAgent, beside) { startProblem = it } }
        }
    }
    grouping?.let { (host, ask) -> runtimes[host]?.let { GroupAskView(it, ask, model.tabs.known(host, emptySet()).filter { p -> !p.general }) { grouping = null } } }
    startProblem?.let { why ->
        androidx.compose.material3.AlertDialog(
            onDismissRequest = { startProblem = null }, title = { Text(t("Couldn't start the agent")) }, text = { Text(why, Modifier.testTag("new-agent-problem")) },
            confirmButton = { androidx.compose.material3.TextButton(onClick = { startProblem = null }) { Text(t("OK")) } },
        )
    }
    shellProblem?.let { why ->
        androidx.compose.material3.AlertDialog(
            onDismissRequest = { shellProblem = null }, title = { Text(t("Couldn't open a terminal")) }, text = { Text(why, Modifier.testTag("shell-problem")) },
            confirmButton = { androidx.compose.material3.TextButton(onClick = { shellProblem = null }) { Text(t("OK")) } },
        )
    }
}

@Composable
private fun Routed(
    nav: NavHostController, runtimes: Map<String, dev.agentmesh.android.HostRuntime>, model: HomeModel, actions: HomeActions,
    openAgent: (String, String, Tab) -> Unit, beside: Boolean, onProblem: (String) -> Unit,
) {
    val container = LocalContainer.current
    val context = LocalContext.current
    // One short slide (the old page gives way by a quarter of the width), no crossfade: an alpha over the whole window costs
    // a full-window layer on the first frame of every push (happy measured 10-18 ms). Still under reduced motion.
    val reduced = LocalReducedMotion.current
    val ms = 280
    val ease = androidx.compose.animation.core.FastOutSlowInEasing
    // Another agent opened from an agent's strip or details is the same screen with other contents: it doesn't slide.
    fun androidx.compose.animation.AnimatedContentTransitionScope<NavBackStackEntry>.agentToAgent() =
        initialState.destination.route == Routes.AGENT && targetState.destination.route == Routes.AGENT
    NavHost(
        nav, startDestination = Routes.HOME,
        enterTransition = { if (reduced || agentToAgent()) EnterTransition.None else slideInHorizontally(tween(ms, easing = ease)) { it } },
        exitTransition = { if (reduced || agentToAgent()) ExitTransition.None else slideOutHorizontally(tween(ms, easing = ease)) { -it / 4 } },
        popEnterTransition = { if (reduced || agentToAgent()) EnterTransition.None else slideInHorizontally(tween(ms, easing = ease)) { -it / 4 } },
        popExitTransition = { if (reduced || agentToAgent()) ExitTransition.None else slideOutHorizontally(tween(ms, easing = ease)) { it } },
    ) {
        composable(Routes.HOME) {
            if (beside) Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) { Icon(Lucide.Waypoints, null, Modifier.size(48.dp), tint = rail.track) }
            else HomeScreen(model, actions)
        }
        composable(Routes.BROWSER, arguments = listOf(navArgument("host") { type = NavType.StringType; defaultValue = "" })) { e ->
            BrowserSignInScreen(e.arguments?.getString("host")?.ifEmpty { null }, onBack = { nav.back() })
        }
        composable(Routes.PAIR_DEVICE) { e -> runtimes[e.arguments!!.getString("id")!!]?.let { PairDeviceScreen(it) { nav.back() } } ?: Gone { nav.back() } }
        composable(Routes.PAIR) {
            // The screen takes a waiting link (and any that arrives while it is up) itself, once.
            PairScreen(
                null, onBack = { nav.back() },
                // Paired: the host's home, which says what the computer still lacks, and no agent starts by itself. A
                // host too old to say (no `setup_terminal`) still gets a fresh install's first chat with its Operator.
                // Suspends in PairScreen's own coroutine so its spinner stays up, and leaving the screen cancels the wait.
                onPaired = onPaired@{ hostId ->
                    val rt = if (container.hosts.hosts.value.size != 1) null else withTimeoutOrNull(5_000) { container.runtimes.first { it.containsKey(hostId) } }?.get(hostId)
                    if (rt == null || !rt.awaitReady() || "setup_terminal" in rt.state.value.daemon?.capabilitiesList.orEmpty()) {
                        nav.popBackStack(Routes.HOME, inclusive = false)
                        return@onPaired
                    }
                    try {
                        val started = rt.startSetup()
                        nav.popBackStack(Routes.HOME, inclusive = false)
                        openAgent(hostId, started.agent.id, Tab.Chat)
                        if (started.note.isNotEmpty()) Toast.makeText(context, tr(started.note), Toast.LENGTH_LONG).show()
                    } catch (e: kotlinx.coroutines.CancellationException) {
                        throw e
                    } catch (e: Exception) {
                        onProblem(dev.agentmesh.android.chat.say(e))
                        nav.popBackStack(Routes.HOME, inclusive = false)
                    }
                },
            )
        }
        composable(Routes.ADD) { HostFormScreen(null) { nav.back() } }
        composable(Routes.EDIT) { HostFormScreen(it.arguments?.getString("id")) { nav.back() } }
        composable(Routes.ACTIVITY) { CompositionLocalProvider(LocalProjects provides model.tabs.byKey) { ActivityScreen(onBack = { nav.back() }, onOpen = { h, a, t -> openAgent(h, a, t) }) } }
        composable(Routes.NEWS) {
            val askScope = rememberCoroutineScope()
            val ctx = LocalContext.current
            // A second press while the first is on its way must not start a second lead.
            var asking by remember { mutableStateOf(false) }
            dev.agentmesh.android.ui.settings.NewsScreen(
                onBack = { nav.back() },
                onAsk = ask@{ hostId, request ->
                    val rt = runtimes[hostId] ?: return@ask
                    if (asking) return@ask
                    asking = true
                    askScope.launch {
                        try {
                            val general = rt.state.value.generalPath
                            if (general.isNotEmpty()) {
                                val lead = rt.startDraft(DraftSpec(hostId, DraftRole.Lead, repo = general), request, dev.agentmesh.android.derive.DraftChoice())
                                // With no room yet the host starts it later: its draft says so.
                                lead.agent?.let { openAgent(hostId, it.id, Tab.Chat) } ?: actions.openStart(hostId, lead.waiting)
                                return@launch
                            }
                            val started = rt.startSetup()
                            openAgent(hostId, started.agent.id, Tab.Chat)
                            if (started.note.isNotEmpty()) Toast.makeText(ctx, tr(started.note), Toast.LENGTH_LONG).show()
                            rt.prompt(started.agent.id, request)
                        } catch (e: kotlinx.coroutines.CancellationException) {
                            throw e
                        } catch (e: Exception) {
                            onProblem(dev.agentmesh.android.chat.say(e))
                        } finally {
                            asking = false
                        }
                    }
                },
            )
        }
        composable(Routes.SETTINGS) { DeviceSettingsScreen(
            onBack = { nav.back() },
            hosts = HostActions(
                add = { nav.navigate(Routes.ADD) }, pair = { nav.navigate(Routes.PAIR) }, edit = { nav.navigate(Routes.edit(it)) },
                settings = { nav.navigate(Routes.hostSettings(it)) }, log = { nav.navigate(Routes.log(it)) }, browser = { nav.navigate(Routes.browser(it)) }, accounts = { nav.navigate(Routes.accounts(it)) }, pairDevice = { nav.navigate(Routes.pairDevice(it)) },
            ),
            onNews = { nav.navigate(Routes.NEWS) { launchSingleTop = true } },
        ) }
        composable(Routes.LOG) { e -> runtimes[e.arguments!!.getString("id")!!]?.let { LogScreen(it) { nav.back() } } ?: Gone { nav.back() } }
        composable(Routes.SEARCH) { CompositionLocalProvider(LocalProjects provides model.tabs.byKey) { SearchScreen(model, actions) { nav.back() } } }
        composable(Routes.HOST_SETTINGS, arguments = listOf(navArgument("key") { type = NavType.StringType; defaultValue = "" }, navArgument("group") { type = NavType.StringType; defaultValue = "" })) { e -> runtimes[e.arguments!!.getString("id")!!]?.let { rt -> HostSettingsScreen(rt, onPlugins = { nav.navigate(Routes.plugins(rt.hostId)) }, onLocal = { nav.navigate(Routes.localEngines(rt.hostId)) }, onKnowledge = { nav.navigate(Routes.knowledge(rt.hostId)) }, onAccounts = { nav.navigate(Routes.accounts(rt.hostId)) }, focusKey = e.arguments?.getString("key").orEmpty(), focusGroup = e.arguments?.getString("group").orEmpty()) { nav.back() } } ?: Gone { nav.back() } }
        composable(Routes.KNOWLEDGE) { e -> runtimes[e.arguments!!.getString("id")!!]?.let { KnowledgeScreen(it) { nav.back() } } ?: Gone { nav.back() } }
        composable(Routes.LOCAL_ENGINES) { e -> runtimes[e.arguments!!.getString("id")!!]?.let { LocalEnginesScreen(it) { nav.back() } } ?: Gone { nav.back() } }
        composable(Routes.PLUGINS) { e -> runtimes[e.arguments!!.getString("id")!!]?.let { PluginsScreen(it) { nav.back() } } ?: Gone { nav.back() } }
        composable(Routes.ACCOUNTS) { e -> runtimes[e.arguments!!.getString("id")!!]?.let { rt -> AccountsScreen(rt, onBack = { nav.back() }, onLogin = { id, url -> nav.navigate(Routes.login(rt.hostId, id, url)) }) } ?: Gone { nav.back() } }
        composable(Routes.LOGIN, arguments = listOf(navArgument("url") { type = NavType.StringType; defaultValue = "" })) { e ->
            val host = e.arguments!!.getString("id")!!
            runtimes[host]?.let { rt -> LoginScreen(rt, e.arguments!!.getString("login")!!, e.arguments?.getString("url").orEmpty()) { nav.back() } } ?: Gone { nav.back() }
        }
        composable(Routes.SETUP) { e ->
            val host = e.arguments!!.getString("id")!!
            val kind = e.arguments!!.getString("kind")!!
            val step = runCatching { SetupStepName.valueOf(e.arguments!!.getString("step").orEmpty()) }.getOrDefault(SetupStepName.Install)
            val hosts by container.hosts.hosts.collectAsStateWithLifecycleCompat()
            runtimes[host]?.let { rt ->
                SetupScreen(rt, hosts.firstOrNull { it.id == host }?.name.orEmpty(), kind, step, onSignIn = { nav.navigate(Routes.setup(host, kind, SetupStepName.Login)) { popUpTo(Routes.SETUP) { inclusive = true } } }) { nav.back() }
            } ?: Gone { nav.back() }
        }
        composable(
            Routes.DRAFT,
            arguments = listOf("kind", "repo", "group", "run", "start", "newProject").map { n -> navArgument(n) { type = NavType.StringType; defaultValue = "" } },
        ) { e ->
            val host = e.arguments!!.getString("id")!!
            val a = e.arguments!!
            val role = runCatching { DraftRole.valueOf(a.getString("role").orEmpty()) }.getOrDefault(DraftRole.Lead)
            val spec = DraftSpec(host, role, a.getString("kind").orEmpty(), a.getString("repo").orEmpty(), a.getString("group").orEmpty(), a.getString("run").orEmpty(), a.getString("start").orEmpty(), newProject = a.getString("newProject") == "true")
            val hidden by container.prefs.hidden.collectAsStateWithLifecycleCompat()
            runtimes[host]?.let { rt ->
                DraftScreen(
                    rt, spec, { nav.back() }, tone = toneOf(model.tabs.tabOf(host, rt.state.value.runs[spec.runId])?.colour ?: colourOf(model, host, spec.repo, spec.group)), beside = beside, known = remember(model.tabs, hidden) { model.tabs.known(host, hidden) },
                    onSetup = { kind, step -> nav.navigate(Routes.setup(host, kind, step)) { launchSingleTop = true } },
                ) { id, why -> openAgent(host, id, Tab.Chat); why?.let(onProblem) }
            } ?: Gone { nav.back() }
        }
        composable(Routes.SHELL) { e ->
            val host = e.arguments!!.getString("id")!!
            runtimes[host]?.let { ShellScreen(it, e.arguments!!.getString("shell")!!, { nav.back() }, tone = toneOf(colourOf(model, host, it.state.value.shells?.firstOrNull { sh -> sh.id == e.arguments!!.getString("shell") }?.repo.orEmpty())), beside = beside) } ?: Gone { nav.back() }
        }
        composable(
            Routes.AGENT,
            arguments = listOf(
                navArgument("tab") { type = NavType.StringType; defaultValue = Tab.Chat.name },
            ),
        ) { e ->
            val tab = runCatching { Tab.valueOf(e.arguments?.getString("tab").orEmpty()) }.getOrDefault(Tab.Chat)
            // A host removed while this was open (or a tile that was tapped as it went) has nothing to show.
            val host = e.arguments!!.getString("id")!!
            val agent = e.arguments!!.getString("agent")!!
            runtimes[host]?.let { rt ->
                val run = remember(model, agent) { rt.state.value.let { st -> st.agents[agent]?.let { st.runs[it.runId] } } }
                // Its own project's, which may be another than its lead's; a super project's lead has none but its run's.
                val look = remember(model, agent, run) { rt.state.value.agents[agent]?.let { model.tabs.byKey[projectKey(host, it.repo)] } ?: model.tabs.tabOf(host, run) }
                CompositionLocalProvider(LocalProjects provides model.tabs.byKey) { AgentScreen(rt, agent, { nav.back() }, tab, tone = toneOf(look?.colour ?: preferredColour(host)), beside = beside, onAgent = { id, t -> openAgent(host, id, t) }) }
            } ?: Gone { nav.back() }
        }
    }
}

/**
 * Back one screen, never off the first: a screen still sliding away takes a second tap, which would empty the stack and
 * leave the app drawing nothing.
 */
private fun NavHostController.back() { if (previousBackStackEntry != null) popBackStack() }

/** The colour of the project a terminal or a draft is in: its tab's, else the host's. */
private fun colourOf(model: HomeModel, host: String, repo: String, group: String = ""): Int =
    model.tabs.all.firstOrNull { t -> t.hostId == host && (if (group.isNotEmpty()) t.group == group else repo.isNotEmpty() && t.sections.any { it.project.repo == repo }) }?.colour ?: preferredColour(host)

@Composable
private fun Gone(onBack: () -> Unit) {
    androidx.compose.runtime.LaunchedEffect(Unit) { onBack() }
    Text(t("This host was removed."))
}
