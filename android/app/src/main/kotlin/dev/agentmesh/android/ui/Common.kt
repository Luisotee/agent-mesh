package dev.agentmesh.android.ui

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.size
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.net.Route
import dev.agentmesh.android.lang.languageLocale
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.net.isTailnetUrl
import dev.agentmesh.android.store.ConnState
import java.text.DateFormat
import java.util.Date

/** What the connection is doing, in a sentence. */
fun connSentence(c: ConnState, nowMs: Long = System.currentTimeMillis()): String = when (c) {
    ConnState.Connecting -> t("Connecting…")
    is ConnState.Ready -> t("Connected")
    is ConnState.Reconnecting -> {
        val s = ((c.retryAtMs - nowMs) / 1000).coerceAtLeast(0)
        if (s > 0) t("Offline: {reason}. Retrying in {seconds} s", "reason" to c.error, "seconds" to s)
        else t("Offline: {reason}. Retrying", "reason" to c.error)
    }
    is ConnState.Stopped -> when (c.reason) {
        ConnState.Reason.Auth -> t("The host refused this device's token")
        ConnState.Reason.Incompatible -> t("Incompatible: {message}", "message" to c.message)
        ConnState.Reason.Config, ConnState.Reason.Pin -> c.message
    }
}

fun routeLabel(r: Route): String = when (r) {
    is Route.Direct -> if (isTailnetUrl(r.url)) t("tailnet {address}", "address" to r.url) else r.url
    is Route.Relay -> t("relay {address}", "address" to r.relayTcp)
}

fun clock(ms: Long): String = DateFormat.getTimeInstance(DateFormat.MEDIUM, languageLocale()).format(Date(ms))

@Composable
fun ConnDot(c: ConnState, modifier: Modifier = Modifier) {
    val colors = stateColors
    val color: Color = when (c) {
        is ConnState.Ready -> colors.done
        ConnState.Connecting -> colors.working
        is ConnState.Reconnecting -> colors.needs
        is ConnState.Stopped -> colors.failed
    }
    androidx.compose.foundation.layout.Box(modifier.size(10.dp).clip(CircleShape).background(color))
}

@Composable
fun SectionHeader(text: String, modifier: Modifier = Modifier, trailing: @Composable (() -> Unit)? = null) {
    Row(modifier.fillMaxWidth().padding(start = 20.dp, end = 20.dp, top = 18.dp, bottom = 6.dp), verticalAlignment = Alignment.CenterVertically) {
        Text(text, style = MaterialTheme.typography.titleSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, modifier = Modifier.weight(1f))
        trailing?.invoke()
    }
}

@Composable
fun KeyValue(key: String, value: String, mono: Boolean = false) {
    if (value.isEmpty()) return
    Column(Modifier.fillMaxWidth().padding(horizontal = 20.dp, vertical = 6.dp)) {
        Text(key, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        Text(value, style = if (mono) MonoSmall else MaterialTheme.typography.bodyLarge)
    }
}

/** The time now in ms, ticking every second while [active]: a "retrying in N s" that counts down. */
@Composable
fun rememberNowMs(active: Boolean): Long {
    val now = androidx.compose.runtime.remember { androidx.compose.runtime.mutableLongStateOf(System.currentTimeMillis()) }
    androidx.compose.runtime.LaunchedEffect(active) {
        while (active) { now.longValue = System.currentTimeMillis(); kotlinx.coroutines.delay(1_000) }
    }
    return now.longValue
}

/** Puts [text] on the clipboard, and says so: Android 13 and later show their own confirmation, earlier ones show nothing. */
fun copyToClipboard(context: android.content.Context, text: String, label: String = t("text")) {
    (context.getSystemService(android.content.Context.CLIPBOARD_SERVICE) as android.content.ClipboardManager).setPrimaryClip(android.content.ClipData.newPlainText(label, text))
    if (android.os.Build.VERSION.SDK_INT < android.os.Build.VERSION_CODES.TIRAMISU) android.widget.Toast.makeText(context, t("Copied the {what}", "what" to label), android.widget.Toast.LENGTH_SHORT).show()
}

/** The title at the head of a bottom sheet. */
@Composable
fun SheetTitle(text: String, modifier: Modifier = Modifier) = Text(text, modifier, style = MaterialTheme.typography.headlineSmall)
