package dev.agentmesh.android.ui

import dev.agentmesh.android.ui.home.WithMenu
import dev.agentmesh.android.ui.home.MenuItem
import dev.agentmesh.android.theme.Tone
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.derive.repoName
import dev.agentmesh.android.ui.chat.isReadOnlyDevice
import kotlinx.coroutines.launch
import dev.agentmesh.android.lang.t

/**
 * A project shell: a plain login shell in the project's folder on the host, which keeps running when the app is closed. The
 * screen is its terminal, with a key row and the keyboard on, and ⋯ to end it (Back only leaves it running: it is still on
 * its project's page). A shell the phone opened is sized to this view, so what it prints wraps at the phone's width.
 */
@Composable
fun ShellScreen(runtime: HostRuntime, shellId: String, onBack: () -> Unit, tone: Tone = toneOf(0), beside: Boolean = false) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val shell = state.shells?.firstOrNull { it.id == shellId }
    // The last output stays while the screen is open even after the host forgot the shell (it ended and was listed again).
    var seen by remember(shellId) { mutableStateOf(false) }
    LaunchedEffect(shell != null) { if (shell != null) seen = true }
    // A shell the host no longer lists is gone: the phone's mark of it goes too.
    val marks = LocalContainer.current.prefs
    LaunchedEffect(state.shells != null, shell == null) { if (state.shells != null && shell == null) marks.forgetPhoneShell(runtime.hostId, shellId) }
    var ending by remember { mutableStateOf(false) }
    val canAct = !isReadOnlyDevice(state)
    val prefs = LocalContainer.current.prefs
    val project = shell?.let { repoName(it.repo) }.orEmpty()
    CompositionLocalProvider(LocalTone provides tone) {
        SheetFrame(tone.tint, head = {
            HeadRow(beside, onBack) {
                Box(Modifier.size(44.dp).background(tone.color, CircleShape), contentAlignment = Alignment.Center) { Icon(Lucide.SquareTerminal, null, Modifier.size(20.dp), tint = rail.ink) }
                Column(Modifier.padding(start = 14.dp).weight(1f)) {
                    Text(if (project.isEmpty()) t("Terminal") else t("Terminal in {project}", "project" to project), style = MaterialTheme.typography.titleMedium, maxLines = 2, overflow = TextOverflow.Ellipsis)
                    if (shell != null) Text(shell.repo, Modifier.testTag("shell-path"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.MiddleEllipsis)
                }
                if (shell != null && !shell.exited && canAct) WithMenu({ d -> MenuItem(t("End the terminal…"), Lucide.CircleX, tag = "shell-end") { d(); ending = true } }) { open ->
                    IconButton(open, Modifier.size(48.dp).testTag("shell-menu")) { Icon(Lucide.Ellipsis, t("More"), Modifier.size(22.dp)) }
                }
            }
        }) {
        when {
            shell != null || seen -> TerminalTab(runtime, shellId, Modifier.fillMaxSize(), shell = true, phoneSized = prefs.isPhoneShell(runtime.hostId, shellId))
            state.shells == null && state.shellsFailed -> Column(Modifier.padding(24.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text(t("The host's terminals could not be read."), Modifier.testTag("shell-unread"), color = MaterialTheme.colorScheme.error)
                val scope = androidx.compose.runtime.rememberCoroutineScope()
                TextButton(onClick = { scope.launch { runtime.refreshShells() } }) { Text(t("Try again")) }
            }
            state.shells == null -> Text(t("Connecting to the host…"), Modifier.padding(24.dp), color = MaterialTheme.colorScheme.onSurfaceVariant)
            else -> Column(Modifier.padding(24.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text(t("That terminal has ended."), Modifier.testTag("shell-gone"), color = MaterialTheme.colorScheme.onSurfaceVariant)
                TextButton(onClick = onBack) { Text(t("Back")) }
            }
        }
    }
    }
    if (ending) AgentActionDialog(runtime, AgentAction.EndShell(shellId, project)) { ok -> ending = false; if (ok) onBack() }
}
