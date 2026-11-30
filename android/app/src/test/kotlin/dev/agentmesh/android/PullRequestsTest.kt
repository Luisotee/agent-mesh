package dev.agentmesh.android

import dev.agentmesh.android.ui.checkGlyph
import dev.agentmesh.android.ui.checkWords
import dev.agentmesh.android.ui.prNotes
import org.junit.Assert.assertEquals
import org.junit.Test

/** A pull request's check icon and the words beside it (the desktop's icons): ✓ ✗ ◐, and the notes that are not state or checks. */
class PullRequestsTest {
    @Test fun `a check is one icon and its words`() {
        assertEquals("✓", checkGlyph(pr("w1", "u", checks = "pass")))
        assertEquals("✗", checkGlyph(pr("w1", "u", checks = "failing")))
        assertEquals("◐", checkGlyph(pr("w1", "u", checks = "pending")))
        assertEquals("", checkGlyph(pr("w1", "u", checks = "")))
        assertEquals("checks passing", checkWords(pr("w1", "u", checks = "pass")))
        assertEquals("checks failing", checkWords(pr("w1", "u", checks = "failing")))
        assertEquals("checks running", checkWords(pr("w1", "u", checks = "pending")))
        assertEquals("", checkWords(pr("w1", "u", checks = "")))
    }

    @Test fun `the notes are a draft, an old read and a held merge`() {
        assertEquals("", prNotes(pr("w1", "u")))
        assertEquals("draft · not read lately · merge held", prNotes(pr("w1", "u", draft = true, held = true).toBuilder().setStale(true).build()))
        // A draft that is merged or closed is not a draft any more.
        assertEquals("", prNotes(pr("w1", "u", state = "merged", draft = true)))
    }
}
