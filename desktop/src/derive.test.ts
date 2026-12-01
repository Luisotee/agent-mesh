import { create } from '@bufbuild/protobuf'
import { timestampFromMs } from '@bufbuild/protobuf/wkt'
import { describe, expect, it } from 'vitest'
import { buildTrees, isLead, roleLabel, knownRepos, messageTime, messagesOf, repoName, sameRepo, statusSentence, workersBusy, joinWaiting, waitingCount, waitingTarget } from './derive'
import { AgentWaitKind, AgentWaitSchema, WaitingKind, WaitingSchema } from './gen/agentmesh/v1/mesh_pb'
import { AgentRole, AgentSchema, AgentState, MessageSchema, MessageType, RunSchema, RunStatus, type Agent } from './gen/agentmesh/v1/types_pb'

const a = (id: string, o: Parameters<typeof create<typeof AgentSchema>>[1] = {}) => create(AgentSchema, { id, name: id, runId: 'r1', createdAt: timestampFromMs(1000), ...o })
const byId = <T extends { id: string }>(xs: T[]): Record<string, T> => Object.fromEntries(xs.map((x) => [x.id, x]))
const runs = { r1: create(RunSchema, { id: 'r1', status: RunStatus.OPEN, createdAt: timestampFromMs(1) }) }

describe('buildTrees', () => {
  it('nests workers under the lead and read-only agents under their worker', () => {
    const [t] = buildTrees(runs, byId([
      a('rev', { parentId: 'w1', role: AgentRole.REVIEWER, createdAt: timestampFromMs(4000) }),
      a('w1', { parentId: 'lead', role: AgentRole.WORKER, createdAt: timestampFromMs(3000) }),
      a('w0', { parentId: 'lead', role: AgentRole.WORKER, createdAt: timestampFromMs(2000) }),
      a('lead', { role: AgentRole.ROOT }),
    ]))
    expect(t!.roots.map((n) => n.agent.id)).toEqual(['lead'])
    expect(t!.roots[0]!.children.map((n) => n.agent.id)).toEqual(['w0', 'w1'])
    expect(t!.roots[0]!.children[1]!.children.map((n) => n.agent.id)).toEqual(['rev'])
  })

  it('shows an agent whose parent is unknown as a root, so nothing disappears', () => {
    const [t] = buildTrees(runs, byId([a('x', { parentId: 'gone' })]))
    expect(t!.roots.map((n) => n.agent.id)).toEqual(['x'])
  })

  it('still shows agents whose parents form a loop', () => {
    const [t] = buildTrees(runs, byId([a('p', { parentId: 'q', createdAt: timestampFromMs(1000) }), a('q', { parentId: 'p', createdAt: timestampFromMs(2000) }), a('ok')]))
    const ids: string[] = []
    const walk = (ns: NonNullable<typeof t>["roots"]) => ns.forEach((n) => (ids.push(n.agent.id), walk(n.children)))
    walk(t!.roots)
    expect(ids.sort()).toEqual(['ok', 'p', 'q'])
  })

  it('counts what needs the user and what is alive, and sorts runs needing the user first', () => {
    const two = { ...runs, r2: create(RunSchema, { id: 'r2', status: RunStatus.OPEN, createdAt: timestampFromMs(99_000) }) }
    const trees = buildTrees(two, byId([
      a('p', { state: AgentState.NEEDS_INPUT }),
      a('q', { state: AgentState.EXITED }),
      a('z', { runId: 'r2', state: AgentState.WORKING }),
    ]))
    expect(trees.map((t) => t.run.id)).toEqual(['r1', 'r2'])
    expect(trees[0]).toMatchObject({ needsInput: 1, live: 1 })
  })
})

describe('workersBusy', () => {
  const lead = (state = AgentState.IDLE, o: Parameters<typeof a>[1] = {}) => a('lead', { role: AgentRole.ROOT, state, ...o })
  const wait = (kind: AgentWaitKind) => create(AgentWaitSchema, { kind })
  const count = (l: Agent, others: Agent[], waits: Record<string, ReturnType<typeof wait>> = {}) => workersBusy(l, byId([l, ...others]), waits)

  it('counts the run\'s agents that work or start', () => {
    expect(count(lead(), [a('w1', { state: AgentState.WORKING }), a('w2', { state: AgentState.STARTING }), a('w3', { state: AgentState.NEEDS_INPUT })])).toBe(2)
  })
  it('counts an idle one only while it waits on a gate (a background command) or a wait it declared', () => {
    const others = [a('g', { state: AgentState.IDLE }), a('d', { state: AgentState.IDLE }), a('m', { state: AgentState.IDLE }), a('r', { state: AgentState.IDLE }), a('q', { state: AgentState.IDLE })]
    expect(count(lead(), others, { g: wait(AgentWaitKind.BACKGROUND), d: wait(AgentWaitKind.DECLARED), m: wait(AgentWaitKind.MESSAGE), r: wait(AgentWaitKind.REPORTED), q: wait(AgentWaitKind.ANSWER) })).toBe(2)
  })
  it('is 0 for a lead that works itself, an agent that is no lead, and an empty run', () => {
    const busy = a('w1', { state: AgentState.WORKING })
    expect(count(lead(AgentState.WORKING), [busy])).toBe(0)
    expect(count(lead(AgentState.IDLE, { plain: true }), [busy])).toBe(0)
    expect(count(a('w0', { role: AgentRole.WORKER, state: AgentState.IDLE }), [busy])).toBe(0)
    expect(count(lead(), [])).toBe(0)
  })
  it('leaves out other runs\' agents and the exited, retired and limited ones of this run', () => {
    const others = [a('o', { runId: 'r2', state: AgentState.WORKING }), a('x', { state: AgentState.EXITED }), a('t', { state: AgentState.RETIRED }), a('l', { state: AgentState.LIMITED })]
    expect(count(lead(), others)).toBe(0)
  })
  it('says "waiting on N workers" in the status line only when there are some', () => {
    expect(statusSentence(lead(), undefined, 1)).toBe('Waiting on 1 worker')
    expect(statusSentence(lead(), undefined, 3)).toBe('Waiting on 3 workers')
    expect(statusSentence(lead(), undefined, 0)).toBe('Idle, waiting for a message')
    expect(statusSentence(lead(AgentState.WORKING), undefined, 3)).toBe('Working')
  })
})

describe('statusSentence', () => {
  it('says what each state means in plain words', () => {
    expect(statusSentence(a('x', { state: AgentState.WORKING }))).toBe('Working')
    expect(statusSentence(a('x', { state: AgentState.NEEDS_INPUT, stateDetail: 'Bash', needsInput: 2 }))).toBe('Needs you (2): Bash')
    expect(statusSentence(a('x', { state: AgentState.EXITED, exitCode: 0 }))).toBe('Finished')
    expect(statusSentence(a('x', { state: AgentState.EXITED, exitCode: 7 }))).toBe('Exited with code 7')
    expect(statusSentence(a('x', { state: AgentState.EXITED, stateDetail: 'lost' }))).toBe('Lost: its terminal is gone')
    // What the host stores: a stop (signal) says `killed by signal`; a lost terminal is exit code -1 with no detail.
    expect(statusSentence(a('x', { state: AgentState.EXITED, exitCode: -1, stateDetail: 'killed by signal' }))).toBe('Stopped')
    expect(statusSentence(a('x', { state: AgentState.EXITED, exitCode: -1, stateDetail: '' }))).toBe('Lost: its terminal is gone')
    // A stop recorded for a process already gone (the host stores `stopped`), not a lost terminal.
    expect(statusSentence(a('x', { state: AgentState.EXITED, exitCode: -1, stateDetail: 'stopped' }))).toBe('Stopped')
    // A failed reopen says why, stored by the host and in the live event.
    expect(statusSentence(a('x', { state: AgentState.EXITED, exitCode: -1, stateDetail: 'reopen failed: no such model' }))).toBe('Exited: reopen failed: no such model')
    // The live event's reason, until the agent is reloaded.
    expect(statusSentence(a('x', { state: AgentState.EXITED, exitCode: -1, stateDetail: 'killed' }))).toBe('Stopped')
    expect(statusSentence(a('x', { state: AgentState.UNKNOWN }))).toMatch(/unknown/)
  })
})

describe('what an idle agent waits on', () => {
  const idle = a('x', { state: AgentState.IDLE })
  const wait = (w: Partial<{ kind: AgentWaitKind; detail: string; from: string }>) => create(AgentWaitSchema, w)
  it('says "waiting for a message" only before the host has said what it waits on', () => {
    expect(statusSentence(idle)).toBe('Idle, waiting for a message')
  })
  it('names the background job, the declared wait, the answer, the report and the sender of the message', () => {
    expect(statusSentence(idle, wait({ kind: AgentWaitKind.BACKGROUND, detail: 'go test ./...' }))).toBe('Waiting on its background job: go test ./...')
    expect(statusSentence(idle, wait({ kind: AgentWaitKind.DECLARED, detail: 'CI on #12', from: 'lead' }))).toBe('Waiting: CI on #12')
    expect(statusSentence(idle, wait({ kind: AgentWaitKind.ANSWER, from: 'app-lead' }))).toBe('Asked app-lead, waiting for the answer')
    expect(statusSentence(idle, wait({ kind: AgentWaitKind.ANSWER, from: 'lead' }))).toBe('Asked lead, waiting for the answer')
    expect(statusSentence(idle, wait({ kind: AgentWaitKind.REPORTED, from: 'app-lead' }))).toBe('Reported to app-lead, nothing owed')
    expect(statusSentence(idle, wait({ kind: AgentWaitKind.MESSAGE, from: 'app-lead' }))).toBe('Idle, waiting for a task from app-lead')
    expect(statusSentence(idle, wait({ kind: AgentWaitKind.MESSAGE, from: 'user' }))).toBe('Idle, waiting for you')
  })
  it('keeps a long command to one line, and ignores the wait of an agent that is not idle', () => {
    expect(statusSentence(idle, wait({ kind: AgentWaitKind.BACKGROUND, detail: 'x'.repeat(100) })).length).toBeLessThan(110)
    expect(statusSentence(a('x', { state: AgentState.WORKING }), wait({ kind: AgentWaitKind.MESSAGE, from: 'user' }))).toBe('Working')
  })
})

describe('repos', () => {
  it('names a repo by its folder', () => {
    expect(repoName('/home/u/projects/agent-mesh/')).toBe('agent-mesh')
  })
  it('lists known repos most recent first', () => {
    expect(knownRepos(byId([a('1', { repo: '/a', createdAt: timestampFromMs(1000) }), a('2', { repo: '/b', createdAt: timestampFromMs(2000) }), a('3', { repo: '/a', createdAt: timestampFromMs(500) })]))).toEqual(['/b', '/a'])
  })
})

describe('sameRepo', () => {
  it('reads a listed folder as the host does: a trailing slash and a leading ~ are the same folder', () => {
    expect(sameRepo('/home/u/projects/shop/', '/home/u/projects/shop')).toBe(true)
    expect(sameRepo('~/projects/shop', '/home/u/projects/shop')).toBe(true)
    expect(sameRepo('~/projects/shop/', '/Users/u/projects/shop')).toBe(true)
    expect(sameRepo('~/projects/shop', '/root/projects/shop')).toBe(true)
  })
  it('matches a ~ spelling on either side, and keeps "/" a slash', () => {
    expect(sameRepo('/home/u/projects/shop', '~/projects/shop')).toBe(true)
    expect(sameRepo('~/projects/shop', '~/projects/shop/')).toBe(true)
    expect(sameRepo('///', '/')).toBe(true)
    expect(sameRepo('///', '/home/u')).toBe(false)
  })
  it('keeps different folders apart', () => {
    expect(sameRepo('~/projects/shop', '/home/u/projects/shop-api')).toBe(false)
    expect(sameRepo('~/projects/shop', '/srv/x/projects/shop')).toBe(false)
    expect(sameRepo('~/projects/shop', '/home/u/v/projects/shop')).toBe(false)
    expect(sameRepo('projects/shop', '/home/u/projects/shop')).toBe(false) // a relative entry matches nothing
  })
})

describe('joinWaiting', () => {
  const msg = (id: string, type: MessageType, from: string, to: string, ms: number) =>
    create(MessageSchema, { id, runId: 'r1', type, from: { $typeName: 'agentmesh.v1.Actor', id: from, name: from, class: 0, runId: 'r1' }, toId: to, createdAt: timestampFromMs(ms), body: id })
  const team = byId([a('lead', { role: AgentRole.ROOT }), a('w1', { role: AgentRole.WORKER, parentId: 'lead' }), a('w2', { role: AgentRole.WORKER, parentId: 'lead' })])
  const row = (kind: WaitingKind, agentId: string, message?: ReturnType<typeof msg>) => create(WaitingSchema, { kind, runId: 'r1', agentId, message })

  it('shows the host\'s rows with their agent, run and message, in the host\'s order', () => {
    const p = msg('p', MessageType.PLAN, 'w1', 'lead', 1000)
    const out = joinWaiting([row(WaitingKind.PLAN, 'w1', p), row(WaitingKind.QUESTION, 'w2', msg('q', MessageType.QUESTION, 'w2', 'lead', 2000)), row(WaitingKind.INPUT, 'lead')], runs, team)
    expect(out.map((w) => `${w.kind}:${w.agent.id}:${w.message?.id ?? '-'}`)).toEqual(['plan:w1:p', 'question:w2:q', 'input:lead:-'])
    expect(out[0]!.run?.id).toBe('r1')
  })

  it('leaves out a row whose agent has not reached the store, and a kind this app does not know', () => {
    expect(joinWaiting([row(WaitingKind.PLAN, 'ghost'), row(WaitingKind.UNSPECIFIED, 'w1')], runs, team)).toEqual([])
  })

  it('lists a pull request to merge with its link, and says where each row jumps to', () => {
    const pr = create(WaitingSchema, { kind: WaitingKind.PR, runId: 'r1', agentId: 'w1', detail: '#12', prUrl: 'https://github.com/o/r/pull/12', forUser: true })
    const p = msg('p', MessageType.PLAN, 'w1', 'lead', 1000)
    const out = joinWaiting([pr, row(WaitingKind.PLAN, 'w1', p), row(WaitingKind.INPUT, 'w2')], runs, team)
    expect(out[0]).toMatchObject({ kind: 'pr', pr: { url: 'https://github.com/o/r/pull/12', detail: '#12' } })
    expect(out.map((w) => waitingTarget(w))).toEqual([
      { kind: 'pr', agentId: 'w1' },
      { kind: 'message', agentId: 'w1', messageId: 'p' },
      { kind: 'terminal', agentId: 'w2' },
    ])
  })

  it('counts a prompt held for the lead for nobody, and one held for the user once, in place of its terminal row', () => {
    const held = { agentId: 'w1', parentId: 'lead', forUser: false }
    expect(waitingCount([], [held], runs, team)).toBe(0)
    expect(waitingCount([row(WaitingKind.INPUT, 'w1')], [{ ...held, forUser: true }], runs, team)).toBe(1)
  })

  it('messagesOf gives an agent\'s conversation in order', () => {
    const all = byId([msg('b', MessageType.ANSWER, 'lead', 'w1', 2000), msg('a', MessageType.PLAN, 'w1', 'lead', 1000), msg('c', MessageType.INFO, 'w2', 'lead', 1500)])
    expect(messagesOf(all, 'w1').map((m) => m.id)).toEqual(['a', 'b'])
  })
})

describe('a plain agent', () => {
  it('is a root that is not a lead, and reads as an agent', () => {
    const root = a('r', { role: AgentRole.ROOT })
    const plain = a('p', { role: AgentRole.ROOT, plain: true })
    expect([isLead(root), isLead(plain), isLead(a('w', { role: AgentRole.WORKER }))]).toEqual([true, false, false])
    expect([roleLabel(root), roleLabel(plain)]).toEqual(['lead', 'agent'])
  })
})

describe('messageTime', () => {
  const now = new Date(2026, 11, 1, 18, 0).getTime()
  it('is the time of day for today, the day and time for an earlier day, with the year for another year', () => {
    expect(messageTime(new Date(2026, 11, 1, 14, 32).getTime(), now)).toMatch(/^0?2:32 PM$|^14:32$/)
    const earlier = messageTime(new Date(2026, 10, 30, 9, 5).getTime(), now)
    expect(earlier).toMatch(/Nov/)
    expect(earlier).not.toMatch(/2026/)
    expect(messageTime(new Date(2025, 11, 31, 23, 59).getTime(), now)).toMatch(/2025/)
  })
})
