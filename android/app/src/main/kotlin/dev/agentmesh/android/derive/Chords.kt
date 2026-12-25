package dev.agentmesh.android.derive

import dev.agentmesh.android.lang.en
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tr

import android.view.KeyEvent

/**
 * Key chords of the `app.keys.*` and `app.chat_keys.*` settings, in the desktop's vocabulary (`keys.ts`): `Mod+Shift+P`.
 * On a phone `Mod` is Ctrl. The host checks every chord it stores (`ValidShortcut`).
 */
private val NAMED_KEYS = mapOf(
    KeyEvent.KEYCODE_ENTER to en("Enter"), KeyEvent.KEYCODE_NUMPAD_ENTER to en("Enter"), KeyEvent.KEYCODE_TAB to en("Tab"),
    KeyEvent.KEYCODE_SPACE to en("Space"), KeyEvent.KEYCODE_ESCAPE to en("Escape"), KeyEvent.KEYCODE_DEL to en("Backspace"),
    KeyEvent.KEYCODE_FORWARD_DEL to en("Delete"), KeyEvent.KEYCODE_INSERT to en("Insert"), KeyEvent.KEYCODE_MOVE_HOME to en("Home"),
    KeyEvent.KEYCODE_MOVE_END to en("End"), KeyEvent.KEYCODE_PAGE_UP to en("PageUp"), KeyEvent.KEYCODE_PAGE_DOWN to en("PageDown"),
    KeyEvent.KEYCODE_DPAD_UP to en("ArrowUp"), KeyEvent.KEYCODE_DPAD_DOWN to en("ArrowDown"), KeyEvent.KEYCODE_DPAD_LEFT to en("ArrowLeft"),
    KeyEvent.KEYCODE_DPAD_RIGHT to en("ArrowRight"), KeyEvent.KEYCODE_PLUS to en("Plus"), KeyEvent.KEYCODE_NUMPAD_ADD to en("Plus"),
    KeyEvent.KEYCODE_COMMA to ",", KeyEvent.KEYCODE_PERIOD to ".", KeyEvent.KEYCODE_SLASH to "/", KeyEvent.KEYCODE_SEMICOLON to ";",
    KeyEvent.KEYCODE_APOSTROPHE to "'", KeyEvent.KEYCODE_LEFT_BRACKET to "[", KeyEvent.KEYCODE_RIGHT_BRACKET to "]",
    KeyEvent.KEYCODE_BACKSLASH to "\\", KeyEvent.KEYCODE_MINUS to "-", KeyEvent.KEYCODE_EQUALS to "=", KeyEvent.KEYCODE_GRAVE to "`",
)

/** The keys a chat key may be alone (the daemon's `bareChatKeys`). */
// lang:ok: chord key names (the daemon's vocabulary)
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
    listOfNotNull(en("Mod").takeIf { ctrl }, en("Meta").takeIf { meta }, en("Alt").takeIf { alt }, en("Shift").takeIf { shift }, key).joinToString("+")

/** A chord's text as a person reads it. */
fun displayChord(text: String): String = text.split("+").joinToString("+") {
    when (it) {
        "Mod" /* lang:ok: a chord token */ -> t("Ctrl")
        "Plus" /* lang:ok: a chord token */ -> "+"
        else -> tr(it)
    }
}

/** Whether two chord texts are the same keys, however their modifiers are written. */
fun sameChord(a: String, b: String): Boolean {
    fun parts(t: String): Pair<Set<String>, String> {
        val p = t.split("+")
        return p.dropLast(1).map { if (it == "Mod" /* lang:ok: a chord token */) "Ctrl" /* lang:ok: a chord token */ else it }.toSet() to p.last().let { if (it.length == 1) it.uppercase() else it }
    }
    return a.isNotEmpty() && b.isNotEmpty() && parts(a) == parts(b)
}
