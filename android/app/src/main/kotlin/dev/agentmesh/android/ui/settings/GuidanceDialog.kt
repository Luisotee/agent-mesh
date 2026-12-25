package dev.agentmesh.android.ui.settings

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.gen.agentmesh.v1.GuidanceVersion
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch
import java.text.DateFormat
import java.util.Date
import dev.agentmesh.android.lang.languageLocale
import dev.agentmesh.android.lang.t

/** A scope's name as the screen says it: `all` is every project. */
fun guidanceTitle(scope: String): String = when {
    scope == "all" -> t("All projects")
    scope.startsWith("topic:") -> t("Job: {name}", "name" to scope.removePrefix("topic:"))
    scope.startsWith("group:") -> t("Super project {name}", "name" to scope.removePrefix("group:"))
    scope.startsWith("repo:") -> t("Repo {name}", "name" to scope.removePrefix("repo:").removePrefix("path:").substringAfterLast('/'))
    else -> scope
}

/**
 * One scope of the user's guidance (`mesh guidance`): the text every session of that scope is told, its history, and a way back
 * to an earlier version. The versions come from one call, newest first, and the first one's text is the guidance now. Every save
 * and every revert is a new version, so nothing is lost for good. In React terms this is a modal component with `useState`
 * fields and one `useEffect` (the `LaunchedEffect`) that reloads when [again] changes.
 */
@Composable
fun GuidanceDialog(runtime: HostRuntime, scope: String, canEdit: Boolean, onClose: () -> Unit, onChanged: () -> Unit) {
    var versions by remember(scope) { mutableStateOf<List<GuidanceVersion>?>(null) }
    var text by remember(scope) { mutableStateOf("") }
    var error by remember(scope) { mutableStateOf("") }
    var note by remember(scope) { mutableStateOf("") }
    var busy by remember(scope) { mutableStateOf(false) }
    var again by remember(scope) { mutableIntStateOf(0) }
    // A failed read leaves the box empty: saving then would replace guidance nobody has seen, so it stays locked until a read works.
    var loadFailed by remember(scope) { mutableStateOf(false) }
    val coroutines = rememberCoroutineScope()
    LaunchedEffect(scope, again) {
        try {
            val v = runtime.awaitApi().guidanceLog(scope)
            versions = v
            text = v.firstOrNull()?.body ?: ""
            error = ""
            loadFailed = false
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            error = say(e)
            versions = emptyList()
            loadFailed = true
        }
    }
    val current = versions?.firstOrNull()?.body ?: ""
    // A write: runs [call], says what came of it, and reloads the versions.
    fun write(call: suspend () -> Boolean, done: String) {
        busy = true
        error = ""
        coroutines.launch {
            try {
                note = if (call()) done else t("Already that text: no new version.")
                again++
                onChanged()
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                error = say(e)
            } finally {
                busy = false
            }
        }
    }
    AlertDialog(
        onDismissRequest = { if (!busy) onClose() },
        title = { Text(guidanceTitle(scope)) },
        text = {
            Column(Modifier.verticalScroll(rememberScrollState()), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text(
                    if (scope == "all") {
                        t("How you work, told to every agent in every project, free models included. Never a host, address, private path, organisation or project fact.")
                    } else {
                        t("Told to every agent of this scope. It wins over the repo's own rules files.")
                    },
                    style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                if (versions == null) {
                    Text(t("Reading the guidance…"), style = MaterialTheme.typography.bodySmall)
                } else {
                    OutlinedTextField(
                        text, { text = it; note = "" }, Modifier.fillMaxWidth().testTag("guidance-text"), label = { Text(t("Guidance (Markdown)")) },
                        readOnly = !canEdit || loadFailed, minLines = 4,
                    )
                    if (canEdit) Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(8.dp, Alignment.End), verticalAlignment = Alignment.CenterVertically) {
                        if (note.isNotEmpty()) Text(note, Modifier.weight(1f), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                        OutlinedButton(
                            onClick = { write({ runtime.awaitApi().setGuidance(scope, text.trim()) }, t("Saved.")) },
                            enabled = !busy && !loadFailed && text.trim() != current.trim(), modifier = Modifier.heightIn(min = 48.dp).testTag("guidance-save"),
                        ) { Text(t("Save")) }
                    }
                    if (error.isNotEmpty()) Text(error, Modifier.testTag("guidance-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
                    val vs = versions.orEmpty()
                    if (vs.isNotEmpty()) {
                        Text(t("History ({n})", "n" to vs.size), style = MaterialTheme.typography.titleSmall)
                        vs.forEachIndexed { i, v ->
                            Column(Modifier.fillMaxWidth().padding(vertical = 4.dp).testTag("guidance-version-${v.id}")) {
                                Row(verticalAlignment = Alignment.CenterVertically) {
                                    Text(
                                        DateFormat.getDateTimeInstance(DateFormat.SHORT, DateFormat.SHORT, languageLocale()).format(Date(v.at.seconds * 1000)).let { at ->
                                            if (i == 0) t("#{id}, {at}, {by}, now", "id" to v.id, "at" to at, "by" to v.by) else "#${v.id}, $at, ${v.by}"
                                        },
                                        Modifier.weight(1f), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant,
                                    )
                                    if (canEdit && i > 0) TextButton(
                                        onClick = { write({ runtime.awaitApi().revertGuidance(scope, v.id) }, t("Reverted to #{id}.", "id" to v.id)) },
                                        enabled = !busy, modifier = Modifier.heightIn(min = 48.dp).testTag("guidance-revert-${v.id}"),
                                    ) { Text(t("Revert to this")) }
                                }
                                if (v.diff.isNotEmpty()) Text(v.diff, style = MaterialTheme.typography.bodySmall.copy(fontFamily = FontFamily.Monospace, fontSize = 12.sp))
                            }
                        }
                    }
                }
            }
        },
        confirmButton = { TextButton(onClick = { if (!busy) onClose() }, Modifier.heightIn(min = 48.dp)) { Text(t("Done")) } },
    )
}
