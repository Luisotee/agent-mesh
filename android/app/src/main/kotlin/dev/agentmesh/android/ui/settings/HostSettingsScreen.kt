package dev.agentmesh.android.ui.settings

import dev.agentmesh.android.lang.tn
import dev.agentmesh.android.lang.tr
import dev.agentmesh.android.ui.Menu
import dev.agentmesh.android.ui.Lucide
import dev.agentmesh.android.ui.home.FoldRow
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.heightIn
import dev.agentmesh.android.ui.PageBar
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
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Checkbox
import androidx.compose.material3.DropdownMenuItem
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
import dev.agentmesh.android.ui.ConfirmDialog
import dev.agentmesh.android.ui.SectionHeader
import dev.agentmesh.android.ui.collectAsStateWithLifecycleCompat
import dev.agentmesh.android.ui.inScaffold
import dev.agentmesh.gen.agentmesh.v1.Setting
import kotlinx.coroutines.launch
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonPrimitive
import dev.agentmesh.android.lang.t

/** The host's settings, the same from every device: a list generated from the schemas the host sends. */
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
        PageBar(runtime.host?.name ?: t("Host"), onBack)
    }) { pad ->
        if (sections.isEmpty()) {
            Text(t("The host's settings load once it is connected."), Modifier.padding(pad).padding(16.dp), color = MaterialTheme.colorScheme.onSurfaceVariant)
        } else {
            LazyColumn(state = listState, modifier = Modifier.inScaffold(pad).fillMaxSize()) {
                if (state.daemon?.updateAvailable == true) item(key = "update") { UpdateRow(runtime) }
                item(key = "accounts") { PageRow(Lucide.Users, t("Accounts"), Modifier.testTag("open-accounts"), onClick = onAccounts) }
                if (hasLocal) item(key = "local") { PageRow(Lucide.Cpu, t("Local engines"), Modifier.testTag("open-local"), onClick = onLocal) }
                item(key = "plugins") { PageRow(Lucide.Puzzle, t("Plugins"), Modifier.testTag("open-plugins"), onClick = onPlugins) }
                item(key = "knowledge") { PageRow(Lucide.BookOpen, t("Knowledge and secrets"), Modifier.testTag("open-knowledge"), onClick = onKnowledge) }
                sections.forEach { (group, listed, advanced) ->
                    item(key = "g:$group") { SectionHeader(tr(group)) }
                    items(listed, key = { it.key }) { s -> SettingRow(s, motionItem(), focused = s.key == keyAsk) { editing = s.key } }
                    if (advanced.isNotEmpty()) {
                        val open = group in unfolded
                        item(key = "a:$group") {
                            FoldRow(t("Advanced"), open, { unfolded = if (open) unfolded - group else unfolded + group }, motionItem().padding(horizontal = 8.dp).testTag("advanced-$group"))
                        }
                        if (open) items(advanced, key = { it.key }) { s -> SettingRow(s, motionItem(), focused = s.key == keyAsk) { editing = s.key } }
                    }
                }
                if (hidden > 0) item(key = "hidden-keys") {
                    Text(
                        tn("{n} keyboard shortcuts show with a keyboard attached.", "{n} keyboard shortcuts show with a keyboard attached.", hidden),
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
fun labelOf(s: Setting): String = tr(s.schema.label.ifEmpty { s.key })

/** What else already has a chord, by its label: a composer key and a window shortcut act apart, each clashing only with its own kind. */
private fun takenBy(all: Collection<Setting>, s: Setting, chord: String): String? =
    all.firstOrNull { it.key != s.key && it.schema.type == s.schema.type && sameChord(toText(Control.Text(), it.value.toJson()), chord) }?.let(::labelOf)

private fun valueText(s: Setting): String {
    val c = controlFor(s.schema.type, s.schema.choicesList, s.schema.unit, s.schema.zero)
    if (c is Control.Number || c is Control.Text) {
        val shown = valuePreview(c, s.value.toJson())
        if (shown.isNotEmpty()) return shown
    }
    val raw = toText(c, s.value.toJson())
    if (c is Control.Chord) return if (raw.isEmpty()) t("Not bound") else displayChord(raw)
    val line = raw.replace('\n', ' ')
    return if (line.isBlank()) t("Not set") else if (line.length > 60) line.take(59) + "…" else line
}

@Composable
private fun SettingRow(s: Setting, modifier: Modifier = Modifier, focused: Boolean = false, onClick: () -> Unit) {
    // A row an agent brought the user to (`--key`) is marked with the selected tint, as the desktop rings it.
    val bg = if (focused) Modifier.background(MaterialTheme.colorScheme.secondaryContainer) else Modifier
    Column(bg.then(modifier).fillMaxWidth().heightIn(min = 56.dp).clickable(onClick = onClick).padding(horizontal = 20.dp, vertical = 10.dp), verticalArrangement = Arrangement.spacedBy(2.dp, Alignment.CenterVertically)) {
        Text(labelOf(s), style = MaterialTheme.typography.bodyLarge)
        // A value the user set stands out; the maintainers' default says whose it is.
        Text(
            if (!s.isSet && s.defaultSource.startsWith("maintainers:")) t("{value} (maintainers' default)", "value" to valueText(s)) else valueText(s),
            style = MaterialTheme.typography.bodyMedium, color = if (s.isSet) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.onSurfaceVariant,
        )
    }
}

private sealed interface SettingConfirm {
    data object Reset : SettingConfirm
    data class Clear(val value: JsonElement) : SettingConfirm
}

private fun resetReason(s: Setting): String {
    val control = controlFor(s.schema.type, s.schema.choicesList, s.schema.unit, s.schema.zero)
    val current = valuePreview(control, s.value.toJson(), ::displayChord)
    val fallback = valuePreview(control, s.default.toJson(), ::displayChord)
    val maintainers = s.defaultSource.startsWith("maintainers:")
    val secret = isSecretName(s)
    return when {
        current.isNotEmpty() && fallback.isNotEmpty() -> if (secret) {
            t("Replaces “{current}” with the default ({fallback}). The stored secret itself stays.", "current" to current, "fallback" to fallback)
        } else {
            t("Replaces “{current}” with the default ({fallback}).", "current" to current, "fallback" to fallback)
        }
        current.isNotEmpty() && maintainers -> if (secret) {
            t("Removes “{current}” and follows the maintainers’ default. The stored secret itself stays.", "current" to current)
        } else {
            t("Removes “{current}” and follows the maintainers’ default.", "current" to current)
        }
        current.isNotEmpty() -> if (secret) {
            t("Removes “{current}” and leaves it unset. The stored secret itself stays.", "current" to current)
        } else {
            t("Removes “{current}” and leaves it unset.", "current" to current)
        }
        fallback.isNotEmpty() -> if (secret) {
            t("Replaces the empty value you set with the default ({fallback}). The stored secret itself stays.", "fallback" to fallback)
        } else {
            t("Replaces the empty value you set with the default ({fallback}).", "fallback" to fallback)
        }
        maintainers -> if (secret) {
            t("Clears what you set and follows the maintainers’ default. The stored secret itself stays.")
        } else {
            t("Clears what you set and follows the maintainers’ default.")
        }
        else -> if (secret) {
            t("Clears what you set and falls back to the default. The stored secret itself stays.")
        } else {
            t("Clears what you set and falls back to the default.")
        }
    }
}

private fun clearReason(s: Setting, current: String): String = if (isSecretName(s)) {
    t("Removes “{current}” and leaves it empty. The stored secret itself stays.", "current" to current)
} else {
    t("Removes “{current}” and leaves it empty.", "current" to current)
}

@Composable
private fun SettingDialog(runtime: HostRuntime, s: Setting, all: Collection<Setting>, keyboard: Boolean, onClose: () -> Unit) {
    val control = remember(s.key) { controlFor(s.schema.type, s.schema.choicesList, s.schema.unit, s.schema.zero) }
    var text by remember(s.key) { mutableStateOf(toText(control, s.value.toJson())) }
    var flag by remember(s.key) { mutableStateOf(s.value.toJson().asBool()) }
    var picked by remember(s.key) { mutableStateOf(s.value.toJson().asStrings().toSet()) }
    var error by remember(s.key) { mutableStateOf<String?>(null) }
    var busy by remember(s.key) { mutableStateOf(false) }
    var confirm by remember(s.key) { mutableStateOf<SettingConfirm?>(null) }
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
                if (s.schema.restart) Text(t("Read when the host starts: a change applies at its next restart."), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                when (control) {
                    Control.Bool -> Row(Modifier.padding(top = 12.dp), verticalAlignment = Alignment.CenterVertically) {
                        Switch(flag, { flag = it }); Text(if (flag) t("On") else t("Off"), Modifier.padding(start = 12.dp))
                    }
                    is Control.Select -> {
                        var open by remember { mutableStateOf(false) }
                        OutlinedButton(onClick = { open = true }, Modifier.padding(top = 12.dp)) { Text(text.ifEmpty { t("choose") }) }
                        Menu(open, { open = false }) {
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
                        singleLine = control is Control.Number || control is Control.Text,
                        minLines = if (control == Control.Lines || control == Control.RawJson) 3 else 1,
                        supportingText = {
                            val hint = unitHint(control)
                            if (control == Control.Lines) Text(t("One entry per line")) else if (hint != null) Text(hint)
                        },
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
                if (asksOnReset(s) && !isEmptyValue(s.value.toJson()) && isEmptyValue(value)) {
                    confirm = SettingConfirm.Clear(value)
                } else {
                    send { runtime.setSetting(s.key, value.toValue()) }
                }
            }) { Text(t("Save")) }
        },
        dismissButton = {
            Row {
                if (s.isSet) TextButton(enabled = !busy, onClick = {
                    if (asksOnReset(s)) confirm = SettingConfirm.Reset else send { runtime.resetSetting(s.key) }
                }) { Text(if (s.defaultSource.startsWith("maintainers:")) t("Follow maintainers") else t("Reset to default")) }
                TextButton(onClick = onClose) { Text(t("Cancel")) }
            }
        },
    )
    when (val c = confirm) {
        SettingConfirm.Reset -> ConfirmDialog(
            t("Reset {name}?", "name" to labelOf(s)),
            resetReason(s),
            if (s.defaultSource.startsWith("maintainers:")) t("Follow maintainers") else t("Reset"),
            onConfirm = { confirm = null; send { runtime.resetSetting(s.key) } },
            onDismiss = { confirm = null },
        )
        is SettingConfirm.Clear -> ConfirmDialog(
            t("Clear {name}?", "name" to labelOf(s)),
            clearReason(s, valuePreview(control, s.value.toJson(), ::displayChord)),
            t("Clear"),
            onConfirm = { confirm = null; send { runtime.setSetting(s.key, c.value.toValue()) } },
            onDismiss = { confirm = null },
        )
        null -> {}
    }
}

/** A newer release is out (`Hello.update_available`): offers to install it. meshd verifies the signed release, installs it and restarts itself. */
@Composable
private fun UpdateRow(runtime: HostRuntime) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val daemon = state.daemon ?: return
    val scope = rememberCoroutineScope()
    val uri = androidx.compose.ui.platform.LocalUriHandler.current
    var busy by remember { mutableStateOf(false) }
    var started by remember { mutableStateOf(false) }
    var note by remember { mutableStateOf("") }
    var failed by remember { mutableStateOf(false) }
    Row(Modifier.fillMaxWidth().padding(horizontal = 20.dp, vertical = 10.dp), verticalAlignment = Alignment.CenterVertically) {
        Column(Modifier.weight(1f)) {
            Text(t("agent-mesh {version} is available", "version" to daemon.latestVersion), style = MaterialTheme.typography.bodyMedium)
            Text(
                note.ifEmpty { t("This host runs {version}.", "version" to daemon.version) },
                style = MaterialTheme.typography.bodySmall,
                color = if (failed) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Text(
                t("Release notes"),
                Modifier.padding(top = 4.dp).clickable { uri.openUri(releaseUrl(daemon.latestVersion)) },
                style = MaterialTheme.typography.labelLarge,
                color = MaterialTheme.colorScheme.primary,
            )
        }
        OutlinedButton(enabled = !busy && !started, onClick = {
            busy = true
            scope.launch {
                try {
                    failed = false
                    val r = runtime.updateDaemon(force = true)
                    if (r.installing) {
                        note = r.message.ifEmpty { t("Installing: the host restarts itself and the app reconnects.") }
                        started = true
                    } else {
                        failed = true
                        note = r.lastError.ifEmpty { r.message.ifEmpty { t("The host did not start the update.") } }
                    }
                } catch (e: Exception) {
                    failed = true
                    note = e.message ?: t("Could not start the update.")
                } finally {
                    busy = false
                }
            }
        }) { Text(if (busy) t("Starting…") else t("Update")) }
    }
}
