package dev.agentmesh.android.derive

import dev.agentmesh.android.lang.t

import dev.agentmesh.android.store.toMillis
import dev.agentmesh.gen.agentmesh.v1.AgyUsageRow
import dev.agentmesh.gen.agentmesh.v1.ClaudeUsage
import dev.agentmesh.gen.agentmesh.v1.GetUsageResponse
import dev.agentmesh.gen.agentmesh.v1.CliUsageWindow
import dev.agentmesh.gen.agentmesh.v1.GoUsageWindow
import dev.agentmesh.gen.agentmesh.v1.ModelHold
import dev.agentmesh.gen.agentmesh.v1.UsageGapReason
import java.util.Locale

/**
 * What `mesh usage` shows, as the rows of the drawer's quota footer (the desktop's `usage.ts`, with its rules). Nothing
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

/** A model the host is not starting now because it hit a limit (or Claude's canary on it failed): a device may lift it early. */
class HoldRow(
    /** The agent kind that reported it: "claude", "agy", "opencode", "copilot", "codex" or "cursor". */
    val kind: String,
    /** The stored key: a model id, a provider group, or "*" for every model of the kind. */
    val model: String,
    /** When it is free again; null when the host sent none. */
    val untilMs: Long?,
    /** The line `mesh usage` shows for it. */
    val about: String,
    /** The account of the kind it is on: an added account's id, or "" for the implicit default. */
    val account: String = "",
)

/** One added account's own reading: its CLI's meter beside the default login's (`GetUsageResponse.accounts`). */
class AccountUsageView(
    /** The account's id ("" would be the implicit default, which never appears here). */
    val account: String,
    val cli: String,
    val name: String,
    val claude: List<QuotaBar>,
    val agy: List<AgyRow>,
    val go: List<GoWindow>,
    val cliWindows: List<CliWindowView>,
    val holds: List<HoldRow>,
)

/** One window of a CLI's meter the host sends as `CliUsageWindow` (Codex's windows, Grok Build's weekly or monthly pool). */
class CliWindowView(
    val cli: String,
    val plan: String,
    val account: String,
    val label: String,
    val used: Double,
    val resetsAtMs: Long?,
    val weekly: Boolean,
    val reserve: Int,
)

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
    /** Codex's and Grok Build's windows of the default login; empty when the host has no reading. */
    val cliWindows: List<CliWindowView>,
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
    /** Every model held at a limit now, of any kind: what the usage block lifts. */
    val holds: List<HoldRow> = emptyList(),
    /** Each added account's own reading: a meter per account beside the default login's (empty on a single-account host). */
    val accounts: List<AccountUsageView> = emptyList(),
)

/** The models a host holds at a limit now, each with when it is free again and the account it is on. */
fun holdsOf(u: GetUsageResponse): List<HoldRow> =
    u.holdsList.map { HoldRow(it.kind, it.model, if (it.hasUntil()) it.until.toMillis() else null, it.about, it.account) }

/** A host's or an account's holds, as the usage block draws them. */
private fun holdRows(holds: List<ModelHold>): List<HoldRow> =
    holds.map { HoldRow(it.kind, it.model, if (it.hasUntil()) it.until.toMillis() else null, it.about, it.account) }

/** Claude's windows as bars: the reserve each was read against, and which are at it. */
private fun claudeBars(c: ClaudeUsage, split: Boolean, reserve: Int, reserveWeekly: Int): List<QuotaBar> =
    c.windowsList.map { w ->
        // The host says which windows are at the reserve (a window whose reset has passed isn't, whatever it last read).
        QuotaBar(
            w.key, w.label, w.used, w.label in c.atReserveList, if (w.hasResetsAt()) w.resetsAt.toMillis() else null,
            w.label in c.reviewsOnlyList,
            if (split) w.reserve else if (w.key == "five_hour") reserve else reserveWeekly,
            w.elapsed, w.pace, w.worth,
        )
    }

/**
 * agy's rows: what is left, and the reserve each is read against. The host says which rows are at their line (a weekly row
 * has the weekly reserve). A host that predates the weekly reserve sends no flags: its one reserve, from `min_quota`, is
 * read as before.
 */
private fun agyRows(u: GetUsageResponse, rows: List<AgyUsageRow>): List<AgyRow> {
    val split = u.splitReserves
    val reserve = u.quotaStop
    val reserveWeekly = if (split) u.quotaStopWeekly else reserve
    return rows.map {
        AgyRow(
            it.group, it.label, it.left, it.resets, if (split) it.atReserve else reserve < 100 && it.left <= u.minQuota, it.reviewsOnly,
            // The row's own reserve (agy's `quota_stop.agy`, 100 for none); an older host sends none, and the global lines stand.
            if (it.reserve > 0) it.reserve else if (Regex("week", RegexOption.IGNORE_CASE).containsMatchIn(it.label)) reserveWeekly else reserve,
            it.elapsed, it.pace, it.worth,
        )
    }
}

private fun cliWindows(windows: List<CliUsageWindow>): List<CliWindowView> =
    windows.map { CliWindowView(it.cli, it.plan, it.account, it.label, it.used, if (it.hasResetsAt()) it.resetsAt.toMillis() else null, it.weekly, it.reserve.toInt()) }

private fun goWindows(windows: List<GoUsageWindow>): List<GoWindow> =
    windows.map { GoWindow(it.key, it.label, it.used, it.status, it.reserve.toInt(), if (it.hasResetsAt()) it.resetsAt.toMillis() else null, it.elapsed, paceText(it.pace)) }

fun usageView(u: GetUsageResponse): UsageView {
    val reserve = u.quotaStop
    // A host that predates the weekly reserve sends no `splitReserves`: its one reserve held every window, and the new
    // fields are unset (0 is then not a setting).
    val split = u.splitReserves
    val reserveWeekly = if (split) u.quotaStopWeekly else reserve
    val claude = claudeBars(u.claude, split, reserve, reserveWeekly)
    val agy = agyRows(u, u.agyRowsList)
    val tiers = u.agyTiersList.map { AgyTier(it.tier, it.model, if (it.hasLeft) it.left else null, it.notesList, it.group, it.label) }
    val go = goWindows(u.goList)
    val pools = u.poolsList.filter { it.tokensPerPercent > 0 }
        .map { PoolView(poolLabel(it.pool), it.tokensPerPercent, if (it.hasMeasuredAt()) it.measuredAt.toMillis() else null) }
        .sortedByDescending { it.tokensPerPercent }
    val freeLimits = u.freeLimitsList.map { FreeLimit(it.model, it.hits, if (it.hasLastHit()) it.lastHit.toMillis() else null, if (it.hasResetsAt()) it.resetsAt.toMillis() else null, it.estDailyTokens) }
    val warnings = claude.filter { it.atReserve }.map { t("Claude {label}", "label" to it.label) } + agy.filter { it.atReserve }.map { t("Antigravity {group} {label}", "group" to it.group, "label" to it.label) }
    val reviewsOnlyWarnings = claude.filter { it.reviewsOnly }.map { t("Claude {label}", "label" to it.label) } + agy.filter { it.reviewsOnly }.map { t("Antigravity {group} {label}", "group" to it.group, "label" to it.label) }
    // The top-level fields are the default login's; an added account carries its own reading.
    val accounts = u.accountsList.map {
        AccountUsageView(
            it.account, it.cli, it.name,
            claudeBars(it.claude, split, reserve, reserveWeekly),
            agyRows(u, it.agyRowsList),
            goWindows(it.goList),
            cliWindows(it.cliWindowsList),
            holdRows(it.holdsList),
        )
    }
    return UsageView(
        reserve, reserveWeekly, if (split) u.reviewsOnlyClaude else 100, if (split) u.reviewsOnlyAgy else 100,
        claude, u.claude.source, if (u.claude.hasFetchedAt()) u.claude.fetchedAt.toMillis() else null, agy, tiers, warnings, reviewsOnlyWarnings,
        cliWindows(u.cliWindowsList), go, u.goSource, if (u.hasGoFetchedAt()) u.goFetchedAt.toMillis() else null, freeLimits,
        u.unit, pools, u.heldList, holdsOf(u), accounts,
    )
}

/** OpenCode Go says "ahead" or "under"; Claude and agy send a sentence, which stays as it is. Only a warning is kept: "under" is room to spare, which needs no warning. */
private fun paceText(p: String): String = when (p) {
    "ahead" -> t("Running ahead of the window: it would hit the limit before the reset")
    "under" -> ""
    else -> p
}

/** "claude:seven_day" and "agy:Gemini:weekly" in words: "Claude week", "agy Gemini week". */
private fun poolLabel(pool: String): String {
    val parts = pool.split(":").toMutableList()
    val cli = parts.removeAt(0)
    val span = if (parts.isEmpty()) "" else parts.removeAt(parts.size - 1)
    val name = when (cli) { "claude" -> "Claude" /* lang:ok: a product name */; "opencode-go" -> "OpenCode Go" /* lang:ok: a product name */; else -> cli }
    val whenText = when {
        Regex("five|short", RegexOption.IGNORE_CASE).containsMatchIn(span) -> t("5-hour")
        Regex("seven|week", RegexOption.IGNORE_CASE).containsMatchIn(span) -> t("week")
        else -> span
    }
    return (listOf(name) + parts + whenText).filter { it.isNotEmpty() }.joinToString(" ")
}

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
    /** [title] without its provider, for a list under the provider's name. */
    val short: String = "",
)

/** A provider's bars, under its mark, for the default login or an added account. */
class QuotaSection(val vendor: String, val name: String, val lines: List<QuotaLine>, val account: String = "", /** The windows its meter gives no figure for, and why: "5 hours: off now". */ val gaps: String = "")

/** The tone of a quota line: ok on pace, warn when the host sees it running ahead of its window, over near the stop reserve (the desktop's `quotaTone`). */
enum class QuotaTone { Ok, Warn, Over }

val QuotaLine.tone: QuotaTone
    get() = if (used >= 100 || atReserve || reviewsOnly || (reserve < 100 && used >= reserve - 5)) QuotaTone.Over else if (pace.isNotEmpty()) QuotaTone.Warn else QuotaTone.Ok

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
        "opus" in k -> "Opus" /* lang:ok: a model name */
        "sonnet" in k -> "Sonnet" /* lang:ok: a model name */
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
 * What the drawer's footer shows of the quota, a section per provider (the desktop's `quotaSections`): Claude's windows
 * (its Opus and Sonnet windows wait until one is at the reserve or reviews-only), agy's pools and OpenCode Go's windows.
 * Every window of an agy pool in use is shown, not only the row the host matched to a tier (the one that gates it now,
 * which moves between the five-hour and the weekly): a pool a tier starts on, else the pool of the fullest row. With a
 * Gemini pool the bars are drawn from it, the other pools being minor lines. With no reading, no sections.
 * Each added account that has a reading gets its own section, titled with the account ("Claude (work)"): one meter per account.
 */
fun quotaSections(u: GetUsageResponse): List<QuotaSection> {
    val v = usageView(u)
    val gaps = { cli: String, account: String, lines: List<QuotaLine> -> gapsOf(u, cli, account, lines) }
    val sections = sectionsOf(v.claude, v.agy, v.tiers, v.go, v.cliWindows, gaps).toMutableList()
    for (a in v.accounts) sections.addAll(sectionsOf(a.claude, a.agy, emptyList(), a.go, a.cliWindows, gaps, a.name, a.account))
    return sections
}

/** agy names a row by what remains ("Weekly Limit Remaining"); here the percent is what is used. */
private fun ofUse(label: String) = label.replace(Regex(" remaining$", RegexOption.IGNORE_CASE), "")

/** What an account's meter gives no figure for, in a line ("5 hours: off now · Month: no limit"). One that [lines] has is left out: another of agy's pools lacks it. */
private fun gapsOf(u: GetUsageResponse, cli: String, account: String, lines: List<QuotaLine>): String = u.gapsList.filter { g ->
    val named = when (g.window) { "5h" -> Regex("five|hour|\\b5h"); "week" -> Regex("week|seven"); else -> Regex("month") }
    g.cli == cli && g.account == account && lines.none { !it.minor && named.containsMatchIn("${it.label} ${it.title}".lowercase()) }
}.joinToString(" · ") {
    // The same words as the bars'.
    val window = when (it.window) { "week" -> "7d"; "month" -> t("Month"); else -> it.window }
    val why = when (it.reason) {
        UsageGapReason.USAGE_GAP_REASON_NO_LIMIT -> t("no limit")
        UsageGapReason.USAGE_GAP_REASON_OFF -> t("off now")
        UsageGapReason.USAGE_GAP_REASON_NOT_REPORTED -> t("not reported")
        else -> t("no figure")
    }
    t("{window}: {why}", "window" to window, "why" to why)
}

/** A provider's sections, from the default login's reading or an added account's (titled with the account's name). */
private fun sectionsOf(
    claudeWindows: List<QuotaBar>,
    agyReadings: List<AgyRow>,
    tiers: List<AgyTier>,
    goReadings: List<GoWindow>,
    cliReadings: List<CliWindowView>,
    gaps: (cli: String, account: String, lines: List<QuotaLine>) -> String,
    suffix: String = "",
    account: String = "",
): List<QuotaSection> {
    val sections = ArrayList<QuotaSection>()
    val claude = claudeWindows
        .filter { !minorWindow(it.key, it.label) || it.atReserve || it.reviewsOnly }
        .map { QuotaLine(windowLabel(it.key, it.label), t("Claude {label}", "label" to it.label), it.used, it.atReserve, it.reserve, it.reviewsOnly, it.resetsAtMs, elapsed = it.elapsed, pace = it.pace, short = it.label) }
    if (claude.isNotEmpty()) sections.add(QuotaSection("claude", if (suffix.isEmpty()) "Claude" /* lang:ok: a product name */ else t("Claude ({account})", "account" to suffix), claude, account, gaps("claude", account, claude)))
    val byLeft = agyReadings.sortedBy { it.left }
    val inUse = if (tiers.any { it.model.isNotEmpty() }) agyReadings.filter { rowIsUsed(it, tiers) }.map { it.group }.toSet() else emptySet()
    val gemini = agyReadings.any { it.isGemini() }
    val own = if (gemini) byLeft.filter { it.isGemini() } else byLeft
    val main = own.filter { it.group in inUse }.ifEmpty { if (gemini) own else own.filter { it.group == own.firstOrNull()?.group } }
    val chosen = main + byLeft.filter { it !in main && (it.atReserve || it.reviewsOnly || it.group in inUse) }
    // Two pools can share a label ("Weekly Limit Remaining"): the group then says which.
    fun clash(r: AgyRow) = chosen.count { (it.label.ifEmpty { it.group }) == (r.label.ifEmpty { r.group }) } > 1
    val agy = chosen.map {
        QuotaLine(
            if (clash(it)) "${it.group} ${ofUse(it.label)}".trim() else ofUse(it.label).ifEmpty { it.group },
            "agy ${it.group} ${ofUse(it.label)}".trim(), 100.0 - it.left, it.atReserve, it.reserve, it.reviewsOnly, resetsIn = it.resets,
            minor = gemini && !it.isGemini(), elapsed = it.elapsed, pace = it.pace, short = "${it.group} ${ofUse(it.label)}".trim(),
        )
    }
    if (agy.isNotEmpty()) sections.add(QuotaSection("agy", if (suffix.isEmpty()) "agy" /* lang:ok: a CLI name */ else t("Antigravity ({account})", "account" to suffix), agy, account, gaps("agy", account, agy)))
    val go = goReadings.map { w -> QuotaLine(w.label, t("Go {label}", "label" to w.label), w.used, w.reserve < 100 && w.used >= w.reserve, w.reserve, resetsAtMs = w.resetsAtMs, elapsed = w.elapsed, pace = w.pace, short = w.label) }
    if (go.isNotEmpty()) sections.add(QuotaSection("go", if (suffix.isEmpty()) "OpenCode Go" /* lang:ok: a product name */ else t("OpenCode Go ({account})", "account" to suffix), go, account, gaps("opencode", account, go)))
    // Codex and Grok Build: one section per CLI, its windows as lines (a weekly pool is the week column, a monthly one the month column, of the bar).
    for (cli in cliReadings.map { it.cli }.distinct()) {
        val name = when (cli) { "codex" -> "Codex" /* lang:ok: a CLI name */; "cursor" -> "Grok Build" /* lang:ok: a CLI name */; else -> cli }
        val lines = cliReadings.filter { it.cli == cli }.map {
            QuotaLine(
                if (it.weekly) t("week") else it.label, "$name ${it.label}".trim(), it.used, it.reserve < 100 && it.used >= it.reserve, it.reserve,
                resetsAtMs = it.resetsAtMs, short = it.label,
            )
        }
        if (lines.isNotEmpty()) sections.add(QuotaSection(cli, if (suffix.isEmpty()) name else t("{name} ({account})", "name" to name, "account" to suffix), lines, account, gaps(cli, account, lines)))
    }
    return sections
}

/** When a held model is free again ("free in 2 h 10 min"), or the host's own line when it sent no time. */
fun holdText(h: HoldRow, nowMs: Long, dayAndTime: (Long) -> String): String {
    val at = h.untilMs ?: return h.about
    val min = Math.round((at - nowMs) / 60_000.0)
    return when {
        min <= 0 -> t("free now")
        min < 60 -> t("free in {min} min", "min" to min)
        min < 24 * 60 -> t("free in {hours} h {min} min", "hours" to min / 60, "min" to min % 60)
        else -> t("free {when}", "when" to dayAndTime(at))
    }
}

/** A hold's model in words: the id, or "every model" for the kind's wildcard. */
fun holdModel(h: HoldRow): String {
    val model = when (h.model) {
        "opencode-go/*" -> t("every OpenCode Go model")
        "*" -> t("every model")
        "denied" -> t("every model (access denied)")
        else -> modelLabel(h.model)
    }
    return t("{kind} {model}", "kind" to cliName(h.kind), "model" to model)
}

/** When a window resets, as a span from [nowMs] ("resets in 2 h 10 min") within a day, else the day and time. */
fun resetText(atMs: Long?, nowMs: Long, dayAndTime: (Long) -> String): String {
    if (atMs == null) return t("reset time unknown")
    val min = Math.round((atMs - nowMs) / 60_000.0)
    return when {
        min <= 0 -> t("resetting")
        min < 60 -> t("resets in {min} min", "min" to min)
        min < 24 * 60 -> t("resets in {hours} h {min} min", "hours" to min / 60, "min" to min % 60)
        else -> t("resets {when}", "when" to dayAndTime(atMs))
    }
}

/** Under a limit's name: when it resets, and from where the host starts nothing new on it. */
fun quotaTip(l: QuotaLine, nowMs: Long, dayAndTime: (Long) -> String): String {
    val reset = if (l.resetsAtMs != null) resetText(l.resetsAtMs, nowMs, dayAndTime) else resetWords(l.resetsIn, nowMs, dayAndTime)
    val hasReset = reset.isNotEmpty()
    val reviews = l.reviewsOnly
    val reserve = l.reserve < 100
    return when {
        hasReset && reviews && reserve -> t("{reset}, only PR reviews start on it now, reserve from {percent}%", "reset" to reset, "percent" to l.reserve)
        hasReset && reviews -> t("{reset}, only PR reviews start on it now, no reserve", "reset" to reset)
        hasReset && reserve -> t("{reset}, reserve from {percent}%", "reset" to reset, "percent" to l.reserve)
        hasReset -> t("{reset}, no reserve", "reset" to reset)
        reviews && reserve -> t("only PR reviews start on it now, reserve from {percent}%", "percent" to l.reserve)
        reviews -> t("only PR reviews start on it now, no reserve")
        reserve -> t("reserve from {percent}%", "percent" to l.reserve)
        else -> t("no reserve")
    }
}

/** agy gives its reset as text: a span ("3h") reads "resets in 3h", an ISO time as a time, anything else as given. */
private fun resetWords(text: String, nowMs: Long, dayAndTime: (Long) -> String): String {
    val t = text.trim()
    if (t.isEmpty()) return ""
    if (Regex("^\\d{4}-\\d\\d-\\d\\dT").containsMatchIn(t)) {
        val at = runCatching { java.time.Instant.parse(t).toEpochMilli() }.getOrNull()
        if (at != null) return resetText(at, nowMs, dayAndTime)
    }
    return if (Regex("^(\\d+\\s*[dhms][a-z]*\\s*)+$", RegexOption.IGNORE_CASE).matches(t)) t("resets in {resets}", "resets" to t) else t("resets {resets}", "resets" to t)
}

/** Token counts the way `mesh cost` writes them: 1.2M, 340k. */
fun tokens(n: Long): String {
    if (n < 1000) return n.toString()
    // The unit is chosen after rounding: 999_600 is 1.0M, not 1000k.
    return if (Math.round(n / 1e3) >= 1000) String.format(Locale.US, "%.1fM", n / 1e6) else "${Math.round(n / 1e3)}k"
}
