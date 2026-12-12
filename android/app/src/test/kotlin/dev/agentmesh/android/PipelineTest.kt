package dev.agentmesh.android

import dev.agentmesh.android.derive.CHANGE_STEPS
import dev.agentmesh.android.derive.Tone
import dev.agentmesh.android.derive.WORK_STEPS
import dev.agentmesh.android.derive.mergedText
import dev.agentmesh.android.derive.pipelineOf
import dev.agentmesh.gen.agentmesh.v1.AgentRole
import dev.agentmesh.gen.agentmesh.v1.AgentStage
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.BacklogItem
import dev.agentmesh.gen.agentmesh.v1.OverviewAgent
import dev.agentmesh.gen.agentmesh.v1.OverviewPR
import dev.agentmesh.gen.agentmesh.v1.PullRequest
import dev.agentmesh.gen.agentmesh.v1.RunOverview
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

/** The run's pipeline, case for case with the desktop's `pipeline.test.ts`. */
class PipelineTest {
    private fun pr(number: Int = 7, state: String = "open", checks: String = "", held: Boolean = false, agentId: String = "") =
        PullRequest.newBuilder().setNumber(number).setUrl("https://x/pull/$number").setState(state).setChecks(checks).setHeld(held).setAgentId(agentId).build()

    private fun agent(
        id: String, name: String, stage: AgentStage = AgentStage.AGENT_STAGE_UNSPECIFIED, detail: String = "", now: String = "", report: String = "",
        prs: List<PullRequest> = emptyList(), role: AgentRole = AgentRole.AGENT_ROLE_WORKER, state: AgentState = AgentState.AGENT_STATE_UNKNOWN, reviewed: Boolean = false,
    ) = OverviewAgent.newBuilder().setAgentId(id).setName(name).setRole(role).setStage(stage).setStageDetail(detail).setNow(now).setReport(report).setState(state).setReviewed(reviewed).addAllPullRequests(prs).build()

    private fun run(working: List<OverviewAgent> = emptyList(), idle: List<OverviewAgent> = emptyList(), done: List<OverviewPR> = emptyList(), backlog: Int = 0) =
        pipelineOf(
            RunOverview.newBuilder().addAllWorking(working).addAllIdle(idle).addAllDonePrs(done).apply { repeat(backlog) { addBacklog(BacklogItem.newBuilder().setId("k$it")) } }.build(),
            "/w/app",
        )

    @Test fun `puts the pointer on the step the stage says, most urgent first`() {
        val p = run(working = listOf(
            agent("a", "app-vault-search", AgentStage.AGENT_STAGE_PLANNING),
            agent("b", "app-migration", AgentStage.AGENT_STAGE_BUILDING, now = "running the tests"),
            agent("c", "app-ui", AgentStage.AGENT_STAGE_REVIEW, detail = "round 2 · 1 of 3 answered", prs = listOf(pr())),
            agent("d", "app-gates", AgentStage.AGENT_STAGE_CHECKS, detail = "waiting for a gate slot", prs = listOf(pr(8)), reviewed = true),
        ))
        assertEquals(mapOf("a" to 0, "b" to 1, "c" to 2, "d" to 3), p.rows.associate { it.agentId to it.at })
        assertTrue(p.rows.all { it.steps == CHANGE_STEPS })
        assertEquals(listOf("d", "c", "b", "a"), p.rows.map { it.agentId })
        assertEquals("round 2 · 1 of 3 answered", p.rows.first { it.agentId == "c" }.doing)
        assertEquals("running the tests", p.rows.first { it.agentId == "b" }.doing)
        assertEquals("Vault search", p.rows.first { it.agentId == "a" }.title)
    }

    @Test fun `a worker the stage sent back to its branch is Fixing, on Build`() {
        val r = run(working = listOf(agent("a", "app-x", AgentStage.AGENT_STAGE_BUILDING, prs = listOf(pr())))).rows[0]
        assertEquals(listOf("Fixing", 1), listOf(r.word, r.at))
    }

    @Test fun `an open pull request at rest is ready to merge, held, or at its checks`() {
        fun word(p: PullRequest, stage: AgentStage = AgentStage.AGENT_STAGE_DONE): Triple<String, Int, Tone> {
            val r = run(idle = listOf(agent("a", "app-x", stage, prs = listOf(p), reviewed = true))).rows[0]
            return Triple(r.word, r.at, r.tone)
        }
        assertEquals(Triple("Ready to merge", 4, Tone.Review), word(pr(checks = "pass")))
        assertEquals("Held by you", word(pr(checks = "pass", held = true)).first)
        assertEquals(Triple("Checks", 3, Tone.Checks), word(pr(checks = "pending")))
        assertEquals(Triple("Checks failing", 3, Tone.Failed), word(pr(checks = "failing")))
        assertEquals("Ready to merge", word(pr(checks = "pass"), AgentStage.AGENT_STAGE_UNSPECIFIED).first)
    }

    @Test fun `needs you is an overlay on the step it stopped at`() {
        fun at(detail: String = "", prs: List<PullRequest> = emptyList(), reviewed: Boolean = false): Triple<Int, Boolean, Tone> {
            val r = run(working = listOf(agent("a", "app-x", AgentStage.AGENT_STAGE_NEEDS_YOU, detail = detail, prs = prs, reviewed = reviewed))).rows[0]
            return Triple(r.at, r.needs, r.tone)
        }
        assertEquals(Triple(0, true, Tone.Needs), at("plan sent, waiting for approval"))
        assertEquals(Triple(1, true, Tone.Needs), at("question waiting for you"))
        assertEquals(3, at(prs = listOf(pr(checks = "failing")), reviewed = true).first)
        assertEquals(2, at(prs = listOf(pr(checks = "pass"))).first)
    }

    @Test fun `a worker with no pull request has the short road, reported is done and idle waits`() {
        val p = run(idle = listOf(agent("r", "app-research", AgentStage.AGENT_STAGE_DONE, report = "found three options"), agent("i", "app-spare")))
        val r = p.rows.first { it.agentId == "r" }
        val i = p.rows.first { it.agentId == "i" }
        assertEquals(listOf<Any>(false, WORK_STEPS, 3, "found three options"), listOf(r.change, r.steps, r.at, r.doing))
        assertEquals(listOf<Any>(false, "Idle", 0), listOf(i.change, i.word, i.at))
        assertEquals(0, p.total)
        assertEquals("", mergedText(p))
    }

    @Test fun `merged pull requests leave the rows and count, with the run bar and the backlog`() {
        fun merged(n: Int, id: String, name: String) = OverviewPR.newBuilder().setAgentName(name).setPullRequest(pr(n, "merged", agentId = id)).build()
        val p = run(
            working = listOf(agent("b", "app-b", AgentStage.AGENT_STAGE_BUILDING), agent("c", "app-c", AgentStage.AGENT_STAGE_REVIEW, prs = listOf(pr()))),
            idle = listOf(agent("a", "app-a", prs = listOf(pr(5, "merged", agentId = "a")))),
            done = listOf(merged(5, "a", "app-a"), merged(4, "", "app-gone")),
            backlog = 2,
        )
        assertEquals(listOf("b", "c"), p.rows.map { it.agentId }.sorted())
        assertEquals(listOf(5 to "A", 4 to "Gone"), p.recent.map { it.number to it.title })
        assertEquals("2 of 4 merged", mergedText(p))
        assertEquals(listOf(Tone.Merged, Tone.Merged, Tone.Review, Tone.Building), p.segments)
        assertEquals(2, p.backlog)
    }

    @Test fun `an idle worker whose line only repeats the word has no doing line`() {
        assertEquals("", run(idle = listOf(agent("a", "app-x", now = "Idle"))).rows[0].doing)
    }

    @Test fun `a worker still starting says so`() {
        assertEquals("Starting", run(working = listOf(agent("a", "app-x", state = AgentState.AGENT_STATE_STARTING))).rows[0].word)
    }

    @Test fun `ignores reviewers, askers and the lead, and counts an agent once`() {
        val w = agent("w", "app-w", AgentStage.AGENT_STAGE_BUILDING)
        val p = run(
            working = listOf(w, agent("rv", "app-review", AgentStage.AGENT_STAGE_BUILDING, role = AgentRole.AGENT_ROLE_REVIEWER), agent("l", "app-lead", role = AgentRole.AGENT_ROLE_ROOT)),
            idle = listOf(w),
        )
        assertEquals(listOf("w"), p.rows.map { it.agentId })
    }

    @Test fun `a closed pull request is not on the road`() {
        val r = run(idle = listOf(agent("a", "app-x", AgentStage.AGENT_STAGE_DONE, report = "closed it", prs = listOf(pr(state = "closed"))))).rows[0]
        assertEquals(false, r.change)
    }
}
