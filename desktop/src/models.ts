import { jsonOf } from './prefs'
import type { Agent, Setting } from './gen/agentmesh/v1/types_pb'
import { vendorOfKind, vendorOfModel, type Vendor } from './vendor'

/** The effort levels the host takes, lowest first (`daemon/internal/settings/schema.go`, `Efforts`). */
export const EFFORTS = ['low', 'medium', 'high', 'xhigh', 'max'] as const

/** An effort level for a menu: sentence case, "xhigh" in words ("Extra high"). */
export const effortLabel = (effort: string): string => (effort === 'xhigh' ? 'Extra high' : effort.charAt(0).toUpperCase() + effort.slice(1))

/** The model an agent runs on: the one it names, else the one its CLI said it runs on (an agent on "the CLI's default"). */
export const shownModel = (a: Pick<Agent, 'model'> & Partial<Pick<Agent, 'observedModel'>>): string => a.model || a.observedModel || ''
/** The effort an agent runs at: the one it names, else the one its CLI said it runs at. */
export const shownEffort = (a: Pick<Agent, 'effort'> & Partial<Pick<Agent, 'observedEffort'>>): string => a.effort || a.observedEffort || ''

/** "claude · Sonnet · high": the CLI, model and effort an agent runs on, as far as the host says. */
export function runsOn(a: Pick<Agent, 'kind' | 'model' | 'effort'> & Partial<Pick<Agent, 'observedModel' | 'observedEffort'>>): string {
  const model = shownModel(a)
  return [a.kind, model && modelLabel(model), shownEffort(a)].filter(Boolean).join(' · ')
}

/** "Opus 5.5 · high": the model as a label (or "claude default" when neither the agent nor its CLI has said which) and the effort when it has one, as one line of text. Android's `modelLine`. */
export function modelLine(a: Pick<Agent, 'kind' | 'model' | 'effort'> & Partial<Pick<Agent, 'observedModel' | 'observedEffort'>>): string {
  const model = shownModel(a)
  return [model ? modelLabel(model) : `${a.kind || 'CLI'} default`, shownEffort(a)].filter(Boolean).join(' · ')
}

/** What a reopen under way will run on, for "switching to …" (the host fills the model and effort it resolved). */
export function pendingText(a: Pick<Agent, 'pendingReopen' | 'model' | 'effort'>): string {
  const r = a.pendingReopen
  if (!r || (!r.model && !r.effort)) return ''
  const model = r.model && r.model !== a.model ? r.model : ''
  const effort = r.effort && r.effort !== a.effort ? `${r.effort} effort` : ''
  const to = [model, effort].filter(Boolean).join(' at ')
  const why = r.why ? ` (${r.why})` : ''
  return to ? `Switching to ${to}${why}…` : `Reopening${why}…`
}

/** A host's refusal as its words, without the code in front of it (`[failed_precondition] x already runs on …`). */
export const refusal = (e: unknown): string => (e instanceof Error ? e.message.replace(/^\[[a-z_]+\]\s*/, '') : String(e))

/** The families the host lists for a CLI kind, from a `CheckModels` answer. */
export function familiesOf(kinds: Array<{ kind: string; listed: Array<{ family: string }> }>, kind: string): string[] {
  return kinds.find((k) => k.kind === kind)?.listed.map((l) => l.family) ?? []
}

/** What a new lead on a CLI runs on when none is named, from a `CheckModels` answer (empty for the CLI's own). */
export function leadDefault(kinds: Array<{ kind: string; defaultModel?: string; defaultEffort?: string }>, kind: string): { model: string; effort: string } {
  const found = kinds.find((k) => k.kind === kind)
  return { model: found?.defaultModel ?? '', effort: found?.defaultEffort ?? '' }
}

const BRANDS: Record<string, string> = { deepseek: 'DeepSeek', gpt: 'GPT', glm: 'GLM', minimax: 'MiniMax', mimo: 'MiMo', xai: 'xAI' }

/**
 * A model id as a short label ("claude-opus-5-5" is "Opus 5.5", "opencode-go/deepseek-v4.1-flash" is "DeepSeek V4.1
 * Flash"); nothing is the CLI's own default. The cases are `shared/model-label/cases.json`, which Android's
 * `modelLabel` reads too.
 */
export function modelLabel(model: string): string {
  let m = model.trim().toLowerCase()
  if (!m) return 'CLI default'
  m = m.slice(m.lastIndexOf('/') + 1).replace(/^claude-/, '').replace(/-\d{8}$/, '').replace(/-free$/, '')
  const words: string[] = []
  for (const w of m.split('-').filter(Boolean)) {
    const last = words[words.length - 1]
    // `5-5` is one version, 5.5.
    if (/^\d{1,2}$/.test(w) && last && /^\d{1,2}$/.test(last)) words[words.length - 1] = `${last}.${w}`
    else words.push(w)
  }
  return words.map((w) => BRANDS[w] ?? (/^v\d/.test(w) ? w.toUpperCase() : w.charAt(0).toUpperCase() + w.slice(1))).join(' ')
}

/**
 * The models to offer an agent of a CLI: the ones its tiers try (`tiers.<cli>.<tier>.model`, which is how Claude's
 * opus, sonnet, haiku and fable are known: its CLI lists none) and the host's own list (`CheckModels`), once each.
 */
export function modelChoices(settings: Record<string, Setting>, kind: string, families: string[]): string[] {
  const out: string[] = []
  const add = (m: unknown) => {
    if (typeof m === 'string' && m && !out.some((x) => x.toLowerCase() === m.toLowerCase())) out.push(m)
  }
  for (const [key, s] of Object.entries(settings)) {
    const m = /^tiers\.([^.]+)\.[^.]+\.model$/.exec(key)
    if (m?.[1] !== kind) continue
    const chain = jsonOf(s)
    if (Array.isArray(chain)) chain.forEach(add)
  }
  families.forEach(add)
  return out
}

/** The providers of a list of models, in the order they first appear; the agent's own comes first. */
export function providersOf(kind: string, model: string, models: string[]): Vendor[] {
  const own: Vendor = model ? vendorOfModel(model) : vendorOfKind(kind)
  const out: Vendor[] = own === 'other' ? [] : [own]
  for (const m of models) {
    const v = vendorOfModel(m)
    if (v !== 'other' && !out.includes(v)) out.push(v)
  }
  return out.length > 0 ? out : [vendorOfKind(kind)]
}

/** The listed model an agent runs on: the longest name its model contains (`gpt-5-codex` is not also `gpt-5`). */
export function currentModel(model: string, models: string[]): string | undefined {
  const m = model.toLowerCase()
  return models.filter((f) => !!m && m.includes(f.toLowerCase())).sort((a, b) => b.length - a.length)[0]
}
