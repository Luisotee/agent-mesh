import { create, type MessageInitShape } from '@bufbuild/protobuf'
import { describe, expect, it } from 'vitest'
import { OverviewAgentSchema, OverviewSinceSchema, RunOverviewSchema, WaitingSchema } from './gen/agentmesh/v1/mesh_pb'
import { PlanCostSchema, RoleCostSchema } from './gen/agentmesh/v1/report_pb'
import { isMode, modeSourceText, planLines, projectModeValue, runSummary } from './run-summary'

const working = (n: number) => Array.from({ length: n }, (_, i) => create(OverviewAgentSchema, { agentId: `w${i}`, name: `fix-${i}`, now: `step ${i}\nmore` }))

describe('runSummary', () => {
  it("says the lead's headline, with how stale it is and the counts beside it", () => {
    const s = runSummary(create(RunOverviewSchema, { headline: 'Parser fixed, tests next', eventsSinceHeadline: 3, working: working(2), needsYou: [create(WaitingSchema, { forUser: true })] }), undefined, undefined)
    expect(s.headline).toBe('Parser fixed, tests next')
    expect(s.stale).toBe('3 events since the headline')
    expect(s.counts).toBe('2 working · 1 needs you')
  })

  it('falls back to the counts, then to saying nothing runs', () => {
    expect(runSummary(create(RunOverviewSchema, { working: working(1) }), undefined, undefined)).toMatchObject({ headline: '1 working', counts: '', stale: '' })
    expect(runSummary(create(RunOverviewSchema), undefined, undefined).headline).toBe('Nothing is running.')
  })

  it("lists three working agents with the first line of what each does, and counts the rest", () => {
    const s = runSummary(create(RunOverviewSchema, { working: working(5) }), undefined, undefined)
    expect(s.working.map((w) => w.now)).toEqual(['step 0', 'step 1', 'step 2'])
    expect(s.more).toBe(2)
  })

  it('says what happened since the device looked', () => {
    const since = create(OverviewSinceSchema, { merged: 2, failed: 1 })
    expect(runSummary(create(RunOverviewSchema), since, Date.now()).since).toMatch(/^Since .*: 2 merged, 1 failed$/)
    expect(runSummary(create(RunOverviewSchema), since, undefined).since).toBe('')
  })
})

describe('modes', () => {
  it('names where the mode comes from', () => {
    expect(modeSourceText('run')).toBe('Set for this run')
    expect(modeSourceText('project /w/app', 'balanced', 'app')).toBe("Balanced, from the app project's default")
    expect(modeSourceText('host', 'balanced')).toBe('Balanced, from the host default')
    expect(modeSourceText('project', 'balanced')).toBe("Balanced, from the project's default")
    expect(modeSourceText('host')).toBe('From the host default')
  })

  it("reads a project's mode for the select, none as inherit", () => {
    expect(projectModeValue('budget')).toBe('budget')
    expect(projectModeValue('')).toBe('inherit')
    expect(isMode('quality')).toBe(true)
    expect(isMode('inherit')).toBe(false)
  })
})

describe('planLines', () => {
  const plan = (p: MessageInitShape<typeof PlanCostSchema>) => create(PlanCostSchema, { plan: 'claude', label: 'Claude', tokens: 1000n, roles: [create(RoleCostSchema, { role: 'root', tokens: 750n }), create(RoleCostSchema, { role: 'worker', tokens: 250n })], ...p })

  it('shows a measured share as is and an estimated one with ≈', () => {
    expect(planLines([plan({ percent: 12.4, percentBasis: 'measured' })])[0]!.amount).toBe('12%')
    expect(planLines([plan({ percent: 4, percentBasis: 'estimated' })])[0]!.amount).toBe('≈ 4%')
    expect(planLines([plan({ percent: 0.3, percentBasis: 'estimated' })])[0]!.amount).toBe('≈ <1%')
  })

  it('shows the tokens when the subscription has no size, and each role\'s share of them', () => {
    const [l] = planLines([plan({ plan: 'opencode-go', percentBasis: '', tokens: 1_500_000n, roles: [create(RoleCostSchema, { role: 'root', tokens: 1_125_000n }), create(RoleCostSchema, { role: 'worker', tokens: 375_000n })] })])
    expect(l).toMatchObject({ amount: '1.5M tokens', basis: 'tokens' })
    expect(l!.roles.map((r) => [r.role, r.share])).toEqual([['root', 0.75], ['worker', 0.25]])
  })
})
