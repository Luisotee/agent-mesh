package dev.agentmesh.android.ui.settings

import dev.agentmesh.android.ui.PageBar
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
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
import dev.agentmesh.android.derive.Vendor
import dev.agentmesh.android.derive.contextWords
import dev.agentmesh.android.derive.engineStateLabel
import dev.agentmesh.android.derive.hostLocalEngines
import dev.agentmesh.android.net.toJson
import dev.agentmesh.android.net.toValue
import dev.agentmesh.android.ui.SectionHeader
import dev.agentmesh.android.ui.VendorIcon
import dev.agentmesh.android.ui.chat.isReadOnlyDevice
import dev.agentmesh.android.ui.collectAsStateWithLifecycleCompat
import dev.agentmesh.android.ui.inScaffold
import dev.agentmesh.gen.agentmesh.v1.GetLocalMemoryResponse
import dev.agentmesh.gen.agentmesh.v1.SetLocalMemoryRequest
import dev.agentmesh.gen.agentmesh.v1.LocalEngine
import dev.agentmesh.gen.agentmesh.v1.LocalEngineState
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonPrimitive
import dev.agentmesh.android.lang.t

/**
 * The host's local engines (`local.engines`), the desktop's Local engines panel: each one's state, models and slots, an On
 * switch (`local.off`: off stops it now and keeps any pick from starting it, for a game that needs the GPU), and Add for a
 * server found on the machine that is not routed yet. Start and stop commands are set from the host (`mesh set`), not here.
 */
@Composable
fun LocalEnginesScreen(runtime: HostRuntime, onBack: () -> Unit) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val canAct = !isReadOnlyDevice(state)
    val engines = hostLocalEngines(state.daemon).orEmpty()
    val added = engines.filter { it.state != LocalEngineState.LOCAL_ENGINE_STATE_FOUND }
    val found = engines.filter { it.state == LocalEngineState.LOCAL_ENGINE_STATE_FOUND }
    val off = (state.settings["local.off"]?.value?.toJson() as? JsonArray).orEmpty().mapNotNull { it.jsonPrimitive.contentOrNull }
    val prefer = (state.settings["local.prefer"]?.value?.toJson() as? JsonPrimitive)?.contentOrNull.orEmpty()
    val localModels = buildList {
        added.forEach { e ->
            e.modelsList.forEach { m ->
                val id = m.catalogModel.ifEmpty { m.id }
                if (id.isNotEmpty() && id !in this) add(id)
            }
        }
    }
    var preferOpen by remember { mutableStateOf(false) }
    var busy by remember { mutableStateOf("") }
    var error by remember(runtime.hostId) { mutableStateOf("") }
    val scope = rememberCoroutineScope()
    // What holds memory there, read while the screen is open; a device that may only look is not told what runs.
    var memory by remember(runtime.hostId) { mutableStateOf<GetLocalMemoryResponse?>(null) }
    var reads by remember(runtime.hostId) { mutableStateOf(0) }
    LaunchedEffect(runtime.hostId, canAct, reads) {
        while (canAct) {
            try {
                memory = runtime.localMemory()
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                memory = null
            }
            delay(5_000)
        }
    }
    fun answer(request: SetLocalMemoryRequest.Builder) {
        scope.launch {
            error = ""
            try {
                runtime.setLocalMemory(request)
                reads++
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                error = say(e)
            }
        }
    }
    fun write(name: String, key: String, value: kotlinx.serialization.json.JsonElement) {
        if (busy.isNotEmpty()) return
        busy = name
        error = ""
        scope.launch {
            try {
                runtime.setSetting(key, value.toValue())
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                error = say(e)
            } finally {
                busy = ""
            }
        }
    }
    fun setOn(name: String, on: Boolean) {
        val rest = off.filter { it != name }
        write(name, "local.off", JsonArray((if (on) rest else rest + name).map(::JsonPrimitive)))
    }
    fun add(e: LocalEngine) {
        val cur = state.settings["local.engines"]?.value?.toJson() as? JsonObject
        write(e.name, "local.engines", JsonObject(cur.orEmpty() + (e.name to JsonObject(mapOf("url" to JsonPrimitive(e.url))))))
    }
    Scaffold(topBar = {
        PageBar(t("Local engines"), onBack)
    }) { pad ->
        LazyColumn(Modifier.inScaffold(pad).fillMaxSize().testTag("local-engines")) {
            if (error.isNotEmpty()) item(key = "error") {
                Text(error, Modifier.padding(16.dp).testTag("local-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodyMedium)
            }
            if (engines.isEmpty()) item(key = "none") {
                Text(t("No engine is set up or found on this host."), Modifier.padding(16.dp), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            if (added.isNotEmpty()) item(key = "head") { SectionHeader(t("Engines ({n})", "n" to added.size)) }
            items(added, key = { it.name }) { e ->
                Row(Modifier.fillMaxWidth().padding(horizontal = 20.dp, vertical = 8.dp).testTag("engine-${e.name}"), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(12.dp)) {
                    VendorIcon(vendor = Vendor.Local, size = 18.dp)
                    Column(Modifier.weight(1f)) {
                        Text(e.name, style = MaterialTheme.typography.bodyLarge)
                        Text(
                            engineStateLabel(e), style = MaterialTheme.typography.bodyMedium,
                            color = if (e.state == LocalEngineState.LOCAL_ENGINE_STATE_DOWN) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                        if (e.swappingTo.isNotEmpty()) Text(t("Swapping to {name}", "name" to e.swappingTo), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                        if (e.excludesList.isNotEmpty()) Text(t("Shares GPU with {names}", "names" to e.excludesList.joinToString(", ")), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                        if (e.reason.isNotEmpty() && e.state != LocalEngineState.LOCAL_ENGINE_STATE_UP) Text(e.reason, style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                        if (e.keptFor.isNotEmpty()) Text(t("Kept for {run}: other runs use local engines after that run (local.order).", "run" to e.keptFor), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                        val bits = e.modelsList.map { m -> listOfNotNull(m.id, t("loaded").takeIf { m.loaded && e.modelsList.size > 1 }, m.context.takeIf { it > 0 }?.let(::contextWords), t("images").takeIf { m.images }).joinToString(", ") } +
                            listOfNotNull(if (e.slots > 0) t("{busy} of {slots} agents", "busy" to e.busy, "slots" to e.slots) else null, e.url)
                        Text(bits.joinToString("\n"), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                    Switch(e.name !in off, { setOn(e.name, it) }, Modifier.testTag("engine-on-${e.name}"), enabled = canAct && busy.isEmpty())
                }
            }
            if (localModels.size >= 2) item(key = "prefer") {
                Row(Modifier.fillMaxWidth().padding(horizontal = 20.dp, vertical = 8.dp).testTag("local-prefer"), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(12.dp)) {
                    VendorIcon(vendor = Vendor.Local, size = 18.dp)
                    Text(t("Default local model"), Modifier.weight(1f), style = MaterialTheme.typography.bodyLarge)
                    Box {
                        OutlinedButton(onClick = { preferOpen = true }, enabled = canAct && busy.isEmpty(), modifier = Modifier.heightIn(min = 48.dp)) {
                            Text(prefer.ifEmpty { t("Automatic") })
                        }
                        DropdownMenu(expanded = preferOpen, onDismissRequest = { preferOpen = false }) {
                            DropdownMenuItem(text = { Text(t("Automatic")) }, onClick = {
                                preferOpen = false
                                write("prefer", "local.prefer", JsonPrimitive(""))
                            })
                            localModels.forEach { id ->
                                DropdownMenuItem(text = { Text(id) }, onClick = {
                                    preferOpen = false
                                    write("prefer", "local.prefer", JsonPrimitive(id))
                                })
                            }
                        }
                    }
                }
            }
            memory?.let { memoryItems(it, ::answer) }
            if (found.isNotEmpty()) item(key = "found") { SectionHeader(t("Found on this host")) }
            items(found, key = { "found-${it.name}" }) { e ->
                Row(Modifier.fillMaxWidth().padding(horizontal = 20.dp, vertical = 8.dp).testTag("engine-found-${e.name}"), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(12.dp)) {
                    VendorIcon(vendor = Vendor.Local, size = 18.dp)
                    Column(Modifier.weight(1f)) {
                        Text(e.name, style = MaterialTheme.typography.bodyLarge)
                        Text(listOf(e.url, *e.modelsList.map { it.id }.toTypedArray()).joinToString(", "), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                    if (canAct) OutlinedButton(onClick = { add(e) }, enabled = busy.isEmpty(), modifier = Modifier.heightIn(min = 48.dp).testTag("engine-add-${e.name}")) { Text(t("Add")) }
                }
            }
        }
    }
}
