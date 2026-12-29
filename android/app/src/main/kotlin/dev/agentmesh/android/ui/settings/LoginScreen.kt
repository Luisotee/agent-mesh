package dev.agentmesh.android.ui.settings

import dev.agentmesh.android.ui.PageBar
import android.content.ActivityNotFoundException
import android.content.Intent
import android.net.Uri
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.ui.TerminalTab
import dev.agentmesh.android.ui.inScaffold
import dev.agentmesh.android.lang.t

/**
 * An account's login terminal: the CLI's own sign-in, run on the host. The first https URL its screen showed is offered as
 * a link (a browser agent may open it without reading the screen), and the terminal shows the rest: a device code, a key
 * prompt. The login terminal is a credential on screen, so the host opens it for a device with the right to type into a
 * terminal only, and never for an agent; a device without that right reads the host's refusal here.
 */
@Composable
fun LoginScreen(runtime: HostRuntime, loginId: String, url: String, onBack: () -> Unit) {
    val context = LocalContext.current
    Scaffold(topBar = {
        PageBar(t("Sign in to an account"), onBack)
    }) { pad ->
        Column(Modifier.inScaffold(pad).fillMaxSize()) {
            Column(Modifier.fillMaxWidth().padding(horizontal = 20.dp, vertical = 8.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
                if (url.isNotEmpty()) {
                    Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        Text(url, Modifier.weight(1f), style = MaterialTheme.typography.bodySmall, maxLines = 2, overflow = TextOverflow.Ellipsis)
                        OutlinedButton(
                            onClick = {
                                // The URL comes from the CLI's screen: only a web sign-in is opened, never another scheme.
                                val link = Uri.parse(url)
                                if (link.scheme == "https") {
                                    try {
                                        context.startActivity(Intent(Intent.ACTION_VIEW, link).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
                                    } catch (_: ActivityNotFoundException) {
                                        // No browser: the URL is on screen to copy.
                                    }
                                }
                            },
                            modifier = Modifier.heightIn(min = 48.dp).testTag("login-open-url"),
                        ) { Text(t("Open")) }
                    }
                }
            }
            TerminalTab(runtime, loginId, Modifier.weight(1f).fillMaxWidth(), login = true)
        }
    }
}
