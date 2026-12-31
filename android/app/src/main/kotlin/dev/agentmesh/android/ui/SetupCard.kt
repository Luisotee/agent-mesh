package dev.agentmesh.android.ui

import androidx.compose.animation.animateContentSize
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Button
import androidx.compose.material3.FilledTonalButton
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.derive.GIT
import dev.agentmesh.android.derive.Setup
import dev.agentmesh.android.derive.SetupStepName
import dev.agentmesh.android.derive.kindsOff
import dev.agentmesh.android.derive.productName
import dev.agentmesh.android.derive.setupOf
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tr
import dev.agentmesh.android.ui.chat.isReadOnlyDevice
import dev.agentmesh.gen.agentmesh.v1.CliInfo
import dev.agentmesh.gen.agentmesh.v1.CliLogin
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map

/** What the setup cards remember while the app runs. */
internal object SetupMemory {
    /** Hosts whose card was left for later, and hosts whose card was up (it then says the computer is ready). */
    val skipped = mutableStateMapOf<String, Boolean>()
    val seen = mutableStateMapOf<String, Boolean>()

    /** `host/kind` of each CLI installed from here: a session open before has none of its skills. */
    val installed = mutableStateMapOf<String, Boolean>()
}

/** The host's setup state while its card belongs on screen: something is missing, or was until just now. */
@Composable
fun rememberSetup(runtime: HostRuntime): Setup? {
    val flow = remember(runtime) { runtime.state.map { setupOf(it.daemon, kindsOff(it.settings["agents.kinds_off"]?.value)) }.distinctUntilChanged() }
    val setup by flow.collectAsStateWithLifecycleCompat(null)
    val id = runtime.hostId
    val show = setup != null && SetupMemory.skipped[id] != true && (setup!!.needed || SetupMemory.seen[id] == true)
    LaunchedEffect(show) { if (show) SetupMemory.seen[id] = true }
    return setup.takeIf { show }
}

/** "Get this computer ready": Git, then the coding agents, each with its one next step. */
@Composable
fun SetupCard(runtime: HostRuntime, hostName: String, setup: Setup, onRun: (kind: String, step: SetupStepName) -> Unit, modifier: Modifier = Modifier, /** The page waits for this computer: no way past the card. */ hideSkip: Boolean = false) {
    val id = runtime.hostId
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val readOnly = isReadOnlyDevice(state)
    val context = LocalContext.current
    var others by rememberSaveable(id) { mutableStateOf(false) }
    val installed = setup.clis.filter { it.installed }
    val missing = setup.clis.filter { !it.installed }
    // The one filled button: the first thing left to do. With no CLI installed none is chosen for the user.
    val first = if (setup.gitMissing && setup.gitCommand.isNotEmpty()) GIT else installed.firstOrNull { it.login == CliLogin.CLI_LOGIN_OUT }?.kind
    @Composable
    fun Act(kind: String, label: String, onClick: () -> Unit) {
        if (readOnly) return
        val size = Modifier.heightIn(min = 48.dp).testTag("setup-$kind")
        if (kind == first && setup.needed) Button(onClick, size) { Text(label) } else FilledTonalButton(onClick, size) { Text(label) }
    }

    @Composable
    fun Cli(c: CliInfo) {
        val out = c.installed && c.login == CliLogin.CLI_LOGIN_OUT
        val notes = listOfNotNull(
            t("Has free models, no sign-in needed").takeIf { !c.installed && c.kind == "opencode" },
            t("Sessions already open need a restart").takeIf { c.installed && c.sessionFiles && SetupMemory.installed["$id/${c.kind}"] == true },
            c.sessionFilesNote.takeIf { c.installed && it.isNotEmpty() }?.let { tr(it) },
            c.installNote.takeIf { !c.installed && it.isNotEmpty() }?.let { tr(it) },
        )
        SetupRow(productName(c.kind), if (!c.installed) RowState.Missing else if (out) RowState.Out else RowState.Ready, notes, { VendorIcon(c.kind, size = 20.dp) }) {
            if (out) Act(c.kind, t("Sign in")) { onRun(c.kind, SetupStepName.Login) }
            else if (!c.installed) {
                // A CLI with no command for that system has its vendor's page.
                if (c.installCommand.isNotEmpty()) Act(c.kind, t("Install")) { onRun(c.kind, SetupStepName.Install) }
                else Act(c.kind, t("Open install page")) { openWebPage(context, c.installUrl) }
            }
        }
    }
    // An older host marks a command with backticks.
    val gitNote = tr(setup.gitNote.replace("`", ""))
    val gitPage = Regex("https://\\S+").find(gitNote)?.value
    Surface(modifier.fillMaxWidth().testTag("setup-card"), shape = RoundedCornerShape(20.dp), color = MaterialTheme.colorScheme.surfaceContainer) {
        Column(Modifier.animateContentSize().padding(horizontal = 16.dp, vertical = 18.dp)) {
            Text(t("Get this computer ready"), style = MaterialTheme.typography.titleLarge)
            Text(t("Agents run on this computer. They need Git and at least one coding agent, signed in."), Modifier.padding(top = 6.dp), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
            Row(Modifier.padding(top = 8.dp, bottom = 8.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                Icon(Lucide.Monitor, null, Modifier.size(14.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant)
                Text(hostName, style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            SetupRow(productName(GIT), if (setup.gitMissing) RowState.Missing else RowState.Ready, listOfNotNull(
                t("Agents use it to work on their own copy of your code.").takeIf { setup.gitMissing },
                gitNote.takeIf { setup.gitMissing && setup.gitCommand.isEmpty() && it.isNotEmpty() },
            ), { Icon(Lucide.GitBranch, null, Modifier.size(20.dp)) }) {
                if (setup.gitMissing && setup.gitCommand.isNotEmpty()) Act(GIT, t("Install")) { onRun(GIT, SetupStepName.Install) }
                else if (setup.gitMissing) gitPage?.let { page -> Act(GIT, t("Open install page")) { openWebPage(context, page) } }
            }
            installed.forEach { HorizontalDivider(); Cli(it) }
            if (installed.isEmpty()) {
                HorizontalDivider()
                Text(t("Install one of these"), Modifier.padding(top = 12.dp), style = MaterialTheme.typography.titleSmall)
            }
            if (installed.isEmpty() || others) missing.forEachIndexed { i, c -> if (i > 0 || installed.isNotEmpty()) HorizontalDivider(); Cli(c) }
            else if (missing.isNotEmpty()) TextButton(onClick = { others = true }, Modifier.heightIn(min = 48.dp).testTag("setup-others")) { Text(t("Other coding agents")) }
            if (!(hideSkip && setup.needed)) {
                HorizontalDivider(Modifier.padding(top = 4.dp))
                Row(Modifier.fillMaxWidth().padding(top = 8.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp, Alignment.End)) {
                    if (setup.needed) TextButton(onClick = { SetupMemory.skipped[id] = true }, Modifier.heightIn(min = 48.dp).testTag("setup-skip")) { Text(t("Skip for now")) }
                    else {
                        Text(t("This computer is ready"), Modifier.weight(1f), style = MaterialTheme.typography.titleSmall)
                        Button(onClick = { SetupMemory.seen.remove(id) }, Modifier.heightIn(min = 48.dp).testTag("setup-continue")) { Text(t("Continue")) }
                    }
                }
            }
        }
    }
}

private enum class RowState { Ready, Missing, Out }

@Composable
private fun SetupRow(name: String, state: RowState, notes: List<String>, icon: @Composable () -> Unit, action: @Composable () -> Unit) {
    Row(Modifier.fillMaxWidth().heightIn(min = 60.dp).padding(vertical = 8.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(12.dp)) {
        icon()
        Column(Modifier.weight(1f)) {
            Text(name, style = MaterialTheme.typography.titleSmall)
            val colour = when (state) { RowState.Ready -> LocalMeshTheme.current.states.done; RowState.Out -> rail.needText; RowState.Missing -> MaterialTheme.colorScheme.onSurfaceVariant }
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(4.dp)) {
                if (state == RowState.Ready) Icon(Lucide.Check, null, Modifier.size(14.dp), tint = colour)
                Text(when (state) { RowState.Ready -> t("Ready"); RowState.Out -> t("Not signed in"); RowState.Missing -> t("Not installed") }, style = MaterialTheme.typography.bodySmall, color = colour)
            }
            notes.forEach { Text(it, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant) }
        }
        action()
    }
}
