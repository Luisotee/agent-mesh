package dev.agentmesh.android.ui

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.size
import androidx.compose.material3.AssistChip
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.Icon
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.repoName
import dev.agentmesh.android.ui.chat.CheckItem
import kotlinx.coroutines.CancellationException

/** The project a draft starts in, of those its host knows (`ListProjects`): shown when the draft was opened from no project. */
@Composable
fun ProjectField(runtime: HostRuntime, repo: String, enabled: Boolean, onPick: (String) -> Unit) {
    var open by remember { mutableStateOf(false) }
    var projects by remember(runtime) { mutableStateOf(emptyList<Pair<String, String>>()) }
    var error by remember(runtime) { mutableStateOf("") }
    LaunchedEffect(runtime) {
        try {
            projects = runtime.awaitApi().listProjects().map { it.path to it.name.ifEmpty { repoName(it.path) } }.distinctBy { it.first }.sortedBy { it.second.lowercase() }
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            error = say(e)
        }
    }
    Box {
        AssistChip(
            onClick = { open = true }, enabled = enabled, label = { Text(if (repo.isEmpty()) "Choose a project" else repoName(repo)) },
            leadingIcon = { Icon(Lucide.Folder, null, Modifier.size(16.dp)) }, modifier = Modifier.testTag("draft-project"),
        )
        DropdownMenu(open, { open = false }) {
            projects.forEach { (path, name) -> CheckItem(name, path == repo, "draft-project-$name") { open = false; onPick(path) } }
            if (projects.isEmpty()) CheckItem(error.ifEmpty { "No project yet" }, false, "draft-project-none", enabled = false) {}
        }
    }
}
