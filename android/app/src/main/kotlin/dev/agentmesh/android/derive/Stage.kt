package dev.agentmesh.android.derive

import dev.agentmesh.android.notify.Tab
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentPhase
import dev.agentmesh.gen.agentmesh.v1.AgentRole
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.AgentWait
import dev.agentmesh.gen.agentmesh.v1.AgentWaitKind
import dev.agentmesh.gen.agentmesh.v1.Message
import dev.agentmesh.gen.agentmesh.v1.MessageType
import dev.agentmesh.gen.agentmesh.v1.PlanItem

/**
 * Where an agent is in its work, in one word the cards colour: the desktop's `stage.ts` and the host's `AgentStage`
 * (`daemon/internal/daemon/stage.go`), the same rule and the same table in the tests. First match wins. The agent card of the
 * live screen builds on this file.
 */
enum class Stage(val word: String, val rank: Int, val hint: String) {
    Planning("Planning", 2, "Reading the code and writing its plan"),
    Building("Building", 2, "Making the change"),
    Review("Review", 1, "Reviewers are on its pull request"),
    Checks("Checks", 1, "Waiting on the checks or a gate slot"),
    Needs("Needs you", 0, "Waiting on you: a plan, a question or a prompt"),
    Done("Done", 4, "Reported its task done"),
    Failed("Failed", 0, "Its task failed, or it stopped on an error"),
}

/** How urgent a card with no stage is, between the working ones and the done ones. */
const val NO_STAGE_RANK = 3

/** What a stage is read from besides the agent. */
class StageFacts(
    /** What waits on the user for this agent: a plan, a question or a tool prompt (not a pull request). */
    val ask: Waiting? = null,
    /** What the agent waits on while it is idle (`ListAgentWaits`). */
    val wait: AgentWait? = null,
    /** Its report to its parent for its current task (done or failed), if any. */
    val report: Message? = null,
    /** The live reviewers and askers that work for it. */
    val helpers: List<Agent> = emptyList(),
    /** It has an open pull request: only then is a background command its checks (before one it is still building). */
    val pr: Boolean = false,
)

fun stageOf(a: Agent, f: StageFacts): Stage? {
    // A dialog only the terminal answers is the user's too (the wait may be a read behind a state that moved on).
    val dialog = f.wait?.kind == AgentWaitKind.AGENT_WAIT_KIND_DIALOG && (a.state == AgentState.AGENT_STATE_IDLE || a.state == AgentState.AGENT_STATE_STARTING)
    if (f.ask != null || dialog || (a.state == AgentState.AGENT_STATE_NEEDS_INPUT && a.needsInput > 0)) return Stage.Needs
    if (a.state == AgentState.AGENT_STATE_ERROR || f.report?.type == MessageType.MESSAGE_TYPE_FAILED) return Stage.Failed
    val busy = a.state == AgentState.AGENT_STATE_WORKING || a.state == AgentState.AGENT_STATE_STARTING
    if (f.report?.type == MessageType.MESSAGE_TYPE_DONE && !busy) return Stage.Done
    if (f.helpers.isNotEmpty()) return Stage.Review
    val w = f.wait
    val waiting = w != null && (w.kind == AgentWaitKind.AGENT_WAIT_KIND_BACKGROUND || w.kind == AgentWaitKind.AGENT_WAIT_KIND_DECLARED)
    if (waiting && f.pr) return Stage.Checks
    if (a.phase == AgentPhase.AGENT_PHASE_PLANNING && a.state != AgentState.AGENT_STATE_EXITED && a.state != AgentState.AGENT_STATE_RETIRED) return Stage.Planning
    // A command it started runs; a wait it declared may be for a message.
    if (w?.kind == AgentWaitKind.AGENT_WAIT_KIND_BACKGROUND) return Stage.Building
    if (a.state == AgentState.AGENT_STATE_WORKING) return Stage.Building
    return null
}

private fun firstLine(s: String) = s.lineSequence().firstOrNull { it.isNotBlank() }?.trim()?.take(80) ?: ""

/** A few words on what the stage means for this agent, shown after the word: the tool in hand, what the user owes, what runs. */
fun stageNote(stage: Stage?, a: Agent, f: StageFacts): String = when (stage) {
    Stage.Needs -> if (f.ask == null && f.wait?.kind == AgentWaitKind.AGENT_WAIT_KIND_DIALOG) "at a dialog in its terminal" else when (f.ask?.kind) {
        WaitingKind.Plan -> "plan waiting for approval"
        WaitingKind.Question -> "question waiting"
        else -> if (f.ask != null && !f.ask.atCliPrompt()) firstLine(f.ask.detail) else a.stateDetail.ifEmpty { "stopped at a prompt" }
    }
    Stage.Failed -> f.report?.let { firstLine(it.body) } ?: "its last turn ended in an error"
    Stage.Done -> "reported done"
    Stage.Review -> if (f.helpers.size == 1) f.helpers[0].about.ifEmpty { "a reviewer is working" } else "${f.helpers.size} reviewers working"
    Stage.Checks -> firstLine(f.wait?.detail ?: "").ifEmpty { "checks pending" }
    Stage.Planning -> "writing its plan"
    Stage.Building -> f.wait.takeIf { !f.pr }?.let { if (it.kind == AgentWaitKind.AGENT_WAIT_KIND_BACKGROUND) "running checks" else firstLine(it.detail).ifEmpty { "running checks" } } ?: tidyDoorbell(a.stateDetail)
    null -> ""
}

/**
 * Where the stage word goes when it is tapped: Needs you to the terminal (a prompt) or the messages (a plan, a question),
 * Planning to the chat, Review to the pull requests in Details. The rest are no link.
 */
fun stageTab(stage: Stage?, f: StageFacts): Tab? = when (stage) {
    Stage.Needs -> if (f.ask == null || f.ask.atCliPrompt()) Tab.Terminal else Tab.Messages
    Stage.Planning -> Tab.Messages
    Stage.Review -> Tab.Details
    else -> null
}

/** The live reviewers, askers and researchers that work for an agent. */
fun helpersOf(a: Agent, agents: Collection<Agent>): List<Agent> = agents.filter {
    (it.role == AgentRole.AGENT_ROLE_REVIEWER || it.role == AgentRole.AGENT_ROLE_ASKER || it.role == AgentRole.AGENT_ROLE_RESEARCHER) && it.parentId == a.id &&
        it.state != AgentState.AGENT_STATE_EXITED && it.state != AgentState.AGENT_STATE_RETIRED && it.state != AgentState.AGENT_STATE_IDLE
}

/**
 * A short name for a card, two to four words: the one its starter wrote (`spawn --title`), else the agent's name without its repo's prefix, in words ("agent-mesh-knowledge-vault"
 * in the repo `agent-mesh` is "Knowledge vault"). A name that is only the repo, or has no repo prefix, is read as it is.
 */
fun shortName(a: Agent): String = shortName(a.name, a.repo, a.title)

/** [shortName] from a name and its repo path (the run overview's workers carry no repo of their own). */
fun shortName(name: String, repoPath: String, title: String = ""): String {
    if (title.isNotBlank()) return title.trim()
    val repo = repoName(repoPath)
    var rest = name
    if (repo.isNotEmpty() && rest.startsWith("$repo-", ignoreCase = true) && rest.length > repo.length + 1) rest = rest.substring(repo.length + 1)
    val words = rest.replace(Regex("[-_]+"), " ").trim()
    return if (words.isEmpty()) name else words.replaceFirstChar { it.uppercase() }
}

/** How far a todo list is, for the bar of a card. */
class TodoBar(val done: Int, val total: Int, val current: String?)

/** The bar of a todo list, nothing without one. */
fun todoBar(plan: List<PlanItem>): TodoBar? =
    if (plan.isEmpty()) null else TodoBar(plan.count { it.status == "completed" }, plan.size, plan.firstOrNull { it.status == "in_progress" }?.content)

/** Whether two repo paths name the same folder (a trailing slash does not matter). */
fun sameRepo(a: String, b: String): Boolean = a.trimEnd('/', '\\') == b.trimEnd('/', '\\')
