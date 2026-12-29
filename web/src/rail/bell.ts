import { markNotices } from '@/actions'
import { isLead } from '@/derive'
import { t, tr } from '@/lang'
import type { HostRuntime } from '@/model'
import { WaitingKind } from '@/gen/agentmesh/v1/mesh_pb'
import type { Agent } from '@/gen/agentmesh/v1/types_pb'
import { dropNotices, news, type HostState } from '@/store'
import { shortName } from './lists'
import type { HostLists } from './use'
import { leadLine, noteLine, doing } from './words'

/**
 * What the bell shows, of every computer together: what waits for the user, and what they were told and have neither
 * opened nor cleared. A lead has one row, however much it and its agents said (`app/crates/client/src/bell.rs`).
 */
export interface Line {
  key: string
  host: string
  /** Empty when there is nowhere to go. */
  agent: string
  /** The run whose lead the row is; empty for one about no run. */
  run: string
  at: number
  seq: bigint
  kind: string
  title: string
  /** What was said last; empty when the notice has no text of its own. */
  body: string
  /** The notices the row stands for, which opening or clearing it reads. None for what waits. */
  seqs: bigint[]
  /** One of them tells of a failure. */
  failed: boolean
}
export interface Bell { waiting: Line[]; fresh: Line[] }

export const isFailure = (kind: string): boolean => kind === 'failed' || kind === 'error'
/** A notice of this kind asks something of the user: a question, a plan or a prompt, or a pull request that waits for their merge. */
export const asks = (asking: ReadonlySet<string>, kind: string, agent: string): boolean => kind === 'input' || kind === 'plan' || kind === 'question' || (kind === 'ready' && asking.has(agent))

export const titled = (s: HostState, a: Agent): string => (!a.title && isLead(a) && s.runs[a.runId]?.title) || shortName(a)
const firstLine = (text: string) => text.split('\n').map((l) => l.trim()).find(Boolean) ?? ''

/** How a notice is headed, on its row and on its card: under its lead's title, a worker's word after the worker's. */
export function headline(s: HostState, agent: string, kind: string, title: string, body: string): { title: string; body: string; /** What to say of one with no text. */ told: string } {
  const a = s.agents[agent]
  const said = firstLine(tr(body))
  if (!a) return { title: tr(title), body: said, told: tr(title) }
  const own = titled(s, a)
  const lead = Object.values(s.agents).find((x) => x.runId === a.runId && isLead(x))
  const under = lead ? titled(s, lead) : own
  // Under the lead's own title, its name is not said again.
  const told = kind === 'answered' && own === under ? t('Answered you') : tr(title).replace(a.name, own)
  return { title: under, body: !said || own === under ? said : `${own}: ${said}`, told }
}

/** The first words of a question the host holds for the user, of this agent. */
const held = (s: HostState, agent: string) => firstLine(s.permissions.find((p) => p.forUser && p.agentId === agent)?.questions[0]?.question ?? '')

/** `cleared`: what was just cleared here and its host is not told of yet, as `host/seq`. */
export function bellOf(all: HostLists[], cleared?: ReadonlySet<string>): Bell {
  const waiting: Line[] = []
  const fresh: Line[] = []
  for (const { host, lists } of all) {
    const s = host.store.getState()
    const id = host.info.id
    for (const agent of lists.asking) {
      const a = s.agents[agent]
      if (!a) continue
      const at = a.lastActivity ? Number(a.lastActivity.seconds) * 1000 : 0
      const lead = lists.projects.flatMap((p) => p.leads).find((l) => l.agent?.id === agent)
      // What it asks, where it asked in words; else what its row says.
      const asked = s.waiting.find((w) => w.agentId === agent && w.forUser && w.kind === WaitingKind.QUESTION)?.message?.body
      const body = firstLine(asked ?? '').replace(/^[#>\s-]+|\*\*|`/g, '') || held(s, agent) || (lead ? leadLine(s, lists, lead) : a.state && a.stateDetail ? noteLine(a.stateDetail) : '') || tr(doing(s, lists, a))
      waiting.push({ key: `w/${id}/${agent}`, host: id, agent, run: a.runId, at, seq: 0n, kind: 'needs', title: titled(s, a), body, seqs: [], failed: false })
    }
    const rows = new Map<string, Line>()
    // Newest first, so that a row says the last word of its lead.
    for (const i of [...news(s)].reverse()) {
      const n = i.notice
      // A pull request that waits for the user's merge is at the top already.
      if (cleared?.has(`${id}/${i.seq}`) || (n.kind === 'ready' && lists.asking.has(n.agentId))) continue
      const a = s.agents[n.agentId]
      const head = headline(s, n.agentId, n.kind, n.title, n.body)
      const run = a?.runId ?? ''
      const had = run ? rows.get(run) : undefined
      if (had) {
        had.seqs.push(i.seq)
        had.failed ||= isFailure(n.kind)
        continue
      }
      // A turn's end with no text of its own is filled in by the panel; any other says its title's words.
      const line: Line = { key: `${id}/${i.seq}`, host: id, agent: a?.id ?? '', run, at: i.at - s.clockSkewMs, seq: i.seq, kind: n.kind, title: head.title, body: head.body || (a && n.kind !== 'answered' ? head.told : ''), seqs: [i.seq], failed: isFailure(n.kind) }
      if (run) rows.set(run, line)
      fresh.push(line)
    }
  }
  waiting.sort((a, b) => b.at - a.at || a.title.localeCompare(b.title))
  fresh.sort((a, b) => b.at - a.at || Number(b.seq - a.seq))
  return { waiting, fresh }
}

/**
 * These notices were opened or cleared: they leave at once, and the host is told when it keeps the list. It shows at
 * once, so a write that fails is tried again: a stream that resumes would not correct what shows here.
 */
export function readNotices(host: HostRuntime, seqs: bigint[]): void {
  if (seqs.length === 0) return
  const keeps = !!host.store.getState().unread
  host.store.setState((s) => dropNotices(s, seqs))
  if (!keeps) return
  const send = (waits: number[]) => void markNotices(host.client, seqs).catch(() => {
    if (waits.length > 0) setTimeout(() => send(waits.slice(1)), waits[0]! * 1000)
  })
  send([2, 15, 120])
}
