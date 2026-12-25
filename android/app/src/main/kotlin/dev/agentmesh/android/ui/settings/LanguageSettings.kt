package dev.agentmesh.android.ui.settings

import android.content.Intent
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.selection.selectable
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.RadioButton
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.lang.LANGUAGES
import dev.agentmesh.android.lang.chooseLanguage
import dev.agentmesh.android.lang.chosenLanguage
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.translatedTo
import dev.agentmesh.android.ui.LocalContainer

private const val REPORT = "https://github.com/Luisotee/agent-mesh/issues/new?template=translation.md&title=" // lang:ok: a link

/** The interface's language. It is this phone's own, never a host's: one host serves devices that differ. */
@Composable
fun LanguageSettings() {
    val context = LocalContext.current
    val container = LocalContainer.current
    var picking by remember { mutableStateOf(false) }
    val at = chosenLanguage(context)
    fun name(tag: String?) = LANGUAGES.firstOrNull { it.first == tag }?.second ?: t("System language")
    SettingRow(name(at), modifier = Modifier.clickable(role = Role.Button) { picking = true }.testTag("language"))
    translatedTo()?.let { tag ->
        val report = android.net.Uri.parse(REPORT + android.net.Uri.encode("Translation ($tag): ")) // lang:ok: the issue's title, in English
        SettingRow(
            t("Found a wrong text? Tell us."), t("Translated by models and checked by a second one."),
            Modifier.clickable { runCatching { context.startActivity(Intent(Intent.ACTION_VIEW, report).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)) } },
        )
    }
    if (picking) {
        AlertDialog(
            onDismissRequest = { picking = false },
            title = { Text(t("Language")) },
            text = {
                LazyColumn(Modifier.fillMaxWidth().testTag("language-list")) {
                    items(listOf(null) + LANGUAGES.map { it.first }) { tag ->
                        Row(
                            Modifier.fillMaxWidth().heightIn(min = 48.dp).selectable(tag == at, role = Role.RadioButton) {
                                picking = false
                                chooseLanguage(context, tag)
                                // Before Android 13 nothing tells the app: its channels and screens are made again here.
                                if (android.os.Build.VERSION.SDK_INT < android.os.Build.VERSION_CODES.TIRAMISU) {
                                    container.notifier.createChannels()
                                    (context as? android.app.Activity)?.recreate()
                                }
                            }.padding(vertical = 4.dp),
                            verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(12.dp),
                        ) {
                            RadioButton(tag == at, onClick = null)
                            Text(name(tag), style = MaterialTheme.typography.bodyLarge)
                        }
                    }
                }
            },
            confirmButton = { TextButton({ picking = false }) { Text(t("Cancel")) } },
        )
    }
}
