package dev.agentmesh.android.ui.settings

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.derive.NoteRelease
import dev.agentmesh.android.derive.Notes
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tr
import dev.agentmesh.android.store.ConnState
import dev.agentmesh.android.ui.LocalContainer
import dev.agentmesh.android.ui.Lucide
import dev.agentmesh.android.ui.PageBar
import dev.agentmesh.android.ui.chat.isReadOnlyDevice
import dev.agentmesh.android.ui.collectAsStateWithLifecycleCompat
import dev.agentmesh.android.ui.inScaffold
import dev.agentmesh.android.ui.messages.MarkdownText
import dev.agentmesh.android.ui.rail

/** Every release's page on GitHub. */
const val RELEASES_PAGE = "https://github.com/Luisotee/agent-mesh/releases" // lang:ok: repository URL

/** The release's own page, where its notes and files are. */
fun releaseUrl(version: String): String = "$RELEASES_PAGE/tag/v${version.removePrefix("v")}"

/** What "Ask about this" sends for a version; the lead reads the notes on the host (`daemon/share/notes`). The link
 * is there for a host older than the app that has no notes file yet. */
fun askReleaseText(r: NoteRelease): String =
    "What changed in agent-mesh ${r.version}? Its release notes are in daemon/share/notes/${r.version}.md on this host, and at ${r.url}. Tell me what changed that matters for this setup, and which new or changed settings are worth a look. Don't change any setting unless I ask." // lang:ok: read by the agent

/**
 * What's new: the notes of each release this app carries (`shared/notes/notes.json`), newest first, with every version
 * since the one last used on this phone marked new. One tap asks a connected host about a version: a new lead in General, or the Operator of a host from before it.
 */
@Composable
fun NewsScreen(onBack: () -> Unit, onAsk: (hostId: String, request: String) -> Unit) {
    val container = LocalContainer.current
    val context = LocalContext.current
    val uri = LocalUriHandler.current
    val releases = remember { Notes.releases(context) }
    val cycle by container.prefs.notes.collectAsStateWithLifecycleCompat()
    val hosts by container.hosts.hosts.collectAsStateWithLifecycleCompat()
    val runtimes by container.runtimes.collectAsStateWithLifecycleCompat()
    // The page was opened: the home screen's "What's new" row goes.
    LaunchedEffect(Unit) { container.prefs.seeNotes() }
    // A host that is connected and not look-only can be asked; with several, the first one.
    val ask = hosts.firstOrNull { h ->
        val st = runtimes[h.id]?.state?.value
        st != null && st.conn is ConnState.Ready && !isReadOnlyDevice(st)
    }?.id
    val general = ask?.let { runtimes[it]?.state?.value?.generalPath }.orEmpty().isNotEmpty()
    val shown = cycle?.let { Notes.shown(releases, it) }.orEmpty()
    Scaffold(topBar = {
        PageBar(t("What's new"), onBack, actions = { TextButton(onClick = { uri.openUri(RELEASES_PAGE) }, Modifier.testTag("all-releases")) { Text(t("All releases")) } })
    }) { pad ->
        if (shown.isEmpty()) {
            Text(t("No release notes yet"), Modifier.padding(pad).padding(24.dp), color = MaterialTheme.colorScheme.onSurfaceVariant)
        } else LazyColumn(Modifier.inScaffold(pad).fillMaxSize().testTag("news")) {
            items(shown, key = { it.version }) { r ->
                val fresh = cycle?.let { Notes.isNew(releases, it, r.version) } == true
                ReleaseCard(r, fresh, general, if (ask != null) ({ onAsk(ask, askReleaseText(r)) }) else null)
            }
        }
    }
}

@Composable
private fun ReleaseCard(r: NoteRelease, fresh: Boolean, general: Boolean, onAsk: (() -> Unit)?) {
    Column(
        Modifier.fillMaxWidth().padding(horizontal = 16.dp, vertical = 8.dp).background(rail.field, RoundedCornerShape(20.dp)).padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            Text("v${r.version}", style = MaterialTheme.typography.titleMedium, fontWeight = FontWeight.Bold)
            if (fresh) Text(
                t("New"), Modifier.background(MaterialTheme.colorScheme.primary, RoundedCornerShape(6.dp)).padding(horizontal = 6.dp, vertical = 2.dp),
                style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onPrimary,
            )
            Box(Modifier.weight(1f))
            if (onAsk != null) TextButton(onClick = onAsk, Modifier.testTag("ask-about-${r.version}")) {
                Icon(Lucide.Sparkles, null, Modifier.size(16.dp))
                Text(if (general) t("Ask about this") else t("Ask the Operator"), Modifier.padding(start = 6.dp))
            }
        }
        MarkdownText(tr(r.headline))
        r.sections.forEach { s ->
            Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                Text(tr(s.title), style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.onSurfaceVariant)
                MarkdownText(s.items.joinToString("\n") { "- ${tr(it)}" })
            }
        }
    }
}
