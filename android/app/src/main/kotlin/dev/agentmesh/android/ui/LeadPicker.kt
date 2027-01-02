package dev.agentmesh.android.ui

import android.widget.Toast
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.leadChoices
import dev.agentmesh.android.derive.placeName
import dev.agentmesh.android.derive.shortName
import dev.agentmesh.android.derive.statusSentence
import dev.agentmesh.android.derive.whoOf
import dev.agentmesh.gen.agentmesh.v1.Agent
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch
import dev.agentmesh.android.lang.t

/** Picks the lead a run goes to: a tap moves it, and "Give back" in the run's menu reverses it (the desktop's `HandOverDialog`). */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun LeadPicker(runtime: HostRuntime, runId: String, title: String, onDone: (succeeded: Boolean) -> Unit) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    var query by remember { mutableStateOf("") }
    var busy by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf("") }
    val scope = rememberCoroutineScope()
    val context = LocalContext.current
    val words = query.lowercase().split(' ').filter { it.isNotBlank() }
    val shown = leadChoices(state.runs, state.agents, runId).filter { a ->
        val text = "${a.name} ${state.runs[a.runId]?.title.orEmpty()} ${a.repo}".lowercase()
        words.all { it in text }
    }
    fun pick(a: Agent) {
        if (busy) return
        busy = true
        error = ""
        scope.launch {
            try {
                val notes = runtime.connectedApi().handOverRun(runId, to = a.id)
                if (notes.isNotEmpty()) Toast.makeText(context, notes.joinToString(" "), Toast.LENGTH_LONG).show()
                onDone(true)
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                error = say(e)
            } finally {
                busy = false
            }
        }
    }
    ModalBottomSheet(onDismissRequest = { if (!busy) onDone(false) }) {
        Column(Modifier.fillMaxWidth().navigationBarsPadding().testTag("lead-picker")) {
            Text(t("Hand over {title}", "title" to title), Modifier.padding(horizontal = 20.dp), style = MaterialTheme.typography.titleMedium)
            Text(
                t("The lead you pick takes the run's agents and open work, and they keep running. You can give it back from the run's menu."),
                Modifier.padding(horizontal = 20.dp, vertical = 4.dp), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            OutlinedTextField(query, { query = it }, Modifier.fillMaxWidth().padding(horizontal = 20.dp, vertical = 8.dp).testTag("lead-search"), singleLine = true, placeholder = { Text(t("Find a lead")) })
            LazyColumn(Modifier.fillMaxWidth().padding(bottom = 8.dp)) {
                items(shown, key = { it.id }) { a ->
                    Row(
                        Modifier.fillMaxWidth().clickable(enabled = !busy) { pick(a) }.padding(horizontal = 20.dp, vertical = 10.dp).testTag("lead-pick-${a.id}"),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        StateIcon(a.state, a.exitCode, a.stateDetail, statusSentence(a, state.agentWaits[a.id], 0, whoOf(state.agentWaits[a.id], state.agents, state.runs)))
                        Column(Modifier.padding(start = 12.dp).weight(1f)) {
                            Text(state.runs[a.runId]?.title.orEmpty().ifEmpty { shortName(a) }, maxLines = 1, overflow = TextOverflow.Ellipsis)
                            Text(state.placeName(a.repo), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                        }
                    }
                }
            }
            if (shown.isEmpty()) Text(if (query.isBlank()) t("No other lead is running on this host.") else t("No lead matches."), Modifier.padding(16.dp), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            if (error.isNotEmpty()) Text(error, Modifier.padding(16.dp).testTag("lead-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
        }
    }
}
