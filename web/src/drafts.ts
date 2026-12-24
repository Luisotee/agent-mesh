import { projectKey } from './sidebar'

/**
 * A draft is a chat that is not started yet: "New lead" and "New agent" open one as a tab (its id is `draft:<n>`, as a
 * shell's is `shell:<id>`, so tabs, panes and Ctrl+Tab need no second kind of tab). It lives on this device only; the host
 * hears of it when its first message is sent (`model.ts` `sendDraft`), which starts the run and the agent in one go.
 */
const PREFIX = 'draft:'

/** What a draft becomes: a run's lead, the user's own plain agent, or one more worker in a run that exists. */
export type DraftRole = 'lead' | 'agent' | 'worker'

export interface Draft {
  /** The tab's agent id (`draft:<n>`). */
  id: string
  hostId: string
  role: DraftRole
  /** A plain agent's CLI; a lead's or a worker's is chosen in the composer. Empty: the host's default. */
  kind: string
  /** The project folder the agent works in; empty with a `group`, or when the host picks. */
  repo: string
  /** A super project's name: the agent works at the group. */
  group: string
  /** The run a worker joins. */
  runId: string
}

/** What the composer sends with a draft's first message. */
export interface DraftSend {
  text: string
  /** The CLI (a lead's or a worker's; a plain agent's is the draft's unless the composer changed it). */
  kind: string
  model?: string
  effort?: string
  /** The account the agent runs on (an added one); empty or unset is the CLI's own login. */
  account?: string
  /** The branch or commit the agent's worktree starts from; empty: the repo's default branch. */
  base?: string
  /** Extra CLI arguments; unset takes the project's or the host's. */
  launch?: string[]
  /** The language the user dictates to this agent in (the composer's chip): set on the agent once it exists; empty or unset follows the host's. */
  language?: string
  /** A paired host's name or id: the worker runs there, in a guest run this run leads; empty: on this host. */
  host?: string
}

export const draftTabId = (n: number) => PREFIX + n
export const isDraftTab = (agentId: string | undefined): agentId is string => !!agentId && agentId.startsWith(PREFIX)

/** The project a draft tab is filed under in the sidebar (`sidebar.ts` `projectKey`): its folder, or its super project's. */
/** A draft tab's label: what it will start. */
export const draftTitle = (d: Draft): string => (d.role === 'worker' ? 'New worker' : d.role === 'lead' ? 'New lead' : 'New agent')

export const draftProject = (d: Draft): string => projectKey(d.hostId, d.group ? `group:${d.group}` : d.repo)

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

/** The CLI, model and effort last used in a project, kept on this device so its next draft starts there. */
export interface DraftChoice {
  kind?: string
  model?: string
  effort?: string
}
export const CHOICE_KEY = 'agent-mesh.draft-choice.v1'

export function loadChoice(project: string, store: Pick<Storage, 'getItem'> = localStorage): DraftChoice {
  try {
    const all: unknown = JSON.parse(store.getItem(CHOICE_KEY) ?? '{}')
    const c = all && typeof all === 'object' ? (all as Record<string, unknown>)[project] : undefined
    return c && typeof c === 'object' ? (c as DraftChoice) : {}
  } catch {
    return {}
  }
}

export function saveChoice(project: string, c: DraftChoice, store: Pick<Storage, 'getItem' | 'setItem'> = localStorage): void {
  try {
    const all: unknown = JSON.parse(store.getItem(CHOICE_KEY) ?? '{}')
    const next = { ...(all && typeof all === 'object' ? (all as Record<string, DraftChoice>) : {}), [project]: c }
    // The most recent 100 projects.
    const keys = Object.keys(next)
    for (const k of keys.slice(0, Math.max(0, keys.length - 100))) delete next[k]
    store.setItem(CHOICE_KEY, JSON.stringify(next))
  } catch {
    // Storage full or off: the next draft starts at the host's defaults.
  }
}
