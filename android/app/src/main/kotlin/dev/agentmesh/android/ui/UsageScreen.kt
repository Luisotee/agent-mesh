package dev.agentmesh.android.ui

import androidx.compose.foundation.Canvas
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.filled.Refresh
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.COST_WINDOWS
import dev.agentmesh.android.derive.CostRow
import dev.agentmesh.android.derive.CostView
import dev.agentmesh.android.derive.QuotaBar
import dev.agentmesh.android.derive.UsageView
import dev.agentmesh.android.derive.costView
import dev.agentmesh.android.derive.perPercent
import dev.agentmesh.android.derive.resetText
import dev.agentmesh.android.derive.tokens
import dev.agentmesh.android.derive.usageView
import dev.agentmesh.android.store.ConnState
import dev.agentmesh.android.ui.chat.isReadOnlyDevice
import dev.agentmesh.gen.agentmesh.v1.RunStatus
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.delay
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

private const val QUOTA_EVERY_MS = 60_000L

/**
 * Quota and spend of the host, the same as `mesh usage` and `mesh cost`: Claude's windows and agy's rows against the
 * reserve line, and the spend (tokens first, dollars as the API-equivalent beside them) of a span or one run. The quotas
 * are read again every minute while the screen is open; the spend when it opens, the span or run changes, or Refresh is
 * pressed. A phone shows it as bars and cards, not the desktop's wide tables.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun UsageScreen(runtime: HostRuntime, onBack: () -> Unit, onLog: () -> Unit = {}, quotaEveryMs: Long = QUOTA_EVERY_MS) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val connected = state.conn is ConnState.Ready
    var usage by remember { mutableStateOf<UsageView?>(null) }
    var usageError by remember { mutableStateOf("") }
    // Tier efforts a model of the chain doesn't offer (the host lists models once a day); a failed read just shows nothing.
    var effortProblems by remember { mutableStateOf<List<String>>(emptyList()) }
    var cost by remember { mutableStateOf<CostView?>(null) }
    var costError by remember { mutableStateOf("") }
    // What the host keeps on its disk, read once per open (sizing its folders takes seconds); an older host shows a line, not an error.
    var disk by remember { mutableStateOf<dev.agentmesh.gen.agentmesh.v1.DiskResponse?>(null) }
    var diskError by remember { mutableStateOf("") }
    // "24h", "7d", "30d", or "run:<id>".
    var scope by rememberSaveable { mutableStateOf("7d") }
    var refresh by remember { mutableIntStateOf(0) }
    // The Refresh presses the quota read has taken up: a press forces the host's cache once, and a reconnect or a timed
    // read after it doesn't (nor does a failed forced read keep forcing).
    var forcedUpTo by remember { mutableIntStateOf(0) }
    // Per agent: the spend's table by agent too (the desktop's "Per agent").
    var perAgent by rememberSaveable { mutableStateOf(false) }

    LaunchedEffect(connected, refresh) {
        if (!connected) return@LaunchedEffect
        // Refresh asks the host to bypass its cache once; the timed reads after it take what the host has.
        var forced = refresh > forcedUpTo
        forcedUpTo = refresh
        while (true) {
            try {
                val wasForced = forced
                forced = false
                usage = usageView(runtime.awaitApi().getUsage(refresh = wasForced))
                usageError = ""
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                usageError = say(e)
            }
            delay(quotaEveryMs)
        }
    }
    LaunchedEffect(connected, refresh) {
        if (!connected) return@LaunchedEffect
        try {
            effortProblems = runtime.awaitApi().checkModels().kindsList.flatMap { it.effortProblemsList }
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
        }
    }
    LaunchedEffect(connected) {
        if (!connected) return@LaunchedEffect
        try {
            disk = runtime.awaitApi().disk()
            diskError = ""
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            diskError = say(e)
        }
    }
    LaunchedEffect(connected, scope, refresh, perAgent) {
        if (!connected) return@LaunchedEffect
        cost = null
        costError = ""
        try {
            val api = runtime.awaitApi()
            cost = costView(if (scope.startsWith("run:")) api.getCost(runId = scope.removePrefix("run:"), agents = perAgent) else api.getCost(since = scope, agents = perAgent))
            costError = ""
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            costError = say(e)
        }
    }
    val now = rememberNowMs(true)

    Scaffold(topBar = {
        TopAppBar(
            title = { Text("Usage · ${runtime.host?.name ?: "Host"}") },
            navigationIcon = { IconButton(onClick = onBack) { Icon(Icons.AutoMirrored.Filled.ArrowBack, "Back") } },
            actions = { IconButton(onClick = { refresh++ }, modifier = Modifier.testTag("refresh")) { Icon(Icons.Default.Refresh, "Refresh") } },
        )
    }) { pad ->
        Column(Modifier.padding(pad).fillMaxSize().verticalScroll(rememberScrollState())) {
            ConnectionBanner(state, onRetry = runtime::nudge, onLog = onLog)
            SectionHeader("Quota")
            usage?.let { QuotaSection(it, effortProblems, now) } ?: if (usageError.isEmpty()) SkeletonLines("Reading the quotas", Modifier.padding(horizontal = 16.dp).testTag("usage-skeleton"), lines = 3) else Unit
            if (usageError.isNotEmpty()) Text("Couldn't read the quotas: $usageError", Modifier.padding(horizontal = 16.dp).testTag("usage-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            // The reserve is a switch per open run; the host refuses a read-only device, so it gets none.
            val open = state.runs.values.filter { it.status == RunStatus.RUN_STATUS_OPEN }.sortedByDescending { it.createdAt.seconds }
            if (open.isNotEmpty() && !isReadOnlyDevice(state)) {
                HorizontalDivider(Modifier.padding(vertical = 12.dp))
                SectionHeader("Quota reserve")
                open.forEach { ReserveRow(runtime, it.id, it.title.ifEmpty { it.id }) }
            }
            HorizontalDivider(Modifier.padding(vertical = 12.dp))
            SectionHeader("Disk")
            disk?.let { DiskSection(it) } ?: if (diskError.isEmpty()) SkeletonLines("Measuring the disk", Modifier.padding(horizontal = 16.dp).testTag("disk-skeleton"), lines = 3) else Unit
            if (diskError.isNotEmpty()) Text("Not shown: $diskError", Modifier.padding(horizontal = 16.dp).testTag("disk-error"), color = MaterialTheme.colorScheme.onSurfaceVariant, style = MaterialTheme.typography.bodySmall)
            HorizontalDivider(Modifier.padding(vertical = 12.dp))
            SectionHeader("Spend")
            SpendScope(scope, state.runs.values.sortedByDescending { it.createdAt.seconds }.map { it.id to it.title.ifEmpty { it.id } }, perAgent, { perAgent = it }) { scope = it }
            cost?.let { CostSection(it) } ?: if (costError.isEmpty()) SkeletonLines("Reading the spend", Modifier.padding(horizontal = 16.dp).testTag("cost-skeleton"), lines = 3) else Unit
            if (costError.isNotEmpty()) Text("Couldn't read the spend: $costError", Modifier.padding(horizontal = 16.dp).testTag("cost-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
        }
    }
}

private fun sizeText(bytes: Long): String = when {
    bytes >= 1L shl 30 -> "%.1f GB".format(bytes / (1 shl 30).toDouble())
    bytes >= 1L shl 20 -> "${bytes shr 20} MB"
    else -> "${bytes shr 10} KB"
}

/** What `mesh disk` prints: each part with its size and what the host does with it, then the runs whose worktrees hold the most. */
@Composable
private fun DiskSection(d: dev.agentmesh.gen.agentmesh.v1.DiskResponse) {
    Column(Modifier.fillMaxWidth().padding(horizontal = 16.dp).testTag("disk-section"), verticalArrangement = Arrangement.spacedBy(6.dp)) {
        Text("${sizeText(d.ownedBytes)}" + (if (d.budgetBytes > 0) " of a ${sizeText(d.budgetBytes)} target (shown only)" else "") + " · the disk is ${Math.round(d.diskUsedPercent)}% full", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        d.partsList.forEach { p ->
            Column(Modifier.testTag("disk-part")) {
                Row { Text(p.name + if (p.shared) " (not agent-mesh's, never pruned)" else "", Modifier.weight(1f)); Text(sizeText(p.bytes)) }
                if (p.note.isNotEmpty()) Text(p.note, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
        }
        val runs = d.runsList.take(12)
        if (runs.isNotEmpty()) Text("Worktrees by run", style = MaterialTheme.typography.titleSmall)
        runs.forEach { r ->
            Column(Modifier.testTag("disk-run")) {
                Row { Text(if (r.status == "none") "no run of this host has this id" else r.title.ifEmpty { r.runId }, Modifier.weight(1f)); Text(sizeText(r.bytes)) }
                Text(if (r.status == "open") "open: close or delete it to free this" else r.status, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
        }
    }
}

private val dayAndTime = SimpleDateFormat("EEE HH:mm", Locale.getDefault())

@Composable
private fun QuotaSection(v: UsageView, effortProblems: List<String>, now: Long) {
    Column(Modifier.fillMaxWidth().padding(horizontal = 16.dp), verticalArrangement = Arrangement.spacedBy(12.dp)) {
        Text("The host starts nothing new on a five-hour quota that is ${v.reserve}% used, or a weekly one that is ${v.reserveWeekly}% used.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        if (v.reviewsOnlyClaude < 100) Text("Claude starts only PR reviews from ${v.reviewsOnlyClaude}% used.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        if (v.reviewsOnlyAgy < 100) Text("agy starts only PR reviews from ${v.reviewsOnlyAgy}% used.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        if (v.reviewsOnlyWarnings.isNotEmpty()) Text("Only PR reviews: ${v.reviewsOnlyWarnings.joinToString(", ")}", Modifier.testTag("quota-reviews-only"), style = MaterialTheme.typography.bodyMedium)
        if (v.warnings.isNotEmpty()) Text("At the reserve: ${v.warnings.joinToString(", ")}", Modifier.testTag("quota-warning"), color = stateColors.needs, style = MaterialTheme.typography.bodyMedium)
        if (v.claude.isEmpty()) Text("No Claude quota reading on this host.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        if (effortProblems.isNotEmpty()) Column(Modifier.testTag("effort-problems")) {
            Text("An effort a tier asks for is not offered by a model of its chain", style = MaterialTheme.typography.bodyMedium)
            effortProblems.forEach { Text(it, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant) }
        }
        v.claude.forEach { Bar(it, now) }
        if (v.go.isNotEmpty()) {
            Text("OpenCode Go", style = MaterialTheme.typography.titleSmall)
            v.go.forEach { w -> Bar(QuotaBar(w.key, w.label, w.used, w.reserve < 100 && w.used >= w.reserve, w.resetsAtMs, reserve = w.reserve, elapsed = w.elapsed, pace = w.pace), now) }
            if (v.goSource.isNotEmpty() && v.goSource != "live") Text("From the ${v.goSource}.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        } else if (v.goSource.isNotEmpty()) {
            Text("OpenCode Go: ${v.goSource}", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
        if (v.held.isNotEmpty()) {
            Text("OpenCode models held at a limit", style = MaterialTheme.typography.titleSmall)
            Column(Modifier.testTag("held-models")) { v.held.forEach { Text(it, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant) } }
        }
        if (v.freeLimits.isNotEmpty()) {
            Text("OpenCode free models", style = MaterialTheme.typography.titleSmall)
            v.freeLimits.forEach { f ->
                Text(
                    "${f.model}: ${f.hits} hit(s) this week" + (if (f.lastHitMs != null) ", last ${dayAndTime.format(Date(f.lastHitMs))}" else "") + (if (f.resetsAtMs != null) ", resets ${dayAndTime.format(Date(f.resetsAtMs))}" else "") + (if (f.estDailyTokens > 0) " · ≈ ${tokens(f.estDailyTokens)} tokens a day" else ""),
                    style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }
        v.agy.forEach { r ->
            Column(Modifier.testTag("agy-row")) {
                Row { Text("agy ${r.group} · ${r.label}", Modifier.weight(1f)); Text("${r.left}% left", color = if (r.atReserve) stateColors.needs else MaterialTheme.colorScheme.onSurface) }
                val note = listOfNotNull(if (r.reviewsOnly) "only PR reviews" else null, if (r.resets.isNotEmpty()) "resets ${r.resets}" else null, r.worth.ifEmpty { null }).joinToString(" · ")
                if (note.isNotEmpty()) Text(note, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                if (r.pace.isNotEmpty()) Text(r.pace, Modifier.testTag("pace"), style = MaterialTheme.typography.bodySmall, color = stateColors.needs)
            }
        }
        if (v.pools.isNotEmpty()) {
            Text("What a percent is worth" + if (v.unit.isNotEmpty()) " (compared in ${v.unit})" else "", style = MaterialTheme.typography.titleSmall)
            v.pools.forEach { p ->
                Row(Modifier.testTag("pool-row")) {
                    Text(p.label, Modifier.weight(1f), style = MaterialTheme.typography.bodySmall)
                    Text(perPercent(p.tokensPerPercent), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
            }
        }
        v.tiers.forEach { t ->
            Text(
                buildString { append("${t.tier}: ${t.model.ifEmpty { "every model is at the reserve" }}"); if (t.left != null) append(" (${t.left}% left)"); if (t.notes.isNotEmpty()) append(" · ${t.notes.joinToString("; ")}") },
                style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
    }
}

@Composable
private fun Bar(b: QuotaBar, now: Long) {
    val used = (b.used / 100.0).toFloat().coerceIn(0f, 1f)
    val line = MaterialTheme.colorScheme.onSurface
    val tick = MaterialTheme.colorScheme.onSurfaceVariant
    Column(Modifier.testTag("quota-bar")) {
        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            Text(b.label, Modifier.weight(1f))
            if (b.atReserve) Text("at the reserve", style = MaterialTheme.typography.labelSmall, color = stateColors.needs)
            if (b.reviewsOnly) Text("only PR reviews", style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            Text("${Math.round(b.used)}% used", color = if (b.atReserve) stateColors.needs else MaterialTheme.colorScheme.onSurface)
        }
        // The bar, a tick at the reserve (where the host stops starting work) and one at how far through its window it is.
        Box(Modifier.fillMaxWidth().padding(vertical = 4.dp).height(4.dp)) {
            LinearProgressIndicator(progress = { used }, Modifier.fillMaxWidth(), color = if (b.atReserve) stateColors.needs else MaterialTheme.colorScheme.primary)
            Canvas(Modifier.matchParentSize()) {
                if (b.reserve in 1..99) drawLine(line, Offset(size.width * b.reserve / 100f, -2.dp.toPx()), Offset(size.width * b.reserve / 100f, size.height + 2.dp.toPx()), strokeWidth = 2.dp.toPx())
                if (b.elapsed > 0 && b.elapsed < 100) drawLine(tick, Offset(size.width * (b.elapsed / 100.0).toFloat(), size.height * 0.4f), Offset(size.width * (b.elapsed / 100.0).toFloat(), size.height + 3.dp.toPx()), strokeWidth = 1.dp.toPx())
            }
        }
        Text(
            resetText(b.resetsAtMs, now) { dayAndTime.format(Date(it)) } + (if (Math.round(b.elapsed) > 0) ", ${Math.round(b.elapsed)}% of the window gone" else "") + (if (b.worth.isNotEmpty()) ". Left: ${b.worth}" else ""),
            style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
        if (b.pace.isNotEmpty()) Text(b.pace, Modifier.testTag("pace"), style = MaterialTheme.typography.bodySmall, color = stateColors.needs)
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpendScope(scope: String, runs: List<Pair<String, String>>, perAgent: Boolean, onPerAgent: (Boolean) -> Unit, onChange: (String) -> Unit) {
    var menu by remember { mutableStateOf(false) }
    FlowRow(Modifier.padding(horizontal = 16.dp), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
        COST_WINDOWS.forEach { (since, label) -> FilterChip(selected = scope == since, onClick = { onChange(since) }, label = { Text(label) }, modifier = Modifier.testTag("span-$since")) }
        FilterChip(selected = perAgent, onClick = { onPerAgent(!perAgent) }, label = { Text("Per agent") }, modifier = Modifier.testTag("per-agent"))
        Column {
            FilterChip(selected = scope.startsWith("run:"), onClick = { menu = true }, label = { Text(if (scope.startsWith("run:")) runs.firstOrNull { it.first == scope.removePrefix("run:") }?.second ?: "A run" else "One run") }, modifier = Modifier.testTag("span-run"))
            DropdownMenu(menu, { menu = false }) {
                runs.forEach { (id, title) -> DropdownMenuItem(text = { Text(title) }, onClick = { onChange("run:$id"); menu = false }) }
            }
        }
    }
}

@Composable
private fun CostSection(v: CostView) {
    Column(Modifier.fillMaxWidth().padding(16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
        Text(v.scope, style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
        Text(v.tokens, Modifier.testTag("cost-tokens"), style = MaterialTheme.typography.headlineSmall)
        Text(v.breakdown, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        Text("${v.usd} at API prices${if (v.pricesAsOf.isNotEmpty()) " (as of ${v.pricesAsOf})" else ""}: what the Claude sessions would cost per token, beside the tokens, not the measure.", Modifier.testTag("cost-usd"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        v.bases.forEach { (cli, basis) -> if (basis.isNotEmpty()) Text("$cli counts: $basis", style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant) }
        v.sections.forEach { s ->
            SectionHeader(s.title, Modifier.padding(horizontal = 0.dp))
            s.rows.forEach { CostRowCard(it) }
        }
        v.notes.forEach { Text(it, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant) }
    }
}

@Composable
private fun CostRowCard(r: CostRow) {
    Column(Modifier.fillMaxWidth().testTag("cost-row"), verticalArrangement = Arrangement.spacedBy(2.dp)) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Text(r.name, Modifier.weight(1f), style = MaterialTheme.typography.bodyMedium)
            Text("${r.tokens} ${r.unit}", style = MaterialTheme.typography.bodyMedium)
        }
        Text(listOf(r.detail, r.usd).filter { it.isNotEmpty() }.joinToString(" · "), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
    }
}
