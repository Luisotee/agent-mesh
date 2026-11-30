package dev.agentmesh.android

import dev.agentmesh.android.derive.Picks
import dev.agentmesh.android.derive.answersFromResult
import dev.agentmesh.android.derive.answersOf
import dev.agentmesh.android.derive.hasPreviews
import dev.agentmesh.android.derive.isComplete
import dev.agentmesh.android.derive.pickOption
import dev.agentmesh.android.derive.previewOf
import dev.agentmesh.android.derive.promptsFor
import dev.agentmesh.android.derive.writeOther
import dev.agentmesh.gen.agentmesh.v1.PendingPermission
import dev.agentmesh.gen.agentmesh.v1.PromptOption
import dev.agentmesh.gen.agentmesh.v1.PromptQuestion
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/** Answering a held prompt: the desktop's `prompts.test.ts` cases, on the same rules. */
class PromptsTest {
    private fun opt(label: String, preview: String = "") = PromptOption.newBuilder().setLabel(label).setDescription("$label.").setPreview(preview).build()
    private val color = PromptQuestion.newBuilder().setQuestion("Which color do you want?").setHeader("Color").addOptions(opt("Red", "RED")).addOptions(opt("Blue", "BLUE")).build()
    private val toppings = PromptQuestion.newBuilder().setQuestion("Which toppings do you want?").setHeader("Toppings").setMultiSelect(true).addOptions(opt("Cheese")).addOptions(opt("Ham")).build()

    @Test fun `a single choice replaces the option, and writing under Other replaces it too`() {
        var p: Picks = pickOption(emptyMap(), color, "Red")
        p = pickOption(p, color, "Blue")
        assertEquals(listOf("Blue") to "", p[color.question]!!.labels to p[color.question]!!.other)
        p = writeOther(p, color, "Purple")
        assertEquals(listOf<String>() to "Purple", p[color.question]!!.labels to p[color.question]!!.other)
        assertEquals(listOf("Red") to "", pickOption(p, color, "Red")[color.question]!!.let { it.labels to it.other })
        // Clearing the text keeps what was picked.
        assertEquals(listOf("Red") to "  ", writeOther(pickOption(emptyMap(), color, "Red"), color, "  ")[color.question]!!.let { it.labels to it.other })
    }

    @Test fun `a multi-select toggles, and Other joins the options`() {
        var p = pickOption(emptyMap(), toppings, "Cheese")
        p = pickOption(p, toppings, "Ham")
        p = writeOther(p, toppings, "jam")
        assertEquals(listOf("Cheese", "Ham") to "jam", p[toppings.question]!!.let { it.labels to it.other })
        assertEquals(listOf("Ham") to "jam", pickOption(p, toppings, "Cheese")[toppings.question]!!.let { it.labels to it.other })
    }

    @Test fun `it is complete only when every question has an option or text, and the text is sent trimmed`() {
        val qs = listOf(color, toppings)
        assertFalse(isComplete(qs, emptyMap()))
        val one = pickOption(emptyMap(), color, "Red")
        assertFalse(isComplete(qs, one))
        assertFalse(isComplete(qs, writeOther(one, toppings, "  ")))
        val all = writeOther(one, toppings, " jam ")
        assertTrue(isComplete(qs, all))
        val got = answersOf(qs, all)
        assertEquals(listOf("Red"), got[0].labelsList)
        assertEquals("", got[0].other)
        assertEquals(emptyList<String>(), got[1].labelsList)
        assertEquals("jam", got[1].other)
    }

    @Test fun `the preview is the option looked at, else the chosen one, else the first`() {
        assertTrue(hasPreviews(color))
        assertFalse(hasPreviews(toppings))
        assertEquals("RED", previewOf(color, emptyMap()))
        assertEquals("BLUE", previewOf(color, pickOption(emptyMap(), color, "Blue")))
        assertEquals("RED", previewOf(color, pickOption(emptyMap(), color, "Blue"), "Red"))
    }

    @Test fun `the answers Claude recorded are read back, from the terminal or from an app`() {
        val qs = listOf(color, toppings)
        for (lead in listOf("Your questions have been answered: ", "The user answered: ")) {
            val text = lead + "\"Which color do you want?\"=\"Red\", \"Which toppings do you want?\"=\"Cheese, Ham\". You can now continue with these answers in mind."
            assertEquals(mapOf(color.question to "Red", toppings.question to "Cheese, Ham"), answersFromResult(text, qs))
        }
    }

    @Test fun `a quote or a comma in an answer is kept, and a result it cannot read gives nothing`() {
        val qs = listOf(color, toppings)
        val text = "The user answered: \"Which color do you want?\"=\"a \\\"deep\\\", dark one\", \"Which toppings do you want?\"=\"Ham\". Read the answers carefully."
        assertEquals("Ham", answersFromResult(text, qs)[toppings.question])
        assertTrue(answersFromResult(text, qs)[color.question]!!.contains("deep"))
        val quoted = "The user answered: \"Which color do you want?\"=\"Red\", \"Which toppings do you want?\"=\"Use \\\"v2\\\". Then deploy\". You can now continue."
        assertTrue(answersFromResult(quoted, qs)[toppings.question]!!.contains("Then deploy"))
        assertTrue(answersFromResult("The user dismissed the question.", qs).isEmpty())
    }

    @Test fun `the prompts of an agent are the ones only the user answers`() {
        val a = PendingPermission.newBuilder().setId("p1").setAgentId("a").setForUser(true).build()
        val b = PendingPermission.newBuilder().setId("p2").setAgentId("a").setForUser(false).setParentId("lead").build()
        val c = PendingPermission.newBuilder().setId("p3").setAgentId("b").setForUser(true).build()
        assertEquals(listOf("p1"), promptsFor(listOf(a, b, c), "a").map { it.id })
    }
}
