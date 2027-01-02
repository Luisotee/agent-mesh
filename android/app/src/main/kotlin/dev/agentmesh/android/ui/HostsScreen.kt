package dev.agentmesh.android.ui

import androidx.compose.ui.text.style.TextAlign
import dev.agentmesh.android.ui.settings.SettingsGroup
import dev.agentmesh.android.ui.settings.PageRow
import dev.agentmesh.android.ui.home.WithMenu
import dev.agentmesh.android.ui.home.MenuItem
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.heightIn
import androidx.compose.material3.TextButton
import androidx.compose.material3.Button
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding

import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Checkbox
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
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
import dev.agentmesh.android.hosts.Host
import dev.agentmesh.android.hosts.UnpairResult
import dev.agentmesh.android.hosts.unpairFromHost
import dev.agentmesh.android.store.ConnState
import kotlinx.coroutines.launch
import dev.agentmesh.android.lang.t

/** What a host's row in Settings opens. */
class HostActions(val add: () -> Unit, val pair: () -> Unit, val edit: (String) -> Unit, val settings: (String) -> Unit, val log: (String) -> Unit, val browser: (String) -> Unit, val accounts: (String) -> Unit = {}, val pairDevice: (String) -> Unit = {})

/** Settings' first group: the paired hosts, each with its settings and log, and the ways to one more. */
@Composable
fun HostsGroup(a: HostActions) {
    val container = LocalContainer.current
    val hosts by container.hosts.hosts.collectAsStateWithLifecycleCompat()
    val runtimes by container.runtimes.collectAsStateWithLifecycleCompat()
    var removing by remember { mutableStateOf<Host?>(null) }
    SettingsGroup(t("Hosts")) {
        hosts.forEach { h -> HostRow(h, runtimes[h.id], a) { removing = h } }
        PageRow(Lucide.QrCode, t("Pair with a host"), Modifier.testTag("pair-host"), onClick = a.pair)
        PageRow(Lucide.Plus, t("Add a host by its address"), Modifier.testTag("add-host"), onClick = a.add)
    }
    removing?.let { h ->
        val runtime = runtimes[h.id]
        val state by (runtime?.state ?: remember { kotlinx.coroutines.flow.MutableStateFlow(dev.agentmesh.android.store.HostState()) }).collectAsStateWithLifecycleCompat()
        val ready = runtime != null && state.conn is ConnState.Ready
        RemoveHostDialog(
            hostName = h.name,
            canUnpair = ready,
            unpair = { retry -> unpairFromHost(runtime?.api(), afterFailedTry = retry) },
            onRemove = { container.hosts.remove(h.id); container.prefs.forgetHost(h.id); removing = null },
            onDismiss = { removing = null },
        )
    }
}

/**
 * Removing a host: the app forgets it and its token, and, when connected, can first ask the host to revoke this
 * device's pairing (`RevokeSelf`), so the token doesn't stay valid there. A failed call leaves the choice to the user:
 * try again (which only retries the unpair, and waits for a connection), or remove only here (the host's owner then
 * revokes the device with `mesh revoke-device`): the host is never forgotten without one of those two being chosen.
 */
@Composable
fun RemoveHostDialog(hostName: String, canUnpair: Boolean, unpair: suspend (afterFailedTry: Boolean) -> UnpairResult, onRemove: () -> Unit, onDismiss: () -> Unit) {
    val scope = rememberCoroutineScope()
    // Ticked by default: it only counts while the host is connected, so a connection that comes up with the dialog open is covered.
    var alsoUnpair by remember { mutableStateOf(true) }
    var busy by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf<String?>(null) }
    AlertDialog(
        onDismissRequest = { if (!busy) onDismiss() },
        title = { Text(t("Remove {host}?", "host" to hostName)) },
        text = {
            Column {
                Text(t("The app forgets this host and its token. The host and its agents are untouched."))
                if (error != null) {
                    // After a failure the choice is "Try again" or "Remove here only": no box to untick.
                    if (!canUnpair) Text(t("Waiting for the host to be reachable again."), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, modifier = Modifier.padding(top = 8.dp))
                } else if (canUnpair) {
                    Row(Modifier.clickable(enabled = !busy) { alsoUnpair = !alsoUnpair }, verticalAlignment = Alignment.CenterVertically) {
                        Checkbox(alsoUnpair, { alsoUnpair = it }, enabled = !busy, modifier = Modifier.testTag("also-unpair"))
                        Text(t("Also unpair this phone from the host"))
                    }
                } else {
                    Text(
                        t("The host isn't reachable, so this phone's token stays valid on it until its owner revokes the device (mesh revoke-device)."),
                        style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, modifier = Modifier.padding(top = 8.dp),
                    )
                }
                error?.let { Text(t("Couldn't unpair: {error}", "error" to it), color = MaterialTheme.colorScheme.error, modifier = Modifier.padding(top = 8.dp).testTag("unpair-error")) }
            }
        },
        confirmButton = {
            val retry = error != null
            TextButton(enabled = !busy && (!retry || canUnpair), onClick = {
                // Only a first try may remove without unpairing (box unticked, or no connection): a retry never does.
                if (!retry && !(canUnpair && alsoUnpair)) return@TextButton onRemove()
                busy = true
                scope.launch {
                    // The error stays until the host is unpaired, so the choices of a failed try stay on screen while a retry runs.
                    when (val r = unpair(retry)) {
                        UnpairResult.Done -> onRemove()
                        is UnpairResult.Failed -> { busy = false; error = r.message }
                    }
                }
            }) { Text(if (retry) t("Try again") else t("Remove")) }
        },
        dismissButton = {
            Row {
                if (error != null) TextButton(enabled = !busy, onClick = onRemove) { Text(t("Remove here only")) }
                TextButton(enabled = !busy, onClick = onDismiss) { Text(t("Cancel")) }
            }
        },
    )
}

@Composable
internal fun EmptyHosts(modifier: Modifier, recovered: Boolean, onAdd: () -> Unit, onPair: () -> Unit) {
    Column(modifier.fillMaxSize().padding(32.dp), verticalArrangement = Arrangement.Center, horizontalAlignment = Alignment.CenterHorizontally) {
        Text(t("Connect to your computer"), style = MaterialTheme.typography.headlineSmall, textAlign = TextAlign.Center)
        Text(t("Coding agents run on your computer. From this phone you follow them and answer them."), Modifier.padding(top = 12.dp), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant, textAlign = TextAlign.Center)
        Text(t("On your computer, open agent-mesh and choose Phone."), Modifier.padding(top = 16.dp), style = MaterialTheme.typography.bodyLarge, textAlign = TextAlign.Center)
        Text(t("No window there? Run mesh pair in a terminal."), Modifier.padding(top = 4.dp, bottom = 20.dp), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, textAlign = TextAlign.Center)
        if (recovered) Text(t("The saved host list couldn't be read, so it was set aside (hosts.json.bad in the app's files). Add your hosts again."), color = MaterialTheme.colorScheme.error, modifier = Modifier.padding(bottom = 12.dp))
        Button(onClick = onPair, modifier = Modifier.heightIn(min = 52.dp).testTag("pair-host")) { Text(t("Continue")) }
        TextButton(onClick = onAdd) { Text(t("Add by address")) }
    }
}

@Composable
private fun HostRow(host: Host, runtime: HostRuntime?, a: HostActions, onRemove: () -> Unit) {
    val state by (runtime?.state ?: remember { kotlinx.coroutines.flow.MutableStateFlow(dev.agentmesh.android.store.HostState()) }).collectAsStateWithLifecycleCompat()
    val now = rememberNowMs(state.conn is ConnState.Reconnecting)
    Row(Modifier.fillMaxWidth().heightIn(min = 64.dp).clickable { a.settings(host.id) }.padding(start = 18.dp, end = 4.dp, top = 8.dp, bottom = 8.dp).testTag("host-${host.name}"), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(16.dp)) {
        Icon(Lucide.Server, null, Modifier.size(20.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant)
        Column(Modifier.weight(1f)) {
            Text(host.name, style = MaterialTheme.typography.bodyLarge)
            val ready = state.conn is ConnState.Ready
            Text(
                if (!ready) connSentence(state.conn, now) else if (!state.synced) t("Syncing") else host.routes.firstOrNull()?.let(::routeLabel).orEmpty(),
                style = MaterialTheme.typography.bodyMedium, color = if (ready || state.conn is ConnState.Connecting) MaterialTheme.colorScheme.onSurfaceVariant else stateColors.failed,
            )
        }
        WithMenu({ d ->
            if (canPairDevice(state.conn)) MenuItem(t("Pair a device"), Lucide.Smartphone, tag = "pair-device") { d(); a.pairDevice(host.id) }
            if (canSignInBrowser(state.conn)) MenuItem(t("Sign in a browser"), Lucide.Globe) { d(); a.browser(host.id) }
            MenuItem(t("Connection log"), Lucide.List) { d(); a.log(host.id) }
            MenuItem(t("Edit the address"), Lucide.Pencil) { d(); a.edit(host.id) }
            MenuItem(t("Remove…"), Lucide.Trash) { d(); onRemove() }
        }) { open -> IconButton(open, Modifier.size(48.dp).testTag("host-menu")) { Icon(Lucide.Ellipsis, t("More for {host}", "host" to host.name), Modifier.size(20.dp)) } }
    }
}
