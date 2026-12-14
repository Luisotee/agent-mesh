package dev.agentmesh.android.derive

import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.CheckModelsResponse
import dev.agentmesh.gen.agentmesh.v1.Setting

/** The effort levels the host takes, lowest first (`daemon/internal/settings/schema.go`, `Efforts`). */
val EFFORTS = listOf("low", "medium", "high", "xhigh", "max")

/** "claude · sonnet · high": the CLI, model and effort an agent runs on, as far as the host says. */
fun runsOn(a: Agent): String = listOf(a.kind, a.model, a.effort).filter { it.isNotEmpty() }.joinToString(" · ")

/** What a reopen under way will run on, for "Switching to …" (the host fills the model and effort it resolved). */
fun pendingText(a: Agent): String {
    if (!a.hasPendingReopen()) return ""
    val r = a.pendingReopen
    if (r.model.isEmpty() && r.effort.isEmpty()) return ""
    val model = if (r.model.isNotEmpty() && r.model != a.model) r.model else ""
    val effort = if (r.effort.isNotEmpty() && r.effort != a.effort) "${r.effort} effort" else ""
    val to = listOf(model, effort).filter { it.isNotEmpty() }.joinToString(" at ")
    val why = if (r.why.isNotEmpty()) " (${r.why})" else ""
    return if (to.isNotEmpty()) "Switching to $to$why…" else "Reopening$why…"
}

/**
 * The family [model] runs on, among [families]: the longest one it contains, so `opencode/gpt-5-codex` is not also
 * `opencode/gpt-5` (the desktop's rule, `desktop/src/components/model-picker.tsx`).
 */
fun currentFamily(families: List<String>, model: String): String =
    families.filter { model.contains(it, ignoreCase = true) }.maxByOrNull { it.length }.orEmpty()

/** The families the host lists for a CLI kind, from a `CheckModels` answer. */
fun familiesOf(r: CheckModelsResponse, kind: String): List<String> = r.kindsList.firstOrNull { it.kind == kind }?.listedList?.map { it.family }.orEmpty()

/** What a new lead on a CLI runs on when none is named, from a `CheckModels` answer (empty for the CLI's own). */
fun leadDefault(r: CheckModelsResponse?, kind: String): Pair<String, String> {
    val found = r?.kindsList?.firstOrNull { it.kind == kind }
    return (found?.defaultModel.orEmpty()) to (found?.defaultEffort.orEmpty())
}

private val FALLBACK_TIERS = listOf("light", "mid", "strong", "top")

/** The tiers a host defines for a CLI (`tiers.<cli>.<tier>.*` settings), or the usual four before they are loaded. */
fun tiersOf(settingKeys: Collection<String>, kind: String): List<String> {
    val found = LinkedHashSet<String>()
    for (key in settingKeys) {
        val m = Regex("^tiers\\.([^.]+)\\.([^.]+)\\.").find(key) ?: continue
        if (m.groupValues[1] == kind) found.add(m.groupValues[2])
    }
    return if (found.isNotEmpty()) found.toList() else FALLBACK_TIERS
}

private val BRANDS = mapOf("deepseek" to "DeepSeek", "gpt" to "GPT", "glm" to "GLM", "minimax" to "MiniMax", "mimo" to "MiMo", "xai" to "xAI")
private val ONE_OR_TWO_DIGITS = Regex("\\d{1,2}")

/**
 * A model id as a short label ("claude-opus-5-5" is "Opus 5.5", "opencode-go/deepseek-v4.1-flash" is "DeepSeek V4.1
 * Flash"); nothing is the CLI's own default. The cases are `shared/model-label/cases.json`, held to by the desktop's
 * `modelLabel` too (`ModelLabelTest`).
 */
fun modelLabel(model: String): String {
    var m = model.trim().lowercase()
    if (m.isEmpty()) return "CLI default"
    m = m.substringAfterLast('/').removePrefix("claude-").replace(Regex("-\\d{8}$"), "").removeSuffix("-free")
    val words = ArrayList<String>()
    for (w in m.split('-').filter { it.isNotEmpty() }) {
        val last = words.lastOrNull()
        // `5-5` is one version, 5.5.
        if (last != null && ONE_OR_TWO_DIGITS.matches(w) && ONE_OR_TWO_DIGITS.matches(last)) words[words.lastIndex] = "$last.$w" else words.add(w)
    }
    return words.joinToString(" ") { w ->
        BRANDS[w] ?: if (Regex("^v\\d").containsMatchIn(w)) w.uppercase() else w.replaceFirstChar { it.uppercase() }
    }
}

/**
 * "Opus 5.5 · high" for a card: the model's label and the effort: the model and effort are the ones the agent names, else the ones its CLI said it
 * runs on (`observed_model`, `observed_effort`, for an agent on "the CLI's default"); "claude default" when neither has
 * said which model.
 */
fun modelLine(a: Agent): String {
    val model = a.model.ifEmpty { a.observedModel }
    val effort = a.effort.ifEmpty { a.observedEffort }
    return listOf(if (model.isEmpty()) "${a.kind} default" else modelLabel(model), effort).filter { it.isNotEmpty() }.joinToString(" · ")
}

/**
 * The models to offer an agent of a CLI: the ones its tiers try (`tiers.<cli>.<tier>.model`, a list of ids, which is how
 * Claude's opus, sonnet, haiku and fable are known: its CLI lists none) and the host's own list (`CheckModels`), once each.
 */
fun modelChoices(settings: Map<String, Setting>, kind: String, families: List<String>): List<String> {
    val out = ArrayList<String>()
    fun add(m: String) { if (m.isNotEmpty() && out.none { it.equals(m, ignoreCase = true) }) out.add(m) }
    val key = Regex("^tiers\\.([^.]+)\\.[^.]+\\.model$")
    for ((k, s) in settings) {
        if (key.find(k)?.groupValues?.get(1) != kind || !s.hasValue()) continue
        val v = s.value
        if (v.hasListValue()) v.listValue.valuesList.forEach { if (it.hasStringValue()) add(it.stringValue) }
        else if (v.hasStringValue()) add(v.stringValue)
    }
    families.forEach(::add)
    return out
}

/** The providers of [models], the agent's own first, in the order each first appears. */
/** The listed model an agent runs on: the longest name its model contains (`gpt-5-codex` is not also `gpt-5`). */
fun currentModel(model: String, models: List<String>): String? {
    val m = model.lowercase()
    return models.filter { m.isNotEmpty() && m.contains(it.lowercase()) }.maxByOrNull { it.length }
}

fun providersOf(kind: String, model: String, models: List<String>): List<Vendor> {
    val own = if (model.isNotEmpty()) vendorOfModel(model) else vendorOfKind(kind)
    val out = ArrayList<Vendor>()
    if (own != Vendor.Other) out.add(own)
    for (m in models) { val v = vendorOfModel(m); if (v != Vendor.Other && v !in out) out.add(v) }
    return out.ifEmpty { listOf(vendorOfKind(kind)) }
}
