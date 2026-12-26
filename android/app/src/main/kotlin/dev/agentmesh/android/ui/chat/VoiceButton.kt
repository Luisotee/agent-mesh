package dev.agentmesh.android.ui.chat

import android.Manifest
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.lang.t
import com.connectrpc.ConnectException
import dev.agentmesh.android.net.ApiException
import dev.agentmesh.android.record.MicRecorder
import dev.agentmesh.android.record.RecordingHub
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.io.File
import dev.agentmesh.android.lang.languageLocale
import dev.agentmesh.android.lang.t
import java.text.DateFormat
import java.util.Date

private const val MAX_VOICE = 10 shl 20
private const val MAX_VOICE_MS = 15 * 60_000L

/**
 * The composer's mic: tap to record a voice message, tap again to stop; the host's transcription service turns it into text,
 * which [onText] puts in the box to edit and send. The audio is sent on and dropped, never kept by the host, and the file
 * here is deleted at once; a message that could not be written out stays in memory to be retried or thrown away. A recording (the host row's Record) holds the microphone, so the mic waits for it.
 */
@Composable
fun VoiceButton(
    runtime: HostRuntime, enabled: Boolean, onText: (String) -> Unit, onError: (String) -> Unit, modifier: Modifier = Modifier,
    /** The chat it dictates to: the host uses that agent's language, else its run's, else its dictation default. */
    agentId: String = "", runId: String = "",
    /** A language chosen for a chat not started yet (a draft), which has no agent to carry it. */
    language: String = "",
    /** What the box holds: a message waiting for a limit to end is not sent by itself once this has changed. */
    draft: () -> String,
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val recorder = remember { MicRecorder(context) }
    var phase by remember { mutableStateOf(VoicePhase.Idle) }
    var startedAt by remember { mutableLongStateOf(0L) }
    var now by remember { mutableLongStateOf(0L) }
    var failed by remember { mutableStateOf<Pair<String, ByteArray>?>(null) }
    var sending by remember { mutableStateOf<Job?>(null) }
    // When the services' limit ends, and what the box held when it was hit.
    var retryAt by remember { mutableStateOf<Pair<Long, String>?>(null) }
    DisposableEffect(Unit) { onDispose { recorder.cancel(); RecordingHub.voice.value = false } } // leaving the chat drops a message not sent

    fun begin() {
        onError("")
        try {
            recorder.start(File(context.cacheDir, "voice.${recorder.extension}"))
            startedAt = System.currentTimeMillis()
            now = startedAt
            failed = null
            phase = VoicePhase.Recording
            RecordingHub.voice.value = true
        } catch (e: Exception) {
            onError(t("The microphone could not be used: {error}", "error" to (e.message ?: e.javaClass.simpleName)))
        }
    }

    suspend fun send(name: String, bytes: ByteArray) {
        failed = null
        retryAt = null
        try {
            val text = runtime.connectedApi().transcribeAudio(name, bytes, language, agentId, runId).trim()
            if (text.isEmpty()) onError(t("No speech was heard.")) else onText(text)
            phase = VoicePhase.Idle
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            onError(say(e))
            failed = name to bytes
            val limit = ((e as? ApiException)?.cause as? ConnectException)?.metadata?.get("mesh-limited-by-service")?.firstOrNull()?.toLongOrNull() ?: 0L
            if (limit > 0) retryAt = System.currentTimeMillis() + limit * 1000 to draft()
            phase = VoicePhase.Failed
        }
    }

    fun finish() {
        val file = recorder.stop()
        RecordingHub.voice.value = false
        if (file == null) {
            phase = VoicePhase.Idle
            onError(t("Nothing was recorded."))
            return
        }
        startedAt = System.currentTimeMillis()
        now = startedAt
        phase = VoicePhase.Sending
        sending = scope.launch {
            val bytes = try {
                withContext(Dispatchers.IO) { file.readBytes() }
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                onError(say(e))
                phase = VoicePhase.Idle
                return@launch
            } finally {
                file.delete()
            }
            if (bytes.size > MAX_VOICE) {
                onError(t("That message is too long to send: keep it under 15 minutes."))
                phase = VoicePhase.Idle
                return@launch
            }
            send(file.name, bytes)
        }
    }

    fun retry() {
        val (name, bytes) = failed ?: return
        startedAt = System.currentTimeMillis()
        now = startedAt
        phase = VoicePhase.Sending
        sending = scope.launch { send(name, bytes) }
    }

    fun cancel() {
        sending?.cancel()
        recorder.cancel()
        RecordingHub.voice.value = false
        failed = null
        retryAt = null
        phase = VoicePhase.Idle
    }

    LaunchedEffect(retryAt) {
        val (at, held) = retryAt ?: return@LaunchedEffect
        delay(at - System.currentTimeMillis())
        if (draft() == held) retry() else retryAt = null
    }

    val permission = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) { granted ->
        if (granted) begin() else onError(t("The microphone is blocked: allow it for the app in the system settings."))
    }

    LaunchedEffect(phase) {
        while (phase == VoicePhase.Sending) {
            delay(500)
            now = System.currentTimeMillis()
        }
        if (phase != VoicePhase.Recording) return@LaunchedEffect
        while (System.currentTimeMillis() - startedAt < MAX_VOICE_MS) {
            delay(500)
            now = System.currentTimeMillis()
        }
        finish() // the longest message
    }

    when (phase) {
        VoicePhase.Recording -> Row(modifier, verticalAlignment = Alignment.CenterVertically) {
            TextButton(onClick = ::finish, Modifier.testTag("voice-stop").semantics { contentDescription = t("Stop the voice message") }) {
                Text("■ " + clock(now - startedAt), color = MaterialTheme.colorScheme.error)
            }
            IconButton(onClick = ::cancel, Modifier.size(48.dp).testTag("voice-cancel")) {
                Icon(dev.agentmesh.android.ui.Lucide.X, t("Throw the voice message away"), Modifier.size(16.dp))
            }
        }
        VoicePhase.Sending -> Row(modifier, verticalAlignment = Alignment.CenterVertically) {
            CircularProgressIndicator(Modifier.padding(end = 8.dp).size(20.dp).testTag("voice-sending"), strokeWidth = 2.dp)
            val waited = now - startedAt
            Text((if (waited >= 10_000) t("Still working: a speech model on your computer can take a minute.") else t("Transcribing…")) + if (waited >= 3000) " " + clock(waited) else "", style = MaterialTheme.typography.labelSmall)
            IconButton(onClick = ::cancel, Modifier.size(48.dp)) {
                Icon(dev.agentmesh.android.ui.Lucide.X, t("Stop writing it out"), Modifier.size(16.dp))
            }
        }
        VoicePhase.Failed -> Row(modifier, verticalAlignment = Alignment.CenterVertically) {
            TextButton(onClick = ::retry, enabled = enabled) { Text(t("Retry")) }
            retryAt?.let { (at, _) ->
                Text(t("Sends again at {time}", "time" to DateFormat.getTimeInstance(DateFormat.SHORT, languageLocale()).format(Date(at))), style = MaterialTheme.typography.labelSmall)
            }
            IconButton(onClick = ::cancel, Modifier.size(48.dp)) {
                Icon(dev.agentmesh.android.ui.Lucide.X, t("Throw the voice message away"), Modifier.size(16.dp))
            }
        }
        // At the composer's right, beside Send: always there, with text in the box or not.
        VoicePhase.Idle -> IconButton(
            onClick = {
                when {
                    RecordingHub.busy -> onError(t("A recording is running: it holds the microphone."))
                    context.checkSelfPermission(Manifest.permission.RECORD_AUDIO) == android.content.pm.PackageManager.PERMISSION_GRANTED -> begin()
                    else -> permission.launch(Manifest.permission.RECORD_AUDIO)
                }
            },
            enabled = enabled,
            modifier = modifier.testTag("voice"),
        ) {
            Icon(dev.agentmesh.android.ui.Lucide.Mic, t("Dictate"), Modifier.size(20.dp))
        }
    }
}

private enum class VoicePhase { Idle, Recording, Sending, Failed }

/** `12:34`, or `1:02:03` past an hour. */
fun clock(ms: Long): String {
    val s = (ms / 1000).coerceAtLeast(0)
    val h = s / 3600
    return if (h > 0) "%d:%02d:%02d".format(h, s / 60 % 60, s % 60) else "%02d:%02d".format(s / 60, s % 60)
}
