import { useEffect, useRef } from 'react'
import { isRecorder, parseChord, TERMINAL_SEARCH } from '@/keys'
import { appKeys, type KeyedCommand } from '@/prefs'
import { commandFor } from '@/shortcuts'
import { finding } from './chat/find'
import { right, showRight } from './right/state'
import { go, projectRoute, routeNow, type Route } from './router'
import { operatorRoute, palette } from './shell/palette'
import { useRail } from './shell/rail'
import { ranked } from './shell/tree'
import { placeOf, type HostLists } from './use'

const inTerminal = (t: EventTarget | null) => t instanceof Element && !!t.closest('.xterm')

/** The shortcuts, with the keys the first computer's settings give them (`app.keys.*`); from inside a terminal only the one that leaves it. */
export function useKeys(all: HostLists[], next: { host: string; agent: string } | undefined): void {
  const { tiles } = useRail(all)
  const now = useRef({ all, next, tiles })
  now.current = { all, next, tiles }
  useEffect(() => {
    const step = (by: number) => {
      const r = routeNow()
      if (r.at !== 'agent') return
      const { at, project, lead } = placeOf(now.current.all, r.host, r.agent)
      if (!at || !project || !lead) return
      const leads = ranked(at, project).filter((l) => l.agent)
      const to = leads[leads.indexOf(lead) + by]
      if (to) go({ at: 'agent', host: r.host, agent: to.agent!.id })
    }
    const toTile = (n: number) => {
      const t = now.current.tiles[n]
      if (t) go(projectRoute(t.project))
    }
    const run: Partial<Record<KeyedCommand, () => void>> = {
      search: () => palette.setState((s) => ({ open: s.open ? undefined : 'search' })),
      palette: () => palette.setState((s) => ({ open: s.open ? undefined : 'search' })),
      settings: () => go({ at: 'page', page: 'settings' }),
      chat_toggle: () => {
        const r = routeNow()
        if (r.at === 'agent') go({ ...r, view: r.view === 'terminal' ? undefined : 'terminal' }, r.view === 'terminal')
      },
      tab_new: () => {
        const r = routeNow()
        const p = r.at === 'agent' ? placeOf(now.current.all, r.host, r.agent).project : undefined
        const at = p ? projectRoute(p) : r
        go(at.at === 'project' ? { at: 'new', host: at.host, project: at.project } : { at: 'new' })
      },
      waiting_next: () => now.current.next && go({ at: 'agent', host: now.current.next.host, agent: now.current.next.agent }),
      sidebar_next: () => step(1),
      sidebar_prev: () => step(-1),
      panel: () => showRight(right.getState().panel ? undefined : 'overview'),
      find: () => {
        const el = document.activeElement
        if (inTerminal(el)) return void el!.dispatchEvent(new CustomEvent(TERMINAL_SEARCH, { bubbles: true }))
        const r = routeNow()
        if (r.at === 'agent') finding.setState({ agent: r.agent })
      },
      composer: () => [...document.querySelectorAll<HTMLTextAreaElement>('textarea[data-composer]:not(:disabled)')].find((b) => !b.closest('[hidden]'))?.focus(),
    }
    for (let n = 1; n <= 8; n++) run[`tab_${n}` as KeyedCommand] = () => toTile(n - 1)
    const onKey = (e: KeyboardEvent) => {
      if (e.isComposing || isRecorder(e.target)) return
      const id = commandFor(e, appKeys(now.current.all[0]?.host.store.getState().settings ?? {}))
      const act = id && run[id]
      // Find outside a chat is the browser's own.
      if (act && !(id === 'find' && !inTerminal(document.activeElement) && routeNow().at !== 'agent')) {
        e.preventDefault()
        e.stopPropagation()
        act()
      } else if (!id && e.key === '0' && (e.ctrlKey || e.metaKey) && !e.shiftKey && !e.altKey && !inTerminal(e.target)) {
        e.preventDefault()
        go(operatorRoute(now.current.all) as Route)
      }
    }
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  }, [])
}
/** A shortcut that a browser keeps for itself can't reach the page: the settings say so. */
export const takenByBrowser = (chord: string): boolean => {
  const c = parseChord(chord)
  return !!c && (c.ctrl || c.meta) && !c.alt && !c.shift && /^[TNW1-9]$/.test(c.key)
}
