package dev.agentmesh.android.derive

import dev.agentmesh.android.lang.en
import dev.agentmesh.android.lang.t
import dev.agentmesh.android.lang.tr

import dev.agentmesh.gen.agentmesh.v1.Setting

/**
 * The languages the composer's chip offers for dictation (the desktop's `language.ts`): an ISO-639-1 code the transcription
 * service takes, or `auto` to let it detect the language (slower, and it can guess wrong on a short message). The host's
 * `transcribe.dictation_language` is the default (English); a run or one agent can have its own (`SetLanguage`).
 */
val LANGUAGES: List<Pair<String, String>> = listOf(
    "en" to en("English"), "pt" to en("Portuguese"), "es" to en("Spanish"), "fr" to en("French"), "de" to en("German"),
    "it" to en("Italian"), "ja" to en("Japanese"), "zh" to en("Chinese"), "auto" to en("Auto-detect"),
)

/** The language's name, or its code for one the list does not have (set with `mesh language`). */
fun languageName(code: String): String = LANGUAGES.firstOrNull { it.first == code }?.second?.let(::tr) ?: code.uppercase()

/** What the chip shows: `EN`, `PT`, or `Auto`. */
fun languageShort(code: String): String = if (code == "auto") t("Auto") else code.take(2).uppercase()

/** The host's dictation default: `transcribe.dictation_language`, English until the settings arrive. */
fun dictationDefault(settings: Map<String, Setting>): String {
    val v = settings["transcribe.dictation_language"]?.takeIf { it.hasValue() && it.value.hasStringValue() }?.value?.stringValue?.trim()?.lowercase().orEmpty()
    return v.ifEmpty { "en" }
}
