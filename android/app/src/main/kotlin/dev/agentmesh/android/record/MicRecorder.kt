package dev.agentmesh.android.record

import android.content.Context
import android.media.MediaRecorder
import android.os.Build
import java.io.File

/**
 * The microphone into one file, with the platform's own recorder (the encoder runs in the media stack, not in our process:
 * the lightest way on Android). 16 kHz mono: OGG/Opus at 24 kbit/s from Android 10, else MPEG-4/AAC at 32 kbit/s (about 11
 * to 14 MB an hour). Android lets an app record only the microphone, never the other side of a call.
 */
class MicRecorder(private val context: Context) {
    private var recorder: MediaRecorder? = null
    private var file: File? = null

    /** The extension of what [start] writes. */
    val extension: String get() = if (Build.VERSION.SDK_INT >= 29) "ogg" else "m4a"

    /** Starts recording into [into]; throws when the microphone is refused or busy (a call, another app). */
    fun start(into: File) {
        val r = if (Build.VERSION.SDK_INT >= 31) MediaRecorder(context) else @Suppress("DEPRECATION") MediaRecorder()
        try {
            r.setAudioSource(MediaRecorder.AudioSource.MIC)
            if (Build.VERSION.SDK_INT >= 29) {
                r.setOutputFormat(MediaRecorder.OutputFormat.OGG)
                r.setAudioEncoder(MediaRecorder.AudioEncoder.OPUS)
                r.setAudioEncodingBitRate(24_000)
            } else {
                r.setOutputFormat(MediaRecorder.OutputFormat.MPEG_4)
                r.setAudioEncoder(MediaRecorder.AudioEncoder.AAC)
                r.setAudioEncodingBitRate(32_000)
            }
            r.setAudioSamplingRate(16_000)
            r.setAudioChannels(1)
            r.setOutputFile(into.absolutePath)
            r.prepare()
            r.start()
        } catch (e: Exception) {
            runCatching { r.release() }
            into.delete()
            throw e
        }
        recorder = r
        file = into
    }

    /** Ends the recording and returns its file, or null when nothing usable was recorded (stopped at once). */
    fun stop(): File? {
        val r = recorder ?: return null
        val f = file
        recorder = null
        file = null
        val ok = runCatching { r.stop() }.isSuccess // stop() throws when nothing was captured yet
        runCatching { r.release() }
        if (!ok || f == null || f.length() == 0L) {
            f?.delete()
            return null
        }
        return f
    }

    /** Ends it and drops the audio. */
    fun cancel() {
        stop()?.delete()
    }
}
