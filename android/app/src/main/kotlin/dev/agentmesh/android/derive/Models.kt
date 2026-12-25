package dev.agentmesh.android.derive

import dev.agentmesh.android.lang.t

import dev.agentmesh.gen.agentmesh.v1.Agent
import dev.agentmesh.gen.agentmesh.v1.CliModels
import dev.agentmesh.gen.agentmesh.v1.ModelChoice
import dev.agentmesh.gen.agentmesh.v1.ModelMove

/** The effort levels the host takes, lowest first (`daemon/internal/settings/schema.go`, `Efforts`). */
val EFFORTS = listOf("low", "medium", "high", "xhigh", "max")

/** An effort in words ("Extra high"), as the desktop's `effortLabel` writes it. */
fun effortLabel(effort: String): String = when (effort) {
    "low" -> t("Low")
    "medium" -> t("Medium")
    "high" -> t("High")
    "xhigh" -> t("Extra high")
    "max" -> t("Max")
    else -> effort.replaceFirstChar { it.uppercase() }
}

/** What a reopen under way will run on, for "Switching to …" (the host fills the model and effort it resolved). */
fun pendingText(a: Agent): String {
    if (!a.hasPendingReopen()) return ""
    val r = a.pendingReopen
    if (r.model.isEmpty() && r.effort.isEmpty()) return ""
    val model = if (r.model.isNotEmpty() && r.model != a.model) r.model else ""
    val effort = if (r.effort.isNotEmpty() && r.effort != a.effort) r.effort else ""
    val why = r.why.isNotEmpty()
    return when {
        model.isNotEmpty() && effort.isNotEmpty() ->
            if (why) t("Switching to {model} at {effort} effort ({why})…", "model" to model, "effort" to effort, "why" to r.why)
            else t("Switching to {model} at {effort} effort…", "model" to model, "effort" to effort)
        model.isNotEmpty() ->
            if (why) t("Switching to {model} ({why})…", "model" to model, "why" to r.why)
            else t("Switching to {model}…", "model" to model)
        effort.isNotEmpty() ->
            if (why) t("Switching to {effort} effort ({why})…", "effort" to effort, "why" to r.why)
            else t("Switching to {effort} effort…", "effort" to effort)
        else -> if (why) t("Reopening ({why})…", "why" to r.why) else t("Reopening…")
    }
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
    if (m.isEmpty()) return t("CLI default")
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

/** The model an agent runs on, by name. Antigravity's ids end in their effort, which is left out where [effort] is said beside it. */
fun modelName(kind: String, model: String, effort: String): String =
    if (model.isEmpty()) t("{cli} default", "cli" to kind) else modelLabel(if (kind == "agy" && effort.isNotEmpty()) model.removeSuffix("-${effort.lowercase()}") else model)

/**
 * "Opus 5.5 high" for a card: the model's label and the effort: the model and effort are the ones the agent names, else the ones its CLI said it
 * runs on (`observed_model`, `observed_effort`, for an agent on "the CLI's default"); "claude default" when neither has
 * said which model.
 */
fun modelLine(a: Agent): String {
    val model = a.model.ifEmpty { a.observedModel }
    val effort = a.effort.ifEmpty { a.observedEffort }
    return listOf(modelName(a.kind, model, effort), effort).filter { it.isNotEmpty() }.joinToString(" ")
}

/** The listed model an agent runs on: the longest name its model contains (`gpt-5-codex` is not also `gpt-5`). */
fun currentModel(model: String, models: List<String>): String? {
    val m = model.lowercase()
    return models.filter { m.isNotEmpty() && m.contains(it.lowercase()) }.maxByOrNull { it.length }
}

/** A model's name in the model changer: its label, and Copilot's `auto` as a word. */
fun choiceLabel(id: String): String = if (id == "auto") t("Auto") else modelLabel(id)

/** "Opus 5.5 · High": what a pick naming no model runs on (`ListModelChoices`), or "Automatic" when the host can't say. */
fun defaultLine(c: CliModels?): String {
    val d = c?.default
    if (d == null || d.model.isEmpty()) return if (d != null && d.effort.isNotEmpty()) t("Automatic, {effort}", "effort" to effortLabel(d.effort)) else t("Automatic")
    val model = choiceLabel(d.model)
    return if (d.effort.isNotEmpty()) t("{model} {effort}", "model" to model, "effort" to effortLabel(d.effort)) else model
}

/** The efforts a model takes on a CLI, as the host lists them; every level for a model it doesn't list. */
fun effortsOf(c: CliModels?, model: String): List<String> {
    if (c == null) return EFFORTS
    val id = model.ifEmpty { c.default.model }
    val ids = c.modelsList.map { it.id }
    val listed = c.modelsList.firstOrNull { it.id == id } ?: currentModel(id, ids)?.let { cur -> c.modelsList.firstOrNull { it.id == cur } }
    return listed?.effortsList ?: EFFORTS
}

/** The effort that stays when another model is picked: the one there was where the new model takes it, else none (the host picks). */
fun keptEffort(c: CliModels?, model: String, effort: String): String = effort.takeIf { it in effortsOf(c, model) }.orEmpty()

/** Why a CLI can't be picked here: not installed or logged out, or a move this agent can't make. */
fun cliRefusal(c: CliModels): String? = c.unavailable.ifEmpty { if (c.move == ModelMove.MODEL_MOVE_REFUSED) c.moveNote else "" }.ifEmpty { null }

/** A model row's hint: why it can't be picked, what it is, that it is the default, or that the CLI doesn't list it now. */
fun rowHint(c: CliModels, m: ModelChoice): String = when {
    m.whyNot.isNotEmpty() -> m.whyNot
    m.note.isNotEmpty() -> m.note
    m.id == c.default.model -> t("default")
    c.modelsList.any { it.listed } && !m.listed -> t("not listed now")
    else -> ""
}
