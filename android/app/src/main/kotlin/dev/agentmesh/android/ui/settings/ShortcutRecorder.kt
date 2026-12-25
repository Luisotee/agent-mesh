package dev.agentmesh.android.ui.settings

import android.content.res.Configuration
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.focusable
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.focus.onFocusChanged
import androidx.compose.ui.input.key.KeyEventType
import androidx.compose.ui.input.key.isAltPressed
import androidx.compose.ui.input.key.isCtrlPressed
import androidx.compose.ui.input.key.isMetaPressed
import androidx.compose.ui.input.key.isShiftPressed
import androidx.compose.ui.input.key.nativeKeyCode
import androidx.compose.ui.input.key.key
import androidx.compose.ui.input.key.onPreviewKeyEvent
import androidx.compose.ui.input.key.type
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.derive.BARE_CHAT_KEYS
import dev.agentmesh.android.derive.chordKey
import dev.agentmesh.android.derive.chordText
import dev.agentmesh.android.derive.displayChord
import dev.agentmesh.android.lang.t

/** Whether a hardware keyboard is there to press keys on (a tablet's, a Chromebook's, DeX): the soft one records nothing. */
@Composable
fun hasKeyboard(): Boolean = LocalConfiguration.current.let { it.keyboard == Configuration.KEYBOARD_QWERTY && it.hardKeyboardHidden != Configuration.HARDKEYBOARDHIDDEN_YES }

/**
 * A shortcut's value, set by pressing its keys while the box has the focus. As on the desktop: Escape cancels and
 * Backspace unbinds, except for a [bare] one (a key of the chat's composer), which records those keys too and unbinds
 * with the button. [taken] names what else already has a chord: two commands on one chord would leave one dead.
 */
@Composable
fun ShortcutRecorder(value: String, bare: Boolean, taken: (String) -> String?, onValue: (String) -> Unit, onCancel: () -> Unit) {
    var focused by remember { mutableStateOf(false) }
    var clash by remember { mutableStateOf("") }
    val focus = remember { FocusRequester() }
    LaunchedEffect(Unit) { focus.requestFocus() }
    val colors = MaterialTheme.colorScheme
    val shape = RoundedCornerShape(12.dp)
    Column(Modifier.padding(top = 12.dp)) {
        Box(
            Modifier.fillMaxWidth().border(BorderStroke(if (focused) 2.dp else 1.dp, if (focused) colors.primary else colors.outlineVariant), shape)
                .focusRequester(focus).onFocusChanged { focused = it.isFocused }
                .onPreviewKeyEvent { e ->
                    // A key no chord names (Back, a volume key, a modifier on its own) is left to do what it does.
                    val named = chordKey(e.key.nativeKeyCode) ?: return@onPreviewKeyEvent false
                    // A key that types "+" (Shift+= on a US layout) is "Plus", as the desktop writes it.
                    val typed = e.nativeKeyEvent.getUnicodeChar(if (e.isShiftPressed) android.view.KeyEvent.META_SHIFT_ON else 0)
                    val key = if (typed == '+'.code) "Plus" else named // lang:ok a key name
                    if (e.type != KeyEventType.KeyDown) return@onPreviewKeyEvent true
                    val plain = !e.isCtrlPressed && !e.isAltPressed && !e.isShiftPressed && !e.isMetaPressed
                    val chord = chordText(key, e.isCtrlPressed, e.isAltPressed, e.isShiftPressed, e.isMetaPressed)
                    val functionKey = Regex("F\\d+").matches(key)
                    val other = taken(chord)
                    clash = ""
                    when {
                        !bare && plain && key == "Escape" -> onCancel()
                        !bare && plain && key == "Backspace" -> onValue("")
                        // A key alone, or with Shift, would fire while typing: say so here, not by the host's refusal.
                        !(e.isCtrlPressed || e.isAltPressed || e.isMetaPressed || functionKey || (bare && plain && key in BARE_CHAT_KEYS)) ->
                            clash = t("{chord} would fire while typing: add Ctrl or Alt.", "chord" to displayChord(chord))
                        other != null -> clash = t("{chord} already does \"{command}\": choose another, or unbind that one first.", "chord" to displayChord(chord), "command" to other)
                        else -> onValue(chord)
                    }
                    true
                }
                .focusable().clickable { focus.requestFocus() }.testTag("shortcut-recorder"),
        ) {
            Text(if (value.isEmpty()) t("Not bound") else displayChord(value), Modifier.padding(16.dp), style = MaterialTheme.typography.titleMedium)
        }
        Text(
            if (bare) t("Press the key, then Save.") else t("Press the keys, then Save. Esc cancels, Backspace unbinds."),
            Modifier.padding(top = 4.dp), style = MaterialTheme.typography.bodySmall, color = colors.onSurfaceVariant,
        )
        if (bare && value.isNotEmpty()) TextButton(onClick = { onValue("") }) { Text(t("Unbind")) }
        if (clash.isNotEmpty()) Text(clash, style = MaterialTheme.typography.bodySmall, color = colors.error)
    }
}
