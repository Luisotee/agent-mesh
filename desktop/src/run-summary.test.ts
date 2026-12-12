import { create, type MessageInitShape } from '@bufbuild/protobuf'
import { describe, expect, it } from 'vitest'
import { PlanCostSchema, RoleCostSchema } from './gen/agentmesh/v1/report_pb'
import { isMode, modeSourceText, planLines, projectModeValue } from './run-summary'

describe('modes', () => {
  it('names where the mode comes from', () => {
    expect(modeSourceText('run')).toBe('Set for this run')
    expect(modeSourceText('project /w/app', 'budget', 'app')).toBe("Budget, from the app project's default")
    expect(modeSourceText('host', 'budget')).toBe('Budget, from the host default')
    expect(modeSourceText('project', 'budget')).toBe("Budget, from the project's default")
    expect(modeSourceText('host')).toBe('From the host default')
  })

  it("reads a project's mode for the select, none as inherit", () => {
    expect(projectModeValue('budget')).toBe('budget')
    expect(projectModeValue('')).toBe('inherit')
    expect(isMode('quality')).toBe(false)
    expect(isMode('budget')).toBe(true)
    expect(isMode('inherit')).toBe(false)
  })
})

describe('planLines', () => {
  const plan = (p: MessageInitShape<typeof PlanCostSchema>) => create(PlanCostSchema, { plan: 'claude', label: 'Claude', tokens: 1000n, roles: [create(RoleCostSchema, { role: 'root', tokens: 750n }), create(RoleCostSchema, { role: 'worker', tokens: 250n })], ...p })

  it('shows a measured share as is and an estimated one with ≈, each with the note that says how', () => {
    const m = planLines([plan({ percent: 12.4, percentBasis: 'measured', percentNote: 'Measured: 1% is 250k.' })])[0]!
    expect(m).toMatchObject({ percentText: '12%', basis: 'measured', percentNote: 'Measured: 1% is 250k.' })
    expect(planLines([plan({ percent: 4, percentBasis: 'estimated' })])[0]!.percentText).toBe('≈ 4%')
    expect(planLines([plan({ percent: 0.3, percentBasis: 'estimated' })])[0]!.percentText).toBe('≈ <1%')
  })

  it('shows the tokens on every line, with ≈ when the CLI records no exact count', () => {
    expect(planLines([plan({ tokens: 1_500_000n, tokensBasis: 'measured', tokensNote: 'Exact.' })])[0]).toMatchObject({ tokensText: '1.5M tokens', tokensNote: 'Exact.' })
    expect(planLines([plan({ plan: 'agy', tokens: 340_000n, tokensBasis: 'estimated' })])[0]!.tokensText).toBe('≈ 340k tokens')
  })

  it("says n/a, with the reason, when the plan has no window to take a share of, and gives each role's share of the tokens", () => {
    const [l] = planLines([plan({ plan: 'opencode-free', percentBasis: '', percentNote: 'No meter.', tokens: 1_500_000n, roles: [create(RoleCostSchema, { role: 'root', tokens: 1_125_000n }), create(RoleCostSchema, { role: 'worker', tokens: 375_000n })] })])
    expect(l).toMatchObject({ percentText: 'n/a', basis: 'none', percentNote: 'No meter.', tokensText: '1.5M tokens' })
    expect(l!.roles.map((r) => [r.role, r.share])).toEqual([['root', 0.75], ['worker', 0.25]])
  })
})
