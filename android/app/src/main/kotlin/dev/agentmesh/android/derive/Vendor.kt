package dev.agentmesh.android.derive

import dev.agentmesh.android.lang.en

/**
 * Which vendor a CLI or a model belongs to, for the icon beside it: the desktop's `vendor.ts`, case for case
 * (`VendorTest`). A CLI is known by its kind; a model by its name, since every CLI can run another vendor's model.
 */
enum class Vendor(val label: String) {
    Claude(en("Anthropic Claude")), Gemini(en("Google Gemini")), OpenAI(en("OpenAI")), OpenCode(en("OpenCode")), Copilot(en("GitHub Copilot")), Cursor(en("Grok Build")),
    DeepSeek(en("DeepSeek")), Moonshot(en("Moonshot AI")), Zai(en("Z.ai")), Qwen(en("Alibaba Qwen")), MiniMax(en("MiniMax")), Xiaomi(en("Xiaomi")),
    Xai(en("xAI")), Tencent(en("Tencent")), Meituan(en("Meituan")), Nvidia(en("NVIDIA")), Stepfun(en("StepFun")), Mistral(en("Mistral AI")), Reflection(en("Reflection AI")), Local(en("Local engine")), Other(en("Unknown vendor")),
}

private val KIND = mapOf("claude" to Vendor.Claude, "agy" to Vendor.Gemini, "opencode" to Vendor.OpenCode, "copilot" to Vendor.Copilot, "codex" to Vendor.OpenAI, "cursor" to Vendor.Cursor)

fun vendorOfKind(kind: String): Vendor = KIND[kind.trim().lowercase()] ?: Vendor.Other

private val LOCAL = Regex("^local/")
private val DEEPSEEK = Regex("deepseek")
private val CLAUDE = Regex("(^|[^a-z])(claude|opus|sonnet|haiku|fable)([^a-z]|$)")
private val OPENAI = Regex("^(gpt|o\\d|codex|chatgpt)|[-/](gpt|codex)")
private val GEMINI = Regex("gemini|neon|carbon|argon|hydrogen|helium")
private val MOONSHOT = Regex("kimi|moonshot")
private val ZAI = Regex("(^|[/_.-])glm([/_.-]|$)|z\\.ai|zhipu")
private val QWEN = Regex("qwen")
private val MINIMAX = Regex("minimax")
private val XIAOMI = Regex("(^|[/_.-])mimo([/_.-]|$)|xiaomi")
private val XAI = Regex("grok|\\bxai\\b")
private val TENCENT = Regex("(^|[/_.-])hy\\d|hunyuan|tencent")
private val MEITUAN = Regex("longcat|meituan")
private val NVIDIA = Regex("nemotron|nvidia")
private val STEPFUN = Regex("(^|[/_.-])step-\\d|stepfun")
private val MISTRAL = Regex("mistral|ministral|devstral|codestral|magistral")
private val REFLECTION = Regex("(^|[/_.-])beam([/_.-]|$)")

/**
 * The vendor of a model by its provider prefix or family words (`deepseek`, `claude`/`opus`, `gpt`/`codex`,
 * `gemini`/`neon`, `kimi`, `glm`, `qwen`, `minimax`, `mimo`, `grok`, `hy*`/`hunyuan`, `longcat`, `nemotron`, `step-*`,
 * `mistral`, `beam`),
 * or Other. A word like `flash` or `pro` names an effort, not a vendor, so it is never matched.
 */
fun vendorOfModel(model: String): Vendor {
    val m = model.trim().lowercase()
    return when {
        m.isEmpty() -> Vendor.Other
        // A local engine's model (`local/qwen4-35b-a3b`) first: it runs on the host, whoever made it.
        LOCAL.containsMatchIn(m) -> Vendor.Local
        // DeepSeek first: its models are named `deepseek-v4-flash` and `-pro`, which other families also use.
        DEEPSEEK.containsMatchIn(m) -> Vendor.DeepSeek
        CLAUDE.containsMatchIn(m) -> Vendor.Claude
        // OpenAI before Gemini: `gpt-5-pro` and `o3-pro` carry a bare `pro`.
        OPENAI.containsMatchIn(m) -> Vendor.OpenAI
        GEMINI.containsMatchIn(m) -> Vendor.Gemini
        MOONSHOT.containsMatchIn(m) -> Vendor.Moonshot
        ZAI.containsMatchIn(m) -> Vendor.Zai
        QWEN.containsMatchIn(m) -> Vendor.Qwen
        MINIMAX.containsMatchIn(m) -> Vendor.MiniMax
        XIAOMI.containsMatchIn(m) -> Vendor.Xiaomi
        XAI.containsMatchIn(m) -> Vendor.Xai
        TENCENT.containsMatchIn(m) -> Vendor.Tencent
        MEITUAN.containsMatchIn(m) -> Vendor.Meituan
        NVIDIA.containsMatchIn(m) -> Vendor.Nvidia
        STEPFUN.containsMatchIn(m) -> Vendor.Stepfun
        MISTRAL.containsMatchIn(m) -> Vendor.Mistral
        REFLECTION.containsMatchIn(m) -> Vendor.Reflection
        else -> Vendor.Other
    }
}

/** The vendor whose mark stands beside a model, as in the desktop: its maker, or its CLI's where the maker is unknown or has no mark we may show (Meta and OpenAI allow theirs only with permission). */
fun modelVendor(kind: String, model: String = ""): Vendor {
    val byModel = vendorOfModel(model)
    return if (byModel == Vendor.Other || byModel == Vendor.OpenAI) vendorOfKind(kind) else byModel
}
