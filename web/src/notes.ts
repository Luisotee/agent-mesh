/**
 * What changed in each release: the notes built into the page (`shared/notes/notes.json`, scripts/notes.py), and this
 * browser's last version, which says what is new here and whether the title bar's "What's new" button shows.
 * The desktop app's `notes.rs` reads the same file and keeps the same cycle.
 */
import { useSyncExternalStore } from 'react'

export interface Section {
  title: string
  items: string[]
}

export interface Release {
  /** Without the `v`. */
  version: string
  /** Its page on GitHub. */
  url: string
  /** A sentence or two on what this version is about. */
  headline: string
  sections: Section[]
}

const files = import.meta.glob<{ releases: Release[] }>('../../shared/notes/notes.json', { eager: true, import: 'default' })
/** Every release the page carries notes for, newest first. */
export const RELEASES: Release[] = Object.values(files)[0]?.releases ?? []

/** This browser's last version and its look at what changed since. */
export interface Cycle {
  /** The page's version when this cycle started: what was installed last time. */
  version: string
  /** The version used before it; null on an install that had no memory of it. */
  last: string | null
  /** When the "What's new" button first showed (ms since 1970). */
  first: number
  /** The page was opened: the button goes. */
  seen: boolean
}

/** The page's version and commit, stamped by the build (`vite.config.ts`). */
declare const __BUILD__: string

const KEY = 'agent-mesh.notes.v1'
/** How long the "What's new" button waits for a look before it goes. */
const WAIT = 3 * 24 * 60 * 60 * 1000

/** The release this page is (`__BUILD__` starts with it, `vite.config.ts`), without its commit. */
function runningVersion(): string {
  return typeof __BUILD__ === 'string' ? (__BUILD__.split(' ')[0] ?? '') : ''
}

/** Compares two versions as `release.rs` does: numbers, then a `-` pre-release below the release itself. */
function compare(a: string, b: string): number {
  const parse = (raw: string) => {
    const text = raw.replace(/^v/, '').split('+')[0] ?? ''
    const dash = text.indexOf('-')
    const core = dash < 0 ? text : text.slice(0, dash)
    const pre = dash < 0 ? undefined : text.slice(dash + 1)
    const nums = core.split('.').map((n) => (/^\d+$/.test(n) ? Number(n) : 0))
    return { nums, pre, parts: pre === undefined ? [] : pre.split('.') }
  }
  const [x, y] = [parse(a), parse(b)]
  for (let i = 0; i < 3; i++) {
    const d = (x.nums[i] ?? 0) - (y.nums[i] ?? 0)
    if (d !== 0) return d
  }
  if (x.pre === y.pre) return 0
  if (x.pre === undefined) return 1
  if (y.pre === undefined) return -1
  const count = Math.max(x.parts.length, y.parts.length)
  for (let i = 0; i < count; i++) {
    const [p, q] = [x.parts[i], y.parts[i]]
    if (p === undefined) return -1
    if (q === undefined) return 1
    const [pn, qn] = [/^\d+$/.test(p), /^\d+$/.test(q)]
    if (pn && qn) {
      const d = Number(p) - Number(q)
      if (d !== 0) return d
    } else if (pn) return -1
    else if (qn) return 1
    else if (p !== q) return p < q ? -1 : 1
  }
  return 0
}

export const isNewer = (a: string, b: string): boolean => compare(a, b) > 0

/** Whether this browser had used the page before: any of the page's own kept data, other than the notes cycle. */
function usedBefore(): boolean {
  try {
    for (let i = 0; i < localStorage.length; i++) {
      const key = localStorage.key(i)
      if (key && key.startsWith('agent-mesh.') && key !== KEY) return true
    }
  } catch {
    return true // storage is blocked: treat it as used, as an existing install
  }
  return false
}

function valid(v: unknown): v is Cycle {
  if (!v || typeof v !== 'object') return false
  const c = v as Partial<Cycle>
  return typeof c.version === 'string' && (c.last === null || typeof c.last === 'string') && typeof c.first === 'number' && typeof c.seen === 'boolean'
}

let cycle: Cycle | null = null
let loaded = false
const listeners = new Set<() => void>()

function save(): void {
  try {
    if (cycle) localStorage.setItem(KEY, JSON.stringify(cycle))
  } catch {
    // Storage is blocked: the cycle lives for this visit only.
  }
}

function ensure(): void {
  if (loaded) return
  loaded = true
  const running = runningVersion()
  if (!running) return
  let stored: unknown = null
  try {
    stored = JSON.parse(localStorage.getItem(KEY) ?? 'null') as unknown
  } catch {
    // Not JSON: starts over.
  }
  const now = Date.now()
  if (valid(stored) && stored.version === running) cycle = stored
  else if (valid(stored)) cycle = { version: running, last: stored.version, first: now, seen: false }
  else if (!usedBefore()) cycle = { version: running, last: running, first: now, seen: true }
  else cycle = { version: running, last: null, first: now, seen: false }
  save()
}

const emit = () => listeners.forEach((f) => f())

/** This browser's cycle, or null when the build carries no version. */
export function notesCycle(): Cycle | null {
  ensure()
  return cycle
}

/** The release this page runs, when its notes are carried. */
export const currentRelease = (c: Cycle): Release | undefined => RELEASES.find((r) => !isNewer(r.version, c.version))

/** Whether anything changed since the version last used here. */
export function hasNews(c: Cycle): boolean {
  const current = currentRelease(c)
  if (!current) return false
  return c.last === null || isNewer(current.version, c.last)
}

/** Whether `version` changed since the version last used here; without that memory, only the current one did. */
export function isNew(c: Cycle, version: string): boolean {
  const current = currentRelease(c)
  if (!current || isNewer(version, current.version)) return false
  return c.last === null ? version === current.version : isNewer(version, c.last)
}

/** The releases to show: newest first, none newer than this page. */
export const shownReleases = (c: Cycle): Release[] => RELEASES.filter((r) => !isNewer(r.version, c.version))

/** Whether the title bar's "What's new" button shows: there is news, it was not opened, and it is under three days. */
export function showNewsButton(c: Cycle | null, now = Date.now()): boolean {
  return !!c && hasNews(c) && !c.seen && now - c.first < WAIT
}

/** The page was opened here: the button goes. */
export function seeNotes(): void {
  ensure()
  if (!cycle || cycle.seen) return
  cycle = { ...cycle, seen: true }
  save()
  emit()
}

/** This browser's cycle (`null` before the page's version is known), drawn again when it changes. */
export function useNotes(): Cycle | null {
  ensure()
  return useSyncExternalStore(
    (f) => {
      listeners.add(f)
      return () => void listeners.delete(f)
    },
    () => cycle,
  )
}
