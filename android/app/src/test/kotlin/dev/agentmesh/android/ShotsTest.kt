package dev.agentmesh.android

import android.app.Application
import android.graphics.Bitmap
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextInput
import androidx.test.core.app.ApplicationProvider
import dev.agentmesh.android.derive.DraftRole
import dev.agentmesh.android.derive.DraftSpec
import dev.agentmesh.android.hosts.SecretBox
import dev.agentmesh.android.net.ApiException
import dev.agentmesh.android.net.MeshApi
import dev.agentmesh.android.net.Route
import dev.agentmesh.android.store.ConnState
import dev.agentmesh.android.theme.MeshTheme
import dev.agentmesh.android.theme.Themes
import dev.agentmesh.android.ui.AgentMeshTheme
import dev.agentmesh.android.ui.AppNav
import dev.agentmesh.android.ui.LocalContainer
import dev.agentmesh.gen.agentmesh.v1.*
import kotlinx.coroutines.flow.emptyFlow
import kotlinx.coroutines.runBlocking
import org.junit.After
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import java.io.File
import java.lang.reflect.InvocationHandler
import java.lang.reflect.InvocationTargetException
import java.lang.reflect.Proxy
import kotlin.coroutines.intrinsics.COROUTINE_SUSPENDED

/**
 * The app as pictures, for whoever changes the UI (nobody here has an emulator: `android/CLAUDE.md`). Each test opens the
 * whole app on a screen of a seeded host with made-up projects and writes PNGs to `app/build/shots/` (or `$SHOTS_DIR`):
 * a 411x891dp phone in the built-in look, a shared dark theme and a light one. They are for looking at, not goldens:
 * nothing compares pixels. With `SHOTS=1` this file is the only test source compiled.
 */
@RunWith(RobolectricTestRunner::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [36], qualifiers = "w411dp-h891dp-xxhdpi")
class ShotsTest {
    @get:Rule val compose = createComposeRule()

    private val out = File(System.getenv("SHOTS_DIR") ?: "build/shots").also { it.mkdirs() }
    private fun theme(file: String): MeshTheme = Themes.resolve(Themes.parse(File("../../shared/themes/$file.json").readText()))
    private val themes = listOf("rail" to Themes.Rail, "dracula" to theme("dracula"), "latte" to theme("catppuccin-latte"))
    private val now = System.currentTimeMillis()

    private object Clear : SecretBox {
        override fun seal(plain: String) = plain
        override fun open(sealed: String) = sealed
    }

    /** What the host answers, by the name of the call; any other call is a host that can't be reached. */
    private val answers = HashMap<String, (Array<Any?>) -> Any?>()

    private fun api(): MeshApi = Proxy.newProxyInstance(MeshApi::class.java.classLoader, arrayOf(MeshApi::class.java), InvocationHandler { proxy, m, args ->
        val a: Array<Any?> = args ?: emptyArray()
        when {
            m.name == "subscribe" -> emptyFlow<SubscribeEventsResponse>()
            m.name == "hello" -> COROUTINE_SUSPENDED
            answers.containsKey(m.name) -> answers.getValue(m.name)(a)
            m.isDefault -> try { InvocationHandler.invokeDefault(proxy, m, *a) } catch (e: InvocationTargetException) { throw e.targetException }
            m.returnType == Void.TYPE -> null
            else -> throw ApiException(com.connectrpc.Code.UNAVAILABLE, "not answered in a picture")
        }
    }) as MeshApi

    private val started = mutableListOf<HostRuntime>()
    @After fun stopRuntimes() { started.forEach { it.stop() } }

    private fun a(
        id: String, name: String, state: AgentState, run: String, repo: String, parent: String = "", role: AgentRole = AgentRole.AGENT_ROLE_WORKER,
        kind: String = "claude", model: String = "claude-opus-5-6", detail: String = "", needs: Int = 0, effort: String = "high", ago: Long = 40, about: String = "",
    ): Agent = agent(id, runId = run, role = role, parent = parent, state = state, name = name, at = now - ago * 60_000, needsInput = needs, detail = detail).toBuilder()
        .setRepo("/home/dev/$repo").setKind(kind).setModel(model).setEffort(effort).setAbout(about).setTerminalId("t-$id").build()

    private val working = AgentState.AGENT_STATE_WORKING
    private val idle = AgentState.AGENT_STATE_IDLE
    private val root = AgentRole.AGENT_ROLE_ROOT

    private fun said(id: String, kind: TranscriptKind, text: String, agoMin: Long, tool: String = "", input: String = ""): TranscriptEntry =
        TranscriptEntry.newBuilder().setId(id).setKind(kind).setText(text).setTool(tool).setToolInput(input).setToolUseId(id).setTime(ts(now - agoMin * 60_000)).build()

    private fun talk() = ReadTranscriptResponse.newBuilder().setSupported(true).setSessionId("s1").addAllEntries(listOf(
        said("1", TranscriptKind.TRANSCRIPT_KIND_USER, "Checkout is slow with a full cart. Find out why, fix it and ship it.", 26),
        said("2", TranscriptKind.TRANSCRIPT_KIND_ASSISTANT, "The cart loads every price on its own: **41 queries** for 40 items. I'll load them in one, and the web side can drop its spinner.\n\n```sql\nSELECT id, price FROM prices WHERE id = ANY($1)\n```", 25),
        said("3", TranscriptKind.TRANSCRIPT_KIND_TOOL_CALL, "", 24, "Bash", "go test ./cart/..."),
        said("4", TranscriptKind.TRANSCRIPT_KIND_TOOL_CALL, "", 23, "Edit", "cart/load.go"),
        said("5", TranscriptKind.TRANSCRIPT_KIND_ASSISTANT, "Checkout answers in 90 ms now, it was 1.4 s. The web part is with its agent.", 12),
        said("6", TranscriptKind.TRANSCRIPT_KIND_USER, "Good. Keep the old endpoint for a week.", 8),
        said("7", TranscriptKind.TRANSCRIPT_KIND_ASSISTANT, "It stays until the 31st, with a warning in its answers.", 7),
    )).setStartOffset(0).setEndOffset(100).setAtStart(true).build()

    private fun choices() = ListModelChoicesResponse.newBuilder().apply {
        fun m(id: String, pool: String, vararg e: String) = ModelChoice.newBuilder().setId(id).setPool(pool).addAllEfforts(e.toList()).setListed(true).build()
        addClis(CliModels.newBuilder().setKind("claude").addModels(m("claude-opus-5-6", "Claude", "low", "medium", "high", "xhigh")).addModels(m("claude-sonnet-5-6", "Claude", "low", "medium", "high")))
        addClis(CliModels.newBuilder().setKind("codex").addModels(m("gpt-5.6", "ChatGPT", "low", "medium", "high")))
        addClis(CliModels.newBuilder().setKind("agy").addModels(m("gemini-3-pro", "Google AI Pro")))
        addClis(CliModels.newBuilder().setKind("opencode").setUnavailable("Not signed in"))
    }.build()

    /** Two shop projects and two smaller ones: a question, a held tool, work under way, work done. */
    private fun app(agents: List<Agent>? = null): AppContainer {
        val ctx = ApplicationProvider.getApplicationContext<Application>()
        File(ctx.filesDir, "hosts.json").delete()
        answers["readTranscript"] = { talk() }
        answers["listModelChoices"] = { choices() }
        answers["listPrompts"] = { emptyList<QueuedPrompt>() }
        answers["listShells"] = { listOf(Shell.newBuilder().setId("sh1").setRepo("/home/dev/shop-api").build()) }
        answers["listSettings"] = { emptyList<Setting>() }
        answers["listProjects"] = { listOf("shop-api", "shop-web").map { Project.newBuilder().setPath("/home/dev/$it").setName(it).build() } }
        answers["setMode"] = { SetModeResponse.newBuilder().setMode("balanced").setSource("host").setPace("normal").setPaceSource("host").build() }
        answers["getPromptSuggestion"] = { "" }
        answers["listAgentCommands"] = { ListAgentCommandsResponse.newBuilder().setSupported(true).build() }
        answers["getAgentProgress"] = { GetAgentProgressResponse.newBuilder().setSupported(true).setContextTokens(84_000).setContextWindow(200_000).build() }
        answers["getUsage"] = {
            GetUsageResponse.newBuilder().setSplitReserves(true).setQuotaStop(90).setQuotaStopWeekly(95).setClaude(
                ClaudeUsage.newBuilder()
                    .addWindows(ClaudeUsageWindow.newBuilder().setKey("five_hour").setLabel("five-hour window").setUsed(38.0).setElapsed(50.0).setReserve(90).setResetsAt(ts(now + 9_000_000)))
                    .addWindows(ClaudeUsageWindow.newBuilder().setKey("seven_day").setLabel("weekly window").setUsed(71.0).setElapsed(60.0).setReserve(95).setResetsAt(ts(now + 200_000_000))),
            ).build()
        }
        val ask = message("q1", "r1", "w1", "lead", MessageType.MESSAGE_TYPE_QUESTION, "Should an empty cart answer 200 with no items, or 404?", now - 240_000)
        answers["listWaiting"] = {
            listOf(
                Waiting.newBuilder().setKind(WaitingKind.WAITING_KIND_QUESTION).setRunId("r1").setAgentId("w1").setMessage(ask).setForUser(true).build(),
                Waiting.newBuilder().setKind(WaitingKind.WAITING_KIND_INPUT).setRunId("r3").setAgentId("lead3").setDetail("Which cities first?").setForUser(true).build(),
            )
        }
        val held = PendingPermission.newBuilder().setId("p1").setRunId("r3").setAgentId("lead3").setAgentName("lead3").setTool("AskUserQuestion").setKind(PermissionKind.PERMISSION_KIND_QUESTION).setForUser(true)
            .addQuestions(PromptQuestion.newBuilder().setQuestion("Which cities get same-day delivery first?").setHeader("Cities")
                .addOptions(PromptOption.newBuilder().setLabel("The three with a depot")).addOptions(PromptOption.newBuilder().setLabel("All of them"))).build()
        answers["listPermissions"] = { listOf(held) }
        val c = AppContainer(ctx, Clear, newApi = { _, _ -> api() })
        val h = c.hosts.add("studio", listOf(Route.Direct("http://127.0.0.1:1")), "t")
        val until = System.currentTimeMillis() + 5_000
        while (c.runtimes.value[h.id] == null && System.currentTimeMillis() < until) Thread.sleep(20)
        val rt = c.runtimes.value.getValue(h.id)
        started += rt
        rt.onState(ConnState.Ready(HelloResponse.newBuilder().addAllClis(listOf("claude", "codex", "agy", "opencode")).build()))
        rt.onFrame(snapshot(
            listOf(run("r1", "Faster checkout", at = now - 3_000_000), run("r2", "Dark theme", at = now - 9_000_000), run("r3", "Same-day delivery", at = now - 6_000_000), run("r4", "Move to Postgres 18", at = now - 90_000_000)),
            agents ?: listOf(
                a("lead", "shop-api-lead", working, "r1", "shop-api", role = root, detail = "Bash"),
                a("w1", "shop-api-cart", AgentState.AGENT_STATE_NEEDS_INPUT, "r1", "shop-api", "lead", needs = 1),
                a("w2", "shop-web-checkout", working, "r1", "shop-web", "lead", kind = "codex", model = "gpt-5.6", detail = "Edit"),
                a("rv", "checkout-review", working, "r1", "shop-web", "w2", role = AgentRole.AGENT_ROLE_REVIEWER, kind = "agy", model = "gemini-3-pro"),
                a("w4", "shop-api-prices", AgentState.AGENT_STATE_RETIRED, "r1", "shop-api", "lead"),
                a("w5", "shop-api-load-test", AgentState.AGENT_STATE_RETIRED, "r1", "shop-api", "lead"),
                a("lead2", "shop-web-lead", idle, "r2", "shop-web", role = root, model = "claude-sonnet-5-6", ago = 200),
                a("lead3", "delivery-lead", AgentState.AGENT_STATE_NEEDS_INPUT, "r3", "delivery", role = root, needs = 1, kind = "codex", model = "gpt-5.6"),
                a("lead4", "shop-db-lead", idle, "r4", "shop-db", role = root, ago = 1500),
            ),
        ))
        rt.onFrame(messageSent(1, ask, now - 240_000))
        rt.onFrame(userNotice(11, "question", agentId = "w1", title = "Cart asks", body = "Should an empty cart answer 200 or 404?", at = now - 240_000))
        rt.onFrame(userNotice(12, "report", agentId = "lead2", title = "Dark theme is done", body = "Every page follows the system's theme now", at = now - 7_200_000))
        rt.onFrame(userNotice(13, "ready", agentId = "lead4", title = "Ready to merge", body = "Postgres 18 passed its checks", at = now - 80_000_000))
        return c
    }

    private fun shot(name: String) {
        // Markdown is parsed, then its code highlighted, each off the main thread: let both finish before the picture.
        repeat(2) { Thread.sleep(350); compose.waitForIdle() }
        val bmp = compose.onRoot().captureToImage().asAndroidBitmap()
        File(out, "$name.png").outputStream().use { bmp.compress(Bitmap.CompressFormat.PNG, 100, it) }
    }

    /** The app on [open]'s screen, in each theme: one composition, the theme swapped. */
    private fun shots(name: String, c: AppContainer = app(), only: List<String> = themes.map { it.first }, scale: Float = 1f, content: @Composable () -> Unit = { AppNav() }, ready: () -> Unit = {}) {
        val use = themes.filter { it.first in only }
        var t by mutableStateOf(use.first().second)
        compose.setContent {
            val d = androidx.compose.ui.platform.LocalDensity.current
            CompositionLocalProvider(LocalContainer provides c, androidx.compose.ui.platform.LocalDensity provides androidx.compose.ui.unit.Density(d.density, scale)) { AgentMeshTheme(t) { content() } }
        }
        compose.waitForIdle()
        ready()
        use.forEach { (n, theme) -> t = theme; shot("$name-$n") }
    }

    private fun await(tag: String) = compose.waitUntil(5_000) { compose.onAllNodes(hasTestTag(tag)).fetchSemanticsNodes().isNotEmpty() }
    private fun tap(tag: String) { await(tag); compose.onAllNodes(hasTestTag(tag))[0].performClick(); compose.waitForIdle() }

    private fun openText(text: String) { compose.onAllNodes(androidx.compose.ui.test.hasText(text))[0].performClick(); compose.waitForIdle() }

    @Test fun leads() = shots("leads")
    @Test fun project() = shots("project") { tap("tab-shop-api") }
    @Test fun chat() = shots("chat") { openText("Faster checkout"); await("chat-assistant") }
}
