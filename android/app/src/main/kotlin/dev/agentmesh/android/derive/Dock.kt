package dev.agentmesh.android.derive

import dev.agentmesh.android.store.MessageOrder
import dev.agentmesh.android.store.toMillis
import dev.agentmesh.gen.agentmesh.v1.AgentPullRequests
import dev.agentmesh.gen.agentmesh.v1.AgentWait
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.Message
import dev.agentmesh.gen.agentmesh.v1.MessageType
import dev.agentmesh.gen.agentmesh.v1.Run
import dev.agentmesh.gen.agentmesh.v1.RunStatus

/** One live agent of the dock: what it is doing now and the last thing it said. The desktop's `dock.ts`. */
class Tile(
    val agent: Agent,
    val run: Run?,
    /** The tool the agent is running now, while it works. */
    val activity: String,
    /** The last message the agent sent that the app has seen. */
    val lastSent: Message?,
    /** The host it works on: set by [dockTilesAcross] (the all-hosts dock names it on each tile), empty in one host's dock. */
    val hostId: String = "",
    val hostName: String = "",
    /** How far that host's clock is ahead of ours (ms). */
    val skewMs: Long = 0,
    /** How many agents of its run this tile's agent waits on, when it is an idle lead ([workersBusy]). */
    val workers: Int = 0,
    /** Where the agent is in its work ([stageOf]), null when it is at rest, and what that was read from. */
    val stage: Stage? = null,
    val facts: StageFacts = StageFacts(),
    /** The repo of its run's lead: a card names its own repo only when it differs. */
    val leadRepo: String? = null,
    /** When the agent reported done or failed, in the host's clock (ms); 0 with no report. */
    val reportAt: Long = 0,
    /** A planner handed over to an executor that is alive: folded into its executor as a helper. */
    val standby: Boolean = false,
) {
    fun withHost(hostId: String, hostName: String, skewMs: Long, workers: Int) = Tile(agent, run, activity, lastSent, hostId, hostName, skewMs, workers, stage, facts, leadRepo, reportAt, standby)
}

/** A tile whose agent reported done leaves the dock after this long (the desktop's `DONE_LEAVES_MS`). */
const val DONE_LEAVES_MS = 60_000L

/** Whether a done card has been done long enough to leave the dock. */
fun doneLong(t: Tile, now: Long): Boolean = t.stage == Stage.Done && t.reportAt > 0 && now + t.skewMs - t.reportAt > DONE_LEAVES_MS

/** How urgent a tile is: what needs the user, then what is on its way to them, then what works, then what is over. */
private fun Tile.rank() = stage?.rank ?: NO_STAGE_RANK

private fun alive(a: Agent) = a.state != AgentState.AGENT_STATE_EXITED && a.state != AgentState.AGENT_STATE_RETIRED
private fun at(a: Agent) = if (a.hasLastActivity()) a.lastActivity.toMillis() else 0L

/** An agent's last activity as epoch milliseconds in the host's clock (0 when it has none). */
fun activityMillis(a: Agent) = at(a)

/** How long ago the agent did something, as the dock says it: nothing when it has done nothing (a clock difference must not make that a date long ago). */
fun activityAgo(a: Agent, skewMs: Long, now: Long): String {
    val last = at(a)
    return if (last > 0) ago(last - skewMs, now) else ""
}

/** How long ago a message was sent, or nothing when it has no time. */
fun sentAgo(m: Message, skewMs: Long, now: Long): String = if (m.hasCreatedAt()) ago(m.createdAt.toMillis() - skewMs, now) else ""

/** One host as the all-hosts dock needs it: its runs, agents and the messages the app has seen. */
class DockHost(
    val hostId: String, val hostName: String, val skewMs: Long, val runs: Map<String, Run>, val agents: Map<String, Agent>, val messages: Map<String, Message>,
    val waits: Map<String, AgentWait> = emptyMap(),
    /** What waits on the user (the plans, questions and prompts: [waitingFor]). */
    val asks: List<Waiting> = emptyList(),
    /** Each change worker's pull requests, by agent id: only an agent with an open one is at its checks. */
    val pullRequests: Map<String, AgentPullRequests> = emptyMap(),
)

/**
 * The dock of every host: the tiles of each, the ones that need the user first, then the rest by latest activity on the
 * phone's clock (each host's own is corrected by how far it is ahead), the host's name on each tile.
 */
fun dockTilesAcross(hosts: List<DockHost>): List<Tile> {
    // A standby planner has no tile of its own: it is folded into its executor (the tree strip's planner chip opens it).
    val all = hosts.flatMap { h -> dockTiles(h.runs, h.agents, h.messages, h.waits, h.asks, h.pullRequests).filter { !it.standby }.map { it.withHost(h.hostId, h.hostName, h.skewMs, workersBusy(it.agent, h.agents.values, h.waits)) } }
    return all.sortedWith(
        compareBy<Tile> { it.rank() }.thenByDescending { at(it.agent).let { t -> if (t > 0) t - it.skewMs else 0L } }.thenBy { it.agent.name }.thenBy { it.hostName },
    )
}

/** A tile per live agent of the open runs: the most urgent first (Needs you, Review and Checks, Building and Planning, a done one last), then by latest activity. */
fun dockTiles(runs: Map<String, Run>, agents: Map<String, Agent>, messages: Map<String, Message>, waits: Map<String, AgentWait> = emptyMap(), asks: List<Waiting> = emptyList(), pullRequests: Map<String, AgentPullRequests> = emptyMap()): List<Tile> {
    val lastSent = HashMap<String, Message>()
    for (m in messages.values) {
        val from = m.from.id
        if (from.isEmpty()) continue
        val had = lastSent[from]
        if (had == null || MessageOrder.compare(had, m) < 0) lastSent[from] = m
    }
    // Each agent's report for its current task (done or failed, until a task or an answer comes after it).
    val reports = HashMap<String, Message>()
    for (m in messages.values.sortedWith(MessageOrder)) {
        if (m.toId.isNotEmpty() && (m.type == MessageType.MESSAGE_TYPE_TASK || m.type == MessageType.MESSAGE_TYPE_ANSWER)) reports.remove(m.toId)
        val from = m.from.id
        if (from.isNotEmpty() && (m.type == MessageType.MESSAGE_TYPE_DONE || m.type == MessageType.MESSAGE_TYPE_FAILED)) reports[from] = m
    }
    val ask = HashMap<String, Waiting>()
    for (w in asks) if (w.kind != WaitingKind.Pr && w.kind != WaitingKind.Lead) ask.putIfAbsent(w.agent.id, w)
    val leadRepo = HashMap<String, String>()
    for (a in agents.values) if (isLead(a)) leadRepo.putIfAbsent(a.runId, a.repo)
    val tiles = agents.values.mapNotNull { a ->
        val run = runs[a.runId]
        if (!alive(a) || run?.status == RunStatus.RUN_STATUS_CLOSED) null
        else {
            val facts = StageFacts(ask[a.id], waits[a.id], reports[a.id], helpersOf(a, agents.values), pr = pullRequests[a.id]?.pullRequestsList?.any { it.state == "open" || it.state == "unknown" } == true)
            Tile(a, run, if (a.state == AgentState.AGENT_STATE_WORKING) tidyDoorbell(a.stateDetail) else "", lastSent[a.id], stage = stageOf(a, facts), facts = facts, leadRepo = leadRepo[a.runId], reportAt = reports[a.id]?.takeIf { it.hasCreatedAt() }?.createdAt?.toMillis() ?: 0L, standby = isStandbyPlanner(a, agents))
        }
    }
    return tiles.sortedWith(compareBy<Tile> { it.rank() }.thenByDescending { at(it.agent) }.thenBy { it.agent.name })
}

/** "sent a plan", for the last thing an agent said. */
fun sentLabel(m: Message): String = when (m.type) {
    MessageType.MESSAGE_TYPE_PLAN -> "sent a plan"
    MessageType.MESSAGE_TYPE_QUESTION -> "asked a question"
    MessageType.MESSAGE_TYPE_NOTIFY -> "sent a notification"
    MessageType.MESSAGE_TYPE_DONE -> "reported done"
    MessageType.MESSAGE_TYPE_FAILED -> "reported a failure"
    MessageType.MESSAGE_TYPE_TASK -> "sent a task"
    MessageType.MESSAGE_TYPE_ANSWER -> "sent an answer"
    else -> "sent a message"
}

/** How long ago, short: "now", "12 s", "4 min", "3 h", "2 d". */
fun ago(ms: Long, now: Long): String {
    if (ms <= 0) return ""
    val s = maxOf(0L, Math.round((now - ms) / 1000.0))
    return when {
        s < 5 -> "now"
        s < 60 -> "$s s"
        s < 3600 -> "${s / 60} min"
        s < 86_400 -> "${s / 3600} h"
        else -> "${s / 86_400} d"
    }
}
