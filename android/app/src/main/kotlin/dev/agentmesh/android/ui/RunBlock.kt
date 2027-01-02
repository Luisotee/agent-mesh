package dev.agentmesh.android.ui

import dev.agentmesh.android.derive.isLead
import dev.agentmesh.android.store.ConnState
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.SegmentedButton
import androidx.compose.material3.SegmentedButtonDefaults
import androidx.compose.material3.SingleChoiceSegmentedButtonRow
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.snapshotFlow
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.agentWords
import dev.agentmesh.android.derive.shortName
import dev.agentmesh.android.derive.worksInBackground
import dev.agentmesh.android.derive.HoldRow
import dev.agentmesh.android.derive.accountName
import dev.agentmesh.android.derive.backgroundLabel
import dev.agentmesh.android.derive.backgroundOfRun
import dev.agentmesh.android.derive.backgroundSubject
import dev.agentmesh.android.derive.modelLine
import dev.agentmesh.android.derive.statusSentence
import dev.agentmesh.android.derive.whoOf
import dev.agentmesh.android.derive.waitingFor
import dev.agentmesh.android.derive.holdModel
import dev.agentmesh.android.derive.holdText
import dev.agentmesh.android.derive.holdsOf
import dev.agentmesh.android.derive.Mode
import dev.agentmesh.android.derive.PlanLine
import dev.agentmesh.android.derive.modeOf
import dev.agentmesh.android.derive.modeSourceText
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.derive.planLines
import dev.agentmesh.android.derive.Pace
import dev.agentmesh.android.derive.paceOf
import dev.agentmesh.android.derive.paceSourceText
import dev.agentmesh.android.derive.projectModeValue
import dev.agentmesh.android.derive.projectPaceValue
import dev.agentmesh.android.derive.placeName
import dev.agentmesh.android.derive.rests
import dev.agentmesh.android.derive.pipelineOf
import dev.agentmesh.android.derive.sinceText
import dev.agentmesh.gen.agentmesh.v1.Account
import dev.agentmesh.gen.agentmesh.v1.GetCostResponse
import dev.agentmesh.gen.agentmesh.v1.OverviewSince
import dev.agentmesh.gen.agentmesh.v1.RunOverview
import dev.agentmesh.gen.agentmesh.v1.SetModeResponse
import kotlinx.coroutines.CancellationException
import java.text.SimpleDateFormat
import java.util.Date
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.conflate
import kotlinx.coroutines.launch
import dev.agentmesh.android.lang.bestDatePattern
import dev.agentmesh.android.lang.languageLocale
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tr

/**
 * The run's part of the Details sheet, in a few lines: how far it is and its workers as a pipeline (`PipelineRows`), which mode it runs in (and its project's), and
 * what it cost each subscription by role, the work the lead holds for later and what the lead decided (read-only). Everything is the host's (`GetRunOverview`, `SetMode`, `GetCost`, `ListBacklog`), read
 * again (debounced) when the run's events move it, never on a timer. A read-only device sees the mode but cannot change it.
 */
@Composable
fun RunBlock(runtime: HostRuntime, runId: String, repo: String, canAct: Boolean, openAgent: String = "", onOpen: (String) -> Unit) {
    val setup = runtime.state.collectAsStateWithLifecycleCompat().value.runs[runId]?.setup == true
    val skew = runtime.state.collectAsStateWithLifecycleCompat().value.clockSkewMs
    var overview by remember(runtime.hostId, runId) { mutableStateOf<RunOverview?>(null) }
    Column(Modifier.testTag("run-block")) {
        PipelineSection(runtime, runId, repo, onOpen) { overview = it }
        BackgroundSection(runtime, runId, openAgent, onOpen)
        BacklogSection(runtime, runId, canAct)
        if (!setup) ModeSection(runtime, runId, repo, canAct)
        UsageSection(runtime, runId, openAgent)
        DecisionsSection(overview?.decisionsList.orEmpty(), skew)
    }
}

@Composable
private fun BlockHeader(title: String) = SectionHeader(title)

/**
 * The run's live background agents (askers, reviewers, security and relay steps, any role but lead and worker), the desktop's cards at
 * the Live tray's right: each says what it is and what it works on, its state and its model; a tap opens it. Not there when none is live.
 */
@Composable
private fun BackgroundSection(runtime: HostRuntime, runId: String, openAgent: String, onOpen: (String) -> Unit) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val list = remember(state.agents, state.agentWaits, state.waiting, state.messages, state.runs, openAgent) {
        backgroundOfRun(runId, state.agents, state.agentWaits, waitingFor(state).map { it.agent.id }.toSet(), openAgent)
    }
    if (list.isEmpty()) return
    BlockHeader(t("Background ({count})", "count" to list.size))
    Column(Modifier.testTag("run-background"), verticalArrangement = Arrangement.spacedBy(4.dp)) {
        list.forEach { a ->
            Row(
                Modifier.fillMaxWidth().clickable { onOpen(a.id) }.padding(horizontal = 20.dp, vertical = 6.dp).testTag("background-${a.id}"),
                verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                StateIcon(a.state, a.exitCode, a.stateDetail, statusSentence(a, state.agentWaits[a.id], 0, whoOf(state.agentWaits[a.id], state.agents, state.runs)), size = 18.dp)
                Column(Modifier.weight(1f)) {
                    Row(horizontalArrangement = Arrangement.spacedBy(6.dp), verticalAlignment = Alignment.CenterVertically) {
                        Text(backgroundLabel(a), style = MaterialTheme.typography.bodyMedium, fontWeight = FontWeight.Medium, maxLines = 1)
                        backgroundSubject(a).takeIf { it.isNotEmpty() }?.let {
                            Text(it, Modifier.weight(1f, fill = false), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                        }
                    }
                    Row(horizontalArrangement = Arrangement.spacedBy(6.dp), verticalAlignment = Alignment.CenterVertically) {
                        VendorIcon(a.kind, a.model.ifEmpty { a.observedModel }, size = 14.dp)
                        Text(modelLine(a), Modifier.weight(1f, fill = false), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                        Text(statusSentence(a, state.agentWaits[a.id], 0, whoOf(state.agentWaits[a.id], state.agents, state.runs)), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                    }
                }
            }
        }
    }
}

@Composable
private fun PipelineSection(runtime: HostRuntime, runId: String, repo: String, onOpen: (String) -> Unit, onRead: (RunOverview) -> Unit) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val container = LocalContainer.current
    val epoch = state.runEpoch[runId] ?: 0
    // The look before this sheet opened: what `since_seq` counts from, and when it was (read once, so later events
    // while the sheet stays open are never labelled "since you looked").
    val seen = remember(runtime.hostId, runId) { container.prefs.overviewSeen.value["${runtime.hostId}/$runId"] }
    var overview by remember(runtime.hostId, runId) { mutableStateOf<RunOverview?>(null) }
    var error by remember(runtime.hostId, runId) { mutableStateOf("") }
    var lastSeq by remember(runtime.hostId, runId) { mutableLongStateOf(seen?.first ?: 0L) }
    var since by remember(runtime.hostId, runId) { mutableStateOf<OverviewSince?>(null) }
    var first by remember(runtime.hostId, runId) { mutableStateOf(true) }
    // A throttle, not a trailing debounce: an event restarted the effect, which dropped the read in flight, so a run in motion
    // never showed its overview until it went quiet. The effect lives as long as the sheet and `conflate` keeps only the newest
    // change while a read runs: one read at once, then at most one every 250 ms, and an event never cancels a read.
    val latest by rememberUpdatedState(epoch to state.snapshots)
    LaunchedEffect(runtime.hostId, runId) {
        snapshotFlow { latest }.conflate().collect {
            val opening = first
            first = false
            try {
                val o = runtime.awaitApi().getRunOverview(runId, lastSeq)
                // Only the opening read says what happened since the last look.
                if (opening && seen != null && o.hasSince()) since = o.since
                overview = o
                onRead(o)
                lastSeq = o.seq
                container.prefs.markOverviewSeen(runtime.hostId, runId, o.seq, System.currentTimeMillis())
                error = ""
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                error = say(e)
            }
            delay(250)
        }
    }
    BlockHeader(t("Run"))
    val o = overview
    Column(Modifier.testTag("run-now"), verticalArrangement = Arrangement.spacedBy(6.dp)) {
        if (o == null) {
            if (error.isNotEmpty()) Text(t("Couldn't read the run: {why}", "why" to error), Modifier.padding(horizontal = 20.dp), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            else if (state.conn !is ConnState.Ready) Text(t("Not connected"), Modifier.padding(horizontal = 20.dp), color = MaterialTheme.colorScheme.onSurfaceVariant, style = MaterialTheme.typography.bodySmall)
            else SkeletonLines(t("Reading the run"), Modifier.padding(horizontal = 20.dp), lines = 3)
            return@Column
        }
        val p = pipelineOf(o, repo, named = { id -> state.agents[id]?.let(::shortName) }, rests = { id -> state.agents[id]?.let { rests(state, it) } ?: true }, returns = { id -> state.agents[id]?.hasPendingReopen() == true }) { id -> state.agents[id]?.let { agentWords(it, state.agentWaits[id], asks = false) } }
        RunHeader(p, o, since?.let { sinceText(it, seen?.second) }.orEmpty(), background = state.agents.values.any { it.runId == runId && worksInBackground(it, state.agentWaits[it.id]) })
        NeedsYou(o.needsYouList, onOpen)
        PipelineRows(runtime, p, onOpen)
        PromisesSection(o)
    }
}

/** Promised word: who waits for whom, for what, due when, with the last news. Nothing shows while none is open. */
@Composable
private fun PromisesSection(o: RunOverview) {
    val open = o.promisesList.filter { it.outcome.isEmpty() }
    if (open.isEmpty()) return
    BlockHeader(t("Promises ({count})", "count" to open.size))
    val locale = languageLocale()
    val timeFmt = java.text.DateFormat.getTimeInstance(java.text.DateFormat.SHORT, locale)
    Column(Modifier.padding(horizontal = 20.dp).testTag("run-promises"), verticalArrangement = Arrangement.spacedBy(8.dp)) {
        open.forEach { p ->
            val overdue = p.hasBy() && p.by.seconds * 1000 < System.currentTimeMillis()
            Text(t("{waiter} waits on {promiser}: {body}", "waiter" to p.waiterName, "promiser" to p.promiserName, "body" to p.body), style = MaterialTheme.typography.bodyMedium, maxLines = 3)
            val due = when {
                !p.hasBy() -> t("No due time")
                overdue -> t("Overdue, due {time}", "time" to timeFmt.format(Date(p.by.seconds * 1000)))
                else -> t("Due {time}", "time" to timeFmt.format(Date(p.by.seconds * 1000)))
            }
            val bits = mutableListOf(due)
            if (p.then.isNotEmpty() && p.recordedBy == p.waiterId) bits += t("Then: {then}", "then" to p.then)
            if (p.lastNews.isNotEmpty()) bits += if (p.hasLastNewsAt()) t("Last news {time}: {news}", "time" to timeFmt.format(Date(p.lastNewsAt.seconds * 1000)), "news" to p.lastNews) else t("Last news: {news}", "news" to p.lastNews)
            Text(bits.joinToString(" "), style = MaterialTheme.typography.bodySmall, color = if (overdue) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurfaceVariant, fontWeight = if (overdue) FontWeight.SemiBold else FontWeight.Normal)
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun ModeSection(runtime: HostRuntime, runId: String, repo: String, canAct: Boolean) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val own = state.runs[runId]?.let { it.mode + "/" + it.pace }.orEmpty()
    val epoch = state.modeEpoch
    val hostMode = listOf("mode", "pace").joinToString("/") { k -> state.settings[k]?.value?.takeIf { it.hasStringValue() }?.stringValue.orEmpty() }
    var run by remember(runtime.hostId, runId) { mutableStateOf<SetModeResponse?>(null) }
    var project by remember(runtime.hostId, repo) { mutableStateOf<SetModeResponse?>(null) }
    var error by remember(runtime.hostId, runId) { mutableStateOf("") }
    var again by remember { mutableIntStateOf(0) }
    LaunchedEffect(runtime.hostId, runId, repo, own, epoch, hostMode, again) {
        try {
            val api = runtime.awaitApi()
            run = api.setMode(runId = runId)
            project = if (repo.isNotEmpty()) api.setMode(repo = repo) else null
            error = ""
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            error = say(e)
        }
    }
    val scope = rememberCoroutineScope()
    var failed by remember { mutableStateOf("") }
    fun pick(mode: String, repoScope: String = "", pace: String = "") {
        failed = ""
        scope.launch {
            try {
                val api = runtime.awaitApi()
                if (repoScope.isEmpty()) api.setMode(mode = mode, pace = pace, runId = runId) else api.setMode(mode = mode, pace = pace, repo = repoScope)
                again++
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                failed = say(e)
            }
        }
    }
    BlockHeader(t("Mode"))
    Column(Modifier.padding(horizontal = 20.dp).testTag("run-mode"), verticalArrangement = Arrangement.spacedBy(6.dp)) {
        val r = run
        if (r == null) {
            if (error.isNotEmpty()) Text(t("Couldn't read the mode: {why}", "why" to error), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            else { Skeleton(Modifier.fillMaxWidth().semantics { contentDescription = t("Reading the mode") }, height = 40.dp, radius = 20.dp); Skeleton(Modifier.fillMaxWidth(0.6f)) }
            return@Column
        }
        val current = modeOf(r.mode)
        val place = runtime.state.collectAsStateWithLifecycleCompat().value.placeName(repo)
        Text(t("This run: the lead and its workers"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        SingleChoiceSegmentedButtonRow(Modifier.fillMaxWidth()) {
            Mode.entries.forEachIndexed { i, m ->
                SegmentedButton(
                    selected = m == current, onClick = { pick(m.id) }, enabled = canAct,
                    shape = SegmentedButtonDefaults.itemShape(i, Mode.entries.size), modifier = Modifier.testTag("mode-${m.id}"),
                    icon = {},
                ) { Text(tr(m.label), maxLines = 1) }
            }
        }
        Row(verticalAlignment = Alignment.CenterVertically) {
            Text(modeSourceText(r.source, r.mode, place), Modifier.weight(1f, fill = false), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            if (canAct && r.source == "run") TextButton(onClick = { pick("inherit") }, Modifier.testTag("mode-inherit")) { Text(t("Follow the project")) }
        }
        val currentPace = paceOf(r.pace)
        if (current == Mode.Economy && currentPace == Pace.Urgent) {
            Text(t("Urgent uses Balanced models and 1 fast review"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
        if (repo.isNotEmpty()) ProjectMode(place, projectModeValue(project?.projectMode.orEmpty()), canAct) { pick(it, repoScope = repo) }
        Text(t("Pace of this run"), Modifier.padding(top = 8.dp), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        SingleChoiceSegmentedButtonRow(Modifier.fillMaxWidth()) {
            Pace.entries.forEachIndexed { i, m ->
                SegmentedButton(
                    selected = m == currentPace, onClick = { pick("", pace = m.id) }, enabled = canAct,
                    shape = SegmentedButtonDefaults.itemShape(i, Pace.entries.size), modifier = Modifier.testTag("pace-${m.id}"),
                    icon = {},
                ) { Text(tr(m.label), maxLines = 1) }
            }
        }
        Row(verticalAlignment = Alignment.CenterVertically) {
            Text(paceSourceText(r.paceSource, r.pace, place), Modifier.weight(1f, fill = false), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            if (canAct && r.paceSource == "run") TextButton(onClick = { pick("", pace = "inherit") }, Modifier.testTag("pace-inherit")) { Text(t("Follow the project")) }
        }
        if (repo.isNotEmpty()) ProjectMode(place, projectPaceValue(project?.projectPace.orEmpty()), canAct, pace = true) { pick("", repoScope = repo, pace = it) }
        val problem = failed.ifEmpty { error }
        if (problem.isNotEmpty()) Text(problem, Modifier.testTag("run-mode-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
    }
}

@Composable
private fun ProjectMode(name: String, value: String, canAct: Boolean, pace: Boolean = false, onPick: (String) -> Unit) {
    var open by remember { mutableStateOf(false) }
    val what = if (pace) "pace" else "mode"
    val options = listOf("inherit" to t("Host default")) + if (pace) Pace.entries.map { it.id to tr(it.label) } else Mode.entries.map { it.id to tr(it.label) }
    Row(verticalAlignment = Alignment.CenterVertically) {
        Column(Modifier.weight(1f)) {
            Text(if (pace) t("{project} project's pace", "project" to name) else t("{project} project's default", "project" to name), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
            Text(if (pace) t("All its runs without their own pace") else t("All its runs without their own mode"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
        Box {
            TextButton(onClick = { open = true }, enabled = canAct, modifier = Modifier.testTag("project-$what")) { Text(options.first { it.first == value }.second) }
            Menu(open, { open = false }) {
                options.forEach { (id, label) -> DropdownMenuItem(text = { Text(label) }, onClick = { open = false; onPick(id) }, modifier = Modifier.testTag("project-$what-$id")) }
            }
        }
    }
}

/** How often the run's cost is read again while the run moves. */
private const val COST_PAUSE_MS = 15_000L

@Composable
private fun UsageSection(runtime: HostRuntime, runId: String, agentId: String) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    var cost by remember(runtime.hostId, runId) { mutableStateOf<GetCostResponse?>(null) }
    var error by remember(runtime.hostId, runId) { mutableStateOf("") }
    // The host's holds at a limit are not about this run, but this is the app's usage block: they are lifted here.
    var holds by remember(runtime.hostId) { mutableStateOf<List<HoldRow>>(emptyList()) }
    var liftError by remember(runtime.hostId) { mutableStateOf("") }
    var liftGen by remember(runtime.hostId) { mutableIntStateOf(0) }
    var lifting by remember(runtime.hostId) { mutableStateOf("") }
    val scope = rememberCoroutineScope()
    LaunchedEffect(runtime.hostId, runId, liftGen) {
        var lifted = liftGen > 0
        // The daemon tallies calls to answer, so it is asked at most every COST_PAUSE_MS while the run moves, not on every
        // event; a lift is asked now.
        snapshotFlow { state.runEpoch[runId] ?: 0 }.conflate().collect {
            try {
                val api = runtime.awaitApi()
                cost = api.getCost(runId = runId)
                holds = holdsOf(api.getUsage(refresh = lifted))
                lifted = false
                error = ""
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                error = say(e)
            }
            delay(COST_PAUSE_MS)
        }
    }
    fun lift(h: HoldRow) {
        lifting = h.kind + " " + h.model + " " + h.account
        liftError = ""
        scope.launch {
            try {
                // "" in the hold is the implicit default account; an empty request would lift it on every account.
                runtime.awaitApi().clearModelHold(h.kind, h.model, h.account.ifEmpty { "default" })
                liftGen++
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                liftError = say(e)
            } finally {
                lifting = ""
            }
        }
    }
    BlockHeader(t("Usage"))
    Column(Modifier.padding(horizontal = 20.dp).padding(bottom = 8.dp).testTag("run-usage"), verticalArrangement = Arrangement.spacedBy(12.dp)) {
        val c = cost
        when {
            c == null && error.isNotEmpty() -> Text(t("Couldn't read the usage: {why}", "why" to error), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            c == null && runtime.state.collectAsStateWithLifecycleCompat().value.conn !is ConnState.Ready -> Text(t("Not connected"), color = MaterialTheme.colorScheme.onSurfaceVariant, style = MaterialTheme.typography.bodySmall)
            c == null -> SkeletonLines(t("Reading the usage"), lines = 2)
            else -> {
                val lines = planLines(c.plansList)
                if (lines.isEmpty()) Text(t("Nothing used yet."), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                lines.forEach { PlanRow(it) }
            }
        }
        // In an agent's details, only what can hold that agent up: its own CLI. A lead's show all, since its workers may
        // run on any.
        val kind = state.agents[agentId]?.takeIf { !isLead(it) }?.kind
        val mine = holds.filter { kind == null || it.kind == kind }
        if (mine.isNotEmpty()) HeldModels(mine, state.accounts, lifting) { lift(it) }
        if (liftError.isNotEmpty()) Text(liftError, Modifier.testTag("lift-hold-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
    }
}

/** The models this host is not starting now, one row each with when it is free again and a button that lifts the hold early. */
@Composable
private fun HeldModels(holds: List<HoldRow>, accounts: List<Account>, lifting: String, lift: (HoldRow) -> Unit) {
    Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
        Text(t("Held at a limit"), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
        holds.forEach { h ->
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                Column(Modifier.weight(1f)) {
                    Text(
                        if (h.account.isNotEmpty()) t("{model}, {account}", "model" to holdModel(h), "account" to accountName(accounts, h.kind, h.account)) else holdModel(h),
                        style = MaterialTheme.typography.bodySmall, maxLines = 1, overflow = TextOverflow.Ellipsis,
                    )
                    val locale = languageLocale()
                    val dayAndTime = SimpleDateFormat(bestDatePattern(locale, "EEEMMMdHm" /* lang:ok: a date skeleton */, "EEE d MMM HH:mm" /* lang:ok: a date format pattern */), locale)
                    Text(holdText(h, System.currentTimeMillis()) { ms -> dayAndTime.format(Date(ms)) }, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
                TextButton(onClick = { lift(h) }, enabled = lifting.isEmpty(), modifier = Modifier.testTag("lift-hold")) { Text(t("Lift")) }
            }
        }
    }
}

@Composable
private fun roleColor(role: String): Color = when (role) {
    "root" -> MaterialTheme.colorScheme.primary
    "worker" -> stateColors.done
    "reviewer" -> stateColors.needs
    "researcher" -> stateColors.working
    "asker" -> MaterialTheme.colorScheme.tertiary
    "peer" -> MaterialTheme.colorScheme.onSurfaceVariant
    else -> MaterialTheme.colorScheme.outline
}

@Composable
private fun PlanRow(l: PlanLine) {
    val where = l.roles.joinToString(", ") { t("{role} {percent}%", "role" to it.name, "percent" to Math.round(it.share * 100)) }
    Column(Modifier.fillMaxWidth().testTag("plan-${l.plan}"), verticalArrangement = Arrangement.spacedBy(4.dp)) {
        Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            VendorIcon(kind = if (l.plan.startsWith("opencode")) "opencode" else l.plan, size = 16.dp)
            Text(l.label, Modifier.weight(1f), style = MaterialTheme.typography.bodyMedium, maxLines = 1, overflow = TextOverflow.Ellipsis)
            Text(l.tokensText, Modifier.testTag("plan-tokens-${l.plan}"), style = MaterialTheme.typography.bodyMedium)
            Text(l.percentText, Modifier.width(52.dp).testTag("plan-percent-${l.plan}"), style = MaterialTheme.typography.bodyMedium, textAlign = TextAlign.End, color = if (l.basis == PlanLine.Basis.None) MaterialTheme.colorScheme.onSurfaceVariant else MaterialTheme.colorScheme.onSurface)
        }
        if (l.roles.isNotEmpty()) {
            Row(Modifier.fillMaxWidth().height(6.dp).clip(RoundedCornerShape(3.dp)).background(MaterialTheme.colorScheme.surfaceVariant).semantics { contentDescription = t("Where it went: {where}", "where" to where) }) {
                l.roles.forEach { r -> Box(Modifier.weight(r.share.coerceAtLeast(0.01f)).fillMaxHeight().background(roleColor(r.role))) }
            }
            Row(horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                l.roles.forEach { r ->
                    Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(4.dp)) {
                        Box(Modifier.width(8.dp).height(8.dp).clip(RoundedCornerShape(4.dp)).background(roleColor(r.role)))
                        Text(t("{role} {percent}%", "role" to r.name, "percent" to Math.round(r.share * 100)), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                }
            }
        }
        // No hover on a phone: an estimate says how it was made, and a missing share says why, under the row.
        l.notes.forEach { Text(tr(it), Modifier.testTag("plan-note-${l.plan}"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant) }
    }
}
