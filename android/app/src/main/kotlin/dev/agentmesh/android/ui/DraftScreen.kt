package dev.agentmesh.android.ui

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.input.rememberTextFieldState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.automirrored.filled.Send
import androidx.compose.material3.AssistChip
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.DraftChoice
import dev.agentmesh.android.derive.DraftRole
import dev.agentmesh.android.derive.DraftSpec
import dev.agentmesh.android.derive.EFFORTS
import dev.agentmesh.android.derive.cliKinds
import dev.agentmesh.android.derive.cliName
import dev.agentmesh.android.derive.defaultTier
import dev.agentmesh.android.derive.hostClis
import dev.agentmesh.android.derive.label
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
 * form. Nothing is created on the host until the first message is sent (`HostRuntime.startDraft`); the CLI, tier, model, effort
 * and launch options are chosen under the field. The host's refusal (the agent cap, the quota reserve, a repo that isn't one)
 * shows under the field and keeps the draft. A device that may not act has no such screen: the drawer doesn't offer it.
 */
@OptIn(ExperimentalMaterial3Api::class, ExperimentalLayoutApi::class)
@Composable
fun DraftScreen(runtime: HostRuntime, spec: DraftSpec, onBack: () -> Unit, onStarted: (agentId: String, promptProblem: String?) -> Unit) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val text = rememberTextFieldState()
    val kinds = remember(state.settings.keys, state.daemon) { cliKinds(state.settings.keys, hostClis(state.daemon)) }
    var kind by remember { mutableStateOf(spec.kind.ifEmpty { kinds.firstOrNull() ?: "claude" }) }
    val tiers = remember(state.settings.keys, kind) { tiersOf(state.settings.keys, kind) }
    var chosenTier by remember { mutableStateOf<String?>(null) }
    // A worker always runs on a tier or a named model; a lead or a plain agent may take the CLI's own default.
    val tier = chosenTier ?: defaultTier(if (spec.role == DraftRole.Worker) AgentRole.AGENT_ROLE_WORKER else AgentRole.AGENT_ROLE_ROOT, tiers)
    var model by remember { mutableStateOf("") }
    var effort by remember { mutableStateOf("") }
    var base by remember { mutableStateOf("") }
    var launch by remember { mutableStateOf<List<String>?>(null) }
    var options by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf("") }
    var busy by remember { mutableStateOf(false) }
    val scope = rememberCoroutineScope()
    val connected = state.conn is ConnState.Ready
    val project = state.settings["launch.projects"]?.takeIf { it.isSet }?.value?.toJson()
    // What the options show first: what this draft chose, else what the project keeps for this CLI.
    val shownLaunch = launch ?: projectLaunch(project, spec.repo, kind).orEmpty()

    // The one send path: the button and any key reach it.
    fun send() {
        val msg = text.text.toString()
        if (busy || msg.isBlank()) return
        busy = true
        error = ""
        scope.launch {
            try {
                val c = DraftChoice(kind, if (model.isBlank()) tier else "", model.trim(), effort, base.trim(), launch)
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
                if (spec.role != DraftRole.Agent) {
                    Text("CLI", style = MaterialTheme.typography.labelMedium)
                    FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        kinds.forEach { k -> FilterChip(selected = kind == k, onClick = { kind = k; chosenTier = null; launch = null }, label = { Text(cliName(k)) }, modifier = Modifier.testTag("kind-$k")) }
                    }
                }
                Text("Tier (a model and effort from the host's settings)", style = MaterialTheme.typography.labelMedium)
                FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    if (spec.role != DraftRole.Worker) FilterChip(selected = tier.isEmpty() && model.isBlank(), onClick = { chosenTier = ""; model = "" }, label = { Text("The CLI's default") }, modifier = Modifier.testTag("tier-default"))
                    tiers.forEach { t -> FilterChip(selected = model.isBlank() && tier == t, onClick = { chosenTier = t; model = "" }, label = { Text(t) }, modifier = Modifier.testTag("tier-$t")) }
                }
                OutlinedTextField(model, { model = it }, Modifier.fillMaxWidth().testTag("model"), label = { Text("Or a model by name (optional)") }, singleLine = true)
                Text("Effort", style = MaterialTheme.typography.labelMedium)
                FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    FilterChip(selected = effort.isEmpty(), onClick = { effort = "" }, label = { Text("Default") }, modifier = Modifier.testTag("effort-default"))
                    EFFORTS.forEach { e -> FilterChip(selected = effort == e, onClick = { effort = e }, label = { Text(e) }, modifier = Modifier.testTag("effort-$e")) }
                }
                AssistChip(onClick = { options = true }, label = { Text(if (launch == null) "Launch options" else "Launch options (${launch!!.size})") }, modifier = Modifier.testTag("launch-open"))
            }
            if (!connected) Text("Not connected to the host: reconnect to start.", Modifier.testTag("draft-offline"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            if (error.isNotEmpty()) Text(error, Modifier.testTag("draft-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            MarkdownField(
                text, Modifier.fillMaxWidth().padding(bottom = 8.dp), tag = "draft-text", enabled = !busy,
                placeholder = if (spec.role == DraftRole.Agent) "Message ${cliName(kind)}" else "What should it do?", minLines = 2,
                trailing = { IconButton(onClick = ::send, enabled = connected && !busy && text.text.isNotBlank(), modifier = Modifier.testTag("draft-send")) { Icon(Icons.AutoMirrored.Filled.Send, "Send") } },
            )
        }
    }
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
