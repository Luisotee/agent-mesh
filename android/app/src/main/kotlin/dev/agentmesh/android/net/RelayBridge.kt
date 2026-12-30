package dev.agentmesh.android.net

import okhttp3.HttpUrl
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okio.ByteString
import okio.ByteString.Companion.toByteString
import java.io.IOException
import java.io.InputStream
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.ServerSocket
import java.net.Socket
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import kotlin.concurrent.thread

private const val RAW_TIMEOUT_MS = 5_000
private const val VERDICT_MS = 60_000L
private const val QUEUE_LIMIT = 1L shl 20

/** Whether the relay's raw port answered the last time it was tried, and when. */
private val rawPort = ConcurrentHashMap<String, Pair<Boolean, Long>>()

/**
 * True when the relay's raw TCP port can't be reached from this network. A port that answered is not asked again until
 * a connection to it fails; a blocked one is asked again after a minute.
 */
internal fun rawPortBlocked(host: String, port: Int): Boolean {
    val key = "$host:$port"
    val now = System.nanoTime() / 1_000_000
    rawPort[key]?.let { (blocked, at) -> if (!blocked || now - at < VERDICT_MS) return blocked }
    val blocked = try {
        Socket().use { it.connect(InetSocketAddress(host, port), RAW_TIMEOUT_MS) }
        false
    } catch (e: IOException) {
        true
    }
    rawPort[key] = blocked to now
    return blocked
}

/** A connection over the raw port worked, so it needs no asking. */
internal fun rawPortAnswers(host: String, port: Int) {
    rawPort["$host:$port"] = false to System.nanoTime() / 1_000_000
}

/** Drops what is known of the relay's raw port: a connection just failed. */
internal fun forgetRawPort(host: String, port: Int) {
    rawPort.remove("$host:$port")
}

/**
 * The relay's WebSocket endpoint on 443 (docs/relay.md, "Browser clients") behind a loopback port that speaks like
 * its raw TCP one: the same MESH2 lines, each a text message (the host id is in the address), then the bytes as binary
 * messages. TLS to the relay is checked by the system; the host's own pinned TLS runs inside, as on TCP. The port
 * takes one connection, ours, and is closed.
 */
internal class RelayBridge private constructor(private val server: ServerSocket) : WebSocketListener() {
    val address = InetSocketAddress(server.inetAddress, server.localPort)
    private val opened = CountDownLatch(1)
    private val accepted = CountDownLatch(1)
    /** The WebSocket failed or is closing: what is queued for it is never sent. */
    @Volatile private var over = false
    @Volatile private var peer: Socket? = null
    private lateinit var socket: WebSocket

    /** Drops both ends, for a connection that will not use them. */
    fun close() {
        over = true
        socket.cancel()
        runCatching { server.close() }
        runCatching { peer?.close() }
    }

    /** Takes the connection from our [port] and carries what it sends to the relay. */
    fun serve(port: Int) {
        thread(isDaemon = true, name = "relay-bridge") {
            try {
                server.soTimeout = RAW_TIMEOUT_MS
                val from = server.use { it.accept() }
                if (from.port != port) from.close() else {
                    peer = from
                    accepted.countDown()
                    send(from.getInputStream())
                }
            } catch (e: IOException) {
                // The connection is gone: closing below is all there is to do.
            } finally {
                accepted.countDown()
                socket.close(1000, null)
                runCatching { peer?.close() }
            }
        }
    }

    private fun send(input: InputStream) {
        // The `MESH2 <host>` line says nothing the address didn't; the `AUTH <mac>` line is a message of its own.
        line(input) ?: return
        if (!socket.send(line(input) ?: return)) return
        val buffer = ByteArray(32 * 1024)
        while (true) {
            val n = input.read(buffer)
            if (n < 0) return
            while (!over && socket.queueSize() > QUEUE_LIMIT) Thread.sleep(10)
            if (!socket.send(buffer.toByteString(0, n))) return
        }
    }

    private fun line(input: InputStream): String? {
        val text = StringBuilder()
        while (text.length < 512) {
            val b = input.read()
            if (b < 0) return null
            if (b == '\n'.code) return text.toString()
            text.append(b.toChar())
        }
        return null
    }

    private fun write(bytes: ByteArray) {
        accepted.await(RAW_TIMEOUT_MS.toLong(), TimeUnit.MILLISECONDS)
        try {
            peer?.getOutputStream()?.write(bytes) ?: socket.cancel()
        } catch (e: IOException) {
            socket.cancel()
        }
    }

    override fun onOpen(webSocket: WebSocket, response: Response) = opened.countDown()
    override fun onMessage(webSocket: WebSocket, text: String) = write((text + "\n").toByteArray(Charsets.US_ASCII))
    override fun onMessage(webSocket: WebSocket, bytes: ByteString) = write(bytes.toByteArray())

    override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
        over = true
        webSocket.close(1000, null)
        runCatching { peer?.close() }
    }

    override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
        over = true
        opened.countDown()
        runCatching { peer?.close() }
    }

    companion object {
        private val http by lazy { OkHttpClient.Builder().connectTimeout(10, TimeUnit.SECONDS).build() }

        /** The bridge to [host]'s relay, or null when its WebSocket can't be reached either. */
        fun open(host: String, hostId: String): RelayBridge? {
            val url = runCatching { HttpUrl.Builder().scheme("https").host(host).addPathSegments("v1/client/connect").addQueryParameter("host_id", hostId).build() }.getOrNull() ?: return null
            val bridge = RelayBridge(ServerSocket(0, 1, InetAddress.getByAddress(byteArrayOf(127, 0, 0, 1))))
            bridge.socket = http.newWebSocket(Request.Builder().url(url).build(), bridge)
            if (bridge.opened.await(15, TimeUnit.SECONDS) && !bridge.over) return bridge
            bridge.socket.cancel()
            bridge.server.close()
            return null
        }
    }
}
