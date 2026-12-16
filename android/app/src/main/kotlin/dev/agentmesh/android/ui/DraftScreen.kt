package dev.agentmesh.android.ui

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.input.rememberTextFieldState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.automirrored.filled.Send
import androidx.compose.material3.AssistChip
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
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
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.DraftChoice
import dev.agentmesh.android.derive.DraftRole
import dev.agentmesh.android.derive.DraftSpec
import dev.agentmesh.android.derive.accountName
import dev.agentmesh.android.derive.cliChoices
import dev.agentmesh.android.derive.LOCAL_KINDS
import dev.agentmesh.android.derive.hostLocalEngines
import dev.agentmesh.android.derive.localChoice
import dev.agentmesh.android.derive.localKindFor
import dev.agentmesh.android.derive.cliUnavailable
import dev.agentmesh.android.derive.dictationDefault
import dev.agentmesh.android.ui.chat.LanguageChip
import dev.agentmesh.android.derive.cliName
import dev.agentmesh.android.derive.defaultTier
import dev.agentmesh.android.derive.familiesOf
import dev.agentmesh.android.derive.modelChoices
import dev.agentmesh.android.derive.firstUsableCli
import dev.agentmesh.android.derive.label
import dev.agentmesh.android.derive.leadDefault
import dev.agentmesh.android.derive.projectLaunch
import dev.agentmesh.android.derive.tiersOf
import dev.agentmesh.android.derive.withProjectLaunch
import dev.agentmesh.android.net.toJson
import dev.agentmesh.android.net.toValue
import dev.agentmesh.android.store.ConnState
import dev.agentmesh.android.ui.chat.MarkdownField
import dev.agentmesh.gen.agentmesh.v1.AgentRole
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch

/**
 * A chat that is not started yet (the desktop's draft tab): "New lead", "New agent" and a run's "Add an agent" open it, with no
 * form. Nothing is created on the host until the first message is sent (`HostRuntime.startDraft`); the CLI, model, effort
 * and launch options are chosen under the field. The host's refusal (the agent cap, the quota reserve, a repo that isn't one)
 * shows under the field and keeps the draft. A device that may not act has no such screen: the drawer doesn't offer it.
 */
@OptIn(ExperimentalMaterial3Api::class, ExperimentalLayoutApi::class)
@Composable
fun DraftScreen(runtime: HostRuntime, spec: DraftSpec, onBack: () -> Unit, onStarted: (agentId: String, promptProblem: String?) -> Unit) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val text = rememberTextFieldState()
    val choices = remember(state.settings.keys, state.daemon) { cliChoices(state.settings.keys, state.daemon) }
    val kinds = choices.map { it.kind }
    val unavailable = remember(choices) { choices.mapNotNull { c -> cliUnavailable(c)?.let { c.kind to it } }.toMap() }
    val firstUsable = firstUsableCli(choices)
    var kind by remember {
        // The spec's CLI when it can start here, else the first that can; none when none can (send stays off).
        mutableStateOf(spec.kind.takeIf { it.isNotEmpty() && it !in unavailable } ?: firstUsable.orEmpty())
    }
    val tiers = remember(state.settings.keys, kind) { tiersOf(state.settings.keys, kind) }
    // With no model named, a worker runs on the host's default tier (it has no default model); a lead or a plain agent takes the CLI's own.
    val tier = defaultTier(if (spec.role == DraftRole.Worker) AgentRole.AGENT_ROLE_WORKER else AgentRole.AGENT_ROLE_ROOT, tiers)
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
    val listed = if (picking || spec.role == DraftRole.Lead) rememberModelsRead(runtime) else null
    // A lead with nothing named runs on its `leads.chain` pick for the CLI, which the host reports; a plain
    // agent runs on the CLI's own model, which no one can name, and a worker names a tier or a model.
    val defaultOf: (String) -> Pair<String, String> = { k -> if (spec.role == DraftRole.Lead) leadDefault(listed, k) else "" to "" }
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
        if (busy || msg.isBlank()) return
        if (kind.isEmpty() || kind in unavailable) {
            error = unavailable[kind]?.let { "${cliName(kind)} cannot start here: it is $it. Pick another CLI in the model sheet." }
                ?: "No agent CLI can start on this host yet: install one (Claude Code, agy, OpenCode, Copilot, Codex or Cursor) and log in to it, then send again."
            return
        }
        busy = true
        error = ""
        scope.launch {
            try {
                val c = DraftChoice(kind, if (model.isBlank()) tier else "", model.trim(), effort, base.trim(), launch, language, host, account)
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

    Scaffold(topBar = { TopAppBar(title = { Text(spec.label(), Modifier.testTag("draft-title")) }, navigationIcon = { IconButton(onClick = onBack) { Icon(Icons.AutoMirrored.Filled.ArrowBack, "Back") } }) }) { pad ->
        Column(Modifier.inScaffoldWithKeyboard(pad).fillMaxSize().padding(horizontal = 16.dp).testTag("draft"), verticalArrangement = Arrangement.spacedBy(10.dp)) {
            Column(Modifier.weight(1f).verticalScroll(rememberScrollState()), verticalArrangement = Arrangement.spacedBy(10.dp)) {
                Text(
                    when (spec.role) {
                        DraftRole.Worker -> "The agent joins the run with this as its task."
                        DraftRole.Agent -> "Your own conversation with ${cliName(kind)}, in a worktree of its own. Nothing starts until you send."
                        DraftRole.Lead -> "The lead plans and hands work to agents. Nothing starts until you send."
                    } + if (spec.group.isNotEmpty()) " It works at the super project ${spec.group}." else if (spec.repo.isNotEmpty()) " In ${dev.agentmesh.android.derive.repoName(spec.repo)}." else "",
                    style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                // The CLI, model and effort are one chip that opens the two-page sheet; a plain agent's CLI is fixed.
                FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    DraftModelChip(kind, model, effort, accountName(state.accounts, kind, account), defaultModel = defaultOf(kind).first, defaultEffort = defaultOf(kind).second) { picking = true }
                    AssistChip(onClick = { options = true }, label = { Text(if (launch == null) "Launch options" else "Launch options (${launch!!.size})") }, modifier = Modifier.testTag("launch-open"))
                    LanguageChip(own = language, inherited = (if (spec.role == DraftRole.Worker) state.runs[spec.runId]?.language.orEmpty() else "").ifEmpty { dictationDefault(state.settings) }, enabled = !busy, onPick = { language = it })
                    if (spec.role == DraftRole.Worker && hosts.isNotEmpty()) HostChip(host, hosts.map { it.name to it.unreachable }, !busy) { host = it }
                }
            }
            if (!connected) Text("Not connected to the host: reconnect to start.", Modifier.testTag("draft-offline"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            if (error.isNotEmpty()) Text(error, Modifier.testTag("draft-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            MarkdownField(
                text, Modifier.fillMaxWidth().padding(bottom = 8.dp), tag = "draft-text", enabled = !busy,
                placeholder = if (spec.role == DraftRole.Agent) "Message ${cliName(kind)}" else "What should it do?", minLines = 2,
                trailing = {
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        // Send shows once there is text, with the mic always after it: typing moves nothing.
                        if (text.text.isNotBlank()) IconButton(onClick = ::send, enabled = connected && !busy && kind.isNotEmpty() && kind !in unavailable, modifier = Modifier.testTag("draft-send")) { Icon(Icons.AutoMirrored.Filled.Send, "Send") }
                        dev.agentmesh.android.ui.chat.VoiceButton(runtime, enabled = connected && !busy, runId = if (spec.role == DraftRole.Worker) spec.runId else "", language = language, onText = { t -> text.edit { if (length > 0 && !asCharSequence().last().isWhitespace()) append(" "); append(t) } }, onError = { error = it })
                    }
                },
            )
        }
    }
    if (picking) ModelSheet(
        title = "Model", note = "", kinds = if (spec.role == DraftRole.Agent) listOf(kind) else kinds, kind = kind, model = model, effort = effort, draft = true,
        accounts = state.accounts, account = account,
        modelsOf = { k -> modelChoices(state.settings, k, listed?.let { familiesOf(it, k) }.orEmpty()) },
        enabled = true, error = "", offline = false, unavailable = unavailable, defaultOf = defaultOf,
        // The host's local engines: on any CLI for a lead (a pick moves the draft to one that runs them), on its own for an agent that can.
        local = localChoice(hostLocalEngines(state.daemon))?.takeIf { spec.role != DraftRole.Agent || kind in LOCAL_KINDS },
        localKind = localKindFor(kind, kinds, unavailable),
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
    Surface(
        shape = RoundedCornerShape(16.dp), color = MaterialTheme.colorScheme.surfaceContainerHigh,
        modifier = Modifier.then(if (enabled) Modifier.clickable { open = true } else Modifier).testTag("draft-host")
            .semantics { contentDescription = "Runs on: ${own.ifEmpty { "this host" }}. Tap to change." },
    ) {
        Row(Modifier.padding(horizontal = 10.dp, vertical = 6.dp)) {
            Text(own.ifEmpty { "This host" }, style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurface)
        }
        DropdownMenu(open, { open = false }) {
            DropdownMenuItem(text = { Text("This host" + if (own.isEmpty()) "  ✓" else "") }, onClick = { open = false; onPick("") }, modifier = Modifier.testTag("draft-host-local"))
            hosts.forEach { (name, unreachable) ->
                DropdownMenuItem(
                    text = { Text(name + (if (unreachable) " (unreachable)" else "") + (if (own == name) "  ✓" else "")) },
                    enabled = !unreachable,
                    onClick = { open = false; onPick(name) },
                    modifier = Modifier.testTag("draft-host-$name"),
                )
            }
        }
    }
}
