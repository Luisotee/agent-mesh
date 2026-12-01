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

    private suspend fun kotlinx.coroutines.test.TestScope.ready(api: dev.agentmesh.android.net.MeshApi): HostRuntime {
        val repo = HostRepository(tmp.newFile("hosts.json").also { it.delete() }, Plain)
        val host = repo.add("Home", listOf(Route.Direct("http://127.0.0.1:1")), "t")
        val rt = HostRuntime(host.id, repo, { _, _ -> api }, backgroundScope)
        rt.start(); runCurrent()
        rt.onState(ConnState.Ready(HelloResponse.getDefaultInstance()))
        rt.onFrame(snapshot(listOf(run("r1")), emptyList()))
        runCurrent()
        return rt
    }

    private val draftChoice = dev.agentmesh.android.derive.DraftChoice("claude", "mid", "", "high")

    @Test fun `a plain draft starts a run titled from the first message, a taskless root, then prompts it`() = runTest {
        val api = RecordingApi()
        val rt = ready(api)
        val d = dev.agentmesh.android.derive.DraftSpec("h", dev.agentmesh.android.derive.DraftRole.Agent, kind = "claude", repo = "/home/u/shop-api")
        val s = rt.startDraft(d, "fix the login\nit loops", draftChoice)
        assertEquals(listOf("fix the login"), api.runsStarted.toList())
        assertEquals(listOf(true), api.autoTitles.toList())
        // run, repo, slug, role, kind, tier, model, task: a root with nothing to do, then its words as a prompt.
        assertEquals(listOf("run-1", "/home/u/shop-api", "claude", "AGENT_ROLE_ROOT", "claude", "mid", "", ""), api.spawns.single())
        assertEquals(listOf(true), api.plains.toList())
        assertEquals("high", api.specs.single().effort)
        assertEquals("run-1", s.agent.runId)
        assertEquals(null, s.promptError)
        assertEquals(listOf("spawned-1" to "fix the login\nit loops"), api.prompts.toList())
    }

    @Test fun `a lead draft is a root named lead with the message as its task, and a worker joins the run it names`() = runTest {
        val api = RecordingApi()
        val rt = ready(api)
        rt.startDraft(dev.agentmesh.android.derive.DraftSpec("h", dev.agentmesh.android.derive.DraftRole.Lead, repo = "/home/u/shop-api", group = ""), "Plan the checkout work", draftChoice)
        assertEquals(listOf("run-1", "/home/u/shop-api", "lead", "AGENT_ROLE_ROOT", "claude", "mid", "", "Plan the checkout work"), api.spawns.last())
        assertEquals(listOf(false), api.plains.toList())
        rt.startDraft(dev.agentmesh.android.derive.DraftSpec("h", dev.agentmesh.android.derive.DraftRole.Worker, repo = "/home/u/shop-api", runId = "r1"), "Add the retry tests", draftChoice)
        // No run is made for a worker, and its name is its message's slug.
        assertEquals(1, api.runsStarted.size)
        assertEquals(listOf("r1", "/home/u/shop-api", "add-the-retry-tests", "AGENT_ROLE_WORKER", "claude", "mid", "", "Add the retry tests"), api.spawns.last())
    }

    @Test fun `a super project draft and launch arguments reach the host, and none means unset`() = runTest {
        val api = RecordingApi()
        val rt = ready(api)
        rt.startDraft(dev.agentmesh.android.derive.DraftSpec("h", dev.agentmesh.android.derive.DraftRole.Lead, group = "shop"), "Plan", draftChoice.copy(launch = listOf("--chrome"), base = "main"))
        rt.startDraft(dev.agentmesh.android.derive.DraftSpec("h", dev.agentmesh.android.derive.DraftRole.Lead, repo = "/a"), "Plan", draftChoice)
        assertEquals("shop", api.specs[0].group)
        assertEquals(listOf("--chrome"), api.specs[0].launch)
        assertEquals("main", api.specs[0].base)
        assertEquals(null, api.specs[1].launch)
    }

    @Test fun `a refused spawn stops the run the draft made, and a refused first prompt keeps the agent`() = runTest {
        val api = RecordingApi()
        val rt = ready(api)
        val d = dev.agentmesh.android.derive.DraftSpec("h", dev.agentmesh.android.derive.DraftRole.Agent, kind = "agy", repo = "/home/u/shop-api")
        api.failSpawn = dev.agentmesh.android.net.ApiException(com.connectrpc.Code.UNAVAILABLE, "no terminals")
        assertTrue(runCatching { rt.startDraft(d, "hello", draftChoice) }.exceptionOrNull() is dev.agentmesh.android.net.ApiException)
        assertEquals(listOf("stop-run run-1"), api.lifecycle.toList())
        // The agent is up and only its first message was refused: told, not undone.
        api.failSpawn = null
        api.failPrompt = dev.agentmesh.android.net.ApiException(com.connectrpc.Code.UNAVAILABLE, "not ready")
        val s = rt.startDraft(d, "hello", draftChoice)
        assertTrue(s.promptError!!.isNotEmpty())
        assertEquals(listOf("stop-run run-1"), api.lifecycle.toList())
    }

    @Test fun `a chat in the setup project is the setup agent, and the run this draft made is stopped`() = runTest {
        val api = RecordingApi()
        val other = object : dev.agentmesh.android.net.MeshApi by api {
            override suspend fun spawn(s: dev.agentmesh.android.net.SpawnSpec): dev.agentmesh.gen.agentmesh.v1.SpawnAgentResponse =
                dev.agentmesh.gen.agentmesh.v1.SpawnAgentResponse.newBuilder().setAgent(agent("setup", runId = "setup-run")).build()
        }
        val rt = ready(other)
        val s = rt.startDraft(dev.agentmesh.android.derive.DraftSpec("h", dev.agentmesh.android.derive.DraftRole.Agent, kind = "claude", repo = "/home/u/setup"), "hi", draftChoice)
        assertEquals("setup-run", s.agent.runId)
        assertEquals(listOf("stop-run run-1"), api.lifecycle.toList())
    }

    @Test fun `the CLIs offered follow what the host says it has, else its tiers, else Claude and agy`() {
        assertEquals(listOf("claude", "agy", "opencode", "copilot"), dev.agentmesh.android.derive.cliKinds(emptyList(), listOf("copilot", "claude", "agy", "opencode")))
        assertEquals(listOf("opencode"), dev.agentmesh.android.derive.cliKinds(listOf("tiers.claude.mid.model"), listOf("opencode")))
        assertEquals(listOf("claude", "agy"), dev.agentmesh.android.derive.cliKinds(listOf("tiers.claude.mid.model", "tiers.agy.light.model"), null))
        assertEquals(listOf("claude", "agy"), dev.agentmesh.android.derive.cliKinds(emptyList(), null))
        assertEquals(emptyList<String>(), dev.agentmesh.android.derive.cliKinds(listOf("tiers.claude.mid.model"), emptyList()))
        // A daemon that does not say has no installed list; one that says "clis" has exactly its list, empty included.
        assertEquals(null, dev.agentmesh.android.derive.hostClis(HelloResponse.getDefaultInstance()))
        assertEquals(listOf("agy"), dev.agentmesh.android.derive.hostClis(HelloResponse.newBuilder().addCapabilities("clis").addClis("agy").build()))
        assertEquals(emptyList<String>(), dev.agentmesh.android.derive.hostClis(HelloResponse.newBuilder().addCapabilities("clis").build()))
        assertEquals("OpenCode", dev.agentmesh.android.derive.cliName("opencode"))
        assertEquals("agy", dev.agentmesh.android.derive.cliName("agy"))
    }
}
