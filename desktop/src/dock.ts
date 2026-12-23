import { compareMessages } from './order'
import { isBackground, isLead, isStandbyPlanner } from './derive'
import { AgentState, MessageType, RunStatus, type Agent, type Message, type Run } from './gen/agentmesh/v1/types_pb'
import { WaitingKind, type AgentWait, type Waiting as WaitingRow } from './gen/agentmesh/v1/mesh_pb'
import { NEW_FOR_MS, tabKey, type WorkspaceState } from './workspace'
import type { AgentPullRequests } from './gen/agentmesh/v1/pr_pb'
import { helpersOf, STAGE_RANK, stageOf, type Stage, type StageFacts } from './stage'

/** Whether an agent has a pull request still open (or not yet read): the road to a merge is ahead of it. */
const hasOpenPr = (p?: AgentPullRequests) => !!p?.pullRequests.some((x) => x.state === 'open' || x.state === 'unknown')

/** What the dock needs of one host: its runs, agents and the messages the app has seen. */
export interface HostView {
  hostId: string
  hostName: string
  runs: Record<string, Run>
  agents: Record<string, Agent>
  messages: Record<string, Message>
  /** How far the host's clock is ahead of ours (ms). */
  clockSkewMs: number
  /** Every wait the host lists (`ListWaiting`, for the user or not): who is waiting on an answer. */
  waitingAll?: WaitingRow[]
  /** What each idle agent waits on (`ListAgentWaits`), by agent id. */
  agentWaits?: Record<string, AgentWait>
  /** Each change worker's pull requests (`ListPullRequests`), by agent id: only an agent with an open one is at its checks. */
  pullRequests?: Record<string, AgentPullRequests>
}

export interface Tile {
  key: string
  hostId: string
  hostName: string
  clockSkewMs: number
  agent: Agent
  run?: Run
  /** Started while the app was open and not looked at yet. */
  isNew: boolean
  /** The tool the agent is running now, while it works. */
  activity: string
  /** The last message the agent sent that the app has seen. */
  lastSent?: Message
  /** The agent waits on an answer to a question or plan it sent. */
  waiting: boolean
  /** What the agent waits on while it is idle, as the host says: worded on the tile, and a background job or a declared wait keeps it live. */
  wait?: AgentWait
  /** Where the agent is in its work (see `stage.ts`); none while it rests. */
  stage?: Stage
  /** What the stage was read from: also what its word links to and says. */
  facts: StageFacts
  /** The newest plan the agent sent, for the Planning link. */
  plan?: Message
  /** A planner handed over to an executor that is alive: folded into its executor as a helper. */
  standby: boolean
  /** The repo of the run's lead: a card names its agent's repo only when it differs. */
  leadRepo?: string
  /** When the agent reported done or failed, in the host's clock (ms); 0 with no report. */
  reportAt: number
}

/** A tile whose agent reported done leaves the dock after this long; Watch all keeps listing it. */
export const DONE_LEAVES_MS = 60_000

/** Whether a done card has been done long enough to leave the dock. */
export const doneLong = (t: Pick<Tile, 'stage' | 'reportAt' | 'clockSkewMs'>, now: number): boolean => t.stage === 'done' && t.reportAt > 0 && now + t.clockSkewMs - t.reportAt > DONE_LEAVES_MS

const alive = (a: Agent) => a.state !== AgentState.EXITED && a.state !== AgentState.RETIRED
const at = (a: Agent) => Number(a.lastActivity?.seconds ?? 0n) * 1000 + Math.floor((a.lastActivity?.nanos ?? 0) / 1e6)
const msgAt = (m: Message) => Number(m.createdAt?.seconds ?? 0n) * 1000 + Math.floor((m.createdAt?.nanos ?? 0) / 1e6)
const born = (a: Agent) => Number(a.createdAt?.seconds ?? 0n) * 1000 + Math.floor((a.createdAt?.nanos ?? 0) / 1e6)

/**
 * A tile per live agent of the open runs on every host, the most urgent first (Needs you, then Review and Checks, then Building
 * and Planning), the newest agent first within one stage. What needs the user glows, and a new tile is marked. A tile the user
 * dismissed stays away until the agent's state changes.
 */
export function dockTiles(hosts: HostView[], ws: Pick<WorkspaceState, 'newTiles' | 'dismissed'>, now: number): Tile[] {
  const tiles: Tile[] = []
  for (const h of hosts) {
    const lastSent = new Map<string, Message>()
    for (const m of Object.values(h.messages)) {
      const from = m.from?.id
      const had = from ? lastSent.get(from) : undefined
      if (from && (!had || compareMessages(had, m) < 0)) lastSent.set(from, m)
    }
    // Each agent's report for its current task (done or failed, until a task or an answer comes after it) and its newest plan.
    const reports = new Map<string, Message>()
    const plans = new Map<string, Message>()
    for (const m of [...Object.values(h.messages)].sort(compareMessages)) {
      if (m.toId && (m.type === MessageType.TASK || m.type === MessageType.ANSWER)) reports.delete(m.toId)
      const from = m.from?.id
      if (!from) continue
      if (m.type === MessageType.DONE || m.type === MessageType.FAILED) reports.set(from, m)
      else if (m.type === MessageType.PLAN) plans.set(from, m)
    }
    const leadRepo = new Map<string, string>()
    for (const a of Object.values(h.agents)) if (isLead(a) && !leadRepo.has(a.runId)) leadRepo.set(a.runId, a.repo)
    const waiting = new Set((h.waitingAll ?? []).map((w) => w.agentId))
    // What waits on the user, per agent: a plan, a question or a tool prompt (a pull request to merge, or a run to lead, is no stage).
    const asks = new Map<string, WaitingRow>()
    for (const w of h.waitingAll ?? []) if (w.forUser && w.kind !== WaitingKind.PR && w.kind !== WaitingKind.HAND_OVER && !asks.has(w.agentId)) asks.set(w.agentId, w)
    for (const a of Object.values(h.agents)) {
      const run = h.runs[a.runId]
      if (!alive(a) || (run && run.status === RunStatus.CLOSED)) continue
      const key = tabKey({ hostId: h.hostId, agentId: a.id })
      if (key in ws.dismissed && ws.dismissed[key] === a.state) continue
      const marked = ws.newTiles[key]
      const report = reports.get(a.id)
      const facts: StageFacts = { ask: asks.get(a.id), wait: h.agentWaits?.[a.id], report, helpers: helpersOf(a, Object.values(h.agents)), pr: hasOpenPr(h.pullRequests?.[a.id]) }
      tiles.push({
        key,
        hostId: h.hostId,
        hostName: h.hostName,
        clockSkewMs: h.clockSkewMs,
        agent: a,
        run,
        isNew: marked !== undefined && now - marked < NEW_FOR_MS,
        activity: a.state === AgentState.WORKING ? a.stateDetail : '',
        lastSent: lastSent.get(a.id),
        waiting: waiting.has(a.id),
        wait: h.agentWaits?.[a.id],
        stage: stageOf(a, facts),
        facts,
        plan: plans.get(a.id),
        standby: isStandbyPlanner(a, h.agents),
        leadRepo: leadRepo.get(a.runId),
        reportAt: report ? msgAt(report) : 0,
      })
    }
  }
  // Most urgent first (what needs the user, then what is on its way to them, then what works); the newest agent first within one.
  return tiles.sort((x, y) => STAGE_RANK[x.stage ?? 'none'] - STAGE_RANK[y.stage ?? 'none'] || born(y.agent) - born(x.agent) || x.agent.name.localeCompare(y.agent.name))
}

/**
 * Whether two tiles show the same: the store keeps the record of an unchanged agent, so the same agent, run, wait and
 * last message mean the same tile. A grid or dock memoized on this redraws only the tile that changed.
 */
export function sameTile(a: Tile, b: Tile): boolean {
  return (
    a.key === b.key &&
    a.hostId === b.hostId &&
    a.hostName === b.hostName &&
    a.clockSkewMs === b.clockSkewMs &&
    a.agent === b.agent &&
    a.run === b.run &&
    a.isNew === b.isNew &&
    a.activity === b.activity &&
    a.lastSent === b.lastSent &&
    a.waiting === b.waiting &&
    a.wait === b.wait &&
    a.stage === b.stage &&
    a.plan === b.plan &&
    a.standby === b.standby &&
    a.leadRepo === b.leadRepo &&
    a.facts.ask === b.facts.ask &&
    a.facts.report === b.facts.report &&
    a.facts.helpers.length === b.facts.helpers.length &&
    a.facts.helpers.every((h, i) => h === b.facts.helpers[i])
  )
}

/** A dock tile with the background agents (reviewers, askers) that work for its agent: they keep it live while they work. */
export interface TreeTile {
  tile: Tile
  helpers: Agent[]
}

/**
 * The dock follows the open agent's tree: the live agents of its run (the lead and its workers, a background agent or a standby
 * planner folded into the agent it works for, to keep that agent live while it works). With no agent open it shows the live
 * leads of every host. Watch all is for everything. A background agent has no tile of its own: `backgroundTiles` lists a run's.
 */
export function treeTiles(tiles: Tile[], focus?: { hostId: string; runId: string }): TreeTile[] {
  const mine = focus ? tiles.filter((t) => t.hostId === focus.hostId && t.agent.runId === focus.runId) : tiles.filter((t) => isLead(t.agent))
  const out = new Map<string, TreeTile>()
  const folded = (t: Tile) => isBackground(t.agent) || t.standby
  for (const t of mine) if (!folded(t)) out.set(t.agent.id, { tile: t, helpers: [] })
  for (const t of mine) {
    if (!folded(t)) continue
    const parent = t.standby ? t.agent.executorId : t.agent.parentId
    if (out.has(parent)) out.get(parent)!.helpers.push(t.agent)
  }
  return [...out.values()]
}

/** The tiles of one run's background agents (askers, reviewers, any role but lead and worker, and standby planners), in the dock's order. */
export function backgroundTiles(tiles: Tile[], focus: { hostId: string; runId: string }): Tile[] {
  return tiles.filter((t) => t.hostId === focus.hostId && t.agent.runId === focus.runId && (isBackground(t.agent) || t.standby))
}

/** "sent a plan", for the last thing an agent said. */
export function sentLabel(m: Message): string {
  switch (m.type) {
    case MessageType.PLAN:
      return 'sent a plan'
    case MessageType.QUESTION:
      return 'asked a question'
    case MessageType.NOTIFY:
      return 'sent a notification'
    case MessageType.DONE:
      return 'reported done'
    case MessageType.FAILED:
      return 'reported a failure'
    case MessageType.TASK:
      return 'sent a task'
    case MessageType.ANSWER:
      return 'sent an answer'
    default:
      return 'sent a message'
  }
}

/** How long ago, short: "now", "12 s", "4 min", "3 h", "2 d". */
export function ago(ms: number, now: number): string {
  if (ms <= 0) return ''
  const s = Math.max(0, Math.round((now - ms) / 1000))
  if (s < 5) return 'now'
  if (s < 60) return `${s} s`
  if (s < 3600) return `${Math.floor(s / 60)} min`
  if (s < 86_400) return `${Math.floor(s / 3600)} h`
  return `${Math.floor(s / 86_400)} d`
}

/** An agent's last activity as epoch milliseconds in the host's clock (0 when it has none). */
export const activityMs = at
