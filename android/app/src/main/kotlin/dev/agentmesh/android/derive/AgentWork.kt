package dev.agentmesh.android.derive

import dev.agentmesh.android.lang.t
/**
 * What the composer's context meter says of an agent's conversation: how full its window is, where the host acts on it, and
 * the tone. The desktop's `agent-work.ts`, with its rules. Nothing here asks the host for anything.
 */

/** A size as the meter says it: 84k, 1.2M. */
fun sizeText(n: Long): String =
    if (n >= 1_000_000) if (n % 1_000_000 == 0L) "${n / 1_000_000}M" else String.format(java.util.Locale.US, "%.1fM", n / 1_000_000.0)
    else if (n >= 1000) "${Math.round(n / 1000.0)}k"
    else n.toString()

class ContextMeter(val pct: Int, val text: String)

/** The context a conversation holds, against the model's window: "128k of 200k tokens (64%)"; null while the host doesn't know. */
fun contextMeter(tokens: Long, window: Long): ContextMeter? {
    if (tokens <= 0 || window <= 0) return null
    val pct = minOf(100, Math.round(tokens * 100.0 / window).toInt())
    return ContextMeter(pct, t("{used} of {window} tokens ({percent}%)", "used" to sizeText(tokens), "window" to sizeText(window), "percent" to pct))
}

/** Where on the meter (0 to 100) a mark of the daemon falls: null for one past the window. */
fun markPct(tokens: Long, window: Long): Double? =
    if (window > 0 && tokens > 0 && tokens < window) tokens * 100.0 / window else null

/**
 * How the meter is coloured: amber once the conversation passes the first point where the mesh acts on it, red from 90%
 * of the window, where the CLI itself will compact soon. With no mark, amber from 70%.
 */
fun contextTone(tokens: Long, window: Long, marks: List<Long>): QuotaTone {
    if (window > 0 && tokens.toDouble() / window >= 0.9) return QuotaTone.Over
    val first = marks.minOrNull() ?: (window * 0.7).toLong()
    return if (tokens >= first) QuotaTone.Warn else QuotaTone.Ok
}
