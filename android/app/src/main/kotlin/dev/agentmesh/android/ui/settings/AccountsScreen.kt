package dev.agentmesh.android.ui.settings

import dev.agentmesh.android.lang.tn
import dev.agentmesh.android.ui.home.WithMenu
import dev.agentmesh.android.ui.home.MenuItem
import dev.agentmesh.android.ui.Lucide
import androidx.compose.material3.IconButton
import androidx.compose.material3.Icon
import androidx.compose.foundation.layout.size
import dev.agentmesh.android.ui.PageBar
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
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Checkbox
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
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
import dev.agentmesh.android.lang.t

/** The CLIs that are signed in by hand in their own home; the rest are bound by an API key. */
private val homeKinds = listOf("claude", "agy", "copilot", "codex")

/**
 * The host's accounts (the same as `mesh accounts`): one section per installed CLI, the user's own login first and the
 * added accounts in pick order. An account is added, renamed, moved, marked paid or free, logged in by hand or keyed, and
 * removed here; the daemon refuses what it can't bind, and its refusal is shown as it came.
 */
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
        PageBar(t("Accounts"), onBack)
    }) { pad ->
        LazyColumn(Modifier.inScaffold(pad).fillMaxSize().testTag("accounts")) {
            if (error.isNotEmpty()) item(key = "error") {
                Text(error, Modifier.padding(16.dp).testTag("accounts-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            }
            if (loading && accounts.isEmpty() && error.isEmpty()) item(key = "loading") { SkeletonLines(t("Reading the accounts"), Modifier.padding(16.dp), lines = 3) }
            if (!loading && groups.isEmpty() && error.isEmpty()) item(key = "empty") {
                Text(t("The host has no CLI that accounts can be added to yet."), Modifier.padding(16.dp), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            groups.forEach { (kind, rows) ->
                item(key = "h:$kind") {
                    SectionHeader(cliName(kind), trailing = {
                        if (!readOnly) OutlinedButton(onClick = { adding = kind }, Modifier.heightIn(min = 48.dp).testTag("account-add-$kind")) { Text(t("Add account")) }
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
            title = t("Rename {name}", "name" to a.name),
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
    val out = a.auth == AccountAuth.ACCOUNT_AUTH_OUT
    Row(Modifier.fillMaxWidth().padding(start = 20.dp, end = 4.dp, top = 8.dp, bottom = 8.dp).testTag("account-${a.cli}-${a.id.ifEmpty { "default" }}"), verticalAlignment = Alignment.CenterVertically) {
        Column(Modifier.weight(1f)) {
            Text(if (dflt) t("Your own login") else a.name, style = MaterialTheme.typography.bodyLarge)
            Text(
                buildList {
                    add(methodLabel(a.method) + if (a.provider.isNotEmpty()) " (${a.provider})" else "")
                    if (!dflt) add(if (a.paid) t("paid") else t("free"))
                    authLabel(a).takeIf { it.isNotEmpty() }?.let { add(it) }
                    if (a.inUse > 0) add(tn("{n} agent using it", "{n} agents using it", a.inUse))
                }.joinToString(", "),
                style = MaterialTheme.typography.bodyMedium, color = if (out) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
        if (dflt || readOnly) return@Row
        val home = a.method == "home"
        // Signed out, the way in is a button of its own; everything else is in the menu.
        if (out) TextButton(onClick = if (home) onLogin else onKey, enabled = !busy, modifier = Modifier.heightIn(min = 48.dp).testTag(if (home) "account-login" else "account-key")) { Text(if (home) t("Sign in") else t("Set key")) }
        WithMenu({ d ->
            if (!out) MenuItem(if (home) t("Sign in again") else t("Replace the key"), if (home) Lucide.LogIn else Lucide.KeyRound, enabled = !busy) { d(); if (home) onLogin() else onKey() }
            MenuItem(t("Rename"), Lucide.Pencil, enabled = !busy) { d(); onRename() }
            MenuItem(if (a.paid) t("Mark it free") else t("Mark it paid"), Lucide.Coins, enabled = !busy) { d(); onPlan(!a.paid) }
            MenuItem(t("Use it earlier"), Lucide.ArrowUp, enabled = !busy && place > 0) { d(); onMove(-1) }
            MenuItem(t("Use it later"), Lucide.ArrowDown, enabled = !busy && place >= 0 && place < count - 1) { d(); onMove(1) }
            MenuItem(t("Remove…"), Lucide.Trash, enabled = !busy) { d(); onRemove() }
        }) { open -> IconButton(open, Modifier.size(48.dp).testTag("account-more")) { Icon(Lucide.Ellipsis, t("More for {name}", "name" to a.name), Modifier.size(20.dp)) } }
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
        title = { Text(t("Add a {cli} account", "cli" to cliName(kind))) },
        text = {
            Column(Modifier.verticalScroll(rememberScrollState()), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text(
                    if (home) t("It is signed in by hand, in a terminal on the host, after it is added.") else t("It is bound by an API key kept on the host, which you set next."),
                    style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                OutlinedTextField(name, { name = it }, Modifier.fillMaxWidth().testTag("account-name"), label = { Text(t("Name")) }, singleLine = true)
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Checkbox(paid, { paid = it }, modifier = Modifier.testTag("account-paid"))
                    Text(t("Mark it paid"), style = MaterialTheme.typography.bodySmall)
                }
                if (kind == "agy") Text(
                    t("An Antigravity account is signed in by hand, and agent-mesh never switches Antigravity accounts automatically: Google treats automatic account switching as abuse and suspends accounts for it (discuss.ai.google.dev/t/185460). A second account for another project's quota is fine."),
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
                enabled = !busy && name.isNotBlank(), modifier = Modifier.heightIn(min = 48.dp).testTag("account-add"),
            ) { Text(t("Add")) }
        },
        dismissButton = { TextButton(onClick = { if (!busy) onClose(null) }, Modifier.heightIn(min = 48.dp)) { Text(t("Cancel")) } },
    )
}

/** A one-field form, for a rename: Save hands the trimmed name back. */
@Composable
private fun NameDialog(title: String, initial: String, onClose: () -> Unit, onSave: (String) -> Unit, label: String = t("Account name")) {
    var name by remember { mutableStateOf(initial) }
    AlertDialog(
        onDismissRequest = onClose,
        title = { Text(title) },
        text = { OutlinedTextField(name, { name = it }, Modifier.fillMaxWidth().testTag("account-name"), label = { Text(label) }, singleLine = true) },
        confirmButton = { OutlinedButton(onClick = { if (name.trim().isNotEmpty()) onSave(name.trim()) }, enabled = name.trim().isNotEmpty(), modifier = Modifier.heightIn(min = 48.dp).testTag("account-save")) { Text(t("Save")) } },
        dismissButton = { TextButton(onClick = onClose, Modifier.heightIn(min = 48.dp)) { Text(t("Cancel")) } },
    )
}

/** The key dialog: a password field, stored on the host and checked before it is saved; the key is never read back. */
@Composable
private fun KeyDialog(account: Account, onClose: () -> Unit, onSave: (String) -> Unit) {
    var key by remember { mutableStateOf("") }
    var error by remember { mutableStateOf("") }
    AlertDialog(
        onDismissRequest = onClose,
        title = { Text(t("Set the key of {name}", "name" to account.name)) },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text(t("Kept on the host and never shown again; the host checks it before saving."), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                OutlinedTextField(
                    key, { key = it }, Modifier.fillMaxWidth().testTag("account-key-field"), label = { Text(t("API key")) }, singleLine = true,
                    visualTransformation = PasswordVisualTransformation(), keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Password, autoCorrectEnabled = false),
                )
                if (account.cli == "opencode") Text(t("Make one at opencode.ai/auth."), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                if (error.isNotEmpty()) Text(error, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            }
        },
        confirmButton = { OutlinedButton(onClick = { if (key.trim().isNotEmpty()) onSave(key.trim()) }, enabled = key.trim().isNotEmpty(), modifier = Modifier.heightIn(min = 48.dp).testTag("account-key-save")) { Text(t("Save key")) } },
        dismissButton = { TextButton(onClick = onClose, Modifier.heightIn(min = 48.dp)) { Text(t("Cancel")) } },
    )
}

/** The remove dialog: an account still used by agents lists them and offers to move them to the default account first. */
@Composable
private fun RemoveAccountDialog(account: Account, agents: Map<String, Agent>, onClose: () -> Unit, onRemove: (move: Boolean) -> Unit) {
    val bound = remember(account, agents) { boundAgents(agents, account) }
    AlertDialog(
        onDismissRequest = onClose,
        title = { Text(t("Remove {name}?", "name" to account.name)) },
        text = {
            Text(
                if (bound.isEmpty()) t("Its login (or key) and its private folder on the host go with it. Nothing is running on it.")
                else tn("An agent is bound to it: {names}. They are kept and their conversations reopen on the default account when moved.", "{n} agents are bound to it: {names}. They are kept and their conversations reopen on the default account when moved.", bound.size, "names" to bound.joinToString(", ") { it.name }),
                style = MaterialTheme.typography.bodySmall,
            )
        },
        confirmButton = {
            if (bound.isNotEmpty()) OutlinedButton(onClick = { onRemove(true) }, Modifier.heightIn(min = 48.dp).testTag("account-remove-move")) { Text(t("Move them to the default account and remove")) }
            else OutlinedButton(onClick = { onRemove(false) }, Modifier.heightIn(min = 48.dp).testTag("account-remove-confirm")) { Text(t("Remove")) }
        },
        dismissButton = { TextButton(onClick = onClose, Modifier.heightIn(min = 48.dp)) { Text(t("Cancel")) } },
    )
}
