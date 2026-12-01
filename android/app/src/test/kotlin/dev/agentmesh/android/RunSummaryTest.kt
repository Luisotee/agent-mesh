package dev.agentmesh.android

import dev.agentmesh.android.derive.PlanLine
import dev.agentmesh.android.derive.isModeValue
import dev.agentmesh.android.derive.modeSourceText
import dev.agentmesh.android.derive.planLines
import dev.agentmesh.android.derive.projectModeValue
import dev.agentmesh.android.derive.runSummary
import dev.agentmesh.gen.agentmesh.v1.OverviewAgent
import dev.agentmesh.gen.agentmesh.v1.OverviewSince
import dev.agentmesh.gen.agentmesh.v1.PlanCost
import dev.agentmesh.gen.agentmesh.v1.RoleCost
import dev.agentmesh.gen.agentmesh.v1.RunOverview
import dev.agentmesh.gen.agentmesh.v1.Waiting
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class RunSummaryTest {
    private fun working(n: Int) = (0 until n).map { OverviewAgent.newBuilder().setAgentId("w$it").setName("fix-$it").setNow("step $it\nmore").build() }
    private fun overview(headline: String = "", working: Int = 0, needs: Int = 0, stale: Int = 0) =
        RunOverview.newBuilder().setHeadline(headline).setEventsSinceHeadline(stale).addAllWorking(working(working))
            .apply { repeat(needs) { addNeedsYou(Waiting.newBuilder().setForUser(true)) } }.build()

    @Test fun `says the lead's headline, how stale it is and the counts beside it`() {
        val s = runSummary(overview("Parser fixed, tests next", working = 2, needs = 1, stale = 3), null)
        assertEquals("Parser fixed, tests next", s.headline)
        assertEquals("3 events since the headline", s.stale)
        assertEquals("2 working · 1 needs you", s.counts)
    }

    @Test fun `falls back to the counts, then to saying nothing runs`() {
        val s = runSummary(overview(working = 1), null)
        assertEquals("1 working", s.headline); assertEquals("", s.counts); assertEquals("", s.stale)
        assertEquals("Nothing is running.", runSummary(overview(), null).headline)
    }

    @Test fun `lists three working agents with the first line of each, and counts the rest`() {
        val s = runSummary(overview(working = 5), null)
        assertEquals(listOf("step 0", "step 1", "step 2"), s.working.map { it.now })
        assertEquals(2, s.more)
    }

    @Test fun `says what happened since the device looked`() {
        val o = overview().toBuilder().setSince(OverviewSince.newBuilder().setMerged(2).setFailed(1)).build()
        assertTrue(runSummary(o, System.currentTimeMillis()).since.matches(Regex("^Since .*: 2 merged, 1 failed$")))
        assertEquals("", runSummary(o, null).since)
    }

    @Test fun `names where the mode comes from, and reads a project's mode for the select`() {
        assertEquals("Set for this run", modeSourceText("run"))
        assertEquals("Balanced, from the app project's default", modeSourceText("project /w/app", "balanced", "app"))
        assertEquals("Balanced, from the project's default", modeSourceText("project", "balanced")) // no name known: not "the project project's"
        assertEquals("Balanced, from the host default", modeSourceText("host", "balanced"))
        assertEquals("From the host default", modeSourceText("host"))
        assertEquals("budget", projectModeValue("budget")); assertEquals("inherit", projectModeValue(""))
        assertTrue(isModeValue("quality")); assertFalse(isModeValue("inherit"))
    }

    private fun plan(percent: Double, basis: String, tokens: Long = 1000, plan: String = "claude", roles: List<Pair<String, Long>> = listOf("root" to 750L, "worker" to 250L)) =
        PlanCost.newBuilder().setPlan(plan).setLabel(plan).setTokens(tokens).setPercent(percent).setPercentBasis(basis)
            .addAllRoles(roles.map { RoleCost.newBuilder().setRole(it.first).setTokens(it.second).build() }).build()

    @Test fun `shows a measured share as is, an estimated one with ≈ and the tokens when there is no size`() {
        assertEquals("12%", planLines(listOf(plan(12.4, "measured")))[0].amount)
        assertEquals("≈ 4%", planLines(listOf(plan(4.0, "estimated")))[0].amount)
        assertEquals("≈ <1%", planLines(listOf(plan(0.3, "estimated")))[0].amount)
        val tokens = planLines(listOf(plan(0.0, "", tokens = 1_500_000, plan = "opencode-go", roles = listOf("root" to 1_125_000L, "worker" to 375_000L))))[0]
        assertEquals("1.5M tokens", tokens.amount); assertEquals(PlanLine.Basis.Tokens, tokens.basis)
        assertEquals(listOf("Lead" to 0.75f, "Workers" to 0.25f), tokens.roles.map { it.name to it.share })
    }
}
