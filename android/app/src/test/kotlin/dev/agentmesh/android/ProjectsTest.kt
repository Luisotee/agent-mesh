package dev.agentmesh.android

import dev.agentmesh.android.derive.QuotaLine
import dev.agentmesh.android.derive.QuotaTone
import dev.agentmesh.android.derive.countsLine
import dev.agentmesh.android.derive.SidebarHost
import dev.agentmesh.android.derive.buildHosts
import dev.agentmesh.android.derive.buildProjects
import dev.agentmesh.android.derive.helpersLabel
import dev.agentmesh.android.derive.leadRows
import dev.agentmesh.android.derive.projectKey
import dev.agentmesh.android.derive.quotaSections
import dev.agentmesh.android.derive.quotaTip
import dev.agentmesh.android.derive.searchHosts
import dev.agentmesh.android.derive.searchProjects
import dev.agentmesh.android.derive.tone
import dev.agentmesh.android.derive.visibleProjects
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentPullRequests
import dev.agentmesh.gen.agentmesh.v1.AgentRole
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.AgyTierPick
import dev.agentmesh.gen.agentmesh.v1.AgyUsageRow
import dev.agentmesh.gen.agentmesh.v1.ClaudeUsage
import dev.agentmesh.gen.agentmesh.v1.ClaudeUsageWindow
import dev.agentmesh.gen.agentmesh.v1.GetUsageResponse
import dev.agentmesh.gen.agentmesh.v1.PullRequest
import dev.agentmesh.gen.agentmesh.v1.RunStatus
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/** The drawer's projects: the desktop's `sidebar.test.ts` cases, on the same rules. */
class ProjectsTest {
    private fun a(
        id: String, repo: String, run: String = "r1", role: AgentRole = AgentRole.AGENT_ROLE_WORKER, parent: String = "",
        state: AgentState = AgentState.AGENT_STATE_IDLE, at: Long = 1_000, archived: Boolean = false,
    ): Agent = agent(id, runId = run, role = role, parent = parent, state = state, at = at).toBuilder().setRepo(repo).setArchived(archived).build()

    private fun host(id: String = "h1", name: String = "wsl", runs: List<dev.agentmesh.gen.agentmesh.v1.Run>, agents: List<Agent>, waiting: Set<String> = emptySet(), up: Boolean = true) =
        SidebarHost(id, name, up, false, runs.associateBy { it.id }, agents.associateBy { it.id }, waiting)


    private val shop = "/home/u/shop-api"
    private val web = "/home/u/web"

    @Test fun `a run sits under its leads project and the same folder on two hosts is two projects`() {
        val runs = listOf(run("r1"))
        val ag = listOf(a("lead", shop, role = AgentRole.AGENT_ROLE_ROOT), a("w1", shop, parent = "lead"))
        val rows = buildProjects(listOf(host("h1", "wsl", runs, ag), host("h2", "vps", runs, ag)), emptyMap())
        assertEquals(listOf(projectKey("h1", shop), projectKey("h2", shop)).toSet(), rows.map { it.key }.toSet())
        assertEquals(setOf("shop-api"), rows.map { it.name }.toSet())
        assertEquals(listOf("r1"), rows[0].runs.map { it.run.id })
    }

    @Test fun `workers fold under their lead and reviewers and askers become helpers at any depth`() {
        val ag = listOf(
            a("lead", shop, role = AgentRole.AGENT_ROLE_ROOT),
            a("w1", shop, parent = "lead", at = 2_000),
            a("rev1", shop, role = AgentRole.AGENT_ROLE_REVIEWER, parent = "w1", at = 3_000),
            a("rev2", shop, role = AgentRole.AGENT_ROLE_REVIEWER, parent = "w1", at = 4_000),
            a("ask", shop, role = AgentRole.AGENT_ROLE_ASKER, parent = "lead", at = 5_000),
        )
        val row = leadRows(host(runs = listOf(run("r1")), agents = ag)).single()
        assertEquals("lead", row.lead!!.id)
        assertEquals(listOf("w1"), row.workers.map { it.agent.id })
        assertEquals(listOf("rev1", "rev2"), row.workers[0].helpers.map { it.id })
        assertEquals(listOf("ask"), row.helpers.map { it.id })
        assertEquals("2 reviews", helpersLabel(row.workers[0].helpers))
        assertEquals("1 asker", helpersLabel(row.helpers))
        assertEquals("1 review, 2 askers", helpersLabel(listOf(ag[2], ag[4], ag[4])))
        assertEquals("", helpersLabel(emptyList()))
    }

    @Test fun `an archived agent is left out and its children are lifted into its place`() {
        val ag = listOf(
            a("lead", shop, role = AgentRole.AGENT_ROLE_ROOT),
            a("old", shop, parent = "lead", archived = true, at = 2_000),
            a("kid", shop, parent = "old", at = 3_000),
        )
        assertEquals(listOf("kid"), leadRows(host(runs = listOf(run("r1")), agents = ag)).single().workers.map { it.agent.id })
        // A run whose agents are all archived is not shown.
        assertTrue(leadRows(host(runs = listOf(run("r1")), agents = listOf(a("x", shop, archived = true)))).isEmpty())
    }

    @Test fun `a worker in another repo lists the run under that project as also working there`() {
        val ag = listOf(a("lead", shop, role = AgentRole.AGENT_ROLE_ROOT), a("w", web, parent = "lead"))
        val rows = buildProjects(listOf(host(runs = listOf(run("r1")), agents = ag)), emptyMap())
        val p = rows.single { it.repo == web }
        assertTrue(p.runs.isEmpty())
        assertEquals(listOf("r1"), p.also.map { it.run.id })
        assertTrue(leadRows(host(runs = listOf(run("r1")), agents = ag)).single().workers.single().elsewhere)
    }

    @Test fun `closed and finished runs fold under earlier and add no needs`() {
        val ag = listOf(
            a("l1", shop, run = "r1", role = AgentRole.AGENT_ROLE_ROOT, state = AgentState.AGENT_STATE_EXITED),
            a("l2", shop, run = "r2", role = AgentRole.AGENT_ROLE_ROOT, state = AgentState.AGENT_STATE_WORKING),
            a("l3", shop, run = "r3", role = AgentRole.AGENT_ROLE_ROOT, state = AgentState.AGENT_STATE_NEEDS_INPUT),
        )
        val runs = listOf(run("r1"), run("r2"), run("r3", status = RunStatus.RUN_STATUS_CLOSED))
        val p = buildProjects(listOf(host(runs = runs, agents = ag)), emptyMap()).single()
        assertEquals(listOf("r2"), p.runs.map { it.run.id })
        assertEquals(setOf("r1", "r3"), p.earlier.map { it.run.id }.toSet())
        assertEquals(0, p.needs)
    }

    @Test fun `the order is pins in pin order, then the newest run, whatever waits or works`() {
        val ag = listOf(
            a("a", "/p/old", run = "r1", role = AgentRole.AGENT_ROLE_ROOT, at = 1_000),
            a("b", "/p/new", run = "r2", role = AgentRole.AGENT_ROLE_ROOT, at = 9_000),
            a("c", "/p/needs", run = "r3", role = AgentRole.AGENT_ROLE_ROOT, at = 2_000, state = AgentState.AGENT_STATE_NEEDS_INPUT),
        )
        val runs = listOf(run("r1", at = 1_000), run("r2", at = 9_000), run("r3", at = 2_000))
        val h = host(runs = runs, agents = ag, waiting = setOf("c"))
        // What waits on the user glows in place: it no longer moves a project up (the order is the newest run's).
        assertEquals(listOf("new", "needs", "old"), buildProjects(listOf(h), emptyMap()).map { it.name })
        // A pin comes first, in the order it was pinned, and a pinned folder with no run is a row.
        assertEquals(listOf("old", "empty", "new", "needs"), buildProjects(listOf(h), mapOf("h1" to listOf("/p/old", "/p/empty"))).map { it.name })
        assertTrue(buildProjects(listOf(h), mapOf("h1" to listOf("/p/empty"))).first { it.name == "empty" }.empty)
    }

    @Test fun `a hidden project comes back while something in it waits on the user`() {
        val ag = listOf(a("a", shop, role = AgentRole.AGENT_ROLE_ROOT), a("b", web, run = "r2", role = AgentRole.AGENT_ROLE_ROOT, state = AgentState.AGENT_STATE_NEEDS_INPUT))
        val rows = buildProjects(listOf(host(runs = listOf(run("r1"), run("r2")), agents = ag, waiting = setOf("b"))), emptyMap())
        val (shown, hidden) = visibleProjects(rows, setOf(projectKey("h1", shop), projectKey("h1", web)))
        assertEquals(listOf("web"), shown.map { it.name })
        assertEquals(listOf("shop-api"), hidden.map { it.name })
    }

    @Test fun `an agent at a prompt its lead answers is no need of the user's`() {
        val ag = listOf(a("lead", shop, role = AgentRole.AGENT_ROLE_ROOT), a("w", shop, parent = "lead", state = AgentState.AGENT_STATE_NEEDS_INPUT))
        assertEquals(0, leadRows(host(runs = listOf(run("r1")), agents = ag)).single().needs)
    }

    @Test fun `what the host says waits counts for the run`() {
        val ag = listOf(a("lead", shop, role = AgentRole.AGENT_ROLE_ROOT), a("w", shop, parent = "lead"))
        assertEquals(1, leadRows(host(runs = listOf(run("r1")), agents = ag, waiting = setOf("w"))).single().needs)
    }

    @Test fun `search keeps the projects and runs with every word`() {
        val ag = listOf(
            a("lead", shop, role = AgentRole.AGENT_ROLE_ROOT).toBuilder().setModel("opus").build(),
            a("l2", web, run = "r2", role = AgentRole.AGENT_ROLE_ROOT),
        )
        val rows = buildProjects(listOf(host(runs = listOf(run("r1", title = "Fix login"), run("r2", title = "Docs")), agents = ag)), emptyMap())
        assertEquals(2, searchProjects(rows, "").size)
        assertEquals(listOf("web"), searchProjects(rows, "WEB").map { it.name })
        assertEquals(listOf("shop-api"), searchProjects(rows, "login opus").map { it.name })
        assertTrue(searchProjects(rows, "nothing here").isEmpty())
        // A project whose name matches keeps all its runs.
        assertEquals(1, searchProjects(rows, "shop").single().runs.size)
    }

    @Test fun `the quota footer is a section per provider, its short windows and the agy row that matters`() {
        val u = GetUsageResponse.newBuilder().setQuotaStop(90).setMinQuota(10)
            .setClaude(
                ClaudeUsage.newBuilder().addAtReserve("7 d").addAtReserve("Opus")
                    .addWindows(ClaudeUsageWindow.newBuilder().setKey("5h").setLabel("5 h").setUsed(40.0))
                    .addWindows(ClaudeUsageWindow.newBuilder().setKey("7d").setLabel("7 d").setUsed(92.0))
                    .addWindows(ClaudeUsageWindow.newBuilder().setKey("o").setLabel("Opus").setUsed(100.0)),
            )
            .addAgyRows(AgyUsageRow.newBuilder().setGroup("Gemini").setLabel("Pro").setLeft(60))
            .addAgyRows(AgyUsageRow.newBuilder().setGroup("Gemini").setLabel("Flash").setLeft(5))
        val sections = quotaSections(u.build())
        assertEquals(listOf("Claude", "agy"), sections.map { it.name })
        assertEquals(listOf("5h", "7d", "Opus"), sections[0].lines.map { it.label })
        assertEquals(listOf(QuotaTone.Ok, QuotaTone.Over, QuotaTone.Over), sections[0].lines.map { it.tone })
        // Every window of the Gemini pool in use is shown, fullest first.
        assertEquals(listOf("Flash", "Pro"), sections[1].lines.map { it.label })
        assertEquals(95.0, sections[1].lines.first().used, 0.0)
        assertTrue(quotaSections(GetUsageResponse.getDefaultInstance()).isEmpty())
    }

    @Test fun `a tier whose model names the agy row picks it, when the host matched no label`() {
        val u = GetUsageResponse.newBuilder().setQuotaStop(90)
            .addAgyRows(AgyUsageRow.newBuilder().setGroup("Pro").setLeft(80))
            .addAgyRows(AgyUsageRow.newBuilder().setGroup("Flash").setLeft(30))
            .addAgyTiers(AgyTierPick.newBuilder().setTier("mid").setModel("flash"))
            .setSplitReserves(true).setQuotaStopWeekly(70).setReviewsOnlyClaude(100).setReviewsOnlyAgy(100)
            .build()
        assertEquals(listOf("Flash"), quotaSections(u)[0].lines.map { it.label })
    }

    @Test fun `the window labels read 5h and 7d, and a model window keeps its model`() {
        val u = GetUsageResponse.newBuilder().setQuotaStop(90)
            .setClaude(
                ClaudeUsage.newBuilder().addAtReserve("seven-day Opus window")
                    .addWindows(ClaudeUsageWindow.newBuilder().setKey("five_hour").setLabel("five-hour window").setUsed(10.0))
                    .addWindows(ClaudeUsageWindow.newBuilder().setKey("seven_day").setLabel("seven-day window").setUsed(20.0))
                    .addWindows(ClaudeUsageWindow.newBuilder().setKey("seven_day_opus").setLabel("seven-day Opus window").setUsed(100.0)),
            ).build()
        assertEquals(listOf("5h", "7d", "7d Opus"), quotaSections(u)[0].lines.map { it.label })
    }

    @Test fun `an agy row a tier starts on is the one the footer shows, and minor windows wait for the reserve`() {
        val u = GetUsageResponse.newBuilder().setQuotaStop(90)
            .setClaude(
                ClaudeUsage.newBuilder()
                    .addWindows(ClaudeUsageWindow.newBuilder().setKey("five_hour").setLabel("five-hour window").setUsed(40.0).setReserve(80))
                    .addWindows(ClaudeUsageWindow.newBuilder().setKey("seven_day_opus").setLabel("seven-day Opus window").setUsed(20.0)),
            )
            .addAgyRows(AgyUsageRow.newBuilder().setGroup("Gemini").setLabel("Pro").setLeft(80))
            .addAgyRows(AgyUsageRow.newBuilder().setGroup("Gemini").setLabel("Flash").setLeft(30))
            .addAgyTiers(AgyTierPick.newBuilder().setTier("mid").setModel("gemini-3-pro").setGroup("Gemini").setLabel("Pro"))
            .setSplitReserves(true).setQuotaStopWeekly(70).setReviewsOnlyClaude(100).setReviewsOnlyAgy(100)
            .build()
        val sections = quotaSections(u)
        // The Opus window is minor and off its reserve: it is left out of the footer.
        assertEquals(listOf("5h"), sections[0].lines.map { it.label })
        assertEquals(80, sections[0].lines.single().reserve)
        assertEquals(listOf("Flash", "Pro"), sections[1].lines.map { it.label })
        assertEquals(20.0, sections[1].lines.first { it.label == "Pro" }.used, 0.0)
    }

    @Test fun `a minor window comes back for PR reviews or at the reserve`() {
        fun windows(vararg used: Pair<String, Double>) = ClaudeUsage.newBuilder().apply {
            used.forEach { (key, u) ->
                val label = when (key) { "five_hour" -> "five-hour window"; "seven_day_opus" -> "seven-day Opus"; else -> key }
                addWindows(ClaudeUsageWindow.newBuilder().setKey(key).setLabel(label).setUsed(u))
            }
        }
        val reviews = GetUsageResponse.newBuilder().setQuotaStop(90)
            .setClaude(windows("five_hour" to 20.0, "seven_day_opus" to 80.0).addReviewsOnly("seven-day Opus"))
        assertEquals(listOf("5h" to false, "7d Opus" to true), quotaSections(reviews.build())[0].lines.map { it.label to it.reviewsOnly })
        val atReserve = GetUsageResponse.newBuilder().setQuotaStop(90)
            .setClaude(windows("five_hour" to 20.0, "seven_day_opus" to 95.0).addAtReserve("seven-day Opus"))
        assertEquals(listOf("5h" to false, "7d Opus" to true), quotaSections(atReserve.build())[0].lines.map { it.label to it.atReserve })
    }

    @Test fun `the fullest agy row stands in when no tier says which is used, and an unused pool at the reserve shows`() {
        fun base(tiers: Boolean) = GetUsageResponse.newBuilder().setQuotaStop(90).setMinQuota(10)
            .addAgyRows(AgyUsageRow.newBuilder().setGroup("Gemini 4 Neon").setLabel("Neon").setLeft(60))
            .addAgyRows(AgyUsageRow.newBuilder().setGroup("Gemini and Claude models").setLabel("Shared").setLeft(80))
            .apply { if (tiers) addAgyTiers(AgyTierPick.newBuilder().setTier("strong").setModel("Gemini 4 Neon")) }
        // No tier says what the chain starts on: every window of the Gemini pool in use stands for agy.
        assertEquals(listOf("Neon", "Shared"), quotaSections(base(false).build())[0].lines.map { it.label })
        // An unused pool at its reserve shows beside the row a tier starts on.
        val spent = base(true)
            .addAgyRows(AgyUsageRow.newBuilder().setGroup("Gemini and Claude models").setLabel("Shared").setLeft(5).setAtReserve(true))
        assertEquals(listOf("Neon" to false, "Shared" to true), quotaSections(spent.build())[0].lines.map { it.label to it.atReserve })
    }

    @Test fun `no tier name matches the real agy rows, so the fullest one stands`() {
        val u = GetUsageResponse.newBuilder().setQuotaStop(90).setMinQuota(10)
            .addAgyRows(AgyUsageRow.newBuilder().setGroup("Gemini Models").setLabel("Weekly Limit Remaining").setLeft(70).setResets("2026-12-03T07:11:12Z"))
            .addAgyRows(AgyUsageRow.newBuilder().setGroup("Claude and GPT models").setLabel("Five Hour Limit Remaining").setLeft(40))
            .addAgyTiers(AgyTierPick.newBuilder().setTier("light").setModel("flash").setHasLeft(true).setLeft(70))
            .setSplitReserves(true).setReviewsOnlyClaude(100).setReviewsOnlyAgy(100)
            .build()
        // With a Gemini pool the bars are drawn from it; the other pools are minor lines, left out here.
        assertEquals(listOf("Weekly Limit Remaining" to 30.0), quotaSections(u)[0].lines.map { it.label to it.used })
    }

    @Test fun `a quota bar tells a screen reader the reset, the reviews-only line and the reserve`() {
        val now = 1_700_000_000_000L
        val line = QuotaLine("7d Opus", "Claude seven-day Opus", 80.0, false, 90, reviewsOnly = true, resetsAtMs = now + 60 * 60_000)
        assertEquals(
            "Claude seven-day Opus: 80% used, resets in 1 h 0 min, only PR reviews start on it now, the host starts nothing new from 90%",
            quotaTip(line, now) { "never" },
        )
        // A reserve of 100 is no line, and agy's own span reads as it gave it.
        assertEquals("agy Pro: 90% used, resets in 3h, no reserve set", quotaTip(QuotaLine("Pro", "agy Pro", 90.0, false, 100, resetsIn = "3h"), now) { "never" })
    }

    @Test fun `the drawer folds ended agents into one Ended fold, and keeps one that failed or waits`() {
        fun ended(id: String, code: Int) = a(id, shop, parent = "lead", state = AgentState.AGENT_STATE_EXITED).toBuilder().setExitCode(code).build()
        val retired = a("retired", shop, parent = "lead", state = AgentState.AGENT_STATE_RETIRED)
        val ag = listOf(
            a("lead", shop, role = AgentRole.AGENT_ROLE_ROOT),
            ended("done", 0),
            retired,
            ended("failed", 1),
            ended("waiting", 0),
        )
        val h = host(runs = listOf(run("r1")), agents = ag, waiting = setOf("waiting"))
        val folded = leadRows(h, hideEnded = true).single()
        // A retired agent is hidden, not folded (the palette finds it, and Resume brings it back).
        assertEquals(listOf("done"), folded.ended.map { it.id })
        assertEquals(setOf("failed", "waiting"), folded.workers.map { it.agent.id }.toSet())
        // What the drawer draws keeps the fold; the strip (no hideEnded) still sees every agent.
        val project = buildProjects(listOf(h), emptyMap()).single()
        assertEquals(listOf("done"), project.runs.single().ended.map { it.id })
        assertTrue(leadRows(h).single().ended.isEmpty())
        // An ended agent still counts for "needs you" and keeps its run out of Earlier.
        assertEquals(1, folded.needs)
        assertFalse(folded.earlier)
    }

    @Test fun `a lead row counts what works and what merged, for its card`() {
        val runs = listOf(run("r1"))
        val ag = listOf(
            a("lead", shop, role = AgentRole.AGENT_ROLE_ROOT, state = AgentState.AGENT_STATE_WORKING),
            a("w1", shop, parent = "lead", state = AgentState.AGENT_STATE_WORKING),
            a("w2", shop, parent = "lead"),
        )
        val prs = mapOf(
            "w1" to AgentPullRequests.newBuilder().setAgentId("w1")
                .addPullRequests(PullRequest.newBuilder().setAgentId("w1").setUrl("u1").setNumber(1).setState("merged"))
                .addPullRequests(PullRequest.newBuilder().setAgentId("w1").setUrl("u2").setNumber(2).setState("open"))
                .build(),
        )
        val row = leadRows(SidebarHost("h1", "wsl", true, false, runs.associateBy { it.id }, ag.associateBy { it.id }, emptySet(), pullRequests = prs)).single()
        assertEquals(2, row.working)
        assertEquals(1, row.merged)
        assertEquals(0, row.trouble)
        assertEquals("2 working · 1 merged", countsLine(row.working, row.merged, row.trouble, 0))
        assertEquals("1 in trouble · 1 needs you", countsLine(0, 0, 1, 1))
    }

    @Test fun `a typed path is made the way the runs name it`() {
        assertEquals("/home/u/shop", dev.agentmesh.android.ui.normalPath("/home/u//shop/"))
        assertEquals("/home/u/shop", dev.agentmesh.android.ui.normalPath("/home/u/./shop"))
        assertEquals("C:\\work\\app", dev.agentmesh.android.ui.normalPath("C:\\work\\app\\"))
        // Spaces round it go first, or the slash after them would be missed.
        assertEquals("/home/u/shop", dev.agentmesh.android.ui.normalPath("  /home/u/shop/  "))
    }

    private fun setupRun(id: String) = run(id).toBuilder().setSetup(true).build()
    private fun closed(id: String, at: Long = 1_000) = run(id, at = at).toBuilder().setStatus(RunStatus.RUN_STATUS_CLOSED).build()

    @Test fun `live rows keep their place, the newest run is first however busy the others are`() {
        val ag = listOf(
            a("l1", shop, run = "r1", role = AgentRole.AGENT_ROLE_ROOT, at = 99_000, state = AgentState.AGENT_STATE_WORKING),
            a("l2", shop, run = "r2", role = AgentRole.AGENT_ROLE_ROOT, at = 1_000),
        )
        val rows = leadRows(host(runs = listOf(run("r1", at = 1_000), run("r2", at = 5_000)), agents = ag))
        assertEquals(listOf("r2", "r1"), rows.map { it.run.id })
    }

    @Test fun `a retired agent is hidden, unless it waits, and a run left with only retired agents leaves the drawer`() {
        val retired = AgentState.AGENT_STATE_RETIRED
        val ag = listOf(
            a("lead", shop, role = AgentRole.AGENT_ROLE_ROOT), a("old", shop, parent = "lead", state = retired), a("asked", shop, parent = "lead", state = retired),
            a("gone", web, run = "r2", role = AgentRole.AGENT_ROLE_ROOT, state = retired),
        )
        val h = host(runs = listOf(run("r1"), run("r2")), agents = ag, waiting = setOf("asked"))
        val rows = leadRows(h, hideEnded = true)
        assertEquals(listOf("r1"), rows.map { it.run.id })
        assertEquals(emptyList<String>(), rows.single().ended.map { it.id })
        assertEquals(listOf("asked"), rows.single().workers.map { it.agent.id })
        // The strip and the palette (no hideEnded) still see them all.
        assertEquals(listOf("r1", "r2"), leadRows(h).map { it.run.id }.sorted())
    }

    @Test fun `a stopped run stays under Earlier so it can be deleted`() {
        val ag = listOf(a("lead", shop, role = AgentRole.AGENT_ROLE_ROOT, state = AgentState.AGENT_STATE_RETIRED))
        val rows = leadRows(host(runs = listOf(closed("r1")), agents = ag), hideEnded = true)
        assertEquals(listOf("r1"), rows.map { it.run.id })
        assertTrue(rows.single().earlier)
    }

    @Test fun `the setup run is a row of its own, not a project`() {
        val ag = listOf(a("setup", "/state/setup", role = AgentRole.AGENT_ROLE_ROOT), a("lead", shop, run = "r2", role = AgentRole.AGENT_ROLE_ROOT))
        val h = host(runs = listOf(setupRun("r1"), run("r2")), agents = ag)
        assertEquals(listOf("shop-api"), buildProjects(listOf(h), emptyMap()).map { it.name })
        val sec = buildHosts(listOf(h), emptyMap()).single()
        assertEquals("setup", sec.setup?.lead?.id)
        assertEquals(listOf("shop-api"), sec.projects.map { it.name })
    }

    @Test fun `projects are grouped by host, each with its own section even when only one is paired`() {
        val ag = listOf(a("lead", shop, role = AgentRole.AGENT_ROLE_ROOT))
        val sections = buildHosts(listOf(host("h1", "wsl", listOf(run("r1")), ag), host("h2", "vps", emptyList(), emptyList(), up = false)), emptyMap())
        assertEquals(listOf("wsl", "vps"), sections.map { it.hostName })
        assertEquals(listOf(1, 0), sections.map { it.projects.size })
        assertEquals(1, buildHosts(listOf(host(runs = listOf(run("r1")), agents = ag)), emptyMap()).size)
    }

    @Test fun `a super project holds its repos as one tree and they leave the host's own list`() {
        val ag = listOf(
            a("g", "/state/groups/shop", role = AgentRole.AGENT_ROLE_ROOT, run = "r9"),
            a("lead", shop, role = AgentRole.AGENT_ROLE_ROOT),
        )
        val h = host(runs = listOf(run("r1", at = 1_000), run("r9", at = 9_000)), agents = ag).copy(groups = mapOf("shop" to listOf(shop, web), "empty" to emptyList()))
        val sec = buildHosts(listOf(h), emptyMap()).single()
        val g = sec.groups.single()
        assertEquals("shop", g.name)
        // The group's own agents' runs hang off its header, named for it (no project row for the scratch folder); then each member, a quiet one as an empty row.
        assertEquals(listOf("shop-api", "web"), g.projects.map { it.name })
        assertEquals("shop", g.own?.name)
        assertEquals(listOf("r9"), g.own?.runs?.map { it.run.id })
        assertEquals(9_000L, g.newest)
        assertEquals(emptyList<String>(), sec.projects.map { it.name })
    }

    @Test fun `a search keeps a super project's matching members under it, all of them when its name matches, and drops what has none`() {
        val ag = listOf(a("lead", shop, role = AgentRole.AGENT_ROLE_ROOT), a("o", "/home/u/other", role = AgentRole.AGENT_ROLE_ROOT, run = "r3"))
        val h = host(runs = listOf(run("r1", title = "fix the cart"), run("r3")), agents = ag).copy(groups = mapOf("fleet" to listOf(shop, web)))
        val all = buildHosts(listOf(h), emptyMap())
        assertEquals(all, searchHosts(all, "  "))
        val web = searchHosts(all, "web").single()
        assertEquals(listOf("fleet" to listOf("web")), web.groups.map { it.name to it.projects.map { p -> p.name } })
        assertTrue(web.projects.isEmpty())
        assertEquals(listOf("shop-api", "web"), searchHosts(all, "fleet").single().groups.single().projects.map { it.name })
        assertEquals(listOf("other"), searchHosts(all, "other").single().projects.map { it.name })
        assertTrue(searchHosts(all, "zzz").isEmpty())
        assertEquals(null, searchHosts(all, "other").single().setup)
    }

    @Test fun `a search keeps a super project's own runs by their own words, not by its scratch folder's path`() {
        val ag = listOf(a("g", "/state/groups/fleet", role = AgentRole.AGENT_ROLE_ROOT, run = "r9"))
        val h = host(runs = listOf(run("r9", title = "Plan the rollout", at = 9_000)), agents = ag).copy(groups = mapOf("fleet" to listOf(web)))
        val all = buildHosts(listOf(h), emptyMap())
        val found = searchHosts(all, "rollout").single().groups.single()
        assertEquals(listOf("r9"), found.own?.runs?.map { it.run.id })
        assertTrue(found.projects.isEmpty())
        assertTrue(searchHosts(all, "state").isEmpty())
    }

    @Test fun `a repo listed twice, or in two super projects, is one row in the first so no list key repeats`() {
        val h = host(runs = emptyList(), agents = emptyList()).copy(groups = mapOf("a" to listOf(shop, shop, web), "b" to listOf(web, "/home/u/docs")))
        val groups = buildHosts(listOf(h), emptyMap()).single().groups
        val rows = groups.flatMap { g -> g.projects.map { it.key } }
        assertEquals(rows.distinct(), rows)
        assertEquals(listOf("shop-api", "web"), groups.first { it.name == "a" }.projects.map { it.name })
        assertEquals(listOf("docs"), groups.first { it.name == "b" }.projects.map { it.name })
    }

    @Test fun `only a runs lead is a lead, a plain agent is the user's own conversation`() {
        val root = a("r", shop, role = AgentRole.AGENT_ROLE_ROOT)
        assertTrue(dev.agentmesh.android.derive.isLead(root))
        assertFalse(dev.agentmesh.android.derive.isLead(root.toBuilder().setPlain(true).build()))
        assertFalse(dev.agentmesh.android.derive.isLead(a("w", shop)))
    }
}
