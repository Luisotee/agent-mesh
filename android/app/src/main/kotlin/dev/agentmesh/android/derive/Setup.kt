package dev.agentmesh.android.derive

import com.google.protobuf.Value
import dev.agentmesh.android.net.toJson
import dev.agentmesh.gen.agentmesh.v1.CliInfo
import dev.agentmesh.gen.agentmesh.v1.CliLogin
import dev.agentmesh.gen.agentmesh.v1.HelloResponse
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull

/** What a computer still lacks before an agent can run on it (the browser's `setup.ts`). */

const val GIT = "git"

enum class SetupStepName { Install, Login }

/** The name a CLI (or git) is installed under. */
fun productName(kind: String): String = when (kind) {
    GIT -> "Git" // lang:ok: product names
    "claude" -> "Claude Code" // lang:ok
    "agy" -> "Antigravity" // lang:ok
    "opencode" -> "OpenCode" // lang:ok
    "copilot" -> "GitHub Copilot" // lang:ok
    "codex" -> "Codex" // lang:ok
    "cursor" -> "Grok Build" // lang:ok
    else -> kind
}

/** The host's own word on what it has, the CLIs it turned off left out. */
data class Setup(val clis: List<CliInfo>, val gitMissing: Boolean, val gitCommand: String, val gitNote: String, private val anyCanRun: Boolean) {
    val needed: Boolean get() = gitMissing || clis.none { it.canRun }

    /** Nothing can start here. A turned-off CLI still can (it is the default when no other is), so it blocks nothing. */
    val blocked: Boolean get() = gitMissing || !anyCanRun
}

private val CliInfo.canRun: Boolean get() = installed && login != CliLogin.CLI_LOGIN_OUT

/** Null from a daemon that opens no setup terminal, which leaves the screens as they were. */
fun setupOf(daemon: HelloResponse?, off: Collection<String>): Setup? {
    if (daemon == null || "setup_terminal" !in daemon.capabilitiesList) return null
    val clis = daemon.cliInfoList.filter { it.kind !in off }.sortedBy { c -> CLI_KINDS.indexOf(c.kind).let { if (it < 0) CLI_KINDS.size else it } }
    return Setup(clis, daemon.gitMissing, daemon.gitInstallCommand, daemon.gitInstallNote, daemon.cliInfoList.any { it.canRun })
}

/** The CLIs a host turned off (`agents.kinds_off`), from the setting's value. */
fun kindsOff(value: Value?): List<String> = (value?.toJson() as? JsonArray)?.mapNotNull { (it as? JsonPrimitive)?.contentOrNull }.orEmpty()
