package dev.agentmesh.android.ui.messages

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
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
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import com.google.protobuf.Timestamp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.messageTime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.derive.SetupStepName
import dev.agentmesh.android.derive.cliName
import dev.agentmesh.android.derive.kindsOff
import dev.agentmesh.android.derive.modelLabel
import dev.agentmesh.android.derive.productName
import dev.agentmesh.android.derive.setupOf
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tr
import dev.agentmesh.android.ui.ChangeModelSheet
import dev.agentmesh.android.ui.CliFix
import dev.agentmesh.android.ui.fixCliOn
import dev.agentmesh.android.ui.rail
import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.AgentState
import dev.agentmesh.gen.agentmesh.v1.AgentStop
import dev.agentmesh.gen.agentmesh.v1.CliLogin
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch

/** At a usage limit or after a failed turn, with nothing under way that gets it going. */
fun cantAnswer(agent: Agent): Boolean =
    (agent.state == AgentState.AGENT_STATE_LIMITED || agent.state == AgentState.AGENT_STATE_ERROR) && !agent.hasPendingReopen()

private fun timeOf(at: Timestamp): String = messageTime(at.seconds * 1000, System.currentTimeMillis())

/** When it can answer again, in a sentence; empty when nothing says. */
private fun whenOf(s: AgentStop): String {
    val time = if (s.hasUntil()) timeOf(s.until) else ""
    return when {
        s.goesOn && time.isEmpty() -> t("It goes on by itself in a moment.")
        s.goesOn && s.untilGuess -> t("It goes on by itself, probably around {time}.", "time" to time)
        s.goesOn -> t("It goes on by itself at {time}.", "time" to time)
        time.isEmpty() -> ""
        s.untilGuess -> t("The limit probably ends around {time}.", "time" to time)
        else -> t("The limit ends at {time}.", "time" to time)
    }
}

/** Why the agent can't answer, where its answer would be, and what gets it going. [said] is null from a host that doesn't say: the card is then all the user has to go by. */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun StopCard(runtime: HostRuntime, agent: Agent, said: AgentStop?, canAct: Boolean, enabled: Boolean, onOpenAgent: (String) -> Unit) {
    val scope = rememberCoroutineScope()
    var busy by remember { mutableStateOf(false) }
    var error by remember(agent.id) { mutableStateOf("") }
    var picking by rememberSaveable { mutableStateOf(false) }
    var adding by remember { mutableStateOf(false) }
    var moving by remember { mutableStateOf(false) }
    val fix = fixCliOn(runtime)
    val r = rail
    val s = said ?: AgentStop.getDefaultInstance()
    val limited = agent.state == AgentState.AGENT_STATE_LIMITED
    val needs = said == null || s.needsUser
    val cli = cliName(agent.kind)
    val model = agent.model.ifEmpty { agent.observedModel }
    val local = limited && agent.model.startsWith("local/") // its own engine can't run it: no limit, and not the CLI's words
    val title = when {
        local -> t("{model} can't run now", "model" to modelLabel(model))
        limited -> t("{model} is at its limit", "model" to if (model.isEmpty()) cli else modelLabel(model))
        s.signIn -> t("{cli} needs you to sign in again", "cli" to cli)
        else -> t("The last turn failed")
    }
    val hasNext = limited && s.nextModel.isNotEmpty()
    val nextName = modelLabel(s.nextModel)
    // The host moves it at its next pass: one quiet line, not a card for every model it goes through.
    if (limited && !local && s.switching && hasNext) {
        Text(
            t("{model} is at its limit. Another one takes over in a moment.", "model" to if (model.isEmpty()) cli else modelLabel(model)),
            style = MaterialTheme.typography.bodyMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            modifier = Modifier.padding(horizontal = 8.dp).testTag("stop-moving").semantics { liveRegion = LiveRegionMode.Polite },
        )
        return
    }
    val none = limited && needs && said != null && (!hasNext || s.hasNextAt())
    // Read as the card is drawn: what the host lacks changes only with an install, which leaves this screen.
    val missing = if (!none || fix == null) emptyList() else runtime.state.value.let { st -> setupOf(st.daemon, kindsOff(st.settings["agents.kinds_off"]?.value))?.clis.orEmpty().filter { !it.installed || it.login == CliLogin.CLI_LOGIN_OUT } }

    fun act(run: suspend () -> Unit) {
        if (busy) return
        busy = true
        error = ""
        scope.launch {
            try { run() } catch (e: CancellationException) { throw e } catch (e: Exception) { error = say(e) } finally { busy = false }
        }
    }
    suspend fun goOn() { runtime.connectedApi().promptAgent(agent.id, t("Continue where you stopped."), composed = true) }
    fun takeNext() = act {
        val moved = runtime.connectedApi().switchAgent(agent.id, kind = if (s.nextKind == agent.kind) "" else s.nextKind, model = s.nextModel, account = s.nextAccount).executor
        if (agent.plain) goOn() // the host starts no turn in the user's own conversation
        if (moved.id.isNotEmpty() && moved.id != agent.id) onOpenAgent(moved.id)
    }

    Surface(shape = RoundedCornerShape(22.dp), color = r.field, modifier = Modifier.fillMaxWidth().testTag("stop-card")) {
        Column(Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            Column(Modifier.semantics { liveRegion = LiveRegionMode.Polite }, verticalArrangement = Arrangement.spacedBy(6.dp)) {
                Text(title, style = MaterialTheme.typography.bodyLarge, fontWeight = FontWeight.Bold, color = if (needs) r.needText else MaterialTheme.colorScheme.onSurface)
                val detail = s.detail.ifEmpty { agent.stateDetail }
                if (detail.isNotEmpty()) Text(if (local) detail else t("{cli} says: {text}", "cli" to cli, "text" to detail), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                val at = if (local) (if (s.goesOn) t("It goes on by itself once it can.") else "") else if (limited) whenOf(s) else ""
                if (at.isNotEmpty()) Text(at, style = MaterialTheme.typography.bodyMedium)
                if (none) Text(
                    if (hasNext && !local) t("No other model here has quota left. {model} is back first, at {time}.", "model" to nextName, "time" to timeOf(s.nextAt)) else t("No other model here can take over now."),
                    style = MaterialTheme.typography.bodyMedium,
                )
                if (!limited && !needs) Text(t("Its lead knows and deals with it."), style = MaterialTheme.typography.bodyMedium)
                if (s.signIn && agent.account.isNotEmpty()) Text(t("Sign in to its account under Accounts in this computer's settings."), style = MaterialTheme.typography.bodyMedium)
                if (error.isNotEmpty()) Text(error, style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.error)
            }
            if (canAct) FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                val ready = enabled && !busy
                val goes = hasNext && !s.hasNextAt()
                if (goes) AskButton(
                    if (s.nextKind == agent.kind) t("Go on with {model}", "model" to nextName) else t("Go on with {model} on {cli}", "model" to nextName, "cli" to cliName(s.nextKind)),
                    needs, { if (s.nextKind == agent.kind) takeNext() else moving = true }, Modifier.testTag("stop-next"), ready,
                )
                if (missing.isNotEmpty()) Box {
                    AskButton(t("Add a coding agent"), true, { adding = true }, Modifier.testTag("stop-add"), ready)
                    DropdownMenu(adding, { adding = false }) {
                        missing.forEach { c ->
                            val name = productName(c.kind)
                            DropdownMenuItem(
                                text = { Text(if (c.installed) t("Sign in to {name}", "name" to name) else t("Install {name}", "name" to name)) },
                                onClick = { adding = false; fix?.invoke(CliFix(c.kind, if (c.installed) SetupStepName.Login else SetupStepName.Install, "")) },
                            )
                        }
                    }
                }
                if (limited) AskButton(t("Pick another model"), needs && !goes && missing.isEmpty(), { picking = true }, Modifier.testTag("stop-pick"), ready)
                val signsIn = s.signIn && agent.account.isEmpty() && fix != null
                if (signsIn) AskButton(t("Sign in"), true, { fix?.invoke(CliFix(agent.kind, SetupStepName.Login, "")) }, Modifier.testTag("stop-login"), ready)
                if (!limited) AskButton(t("Try again"), needs && !signsIn, { act { goOn() } }, Modifier.testTag("stop-again"), ready)
            }
        }
    }
    if (picking) ChangeModelSheet(runtime, agent, onOpenAgent) { picking = false }
    if (moving) AlertDialog(
        onDismissRequest = { moving = false },
        title = { Text(t("Move to {cli}?", "cli" to cliName(s.nextKind))) },
        text = { Text(tr(s.nextNote)) },
        confirmButton = { TextButton(onClick = { moving = false; takeNext() }) { Text(t("Move")) } },
        dismissButton = { TextButton(onClick = { moving = false }) { Text(t("Cancel")) } },
    )
}
