package dev.agentmesh.android.derive

import dev.agentmesh.android.lang.en
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tr

import dev.agentmesh.gen.agentmesh.v1.AgentRole
import dev.agentmesh.gen.agentmesh.v1.AgentStage
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.OverviewAgent
import dev.agentmesh.gen.agentmesh.v1.PullRequest
import dev.agentmesh.gen.agentmesh.v1.RunOverview

/**
 * The run's panel as a pipeline, pure over the host's `RunOverview`: the desktop's `pipeline.ts`, case for case
 * (`PipelineTest`). For each change worker, where it is on the road to a merged pull request, in five discrete steps, and what
 * it does there. The stage and its phrase are the host's (`stage.go`). Nothing here asks the host for anything.
 */

/** The road of a change: a pull request merged to main is the finish line. */
val CHANGE_STEPS = listOf(en("Plan"), en("Build"), en("Review"), en("Checks"), en("Merged"))

/** The shorter road of a worker with no pull request (research, a question): it works, reports, and is done. */
val WORK_STEPS = listOf(en("Working"), en("Report"), en("Done"))

private const val PLAN = 0
private const val BUILD = 1
private const val REVIEW = 2
private const val CHECKS = 3
private const val MERGE = 4

/** What a row's colour comes from: its stage, or the two the road adds ("merged", and "at rest" for an idle worker). */
enum class Tone { Planning, Building, Review, Checks, Needs, Done, Failed, Merged, Rest }

private fun Stage.tone(): Tone = when (this) {
    Stage.Planning -> Tone.Planning
    Stage.Building -> Tone.Building
    Stage.Review -> Tone.Review
    Stage.Checks -> Tone.Checks
    Stage.Needs -> Tone.Needs
    Stage.Done -> Tone.Done
    Stage.Failed -> Tone.Failed
}

class PipelineRow(
    val agentId: String,
    /** The short name; the full `about` is the long press. */
    val title: String,
    val about: String,
    val change: Boolean,
    val steps: List<String>,
    /** The step the ring is on; `steps.size` when every step is passed. */
    val at: Int,
    val tone: Tone,
    /** The word beside the title: the stage's, or "Ready to merge", "Held by you", "Fixing". */
    val word: String,
    /** What it is doing, one line, from live facts (never prose the worker wrote about itself). */
    val doing: String,
    /** The newest open pull request, else the merged one. */
    val pr: PullRequest?,
    /** Needs the user: an overlay on whichever step it stopped at, not a step. */
    val needs: Boolean,
    /** Its urgency for the user, 0 first (the dock's order). */
    val rank: Int,
)

class MergedRow(
    /** Empty when the worker is no longer in the overview. */
    val agentId: String,
    val title: String,
    val number: Int,
    val url: String,
)

class Pipeline(
    /** The workers still on their way (or at rest), most urgent first. */
    val rows: List<PipelineRow>,
    /** The merged pull requests, newest first. */
    val recent: List<MergedRow>,
    /** Change workers whose pull request is merged, and all change workers: "2 of 6 merged". */
    val merged: Int,
    val total: Int,
    /** One tone per change worker, merged first: the run bar. */
    val segments: List<Tone>,
    /** Work the lead holds for later. */
    val backlog: Int,
)

private fun stageOfOverview(s: AgentStage): Stage? = when (s) {
    AgentStage.AGENT_STAGE_PLANNING -> Stage.Planning
    AgentStage.AGENT_STAGE_BUILDING -> Stage.Building
    AgentStage.AGENT_STAGE_REVIEW -> Stage.Review
    AgentStage.AGENT_STAGE_CHECKS -> Stage.Checks
    AgentStage.AGENT_STAGE_NEEDS_YOU -> Stage.Needs
    AgentStage.AGENT_STAGE_DONE -> Stage.Done
    AgentStage.AGENT_STAGE_FAILED -> Stage.Failed
    else -> null
}

private fun firstLineOf(s: String) = s.lineSequence().firstOrNull { it.isNotBlank() }?.trim().orEmpty()
private fun line(vararg parts: String) = parts.map(::firstLineOf).firstOrNull { it.isNotEmpty() }.orEmpty()

/** A worker's pull request for the road: an open one, else (only when it works on nothing new) the merged one; closed ones are not on it. */
private fun prOf(a: OverviewAgent, stage: Stage?, rests: Boolean): PullRequest? {
    a.pullRequestsList.firstOrNull { it.state == "open" || it.state == "unknown" }?.let { return it }
    return if (rests && (stage == null || stage == Stage.Done)) a.pullRequestsList.firstOrNull { it.state == "merged" } else null
}

/** The step a worker with no signal of its own stands at: the checks of an open pull request, else ready to merge. */
private fun afterBuild(pr: PullRequest): Pair<Int, String> = when {
    pr.checks == "failing" -> CHECKS to en("Checks failing")
    pr.checks == "pending" -> CHECKS to en("Checks")
    else -> MERGE to if (pr.held) en("Held by you") else en("Ready to merge")
}

private fun rowOf(a: OverviewAgent, title: String, said: String?, rests: Boolean): PipelineRow {
    val stage = stageOfOverview(a.stage)
    val pr = prOf(a, stage, rests)
    fun row(change: Boolean, steps: List<String>, at: Int, tone: Tone, word: String, doing: String, rank: Int) =
        PipelineRow(a.agentId, title, a.about, change, steps, at, tone, word, if (doing.equals(title, ignoreCase = true)) "" else doing, pr, stage == Stage.Needs, rank)
    if (pr?.state == "merged") return row(true, CHANGE_STEPS, CHANGE_STEPS.size, Tone.Merged, en("Merged"), t("{number} merged", "number" to "#${pr.number}"), 5)
    // No pull request: a worker that reported has done its job (the short road); an idle one waits for a task.
    if (pr == null && (stage == Stage.Done || stage == null)) {
        if (rests && (stage == Stage.Done || a.report.isNotEmpty())) return row(false, WORK_STEPS, WORK_STEPS.size, Tone.Done, said ?: en("Done"), line(a.report, a.stageDetail, a.about), Stage.Done.rank)
        val word = said ?: if (a.state == AgentState.AGENT_STATE_STARTING) en("Starting") else en("Idle")
        val doing = if (said != null) line(a.about) else line(a.now, a.about)
        // The word already says it: a line that only repeats it is left out.
        return row(false, WORK_STEPS, 0, Tone.Rest, word, if (doing.equals(word, ignoreCase = true)) "" else doing, NO_STAGE_RANK)
    }
    var at: Int
    var word = stage?.word.orEmpty()
    var doing = line(a.stageDetail, a.now, a.about)
    when (stage) {
        Stage.Planning -> at = PLAN
        Stage.Building -> {
            at = BUILD
            // Review feedback or a failed check sent it back to the branch: the pointer stays where the work is.
            if (pr != null) word = en("Fixing")
            doing = line(a.now, a.stageDetail, a.about)
        }
        Stage.Review -> at = REVIEW
        Stage.Checks -> at = CHECKS
        // Where it stopped: a plan before any code; with a pull request, at its checks or its review.
        Stage.Needs -> at = if (pr == null) (if (Regex("^plan\\b", RegexOption.IGNORE_CASE).containsMatchIn(a.stageDetail)) PLAN else BUILD) else if (pr.checks == "pending" || pr.checks == "failing") CHECKS else REVIEW
        Stage.Failed -> at = if (pr != null) CHECKS else BUILD
        else -> {
            // Done with a pull request still open (or an open one at rest): ready for the lead to merge, unless its checks say otherwise.
            val next = afterBuild(pr!!)
            at = next.first
            word = next.second
            val number = "#${pr.number}"
            doing = if (pr.checks.isNotEmpty()) t("{number}, checks {checks}", "number" to number, "checks" to pr.checks) else number
        }
    }
    // Review is ticked only once a review round ran: an open pull request nobody reviewed stays at the Review step.
    val atMerge = at == MERGE
    if (pr != null && !a.reviewed && at > REVIEW) {
        at = REVIEW
        if (word == en("Ready to merge") || word == en("Checks")) word = en("Not reviewed")
    }
    val resting = stage == Stage.Done || stage == null
    // At rest, failing checks are a failure for the eye and the order; otherwise the step says it (ready to merge, or at its checks).
    val failing = resting && pr?.checks == "failing"
    val tone = if (failing) Tone.Failed else if (resting) (if (atMerge) Tone.Review else Tone.Checks) else stage!!.tone()
    // The word is the agent's row's; what is to be said of a pull request at rest goes to the line below.
    if (said != null && resting && word.isNotEmpty() && tr(word) != said) doing = listOf(tr(word), doing).filter { it.isNotEmpty() }.joinToString(", ")
    return row(true, CHANGE_STEPS, at, tone, said ?: word, doing, if (failing) Stage.Failed.rank else if (resting) 1 else stage!!.rank)
}

/** The pipeline of a run from its overview; [repo] is the run's project, which short names drop from a worker's name. [said]: the word an agent's row has for it, so one state reads as one word everywhere; [named]: its name there, which knows the agent's own repo; [rests]: whether nothing of it goes on or is owed. */
fun pipelineOf(o: RunOverview, repo: String, named: (agentId: String) -> String? = { null }, rests: (agentId: String) -> Boolean = { true }, returns: (agentId: String) -> Boolean = { false }, said: (agentId: String) -> String? = { null }): Pipeline {
    val seen = HashSet<String>()
    val rows = ArrayList<PipelineRow>()
    for (a in o.troubleList + o.workingList + o.idleList) {
        if (a.role != AgentRole.AGENT_ROLE_WORKER || !seen.add(a.agentId)) continue
        rows.add(rowOf(a, named(a.agentId) ?: shortName(a.name, repo, a.title), said(a.agentId), rests(a.agentId)))
    }
    val byId = rows.associateBy { it.agentId }
    val recent = ArrayList<MergedRow>()
    val listed = HashSet<String>()
    fun add(agentId: String, title: String, pr: PullRequest) {
        // Keyed on the URL, else the agent and number: two merged pull requests with no URL are two.
        if (!listed.add(pr.url.ifEmpty { "${pr.agentId}#${pr.number}" })) return
        recent.add(MergedRow(agentId, title, pr.number, pr.url))
    }
    for (p in o.donePrsList) {
        val pr = p.pullRequest
        if (pr.state != "merged") continue
        val row = byId[pr.agentId]
        // An earlier one of a worker with an open row, or of one about to be brought back, doesn't make it done.
        if (if (row != null) row.tone != Tone.Merged else returns(pr.agentId)) continue
        add(row?.agentId.orEmpty(), row?.title ?: shortName(p.agentName, repo), pr)
    }
    // A merged pull request the overview's done list does not carry (the lists are separate reads of the same state).
    for (r in rows) if (r.tone == Tone.Merged && r.pr != null) add(r.agentId, r.title, r.pr)
    val live = rows.filter { it.tone != Tone.Merged }.sortedWith(compareBy<PipelineRow> { it.rank }.thenBy { it.title.lowercase() })
    val changes = live.filter { it.change }
    return Pipeline(
        rows = live, recent = recent, merged = recent.size, total = recent.size + changes.size,
        segments = List(recent.size) { Tone.Merged } + changes.map { it.tone }, backlog = o.backlogCount,
    )
}

/** "2 of 6 merged", empty when no change worker is in the run. */
fun mergedText(p: Pipeline): String = if (p.total > 0) t("{merged} of {total} merged", "merged" to p.merged, "total" to p.total) else ""
