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
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Switch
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
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.unit.dp
import androidx.core.content.ContextCompat
import dev.agentmesh.android.pair.BrowserCode
import dev.agentmesh.android.pair.QrScanner
import dev.agentmesh.android.store.ConnState
import dev.agentmesh.gen.agentmesh.v1.ActorClass
import dev.agentmesh.gen.agentmesh.v1.PairBrowserResponse
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch
import dev.agentmesh.android.lang.t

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
    val hostName = hosts.firstOrNull { it.id == picked }?.name ?: t("the host")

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
        if (granted) scanning = true else error = t("Without the camera permission the app can't scan. Type the code instead.")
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
        PageBar(t("Sign in a browser"), onBack)
    }) { pad ->
        if (scanning) {
            Column(Modifier.inScaffold(pad).fillMaxSize()) {
                Text(t("Point the camera at the QR code the browser shows (Show a code, on the hosted page)."), Modifier.padding(16.dp))
                QrScanner(
                    onCode = { text = it; scanning = false }, onError = { error = it; scanning = false },
                    modifier = Modifier.weight(1f).fillMaxWidth(), accept = { BrowserCode.parse(it)?.relay != null },
                )
                TextButton(onClick = { scanning = false }, Modifier.padding(8.dp)) { Text(t("Cancel")) }
            }
            return@Scaffold
        }
        Column(Modifier.inScaffoldWithKeyboard(pad).padding(16.dp).fillMaxSize().verticalScroll(rememberScrollState()), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            if (picked == null || runtime == null) {
                // Every host is offered: a link opened at a cold start comes before the connections are up, and the
                // picked host's own state (below) says whether it can sign a browser in, as it changes.
                Text(t("Which host should the browser sign in to?"), style = MaterialTheme.typography.titleSmall)
                if (hosts.isEmpty()) Text(t("No host is paired with this phone yet."), color = MaterialTheme.colorScheme.onSurfaceVariant)
                for (h in hosts) Text(h.name, Modifier.fillMaxWidth().clickable { picked = h.id }.padding(vertical = 12.dp))
                return@Column
            }
            // Opened by a link with no host named: the user may pick again (a host that doesn't connect isn't a dead end).
            if (hostId == null) TextButton(onClick = { picked = null; shown = null; error = null }) { Text(t("Pick another host")) }
            if (!canSignInBrowser(state.conn)) {
                Text(
                    if (state.conn is ConnState.Ready) t("{host} has no relay, or this phone is paired read-only: it can't sign a browser in.", "host" to hostName) else t("Waiting for {host} to connect…", "host" to hostName),
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                return@Column
            }
            Text(
                t("For the agent-mesh web page in a browser anywhere: it reaches {host} through its relay, encrypted end to end. A browser signed in this way has the same control of {host} as this phone (its agents, terminals and settings) unless it is read-only, and stays signed in until you revoke it.", "host" to hostName),
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            val hostRelay = state.daemon?.relayUrl.orEmpty()
            val shownRelay = shown?.relayUrl.orEmpty().ifEmpty { hostRelay }
            if (shownRelay.isNotEmpty() && normRelay(shownRelay) != normRelay(HOSTED_RELAY_URL)) {
                Text(
                    t("This host uses its own relay ({relay}). Sign in by opening the link or scanning the QR code this screen shows — they carry the relay — which works only if that relay has a public HTTPS certificate. Otherwise move this host to the hosted relay: mesh set --key relay.url --value '', mesh set --key relay.tcp --value '' and mesh set --key relay.hosted --value true (a --relay-url flag or AGENT_MESH_RELAY_URL / AGENT_MESH_RELAY_TCP in a systemd drop-in wins over settings).", "relay" to shownRelay),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            Row(verticalAlignment = Alignment.CenterVertically) {
                Switch(readOnly, { readOnly = it }, Modifier.testTag("browser-read-only"))
                Text(t("Read-only (the browser can look but not act)"), Modifier.padding(start = 12.dp))
            }

            HorizontalDivider()
            Text(t("Show a code for the browser"), style = MaterialTheme.typography.titleSmall)
            val s = shown
            val skew = state.clockSkewMs
            val now = rememberNowMs(s != null)
            val left = s?.let { (it.expiresAt.seconds * 1000 - (now + skew)) / 1000 } ?: 0
            if (s != null && left > 0) {
                if (s.url.isNotEmpty()) QrImage(s.url, t("QR code to sign a browser in"))
                Text(s.code, style = MaterialTheme.typography.headlineSmall, fontFamily = FontFamily.Monospace)
                if (s.url.isNotEmpty()) OutlinedButton(onClick = { copyToClipboard(context, s.url, t("link")) }, Modifier.heightIn(min = 48.dp)) { Text(t("Copy link")) }
                val mins = (left + 59) / 60
                Text(
                    if (s.url.isNotEmpty()) t("Enter it on the agent-mesh web page, or scan the QR code with the device the browser is on, within {min} min. Whoever enters it first signs in: don't share it.", "min" to mins)
                    else t("Enter it on the agent-mesh web page within {min} min. Whoever enters it first signs in: don't share it.", "min" to mins),
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                TextButton(onClick = { shown = null }) { Text(t("Done")) }
            } else {
                OutlinedButton(onClick = { call("") { shown = it } }, enabled = !busy, modifier = Modifier.testTag("browser-show")) { Text(t("Show a code")) }
            }

            HorizontalDivider()
            Text(t("Approve the code a browser shows"), style = MaterialTheme.typography.titleSmall)
            OutlinedButton(onClick = {
                if (ContextCompat.checkSelfPermission(context, Manifest.permission.CAMERA) == PackageManager.PERMISSION_GRANTED) scanning = true
                else askCamera.launch(Manifest.permission.CAMERA)
            }, enabled = !busy, modifier = Modifier.fillMaxWidth()) { Text(t("Scan the browser's QR code")) }
            OutlinedTextField(
                text, { text = it; approved = null; error = null }, Modifier.fillMaxWidth().testTag("browser-code"), label = { Text(t("The browser's code")) },
                placeholder = { Text("XXXX-XXXX-XXXX-XXXX" /* lang:ok: code format placeholder */) }, singleLine = true, enabled = !busy,
            )
            if (text.isNotBlank() && parsed == null) Text(t("That isn't a browser's code: 16 letters and digits, as the browser shows them."), color = MaterialTheme.colorScheme.error)
            parsed?.relay?.let { Text(t("The browser waits on the relay {relay}.", "relay" to it), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant) }
            Button(onClick = { confirm = parsed }, enabled = parsed != null && !busy, modifier = Modifier.testTag("browser-approve")) { Text(t("Approve…")) }
            approved?.let { Text(t("Sent: the browser showing {code} signs in within a few seconds. It appears in the host's paired devices.", "code" to it)) }
            error?.let { Text(it, color = MaterialTheme.colorScheme.error, modifier = Modifier.testTag("browser-error")) }
        }
    }

    confirm?.let { c ->
        AlertDialog(
            onDismissRequest = { confirm = null },
            title = { Text(t("Sign this browser in to {host}?", "host" to hostName)) },
            text = {
                Text(
                    if (readOnly) t("The browser showing {code} gets read-only access to {host}. Approve it only if that browser is in front of you now. If someone sent you this code or asked you to enter it, stop: it would sign their browser in.", "code" to c.code, "host" to hostName)
                    else t("The browser showing {code} gets full control of {host}. Approve it only if that browser is in front of you now. If someone sent you this code or asked you to enter it, stop: it would sign their browser in.", "code" to c.code, "host" to hostName),
                )
            },
            confirmButton = {
                TextButton(onClick = {
                    confirm = null
                    call(c.send) { approved = c.code; text = "" }
                }, modifier = Modifier.testTag("browser-confirm")) { Text(t("Yes, sign this browser in")) }
            },
            dismissButton = { TextButton(onClick = { confirm = null }) { Text(t("Cancel")) } },
        )
    }
}
