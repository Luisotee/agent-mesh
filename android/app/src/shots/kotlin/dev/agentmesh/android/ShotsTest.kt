package dev.agentmesh.android

import dev.agentmesh.android.net.PROTOCOL_VERSION
import kotlinx.coroutines.flow.flow
import kotlinx.coroutines.awaitCancellation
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
import dev.agentmesh.android.net.toValue
import dev.agentmesh.android.net.ApiException
import dev.agentmesh.android.net.MeshApi
import dev.agentmesh.android.net.Route
import dev.agentmesh.android.store.ConnState
import dev.agentmesh.android.theme.MeshTheme
import dev.agentmesh.android.theme.Themes
import dev.agentmesh.android.ui.AgentMeshTheme
import dev.agentmesh.android.ui.AppNav
import dev.agentmesh.android.ui.LocalContainer
import com.google.protobuf.Timestamp
import dev.agentmesh.gen.agentmesh.v1.*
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

/**
 * The app as pictures, for whoever changes the UI (nobody here has an emulator: `android/CLAUDE.md`). Each test opens the
 * whole app on a screen of a seeded host with made-up projects and writes PNGs to `app/build/shots/` (or `$SHOTS_DIR`):
 * a 411x891dp phone in the built-in look, a shared dark theme and a light one. They are for looking at, not goldens:
 * nothing compares pixels. With `SHOTS=1` this folder is the only test source compiled.
 */
@RunWith(RobolectricTestRunner::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [36], qualifiers = "w411dp-h891dp-xxhdpi")
class ShotsTest {
    @get:Rule val compose = createComposeRule()

    private val out = File(System.getenv("SHOTS_DIR") ?: "build/shots").also { it.mkdirs() }
    private fun theme(file: String): MeshTheme = Themes.resolve(Themes.parse(File("../../shared/themes/$file.json").readText()))
    private val themes = listOf("rail" to Themes.resolve(Themes.Rail), "dracula" to theme("dracula"), "latte" to theme("catppuccin-latte"))
    private val now = System.currentTimeMillis()

    private object Clear : SecretBox {
        override fun seal(plain: String) = plain
        override fun open(sealed: String) = sealed
    }

    /** The JDK's, which Android's class library doesn't have to compile against. */
    private val invokeDefault = InvocationHandler::class.java.getMethod("invokeDefault", Any::class.java, java.lang.reflect.Method::class.java, Array<Any?>::class.java)

    /** What the host answers, by the name of the call; any other call is a host that can't be reached. */
    private val answers = HashMap<String, (Array<Any?>) -> Any?>()

    /** What the event stream says, once. */
    private var frames = emptyList<SubscribeEventsResponse>()

    private fun api(): MeshApi = Proxy.newProxyInstance(MeshApi::class.java.classLoader, arrayOf(MeshApi::class.java), InvocationHandler { proxy, m, args ->
        val a: Array<Any?> = args ?: emptyArray()
        when {
            m.name == "subscribe" -> flow { frames.forEach { emit(it) }; awaitCancellation() }
            answers.containsKey(m.name) -> answers.getValue(m.name)(a)
            m.isDefault -> try { invokeDefault.invoke(null, proxy, m, a) } catch (e: InvocationTargetException) { throw e.targetException }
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
    private fun app(agents: List<Agent>? = null, groups: String = "{}", more: List<Run> = emptyList()): AppContainer {
        val ctx = ApplicationProvider.getApplicationContext<Application>()
        File(ctx.filesDir, "hosts.json").delete()
        answers["readTranscript"] = { talk() }
        answers["listModelChoices"] = { choices() }
        answers["listPrompts"] = { emptyList<QueuedPrompt>() }
        answers["listShells"] = { listOf(Shell.newBuilder().setId("sh1").setRepo("/home/dev/shop-api").build()) }
        val groupsSetting = Setting.newBuilder().setKey("projects.groups").setIsSet(true).setValue(kotlinx.serialization.json.Json.parseToJsonElement(groups).toValue()).build()
        answers["listSettings"] = { listOf(groupsSetting) }
        answers["listProjects"] = { listOf("shop-api", "shop-web").map { Project.newBuilder().setPath("/home/dev/$it").setName(it).build() } }
        answers["setMode"] = { SetModeResponse.newBuilder().setMode("balanced").setSource("host").setPace("normal").setPaceSource("host").build() }
        fun place(kind: PlaceKind, name: String, owner: String = "") = Place.newBuilder().setKind(kind).setName(name).setPath("/home/dev/$name").setShownPath("~/$name").setOwner(owner).setUrl(if (owner.isEmpty()) "" else "https://github.com/$owner/$name")
        answers["listPlaces"] = { a ->
            ListPlacesResponse.newBuilder().apply {
                if (a[1] == true) addPlaces(place(PlaceKind.PLACE_KIND_REMOTE, "shop-mail", "dev-shop")) else { addPlaces(place(PlaceKind.PLACE_KIND_REPO, "shop-tools")); addPlaces(place(PlaceKind.PLACE_KIND_FOLDER, "price-notes")) }
            }.build()
        }
        answers["checkPlace"] = { a ->
            if (a[1] != "") CheckPlaceResponse.newBuilder().setPlace(place(PlaceKind.PLACE_KIND_REMOTE, "shop-mail", "someone-else")).build()
            else CheckPlaceResponse.newBuilder().setPlace(place(PlaceKind.PLACE_KIND_FOLDER, "price-notes")).setFirstCommit(
                FirstCommit.newBuilder().setCount(3).setSize(48_000).setSeen("s").addFiles(FirstCommitFile.newBuilder().setPath("notes.md").setSize(12_000)).addFiles(FirstCommitFile.newBuilder().setPath("2026/prices.csv").setSize(35_000)).addFiles(FirstCommitFile.newBuilder().setPath("readme.md").setSize(1_000)).addLeftOut(FirstCommitFile.newBuilder().setPath(".env").setWhy("secret")),
            ).build()
        }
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
        answers["hello"] = { HelloResponse.newBuilder().setProtocolVersion(PROTOCOL_VERSION).setDaemonId("d1").addAllCapabilities(listOf("clis", "project_start")).addAllClis(listOf("claude", "codex", "agy", "opencode")).build() }
        frames = listOf(
            snapshot(
            listOf(run("r1", "Faster checkout", at = now - 3_000_000), run("r2", "Dark theme", at = now - 9_000_000).toBuilder().setNewsSeq(12).build(), run("r3", "Same-day delivery", at = now - 6_000_000), run("r4", "Move to Postgres 18", at = now - 90_000_000)) + more,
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
            ),
            messageSent(1, ask, now - 240_000),
            userNotice(11, "question", agentId = "w1", title = "Cart asks", body = "Should an empty cart answer 200 or 404?", at = now - 240_000),
            userNotice(12, "report", agentId = "lead2", title = "Dark theme is done", body = "Every page follows the system's theme now", at = now - 7_200_000),
            userNotice(13, "ready", agentId = "lead4", title = "Ready to merge", body = "Postgres 18 passed its checks", at = now - 80_000_000),
        )
        val c = AppContainer(ctx, Clear, newApi = { _, _ -> api() })
        val h = c.hosts.add("studio", listOf(Route.Direct("http://127.0.0.1:1")), "t")
        c.connect(h.id)
        val until = System.currentTimeMillis() + 5_000
        fun runtime() = c.runtimes.value[h.id]
        while (runtime()?.state?.value?.let { it.synced && it.settings.isNotEmpty() } != true && System.currentTimeMillis() < until) Thread.sleep(20)
        started += c.runtimes.value.getValue(h.id)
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

    // The rest of the app, in one theme each; the light one where a page is mostly cards.
    private fun one(name: String, theme: String = "rail", c: AppContainer = app(), scale: Float = 1f, ready: () -> Unit = {}) = shots(name, c, listOf(theme), scale, ready = ready)
    private fun lead() { openText("Faster checkout"); await("chat-assistant") }

    @Test fun limits() = one("limits") { tap("limits") }
    @Test fun leadsBig() = one("leads-font2", scale = 2f)
    @Test fun projectBig() = one("project-font2", scale = 2f) { tap("tab-shop-api") }
    @Test fun chatBig() = one("chat-font2", scale = 2f) { lead() }
    @Test fun where() = one("where") { tap("new-lead"); tap("where-field"); await("where-github") }
    @Test fun whereFolder() = one("where-folder", "latte") { tap("new-lead"); tap("where-field"); await("where-place"); compose.onAllNodes(hasTestTag("where-place"))[1].performClick(); await("first-commit") }
    @Test fun whereClone() = one("where-clone") { tap("new-lead"); tap("where-field"); tap("where-github"); await("where-owner") }
    @Test fun draft() = one("draft") { tap("tab-shop-api"); tap("new-lead") }
    @Test fun details() = one("details") { lead(); tap("details-open") }
    @Test fun worker() = one("worker", "dracula") { lead(); openText("Cart"); await("chat-assistant") }
    @Test fun terminal() = one("terminal") { lead(); tap("terminal-toggle") }
    @Test fun settings() = one("settings", "latte") { tap("open-settings") }
    @Test fun activity() = one("activity") { tap("open-activity") }
    @Test fun search() = one("search") { tap("open-search"); compose.onAllNodes(hasTestTag("search-field"))[0].performTextInput("shop") }
    @Test fun leadsMenu() = one("leads-menu") { tap("leads-more") }
    @Test fun projectOptions() = one("project-options") { tap("tab-shop-api"); tap("project-options") }
    @Test fun model() = one("model") { lead(); tap("model-chip") }
    @Test fun many() = one("many", c = app(List(31) { i ->
        if (i == 0) a("lead", "shop-api-lead", working, "r1", "shop-api", role = root) else a("w$i", "shop-api-part-$i", if (i % 4 == 0) idle else working, "r1", "shop-api", if (i % 5 == 0) "w${i - 1}" else "lead")
    })) { tap("tab-shop-api") }
    private val shop = """{"shop":["/home/dev/shop-api","/home/dev/shop-web"]}"""
    /** An agent in each state, a worker in each step, and more leads than a tile has badges for. */
    private fun busy(): AppContainer {
        val limited = AgentState.AGENT_STATE_LIMITED
        fun at(step: AgentStep, a: Agent) = a.toBuilder().setStep(step).build()
        return app(listOf(
            a("lead", "shop-api-lead", idle, "r1", "shop-api", role = root),
            a("p1", "shop-api-search", working, "r1", "shop-api", "lead").toBuilder().setPhase(AgentPhase.AGENT_PHASE_PLANNING).build(),
            a("p2", "shop-api-stock", working, "r1", "shop-api", "lead"),
            a("w1", "shop-api-cart", AgentState.AGENT_STATE_NEEDS_INPUT, "r1", "shop-api", "lead", needs = 1),
            at(AgentStep.AGENT_STEP_REVIEW, a("p3", "shop-web-checkout", working, "r1", "shop-web", "lead", kind = "codex", model = "gpt-5.6")),
            a("p4", "checkout-review", working, "r1", "shop-web", "p3", role = AgentRole.AGENT_ROLE_REVIEWER, kind = "agy", model = "gemini-3-pro"),
            a("p5", "city-survey", working, "r1", "shop-web", "lead", role = AgentRole.AGENT_ROLE_RESEARCHER, kind = "agy", model = "gemini-3-pro"),
            at(AgentStep.AGENT_STEP_CHECKS, a("p6", "shop-api-prices", working, "r1", "shop-api", "lead")),
            at(AgentStep.AGENT_STEP_DONE, a("p7", "shop-api-refunds", idle, "r1", "shop-api", "lead")),
            at(AgentStep.AGENT_STEP_REVIEW, a("p8", "shop-api-mail", limited, "r1", "shop-api", "lead")),
            a("p9", "shop-api-load-test", AgentState.AGENT_STATE_ERROR, "r1", "shop-api", "lead"),
            a("lead2", "shop-api-theme", working, "r2", "shop-api", role = root), a("lead3", "shop-api-delivery", AgentState.AGENT_STATE_ERROR, "r3", "shop-api", role = root), a("lead4", "shop-api-db", limited, "r4", "shop-api", role = root),
            a("lead5", "shop-web-lead", working, "r5", "shop-web", role = root), a("lead6", "shop-web-lead-2", idle, "r6", "shop-web", role = root),
            a("lead7", "delivery-lead", limited, "r7", "delivery", role = root), a("lead8", "shop-db-lead", AgentState.AGENT_STATE_ERROR, "r8", "shop-db", role = root),
        ), more = listOf("Gift cards", "Night prices", "Depot map", "Backups").mapIndexed { i, t -> run("r${i + 5}", t, at = now - 7_000_000 - i) })
    }
    @Test fun acts() = shots("acts", busy(), listOf("rail", "latte")) { tap("tab-shop-api") }
    @Test fun actsFailed() = one("acts-failed", c = busy()) { tap("tab-delivery"); tap("tab-shop-db") }
    @Test fun actsBig() = one("acts-font2", c = busy(), scale = 2f) { tap("tab-shop-api") }

    /** A message on its way down, up and between two workers, and an icon in its act. */
    @Test fun lights() {
        val c = busy()
        one("lights-0", c = c) { tap("tab-shop-api") }
        val run = c.runtimes.value.values.first()
        compose.mainClock.autoAdvance = false
        fun send(n: Long, from: String, to: String) = run.onFrame(messageSent(100 + n, message("m$n", "r1", from, to, MessageType.MESSAGE_TYPE_INFO, "Hello", System.currentTimeMillis())))
        listOf("lead" to "p3", "p2" to "lead", "p1" to "p3").forEachIndexed { i, (from, to) ->
            send(i.toLong(), from, to)
            repeat(3) { step -> Thread.sleep(60); compose.mainClock.advanceTimeBy(250); shot("lights-${i + 1}$step") }
            compose.mainClock.advanceTimeBy(2_000)
        }
        run.onFrame(ev(200, agentId = "p1", runId = "r1") { setAgentPhaseChanged(AgentPhaseChanged.newBuilder().setTo(AgentPhase.AGENT_PHASE_EXECUTING)) })
        repeat(3) { Thread.sleep(60); compose.mainClock.advanceTimeBy(250); shot("lights-act$it") }
    }

    private fun grouped(groups: String) = app(listOf(
        a("lead", "shop-api-lead", idle, "r1", "shop-api", role = root),
        a("lead2", "shop-lead", working, "r2", "groups/shop", role = root), a("g1", "sell-gift-cards", working, "r2", "shop-api", "lead2"), a("g2", "gift-card-page", idle, "r2", "shop-web", "lead2"),
        a("lead3", "delivery-lead", AgentState.AGENT_STATE_NEEDS_INPUT, "r3", "delivery", role = root, needs = 1),
        a("lead4", "shop-db-lead", idle, "r4", "shop-db", role = root),
    ), groups)
    @Test fun group() = shots("group", grouped(shop), listOf("rail", "latte")) { tap("tab-shop") }
    @Test fun groupRepo() = one("group-repo", c = grouped(shop)) { tap("tab-shop-api") }
    @Test fun groupFolded() = one("group-folded", c = grouped("""{"platform":["/home/dev/shop-api","/home/dev/shop-web","/home/dev/shop-db","/home/dev/mail","/home/dev/search","/home/dev/stats"]}""")) { tap("tab-platform") }
    @Test fun groupMake() = one("group-make") { tap("tab-shop-api"); tap("project-more"); tap("group-with") }
    @Test @Config(sdk = [36], qualifiers = "w900dp-h700dp-land-xhdpi") fun wide() = one("wide") { lead() }
    @Test fun first() {
        val ctx = ApplicationProvider.getApplicationContext<Application>()
        File(ctx.filesDir, "hosts.json").delete()
        one("first", c = AppContainer(ctx, Clear, newApi = { _, _ -> api() }))
    }
}

private fun ts(ms: Long): Timestamp = Timestamp.newBuilder().setSeconds(ms / 1000).setNanos(((ms % 1000) * 1_000_000).toInt()).build()

private fun run(id: String, title: String = id, status: RunStatus = RunStatus.RUN_STATUS_OPEN, at: Long = 1_000): Run =
    Run.newBuilder().setId(id).setTitle(title).setStatus(status).setCreatedAt(ts(at)).build()

private fun agent(
    id: String, runId: String = "r1", role: AgentRole = AgentRole.AGENT_ROLE_WORKER, parent: String = "",
    state: AgentState = AgentState.AGENT_STATE_IDLE, name: String = id, at: Long = 1_000, needsInput: Int = 0, detail: String = "",
): Agent = Agent.newBuilder().setId(id).setRunId(runId).setName(name).setRole(role).setParentId(parent).setState(state)
    .setNeedsInput(needsInput).setStateDetail(detail).setCreatedAt(ts(at)).setKind("claude").setRepo("/home/u/shop-api").build()

private fun message(id: String, runId: String = "r1", from: String, to: String, type: MessageType, body: String = "", at: Long = 1_000): Message =
    Message.newBuilder().setId(id).setRunId(runId).setFrom(Actor.newBuilder().setClass_(ActorClass.ACTOR_CLASS_ROOT).setId(from)).setToId(to)
        .setType(type).setBody(body).setCreatedAt(ts(at)).build()

private const val GEN = "g1"

private fun snapshot(runs: List<Run>, agents: List<Agent>, seq: Long = 0): SubscribeEventsResponse = SubscribeEventsResponse.newBuilder()
    .setSnapshot(Snapshot.newBuilder().addAllRuns(runs).addAllAgents(agents).setCursor(Cursor.newBuilder().setGeneration(GEN).setSeq(seq))).build()

private fun ev(seq: Long, at: Long = 5_000, agentId: String = "", runId: String = "", block: Event.Builder.() -> Unit): SubscribeEventsResponse =
    SubscribeEventsResponse.newBuilder().setEvent(Event.newBuilder().setSeq(seq).setGeneration(GEN).setTime(ts(at)).setAgentId(agentId).setRunId(runId).apply(block)).build()

private fun userNotice(seq: Long, kind: String, agentId: String = "w1", forUser: Boolean = true, tab: String = "chat", title: String = "shop-fix sent a plan", body: String = "Change the typo", tag: String = "", at: Long = 5_000, notify: Boolean = forUser) =
    ev(seq, at, agentId) { setUserNotice(dev.agentmesh.gen.agentmesh.v1.UserNotice.newBuilder().setKind(kind).setTitle(title).setBody(body).setAgentId(agentId).setTab(tab).setForUser(forUser).setTag(tag).setNotify(notify)) }

private fun messageSent(seq: Long, m: Message, at: Long = 5_000) = ev(seq, at, runId = m.runId) { setMessageSent(MessageSent.newBuilder().setMessage(m)) }
