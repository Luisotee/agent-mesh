package dev.agentmesh.android.notify

import dev.agentmesh.android.store.toMillis
import dev.agentmesh.gen.agentmesh.v1.Event

/** What a notification is about (docs/apps.md, "Notifications"); the host's `app.notify.events` names the classes that notify, and it marks each notice. */
enum class NoticeKind(val key: String) {
    Input("input"), Plan("plan"), Question("question"), Notify("notify"), Report("report"), Failed("failed"), Exited("exited"), Limited("limited"), Error("error"),
    Finished("finished"), Ready("ready"), Guidance("guidance"), Answered("answered"), Experiments("experiments"),
    /** A question about a local model's memory, and a game it is turned off for: of no agent, with buttons. */
    Memory("memory"), Game("game"),
}

/** The kinds that are the host's own, of no agent. */
val HOST_KINDS = setOf(NoticeKind.Memory, NoticeKind.Game)

/** Where an agent opens: its chat, its terminal, its messages, or its Details sheet (where its pull requests are). */
enum class Tab { Chat, Messages, Terminal, Details }

class Notice(
    val kind: NoticeKind,
    val title: String,
    val body: String,
    val agentId: String,
    val tab: Tab,
    /** The host's event this came from (0: none): the same event from the live stream and from a push posts once. */
    val seq: Long = 0,
    /** A push the host held while the user was at a computer: a batch of them alerts once, and only for what asks. */
    val held: Boolean = false,
)

/** An event older than this wasn't "just now": history replayed after a reconnect doesn't notify. */
const val LIVE_WITHIN_MS = 60_000L

private const val MAX_BODY = 200
private const val MAX_SCAN = 4_000

private val LINE_MARK = Regex("""^\s*(#{1,6}\s+|>\s*|[-*+]\s+|\d+\.\s+)""")
private val FENCE = Regex("""^\s*```\w*\s*$""")
// Emphasis and code in pairs only: a lone `*` or backtick ("does 2*3 equal 6?") is the author's own character.
private val BOLD_ITALIC = Regex("""(?<![\w*])(\*{1,3})(?=\S)(.+?)(?<=\S)\1(?![\w*])""")
private val CODE = Regex("""`([^`\n]+)`""")

/** A notification is plain text: drop the Markdown's own marks (headings, bullets, paired emphasis and code ticks). */
fun brief(text: String): String {
    // A notification shows 200 characters: a huge body isn't scanned whole (the marks are stripped from a few KB).
    val flat = text.take(MAX_SCAN).lines().filterNot { FENCE.matches(it) }.joinToString(" ") { it.replace(LINE_MARK, "") }
        .replace(CODE, "$1").replace(BOLD_ITALIC, "$2").replace(Regex("\\s+"), " ").trim()
    return if (flat.length > MAX_BODY) flat.take(MAX_BODY - 1) + "…" else flat
}

/**
 * What an event means to the person: only the host's own decision, a `UserNotice` event (the daemon's `internal/notice`
 * decides once, and marks `notify` the notices its `app.notify.enabled` and `app.notify.events` let through; the phones'
 * pushes, the desktop's notifications and the Activity list follow it). It is shown only when it notifies and is live:
 * history replayed after a reconnect stays quiet, and a notice of a kind this app doesn't know (a newer daemon's) is the
 * Activity list's alone. This app keeps no copy of the rule, so a host's setting governs every app. [clockSkewMs] is how far the host's clock is ahead of ours.
 */
fun noticeFor(e: Event, nowMs: Long, clockSkewMs: Long = 0): Notice? {
    if (e.payloadCase != Event.PayloadCase.USER_NOTICE || !e.userNotice.notify) return null
    val at = if (e.hasTime()) e.time.toMillis() else 0L
    // The event's time is the host's: compare it with the host's clock now, not ours.
    if (nowMs + clockSkewMs - at > LIVE_WITHIN_MS) return null
    val n = e.userNotice
    val kind = NoticeKind.entries.firstOrNull { it.key == n.kind } ?: return null
    if (n.agentId.isEmpty() && kind !in HOST_KINDS) return null
    return Notice(kind, n.title, n.body, n.agentId, tabOf(kind, n.tab), e.seq)
}

/** The tab a notice opens: a terminal when the host says so, Details for a pull request ready to merge, else the chat. */
fun tabOf(kind: NoticeKind, tab: String): Tab = when {
    tab == "terminal" -> Tab.Terminal
    kind == NoticeKind.Ready -> Tab.Details
    else -> Tab.Chat
}
