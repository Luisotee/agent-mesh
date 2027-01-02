package dev.agentmesh.android.ui.home

import androidx.compose.ui.platform.LocalDensity
import androidx.compose.foundation.layout.FlowRow
import dev.agentmesh.android.ui.Menu
import dev.agentmesh.android.derive.hasFailed
import dev.agentmesh.android.derive.projectKey
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.Icon
import androidx.compose.material3.ListItem
import androidx.compose.material3.ListItemDefaults
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.compositionLocalOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.drawBehind
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Rect
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.Path
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.compositeOver
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.text.withStyle
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import dev.agentmesh.android.derive.AgentItem
import dev.agentmesh.android.derive.LeadItem
import dev.agentmesh.android.derive.ProjectTab
import dev.agentmesh.android.derive.agents
import dev.agentmesh.android.derive.effortLabel
import dev.agentmesh.android.derive.Act
import dev.agentmesh.android.derive.ActKind
import dev.agentmesh.android.derive.actOf
import dev.agentmesh.android.derive.isWorking
import dev.agentmesh.android.derive.stepOf
import dev.agentmesh.android.derive.leadWords
import dev.agentmesh.android.derive.modelName
import dev.agentmesh.android.derive.shortName
import dev.agentmesh.android.derive.shortWhen
import dev.agentmesh.android.notify.Tab
import dev.agentmesh.android.theme.Tone
import dev.agentmesh.android.ui.AgentAction
import dev.agentmesh.android.ui.AgentAvatar
import dev.agentmesh.android.ui.Lucide
import dev.agentmesh.android.ui.NeedCount
import dev.agentmesh.android.ui.VendorIcon
import dev.agentmesh.android.ui.copyToClipboard
import dev.agentmesh.android.ui.leadIconOf
import dev.agentmesh.android.ui.rail
import dev.agentmesh.android.ui.toneOf
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.RunStatus
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tn
import dev.agentmesh.android.lang.tr

/** Asks the root to confirm an action on the host it is given. */
val LocalAsk = compositionLocalOf<(String, AgentAction) -> Unit> { { _, _ -> } }

/** Every project's tab by `projectKey`: what an agent is coloured by, and named by where that is not the page's own project. */
val LocalProjects = compositionLocalOf<Map<String, ProjectTab>> { emptyMap() }

/** The agent on screen, `host to agent`: its row is marked on a wide window. */
val LocalOpenAgent = compositionLocalOf<Pair<String, String>?> { null }

/** "Opus 5.6 medium": what an agent runs on, for a row beside its vendor's mark. */
fun modelWords(a: Agent): String {
    val model = a.model.ifEmpty { a.observedModel }
    val effort = a.effort.ifEmpty { a.observedEffort }
    return listOf(modelName(a.kind, model, effort), effortLabel(effort).lowercase()).filter { it.isNotEmpty() }.joinToString(" ")
}

@Composable
fun ModelMark(a: Agent, modifier: Modifier = Modifier) {
    Row(modifier, verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(5.dp)) {
        VendorIcon(a.kind, a.model.ifEmpty { a.observedModel }, size = 12.dp)
        Text(modelWords(a), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
    }
}

private val ROW = RoundedCornerShape(22.dp)

/** The project an agent works in, which may be another than its lead's; null for a super project's own lead. */
@Composable
fun projectOf(hostId: String, a: Agent): ProjectTab? = LocalProjects.current[projectKey(hostId, a.repo)]

@Composable
private fun rowColors(ground: Color = Color.Transparent) = ListItemDefaults.colors(containerColor = ground)

@Composable
fun LeadAvatar(l: LeadItem, tone: Tone, modifier: Modifier = Modifier, waits: Map<String, dev.agentmesh.gen.agentmesh.v1.AgentWait> = emptyMap()) {
    val a = l.row.leader
    val projects = LocalProjects.current
    val parts = if (l.across.isEmpty()) emptyList() else l.agents.mapNotNull { projects[projectKey(l.row.hostId, it.agent.repo)]?.colour }.distinct().map { toneOf(it).color }
    AgentAvatar(
        // The same sign as the desktop and web: it asks while anything of its team waits for the user.
        if (a == null) Act.Done else actOf(a, waits[a.id], asks = l.asks > 0, busy = l.busy > 0), tone, modifier, size = 50.dp, lead = leadIconOf(l.row.run.id), parts = parts,
    )
}

/** A lead in the Leads tab: its title, what it or an agent of it last said to the user, and its project. */
@Composable
fun LeadLineRow(l: LeadItem, tab: ProjectTab, many: Boolean, canAct: Boolean, now: Long, a: HomeActions) {
    val tone = toneOf(tab.colour)
    val r = rail
    val loud = l.asks > 0 || l.fresh
    val open = LocalOpenAgent.current == l.row.hostId to l.row.leader?.id.orEmpty()
    WithMenu({ d -> LeadMenu(l, canAct, a, d) }) { openMenu ->
        ListItem(
            onClick = { l.row.leader?.let { a.openAgent(l.row.hostId, it.id, Tab.Chat) } ?: openMenu() }, onLongClick = openMenu, onLongClickLabel = t("Menu"),
            modifier = Modifier.fillMaxWidth().testTag("lead-row"), shapes = ListItemDefaults.shapes(shape = ROW), colors = rowColors(if (open) r.sunk else Color.Transparent),
            contentPadding = PaddingValues(start = 18.dp, top = 11.dp, end = 16.dp, bottom = 11.dp), verticalAlignment = Alignment.CenterVertically,
            leadingContent = { LeadAvatar(l, tone) },
            supportingContent = {
                Column(verticalArrangement = Arrangement.spacedBy(3.dp)) {
                    Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        LineText(l, Modifier.weight(1f))
                        if (l.asks > 0) NeedCount(l.asks) else if (l.fresh) Box(Modifier.padding(horizontal = 6.dp).size(11.dp).background(r.drawn, CircleShape).semantics { contentDescription = t("New") })
                    }
                    Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                        Row(Modifier.weight(1f), horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                            Text(if (many) t("{project} on {host}", "project" to tab.name, "host" to tab.hostName) else tab.name, Modifier.weight(1f, fill = false), style = MaterialTheme.typography.labelMedium, fontWeight = FontWeight.SemiBold, color = tone.color, maxLines = 1, overflow = TextOverflow.Ellipsis)
                            val words = busyWords(l)
                            if (words.isNotEmpty()) Text(words, style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1)
                        }
                        l.row.leader?.let { LeadSaid(it.id) }
                    }
                }
            },
        ) {
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalAlignment = Alignment.CenterVertically) {
                Text(l.row.title, Modifier.weight(1f), style = MaterialTheme.typography.titleMedium, fontWeight = if (loud || l.busy > 0 || isWorking(l.row.leader)) FontWeight.Bold else FontWeight.SemiBold, maxLines = 2, overflow = TextOverflow.Ellipsis)
                Text(shortWhen(l.line.atMs, now), style = MaterialTheme.typography.labelMedium, fontWeight = FontWeight.SemiBold, color = if (l.asks > 0) r.needText else MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1)
            }
        }
    }
}

@Composable
private fun LineText(l: LeadItem, modifier: Modifier) {
    val quiet = MaterialTheme.colorScheme.onSurfaceVariant
    val strong = MaterialTheme.colorScheme.onSurface
    val loud = l.asks > 0 || l.fresh
    val who = if (l.asks > 0) rail.needText else quiet
    Text(
        buildAnnotatedString {
            if (l.line.who.isNotEmpty()) withStyle(SpanStyle(color = who, fontWeight = FontWeight.SemiBold)) { append("${if (l.line.who == "Lead") tr(l.line.who) else l.line.who}: ") }
            append(l.line.text)
        },
        modifier, style = MaterialTheme.typography.bodyMedium.copy(fontSize = 14.5.sp), color = if (loud) strong else quiet, maxLines = if (LocalDensity.current.fontScale > 1.3f) 2 else 1, overflow = TextOverflow.Ellipsis,
    )
}

private fun busyWords(l: LeadItem): String {
    val waiting = l.agents.count { it.asks }
    return when {
        l.busy > 0 -> tn("{n} agent at work", "{n} agents at work", l.busy)
        waiting > 0 -> tn("{n} agent waiting", "{n} agents waiting", waiting)
        l.row.ledBy != null -> t("Led by {name}", "name" to shortName(l.row.ledBy))
        l.row.leader?.let(::hasFailed) == true -> t("Failed")
        l.row.withoutLead -> t("No lead")
        else -> ""
    }
}

/** A lead on its project's page: a card its agents hang from. */
@Composable
fun LeadCard(l: LeadItem, tone: Tone, canAct: Boolean, a: HomeActions, waits: Map<String, dev.agentmesh.gen.agentmesh.v1.AgentWait>) {
    val r = rail
    val lead = l.row.leader
    val open = LocalOpenAgent.current == l.row.hostId to lead?.id.orEmpty()
    WithMenu({ d -> LeadMenu(l, canAct, a, d) }) { openMenu ->
        ListItem(
            onClick = { lead?.let { a.openAgent(l.row.hostId, it.id, Tab.Chat) } ?: openMenu() }, onLongClick = openMenu, onLongClickLabel = t("Menu"),
            modifier = Modifier.fillMaxWidth().testTag("lead-card"), shapes = ListItemDefaults.shapes(shape = ROW),
            colors = rowColors(if (open || l.agents.isNotEmpty() || l.done.isNotEmpty() && isWorking(lead)) r.sunk else Color.Transparent),
            contentPadding = PaddingValues(start = 16.dp, top = 14.dp, end = 14.dp, bottom = 14.dp), verticalAlignment = Alignment.CenterVertically,
            leadingContent = { LeadAvatar(l, lead?.let { projectOf(l.row.hostId, it) }?.let { toneOf(it.colour) } ?: tone, waits = waits) },
            trailingContent = if (l.asks > l.agents.count { it.asks } || l.fresh) ({ if (l.asks > 0) NeedCount(l.asks) else Box(Modifier.size(11.dp).background(r.drawn, CircleShape).semantics { contentDescription = t("New") }) }) else null,
            supportingContent = {
                Column(verticalArrangement = Arrangement.spacedBy(3.dp)) {
                    val own = l.line.asks && l.line.who == "Lead"
                    Text(
                        if (own) l.line.text else l.row.ledBy?.let { t("Led by {name}", "name" to shortName(it)) } ?: if (l.row.withoutLead && lead?.let(::hasFailed) != true) t("No lead") else lead?.let { leadWords(it, waits[it.id], l.busy, l.who) } ?: t("No agent yet"),
                        style = MaterialTheme.typography.bodyMedium, color = if (own) r.needText else MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 2, overflow = TextOverflow.Ellipsis,
                    )
                    if (lead != null) Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                        ModelMark(lead, Modifier.weight(1f))
                        LeadSaid(lead.id)
                    }
                }
            },
        ) { Text(l.row.title, style = MaterialTheme.typography.titleMedium, maxLines = 2, overflow = TextOverflow.Ellipsis) }
    }
}

/** The line of the tree down the left of a lead's agents, with a bend to each. */
@Composable
private fun Modifier.branch(tone: Tone, last: Boolean, depth: Int = 0): Modifier {
    val color = tone.color.copy(alpha = 0.55f).compositeOver(tone.tint)
    return drawBehind {
        val w = 2.dp.toPx()
        val x = TRUNK.toPx()
        val turn = 12.dp.toPx()
        val mid = size.height / 2
        if (!last) drawLine(color, Offset(x, 0f), Offset(x, size.height), w)
        val path = Path().apply {
            moveTo(x, 0f)
            lineTo(x, mid - turn)
            arcTo(Rect(Offset(x, mid - 2 * turn), Size(2 * turn, 2 * turn)), 180f, -90f, false)
            lineTo(x + (ARM + DEEPER * depth).toPx(), mid)
        }
        drawPath(path, color, style = Stroke(w, cap = StrokeCap.Round))
    }
}

/** An agent under its lead. */
@Composable
fun AgentTreeRow(hostId: String, item: AgentItem, tone: Tone, last: Boolean, canAct: Boolean, a: HomeActions, tree: Boolean = true, /** The project it is listed under: a row says its own when it is another. */ here: String = "") {
    val agent = item.agent
    val r = rail
    val open = LocalOpenAgent.current == hostId to agent.id
    val project = projectOf(hostId, agent)
    val own = project?.let { toneOf(it.colour) } ?: tone
    Box(if (tree) Modifier.branch(tone, last, item.depth.coerceAtMost(3)) else Modifier) {
        WithMenu({ d -> AgentMenu(hostId, agent, canAct, a, d) }) { openMenu ->
            ListItem(
                onClick = { a.openAgent(hostId, agent.id, Tab.Chat) }, onLongClick = openMenu, onLongClickLabel = t("Menu"),
                modifier = Modifier.padding(start = ((if (tree) 64 else 0) + 24 * item.depth.coerceAtMost(3)).dp).fillMaxWidth().testTag("agent-row"),
                shapes = ListItemDefaults.shapes(shape = ROW), colors = rowColors(if (open) r.sunk else Color.Transparent),
                contentPadding = PaddingValues(start = if (tree) 10.dp else 16.dp, top = 9.dp, end = 10.dp, bottom = 9.dp), verticalAlignment = Alignment.CenterVertically,
                leadingContent = { AgentAvatar(item.act, own, size = 40.dp, step = stepOf(agent)) },
                supportingContent = {
                    // Large text puts the model on a line of its own.
                    FlowRow(horizontalArrangement = Arrangement.spacedBy(9.dp), itemVerticalAlignment = Alignment.CenterVertically) {
                        if (project != null && agent.repo != here) Text(project.name, style = MaterialTheme.typography.bodySmall, fontWeight = FontWeight.SemiBold, color = own.color, maxLines = 1)
                        val works = item.act.kind == ActKind.Work
                        Text(item.words, style = MaterialTheme.typography.bodySmall, fontWeight = if (works || item.asks) FontWeight.SemiBold else null, color = if (item.asks) r.needText else if (works) MaterialTheme.colorScheme.onSurface else MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                        ModelMark(agent)
                    }
                },
            ) { Text(shortName(agent), style = MaterialTheme.typography.titleSmall, fontWeight = FontWeight.SemiBold, maxLines = 2, overflow = TextOverflow.Ellipsis) }
        }
    }
}

/** A quiet row that opens and folds what is under it ("9 done", "Earlier"). */
@Composable
fun FoldRow(text: String, open: Boolean, onToggle: () -> Unit, modifier: Modifier = Modifier, tone: Tone? = null) {
    Box(if (tone != null) Modifier.branch(tone, last = true) else Modifier) {
        Row(
            modifier.padding(start = if (tone != null) 64.dp else 0.dp).fillMaxWidth().heightIn(min = 48.dp)
                .clip(ROW).toggleable(open, role = androidx.compose.ui.semantics.Role.Button) { onToggle() }.padding(horizontal = 10.dp),
            verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Icon(if (open) Lucide.ChevronDown else Lucide.ChevronRight, null, Modifier.size(16.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant)
            Text(text, style = MaterialTheme.typography.titleSmall, fontWeight = FontWeight.Medium, color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
    }
}

/** [content] with a menu that a long press (or the row's own button) opens. */
@Composable
fun WithMenu(menu: @Composable (dismiss: () -> Unit) -> Unit, modifier: Modifier = Modifier, content: @Composable (open: () -> Unit) -> Unit) {
    var open by remember { mutableStateOf(false) }
    Box(modifier) {
        content { open = true }
        Menu(open, { open = false }) { menu { open = false } }
    }
}

@Composable
fun MenuItem(text: String, icon: androidx.compose.ui.graphics.vector.ImageVector? = null, enabled: Boolean = true, tag: String = "", note: String = "", onClick: () -> Unit) {
    DropdownMenuItem(
        text = {
            Column {
                Text(text)
                if (note.isNotEmpty()) Text(note, style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
        },
        leadingIcon = icon?.let { { Icon(it, null, Modifier.size(18.dp)) } }, enabled = enabled, onClick = onClick, modifier = Modifier.testTag(tag),
    )
}

/** What a run can do, and what its lead can. A read-only device sees only what reads. */
@Composable
fun LeadMenu(l: LeadItem, canAct: Boolean, a: HomeActions, dismiss: () -> Unit) {
    val r = l.row
    val ask = LocalAsk.current
    val lead = r.leader
    val open = r.run.status == RunStatus.RUN_STATUS_OPEN
    fun act(action: AgentAction) { dismiss(); ask(r.hostId, action) }
    if (canAct) {
        MenuItem(t("Add an agent"), Lucide.Plus, enabled = open, tag = "menu-add-agent") { dismiss(); a.addAgent(r.hostId, r.run.id) }
        MenuItem(t("Rename…"), Lucide.Pencil, tag = "menu-rename-run") { act(AgentAction.RenameRun(r.run.id, r.run.title.ifEmpty { r.title })) }
        if (open && !r.run.setup && lead != null) {
            if (r.ledBy != null) MenuItem(t("Give back to {name}…", "name" to (r.lead?.let(::shortName) ?: t("its own lead"))), Lucide.Users, tag = "menu-give-back") { act(AgentAction.GiveBack(r.run.id, r.title, r.lead?.let(::shortName) ?: t("Its own lead"))) }
            MenuItem(t("Hand over to…"), Lucide.Users, tag = "menu-hand-over") { act(AgentAction.HandOver(r.run.id, r.title)) }
        }
        MenuItem(t("Stop the run…"), Lucide.CircleStop, enabled = open, tag = "menu-stop-run") { act(AgentAction.StopRun(r.run.id, r.title)) }
        // The host counts a reopen that is on its way as a process: it refuses to delete the run.
        if (r.earlier) MenuItem(t("Delete the run…"), Lucide.Trash, enabled = (listOfNotNull(lead) + r.agents()).none { it.hasPendingReopen() }, tag = "menu-delete-run") { act(AgentAction.DeleteRun(r.run.id, r.title)) }
    }
    if (lead != null && (r.ledBy == null || r.withoutLead)) AgentMenu(r.hostId, lead, canAct, a, dismiss)
}

/** What an agent's row offers when held down; what ends it asks first. */
@Composable
fun AgentMenu(hostId: String, agent: Agent, canAct: Boolean, a: HomeActions, dismiss: () -> Unit) {
    val ask = LocalAsk.current
    val context = LocalContext.current
    val live = agent.state != AgentState.AGENT_STATE_EXITED && agent.state != AgentState.AGENT_STATE_RETIRED
    fun act(action: AgentAction) { dismiss(); ask(hostId, action) }
    if (canAct) {
        MenuItem(t("Terminal"), Lucide.SquareTerminal, enabled = live && (agent.terminalId.isNotEmpty() || agent.state == AgentState.AGENT_STATE_IDLE && agent.adoptedPid == 0), tag = "menu-terminal") { dismiss(); a.openAgent(hostId, agent.id, Tab.Terminal) }
        if (live) {
            if (agent.adoptedPid == 0) MenuItem(t("Shut down…"), Lucide.Square, tag = "menu-stop-agent") { act(AgentAction.StopAgent(agent.id, shortName(agent))) }
            MenuItem(t("Retire…"), Lucide.Moon, tag = "menu-retire-agent") { act(AgentAction.RetireAgent(agent.id, shortName(agent))) }
        } else MenuItem(t("Resume…"), Lucide.Play, tag = "menu-resume-agent") { act(AgentAction.ResumeAgent(agent.id, shortName(agent))) }
    }
    if (agent.worktree.isNotEmpty()) MenuItem(t("Copy the worktree path"), Lucide.Copy, tag = "menu-copy-worktree") { dismiss(); copyToClipboard(context, agent.worktree, t("path")) }
}
