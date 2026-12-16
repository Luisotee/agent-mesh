package dev.agentmesh.android.ui

import androidx.compose.animation.core.tween
import androidx.compose.animation.slideOutHorizontally
import androidx.compose.animation.slideInHorizontally
import androidx.compose.animation.ExitTransition
import androidx.compose.animation.EnterTransition
import androidx.compose.material3.Text
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.activity.compose.BackHandler
import androidx.compose.material3.DrawerValue
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.ModalDrawerSheet
import androidx.compose.material3.ModalNavigationDrawer
import androidx.compose.material3.PermanentDrawerSheet
import androidx.compose.material3.PermanentNavigationDrawer
import androidx.compose.material3.rememberDrawerState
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

object Routes {
    /** Home: what waits on the user and the live runs. The drawer holds the projects. */
    const val HOME = "home"
    /** Settings › Hosts. */
    const val HOSTS = "hosts"
    const val ADD = "host/new"
    const val PAIR = "pair"
    /** Sign in a browser (the hosted web client); with no host, a link from outside: the screen asks which one. */
    const val BROWSER = "browser?host={host}"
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
    const val DOCK_ALL = "live"
    const val AGENT = "host/{id}/agent/{agent}?tab={tab}"
    const val SETTINGS = "settings"
    const val ACTIVITY = "activity"
    const val SHELL = "host/{id}/shell/{shell}"
    /** A chat not started yet (`DraftScreen`): what it will start is in the route. */
    const val DRAFT = "host/{id}/draft/{role}?kind={kind}&repo={repo}&group={group}&run={run}"

    fun browser(id: String?) = "browser?host=${android.net.Uri.encode(id.orEmpty())}"
    fun edit(id: String) = "host/$id/edit"
    fun log(id: String) = "host/$id/log"
    fun hostSettings(id: String, key: String = "", group: String = "") =
        "host/$id/settings?key=${android.net.Uri.encode(key)}&group=${android.net.Uri.encode(group)}"
    fun plugins(id: String) = "host/$id/plugins"
    fun localEngines(id: String) = "host/$id/local"
    fun knowledge(id: String) = "host/$id/knowledge"
    fun accounts(id: String) = "host/$id/accounts"
    fun login(id: String, login: String, url: String = "") = "host/$id/login/$login?url=${android.net.Uri.encode(url)}"
    fun shell(id: String, shell: String) = "host/$id/shell/$shell"
    fun agent(id: String, agent: String, tab: Tab = Tab.Chat) = "host/$id/agent/$agent?tab=${tab.name}"
    fun draft(d: DraftSpec): String {
        fun e(v: String) = android.net.Uri.encode(v)
        return "host/${d.hostId}/draft/${d.role.name}?kind=${e(d.kind)}&repo=${e(d.repo)}&group=${e(d.group)}&run=${e(d.runId)}"
    }
}

/**
 * The app's screens, inside one drawer (the projects, what waits on the user, the quota): it slides over home and the
 * agent at a phone's width and stays open beside them from the medium width class on (`WindowClass.kt`). Opening an agent replaces the one on screen
 * (`popUpTo` home), so Back from any agent goes home; a notification's agent opens the same way.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun AppNav(nav: NavHostController = rememberNavController()) {
    val container = LocalContainer.current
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
        openAgent(l.hostId, l.agentId, l.tab)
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
            "run" -> dev.agentmesh.android.derive.leadOf(state.agents.values.filter { it.runId == v.target })
                ?.let { openAgent(ask.hostId, it.id, Tab.Details) }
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
        val what = when (v.view) {
            "agent" -> "${name(v.target) ?: "an agent"}'s chat"
            "terminal" -> if (v.target in state?.agents.orEmpty()) "${name(v.target)}'s terminal" else "a sign-in terminal"
            "messages" -> "${name(v.target) ?: "an agent"}'s messages"
            "plan" -> "${name(v.target) ?: "an agent"}'s plan"
            "pr" -> "pull request ${v.target.substringAfterLast('/')}"
            "run" -> "the run ${state?.runs?.get(v.target)?.title ?: ""}".trim()
            "settings" -> if (v.key.isNotEmpty()) "the settings (${v.key})" else if (v.target.isNotEmpty()) "the settings (${v.target})" else "the settings"
            else -> "something"
        }
        androidx.compose.material3.AlertDialog(
            onDismissRequest = { pendingView = null },
            title = { Text("An agent asks for your attention") },
            text = { Text("${v.from.ifEmpty { "An agent" }} wants to show you $what.") },
            confirmButton = {
                androidx.compose.material3.TextButton(onClick = { pendingView = null; showView(ask) }) { Text("Open") }
            },
            dismissButton = {
                androidx.compose.material3.TextButton(onClick = { pendingView = null }) { Text("Dismiss") }
            },
        )
    }
    val entry by nav.currentBackStackEntryAsState()
    val route = entry?.destination?.route
    val current = when (route) {
        Routes.AGENT -> entry?.arguments?.let { it.getString("id").orEmpty() to it.getString("agent").orEmpty() }
        Routes.SHELL -> entry?.arguments?.let { it.getString("id").orEmpty() to shellScreenId(it.getString("shell").orEmpty()) }
        else -> null
    }
    // The drawer is on the screens that are about the work; settings and forms use the whole window.
    val hasDrawer = route == Routes.HOME || route == Routes.AGENT || route == Routes.SHELL || route == Routes.DOCK_ALL
    val layout = rememberWindowLayout()
    val wide = layout.listBeside
    val drawer = rememberDrawerState(DrawerValue.Closed)
    val scope = rememberCoroutineScope()
    val model = rememberSidebar()
    var adding by rememberSaveable { mutableStateOf<String?>(null) }
    var shellProblem by remember { mutableStateOf<String?>(null) }
    var startProblem by remember { mutableStateOf<String?>(null) }
    // A draft chat: nothing exists on the host until its first message (DraftScreen).
    fun openDraft(d: DraftSpec) { nav.navigate(Routes.draft(d)) { launchSingleTop = true } }
    val reduced = LocalReducedMotion.current
    // The slide stands still under reduced motion.
    fun closeDrawer(then: () -> Unit) { scope.launch { if (reduced) drawer.snapTo(DrawerValue.Closed) else drawer.close() }; then() }
    val actions = SidebarActions(
        openAgent = { h, a, t -> closeDrawer { openAgent(h, a, t) } },
        home = { closeDrawer { nav.popBackStack(Routes.HOME, inclusive = false) } },
        settings = { closeDrawer { nav.navigate(Routes.SETTINGS) } },
        live = { closeDrawer { nav.navigate(Routes.DOCK_ALL) { launchSingleTop = true } } },
        newLead = { h, repo -> closeDrawer { openDraft(DraftSpec(h, DraftRole.Lead, repo = repo)) } },
        addAgent = { h, run -> closeDrawer { openDraft(DraftSpec(h, DraftRole.Worker, runId = run)) } },
        newAgent = { h, repo, kind -> closeDrawer { openDraft(DraftSpec(h, DraftRole.Agent, kind = kind, repo = repo)) } },
        newInGroup = { h, group, kind -> closeDrawer { openDraft(DraftSpec(h, if (kind.isEmpty()) DraftRole.Lead else DraftRole.Agent, kind = kind, group = group)) } },
        startSetup = { h, kind ->
            scope.launch {
                try {
                    val agent = runtimes[h]?.startSetup(kind) ?: return@launch
                    closeDrawer { openAgent(h, agent.id, Tab.Chat) }
                } catch (e: kotlinx.coroutines.CancellationException) {
                    throw e
                } catch (e: Exception) {
                    startProblem = dev.agentmesh.android.chat.say(e)
                }
            }
        },
        addProject = { h -> closeDrawer { adding = h } },
        activity = { closeDrawer { nav.navigate(Routes.ACTIVITY) { launchSingleTop = true } } },
        openShell = { h, s -> closeDrawer { openShell(h, s) } },
        // A terminal in the project's folder: started on the host, then its screen. A refusal (an unknown folder, a device that may not) is said.
        newShell = { h, repo, group ->
            scope.launch {
                try {
                    val sh = runtimes[h]?.openShell(repo, group) ?: return@launch
                    container.prefs.markPhoneShell(h, sh.id)
                    closeDrawer { openShell(h, sh.id) }
                } catch (e: kotlinx.coroutines.CancellationException) { throw e } catch (e: Exception) { shellProblem = dev.agentmesh.android.chat.say(e) }
            }
        },
    )
    val sheet: @Composable () -> Unit = { SidebarContent(model, current, actions, Modifier.statusBarsPadding(), active = wide || drawer.isOpen) }
    // One scrim dim and a slide; no alpha over the window. The menu button of a screen opens it.
    val openDrawer: (() -> Unit)? = if (wide || !hasDrawer) null else ({ scope.launch { if (reduced) drawer.snapTo(DrawerValue.Open) else drawer.open() }; Unit })
    val content: @Composable () -> Unit = {
        Routed(nav, runtimes, model, openDrawer, ::openAgent, wide, onAddAgent = { h, r -> openDraft(DraftSpec(h, DraftRole.Worker, runId = r)) }, onNewLead = { h -> openDraft(DraftSpec(h, DraftRole.Lead)) }, onProblem = { startProblem = it })
        // System Back closes an open (or opening) drawer first. Registered after the NavHost's own callback, so it wins over
        // popping the agent; the scrim tap still animates under reduced motion (the drawer's own dismissal).
        BackHandler(enabled = !wide && (drawer.targetValue == DrawerValue.Open || drawer.currentValue == DrawerValue.Open)) { closeDrawer {} }
    }
    if (wide) {
        PermanentNavigationDrawer(drawerContent = { if (hasDrawer) PermanentDrawerSheet(Modifier.width(layout.drawerWidth)) { sheet() } }, content = content)
    } else {
        // Swipe opens it from home only: elsewhere a horizontal drag belongs to the screen (a terminal, a code block).
        ModalNavigationDrawer(drawerContent = { ModalDrawerSheet { sheet() } }, drawerState = drawer, gesturesEnabled = route == Routes.HOME || drawer.isOpen, content = content)
    }
    adding?.let { host -> runtimes[host]?.let { rt -> AddProjectSheet(rt) { adding = null } } }
    startProblem?.let { why ->
        androidx.compose.material3.AlertDialog(
            onDismissRequest = { startProblem = null }, title = { Text("Couldn't start the agent") }, text = { Text(why, Modifier.testTag("new-agent-problem")) },
            confirmButton = { androidx.compose.material3.TextButton(onClick = { startProblem = null }) { Text("OK") } },
        )
    }
    shellProblem?.let { why ->
        androidx.compose.material3.AlertDialog(
            onDismissRequest = { shellProblem = null }, title = { Text("Couldn't open a terminal") }, text = { Text(why, Modifier.testTag("shell-problem")) },
            confirmButton = { androidx.compose.material3.TextButton(onClick = { shellProblem = null }) { Text("OK") } },
        )
    }
}

@Composable
private fun Routed(
    nav: NavHostController, runtimes: Map<String, dev.agentmesh.android.HostRuntime>, model: SidebarModel, openDrawer: (() -> Unit)?,
    openAgent: (String, String, Tab) -> Unit, wide: Boolean, onAddAgent: (String, String) -> Unit, onNewLead: (String) -> Unit, onProblem: (String) -> Unit,
) {
    val container = LocalContainer.current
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
            HomeScreen(
                model, openDrawer, onAgent = openAgent, onAddAgent = onAddAgent, onLive = { nav.navigate(Routes.DOCK_ALL) }, onNewLead = onNewLead,
                onPair = { nav.navigate(Routes.PAIR) }, onAdd = { nav.navigate(Routes.ADD) },
            )
        }
        composable(Routes.HOSTS) {
            HostsScreen(
                onBack = { nav.popBackStack() }, onAdd = { nav.navigate(Routes.ADD) }, onPair = { nav.navigate(Routes.PAIR) }, onEdit = { nav.navigate(Routes.edit(it)) },
                onHostSettings = { nav.navigate(Routes.hostSettings(it)) }, onLog = { nav.navigate(Routes.log(it)) },
                onBrowser = { nav.navigate(Routes.browser(it)) },
            )
        }
        composable(Routes.BROWSER, arguments = listOf(navArgument("host") { type = NavType.StringType; defaultValue = "" })) { e ->
            BrowserSignInScreen(e.arguments?.getString("host")?.ifEmpty { null }, onBack = { nav.popBackStack() })
        }
        composable(Routes.PAIR) {
            // The screen takes a waiting link (and any that arrives while it is up) itself, once.
            PairScreen(
                null, onBack = { nav.popBackStack() },
                // A fresh install's first host: go straight to its setup chat, once the new connection has answered. The
                // pairing can be slow to reach a host, so give up quietly to Home (the drawer's Setup row is still there).
                // Suspend into PairScreen's own coroutine so its spinner stays up, and leaving the screen cancels the wait.
                onPaired = { hostId ->
                    if (container.hosts.hosts.value.size != 1) {
                        nav.popBackStack(Routes.HOME, inclusive = false)
                    } else {
                        val rt = withTimeoutOrNull(5_000) { container.runtimes.first { it.containsKey(hostId) } }?.get(hostId)
                        if (rt == null || !rt.awaitReady()) {
                            nav.popBackStack(Routes.HOME, inclusive = false)
                        } else {
                            try {
                                val agent = rt.startSetup()
                                nav.popBackStack(Routes.HOME, inclusive = false)
                                openAgent(hostId, agent.id, Tab.Chat)
                            } catch (e: kotlinx.coroutines.CancellationException) {
                                throw e
                            } catch (e: Exception) {
                                onProblem(dev.agentmesh.android.chat.say(e))
                                nav.popBackStack(Routes.HOME, inclusive = false)
                            }
                        }
                    }
                },
            )
        }
        composable(Routes.ADD) { HostFormScreen(null) { nav.popBackStack() } }
        composable(Routes.EDIT) { HostFormScreen(it.arguments?.getString("id")) { nav.popBackStack() } }
        composable(Routes.ACTIVITY) { ActivityScreen(onBack = { nav.popBackStack() }, onOpen = { h, a, t -> openAgent(h, a, t) }) }
        composable(Routes.SETTINGS) { DeviceSettingsScreen(onBack = { nav.popBackStack() }, onHosts = { nav.navigate(Routes.HOSTS) }) }
        composable(Routes.LOG) { e -> runtimes[e.arguments!!.getString("id")!!]?.let { LogScreen(it) { nav.popBackStack() } } }
        composable(Routes.DOCK_ALL) { AllHostsDockScreen({ nav.popBackStack() }) { host, agent, tab -> nav.navigate(Routes.agent(host, agent, tab)) } }
        composable(Routes.HOST_SETTINGS, arguments = listOf(navArgument("key") { type = NavType.StringType; defaultValue = "" }, navArgument("group") { type = NavType.StringType; defaultValue = "" })) { e -> runtimes[e.arguments!!.getString("id")!!]?.let { rt -> HostSettingsScreen(rt, onPlugins = { nav.navigate(Routes.plugins(rt.hostId)) }, onLocal = { nav.navigate(Routes.localEngines(rt.hostId)) }, onKnowledge = { nav.navigate(Routes.knowledge(rt.hostId)) }, onAccounts = { nav.navigate(Routes.accounts(rt.hostId)) }, focusKey = e.arguments?.getString("key").orEmpty(), focusGroup = e.arguments?.getString("group").orEmpty()) { nav.popBackStack() } } ?: Gone { nav.popBackStack() } }
        composable(Routes.KNOWLEDGE) { e -> runtimes[e.arguments!!.getString("id")!!]?.let { KnowledgeScreen(it) { nav.popBackStack() } } ?: Gone { nav.popBackStack() } }
        composable(Routes.LOCAL_ENGINES) { e -> runtimes[e.arguments!!.getString("id")!!]?.let { LocalEnginesScreen(it) { nav.popBackStack() } } ?: Gone { nav.popBackStack() } }
        composable(Routes.PLUGINS) { e -> runtimes[e.arguments!!.getString("id")!!]?.let { PluginsScreen(it) { nav.popBackStack() } } ?: Gone { nav.popBackStack() } }
        composable(Routes.ACCOUNTS) { e -> runtimes[e.arguments!!.getString("id")!!]?.let { rt -> AccountsScreen(rt, onBack = { nav.popBackStack() }, onLogin = { id, url -> nav.navigate(Routes.login(rt.hostId, id, url)) }) } ?: Gone { nav.popBackStack() } }
        composable(Routes.LOGIN, arguments = listOf(navArgument("url") { type = NavType.StringType; defaultValue = "" })) { e ->
            val host = e.arguments!!.getString("id")!!
            runtimes[host]?.let { rt -> LoginScreen(rt, e.arguments!!.getString("login")!!, e.arguments?.getString("url").orEmpty()) { nav.popBackStack() } } ?: Gone { nav.popBackStack() }
        }
        composable(
            Routes.DRAFT,
            arguments = listOf("kind", "repo", "group", "run").map { n -> navArgument(n) { type = NavType.StringType; defaultValue = "" } },
        ) { e ->
            val host = e.arguments!!.getString("id")!!
            val a = e.arguments!!
            val role = runCatching { DraftRole.valueOf(a.getString("role").orEmpty()) }.getOrDefault(DraftRole.Lead)
            val spec = DraftSpec(host, role, a.getString("kind").orEmpty(), a.getString("repo").orEmpty(), a.getString("group").orEmpty(), a.getString("run").orEmpty())
            runtimes[host]?.let { rt -> DraftScreen(rt, spec, { nav.popBackStack() }) { id, why -> openAgent(host, id, Tab.Chat); why?.let(onProblem) } } ?: Gone { nav.popBackStack() }
        }
        composable(Routes.SHELL) { e ->
            val host = e.arguments!!.getString("id")!!
            runtimes[host]?.let { ShellScreen(it, e.arguments!!.getString("shell")!!, { nav.popBackStack() }, onMenu = openDrawer.takeIf { nav.previousBackStackEntry?.destination?.route == Routes.HOME }) } ?: Gone { nav.popBackStack() }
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
            runtimes[host]?.let { AgentScreen(it, e.arguments!!.getString("agent")!!, { nav.popBackStack() }, tab, // Opened from Live, the agent keeps its Back arrow to it: the menu is for an agent opened from home or the drawer.
                onMenu = openDrawer.takeIf { nav.previousBackStackEntry?.destination?.route == Routes.HOME }, onAgent = { id -> openAgent(host, id, Tab.Chat) }) } ?: Gone { nav.popBackStack() }
        }
    }
}

@Composable
private fun Gone(onBack: () -> Unit) {
    androidx.compose.runtime.LaunchedEffect(Unit) { onBack() }
    Text("This host was removed.")
}
