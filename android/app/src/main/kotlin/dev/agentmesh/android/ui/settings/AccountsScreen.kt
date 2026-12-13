package dev.agentmesh.android.ui.settings

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Checkbox
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.authLabel
import dev.agentmesh.android.derive.cliName
import dev.agentmesh.android.derive.methodLabel
import dev.agentmesh.android.derive.nextAccountName
import dev.agentmesh.android.ui.SectionHeader
import dev.agentmesh.android.ui.SkeletonLines
import dev.agentmesh.android.ui.chat.isReadOnlyDevice
import dev.agentmesh.android.ui.collectAsStateWithLifecycleCompat
import dev.agentmesh.android.ui.inScaffold
import dev.agentmesh.gen.agentmesh.v1.Account
import dev.agentmesh.gen.agentmesh.v1.AccountAuth
import dev.agentmesh.gen.agentmesh.v1.AccountPlan
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentState
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch

/** The CLIs that are signed in by hand in their own home; the rest are bound by an API key. */
private val homeKinds = listOf("claude", "agy", "copilot", "codex")

/**
 * The host's accounts (the same as `mesh accounts`): one section per installed CLI, the user's own login first and the
 * added accounts in pick order. An account is added, renamed, moved, marked paid or free, logged in by hand or keyed, and
 * removed here; the daemon refuses what it can't bind, and its refusal is shown as it came.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun AccountsScreen(runtime: HostRuntime, onBack: () -> Unit, onLogin: (login: String, url: String) -> Unit) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val accounts = state.accounts
    val agents = state.agents
    val readOnly = isReadOnlyDevice(state)
    var error by remember(runtime.hostId) { mutableStateOf("") }
    var loading by remember(runtime.hostId) { mutableStateOf(true) }
    var busy by remember { mutableStateOf(false) }
    var adding by remember { mutableStateOf("") }
    var renaming by remember { mutableStateOf<Account?>(null) }
    var keying by remember { mutableStateOf<Account?>(null) }
    var removing by remember { mutableStateOf<Account?>(null) }
    val scope = rememberCoroutineScope()
    LaunchedEffect(runtime.hostId) {
        try {
            runtime.reloadAccounts()
        } finally {
            loading = false
        }
    }
    fun write(what: suspend () -> Unit, done: () -> Unit = {}) {
        if (busy) return
        busy = true
        error = ""
        scope.launch {
            try {
                what()
                done()
                runtime.reloadAccounts()
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                error = say(e)
            } finally {
                busy = false
            }
        }
    }
    val groups = remember(accounts) {
        val out = linkedMapOf<String, MutableList<Account>>()
        for (a in accounts) out.getOrPut(a.cli) { mutableListOf() }.add(a)
        out
    }
    Scaffold(topBar = {
        TopAppBar(title = { Text("Accounts") }, navigationIcon = { IconButton(onClick = onBack) { Icon(Icons.AutoMirrored.Filled.ArrowBack, "Back") } })
    }) { pad ->
        LazyColumn(Modifier.inScaffold(pad).fillMaxSize().testTag("accounts")) {
            item(key = "intro") {
                Text(
                    "The subscriptions agents may run on, beside the user's own login (the default account). A new agent fills the default account first, then these in order. Logging one in happens by hand, in a terminal on the host; a key is kept on the host and never shown again.",
                    Modifier.padding(horizontal = 16.dp, vertical = 8.dp), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            if (error.isNotEmpty()) item(key = "error") {
                Text(error, Modifier.padding(16.dp).testTag("accounts-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            }
            if (loading && accounts.isEmpty() && error.isEmpty()) item(key = "loading") { SkeletonLines("Reading the accounts", Modifier.padding(16.dp), lines = 3) }
            if (!loading && groups.isEmpty() && error.isEmpty()) item(key = "empty") {
                Text("The host has no CLI that accounts can be added to yet.", Modifier.padding(16.dp), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            groups.forEach { (kind, rows) ->
                item(key = "h:$kind") {
                    SectionHeader(cliName(kind), trailing = {
                        if (!readOnly) OutlinedButton(onClick = { adding = kind }, Modifier.heightIn(min = 44.dp).testTag("account-add-$kind")) { Text("Add account") }
                    })
                }
                items(rows, key = { "a:$kind:${it.id.ifEmpty { "default" }}" }) { a ->
                    AccountRow(
                        a = a,
                        place = rows.filter { it.id.isNotEmpty() }.indexOfFirst { it.id == a.id },
                        count = rows.count { it.id.isNotEmpty() },
                        busy = busy,
                        readOnly = readOnly,
                        onRename = { renaming = a },
                        onPlan = { paid -> write({ runtime.awaitApi().updateAccount(a.cli, a.id, plan = if (paid) AccountPlan.ACCOUNT_PLAN_PAID else AccountPlan.ACCOUNT_PLAN_FREE) }) },
                        onMove = { delta ->
                            val rest = rows.filter { it.id.isNotEmpty() }
                            val at = rest.indexOfFirst { it.id == a.id }
                            val to = at + delta
                            if (at >= 0 && to in rest.indices) write({ runtime.awaitApi().updateAccount(a.cli, a.id, position = to + 1) })
                        },
                        onKey = { keying = a },
                        onLogin = {
                            if (busy) return@AccountRow
                            busy = true
                            error = ""
                            scope.launch {
                                try {
                                    val r = runtime.awaitApi().loginAccount(a.cli, a.id)
                                    if (r.terminalId.isNotEmpty()) onLogin(r.terminalId, r.url)
                                } catch (e: CancellationException) {
                                    throw e
                                } catch (e: Exception) {
                                    error = say(e)
                                } finally {
                                    busy = false
                                }
                            }
                        },
                        onRemove = { removing = a },
                    )
                }
            }
        }
    }
    if (adding.isNotEmpty()) AddAccountDialog(runtime, adding, accounts) { a ->
        adding = ""
        if (a != null) {
            scope.launch { runtime.reloadAccounts() }
            if (a.method == "key") keying = a
        }
    }
    renaming?.let { a ->
        NameDialog(
            title = "Rename ${a.name}",
            initial = a.name,
            onClose = { renaming = null },
            onSave = { name -> write({ runtime.awaitApi().updateAccount(a.cli, a.id, name = name) }) { renaming = null } },
        )
    }
    keying?.let { a ->
        KeyDialog(
            account = a,
            onClose = { keying = null },
            onSave = { key -> write({ runtime.awaitApi().setAccountKey(a.cli, a.id, key) }) { keying = null } },
        )
    }
    removing?.let { a ->
        RemoveAccountDialog(
            account = a,
            agents = agents,
            onClose = { removing = null },
            onRemove = { move ->
                write({
                    if (move) {
                        for (agent in boundAgents(agents, a)) runtime.awaitApi().switchAgent(agent.id, account = "default")
                    }
                    runtime.awaitApi().removeAccount(a.cli, a.id)
                }) { removing = null }
            },
        )
    }
}

/** The agents still bound to [a]: a moved-away or retired one is not In use. */
private fun boundAgents(agents: Map<String, Agent>, a: Account): List<Agent> =
    agents.values.filter { it.state != AgentState.AGENT_STATE_RETIRED && it.kind == a.cli && it.account == a.id }

/** One row: the name (renamed in a dialog for an added account), its chips, and what can be done with it. */
@Composable
private fun AccountRow(
    a: Account,
    place: Int,
    count: Int,
    busy: Boolean,
    readOnly: Boolean,
    onRename: () -> Unit,
    onPlan: (paid: Boolean) -> Unit,
    onMove: (delta: Int) -> Unit,
    onKey: () -> Unit,
    onLogin: () -> Unit,
    onRemove: () -> Unit,
) {
    val dflt = a.id.isEmpty()
    Column(Modifier.fillMaxWidth().padding(horizontal = 16.dp, vertical = 8.dp).testTag("account-${a.cli}-${a.id.ifEmpty { "default" }}")) {
        Text(if (dflt) "Your own login" else a.name, style = MaterialTheme.typography.bodyMedium)
        Text(
            buildList {
                if (dflt) add("default")
                add(methodLabel(a.method) + if (a.provider.isNotEmpty()) " · ${a.provider}" else "")
                if (!dflt) add(if (a.paid) "paid" else "free")
                authLabel(a).takeIf { it.isNotEmpty() }?.let { add(it) }
                if (a.inUse > 0) add("${a.inUse} ${if (a.inUse == 1) "agent" else "agents"} using it")
            }.joinToString(" · "),
            style = MaterialTheme.typography.labelMedium,
            color = if (a.auth == AccountAuth.ACCOUNT_AUTH_OUT) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurfaceVariant,
        )
        if (!dflt && !readOnly) Row(horizontalArrangement = Arrangement.spacedBy(4.dp), verticalAlignment = Alignment.CenterVertically) {
            TextButton(onClick = { onMove(-1) }, enabled = !busy && place > 0, modifier = Modifier.heightIn(min = 44.dp).testTag("account-up")) { Text("Up") }
            TextButton(onClick = { onMove(1) }, enabled = !busy && place >= 0 && place < count - 1, modifier = Modifier.heightIn(min = 44.dp).testTag("account-down")) { Text("Down") }
            TextButton(onClick = onRename, enabled = !busy, modifier = Modifier.heightIn(min = 44.dp).testTag("account-rename")) { Text("Rename") }
            TextButton(onClick = { onPlan(!a.paid) }, enabled = !busy, modifier = Modifier.heightIn(min = 44.dp).testTag("account-plan")) { Text(if (a.paid) "Free" else "Paid") }
            if (a.method == "home") TextButton(onClick = onLogin, enabled = !busy, modifier = Modifier.heightIn(min = 44.dp).testTag("account-login")) { Text(if (a.auth == AccountAuth.ACCOUNT_AUTH_IN) "Sign in again" else "Log in") }
            else TextButton(onClick = onKey, enabled = !busy, modifier = Modifier.heightIn(min = 44.dp).testTag("account-key")) { Text(if (a.auth == AccountAuth.ACCOUNT_AUTH_IN) "Replace key" else "Set key") }
            TextButton(onClick = onRemove, enabled = !busy, modifier = Modifier.heightIn(min = 44.dp).testTag("account-remove")) { Text("Remove") }
        }
        if (!dflt && readOnly) Text("read only", style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
    }
}

/** The add dialog: the name, how the CLI binds an account, and for agy the warning the setting's own words carry. */
@Composable
private fun AddAccountDialog(runtime: HostRuntime, kind: String, accounts: List<Account>, onClose: (Account?) -> Unit) {
    val home = kind in homeKinds
    var name by remember(kind, accounts) { mutableStateOf(nextAccountName(accounts, kind)) }
    var paid by remember(kind) { mutableStateOf(false) }
    var busy by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf("") }
    val scope = rememberCoroutineScope()
    AlertDialog(
        onDismissRequest = { if (!busy) onClose(null) },
        title = { Text("Add a ${cliName(kind)} account") },
        text = {
            Column(Modifier.verticalScroll(rememberScrollState()), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text(
                    if (home) "It is signed in by hand, in a terminal on the host, after it is added." else "It is bound by an API key kept on the host, which you set next.",
                    style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                OutlinedTextField(name, { name = it }, Modifier.fillMaxWidth().testTag("account-name"), label = { Text("Name") }, singleLine = true)
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Checkbox(paid, { paid = it }, modifier = Modifier.testTag("account-paid"))
                    Text("Mark it paid", style = MaterialTheme.typography.bodySmall)
                }
                if (kind == "agy") Text(
                    "An agy account is signed in by hand, and agent-mesh never switches agy accounts automatically: Google treats automatic account switching as abuse and suspends accounts for it (discuss.ai.google.dev/t/185460). A second account for another project's quota is fine.",
                    Modifier.testTag("account-agy-warning"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                if (error.isNotEmpty()) Text(error, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            }
        },
        confirmButton = {
            OutlinedButton(
                onClick = {
                    if (busy || name.isBlank()) return@OutlinedButton
                    busy = true
                    error = ""
                    scope.launch {
                        try {
                            val r = runtime.awaitApi().addAccount(kind, name.trim(), paid, method = if (home) "home" else "key", provider = if (kind == "opencode") "opencode-go" else "")
                            onClose(r.account)
                        } catch (e: CancellationException) {
                            throw e
                        } catch (e: Exception) {
                            error = say(e)
                            busy = false
                        }
                    }
                },
                enabled = !busy && name.isNotBlank(), modifier = Modifier.heightIn(min = 44.dp).testTag("account-add"),
            ) { Text("Add") }
        },
        dismissButton = { TextButton(onClick = { if (!busy) onClose(null) }, Modifier.heightIn(min = 44.dp)) { Text("Cancel") } },
    )
}

/** A one-field form, for a rename: Save hands the trimmed name back. */
@Composable
private fun NameDialog(title: String, initial: String, onClose: () -> Unit, onSave: (String) -> Unit, label: String = "Account name") {
    var name by remember { mutableStateOf(initial) }
    AlertDialog(
        onDismissRequest = onClose,
        title = { Text(title) },
        text = { OutlinedTextField(name, { name = it }, Modifier.fillMaxWidth().testTag("account-name"), label = { Text(label) }, singleLine = true) },
        confirmButton = { OutlinedButton(onClick = { if (name.trim().isNotEmpty()) onSave(name.trim()) }, enabled = name.trim().isNotEmpty(), modifier = Modifier.heightIn(min = 44.dp).testTag("account-save")) { Text("Save") } },
        dismissButton = { TextButton(onClick = onClose, Modifier.heightIn(min = 44.dp)) { Text("Cancel") } },
    )
}

/** The key dialog: a password field, stored on the host and checked before it is saved; the key is never read back. */
@Composable
private fun KeyDialog(account: Account, onClose: () -> Unit, onSave: (String) -> Unit) {
    var key by remember { mutableStateOf("") }
    var error by remember { mutableStateOf("") }
    AlertDialog(
        onDismissRequest = onClose,
        title = { Text("Set the key of ${account.name}") },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text("Kept on the host and never shown again; the host checks it before saving.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                OutlinedTextField(
                    key, { key = it }, Modifier.fillMaxWidth().testTag("account-key-field"), label = { Text("API key") }, singleLine = true,
                    visualTransformation = PasswordVisualTransformation(), keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Password, autoCorrectEnabled = false),
                )
                if (account.cli == "opencode") Text("Make one at opencode.ai/auth.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                if (error.isNotEmpty()) Text(error, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            }
        },
        confirmButton = { OutlinedButton(onClick = { if (key.trim().isNotEmpty()) onSave(key.trim()) }, enabled = key.trim().isNotEmpty(), modifier = Modifier.heightIn(min = 44.dp).testTag("account-key-save")) { Text("Save key") } },
        dismissButton = { TextButton(onClick = onClose, Modifier.heightIn(min = 44.dp)) { Text("Cancel") } },
    )
}

/** The remove dialog: an account still used by agents lists them and offers to move them to the default account first. */
@Composable
private fun RemoveAccountDialog(account: Account, agents: Map<String, Agent>, onClose: () -> Unit, onRemove: (move: Boolean) -> Unit) {
    val bound = remember(account, agents) { boundAgents(agents, account) }
    AlertDialog(
        onDismissRequest = onClose,
        title = { Text("Remove ${account.name}?") },
        text = {
            Text(
                if (bound.isEmpty()) "Its login (or key) and its private folder on the host go with it. Nothing is running on it."
                else "${if (bound.size == 1) "An agent is" else "${bound.size} agents are"} bound to it: ${bound.joinToString(", ") { it.name }}. They are kept and their conversations reopen on the default account when moved.",
                style = MaterialTheme.typography.bodySmall,
            )
        },
        confirmButton = {
            if (bound.isNotEmpty()) OutlinedButton(onClick = { onRemove(true) }, Modifier.heightIn(min = 44.dp).testTag("account-remove-move")) { Text("Move them to the default account and remove") }
            else OutlinedButton(onClick = { onRemove(false) }, Modifier.heightIn(min = 44.dp).testTag("account-remove-confirm")) { Text("Remove") }
        },
        dismissButton = { TextButton(onClick = onClose, Modifier.heightIn(min = 44.dp)) { Text("Cancel") } },
    )
}
