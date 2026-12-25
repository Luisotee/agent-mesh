import { isLead } from '@/derive'
import { tr } from '@/lang'
import type { Agent } from '@/gen/agentmesh/v1/types_pb'
import type { HostState } from '@/store'
import { shortName } from './lists'
import type { HostLists } from './use'
import { leadLine, noteLine, doing } from './words'

/** What the bell shows, of every computer together: what waits for the user, and what is new (`app/crates/client/src/bell.rs`). */
export interface Line {
  key: string
  host: string
  /** Empty when there is nowhere to go. */
  agent: string
  at: number
  seq: bigint
  kind: string
  title: string
  body: string
  /** How many notices in a row of this agent the line stands for. */
  count: number
}
export interface Bell { waiting: Line[]; fresh: Line[] }

/** The most lines of what was told: the host keeps the rest. */
const TOLD = 100
const WAITS = new Set(['question', 'plan', 'permission', 'needs', 'input'])

export const titled = (s: HostState, a: Agent): string => (!a.title && isLead(a) && s.runs[a.runId]?.title) || shortName(a)
const firstLine = (t: string) => t.split('\n').map((l) => l.trim()).find(Boolean) ?? ''

/** `read`: by computer, the newest notice the user had read when they looked. A computer not in it has nothing new. */
export function bellOf(all: HostLists[], read: Record<string, bigint | undefined>): Bell {
  const waiting: Line[] = []
  const told: Line[] = []
  for (const { host, lists } of all) {
    const s = host.store.getState()
    const id = host.info.id
    for (const agent of lists.asking) {
      const a = s.agents[agent]
      if (!a) continue
      const at = a.lastActivity ? Number(a.lastActivity.seconds) * 1000 : 0
      const lead = lists.projects.flatMap((p) => p.leads).find((l) => l.agent?.id === agent)
      const body = (lead ? leadLine(s, lists, lead) : a.state && a.stateDetail ? noteLine(a.stateDetail) : '') || tr(doing(s, lists, a))
      waiting.push({ key: `w/${id}/${agent}`, host: id, agent, at, seq: 0n, kind: 'needs', title: titled(s, a), body, count: 1 })
    }
    const since = read[id]
    if (since === undefined) continue
    for (const i of s.activity.slice(-TOLD)) {
      const n = i.notice
      // What waits says it already, at the top.
      if (lists.asking.has(n.agentId) && WAITS.has(n.kind)) continue
      const a = s.agents[n.agentId]
      const ofRun = a ? (s.runs[a.runId]?.readSeq ?? 0n) : 0n
      if (i.seq <= since || i.seq <= ofRun) continue
      told.push({ key: `${id}/${i.seq}`, host: id, agent: a?.id ?? '', at: i.at - s.clockSkewMs, seq: i.seq, kind: n.kind, title: a ? tr(n.title).replace(a.name, titled(s, a)) : tr(n.title), body: firstLine(tr(n.body)), count: 1 })
    }
  }
  waiting.sort((a, b) => b.at - a.at || a.title.localeCompare(b.title))
  told.sort((a, b) => b.at - a.at || Number(b.seq - a.seq))
  const fresh: Line[] = []
  for (const line of told.slice(0, TOLD)) {
    const had = fresh.at(-1)
    if (had && line.agent && had.agent === line.agent && had.host === line.host) had.count++
    else fresh.push(line)
  }
  return { waiting, fresh }
}

/** The newest notice of a computer: what looking at the bell has read. */
export const newest = (s: HostState): bigint => s.activity.at(-1)?.seq ?? 0n
export const readMarks = (all: HostLists[]) => Object.fromEntries(all.map(({ host }) => [host.info.id, host.store.getState().activityRead]))
