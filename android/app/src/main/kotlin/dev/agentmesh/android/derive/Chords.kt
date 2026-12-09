package dev.agentmesh.android.derive

import android.view.KeyEvent

/**
 * Key chords of the `app.keys.*` and `app.chat_keys.*` settings, in the desktop's vocabulary (`keys.ts`): `Mod+Shift+P`.
 * On a phone `Mod` is Ctrl. The host checks every chord it stores (`ValidShortcut`).
 */
private val NAMED_KEYS = mapOf(
    KeyEvent.KEYCODE_ENTER to "Enter", KeyEvent.KEYCODE_NUMPAD_ENTER to "Enter", KeyEvent.KEYCODE_TAB to "Tab",
    KeyEvent.KEYCODE_SPACE to "Space", KeyEvent.KEYCODE_ESCAPE to "Escape", KeyEvent.KEYCODE_DEL to "Backspace",
    KeyEvent.KEYCODE_FORWARD_DEL to "Delete", KeyEvent.KEYCODE_INSERT to "Insert", KeyEvent.KEYCODE_MOVE_HOME to "Home",
    KeyEvent.KEYCODE_MOVE_END to "End", KeyEvent.KEYCODE_PAGE_UP to "PageUp", KeyEvent.KEYCODE_PAGE_DOWN to "PageDown",
    KeyEvent.KEYCODE_DPAD_UP to "ArrowUp", KeyEvent.KEYCODE_DPAD_DOWN to "ArrowDown", KeyEvent.KEYCODE_DPAD_LEFT to "ArrowLeft",
    KeyEvent.KEYCODE_DPAD_RIGHT to "ArrowRight", KeyEvent.KEYCODE_PLUS to "Plus", KeyEvent.KEYCODE_NUMPAD_ADD to "Plus",
    KeyEvent.KEYCODE_COMMA to ",", KeyEvent.KEYCODE_PERIOD to ".", KeyEvent.KEYCODE_SLASH to "/", KeyEvent.KEYCODE_SEMICOLON to ";",
    KeyEvent.KEYCODE_APOSTROPHE to "'", KeyEvent.KEYCODE_LEFT_BRACKET to "[", KeyEvent.KEYCODE_RIGHT_BRACKET to "]",
    KeyEvent.KEYCODE_BACKSLASH to "\\", KeyEvent.KEYCODE_MINUS to "-", KeyEvent.KEYCODE_EQUALS to "=", KeyEvent.KEYCODE_GRAVE to "`",
)

/** The keys a chat key may be alone (the daemon's `bareChatKeys`). */
val BARE_CHAT_KEYS = listOf("Escape", "ArrowUp", "ArrowDown", "PageUp", "PageDown")

/** A key code's name in a chord, or null for a modifier and for a key no chord names. */
fun chordKey(code: Int): String? = when (code) {
    in KeyEvent.KEYCODE_A..KeyEvent.KEYCODE_Z -> ('A' + (code - KeyEvent.KEYCODE_A)).toString()
    in KeyEvent.KEYCODE_0..KeyEvent.KEYCODE_9 -> (code - KeyEvent.KEYCODE_0).toString()
    in KeyEvent.KEYCODE_NUMPAD_0..KeyEvent.KEYCODE_NUMPAD_9 -> (code - KeyEvent.KEYCODE_NUMPAD_0).toString()
    in KeyEvent.KEYCODE_F1..KeyEvent.KEYCODE_F12 -> "F${code - KeyEvent.KEYCODE_F1 + 1}"
    else -> NAMED_KEYS[code]
}

fun chordText(key: String, ctrl: Boolean, alt: Boolean, shift: Boolean, meta: Boolean): String =
    listOfNotNull("Mod".takeIf { ctrl }, "Meta".takeIf { meta }, "Alt".takeIf { alt }, "Shift".takeIf { shift }, key).joinToString("+")

/** A chord's text as a person reads it. */
fun displayChord(text: String): String = text.split("+").joinToString("+") { if (it == "Mod") "Ctrl" else if (it == "Plus") "+" else it }

/** Whether two chord texts are the same keys, however their modifiers are written. */
fun sameChord(a: String, b: String): Boolean {
    fun parts(t: String): Pair<Set<String>, String> {
        val p = t.split("+")
        return p.dropLast(1).map { if (it == "Mod") "Ctrl" else it }.toSet() to p.last().let { if (it.length == 1) it.uppercase() else it }
    }
    return a.isNotEmpty() && b.isNotEmpty() && parts(a) == parts(b)
}
