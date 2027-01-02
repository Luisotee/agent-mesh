package dev.agentmesh.android.ui

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SegmentedButton
import androidx.compose.material3.SegmentedButtonDefaults
import androidx.compose.material3.SingleChoiceSegmentedButtonRow
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.store.ConnState
import dev.agentmesh.android.ui.chat.isReadOnlyDevice
import dev.agentmesh.gen.agentmesh.v1.ActorClass
import dev.agentmesh.gen.agentmesh.v1.CreatePairingResponse
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch

/** Whether this phone may pair another device with the host: a full device (not read-only) of a host with General; an older one lets only its own device. */
fun canPairDevice(conn: ConnState): Boolean =
    conn is ConnState.Ready && conn.hello.actor.class_ == ActorClass.ACTOR_CLASS_DEVICE && "general" in conn.hello.capabilitiesList

/**
 * Pairs another device with the host (`CreatePairing`): a one-time link, as a QR code to scan or to copy. No agent can make
 * one: a lead brings this screen up (`OpenView`, view `pair`) and the user presses. The link lets its holder in, so it is
 * kept in memory only and goes with the screen.
 */
@Composable
fun PairDeviceScreen(runtime: HostRuntime, onBack: () -> Unit) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val hostName = runtime.host?.name ?: t("the host")
    var name by rememberSaveable { mutableStateOf("") }
    var seconds by rememberSaveable { mutableStateOf(600L) }
    var readOnly by rememberSaveable { mutableStateOf(false) }
    var made by remember { mutableStateOf<CreatePairingResponse?>(null) }
    var busy by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf("") }
    val now = rememberNowMs(made != null)
    fun make() {
        busy = true
        error = ""
        scope.launch {
            try { made = runtime.connectedApi().createPairing(name.trim(), readOnly, seconds) } catch (e: CancellationException) { throw e } catch (e: Exception) { error = say(e) } finally { busy = false }
        }
    }
    Scaffold(topBar = { PageBar(t("Pair a device"), onBack) }) { pad ->
        Column(Modifier.inScaffoldWithKeyboard(pad).padding(16.dp).fillMaxSize().verticalScroll(rememberScrollState()).testTag("pair-device"), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            val muted = MaterialTheme.colorScheme.onSurfaceVariant
            val link = made
            if (link != null) {
                // By the host's clock, which is the one that ends it.
                val left = (link.expiresAt.seconds * 1000 - (now + state.clockSkewMs)) / 1000
                if (left > 0) {
                    QrImage(link.uri, t("The pairing link as a QR code"))
                    Text(t("Can\u2019t scan it? Copy the link and send it to that device."), color = muted)
                    OutlinedButton(onClick = { copyToClipboard(context, link.uri, t("link")) }, Modifier.heightIn(min = 48.dp)) { Text(t("Copy link")) }
                    val time = if (left >= 3600) t("{h} h {m} min", "h" to left / 3600, "m" to left / 60 % 60) else "${left / 60}:${(left % 60).toString().padStart(2, '0')}"
                    Text(t("Works once, for {time}. Whoever has it gets in.", "time" to time), color = muted)
                } else Text(t("Expired: make another one"), color = muted)
                TextButton(onClick = { made = null }, Modifier.heightIn(min = 48.dp)) { Text(if (left > 0) t("Done") else t("Back")) }
                return@Column
            }
            if (!canPairDevice(state.conn)) {
                Text(
                    if (state.conn !is ConnState.Ready) t("Waiting for {host} to connect\u2026", "host" to hostName)
                    else if (isReadOnlyDevice(state)) t("This device is read-only")
                    else t("Devices are paired and revoked on the host itself."),
                    color = muted,
                )
                return@Column
            }
            Text(t("The device you pair gets the same control of {host} as this phone, unless it may only look.", "host" to hostName), color = muted)
            OutlinedTextField(name, { name = it }, Modifier.fillMaxWidth().testTag("pair-name"), label = { Text(t("Name")) }, placeholder = { Text(t("Its own name when empty")) }, singleLine = true, enabled = !busy)
            Text(t("Link lasts"), style = MaterialTheme.typography.titleSmall)
            SingleChoiceSegmentedButtonRow(Modifier.fillMaxWidth()) {
                val lasts = listOf(600L to t("10 min"), 3600L to t("1 hour"), 86400L to t("24 hours"))
                lasts.forEachIndexed { i, (s, label) ->
                    SegmentedButton(selected = s == seconds, onClick = { seconds = s }, enabled = !busy, shape = SegmentedButtonDefaults.itemShape(i, lasts.size), modifier = Modifier.testTag("pair-lasts-$s"), icon = {}) { Text(label, maxLines = 1) }
                }
            }
            Row(verticalAlignment = Alignment.CenterVertically) {
                Switch(readOnly, { readOnly = it }, Modifier.testTag("pair-read-only"), enabled = !busy)
                Text(t("Only look, not act"), Modifier.padding(start = 12.dp))
            }
            Button(::make, Modifier.heightIn(min = 48.dp).testTag("pair-make"), enabled = !busy) { Text(t("Make link")) }
            if (error.isNotEmpty()) Text(error, Modifier.testTag("pair-error"), color = MaterialTheme.colorScheme.error)
            Text(t("Devices are listed and revoked on the host itself."), style = MaterialTheme.typography.bodySmall, color = muted)
        }
    }
}
