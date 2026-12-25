package dev.agentmesh.android.ui.home

import androidx.compose.foundation.Canvas
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.repeatOnLifecycle
import dev.agentmesh.android.derive.QuotaLine
import dev.agentmesh.android.derive.QuotaSection
import dev.agentmesh.android.derive.QuotaTone
import dev.agentmesh.android.derive.quotaSections
import dev.agentmesh.android.derive.quotaTip
import dev.agentmesh.android.derive.quotaWorst
import dev.agentmesh.android.derive.tone
import dev.agentmesh.android.ui.LocalContainer
import dev.agentmesh.android.ui.SheetTitle
import dev.agentmesh.android.ui.Skeleton
import dev.agentmesh.android.ui.VendorIcon
import dev.agentmesh.android.ui.collectAsStateWithLifecycleCompat
import dev.agentmesh.android.ui.rail
import dev.agentmesh.android.ui.stateColors
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.delay
import java.text.SimpleDateFormat
import java.util.Date
import dev.agentmesh.android.lang.bestDatePattern
import dev.agentmesh.android.lang.languageLocale
import dev.agentmesh.android.lang.t

/** What each host last said about its plans' limits; [reading] holds the hosts that have not answered yet. */
class Limits(val byHost: Map<String, List<QuotaSection>>, val reading: Boolean)

/** The limits of every host that is up, read once a minute while the app is on screen. A host that is down has none: an old figure would pass for the current one. */
@Composable
fun rememberLimits(model: HomeModel): Limits {
    val lifecycle = LocalLifecycleOwner.current.lifecycle
    val runtimes by LocalContainer.current.runtimes.collectAsStateWithLifecycleCompat()
    val read = remember { mutableStateMapOf<String, List<QuotaSection>>() }
    model.hosts.forEach { h ->
        val rt = runtimes[h.hostId]
        key(h.hostId) {
            LaunchedEffect(h.up, rt) {
                if (!h.up || rt == null) { read.remove(h.hostId); return@LaunchedEffect }
                lifecycle.repeatOnLifecycle(Lifecycle.State.STARTED) {
                    while (true) {
                        read[h.hostId] = try { quotaSections(rt.awaitApi().getUsage(refresh = false)) } catch (e: CancellationException) { throw e } catch (e: Exception) { emptyList() }
                        delay(60_000)
                    }
                }
            }
        }
    }
    val up = model.hosts.filter { it.up }
    return Limits(up.mapNotNull { h -> read[h.hostId]?.let { h.hostId to it } }.toMap(), up.any { it.hostId !in read })
}

@Composable
private fun colorOf(l: QuotaLine): Color = when (l.tone) { QuotaTone.Ok -> stateColors.done; QuotaTone.Warn -> stateColors.needs; QuotaTone.Over -> stateColors.failed }

/** A limit as a ring: what is used, from the top, and the reserve at its end where the host starts nothing new. */
@Composable
fun LimitRing(line: QuotaLine, size: Dp, color: Color, stroke: Dp, content: @Composable () -> Unit = {}) {
    val track = rail.track
    val reserve = stateColors.failed.copy(alpha = 0.55f)
    Box(Modifier.size(size), contentAlignment = Alignment.Center) {
        Canvas(Modifier.size(size)) {
            val s = Stroke(stroke.toPx(), cap = StrokeCap.Butt)
            val at = Offset(s.width / 2, s.width / 2)
            val box = Size(this.size.width - s.width, this.size.height - s.width)
            drawCircle(track, box.width / 2, style = s)
            if (line.reserve in 1..99) drawArc(reserve, -90f + 3.6f * line.reserve, 3.6f * (100 - line.reserve), false, at, box, style = s)
            drawArc(color, -90f, 360f * (line.used / 100).coerceIn(0.0, 1.0).toFloat(), false, at, box, style = s)
        }
        content()
    }
}

/** The plans' limits at the top of the window: a ring for each plan, the window that is nearest its end; a tap opens them all. */
@Composable
fun LimitRings(limits: Limits, max: Int, onClick: () -> Unit, modifier: Modifier = Modifier) {
    // Hosts on one login report the same plan: it is one ring.
    val rings = limits.byHost.values.flatten().mapNotNull { s -> quotaWorst(s.lines)?.let { s to it } }.groupBy { it.first.vendor to it.first.name }.map { (_, same) -> same.maxBy { it.second.used } }
    if (rings.isEmpty() && !limits.reading) return
    Row(
        modifier.testTag("limits").heightIn(min = 48.dp).clip(CircleShape).clickable(role = Role.Button, onClick = onClick)
            .clearAndSetSemantics { contentDescription = t("Plan limits: {plans}", "plans" to rings.joinToString { (s, l) -> "${s.name} ${Math.round(l.used)}%" }) },
        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(7.dp),
    ) {
        if (rings.isEmpty()) repeat(2) { Skeleton(Modifier.size(34.dp), height = 34.dp, radius = 17.dp) }
        // The fullest first when there is no room for all.
        rings.sortedByDescending { it.second.used }.take(max).sortedBy { r -> rings.indexOf(r) }.forEach { (s, l) ->
            LimitRing(l, 34.dp, colorOf(l), 3.2.dp) { VendorIcon(kind = s.vendor, size = 13.dp) }
        }
    }
}

/** Every window of every plan: how much is used, when it starts over, and the reserve. */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun LimitsSheet(model: HomeModel, limits: Limits, onDismiss: () -> Unit) {
    ModalBottomSheet(onDismissRequest = onDismiss) { LimitsBody(model, limits) }
}

@Composable
fun LimitsBody(model: HomeModel, limits: Limits) {
    val now = remember(limits) { System.currentTimeMillis() }
    val locale = languageLocale()
    val format = remember(locale) { SimpleDateFormat(bestDatePattern(locale, "EEEHm" /* lang:ok: date skeleton */, "EEE HH:mm" /* lang:ok: date format pattern */), locale) }
    Column(Modifier.fillMaxWidth().verticalScroll(rememberScrollState()).padding(start = 20.dp, end = 20.dp, bottom = 24.dp).testTag("limits-sheet"), verticalArrangement = Arrangement.spacedBy(18.dp)) {
        SheetTitle(t("Limits"), Modifier)
        model.hosts.forEach { h ->
            val sections = limits.byHost[h.hostId]
            if (model.many) Text(h.name, style = MaterialTheme.typography.titleSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            when {
                !h.up -> Text(h.note.ifEmpty { t("Not connected") }, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                sections == null -> repeat(2) { Skeleton(Modifier.fillMaxWidth(), height = 34.dp, radius = 17.dp) }
                sections.isEmpty() -> Text(t("No plan here reports a limit."), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                else -> sections.forEach { s ->
                    Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
                        Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                            VendorIcon(kind = s.vendor, size = 16.dp)
                            Text(s.name, style = MaterialTheme.typography.titleMedium)
                        }
                        s.lines.forEach { l ->
                            val color = colorOf(l)
                            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(12.dp)) {
                                LimitRing(l, 34.dp, color, 3.2.dp)
                                Column(Modifier.weight(1f)) {
                                    Text(l.short.replaceFirstChar { it.uppercase() }.ifEmpty { l.label }, style = MaterialTheme.typography.bodyLarge)
                                    val tip = quotaTip(l, now) { ms -> format.format(Date(ms)) }.replaceFirstChar { it.uppercase() }
                                    Text(tip, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                                }
                                Text("${Math.round(l.used)}%", style = MaterialTheme.typography.titleMedium, fontWeight = FontWeight.Bold, color = if (l.tone == QuotaTone.Ok) MaterialTheme.colorScheme.onSurface else color)
                            }
                        }
                        if (s.gaps.isNotEmpty()) Text(s.gaps, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                }
            }
        }
    }
}
