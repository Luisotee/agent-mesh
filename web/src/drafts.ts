/** What a new lead or agent is started with: its names from the first message, and the choices last made. */
/** A run's agent name from a first message: lowercase words joined by dashes, short, valid for `--slug`. */
export function slugOf(text: string, fallback: string): string {
  const s = text.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 24).replace(/-+$/, '')
  return s || fallback
}

/** A run's title from a first message: its first line, cut short. */
export function titleOf(text: string): string {
  const line = text.split('\n').find((l) => l.trim()) ?? ''
  const t = line.trim()
  return t.length > 80 ? `${t.slice(0, 79).trimEnd()}…` : t
}

/** The CLI, model and effort last used in a project, kept on this device so the next one there starts with them. */
export interface Choice {
  kind?: string
  model?: string
  effort?: string
}
export const CHOICE_KEY = 'agent-mesh.draft-choice.v1'
/** Where a project's choice is kept: by its folder, or its super project. */
export const choiceKey = (p: { hostId: string; repo: string; group?: string }) => `${p.hostId}\n${p.group ? `group:${p.group}` : p.repo}`

export function loadChoice(project: string, store: Pick<Storage, 'getItem'> = localStorage): Choice {
  try {
    const all: unknown = JSON.parse(store.getItem(CHOICE_KEY) ?? '{}')
    const c = all && typeof all === 'object' ? ((all as Record<string, unknown>)[project] ?? (all as Record<string, unknown>)[project.replaceAll('\\', '/')]) : undefined
    return c && typeof c === 'object' ? (c as Choice) : {}
  } catch {
    return {}
  }
}

export function saveChoice(project: string, c: Choice, store: Pick<Storage, 'getItem' | 'setItem'> = localStorage): void {
  try {
    const all: unknown = JSON.parse(store.getItem(CHOICE_KEY) ?? '{}')
    const next = { ...(all && typeof all === 'object' ? (all as Record<string, Choice>) : {}), [project]: c }
    // The most recent 100 projects.
    const keys = Object.keys(next)
    for (const k of keys.slice(0, Math.max(0, keys.length - 100))) delete next[k]
    store.setItem(CHOICE_KEY, JSON.stringify(next))
  } catch {
    // Storage full or off: the next draft starts at the host's defaults.
  }
}
