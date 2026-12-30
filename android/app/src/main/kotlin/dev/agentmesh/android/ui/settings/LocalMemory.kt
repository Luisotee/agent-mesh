package dev.agentmesh.android.ui.settings

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.ui.SectionHeader
import dev.agentmesh.gen.agentmesh.v1.GetLocalMemoryResponse
import dev.agentmesh.gen.agentmesh.v1.MemoryAnswer
import dev.agentmesh.gen.agentmesh.v1.MemoryChoice
import dev.agentmesh.gen.agentmesh.v1.MemoryClass
import dev.agentmesh.gen.agentmesh.v1.MemoryHolder
import dev.agentmesh.gen.agentmesh.v1.MemoryProgramAnswer
import dev.agentmesh.gen.agentmesh.v1.MemoryPromptChoice
import dev.agentmesh.gen.agentmesh.v1.MemoryPromptKind
import dev.agentmesh.gen.agentmesh.v1.SetLocalMemoryRequest

/** "Make room for local models": the question up now, then what holds memory on the host's computer. */
fun LazyListScope.memoryItems(memory: GetLocalMemoryResponse, answer: (SetLocalMemoryRequest.Builder) -> Unit) {
    if (memory.holdersCount == 0 && !memory.hasPrompt() && memory.gamesKeptCount == 0 && memory.offForGame.isEmpty()) return
    item(key = "memory-head") { SectionHeader(t("Make room for local models")) }
    if (memory.hasPrompt()) item(key = "memory-prompt") {
        val p = memory.prompt
        fun choose(c: MemoryChoice) = answer(SetLocalMemoryRequest.newBuilder().setChoice(MemoryPromptChoice.newBuilder().setPromptId(p.id).setChoice(c)))
        Column(Modifier.fillMaxWidth().padding(horizontal = 20.dp, vertical = 8.dp).testTag("memory-prompt"), verticalArrangement = Arrangement.spacedBy(8.dp)) {
            if (p.kind == MemoryPromptKind.MEMORY_PROMPT_KIND_GAME) {
                Text(t("{model} is turned off in 1 minute to free the graphics card.", "model" to p.model), style = MaterialTheme.typography.bodyLarge)
                Choice(t("Keep it running")) { choose(MemoryChoice.MEMORY_CHOICE_KEEP) }
                Choice(t("Never stop for {game}", "game" to p.game)) { answer(SetLocalMemoryRequest.newBuilder().setKeepGame(p.game)) }
            } else {
                Text(t("{model} needs {mib} MB more", "model" to p.model, "mib" to p.shortMib), style = MaterialTheme.typography.bodyLarge)
                Choice(t("Close {name}", "name" to p.holderName)) { choose(MemoryChoice.MEMORY_CHOICE_CLOSE) }
                Choice(t("Move it now")) { choose(MemoryChoice.MEMORY_CHOICE_MOVE) }
                Choice(t("Wait for it")) { choose(MemoryChoice.MEMORY_CHOICE_WAIT) }
            }
        }
    }
    if (memory.offForGame.isNotEmpty()) item(key = "memory-off") {
        val game = memory.offForGame
        Column(Modifier.fillMaxWidth().padding(horizontal = 20.dp, vertical = 8.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
            Text(t("The local models are off for {game}", "game" to game), style = MaterialTheme.typography.bodyLarge)
            Text(t("They can start again 5 minutes after it closes"), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
            Choice(t("Never stop for {game}", "game" to game)) { answer(SetLocalMemoryRequest.newBuilder().setKeepGame(game)) }
        }
    }
    if (!memory.appHere) item(key = "memory-no-app") { Line(t("Only agent-mesh's own things are freed until the desktop app runs on that computer.")) }
    val holders = memory.holdersList.filter { it.class_ != MemoryClass.MEMORY_CLASS_SYSTEM }
        .sortedWith(compareBy<MemoryHolder>({ it.class_Value }, { it.answer != MemoryAnswer.MEMORY_ANSWER_ALWAYS }).thenByDescending { it.gpuMib + it.ramMib })
    holders.forEach { h -> item(key = "memory-${h.key}") { Holder(h, answer) } }
    val system = memory.holdersList.filter { it.class_ == MemoryClass.MEMORY_CLASS_SYSTEM }.map { it.name }
    if (system.isNotEmpty()) item(key = "memory-system") { Line(t("Never touched") + ": " + system.joinToString(", ")) }
    memory.gamesKeptList.forEach { game ->
        item(key = "memory-game-$game") {
            Row(Modifier.fillMaxWidth().padding(horizontal = 20.dp, vertical = 8.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(12.dp)) {
                Column(Modifier.weight(1f)) {
                    Text(game, style = MaterialTheme.typography.bodyLarge)
                    Text(t("The model keeps running during this game"), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
                Choice(t("Forget")) { answer(SetLocalMemoryRequest.newBuilder().setForgetGame(game)) }
            }
        }
    }
}

@Composable
private fun Line(text: String) = Text(text, Modifier.padding(horizontal = 20.dp, vertical = 8.dp), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)

@Composable
private fun Choice(text: String, onClick: () -> Unit) = OutlinedButton(onClick = onClick, modifier = Modifier.heightIn(min = 48.dp)) { Text(text) }

private fun answerWord(a: MemoryAnswer): String = when (a) {
    MemoryAnswer.MEMORY_ANSWER_ALWAYS -> t("Always close")
    MemoryAnswer.MEMORY_ANSWER_NEVER -> t("Never close")
    else -> t("Ask first")
}

private fun used(h: MemoryHolder): String = listOfNotNull(
    if (h.returnedMib > 0) t("gives back {mib} MB of graphics memory", "mib" to h.returnedMib) else if (h.gpuMib > 0) t("{mib} MB of graphics memory", "mib" to h.gpuMib) else null,
    if (h.ramMib > 0) t("{mib} MB of memory", "mib" to h.ramMib) else null,
).joinToString(", ")

@Composable
private fun Holder(h: MemoryHolder, answer: (SetLocalMemoryRequest.Builder) -> Unit) {
    var open by remember { mutableStateOf(false) }
    Row(Modifier.fillMaxWidth().padding(horizontal = 20.dp, vertical = 8.dp).testTag("memory-${h.name}"), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(12.dp)) {
        Column(Modifier.weight(1f)) {
            Text(h.name, style = MaterialTheme.typography.bodyLarge)
            val lines = listOfNotNull(
                used(h).ifEmpty { null },
                t("agent-mesh frees this by itself").takeIf { h.class_ == MemoryClass.MEMORY_CLASS_OWN },
                if (h.class_ == MemoryClass.MEMORY_CLASS_PERSON) t("Only you can turn this off: {where}", "where" to h.where) else null,
                t("Closed to make room; it comes back when the model stops").takeIf { h.closed },
            )
            Text(lines.joinToString("\n"), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
            if (h.closed) Choice(t("Turn it back on")) { answer(SetLocalMemoryRequest.newBuilder().setReopen(h.key)) }
        }
        if (h.class_ == MemoryClass.MEMORY_CLASS_PROGRAM) Box {
            Choice(answerWord(h.answer)) { open = true }
            DropdownMenu(expanded = open, onDismissRequest = { open = false }) {
                listOf(MemoryAnswer.MEMORY_ANSWER_ASK, MemoryAnswer.MEMORY_ANSWER_ALWAYS, MemoryAnswer.MEMORY_ANSWER_NEVER).forEach { a ->
                    DropdownMenuItem(text = { Text(answerWord(a)) }, onClick = {
                        open = false
                        answer(SetLocalMemoryRequest.newBuilder().setAnswer(MemoryProgramAnswer.newBuilder().setKey(h.key).setAnswer(a)))
                    })
                }
            }
        }
    }
}
