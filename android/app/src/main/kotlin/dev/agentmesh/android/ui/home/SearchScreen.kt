package dev.agentmesh.android.ui.home

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.TextField
import androidx.compose.material3.TextFieldDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.derive.AgentItem
import dev.agentmesh.android.derive.LeadItem
import dev.agentmesh.android.derive.ProjectTab
import dev.agentmesh.android.ui.AgentAction
import dev.agentmesh.android.ui.AgentActionDialog
import dev.agentmesh.android.ui.LocalContainer
import dev.agentmesh.android.ui.Lucide
import dev.agentmesh.android.ui.ReadingWidth
import dev.agentmesh.android.ui.collectAsStateWithLifecycleCompat
import dev.agentmesh.android.ui.rememberNowMs
import dev.agentmesh.android.ui.toneOf
import dev.agentmesh.android.lang.t

/** What a search found: a lead (with its project's name or its own words, and the title it had when only that matched), or an agent of one. */
private class Found(val leads: List<Triple<ProjectTab, LeadItem, String?>>, val agents: List<Triple<ProjectTab, LeadItem, AgentItem>>)

private fun find(model: HomeModel, query: String): Found {
    val words = query.lowercase().split(' ').filter { it.isNotEmpty() }
    if (words.isEmpty()) return Found(emptyList(), emptyList())
    fun hit(text: String) = text.lowercase().let { t -> words.all { it in t } }
    val leads = model.tabs.all.flatMap { t -> t.sections.flatMap { s -> (s.leads + s.earlier).map { t to it } } }.distinctBy { it.second.key }
    return Found(
        leads.mapNotNull { (t, l) ->
            val text = "${t.name} ${t.repo} ${l.row.title} ${l.row.leader?.let { "${it.name} ${it.kind} ${it.model}" }.orEmpty()}"
            if (hit(text)) Triple(t, l, null)
            else l.row.run.pastTitlesList.lastOrNull { hit("$text $it") }?.let { Triple(t, l, it) }
        }.sortedBy { it.second.row.earlier },
        leads.flatMap { (t, l) -> (l.agents + l.done).filter { x -> hit("${x.agent.name} ${x.agent.name.replace('-', ' ')} ${x.agent.kind} ${x.agent.model}") }.map { Triple(t, l, it) } }.take(60),
    )
}

/** Every lead and agent of every host by name, project, CLI or model, the ended ones too. */
@Composable
fun SearchScreen(model: HomeModel, a: HomeActions, onBack: () -> Unit) {
    var query by rememberSaveable { mutableStateOf("") }
    val found = remember(model, query) { find(model, query) }
    val focus = remember { FocusRequester() }
    val now = rememberNowMs(false)
    val runtimes by LocalContainer.current.runtimes.collectAsStateWithLifecycleCompat()
    var asking by remember { mutableStateOf<Pair<String, AgentAction>?>(null) }
    LaunchedEffect(Unit) { focus.requestFocus() }
    OlderRuns(model, true)
    CompositionLocalProvider(LocalAsk provides { host, action -> asking = host to action }) {
        Column(Modifier.fillMaxSize().background(MaterialTheme.colorScheme.background).statusBarsPadding().imePadding().testTag("search"), horizontalAlignment = Alignment.CenterHorizontally) {
            Row(Modifier.widthIn(max = ReadingWidth).fillMaxWidth().padding(start = 4.dp, end = 12.dp, top = 6.dp), verticalAlignment = Alignment.CenterVertically) {
                IconButton(onBack, Modifier.size(48.dp)) { Icon(Lucide.ArrowLeft, t("Back"), Modifier.size(22.dp)) }
                TextField(
                    query, { query = it }, Modifier.weight(1f).focusRequester(focus).testTag("search-field"), placeholder = { Text(t("Leads and agents")) }, singleLine = true, textStyle = MaterialTheme.typography.titleMedium,
                    trailingIcon = if (query.isNotEmpty()) ({ IconButton({ query = "" }) { Icon(Lucide.X, t("Clear"), Modifier.size(18.dp)) } }) else null,
                    colors = TextFieldDefaults.colors(focusedContainerColor = Color.Transparent, unfocusedContainerColor = Color.Transparent, focusedIndicatorColor = Color.Transparent, unfocusedIndicatorColor = Color.Transparent),
                )
            }
            LazyColumn(Modifier.widthIn(max = ReadingWidth).weight(1f), contentPadding = PaddingValues(bottom = 24.dp)) {
                items(found.leads, key = { "l:${it.second.key}" }) { (t, l, was) ->
                    Column {
                        LeadLineRow(l, t, model.many, model.canAct(t.hostId), now, a)
                        if (was != null) Text(t("was: {title}", "title" to was), Modifier.padding(horizontal = 24.dp), color = MaterialTheme.colorScheme.onSurfaceVariant, style = MaterialTheme.typography.bodySmall)
                    }
                }
                items(found.agents, key = { "a:${it.first.key}:${it.third.agent.id}" }) { (t, l, x) ->
                    Box(Modifier.padding(horizontal = 6.dp)) { AgentTreeRow(t.hostId, x.copy(depth = 0), toneOf(t.colour), last = true, model.canAct(t.hostId), a, tree = false, here = t.repo) }
                }
                if (query.isNotBlank() && found.leads.isEmpty() && found.agents.isEmpty()) item(key = "none") { Text(t("Nothing has that name."), Modifier.padding(24.dp), color = MaterialTheme.colorScheme.onSurfaceVariant) }
            }
        }
    }
    asking?.let { (host, action) -> runtimes[host]?.let { AgentActionDialog(it, action) { asking = null } } ?: run { asking = null } }
}
