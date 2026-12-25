package dev.agentmesh.android.derive

import dev.agentmesh.android.lang.en
import dev.agentmesh.android.lang.languageLocale
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tn
import dev.agentmesh.android.lang.tr
import dev.agentmesh.gen.agentmesh.v1.OverviewSince
import dev.agentmesh.gen.agentmesh.v1.PlanCost
import java.text.DateFormat
import java.util.Date

// What a run's Details block says in a few lines, pure over the host's `SetMode` and `GetCost` answers: the desktop's
// `run-summary.ts`, case for case (`RunSummaryTest`). The workers' road is `Pipeline.kt`.

/** "Since 14:02: 2 merged, 1 failed", or "" when nothing of it happened or the device had no earlier look. */
fun sinceText(s: OverviewSince, at: Long?): String {
    if (at == null || at <= 0) return ""
    val parts = listOfNotNull(
        if (s.merged > 0) tn("{n} merged", "{n} merged", s.merged) else null,
        if (s.closed > 0) tn("{n} closed", "{n} closed", s.closed) else null,
        if (s.started > 0) tn("{n} started", "{n} started", s.started) else null,
        if (s.done > 0) tn("{n} done", "{n} done", s.done) else null,
        if (s.failed > 0) tn("{n} failed", "{n} failed", s.failed) else null,
    )
    if (parts.isEmpty()) return ""
    return t("Since {time}: {summary}", "time" to DateFormat.getTimeInstance(DateFormat.SHORT, languageLocale()).format(Date(at)), "summary" to parts.joinToString(", "))
}

enum class Mode(val id: String, val label: String, val hint: String) {
    Economy("economy", en("Economy"), en("The low end of the fitting band, fewer relay steps on a risky PR")),
    Balanced("balanced", en("Balanced"), en("The fitting band as it comes; the lead judges each task on merit")),
    Quality("quality", en("Quality"), en("The high end of the fitting band")),
}

fun normalizeMode(id: String): String = when (id) {
    "standard" -> "balanced"
    "budget" -> "economy"
    else -> id
}

fun modeOf(id: String): Mode? = Mode.entries.firstOrNull { it.id == normalizeMode(id) }

fun isModeValue(id: String): Boolean = modeOf(id) != null

/**
 * Where the effective mode comes from, in words: the host's `source` is `run`, `project <repo>` or `host`. A run without a mode of
 * its own says the value it follows and whose it is (`project` is the project's name).
 */
fun modeSourceText(source: String, mode: String = "", project: String = ""): String {
    if (source == "run") return t("Set for this run")
    val value = modeOf(mode)?.label
    return if (value != null) {
        when {
            source.startsWith("project") && project.isEmpty() -> t("{value}, from the project's default", "value" to tr(value))
            source.startsWith("project") -> t("{value}, from the {project} project's default", "value" to tr(value), "project" to project)
            else -> t("{value}, from the host default", "value" to tr(value))
        }
    } else {
        when {
            source.startsWith("project") && project.isEmpty() -> t("From the project's default")
            source.startsWith("project") -> t("From the {project} project's default", "project" to project)
            else -> t("From the host default")
        }
    }
}

enum class Pace(val id: String, val label: String, val hint: String) {
    Patient("patient", en("Patient"), en("No deadline: a fitting local model first, then free ones, waits for a busy local model or a free quota to reset instead of going paid")),
    Normal("normal", en("Normal"), en("Cheap first, never waits: a fitting local model first, then free ones, then the rest as they come; a busy local model or a spent free pool is skipped")),
    Urgent("urgent", en("Urgent"), en("Timed work: fastest reliable models (local and metered free included), 1 fast review, lifts Economy to Balanced, never waits")),
}

fun normalizePace(id: String): String = when (id) {
    "frugal" -> "normal"
    else -> id
}

fun paceOf(id: String): Pace? = Pace.entries.firstOrNull { it.id == normalizePace(id) }

/** Where the effective pace comes from, in words (`source` is `run`, `project <repo>` or `host`). */
fun paceSourceText(source: String, pace: String = "", project: String = ""): String {
    if (source == "run") return t("Set for this run")
    val value = paceOf(pace)?.label
    return if (value != null) {
        when {
            source.startsWith("project") && project.isEmpty() -> t("{value}, from the project's default", "value" to tr(value))
            source.startsWith("project") -> t("{value}, from the {project} project's default", "value" to tr(value), "project" to project)
            else -> t("{value}, from the host default", "value" to tr(value))
        }
    } else {
        when {
            source.startsWith("project") && project.isEmpty() -> t("From the project's default")
            source.startsWith("project") -> t("From the {project} project's default", "project" to project)
            else -> t("From the host default")
        }
    }
}

/** A project's own pace as the select's value (`inherit` for none). */
fun projectPaceValue(p: String): String {
    val n = normalizePace(p)
    return if (Pace.entries.any { it.id == n }) n else "inherit"
}

/** A project's own mode as the select's value (`inherit` for none). */
fun projectModeValue(m: String): String = if (isModeValue(m)) normalizeMode(m) else "inherit"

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

val ROLE_NAME = mapOf("lead" to en("Lead"), "plan" to en("Plan"), "build" to en("Build"), "review" to en("Reviews"), "research" to en("Research"), "lookup" to en("Lookups"), "other" to en("Other"))

private fun percentText(p: Double): String = if (p > 0 && p < 1) "<1%" else "${Math.round(p)}%"

/** One row per subscription the run used, the biggest first (the host sorts them); a role's share is of the plan's tokens. Both metrics on every row; an estimate carries "≈". */
fun planLines(plans: List<PlanCost>): List<PlanLine> = plans.map { p ->
    val basis = when (p.percentBasis) { "measured" -> PlanLine.Basis.Measured; "estimated" -> PlanLine.Basis.Estimated; else -> PlanLine.Basis.None }
    PlanLine(
        plan = p.plan, label = p.label,
        tokensText = if (p.tokensBasis == "estimated") t("≈ {count} tokens", "count" to tokens(p.tokens)) else t("{count} tokens", "count" to tokens(p.tokens)), tokensNote = p.tokensNote,
        percentText = if (basis == PlanLine.Basis.None) t("n/a") else "${if (basis == PlanLine.Basis.Estimated) "≈ " else ""}${percentText(p.percent)}",
        percentNote = p.percentNote,
        basis = basis, tokens = p.tokens,
        roles = p.rolesList.filter { it.tokens > 0 }.map { RoleShare(it.role, ROLE_NAME[it.role]?.let(::tr) ?: it.role, it.tokens, if (p.tokens > 0) it.tokens.toFloat() / p.tokens else 0f) },
    )
}
