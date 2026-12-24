package dev.agentmesh.android.derive

import dev.agentmesh.gen.agentmesh.v1.Place
import dev.agentmesh.gen.agentmesh.v1.PlaceKind
import dev.agentmesh.gen.agentmesh.v1.ProjectStart
import dev.agentmesh.gen.agentmesh.v1.ProjectStartState

/** A project the host already has, as the "Where?" field lists it: its look is the one its tab has. */
data class KnownProject(val repo: String, val group: String, val name: String, val colour: Int, val icon: Int, val leads: Int, val hidden: Boolean)

/** The projects of [hostId], those in sight first; the ones the user hid say so. */
fun HomeTabs.known(hostId: String, hidden: Set<String>): List<KnownProject> = (tabs + quiet).filter { it.hostId == hostId }.map { t ->
    KnownProject(t.repo, t.group, t.name, t.colour, t.icon, t.leads.size, t.key in hidden)
}

private val url = Regex("""^[\w.+-]+://\S+$|^[\w.-]+@[\w.-]+:\S+$""")
private val github = Regex("""^[A-Za-z0-9-]+/[\w.-]+$""")

/** What is typed names a repo by itself (its URL, or `owner/repo` of GitHub): there is nothing to search for. */
fun isRepoUrl(query: String): Boolean = url.matches(query) || github.matches(query)

fun isPath(query: String): Boolean = query.startsWith("~") || query.startsWith("/")

fun startAtWork(s: ProjectStart): Boolean = s.state == ProjectStartState.PROJECT_START_STATE_PREPARING || s.state == ProjectStartState.PROJECT_START_STATE_STARTING

/** What a project start does now, in a few words. */
fun startWords(s: ProjectStart): String = when {
    s.state == ProjectStartState.PROJECT_START_STATE_FAILED -> s.error.ifEmpty { "It could not start" }
    s.state == ProjectStartState.PROJECT_START_STATE_STARTING -> "Starting the lead"
    s.place.kind == PlaceKind.PLACE_KIND_REMOTE -> if (s.percent > 0) "Cloning, ${s.percent}%" else "Cloning"
    s.place.kind == PlaceKind.PLACE_KIND_NEW -> "Creating the project"
    else -> "Making the first commit"
}

/** What starting in a place does to the host's disk; nothing for a repo it has. */
fun placeLine(p: Place): String = when (p.kind) {
    PlaceKind.PLACE_KIND_REMOTE -> "Clones to ${p.shownPath}"
    PlaceKind.PLACE_KIND_NEW -> "Creates ${p.shownPath}"
    else -> p.shownPath
}
