package dev.agentmesh.android.ui.record

import android.Manifest
import android.content.pm.PackageManager
import android.os.Build
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.animation.core.RepeatMode
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.tween
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.record.AudioImport
import dev.agentmesh.android.record.RecState
import dev.agentmesh.android.record.RecordingHub
import dev.agentmesh.android.record.RecordingService
import dev.agentmesh.android.ui.chat.clock
import dev.agentmesh.android.ui.LocalReducedMotion
import dev.agentmesh.android.ui.collectAsStateWithLifecycleCompat
import kotlinx.coroutines.delay

/**
 * Record, on a host's row: a meeting, an interview or a note, by the microphone (Android lets an app record only the
 * microphone: put a call on speaker to record both sides). It is a "Record" pill with a waveform; while it runs it is a red
 * pill with a pulsing dot and the time (tap to stop) and a notification with a Stop button shows it; the host transcribes as it goes, and the finished recording opens an agent on the
 * transcript. The audio is deleted once it is transcribed.
 */
@Composable
fun RecordButton(hostId: String, hostName: String, enabled: Boolean) {
    val context = LocalContext.current
    val rec by RecordingHub.state.collectAsStateWithLifecycleCompat()
    val voice by RecordingHub.voice.collectAsStateWithLifecycleCompat()
    var asking by remember { mutableStateOf(false) }
    var title by remember { mutableStateOf("") }
    var now by remember { mutableLongStateOf(System.currentTimeMillis()) }
    val mine = rec.hostId == hostId
    LaunchedEffect(rec.phase) {
        while (rec.phase == RecState.Phase.Recording) {
            now = System.currentTimeMillis()
            delay(500)
        }
    }
    fun start() {
        RecordingService.start(context, hostId, title)
        title = ""
        asking = false
    }
    val picker = rememberLauncherForActivityResult(ActivityResultContracts.OpenDocument()) { uri ->
        asking = false
        if (uri != null) {
            if (!AudioImport.start(context, hostId, uri, title)) RecordingHub.update { it.copy(error = "Something else is using the recorder: try again in a moment.") }
            title = ""
        }
    }
    val permissions = rememberLauncherForActivityResult(ActivityResultContracts.RequestMultiplePermissions()) { granted ->
        // The microphone is needed; the notification (the indicator) is asked for with it, and a refusal of it only hides the indicator.
        // The map holds only what was asked: the microphone may have been granted before (the composer's mic), so read it, and start whatever the notification answer was.
        if (context.checkSelfPermission(Manifest.permission.RECORD_AUDIO) == PackageManager.PERMISSION_GRANTED) start() else asking = false
    }
    when {
        rec.phase == RecState.Phase.Recording && mine -> RecordPill(
            onClick = { RecordingService.stop(context) },
            tag = "record-stop", description = "Stop the recording", color = MaterialTheme.colorScheme.error,
        ) {
            PulsingDot(MaterialTheme.colorScheme.error)
            Text(clock(now - rec.startedAt), style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.error)
        }
        rec.phase == RecState.Phase.Finishing && mine ->
            Text(if (rec.importPercent >= 0) "Sending the file ${rec.importPercent}%" else "Sending…", Modifier.padding(horizontal = 8.dp).testTag("record-sending"), style = MaterialTheme.typography.labelMedium)
        else -> {
            val on = enabled && !RecordingHub.busy && !voice
            val tint = MaterialTheme.colorScheme.onSurface.copy(alpha = if (on) 1f else 0.38f)
            RecordPill(
                onClick = { asking = true }, enabled = on,
                tag = "record-$hostName", description = "Record a meeting or a note on $hostName", color = MaterialTheme.colorScheme.outline,
            ) {
                Waveform(tint)
                Text("Record", style = MaterialTheme.typography.labelLarge, color = tint)
            }
        }
    }
    if (asking) {
        AlertDialog(
            onDismissRequest = { asking = false },
            title = { Text("Record on $hostName") },
            text = {
                Column {
                    Text("The microphone is recorded in the background; an agent reads the transcript afterwards and the audio is deleted once it is transcribed. To record both sides of a call, put it on speaker.", style = MaterialTheme.typography.bodySmall)
                    OutlinedTextField(title, { title = it.take(120) }, Modifier.padding(top = 12.dp).testTag("record-title"), label = { Text("Title (optional)") }, singleLine = true)
                }
            },
            confirmButton = {
                TextButton(onClick = {
                    val mic = context.checkSelfPermission(Manifest.permission.RECORD_AUDIO) == PackageManager.PERMISSION_GRANTED
                    val note = Build.VERSION.SDK_INT < 33 || context.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) == PackageManager.PERMISSION_GRANTED
                    if (mic && note) start()
                    else permissions.launch(buildList { if (!mic) add(Manifest.permission.RECORD_AUDIO); if (!note) add(Manifest.permission.POST_NOTIFICATIONS) }.toTypedArray())
                }, Modifier.testTag("record-start")) { Text("Start") }
            },
            dismissButton = {
                Row {
                    TextButton(onClick = { picker.launch(arrayOf("audio/*", "video/mp4", "application/ogg")) }, Modifier.testTag("record-import")) { Text("Import a file") }
                    TextButton(onClick = { asking = false }) { Text("Cancel") }
                }
            },
        )
    }
    // What went wrong, or the gap a failed upload left, once the recording is over.
    val problem = if (rec.phase != RecState.Phase.Idle || !mine) "" else RecordingService.problemText(rec.error, rec.failed)
    if (problem.isNotEmpty()) {
        AlertDialog(
            onDismissRequest = { RecordingHub.clearError() },
            title = { Text("Recording") },
            text = { Text(problem) },
            confirmButton = { TextButton(onClick = { RecordingHub.clearError() }) { Text("OK") } },
        )
    }
}

/** The pill both states of the button share: a small outlined capsule with an icon and a word or a time. */
@Composable
private fun RecordPill(onClick: () -> Unit, tag: String, description: String, color: Color, enabled: Boolean = true, content: @Composable () -> Unit) {
    Surface(
        onClick = onClick, enabled = enabled, shape = CircleShape, color = Color.Transparent,
        border = BorderStroke(1.dp, color.copy(alpha = if (enabled) 1f else 0.38f)),
        modifier = Modifier.height(32.dp).testTag(tag).semantics { contentDescription = description },
    ) {
        Row(Modifier.padding(horizontal = 12.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) { content() }
    }
}

/** A small waveform of five bars (the icon core of Material Icons has no audio icon), drawn with boxes so it needs no new dependency. */
@Composable
private fun Waveform(color: Color) {
    val heights = listOf(6, 12, 16, 10, 6)
    Row(Modifier.height(16.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(2.dp)) {
        heights.forEach { Box(Modifier.width(2.dp).height(it.dp).background(color, CircleShape)) }
    }
}

/** The red dot of a running recording, pulsing unless the user asked for no motion. */
@Composable
private fun PulsingDot(color: Color) {
    val still = LocalReducedMotion.current
    val a = if (still) 1f else rememberInfiniteTransition(label = "rec-dot").animateFloat(1f, 0.3f, infiniteRepeatable(tween(800), RepeatMode.Reverse), label = "rec-dot-alpha").value
    Box(Modifier.size(8.dp).alpha(a).background(color, CircleShape))
}
