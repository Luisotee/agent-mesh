package dev.agentmesh.android

import android.app.Application
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.core.app.ApplicationProvider
import dev.agentmesh.android.net.Route
import dev.agentmesh.android.notify.Tab
import dev.agentmesh.android.store.ConnState
import dev.agentmesh.android.theme.Themes
import dev.agentmesh.android.ui.AgentMeshTheme
import dev.agentmesh.android.ui.AllHostsDockScreen
import dev.agentmesh.android.ui.HomeScreen
import dev.agentmesh.android.ui.rememberSidebar
import dev.agentmesh.android.ui.LocalContainer
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.HelloResponse
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import java.io.File

/** The live dock across hosts: every host's tiles with its name on them, and a way in from the hosts screen. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = TestApp::class, qualifiers = "w411dp-h1600dp-xxhdpi")
class AllHostsDockTest {
    @get:Rule val compose = createComposeRule()
    private val theme = Themes.resolve(Themes.parse(File("../../shared/themes/dracula.json").readText()))
    private val app get() = ApplicationProvider.getApplicationContext<Application>()
    private val container get() = (app as MeshApp).container

    private fun host(name: String, ready: Boolean, vararg agents: dev.agentmesh.gen.agentmesh.v1.Agent): HostRuntime {
        val h = container.hosts.add(name, listOf(Route.Direct("http://127.0.0.1:1")), "t")
        val deadline = System.currentTimeMillis() + 5_000
        var rt: HostRuntime? = null
        while (rt == null && System.currentTimeMillis() < deadline) { rt = container.runtimes.value[h.id]; Thread.sleep(20) }
        rt!!
        if (ready) rt.onState(ConnState.Ready(HelloResponse.getDefaultInstance()))
        rt.onFrame(snapshot(listOf(run("r1", "Run of $name")), agents.toList()))
        return rt
    }

    @Test fun `every host's live agents are on it, with the host's name, and a tap opens the agent on its host`() {
        NotificationsTest.api = RecordingApi()
        val home = host("Home", true, agent("a1", name = "home-fix", state = AgentState.AGENT_STATE_WORKING, detail = "Bash"))
        val work = host("Work", true, agent("b1", name = "work-ask", state = AgentState.AGENT_STATE_NEEDS_INPUT, needsInput = 1, detail = "Edit"))
        var opened: Triple<String, String, Tab>? = null
        compose.setContent {
            CompositionLocalProvider(LocalContainer provides container) { AgentMeshTheme(theme) { AllHostsDockScreen({}) { h, a, t -> opened = Triple(h, a, t) } } }
        }
        compose.onAllNodesWithTag("tile").assertCountEquals(2)
        compose.onNodeWithText("Bash").assertIsDisplayed()
        compose.onNodeWithText("claude default · Work").assertIsDisplayed()
        compose.onNodeWithText("claude default · Home").assertIsDisplayed()
        compose.onAllNodesWithTag("dock-unreachable").assertCountEquals(0)
        // The one that needs you is first, and opens its terminal on its own host.
        compose.onNodeWithText("Work ask").performClick()
        assertEquals(Triple(work.hostId, "b1", Tab.Terminal), opened)
        compose.onNodeWithText("Home fix").performClick()
        assertEquals(Triple(home.hostId, "a1", Tab.Chat), opened)
    }

    @Test fun `a card has a crown on the lead, a stage word that is a link, the todo bar of a working agent, and no pills or times`() {
        val api = RecordingApi().apply {
            progress = mapOf(
                "w1" to dev.agentmesh.gen.agentmesh.v1.GetAgentProgressResponse.newBuilder().setSupported(true)
                    .addPlan(dev.agentmesh.gen.agentmesh.v1.PlanItem.newBuilder().setContent("Read").setStatus("completed"))
                    .addPlan(dev.agentmesh.gen.agentmesh.v1.PlanItem.newBuilder().setContent("Run the tests").setStatus("in_progress")).build(),
            )
        }
        NotificationsTest.api = api
        val rt = host("Home", true, agent("lead", role = dev.agentmesh.gen.agentmesh.v1.AgentRole.AGENT_ROLE_ROOT, name = "home-lead"), agent("w1", name = "home-fix", state = AgentState.AGENT_STATE_WORKING, detail = "Bash"), agent("w2", name = "home-ask", state = AgentState.AGENT_STATE_NEEDS_INPUT, needsInput = 1))
        var opened: Triple<String, String, Tab>? = null
        compose.setContent {
            CompositionLocalProvider(LocalContainer provides container) { AgentMeshTheme(theme) { AllHostsDockScreen({}) { h, a, t -> opened = Triple(h, a, t) } } }
        }
        compose.onAllNodesWithTag("tile-crown", useUnmergedTree = true).assertCountEquals(1)
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("tile-todo", useUnmergedTree = true).fetchSemanticsNodes().isNotEmpty() }
        compose.onAllNodesWithTag("tile-todo", useUnmergedTree = true).assertCountEquals(1)
        compose.onNodeWithText("1 of 2 · Run the tests").assertIsDisplayed()
        compose.onAllNodesWithTag("tile-sent", useUnmergedTree = true).assertCountEquals(0)
        // The stage word of the agent at a prompt leads to its terminal (the card's pill says the same words).
        compose.onAllNodesWithTag("tile-stage", useUnmergedTree = true)[0].performClick()
        assertEquals(Triple(rt.hostId, "w2", Tab.Terminal), opened)
        // The most urgent card is first: the one that needs the user, above the one that works.
        val top = { name: String -> compose.onNodeWithText(name).fetchSemanticsNode().boundsInRoot.top }
        assertTrue(top("Home ask") < top("Home fix"))
    }

    @Test fun `a host that is not connected is counted above the tiles`() {
        NotificationsTest.api = RecordingApi()
        host("Home", true, agent("a1", name = "home-fix", state = AgentState.AGENT_STATE_WORKING))
        host("Away", false, agent("c1", name = "away-fix", state = AgentState.AGENT_STATE_WORKING))
        compose.setContent {
            CompositionLocalProvider(LocalContainer provides container) { AgentMeshTheme(theme) { AllHostsDockScreen({}) { _, _, _ -> } } }
        }
        compose.onNodeWithTag("dock-unreachable").assertIsDisplayed()
        compose.onNodeWithText("1 of 2 hosts not connected", substring = true).assertIsDisplayed()
    }

    @Test fun `home has the way in once there is a host`() {
        NotificationsTest.api = RecordingApi()
        host("Home", true, agent("a1", name = "home-fix", state = AgentState.AGENT_STATE_WORKING))
        var live = 0
        compose.setContent {
            CompositionLocalProvider(LocalContainer provides container) { AgentMeshTheme(theme) { HomeScreen(rememberSidebar(), null, { _, _, _ -> }, { live++ }, {}, {}, {}) } }
        }
        compose.onNodeWithTag("live-all").performClick()
        assertEquals(1, live)
    }

    @Test fun `a renamed host shows its new name at once, and the first frame is not the empty one`() {
        NotificationsTest.api = RecordingApi()
        val home = host("Home", true, agent("a1", name = "home-fix", state = AgentState.AGENT_STATE_WORKING))
        compose.setContent {
            CompositionLocalProvider(LocalContainer provides container) { AgentMeshTheme(theme) { AllHostsDockScreen({}) { _, _, _ -> } } }
        }
        compose.onAllNodesWithTag("dock-empty").assertCountEquals(0)
        compose.onNodeWithText("claude default · Home").assertIsDisplayed()
        container.hosts.update(home.hostId, "Cottage", home.host!!.routes)
        compose.onNodeWithText("claude default · Cottage").assertIsDisplayed()
    }
}
