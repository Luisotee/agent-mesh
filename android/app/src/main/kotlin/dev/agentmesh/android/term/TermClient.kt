package dev.agentmesh.android.term

import dev.agentmesh.android.lang.t

import dev.agentmesh.android.net.ApiException
import dev.agentmesh.android.net.MeshApi
import dev.agentmesh.android.net.TermEvent
import dev.agentmesh.android.net.TerminalSocket
import dev.agentmesh.android.net.describeFailure
import dev.agentmesh.android.net.isFinalRouteFailure
import dev.agentmesh.android.net.relayRefusal
import dev.agentmesh.gen.agentmesh.term.v1.Attach
import dev.agentmesh.gen.agentmesh.term.v1.AttachMode
import dev.agentmesh.gen.agentmesh.term.v1.Input
import dev.agentmesh.gen.agentmesh.term.v1.Ready
import dev.agentmesh.gen.agentmesh.term.v1.TermFrame
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.launch
import kotlin.math.min

/** What a viewer's terminal is doing, for its status line. */
sealed interface TermState {
    /** The host's connection isn't ready yet, so there is nothing to attach to. */
    data object WaitingForHost : TermState
    data object Attaching : TermState
    data object Live : TermState
    data class Reconnecting(val attempt: Int, val why: String) : TermState

    /** The host closed the stream because the process ended, with no word on how: this is its last screen. */
    data object Ended : TermState

    /** The agent's process ended; this is its last screen. */
    data class Exited(val exitCode: Int, val signal: Int) : TermState

    /** Won't retry: the host refused, or there is no such terminal. */
    data class Failed(val message: String) : TermState
}

/** Close codes the host uses on a terminal stream (`daemon/internal/termhost/ws.go`). */
object CloseCode {
    const val EXITED = 4000
    const val SLOW = 4001
    const val SHUTDOWN = 4002
    const val BAD_REQUEST = 4003
}

/** The rows of before it was opened that a terminal asks for: about 100 KB, so it opens quickly over the relay too. */
private const val HISTORY_ROWS = 1_000
private val NEW_LINE = "\r\n".toByteArray()

/**
 * A read-only view of one agent's terminal (docs/apps.md, "Protocols and lifecycle", "Terminal protocol"):
 *  - the first attach asks for a repaint of the host's screen; every later one asks to continue from the last
 *    (epoch, byte offset), and the host falls back to a repaint when it can't;
 *  - it attaches with size 0 ("unknown") and draws the host's size, so a phone never shrinks the terminal the desktop is
 *    using; when its view has room for more rows it asks for them once ([view]) and attaches with 0 again at once, so the
 *    terminal grows if no other window is shorter (the host takes the smallest), and no size of the phone's stays to hold
 *    down one that is made larger later;
 *  - a different epoch on live output means somebody resized: reattach with a repaint, which carries the new size;
 *  - a slow client (close 4001) reattaches by offset at once, any other drop after a growing wait, and each
 *    attach asks for a fresh one-time ticket;
 *  - it sends input only when [input] is on (the keyboard is up) and the host granted it: the user's typing and pastes,
 *    after `Ready`, and for a terminal where it is the only one that types ([answerQueries]: a shell it opened) the
 *    emulator's replies to the program's queries from then on (the host's own emulator is silent while a client that
 *    types is attached; what the replay's queries asked is not answered, the host drops input before `Ready`); and a
 *    size only for a terminal the phone sizes ([size]: a shell it opened), else
 *    it stays 0, so a phone that types doesn't resize the terminal the desktop uses. With [input] off it sends nothing but
 *    what scrolls the program ([scroll]), so the host answers the queries.
 */
class TermClient(
    private val scope: CoroutineScope,
    private val agentId: String,
    private val api: suspend () -> MeshApi,
    private val screen: TermScreen,
    private val baseMs: Long = 500,
    private val maxMs: Long = 10_000,
    /** False while the host's connection isn't ready, which [api] waits for: the status line says so. */
    private val hostReady: () -> Boolean = { true },
    /** Ask the host for the input right: for a keyboard that is up, on a device that may type. */
    private val input: Boolean = false,
    /** [agentId] is a project shell's id (`ListShells`), not an agent's: its stream is another ticket. */
    private val shell: Boolean = false,
    /** [agentId] is an account login terminal's id (`LoginAccount`): its stream is another ticket again. */
    private val login: Boolean = false,
    /**
     * The size of this device's view in columns and rows, for a terminal the phone itself sized (a shell it opened), or null
     * (an agent's terminal, or a shell of the desktop's): it then never sends a resize, and attaches with size 0 (but for
     * the moment of [grow]), so the phone never shrinks a terminal somebody else is using. Read at each attach.
     */
    private val size: (() -> Pair<Int, Int>?)? = null,
    /**
     * Answer the program's terminal queries (device attributes, cursor position) from the replay's end on, for a terminal where this
     * client is the only one that types (a shell the phone opened). While a client with the input right is attached the host's own
     * emulator stays silent, and a desktop's emulator answers for itself: a second answer from here would reach the program as typed
     * input, so an agent's terminal or a shell of the desktop's leaves it to them.
     */
    private val answerQueries: Boolean = false,
    /**
     * The device may type, so it may also turn the wheel for a full-screen program ([scroll]) while it only watches: it asks for
     * the input right, and is not `Ready` until [input] is on, so the host goes on answering the program's queries.
     */
    private val mayType: Boolean = input,
) {
    private val _state = MutableStateFlow<TermState>(TermState.Attaching)
    val state: StateFlow<TermState> get() = _state

    private val _typing = MutableStateFlow(false)

    /** True while typing reaches the program: the host granted the input right and the replay is done. */
    val typing: StateFlow<Boolean> get() = _typing

    /** Typed or pasted bytes to the program, or false when they can't go (not granted yet, not attached, replay not done). */
    fun type(data: ByteArray): Boolean {
        val sock = socket ?: return false
        if (!_typing.value || data.isEmpty()) return false
        return sock.send(TermFrame.newBuilder().setInput(Input.newBuilder().setData(com.google.protobuf.ByteString.copyFrom(data))).build())
    }

    /**
     * Turns of the mouse wheel ([TermScreen.wheelBytes]), or arrow keys in their place, for a program that scrolls what it shows itself: taken by the host
     * from a device that may type, with the keyboard down too (an older host drops them then).
     */
    fun scroll(data: ByteArray) {
        if (!inputRight || _state.value != TermState.Live || data.isEmpty()) return
        socket?.send(TermFrame.newBuilder().setInput(Input.newBuilder().setData(com.google.protobuf.ByteString.copyFrom(data))).build())
    }

    /**
     * The view's size changed (the keyboard came up, a rotation, a pinch): tells a terminal this phone sizes. Only a client that
     * types may resize, so it waits for that and is not sent otherwise; false when nothing was sent.
     */
    fun resize(cols: Int, rows: Int): Boolean {
        if (size == null || !_typing.value || sizeSent == cols to rows) return false
        val sock = socket ?: return false
        val sent = sock.send(TermFrame.newBuilder().setResize(dev.agentmesh.gen.agentmesh.term.v1.Resize.newBuilder().setCols(cols).setRows(rows)).build())
        if (sent) sizeSent = cols to rows
        return sent
    }

    /** The host's columns and the rows the view has room for at that width. */
    private var view: Pair<Int, Int>? = null
    /** What the next attach asks for, that one alone; and what was asked for last, which is not asked again. */
    private var grow: Pair<Int, Int>? = null
    private var asked: Pair<Int, Int>? = null
    private var refit = false

    /** The view has room for [rows] at the host's [cols]: a terminal it doesn't size is made that tall when it is shorter. */
    fun fillHeight(cols: Int, rows: Int) {
        view = cols to rows
        // In the middle of a replay it waits for the end of it (`ReplayDone`), so nothing of the screen is missed.
        if (_state.value == TermState.Live && wantsRows()) { refit = true; socket?.close() }
    }

    /** The user touched the screen: asks once more. The host doesn't say that the window which made the terminal shorter has left. */
    fun fillAgain() {
        asked = null
        view?.let { (cols, rows) -> fillHeight(cols, rows) }
    }

    /** Asks at the next attach, which follows at once: what is known of the host's size is of this moment. */
    private fun wantsRows(): Boolean {
        val v = view
        if (size != null || v == null || v == asked || v.first != screen.cols || v.second <= screen.rows) return false
        grow = v
        asked = v
        return true
    }

    private val replier: (ByteArray) -> Unit = { bytes -> type(bytes) }

    private var job: Job? = null
    private var socket: TerminalSocket? = null

    /** The size the host was last told: attached with, or resized to. */
    private var sizeSent: Pair<Int, Int>? = null

    // Where the stream is: the host's epoch and the offset of the next byte we expect.
    private var epoch = 0L
    private var offset = 0L
    private var haveScreen = false
    private var repaint = true
    private var granted = false
    private var inputRight = false

    /** The rows of before the repaint that is on its way: drawn with it, in one go. */
    private val past = java.io.ByteArrayOutputStream()

    fun start() {
        if (job?.isActive == true) return
        // An ask left over from an attach that failed was for the host's size of then.
        grow = null
        asked = null
        job = scope.launch { loop() }
    }

    /** Try again after a [TermState.Failed] (an agent whose terminal appears a moment later, an edited host). */
    fun retry() {
        if (_state.value !is TermState.Failed) return
        job = null
        _state.value = TermState.Attaching
        start()
    }

    fun stop() {
        _typing.value = false
        if (screen.output.reply === replier) screen.output.reply = null
        job?.cancel()
        job = null
        socket?.close()
        socket = null
    }

    private suspend fun loop() {
        var attempt = 0
        var streak = 0
        while (true) {
            var outcome = try {
                session { attempt = 0; streak = 0 }
            } catch (e: kotlinx.coroutines.CancellationException) {
                throw e
            } catch (e: javax.net.ssl.SSLPeerUnverifiedException) {
                // The host's certificate isn't the pinned one: waiting won't change that.
                _state.value = TermState.Failed(t("The host's certificate is not the one pinned for it")); return
            } catch (e: Exception) {
                // The relay refused this device's client token, or the pin doesn't match (PinnedTrust's
                // CertificateException, wrapped in an SSLHandshakeException): waiting won't change either.
                if (isFinalRouteFailure(e)) {
                    _state.value = TermState.Failed(if (relayRefusal(e) != null) t("{reason}. Pair with the host again.", "reason" to describeFailure(e)) else describeFailure(e)); return
                }
                if (e is ApiException && (e.refusedToken || e.code == com.connectrpc.Code.NOT_FOUND || e.code == com.connectrpc.Code.PERMISSION_DENIED || e.code == com.connectrpc.Code.FAILED_PRECONDITION)) {
                    _state.value = TermState.Failed(e.message ?: e.code.name.lowercase()); return
                }
                Outcome.Retry(describeFailure(e))
            }
            // It closed the stream itself, to ask for the height its view has: no drop.
            if (refit && outcome is Outcome.Retry) outcome = Outcome.Now
            // After a real drop the host's size may be another one: nothing is asked for on the old one, and it may be asked again.
            if (outcome is Outcome.Retry) { grow = null; asked = null }
            when (outcome) {
                is Outcome.Done -> return
                is Outcome.Failed -> { _state.value = TermState.Failed(outcome.message); return }
                // Reattach at once the first time; a host that keeps asking for it (slow, epoch, gap) without a
                // replay ever finishing gets the growing wait, so it is never a tight loop.
                Outcome.Now -> if (++streak > 1) delay(min(maxMs.toDouble(), baseMs * Math.pow(2.0, (streak - 2).toDouble())).toLong())
                is Outcome.Retry -> {
                    // A drop, not a request to reattach: what came before it isn't "consecutive immediate reattaches".
                    streak = 0
                    val wait = min(maxMs.toDouble(), baseMs * Math.pow(2.0, attempt.toDouble())).toLong()
                    attempt++
                    _state.value = TermState.Reconnecting(attempt, outcome.why)
                    delay(wait)
                }
            }
        }
    }

    private sealed interface Outcome {
        data object Done : Outcome
        data object Now : Outcome
        class Retry(val why: String) : Outcome
        class Failed(val message: String) : Outcome
    }

    private suspend fun session(onLive: () -> Unit): Outcome {
        if (!hostReady()) _state.value = TermState.WaitingForHost
        val client = api()
        if (_state.value == TermState.WaitingForHost) _state.value = TermState.Attaching
        _typing.value = false
        val path = if (login) client.openLoginTerminal(agentId, input || mayType) else if (shell) client.openShellTerminal(agentId, input || mayType) else client.openTerminal(agentId, input || mayType)
        val sock = client.connectTerminal(path)
        socket = sock
        try {
            val attach = Attach.newBuilder()
                .setMode(if (repaint || !haveScreen) AttachMode.ATTACH_MODE_REPAINT else AttachMode.ATTACH_MODE_EXACT)
                .setEpoch(epoch).setOffset(offset).setHistoryRows(HISTORY_ROWS) // size 0 unless the phone sizes this terminal, or asks it to grow
            refit = false
            sizeSent = if (size != null) size.invoke() else grow.also { grow = null }
            sizeSent?.let { (c, r) -> attach.setCols(c).setRows(r) }
            sock.send(TermFrame.newBuilder().setAttach(attach).build())
            for (ev in sock.events) {
                when (ev) {
                    is TermEvent.Frame -> handle(ev.frame, onLive)?.let { return it }
                    is TermEvent.Closed -> return when (ev.code) {
                        CloseCode.EXITED -> Outcome.Done.also { if (_state.value !is TermState.Exited) _state.value = TermState.Ended }
                        CloseCode.SLOW -> Outcome.Now
                        CloseCode.BAD_REQUEST -> Outcome.Failed(ev.reason.ifEmpty { t("the host refused the stream") })
                        else -> Outcome.Retry(ev.reason.ifEmpty { t("the host closed the stream") })
                    }
                    // A 401 on the upgrade can be a ticket that expired on a slow link: a retry with a fresh one, not the end.
                    // Any other refusal (403, 404) is the host's answer to this request, and the loop ends on it.
                    is TermEvent.Failed -> throw if (ev.cause is ApiException && ev.cause.code == com.connectrpc.Code.UNAUTHENTICATED) java.io.IOException(ev.cause.message ?: t("the host refused the ticket")) else ev.cause
                }
            }
            return Outcome.Retry(t("the stream ended"))
        } finally {
            sock.close()
            if (socket === sock) socket = null
            _typing.value = false
            if (screen.output.reply === replier) screen.output.reply = null
            granted = false
            inputRight = false
        }
    }

    /** One frame; non-null ends the session. */
    private suspend fun handle(f: TermFrame, onLive: () -> Unit): Outcome? {
        when (f.frameCase) {
            TermFrame.FrameCase.ATTACHED -> {
                val a = f.attached
                inputRight = a.input
                granted = input && a.input
                past.reset()
                val fresh = a.mode == AttachMode.ATTACH_MODE_REPAINT || a.mode == AttachMode.ATTACH_MODE_TAIL || a.reanchored || !haveScreen
                if (fresh) screen.reset(a.cols.toInt(), a.rows.toInt())
                else if (screen.cols != a.cols.toInt() || screen.rows != a.rows.toInt()) screen.reset(a.cols.toInt(), a.rows.toInt())
                haveScreen = true
                repaint = false // the host answered: what we hold now is what it sent
                epoch = a.epoch
                offset = a.offset
                _state.value = TermState.Attaching
            }
            TermFrame.FrameCase.HISTORY -> f.history.data.writeTo(past)
            TermFrame.FrameCase.SCREEN -> {
                // The mode preamble and the screen as bytes a terminal renders; live output continues from here.
                val s = f.screen
                // What came before goes first, then off the top: the repaint clears the screen.
                if (past.size() > 0) repeat(screen.rows - 1) { past.write(NEW_LINE) }
                s.data.writeTo(past)
                screen.write(past.toByteArray())
                past.reset()
                epoch = s.epoch
                offset = s.offset
            }
            TermFrame.FrameCase.RESIZED -> {
                // Somebody resized: the output from here on is in the new epoch and size, which the screen takes in place. (A host
                // that doesn't send this frame is found out by the epoch of its next output, below.)
                val r = f.resized
                epoch = r.epoch
                if (r.rows.toInt() < screen.rows) asked = null // shorter than it was: the view's next change may ask again
                screen.resize(r.cols.toInt(), r.rows.toInt())
            }
            TermFrame.FrameCase.OUTPUT -> {
                val o = f.output
                if (o.epoch != epoch) { repaint = true; return Outcome.Now } // somebody resized
                val data = o.data.toByteArray()
                when {
                    o.offset > offset -> { repaint = true; return Outcome.Now } // a gap: start over rather than draw garbage
                    o.offset + data.size <= offset -> {} // all of it is already on screen
                    else -> {
                        val skip = (offset - o.offset).toInt()
                        screen.write(if (skip == 0) data else data.copyOfRange(skip, data.size))
                        offset = o.offset + data.size
                    }
                }
                // Frames come in bursts: let the view draw between them.
                kotlinx.coroutines.yield()
            }
            TermFrame.FrameCase.REPLAY_DONE -> {
                _state.value = TermState.Live
                // Ready: the host drops input before it (what answered the replay's queries), and takes it after.
                if (granted) {
                    socket?.send(TermFrame.newBuilder().setReady(Ready.getDefaultInstance()).build())
                    _typing.value = true
                    if (answerQueries) screen.output.reply = replier
                }
                onLive()
                // It grew, or another window kept it as it is: the size goes again. Or it has room to grow into.
                if (size == null && (sizeSent != null || wantsRows())) return Outcome.Now
            }
            TermFrame.FrameCase.EXITED -> {
                _state.value = TermState.Exited(f.exited.exitCode, f.exited.signal)
                return Outcome.Done
            }
            else -> {}
        }
        return null
    }

}
