package dev.agentmesh.android.derive

import dev.agentmesh.android.lang.t

import dev.agentmesh.gen.agentmesh.v1.CliLogin
import dev.agentmesh.gen.agentmesh.v1.HelloResponse

/** The CLIs the host knows how to run, for the form's choices (it takes any adapter name the host has: a typed one is sent as it is). */
val CLI_KINDS = listOf("claude", "agy", "opencode", "copilot", "codex", "cursor")

/** The name a CLI is shown by ("Claude", "Antigravity"); an unknown kind as it is. The desktop's `cliName`. */
fun cliName(kind: String): String = when (kind) {
    "claude" -> "Claude" /* lang:ok: a CLI name */
    "agy" -> "Antigravity" /* lang:ok: a CLI name */
    "opencode" -> "OpenCode" /* lang:ok: a CLI name */
    "copilot" -> "Copilot" /* lang:ok: a CLI name */
    "codex" -> "Codex" /* lang:ok: a CLI name */
    "cursor" -> "Grok Build" /* lang:ok: a CLI name */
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

/** One CLI's detected state on a host: installed, and its login where the host can prove it cheaply (the desktop's `CliStateInfo`). */
data class CliStateInfo(
    val kind: String,
    val installed: Boolean,
    /** `out` only on proof (the CLI's own credential file is absent where it must be present); otherwise `in` or `unknown`. */
    val login: String,
)

/** Every CLI's state a daemon reports (`HelloResponse.cli_info`), or null from one that does not say (no `cli_info` capability). */
fun hostCliStates(daemon: HelloResponse?): List<CliStateInfo>? {
    if (daemon == null || "cli_info" !in daemon.capabilitiesList) return null
    return daemon.cliInfoList.map {
        CliStateInfo(
            it.kind,
            it.installed,
            when (it.login) {
                CliLogin.CLI_LOGIN_OUT -> "out"
                CliLogin.CLI_LOGIN_IN -> "in"
                else -> "unknown"
            },
        )
    }
}

/** Why a CLI cannot start an agent on this host, in words for a picker; null when it can. The desktop's `cliUnavailable`. */
fun cliUnavailable(state: CliStateInfo): String? = when {
    !state.installed -> t("not installed on this host")
    state.login == "out" -> t("logged out on this host")
    else -> null
}

/**
 * Every CLI a picker offers, with its detected state: all six known CLIs, then any other the host defines. A daemon with
 * `cli_info` says each one's state (a missing or logged-out CLI stays listed, greyed with its reason); an older daemon's
 * states come from [cliKinds], every one usable as far as it knows.
 */
fun cliChoices(settingKeys: Collection<String>, daemon: HelloResponse?): List<CliStateInfo> {
    fun rank(k: String) = CLI_KINDS.indexOf(k).let { if (it < 0) 99 else it }
    val byKind = LinkedHashMap<String, CliStateInfo>()
    val reported = hostCliStates(daemon)
    reported?.forEach { byKind[it.kind] = it }
    for (k in cliKinds(settingKeys, hostClis(daemon))) if (k !in byKind) byKind[k] = CliStateInfo(k, true, "unknown")
    // Only a daemon that reports each CLI's state can tell a missing one from one it merely has no tiers for:
    // an older daemon keeps today's list, every entry as usable as it knows.
    if (reported != null) for (k in CLI_KINDS) if (k !in byKind) byKind[k] = CliStateInfo(k, false, "unknown")
    return byKind.values.sortedWith(compareBy({ rank(it.kind) }, { it.kind }))
}

/**
 * The first CLI that can start an agent here (installed, not known logged out), or null when none can. One in [off]
 * (`agents.kinds_off`) is taken only when nothing else can.
 */
fun firstUsableCli(choices: List<CliStateInfo>, off: Collection<String> = emptyList()): String? {
    val usable = choices.filter { cliUnavailable(it) == null }
    return (usable.firstOrNull { it.kind !in off } ?: usable.firstOrNull())?.kind
}

/** The daemon's own limit on a branch and agent name (`daemon/internal/daemon/agents.go`). */
const val SLUG_MAX = 40

/** A branch and agent name from a run's title: lower case, runs of other characters as one dash. */
fun slugOf(title: String): String = title.lowercase().replace(Regex("[^a-z0-9]+"), "-").trim('-').take(SLUG_MAX)
