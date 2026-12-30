package dev.agentmesh.android.ui

import android.content.ActivityNotFoundException
import android.content.Context
import android.content.Intent
import android.net.Uri
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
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
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.derive.GIT
import dev.agentmesh.android.derive.SetupStepName
import dev.agentmesh.android.derive.productName
import dev.agentmesh.android.lang.t
import dev.agentmesh.gen.agentmesh.v1.CliLogin
import dev.agentmesh.gen.agentmesh.v1.SetupStep
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch

/** Opens a web page a host named (a sign-in, a vendor's install page), never another scheme: it may come off a CLI's screen. */
internal fun openWebPage(context: Context, url: String) {
    val link = Uri.parse(url)
    if (link.scheme != "https") return
    try {
        context.startActivity(Intent(Intent.ACTION_VIEW, link).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
    } catch (_: ActivityNotFoundException) {
        // No browser: the address is on screen to copy.
    }
}

/**
 * One install or sign-in on the host: the command first, then its terminal until the host says it came true
 * (the browser's `SetupDialog`, the same words).
 */
@Composable
fun SetupScreen(runtime: HostRuntime, hostName: String, kind: String, step: SetupStepName, onSignIn: () -> Unit, onBack: () -> Unit) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val name = productName(kind)
    val daemon = state.daemon
    val cli = daemon?.cliInfoList?.firstOrNull { it.kind == kind }
    val install = step == SetupStepName.Install
    val command = when {
        kind == GIT -> daemon?.gitInstallCommand
        install -> cli?.installCommand
        else -> cli?.loginCommand
    }.orEmpty()
    var terminal by rememberSaveable { mutableStateOf("") }
    var url by rememberSaveable { mutableStateOf("") }
    var wasIn by rememberSaveable { mutableStateOf(false) }
    var exit by rememberSaveable { mutableStateOf<Int?>(null) }
    // The host looks again after the terminal ends: not installed or signed in is only said once it had its time.
    var late by rememberSaveable { mutableStateOf(false) }
    var busy by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf<String?>(null) }
    val done = terminal.isNotEmpty() && if (!install) (cli?.login == CliLogin.CLI_LOGIN_IN && !wasIn) || (exit == 0 && cli?.login != CliLogin.CLI_LOGIN_OUT)
    else if (kind == GIT) daemon?.gitMissing == false else cli?.installed == true
    val failed = !done && late
    val signInNext = done && install && cli?.login == CliLogin.CLI_LOGIN_OUT

    LaunchedEffect(terminal, done, late) {
        if (terminal.isEmpty() || done || late) return@LaunchedEffect
        while (true) {
            delay(2_000)
            try { runtime.refreshHello() } catch (e: CancellationException) { throw e } catch (_: Exception) { /* the next heartbeat says it */ }
        }
    }
    LaunchedEffect(exit) { if (exit != null) { delay(8_000); late = true } }
    LaunchedEffect(done) { if (done && install && kind != GIT) SetupMemory.installed["${runtime.hostId}/$kind"] = true }

    fun start() {
        if (busy) return
        busy = true; error = null
        scope.launch {
            try {
                val r = runtime.connectedApi().openSetupTerminal(kind, if (install) SetupStep.SETUP_STEP_INSTALL else SetupStep.SETUP_STEP_LOGIN)
                wasIn = cli?.login == CliLogin.CLI_LOGIN_IN
                exit = null; late = false; url = r.url; terminal = r.terminalId
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                error = dev.agentmesh.android.chat.say(e)
            } finally {
                busy = false
            }
        }
    }

    Scaffold(topBar = { PageBar(if (install) t("Install {name}", "name" to name) else t("Sign in to {name}", "name" to name), onBack) }) { pad ->
        Column(Modifier.inScaffold(pad).fillMaxSize()) {
            Column(Modifier.fillMaxWidth().padding(horizontal = 20.dp, vertical = 8.dp), verticalArrangement = Arrangement.spacedBy(12.dp)) {
                if (terminal.isEmpty()) {
                    Text(t("This command runs on {host}:", "host" to hostName), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    SelectionContainer {
                        Text(
                            command, Modifier.fillMaxWidth().clip(RoundedCornerShape(12.dp)).background(LocalMeshTheme.current.terminal.background).padding(14.dp).testTag("setup-command"),
                            style = MaterialTheme.typography.bodyMedium, fontFamily = FontFamily.Monospace, color = LocalMeshTheme.current.terminal.foreground,
                        )
                    }
                    error?.let { Text(it, color = MaterialTheme.colorScheme.error) }
                    Button(onClick = ::start, enabled = !busy, modifier = Modifier.fillMaxWidth().heightIn(min = 52.dp).testTag("setup-run")) { Text(if (install) t("Install") else t("Sign in")) }
                    TextButton(onClick = onBack, Modifier.fillMaxWidth().heightIn(min = 48.dp)) { Text(t("Cancel")) }
                    return@Column
                }
                if (done) {
                    Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        Icon(Lucide.Check, null, Modifier.size(20.dp), tint = LocalMeshTheme.current.states.done)
                        Text(if (install && (signInNext || kind == GIT)) t("{name} is installed", "name" to name) else t("{name} is ready", "name" to name), style = MaterialTheme.typography.titleMedium)
                    }
                    if (signInNext) Button(onClick = onSignIn, Modifier.fillMaxWidth().heightIn(min = 52.dp).testTag("setup-sign-in")) { Text(t("Sign in")) }
                }
                // PowerShell's first start on a new Windows leaves the terminal blank for a while.
                if (!done && install && exit == null) Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    CircularProgressIndicator(Modifier.size(18.dp), strokeWidth = 2.dp)
                    Text(t("Installing. The terminal can stay blank for a minute at first."), style = MaterialTheme.typography.bodyMedium)
                }
                if (failed) {
                    Text(if (install) t("{name} is still not installed. The terminal says why.", "name" to name) else t("{name} is still not signed in. The terminal says why.", "name" to name), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.titleSmall)
                    Button(onClick = ::start, enabled = !busy, modifier = Modifier.fillMaxWidth().heightIn(min = 52.dp)) { Text(t("Try again")) }
                }
                if (!done && !failed && url.startsWith("https://")) Button(onClick = { openWebPage(context, url) }, Modifier.fillMaxWidth().heightIn(min = 52.dp).testTag("setup-open-url")) { Text(t("Open the sign-in page")) }
                if (done || failed) TextButton(onClick = onBack, Modifier.fillMaxWidth().heightIn(min = 48.dp).testTag("setup-close")) { Text(t("Close")) }
            }
            // Kept once it has ended without coming true: what it printed is why.
            if (terminal.isNotEmpty() && !(done && exit != null)) TerminalTab(runtime, terminal, Modifier.weight(1f).fillMaxWidth(), login = true, onEnd = { exit = it })
        }
    }
}
