package dev.agentmesh.android.derive

import dev.agentmesh.android.lang.t
import dev.agentmesh.gen.agentmesh.v1.StartWait
import dev.agentmesh.gen.agentmesh.v1.StartWaitKind

import dev.agentmesh.gen.agentmesh.v1.Place
import dev.agentmesh.gen.agentmesh.v1.PlaceKind
import dev.agentmesh.gen.agentmesh.v1.ProjectStart
import dev.agentmesh.gen.agentmesh.v1.ProjectStartState

/** A project the host already has, as the "Where?" field lists it: its look is the one its tab has. */
data class KnownProject(val repo: String, val group: String, val name: String, val colour: Int, val icon: Int, val leads: Int, val hidden: Boolean, val general: Boolean = false)

/** The projects of [hostId], those in sight first; the ones the user hid say so. */
fun HomeTabs.known(hostId: String, hidden: Set<String>): List<KnownProject> = all.filter { it.hostId == hostId }.sortedBy { t -> quiet.any { it.key == t.key } }.map { t ->
    KnownProject(t.repo, t.group, t.name, t.colour, t.icon, t.leads.size, t.key in hidden, t.general)
}

private val url = Regex("""^[\w.+-]+://\S+$|^[\w.-]+@[\w.-]+:\S+$""")
private val github = Regex("""^[A-Za-z0-9-]+/[\w.-]+$""")

/** What is typed names a repo by itself (its URL, or `owner/repo` of GitHub): there is nothing to search for. */
fun isRepoUrl(query: String): Boolean = url.matches(query) || github.matches(query)

fun isPath(query: String): Boolean = query.startsWith("~") || query.startsWith("/")

fun startAtWork(s: ProjectStart): Boolean = s.state == ProjectStartState.PROJECT_START_STATE_PREPARING || s.state == ProjectStartState.PROJECT_START_STATE_STARTING || s.state == ProjectStartState.PROJECT_START_STATE_WAITING

/** What a project start does now, in a few words. */
fun startWords(s: ProjectStart): String = when {
    s.state == ProjectStartState.PROJECT_START_STATE_FAILED -> s.error.ifEmpty { t("It could not start") }
    s.state == ProjectStartState.PROJECT_START_STATE_WAITING -> waitWords(s.wait).first
    s.state == ProjectStartState.PROJECT_START_STATE_STARTING -> t("Starting the lead")
    s.place.kind == PlaceKind.PLACE_KIND_REMOTE -> if (s.percent > 0) t("Cloning, {percent}%", "percent" to s.percent) else t("Cloning")
    s.place.kind == PlaceKind.PLACE_KIND_NEW -> t("Creating the project")
    else -> t("Making the first commit")
}

/** Why a start waits for room on its computer, and the numbers it waits on (empty where there are none). */
fun waitWords(w: StartWait): Pair<String, String> {
    val short = t("This computer is short of memory.")
    fun gb(mb: Long) = String.format(java.util.Locale.ROOT, "%.1f", mb / 1024.0)
    return when (w.kind) {
        StartWaitKind.START_WAIT_KIND_PRESSURE -> short to t("Memory pressure {now}%, starts below {limit}%", "now" to Math.round(w.pressure), "limit" to Math.round(w.pressureMax))
        StartWaitKind.START_WAIT_KIND_MEMORY -> short to t("{left} GB of memory left, starts at {need} GB", "left" to gb(w.freeMb), "need" to gb(w.needMb))
        StartWaitKind.START_WAIT_KIND_AGENTS -> t("This computer runs as many agents as it may.") to (if (w.cap > 0) t("{n} of {cap} agents are running, starts when one stops", "n" to w.agents, "cap" to w.cap) else "")
        else -> w.text to ""
    }
}

/** What starting in a place does to the host's disk; nothing for a repo it has. */
fun placeLine(p: Place): String = when (p.kind) {
    PlaceKind.PLACE_KIND_REMOTE -> t("Clones to {path}", "path" to p.shownPath)
    PlaceKind.PLACE_KIND_NEW -> t("Creates {path} with a Git repo, then starts", "path" to p.shownPath)
    else -> p.shownPath
}

/** A name for a super project of these repos: what their names start with alike ("shop" of shop-api and shop-web), else the first two. */
fun groupName(names: List<String>, taken: Set<String>): String {
    val same = names.reduceOrNull { a, b -> a.commonPrefixWith(b, ignoreCase = true) }.orEmpty()
    // Whole words only: "shop" and "shopping" share no name.
    val whole = names.all { it.length == same.length || it[same.length] in "-_. " }
    val stem = (if (whole) same else same.substring(0, same.indexOfLast { it in "-_. " }.coerceAtLeast(0))).trim('-', '_', '.', ' ')
    val name = if (stem.length >= 2) stem else names.take(2).joinToString("-")
    return generateSequence(1) { it + 1 }.map { if (it == 1) name else "$name-$it" }.first { it !in taken }
}
