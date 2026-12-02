package dev.agentmesh.android.derive

import dev.agentmesh.gen.agentmesh.v1.OverviewSince
import dev.agentmesh.gen.agentmesh.v1.PlanCost
import dev.agentmesh.gen.agentmesh.v1.RunOverview
import java.text.DateFormat
import java.util.Date

/**
 * What a run's Details block says in a few lines, pure over the host's `RunOverview`, `SetMode` and `GetCost` answers: the
 * desktop's `run-summary.ts`, case for case (`RunSummaryTest`).
 */
data class NowLine(val agentId: String, val name: String, val now: String)

data class RunSummary(
    /** The lead's headline, else the counts, else that nothing runs. */
    val headline: String,
    /** "3 events since the headline", empty when it is current or there is none. */
    val stale: String,
    /** The counts line when the headline is shown (so both show); empty when it is the headline itself. */
    val counts: String,
    /** Up to [MAX_NOW] working agents and what each does. */
    val working: List<NowLine>,
    /** Working agents not listed. */
    val more: Int,
    val needs: Int,
    val since: String,
)

const val MAX_NOW = 3

fun runSummary(o: RunOverview, sinceAt: Long?, since: OverviewSince? = if (o.hasSince()) o.since else null): RunSummary {
    val merged = o.donePrsList.count { it.pullRequest.state == "merged" }
    val needs = o.needsYouList.count { it.forUser }
    val counts = countsLine(o.workingCount, merged, o.troubleCount, needs)
    val headline = o.headline.trim()
    val first = { s: String -> s.lineSequence().firstOrNull { it.isNotBlank() }?.trim().orEmpty() }
    return RunSummary(
        headline = headline.ifEmpty { counts.ifEmpty { "Nothing is running." } },
        stale = if (headline.isNotEmpty() && o.eventsSinceHeadline > 0) "${o.eventsSinceHeadline} ${if (o.eventsSinceHeadline == 1) "event" else "events"} since the headline" else "",
        counts = if (headline.isNotEmpty()) counts else "",
        working = o.workingList.take(MAX_NOW).map { NowLine(it.agentId, it.name, first(it.now.ifEmpty { it.about })) },
        more = maxOf(0, o.workingCount - MAX_NOW),
        needs = needs,
        since = if (since != null) sinceText(since, sinceAt) else "",
    )
}

/** "Since 14:02: 2 merged, 1 failed", or "" when nothing of it happened or the device had no earlier look. */
fun sinceText(s: OverviewSince, at: Long?): String {
    if (at == null || at <= 0) return ""
    val parts = listOfNotNull(
        if (s.merged > 0) "${s.merged} merged" else null,
        if (s.closed > 0) "${s.closed} closed" else null,
        if (s.started > 0) "${s.started} started" else null,
        if (s.done > 0) "${s.done} done" else null,
        if (s.failed > 0) "${s.failed} failed" else null,
    )
    if (parts.isEmpty()) return ""
    return "Since ${DateFormat.getTimeInstance(DateFormat.SHORT).format(Date(at))}: ${parts.joinToString(", ")}"
}

enum class Mode(val id: String, val label: String, val hint: String) {
    Budget("budget", "Budget", "The cheapest models that can do the job"),
    Balanced("balanced", "Balanced", "Cheap models for routine work, strong ones where it matters"),
    Quality("quality", "Quality", "The strongest models"),
}

fun modeOf(id: String): Mode? = Mode.entries.firstOrNull { it.id == id }

fun isModeValue(id: String): Boolean = modeOf(id) != null

/**
 * Where the effective mode comes from, in words: the host's `source` is `run`, `project <repo>` or `host`. A run without a mode of
 * its own says the value it follows and whose it is (`project` is the project's name).
 */
fun modeSourceText(source: String, mode: String = "", project: String = ""): String {
    if (source == "run") return "Set for this run"
    val from = if (source.startsWith("project")) (if (project.isEmpty()) "the project's default" else "the $project project's default") else "the host default"
    val value = modeOf(mode)?.label
    return if (value != null) "$value, from $from" else "From $from"
}

/** A project's own mode as the select's value (`inherit` for none). */
fun projectModeValue(m: String): String = if (isModeValue(m)) m else "inherit"

data class PlanLine(
    val plan: String,
    val label: String,
    /** The plan's tokens in this run: "4.2M tokens", "≈ 4.2M tokens" when the CLI records no exact count (agy). */
    val tokensText: String,
    /** How the tokens are known, and what the CLI records of them. */
    val tokensNote: String,
    /** The plan's share of its week: "91%", "≈ 4%" (estimated), or "n/a" when the plan has no window to take a share of. */
    val percentText: String,
    /** How the share was worked out, or why there is none. */
    val percentNote: String,
    val basis: Basis,
    val tokens: Long,
    val roles: List<RoleShare>,
) {
    enum class Basis { Measured, Estimated, None }
    /** The notes worth reading on a screen with no hover: of an estimate, or of a share that isn't there. A measured figure needs none. */
    val notes: List<String> get() = listOfNotNull(
        percentNote.takeIf { basis != Basis.Measured && it.isNotEmpty() },
        tokensNote.takeIf { tokensText.startsWith("≈") && it.isNotEmpty() },
    )
}

data class RoleShare(val role: String, val name: String, val tokens: Long, val share: Float)

val ROLE_NAME = mapOf("root" to "Lead", "worker" to "Workers", "reviewer" to "Reviewers", "asker" to "Askers", "peer" to "Peers", "other" to "Other")

private fun percentText(p: Double): String = if (p > 0 && p < 1) "<1%" else "${Math.round(p)}%"

/** One row per subscription the run used, the biggest first (the host sorts them); a role's share is of the plan's tokens. Both metrics on every row; an estimate carries "≈". */
fun planLines(plans: List<PlanCost>): List<PlanLine> = plans.map { p ->
    val basis = when (p.percentBasis) { "measured" -> PlanLine.Basis.Measured; "estimated" -> PlanLine.Basis.Estimated; else -> PlanLine.Basis.None }
    PlanLine(
        plan = p.plan, label = p.label,
        tokensText = "${if (p.tokensBasis == "estimated") "≈ " else ""}${tokens(p.tokens)} tokens", tokensNote = p.tokensNote,
        percentText = if (basis == PlanLine.Basis.None) "n/a" else "${if (basis == PlanLine.Basis.Estimated) "≈ " else ""}${percentText(p.percent)}",
        percentNote = p.percentNote,
        basis = basis, tokens = p.tokens,
        roles = p.rolesList.filter { it.tokens > 0 }.map { RoleShare(it.role, ROLE_NAME[it.role] ?: it.role, it.tokens, if (p.tokens > 0) it.tokens.toFloat() / p.tokens else 0f) },
    )
}
