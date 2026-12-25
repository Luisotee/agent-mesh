package dev.agentmesh.android.record

import android.app.Notification
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.IBinder
import androidx.core.app.NotificationCompat
import androidx.core.app.ServiceCompat
import dev.agentmesh.android.MainActivity
import dev.agentmesh.android.MeshApp
import dev.agentmesh.android.R
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tn
import dev.agentmesh.android.notify.Notifier
import dev.agentmesh.gen.agentmesh.v1.RecordingTrack
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import java.io.File

/**
 * A recording of a meeting or a note: the microphone, in segments of ten minutes sent to the host as they close (the host
 * transcribes each and deletes its audio, and opens an agent on the transcript when the recording is finished). It runs as a
 * foreground service of type `microphone`, so it keeps capturing with the screen off; its notification, with the time and a
 * Stop button, is the visible indicator (Android also shows its own microphone dot).
 *
 * A segment is a file in the app's cache until the host has it: a dropped connection retries (the segment waits here, the
 * recording goes on) and the file is deleted once sent, or when the recording ends.
 */
class RecordingService : Service() {
    private val scope = CoroutineScope(Dispatchers.Main.immediate + SupervisorJob())
    private var job: Job? = null
    private val stopSignal = Channel<Unit>(Channel.CONFLATED)

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (intent?.action == ACTION_STOP) {
            if (job?.isActive == true) stopSignal.trySend(Unit) else stopSelf() // a Stop with nothing recording must not leave an idle service
            return START_NOT_STICKY
        }
        if (job?.isActive == true) return START_NOT_STICKY
        val hostId = intent?.getStringExtra(EXTRA_HOST)
        if (hostId == null) {
            stopSelf()
            return START_NOT_STICKY
        }
        val title = intent.getStringExtra(EXTRA_TITLE).orEmpty()
        val startedAt = System.currentTimeMillis()
        try {
            ServiceCompat.startForeground(this, ID, notification(this, startedAt, finishing = false), ServiceInfo.FOREGROUND_SERVICE_TYPE_MICROPHONE)
        } catch (e: Exception) { // the microphone permission revoked since the tap, or the system refusing a start from the background
            RecordingHub.end(t("The recording could not start: {why}", "why" to say(e)))
            stopSelf()
            return START_NOT_STICKY
        }
        RecordingHub.update { RecState(RecState.Phase.Recording, hostId, startedAt) } // from the tap, so a second tap finds it busy
        job = scope.launch {
            try {
                record(hostId, title, startedAt)
            } finally {
                ServiceCompat.stopForeground(this@RecordingService, ServiceCompat.STOP_FOREGROUND_REMOVE)
                stopSelf()
            }
        }
        return START_NOT_STICKY
    }

    override fun onDestroy() {
        scope.coroutineContext[Job]?.cancel()
        super.onDestroy()
    }

    private class Segment(val index: Int, val startMs: Long, val file: File)

    private suspend fun record(hostId: String, title: String, startedAt: Long) {
        val runtime = (application as MeshApp).container.runtimes.value[hostId]
        if (runtime == null) {
            RecordingHub.end(t("That host is gone."))
            return
        }
        val api = try { runtime.awaitApi() } catch (e: CancellationException) { throw e } catch (e: Exception) {
            RecordingHub.end(say(e).ifEmpty { t("Not connected to the host.") })
            return
        }
        val id = try { api.startRecording(title.trim(), listOf(RecordingTrack.RECORDING_TRACK_MIC)) } catch (e: CancellationException) { throw e } catch (e: Exception) {
            RecordingHub.end(say(e).ifEmpty { t("The host refused the recording.") })
            return
        }
        RecordingHub.update { RecState(RecState.Phase.Recording, hostId, startedAt) }
        val dir = File(cacheDir, "recordings/$id").apply { mkdirs() }
        val closing = java.util.concurrent.atomic.AtomicBoolean(false)
        val uploads = Channel<Segment>(Channel.UNLIMITED)
        val uploader = scope.launch {
            for (s in uploads) {
                val ok = upload(runtime, id, s) { closing.get() }
                RecordingHub.update { it.copy(pending = it.pending - 1, failed = it.failed + if (ok) 0 else 1) }
            }
        }
        val mic = MicRecorder(this)
        var index = 0
        var sent = 0 // segments with audio
        var error = ""
        try {
            var last = false
            while (!last) {
                val file = File(dir, "seg-$index.${mic.extension}")
                val segStart = System.currentTimeMillis() - startedAt
                try {
                    withContext(Dispatchers.Default) { mic.start(file) } // off the main thread: start and stop take a moment
                } catch (e: CancellationException) {
                    throw e
                } catch (e: Exception) {
                    error = t("The microphone could not be used: {why}", "why" to say(e))
                    break
                }
                // The segment ends at ten minutes (the next starts at once) or at Stop.
                last = withTimeoutOrNull(SEGMENT_MS) { stopSignal.receive() } != null
                val done = withContext(Dispatchers.Default) { mic.stop() }
                if (done != null) {
                    sent++
                    RecordingHub.update { it.copy(pending = it.pending + 1) }
                    uploads.send(Segment(index, segStart, done))
                }
                index++
            }
        } finally {
            mic.cancel()
            withContext(kotlinx.coroutines.NonCancellable) {
                closing.set(true)
                RecordingHub.update { it.copy(phase = RecState.Phase.Finishing) }
                getSystemService(android.app.NotificationManager::class.java).notify(ID, notification(this@RecordingService, startedAt, finishing = true))
                uploads.close()
                // Waiting for a connection that does not come must not hold the notification for ever: three minutes, then what is
                // left is given up (the host's transcript has a gap there).
                if (withTimeoutOrNull(3 * 60_000L) { uploader.join() } == null) {
                    uploader.cancel()
                    val left = RecordingHub.state.value.pending
                    RecordingHub.update { it.copy(pending = 0, failed = it.failed + left) }
                    if (error.isEmpty()) error = tn("Not connected to the host: {n} part of the recording could not be sent.", "Not connected to the host: {n} parts of the recording could not be sent.", left)
                }
                try {
                    // Nothing was captured (the microphone refused, or Stop at once): there is nothing to transcribe, so the host forgets it.
                    if (sent == 0) api.discardRecording(id) else api.finishRecording(id)
                } catch (e: Exception) {
                    if (error.isEmpty()) error = t("The recording was sent but the host did not finish it: {why}. Finish it from the host's recordings.", "why" to say(e))
                }
                dir.deleteRecursively()
                val failedParts = RecordingHub.state.value.failed
                RecordingHub.end(error, failedParts)
                // The dialog is only on screen while the app is open at the host's row: a notification keeps the whole reason until read.
                val problem = problemText(error, failedParts)
                if (problem.isNotEmpty()) (application as MeshApp).container.notifier.showRecordingProblem(hostId, problem)
            }
        }
    }

    /** Sends one segment, retrying with a growing wait; true when the host has it. The file goes either way once the recording ends. */
    private suspend fun upload(runtime: dev.agentmesh.android.HostRuntime, id: String, s: Segment, closing: () -> Boolean): Boolean {
        val bytes = withContext(Dispatchers.IO) { s.file.readBytes() }
        // While the recording goes on a segment waits for the host as long as it takes (the file is safe on disk; the host keys
        // a segment by its number, so a retry after a lost answer replaces, never duplicates). Once the user has stopped there are two
        // more tries, so Stop never waits on a host that is gone.
        var attempt = 0
        var afterClose = 0
        while (true) {
            try {
                runtime.awaitApi().addRecordingSegment(id, RecordingTrack.RECORDING_TRACK_MIC, s.index, s.startMs, s.file.name, bytes)
                s.file.delete()
                return true
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                if (closing() && ++afterClose >= 2) return false
                delay(minOf(30_000L, 1_000L shl minOf(attempt++, 5)))
            }
        }
    }

    companion object {
        private const val ID = 2
        const val ACTION_STOP = "dev.agentmesh.android.RECORDING_STOP"
        const val EXTRA_HOST = "host"
        const val EXTRA_TITLE = "title"
        private const val SEGMENT_MS = 10 * 60_000L

        /** What went wrong with a recording, whole, for the dialog and the notification; empty when nothing did. */
        fun problemText(error: String, failedParts: Int): String = when {
            error.isNotEmpty() -> error
            failedParts > 0 -> tn("{n} part of the recording could not be sent: its transcript has a gap there.", "{n} parts of the recording could not be sent: its transcript has a gap there.", failedParts)
            else -> ""
        }

        private fun notification(context: Context, startedAt: Long, finishing: Boolean): Notification {
            val stop = PendingIntent.getService(
                context, 0, Intent(context, RecordingService::class.java).setAction(ACTION_STOP), PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
            )
            return NotificationCompat.Builder(context, Notifier.CH_RECORDING)
                .setSmallIcon(R.drawable.ic_stat_mesh)
                .setContentTitle(if (finishing) t("Sending the recording…") else t("Recording"))
                .setOngoing(true).setSilent(true)
                .setWhen(startedAt).setUsesChronometer(!finishing).setShowWhen(!finishing)
                .setCategory(NotificationCompat.CATEGORY_SERVICE)
                .setContentIntent(PendingIntent.getActivity(context, 0, Intent(context, MainActivity::class.java), PendingIntent.FLAG_IMMUTABLE))
                .apply { if (!finishing) addAction(0, t("Stop"), stop) }
                .build()
        }

        /** Start it from the foreground (Android refuses a background start of a microphone service), after the microphone permission is granted. */
        fun start(context: Context, hostId: String, title: String) =
            context.startForegroundService(Intent(context, RecordingService::class.java).putExtra(EXTRA_HOST, hostId).putExtra(EXTRA_TITLE, title))

        /** Ask a running recording to stop and send what it has. */
        fun stop(context: Context) = context.startService(Intent(context, RecordingService::class.java).setAction(ACTION_STOP))
    }
}
