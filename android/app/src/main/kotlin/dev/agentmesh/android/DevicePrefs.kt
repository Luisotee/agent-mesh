package dev.agentmesh.android

import android.content.Context
import dev.agentmesh.android.derive.NotesCycle
import dev.agentmesh.android.derive.oneKey
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow

/** This device's own preferences that aren't the theme: none of them is on a host. */
class DevicePrefs(context: Context) : dev.agentmesh.android.chat.OutboxStore {
    private val prefs = context.getSharedPreferences("prefs", Context.MODE_PRIVATE)
    /** The unsent text of each agent's chat, in a file of its own so a draft never rewrites the other preferences. */
    private val drafts = context.getSharedPreferences("drafts", Context.MODE_PRIVATE)

    private val _notes = MutableStateFlow(startNotesCycle())

    /** This phone's release notes cycle: the last version run, and whether "What's new" was opened. */
    val notes: StateFlow<NotesCycle?> get() = _notes

    /** The "What's new" row was opened: it goes. */
    fun seeNotes() {
        val now = _notes.value ?: return
        if (now.seen) return
        val next = now.copy(seen = true)
        _notes.value = next
        saveNotes(next)
    }

    private fun startNotesCycle(): NotesCycle? {
        val running = BuildConfig.VERSION_NAME
        if (running.isEmpty()) return null
        val stored = readNotes()
        if (stored != null && stored.version == running) return stored
        // An install that already keeps preferences is one from before; a fresh one has nothing to tell yet.
        val used = prefs.all.isNotEmpty()
        val now = System.currentTimeMillis()
        val cycle = when {
            stored != null -> NotesCycle(running, stored.version, now, false)
            used -> NotesCycle(running, null, now, false)
            else -> NotesCycle(running, running, now, true)
        }
        saveNotes(cycle)
        return cycle
    }

    private fun readNotes(): NotesCycle? = runCatching {
        val o = org.json.JSONObject(prefs.getString(NOTES, null) ?: return null)
        NotesCycle(o.getString("version"), if (o.isNull("last")) null else o.getString("last"), o.getLong("first"), o.getBoolean("seen"))
    }.getOrNull()

    private fun saveNotes(c: NotesCycle) {
        val o = org.json.JSONObject().put("version", c.version).put("last", c.last ?: org.json.JSONObject.NULL).put("first", c.first).put("seen", c.seen)
        prefs.edit().putString(NOTES, o.toString()).apply()
    }

    private val _background = MutableStateFlow(prefs.getBoolean(BACKGROUND, true))

    /** Keep the hosts connected while the app is in the background (a foreground service), so notifications arrive. */
    val background: StateFlow<Boolean> get() = _background

    fun setBackground(on: Boolean) {
        prefs.edit().putBoolean(BACKGROUND, on).apply()
        _background.value = on
    }

    private val _push = MutableStateFlow(prefs.getBoolean(PUSH, false))

    /** Notifications through UnifiedPush (a distributor such as ntfy), which arrive with the app's process stopped. */
    val push: StateFlow<Boolean> get() = _push

    fun setPush(on: Boolean) {
        prefs.edit().putBoolean(PUSH, on).apply()
        _push.value = on
    }

    private val _pins = MutableStateFlow(readPins())

    /** The projects the user pinned to the top of the drawer, as repo paths by host id, in the order they were pinned. */
    val pins: StateFlow<Map<String, List<String>>> get() = _pins

    /** Pins a project; one already pinned stays pinned (and keeps its place in the order). */
    fun pin(hostId: String, repo: String) = setPins(hostId) { if (repo in it) it else it + repo }

    fun unpin(hostId: String, repo: String) = setPins(hostId) { it - repo }

    private fun setPins(hostId: String, change: (List<String>) -> List<String>) {
        val now = _pins.value[hostId].orEmpty()
        val next = change(now)
        if (next == now) return
        _pins.value = _pins.value.toMutableMap().also { if (next.isEmpty()) it.remove(hostId) else it[hostId] = next }
        val arr = org.json.JSONArray()
        for ((h, repos) in _pins.value) for (r in repos) arr.put(org.json.JSONArray().put(h).put(r))
        prefs.edit().putString(PINS, arr.toString()).apply()
    }

    private fun readPins(): Map<String, List<String>> = runCatching {
        val arr = org.json.JSONArray(prefs.getString(PINS, null) ?: return emptyMap())
        val out = LinkedHashMap<String, List<String>>()
        for (i in 0 until arr.length()) arr.getJSONArray(i).let { out[it.getString(0)] = out[it.getString(0)].orEmpty() + oneKey(it.getString(1)) }
        out.mapValues { it.value.distinct() }
    }.getOrDefault(emptyMap())

    /** The text typed in an agent's chat and not sent, kept across navigation and restarts (device-local: no host sees it). */
    fun draft(hostId: String, agentId: String): String = drafts.getString("$hostId/$agentId", null).orEmpty()

    /** Keeps [text] as the agent's draft; blank forgets it (it was sent, or cleared). */
    fun setDraft(hostId: String, agentId: String, text: String) {
        val key = "$hostId/$agentId"
        if (text.isBlank()) { if (drafts.contains(key)) drafts.edit().remove(key).apply() }
        else if (drafts.getString(key, null) != text.take(MAX_DRAFT)) drafts.edit().putString(key, text.take(MAX_DRAFT)).apply()
    }

    private val _activitySeen = MutableStateFlow(readSeen())

    /** The newest Activity entry the user has looked at, by host (an event's `seq`): what is newer counts as unread. */
    val activitySeen: StateFlow<Map<String, Long>> get() = _activitySeen

    fun markActivitySeen(hostId: String, seq: Long) {
        if (seq <= (_activitySeen.value[hostId] ?: 0L)) return
        _activitySeen.value = _activitySeen.value + (hostId to seq)
        prefs.edit().putString(SEEN, org.json.JSONObject(_activitySeen.value as Map<*, *>).toString()).apply()
    }

    private fun readSeen(): Map<String, Long> = runCatching {
        val o = org.json.JSONObject(prefs.getString(SEEN, null) ?: return emptyMap())
        o.keys().asSequence().associateWith { o.getLong(it) }
    }.getOrDefault(emptyMap())

    private val _overviewSeen = MutableStateFlow(readOverviewSeen())

    /** The event number and time each run's overview was last read, by "hostId/runId": what its `since_seq` counts from. */
    val overviewSeen: StateFlow<Map<String, Pair<Long, Long>>> get() = _overviewSeen

    fun markOverviewSeen(hostId: String, runId: String, seq: Long, at: Long) {
        val key = "$hostId/$runId"
        val next = _overviewSeen.value + (key to (seq to at))
        if (next[key] == _overviewSeen.value[key]) return
        _overviewSeen.value = next
        prefs.edit().putString(OVERVIEW_SEEN, seenJson(next)).apply()
    }

    private fun readOverviewSeen(): Map<String, Pair<Long, Long>> = runCatching {
        val o = org.json.JSONObject(prefs.getString(OVERVIEW_SEEN, null) ?: return emptyMap())
        o.keys().asSequence().associateWith { k -> o.getJSONArray(k).let { it.getLong(0) to it.getLong(1) } }
    }.getOrDefault(emptyMap())

    private fun seenJson(m: Map<String, Pair<Long, Long>>): String {
        val o = org.json.JSONObject()
        for ((k, v) in m) o.put(k, org.json.JSONArray().put(v.first).put(v.second))
        return o.toString()
    }

    /** The shells this phone opened (`hostId/shellId`, oldest first): their terminal is sized to the phone's view, also after the app was restarted. Bounded: the oldest are forgotten. */
    private fun phoneShells(): List<String> = prefs.getString(PHONE_SHELLS, null).orEmpty().split('\n').filter { it.isNotEmpty() }

    private fun savePhoneShells(list: List<String>) { prefs.edit().putString(PHONE_SHELLS, list.joinToString("\n")).apply() }

    fun isPhoneShell(hostId: String, shellId: String): Boolean = "$hostId/$shellId" in phoneShells()

    fun markPhoneShell(hostId: String, shellId: String) = savePhoneShells((phoneShells() - "$hostId/$shellId" + "$hostId/$shellId").takeLast(MAX_PHONE_SHELLS))

    fun forgetPhoneShell(hostId: String, shellId: String) {
        val now = phoneShells()
        if ("$hostId/$shellId" in now) savePhoneShells(now - "$hostId/$shellId")
    }

    /** The prompts sent from a host's chats that the host has not taken (see `chat/Outbox.kt`); with the drafts, so a removed host forgets them. */
    override fun load(hostId: String): String? = drafts.getString("$hostId/#outbox", null)

    override fun save(hostId: String, json: String) {
        drafts.edit().also { if (json == "[]") it.remove("$hostId/#outbox") else it.putString("$hostId/#outbox", json) }.apply()
    }

    /** Forgets a removed host's pins, hides and drafts, so a host paired again starts clean. */
    fun forgetHost(hostId: String) {
        drafts.edit().also { e -> drafts.all.keys.filter { it.startsWith("$hostId/") }.forEach(e::remove) }.apply()
        phoneShells().let { s -> val keep = s.filter { !it.startsWith("$hostId/") }; if (keep.size != s.size) savePhoneShells(keep) }
        if (hostId in _pins.value) {
            _pins.value = _pins.value - hostId
            val arr = org.json.JSONArray()
            for ((h, repos) in _pins.value) for (r in repos) arr.put(org.json.JSONArray().put(h).put(r))
            prefs.edit().putString(PINS, arr.toString()).apply()
        }
        if (hostId in _activitySeen.value) { _activitySeen.value = _activitySeen.value - hostId; prefs.edit().putString(SEEN, org.json.JSONObject(_activitySeen.value as Map<*, *>).toString()).apply() }
        val keepSeen = _overviewSeen.value.filterKeys { !it.startsWith("$hostId/") }
        if (keepSeen.size != _overviewSeen.value.size) { _overviewSeen.value = keepSeen; prefs.edit().putString(OVERVIEW_SEEN, seenJson(keepSeen)).apply() }
        val keep = _hidden.value.filterTo(HashSet()) { !it.startsWith("$hostId\n") }
        _folds.value.filterKeys { !it.startsWith("$hostId\n") }.let { if (it.size != _folds.value.size) setFolds(it) }
        if (keep.size != _hidden.value.size) { prefs.edit().putStringSet(HIDDEN, keep).apply(); _hidden.value = keep }
    }

    private val _hidden = MutableStateFlow(prefs.getStringSet(HIDDEN, null).orEmpty().mapTo(LinkedHashSet(), ::oneKey).toSet())

    /** The projects hidden from the drawer (`hostId`, a newline, the repo path: `projectKey`); one comes back while something in it waits on the user. */
    val hidden: StateFlow<Set<String>> get() = _hidden

    fun hide(key: String) = setHidden(_hidden.value + key)

    fun unhide(key: String) = setHidden(_hidden.value - key)

    private fun setHidden(next: Set<String>) {
        if (next == _hidden.value) return
        prefs.edit().putStringSet(HIDDEN, next).apply()
        _hidden.value = next
    }

    private val _folds = MutableStateFlow(prefs.getStringSet(FOLDS, null).orEmpty().associate { it.drop(1) to (it[0] == '1') })

    /** The super projects the user folded into one tab or opened again, by `projectKey(host, "group:<name>")`; one not here is as its size says. */
    val folds: StateFlow<Map<String, Boolean>> get() = _folds

    fun fold(key: String, on: Boolean) = setFolds(_folds.value + (key to on))

    private fun setFolds(next: Map<String, Boolean>) {
        prefs.edit().putStringSet(FOLDS, next.mapTo(HashSet()) { (k, on) -> (if (on) "1" else "0") + k }).apply()
        _folds.value = next
    }

    /** Whether the notification permission was already asked for: it is asked once, then left to Settings. */
    var askedForNotifications: Boolean
        get() = prefs.getBoolean(ASKED, false)
        set(v) = prefs.edit().putBoolean(ASKED, v).apply()

    private companion object {
        const val BACKGROUND = "background"
        const val ASKED = "asked_notifications"
        const val PUSH = "push"
        const val PINS = "pins"
        const val HIDDEN = "hidden_projects"
        const val FOLDS = "folded_groups"
        const val SEEN = "activity_seen"
        const val OVERVIEW_SEEN = "overview_seen"
        const val PHONE_SHELLS = "phone_shell_marks"
        const val NOTES = "notes_cycle"
        const val MAX_PHONE_SHELLS = 60
        const val MAX_DRAFT = 50_000
    }
}
