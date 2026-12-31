package dev.agentmesh.android.ui

import android.widget.Toast
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import com.connectrpc.Code
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.net.ApiException
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch
import dev.agentmesh.android.lang.t

/** What the user can do to an agent or a run that ends or renames it. Each is confirmed in a dialog before it is sent. */
sealed interface AgentAction {
    data class StopAgent(val agentId: String, val name: String) : AgentAction
    data class RetireAgent(val agentId: String, val name: String) : AgentAction
    data class StopRun(val runId: String, val title: String) : AgentAction
    data class DeleteRun(val runId: String, val title: String) : AgentAction
    data class RenameRun(val runId: String, val title: String) : AgentAction
    /** A held piece of the run's work: the lead won't start it. */
    data class RemoveBacklogItem(val id: String, val body: String) : AgentAction
    /** An exited, retired or archived agent starts again on its branch. */
    data class ResumeAgent(val agentId: String, val name: String) : AgentAction
    /** The run goes to another lead, picked in a sheet ([LeadPicker]). */
    data class HandOver(val runId: String, val title: String) : AgentAction
    /** A run another run's lead leads goes back to its own ([name]). */
    data class GiveBack(val runId: String, val title: String, val name: String) : AgentAction
    data class RemovePlugin(val name: String) : AgentAction
    data class DeleteSchedule(val id: String, val name: String) : AgentAction
    /** An entry of the knowledge store: a [kind] of `host`, `note` or `secret`. A secret's value is destroyed with it. */
    data class DeleteKnowledge(val kind: String, val name: String) : AgentAction
    /** A project shell: ending it hangs up its programs, as closing a terminal window does. */
    data class EndShell(val shellId: String, val project: String) : AgentAction
}

/**
 * The dialog for [action]: says what it will do, and sends it only when the user confirms. The host's own words come back
 * on a refusal. [onDone] runs after the call succeeded (true) or the user gave up (false).
 */
@Composable
fun AgentActionDialog(runtime: HostRuntime, action: AgentAction, onDone: (succeeded: Boolean) -> Unit) {
    if (action is AgentAction.HandOver) return LeadPicker(runtime, action.runId, action.title, onDone)
    var busy by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf("") }
    // What a retire or a stop left undone: shown in the dialog until the user closes it (a warning, nothing was refused).
    var leftShown by remember { mutableStateOf(emptyList<String>()) }
    var title by remember(action) { mutableStateOf((action as? AgentAction.RenameRun)?.title.orEmpty()) }
    val scope = rememberCoroutineScope()
    val context = LocalContext.current
    val prefs = LocalContainer.current.prefs
    val (head, body, verb) = when (action) {
        is AgentAction.StopAgent -> Triple(t("Shut down {name}?", "name" to action.name), t("Its CLI's process ends now, as closing its terminal would. Its worktree and branch stay, and a message to it brings it back."), t("Shut down"))
        is AgentAction.RetireAgent -> Triple(t("Retire {name}?", "name" to action.name), t("It stops on purpose and keeps its branch. A message to it brings it back."), t("Retire"))
        is AgentAction.StopRun -> Triple(t("Stop {title}?", "title" to action.title), t("Every agent in the run is retired and the finished worktrees go. A worktree with changes stays."), t("Stop the run"))
        is AgentAction.DeleteRun -> Triple(t("Delete {title}?", "title" to action.title), t("Its chats, messages, plans and attachments are removed from the host for good, and so are its agents' lines in the cost report (the run's total stays as one row). Work in git stays: a worktree with changes, or a branch with commits no remote has, is kept on disk."), t("Delete the run"))
        is AgentAction.RenameRun -> Triple(t("Rename the run"), "", t("Rename"))
        is AgentAction.RemoveBacklogItem -> Triple(t("Remove held work?"), t("The lead won't start it, and it can't be brought back from here: {body}", "body" to action.body.take(120)), t("Remove"))
        is AgentAction.ResumeAgent -> Triple(t("Resume {name}?", "name" to action.name), t("It starts again on its branch, as it was. A worktree removed when it was archived is made again."), t("Resume"))
        is AgentAction.HandOver -> Triple("", "", "")
        is AgentAction.GiveBack -> Triple(t("Give back {title}?", "title" to action.title), t("{name} leads it again and is resumed; the run's agents keep running.", "name" to action.name), t("Give back"))
        is AgentAction.DeleteSchedule -> Triple(t("Delete {name}?", "name" to action.name), t("It starts nothing any more, and its history goes. The runs it started stay."), t("Delete"))
        is AgentAction.RemovePlugin -> Triple(t("Remove {name}?", "name" to action.name), t("Agents launched from now on won't have its skills and profiles."), t("Remove"))
        is AgentAction.DeleteKnowledge -> Triple(
            t("Delete {name}?", "name" to action.name),
            if (action.kind == "secret") t("Its value is destroyed: agents can no longer use it, and it cannot be read back.") else t("Agents are no longer told of it."),
            t("Delete"),
        )
        is AgentAction.EndShell -> Triple(t("End the terminal in {project}?", "project" to action.project), t("What runs in it gets a hangup, as when a terminal window is closed. Leaving the screen instead keeps it running."), t("End it"))
    }
    val connected = runtime.state.collectAsStateWithLifecycleCompat().value.conn is dev.agentmesh.android.store.ConnState.Ready
    fun confirm() {
        if (busy) return
        busy = true
        error = ""
        scope.launch {
            try {
                val api = runtime.connectedApi()
                var kept = emptyList<String>()
                var left = emptyList<String>()
                when (action) {
                    is AgentAction.StopAgent -> api.stopAgent(action.agentId)
                    is AgentAction.RetireAgent -> left = api.retireAgent(action.agentId)
                    is AgentAction.StopRun -> left = api.stopRun(action.runId)
                    is AgentAction.DeleteRun -> kept = api.deleteRun(action.runId)
                    is AgentAction.RenameRun -> api.renameRun(action.runId, title.trim())
                    is AgentAction.RemoveBacklogItem -> api.removeBacklogItem(action.id)
                    is AgentAction.ResumeAgent -> api.resumeAgent(action.agentId)
                    is AgentAction.HandOver -> {}
                    is AgentAction.GiveBack -> api.handOverRun(action.runId, back = true).let { if (it.isNotEmpty()) Toast.makeText(context, it.joinToString(" "), Toast.LENGTH_LONG).show() }
                    is AgentAction.DeleteSchedule -> api.deleteSchedule(action.id)
                    is AgentAction.RemovePlugin -> api.removePlugin(action.name)
                    is AgentAction.DeleteKnowledge -> when (action.kind) {
                        "host" -> api.deleteKnowledgeHost(action.name)
                        "note" -> api.deleteKnowledgeNote(action.name)
                        else -> api.deleteSecret(action.name)
                    }
                    is AgentAction.EndShell -> { runtime.closeShell(action.shellId); prefs.forgetPhoneShell(runtime.hostId, action.shellId) }
                }
                if (kept.isNotEmpty()) Toast.makeText(context, t("Deleted. Kept on disk, with its work: {kept}", "kept" to kept.joinToString("; ")), Toast.LENGTH_LONG).show()
                if (left.isNotEmpty()) {
                    leftShown = left
                    return@launch
                }
                onDone(true)
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                // A host from before `DeleteRun` has no such method.
                error = if (action is AgentAction.DeleteRun && e is ApiException && e.code == Code.UNIMPLEMENTED) t("This host is older than delete: update it first.") else say(e)
            } finally {
                busy = false
            }
        }
    }
    val rename = action as? AgentAction.RenameRun
    val warning = leftShown
    AlertDialog(
        onDismissRequest = { if (!busy) onDone(warning.isNotEmpty()) }, // the retire or stop went through once a warning shows
        title = { Text(head) },
        text = {
            Column {
                if (warning.isNotEmpty()) {
                    Text(t("Done, with work left undone (nothing was refused):"))
                    warning.forEach { Text("• $it", Modifier.testTag("action-left"), style = MaterialTheme.typography.bodySmall) }
                } else if (body.isNotEmpty()) {
                    Text(body)
                }
                if (rename != null) OutlinedTextField(title, { title = it }, Modifier.fillMaxWidth().testTag("action-title"), label = { Text(t("Title")) }, singleLine = true)
                if (error.isNotEmpty()) Text(error, Modifier.testTag("action-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
                if (!connected) Text(t("Not connected to the host: reconnect first."), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
        },
        confirmButton = {
            if (warning.isNotEmpty()) {
                TextButton(onClick = { onDone(true) }, modifier = Modifier.testTag("action-confirm")) { Text(t("Close")) }
            } else {
                TextButton(onClick = ::confirm, enabled = !busy && connected && (rename == null || (title.isNotBlank() && title.trim() != rename.title)), modifier = Modifier.testTag("action-confirm")) { Text(verb) }
            }
        },
        dismissButton = { TextButton(onClick = { if (!busy) onDone(warning.isNotEmpty()) }, modifier = Modifier.testTag("action-cancel")) { Text(t("Cancel")) } },
    )
}
