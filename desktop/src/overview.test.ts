import { describe, expect, it } from 'vitest'
import { create } from '@bufbuild/protobuf'
import { OverviewPRSchema, OverviewSinceSchema } from './gen/agentmesh/v1/mesh_pb'
import { PullRequestSchema } from './gen/agentmesh/v1/pr_pb'
import { countsLine, overviewCounts, sinceText, staleText } from './overview'

const list = (n: number) => Array.from({ length: n }, () => ({})) as never[]
const prs = (n: number, state = 'merged') => Array.from({ length: n }, () => create(OverviewPRSchema, { pullRequest: create(PullRequestSchema, { state }) }))

describe('the overview sentences', () => {
  it('counts only what waits on the user as needing them, not what the lead handles', () => {
    const rows = [{ forUser: true }, { forUser: false }, { forUser: false }] as never[]
    expect(overviewCounts({ needsYou: rows, working: list(0), trouble: list(0), donePrs: [] }).needs).toBe(1)
  })

  it('counts what the user acts on and stays quiet about the rest', () => {
    expect(overviewCounts({ needsYou: list(2).map(() => ({ forUser: true })) as never[], working: list(3), trouble: list(0), donePrs: [...prs(2), ...prs(1, 'closed')] })).toEqual({ needs: 2, working: 3, trouble: 0, merged: 2 })
    expect(countsLine({ needs: 1, working: 2, trouble: 0, merged: 3 })).toBe('2 working · 3 merged · 1 needs you')
    expect(countsLine({ needs: 2, working: 0, trouble: 0, merged: 0 })).toBe('2 need you')
    expect(countsLine({ needs: 0, working: 0, trouble: 0, merged: 0 })).toBe('')
  })

  it('says what happened since the last look, or nothing when nothing did', () => {
    const since = create(OverviewSinceSchema, { merged: 2, closed: 0, started: 1, done: 0, failed: 1 })
    expect(sinceText(since, new Date(2026, 10, 29, 14, 2).getTime())).toBe(`Since ${new Date(2026, 10, 29, 14, 2).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}: 2 merged, 1 started, 1 failed`)
    expect(sinceText(create(OverviewSinceSchema, {}), Date.now())).toBe('')
    expect(sinceText(undefined, Date.now())).toBe('')
  })

  it('makes a stale headline say how stale', () => {
    expect(staleText(0)).toBe('')
    expect(staleText(1)).toBe('1 event since the headline')
    expect(staleText(4)).toBe('4 events since the headline')
  })
})
