package dev.agentmesh.android.ui

import androidx.compose.animation.AnimatedContent
import androidx.compose.animation.EnterTransition
import androidx.compose.animation.ExitTransition
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.slideInHorizontally
import androidx.compose.animation.slideOutHorizontally
import androidx.compose.animation.togetherWith
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.automirrored.filled.KeyboardArrowRight
import androidx.compose.material.icons.filled.ArrowDropDown
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import dev.agentmesh.android.derive.cliChoices
import dev.agentmesh.android.derive.cliName
import dev.agentmesh.android.derive.cliUnavailable
import dev.agentmesh.gen.agentmesh.v1.CheckModelsResponse
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Button
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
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
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.EFFORTS
import dev.agentmesh.android.derive.accountsOf
import dev.agentmesh.android.derive.currentModel
import dev.agentmesh.android.derive.familiesOf
import dev.agentmesh.android.derive.Vendor
import dev.agentmesh.android.derive.modelChoices
import dev.agentmesh.android.derive.modelLabel
import dev.agentmesh.android.derive.modelLine
import dev.agentmesh.android.derive.pendingText
import dev.agentmesh.android.derive.providersOf
import dev.agentmesh.android.derive.vendorOfKind
import dev.agentmesh.android.derive.vendorOfModel
import dev.agentmesh.android.derive.isLead
import dev.agentmesh.android.derive.LocalChoice
import dev.agentmesh.android.derive.hostLocalEngines
import dev.agentmesh.android.derive.isLocalModel
import dev.agentmesh.android.derive.localChoice
import dev.agentmesh.android.derive.localEntry
import dev.agentmesh.gen.agentmesh.v1.Account
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentState
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch

/**
 * The CLI, model and effort an agent runs on, as a chip by the composer: its vendor's mark and what it runs on, or what a
 * reopen under way will run on. [account] is the added account's name, drawn after the effort; the implicit default stays
 * silent, so a single-account host looks as it did. For a device that may act, a tap opens the choices, and every one is a
 * single `SwitchAgent` (the host reopens the same conversation): a tier, a model the host lists for the CLI, or an effort. A
 * run's lead may also move to another CLI, which hands the run to a new lead there ([onOpenAgent] opens it).
 */
@Composable
fun ModelChip(runtime: HostRuntime, agent: Agent, canChange: Boolean, account: String = "", modifier: Modifier = Modifier, onOpenAgent: (String) -> Unit = {}) {
    var open by rememberSaveable(agent.id) { mutableStateOf(false) }
    val pending = pendingText(agent)
    // The label, short ("Opus 5.5 · high"); a reopen under way reads "→ Opus 5.5", in full to a screen reader.
    val base = if (pending.isNotEmpty()) pending.replace(Regex("^Switching to "), "→ ").replace(Regex(" \\(.*\\)…$|…$"), "") else modelLine(agent)
    val text = if (account.isNotEmpty()) "$base · $account" else base
    Surface(
        shape = RoundedCornerShape(16.dp), color = MaterialTheme.colorScheme.surfaceContainerHigh,
        modifier = modifier.then(if (canChange) Modifier.clickable { open = true }.testTag("change-model") else Modifier)
            .then(if (pending.isNotEmpty()) Modifier.semantics { contentDescription = pending } else Modifier),
    ) {
        Row(Modifier.padding(horizontal = 10.dp, vertical = 6.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
            VendorIcon(agent.kind, agent.model, size = 14.dp)
            Text(
                text, Modifier.weight(1f, fill = false).testTag("runs-on"), style = MaterialTheme.typography.labelMedium, maxLines = 1, overflow = TextOverflow.Ellipsis,
                color = if (pending.isNotEmpty()) stateColors.needs else MaterialTheme.colorScheme.onSurface,
            )
            if (agent.atis.isNotEmpty()) ExperimentIcon("Running in a Claude A/B experiment (atis ${agent.atis})", size = 14.dp)
        }
    }
    if (open) ChangeModelSheet(runtime, agent, onOpenAgent) { open = false }
}

/** The chip of a draft: the vendor's mark and the CLI or model it starts on (with its effort and any added account); a tap opens the same two-page sheet. */
@Composable
fun DraftModelChip(kind: String, model: String, effort: String, account: String = "", modifier: Modifier = Modifier, defaultModel: String = "", defaultEffort: String = "", onClick: () -> Unit) {
    Surface(shape = RoundedCornerShape(16.dp), color = MaterialTheme.colorScheme.surfaceContainerHigh, modifier = modifier.clickable(onClick = onClick).testTag("draft-model")) {
        Row(Modifier.padding(horizontal = 10.dp, vertical = 6.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
            VendorIcon(kind, model.ifEmpty { defaultModel }, size = 14.dp)
            Text(listOf(if (model.isNotEmpty()) modelLabel(model) else if (defaultModel.isNotEmpty()) modelLabel(defaultModel) else cliName(kind), effort.ifEmpty { if (model.isEmpty()) defaultEffort else "" }, account).filter { it.isNotEmpty() }.joinToString(" · "), Modifier.testTag("draft-model-text"), style = MaterialTheme.typography.labelMedium, maxLines = 1, overflow = TextOverflow.Ellipsis)
            Icon(Icons.Filled.ArrowDropDown, null, Modifier.size(16.dp))
        }
    }
}

/**
 * A live agent's choices, as the two-page [ModelSheet]: its CLI's providers (when more than one) each opening its models, the
 * effort and any other model id. A tap is one `SwitchAgent` and closes the sheet; the host's refusal (already on it, at the
 * quota reserve) stays in the sheet. A named model leaves the tiers' quota fallbacks: the mode chooses the class of model.
 *
 * A run's lead's sheet lists every CLI the host knows instead (one that cannot start is greyed with the reason), and a pick on
 * another one asks once before handing the run over: the new lead rebuilds from the run's notes, and [onOpenAgent] opens it.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun ChangeModelSheet(runtime: HostRuntime, agent: Agent, onOpenAgent: (String) -> Unit, onDismiss: () -> Unit) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val listed = rememberModelsRead(runtime)
    var error by remember { mutableStateOf("") }
    var busy by remember { mutableStateOf(false) }
    // A pick on another CLI, waiting for the one confirmation ("the lead restarts on …").
    var confirm by remember { mutableStateOf<Pair<String, String>?>(null) }
    val scope = rememberCoroutineScope()
    val connected = state.conn is dev.agentmesh.android.store.ConnState.Ready
    // A lead may move to another CLI; a plain agent (a root of a run of its own) or a retired predecessor may not.
    val root = isLead(agent) && agent.state != AgentState.AGENT_STATE_RETIRED
    // A lead's own CLI first, then every other the host knows (a missing one greyed, never hidden); any other agent keeps its own.
    val choices = remember(state.settings.keys, state.daemon) { cliChoices(state.settings.keys, state.daemon) }
    val kinds = remember(root, agent.kind, choices) { if (root) listOf(agent.kind) + choices.map { it.kind }.filter { it != agent.kind } else listOf(agent.kind) }
    val unavailable: Map<String, String> = remember(root, choices) {
        if (root) choices.mapNotNull { c -> cliUnavailable(c)?.let { why -> c.kind to why } }.toMap() else emptyMap()
    }
    // The host's local engines: a lead on any CLI (a pick there hands the run over), an agent on a CLI that runs them; greyed for any other.
    val local = remember(state.daemon, kinds, unavailable) { localEntry(localChoice(hostLocalEngines(state.daemon)), agent.kind, kinds, unavailable) }
    fun pick(kind: String = agent.kind, model: String = "", effort: String = "") {
        if (busy) return
        busy = true
        error = ""
        scope.launch {
            try {
                val next = runtime.connectedApi().switchAgent(agent.id, kind = kind, model = model, effort = effort).executor
                onDismiss()
                // A successor (a new lead) is where the work is now: the screen follows it, as the desktop's tab does.
                if (next.id.isNotEmpty() && next.id != agent.id) onOpenAgent(next.id)
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                // The host's own words: already on it, at the quota reserve, a free model of a repo that wants none.
                error = say(e)
            } finally {
                busy = false
            }
        }
    }
    // The account alone: a SwitchAgent that names no kind, model or effort leaves those as they are.
    fun pickAccount(account: String) {
        if (busy || account == agent.account) return
        busy = true
        error = ""
        scope.launch {
            try {
                runtime.connectedApi().switchAgent(agent.id, account = account)
                onDismiss()
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                error = say(e)
            } finally {
                busy = false
            }
        }
    }
    // A model of the agent's own CLI reopens it in place; one of another CLI (a lead's) hands the run over after the confirmation.
    fun choose(kind: String, model: String) {
        if (kind != agent.kind) confirm = kind to model else pick(kind = kind, model = model)
    }
    ModelSheet(
        title = if (root) "Change ${agent.name}'s model or CLI" else "Change ${agent.name}'s model",
        note = if (root) "A model of its own CLI reopens the same conversation; another CLI hands the run to a new lead there, which rebuilds from the run's notes. Now: ${modelLine(agent)}"
        else "Each pick reopens the same conversation: nothing is briefed again. Now: ${modelLine(agent)}",
        kinds = kinds, kind = agent.kind, model = agent.model, effort = agent.effort, draft = false,
        accounts = state.accounts, account = agent.account,
        modelsOf = { k -> modelChoices(state.settings, k, listed?.let { familiesOf(it, k) }.orEmpty()) },
        enabled = connected && !busy, error = error, offline = !connected,
        onModel = { k, m -> choose(k, m) },
        onEffort = { e -> if (agent.effort != e) pick(effort = e) },
        onAccount = { a -> pickAccount(a) },
        onOther = { m -> pick(model = m) },
        onDismiss = { if (!busy) onDismiss() },
        unavailable = unavailable,
        local = local,
    )
    confirm?.let { (kind, model) ->
        AlertDialog(
            onDismissRequest = { confirm = null },
            title = { Text("Move the lead to ${cliName(kind)}") },
            text = { Text("The lead restarts on ${cliName(kind)} and rebuilds from the run's notes: workers, mail and notes carry over. Its conversation and any half-typed message stay behind.") },
            confirmButton = { TextButton(onClick = { confirm = null; pick(kind = kind, model = model) }) { Text("Switch") } },
            dismissButton = { TextButton(onClick = { confirm = null }) { Text("Cancel") } },
        )
    }
}

/** The host's model lists for every CLI, read once when the sheet opens (null until then, or when the host won't say: a model is then typed). */
@Composable
internal fun rememberModelsRead(runtime: HostRuntime): CheckModelsResponse? {
    var listed by remember { mutableStateOf<CheckModelsResponse?>(null) }
    LaunchedEffect(runtime) {
        try { listed = runtime.awaitApi().checkModels() } catch (e: CancellationException) { throw e } catch (e: Exception) { }
    }
    return listed
}

/** A row of the sheet's first page that opens a second page: a CLI (a draft), a provider (a live agent) or the host's local engines, and its models; [why] greys it. */
private class ModelGroup(val key: String, val title: String, val kind: String, val vendor: Vendor?, val models: List<String>, val hint: String, val why: String? = null)

/**
 * The model choices in two steps, as a bottom sheet of two pages (the desktop's cascading menu): the first lists the CLIs (a
 * draft) or the providers of the agent's CLI (when more than one) with what each is on now, and the effort; a tap on one slides
 * to the second, its models (with the vendor's name over each vendor's, when several), a back arrow above. A CLI with one
 * provider has its models on the first page. [draft] adds "Default" (the CLI's own model, an empty one) to each CLI's models and
 * to the effort; a live agent's CLI can't change, and it may be given a model id by name ([onOther]).
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun ModelSheet(
    title: String, note: String, kinds: List<String>, kind: String, model: String, effort: String, draft: Boolean,
    modelsOf: (String) -> List<String>, enabled: Boolean, error: String, offline: Boolean,
    onModel: (kind: String, model: String) -> Unit, onEffort: (String) -> Unit, onOther: ((String) -> Unit)? = null, onDismiss: () -> Unit,
    /** Why a CLI cannot start here ("not installed on this host", "logged out on this host"), by kind: shown greyed with the reason, never hidden. */
    unavailable: Map<String, String> = emptyMap(),
    /** The host's accounts: a CLI with more than one gets an Account choice, which picks the one an agent runs on. */
    accounts: List<Account> = emptyList(),
    /** The account chosen now ("" is the implicit default, the user's own login). */
    account: String = "",
    /** An account chosen for this CLI; "" is the implicit default. Given only when the account may be picked. */
    onAccount: ((String) -> Unit)? = null,
    /** What an unnamed model or effort on a CLI resolves to (a draft lead's pick), so "Default" can name it. */
    defaultOf: (String) -> Pair<String, String> = { "" to "" },
    /** The host's local engines as one "Local" group after the CLIs (greyed with the reason when none can run), its models picked on its `kind` (`localEntry`). */
    local: LocalChoice? = null,
) {
    var page by rememberSaveable { mutableStateOf<String?>(null) }
    var typing by remember { mutableStateOf(false) }
    var other by remember { mutableStateOf("") }
    val reduced = LocalReducedMotion.current
    // With a Local group, the CLIs' own lists leave out the local models: they are picked from it.
    val own: (String) -> List<String> = if (local != null) { k -> modelsOf(k).filterNot(::isLocalModel) } else modelsOf
    fun kindGroup(k: String) = ModelGroup("kind-$k", cliName(k), k, null, own(k), if (k == kind) modelLabel(model).takeIf { model.isNotEmpty() } ?: modelLabel(defaultOf(k).first).takeIf { defaultOf(k).first.isNotEmpty() } ?: "default" else "", unavailable[k])
    val cliGroups: List<ModelGroup> = if (kinds.size > 1) {
        kinds.map(::kindGroup)
    } else {
        val models = own(kind)
        // A provider with no listed model (the current one's, a local model now in the Local group) is left out, as the desktop does.
        val providers = providersOf(kind, model, models).map { v ->
            ModelGroup("provider-${v.name}", v.label, kind, v, models.filter { vendorOfModel(it) == v || (vendorOfModel(it) == Vendor.Other && v == vendorOfKind(kind)) }, if (model.isNotEmpty() && vendorOfModel(model) == v) modelLabel(model) else "", unavailable[kind])
        }.filter { it.models.isNotEmpty() }
        if (providers.size > 1) providers else emptyList()
    }
    val groups = if (local == null) cliGroups else cliGroups.ifEmpty { listOf(kindGroup(kind)) } +
        ModelGroup("local", "Local", local.kind, Vendor.Local, local.models, if (isLocalModel(model)) modelLabel(model) else local.hint, local.why)
    val open = groups.firstOrNull { it.key == page }
    ModalBottomSheet(onDismissRequest = onDismiss) {
        Column(Modifier.fillMaxWidth().navigationBarsPadding().testTag("model-sheet"), verticalArrangement = Arrangement.spacedBy(4.dp)) {
            AnimatedContent(
                targetState = open?.key, label = "model-pages",
                transitionSpec = {
                    // A page slides in from its side (the second from the right, the first back from the left); under reduced motion it just changes.
                    if (reduced) EnterTransition.None togetherWith ExitTransition.None
                    else {
                        val forward = targetState != null
                        (slideInHorizontally { w -> if (forward) w / 3 else -w / 3 } + fadeIn()) togetherWith (slideOutHorizontally { w -> if (forward) -w / 3 else w / 3 } + fadeOut())
                    }
                },
            ) { key ->
                val g = groups.firstOrNull { it.key == key }
                if (g == null) FirstPage(title, note, groups, kinds, kind, model, effort, draft, own, enabled, onModel, onEffort, onOther, typing, { typing = it }, other, { other = it }, accounts, account, onAccount, defaultOf) { page = it.key }
                else SecondPage(g, kind, model, draft, enabled, onModel, defaultOf(g.kind).first, onBack = { page = null })
            }
            if (error.isNotEmpty()) Text(error, Modifier.padding(horizontal = 16.dp).testTag("switch-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            if (offline) Text("Not connected to the host: reconnect to switch.", Modifier.padding(horizontal = 16.dp).testTag("offline"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            Row(Modifier.fillMaxWidth().padding(horizontal = 8.dp, vertical = 4.dp), horizontalArrangement = Arrangement.End) {
                TextButton(onClick = onDismiss) { Text("Close") }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun FirstPage(
    title: String, note: String, groups: List<ModelGroup>, kinds: List<String>, kind: String, model: String, effort: String, draft: Boolean,
    modelsOf: (String) -> List<String>, enabled: Boolean, onModel: (String, String) -> Unit, onEffort: (String) -> Unit, onOther: ((String) -> Unit)?,
    typing: Boolean, setTyping: (Boolean) -> Unit, other: String, setOther: (String) -> Unit,
    accounts: List<Account>, account: String, onAccount: ((String) -> Unit)?, defaultOf: (String) -> Pair<String, String>, openGroup: (ModelGroup) -> Unit,
) {
    Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
        Text(title, Modifier.padding(horizontal = 16.dp), style = MaterialTheme.typography.titleMedium)
        if (note.isNotEmpty()) Text(note, Modifier.padding(horizontal = 16.dp), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        LazyColumn(Modifier.fillMaxWidth().padding(vertical = 8.dp), verticalArrangement = Arrangement.spacedBy(2.dp)) {
            if (groups.isNotEmpty()) {
                item { GroupLabel(if (groups.first().key.startsWith("provider-")) "Provider" else "CLI") }
                items(groups, key = { it.key }) { g ->
                    val why = g.why
                    Row(
                        Modifier.fillMaxWidth().clickable(enabled = enabled && why == null, onClick = { openGroup(g) }).padding(horizontal = 20.dp, vertical = 12.dp).testTag(g.key),
                        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        VendorIcon(g.kind, vendor = g.vendor ?: vendorOfKind(g.kind), size = 16.dp)
                        Text(g.title, Modifier.weight(1f), style = MaterialTheme.typography.bodyMedium, maxLines = 1, overflow = TextOverflow.Ellipsis, color = if (why != null) MaterialTheme.colorScheme.onSurfaceVariant else Color.Unspecified)
                        if (why != null) Text(why, Modifier.widthIn(max = 140.dp), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                        else if (g.hint.isNotEmpty()) Text(g.hint, Modifier.widthIn(max = 140.dp), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                        Icon(Icons.AutoMirrored.Filled.KeyboardArrowRight, null, Modifier.size(18.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                }
            } else {
                item { GroupLabel("Model") }
                modelRows(modelsOf(kind), kind, kind, model, draft, enabled, onModel, defaultOf(kind).first)
            }
            if (onOther != null) {
                item {
                    Row(Modifier.fillMaxWidth().clickable(enabled = enabled) { setTyping(!typing) }.padding(horizontal = 20.dp, vertical = 10.dp)) {
                        Text(if (typing) "▾ Another model…" else "▸ Another model…", style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                }
                if (typing) item {
                    Column(Modifier.padding(horizontal = 16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                        OutlinedTextField(
                            other, setOther, Modifier.fillMaxWidth().testTag("model"), label = { Text("Model") }, singleLine = true,
                            placeholder = { Text("a model id of $kind") },
                            supportingText = { Text(if (modelsOf(kind).isNotEmpty()) "The models the host lists for $kind, or any model id." else "A model name or family.") },
                        )
                        Button(onClick = { onOther(other.trim()) }, enabled = enabled && other.isNotBlank(), modifier = Modifier.fillMaxWidth().testTag("model-other")) { Text("Switch to it") }
                    }
                }
            }
            // Cursor has no separate effort axis (its effort, where it has one, is in the model id), so none is offered.
            if (kind != "cursor") {
                item { GroupLabel("Effort") }
                item {
                    FlowRow(Modifier.padding(horizontal = 16.dp), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        if (draft) FilterChip(selected = effort.isEmpty(), onClick = { onEffort("") }, enabled = enabled, label = { Text(defaultOf(kind).second.takeIf { model.isEmpty() }.orEmpty().ifEmpty { "Default" }) }, modifier = Modifier.testTag("effort-default"))
                        EFFORTS.forEach { e ->
                            FilterChip(selected = effort == e, onClick = { onEffort(e) }, enabled = enabled && (draft || effort != e), label = { Text(e) }, modifier = Modifier.testTag("effort-$e"))
                        }
                    }
                }
            }
            // The account choice appears only where there is one: the CLI's own login is always the first account.
            if (onAccount != null) {
                val own = accountsOf(accounts, kind)
                if (own.size > 1) {
                    item { GroupLabel("Account") }
                    item {
                        FlowRow(Modifier.padding(horizontal = 16.dp), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                            own.forEach { a ->
                                FilterChip(
                                    selected = account == a.id, onClick = { onAccount(a.id) }, enabled = enabled && account != a.id,
                                    label = { Text(if (a.id.isEmpty()) "Default" else a.name) },
                                    modifier = Modifier.testTag("account-${a.id.ifEmpty { "default" }}"),
                                )
                            }
                        }
                    }
                }
            }
        }
    }
}

/** A group's models, behind a back arrow: "Default" first for a draft, a vendor's name over each vendor's models when there are several. */
@Composable
private fun SecondPage(g: ModelGroup, kind: String, model: String, draft: Boolean, enabled: Boolean, onModel: (String, String) -> Unit, defaultModel: String, onBack: () -> Unit) {
    Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
        Row(Modifier.padding(horizontal = 4.dp), verticalAlignment = Alignment.CenterVertically) {
            IconButton(onClick = onBack, Modifier.testTag("model-back")) { Icon(Icons.AutoMirrored.Filled.ArrowBack, "Back") }
            VendorIcon(g.kind, vendor = g.vendor ?: vendorOfKind(g.kind), size = 16.dp)
            Text(g.title, Modifier.padding(start = 8.dp), style = MaterialTheme.typography.titleMedium)
        }
        LazyColumn(Modifier.fillMaxWidth().padding(bottom = 8.dp), verticalArrangement = Arrangement.spacedBy(2.dp)) {
            // The Local group has no "Default": a local model is always named.
            modelRows(g.models, g.kind, kind, model, draft && g.vendor != Vendor.Local, enabled, onModel, defaultModel)
        }
    }
}

/** The rows of [models] of CLI [rowKind]: the checked one is [model] when [rowKind] is the CLI on now; with [withDefault] a "Default" row first. */
private fun androidx.compose.foundation.lazy.LazyListScope.modelRows(models: List<String>, rowKind: String, kind: String, model: String, withDefault: Boolean, enabled: Boolean, onModel: (String, String) -> Unit, defaultModel: String = "") {
    val here = rowKind == kind
    val current = if (here) currentModel(model, models) else null
    if (withDefault) item("default") { ChoiceRow(if (defaultModel.isNotEmpty()) "${modelLabel(defaultModel)} (default)" else "Default (the CLI's own)", checked = here && model.isEmpty(), enabled = enabled, tag = "model-default") { onModel(rowKind, "") } }
    val vendors = models.map { vendorOfModel(it) }.filter { it != Vendor.Other }.distinct()
    if (vendors.size > 1) {
        // Each vendor's models under its name, in the order the vendors first appear; an unmarked model with the first.
        val byVendor = models.groupBy { vendorOfModel(it).let { v -> if (v == Vendor.Other) vendors.first() else v } }
        vendors.forEach { v ->
            item("h-${v.name}") { GroupLabel(v.label) }
            items(byVendor[v].orEmpty(), key = { "$rowKind/$it" }) { m -> ChoiceRow(modelLabel(m), checked = m == current, enabled = enabled, tag = "model-$m") { onModel(rowKind, m) } }
        }
    } else {
        items(models, key = { "$rowKind/$it" }) { m -> ChoiceRow(modelLabel(m), checked = m == current, enabled = enabled, tag = "model-$m") { onModel(rowKind, m) } }
    }
}

@Composable
private fun GroupLabel(text: String) {
    Text(text, Modifier.padding(start = 20.dp, end = 20.dp, top = 10.dp, bottom = 2.dp), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
}

@Composable
private fun ChoiceRow(text: String, checked: Boolean, enabled: Boolean, tag: String, onClick: () -> Unit) {
    Row(
        Modifier.fillMaxWidth().clickable(enabled = enabled, onClick = onClick).padding(horizontal = 20.dp, vertical = 10.dp).testTag(tag),
        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Text(if (checked) "✓" else " ", style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.primary)
        Text(text, style = MaterialTheme.typography.bodyMedium, color = if (enabled) MaterialTheme.colorScheme.onSurface else MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
    }
}
