package dev.agentmesh.android.ui.settings

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.ui.AgentAction
import dev.agentmesh.android.ui.AgentActionDialog
import dev.agentmesh.android.ui.SectionHeader
import dev.agentmesh.android.ui.SkeletonLines
import dev.agentmesh.android.ui.collectAsStateWithLifecycleCompat
import dev.agentmesh.android.ui.inScaffold
import dev.agentmesh.android.ui.chat.isReadOnlyDevice
import dev.agentmesh.gen.agentmesh.v1.Plugin
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch

/**
 * The host's plugins (the same as `mesh plugin`): what each adds and where an installed one came from, a remove for the installed
 * ones (a built-in one stays, asked first), and an install from a git URL. A folder path is the host's own to name, so the phone
 * takes URLs only.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun PluginsScreen(runtime: HostRuntime, onBack: () -> Unit) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val canAct = !isReadOnlyDevice(state)
    var plugins by remember(runtime.hostId) { mutableStateOf<List<Plugin>?>(null) }
    var error by remember(runtime.hostId) { mutableStateOf("") }
    var again by remember { mutableIntStateOf(0) }
    var source by remember { mutableStateOf("") }
    var ref by remember { mutableStateOf("") }
    var installing by remember { mutableStateOf(false) }
    var removing by remember { mutableStateOf<AgentAction.RemovePlugin?>(null) }
    val scope = rememberCoroutineScope()
    LaunchedEffect(runtime.hostId, again) {
        try {
            plugins = runtime.awaitApi().listPlugins()
            error = ""
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            error = say(e)
        }
    }
    fun install() {
        if (installing || source.isBlank()) return
        installing = true
        error = ""
        scope.launch {
            try {
                runtime.awaitApi().installPlugin(source.trim(), ref.trim())
                source = ""
                ref = ""
                again++
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                error = say(e)
            } finally {
                installing = false
            }
        }
    }
    Scaffold(topBar = {
        TopAppBar(title = { Text("Plugins") }, navigationIcon = { IconButton(onClick = onBack) { Icon(Icons.AutoMirrored.Filled.ArrowBack, "Back") } })
    }) { pad ->
        LazyColumn(Modifier.inScaffold(pad).fillMaxSize().testTag("plugins")) {
            item(key = "intro") {
                Text(
                    "Skills and profiles the host loads into every agent it launches.",
                    Modifier.padding(horizontal = 16.dp, vertical = 8.dp), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            if (canAct) item(key = "install") {
                Column(Modifier.padding(horizontal = 16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    OutlinedTextField(source, { source = it }, Modifier.fillMaxWidth().testTag("plugin-source"), label = { Text("Git URL") }, singleLine = true)
                    OutlinedTextField(ref, { ref = it }, Modifier.fillMaxWidth().testTag("plugin-ref"), label = { Text("Branch, tag or commit (optional)") }, singleLine = true)
                    OutlinedButton(onClick = ::install, enabled = !installing && source.isNotBlank(), modifier = Modifier.heightIn(min = 44.dp).testTag("plugin-install")) { Text("Install") }
                }
            }
            if (error.isNotEmpty()) item(key = "error") {
                Text(error, Modifier.padding(16.dp).testTag("plugins-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            }
            val list = plugins
            if (list == null) {
                if (error.isEmpty()) item(key = "loading") { SkeletonLines("Reading the plugins", Modifier.padding(16.dp), lines = 3) }
            } else {
                item(key = "head") { SectionHeader("Installed (${list.size})") }
                items(list, key = { it.name }) { p ->
                    Row(Modifier.fillMaxWidth().padding(start = 16.dp).testTag("plugin-${p.name}"), verticalAlignment = androidx.compose.ui.Alignment.CenterVertically) {
                        Column(Modifier.weight(1f).padding(vertical = 8.dp)) {
                            Text(p.name, style = MaterialTheme.typography.bodyMedium)
                            if (p.description.isNotEmpty()) Text(p.description, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                            val bits = buildList {
                                if (p.builtin) add("Built in")
                                if (p.skillsCount > 0) add("${p.skillsCount} ${if (p.skillsCount == 1) "skill" else "skills"}")
                                if (p.profilesCount > 0) add("${p.profilesCount} ${if (p.profilesCount == 1) "profile" else "profiles"}")
                                if (p.source.isNotEmpty()) add(p.source)
                                if (p.commit.isNotEmpty()) add(p.commit.take(7))
                            }
                            if (bits.isNotEmpty()) Text(bits.joinToString(" · "), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                            if (p.error.isNotEmpty()) Text("Not loaded: ${p.error}", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error)
                        }
                        if (canAct && !p.builtin) TextButton(onClick = { removing = AgentAction.RemovePlugin(p.name) }, Modifier.heightIn(min = 44.dp).testTag("plugin-remove-${p.name}")) { Text("Remove…") }
                    }
                }
            }
        }
    }
    removing?.let { a -> AgentActionDialog(runtime, a) { ok -> removing = null; if (ok) again++ } }
}
