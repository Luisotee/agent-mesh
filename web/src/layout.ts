import { oneKey } from './derive'

/** What this device keeps of the user's own: the projects taken off the rail or pinned, and unsent text. */
export const LAYOUT_KEY = 'agent-mesh.layout.v1'

const str = (v: unknown): v is string => typeof v === 'string' && v.length > 0

const listsOf = (v: unknown): Record<string, string[]> => {
  const out: Record<string, string[]> = {}
  if (v && typeof v === 'object') {
    for (const [host, list] of Object.entries(v)) {
      const paths = Array.isArray(list) ? [...new Set(list.filter(str))] : []
      if (paths.length > 0) out[host] = paths
    }
  }
  return out
}

/**
 * Hidden projects of a Windows host under the spelling it uses since 0.13.1. A project stood twice before, and hiding the
 * tile without leads (`C:\x`) must not hide the one that is left; the icons given say which had a double (`C:/x`).
 */
function withoutDoubles(hidden: Record<string, string[]>): Record<string, string[]> {
  let given: string[] = []
  try {
    given = Object.keys((JSON.parse(localStorage.getItem('agent-mesh.rail.icons') ?? 'null') ?? {}) as object)
  } catch {
    // Damaged: nothing had a double.
  }
  return Object.fromEntries(Object.entries(hidden).map(([host, list]) => {
    const doubles = new Set(given.filter((k) => k.startsWith(`${host}:`)).map((k) => k.slice(host.length + 1)).filter((k) => oneKey(k) !== k && !list.includes(k)).map(oneKey))
    return [host, [...new Set(list.filter((k) => !doubles.has(k)).map(oneKey))]]
  }))
}

/** The kept hidden and pinned projects, by host id; whatever is damaged or missing reads as none. */
export function readKept(): { hidden: Record<string, string[]>; pins: Record<string, string[]> } {
  try {
    const raw = JSON.parse(localStorage.getItem(LAYOUT_KEY) ?? 'null') as { v?: unknown; hidden?: unknown; pins?: unknown } | null
    if (raw?.v === 1) {
      const pins = Object.fromEntries(Object.entries(listsOf(raw.pins)).map(([host, list]) => [host, [...new Set(list.map(oneKey))]]))
      const kept = { hidden: withoutDoubles(listsOf(raw.hidden)), pins }
      localStorage.setItem(LAYOUT_KEY, JSON.stringify({ v: 1, ...kept })) // at once: the icons say what was double only this time
      return kept
    }
  } catch {
    // No storage, or not JSON.
  }
  return { hidden: {}, pins: {} }
}

/** What the user was writing to each agent, kept on this device across navigation and restarts; cleared on send. */
export const DRAFTS_KEY = 'agent-mesh.drafts.v1'
/** The most drafts kept: the oldest go first. */
const MAX_DRAFTS = 50

const draftKey = (hostId: string, agentId: string) => `${hostId}/${agentId}`

function readDrafts(store: Pick<Storage, 'getItem'>): Array<[string, string]> {
  try {
    const v: unknown = JSON.parse(store.getItem(DRAFTS_KEY) ?? '[]')
    return Array.isArray(v) ? v.filter((e): e is [string, string] => Array.isArray(e) && typeof e[0] === 'string' && typeof e[1] === 'string') : []
  } catch {
    return []
  }
}

/** The draft to an agent, or ''. */
export function loadDraft(hostId: string, agentId: string, store: Pick<Storage, 'getItem'> = localStorage): string {
  const k = draftKey(hostId, agentId)
  return readDrafts(store).find(([key]) => key === k)?.[1] ?? ''
}

/** Keeps (or, empty, drops) the draft to an agent, as the newest. */
export function saveDraft(hostId: string, agentId: string, text: string, store: Pick<Storage, 'getItem' | 'setItem'> = localStorage): void {
  const k = draftKey(hostId, agentId)
  const rest = readDrafts(store).filter(([key]) => key !== k)
  const next = text.trim() ? [...rest, [k, text] as [string, string]].slice(-MAX_DRAFTS) : rest
  try {
    store.setItem(DRAFTS_KEY, JSON.stringify(next))
  } catch {
    // Storage full or refused: the draft lives only as long as the view.
  }
}

const OVERVIEW_SEEN_KEY = 'agentmesh.overviewSeen'

/** The event number (and the time) a run's overview was last read on this device: what `since_seq` counts from. */
export interface OverviewSeen {
  seq: bigint
  at: number
}

/** The last look at a run's overview on this device, or undefined when it was never opened here. */
export function loadOverviewSeen(hostId: string, runId: string, store: Pick<Storage, 'getItem'> = localStorage): OverviewSeen | undefined {
  try {
    const v: unknown = JSON.parse(store.getItem(OVERVIEW_SEEN_KEY) ?? '{}')
    const row = v && typeof v === 'object' ? (v as Record<string, unknown>)[`${hostId}/${runId}`] : undefined
    if (!Array.isArray(row) || typeof row[0] !== 'string' || !/^\d+$/.test(row[0]) || typeof row[1] !== 'number') return undefined
    return { seq: BigInt(row[0]), at: row[1] }
  } catch {
    return undefined
  }
}

/** Keeps how far a run's overview was seen (this device only: it is never sent to a host but as `since_seq`). */
export function saveOverviewSeen(hostId: string, runId: string, seen: OverviewSeen, store: Pick<Storage, 'getItem' | 'setItem'> = localStorage): void {
  try {
    const v: unknown = JSON.parse(store.getItem(OVERVIEW_SEEN_KEY) ?? '{}')
    const all = v && typeof v === 'object' ? (v as Record<string, unknown>) : {}
    store.setItem(OVERVIEW_SEEN_KEY, JSON.stringify({ ...all, [`${hostId}/${runId}`]: [seen.seq.toString(), seen.at] }))
  } catch {
    // Storage full or refused: the cursor starts over next time.
  }
}
