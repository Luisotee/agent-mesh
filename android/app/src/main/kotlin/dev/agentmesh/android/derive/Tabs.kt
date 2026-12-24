package dev.agentmesh.android.derive

import dev.agentmesh.android.store.ActivityItem
import dev.agentmesh.android.store.toMillis
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentPhase
import dev.agentmesh.gen.agentmesh.v1.AgentRole
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.AgentWait
import dev.agentmesh.gen.agentmesh.v1.Run

/** One host's part of what the home screen is built from. */
data class HomeHost(
    val side: SidebarHost,
    /** What waits on the user there ([waitingFor]). */
    val waiting: List<Waiting>,
    val activity: List<ActivityItem>,
    val looks: Map<String, Look>,
    val shown: List<String>,
    /** How far its clock is ahead of ours (ms). */
    val skewMs: Long,
)

/** Who said the line under a lead's title, and what; [asks]: it is a question the user must answer. */
data class LeadLine(val who: String, val text: String, val asks: Boolean, /** By this device's clock. */ val atMs: Long)

/** A lead as the home screen lists it. */
data class LeadItem(
    val row: LeadRow,
    val line: LeadLine,
    /** Questions, plans and prompts of the lead or its agents that only the user answers. */
    val asks: Int,
    /** Something new to the user: the host's to say (its read marks), so never derived here. */
    val fresh: Boolean,
    /** Agents of the run at work, its lead left out. */
    val busy: Int,
    val agents: List<AgentItem>,
    /** Its ended agents, folded into "N done". */
    val done: List<AgentItem>,
) {
    val key: String get() = "${row.hostId}:${row.run.id}"
}

/** An agent under its lead; [depth] 0 is the lead's own. */
data class AgentItem(val agent: Agent, val depth: Int, val words: String, val asks: Boolean, val working: Boolean)

/** A section of a project's page: a super project has one for each of its repos. */
data class TabSection(val project: ProjectRow, val leads: List<LeadItem>, val also: List<LeadItem>, val earlier: List<LeadItem>)

/** A project's tab, or a super project's. */
data class ProjectTab(
    /** The same on every start: its host, then its folder or `group:<name>`. */
    val key: String,
    val hostId: String, val hostName: String, val up: Boolean,
    val name: String,
    /** Its folder; empty for a super project. */
    val repo: String,
    val group: String,
    val colour: Int, val icon: Int,
    val pinned: Boolean,
    val sections: List<TabSection>,
) {
    val leads: List<LeadItem> get() = sections.flatMap { it.leads }
    val asks: Int get() = leads.sumOf { it.asks }
    val working: Boolean get() = leads.any { it.busy > 0 || isWorking(it.row.leader) }
    val fresh: Boolean get() = leads.any { it.fresh }
}

fun isWorking(a: Agent?): Boolean = a?.state == AgentState.AGENT_STATE_WORKING || a?.state == AgentState.AGENT_STATE_STARTING

private fun ended(a: Agent) = a.state == AgentState.AGENT_STATE_EXITED || a.state == AgentState.AGENT_STATE_RETIRED

/** What an agent does, in a word or two, for its row. */
fun agentWords(a: Agent, wait: AgentWait?, asks: Boolean): String = when {
    asks || a.state == AgentState.AGENT_STATE_NEEDS_INPUT && a.parentId.isEmpty() -> "Needs you"
    a.state == AgentState.AGENT_STATE_STARTING -> "Starting"
    a.state == AgentState.AGENT_STATE_WORKING -> when {
        a.role == AgentRole.AGENT_ROLE_REVIEWER -> "Reviewing"
        a.role == AgentRole.AGENT_ROLE_RESEARCHER -> "Researching"
        a.role == AgentRole.AGENT_ROLE_ASKER -> "Reading"
        a.phase == AgentPhase.AGENT_PHASE_PLANNING -> "Planning"
        else -> "Building"
    }
    a.state == AgentState.AGENT_STATE_IDLE && wait == null -> "Idle"
    a.state == AgentState.AGENT_STATE_LIMITED -> "At a limit"
    a.state == AgentState.AGENT_STATE_ERROR -> "Failed"
    a.state == AgentState.AGENT_STATE_UNKNOWN -> "Quiet for a while"
    a.state == AgentState.AGENT_STATE_RETIRED -> "Retired"
    a.state == AgentState.AGENT_STATE_NEEDS_INPUT -> "Waiting for its lead"
    else -> statusSentence(a, wait)
}

/** What an ask says, on one line. */
fun askText(w: Waiting): String {
    val body = w.message?.body.orEmpty().lineSequence().map { it.trim().trimStart('#', '>', '-', '*').trim() }.firstOrNull { it.isNotEmpty() }.orEmpty().replace("**", "").replace("`", "")
    return when (w.kind) {
        WaitingKind.Plan -> "The plan is ready, say yes or change it"
        WaitingKind.Question -> body.ifEmpty { "Has a question" }
        WaitingKind.Input -> w.detail.ifEmpty { w.agent.stateDetail }.ifEmpty { "Stopped at a prompt" }
        WaitingKind.Pr -> "Pull request ${w.detail} is ready to merge"
        WaitingKind.Lead -> "Another lead asks to take this over"
    }
}

private fun leadItem(r: LeadRow, h: HomeHost, asksByRun: Map<String, List<Waiting>>): LeadItem {
    val asks = asksByRun[r.run.id].orEmpty()
    val asking = asks.mapTo(HashSet()) { it.agent.id }
    val leader = r.leader
    val waits = h.side.agentWaits
    fun item(a: Agent, depth: Int) = AgentItem(a, depth, agentWords(a, waits[a.id], a.id in asking), a.id in asking, isWorking(a) || worksInBackground(a, waits[a.id]))
    val live = ArrayList<AgentItem>()
    val done = r.ended.mapTo(ArrayList()) { item(it, 0) }
    fun put(a: Agent, depth: Int) { if (ended(a) && a.id !in asking && exitKind(a) != ExitKind.Failed) done.add(item(a, 0)) else live.add(item(a, depth)) }
    fun walk(rows: List<WorkerRow>, depth: Int) { for (w in rows) { put(w.agent, depth); w.helpers.forEach { put(it, depth + 1) }; walk(w.workers, depth + 1) } }
    walk(r.workers, 0)
    r.helpers.forEach { put(it, 0) }
    fun who(a: Agent?) = if (a == null || a.id == leader?.id) "Lead" else shortName(a)
    val first = asks.firstOrNull()
    val told = if (first != null) null else {
        val ids = (r.agents().map { it.id } + listOfNotNull(leader?.id)).toSet()
        h.activity.lastOrNull { it.notice.forUser && it.notice.agentId in ids && it.notice.body.isNotBlank() }
    }
    val busy = r.workersBusy(waits)
    val line = when {
        first != null -> LeadLine(who(first.agent), askText(first), true, (first.message?.createdAt?.toMillis() ?: first.agent.lastActivityMillis()) - h.skewMs)
        told != null && told.atMs >= (if (r.run.hasHeadlineAt()) r.run.headlineAt.toMillis() else 0L) ->
            LeadLine(who(h.side.agents[told.notice.agentId]), tidyDoorbell(told.notice.body).lineSequence().first(), false, told.atMs - h.skewMs)
        r.run.headline.isNotBlank() -> LeadLine("Lead", r.run.headline.lineSequence().first(), false, r.run.headlineAt.toMillis() - h.skewMs)
        // A working lead with nothing told: no time, its frames would change it several times a second.
        else -> LeadLine("", leader?.let { statusSentence(it, waits[it.id], busy) } ?: "No agent yet", false, if (isWorking(leader)) 0L else r.last - h.skewMs)
    }
    return LeadItem(r, line, asks.size, fresh = false, busy = live.count { it.working }, agents = live, done = done)
}

/** What needs the user first, the oldest ask first of those; then the latest word. */
val LeadOrder: Comparator<LeadItem> = compareBy<LeadItem> { if (it.asks > 0) 0 else 1 }.thenBy { if (it.fresh) 0 else 1 }.thenByDescending { if (it.line.atMs > 0) it.line.atMs else it.row.created }.thenBy { it.key }

/**
 * The tabs of every host: pinned projects first, then the newest run's, as [buildHosts] orders them. A project stays while a
 * run or a terminal lives in it, something of it waits, the user pinned it or keeps it in sight (`projects.shown`); the rest
 * are [HomeTabs.quiet]. A super project is one tab with a section for each repo.
 */
fun buildTabs(hosts: List<HomeHost>, pins: Map<String, List<String>>, hidden: Set<String>): HomeTabs {
    class Raw(val tab: ProjectTab, val seed: LookSeed, val quiet: Boolean)
    val raws = ArrayList<Raw>()
    val setups = LinkedHashMap<String, LeadItem>()
    val sections = buildHosts(hosts.map { it.side }, pins)
    for (sec in sections) {
        val h = hosts.first { it.side.hostId == sec.hostId }
        val asks = h.waiting.groupBy { it.run?.id ?: it.agent.runId }
        fun items(rows: List<LeadRow>) = rows.map { leadItem(it, h, asks) }
        fun section(p: ProjectRow) = TabSection(p, items(p.runs).sortedWith(LeadOrder), items(p.also), items(p.earlier))
        fun alive(p: ProjectRow) = p.runs.isNotEmpty() || p.shells.isNotEmpty() || p.also.isNotEmpty() || p.pinned || p.repo in h.shown
        sec.setup?.let { setups[sec.hostId] = leadItem(it, h, asks) }
        for (g in sec.groups) {
            val look = h.looks["group:${g.name}"] ?: Look()
            val all = listOfNotNull(g.own) + g.projects
            val key = projectKey(sec.hostId, "group:${g.name}")
            val tab = ProjectTab(key, sec.hostId, sec.hostName, sec.up, look.name.ifEmpty { g.name }, "", g.name, 0, 0, false, all.map(::section))
            raws.add(Raw(tab, LookSeed("${sec.hostId}:group:${g.name}", g.name, look.colour), all.none(::alive) || key in hidden && tab.asks == 0))
        }
        for (p in sec.projects) {
            val look = h.looks[p.repo] ?: Look()
            val tab = ProjectTab(p.key, sec.hostId, sec.hostName, sec.up, look.name.ifEmpty { p.name }, p.repo, "", 0, 0, p.pinned, listOf(section(p)))
            raws.add(Raw(tab, LookSeed(lookKey(sec.hostId, p.repo), repoName(p.repo), look.colour), !alive(p) || p.key in hidden && tab.asks == 0))
        }
        // Kept in sight on the host with no run ever here.
        for (repo in h.shown) if (raws.none { it.tab.key == projectKey(sec.hostId, repo) || it.tab.hostId == sec.hostId && it.tab.sections.any { s -> s.project.repo == repo } }) {
            val key = projectKey(sec.hostId, repo)
            val look = h.looks[repo] ?: Look()
            val p = ProjectRow(key, sec.hostId, sec.hostName, sec.up, repo, repoName(repo), emptyList(), emptyList(), emptyList(), 0, 0, 0, false)
            raws.add(Raw(ProjectTab(key, sec.hostId, sec.hostName, sec.up, look.name.ifEmpty { p.name }, repo, "", 0, 0, false, listOf(section(p))), LookSeed(lookKey(sec.hostId, repo), repoName(repo), look.colour), key in hidden))
        }
    }
    val looks = placeLooks(raws.filter { !it.quiet }.map { it.seed })
    val all = raws.map { r ->
        val (colour, icon) = looks[r.seed.key] ?: ((COLOUR_NAMES.indexOf(r.seed.colour).takeIf { it >= 0 } ?: preferredColour(r.seed.key)) to preferredIcon(r.seed.name))
        r.quiet to r.tab.copy(colour = colour, icon = icon)
    }
    val (pinned, rest) = all.filter { !it.first }.map { it.second }.partition { it.pinned }
    return HomeTabs(pinned + rest, all.filter { it.first }.map { it.second }, setups)
}

/** What a project's colour and icon follow: the desktop's key, so both apps pick alike. */
fun lookKey(hostId: String, repo: String) = "$hostId:$repo"

data class HomeTabs(val tabs: List<ProjectTab>, /** The projects with nothing going on, and the hidden ones. */ val quiet: List<ProjectTab>, /** Each host's Operator (its setup chat), by host id. */ val operators: Map<String, LeadItem>) {
    /** Every live lead with its project, those that need the user on top. */
    val leads: List<Pair<ProjectTab, LeadItem>> get() = tabs.flatMap { t -> t.leads.map { t to it } }.distinctBy { it.second.key }.sortedWith { a, b -> LeadOrder.compare(a.second, b.second) }

    /** The look of the project an agent works for: its run's lead's. */
    fun tabOf(hostId: String, run: Run?): ProjectTab? = run?.let { r -> (tabs + quiet).firstOrNull { t -> t.hostId == hostId && t.sections.any { s -> (s.leads + s.earlier).any { it.row.run.id == r.id } } } }
}

/** "02:01" today, "Yesterday", "Mon" within the week, else "3 Dec". */
fun shortWhen(atMs: Long, nowMs: Long, zone: java.time.ZoneId = java.time.ZoneId.systemDefault(), locale: java.util.Locale = java.util.Locale.getDefault()): String {
    if (atMs <= 0) return ""
    val at = java.time.Instant.ofEpochMilli(atMs).atZone(zone)
    val days = java.time.temporal.ChronoUnit.DAYS.between(at.toLocalDate(), java.time.Instant.ofEpochMilli(nowMs).atZone(zone).toLocalDate())
    val pattern = when { days <= 0 -> "HH:mm"; days == 1L -> return "Yesterday"; days < 7 -> "EEE"; else -> "d MMM" }
    return at.format(java.time.format.DateTimeFormatter.ofPattern(pattern, locale))
}
