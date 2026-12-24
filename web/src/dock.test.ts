import { create } from '@bufbuild/protobuf'
import { timestampFromMs } from '@bufbuild/protobuf/wkt'
import { describe, expect, it } from 'vitest'
import { ActorClass } from './gen/agentmesh/v1/actor_pb'
import { AgentWaitKind, AgentWaitSchema, WaitingKind, WaitingSchema } from './gen/agentmesh/v1/mesh_pb'
import { AgentPhase, AgentRole, AgentSchema, AgentState, MessageSchema, MessageType, RunSchema, RunStatus } from './gen/agentmesh/v1/types_pb'
import { ago, dockTiles, doneLong, DONE_LEAVES_MS, sentLabel, treeTiles, type HostView } from './dock'
import { NEW_FOR_MS } from './workspace'

const agent = (id: string, o: Parameters<typeof create<typeof AgentSchema>>[1] = {}) => create(AgentSchema, { id, name: id, runId: 'r1', state: AgentState.IDLE, ...o })
const by = <T extends { id: string }>(xs: T[]) => Object.fromEntries(xs.map((x) => [x.id, x]))
const host = (agents: ReturnType<typeof agent>[], extra: Partial<HostView> = {}): HostView => ({
  hostId: 'h',
  hostName: 'home',
  runs: { r1: create(RunSchema, { id: 'r1', status: RunStatus.OPEN }), closed: create(RunSchema, { id: 'closed', status: RunStatus.CLOSED }) },
  agents: by(agents),
  messages: {},
  clockSkewMs: 0,
  ...extra,
})
const none = { newTiles: {}, dismissed: {} }

describe('dockTiles', () => {
  it('shows live agents of open runs, not exited, retired or closed ones', () => {
    const tiles = dockTiles([host([agent('a'), agent('x', { state: AgentState.EXITED }), agent('r', { state: AgentState.RETIRED }), agent('c', { runId: 'closed' })])], none, 0)
    expect(tiles.map((t) => t.agent.id)).toEqual(['a'])
  })

  it('gives a tile what the host says its idle agent waits on', () => {
    const wait = create(AgentWaitSchema, { kind: AgentWaitKind.BACKGROUND, detail: 'make test' })
    const tiles = dockTiles([host([agent('a'), agent('b')], { agentWaits: { a: wait } })], none, 0)
    expect(tiles.find((t) => t.agent.id === 'a')?.wait).toBe(wait)
    expect(tiles.find((t) => t.agent.id === 'b')?.wait).toBeUndefined()
  })

  it('orders the newest agent first within a stage; new ones are marked, not moved', () => {
    const at = (ms: number) => timestampFromMs(ms)
    const tiles = dockTiles(
      [host([agent('old', { createdAt: at(1000), lastActivity: at(9000) }), agent('mid', { createdAt: at(2000), lastActivity: at(100) }), agent('asks', { createdAt: at(1500), state: AgentState.NEEDS_INPUT, lastActivity: at(100) }), agent('fresh', { createdAt: at(3000) })])],
      { newTiles: { 'h/fresh': 1000 }, dismissed: {} },
      2000,
    )
    expect(tiles.map((t) => t.agent.id)).toEqual(['fresh', 'mid', 'asks', 'old'])
    expect(tiles.map((t) => t.isNew)).toEqual([true, false, false, false])
  })

  it('orders by urgency: needs you, then review and checks, then building, then the rest, a done agent last', () => {
    const at = (ms: number) => timestampFromMs(ms)
    const done = create(MessageSchema, { id: 'md', type: MessageType.DONE, createdAt: at(10), from: { $typeName: 'agentmesh.v1.Actor', id: 'dn', name: 'dn', class: ActorClass.WORKER, runId: 'r1' } })
    const tiles = dockTiles(
      [
        host(
          [
            agent('dn', { createdAt: at(9000) }),
            agent('idle', { createdAt: at(8000) }),
            agent('build', { createdAt: at(7000), state: AgentState.WORKING }),
            agent('chk', { createdAt: at(1000) }),
            agent('ask', { createdAt: at(500), state: AgentState.NEEDS_INPUT, needsInput: 1 }),
            agent('plan', { createdAt: at(8500), state: AgentState.WORKING, phase: AgentPhase.PLANNING }),
          ],
          { messages: by([done]), agentWaits: { chk: create(AgentWaitSchema, { kind: AgentWaitKind.BACKGROUND, detail: 'make test' }) } },
        ),
      ],
      none,
      0,
    )
    expect(tiles.map((t) => [t.agent.id, t.stage])).toEqual([
      ['ask', 'needs'],
      ['plan', 'planning'],
      ['build', 'building'],
      ['chk', 'building'],
      ['idle', undefined],
      ['dn', 'done'],
    ])
  })

  it('lets a done tile leave the dock after a minute, and not before', () => {
    const done = create(MessageSchema, { id: 'md', type: MessageType.DONE, createdAt: timestampFromMs(1000), from: { $typeName: 'agentmesh.v1.Actor', id: 'a', name: 'a', class: ActorClass.WORKER, runId: 'r1' } })
    const [t] = dockTiles([host([agent('a')], { messages: by([done]) })], none, 0)
    expect(t).toMatchObject({ stage: 'done', reportAt: 1000 })
    expect(doneLong(t!, 1000 + DONE_LEAVES_MS)).toBe(false)
    expect(doneLong(t!, 1000 + DONE_LEAVES_MS + 1)).toBe(true)
    // A new task to the agent makes it work again: the old report no longer counts.
    const task = create(MessageSchema, { id: 'mt', type: MessageType.TASK, toId: 'a', createdAt: timestampFromMs(2000) })
    expect(dockTiles([host([agent('a')], { messages: by([done, task]) })], none, 0)[0]!.stage).toBeUndefined()
  })

  it('carries the lead\'s repo so a card shows its own only when it differs', () => {
    const tiles = dockTiles([host([agent('lead', { role: AgentRole.ROOT, repo: '/p/app' }), agent('w', { role: AgentRole.WORKER, repo: '/p/api', parentId: 'lead' })])], none, 0)
    expect(tiles.map((t) => t.leadRepo)).toEqual(['/p/app', '/p/app'])
  })

  it('stops marking a tile new after a while', () => {
    const [t] = dockTiles([host([agent('a')])], { newTiles: { 'h/a': 0 }, dismissed: {} }, NEW_FOR_MS + 1)
    expect(t!.isNew).toBe(false)
  })

  it('hides a dismissed tile until the agent\'s state changes', () => {
    const dismissed = { 'h/a': AgentState.IDLE }
    expect(dockTiles([host([agent('a')])], { newTiles: {}, dismissed }, 0)).toEqual([])
    expect(dockTiles([host([agent('a', { state: AgentState.WORKING })])], { newTiles: {}, dismissed }, 0)).toHaveLength(1)
  })

  it('shows the tool a working agent runs, and the last thing it sent', () => {
    const m = (id: string, type: MessageType, ms: number) => create(MessageSchema, { id, type, createdAt: timestampFromMs(ms), from: { $typeName: 'agentmesh.v1.Actor', id: 'a', name: 'a', class: ActorClass.WORKER, runId: 'r1' } })
    const [t] = dockTiles([host([agent('a', { state: AgentState.WORKING, stateDetail: 'Edit' })], { messages: by([m('m1', MessageType.QUESTION, 1), m('m2', MessageType.PLAN, 2)]) })], none, 0)
    expect(t).toMatchObject({ activity: 'Edit' })
    expect(sentLabel(t!.lastSent!)).toBe('sent a plan')
    // An idle agent's detail isn't an activity.
    expect(dockTiles([host([agent('a', { stateDetail: 'Edit' })])], none, 0)[0]!.activity).toBe('')
  })

  it('covers every host, and says which', () => {
    const tiles = dockTiles([host([agent('a')]), { ...host([agent('b')]), hostId: 'g', hostName: 'vps' }], none, 0)
    expect(tiles.map((t) => [t.hostName, t.agent.id])).toEqual([['home', 'a'], ['vps', 'b']])
  })
})

describe('ago', () => {
  it('is short', () => {
    expect([2, 12, 240, 7200, 200_000].map((s) => ago(0 + 1, 1 + s * 1000))).toEqual(['now', '12 s', '4 min', '2 h', '2 d'])
    expect(ago(0, 5000)).toBe('')
  })
})

describe('dockTiles waiting', () => {
  it('marks the agents that wait on an answer', () => {
    const waitingAll = [create(WaitingSchema, { kind: WaitingKind.QUESTION, runId: 'r1', agentId: 'b' })]
    const tiles = dockTiles([host([agent('a'), agent('b')], { waitingAll })], none, 0)
    expect(Object.fromEntries(tiles.map((t) => [t.agent.id, t.waiting]))).toEqual({ a: false, b: true })
  })
})

describe('treeTiles', () => {
  const tiles = dockTiles(
    [
      host([
        agent('lead', { role: AgentRole.ROOT }),
        agent('w', { role: AgentRole.WORKER, parentId: 'lead' }),
        agent('rv', { role: AgentRole.REVIEWER, parentId: 'w' }),
        agent('ask', { role: AgentRole.ASKER, parentId: 'gone' }),
        agent('other', { role: AgentRole.ROOT, runId: 'r2' }),
      ], { runs: { r1: create(RunSchema, { id: 'r1', status: RunStatus.OPEN }), r2: create(RunSchema, { id: 'r2', status: RunStatus.OPEN }) } }),
    ],
    none,
    0,
  )
  it('shows the open agent\'s run and a reviewer folded into its worker; a helper whose agent is not there has no tile of its own', () => {
    const t = treeTiles(tiles, { hostId: 'h', runId: 'r1' })
    expect(t.map((x) => [x.tile.agent.id, x.helpers.map((a) => a.id)])).toEqual(expect.arrayContaining([['lead', []], ['w', ['rv']]]))
    expect(t).toHaveLength(2)
  })
  it('shows every live lead with no agent open', () => {
    expect(treeTiles(tiles).map((x) => x.tile.agent.id).sort()).toEqual(['lead', 'other'])
  })
})
