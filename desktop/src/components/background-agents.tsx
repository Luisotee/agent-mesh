import { memo } from 'react'
import { useApp } from '@/context'
import { backgroundLabel, backgroundSubject, statusSentence } from '@/derive'
import type { Tile } from '@/dock'
import { shownEffort, shownModel } from '@/models'
import { cn } from '@/lib/utils'
import { Popover } from '@/components/ui/popover'
import { AgentStateIcon } from './state-icon'
import { ModelBadge } from './model-badge'

/** How many background agents the tray draws as cards; the rest are behind "+N more". */
const SHOWN = 2

/**
 * One background agent (an asker, a reviewer, a security review, a relay step) as a small card beside the live ones: what it is
 * and what it works on, its state, and the model it runs on. A click opens it.
 */
const BackgroundCard = memo(function BackgroundCard({ tile, selected, wide }: { tile: Tile; selected: boolean; wide?: boolean }) {
  const app = useApp()
  const a = tile.agent
  const label = backgroundLabel(a)
  const subject = backgroundSubject(a)
  const state = tile.activity || statusSentence(a, tile.wait, 0)
  return (
    <button
      type="button"
      aria-label={`Open ${label}${subject ? `: ${subject}` : ''}`}
      onClick={() => app.selectAgent(tile.hostId, a.id)}
      className={cn(
        'relative flex min-w-0 shrink-0 flex-col gap-0.5 rounded-lg border bg-card px-2.5 py-1.5 text-left outline-none hover:bg-accent/60 focus-visible:ring-2 focus-visible:ring-ring coarse:min-h-11',
        wide ? 'w-full' : 'w-56 coarse:w-72',
        selected && 'bg-popover shadow-lg',
      )}
    >
      <span className="flex min-w-0 items-center gap-1.5">
        <AgentStateIcon hostId={tile.hostId} agent={a} />
        <span className="shrink-0 text-[13px] font-medium">{label}</span>
        {subject && <span className="min-w-0 truncate text-xs text-muted-foreground" title={a.about}>{subject}</span>}
      </span>
      <span className="flex min-w-0 items-baseline gap-2">
        <ModelBadge kind={a.kind} model={shownModel(a)} effort={shownEffort(a)} className="min-w-0 flex-1 text-[11px]" iconClassName="size-3" />
        <span className="max-w-[45%] shrink-0 truncate text-[11px] text-muted-foreground">{state}</span>
      </span>
    </button>
  )
}, (x, y) => x.selected === y.selected && x.wide === y.wide && x.tile.agent === y.tile.agent && x.tile.wait === y.tile.wait && x.tile.activity === y.tile.activity)

/**
 * The run's background agents at the right of the Live tray: only this run's, only the ones live. A few cards, then a count that
 * opens the rest. Beside the worker cards when the dock is wide (a container query on the dock, so a side panel counts); under them when it is narrow, so they keep their room.
 */
export function BackgroundAgents({ tiles, isSelected, compact }: { tiles: Tile[]; isSelected: (t: Tile) => boolean; compact: boolean }) {
  if (tiles.length === 0) return null
  const shown = tiles.slice(0, SHOWN)
  const more = tiles.slice(SHOWN)
  return (
    <section aria-label="Background agents of this run" className={cn('flex min-w-0 gap-1.5', compact ? 'flex-col' : 'flex-row overflow-x-auto @3xl:w-60 @3xl:shrink-0 @3xl:flex-col @3xl:overflow-visible')}>
      <h3 className="sr-only">Background · {tiles.length}</h3>
      {shown.map((t) => <BackgroundCard key={t.key} tile={t} selected={isSelected(t)} wide={compact} />)}
      {more.length > 0 && (
        <Popover
          side="top"
          align="end"
          className="flex w-72 flex-col gap-1"
          trigger={<button type="button" className="shrink-0 self-start rounded px-1.5 py-0.5 text-xs text-muted-foreground outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring coarse:min-h-11">+{more.length} more</button>}
        >
          {more.map((t) => <BackgroundCard key={t.key} tile={t} selected={isSelected(t)} wide />)}
        </Popover>
      )}
    </section>
  )
}
