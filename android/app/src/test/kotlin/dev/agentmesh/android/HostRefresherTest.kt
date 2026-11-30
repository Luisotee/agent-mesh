package dev.agentmesh.android

import dev.agentmesh.android.store.ConnState
import dev.agentmesh.android.store.HostRefresher
import dev.agentmesh.android.store.HostState
import dev.agentmesh.android.store.applyFrame
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.HelloResponse
import dev.agentmesh.gen.agentmesh.v1.MessageType
import dev.agentmesh.gen.agentmesh.v1.WaitingKind
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/** What the stream doesn't carry, read again when it may have changed: the desktop's `refresh.ts`, with its rules. */
@OptIn(ExperimentalCoroutinesApi::class)
class HostRefresherTest {
    private class Rig(val api: dev.agentmesh.android.net.MeshApi, scope: kotlinx.coroutines.CoroutineScope, runs: List<dev.agentmesh.gen.agentmesh.v1.Run> = listOf(run("r1")), agents: List<dev.agentmesh.gen.agentmesh.v1.Agent> = emptyList()) {
        var state = applyFrame(HostState(conn = ConnState.Ready(HelloResponse.getDefaultInstance())), snapshot(runs, agents, seq = 1))
        val logs = mutableListOf<String>()
        val refresher = HostRefresher(scope, { api }, { state }, { f -> state = f(state) }, { logs += it }, debounceMs = 200, agentsEveryMs = 30_000, prsEveryMs = 60_000)
    }

    @Test fun `a synced connection lists what waits and the pull requests at once`() = runTest {
        val api = RecordingApi().apply {
            waitingList = listOf(waiting(WaitingKind.WAITING_KIND_PLAN, "w1"))
            pullRequests = mapOf("r1" to listOf(agentPrs("w1", pr("w1", "u1"))))
        }
        val rig = Rig(api, backgroundScope, agents = listOf(agent("w1")))
        rig.refresher.synced(); runCurrent()
        assertEquals(1, rig.state.waiting!!.size)
        assertEquals(setOf("w1"), rig.state.pullRequests.keys)
        assertEquals(listOf("r1"), api.prListings.toList())
    }

    @Test fun `the held permission prompts are read at connect and when the host says one changed`() = runTest {
        val api = RecordingApi().apply {
            permissionList = listOf(dev.agentmesh.gen.agentmesh.v1.PendingPermission.newBuilder().setId("p1").setAgentId("w1").setForUser(true).build())
        }
        val rig = Rig(api, backgroundScope, agents = listOf(agent("w1")))
        rig.refresher.synced(); runCurrent()
        assertEquals(listOf("p1"), rig.state.permissions.map { it.id })
        assertEquals(1, api.permissionListings)
        api.permissionList = emptyList()
        rig.refresher.event(permissionChanged(2, "p1", state = "allowed").event)
        runCurrent()
        assertEquals(emptyList<String>(), rig.state.permissions.map { it.id })
        assertEquals(2, api.permissionListings)
    }

    @Test fun `a synced connection lists what each idle agent waits on`() = runTest {
        val api = RecordingApi().apply {
            agentWaitRows = listOf(
                dev.agentmesh.gen.agentmesh.v1.AgentWaitRow.newBuilder().setAgentId("w1")
                    .setWait(dev.agentmesh.gen.agentmesh.v1.AgentWait.newBuilder().setKind(dev.agentmesh.gen.agentmesh.v1.AgentWaitKind.AGENT_WAIT_KIND_BACKGROUND).setDetail("go test ./...")).build(),
            )
        }
        val rig = Rig(api, backgroundScope, agents = listOf(agent("w1")))
        rig.refresher.synced(); runCurrent()
        assertEquals(listOf("go test ./..."), rig.state.agentWaits.map { it.value.detail })
        assertEquals(1, api.agentWaitListings)
    }

    @Test fun `a wait, a task and a report read the agent waits again, and the list is polled`() = runTest {
        val api = RecordingApi().apply { agentWaitRows = emptyList() }
        val rig = Rig(api, backgroundScope, agents = listOf(agent("w1")))
        rig.refresher.start(); rig.refresher.synced(); runCurrent()
        api.agentWaitRows = listOf(dev.agentmesh.gen.agentmesh.v1.AgentWaitRow.newBuilder().setAgentId("w1")
            .setWait(dev.agentmesh.gen.agentmesh.v1.AgentWait.newBuilder().setKind(dev.agentmesh.gen.agentmesh.v1.AgentWaitKind.AGENT_WAIT_KIND_REPORTED).setFrom("lead")).build())
        val base = api.agentWaitListings
        rig.refresher.event(messageSent(2, message("m1", from = "w1", to = "lead", type = MessageType.MESSAGE_TYPE_DONE)).event)
        advanceTimeBy(250); runCurrent()
        assertEquals(base + 1, api.agentWaitListings)
        assertEquals("lead", rig.state.agentWaits["w1"]!!.from)
        // A job ends and a deadline passes with no event: the ticker asks again.
        advanceTimeBy(15_100); runCurrent()
        assertEquals(base + 2, api.agentWaitListings)
        rig.refresher.stop()
    }

    /** A host whose agent-waits listing waits for the test, call by call. */
    private class GatedWaits(val api: RecordingApi) : dev.agentmesh.android.net.MeshApi by api {
        val gates = ArrayDeque<kotlinx.coroutines.CompletableDeferred<List<dev.agentmesh.gen.agentmesh.v1.AgentWaitRow>>>()
        val asked = java.util.Collections.synchronizedList(mutableListOf<Int>())
        override suspend fun listAgentWaits(): List<dev.agentmesh.gen.agentmesh.v1.AgentWaitRow> {
            asked += 1
            return if (gates.isEmpty()) emptyList() else gates.removeFirst().await()
        }
    }

    @Test fun `a waits re-read that arrived during a listing is read again after it`() = runTest {
        val gated = GatedWaits(RecordingApi())
        val first = kotlinx.coroutines.CompletableDeferred<List<dev.agentmesh.gen.agentmesh.v1.AgentWaitRow>>()
        val second = kotlinx.coroutines.CompletableDeferred<List<dev.agentmesh.gen.agentmesh.v1.AgentWaitRow>>()
        gated.gates.addLast(first); gated.gates.addLast(second)
        val rig = Rig(gated, backgroundScope, agents = listOf(agent("w1")))
        rig.refresher.synced(); runCurrent()
        assertEquals(1, gated.asked.size)
        // A report arrives while the listing is out: its pause asks again, which only sets the flag.
        rig.refresher.event(messageSent(2, message("m1", from = "w1", to = "lead", type = MessageType.MESSAGE_TYPE_DONE)).event)
        advanceTimeBy(250); runCurrent()
        assertEquals(1, gated.asked.size)
        first.complete(listOf(dev.agentmesh.gen.agentmesh.v1.AgentWaitRow.newBuilder().setAgentId("w1")
            .setWait(dev.agentmesh.gen.agentmesh.v1.AgentWait.newBuilder().setKind(dev.agentmesh.gen.agentmesh.v1.AgentWaitKind.AGENT_WAIT_KIND_ANSWER)).build()))
        runCurrent()
        // The stale answer is shown, then the change is read again and replaces it.
        assertEquals(2, gated.asked.size)
        second.complete(listOf(dev.agentmesh.gen.agentmesh.v1.AgentWaitRow.newBuilder().setAgentId("w1")
            .setWait(dev.agentmesh.gen.agentmesh.v1.AgentWait.newBuilder().setKind(dev.agentmesh.gen.agentmesh.v1.AgentWaitKind.AGENT_WAIT_KIND_REPORTED)).build()))
        runCurrent()
        assertEquals(dev.agentmesh.gen.agentmesh.v1.AgentWaitKind.AGENT_WAIT_KIND_REPORTED, rig.state.agentWaits["w1"]!!.kind)
        rig.refresher.stop()
    }

    @Test fun `a host that doesn't know ListAgentWaits keeps the words it had and says so once`() = runTest {
        val api = RecordingApi().apply { failAgentWaits = dev.agentmesh.android.net.ApiException(com.connectrpc.Code.UNIMPLEMENTED, "unknown method") }
        val rig = Rig(api, backgroundScope, agents = listOf(agent("w1")))
        rig.refresher.start(); rig.refresher.synced(); runCurrent()
        advanceTimeBy(15_100); runCurrent()
        assertEquals(1, rig.logs.count { "idle agents wait on" in it })
        assertTrue(rig.state.agentWaits.isEmpty())
        rig.refresher.stop()
    }

    @Test fun `a closed run's pull requests are not asked for`() = runTest {
        val api = RecordingApi()
        val rig = Rig(api, backgroundScope, runs = listOf(run("r1"), run("r2", status = dev.agentmesh.gen.agentmesh.v1.RunStatus.RUN_STATUS_CLOSED)))
        rig.refresher.synced(); runCurrent()
        assertEquals(listOf("r1"), api.prListings.toList())
    }

    @Test fun `a burst of events is one call after the pause`() = runTest {
        val api = RecordingApi()
        val rig = Rig(api, backgroundScope, agents = listOf(agent("w1")))
        rig.refresher.synced(); runCurrent()
        val base = api.waitingListings
        for (i in 1..5) rig.refresher.event(stateChanged(i + 1L, "w1", AgentState.AGENT_STATE_IDLE, AgentState.AGENT_STATE_WORKING).event)
        rig.refresher.event(messageSent(9, message("m1", from = "w1", to = "lead", type = MessageType.MESSAGE_TYPE_PLAN)).event)
        advanceTimeBy(150); runCurrent()
        assertEquals(base, api.waitingListings)
        advanceTimeBy(100); runCurrent()
        assertEquals(base + 1, api.waitingListings)
    }

    @Test fun `an info message changes nothing that waits`() = runTest {
        val api = RecordingApi()
        val rig = Rig(api, backgroundScope)
        rig.refresher.synced(); runCurrent()
        val base = api.waitingListings
        rig.refresher.event(messageSent(2, message("m1", from = "w1", to = "lead", type = MessageType.MESSAGE_TYPE_INFO)).event)
        advanceTimeBy(1_000); runCurrent()
        assertEquals(base, api.waitingListings)
    }

    @Test fun `the pull requests are read again every minute, and a failed run keeps what was known of its agents`() = runTest {
        val api = RecordingApi().apply { pullRequests = mapOf("r1" to listOf(agentPrs("w1", pr("w1", "u1")))) }
        val rig = Rig(api, backgroundScope, agents = listOf(agent("w1")))
        rig.refresher.start(); rig.refresher.synced(); runCurrent()
        assertEquals(1, api.prListings.size)
        api.failPrs = dev.agentmesh.android.net.ApiException(com.connectrpc.Code.UNAVAILABLE, "gh missing")
        advanceTimeBy(60_100); runCurrent()
        assertEquals(2, api.prListings.size)
        assertEquals(setOf("w1"), rig.state.pullRequests.keys)
        assertEquals(1, rig.logs.count { "pull requests" in it })
        advanceTimeBy(60_000); runCurrent()
        // Said once, not every minute.
        assertEquals(1, rig.logs.count { "pull requests" in it })
        rig.refresher.stop()
    }

    @Test fun `a host that doesn't know the action leaves waiting unknown, and says so once`() = runTest {
        val api = RecordingApi().apply { failWaiting = dev.agentmesh.android.net.ApiException(com.connectrpc.Code.UNIMPLEMENTED, "unknown method") }
        val rig = Rig(api, backgroundScope)
        rig.refresher.synced(); runCurrent()
        assertNull(rig.state.waiting)
        assertEquals(1, rig.logs.count { "what waits on you" in it })
        rig.refresher.event(stateChanged(2, "w1", AgentState.AGENT_STATE_IDLE, AgentState.AGENT_STATE_WORKING).event)
        advanceTimeBy(300); runCurrent()
        assertEquals(1, rig.logs.count { "what waits on you" in it })
    }

    @Test fun `the agents are listed again every 30 s, a quiet one shows as unknown, and an event in between wins`() = runTest {
        val api = RecordingApi()
        val rig = Rig(api, backgroundScope, agents = listOf(agent("w1", state = AgentState.AGENT_STATE_WORKING)))
        rig.refresher.start(); runCurrent()
        api.agentList = listOf(agent("w1", state = AgentState.AGENT_STATE_UNKNOWN))
        advanceTimeBy(30_100); runCurrent()
        assertEquals(AgentState.AGENT_STATE_UNKNOWN, rig.state.agents.getValue("w1").state)
        // A listing that was on its way when an event came is older than it: dropped.
        lateinit var rig2: Rig
        val slow = object : dev.agentmesh.android.net.MeshApi by api {
            override suspend fun listAgents(): List<dev.agentmesh.gen.agentmesh.v1.Agent> {
                rig2.refresher.event(stateChanged(5, "w1", AgentState.AGENT_STATE_UNKNOWN, AgentState.AGENT_STATE_IDLE).event)
                return api.listAgents()
            }
        }
        rig2 = Rig(slow, backgroundScope, agents = listOf(agent("w1", state = AgentState.AGENT_STATE_WORKING)))
        rig2.refresher.start(); runCurrent()
        api.agentList = listOf(agent("w1", state = AgentState.AGENT_STATE_UNKNOWN))
        advanceTimeBy(30_100); runCurrent()
        assertEquals(AgentState.AGENT_STATE_WORKING, rig2.state.agents.getValue("w1").state)
        rig.refresher.stop(); rig2.refresher.stop()
    }

    @Test fun `nothing is asked while the connection isn't ready`() = runTest {
        val api = RecordingApi()
        val rig = Rig(api, backgroundScope, agents = listOf(agent("w1")))
        rig.state = rig.state.copy(conn = ConnState.Connecting, synced = false)
        rig.refresher.start(); runCurrent()
        advanceTimeBy(125_000); runCurrent()
        assertTrue(api.prListings.isEmpty())
        assertEquals(0, api.agentListings)
        rig.refresher.stop()
    }

    @Test fun `a failing call is said once even while another call keeps succeeding`() = runTest {
        val api = RecordingApi().apply { failWaiting = dev.agentmesh.android.net.ApiException(com.connectrpc.Code.UNIMPLEMENTED, "unknown method") }
        val rig = Rig(api, backgroundScope, agents = listOf(agent("w1")))
        rig.refresher.start(); rig.refresher.synced(); runCurrent()
        api.agentList = listOf(agent("w1"))
        // Several agent ticks answer fine, and each tries the waiting list again: still one line.
        advanceTimeBy(95_000); runCurrent()
        assertEquals(1, rig.logs.count { "what waits" in it })
        rig.refresher.stop()
    }

    /** A host whose pull-request listing waits for the test, call by call. */
    private class GatedPrs(val api: RecordingApi) : dev.agentmesh.android.net.MeshApi by api {
        val gates = ArrayDeque<kotlinx.coroutines.CompletableDeferred<List<dev.agentmesh.gen.agentmesh.v1.AgentPullRequests>>>()
        val asked = java.util.Collections.synchronizedList(mutableListOf<String>())
        override suspend fun listPullRequests(runId: String): List<dev.agentmesh.gen.agentmesh.v1.AgentPullRequests> {
            asked += runId
            return gates.removeFirst().await()
        }
    }

    /** A host whose permission listing waits for the test, call by call. */
    private class GatedPerms(val api: RecordingApi) : dev.agentmesh.android.net.MeshApi by api {
        val gates = ArrayDeque<kotlinx.coroutines.CompletableDeferred<List<dev.agentmesh.gen.agentmesh.v1.PendingPermission>>>()
        val asked = java.util.Collections.synchronizedList(mutableListOf<Int>())
        override suspend fun listPermissions(): List<dev.agentmesh.gen.agentmesh.v1.PendingPermission> {
            asked += 1
            return if (gates.isEmpty()) emptyList() else gates.removeFirst().await()
        }
    }

    @Test fun `a permission change during a listing is listed again after it`() = runTest {
        val gated = GatedPerms(RecordingApi())
        val first = kotlinx.coroutines.CompletableDeferred<List<dev.agentmesh.gen.agentmesh.v1.PendingPermission>>()
        val second = kotlinx.coroutines.CompletableDeferred<List<dev.agentmesh.gen.agentmesh.v1.PendingPermission>>()
        gated.gates.addLast(first); gated.gates.addLast(second)
        val rig = Rig(gated, backgroundScope, agents = listOf(agent("w1")))
        rig.refresher.synced(); runCurrent()
        assertEquals(1, gated.asked.size)
        // The change arrives while the listing is out: nothing is asked yet, and the flag holds the re-read.
        rig.refresher.event(permissionChanged(2, "p1").event); runCurrent()
        assertEquals(1, gated.asked.size)
        first.complete(listOf(dev.agentmesh.gen.agentmesh.v1.PendingPermission.newBuilder().setId("p1").setAgentId("w1").build()))
        runCurrent()
        // The stale answer is shown, then the change is read again.
        assertEquals(2, gated.asked.size)
        second.complete(emptyList()); runCurrent()
        assertEquals(emptyList<String>(), rig.state.permissions.map { it.id })
        rig.refresher.stop()
    }

    @Test fun `a change held while a listing was out is not read again after a stop and a start`() = runTest {
        val gated = GatedPerms(RecordingApi())
        val first = kotlinx.coroutines.CompletableDeferred<List<dev.agentmesh.gen.agentmesh.v1.PendingPermission>>()
        val second = kotlinx.coroutines.CompletableDeferred<List<dev.agentmesh.gen.agentmesh.v1.PendingPermission>>()
        gated.gates.addLast(first); gated.gates.addLast(second)
        val rig = Rig(gated, backgroundScope, agents = listOf(agent("w1")))
        rig.refresher.start(); rig.refresher.synced(); runCurrent()
        assertEquals(1, gated.asked.size)
        // The change arrives while the listing is out, then the refresher is stopped and started again (a new lifetime).
        rig.refresher.event(permissionChanged(2, "p1").event); runCurrent()
        rig.refresher.stop(); rig.refresher.start()
        rig.refresher.event(permissionChanged(3, "p1").event); runCurrent()
        assertEquals(2, gated.asked.size)
        second.complete(emptyList()); runCurrent()
        // The change that was held belongs to the old lifetime: it is not listed once more.
        assertEquals(2, gated.asked.size)
        first.complete(emptyList()); runCurrent()
        assertEquals(2, gated.asked.size)
        rig.refresher.stop()
    }

    @Test fun `after stop nothing is asked, not even the retry an event had scheduled`() = runTest {
        val gated = GatedPrs(RecordingApi())
        val first = kotlinx.coroutines.CompletableDeferred<List<dev.agentmesh.gen.agentmesh.v1.AgentPullRequests>>()
        gated.gates.addLast(first)
        val rig = Rig(gated, backgroundScope, agents = listOf(agent("w1")))
        rig.refresher.synced(); runCurrent()
        assertEquals(1, gated.asked.size)
        // A PR event came while the read was out: its answer is dropped, and a retry is scheduled for a second later.
        rig.refresher.event(prChanged(2, pr("w1", "u1")).event)
        first.complete(emptyList()); runCurrent()
        rig.refresher.stop()
        advanceTimeBy(5_000); runCurrent()
        assertEquals(1, gated.asked.size)
        assertEquals(0, gated.api.waitingListings - 1)
    }

    @Test fun `a connection that syncs again is not held up by a read of the old one that hangs, and the old answer is dropped`() = runTest {
        val gated = GatedPrs(RecordingApi())
        val old = kotlinx.coroutines.CompletableDeferred<List<dev.agentmesh.gen.agentmesh.v1.AgentPullRequests>>()
        val fresh = kotlinx.coroutines.CompletableDeferred<List<dev.agentmesh.gen.agentmesh.v1.AgentPullRequests>>()
        gated.gates.addLast(old); gated.gates.addLast(fresh)
        val rig = Rig(gated, backgroundScope, agents = listOf(agent("w1")))
        rig.refresher.synced(); runCurrent()
        assertEquals(1, gated.asked.size)
        // The connection dropped and came back while that read hangs.
        rig.refresher.synced(); runCurrent()
        assertEquals(2, gated.asked.size)
        fresh.complete(listOf(agentPrs("w1", pr("w1", "new")))); runCurrent()
        old.complete(listOf(agentPrs("w1", pr("w1", "old")))); runCurrent()
        assertEquals("new", rig.state.pullRequests.getValue("w1").getPullRequests(0).url)
    }

    @Test fun `a daemon that was replaced drops what the old one was asked`() = runTest {
        val gate = kotlinx.coroutines.CompletableDeferred<Unit>()
        val api = RecordingApi().apply { waitingList = listOf(waiting(WaitingKind.WAITING_KIND_PLAN, "w1")) }
        val slow = object : dev.agentmesh.android.net.MeshApi by api {
            override suspend fun listWaiting(): List<dev.agentmesh.gen.agentmesh.v1.Waiting> { gate.await(); return api.listWaiting() }
        }
        val rig = Rig(slow, backgroundScope, agents = listOf(agent("w1")))
        rig.refresher.synced(); runCurrent()
        rig.refresher.reset()
        gate.complete(Unit); runCurrent()
        assertNull(rig.state.waiting)
    }

    @Test fun `stopped and started again, the refresher ticks again, and two starts make one pair of tickers`() = runTest {
        val api = RecordingApi()
        val rig = Rig(api, backgroundScope, agents = listOf(agent("w1")))
        rig.refresher.start(); rig.refresher.start(); runCurrent()
        advanceTimeBy(30_100); runCurrent()
        assertEquals(1, api.agentListings)
        rig.refresher.stop()
        advanceTimeBy(60_000); runCurrent()
        assertEquals(1, api.agentListings)
        rig.refresher.start(); runCurrent()
        advanceTimeBy(30_100); runCurrent()
        assertEquals(2, api.agentListings)
        rig.refresher.stop()
    }

    @Test fun `a failure of an old epoch's agent listing is not complained about`() = runTest {
        val gate = kotlinx.coroutines.CompletableDeferred<Unit>()
        val api = RecordingApi()
        val failing = object : dev.agentmesh.android.net.MeshApi by api {
            override suspend fun listAgents(): List<dev.agentmesh.gen.agentmesh.v1.Agent> {
                gate.await()
                throw dev.agentmesh.android.net.ApiException(com.connectrpc.Code.UNAVAILABLE, "down")
            }
        }
        val rig = Rig(failing, backgroundScope, agents = listOf(agent("w1")))
        rig.refresher.start(); runCurrent()
        advanceTimeBy(30_100); runCurrent()
        // The connection syncs again while that listing is out; it fails after that.
        rig.refresher.synced(); runCurrent()
        gate.complete(Unit); runCurrent()
        assertEquals(0, rig.logs.count { "refresh the agents" in it })
        rig.refresher.stop()
    }
}
