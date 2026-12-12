package dev.agentmesh.android

import android.app.Application
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotDisplayed
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.input.key.Key
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performKeyInput
import androidx.compose.ui.test.performTextClearance
import androidx.compose.ui.test.pressKey
import androidx.compose.ui.test.performScrollTo
import androidx.compose.ui.test.performScrollToIndex
import androidx.compose.ui.test.performTextInput
import androidx.test.core.app.ApplicationProvider
import com.connectrpc.Code
import dev.agentmesh.android.net.ApiException
import dev.agentmesh.android.net.Route
import dev.agentmesh.android.notify.Tab
import dev.agentmesh.android.store.ConnState
import dev.agentmesh.android.theme.Themes
import dev.agentmesh.android.ui.AgentMeshTheme
import dev.agentmesh.android.chat.Attached
import dev.agentmesh.android.ui.AgentScreen
import dev.agentmesh.android.ui.chat.ChatTab
import dev.agentmesh.android.ui.AllHostsDockScreen
import dev.agentmesh.android.ui.HomeScreen
import dev.agentmesh.android.ui.rememberSidebar
import dev.agentmesh.android.ui.LocalContainer
import dev.agentmesh.android.ui.settings.HostSettingsScreen
import dev.agentmesh.gen.agentmesh.v1.Actor
import dev.agentmesh.gen.agentmesh.v1.ActorClass
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentRole
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.ClaudeUsage
import dev.agentmesh.gen.agentmesh.v1.ClaudeUsageWindow
import dev.agentmesh.gen.agentmesh.v1.CliCost
import dev.agentmesh.gen.agentmesh.v1.GetCostResponse
import dev.agentmesh.gen.agentmesh.v1.AgentCommand
import dev.agentmesh.gen.agentmesh.v1.CommandDialog
import dev.agentmesh.gen.agentmesh.v1.ContextMark
import dev.agentmesh.gen.agentmesh.v1.GetAgentProgressResponse
import dev.agentmesh.gen.agentmesh.v1.GetUsageResponse
import dev.agentmesh.gen.agentmesh.v1.ListAgentCommandsResponse
import dev.agentmesh.gen.agentmesh.v1.HelloResponse
import dev.agentmesh.gen.agentmesh.v1.MessageType
import dev.agentmesh.gen.agentmesh.v1.PendingPermission
import dev.agentmesh.gen.agentmesh.v1.PermissionKind
import dev.agentmesh.gen.agentmesh.v1.PromptOption
import dev.agentmesh.gen.agentmesh.v1.PromptQuestion
import dev.agentmesh.gen.agentmesh.v1.ReadTranscriptResponse
import dev.agentmesh.gen.agentmesh.v1.Reopen
import dev.agentmesh.gen.agentmesh.v1.Setting
import dev.agentmesh.gen.agentmesh.v1.SettingSchema
import dev.agentmesh.gen.agentmesh.v1.TranscriptEntry
import dev.agentmesh.gen.agentmesh.v1.TranscriptKind
import dev.agentmesh.gen.agentmesh.v1.WaitingKind
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import java.io.File
import androidx.compose.ui.test.assertContentDescriptionEquals
import androidx.compose.ui.test.assertTextContains
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.test.longClick

/** The chat-first agent screen: its tree strip, the details sheet, Stop and Retire, the terminal toggle, quoting a reply. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = TestApp::class, qualifiers = "w411dp-h1600dp-xxhdpi")
class AgentChatScreenTest {
    @get:Rule val compose = createComposeRule()
    private val theme = Themes.resolve(Themes.parse(File("../../shared/themes/dracula.json").readText()))
    private val app get() = ApplicationProvider.getApplicationContext<Application>()
    private val container get() = (app as MeshApp).container
    private lateinit var api: RecordingApi

    private fun entry(id: String, kind: TranscriptKind, text: String = ""): TranscriptEntry = TranscriptEntry.newBuilder().setId(id).setKind(kind).setText(text).build()
    private fun page(entries: List<TranscriptEntry>) =
        ReadTranscriptResponse.newBuilder().setSupported(true).setSessionId("s1").addAllEntries(entries).setStartOffset(0).setEndOffset(100).setAtStart(true).build()

    private val lead = agent("lead", role = AgentRole.AGENT_ROLE_ROOT, name = "shop-lead", state = AgentState.AGENT_STATE_IDLE)
    private val worker = agent("w1", parent = "lead", name = "shop-fix", state = AgentState.AGENT_STATE_WORKING).toBuilder().setTerminalId("t1").setBranch("mesh/r1/fix").setWorktree("/wt/fix").setSessionId("s1").setModel("sonnet").build()
    private val reviewer = agent("rev", parent = "w1", role = AgentRole.AGENT_ROLE_REVIEWER, name = "reviewer-1")

    private fun host(vararg agents: dev.agentmesh.gen.agentmesh.v1.Agent, actor: ActorClass = ActorClass.ACTOR_CLASS_DEVICE): HostRuntime {
        val h = container.hosts.add("Home", listOf(Route.Direct("http://127.0.0.1:1")), "t")
        val deadline = System.currentTimeMillis() + 5_000
        var rt: HostRuntime? = null
        while (rt == null && System.currentTimeMillis() < deadline) { rt = container.runtimes.value[h.id]; Thread.sleep(20) }
        rt!!
        while (rt.api() == null && System.currentTimeMillis() < deadline) Thread.sleep(20)
        rt.onState(ConnState.Ready(HelloResponse.newBuilder().setActor(Actor.newBuilder().setClass_(actor).setId("device-1")).build()))
        rt.onFrame(snapshot(listOf(run("r1", "Fix the typo")), agents.toList()))
        return rt
    }

    private fun show(rt: HostRuntime, agentId: String = "w1", onAgent: (String) -> Unit = {}) =
        compose.setContent { CompositionLocalProvider(LocalContainer provides container) { AgentMeshTheme(theme) { AgentScreen(rt, agentId, {}, onAgent = onAgent) } } }

    private fun fresh(transcript: List<TranscriptEntry> = emptyList()) {
        api = RecordingApi().apply { this.transcript = { _, _, _ -> page(transcript) } }
        NotificationsTest.api = api
    }

    @Test fun `the strip holds the tree, marks the open agent, folds reviewers into a chip, and a tap switches agent`() {
        fresh()
        val rt = host(lead, worker, reviewer)
        var opened = ""
        show(rt, onAgent = { opened = it })
        compose.onNodeWithTag("tree-lead").assertIsDisplayed()
        compose.onNodeWithTag("tree-w1").assertIsDisplayed()
        // The reviewer is a count chip, not a chip of its own.
        compose.onAllNodesWithTag("tree-rev").assertCountEquals(0)
        compose.onNodeWithText("·1 review").assertIsDisplayed()
        compose.onNodeWithTag("tree-lead").performClick()
        assertEquals("lead", opened)
        // The agent that is open is not a button.
        opened = ""
        compose.onNodeWithTag("tree-w1").performClick()
        assertEquals("", opened)
    }

    @Test fun `a worker waiting on a plan to its lead stays in the strip`() {
        api = RecordingApi().apply {
            transcript = { _, _, _ -> page(emptyList()) }
            waitingList = listOf(waiting(WaitingKind.WAITING_KIND_PLAN, "w1"))
        }
        NotificationsTest.api = api
        val idle = worker.toBuilder().setState(AgentState.AGENT_STATE_IDLE).build()
        val rt = host(lead, idle, reviewer)
        show(rt, agentId = "lead")
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("tree-w1").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("tree-w1").assertIsDisplayed()
    }

    @Test fun `a lone agent has no strip`() {
        fresh()
        val rt = host(lead)
        show(rt, "lead")
        compose.onAllNodesWithTag("tree-strip").assertCountEquals(0)
    }

    @Test fun `a reviewer that is open is on the strip, selected`() {
        fresh()
        val rt = host(lead, worker, reviewer)
        show(rt, "rev")
        compose.onNodeWithTag("tree-rev").assertIsDisplayed()
    }

    @Test fun `the details hold the run block, the facts, a message and Stop`() {
        fresh()
        api.cost = GetCostResponse.newBuilder().setScope("run r1").setTotalTokens(1_200_000).setUsd(4.5).build()
        val rt = host(lead, worker, reviewer)
        show(rt)
        compose.onNodeWithTag("details-open").performClick()
        compose.onNodeWithText("mesh/r1/fix").performScrollTo().assertIsDisplayed()
        compose.onNodeWithText("/wt/fix").assertExists()
        compose.onNodeWithTag("details-send").assertIsEnabled()
        // The run's block is on top: what it does now, its mode and what it used, read when the sheet opens.
        compose.onNodeWithTag("run-block").assertIsDisplayed()
        compose.waitUntil(5_000) { api.costCalls.isNotEmpty() }
        assertEquals(listOf("r1" to ""), api.costCalls.toList())
    }

    @Test fun `the run block switches the run's mode and its project's, and a read-only device only sees them`() {
        fresh()
        val rt = host(lead, worker)
        show(rt)
        compose.onNodeWithTag("details-open").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("mode-budget").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("mode-budget").performScrollTo().performClick()
        compose.waitUntil(5_000) { api.modeCalls.any { it.first == "budget" } }
        assertEquals(Triple("budget", "r1", ""), api.modeCalls.single { it.first == "budget" })
        // The run's own pick says so, and offers to follow the project again.
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("mode-inherit").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("mode-inherit").performScrollTo().performClick()
        compose.waitUntil(5_000) { api.modeCalls.any { it.first == "inherit" } }
        assertEquals(Triple("inherit", "r1", ""), api.modeCalls.single { it.first == "inherit" })
        // The project's default is a pick of its own: it names the repo, not the run.
        compose.onNodeWithTag("project-mode").performScrollTo().performClick()
        compose.onNodeWithTag("project-mode-budget").performClick()
        compose.waitUntil(5_000) { api.modeCalls.lastOrNull { it.first == "budget" }?.second == "" }
        assertEquals("", api.modeCalls.last { it.first == "budget" }.second)
    }

    @Test fun `a read-only device sees the run's mode and cannot change it`() {
        fresh()
        val rt = host(lead, worker, actor = ActorClass.ACTOR_CLASS_READ_ONLY_DEVICE)
        show(rt)
        compose.onNodeWithTag("details-open").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("mode-budget").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("mode-budget").performScrollTo().assertIsNotEnabled()
    }

    @Test fun `a read-only device sees the details and none of the actions`() {
        fresh()
        val rt = host(lead, worker, actor = ActorClass.ACTOR_CLASS_READ_ONLY_DEVICE)
        show(rt)
        compose.onNodeWithTag("details-open").performClick()
        compose.onNodeWithText("mesh/r1/fix").assertIsDisplayed()
        compose.onAllNodesWithTag("details-send").assertCountEquals(0)
        compose.onAllNodesWithTag("details-stop").assertCountEquals(0)
        compose.onAllNodesWithTag("details-retire").assertCountEquals(0)
    }

    @Test fun `Shut down asks first, sends StopAgent on yes, and sends nothing on cancel`() {
        fresh()
        val rt = host(lead, worker)
        show(rt)
        compose.onNodeWithTag("details-open").performClick()
        compose.onNodeWithTag("details-stop").performClick()
        compose.onNodeWithText("Shut down shop-fix?").assertIsDisplayed()
        compose.onNodeWithTag("action-cancel").performClick()
        assertEquals(emptyList<String>(), api.lifecycle.toList())
        compose.onNodeWithTag("details-stop").performClick()
        compose.onNodeWithTag("action-confirm").performClick()
        compose.waitUntil(5_000) { api.lifecycle.isNotEmpty() }
        assertEquals(listOf("stop w1"), api.lifecycle.toList())
    }

    @Test fun `Retire asks first and the host's refusal is shown in its own words`() {
        fresh()
        api.failLifecycle = ApiException(Code.FAILED_PRECONDITION, "[failed_precondition] w1 has an unpushed branch")
        val rt = host(lead, worker)
        show(rt)
        compose.onNodeWithTag("details-open").performClick()
        compose.onNodeWithTag("details-retire").performClick()
        compose.onNodeWithText("Retire shop-fix?").assertIsDisplayed()
        compose.onNodeWithTag("action-confirm").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("action-error").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithText("w1 has an unpushed branch").assertIsDisplayed()
        assertEquals(emptyList<String>(), api.lifecycle.toList())
    }

    @Test fun `Launch options restart a live agent with the chosen arguments, and a stopped one can't`() {
        fresh()
        val rt = host(lead, worker)
        show(rt)
        compose.onNodeWithTag("details-open").performClick()
        compose.onNodeWithTag("details-launch").performClick()
        compose.onNodeWithTag("launch-other").performTextInput("--verbose")
        compose.onNodeWithTag("launch-apply").performClick()
        compose.waitUntil(5_000) { api.restarts.isNotEmpty() }
        assertEquals(listOf("w1 --verbose"), api.restarts.toList())
    }

    @Test fun `a stopped agent offers Resume, not Shut down or Retire, and Resume asks first`() {
        fresh()
        val rt = host(lead, worker.toBuilder().setState(AgentState.AGENT_STATE_RETIRED).build())
        show(rt)
        compose.onNodeWithTag("details-open").performClick()
        compose.onNodeWithTag("details-launch").assertIsNotEnabled()
        compose.onAllNodesWithTag("details-stop").assertCountEquals(0)
        compose.onAllNodesWithTag("details-retire").assertCountEquals(0)
        compose.onNodeWithTag("details-resume").performClick()
        compose.onNodeWithText("Resume shop-fix?").assertIsDisplayed()
        compose.onNodeWithTag("action-cancel").performClick()
        assertEquals(emptyList<String>(), api.lifecycle.toList())
        compose.onNodeWithTag("details-resume").performClick()
        compose.onNodeWithTag("action-confirm").performClick()
        compose.waitUntil(5_000) { api.lifecycle.isNotEmpty() }
        assertEquals(listOf("resume w1"), api.lifecycle.toList())
    }

    private fun held(id: String, body: String) = dev.agentmesh.gen.agentmesh.v1.BacklogItem.newBuilder().setId(id).setRunId("r1").setRepo("/w/shop").setArea("api").setBody(body).setWhy("after the release").build()

    @Test fun `the details list the held work, ask the lead to start a piece, and remove one after asking`() {
        fresh()
        api.backlog = listOf(held("b1", "Split the parser"))
        val rt = host(lead, worker)
        show(rt)
        compose.onNodeWithTag("details-open").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("backlog-b1").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithText("Split the parser").assertIsDisplayed()
        compose.onNodeWithTag("backlog-start-b1").performScrollTo().performClick()
        compose.waitUntil(5_000) { api.lifecycle.isNotEmpty() }
        assertEquals(listOf("backlog-start b1"), api.lifecycle.toList())
        compose.waitUntil(5_000) { runCatching { compose.onNodeWithTag("backlog-start-b1").assertIsNotEnabled() }.isSuccess }
        compose.onNodeWithTag("backlog-remove-b1").performScrollTo().performClick()
        compose.onNodeWithText("Remove held work?").assertIsDisplayed()
        compose.onNodeWithTag("action-confirm").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("backlog-b1").fetchSemanticsNodes().isEmpty() }
        assertEquals(listOf("backlog-start b1", "backlog-remove b1"), api.lifecycle.toList())
    }

    @Test fun `a read-only device sees the held work and cannot act on it`() {
        fresh()
        api.backlog = listOf(held("b1", "Split the parser"))
        val rt = host(lead, worker, actor = ActorClass.ACTOR_CLASS_READ_ONLY_DEVICE)
        show(rt)
        compose.onNodeWithTag("details-open").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("backlog-b1").fetchSemanticsNodes().isNotEmpty() }
        compose.onAllNodesWithTag("backlog-start-b1").assertCountEquals(0)
        compose.onAllNodesWithTag("backlog-remove-b1").assertCountEquals(0)
    }

    @Test fun `the details show nothing for an empty backlog, and no quota reserve block`() {
        fresh()
        val rt = host(lead, worker)
        show(rt)
        compose.onNodeWithTag("details-open").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("run-block").fetchSemanticsNodes().isNotEmpty() }
        compose.onAllNodesWithTag("run-backlog").assertCountEquals(0)
        compose.onAllNodesWithText("Quota reserve").assertCountEquals(0)
        assertEquals(emptyList<String>(), api.lifecycle.toList())
    }

    @Test fun `the run block shows the workers as a pipeline, with the merged ones counted`() {
        fresh()
        val open = dev.agentmesh.gen.agentmesh.v1.PullRequest.newBuilder().setNumber(9).setUrl("https://x/pull/9").setState("open").setAgentId("w1").build()
        val merged = dev.agentmesh.gen.agentmesh.v1.PullRequest.newBuilder().setNumber(5).setUrl("https://x/pull/5").setState("merged").setAgentId("gone").build()
        api.overview = dev.agentmesh.gen.agentmesh.v1.RunOverview.newBuilder().setRunId("r1")
            .addWorking(
                dev.agentmesh.gen.agentmesh.v1.OverviewAgent.newBuilder().setAgentId("w1").setName("fix").setRole(AgentRole.AGENT_ROLE_WORKER)
                    .setStage(dev.agentmesh.gen.agentmesh.v1.AgentStage.AGENT_STAGE_REVIEW).setStageDetail("round 2 · 1 of 3 answered").addPullRequests(open),
            )
            .addDonePrs(dev.agentmesh.gen.agentmesh.v1.OverviewPR.newBuilder().setAgentName("gone").setPullRequest(merged)).build()
        val rt = host(lead, worker)
        show(rt)
        compose.onNodeWithTag("details-open").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("run-row-w1").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("run-progress").assertTextContains("1 of 2 merged")
        compose.onNodeWithTag("run-stage-w1", useUnmergedTree = true).assertTextContains("Review")
        compose.onNodeWithTag("track-w1", useUnmergedTree = true).assertContentDescriptionEquals("Plan, Build, Review, Checks, Merged: now at Review")
        compose.onNodeWithTag("run-merged-5", useUnmergedTree = true).assertExists()
    }

    @Test fun `the run block does not say nothing runs while a worker with no pull request works`() {
        fresh()
        api.overview = dev.agentmesh.gen.agentmesh.v1.RunOverview.newBuilder().setRunId("r1")
            .addWorking(dev.agentmesh.gen.agentmesh.v1.OverviewAgent.newBuilder().setAgentId("w2").setName("research").setRole(AgentRole.AGENT_ROLE_WORKER).setNow("Reading the docs")).build()
        val rt = host(lead, worker)
        show(rt)
        compose.onNodeWithTag("details-open").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("run-row-w2").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("run-progress").assertTextContains("No changes yet")
        compose.onAllNodesWithText("Nothing is running.").assertCountEquals(0)
    }

    @Test fun `the lead's decisions are listed read-only once opened`() {
        fresh()
        api.overview = dev.agentmesh.gen.agentmesh.v1.RunOverview.newBuilder().setRunId("r1")
            .addDecisions(dev.agentmesh.gen.agentmesh.v1.RunDecision.newBuilder().setId(1).setText("Keep the old parser").setBy(Actor.newBuilder().setName("shop-lead"))).build()
        val rt = host(lead, worker)
        show(rt)
        compose.onNodeWithTag("details-open").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("decisions-toggle").fetchSemanticsNodes().isNotEmpty() }
        compose.onAllNodesWithText("Keep the old parser").assertCountEquals(0)
        compose.onNodeWithTag("decisions-toggle").performScrollTo().performClick()
        compose.onNodeWithText("Keep the old parser").assertIsDisplayed()
        compose.onNode(hasText("shop-lead") and hasAnyAncestor(hasTestTag("decision-1"))).assertExists()
    }

    @Test fun `the terminal toggle swaps the chat for the terminal and back`() {
        fresh()
        val rt = host(lead, worker)
        show(rt)
        compose.onNodeWithTag("chat").assertIsDisplayed()
        compose.onNodeWithTag("terminal-toggle").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("chat").fetchSemanticsNodes().isEmpty() }
        compose.onNodeWithTag("terminal-toggle").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("chat").fetchSemanticsNodes().isNotEmpty() }
    }

    @Test fun `a long press on a reply offers Quote, which opens the reply with the lines marked`() {
        fresh(listOf(entry("1", TranscriptKind.TRANSCRIPT_KIND_ASSISTANT, "On it.\nSecond line.")))
        val rt = host(lead, worker.toBuilder().setState(AgentState.AGENT_STATE_IDLE).build())
        show(rt)
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("chat-assistant").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("chat-assistant").performTouchInput { longClick() }
        compose.onNodeWithTag("msg-copy").assertIsDisplayed()
        compose.onNodeWithTag("msg-quote").performClick()
        compose.onNodeWithTag("prompt").assertTextContains("> On it.\n> Second line.", substring = true)
    }

    @Test fun `a stopped agent has no composer to quote into, so the menu does not offer Quote`() {
        fresh(listOf(entry("1", TranscriptKind.TRANSCRIPT_KIND_ASSISTANT, "On it.")))
        val rt = host(lead, worker.toBuilder().setState(AgentState.AGENT_STATE_EXITED).build())
        show(rt)
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("chat-assistant").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("chat-assistant").performTouchInput { longClick() }
        compose.onNodeWithTag("msg-copy").assertIsDisplayed()
        compose.onAllNodesWithTag("msg-quote").assertCountEquals(0)
    }

    @Test fun `right after a send the emptied box does not offer Stop, so a second tap cannot stop the turn`() {
        fresh()
        val rt = host(lead, worker)
        show(rt)
        compose.onNodeWithTag("prompt").performTextInput("and this")
        compose.onNodeWithTag("send").performClick()
        compose.onAllNodesWithTag("stop").assertCountEquals(0)
        compose.onNodeWithTag("outgoing-text").assertIsDisplayed()
        // A moment later the box is empty and the agent works: Stop is offered again.
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("stop").fetchSemanticsNodes().isNotEmpty() }
        assertTrue(api.interrupts.isEmpty())
    }

    @Test fun `while the agent works an empty box offers Stop, typing turns it into Send, and Stop interrupts`() {
        fresh()
        val rt = host(lead, worker)
        show(rt)
        compose.onNodeWithTag("stop").assertIsDisplayed()
        compose.onAllNodesWithTag("send").assertCountEquals(0)
        compose.onNodeWithTag("stop").performClick()
        compose.waitUntil(5_000) { api.interrupts.isNotEmpty() }
        assertEquals(listOf("w1"), api.interrupts.toList())
        compose.onNodeWithTag("prompt").performTextInput("and the readme")
        compose.onNodeWithTag("send").assertIsDisplayed()
        compose.onAllNodesWithTag("stop").assertCountEquals(0)
    }

    @Test fun `while the agent works the send button sends now for a listed CLI, and Later queues`() {
        fresh()
        val rt = host(lead, worker)
        show(rt)
        compose.onAllNodesWithTag("queue").assertCountEquals(0) // nothing written
        compose.onNodeWithTag("prompt").performTextInput("urgent")
        // claude is in the host's send-now list by default: the button sends now, Later queues.
        compose.onNodeWithTag("queue").assertIsDisplayed()
        compose.onNodeWithTag("send").performClick()
        compose.waitUntil(5_000) { api.sentNow.isNotEmpty() }
        assertEquals(listOf("urgent"), api.sentNow.toList())
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("stop").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("prompt").performTextInput("later")
        compose.onNodeWithTag("queue").performClick()
        compose.waitUntil(5_000) { api.prompts.size == 2 }
        assertEquals(listOf("urgent"), api.sentNow.toList())
    }

    @Test fun `an idle agent has no Send now`() {
        fresh()
        show(host(lead, worker.toBuilder().setState(AgentState.AGENT_STATE_IDLE).build()))
        compose.onNodeWithTag("prompt").performTextInput("hello")
        compose.onAllNodesWithTag("send-now").assertCountEquals(0)
    }

    @Test fun `an agent waiting at a prompt has no Stop, as Esc there would deny the dialog`() {
        fresh()
        val rt = host(lead, worker.toBuilder().setState(AgentState.AGENT_STATE_NEEDS_INPUT).build())
        show(rt)
        compose.onAllNodesWithTag("stop").assertCountEquals(0)
        compose.onNodeWithTag("prompt-at-prompt").assertIsDisplayed()
    }

    @Test fun `an agent that is not Claude has no Stop`() {
        fresh()
        val rt = host(lead, worker.toBuilder().setKind("opencode").build())
        show(rt)
        compose.onAllNodesWithTag("stop").assertCountEquals(0)
        compose.onAllNodesWithTag("send").assertCountEquals(0) // an empty box: Send only appears with text
    }

    @Test fun `a prompt the host queues shows under the conversation, can be taken back to edit or dropped`() {
        fresh()
        api.queueNext = "working"
        val rt = host(lead, worker)
        show(rt)
        compose.onNodeWithTag("prompt").performTextInput("also fix the readme")
        compose.onNodeWithTag("queue").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("queued-q1").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithText("Sent when it finishes its turn").assertIsDisplayed()
        // Sent: the box is empty.
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("stop").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("queued-edit-q1").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("queued-q1").fetchSemanticsNodes().isEmpty() }
        assertEquals(listOf("q1"), api.withdrawn.toList())
        compose.onNodeWithTag("prompt").assertTextContains("also fix the readme", substring = true)
    }

    @Test fun `a queued prompt the host listed is dropped with the cross`() {
        fresh()
        api.queued["w1"] = listOf(queuedPrompt("p1", "w1", "later", held = "draft"))
        val rt = host(lead, worker)
        show(rt)
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("queued-p1").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithText("Held: its input box holds a draft. Clear it in the terminal, or send this anyway").assertIsDisplayed()
        compose.onNodeWithTag("queued-drop-p1").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("queued-p1").fetchSemanticsNodes().isEmpty() }
        assertEquals(listOf("p1"), api.withdrawn.toList())
        // Dropped, not edited: nothing is put in the box.
        compose.onNodeWithTag("prompt").assertTextContains("", substring = true)
    }

    @Test fun `a prompt held by a draft is sent over it after the draft is named and confirmed`() {
        fresh()
        api.queued["w1"] = listOf(queuedPrompt("p1", "w1", "later", held = "draft", heldText = "half a thou"))
        val rt = host(lead, worker)
        show(rt)
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("queued-anyway-p1").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("queued-anyway-p1").performClick()
        compose.onNodeWithTag("send-anyway-draft").assertTextContains("half a thou", substring = true)
        compose.onNodeWithTag("send-anyway-confirm").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("queued-p1").fetchSemanticsNodes().isEmpty() }
        assertEquals(listOf(listOf("w1", "p1", "half a thou")), api.overDrafts.toList())
    }

    @Test fun `a prompt held for another reason has no Send anyway`() {
        fresh()
        api.queued["w1"] = listOf(queuedPrompt("p1", "w1", "later", held = "working"), queuedPrompt("p2", "w1", "then", held = "draft"))
        val rt = host(lead, worker)
        show(rt)
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("queued-p1").fetchSemanticsNodes().isNotEmpty() }
        compose.onAllNodesWithTag("queued-anyway-p1").assertCountEquals(0)
        compose.onAllNodesWithTag("queued-anyway-p2").assertCountEquals(0) // no draft text to name
    }

    @Test fun `a queue that arrives under a long conversation is brought into view`() {
        fresh((1..40).map { entry("$it", if (it % 2 == 1) TranscriptKind.TRANSCRIPT_KIND_USER else TranscriptKind.TRANSCRIPT_KIND_ASSISTANT, "Line $it of a long conversation that fills the screen.\n\nWith a second paragraph.") })
        api.queued["w1"] = listOf(queuedPrompt("p1", "w1", "later", held = "working"))
        val rt = host(lead, worker)
        show(rt)
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("queued-p1").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("queued-p1").assertIsDisplayed()
    }

    @Test fun `a stopped agent's queue can be dropped but not taken back into a box that is off`() {
        fresh()
        api.queued["w1"] = listOf(queuedPrompt("p1", "w1", "later", held = "stopped"))
        val rt = host(lead, worker.toBuilder().setState(AgentState.AGENT_STATE_EXITED).build())
        show(rt)
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("queued-p1").fetchSemanticsNodes().isNotEmpty() }
        compose.onAllNodesWithTag("queued-edit-p1").assertCountEquals(0)
        compose.onNodeWithTag("queued-drop-p1").assertIsDisplayed()
    }

    @Test fun `Send empties the box and the prompt is a bubble at once, before the host has answered`() {
        fresh()
        val gate = kotlinx.coroutines.CompletableDeferred<Unit>()
        api.promptGate = gate
        val rt = host(lead, worker.toBuilder().setState(AgentState.AGENT_STATE_IDLE).build())
        show(rt)
        compose.onNodeWithTag("prompt").performTextInput("do it now")
        compose.onNodeWithTag("send").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("outgoing-sending").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithText("Sending\u2026").assertIsDisplayed()
        compose.onNodeWithTag("outgoing-text").assertTextContains("do it now")
        compose.onNodeWithTag("prompt").assertTextContains("", substring = false)
        // The host queues it: the queue's bubble takes its place.
        api.queueNext = "working"
        gate.complete(Unit)
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("queued-q1").fetchSemanticsNodes().isNotEmpty() }
        compose.onAllNodesWithTag("outgoing-sending").assertCountEquals(0)
        assertEquals(listOf("w1" to "do it now"), api.prompts.toList())
    }

    @Test fun `a prompt the host typed stays as Sent until the record has it, and is then the record's own bubble`() {
        fresh()
        val rt = host(lead, worker.toBuilder().setState(AgentState.AGENT_STATE_IDLE).build())
        show(rt)
        compose.waitUntil(5_000) { rt.outbox.value.isEmpty() && compose.onAllNodesWithTag("prompt").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("prompt").performTextInput("typed at once")
        compose.onNodeWithTag("send").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("outgoing-sent").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithText("Sent").assertIsDisplayed()
        // The record shows it (the next read): the transcript's bubble replaces this one.
        api.transcript = { _, _, _ -> page(listOf(entry("1", TranscriptKind.TRANSCRIPT_KIND_USER, "typed at once"))) }
        compose.waitUntil(8_000) { compose.onAllNodesWithTag("outgoing-sent").fetchSemanticsNodes().isEmpty() }
        compose.onAllNodesWithTag("chat-user").assertCountEquals(1)
        assertTrue(rt.outbox.value.isEmpty())
    }

    @Test fun `a record that has the prompt before the host's answer is back still ends its bubble, and a prompt that is out can't be taken back`() {
        fresh()
        val gate = kotlinx.coroutines.CompletableDeferred<Unit>()
        api.promptGate = gate
        val rt = host(lead, worker.toBuilder().setState(AgentState.AGENT_STATE_IDLE).build())
        show(rt)
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("prompt").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("prompt").performTextInput("echoed early")
        compose.onNodeWithTag("send").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("outgoing-sending").fetchSemanticsNodes().isNotEmpty() }
        // Out, so the host has it already: taking it back would send it twice.
        assertEquals(null, rt.takeOutgoing(rt.outbox.value.single().id))
        assertEquals(1, rt.outbox.value.size)
        // The snapshot is taken while it is out, so a record that shows the prompt before the answer is back is not taken for older.
        compose.waitUntil(5_000) { rt.outbox.value.single().seen != null }
        api.transcript = { _, _, _ -> page(listOf(entry("1", TranscriptKind.TRANSCRIPT_KIND_USER, "echoed early"))) }
        gate.complete(Unit)
        compose.waitUntil(8_000) { rt.outbox.value.isEmpty() }
    }

    @Test fun `a refused send stays on its bubble with Retry and Edit, and the refusal is the host's words`() {
        fresh()
        api.failPrompt = RuntimeException("its input box holds a draft")
        val rt = host(lead, worker.toBuilder().setState(AgentState.AGENT_STATE_IDLE).build())
        show(rt)
        compose.onNodeWithTag("prompt").performTextInput("try this")
        compose.onNodeWithTag("send").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("outgoing-failed").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithText("Not sent: its input box holds a draft").assertIsDisplayed()
        // Retry sends it again, and the bubble goes when the host has it.
        api.failPrompt = null
        compose.onNodeWithTag("outgoing-retry").performClick()
        compose.waitUntil(5_000) { api.prompts.isNotEmpty() }
        assertEquals(listOf("w1" to "try this"), api.prompts.toList())
    }

    @Test fun `Edit on a refused bubble takes the text back into the box, after what was typed since, and Drop forgets it`() {
        fresh()
        api.failPrompt = RuntimeException("no")
        val rt = host(lead, worker.toBuilder().setState(AgentState.AGENT_STATE_IDLE).build())
        show(rt)
        compose.onNodeWithTag("prompt").performTextInput("step 1")
        compose.onNodeWithTag("send").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("outgoing-failed").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("prompt").performTextInput("step 2")
        compose.onNodeWithTag("outgoing-edit").performClick()
        compose.onAllNodesWithTag("outgoing-failed").assertCountEquals(0)
        compose.onNodeWithTag("prompt").assertTextContains("step 1", substring = true)
        compose.onNodeWithTag("prompt").assertTextContains("step 2", substring = true)
        compose.onNodeWithTag("send").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("outgoing-failed").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("outgoing-drop").performClick()
        compose.onAllNodesWithTag("outgoing-failed").assertCountEquals(0)
        assertTrue(rt.outbox.value.isEmpty())
    }

    @Test fun `a refused bubble is still there after the view was left for the terminal and came back`() {
        fresh()
        api.failPrompt = RuntimeException("its input box holds a draft")
        val rt = host(lead, worker.toBuilder().setState(AgentState.AGENT_STATE_IDLE).build())
        show(rt)
        compose.onNodeWithTag("prompt").performTextInput("do not lose me")
        compose.onNodeWithTag("send").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("outgoing-failed").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("terminal-toggle").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("chat").fetchSemanticsNodes().isEmpty() }
        compose.onNodeWithTag("terminal-toggle").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("outgoing-failed").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("outgoing-text").assertTextContains("do not lose me")
    }

    @Test fun `several prompts sent in a row reach the host in the order they were sent`() {
        fresh()
        val gate = kotlinx.coroutines.CompletableDeferred<Unit>()
        api.promptGate = gate
        val rt = host(lead, worker.toBuilder().setState(AgentState.AGENT_STATE_IDLE).build())
        show(rt)
        for (t in listOf("one", "two", "three")) {
            compose.onNodeWithTag("prompt").performTextInput(t)
            compose.onNodeWithTag("send").performClick()
        }
        compose.waitUntil(5_000) { rt.outbox.value.size == 3 }
        gate.complete(Unit)
        compose.waitUntil(5_000) { api.prompts.size == 3 }
        assertEquals(listOf("one", "two", "three"), api.prompts.map { it.second })
    }

    @Test fun `a read-only device sees the queue but not the buttons to change it`() {
        fresh()
        api.queued["w1"] = listOf(queuedPrompt("p1", "w1", "later"))
        val rt = host(lead, worker, actor = ActorClass.ACTOR_CLASS_READ_ONLY_DEVICE)
        show(rt)
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("queued-p1").fetchSemanticsNodes().isNotEmpty() }
        compose.onAllNodesWithTag("queued-edit-p1").assertCountEquals(0)
        compose.onAllNodesWithTag("queued-drop-p1").assertCountEquals(0)
    }

    @Test fun `what is typed is kept on the device as the agent's draft, and forgotten once sent`() {
        fresh()
        val rt = host(lead, worker.toBuilder().setState(AgentState.AGENT_STATE_IDLE).build())
        show(rt)
        compose.onNodeWithTag("prompt").performTextInput("half a thought")
        compose.waitUntil(5_000) { container.prefs.draft(rt.hostId, "w1") == "half a thought" }
        compose.onNodeWithTag("send").performClick()
        compose.waitUntil(5_000) { api.prompts.isNotEmpty() }
        compose.waitUntil(5_000) { container.prefs.draft(rt.hostId, "w1").isEmpty() }
    }

    @Test fun `a draft kept on the device opens in the box`() {
        fresh()
        val rt = host(lead, worker.toBuilder().setState(AgentState.AGENT_STATE_IDLE).build())
        container.prefs.setDraft(rt.hostId, "w1", "from last time")
        show(rt)
        compose.onNodeWithTag("prompt").assertTextContains("from last time", substring = true)
    }

    @Test fun `Enter on a list item continues the list, and the format row wraps what is typed`() {
        fresh()
        val rt = host(lead, worker.toBuilder().setState(AgentState.AGENT_STATE_IDLE).build())
        show(rt)
        // The row of buttons is there only while the box is focused.
        compose.onAllNodesWithTag("format-row").assertCountEquals(0)
        compose.onNodeWithTag("prompt").performClick()
        compose.onNodeWithTag("format-row").assertIsDisplayed()
        compose.onNodeWithTag("prompt").performTextInput("- one")
        compose.onNodeWithTag("prompt").performTextInput("\n")
        compose.onNodeWithTag("prompt").assertTextContains("- one\n- ", substring = true)
        // An empty item ends the list.
        compose.onNodeWithTag("prompt").performTextInput("\n")
        compose.onNodeWithTag("prompt").assertTextContains("- one\n", substring = true)
        compose.onNodeWithTag("format-bold").performClick()
        compose.onNodeWithTag("prompt").assertTextContains("****", substring = true)
    }

    @Test fun `each prompt and reply shows its time beside it, in full on a long press`() {
        val at = { ms: Long -> com.google.protobuf.Timestamp.newBuilder().setSeconds(ms / 1000).build() }
        val now = System.currentTimeMillis()
        fresh(listOf(
            TranscriptEntry.newBuilder().setId("1").setKind(TranscriptKind.TRANSCRIPT_KIND_USER).setText("fix the typo").setTime(at(now - 3_600_000)).build(),
            TranscriptEntry.newBuilder().setId("2").setKind(TranscriptKind.TRANSCRIPT_KIND_ASSISTANT).setText("Done.").setTime(at(now - 3_590_000)).build(),
            TranscriptEntry.newBuilder().setId("3").setKind(TranscriptKind.TRANSCRIPT_KIND_USER).setText("thanks").setTime(at(now - 60_000)).build(),
        ))
        val rt = host(lead, worker.toBuilder().setState(AgentState.AGENT_STATE_IDLE).build())
        show(rt)
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("chat-user").fetchSemanticsNodes().size == 2 }
        // Every prompt and reply has its time, on no line of its own.
        assertEquals(3, compose.onAllNodesWithTag("chat-time").fetchSemanticsNodes().size)
        compose.onAllNodesWithTag("chat-user")[0].performTouchInput { longClick() }
        compose.onNodeWithTag("msg-when").assertIsDisplayed()
    }

    // ── The prompts only the user answers ──

    private fun pending(id: String, kind: PermissionKind) = PendingPermission.newBuilder().setId(id).setRunId("r1").setAgentId("w1").setAgentName("shop-fix").setForUser(true).setKind(kind)

    @Test fun `a question is a card whose options are answered from here`() {
        val q = PromptQuestion.newBuilder().setQuestion("Which color do you want?").setHeader("Color")
            .addOptions(PromptOption.newBuilder().setLabel("Red")).addOptions(PromptOption.newBuilder().setLabel("Blue")).build()
        api = RecordingApi().apply {
            transcript = { _, _, _ -> page(emptyList()) }
            permissionList = listOf(pending("p1", PermissionKind.PERMISSION_KIND_QUESTION).setToolUseId("tu1").addQuestions(q).build())
        }
        NotificationsTest.api = api
        show(host(worker))
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("prompt-card").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithText("Which color do you want?").assertIsDisplayed()
        // The question's header is its badge.
        compose.onNodeWithText("Color").assertIsDisplayed()
        compose.onNodeWithTag("prompt-answer").assertIsNotEnabled()
        compose.onNodeWithTag("option-0-Red").performClick()
        compose.onNodeWithTag("prompt-answer").performClick()
        compose.waitUntil(5_000) { api.decisions.isNotEmpty() }
        assertEquals("allow", api.decisions.last()[1])
        assertEquals(listOf("Red"), (api.decisions.last()[3] as List<*>).map { (it as dev.agentmesh.gen.agentmesh.v1.PromptAnswer).labelsList }.flatten())
    }

    @Test fun `a plan is approved with the mode it goes on in, or sent back with what to change`() {
        api = RecordingApi().apply {
            transcript = { _, _, _ -> page(emptyList()) }
            permissionList = listOf(pending("p1", PermissionKind.PERMISSION_KIND_PLAN).setPlan("# The plan\nChange the typo").build())
        }
        NotificationsTest.api = api
        show(host(worker))
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("plan-card").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithText("The plan").assertIsDisplayed()
        compose.onNodeWithTag("plan-mode-accept").performClick()
        compose.onNodeWithTag("plan-approve").performClick()
        compose.waitUntil(5_000) { api.decisions.isNotEmpty() }
        assertEquals("allow", api.decisions.last()[1])
        assertEquals("acceptEdits", api.decisions.last()[4])
    }

    @Test fun `a tool only the user decides is allowed, or denied with the reason`() {
        api = RecordingApi().apply {
            transcript = { _, _, _ -> page(emptyList()) }
            permissionList = listOf(pending("p1", PermissionKind.PERMISSION_KIND_TOOL).setTool("Bash").setSummary("rm -rf build").build())
        }
        NotificationsTest.api = api
        show(host(worker))
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("tool-card").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithText("rm -rf build").assertIsDisplayed()
        compose.onNodeWithText("wants to use Bash").assertIsDisplayed()
        compose.onNodeWithTag("tool-deny").performClick()
        compose.onNodeWithTag("tool-why").performTextInput("not this repo")
        compose.onNodeWithTag("tool-deny-send").performClick()
        compose.waitUntil(5_000) { api.decisions.isNotEmpty() }
        assertEquals("deny", api.decisions.last()[1])
        assertEquals("not this repo", api.decisions.last()[2])
    }

    @Test fun `a question can be dismissed, and a plan sent back with what to change`() {
        api = RecordingApi().apply {
            transcript = { _, _, _ -> page(emptyList()) }
            permissionList = listOf(pending("p1", PermissionKind.PERMISSION_KIND_QUESTION).addQuestions(
                PromptQuestion.newBuilder().setQuestion("Which color do you want?").addOptions(PromptOption.newBuilder().setLabel("Red")),
            ).build())
        }
        NotificationsTest.api = api
        show(host(worker))
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("question-card").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("prompt-dismiss").performClick()
        compose.waitUntil(5_000) { api.decisions.isNotEmpty() }
        assertEquals("deny", api.decisions.last()[1])
        assertTrue((api.decisions.last()[2] as String).isNotEmpty())
    }

    @Test fun `a plan can be sent back with what to change`() {
        api = RecordingApi().apply {
            transcript = { _, _, _ -> page(emptyList()) }
            permissionList = listOf(pending("p1", PermissionKind.PERMISSION_KIND_PLAN).setPlan("# The plan").build())
        }
        NotificationsTest.api = api
        show(host(worker))
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("plan-card").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("plan-changes").performClick()
        compose.onNodeWithTag("plan-why").performTextInput("change the third step")
        compose.onNodeWithTag("plan-send-back").performClick()
        compose.waitUntil(5_000) { api.decisions.isNotEmpty() }
        assertEquals("deny", api.decisions.last()[1])
        assertEquals("change the third step", api.decisions.last()[2])
    }

    @Test fun `an answered prompt's card leaves the chat`() {
        api = RecordingApi().apply {
            transcript = { _, _, _ -> page(emptyList()) }
            permissionList = listOf(pending("p1", PermissionKind.PERMISSION_KIND_TOOL).setTool("Bash").build())
        }
        NotificationsTest.api = api
        show(host(worker))
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("tool-card").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("tool-allow").performClick()
        compose.waitUntil(5_000) { api.decisions.isNotEmpty() }
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("tool-card").fetchSemanticsNodes().isEmpty() }
    }

    @Test fun `a read-only device sees a prompt but its buttons are off`() {
        api = RecordingApi().apply {
            transcript = { _, _, _ -> page(emptyList()) }
            permissionList = listOf(pending("p1", PermissionKind.PERMISSION_KIND_TOOL).setTool("Bash").build())
        }
        NotificationsTest.api = api
        show(host(worker, actor = ActorClass.ACTOR_CLASS_READ_ONLY_DEVICE))
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("tool-card").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("tool-allow").assertIsNotEnabled()
        compose.onNodeWithTag("tool-deny").assertIsNotEnabled()
        compose.onNodeWithText("This device is read-only: answer it from another device, or at the agent's terminal.").assertIsDisplayed()
    }

    @Test fun `a prompt answered elsewhere says so and its card waits for the next list`() {
        api = RecordingApi().apply {
            transcript = { _, _, _ -> page(emptyList()) }
            permissionList = listOf(pending("p1", PermissionKind.PERMISSION_KIND_TOOL).setTool("Bash").build())
            failDecide = ApiException(Code.NOT_FOUND, "[not_found] no such prompt")
        }
        NotificationsTest.api = api
        show(host(worker))
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("tool-card").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("tool-allow").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithText("Already answered (at its terminal, from another device, or it ran out).").fetchSemanticsNodes().isNotEmpty() }
    }

    @Test fun `a question already asked is a row that says it waits, then what was answered`() {
        val q = PromptQuestion.newBuilder().setQuestion("Which color do you want?").addOptions(PromptOption.newBuilder().setLabel("Red")).build()
        val asked = TranscriptEntry.newBuilder().setId("q1").setKind(TranscriptKind.TRANSCRIPT_KIND_TOOL_CALL).setTool("AskUserQuestion").setToolUseId("tu1").addQuestions(q).build()
        val answered = TranscriptEntry.newBuilder().setId("r1").setKind(TranscriptKind.TRANSCRIPT_KIND_TOOL_RESULT).setToolUseId("tu1")
            .setText("Your questions have been answered: \"Which color do you want?\"=\"Red\".").build()
        api = RecordingApi().apply { transcript = { _, _, _ -> page(listOf(asked)) } }
        NotificationsTest.api = api
        show(host(worker))
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("asked-row").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithText("Asked a question · no answer yet").assertIsDisplayed()
        api.transcript = { _, _, _ -> page(listOf(asked, answered)) }
        // Another read brings the answer (the agent's own events ask for one).
        compose.waitUntil(5_000) { compose.onAllNodesWithText("→ Red").fetchSemanticsNodes().isNotEmpty() }
    }

    // ── The composer's commands, output, files and context ──

    @Test fun `the slash popup lists the host's commands, and a pick writes one`() {
        api = RecordingApi().apply {
            transcript = { _, _, _ -> page(emptyList()) }
            agentCommands = ListAgentCommandsResponse.newBuilder().setSupported(true).addCommands(
                AgentCommand.newBuilder().setName("compact").setDescription("Free up context").setArgumentHint("<focus>"),
            ).addCommands(AgentCommand.newBuilder().setName("context").setDescription("Show the context")).build()
        }
        NotificationsTest.api = api
        val rt = host(worker)
        show(rt)
        compose.onNodeWithTag("prompt").performTextInput("/co")
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("command-popup").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("command-compact").assertIsDisplayed()
        compose.onNodeWithTag("command-context").assertIsDisplayed()
        compose.onNodeWithTag("command-compact").performClick()
        compose.onNodeWithTag("prompt").assertTextContains("/compact", substring = true)
    }

    @Test fun `a command that ends the CLI asks first`() {
        api = RecordingApi().apply {
            transcript = { _, _, _ -> page(emptyList()) }
            agentCommands = ListAgentCommandsResponse.newBuilder().setSupported(true)
                .addCommands(AgentCommand.newBuilder().setName("exit").setDanger(true)).build()
        }
        NotificationsTest.api = api
        val rt = host(worker)
        show(rt)
        compose.onNodeWithTag("prompt").performTextInput("/exit")
        compose.onNodeWithTag("send").performClick()
        compose.onNodeWithTag("end-session-why").assertIsDisplayed()
        assertEquals(emptyList<Pair<String, String>>(), api.prompts.toList())
        // Cancel keeps the words in the box and sends nothing.
        compose.onNodeWithText("Cancel").performClick()
        compose.onNodeWithTag("end-session-why").assertDoesNotExist()
        compose.onNodeWithTag("prompt").assertTextContains("/exit", substring = true)
        assertEquals(emptyList<Pair<String, String>>(), api.prompts.toList())
        compose.onNodeWithTag("send").performClick()
        compose.onNodeWithTag("end-session-why").assertIsDisplayed()
        compose.onNodeWithTag("end-session-confirm").performClick()
        compose.waitUntil(5_000) { api.prompts.any { it.second == "/exit" } }
    }

    @Test fun `Send now keeps its meaning through the question before a command that ends the CLI`() {
        api = RecordingApi().apply { transcript = { _, _, _ -> page(emptyList()) } }
        NotificationsTest.api = api
        show(host(worker.toBuilder().setKind("opencode").build()))
        compose.onNodeWithTag("prompt").performTextInput("/exit")
        compose.onNodeWithTag("send-now").performClick()
        compose.onNodeWithTag("end-session-why").assertIsDisplayed()
        compose.onNodeWithTag("end-session-confirm").performClick()
        compose.waitUntil(5_000) { api.sentNow.contains("/exit") }
    }

    @Test fun `a CLI whose attachments and suggestion are not checked says why and is asked for neither`() {
        api = RecordingApi().apply { transcript = { _, _, _ -> page(emptyList()) }; suggestion = "run the tests" }
        NotificationsTest.api = api
        show(host(worker.toBuilder().setKind("copilot").setState(AgentState.AGENT_STATE_IDLE).build()))
        compose.onNodeWithTag("attach").assertIsNotEnabled()
        compose.onNodeWithText("Attachments aren't available for copilot yet: its CLI reading a file isn't checked.").assertIsDisplayed()
        Thread.sleep(1_200)
        compose.waitForIdle()
        assertEquals(0, api.suggestionReads)
    }

    @Test fun `a command's own output is shown in the chat`() {
        api = RecordingApi().apply {
            transcript = { _, _, _ -> page(listOf(entry("1", TranscriptKind.TRANSCRIPT_KIND_USER, "/context"), entry("2", TranscriptKind.TRANSCRIPT_KIND_COMMAND_OUTPUT, "Context 12k/200k"))) }
        }
        NotificationsTest.api = api
        show(host(worker))
        compose.waitUntil(5_000) { compose.onAllNodesWithText("Context 12k/200k").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("chat-output").assertIsDisplayed()
    }

    @Test fun `a staged file is the state the screen holds, by the name it was picked by`() {
        api = RecordingApi().apply { transcript = { _, _, _ -> page(emptyList()) } }
        NotificationsTest.api = api
        val rt = host(worker)
        val files = androidx.compose.runtime.mutableStateOf(listOf(Attached("/home/u/att/a1.png", "Screenshot 1.png")))
        compose.setContent {
            CompositionLocalProvider(LocalContainer provides container) { AgentMeshTheme(theme) { ChatTab(rt, "w1", attachments = files) } }
        }
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("attachments").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithText("Screenshot 1.png").assertIsDisplayed()
        // The state is the screen's: what it drops, the composer drops (the terminal toggle keeps it the other way).
        files.value = emptyList()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("attachments").fetchSemanticsNodes().isEmpty() }
    }

    @Test fun `a queued prompt shows its file lines as chips, and taking it back restores them as staged files`() {
        fresh()
        api.queued["w1"] = listOf(queuedPrompt("p1", "w1", "[file: /a/notes.txt]\n[image: C:\\shots\\one.png]\n[file: /a/notes.txt]\nfix the typo", held = "working"))
        val rt = host(lead, worker)
        val files = androidx.compose.runtime.mutableStateOf(emptyList<Attached>())
        compose.setContent {
            CompositionLocalProvider(LocalContainer provides container) { AgentMeshTheme(theme) { ChatTab(rt, "w1", attachments = files) } }
        }
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("queued-p1").fetchSemanticsNodes().isNotEmpty() }
        // Chips, not the raw lines: a Windows host's path is cut on its own separator too.
        // The bubble shows every line it was sent with (notes.txt twice); only the staging is by path.
        compose.onAllNodesWithText("file: notes.txt").assertCountEquals(2)
        compose.onNodeWithText("image: one.png").assertIsDisplayed()
        compose.onAllNodesWithText("[file: /a/notes.txt]", substring = true).assertCountEquals(0)
        compose.onNodeWithTag("queued-edit-p1").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("queued-p1").fetchSemanticsNodes().isEmpty() }
        compose.onNodeWithTag("prompt").assertTextContains("fix the typo", substring = true)
        assertEquals(listOf("/a/notes.txt", "C:\\shots\\one.png"), files.value.map { it.path })
        assertEquals(listOf("notes.txt", "one.png"), files.value.map { it.name })
        // A path named twice is staged once; the words in the box carry no ref line, the staged files do.
        compose.onAllNodesWithText("[file:", substring = true).assertCountEquals(0)
    }

    @Test fun `a refused bubble with a file shows the chip, and Edit stages the file again`() {
        fresh()
        api.failPrompt = RuntimeException("no")
        val rt = host(lead, worker.toBuilder().setState(AgentState.AGENT_STATE_IDLE).build())
        val files = androidx.compose.runtime.mutableStateOf(listOf(Attached("/a/notes.txt", "notes.txt")))
        compose.setContent {
            CompositionLocalProvider(LocalContainer provides container) { AgentMeshTheme(theme) { ChatTab(rt, "w1", attachments = files) } }
        }
        compose.onNodeWithTag("prompt").performTextInput("read it")
        compose.onNodeWithTag("send").performClick()
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("outgoing-failed").fetchSemanticsNodes().isNotEmpty() }
        assertEquals(emptyList<Attached>(), files.value)
        compose.onNodeWithText("file: notes.txt").assertIsDisplayed()
        compose.onNodeWithTag("outgoing-edit").performClick()
        compose.onAllNodesWithTag("outgoing-failed").assertCountEquals(0)
        compose.onNodeWithTag("prompt").assertTextContains("read it", substring = true)
        assertEquals(listOf("/a/notes.txt"), files.value.map { it.path })
    }

    @Test fun `a prompt's file lines are chips above its words`() {
        api = RecordingApi().apply {
            transcript = { _, _, _ -> page(listOf(entry("1", TranscriptKind.TRANSCRIPT_KIND_USER, "[file: /a/notes.txt]\nfix the typo"))) }
        }
        NotificationsTest.api = api
        show(host(worker))
        compose.waitUntil(5_000) { compose.onAllNodesWithText("fix the typo").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("chat-refs").assertIsDisplayed()
        compose.onNodeWithText("file: notes.txt").assertIsDisplayed()
    }

    @Test fun `the context meter shows the window and the daemon's marks`() {
        api = RecordingApi().apply {
            transcript = { _, _, _ -> page(emptyList()) }
            progress = mapOf("w1" to GetAgentProgressResponse.newBuilder().setSupported(true).setContextTokens(128_000).setContextWindow(200_000)
                .addMarks(ContextMark.newBuilder().setTokens(150_000).setLabel("the mesh compacts this worker").setSetting("compact.followup")).build())
        }
        NotificationsTest.api = api
        show(host(worker))
        compose.waitUntil(5_000) { compose.onAllNodesWithTag("context-meter").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithText("128k / 200k").assertIsDisplayed()
        compose.onNodeWithTag("context-meter").performClick()
        compose.onNodeWithText("the mesh compacts this worker at 150k").assertIsDisplayed()
    }

    @Test fun `Claude's suggested prompt is offered and taken`() {
        api = RecordingApi().apply { transcript = { _, _, _ -> page(emptyList()) }; suggestion = "run the tests" }
        NotificationsTest.api = api
        val rt = host(worker.toBuilder().setState(AgentState.AGENT_STATE_IDLE).build())
        show(rt)
        compose.waitUntil(10_000) { compose.onAllNodesWithTag("use-suggestion").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("use-suggestion").performClick()
        compose.onNodeWithTag("prompt").assertTextContains("run the tests", substring = true)
    }

    @Test fun `the suggestion is dropped with its cross, and stays dropped for that idle`() {
        api = RecordingApi().apply { transcript = { _, _, _ -> page(emptyList()) }; suggestion = "run the tests" }
        NotificationsTest.api = api
        show(host(worker.toBuilder().setState(AgentState.AGENT_STATE_IDLE).build()))
        compose.waitUntil(10_000) { compose.onAllNodesWithTag("use-suggestion").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("dismiss-suggestion").performClick()
        compose.onAllNodesWithTag("use-suggestion").assertCountEquals(0)
        // Typing and clearing the box reads it again: the same words are still dropped.
        compose.onNodeWithTag("prompt").performTextInput("x")
        compose.onNodeWithTag("prompt").performTextClearance()
        compose.waitUntil(10_000) { api.suggestionReads > 1 }
        compose.onAllNodesWithTag("use-suggestion").assertCountEquals(0)
    }

    @Test fun `Tab takes the suggestion into the box`() {
        api = RecordingApi().apply { transcript = { _, _, _ -> page(emptyList()) }; suggestion = "run the tests" }
        NotificationsTest.api = api
        show(host(worker.toBuilder().setState(AgentState.AGENT_STATE_IDLE).build()))
        compose.waitUntil(10_000) { compose.onAllNodesWithTag("use-suggestion").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("prompt").performClick()
        compose.onNodeWithTag("prompt").performKeyInput { pressKey(Key.Tab) }
        compose.onNodeWithTag("prompt").assertTextContains("run the tests", substring = true)
        compose.onAllNodesWithTag("use-suggestion").assertCountEquals(0)
    }

    @Test fun `Esc drops the suggestion and leaves the box empty`() {
        api = RecordingApi().apply { transcript = { _, _, _ -> page(emptyList()) }; suggestion = "run the tests" }
        NotificationsTest.api = api
        show(host(worker.toBuilder().setState(AgentState.AGENT_STATE_IDLE).build()))
        compose.waitUntil(10_000) { compose.onAllNodesWithTag("use-suggestion").fetchSemanticsNodes().isNotEmpty() }
        compose.onNodeWithTag("prompt").performClick()
        compose.onNodeWithTag("prompt").performKeyInput { pressKey(Key.Escape) }
        compose.onAllNodesWithTag("use-suggestion").assertCountEquals(0)
        compose.onAllNodesWithText("run the tests", substring = true).assertCountEquals(0)
    }

    @Test fun `a task can be sent back to planning on a tier of the user's choice`() {
        api = RecordingApi().apply { transcript = { _, _, _ -> page(emptyList()) } }
        NotificationsTest.api = api
        val rt = host(worker)
        show(rt)
        compose.onNodeWithTag("details-open").performClick()
        compose.onNodeWithTag("details-send").performClick()
        compose.onNodeWithTag("plan-first").performClick()
        compose.onNodeWithTag("plan-tier-strong").performClick()
        compose.onNodeWithTag("message-text").performTextInput("redo it")
        compose.onNodeWithTag("message-send").performClick()
        compose.waitUntil(5_000) { api.sent.isNotEmpty() }
        assertEquals("strong", api.lastPlan)
        assertEquals("redo it", api.sent.last().third)
    }
}
