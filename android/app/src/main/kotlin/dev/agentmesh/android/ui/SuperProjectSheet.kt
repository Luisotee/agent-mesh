package dev.agentmesh.android.ui

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.selection.toggleable
import androidx.compose.material3.Button
import androidx.compose.material3.Checkbox
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.groupsOf
import dev.agentmesh.android.derive.repoName
import dev.agentmesh.android.net.toJson
import dev.agentmesh.android.net.toValue
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive

/**
 * Makes a super project ([group] empty) or changes the repos of one: the host's `projects.groups`, at least two repos each.
 * Its name is its key on the host (its guidance and leads go by it), so it is given once.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun SuperProjectSheet(runtime: HostRuntime, group: String, onDismiss: () -> Unit) {
    val groups = groupsOf(runtime.state.value.settings["projects.groups"]?.value?.toJson())
    val mine = remember { groups[group].orEmpty() }
    var name by remember { mutableStateOf(group) }
    var picked by remember { mutableStateOf(mine.toSet()) }
    var projects by remember { mutableStateOf<List<String>?>(null) }
    var error by remember { mutableStateOf("") }
    var busy by remember { mutableStateOf(false) }
    var removing by remember { mutableStateOf(false) }
    val scope = rememberCoroutineScope()
    LaunchedEffect(runtime) {
        try {
            projects = (mine + runtime.awaitApi().listProjects().map { it.path }).distinct().sortedWith(compareBy({ it !in mine }, { repoName(it).lowercase() }))
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            projects = mine
            error = say(e)
        }
    }
    /** Writes the groups with this one changed ([repos] null takes it off), over what the host has now, not what this sheet opened with. */
    fun save(repos: List<String>?) {
        busy = true
        error = ""
        scope.launch {
            try {
                val now = groupsOf(runtime.connectedApi().listSettings("projects.groups").firstOrNull()?.value?.toJson())
                val key = name.trim()
                if (group.isEmpty() && key in now) error = "There is a super project called $key already."
                else {
                    val next = if (repos == null) now - key else now + (key to repos)
                    runtime.setSetting("projects.groups", JsonObject(next.mapValues { (_, r) -> JsonArray(r.map(::JsonPrimitive)) }).toValue())
                    onDismiss()
                }
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                error = say(e)
            } finally {
                busy = false
            }
        }
    }
    ModalBottomSheet(onDismissRequest = onDismiss) {
        Column(Modifier.fillMaxWidth().padding(horizontal = 20.dp).navigationBarsPadding().padding(bottom = 12.dp).testTag("super-project")) {
            SheetTitle(group.ifEmpty { "New super project" }, Modifier.padding(bottom = 12.dp))
            if (group.isEmpty()) OutlinedTextField(name, { name = it.filter { c -> c != '/' && c != '\\' } }, Modifier.fillMaxWidth().testTag("super-name"), label = { Text("Name") }, singleLine = true)
            val list = projects
            if (list == null) SkeletonLines("Reading the projects", Modifier.padding(vertical = 16.dp), lines = 4)
            else LazyColumn(Modifier.weight(1f, fill = false).padding(vertical = 8.dp)) {
                items(list, key = { it }) { path ->
                    val on = path in picked
                    Row(
                        Modifier.fillMaxWidth().heightIn(min = 56.dp).toggleable(on, enabled = !busy, role = Role.Checkbox) { picked = if (it) picked + path else picked - path }.testTag("super-repo-${repoName(path)}"),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Column(Modifier.weight(1f)) {
                            Text(repoName(path), style = MaterialTheme.typography.bodyLarge)
                            Text(path, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.MiddleEllipsis)
                        }
                        Checkbox(on, onCheckedChange = null)
                    }
                }
            }
            if (error.isNotEmpty()) Text(error, Modifier.padding(vertical = 8.dp).testTag("super-error"), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.error)
            Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
                if (group.isNotEmpty()) TextButton(onClick = { removing = true }, Modifier.testTag("super-remove"), enabled = !busy) { Text("Remove…") }
                Text(if (picked.size < 2) "Pick at least two" else "", Modifier.weight(1f).padding(horizontal = 12.dp), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                // The repos it had keep their order; the new ones follow.
                Button(onClick = { save(mine.filter { it in picked } + picked.filter { it !in mine }) }, Modifier.heightIn(min = 48.dp).testTag("super-save"), enabled = !busy && picked.size >= 2 && name.isNotBlank()) { Text(if (group.isEmpty()) "Create" else "Save") }
            }
        }
    }
    if (removing) ConfirmDialog("Remove $group?", "Its projects and their leads stay.", "Remove", onConfirm = { removing = false; save(null) }) { removing = false }
}
