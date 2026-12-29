package dev.agentmesh.android.derive

import dev.agentmesh.android.lang.en

/**
 * The launch options an agent can carry (`mesh spawn --launch`): extra command-line arguments for its CLI. The toggles are
 * flags the daemon accepts (`settings/launchargs.go` refuses the ones it sets itself); anything else is typed as text. The
 * desktop has the same list (`launch-flags.ts`). `--chrome` is the user's browser on every CLI except copilot:
 * claude keeps its native flag, while agy, opencode, codex and cursor get the `browse` MCP server instead (the
 * daemon strips the flag before argv).
 */
data class LaunchFlag(val flag: String, val label: String)

val LAUNCH_FLAGS: Map<String, List<LaunchFlag>> = mapOf(
    "claude" to listOf(LaunchFlag("--chrome", en("Your Chrome (Claude in Chrome)"))),
    "agy" to listOf(
        LaunchFlag("--chrome", en("Your browser (browse)")),
        LaunchFlag("--sandbox", en("Run in Antigravity’s sandbox")),
    ),
    "opencode" to listOf(
        LaunchFlag("--chrome", en("Your browser (browse)")),
        LaunchFlag("--print-logs", en("Print logs to stderr")),
    ),
    "copilot" to emptyList(),
    "codex" to listOf(LaunchFlag("--chrome", en("Your browser (browse)"))),
    "cursor" to listOf(LaunchFlag("--chrome", en("Your browser (browse)"))),
)

/** Splits typed text into arguments like a shell does for quotes: `--add-dir "/a b"` is two arguments. Null for an unclosed quote. */
fun splitArgs(text: String): List<String>? {
    val out = ArrayList<String>()
    val cur = StringBuilder()
    var open = false
    var quote = '\u0000'
    var i = 0
    while (i < text.length) {
        val c = text[i]
        if (quote != '\u0000') {
            if (c == quote) quote = '\u0000'
            else if (c == '\\' && quote == '"' && i + 1 < text.length) cur.append(text[++i])
            else cur.append(c)
        } else if (c == '"' || c == '\'') {
            quote = c
            open = true
        } else if (c.isWhitespace()) {
            if (open || cur.isNotEmpty()) out.add(cur.toString())
            cur.clear()
            open = false
        } else {
            cur.append(c)
            open = true
        }
        i++
    }
    if (quote != '\u0000') return null
    if (open || cur.isNotEmpty()) out.add(cur.toString())
    return out
}

/** The arguments as text a person can edit: an argument with a space or a quote is quoted. */
fun joinArgs(args: List<String>): String =
    args.joinToString(" ") { a -> if (a.isEmpty() || a.any { it.isWhitespace() || it == '"' || it == '\'' || it == '\\' }) "\"" + a.replace(Regex("([\"\\\\])"), "\\\\$1") + "\"" else a }

/** `launch.projects`: a project's folder, then a CLI's, then its arguments, read from the setting's JSON value. */
fun projectLaunch(value: kotlinx.serialization.json.JsonElement?, repo: String, kind: String): List<String>? {
    val list = ((value as? kotlinx.serialization.json.JsonObject)?.get(repo) as? kotlinx.serialization.json.JsonObject)?.get(kind) as? kotlinx.serialization.json.JsonArray ?: return null
    return list.mapNotNull { (it as? kotlinx.serialization.json.JsonPrimitive)?.takeIf { p -> p.isString }?.content }
}

/** `launch.projects` with one project's list for a CLI set (an empty list is stored: it means none, not the host's). */
fun withProjectLaunch(value: kotlinx.serialization.json.JsonElement?, repo: String, kind: String, args: List<String>): kotlinx.serialization.json.JsonObject {
    val all = LinkedHashMap<String, kotlinx.serialization.json.JsonElement>((value as? kotlinx.serialization.json.JsonObject).orEmpty())
    val mine = LinkedHashMap<String, kotlinx.serialization.json.JsonElement>(((all[repo]) as? kotlinx.serialization.json.JsonObject).orEmpty())
    mine[kind] = kotlinx.serialization.json.JsonArray(args.map { kotlinx.serialization.json.JsonPrimitive(it) })
    all[repo] = kotlinx.serialization.json.JsonObject(mine)
    return kotlinx.serialization.json.JsonObject(all)
}
