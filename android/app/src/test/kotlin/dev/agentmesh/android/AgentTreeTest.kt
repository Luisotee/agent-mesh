package dev.agentmesh.android

import dev.agentmesh.android.derive.LeadRow
import dev.agentmesh.android.derive.WorkerRow
import dev.agentmesh.android.ui.restingCount
import dev.agentmesh.android.ui.stripAgents
import dev.agentmesh.android.ui.stripHelpers
import dev.agentmesh.gen.agentmesh.v1.AgentRole
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.AgentWait
import dev.agentmesh.gen.agentmesh.v1.AgentWaitKind
import org.junit.Assert.assertEquals
import org.junit.Test

/** The strip under the agent screen: live agents only, the resting ones behind a count. The desktop's tree rule. */
class AgentTreeTest {
    private val declared = AgentWait.newBuilder().setKind(AgentWaitKind.AGENT_WAIT_KIND_DECLARED).setDetail("until noon").build()
    private val message = AgentWait.newBuilder().setKind(AgentWaitKind.AGENT_WAIT_KIND_MESSAGE).setFrom("lead").build()

    private val lead = agent("lead", role = AgentRole.AGENT_ROLE_ROOT)
    private val working = agent("working", parent = "lead", state = AgentState.AGENT_STATE_WORKING)
    private val idle = agent("idle", parent = "lead")
    private val ownJob = agent("own", parent = "lead")
    private val asked = agent("asked", parent = "lead")
    private val rev = agent("rev", parent = "idle", role = AgentRole.AGENT_ROLE_REVIEWER, state = AgentState.AGENT_STATE_EXITED)
    private val waits = mapOf("own" to declared, "asked" to message)

    private val row = LeadRow(
        "h1", run("r1"), lead, emptyList(),
        listOf(
            WorkerRow(working, emptyList(), emptyList(), false),
            WorkerRow(idle, listOf(rev), emptyList(), false),
            WorkerRow(ownJob, emptyList(), emptyList(), false),
            WorkerRow(asked, emptyList(), emptyList(), false),
        ),
        emptyList(), setOf("asked"), 1, 0, false,
    )

    @Test fun `only the live agents show, a worker on its own wait included`() {
        // asked waits on the user, so it is live; idle and its ended reviewer rest.
        assertEquals(listOf("lead", "working", "own", "asked"), stripAgents(row, working, waits, showResting = false).map { it.id })
        // The open agent always stays, even when it is the resting one.
        assertEquals(listOf("lead", "working", "idle", "own", "asked"), stripAgents(row, idle, waits, showResting = false).map { it.id })
        // With nothing waiting on the user, an idle agent with nothing owed rests too.
        assertEquals(listOf("lead", "working", "own"), stripAgents(row.copy(waiting = emptySet()), working, waits, showResting = false).map { it.id })
    }

    @Test fun `every agent shows when the resting ones are asked for`() {
        assertEquals(listOf("lead", "working", "idle", "rev", "own", "asked"), stripAgents(row, working, waits, showResting = true).map { it.id })
        assertEquals(listOf("rev"), stripHelpers(row, waits, working, showResting = true).map { it.id })
        assertEquals(emptyList<String>(), stripHelpers(row, waits, working, showResting = false).map { it.id })
    }

    @Test fun `the resting count is what the strip keeps out`() {
        // idle and its ended reviewer rest; the lead, the working one, own (its own wait) and asked (waits on the user) show.
        assertEquals(2, restingCount(row, waits, working))
    }
}
