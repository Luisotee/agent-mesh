import { Radio } from 'lucide-react'
import { useMemo } from 'react'
import { useApp, useAppState } from '@/context'
import { dockTiles } from '@/dock'
import { AgentState } from '@/gen/agentmesh/v1/types_pb'
import { useHostViews, useNow } from '@/hooks'
import { cn } from '@/lib/utils'

/**
 * The global "Live" row under the sidebar's filter: always there, with what runs and what needs the user, and highlighted while Watch
 * all (every live agent on every host) is open. Click it to open Watch all, again to close it (Esc closes it too).
 */
export function LiveRow() {
  const app = useApp()
  const hosts = useAppState((s) => s.hosts)
  const open = useAppState((s) => s.watchOpen)
  const views = useHostViews(hosts)
  const now = useNow(15_000)
  const tiles = useMemo(() => dockTiles(views, { newTiles: {}, dismissed: {} }, now), [views, now])
  const working = tiles.filter((t) => t.agent.state === AgentState.WORKING).length
  const needs = tiles.filter((t) => t.stage === 'needs').length
  return (
    <div className="px-2 pb-1.5">
      <button
        type="button"
        data-sidebar-row="live"
        aria-pressed={open}
        aria-label={`Live: ${working} working, ${needs} need you`}
        onClick={() => app.openWatch(!open)}
        className={cn('flex h-8 w-full items-center gap-2 rounded-md px-2 text-left text-[13px] outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring', open && 'bg-accent font-medium')}
      >
        <Radio aria-hidden className="size-4 shrink-0 text-state-working" />
        <span>Live</span>
        <span className="min-w-0 flex-1 truncate text-xs text-muted-foreground">{working} working</span>
        {needs > 0 && <span className="rounded-full bg-glow px-1.5 text-xs leading-4 font-bold text-primary-foreground tabular-nums">{needs} need you</span>}
      </button>
    </div>
  )
}
