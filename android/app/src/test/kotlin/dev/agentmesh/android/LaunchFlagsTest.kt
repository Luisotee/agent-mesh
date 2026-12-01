package dev.agentmesh.android

import dev.agentmesh.android.derive.DraftRole
import dev.agentmesh.android.derive.DraftSpec
import dev.agentmesh.android.derive.draftSlug
import dev.agentmesh.android.derive.joinArgs
import dev.agentmesh.android.derive.label
import dev.agentmesh.android.derive.projectLaunch
import dev.agentmesh.android.derive.splitArgs
import dev.agentmesh.android.derive.titleOf
import dev.agentmesh.android.derive.withProjectLaunch
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

/** The launch options' text rules and the draft's titles: the desktop's `launch-flags.ts` and `drafts.ts` cases. */
class LaunchFlagsTest {
    @Test fun `arguments split like a shell does for quotes, and an unclosed quote is refused`() {
        assertEquals(listOf("--add-dir", "/a b", "--x"), splitArgs("--add-dir \"/a b\"   --x"))
        assertEquals(listOf("a'b"), splitArgs("\"a'b\""))
        assertEquals(listOf("", "x"), splitArgs("\"\" x"))
        assertEquals(emptyList<String>(), splitArgs("   "))
        assertNull(splitArgs("--a \"open"))
    }

    @Test fun `joined arguments split back to what they were`() {
        val args = listOf("--add-dir", "/a b", "say \"hi\"", "", "plain")
        assertEquals(args, splitArgs(joinArgs(args)))
    }

    @Test fun `a project's arguments are kept per CLI, and none is stored as an empty list`() {
        val v = withProjectLaunch(null, "/p/a", "claude", listOf("--chrome"))
        assertEquals(listOf("--chrome"), projectLaunch(v, "/p/a", "claude"))
        assertNull(projectLaunch(v, "/p/a", "agy"))
        assertNull(projectLaunch(v, "/p/b", "claude"))
        val both = withProjectLaunch(v, "/p/a", "agy", emptyList())
        assertEquals(emptyList<String>(), projectLaunch(both, "/p/a", "agy"))
        assertEquals(listOf("--chrome"), projectLaunch(both, "/p/a", "claude"))
        assertEquals(both, Json.parseToJsonElement(both.toString()) as JsonObject)
    }

    @Test fun `a title is the first line cut at 80, and a worker's name is its slug or worker`() {
        assertEquals("fix the login", titleOf("\n  fix the login  \nit loops"))
        assertEquals(80, titleOf("x".repeat(200)).length)
        assertEquals("…", titleOf("x".repeat(200)).last().toString())
        assertEquals("fix-the-login-loop", draftSlug("Fix the login loop"))
        assertEquals("worker", draftSlug("???"))
        assertEquals(true, draftSlug("a very long first message that goes on and on").length <= 24)
    }

    @Test fun `a draft is named for what it starts`() {
        assertEquals("New lead", DraftSpec("h", DraftRole.Lead).label())
        assertEquals("New lead on shop", DraftSpec("h", DraftRole.Lead, group = "shop").label())
        assertEquals("New OpenCode agent", DraftSpec("h", DraftRole.Agent, kind = "opencode").label())
        assertEquals("Add an agent", DraftSpec("h", DraftRole.Worker, runId = "r1").label())
    }
}
