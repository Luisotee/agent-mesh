package dev.agentmesh.android.ui.settings

import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tr
import dev.agentmesh.gen.agentmesh.v1.Setting
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.doubleOrNull

/** How a setting is edited, from its schema's type. Nothing here knows any setting by name (the desktop's `settings-form.ts`). */
sealed interface Control {
    data object Bool : Control
    data class Number(val integer: Boolean, val min: Double, val max: Double? = null, val seconds: Boolean = false, val unit: String = "", val zero: String = "") : Control
    data class Text(val unit: String = "", val zero: String = "") : Control
    data class Select(val choices: List<String>) : Control

    /** One entry per line: a list of strings where order matters (a chain of models). */
    data object Lines : Control

    /** A set of the choices. */
    data class Multi(val choices: List<String>) : Control
    data object RawJson : Control

    /** A key chord; [bare] for a composer key, which may be a named key alone. */
    data class Chord(val bare: Boolean) : Control
}

private val EFFORTS = listOf("low", "medium", "high", "xhigh", "max")

fun controlFor(type: String, choices: List<String>, unit: String = "", zero: String = ""): Control = when (type) {
    "bool" -> Control.Bool
    "int" -> Control.Number(true, 0.0, unit = unit, zero = zero)
    "signed_int" -> Control.Number(true, -2.0, 2.0, zero = zero)
    "percent" -> Control.Number(true, 0.0, 100.0, unit = unit.ifEmpty { "percent" }, zero = zero)
    "seconds" -> Control.Number(false, 0.0, 1e9, seconds = true, unit = unit.ifEmpty { "seconds" }, zero = zero)
    "effort" -> Control.Select(choices.ifEmpty { EFFORTS })
    "kinds" -> if (choices.isNotEmpty()) Control.Multi(choices) else Control.Lines
    "strings", "chain" -> Control.Lines
    // A string with choices is one of them (the host refuses any other).
    "string" -> if (choices.isNotEmpty()) Control.Select(choices) else Control.Text()
    "mb_or_auto" -> Control.Text(unit = unit.ifEmpty { "MB" }, zero = zero)
    "int_or_auto" -> Control.Text(unit = unit, zero = zero)
    "shortcut" -> Control.Chord(bare = false)
    "chat_key" -> Control.Chord(bare = true)
    // slots, json, and any type a newer host has that this app doesn't know: raw JSON is always right.
    else -> Control.RawJson
}

private val pretty = Json { prettyPrint = true }

/** A value as the text of a field. */
fun toText(c: Control, v: JsonElement): String = when (c) {
    Control.Lines -> (v as? JsonArray)?.joinToString("\n") { (it as? JsonPrimitive)?.content.orEmpty() }.orEmpty()
    Control.RawJson -> pretty.encodeToString(JsonElement.serializer(), v)
    is Control.Number -> (v as? JsonPrimitive)?.doubleOrNull?.let { numText(it) }.orEmpty()
    is Control.Text, is Control.Select, is Control.Chord -> (v as? JsonPrimitive)?.takeIf { it !is JsonNull }?.content.orEmpty()
    Control.Bool -> if (v.asBool()) t("on") else t("off")
    is Control.Multi -> v.asStrings().joinToString(", ").ifEmpty { t("none") }
}

sealed interface Parsed {
    data class Ok(val value: JsonElement) : Parsed
    data class Bad(val error: String) : Parsed
}

/**
 * A field's text as the JSON value to send. Only what can't be sent at all is refused here (not a number, not
 * JSON); whether the value is allowed is the host's check, whose message the form shows.
 */
fun fromText(type: String, c: Control, text: String): Parsed = when (c) {
    is Control.Number -> {
        val n = text.trim().toDoubleOrNull()
        when {
            text.isBlank() -> Parsed.Bad(t("enter a number"))
            n == null || !n.isFinite() -> Parsed.Bad(t("not a number"))
            else -> Parsed.Ok(JsonPrimitive(if (c.integer && n == Math.rint(n)) n.toLong() else n))
        }
    }
    Control.Lines -> Parsed.Ok(JsonArray(text.lines().map { it.trim() }.filter { it.isNotEmpty() }.map(::JsonPrimitive)))
    Control.RawJson -> try {
        Parsed.Ok(Json.parseToJsonElement(text))
    } catch (e: Exception) {
        Parsed.Bad(t("not valid JSON: {error}", "error" to e.message?.lineSequence()?.firstOrNull()))
    }
    is Control.Text -> {
        val t = text.trim()
        // mb_or_auto and int_or_auto are "auto" or a whole number.
        val autoOrNumber = type == "mb_or_auto" || type == "int_or_auto"
        if (autoOrNumber && t.isNotEmpty() && t != "auto" && t.toDoubleOrNull() != null) Parsed.Ok(JsonPrimitive(t.toDouble().toLong()))
        else Parsed.Ok(JsonPrimitive(if (autoOrNumber) t else text))
    }
    else -> Parsed.Ok(JsonPrimitive(text))
}

/** Whether a setting names a secret in the knowledge store. */
fun isSecretName(s: Setting): Boolean {
    val last = s.key.substringAfterLast('.')
    return last == "secret" || last.endsWith("_secret") || last == "secret_name" || s.schema.summary.lowercase().contains("secret in the knowledge store")
}

/** Whether resetting [s] can lose something the user typed or bound, or a secret's name. */
fun asksOnReset(s: Setting): Boolean {
    if (isSecretName(s)) return true
    val c = controlFor(s.schema.type, s.schema.choicesList, s.schema.unit, s.schema.zero)
    return c !is Control.Bool && c !is Control.Select && c !is Control.Multi
}

/** Whether [v] holds nothing (null, blank string, empty array or empty object). */
fun isEmptyValue(v: JsonElement): Boolean = when (v) {
    is JsonNull -> true
    is JsonPrimitive -> v.isString && v.content.isBlank()
    is JsonArray -> v.isEmpty()
    is JsonObject -> v.isEmpty()
}

fun numText(d: Double): String = if (d == Math.rint(d) && Math.abs(d) < 1e15) d.toLong().toString() else d.toString()

/** Seconds as read: "90 s" is "1 min 30 s" (the web client's span). */
fun span(seconds: Double): String {
    if (!(seconds >= 60)) return t("{n} s", "n" to numText(seconds))
    val parts = mutableListOf<String>()
    var left = seconds
    if (left >= 86400.0) { parts.add(t("{n} d", "n" to numText(Math.floor(left / 86400.0)))); left %= 86400.0 }
    if (left >= 3600.0) { parts.add(t("{n} h", "n" to numText(Math.floor(left / 3600.0)))); left %= 3600.0 }
    if (left >= 60.0) { parts.add(t("{n} min", "n" to numText(Math.floor(left / 60.0)))); left %= 60.0 }
    if (left > 0) parts.add(t("{n} s", "n" to numText(left)))
    return parts.joinToString(" ")
}

/** The unit (and what 0 means) a numeric control carries, for its field's supporting text; null when it carries neither. */
fun unitHint(c: Control): String? {
    val unit = when (c) { is Control.Number -> c.unit; is Control.Text -> c.unit; else -> "" }
    val zero = when (c) { is Control.Number -> c.zero; is Control.Text -> c.zero; else -> "" }
    if (unit.isEmpty() && zero.isEmpty()) return null
    val shown = when (unit) { "percent" -> "%"; "seconds" -> t("Seconds"); else -> tr(unit) }
    return if (zero.isEmpty()) shown else t("{unit} (0: {zero})", "unit" to shown, "zero" to tr(zero))
}

/** Short single-line preview of [v], or empty when [v] holds nothing. */
fun valuePreview(c: Control, v: JsonElement, formatChord: (String) -> String = { it }): String {
    if (isEmptyValue(v)) return ""
    // A number with a unit shows it ("72 hours", "15%"); 0 shows what it means where the host says 0 is
    // off, automatic or no limit, never a bare "0" with a unit.
    val prim = v as? JsonPrimitive
    val num = prim?.doubleOrNull ?: prim?.takeIf { it.isString }?.content?.toDoubleOrNull()
    val unit = when (c) { is Control.Number -> c.unit; is Control.Text -> c.unit; else -> "" }
    val zero = when (c) { is Control.Number -> c.zero; is Control.Text -> c.zero; else -> "" }
    val raw = if ((c is Control.Number || c is Control.Text) && num != null) {
        when {
            num == 0.0 && zero.isNotEmpty() -> tr(zero)
            c is Control.Number && c.seconds -> span(num)
            unit == "percent" -> "${numText(num)}%"
            unit.isNotEmpty() && unit != "seconds" -> "${numText(num)} ${tr(unit)}"
            else -> numText(num)
        }
    } else when (c) {
        Control.Lines -> v.asStrings().joinToString(", ")
        Control.RawJson -> Json.encodeToString(JsonElement.serializer(), v)
        is Control.Chord -> formatChord(toText(c, v))
        else -> toText(c, v)
    }
    val oneLine = raw.replace(Regex("\\s+"), " ").trim()
    return if (oneLine.length > 80) oneLine.take(79) + "…" else oneLine
}

fun JsonElement.asBool(): Boolean = (this as? JsonPrimitive)?.booleanOrNull ?: false
fun JsonElement.asStrings(): List<String> = (this as? JsonArray)?.mapNotNull { (it as? JsonPrimitive)?.content }.orEmpty()
