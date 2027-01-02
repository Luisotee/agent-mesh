package dev.agentmesh.android.ui

import androidx.compose.ui.focus.onFocusChanged
import android.text.format.Formatter
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextField
import androidx.compose.material3.TextFieldDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.rotate
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.TextRange
import androidx.compose.ui.text.input.TextFieldValue
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.KnownProject
import dev.agentmesh.android.derive.isPath
import dev.agentmesh.android.derive.isRepoUrl
import dev.agentmesh.android.derive.placeLine
import dev.agentmesh.android.derive.repoName
import dev.agentmesh.gen.agentmesh.v1.CheckPlaceResponse
import dev.agentmesh.gen.agentmesh.v1.FirstCommitFile
import dev.agentmesh.gen.agentmesh.v1.ListPlacesResponse
import dev.agentmesh.gen.agentmesh.v1.Place
import dev.agentmesh.gen.agentmesh.v1.PlaceKind
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.delay
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tn

/** A place that is no project of the host yet, as it was picked: a folder's [path], a repo's [url], or (neither) a new project, which may also get [github] a private GitHub repo. */
data class PlaceAsk(val path: String = "", val url: String = "", /** The folder's name or path, when the user gave one. */ val name: String = "", val github: Boolean = false) {
    val new: Boolean get() = path.isEmpty() && url.isEmpty()
}

/** What a draft's "Where?" holds: a project the host has ([repo], or the super project [group]), or a place to make one of. */
@Stable
class Where(repo: String, group: String) {
    var repo by mutableStateOf(repo)
    var group by mutableStateOf(group)
    var ask by mutableStateOf<PlaceAsk?>(null)
        private set
    /** What the host says of [ask]; null while it looks. */
    var found by mutableStateOf<CheckPlaceResponse?>(null)
    var error by mutableStateOf("")
    var open by mutableStateOf(false)

    val known: Boolean get() = repo.isNotEmpty() || group.isNotEmpty()
    /** Its search field has the keyboard. */
    var searching by mutableStateOf(false)

    /** A lead can start here: in a project the host has, or in a place it looked at and found nothing wrong with. */
    val ready: Boolean get() = known || checked && found.let { it != null && it.problem.isEmpty() && it.place.kind != PlaceKind.PLACE_KIND_UNSPECIFIED }

    fun pick(repo: String, group: String) { this.repo = repo; this.group = group; ask = null; found = null; error = ""; open = false }

    fun pick(next: PlaceAsk) { repo = ""; group = ""; ask = next; found = null; error = ""; open = false }

    /** A new project's private GitHub repo, on or off: the host looks again. */
    fun github(on: Boolean) { ask = ask?.copy(github = on); checked = false }

    /** Another folder name for a clone or a new project; what was found stays on screen until the host has looked again. */
    fun rename(name: String) { ask = ask?.copy(name = name); checked = false }

    /** A new project with no name and no message yet, so what the host would call it says nothing. */
    var unwritten by mutableStateOf(false)

    /** Whether [found] is about [ask] as it is now. */
    var checked by mutableStateOf(false)
}

/** Asks the host about the picked place, again when its name or (for a new project without one) the message changes. */
@Composable
fun FollowWhere(runtime: HostRuntime, where: Where, message: String) {
    val ask = where.ask
    val task = if (ask?.new == true && ask.name.isEmpty()) message.trim() else ""
    LaunchedEffect(runtime, ask, task) {
        if (ask == null) return@LaunchedEffect
        where.unwritten = ask.new && ask.name.isEmpty() && task.isEmpty()
        where.checked = false
        if (where.found != null) delay(500)
        try {
            val r = runtime.awaitApi().checkPlace(ask.path, ask.url, ask.name, task, github = ask.github)
            // A folder of a repo, or a URL cloned here already, is a project like any other.
            if (r.problem.isEmpty() && r.place.kind == PlaceKind.PLACE_KIND_REPO) where.pick(r.place.path, "") else { where.found = r; where.checked = true; where.error = "" }
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            where.found = null
            where.error = say(e)
        }
    }
}

/**
 * Where a draft starts: a project the host has, any folder of it, a repo of the user's on GitHub or by its URL, or a new
 * project. What is no project yet is looked at before anything is done, and what would happen is said under the field.
 * [reposOnly] offers the repos the host has and nothing it would have to make.
 */
@Composable
fun WhereField(runtime: HostRuntime, where: Where, known: List<KnownProject>, enabled: Boolean, reposOnly: Boolean, modifier: Modifier = Modifier) {
    val shape = RoundedCornerShape(18.dp)
    Column(modifier.fillMaxWidth().testTag("where")) {
        Text(t("Where?"), style = MaterialTheme.typography.titleSmall, fontWeight = FontWeight.Bold)
        Row(
            Modifier.padding(top = 8.dp).fillMaxWidth().heightIn(min = 64.dp).clip(shape).background(rail.field).border(1.dp, rail.fieldLine, shape).clickable(enabled) { where.open = !where.open }.padding(horizontal = 13.dp, vertical = 10.dp).testTag("where-field"),
            horizontalArrangement = Arrangement.spacedBy(13.dp), verticalAlignment = Alignment.CenterVertically,
        ) {
            val picked = known.firstOrNull { if (where.group.isNotEmpty()) it.group == where.group else where.repo.isNotEmpty() && it.repo == where.repo }
            val ask = where.ask
            val place = where.found?.place
            when {
                picked != null -> Tile(projectIcon(picked.icon), toneOf(picked.colour).color, rail.ink)
                ask == null && !where.known -> Tile(Lucide.FolderSearch)
                ask?.url?.isNotEmpty() == true -> Tile(Lucide.Github)
                ask?.new == true -> Tile(Lucide.FolderPlus)
                else -> Tile(Lucide.Folder)
            }
            Column(Modifier.weight(1f)) {
                val name = picked?.name ?: where.group.ifEmpty { where.repo.takeIf { it.isNotEmpty() }?.let(::repoName) } ?: if (ask?.new == true) t("New project") else place?.name?.takeUnless { it.isEmpty() } ?: ask?.let { it.name.ifEmpty { it.path.ifEmpty { it.url.ifEmpty { t("New project") } } } }
                Text(name ?: if (reposOnly) t("Pick a project") else t("Pick or add a project"), style = MaterialTheme.typography.titleSmall, fontWeight = if (name == null) FontWeight.Normal else FontWeight.Bold, color = if (name == null) MaterialTheme.colorScheme.onSurfaceVariant else Color.Unspecified, maxLines = 2, overflow = TextOverflow.Ellipsis)
                val line = if (place != null && ask?.new == true && where.unwritten) t("A new folder, named from your first message") else if (place != null) placeLine(place) else if (ask != null && where.error.isEmpty()) t("Checking") else if (picked == null) where.repo else if (picked.general) t("no project") else ""
                if (line.isNotEmpty()) Text(line, Modifier.testTag("where-line"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            Icon(Lucide.ChevronDown, null, Modifier.size(18.dp).rotate(if (where.open) 180f else 0f), tint = MaterialTheme.colorScheme.onSurfaceVariant)
        }
        AnimatedVisibility(where.open && enabled) { WhereList(runtime, where, known, reposOnly, Modifier.padding(top = 8.dp)) }
        if (!where.open) WhereNotes(where, enabled)
    }
}

@Composable
private fun Tile(icon: ImageVector, ground: Color = rail.agent, ink: Color = MaterialTheme.colorScheme.onSurface) {
    Box(Modifier.size(38.dp).background(ground, RoundedCornerShape(11.dp)), contentAlignment = Alignment.Center) { Icon(icon, null, Modifier.size(19.dp), tint = ink) }
}

/** The search and what it found: the host's projects at once, its other folders and GitHub's repos each when they answer. */
@Composable
private fun WhereList(runtime: HostRuntime, where: Where, known: List<KnownProject>, reposOnly: Boolean, modifier: Modifier) {
    var field by remember { mutableStateOf(TextFieldValue("")) }
    val query = field.text.trim()
    val finds = runtime.startsProjects
    var here by remember { mutableStateOf<ListPlacesResponse?>(null) }
    var github by remember { mutableStateOf<ListPlacesResponse?>(null) }
    val url = isRepoUrl(query)
    val path = isPath(query)
    LaunchedEffect(runtime, query) {
        if (url) return@LaunchedEffect
        if (here != null) delay(200)
        here = answer {
            if (finds) runtime.awaitApi().listPlaces(query, github = false)
            else ListPlacesResponse.newBuilder().addAllPlaces(runtime.awaitApi().listProjects().map { Place.newBuilder().setKind(PlaceKind.PLACE_KIND_REPO).setPath(it.path).setShownPath(it.path).setName(it.name.ifEmpty { repoName(it.path) }).build() }.filter { query.lowercase() in it.name.lowercase() }).build()
        }
    }
    LaunchedEffect(runtime, query) {
        if (url || path || !finds || reposOnly) return@LaunchedEffect
        if (github != null) delay(200)
        github = answer { runtime.awaitApi().listPlaces(query, github = true) }
    }
    val shape = RoundedCornerShape(18.dp)
    val mine = if (url || path) emptyList() else known.filter { query.lowercase() in it.name.lowercase() }
    val shownRepos = known.map { it.repo }.toSet()
    val places = if (url) emptyList() else here?.placesList.orEmpty().filter { (it.path !in shownRepos || path) && (!reposOnly || it.kind == PlaceKind.PLACE_KIND_REPO) }
    val remote = if (url || path || reposOnly) emptyList() else github?.placesList.orEmpty()
    val hostName = runtime.host?.name.orEmpty()
    LazyColumn(modifier.fillMaxWidth().heightIn(max = 460.dp).clip(shape).background(rail.field).border(1.dp, rail.fieldLine, shape).testTag("where-list"), contentPadding = androidx.compose.foundation.layout.PaddingValues(8.dp)) {
        item(key = "search") {
            TextField(
                field, { field = it }, Modifier.fillMaxWidth().onFocusChanged { where.searching = it.isFocused }.testTag("where-search"), singleLine = true, shape = RoundedCornerShape(12.dp), textStyle = MaterialTheme.typography.bodyLarge,
                placeholder = { Text(if (finds && !reposOnly) t("Search, or paste a GitHub link") else t("Search"), maxLines = 1, overflow = TextOverflow.Ellipsis) }, leadingIcon = { Icon(Lucide.Search, null, Modifier.size(18.dp)) },
                colors = TextFieldDefaults.colors(focusedContainerColor = MaterialTheme.colorScheme.background, unfocusedContainerColor = MaterialTheme.colorScheme.background, focusedIndicatorColor = Color.Transparent, unfocusedIndicatorColor = Color.Transparent),
            )
        }
        if (url && finds && !reposOnly) item(key = "url") { WhereRow(Lucide.Github, query, t("Clone"), tag = "where-url") { where.pick(PlaceAsk(url = query)) } }
        items(mine, key = { "k:${it.repo}:${it.group}" }) { p ->
            val tone = toneOf(p.colour)
            WhereRow(projectIcon(p.icon), p.name, if (p.general) t("no project") else if (p.hidden) t("hidden") else if (p.leads == 0) "" else tn("{n} lead", "{n} leads", p.leads), tone.color, rail.ink, tag = "where-${p.name}") { where.pick(if (p.group.isEmpty()) p.repo else "", p.group) }
        }
        if (mine.isNotEmpty() && (places.isNotEmpty() || remote.isNotEmpty())) item(key = "line-1") { Line() }
        items(places, key = { "h:${it.path}" }) { p ->
            WhereRow(Lucide.Folder, p.shownPath.ifEmpty { p.path }, if (path) "" else t("on {host}", "host" to hostName), tag = "where-place", more = if (path) ({ field = (p.shownPath + "/").let { TextFieldValue(it, TextRange(it.length)) } }) else null) { where.pick(PlaceAsk(path = p.path)) }
        }
        items(remote, key = { "g:${it.url}" }) { p -> WhereRow(Lucide.Github, if (p.owner.isEmpty()) p.name else "${p.owner}/${p.name}", "GitHub" /* lang:ok: proper noun */, tag = "where-github") { where.pick(PlaceAsk(url = p.url)) } }
        val waits = !url && (here == null || finds && !path && !reposOnly && github == null)
        if (waits) item(key = "waits") { SkeletonRows(t("Looking for projects"), Modifier.padding(horizontal = 12.dp, vertical = 14.dp), rows = 2) }
        listOf(here, github).forEachIndexed { i, r -> if (r != null && r.problem.isNotEmpty() && !url && !(i == 1 && path)) item(key = "problem-$i") { Text(r.problem, Modifier.padding(horizontal = 12.dp, vertical = 8.dp), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant) } }
        val trimmed = query.trimEnd('/')
        val exact = places.any { it.path == trimmed || it.shownPath == trimmed }
        val canNew = finds && !reposOnly && !url && (!path || here != null && !exact)
        if (canNew) {
            item(key = "line-2") { Line() }
            val label = if (query.isEmpty()) t("New project") else if (path) t("New project at {path}", "path" to query) else t("New project \"{name}\"", "name" to query)
            item(key = "new") { WhereRow(Lucide.Plus, label, "", rail.drawn, MaterialTheme.colorScheme.background, tag = "where-new") { where.pick(PlaceAsk(name = query)) } }
        } else if (!waits && !url && mine.isEmpty() && places.isEmpty()) item(key = "none") { Text(t("Nothing has that name."), Modifier.padding(horizontal = 12.dp, vertical = 14.dp), color = MaterialTheme.colorScheme.onSurfaceVariant) }
    }
}

/** A source's answer, or the reason it gave none as its problem line. */
private suspend fun answer(read: suspend () -> ListPlacesResponse): ListPlacesResponse =
    try { read() } catch (e: CancellationException) { throw e } catch (e: Exception) { ListPlacesResponse.newBuilder().setProblem(say(e)).build() }

@Composable
private fun Line() = HorizontalDivider(Modifier.padding(horizontal = 12.dp, vertical = 6.dp), color = rail.fieldLine)

/** One place; [more] (a folder being typed) goes on into it. */
@Composable
private fun WhereRow(icon: ImageVector, name: String, note: String, ground: Color = rail.agent, ink: Color = MaterialTheme.colorScheme.onSurface, tag: String, more: (() -> Unit)? = null, onClick: () -> Unit) {
    Row(
        Modifier.fillMaxWidth().heightIn(min = 56.dp).clip(RoundedCornerShape(12.dp)).clickable(onClick = onClick).padding(start = 12.dp, end = if (more == null) 12.dp else 0.dp, top = 8.dp, bottom = 8.dp).testTag(tag),
        horizontalArrangement = Arrangement.spacedBy(13.dp), verticalAlignment = Alignment.CenterVertically,
    ) {
        Tile(icon, ground, ink)
        Text(name, Modifier.weight(1f), style = MaterialTheme.typography.titleSmall, fontWeight = FontWeight.Bold, maxLines = 2, overflow = TextOverflow.Ellipsis)
        if (note.isNotEmpty()) Text(note, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        if (more != null) IconButton(more, Modifier.size(48.dp).testTag("where-into")) { Icon(Lucide.ChevronRight, t("Look in {name}", "name" to name), Modifier.size(18.dp)) }
    }
}

/** What the user must know of the picked place before a lead starts there: why it can't, whose it is, its name, its first commit. */
@Composable
private fun WhereNotes(where: Where, enabled: Boolean) {
    val ask = where.ask ?: return
    val found = where.found
    Column(Modifier.padding(top = 10.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
        val problem = where.error.ifEmpty { found?.problem.orEmpty() }
        if (problem.isNotEmpty()) Text(problem, Modifier.testTag("where-problem"), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.error)
        val place = found?.place
        if (place != null && place.kind == PlaceKind.PLACE_KIND_REMOTE && !place.yours) Text(
            if (place.owner.isEmpty()) t("This repo may not be yours. Its own rules and hooks load when the lead starts.") else t("This repo belongs to {owner}. Its own rules and hooks load when the lead starts.", "owner" to place.owner),
            Modifier.testTag("where-owner"), style = MaterialTheme.typography.bodyMedium, color = rail.needText,
        )
        if (ask.path.isEmpty()) OutlinedTextField(
            ask.name, { n -> where.rename(n) }, Modifier.fillMaxWidth().testTag("where-name"), enabled = enabled, singleLine = true, label = { Text(if (ask.new) t("Name or path") else t("Folder name")) },
            placeholder = { Text(if (where.unwritten && ask.new) t("From the task") else place?.name.orEmpty()) }, shape = RoundedCornerShape(14.dp),
        )
        val login = found?.githubLogin.orEmpty()
        if (ask.new && (login.isNotEmpty() || ask.github)) Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(12.dp)) {
            Column(Modifier.weight(1f)) {
                Text(t("Private GitHub repo"), style = MaterialTheme.typography.bodyMedium, fontWeight = FontWeight.SemiBold)
                Text(if (login.isNotEmpty()) t("Goes to {login} on GitHub", "login" to login) else t("GitHub's gh is not signed in on this computer"), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            Switch(checked = ask.github, onCheckedChange = { where.github(it) }, enabled = enabled, modifier = Modifier.testTag("where-github"))
        }
        if (found != null && found.hasFirstCommit()) FirstCommitNote(found)
    }
}

/** A folder without git gets a first commit, since a lead sees only what is committed: every file of it, and what stays out. */
@Composable
private fun FirstCommitNote(found: CheckPlaceResponse) {
    val c = found.firstCommit
    val context = LocalContext.current
    val shape = RoundedCornerShape(16.dp)
    Column(Modifier.fillMaxWidth().clip(shape).background(rail.field).padding(14.dp).testTag("first-commit"), verticalArrangement = Arrangement.spacedBy(6.dp)) {
        Text(
            tn(
                "This folder has no commit yet. The lead's start makes the first one, with {n} file ({size}).",
                "This folder has no commit yet. The lead's start makes the first one, with {n} files ({size}).",
                c.count,
                "size" to Formatter.formatShortFileSize(context, c.size),
            ),
            style = MaterialTheme.typography.bodyMedium,
        )
        LazyColumn(Modifier.fillMaxWidth().heightIn(max = 220.dp)) {
            if (c.leftOutCount > 0) item { Text(t("Stays out, and the lead won't see it"), Modifier.padding(top = 4.dp), style = MaterialTheme.typography.labelLarge, color = rail.needText) }
            items(c.leftOutList) { f -> FileLine(f, when (f.why) { "secret" -> t("looks like a secret"); "large" -> t("too large"); "repo" -> t("another repo"); else -> f.why }) }
            item { Text(t("In the commit"), Modifier.padding(top = 8.dp), style = MaterialTheme.typography.labelLarge) }
            items(c.filesList) { f -> FileLine(f, Formatter.formatShortFileSize(context, f.size)) }
            if (c.count > c.filesCount) item { Text(t("and {count} more", "count" to (c.count - c.filesCount)), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant) }
        }
    }
}

@Composable
private fun FileLine(f: FirstCommitFile, note: String) {
    Row(Modifier.fillMaxWidth().padding(vertical = 2.dp), horizontalArrangement = Arrangement.spacedBy(12.dp)) {
        Text(f.path, Modifier.weight(1f), style = MaterialTheme.typography.bodySmall)
        Text(note, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
    }
}
