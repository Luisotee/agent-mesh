package dev.agentmesh.android.derive

import android.content.Context
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive

/** One part of a release's notes: New, Better or Fixed, and its bullets. */
data class NoteSection(val title: String, val items: List<String>)

/** One release's notes, as the apps show them (`shared/notes/notes.json`, scripts/notes.py). */
data class NoteRelease(val version: String, val url: String, val headline: String, val sections: List<NoteSection>)

/** This phone's last version and its look at what changed since (kept in `DevicePrefs`). */
data class NotesCycle(val version: String, val last: String?, val first: Long, val seen: Boolean)

/** What changed in each release, and which ones are new since the version last used on this phone. The desktop app's
 * `notes.rs` and the web page's `notes.ts` read the same file and keep the same cycle. */
object Notes {
    /** How long the "What's new" row waits for a look before it goes. */
    private const val WAIT = 3L * 24 * 60 * 60 * 1000

    @Volatile private var loaded: List<NoteRelease>? = null

    /** Every release the app carries notes for, newest first (assets/notes/notes.json). */
    fun releases(context: Context): List<NoteRelease> = loaded ?: synchronized(this) {
        loaded ?: runCatching {
            val text = context.applicationContext.assets.open("notes/notes.json").bufferedReader().use { it.readText() }
            Json.parseToJsonElement(text).jsonObject["releases"]?.jsonArray.orEmpty().mapNotNull { e ->
                val o = e as? JsonObject ?: return@mapNotNull null
                val version = o["version"]?.jsonPrimitive?.contentOrNull ?: return@mapNotNull null
                val sections = o["sections"]?.jsonArray.orEmpty().mapNotNull { s ->
                    val so = s as? JsonObject ?: return@mapNotNull null
                    NoteSection(so["title"]?.jsonPrimitive?.contentOrNull.orEmpty(), so["items"]?.jsonArray.orEmpty().mapNotNull { it.jsonPrimitive.contentOrNull })
                }
                NoteRelease(version, o["url"]?.jsonPrimitive?.contentOrNull.orEmpty(), o["headline"]?.jsonPrimitive?.contentOrNull.orEmpty(), sections)
            }
        }.getOrDefault(emptyList()).also { loaded = it }
    }

    /** As `release.rs`: three numbers, then a `-` pre-release below the release itself. */
    fun isNewer(a: String, b: String): Boolean = compare(a, b) > 0

    private fun compare(a: String, b: String): Int {
        fun parse(raw: String): Triple<List<Long>, String?, List<String>> {
            val text = raw.removePrefix("v").substringBefore('+')
            val core = text.substringBefore('-')
            val pre = text.substringAfter('-', "").ifEmpty { null }
            val nums = core.split('.').map { it.toLongOrNull() ?: 0L }
            return Triple(nums, pre, pre?.split('.') ?: emptyList())
        }
        val (xn, xp, xs) = parse(a)
        val (yn, yp, ys) = parse(b)
        for (i in 0 until 3) {
            val d = (xn.getOrElse(i) { 0L }).compareTo(yn.getOrElse(i) { 0L })
            if (d != 0) return d
        }
        if (xp == yp) return 0
        if (xp == null) return 1
        if (yp == null) return -1
        for (i in 0 until maxOf(xs.size, ys.size)) {
            val p = xs.getOrNull(i) ?: return -1
            val q = ys.getOrNull(i) ?: return 1
            val pn = p.toLongOrNull()
            val qn = q.toLongOrNull()
            val d = when {
                pn != null && qn != null -> pn.compareTo(qn)
                pn != null -> -1
                qn != null -> 1
                else -> p.compareTo(q)
            }
            if (d != 0) return d
        }
        return 0
    }

    /** The release this app runs, when its notes are carried. */
    fun current(releases: List<NoteRelease>, cycle: NotesCycle): NoteRelease? = releases.firstOrNull { !isNewer(it.version, cycle.version) }

    /** Whether anything changed since the version last used here. */
    fun hasNews(releases: List<NoteRelease>, cycle: NotesCycle): Boolean {
        val cur = current(releases, cycle) ?: return false
        return cycle.last == null || isNewer(cur.version, cycle.last)
    }

    /** Whether [version] changed since the version last used here; without that memory, only the current one did. */
    fun isNew(releases: List<NoteRelease>, cycle: NotesCycle, version: String): Boolean {
        val cur = current(releases, cycle) ?: return false
        if (isNewer(version, cur.version)) return false
        return if (cycle.last == null) version == cur.version else isNewer(version, cycle.last)
    }

    /** The releases to show: newest first, none newer than this app. */
    fun shown(releases: List<NoteRelease>, cycle: NotesCycle): List<NoteRelease> = releases.filter { !isNewer(it.version, cycle.version) }

    /** Whether the home screen's "What's new" row shows: there is news, it was not opened, and it is under three days. */
    fun button(releases: List<NoteRelease>, cycle: NotesCycle, now: Long = System.currentTimeMillis()): Boolean =
        hasNews(releases, cycle) && !cycle.seen && now - cycle.first < WAIT
}
