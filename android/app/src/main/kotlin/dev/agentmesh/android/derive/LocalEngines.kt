package dev.agentmesh.android.derive

import dev.agentmesh.android.lang.t

import dev.agentmesh.gen.agentmesh.v1.HelloResponse
import dev.agentmesh.gen.agentmesh.v1.LocalEngine
import dev.agentmesh.gen.agentmesh.v1.LocalEngineState

/**
 * The host's local engines (`HelloResponse.local_engines`): model servers on the host (Basalt, llama-server, Ollama,
 * LM Studio) whose models are `local/<served id>` and run on OpenCode, Claude Code or Codex. The model changer lists their
 * models as the host reports them (`ListModelChoices`); the settings screen turns an engine off or on (`local.off`) and adds a found one. The desktop's
 * `local-engines.ts`, case for case.
 */

/** The engines a daemon reports, or null from one that does not say (no `local_engines` capability). */
fun hostLocalEngines(daemon: HelloResponse?): List<LocalEngine>? =
    if (daemon != null && "local_engines" in daemon.capabilitiesList) daemon.localEnginesList else null

/** An engine's state in a few words, for a hint or a row. */
fun engineStateLabel(e: LocalEngine): String = when (e.state) {
    LocalEngineState.LOCAL_ENGINE_STATE_UP -> t("running")
    LocalEngineState.LOCAL_ENGINE_STATE_STARTING -> t("starting")
    LocalEngineState.LOCAL_ENGINE_STATE_ASLEEP -> t("asleep: starts when used (about a minute)")
    LocalEngineState.LOCAL_ENGINE_STATE_STOPPED -> t("turned off on this host")
    LocalEngineState.LOCAL_ENGINE_STATE_FOUND -> t("found, not added")
    LocalEngineState.LOCAL_ENGINE_STATE_DOWN -> t("not running on this host")
    else -> t("unknown")
}

/** A context window in words ("262k"). */
fun contextWords(n: Long): String = if (n >= 1000) "${n / 1000}k" else n.toString()
