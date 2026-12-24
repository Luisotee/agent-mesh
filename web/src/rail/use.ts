import { useCallback, useEffect, useMemo, useRef, useSyncExternalStore } from 'react'
import { useAppState } from '@/context'
import type { HostRuntime } from '@/model'
import type { HostState } from '@/store'
import { listsOf, type Lead, type Lists, type Project } from './lists'
import { projectRoute, type Route } from './router'

export interface HostLists {
  host: HostRuntime
  lists: Lists
  /** Its connection is up. */
  up: boolean
  /** Its first answer hasn't come. */
  loading: boolean
  /** Its runs that are over haven't been read yet: an unknown address may be one of theirs. */
  reading: boolean
  /** Closed runs whose agents are not read yet (`closed.ts`), and whether reading them failed. */
  older: number
  olderFailed: boolean
}

const same = (a: HostLists, b: HostLists) => a.host === b.host && a.lists === b.lists && a.up === b.up && a.loading === b.loading && a.reading === b.reading && a.older === b.older && a.olderFailed === b.olderFailed

/** Every host's lists, drawn again only when one of them changed. */
export function useLists(): HostLists[] {
  const hosts = useAppState((s) => s.hosts)
  const pins = useAppState((s) => s.pins)
  const last = useRef<HostLists[]>([])
  return useSyncExternalStore(
    useCallback((f) => {
      const offs = hosts.map((h) => h.store.subscribe(f))
      // A timed wait ends on a quiet host too: the lists are asked for again, and are new only if one did.
      const tick = setInterval(f, 15_000)
      return () => {
        offs.forEach((off) => off())
        clearInterval(tick)
      }
    }, [hosts]),
    () => {
      const next = hosts.map((host): HostLists => {
        const s = host.store.getState()
        return { host, lists: listsOf(host.info.id, s, pins[host.info.id]), up: s.conn.kind === 'ready', loading: !s.synced && (s.conn.kind === 'connecting' || s.conn.kind === 'ready'), reading: s.synced && !s.closedRead, older: s.olderRuns ?? 0, olderFailed: !!s.olderFailed }
      })
      if (next.length !== last.current.length || next.some((n, i) => !same(n, last.current[i]!))) last.current = next
      return last.current
    },
  )
}

/** An address that may be of an older closed run: those are read when `missing`, and this is true while they are. */
export function useOlderRuns(at: HostLists | undefined, missing: boolean): boolean {
  // Not before the first read has landed: until then every address is missing.
  const ask = missing && !!at && !at.loading && !at.reading
  useEffect(() => {
    if (ask) at?.host.readOlderRuns()
  }, [ask, at?.host])
  return missing && !!at && !at.olderFailed && (at.reading || at.older > 0)
}

const pick = <T,>(read: (s: HostState) => T, host: HostRuntime | undefined) => (host ? read(host.store.getState()) : undefined)

/** A part of a host's state, when there is such a host. */
export function useHost<T>(host: HostRuntime | undefined, read: (s: HostState) => T): T | undefined {
  return useSyncExternalStore(
    useCallback((f: () => void) => host?.store.subscribe(f) ?? (() => {}), [host]),
    () => pick(read, host),
  )
}

export interface Place {
  at?: HostLists
  project?: Project
  lead?: Lead
}

/** The lead an agent is under, and the project that lead is in. */
export function placeOf(all: HostLists[], hostId: string, agentId: string): Place {
  const at = all.find((h) => h.host.info.id === hostId)
  const run = at?.host.store.getState().agents[agentId]?.runId
  if (!at || !run) return { at }
  if (at.lists.operator?.run.id === run) return { at, lead: at.lists.operator }
  for (const project of at.lists.projects) {
    const lead = [...project.leads, ...project.earlier].find((l) => l.run.id === run)
    if (lead) return { at, project, lead }
  }
  return { at }
}

/** What the page's address names among what the hosts have. */
export function usePlace(all: HostLists[], route: Route): Place {
  return useMemo(() => {
    if (route.at === 'agent') return placeOf(all, route.host, route.agent)
    if (route.at === 'project' || (route.at === 'new' && route.host)) {
      const at = all.find((h) => h.host.info.id === route.host)
      const lead = route.at === 'new' && route.run ? at?.lists.projects.flatMap((p) => p.leads).find((l) => l.run.id === route.run) : undefined
      const project = at?.lists.projects.find((p) => (lead ? p.leads.includes(lead) : projectRoute(p).project === route.project))
      return { at, project, lead }
    }
    return {}
  }, [all, route])
}
