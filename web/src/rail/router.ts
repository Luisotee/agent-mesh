import { useSyncExternalStore } from 'react'

/**
 * Every lead, agent, diff and terminal has an address, in the page's hash: neither the daemon nor the hosted site needs to
 * know of them, and none starts as a sign-in link (`#pair=`) does. `/?agent=` (a notification's) is the model's.
 */
export type AgentView = 'overview' | 'agents' | 'changes' | 'terminal'
const VIEWS: readonly string[] = ['overview', 'agents', 'changes', 'terminal']
export type Route =
  | { at: 'home' }
  | { at: 'all' }
  | { at: 'project'; host: string; /** A `Project.key` without its host. */ project: string }
  | { at: 'agent'; host: string; agent: string; view?: AgentView; /** The changed file whose diff shows. */ file?: string }
  | { at: 'new'; host?: string; project?: string; /** A run to add an agent to. */ run?: string }
  | { at: 'new-project' }
  | { at: 'page'; page: string; sub?: string }

const enc = encodeURIComponent

export function href(r: Route): string {
  switch (r.at) {
    case 'home': return '#/'
    case 'all': return '#/all'
    case 'project': return `#/${enc(r.host)}/p/${enc(r.project)}`
    case 'agent': return `#/${enc(r.host)}/a/${enc(r.agent)}${r.view ? `/${r.view}${r.file ? `/${enc(r.file)}` : ''}` : ''}`
    case 'new': return r.host ? `#/${enc(r.host)}/${r.run ? `add/${enc(r.run)}` : `new${r.project ? `/${enc(r.project)}` : ''}`}` : '#/new'
    case 'new-project': return '#/new-project'
    case 'page': return `#/settings/${enc(r.page)}${r.sub ? `/${enc(r.sub)}` : ''}`
  }
}

/** A project's address by its key (`host:repo` or `host:group:name`). */
export const projectRoute = (p: { key: string; hostId: string }): Extract<Route, { at: 'project' }> => ({ at: 'project', host: p.hostId, project: p.key.slice(p.hostId.length + 1) })
/** "New lead", of a project when one is given. Built here: a project's address spread over `at: 'new'` wins over it. */
export const newRoute = (p?: { key: string; hostId: string }): Route => (p ? { ...projectRoute(p), at: 'new' } : { at: 'new' })

export function parse(hash: string): Route {
  let part: string[]
  try {
    part = hash.replace(/^#\/?/, '').split('/').map(decodeURIComponent)
  } catch {
    return { at: 'home' }
  }
  const [a, b, c, d, e] = part
  if (!hash.startsWith('#/') || !a) return { at: 'home' }
  if (a === 'all') return { at: 'all' }
  if (a === 'new') return { at: 'new' }
  if (a === 'new-project') return { at: 'new-project' }
  if (a === 'settings') return { at: 'page', page: b || 'settings', sub: c }
  if (b === 'p' && c !== undefined) return { at: 'project', host: a, project: c }
  if (b === 'a' && c) return { at: 'agent', host: a, agent: c, view: d && VIEWS.includes(d) ? (d as AgentView) : undefined, file: d === 'changes' && e ? e : undefined }
  if (b === 'new') return { at: 'new', host: a, project: c }
  if (b === 'add' && c) return { at: 'new', host: a, run: c }
  return { at: 'home' }
}

/** The page was opened by a click on a notification (`/?agent=`, which `web/api.ts` takes out of the address). */
export const startedByClick = typeof location !== 'undefined' && new URLSearchParams(location.search).has('agent')

let current = typeof location === 'undefined' ? '' : location.hash
let route = parse(current)
/** The address this one was reached from, inside the page. */
let before: string | undefined
const listeners = new Set<() => void>()

function moved() {
  if (location.hash === current) return
  before = current
  current = location.hash
  // A sign-in link is taken by the sign-in form, wherever the page is.
  if (current.startsWith('#pair=')) return
  route = parse(current)
  listeners.forEach((f) => f())
}
if (typeof window !== 'undefined') {
  window.addEventListener('hashchange', moved)
  window.addEventListener('popstate', moved)
}

export const routeNow = (): Route => route
export const useRoute = (): Route => useSyncExternalStore((f) => (listeners.add(f), () => void listeners.delete(f)), () => route)

export function go(r: Route, replace = false): void {
  const to = href(r)
  if (to === location.hash) return
  history[replace ? 'replaceState' : 'pushState'](null, '', to)
  const was = before
  moved()
  if (replace) before = was
}

/** Up one step: back in the browser's history when that is where the user came from, so that Back never repeats a page. */
export function up(r: Route): void {
  if (before === href(r)) {
    before = undefined
    history.back()
  } else go(r)
}

/** Whether Back in the browser goes to this address. */
export const cameFrom = (to: string): boolean => before === to || (before === '' && to === '#/')

/** Leaves a page for where it was opened from; for the start, when the page was opened by its address. */
export const leave = (): void => (before === undefined ? go({ at: 'home' }) : history.back())
