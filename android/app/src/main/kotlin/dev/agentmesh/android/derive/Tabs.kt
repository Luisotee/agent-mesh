package dev.agentmesh.android.derive

import dev.agentmesh.android.lang.en
import dev.agentmesh.android.lang.bestDatePattern
import dev.agentmesh.android.lang.languageLocale
import dev.agentmesh.android.lang.t

import dev.agentmesh.android.store.ActivityItem
import dev.agentmesh.android.store.toMillis
import dev.agentmesh.android.lang.tn
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.AgentWait
import dev.agentmesh.gen.agentmesh.v1.AgentWaitKind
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
    /** Something new to the user that none of their devices has read: the host's to say (`Run.news_seq` over `read_seq`). */
    val fresh: Boolean,
    /** Agents of the run at work, its lead left out. */
    val busy: Int,
    val agents: List<AgentItem>,
    /** Its ended agents, folded into "N done". */
    val done: List<AgentItem>,
    /** What its lead waits on while it is idle, and what the agent it waits on is called. */
    val wait: AgentWait? = null,
    val who: String = "",
    /** The super project it is the lead of, by its shown name; empty for a repo's own lead. */
    val across: String = "",
) {
    val key: String get() = "${row.hostId}:${row.run.id}"
}

/** An agent under its lead; [depth] 0 is the lead's own. */
data class AgentItem(val agent: Agent, val depth: Int, val words: String, val asks: Boolean, val working: Boolean, val act: Act)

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
    /** The super project whose frame a repo's tab stands in, by its shown name. */
    val within: String = "",
    /** A folded super project's repos, each as its own tab would be. */
    val inside: List<ProjectTab> = emptyList(),
    /** What runs in an open super project's repos, for its page to show while it has no lead of its own. */
    val below: List<TabSection> = emptyList(),
    /** General, the place for work of no project. */
    val general: Boolean = false,
) {
    val leads: List<LeadItem> get() = sections.flatMap { it.leads }
    val asks: Int get() = leads.sumOf { it.asks }
    /** Its leads by key, as its tile shows them. */
    val marks: List<Pair<String, LeadMark>> get() = leads.map { it.key to leadMark(it) }.sortedBy { it.second }
    val fresh: Boolean get() = leads.any { it.fresh }
}

fun isWorking(a: Agent?): Boolean = a?.state == AgentState.AGENT_STATE_WORKING || a?.state == AgentState.AGENT_STATE_STARTING

/** Folded under "N done, N failed": it ended, isn't about to be brought back, and asks nothing. */
fun isDone(a: Agent, asks: Boolean): Boolean = ended(a) && !comesBack(a) && !asks

private fun ended(a: Agent) = a.state == AgentState.AGENT_STATE_EXITED || a.state == AgentState.AGENT_STATE_RETIRED

/** What an agent does, in a word or two, for its row. */
fun agentWords(a: Agent, wait: AgentWait?, asks: Boolean, who: String = wait?.from.orEmpty()): String = when {
    asks || a.state == AgentState.AGENT_STATE_NEEDS_INPUT && a.parentId.isEmpty() -> t("Needs you")
    a.state == AgentState.AGENT_STATE_STARTING || comesBack(a) -> t("Starting")
    // Of no kind: what it waits on is not known yet, and it keeps the word of its turn.
    a.state == AgentState.AGENT_STATE_WORKING || a.state == AgentState.AGENT_STATE_IDLE && wait?.kind == AgentWaitKind.AGENT_WAIT_KIND_UNSPECIFIED -> when (workOf(a)) {
        Act.Review -> t("Reviewing")
        Act.Research -> t("Researching")
        Act.Answer -> t("Reading")
        Act.Plan -> t("Planning")
        Act.Fix -> t("Fixing")
        Act.Check -> t("Checks")
        else -> t("Building")
    }
    a.state == AgentState.AGENT_STATE_LIMITED -> t("At a limit")
    a.state == AgentState.AGENT_STATE_ERROR -> t("Failed")
    a.state == AgentState.AGENT_STATE_UNKNOWN -> t("Quiet for a while")
    ended(a) && a.executorId.isNotEmpty() -> t("Planned")
    a.state == AgentState.AGENT_STATE_RETIRED -> t("Retired")
    a.state == AgentState.AGENT_STATE_NEEDS_INPUT -> t("Waiting for its lead")
    // Idle: the few words of the desktop's `doing`; its chat's head has the whole sentence.
    a.state == AgentState.AGENT_STATE_IDLE -> when (wait?.kind) {
        AgentWaitKind.AGENT_WAIT_KIND_DIALOG -> t("Needs you")
        AgentWaitKind.AGENT_WAIT_KIND_BACKGROUND -> t("Waiting on a background job")
        AgentWaitKind.AGENT_WAIT_KIND_DECLARED -> t("Waiting")
        AgentWaitKind.AGENT_WAIT_KIND_ANSWER -> when {
            wait.from == "user" -> t("Waiting on you")
            who.isEmpty() -> t("Waiting for an answer")
            wait.fromId == a.parentId -> t("Waiting on the lead")
            else -> t("Waiting on {agent}", "agent" to who)
        }
        AgentWaitKind.AGENT_WAIT_KIND_ASK -> t("Waiting for an answer")
        AgentWaitKind.AGENT_WAIT_KIND_AGENTS -> if (wait.count <= 1 && who.isNotEmpty()) t("Waiting on {agent}", "agent" to who) else tn("Waiting on {n} agent", "Waiting on {n} agents", maxOf(1, wait.count))
        AgentWaitKind.AGENT_WAIT_KIND_SUBAGENT -> t("Waiting on a subagent")
        AgentWaitKind.AGENT_WAIT_KIND_QUEUED -> t("Waiting in a queue")
        AgentWaitKind.AGENT_WAIT_KIND_NEXT_TASK -> t("Next task queued")
        AgentWaitKind.AGENT_WAIT_KIND_CONTINUING -> t("Continuing")
        AgentWaitKind.AGENT_WAIT_KIND_NO_REPORT -> t("No report yet")
        AgentWaitKind.AGENT_WAIT_KIND_PROMISE -> if (who.isNotEmpty()) t("Waiting on {agent}", "agent" to who) else t("Waiting on another agent")
        AgentWaitKind.AGENT_WAIT_KIND_REPORTED -> t("Finished")
        else -> t("Idle")
    }
    else -> statusSentence(a)
}

/** What a lead does, for its row: a sentence, or a word once it is over. */
fun leadWords(a: Agent, wait: AgentWait?, busy: Int, who: String): String = if (ended(a)) agentWords(a, null, asks = false) else statusSentence(a, wait, busy, who)

/** What an ask says, on one line. */
fun askText(w: Waiting): String {
    val body = w.message?.body.orEmpty().lineSequence().map { it.trim().trimStart('#', '>', '-', '*').trim() }.firstOrNull { it.isNotEmpty() }.orEmpty().replace("**", "").replace("`", "")
    return when (w.kind) {
        WaitingKind.Plan -> t("The plan is ready, say yes or change it")
        WaitingKind.Question -> body.ifEmpty { t("Has a question") }
        WaitingKind.Input -> w.detail.ifEmpty { w.agent.stateDetail }.ifEmpty { t("Stopped at a prompt") }
        WaitingKind.Pr -> t("Pull request {pr} is ready to merge", "pr" to w.detail)
        WaitingKind.Lead -> t("Another lead asks to take this over")
    }
}

/** The notices whose words are an agent's own; the others are the host's, about its state, which a row shows already. */
private val SPOKEN = setOf("question", "plan", "notify", "report", "answered")

private fun leadItem(r: LeadRow, h: HomeHost, asksByRun: Map<String, List<Waiting>>): LeadItem {
    val asks = asksByRun[r.run.id].orEmpty()
    val asking = asks.mapTo(HashSet()) { it.agent.id }
    val leader = r.leader
    val waits = h.side.agentWaits
    val wait = leader?.let { waits[it.id] }
    val who = whoOf(wait, h.side.agents, h.side.runs)
    fun item(a: Agent, depth: Int) = AgentItem(a, depth, agentWords(a, waits[a.id], a.id in asking, whoOf(waits[a.id], h.side.agents, h.side.runs)), a.id in asking, isWorking(a) || comesBack(a) || worksInBackground(a, waits[a.id]), actOf(a, waits[a.id], a.id in asking))
    val live = ArrayList<AgentItem>()
    val done = r.ended.mapTo(ArrayList()) { item(it, 0) }
    fun put(a: Agent, depth: Int) { if (isDone(a, a.id in asking)) done.add(item(a, 0)) else live.add(item(a, depth)) }
    fun walk(rows: List<WorkerRow>, depth: Int) { for (w in rows) { put(w.agent, depth); w.helpers.forEach { put(it, depth + 1) }; walk(w.workers, depth + 1) } }
    walk(r.workers, 0)
    r.helpers.forEach { put(it, 0) }
    fun who(a: Agent?) = if (a == null || a.id == leader?.id) en("Lead") else shortName(a)
    val first = asks.firstOrNull()
    val told = if (first != null) null else {
        val ids = (r.agents().map { it.id } + listOfNotNull(leader?.id)).toSet()
        h.activity.lastOrNull { it.notice.forUser && it.notice.kind in SPOKEN && it.notice.tab != "terminal" && it.notice.agentId in ids && it.notice.body.isNotBlank() }
    }
    val busy = r.workersBusy(waits)
    val last = leader?.let { h.side.leadLastMessages[it.id] }
    val headlineAt = if (r.run.hasHeadlineAt()) r.run.headlineAt.toMillis() else 0L
    val line = when {
        first != null -> LeadLine(who(first.agent), askText(first), true, (first.message?.createdAt?.toMillis() ?: first.agent.lastActivityMillis()) - h.skewMs)
        // A declared wait with a deadline outranks the last chat line, as on the desktop.
        leader != null && wait != null && leader.state == AgentState.AGENT_STATE_IDLE &&
            wait.kind == AgentWaitKind.AGENT_WAIT_KIND_DECLARED && wait.hasUntil() && wait.until.toMillis() > System.currentTimeMillis() ->
            LeadLine("", leadWords(leader, wait, busy, who), false, r.last - h.skewMs)
        last != null && last.hasAt() && last.at.toMillis() >= headlineAt && (told == null || last.at.toMillis() >= told.atMs) ->
            LeadLine(if (last.fromUser) en("You") else en("Lead"), last.line, false, last.at.toMillis() - h.skewMs)
        told != null && told.atMs >= headlineAt ->
            LeadLine(who(h.side.agents[told.notice.agentId]), tidyDoorbell(told.notice.body).lineSequence().first(), false, told.atMs - h.skewMs)
        r.run.headline.isNotBlank() -> LeadLine(en("Lead"), r.run.headline.lineSequence().first(), false, r.run.headlineAt.toMillis() - h.skewMs)
        // A working lead with nothing told: no time, its frames would change it several times a second.
        else -> LeadLine("", leader?.let { leadWords(it, wait, busy, who) } ?: t("No agent yet"), false, if (isWorking(leader) || leader?.let(::comesBack) == true) 0L else r.last - h.skewMs)
    }
    return LeadItem(r, line, asks.size, fresh = r.run.newsSeq > r.run.readSeq, busy = live.count { it.working && waits[it.agent.id]?.reported != true }, agents = live.distinctBy { it.agent.id }, done = done.distinctBy { it.agent.id }, wait = wait, who = who)
}

/** What needs the user first, then by when the user last wrote to its lead (its start when they have not). */
val LeadOrder: Comparator<LeadItem> = compareBy<LeadItem> { if (it.asks > 0) 0 else 1 }.thenByDescending { maxOf(it.row.wrote, it.row.created) }.thenBy { it.key }

/**
 * The tabs of every host: each one's General first, then pinned projects, then the newest run's, as [buildHosts] orders them. A project stays while a
 * run or a terminal lives in it, something of it waits, the user pinned it or keeps it in sight (`projects.shown`); the rest
 * are [HomeTabs.quiet]. A super project is a frame: its own tab, with the leads across its repos, then a tab for each repo.
 * Folded ([folds] by key; without a word of the user's, one of more than [FRAME] repos is), it is one tab with a section for
 * each repo.
 */
fun buildTabs(hosts: List<HomeHost>, pins: Map<String, List<String>>, hidden: Set<String>, folds: Map<String, Boolean> = emptyMap()): HomeTabs {
    class Raw(val tab: ProjectTab, val seed: LookSeed, val quiet: Boolean, /** A super project's repos: they stay beside it whatever they do. */ val repos: List<Raw> = emptyList())
    val raws = ArrayList<Raw>()
    val setups = LinkedHashMap<String, LeadItem>()
    val sections = buildHosts(hosts.map { it.side }, pins)
    for (sec in sections) {
        val h = hosts.first { it.side.hostId == sec.hostId }
        val asks = h.waiting.groupBy { it.run?.id ?: it.agent.runId }
        fun items(rows: List<LeadRow>) = rows.map { leadItem(it, h, asks) }
        fun section(p: ProjectRow) = TabSection(p, items(p.runs).sortedWith(LeadOrder), items(p.also), items(p.earlier))
        fun raw(p: ProjectRow, within: String, quiet: Boolean): Raw {
            val look = h.looks[p.repo] ?: Look()
            return Raw(ProjectTab(p.key, sec.hostId, sec.hostName, sec.up, if (p.general) p.name else look.name.ifEmpty { p.name }, p.repo, "", 0, 0, p.pinned, listOf(section(p)), within, general = p.general), LookSeed(p.key, p.repo, repoName(p.repo), look.colour), quiet)
        }
        fun alive(p: ProjectRow) = p.runs.isNotEmpty() || p.shells.isNotEmpty() || p.also.isNotEmpty() || p.pinned || p.repo in h.shown
        sec.setup?.let { setups[sec.hostId] = leadItem(it, h, asks) }
        for (g in sec.groups) {
            val look = h.looks["group:${g.name}"] ?: Look()
            val name = look.name.ifEmpty { g.name }
            val all = listOfNotNull(g.own) + g.projects
            val key = projectKey(sec.hostId, "group:${g.name}")
            // Its own leads, marked as such where they show again: on the page of each repo they work in.
            val mine = g.own?.runs.orEmpty().mapTo(HashSet()) { it.run.id }
            fun mark(l: LeadItem) = if (l.row.run.id in mine) l.copy(across = name) else l
            val own = listOfNotNull(g.own).map { p -> section(p).let { s -> s.copy(leads = s.leads.map(::mark), earlier = s.earlier.map { it.copy(across = name) }) } }
            val tab = ProjectTab(key, sec.hostId, sec.hostName, sec.up, name, "", g.name, 0, 0, false, own)
            val repos = g.projects.map { p -> raw(p, name, false).let { r -> Raw(r.tab.copy(sections = r.tab.sections.map { s -> s.copy(also = s.also.map(::mark)) }), r.seed, false) } }
            val asks = tab.asks + repos.sumOf { it.tab.asks }
            raws.add(Raw(tab, LookSeed(key, "group:${g.name}", g.name, look.colour), all.none(::alive) || key in hidden && asks == 0, repos))
        }
        for (p in sec.projects) {
            val r = raw(p, "", false)
            raws.add(Raw(r.tab, r.seed, !p.general && (!alive(p) || p.key in hidden && r.tab.asks == 0)))
        }
        // Kept in sight on the host with no run ever here.
        val listed = raws.filter { it.tab.hostId == sec.hostId }.flatMapTo(HashSet()) { r -> (r.repos + r).map { it.tab.repo } }
        for (repo in h.shown) if (repo !in listed) {
            val key = projectKey(sec.hostId, repo)
            raws.add(raw(ProjectRow(key, sec.hostId, sec.hostName, sec.up, repo, repoName(repo), emptyList(), emptyList(), emptyList(), 0, 0, 0, false), "", key in hidden))
        }
    }
    // A super project wears its first repo's colour, so it takes none from the others.
    val looks = placeLooks(raws.filter { !it.quiet }.flatMap { r -> if (r.repos.isEmpty()) listOf(r.seed) else r.repos.map { it.seed } })
    fun dress(r: Raw): ProjectTab {
        val (colour, icon) = looks[r.seed.key] ?: (preferredColour(r.seed.place) to preferredIcon(r.seed.name))
        return r.tab.copy(colour = COLOUR_NAMES.indexOf(r.seed.colour).takeIf { it >= 0 } ?: colour, icon = if (r.tab.general) GENERAL_ICON else icon)
    }
    fun tabsOf(r: Raw): List<ProjectTab> {
        if (r.repos.isEmpty()) return listOf(dress(r))
        val inside = r.repos.map(::dress)
        val own = dress(r).let { if (r.seed.colour.isEmpty()) it.copy(colour = inside.first().colour) else it }
        return if (folds[r.tab.key] ?: (inside.size > FRAME)) listOf(own.copy(sections = own.sections + inside.flatMap { it.sections }, inside = inside)) else listOf(if (own.leads.isEmpty()) own.copy(below = inside.flatMap { it.sections }) else own) + inside
    }
    val (quiet, live) = raws.partition { it.quiet }
    val (general, projects) = live.partition { it.tab.general }
    val (pinned, rest) = projects.partition { it.tab.pinned }
    return HomeTabs((general + pinned + rest).flatMap(::tabsOf), quiet.flatMap(::tabsOf), setups)
}

/** How many repos a super project's frame holds open by itself; a longer one starts folded. */
private const val FRAME = 5

data class HomeTabs(val tabs: List<ProjectTab>, /** The projects with nothing going on, and the hidden ones. */ val quiet: List<ProjectTab>, /** The Operator (setup chat) of each host from before General, by host id. */ val operators: Map<String, LeadItem>) {
    /** Every live lead with its project, those that need the user on top. */
    val leads: List<Pair<ProjectTab, LeadItem>> by lazy { tabs.flatMap { it.inside + it }.flatMap { t -> t.leads.map { t to it } }.distinctBy { it.second.key }.sortedWith { a, b -> LeadOrder.compare(a.second, b.second) } }

    /** The leads that are over, the last one to end on top. */
    val earlier: List<Pair<ProjectTab, LeadItem>> get() = all.flatMap { t -> t.sections.flatMap { s -> s.earlier.map { t to it } } }.distinctBy { it.second.key }.sortedByDescending { it.second.row.last }

    /** Every project and super project, a folded one's repos before it: the first that has something is where it belongs. */
    val all: List<ProjectTab> get() = (tabs + quiet).flatMap { it.inside + it }

    /** The same by [ProjectTab.key]. */
    val byKey: Map<String, ProjectTab> by lazy { all.associateBy { it.key } }

    /** The look of the project a run is of: its lead's. */
    fun tabOf(hostId: String, run: Run?): ProjectTab? = run?.let { r -> all.firstOrNull { t -> t.hostId == hostId && t.sections.any { s -> (s.leads + s.earlier).any { it.row.run.id == r.id } } } }
}

/** "02:01" today, "Yesterday", "Mon" within the week, else "3 Dec". */
fun shortWhen(atMs: Long, nowMs: Long, zone: java.time.ZoneId = java.time.ZoneId.systemDefault(), locale: java.util.Locale = languageLocale()): String {
    if (atMs <= 0) return ""
    val at = java.time.Instant.ofEpochMilli(atMs).atZone(zone)
    val days = java.time.temporal.ChronoUnit.DAYS.between(at.toLocalDate(), java.time.Instant.ofEpochMilli(nowMs).atZone(zone).toLocalDate())
    val pattern = when { days <= 0 -> return java.text.DateFormat.getTimeInstance(java.text.DateFormat.SHORT, locale).apply { timeZone = java.util.TimeZone.getTimeZone(zone) }.format(java.util.Date(atMs)); days == 1L -> return t("Yesterday"); days < 7 -> bestDatePattern(locale, "EEE" /* lang:ok: a date skeleton */, "EEE" /* lang:ok: a date format pattern */); else -> bestDatePattern(locale, "MMMd" /* lang:ok: a date skeleton */, "d MMM" /* lang:ok: a date format pattern */) }
    return at.format(java.time.format.DateTimeFormatter.ofPattern(pattern, locale))
}
