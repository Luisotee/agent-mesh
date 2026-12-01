import { create } from '@bufbuild/protobuf'
import { describe, expect, it } from 'vitest'
import { AgentSchema, ReopenSchema } from './gen/agentmesh/v1/types_pb'
import fs from 'node:fs'
import path from 'node:path'
import { fromJson } from '@bufbuild/protobuf'
import { ValueSchema } from '@bufbuild/protobuf/wkt'
import { SettingSchema$ as SettingDescriptor } from './gen/agentmesh/v1/types_pb'
import { currentModel, familiesOf, modelChoices, modelLabel, pendingText, providersOf, refusal, runsOn } from './models'

describe('models', () => {
  it('says what an agent runs on', () => {
    expect(runsOn(create(AgentSchema, { kind: 'claude', model: 'sonnet', effort: 'high' }))).toBe('claude · sonnet · high')
    expect(runsOn(create(AgentSchema, { kind: 'agy' }))).toBe('agy')
  })

  it('says what a reopen under way will run, naming only what changes', () => {
    const a = (reopen?: Parameters<typeof create<typeof ReopenSchema>>[1]) => create(AgentSchema, { model: 'sonnet', effort: 'high', pendingReopen: reopen ? create(ReopenSchema, reopen) : undefined })
    expect(pendingText(a())).toBe('')
    expect(pendingText(a({ model: 'opus', effort: 'high', why: 'moved' }))).toBe('Switching to opus (moved)…')
    expect(pendingText(a({ model: 'sonnet', effort: 'max', why: 'moved' }))).toBe('Switching to max effort (moved)…')
    expect(pendingText(a({ model: 'opus', effort: 'max' }))).toBe('Switching to opus at max effort…')
    expect(pendingText(a({ model: 'sonnet', effort: 'high', why: 'resumed' }))).toBe('Reopening (resumed)…')
  })

  it('shows the host\'s words for a refusal, without its code', () => {
    expect(refusal(new Error('[failed_precondition] app-fix already runs on opus at high effort'))).toBe('app-fix already runs on opus at high effort')
    expect(refusal('plain')).toBe('plain')
  })

  it('lists the families of one kind', () => {
    const kinds = [{ kind: 'claude', listed: [{ family: 'opus' }, { family: 'sonnet' }] }, { kind: 'agy', listed: [{ family: 'neon' }] }]
    expect(familiesOf(kinds, 'claude')).toEqual(['opus', 'sonnet'])
    expect(familiesOf(kinds, 'copilot')).toEqual([])
  })
})

describe('modelLabel', () => {
  // The cases are shared with Android's `ModelLabelTest`.
  const file = path.resolve(import.meta.dirname, '../../shared/model-label/cases.json')
  const { cases } = JSON.parse(fs.readFileSync(file, 'utf8')) as { cases: Array<{ model: string; label: string }> }
  it.each(cases)('$model is "$label"', ({ model, label }) => {
    expect(modelLabel(model)).toBe(label)
  })
})

describe('the model choices', () => {
  const chain = (key: string, v: string[]) => [key, create(SettingDescriptor, { key, value: fromJson(ValueSchema, v), isSet: true })] as const

  it('joins the models a CLI\'s tiers try with the host\'s list, once each, and takes no other CLI\'s', () => {
    const settings = Object.fromEntries([chain('tiers.claude.mid.model', ['sonnet']), chain('tiers.claude.strong.model', ['opus', 'Sonnet']), chain('tiers.agy.mid.model', ['hydrogen'])])
    expect(modelChoices(settings, 'claude', ['opus', 'haiku'])).toEqual(['sonnet', 'opus', 'haiku'])
  })

  it('names the providers the models come from, the agent\'s own first', () => {
    expect(providersOf('agy', 'neon', ['hydrogen', 'opus', 'neon'])).toEqual(['gemini', 'claude'])
    expect(providersOf('claude', '', [])).toEqual(['claude'])
    expect(providersOf('claude', 'kimi-k3', ['opus'])).toEqual(['moonshot', 'claude'])
  })

  it('finds the listed model an agent runs on by the longest name its model contains', () => {
    expect(currentModel('gpt-5-codex', ['gpt-5', 'gpt-5-codex'])).toBe('gpt-5-codex')
    expect(currentModel('', ['opus'])).toBeUndefined()
  })
})
