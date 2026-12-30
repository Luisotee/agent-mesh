package dev.agentmesh.android.net

import dev.agentmesh.android.lang.t

import okhttp3.Dns
import java.io.IOException
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.Socket
import java.net.SocketAddress
import java.security.MessageDigest
import java.util.Base64
import javax.crypto.Mac
import javax.crypto.spec.SecretKeySpec
import javax.net.SocketFactory

/** True when [s] can sit in the one-line preamble as a single word: printable ASCII only (the preamble is written as ASCII; a link is untrusted text), and not absurdly long. */
fun isPreambleWord(s: String): Boolean = s.isNotEmpty() && s.length <= 200 && s.all { it in '!'..'~' }

/** The proof a MESH2 relay asks for: HMAC-SHA256 keyed by the SHA-256 of [token], over a label, the host id and the relay's [nonce]. */
internal fun relayMac(token: String, hostId: String, nonce: ByteArray): String {
    val key = MessageDigest.getInstance("SHA-256").digest(token.toByteArray(Charsets.US_ASCII))
    val mac = Mac.getInstance("HmacSHA256").apply { init(SecretKeySpec(key, "HmacSHA256")) }
    mac.update("agentmesh-relay-v2\u0000$hostId\u0000".toByteArray(Charsets.US_ASCII))
    return Base64.getUrlEncoder().withoutPadding().encodeToString(mac.doFinal(nonce))
}

/** The relay answered the preamble with an error, or with nothing a relay says. [code] is the relay's word for it. */
class RelayRefused(val code: String, message: String) : IOException(message)

/**
 * The host name every relay connection is made to. It is never looked up or dialled: [RelayDns] answers for it, and
 * [RelaySocketFactory] connects to the relay instead. It is also what the TLS handshake names (the pin, not the
 * name, identifies the host).
 */
const val RELAY_PLACEHOLDER_HOST = "mesh-relay.invalid"

/** Any name resolves to loopback: the relay's own address is the one the socket dials. */
object RelayDns : Dns {
    override fun lookup(hostname: String): List<InetAddress> = listOf(InetAddress.getByAddress(hostname, byteArrayOf(127, 0, 0, 1)))
}

/**
 * The relay's raw TCP client endpoint as an OkHttp [SocketFactory] (docs/relay.md, "Relay raw TCP client
 * listener"): a socket from here connects to [relayTcp] (`host:port`) wherever it is asked to connect, sends
 * `MESH2 <hostId>\n`, answers the relay's `CHAL` with `AUTH <mac>` (a proof of the token, never the token), waits for
 * `OK\n`, and only then is handed back, so OkHttp's TLS handshake runs on the
 * spliced stream to the host's own listener, end to end and pinned. Where a network blocks the raw port, the same
 * bytes go through the relay's WebSocket on 443 ([RelayBridge]). Every connection OkHttp opens, a terminal's
 * WebSocket included, is a stream of its own at the relay and so goes through the preamble of its own.
 */
class RelaySocketFactory(
    private val relayTcp: String,
    private val hostId: String,
    private val token: () -> String,
    /** How long the relay may take to splice the stream (it dials the host back first). */
    private val answerTimeoutMs: Int = 15_000,
) : SocketFactory() {
    override fun createSocket(): Socket = RelaySocket(relayTcp, hostId, token, answerTimeoutMs)

    override fun createSocket(host: String, port: Int): Socket = createSocket().also { it.connect(InetSocketAddress(host, port)) }
    override fun createSocket(host: String, port: Int, localHost: InetAddress, localPort: Int): Socket = createSocket(host, port)
    override fun createSocket(host: InetAddress, port: Int): Socket = createSocket().also { it.connect(InetSocketAddress(host, port)) }
    override fun createSocket(address: InetAddress, port: Int, localAddress: InetAddress, localPort: Int): Socket = createSocket(address, port)
}

private class RelaySocket(
    private val relayTcp: String,
    private val hostId: String,
    private val token: () -> String,
    private val answerTimeoutMs: Int,
) : Socket() {
    override fun connect(endpoint: SocketAddress, timeout: Int) {
        // Never write what isn't one word each: a host id or token with a newline would add lines to the preamble.
        val word = token()
        if (!isPreambleWord(hostId) || !isPreambleWord(word)) throw IOException(t("the host id or relay token holds characters the relay protocol can't carry"))
        val (host, port) = splitHostPort(relayTcp) ?: throw IOException(t("the relay address \"{address}\" isn't host:port", "address" to relayTcp))
        var bridge: RelayBridge? = null
        try {
            bridge = if (rawPortBlocked(host, port)) RelayBridge.open(host, hostId) else null
            super.connect(bridge?.address ?: InetSocketAddress(host, port), timeout)
            bridge?.serve(localPort)
            tcpNoDelay = true
            soTimeout = answerTimeoutMs
            // MESH2 (docs/relay.md): the relay sends a nonce, we answer with an HMAC keyed by the token's hash, so the
            // token never crosses the wire. No fallback to the old MESH1 line, which sends it in the clear.
            val out = getOutputStream()
            out.write("MESH2 $hostId\n".toByteArray(Charsets.US_ASCII)); out.flush()
            val challenge = readLine()
            val nonceText = challenge.removePrefix("CHAL ").takeIf { challenge.startsWith("CHAL ") } ?: throw refused(challenge)
            val nonce = try { Base64.getUrlDecoder().decode(nonceText) } catch (e: IllegalArgumentException) { throw IOException(t("the relay's challenge is not valid")) }
            out.write("AUTH ${relayMac(word, hostId, nonce)}\n".toByteArray(Charsets.US_ASCII)); out.flush()
            val answer = readLine()
            if (answer != "OK") throw refused(answer)
            soTimeout = 0
            if (bridge == null) rawPortAnswers(host, port)
        } catch (e: IOException) {
            // Another network may have the raw port now: ask again. A failure over the WebSocket says nothing of it.
            if (e !is RelayRefused && bridge == null) forgetRawPort(host, port)
            bridge?.close()
            runCatching { close() }
            throw e
        }
    }

    /** One line, byte by byte: whatever follows `OK\n` is the TLS handshake, which must reach the TLS layer untouched. */
    private fun readLine(): String {
        val input = getInputStream()
        val sb = StringBuilder()
        while (true) {
            val b = input.read()
            if (b < 0) throw IOException(t("the relay closed the connection without answering"))
            if (b == '\n'.code) return sb.toString().trimEnd('\r')
            if (sb.length >= MAX_LINE) throw IOException(t("the relay's answer is not one short line"))
            sb.append(b.toChar())
        }
    }

    private fun refused(answer: String): RelayRefused {
        // `ERR <code> <message>`
        val parts = answer.split(' ', limit = 3)
        if (parts.firstOrNull() != "ERR" || parts.size < 2) return RelayRefused("protocol", t("the relay answered something else than OK: \"{answer}\"", "answer" to answer.take(60)))
        val code = parts[1]
        val detail = parts.getOrNull(2).orEmpty()
        if (code == "bad_request" && detail.contains("expected MESH1")) return RelayRefused("too_old", t("the relay is older than this app (it does not speak MESH2): update mesh-relay"))
        val say = when (code) {
            "auth" -> if (detail.isEmpty()) t("the relay refused this device's client token") else t("the relay refused this device's client token: {detail}", "detail" to detail)
            "offline" -> if (detail.isEmpty()) t("the host is offline at the relay (is meshd running and connected to it?)") else t("the host is offline at the relay (is meshd running and connected to it?): {detail}", "detail" to detail)
            "busy" -> if (detail.isEmpty()) t("the relay has too many connections to this host waiting") else t("the relay has too many connections to this host waiting: {detail}", "detail" to detail)
            "timeout" -> if (detail.isEmpty()) t("the host didn't answer the relay in time") else t("the host didn't answer the relay in time: {detail}", "detail" to detail)
            "bad_request" -> if (detail.isEmpty()) t("the relay couldn't read the request") else t("the relay couldn't read the request: {detail}", "detail" to detail)
            else -> if (detail.isEmpty()) t("the relay refused the connection ({code})", "code" to code) else t("the relay refused the connection ({code}): {detail}", "code" to code, "detail" to detail)
        }
        return RelayRefused(code, say)
    }

    private companion object { const val MAX_LINE = 512 }
}

/** `host:port` (the host may be a bracketed IPv6 address); null when it isn't one. */
fun splitHostPort(s: String): Pair<String, Int>? {
    val t = s.trim()
    val i = t.lastIndexOf(':')
    if (i <= 0 || i == t.length - 1) return null
    val host = t.substring(0, i).removePrefix("[").removeSuffix("]")
    val port = t.substring(i + 1).toIntOrNull() ?: return null
    return if (host.isBlank() || port !in 1..65535) null else host to port
}
