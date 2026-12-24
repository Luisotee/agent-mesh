package dev.agentmesh.android.ui

import dev.agentmesh.android.ui.chat.VoiceButton
import dev.agentmesh.android.ui.chat.SendButton
import dev.agentmesh.android.ui.chat.ComposerChoice
import dev.agentmesh.android.ui.chat.ComposerBox
import dev.agentmesh.android.ui.chat.ChoiceIcon
import dev.agentmesh.android.ui.chat.CheckItem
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
import androidx.compose.material3.DropdownMenu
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
import dev.agentmesh.android.derive.label
import dev.agentmesh.android.derive.projectLaunch
import dev.agentmesh.android.derive.withProjectLaunch
import dev.agentmesh.android.net.toJson
import dev.agentmesh.android.net.toValue
import dev.agentmesh.android.store.ConnState
import dev.agentmesh.android.ui.chat.MarkdownField
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch

/**
 * A chat that is not started yet (the desktop's draft tab): "New lead", "New agent" and a run's "Add an agent" open it, with no
 * form. Nothing is created on the host until the first message is sent (`HostRuntime.startDraft`); the CLI, model, effort
 * and launch options are chosen under the field. The host's refusal (the agent cap, the quota reserve, a repo that isn't one)
 * shows under the field and keeps the draft. A device that may not act has no such screen: the home screen doesn't offer it.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun DraftScreen(runtime: HostRuntime, asked: DraftSpec, onBack: () -> Unit, tone: Tone = toneOf(0), beside: Boolean = false, onStarted: (agentId: String, promptProblem: String?) -> Unit) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    // Opened from no project, it asks for one: the host starts nothing without.
    val asksProject = asked.role != DraftRole.Worker && asked.repo.isEmpty() && asked.group.isEmpty()
    var repo by rememberSaveable { mutableStateOf(asked.repo) }
    val spec = asked.copy(repo = repo)
    val text = rememberTextFieldState()
    val choices = remember(state.settings.keys, state.daemon) { cliChoices(state.settings.keys, state.daemon) }
    val kinds = choices.map { it.kind }
    val unavailable = remember(choices) { choices.mapNotNull { c -> cliUnavailable(c)?.let { c.kind to it } }.toMap() }
    val firstUsable = firstUsableCli(choices)
    var kind by remember {
        // The spec's CLI when it can start here, else the first that can; none when none can (send stays off).
        mutableStateOf(spec.kind.takeIf { it.isNotEmpty() && it !in unavailable } ?: firstUsable.orEmpty())
    }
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
    val clis = rememberModelChoices(runtime, role = when (spec.role) { DraftRole.Lead -> "lead"; DraftRole.Worker -> "worker"; DraftRole.Agent -> "agent" }, repo = spec.repo)
    val auto = clis?.firstOrNull { it.kind == kind }?.default
    var error by remember { mutableStateOf("") }
    var busy by remember { mutableStateOf(false) }
    val scope = rememberCoroutineScope()
    val connected = state.conn is ConnState.Ready
    // The hosts paired to this one, a worker's "runs on" choices (empty: this host alone), and the one picked.
    var hosts by remember { mutableStateOf<List<dev.agentmesh.gen.agentmesh.v1.Host>>(emptyList()) }
    var host by remember { mutableStateOf("") }
    LaunchedEffect(spec.role, connected) {
        if (spec.role == DraftRole.Worker && connected) hosts = runtime.listHosts().filter { it.name.isNotEmpty() }
    }
    val project = state.settings["launch.projects"]?.takeIf { it.isSet }?.value?.toJson()
    // What the options show first: what this draft chose, else what the project keeps for this CLI.
    val shownLaunch = launch ?: projectLaunch(project, spec.repo, kind).orEmpty()

    // The one send path: the button and any key reach it.
    fun send() {
        val msg = text.text.toString()
        if (busy || msg.isBlank() || asksProject && repo.isEmpty()) return
        if (kind.isEmpty() || kind in unavailable) {
            error = unavailable[kind]?.let { "${cliName(kind)} cannot start here: it is $it. Pick another CLI in the model sheet." }
                ?: "No agent CLI can start on this host yet: install one (Claude Code, agy, OpenCode, Copilot, Codex or Grok Build) and log in to it, then send again."
            return
        }
        busy = true
        error = ""
        scope.launch {
            try {
                // With no model named, a worker starts on the tier the host's automatic pick uses (it has no default model);
                // a lead or a plain agent takes its chain's or the CLI's own.
                val tier = if (spec.role == DraftRole.Worker && model.isBlank()) (clis ?: runtime.awaitApi().listModelChoices(role = "worker", repo = spec.repo).clisList).firstOrNull { it.kind == kind }?.default?.tier.orEmpty() else ""
                val c = DraftChoice(kind, tier, model.trim(), effort, base.trim(), launch, language, host, account)
                val started = runtime.startDraft(spec, msg, c)
                onStarted(started.agent.id, started.promptError?.let { "The agent started, but its first message was not sent: $it" })
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                error = say(e)
            } finally {
                busy = false
            }
        }
    }

    val where = listOf(spec.group.ifEmpty { dev.agentmesh.android.derive.repoName(spec.repo) }.ifEmpty { if (spec.role == DraftRole.Worker) state.runs[spec.runId]?.title.orEmpty() else "" }, runtime.host?.name.orEmpty()).filter { it.isNotEmpty() }.joinToString(" on ")
    CompositionLocalProvider(LocalTone provides tone) {
        SheetFrame(tone.tint, head = {
            HeadRow(beside, onBack) {
                Box(Modifier.size(44.dp).background(if (spec.role == DraftRole.Lead) tone.color else rail.agent, CircleShape), contentAlignment = Alignment.Center) {
                    Icon(when (spec.role) { DraftRole.Lead -> Lucide.Crown; DraftRole.Worker -> Lucide.Hammer; DraftRole.Agent -> Lucide.Terminal }, null, Modifier.size(20.dp), tint = if (spec.role == DraftRole.Lead) rail.ink else tone.color)
                }
                Column(Modifier.padding(start = 14.dp).weight(1f)) {
                    Text(spec.label(), Modifier.testTag("draft-title"), style = MaterialTheme.typography.titleMedium, maxLines = 2, overflow = TextOverflow.Ellipsis)
                    if (where.isNotEmpty()) Text(where, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                }
            }
        }) {
            Column(Modifier.widthIn(max = ReadingWidth).fillMaxSize().imePadding().padding(horizontal = 12.dp).padding(bottom = 10.dp).testTag("draft"), verticalArrangement = Arrangement.spacedBy(8.dp, Alignment.Bottom)) {
                if (!connected) Text("Not connected.", Modifier.padding(horizontal = 12.dp).testTag("draft-offline"), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                if (error.isNotEmpty()) Text(error, Modifier.padding(horizontal = 12.dp).testTag("draft-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodyMedium)
                FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    if (asksProject) ProjectField(runtime, repo, !busy) { repo = it; launch = null }
                    AssistChip(onClick = { options = true }, label = { Text(if (launch == null) "Launch options" else "Launch options (${launch!!.size})") }, modifier = Modifier.testTag("launch-open"), leadingIcon = { Icon(Lucide.SlidersHorizontal, null, Modifier.size(16.dp)) })
                    LanguageChip(own = language, inherited = (if (spec.role == DraftRole.Worker) state.runs[spec.runId]?.language.orEmpty() else "").ifEmpty { dictationDefault(state.settings) }, enabled = !busy, onPick = { language = it })
                    if (spec.role == DraftRole.Worker && hosts.isNotEmpty()) HostChip(host, hosts.map { it.name to it.unreachable }, !busy) { host = it }
                }
                ComposerBox {
                    MarkdownField(
                        text, Modifier.padding(start = 4.dp, end = 4.dp, top = 6.dp), tag = "draft-text", enabled = !busy, accent = tone.color, framed = false, formatting = false, minLines = 3,
                        placeholder = if (spec.role == DraftRole.Agent) "Message ${cliName(kind)}" else "What should it do?",
                    )
                    Row(Modifier.fillMaxWidth().padding(start = 10.dp, end = 4.dp, bottom = 3.dp), verticalAlignment = Alignment.CenterVertically) {
                        Row(Modifier.weight(1f), verticalAlignment = Alignment.CenterVertically) {
                            val shown = model.ifEmpty { auto?.model.orEmpty() }
                            val level = effort.ifEmpty { if (model.isEmpty()) auto?.effort.orEmpty() else "" }
                            val who = accountName(state.accounts, kind, account)
                            val name = if (kind.isEmpty()) "No CLI" else if (shown.isEmpty()) cliName(kind) else choiceLabel(shown)
                            ComposerChoice("Model", if (who.isEmpty()) name else "$name, $who", { picking = true }, Modifier.weight(1f, fill = false).testTag("draft-model"), !busy) { VendorIcon(kind, shown, size = 15.dp) }
                            // The levels the model takes; empty is the model's own.
                            var levels by remember { mutableStateOf(false) }
                            Box {
                                ComposerChoice("Effort", if (level.isEmpty()) "Default" else effortLabel(level), { levels = true }, Modifier.testTag("draft-effort"), !busy) { ChoiceIcon(Lucide.Brain) }
                                DropdownMenu(levels, { levels = false }) {
                                    CheckItem("Default", effort.isEmpty(), "effort-default") { levels = false; effort = "" }
                                    effortsOf(clis?.firstOrNull { it.kind == kind }, model).forEach { e -> CheckItem(effortLabel(e), effort == e, "effort-$e") { levels = false; effort = e } }
                                }
                            }
                        }
                        VoiceButton(runtime, enabled = connected && !busy, runId = if (spec.role == DraftRole.Worker) spec.runId else "", language = language, onText = { t -> text.edit { if (length > 0 && !asCharSequence().last().isWhitespace()) append(" "); append(t) } }, onError = { error = it })
                        SendButton(false, "Send", ::send, text.text.isNotBlank() && connected && !busy && kind.isNotEmpty() && kind !in unavailable && (!asksProject || repo.isNotEmpty()), "draft-send")
                    }
                }
            }
        }
    }
    if (picking) ModelSheet(
        title = "Model", note = "", clis = clis, only = if (spec.role == DraftRole.Agent) kind else null, kind = kind, model = model, effort = effort, automatic = true,
        accounts = state.accounts, account = account,
        enabled = true, error = "", offline = false,
        // A model of another CLI changes the CLI too, and what belonged to the old one (its effort, its account, its launch options) goes.
        onModel = { k, m -> if (k != kind) { kind = k; effort = ""; account = ""; launch = null }; model = m; picking = false },
        onEffort = { e -> effort = e; picking = false },
        onAccount = { a -> account = a; picking = false },
        onDismiss = { picking = false },
    )
    if (options) LaunchOptionsSheet(
        kind, shownLaunch, onDismiss = { options = false }, base = if (spec.repo.isNotEmpty() && spec.group.isEmpty()) base else null, canRemember = spec.repo.isNotEmpty() && spec.group.isEmpty(),
        onApply = { c ->
            launch = c.args
            base = c.base
            if (c.remember) {
                try { runtime.setSetting("launch.projects", withProjectLaunch(project, spec.repo, kind, c.args).toValue()); null } catch (e: CancellationException) { throw e } catch (e: Exception) { say(e) }
            } else null
        },
    )
}

/** Where a worker runs: this host or one paired to it. A host that is unreachable stays listed, disabled. */
@Composable
private fun HostChip(own: String, hosts: List<Pair<String, Boolean>>, enabled: Boolean, onPick: (String) -> Unit) {
    var open by remember { mutableStateOf(false) }
    Box {
        AssistChip(onClick = { open = true }, enabled = enabled, label = { Text(own.ifEmpty { "This host" }) }, leadingIcon = { Icon(Lucide.Server, null, Modifier.size(16.dp)) }, modifier = Modifier.testTag("draft-host"))
        DropdownMenu(open, { open = false }) {
            CheckItem("This host", own.isEmpty(), "draft-host-local") { open = false; onPick("") }
            hosts.forEach { (name, unreachable) -> CheckItem(if (unreachable) "$name (unreachable)" else name, own == name, "draft-host-$name", enabled = !unreachable) { open = false; onPick(name) } }
        }
    }
}
