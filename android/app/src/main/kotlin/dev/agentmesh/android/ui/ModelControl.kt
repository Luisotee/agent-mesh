package dev.agentmesh.android.ui

import androidx.compose.animation.AnimatedContent
import androidx.compose.animation.EnterTransition
import androidx.compose.animation.ExitTransition
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.slideInHorizontally
import androidx.compose.animation.slideOutHorizontally
import androidx.compose.animation.togetherWith
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.SheetValue
import androidx.compose.material3.rememberBottomSheetState
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.compositionLocalOf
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
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.Vendor
import dev.agentmesh.android.derive.accountsOf
import dev.agentmesh.android.derive.choiceLabel
import dev.agentmesh.android.derive.cliName
import dev.agentmesh.android.ui.chat.ComposerChoice
import dev.agentmesh.android.derive.cliRefusal
import dev.agentmesh.android.derive.currentModel
import dev.agentmesh.android.derive.defaultLine
import dev.agentmesh.android.derive.effortLabel
import dev.agentmesh.android.derive.effortsOf
import dev.agentmesh.android.derive.keptEffort
import dev.agentmesh.android.derive.modelName
import dev.agentmesh.android.derive.pendingText
import dev.agentmesh.android.derive.rowHint
import dev.agentmesh.android.derive.shortName
import dev.agentmesh.android.derive.modelVendor
import dev.agentmesh.gen.agentmesh.v1.Account
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.CliModels
import dev.agentmesh.gen.agentmesh.v1.ModelChoice
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tr
import dev.agentmesh.android.derive.SetupStepName

/** A CLI that can't start anything and what would help: [request] is the Operator's, for a host that can't do it itself. */
data class CliFix(val kind: String, val step: SetupStepName, val request: String)

/** Installs a host's CLI or signs it in. */
internal val LocalFixCli = compositionLocalOf<((HostRuntime, CliFix) -> Unit)?> { null }

/** [LocalFixCli] for one host, as the [ModelSheet] takes it. */
@Composable
internal fun fixCliOn(runtime: HostRuntime?): ((CliFix) -> Unit)? {
    val fix = LocalFixCli.current
    return if (fix == null || runtime == null) null else { wanted -> fix(runtime, wanted) }
}

/** The composer's model of a live agent: the vendor's mark and the exact model, changed in the [ModelSheet]; what a reopen under way will run on, while it is. */
@Composable
fun ModelChoice(runtime: HostRuntime, agent: Agent, canChange: Boolean, modifier: Modifier = Modifier, /** The family alone ("Opus"): the head of the chat has the exact name. */ short: Boolean = false, onOpenAgent: (String) -> Unit) {
    var open by rememberSaveable { mutableStateOf(false) }
    val model = agent.model.ifEmpty { agent.observedModel }
    val pending = pendingText(agent)
    val name = pending.ifEmpty { if (model.isEmpty()) cliName(agent.kind) else modelName(agent.kind, model, agent.effort.ifEmpty { agent.observedEffort }).let { if (short) it.replace(VERSION, "") else it } }
    ComposerChoice(t("Model"), name, { open = true }, modifier.testTag("model-chip"), canChange) { VendorIcon(agent.kind, model, size = 15.dp) }
    if (open) ChangeModelSheet(runtime, agent, onOpenAgent) { open = false }
}

private val VERSION = Regex("(?<=[A-Za-z])[ -]\\d.*$")

/** The chip of a draft or an approval: the vendor's mark and the model it starts on, the automatic pick named (with its effort and any added account); a tap opens the same sheet. */
@Composable
fun DraftModelChip(kind: String, model: String, effort: String, account: String = "", modifier: Modifier = Modifier, defaultModel: String = "", defaultEffort: String = "", onClick: () -> Unit) {
    Surface(shape = RoundedCornerShape(16.dp), color = MaterialTheme.colorScheme.surfaceContainerHigh, modifier = modifier.clickable(onClick = onClick).testTag("draft-model")) {
        Row(Modifier.padding(horizontal = 10.dp, vertical = 6.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
            if (kind.isNotEmpty()) VendorIcon(kind, model.ifEmpty { defaultModel }, size = 14.dp)
            Text(listOf(if (model.isNotEmpty()) choiceLabel(model) else if (defaultModel.isNotEmpty()) choiceLabel(defaultModel) else if (kind.isEmpty()) t("Automatic") else t("{cli}'s own", "cli" to cliName(kind)), effort.ifEmpty { if (model.isEmpty()) defaultEffort else "" }.let { if (it.isEmpty()) "" else effortLabel(it) }, account).filter { it.isNotEmpty() }.joinToString(", "), Modifier.testTag("draft-model-text"), style = MaterialTheme.typography.labelMedium, maxLines = 1, overflow = TextOverflow.Ellipsis)
            Icon(Lucide.ChevronDown, null, Modifier.size(16.dp))
        }
    }
}

/**
 * A live agent's model changer, as the [ModelSheet]: every CLI the host has, each opening its models; the effort, the account
 * and any other model id. A model or effort of its own CLI is one `SwitchAgent` (the host reopens the same conversation) and
 * closes the sheet; the host's refusal stays in the sheet. A model of another CLI asks once, in the host's words, before
 * the work moves (a mid-turn worker moves only by "Move now", which stops its turn); [onOpenAgent] opens the successor. A
 * CLI the agent can't move to is greyed with the host's reason.
 */
@Composable
internal fun ChangeModelSheet(runtime: HostRuntime, agent: Agent, onOpenAgent: (String) -> Unit, onDismiss: () -> Unit) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val clis = rememberModelChoices(runtime, agent = agent.id)
    var error by remember { mutableStateOf("") }
    var busy by remember { mutableStateOf(false) }
    // A pick on another CLI, waiting for the one confirmation.
    var confirm by remember { mutableStateOf<Pair<CliModels, String>?>(null) }
    val scope = rememberCoroutineScope()
    val connected = state.conn is dev.agentmesh.android.store.ConnState.Ready
    fun pick(kind: String = "", model: String = "", effort: String = "", account: String = "", now: Boolean = false) {
        if (busy) return
        busy = true
        error = ""
        scope.launch {
            try {
                val next = runtime.connectedApi().switchAgent(agent.id, kind = kind, model = model, effort = effort, account = account, now = now).executor
                onDismiss()
                // A successor is where the work is now: the screen follows it, as the desktop's tab does.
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
    fun kept(cli: CliModels?, model: String) = keptEffort(cli, model, agent.effort.ifEmpty { agent.observedEffort })
    ModelSheet(
        title = t("Model"),
        note = "",
        clis = clis, kind = agent.kind, model = agent.model.ifEmpty { agent.observedModel }, effort = agent.effort, automatic = false,
        accounts = state.accounts, account = agent.account, onFix = fixCliOn(runtime),
        enabled = connected && !busy, error = error, offline = !connected,
        onModel = { k, m -> if (k != agent.kind) clis?.firstOrNull { it.kind == k }?.let { confirm = it to m } else pick(model = m, effort = kept(clis?.firstOrNull { it.kind == k }, m)) },
        // The effort or account already chosen is not sent again.
        onEffort = { e -> if (agent.effort != e) pick(effort = e) },
        onAccount = { a -> if (agent.account != a) pick(account = a) },
        onOther = { m -> pick(model = m) },
        onDismiss = { if (!busy) onDismiss() },
    )
    confirm?.let { (cli, model) ->
        AlertDialog(
            onDismissRequest = { confirm = null },
            title = { Text(t("Move {agent} to {cli}", "agent" to shortName(agent), "cli" to cliName(cli.kind))) },
            text = { Text(cli.moveNote) },
            confirmButton = {
                TextButton(onClick = {
                    confirm = null
                    // A worker moves on a named model: the other CLI's default when none was picked.
                    pick(kind = cli.kind, model = model.ifEmpty { cli.default.model }, effort = if (model.isEmpty()) cli.default.effort else kept(cli, model), now = cli.busy)
                }, modifier = Modifier.testTag("move-confirm")) { Text(if (cli.busy) t("Move now") else t("Move")) }
            },
            dismissButton = { TextButton(onClick = { confirm = null }) { Text(t("Cancel")) } },
        )
    }
}

/**
 * What the model changer offers, as the host says it (`ListModelChoices`: every CLI's models with their pools and efforts,
 * what a pick naming no model runs on, and the CLI moves [agent] may make; a draft's [role] and [repo]); null while it is
 * read, empty when the host would not say.
 */
@Composable
internal fun rememberModelChoices(runtime: HostRuntime, agent: String = "", role: String = "", repo: String = ""): List<CliModels>? {
    var clis by remember(runtime, agent, role, repo) { mutableStateOf<List<CliModels>?>(null) }
    LaunchedEffect(runtime, agent, role, repo) {
        clis = try { runtime.awaitApi().listModelChoices(agent, role, repo).clisList } catch (e: CancellationException) { throw e } catch (e: Exception) { emptyList() }
    }
    return clis
}

/**
 * The model changer, one for every place a model, effort or CLI is chosen (a live agent, a draft, a plan's approval; the
 * desktop's `modelMenuEntries`), as a bottom sheet of two pages: the first lists the CLIs (each greyed with the host's
 * reason when it can't be picked), then Effort (only the levels the chosen model takes, in words), Account and another
 * model id; a tap on a CLI slides to its models under the pool they draw from. A host's only CLI
 * has its models on the first page. [automatic] (a draft, an approval) adds "Automatic" (nothing named: the host's pick,
 * which it names) to each CLI's models and a "Default" effort.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun ModelSheet(
    title: String, note: String, clis: List<CliModels>?, kind: String, model: String, effort: String, automatic: Boolean,
    enabled: Boolean, error: String, offline: Boolean,
    onModel: (kind: String, model: String) -> Unit, onEffort: (String) -> Unit, onOther: ((String) -> Unit)? = null, onDismiss: () -> Unit,
    /** Only this CLI's models (a draft locked to its CLI): no CLI page. */
    /** The host's accounts: a CLI with more than one gets an Account choice, which picks the one an agent runs on. */
    accounts: List<Account> = emptyList(),
    /** Asks the Operator to install or log in a CLI: its row offers that instead of the host's reason. */
    onFix: ((CliFix) -> Unit)? = null,
    /** The account chosen now ("" is the implicit default, the user's own login). */
    account: String = "",
    /** An account chosen for this CLI; "" is the implicit default. Given only when the account may be picked. */
    onAccount: ((String) -> Unit)? = null,
) {
    var page by rememberSaveable { mutableStateOf<String?>(null) }
    var typing by remember { mutableStateOf(false) }
    var other by remember { mutableStateOf("") }
    val reduced = LocalReducedMotion.current
    // What can start here first, in the usual order.
    val shown = clis?.sortedBy { it.unavailable.isNotEmpty() }
    val open = shown?.firstOrNull { it.kind == page }?.takeIf { shown.size > 1 }
    ModalBottomSheet(onDismissRequest = onDismiss, sheetState = rememberBottomSheetState(SheetValue.Hidden, setOf(SheetValue.Hidden, SheetValue.Expanded))) {
        Column(Modifier.fillMaxWidth().navigationBarsPadding().testTag("model-sheet"), verticalArrangement = Arrangement.spacedBy(4.dp)) {
            AnimatedContent(
                targetState = open?.kind, Modifier.weight(1f, fill = false), label = "model-pages",
                transitionSpec = {
                    // A page slides in from its side (the second from the right, the first back from the left); under reduced motion it just changes.
                    if (reduced) EnterTransition.None togetherWith ExitTransition.None
                    else {
                        val forward = targetState != null
                        (slideInHorizontally { w -> if (forward) w / 3 else -w / 3 } + fadeIn()) togetherWith (slideOutHorizontally { w -> if (forward) -w / 3 else w / 3 } + fadeOut())
                    }
                },
            ) { key ->
                val c = shown?.firstOrNull { it.kind == key }
                if (c == null || shown.size < 2) FirstPage(onFix, title, note, shown, offline, kind, model, effort, automatic, enabled, onModel, onEffort, onOther, typing, { typing = it }, other, { other = it }, accounts, account, onAccount, onDismiss) { page = it }
                else SecondPage(c, kind, model, automatic, enabled, onModel, onBack = { page = null })
            }
            if (error.isNotEmpty()) Text(error, Modifier.padding(horizontal = 16.dp).testTag("switch-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            if (offline) Text(t("Not connected to the host: reconnect to switch."), Modifier.padding(horizontal = 16.dp).testTag("offline"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            Row(Modifier.fillMaxWidth().padding(horizontal = 8.dp, vertical = 4.dp), horizontalArrangement = Arrangement.End) {
                TextButton(onClick = onDismiss) { Text(t("Close")) }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun FirstPage(
    onFix: ((CliFix) -> Unit)?, title: String, note: String, clis: List<CliModels>?, offline: Boolean, kind: String, model: String, effort: String, automatic: Boolean,
    enabled: Boolean, onModel: (String, String) -> Unit, onEffort: (String) -> Unit, onOther: ((String) -> Unit)?,
    typing: Boolean, setTyping: (Boolean) -> Unit, other: String, setOther: (String) -> Unit,
    accounts: List<Account>, account: String, onAccount: ((String) -> Unit)?, onDismiss: () -> Unit, openCli: (String) -> Unit,
) {
    val here = clis?.firstOrNull { it.kind == kind }
    Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
        SheetTitle(title, Modifier.padding(horizontal = 20.dp))
        if (note.isNotEmpty()) Text(note, Modifier.padding(horizontal = 16.dp), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        LazyColumn(Modifier.fillMaxWidth().padding(vertical = 8.dp), verticalArrangement = Arrangement.spacedBy(2.dp)) {
            when {
                // Offline, the line under the list says why there is nothing to read.
                clis == null -> if (!offline) item { SkeletonRows(t("Reading the models"), Modifier.padding(horizontal = 20.dp, vertical = 12.dp), rows = 4) }
                clis.isEmpty() -> item { Text(t("No CLI can start an agent here."), Modifier.padding(horizontal = 20.dp, vertical = 12.dp), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant) }
                clis.size == 1 -> {
                    item { GroupLabel(t("Model")) }
                    modelRows(clis[0], kind, model, automatic, enabled, onModel)
                }
                else -> {
                    item { GroupLabel(t("CLI")) }
                    items(clis, key = { it.kind }) { c ->
                        val why = cliRefusal(c)
                        val mine = c.kind == kind
                        val fix = onFix?.let { offAction(c) }
                        if (fix != null) {
                            Row(Modifier.fillMaxWidth().heightIn(min = 48.dp).padding(horizontal = 20.dp).testTag("kind-${c.kind}"), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                                VendorIcon(c.kind, size = 16.dp)
                                Text(cliName(c.kind), maxLines = 1, style = MaterialTheme.typography.bodyLarge, color = MaterialTheme.colorScheme.onSurfaceVariant)
                                Text(fix.what, Modifier.weight(1f), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                                TextButton(onClick = { onDismiss(); onFix(CliFix(c.kind, fix.step, fix.request)) }, enabled = enabled, modifier = Modifier.testTag("fix-${c.kind}")) { Text(fix.action) }
                            }
                        } else Row(
                            Modifier.fillMaxWidth().clickable(enabled = enabled && why == null, onClick = { openCli(c.kind) }).padding(horizontal = 20.dp, vertical = 12.dp).testTag("kind-${c.kind}"),
                            verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp),
                        ) {
                            VendorIcon(c.kind, if (mine) model else "", size = 16.dp)
                            Text(cliName(c.kind), Modifier.weight(1f), style = MaterialTheme.typography.bodyLarge, maxLines = 1, overflow = TextOverflow.Ellipsis, color = if (why != null) MaterialTheme.colorScheme.onSurfaceVariant else Color.Unspecified)
                            val hint = why ?: if (mine) (if (model.isNotEmpty()) choiceLabel(model) else defaultLine(c)) else ""
                            if (hint.isNotEmpty()) Text(hint, Modifier.widthIn(max = 160.dp), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 2, overflow = TextOverflow.Ellipsis)
                            Icon(Lucide.ChevronRight, null, Modifier.size(18.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant)
                        }
                    }
                }
            }
            if (onOther != null) {
                item {
                    Row(Modifier.fillMaxWidth().clickable(enabled = enabled) { setTyping(!typing) }.padding(horizontal = 20.dp, vertical = 10.dp)) {
                        Text(t("Another model…"), style = MaterialTheme.typography.bodyLarge, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                }
                if (typing) item {
                    Column(Modifier.padding(horizontal = 16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                        OutlinedTextField(
                            other, setOther, Modifier.fillMaxWidth().testTag("model"), label = { Text(t("Model")) }, singleLine = true,
                            placeholder = { Text(t("a model id of {cli}", "cli" to cliName(kind))) },
                        )
                        Button(onClick = { onOther(other.trim()) }, enabled = enabled && other.isNotBlank(), modifier = Modifier.fillMaxWidth().testTag("model-other")) { Text(t("Switch to it")) }
                    }
                }
            }
            // Only the levels the chosen model takes; none for one that takes no effort (Copilot's auto).
            val efforts = effortsOf(here, model)
            if (efforts.isNotEmpty()) {
                val autoEffort = if (model.isEmpty()) here?.default?.effort.orEmpty() else ""
                item { GroupLabel(t("Effort")) }
                item {
                    FlowRow(Modifier.padding(horizontal = 16.dp), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        if (automatic) FilterChip(selected = effort.isEmpty(), onClick = { onEffort("") }, enabled = enabled, leadingIcon = chosenMark(effort.isEmpty()), label = { Text(if (autoEffort.isNotEmpty()) t("Default, {effort}", "effort" to effortLabel(autoEffort)) else t("Default")) }, modifier = Modifier.testTag("effort-default"))
                        efforts.forEach { e ->
                            FilterChip(selected = effort == e, onClick = { if (automatic || effort != e) onEffort(e) }, enabled = enabled, leadingIcon = chosenMark(effort == e), label = { Text(effortLabel(e)) }, modifier = Modifier.testTag("effort-$e"))
                        }
                    }
                }
            }
            // The account choice appears only where there is one: the CLI's own login is always the first account.
            if (onAccount != null) {
                val own = accountsOf(accounts, kind)
                if (own.size > 1) {
                    item { GroupLabel(t("Account")) }
                    item {
                        FlowRow(Modifier.padding(horizontal = 16.dp), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                            own.forEach { a ->
                                FilterChip(
                                    selected = account == a.id, onClick = { if (account != a.id) onAccount(a.id) }, enabled = enabled, leadingIcon = chosenMark(account == a.id),
                                    label = { Text(if (a.id.isEmpty()) t("Default") else a.name) },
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

private class OffAction(val what: String, val action: String, val step: SetupStepName, val request: String)

/** What can be done about a CLI that can't start anything (the words the host's reasons carry). */
@Composable
private fun offAction(c: CliModels): OffAction? = when {
    "not installed" in c.unavailable -> OffAction(t("Not installed"), t("Install"), SetupStepName.Install, "Install ${cliName(c.kind)} on this computer.") // lang:ok: read by the agent
    "not logged in" in c.unavailable -> OffAction(t("Not signed in"), t("Sign in"), SetupStepName.Login, "Log in ${cliName(c.kind)} on this computer.") // lang:ok: read by the agent
    else -> null
}

/** A CLI's models, behind a back arrow. */
@Composable
private fun SecondPage(c: CliModels, kind: String, model: String, automatic: Boolean, enabled: Boolean, onModel: (String, String) -> Unit, onBack: () -> Unit) {
    Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
        Row(Modifier.padding(horizontal = 4.dp), verticalAlignment = Alignment.CenterVertically) {
            IconButton(onClick = onBack, Modifier.testTag("model-back")) { Icon(Lucide.ArrowLeft, t("Back")) }
            VendorIcon(c.kind, size = 16.dp)
            Text(cliName(c.kind), Modifier.padding(start = 8.dp), style = MaterialTheme.typography.titleMedium)
        }
        LazyColumn(Modifier.fillMaxWidth().padding(bottom = 8.dp), verticalArrangement = Arrangement.spacedBy(2.dp)) {
            modelRows(c, kind, model, automatic, enabled, onModel)
        }
    }
}

/**
 * The rows of a CLI's models: "Automatic" first with [automatic], then each model under the pool it draws from (a single
 * pool needs no heading), with its maker's mark and the host's hint; a model the host refuses is greyed with the reason.
 */
private fun LazyListScope.modelRows(c: CliModels, kind: String, model: String, automatic: Boolean, enabled: Boolean, onModel: (String, String) -> Unit) {
    val here = c.kind == kind
    val current = if (here && model.isNotEmpty()) currentModel(model, c.modelsList.map { it.id }) else null
    if (automatic) item("auto-${c.kind}") {
        ChoiceRow(t("Automatic: {what}", "what" to defaultLine(c)), tr(c.default.source), null, checked = here && model.isEmpty(), enabled = enabled, tag = "model-default") { onModel(c.kind, "") }
    }
    val pools = c.modelsList.map { it.pool }.distinct()
    fun rows(ms: List<ModelChoice>) = items(ms, key = { "${c.kind}/${it.id}" }) { m ->
        ChoiceRow(choiceLabel(m.id), rowHint(c, m), modelVendor(c.kind, m.id), checked = m.id == current, enabled = enabled && m.whyNot.isEmpty(), tag = "model-${m.id}", kind = c.kind) { onModel(c.kind, m.id) }
    }
    if (pools.size > 1) pools.forEach { p ->
        item("h-${c.kind}-$p") { GroupLabel(p.ifEmpty { cliName(c.kind) }) }
        rows(c.modelsList.filter { it.pool == p })
    } else rows(c.modelsList)
}

@Composable
private fun GroupLabel(text: String) {
    Text(text, Modifier.padding(start = 20.dp, end = 20.dp, top = 10.dp, bottom = 2.dp), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
}

@Composable
private fun ChoiceRow(text: String, hint: String, vendor: Vendor?, checked: Boolean, enabled: Boolean, tag: String, kind: String = "", onClick: () -> Unit) {
    Row(
        Modifier.fillMaxWidth().heightIn(min = 48.dp).clickable(enabled = enabled, onClick = onClick).padding(horizontal = 20.dp, vertical = 10.dp).testTag(tag),
        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
                if (vendor != null) VendorIcon(kind, vendor = vendor, size = 14.dp)
        Column(Modifier.weight(1f)) {
            Text(text, style = MaterialTheme.typography.bodyLarge, color = if (enabled) MaterialTheme.colorScheme.onSurface else MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
            if (hint.isNotEmpty()) Text(hint, style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 2, overflow = TextOverflow.Ellipsis)
        }
        if (checked) Icon(Lucide.Check, t("Chosen"), Modifier.size(18.dp))
    }
}

/** The check on the chip that is chosen. */
private fun chosenMark(chosen: Boolean): (@Composable () -> Unit)? = if (chosen) ({ Icon(Lucide.Check, null, Modifier.size(16.dp)) }) else null
