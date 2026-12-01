import { create } from '@bufbuild/protobuf'
import { timestampFromMs } from '@bufbuild/protobuf/wkt'
import { describe, expect, it } from 'vitest'
import { AgentRole, AgentSchema, AgentState, RunSchema, RunStatus } from './gen/agentmesh/v1/types_pb'
import { buildHosts, buildProjects, filterSections, groupsOf, helpersLabel, leadRows, type SidebarHost } from './sidebar'

const agent = (id: string, o: Parameters<typeof create<typeof AgentSchema>>[1] = {}) => create(AgentSchema, { id, name: id, runId: 'r1', repo: '/p/app', role: AgentRole.WORKER, state: AgentState.IDLE, createdAt: timestampFromMs(1000), ...o })
const run = (id: string, o: Parameters<typeof create<typeof RunSchema>>[1] = {}) => create(RunSchema, { id, title: id, status: RunStatus.OPEN, ...o })
const by = <T extends { id: string }>(xs: T[]) => Object.fromEntries(xs.map((x) => [x.id, x]))
const host = (agents: ReturnType<typeof agent>[], runs = [run('r1')], o: Partial<SidebarHost> = {}): SidebarHost => ({ hostId: 'h', hostName: 'home', here: true, up: true, loading: false, runs: by(runs), agents: by(agents), waiting: new Set(), ...o })

describe('leadRows', () => {
  it('makes the root the lead, folds reviewers and askers into the agent they work for, and marks a worker elsewhere', () => {
    const [r] = leadRows(host([
      agent('lead', { role: AgentRole.ROOT }),
      agent('w', { parentId: 'lead' }),
      agent('rv', { role: AgentRole.REVIEWER, parentId: 'w' }),
      agent('ask', { role: AgentRole.ASKER, parentId: 'lead' }),
      agent('web', { parentId: 'lead', repo: '/p/web' }),
      agent('sub', { parentId: 'w' }),
    ]))
    expect(r!.lead?.id).toBe('lead')
    expect(r!.helpers.map((a) => a.id)).toEqual(['ask'])
    const w = r!.workers.find((x) => x.agent.id === 'w')!
    expect(w.helpers.map((a) => a.id)).toEqual(['rv'])
    expect(w.workers.map((x) => x.agent.id)).toEqual(['sub'])
    expect(r!.workers.find((x) => x.agent.id === 'web')!.elsewhere).toBe(true)
  })

  it('counts what waits on the user, leaves archived agents out, and folds a closed or finished run under Earlier', () => {
    const rows = leadRows(host(
      [
        agent('lead', { role: AgentRole.ROOT }),
        agent('w', { parentId: 'lead', state: AgentState.NEEDS_INPUT }),
        agent('gone', { parentId: 'lead', archived: true }),
        agent('l2', { role: AgentRole.ROOT, runId: 'r2', state: AgentState.EXITED }),
        agent('l3', { role: AgentRole.ROOT, runId: 'r3' }),
        agent('l4', { role: AgentRole.ROOT, runId: 'r4', archived: true }),
      ],
      [run('r1'), run('r2'), run('r3', { status: RunStatus.CLOSED }), run('r4')],
      { waiting: new Set(['lead', 'w']) },
    ))
    const r1 = rows.find((r) => r.run.id === 'r1')!
    expect(r1.needs).toBe(2)
    expect(r1.workers.map((w) => w.agent.id)).toEqual(['w'])
    expect(rows.find((r) => r.run.id === 'r2')!.earlier).toBe(true)
    expect(rows.find((r) => r.run.id === 'r3')!.earlier).toBe(true)
    // A run whose every agent is archived is gone from the sidebar.
    expect(rows.find((r) => r.run.id === 'r4')).toBeUndefined()
    // What waits on the user first.
    expect(rows[0]!.run.id).toBe('r1')
  })

  it('lifts the children of an archived agent into its place: an archived lead\'s live workers keep the run', () => {
    const rows = leadRows(host(
      [
        agent('lead', { role: AgentRole.ROOT, archived: true }),
        agent('w', { parentId: 'lead' }),
        agent('mid', { parentId: 'w', archived: true }),
        agent('sub', { parentId: 'mid', state: AgentState.NEEDS_INPUT }),
      ],
      [run('r1')],
      { waiting: new Set(['sub']) },
    ))
    expect(rows).toHaveLength(1)
    expect(rows[0]!.lead?.id).toBe('w')
    expect(rows[0]!.workers.map((x) => x.agent.id)).toEqual(['sub'])
    expect(rows[0]!.needs).toBe(1)
  })
})

describe('leadRows hideEnded', () => {
  const agents = () => [
    agent('lead', { role: AgentRole.ROOT }),
    agent('live', { parentId: 'lead', state: AgentState.WORKING }),
    agent('idle', { parentId: 'lead' }),
    agent('retired', { parentId: 'lead', state: AgentState.RETIRED }),
    agent('lost', { parentId: 'lead', state: AgentState.EXITED, exitCode: 0 }),
    agent('crashed', { parentId: 'lead', state: AgentState.EXITED, exitCode: 1 }),
    agent('owes', { parentId: 'lead', state: AgentState.EXITED }),
    agent('mid', { parentId: 'lead', state: AgentState.RETIRED }),
    agent('kid', { parentId: 'mid', state: AgentState.WORKING }),
    agent('oldrv', { role: AgentRole.REVIEWER, parentId: 'live', state: AgentState.RETIRED }),
    agent('rv', { role: AgentRole.REVIEWER, parentId: 'live', state: AgentState.WORKING }),
  ]

  it('keeps live and idle agents, puts the ended ones in `ended`, lifts what an ended agent started into its place', () => {
    const [r] = leadRows(host(agents(), [run('r1')], { waiting: new Set(['owes']) }), { hideEnded: true })
    expect(r!.workers.map((w) => w.agent.id).sort()).toEqual(['crashed', 'idle', 'kid', 'live', 'owes'])
    // A retired agent is not listed at all (the palette resumes it); an exited one is in the fold.
    expect(r!.ended.map((a) => a.id)).toEqual(['lost'])
    expect(r!.workers.find((w) => w.agent.id === 'live')!.helpers.map((a) => a.id)).toEqual(['rv'])
  })

  it('keeps an ended agent the UI flags: one that crashed (a failed exit) or left a plan or question, where the others go', () => {
    const [r] = leadRows(host(agents(), [run('r1')], { waiting: new Set(['owes']) }), { hideEnded: true })
    expect(r!.workers.map((w) => w.agent.id)).toContain('owes')
    expect(r!.ended.map((a) => a.id)).not.toContain('owes')
    expect(r!.needs).toBe(1)
  })

  it('lists every agent as before unless asked, and counts the ended ones for the run being finished', () => {
    const [all] = leadRows(host(agents()))
    expect(all!.ended).toEqual([])
    expect(all!.workers.map((w) => w.agent.id)).toContain('retired')
    const [r] = leadRows(host([agent('lead', { role: AgentRole.ROOT, state: AgentState.EXITED }), agent('w', { parentId: 'lead', state: AgentState.RETIRED })]), { hideEnded: true })
    expect(r!.earlier).toBe(true)
    expect(r!.ended).toEqual([])
  })

  it('names only the live read-only agents in the chip', () => {
    const [r] = leadRows(host(agents()), { hideEnded: true })
    expect(helpersLabel(r!.workers.find((w) => w.agent.id === 'live')!.helpers)).toBe('1 review')
  })
})

describe('buildProjects', () => {
  it('merges every host\'s projects: pinned first, then waiting, then the latest; the same folder on two hosts is two projects', () => {
    const a = host([
      agent('l1', { role: AgentRole.ROOT, repo: '/p/app', lastActivity: timestampFromMs(9000) }),
      agent('l2', { role: AgentRole.ROOT, runId: 'r2', repo: '/p/web', lastActivity: timestampFromMs(5000) }),
      agent('l3', { role: AgentRole.ROOT, runId: 'r3', repo: '/p/api', state: AgentState.NEEDS_INPUT }),
    ], [run('r1', { createdAt: timestampFromMs(1000) }), run('r2', { createdAt: timestampFromMs(3000) }), run('r3', { createdAt: timestampFromMs(2000) })], { waiting: new Set(['l3']) })
    const b = host([agent('x', { role: AgentRole.ROOT, repo: '/p/app' })], [run('r1', { createdAt: timestampFromMs(500) })], { hostId: 'g', hostName: 'vps', here: false })
    const p = buildProjects([a, b], { h: ['/p/docs'] })
    // By the newest run's start, not by activity or by what waits: a project does not move while its agents work.
    expect(p.map((x) => `${x.hostName}:${x.name}`)).toEqual(['home:docs', 'home:web', 'home:api', 'home:app', 'vps:app'])
    expect(p[0]).toMatchObject({ pinned: true, runs: [] })
    expect(p.find((x) => x.name === 'api')!.needs).toBe(1)
  })

  it('lists a run with a worker in another repo under that project\'s "Also working here"', () => {
    const p = buildProjects([host([agent('lead', { role: AgentRole.ROOT }), agent('w', { parentId: 'lead', repo: '/p/web' })])], {})
    const web = p.find((x) => x.name === 'web')!
    expect(web.runs).toEqual([])
    expect(web.also.map((r) => r.run.id)).toEqual(['r1'])
    expect(p.find((x) => x.name === 'app')!.runs.map((r) => r.run.id)).toEqual(['r1'])
  })

  it('names read-only agents as one chip', () => {
    const rv = agent('a', { role: AgentRole.REVIEWER })
    expect(helpersLabel([rv, rv, agent('b', { role: AgentRole.ASKER })])).toBe('2 reviews, 1 asker')
    expect(helpersLabel([])).toBe('')
  })
})

describe('stable order', () => {
  it('lists runs newest first and keeps them in place when a state or an activity changes', () => {
    const rows = (state: AgentState, at: number) =>
      leadRows(host([
        agent('l1', { role: AgentRole.ROOT, state, lastActivity: timestampFromMs(at) }),
        agent('l2', { role: AgentRole.ROOT, runId: 'r2', state: AgentState.NEEDS_INPUT }),
      ], [run('r1', { createdAt: timestampFromMs(1000) }), run('r2', { createdAt: timestampFromMs(2000) })])).map((r) => r.run.id)
    expect(rows(AgentState.IDLE, 1)).toEqual(['r2', 'r1'])
    expect(rows(AgentState.WORKING, 99999)).toEqual(['r2', 'r1'])
  })
})

describe('buildHosts', () => {
  const setupRun = run('rs', { setup: true, createdAt: timestampFromMs(10) })
  const hosts = () => [
    host(
      [
        agent('s', { role: AgentRole.ROOT, runId: 'rs', repo: '/state/setup' }),
        agent('c', { role: AgentRole.ROOT, runId: 'r1', repo: '/p/shop-api' }),
        agent('k', { role: AgentRole.ROOT, runId: 'r2', repo: '/p/shop-web' }),
        agent('o', { role: AgentRole.ROOT, runId: 'r3', repo: '/p/other' }),
      ],
      [setupRun, run('r1', { createdAt: timestampFromMs(100) }), run('r2', { createdAt: timestampFromMs(200) }), run('r3', { createdAt: timestampFromMs(300) })],
      { groups: { fleet: ['/p/shop-api', '/p/shop-web', '/p/admin-web'] } },
    ),
  ]

  it('puts the setup run on top, not among the projects', () => {
    const [h] = buildHosts(hosts(), {})
    expect(h!.setup?.run.id).toBe('rs')
    expect(h!.projects.map((p) => p.name)).toEqual(['other'])
  })

  it('shows a super project as one tree of its repos, an empty one too, and leaves them out of the plain projects', () => {
    const [h] = buildHosts(hosts(), {})
    expect(h!.groups).toHaveLength(1)
    expect(h!.groups[0]!.name).toBe('fleet')
    expect(h!.groups[0]!.projects.map((p) => p.name)).toEqual(['shop-api', 'shop-web', 'admin-web'])
    expect(h!.groups[0]!.projects[2]!.runs).toEqual([])
    expect(h!.groups[0]!.newest).toBe(200)
  })

  it("heads a super project's tree with the runs its own agents lead from the scratch folder", () => {
    const hs = [host([agent('g', { role: AgentRole.ROOT, runId: 'r9', repo: '/state/groups/fleet' })], [run('r9', { createdAt: timestampFromMs(900) })], { groups: { fleet: ['/p/shop-api', '/p/shop-web'] } })]
    const [h] = buildHosts(hs, {})
    // Its runs hang off the group's header, not off a pseudo-project row named for the folder; the repos follow.
    expect(h!.groups[0]!.projects.map((p) => p.name)).toEqual(['shop-api', 'shop-web'])
    expect(h!.groups[0]!.own?.runs).toHaveLength(1)
    expect(h!.groups[0]!.newest).toBe(900)
    expect(h!.projects).toEqual([])
  })

  it("keeps a super project's own runs by their own words, not by its scratch folder's path", () => {
    const hs = [host([agent('g', { role: AgentRole.ROOT, runId: 'r9', repo: '/state/groups/fleet' })], [run('r9', { title: 'Plan the rollout', createdAt: timestampFromMs(900) })], { groups: { fleet: ['/p/shop-api'] } })]
    const [found] = filterSections(buildHosts(hs, {}), 'rollout')
    expect(found!.groups[0]!.own?.runs).toHaveLength(1)
    expect(found!.groups[0]!.projects).toEqual([])
    expect(filterSections(buildHosts(hs, {}), 'state')).toEqual([])
  })

  it('makes a section per host, even one with no runs', () => {
    const hs = buildHosts([...hosts(), host([], [], { hostId: 'g', hostName: 'vps', here: false })], {})
    expect(hs.map((h) => h.hostName)).toEqual(['home', 'vps'])
    expect(hs[1]).toMatchObject({ setup: undefined, groups: [], projects: [] })
  })

  it('reads the groups setting and ignores a malformed one', () => {
    expect(groupsOf({ a: ['/x', '/y'], b: 3, c: ['/z', 4] })).toEqual({ a: ['/x', '/y'], c: ['/z'] })
    expect(groupsOf('x')).toEqual({})
    expect(groupsOf(undefined)).toEqual({})
  })
})

describe('filterSections', () => {
  const sections = () =>
    buildHosts(
      [
        host(
          [
            agent('s', { role: AgentRole.ROOT, runId: 'rs', repo: '/state/setup' }),
            agent('c', { role: AgentRole.ROOT, runId: 'r1', repo: '/p/curupira', name: 'curupira-lead' }),
            agent('o', { role: AgentRole.ROOT, runId: 'r3', repo: '/p/other', name: 'other-lead' }),
          ],
          [run('rs', { setup: true }), run('r1', { title: 'fix the cart', createdAt: timestampFromMs(100) }), run('r3', { title: 'ship', createdAt: timestampFromMs(300) })],
          { groups: { fleet: ['/p/curupira', '/p/castanha'] } },
        ),
      ],
      {},
    )

  it('keeps everything for an empty query', () => {
    const all = sections()
    expect(filterSections(all, '  ')).toBe(all)
  })

  it('keeps the projects whose name or path matches, and the members of a super project that match, under their group', () => {
    const [h] = filterSections(sections(), 'cast')
    expect(h!.groups.map((g) => [g.name, g.projects.map((p) => p.name)])).toEqual([['fleet', ['castanha']]])
    expect(h!.projects).toEqual([])
    expect(h!.setup).toBeUndefined()
  })

  it('keeps all of a super project whose name matches', () => {
    const [h] = filterSections(sections(), 'fleet')
    expect(h!.groups[0]!.projects.map((p) => p.name)).toEqual(['curupira', 'castanha'])
  })

  it("finds a project by a run's title, and drops the runs that don't match", () => {
    const [h] = filterSections(sections(), 'cart')
    expect(h!.groups[0]!.projects.map((p) => p.name)).toEqual(['curupira'])
    expect(h!.projects).toEqual([])
    const [o] = filterSections(sections(), 'ship')
    expect(o!.projects.map((p) => p.name)).toEqual(['other'])
  })

  it('keeps the setup chat only for "setup", and drops a host nothing matches in', () => {
    expect(filterSections(sections(), 'setup')[0]!.setup?.run.id).toBe('rs')
    expect(filterSections(sections(), 'zzz')).toEqual([])
  })
})

describe('retired agents', () => {
  it('leave a run of nothing else out of the sidebar, unless one waits on the user', () => {
    const a = [agent('l', { role: AgentRole.ROOT, state: AgentState.RETIRED }), agent('w', { parentId: 'l', state: AgentState.RETIRED })]
    expect(leadRows(host(a), { hideEnded: true })).toEqual([])
    expect(leadRows(host(a, [run('r1')], { waiting: new Set(['w']) }), { hideEnded: true })).toHaveLength(1)
    expect(leadRows(host(a))).toHaveLength(1)
  })

  it('keep a stopped run under Earlier, the row it is deleted from (stopping a run retires its agents)', () => {
    const a = [agent('l', { role: AgentRole.ROOT, state: AgentState.RETIRED })]
    const rows = leadRows(host(a, [run('r1', { status: RunStatus.CLOSED })]), { hideEnded: true })
    expect(rows.map((r) => r.run.id)).toEqual(['r1'])
    expect(rows[0]!.earlier).toBe(true)
  })
})
