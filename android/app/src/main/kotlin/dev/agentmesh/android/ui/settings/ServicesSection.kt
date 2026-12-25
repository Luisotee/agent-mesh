package dev.agentmesh.android.ui.settings

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Checkbox
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.input.VisualTransformation
import androidx.compose.ui.unit.dp
import com.google.protobuf.Value
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.ui.SectionHeader
import dev.agentmesh.android.ui.SkeletonLines
import dev.agentmesh.gen.agentmesh.v1.ConnectorRequest
import dev.agentmesh.gen.agentmesh.v1.ListConnectorsResponse
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import dev.agentmesh.android.lang.t

private const val HOW_TO = "https://github.com/Luisotee/agent-mesh/blob/main/docs/configuration.md#connected-services"

private fun accountName(provider: String) = when (provider) {
    "google" -> "Google" // lang:ok a product name
    "todoist" -> "Todoist" // lang:ok a product name
    else -> provider
}

/** Runs [block], handing its failure to [failed]; [busy] is true meanwhile. */
internal fun CoroutineScope.act(busy: (Boolean) -> Unit, failed: (String) -> Unit, block: suspend () -> Unit) = launch {
    busy(true)
    failed("")
    try {
        block()
    } catch (e: CancellationException) {
        throw e
    } catch (e: Exception) {
        failed(say(e))
    } finally {
        busy(false)
    }
}

/**
 * The user's connected services (the desktop's `services-panel.tsx`, `mesh connector`): the accounts agents of every CLI may
 * use, each with the projects that use it, and the calls that wait for the user, each shown whole. The sign-in stays on the knowledge home, never in this app.
 */
@Composable
internal fun ServicesSection(runtime: HostRuntime, canAct: Boolean) {
    var list by remember(runtime.hostId) { mutableStateOf<ListConnectorsResponse?>(null) }
    var requests by remember(runtime.hostId) { mutableStateOf<List<ConnectorRequest>>(emptyList()) }
    var error by remember(runtime.hostId) { mutableStateOf("") }
    var note by remember(runtime.hostId) { mutableStateOf("") }
    var again by remember { mutableIntStateOf(0) }
    var connecting by remember { mutableStateOf<Connecting?>(null) }
    var open by remember(runtime.hostId) { mutableStateOf<String?>(null) }
    val scope = rememberCoroutineScope()
    val services = list?.connectorsList.orEmpty()
    val accounts = list?.accountsList.orEmpty()
    val access = list?.accessList.orEmpty()
    var leaving by remember { mutableStateOf<String?>(null) }
    LaunchedEffect(runtime.hostId, canAct, again) {
        while (true) {
            // The two are read apart: what waits is on this host, and shows even when the home does not answer.
            if (canAct) {
                try {
                    requests = runtime.awaitApi().listConnectorRequests()
                } catch (e: CancellationException) {
                    throw e
                } catch (e: Exception) {
                    // The services below say what is wrong.
                }
            }
            try {
                list = runtime.awaitApi().listConnectors()
                error = ""
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                error = say(e)
            }
            delay(15_000)
        }
    }
    val dim = MaterialTheme.colorScheme.onSurfaceVariant
    Column(Modifier.fillMaxWidth().testTag("services")) {
        if (requests.isNotEmpty()) {
            SectionHeader(t("Waiting for your approval ({n})", "n" to requests.size))
            requests.forEach { q ->
                val service = services.firstOrNull { it.service == q.service }?.title ?: q.service
                WaitingCall(runtime, q, if (q.account.isEmpty()) service else t("{service} as {account}", "service" to service, "account" to q.account)) { note = it; again++ }
            }
        }
        SectionHeader(t("Connected services"))
        Text(
            t("Agents on any CLI may read them and draft in them. Sending, sharing, inviting and deleting wait for you here."),
            Modifier.padding(horizontal = 20.dp, vertical = 4.dp), style = MaterialTheme.typography.bodySmall, color = dim,
        )
        if (note.isNotEmpty()) Text(note, Modifier.padding(horizontal = 20.dp, vertical = 4.dp).testTag("services-note"), style = MaterialTheme.typography.bodySmall)
        if (error.isNotEmpty()) Text(error, Modifier.padding(horizontal = 20.dp, vertical = 4.dp).testTag("services-error"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error)
        if (list == null && error.isEmpty()) SkeletonLines(t("Reading the services"), Modifier.padding(16.dp), lines = 2)
        services.groupBy { it.provider }.forEach { (provider, mine) ->
            val signed = accounts.filter { it.provider == provider }
            if (signed.isNotEmpty()) {
                Row(Modifier.fillMaxWidth().padding(start = 16.dp).testTag("service-account-$provider"), verticalAlignment = Alignment.CenterVertically) {
                    Text(accountName(provider), Modifier.weight(1f), style = MaterialTheme.typography.titleSmall)
                    if (canAct) TextButton(onClick = { note = ""; connecting = Connecting(provider, another = true) }, Modifier.heightIn(min = 48.dp).testTag("service-add-$provider")) { Text(t("Add another account")) }
                }
                signed.forEach { a ->
                    val rules = access.filter { it.accountId == a.id }
                    val off = mine.filter { it.service !in a.servicesList }
                    Row(Modifier.fillMaxWidth().padding(start = 16.dp).testTag("service-signed-${a.id}"), verticalAlignment = Alignment.CenterVertically) {
                        Column(Modifier.weight(1f).padding(vertical = 4.dp)) {
                            Text(a.name, style = MaterialTheme.typography.bodyMedium)
                            if (a.address.isNotEmpty()) Text(a.address, style = MaterialTheme.typography.bodySmall, color = dim)
                            if (a.broken.isNotEmpty()) Text(t("Not working: {why}", "why" to a.broken), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error)
                            if (off.isNotEmpty()) Text(t("Not allowed at the sign-in: {services}", "services" to off.joinToString(", ") { it.title }), style = MaterialTheme.typography.bodySmall, color = dim)
                            rules.forEach { Text("${projectLabel(it)}: ${accessWords(it, services)}", style = MaterialTheme.typography.bodySmall, color = dim) }
                            if (rules.isEmpty() && canAct) Text(t("No project may use it yet."), style = MaterialTheme.typography.bodySmall)
                        }
                        if (canAct) TextButton(onClick = { note = ""; open = a.id }, Modifier.heightIn(min = 48.dp).testTag("service-manage-${a.id}")) { Text(t("Manage")) }
                    }
                }
                return@forEach
            }
            val on = mine.filter { it.connected }
            val broken = on.firstOrNull { it.broken.isNotEmpty() }?.broken.orEmpty()
            val account = on.firstOrNull { it.account.isNotEmpty() }?.account.orEmpty()
            Row(Modifier.fillMaxWidth().padding(start = 16.dp).testTag("service-account-$provider"), verticalAlignment = Alignment.CenterVertically) {
                Column(Modifier.weight(1f).padding(vertical = 8.dp)) {
                    Text(accountName(provider), style = MaterialTheme.typography.bodyMedium)
                    if (account.isNotEmpty()) Text(account, style = MaterialTheme.typography.bodySmall, color = dim)
                    if (broken.isNotEmpty()) Text(t("Not working: {why}", "why" to broken), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error)
                    Text(
                        mine.joinToString(", ") { if (on.isEmpty() || it.connected) it.title else t("{service} (not allowed)", "service" to it.title) },
                        style = MaterialTheme.typography.labelMedium, color = dim,
                    )
                }
                if (canAct && (on.size < mine.size || broken.isNotEmpty())) {
                    TextButton(onClick = { note = ""; connecting = Connecting(provider) }, Modifier.heightIn(min = 48.dp).testTag("service-connect-$provider")) { Text(if (on.isEmpty()) t("Connect") else t("Connect again")) }
                }
                if (canAct && on.isNotEmpty()) TextButton(onClick = { leaving = provider }, Modifier.heightIn(min = 48.dp).testTag("service-disconnect-$provider")) { Text(t("Disconnect")) }
            }
        }
        if (canAct && accounts.isNotEmpty()) {
            Row(Modifier.fillMaxWidth().padding(horizontal = 8.dp, vertical = 8.dp), verticalAlignment = Alignment.CenterVertically) {
                Checkbox(
                    list?.replaceClaude == true,
                    { on -> scope.act({}, { error = it }) { runtime.awaitApi().setSetting("connectors.replace_claude", Value.newBuilder().setBoolValue(on).build()); again++ } },
                    Modifier.testTag("service-replace-claude"),
                )
                Column(Modifier.weight(1f)) {
                    Text(t("Use these instead of Claude's own connectors"), style = MaterialTheme.typography.bodyMedium)
                    Text(t("Claude's own use the account you gave claude.ai, in every project, and don't wait for your yes. Running agents change when they next start."), style = MaterialTheme.typography.bodySmall, color = dim)
                }
            }
        }
    }
    connecting?.let { c ->
        ConnectServiceDialog(runtime, c) { id, said ->
            connecting = null
            if (said.isNotEmpty()) note = said
            if (id.isNotEmpty() && c.another) open = id
            again++
        }
    }
    accounts.firstOrNull { it.id == open }?.takeIf { connecting == null }?.let { a ->
        ServiceAccountDialog(
            runtime, a, access.filter { it.accountId == a.id }, services,
            onChange = { note = it; again++ },
            onConnect = { connecting = Connecting(a.provider, name = a.name, signedOut = !a.connected) },
            onClose = { open = null },
        )
    }
    leaving?.let { p -> DisconnectServiceDialog(runtime, p, onClose = { leaving = null }) { leaving = null; note = it; again++ } }
}

/** A sign-in to start: of a service's first account, of the account called [name] again ([signedOut]: its Google client is gone too), or of [another] one. */
private data class Connecting(val provider: String, val name: String = "", val another: Boolean = false, val signedOut: Boolean = false)

/** One call that waits: all of what it would do, as the host froze it. */
@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun WaitingCall(runtime: HostRuntime, q: ConnectorRequest, title: String, onDone: (String) -> Unit) {
    var busy by remember(q.id) { mutableStateOf(false) }
    var error by remember(q.id) { mutableStateOf("") }
    val scope = rememberCoroutineScope()
    val dim = MaterialTheme.colorScheme.onSurfaceVariant
    fun decide(decline: Boolean = false, forAgent: Boolean = false) {
        scope.act({ busy = it }, { error = it }) { onDone(runtime.awaitApi().decideConnectorRequest(q.id, decline, forAgent)) }
    }
    Column(Modifier.fillMaxWidth().padding(horizontal = 20.dp, vertical = 8.dp).testTag("service-request-${q.id}")) {
        Text("$title: ${q.tool.replace('_', ' ').replace('-', ' ')}", style = MaterialTheme.typography.bodyMedium)
        Text("${q.agentName}: ${q.why}", style = MaterialTheme.typography.bodySmall, color = dim)
        Text(t("It waits since {when}.", "when" to q.reason), style = MaterialTheme.typography.bodySmall, color = dim)
        Surface(Modifier.fillMaxWidth().padding(vertical = 8.dp), color = MaterialTheme.colorScheme.surfaceVariant, shape = MaterialTheme.shapes.small) {
            SelectionContainer { Text(q.preview, Modifier.padding(8.dp).testTag("service-preview-${q.id}"), style = MaterialTheme.typography.bodySmall) }
        }
        if (error.isNotEmpty()) Text(error, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error)
        FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            OutlinedButton(onClick = { decide() }, Modifier.heightIn(min = 48.dp).testTag("service-approve-${q.id}"), enabled = !busy) { Text(t("Approve once")) }
            if (q.oneFile) OutlinedButton(onClick = { decide(forAgent = true) }, Modifier.heightIn(min = 48.dp).testTag("service-approve-file-${q.id}"), enabled = !busy) { Text(t("Approve, and let it keep editing this file")) }
            TextButton(onClick = { decide(decline = true) }, Modifier.heightIn(min = 48.dp).testTag("service-decline-${q.id}"), enabled = !busy) { Text(t("Decline")) }
        }
    }
}

@Composable
private fun DisconnectServiceDialog(runtime: HostRuntime, provider: String, onClose: () -> Unit, onDone: (String) -> Unit) {
    var busy by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf("") }
    val scope = rememberCoroutineScope()
    AlertDialog(
        onDismissRequest = { if (!busy) onClose() },
        title = { Text(t("Disconnect {provider}?", "provider" to accountName(provider))) },
        text = {
            Column {
                Text(t("Agents can no longer use its services, on any of your hosts. You can sign in again later."))
                if (error.isNotEmpty()) Text(error, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            }
        },
        confirmButton = {
            TextButton(onClick = { scope.act({ busy = it }, { error = it }) { onDone(runtime.awaitApi().disconnectConnector(provider)) } }, Modifier.heightIn(min = 48.dp).testTag("service-disconnect-confirm"), enabled = !busy) { Text(t("Disconnect")) }
        },
        dismissButton = { TextButton(onClick = onClose, Modifier.heightIn(min = 48.dp), enabled = !busy) { Text(t("Cancel")) } },
    )
}

/**
 * The sign-in: Google first asks for the client of the user's own project, then the browser opens. The phone's browser is not
 * on the host, so it ends on a page that does not load: its address, pasted here, finishes the sign-in.
 */
@Composable
private fun ConnectServiceDialog(runtime: HostRuntime, what: Connecting, onDone: (account: String, note: String) -> Unit) {
    val provider = what.provider
    val onClose = { onDone("", "") }
    var called by remember { mutableStateOf("") }
    // Held in memory only (never in saved state): the secret is the user's.
    var clientId by remember { mutableStateOf("") }
    var secret by remember { mutableStateOf("") }
    var login by remember { mutableStateOf<Pair<String, String>?>(null) }
    var back by remember { mutableStateOf("") }
    var busy by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf("") }
    val scope = rememberCoroutineScope()
    val uri = LocalUriHandler.current
    val small = MaterialTheme.typography.bodySmall
    val started = login
    AlertDialog(
        onDismissRequest = { if (!busy && login == null) onClose() },
        title = { Text(if (what.name.isNotEmpty()) t("Sign {name} in again", "name" to what.name) else if (what.another) t("Connect another {provider} account", "provider" to accountName(provider)) else t("Connect {provider}", "provider" to accountName(provider))) },
        text = {
            Column(Modifier.verticalScroll(rememberScrollState()), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                if (started == null) {
                    Text(t("You sign in once. The sign-in is kept encrypted on your host, and no agent sees it."), style = small)
                    if (what.another) Input(t("Name, such as work"), called, "service-name") { called = it }
                    if (provider == "google") {
                        Text(
                            t("Google needs a client of a project of your own, free and without billing.") + " " +
                                if (what.another) t("It works only for the account that made it, so this account needs its own.") else if (what.signedOut) t("Signing out dropped the one you gave before.") else t("Leave both empty to use the one you gave before."),
                            style = small,
                        )
                        TextButton(onClick = { uri.openUri(HOW_TO) }, Modifier.heightIn(min = 48.dp)) { Text(t("How to make one")) }
                        Input(t("Client ID"), clientId, "service-client-id") { clientId = it }
                        Input(t("Client secret"), secret, "service-client-secret", password = true) { secret = it }
                    }
                } else {
                    Text(t("Sign in within ten minutes in the page that opened. It ends on a page that does not load: copy that page's whole address and paste it here."), style = small)
                    TextButton(onClick = { uri.openUri(started.second) }, Modifier.heightIn(min = 48.dp)) { Text(t("Open the page again")) }
                    Input(t("Address of the last page"), back, "service-back") { back = it }
                }
                if (error.isNotEmpty()) Text(error, Modifier.testTag("service-connect-error"), color = MaterialTheme.colorScheme.error, style = small)
            }
        },
        confirmButton = {
            if (started == null) {
                OutlinedButton(
                    onClick = {
                        scope.act({ busy = it }, { error = it }) {
                            val r = runtime.awaitApi().connectConnector(provider, clientId.trim(), secret.trim(), what.name.ifEmpty { called.trim() })
                            secret = ""
                            login = r
                            uri.openUri(r.second)
                        }
                    },
                    Modifier.heightIn(min = 48.dp).testTag("service-sign-in"), enabled = !busy && clientId.isBlank() == secret.isBlank() && (!what.another || called.isNotBlank()) && (!(what.another || what.signedOut) || provider != "google" || clientId.isNotBlank()),
                ) { Text(t("Sign in")) }
            } else {
                OutlinedButton(
                    onClick = { scope.act({ busy = it }, { error = it }) { val r = runtime.awaitApi().finishConnector(started.first, back.trim()); onDone(r.account.id, r.note) } },
                    Modifier.heightIn(min = 48.dp).testTag("service-finish"), enabled = !busy && back.isNotBlank(),
                ) { Text(t("Finish")) }
            }
        },
        dismissButton = { TextButton(onClick = onClose, Modifier.heightIn(min = 48.dp), enabled = !busy) { Text(if (started == null) t("Cancel") else t("Close")) } },
    )
}

@Composable
internal fun Input(label: String, value: String, tag: String, password: Boolean = false, onChange: (String) -> Unit) {
    OutlinedTextField(
        value, onChange, Modifier.fillMaxWidth().testTag(tag), label = { Text(label) }, singleLine = true,
        visualTransformation = if (password) PasswordVisualTransformation() else VisualTransformation.None,
        keyboardOptions = KeyboardOptions(keyboardType = if (password) KeyboardType.Password else KeyboardType.Uri, autoCorrectEnabled = false),
    )
}
