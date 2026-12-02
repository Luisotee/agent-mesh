package dev.agentmesh.android

import dev.agentmesh.android.derive.DockHost
import dev.agentmesh.android.derive.Stage
import dev.agentmesh.android.derive.StageFacts
import dev.agentmesh.android.derive.Waiting
import dev.agentmesh.android.derive.WaitingKind
import dev.agentmesh.android.derive.dockTilesAcross
import dev.agentmesh.android.derive.helpersOf
import dev.agentmesh.android.derive.shortName
import dev.agentmesh.android.derive.stageNote
import dev.agentmesh.android.derive.stageOf
import dev.agentmesh.android.derive.stageTab
import dev.agentmesh.android.derive.todoBar
import dev.agentmesh.android.notify.Tab
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentPhase
import dev.agentmesh.gen.agentmesh.v1.AgentRole
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.AgentWait
import dev.agentmesh.gen.agentmesh.v1.AgentWaitKind
import dev.agentmesh.gen.agentmesh.v1.MessageType
import dev.agentmesh.gen.agentmesh.v1.PlanItem
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

/** The agent stage: the desktop's `stage.test.ts` and the host's `stage_test.go`, one table. */
class StageTest {
    private val worker = agent("a")
    private fun wait(kind: AgentWaitKind, detail: String = "") = AgentWait.newBuilder().setKind(kind).setDetail(detail).build()
    private fun report(type: MessageType) = message("m", from = "a", to = "lead", type = type, body = "it broke\nmore")
    private fun reviewer() = agent("rv", role = AgentRole.AGENT_ROLE_REVIEWER, parent = "a", state = AgentState.AGENT_STATE_WORKING)
    private fun working() = agent("a", state = AgentState.AGENT_STATE_WORKING)

    @Test fun `the first matching stage wins, the same table as the host's`() {
        val plan = Waiting(WaitingKind.Plan, worker, null, null)
        val cases: List<Triple<String, Pair<Agent, StageFacts>, Stage?>> = listOf(
            Triple("a plan waiting on the user", working() to StageFacts(ask = plan), Stage.Needs),
            Triple("a tool prompt", agent("a", state = AgentState.AGENT_STATE_NEEDS_INPUT, needsInput = 1) to StageFacts(), Stage.Needs),
            Triple("an error", agent("a", state = AgentState.AGENT_STATE_ERROR) to StageFacts(), Stage.Failed),
            Triple("a failed report", worker to StageFacts(report = report(MessageType.MESSAGE_TYPE_FAILED)), Stage.Failed),
            Triple("a done report on an idle agent", worker to StageFacts(report = report(MessageType.MESSAGE_TYPE_DONE)), Stage.Done),
            Triple("a done report on an agent that works again", working() to StageFacts(report = report(MessageType.MESSAGE_TYPE_DONE)), Stage.Building),
            Triple("a live reviewer", working() to StageFacts(helpers = listOf(reviewer())), Stage.Review),
            Triple("a background command", worker to StageFacts(wait = wait(AgentWaitKind.AGENT_WAIT_KIND_BACKGROUND, "make test")), Stage.Checks),
            Triple("a wait for a gate slot", worker to StageFacts(wait = wait(AgentWaitKind.AGENT_WAIT_KIND_DECLARED, "desktop gate waiting for a gate slot")), Stage.Checks),
            Triple("a declared wait on something else", worker to StageFacts(wait = wait(AgentWaitKind.AGENT_WAIT_KIND_DECLARED, "the user")), null),
            Triple("the planning phase", working().toBuilder().setPhase(AgentPhase.AGENT_PHASE_PLANNING).build() to StageFacts(), Stage.Planning),
            Triple("working", working() to StageFacts(), Stage.Building),
            Triple("idle with nothing to say", worker to StageFacts(), null),
        )
        for ((what, c, want) in cases) assertEquals(what, want, stageOf(c.first, c.second))
    }

    @Test fun `a stage says what it means and where its word leads`() {
        val plan = Waiting(WaitingKind.Plan, worker, null, null)
        assertEquals("plan waiting for approval", stageNote(Stage.Needs, worker, StageFacts(ask = plan)))
        assertEquals(Tab.Messages, stageTab(Stage.Needs, StageFacts(ask = plan)))
        assertEquals(Tab.Terminal, stageTab(Stage.Needs, StageFacts())) // a tool prompt
        assertEquals(Tab.Details, stageTab(Stage.Review, StageFacts()))
        assertNull(stageTab(Stage.Building, StageFacts()))
        assertNull(stageTab(Stage.Done, StageFacts()))
        assertEquals("it broke", stageNote(Stage.Failed, worker, StageFacts(report = report(MessageType.MESSAGE_TYPE_FAILED))))
        assertEquals("2 reviewers working", stageNote(Stage.Review, worker, StageFacts(helpers = listOf(reviewer(), reviewer()))))
        assertEquals("waiting for a gate slot", stageNote(Stage.Checks, worker, StageFacts(wait = wait(AgentWaitKind.AGENT_WAIT_KIND_DECLARED, "gate waiting for a gate slot"))))
    }

    @Test fun `a short name drops the repo and reads as words`() {
        fun named(name: String, repo: String) = agent("x", name = name).toBuilder().setRepo(repo).build()
        assertEquals("Knowledge vault", shortName(named("agent-mesh-knowledge-vault", "/home/u/projects/agent-mesh")))
        assertEquals("G2 navigation", shortName(named("agent-mesh-g2-navigation", "/home/u/projects/agent-mesh")))
        assertEquals("Agent mesh", shortName(named("agent-mesh", "/home/u/projects/agent-mesh")))
        assertEquals("Fixer", shortName(named("fixer", "")))
    }

    @Test fun `a todo list is a bar, and nothing without one`() {
        assertNull(todoBar(emptyList()))
        fun item(c: String, s: String) = PlanItem.newBuilder().setContent(c).setStatus(s).build()
        val bar = todoBar(listOf(item("a", "completed"), item("b", "in_progress"), item("c", "pending")))!!
        assertEquals(Triple(1, 3, "b"), Triple(bar.done, bar.total, bar.current))
    }

    @Test fun `helpers are the live reviewers of an agent, not an idle one or another's`() {
        val idle = agent("rv2", role = AgentRole.AGENT_ROLE_REVIEWER, parent = "a")
        val other = agent("rv3", role = AgentRole.AGENT_ROLE_ASKER, parent = "z", state = AgentState.AGENT_STATE_WORKING)
        assertEquals(listOf("rv"), helpersOf(worker, listOf(reviewer(), idle, other)).map { it.id })
    }

    @Test fun `the dock orders by urgency, a done agent last, and the card names a repo only when it differs from the lead's`() {
        val done = message("md", from = "dn", to = "lead", type = MessageType.MESSAGE_TYPE_DONE)
        val agents = listOf(
            agent("dn", at = 9_000), agent("idle", at = 8_000), agent("build", state = AgentState.AGENT_STATE_WORKING, at = 7_000), agent("chk", at = 1_000),
            agent("ask", state = AgentState.AGENT_STATE_NEEDS_INPUT, needsInput = 1, at = 500),
            agent("lead", role = AgentRole.AGENT_ROLE_ROOT, at = 100).toBuilder().setRepo("/p/app").build(),
        )
        val host = DockHost(
            "h", "Home", 0, mapOf("r1" to run("r1")), agents.associateBy { it.id }, mapOf("md" to done),
            waits = mapOf("chk" to wait(AgentWaitKind.AGENT_WAIT_KIND_BACKGROUND, "make test")),
        )
        val tiles = dockTilesAcross(listOf(host))
        assertEquals(listOf("ask", "chk", "build", "idle", "dn"), tiles.map { it.agent.id }.filter { it != "lead" })
        assertEquals(Stage.Done, tiles.last().stage)
        assertEquals("/p/app", tiles.first().leadRepo)
    }
}
