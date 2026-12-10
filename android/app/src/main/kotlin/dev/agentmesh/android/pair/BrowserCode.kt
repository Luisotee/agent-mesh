package dev.agentmesh.android.pair

/**
 * A browser's sign-in code (docs/relay.md, "Pairing drops"): the `agentmesh://browser?c=<code>&r=<relay>` link its QR
 * code holds, or the code typed (`XXXX-XXXX-XXXX-XXXX`, Crockford base32). [send] is what goes to the host as
 * `PairBrowser.code`: the link when there is one, so the host can refuse a browser that waits on another relay.
 */
data class BrowserCode(val code: String, val relay: String?, val send: String) {
    companion object {
        private const val PREFIX = "agentmesh://browser"
        private val CROCKFORD = Regex("^[0-9A-HJKMNP-TV-Z]{16}$")

        fun parse(text: String): BrowserCode? {
            val t = text.trim()
            val i = t.indexOf(PREFIX, ignoreCase = true)
            if (i >= 0) {
                val link = t.substring(i).takeWhile { !it.isWhitespace() }
                val pairs = link.substringAfter('?', "").split('&').mapNotNull { kv ->
                    val k = kv.substringBefore('=', "")
                    if (k.isEmpty()) null else k to android.net.Uri.decode(kv.substringAfter('='))
                }
                // A repeated code or relay is refused: what the dialog shows must be what the host approves.
                if (pairs.count { it.first == "c" } > 1 || pairs.count { it.first == "r" } > 1) return null
                val q = pairs.toMap()
                val code = q["c"]?.let(::normalize) ?: return null
                val relay = q["r"]?.takeIf { it.isNotBlank() }
                // Sent rebuilt in the host's own form (its parser's prefix is case-sensitive), never as typed.
                val send = if (relay == null) code else PREFIX + "?c=" + code + "&r=" + android.net.Uri.encode(relay)
                return BrowserCode(format(code), relay, send)
            }
            val code = normalize(t) ?: return null
            return BrowserCode(format(code), null, code)
        }

        /** The code's 16 characters, upper case, with the look-alikes a person types (I, L, O) read as digits; null if it isn't one. */
        private fun normalize(s: String): String? {
            val c = s.uppercase().filter { it != '-' && !it.isWhitespace() }.map { when (it) { 'I', 'L' -> '1'; 'O' -> '0'; else -> it } }.joinToString("")
            return c.takeIf { CROCKFORD.matches(it) }
        }

        private fun format(c: String) = c.chunked(4).joinToString("-")
    }
}
