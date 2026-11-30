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
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.EFFORTS
import dev.agentmesh.android.derive.currentFamily
import dev.agentmesh.android.derive.familiesOf
import dev.agentmesh.android.derive.pendingText
import dev.agentmesh.android.derive.profileRefOf
import dev.agentmesh.android.derive.profilesOf
import dev.agentmesh.android.derive.runsOn
import dev.agentmesh.android.derive.tiersOf
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentPhase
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
    val profileText = agent.profile.ifEmpty { agent.execProfile }
    val base = if (pending.isNotEmpty()) pending.replace(Regex("^Switching to "), "→ ").replace(Regex(" \\(.*\\)…$|…$"), "") else runsOn(agent).ifEmpty { agent.kind }
    val text = base + (if (profileText.isNotEmpty()) " · $profileText" else "")
    Surface(
        shape = RoundedCornerShape(16.dp), color = MaterialTheme.colorScheme.surfaceContainerHigh,
        modifier = modifier.then(if (canChange) Modifier.clickable { open = true }.testTag("change-model") else Modifier),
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

/** A reopen under way ("Switching to …"); nothing when none is. */
@Composable
fun PendingSwitch(agent: Agent, modifier: Modifier = Modifier) {
    val pending = pendingText(agent)
    if (pending.isNotEmpty()) Text(pending, modifier.testTag("pending-switch"), style = MaterialTheme.typography.bodySmall, color = stateColors.needs)
}

/**
 * The choices, as the desktop's model menu has them: the tiers this host defines for the CLI, the model families the host
 * lists (and any other id typed), and the efforts. A tap is one `SwitchAgent` and closes the sheet; the host's refusal
 * (already on it, at the quota reserve) stays in the sheet.
 */
@OptIn(ExperimentalMaterial3Api::class, ExperimentalLayoutApi::class)
@Composable
private fun ChangeModelSheet(runtime: HostRuntime, agent: Agent, onDismiss: () -> Unit) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val tiers = remember(state.settings.keys, agent.kind) { tiersOf(state.settings.keys, agent.kind) }
    val profiles = remember(state.profiles, agent.kind) { profilesOf(state.profiles, agent.kind) }
    // An executing worker keeps its planning tier in `tier` and runs on `execTier` (the desktop's runTier); its pick
    // is its execution profile then.
    val runTier = if (agent.phase == AgentPhase.AGENT_PHASE_EXECUTING && agent.execTier.isNotEmpty()) agent.execTier else agent.tier
    val runProfile = if (agent.phase == AgentPhase.AGENT_PHASE_EXECUTING && agent.execProfile.isNotEmpty()) agent.execProfile else agent.profile
    var families by remember { mutableStateOf(emptyList<String>()) }
    var other by remember { mutableStateOf("") }
    var typing by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf("") }
    var busy by remember { mutableStateOf(false) }
    val scope = rememberCoroutineScope()
    // The host's list for this CLI, read when the sheet opens; without it a model is typed.
    LaunchedEffect(agent.kind) {
        try { families = familiesOf(runtime.awaitApi().checkModels(), agent.kind) } catch (e: CancellationException) { throw e } catch (e: Exception) { }
    }
    val current = remember(families, agent.model) { currentFamily(families, agent.model) }
    val connected = state.conn is dev.agentmesh.android.store.ConnState.Ready
    fun pick(tier: String = "", model: String = "", effort: String = "", profile: String = "") {
        if (busy) return
        busy = true
        error = ""
        scope.launch {
            try {
                runtime.connectedApi().switchAgent(agent.id, tier = tier, model = model, effort = effort, profile = profile)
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
                    "Each pick reopens the same conversation: nothing is briefed again. Now: ${runsOn(agent).ifEmpty { agent.kind }}${if (runTier.isNotEmpty()) " (tier ${runTier})" else ""}",
                    Modifier.padding(horizontal = 16.dp), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                LazyColumn(Modifier.fillMaxWidth().padding(vertical = 8.dp), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                    item { GroupLabel("Tier") }
                    items(tiers) { t ->
                        ChoiceRow("/tier $t", checked = runTier == t, enabled = connected && !busy, tag = "tier-$t") { pick(tier = t) }
                    }
                    if (profiles.isNotEmpty()) {
                        item { GroupLabel("Profile") }
                        items(profiles) { p ->
                            val ref = profileRefOf(p)
                            ChoiceRow(p.name, checked = ref == runProfile, enabled = connected && !busy, tag = "profile-$ref") { pick(profile = ref) }
                        }
                    }
                    item { GroupLabel("Model") }
                    items(families) { f ->
                        ChoiceRow(f, checked = f == current, enabled = connected && !busy, tag = "model-$f") { pick(model = f) }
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
                                supportingText = { Text(if (families.isNotEmpty()) "The families the host lists for ${agent.kind}, or any model id." else "A model name or family.") },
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
