import { compareMessages } from './order'
import { isLead } from './derive'
import { AgentRole, AgentState, MessageType, RunStatus, type Agent, type Message, type Run } from './gen/agentmesh/v1/types_pb'
import type { AgentWait, Waiting as WaitingRow } from './gen/agentmesh/v1/mesh_pb'
import { NEW_FOR_MS, tabKey, type WorkspaceState } from './workspace'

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
}

const alive = (a: Agent) => a.state !== AgentState.EXITED && a.state !== AgentState.RETIRED
const attention = (a: Agent) => a.state === AgentState.NEEDS_INPUT || a.state === AgentState.ERROR || a.state === AgentState.LIMITED
const at = (a: Agent) => Number(a.lastActivity?.seconds ?? 0n) * 1000 + Math.floor((a.lastActivity?.nanos ?? 0) / 1e6)

/**
 * A tile per live agent of the open runs on every host: those that need the user first, then new ones, then the
 * rest by latest activity. A tile the user dismissed stays away until the agent's state changes.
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
    const waiting = new Set((h.waitingAll ?? []).map((w) => w.agentId))
    for (const a of Object.values(h.agents)) {
      const run = h.runs[a.runId]
      if (!alive(a) || (run && run.status === RunStatus.CLOSED)) continue
      const key = tabKey({ hostId: h.hostId, agentId: a.id })
      if (key in ws.dismissed && ws.dismissed[key] === a.state) continue
      const marked = ws.newTiles[key]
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
      })
    }
  }
  const rank = (t: Tile) => (attention(t.agent) ? 0 : t.isNew ? 1 : 2)
  return tiles.sort((x, y) => rank(x) - rank(y) || at(y.agent) - at(x.agent) || x.agent.name.localeCompare(y.agent.name))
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
    a.wait === b.wait
  )
}

/** A dock tile with the read-only agents (reviewers, askers) that work for its agent, shown as a chip on it. */
export interface TreeTile {
  tile: Tile
  helpers: Agent[]
}

const helper = (a: Agent) => a.role === AgentRole.REVIEWER || a.role === AgentRole.ASKER

/**
 * The dock follows the open agent's tree: the live agents of its run (the lead and its workers, a reviewer or asker
 * folded into the agent it works for). With no agent open it shows the live leads of every host. Watch all is for everything.
 */
export function treeTiles(tiles: Tile[], focus?: { hostId: string; runId: string }): TreeTile[] {
  const mine = focus ? tiles.filter((t) => t.hostId === focus.hostId && t.agent.runId === focus.runId) : tiles.filter((t) => isLead(t.agent))
  const shown = new Set(mine.filter((t) => !helper(t.agent)).map((t) => t.agent.id))
  const out = new Map<string, TreeTile>()
  for (const t of mine) if (!helper(t.agent) || !shown.has(t.agent.parentId)) out.set(t.agent.id, { tile: t, helpers: [] })
  for (const t of mine) if (helper(t.agent) && shown.has(t.agent.parentId)) out.get(t.agent.parentId)!.helpers.push(t.agent)
  return [...out.values()]
}

/** "sent a plan", for the last thing an agent said. */
export function sentLabel(m: Message): string {
  switch (m.type) {
    case MessageType.PLAN:
      return 'sent a plan'
    case MessageType.QUESTION:
      return 'asked a question'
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
