package dev.agentmesh.android.derive

import dev.agentmesh.android.lang.t

/**
 * A draft is a chat that is not started yet: "New lead", "New agent" and a run's "Add an agent" open one as a screen with its
 * composer (the desktop's `drafts.ts`). It lives on this device only; the host hears of it with the first message
 * (`HostRuntime.startDraft`), which starts the run and the agent in one go.
 */
enum class DraftRole { Lead, Agent, Worker }

data class DraftSpec(
    val hostId: String,
    val role: DraftRole,
    /** A plain agent's CLI; a lead's or a worker's is chosen in the composer. Empty: the host's default. */
    val kind: String = "",
    /** The project folder the agent works in; empty with a [group], or when the host picks. */
    val repo: String = "",
    /** A super project's name: the agent works at the group. */
    val group: String = "",
    /** The run a worker joins. */
    val runId: String = "",
    /** A project start (`ProjectStart.id`) this draft goes on with: its progress, or its message again after it failed. */
    val start: String = "",
    /** The New project draft: a new folder is picked already. */
    val newProject: Boolean = false,
)

/** What the composer sends with a draft's first message. */
data class DraftChoice(
    val kind: String = "",
    val tier: String = "",
    val model: String = "",
    val effort: String = "",
    /** The branch or commit the worktree starts from; empty: the repo's default branch. */
    val base: String = "",
    /** Extra CLI arguments; null takes the project's or the host's, empty means none. */
    val launch: List<String>? = null,
    /** The language the user dictates in for this chat (the composer's chip); empty follows the run's, then the host's default. */
    val language: String = "",
    /** A paired host's name or id: the worker runs there, in a guest run this run leads; empty: on this host. */
    val host: String = "",
    /** The account the agent runs on (an added one); empty is the CLI's own login. */
    val account: String = "",
    /** The run's own mode and pace; empty follows the project's, then the host's. */
    val mode: String = "",
    val pace: String = "",
    /** The run of a waiting start taken back to be edited: a new lead or plain agent takes it up again. */
    val run: String = "",
)

/** The agent a draft started, and why its first message did not go (a plain agent starts first and is then prompted: a refusal is told, not undone). */
class DraftStart(val agent: dev.agentmesh.gen.agentmesh.v1.Agent?, val promptError: String? = null, /** The start the host keeps while there is no room, with no agent yet. */ val waiting: String = "")

/** A run's title from a first message: its first line, cut short. */
fun titleOf(text: String): String {
    val t = text.lineSequence().firstOrNull { it.isNotBlank() }?.trim().orEmpty()
    return if (t.length > 80) t.take(79).trimEnd() + "…" else t
}

/** A worker's name from a first message: the run title's slug, short, or "worker". */
fun draftSlug(text: String): String = slugOf(titleOf(text)).take(24).trim('-').ifEmpty { "worker" }

/** What a draft screen is called: what it will start. */
fun DraftSpec.label(): String = when (role) {
    DraftRole.Worker -> t("Add an agent")
    DraftRole.Lead -> if (newProject) t("New project") else if (group.isNotEmpty()) t("New lead on {group}", "group" to group) else t("New lead")
    DraftRole.Agent -> t("New plain agent")
}
