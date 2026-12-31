package dev.agentmesh.android.ui.settings

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Checkbox
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.RadioButton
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
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.groupsOf
import dev.agentmesh.android.derive.isGroupFolder
import dev.agentmesh.android.derive.repoName
import dev.agentmesh.android.net.toJson
import dev.agentmesh.android.ui.ConfirmDialog
import dev.agentmesh.gen.agentmesh.v1.Connector
import dev.agentmesh.gen.agentmesh.v1.ConnectorAccess
import dev.agentmesh.gen.agentmesh.v1.ConnectorAccount
import dev.agentmesh.gen.agentmesh.v1.SetConnectorAccessRequest
import kotlinx.coroutines.CancellationException
import dev.agentmesh.android.lang.t

/** The rules of every project that has none of its own (`ConnectorAccess.project_id`). */
private const val OTHERS = "*"

/** An account given by its id, which no rename changes. */
private fun ref(a: ConnectorAccount) = "id:${a.id}"

internal fun projectLabel(x: ConnectorAccess) = if (x.projectId == OTHERS) t("Every other project") else if (x.here) repoName(x.path) else t("{repo} on {host}", "repo" to repoName(x.path), "host" to x.host)

/** What a rule lets a project do, in a few words. */
internal fun accessWords(x: ConnectorAccess, services: List<Connector>): String {
    val what = if (x.servicesCount == 0) t("everything") else x.servicesList.joinToString(", ") { s -> services.firstOrNull { it.service == s }?.title ?: s }
    return listOfNotNull(what, t("only reads").takeIf { x.readOnly }, t("sends mail without asking").takeIf { x.sendMail }).joinToString(", ")
}

/** One account (the desktop's `service-account.tsx`): its name, the projects whose agents may use it, and signing it in again or out. */
@Composable
internal fun ServiceAccountDialog(
    runtime: HostRuntime, account: ConnectorAccount, access: List<ConnectorAccess>, services: List<Connector>,
    onChange: (String) -> Unit, onConnect: () -> Unit, onClose: () -> Unit,
) {
    var name by remember(account.id) { mutableStateOf(account.name) }
    var rule by remember(account.id) { mutableStateOf<ConnectorAccess?>(null) }
    var adding by remember(account.id) { mutableStateOf(false) }
    var leaving by remember(account.id) { mutableStateOf(false) }
    var busy by remember(account.id) { mutableStateOf(false) }
    var error by remember(account.id) { mutableStateOf("") }
    var note by remember(account.id) { mutableStateOf("") }
    val scope = rememberCoroutineScope()
    val small = MaterialTheme.typography.bodySmall
    val dim = MaterialTheme.colorScheme.onSurfaceVariant
    val mine = services.filter { it.service in account.servicesList }
    if (adding || rule != null) {
        AccessDialog(runtime, account, mine, rule, access, onClose = { adding = false; rule = null }) { adding = false; rule = null; note = it; onChange("") }
        return
    }
    if (leaving) {
        AlertDialog(
            onDismissRequest = { if (!busy) leaving = false },
            title = { Text(if (account.connected) t("Sign {name} out?", "name" to account.name) else t("Forget {name}?", "name" to account.name)) },
            text = {
                Column {
                    Text(
                        if (account.connected) t("Agents can no longer use it, on any of your hosts. Projects that use it get an error, never another account in its place.")
                        else t("This also drops which projects may use it. A project named on no other account then uses those of every other project."),
                    )
                    if (error.isNotEmpty()) Text(error, color = MaterialTheme.colorScheme.error, style = small)
                }
            },
            confirmButton = {
                TextButton(
                    onClick = { scope.act({ busy = it }, { error = it }) { onChange(runtime.awaitApi().disconnectConnector(ref(account), !account.connected)); onClose() } },
                    Modifier.heightIn(min = 48.dp).testTag("service-disconnect-confirm"), enabled = !busy,
                ) { Text(if (account.connected) t("Sign out") else t("Forget")) }
            },
            dismissButton = { TextButton(onClick = { leaving = false }, Modifier.heightIn(min = 48.dp), enabled = !busy) { Text(t("Cancel")) } },
        )
        return
    }
    AlertDialog(
        onDismissRequest = { if (!busy) onClose() },
        title = { Text(account.address.ifEmpty { account.name }) },
        text = {
            Column(Modifier.verticalScroll(rememberScrollState()), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                Text(t("Agents name the account they act as by its short name."), style = small, color = dim)
                Input(t("Name"), name, "service-account-name") { name = it }
                TextButton(
                    onClick = { scope.act({ busy = it }, { error = it }) { runtime.awaitApi().renameConnectorAccount(ref(account), name.trim()); onChange("") } },
                    Modifier.heightIn(min = 48.dp).testTag("service-rename"), enabled = !busy && name.isNotBlank() && name.trim() != account.name,
                ) { Text(t("Rename")) }
                Text(t("Projects that may use it"), style = MaterialTheme.typography.titleSmall)
                Text(t("A project named here or on another account uses only the accounts it is named on."), style = small, color = dim)
                if (access.isEmpty()) Text(t("None yet: no agent can use this account."), style = small)
                access.forEach { x ->
                    Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
                        Column(Modifier.weight(1f)) {
                            Text(projectLabel(x), style = MaterialTheme.typography.bodyMedium)
                            Text(accessWords(x, services), style = small, color = dim)
                        }
                        TextButton(onClick = { rule = x }, Modifier.heightIn(min = 48.dp)) { Text(t("Change")) }
                    }
                }
                OutlinedButton(onClick = { adding = true }, Modifier.heightIn(min = 48.dp).testTag("service-add-project")) { Text(t("Add a project")) }
                if (note.isNotEmpty()) Text(note, style = small)
                if (error.isNotEmpty()) Text(error, color = MaterialTheme.colorScheme.error, style = small)
                Row {
                    TextButton(onClick = { error = ""; leaving = true }, Modifier.heightIn(min = 48.dp).testTag("service-sign-out")) { Text(if (account.connected) t("Sign out") else t("Forget it")) }
                    TextButton(onClick = onConnect, Modifier.heightIn(min = 48.dp).testTag("service-sign-in-again")) { Text(t("Sign in again")) }
                }
            }
        },
        confirmButton = { TextButton(onClick = onClose, Modifier.heightIn(min = 48.dp), enabled = !busy) { Text(t("Close")) } },
    )
}

/** What one project's agents may do as an account. */
@Composable
private fun AccessDialog(
    runtime: HostRuntime, account: ConnectorAccount, services: List<Connector>, rule: ConnectorAccess?, access: List<ConnectorAccess>,
    onClose: () -> Unit, onDone: (String) -> Unit,
) {
    var project by remember { mutableStateOf(rule?.projectId.orEmpty()) }
    var only by remember { mutableStateOf(rule?.servicesList?.takeIf { it.isNotEmpty() }?.toSet() ?: services.map { it.service }.toSet()) }
    var readOnly by remember { mutableStateOf(rule?.readOnly ?: false) }
    var sendMail by remember { mutableStateOf(rule?.sendMail ?: false) }
    var projects by remember { mutableStateOf<List<Pair<String, String>>?>(null) }
    var busy by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf("") }
    var confirmingRemove by remember { mutableStateOf(false) }
    val scope = rememberCoroutineScope()
    val small = MaterialTheme.typography.bodySmall
    val maySend = project.isNotEmpty() && project != OTHERS && !readOnly && "gmail" in only
    LaunchedEffect(runtime.hostId) {
        if (rule != null) return@LaunchedEffect
        try {
            val api = runtime.awaitApi()
            val groups = groupsOf(api.listSettings("projects.groups").firstOrNull()?.value?.toJson()).keys.filter { g -> access.none { it.here && isGroupFolder(it.path, g) } }.map { it to t("{name} (super project)", "name" to it) }
            projects = groups + api.listProjects().map { it.path to it.name.ifEmpty { repoName(it.path) } }.distinctBy { it.first }.filter { p -> access.none { it.here && it.path == p.first } }
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            error = say(e)
        }
    }
    fun save(remove: Boolean) = scope.act({ busy = it }, { error = it }) {
        val r = SetConnectorAccessRequest.newBuilder().setAccount(ref(account)).setReadOnly(readOnly).setSendMail(sendMail && maySend).setRemove(remove)
        if (only.size < services.size) r.addAllService(only)
        when {
            rule != null -> r.addProjectIds(rule.projectId)
            project == OTHERS -> r.otherProjects = true
            else -> r.addProject(project)
        }
        onDone(runtime.awaitApi().setConnectorAccess(r))
    }
    AlertDialog(
        onDismissRequest = { if (!busy) onClose() },
        title = { Text(rule?.let { projectLabel(it) } ?: t("Add a project")) },
        text = {
            Column(Modifier.verticalScroll(rememberScrollState())) {
                Text(t("What its agents may do as {name}.", "name" to account.name), style = small)
                if (rule == null) {
                    Text(t("A super project covers the agent that leads it. Add its repos too for their workers."), style = small)
                    Column(Modifier.heightIn(max = 220.dp).verticalScroll(rememberScrollState())) {
                        if (access.none { it.projectId == OTHERS }) Pick(t("Every other project"), project == OTHERS) { project = OTHERS }
                        projects.orEmpty().forEach { (value, label) -> Pick(label, project == value) { project = value } }
                    }
                }
                if (services.size > 1) {
                    Text(t("Services"), style = MaterialTheme.typography.titleSmall)
                    services.forEach { s -> Tick(s.title, s.service in only, "service-access-${s.service}") { on -> only = if (on) only + s.service else only - s.service } }
                }
                Tick(t("Only read"), readOnly, "service-access-read-only") { readOnly = it }
                if (maySend) Tick(t("Send new mail and replies without asking me"), sendMail, "service-access-send") { sendMail = it }
                if (maySend && sendMail) {
                    Text(
                        t("These agents read mail that strangers write, and may send mail as {name} with no yes of yours. A mail could trick one into sending something. Forwarding, deleting and sharing still wait for you.", "name" to account.name),
                        style = small, color = MaterialTheme.colorScheme.error,
                    )
                }
                if (error.isNotEmpty()) Text(error, style = small, color = MaterialTheme.colorScheme.error)
            }
        },
        confirmButton = { OutlinedButton(onClick = { save(false) }, Modifier.heightIn(min = 48.dp).testTag("service-access-save"), enabled = !busy && project.isNotEmpty() && only.isNotEmpty()) { Text(t("Save")) } },
        dismissButton = {
            Row {
                if (rule != null) TextButton(onClick = { confirmingRemove = true }, Modifier.heightIn(min = 48.dp).testTag("service-access-remove"), enabled = !busy) { Text(t("Remove")) }
                TextButton(onClick = onClose, Modifier.heightIn(min = 48.dp), enabled = !busy) { Text(t("Cancel")) }
            }
        },
    )
    if (confirmingRemove && rule != null) {
        ConfirmDialog(
            t("Remove access for {project}?", "project" to projectLabel(rule)),
            if (rule.projectId == OTHERS) {
                t("Projects with no rule of their own will no longer use “{account}”.", "account" to account.name)
            } else {
                t("Removes its rule for “{account}”. A project named on no account then uses those of every other project.", "account" to account.name)
            },
            t("Remove"),
            onConfirm = { confirmingRemove = false; save(true) },
            onDismiss = { confirmingRemove = false },
        )
    }
}

@Composable
private fun Pick(label: String, on: Boolean, pick: () -> Unit) {
    Row(Modifier.fillMaxWidth().heightIn(min = 48.dp).clickable(onClick = pick), verticalAlignment = Alignment.CenterVertically) {
        RadioButton(on, pick)
        Text(label, style = MaterialTheme.typography.bodyMedium)
    }
}

@Composable
private fun Tick(label: String, on: Boolean, tag: String, set: (Boolean) -> Unit) {
    Row(Modifier.fillMaxWidth().heightIn(min = 48.dp).clickable { set(!on) }, verticalAlignment = Alignment.CenterVertically) {
        Checkbox(on, set, Modifier.testTag(tag))
        Text(label, style = MaterialTheme.typography.bodyMedium)
    }
}
