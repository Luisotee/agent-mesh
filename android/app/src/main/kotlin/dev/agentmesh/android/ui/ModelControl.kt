package dev.agentmesh.android.ui

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Button
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Surface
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
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.EFFORTS
import dev.agentmesh.android.derive.currentModel
import dev.agentmesh.android.derive.familiesOf
import dev.agentmesh.android.derive.Vendor
import dev.agentmesh.android.derive.modelChoices
import dev.agentmesh.android.derive.modelLabel
import dev.agentmesh.android.derive.modelLine
import dev.agentmesh.android.derive.pendingText
import dev.agentmesh.android.derive.providersOf
import dev.agentmesh.android.derive.vendorOfKind
import dev.agentmesh.android.derive.vendorOfModel
import dev.agentmesh.gen.agentmesh.v1.Agent
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch

/**
 * The CLI, model and effort an agent runs on, as a chip by the composer: its vendor's mark and what it runs on, or what a
 * reopen under way will run on. For a device that may act, a tap opens the choices, and every one is a single `SwitchAgent`
 * (the host reopens the same conversation): a tier, a model the host lists for the CLI, or an effort.
 */
@Composable
fun ModelChip(runtime: HostRuntime, agent: Agent, canChange: Boolean, modifier: Modifier = Modifier) {
    var open by rememberSaveable(agent.id) { mutableStateOf(false) }
    val pending = pendingText(agent)
    // The label, short ("Opus 5.5 · high"); a reopen under way reads "→ Opus 5.5", in full to a screen reader.
    val text = if (pending.isNotEmpty()) pending.replace(Regex("^Switching to "), "→ ").replace(Regex(" \\(.*\\)…$|…$"), "") else modelLine(agent)
    Surface(
        shape = RoundedCornerShape(16.dp), color = MaterialTheme.colorScheme.surfaceContainerHigh,
        modifier = modifier.then(if (canChange) Modifier.clickable { open = true }.testTag("change-model") else Modifier)
            .then(if (pending.isNotEmpty()) Modifier.semantics { contentDescription = pending } else Modifier),
    ) {
        Row(Modifier.padding(horizontal = 10.dp, vertical = 6.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
            VendorIcon(agent.kind, agent.model, size = 14.dp)
            Text(
                text, Modifier.testTag("runs-on"), style = MaterialTheme.typography.labelMedium, maxLines = 1, overflow = TextOverflow.Ellipsis,
                color = if (pending.isNotEmpty()) stateColors.needs else MaterialTheme.colorScheme.onSurface,
            )
        }
    }
    if (open) ChangeModelSheet(runtime, agent) { open = false }
}

/**
 * The choices, top to bottom: the provider (when the CLI offers more than one), that provider's models (the host's own
 * list and what its tiers try; any other id can be typed), and the effort. A tap is one `SwitchAgent` and closes the
 * sheet; the host's refusal (already on it, at the quota reserve) stays in the sheet. A named model leaves the tiers'
 * quota fallbacks: the mode chooses the class of model.
 */
@OptIn(ExperimentalMaterial3Api::class, ExperimentalLayoutApi::class)
@Composable
private fun ChangeModelSheet(runtime: HostRuntime, agent: Agent, onDismiss: () -> Unit) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    var families by remember { mutableStateOf(emptyList<String>()) }
    var other by remember { mutableStateOf("") }
    var typing by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf("") }
    var busy by remember { mutableStateOf(false) }
    var provider by remember(agent.id) { mutableStateOf<Vendor?>(null) }
    val scope = rememberCoroutineScope()
    // The host's list for this CLI, read when the sheet opens; without it a model is typed.
    LaunchedEffect(agent.kind) {
        try { families = familiesOf(runtime.awaitApi().checkModels(), agent.kind) } catch (e: CancellationException) { throw e } catch (e: Exception) { }
    }
    val models = remember(state.settings, agent.kind, families) { modelChoices(state.settings, agent.kind, families) }
    val providers = remember(agent.kind, agent.model, models) { providersOf(agent.kind, agent.model, models) }
    val shown = provider ?: providers.first()
    val ofProvider = models.filter { vendorOfModel(it) == shown || (vendorOfModel(it) == Vendor.Other && shown == vendorOfKind(agent.kind)) }
    val current = currentModel(agent.model, models)
    val connected = state.conn is dev.agentmesh.android.store.ConnState.Ready
    fun pick(model: String = "", effort: String = "") {
        if (busy) return
        busy = true
        error = ""
        scope.launch {
            try {
                runtime.connectedApi().switchAgent(agent.id, model = model, effort = effort)
                onDismiss()
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                // The host's own words: already on it, at the quota reserve, a free model of a repo that wants none.
                error = say(e)
            } finally {
                busy = false
            }
        }
    }
    ModalBottomSheet(onDismissRequest = { if (!busy) onDismiss() }) {
        Column(Modifier.fillMaxWidth().navigationBarsPadding().testTag("model-sheet"), verticalArrangement = Arrangement.spacedBy(4.dp)) {
            Text("Change ${agent.name}'s model", Modifier.padding(horizontal = 16.dp), style = MaterialTheme.typography.titleMedium)
            Text(
                "Each pick reopens the same conversation: nothing is briefed again. Now: ${modelLine(agent)}",
                Modifier.padding(horizontal = 16.dp), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            LazyColumn(Modifier.fillMaxWidth().padding(vertical = 8.dp), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                if (providers.size > 1) {
                    item { GroupLabel("Provider") }
                    item {
                        FlowRow(Modifier.padding(horizontal = 16.dp), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                            providers.forEach { v ->
                                FilterChip(
                                    selected = v == shown, onClick = { provider = v }, label = { Text(v.label) },
                                    leadingIcon = { VendorIcon(agent.kind, vendor = v, size = 14.dp) }, modifier = Modifier.testTag("provider-${v.name}"),
                                )
                            }
                        }
                    }
                }
                item { GroupLabel("Model") }
                items(ofProvider) { m ->
                    ChoiceRow(modelLabel(m), checked = m == current, enabled = connected && !busy, tag = "model-$m") { pick(model = m) }
                }
                item {
                    Row(Modifier.fillMaxWidth().clickable(enabled = connected && !busy) { typing = !typing }.padding(horizontal = 20.dp, vertical = 10.dp)) {
                        Text(if (typing) "▾ Another model…" else "▸ Another model…", style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                }
                if (typing) item {
                    Column(Modifier.padding(horizontal = 16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                        OutlinedTextField(
                            other, { other = it }, Modifier.fillMaxWidth().testTag("model"), label = { Text("Model") }, singleLine = true,
                            placeholder = { Text("a model id of ${agent.kind}") },
                            supportingText = { Text(if (models.isNotEmpty()) "The models the host lists for ${agent.kind}, or any model id." else "A model name or family.") },
                        )
                        Button(onClick = { pick(model = other.trim()) }, enabled = connected && !busy && other.isNotBlank(), modifier = Modifier.fillMaxWidth().testTag("model-other")) { Text("Switch to it") }
                    }
                }
                item { GroupLabel("Effort") }
                item {
                    FlowRow(Modifier.padding(horizontal = 16.dp), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        EFFORTS.forEach { e ->
                            FilterChip(selected = agent.effort == e, onClick = { pick(effort = e) }, enabled = connected && !busy && agent.effort != e, label = { Text(e) }, modifier = Modifier.testTag("effort-$e"))
                        }
                    }
                }
            }
            if (error.isNotEmpty()) Text(error, Modifier.padding(horizontal = 16.dp).testTag("switch-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            if (!connected) Text("Not connected to the host: reconnect to switch.", Modifier.padding(horizontal = 16.dp).testTag("offline"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            Row(Modifier.fillMaxWidth().padding(horizontal = 8.dp, vertical = 4.dp), horizontalArrangement = Arrangement.End) {
                TextButton(onClick = onDismiss, enabled = !busy) { Text("Close") }
            }
        }
    }
}

@Composable
private fun GroupLabel(text: String) {
    Text(text, Modifier.padding(start = 20.dp, end = 20.dp, top = 10.dp, bottom = 2.dp), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
}

@Composable
private fun ChoiceRow(text: String, checked: Boolean, enabled: Boolean, tag: String, onClick: () -> Unit) {
    Row(
        Modifier.fillMaxWidth().clickable(enabled = enabled, onClick = onClick).padding(horizontal = 20.dp, vertical = 10.dp).testTag(tag),
        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Text(if (checked) "✓" else " ", style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.primary)
        Text(text, style = MaterialTheme.typography.bodyMedium, color = if (enabled) MaterialTheme.colorScheme.onSurface else MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
    }
}
