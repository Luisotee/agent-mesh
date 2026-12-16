package dev.agentmesh.android.derive

import dev.agentmesh.gen.agentmesh.v1.HelloResponse
import dev.agentmesh.gen.agentmesh.v1.LocalEngine
import dev.agentmesh.gen.agentmesh.v1.LocalEngineState

/**
 * The host's local engines (`HelloResponse.local_engines`): model servers on the host (Basalt, llama-server, Ollama,
 * LM Studio) whose models are `local/<served id>` and run on OpenCode, Claude Code or Codex. The pickers list them as one
 * "Local" group; the settings screen turns an engine off or on (`local.off`) and adds a found one. The desktop's
 * `local-engines.ts`, case for case.
 */

/** The CLIs that can run a local model, in the order the daemon prefers them. */
val LOCAL_KINDS = listOf("opencode", "claude", "codex")

/** A model id of a local engine (`local/<served id>`). */
fun isLocalModel(model: String): Boolean = model.startsWith("local/")

/** The engines a daemon reports, or null from one that does not say (no `local_engines` capability). */
fun hostLocalEngines(daemon: HelloResponse?): List<LocalEngine>? =
    if (daemon != null && "local_engines" in daemon.capabilitiesList) daemon.localEnginesList else null

/** An engine's state in a few words, for a hint or a row. */
fun engineStateLabel(e: LocalEngine): String = when (e.state) {
    LocalEngineState.LOCAL_ENGINE_STATE_UP -> "running"
    LocalEngineState.LOCAL_ENGINE_STATE_STARTING -> "starting"
    LocalEngineState.LOCAL_ENGINE_STATE_ASLEEP -> "asleep: starts when used (about a minute)"
    LocalEngineState.LOCAL_ENGINE_STATE_STOPPED -> "turned off on this host"
    LocalEngineState.LOCAL_ENGINE_STATE_FOUND -> "found, not added"
    LocalEngineState.LOCAL_ENGINE_STATE_DOWN -> "not running on this host"
    else -> "unknown"
}

/** What a picker's Local group offers: its models, why it can't be picked now (greyed), a hint (asleep, starting), and the CLI a pick goes to. */
data class LocalChoice(val models: List<String>, val why: String? = null, val hint: String = "", val kind: String = "")

/**
 * The Local group of a picker, from the engines a host reports: every model a configured engine serves (a found engine is
 * not routed until it is added). Usable when one of its engines runs, starts or sleeps (a pick starts it); greyed with the
 * reason when every one is turned off or down. Null when the host has no configured engine.
 */
fun localChoice(engines: List<LocalEngine>?): LocalChoice? {
    val added = engines.orEmpty().filter { it.state != LocalEngineState.LOCAL_ENGINE_STATE_FOUND }
    val models = added.flatMap { e -> e.modelsList.map { "local/${it.id}" } }.distinct().sorted()
    if (models.isEmpty()) return null
    fun has(s: LocalEngineState) = added.any { it.state == s }
    return when {
        has(LocalEngineState.LOCAL_ENGINE_STATE_UP) -> LocalChoice(models)
        has(LocalEngineState.LOCAL_ENGINE_STATE_STARTING) -> LocalChoice(models, hint = "starting")
        has(LocalEngineState.LOCAL_ENGINE_STATE_ASLEEP) -> LocalChoice(models, hint = "starts when used (about a minute)")
        has(LocalEngineState.LOCAL_ENGINE_STATE_DOWN) -> LocalChoice(models, why = "not running on this host")
        else -> LocalChoice(models, why = "turned off on this host")
    }
}

/**
 * A picker's Local group for a pick on [kind] among the CLIs it offers ([kinds]): its models go to that CLI when it can run
 * local models and start here, else to the first offered one that can (OpenCode first). Greyed when none of them can;
 * null when the host has no configured engine.
 */
fun localEntry(choice: LocalChoice?, kind: String, kinds: List<String>, unavailable: Map<String, String> = emptyMap()): LocalChoice? {
    if (choice == null) return null
    fun ok(k: String) = k in LOCAL_KINDS && k in kinds && unavailable[k] == null
    val to = if (ok(kind)) kind else LOCAL_KINDS.firstOrNull(::ok)
    return if (to != null) choice.copy(kind = to) else choice.copy(kind = kind, why = choice.why ?: "runs on OpenCode, Claude Code or Codex")
}

/** A context window in words ("262k"). */
fun contextWords(n: Long): String = if (n >= 1000) "${n / 1000}k" else n.toString()
