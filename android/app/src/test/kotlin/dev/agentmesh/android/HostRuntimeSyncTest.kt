package dev.agentmesh.android

import dev.agentmesh.android.hosts.HostRepository
import dev.agentmesh.android.net.Route
import dev.agentmesh.android.store.ConnState
import dev.agentmesh.gen.agentmesh.v1.HelloResponse
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

/** What a host loads for a connection, loaded for every connection that syncs, however quickly a drop and a return follow. */
@OptIn(ExperimentalCoroutinesApi::class)
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36])
class HostRuntimeSyncTest {
    @get:Rule val tmp = TemporaryFolder()

    @Test fun `a reconnect that is over before anything looked at the state still loads the history again`() = runTest {
        val api = RecordingApi().apply {
            pages = mapOf("r1" to listOf(listOf(message("m1", from = "w1", to = "lead", type = dev.agentmesh.gen.agentmesh.v1.MessageType.MESSAGE_TYPE_INFO, at = 1_000))))
        }
        val repo = HostRepository(tmp.newFile("hosts.json").also { it.delete() }, Plain)
        val host = repo.add("Home", listOf(Route.Direct("http://127.0.0.1:1")), "t")
        // A test dispatcher: nothing runs between the calls below unless the test says so, as when a 0 ms reconnect is
        // over before the collector of a state flow gets to look.
        val rt = HostRuntime(host.id, repo, { _, _ -> api }, backgroundScope)
        rt.start(); runCurrent()
        rt.onState(ConnState.Ready(HelloResponse.getDefaultInstance()))
        rt.onFrame(snapshot(listOf(run("r1")), emptyList()))
        runCurrent()
        assertEquals(1, api.listCalls.count { it.first == "r1" })
        // The stream ends and comes back at once, with nothing run in between.
        rt.onState(ConnState.Reconnecting(0, 0, "end"))
        rt.onState(ConnState.Ready(HelloResponse.getDefaultInstance()))
        rt.onFrame(snapshot(listOf(run("r1")), emptyList()))
        runCurrent()
        assertEquals(2, api.listCalls.count { it.first == "r1" })
    }

    @Test fun `a plain agent is its own run and a taskless root, and a refused spawn stops that run`() = runTest {
        val api = RecordingApi()
        val repo = HostRepository(tmp.newFile("hosts.json").also { it.delete() }, Plain)
        val host = repo.add("Home", listOf(Route.Direct("http://127.0.0.1:1")), "t")
        val rt = HostRuntime(host.id, repo, { _, _ -> api }, backgroundScope)
        rt.start(); runCurrent()
        rt.onState(ConnState.Ready(HelloResponse.getDefaultInstance()))
        rt.onFrame(snapshot(listOf(run("r1")), emptyList()))
        runCurrent()
        val a = rt.newPlainAgent("/home/u/shop-api", "claude")
        assertEquals(listOf("claude in shop-api"), api.runsStarted.toList())
        assertEquals(listOf(true), api.plains.toList())
        // run, repo, slug, role, kind, tier, model, task: a root with nothing to do.
        assertEquals(listOf("run-1", "/home/u/shop-api", "claude", "AGENT_ROLE_ROOT", "claude", "", "", ""), api.spawns.single())
        assertEquals("run-1", a.runId)
        // A refused spawn stops the run it made, so a failing click leaves nothing behind.
        api.failSpawn = dev.agentmesh.android.net.ApiException(com.connectrpc.Code.UNAVAILABLE, "no terminals")
        assertTrue(runCatching { rt.newPlainAgent("/home/u/shop-api", "agy") }.exceptionOrNull() is dev.agentmesh.android.net.ApiException)
        assertEquals(listOf("stop-run run-2"), api.lifecycle.toList())
    }

    @Test fun `the CLIs offered follow what the host says it has, else its tiers, else Claude and agy`() {
        assertEquals(listOf("claude", "agy", "opencode", "copilot"), dev.agentmesh.android.derive.cliKinds(emptyList(), listOf("copilot", "claude", "agy", "opencode")))
        assertEquals(listOf("opencode"), dev.agentmesh.android.derive.cliKinds(listOf("tiers.claude.mid.model"), listOf("opencode")))
        assertEquals(listOf("claude", "agy"), dev.agentmesh.android.derive.cliKinds(listOf("tiers.claude.mid.model", "tiers.agy.light.model"), null))
        assertEquals(listOf("claude", "agy"), dev.agentmesh.android.derive.cliKinds(emptyList(), null))
        assertEquals(emptyList<String>(), dev.agentmesh.android.derive.cliKinds(listOf("tiers.claude.mid.model"), emptyList()))
    }
}
