package dev.agentmesh.android

import dev.agentmesh.android.store.HostState
import dev.agentmesh.android.store.applyFrame
import dev.agentmesh.android.ui.ChatScreenState
import dev.agentmesh.android.ui.StatusLine
import dev.agentmesh.android.ui.agentScreenState
import dev.agentmesh.android.ui.chatScreenState
import dev.agentmesh.android.ui.statusLine
import dev.agentmesh.gen.agentmesh.v1.AgentRole
import dev.agentmesh.gen.agentmesh.v1.AgentState
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.launch
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Test

/**
 * The screens read slices of the host's state, not the state: an agent's activity frame (several a second while it works)
 * must not reach them, while a real change must. The line it does change is read on its own.
 */
class ScreenSlicesTest {
    private fun base(): HostState = applyFrame(
        HostState(),
        snapshot(
            listOf(run("r1")),
            listOf(
                agent("a1", role = AgentRole.AGENT_ROLE_ROOT),
                agent("a2", parent = "a1", state = AgentState.AGENT_STATE_WORKING),
            ),
        ),
    )

    @Test fun `an activity frame does not change the screens' slices`() {
        val s = base()
        val after = applyFrame(s, activity("a2", "Read", at = 8_000))
        assertEquals(s.chatScreenState("a2"), after.chatScreenState("a2"))
        assertEquals(s.agentScreenState("h", "a2"), after.agentScreenState("h", "a2"))
        // The detail is what an activity frame brings, and it is still read: in its own little slice, by the one line that shows it.
        assertEquals(StatusLine(working = true, detail = ""), s.statusLine("a2"))
        assertEquals(StatusLine(working = true, detail = "Read"), after.statusLine("a2"))
    }

    @Test fun `a real change reaches the slices`() {
        val s = base()
        val after = applyFrame(s, stateChanged(9, "a2", AgentState.AGENT_STATE_WORKING, AgentState.AGENT_STATE_NEEDS_INPUT, detail = "edit", needs = 1))
        assertNotEquals(s.chatScreenState("a2"), after.chatScreenState("a2"))
        assertNotEquals(s.agentScreenState("h", "a2"), after.agentScreenState("h", "a2"))
    }

    @Test fun `the chat's slice flow does not emit for an activity frame`() {
        val states = MutableStateFlow(base())
        val seen = mutableListOf<ChatScreenState>()
        val job = CoroutineScope(Dispatchers.Unconfined).launch {
            states.map { it.chatScreenState("a2") }.distinctUntilChanged().collect { seen += it }
        }
        assertEquals(1, seen.size)
        states.value = applyFrame(states.value, activity("a2", "Read", at = 8_000))
        assertEquals("no emission for an activity frame", 1, seen.size)
        states.value = applyFrame(states.value, stateChanged(9, "a2", AgentState.AGENT_STATE_WORKING, AgentState.AGENT_STATE_IDLE))
        assertEquals("a state change still reaches it", 2, seen.size)
        job.cancel()
    }
}
