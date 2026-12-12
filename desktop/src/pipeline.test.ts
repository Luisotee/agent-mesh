import { create, type MessageInitShape } from '@bufbuild/protobuf'
import { describe, expect, it } from 'vitest'
import { OverviewAgentSchema, OverviewPRSchema, RunOverviewSchema, BacklogItemSchema } from './gen/agentmesh/v1/mesh_pb'
import { PullRequestSchema } from './gen/agentmesh/v1/pr_pb'
import { AgentRole, AgentStage, AgentState } from './gen/agentmesh/v1/types_pb'
import { CHANGE_STEPS, mergedText, pipelineOf, WORK_STEPS } from './pipeline'

const pr = (o: MessageInitShape<typeof PullRequestSchema> = {}) => create(PullRequestSchema, { number: 7, url: 'https://x/pull/7', state: 'open', ...o })
const agent = (o: MessageInitShape<typeof OverviewAgentSchema>) => create(OverviewAgentSchema, { role: AgentRole.WORKER, ...o })
const run = (o: MessageInitShape<typeof RunOverviewSchema>) => pipelineOf(create(RunOverviewSchema, o), '/w/app')

describe('pipelineOf', () => {
  it('puts the pointer on the step the stage says', () => {
    const p = run({
      working: [
        agent({ agentId: 'a', name: 'app-vault-search', stage: AgentStage.PLANNING }),
        agent({ agentId: 'b', name: 'app-migration', stage: AgentStage.BUILDING, now: 'running the tests' }),
        agent({ agentId: 'c', name: 'app-ui', stage: AgentStage.REVIEW, stageDetail: 'round 2 · 1 of 3 answered', pullRequests: [pr()] }),
        agent({ agentId: 'd', name: 'app-gates', stage: AgentStage.CHECKS, reviewed: true, stageDetail: 'waiting for a gate slot', pullRequests: [pr({ number: 8 })] }),
      ],
    })
    const at = Object.fromEntries(p.rows.map((r) => [r.agentId, r.at]))
    expect(at).toEqual({ a: 0, b: 1, c: 2, d: 3 })
    expect(p.rows.every((r) => r.steps === CHANGE_STEPS)).toBe(true)
    // Most urgent first: what is on its way to the user (review, checks), then what works, each by name.
    expect(p.rows.map((r) => r.agentId)).toEqual(['d', 'c', 'b', 'a'])
    expect(p.rows.find((r) => r.agentId === 'c')!.doing).toBe('round 2 · 1 of 3 answered')
    expect(p.rows.find((r) => r.agentId === 'b')!.doing).toBe('running the tests')
    expect(p.rows.find((r) => r.agentId === 'a')!.title).toBe('Vault search')
  })

  it('a worker the stage sent back to its branch is Fixing, on Build', () => {
    const r = run({ working: [agent({ agentId: 'a', name: 'app-x', stage: AgentStage.BUILDING, pullRequests: [pr()] })] }).rows[0]!
    expect([r.word, r.at]).toEqual(['Fixing', 1])
  })

  it('an open pull request at rest is ready to merge, held, or at its checks', () => {
    const word = (p: MessageInitShape<typeof PullRequestSchema>, stage = AgentStage.DONE) => {
      const r = run({ idle: [agent({ agentId: 'a', name: 'app-x', stage, reviewed: true, pullRequests: [p] })] }).rows[0]!
      return [r.word, r.at, r.tone] as const
    }
    expect(word(pr({ checks: 'pass' }))).toEqual(['Ready to merge', 4, 'review'])
    expect(word(pr({ checks: 'pass', held: true }))[0]).toBe('Held by you')
    expect(word(pr({ checks: 'pending' }))).toEqual(['Checks', 3, 'checks'])
    expect(word(pr({ checks: 'failing' }))).toEqual(['Checks failing', 3, 'failed'])
    expect(word(pr({ checks: 'pass' }), AgentStage.UNSPECIFIED)[0]).toBe('Ready to merge')
  })

  it('needs you is an overlay on the step it stopped at', () => {
    const at = (a: MessageInitShape<typeof OverviewAgentSchema>) => {
      const r = run({ working: [agent({ agentId: 'a', name: 'app-x', stage: AgentStage.NEEDS_YOU, ...a })] }).rows[0]!
      return [r.at, r.needs, r.tone] as const
    }
    expect(at({ stageDetail: 'plan sent, waiting for approval' })).toEqual([0, true, 'needs'])
    expect(at({ stageDetail: 'question waiting for you' })).toEqual([1, true, 'needs'])
    expect(at({ reviewed: true, pullRequests: [pr({ checks: 'failing' })] })[0]).toBe(3)
    expect(at({ pullRequests: [pr({ checks: 'pass' })] })[0]).toBe(2)
  })

  it('a worker with no pull request has the short road: reported is done, idle waits', () => {
    const p = run({
      idle: [
        agent({ agentId: 'r', name: 'app-research', stage: AgentStage.DONE, report: 'found three options' }),
        agent({ agentId: 'i', name: 'app-spare' }),
      ],
    })
    const [r, i] = [p.rows.find((x) => x.agentId === 'r')!, p.rows.find((x) => x.agentId === 'i')!]
    expect([r.kind, r.steps, r.at, r.doing]).toEqual(['work', WORK_STEPS, 3, 'found three options'])
    expect([i.kind, i.word, i.at]).toEqual(['work', 'Idle', 0])
    expect(p.total).toBe(0)
    expect(mergedText(p)).toBe('')
  })

  it('merged pull requests leave the rows and count: "2 of 4 merged", with the run bar and the backlog', () => {
    const merged = (n: number, id: string, name: string) => create(OverviewPRSchema, { agentName: name, pullRequest: pr({ number: n, url: `https://x/pull/${n}`, state: 'merged', agentId: id }) })
    const p = run({
      working: [agent({ agentId: 'b', name: 'app-b', stage: AgentStage.BUILDING }), agent({ agentId: 'c', name: 'app-c', stage: AgentStage.REVIEW, pullRequests: [pr()] })],
      idle: [agent({ agentId: 'a', name: 'app-a', pullRequests: [pr({ number: 5, url: 'https://x/pull/5', state: 'merged', agentId: 'a' })] })],
      donePrs: [merged(5, 'a', 'app-a'), merged(4, '', 'app-gone')],
      backlog: [create(BacklogItemSchema, { id: 'k1' }), create(BacklogItemSchema, { id: 'k2' })],
    })
    expect(p.rows.map((r) => r.agentId).sort()).toEqual(['b', 'c'])
    expect(p.recent.map((r) => [r.number, r.title])).toEqual([[5, 'A'], [4, 'Gone']])
    expect(mergedText(p)).toBe('2 of 4 merged')
    expect(p.segments).toEqual(['merged', 'merged', 'review', 'building'])
    expect(p.backlog).toBe(2)
  })

  it('an idle worker whose line only repeats the word has no doing line', () => {
    expect(run({ idle: [agent({ agentId: 'a', name: 'app-x', now: 'Idle' })] }).rows[0]!.doing).toBe('')
  })

  it('two merged pull requests with no url are both counted', () => {
    const a = pr({ number: 1, url: '', state: 'merged', agentId: 'a' })
    const b = pr({ number: 2, url: '', state: 'merged', agentId: 'b' })
    const p = run({ donePrs: [create(OverviewPRSchema, { agentName: 'app-a', pullRequest: a }), create(OverviewPRSchema, { agentName: 'app-b', pullRequest: b })] })
    expect(p.merged).toBe(2)
  })

  it('a worker still starting says so', () => {
    expect(run({ working: [agent({ agentId: 'a', name: 'app-x', state: AgentState.STARTING })] }).rows[0]!.word).toBe('Starting')
  })

  it('ignores reviewers, askers and the lead, and counts an agent once', () => {
    const w = agent({ agentId: 'w', name: 'app-w', stage: AgentStage.BUILDING })
    const p = run({
      working: [w, agent({ agentId: 'rv', name: 'app-review', role: AgentRole.REVIEWER, stage: AgentStage.BUILDING }), agent({ agentId: 'l', name: 'app-lead', role: AgentRole.ROOT })],
      idle: [w],
    })
    expect(p.rows.map((r) => r.agentId)).toEqual(['w'])
  })

  it('a closed pull request is not on the road', () => {
    const r = run({ idle: [agent({ agentId: 'a', name: 'app-x', stage: AgentStage.DONE, report: 'closed it', pullRequests: [pr({ state: 'closed' })] })] }).rows[0]!
    expect(r.kind).toBe('work')
  })
})
