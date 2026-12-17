import { AgentPhase, AgentRole, AgentState, RunStatus, type Agent, type Run } from './gen/agentmesh/v1/types_pb'
import { buildTrees, exitKind, isStandbyPlanner, leadOf, repoName, type TreeNode } from './derive'

/** What the sidebar needs of one host. */
export interface SidebarHost {
  hostId: string
  hostName: string
  /** The host is this machine's own daemon: its projects carry no host mark. */
  here: boolean
  /** Its connection is up (a host that is down greys its projects out). */
  up: boolean
  /** Why it is down, for the tooltip. */
  down?: string
  /** Its first snapshot hasn't arrived on a connection that is coming up. */
  loading: boolean
  runs: Record<string, Run>
  agents: Record<string, Agent>
  /** The agents that wait on the user (`ListWaiting`). */
  waiting: ReadonlySet<string>
  /** The host's super projects (`projects.groups`): a name and the repos it holds. */
  groups?: Record<string, string[]>
}

/** A worker of a run, with its read-only agents (reviewers, askers) folded into it and the workers it started under it. */
export interface WorkerRow {
  agent: Agent
  helpers: Agent[]
  workers: WorkerRow[]
  /** It works in another repo than its lead: that repo shows as a tag. */
  elsewhere: boolean
}

/** A run, shown as its lead. */
export interface LeadRow {
  hostId: string
  run: Run
  /** The run's lead; none for a run that has no agent yet. */
  lead?: Agent
  helpers: Agent[]
  workers: WorkerRow[]
  /** The run's ended agents (exited, retired) the sidebar keeps out of its tree: one quiet "N ended" fold at its end. Empty unless asked for (`leadRows`' `hideEnded`). */
  ended: Agent[]
  /** Agents of the run that wait on the user. */
  needs: number
  /** The run's latest activity (ms). */
  last: number
  /** When the run was made (ms): the order of rows is by this, so a row does not move as its agents work. */
  created: number
  /** Closed, or nothing in it is alive: it folds under "Earlier". */
  earlier: boolean
}

export interface ProjectRow {
  /** `hostId` and repo path: the same folder on two hosts is two projects. */
  key: string
  hostId: string
  hostName: string
  here: boolean
  up: boolean
  down?: string
  repo: string
  name: string
  /** Runs led from this project, live ones. */
  runs: LeadRow[]
  /** Its closed and finished runs. */
  earlier: LeadRow[]
  /** Runs led from another project with a worker here ("Also working here"). */
  also: LeadRow[]
  needs: number
  last: number
  /** The newest of its runs' start times (ms): the order. */
  newest: number
  pinned: boolean
}

/** A super project: several repos shown as one tree. */
export interface GroupRow {
  key: string
  hostId: string
  name: string
  /** Its own agents' runs (they run in its scratch folder), named for the group: they hang off its header like a project's runs. */
  own?: ProjectRow
  /** Its repos' projects, in the order the group lists them. */
  projects: ProjectRow[]
  needs: number
  newest: number
}

/** One host's part of the sidebar: its setup chat on top, then its super projects and projects. */
export interface HostSection {
  hostId: string
  hostName: string
  here: boolean
  up: boolean
  down?: string
  loading: boolean
  /** The first-run assistant's run (`Run.setup`): a chat of its own, not a project. */
  setup?: LeadRow
  groups: GroupRow[]
  projects: ProjectRow[]
}

const sameList = <T,>(a: readonly T[], b: readonly T[], same: (x: T, y: T) => boolean = Object.is) => a.length === b.length && a.every((x, i) => same(x, b[i]!))
export const sameWorker = (a: WorkerRow, b: WorkerRow): boolean => a.agent === b.agent && a.elsewhere === b.elsewhere && sameList(a.helpers, b.helpers) && sameList(a.workers, b.workers, sameWorker)

/** Whether two builds of a run's row are the same to draw: `buildProjects` makes every row anew, but the agents and the run in it are the store's own records, unchanged unless an event changed them. */
export const sameLead = (a: LeadRow, b: LeadRow): boolean =>
  a === b || (a.hostId === b.hostId && a.run === b.run && a.lead === b.lead && sameList(a.ended, b.ended) && a.needs === b.needs && a.last === b.last && a.created === b.created && a.earlier === b.earlier && sameList(a.helpers, b.helpers) && sameList(a.workers, b.workers, sameWorker))

/** The same for a project's. */
export const sameProject = (a: ProjectRow, b: ProjectRow): boolean =>
  a === b ||
  (a.key === b.key && a.hostName === b.hostName && a.here === b.here && a.up === b.up && a.down === b.down && a.repo === b.repo && a.name === b.name && a.needs === b.needs && a.last === b.last && a.newest === b.newest && a.pinned === b.pinned &&
    sameList(a.runs, b.runs, sameLead) && sameList(a.earlier, b.earlier, sameLead) && sameList(a.also, b.also, sameLead))

export const sameAgents = (a: readonly Agent[], b: readonly Agent[]) => sameList(a, b)

export const projectKey = (hostId: string, repo: string) => `${hostId}\n${repo}`

/** The project an agent is in, as the sidebar files it: its host and the repo its run's lead works in (else its own). */
export function agentProject(hostId: string, agents: Record<string, Agent> | undefined, agentId: string): string | undefined {
  const a = agents?.[agentId]
  if (!a) return undefined
  const lead = leadOf(Object.values(agents!).filter((x) => x.runId === a.runId))
  return projectKey(hostId, lead?.repo || a.repo)
}

const alive = (a: Agent) => a.state !== AgentState.EXITED && a.state !== AgentState.RETIRED
const retired = (a: Agent) => a.state === AgentState.RETIRED
const helper = (a: Agent) => a.role === AgentRole.REVIEWER || a.role === AgentRole.ASKER || a.role === AgentRole.RESEARCHER
const ms = (t?: { seconds: bigint; nanos: number }) => (t ? Number(t.seconds) * 1000 + Math.floor(t.nanos / 1e6) : 0)
const activity = (a: Agent) => Math.max(ms(a.lastActivity), ms(a.createdAt))

/** The nodes minus the archived ones, an archived agent's children lifted into its place (they may still run). */
const unarchived = (nodes: TreeNode[]): TreeNode[] => nodes.flatMap((n) => (n.agent.archived ? unarchived(n.children) : [n]))

/**
 * A tree node's workers and helpers: read-only agents fold into the agent above them, at any depth under it. An agent
 * that `shown` refuses (an ended one, when the sidebar hides them) goes to `ended`, and what it started stays in its place
 * (so a live reviewer of an ended worker joins its lead's helpers).
 */
function split(nodes: TreeNode[], leadRepo: string, shown: (a: Agent) => boolean, gone: (a: Agent) => boolean, agents: Record<string, Agent>): { helpers: Agent[]; workers: WorkerRow[]; ended: Agent[] } {
  const helpers: Agent[] = []
  const workers: WorkerRow[] = []
  const ended: Agent[] = []
  for (const n of unarchived(nodes)) {
    const under = split(n.children, leadRepo, shown, gone, agents)
    ended.push(...under.ended)
    if (!shown(n.agent)) {
      // A retired agent is not listed at all (the palette finds it and brings it back); an exited one waits in the "Ended" fold.
      if (!gone(n.agent)) ended.push(n.agent)
      helpers.push(...under.helpers)
      workers.push(...under.workers)
      continue
    }
    if (helper(n.agent) || isStandbyPlanner(n.agent, agents)) {
      helpers.push(n.agent)
      // Whatever a read-only agent started folds in with it.
      helpers.push(...under.helpers, ...flatten(under.workers))
      continue
    }
    workers.push({ agent: n.agent, helpers: under.helpers, workers: under.workers, elsewhere: !!n.agent.repo && n.agent.repo !== leadRepo })
  }
  return { helpers, workers, ended }
}

const flatten = (rows: WorkerRow[]): Agent[] => rows.flatMap((w) => [w.agent, ...w.helpers, ...flatten(w.workers)])

/** Every agent of a lead row: the lead, its workers and their helpers. */
export const leadAgents = (r: LeadRow): Agent[] => [...(r.lead ? [r.lead] : []), ...r.helpers, ...flatten(r.workers), ...r.ended]

/** Nothing in the run has a process or a reopen on its way (every agent exited or retired): the host will delete it. */
export const rowEnded = (r: LeadRow): boolean => !leadAgents(r).some((a) => alive(a) || !!a.pendingReopen)

/** The workers of a lead row, at any depth. */
export const allWorkers = (rows: WorkerRow[]): WorkerRow[] => rows.flatMap((w) => [w, ...allWorkers(w.workers)])

/** The runs of one host as lead rows (archived agents left out, their children lifted; a run whose every agent is archived left out). `hideEnded` also drops retired agents (and a run of nothing else) from the rows. */
export function leadRows(h: SidebarHost, o: { hideEnded?: boolean } = {}): LeadRow[] {
  const out: LeadRow[] = []
  // An ended agent stays in the tree only while the UI flags it as needing attention: something waits on the user from it, or
  // it exited by failing (a crash, a lost terminal: Watch all's "failed" bucket, `exitKind`). One stopped or retired on purpose, or that finished, is ended.
  const shown = (a: Agent) => !o.hideEnded || alive(a) || h.waiting.has(a.id) || (a.state === AgentState.EXITED && exitKind(a) === 'failed')
  for (const t of buildTrees(h.runs, h.agents)) {
    const roots = unarchived(t.roots)
    if (t.roots.length > 0 && roots.length === 0) continue
    // The lead is the run's root agent; any other top-level agent (its parent unknown) shows as one of its workers.
    const leadAt = Math.max(0, roots.findIndex((n) => n.agent.role === AgentRole.ROOT))
    const lead = roots[leadAt]
    const rest = roots.filter((_, i) => i !== leadAt)
    const leadRepo = lead?.agent.repo ?? ''
    const parts = split([...(lead?.children ?? []), ...rest], leadRepo, shown, o.hideEnded ? (a) => retired(a) && !h.waiting.has(a.id) : () => false, h.agents)
    const row: LeadRow = { hostId: h.hostId, run: t.run, lead: lead?.agent, helpers: parts.helpers, workers: parts.workers, ended: parts.ended, needs: 0, last: 0, created: 0, earlier: false }
    const all = leadAgents(row)
    // An open run of nothing but retired agents is out of the sidebar: resumable from the palette, not a row to scroll past. A stopped run stays under Earlier (stopping retires its agents): that row is where it is deleted.
    if (o.hideEnded && t.run.status !== RunStatus.CLOSED && roots.length > 0 && roots.every((n) => allRetired(n, h.waiting))) continue
    row.needs = all.filter((a) => h.waiting.has(a.id)).length
    row.last = Math.max(ms(t.run.createdAt), ...all.map(activity))
    row.created = ms(t.run.createdAt)
    row.earlier = t.run.status === RunStatus.CLOSED || (all.length > 0 && !all.some(alive))
    out.push(row)
  }
  // Newest run first, and it stays where it is: a state change moves nothing (what waits on the user glows instead).
  return out.sort((a, b) => b.created - a.created || a.run.id.localeCompare(b.run.id))
}

const allRetired = (n: TreeNode, waiting: ReadonlySet<string>): boolean => retired(n.agent) && !waiting.has(n.agent.id) && n.children.every((c) => allRetired(c, waiting))

/**
 * The sidebar's projects across every host: a project is a repo some run is led from or works in, plus the ones the
 * user pinned. Pinned first (in pin order), then by the start of the newest run, then by name: nothing here moves
 * because an agent changed state (a project with something waiting on the user glows instead).
 * A run sits under its lead's project; a worker in another repo lists the run under that project's "Also working here".
 * The setup assistant's run is no project's: `buildHosts` shows it on top.
 */
export function buildProjects(hosts: SidebarHost[], pins: Record<string, string[]>): ProjectRow[] {
  const by = new Map<string, ProjectRow>()
  const get = (h: SidebarHost, repo: string): ProjectRow => {
    const key = projectKey(h.hostId, repo)
    let p = by.get(key)
    if (!p) {
      const pinned = (pins[h.hostId] ?? []).includes(repo)
      p = { key, hostId: h.hostId, hostName: h.hostName, here: h.here, up: h.up, down: h.down, repo, name: repoName(repo) || 'No project', runs: [], earlier: [], also: [], needs: 0, last: 0, newest: 0, pinned }
      by.set(key, p)
    }
    return p
  }
  for (const h of hosts) {
    for (const repo of pins[h.hostId] ?? []) get(h, repo)
    for (const r of leadRows(h, { hideEnded: true })) {
      if (r.run.setup) continue
      const home = r.lead?.repo ?? ''
      const p = get(h, home)
      ;(r.earlier ? p.earlier : p.runs).push(r)
      if (!r.earlier) p.needs += r.needs
      p.last = Math.max(p.last, r.last)
      p.newest = Math.max(p.newest, r.created)
      const others = new Set(allWorkers(r.workers).filter((w) => w.elsewhere).map((w) => w.agent.repo))
      for (const repo of others) {
        if (r.earlier) continue
        const q = get(h, repo)
        q.also.push(r)
        q.last = Math.max(q.last, r.last)
        q.newest = Math.max(q.newest, r.created)
      }
    }
  }
  const pinAt = (p: ProjectRow) => {
    const i = (pins[p.hostId] ?? []).indexOf(p.repo)
    return i < 0 ? Number.MAX_SAFE_INTEGER : i
  }
  return [...by.values()].sort(
    (a, b) => Number(b.pinned) - Number(a.pinned) || (a.pinned && b.pinned ? pinAt(a) - pinAt(b) || a.hostName.localeCompare(b.hostName) : 0) || b.newest - a.newest || a.name.localeCompare(b.name) || a.hostName.localeCompare(b.hostName),
  )
}

/** The `projects.groups` setting as a record (a malformed value is no groups). */
export function groupsOf(v: unknown): Record<string, string[]> {
  if (!v || typeof v !== 'object' || Array.isArray(v)) return {}
  const out: Record<string, string[]> = {}
  for (const [name, repos] of Object.entries(v)) if (Array.isArray(repos)) out[name] = repos.filter((r): r is string => typeof r === 'string' && r !== '')
  return out
}

/**
 * The sidebar by host: each host's setup chat on top, then its super projects (their repos as one tree) and the projects
 * no group holds. A group's repos show even before any run is in them. With one host there is one section.
 */
export function buildHosts(hosts: SidebarHost[], pins: Record<string, string[]>): HostSection[] {
  const all = buildProjects(hosts, pins)
  return hosts.map((h) => {
    const mine = all.filter((p) => p.hostId === h.hostId)
    const held = new Set<string>()
    const groups: GroupRow[] = Object.entries(h.groups ?? {})
      .filter(([, repos]) => repos.length > 0)
      .map(([name, repos]) => {
        // The group's own agents run in its scratch folder (`<state>/groups/<name>`): they head its tree, named for it.
        const own = mine.find((p) => p.repo.endsWith(`/groups/${name}`))
        const projects = repos.map((repo) => mine.find((p) => p.repo === repo) ?? emptyProject(h, repo, pins))
        const all = own ? [own, ...projects] : projects
        for (const r of repos) held.add(r)
        if (own) held.add(own.repo)
        return { key: `${h.hostId}\ngroup:${name}`, hostId: h.hostId, name, own: own && { ...own, name }, projects, needs: all.reduce((n, p) => n + p.needs, 0), newest: Math.max(0, ...all.map((p) => p.newest)) }
      })
      .sort((a, b) => b.newest - a.newest || a.name.localeCompare(b.name))
    const setup = leadRows(h, { hideEnded: true }).find((r) => r.run.setup)
    return { hostId: h.hostId, hostName: h.hostName, here: h.here, up: h.up, down: h.down, loading: h.loading, setup, groups, projects: mine.filter((p) => !held.has(p.repo)) }
  })
}

const emptyProject = (h: SidebarHost, repo: string, pins: Record<string, string[]>): ProjectRow => ({
  key: projectKey(h.hostId, repo), hostId: h.hostId, hostName: h.hostName, here: h.here, up: h.up, down: h.down, repo, name: repoName(repo) || 'No project',
  runs: [], earlier: [], also: [], needs: 0, last: 0, newest: 0, pinned: (pins[h.hostId] ?? []).includes(repo),
})

/**
 * What the sidebar's filter keeps: the projects whose name or path has every word of the query, with all their runs, and else the runs
 * (with the project around them) whose title, agents' names, CLIs or models have every word. A super project whose name matches keeps
 * all its repos, else only the repos that match; a group with none left, and an empty host, drop out. Setup stays when "setup" matches.
 * An empty query keeps all.
 */
export function filterSections(sections: HostSection[], query: string): HostSection[] {
  const words = query.toLowerCase().split(/\s+/).filter(Boolean)
  if (words.length === 0) return sections
  const hit = (text: string) => words.every((w) => text.toLowerCase().includes(w))
  const hitRow = (r: LeadRow) => hit([r.run.title, ...leadAgents(r).flatMap((a) => [a.name, a.kind, a.model])].join(' '))
  const project = (p: ProjectRow): ProjectRow | undefined => {
    if (hit(`${p.name} ${p.repo}`)) return p
    const runs = p.runs.filter(hitRow)
    const earlier = p.earlier.filter(hitRow)
    const also = p.also.filter(hitRow)
    return runs.length + earlier.length + also.length === 0 ? undefined : { ...p, runs, earlier, also }
  }
  return sections
    .map((h): HostSection => {
      const groups = h.groups.flatMap((g): GroupRow[] => {
        if (hit(g.name)) return [g]
        const projects = g.projects.flatMap((p) => project(p) ?? [])
        // The group's own runs match by their own words (its name did not): the scratch folder's path is no reason to keep them.
        const mine = g.own && { ...g.own, runs: g.own.runs.filter(hitRow), earlier: g.own.earlier.filter(hitRow), also: g.own.also.filter(hitRow) }
        const own = mine && mine.runs.length + mine.earlier.length + mine.also.length > 0 ? mine : undefined
        return projects.length === 0 && !own ? [] : [{ ...g, own, projects }]
      })
      return { ...h, setup: h.setup && hit('setup') ? h.setup : undefined, groups, projects: h.projects.flatMap((p) => project(p) ?? []) }
    })
    .filter((h) => h.setup || h.groups.length > 0 || h.projects.length > 0)
}

export const sameSetup = (a?: LeadRow, b?: LeadRow) => (a && b ? sameLead(a, b) : a === b)

/** "1 planner", "2 reviews", "1 asker", "1 researcher", "1 planner, 2 reviews, 1 researcher, 1 asker": a worker's helpers as one chip, or nothing. */
export function helpersLabel(helpers: Agent[]): string {
  const planners = helpers.filter((a) => a.phase === AgentPhase.PLANNING && !!a.executorId && a.state !== AgentState.NEEDS_INPUT && a.state !== AgentState.ERROR).length
  const reviews = helpers.filter((a) => a.role === AgentRole.REVIEWER).length
  const researchers = helpers.filter((a) => a.role === AgentRole.RESEARCHER).length
  const asks = helpers.length - planners - reviews - researchers
  return [
    planners > 0 ? `${planners} ${planners === 1 ? 'planner' : 'planners'}` : '',
    reviews > 0 ? `${reviews} ${reviews === 1 ? 'review' : 'reviews'}` : '',
    researchers > 0 ? `${researchers} ${researchers === 1 ? 'researcher' : 'researchers'}` : '',
    asks > 0 ? `${asks} ${asks === 1 ? 'asker' : 'askers'}` : '',
  ].filter(Boolean).join(', ')
}

/** Whether any of these agents is working now (the helpers chip spins while one is). */
export const anyWorking = (agents: Agent[]) => agents.some((a) => a.state === AgentState.WORKING || a.state === AgentState.STARTING)
