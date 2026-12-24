import { describe, expect, it, vi } from 'vitest'
import type { MenuEntry } from './ui/menu'
import { modelMenuEntries, type ModelMenuInput } from './model-menu'

const labels = (e: MenuEntry[]) => e.map((x) => (x === 'separator' ? '—' : 'heading' in x ? `# ${x.heading}` : 'loading' in x ? '…' : x.label))
const sub = (e: MenuEntry[], label: string): MenuEntry[] => {
  const x = e.find((y) => typeof y === 'object' && 'submenu' in y && y.label === label)
  if (!x || typeof x !== 'object' || !('submenu' in x)) throw new Error(`no submenu ${label}`)
  return x.submenu
}
const action = (e: MenuEntry[], label: string) => {
  const x = e.find((y) => typeof y === 'object' && 'onSelect' in y && y.label === label)
  if (!x || typeof x !== 'object' || !('onSelect' in x)) throw new Error(`no action ${label}`)
  return x
}

const models: Record<string, string[]> = { claude: ['opus', 'sonnet'], agy: ['neon', 'hydrogen', 'opus'], opencode: ['deepseek-v4', 'glm-5.3', 'kimi-k3'] }
const input = (o: Partial<ModelMenuInput> = {}): ModelMenuInput => ({ kinds: ['claude'], kind: 'claude', model: 'sonnet', effort: 'high', modelsOf: (k) => models[k] ?? [], onModel: vi.fn(), onEffort: vi.fn(), ...o })

describe('modelMenuEntries', () => {
  it('a draft of several CLIs lists them at the top, each opening Default and its models, then the effort', () => {
    const onModel = vi.fn()
    const e = modelMenuEntries(input({ draft: true, kinds: ['claude', 'agy'], model: '', effort: '', onModel }))
    expect(labels(e)).toEqual(['Claude', 'agy', '—', 'Effort'])
    expect(labels(sub(e, 'Claude'))).toEqual(['Default', 'Opus', 'Sonnet'])
    // agy's models come from two vendors: headings, no third level.
    expect(labels(sub(e, 'agy'))).toEqual(['Default', '# Google Gemini', 'Neon', 'Hydrogen', '# Anthropic Claude', 'Opus'])
    expect(labels(sub(e, 'Effort'))).toEqual(['Default', 'Low', 'Medium', 'High', 'Extra high', 'Max'])
    // A pick says its CLI: another CLI's model changes both.
    action(sub(e, 'agy'), 'Hydrogen').onSelect()
    expect(onModel).toHaveBeenCalledWith('agy', 'hydrogen')
    action(sub(e, 'Claude'), 'Default').onSelect()
    expect(onModel).toHaveBeenLastCalledWith('claude', '')
  })

  it('marks the current CLI by its model as a hint, and the current model and effort as checked', () => {
    const e = modelMenuEntries(input({ draft: true, kinds: ['claude', 'agy'], model: 'sonnet', effort: 'low' }))
    const claude = e.find((x) => typeof x === 'object' && 'label' in x && x.label === 'Claude')!
    expect(claude).toMatchObject({ hint: 'Sonnet' })
    expect(e.find((x) => typeof x === 'object' && 'label' in x && x.label === 'agy')).toMatchObject({ hint: undefined })
    expect(sub(e, 'Claude').filter((x) => typeof x === 'object' && 'checked' in x && x.checked).map((x) => (x as { label: string }).label)).toEqual(['Sonnet'])
    expect(sub(e, 'Effort').filter((x) => typeof x === 'object' && 'checked' in x && x.checked).map((x) => (x as { label: string }).label)).toEqual(['Low'])
    // A default model is the checked "Default" of the current CLI only.
    const d = modelMenuEntries(input({ draft: true, kinds: ['claude', 'agy'], model: '' }))
    expect(sub(d, 'Claude')[0]).toMatchObject({ label: 'Default', checked: true })
    expect(sub(d, 'agy')[0]).toMatchObject({ label: 'Default', checked: false })
  })

  it('a live agent on one provider lists its models at the top level, then the effort and "Other model…"', () => {
    const onOther = vi.fn()
    const e = modelMenuEntries(input({ onOther }))
    expect(labels(e)).toEqual(['Opus', 'Sonnet', '—', 'Effort', 'Other model…'])
    expect(labels(sub(e, 'Effort'))).toEqual(['Low', 'Medium', 'High', 'Extra high', 'Max'])
    expect(e.find((x) => typeof x === 'object' && 'label' in x && x.label === 'Effort')).toMatchObject({ hint: 'High' })
    action(e, 'Other model…').onSelect()
    expect(onOther).toHaveBeenCalled()
  })

  it('a live agent whose CLI has several providers lists them, each opening its models', () => {
    const e = modelMenuEntries(input({ kinds: ['agy'], kind: 'agy', model: 'neon', effort: '' }))
    expect(labels(e)).toEqual(['Google Gemini', 'Anthropic Claude', '—', 'Effort'])
    expect(e[0]).toMatchObject({ hint: 'Neon' })
    expect(labels(sub(e, 'Google Gemini'))).toEqual(['Neon', 'Hydrogen'])
    expect(labels(sub(e, 'Anthropic Claude'))).toEqual(['Opus'])
  })

  it('shows a skeleton row while the host\'s models are read', () => {
    expect(labels(modelMenuEntries(input({ loading: true, modelsOf: () => [] })))).toEqual(['…', '—', 'Effort'])
    expect(labels(sub(modelMenuEntries(input({ draft: true, kinds: ['claude', 'agy'], loading: true })), 'agy')).at(-1)).toBe('…')
  })
})
