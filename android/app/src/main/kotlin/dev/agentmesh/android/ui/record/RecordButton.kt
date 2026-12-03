package dev.agentmesh.android.ui.record

import android.Manifest
import android.content.pm.PackageManager
import android.os.Build
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.record.RecState
import dev.agentmesh.android.record.RecordingHub
import dev.agentmesh.android.record.RecordingService
import dev.agentmesh.android.ui.chat.clock
import dev.agentmesh.android.ui.collectAsStateWithLifecycleCompat
import kotlinx.coroutines.delay

/**
 * Record, on a host's row: a meeting, an interview or a note, by the microphone (Android lets an app record only the
 * microphone: put a call on speaker to record both sides). While it runs the button is a red time (tap to stop) and a
 * notification with a Stop button shows it; the host transcribes as it goes, and the finished recording opens an agent on the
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
    val permissions = rememberLauncherForActivityResult(ActivityResultContracts.RequestMultiplePermissions()) { granted ->
        // The microphone is needed; the notification (the indicator) is asked for with it, and a refusal of it only hides the indicator.
        // The map holds only what was asked: the microphone may have been granted before (the composer's mic), so read it, and start whatever the notification answer was.
        if (context.checkSelfPermission(Manifest.permission.RECORD_AUDIO) == PackageManager.PERMISSION_GRANTED) start() else asking = false
    }
    when {
        rec.phase == RecState.Phase.Recording && mine -> TextButton(
            onClick = { RecordingService.stop(context) },
            Modifier.testTag("record-stop").semantics { contentDescription = "Stop the recording" },
        ) { Text("● " + clock(now - rec.startedAt), color = MaterialTheme.colorScheme.error) }
        rec.phase == RecState.Phase.Finishing && mine -> Text("Sending…", Modifier.padding(horizontal = 8.dp), style = MaterialTheme.typography.labelMedium)
        else -> IconButton(onClick = { asking = true }, enabled = enabled && !RecordingHub.busy && !voice, modifier = Modifier.size(36.dp).testTag("record-$hostName")) {
            Text("⏺", Modifier.semantics { contentDescription = "Record a meeting or a note on $hostName" }, color = MaterialTheme.colorScheme.error)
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
            dismissButton = { TextButton(onClick = { asking = false }) { Text("Cancel") } },
        )
    }
    // What went wrong, or the gap a failed upload left, once the recording is over.
    val problem = when {
        rec.phase != RecState.Phase.Idle || !mine -> ""
        rec.error.isNotEmpty() -> rec.error
        rec.failed > 0 -> "${rec.failed} part${if (rec.failed == 1) "" else "s"} of the recording could not be sent: its transcript has a gap there."
        else -> ""
    }
    if (problem.isNotEmpty()) {
        AlertDialog(
            onDismissRequest = { RecordingHub.clearError() },
            title = { Text("Recording") },
            text = { Text(problem) },
            confirmButton = { TextButton(onClick = { RecordingHub.clearError() }) { Text("OK") } },
        )
    }
}
