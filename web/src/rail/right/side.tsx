import type { Agent } from '@/gen/agentmesh/v1/types_pb'
import { cn } from '@/lib/utils'
import type { Lead } from '../lists'
import { go, type Route } from '../router'
import type { HostLists } from '../use'
import { Agents } from './agents'
import { Changes } from './changes'
import { Overview } from './overview'
import { PANELS, right, showRight, type Panel } from './state'
import { SideTerminal } from './terminal'
import { t, tr } from '@/lang'

type AgentRoute = Extract<Route, { at: 'agent' }>
/** The open panel: what the address says (a link to changes), else what was open last. */
export const usePanel = (route: Route): Panel | undefined => {
  const kept = right((s) => s.panel)
  return route.at === 'agent' && route.view && route.view !== 'terminal' ? route.view : kept
}

/** Opens a panel; the open one closes. The address follows it only where it named one. */
export function togglePanel(panel: Panel, now: Panel | undefined, route: Route): void {
  showRight(panel === now ? undefined : panel)
  if (route.at === 'agent' && route.view && route.view !== 'terminal') go({ ...route, view: undefined, file: undefined }, true)
}

/** The strip of icons at the page's right edge. */
export function Strip({ route, narrow }: { route: Route; /** Less room: the icons alone. */ narrow: boolean }) {
  const now = usePanel(route)
  return (
    <nav aria-label={t('Beside the chat')} className={cn('flex shrink-0 flex-col items-center gap-1.5 pt-3', narrow ? 'w-[60px]' : 'w-[88px]')}>
      {PANELS.map((p) => {
        const on = p.id === now
        return (
          <button key={p.id} type="button" aria-pressed={on} title={narrow ? tr(p.name) : undefined} aria-label={tr(p.name)} onClick={() => togglePanel(p.id, now, route)} className={cn('flex cursor-pointer flex-col items-center justify-center gap-1.5 rounded-2xl text-xs font-semibold transition-colors', narrow ? 'size-12' : 'h-16 w-[74px]', on ? 'bg-tint text-tone' : 'text-muted-foreground hover:bg-soft hover:text-foreground')}>
            <p.icon aria-hidden className="size-[21px]" />{!narrow && tr(p.name)}
          </button>
        )
      })}
    </nav>
  )
}

export function PanelBody({ panel, at, lead, open, route }: { panel: Panel; at: HostLists; lead?: Lead; open: Agent; route: AgentRoute }) {
  switch (panel) {
    case 'overview': return lead ? <Overview at={at} lead={lead} /> : null
    case 'agents': return lead ? <Agents at={at} lead={lead} /> : null
    case 'changes': return <Changes at={at} lead={lead} open={open} route={route} />
    case 'terminal': return <SideTerminal at={at} lead={lead} open={open} middle={route.view === 'terminal'} />
  }
}
