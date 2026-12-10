package dev.agentmesh.android.ui

import android.Manifest
import android.content.pm.PackageManager
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Switch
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
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.unit.dp
import androidx.core.content.ContextCompat
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.pair.BrowserCode
import dev.agentmesh.android.pair.QrScanner
import dev.agentmesh.android.store.ConnState
import dev.agentmesh.gen.agentmesh.v1.ActorClass
import dev.agentmesh.gen.agentmesh.v1.PairBrowserResponse
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch

/** Whether this phone may sign a browser in to the host: a full device (not read-only) of a host with a relay. */
fun canSignInBrowser(conn: ConnState): Boolean =
    conn is ConnState.Ready && conn.hello.actor.class_ == ActorClass.ACTOR_CLASS_DEVICE && "relay" in conn.hello.capabilitiesList

/** The hosted relay's HTTP/WebSocket address (daemon/internal/relay/hosted.go): a host on another relay needs its own page. */
private const val HOSTED_RELAY_URL = "https://relay.agent-mesh.luisotee.com"

private fun normRelay(r: String) = r.trim().trimEnd('/').lowercase()

/**
 * Sign in a browser (the hosted web client, docs/relay.md "Pairing drops"): show a code the browser enters or scans,
 * or approve the code a browser shows (scanned, typed, or opened as an `agentmesh://browser` link). Approving gives
 * that browser this phone's access to the host, which is what device-code phishing abuses: the screen says so, and a
 * dialog asks again before anything is sent. With [hostId] null (a link opened from outside) the user picks the host.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun BrowserSignInScreen(hostId: String?, onBack: () -> Unit) {
    val container = LocalContainer.current
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val runtimes by container.runtimes.collectAsStateWithLifecycleCompat()
    val hosts by container.hosts.hosts.collectAsStateWithLifecycleCompat()
    var picked by remember { mutableStateOf(hostId) }
    val runtime = picked?.let { runtimes[it] }
    val state by (runtime?.state ?: remember { kotlinx.coroutines.flow.MutableStateFlow(dev.agentmesh.android.store.HostState()) }).collectAsStateWithLifecycleCompat()
    val hostName = hosts.firstOrNull { it.id == picked }?.name ?: "the host"

    var readOnly by remember { mutableStateOf(false) }
    var shown by remember { mutableStateOf<PairBrowserResponse?>(null) }
    var text by remember { mutableStateOf("") }
    var confirm by remember { mutableStateOf<BrowserCode?>(null) }
    var approved by remember { mutableStateOf<String?>(null) }
    var busy by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf<String?>(null) }
    var scanning by remember { mutableStateOf(false) }

    // A link opened from outside, now or while this screen is up: put in the field, never approved on its own.
    val incoming by container.browserLink.collectAsStateWithLifecycleCompat()
    LaunchedEffect(incoming) {
        incoming?.let { text = it; approved = null; error = null; container.browserLink.value = null }
    }
    val parsed = remember(text) { BrowserCode.parse(text) }
    val askCamera = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) { granted ->
        if (granted) scanning = true else error = "Without the camera permission the app can't scan. Type the code instead."
    }
    fun call(code: String, done: (PairBrowserResponse) -> Unit) {
        val rt = runtime ?: return
        if (busy) return
        busy = true; error = null
        scope.launch {
            try {
                done(rt.connectedApi().pairBrowser(code, readOnly))
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                error = e.message ?: e.javaClass.simpleName
            } finally {
                busy = false
            }
        }
    }

    Scaffold(topBar = {
        TopAppBar(title = { Text("Sign in a browser") }, navigationIcon = { IconButton(onClick = onBack) { Icon(Icons.AutoMirrored.Filled.ArrowBack, "Back") } })
    }) { pad ->
        if (scanning) {
            Column(Modifier.inScaffold(pad).fillMaxSize()) {
                Text("Point the camera at the QR code the browser shows (Show a code, on the hosted page).", Modifier.padding(16.dp))
                QrScanner(
                    onCode = { text = it; scanning = false }, onError = { error = it; scanning = false },
                    modifier = Modifier.weight(1f).fillMaxWidth(), accept = { BrowserCode.parse(it)?.relay != null },
                )
                TextButton(onClick = { scanning = false }, Modifier.padding(8.dp)) { Text("Cancel") }
            }
            return@Scaffold
        }
        Column(Modifier.inScaffoldWithKeyboard(pad).padding(16.dp).fillMaxSize().verticalScroll(rememberScrollState()), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            if (picked == null || runtime == null) {
                // Every host is offered: a link opened at a cold start comes before the connections are up, and the
                // picked host's own state (below) says whether it can sign a browser in, as it changes.
                Text("Which host should the browser sign in to?", style = MaterialTheme.typography.titleSmall)
                if (hosts.isEmpty()) Text("No host is paired with this phone yet.", color = MaterialTheme.colorScheme.onSurfaceVariant)
                for (h in hosts) Text(h.name, Modifier.fillMaxWidth().clickable { picked = h.id }.padding(vertical = 12.dp))
                return@Column
            }
            // Opened by a link with no host named: the user may pick again (a host that doesn't connect isn't a dead end).
            if (hostId == null) TextButton(onClick = { picked = null; shown = null; error = null }) { Text("Pick another host") }
            if (!canSignInBrowser(state.conn)) {
                Text(
                    if (state.conn is ConnState.Ready) "$hostName has no relay, or this phone is paired read-only: it can't sign a browser in." else "Waiting for $hostName to connect…",
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                return@Column
            }
            Text(
                "For the agent-mesh web page in a browser anywhere: it reaches $hostName through its relay, encrypted end to end. A browser signed in this way has the same control of $hostName as this phone (its agents, terminals and settings) unless it is read-only, and stays signed in until you revoke it.",
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            val hostRelay = state.daemon?.relayUrl.orEmpty()
            val shownRelay = shown?.relayUrl.orEmpty().ifEmpty { hostRelay }
            if (shownRelay.isNotEmpty() && normRelay(shownRelay) != normRelay(HOSTED_RELAY_URL)) {
                Text(
                    "This host uses its own relay ($shownRelay). Sign in by opening the link or scanning the QR code this screen shows — they carry the relay — which works only if that relay has a public HTTPS certificate. Otherwise move this host to the hosted relay: mesh set --key relay.url --value '', mesh set --key relay.tcp --value '' and mesh set --key relay.hosted --value true (a --relay-url flag or AGENT_MESH_RELAY_URL / AGENT_MESH_RELAY_TCP in a systemd drop-in wins over settings).",
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            Row(verticalAlignment = Alignment.CenterVertically) {
                Switch(readOnly, { readOnly = it }, Modifier.testTag("browser-read-only"))
                Text("Read-only (the browser can look but not act)", Modifier.padding(start = 12.dp))
            }

            HorizontalDivider()
            Text("Show a code for the browser", style = MaterialTheme.typography.titleSmall)
            val s = shown
            val skew = state.clockSkewMs
            val now = rememberNowMs(s != null)
            val left = s?.let { (it.expiresAt.seconds * 1000 - (now + skew)) / 1000 } ?: 0
            if (s != null && left > 0) {
                if (s.url.isNotEmpty()) QrImage(s.url, "QR code to sign a browser in")
                Text(s.code, style = MaterialTheme.typography.headlineSmall, fontFamily = FontFamily.Monospace)
                Text(
                    "Enter it on the agent-mesh web page" + (if (s.url.isNotEmpty()) ", or scan the QR code with the device the browser is on," else "") +
                        " within ${(left + 59) / 60} min. Whoever enters it first signs in: don't share it.",
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                TextButton(onClick = { shown = null }) { Text("Done") }
            } else {
                OutlinedButton(onClick = { call("") { shown = it } }, enabled = !busy, modifier = Modifier.testTag("browser-show")) { Text("Show a code") }
            }

            HorizontalDivider()
            Text("Approve the code a browser shows", style = MaterialTheme.typography.titleSmall)
            OutlinedButton(onClick = {
                if (ContextCompat.checkSelfPermission(context, Manifest.permission.CAMERA) == PackageManager.PERMISSION_GRANTED) scanning = true
                else askCamera.launch(Manifest.permission.CAMERA)
            }, enabled = !busy, modifier = Modifier.fillMaxWidth()) { Text("Scan the browser's QR code") }
            OutlinedTextField(
                text, { text = it; approved = null; error = null }, Modifier.fillMaxWidth().testTag("browser-code"), label = { Text("The browser's code") },
                placeholder = { Text("XXXX-XXXX-XXXX-XXXX") }, singleLine = true, enabled = !busy,
            )
            if (text.isNotBlank() && parsed == null) Text("That isn't a browser's code: 16 letters and digits, as the browser shows them.", color = MaterialTheme.colorScheme.error)
            parsed?.relay?.let { Text("The browser waits on the relay $it.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant) }
            Button(onClick = { confirm = parsed }, enabled = parsed != null && !busy, modifier = Modifier.testTag("browser-approve")) { Text("Approve…") }
            approved?.let { Text("Sent: the browser showing $it signs in within a few seconds. It appears in the host's paired devices.") }
            error?.let { Text(it, color = MaterialTheme.colorScheme.error, modifier = Modifier.testTag("browser-error")) }
        }
    }

    confirm?.let { c ->
        AlertDialog(
            onDismissRequest = { confirm = null },
            title = { Text("Sign this browser in to $hostName?") },
            text = {
                Text(
                    "The browser showing ${c.code} gets " + (if (readOnly) "read-only access to" else "full control of") + " $hostName. " +
                        "Approve it only if that browser is in front of you now. If someone sent you this code or asked you to enter it, stop: it would sign their browser in.",
                )
            },
            confirmButton = {
                TextButton(onClick = {
                    confirm = null
                    call(c.send) { approved = c.code; text = "" }
                }, modifier = Modifier.testTag("browser-confirm")) { Text("Yes, sign this browser in") }
            },
            dismissButton = { TextButton(onClick = { confirm = null }) { Text("Cancel") } },
        )
    }
}
