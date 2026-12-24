/**
 * Which vendor a CLI or a model belongs to, for the icon beside it. A CLI is known by its kind (`claude`, `agy`,
 * `opencode`, `copilot`, `codex`, `cursor`); a model by its name, since every CLI can run another vendor's model.
 */
export type Vendor =
  | 'claude'
  | 'gemini'
  | 'openai'
  | 'opencode'
  | 'copilot'
  | 'cursor'
  | 'deepseek'
  | 'moonshot'
  | 'zai'
  | 'qwen'
  | 'minimax'
  | 'xiaomi'
  | 'xai'
  | 'tencent'
  | 'meituan'
  | 'nvidia'
  | 'stepfun'
  | 'mistral'
  | 'reflection'
  | 'local'
  | 'other'

const KIND: Record<string, Vendor> = { claude: 'claude', agy: 'gemini', opencode: 'opencode', copilot: 'copilot', codex: 'openai', cursor: 'cursor' }

/** The vendor of a CLI kind; `other` for one this app does not know. */
export const vendorOfKind = (kind: string): Vendor => KIND[kind.trim().toLowerCase()] ?? 'other'

/**
 * A model's vendor by its provider prefix or family words (`deepseek`, `claude`/`opus`, `gpt`/`codex`, `gemini`/`neon`,
 * `kimi`, `glm`, `qwen`, `minimax`, `mimo`, `grok`, `hy*`/`hunyuan`, `longcat`, `nemotron`, `step-*`, `mistral`, `beam`). A word like
 * `flash` or `pro` names an effort, not a vendor, so it is never matched.
 */
const MODEL_PROVIDERS: [RegExp, Vendor][] = [
  // A local engine's model (`local/qwen4-35b-a3b`) first: it runs on the host, whoever made it.
  [/^local\//, 'local'],
  // DeepSeek first: its models are named `deepseek-v4-flash` and `-pro`, which other families also use.
  [/deepseek/, 'deepseek'],
  [/(^|[^a-z])(claude|opus|sonnet|haiku|fable)([^a-z]|$)/, 'claude'],
  // OpenAI before Gemini: `gpt-5-pro` and `o3-pro` carry a bare `pro`.
  [/^(gpt|o\d|codex|chatgpt)|[-/](gpt|codex)/, 'openai'],
  [/gemini|neon|carbon|argon|hydrogen|helium/, 'gemini'],
  [/kimi|moonshot/, 'moonshot'],
  [/(^|[/_.-])glm([/_.-]|$)|z\.ai|zhipu/, 'zai'],
  [/qwen/, 'qwen'],
  [/minimax/, 'minimax'],
  [/(^|[/_.-])mimo([/_.-]|$)|xiaomi/, 'xiaomi'],
  [/grok|\bxai\b/, 'xai'],
  [/(^|[/_.-])hy\d|hunyuan|tencent/, 'tencent'],
  [/longcat|meituan/, 'meituan'],
  [/nemotron|nvidia/, 'nvidia'],
  [/(^|[/_.-])step-\d|stepfun/, 'stepfun'],
  [/mistral|ministral|devstral|codestral|magistral/, 'mistral'],
  [/(^|[/_.-])beam([/_.-]|$)/, 'reflection'],
]

/** The vendor of a model by its name or family (`claude-sonnet-5-5`, `opus`, `gemini-4-neon-high`, `gpt-5`), or `other`. */
export function vendorOfModel(model: string): Vendor {
  const m = model.trim().toLowerCase()
  if (!m) return 'other'
  for (const [pattern, vendor] of MODEL_PROVIDERS) if (pattern.test(m)) return vendor
  return 'other'
}

export const VENDOR_NAME: Record<Vendor, string> = {
  claude: 'Anthropic Claude',
  gemini: 'Google Gemini',
  openai: 'OpenAI',
  opencode: 'OpenCode',
  copilot: 'GitHub Copilot',
  cursor: 'Grok Build',
  deepseek: 'DeepSeek',
  moonshot: 'Moonshot AI',
  zai: 'Z.ai',
  qwen: 'Alibaba Qwen',
  minimax: 'MiniMax',
  xiaomi: 'Xiaomi',
  xai: 'xAI',
  tencent: 'Tencent',
  meituan: 'Meituan',
  nvidia: 'NVIDIA',
  stepfun: 'StepFun',
  mistral: 'Mistral AI',
  reflection: 'Reflection AI',
  local: 'Local engine',
  other: 'Unknown vendor',
}

/**
 * The vendor an agent's icon shows: the plan its usage is billed to, which today is its CLI's (`claude` and `agy` bill
 * Anthropic and Google, OpenCode and Copilot their plans). One exception: a Claude agent whose model is another
 * provider's is routed through OpenCode Go (ANTHROPIC_BASE_URL to opencode.ai), so it bills OpenCode; until the daemon
 * reports the pool, a known non-Claude model id is the only sign of it. A local engine's model (`local/…`) bills nobody:
 * it shows the local mark on any CLI. A model the app does not know keeps the CLI's.
 */
export function vendorOf(kind: string, model = ''): Vendor {
  const byKind = vendorOfKind(kind)
  const byModel = vendorOfModel(model)
  if (byModel === 'local') return 'local'
  if (byKind === 'claude' && byModel !== 'claude' && byModel !== 'other') return 'opencode'
  return byKind
}

/** The vendor of a model shown on its own (a model chip): its maker, or its CLI's where the maker is unknown or has no mark we may show (Meta and OpenAI allow theirs only with permission). */
export function modelVendor(kind: string, model = ''): Vendor {
  const byModel = vendorOfModel(model)
  return byModel === 'other' || byModel === 'openai' ? vendorOfKind(kind) : byModel
}
