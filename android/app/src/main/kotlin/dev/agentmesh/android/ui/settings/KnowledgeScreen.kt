package dev.agentmesh.android.ui.settings

import dev.agentmesh.android.lang.en
import dev.agentmesh.android.lang.tr
import dev.agentmesh.android.lang.tn
import dev.agentmesh.android.ui.home.WithMenu
import dev.agentmesh.android.ui.home.MenuItem
import dev.agentmesh.android.ui.Lucide
import androidx.compose.material3.IconButton
import androidx.compose.material3.Icon
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.clickable
import dev.agentmesh.android.ui.PageBar
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Checkbox
import androidx.compose.material3.FilterChip
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.unit.dp
import dev.agentmesh.android.HostRuntime
import dev.agentmesh.android.chat.say
import dev.agentmesh.android.ui.AgentAction
import dev.agentmesh.android.ui.AgentActionDialog
import dev.agentmesh.android.ui.ConfirmDialog
import dev.agentmesh.android.ui.SectionHeader
import dev.agentmesh.android.ui.SkeletonLines
import dev.agentmesh.android.ui.chat.isReadOnlyDevice
import dev.agentmesh.android.ui.collectAsStateWithLifecycleCompat
import dev.agentmesh.android.ui.inScaffold
import dev.agentmesh.gen.agentmesh.v1.GuidanceNote
import dev.agentmesh.gen.agentmesh.v1.KnowledgeAuthor
import dev.agentmesh.gen.agentmesh.v1.KnowledgeHost
import dev.agentmesh.gen.agentmesh.v1.KnowledgeNote
import dev.agentmesh.gen.agentmesh.v1.KnowledgeOwner
import dev.agentmesh.gen.agentmesh.v1.KnowledgeService
import dev.agentmesh.gen.agentmesh.v1.KnowledgeStatusInfo
import dev.agentmesh.gen.agentmesh.v1.SecretInfo
import dev.agentmesh.gen.agentmesh.v1.SecretUseRequest
import dev.agentmesh.gen.agentmesh.v1.SecretGrant
import dev.agentmesh.gen.agentmesh.v1.SetSecretPolicyRequest
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch
import dev.agentmesh.android.lang.t

private val slug = Regex("^[a-z0-9-]+$")

/** A host's owner as its row shows it: `personal`, `work, <org>`, or `owner unknown` when none is set. */
private fun ownerLabel(h: KnowledgeHost): String = when (h.owner) {
    KnowledgeOwner.KNOWLEDGE_OWNER_PERSONAL -> t("personal")
    KnowledgeOwner.KNOWLEDGE_OWNER_WORK -> if (h.org.isNotEmpty()) t("work, {org}", "org" to h.org) else t("work")
    else -> t("owner unknown")
}

/** Who wrote an entry last, as a chip: "written by agent …" for an agent's (its text is data to other agents), else "by …". */
private fun authorBit(a: KnowledgeAuthor): String? =
    a.by.takeIf { it.isNotEmpty() }?.let { if (a.agent) t("written by {name}", "name" to it) else t("by {name}", "name" to it) }

/** A service as one line, `name | port or URL | about`, and back: how the form edits the list. */
private fun serviceLine(s: KnowledgeService): String =
    listOf(s.name, if (s.port != 0) s.port.toString() else s.url, s.about).dropLastWhile { it.isEmpty() }.joinToString(" | ")

private fun parseService(line: String): KnowledgeService {
    val parts = line.split("|").map { it.trim() }
    val where = parts.getOrElse(1) { "" }
    val port = where.toIntOrNull()?.takeIf { where.all(Char::isDigit) } ?: 0
    return KnowledgeService.newBuilder().setName(parts.firstOrNull().orEmpty()).setPort(port).setUrl(if (port == 0) where else "").setAbout(parts.drop(2).joinToString(" | ")).build()
}

/** A host's key or sudo password as its row says it: the secret's name, and that its confirmation is stale (an agent can't use it until it is confirmed again). */
private fun secretBit(what: String, name: String, secrets: List<SecretInfo>): String {
    val sec = secrets.firstOrNull { it.name == name }
    val bit = "$what: $name"
    return if (sec != null && sec.sshHost.isNotEmpty() && !sec.sshConfirmed) t("{secret} (confirm again)", "secret" to bit) else bit
}

private fun kindsOf(s: String): List<String> = s.split(Regex("[\\s,]+")).filter { it.isNotEmpty() }

/** The lines of a multi-line field, trimmed, with blanks dropped. */
private fun lines(s: String): List<String> = s.lines().map { it.trim() }.filter { it.isNotEmpty() }

/** What is being edited: a host or a note of the store, the value of a secret (null: a new one), or what may use it. */
private sealed interface Editing {
    data class Host(val host: KnowledgeHost?) : Editing
    data class Note(val note: KnowledgeNote?) : Editing
    data class Secret(val secret: SecretInfo?) : Editing
    data class Policy(val secret: SecretInfo) : Editing
}

/**
 * The user's knowledge store (the same as `mesh knowledge` and `mesh secret`): their hosts and notes, which agents are told
 * of, and the secrets agents may use but never read. A secret's value is typed into a password field and never shown again:
 * the host returns only what a secret is and what may use it. What may use a secret is set on the home host, by the user
 * (`mesh secret policy`, or here when this is the home). On a host that is not the store's home the calls go through to the
 * home, and the screen says so.
 */
@Composable
fun KnowledgeScreen(runtime: HostRuntime, onBack: () -> Unit) {
    val state by runtime.state.collectAsStateWithLifecycleCompat()
    val canAct = !isReadOnlyDevice(state)
    var status by remember(runtime.hostId) { mutableStateOf<KnowledgeStatusInfo?>(null) }
    var hosts by remember(runtime.hostId) { mutableStateOf<List<KnowledgeHost>>(emptyList()) }
    var notes by remember(runtime.hostId) { mutableStateOf<List<KnowledgeNote>>(emptyList()) }
    var secrets by remember(runtime.hostId) { mutableStateOf<List<SecretInfo>>(emptyList()) }
    var requests by remember(runtime.hostId) { mutableStateOf<List<SecretUseRequest>>(emptyList()) }
    var guidance by remember(runtime.hostId) { mutableStateOf<List<GuidanceNote>>(emptyList()) }
    var guidanceScope by remember { mutableStateOf<String?>(null) }
    var loaded by remember(runtime.hostId) { mutableStateOf(false) }
    var error by remember(runtime.hostId) { mutableStateOf("") }
    var secretsError by remember(runtime.hostId) { mutableStateOf("") }
    var again by remember { mutableIntStateOf(0) }
    var editing by remember { mutableStateOf<Editing?>(null) }
    val scope = rememberCoroutineScope()
    var deleting by remember { mutableStateOf<AgentAction.DeleteKnowledge?>(null) }
    var revoking by remember { mutableStateOf<Triple<String, SecretGrant, String>?>(null) }
    LaunchedEffect(runtime.hostId, again) {
        try {
            val api = runtime.awaitApi()
            val k = api.listKnowledge()
            status = k.status
            hosts = k.hostsList
            notes = k.notesList
            error = ""
            // The guidance is the home's too; its failure must not hide the hosts and notes, so it is read on its own.
            guidance = try {
                api.listGuidance()
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                emptyList()
            }
            // The secrets are the home's: a home that does not answer has none to list, and a failure of theirs shows in their group only.
            secretsError = ""
            secrets = emptyList()
            requests = emptyList()
            if (k.status.reachable) {
                try {
                    secrets = api.listSecrets()
                } catch (e: CancellationException) {
                    throw e
                } catch (e: Exception) {
                    secretsError = say(e)
                }
                // Pending approvals only exist on the home itself.
                if (k.status.isHome) {
                    try {
                        requests = api.listSecretRequests()
                    } catch (e: CancellationException) {
                        throw e
                    } catch (e: Exception) {
                        // A refusal (not the home after all) leaves no requests to show.
                    }
                }
            }
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            error = say(e)
        } finally {
            loaded = true
        }
    }
    // An empty store is still one to fill: only a home that does not answer (its reason shows) can't be edited.
    val usable = canAct && status?.reachable == true
    Scaffold(topBar = {
        PageBar(t("Knowledge and secrets"), onBack)
    }) { pad ->
        LazyColumn(Modifier.inScaffold(pad).fillMaxSize().testTag("knowledge")) {
            item(key = "intro") {
                val st = status
                val where = if (st != null && !st.isHome && st.home.isNotEmpty()) t("Stored on {home}", "home" to st.home) else ""
                if (where.isNotEmpty()) Text(where, Modifier.padding(horizontal = 20.dp, vertical = 8.dp), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            status?.reason?.takeIf { it.isNotEmpty() }?.let { r ->
                item(key = "reason") { Text(r, Modifier.padding(horizontal = 20.dp, vertical = 4.dp).testTag("knowledge-reason"), style = MaterialTheme.typography.bodySmall) }
            }
            if (error.isNotEmpty()) item(key = "error") {
                Text(error, Modifier.padding(16.dp).testTag("knowledge-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            }
            item(key = "services") { ServicesSection(runtime, canAct) }
            if (!loaded) {
                if (error.isEmpty()) item(key = "loading") { SkeletonLines(t("Reading the knowledge"), Modifier.padding(16.dp), lines = 4) }
            } else if (error.isEmpty()) {
                item(key = "guidance-head") { Header(t("Guidance"), false, "") {} }
                // "All projects" is always there, even with nothing in it yet; then every project and super project that has a note.
                val scopes = listOf("all") + guidance.map { it.scope }.filter { it != "all" }
                items(scopes, key = { "g:$it" }) { sc ->
                    val note = guidance.firstOrNull { it.scope == sc }
                    Entry(
                        "knowledge-guidance-${sc.replace(':', '-')}", guidanceTitle(sc), note?.body?.lineSequence()?.firstOrNull { it.isNotBlank() }?.take(80) ?: t("Nothing yet."),
                        listOfNotNull(note?.updatedBy?.takeIf { it.isNotEmpty() }), canAct, { guidanceScope = sc }, null, editLabel = if (canAct) t("Edit") else t("View"), editAlways = true,
                    )
                }
                item(key = "hosts-head") { Header(t("Hosts ({n})", "n" to hosts.size), usable, "knowledge-add-host") { editing = Editing.Host(null) } }
                if (hosts.isEmpty()) item(key = "hosts-empty") { Empty(t("No host yet.")) }
                items(hosts, key = { "h:${it.name}" }) { h ->
                    Entry(
                        "knowledge-host-${h.name}", h.name, h.about,
                        listOfNotNull(
                            (if (h.user.isNotEmpty()) "${h.user}@" else "") + h.address + (if (h.port != 0) ":${h.port}" else ""),
                            if (h.servicesCount > 0) tn("{n} service", "{n} services", h.servicesCount) else null,
                            ownerLabel(h),
                            h.sshSecret.takeIf { it.isNotEmpty() }?.let { secretBit(t("ssh key"), it, secrets) },
                            h.sudoSecret.takeIf { it.isNotEmpty() }?.let { secretBit("sudo", it, secrets) /* lang:ok a command */ },
                            authorBit(h.updatedBy),
                        ),
                        canAct, { editing = Editing.Host(h) }, { deleting = AgentAction.DeleteKnowledge("host", h.name) },
                    )
                }
                item(key = "notes-head") { Header(t("Notes ({n})", "n" to notes.size), usable, "knowledge-add-note") { editing = Editing.Note(null) } }
                if (notes.isEmpty()) item(key = "notes-empty") { Empty(t("No note yet.")) }
                items(notes, key = { "n:${it.name}" }) { n ->
                    Entry("knowledge-note-${n.name}", n.name, n.about, listOfNotNull(authorBit(n.updatedBy)), canAct, { editing = Editing.Note(n) }, { deleting = AgentAction.DeleteKnowledge("note", n.name) })
                }
                item(key = "secrets-head") { Header(t("Secrets ({n})", "n" to secrets.size), usable && secretsError.isEmpty(), "knowledge-add-secret") { editing = Editing.Secret(null) } }
                if (secretsError.isNotEmpty()) item(key = "secrets-error") {
                    Text(secretsError, Modifier.padding(horizontal = 20.dp, vertical = 4.dp).testTag("knowledge-secrets-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
                } else if (secrets.isEmpty()) item(key = "secrets-empty") { Empty(t("No secret yet.")) }
                if (status?.isHome == true && requests.isNotEmpty()) {
                    item(key = "secretreq-head") { Header(t("Waiting for your approval ({n})", "n" to requests.size), false, "") {} }
                }
                items(requests.filter { status?.isHome == true }, key = { "sq:${it.id}" }) { q ->
                    RequestEntry(
                        "knowledge-secret-request-${q.id}", q,
                        onApprove = { scope.launch { try { runtime.awaitApi().decideSecretUse(q.id); again++ } catch (e: CancellationException) { throw e } catch (e: Exception) { secretsError = say(e) } } },
                        onDecline = { scope.launch { try { runtime.awaitApi().decideSecretUse(q.id, decline = true); again++ } catch (e: CancellationException) { throw e } catch (e: Exception) { secretsError = say(e) } } },
                    )
                }
                secrets.forEach { s ->
                    item(key = "s:${s.name}") {
                        Entry(
                            "knowledge-secret-${s.name}", s.name, s.about,
                            listOfNotNull(
                                s.kind,
                                s.sshHost.takeIf { it.isNotEmpty() }?.let { (if (s.kind == "sudo") t("sudo on {host}", "host" to it) else t("ssh to {host}", "host" to it)).let { use -> if (s.sshConfirmed) use else t("{use}: confirm again", "use" to use) } },
                                s.allowList.takeIf { it.isNotEmpty() }?.joinToString(", "),
                                s.runOnNamesList.takeIf { it.isNotEmpty() }?.let { t("also on {hosts}", "hosts" to it.joinToString(", ")) },
                                // A home viewer revokes pairs one by one below; anyone else sees the summary here.
                                if (status?.isHome == true) null else s.grantsList.takeIf { it.isNotEmpty() }?.joinToString("; ") { g -> t("approved: {grant} on {host}", "grant" to grantLabel(g), "host" to if (g.hostName.isNotEmpty()) g.hostName else g.hostDaemonId) },
                                s.lastUsedBy.takeIf { it.isNotEmpty() }?.let { t("last used by {name}", "name" to it) },
                            ),
                            // An ssh key is a multi-line PEM: it is set with `mesh secret set --kind ssh_key`, not replaced from a single-line field.
                            canAct, if (s.kind == "ssh_key") null else ({ editing = Editing.Secret(s) }), { deleting = AgentAction.DeleteKnowledge("secret", s.name) }, editLabel = t("Replace the value"),
                            // What may use a secret is set on the home host only (`SetSecretPolicy`): never offered where it would fail.
                            onPolicy = if (canAct && status?.isHome == true) ({ editing = Editing.Policy(s) }) else null,
                        )
                    }
                    if (status?.isHome == true && canAct) {
                        s.grantsList.forEach { g ->
                            var where = if (g.hostName.isNotEmpty()) g.hostName else g.hostDaemonId
                            if (g.repo.isEmpty() && g.dir.isEmpty()) where = t("{where} in a scratch directory", "where" to where)
                            if (g.decidedBy.isNotEmpty()) where = t("{where}, by {name}", "where" to where, "name" to g.decidedBy)
                            item(key = "s:${s.name}:g:${g.repo}:${g.branch}:${g.program}:${g.hostDaemonId}:${g.dir}") {
                                val label = t("{grant} on {where}", "grant" to grantLabel(g), "where" to where)
                                GrantRow(
                                    "knowledge-grant-${s.name}", label,
                                    onRevoke = { revoking = Triple(s.name, g, label) },
                                )
                            }
                        }
                    }
                }
            }
        }
    }
    val done: () -> Unit = { editing = null; again++ }
    when (val e = editing) {
        is Editing.Host -> HostDialog(runtime, e.host, onClose = { editing = null }, onSaved = done)
        is Editing.Note -> NoteDialog(runtime, e.note, onClose = { editing = null }, onSaved = done)
        is Editing.Secret -> SecretDialog(runtime, e.secret, onClose = { editing = null }, onSaved = done)
        is Editing.Policy -> PolicyDialog(runtime, e.secret, onClose = { editing = null }, onSaved = done)
        null -> {}
    }
    guidanceScope?.let { sc -> GuidanceDialog(runtime, sc, canAct, onClose = { guidanceScope = null }, onChanged = { again++ }) }
    deleting?.let { a -> AgentActionDialog(runtime, a) { ok -> deleting = null; if (ok) again++ } }
    revoking?.let { (name, grant, label) ->
        ConfirmDialog(
            t("Revoke access to “{name}”?", "name" to name),
            t("Approved for {grant}. It will have to ask again before using it.", "grant" to label),
            t("Revoke"),
            onConfirm = {
                revoking = null
                scope.launch { try { runtime.awaitApi().revokeSecretGrant(name, grant); again++ } catch (e: CancellationException) { throw e } catch (e: Exception) { secretsError = say(e) } }
            },
            onDismiss = { revoking = null },
        )
    }
}

@Composable
private fun Header(title: String, canAdd: Boolean, tag: String, onAdd: () -> Unit) {
    Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
        Column(Modifier.weight(1f)) { SectionHeader(title) }
        if (canAdd) TextButton(onClick = onAdd, Modifier.heightIn(min = 48.dp).testTag(tag)) { Text(t("Add")) }
    }
}

@Composable
private fun Empty(text: String) = Text(text, Modifier.padding(horizontal = 20.dp, vertical = 8.dp), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)

@Composable
private fun Entry(tag: String, name: String, about: String, bits: List<String>, canAct: Boolean, onEdit: (() -> Unit)?, onDelete: (() -> Unit)?, editLabel: String = t("Edit"), editAlways: Boolean = false, onPolicy: (() -> Unit)? = null) {
    val edit = onEdit?.takeIf { canAct || editAlways }
    Row(
        Modifier.fillMaxWidth().heightIn(min = 56.dp).then(if (edit != null) Modifier.clickable(onClickLabel = editLabel, onClick = edit) else Modifier).padding(start = 20.dp, end = 4.dp).testTag(tag),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Column(Modifier.weight(1f).padding(vertical = 8.dp), verticalArrangement = Arrangement.spacedBy(2.dp)) {
            Text(name, style = MaterialTheme.typography.bodyLarge)
            if (about.isNotEmpty()) Text(about, style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
            if (bits.isNotEmpty()) Text(bits.joinToString(", "), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
        val delete = onDelete?.takeIf { canAct }
        if (delete != null || onPolicy != null) WithMenu({ d ->
            if (edit != null) MenuItem(editLabel, Lucide.Pencil, tag = "$tag-edit") { d(); edit() }
            if (onPolicy != null) MenuItem(t("What may use it"), Lucide.Shield, tag = "$tag-policy") { d(); onPolicy() }
            if (delete != null) MenuItem(t("Delete…"), Lucide.Trash, tag = "$tag-delete") { d(); delete() }
        }) { open -> IconButton(open, Modifier.size(48.dp).testTag("$tag-more")) { Icon(Lucide.Ellipsis, t("More for {name}", "name" to name), Modifier.size(20.dp)) } }
    }
}

/** A pending secret use request on the home host: what asks, where, and Approve / Decline. */
/** A grant as the user reads it: a released-code grant names its repo, branch and script, a path grant its directory. */
private fun grantLabel(g: SecretGrant): String =
    if (g.repo.isNotEmpty()) t("{program} of {repo} (released on {branch})", "program" to g.program, "repo" to g.repo, "branch" to g.branch)
    else if (g.dir.isNotEmpty()) t("{program} in {dir}", "program" to g.program, "dir" to g.dir) else g.program

@Composable
private fun RequestEntry(tag: String, q: SecretUseRequest, onApprove: () -> Unit, onDecline: () -> Unit) {
    Row(Modifier.fillMaxWidth().padding(start = 20.dp).testTag(tag), verticalAlignment = Alignment.CenterVertically) {
        Column(Modifier.weight(1f).padding(vertical = 8.dp)) {
            Text("${q.name}: ${q.program}", style = MaterialTheme.typography.bodyMedium)
            var who = q.by
            if (q.hostName.isNotEmpty()) who = t("{who} on {host}", "who" to who, "host" to q.hostName)
            who = when {
                q.repo.isNotEmpty() -> t("{who}, released code of {repo} ({branch})", "who" to who, "repo" to q.repo, "branch" to q.branch)
                q.dir.isNotEmpty() -> t("{who} in {dir}", "who" to who, "dir" to q.dir)
                else -> t("{who} in a scratch directory", "who" to who)
            }
            if (q.injectAs.isNotEmpty()) who = t("{who} as {name}", "who" to who, "name" to q.injectAs)
            val where = who.trim()
            Text(listOf(where, q.why).filter { it.isNotEmpty() }.joinToString(". "), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
        TextButton(onClick = onApprove, Modifier.heightIn(min = 48.dp).testTag("$tag-approve")) { Text(t("Approve")) }
        TextButton(onClick = onDecline, Modifier.heightIn(min = 48.dp).testTag("$tag-decline")) { Text(t("Decline")) }
    }
}

/** One approved (program, host, dir) pair of a secret, with Revoke, on the home host. */
@Composable
private fun GrantRow(tag: String, label: String, onRevoke: () -> Unit) {
    Row(Modifier.fillMaxWidth().padding(start = 32.dp).testTag(tag), verticalAlignment = Alignment.CenterVertically) {
        Text(t("Approved: {grant}", "grant" to label), Modifier.weight(1f).padding(vertical = 4.dp), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
        TextButton(onClick = onRevoke, Modifier.heightIn(min = 48.dp).testTag("$tag-revoke")) { Text(t("Revoke")) }
    }
}

/** A form in a dialog: Save runs [save], and its failure shows in the dialog. */
@Composable
private fun FormDialog(title: String, hint: String, valid: Boolean, onClose: () -> Unit, save: suspend () -> Unit, content: @Composable () -> Unit) {
    var busy by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf("") }
    val scope = rememberCoroutineScope()
    AlertDialog(
        onDismissRequest = { if (!busy) onClose() },
        title = { Text(title) },
        text = {
            Column(Modifier.verticalScroll(rememberScrollState()), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text(hint, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                content()
                if (error.isNotEmpty()) Text(error, Modifier.testTag("knowledge-form-error"), color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            }
        },
        confirmButton = {
            OutlinedButton(
                onClick = {
                    busy = true
                    error = ""
                    scope.launch {
                        try {
                            save()
                        } catch (e: CancellationException) {
                            throw e
                        } catch (e: Exception) {
                            error = say(e)
                            busy = false
                        }
                    }
                },
                enabled = valid && !busy, modifier = Modifier.heightIn(min = 48.dp).testTag("knowledge-save"),
            ) { Text(t("Save")) }
        },
        dismissButton = { TextButton(onClick = { if (!busy) onClose() }, Modifier.heightIn(min = 48.dp)) { Text(t("Cancel")) } },
    )
}

@Composable
private fun Field(label: String, value: String, onChange: (String) -> Unit, tag: String, enabled: Boolean = true, singleLine: Boolean = true, password: Boolean = false, numeric: Boolean = false) {
    OutlinedTextField(
        value, onChange, Modifier.fillMaxWidth().testTag(tag), label = { Text(label) }, enabled = enabled, singleLine = singleLine, minLines = if (singleLine) 1 else 3,
        visualTransformation = if (password) PasswordVisualTransformation() else androidx.compose.ui.text.input.VisualTransformation.None,
        keyboardOptions = KeyboardOptions(keyboardType = if (password) KeyboardType.Password else if (numeric) KeyboardType.Number else KeyboardType.Text, autoCorrectEnabled = false),
    )
}

@Composable
private fun HostDialog(runtime: HostRuntime, initial: KnowledgeHost?, onClose: () -> Unit, onSaved: () -> Unit) {
    var name by remember { mutableStateOf(initial?.name ?: "") }
    var address by remember { mutableStateOf(initial?.address ?: "") }
    var port by remember { mutableStateOf(initial?.port?.takeIf { it != 0 }?.toString() ?: "") }
    var user by remember { mutableStateOf(initial?.user ?: "") }
    var about by remember { mutableStateOf(initial?.about ?: "") }
    var services by remember { mutableStateOf(initial?.servicesList?.joinToString("\n", transform = ::serviceLine) ?: "") }
    var notes by remember { mutableStateOf(initial?.notes ?: "") }
    var kinds by remember { mutableStateOf(initial?.kindsList?.joinToString(", ") ?: "") }
    var owner by remember { mutableStateOf(initial?.owner?.takeIf { it == KnowledgeOwner.KNOWLEDGE_OWNER_PERSONAL || it == KnowledgeOwner.KNOWLEDGE_OWNER_WORK } ?: KnowledgeOwner.KNOWLEDGE_OWNER_UNSPECIFIED) }
    var org by remember { mutableStateOf(initial?.org ?: "") }
    FormDialog(
        if (initial != null) t("Edit {name}", "name" to initial.name) else t("Add a host"), t("A server your agents may need to reach. No password or key goes here: those are secrets."),
        valid = slug.matches(name) && address.isNotBlank() && (port.isEmpty() || port.all(Char::isDigit)) && (owner != KnowledgeOwner.KNOWLEDGE_OWNER_WORK || (org.isNotBlank() && org.length <= 64 && '`' !in org)), onClose = onClose,
        save = {
            runtime.awaitApi().setKnowledgeHost(
                KnowledgeHost.newBuilder().setName(name).setAddress(address.trim()).setPort(port.toIntOrNull() ?: 0).setUser(user.trim()).setAbout(about.trim())
                    .addAllServices(services.lines().map { it.trim() }.filter { it.isNotEmpty() }.map(::parseService)).setNotes(notes).addAllKinds(kindsOf(kinds))
                    // The entry is replaced whole: the projects agents recorded on it go back as they were.
                    .addAllProjects(initial?.projectsList ?: emptyList()).build(),
            )
            // The owner is kept apart from the entry (an edit keeps it): its own call, only when it changed.
            val newOrg = if (owner == KnowledgeOwner.KNOWLEDGE_OWNER_WORK) org.trim() else ""
            val was = initial?.owner?.takeIf { it == KnowledgeOwner.KNOWLEDGE_OWNER_PERSONAL || it == KnowledgeOwner.KNOWLEDGE_OWNER_WORK } ?: KnowledgeOwner.KNOWLEDGE_OWNER_UNSPECIFIED
            if (owner != was || newOrg != (initial?.org ?: "")) runtime.awaitApi().setKnowledgeHostOwner(name, owner, newOrg)
            onSaved()
        },
    ) {
        Field(t("Name (lowercase, digits, dashes)"), name, { name = it }, "knowledge-name", enabled = initial == null)
        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            for ((value, label) in listOf(KnowledgeOwner.KNOWLEDGE_OWNER_UNSPECIFIED to en("Unknown"), KnowledgeOwner.KNOWLEDGE_OWNER_PERSONAL to en("Personal"), KnowledgeOwner.KNOWLEDGE_OWNER_WORK to en("Work"))) {
                FilterChip(selected = owner == value, onClick = { owner = value }, label = { Text(tr(label)) }, modifier = Modifier.testTag("knowledge-owner-$label"))
            }
        }
        if (owner == KnowledgeOwner.KNOWLEDGE_OWNER_WORK) Field(t("Organisation"), org, { org = it }, "knowledge-org")
        Field(t("Address"), address, { address = it }, "knowledge-address")
        Field(t("User"), user, { user = it }, "knowledge-user")
        Field(t("Port (empty is 22)"), port, { port = it }, "knowledge-port", numeric = true)
        Field(t("About (one line)"), about, { about = it }, "knowledge-about")
        Field(t("Services (one per line: name | port or URL | about)"), services, { services = it }, "knowledge-services", singleLine = false)
        Field(t("Notes (Markdown)"), notes, { notes = it }, "knowledge-notes", singleLine = false)
        Field(t("Told to (CLIs; empty is claude, agy, opencode)"), kinds, { kinds = it }, "knowledge-kinds")
    }
}

@Composable
private fun NoteDialog(runtime: HostRuntime, initial: KnowledgeNote?, onClose: () -> Unit, onSaved: () -> Unit) {
    var name by remember { mutableStateOf(initial?.name ?: "") }
    var about by remember { mutableStateOf(initial?.about ?: "") }
    var body by remember { mutableStateOf(initial?.body ?: "") }
    var kinds by remember { mutableStateOf(initial?.kindsList?.joinToString(", ") ?: "") }
    FormDialog(
        if (initial != null) t("Edit {name}", "name" to initial.name) else t("Add a note"), t("Guidance that is not a host: how you want something done. No secret goes here."),
        valid = slug.matches(name) && body.isNotBlank(), onClose = onClose,
        save = {
            runtime.awaitApi().setKnowledgeNote(KnowledgeNote.newBuilder().setName(name).setAbout(about.trim()).setBody(body).addAllKinds(kindsOf(kinds)).build())
            onSaved()
        },
    ) {
        Field(t("Name (lowercase, digits, dashes)"), name, { name = it }, "knowledge-name", enabled = initial == null)
        Field(t("About (one line)"), about, { about = it }, "knowledge-about")
        Field(t("Note (Markdown)"), body, { body = it }, "knowledge-body", singleLine = false)
        Field(t("Told to (CLIs; empty is claude, agy, opencode)"), kinds, { kinds = it }, "knowledge-kinds")
    }
}

/** A new secret, or a new value for one that exists: the value goes to the host and is never shown again. */
@Composable
private fun SecretDialog(runtime: HostRuntime, initial: SecretInfo?, onClose: () -> Unit, onSaved: () -> Unit) {
    var name by remember { mutableStateOf(initial?.name ?: "") }
    var kind by remember { mutableStateOf(initial?.kind?.takeIf { it.isNotEmpty() } ?: "env") }
    var about by remember { mutableStateOf(initial?.about ?: "") }
    var value by remember { mutableStateOf("") }
    FormDialog(
        if (initial != null) t("Replace the value of {name}", "name" to initial.name) else t("Add a secret"),
        t("The value is kept encrypted on the host that holds your knowledge and is never shown again. Agents use it through the host; they never read it."),
        valid = slug.matches(name) && value.length >= (if (kind == "sudo") 1 else 8), onClose = onClose,
        save = {
            runtime.awaitApi().setSecret(name, kind, about.trim(), value)
            value = ""
            onSaved()
        },
    ) {
        Field(t("Name (lowercase, digits, dashes)"), name, { name = it }, "knowledge-name", enabled = initial == null)
        Row(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalAlignment = Alignment.CenterVertically) {
            Text(t("Kind"), style = MaterialTheme.typography.bodySmall)
            listOf("env", "file", "sudo").forEach { k ->
                OutlinedButton(onClick = { kind = k }, enabled = initial == null && kind != k, modifier = Modifier.heightIn(min = 48.dp).testTag("knowledge-kind-$k")) { Text(k) }
            }
        }
        Field(if (initial != null) t("About (empty keeps the current one)") else t("About"), about, { about = it }, "knowledge-about")
        Field(if (kind == "sudo") t("Sudo password (one line; after saving, name its host in What may use it)") else t("Value (at least 8 characters)"), value, { value = it }, "knowledge-value", password = kind != "file", singleLine = kind != "file")
    }
}

/**
 * What may use a secret, on the home host. The host replaces the whole policy at once, so every field is sent, and an
 * ssh key or sudo password keeps the host it is confirmed for only if it is left as it is.
 */
@Composable
private fun PolicyDialog(runtime: HostRuntime, secret: SecretInfo, onClose: () -> Unit, onSaved: () -> Unit) {
    var about by remember { mutableStateOf(secret.about) }
    var allow by remember { mutableStateOf(secret.allowList.joinToString("\n")) }
    var env by remember { mutableStateOf(secret.envList.joinToString("\n")) }
    var injectAs by remember { mutableStateOf(secret.injectAs) }
    var kinds by remember { mutableStateOf(secret.kindsList.joinToString(", ")) }
    var reconfirm by remember { mutableStateOf(false) }
    var host by remember { mutableStateOf("") }
    var leadsApprove by remember { mutableStateOf(secret.leadsApprove) }
    // An ssh key and a sudo password are confirmed for a host instead of programs.
    val ssh = secret.kind == "ssh_key" || secret.kind == "sudo"
    // A host already confirmed is sent again only on an explicit re-confirm; a first one is named here.
    val hostToSend = when {
        secret.sshHost.isNotEmpty() -> if (reconfirm) secret.sshHost else ""
        else -> host.trim()
    }
    FormDialog(
        t("What may use {name}", "name" to secret.name),
        t("Only the programs listed here, on the host that holds the secret, may be run with it."),
        valid = true, onClose = onClose,
        save = {
            runtime.awaitApi().setSecretPolicy(
                SetSecretPolicyRequest.newBuilder()
                    .setName(secret.name)
                    .setAbout(about.trim())
                    .addAllAllow(lines(allow))
                    .addAllEnv(lines(env))
                    .setInjectAs(injectAs.trim())
                    .setSshHost(hostToSend)
                    .addAllKinds(kindsOf(kinds))
                    // The host replaces every field: run_on is kept as it is (this dialog does not edit it).
                    .addAllRunOn(secret.runOnList)
                    .setLeadsApprove(!ssh && leadsApprove)
                    .build(),
            )
            onSaved()
        },
    ) {
        Field(t("About (empty keeps the current one)"), about, { about = it }, "knowledge-policy-about")
        if (ssh) {
            Text(
                if (secret.sshHost.isNotEmpty()) if (secret.boundTo.isNotEmpty()) t("Confirmed for {host} ({bound}).", "host" to secret.sshHost, "bound" to secret.boundTo) else t("Confirmed for {host}.", "host" to secret.sshHost) else t("Not confirmed for a host yet: name one below."),
                style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            if (secret.sshHost.isEmpty()) {
                Field(t("Host in the store (user@address:port)"), host, { host = it }, "knowledge-policy-host")
            }
            if (secret.sshHost.isNotEmpty() && !secret.sshConfirmed) {
                Row(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalAlignment = Alignment.CenterVertically) {
                    Checkbox(checked = reconfirm, onCheckedChange = { reconfirm = it }, modifier = Modifier.testTag("knowledge-policy-reconfirm"))
                    Text(
                        if (secret.kind == "sudo") t("The host's entry or the password changed: confirm the password for the host as it is now") else t("The host's entry changed: confirm the key for it as it is now"),
                        style = MaterialTheme.typography.bodySmall,
                    )
                }
            }
        } else {
            Field(t("Programs that may run with it (one absolute path per line)"), allow, { allow = it }, "knowledge-policy-allow", singleLine = false)
            Field(t("Environment variable of the value"), injectAs, { injectAs = it }, "knowledge-policy-inject")
            Field(t("Other environment (NAME=value, one per line; not secret)"), env, { env = it }, "knowledge-policy-env", singleLine = false)
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalAlignment = Alignment.CenterVertically) {
                Checkbox(checked = leadsApprove, onCheckedChange = { leadsApprove = it }, modifier = Modifier.testTag("knowledge-policy-leads-approve"))
                Text(
                    t("Leads may approve released code: a run's lead may approve, as you do, a repo's script run from a clean checkout at a commit on the repo's default branch. You are told of each approval and can revoke it here."),
                    style = MaterialTheme.typography.bodySmall,
                )
            }
        }
        Field(t("Used by (CLIs, comma separated; empty is claude, agy and opencode)"), kinds, { kinds = it }, "knowledge-policy-kinds")
    }
}
