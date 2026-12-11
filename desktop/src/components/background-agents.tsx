import { memo } from 'react'
import { useApp } from '@/context'
import { backgroundLabel, backgroundSubject, statusSentence } from '@/derive'
import type { Tile } from '@/dock'
import { modelLine, shownModel } from '@/models'
import { modelVendor } from '@/vendor'
import { cn } from '@/lib/utils'
import { Popover } from '@/components/ui/popover'
import { Tip } from '@/components/ui/tooltip'
import { AgentStateIcon } from './state-icon'
import { VendorIcon } from './vendor-icon'

/** The chips a wide dock shows (two columns, two rows, a "+N more" chip in the last place when there are more) and a phone's column. */
const WIDE_CHIPS = 4
const PHONE_CHIPS = 10

/**
 * One helper (an asker, a reviewer, a security review, a relay step) as a small chip of the bar: its state, the mark of its
 * model's family, its role and what it works on. The model, its effort, what it does now and the full subject are on hover. A
 * click opens it.
 */
const BackgroundRow = memo(function BackgroundRow({ tile, selected }: { tile: Tile; selected: boolean }) {
  const app = useApp()
  const a = tile.agent
  const label = backgroundLabel(a)
  const subject = backgroundSubject(a)
  const state = tile.activity || statusSentence(a, tile.wait, 0)
  const model = shownModel(a)
  return (
    <Tip
      side="left"
      label={
        <div className="flex max-w-72 flex-col gap-0.5">
          <span className="font-medium">{label}{subject ? `: ${subject}` : ''}</span>
          <span className="text-muted-foreground">{modelLine(a)}</span>
          <span>{state}</span>
        </div>
      }
    >
      <button
        type="button"
        aria-label={`Open ${label}${subject ? `: ${subject}` : ''}, ${modelLine(a)}, ${state}`}
        onClick={() => app.selectAgent(tile.hostId, a.id)}
        className={cn(
          'flex h-6 min-w-0 items-center gap-1.5 rounded-full bg-muted/60 px-2 text-left text-xs outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring coarse:h-11',
          selected && 'bg-popover shadow-lg',
        )}
      >
        <AgentStateIcon hostId={tile.hostId} agent={a} />
        <VendorIcon kind={a.kind} vendor={modelVendor(a.kind, model)} decorative />
        <span className="shrink-0 font-medium">{label}</span>
        {subject && <span className="min-w-0 truncate text-muted-foreground">{subject}</span>}
      </button>
    </Tip>
  )
}, (x, y) => x.selected === y.selected && x.tile.agent === y.tile.agent && x.tile.wait === y.tile.wait && x.tile.activity === y.tile.activity)

/**
 * The helpers zone at the right of the Live dock (under the tiles on a narrow dock, behind a divider either way): the run's live
 * background agents as chips, four places on a wide dock (the last is a "+N more" chip that opens the rest when there are more),
 * ten in a phone's column. The zone, its divider and its label are there with no helper too, saying so (or, with no run open,
 * that helpers are a run's), so what is a worker and what is a helper reads the same whatever runs. A container query on the
 * dock decides the side and the width, so a side panel counts.
 */
export function BackgroundAgents({ tiles, isSelected, compact, runOpen }: { tiles: Tile[]; isSelected: (t: Tile) => boolean; compact: boolean; runOpen: boolean }) {
  const limit = compact ? PHONE_CHIPS : WIDE_CHIPS
  const shown = tiles.slice(0, tiles.length > limit && !compact ? limit - 1 : limit)
  const more = tiles.slice(shown.length)
  return (
    <section aria-label="Helpers of this run" className={cn('flex min-w-0 flex-col border-t', !compact && '@3xl:w-80 @3xl:shrink-0 @3xl:border-t-0 @3xl:border-l @5xl:w-96')}>
      <h3 className="flex h-7 items-center px-3 text-xs font-medium text-muted-foreground">Helpers{runOpen && ` · ${tiles.length}`}</h3>
      <div className="px-3 pt-0.5 pb-2">
        {tiles.length === 0 ? (
          <p className="flex h-6 items-center text-xs text-muted-foreground">{runOpen ? 'No helpers running' : 'Open a run to see its helpers'}</p>
        ) : (
          <div className={cn('grid gap-1', compact ? 'grid-cols-1' : 'grid-cols-2')}>
            {shown.map((t) => <BackgroundRow key={t.key} tile={t} selected={isSelected(t)} />)}
            {more.length > 0 && (
              <Popover
                side="top"
                align="end"
                className="flex w-72 flex-col gap-1"
                trigger={<button type="button" className="flex h-6 min-w-0 items-center justify-center rounded-full px-2 text-xs text-muted-foreground outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring coarse:h-11">+{more.length} more</button>}
              >
                {more.map((t) => <BackgroundRow key={t.key} tile={t} selected={isSelected(t)} />)}
              </Popover>
            )}
          </div>
        )}
      </div>
    </section>
  )
}
