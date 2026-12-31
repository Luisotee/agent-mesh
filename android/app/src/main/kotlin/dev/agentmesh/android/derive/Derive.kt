package dev.agentmesh.android.derive

import dev.agentmesh.android.lang.bestDatePattern
import dev.agentmesh.android.lang.languageLocale
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tn

import dev.agentmesh.android.notify.Tab
import dev.agentmesh.android.store.HostState
import dev.agentmesh.android.store.MessageOrder
import dev.agentmesh.android.store.createdMillis
import dev.agentmesh.android.store.isBefore
import dev.agentmesh.android.store.toMillis
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tn
import dev.agentmesh.gen.agentmesh.v1.PendingPermission
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentPhase
import dev.agentmesh.gen.agentmesh.v1.AgentRole
import dev.agentmesh.gen.agentmesh.v1.AgentWait
import dev.agentmesh.gen.agentmesh.v1.AgentWaitKind
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.Message
import dev.agentmesh.gen.agentmesh.v1.MessageType
import dev.agentmesh.gen.agentmesh.v1.Run
import dev.agentmesh.gen.agentmesh.v1.RunStatus

class TreeNode(val agent: Agent, val children: List<TreeNode>)

class RunTree(
    val run: Run,
    val roots: List<TreeNode>,
    /** Agents of the run that need the user: asking for input. */
    val needsInput: Int,
    /** Agents still alive. */
    val live: Int,
)

/** Roots first (the run's lead), then the rest in start order. A root that is not retired comes before a retired one: after
 *  a lead switch the predecessor stays in the run, retired, and the successor leads; of retired ones the last to lead comes first. */
internal val AgentOrder = Comparator<Agent> { a, b ->
    val lead = rank(a).compareTo(rank(b))
    if (lead != 0) lead else {
        val t = if (rank(a) == 1) b.createdMillis.compareTo(a.createdMillis) else a.createdMillis.compareTo(b.createdMillis)
        if (t != 0) t else a.name.compareTo(b.name)
    }
}

private fun rank(a: Agent): Int = when {
    a.role != AgentRole.AGENT_ROLE_ROOT -> 2
    a.state == AgentState.AGENT_STATE_RETIRED -> 1
    else -> 0
}

private val Run.createdSeconds: Long get() = if (hasCreatedAt()) createdAt.seconds else 0L

/**
 * Each run as a tree: the lead (an agent with no parent in the run) on top, its workers under it, their read-only
 * agents under those. A run's agents whose parent isn't known are roots too, so nothing disappears.
 */
fun buildTrees(runs: Map<String, Run>, agents: Map<String, Agent>): List<RunTree> {
    val byRun = agents.values.groupBy { it.runId }
    val trees = runs.values.map { run ->
        val members = byRun[run.id].orEmpty()
        val known = members.mapTo(HashSet()) { it.id }
        val kids = HashMap<String, MutableList<Agent>>()
        val roots = ArrayList<Agent>()
        for (a in members) {
            // A standby planner hangs under its executor, so `split` folds it into the executor's helpers.
            val parent = if (isStandbyPlanner(a, agents) && a.executorId in known) a.executorId else a.parentId
            if (parent.isNotEmpty() && parent in known) kids.getOrPut(parent) { ArrayList() }.add(a) else roots.add(a)
        }
        // Built once per agent, so a parent loop in corrupt data can't recurse forever.
        val seen = HashSet<String>()
        fun node(a: Agent): TreeNode {
            seen.add(a.id)
            return TreeNode(a, kids[a.id].orEmpty().filter { it.id !in seen }.sortedWith(AgentOrder).map(::node))
        }
        val nodes = roots.sortedWith(AgentOrder).map(::node).toMutableList()
        // Agents in a parent loop are reached from no root: show each such group under its first agent.
        for (a in members.sortedWith(AgentOrder)) if (a.id !in seen) nodes.add(node(a))
        RunTree(
            run, nodes,
            needsInput = members.count { it.state == AgentState.AGENT_STATE_NEEDS_INPUT },
            live = members.count { it.state != AgentState.AGENT_STATE_EXITED && it.state != AgentState.AGENT_STATE_RETIRED },
        )
    }
    // Runs needing the user first, then open before closed, then the newest.
    return trees.sortedWith(
        compareBy<RunTree> { if (it.needsInput > 0) 0 else 1 }
            .thenBy { if (it.run.status == RunStatus.RUN_STATUS_CLOSED) 1 else 0 }
            .thenByDescending { it.run.createdSeconds },
    )
}

fun roleLabel(role: AgentRole): String = when (role) {
    AgentRole.AGENT_ROLE_ROOT -> t("lead")
    AgentRole.AGENT_ROLE_WORKER -> t("worker")
    AgentRole.AGENT_ROLE_ASKER -> t("asker")
    AgentRole.AGENT_ROLE_REVIEWER -> t("reviewer")
    AgentRole.AGENT_ROLE_RESEARCHER -> t("researcher")
    else -> t("agent")
}

enum class ExitKind { Finished, Stopped, Failed }

/**
 * How an exited agent ended: a lost terminal is a failure, a stop by the user or a signal is not, and otherwise the exit
 * code says (the host stores a stop as exit code -1 with its reason as the detail; -1 with nothing said is a lost terminal).
 * The desktop's `exitKind`.
 */
fun exitKind(a: Agent): ExitKind = exitKind(a.stateDetail, a.exitCode)

fun exitKind(detail: String, code: Int): ExitKind = when {
    detail == "lost" -> ExitKind.Failed
    detail == "killed" || detail == "killed by signal" || detail == "stopped" -> ExitKind.Stopped
    code == 0 -> ExitKind.Finished
    else -> ExitKind.Failed
}

/** It ended by failing: a crash, a lost terminal, an exit code. */
fun hasFailed(a: Agent): Boolean = a.state == AgentState.AGENT_STATE_EXITED && exitKind(a) == ExitKind.Failed

/** How many agents ended, those that failed apart: "3 done, 1 failed". */
fun endedWords(ended: List<Agent>): String {
    val failed = ended.count(::hasFailed)
    val done = ended.size - failed
    return when {
        done > 0 && failed > 0 -> t("{done} done, {failed} failed", "done" to done, "failed" to failed)
        done > 0 -> t("{done} done", "done" to done)
        failed > 0 -> t("{failed} failed", "failed" to failed)
        else -> ""
    }
}

/**
 * What an idle agent waits on, in words (`GetAgentProgress`'s wait, or `ListAgentWaits` for the tree): its background job,
 * a wait it declared (with when it ends), a dialog on its screen, the answer to its question or plan, nothing after a
 * report, or a message, from whom when the host says. The desktop's `waitSentence`. [who]: what the agent it waits on is called.
 */
fun waitSentence(w: AgentWait, who: String = w.from): String {
    fun cut(s: String) = if (s.length > 60) s.take(59) + "…" else s
    return when (w.kind) {
        AgentWaitKind.AGENT_WAIT_KIND_BACKGROUND ->
            if (w.detail.isNotEmpty()) t("Waiting on its background job: {detail}", "detail" to cut(w.detail)) else t("Waiting on a background job")
        AgentWaitKind.AGENT_WAIT_KIND_DECLARED -> {
            val end = if (w.hasUntil()) java.util.Date(w.until.seconds * 1000) else null
            val locale = languageLocale()
            val time = end?.let { java.text.DateFormat.getTimeInstance(java.text.DateFormat.SHORT, locale).format(it) }
            // Another day than today says which, so a deadline tomorrow does not read as one already past.
            val until = if (end != null && time != null && end.time > System.currentTimeMillis()) {
                val day = java.text.SimpleDateFormat(bestDatePattern(locale, "MMMd" /* lang:ok: a date skeleton */, "MMM d" /* lang:ok: a date format pattern */), locale).format(end)
                val sameDay = java.text.SimpleDateFormat("yyyy-MM-dd" /* lang:ok: a date format pattern */, java.util.Locale.ROOT).format(end) ==
                    java.text.SimpleDateFormat("yyyy-MM-dd" /* lang:ok: a date format pattern */, java.util.Locale.ROOT).format(java.util.Date())
                if (sameDay) time else "$day $time"
            } else null
            val detail = if (w.detail.isNotEmpty()) cut(w.detail) else null
            when {
                detail != null && until != null -> t("Waiting: {detail}, until {when}", "detail" to detail, "when" to until)
                detail != null -> t("Waiting: {detail}", "detail" to detail)
                until != null -> t("Waiting, until {when}", "when" to until)
                else -> t("Waiting")
            }
        }
        AgentWaitKind.AGENT_WAIT_KIND_ANSWER -> t("Asked {who}, waiting for the answer", "who" to who.ifEmpty { t("its parent") })
        AgentWaitKind.AGENT_WAIT_KIND_REPORTED -> t("Reported to {who}, nothing owed", "who" to who.ifEmpty { t("its parent") })
        AgentWaitKind.AGENT_WAIT_KIND_DIALOG -> t("Stopped at a dialog in its terminal")
        AgentWaitKind.AGENT_WAIT_KIND_AGENTS -> if (w.count <= 1 && who.isNotEmpty()) t("Waiting on {agent}", "agent" to who) else tn("Waiting on {n} agent", "Waiting on {n} agents", maxOf(1, w.count))
        AgentWaitKind.AGENT_WAIT_KIND_SUBAGENT -> t("Waiting on a subagent")
        AgentWaitKind.AGENT_WAIT_KIND_ASK -> if (w.detail.isNotEmpty()) t("Waiting for an answer: {question}", "question" to cut(w.detail)) else t("Waiting for an answer")
        AgentWaitKind.AGENT_WAIT_KIND_QUEUED -> if (w.detail.isNotEmpty()) t("Waiting in a queue: {question}", "question" to cut(w.detail)) else t("Waiting in a queue")
        AgentWaitKind.AGENT_WAIT_KIND_NEXT_TASK -> if (w.detail.isNotEmpty()) t("Next task queued: {task}", "task" to cut(w.detail)) else t("Next task queued")
        AgentWaitKind.AGENT_WAIT_KIND_CONTINUING -> t("Continuing")
        AgentWaitKind.AGENT_WAIT_KIND_NO_REPORT -> t("No report yet")
        AgentWaitKind.AGENT_WAIT_KIND_PROMISE -> {
            val end = if (w.hasUntil()) java.util.Date(w.until.seconds * 1000) else null
            val time = end?.let { java.text.DateFormat.getTimeInstance(java.text.DateFormat.SHORT, languageLocale()).format(it) }
            val due = if (end == null || time == null) null else if (end.time > System.currentTimeMillis()) t("due {time}", "time" to time) else t("overdue, due {time}", "time" to time)
            val whoName = who.ifEmpty { t("another agent") }
            when {
                w.detail.isNotEmpty() && due != null -> t("Waiting on {who}: {detail}, {due}", "who" to whoName, "detail" to cut(w.detail), "due" to due)
                w.detail.isNotEmpty() -> t("Waiting on {who}: {detail}", "who" to whoName, "detail" to cut(w.detail))
                due != null -> t("Waiting on {who}, {due}", "who" to whoName, "due" to due)
                else -> t("Waiting on {who}", "who" to whoName)
            }
        }
        // Its turn has just ended, and the host was not asked yet.
        AgentWaitKind.AGENT_WAIT_KIND_UNSPECIFIED -> t("Working")
        else -> if (w.from.isEmpty() || w.from == "user") t("Idle") else t("Idle, waiting for a task from {from}", "from" to who)
    }
}

/** What an idle agent waits for is still coming, from someone else than the user (the desktop's `Bucket::Later`). */
fun waitsForMore(w: AgentWait?): Boolean = w != null && (w.kind in COMING || w.kind == AgentWaitKind.AGENT_WAIT_KIND_ANSWER && w.from != "user")

/**
 * Idle in its chat while a job or a subagent of its own still runs: it is at work, unlike one that waits for somebody. So is
 * one whose turn ended this moment, until the host says what it waits on (a wait of no kind).
 */
fun worksInBackground(a: Agent, w: AgentWait?): Boolean = a.state == AgentState.AGENT_STATE_IDLE && w != null && w.kind in RUNNING

/** An ended agent that is about to be brought back: at work already, for every list. */
fun comesBack(a: Agent): Boolean = !aliveByState(a) && a.hasPendingReopen()

/**
 * Nothing of [a] runs or is about to, it waits for nothing and has no task it hasn't reported on: what it did before is
 * all there is (the desktop's `rests`). Only then is it done, or merged.
 */
fun rests(s: HostState, a: Agent): Boolean {
    val wait = s.agentWaits[a.id]?.kind
    when {
        a.state == AgentState.AGENT_STATE_IDLE -> if (wait in RUNNING || wait in COMING || wait in OWED || s.agents.values.any { helpsNow(it, a) }) return false
        aliveByState(a) || comesBack(a) -> return false
    }
    val last = s.messages.values.filter { it.runId == a.runId && (if (it.type == MessageType.MESSAGE_TYPE_TASK) it.toId == a.id else it.type in REPORTS && it.from.id == a.id) }.maxWithOrNull(MessageOrder)
    if (last?.type == MessageType.MESSAGE_TYPE_TASK) return false
    // The host says "reported" of one that owes nothing; with all its run's messages here, they say it.
    return wait != AgentWaitKind.AGENT_WAIT_KIND_MESSAGE || a.runId in s.messagesLoaded
}

/** Whether [h] is a read-only agent at work for [a]. */
private fun helpsNow(h: Agent, a: Agent) = h.parentId == a.id && h.role in HELPERS && aliveByState(h) && h.state != AgentState.AGENT_STATE_IDLE && h.state != AgentState.AGENT_STATE_UNKNOWN

private val HELPERS = setOf(AgentRole.AGENT_ROLE_REVIEWER, AgentRole.AGENT_ROLE_ASKER, AgentRole.AGENT_ROLE_RESEARCHER)
private val RUNNING = setOf(AgentWaitKind.AGENT_WAIT_KIND_BACKGROUND, AgentWaitKind.AGENT_WAIT_KIND_SUBAGENT, AgentWaitKind.AGENT_WAIT_KIND_UNSPECIFIED)
private val COMING = setOf(
    AgentWaitKind.AGENT_WAIT_KIND_DECLARED, AgentWaitKind.AGENT_WAIT_KIND_AGENTS, AgentWaitKind.AGENT_WAIT_KIND_ASK, AgentWaitKind.AGENT_WAIT_KIND_QUEUED,
    AgentWaitKind.AGENT_WAIT_KIND_NEXT_TASK, AgentWaitKind.AGENT_WAIT_KIND_CONTINUING, AgentWaitKind.AGENT_WAIT_KIND_NO_REPORT,
    AgentWaitKind.AGENT_WAIT_KIND_PROMISE,
)
private val OWED = setOf(AgentWaitKind.AGENT_WAIT_KIND_DIALOG, AgentWaitKind.AGENT_WAIT_KIND_ANSWER)
private val REPORTS = setOf(MessageType.MESSAGE_TYPE_DONE, MessageType.MESSAGE_TYPE_FAILED)

/**
 * How many of [agents] (a run's) a lead is waiting on: 0 unless [lead] is a run's lead and idle. One counts while it works
 * or starts, or is idle on a background command (a gate) with its report still to come; a quiet one, or one that waits, for its lead, a person, a time, a message or an
 * answer, is not at work. An idle lead with this above 0 is not paused: it waits on its workers (the desktop's `workersBusy`).
 */
fun workersBusy(lead: Agent, agents: Collection<Agent>, waits: Map<String, AgentWait>): Int {
    if (lead.role != AgentRole.AGENT_ROLE_ROOT || lead.plain || lead.state != AgentState.AGENT_STATE_IDLE) return 0
    return agents.count { a ->
        // The agents of another run it leads have it as their parent.
        a.id != lead.id && (a.runId == lead.runId || a.parentId == lead.id) &&
            (a.state == AgentState.AGENT_STATE_WORKING || a.state == AgentState.AGENT_STATE_STARTING || worksInBackground(a, waits[a.id]) && waits[a.id]?.reported != true)
    }
}

/** What the agent [w] waits on is called: its title, or its run's when it leads one; the host's name for it when it is not known here. */
fun whoOf(w: AgentWait?, agents: Map<String, Agent>, runs: Map<String, Run>): String =
    if (w == null) "" else (agents[w.fromId] ?: agents.values.find { w.from.isNotEmpty() && it.name == w.from })?.let { shownName(it, runs[it.runId]) } ?: w.from

private fun aliveByState(a: Agent) = a.state != AgentState.AGENT_STATE_EXITED && a.state != AgentState.AGENT_STATE_RETIRED

/**
 * A planner that handed its plan to an executor and stands by: still in its planning phase, not at a prompt or in
 * error, and the executor it handed the work to is alive. The sidebar, the dock and the strip fold it into its
 * executor as a helper. The desktop's `isStandbyPlanner`.
 */
fun isStandbyPlanner(a: Agent, agents: Map<String, Agent>): Boolean {
    if (a.phase != AgentPhase.AGENT_PHASE_PLANNING || a.state == AgentState.AGENT_STATE_NEEDS_INPUT || a.state == AgentState.AGENT_STATE_ERROR || a.executorId.isEmpty()) return false
    val exec = agents[a.executorId] ?: return false
    return aliveByState(exec)
}

/**
 * Whether an agent is live, for the drawer's tree and the strip: working, starting, needing input, limited, in error or
 * unknown; an idle one only when something waits on it, it owes an answer, or it holds on its own; a run's lead and the
 * open agent always. A finished or stopped agent is resting. The desktop's `isActive`.
 */
fun isActive(a: Agent, waiting: Boolean, wait: AgentWait?, keep: Boolean): Boolean {
    if (keep || a.role == AgentRole.AGENT_ROLE_ROOT) return true
    return when (a.state) {
        AgentState.AGENT_STATE_IDLE -> waiting || waitsForMore(wait) || worksInBackground(a, wait)
        AgentState.AGENT_STATE_EXITED, AgentState.AGENT_STATE_RETIRED -> comesBack(a)
        else -> true
    }
}

/** A plain sentence for what an agent is doing, for the tree row (the desktop's `statusSentence`); an idle one says what it waits on when known. */
fun statusSentence(a: Agent, wait: AgentWait? = null, workers: Int = 0, who: String = wait?.from.orEmpty()): String = when (a.state) {
    AgentState.AGENT_STATE_STARTING -> if (wait?.kind == AgentWaitKind.AGENT_WAIT_KIND_DIALOG) waitSentence(wait) else t("Starting up")
    AgentState.AGENT_STATE_IDLE -> when {
        workers > 0 && wait?.kind != AgentWaitKind.AGENT_WAIT_KIND_DIALOG && wait?.kind != AgentWaitKind.AGENT_WAIT_KIND_AGENTS -> tn("Waiting on {n} agent", "Waiting on {n} agents", workers)
        else -> wait?.let { waitSentence(it, who) } ?: t("Idle")
    }
    AgentState.AGENT_STATE_WORKING -> t("Working")
    AgentState.AGENT_STATE_NEEDS_INPUT -> when {
        a.needsInput > 1 && a.stateDetail.isNotEmpty() -> t("Needs you ({count}): {detail}", "count" to a.needsInput, "detail" to a.stateDetail)
        a.needsInput > 1 -> t("Needs you ({count})", "count" to a.needsInput)
        a.stateDetail.isNotEmpty() -> t("Needs you: {detail}", "detail" to a.stateDetail)
        else -> t("Needs you")
    }
    AgentState.AGENT_STATE_EXITED -> when (exitKind(a)) {
        // A planner whose plan another agent carries out is stopped by the host: its part is done.
        ExitKind.Stopped -> if (a.executorId.isEmpty()) t("Stopped") else t("Planned")
        ExitKind.Finished -> t("Finished")
        // The host says why when it can (`reopen failed: …`, `launch failed: …`); exit code -1 with nothing said is a lost terminal.
        ExitKind.Failed -> when {
            a.stateDetail.isNotEmpty() && a.stateDetail != "lost" && a.stateDetail != "exited" -> t("Exited: {detail}", "detail" to a.stateDetail)
            a.stateDetail == "lost" || a.exitCode < 0 -> t("Lost: its terminal is gone")
            else -> t("Exited with code {code}", "code" to a.exitCode)
        }
    }
    AgentState.AGENT_STATE_UNKNOWN -> t("Quiet for a while: state unknown")
    AgentState.AGENT_STATE_RETIRED -> if (a.executorId.isEmpty()) t("Retired: stopped on purpose, a message wakes it") else t("Planned: another agent carries it out")
    AgentState.AGENT_STATE_LIMITED -> if (a.model.startsWith("local/")) (if (a.stateDetail.isNotEmpty()) t("Waits for its local model: {detail}", "detail" to a.stateDetail) else t("Waits for its local model")) else if (a.stateDetail.isNotEmpty()) t("Hit a usage limit: {detail}; switch it to another model to go on", "detail" to a.stateDetail) else t("Hit a usage limit; switch it to another model to go on")
    AgentState.AGENT_STATE_ERROR -> if (a.stateDetail.isNotEmpty()) t("Its last turn ended in an error: {detail}", "detail" to a.stateDetail) else t("Its last turn ended in an error")
    else -> t("Unknown")
}

/** A super project's own folder on the host (`<state>/groups/<name>`), where its leads run. */
fun isGroupFolder(repo: String, name: String): Boolean = repo.endsWith("/groups/$name") || repo.endsWith("\\groups\\$name")

private val SLASHED_DRIVE = Regex("(^|\n)([A-Za-z]):/(.*)$")

/** A project's folder or key as this phone kept it, with a Windows folder as hosts spell it since 0.13.1: before, a project's leads stood under `C:/x`. */
fun oneKey(key: String): String = SLASHED_DRIVE.replace(key) { m -> m.groupValues.let { "${it[1]}${it[2].uppercase()}:\\${it[3].replace('/', '\\')}" } }

/** The last folder of a repository path. */
fun repoName(repo: String): String = repo.trimEnd('/', '\\').substringAfterLast('/').substringAfterLast('\\').ifEmpty { repo }

enum class WaitingKind { Plan, Question, Input, Pr, Lead }

/**
 * Something that waits on the user: [agent] wrote the plan or asked the question ([message]), or is stopped at a
 * prompt in its terminal (no message), or owns a pull request the user merges ([prUrl], [detail] "#12"; no message), or leads
 * the run another lead asks to take over ([Run.getLeadRequest]).
 */
data class Waiting(val kind: WaitingKind, val agent: Agent, val run: Run?, val message: Message?, val prUrl: String = "", val detail: String = "") {
    /** What tells this row from the agent's other rows of the same kind: its message, its pull request, else the agent (a list key). */
    val key: String get() = message?.id ?: prUrl.ifEmpty { if (kind == WaitingKind.Lead) run?.id ?: agent.id else agent.id }
}

/** Where a row of the waiting list opens: a pull request in its owner's Details (where the pull requests are), a prompt in the terminal unless the host holds it ([permissions]: its card is in the chat), the rest in the messages. */
fun Waiting.tab(permissions: List<PendingPermission>): Tab = when (kind) {
    WaitingKind.Pr -> Tab.Details
    WaitingKind.Input -> if (atCliPrompt()) answerTab(Tab.Terminal, permissions, agent.id) else Tab.Messages
    else -> Tab.Messages
}

/** [tab] for [agentId], or its chat when that would be its terminal while a card there answers what it asks. */
fun answerTab(tab: Tab, permissions: List<PendingPermission>, agentId: String): Tab =
    if (tab == Tab.Terminal && promptsFor(permissions, agentId).isNotEmpty()) Tab.Chat else tab

/**
 * Whether an INPUT row is a prompt at the agent's CLI (answered in its terminal). One of an agent that is not at a prompt is a
 * request the host holds for the user on the agent's call (a root pairing a host): its card is in the messages.
 */
fun Waiting.atCliPrompt(): Boolean = kind == WaitingKind.Input && agent.state == AgentState.AGENT_STATE_NEEDS_INPUT

/**
 * What waits on the user (what `mesh status` calls waiting rows, for the person): a plan or a question sent to the
 * run's lead that nobody has answered since, from an agent that is still there to hear the answer, and every
 * lead or plain agent stopped at a prompt in its terminal (a worker's prompt is its lead's to answer first: only the host's
 * list knows when that hold has ended). The user may answer in the lead's place, and the lead answering
 * first closes the item. Plans and questions come oldest first, then the prompts.
 */
fun waitingOnYou(runs: Map<String, Run>, agents: Map<String, Agent>, messages: Map<String, Message>): List<Waiting> {
    val byRun = messages.values.groupBy { it.runId }
    val items = ArrayList<Waiting>()
    for (run in runs.values) {
        if (run.status != RunStatus.RUN_STATUS_OPEN) continue
        val lead = leadOf(agents.values.filter { it.runId == run.id }) ?: continue
        val msgs = byRun[run.id].orEmpty()
        for (m in msgs) {
            val kind = when (m.type) {
                MessageType.MESSAGE_TYPE_PLAN -> WaitingKind.Plan
                MessageType.MESSAGE_TYPE_QUESTION -> WaitingKind.Question
                else -> continue
            }
            if (m.toId != lead.id) continue
            val author = agents[m.from.id] ?: continue
            if (author.state == AgentState.AGENT_STATE_EXITED) continue
            val answered = msgs.any { it.type == MessageType.MESSAGE_TYPE_ANSWER && it.toId == author.id && isBefore(m, it) }
            if (!answered) items.add(Waiting(kind, author, run, m))
        }
    }
    items.sortWith { a, b -> MessageOrder.compare(a.message!!, b.message!!) }
    val prompts = agents.values
        .filter { it.state == AgentState.AGENT_STATE_NEEDS_INPUT && it.parentId.isEmpty() && runs[it.runId]?.status == RunStatus.RUN_STATUS_OPEN }
        .sortedWith(AgentOrder)
        .map { Waiting(WaitingKind.Input, it, runs[it.runId], null) }
    return items + prompts
}

/** The host's `ListWaiting` rows as screens show them; a row whose agent the app doesn't know (yet) is left out. */
fun waitingFrom(list: List<dev.agentmesh.gen.agentmesh.v1.Waiting>, runs: Map<String, Run>, agents: Map<String, Agent>, onlyForUser: Boolean = true): List<Waiting> = list.mapNotNull { w ->
    // Not set for a worker's plan or question to a lead that decides it: the run's own view shows it, the user's lists do not.
    if (onlyForUser && !w.forUser) return@mapNotNull null
    val agent = agents[w.agentId] ?: return@mapNotNull null
    val kind = when (w.kind) {
        dev.agentmesh.gen.agentmesh.v1.WaitingKind.WAITING_KIND_PLAN -> WaitingKind.Plan
        dev.agentmesh.gen.agentmesh.v1.WaitingKind.WAITING_KIND_QUESTION -> WaitingKind.Question
        dev.agentmesh.gen.agentmesh.v1.WaitingKind.WAITING_KIND_INPUT -> WaitingKind.Input
        dev.agentmesh.gen.agentmesh.v1.WaitingKind.WAITING_KIND_PR -> WaitingKind.Pr
        dev.agentmesh.gen.agentmesh.v1.WaitingKind.WAITING_KIND_HAND_OVER -> WaitingKind.Lead
        else -> return@mapNotNull null
    }
    Waiting(kind, agent, runs[w.runId.ifEmpty { agent.runId }], if (w.hasMessage()) w.message else null, w.prUrl, w.detail)
}

/**
 * What waits on the user: the host's own answer (`ListWaiting`, so both apps agree) once it has given one, and until then
 * (or on a host too old to have the action) what [waitingOnYou] derives from the messages: that fallback knows nothing of `for_user`, so for
 * a moment after connecting a worker's plan to a lead that decides it can show, until the host's list replaces it.
 */
fun waitingFor(s: HostState): List<Waiting> = s.waiting?.let { waitingFrom(it, s.runs, s.agents) } ?: waitingOnYou(s.runs, s.agents, s.messages)

/** Everything the host says waits, the user's or not (a lead's own view of a worker's plan it decides), for the run's chat: its card is open to answer. */
fun waitingAllFor(s: HostState): List<Waiting> = s.waiting?.let { waitingFrom(it, s.runs, s.agents, onlyForUser = false) } ?: waitingOnYou(s.runs, s.agents, s.messages)

fun Agent.lastActivityMillis(): Long = if (hasLastActivity()) lastActivity.toMillis() else createdMillis

/** One line of the host screen's list: a run's header, or an agent in its run's tree. */
sealed interface Row {
    val key: String
}

class RunRow(val run: Run, val needsInput: Int, val live: Int, val expanded: Boolean) : Row {
    override val key get() = "run:${run.id}"
}

/**
 * [guides] has one entry per ancestor level: true when that ancestor has a later sibling, so the row draws a
 * vertical line there; [last] says whether this agent is its parent's last child (an elbow, not a tee).
 */
class AgentRow(val agent: Agent, val depth: Int, val guides: List<Boolean>, val last: Boolean) : Row {
    override val key get() = "agent:${agent.id}"
}

/** The trees as a flat list for a lazy column; a collapsed run shows only its header. */
fun flatten(trees: List<RunTree>, expanded: (Run) -> Boolean): List<Row> {
    val rows = ArrayList<Row>()
    for (t in trees) {
        val open = expanded(t.run)
        rows.add(RunRow(t.run, t.needsInput, t.live, open))
        if (!open) continue
        fun add(n: TreeNode, depth: Int, guides: List<Boolean>, last: Boolean) {
            rows.add(AgentRow(n.agent, depth, guides, last))
            n.children.forEachIndexed { i, c -> add(c, depth + 1, if (depth == 0) guides else guides + !last, i == n.children.lastIndex) }
        }
        t.roots.forEachIndexed { i, r -> add(r, 0, emptyList(), i == t.roots.lastIndex) }
    }
    return rows
}

/** The messages an agent sent or was sent, oldest first. */
/** How the task begins that the host gives an Operator the user wrote nothing to yet (`setup.go`, `setupHello`): between the two of them, never shown. */
private const val SETUP_HELLO = "The user has just opened this chat and written nothing yet." // lang:ok: matched against the host's text

fun messagesOf(messages: Map<String, Message>, agentId: String): List<Message> =
    messages.values.filter { (it.toId == agentId || it.from.id == agentId) && !it.body.startsWith(SETUP_HELLO) }.sortedWith(MessageOrder)

fun messageLabel(type: MessageType): String = when (type) {
    MessageType.MESSAGE_TYPE_TASK -> t("Task")
    MessageType.MESSAGE_TYPE_PLAN -> t("Plan")
    MessageType.MESSAGE_TYPE_QUESTION -> t("Question")
    MessageType.MESSAGE_TYPE_NOTIFY -> t("Notification")
    MessageType.MESSAGE_TYPE_ANSWER -> t("Answer")
    MessageType.MESSAGE_TYPE_DONE -> t("Report")
    MessageType.MESSAGE_TYPE_FAILED -> t("Failed")
    MessageType.MESSAGE_TYPE_INFO -> t("Info")
    MessageType.MESSAGE_TYPE_WAIT -> t("Waiting")
    else -> t("Message")
}

private val DOORBELL = Regex("""^📬\s*\[mesh]\s*(.*)$""", RegexOption.DOT_MATCHES_ALL)
private val DOORBELL_MANY = Regex("""^(\d+) messages \(ref """)
private val DOORBELL_FROM = Regex("""^([A-Za-z][A-Za-z ]*?) from (.+?)(?: \(ref [^)]*\))?(?::.*)?$""", RegexOption.DOT_MATCHES_ALL)

/**
 * A line the CLI recorded or the host reports as an agent's activity, with the mesh's doorbell envelope made readable:
 * "📬 [mesh] plan from restocked-at (ref ab12): run `mesh inbox` …" is "Plan from restocked-at". Any other text is as it was.
 */
fun tidyDoorbell(text: String): String {
    val body = DOORBELL.find(text.trim())?.groupValues?.get(1)?.trim() ?: return text
    // Two or more messages ring together: "3 messages (ref t: task from x, plan from y): run `mesh inbox`".
    DOORBELL_MANY.find(body)?.let { return tn("{n} messages", "{n} messages", it.groupValues[1].toInt()) }
    val m = DOORBELL_FROM.find(body) ?: return body
    return doorbellHeading(m.groupValues[1].trim(), m.groupValues[2].trim())
}

/** "Plan from restocked-at": a whole sentence for each kind of message, as each language words it its own way. */
private fun doorbellHeading(kind: String, from: String): String = when (kind.lowercase()) {
    "task" -> t("Task from {from}", "from" to from)
    "plan" -> t("Plan from {from}", "from" to from)
    "question" -> t("Question from {from}", "from" to from)
    "answer" -> t("Answer from {from}", "from" to from)
    "done" -> t("Done from {from}", "from" to from)
    "failed" -> t("Failed from {from}", "from" to from)
    "info" -> t("Info from {from}", "from" to from)
    "wait" -> t("Wait from {from}", "from" to from)
    "notify" -> t("Notify from {from}", "from" to from)
    else -> "${kind.replaceFirstChar { it.uppercase() }} from $from" // lang:ok: a kind this app doesn't know
}
