package dev.agentmesh.android

import dev.agentmesh.android.chat.PopupKey
import dev.agentmesh.android.chat.complete
import dev.agentmesh.android.chat.endsSession
import dev.agentmesh.android.chat.filterCommands
import dev.agentmesh.android.chat.invoked
import dev.agentmesh.android.chat.opensDialog
import dev.agentmesh.android.chat.popupKey
import dev.agentmesh.android.chat.slashQuery
import dev.agentmesh.gen.agentmesh.v1.AgentCommand
import dev.agentmesh.gen.agentmesh.v1.CommandDialog
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/** The composer's `/` completion: the desktop's `composer-commands.test.ts` cases, on the same rules. */
class ComposerCommandsTest {
    private fun cmd(name: String, aliases: List<String> = emptyList(), description: String = "", dialog: CommandDialog = CommandDialog.COMMAND_DIALOG_UNSPECIFIED, danger: Boolean = false, hint: String = "") =
        AgentCommand.newBuilder().setName(name).addAllAliases(aliases).setDescription(description).setDialog(dialog).setDanger(danger).setArgumentHint(hint).build()

    private val commands = listOf(
        cmd("compact", description = "Free up context by summarizing", hint = "<focus>"),
        cmd("config", aliases = listOf("settings"), description = "Open settings", dialog = CommandDialog.COMMAND_DIALOG_BARE),
        cmd("context", description = "Show what fills the context"),
        cmd("resume", dialog = CommandDialog.COMMAND_DIALOG_ALWAYS),
        cmd("exit", aliases = listOf("quit"), danger = true),
        cmd("agent-mesh:delegate", description = "hands work to agents"),
    )

    @Test fun `the popup opens on a slash at the very start, up to the caret`() {
        assertEquals("", slashQuery("/", 1))
        assertEquals("com", slashQuery("/com", 4))
        assertEquals("com", slashQuery("/compact", 4))
        assertNull(slashQuery("", 0))
        assertNull(slashQuery("fix /compact", 12))
        assertNull(slashQuery(" /compact", 9))
        assertNull(slashQuery("/compact now", 12))
        assertNull(slashQuery("/compact\nmore", 13))
        assertNull(slashQuery("/compact", 0))
    }

    @Test fun `a name comes before an alias before a plugin command before a substring before a description`() {
        fun names(typed: String) = filterCommands(commands, typed).map { it.name }
        assertEquals(listOf("agent-mesh:delegate", "compact", "config", "context", "exit", "resume"), names(""))
        assertEquals(listOf("compact", "config", "context"), names("co"))
        assertEquals(listOf("config"), names("set"))
        assertEquals(listOf("agent-mesh:delegate"), names("deleg"))
        assertEquals(listOf("resume"), names("sume"))
        assertEquals(listOf("compact"), names("summar"))
        assertEquals(listOf("compact"), names("COMP"))
        assertEquals(emptyList<String>(), names("zzz"))
        assertEquals(listOf("comp", "computer"), filterCommands(listOf(cmd("computer"), cmd("comp")), "comp").map { it.name })
    }

    @Test fun `completing writes the name and a space, keeping what follows`() {
        assertEquals("/compact " to 9, complete("/com", commands[0]))
        assertEquals("/compact keep the plan" to 9, complete("/com keep the plan", commands[0]))
        assertEquals("/exit " to 6, complete("/", commands[4]))
        assertEquals("/compact\nnotes" to 8, complete("/comp\nnotes", commands[0]))
    }

    @Test fun `a command is known by name or alias with its arguments and a path or an unknown word is plain text`() {
        assertEquals("compact" to "keep the plan", invoked("/compact keep the plan", commands)?.let { it.command.name to it.args })
        assertEquals("exit" to "", invoked("/quit", commands)?.let { it.command.name to it.args })
        assertEquals("resume", invoked("  /RESUME  ", commands)?.command?.name)
        assertNull(invoked("/etc/hosts is wrong", commands))
        assertNull(invoked("/nope", commands))
        assertNull(invoked("please /compact", commands))
        assertNull(invoked("/", commands))
    }

    @Test fun `a dialog is always opened by some commands and only bare by a picker that takes an argument`() {
        assertTrue(opensDialog(cmd("resume", dialog = CommandDialog.COMMAND_DIALOG_ALWAYS), "abc"))
        assertTrue(opensDialog(cmd("model", dialog = CommandDialog.COMMAND_DIALOG_BARE), ""))
        assertFalse(opensDialog(cmd("model", dialog = CommandDialog.COMMAND_DIALOG_BARE), "opus"))
        assertFalse(opensDialog(cmd("compact"), ""))
    }

    @Test fun `ending the session asks first, listed or not`() {
        assertTrue(endsSession("/exit", commands))
        assertTrue(endsSession("/quit", commands))
        assertTrue(endsSession("/logout", listOf()))
        assertTrue(endsSession("  /EXIT now", listOf()))
        assertFalse(endsSession("/compact", commands))
        assertFalse(endsSession("/etc/hosts", commands))
    }

    @Test fun `keys move, take the highlighted command, close, or stay the box's`() {
        assertEquals(PopupKey.Move(0), popupKey("ArrowDown", false, false, false, 2, 3, false))
        assertEquals(PopupKey.Move(2), popupKey("ArrowUp", false, false, false, 0, 3, false))
        assertEquals(PopupKey.Complete, popupKey("Tab", false, false, false, 1, 3, false))
        assertEquals(PopupKey.Complete, popupKey("Enter", false, false, false, 1, 3, false))
        assertEquals(PopupKey.None, popupKey("Enter", false, false, false, 1, 3, true))
        assertEquals(PopupKey.Close, popupKey("Escape", false, false, false, 1, 3, false))
        assertEquals(PopupKey.None, popupKey("Enter", true, false, false, 0, 3, false))
        assertEquals(PopupKey.None, popupKey("Tab", false, true, false, 0, 3, false))
        assertEquals(PopupKey.None, popupKey("Enter", false, false, false, 0, 0, false))
    }

    @Test fun `an attachment line before a command does not hide that it ends the CLI`() {
        // What the composer does: the command is read from the text after the attachment lines.
        val body = "[file: /home/u/att/notes.txt]\n/exit"
        assertTrue(endsSession(dev.agentmesh.android.chat.splitRefs(body).second, emptyList()))
        assertEquals("compact", invoked(dev.agentmesh.android.chat.splitRefs("[image: /a/b.png]\n/compact go").second, commands)?.command?.name)
    }
}
