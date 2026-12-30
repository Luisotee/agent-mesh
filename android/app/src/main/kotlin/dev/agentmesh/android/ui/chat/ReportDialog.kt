package dev.agentmesh.android.ui.chat

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.net.REPORT_MAX_CHARS
import dev.agentmesh.android.net.sendReplyReport
import kotlinx.coroutines.launch

/** "Report this reply": shows exactly what will be sent, editable, and where it goes. */
@Composable
fun ReportDialog(reply: String, onDismiss: () -> Unit) {
    var text by rememberSaveable { mutableStateOf(reply.take(REPORT_MAX_CHARS)) }
    var sending by remember { mutableStateOf(false) }
    var sent by rememberSaveable { mutableStateOf(false) }
    var failed by remember { mutableStateOf(false) }
    val scope = rememberCoroutineScope()
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(t("Report this reply")) },
        text = {
            if (sent) Text(t("Report sent. Thank you."))
            else Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text(t("Only the text below is sent, to the agent-mesh maintainer, who keeps it for 30 days. Remove anything private first."), style = MaterialTheme.typography.bodySmall)
                OutlinedTextField(text, { text = it.take(REPORT_MAX_CHARS) }, Modifier.fillMaxWidth().heightIn(max = 280.dp).testTag("report-text"), enabled = !sending)
                if (failed) Text(t("The report was not sent. Check the connection and try again."), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            }
        },
        confirmButton = {
            if (sent) TextButton(onClick = onDismiss) { Text(t("Close")) }
            else TextButton(
                onClick = {
                    sending = true
                    failed = false
                    scope.launch {
                        if (sendReplyReport(text)) sent = true else failed = true
                        sending = false
                    }
                },
                enabled = !sending && text.isNotBlank(), modifier = Modifier.testTag("report-send"),
            ) { Text(t("Send report")) }
        },
        dismissButton = { if (!sent) TextButton(onClick = onDismiss) { Text(t("Cancel")) } },
    )
}
