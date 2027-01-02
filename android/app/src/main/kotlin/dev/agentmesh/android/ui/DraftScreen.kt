package dev.agentmesh.android.ui

import dev.agentmesh.android.derive.kindsOff
import androidx.compose.foundation.layout.isImeVisible
import androidx.compose.foundation.layout.WindowInsets
import dev.agentmesh.android.ui.chat.paceIcon
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.verticalScroll
import androidx.compose.foundation.rememberScrollState
import androidx.compose.material3.TextButton
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Button
import dev.agentmesh.android.ui.chat.VoiceButton
import dev.agentmesh.android.ui.chat.ComposerChoice
import dev.agentmesh.android.ui.chat.ComposerBox
import dev.agentmesh.android.ui.chat.ChoiceIcon
import dev.agentmesh.android.ui.chat.CheckItem
import dev.agentmesh.android.derive.keptEffort
import dev.agentmesh.android.derive.effortsOf
import dev.agentmesh.android.derive.effortLabel
import dev.agentmesh.android.derive.choiceLabel
import dev.agentmesh.android.theme.Tone
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.text.input.rememberTextFieldState
import androidx.compose.material.icons.automirrored.filled.Send
import androidx.compose.material3.AssistChip
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.DraftChoice
import dev.agentmesh.android.derive.DraftRole
import dev.agentmesh.android.derive.DraftSpec
import dev.agentmesh.android.derive.accountName
import dev.agentmesh.android.derive.cliChoices
import dev.agentmesh.android.derive.cliUnavailable
import dev.agentmesh.android.derive.dictationDefault
import dev.agentmesh.android.ui.chat.LanguageChip
import dev.agentmesh.android.derive.cliName
import dev.agentmesh.android.derive.firstUsableCli
import dev.agentmesh.android.derive.KnownProject
import dev.agentmesh.android.derive.Mode
import dev.agentmesh.android.derive.Pace
import dev.agentmesh.android.derive.label
import dev.agentmesh.android.derive.modeOf
import dev.agentmesh.android.derive.paceOf
import dev.agentmesh.android.derive.placeName
import dev.agentmesh.android.derive.projectKey
import dev.agentmesh.android.derive.startAtWork
import dev.agentmesh.android.derive.setupOf
import dev.agentmesh.android.derive.SetupStepName
import dev.agentmesh.android.derive.startWords
import dev.agentmesh.android.derive.waitWords
import dev.agentmesh.android.derive.projectLaunch
import dev.agentmesh.android.derive.withProjectLaunch
import dev.agentmesh.android.net.toJson
import dev.agentmesh.android.net.toValue
import dev.agentmesh.android.store.ConnState
import dev.agentmesh.gen.agentmesh.v1.PlaceKind
import dev.agentmesh.gen.agentmesh.v1.ProjectStart
import dev.agentmesh.gen.agentmesh.v1.ProjectStartState
import dev.agentmesh.gen.agentmesh.v1.SetModeResponse
import dev.agentmesh.android.ui.chat.MarkdownField
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tr

/**
 * A chat that is not started yet (the desktop's draft tab): "New lead", "New agent" and a run's "Add an agent" open it, with no
 * form. Nothing is created on the host until the first message is sent (`HostRuntime.startDraft`); the CLI, model, effort
 * and launch options are chosen under the field. The host's refusal (the agent cap, the quota reserve, a repo that isn't one)
 * shows under the field and keeps the draft. A device that may not act has no such screen: the home screen doesn't offer it.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun DraftScreen(runtime: HostRuntime, asked: DraftSpec, onBack: () -> Unit, tone: Tone = toneOf(0), beside: Boolean = false, known: List<KnownProject> = emptyList(), onSetup: (kind: String, step: SetupStepName) -> Unit = { _, _ -> }, onStarted: (agentId: String, promptProblem: String?) -> Unit) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    // Opened from no project, it asks for one: the host starts nothing without.
    val asksProject = asked.role != DraftRole.Worker && asked.repo.isEmpty() && asked.group.isEmpty()
    val where = remember { Where(asked.repo, asked.group).also { if (asked.newProject && it.ask == null && !it.known) it.pick(PlaceAsk()) } }
    // A lead's launch options can make it only a chat with its CLI, in a place the host has.
    var plain by rememberSaveable { mutableStateOf(false) }
    val canChat = asked.role == DraftRole.Lead && where.known
    val spec = asked.copy(repo = where.repo, group = where.group, role = if (plain && canChat) DraftRole.Agent else asked.role)
    val text = rememberTextFieldState()
    // The host makes the project and starts the lead by itself (`StartProject`); this follows it, also when opened again later.
    var startId by rememberSaveable { mutableStateOf(asked.start) }
    val start = state.starts.firstOrNull { it.id == startId }
    var editedRun by rememberSaveable { mutableStateOf("") }
    val making = start != null && startAtWork(start)
    val choices = remember(state.settings.keys, state.daemon) { cliChoices(state.settings.keys, state.daemon) }
    val kinds = choices.map { it.kind }
    val unavailable = remember(choices) { choices.mapNotNull { c -> cliUnavailable(c)?.let { c.kind to it } }.toMap() }
    val firstUsable = firstUsableCli(choices, kindsOff(state.settings["agents.kinds_off"]?.value))
    // The CLI the user picked: "" leaves it to the host, which routes the start (a lead by its chain, a worker
    // by the job ranking) -- the preview below asks the host for that same pick instead of sending a CLI of
    // our own choosing. A plain agent's spec names its CLI, so it starts picked.
    var kind by remember {
        // A plain agent names its CLI (its slug is it), so there the first usable CLI stands in when its own cannot start.
        val picked = spec.kind.takeIf { it.isNotEmpty() && it !in unavailable }.orEmpty()
        mutableStateOf(if (spec.role == DraftRole.Agent && picked.isEmpty()) firstUsable.orEmpty() else picked)
    }
    // What the host would start on with nothing picked, at this draft's repo, mode and pace (`mesh route`):
    // asked again when one of those changes (the effect's restart drops a late answer), and shown until then
    // by the first usable CLI, as before, or not at all on an older host.
    var routedKind by remember { mutableStateOf("") }
    var routedModel by remember { mutableStateOf("") }
    var routedEffort by remember { mutableStateOf("") }
    var model by remember { mutableStateOf("") }
    var effort by remember { mutableStateOf("") }
    // The account the new agent runs on: "" is the CLI's own login, and a CLI with one account never shows the choice.
    var account by remember { mutableStateOf("") }
    var base by remember { mutableStateOf("") }
    var launch by remember { mutableStateOf<List<String>?>(null) }
    // The language the user dictates in for this chat; empty follows the run's (a worker's) or the host's default, and is stored with the agent at the start.
    var language by remember { mutableStateOf("") }
    var options by remember { mutableStateOf(false) }
    var picking by rememberSaveable { mutableStateOf(false) }
    // What the model changer offers for this role and repo, and what a pick naming no model runs on (the host names it).
    // A worker's draft names no repo of its own: it works in its lead's, under its run's mode and pace, which
    // is what its preview and its start both route under.
    val runLeadRepo = if (spec.role == DraftRole.Worker) state.agents.values.firstOrNull { it.runId == spec.runId && it.role == dev.agentmesh.gen.agentmesh.v1.AgentRole.AGENT_ROLE_ROOT }?.repo.orEmpty() else ""
    val routeRepo = runLeadRepo.ifEmpty { spec.repo }
    val clis = rememberModelChoices(runtime, role = when (spec.role) { DraftRole.Lead -> "lead"; DraftRole.Worker -> "worker"; DraftRole.Agent -> "agent" }, repo = routeRepo)
    val shownKind = kind.ifEmpty { routedKind.ifEmpty { firstUsable.orEmpty() } }
    val auto = clis?.firstOrNull { it.kind == shownKind }?.default
    var error by remember { mutableStateOf("") }
    var sending by remember { mutableStateOf(false) }
    val busy = sending || making
    var mode by remember { mutableStateOf("") }
    var pace by remember { mutableStateOf("") }
    val prefs = LocalContainer.current.prefs
    val scope = rememberCoroutineScope()
    val connected = state.conn is ConnState.Ready
    // What this computer lacks before a lead can start: the card below says it, and Start waits.
    val setup = remember(state.daemon, state.settings["agents.kinds_off"]?.value) { setupOf(state.daemon, kindsOff(state.settings["agents.kinds_off"]?.value)) }
    val blocked = spec.role == DraftRole.Lead && setup?.blocked == true
    // The hosts paired to this one, a worker's "runs on" choices (empty: this host alone), and the one picked.
    var hosts by remember { mutableStateOf<List<dev.agentmesh.gen.agentmesh.v1.Host>>(emptyList()) }
    var host by remember { mutableStateOf("") }
    LaunchedEffect(spec.role, connected) {
        if (spec.role == DraftRole.Worker && connected) hosts = runtime.listHosts().filter { it.name.isNotEmpty() }
    }
    val runMode = if (spec.role == DraftRole.Worker) state.runs[spec.runId]?.mode.orEmpty() else ""
    val runPace = if (spec.role == DraftRole.Worker) state.runs[spec.runId]?.pace.orEmpty() else ""
    LaunchedEffect(spec.role, spec.repo, routeRepo, mode, pace, runMode, runPace, connected) {
        routedKind = ""; routedModel = ""; routedEffort = ""
        if (!connected || spec.role == DraftRole.Agent) return@LaunchedEffect
        try {
            val r = runtime.awaitApi().routeModel(if (spec.role == DraftRole.Lead) "lead" else "worker", routeRepo, if (spec.role == DraftRole.Worker) runMode else mode, if (spec.role == DraftRole.Worker) runPace else pace)
            val pick = r.pick
            if (pick.isNotEmpty()) {
                val slash = pick.indexOf('/')
                when {
                    slash < 0 -> { routedKind = pick }
                    pick.substringBefore('/') in listOf("claude", "agy", "copilot", "codex", "cursor") -> routedKind = pick.substringBefore('/').also { routedModel = pick.substringAfter('/', "") }
                    else -> { routedKind = "opencode"; routedModel = pick }
                }
                routedEffort = r.effort
            }
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            routedKind = ""; routedModel = ""; routedEffort = ""
        }
    }
    val project = state.settings["launch.projects"]?.takeIf { it.isSet }?.value?.toJson()
    // What the options show first: what this draft chose, else what the project keeps for this CLI.
    val shownLaunch = launch ?: projectLaunch(project, spec.repo, shownKind).orEmpty()

    if (asksProject) FollowWhere(runtime, where, text.text.toString())
    LaunchedEffect(start?.id, start?.state) {
        val s = start ?: return@LaunchedEffect
        when (s.state) {
            ProjectStartState.PROJECT_START_STATE_DONE -> { if (s.place.path.isNotEmpty()) prefs.unhide(projectKey(asked.hostId, s.place.path)); onStarted(s.agentId, null) }
            ProjectStartState.PROJECT_START_STATE_FAILED -> {
                error = s.error
                // Opened again from the list: its message and its place are taken up where they were.
                if (text.text.isBlank()) text.edit { append(s.lead.task.ifEmpty { s.lead.prompt }) }
                if (!where.known && (where.ask == null || asked.newProject && where.ask == PlaceAsk())) where.pick(when (s.place.kind) {
                    PlaceKind.PLACE_KIND_REMOTE -> PlaceAsk(url = s.place.url, name = s.place.name)
                    PlaceKind.PLACE_KIND_NEW -> PlaceAsk(name = s.place.shownPath.ifEmpty { s.place.name }, github = s.github)
                    else -> PlaceAsk(path = s.place.path)
                })
            }
            else -> Unit
        }
    }

    // The one send path: the button and any key reach it.
    fun send() {
        val msg = text.text.toString()
        if (busy || msg.isBlank() || asksProject && !where.ready || blocked) return
        if (shownKind.isEmpty() || shownKind in unavailable) {
            error = unavailable[shownKind]?.let { t("{cli} cannot start here: it is {why}. Pick another CLI in the model sheet.", "cli" to cliName(shownKind), "why" to it) }
                ?: t("No agent CLI can start on this host yet: install one (Claude Code, Antigravity, OpenCode, Copilot, Codex or Grok Build) and log in to it, then send again.")
            return
        }
        sending = true
        error = ""
        scope.launch {
            try {
                // With no model named, a worker starts on the tier the host's automatic pick uses (it has no default model);
                // a lead or a plain agent takes its chain's or the CLI's own.
                // With nothing picked, no tier either: the host routes the worker as the preview routed it.
                val tier = if (spec.role == DraftRole.Worker && model.isBlank() && kind.isNotEmpty()) (clis ?: runtime.awaitApi().listModelChoices(role = "worker", repo = routeRepo).clisList).firstOrNull { it.kind == kind }?.default?.tier.orEmpty() else ""
                // A plain agent (a lead switched to one in its launch options) names its CLI: the shown one stands in.
                val sendKind = if (spec.role == DraftRole.Agent && kind.isEmpty()) shownKind else kind
                val c = DraftChoice(sendKind, tier, model.trim(), effort, base.trim(), launch, language, host, account, mode, pace, editedRun)
                // One that failed is forgotten when it is tried again: its empty run goes with it.
                if (start != null) runtime.endStart(start.id)
                val place = where.found
                if (asksProject && !where.known && place != null) {
                    startId = runtime.startProject(msg, c, place, where.ask?.name.orEmpty(), github = where.ask?.github == true)
                    return@launch
                }
                if (spec.repo.isNotEmpty()) prefs.unhide(projectKey(spec.hostId, spec.repo)) else if (spec.group.isNotEmpty()) prefs.unhide(projectKey(spec.hostId, "group:${spec.group}"))
                val started = runtime.startDraft(spec, msg, c)
                editedRun = ""
                val agent = started.agent
                if (agent == null) { text.edit { replace(0, length, "") }; startId = started.waiting; return@launch }
                onStarted(agent.id, started.promptError?.let { t("The agent started, but its first message was not sent: {error}", "error" to it) })
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                error = say(e)
                // The run taken up again may be what was refused: the next try makes its own.
                editedRun = ""
            } finally {
                sending = false
            }
        }
    }

    val wherePlace = spec.group.ifEmpty { state.placeName(spec.repo) }.ifEmpty { if (spec.role == DraftRole.Worker) state.runs[spec.runId]?.title.orEmpty() else "" }
    val general = spec.repo.isNotEmpty() && spec.repo == state.generalPath
    val hostPlace = runtime.host?.name.orEmpty()
    val place = when {
        wherePlace.isNotEmpty() && hostPlace.isNotEmpty() -> t("{where} on {host}", "where" to wherePlace, "host" to hostPlace)
        wherePlace.isNotEmpty() -> wherePlace
        else -> hostPlace
    }
    CompositionLocalProvider(LocalTone provides tone) {
        SheetFrame(tone.tint, head = {
            HeadRow(beside, onBack) {
                Box(Modifier.size(44.dp).background(if (spec.role == DraftRole.Lead) tone.color else rail.agent, CircleShape), contentAlignment = Alignment.Center) {
                    Icon(when (spec.role) { DraftRole.Lead -> Lucide.Crown; DraftRole.Worker -> Lucide.Hammer; DraftRole.Agent -> Lucide.Terminal }, null, Modifier.size(20.dp), tint = if (spec.role == DraftRole.Lead) rail.ink else tone.color)
                }
                Column(Modifier.padding(start = 14.dp).weight(1f)) {
                    Text(spec.label(), Modifier.testTag("draft-title"), style = MaterialTheme.typography.titleMedium, maxLines = 2, overflow = TextOverflow.Ellipsis)
                    if (place.isNotEmpty()) Text(place, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                }
            }
        }) {
            Column(Modifier.widthIn(max = ReadingWidth).fillMaxSize().imePadding().padding(horizontal = 12.dp).padding(bottom = 10.dp).testTag("draft"), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Column(Modifier.weight(1f).fillMaxWidth().verticalScroll(rememberScrollState()).padding(horizontal = 4.dp, vertical = 18.dp)) {
                    fun end(edit: Boolean) {
                        val s = start ?: return
                        scope.launch {
                            try {
                                val said = s.lead.task.ifEmpty { s.lead.prompt }
                                // Its run stays only for the files the message names.
                                val keep = edit && ("[file: " in said || "[image: " in said)
                                runtime.endStart(s.id, keepRun = keep)
                                if (keep) editedRun = s.runId
                                startId = ""
                                if (edit) text.edit { if (length > 0) append("\n\n"); append(said) }
                            } catch (e: CancellationException) { throw e } catch (e: Exception) { error = say(e) }
                        }
                    }
                    if (making) MakingProject(start!!, onEdit = { end(true) }) { end(false) }
                    else {
                        if (asksProject) WhereField(runtime, where, known, !busy, reposOnly = asked.role == DraftRole.Agent)
                        if (spec.role == DraftRole.Lead && setup != null && setup.blocked) {
                            SetupCard(runtime, runtime.host?.name.orEmpty(), setup, onRun = onSetup, modifier = Modifier.padding(top = 10.dp), hideSkip = true)
                        }
                    }
                }
                if (!connected) Text(t("Not connected."), Modifier.padding(horizontal = 12.dp).testTag("draft-offline"), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                if (error.isNotEmpty()) Text(error, Modifier.padding(horizontal = 12.dp).testTag("draft-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodyMedium)
                // With the keyboard up over the search for a project, the results get the room the message box would take.
                val choosing = asksProject && !where.known && where.searching && WindowInsets.isImeVisible
                if (!choosing) FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    AssistChip(onClick = { options = true }, label = { Text(if (launch == null) t("Launch options") else t("Launch options ({count})", "count" to launch!!.size)) }, modifier = Modifier.testTag("launch-open"), leadingIcon = { Icon(Lucide.SlidersHorizontal, null, Modifier.size(16.dp)) })
                    LanguageChip(own = language, inherited = (if (spec.role == DraftRole.Worker) state.runs[spec.runId]?.language.orEmpty() else "").ifEmpty { dictationDefault(state.settings) }, enabled = !busy, onPick = { language = it })
                    if (spec.role == DraftRole.Worker && hosts.isNotEmpty()) HostChip(host, hosts.map { it.name to it.unreachable }, !busy) { host = it }
                }
                if (!choosing) ComposerBox {
                    Row {
                    MarkdownField(
                        text, Modifier.weight(1f).padding(start = 4.dp, end = 4.dp, top = 6.dp), tag = "draft-text", enabled = !busy, accent = tone.color, framed = false, formatting = false, minLines = 3,
                        placeholder = if (spec.role == DraftRole.Agent) t("Message {cli}", "cli" to cliName(shownKind)) else if (spec.role == DraftRole.Lead) if (spec.newProject) t("Describe the project") else t("What should the lead do?") else t("What should it do?"),
                    )
                    VoiceButton(runtime, draft = { text.text.toString() }, enabled = connected && !busy, runId = if (spec.role == DraftRole.Worker) spec.runId else "", language = language, onText = { t -> text.edit { if (length > 0 && !asCharSequence().last().isWhitespace()) append(" "); append(t) } }, onError = { error = it })
                    }
                    Row(Modifier.fillMaxWidth().padding(start = 10.dp, end = 4.dp, bottom = 3.dp), verticalAlignment = Alignment.CenterVertically) {
                        Row(Modifier.weight(1f), verticalAlignment = Alignment.CenterVertically) {
                            val shown = model.ifEmpty { if (kind.isEmpty() && routedModel.isNotEmpty()) routedModel else auto?.model.orEmpty() }
                            val level = effort.ifEmpty { if (kind.isEmpty() && routedModel.isNotEmpty()) routedEffort else if (model.isEmpty()) auto?.effort.orEmpty() else "" }
                            val who = accountName(state.accounts, shownKind, account)
                            val name = if (shownKind.isEmpty()) t("No CLI") else if (shown.isEmpty()) cliName(shownKind) else choiceLabel(shown)
                            ComposerChoice(t("Model"), if (who.isEmpty()) name else "$name, $who", { picking = true }, Modifier.weight(1f, fill = false).testTag("draft-model"), !busy) { VendorIcon(shownKind, shown, size = 15.dp) }
                            // The levels the model takes; empty is the model's own.
                            var levels by remember { mutableStateOf(false) }
                            Box {
                                ComposerChoice(t("Effort"), if (level.isEmpty()) t("Default") else effortLabel(level), { levels = true }, Modifier.testTag("draft-effort"), !busy) { ChoiceIcon(Lucide.Brain) }
                                Menu(levels, { levels = false }) {
                                    CheckItem(t("Default"), effort.isEmpty(), "effort-default") { levels = false; effort = "" }
                                    effortsOf(clis?.firstOrNull { it.kind == shownKind }, shown).forEach { e -> CheckItem(effortLabel(e), effort == e, "effort-$e") { levels = false; effort = e } }
                                }
                            }
                            if (spec.role == DraftRole.Lead) RunModeChoice(runtime, spec.repo, mode, pace, !busy, { mode = it }) { pace = it }
                        }
                        Button(::send, Modifier.heightIn(min = 48.dp).testTag("draft-send"), enabled = text.text.isNotBlank() && connected && !busy && !blocked && shownKind.isNotEmpty() && shownKind !in unavailable && (!asksProject || where.ready), shape = RoundedCornerShape(16.dp), colors = ButtonDefaults.buttonColors(containerColor = rail.drawn, contentColor = MaterialTheme.colorScheme.background)) { Text(t("Start")) }
                    }
                }
            }
        }
    }
    if (picking) ModelSheet(
        title = t("Model"), note = "", clis = clis, kind = shownKind, model = model, effort = effort, automatic = true,
        accounts = state.accounts, account = account, onFix = fixCliOn(runtime),
        enabled = true, error = "", offline = false,
        // A model of another CLI changes the CLI too, and what belonged to the old one (its account, its launch options) goes; the effort stays where the new model takes it.
        onModel = { k, m -> effort = keptEffort(clis?.firstOrNull { it.kind == k }, m, effort); if (k != kind) { kind = k; account = ""; launch = null }; model = m; picking = false },
        onEffort = { e -> effort = e; picking = false },
        onAccount = { a -> account = a; picking = false },
        onDismiss = { picking = false },
    )
    if (options) LaunchOptionsSheet(
        shownKind, shownLaunch, onDismiss = { options = false }, base = if (spec.repo.isNotEmpty() && !general && spec.group.isEmpty()) base else null, canRemember = spec.repo.isNotEmpty() && spec.group.isEmpty(),
        plain = if (canChat) plain else null, general = general,
        onApply = { c ->
            // Arguments left as they were stay the project's or the host's own.
            if (launch != null || c.args != shownLaunch) launch = c.args
            plain = c.plain
            base = c.base
            if (c.remember) {
                try { runtime.setSetting("launch.projects", withProjectLaunch(project, spec.repo, shownKind, c.args).toValue()); null } catch (e: CancellationException) { throw e } catch (e: Exception) { say(e) }
            } else null
        },
    )
}

/** Where a worker runs: this host or one paired to it. A host that is unreachable stays listed, disabled. */
@Composable
private fun HostChip(own: String, hosts: List<Pair<String, Boolean>>, enabled: Boolean, onPick: (String) -> Unit) {
    var open by remember { mutableStateOf(false) }
    Box {
        AssistChip(onClick = { open = true }, enabled = enabled, label = { Text(own.ifEmpty { t("This host") }) }, leadingIcon = { Icon(Lucide.Server, null, Modifier.size(16.dp)) }, modifier = Modifier.testTag("draft-host"))
        Menu(open, { open = false }) {
            CheckItem(t("This host"), own.isEmpty(), "draft-host-local") { open = false; onPick("") }
            hosts.forEach { (name, unreachable) -> CheckItem(if (unreachable) t("{host} (unreachable)", "host" to name) else name, own == name, "draft-host-$name", enabled = !unreachable) { open = false; onPick(name) } }
        }
    }
}

/** The new run's mode and pace: what the project or the host gives it, until one is picked. */
@Composable
private fun RunModeChoice(runtime: HostRuntime, repo: String, mode: String, pace: String, enabled: Boolean, onMode: (String) -> Unit, onPace: (String) -> Unit) {
    var follows by remember { mutableStateOf<SetModeResponse?>(null) }
    var open by remember { mutableStateOf(false) }
    LaunchedEffect(runtime, repo) {
        try { follows = if (repo.isEmpty()) null else runtime.awaitApi().setMode(repo = repo) } catch (e: CancellationException) { throw e } catch (e: Exception) { runtime.log("couldn't read the mode: ${say(e)}") }
    }
    val settings by runtime.state.collectAsStateWithLifecycleCompat()
    fun host(key: String) = (settings.settings[key]?.value?.toJson() as? kotlinx.serialization.json.JsonPrimitive)?.content.orEmpty()
    val m = modeOf(mode.ifEmpty { follows?.mode ?: host("mode") }) ?: Mode.Balanced
    val p = paceOf(pace.ifEmpty { follows?.pace ?: host("pace") }) ?: Pace.Normal
    Box {
        ComposerChoice(t("Mode"), tr(m.label), { open = true }, Modifier.testTag("draft-mode"), enabled) { ChoiceIcon(paceIcon(p)) }
        Menu(open, { open = false }) {
            MenuTitle(t("Mode"))
            Mode.entries.forEach { x -> CheckItem(tr(x.label), x == m, "draft-mode-${x.id}") { open = false; onMode(x.id) } }
            HorizontalDivider()
            MenuTitle(t("Pace"))
            Pace.entries.forEach { x -> CheckItem(tr(x.label), x == p, "draft-pace-${x.id}", paceIcon(x)) { open = false; onPace(x.id) } }
        }
    }
}

/** The project being made ready: how far it is, and the way out. */
@Composable
private fun MakingProject(s: ProjectStart, onEdit: () -> Unit, onCancel: () -> Unit) {
    val waiting = s.state == ProjectStartState.PROJECT_START_STATE_WAITING
    val lead = s.lead.role == dev.agentmesh.gen.agentmesh.v1.AgentRole.AGENT_ROLE_ROOT && !s.lead.plain
    val shape = RoundedCornerShape(18.dp)
    Column(Modifier.fillMaxWidth().background(rail.field, shape).padding(start = 18.dp, end = 10.dp, top = 16.dp, bottom = 6.dp).testTag("project-making")) {
        val title = if (!waiting) s.place.name else if (lead) t("Waiting to start the lead in {name}", "name" to s.place.name) else t("Waiting to start an agent in {name}", "name" to s.place.name)
        Text(title, style = MaterialTheme.typography.titleMedium, maxLines = 2, overflow = TextOverflow.Ellipsis)
        Text(startWords(s), Modifier.padding(top = 2.dp), style = MaterialTheme.typography.bodyMedium)
        if (waiting) {
            Text(if (lead) t("The lead starts by itself once there is room.") else t("The agent starts by itself once there is room."), style = MaterialTheme.typography.bodyMedium)
            val numbers = waitWords(s.wait).second
            if (numbers.isNotEmpty()) Text(numbers, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            val said = s.lead.task.ifEmpty { s.lead.prompt }
            if (said.isNotEmpty()) Text(said, Modifier.padding(top = 8.dp), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 3, overflow = TextOverflow.Ellipsis)
        } else if (s.detail.isNotEmpty()) Text(s.detail, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        val bar = Modifier.fillMaxWidth().padding(top = 14.dp, end = 8.dp)
        if (s.percent > 0) LinearProgressIndicator({ s.percent / 100f }, bar) else LinearProgressIndicator(bar)
        Row(Modifier.align(Alignment.End)) {
            if (waiting) TextButton(onEdit, Modifier.testTag("project-edit")) { Text(t("Edit")) }
            TextButton(onCancel, Modifier.testTag("project-cancel")) { Text(t("Cancel")) }
        }
    }
}
