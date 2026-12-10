// Prompts sent while the host could not be reached: kept on this device and typed to the agent, in order, once the
// connection is back (the way Android's outbox does it). A prompt the host refused stays with its reason.

export const HELD_KEY = 'agent-mesh.held.v1'

export type Held = {
  id: string
  /** What goes to the agent (attachment references included). */
  body: string
  /** When the user sent it. */
  at: number
  /** Why the host did not take it: the prompt stays for Retry, Edit or Drop. */
  error?: string
}

const heldKey = (hostId: string, agentId: string) => `${hostId}/${agentId}`

function read(store: Pick<Storage, 'getItem'>): Record<string, Held[]> {
  try {
    const v: unknown = JSON.parse(store.getItem(HELD_KEY) ?? '{}')
    return v && typeof v === 'object' && !Array.isArray(v) ? (v as Record<string, Held[]>) : {}
  } catch {
    return {}
  }
}

/** The prompts held for an agent, oldest first. */
export function loadHeld(hostId: string, agentId: string, store: Pick<Storage, 'getItem'> = localStorage): Held[] {
  const list = read(store)[heldKey(hostId, agentId)]
  return Array.isArray(list) ? list.filter((h) => typeof h?.id === 'string' && typeof h.body === 'string' && h.body !== '') : []
}

/** Keeps the prompts held for an agent (none: forgets the agent). */
export function saveHeld(hostId: string, agentId: string, list: Held[], store: Pick<Storage, 'getItem' | 'setItem'> = localStorage): void {
  const all = read(store)
  if (list.length > 0) all[heldKey(hostId, agentId)] = list
  else delete all[heldKey(hostId, agentId)]
  try {
    store.setItem(HELD_KEY, JSON.stringify(all))
  } catch {
    // Storage full or refused: the prompts live only as long as the view.
  }
}
