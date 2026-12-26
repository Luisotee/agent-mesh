package dev.agentmesh.android.derive

import dev.agentmesh.gen.agentmesh.v1.ElicitationField
import dev.agentmesh.gen.agentmesh.v1.ElicitationValue
import dev.agentmesh.gen.agentmesh.v1.PendingPermission
import dev.agentmesh.gen.agentmesh.v1.PromptAnswer
import dev.agentmesh.gen.agentmesh.v1.PromptQuestion

/**
 * The prompts the host holds for the user (`ListPermissions`, `for_user`): a question an agent asked with its
 * AskUserQuestion tool, a plan to approve, a tool it wants to run. Pure functions over them, so what a form sends back is
 * checked without a screen. The desktop's `prompts.ts`, with its rules.
 */

/** What the user chose for one question: the options picked, and the text written under "Other". */
data class Pick(val labels: List<String>, val other: String)

typealias Picks = Map<String, Pick>

private val NONE = Pick(emptyList(), "")

private fun of(picks: Picks, q: PromptQuestion): Pick = picks[q.question] ?: NONE

/** The prompts of one agent only the user answers. */
fun promptsFor(permissions: List<PendingPermission>, agentId: String): List<PendingPermission> =
    permissions.filter { it.forUser && it.agentId == agentId }

/** Picks an option: a single choice replaces what was chosen (and the text written, another choice), a multi-select toggles. */
fun pickOption(picks: Picks, q: PromptQuestion, label: String): Picks {
    val cur = of(picks, q)
    if (!q.multiSelect) return picks + (q.question to Pick(listOf(label), ""))
    val labels = if (label in cur.labels) cur.labels - label else cur.labels + label
    return picks + (q.question to cur.copy(labels = labels))
}

/** Writes under "Other": for a single choice that is the answer instead of an option, for a multi-select it joins the options. */
fun writeOther(picks: Picks, q: PromptQuestion, text: String): Picks {
    val cur = of(picks, q)
    val labels = if (!q.multiSelect && text.trim().isNotEmpty()) emptyList() else cur.labels
    return picks + (q.question to Pick(labels, text))
}

fun isAnswered(q: PromptQuestion, picks: Picks): Boolean {
    val p = of(picks, q)
    return p.labels.isNotEmpty() || p.other.trim().isNotEmpty()
}

/** Whether every question has an answer: Send waits for it. */
fun isComplete(questions: List<PromptQuestion>, picks: Picks): Boolean = questions.all { isAnswered(it, picks) }

/** The answers as `DecidePermission` takes them: one for each question, the text written trimmed. */
fun answersOf(questions: List<PromptQuestion>, picks: Picks): List<PromptAnswer> = questions.map { q ->
    val p = of(picks, q)
    PromptAnswer.newBuilder().setQuestion(q.question).addAllLabels(p.labels).setOther(p.other.trim()).build()
}

/** The option a preview is of: the one being looked at, else the chosen one, else the first. */
fun previewed(q: PromptQuestion, picks: Picks, peek: String? = null): String? {
    val label = peek ?: of(picks, q).labels.firstOrNull()
    return q.optionsList.firstOrNull { it.label == label }?.label ?: q.optionsList.firstOrNull()?.label
}

/** The preview to show beside a question's options. */
fun previewOf(q: PromptQuestion, picks: Picks, peek: String? = null): String {
    val label = previewed(q, picks, peek)
    return q.optionsList.firstOrNull { it.label == label }?.preview.orEmpty()
}

/** Whether any option of a question has a preview (then the options and the preview sit side by side). */
fun hasPreviews(q: PromptQuestion): Boolean = q.optionsList.any { it.preview.isNotEmpty() }

/**
 * The answers Claude recorded for a question call, from its result (`Your questions have been answered: "Q"="A", …` from the
 * terminal, `The user answered: "Q"="A", …` from an app), by question text. Empty when the text has no such pairs (a
 * dismissed question, a result in another shape): the card shows the text itself.
 */
fun answersFromResult(text: String, questions: List<PromptQuestion>): Map<String, String> {
    val out = LinkedHashMap<String, String>()
    for (q in questions) {
        val at = text.indexOf("\"${q.question}\"=\"")
        if (at < 0) continue
        val start = at + q.question.length + 4
        // The answer ends at the `", "` that starts the next pair (or at the closing quote of the last).
        val next = questions.map { text.indexOf("\", \"${it.question}\"=\"", start) }.filter { it >= 0 }
        val end = if (next.isNotEmpty()) next.min() else text.lastIndexOf("\". ")
        val stop = if (end >= 0) end else text.lastIndexOf('"')
        if (stop >= start) out[q.question] = text.substring(start, stop)
    }
    return out
}

/** What the user typed or chose for each field of an MCP server's form, by field name: one value, or the options of a multi-select. */
typealias FormValues = Map<String, List<String>>

/** The form as the server's schema defaults have it: the start of what the user edits (a boolean with no default is `false`). */
fun defaultValues(fields: List<ElicitationField>): FormValues =
    fields.associate { f -> f.name to if (f.defaultsCount > 0) f.defaultsList.toList() else if (f.type == "boolean") listOf("false") else emptyList() }

private fun given(values: FormValues, f: ElicitationField): List<String> = values[f.name].orEmpty().filter { it.isNotBlank() }

/** Whether every required field has a value: Accept waits for it (the host checks the types and limits and says what is wrong). */
fun isFilled(fields: List<ElicitationField>, values: FormValues): Boolean = fields.all { !it.required || given(values, it).isNotEmpty() }

/** The values as `DecidePermission` takes them: one for each field given, a field left empty left out. */
fun valuesOf(fields: List<ElicitationField>, values: FormValues): List<ElicitationValue> =
    fields.mapNotNull { f ->
        val v = given(values, f)
        if (v.isEmpty()) null else ElicitationValue.newBuilder().setName(f.name).addAllValues(v).build()
    }
