package dev.agentmesh.android.ui.chat

import dev.agentmesh.android.ui.Menu
import dev.agentmesh.android.ui.Lucide
import androidx.compose.material3.Icon
import androidx.compose.material3.AssistChip
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.Box
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.LANGUAGES
import dev.agentmesh.android.derive.dictationDefault
import dev.agentmesh.android.derive.languageName
import dev.agentmesh.android.derive.languageShort
import dev.agentmesh.android.ui.collectAsStateWithLifecycleCompat
import dev.agentmesh.gen.agentmesh.v1.Agent
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tr

/**
 * The composer's language chip: the language the user dictates in for this chat. [own] is the language set for it (empty:
 * it follows its run's, then the host's `transcribe.dictation_language`, [inherited]); a pick is stored with the agent (or, in a
 * draft, with the agent once the first message starts it), so the next dictation and a run's other chats follow.
 */
@Composable
fun LanguageChip(own: String, inherited: String, enabled: Boolean, onPick: (String) -> Unit, modifier: Modifier = Modifier) {
    var open by remember { mutableStateOf(false) }
    val shown = own.ifEmpty { inherited }
    Box(modifier) {
        AssistChip(
            onClick = { open = true }, enabled = enabled, label = { Text(languageShort(shown)) }, leadingIcon = { Icon(Lucide.Mic, null, Modifier.size(16.dp)) },
            modifier = Modifier.testTag("dictation-language").semantics { contentDescription = t("Dictation language: {language}", "language" to languageName(shown)) },
        )
        Menu(open, { open = false }) {
            CheckItem(t("Default ({language})", "language" to languageName(inherited)), own.isEmpty(), "language-default") { open = false; onPick("") }
            LANGUAGES.forEach { (code, name) -> CheckItem(tr(name), own == code, "language-$code") { open = false; onPick(code) } }
        }
    }
}

/** The chip of a live agent's composer: its language comes from the host (its own, its run's, the dictation default); a pick is stored with the agent. */
@Composable
fun DictationLanguage(runtime: HostRuntime, agent: Agent, enabled: Boolean, modifier: Modifier = Modifier) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val scope = rememberCoroutineScope()
    val live = state.agents[agent.id] ?: agent
    val inherited = (state.runs[agent.runId]?.language.orEmpty()).ifEmpty { dictationDefault(state.settings) }
    LanguageChip(
        own = live.language, inherited = inherited, enabled = enabled, modifier = modifier,
        onPick = { code ->
            scope.launch {
                try {
                    runtime.connectedApi().setLanguage(agent = agent.id, language = code)
                } catch (e: CancellationException) {
                    throw e
                } catch (e: Exception) {
                    runtime.log("couldn't set the dictation language: ${say(e)}")
                }
            }
        },
    )
}
