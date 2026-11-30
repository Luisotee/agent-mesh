package dev.agentmesh.android.chat

import dev.agentmesh.gen.agentmesh.v1.AgentCommand
import dev.agentmesh.gen.agentmesh.v1.CommandDialog

/**
 * The composer's `/` completion, pure: when the popup opens, how it filters, what completing writes and what typing a
 * command does (a dialog the chat can't show, a command that ends the CLI). The commands are the host's
 * (`ListAgentCommands`): the app keeps no list of its own. The desktop's `composer-commands.ts`, with its rules.
 */

/** The text of the command being typed (what follows the `/`, up to the caret), or null when the box is not on one: a `/` at the very start and no space before the caret. */
fun slashQuery(value: String, caret: Int): String? {
    if (!value.startsWith("/") || caret < 1) return null
    val typed = value.substring(1, minOf(caret, value.length))
    return if (typed.any { it.isWhitespace() }) null else typed
}

private fun norm(s: String) = s.lowercase()

/** How well a command matches what was typed: 0 its name, 1 a name's start, 2 an alias's start, 3 a plugin command's own name's start, 4 inside its name, 5 inside its description; -1 not at all. */
private fun rank(c: AgentCommand, q: String): Int {
    if (q.isEmpty()) return 1
    val name = norm(c.name)
    if (name == q) return 0
    if (name.startsWith(q)) return 1
    if (c.aliasesList.any { norm(it).startsWith(q) }) return 2
    val own = name.substringAfter(':')
    if (own != name && own.startsWith(q)) return 3
    if (name.contains(q)) return 4
    // A word of the description only from four letters on: "con" would find every description with "conversation" in it.
    if (q.length >= 4 && norm(c.description).contains(q)) return 5
    return -1
}

/** The commands that match what was typed, the best match first and alphabetical within a kind of match. */
fun filterCommands(commands: List<AgentCommand>, typed: String): List<AgentCommand> {
    val q = norm(typed)
    return commands.map { it to rank(it, q) }.filter { it.second >= 0 }
        .sortedWith(compareBy({ it.second }, { it.first.name })).map { it.first }
}

/** The box with the command's name written in place of the one being typed (the arguments after it stay), and where the caret goes. */
fun complete(value: String, c: AgentCommand): Pair<String, Int> {
    val rest = value.replace(Regex("^/\\S*"), "")
    val gap = if (rest.isNotEmpty() && rest[0].isWhitespace()) "" else " "
    val head = "/${c.name}$gap"
    // After the name and the one space that follows it (a newline after the name stays where it is: the caret is at the name's end).
    return (head + rest) to (head.length + if (rest.startsWith(" ")) 1 else 0)
}

/** What the box holds when it is a command: the one it names (by name or alias) and what follows it, or null for any other text. */
class Invoked(val command: AgentCommand, val args: String)

fun invoked(text: String, commands: List<AgentCommand>): Invoked? {
    val m = Regex("^/(\\S+)(?:\\s+([\\s\\S]*))?$").find(text.trim()) ?: return null
    val name = norm(m.groupValues[1])
    val command = commands.firstOrNull { norm(it.name) == name } ?: commands.firstOrNull { c -> c.aliasesList.any { norm(it) == name } } ?: return null
    return Invoked(command, m.groupValues[2].trim())
}

/** Whether typing this opens a dialog or picker in the agent's terminal, which the chat can't show. */
fun opensDialog(c: AgentCommand, args: String): Boolean =
    c.dialog == CommandDialog.COMMAND_DIALOG_ALWAYS || (c.dialog == CommandDialog.COMMAND_DIALOG_BARE && args.isEmpty())

/** A command that ends the CLI's process or signs it out, including the ones a CLI has but its list may not name. */
fun endsSession(text: String, commands: List<AgentCommand>): Boolean {
    val cmd = invoked(text, commands)
    if (cmd != null) return cmd.command.danger
    return Regex("^/(exit|quit|q|logout)(\\s|$)", RegexOption.IGNORE_CASE).containsMatchIn(text.trim())
}

/** How the popup reads a key: move the highlight, take it, close, or let the box have the key. */
sealed interface PopupKey {
    data class Move(val to: Int) : PopupKey
    data object Complete : PopupKey
    data object Close : PopupKey
    data object None : PopupKey
}

/**
 * Up and Down move through the list (and wrap); Tab takes the highlighted command; Enter takes it too, unless the box
 * already holds exactly its name, when Enter sends as it would anywhere; Esc closes the popup. Shift, Ctrl and Alt keys
 * are the box's.
 */
fun popupKey(key: String, shift: Boolean, mod: Boolean, alt: Boolean, active: Int, count: Int, exact: Boolean): PopupKey {
    if (count == 0 || mod || alt) return PopupKey.None
    return when {
        key == "ArrowDown" -> PopupKey.Move((active + 1) % count)
        key == "ArrowUp" -> PopupKey.Move((active - 1 + count) % count)
        shift -> PopupKey.None
        key == "Tab" -> PopupKey.Complete
        key == "Enter" -> if (exact) PopupKey.None else PopupKey.Complete
        key == "Escape" -> PopupKey.Close
        else -> PopupKey.None
    }
}
