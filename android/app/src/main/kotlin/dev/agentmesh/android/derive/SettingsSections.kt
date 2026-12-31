package dev.agentmesh.android.derive

import dev.agentmesh.android.lang.en

import dev.agentmesh.gen.agentmesh.v1.Setting

/** The groups of the settings screen, in its order (the daemon's `settings.Groups`, the desktop's `GROUPS`); any other goes last. */
val SETTING_GROUPS = listOf(en("Appearance"), en("Notifications"), en("Shortcuts"), en("Agents and models"), en("Reviews"), en("Projects and autonomy"), en("Voice and recordings"), en("Limits and quota"), en("Delivery"), en("Remote access"), en("Updates"))
val OTHER_GROUP = en("Other")

/** One group of the screen: [shown] is listed, [advanced] is folded under it until asked for. */
data class SettingsSection(val group: String, val shown: List<Setting>, val advanced: List<Setting>)

/** Compares text with its runs of digits by value, so "tab 2" comes before "tab 10" (the desktop's numeric `localeCompare`). */
fun naturalCompare(a: String, b: String): Int {
    var i = 0
    var j = 0
    while (i < a.length && j < b.length) {
        if (a[i].isDigit() && b[j].isDigit()) {
            val from = i
            val to = j
            while (i < a.length && a[i].isDigit()) i++
            while (j < b.length && b[j].isDigit()) j++
            val x = a.substring(from, i).trimStart('0')
            val y = b.substring(to, j).trimStart('0')
            val c = if (x.length != y.length) x.length - y.length else x.compareTo(y)
            if (c != 0) return c
        } else {
            val c = a[i].lowercaseChar().compareTo(b[j].lowercaseChar())
            if (c != 0) return c
            i++
            j++
        }
    }
    return (a.length - i) - (b.length - j)
}

/** What heads its section: whether leads do what else waits for a press, and what follows that. */
private val TRUST_FIRST = listOf("agents.trusted", "connectors.leads_approve", "secrets.leads_approve")

/**
 * The screen's sections, the desktop's `sectionsOf`: by the host's group, each in the order of its label (the shortcuts by
 * key), the advanced ones folded. A group with nothing but advanced settings lists them, not an empty list over a fold.
 */
fun settingsSections(all: Collection<Setting>): List<SettingsSection> {
    val by = all.groupBy { s -> s.schema.group.takeIf { it in SETTING_GROUPS } ?: OTHER_GROUP }
    return (SETTING_GROUPS + OTHER_GROUP).mapNotNull { group ->
        val list = by[group] ?: return@mapNotNull null
        val sorted = list.sortedWith { a, b ->
            val byLabel = if (group == en("Shortcuts")) 0 else naturalCompare(a.schema.label.ifEmpty { a.key }, b.schema.label.ifEmpty { b.key })
            if (byLabel != 0) byLabel else naturalCompare(a.key, b.key)
        }
        val (advanced, shown) = sorted.sortedBy { TRUST_FIRST.indexOf(it.key).let { i -> if (i < 0) TRUST_FIRST.size else i } }.partition { it.schema.advanced }
        if (shown.isEmpty()) SettingsSection(group, advanced, emptyList()) else SettingsSection(group, shown, advanced)
    }
}
