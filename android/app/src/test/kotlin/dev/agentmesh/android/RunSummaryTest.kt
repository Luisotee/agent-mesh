package dev.agentmesh.android

import dev.agentmesh.android.derive.PlanLine
import dev.agentmesh.android.derive.isModeValue
import dev.agentmesh.android.derive.modeSourceText
import dev.agentmesh.android.derive.planLines
import dev.agentmesh.android.derive.projectModeValue
import dev.agentmesh.android.derive.sinceText
import dev.agentmesh.gen.agentmesh.v1.OverviewSince
import dev.agentmesh.gen.agentmesh.v1.PlanCost
import dev.agentmesh.gen.agentmesh.v1.RoleCost
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class RunSummaryTest {
    @Test fun `says what happened since the device looked`() {
        val since = OverviewSince.newBuilder().setMerged(2).setFailed(1).build()
        assertTrue(sinceText(since, System.currentTimeMillis()).matches(Regex("^Since .*: 2 merged, 1 failed$")))
        assertEquals("", sinceText(since, null))
        assertEquals("", sinceText(OverviewSince.getDefaultInstance(), System.currentTimeMillis()))
    }

    @Test fun `names where the mode comes from, and reads a project's mode for the select`() {
        assertEquals("Set for this run", modeSourceText("run"))
        assertEquals("Standard, from the app project's default", modeSourceText("project /w/app", "standard", "app"))
        assertEquals("Budget, from the project's default", modeSourceText("project", "budget")) // no name known: not "the project project's"
        assertEquals("Standard, from the host default", modeSourceText("host", "standard"))
        assertEquals("From the host default", modeSourceText("host"))
        assertEquals("budget", projectModeValue("budget")); assertEquals("inherit", projectModeValue(""))
        assertTrue(isModeValue("budget")); assertFalse(isModeValue("quality")); assertFalse(isModeValue("balanced")); assertFalse(isModeValue("inherit"))
    }

    private fun plan(percent: Double, basis: String, tokens: Long = 1000, plan: String = "claude", roles: List<Pair<String, Long>> = listOf("root" to 750L, "worker" to 250L), tokensBasis: String = "measured", percentNote: String = "", tokensNote: String = "") =
        PlanCost.newBuilder().setPlan(plan).setLabel(plan).setTokens(tokens).setPercent(percent).setPercentBasis(basis).setTokensBasis(tokensBasis).setPercentNote(percentNote).setTokensNote(tokensNote)
            .addAllRoles(roles.map { RoleCost.newBuilder().setRole(it.first).setTokens(it.second).build() }).build()

    @Test fun `shows a measured share as is and an estimated one with ≈`() {
        assertEquals("12%", planLines(listOf(plan(12.4, "measured")))[0].percentText)
        assertEquals("≈ 4%", planLines(listOf(plan(4.0, "estimated")))[0].percentText)
        assertEquals("≈ <1%", planLines(listOf(plan(0.3, "estimated")))[0].percentText)
    }

    @Test fun `shows the tokens on every line, with ≈ when the CLI records no exact count`() {
        assertEquals("1.5M tokens", planLines(listOf(plan(12.0, "measured", tokens = 1_500_000)))[0].tokensText)
        assertEquals("≈ 340k tokens", planLines(listOf(plan(4.0, "estimated", tokens = 340_000, plan = "agy", tokensBasis = "estimated")))[0].tokensText)
    }

    @Test fun `says n a with the reason when the plan has no window, and gives each role's share of the tokens`() {
        val free = planLines(listOf(plan(0.0, "", tokens = 1_500_000, plan = "opencode-free", percentNote = "No meter.", roles = listOf("root" to 1_125_000L, "worker" to 375_000L))))[0]
        assertEquals("n/a", free.percentText); assertEquals(PlanLine.Basis.None, free.basis); assertEquals(listOf("No meter."), free.notes)
        assertEquals(listOf("Lead" to 0.75f, "Workers" to 0.25f), free.roles.map { it.name to it.share })
    }

    @Test fun `a phone shows the notes of an estimate and of a missing share, and none of a measured one`() {
        assertEquals(emptyList<String>(), planLines(listOf(plan(12.0, "measured", percentNote = "Measured.", tokensNote = "Exact.")))[0].notes)
        assertEquals(listOf("Estimated.", "agy records no split."), planLines(listOf(plan(4.0, "estimated", plan = "agy", tokensBasis = "estimated", percentNote = "Estimated.", tokensNote = "agy records no split.")))[0].notes)
    }
}
