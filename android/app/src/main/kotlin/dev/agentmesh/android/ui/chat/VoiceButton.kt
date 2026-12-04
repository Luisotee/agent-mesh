package dev.agentmesh.android.ui.chat

import android.Manifest
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.size
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Close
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
import dev.agentmesh.android.record.MicRecorder
import dev.agentmesh.android.record.RecordingHub
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.io.File

private const val MAX_VOICE = 10 shl 20
private const val MAX_VOICE_MS = 15 * 60_000L

/**
 * The composer's mic: tap to record a voice message, tap again to stop; the host's transcription service turns it into text,
 * which [onText] puts in the box to edit and send. The audio is sent on and dropped, never kept by the host, and the file
 * here is deleted at once. A recording (the host row's Record) holds the microphone, so the mic waits for it.
 */
@Composable
fun VoiceButton(
    runtime: HostRuntime, enabled: Boolean, onText: (String) -> Unit, onError: (String) -> Unit, modifier: Modifier = Modifier, yieldToSend: Boolean = false,
    /** The chat it dictates to: the host uses that agent's language, else its run's, else its dictation default. */
    agentId: String = "", runId: String = "",
    /** A language chosen for a chat not started yet (a draft), which has no agent to carry it. */
    language: String = "",
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val recorder = remember { MicRecorder(context) }
    var phase by remember { mutableStateOf(VoicePhase.Idle) }
    var startedAt by remember { mutableLongStateOf(0L) }
    var now by remember { mutableLongStateOf(0L) }
    DisposableEffect(Unit) { onDispose { recorder.cancel(); RecordingHub.voice.value = false } } // leaving the chat drops a message not sent

    fun begin() {
        try {
            recorder.start(File(context.cacheDir, "voice.${recorder.extension}"))
            startedAt = System.currentTimeMillis()
            now = startedAt
            phase = VoicePhase.Recording
            RecordingHub.voice.value = true
        } catch (e: Exception) {
            onError("The microphone could not be used: ${e.message ?: e.javaClass.simpleName}")
        }
    }

    fun finish() {
        val file = recorder.stop()
        RecordingHub.voice.value = false
        if (file == null) {
            phase = VoicePhase.Idle
            onError("Nothing was recorded.")
            return
        }
        phase = VoicePhase.Sending
        scope.launch {
            try {
                val bytes = withContext(Dispatchers.IO) { file.readBytes() }
                require(bytes.size <= MAX_VOICE) { "That message is too long to send: keep it under 15 minutes." }
                val text = runtime.connectedApi().transcribeAudio(file.name, bytes, language, agentId, runId).trim()
                if (text.isEmpty()) onError("No speech was heard.") else onText(text)
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                onError(say(e))
            } finally {
                file.delete()
                phase = VoicePhase.Idle
            }
        }
    }

    fun cancel() {
        recorder.cancel()
        RecordingHub.voice.value = false
        phase = VoicePhase.Idle
    }

    val permission = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) { granted ->
        if (granted) begin() else onError("The microphone is blocked: allow it for the app in the system settings.")
    }

    LaunchedEffect(phase) {
        if (phase != VoicePhase.Recording) return@LaunchedEffect
        while (System.currentTimeMillis() - startedAt < MAX_VOICE_MS) {
            delay(500)
            now = System.currentTimeMillis()
        }
        finish() // the longest message
    }

    when (phase) {
        VoicePhase.Recording -> Row(modifier, verticalAlignment = Alignment.CenterVertically) {
            TextButton(onClick = ::finish, Modifier.testTag("voice-stop").semantics { contentDescription = "Stop the voice message" }) {
                Text("■ " + clock(now - startedAt), color = MaterialTheme.colorScheme.error)
            }
            IconButton(onClick = ::cancel, Modifier.size(32.dp).testTag("voice-cancel")) {
                Icon(Icons.Default.Close, "Throw the voice message away", Modifier.size(16.dp))
            }
        }
        VoicePhase.Sending -> CircularProgressIndicator(modifier.size(20.dp).testTag("voice-sending"), strokeWidth = 2.dp)
        // At the composer's right, where Send is once there is something to send: idle, the mic then gives the place up (it stays composed, so a message being recorded or written out is never lost).
        VoicePhase.Idle -> if (!yieldToSend) IconButton(
            onClick = {
                when {
                    RecordingHub.busy -> onError("A recording is running: it holds the microphone.")
                    context.checkSelfPermission(Manifest.permission.RECORD_AUDIO) == android.content.pm.PackageManager.PERMISSION_GRANTED -> begin()
                    else -> permission.launch(Manifest.permission.RECORD_AUDIO)
                }
            },
            enabled = enabled,
            modifier = modifier.testTag("voice"),
        ) {
            Text("🎤", Modifier.semantics { contentDescription = "Record a voice message" })
        }
    }
}

private enum class VoicePhase { Idle, Recording, Sending }

/** `12:34`, or `1:02:03` past an hour. */
fun clock(ms: Long): String {
    val s = (ms / 1000).coerceAtLeast(0)
    val h = s / 3600
    return if (h > 0) "%d:%02d:%02d".format(h, s / 60 % 60, s % 60) else "%02d:%02d".format(s / 60, s % 60)
}
