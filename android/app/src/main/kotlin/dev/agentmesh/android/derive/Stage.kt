package dev.agentmesh.android.derive

import dev.agentmesh.android.lang.en
import dev.agentmesh.android.lang.t

import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.PlanItem
import dev.agentmesh.gen.agentmesh.v1.Run

/** Where an agent is in its work, in one word: the desktop's `stage.ts` and the host's `AgentStage` (`daemon/internal/daemon/stage.go`). */
enum class Stage(val word: String, val rank: Int) {
    Planning(en("Planning"), 2),
    Building(en("Building"), 2),
    Review(en("Review"), 1),
    Checks(en("Checks"), 1),
    Needs(en("Needs you"), 0),
    Done(en("Done"), 4),
    Failed(en("Failed"), 0),
}

/** How urgent an agent with no stage is, between the working ones and the done ones. */
const val NO_STAGE_RANK = 3

/**
 * A short name for a card, two to four words: the one its starter wrote (`spawn --title`), else the agent's name without its repo's prefix, in words ("agent-mesh-knowledge-vault"
 * in the repo `agent-mesh` is "Knowledge vault"). A name that is only the repo, or has no repo prefix, is read as it is.
 */
fun shortName(a: Agent): String = shortName(a.name, a.repo, a.title)

/** An agent's name as people know it: a lead by its run's title, the host's own helper as the Operator, another by its [shortName]. */
fun shownName(a: Agent, run: Run?): String = if (!isLead(a)) shortName(a) else if (run?.setup == true) t("Operator") else run?.title.orEmpty().ifEmpty { shortName(a) }

/** A notice's title ("shop-api-cart answered you") with the agent's name as people know it. */
fun shownTitle(title: String, a: Agent?, run: Run?): String = if (a != null && title.startsWith(a.name + " ")) shownName(a, run) + title.removePrefix(a.name) else title

/** [shortName] from a name and its repo path (the run overview's workers carry no repo of their own). */
fun shortName(name: String, repoPath: String, title: String = ""): String {
    if (title.isNotBlank()) return title.trim()
    val repo = repoName(repoPath)
    var rest = name
    // General's agents are named general-* though its folder is setup: strip either prefix there.
    for (prefix in if (repo == "setup") listOf("general", repo) else listOf(repo)) {
        if (prefix.isNotEmpty() && rest.startsWith("$prefix-", ignoreCase = true) && rest.length > prefix.length + 1) { rest = rest.substring(prefix.length + 1); break }
    }
    val words = rest.replace(Regex("[-_]+"), " ").trim()
    return if (words.isEmpty()) name else words.replaceFirstChar { it.uppercase() }
}

/** How far a todo list is, for the bar of a card. */
class TodoBar(val done: Int, val total: Int, val current: String?)

/** The bar of a todo list, nothing without one. */
fun todoBar(plan: List<PlanItem>): TodoBar? =
    if (plan.isEmpty()) null else TodoBar(plan.count { it.status == "completed" }, plan.size, plan.firstOrNull { it.status == "in_progress" }?.content)
