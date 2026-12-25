import type { JsonObject, JsonValue } from '@bufbuild/protobuf'
import { create } from 'zustand'
import { listSettings, setSetting } from '@/actions'
import type { HostRuntime } from '@/model'
import { refusal } from '@/models'
import { jsonOf } from '@/prefs'
import { groupsOf } from '@/sidebar'
import type { AppModel } from '@/model'
import { GROUPS, LOOKS, looksOf, type Looks, type Project } from './lists'
import { go, projectRoute } from './router'

/**
 * Super projects: which repos stand together (`projects.groups`). The host keeps the setting whole, so every change starts
 * from what it holds at that moment, not from what this page last heard.
 */
type Groups = Record<string, string[]>

const read = async (host: HostRuntime): Promise<Groups> => {
  const { settings } = await listSettings(host.client, GROUPS)
  return groupsOf(jsonOf(settings.find((s) => s.key === GROUPS)))
}
const write = (host: HostRuntime, groups: Groups) => setSetting(host.client, GROUPS, groups as JsonObject)

/** The words the names start with in common ("shop-api", "shop-web": "shop"), else the first name. */
function suggested(names: string[], taken: Record<string, unknown>): string {
  const words = names.map((n) => n.split(/[-_. ]+/))
  let n = 0
  while (words.every((w) => w[n] !== undefined && w[n]!.toLowerCase() === words[0]![n]!.toLowerCase())) n++
  const base = (n > 0 ? words[0]!.slice(0, n).join('-') : names[0]!).replace(/[^\p{L}\p{N}._-]+/gu, '-').replace(/^[.-]+/, '') || 'group'
  let name = base
  for (let i = 2; taken[name]; i++) name = `${base}-${i}`
  return name
}

/** Each repo out of the super project it was in: one that is left with a single repo is no longer one. */
function without(groups: Groups, repos: string[]): Groups {
  return Object.fromEntries(Object.entries(groups).map(([name, held]) => [name, held.filter((r) => !repos.includes(r))] as const).filter(([, held]) => held.length > 1))
}

/** Puts repos together under a name made of theirs, which the user can then change. */
export async function makeGroup(host: HostRuntime, projects: { repo: string; name: string }[]): Promise<string> {
  const repos = projects.map((p) => p.repo)
  const groups = without(await read(host), repos)
  // A name that was split up once may still have a look and a folder of leads.
  const looks = Object.keys(looksOf(host.store.getState())).filter((k) => k.startsWith('group:')).map((k) => [k.slice(6), true])
  const name = suggested(projects.map((p) => p.name), { ...groups, ...Object.fromEntries(looks) })
  await write(host, { ...groups, [name]: repos })
  return name
}

export async function addToGroup(host: HostRuntime, name: string, repos: string[]): Promise<void> {
  const groups = await read(host)
  const held = groups[name] ?? []
  await write(host, { ...without({ ...groups, [name]: [] }, repos), [name]: [...held, ...repos.filter((r) => !held.includes(r))] })
}

export const takeOut = async (host: HostRuntime, repo: string) => write(host, without(await read(host), [repo]))

export async function splitUp(host: HostRuntime, name: string): Promise<void> {
  const { [name]: _gone, ...rest } = await read(host)
  await write(host, rest)
}

/** Writes a project's name or colour; empty takes it back. The key in `projects.groups` never changes: it names the folder of the group's own leads. */
export async function setLook(host: HostRuntime, p: Project, look: { name?: string; colour?: string }): Promise<void> {
  const key = p.group ? `group:${p.group}` : p.repo
  const looks: Looks = looksOf(host.store.getState())
  const next = Object.fromEntries(Object.entries({ ...looks[key], ...look }).filter(([, v]) => v))
  const { [key]: _old, ...rest } = looks
  await setSetting(host.client, LOOKS, (Object.keys(next).length > 0 ? { ...rest, [key]: next } : rest) as JsonValue)
}

/** What the rail is asked to do from a menu, a key or a drop. */
export const shelf = create<{
  /** The super project whose name is being typed. */
  naming?: string
  /** The projects a new super project is picked for, or the one more are added to. */
  picking?: { hostId: string; project: Project }
}>(() => ({}))

const FOLDED = 'agent-mesh.rail.folded'
const kept = (): Record<string, boolean> => {
  try {
    const v: unknown = JSON.parse(localStorage.getItem(FOLDED) ?? '{}')
    return v && typeof v === 'object' ? (v as Record<string, boolean>) : {}
  } catch {
    return {}
  }
}
const folds = create<Record<string, boolean>>(kept)

/** More repos than this start folded, and stand in two columns when open. */
export const MANY = 4
export const useFolded = (p: Project): boolean => folds((s) => s[p.key] ?? p.parts.length > MANY)
/** Called after a super project is folded or opened. */
export const onFold = (f: () => void) => folds.subscribe(f)
export function fold(p: Project, on: boolean): void {
  folds.setState({ [p.key]: on })
  try {
    localStorage.setItem(FOLDED, JSON.stringify(folds.getState()))
  } catch {
    // No storage: it holds until the page is left.
  }
}

/** Runs a change of the shelf; what the host refuses is told. */
export const tell = (app: AppModel, change: Promise<unknown>) => change.catch((e: unknown) => app.notify(refusal(e), 'error'))

/** Groups, opens the new super project, and lets its name be typed over. */
export async function groupAndName(host: HostRuntime, projects: { repo: string; name: string }[]): Promise<void> {
  const name = await makeGroup(host, projects)
  const key = `${host.info.id}:group:${name}`
  shelf.setState({ naming: key })
  go(projectRoute({ key, hostId: host.info.id }))
}
