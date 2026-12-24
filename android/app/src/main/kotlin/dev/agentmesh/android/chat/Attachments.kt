package dev.agentmesh.android.chat

/**
 * Files in a prompt: the composer stores each on the agent's host (`AddAttachment`), and the prompt names the path on a line
 * of its own, `[image: <path>]` for an image and `[file: <path>]` for any other file, which the CLI reads with its file
 * tool. The desktop's `attachments.ts`; the thumbnails are `ui/chat/Thumbnails.kt`.
 */

/** A file stored on the host for a prompt: its host path (what the prompt names) and the name it was picked by (what the chip says). */
class Attached(val path: String, val name: String)

/**
 * Why an agent's CLI can't take attachments in a prompt, or "" when it can. Claude Code reads an image or any file with its
 * Read tool, agy with read_file (verified live on 1.5.27), and OpenCode with its `@path` mention (verified live on 1.19.6);
 * Copilot's is not checked yet. The desktop's `imagesUnsupported`.
 */
fun attachmentsUnsupported(kind: String): String =
    if (kind == "claude" || kind == "agy" || kind == "opencode") "" else "Attachments aren't available for $kind yet: its CLI reading a file isn't checked."

/** The images the host knows by their bytes, by type, with the extension it wants. */
val IMAGE_TYPES = mapOf("image/png" to ".png", "image/jpeg" to ".jpg", "image/gif" to ".gif", "image/webp" to ".webp")
const val MAX_ATTACHMENT = 10 shl 20

private val IMAGE_EXT = Regex("\\.(png|jpe?g|gif|webp)$", RegexOption.IGNORE_CASE)

/** Whether a file name or path is an image the host checks the bytes of. */
fun isImagePath(path: String): Boolean = IMAGE_EXT.containsMatchIn(path)

/** Why a file can't go in a prompt, or "" when it can. */
fun attachProblem(size: Long): String = when {
    size > MAX_ATTACHMENT -> "A file is at most 10 MB."
    size <= 0 -> "That file is empty."
    else -> ""
}

/**
 * The name the host is sent: an image's by its type (the host checks the bytes against the extension, so a screenshot named
 * "image" or ".hidden" still gets .png), any other file's as it is.
 */
fun attachName(name: String, type: String): String {
    val ext = IMAGE_TYPES[type.lowercase()] ?: return name.ifEmpty { "file" }
    val base = name.replace(Regex("\\.[^./\\\\]*$"), "").ifEmpty { "image" }
    return base + ext
}

fun imageRef(path: String) = "[image: $path]"
fun fileRef(path: String) = "[file: $path]"

/** The prompt line for a stored attachment, by what the path is. */
fun attachRef(path: String) = if (isImagePath(path)) imageRef(path) else fileRef(path)

private val REF = Regex("^\\[(?:image|file): (.+)]$")

/** A prompt's attachment paths (images and other files) and the rest of its text. */
fun splitRefs(text: String): Pair<List<String>, String> {
    val paths = ArrayList<String>()
    val rest = text.split("\n").filter { line ->
        val m = REF.find(line.trim())
        if (m != null) paths.add(m.groupValues[1])
        m == null
    }
    return paths to rest.joinToString("\n").trimStart()
}

/** What a prompt line names when it is an attachment line: its path, or null. */
fun refPath(line: String): String? = REF.find(line.trim())?.groupValues?.get(1)

private val STORED = Regex("^i[a-z0-9]{10}-")

/**
 * The name a chip shows for a host path: its last part, split on `/` and `\\` (a Windows host's path). A stored one
 * (`i<10>-name`) has its spaces and parentheses back.
 */
fun attachBase(path: String): String {
    val base = path.substringAfterLast('/').substringAfterLast('\\').ifEmpty { path }
    return if (STORED.containsMatchIn(base)) base.replace('+', ' ').replace('=', '(').replace(',', ')') else base
}

/** A prompt taken back: its attachment paths as the chips of the next prompt (the name a chip shows is the path's last part). */
fun attachedOf(paths: List<String>): List<Attached> = paths.map { Attached(it, attachBase(it)) }
