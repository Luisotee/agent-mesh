package dev.agentmesh.android.ui

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.Checkbox
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.derive.LAUNCH_FLAGS
import dev.agentmesh.android.derive.cliName
import dev.agentmesh.android.derive.joinArgs
import dev.agentmesh.android.derive.splitArgs
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tr

/** What the sheet hands back: the arguments, the branch to start from, and whether to keep the arguments for the project. */
data class LaunchChoice(val args: List<String>, val base: String, val remember: Boolean, /** Only a chat with the CLI, not a lead. */ val plain: Boolean = false)

/**
 * The launch options of an agent (`mesh spawn --launch`, the desktop's `launch-options.tsx`): toggles for the flags the host
 * accepts, a field for any other arguments, and for a draft in a repo a branch to start from. In a draft it only chooses; on a
 * live agent ([applyLabel] "Restart with these") [onApply] restarts it in the same conversation. [onApply] returns the host's
 * refusal, which shows here and keeps the sheet open, or null when it took them.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun LaunchOptionsSheet(
    kind: String, initial: List<String>, onDismiss: () -> Unit, onApply: suspend (LaunchChoice) -> String?,
    applyLabel: String = t("Use these"), note: String = "", base: String? = null, canRemember: Boolean = false,
    /** Whether a draft lead is to be only a chat with its CLI; null where that is no choice. */ plain: Boolean? = null, /** It starts in General. */ general: Boolean = false,
) {
    val flags = LAUNCH_FLAGS[kind].orEmpty()
    var on by remember { mutableStateOf(flags.filter { it.flag in initial }.map { it.flag }.toSet()) }
    var other by remember { mutableStateOf(joinArgs(initial.filter { a -> flags.none { it.flag == a } })) }
    var from by remember { mutableStateOf(base.orEmpty()) }
    var keep by remember { mutableStateOf(false) }
    var chat by remember { mutableStateOf(plain == true) }
    var error by remember { mutableStateOf("") }
    var busy by remember { mutableStateOf(false) }
    val scope = rememberCoroutineScope()
    val typed = splitArgs(other)

    fun apply() {
        val extra = typed ?: return
        busy = true
        error = ""
        scope.launch {
            try {
                // Toggles first, in the list's order, then what was typed.
                val why = onApply(LaunchChoice(flags.filter { it.flag in on }.map { it.flag } + extra, from.trim(), keep, chat))
                if (why == null) onDismiss() else error = why
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                error = dev.agentmesh.android.chat.say(e)
            } finally {
                busy = false
            }
        }
    }

    ModalBottomSheet(onDismissRequest = { if (!busy) onDismiss() }) {
        Column(Modifier.fillMaxWidth().verticalScroll(rememberScrollState()).padding(horizontal = 20.dp).padding(bottom = 16.dp).navigationBarsPadding().testTag("launch-options"), verticalArrangement = Arrangement.spacedBy(10.dp)) {
            Text(t("Launch options for {cli}", "cli" to cliName(kind)), style = MaterialTheme.typography.titleMedium)
            if (note.isNotEmpty()) Text(note, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            flags.forEach { f ->
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Checkbox(f.flag in on, { on = if (it) on + f.flag else on - f.flag }, modifier = Modifier.testTag("flag-${f.flag}"))
                    Text("${tr(f.label)} (${f.flag})")
                }
            }
            OutlinedTextField(
                other, { other = it }, Modifier.fillMaxWidth().testTag("launch-other"), label = { Text(t("Other arguments")) }, singleLine = true, placeholder = { Text(t("--add-dir \"/path with spaces\"")) },
                isError = typed == null, supportingText = { if (typed == null) Text(t("A quote is not closed.")) else Text(t("The host refuses flags it sets itself (the model, the session, the permission mode).")) },
            )
            if (base != null) OutlinedTextField(from, { from = it }, Modifier.fillMaxWidth().testTag("launch-base"), label = { Text(t("Start from (a branch or commit)")) }, singleLine = true, placeholder = { Text(t("the repo's default branch")) })
            if (canRemember) Row(verticalAlignment = Alignment.CenterVertically) {
                Checkbox(keep, { keep = it }, modifier = Modifier.testTag("launch-remember"))
                Text(if (general) t("Use these for every {cli} agent in {repo}", "cli" to cliName(kind), "repo" to t("General")) else t("Use these for every {cli} agent of this project", "cli" to cliName(kind)))
            }
            if (plain != null) Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
                Column(Modifier.weight(1f).padding(end = 12.dp)) {
                    Text(t("Only a chat with {cli}", "cli" to cliName(kind)))
                    Text(t("Your own conversation, as in a terminal. It leads no agents."), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
                Switch(chat, { chat = it }, Modifier.testTag("launch-plain"))
            }
            if (error.isNotEmpty()) Text(error, Modifier.testTag("launch-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            Button(onClick = ::apply, enabled = typed != null && !busy, modifier = Modifier.fillMaxWidth().testTag("launch-apply")) { Text(applyLabel) }
        }
    }
}
