package dev.agentmesh.android

import dev.agentmesh.android.derive.QuotaTone
import dev.agentmesh.android.derive.contextMeter
import dev.agentmesh.android.derive.contextTone
import dev.agentmesh.android.derive.markPct
import dev.agentmesh.android.derive.sizeText
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

/** The composer's context meter: the desktop's `agent-work.ts` rules. */
class AgentWorkTest {
    @Test fun `a size reads 84k or 1_2M`() {
        assertEquals("0", sizeText(0))
        assertEquals("999", sizeText(999))
        assertEquals("1k", sizeText(1000))
        assertEquals("84k", sizeText(84_000))
        assertEquals("1M", sizeText(1_000_000))
        assertEquals("1.2M", sizeText(1_200_000))
    }

    @Test fun `the context is said against the window, or nothing while it is unknown`() {
        assertNull(contextMeter(0, 200_000))
        assertNull(contextMeter(1000, 0))
        assertEquals(64, contextMeter(128_000, 200_000)!!.pct)
        assertEquals("128k of 200k tokens (64%)", contextMeter(128_000, 200_000)!!.text)
        assertEquals(100, contextMeter(300_000, 200_000)!!.pct)
    }

    @Test fun `a mark past the window has no place, and the tone follows the first mark and 90 percent`() {
        assertNull(markPct(200_000, 200_000))
        assertNull(markPct(0, 200_000))
        assertEquals(75.0, markPct(150_000, 200_000)!!, 0.0)
        assertEquals(QuotaTone.Ok, contextTone(100_000, 200_000, listOf(150_000L)))
        assertEquals(QuotaTone.Warn, contextTone(150_000, 200_000, listOf(150_000L)))
        assertEquals(QuotaTone.Over, contextTone(185_000, 200_000, emptyList()))
        // With no mark, amber from 70% as before.
        assertEquals(QuotaTone.Warn, contextTone(140_000, 200_000, emptyList()))
    }
}
