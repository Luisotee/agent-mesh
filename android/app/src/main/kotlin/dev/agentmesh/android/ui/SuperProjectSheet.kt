package dev.agentmesh.android.ui

import dev.agentmesh.android.derive.groupName
import dev.agentmesh.android.derive.KnownProject
import androidx.compose.material3.Icon
import androidx.compose.material3.CheckboxDefaults
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.AlertDialog
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.background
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
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tn

/** What the user wants of a super project: one of [New.repo] and others, another set of repos, another name, or none any more. */
sealed interface GroupAsk {
    /** Grouping starts from [repo]; from none, every repo is there to tick. */
    data class New(val repo: String = "") : GroupAsk
    data class Edit(val group: String, val name: String) : GroupAsk
    data class Rename(val group: String, val name: String) : GroupAsk
    data class TakeOut(val group: String, val name: String, val repo: String) : GroupAsk
    data class Split(val group: String, val name: String) : GroupAsk
}

/** Changes the host's super projects, over what it has now and not what this screen last saw: another device may have changed them. */
private suspend fun changeGroups(runtime: HostRuntime, change: (Map<String, List<String>>) -> Map<String, List<String>>) {
    val now = groupsOf(runtime.connectedApi().listSettings("projects.groups").firstOrNull()?.value?.toJson())
    runtime.setSetting("projects.groups", JsonObject(change(now).mapValues { (_, r) -> JsonArray(r.map(::JsonPrimitive)) }).toValue())
}

/** The shown name alone (`projects.looks`): the group's key stays, it names the folder of its own leads. */
private suspend fun renameGroup(runtime: HostRuntime, group: String, name: String) {
    val looks = runtime.connectedApi().listSettings("projects.looks").firstOrNull()?.value?.toJson() as? JsonObject ?: JsonObject(emptyMap())
    val key = "group:$group"
    val look = (looks[key] as? JsonObject ?: JsonObject(emptyMap())) + ("name" to JsonPrimitive(name))
    runtime.setSetting("projects.looks", JsonObject(looks + (key to JsonObject(look))).toValue())
}

@Composable
fun GroupAskView(runtime: HostRuntime, ask: GroupAsk, known: List<KnownProject>, onDismiss: () -> Unit) {
    var error by remember(ask) { mutableStateOf("") }
    val scope = rememberCoroutineScope()
    fun run(change: suspend () -> Unit) {
        scope.launch { try { change(); onDismiss() } catch (e: CancellationException) { throw e } catch (e: Exception) { error = say(e) } }
    }
    val foot = if (error.isEmpty()) "" else "\n\n$error"
    when (ask) {
        is GroupAsk.New -> GroupSheet(runtime, "", "", ask.repo, known, onDismiss)
        is GroupAsk.Edit -> GroupSheet(runtime, ask.group, ask.name, "", known, onDismiss)
        is GroupAsk.Rename -> {
            var name by remember { mutableStateOf(ask.name) }
            AlertDialog(
                onDismissRequest = onDismiss, title = { Text(t("Rename {name}", "name" to ask.name)) },
                text = {
                    Column {
                        OutlinedTextField(name, { name = it }, Modifier.fillMaxWidth().testTag("super-name"), label = { Text(t("Name")) }, singleLine = true)
                        if (error.isNotEmpty()) Text(error, Modifier.padding(top = 8.dp), color = MaterialTheme.colorScheme.error)
                    }
                },
                confirmButton = { TextButton({ run { renameGroup(runtime, ask.group, name.trim()) } }, enabled = name.isNotBlank()) { Text(t("Rename")) } },
                dismissButton = { TextButton(onDismiss) { Text(t("Cancel")) } },
            )
        }
        is GroupAsk.TakeOut -> {
            val left = groupsOf(runtime.state.value.settings["projects.groups"]?.value?.toJson())[ask.group].orEmpty().count { it != ask.repo }
            ConfirmDialog(
                t("Take {project} out of {group}?", "project" to repoName(ask.repo), "group" to ask.name),
                if (left < 2) t("One project is left, so {group} is split up. Leads that run already keep it.{foot}", "group" to ask.name, "foot" to foot)
                else t("Leads that run already keep it.{foot}", "foot" to foot),
                t("Take out"),
                onConfirm = {
                    run { changeGroups(runtime) { now -> now[ask.group].orEmpty().filter { it != ask.repo }.let { if (it.size < 2) now - ask.group else now + (ask.group to it) } } }
                },
                onDismiss,
            )
        }
        is GroupAsk.Split -> ConfirmDialog(t("Split up {group}?", "group" to ask.name), t("Its projects and their leads stay.{foot}", "foot" to foot), t("Split up"), onConfirm = { run { changeGroups(runtime) { it - ask.group } } }, onDismiss)
    }
}

/** Ticks the repos of a super project: a new one with [base] in it, or [group]'s. Another group's repos are not offered: a repo is in one. */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun GroupSheet(runtime: HostRuntime, group: String, name: String, base: String, known: List<KnownProject>, onDismiss: () -> Unit) {
    val groups = remember { groupsOf(runtime.state.value.settings["projects.groups"]?.value?.toJson()) }
    val mine = remember { groups[group].orEmpty() }
    var picked by remember { mutableStateOf(mine.toSet()) }
    var listed by remember { mutableStateOf<List<String>?>(null) }
    var error by remember { mutableStateOf("") }
    var busy by remember { mutableStateOf(false) }
    val scope = rememberCoroutineScope()
    LaunchedEffect(runtime) {
        listed = try { runtime.awaitApi().listProjects().map { it.path } } catch (e: CancellationException) { throw e } catch (e: Exception) { error = say(e); emptyList() }
    }
    val looks = known.filter { it.repo.isNotEmpty() }.associateBy { it.repo }
    val others = groups.filterKeys { it != group }.values.flatten().toSet()
    val list = (mine + looks.keys + listed.orEmpty()).distinct().filter { it != base && it !in others }
    // The repos it had keep their order; the new ones follow.
    val chosen = listOf(base).filter { it.isNotEmpty() } + mine.filter { it in picked } + picked.filter { it !in mine }
    fun save() {
        busy = true
        error = ""
        scope.launch {
            try {
                changeGroups(runtime) { now ->
                    // One device's change must not undo another's: only what was ticked here is added, only what was unticked goes.
                    // A repo is in one group: what another device grouped since this sheet opened stays there.
                    val taken = now.filterKeys { it != group }.values.flatten().toSet()
                    val free = chosen.filter { it !in taken }
                    require(free.size >= 2) { t("Another device grouped {projects} meanwhile. Open this again.", "projects" to chosen.filter { it in taken }.joinToString { repoName(it) }) }
                    if (group.isEmpty()) now + (groupName(free.map(::repoName), now.keys) to free)
                    else now + (group to (now[group].orEmpty().filter { it !in mine || it in picked } + free).distinct())
                }
                onDismiss()
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                error = say(e)
            } finally {
                busy = false
            }
        }
    }
    ModalBottomSheet(onDismissRequest = onDismiss, containerColor = rail.field) {
        Column(Modifier.fillMaxWidth().padding(horizontal = 16.dp).navigationBarsPadding().padding(bottom = 12.dp).testTag("super-project")) {
            SheetTitle(if (group.isNotEmpty()) t("Projects of {group}", "group" to name) else if (base.isNotEmpty()) t("Group {project} with", "project" to (looks[base]?.name ?: repoName(base))) else t("Group projects"), Modifier.padding(start = 4.dp, bottom = 8.dp))
            LazyColumn(Modifier.weight(1f, fill = false)) {
                items(list, key = { it }) { path ->
                    val on = path in picked
                    val look = looks[path]
                    Row(
                        Modifier.fillMaxWidth().heightIn(min = 52.dp).toggleable(on, enabled = !busy, role = Role.Checkbox) { picked = if (it) picked + path else picked - path }.padding(horizontal = 4.dp).testTag("super-repo-${repoName(path)}"),
                        horizontalArrangement = Arrangement.spacedBy(12.dp), verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Checkbox(on, onCheckedChange = null, colors = CheckboxDefaults.colors(checkedColor = rail.drawn, checkmarkColor = MaterialTheme.colorScheme.background))
                        Box(Modifier.size(36.dp).background(look?.let { toneOf(it.colour).color } ?: rail.agent, RoundedCornerShape(11.dp)), contentAlignment = Alignment.Center) {
                            Icon(look?.let { projectIcon(it.icon) } ?: Lucide.Folder, null, Modifier.size(18.dp), tint = if (look != null) rail.ink else MaterialTheme.colorScheme.onSurface)
                        }
                        Text(look?.name ?: repoName(path), Modifier.weight(1f), style = MaterialTheme.typography.titleSmall, maxLines = 2, overflow = TextOverflow.Ellipsis)
                        Text(if (look == null) "" else if (look.hidden) t("hidden") else if (look.leads == 0) t("idle") else tn("{n} lead", "{n} leads", look.leads), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                }
                if (listed == null) item(key = "waits") { SkeletonLines(t("Reading the projects"), Modifier.padding(vertical = 16.dp), lines = 2) }
            }
            if (picked.any { it !in mine } && group.isNotEmpty()) Text(t("New leads of {group} work in the added projects too. Those that run already don't.", "group" to name), Modifier.padding(horizontal = 4.dp, vertical = 8.dp).testTag("super-late"), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
            if (error.isNotEmpty()) Text(error, Modifier.padding(horizontal = 4.dp, vertical = 8.dp).testTag("super-error"), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.error)
            Button(
                ::save, Modifier.padding(top = 10.dp).fillMaxWidth().heightIn(min = 54.dp).testTag("super-save"), enabled = !busy && chosen.size >= 2, shape = RoundedCornerShape(18.dp),
                colors = ButtonDefaults.buttonColors(containerColor = rail.drawn, contentColor = MaterialTheme.colorScheme.background),
            ) { Text(if (chosen.size < 2) (if (base.isEmpty()) t("Tick two or more") else t("Tick one or more")) else if (group.isEmpty()) tn("Group {count} projects", "Group {count} projects", chosen.size, "count" to chosen.size) else t("Save"), style = MaterialTheme.typography.titleSmall) }
        }
    }
}
