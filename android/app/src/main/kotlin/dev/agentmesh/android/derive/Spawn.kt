package dev.agentmesh.android.derive

import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentRole
import dev.agentmesh.gen.agentmesh.v1.HelloResponse

/** The CLIs the host knows how to run, for the form's choices (it takes any adapter name the host has: a typed one is sent as it is). */
val CLI_KINDS = listOf("claude", "agy", "opencode", "copilot")

/** The name a CLI is shown by ("Claude", "agy"); an unknown kind as it is. The desktop's `cliName`. */
fun cliName(kind: String): String = when (kind) {
    "claude" -> "Claude"
    "opencode" -> "OpenCode"
    "copilot" -> "Copilot"
    else -> kind
}

/** The CLIs a host says it can launch (`HelloResponse.clis`), or null from a daemon that does not say (no `clis` capability). */
fun hostClis(daemon: HelloResponse?): List<String>? =
    if (daemon != null && "clis" in daemon.capabilitiesList) daemon.clisList else null

/**
 * The CLIs a host can launch an agent on, in the usual order: those it says are installed (an empty list too: none), else,
 * from a daemon that does not say, those its settings give tiers, or Claude and agy while no settings are loaded.
 */
fun cliKinds(settingKeys: Collection<String>, installed: List<String>?): List<String> {
    fun rank(k: String) = CLI_KINDS.indexOf(k).let { if (it < 0) 99 else it }
    fun sorted(kinds: Collection<String>) = kinds.sortedWith(compareBy(::rank).thenBy { it })
    if (installed != null) return sorted(installed)
    val found = LinkedHashSet<String>()
    for (key in settingKeys) {
        val m = Regex("^tiers\\.([^.]+)\\.[^.]+\\.").find(key) ?: continue
        found.add(m.groupValues[1])
    }
    return if (found.isEmpty()) listOf("claude", "agy") else sorted(found)
}

/** What the new-run and add-agent forms hold: SpawnAgent's fields as the desktop's form fills them (`spawn-dialogs.tsx`). */
data class SpawnForm(
    val repo: String = "",
    val slug: String = "",
    val role: AgentRole = AgentRole.AGENT_ROLE_ROOT,
    val kind: String = "claude",
    /** Empty for a lead that takes the CLI's default; a worker always has a tier or a model. */
    val tier: String = "",
    val model: String = "",
    val task: String = "",
)

/** The daemon's own limit on a branch and agent name (`daemon/internal/daemon/agents.go`). */
const val SLUG_MAX = 40

private val SLUG = Regex("^[a-z0-9][a-z0-9-]*$")

/** The first agent of a run is its lead, every later one a worker. */
fun defaultRole(hasLead: Boolean): AgentRole = if (hasLead) AgentRole.AGENT_ROLE_WORKER else AgentRole.AGENT_ROLE_ROOT

/**
 * The tier a form starts on: none for a lead (the user's own session may take the CLI's default), else `mid` when the host
 * has one, else its first (the host has no default model, so a worker always runs on a tier or a named model).
 */
fun defaultTier(role: AgentRole, tiers: List<String>): String =
    if (role == AgentRole.AGENT_ROLE_ROOT) "" else if ("mid" in tiers) "mid" else tiers.firstOrNull().orEmpty()

/** A branch and agent name from a run's title: lower case, runs of other characters as one dash. */
fun slugOf(title: String): String = title.lowercase().replace(Regex("[^a-z0-9]+"), "-").trim('-').take(SLUG_MAX)

/** Why the form can't be sent yet, or null when it can. */
fun spawnProblem(f: SpawnForm): String? = when {
    f.repo.isBlank() -> "Name the repository (a path on the host, or a folder of its repos directory)."
    f.slug.isBlank() -> "Give it a short name: it names the branch and the agent."
    f.slug.length > SLUG_MAX -> "The name is at most $SLUG_MAX characters."
    !SLUG.matches(f.slug) -> "The name is lower-case letters, digits and dashes, starting with a letter or a digit."
    f.kind.isBlank() -> "Name the CLI."
    f.role != AgentRole.AGENT_ROLE_ROOT && f.tier.isBlank() && f.model.isBlank() -> "A worker runs on a tier or a model: choose one."
    else -> null
}

/** The repos agents of this host have worked in, most recently listed first, once each: suggestions beside the host's project list. */
fun knownRepos(agents: Collection<Agent>): List<String> = agents.map { it.repo }.filter { it.isNotEmpty() }.distinct()
