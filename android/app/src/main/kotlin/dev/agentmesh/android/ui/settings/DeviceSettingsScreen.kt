package dev.agentmesh.android.ui.settings

import dev.agentmesh.android.ui.Lucide
import androidx.compose.foundation.clickable
import dev.agentmesh.android.ui.copyToClipboard
import dev.agentmesh.android.BuildConfig
import dev.agentmesh.android.ui.HostsGroup
import dev.agentmesh.android.ui.HostActions
import androidx.compose.material3.TextButton
import dev.agentmesh.android.ui.PageBar
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.ui.semantics.Role
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.RadioButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.theme.ThemeStore
import dev.agentmesh.android.theme.Themes
import dev.agentmesh.android.ui.LocalContainer
import dev.agentmesh.android.ui.collectAsStateWithLifecycleCompat
import kotlinx.coroutines.launch
import dev.agentmesh.android.lang.t

/**
 * This device's own preferences, in groups with a line each on what they are for. They aren't on a host: a theme chosen
 * here overrides the host's `app.theme` on this phone only.
 */
@Composable
fun DeviceSettingsScreen(onBack: () -> Unit, hosts: HostActions, onNews: () -> Unit = {}) {
    val themes = LocalContainer.current.themes
    val choice by themes.choice.collectAsStateWithLifecycleCompat()
    Scaffold(topBar = {
        PageBar(t("Settings"), onBack)
    }) { pad ->
        Column(Modifier.padding(pad).fillMaxSize().verticalScroll(rememberScrollState()).padding(bottom = 24.dp).testTag("settings"), horizontalAlignment = Alignment.CenterHorizontally) {
            HostsGroup(hosts)
            AccountsGroup(hosts.accounts)
            SettingsGroup(t("Notifications")) { NotificationSettings() }
            SettingsGroup(t("Theme")) {
                ThemeRow(ThemeStore.HOST, choice == ThemeStore.HOST) { themes.choose(ThemeStore.HOST) }
                ThemeRow(ThemeStore.SYSTEM, choice == ThemeStore.SYSTEM) { themes.choose(ThemeStore.SYSTEM) }
                ThemeCards(themes.available.map { it.name to Themes.resolve(it) }, choice) { themes.choose(it) }
            }
            SettingsGroup(t("Language")) { LanguageSettings() }
            HiddenProjects()
            SettingsGroup(t("About")) { AboutRow(); PageRow(Lucide.Sparkles, t("Release notes"), Modifier.testTag("release-notes"), onClick = onNews); PrivacyRow() }
        }
    }
}

/** The way to each computer's accounts, under its own name when there are several. */
@Composable
private fun AccountsGroup(open: (String) -> Unit) {
    val paired by LocalContainer.current.hosts.hosts.collectAsStateWithLifecycleCompat()
    if (paired.isEmpty()) return
    SettingsGroup(t("Accounts")) {
        paired.forEach { h -> PageRow(Lucide.Users, if (paired.size > 1) t("Accounts on {host}", "host" to h.name) else t("Accounts"), Modifier.testTag("accounts-${h.id}")) { open(h.id) } }
    }
}

/** The installed app's version and the commit it was built from; a tap copies them, for a bug report. */
@Composable
private fun AboutRow() {
    val context = androidx.compose.ui.platform.LocalContext.current
    val version = androidx.compose.runtime.remember {
        val name = context.packageManager.getPackageInfo(context.packageName, 0).versionName.orEmpty()
        if (BuildConfig.COMMIT.isEmpty()) name else "$name (${BuildConfig.COMMIT})"
    }
    val copy = t("Copy the version")
    val label = t("version")
    SettingRow("agent-mesh", version, Modifier.clickable(onClickLabel = copy) { copyToClipboard(context, "agent-mesh $version", label) }.testTag("about"))
}

@Composable
private fun PrivacyRow() {
    val uri = androidx.compose.ui.platform.LocalUriHandler.current
    PageRow(Lucide.Shield, t("Privacy policy"), Modifier.testTag("privacy")) { uri.openUri("https://agent-mesh.luisotee.com/privacy") }
}

@Composable
private fun ThemeRow(name: String, selected: Boolean, onClick: () -> Unit) {
    SettingRow(
        if (name == ThemeStore.HOST) t("Follow the host") else t("Follow the system"),
        if (name == ThemeStore.HOST) "" else t("{dark} in the dark, {light} in the light.", "dark" to Themes.DEFAULT, "light" to Themes.LIGHT),
        Modifier.selectable(selected, onClick = onClick, role = Role.RadioButton).testTag("theme-$name"),
    ) { RadioButton(selected, onClick = null) }
}

/** The themes as swatch cards drawn from their own files: the page, the accent and the state colours, under the name. Two to a row; an odd last card keeps a card's width. */
@Composable
private fun ThemeCards(themes: List<Pair<String, dev.agentmesh.android.theme.MeshTheme>>, choice: String, onChoose: (String) -> Unit) {
    Column(Modifier.fillMaxWidth().padding(12.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
        themes.chunked(2).forEach { row ->
            Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                row.forEach { (name, t) ->
                    val on = choice == name
                    Column(
                        Modifier.weight(1f).clip(RoundedCornerShape(18.dp)).background(t.scheme.background)
                            .border(if (on) 2.dp else 1.dp, if (on) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.outlineVariant, RoundedCornerShape(18.dp))
                            .selectable(on, onClick = { onChoose(name) }, role = Role.RadioButton).padding(12.dp).testTag("theme-$name"),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        Text(name, style = MaterialTheme.typography.labelLarge, color = t.scheme.onBackground, maxLines = 1)
                        Row(horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                            listOf(t.scheme.primary, t.states.working, t.states.needs, t.states.done).forEach { Box(Modifier.size(14.dp).clip(CircleShape).background(it)) }
                        }
                    }
                }
                if (row.size == 1) Spacer(Modifier.weight(1f))
            }
        }
    }
}

@Composable
private fun NotificationSettings() {
    val container = LocalContainer.current
    val background by container.prefs.background.collectAsStateWithLifecycleCompat()
    val context = androidx.compose.ui.platform.LocalContext.current
    // Read again on returning from the system's settings page.
    val allowedState = androidx.compose.runtime.remember { androidx.compose.runtime.mutableStateOf(container.notifier.allowed()) }
    androidx.lifecycle.compose.LifecycleResumeEffect(Unit) { allowedState.value = container.notifier.allowed(); onPauseOrDispose { } }
    val allowed = allowedState.value
    SettingRow(
        t("Stay connected in the background"),
    ) {
        androidx.compose.material3.Switch(background, { container.prefs.setBackground(it); if (it && container.hosts.hosts.value.isNotEmpty()) dev.agentmesh.android.notify.ConnectionService.start(context) })
    }
    PushSettings()
    if (!allowed) {
        // The button under the sentence: beside it, a long language's words break in the middle.
        Column(Modifier.fillMaxWidth().padding(horizontal = 20.dp, vertical = 4.dp)) {
            Text(t("Notifications are blocked for this app."), color = MaterialTheme.colorScheme.error)
            TextButton(modifier = Modifier.align(Alignment.End), onClick = {
                context.startActivity(
                    android.content.Intent(android.provider.Settings.ACTION_APP_NOTIFICATION_SETTINGS)
                        .putExtra(android.provider.Settings.EXTRA_APP_PACKAGE, context.packageName).addFlags(android.content.Intent.FLAG_ACTIVITY_NEW_TASK),
                )
            }) { Text(t("Open settings")) }
        }
    }
}

/**
 * Notifications with the app closed, through UnifiedPush: a switch, what it runs through (or that a distributor
 * such as ntfy is missing), how each host stands, and a test button.
 */
@Composable
private fun PushSettings() {
    val container = LocalContainer.current
    val on by container.prefs.push.collectAsStateWithLifecycleCompat()
    val status by container.pushRegistrar.status.collectAsStateWithLifecycleCompat()
    val hosts by container.hosts.hosts.collectAsStateWithLifecycleCompat()
    val context = androidx.compose.ui.platform.LocalContext.current
    val scope = androidx.compose.runtime.rememberCoroutineScope()
    // Read again on returning to the app (the user may have just installed ntfy).
    val installed = androidx.compose.runtime.remember { androidx.compose.runtime.mutableStateOf(container.push.distributors()) }
    androidx.lifecycle.compose.LifecycleResumeEffect(Unit) { installed.value = container.push.distributors(); onPauseOrDispose { } }
    var note by androidx.compose.runtime.remember { androidx.compose.runtime.mutableStateOf<String?>(null) }
    val via = container.push.current()?.let { container.push.label(it) }
    SettingRow(
        t("Notifications with the app closed"),
        when {
            installed.value.isEmpty() -> t("Install ntfy (F-Droid or Play) first.")
            on && via != null -> t("Encrypted, through {via}", "via" to via)
            else -> t("Encrypted, through a UnifiedPush app such as ntfy")
        },
    ) {
        androidx.compose.material3.Switch(
            on,
            { want ->
                note = null
                if (!want) container.disablePush()
                else (context as? android.app.Activity)?.let { a ->
                    container.enablePush(a) { ok -> if (!ok) note = t("No distributor was chosen: install ntfy, then try again.") }
                }
            },
            enabled = on || installed.value.isNotEmpty(),
            modifier = Modifier.testTag("push-switch"),
        )
    }
    if (on) {
        for (h in hosts) {
            val st = status[h.id]
            Text(
                "${h.name}: ${st?.text ?: t("Waiting for the distributor")}",
                Modifier.padding(horizontal = 18.dp, vertical = 4.dp),
                style = MaterialTheme.typography.bodySmall,
                color = if (st?.ok == true) MaterialTheme.colorScheme.onSurfaceVariant else MaterialTheme.colorScheme.error,
            )
        }
        if (hosts.isNotEmpty()) TextButton(
            onClick = {
                note = t("Sending…")
                scope.launch {
                    val errs = hosts.mapNotNull { h -> container.pushRegistrar.test(h.id)?.let { "${h.name}: $it" } }
                    note = if (errs.isEmpty()) t("Sent: a test notification should arrive in a moment.") else errs.joinToString("\n")
                }
            },
            modifier = Modifier.padding(horizontal = 8.dp),
        ) { Text(t("Send a test notification")) }
    }
    note?.let { Text(it, Modifier.padding(horizontal = 18.dp, vertical = 4.dp), style = MaterialTheme.typography.bodySmall) }
}

/** The projects taken off the tabs on this phone, each one tap from coming back. */
@Composable
private fun HiddenProjects() {
    val prefs = LocalContainer.current.prefs
    val hidden by prefs.hidden.collectAsStateWithLifecycleCompat()
    if (hidden.isEmpty()) return
    SettingsGroup(t("Hidden projects")) {
        hidden.sorted().forEach { key -> SettingRow(key.substringAfter('\n').trimEnd('/').substringAfterLast('/').ifEmpty { key }) { TextButton(onClick = { prefs.unhide(key) }) { Text(t("Show")) } } }
    }
}
