package dev.agentmesh.android.chat

import dev.agentmesh.gen.agentmesh.v1.PermissionAnswer
import dev.agentmesh.android.lang.bestDatePattern
import dev.agentmesh.android.lang.languageLocale
import dev.agentmesh.android.store.toMillis
import dev.agentmesh.gen.agentmesh.v1.ActorClass
import dev.agentmesh.gen.agentmesh.v1.Message
import dev.agentmesh.gen.agentmesh.v1.MessageType
import dev.agentmesh.gen.agentmesh.v1.TranscriptEntry
import dev.agentmesh.gen.agentmesh.v1.TranscriptKind
import java.text.DateFormat
import java.util.Calendar
import java.util.Date

/**
 * The chat's timeline: what the agent's conversation shows, in order, with the mesh messages to and from it (plans,
 * questions, tasks, reports) standing at their place by time. Pure, so the merge is checked without a screen.
 */
sealed interface Entry {
    val id: String

    /** A block of the CLI's own conversation. */
    data class Chat(val block: Block) : Entry { override val id get() = block.id }

    /** A mesh message, shown as a card. */
    data class Card(val message: Message) : Entry { override val id get() = "msg:${message.id}" }

    /** How a held permission prompt was answered. */
    data class Answer(val answer: PermissionAnswer) : Entry { override val id get() = "answer:${answer.id}" }
}

/** What the user wrote to an agent as it started (its task): their words, drawn as every other thing they said. */
private fun said(m: Message): Entry =
    if (m.type != MessageType.MESSAGE_TYPE_TASK || m.from.class_ != ActorClass.ACTOR_CLASS_DEVICE) Entry.Card(m)
    else Entry.Chat(Block.User("msg:${m.id}", TranscriptEntry.newBuilder().setId("msg:${m.id}").setKind(TranscriptKind.TRANSCRIPT_KIND_USER).setText(m.body).setTime(m.createdAt).build()))

private fun delivered(m: Message): Long = if (m.hasDeliveredAt()) m.deliveredAt.toMillis() else 0L

private val Entry.at: Long
    get() = when (this) {
        is Entry.Chat -> block.at
        is Entry.Card -> if (message.hasCreatedAt()) message.createdAt.toMillis() else 0L
        is Entry.Answer -> if (answer.hasAt()) answer.at.toMillis() else 0L
    }

/**
 * [blocks] (in the order of the record) with [messages] (oldest first) put in by time: a message stands before the first
 * block that is later than it, and after the last block when it is later than all of them. A block with no time takes the
 * time of the one before it, so it never jumps. With [cards] (messages are held), the doorbell lines the CLI recorded
 * ("📬 [mesh] … run `mesh inbox`") are dropped: each is one of the cards. Without it they stay, so the chat still says
 * a message came.
 */
fun mergeTimeline(blocks: List<Block>, messages: List<Message>, cards: Boolean, whole: Boolean = true, keep: (Message) -> Boolean = { false }, answers: List<PermissionAnswer> = emptyList()): List<Entry> {
    // A message with no time stands where the one before it does (the first, with the next one's), so it never holds the rest back.
    val cardsAt = messages.map { Entry.Card(it).at }.toMutableList()
    for (i in 1 until cardsAt.size) if (cardsAt[i] == 0L) cardsAt[i] = cardsAt[i - 1]
    for (i in cardsAt.size - 2 downTo 0) if (cardsAt[i] == 0L) cardsAt[i] = cardsAt[i + 1]
    // The chat reads the tail of the record: while earlier lines are still to load ([whole] false), a message older than
    // the first line held waits for them too (unless [keep] says it must show, as one that waits on the user), or the
    // old ones would all pile up above it. A message sent before the window but delivered inside it belongs in it: its doorbell is there.
    val first = blocks.firstOrNull { it.at > 0 }?.at ?: 0L
    val pending = ArrayDeque(messages.mapIndexed { i, m -> Entry.Card(m) to cardsAt[i] }.filter { (c, at) -> whole || first == 0L || at == 0L || at >= first || delivered(c.message) >= first || keep(c.message) })
    val out = ArrayList<Entry>(blocks.size + messages.size)
    var clock = 0L
    for (b in blocks) {
        if (cards && b is Block.Mesh) continue
        clock = maxOf(clock, b.at)
        while (pending.isNotEmpty() && pending.first().second in 1..clock) out.add(said(pending.removeFirst().first.message))
        out.add(Entry.Chat(b))
    }
    out.addAll(pending.map { said(it.first.message) })
    for (a in answers) {
        val entry = Entry.Answer(a)
        if (!whole && entry.at < first) continue
        val i = out.indexOfFirst { it.at > entry.at }
        out.add(if (i < 0) out.size else i, entry)
    }
    return out
}

/** Where the entry that was on screen is now: by its id, or for a run of tool calls by any of its calls ([indexOfBlock]). -1 when it isn't there. */
fun indexOfEntry(entries: List<Entry>, key: String): Int =
    entries.indexOfFirst { it.id == key || (it is Entry.Chat && it.block is Block.Tools && it.block.calls.any { c -> c.id == key }) }

/**
 * How many entries came in after the one the reader was last at the end for ([seenLast]), while they are up in the history (not
 * [stick]). 0 when [seenLast] is no longer in the list (the conversation was reloaded under them): [reanchor] says so, and the
 * caller takes the new tail as the place they were at.
 */
fun unseenCount(entries: List<Entry>, seenLast: String?, stick: Boolean): Int {
    if (stick || seenLast == null) return 0
    val i = indexOfEntry(entries, seenLast)
    return if (i < 0) 0 else entries.size - 1 - i
}

/** Whether the place the reader was at the end for is gone from the list, so the pill must count from the new tail. */
fun reanchor(entries: List<Entry>, seenLast: String?): Boolean = seenLast != null && indexOfEntry(entries, seenLast) < 0

/**
 * When a message was said, compact: the time of day ("14:32") for today, the day and time ("Nov 30, 14:32") for an earlier one,
 * with the year when it isn't this one; by [nowMs] and the zone's calendar.
 */
fun messageTime(thenMs: Long, nowMs: Long, zone: java.util.TimeZone = java.util.TimeZone.getDefault(), locale: java.util.Locale = languageLocale()): String {
    val time = DateFormat.getTimeInstance(DateFormat.SHORT, locale).apply { timeZone = zone }.format(Date(thenMs))
    val a = Calendar.getInstance(zone).apply { timeInMillis = thenMs }
    val b = Calendar.getInstance(zone).apply { timeInMillis = nowMs }
    if (a.get(Calendar.YEAR) == b.get(Calendar.YEAR) && a.get(Calendar.DAY_OF_YEAR) == b.get(Calendar.DAY_OF_YEAR)) return time
    val sameYear = a.get(Calendar.YEAR) == b.get(Calendar.YEAR)
    val pattern = bestDatePattern(locale, if (sameYear) "MMMd" /* lang:ok: date skeleton */ else "yMMMd" /* lang:ok: date skeleton */, if (sameYear) "MMM d" /* lang:ok: date format pattern */ else "MMM d, yyyy" /* lang:ok: date format pattern */)
    val day = java.text.SimpleDateFormat(pattern, locale).apply { timeZone = zone }.format(Date(thenMs))
    return "$day, $time"
}

/** A message's full date and time, for a long press. */
fun messageDateTime(thenMs: Long, zone: java.util.TimeZone = java.util.TimeZone.getDefault(), locale: java.util.Locale = languageLocale()): String =
    DateFormat.getDateTimeInstance(DateFormat.MEDIUM, DateFormat.MEDIUM, locale).apply { timeZone = zone }.format(Date(thenMs))

/** [text] as a Markdown quote to open a reply with: each line marked, then a blank line to type under. */
fun quoteReply(text: String): String = text.trim().lines().joinToString("\n") { "> $it".trimEnd() } + "\n\n"
