package dev.agentmesh.android

import android.app.Application
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.unit.Density
import androidx.test.core.app.ApplicationProvider
import dev.agentmesh.android.hosts.HostRepository
import dev.agentmesh.android.net.Route
import dev.agentmesh.android.store.ConnState
import dev.agentmesh.android.theme.Themes
import dev.agentmesh.android.ui.AgentMeshTheme
import dev.agentmesh.android.ui.AgentScreen
import dev.agentmesh.android.ui.LocalContainer
import dev.agentmesh.gen.agentmesh.v1.AgentRole
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.HelloResponse
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import java.io.File

/** The working line has a place of its own under the chat: it appears without the list above it changing size. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], qualifiers = "w411dp-h900dp-xxhdpi")
class ChatStatusLayoutTest {
    @get:Rule val compose = createComposeRule()
    @get:Rule val tmp = TemporaryFolder()
    private val theme = Themes.resolve(Themes.parse(File("../../shared/themes/dracula.json").readText()))
    private val api = RecordingApi()
    private val started = mutableListOf<HostRuntime>()
    @After fun stop() { started.forEach { it.stop() } }

    private fun host(): HostRuntime {
        val repo = HostRepository(tmp.newFile("hosts.json").also { it.delete() }, Plain)
        val h = repo.add("Home", listOf(Route.Direct("http://127.0.0.1:1")), "t")
        val rt = HostRuntime(h.id, repo, { _, _ -> api }, CoroutineScope(Dispatchers.Unconfined))
        rt.onState(ConnState.Ready(HelloResponse.getDefaultInstance()))
        rt.onFrame(
            snapshot(
                listOf(run("r1")),
                listOf(
                    agent("a1", role = AgentRole.AGENT_ROLE_ROOT),
                    agent("a2", parent = "a1", state = AgentState.AGENT_STATE_WORKING),
                ),
            ),
        )
        started += rt
        return rt
    }

    private fun show(rt: HostRuntime, fontScale: Float = 1f) {
        val container = AppContainer(ApplicationProvider.getApplicationContext<Application>(), Plain, newApi = { _, _ -> api })
        compose.setContent {
            val d = LocalDensity.current
            CompositionLocalProvider(LocalContainer provides container, LocalDensity provides Density(d.density, fontScale)) {
                AgentMeshTheme(theme) { AgentScreen(rt, "a2", {}) }
            }
        }
    }

    private fun listBounds() = compose.onNodeWithTag("chat").fetchSemanticsNode().boundsInRoot

    @Test fun `the working line appears without resizing the chat list`() {
        val rt = host()
        show(rt)
        compose.waitForIdle()
        // A working agent whose detail hasn't landed shows a skeleton in the same slot.
        compose.onNodeWithTag("chat-status-skeleton").assertExists()
        val before = listBounds()
        rt.onFrame(activity("a2", "Read", at = 8_000))
        compose.waitForIdle()
        compose.onNodeWithText("Working: Read").assertIsDisplayed()
        assertEquals("the chat list keeps its bounds when the working line appears", before, listBounds())
    }

    @Test fun `the slot holds at a large font scale`() {
        val rt = host()
        show(rt, fontScale = 2f)
        compose.waitForIdle()
        compose.onNodeWithTag("chat-status-skeleton").assertExists()
        val before = listBounds()
        rt.onFrame(activity("a2", "Read", at = 8_000))
        compose.waitForIdle()
        compose.onNodeWithText("Working: Read").assertIsDisplayed()
        assertEquals("the chat list keeps its bounds at font scale 2", before, listBounds())
    }
}
