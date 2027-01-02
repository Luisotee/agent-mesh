import { runsAJob, waitsForMore, worksForLead } from '@/active'
import { exitKind, heldForLead, isGroupFolder, isLead, isStandbyPlanner, repoName } from '@/derive'
import { AgentWaitKind, type AgentWait, type PendingPermission, type Waiting as WaitingRow } from '@/gen/agentmesh/v1/mesh_pb'
import type { PullRequest } from '@/gen/agentmesh/v1/pr_pb'
import { AgentPhase, AgentRole, AgentState, MessageType, RunStatus, type Agent, type Message, type Run } from '@/gen/agentmesh/v1/types_pb'
import { jsonOf } from '@/prefs'
import { groupsOf } from '@/sidebar'
import type { HostState } from '@/store'
import { t } from '@/lang'

/**
 * The lists the client shows of one host: its projects with their leads, and what each agent is doing. The rules are the
 * desktop app's (`app/crates/client/src/lists.rs`), so the same agent reads the same in both.
 */

export type Stage = 'planning' | 'building' | 'review' | 'checks' | 'needs' | 'done' | 'failed'

/** The status bucket an agent is in, in the order they ask for the user. `later` goes on by itself at the time it named. */
export type Bucket = 'needs' | 'failed' | 'review' | 'working' | 'later' | 'idle' | 'done'

export interface View {
  /** Two to four words: the title its starter wrote, else its name without its repo's. */
  name: string
  stage?: Stage
  bucket: Bucket
  /** How many agents of its run an idle lead waits on. */
  workers: number
  /** A worker stopped or retired before it reported: its work ended, but it did not finish. */
  cutShort: boolean
  /** Nothing of it runs or is about to, it waits for nothing and has no task it hasn't reported on: what it did before is all there is. Only then is it done, or merged. */
  rests: boolean
  /** Idle after its report with a job of its own still running: no work its lead waits for. */
  leftover: boolean
}

export interface Worker {
  agent: Agent
  helpers: Agent[]
  workers: Worker[]
  /** It works in another repo than its lead. */
  elsewhere: boolean
}

export interface Lead {
  hostId: string
  run: Run
  /** The run's own lead; none for a run that has no agent yet. */
  agent?: Agent
  /** Another run's lead that leads this one. */
  ledBy?: Agent
  helpers: Agent[]
  workers: Worker[]
  /** The agents of the run that are over, the latest first. */
  finished: Agent[]
  /** Agents of the run that wait on the user. */
  needs: number
  /** It has something new for the user that no device of theirs has read. */
  unread: boolean
  last: number
  created: number
  /** When the user last wrote to the run's lead (ms), or its start when they have not: the order of the leads. */
  wrote: number
  /** Closed, or nothing in it is alive. */
  earlier: boolean
}

export interface Project {
  /** Stable across updates and the same on every device: its host, then the repo's folder or `group:<name>`. */
  key: string
  hostId: string
  name: string
  /** Its folder on the host; empty for a super project. */
  repo: string
  /** The projects a super project holds, in the order its group lists them; empty for a project. */
  parts: Project[]
  /** A super project's key in `projects.groups`: the folder of its own leads, so never changed by a new name. */
  group?: string
  /** The folder a super project's own leads run in, once one has. */
  folder?: string
  /** The super project this one is in. */
  within?: Project
  /** Its leads; a super project's are those across its repos, each repo keeps its own. */
  leads: Lead[]
  earlier: Lead[]
  /** Runs led from another project with a worker here. */
  also: Lead[]
  needs: number
  newest: number
  /** The colour the user gave it, by name; empty when none. */
  colour: string
  /** The user keeps it in the rail with nothing running (`projects.shown`). */
  shown: boolean
  /** General, the place for work of no project: always there, and with no repo of the user's. */
  general?: boolean
}

export interface Lists {
  projects: Project[]
  /** General; none on a host from before it, which has an Operator. */
  general?: Project
  /** On such a host, the first-run assistant's run: a chat of its own, not a project. */
  operator?: Lead
  views: Record<string, View>
  /** Which agents wait on the user, at a dialog of their terminal too. */
  asking: ReadonlySet<string>
}

const ms = (t?: { seconds: bigint; nanos: number }) => (t ? Number(t.seconds) * 1000 + Math.floor(t.nanos / 1e6) : 0)
export const isAlive = (a: Agent) => a.state !== AgentState.EXITED && a.state !== AgentState.RETIRED
/** No process and none on its way. */
const hasStopped = (a: Agent) => !isAlive(a) && !a.pendingReopen
export const isHelper = (a: Agent) => a.role === AgentRole.REVIEWER || a.role === AgentRole.ASKER || a.role === AgentRole.RESEARCHER
const seenAt = (a: Agent) => Math.max(ms(a.lastActivity), ms(a.createdAt))

/** When a declared wait ends, if that is still ahead. */
export function waitUntil(w: AgentWait | undefined): number | undefined {
  const at = w?.kind === AgentWaitKind.DECLARED ? ms(w.until) : 0
  return at > Date.now() ? at : undefined
}

/** Roots first, one that is not retired before the retired ones (of those, the last to lead first); then start order. */
function order(a: Agent, b: Agent): number {
  const rank = (x: Agent) => (x.role !== AgentRole.ROOT ? 2 : x.state === AgentState.RETIRED ? 1 : 0)
  const [ra, rb] = [rank(a), rank(b)]
  const start = ra === 1 ? ms(b.createdAt) - ms(a.createdAt) : ms(a.createdAt) - ms(b.createdAt)
  return ra - rb || start || a.name.localeCompare(b.name)
}

/** A short name for an agent: the one its starter wrote, else its name without its repo's, in words. */
export function shortName(a: Agent): string {
  if (a.title.trim()) return a.title.trim()
  const repo = repoName(a.repo).toLowerCase()
  // General's agents are named general-* though its folder is setup: strip either prefix there.
  const prefixes = repo === 'setup' ? ['general', repo] : [repo]
  const hit = prefixes.find((p) => p && a.name.toLowerCase().startsWith(`${p}-`))
  const rest = hit ? a.name.slice(hit.length + 1) : a.name
  const words = rest.split(/[-_]+/).filter(Boolean).join(' ') || a.name
  return words.charAt(0).toUpperCase() + words.slice(1)
}

interface Facts {
  ask?: WaitingRow
  prompt?: PendingPermission
  wait?: AgentWait
  report?: Message
  helpers: number
  openPr: boolean
}

function stageOf(a: Agent, f: Facts, rests: boolean): Stage | undefined {
  const dialog = f.wait?.kind === AgentWaitKind.DIALOG && (a.state === AgentState.IDLE || a.state === AgentState.STARTING)
  if (f.ask || f.prompt || dialog || ((a.state === AgentState.NEEDS_INPUT || a.state === AgentState.UNKNOWN) && a.needsInput > 0)) return 'needs'
  if (a.state === AgentState.ERROR || f.report?.type === MessageType.FAILED) return 'failed'
  if (rests && f.report?.type === MessageType.DONE) return 'done'
  if (f.helpers > 0) return 'review'
  // Only with an open pull request is a command, or a wait it declared, its checks.
  if (f.openPr && (f.wait?.kind === AgentWaitKind.BACKGROUND || f.wait?.kind === AgentWaitKind.DECLARED)) return 'checks'
  if (a.phase === AgentPhase.PLANNING && isAlive(a)) return 'planning'
  return runsAJob(f.wait) || a.state === AgentState.WORKING ? 'building' : undefined
}

function bucketOf(a: Agent, waits: boolean, prs: PullRequest[], goesOn: Bucket | undefined, rests: boolean): Bucket {
  if (waits) return 'needs'
  // It has ended and is about to be brought back.
  if (!isAlive(a) && !hasStopped(a)) return 'working'
  if (a.state === AgentState.ERROR || a.state === AgentState.LIMITED) return 'failed'
  // A lead is never folded away; a worker or helper that ended is history, and its lead is told how.
  if (a.state === AgentState.EXITED && a.role === AgentRole.ROOT && exitKind(a) === 'failed') return 'failed'
  // A worker at a tool prompt its lead answers is working, not the user's.
  if (a.state === AgentState.WORKING || a.state === AgentState.NEEDS_INPUT || a.state === AgentState.STARTING || a.state === AgentState.UNKNOWN) return 'working'
  // What it does now comes before what became of its earlier pull requests.
  if (goesOn) return goesOn
  if (a.role === AgentRole.WORKER && !a.peer) {
    if (prs.some((p) => p.state === 'open' && !p.draft)) return 'review'
    if (rests && prs.length > 0 && prs.every((p) => p.state !== 'open')) return 'done'
  }
  return a.state === AgentState.IDLE ? 'idle' : 'done'
}

/** What was last said of each agent's work: the task it was given, or its `done` or `failed` on it. */
function lastOf(messages: Record<string, Message>): Map<string, Message> {
  const out = new Map<string, Message>()
  const all = Object.values(messages).filter((m) => m.type === MessageType.DONE || m.type === MessageType.FAILED || m.type === MessageType.TASK)
  for (const m of all.sort((a, b) => ms(a.createdAt) - ms(b.createdAt))) {
    if (m.type === MessageType.TASK) out.set(m.toId, m)
    else if (m.from) out.set(m.from.id, m)
  }
  return out
}

function viewsOf(s: HostState): Record<string, View> {
  // Nothing of a closed run waits: the host ends some prompts with no event, so one may still be held here.
  const over = (id: string) => s.runs[s.agents[id]?.runId ?? '']?.status === RunStatus.CLOSED
  const asks = new Map(s.waiting.filter((w) => w.forUser && !over(w.agentId)).map((w) => [w.agentId, w]))
  const prompts = new Map(s.permissions.filter((p) => !heldForLead(p) && !over(p.agentId)).map((p) => [p.agentId, p]))
  const said = lastOf(s.messages)
  const helpers = new Map<string, number>()
  const busy = new Map<string, Set<string>>()
  const add = (key: string, id: string) => busy.set(key, (busy.get(key) ?? new Set()).add(id))
  for (const a of Object.values(s.agents)) {
    if (isHelper(a) && isAlive(a) && a.state !== AgentState.IDLE) helpers.set(a.parentId, (helpers.get(a.parentId) ?? 0) + 1)
    if (a.state === AgentState.WORKING || a.state === AgentState.STARTING || (a.state === AgentState.IDLE && worksForLead(s.agentWaits[a.id]))) {
      // The agents of another run it leads have the lead as their parent.
      add(a.runId, a.id)
      add(a.parentId, a.id)
    }
  }
  const out: Record<string, View> = {}
  for (const a of Object.values(s.agents)) {
    const prs = s.pullRequests[a.id]?.pullRequests ?? []
    const wait = s.agentWaits[a.id]
    const last = said.get(a.id)
    const f: Facts = { ask: asks.get(a.id), prompt: prompts.get(a.id), wait, report: last?.type === MessageType.TASK ? undefined : last, helpers: helpers.get(a.id) ?? 0, openPr: prs.some((p) => p.state === 'open') }
    const mine = isLead(a) && a.state === AgentState.IDLE ? new Set([...(busy.get(a.runId) ?? []), ...(busy.get(a.id) ?? [])]) : new Set<string>()
    mine.delete(a.id)
    const idle = a.state === AgentState.IDLE
    const goesOn = !idle ? undefined : mine.size > 0 || f.helpers > 0 || runsAJob(wait) ? 'working' : waitsForMore(wait) ? 'later' : undefined
    // The host says "reported" of one that owes nothing; with all its run's messages here, they say it.
    const owes = last?.type === MessageType.TASK || wait?.kind === AgentWaitKind.DIALOG || wait?.kind === AgentWaitKind.ANSWER
      || (wait?.kind === AgentWaitKind.MESSAGE && s.messageLoad[a.runId] !== 'loaded')
    const rests = (idle || hasStopped(a)) && !goesOn && !owes
    const stopped = a.state === AgentState.RETIRED || (a.state === AgentState.EXITED && exitKind(a) === 'stopped')
    out[a.id] = {
      name: shortName(a),
      stage: stageOf(a, f, rests),
      bucket: bucketOf(a, !!f.ask || !!f.prompt, prs, goesOn, rests),
      rests,
      leftover: idle && !!wait?.reported,
      // The host counts those too that wait for something themselves.
      workers: Math.max(mine.size, wait?.kind === AgentWaitKind.AGENTS ? wait.count : 0),
      // Without the run's messages nobody knows whether it reported.
      cutShort: a.role === AgentRole.WORKER && stopped && !a.executorId && s.messageLoad[a.runId] === 'loaded' && !f.report && !prs.some((p) => p.state === 'merged'),
    }
  }
  return out
}

/** The workers and helpers among `agents` and what they started; one that ended or was archived gives its place to its children. */
function split(agents: Agent[], children: Map<string, Agent[]>, seen: Set<string>, leadRepo: string, s: HostState, asking: ReadonlySet<string>): { helpers: Agent[]; workers: Worker[] } {
  const helpers: Agent[] = []
  const workers: Worker[] = []
  const flat = (rows: Worker[]): Agent[] => rows.flatMap((w) => [w.agent, ...w.helpers, ...flat(w.workers)])
  for (const a of agents) {
    // Each agent once, so a parent loop in corrupt data ends.
    if (seen.has(a.id)) continue
    seen.add(a.id)
    const under = split(children.get(a.id) ?? [], children, seen, leadRepo, s, asking)
    if (a.archived || !(isAlive(a) || asking.has(a.id) || a.pendingReopen)) {
      helpers.push(...under.helpers)
      workers.push(...under.workers)
    } else if (isStandbyPlanner(a, s.agents) && !asking.has(a.id)) {
      // Its builder carries the row; its chat is reached from there ("Planner's chat").
      helpers.push(...under.helpers, ...flat(under.workers))
    } else if (isHelper(a)) helpers.push(a, ...under.helpers, ...flat(under.workers))
    else workers.push({ agent: a, ...under, elsewhere: !!a.repo && a.repo !== leadRepo })
  }
  return { helpers, workers }
}

/** The repo an agent under a lead wears, in colour and name: its own, when that is not its lead's. */
export const otherRepo = (lists: Lists, a: Agent, lead?: Lead): Project | undefined =>
  lead?.agent && a.repo !== lead.agent.repo ? lists.projects.find((p) => p.repo !== '' && p.repo === a.repo) : undefined

export const leadAgents = (l: Lead): Agent[] => {
  const flat = (rows: Worker[]): Agent[] => rows.flatMap((w) => [w.agent, ...w.helpers, ...flat(w.workers)])
  return [...(l.agent ? [l.agent] : []), ...l.helpers, ...flat(l.workers)]
}

function leadsOf(hostId: string, s: HostState, asking: ReadonlySet<string>): Lead[] {
  const byRun = new Map<string, Agent[]>()
  for (const a of Object.values(s.agents)) byRun.set(a.runId, [...(byRun.get(a.runId) ?? []), a])
  const out: Lead[] = []
  for (const run of Object.values(s.runs)) {
    const members = (byRun.get(run.id) ?? []).sort(order)
    // The host archives a stopped lead by itself: its run is still one of the finished ones, opened at that lead.
    const archived = members.length > 0 && members.every((a) => a.archived)
    const roots = members.filter((a) => a.role === AgentRole.ROOT)
    const lead = roots.find((a) => !a.archived) ?? (run.leadId ? undefined : roots[0])
    const known = new Set(members.map((a) => a.id))
    const children = new Map<string, Agent[]>()
    const tops: Agent[] = []
    for (const a of members) {
      if (a === lead) continue
      // A planner on standby hangs under its executor, so it folds into the executor's helpers.
      const parent = isStandbyPlanner(a, s.agents) && known.has(a.executorId) ? a.executorId : a.parentId
      if (known.has(parent)) children.set(parent, [...(children.get(parent) ?? []), a])
      else tops.push(a)
    }
    const seen = new Set(lead ? [lead.id] : [])
    const first = split([...((lead && children.get(lead.id)) ?? []), ...tops], children, seen, lead?.repo ?? '', s, asking)
    const rest = split(members, children, seen, lead?.repo ?? '', s, asking)
    const row: Lead = {
      hostId, run, agent: lead, ledBy: run.leadId ? s.agents[run.leadId] : undefined,
      helpers: [...first.helpers, ...rest.helpers], workers: [...first.workers, ...rest.workers],
      finished: [], needs: 0, unread: run.newsSeq > run.readSeq, last: 0, created: ms(run.createdAt), wrote: Math.max(ms(run.createdAt), ms(run.userWroteAt)), earlier: false,
    }
    const shown = leadAgents(row)
    const inTree = new Set(shown.map((a) => a.id))
    row.finished = members.filter((a) => a.role !== AgentRole.ROOT && !isAlive(a) && !inTree.has(a.id)).sort((a, b) => seenAt(b) - seenAt(a))
    row.needs = shown.filter((a) => asking.has(a.id)).length
    row.last = Math.max(row.created, ...members.map(seenAt))
    // One whose lead crashed stays in sight until the user has opened it.
    const crashed = row.unread && !lead?.archived && lead?.state === AgentState.EXITED && exitKind(lead) === 'failed'
    row.earlier = archived || run.status === RunStatus.CLOSED || (!crashed && members.length > 0 && members.every(hasStopped) && (!row.ledBy || hasStopped(row.ledBy)))
    out.push(row)
  }
  return out.sort((a, b) => b.created - a.created || a.run.id.localeCompare(b.run.id))
}

const strings = (v: unknown): string[] => (Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string' && x !== '').map((x) => x.replace(/\/+$/, '')) : [])

/** The setting that keeps a project in sight with nothing running, in the order they were pinned. */
export const SHOWN = 'projects.shown'
/** The names and colours the user gave projects, by repo or `group:<name>`. */
export const LOOKS = 'projects.looks'
/** The super projects: a name to the folders it holds. */
export const GROUPS = 'projects.groups'
export const pinsOf = (s: HostState) => strings(jsonOf(s.settings[SHOWN]))

export interface Looks { [key: string]: { name?: string; colour?: string } }
export function looksOf(s: HostState): Looks {
  const v = jsonOf(s.settings[LOOKS])
  return v && typeof v === 'object' && !Array.isArray(v) ? (v as Looks) : {}
}

/** General's folder on a host that has it. */
export const generalPath = (s: HostState): string => (s.daemon?.capabilities.includes('general') ? s.daemon.generalPath : '')
/** A run is the Operator only on a host from before General: a newer one keeps the mark for older apps. */
export const isOperator = (s: HostState, run?: Run): boolean => !!run?.setup && !generalPath(s)

function projectsOf(hostId: string, s: HostState, leads: Lead[], pinned: string[]): Project[] {
  const looks = looksOf(s)
  const shown = [...new Set([...pinsOf(s), ...pinned])]
  const by = new Map<string, Project>()
  const get = (repo: string): Project => {
    let p = by.get(repo)
    if (!p) {
      p = { key: `${hostId}:${repo}`, hostId, repo, name: looks[repo]?.name || repoName(repo) || t('No repository'), parts: [], leads: [], earlier: [], also: [], needs: 0, newest: 0, colour: looks[repo]?.colour ?? '', shown: shown.includes(repo) }
      by.set(repo, p)
    }
    return p
  }
  const home = generalPath(s)
  if (home) by.set(home, { ...get(home), name: t('General'), general: true, shown: false })
  shown.forEach(get)
  const elsewhere = (rows: Worker[]): string[] => rows.flatMap((w) => [...(w.elsewhere ? [w.agent.repo] : []), ...elsewhere(w.workers)])
  for (const l of leads) {
    const p = get(l.agent?.repo ?? '')
    p.newest = Math.max(p.newest, l.created)
    if (l.earlier) p.earlier.push(l)
    else {
      p.needs += l.needs
      p.leads.push(l)
      for (const repo of new Set(elsewhere(l.workers))) {
        get(repo).also.push(l)
        get(repo).newest = Math.max(get(repo).newest, l.created)
      }
    }
  }
  const newest = (a: Project, b: Project) => b.newest - a.newest || a.name.localeCompare(b.name)
  const held = new Set<string>()
  const groups: Project[] = []
  for (const [name, repos] of Object.entries(groupsOf(jsonOf(s.settings[GROUPS])))) {
    if (repos.length === 0) continue
    // The group's own agents run in its scratch folder (`<state>/groups/<name>`).
    const own = [...by.values()].find((p) => isGroupFolder(p.repo, name))
    const parts = repos.map(get)
    const look = looks[`group:${name}`]
    const group: Project = {
      key: `${hostId}:group:${name}`, hostId, repo: '', name: look?.name || name, group: name, folder: own?.repo, parts,
      leads: own?.leads ?? [], earlier: own?.earlier ?? [], also: own?.also ?? [], needs: own?.needs ?? 0,
      newest: Math.max(...[own, ...parts].map((p) => p?.newest ?? 0)), colour: look?.colour ?? '', shown: parts.some((p) => p.shown),
    }
    if (own) held.add(own.repo)
    // A repo in two super projects stands in the first.
    for (const p of parts) p.within ??= group
    groups.push(group)
  }
  // A run with no agent says no place to work in (a lead that could not start): there is no project to name or open.
  const named = [...by.values()].filter((p) => !held.has(p.repo) && (p.repo || p.needs > 0 || p.leads.some((l) => leadAgents(l).length > 0)))
  return [...named.filter((p) => p.general), ...groups.sort(newest), ...named.filter((p) => !p.general).sort(newest)]
}

/** How many of its agents wait for the user, those of the repos of a super project too. */
export const needsOf = (p: Project): number => p.needs + p.parts.reduce((n, x) => n + x.needs, 0)
/** A lead of it, or of a repo of it, has something new. */
export const isUnread = (p: Project): boolean => p.leads.some((l) => l.unread) || p.parts.some(isUnread)

const cache = new Map<string, { of: unknown[]; lists: Lists; until: number }>()

const NO_PINS: string[] = []

/** A host's lists, made again only when something they read changed. */
export function listsOf(hostId: string, s: HostState, pinned: string[] = NO_PINS): Lists {
  const of = [s.agents, s.runs, s.waiting, s.permissions, s.agentWaits, s.leadLastMessages, s.pullRequests, s.messages, s.messageLoad, s.settings, generalPath(s), pinned]
  const hit = cache.get(hostId)
  if (hit && Date.now() < hit.until && hit.of.every((x, i) => x === of[i])) return hit.lists
  const views = viewsOf(s)
  const asking = new Set(Object.keys(views).filter((id) => views[id]!.bucket === 'needs' || views[id]!.stage === 'needs'))
  const leads = leadsOf(hostId, s, asking)
  const projects = projectsOf(hostId, s, leads.filter((l) => !isOperator(s, l.run)), pinned)
  const lists: Lists = { views, asking, general: projects.find((p) => p.general), operator: leads.find((l) => isOperator(s, l.run) && l.run.status !== RunStatus.CLOSED), projects }
  cache.set(hostId, { of, lists, until: Math.min(...Object.values(s.agentWaits).map((w) => waitUntil(w) ?? Infinity)) })
  return lists
}
