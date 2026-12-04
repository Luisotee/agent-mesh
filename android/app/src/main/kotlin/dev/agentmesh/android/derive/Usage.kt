package dev.agentmesh.android.derive

import dev.agentmesh.android.store.toMillis
import dev.agentmesh.gen.agentmesh.v1.GetCostResponse
import dev.agentmesh.gen.agentmesh.v1.GetUsageResponse
import java.util.Locale

/**
 * What `mesh usage` and `mesh cost` show, as rows a screen draws (the desktop's `usage.ts`, with its rules). Nothing
 * here asks the host for anything.
 */
class QuotaBar(
    val key: String,
    val label: String,
    /** Percent of the window used, 0 to 100. */
    val used: Double,
    /** At or past the reserve: the host starts nothing new on it (`quota_stop`). */
    val atReserve: Boolean,
    val resetsAtMs: Long?,
    /** Past the CLI's reviews-only line, under the reserve: the host starts only PR reviews on it. */
    val reviewsOnly: Boolean = false,
    /** The percent used at which this window's reserve is: `quota_stop` for the five-hour one, `quota_stop_weekly` for a weekly one. */
    val reserve: Int = 100,
    /** Percent of the window already gone, 0 when unknown. */
    val elapsed: Double = 0.0,
    /** Words when use runs ahead of the window; empty on pace. */
    val pace: String = "",
    /** What the percent left is worth ("≈ 3% of a Claude week"); empty from a host that predates it. */
    val worth: String = "",
)

class AgyRow(
    val group: String, val label: String, val left: Int, val resets: String, val atReserve: Boolean,
    val reviewsOnly: Boolean = false,
    /** The percent used at which this row's reserve is: `quota_stop` for a short row, `quota_stop_weekly` for a weekly one. */
    val reserve: Int = 100,
    val elapsed: Double = 0.0,
    val pace: String = "",
    val worth: String = "",
)

class AgyTier(
    val tier: String, val model: String, val left: Int?, val notes: List<String>,
    /** The agy row the tier's model draws on, as the host matched it (empty from an older host, or when none matched). */
    val group: String = "", val label: String = "",
)

class GoWindow(val key: String, val label: String, val used: Double, val status: String, val reserve: Int, val resetsAtMs: Long?, val elapsed: Double = 0.0, val pace: String = "")

/** A plan window's measured size: the tokens a percent of it is worth. */
class PoolView(
    /** "Claude 5-hour", "Claude week", "agy Gemini week": the pool in words. */
    val label: String,
    val tokensPerPercent: Double,
    val measuredAtMs: Long?,
)

class FreeLimit(val model: String, val hits: Int, val lastHitMs: Long?, val resetsAtMs: Long?, val estDailyTokens: Long)

class UsageView(
    /** The percent of a five-hour quota used at which the host starts nothing new (`quota_stop`). */
    val reserve: Int,
    /** The same for a weekly quota (`quota_stop_weekly`). */
    val reserveWeekly: Int,
    /** Where Claude and agy take only PR reviews (`quota_reviews_only.*`); 100 is off. */
    val reviewsOnlyClaude: Int,
    val reviewsOnlyAgy: Int,
    /** Claude's windows; empty when the host has no reading. */
    val claude: List<QuotaBar>,
    val claudeSource: String,
    val claudeFetchedAtMs: Long?,
    val agy: List<AgyRow>,
    val tiers: List<AgyTier>,
    /** The windows and rows at the reserve, named, for a warning. */
    val warnings: List<String>,
    /** The windows and rows past the reviews-only line but under the reserve, named. */
    val reviewsOnlyWarnings: List<String>,
    /** OpenCode Go's meter windows; empty when the host has no reading. */
    val go: List<GoWindow>,
    val goSource: String,
    val goFetchedAtMs: Long?,
    /** OpenCode's free models hit at a limit over the last 7 days. */
    val freeLimits: List<FreeLimit>,
    /** The unit the pools' worth is told in ("a Claude week"); empty from a host that predates it. */
    val unit: String = "",
    /** The pools the host could measure, the largest first. */
    val pools: List<PoolView> = emptyList(),
    /** OpenCode models held at a limit now, with when each is free again, as the host words them. */
    val held: List<String> = emptyList(),
)

fun usageView(u: GetUsageResponse): UsageView {
    val reserve = u.quotaStop
    // A host that predates the weekly reserve sends no `splitReserves`: its one reserve held every window, and the new
    // fields are unset (0 is then not a setting).
    val split = u.splitReserves
    val reserveWeekly = if (split) u.quotaStopWeekly else reserve
    val claude = u.claude.windowsList.map { w ->
        // The host says which windows are at the reserve (a window whose reset has passed isn't, whatever it last read).
        QuotaBar(
            w.key, w.label, w.used, w.label in u.claude.atReserveList, if (w.hasResetsAt()) w.resetsAt.toMillis() else null,
            w.label in u.claude.reviewsOnlyList,
            if (split) w.reserve else if (w.key == "five_hour") reserve else reserveWeekly,
            w.elapsed, w.pace, w.worth,
        )
    }
    // agy reports what is left; the host says which rows are at their line (a weekly row has the weekly reserve). A host that
    // predates the weekly reserve sends no flags: its one reserve, from `min_quota`, is read as before.
    val agy = u.agyRowsList.map {
        AgyRow(
            it.group, it.label, it.left, it.resets, if (split) it.atReserve else reserve < 100 && it.left <= u.minQuota, it.reviewsOnly,
            // The row's own reserve (agy's `quota_stop.agy`, 100 for none); an older host sends none, and the global lines stand.
            if (it.reserve > 0) it.reserve else if (Regex("week", RegexOption.IGNORE_CASE).containsMatchIn(it.label)) reserveWeekly else reserve,
            it.elapsed, it.pace, it.worth,
        )
    }
    val tiers = u.agyTiersList.map { AgyTier(it.tier, it.model, if (it.hasLeft) it.left else null, it.notesList, it.group, it.label) }
    val go = u.goList.map { GoWindow(it.key, it.label, it.used, it.status, it.reserve.toInt(), if (it.hasResetsAt()) it.resetsAt.toMillis() else null, it.elapsed, paceText(it.pace)) }
    val pools = u.poolsList.filter { it.tokensPerPercent > 0 }
        .map { PoolView(poolLabel(it.pool), it.tokensPerPercent, if (it.hasMeasuredAt()) it.measuredAt.toMillis() else null) }
        .sortedByDescending { it.tokensPerPercent }
    val freeLimits = u.freeLimitsList.map { FreeLimit(it.model, it.hits, if (it.hasLastHit()) it.lastHit.toMillis() else null, if (it.hasResetsAt()) it.resetsAt.toMillis() else null, it.estDailyTokens) }
    val warnings = claude.filter { it.atReserve }.map { "Claude ${it.label}" } + agy.filter { it.atReserve }.map { "agy ${it.group} ${it.label}" }
    val reviewsOnlyWarnings = claude.filter { it.reviewsOnly }.map { "Claude ${it.label}" } + agy.filter { it.reviewsOnly }.map { "agy ${it.group} ${it.label}" }
    return UsageView(
        reserve, reserveWeekly, if (split) u.reviewsOnlyClaude else 100, if (split) u.reviewsOnlyAgy else 100,
        claude, u.claude.source, if (u.claude.hasFetchedAt()) u.claude.fetchedAt.toMillis() else null, agy, tiers, warnings, reviewsOnlyWarnings,
        go, u.goSource, if (u.hasGoFetchedAt()) u.goFetchedAt.toMillis() else null, freeLimits,
        u.unit, pools, u.heldList,
    )
}

/** OpenCode Go says "ahead" or "under"; Claude and agy send a sentence, which stays as it is. Only a warning is kept: "under" is room to spare, which needs no warning. */
private fun paceText(p: String): String = when (p) {
    "ahead" -> "Running ahead of the window: it would hit the limit before the reset"
    "under" -> ""
    else -> p
}

/** "claude:seven_day" and "agy:Gemini:weekly" in words: "Claude week", "agy Gemini week". */
private fun poolLabel(pool: String): String {
    val parts = pool.split(":").toMutableList()
    val cli = parts.removeAt(0)
    val span = if (parts.isEmpty()) "" else parts.removeAt(parts.size - 1)
    val name = when (cli) { "claude" -> "Claude"; "opencode-go" -> "OpenCode Go"; else -> cli }
    val whenText = when {
        Regex("five|short", RegexOption.IGNORE_CASE).containsMatchIn(span) -> "5-hour"
        Regex("seven|week", RegexOption.IGNORE_CASE).containsMatchIn(span) -> "week"
        else -> span
    }
    return (listOf(name) + parts + whenText).filter { it.isNotEmpty() }.joinToString(" ")
}

/** "≈ 1.2M tokens" a percent, for a pool's row. */
fun perPercent(n: Double) = "${tokens(Math.round(n))} tokens a percent"

/** One bar of the drawer's quota footer: a line of a provider. */
class QuotaLine(
    /** What the bar says: "5h", "7d", an agy row's name. */
    val label: String,
    /** The window in words. */
    val title: String,
    /** Percent used, 0 to 100. */
    val used: Double,
    val atReserve: Boolean,
    /** The percent used at which this bar's reserve is (its own: five-hour and weekly differ). */
    val reserve: Int,
    /** Past the reviews-only line: the host starts only PR reviews on it. */
    val reviewsOnly: Boolean = false,
    val resetsAtMs: Long? = null,
    /** agy gives its reset as text ("1h"), not a time. */
    val resetsIn: String = "",
    /** Told in the description only, never drawn in the bar or its tone: agy's Claude and GPT pool, when a Gemini pool is reported. */
    val minor: Boolean = false,
    /** Percent of the window already gone, 0 when unknown (it feeds the pace in the tip, not a tick). */
    val elapsed: Double = 0.0,
    /** Words when use runs ahead of the window; empty on pace. */
    val pace: String = "",
)

/** A provider's bars, under its mark. */
class QuotaSection(val vendor: String, val name: String, val lines: List<QuotaLine>)

/** The tone of a quota line: ok on pace, warn when the host sees it running ahead of its window, over near the stop reserve (the desktop's `quotaTone`). */
enum class QuotaTone { Ok, Warn, Over }

val QuotaLine.tone: QuotaTone
    get() = if (used >= 100 || atReserve || reviewsOnly || (reserve < 100 && used >= reserve - 5)) QuotaTone.Over else if (pace.isNotEmpty()) QuotaTone.Warn else QuotaTone.Ok

/** One thin bar of a provider's footer row: "5h", "wk" or the window's own label, and its line (the desktop's `FooterBar`). */
class FooterBar(val label: String, val line: QuotaLine)

private val shortWindow = Regex("five|\\b5\\s?h|hour", RegexOption.IGNORE_CASE)
private val weekWindow = Regex("week|\\b7\\s?d|\\bwk\\b", RegexOption.IGNORE_CASE)
private val modelWindow = Regex("\\b(opus|sonnet)\\b", RegexOption.IGNORE_CASE)

/**
 * The bars of a provider's footer row (the desktop's `quotaBars`): its five-hour window and its weekly window, each its own
 * (a provider with one shows one). A minor line is left to the description, and so is any other window (OpenCode Go's month)
 * until it is near its stop; a provider with neither window draws its fullest other one.
 */
fun quotaBars(lines: List<QuotaLine>): List<FooterBar> {
    val main = lines.filter { !it.minor }
    fun text(l: QuotaLine) = "${l.label} ${l.title}"
    val short = main.firstOrNull { shortWindow.containsMatchIn(text(it)) && !modelWindow.containsMatchIn(it.label) }
    // A plain weekly window wins over a model's (7d Opus), which only shows once it is at its line.
    fun isWeekly(l: QuotaLine) = l !== short && weekWindow.containsMatchIn(text(l))
    val weekly = main.firstOrNull { isWeekly(it) && !modelWindow.containsMatchIn(it.label) } ?: main.firstOrNull { isWeekly(it) }
    val others = main.filter { it !== short && it !== weekly }
    val out = ArrayList<FooterBar>()
    if (short != null) out.add(FooterBar("5h", short))
    if (weekly != null) out.add(FooterBar("wk", weekly))
    if (out.isEmpty() && others.isNotEmpty()) quotaWorst(others)?.let { out.add(FooterBar(it.label, it)) }
    else others.filter { it.tone == QuotaTone.Over }.forEach { out.add(FooterBar(it.label, it)) }
    if (out.isEmpty()) quotaWorst(lines)?.let { out.add(FooterBar(it.label, it)) }
    return out
}

/** "five_hour" and "seven-day window" read "5h" and "7d"; the model windows keep their model ("7d Opus"). */
private fun windowLabel(key: String, label: String): String {
    val k = "$key $label".lowercase()
    val base = when {
        Regex("five.?hour|\\b5h\\b").containsMatchIn(k) -> "5h"
        Regex("seven.?day|weekly|\\b7d\\b").containsMatchIn(k) -> "7d"
        else -> ""
    }
    if (base.isEmpty()) return label
    val model = when {
        "opus" in k -> "Opus"
        "sonnet" in k -> "Sonnet"
        else -> ""
    }
    return if (model.isNotEmpty()) "$base $model" else base
}

private fun minorWindow(key: String, label: String) = Regex("opus|sonnet", RegexOption.IGNORE_CASE).containsMatchIn("$key $label")

/** Whether a tier of the chain starts on the model an agy row measures: the host's match, else the names overlapping. */
private fun rowIsUsed(r: AgyRow, tiers: List<AgyTier>): Boolean {
    val names = listOf(r.group, r.label).map { it.trim().lowercase() }.filter { it.isNotEmpty() }
    return tiers.any { t ->
        if (t.group.isNotEmpty() || t.label.isNotEmpty()) return@any t.group == r.group && t.label == r.label
        val m = t.model.trim().lowercase()
        m.isNotEmpty() && names.any { it.contains(m) || m.contains(it) }
    }
}

/** agy's Gemini pool, by its group name as the host reports it: the pool agy's own models run on. */
private fun AgyRow.isGemini() = group.contains("gemini", ignoreCase = true)

/** The window a provider's footer row is drawn from: one used up, then one at the reserve or kept for reviews, then the fullest. A minor line never is, unless every line is (as the desktop's `quotaWorst`). */
fun quotaWorst(lines: List<QuotaLine>): QuotaLine? =
    lines.filter { !it.minor }.ifEmpty { lines }.maxWithOrNull(compareBy<QuotaLine>({ if (it.used >= 100) 2 else if (it.atReserve || it.reviewsOnly) 1 else 0 }, { it.used }))

/**
 * What the drawer's footer shows of the quota, a section per provider (the desktop's `quotaSections`): Claude's short
 * windows ("5h", "7d"; its Opus and Sonnet windows wait until one is at the reserve or reviews-only) and the agy rows a
 * tier of the chain starts on (else the fullest row); agy's bar is drawn from its Gemini pool, its other pools being minor
 * lines. With no reading, no sections.
 */
fun quotaSections(u: GetUsageResponse): List<QuotaSection> {
    val v = usageView(u)
    val sections = ArrayList<QuotaSection>()
    val claude = v.claude
        .filter { !minorWindow(it.key, it.label) || it.atReserve || it.reviewsOnly }
        .map { QuotaLine(windowLabel(it.key, it.label), "Claude ${it.label}", it.used, it.atReserve, it.reserve, it.reviewsOnly, it.resetsAtMs, elapsed = it.elapsed, pace = it.pace) }
    if (claude.isNotEmpty()) sections.add(QuotaSection("claude", "Claude", claude))
    // With no tier to say what is used, the fullest row stands for agy; with tiers, the rows they start on.
    val named = if (v.tiers.any { it.model.isNotEmpty() }) v.agy.filter { it.atReserve || it.reviewsOnly || rowIsUsed(it, v.tiers) } else emptyList()
    val used = if (named.isNotEmpty()) named else v.agy.sortedBy { it.left }.take(1)
    val byLeft = used.sortedBy { it.left }
    val gemini = v.agy.any { it.isGemini() }
    // With a Gemini pool, its rows come first (the fullest one when no tier uses it), the other pools after as minor lines.
    val chosen = if (gemini) {
        val main = byLeft.filter { it.isGemini() }.ifEmpty { v.agy.filter { it.isGemini() }.sortedBy { it.left }.take(1) }
        (main + byLeft.filter { !it.isGemini() }).take(3)
    } else byLeft.take(3)
    // Two pools can share a label ("Weekly Limit Remaining"): the group then says which.
    fun clash(r: AgyRow) = chosen.count { (it.label.ifEmpty { it.group }) == (r.label.ifEmpty { r.group }) } > 1
    val agy = chosen.map {
        QuotaLine(
            if (clash(it)) "${it.group} ${it.label}".trim() else it.label.ifEmpty { it.group },
            "agy ${it.group} ${it.label}".trim(), 100.0 - it.left, it.atReserve, it.reserve, it.reviewsOnly, resetsIn = it.resets,
            minor = gemini && !it.isGemini(), elapsed = it.elapsed, pace = it.pace,
        )
    }
    if (agy.isNotEmpty()) sections.add(QuotaSection("agy", "agy", agy))
    val go = v.go.map { w -> QuotaLine(w.label, "Go ${w.label}", w.used, w.reserve < 100 && w.used >= w.reserve, w.reserve, resetsAtMs = w.resetsAtMs, elapsed = w.elapsed, pace = w.pace) }
    if (go.isNotEmpty()) sections.add(QuotaSection("go", "OpenCode Go", go))
    return sections
}

/** When a window resets, as a span from [nowMs] ("resets in 2 h 10 min") within a day, else the day and time. */
fun resetText(atMs: Long?, nowMs: Long, dayAndTime: (Long) -> String): String {
    if (atMs == null) return "reset time unknown"
    val min = Math.round((atMs - nowMs) / 60_000.0)
    return when {
        min <= 0 -> "resetting"
        min < 60 -> "resets in $min min"
        min < 24 * 60 -> "resets in ${min / 60} h ${min % 60} min"
        else -> "resets ${dayAndTime(atMs)}"
    }
}

/**
 * What a quota bar says to a screen reader: the window, how full, when it resets and where the host stops starting work
 * (the desktop's `lineTip`).
 */
fun quotaTip(l: QuotaLine, nowMs: Long, dayAndTime: (Long) -> String): String {
    val reset = if (l.resetsAtMs != null) resetText(l.resetsAtMs, nowMs, dayAndTime) else resetWords(l.resetsIn, nowMs, dayAndTime)
    return listOfNotNull(
        "${l.title}: ${Math.round(l.used)}% used",
        reset.ifEmpty { null },
        if (l.reviewsOnly) "only PR reviews start on it now" else null,
        if (l.reserve < 100) "the host starts nothing new from ${l.reserve}%" else null,
    ).joinToString(", ")
}

/** agy gives its reset as text: a span ("3h") reads "resets in 3h", an ISO time as a time, anything else as given. */
private fun resetWords(text: String, nowMs: Long, dayAndTime: (Long) -> String): String {
    val t = text.trim()
    if (t.isEmpty()) return ""
    if (Regex("^\\d{4}-\\d\\d-\\d\\dT").containsMatchIn(t)) {
        val at = runCatching { java.time.Instant.parse(t).toEpochMilli() }.getOrNull()
        if (at != null) return resetText(at, nowMs, dayAndTime)
    }
    return if (Regex("^(\\d+\\s*[dhms][a-z]*\\s*)+$", RegexOption.IGNORE_CASE).matches(t)) "resets in $t" else "resets $t"
}

fun usd(v: Double): String = String.format(Locale.US, "$%.2f", v)

/** Token counts the way `mesh cost` writes them: 1.2M, 340k. */
fun tokens(n: Long): String {
    if (n < 1000) return n.toString()
    // The unit is chosen after rounding: 999_600 is 1.0M, not 1000k.
    return if (Math.round(n / 1e3) >= 1000) String.format(Locale.US, "%.1fM", n / 1e6) else "${Math.round(n / 1e3)}k"
}

/** One line of a cost table: the name, its total tokens first, how they split, and the dollars beside them. */
class CostRow(val name: String, val tokens: String, val detail: String, val usd: String, val unit: String = "tokens")

class CostSection(val title: String, val rows: List<CostRow>)

class CostView(
    /** "run abc123", "since 7d" and the like, as the host names what it measured. */
    val scope: String,
    /** The main figure: input + cache writes + output over every CLI, as "12.3M tokens". */
    val tokens: String,
    /** What the total holds, and the cache reads kept apart from it. */
    val breakdown: String,
    /** What the Claude sessions would cost at API prices ("≈ $4.51"): context beside the tokens, not the measure. */
    val usd: String,
    val pricesAsOf: String,
    /** Per CLI, how far its counts can be trusted. */
    val bases: List<Pair<String, String>>,
    val sections: List<CostSection>,
    /** Summary lines under the tables: reviews and root resets. */
    val notes: List<String>,
)

private fun split(input: Long, write: Long, output: Long, read: Long) =
    "input ${tokens(input)} · cache write ${tokens(write)} · output ${tokens(output)} · cache read ${tokens(read)}"

private fun approx(v: Double) = "≈ ${usd(v)}"

/** `mesh cost`'s tables for a phone: a row per CLI, kind, model and phase, agent; tokens first, dollars beside. */
fun costView(r: GetCostResponse): CostView {
    val sections = ArrayList<CostSection>()
    if (r.clisCount > 0) sections.add(CostSection("By CLI", r.clisList.map { CostRow("${it.cli} · ${it.calls} calls", tokens(it.total), split(it.input, it.w1 + it.w5, it.output, it.read), approx(it.usd)) }))
    if (r.kindsCount > 0) sections.add(CostSection("By kind", r.kindsList.map {
        CostRow("${it.kind} · ${it.sessions} sessions, ${it.calls} calls", tokens(it.total), "${String.format(Locale.US, "%.1f", it.tokenShare)}% of tokens · ${split(it.input, it.w1 + it.w5, it.output, it.read)}", approx(it.usd))
    }))
    if (r.byModelCount > 0) sections.add(CostSection("By model and phase", r.byModelList.map {
        val cost = if (it.providerUsd != 0.0 || it.model.startsWith("opencode-go/") || it.model.startsWith("opencode/")) {
            val kind = when {
                it.model.startsWith("opencode-go/") -> "Go"
                it.providerUsd != 0.0 -> "paid"
                else -> "free"
            }
            String.format(Locale.US, "%.2f (%s)", it.providerUsd, kind)
        } else approx(it.usd)
        CostRow("${it.model} · ${it.phase.ifEmpty { "-" }} · effort ${it.effort.ifEmpty { "-" }} · ${it.calls} calls", tokens(it.total), split(it.input, it.w1 + it.w5, it.output, it.read), cost)
    }))
    if (r.agentsCount > 0) sections.add(CostSection("By agent", r.agentsList.map {
        val name = if (it.run.isNotEmpty() && !r.scope.startsWith("run ")) "${it.run}:${it.name}" else it.name
        CostRow("$name · ${it.kind} · ${it.calls} calls", tokens(it.total), split(it.input, it.w1 + it.w5, it.output, it.read), "${approx(it.usd)} (plan ${String.format(Locale.US, "%.2f", it.planUsd)} / exec ${String.format(Locale.US, "%.2f", it.execUsd)})")
    }))
    if (r.verdictsCount > 0) sections.add(CostSection("Review findings by the root's verdict", r.verdictsList.map {
        val agreed = if (it.hasAgreedPct) "${it.agreedPct}% agreed" else "no verdicts yet"
        CostRow("${it.kind} · ${it.model} · ${it.tier} · effort ${it.effort.ifEmpty { "-" }}", it.reviews.toString(), "${it.findings} findings · $agreed · ${it.blocking} blocking", "", "reviews")
    }))
    val notes = ArrayList<String>()
    val rev = r.reviews
    if (rev.reviewedPrs > 0) {
        val by = rev.byCliMap.entries.sortedBy { it.key }.joinToString(", ") { "${it.key} ${trim(it.value)}" }
        notes.add("Reviews: ${rev.reviewedPrs} PRs, ${trim(rev.reviewersPerPr)} reviewers per PR ($by)")
    }
    if (rev.prs > 0) notes.add("Claude reviews: ${rev.prs} PRs, ≈ ${usd(rev.usd)} at API prices (≈ ${usd(rev.usdPerPr)} per PR)")
    if (r.resets > 0) notes.add("Root resets: ${r.resets}")
    return CostView(
        scope = r.scope,
        tokens = "${tokens(r.totalTokens)} tokens",
        breakdown = "input ${tokens(r.clisList.sumOf { it.input })}, cache write ${tokens(r.clisList.sumOf { it.w1 + it.w5 })}, output ${tokens(r.clisList.sumOf { it.output })}; cache reads ${tokens(r.totalRead)} apart",
        usd = "≈ ${usd(r.usd)}",
        pricesAsOf = r.pricesAsOf,
        bases = r.clisList.map { it.cli to it.basis },
        sections = sections,
        notes = notes,
    )
}

/** A number as `mesh cost` writes it: two decimals at most, no trailing zeros. */
private fun trim(v: Double): String = String.format(Locale.US, "%.2f", v).trimEnd('0').trimEnd('.')

/** The spans the cost view offers, besides one run: the host's `--since` and what the chip says. */
val COST_WINDOWS = listOf("24h" to "Last 24 hours", "7d" to "Last 7 days", "30d" to "Last 30 days")
