package dev.agentmesh.android.ui.settings

import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Checkbox
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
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
import androidx.compose.runtime.saveable.rememberSaveable
import dev.agentmesh.android.derive.hostLocalEngines
import dev.agentmesh.android.derive.displayChord
import dev.agentmesh.android.derive.sameChord
import dev.agentmesh.android.derive.settingsSections
import dev.agentmesh.android.ui.motionItem
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.net.toJson
import dev.agentmesh.android.net.toValue
import dev.agentmesh.android.ui.SectionHeader
import dev.agentmesh.android.ui.collectAsStateWithLifecycleCompat
import dev.agentmesh.android.ui.inScaffold
import dev.agentmesh.gen.agentmesh.v1.Setting
import kotlinx.coroutines.launch
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonPrimitive

/** The host's settings, the same from every device: a list generated from the schemas the host sends. */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun HostSettingsScreen(runtime: HostRuntime, onAccounts: () -> Unit = {}, onLocal: () -> Unit = {}, onPlugins: () -> Unit = {}, onKnowledge: () -> Unit = {}, focusKey: String = "", focusGroup: String = "", onBack: () -> Unit) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    // A key chord (`app.keys.*`) is set by pressing it: listed only while a hardware keyboard is there to press it on.
    val keyboard = hasKeyboard()
    val shown = remember(state.settings, keyboard) { state.settings.values.filter { keyboard || !isShortcut(it) } }
    val hidden = state.settings.size - shown.size
    val sections = remember(shown) { settingsSections(shown) }
    // The groups whose advanced settings are open.
    var unfolded by rememberSaveable { mutableStateOf(emptyList<String>()) }
    // An agent brought the user to one setting (`mesh open-view --view settings --key …`): open its group if the setting
    // is filed under Advanced, scroll its row into view and mark it (below), as the desktop does. An ask that names
    // only a section (`--target`, the desktop's filter query; this screen has no search box) scrolls to that section's
    // header instead; a target that is itself a setting key (the old form) still lands on that setting.
    val groupAsk = focusGroup.trim()
    val keyAsk = focusKey.ifEmpty {
        if (sections.any { sec -> sec.shown.any { it.key == groupAsk } || sec.advanced.any { it.key == groupAsk } }) groupAsk else ""
    }
    val listState = rememberLazyListState()
    val hasLocal = hostLocalEngines(state.daemon) != null
    LaunchedEffect(keyAsk, sections) {
        if (keyAsk.isEmpty()) return@LaunchedEffect
        val group = sections.firstOrNull { it.advanced.any { s -> s.key == keyAsk } && it.shown.none { s -> s.key == keyAsk } }?.group
        if (group != null && group !in unfolded) unfolded = unfolded + group
    }
    val focusIndex = if (keyAsk.isEmpty() && groupAsk.isEmpty()) -1 else run {
        var i = (if (state.daemon?.updateAvailable == true) 1 else 0) + (if (hasLocal) 1 else 0) + 3 // items before the first group header: update row (when there), Accounts, Local engines (when the host reports them), Plugins, Knowledge
        var found = -1
        for ((group, listed, advanced) in sections) {
            val header = i; i++ // the group header
            if (keyAsk.isEmpty() && group.equals(groupAsk, ignoreCase = true)) { found = header; break }
            val at = listed.indexOfFirst { it.key == keyAsk }
            if (at >= 0) { found = header + 1 + at; break }
            i += listed.size
            if (advanced.isNotEmpty()) {
                val toggle = i; i++ // the Advanced toggle
                val advAt = advanced.indexOfFirst { it.key == keyAsk }
                if (advAt >= 0 && group in unfolded) { found = toggle + 1 + advAt; break }
                if (group in unfolded) i += advanced.size
            }
        }
        found
    }
    LaunchedEffect(focusIndex) {
        if (focusIndex >= 0) listState.scrollToItem(focusIndex)
    }
    var editing by remember { mutableStateOf<String?>(null) }
    Scaffold(topBar = {
        TopAppBar(title = { Text("${runtime.host?.name ?: "Host"} settings") }, navigationIcon = { IconButton(onClick = onBack) { Icon(Icons.AutoMirrored.Filled.ArrowBack, "Back") } })
    }) { pad ->
        if (sections.isEmpty()) {
            Text("The host's settings load once it is connected.", Modifier.padding(pad).padding(16.dp), color = MaterialTheme.colorScheme.onSurfaceVariant)
        } else {
            LazyColumn(state = listState, modifier = Modifier.inScaffold(pad).fillMaxSize()) {
                if (state.daemon?.updateAvailable == true) item(key = "update") { UpdateRow(runtime) }
                item(key = "accounts") {
                    Column(Modifier.fillMaxWidth().clickable(onClick = onAccounts).padding(horizontal = 16.dp, vertical = 10.dp).testTag("open-accounts")) {
                        Text("Accounts", style = MaterialTheme.typography.bodyMedium)
                        Text("The subscriptions agents may run on, beside your own login: add, rename, order, log in, remove.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                }
                if (hasLocal) item(key = "local") {
                    Column(Modifier.fillMaxWidth().clickable(onClick = onLocal).padding(horizontal = 16.dp, vertical = 10.dp).testTag("open-local")) {
                        Text("Local engines", style = MaterialTheme.typography.bodyMedium)
                        Text("Model servers on this host: what each serves, turn one off to free the GPU, add one found here.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                }
                item(key = "plugins") {
                    Column(Modifier.fillMaxWidth().clickable(onClick = onPlugins).padding(horizontal = 16.dp, vertical = 10.dp).testTag("open-plugins")) {
                        Text("Plugins", style = MaterialTheme.typography.bodyMedium)
                        Text("Skills and profiles the host loads into its agents: list, install, remove.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                }
                item(key = "knowledge") {
                    Column(Modifier.fillMaxWidth().clickable(onClick = onKnowledge).padding(horizontal = 16.dp, vertical = 10.dp).testTag("open-knowledge")) {
                        Text("Knowledge", style = MaterialTheme.typography.bodyMedium)
                        Text("Your servers and notes agents are told of, and the secrets they may use but never read.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                }
                sections.forEach { (group, listed, advanced) ->
                    item(key = "g:$group") { SectionHeader(group) }
                    items(listed, key = { it.key }) { s -> SettingRow(s, motionItem(), focused = s.key == keyAsk) { editing = s.key } }
                    if (advanced.isNotEmpty()) {
                        val open = group in unfolded
                        item(key = "a:$group") {
                            Text(
                                "Advanced (${advanced.size}) ${if (open) "▾" else "▸"}",
                                motionItem().fillMaxWidth().clickable { unfolded = if (open) unfolded - group else unfolded + group }
                                    .padding(horizontal = 16.dp, vertical = 12.dp).testTag("advanced-$group"),
                                style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }
                        if (open) items(advanced, key = { it.key }) { s -> SettingRow(s, motionItem(), focused = s.key == keyAsk) { editing = s.key } }
                    }
                }
                if (hidden > 0) item(key = "hidden-keys") {
                    Text(
                        "$hidden keyboard shortcuts (the desktop's) are not shown here: a phone has no keyboard to press them on. Attach one, or set them in the desktop app.",
                        Modifier.padding(16.dp).testTag("hidden-shortcuts"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            }
        }
    }
    state.settings[editing]?.let { s -> SettingDialog(runtime, s, state.settings.values, keyboard, onClose = { editing = null }) }
}

/** A setting whose value is a key chord (`app.keys.*`). */
fun isShortcut(s: Setting): Boolean = s.schema.type == "shortcut"

/** What a setting is called: the host's label, or its key for a host that sends none. */
fun labelOf(s: Setting): String = s.schema.label.ifEmpty { s.key }

/** What else already has a chord, by its label: a composer key and a window shortcut act apart, each clashing only with its own kind. */
private fun takenBy(all: Collection<Setting>, s: Setting, chord: String): String? =
    all.firstOrNull { it.key != s.key && it.schema.type == s.schema.type && sameChord(toText(Control.Text, it.value.toJson()), chord) }?.let(::labelOf)

private fun valueText(s: Setting): String {
    val c = controlFor(s.schema.type, s.schema.choicesList)
    val raw = toText(c, s.value.toJson())
    if (c is Control.Chord) return if (raw.isEmpty()) "Not bound" else displayChord(raw)
    val t = raw.replace('\n', ' ')
    return if (t.length > 60) t.take(59) + "…" else t
}

@Composable
private fun SettingRow(s: Setting, modifier: Modifier = Modifier, focused: Boolean = false, onClick: () -> Unit) {
    // A row an agent brought the user to (`--key`) is marked with the selected tint, as the desktop rings it.
    val bg = if (focused) Modifier.background(MaterialTheme.colorScheme.secondaryContainer) else Modifier
    Column(bg.then(modifier).fillMaxWidth().clickable(onClick = onClick).padding(horizontal = 16.dp, vertical = 10.dp)) {
        Text(labelOf(s), style = MaterialTheme.typography.bodyMedium)
        Text(s.schema.summary, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        Text(
            valueText(s) + when {
                s.isSet -> "  · Yours"
                s.defaultSource.startsWith("maintainers:") -> "  · Maintainers' · serial " + s.defaultSource.removePrefix("maintainers:")
                else -> "  (default)"
            },
            style = MaterialTheme.typography.labelMedium, color = if (s.isSet) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.onSurfaceVariant,
        )
    }
}

@Composable
private fun SettingDialog(runtime: HostRuntime, s: Setting, all: Collection<Setting>, keyboard: Boolean, onClose: () -> Unit) {
    val control = remember(s.key) { controlFor(s.schema.type, s.schema.choicesList) }
    var text by remember(s.key) { mutableStateOf(toText(control, s.value.toJson())) }
    var flag by remember(s.key) { mutableStateOf(s.value.toJson().asBool()) }
    var picked by remember(s.key) { mutableStateOf(s.value.toJson().asStrings().toSet()) }
    var error by remember(s.key) { mutableStateOf<String?>(null) }
    var busy by remember(s.key) { mutableStateOf(false) }
    val scope = rememberCoroutineScope()

    fun send(block: suspend () -> Unit) {
        busy = true; error = null
        scope.launch {
            try { block(); onClose() } catch (e: Exception) { error = e.message ?: e.javaClass.simpleName }
            busy = false
        }
    }

    AlertDialog(
        onDismissRequest = onClose,
        title = { Text(labelOf(s)) },
        text = {
            Column {
                Text(s.schema.summary, style = MaterialTheme.typography.bodySmall)
                // The key is what `mesh settings` and an agent call it by.
                if (labelOf(s) != s.key) Text(s.key, style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                if (s.schema.restart) Text("Read when the host starts: a change applies at its next restart.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                when (control) {
                    Control.Bool -> Row(Modifier.padding(top = 12.dp), verticalAlignment = Alignment.CenterVertically) {
                        Switch(flag, { flag = it }); Text(if (flag) "On" else "Off", Modifier.padding(start = 12.dp))
                    }
                    is Control.Select -> {
                        var open by remember { mutableStateOf(false) }
                        OutlinedButton(onClick = { open = true }, Modifier.padding(top = 12.dp)) { Text(text.ifEmpty { "choose" }) }
                        DropdownMenu(open, { open = false }) {
                            control.choices.forEach { c -> DropdownMenuItem(text = { Text(c) }, onClick = { text = c; open = false }) }
                        }
                    }
                    is Control.Multi -> Column(Modifier.padding(top = 8.dp)) {
                        control.choices.forEach { c ->
                            Row(Modifier.fillMaxWidth().clickable { picked = if (c in picked) picked - c else picked + c }, verticalAlignment = Alignment.CenterVertically) {
                                Checkbox(c in picked, { picked = if (it) picked + c else picked - c }); Text(c)
                            }
                        }
                    }
                    is Control.Chord -> if (keyboard) ShortcutRecorder(text, control.bare, { chord -> takenBy(all, s, chord) }, { text = it }, onClose)
                    else OutlinedTextField(text, { text = it }, Modifier.fillMaxWidth().padding(top = 12.dp), singleLine = true)
                    else -> OutlinedTextField(
                        text, { text = it }, Modifier.fillMaxWidth().padding(top = 12.dp),
                        singleLine = control is Control.Number || control == Control.Text,
                        minLines = if (control == Control.Lines || control == Control.RawJson) 3 else 1,
                        supportingText = { if (control == Control.Lines) Text("One entry per line") },
                    )
                }
                error?.let { Text(it, color = MaterialTheme.colorScheme.error, modifier = Modifier.padding(top = 8.dp)) }
            }
        },
        confirmButton = {
            TextButton(enabled = !busy, onClick = {
                val value: JsonElement = when (control) {
                    Control.Bool -> JsonPrimitive(flag)
                    is Control.Multi -> kotlinx.serialization.json.JsonArray(control.choices.filter { it in picked }.map(::JsonPrimitive))
                    is Control.Select, is Control.Chord -> JsonPrimitive(text)
                    else -> when (val p = fromText(s.schema.type, control, text)) {
                        is Parsed.Ok -> p.value
                        is Parsed.Bad -> { error = p.error; return@TextButton }
                    }
                }
                send { runtime.setSetting(s.key, value.toValue()) }
            }) { Text("Save") }
        },
        dismissButton = {
            Row {
                if (s.isSet) TextButton(enabled = !busy, onClick = { send { runtime.resetSetting(s.key) } }) { Text(if (s.defaultSource.startsWith("maintainers:")) "Follow maintainers" else "Reset to default") }
                TextButton(onClick = onClose) { Text("Cancel") }
            }
        },
    )
}

/** A newer release is out (`Hello.update_available`): offers to install it. meshd verifies the signed release, installs it and restarts itself. */
@Composable
private fun UpdateRow(runtime: HostRuntime) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val daemon = state.daemon ?: return
    val scope = rememberCoroutineScope()
    var busy by remember { mutableStateOf(false) }
    var started by remember { mutableStateOf(false) }
    var note by remember { mutableStateOf("") }
    var failed by remember { mutableStateOf(false) }
    Row(Modifier.fillMaxWidth().padding(horizontal = 16.dp, vertical = 10.dp), verticalAlignment = Alignment.CenterVertically) {
        Column(Modifier.weight(1f)) {
            Text("agent-mesh ${daemon.latestVersion} is available", style = MaterialTheme.typography.bodyMedium)
            Text(
                note.ifEmpty { "This host runs ${daemon.version}." },
                style = MaterialTheme.typography.bodySmall,
                color = if (failed) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
        OutlinedButton(enabled = !busy && !started, onClick = {
            busy = true
            scope.launch {
                try {
                    failed = false
                    val r = runtime.updateDaemon(force = true)
                    if (r.installing) {
                        note = r.message.ifEmpty { "Installing: the host restarts itself and the app reconnects." }
                        started = true
                    } else {
                        failed = true
                        note = r.lastError.ifEmpty { r.message.ifEmpty { "The host did not start the update." } }
                    }
                } catch (e: Exception) {
                    failed = true
                    note = e.message ?: "Could not start the update."
                } finally {
                    busy = false
                }
            }
        }) { Text(if (busy) "Starting…" else "Update") }
    }
}
