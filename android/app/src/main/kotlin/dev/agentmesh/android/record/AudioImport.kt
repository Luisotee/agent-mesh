package dev.agentmesh.android.record

import android.content.ContentResolver
import android.net.Uri
import android.provider.OpenableColumns
import android.content.Context
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.MeshApp
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.net.ApiException
import dev.agentmesh.gen.agentmesh.v1.RecordingTrack
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.launch
import kotlinx.coroutines.delay
import kotlinx.coroutines.withContext
import java.io.IOException
import java.io.InputStream

/**
 * Sends an audio file the user already has (a meeting recorded elsewhere) through the same pipeline as a recording: the host
 * assembles it from chunks, cuts it into ten-minute segments (it needs ffmpeg for a file over 10 MB or one the transcription
 * service does not read, and says so when it lacks it), transcribes them and opens an agent on the transcript. The app cuts
 * nothing: Android has no decoder for arbitrary audio that would not cost more than it is worth, and the host has ffmpeg or says it
 * has not. The file is read in chunks, never whole, so a long meeting does not fill the phone's memory.
 */
object AudioImport {
    private const val CHUNK = 8 shl 20

    /** Not tied to a screen: a file takes a while, and closing the drawer must not drop it. The state is [RecordingHub]'s, as a recording's is. */
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)

    /** Starts sending [uri] to the host of [hostId]; false when something already holds the microphone's place (a recording or another import). */
    fun start(context: Context, hostId: String, uri: Uri, title: String): Boolean {
        if (RecordingHub.busy) return false
        val container = (context.applicationContext as MeshApp).container
        val runtime = container.runtimes.value[hostId] ?: return false
        RecordingHub.update { RecState(RecState.Phase.Finishing, hostId, System.currentTimeMillis(), importPercent = 0) }
        scope.launch {
            var error = ""
            try {
                import(runtime, context.contentResolver, uri, title) { sent, total ->
                    RecordingHub.update { it.copy(importPercent = if (total > 0) (sent * 100 / total).toInt().coerceIn(0, 99) else 0) }
                }
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                error = t("The audio file could not be imported: {why}", "why" to say(e))
            } finally {
                RecordingHub.end(error)
                if (error.isNotEmpty()) container.notifier.showRecordingProblem(hostId, error)
                else container.notifier.showInfo(hostId, t("Audio file sent"), t("An agent opens on its transcript shortly."))
            }
        }
        return true
    }

    /** The file's name and size as its provider says (the size may be unknown, -1). */
    fun describe(resolver: ContentResolver, uri: Uri): Pair<String, Long> {
        resolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE), null, null, null)?.use { c ->
            if (c.moveToFirst()) return (c.getString(0) ?: "audio") to (if (c.isNull(1)) -1L else c.getLong(1))
        }
        return "audio" to -1L
    }

    /** Reads up to [CHUNK] bytes (fewer only at the end of the file). */
    private fun InputStream.readChunk(): ByteArray {
        val buf = ByteArray(CHUNK)
        var n = 0
        while (n < CHUNK) {
            val r = read(buf, n, CHUNK - n)
            if (r < 0) break
            n += r
        }
        return if (n == CHUNK) buf else buf.copyOf(n)
    }

    suspend fun import(runtime: HostRuntime, resolver: ContentResolver, uri: Uri, title: String, onProgress: (sent: Long, total: Long) -> Unit) {
        val (name, size) = describe(resolver, uri)
        val api = runtime.connectedApi()
        val id = api.startRecording(title.trim().ifEmpty { name.substringBeforeLast('.') }, listOf(RecordingTrack.RECORDING_TRACK_MIXED))
        try {
            val stream = withContext(Dispatchers.IO) { resolver.openInputStream(uri) } ?: throw IOException(t("That file could not be opened."))
            stream.use { input ->
                var offset = 0L
                var current = withContext(Dispatchers.IO) { input.readChunk() }
                if (current.isEmpty()) throw IOException(t("That file is empty."))
                while (true) {
                    // Read ahead one chunk: the one that has nothing after it is the last, which the host needs to know.
                    val next = withContext(Dispatchers.IO) { input.readChunk() }
                    val last = next.isEmpty()
                    var attempt = 0
                    while (true) {
                        try {
                            runtime.connectedApi().addRecordingFile(id, RecordingTrack.RECORDING_TRACK_MIXED, name, offset, current, last)
                            break
                        } catch (e: CancellationException) {
                            throw e
                        } catch (e: ApiException) {
                            throw e // the host's own refusal (it needs ffmpeg, say): shown whole, never retried
                        } catch (e: Exception) {
                            if (++attempt > 3) throw e
                            delay(1_000L shl attempt)
                        }
                    }
                    offset += current.size
                    onProgress(offset, size)
                    if (last) break
                    current = next
                }
            }
            // The host cuts a long file in the background and refuses to finish until it is done: ask again for up to ten minutes.
            var tries = 0
            while (true) {
                try {
                    runtime.connectedApi().finishRecording(id)
                    return
                } catch (e: CancellationException) {
                    throw e
                } catch (e: ApiException) {
                    if (!(e.message.orEmpty().contains("still cutting")) || ++tries > 200) throw e
                    delay(3_000)
                }
            }
        } catch (e: Exception) {
            runCatching { runtime.connectedApi().discardRecording(id) }
            throw e
        }
    }
}
