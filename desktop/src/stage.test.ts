import { create } from '@bufbuild/protobuf'
import { describe, expect, it } from 'vitest'
import { AgentWaitKind, AgentWaitSchema, PlanItemSchema, WaitingKind, WaitingSchema } from './gen/agentmesh/v1/mesh_pb'
import { AgentPhase, AgentRole, AgentSchema, AgentState, MessageSchema, MessageType } from './gen/agentmesh/v1/types_pb'
import { helpersOf, shortName, stageNote, stageOf, stageTarget, STAGE_RANK, todoBar, type StageFacts } from './stage'

const agent = (o: Parameters<typeof create<typeof AgentSchema>>[1] = {}) => create(AgentSchema, { id: 'a', name: 'a', runId: 'r1', state: AgentState.IDLE, ...o })
const msg = (id: string, type: MessageType) => create(MessageSchema, { id, type, body: 'it broke\nmore' })
const none: StageFacts = { helpers: [] }

// The same table as the host's (daemon/internal/daemon/stage_test.go): first match wins.
describe('stageOf', () => {
  const reviewer = agent({ id: 'rv', role: AgentRole.REVIEWER, parentId: 'a', state: AgentState.WORKING, about: 'reviewing the diff' })
  const cases: [string, ReturnType<typeof agent>, StageFacts, string | undefined][] = [
    ['a plan waiting on the user', agent({ state: AgentState.WORKING }), { helpers: [], ask: create(WaitingSchema, { kind: WaitingKind.PLAN, forUser: true }) }, 'needs'],
    ['a tool prompt', agent({ state: AgentState.NEEDS_INPUT, needsInput: 1 }), none, 'needs'],
    ['an error', agent({ state: AgentState.ERROR }), none, 'failed'],
    ['a failed report', agent(), { helpers: [], report: msg('m', MessageType.FAILED) }, 'failed'],
    ['a done report on an idle agent', agent(), { helpers: [], report: msg('m', MessageType.DONE) }, 'done'],
    ['a done report on an agent that works again', agent({ state: AgentState.WORKING }), { helpers: [], report: msg('m', MessageType.DONE) }, 'building'],
    ['a live reviewer', agent({ state: AgentState.WORKING }), { helpers: [reviewer] }, 'review'],
    ['a background command', agent(), { helpers: [], wait: create(AgentWaitSchema, { kind: AgentWaitKind.BACKGROUND, detail: 'make test' }) }, 'checks'],
    ['a declared wait for a gate slot', agent(), { helpers: [], wait: create(AgentWaitSchema, { kind: AgentWaitKind.DECLARED, detail: 'desktop gate waiting for a gate slot' }) }, 'checks'],
    ['a declared wait on something else', agent(), { helpers: [], wait: create(AgentWaitSchema, { kind: AgentWaitKind.DECLARED, detail: 'the user' }) }, undefined],
    ['the planning phase', agent({ phase: AgentPhase.PLANNING, state: AgentState.WORKING }), none, 'planning'],
    ['working', agent({ state: AgentState.WORKING }), none, 'building'],
    ['idle with nothing to say', agent(), none, undefined],
  ]
  it.each(cases)('%s', (_, a, f, want) => expect(stageOf(a, f)).toBe(want))

  it('ranks what needs the user first and a finished agent last', () => {
    expect(STAGE_RANK.needs).toBeLessThan(STAGE_RANK.review)
    expect(STAGE_RANK.review).toBeLessThan(STAGE_RANK.building)
    expect(STAGE_RANK.building).toBeLessThan(STAGE_RANK.none)
    expect(STAGE_RANK.none).toBeLessThan(STAGE_RANK.done)
  })
})

describe('stageNote and stageTarget', () => {
  it('says what the stage means and where its word leads', () => {
    const a = agent({ id: 'w', state: AgentState.WORKING, stateDetail: 'Edit' })
    const plan = create(WaitingSchema, { kind: WaitingKind.PLAN, forUser: true, message: msg('p1', MessageType.PLAN) })
    expect(stageNote('needs', a, { helpers: [], ask: plan })).toBe('plan waiting for approval')
    expect(stageTarget('needs', a, { helpers: [], ask: plan })).toEqual({ kind: 'message', agentId: 'w', messageId: 'p1' })
    // A tool prompt has no message: it goes to the terminal.
    expect(stageTarget('needs', a, none)).toEqual({ kind: 'terminal', agentId: 'w' })
    expect(stageNote('building', a, none)).toBe('Edit')
    expect(stageTarget('building', a, none)).toBeUndefined()
    expect(stageTarget('review', a, none)).toEqual({ kind: 'pr', agentId: 'w' })
    expect(stageTarget('planning', a, none)).toEqual({ kind: 'chat', agentId: 'w' })
    expect(stageTarget('planning', a, none, msg('p2', MessageType.PLAN))).toEqual({ kind: 'message', agentId: 'w', messageId: 'p2' })
    expect(stageNote('failed', a, { helpers: [], report: msg('m', MessageType.FAILED) })).toBe('it broke')
    expect(stageNote('review', a, { helpers: [agent({ id: 'x' }), agent({ id: 'y' })] })).toBe('2 reviewers working')
    expect(stageTarget('done', a, none)).toBeUndefined()
  })
})

describe('helpersOf', () => {
  it('lists the live reviewers and askers of an agent, not an idle one or another agent\'s', () => {
    const a = agent({ id: 'w' })
    const rv = agent({ id: 'rv', role: AgentRole.REVIEWER, parentId: 'w', state: AgentState.WORKING })
    const idle = agent({ id: 'rv2', role: AgentRole.REVIEWER, parentId: 'w', state: AgentState.IDLE })
    const other = agent({ id: 'rv3', role: AgentRole.ASKER, parentId: 'z', state: AgentState.WORKING })
    expect(helpersOf(a, [rv, idle, other]).map((h) => h.id)).toEqual(['rv'])
  })
})

describe('shortName', () => {
  it.each([
    ['agent-mesh-knowledge-vault', '/home/u/projects/agent-mesh', 'Knowledge vault'],
    ['agent-mesh-g2-navigation', '/home/u/projects/agent-mesh', 'G2 navigation'],
    ['agent-mesh', '/home/u/projects/agent-mesh', 'Agent mesh'],
    ['fixer', '', 'Fixer'],
  ])('%s is %s', (name, repo, want) => expect(shortName({ name, repo })).toBe(want))
})

describe('todoBar', () => {
  it('shows how far a todo list is, and nothing without one', () => {
    expect(todoBar(undefined)).toBeUndefined()
    expect(todoBar([])).toBeUndefined()
    const item = (content: string, status: string) => create(PlanItemSchema, { content, status })
    expect(todoBar([item('a', 'completed'), item('b', 'in_progress'), item('c', 'pending')])).toEqual({ done: 1, total: 3, current: 'b' })
  })
})
