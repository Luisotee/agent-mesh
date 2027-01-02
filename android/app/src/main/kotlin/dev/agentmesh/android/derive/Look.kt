package dev.agentmesh.android.derive

import dev.agentmesh.android.lang.t
import dev.agentmesh.android.store.HostState
import dev.agentmesh.android.net.toJson
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive

/** The colours a project can take, as the hosts name them (`projects.looks`); a theme draws each ([dev.agentmesh.android.theme.MeshTheme.tones]). */
val COLOUR_NAMES = listOf("violet", "pink", "sky", "teal", "lime", "indigo")

/** How many icons a project and a lead can have (`ui/Avatar.kt` holds them, in the desktop's order). */
const val PROJECT_ICONS = 16
const val LEAD_ICONS = 10

/** General's own icon, which no project gets. */
const val GENERAL_ICON = -1

/** The name and colour the user gave a project; empty when none. */
data class Look(val name: String = "", val colour: String = "")

/** `projects.looks`: by repo path or `group:<name>`. */
fun looksOf(v: JsonElement?): Map<String, Look> = (v as? JsonObject)?.mapValues { (_, e) ->
    fun text(key: String) = ((e as? JsonObject)?.get(key) as? JsonPrimitive)?.takeIf { it.isString }?.content.orEmpty()
    Look(text("name"), text("colour"))
}.orEmpty()

/** `projects.shown`: the repos kept in sight with nothing running. */
fun shownOf(v: JsonElement?): List<String> = (v as? JsonArray)?.mapNotNull { (it as? JsonPrimitive)?.takeIf { p -> p.isString }?.content }.orEmpty()

/** A folder's name as the user reads it. */
fun HostState.placeName(repo: String): String = if (repo.isNotEmpty() && repo == generalPath) t("General") else repoName(repo)

fun HostState.looks(): Map<String, Look> = looksOf(settings["projects.looks"]?.value?.toJson())
fun HostState.shownRepos(): List<String> = shownOf(settings["projects.shown"]?.value?.toJson())

/** FNV-1a over the UTF-8 bytes, 64 bits: the desktop's `look.rs` and `theme.rs` hash, so both apps start from the same icon and colour. */
private fun hash(key: String): ULong = key.toByteArray().fold(0xcbf29ce484222325uL) { h, b -> (h xor (b.toLong() and 0xff).toULong()) * 0x100000001b3uL }

fun preferredColour(key: String): Int = (hash(key) % COLOUR_NAMES.size.toULong()).toInt()
fun preferredIcon(name: String): Int = (hash(name) % PROJECT_ICONS.toULong()).toInt()
fun leadIcon(runId: String): Int = (hash(runId) % LEAD_ICONS.toULong()).toInt()

/** What a tab needs to pick its look: [key] tells it from the others, [place] (its folder) is what its colour starts from on every device, [name] what its icon follows, [colour] the user's. */
data class LookSeed(val key: String, val place: String, val name: String, val colour: String)

/**
 * A colour and an icon (as places in their lists) for each project, no two alike while there are enough: what the user
 * chose first, then each project's preferred place or the next of those used least.
 */
fun placeLooks(seeds: List<LookSeed>): Map<String, Pair<Int, Int>> {
    fun give(size: Int, fixed: (LookSeed) -> Int?, preferred: (LookSeed) -> Int): Map<String, Int> {
        val used = IntArray(size)
        val out = HashMap<String, Int>()
        for (s in seeds) fixed(s)?.let { out[s.key] = it; used[it]++ }
        // By folder, so a project keeps its place whatever order the list is in.
        for (s in seeds.sortedWith(compareBy({ it.place }, { it.key }))) if (s.key !in out) {
            val least = used.min()
            val at = (0 until size).map { (preferred(s) + it) % size }.first { used[it] == least }
            out[s.key] = at
            used[at]++
        }
        return out
    }
    val colours = give(COLOUR_NAMES.size, { s -> COLOUR_NAMES.indexOf(s.colour).takeIf { it >= 0 } }) { preferredColour(it.place) }
    val icons = give(PROJECT_ICONS, { null }) { preferredIcon(it.name) }
    return seeds.associate { it.key to (colours.getValue(it.key) to icons.getValue(it.key)) }
}
