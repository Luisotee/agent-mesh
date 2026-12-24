package dev.agentmesh.android.lang

import android.content.Context
import android.content.res.Resources
import android.icu.text.PluralRules
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import java.io.IOException
import java.util.Locale
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive

/*
 * The app's language: the catalog of `shared/lang` in use (assets/lang/<tag>.json), and the texts drawn from it
 * (docs/languages.md). `t("…")` translates where it stands; `tn` picks a plural; `en("…")` marks a text that code
 * compares or hands on, which stays English until `tr` draws it. A text with no translation shows in English.
 */

/** A template of a text made elsewhere (`en`, the daemon's `say`), matched back where it is drawn. */
private class Pattern(val names: List<String>, val match: Regex, val to: JsonElement)

private class Catalog(val locale: Locale, val texts: JsonObject, patterns: JsonObject) {
    val plurals: PluralRules = PluralRules.forLocale(locale)

    /** Those with the most words first: the closest one answers. */
    val patterns: List<Pattern> = patterns.entries.sortedByDescending { PLACEHOLDER.replace(it.key, "").length }.map { (template, to) ->
        val names = PLACEHOLDER.findAll(template).map { it.groupValues[1] }.toList()
        Pattern(names, Regex(PLACEHOLDER.split(template).joinToString("([\\s\\S]+?)") { Regex.escape(it) }), to)
    }
}

private val PLACEHOLDER = Regex("\\{(\\w+)\\}")

/** Compose reads it as state: a change of language draws the screens again. */
private var catalog by mutableStateOf<Catalog?>(null)

private val CARRIED = listOf(
    "zh-Hans", "zh-Hant", "ja", "ko", "vi", "id", "pt-BR", "es", "fr", "de", "it", "nl", "sv", "ru", "pl", "uk", "cs", "sk", "hu", "ro", "bg", "el", "tr",
)

/** The app's language for one of the system's, when the app carries it. */
private fun supported(locale: Locale): String? {
    if (locale.language == "zh") return if (locale.script == "Hant" || locale.country in setOf("TW", "HK", "MO")) "zh-Hant" else "zh-Hans"
    // The old code for Indonesian, which Android still gives.
    val language = if (locale.language == "in") "id" else locale.language
    return CARRIED.firstOrNull { it.substringBefore('-') == language }
}

/** Speak the system's language, when the app carries it. */
fun loadLanguage(context: Context) {
    val wanted = Resources.getSystem().configuration.locales
    var found: Catalog? = null
    for (i in 0 until wanted.size()) {
        val locale = wanted[i]
        // A device that reads English before anything else wants English.
        if (locale.language == "en") break
        val tag = supported(locale) ?: continue
        found = read(context, tag) ?: continue
        break
    }
    catalog = found
}

private fun read(context: Context, tag: String): Catalog? = try {
    val file = Json.parseToJsonElement(context.assets.open("lang/$tag.json").bufferedReader().use { it.readText() }).jsonObject
    Catalog(Locale.forLanguageTag(tag), file["texts"]?.jsonObject ?: JsonObject(emptyMap()), file["patterns"]?.jsonObject ?: JsonObject(emptyMap()))
} catch (_: IOException) {
    null // not carried yet: English
}

private fun fill(template: String, args: Map<String, Any?>): String =
    if (args.isEmpty()) template else PLACEHOLDER.replace(template) { m -> args[m.groupValues[1]]?.toString() ?: m.value }

private fun Catalog.form(value: JsonElement?, n: Long): String? = when (value) {
    null -> null
    is JsonObject -> (value[plurals.select(n.toDouble())] ?: value["other"])?.jsonPrimitive?.content
    else -> value.jsonPrimitive.content
}

fun t(text: String, vararg args: Pair<String, Any?>): String {
    val found = catalog?.texts?.get(text)
    return fill(if (found == null || found is JsonObject) text else found.jsonPrimitive.content, args.toMap())
}

/** A counted text: `tn("{n} agent stops", "{n} agents stop", count)`. */
fun tn(one: String, other: String, n: Number, vararg args: Pair<String, Any?>): String {
    val translated = catalog?.let { it.form(it.texts[other], n.toLong()) }
    return fill(translated ?: if (n.toLong() == 1L) one else other, mapOf("n" to n) + args)
}

/** An English text that is translated where it is drawn ([tr]): one that code compares. */
fun en(text: String, vararg args: Pair<String, Any?>): String = fill(text, args.toMap())

/** A text made elsewhere (an `en`, a notice or a label of the daemon) in the app's language. One that matches nothing shows as it came. */
fun tr(text: String): String {
    val current = catalog ?: return text
    current.texts[text]?.let { if (it !is JsonObject) return it.jsonPrimitive.content }
    for (pattern in current.patterns) {
        val found = pattern.match.matchEntire(text) ?: continue
        val args = pattern.names.mapIndexed { i, name -> name to found.groupValues[i + 1] }.toMap()
        val translated = current.form(pattern.to, args["n"]?.toLongOrNull() ?: 0L) ?: continue
        return fill(translated, args)
    }
    return text
}
