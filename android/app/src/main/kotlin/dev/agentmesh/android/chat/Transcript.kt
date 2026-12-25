package dev.agentmesh.android.chat

import dev.agentmesh.android.lang.en
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tn
import dev.agentmesh.android.lang.tr
import dev.agentmesh.android.store.toMillis
import dev.agentmesh.gen.agentmesh.v1.PromptQuestion
import dev.agentmesh.gen.agentmesh.v1.ReadTranscriptResponse
import dev.agentmesh.gen.agentmesh.v1.TranscriptEntry
import dev.agentmesh.gen.agentmesh.v1.TranscriptKind

/**
 * What the chat view holds of an agent's conversation: the entries read so far (a window of its CLI's record) and where
 * that window begins and ends, so it can read earlier ones and follow new ones. Pure functions over it, so what reading
 * back, following and a rewritten record do is checked without a screen. The desktop's `transcript.ts`, with its rules.
 */
data class Transcript(
    /** False when the host reads no record for this CLI. */
    val supported: Boolean = true,
    val sessionId: String = "",
    val entries: List<TranscriptEntry> = emptyList(),
    val start: Long = 0,
    val end: Long = 0,
    val atStart: Boolean = false,
    /** What follows [entries] and may still change (a reply being written, a tool that runs): each read of the end replaces it. */
    val pending: List<TranscriptEntry> = emptyList(),
)

/** The first read: the tail of the record. It replaces whatever was held. A record can hold a line twice (a resumed conversation), and a list needs unique keys. */
fun fromTail(res: ReadTranscriptResponse) =
    Transcript(res.supported, res.sessionId, res.entriesList.distinctBy { it.id }, res.startOffset, res.endOffset, res.atStart, res.pendingList)

/** The entries of a page that aren't held already: an entry shows once (a list needs unique keys), however a record is re-read. */
private fun fresh(t: Transcript, res: ReadTranscriptResponse): List<TranscriptEntry> {
    val held = t.entries.mapTo(HashSet()) { it.id }
    return res.entriesList.filter { held.add(it.id) }
}

/** Earlier entries, put before the ones held. */
fun withEarlier(t: Transcript, res: ReadTranscriptResponse): Transcript {
    // A page of another conversation, or one that doesn't end where the held entries begin (the record was rewritten or
    // reloaded while it was out), would repeat or misplace entries.
    if (res.sessionId != t.sessionId || res.endOffset != t.start) return t
    return t.copy(entries = fresh(t, res) + t.entries, start = res.startOffset, atStart = res.atStart)
}

sealed interface Followed {
    data class More(val transcript: Transcript) : Followed
    data object Same : Followed
    data object Reload : Followed
}

/**
 * Entries after the ones held, from a read that began at [from] (what the transcript held when it was asked: earlier
 * entries may have come in above since, so [t] is what is held now). A record that is another conversation now (a
 * reopen, `/clear`) or that ends before where we had read (it was rewritten) can't be followed: the view reads the tail
 * again. A read that began somewhere other than where the transcript ends now is not appended: it is [Followed.Same],
 * and the next read starts from the right place.
 */
fun withLater(t: Transcript, res: ReadTranscriptResponse, from: Long = t.end): Followed {
    if (res.sessionId != t.sessionId || res.endOffset < t.end) return Followed.Reload
    if (from != t.end) return Followed.Same
    if (res.entriesCount == 0 && res.endOffset == t.end && res.pendingList == t.pending) return Followed.Same
    return Followed.More(t.copy(entries = if (res.entriesCount == 0) t.entries else t.entries + fresh(t, res), end = res.endOffset, pending = res.pendingList))
}

/** What the chat shows, in order: a prompt, a mesh doorbell, a reply, an event the CLI wrote itself, or a run of tool calls with their answers. */
sealed interface Block {
    val id: String

    /** When it happened, in ms by the host's clock; 0 when the record gave no time. */
    val at: Long

    data class User(override val id: String, val entry: TranscriptEntry) : Block { override val at get() = entry.timeMs() }
    data class Mesh(override val id: String, val entry: TranscriptEntry) : Block { override val at get() = entry.timeMs() }
    data class Assistant(override val id: String, val entry: TranscriptEntry) : Block { override val at get() = entry.timeMs() }
    /** A question the agent asked the user (`AskUserQuestion`): what it asked, and what was answered. */
    data class Asked(override val id: String, val call: ToolCall) : Block { override val at get() = call.at }
    /** What a command the user typed printed (`/context`, `/usage`): the CLI's own words, not the model's. */
    data class Output(override val id: String, val entry: TranscriptEntry) : Block { override val at get() = entry.timeMs() }

    /** What the CLI wrote into the conversation itself (a background job's notification, an interrupted turn): not the user's prompt. */
    data class Event(override val id: String, val entry: TranscriptEntry) : Block { override val at get() = entry.timeMs() }
    data class Tools(override val id: String, val calls: List<ToolCall>) : Block { override val at get() = calls.firstOrNull()?.at ?: 0L }
}

private fun TranscriptEntry.timeMs(): Long = if (hasTime()) time.toMillis() else 0L

class ToolCall(
    val id: String,
    /** The CLI's id of the call (`TranscriptEntry.tool_use_id`): what a held prompt of the agent names (`PendingPermission.tool_use_id`). */
    val toolUseId: String,
    val tool: String,
    val input: String,
    /** What the tool answered; null until it did. */
    var result: TranscriptEntry? = null,
    /** When it was asked, in ms by the host's clock; 0 when unknown. */
    val at: Long = 0,
    /** For a question the agent asked the user (`AskUserQuestion`): what it asked. */
    val questions: List<PromptQuestion> = emptyList(),
)

/** Entries as blocks: consecutive tool calls fold into one block, each call with the result that carries its id. */
fun toBlocks(entries: List<TranscriptEntry>): List<Block> {
    val blocks = ArrayList<Block>()
    val calls = HashMap<String, ToolCall>()
    var run: MutableList<ToolCall>? = null
    fun tools(id: String): MutableList<ToolCall> {
        val r = run
        if (r != null) return r
        val list = ArrayList<ToolCall>()
        blocks.add(Block.Tools(id, list))
        run = list
        return list
    }
    for (e in entries) {
        when (e.kind) {
            TranscriptKind.TRANSCRIPT_KIND_TOOL_CALL -> {
                val call = ToolCall(e.id, e.toolUseId, e.tool, e.toolInput, at = e.timeMs(), questions = e.questionsList)
                calls[e.toolUseId] = call
                // A question to the user is not folded in with the tools: it is what the agent waited on.
                if (call.questions.isNotEmpty()) { run = null; blocks.add(Block.Asked(e.id, call)) } else tools(e.id).add(call)
            }
            TranscriptKind.TRANSCRIPT_KIND_TOOL_RESULT -> {
                val call = calls[e.toolUseId]
                // A result whose call is before the window we hold: shown on its own, as a call we can't name.
                if (call != null) call.result = e else tools(e.id).add(ToolCall(e.id, e.toolUseId, "tool", "", e, e.timeMs()))
            }
            TranscriptKind.TRANSCRIPT_KIND_USER -> { run = null; blocks.add(Block.User(e.id, e)) }
            TranscriptKind.TRANSCRIPT_KIND_MESH -> { run = null; blocks.add(Block.Mesh(e.id, e)) }
            TranscriptKind.TRANSCRIPT_KIND_ASSISTANT -> { run = null; blocks.add(Block.Assistant(e.id, e)) }
            TranscriptKind.TRANSCRIPT_KIND_COMMAND_OUTPUT -> { run = null; blocks.add(Block.Output(e.id, e)) }
            TranscriptKind.TRANSCRIPT_KIND_EVENT -> { run = null; blocks.add(Block.Event(e.id, e)) }
            else -> {}
        }
    }
    return blocks
}

/** What a tool does, whatever a CLI calls it (the desktop's `Deed`): the chat says this, and the tool's own name only where it is opened. */
enum class Deed(private val nowEn: String) {
    Run(en("Running a command")),
    Read(en("Reading files")),
    Edit(en("Editing files")),
    Search(en("Searching the code")),
    Web(en("Looking online")),
    Ask(en("Working with agents")),
    Plan(en("Updating the plan")),
    Question(en("Asking you")),
    Other(en("Using a tool"));

    val now: String get() = tr(nowEn)

    /** The head of its card: that [who] asks to do it. */
    fun wants(who: String): String = when (this) {
        Run -> t("{name} wants to run a command", "name" to who)
        Read -> t("{name} wants to read a file", "name" to who)
        Edit -> t("{name} wants to change a file", "name" to who)
        Search -> t("{name} wants to search the code", "name" to who)
        Web -> t("{name} wants to look online", "name" to who)
        Ask -> t("{name} wants to ask an agent", "name" to who)
        Plan -> t("{name} wants to change the plan", "name" to who)
        Question -> t("{name} asks", "name" to who)
        Other -> t("{name} wants to use a tool", "name" to who)
    }

    /** What [n] finished calls of it did, after "Ran 2 commands, ". */
    fun done(n: Int): String = when (this) {
        Run -> tn("ran a command", "ran {n} commands", n)
        Read -> tn("read a file", "read {n} files", n)
        Edit -> tn("made an edit", "made {n} edits", n)
        Search -> tn("searched the code", "searched the code {n} times", n)
        Web -> tn("looked online", "looked online {n} times", n)
        Ask -> tn("asked an agent", "asked agents {n} times", n)
        Plan -> tn("updated the plan", "updated the plan {n} times", n)
        Question -> tn("asked you a question", "asked you {n} questions", n)
        Other -> tn("used a tool", "used {n} tools", n)
    }

    companion object {
        private val BY_TOOL = buildMap {
            fun put(deed: Deed, vararg tools: String) = tools.forEach { put(it, deed) }
            put(Run, "bash", "bashoutput", "shell", "exec_command", "run_command", "run_terminal_command", "write_stdin")
            put(Read, "read", "view_file", "read_file", "view_image", "list", "list_dir")
            put(Edit, "edit", "write", "multiedit", "notebookedit", "apply_patch", "patch", "strreplace", "write_to_file", "replace_file_content", "multi_replace_file_content")
            put(Search, "grep", "glob", "grep_search", "find_by_name", "codebase_search")
            put(Web, "webfetch", "websearch", "web_search", "read_url_content", "search_web")
            put(Ask, "task", "agent", "sendmessage")
            put(Plan, "todowrite", "todo_write", "updatetodos", "update_todo", "taskcreate", "taskupdate", "update_plan", "exitplanmode")
            put(Question, "askuserquestion", "question", "ask_question", "request_user_input")
        }
        fun of(tool: String): Deed = BY_TOOL[tool.lowercase()] ?: Other

        /** What a working agent's detail says: the bare name of a tool as what it does with it, anything else as it is. */
        fun saying(detail: String): String = if (detail.isEmpty() || detail.any { it.isWhitespace() }) detail else of(detail).now
    }
}

/** "Ran 2 commands, read a file"; while one runs ([running]), what it does now. */
fun toolsSummary(calls: List<ToolCall>, running: Boolean = false): String {
    if (running) calls.lastOrNull { it.result == null }?.let { return Deed.of(it.tool).now }
    val counts = LinkedHashMap<Deed, Int>()
    for (c in calls) counts.merge(Deed.of(c.tool), 1, Int::plus)
    return counts.entries.joinToString(", ") { (d, n) -> d.done(n) }.replaceFirstChar { it.uppercase() }
}

/**
 * Where the block that was on screen is now: by its own id, or, for a run of tool calls, by any of its calls' ids: earlier
 * entries joined to the run (a page that ends with a tool call before a run that begins with one) give the whole run the
 * id of its new first call. -1 when it isn't there.
 */
fun indexOfBlock(blocks: List<Block>, key: String): Int =
    blocks.indexOfFirst { it.id == key || (it is Block.Tools && it.calls.any { c -> c.id == key }) }
