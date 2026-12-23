package dev.agentmesh.android.derive

import dev.agentmesh.android.store.createdMillis
import dev.agentmesh.android.store.toMillis
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentPhase
import dev.agentmesh.gen.agentmesh.v1.AgentPullRequests
import dev.agentmesh.gen.agentmesh.v1.AgentRole
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.AgentWait
import dev.agentmesh.gen.agentmesh.v1.Run
import dev.agentmesh.gen.agentmesh.v1.RunStatus

/**
 * The drawer's projects across every host (the desktop's `sidebar.ts`, from desktop PR #193, with its rules). A project is a repo some run is
 * led from or works in, plus the ones the user pinned. Nothing here reads the network: the host's runs, agents and what
 * waits on the user come in as [SidebarHost].
 */
data class SidebarHost(
    val hostId: String,
    val hostName: String,
    /** Its connection is up: a host that is down greys its projects out. */
    val up: Boolean,
    /** Its first snapshot hasn't arrived on a connection that is coming up. */
    val loading: Boolean,
    val runs: Map<String, Run>,
    val agents: Map<String, Agent>,
    /** The agents that wait on the user. */
    val waiting: Set<String>,
    /** What each idle agent waits on (`ListAgentWaits`), by agent id: an idle one holding on its own is live. */
    val agentWaits: Map<String, AgentWait> = emptyMap(),
    /** The host's project shells (`ListShells`): each shows under the project whose folder it runs in. */
    val shells: List<ShellRow> = emptyList(),
    /** The change workers' pull requests (`ListPullRequests`), by agent id: a lead card counts what merged. */
    val pullRequests: Map<String, AgentPullRequests> = emptyMap(),
    /** The host's super projects (`projects.groups`): a name and the repos it holds. */
    val groups: Map<String, List<String>> = emptyMap(),
)

/** A worker of a run, with its read-only agents (reviewers, askers) folded into it and the workers it started under it. */
data class WorkerRow(val agent: Agent, val helpers: List<Agent>, val workers: List<WorkerRow>, /** It works in another repo than its lead. */ val elsewhere: Boolean)

/** A run, shown as its lead. */
data class LeadRow(
    val hostId: String,
    val run: Run,
    /** The run's own lead; none for a run that has no agent yet. */
    val lead: Agent?,
    val helpers: List<Agent>,
    val workers: List<WorkerRow>,
    /** The run's ended agents (exited, retired) the drawer keeps out of its tree: one quiet "Ended (N)" fold at its end. */
    val ended: List<Agent>,
    /** The agents of the run that wait on the user, by id. */
    val waiting: Set<String>,
    /** Agents of the run that wait on the user. */
    val needs: Int,
    /** The run's latest activity (ms). */
    val last: Long,
    /** When the run was made (ms): rows are ordered by this, so a row does not move as its agents work. */
    val created: Long = 0,
    /** Closed, or nothing in it is alive: it folds under "Earlier". */
    val earlier: Boolean,
    /** Agents starting or working now, for a lead card's counts. */
    val working: Int = 0,
    /** Pull requests merged, for a lead card's counts. */
    val merged: Int = 0,
    /** Agents failed, lost, limited or in error, for a lead card's counts. */
    val trouble: Int = 0,
    /** Another run's lead that leads this one (`Run.lead_id`). */
    val ledBy: Agent? = null,
    /** The agents its leader has in other runs: an idle leader waits on them too. */
    val elsewhere: List<Agent> = emptyList(),
) {
    /** Who leads the run now. */
    val leader: Agent? get() = ledBy ?: lead
    /** An open run nobody leads: its lead was retired, stopped or crashed, and isn't on its way back. */
    val withoutLead: Boolean get() = run.status == RunStatus.RUN_STATUS_OPEN && leader?.let { !alive(it) && !it.hasPendingReopen() } == true
    val title: String get() = run.title.ifEmpty { lead?.name ?: run.id }
}

data class ProjectRow(
    /** `hostId` and repo path: the same folder on two hosts is two projects. */
    val key: String,
    val hostId: String,
    val hostName: String,
    val up: Boolean,
    val repo: String,
    val name: String,
    /** Runs led from this project, live ones. */
    val runs: List<LeadRow>,
    /** Its closed and finished runs. */
    val earlier: List<LeadRow>,
    /** Runs led from another project with a worker here. */
    val also: List<LeadRow>,
    val needs: Int,
    val last: Long,
    /** The newest of its runs' start times (ms): the order. */
    val newest: Long,
    val pinned: Boolean,
    /** Its running project shells, oldest first. */
    val shells: List<ShellRow> = emptyList(),
) {
    val empty: Boolean get() = runs.isEmpty() && earlier.isEmpty() && also.isEmpty() && shells.isEmpty()
}

/** A super project: several repos shown as one tree. */
data class GroupRow(
    val key: String,
    val hostId: String,
    val name: String,
    /** Its own agents' runs (they run in its scratch folder), named for the group: they hang off its header like a project's runs. */
    val own: ProjectRow? = null,
    /** Its repos' projects, in the order the group lists them. */
    val projects: List<ProjectRow>,
    val needs: Int,
    val newest: Long,
)

/** One host's part of the drawer: its setup chat on top, then its super projects and projects. */
data class HostSection(
    val hostId: String,
    val hostName: String,
    val up: Boolean,
    val loading: Boolean,
    /** The first-run assistant's run (`Run.setup`): a chat of its own, not a project. */
    val setup: LeadRow?,
    val groups: List<GroupRow>,
    val projects: List<ProjectRow>,
)

/** A plain shell the host holds in a project's folder. [startedMs] is by the host's clock. */
data class ShellRow(val id: String, val repo: String, val startedMs: Long, val exited: Boolean)

fun projectKey(hostId: String, repo: String) = "$hostId\n$repo"

private fun alive(a: Agent) = a.state != AgentState.AGENT_STATE_EXITED && a.state != AgentState.AGENT_STATE_RETIRED
private fun retired(a: Agent) = a.state == AgentState.AGENT_STATE_RETIRED

/** A run's lead: a root that is not a plain agent (a plain agent is the user's own conversation, with no run to lead). */
fun isLead(a: Agent) = a.role == AgentRole.AGENT_ROLE_ROOT && !a.plain

/** A run's own lead among the agents of the run: a root that is not retired when there is one, else the newest root (the last to lead it). Who leads the run now is [leaderOf]. */
fun leadOf(agents: Collection<Agent>): Agent? = agents.filter { it.role == AgentRole.AGENT_ROLE_ROOT }.minWithOrNull(AgentOrder)

/** The agent that leads a run now: another run's lead when the run was handed to it (`Run.lead_id`), else the run's own. */
fun leaderOf(run: Run, agents: Map<String, Agent>): Agent? = if (run.leadId.isNotEmpty()) agents[run.leadId] else leadOf(agents.values.filter { it.runId == run.id })

/** The leads a run can be handed to: the live ones of this host's open runs, by name (the desktop's `leadChoices`). */
fun leadChoices(runs: Map<String, Run>, agents: Map<String, Agent>, runId: String): List<Agent> {
    val run = runs[runId] ?: return emptyList()
    val now = leaderOf(run, agents)
    return agents.values.filter { a ->
        val own = runs[a.runId]
        isLead(a) && alive(a) && a.id != now?.id && own != null && own.id != runId && own.status == RunStatus.RUN_STATUS_OPEN && !own.setup && own.leadId.isEmpty()
    }.sortedBy { it.name }
}
private fun helper(a: Agent) = a.role == AgentRole.AGENT_ROLE_REVIEWER || a.role == AgentRole.AGENT_ROLE_ASKER || a.role == AgentRole.AGENT_ROLE_RESEARCHER
private fun activity(a: Agent) = maxOf(a.createdMillis, if (a.hasLastActivity()) a.lastActivity.toMillis() else 0L)
private fun Run.createdMs() = if (hasCreatedAt()) createdAt.seconds * 1000 else 0L

/** The nodes minus the archived ones, an archived agent's children lifted into its place (they may still run). */
private fun unarchived(nodes: List<TreeNode>): List<TreeNode> = nodes.flatMap { if (it.agent.archived) unarchived(it.children) else listOf(it) }

private class Split(val helpers: List<Agent>, val workers: List<WorkerRow>, val ended: List<Agent>)

/** A tree node's workers and helpers: read-only agents fold into the agent above them, at any depth under it. */
private fun split(nodes: List<TreeNode>, leadRepo: String, shown: (Agent) -> Boolean, gone: (Agent) -> Boolean, agents: Map<String, Agent>): Split {
    val helpers = ArrayList<Agent>()
    val workers = ArrayList<WorkerRow>()
    val ended = ArrayList<Agent>()
    for (n in unarchived(nodes)) {
        val under = split(n.children, leadRepo, shown, gone, agents)
        ended.addAll(under.ended)
        // An agent the drawer keeps out goes to the fold (an exited one) or nowhere (a retired one: the palette's twin on the desktop, Live and Resume here), and what it started stays in its place.
        if (!shown(n.agent)) {
            if (!gone(n.agent)) ended.add(n.agent)
            helpers.addAll(under.helpers)
            workers.addAll(under.workers)
            continue
        }
        if (helper(n.agent) || isStandbyPlanner(n.agent, agents)) {
            // Whatever a read-only agent started folds in with it.
            helpers.add(n.agent)
            helpers.addAll(under.helpers)
            helpers.addAll(flat(under.workers))
        } else workers.add(WorkerRow(n.agent, under.helpers, under.workers, n.agent.repo.isNotEmpty() && n.agent.repo != leadRepo))
    }
    return Split(helpers, workers, ended)
}

private fun flat(rows: List<WorkerRow>): List<Agent> = rows.flatMap { listOf(it.agent) + it.helpers + flat(it.workers) }

/** Every agent of a lead row: the lead, its workers, their helpers and the ended ones folded away. */
fun LeadRow.agents(): List<Agent> = listOfNotNull(lead) + helpers + flat(workers) + ended

/** How many agents of this run its lead waits on ([workersBusy]); 0 for a run with no lead. */
fun LeadRow.workersBusy(waits: Map<String, AgentWait>): Int = leader?.let { workersBusy(it, agents() + elsewhere, waits) } ?: 0

/** The workers of a lead row, at any depth. */
fun allWorkers(rows: List<WorkerRow>): List<WorkerRow> = rows.flatMap { listOf(it) + allWorkers(it.workers) }

/**
 * The runs of one host as lead rows (archived agents left out, their children lifted; a run whose every agent is archived
 * left out). With [hideEnded], an ended agent stays in the tree only while it needs attention (something waits on the
 * user from it, or it exited by failing: a crash, a lost terminal); one stopped or retired on purpose, or that finished,
 * folds into [LeadRow.ended]. A retired agent is not listed at all; a run of nothing else waits under Earlier, where it is
 * deleted, or its lead brought back.
 */
fun leadRows(h: SidebarHost, hideEnded: Boolean = false): List<LeadRow> {
    val out = ArrayList<LeadRow>()
    val shown: (Agent) -> Boolean = { a -> !hideEnded || alive(a) || a.id in h.waiting || (a.state == AgentState.AGENT_STATE_EXITED && exitKind(a) == ExitKind.Failed) }
    for (t in buildTrees(h.runs, h.agents)) {
        val roots = unarchived(t.roots)
        if (t.roots.isNotEmpty() && roots.isEmpty()) continue
        // The lead is the run's root agent; any other top-level agent (its parent unknown) shows as one of its workers.
        val leadAt = roots.indexOfFirst { it.agent.role == AgentRole.AGENT_ROLE_ROOT }.coerceAtLeast(0)
        val lead = roots.getOrNull(leadAt)
        val rest = roots.filterIndexed { i, _ -> i != leadAt }
        val parts = split(lead?.children.orEmpty() + rest, lead?.agent?.repo.orEmpty(), shown, if (hideEnded) { a -> retired(a) && a.id !in h.waiting } else { _ -> false }, h.agents)
        val base = LeadRow(h.hostId, t.run, lead?.agent, parts.helpers, parts.workers, parts.ended, emptySet(), 0, 0, 0, false)
        val all = base.agents()
        val ledBy = if (t.run.leadId.isEmpty()) null else h.agents[t.run.leadId]
        val leader = ledBy ?: lead?.agent
        out.add(
            base.copy(
                waiting = all.filter { it.id in h.waiting }.mapTo(LinkedHashSet()) { it.id },
                needs = all.count { it.id in h.waiting },
                last = maxOf(t.run.createdMs(), all.maxOfOrNull(::activity) ?: 0L),
                created = t.run.createdMs(),
                earlier = t.run.status == RunStatus.RUN_STATUS_CLOSED || (all.isNotEmpty() && all.none(::alive) && ledBy?.let(::alive) != true),
                working = all.count { it.state == AgentState.AGENT_STATE_WORKING || it.state == AgentState.AGENT_STATE_STARTING },
                merged = all.sumOf { a -> h.pullRequests[a.id]?.pullRequestsList?.count { it.state == "merged" } ?: 0 },
                trouble = all.count(::inTrouble),
                ledBy = ledBy,
                elsewhere = if (leader == null) emptyList() else h.agents.values.filter { it.parentId == leader.id && it.runId != t.run.id },
            ),
        )
    }
    // Newest run first, and it stays where it is: a state change moves nothing (what waits on the user glows instead).
    return out.sortedWith(compareByDescending<LeadRow> { it.created }.thenBy { it.run.id })
}

/** The run [agentId] belongs to as a lead row (its lead, workers and folded helpers), for the agent screen's strip; null when it is in none. */
fun leadRowOf(h: SidebarHost, agentId: String): LeadRow? = leadRows(h).firstOrNull { r -> r.agents().any { it.id == agentId } }

/**
 * The projects of every host: pinned first (in pin order), then by the start of the newest run, then by name: nothing here
 * moves because an agent changed state (a project with something waiting on the user glows instead). A run sits under its lead's project; a worker in another repo lists the run under that project's [ProjectRow.also].
 * [pins] are repo paths by host id.
 */
fun buildProjects(hosts: List<SidebarHost>, pins: Map<String, List<String>>): List<ProjectRow> {
    class Acc(val h: SidebarHost, val repo: String, val pinned: Boolean) {
        val runs = ArrayList<LeadRow>()
        val earlier = ArrayList<LeadRow>()
        val also = ArrayList<LeadRow>()
        val shells = ArrayList<ShellRow>()
        var needs = 0
        var last = 0L
        var newest = 0L
    }
    val by = LinkedHashMap<String, Acc>()
    fun get(h: SidebarHost, repo: String) = by.getOrPut(projectKey(h.hostId, repo)) { Acc(h, repo, repo in pins[h.hostId].orEmpty()) }
    for (h in hosts) {
        for (repo in pins[h.hostId].orEmpty()) get(h, repo)
        // A shell shows under its folder's project, which it makes appear when no run is there; an ended one is not offered again.
        for (sh in h.shells) if (!sh.exited && sh.repo.isNotEmpty()) get(h, sh.repo).shells.add(sh)
        for (r in leadRows(h, hideEnded = true)) {
            // The setup assistant's run is no project's: `buildHosts` shows it on top.
            if (r.run.setup) continue
            val p = get(h, r.lead?.repo.orEmpty())
            if (r.earlier) p.earlier.add(r) else { p.runs.add(r); p.needs += r.needs }
            p.last = maxOf(p.last, r.last)
            p.newest = maxOf(p.newest, r.created)
            if (r.earlier) continue
            for (repo in allWorkers(r.workers).filter { it.elsewhere }.map { it.agent.repo }.toSet()) {
                val q = get(h, repo)
                q.also.add(r)
                q.last = maxOf(q.last, r.last)
                q.newest = maxOf(q.newest, r.created)
            }
        }
    }
    fun pinAt(p: Acc) = pins[p.h.hostId].orEmpty().indexOf(p.repo).let { if (it < 0) Int.MAX_VALUE else it }
    fun row(key: String, p: Acc) =
        ProjectRow(key, p.h.hostId, p.h.hostName, p.h.up, p.repo, repoName(p.repo).ifEmpty { "No project" }, p.runs, p.earlier, p.also, p.needs, p.last, p.newest, p.pinned, p.shells.sortedBy { it.startedMs })
    return by.entries
        .sortedWith(
            compareByDescending<Map.Entry<String, Acc>> { it.value.pinned }
                .thenBy { pinAt(it.value) }
                .thenBy { if (it.value.pinned) it.value.h.hostName else "" }
                .thenByDescending { it.value.newest }
                .thenBy { repoName(it.value.repo) }
                .thenBy { it.value.h.hostName },
        )
        .map { row(it.key, it.value) }
}

/** The `projects.groups` setting as a map (a malformed value is no groups). */
fun groupsOf(v: kotlinx.serialization.json.JsonElement?): Map<String, List<String>> {
    val o = v as? kotlinx.serialization.json.JsonObject ?: return emptyMap()
    val out = LinkedHashMap<String, List<String>>()
    for ((name, repos) in o) {
        val list = repos as? kotlinx.serialization.json.JsonArray ?: continue
        out[name] = list.mapNotNull { (it as? kotlinx.serialization.json.JsonPrimitive)?.takeIf { p -> p.isString }?.content?.takeIf { r -> r.isNotEmpty() } }
    }
    return out
}

/**
 * The drawer by host: each host's setup chat on top, then its super projects (their repos as one tree) and the projects no
 * group holds. A group's repos show even before any run is in them.
 */
fun buildHosts(hosts: List<SidebarHost>, pins: Map<String, List<String>>): List<HostSection> {
    val all = buildProjects(hosts, pins)
    return hosts.map { h ->
        val mine = all.filter { it.hostId == h.hostId }
        val held = HashSet<String>()
        fun empty(repo: String) = ProjectRow(projectKey(h.hostId, repo), h.hostId, h.hostName, h.up, repo, repoName(repo).ifEmpty { "No project" }, emptyList(), emptyList(), emptyList(), 0, 0, 0, repo in pins[h.hostId].orEmpty())
        // A repo is in one group: the first that lists it keeps it, so no row (or its list key) appears twice.
        val claimed = HashSet<String>()
        val groups = h.groups.filter { it.value.isNotEmpty() }.map { (name, listed) ->
            val repos = listed.filter { claimed.add(it) }
            // The group's own agents run in its scratch folder (`<state>/groups/<name>`): they head its tree, named for it.
            val own = mine.firstOrNull { it.repo.endsWith("/groups/$name") }
            val projects = repos.map { r -> mine.firstOrNull { it.repo == r } ?: empty(r) }
            val all = listOfNotNull(own) + projects
            held.addAll(repos)
            own?.let { held.add(it.repo) }
            GroupRow("${h.hostId}\ngroup:$name", h.hostId, name, own?.copy(name = name), projects, all.sumOf { it.needs }, all.maxOfOrNull { it.newest } ?: 0L)
        }.sortedWith(compareByDescending<GroupRow> { it.newest }.thenBy { it.name })
        val setup = leadRows(h, hideEnded = true).firstOrNull { it.run.setup }
        HostSection(h.hostId, h.hostName, h.up, h.loading, setup, groups, mine.filter { it.repo !in held })
    }
}

/** "1 planner", "2 reviews", "1 researcher", "1 asker", "1 planner, 2 reviews, 1 researcher, 1 asker": a worker's helpers as one chip, or nothing. */
fun helpersLabel(helpers: List<Agent>): String {
    val planners = helpers.count { it.phase == AgentPhase.AGENT_PHASE_PLANNING && it.executorId.isNotEmpty() && it.state != AgentState.AGENT_STATE_NEEDS_INPUT && it.state != AgentState.AGENT_STATE_ERROR }
    val reviews = helpers.count { it.role == AgentRole.AGENT_ROLE_REVIEWER }
    val researchers = helpers.count { it.role == AgentRole.AGENT_ROLE_RESEARCHER }
    val asks = helpers.size - planners - reviews - researchers
    return listOfNotNull(
        if (planners > 0) "$planners ${if (planners == 1) "planner" else "planners"}" else null,
        if (reviews > 0) "$reviews ${if (reviews == 1) "review" else "reviews"}" else null,
        if (researchers > 0) "$researchers ${if (researchers == 1) "researcher" else "researchers"}" else null,
        if (asks > 0) "$asks ${if (asks == 1) "asker" else "askers"}" else null,
    ).joinToString(", ")
}

/** Whether any of these agents is working now (the helpers chip spins while one is). */
fun anyWorking(agents: List<Agent>) = agents.any { it.state == AgentState.AGENT_STATE_WORKING || it.state == AgentState.AGENT_STATE_STARTING }

/** Whether a project's row is shown: a hidden one comes back while something in it waits on the user. */
fun visibleProjects(rows: List<ProjectRow>, hidden: Set<String>): Pair<List<ProjectRow>, List<ProjectRow>> =
    rows.partition { it.needs > 0 || it.key !in hidden }

/**
 * What the search field keeps: the projects whose name or path has every word of [query], with all their runs, and else
 * the runs (with the project around them) whose title, lead, workers, CLI or model has every word. An empty query keeps all.
 */
fun searchProjects(rows: List<ProjectRow>, query: String, byName: Boolean = true): List<ProjectRow> {
    val words = query.lowercase().split(Regex("\\s+")).filter { it.isNotEmpty() }
    if (words.isEmpty()) return rows
    fun hit(text: String) = words.all { it in text.lowercase() }
    fun hit(r: LeadRow) = hit((listOf(r.title) + r.agents().flatMap { listOf(it.name, it.kind, it.model) }).joinToString(" "))
    return rows.mapNotNull { p ->
        if (byName && hit(p.name + " " + p.repo)) return@mapNotNull p
        val runs = p.runs.filter(::hit)
        val earlier = p.earlier.filter(::hit)
        val also = p.also.filter(::hit)
        if (runs.isEmpty() && earlier.isEmpty() && also.isEmpty()) null else p.copy(runs = runs, earlier = earlier, also = also)
    }
}

/**
 * What the search field keeps of the drawer's tree: [searchProjects] in each host's projects and in each super project's
 * members, which stay under their group; a group whose name has every word keeps all its members, one with no member left
 * goes, the Setup chat stays only for "setup", and a host with nothing left goes. An empty query keeps all.
 */
fun searchHosts(sections: List<HostSection>, query: String): List<HostSection> {
    val words = query.lowercase().split(Regex("\\s+")).filter { it.isNotEmpty() }
    if (words.isEmpty()) return sections
    return sections.mapNotNull { s ->
        val groups = s.groups.mapNotNull { g ->
            if (words.all { it in g.name.lowercase() }) g
            else {
                // The group's own runs match by their own words (its name did not): the scratch folder's path is no reason to keep them.
                val own = g.own?.let { searchProjects(listOf(it), query, byName = false).firstOrNull() }
                val projects = searchProjects(g.projects, query)
                if (own == null && projects.isEmpty()) null else g.copy(own = own, projects = projects)
            }
        }
        val projects = searchProjects(s.projects, query)
        val setup = s.setup.takeIf { words.all { it in "setup" } }
        if (groups.isEmpty() && projects.isEmpty() && setup == null) null else s.copy(setup = setup, groups = groups, projects = projects)
    }
}

/** An agent whose state asks the user to look: failed, lost, limited or in error (the host's `inTrouble`). */
private fun inTrouble(a: Agent): Boolean = when (a.state) {
    AgentState.AGENT_STATE_LIMITED, AgentState.AGENT_STATE_ERROR, AgentState.AGENT_STATE_UNKNOWN -> true
    AgentState.AGENT_STATE_EXITED -> a.exitCode != 0 || a.stateDetail == "lost"
    else -> false
}

/** "2 working · 3 merged · 1 in trouble · 1 needs you", a lead card's counts (the desktop's `countsLine`); empty when nothing. */
fun countsLine(working: Int, merged: Int, trouble: Int, needs: Int): String = listOfNotNull(
    if (working > 0) "$working working" else null,
    if (merged > 0) "$merged merged" else null,
    if (trouble > 0) "$trouble in trouble" else null,
    if (needs > 0) "$needs ${if (needs == 1) "needs" else "need"} you" else null,
).joinToString(" · ")
