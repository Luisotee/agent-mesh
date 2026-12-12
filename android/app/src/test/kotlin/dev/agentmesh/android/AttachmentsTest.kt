package dev.agentmesh.android

import dev.agentmesh.android.chat.attachName
import dev.agentmesh.android.chat.attachProblem
import dev.agentmesh.android.chat.attachRef
import dev.agentmesh.android.chat.isImagePath
import dev.agentmesh.android.chat.splitRefs
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/** Files in a prompt: the desktop's `attachments.ts` cases, without the thumbnails. */
class AttachmentsTest {
    @Test fun `an image keeps an extension by its type and any other file keeps its name`() {
        assertEquals("shot.png", attachName("shot", "image/png"))
        assertEquals("Screenshot 1.jpg", attachName("Screenshot 1.JPG", "image/jpeg"))
        assertEquals("image.gif", attachName(".hidden", "image/gif"))
        assertEquals("image.webp", attachName("", "image/webp"))
        assertEquals("notes.txt", attachName("notes.txt", "text/plain"))
        assertEquals("file", attachName("", ""))
    }

    @Test fun `a file is at most 10 MB and not empty`() {
        assertEquals("A file is at most 10 MB.", attachProblem(10L * 1024 * 1024 + 1))
        assertEquals("That file is empty.", attachProblem(0))
        assertEquals("", attachProblem(10L * 1024 * 1024))
        assertEquals("", attachProblem(12))
    }

    @Test fun `a path is an image by its own extension, and names the right line`() {
        assertTrue(isImagePath("/a/Shot.PNG"))
        assertTrue(isImagePath("/a/b.jpeg"))
        assertFalse(isImagePath("/a/b.txt"))
        assertEquals("[image: /a/b.png]", attachRef("/a/b.png"))
        assertEquals("[file: /a/notes.txt]", attachRef("/a/notes.txt"))
    }

    @Test fun `a prompt's attachment lines come out apart from its words`() {
        val (paths, text) = splitRefs("[file: /a/notes.txt]\n[image: /a/b.png]\nfix the typo\n\nplease")
        assertEquals(listOf("/a/notes.txt", "/a/b.png"), paths)
        assertEquals("fix the typo\n\nplease", text)
        val (none, body) = splitRefs("just words\nwith a line")
        assertEquals(emptyList<String>(), none)
        assertEquals("just words\nwith a line", body)
    }

    @Test fun `only Claude, agy and OpenCode take an attachment today`() {
        assertEquals("", dev.agentmesh.android.chat.attachmentsUnsupported("claude"))
        assertEquals("", dev.agentmesh.android.chat.attachmentsUnsupported("agy"))
        assertEquals("", dev.agentmesh.android.chat.attachmentsUnsupported("opencode"))
        assertTrue(dev.agentmesh.android.chat.attachmentsUnsupported("copilot").contains("isn't checked"))
    }

    @Test fun `a chip's name is the last part of a path of either kind, and a taken-back prompt stages them again`() {
        assertEquals("notes.txt", dev.agentmesh.android.chat.attachBase("/a/b/notes.txt"))
        assertEquals("one.png", dev.agentmesh.android.chat.attachBase("C:\\shots\\one.png"))
        assertEquals("plain", dev.agentmesh.android.chat.attachBase("plain"))
        val back = dev.agentmesh.android.chat.attachedOf(listOf("/a/notes.txt", "C:\\shots\\one.png"))
        assertEquals(listOf("/a/notes.txt", "C:\\shots\\one.png"), back.map { it.path })
        assertEquals(listOf("notes.txt", "one.png"), back.map { it.name })
    }
}
