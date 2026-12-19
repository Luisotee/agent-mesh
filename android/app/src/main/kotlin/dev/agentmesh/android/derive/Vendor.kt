package dev.agentmesh.android.derive

/**
 * Which vendor a CLI or a model belongs to, for the icon beside it: the desktop's `vendor.ts`, case for case
 * (`VendorTest`). A CLI is known by its kind; a model by its name, since every CLI can run another vendor's model.
 */
enum class Vendor(val label: String) {
    Claude("Anthropic Claude"), Gemini("Google Gemini"), OpenAI("OpenAI"), OpenCode("OpenCode"), Copilot("GitHub Copilot"), Cursor("Grok Build"),
    DeepSeek("DeepSeek"), Moonshot("Moonshot AI"), Zai("Z.ai"), Qwen("Alibaba Qwen"), MiniMax("MiniMax"), Xiaomi("Xiaomi"),
    Xai("xAI"), Tencent("Tencent"), Meituan("Meituan"), Nvidia("NVIDIA"), Stepfun("StepFun"), Local("Local engine"), Other("Unknown vendor"),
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

/**
 * The vendor of a model by its provider prefix or family words (`deepseek`, `claude`/`opus`, `gpt`/`codex`,
 * `gemini`/`neon`, `kimi`, `glm`, `qwen`, `minimax`, `mimo`, `grok`, `hy*`/`hunyuan`, `longcat`, `nemotron`, `step-*`),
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
        else -> Vendor.Other
    }
}

/**
 * The vendor an agent's icon shows: the plan its usage is billed to, which today is its CLI's (`claude` and `agy` bill
 * Anthropic and Google, OpenCode and Copilot their plans). One exception: a Claude agent whose model is another
 * provider's is routed through OpenCode Go (ANTHROPIC_BASE_URL to opencode.ai), so it bills OpenCode; until the daemon
 * reports the pool, a known non-Claude model id is the only sign of it. A local engine's model (`local/…`) bills nobody:
 * it shows the local mark on any CLI. A model the app does not know keeps the CLI's.
 */
fun vendorOf(kind: String, model: String = ""): Vendor {
    val byKind = vendorOfKind(kind)
    val byModel = vendorOfModel(model)
    if (byModel == Vendor.Local) return Vendor.Local
    if (byKind == Vendor.Claude && byModel != Vendor.Claude && byModel != Vendor.Other) return Vendor.OpenCode
    return byKind
}

/** The vendor of a model shown on its own (a model chip): the model's provider, else the CLI's own. */
fun modelVendor(kind: String, model: String = ""): Vendor {
    val byModel = vendorOfModel(model)
    return if (byModel == Vendor.Other) vendorOfKind(kind) else byModel
}
