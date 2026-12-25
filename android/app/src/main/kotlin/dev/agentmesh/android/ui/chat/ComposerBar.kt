package dev.agentmesh.android.ui.chat

import dev.agentmesh.android.ui.Menu
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.FilledIconButton
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButtonDefaults
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.repeatOnLifecycle
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.Pace
import dev.agentmesh.android.derive.QuotaTone
import dev.agentmesh.android.derive.contextMeter
import dev.agentmesh.android.derive.contextTone
import dev.agentmesh.android.derive.effortLabel
import dev.agentmesh.android.derive.effortsOf
import dev.agentmesh.android.derive.markPct
import dev.agentmesh.android.derive.paceOf
import dev.agentmesh.android.derive.sizeText
import dev.agentmesh.android.ui.LocalTone
import dev.agentmesh.android.ui.Lucide
import dev.agentmesh.android.ui.rail
import dev.agentmesh.android.ui.rememberModelChoices
import dev.agentmesh.android.ui.stateColors
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.GetAgentProgressResponse
import dev.agentmesh.gen.agentmesh.v1.SetModeResponse
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tr

/** The one composer's box: what stands above the words, the words, and the row of what they are sent with. */
@Composable
fun ComposerBox(modifier: Modifier = Modifier, content: @Composable ColumnScope.() -> Unit) {
    val shape = RoundedCornerShape(28.dp)
    Column(modifier.fillMaxWidth().clip(shape).background(rail.field).border(1.dp, rail.fieldLine, shape), content = content)
}

/** A choice in the composer's row (the model, the effort, the pace): its mark and its word, or the mark alone where there is no room. */
@Composable
fun ComposerChoice(what: String, value: String, onClick: () -> Unit, modifier: Modifier = Modifier, enabled: Boolean = true, showValue: Boolean = true, icon: (@Composable () -> Unit)?) {
    TextButton(
        onClick, modifier.widthIn(min = 48.dp).heightIn(min = 48.dp).semantics { contentDescription = t("{what}: {value}", "what" to what, "value" to value) }, enabled = enabled, contentPadding = PaddingValues(horizontal = 6.dp),
        colors = androidx.compose.material3.ButtonDefaults.textButtonColors(contentColor = MaterialTheme.colorScheme.onSurface),
    ) {
        icon?.invoke()
        if (showValue) Text(value, Modifier.padding(start = if (icon != null) 6.dp else 0.dp), style = MaterialTheme.typography.bodyMedium, fontWeight = androidx.compose.ui.text.font.FontWeight.SemiBold, maxLines = 1, overflow = TextOverflow.Ellipsis)
    }
}

@Composable
fun ChoiceIcon(icon: ImageVector) = Icon(icon, null, Modifier.size(15.dp))

fun paceIcon(p: Pace): ImageVector = when (p) { Pace.Patient -> Lucide.Hourglass; Pace.Normal -> Lucide.Gauge; Pace.Urgent -> Lucide.Flame }

/** Send, or Stop while there is a turn to stop: the round button at the composer's right. */
@Composable
fun SendButton(stop: Boolean, what: String, onClick: () -> Unit, enabled: Boolean, tag: String) {
    FilledIconButton(
        onClick, Modifier.size(48.dp).padding(2.dp).testTag(tag), enabled = enabled, shape = CircleShape,
        colors = IconButtonDefaults.filledIconButtonColors(containerColor = LocalTone.current.color, contentColor = rail.ink, disabledContainerColor = rail.soft),
    ) {
        if (stop) Box(Modifier.size(14.dp).background(rail.ink, RoundedCornerShape(3.dp)).semantics { contentDescription = what })
        else Icon(Lucide.ArrowUp, what, Modifier.size(20.dp))
    }
}

/** A live agent's effort, changed in its own conversation (one `SwitchAgent`): the levels its model takes. */
@Composable
fun EffortChoice(runtime: HostRuntime, agent: Agent, enabled: Boolean, mark: Boolean, onError: (String) -> Unit, modifier: Modifier = Modifier) {
    val now = agent.effort.ifEmpty { agent.observedEffort }
    var open by remember { mutableStateOf(false) }
    val scope = rememberCoroutineScope()
    Box(modifier) {
        ComposerChoice(t("Effort"), if (now.isEmpty()) t("Default") else effortLabel(now), { open = true }, Modifier.testTag("effort"), enabled, icon = if (mark) ({ ChoiceIcon(Lucide.Brain) }) else null)
        Menu(open, { open = false }) {
            val clis = rememberModelChoices(runtime, agent = agent.id)
            val efforts = effortsOf(clis?.firstOrNull { it.kind == agent.kind }, agent.model.ifEmpty { agent.observedModel })
            efforts.forEach { e ->
                CheckItem(effortLabel(e), e == now, "effort-$e") {
                    open = false
                    if (e != now) scope.launch { try { runtime.connectedApi().switchAgent(agent.id, effort = e) } catch (x: CancellationException) { throw x } catch (x: Exception) { onError(say(x)) } }
                }
            }
            if (efforts.isEmpty()) CheckItem(t("This model takes no effort"), false, "effort-none", enabled = false) {}
        }
    }
}

/** The pace of the lead's run (`SetMode`): its own, or the project's. */
@Composable
fun PaceChoice(runtime: HostRuntime, runId: String, runPace: String, enabled: Boolean, showValue: Boolean, onError: (String) -> Unit) {
    var now by remember(runId) { mutableStateOf<SetModeResponse?>(null) }
    var open by remember { mutableStateOf(false) }
    val scope = rememberCoroutineScope()
    fun set(pace: String) { scope.launch { try { now = runtime.connectedApi().setMode(runId = runId, pace = pace) } catch (e: CancellationException) { throw e } catch (e: Exception) { onError(say(e)) } } }
    LaunchedEffect(runtime, runId, runPace) { try { now = runtime.awaitApi().setMode(runId = runId) } catch (e: CancellationException) { throw e } catch (e: Exception) { runtime.log("couldn't read the pace: ${say(e)}") } }
    val pace = paceOf(now?.pace ?: runPace) ?: Pace.Normal
    Box {
        ComposerChoice(t("Pace"), tr(pace.label), { open = true }, Modifier.testTag("pace"), enabled, showValue) { ChoiceIcon(paceIcon(pace)) }
        Menu(open, { open = false }) {
            val own = now?.paceSource == "run"
            Pace.entries.forEach { p -> CheckItem(tr(p.label), p == pace, "pace-${p.id}", paceIcon(p)) { open = false; set(p.id) } }
            if (own) CheckItem(t("Follow the project"), false, "pace-inherit") { open = false; set("inherit") }
        }
    }
}

@Composable
fun CheckItem(text: String, checked: Boolean, tag: String, icon: ImageVector? = null, enabled: Boolean = true, onClick: () -> Unit) {
    DropdownMenuItem(
        text = { Text(text) }, onClick = onClick, enabled = enabled, modifier = Modifier.testTag(tag),
        leadingIcon = icon?.let { { Icon(it, null, Modifier.size(18.dp)) } }, trailingIcon = if (checked) ({ Icon(Lucide.Check, t("Chosen"), Modifier.size(18.dp)) }) else null,
    )
}

/** How full an agent's context is, read every half minute while it is on screen. */
@Composable
fun rememberProgress(runtime: HostRuntime, agent: Agent): GetAgentProgressResponse? {
    var progress by remember(agent.id) { mutableStateOf<GetAgentProgressResponse?>(null) }
    val lifecycle = LocalLifecycleOwner.current.lifecycle
    LaunchedEffect(runtime, agent.id, agent.state) {
        lifecycle.repeatOnLifecycle(Lifecycle.State.STARTED) {
            while (true) {
                try { progress = runtime.awaitApi().getAgentProgress(agent.id) } catch (e: CancellationException) { throw e } catch (e: Exception) { runtime.log("couldn't read the context: ${say(e)}") }
                delay(30_000)
            }
        }
    }
    return progress
}

/** The context's fill as a line, a tick where the host acts on it (a lead's reset, a compaction): amber from the first, red from 90 %. */
@Composable
fun ContextLine(p: GetAgentProgressResponse?, modifier: Modifier = Modifier) {
    val meter = p?.let { contextMeter(it.contextTokens, it.contextWindow) }
    val marks = p?.marksList?.mapNotNull { m -> markPct(m.tokens, p.contextWindow)?.let { m to it } }.orEmpty()
    val color = when (p?.let { contextTone(it.contextTokens, it.contextWindow, marks.map { m -> m.first.tokens }) }) {
        QuotaTone.Over -> stateColors.failed; QuotaTone.Warn -> stateColors.needs; else -> LocalTone.current.color
    }
    val tick = MaterialTheme.colorScheme.onSurface.copy(alpha = 0.6f)
    BoxWithConstraints(modifier.heightIn(min = 3.dp, max = 3.dp).fillMaxWidth().clip(CircleShape).background(if (meter == null) androidx.compose.ui.graphics.Color.Transparent else rail.track).then(if (meter != null) Modifier.semantics { contentDescription = t("Context: {value}", "value" to meter.text) } else Modifier).testTag("context-line")) {
        if (meter == null) return@BoxWithConstraints
        Box(Modifier.fillMaxHeight().fillMaxWidth((meter.pct / 100f).coerceIn(0f, 1f)).background(color))
        marks.forEach { (_, at) -> Box(Modifier.offset(x = maxWidth * (at / 100f).toFloat()).width(2.dp).fillMaxHeight().background(tick)) }
    }
}

/** The context in figures, for Details. */
@Composable
fun ContextBlock(runtime: HostRuntime, agent: Agent) {
    val p = rememberProgress(runtime, agent) ?: return
    val meter = contextMeter(p.contextTokens, p.contextWindow) ?: return
    Column(Modifier.fillMaxWidth().padding(horizontal = 20.dp, vertical = 8.dp).testTag("context-meter"), verticalArrangement = Arrangement.spacedBy(8.dp)) {
        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            Text(t("Context"), Modifier.weight(1f), style = MaterialTheme.typography.bodyLarge)
            Text(t("{used} of {window}", "used" to sizeText(p.contextTokens), "window" to sizeText(p.contextWindow)), style = MaterialTheme.typography.bodyLarge, color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
        ContextLine(p)
        val marks = p.marksList.filter { markPct(it.tokens, p.contextWindow) != null }
        if (marks.isNotEmpty()) Text(marks.joinToString { t("{label} at {size}", "label" to tr(it.label), "size" to sizeText(it.tokens)) }, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
    }
}
