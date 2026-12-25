package dev.agentmesh.android.ui

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.gen.agentmesh.v1.PullRequest
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch
import dev.agentmesh.android.lang.t

/** The checks as one icon: ✓ passing, ✗ failing, ◐ running; empty with no checks. The wording is its content description. */
fun checkGlyph(p: PullRequest): String = when (p.checks) {
    "pass" -> "✓"
    "failing" -> "✗"
    "pending" -> "◐"
    else -> ""
}

fun checkWords(p: PullRequest): String = when (p.checks) {
    "pass" -> t("checks passing")
    "failing" -> t("checks failing")
    "pending" -> t("checks running")
    else -> ""
}

/** The other words of a PR's row: a draft, an old read, a held merge (the state and the checks have their own places). */
fun prNotes(p: PullRequest): String = listOfNotNull(
    if (p.draft && p.state == "open") t("draft") else null,
    if (p.stale) t("not read lately") else null,
    if (p.held) t("merge held") else null,
).joinToString(", ")

/**
 * The pull requests of a change worker, with what the user can do about each: look at it on GitHub, and hold its merge (or
 * release the hold), so a root never merges it until the user says. Shown only for an agent that has some.
 */
@Composable
fun PullRequestsSection(runtime: HostRuntime, agentId: String, canAct: Boolean) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val prs = state.pullRequests[agentId] ?: return
    if (prs.pullRequestsCount == 0) return
    val connected = state.conn is dev.agentmesh.android.store.ConnState.Ready
    // A PR whose state was never read ("unknown") stays with the open ones, as the desktop keeps it.
    val closed = prs.pullRequestsList.filter { it.state == "merged" || it.state == "closed" }
    val open = prs.pullRequestsList.filter { it.state != "merged" && it.state != "closed" }
    var openFold by rememberSaveable(agentId) { mutableStateOf(false) }
    Column(Modifier.fillMaxWidth().testTag("pull-requests")) {
        SectionHeader(t("Pull requests"))
        open.forEach { androidx.compose.runtime.key(it.url) { PrRow(runtime, it, canAct, connected) } }
        if (closed.isNotEmpty()) {
            TextButton(onClick = { openFold = !openFold }, Modifier.testTag("pr-fold")) { Text("${if (openFold) "▾" else "▸"} ${t("Merged / closed ({count})", "count" to closed.size)}") }
            if (openFold) closed.forEach { androidx.compose.runtime.key(it.url) { PrRow(runtime, it, canAct, connected) } }
        }
    }
}

@Composable
private fun PrRow(runtime: HostRuntime, pr: PullRequest, canAct: Boolean, connected: Boolean) {
    var error by remember { mutableStateOf("") }
    var busy by remember { mutableStateOf(false) }
    val scope = rememberCoroutineScope()
    val uri = LocalUriHandler.current
    fun toggle() {
        if (busy) return
        busy = true
        error = ""
        scope.launch {
            try {
                runtime.connectedApi().holdPullRequest(pr.url, release = pr.held)
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                // The host's words: a root may not release a hold, a PR it doesn't know.
                error = say(e)
            } finally {
                busy = false
            }
        }
    }
    Column(Modifier.fillMaxWidth().padding(horizontal = 20.dp, vertical = 6.dp).testTag("pr-row")) {
        Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            Column(Modifier.weight(1f)) {
                Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    Text("#${pr.number}", style = MaterialTheme.typography.bodyMedium)
                    if (pr.state != "open") Text(when (pr.state) { "merged" -> t("merged"); "closed" -> t("closed"); else -> pr.state }, style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    if (checkGlyph(pr).isNotEmpty()) Text(
                        checkGlyph(pr), style = MaterialTheme.typography.bodySmall,
                        color = if (pr.checks == "failing") MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.semantics { contentDescription = checkWords(pr) },
                    )
                }
                if (prNotes(pr).isNotEmpty()) Text(prNotes(pr), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            if (pr.url.startsWith("https://")) TextButton(onClick = { uri.openUri(pr.url) }) { Text(t("Open")) }
            if (canAct && pr.state == "open") {
                OutlinedButton(onClick = ::toggle, enabled = connected && !busy, modifier = Modifier.testTag("hold")) { Text(if (pr.held) t("Release") else t("Hold merge")) }
            }
        }
        if (error.isNotEmpty()) Text(error, Modifier.testTag("hold-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
    }
}
