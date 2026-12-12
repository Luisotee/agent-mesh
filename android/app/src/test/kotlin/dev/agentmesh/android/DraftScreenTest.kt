package dev.agentmesh.android

import android.app.Application
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.assertTextEquals
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextInput
import androidx.compose.ui.test.longClick
import androidx.compose.ui.test.performTouchInput
import androidx.test.core.app.ApplicationProvider
import com.connectrpc.Code
import dev.agentmesh.android.net.ApiException
import dev.agentmesh.android.net.Route
import dev.agentmesh.android.store.ConnState
import dev.agentmesh.android.theme.Themes
import dev.agentmesh.android.ui.AgentMeshTheme
import dev.agentmesh.android.ui.AppNav
import dev.agentmesh.android.ui.LocalContainer
import dev.agentmesh.gen.agentmesh.v1.Actor
import dev.agentmesh.gen.agentmesh.v1.ActorClass
import dev.agentmesh.gen.agentmesh.v1.AgentRole
import dev.agentmesh.gen.agentmesh.v1.HelloResponse
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import java.io.File

/** Starting an agent from the phone: a draft chat the first message starts, and who is offered one. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = TestApp::class, qualifiers = "w900dp-h2000dp-xxhdpi")
class DraftScreenTest {
    @get:Rule val compose = createComposeRule()
    private val theme = Themes.resolve(Themes.parse(File("../../shared/themes/dracula.json").readText()))
    private val app get() = ApplicationProvider.getApplicationContext<Application>()
    private val container get() = (app as MeshApp).container
    private lateinit var api: RecordingApi

    private fun host(actor: ActorClass, vararg agents: dev.agentmesh.gen.agentmesh.v1.Agent): HostRuntime {
        val h = container.hosts.add("Home", listOf(Route.Direct("http://127.0.0.1:1")), "t")
        val deadline = System.currentTimeMillis() + 5_000
        var rt: HostRuntime? = null
        while (rt == null && System.currentTimeMillis() < deadline) { rt = container.runtimes.value[h.id]; Thread.sleep(20) }
        rt!!
        while (rt.api() == null && System.currentTimeMillis() < deadline) Thread.sleep(20)
        rt.onState(ConnState.Ready(HelloResponse.newBuilder().setActor(Actor.newBuilder().setClass_(actor).setId("device-1")).addCapabilities("clis").addClis("claude").addClis("opencode").build()))
        rt.onFrame(snapshot(listOf(run("r1", "Fix the typo")), agents.toList()))
        return rt
    }

    private fun show() = compose.setContent {
        CompositionLocalProvider(LocalContainer provides container) { AgentMeshTheme(theme) { AppNav() } }
    }

    private fun waitUntil(cond: () -> Boolean) = compose.waitUntil(5_000) { cond() }

    @Test fun `a read-only device is offered no new lead and no added agent`() {
        api = RecordingApi(); NotificationsTest.api = api
        host(ActorClass.ACTOR_CLASS_READ_ONLY_DEVICE, agent("lead", role = AgentRole.AGENT_ROLE_ROOT))
        show()
        compose.onAllNodesWithTag("new-run").assertCountEquals(0)
        compose.onNodeWithTag("lead-r1").performTouchInput { longClick() }
        compose.onAllNodesWithTag("menu-add-agent").assertCountEquals(0)
        compose.onAllNodesWithTag("host-new-Home").assertCountEquals(0)
    }

    @Test fun `a new lead is one tap and nothing starts until the first message, which starts the run and its lead`() {
        api = RecordingApi(); NotificationsTest.api = api
        host(ActorClass.ACTOR_CLASS_DEVICE)
        show()
        compose.onNodeWithTag("new-run").performClick()
        compose.onNodeWithTag("draft").assertIsDisplayed()
        compose.onAllNodesWithTag("draft-send").assertCountEquals(0) // Send only appears with text
        assertEquals(emptyList<String>(), api.runsStarted.toList())
        compose.onNodeWithTag("draft-text").performTextInput("Plan the checkout work\nstart with the cart")
        compose.onNodeWithTag("draft-send").performClick()
        waitUntil { api.spawns.isNotEmpty() }
        assertEquals(listOf("Plan the checkout work"), api.runsStarted.toList())
        assertEquals(listOf(true), api.autoTitles.toList())
        // run, repo, slug, role, kind, tier, model, task: the whole message is the lead's task.
        assertEquals(listOf("run-1", "", "lead", "AGENT_ROLE_ROOT", "claude"), api.spawns.single().take(5))
        assertEquals("Plan the checkout work\nstart with the cart", api.spawns.single()[7])
        // The draft gives way to the agent's chat.
        waitUntil { compose.onAllNodesWithTag("draft").fetchSemanticsNodes().isEmpty() }
    }

    @Test fun `the host's refusal is shown under the field, the draft stays, and no run is left behind`() {
        api = RecordingApi().apply { failSpawn = ApiException(Code.RESOURCE_EXHAUSTED, "[resource_exhausted] 16 of 16 agents live (caps.agents)") }
        NotificationsTest.api = api
        host(ActorClass.ACTOR_CLASS_DEVICE)
        show()
        compose.onNodeWithTag("new-run").performClick()
        compose.onNodeWithTag("draft-text").performTextInput("Too many")
        compose.onNodeWithTag("draft-send").performClick()
        waitUntil { compose.onAllNodesWithTag("draft-error").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithText("16 of 16 agents live (caps.agents)").assertIsDisplayed()
        compose.onNodeWithTag("draft").assertIsDisplayed()
        assertEquals(listOf("stop-run run-1"), api.lifecycle.toList())
    }

    @Test fun `an agent is added to a run as a draft worker, whose first message is its task`() {
        api = RecordingApi(); NotificationsTest.api = api
        host(ActorClass.ACTOR_CLASS_DEVICE, agent("lead", role = AgentRole.AGENT_ROLE_ROOT, name = "shop-lead").toBuilder().setRepo("/home/u/shop-api").build())
        show()
        compose.onNodeWithTag("lead-r1").performTouchInput { longClick() }
        compose.onNodeWithText("Add an agent").performClick()
        compose.onNodeWithTag("draft-title").assertIsDisplayed()
        compose.onNodeWithTag("draft-text").performTextInput("take the ticket")
        compose.onNodeWithTag("draft-send").performClick()
        waitUntil { api.spawns.isNotEmpty() }
        assertEquals(emptyList<String>(), api.runsStarted.toList())
        assertEquals(listOf("r1", "AGENT_ROLE_WORKER", "claude", "mid", "take the ticket"), api.spawns.single().let { listOf(it[0], it[3], it[4], it[5], it[7]) })
    }

    @Test fun `a new agent per installed CLI is in the plus menu, and each opens a plain draft`() {
        api = RecordingApi(); NotificationsTest.api = api
        val rt = host(ActorClass.ACTOR_CLASS_DEVICE)
        show()
        compose.onNodeWithTag("sidebar-new").performClick()
        waitUntil { compose.onAllNodesWithTag("new-agent-${rt.hostId}-opencode").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("new-agent-${rt.hostId}-opencode").performClick()
        compose.onNodeWithText("New OpenCode agent").assertIsDisplayed()
        compose.onNodeWithTag("draft-text").performTextInput("hello")
        compose.onNodeWithTag("draft-send").performClick()
        waitUntil { api.prompts.isNotEmpty() }
        assertEquals(listOf(true), api.plains.toList())
        assertEquals("opencode", api.spawns.single()[4])
        assertEquals("hello", api.prompts.single().second)
    }

    @Test fun `the model chip opens a sheet of the CLIs, a CLI opens its models, and the pick sets the CLI the draft starts on`() {
        api = RecordingApi(); NotificationsTest.api = api
        host(ActorClass.ACTOR_CLASS_DEVICE)
        show()
        compose.onNodeWithTag("new-run").performClick()
        compose.onNodeWithTag("draft-model").performClick()
        // The first page: the CLIs and the effort; the models are a page away.
        compose.onNodeWithTag("model-sheet").assertIsDisplayed()
        compose.onNodeWithTag("kind-claude").assertIsDisplayed()
        compose.onNodeWithTag("kind-opencode").assertIsDisplayed()
        compose.onNodeWithTag("effort-high").assertIsDisplayed()
        compose.onNodeWithTag("kind-opencode").performClick()
        waitUntil { compose.onAllNodesWithTag("model-default").fetchSemanticsNodes().isNotEmpty() }
        compose.onAllNodesWithTag("kind-claude").assertCountEquals(0)
        compose.onNodeWithTag("model-default").performClick()
        waitUntil { compose.onAllNodesWithTag("model-sheet").fetchSemanticsNodes().isEmpty() }
        compose.onNodeWithTag("draft-model-text", useUnmergedTree = true).assertTextEquals("OpenCode")
        // The effort is on the first page and closes the sheet too.
        compose.onNodeWithTag("draft-model").performClick()
        compose.onNodeWithTag("effort-high").performClick()
        waitUntil { compose.onAllNodesWithTag("model-sheet").fetchSemanticsNodes().isEmpty() }
        compose.onNodeWithTag("draft-model-text", useUnmergedTree = true).assertTextEquals("OpenCode · high")
        compose.onNodeWithTag("draft-text").performTextInput("hello")
        compose.onNodeWithTag("draft-send").performClick()
        waitUntil { api.spawns.isNotEmpty() }
        assertEquals("opencode", api.spawns.single()[4])
    }

    @Test fun `offline the draft says so and can't send`() {
        api = RecordingApi(); NotificationsTest.api = api
        val rt = host(ActorClass.ACTOR_CLASS_DEVICE)
        show()
        compose.onNodeWithTag("new-run").performClick()
        compose.onNodeWithTag("draft-text").performTextInput("Later")
        rt.onState(ConnState.Reconnecting(1, System.currentTimeMillis() + 60_000, "gone"))
        waitUntil { compose.onAllNodesWithTag("draft-offline").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("draft-send").assertIsNotEnabled()
        assertEquals(emptyList<String>(), api.runsStarted.toList())
    }
}
